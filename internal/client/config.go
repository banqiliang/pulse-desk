package client

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"pulsedesk/internal/protocol"
)

type FavoriteEntry struct {
	ID      string `json:"id"`
	Alias   string `json:"alias"`
	AddedAt int64  `json:"addedAt"`
}

type RecentEntry struct {
	ID          string `json:"id"`
	Alias       string `json:"alias,omitempty"`
	Mode        string `json:"mode,omitempty"`
	Transport   string `json:"transport,omitempty"`
	ConnectedAt int64  `json:"connectedAt"`
}

// Identity stores the persistent device ID, UUID, and Ed25519 identity keypair.
// Never stores passwords.
type Identity struct {
	ID      string `json:"id"`
	UUID    string `json:"uuid"`
	PrivB64 string `json:"privB64"`
	PubB64  string `json:"pubB64"`
}

func (id Identity) PrivateKey() ed25519.PrivateKey {
	b, err := base64.StdEncoding.DecodeString(id.PrivB64)
	if err != nil || len(b) != ed25519.PrivateKeySize {
		return nil
	}
	return ed25519.PrivateKey(b)
}

func (id Identity) PublicKey() ed25519.PublicKey {
	b, err := base64.StdEncoding.DecodeString(id.PubB64)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil
	}
	return ed25519.PublicKey(b)
}

// ClientConfig persists non-secret server routing settings and address book entries.
// Passwords (both local fixed password and remote peer passwords) are NEVER saved here.
type ClientConfig struct {
	RegionMode   string          `json:"regionMode,omitempty"` // "auto" | "cn" | "global" | "custom"
	CNServer     string          `json:"cnServer,omitempty"`
	CNRelay      string          `json:"cnRelay,omitempty"`
	CNKey        string          `json:"cnKey,omitempty"`
	GlobalServer string          `json:"globalServer,omitempty"`
	GlobalRelay  string          `json:"globalRelay,omitempty"`
	GlobalKey    string          `json:"globalKey,omitempty"`
	IDServer     string          `json:"idServer"`
	RelayServer  string          `json:"relayServer"`
	ServerKey    string          `json:"serverKey"`
	AlwaysRelay  bool            `json:"alwaysRelay"`
	Favorites    []FavoriteEntry `json:"favorites"`
	Recents      []RecentEntry   `json:"recents"`
}

type DefaultRoutingConfig struct {
	RegionMode     string
	RegionExplicit bool
	ServerExplicit bool
	CNServer       string
	CNRelay        string
	CNKey          string
	GlobalServer   string
	GlobalRelay    string
	GlobalKey      string
	CustomServer   string
	CustomRelay    string
	CustomKey      string
	AlwaysRelay    bool
}

type RoutingUpdate struct {
	RegionMode   string  `json:"regionMode"`
	CNServer     string  `json:"cnServer"`
	CNRelay      string  `json:"cnRelay"`
	CNKey        string  `json:"cnKey"`
	GlobalServer string  `json:"globalServer"`
	GlobalRelay  string  `json:"globalRelay"`
	GlobalKey    string  `json:"globalKey"`
	IDServer     string  `json:"idServer"`
	RelayServer  string  `json:"relayServer"`
	ServerKey    string  `json:"serverKey"`
	AlwaysRelay  bool    `json:"alwaysRelay"`
	FixedPass    *string `json:"fixedPass,omitempty"`
}

type ConfigStore struct {
	mu        sync.Mutex
	ephemeral bool
	dir       string
	identity  Identity
	cfg       ClientConfig
}

func defaultConfigDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".pulsedesk")
}

func newFreshIdentity() (Identity, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return Identity{}, err
	}
	// Generate 9-digit numeric ID starting with 1-8
	b := protocol.RandomBytes(4)
	val := (uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])) % 799999999
	idNum := 100000000 + val
	var digits [9]byte
	for i := 8; i >= 0; i-- {
		digits[i] = byte('0' + (idNum % 10))
		idNum /= 10
	}
	return Identity{
		ID:      string(digits[:]),
		UUID:    protocol.RandomHex(16),
		PrivB64: base64.StdEncoding.EncodeToString(priv),
		PubB64:  base64.StdEncoding.EncodeToString(pub),
	}, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func NewConfigStore(ephemeral bool, defaultServer, defaultRelay, defaultKey string, defaultAlwaysRelay bool) (*ConfigStore, error) {
	srv := strings.TrimSpace(defaultServer)
	return NewConfigStoreDual(ephemeral, DefaultRoutingConfig{
		RegionMode:     "custom",
		ServerExplicit: srv != "",
		CustomServer:   srv,
		CustomRelay:    strings.TrimSpace(defaultRelay),
		CustomKey:      strings.TrimSpace(defaultKey),
		AlwaysRelay:    defaultAlwaysRelay,
	})
}

