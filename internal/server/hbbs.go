package server

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"pulsedesk/internal/protocol"
)

type HBBSConfig struct {
	Bind         string
	Port         int    // Default 21116 (TCP + UDP)
	NatPort      int    // Default 21115 (TCP NAT test)
	AdminBind    string // Default 127.0.0.1:21114
	RelayServers []string
	ServerKey    string // Required public key if non-empty
	KeyPair      *ServerKeyPair
	AlwaysRelay  bool
	DataDir      string
	Version      string
}

type peerSink struct {
	conn      net.Conn
	relayHint string
	writeMu   sync.Mutex
}

func (s *peerSink) Send(msg protocol.RendezvousMsg) error {
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_ = s.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return protocol.WriteFrame(s.conn, protocol.MsgJSON, raw)
}

type udpBucket struct {
	count int
	reset time.Time
}

type HBBSServer struct {
	cfg      HBBSConfig
	store    *PeerStore
	started  time.Time
	relayIdx int
	relayMu  sync.Mutex

	sinksMu sync.RWMutex
	sinks   map[string]*peerSink

	udpRateMu sync.Mutex
	udpRate   map[string]*udpBucket

	natLn    net.Listener
	tcpLn    net.Listener
	udpConn  *net.UDPConn
	adminSrv *http.Server

	stopCh   chan struct{}
	stopOnce sync.Once
}

func NewHBBSServer(cfg HBBSConfig) (*HBBSServer, error) {
	if cfg.Port == 0 {
		cfg.Port = 21116
	}
	if cfg.NatPort == 0 {
		cfg.NatPort = cfg.Port - 1
	}
	if cfg.Version == "" {
		cfg.Version = "1.0.0"
	}
	if cfg.DataDir == "" {
		cfg.DataDir = "."
	}
	store, err := NewPeerStore(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	return &HBBSServer{
		cfg:     cfg,
		store:   store,
		started: time.Now(),
		sinks:   make(map[string]*peerSink),
		udpRate: make(map[string]*udpBucket),
		stopCh:  make(chan struct{}),
	}, nil
}

func (h *HBBSServer) Start() error {
	host := h.cfg.Bind
	natLn, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(h.cfg.NatPort)))
	if err != nil {
		return fmt.Errorf("hbbs NAT listener :%d: %w", h.cfg.NatPort, err)
	}
	tcpLn, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(h.cfg.Port)))
	if err != nil {
		_ = natLn.Close()
		return fmt.Errorf("hbbs TCP listener :%d: %w", h.cfg.Port, err)
	}
	udpAddr, err := net.ResolveUDPAddr("udp", net.JoinHostPort(host, strconv.Itoa(h.cfg.Port)))
	if err != nil {
		_ = natLn.Close()
		_ = tcpLn.Close()
		return err
	}
	udpConn, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		_ = natLn.Close()
		_ = tcpLn.Close()
		return fmt.Errorf("hbbs UDP listener :%d: %w", h.cfg.Port, err)
	}

	h.natLn = natLn
	h.tcpLn = tcpLn
	h.udpConn = udpConn

	if h.cfg.AdminBind != "" {
		mux := http.NewServeMux()
		mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
			online, total := h.store.Stats()
			pubKey := ""
			if h.cfg.KeyPair != nil {
				pubKey = h.cfg.KeyPair.PubB64
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version":              h.cfg.Version,
				"publicKey":            pubKey,
				"keyRequired":          h.cfg.ServerKey != "",
				"onlinePeers":          online,
				"totalRegisteredPeers": total,
				"alwaysRelay":          h.cfg.AlwaysRelay,
				"uptimeSec":            int(time.Since(h.started).Seconds()),
			})
		})
		h.adminSrv = &http.Server{Addr: h.cfg.AdminBind, Handler: mux}
		go func() { _ = h.adminSrv.ListenAndServe() }()
	}

	go h.acceptNAT()
	go h.acceptTCP()
	go h.readUDP()

	log.Printf("[hbbs] started tcp/udp:%d nat:%d alwaysRelay:%v keyRequired:%v", h.cfg.Port, h.cfg.NatPort, h.cfg.AlwaysRelay, h.cfg.ServerKey != "")
	return nil
}

