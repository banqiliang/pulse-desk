package client

import (
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"pulsedesk/internal/protocol"
)

type TunnelInfo struct {
	ID         string `json:"id"`
	LocalPort  int    `json:"localPort"`
	TargetHost string `json:"targetHost"`
	TargetPort int    `json:"targetPort"`
	Active     int64  `json:"activeConns"`
	BytesTx    int64  `json:"bytesTx"`
	BytesRx    int64  `json:"bytesRx"`
	LastError  string `json:"lastError,omitempty"`
}

// TunnelHost handles incoming tunnel streams on the controlled host side.
type TunnelHost struct {
	allowGetter func() bool
	sendJSON    func(protocol.SessionEnvelope)
	sendData    func(streamID uint32, data []byte) error

	mu      sync.Mutex
	streams map[uint32]net.Conn
}

func NewTunnelHost(allowGetter func() bool, sendJSON func(protocol.SessionEnvelope), sendData func(uint32, []byte) error) *TunnelHost {
	return &TunnelHost{
		allowGetter: allowGetter,
		sendJSON:    sendJSON,
		sendData:    sendData,
		streams:     make(map[uint32]net.Conn),
	}
}

func (th *TunnelHost) HandleControl(msg protocol.SessionEnvelope) {
	streamID := uint32(protocol.PayloadFloat(msg.Payload, "streamId", 0))
	if streamID == 0 {
		return
	}
	switch msg.Type {
	case "tunnel.open":
		if !th.allowGetter() {
			th.sendJSON(protocol.SessionEnvelope{
				Type: "tunnel.close",
				Payload: map[string]any{
					"streamId": streamID,
					"error":    "被控端未开启 TCP 端口隧道权限",
				},
			})
			return
		}
		targetHost := strings.TrimSpace(protocol.PayloadString(msg.Payload, "targetHost"))
		if targetHost == "" {
			targetHost = "127.0.0.1"
		}
		targetPort := int(protocol.PayloadFloat(msg.Payload, "targetPort", 0))
		if targetPort < 1 || targetPort > 65535 {
			th.sendJSON(protocol.SessionEnvelope{
				Type: "tunnel.close",
				Payload: map[string]any{
					"streamId": streamID,
					"error":    "目标端口无效 (必须为 1-65535)",
				},
			})
			return
		}
		go th.openStream(streamID, targetHost, targetPort)

	case "tunnel.close":
		th.closeStream(streamID)
	}
}

func (th *TunnelHost) openStream(streamID uint32, targetHost string, targetPort int) {
	addr := net.JoinHostPort(targetHost, strconv.Itoa(targetPort))
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		th.sendJSON(protocol.SessionEnvelope{
			Type: "tunnel.close",
			Payload: map[string]any{
				"streamId": streamID,
				"error":    "连接目标端口失败: " + err.Error(),
			},
		})
		return
	}
	th.mu.Lock()
	th.streams[streamID] = conn
	th.mu.Unlock()

	th.sendJSON(protocol.SessionEnvelope{
		Type: "tunnel.opened",
		Payload: map[string]any{
			"streamId": streamID,
		},
	})

	defer func() {
		th.closeStream(streamID)
		th.sendJSON(protocol.SessionEnvelope{
			Type: "tunnel.close",
			Payload: map[string]any{
				"streamId": streamID,
			},
		})
	}()

	buf := make([]byte, 32*1024)
	for {
		n, rerr := conn.Read(buf)
		if n > 0 {
			if err := th.sendData(streamID, buf[:n]); err != nil {
				return
			}
		}
		if rerr != nil {
			return
		}
	}
}

func (th *TunnelHost) HandleData(streamID uint32, data []byte) {
	if !th.allowGetter() {
		th.closeStream(streamID)
		return
	}
	th.mu.Lock()
	conn := th.streams[streamID]
	th.mu.Unlock()
	if conn == nil {
		return
	}
	_ = conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	if _, err := conn.Write(data); err != nil {
		th.closeStream(streamID)
	}
}

