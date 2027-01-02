package server

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"pulsedesk/internal/protocol"
)

func dialAndSendRendezvous(t *testing.T, addr string, msg protocol.RendezvousMsg) (net.Conn, protocol.RendezvousMsg) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		conn.Close()
		t.Fatalf("marshal: %v", err)
	}
	if err := protocol.WriteFrame(conn, protocol.MsgJSON, raw); err != nil {
		conn.Close()
		t.Fatalf("write frame: %v", err)
	}
	reply := readRendezvous(t, conn)
	return conn, reply
}

func readRendezvous(t *testing.T, conn net.Conn) protocol.RendezvousMsg {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(4 * time.Second))
	mt, raw, err := protocol.ReadFrame(conn, protocol.MaxSignalingFrame)
	if err != nil {
		t.Fatalf("read frame: %v", err)
	}
	if mt != protocol.MsgJSON {
		t.Fatalf("unexpected msgType: %d", mt)
	}
	var env protocol.RendezvousMsg
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return env
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestHBBSNATUDPAndAntiHijack(t *testing.T) {
	dir := t.TempDir()
	reqKey, kp, err := ResolveServerKey("_", dir)
	if err != nil {
		t.Fatalf("ResolveServerKey: %v", err)
	}

	// Pick consecutive ports so NAT probe uses port-1
	tcpPort := 29116
	natPort := 29115
	adminPort := freeTCPPort(t)
	hbbs, err := NewHBBSServer(HBBSConfig{
		Bind:         "127.0.0.1",
		Port:         tcpPort,
		NatPort:      natPort,
		AdminBind:    fmt.Sprintf("127.0.0.1:%d", adminPort),
		RelayServers: []string{"127.0.0.1:29117"},
		ServerKey:    reqKey,
		KeyPair:      kp,
		DataDir:      dir,
	})
	if err != nil {
		t.Fatalf("NewHBBSServer: %v", err)
	}
	if err := hbbs.Start(); err != nil {
		t.Fatalf("hbbs.Start: %v", err)
	}
	defer hbbs.Stop()

	// 1. TCP NAT probe
	natConn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", natPort), 2*time.Second)
	if err != nil {
		t.Fatalf("dial nat: %v", err)
	}
	mt, natRaw, err := protocol.ReadFrame(natConn, protocol.MaxSignalingFrame)
	natConn.Close()
	if err != nil || mt != protocol.MsgJSON {
		t.Fatalf("nat read failed: %v mt=%d", err, mt)
	}
	var natRep protocol.NatReply
	if err := json.Unmarshal(natRaw, &natRep); err != nil || natRep.ObservedIP != "127.0.0.1" || natRep.ObservedPort <= 0 {
		t.Fatalf("bad nat reply: %+v err=%v", natRep, err)
	}

	// 2. UDP nat + unknown register -> needPk=true
	udpAddr, _ := net.ResolveUDPAddr("udp", fmt.Sprintf("127.0.0.1:%d", tcpPort))
	uc, err := net.DialUDP("udp", nil, udpAddr)
	if err != nil {
		t.Fatalf("dial udp: %v", err)
	}
	defer uc.Close()
	b, _ := json.Marshal(protocol.RegisterPeerUDP{Type: "register", ID: "123456789", Key: reqKey})
	if _, err := uc.Write(b); err != nil {
		t.Fatalf("udp write: %v", err)
	}
	_ = uc.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1024)
	n, err := uc.Read(buf)
	if err != nil {
		t.Fatalf("udp read: %v", err)
	}
	var uRep protocol.RegisterPeerUDPReply
	if err := json.Unmarshal(buf[:n], &uRep); err != nil || !uRep.OK || !uRep.NeedPk {
		t.Fatalf("unexpected udp reply: %+v err=%v", uRep, err)
	}

	// 3. Reject wrong server key
	badConn, badRes := dialAndSendRendezvous(t, fmt.Sprintf("127.0.0.1:%d", tcpPort), protocol.RendezvousMsg{
		Type: "peer.subscribe",
		Payload: map[string]any{
			"id":        "123456789",
			"uuid":      "uuid-host-1",
			"pubKeyB64": base64.StdEncoding.EncodeToString(make([]byte, 32)),
			"serverKey": "wrong-key",
		},
	})
	badConn.Close()
	if protocol.PayloadBool(badRes.Payload, "ok") {
		t.Fatalf("expected bad server key rejection")
	}

	// 4. Register host with Ed25519 pubkey and verify signed IdPk cert
	pub1, _, _ := ed25519.GenerateKey(rand.Reader)
	pub1B64 := base64.StdEncoding.EncodeToString(pub1)
	hostConn, subRes := dialAndSendRendezvous(t, fmt.Sprintf("127.0.0.1:%d", tcpPort), protocol.RendezvousMsg{
		Type: "peer.subscribe",
		Payload: map[string]any{
			"id":         "123456789",
			"uuid":       "uuid-host-1",
			"pubKeyB64":  pub1B64,
			"serverKey":  reqKey,
			"directPort": 29200,
			"lanAddrs":   []string{"127.0.0.1"},
		},
	})
	defer hostConn.Close()
	if !protocol.PayloadBool(subRes.Payload, "ok") {
		t.Fatalf("subscribe failed: %+v", subRes.Payload)
	}
	sigB64 := protocol.PayloadString(subRes.Payload, "signedCert")
	sigBytes, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil || !protocol.VerifyPeerCert(kp.Public, "123456789", pub1, sigBytes) {
		t.Fatalf("signedCert verification failed")
	}

	// 5. Anti-hijack: same ID with different UUID must be rejected
	pub2, _, _ := ed25519.GenerateKey(rand.Reader)
	hijackConn, hijackRes := dialAndSendRendezvous(t, fmt.Sprintf("127.0.0.1:%d", tcpPort), protocol.RendezvousMsg{
		Type: "peer.subscribe",
		Payload: map[string]any{
			"id":        "123456789",
			"uuid":      "uuid-attacker",
			"pubKeyB64": base64.StdEncoding.EncodeToString(pub2),
			"serverKey": reqKey,
		},
	})
	hijackConn.Close()
	if protocol.PayloadBool(hijackRes.Payload, "ok") {
		t.Fatalf("expected anti-hijack rejection for mismatched UUID")
	}

	// 6. Store anti-hijack: simultaneous IP + PubKey change rejected even with same UUID
	if _, err := hbbs.store.RegisterPk("123456789", "uuid-host-1", base64.StdEncoding.EncodeToString(pub2), "198.51.100.42", 29200, nil); err == nil {
		t.Fatalf("expected anti-hijack rejection for simultaneous IP and PubKey change")
	}

	// 7. Online query
	ctrlConn, qRes := dialAndSendRendezvous(t, fmt.Sprintf("127.0.0.1:%d", tcpPort), protocol.RendezvousMsg{
		Type: "online.query",
		Payload: map[string]any{
			"ids":       []string{"123456789", "999999999"},
			"serverKey": reqKey,
		},
	})
	defer ctrlConn.Close()
	onArr, _ := qRes.Payload["online"].([]any)
	if len(onArr) != 2 || onArr[0] != true || onArr[1] != false {
		t.Fatalf("unexpected online bitmap: %+v", qRes.Payload)
	}

	// 8. connect.request -> LAN direct when same IP & !forceRelay
	reqRaw, _ := json.Marshal(protocol.RendezvousMsg{
		Type: "connect.request",
		Payload: map[string]any{
			"targetId":         "123 456 789",
			"serverKey":        reqKey,
			"requesterNatType": "cone",
			"forceRelay":       false,
		},
	})
	if err := protocol.WriteFrame(ctrlConn, protocol.MsgJSON, reqRaw); err != nil {
		t.Fatalf("write connect.request: %v", err)
	}
	inc := readRendezvous(t, hostConn)
	cRes := readRendezvous(t, ctrlConn)
	if inc.Type != "incoming.session" || protocol.PayloadString(cRes.Payload, "mode") != "lan" {
		t.Fatalf("expected lan connect, inc=%+v res=%+v", inc, cRes)
	}

	// 9. connect.request with forceRelay=true -> relay
	reqRaw2, _ := json.Marshal(protocol.RendezvousMsg{
		Type: "connect.request",
		Payload: map[string]any{
			"targetId":         "123456789",
			"serverKey":        reqKey,
			"requesterNatType": "cone",
			"forceRelay":       true,
		},
	})
	_ = protocol.WriteFrame(ctrlConn, protocol.MsgJSON, reqRaw2)
	_ = readRendezvous(t, hostConn)
	cRes2 := readRendezvous(t, ctrlConn)
	if protocol.PayloadString(cRes2.Payload, "mode") != "relay" || protocol.PayloadString(cRes2.Payload, "relayServer") != "127.0.0.1:29117" {
		t.Fatalf("expected relay connect, res=%+v", cRes2)
	}

	// 10. Admin /status check
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/status", adminPort))
	if err != nil {
		t.Fatalf("admin status: %v", err)
	}
	defer resp.Body.Close()
	var st map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil || st["onlinePeers"].(float64) < 1 {
		t.Fatalf("unexpected status: %+v err=%v", st, err)
	}
}