func (h *HBBSServer) Ports() (tcpPort, natPort int) {
	if h.tcpLn != nil {
		tcpPort = h.tcpLn.Addr().(*net.TCPAddr).Port
	}
	if h.natLn != nil {
		natPort = h.natLn.Addr().(*net.TCPAddr).Port
	}
	return tcpPort, natPort
}

func (h *HBBSServer) Stop() {
	h.stopOnce.Do(func() {
		close(h.stopCh)
		if h.natLn != nil {
			_ = h.natLn.Close()
		}
		if h.tcpLn != nil {
			_ = h.tcpLn.Close()
		}
		if h.udpConn != nil {
			_ = h.udpConn.Close()
		}
		if h.adminSrv != nil {
			_ = h.adminSrv.Close()
		}
		h.sinksMu.Lock()
		for id, s := range h.sinks {
			_ = s.conn.Close()
			delete(h.sinks, id)
		}
		h.sinksMu.Unlock()
	})
}

func (h *HBBSServer) checkKey(provided string) bool {
	if h.cfg.ServerKey == "" {
		return true
	}
	p := strings.TrimSpace(provided)
	if len(p) != len(h.cfg.ServerKey) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(p), []byte(h.cfg.ServerKey)) == 1
}

func (h *HBBSServer) allowUDP(ip string) bool {
	now := time.Now()
	h.udpRateMu.Lock()
	defer h.udpRateMu.Unlock()
	if len(h.udpRate) > 10000 {
		for k, v := range h.udpRate {
			if now.After(v.reset) {
				delete(h.udpRate, k)
			}
		}
	}
	b := h.udpRate[ip]
	if b == nil || now.After(b.reset) {
		h.udpRate[ip] = &udpBucket{count: 1, reset: now.Add(time.Minute)}
		return true
	}
	b.count++
	return b.count <= 60
}

func (h *HBBSServer) pickRelay(fallbackHost string) string {
	h.relayMu.Lock()
	defer h.relayMu.Unlock()
	if len(h.cfg.RelayServers) == 0 {
		if protocol.IsWebSocketEndpoint(fallbackHost) {
			return fallbackHost
		}
		ip := net.ParseIP(fallbackHost)
		if ip == nil || ip.IsPrivate() || ip.IsLoopback() || ip.IsUnspecified() {
			return ":21117"
		}
		return net.JoinHostPort(fallbackHost, "21117")
	}
	r := h.cfg.RelayServers[h.relayIdx%len(h.cfg.RelayServers)]
	h.relayIdx++
	if !protocol.IsWebSocketEndpoint(r) && !strings.Contains(r, ":") {
		r = net.JoinHostPort(r, "21117")
	}
	return r
}

func (h *HBBSServer) StatsSnapshot() map[string]any {
	online, total := h.store.Stats()
	pubKey := ""
	if h.cfg.KeyPair != nil {
		pubKey = h.cfg.KeyPair.PubB64
	}
	return map[string]any{
		"version":              h.cfg.Version,
		"publicKey":            pubKey,
		"keyRequired":          h.cfg.ServerKey != "",
		"onlinePeers":          online,
		"totalRegisteredPeers": total,
		"alwaysRelay":          h.cfg.AlwaysRelay,
		"uptimeSec":            int(time.Since(h.started).Seconds()),
	}
}

func (h *HBBSServer) HandleNATStream(c net.Conn, observedIP string, observedPort int) {
	defer c.Close()
	if observedIP == "" {
		ip, portStr, _ := net.SplitHostPort(c.RemoteAddr().String())
		observedIP = ip
		observedPort, _ = strconv.Atoi(portStr)
	}
	raw, _ := json.Marshal(protocol.NatReply{ObservedIP: observedIP, ObservedPort: observedPort})
	_ = c.SetWriteDeadline(time.Now().Add(4 * time.Second))
	_ = protocol.WriteFrame(c, protocol.MsgJSON, raw)
}

func (h *HBBSServer) acceptNAT() {
	for {
		conn, err := h.natLn.Accept()
		if err != nil {
			return
		}
		go h.HandleNATStream(conn, "", 0)
	}
}

