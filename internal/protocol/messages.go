package protocol

// =========================================================================
// Rendezvous (hbbs) & Relay (hbbr) Messages
// =========================================================================

type RendezvousMsg struct {
	Type    string         `json:"type"`
	Payload map[string]any `json:"payload"`
}

type NatReply struct {
	ObservedIP   string `json:"observedIp"`
	ObservedPort int    `json:"observedPort"`
}

type GeoReply struct {
	OK              bool   `json:"ok"`
	ObservedIP      string `json:"observedIp"`
	Country         string `json:"country"`
	IsMainlandChina bool   `json:"isMainlandChina"`
	RecommendedNode string `json:"recommendedNode"`
}

type RegisterPeerUDP struct {
	Type string `json:"type"` // "register" | "nat"
	ID   string `json:"id,omitempty"`
	Key  string `json:"key,omitempty"`
}

type RegisterPeerUDPReply struct {
	OK           bool   `json:"ok"`
	NeedPk       bool   `json:"needPk"`
	ObservedIP   string `json:"observedIp"`
	ObservedPort int    `json:"observedPort"`
	Error        string `json:"error,omitempty"`
}

type PeerSubscribeReq struct {
	ID         string   `json:"id"`
	UUID       string   `json:"uuid"`
	PubKeyB64  string   `json:"pubKeyB64"`
	ServerKey  string   `json:"serverKey"`
	DirectPort int      `json:"directPort"`
	LANAddrs   []string `json:"lanAddrs"`
}

type PeerSubscribeRes struct {
	OK           bool   `json:"ok"`
	ID           string `json:"id"`
	SignedCert   []byte `json:"signedCert,omitempty"`
	ObservedIP   string `json:"observedIp,omitempty"`
	ObservedPort int    `json:"observedPort,omitempty"`
	Error        string `json:"error,omitempty"`
}

type OnlineQueryReq struct {
	IDs       []string `json:"ids"`
	ServerKey string   `json:"serverKey"`
}

type OnlineQueryRes struct {
	OK     bool   `json:"ok"`
	Online []bool `json:"online"`
	Error  string `json:"error,omitempty"`
}

type ConnectReq struct {
	TargetID         string   `json:"targetId"`
	ServerKey        string   `json:"serverKey"`
	RequesterNatType string   `json:"requesterNatType"`
	ForceRelay       bool     `json:"forceRelay"`
}

type ConnectRes struct {
	OK          bool     `json:"ok"`
	Code        string   `json:"code,omitempty"`
	Error       string   `json:"error,omitempty"`
	Mode        string   `json:"mode,omitempty"` // "lan" | "p2p" | "relay"
	DirectAddrs []string `json:"directAddrs,omitempty"`
	RelayServer string   `json:"relayServer,omitempty"`
	SessionUUID string   `json:"sessionUuid,omitempty"`
}

type IncomingSessionPush struct {
	SessionUUID string `json:"sessionUuid"`
	Mode        string `json:"mode"`
	RelayServer string `json:"relayServer"`
	FromIP      string `json:"fromIp"`
}

type RelayJoinReq struct {
	ServerKey   string `json:"serverKey"`
	SessionUUID string `json:"sessionUuid"`
}

// =========================================================================
// Peer-to-Peer E2EE Session Envelope
// =========================================================================

type SessionEnvelope struct {
	Type    string         `json:"type"`
	ReqID   string         `json:"reqId,omitempty"`
	Payload map[string]any `json:"payload"`
}

type AuthProofMsg struct {
	Proof []byte `json:"proof"`
	Mode  string `json:"mode"` // "desktop" | "files" | "terminal" | "tunnel" | "view"
}

type AuthResultMsg struct {
	OK           bool            `json:"ok"`
	Error        string          `json:"error,omitempty"`
	Hostname     string          `json:"hostname,omitempty"`
	OS           string          `json:"os,omitempty"`
	Arch         string          `json:"arch,omitempty"`
	Width        int             `json:"width,omitempty"`
	Height       int             `json:"height,omitempty"`
	ViewOnly     bool            `json:"viewOnly,omitempty"`
	Capabilities map[string]bool `json:"capabilities,omitempty"`
}

func PayloadString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func PayloadFloat(m map[string]any, key string, fallback float64) float64 {
	if m == nil {
		return fallback
	}
	v, ok := m[key]
	if !ok || v == nil {
		return fallback
	}
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	}
	return fallback
}

func PayloadBool(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	b, _ := m[key].(bool)
	return b
}
