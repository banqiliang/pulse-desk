package protocol

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"testing"
)

func TestWireAndScreenFrames(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteFrame(&buf, MsgJSON, []byte(`{"ok":true}`)); err != nil {
		t.Fatal(err)
	}
	mt, payload, err := ReadFrame(&buf, MaxSignalingFrame)
	if err != nil || mt != MsgJSON || string(payload) != `{"ok":true}` {
		t.Fatalf("unexpected frame: mt=%d payload=%q err=%v", mt, string(payload), err)
	}

	// Oversized rejection
	buf.Reset()
	_ = WriteFrame(&buf, MsgJSON, make([]byte, 200))
	if _, _, err := ReadFrame(&buf, 100); err == nil {
		t.Fatal("expected maxSize error")
	}

	// Screen frame round-trip
	jpg := []byte{0xff, 0xd8, 0xff, 0xe0, 1, 2, 3, 4}
	packed := PackScreenFrame(FrameTypeJPEG, 0, FlagKeyframe, 1920, 1080, 99, jpg)
	ft, w, h, seq, body, err := UnpackScreenFrame(packed)
	if err != nil || ft != FrameTypeJPEG || w != 1920 || h != 1080 || seq != 99 || !bytes.Equal(body, jpg) {
		t.Fatalf("screen unpack failed: %v", err)
	}

	// Tunnel round-trip
	tp := PackTunnelData(77, []byte("hello-tunnel"))
	sid, tdata, err := UnpackTunnelData(tp)
	if err != nil || sid != 77 || string(tdata) != "hello-tunnel" {
		t.Fatalf("tunnel unpack failed: %v", err)
	}
}

func TestE2EEHandshakeAndMITMRejection(t *testing.T) {
	srvPub, srvPriv, _ := ed25519.GenerateKey(rand.Reader)
	evilPub, _, _ := ed25519.GenerateKey(rand.Reader)
	hostPub, hostPriv, _ := ed25519.GenerateKey(rand.Reader)
	hostID := "382914605"
	cert := SignPeerCert(srvPriv, hostID, hostPub)
	if !VerifyPeerCert(srvPub, hostID, hostPub, cert) {
		t.Fatal("valid peer cert rejected")
	}
	if VerifyPeerCert(evilPub, hostID, hostPub, cert) {
		t.Fatal("wrong server key accepted")
	}

	// Valid handshake + encrypted message round-trip
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	salt := RandomBytes(16)
	hostErr := make(chan error, 1)
	var hostEC *EncryptedConn
	var hostTr [32]byte
	go func() {
		var err error
		hostEC, hostTr, err = HandshakeAsHost(c1, hostID, hostPriv, cert, salt)
		hostErr <- err
	}()

	ctrlEC, ctrlTr, gotSalt, err := HandshakeAsController(c2, hostID, srvPub)
	if err != nil {
		t.Fatalf("HandshakeAsController failed: %v", err)
	}
	if err := <-hostErr; err != nil {
		t.Fatalf("HandshakeAsHost failed: %v", err)
	}
	if hostTr != ctrlTr || !bytes.Equal(salt, gotSalt) {
		t.Fatal("transcript or salt mismatch")
	}

	// PBKDF2 challenge-response
	pk, err := DerivePassKey("AbC123", salt)
	if err != nil {
		t.Fatal(err)
	}
	proof := ComputeAuthProof(pk, ctrlTr)
	if !VerifyAuthProof(pk, hostTr, proof) {
		t.Fatal("valid password proof rejected")
	}
	wrongPk, _ := DerivePassKey("WRONG1", salt)
	if VerifyAuthProof(wrongPk, hostTr, proof) {
		t.Fatal("wrong password proof accepted")
	}

	// Bidirectional encrypted frame
	done := make(chan []byte, 1)
	go func() {
		_, data, err := hostEC.ReadFrame(MaxSessionFrame)
		if err != nil {
			t.Errorf("host ReadFrame: %v", err)
		}
		done <- data
	}()
	if err := ctrlEC.WriteFrame(MsgJSON, []byte(`{"secret":"TOP_SECRET_E2EE"}`)); err != nil {
		t.Fatal(err)
	}
	if got := string(<-done); got != `{"secret":"TOP_SECRET_E2EE"}` {
		t.Fatalf("unexpected decrypted payload: %s", got)
	}

	// MITM wrong serverPub must fail
	m1, m2 := net.Pipe()
	defer m1.Close()
	defer m2.Close()
	go func() {
		_, _, _ = HandshakeAsHost(m1, hostID, hostPriv, cert, salt)
	}()
	if _, _, _, err := HandshakeAsController(m2, hostID, evilPub); err == nil {
		t.Fatal("expected MITM rejection with wrong server public key")
	}
}
