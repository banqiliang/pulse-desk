package client

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"pulsedesk/internal/protocol"
	"pulsedesk/internal/server"
)

func waitForConnected(t *testing.T, rc *RendezvousClient) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		ok, _, _, _, _, _ := rc.State()
		if ok {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_, _, _, _, lastErr, _ := rc.State()
	t.Fatalf("rendezvous did not connect in time: %s", lastErr)
}

func startTestInfra(t *testing.T, basePort int) (reqKey string, hbbs *server.HBBSServer, hbbr *server.HBBRServer, hbbsAddr, hbbrAddr string) {
	t.Helper()
	dir := t.TempDir()
	reqKey, kp, err := server.ResolveServerKey("_", dir)
	if err != nil {
		t.Fatalf("ResolveServerKey: %v", err)
	}
	hbbr = server.NewHBBRServer(server.HBBRConfig{
		Bind:      "127.0.0.1",
		Port:      basePort + 1,
		ServerKey: reqKey,
		LimitMbps: 64,
		TotalMbps: 128,
	})
	if err := hbbr.Start(); err != nil {
		t.Fatalf("hbbr.Start: %v", err)
	}
	hbbrAddr = fmt.Sprintf("127.0.0.1:%d", hbbr.Port())

	hbbs, err = server.NewHBBSServer(server.HBBSConfig{
		Bind:         "127.0.0.1",
		Port:         basePort,
		NatPort:      basePort - 1,
		AdminBind:    "",
		RelayServers: []string{hbbrAddr},
		ServerKey:    reqKey,
		KeyPair:      kp,
		DataDir:      dir,
	})
	if err != nil {
		hbbr.Stop()
		t.Fatalf("NewHBBSServer: %v", err)
	}
	if err := hbbs.Start(); err != nil {
		hbbr.Stop()
		t.Fatalf("hbbs.Start: %v", err)
	}
	hbbsAddr = fmt.Sprintf("127.0.0.1:%d", basePort)
	t.Cleanup(func() {
		hbbs.Stop()
		hbbr.Stop()
	})
	return reqKey, hbbs, hbbr, hbbsAddr, hbbrAddr
}

