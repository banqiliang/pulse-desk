package server

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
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

const (
	maxGlobalBridges = 1024
	maxPerIPBridges  = 16
)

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

	h := sha256.New()
	h.Write([]byte(cs.cfg.Version))
	h.Write(pwaIndexHTML)
	h.Write(pwaAppJS)
	digest := hex.EncodeToString(h.Sum(nil))[:10]
	cacheName := fmt.Sprintf("pulsedesk-pwa-%s-%s", cs.cfg.Version, digest)
	rendered := strings.Replace(string(pwaServiceWorkerJS), "__PULSEDESK_CACHE_NAME__", cacheName, 1)
	_, _ = w.Write([]byte(rendered))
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

func isSameHostOrigin(r *http.Request) bool {
	orig := strings.TrimSpace(r.Header.Get("Origin"))
	if orig == "" {
		return true
	}
	u, err := url.Parse(orig)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, strings.TrimSpace(r.Host))
}

func (cs *CloudServer) acquireBridgeSlot(ip string) bool {
	cs.bridgeMu.Lock()
	defer cs.bridgeMu.Unlock()
	if cs.bridgeTotal.Load() >= maxGlobalBridges || cs.bridgeByIP[ip] >= maxPerIPBridges {
		return false
	}
	cs.bridgeByIP[ip]++
	cs.bridgeTotal.Add(1)
	return true
}

func (cs *CloudServer) releaseBridgeSlot(ip string) {
	cs.bridgeMu.Lock()
	defer cs.bridgeMu.Unlock()
	if cur := cs.bridgeByIP[ip]; cur <= 1 {
		delete(cs.bridgeByIP, ip)
	} else {
		cs.bridgeByIP[ip] = cur - 1
	}
	cs.bridgeTotal.Add(-1)
}

func (cs *CloudServer) servePinnedTCPBridge(w http.ResponseWriter, r *http.Request, targetTCPAddr string, isRelay bool) {
	target := strings.TrimSpace(targetTCPAddr)
	if target == "" {
		http.Error(w, "bridge not configured", http.StatusNotFound)
		return
	}
	if !isSameHostOrigin(r) {
		http.Error(w, "forbidden cross-origin websocket bridge", http.StatusForbidden)
		return
	}
	clientIP, clientPort := extractClientEndpoint(r)
	if !cs.acquireBridgeSlot(clientIP) {
		http.Error(w, "too many concurrent bridge connections", http.StatusTooManyRequests)
		return
	}
	defer cs.releaseBridgeSlot(clientIP)

	override := net.JoinHostPort(clientIP, strconv.Itoa(clientPort))
	wsConn, err := protocol.UpgradeWebSocketStream(w, r, override)
	if err != nil {
		return
	}
	defer wsConn.Close()

	upConn, err := net.DialTimeout("tcp", target, 6*time.Second)
	if err != nil {
		return
	}
	defer upConn.Close()
	if tc, ok := upConn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
		_ = tc.SetKeepAlive(true)
		_ = tc.SetKeepAlivePeriod(30 * time.Second)
	}

	readIdle := 120 * time.Second
	if isRelay {
		readIdle = 180 * time.Second
	}
	var sessTB *tokenBucket
	if isRelay {
		sessTB = newTokenBucket(cs.cfg.LimitMbps)
	}

	pipeSide := func(dst, src net.Conn) {
		buf := make([]byte, 32*1024)
		for {
			_ = src.SetReadDeadline(time.Now().Add(readIdle))
			n, rerr := src.Read(buf)
			if n > 0 {
				if sessTB != nil {
					sessTB.Wait(n)
					cs.hbbr.globalTB.Wait(n)
				}
				_ = dst.SetWriteDeadline(time.Now().Add(30 * time.Second))
				if _, werr := dst.Write(buf[:n]); werr != nil {
					return
				}
				if isRelay {
					cs.hbbr.RelayedBytes.Add(int64(n))
				}
			}
			if rerr != nil {
				return
			}
		}
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		pipeSide(upConn, wsConn)
		_ = upConn.Close()
	}()
	go func() {
		defer wg.Done()
		pipeSide(wsConn, upConn)
		_ = wsConn.Close()
	}()
	wg.Wait()
}

func (cs *CloudServer) handleWSCNHBBS(w http.ResponseWriter, r *http.Request) {
	cs.servePinnedTCPBridge(w, r, cs.cfg.CNBridgeHBBS, false)
}

func (cs *CloudServer) handleWSCNHBBR(w http.ResponseWriter, r *http.Request) {
	cs.servePinnedTCPBridge(w, r, cs.cfg.CNBridgeHBBR, true)
}
