package client

import (
	"bytes"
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
	id           string
	remoteIP     string
	transport    string
	mode         string
	econn        *protocol.EncryptedConn
	paused       atomic.Bool
	fps          atomic.Int32
	quality      atomic.Int32
	ackSupported atomic.Bool
	lastAckSeq   atomic.Uint32
	forceFull    atomic.Bool
	keyframe     chan struct{}
	termMgr      *TerminalManager
	tunHost      *TunnelHost
	fsJail       *PathJail
	closeOnce    sync.Once
	closedCh     chan struct{}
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
	cfgStore  *ConfigStore
	id        Identity
	rc        *RendezvousClient
	standbyRC *RendezvousClient
	capturer  *ScreenCapturer
	directLn  net.Listener

	mu            sync.Mutex
	decision      GeoDecision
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
		func(inc protocol.IncomingSessionPush) {
			he.handleIncomingFromNode(inc, true)
		},
		func(connected bool, natType string, cert []byte, errMsg string) {
			ep := he.PrimaryEndpoint()
			label := ep.Label
			if label == "" {
				label = "信令服务器"
			}
			if connected {
				he.logEvent("ok", fmt.Sprintf("已接入 %s (通道: %s)", label, natType))
			} else if errMsg != "" {
				he.logEvent("warn", errMsg)
			}
			he.notify()
		},
	)

	he.standbyRC = NewRendezvousClient(
		he.id,
		actualPort,
		func(inc protocol.IncomingSessionPush) {
			he.handleIncomingFromNode(inc, false)
		},
		func(connected bool, natType string, cert []byte, errMsg string) {
			if connected {
				if sec := he.SecondaryEndpoint(); sec != nil && sec.ShortLabel != "" {
					he.logEvent("info", fmt.Sprintf("跨区互通待命节点已就绪 (%s)", sec.ShortLabel))
				}
			}
			he.notify()
		},
	)

	go he.acceptDirectLoop()
	he.logEvent("info", fmt.Sprintf("本机直连监听端口 %d · 识别码 %s", actualPort, protocol.FormatID(he.id.ID)))
	he.applyRouting()
	return he, nil
}

