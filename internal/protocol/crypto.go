package protocol

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"
)

const (
	hsTimeout    = 12 * time.Second
	maxHsPayload = 16 * 1024
)

func SignPeerCert(serverPriv ed25519.PrivateKey, peerID string, peerPub ed25519.PublicKey) []byte {
	msg := []byte("pulsedesk-idpk-v1|" + peerID + "|" + base64.StdEncoding.EncodeToString(peerPub))
	return ed25519.Sign(serverPriv, msg)
}

func VerifyPeerCert(serverPub ed25519.PublicKey, peerID string, peerPub ed25519.PublicKey, sig []byte) bool {
	if len(serverPub) != ed25519.PublicKeySize || len(peerPub) != ed25519.PublicKeySize || len(sig) != ed25519.SignatureSize {
		return false
	}
	msg := []byte("pulsedesk-idpk-v1|" + peerID + "|" + base64.StdEncoding.EncodeToString(peerPub))
	return ed25519.Verify(serverPub, msg, sig)
}

type helloHost struct {
	HostID        string   `json:"hostId"`
	HostEdPub     []byte   `json:"hostEdPub"`
	ServerSig     []byte   `json:"serverSig"`
	AltServerSigs [][]byte `json:"altServerSigs,omitempty"`
	EphPub        []byte   `json:"ephPub"`
	Nonce         []byte   `json:"nonce"`
	PassSalt      []byte   `json:"passSalt"`
}

type helloCtrl struct {
	EphPub []byte `json:"ephPub"`
	Nonce  []byte `json:"nonce"`
}

type hostProof struct {
	Sig []byte `json:"sig"`
}

