package server

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const PeerOnlineWindow = 30 * time.Second

type PeerRecord struct {
	ID           string   `json:"id"`
	UUID         string   `json:"uuid"`
	PubKeyB64    string   `json:"pubKeyB64"`
	LastIP       string   `json:"lastIp"`
	LastUDPAddr  string   `json:"-"`
	DirectPort   int      `json:"directPort"`
	LANAddrs     []string `json:"lanAddrs"`
	LastSeenUnix int64    `json:"-"` // Reset on reload; requires fresh heartbeat
}

type PeerStore struct {
	mu       sync.RWMutex
	filePath string
	peers    map[string]*PeerRecord
}

func NewPeerStore(dataDir string) (*PeerStore, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	ps := &PeerStore{
		filePath: filepath.Join(dataDir, "peers.json"),
		peers:    make(map[string]*PeerRecord),
	}
	if raw, err := os.ReadFile(ps.filePath); err == nil {
		var saved map[string]*PeerRecord
		if json.Unmarshal(raw, &saved) == nil {
			for k, v := range saved {
				if v != nil && v.ID == k {
					v.LastSeenUnix = 0
					ps.peers[k] = v
				}
			}
		}
	}
	return ps, nil
}

func (ps *PeerStore) saveLocked() {
	raw, err := json.MarshalIndent(ps.peers, "", "  ")
	if err != nil {
		return
	}
	tmp := ps.filePath + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, ps.filePath)
	}
}

func (ps *PeerStore) AssignIDLocked() string {
	for i := 0; i < 32; i++ {
		n, err := rand.Int(rand.Reader, big.NewInt(799_999_999))
		if err != nil {
			continue
		}
		id := int64(100_000_000) + n.Int64()
		s := jsonNum9(id)
		if _, exists := ps.peers[s]; !exists {
			return s
		}
	}
	return "888888888"
}

func jsonNum9(n int64) string {
	var b [9]byte
	for i := 8; i >= 0; i-- {
		b[i] = byte('0' + (n % 10))
		n /= 10
	}
	return string(b[:])
}

// RegisterPk enforces RustDesk-style anti-hijack rules:
// - Reject if UUID changes for an existing ID
// - Reject if both LastIP and PubKey change simultaneously
func (ps *PeerStore) RegisterPk(id, uuid, pubKeyB64, ip string, directPort int, lanAddrs []string) (*PeerRecord, error) {
	ps.mu.Lock()
	defer ps.mu.Unlock()

	if id == "" || len(id) > 64 {
		id = ps.AssignIDLocked()
	}
	if uuid == "" || pubKeyB64 == "" {
		return nil, errors.New("缺少 UUID 或设备公钥")
	}

	existing := ps.peers[id]
	if existing != nil {
		if existing.UUID != "" && existing.UUID != uuid {
			return nil, errors.New("ID 已被其他设备绑定 (UUID 不匹配)")
		}
		if existing.LastIP != "" && existing.LastIP != ip && existing.PubKeyB64 != "" && existing.PubKeyB64 != pubKeyB64 {
			return nil, errors.New("拒绝同时变更设备 IP 与公钥")
		}
	}

	rec := &PeerRecord{
		ID:           id,
		UUID:         uuid,
		PubKeyB64:    pubKeyB64,
		LastIP:       ip,
		DirectPort:   directPort,
		LANAddrs:     lanAddrs,
		LastSeenUnix: time.Now().Unix(),
	}
	if existing != nil {
		rec.LastUDPAddr = existing.LastUDPAddr
	}
	ps.peers[id] = rec
	ps.saveLocked()
	cp := *rec
	return &cp, nil
}

// TouchUDP updates liveness and observed UDP endpoint for known peers.
func (ps *PeerStore) TouchUDP(id, ip, udpAddr string) (exists bool, needPk bool) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	rec := ps.peers[id]
	if rec == nil || rec.PubKeyB64 == "" {
		return rec != nil, true
	}
	ipChanged := rec.LastIP != "" && rec.LastIP != ip && ip != "127.0.0.1" && ip != "::1"
	rec.LastUDPAddr = udpAddr
	rec.LastSeenUnix = time.Now().Unix()
	if ipChanged {
		return true, true
	}
	if rec.LastIP == "" {
		rec.LastIP = ip
	}
	return true, false
}

func (ps *PeerStore) TouchAlive(id string) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if rec := ps.peers[id]; rec != nil {
		rec.LastSeenUnix = time.Now().Unix()
	}
}

func (ps *PeerStore) Get(id string) (*PeerRecord, bool) {
	ps.mu.RLock()
	defer ps.mu.RUnlock()
	rec := ps.peers[id]
	if rec == nil {
		return nil, false
	}
	cp := *rec
	return &cp, true
}

func (ps *PeerStore) IsOnline(id string) bool {
	ps.mu.RLock()
	defer ps.mu.RUnlock()
	rec := ps.peers[id]
	if rec == nil || rec.LastSeenUnix == 0 {
		return false
	}
	return time.Since(time.Unix(rec.LastSeenUnix, 0)) <= PeerOnlineWindow
}

func (ps *PeerStore) OnlineBitmap(ids []string) []bool {
	out := make([]bool, len(ids))
	for i, id := range ids {
		out[i] = ps.IsOnline(id)
	}
	return out
}

func (ps *PeerStore) Stats() (online, total int) {
	ps.mu.RLock()
	defer ps.mu.RUnlock()
	total = len(ps.peers)
	now := time.Now()
	for _, rec := range ps.peers {
		if rec.LastSeenUnix > 0 && now.Sub(time.Unix(rec.LastSeenUnix, 0)) <= PeerOnlineWindow {
			online++
		}
	}
	return online, total
}
