package client

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"pulsedesk/internal/protocol"
)

type HostOptions struct {
	RootDir       string
	AllowFullFS   bool
	DirectPort    int
	AllowTerminal bool
	AllowTunnel   bool
	FixedPass     string
	FPS           int
	Quality       int
	Ephemeral     bool
	Server        string
	Relay         string
	ServerKey     string
	AlwaysRelay   bool
}

type ActivityEntry struct {
	TimeMs  int64  `json:"timeMs"`
	Level   string `json:"level"` // "info" | "warn" | "ok"
	Message string `json:"message"`
}

type hostActiveSession struct {
	id        string
	remoteIP  string
	transport string
	mode      string
	econn     *protocol.EncryptedConn
	paused    atomic.Bool
	fps       atomic.Int32
	quality   atomic.Int32
	keyframe  chan struct{}
	termMgr   *TerminalManager
	tunHost   *TunnelHost
	fsJail    *PathJail
	closeOnce sync.Once
	closedCh  chan struct{}
}

func (s *hostActiveSession) close(sendKick bool, reason string) {
	s.closeOnce.Do(func() {
		if sendKick {
			_ = s.econn.WriteJSON(protocol.SessionEnvelope{
				Type:    "host.kick",
				Payload: map[string]any{"message": reason},
			})
		}
		close(s.closedCh)
		s.termMgr.CloseAll()
		s.tunHost.CloseAll()
		s.fsJail.CleanupUploads()
		_ = s.econn.Close()
	})
}

type failBucket struct {
	count int
	until time.Time
}

type HostEngine struct {
	cfgStore *ConfigStore
	id       Identity
	rc       *RendezvousClient
	capturer *ScreenCapturer
	directLn net.Listener

	mu            sync.Mutex
	tempPass      string
	fixedPass     string
	viewOnly      bool
	paused        bool
	allowTerminal bool
	allowTunnel   bool
	allowFullFS   bool
	rootDir       string
	defaultFPS    int
	defaultQual   int
	hostname      string
	sessions      map[string]*hostActiveSession
	fails         map[string]*failBucket
	activities    []ActivityEntry
	onStateChange func()
	stopOnce      sync.Once
}

func NewHostEngine(opts HostOptions, cfgStore *ConfigStore) (*HostEngine, error) {
	if opts.FPS < 1 || opts.FPS > 30 {
		opts.FPS = 12
	}
	if opts.Quality < 25 || opts.Quality > 95 {
		opts.Quality = 68
	}
	hn, _ := os.Hostname()
	if hn == "" {
		hn = "PulseDesk-Host"
	}

	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", opts.DirectPort))
	if err != nil {
		// Fallback to ephemeral port if requested port is busy
		ln, err = net.Listen("tcp", ":0")
		if err != nil {
			return nil, fmt.Errorf("listen direct port: %w", err)
		}
	}
	actualPort := ln.Addr().(*net.TCPAddr).Port

	he := &HostEngine{
		cfgStore:      cfgStore,
		id:            cfgStore.Identity(),
		capturer:      NewScreenCapturer(),
		directLn:      ln,
		tempPass:      protocol.GeneratePass6(),
		fixedPass:     strings.TrimSpace(opts.FixedPass),
		allowTerminal: opts.AllowTerminal,
		allowTunnel:   opts.AllowTunnel,
		allowFullFS:   opts.AllowFullFS,
		rootDir:       opts.RootDir,
		defaultFPS:    opts.FPS,
		defaultQual:   opts.Quality,
		hostname:      hn,
		sessions:      make(map[string]*hostActiveSession),
		fails:         make(map[string]*failBucket),
		activities:    []ActivityEntry{},
	}

	he.rc = NewRendezvousClient(
		he.id,
		actualPort,
		he.handleIncomingPush,
		func(connected bool, natType string, cert []byte, errMsg string) {
			if connected {
				he.logEvent("ok", "已连接至 VPS 信令服务器 (NAT: "+natType+")")
			} else if errMsg != "" {
				he.logEvent("warn", errMsg)
			}
			he.notify()
		},
	)

	go he.acceptDirectLoop()
	cfg := cfgStore.Config()
	if cfg.IDServer != "" {
		he.rc.Start(cfg.IDServer, cfg.RelayServer, cfg.ServerKey)
	}
	he.logEvent("info", fmt.Sprintf("本机直连监听端口 %d · 识别码 %s", actualPort, protocol.FormatID(he.id.ID)))
	return he, nil
}

