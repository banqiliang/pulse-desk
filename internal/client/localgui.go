package client

import (
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"pulsedesk/internal/protocol"
)

//go:embed ui/index.html
var uiIndexHTML []byte

//go:embed ui/app.js
var uiAppJS []byte

//go:embed ui/icon-192.png
var uiIconPNG []byte

type LocalGUI struct {
	host       *HostEngine
	ctrl       *ControllerManager
	token      string
	addr       string
	port       int
	srv        *http.Server
	exitFn     func()
	wsMu       sync.Mutex
	wsAttached map[string]bool
}

func StartLocalGUI(host *HostEngine, ctrl *ControllerManager, exitFn func()) (*LocalGUI, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	g := &LocalGUI{
		host:       host,
		ctrl:       ctrl,
		token:      protocol.RandomHex(32),
		addr:       addr,
		port:       port,
		exitFn:     exitFn,
		wsAttached: make(map[string]bool),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", g.handleIndex)
	mux.HandleFunc("/app.js", g.handleJS)
	mux.HandleFunc("/local/icon.png", g.handleIcon)
	mux.HandleFunc("/favicon.ico", g.handleIcon)
	mux.HandleFunc("/manifest.webmanifest", g.handleManifest)

	mux.HandleFunc("/local/status", g.withAuth(g.handleStatus))
	mux.HandleFunc("/local/pass/refresh", g.withAuth(g.handlePassRefresh))
	mux.HandleFunc("/local/pass/fixed", g.withAuth(g.handlePassFixed))
	mux.HandleFunc("/local/flags", g.withAuth(g.handleFlags))
	mux.HandleFunc("/local/kick", g.withAuth(g.handleKick))
	mux.HandleFunc("/local/server", g.withAuth(g.handleServerConfig))
	mux.HandleFunc("/local/favorites", g.withAuth(g.handleFavorites))
	mux.HandleFunc("/local/online", g.withAuth(g.handleOnlineQuery))
	mux.HandleFunc("/local/connect", g.withAuth(g.handleConnect))
	mux.HandleFunc("/local/disconnect", g.withAuth(g.handleDisconnect))
	mux.HandleFunc("/local/tunnel/add", g.withAuth(g.handleTunnelAdd))
	mux.HandleFunc("/local/tunnel/remove", g.withAuth(g.handleTunnelRemove))
	mux.HandleFunc("/local/tunnel/list", g.withAuth(g.handleTunnelList))
	mux.HandleFunc("/local/exit", g.withAuth(g.handleExit))
	mux.HandleFunc("/local/ws/session", g.handleWS)

	g.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = g.srv.Serve(ln)
	}()
	return g, nil
}

func (g *LocalGUI) URL() string {
	return fmt.Sprintf("http://%s/#token=%s", g.addr, g.token)
}

func (g *LocalGUI) Addr() string {
	return g.addr
}

func (g *LocalGUI) Token() string {
	return g.token
}

func (g *LocalGUI) Close() {
	if g.srv != nil {
		_ = g.srv.Close()
	}
}

func (g *LocalGUI) validHost(r *http.Request) bool {
	h := r.Host
	return h == g.addr || h == fmt.Sprintf("localhost:%d", g.port)
}

func (g *LocalGUI) validOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	return o == "http://"+g.addr || o == fmt.Sprintf("http://localhost:%d", g.port)
}

func (g *LocalGUI) validToken(got string) bool {
	got = strings.TrimSpace(got)
	return len(got) == len(g.token) && subtle.ConstantTimeCompare([]byte(got), []byte(g.token)) == 1
}

func (g *LocalGUI) setSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self' ws://127.0.0.1:* ws://localhost:*; frame-ancestors 'none'")
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (g *LocalGUI) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		g.setSecurityHeaders(w)
		if !g.validHost(r) || !g.validOrigin(r) {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "禁止跨站访问本地控制台"})
			return
		}
		if !g.validToken(r.Header.Get("X-Local-Token")) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "本地会话令牌无效"})
			return
		}
		next(w, r)
	}
}

func (g *LocalGUI) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if !g.validHost(r) {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return
	}
	g.setSecurityHeaders(w)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(uiIndexHTML)
}

func (g *LocalGUI) handleJS(w http.ResponseWriter, r *http.Request) {
	if !g.validHost(r) {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return
	}
	g.setSecurityHeaders(w)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	_, _ = w.Write(uiAppJS)
}