func TestDirectE2EEFilesTerminalAndTunnel(t *testing.T) {
	reqKey, _, _, hbbsAddr, hbbrAddr := startTestInfra(t, 31116)

	rootDir := t.TempDir()
	outsideDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(outsideDir, "secret.txt"), []byte("NO_ESCAPE"), 0o600)
	_ = os.Symlink(filepath.Join(outsideDir, "secret.txt"), filepath.Join(rootDir, "evil_link"))

	// Local HTTP backend for TCP port tunnel test
	httpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("http listen: %v", err)
	}
	httpPort := httpLn.Addr().(*net.TCPAddr).Port
	httpSrv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "PULSEDESK_TUNNEL_HTTP_OK")
		}),
	}
	go func() { _ = httpSrv.Serve(httpLn) }()
	defer httpSrv.Close()

	hostCfg, _ := NewConfigStore(true, hbbsAddr, hbbrAddr, reqKey, false)
	host, err := NewHostEngine(HostOptions{
		RootDir:       rootDir,
		DirectPort:    0,
		AllowTerminal: true,
		AllowTunnel:   true,
		Ephemeral:     true,
		FPS:           4,
		Quality:       50,
	}, hostCfg)
	if err != nil {
		t.Fatalf("NewHostEngine: %v", err)
	}
	defer host.Stop()
	waitForConnected(t, host.Rendezvous())

	ctrlCfg, _ := NewConfigStore(true, hbbsAddr, hbbrAddr, reqKey, false)
	ctrlRC := NewRendezvousClient(ctrlCfg.Identity(), 0, nil, nil)
	ctrlRC.Start(hbbsAddr, hbbrAddr, reqKey)
	defer ctrlRC.Stop()
	waitForConnected(t, ctrlRC)

	ctrl := NewControllerManager(ctrlCfg, ctrlRC)
	defer ctrl.CloseAll()

	// Wrong password must fail
	if _, err := ctrl.Connect(host.Identity().ID, "WRONG9", "files", false); err == nil {
		t.Fatalf("expected wrong password rejection")
	}

	// Correct password -> LAN direct E2EE
	pass := host.StatusSnapshot()["tempPass"].(string)
	cs, err := ctrl.Connect(host.Identity().ID, pass, "files", false)
	if err != nil {
		t.Fatalf("Connect direct: %v", err)
	}
	if cs.Transport != "lan" && cs.Transport != "p2p" {
		t.Fatalf("expected direct transport, got %s", cs.Transport)
	}

	events := make(chan protocol.SessionEnvelope, 128)
	cs.SetHandlers(func(env protocol.SessionEnvelope) {
		events <- env
	}, nil, nil)

	// Symlink escape must be rejected
	_ = cs.SendJSON(protocol.SessionEnvelope{Type: "fs.download", ReqID: "esc1", Payload: map[string]any{"path": "/evil_link"}})
	waitEvent := func(wantType string) protocol.SessionEnvelope {
		deadline := time.After(5 * time.Second)
		for {
			select {
			case ev := <-events:
				if ev.Type == wantType {
					return ev
				}
			case <-deadline:
				t.Fatalf("timeout waiting for event %s", wantType)
			}
		}
	}
	errEv := waitEvent("fs.error")
	if !strings.Contains(protocol.PayloadString(errEv.Payload, "message"), "超出") {
		t.Fatalf("unexpected symlink escape error: %+v", errEv)
	}

	// Upload + download SHA-256 verification
	data := bytes.Repeat([]byte("PULSEDESK_E2EE_FILE_CONTENT_"), 1500)
	sum := sha256.Sum256(data)
	wantHash := hex.EncodeToString(sum[:])

	_ = cs.SendJSON(protocol.SessionEnvelope{
		Type:  "fs.uploadStart",
		ReqID: "up1",
		Payload: map[string]any{
			"transferId": "up1",
			"dir":        "/",
			"name":       "verify.bin",
			"size":       len(data),
		},
	})
	waitEvent("fs.uploadAck")
	for off := 0; off < len(data); off += protocol.FileChunkBytes {
		end := off + protocol.FileChunkBytes
		if end > len(data) {
			end = len(data)
		}
		_ = cs.SendJSON(protocol.SessionEnvelope{
			Type: "fs.uploadChunk",
			Payload: map[string]any{
				"transferId": "up1",
				"dataB64":    base64.StdEncoding.EncodeToString(data[off:end]),
			},
		})
	}
	_ = cs.SendJSON(protocol.SessionEnvelope{
		Type:    "fs.uploadEnd",
		ReqID:   "up1",
		Payload: map[string]any{"transferId": "up1", "sha256": wantHash},
	})
	doneEv := waitEvent("fs.uploadDone")
	if protocol.PayloadString(doneEv.Payload, "sha256") != wantHash {
		t.Fatalf("upload sha mismatch: %+v", doneEv)
	}

	// Download back
	_ = cs.SendJSON(protocol.SessionEnvelope{Type: "fs.download", ReqID: "dl1", Payload: map[string]any{"path": "/verify.bin"}})
	var dlBuf bytes.Buffer
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-events:
			if ev.Type == "fs.downloadChunk" {
				b, _ := base64.StdEncoding.DecodeString(protocol.PayloadString(ev.Payload, "dataB64"))
				dlBuf.Write(b)
			} else if ev.Type == "fs.downloadEnd" {
				if protocol.PayloadString(ev.Payload, "sha256") != wantHash || !bytes.Equal(dlBuf.Bytes(), data) {
					t.Fatalf("download integrity mismatch")
				}
				goto termCheck
			}
		case <-deadline:
			t.Fatalf("download timeout")
		}
	}

termCheck:
	_ = cs.SendJSON(protocol.SessionEnvelope{Type: "term.open", Payload: map[string]any{"termId": "t1"}})
	time.Sleep(100 * time.Millisecond)
	_ = cs.SendJSON(protocol.SessionEnvelope{Type: "term.input", Payload: map[string]any{"termId": "t1", "data": "echo PULSEDESK_TERM_OK\n"}})
	var termAcc strings.Builder
	deadline = time.After(5 * time.Second)
	for {
		select {
		case ev := <-events:
			if ev.Type == "term.data" {
				termAcc.WriteString(protocol.PayloadString(ev.Payload, "data"))
				if strings.Contains(termAcc.String(), "PULSEDESK_TERM_OK") {
					goto tunnelCheck
				}
			}
		case <-deadline:
			t.Fatalf("terminal timeout, got: %s", termAcc.String())
		}
	}