func TestHBBRBlindRelayPairingAndKeyCheck(t *testing.T) {
	dir := t.TempDir()
	reqKey, _, err := ResolveServerKey("_", dir)
	if err != nil {
		t.Fatalf("ResolveServerKey: %v", err)
	}
	hbbr := NewHBBRServer(HBBRConfig{
		Bind:      "127.0.0.1",
		Port:      freeTCPPort(t),
		ServerKey: reqKey,
		LimitMbps: 64,
		TotalMbps: 128,
	})
	if err := hbbr.Start(); err != nil {
		t.Fatalf("hbbr.Start: %v", err)
	}
	defer hbbr.Stop()
	addr := fmt.Sprintf("127.0.0.1:%d", hbbr.Port())

	// Wrong server key must drop connection
	bad, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial bad: %v", err)
	}
	jr, _ := json.Marshal(protocol.RelayJoinReq{ServerKey: "bad-key", SessionUUID: "0123456789abcdef0123456789abcdef"})
	_ = protocol.WriteFrame(bad, protocol.MsgJSON, jr)
	_ = bad.SetReadDeadline(time.Now().Add(2 * time.Second))
	var ack [1]byte
	if _, err := io.ReadFull(bad, ack[:]); err == nil {
		bad.Close()
		t.Fatalf("expected hbbr to reject invalid server key")
	}
	bad.Close()

	// Valid pairing transfers bytes blindly after 0x01 ACK
	uuid := protocol.RandomHex(16)
	c1, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial c1: %v", err)
	}
	defer c1.Close()
	c2, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial c2: %v", err)
	}
	defer c2.Close()

	validJoin, _ := json.Marshal(protocol.RelayJoinReq{ServerKey: reqKey, SessionUUID: uuid})
	_ = protocol.WriteFrame(c1, protocol.MsgJSON, validJoin)
	_ = protocol.WriteFrame(c2, protocol.MsgJSON, validJoin)

	var a1, a2 [1]byte
	_ = c1.SetReadDeadline(time.Now().Add(2 * time.Second))
	_ = c2.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(c1, a1[:]); err != nil || a1[0] != 0x01 {
		t.Fatalf("c1 ack failed: %v %x", err, a1[0])
	}
	if _, err := io.ReadFull(c2, a2[:]); err != nil || a2[0] != 0x01 {
		t.Fatalf("c2 ack failed: %v %x", err, a2[0])
	}

	payload := bytes.Repeat([]byte("CIPHER_STREAM_CHUNK_"), 2048)
	errCh := make(chan error, 1)
	go func() {
		_, err := c1.Write(payload)
		errCh <- err
	}()
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(c2, got); err != nil {
		t.Fatalf("read relayed payload: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("write payload: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("relayed bytes mismatch")
	}
	if hbbr.RelayedBytes.Load() < int64(len(payload)) {
		t.Fatalf("expected RelayedBytes >= %d, got %d", len(payload), hbbr.RelayedBytes.Load())
	}
}

