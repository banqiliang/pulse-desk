package server

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"pulsedesk/internal/protocol"
)

type CloudConfig struct {
	Bind         string
	Port         int
	ServerKey    string
	KeyPair      *ServerKeyPair
	RelayServers []string
	AlwaysRelay  bool
	DataDir      string
	LimitMbps    int
	TotalMbps    int
	RegionLabel  string
	Version      string
	CNBridgeHBBS string
	CNBridgeHBBR string
	CNBridgeKey  string
}

// CloudServer unifies HBBS rendezvous, HBBR zero-knowledge blind relay, NAT probe,
// Mainland-China Geo-IP routing, and standalone Mobile/Desktop WebCrypto E2EE PWA on a single HTTP/WS port.
type CloudServer struct {
	cfg      CloudConfig
	hbbs     *HBBSServer
	hbbr     *HBBRServer
	httpSrv  *http.Server
	ln       net.Listener
	stopOnce sync.Once

	bridgeTotal atomic.Int64
	bridgeMu    sync.Mutex
	bridgeByIP  map[string]int
}

func NewCloudServer(cfg CloudConfig) (*CloudServer, error) {
	if cfg.Port == 0 {
		cfg.Port = 8080
	}
	if cfg.Version == "" {
		cfg.Version = "1.2.1"
	}
	if cfg.RegionLabel == "" {
		cfg.RegionLabel = "global"
	}
	if cfg.DataDir == "" {
		cfg.DataDir = "./data"
	}

	hbbs, err := NewHBBSServer(HBBSConfig{
		RelayServers: cfg.RelayServers,
		ServerKey:    cfg.ServerKey,
		KeyPair:      cfg.KeyPair,
		AlwaysRelay:  cfg.AlwaysRelay,
		DataDir:      cfg.DataDir,
		Version:      cfg.Version,
	})
	if err != nil {
		return nil, err
	}

	hbbr := NewHBBRServer(HBBRConfig{
		ServerKey: cfg.ServerKey,
		LimitMbps: cfg.LimitMbps,
		TotalMbps: cfg.TotalMbps,
	})

	cs := &CloudServer{
		cfg:        cfg,
		hbbs:       hbbs,
		hbbr:       hbbr,
		bridgeByIP: make(map[string]int),
	}
	cs.httpSrv = &http.Server{
		Handler:           cs.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	return cs, nil
}

func (cs *CloudServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", cs.handleRoot)
	mux.HandleFunc("/app", cs.handlePWAIndex)
	mux.HandleFunc("/pwa.js", cs.handlePWAJS)
	mux.HandleFunc("/sw.js", cs.handlePWASW)
	mux.HandleFunc("/manifest.webmanifest", cs.handlePWAManifest)
	mux.HandleFunc("/icon-192.png", cs.handlePWAIcon192)
	mux.HandleFunc("/apple-touch-icon.png", cs.handlePWAIcon192)
	mux.HandleFunc("/favicon.ico", cs.handlePWAIcon192)
	mux.HandleFunc("/icon-512.png", cs.handlePWAIcon512)
	mux.HandleFunc("/pwa-config", cs.handlePWAConfig)
	mux.HandleFunc("/healthz", cs.handleHealthz)
	mux.HandleFunc("/status", cs.handleStatus)
	mux.HandleFunc("/geo", cs.handleGeo)
	mux.HandleFunc("/ws/nat", cs.handleWSNAT)
	mux.HandleFunc("/ws/hbbs", cs.handleWSHBBS)
	mux.HandleFunc("/ws/hbbr", cs.handleWSHBBR)
	mux.HandleFunc("/ws/cn-hbbs", cs.handleWSCNHBBS)
	mux.HandleFunc("/ws/cn-hbbr", cs.handleWSCNHBBR)
	return mux
}

func (cs *CloudServer) Start() error {
	addr := net.JoinHostPort(cs.cfg.Bind, strconv.Itoa(cs.cfg.Port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("cloud server listen %s: %w", addr, err)
	}
	cs.ln = ln
	actualPort := ln.Addr().(*net.TCPAddr).Port
	go func() {
		_ = cs.httpSrv.Serve(ln)
	}()
	log.Printf("[pulsedesk-cloud] listening on http://localhost:%d (region:%s keyRequired:%v)", actualPort, cs.cfg.RegionLabel, cs.cfg.ServerKey != "")
	return nil
}

func (cs *CloudServer) Port() int {
	if cs.ln == nil {
		return 0
	}
	return cs.ln.Addr().(*net.TCPAddr).Port
}

func (cs *CloudServer) HBBR() *HBBRServer {
	return cs.hbbr
}

func (cs *CloudServer) Stop() {
	cs.stopOnce.Do(func() {
		if cs.httpSrv != nil {
			_ = cs.httpSrv.Close()
		}
		if cs.ln != nil {
			_ = cs.ln.Close()
		}
		cs.hbbs.Stop()
		cs.hbbr.Stop()
	})
}

func extractClientEndpoint(r *http.Request) (ip string, port int) {
	remoteIP, portStr, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		port, _ = strconv.Atoi(portStr)
	} else {
		remoteIP = strings.TrimSpace(r.RemoteAddr)
	}

	// Only trust forwarded proxy headers when the immediate socket peer is a trusted
	// reverse-proxy / private / loopback / CGNAT / link-local hop (e.g. Cloud Run GFE).
	_, remoteIsDirectPublic := protocol.IsMainlandChinaIP(remoteIP)
	if remoteIsDirectPublic {
		if addr, perr := netip.ParseAddr(remoteIP); perr == nil {
			return addr.Unmap().String(), port
		}
		return remoteIP, port
	}

	var candidates []string
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		for _, p := range strings.Split(xff, ",") {
			candidates = append(candidates, strings.TrimSpace(p))
		}
	}
	if fwd := strings.TrimSpace(r.Header.Get("Forwarded")); fwd != "" {
		for _, seg := range strings.Split(fwd, ",") {
			for _, kv := range strings.Split(seg, ";") {
				kv = strings.TrimSpace(kv)
				if len(kv) > 4 && strings.EqualFold(kv[:4], "for=") {
					v := strings.Trim(kv[4:], `"`)
					if h, _, serr := net.SplitHostPort(v); serr == nil {
						v = h
					}
					v = strings.Trim(v, "[]")
					candidates = append(candidates, v)
				}
			}
		}
	}

	// Walk right-to-left for the rightmost public global-unicast IP (excluding RFC 6598 100.64.0.0/10 CGNAT proxy hops)
	for i := len(candidates) - 1; i >= 0; i-- {
		if addr, perr := netip.ParseAddr(candidates[i]); perr == nil {
			u := addr.Unmap()
			if _, isPub := protocol.IsMainlandChinaIP(u.String()); isPub {
				return u.String(), port
			}
		}
	}
	// Fallback to any non-unspecified IP
	for _, cand := range candidates {
		if addr, perr := netip.ParseAddr(cand); perr == nil && !addr.IsUnspecified() {
			return addr.Unmap().String(), port
		}
	}
	if addr, perr := netip.ParseAddr(remoteIP); perr == nil && !addr.IsUnspecified() {
		return addr.Unmap().String(), port
	}
	return "127.0.0.1", port
}

