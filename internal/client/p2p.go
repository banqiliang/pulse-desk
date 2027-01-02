package client

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"pulsedesk/internal/protocol"
)

func parseServerHostPort(raw string, defaultPort int) (host string, addr string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ""
	}
	s = strings.TrimPrefix(s, "tcp://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimPrefix(s, "https://")
	if h, p, err := net.SplitHostPort(s); err == nil {
		if _, err := strconv.Atoi(p); err == nil {
			return h, net.JoinHostPort(h, p)
		}
	}
	return s, net.JoinHostPort(s, strconv.Itoa(defaultPort))
}

func sameURLHost(a, b string) bool {
	ua, erra := url.Parse(strings.TrimSpace(a))
	ub, errb := url.Parse(strings.TrimSpace(b))
	if erra != nil || errb != nil || ua.Hostname() == "" || ub.Hostname() == "" {
		return false
	}
	return strings.EqualFold(ua.Hostname(), ub.Hostname())
}

func resolveRelayAddr(relayFromServer, configuredRelay, idServer string) string {
	cfgRel := strings.TrimSpace(configuredRelay)
	srvRel := strings.TrimSpace(relayFromServer)
	idSrv := strings.TrimSpace(idServer)

	if cfgRel != "" {
		if protocol.IsWebSocketEndpoint(cfgRel) {
			if wsURL, err := protocol.ResolveWSEndpoint(cfgRel, "/ws/hbbr"); err == nil {
				return wsURL
			}
		}
		_, addr := parseServerHostPort(cfgRel, 21117)
		if addr != "" {
			return addr
		}
	}
	if protocol.IsWebSocketEndpoint(idSrv) {
		if srvRel != "" && protocol.IsWebSocketEndpoint(srvRel) && sameURLHost(srvRel, idSrv) {
			if wsURL, err := protocol.ResolveWSEndpoint(srvRel, "/ws/hbbr"); err == nil {
				return wsURL
			}
		}
		if wsURL, err := protocol.ResolveWSEndpoint(idSrv, "/ws/hbbr"); err == nil {
			return wsURL
		}
	}
	if srvRel != "" {
		if protocol.IsWebSocketEndpoint(srvRel) {
			if wsURL, err := protocol.ResolveWSEndpoint(srvRel, "/ws/hbbr"); err == nil {
				return wsURL
			}
		}
	}

	idServerHost := idSrv
	if idServerHost != "" && net.ParseIP(idServerHost) == nil && strings.Contains(idServerHost, ":") {
		idServerHost, _ = parseServerHostPort(idServerHost, 21116)
	}

	if srvRel != "" {
		h, p, err := net.SplitHostPort(srvRel)
		if err != nil {
			h = srvRel
			p = "21117"
		}
		relayIP := net.ParseIP(h)
		idIP := net.ParseIP(idServerHost)
		idIsPublicOrHost := idServerHost != "" && (idIP == nil || (!idIP.IsPrivate() && !idIP.IsLoopback() && !idIP.IsUnspecified()))
		relayIsUnusable := h == "" || h == "0.0.0.0" || h == "::" || (relayIP != nil && (relayIP.IsPrivate() || relayIP.IsLoopback() || relayIP.IsUnspecified()) && idIsPublicOrHost)
		if relayIsUnusable && idServerHost != "" {
			h = idServerHost
		}
		return net.JoinHostPort(h, p)
	}
	if idServerHost != "" {
		return net.JoinHostPort(idServerHost, "21117")
	}
	return "127.0.0.1:21117"
}