func (he *HostEngine) applyRouting() {
	cfg := he.cfgStore.Config()
	dec := ResolveGeoRouting(cfg)

	he.mu.Lock()
	he.decision = dec
	he.mu.Unlock()

	he.rc.Stop()
	he.standbyRC.Stop()

	if dec.Primary.IDServer != "" {
		if dec.Reason != "" {
			he.logEvent("info", dec.Reason)
		}
		he.rc.Start(dec.Primary.IDServer, dec.Primary.RelayServer, dec.Primary.ServerKey)
	}
	if dec.EnableStandby && dec.Secondary != nil && dec.Secondary.IDServer != "" && dec.Secondary.IDServer != dec.Primary.IDServer {
		he.standbyRC.Start(dec.Secondary.IDServer, dec.Secondary.RelayServer, dec.Secondary.ServerKey)
	}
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

func (he *HostEngine) StandbyRendezvous() *RendezvousClient {
	return he.standbyRC
}

func (he *HostEngine) PrimaryEndpoint() ServerEndpoint {
	he.mu.Lock()
	defer he.mu.Unlock()
	return he.decision.Primary
}

func (he *HostEngine) SecondaryEndpoint() *ServerEndpoint {
	he.mu.Lock()
	defer he.mu.Unlock()
	if he.decision.Secondary == nil {
		return nil
	}
	cp := *he.decision.Secondary
	return &cp
}

func (he *HostEngine) QueryOnlineMerged(ids []string) ([]bool, error) {
	if len(ids) == 0 {
		return []bool{}, nil
	}
	type qRes struct {
		online []bool
		err    error
	}
	primCh := make(chan qRes, 1)
	go func() {
		on, err := he.rc.OnlineQuery(ids)
		primCh <- qRes{online: on, err: err}
	}()

	var stbyCh chan qRes
	if he.standbyRC != nil {
		stConn, _, _, _, _, _ := he.standbyRC.State()
		if stConn {
			stbyCh = make(chan qRes, 1)
			go func() {
				on, err := he.standbyRC.OnlineQuery(ids)
				stbyCh <- qRes{online: on, err: err}
			}()
		}
	}

	p := <-primCh
	var s qRes
	if stbyCh != nil {
		s = <-stbyCh
	}
	if p.err != nil && (stbyCh == nil || s.err != nil) {
		return nil, p.err
	}
	merged := make([]bool, len(ids))
	for i := range ids {
		if i < len(p.online) && p.online[i] {
			merged[i] = true
		}
		if i < len(s.online) && s.online[i] {
			merged[i] = true
		}
	}
	return merged, nil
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
	var standbyConnected bool
	var standbySrv string
	if he.standbyRC != nil {
		standbyConnected, standbySrv, _, _, _, _ = he.standbyRC.State()
	}
	cfg := he.cfgStore.Config()

	he.mu.Lock()
	defer he.mu.Unlock()

	dec := he.decision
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
		"deviceId":          he.id.ID,
		"deviceIdDisplay":   protocol.FormatID(he.id.ID),
		"hostname":          he.hostname,
		"os":                runtime.GOOS,
		"arch":              runtime.GOARCH,
		"captureMode":       he.capturer.Mode(),
		"directPort":        he.DirectPort(),
		"tempPass":          he.tempPass,
		"hasFixedPass":      he.fixedPass != "",
		"viewOnly":          he.viewOnly,
		"paused":            he.paused,
		"allowTerminal":     he.allowTerminal,
		"allowTunnel":       he.allowTunnel,
		"allowFullFs":       he.allowFullFS,
		"rootDir":           he.rootDir,
		"fps":               he.defaultFPS,
		"quality":           he.defaultQual,
		"serverConnected":   connected,
		"idServer":          srv,
		"relayServer":       relay,
		"serverKey":         dec.Primary.ServerKey,
		"alwaysRelay":       cfg.AlwaysRelay,
		"natType":           natType,
		"serverError":       lastErr,
		"regionMode":        dec.Mode,
		"activeNode":        dec.Primary.Node,
		"activeNodeLabel":   dec.Primary.Label,
		"activeNodeShort":   dec.Primary.ShortLabel,
		"detectedRegion":    dec.DetectedRegion,
		"observedIp":        dec.ObservedIP,
		"regionReason":      dec.Reason,
		"standbyEnabled":    dec.EnableStandby,
		"standbyConnected":  standbyConnected,
		"standbyServer":     standbySrv,
		"cnServer":          cfg.CNServer,
		"cnRelay":           cfg.CNRelay,
		"cnKey":             cfg.CNKey,
		"globalServer":      cfg.GlobalServer,
		"globalRelay":       cfg.GlobalRelay,
		"globalKey":         cfg.GlobalKey,
		"customIdServer":    cfg.IDServer,
		"customRelayServer": cfg.RelayServer,
		"customServerKey":   cfg.ServerKey,
		"activeSessions":    active,
		"activities":        acts,
		"favorites":         cfg.Favorites,
		"recents":           cfg.Recents,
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

func (he *HostEngine) UpdateRoutingConfig(up RoutingUpdate) {
	if up.FixedPass != nil {
		he.SetFixedPass(*up.FixedPass)
	}
	he.cfgStore.UpdateRouting(up)
	he.applyRouting()
	he.logEvent("info", "已保存服务器与区域分流配置并重新连接")
	he.notify()
}

func (he *HostEngine) UpdateServerConfig(idServer, relayServer, serverKey string, alwaysRelay bool, fixedPass *string) {
	he.UpdateRoutingConfig(RoutingUpdate{
		RegionMode:  "custom",
		IDServer:    idServer,
		RelayServer: relayServer,
		ServerKey:   serverKey,
		AlwaysRelay: alwaysRelay,
		FixedPass:   fixedPass,
	})
}

func (he *HostEngine) Stop() {
	he.stopOnce.Do(func() {
		he.KickAll("被控端程序已退出")
		he.rc.Stop()
		if he.standbyRC != nil {
			he.standbyRC.Stop()
		}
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
		go he.servePeerConnWithSource(conn, "direct", true, "")
	}
}

func (he *HostEngine) handleIncomingFromNode(inc protocol.IncomingSessionPush, fromPrimary bool) {
	var ep ServerEndpoint
	if fromPrimary {
		ep = he.PrimaryEndpoint()
	} else if sec := he.SecondaryEndpoint(); sec != nil {
		ep = *sec
	} else {
		return
	}
	relayAddr := resolveRelayAddr(inc.RelayServer, ep.RelayServer, ep.IDServer)
	conn, err := dialRelayAndJoin(relayAddr, ep.ServerKey, inc.SessionUUID)
	if err != nil {
		// Silent drop when controller succeeded via direct LAN/P2P instead
		if inc.Mode == "relay" {
			log.Printf("[host] relay join failed (%s): %v", ep.Node, err)
		}
		return
	}
	transport := "relay"
	if ep.Node == "global" || ep.Node == "cn" {
		transport = "relay:" + ep.Node
	}
	he.servePeerConnWithSource(conn, transport, fromPrimary, inc.FromIP)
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
	now := time.Now()
	he.mu.Lock()
	defer he.mu.Unlock()
	if len(he.fails) > 1024 {
		for k, v := range he.fails {
			if now.After(v.until) {
				delete(he.fails, k)
			}
		}
	}
	fb := he.fails[ip]
	if fb == nil || now.After(fb.until) {
		fb = &failBucket{until: now.Add(5 * time.Minute)}
		he.fails[ip] = fb
	}
	fb.count++
	fb.until = now.Add(5 * time.Minute)
}

func (he *HostEngine) clearFail(ip string) {
	he.mu.Lock()
	delete(he.fails, ip)
	he.mu.Unlock()
}

func (he *HostEngine) collectServerCerts(preferPrimary bool) ([]byte, [][]byte) {
	_, _, _, _, _, primCert := he.rc.State()
	var stbyCert []byte
	if he.standbyRC != nil {
		_, _, _, _, _, stbyCert = he.standbyRC.State()
	}
	var list [][]byte
	if preferPrimary {
		if len(primCert) > 0 {
			list = append(list, primCert)
		}
		if len(stbyCert) > 0 {
			list = append(list, stbyCert)
		}
	} else {
		if len(stbyCert) > 0 {
			list = append(list, stbyCert)
		}
		if len(primCert) > 0 {
			list = append(list, primCert)
		}
	}
	if len(list) == 0 {
		return nil, nil
	}
	return list[0], list[1:]
}

func (he *HostEngine) servePeerConnWithSource(raw net.Conn, transport string, preferPrimary bool, reportedIP string) {
	remoteIP := strings.TrimSpace(reportedIP)
	if remoteIP == "" {
		remoteIP, _, _ = net.SplitHostPort(raw.RemoteAddr().String())
		if remoteIP == "" {
			remoteIP = raw.RemoteAddr().String()
		}
	}
	primaryCert, altCerts := he.collectServerCerts(preferPrimary)

	passSalt := protocol.RandomBytes(16)
	econn, transcript, err := protocol.HandshakeAsHostWithAltCerts(raw, he.id.ID, he.id.PrivateKey(), primaryCert, altCerts, passSalt)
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
			sess.forceFull.Store(true)
			select {
			case sess.keyframe <- struct{}{}:
			default:
			}
		case msg.Type == "desktop.keyframe":
			sess.forceFull.Store(true)
			select {
			case sess.keyframe <- struct{}{}:
			default:
			}
		case msg.Type == "desktop.ack":
			ackSeq := uint32(protocol.PayloadFloat(msg.Payload, "seq", 0))
			if ackSeq > 0 {
				sess.ackSupported.Store(true)
				for {
					cur := sess.lastAckSeq.Load()
					if ackSeq <= cur || sess.lastAckSeq.CompareAndSwap(cur, ackSeq) {
						break
					}
				}
			}
		case msg.Type == "desktop.config":
			if f := int(protocol.PayloadFloat(msg.Payload, "fps", 0)); f >= 1 && f <= 30 {
				sess.fps.Store(int32(f))
			}
			if q := int(protocol.PayloadFloat(msg.Payload, "quality", 0)); q >= 25 && q <= 95 {
				sess.quality.Store(int32(q))
				sess.forceFull.Store(true)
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
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	var (
		seq         uint32
		firstTick   = true
		hadErr      bool
		loggedErr   bool
		lastErrPush time.Time
		lastSendAt  time.Time
		lastJPG     []byte
		lastW       int
		lastH       int
	)

	for {
		fps := int(sess.fps.Load())
		if fps < 1 {
			fps = 1
		}
		interval := time.Second / time.Duration(fps)

		if firstTick {
			firstTick = false
		} else {
			select {
			case <-sess.closedCh:
				return
			case <-sess.keyframe:
			case <-time.After(interval):
			}
		}

		if sess.paused.Load() {
			continue
		}

		// Closed-loop receiver backpressure: hold capture when 3 frames are already in flight
		if sess.ackSupported.Load() {
			ack := sess.lastAckSeq.Load()
			if seq > ack && seq-ack >= 3 && time.Since(lastSendAt) < 1200*time.Millisecond {
				continue
			}
		}

		q := int(sess.quality.Load())
		jpg, w, h, err := he.capturer.CaptureJPEG(q)
		if err != nil || len(jpg) == 0 {
			errMsg := "画面采集返回空数据"
			if err != nil {
				errMsg = err.Error()
			}
			hadErr = true
			if !loggedErr {
				loggedErr = true
				he.logEvent("warn", "屏幕采集异常: "+errMsg)
				he.notify()
			}
			if time.Since(lastErrPush) >= 3*time.Second {
				lastErrPush = time.Now()
				_ = sess.econn.WriteJSON(protocol.SessionEnvelope{
					Type: "desktop.status",
					Payload: map[string]any{
						"ok":          false,
						"error":       errMsg,
						"captureMode": he.capturer.Mode(),
					},
				})
			}
			continue
		}
		if hadErr {
			hadErr = false
			loggedErr = false
			_ = sess.econn.WriteJSON(protocol.SessionEnvelope{
				Type: "desktop.status",
				Payload: map[string]any{
					"ok":          true,
					"captureMode": he.capturer.Mode(),
				},
			})
		}

		force := sess.forceFull.Swap(false)
		if !force && w == lastW && h == lastH && len(lastJPG) == len(jpg) && time.Since(lastSendAt) < 1500*time.Millisecond && bytes.Equal(jpg, lastJPG) {
			continue
		}
		lastJPG = append(lastJPG[:0], jpg...)
		lastW = w
		lastH = h
		lastSendAt = time.Now()

		seq++
		frame := protocol.PackScreenFrame(protocol.FrameTypeJPEG, 0, protocol.FlagKeyframe, uint16(w), uint16(h), seq, jpg)
		if err := sess.econn.WriteFrame(protocol.MsgScreenFrame, frame); err != nil {
			return
		}
	}
}