func sanitizeRequestHost(rawHost string) string {
	host := strings.TrimSpace(rawHost)
	if host == "" || len(host) > 253 || strings.ContainsAny(host, "/\\@?# \t\r\n") {
		return "127.0.0.1:8080"
	}
	return host
}

func requestRelayWSURL(r *http.Request) string {
	scheme := "ws"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "wss"
	}
	host := sanitizeRequestHost(r.Host)
	return fmt.Sprintf("%s://%s/ws/hbbr", scheme, host)
}

func (cs *CloudServer) handleRoot(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html") {
		cs.handlePWAIndex(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"service":   "PulseDesk Global Signaling, Blind Relay & Mobile PWA",
		"status":    "online",
		"region":    cs.cfg.RegionLabel,
		"version":   cs.cfg.Version,
		"endpoints": []string{"/app", "/status", "/geo", "/ws/nat", "/ws/hbbs", "/ws/hbbr", "/ws/cn-hbbs", "/ws/cn-hbbr"},
	})
}

func (cs *CloudServer) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func (cs *CloudServer) handleStatus(w http.ResponseWriter, r *http.Request) {
	snap := cs.hbbs.StatsSnapshot()
	snap["region"] = cs.cfg.RegionLabel
	snap["transport"] = "websocket"
	snap["activeRelays"] = cs.hbbr.ActiveSessions.Load()
	snap["relayedBytes"] = cs.hbbr.RelayedBytes.Load()
	snap["activeBridges"] = cs.bridgeTotal.Load()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(snap)
}