func (g *LocalGUI) handleIcon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(uiIconPNG)
}

func (g *LocalGUI) handleManifest(w http.ResponseWriter, r *http.Request) {
	if !g.validHost(r) {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"name":             "PulseDesk 远控",
		"short_name":       "PulseDesk",
		"display":          "standalone",
		"background_color": "#0c1117",
		"theme_color":      "#0c1117",
		"icons": []map[string]any{
			{
				"src":   "/local/icon.png",
				"sizes": "192x192",
				"type":  "image/png",
			},
		},
	})
}

func readJSONBody(r *http.Request, dst any) error {
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64*1024))
	if err != nil {
		return err
	}
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func (g *LocalGUI) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, g.host.StatusSnapshot())
}

func (g *LocalGUI) handlePassRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
		return
	}
	p := g.host.RefreshTempPass()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "tempPass": p})
}

func (g *LocalGUI) handlePassFixed(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := readJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	g.host.SetFixedPass(req.Password)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "hasFixedPass": strings.TrimSpace(req.Password) != ""})
}

func (g *LocalGUI) handleFlags(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
		return
	}
	var req struct {
		ViewOnly      *bool `json:"viewOnly"`
		Paused        *bool `json:"paused"`
		AllowTerminal *bool `json:"allowTerminal"`
		AllowTunnel   *bool `json:"allowTunnel"`
	}
	if err := readJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	g.host.SetFlags(req.ViewOnly, req.Paused, req.AllowTerminal, req.AllowTunnel)
	writeJSON(w, http.StatusOK, g.host.StatusSnapshot())
}

func (g *LocalGUI) handleKick(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
		return
	}
	n := g.host.KickAll("被控端已手动断开所有远程会话")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "kicked": n})
}

func (g *LocalGUI) handleServerConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
		return
	}
	var req RoutingUpdate
	if err := readJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	g.host.UpdateRoutingConfig(req)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": g.host.StatusSnapshot()})
}

func (g *LocalGUI) handleFavorites(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
		return
	}
	var req struct {
		Action string `json:"action"` // "upsert" | "remove"
		ID     string `json:"id"`
		Alias  string `json:"alias"`
	}
	if err := readJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	var list []FavoriteEntry
	if req.Action == "remove" {
		list = g.host.cfgStore.RemoveFavorite(req.ID)
	} else {
		list = g.host.cfgStore.UpsertFavorite(req.ID, req.Alias, time.Now().UnixMilli())
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "favorites": list})
}

func (g *LocalGUI) handleOnlineQuery(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
		return
	}
	var req struct {
		IDs []string `json:"ids"`
	}
	if err := readJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	norm := make([]string, len(req.IDs))
	for i, id := range req.IDs {
		norm[i] = protocol.NormalizeID(id)
	}
	online, err := g.host.QueryOnlineMerged(norm)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error(), "online": make([]bool, len(norm))})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "online": online})
}

func (g *LocalGUI) handleConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
		return
	}
	var req struct {
		TargetID   string `json:"targetId"`
		Password   string `json:"password"`
		Mode       string `json:"mode"`
		ForceRelay bool   `json:"forceRelay"`
	}
	if err := readJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	cs, err := g.ctrl.Connect(req.TargetID, req.Password, req.Mode, req.ForceRelay)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	sid := cs.ID
	time.AfterFunc(15*time.Second, func() {
		g.wsMu.Lock()
		attached := g.wsAttached[sid]
		g.wsMu.Unlock()
		if !attached {
			g.ctrl.Disconnect(sid)
		}
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"sessionId": cs.ID,
		"targetId":  cs.TargetID,
		"mode":      cs.Mode,
		"transport": cs.Transport,
		"viaNode":   cs.ViaNode,
		"hostInfo":  cs.HostInfo,
	})
}

func (g *LocalGUI) handleDisconnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
		return
	}
	var req struct {
		SessionID string `json:"sessionId"`
	}
	_ = readJSONBody(r, &req)
	g.ctrl.Disconnect(req.SessionID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (g *LocalGUI) handleTunnelAdd(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
		return
	}
	var req struct {
		SessionID  string `json:"sessionId"`
		LocalPort  int    `json:"localPort"`
		TargetHost string `json:"targetHost"`
		TargetPort int    `json:"targetPort"`
	}
	if err := readJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	cs := g.ctrl.Get(req.SessionID)
	if cs == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "远程会话不存在"})
		return
	}
	info, err := cs.AddTunnel(req.LocalPort, req.TargetHost, req.TargetPort)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "tunnel": info, "tunnels": cs.ListTunnels()})
}

