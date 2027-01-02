package client

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"pulsedesk/internal/protocol"
)

type ControllerSession struct {
	ID           string
	TargetID     string
	Mode         string
	Transport    string // "lan" | "p2p" | "relay"
	ViaNode      string // "cn" | "global" | "custom"
	HostInfo     map[string]any
	econn        *protocol.EncryptedConn
	tunnels      *TunnelController
	onJSON            func(protocol.SessionEnvelope)
	onFrame           func([]byte)
	onClosed          func(reason string)
	lastFrame         []byte
	lastDesktopStatus *protocol.SessionEnvelope
	handlerMu         sync.RWMutex
	closeOnce         sync.Once
	stopCh            chan struct{}
	closedReason      string
	closed            bool
}

func (cs *ControllerSession) SetHandlers(onJSON func(protocol.SessionEnvelope), onFrame func([]byte), onClosed func(string)) {
	cs.handlerMu.Lock()
	cs.onJSON = onJSON
	cs.onFrame = onFrame
	cs.onClosed = onClosed
	already := cs.closed
	reason := cs.closedReason
	cachedFrame := append([]byte(nil), cs.lastFrame...)
	var cachedStatus *protocol.SessionEnvelope
	if cs.lastDesktopStatus != nil {
		cp := *cs.lastDesktopStatus
		cachedStatus = &cp
	}
	cs.handlerMu.Unlock()
	if len(cachedFrame) > 0 && onFrame != nil {
		onFrame(cachedFrame)
	}
	if cachedStatus != nil && onJSON != nil {
		onJSON(*cachedStatus)
	}
	if already && onClosed != nil {
		go onClosed(reason)
	}
}

func (cs *ControllerSession) SendJSON(msg protocol.SessionEnvelope) error {
	return cs.econn.WriteJSON(msg)
}

func (cs *ControllerSession) AddTunnel(localPort int, targetHost string, targetPort int) (TunnelInfo, error) {
	return cs.tunnels.Add(localPort, targetHost, targetPort)
}

func (cs *ControllerSession) RemoveTunnel(id string) bool {
	return cs.tunnels.Remove(id)
}

func (cs *ControllerSession) ListTunnels() []TunnelInfo {
	return cs.tunnels.List()
}

func (cs *ControllerSession) Close(reason string, notifyPeer bool) {
	cs.closeOnce.Do(func() {
		if cs.stopCh != nil {
			close(cs.stopCh)
		}
		if notifyPeer {
			_ = cs.econn.WriteJSON(protocol.SessionEnvelope{Type: "session.bye", Payload: map[string]any{}})
		}
		cs.tunnels.CloseAll()
		_ = cs.econn.Close()
		cs.handlerMu.Lock()
		cs.closed = true
		cs.closedReason = reason
		cb := cs.onClosed
		cs.handlerMu.Unlock()
		if cb != nil {
			go cb(reason)
		}
	})
}

func (cs *ControllerSession) pingLoop() {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-cs.stopCh:
			return
		case <-t.C:
			_ = cs.econn.WriteJSON(protocol.SessionEnvelope{
				Type:    "ping",
				Payload: map[string]any{"ts": time.Now().UnixMilli()},
			})
		}
	}
}

func (cs *ControllerSession) readLoop() {
	reason := "连接已断开"
	defer func() {
		cs.Close(reason, false)
	}()

	for {
		mt, payload, err := cs.econn.ReadFrame(protocol.MaxSessionFrame)
		if err != nil {
			return
		}
		switch mt {
		case protocol.MsgScreenFrame:
			cs.handlerMu.Lock()
			cs.lastFrame = append(cs.lastFrame[:0], payload...)
			fn := cs.onFrame
			cs.handlerMu.Unlock()
			if fn != nil {
				fn(payload)
			}
		case protocol.MsgTunnelData:
			sid, chunk, err := protocol.UnpackTunnelData(payload)
			if err == nil {
				cs.tunnels.HandleData(sid, chunk)
			}
		case protocol.MsgJSON:
			var env protocol.SessionEnvelope
			if json.Unmarshal(payload, &env) != nil {
				continue
			}
			if env.Type == "desktop.status" {
				cp := env
				cs.handlerMu.Lock()
				cs.lastDesktopStatus = &cp
				cs.handlerMu.Unlock()
			}
			if strings.HasPrefix(env.Type, "tunnel.") {
				cs.tunnels.HandleControl(env)
				continue
			}
			if env.Type == "host.kick" {
				reason = protocol.PayloadString(env.Payload, "message")
				if reason == "" {
					reason = "被控端已断开连接"
				}
				cs.handlerMu.RLock()
				fn := cs.onJSON
				cs.handlerMu.RUnlock()
				if fn != nil {
					fn(env)
				}
				return
			}
			cs.handlerMu.RLock()
			fn := cs.onJSON
			cs.handlerMu.RUnlock()
			if fn != nil {
				fn(env)
			}
		}
	}
}