func NewConfigStoreDual(ephemeral bool, def DefaultRoutingConfig) (*ConfigStore, error) {
	defCNServer := strings.TrimSpace(def.CNServer)
	defCNRelay := strings.TrimSpace(def.CNRelay)
	defCNKey := strings.TrimSpace(def.CNKey)
	defGlobalServer := strings.TrimSpace(def.GlobalServer)
	defGlobalRelay := strings.TrimSpace(def.GlobalRelay)
	defGlobalKey := strings.TrimSpace(def.GlobalKey)
	defCustomServer := strings.TrimSpace(def.CustomServer)
	defCustomRelay := strings.TrimSpace(def.CustomRelay)
	defCustomKey := strings.TrimSpace(def.CustomKey)

	initialMode := NormalizeRegionMode(def.RegionMode)
	if def.RegionMode == "" {
		if defCNServer != "" || defGlobalServer != "" {
			initialMode = "auto"
		} else {
			initialMode = "custom"
		}
	}
	if def.ServerExplicit {
		initialMode = "custom"
	}

	cs := &ConfigStore{
		ephemeral: ephemeral,
		dir:       defaultConfigDir(),
		cfg: ClientConfig{
			RegionMode:   initialMode,
			CNServer:     defCNServer,
			CNRelay:      defCNRelay,
			CNKey:        defCNKey,
			GlobalServer: defGlobalServer,
			GlobalRelay:  defGlobalRelay,
			GlobalKey:    defGlobalKey,
			IDServer:     firstNonEmpty(defCustomServer, defCNServer, defGlobalServer),
			RelayServer:  firstNonEmpty(defCustomRelay, defCNRelay, defGlobalRelay),
			ServerKey:    firstNonEmpty(defCustomKey, defCNKey, defGlobalKey),
			AlwaysRelay:  def.AlwaysRelay,
			Favorites:    []FavoriteEntry{},
			Recents:      []RecentEntry{},
		},
	}

	if !ephemeral && cs.dir != "" {
		if err := os.MkdirAll(cs.dir, 0o700); err == nil {
			if raw, err := os.ReadFile(filepath.Join(cs.dir, "identity.json")); err == nil {
				var loaded Identity
				if json.Unmarshal(raw, &loaded) == nil && loaded.ID != "" && loaded.UUID != "" && loaded.PrivateKey() != nil {
					cs.identity = loaded
				}
			}
			if raw, err := os.ReadFile(filepath.Join(cs.dir, "config.json")); err == nil {
				var loaded ClientConfig
				if json.Unmarshal(raw, &loaded) == nil {
					if loaded.CNServer != "" {
						cs.cfg.CNServer = strings.TrimSpace(loaded.CNServer)
						cs.cfg.CNRelay = strings.TrimSpace(loaded.CNRelay)
						cs.cfg.CNKey = strings.TrimSpace(loaded.CNKey)
					}
					if loaded.GlobalServer != "" {
						cs.cfg.GlobalServer = strings.TrimSpace(loaded.GlobalServer)
						cs.cfg.GlobalRelay = strings.TrimSpace(loaded.GlobalRelay)
						cs.cfg.GlobalKey = strings.TrimSpace(loaded.GlobalKey)
					}
					if !def.ServerExplicit {
						if loaded.IDServer != "" {
							cs.cfg.IDServer = strings.TrimSpace(loaded.IDServer)
						}
						if loaded.RelayServer != "" {
							cs.cfg.RelayServer = strings.TrimSpace(loaded.RelayServer)
						}
						if loaded.ServerKey != "" {
							cs.cfg.ServerKey = strings.TrimSpace(loaded.ServerKey)
						}
					}
					if !def.RegionExplicit && !def.ServerExplicit {
						if loaded.RegionMode != "" {
							cs.cfg.RegionMode = NormalizeRegionMode(loaded.RegionMode)
						} else {
							// Seamless upgrade from v1.0.x single-server config.json
							hasDual := cs.cfg.CNServer != "" || cs.cfg.GlobalServer != ""
							legacySrv := strings.TrimSpace(loaded.IDServer)
							if hasDual && (legacySrv == "" || legacySrv == cs.cfg.CNServer || legacySrv == cs.cfg.GlobalServer) {
								cs.cfg.RegionMode = "auto"
							} else if legacySrv != "" {
								cs.cfg.RegionMode = "custom"
							}
						}
					}
					if !def.AlwaysRelay {
						cs.cfg.AlwaysRelay = loaded.AlwaysRelay
					}
					if loaded.Favorites != nil {
						cs.cfg.Favorites = loaded.Favorites
					}
					if loaded.Recents != nil {
						cs.cfg.Recents = loaded.Recents
					}
				}
			}
		}
	}

	if cs.identity.ID == "" {
		id, err := newFreshIdentity()
		if err != nil {
			return nil, err
		}
		cs.identity = id
		cs.saveIdentityLocked()
	}

	return cs, nil
}

func (cs *ConfigStore) saveIdentityLocked() {
	if cs.ephemeral || cs.dir == "" {
		return
	}
	_ = os.MkdirAll(cs.dir, 0o700)
	raw, err := json.MarshalIndent(cs.identity, "", "  ")
	if err != nil {
		return
	}
	p := filepath.Join(cs.dir, "identity.json")
	tmp := p + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, p)
	}
}