tunnelCheck:
	tInfo, err := cs.AddTunnel(0, "127.0.0.1", httpPort)
	if err != nil {
		t.Fatalf("AddTunnel: %v", err)
	}
	httpClient := &http.Client{Timeout: 4 * time.Second}
	resp, err := httpClient.Get(fmt.Sprintf("http://127.0.0.1:%d/ping", tInfo.LocalPort))
	if err != nil {
		t.Fatalf("GET over E2EE tunnel: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "PULSEDESK_TUNNEL_HTTP_OK" {
		t.Fatalf("unexpected tunnel response: %q", string(body))
	}
}

func TestForcedRelayBlindnessAndWrongKeyRejection(t *testing.T) {
	reqKey, _, hbbr, hbbsAddr, realHBBRAddr := startTestInfra(t, 31216)

	// Place a sniffing TCP proxy in front of hbbr to prove relay only sees ciphertext!
	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("proxy listen: %v", err)
	}
	defer proxyLn.Close()
	proxyAddr := proxyLn.Addr().(*net.TCPAddr).String()

	var sniffMu sync.Mutex
	var sniffBuf bytes.Buffer
	go func() {
		for {
			in, err := proxyLn.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				up, err := net.DialTimeout("tcp", realHBBRAddr, 2*time.Second)
				if err != nil {
					return
				}
				defer up.Close()
				var wg sync.WaitGroup
				wg.Add(2)
				pipe := func(dst, src net.Conn) {
					defer wg.Done()
					buf := make([]byte, 8192)
					for {
						n, rerr := src.Read(buf)
						if n > 0 {
							sniffMu.Lock()
							sniffBuf.Write(buf[:n])
							sniffMu.Unlock()
							if _, werr := dst.Write(buf[:n]); werr != nil {
								return
							}
						}
						if rerr != nil {
							return
						}
					}
				}
				go pipe(up, c)
				go pipe(c, up)
				wg.Wait()
			}(in)
		}
	}()

	hostCfg, _ := NewConfigStore(true, hbbsAddr, proxyAddr, reqKey, false)
	host, err := NewHostEngine(HostOptions{
		RootDir:       t.TempDir(),
		DirectPort:    0,
		AllowTerminal: true,
		Ephemeral:     true,
	}, hostCfg)
	if err != nil {
		t.Fatalf("NewHostEngine: %v", err)
	}
	defer host.Stop()
	waitForConnected(t, host.Rendezvous())

	ctrlCfg, _ := NewConfigStore(true, hbbsAddr, proxyAddr, reqKey, true)
	ctrlRC := NewRendezvousClient(ctrlCfg.Identity(), 0, nil, nil)
	ctrlRC.Start(hbbsAddr, proxyAddr, reqKey)
	defer ctrlRC.Stop()
	waitForConnected(t, ctrlRC)

	ctrl := NewControllerManager(ctrlCfg, ctrlRC)
	defer ctrl.CloseAll()

	pass := host.StatusSnapshot()["tempPass"].(string)
	cs, err := ctrl.Connect(host.Identity().ID, pass, "terminal", true)
	if err != nil {
		t.Fatalf("Connect forced relay: %v", err)
	}
	if cs.Transport != "relay" {
		t.Fatalf("expected relay transport, got %s", cs.Transport)
	}

	marker := "SECRET_PLAINTEXT_TEST_9981"
	gotOut := make(chan string, 16)
	cs.SetHandlers(func(env protocol.SessionEnvelope) {
		if env.Type == "term.data" {
			gotOut <- protocol.PayloadString(env.Payload, "data")
		}
	}, nil, nil)
	_ = cs.SendJSON(protocol.SessionEnvelope{Type: "term.open", Payload: map[string]any{"termId": "r1"}})
	time.Sleep(100 * time.Millisecond)
	_ = cs.SendJSON(protocol.SessionEnvelope{Type: "term.input", Payload: map[string]any{"termId": "r1", "data": "echo " + marker + "\n"}})

	var acc strings.Builder
	deadline := time.After(5 * time.Second)
	found := false
	for !found {
		select {
		case chunk := <-gotOut:
			acc.WriteString(chunk)
			if strings.Contains(acc.String(), marker) {
				found = true
			}
		case <-deadline:
			t.Fatalf("relay terminal did not return marker, got: %s", acc.String())
		}
	}

	if hbbr.RelayedBytes.Load() == 0 {
		t.Fatalf("expected hbbr.RelayedBytes > 0")
	}
	sniffMu.Lock()
	wireBytes := sniffBuf.Bytes()
	sniffMu.Unlock()
	if bytes.Contains(wireBytes, []byte(marker)) {
		t.Fatalf("SECURITY FAILURE: relay proxy observed plaintext marker %q on wire!", marker)
	}

	// Wrong server key must be rejected by hbbs
	badKP, _ := server.GenerateKeyPair()
	badCfg, _ := NewConfigStore(true, hbbsAddr, realHBBRAddr, badKP.PubB64, true)
	badRC := NewRendezvousClient(badCfg.Identity(), 0, nil, nil)
	badRC.Start(hbbsAddr, realHBBRAddr, badKP.PubB64)
	defer badRC.Stop()
	time.Sleep(400 * time.Millisecond)
	ok, _, _, _, errMsg, _ := badRC.State()
	if ok || errMsg == "" {
		t.Fatalf("expected wrong server key client to fail rendezvous auth, ok=%v err=%q", ok, errMsg)
	}
}