func (h *HBBSServer) readUDP() {
	buf := make([]byte, 2048)
	for {
		n, addr, err := h.udpConn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if n == 0 || n > 1024 {
			continue
		}
		ip := addr.IP.String()
		if !h.allowUDP(ip) {
			continue
		}
		var msg protocol.RegisterPeerUDP
		if json.Unmarshal(buf[:n], &msg) != nil {
			continue
		}
		switch msg.Type {
		case "nat":
			reply, _ := json.Marshal(protocol.NatReply{ObservedIP: ip, ObservedPort: addr.Port})
			_, _ = h.udpConn.WriteToUDP(reply, addr)
		case "register":
			if !h.checkKey(msg.Key) || msg.ID == "" || len(msg.ID) > 64 {
				continue
			}
			_, needPk := h.store.TouchUDP(msg.ID, ip, addr.String())
			reply, _ := json.Marshal(protocol.RegisterPeerUDPReply{
				OK:           true,
				NeedPk:       needPk,
				ObservedIP:   ip,
				ObservedPort: addr.Port,
			})
			_, _ = h.udpConn.WriteToUDP(reply, addr)
		}
	}
}

func (h *HBBSServer) acceptTCP() {
	for {
		conn, err := h.tcpLn.Accept()
		if err != nil {
			return
		}
		go h.handleTCP(conn)
	}
}

func (h *HBBSServer) handleTCP(conn net.Conn) {
	remoteIP, remotePortStr, _ := net.SplitHostPort(conn.RemoteAddr().String())
	remotePort, _ := strconv.Atoi(remotePortStr)
	localHost, _, _ := net.SplitHostPort(conn.LocalAddr().String())
	h.HandleStream(conn, remoteIP, remotePort, localHost)
}