type ControllerManager struct {
	cfgStore *ConfigStore
	rc       *RendezvousClient
	host     *HostEngine
	mu       sync.Mutex
	sessions map[string]*ControllerSession
}

func NewControllerManager(cfgStore *ConfigStore, rc *RendezvousClient) *ControllerManager {
	return &ControllerManager{
		cfgStore: cfgStore,
		rc:       rc,
		sessions: make(map[string]*ControllerSession),
	}
}

func NewControllerManagerWithHost(cfgStore *ConfigStore, host *HostEngine) *ControllerManager {
	var rc *RendezvousClient
	if host != nil {
		rc = host.Rendezvous()
	}
	return &ControllerManager{
		cfgStore: cfgStore,
		rc:       rc,
		host:     host,
		sessions: make(map[string]*ControllerSession),
	}
}

func shouldTrySecondaryNode(res protocol.ConnectRes, err error) bool {
	if err == nil {
		return false
	}
	if res.Code == "ID_NOT_FOUND" || res.Code == "PEER_OFFLINE" {
		return true
	}
	if res.Code == "BAD_KEY" {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "未找到") ||
		strings.Contains(s, "不在线") ||
		strings.Contains(s, "未在线") ||
		strings.Contains(s, "不存在") ||
		strings.Contains(s, "未连接") ||
		strings.Contains(s, "超时") ||
		strings.Contains(s, "offline") ||
		strings.Contains(s, "not found")
}