func TestResolveRelayAddrCloudNAT(t *testing.T) {
	if got := resolveRelayAddr(":21117", "", "1.15.248.178"); got != "1.15.248.178:21117" {
		t.Fatalf("expected 1.15.248.178:21117, got %q", got)
	}
	if got := resolveRelayAddr("10.0.0.7:21117", "", "1.15.248.178"); got != "1.15.248.178:21117" {
		t.Fatalf("expected 1.15.248.178:21117, got %q", got)
	}
	if got := resolveRelayAddr("10.0.0.7:21117", "", "10.0.0.7"); got != "10.0.0.7:21117" {
		t.Fatalf("expected 10.0.0.7:21117, got %q", got)
	}
	if got := resolveRelayAddr("", "", "https://pulsedesk-global-yyl5aq42ua-uw.a.run.app"); got != "wss://pulsedesk-global-yyl5aq42ua-uw.a.run.app/ws/hbbr" {
		t.Fatalf("expected wss hbbr URL, got %q", got)
	}
}

func TestDualRegionSmartRoutingAndCrossBorderE2EE(t *testing.T) {
	// 1. Start Mainland China (CN) raw TCP/UDP VPS server (with mandatory Ed25519 ServerKey)
	cnKey, _, _, cnHBBS, cnHBBR := startTestInfra(t, 31416)

	// 2. Start Overseas Google Cloud HTTP/WebSocket unified server
	cloudKP, err := server.GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}
	cloudSrv, err := server.NewCloudServer(server.CloudConfig{
		Version:     "1.1.0",
		RegionLabel: "global",
		DataDir:     t.TempDir(),
		KeyPair:     &cloudKP,
		LimitMbps:   64,
		TotalMbps:   128,
	})
	if err != nil {
		t.Fatalf("NewCloudServer: %v", err)
	}
	cloudLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen cloud: %v", err)
	}
	cloudHTTP := &http.Server{Handler: cloudSrv.Handler()}
	go func() { _ = cloudHTTP.Serve(cloudLn) }()
	t.Cleanup(func() {
		_ = cloudHTTP.Close()
		cloudSrv.Stop()
	})
	globalURL := fmt.Sprintf("http://127.0.0.1:%d", cloudLn.Addr().(*net.TCPAddr).Port)

	dualDef := DefaultRoutingConfig{
		RegionMode:   "auto",
		CNServer:     cnHBBS,
		CNRelay:      cnHBBR,
		CNKey:        cnKey,
		GlobalServer: globalURL,
		AlwaysRelay:  true,
	}

	// 3. Overseas Host & Overseas Controller (auto Geo-IP -> selects Google Cloud + standby on CN VPS)
	t.Setenv("PULSEDESK_FORCE_GEO_IP", "136.119.14.4")
	globalHostCfg, _ := NewConfigStoreDual(true, dualDef)
	globalHost, err := NewHostEngine(HostOptions{
		RootDir:       t.TempDir(),
		DirectPort:    0,
		AllowTerminal: true,
		Ephemeral:     true,
	}, globalHostCfg)
	if err != nil {
		t.Fatalf("NewHostEngine globalHost: %v", err)
	}
	defer globalHost.Stop()
	waitForConnected(t, globalHost.Rendezvous())
	waitForConnected(t, globalHost.StandbyRendezvous())

	snapG := globalHost.StatusSnapshot()
	if snapG["activeNode"] != "global" {
		t.Fatalf("expected overseas client to auto-select global node, got %v", snapG["activeNode"])
	}
	if snapG["standbyConnected"] != true {
		t.Fatalf("expected overseas host standbyConnected=true on CN VPS")
	}

	globalCtrlCfg, _ := NewConfigStoreDual(true, dualDef)
	globalCtrlHost, err := NewHostEngine(HostOptions{
		RootDir:    t.TempDir(),
		DirectPort: 0,
		Ephemeral:  true,
	}, globalCtrlCfg)
	if err != nil {
		t.Fatalf("NewHostEngine globalCtrlHost: %v", err)
	}
	defer globalCtrlHost.Stop()
	waitForConnected(t, globalCtrlHost.Rendezvous())
	waitForConnected(t, globalCtrlHost.StandbyRendezvous())
	globalCtrl := NewControllerManagerWithHost(globalCtrlCfg, globalCtrlHost)
	defer globalCtrl.CloseAll()

	// 4. Mainland China Host & Controller (auto Geo-IP -> selects CN VPS, standby disabled!)
	t.Setenv("PULSEDESK_FORCE_GEO_IP", "1.15.248.178")
	cnHostCfg, _ := NewConfigStoreDual(true, dualDef)
	cnHost, err := NewHostEngine(HostOptions{
		RootDir:       t.TempDir(),
		DirectPort:    0,
		AllowTerminal: true,
		Ephemeral:     true,
	}, cnHostCfg)
	if err != nil {
		t.Fatalf("NewHostEngine cnHost: %v", err)
	}
	defer cnHost.Stop()
	waitForConnected(t, cnHost.Rendezvous())

	snapCN := cnHost.StatusSnapshot()
	if snapCN["activeNode"] != "cn" {
		t.Fatalf("expected Mainland client to auto-select cn node, got %v", snapCN["activeNode"])
	}
	if snapCN["standbyEnabled"] != false {
		t.Fatalf("expected Mainland client standbyEnabled=false to avoid GFW retries")
	}
	cnCtrl := NewControllerManagerWithHost(cnHostCfg, cnHost)
	defer cnCtrl.CloseAll()

	// 5. Verify Global <-> Global E2EE session over WebSocket blind relay (/ws/hbbr)
	globalPass := snapG["tempPass"].(string)
	csGG, err := globalCtrl.Connect(globalHost.Identity().ID, globalPass, "terminal", true)
	if err != nil {
		t.Fatalf("Global->Global WebSocket relay connect failed: %v", err)
	}
	if csGG.Transport != "relay" || csGG.ViaNode != "global" {
		t.Fatalf("expected relay via global, got transport=%s viaNode=%s", csGG.Transport, csGG.ViaNode)
	}
	csGG.Close("done", true)

	// 6. Verify Merged Online Query sees BOTH Overseas and Mainland peers
	merged, err := globalCtrlHost.QueryOnlineMerged([]string{globalHost.Identity().ID, cnHost.Identity().ID})
	if err != nil || len(merged) != 2 || !merged[0] || !merged[1] {
		t.Fatalf("expected merged online [true, true], got %v (err=%v)", merged, err)
	}

	// 7. Cross-border Direction A: Overseas Controller -> Mainland Host (automatic fallback Global -> CN)
	cnPass := snapCN["tempPass"].(string)
	csGC, err := globalCtrl.Connect(cnHost.Identity().ID, cnPass, "files", true)
	if err != nil {
		t.Fatalf("Global->CN cross-border connect failed: %v", err)
	}
	if csGC.ViaNode != "cn" {
		t.Fatalf("expected Global->CN fallback viaNode=cn, got %s", csGC.ViaNode)
	}
	csGC.Close("done", true)

	// 8. Cross-border Direction B: Mainland Controller -> Overseas Host (via standby CN registration + AltServerSigs)
	csCG, err := cnCtrl.Connect(globalHost.Identity().ID, globalPass, "files", true)
	if err != nil {
		t.Fatalf("CN->Global cross-border connect failed: %v", err)
	}
	if csCG.ViaNode != "cn" {
		t.Fatalf("expected CN->Global connect viaNode=cn without touching Google, got %s", csCG.ViaNode)
	}
	csCG.Close("done", true)
}