func (h *HBBSServer) HandleStream(conn net.Conn, remoteIP string, remotePort int, localHost string) {
	defer conn.Close()
	if remoteIP == "" {
		ip, portStr, _ := net.SplitHostPort(conn.RemoteAddr().String())
		remoteIP = ip
		remotePort, _ = strconv.Atoi(portStr)
	}
	sink := &peerSink{conn: conn, relayHint: localHost}
	var subscribedID string

	defer func() {
		if subscribedID != "" {
			h.sinksMu.Lock()
			if h.sinks[subscribedID] == sink {
				delete(h.sinks, subscribedID)
			}
			h.sinksMu.Unlock()
		}
	}()

	for {
		_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		mt, raw, err := protocol.ReadFrame(conn, protocol.MaxSignalingFrame)
		if err != nil {
			return
		}
		if mt != protocol.MsgJSON {
			return
		}
		var env protocol.RendezvousMsg
		if json.Unmarshal(raw, &env) != nil {
			return
		}
		b, _ := json.Marshal(env.Payload)

		switch env.Type {
		case "peer.subscribe":
			var req protocol.PeerSubscribeReq
			if json.Unmarshal(b, &req) != nil {
				return
			}
			if !h.checkKey(req.ServerKey) {
				_ = sink.Send(protocol.RendezvousMsg{Type: "peer.subscribe.res", Payload: map[string]any{"ok": false, "error": "VPS 服务器公钥不匹配"}})
				return
			}
			pubBytes, err := base64.StdEncoding.DecodeString(req.PubKeyB64)
			if err != nil || len(pubBytes) != 32 {
				_ = sink.Send(protocol.RendezvousMsg{Type: "peer.subscribe.res", Payload: map[string]any{"ok": false, "error": "设备公钥格式无效"}})
				return
			}
			rec, err := h.store.RegisterPk(req.ID, req.UUID, req.PubKeyB64, remoteIP, req.DirectPort, req.LANAddrs)
			if err != nil {
				_ = sink.Send(protocol.RendezvousMsg{Type: "peer.subscribe.res", Payload: map[string]any{"ok": false, "error": err.Error()}})
				return
			}
			var signedCert []byte
			if h.cfg.KeyPair != nil {
				signedCert = protocol.SignPeerCert(h.cfg.KeyPair.Private, rec.ID, pubBytes)
			}
			subscribedID = rec.ID
			h.sinksMu.Lock()
			if prev := h.sinks[rec.ID]; prev != nil && prev != sink {
				_ = prev.conn.Close()
			}
			h.sinks[rec.ID] = sink
			h.sinksMu.Unlock()

			_ = sink.Send(protocol.RendezvousMsg{
				Type: "peer.subscribe.res",
				Payload: map[string]any{
					"ok":           true,
					"id":           rec.ID,
					"signedCert":   signedCert,
					"observedIp":   remoteIP,
					"observedPort": remotePort,
				},
			})

		case "peer.heartbeat":
			if subscribedID != "" {
				h.store.TouchAlive(subscribedID)
			}
			_ = sink.Send(protocol.RendezvousMsg{Type: "peer.heartbeat.res", Payload: map[string]any{"ok": true}})

		case "online.query":
			var req protocol.OnlineQueryReq
			if json.Unmarshal(b, &req) != nil {
				continue
			}
			if !h.checkKey(req.ServerKey) {
				_ = sink.Send(protocol.RendezvousMsg{Type: "online.query.res", Payload: map[string]any{"ok": false, "error": "VPS 公钥校验失败"}})
				continue
			}
			if len(req.IDs) > 200 {
				req.IDs = req.IDs[:200]
			}
			_ = sink.Send(protocol.RendezvousMsg{
				Type: "online.query.res",
				Payload: map[string]any{
					"ok":     true,
					"online": h.store.OnlineBitmap(req.IDs),
				},
			})

		case "connect.request":
			var req protocol.ConnectReq
			if json.Unmarshal(b, &req) != nil {
				continue
			}
			if !h.checkKey(req.ServerKey) {
				_ = sink.Send(protocol.RendezvousMsg{Type: "connect.res", Payload: map[string]any{"ok": false, "code": "BAD_KEY", "error": "VPS 服务器公钥校验失败"}})
				continue
			}
			targetID := protocol.NormalizeID(req.TargetID)
			targetRec, found := h.store.Get(targetID)
			if !found {
				_ = sink.Send(protocol.RendezvousMsg{Type: "connect.res", Payload: map[string]any{"ok": false, "code": "ID_NOT_FOUND", "error": "未找到该识别码"}})
				continue
			}
			h.sinksMu.RLock()
			targetSink := h.sinks[targetID]
			h.sinksMu.RUnlock()
			if targetSink == nil || !h.store.IsOnline(targetID) {
				_ = sink.Send(protocol.RendezvousMsg{Type: "connect.res", Payload: map[string]any{"ok": false, "code": "PEER_OFFLINE", "error": "对方设备当前不在线"}})
				continue
			}

			sessionUUID := protocol.RandomHex(16)
			relayHint := targetSink.relayHint
			if relayHint == "" {
				relayHint = localHost
			}
			relayAddr := h.pickRelay(relayHint)
			mode := "relay"
			var directAddrs []string

			sameIP := targetRec.LastIP != "" && targetRec.LastIP == remoteIP
			if !h.cfg.AlwaysRelay && !req.ForceRelay {
				if sameIP && len(targetRec.LANAddrs) > 0 && targetRec.DirectPort > 0 {
					mode = "lan"
					for _, lip := range targetRec.LANAddrs {
						directAddrs = append(directAddrs, net.JoinHostPort(lip, strconv.Itoa(targetRec.DirectPort)))
					}
				} else if targetRec.DirectPort > 0 && req.RequesterNatType != "symmetric" {
					mode = "p2p"
					if targetRec.LastIP != "" {
						directAddrs = append(directAddrs, net.JoinHostPort(targetRec.LastIP, strconv.Itoa(targetRec.DirectPort)))
					}
				}
			}

			// Notify host immediately so it joins hbbr concurrently when relay/fallback is needed
			_ = targetSink.Send(protocol.RendezvousMsg{
				Type: "incoming.session",
				Payload: map[string]any{
					"sessionUuid": sessionUUID,
					"mode":        mode,
					"relayServer": relayAddr,
					"fromIp":      remoteIP,
				},
			})

			_ = sink.Send(protocol.RendezvousMsg{
				Type: "connect.res",
				Payload: map[string]any{
					"ok":          true,
					"mode":        mode,
					"directAddrs": directAddrs,
					"relayServer": relayAddr,
					"sessionUuid": sessionUUID,
				},
			})
		}
	}
}