func (cm *ControllerManager) Connect(targetID, password, mode string, forceRelay bool) (*ControllerSession, error) {
	nid := protocol.NormalizeID(targetID)
	if len(nid) < 6 {
		return nil, errors.New("请输入有效的 9 位设备识别码")
	}
	if strings.TrimSpace(password) == "" {
		return nil, errors.New("请输入被控端访问密码")
	}
	if mode == "" {
		mode = "desktop"
	}

	cfg := cm.cfgStore.Config()
	effectiveForceRelay := forceRelay || cfg.AlwaysRelay

	activeRC := cm.rc
	var ep ServerEndpoint
	if cm.host != nil {
		activeRC = cm.host.Rendezvous()
		ep = cm.host.PrimaryEndpoint()
	} else {
		_, srv, rel, _, _, _ := cm.rc.State()
		ep = ServerEndpoint{
			Node:        "custom",
			IDServer:    firstNonEmpty(srv, cfg.IDServer),
			RelayServer: firstNonEmpty(rel, cfg.RelayServer),
			ServerKey:   cfg.ServerKey,
		}
	}

	res, err := activeRC.RequestConnect(nid, effectiveForceRelay)
	if err != nil && cm.host != nil && shouldTrySecondaryNode(res, err) {
		if sec := cm.host.SecondaryEndpoint(); sec != nil && sec.IDServer != "" && sec.IDServer != ep.IDServer {
			var res2 protocol.ConnectRes
			var err2 error
			if stby := cm.host.StandbyRendezvous(); stby != nil {
				if stConn, _, _, _, _, _ := stby.State(); stConn {
					res2, err2 = stby.RequestConnect(nid, effectiveForceRelay)
				} else {
					res2, err2 = RequestConnectOneShot(*sec, nid, effectiveForceRelay)
				}
			} else {
				res2, err2 = RequestConnectOneShot(*sec, nid, effectiveForceRelay)
			}
			if err2 == nil {
				res = res2
				err = nil
				ep = *sec
			}
		}
	}
	if err != nil {
		return nil, err
	}

	var rawConn net.Conn
	transport := "relay"

	if !effectiveForceRelay && (res.Mode == "lan" || res.Mode == "p2p") && len(res.DirectAddrs) > 0 {
		for _, addr := range res.DirectAddrs {
			c, derr := net.DialTimeout("tcp", addr, 1500*time.Millisecond)
			if derr == nil {
				rawConn = c
				transport = res.Mode
				break
			}
		}
	}

	if rawConn == nil {
		relayAddr := resolveRelayAddr(res.RelayServer, ep.RelayServer, ep.IDServer)
		c, rerr := dialRelayAndJoin(relayAddr, ep.ServerKey, res.SessionUUID)
		if rerr != nil {
			return nil, rerr
		}
		rawConn = c
		transport = "relay"
	}

	serverPub := parseServerEdPub(ep.ServerKey)
	econn, transcript, passSalt, err := protocol.HandshakeAsController(rawConn, nid, serverPub)
	if err != nil {
		_ = rawConn.Close()
		return nil, err
	}

	passKey, err := protocol.DerivePassKey(password, passSalt)
	if err != nil {
		_ = econn.Close()
		return nil, fmt.Errorf("密码密钥派生失败: %w", err)
	}
	proof := protocol.ComputeAuthProof(passKey, transcript)
	if err := econn.WriteJSON(protocol.SessionEnvelope{
		Type: "auth.proof",
		Payload: map[string]any{
			"proof": base64.StdEncoding.EncodeToString(proof),
			"mode":  mode,
		},
	}); err != nil {
		_ = econn.Close()
		return nil, fmt.Errorf("发送认证凭证失败: %w", err)
	}

	_ = econn.SetReadDeadline(time.Now().Add(15 * time.Second))
	mt, authRaw, err := econn.ReadFrame(protocol.MaxSignalingFrame)
	if err != nil || mt != protocol.MsgJSON {
		_ = econn.Close()
		return nil, errors.New("等待被控端认证响应失败")
	}
	var authEnv protocol.SessionEnvelope
	if json.Unmarshal(authRaw, &authEnv) != nil || authEnv.Type != "auth.result" {
		_ = econn.Close()
		return nil, errors.New("无效的认证响应")
	}
	if !protocol.PayloadBool(authEnv.Payload, "ok") {
		_ = econn.Close()
		msg := protocol.PayloadString(authEnv.Payload, "error")
		if msg == "" {
			msg = "访问密码错误或被拒绝"
		}
		return nil, errors.New(msg)
	}
	_ = econn.SetReadDeadline(time.Time{})

	sid := "ctrl-" + protocol.RandomHex(6)
	cs := &ControllerSession{
		ID:        sid,
		TargetID:  nid,
		Mode:      mode,
		Transport: transport,
		ViaNode:   ep.Node,
		HostInfo:  authEnv.Payload,
		econn:     econn,
		stopCh:    make(chan struct{}),
	}
	cs.tunnels = NewTunnelController(
		func(msg protocol.SessionEnvelope) error {
			return econn.WriteJSON(msg)
		},
		func(streamID uint32, data []byte) error {
			return econn.WriteFrame(protocol.MsgTunnelData, protocol.PackTunnelData(streamID, data))
		},
		func() {
			cs.handlerMu.RLock()
			fn := cs.onJSON
			cs.handlerMu.RUnlock()
			if fn != nil {
				fn(protocol.SessionEnvelope{
					Type:    "tunnel.list",
					Payload: map[string]any{"tunnels": cs.tunnels.List()},
				})
			}
		},
	)

	cm.mu.Lock()
	cm.sessions[sid] = cs
	cm.mu.Unlock()
	cm.cfgStore.RecordRecent(nid, mode, transport, time.Now().UnixMilli())

	go cs.pingLoop()
	go func() {
		cs.readLoop()
		cm.mu.Lock()
		delete(cm.sessions, sid)
		cm.mu.Unlock()
	}()
	return cs, nil
}

func (cm *ControllerManager) Get(id string) *ControllerSession {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	return cm.sessions[id]
}

func (cm *ControllerManager) Disconnect(id string) {
	cm.mu.Lock()
	cs := cm.sessions[id]
	delete(cm.sessions, id)
	cm.mu.Unlock()
	if cs != nil {
		cs.Close("已主动断开连接", true)
	}
}

func (cm *ControllerManager) CloseAll() {
	cm.mu.Lock()
	list := make([]*ControllerSession, 0, len(cm.sessions))
	for k, cs := range cm.sessions {
		list = append(list, cs)
		delete(cm.sessions, k)
	}
	cm.mu.Unlock()
	for _, cs := range list {
		cs.Close("客户端退出", true)
	}
}