func (he *HostEngine) SetOnStateChange(fn func()) {
	he.mu.Lock()
	he.onStateChange = fn
	he.mu.Unlock()
}

func (he *HostEngine) notify() {
	he.mu.Lock()
	fn := he.onStateChange
	he.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (he *HostEngine) DirectPort() int {
	if he.directLn == nil {
		return 0
	}
	return he.directLn.Addr().(*net.TCPAddr).Port
}

func (he *HostEngine) Rendezvous() *RendezvousClient {
	return he.rc
}

func (he *HostEngine) Identity() Identity {
	return he.id
}

func (he *HostEngine) logEvent(level, msg string) {
	he.mu.Lock()
	he.activities = append([]ActivityEntry{{TimeMs: time.Now().UnixMilli(), Level: level, Message: msg}}, he.activities...)
	if len(he.activities) > 30 {
		he.activities = he.activities[:30]
	}
	he.mu.Unlock()
}

func (he *HostEngine) StatusSnapshot() map[string]any {
	connected, srv, relay, natType, lastErr, _ := he.rc.State()
	cfg := he.cfgStore.Config()

	he.mu.Lock()
	defer he.mu.Unlock()

	active := make([]map[string]any, 0, len(he.sessions))
	for _, s := range he.sessions {
		active = append(active, map[string]any{
			"id":        s.id,
			"remoteIp":  s.remoteIP,
			"transport": s.transport,
			"mode":      s.mode,
		})
	}
	acts := append([]ActivityEntry{}, he.activities...)

	return map[string]any{
		"deviceId":        he.id.ID,
		"deviceIdDisplay": protocol.FormatID(he.id.ID),
		"hostname":        he.hostname,
		"os":              runtime.GOOS,
		"arch":            runtime.GOARCH,
		"captureMode":     he.capturer.Mode(),
		"directPort":      he.DirectPort(),
		"tempPass":        he.tempPass,
		"hasFixedPass":    he.fixedPass != "",
		"viewOnly":        he.viewOnly,
		"paused":          he.paused,
		"allowTerminal":   he.allowTerminal,
		"allowTunnel":     he.allowTunnel,
		"allowFullFs":     he.allowFullFS,
		"rootDir":         he.rootDir,
		"fps":             he.defaultFPS,
		"quality":         he.defaultQual,
		"serverConnected": connected,
		"idServer":        srv,
		"relayServer":     relay,
		"serverKey":       cfg.ServerKey,
		"alwaysRelay":     cfg.AlwaysRelay,
		"natType":         natType,
		"serverError":     lastErr,
		"activeSessions":  active,
		"activities":      acts,
		"favorites":       cfg.Favorites,
		"recents":         cfg.Recents,
	}
}

func (he *HostEngine) RefreshTempPass() string {
	he.mu.Lock()
	he.tempPass = protocol.GeneratePass6()
	he.fails = make(map[string]*failBucket)
	p := he.tempPass
	he.mu.Unlock()
	he.logEvent("info", "已刷新临时访问密码")
	he.notify()
	return p
}

func (he *HostEngine) SetFixedPass(p string) {
	he.mu.Lock()
	he.fixedPass = strings.TrimSpace(p)
	he.fails = make(map[string]*failBucket)
	has := he.fixedPass != ""
	he.mu.Unlock()
	if has {
		he.logEvent("info", "已更新固定无人值守密码 (仅驻留内存)")
	} else {
		he.logEvent("info", "已清除固定访问密码")
	}
	he.notify()
}

func (he *HostEngine) SetFlags(viewOnly, paused, allowTerminal, allowTunnel *bool) {
	he.mu.Lock()
	if viewOnly != nil {
		he.viewOnly = *viewOnly
	}
	if paused != nil {
		he.paused = *paused
	}
	if allowTerminal != nil {
		he.allowTerminal = *allowTerminal
	}
	if allowTunnel != nil {
		he.allowTunnel = *allowTunnel
	}
	vo := he.viewOnly
	at := he.allowTerminal
	au := he.allowTunnel
	list := make([]*hostActiveSession, 0, len(he.sessions))
	for _, s := range he.sessions {
		list = append(list, s)
	}
	he.mu.Unlock()

	for _, s := range list {
		_ = s.econn.WriteJSON(protocol.SessionEnvelope{
			Type: "host.updateCaps",
			Payload: map[string]any{
				"viewOnly": vo,
				"capabilities": map[string]bool{
					"terminal": at,
					"tunnel":   au,
					"files":    true,
					"control":  !vo,
				},
			},
		})
	}
	he.notify()
}

func (he *HostEngine) KickAll(reason string) int {
	if reason == "" {
		reason = "被控端已手动断开所有远程会话"
	}
	he.mu.Lock()
	list := make([]*hostActiveSession, 0, len(he.sessions))
	for k, s := range he.sessions {
		list = append(list, s)
		delete(he.sessions, k)
	}
	he.mu.Unlock()
	for _, s := range list {
		s.close(true, reason)
	}
	if len(list) > 0 {
		he.logEvent("warn", fmt.Sprintf("已断开 %d 个远程会话", len(list)))
	}
	he.notify()
	return len(list)
}

func (he *HostEngine) UpdateServerConfig(idServer, relayServer, serverKey string, alwaysRelay bool, fixedPass *string) {
	if fixedPass != nil {
		he.SetFixedPass(*fixedPass)
	}
	cfg := he.cfgStore.UpdateServer(idServer, relayServer, serverKey, alwaysRelay)
	he.rc.Stop()
	if cfg.IDServer != "" {
		he.rc.Start(cfg.IDServer, cfg.RelayServer, cfg.ServerKey)
	}
	he.logEvent("info", "已保存 VPS 服务器配置并重新连接")
	he.notify()
}

func (he *HostEngine) Stop() {
	he.stopOnce.Do(func() {
		he.KickAll("被控端程序已退出")
		he.rc.Stop()
		if he.directLn != nil {
			_ = he.directLn.Close()
		}
		if he.capturer != nil {
			he.capturer.Close()
		}
	})
}

func (he *HostEngine) acceptDirectLoop() {
	for {
		conn, err := he.directLn.Accept()
		if err != nil {
			return
		}
		go he.servePeerConn(conn, "direct")
	}
}

func (he *HostEngine) handleIncomingPush(inc protocol.IncomingSessionPush) {
	_, srv, cfgRelay, _, _, _ := he.rc.State()
	idHost, _ := parseServerHostPort(srv, 21116)
	relayAddr := resolveRelayAddr(inc.RelayServer, cfgRelay, idHost)
	cfg := he.cfgStore.Config()
	conn, err := dialRelayAndJoin(relayAddr, cfg.ServerKey, inc.SessionUUID)
	if err != nil {
		// Silent drop when controller succeeded via direct LAN/P2P instead
		if inc.Mode == "relay" {
			log.Printf("[host] relay join failed: %v", err)
		}
		return
	}
	he.servePeerConn(conn, "relay")
}

func (he *HostEngine) isLocked(ip string) bool {
	he.mu.Lock()
	defer he.mu.Unlock()
	fb := he.fails[ip]
	if fb == nil {
		return false
	}
	if time.Now().After(fb.until) {
		delete(he.fails, ip)
		return false
	}
	return fb.count >= 5
}

func (he *HostEngine) recordFail(ip string) {
	he.mu.Lock()
	defer he.mu.Unlock()
	fb := he.fails[ip]
	if fb == nil || time.Now().After(fb.until) {
		fb = &failBucket{until: time.Now().Add(5 * time.Minute)}
		he.fails[ip] = fb
	}
	fb.count++
	fb.until = time.Now().Add(5 * time.Minute)
}

func (he *HostEngine) clearFail(ip string) {
	he.mu.Lock()
	delete(he.fails, ip)
	he.mu.Unlock()
}

func (he *HostEngine) servePeerConn(raw net.Conn, transport string) {
	remoteIP, _, _ := net.SplitHostPort(raw.RemoteAddr().String())
	_, _, _, _, _, signedCert := he.rc.State()

	passSalt := protocol.RandomBytes(16)
	econn, transcript, err := protocol.HandshakeAsHost(raw, he.id.ID, he.id.PrivateKey(), signedCert, passSalt)
	if err != nil {
		_ = raw.Close()
		return
	}

	// Authenticate via PBKDF2 HMAC proof inside E2EE channel
	_ = econn.SetReadDeadline(time.Now().Add(15 * time.Second))
	mt, rawAuth, err := econn.ReadFrame(protocol.MaxSignalingFrame)
	if err != nil || mt != protocol.MsgJSON {
		_ = econn.Close()
		return
	}
	var env protocol.SessionEnvelope
	if json.Unmarshal(rawAuth, &env) != nil || env.Type != "auth.proof" {
		_ = econn.Close()
		return
	}

	proofB64 := protocol.PayloadString(env.Payload, "proof")
	proof, err := base64.StdEncoding.DecodeString(proofB64)
	mode := protocol.PayloadString(env.Payload, "mode")
	if mode == "" {
		mode = "desktop"
	}

	he.mu.Lock()
	paused := he.paused
	tempPass := he.tempPass
	fixedPass := he.fixedPass
	viewOnly := he.viewOnly
	allowTerm := he.allowTerminal
	allowTun := he.allowTunnel
	he.mu.Unlock()

	if paused {
		_ = econn.WriteJSON(protocol.SessionEnvelope{Type: "auth.result", Payload: map[string]any{"ok": false, "error": "被控端已暂停接受新连接"}})
		_ = econn.Close()
		return
	}
	if he.isLocked(remoteIP) {
		_ = econn.WriteJSON(protocol.SessionEnvelope{Type: "auth.result", Payload: map[string]any{"ok": false, "error": "密码错误次数过多，已锁定 5 分钟"}})
		_ = econn.Close()
		return
	}

	ok := false
	if err == nil && len(proof) > 0 {
		if tk, terr := protocol.DerivePassKey(tempPass, passSalt); terr == nil && protocol.VerifyAuthProof(tk, transcript, proof) {
			ok = true
		}
		if !ok && fixedPass != "" {
			if fk, ferr := protocol.DerivePassKey(fixedPass, passSalt); ferr == nil && protocol.VerifyAuthProof(fk, transcript, proof) {
				ok = true
			}
		}
	}
	if !ok {
		he.recordFail(remoteIP)
		he.logEvent("warn", fmt.Sprintf("拒绝来自 %s 的错误密码尝试 (%s)", remoteIP, transport))
		he.notify()
		_ = econn.WriteJSON(protocol.SessionEnvelope{Type: "auth.result", Payload: map[string]any{"ok": false, "error": "访问密码不正确"}})
		_ = econn.Close()
		return
	}
	he.clearFail(remoteIP)
	_ = econn.SetReadDeadline(time.Time{})

	sendJSON := func(m protocol.SessionEnvelope) {
		_ = econn.WriteJSON(m)
	}
	fsJail := NewPathJail(he.rootDir, he.allowFullFS)
	termMgr := NewTerminalManager(func() bool {
		he.mu.Lock()
		v := he.allowTerminal
		he.mu.Unlock()
		return v
	}, sendJSON)
	tunHost := NewTunnelHost(func() bool {
		he.mu.Lock()
		v := he.allowTunnel
		he.mu.Unlock()
		return v
	}, sendJSON, func(streamID uint32, data []byte) error {
		return econn.WriteFrame(protocol.MsgTunnelData, protocol.PackTunnelData(streamID, data))
	})

	sess := &hostActiveSession{
		id:        "host-" + protocol.RandomHex(4),
		remoteIP:  remoteIP,
		transport: transport,
		mode:      mode,
		econn:     econn,
		keyframe:  make(chan struct{}, 1),
		termMgr:   termMgr,
		tunHost:   tunHost,
		fsJail:    fsJail,
		closedCh:  make(chan struct{}),
	}
	sess.fps.Store(int32(he.defaultFPS))
	sess.quality.Store(int32(he.defaultQual))
	if mode == "files" || mode == "terminal" || mode == "tunnel" {
		sess.paused.Store(true)
	}

	he.mu.Lock()
	he.sessions[sess.id] = sess
	he.mu.Unlock()

	_ = econn.WriteJSON(protocol.SessionEnvelope{
		Type: "auth.result",
		Payload: map[string]any{
			"ok":       true,
			"hostname": he.hostname,
			"os":       runtime.GOOS,
			"arch":     runtime.GOARCH,
			"width":    he.capturer.Width(),
			"height":   he.capturer.Height(),
			"viewOnly": viewOnly || mode == "view",
			"capabilities": map[string]bool{
				"terminal": allowTerm,
				"tunnel":   allowTun,
				"files":    true,
				"control":  !viewOnly && mode != "view",
			},
		},
	})

	he.logEvent("ok", fmt.Sprintf("主控端 %s 已建立 E2EE 会话 (%s / %s)", remoteIP, transport, mode))
	he.notify()

	defer func() {
		he.mu.Lock()
		delete(he.sessions, sess.id)
		he.mu.Unlock()
		sess.close(false, "")
		he.logEvent("info", fmt.Sprintf("主控端 %s 已断开连接", remoteIP))
		he.notify()
	}()

	go he.captureLoop(sess)

	for {
		mt, payload, err := econn.ReadFrame(protocol.MaxSessionFrame)
		if err != nil {
			return
		}
		if mt == protocol.MsgTunnelData {
			sid, chunk, err := protocol.UnpackTunnelData(payload)
			if err == nil {
				tunHost.HandleData(sid, chunk)
			}
			continue
		}
		if mt != protocol.MsgJSON {
			continue
		}
		var msg protocol.SessionEnvelope
		if json.Unmarshal(payload, &msg) != nil {
			continue
		}
		switch {
		case msg.Type == "session.bye":
			return
		case msg.Type == "ping":
			sendJSON(protocol.SessionEnvelope{Type: "pong", ReqID: msg.ReqID, Payload: map[string]any{"ts": protocol.PayloadFloat(msg.Payload, "ts", 0)}})
		case msg.Type == "desktop.pause":
			sess.paused.Store(true)
		case msg.Type == "desktop.resume":
			sess.paused.Store(false)
			select {
			case sess.keyframe <- struct{}{}:
			default:
			}
		case msg.Type == "desktop.keyframe":
			select {
			case sess.keyframe <- struct{}{}:
			default:
			}
		case msg.Type == "desktop.config":
			if f := int(protocol.PayloadFloat(msg.Payload, "fps", 0)); f >= 1 && f <= 30 {
				sess.fps.Store(int32(f))
			}
			if q := int(protocol.PayloadFloat(msg.Payload, "quality", 0)); q >= 25 && q <= 95 {
				sess.quality.Store(int32(q))
			}
		case msg.Type == "input.mouse":
			if he.canControl(sess) {
				InjectMouse(
					protocol.PayloadString(msg.Payload, "op"),
					protocol.PayloadFloat(msg.Payload, "nx", 0),
					protocol.PayloadFloat(msg.Payload, "ny", 0),
					protocol.PayloadString(msg.Payload, "button"),
					protocol.PayloadFloat(msg.Payload, "deltaY", 0),
					he.capturer.Width(),
					he.capturer.Height(),
				)
			}
		case msg.Type == "input.key":
			if he.canControl(sess) {
				InjectKey(
					protocol.PayloadString(msg.Payload, "op"),
					protocol.PayloadString(msg.Payload, "key"),
					protocol.PayloadString(msg.Payload, "text"),
				)
			}
		case msg.Type == "input.text":
			if he.canControl(sess) {
				txt := protocol.PayloadString(msg.Payload, "text")
				if txt != "" {
					InjectKey("text", "", txt)
				}
			}
		case msg.Type == "input.shortcut":
			if he.canControl(sess) {
				InjectAction(protocol.PayloadString(msg.Payload, "action"))
			}
		case msg.Type == "clipboard.set":
			if he.canControl(sess) {
				txt := protocol.PayloadString(msg.Payload, "text")
				if err := WriteClipboard(txt); err == nil {
					sendJSON(protocol.SessionEnvelope{Type: "clipboard.ack", ReqID: msg.ReqID, Payload: map[string]any{"ok": true}})
				} else {
					sendJSON(protocol.SessionEnvelope{Type: "clipboard.ack", ReqID: msg.ReqID, Payload: map[string]any{"ok": false, "error": err.Error()}})
				}
			}
		case strings.HasPrefix(msg.Type, "fs."):
			fsJail.HandleMessage(msg, sendJSON)
		case strings.HasPrefix(msg.Type, "term."):
			termMgr.HandleMessage(msg)
		case strings.HasPrefix(msg.Type, "tunnel."):
			tunHost.HandleControl(msg)
		}
	}
}

func (he *HostEngine) canControl(sess *hostActiveSession) bool {
	if sess.mode == "view" {
		return false
	}
	he.mu.Lock()
	vo := he.viewOnly
	he.mu.Unlock()
	return !vo
}

func (he *HostEngine) captureLoop(sess *hostActiveSession) {
	var seq uint32
	for {
		fps := int(sess.fps.Load())
		if fps < 1 {
			fps = 1
		}
		interval := time.Second / time.Duration(fps)

		select {
		case <-sess.closedCh:
			return
		case <-sess.keyframe:
		case <-time.After(interval):
		}

		if sess.paused.Load() {
			continue
		}
		q := int(sess.quality.Load())
		jpg, w, h, err := he.capturer.CaptureJPEG(q)
		if err != nil || len(jpg) == 0 {
			continue
		}
		seq++
		frame := protocol.PackScreenFrame(protocol.FrameTypeJPEG, 0, protocol.FlagKeyframe, uint16(w), uint16(h), seq, jpg)
		if err := sess.econn.WriteFrame(protocol.MsgScreenFrame, frame); err != nil {
			return
		}
	}
}