func (th *TunnelHost) closeStream(streamID uint32) {
	th.mu.Lock()
	conn := th.streams[streamID]
	delete(th.streams, streamID)
	th.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

func (th *TunnelHost) CloseAll() {
	th.mu.Lock()
	list := make([]net.Conn, 0, len(th.streams))
	for k, c := range th.streams {
		list = append(list, c)
		delete(th.streams, k)
	}
	th.mu.Unlock()
	for _, c := range list {
		_ = c.Close()
	}
}

// TunnelController exposes local 127.0.0.1 TCP listeners multiplexed over E2EE MsgTunnelData.
type ctrlStream struct {
	conn      net.Conn
	rule      *tunnelRule
	ready     chan error
	readyOnce sync.Once
	closed    atomic.Bool
}

type tunnelRule struct {
	id         string
	ln         net.Listener
	localPort  int
	targetHost string
	targetPort int
	active     atomic.Int64
	bytesTx    atomic.Int64
	bytesRx    atomic.Int64
	lastErrMu  sync.Mutex
	lastErr    string
}

func (r *tunnelRule) setErr(s string) {
	r.lastErrMu.Lock()
	r.lastErr = s
	r.lastErrMu.Unlock()
}

func (r *tunnelRule) info() TunnelInfo {
	r.lastErrMu.Lock()
	le := r.lastErr
	r.lastErrMu.Unlock()
	return TunnelInfo{
		ID:         r.id,
		LocalPort:  r.localPort,
		TargetHost: r.targetHost,
		TargetPort: r.targetPort,
		Active:     r.active.Load(),
		BytesTx:    r.bytesTx.Load(),
		BytesRx:    r.bytesRx.Load(),
		LastError:  le,
	}
}

type TunnelController struct {
	sendJSON func(protocol.SessionEnvelope) error
	sendData func(streamID uint32, data []byte) error
	onChange func()

	seq     atomic.Uint32
	mu      sync.Mutex
	rules   map[string]*tunnelRule
	streams map[uint32]*ctrlStream
}

func NewTunnelController(sendJSON func(protocol.SessionEnvelope) error, sendData func(uint32, []byte) error, onChange func()) *TunnelController {
	return &TunnelController{
		sendJSON: sendJSON,
		sendData: sendData,
		onChange: onChange,
		rules:    make(map[string]*tunnelRule),
		streams:  make(map[uint32]*ctrlStream),
	}
}

func (tc *TunnelController) Add(localPort int, targetHost string, targetPort int) (TunnelInfo, error) {
	if localPort < 0 || localPort > 65535 {
		return TunnelInfo{}, fmt.Errorf("本地端口无效: %d", localPort)
	}
	if targetPort < 1 || targetPort > 65535 {
		return TunnelInfo{}, fmt.Errorf("目标端口无效: %d", targetPort)
	}
	targetHost = strings.TrimSpace(targetHost)
	if targetHost == "" {
		targetHost = "127.0.0.1"
	}

	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(localPort)))
	if err != nil {
		return TunnelInfo{}, fmt.Errorf("监听本地端口 %d 失败: %w", localPort, err)
	}
	actualPort := ln.Addr().(*net.TCPAddr).Port
	id := "tun-" + protocol.RandomHex(4)
	rule := &tunnelRule{
		id:         id,
		ln:         ln,
		localPort:  actualPort,
		targetHost: targetHost,
		targetPort: targetPort,
	}
	tc.mu.Lock()
	tc.rules[id] = rule
	tc.mu.Unlock()

	go tc.acceptLoop(rule)
	if tc.onChange != nil {
		tc.onChange()
	}
	return rule.info(), nil
}

func (tc *TunnelController) Remove(id string) bool {
	tc.mu.Lock()
	rule := tc.rules[id]
	delete(tc.rules, id)
	var toClose []uint32
	for sid, cs := range tc.streams {
		if cs.rule == rule {
			toClose = append(toClose, sid)
		}
	}
	tc.mu.Unlock()
	if rule == nil {
		return false
	}
	_ = rule.ln.Close()
	for _, sid := range toClose {
		tc.closeStream(sid, true)
	}
	if tc.onChange != nil {
		tc.onChange()
	}
	return true
}

func (tc *TunnelController) List() []TunnelInfo {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	out := make([]TunnelInfo, 0, len(tc.rules))
	for _, r := range tc.rules {
		out = append(out, r.info())
	}
	return out
}