func (cs *CloudServer) handleGeo(w http.ResponseWriter, r *http.Request) {
	remoteIP, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remoteIP = strings.TrimSpace(r.RemoteAddr)
	}
	_, remoteIsDirectPublic := protocol.IsMainlandChinaIP(remoteIP)

	clientIP, _ := extractClientEndpoint(r)
	country := ""
	if !remoteIsDirectPublic {
		for _, hdr := range []string{"X-AppEngine-Country", "CF-IPCountry", "X-Country-Code"} {
			v := strings.ToUpper(strings.TrimSpace(r.Header.Get(hdr)))
			if len(v) == 2 && v != "ZZ" && v != "XX" {
				country = v
				break
			}
		}
	}

	isCN, isPub := protocol.IsMainlandChinaIP(clientIP)
	if country == "CN" {
		isCN = true
	} else if country != "" {
		isCN = false
	} else if !isPub {
		country = "PRIVATE"
	} else if isCN {
		country = "CN"
	} else {
		country = "GLOBAL"
	}

	rec := "global"
	if isCN {
		rec = "cn"
	}

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(protocol.GeoReply{
		OK:              true,
		ObservedIP:      clientIP,
		Country:         country,
		IsMainlandChina: isCN,
		RecommendedNode: rec,
	})
}

func (cs *CloudServer) handleWSNAT(w http.ResponseWriter, r *http.Request) {
	clientIP, clientPort := extractClientEndpoint(r)
	override := net.JoinHostPort(clientIP, strconv.Itoa(clientPort))
	wsConn, err := protocol.UpgradeWebSocketStream(w, r, override)
	if err != nil {
		return
	}
	defer wsConn.Close()
	raw, _ := json.Marshal(protocol.NatReply{ObservedIP: clientIP, ObservedPort: clientPort})
	_ = wsConn.SetWriteDeadline(time.Now().Add(4 * time.Second))
	if err := protocol.WriteFrame(wsConn, protocol.MsgJSON, raw); err != nil {
		return
	}
	_ = wsConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _ = io.Copy(io.Discard, wsConn)
}

func (cs *CloudServer) handleWSHBBS(w http.ResponseWriter, r *http.Request) {
	clientIP, clientPort := extractClientEndpoint(r)
	override := net.JoinHostPort(clientIP, strconv.Itoa(clientPort))
	wsConn, err := protocol.UpgradeWebSocketStream(w, r, override)
	if err != nil {
		return
	}
	relayURL := requestRelayWSURL(r)
	cs.hbbs.HandleStream(wsConn, clientIP, clientPort, relayURL)
}

func (cs *CloudServer) handleWSHBBR(w http.ResponseWriter, r *http.Request) {
	clientIP, clientPort := extractClientEndpoint(r)
	override := net.JoinHostPort(clientIP, strconv.Itoa(clientPort))
	wsConn, err := protocol.UpgradeWebSocketStream(w, r, override)
	if err != nil {
		return
	}
	cs.hbbr.HandleStream(wsConn, clientIP)
}