func TestPickRelayCloudNAT(t *testing.T) {
	srv := &HBBSServer{}
	if got := srv.pickRelay("10.0.0.7"); got != ":21117" {
		t.Fatalf("expected :21117 for private IP, got %q", got)
	}
	if got := srv.pickRelay("127.0.0.1"); got != ":21117" {
		t.Fatalf("expected :21117 for loopback IP, got %q", got)
	}
	if got := srv.pickRelay("1.15.248.178"); got != "1.15.248.178:21117" {
		t.Fatalf("expected 1.15.248.178:21117 for public IP, got %q", got)
	}
	if got := srv.pickRelay("wss://pulsedesk-global.a.run.app/ws/hbbr"); got != "wss://pulsedesk-global.a.run.app/ws/hbbr" {
		t.Fatalf("expected wss URL passthrough, got %q", got)
	}
}

func TestCloudServerWebSocketAndGeo(t *testing.T) {
	dir := t.TempDir()
	cs, err := NewCloudServer(CloudConfig{
		Bind:        "127.0.0.1",
		Port:        freeTCPPort(t),
		DataDir:     dir,
		RegionLabel: "global",
		Version:     "1.1.0",
	})
	if err != nil {
		t.Fatalf("NewCloudServer: %v", err)
	}
	if err := cs.Start(); err != nil {
		t.Fatalf("cs.Start: %v", err)
	}
	defer cs.Stop()

	baseURL := fmt.Sprintf("http://127.0.0.1:%d", cs.Port())

	// 1. /geo with Mainland China IP (plus spoofed leading XFF hop)
	reqCN, _ := http.NewRequest(http.MethodGet, baseURL+"/geo", nil)
	reqCN.Header.Set("X-Forwarded-For", "8.8.8.8, 1.15.248.178")
	respCN, err := http.DefaultClient.Do(reqCN)
	if err != nil {
		t.Fatalf("GET /geo CN: %v", err)
	}
	var geoCN protocol.GeoReply
	_ = json.NewDecoder(respCN.Body).Decode(&geoCN)
	_ = respCN.Body.Close()
	if !geoCN.IsMainlandChina || geoCN.RecommendedNode != "cn" || geoCN.ObservedIP != "1.15.248.178" {
		t.Fatalf("expected Mainland China recommendation, got %+v", geoCN)
	}

	// 2. /geo with Overseas IP
	reqUS, _ := http.NewRequest(http.MethodGet, baseURL+"/geo", nil)
	reqUS.Header.Set("X-Forwarded-For", "1.15.248.178, 136.119.14.4")
	respUS, err := http.DefaultClient.Do(reqUS)
	if err != nil {
		t.Fatalf("GET /geo US: %v", err)
	}
	var geoUS protocol.GeoReply
	_ = json.NewDecoder(respUS.Body).Decode(&geoUS)
	_ = respUS.Body.Close()
	if geoUS.IsMainlandChina || geoUS.RecommendedNode != "global" || geoUS.ObservedIP != "136.119.14.4" {
		t.Fatalf("expected global recommendation, got %+v", geoUS)
	}

	// 3. WebSocket /ws/hbbs registration + /ws/hbbr blind relay pairing
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	wsHBBS, _ := protocol.ResolveWSEndpoint(baseURL, "/ws/hbbs")
	hostWS, err := protocol.DialWebSocketStream(wsHBBS, 3*time.Second)
	if err != nil {
		t.Fatalf("dial ws hbbs: %v", err)
	}
	defer hostWS.Close()
	subRaw, _ := json.Marshal(protocol.RendezvousMsg{
		Type: "peer.subscribe",
		Payload: map[string]any{
			"id":         "555666777",
			"uuid":       "uuid-cloud-1",
			"pubKeyB64":  base64.StdEncoding.EncodeToString(pub),
			"directPort": 0,
		},
	})
	_ = protocol.WriteFrame(hostWS, protocol.MsgJSON, subRaw)
	subRes := readRendezvous(t, hostWS)
	if !protocol.PayloadBool(subRes.Payload, "ok") {
		t.Fatalf("ws subscribe failed: %+v", subRes.Payload)
	}

	ctrlWS, err := protocol.DialWebSocketStream(wsHBBS, 3*time.Second)
	if err != nil {
		t.Fatalf("dial ctrl ws hbbs: %v", err)
	}
	defer ctrlWS.Close()
	cReqRaw, _ := json.Marshal(protocol.RendezvousMsg{
		Type: "connect.request",
		Payload: map[string]any{
			"targetId":   "555666777",
			"forceRelay": true,
		},
	})
	_ = protocol.WriteFrame(ctrlWS, protocol.MsgJSON, cReqRaw)
	inc := readRendezvous(t, hostWS)
	cRes := readRendezvous(t, ctrlWS)
	relayURL := protocol.PayloadString(cRes.Payload, "relayServer")
	sessUUID := protocol.PayloadString(cRes.Payload, "sessionUuid")
	if inc.Type != "incoming.session" || relayURL != fmt.Sprintf("ws://127.0.0.1:%d/ws/hbbr", cs.Port()) {
		t.Fatalf("unexpected ws relayURL=%q inc=%+v", relayURL, inc)
	}

	r1, err := protocol.DialWebSocketStream(relayURL, 3*time.Second)
	if err != nil {
		t.Fatalf("dial ws hbbr r1: %v", err)
	}
	defer r1.Close()
	r2, err := protocol.DialWebSocketStream(relayURL, 3*time.Second)
	if err != nil {
		t.Fatalf("dial ws hbbr r2: %v", err)
	}
	defer r2.Close()

	jr, _ := json.Marshal(protocol.RelayJoinReq{SessionUUID: sessUUID})
	_ = protocol.WriteFrame(r1, protocol.MsgJSON, jr)
	_ = protocol.WriteFrame(r2, protocol.MsgJSON, jr)

	var a1, a2 [1]byte
	if _, err := io.ReadFull(r1, a1[:]); err != nil || a1[0] != 0x01 {
		t.Fatalf("ws relay r1 ack failed: %v", err)
	}
	if _, err := io.ReadFull(r2, a2[:]); err != nil || a2[0] != 0x01 {
		t.Fatalf("ws relay r2 ack failed: %v", err)
	}

	msg := []byte("BLIND_WSS_CIPHERTEXT_PAYLOAD")
	go func() { _, _ = r1.Write(msg) }()
	got := make([]byte, len(msg))
	if _, err := io.ReadFull(r2, got); err != nil || !bytes.Equal(got, msg) {
		t.Fatalf("ws relay payload mismatch: %v", err)
	}
}