func (g *LocalGUI) handleTunnelRemove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
		return
	}
	var req struct {
		SessionID string `json:"sessionId"`
		ID        string `json:"id"`
	}
	_ = readJSONBody(r, &req)
	cs := g.ctrl.Get(req.SessionID)
	if cs == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "远程会话不存在"})
		return
	}
	cs.RemoveTunnel(req.ID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "tunnels": cs.ListTunnels()})
}

func (g *LocalGUI) handleTunnelList(w http.ResponseWriter, r *http.Request) {
	sid := r.URL.Query().Get("sessionId")
	cs := g.ctrl.Get(sid)
	if cs == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "远程会话不存在"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "tunnels": cs.ListTunnels()})
}

func (g *LocalGUI) handleExit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	if g.exitFn != nil {
		go func() {
			time.Sleep(150 * time.Millisecond)
			g.exitFn()
		}()
	}
}

func (g *LocalGUI) handleWS(w http.ResponseWriter, r *http.Request) {
	if !g.validHost(r) || !g.validOrigin(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if !g.validToken(r.URL.Query().Get("token")) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	sid := r.URL.Query().Get("sid")
	cs := g.ctrl.Get(sid)
	if cs == nil {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	ws, err := AcceptWebSocket(w, r)
	if err != nil {
		return
	}

	g.wsMu.Lock()
	g.wsAttached[cs.ID] = true
	g.wsMu.Unlock()

	wsDone := make(chan struct{})
	var wsDoneOnce sync.Once
	closeWSDone := func() {
		wsDoneOnce.Do(func() { close(wsDone) })
	}

	defer func() {
		closeWSDone()
		cs.SetHandlers(nil, nil, nil)
		_ = ws.Close()
		g.wsMu.Lock()
		delete(g.wsAttached, cs.ID)
		g.wsMu.Unlock()
		g.ctrl.Disconnect(cs.ID)
	}()

	// Send initial session metadata
	meta, _ := json.Marshal(protocol.SessionEnvelope{
		Type: "session.meta",
		Payload: map[string]any{
			"sessionId": cs.ID,
			"targetId":  cs.TargetID,
			"mode":      cs.Mode,
			"transport": cs.Transport,
			"viaNode":   cs.ViaNode,
			"hostInfo":  cs.HostInfo,
			"tunnels":   cs.ListTunnels(),
		},
	})
	_ = ws.WriteText(meta)

	// 1-slot conflating frame queue prevents background browser tab throttling from stalling E2EE readLoop
	frameCh := make(chan []byte, 1)
	go func() {
		for {
			select {
			case <-wsDone:
				return
			case f := <-frameCh:
				if ws.WriteBinary(f) != nil {
					_ = ws.Close()
					return
				}
			}
		}
	}()

	cs.SetHandlers(
		func(env protocol.SessionEnvelope) {
			b, err := json.Marshal(env)
			if err == nil {
				_ = ws.WriteText(b)
			}
		},
		func(frame []byte) {
			cp := append([]byte(nil), frame...)
			select {
			case frameCh <- cp:
			default:
				select {
				case <-frameCh:
				default:
				}
				select {
				case frameCh <- cp:
				default:
				}
			}
		},
		func(reason string) {
			b, _ := json.Marshal(protocol.SessionEnvelope{
				Type:    "session.closed",
				Payload: map[string]any{"reason": reason},
			})
			_ = ws.WriteText(b)
			_ = ws.Close()
			closeWSDone()
		},
	)

	if cs.Mode == "" || cs.Mode == "desktop" || cs.Mode == "view" {
		_ = cs.SendJSON(protocol.SessionEnvelope{Type: "desktop.keyframe", Payload: map[string]any{}})
	}

	// Read controller UI messages -> E2EE peer connection
	for {
		op, data, err := ws.ReadMessage(int(protocol.MaxSessionFrame))
		if err != nil {
			break
		}
		if op == 0x1 {
			var env protocol.SessionEnvelope
			if json.Unmarshal(data, &env) != nil {
				continue
			}
			if env.Type == "session.bye" {
				g.ctrl.Disconnect(cs.ID)
				break
			}
			_ = cs.SendJSON(env)
		}
	}
}
