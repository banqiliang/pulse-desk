package server

import (
	_ "embed"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"pulsedesk/internal/protocol"
)

//go:embed pwa/index.html
var pwaIndexHTML []byte

//go:embed pwa/pwa.js
var pwaAppJS []byte

//go:embed pwa/sw.js
var pwaServiceWorkerJS []byte

//go:embed pwa/icon-192.png
var pwaIcon192 []byte

//go:embed pwa/icon-512.png
var pwaIcon512 []byte

func setPWASecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set(
		"Content-Security-Policy",
		"default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; media-src 'self' blob:; connect-src 'self' ws: wss:; worker-src 'self'; frame-ancestors 'none'",
	)
}

func (cs *CloudServer) handlePWAIndex(w http.ResponseWriter, r *http.Request) {
	setPWASecurityHeaders(w)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(pwaIndexHTML)
}

func (cs *CloudServer) handlePWAJS(w http.ResponseWriter, r *http.Request) {
	setPWASecurityHeaders(w)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	_, _ = w.Write(pwaAppJS)
}

func (cs *CloudServer) handlePWASW(w http.ResponseWriter, r *http.Request) {
	setPWASecurityHeaders(w)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Service-Worker-Allowed", "/")
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	_, _ = w.Write(pwaServiceWorkerJS)
}

func (cs *CloudServer) handlePWAIcon192(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(pwaIcon192)
}

func (cs *CloudServer) handlePWAIcon512(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(pwaIcon512)
}

func (cs *CloudServer) handlePWAManifest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"name":             "PulseDesk 移动与桌面远控",
		"short_name":       "PulseDesk",
		"description":      "双区智能分流端到端加密远程桌面与手机远控",
		"start_url":        "/app",
		"scope":            "/",
		"display":          "standalone",
		"orientation":      "any",
		"background_color": "#0c1117",
		"theme_color":      "#0c1117",
		"icons": []map[string]any{
			{"src": "/icon-192.png", "sizes": "192x192", "type": "image/png", "purpose": "any maskable"},
			{"src": "/icon-512.png", "sizes": "512x512", "type": "image/png", "purpose": "any maskable"},
		},
	})
}

func (cs *CloudServer) handlePWAConfig(w http.ResponseWriter, r *http.Request) {
	cnAvail := strings.TrimSpace(cs.cfg.CNBridgeHBBS) != "" && strings.TrimSpace(cs.cfg.CNBridgeHBBR) != ""
	pubKey := ""
	if cs.cfg.ServerKey != "" {
		pubKey = cs.cfg.ServerKey
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":          true,
		"version":     cs.cfg.Version,
		"region":      cs.cfg.RegionLabel,
		"globalKey":   pubKey,
		"cnAvailable": cnAvail,
		"cnKey":       strings.TrimSpace(cs.cfg.CNBridgeKey),
	})
}

func (cs *CloudServer) servePinnedTCPBridge(w http.ResponseWriter, r *http.Request, targetTCPAddr string) {
	target := strings.TrimSpace(targetTCPAddr)
	if target == "" {
		http.Error(w, "bridge not configured", http.StatusNotFound)
		return
	}
	clientIP, clientPort := extractClientEndpoint(r)
	override := net.JoinHostPort(clientIP, strconv.Itoa(clientPort))
	wsConn, err := protocol.UpgradeWebSocketStream(w, r, override)
	if err != nil {
		http.Error(w, "websocket upgrade required", http.StatusUpgradeRequired)
		return
	}
	defer wsConn.Close()

	upConn, err := net.DialTimeout("tcp", target, 6*time.Second)
	if err != nil {
		return
	}
	defer upConn.Close()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(upConn, wsConn)
		_ = upConn.Close()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(wsConn, upConn)
		_ = wsConn.Close()
	}()
	wg.Wait()
}

func (cs *CloudServer) handleWSCNHBBS(w http.ResponseWriter, r *http.Request) {
	cs.servePinnedTCPBridge(w, r, cs.cfg.CNBridgeHBBS)
}

func (cs *CloudServer) handleWSCNHBBR(w http.ResponseWriter, r *http.Request) {
	cs.servePinnedTCPBridge(w, r, cs.cfg.CNBridgeHBBR)
}