func localLANIPs() []string {
	var out []string
	seen := make(map[string]bool)
	ifaces, err := net.Interfaces()
	if err != nil {
		return []string{"127.0.0.1"}
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipNet.IP.To4()
			if ip == nil {
				continue
			}
			s := ip.String()
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	if len(out) == 0 {
		out = []string{"127.0.0.1"}
	}
	return out
}

func parseServerEdPub(keyB64 string) ed25519.PublicKey {
	s := strings.TrimSpace(keyB64)
	if s == "" {
		return nil
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil
	}
	return ed25519.PublicKey(b)
}

func probeNATType(idServer string) string {
	if protocol.IsWebSocketEndpoint(idServer) {
		wsURL, err := protocol.ResolveWSEndpoint(idServer, "/ws/nat")
		if err != nil {
			return "unknown"
		}
		conn, err := protocol.DialWebSocketStream(wsURL, 3*time.Second)
		if err != nil {
			return "unknown"
		}
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, _, _ = protocol.ReadFrame(conn, protocol.MaxSignalingFrame)
		_ = conn.Close()
		if strings.HasPrefix(strings.ToLower(wsURL), "wss://") {
			return "wss"
		}
		return "ws"
	}

	host, hbbsAddr := parseServerHostPort(idServer, 21116)
	if host == "" {
		return "unknown"
	}
	_, portStr, err := net.SplitHostPort(hbbsAddr)
	if err != nil {
		return "unknown"
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 1 {
		return "unknown"
	}
	natAddr := net.JoinHostPort(host, strconv.Itoa(port-1))

	var tcpNat protocol.NatReply
	if conn, err := net.DialTimeout("tcp", natAddr, 2*time.Second); err == nil {
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		if mt, raw, err := protocol.ReadFrame(conn, protocol.MaxSignalingFrame); err == nil && mt == protocol.MsgJSON {
			_ = json.Unmarshal(raw, &tcpNat)
		}
		_ = conn.Close()
	}

	udpAddr, err := net.ResolveUDPAddr("udp", hbbsAddr)
	if err != nil {
		return "unknown"
	}
	uc, err := net.DialUDP("udp", nil, udpAddr)
	if err != nil {
		return "unknown"
	}
	defer uc.Close()
	req, _ := json.Marshal(protocol.RegisterPeerUDP{Type: "nat"})
	_, _ = uc.Write(req)
	_ = uc.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1024)
	n, err := uc.Read(buf)
	if err != nil {
		return "cone"
	}
	var udpNat protocol.NatReply
	if json.Unmarshal(buf[:n], &udpNat) != nil || udpNat.ObservedIP == "" {
		return "cone"
	}
	if tcpNat.ObservedIP != "" && udpNat.ObservedIP != tcpNat.ObservedIP {
		return "symmetric"
	}
	return "cone"
}

func dialRendezvousStream(server string, timeout time.Duration) (net.Conn, error) {
	if protocol.IsWebSocketEndpoint(server) {
		wsURL, err := protocol.ResolveWSEndpoint(server, "/ws/hbbs")
		if err != nil {
			return nil, err
		}
		return protocol.DialWebSocketStream(wsURL, timeout)
	}
	_, hbbsAddr := parseServerHostPort(server, 21116)
	if hbbsAddr == "" {
		return nil, errors.New("服务器地址为空")
	}
	return net.DialTimeout("tcp", hbbsAddr, timeout)
}

func dialRelayAndJoin(relayAddr, serverKey, sessionUUID string) (net.Conn, error) {
	var (
		conn net.Conn
		err  error
	)
	if protocol.IsWebSocketEndpoint(relayAddr) {
		wsURL, werr := protocol.ResolveWSEndpoint(relayAddr, "/ws/hbbr")
		if werr != nil {
			return nil, fmt.Errorf("解析 WebSocket 中继地址失败: %w", werr)
		}
		conn, err = protocol.DialWebSocketStream(wsURL, 8*time.Second)
	} else {
		conn, err = net.DialTimeout("tcp", relayAddr, 6*time.Second)
	}
	if err != nil {
		return nil, fmt.Errorf("连接中继服务器 %s 失败: %w", relayAddr, err)
	}
	jr, err := json.Marshal(protocol.RelayJoinReq{
		ServerKey:   strings.TrimSpace(serverKey),
		SessionUUID: sessionUUID,
	})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err := protocol.WriteFrame(conn, protocol.MsgJSON, jr); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("发送中继配对请求失败: %w", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	var ack [1]byte
	if _, err := io.ReadFull(conn, ack[:]); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("等待中继配对确认失败: %w", err)
	}
	if ack[0] != 0x01 {
		_ = conn.Close()
		return nil, errors.New("中继服务器返回异常配对响应")
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

type RendezvousClient struct {
	id         Identity
	directPort int
	onIncoming func(protocol.IncomingSessionPush)
	onStatus   func(connected bool, natType string, signedCert []byte, errMsg string)

	mu            sync.Mutex
	server        string
	relay         string
	key           string
	conn          net.Conn
	writeMu       sync.Mutex
	connected     bool
	natType       string
	signedCert    []byte
	lastError     string
	stopCh        chan struct{}
	stopped       bool
	onlineMu      sync.Mutex
	connMu        sync.Mutex
	pendingOnline chan protocol.OnlineQueryRes
	pendingConn   chan protocol.ConnectRes
}

func NewRendezvousClient(id Identity, directPort int, onIncoming func(protocol.IncomingSessionPush), onStatus func(bool, string, []byte, string)) *RendezvousClient {
	return &RendezvousClient{
		id:         id,
		directPort: directPort,
		onIncoming: onIncoming,
		onStatus:   onStatus,
		natType:    "unknown",
	}
}

func (rc *RendezvousClient) State() (connected bool, server, relay, natType, lastErr string, signedCert []byte) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.connected, rc.server, rc.relay, rc.natType, rc.lastError, append([]byte(nil), rc.signedCert...)
}

func (rc *RendezvousClient) Start(server, relay, key string) {
	rc.Stop()
	rc.mu.Lock()
	rc.server = strings.TrimSpace(server)
	rc.relay = strings.TrimSpace(relay)
	rc.key = strings.TrimSpace(key)
	rc.lastError = ""
	rc.stopCh = make(chan struct{})
	rc.stopped = false
	srv := rc.server
	stopCh := rc.stopCh
	rc.mu.Unlock()

	if srv == "" {
		rc.setStatus(false, "unknown", nil, "未配置信令服务器地址")
		return
	}
	go rc.loop(stopCh)
	if !protocol.IsWebSocketEndpoint(srv) {
		go rc.udpLoop(stopCh)
	}
}

func (rc *RendezvousClient) Stop() {
	rc.mu.Lock()
	if rc.stopped || rc.stopCh == nil {
		rc.mu.Unlock()
		return
	}
	rc.stopped = true
	close(rc.stopCh)
	conn := rc.conn
	rc.conn = nil
	rc.connected = false
	rc.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

func (rc *RendezvousClient) setStatus(connected bool, natType string, cert []byte, errMsg string) {
	rc.mu.Lock()
	rc.connected = connected
	if natType != "" {
		rc.natType = natType
	}
	if cert != nil {
		rc.signedCert = append([]byte(nil), cert...)
	} else if !connected {
		rc.signedCert = nil
	}
	rc.lastError = errMsg
	nt := rc.natType
	sc := append([]byte(nil), rc.signedCert...)
	rc.mu.Unlock()
	if rc.onStatus != nil {
		rc.onStatus(connected, nt, sc, errMsg)
	}
}

func (rc *RendezvousClient) send(msg protocol.RendezvousMsg) error {
	rc.mu.Lock()
	conn := rc.conn
	rc.mu.Unlock()
	if conn == nil {
		return errors.New("未连接到信令服务器")
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	rc.writeMu.Lock()
	defer rc.writeMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(8 * time.Second))
	return protocol.WriteFrame(conn, protocol.MsgJSON, raw)
}

func (rc *RendezvousClient) udpLoop(stopCh <-chan struct{}) {
	rc.mu.Lock()
	srv := rc.server
	key := rc.key
	rc.mu.Unlock()
	if protocol.IsWebSocketEndpoint(srv) {
		return
	}
	_, addr := parseServerHostPort(srv, 21116)
	if addr == "" {
		return
	}
	sendBeat := func() {
		udpAddr, err := net.ResolveUDPAddr("udp", addr)
		if err != nil {
			return
		}
		uc, err := net.DialUDP("udp", nil, udpAddr)
		if err != nil {
			return
		}
		defer uc.Close()
		b, _ := json.Marshal(protocol.RegisterPeerUDP{
			Type: "register",
			ID:   rc.id.ID,
			Key:  key,
		})
		_, _ = uc.Write(b)
	}
	sendBeat()
	ticker := time.NewTicker(12 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
			sendBeat()
		}
	}
}

func (rc *RendezvousClient) loop(stopCh <-chan struct{}) {
	for {
		select {
		case <-stopCh:
			return
		default:
		}
		rc.mu.Lock()
		srv := rc.server
		key := rc.key
		rc.mu.Unlock()

		nat := probeNATType(srv)
		conn, err := dialRendezvousStream(srv, 8*time.Second)
		if err != nil {
			rc.setStatus(false, nat, nil, "连接信令服务器失败: "+err.Error())
			select {
			case <-stopCh:
				return
			case <-time.After(3 * time.Second):
			}
			continue
		}

		subRaw, _ := json.Marshal(protocol.RendezvousMsg{
			Type: "peer.subscribe",
			Payload: map[string]any{
				"id":         rc.id.ID,
				"uuid":       rc.id.UUID,
				"pubKeyB64":  rc.id.PubB64,
				"serverKey":  key,
				"directPort": rc.directPort,
				"lanAddrs":   localLANIPs(),
			},
		})
		_ = conn.SetWriteDeadline(time.Now().Add(6 * time.Second))
		if err := protocol.WriteFrame(conn, protocol.MsgJSON, subRaw); err != nil {
			_ = conn.Close()
			rc.setStatus(false, nat, nil, "注册设备失败: "+err.Error())
			select {
			case <-stopCh:
				return
			case <-time.After(3 * time.Second):
			}
			continue
		}

		rc.mu.Lock()
		rc.conn = conn
		rc.mu.Unlock()

		hbStop := make(chan struct{})
		go func() {
			t := time.NewTicker(12 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-hbStop:
					return
				case <-stopCh:
					return
				case <-t.C:
					if err := rc.send(protocol.RendezvousMsg{Type: "peer.heartbeat", Payload: map[string]any{}}); err != nil {
						_ = conn.Close()
						return
					}
				}
			}
		}()

		var subscribedAt time.Time
		for {
			_ = conn.SetReadDeadline(time.Now().Add(45 * time.Second))
			mt, raw, err := protocol.ReadFrame(conn, protocol.MaxSignalingFrame)
			if err != nil || mt != protocol.MsgJSON {
				break
			}
			var env protocol.RendezvousMsg
			if json.Unmarshal(raw, &env) != nil {
				continue
			}
			b, _ := json.Marshal(env.Payload)
			switch env.Type {
			case "peer.subscribe.res":
				var res protocol.PeerSubscribeRes
				if json.Unmarshal(b, &res) == nil {
					if res.OK {
						subscribedAt = time.Now()
						rc.setStatus(true, nat, res.SignedCert, "")
					} else {
						rc.setStatus(false, nat, nil, res.Error)
						_ = conn.Close()
					}
				}
			case "online.query.res":
				var res protocol.OnlineQueryRes
				if json.Unmarshal(b, &res) == nil {
					rc.mu.Lock()
					ch := rc.pendingOnline
					rc.mu.Unlock()
					if ch != nil {
						select {
						case ch <- res:
						default:
						}
					}
				}
			case "connect.res":
				var res protocol.ConnectRes
				if json.Unmarshal(b, &res) == nil {
					rc.mu.Lock()
					ch := rc.pendingConn
					rc.mu.Unlock()
					if ch != nil {
						select {
						case ch <- res:
						default:
						}
					}
				}
			case "incoming.session":
				var inc protocol.IncomingSessionPush
				if json.Unmarshal(b, &inc) == nil && inc.SessionUUID != "" {
					if rc.onIncoming != nil {
						go rc.onIncoming(inc)
					}
				}
			}
		}

		close(hbStop)
		_ = conn.Close()
		rc.mu.Lock()
		if rc.conn == conn {
			rc.conn = nil
		}
		rc.connected = false
		rc.mu.Unlock()

		// Rapid silent rotation for long-lived Cloud Run WebSocket rollovers
		wasLongLived := !subscribedAt.IsZero() && time.Since(subscribedAt) >= 45*time.Second
		if !wasLongLived && rc.onStatus != nil {
			rc.onStatus(false, nat, nil, "与信令服务器连接断开，正在重连...")
		}

		backoff := 3 * time.Second
		if wasLongLived {
			backoff = 250 * time.Millisecond
		}
		select {
		case <-stopCh:
			return
		case <-time.After(backoff):
		}
	}
}

func (rc *RendezvousClient) OnlineQuery(ids []string) ([]bool, error) {
	if len(ids) == 0 {
		return []bool{}, nil
	}
	rc.onlineMu.Lock()
	defer rc.onlineMu.Unlock()

	ch := make(chan protocol.OnlineQueryRes, 1)
	rc.mu.Lock()
	rc.pendingOnline = ch
	key := rc.key
	rc.mu.Unlock()
	defer func() {
		rc.mu.Lock()
		if rc.pendingOnline == ch {
			rc.pendingOnline = nil
		}
		rc.mu.Unlock()
	}()
	if err := rc.send(protocol.RendezvousMsg{
		Type: "online.query",
		Payload: map[string]any{
			"ids":       ids,
			"serverKey": key,
		},
	}); err != nil {
		return nil, err
	}
	select {
	case res := <-ch:
		if !res.OK {
			return nil, errors.New(res.Error)
		}
		return res.Online, nil
	case <-time.After(5 * time.Second):
		return nil, errors.New("查询在线状态超时")
	}
}

func (rc *RendezvousClient) RequestConnect(targetID string, forceRelay bool) (protocol.ConnectRes, error) {
	rc.connMu.Lock()
	defer rc.connMu.Unlock()

	ch := make(chan protocol.ConnectRes, 1)
	rc.mu.Lock()
	rc.pendingConn = ch
	key := rc.key
	nat := rc.natType
	rc.mu.Unlock()
	defer func() {
		rc.mu.Lock()
		if rc.pendingConn == ch {
			rc.pendingConn = nil
		}
		rc.mu.Unlock()
	}()
	if err := rc.send(protocol.RendezvousMsg{
		Type: "connect.request",
		Payload: map[string]any{
			"targetId":         protocol.NormalizeID(targetID),
			"serverKey":        key,
			"requesterNatType": nat,
			"forceRelay":       forceRelay,
		},
	}); err != nil {
		return protocol.ConnectRes{}, err
	}
	select {
	case res := <-ch:
		if !res.OK {
			if res.Error == "" {
				res.Error = "连接请求被拒绝"
			}
			return res, errors.New(res.Error)
		}
		return res, nil
	case <-time.After(8 * time.Second):
		return protocol.ConnectRes{}, errors.New("信令请求超时，请检查服务器状态")
	}
}

// RequestConnectOneShot performs an on-demand signaling request against a secondary server endpoint
// when no persistent standby socket is open.
func RequestConnectOneShot(ep ServerEndpoint, targetID string, forceRelay bool) (protocol.ConnectRes, error) {
	conn, err := dialRendezvousStream(ep.IDServer, 4*time.Second)
	if err != nil {
		return protocol.ConnectRes{}, err
	}
	defer conn.Close()

	reqRaw, _ := json.Marshal(protocol.RendezvousMsg{
		Type: "connect.request",
		Payload: map[string]any{
			"targetId":         protocol.NormalizeID(targetID),
			"serverKey":        strings.TrimSpace(ep.ServerKey),
			"requesterNatType": "unknown",
			"forceRelay":       forceRelay,
		},
	})
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := protocol.WriteFrame(conn, protocol.MsgJSON, reqRaw); err != nil {
		return protocol.ConnectRes{}, err
	}
	mt, raw, err := protocol.ReadFrame(conn, protocol.MaxSignalingFrame)
	if err != nil || mt != protocol.MsgJSON {
		return protocol.ConnectRes{}, errors.New("读取备用节点信令响应失败")
	}
	var env protocol.RendezvousMsg
	if json.Unmarshal(raw, &env) != nil || env.Type != "connect.res" {
		return protocol.ConnectRes{}, errors.New("备用节点返回无效信令响应")
	}
	b, _ := json.Marshal(env.Payload)
	var res protocol.ConnectRes
	if json.Unmarshal(b, &res) != nil {
		return protocol.ConnectRes{}, errors.New("解析备用节点信令响应失败")
	}
	if !res.OK {
		if res.Error == "" {
			res.Error = "目标设备未在线"
		}
		return res, errors.New(res.Error)
	}
	return res, nil
}