func computeTranscript(hostID string, hostEph, ctrlEph, hostNonce, ctrlNonce []byte) [32]byte {
	h := sha256.New()
	h.Write([]byte("pulsedesk-hs-v1|"))
	h.Write([]byte(hostID))
	h.Write([]byte("|"))
	h.Write(hostEph)
	h.Write([]byte("|"))
	h.Write(ctrlEph)
	h.Write([]byte("|"))
	h.Write(hostNonce)
	h.Write([]byte("|"))
	h.Write(ctrlNonce)
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

func deriveAESGCM(shared, salt []byte, info string) (cipher.AEAD, error) {
	key, err := hkdf.Key(sha256.New, shared, salt, info, 32)
	if err != nil {
		return nil, err
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

// EncryptedConn provides bidirectional AES-256-GCM framing with monotonic nonces and AAD.
type EncryptedConn struct {
	raw     net.Conn
	sendAE  cipher.AEAD
	recvAE  cipher.AEAD
	writeMu sync.Mutex
	readMu  sync.Mutex
	sendSeq uint64
	recvSeq uint64
}

func (c *EncryptedConn) RemoteAddr() net.Addr {
	return c.raw.RemoteAddr()
}

func (c *EncryptedConn) Close() error {
	return c.raw.Close()
}

func (c *EncryptedConn) SetDeadline(t time.Time) error {
	return c.raw.SetDeadline(t)
}

func (c *EncryptedConn) SetReadDeadline(t time.Time) error {
	return c.raw.SetReadDeadline(t)
}

func (c *EncryptedConn) WriteFrame(msgType byte, payload []byte) error {
	if len(payload) > MaxSessionFrame {
		return fmt.Errorf("outbound payload exceeds limit: %d", len(payload))
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	seq := c.sendSeq
	c.sendSeq++

	var nonce [12]byte
	var aad [8]byte
	binary.BigEndian.PutUint64(nonce[4:12], seq)
	binary.BigEndian.PutUint64(aad[:], seq)

	plain := make([]byte, 1+len(payload))
	plain[0] = msgType
	copy(plain[1:], payload)

	ct := c.sendAE.Seal(nil, nonce[:], plain, aad[:])
	var lenHdr [4]byte
	binary.BigEndian.PutUint32(lenHdr[:], uint32(len(ct)))

	_ = c.raw.SetWriteDeadline(time.Now().Add(20 * time.Second))
	if _, err := c.raw.Write(lenHdr[:]); err != nil {
		return err
	}
	_, err := c.raw.Write(ct)
	return err
}

func (c *EncryptedConn) WriteJSON(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.WriteFrame(MsgJSON, raw)
}

func (c *EncryptedConn) ReadFrame(maxSize uint32) (byte, []byte, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()

	var lenHdr [4]byte
	if _, err := io.ReadFull(c.raw, lenHdr[:]); err != nil {
		return 0, nil, err
	}
	ctLen := binary.BigEndian.Uint32(lenHdr[:])
	overhead := uint32(c.recvAE.Overhead())
	if ctLen < 1+overhead || ctLen > maxSize+1+overhead {
		return 0, nil, fmt.Errorf("invalid encrypted frame size: %d", ctLen)
	}
	ct := make([]byte, ctLen)
	if _, err := io.ReadFull(c.raw, ct); err != nil {
		return 0, nil, err
	}

	seq := c.recvSeq
	c.recvSeq++

	var nonce [12]byte
	var aad [8]byte
	binary.BigEndian.PutUint64(nonce[4:12], seq)
	binary.BigEndian.PutUint64(aad[:], seq)

	plain, err := c.recvAE.Open(nil, nonce[:], ct, aad[:])
	if err != nil {
		return 0, nil, errors.New("e2ee decrypt/auth failed")
	}
	if len(plain) < 1 {
		return 0, nil, errors.New("empty decrypted frame")
	}
	return plain[0], plain[1:], nil
}

func HandshakeAsHost(raw net.Conn, hostID string, hostPriv ed25519.PrivateKey, serverSig []byte, passSalt []byte) (*EncryptedConn, [32]byte, error) {
	return HandshakeAsHostWithAltCerts(raw, hostID, hostPriv, serverSig, nil, passSalt)
}

func HandshakeAsHostWithAltCerts(raw net.Conn, hostID string, hostPriv ed25519.PrivateKey, serverSig []byte, altSigs [][]byte, passSalt []byte) (*EncryptedConn, [32]byte, error) {
	var zero [32]byte
	_ = raw.SetDeadline(time.Now().Add(hsTimeout))
	defer func() { _ = raw.SetDeadline(time.Time{}) }()

	curve := ecdh.X25519()
	ephPriv, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		return nil, zero, err
	}
	hostNonce := RandomBytes(32)
	hostEdPub := hostPriv.Public().(ed25519.PublicKey)

	hh, err := json.Marshal(helloHost{
		HostID:        hostID,
		HostEdPub:     hostEdPub,
		ServerSig:     serverSig,
		AltServerSigs: altSigs,
		EphPub:        ephPriv.PublicKey().Bytes(),
		Nonce:         hostNonce,
		PassSalt:      passSalt,
	})
	if err != nil {
		return nil, zero, err
	}
	if err := WriteFrame(raw, MsgJSON, hh); err != nil {
		return nil, zero, fmt.Errorf("send HelloHost: %w", err)
	}

	mt, cb, err := ReadFrame(raw, maxHsPayload)
	if err != nil || mt != MsgJSON {
		return nil, zero, errors.New("read HelloCtrl failed")
	}
	var hc helloCtrl
	if err := json.Unmarshal(cb, &hc); err != nil || len(hc.Nonce) != 32 {
		return nil, zero, errors.New("invalid HelloCtrl")
	}
	ctrlEphPub, err := curve.NewPublicKey(hc.EphPub)
	if err != nil {
		return nil, zero, errors.New("invalid controller X25519 key")
	}

	transcript := computeTranscript(hostID, ephPriv.PublicKey().Bytes(), hc.EphPub, hostNonce, hc.Nonce)
	pf, err := json.Marshal(hostProof{Sig: ed25519.Sign(hostPriv, transcript[:])})
	if err != nil {
		return nil, zero, err
	}
	if err := WriteFrame(raw, MsgJSON, pf); err != nil {
		return nil, zero, fmt.Errorf("send HostProof: %w", err)
	}

	shared, err := ephPriv.ECDH(ctrlEphPub)
	if err != nil {
		return nil, zero, err
	}
	salt := append(append([]byte(nil), hostNonce...), hc.Nonce...)
	sendAE, err := deriveAESGCM(shared, salt, "pulsedesk-h2c")
	if err != nil {
		return nil, zero, err
	}
	recvAE, err := deriveAESGCM(shared, salt, "pulsedesk-c2h")
	if err != nil {
		return nil, zero, err
	}
	return &EncryptedConn{raw: raw, sendAE: sendAE, recvAE: recvAE}, transcript, nil
}

// HandshakeAsController verifies the server-signed IdPk (when serverPub is configured)
// and the host's ephemeral transcript signature, establishing AES-256-GCM E2EE.
func HandshakeAsController(raw net.Conn, targetID string, serverPub ed25519.PublicKey) (*EncryptedConn, [32]byte, []byte, error) {
	var zero [32]byte
	_ = raw.SetDeadline(time.Now().Add(hsTimeout))
	defer func() { _ = raw.SetDeadline(time.Time{}) }()

	mt, hb, err := ReadFrame(raw, maxHsPayload)
	if err != nil || mt != MsgJSON {
		return nil, zero, nil, errors.New("read HelloHost failed")
	}
	var hh helloHost
	if err := json.Unmarshal(hb, &hh); err != nil {
		return nil, zero, nil, errors.New("invalid HelloHost")
	}
	if hh.HostID != targetID {
		return nil, zero, nil, errors.New("被控端 ID 不匹配，拒绝连接")
	}
	if len(hh.HostEdPub) != ed25519.PublicKeySize || len(hh.Nonce) != 32 || len(hh.PassSalt) < 8 {
		return nil, zero, nil, errors.New("被控端握手参数无效")
	}
	if len(serverPub) == ed25519.PublicKeySize {
		hostPub := ed25519.PublicKey(hh.HostEdPub)
		validCert := VerifyPeerCert(serverPub, targetID, hostPub, hh.ServerSig)
		if !validCert {
			for _, alt := range hh.AltServerSigs {
				if VerifyPeerCert(serverPub, targetID, hostPub, alt) {
					validCert = true
					break
				}
			}
		}
		if !validCert {
			return nil, zero, nil, errors.New("服务器签名校验失败：可能存在中间人攻击或服务器公钥不匹配")
		}
	}

	curve := ecdh.X25519()
	hostEphPub, err := curve.NewPublicKey(hh.EphPub)
	if err != nil {
		return nil, zero, nil, errors.New("invalid host X25519 key")
	}
	ctrlEphPriv, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		return nil, zero, nil, err
	}
	ctrlNonce := RandomBytes(32)

	hc, err := json.Marshal(helloCtrl{
		EphPub: ctrlEphPriv.PublicKey().Bytes(),
		Nonce:  ctrlNonce,
	})
	if err != nil {
		return nil, zero, nil, err
	}
	if err := WriteFrame(raw, MsgJSON, hc); err != nil {
		return nil, zero, nil, fmt.Errorf("send HelloCtrl: %w", err)
	}

	transcript := computeTranscript(targetID, hh.EphPub, ctrlEphPriv.PublicKey().Bytes(), hh.Nonce, ctrlNonce)
	mt, pb, err := ReadFrame(raw, maxHsPayload)
	if err != nil || mt != MsgJSON {
		return nil, zero, nil, errors.New("read HostProof failed")
	}
	var pf hostProof
	if err := json.Unmarshal(pb, &pf); err != nil || len(pf.Sig) != ed25519.SignatureSize {
		return nil, zero, nil, errors.New("invalid HostProof")
	}
	if !ed25519.Verify(ed25519.PublicKey(hh.HostEdPub), transcript[:], pf.Sig) {
		return nil, zero, nil, errors.New("被控端身份签名校验失败")
	}

	shared, err := ctrlEphPriv.ECDH(hostEphPub)
	if err != nil {
		return nil, zero, nil, err
	}
	salt := append(append([]byte(nil), hh.Nonce...), ctrlNonce...)
	recvAE, err := deriveAESGCM(shared, salt, "pulsedesk-h2c")
	if err != nil {
		return nil, zero, nil, err
	}
	sendAE, err := deriveAESGCM(shared, salt, "pulsedesk-c2h")
	if err != nil {
		return nil, zero, nil, err
	}
	return &EncryptedConn{raw: raw, sendAE: sendAE, recvAE: recvAE}, transcript, hh.PassSalt, nil
}

func DerivePassKey(password string, salt []byte) ([]byte, error) {
	norm := strings.ToUpper(strings.TrimSpace(password))
	return pbkdf2.Key(sha256.New, norm, salt, 60000, 32)
}

func ComputeAuthProof(passKey []byte, transcript [32]byte) []byte {
	mac := hmac.New(sha256.New, passKey)
	mac.Write(transcript[:])
	return mac.Sum(nil)
}

func VerifyAuthProof(passKey []byte, transcript [32]byte, proof []byte) bool {
	expected := ComputeAuthProof(passKey, transcript)
	return len(proof) == len(expected) && subtle.ConstantTimeCompare(expected, proof) == 1
}