func (tc *TunnelController) acceptLoop(rule *tunnelRule) {
	for {
		conn, err := rule.ln.Accept()
		if err != nil {
			return
		}
		sid := tc.seq.Add(1)
		cs := &ctrlStream{
			conn:  conn,
			rule:  rule,
			ready: make(chan error, 1),
		}
		rule.active.Add(1)
		tc.mu.Lock()
		tc.streams[sid] = cs
		tc.mu.Unlock()

		go tc.runStream(sid, cs)
	}
}

func (tc *TunnelController) runStream(sid uint32, cs *ctrlStream) {
	defer func() {
		cs.rule.active.Add(-1)
		tc.closeStream(sid, true)
	}()

	if err := tc.sendJSON(protocol.SessionEnvelope{
		Type: "tunnel.open",
		Payload: map[string]any{
			"streamId":   sid,
			"targetHost": cs.rule.targetHost,
			"targetPort": cs.rule.targetPort,
		},
	}); err != nil {
		cs.rule.setErr(err.Error())
		return
	}

	select {
	case err := <-cs.ready:
		if err != nil {
			cs.rule.setErr(err.Error())
			if tc.onChange != nil {
				tc.onChange()
			}
			return
		}
	case <-time.After(6 * time.Second):
		cs.rule.setErr("等待被控端建立隧道超时")
		if tc.onChange != nil {
			tc.onChange()
		}
		return
	}

	buf := make([]byte, 32*1024)
	for {
		n, rerr := cs.conn.Read(buf)
		if n > 0 {
			cs.rule.bytesTx.Add(int64(n))
			if err := tc.sendData(sid, buf[:n]); err != nil {
				return
			}
		}
		if rerr != nil {
			if rerr != io.EOF {
				return
			}
			return
		}
	}
}

func (tc *TunnelController) HandleControl(msg protocol.SessionEnvelope) {
	sid := uint32(protocol.PayloadFloat(msg.Payload, "streamId", 0))
	if sid == 0 {
		return
	}
	switch msg.Type {
	case "tunnel.opened":
		tc.mu.Lock()
		cs := tc.streams[sid]
		tc.mu.Unlock()
		if cs != nil {
			cs.readyOnce.Do(func() { cs.ready <- nil })
		}
	case "tunnel.close":
		errText := protocol.PayloadString(msg.Payload, "error")
		tc.mu.Lock()
		cs := tc.streams[sid]
		tc.mu.Unlock()
		if cs != nil {
			if errText != "" {
				cs.rule.setErr(errText)
				cs.readyOnce.Do(func() { cs.ready <- fmt.Errorf("%s", errText) })
				if tc.onChange != nil {
					tc.onChange()
				}
			}
			tc.closeStream(sid, false)
		}
	}
}

func (tc *TunnelController) HandleData(sid uint32, data []byte) {
	tc.mu.Lock()
	cs := tc.streams[sid]
	tc.mu.Unlock()
	if cs == nil {
		return
	}
	cs.rule.bytesRx.Add(int64(len(data)))
	_ = cs.conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	if _, err := cs.conn.Write(data); err != nil {
		tc.closeStream(sid, true)
	}
}

func (tc *TunnelController) closeStream(sid uint32, notifyPeer bool) {
	tc.mu.Lock()
	cs := tc.streams[sid]
	delete(tc.streams, sid)
	tc.mu.Unlock()
	if cs == nil || cs.closed.Swap(true) {
		return
	}
	cs.readyOnce.Do(func() { cs.ready <- io.EOF })
	_ = cs.conn.Close()
	if notifyPeer {
		_ = tc.sendJSON(protocol.SessionEnvelope{
			Type: "tunnel.close",
			Payload: map[string]any{
				"streamId": sid,
			},
		})
	}
}

func (tc *TunnelController) CloseAll() {
	tc.mu.Lock()
	rules := make([]*tunnelRule, 0, len(tc.rules))
	for k, r := range tc.rules {
		rules = append(rules, r)
		delete(tc.rules, k)
	}
	streams := make([]*ctrlStream, 0, len(tc.streams))
	for k, cs := range tc.streams {
		streams = append(streams, cs)
		delete(tc.streams, k)
	}
	tc.mu.Unlock()
	for _, r := range rules {
		_ = r.ln.Close()
	}
	for _, cs := range streams {
		cs.closed.Store(true)
		_ = cs.conn.Close()
	}
}