func (cs *ConfigStore) saveConfigLocked() {
	if cs.ephemeral || cs.dir == "" {
		return
	}
	_ = os.MkdirAll(cs.dir, 0o700)
	raw, err := json.MarshalIndent(cs.cfg, "", "  ")
	if err != nil {
		return
	}
	p := filepath.Join(cs.dir, "config.json")
	tmp := p + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, p)
	}
}

func (cs *ConfigStore) Identity() Identity {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return cs.identity
}

func (cs *ConfigStore) Config() ClientConfig {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cp := cs.cfg
	cp.Favorites = append([]FavoriteEntry{}, cs.cfg.Favorites...)
	cp.Recents = append([]RecentEntry{}, cs.cfg.Recents...)
	return cp
}

func (cs *ConfigStore) UpdateRouting(up RoutingUpdate) ClientConfig {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if strings.TrimSpace(up.RegionMode) == "" {
		// Backward-compatible legacy update payload ({idServer, relayServer, serverKey, alwaysRelay})
		cs.cfg.RegionMode = "custom"
		cs.cfg.IDServer = strings.TrimSpace(up.IDServer)
		cs.cfg.RelayServer = strings.TrimSpace(up.RelayServer)
		cs.cfg.ServerKey = strings.TrimSpace(up.ServerKey)
		cs.cfg.AlwaysRelay = up.AlwaysRelay
	} else {
		cs.cfg.RegionMode = NormalizeRegionMode(up.RegionMode)
		cs.cfg.CNServer = strings.TrimSpace(up.CNServer)
		cs.cfg.CNRelay = strings.TrimSpace(up.CNRelay)
		cs.cfg.CNKey = strings.TrimSpace(up.CNKey)
		cs.cfg.GlobalServer = strings.TrimSpace(up.GlobalServer)
		cs.cfg.GlobalRelay = strings.TrimSpace(up.GlobalRelay)
		cs.cfg.GlobalKey = strings.TrimSpace(up.GlobalKey)
		cs.cfg.IDServer = strings.TrimSpace(up.IDServer)
		cs.cfg.RelayServer = strings.TrimSpace(up.RelayServer)
		cs.cfg.ServerKey = strings.TrimSpace(up.ServerKey)
		cs.cfg.AlwaysRelay = up.AlwaysRelay
	}
	cs.saveConfigLocked()
	return cs.cfg
}

func (cs *ConfigStore) UpdateServer(idServer, relayServer, serverKey string, alwaysRelay bool) ClientConfig {
	return cs.UpdateRouting(RoutingUpdate{
		RegionMode:  "custom",
		IDServer:    idServer,
		RelayServer: relayServer,
		ServerKey:   serverKey,
		AlwaysRelay: alwaysRelay,
	})
}

func (cs *ConfigStore) UpsertFavorite(id, alias string, nowMs int64) []FavoriteEntry {
	nid := protocol.NormalizeID(id)
	if len(nid) < 6 {
		return cs.Config().Favorites
	}
	alias = strings.TrimSpace(alias)
	if len(alias) > 64 {
		alias = alias[:64]
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	found := false
	for i := range cs.cfg.Favorites {
		if cs.cfg.Favorites[i].ID == nid {
			cs.cfg.Favorites[i].Alias = alias
			found = true
			break
		}
	}
	if !found {
		cs.cfg.Favorites = append([]FavoriteEntry{{ID: nid, Alias: alias, AddedAt: nowMs}}, cs.cfg.Favorites...)
	}
	if len(cs.cfg.Favorites) > 100 {
		cs.cfg.Favorites = cs.cfg.Favorites[:100]
	}
	cs.saveConfigLocked()
	return append([]FavoriteEntry{}, cs.cfg.Favorites...)
}

func (cs *ConfigStore) RemoveFavorite(id string) []FavoriteEntry {
	nid := protocol.NormalizeID(id)
	cs.mu.Lock()
	defer cs.mu.Unlock()
	var out []FavoriteEntry
	for _, f := range cs.cfg.Favorites {
		if f.ID != nid {
			out = append(out, f)
		}
	}
	if out == nil {
		out = []FavoriteEntry{}
	}
	cs.cfg.Favorites = out
	cs.saveConfigLocked()
	return append([]FavoriteEntry{}, out...)
}

func (cs *ConfigStore) RecordRecent(id, mode, transport string, nowMs int64) {
	nid := protocol.NormalizeID(id)
	if nid == "" {
		return
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	alias := ""
	for _, f := range cs.cfg.Favorites {
		if f.ID == nid {
			alias = f.Alias
			break
		}
	}
	out := []RecentEntry{{ID: nid, Alias: alias, Mode: mode, Transport: transport, ConnectedAt: nowMs}}
	for _, r := range cs.cfg.Recents {
		if r.ID != nid {
			out = append(out, r)
		}
		if len(out) >= 20 {
			break
		}
	}
	cs.cfg.Recents = out
	cs.saveConfigLocked()
}
