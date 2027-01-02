package client

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"pulsedesk/internal/protocol"
)

type ServerEndpoint struct {
	Node        string `json:"node"`       // "cn" | "global" | "custom"
	Label       string `json:"label"`      // full UI label
	ShortLabel  string `json:"shortLabel"` // topbar badge label
	IDServer    string `json:"idServer"`
	RelayServer string `json:"relayServer"`
	ServerKey   string `json:"serverKey"`
}

type GeoDecision struct {
	Mode           string          `json:"mode"` // "auto" | "cn" | "global" | "custom"
	Primary        ServerEndpoint  `json:"primary"`
	Secondary      *ServerEndpoint `json:"secondary,omitempty"`
	EnableStandby  bool            `json:"enableStandby"`
	DetectedRegion string          `json:"detectedRegion"`
	ObservedIP     string          `json:"observedIp"`
	Reason         string          `json:"reason"`
}

func NormalizeRegionMode(m string) string {
	switch strings.ToLower(strings.TrimSpace(m)) {
	case "cn", "mainland":
		return "cn"
	case "global", "overseas", "google":
		return "global"
	case "custom":
		return "custom"
	default:
		return "auto"
	}
}

type geoProbeResult struct {
	source     string // "cn" | "global"
	reachable  bool
	observedIP string
	country    string
	isCN       bool
	isPublic   bool
}

func probeCloudGeoHTTP(endpoint string, timeout time.Duration) geoProbeResult {
	res := geoProbeResult{source: "global"}
	geoURL, err := protocol.ResolveHTTPEndpoint(endpoint, "/geo")
	if err != nil {
		return res
	}
	hc := &http.Client{Timeout: timeout}
	resp, err := hc.Get(geoURL)
	if err != nil {
		return res
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return res
	}
	var gr protocol.GeoReply
	if json.NewDecoder(resp.Body).Decode(&gr) != nil || !gr.OK {
		return res
	}
	res.reachable = true
	res.observedIP = strings.TrimSpace(gr.ObservedIP)
	res.country = strings.TrimSpace(gr.Country)
	isCN, isPub := protocol.IsMainlandChinaIP(res.observedIP)
	res.isPublic = isPub
	res.isCN = gr.IsMainlandChina || (isPub && isCN)
	return res
}

func probeTCPServerGeo(source, idServer string, timeout time.Duration) geoProbeResult {
	res := geoProbeResult{source: source}
	host, hbbsAddr := parseServerHostPort(idServer, 21116)
	if host == "" {
		return res
	}
	_, portStr, err := net.SplitHostPort(hbbsAddr)
	if err != nil {
		return res
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 1 {
		return res
	}
	natAddr := net.JoinHostPort(host, strconv.Itoa(port-1))
	if conn, err := net.DialTimeout("tcp", natAddr, timeout); err == nil {
		res.reachable = true
		_ = conn.SetReadDeadline(time.Now().Add(timeout))
		if mt, raw, rerr := protocol.ReadFrame(conn, protocol.MaxSignalingFrame); rerr == nil && mt == protocol.MsgJSON {
			var nr protocol.NatReply
			if json.Unmarshal(raw, &nr) == nil && nr.ObservedIP != "" {
				res.observedIP = strings.TrimSpace(nr.ObservedIP)
				res.isCN, res.isPublic = protocol.IsMainlandChinaIP(res.observedIP)
				if res.isPublic {
					if res.isCN {
						res.country = "CN"
					} else {
						res.country = "GLOBAL"
					}
				}
			}
		}
		_ = conn.Close()
		return res
	}
	// Fallback reachability check against hbbs main TCP port if NAT port is filtered
	if conn, err := net.DialTimeout("tcp", hbbsAddr, timeout); err == nil {
		res.reachable = true
		_ = conn.Close()
	}
	return res
}

func probeEndpointGeo(source, endpoint string, timeout time.Duration) geoProbeResult {
	if protocol.IsWebSocketEndpoint(endpoint) {
		r := probeCloudGeoHTTP(endpoint, timeout)
		r.source = source
		return r
	}
	return probeTCPServerGeo(source, endpoint, timeout)
}

func isMainlandTimezone() bool {
	for _, candidate := range []string{strings.TrimSpace(os.Getenv("TZ")), time.Local.String()} {
		switch candidate {
		case "Asia/Shanghai", "Asia/Chongqing", "Asia/Harbin", "Asia/Urumqi", "PRC", "China Standard Time":
			return true
		}
	}
	_, offset := time.Now().Zone()
	if offset == 8*3600 {
		lang := strings.ToLower(os.Getenv("LANG") + " " + os.Getenv("LC_ALL"))
		if strings.Contains(lang, "zh_cn") || strings.Contains(lang, "zh-cn") {
			return true
		}
	}
	return false
}

func endpointPtr(ep ServerEndpoint) *ServerEndpoint {
	if strings.TrimSpace(ep.IDServer) == "" {
		return nil
	}
	cp := ep
	return &cp
}

// ResolveGeoRouting selects the active server node based on user mode and live Mainland/Overseas Geo-IP detection.
// Inside Mainland China (CN) -> Mainland VPS server; Outside Mainland China -> Overseas Google Cloud server.
func ResolveGeoRouting(cfg ClientConfig) GeoDecision {
	cnEp := ServerEndpoint{
		Node:        "cn",
		Label:       "中国大陆节点 (VPS)",
		ShortLabel:  "大陆节点 (VPS)",
		IDServer:    strings.TrimSpace(cfg.CNServer),
		RelayServer: strings.TrimSpace(cfg.CNRelay),
		ServerKey:   strings.TrimSpace(cfg.CNKey),
	}
	globalEp := ServerEndpoint{
		Node:        "global",
		Label:       "海外全球节点 (Google)",
		ShortLabel:  "海外节点 (Google)",
		IDServer:    strings.TrimSpace(cfg.GlobalServer),
		RelayServer: strings.TrimSpace(cfg.GlobalRelay),
		ServerKey:   strings.TrimSpace(cfg.GlobalKey),
	}
	customEp := ServerEndpoint{
		Node:        "custom",
		Label:       "自定义服务器",
		ShortLabel:  "自定义节点",
		IDServer:    strings.TrimSpace(cfg.IDServer),
		RelayServer: strings.TrimSpace(cfg.RelayServer),
		ServerKey:   strings.TrimSpace(cfg.ServerKey),
	}

	mode := NormalizeRegionMode(cfg.RegionMode)
	if cfg.RegionMode == "" && cnEp.IDServer == "" && globalEp.IDServer == "" && customEp.IDServer != "" {
		mode = "custom"
	}

	switch mode {
	case "custom":
		if customEp.IDServer != "" || (cnEp.IDServer == "" && globalEp.IDServer == "") {
			return GeoDecision{
				Mode:           "custom",
				Primary:        customEp,
				DetectedRegion: "CUSTOM",
				Reason:         "手动指定自定义服务器",
			}
		}
		mode = "auto"

	case "cn":
		primary := cnEp
		if primary.IDServer == "" {
			primary = customEp
		}
		return GeoDecision{
			Mode:           "cn",
			Primary:        primary,
			Secondary:      endpointPtr(globalEp),
			EnableStandby:  false, // Never run continuous Google probes when pinned to Mainland China
			DetectedRegion: "CN",
			Reason:         "已固定使用中国大陆 VPS 服务端",
		}

	case "global":
		primary := globalEp
		if primary.IDServer == "" {
			primary = customEp
		}
		sec := endpointPtr(cnEp)
		return GeoDecision{
			Mode:           "global",
			Primary:        primary,
			Secondary:      sec,
			EnableStandby:  sec != nil,
			DetectedRegion: "GLOBAL",
			Reason:         "已固定使用 Google 海外服务端",
		}
	}

	// Smart "auto" mode
	if cnEp.IDServer == "" && globalEp.IDServer == "" {
		return GeoDecision{
			Mode:           "auto",
			Primary:        customEp,
			DetectedRegion: "UNKNOWN",
			Reason:         "未配置双区节点，回退至默认服务器配置",
		}
	}
	if globalEp.IDServer == "" {
		return GeoDecision{
			Mode:           "auto",
			Primary:        cnEp,
			DetectedRegion: "CN",
			Reason:         "仅配置了中国大陆 VPS 节点",
		}
	}
	if cnEp.IDServer == "" {
		return GeoDecision{
			Mode:           "auto",
			Primary:        globalEp,
			DetectedRegion: "GLOBAL",
			Reason:         "仅配置了 Google 海外节点",
		}
	}

	// Deterministic test override for automated dual-region tests on localhost
	if forcedIP := strings.TrimSpace(os.Getenv("PULSEDESK_FORCE_GEO_IP")); forcedIP != "" {
		isCN, isPub := protocol.IsMainlandChinaIP(forcedIP)
		if isPub && isCN {
			return GeoDecision{
				Mode:           "auto",
				Primary:        cnEp,
				Secondary:      endpointPtr(globalEp),
				EnableStandby:  false,
				DetectedRegion: "CN",
				ObservedIP:     forcedIP,
				Reason:         fmt.Sprintf("智能识别为中国大陆网络 (%s)，自动接入大陆 VPS 服务端", forcedIP),
			}
		}
		if isPub && !isCN {
			sec := endpointPtr(cnEp)
			return GeoDecision{
				Mode:           "auto",
				Primary:        globalEp,
				Secondary:      sec,
				EnableStandby:  sec != nil,
				DetectedRegion: "GLOBAL",
				ObservedIP:     forcedIP,
				Reason:         fmt.Sprintf("智能识别为中国大陆以外网络 (%s)，自动接入 Google 海外服务端", forcedIP),
			}
		}
	}

	// Concurrent dual-probe with early exit when public Geo-IP classification is conclusive
	const probeTimeout = 2600 * time.Millisecond
	ch := make(chan geoProbeResult, 2)
	go func() { ch <- probeEndpointGeo("global", globalEp.IDServer, probeTimeout) }()
	go func() { ch <- probeEndpointGeo("cn", cnEp.IDServer, probeTimeout) }()

	var gRes, cRes geoProbeResult
	var gotGlobal, gotCN bool

	for i := 0; i < 2; i++ {
		r := <-ch
		if r.source == "global" {
			gRes = r
			gotGlobal = true
		} else {
			cRes = r
			gotCN = true
		}
		// Early exit 1: CN server immediately observed a Mainland China public IP (skip waiting for GFW timeout)
		if gotCN && cRes.reachable && cRes.isPublic && cRes.isCN {
			return GeoDecision{
				Mode:           "auto",
				Primary:        cnEp,
				Secondary:      endpointPtr(globalEp),
				EnableStandby:  false,
				DetectedRegion: "CN",
				ObservedIP:     cRes.observedIP,
				Reason:         fmt.Sprintf("检测到中国大陆公网 IP (%s)，已自动接入大陆 VPS 服务端", cRes.observedIP),
			}
		}
		// Early exit 2: Global Cloud server immediately observed a public non-Mainland IP
		if gotGlobal && gRes.reachable && gRes.isPublic && !gRes.isCN {
			region := gRes.country
			if region == "" || region == "PRIVATE" {
				region = "GLOBAL"
			}
			sec := endpointPtr(cnEp)
			return GeoDecision{
				Mode:           "auto",
				Primary:        globalEp,
				Secondary:      sec,
				EnableStandby:  sec != nil,
				DetectedRegion: region,
				ObservedIP:     gRes.observedIP,
				Reason:         fmt.Sprintf("检测到中国大陆以外网络 (%s)，已自动接入 Google 海外服务端", gRes.observedIP),
			}
		}
	}

	// Both probes completed
	if gRes.reachable && gRes.isCN {
		return GeoDecision{
			Mode:           "auto",
			Primary:        cnEp,
			Secondary:      endpointPtr(globalEp),
			EnableStandby:  false,
			DetectedRegion: "CN",
			ObservedIP:     gRes.observedIP,
			Reason:         fmt.Sprintf("检测到中国大陆公网 IP (%s)，已自动接入大陆 VPS 服务端", gRes.observedIP),
		}
	}
	if cRes.reachable && cRes.isPublic && !cRes.isCN && gRes.reachable {
		sec := endpointPtr(cnEp)
		return GeoDecision{
			Mode:           "auto",
			Primary:        globalEp,
			Secondary:      sec,
			EnableStandby:  sec != nil,
			DetectedRegion: "GLOBAL",
			ObservedIP:     cRes.observedIP,
			Reason:         fmt.Sprintf("检测到中国大陆以外公网 IP (%s)，已自动接入 Google 海外服务端", cRes.observedIP),
		}
	}
	if !gRes.reachable && cRes.reachable {
		return GeoDecision{
			Mode:           "auto",
			Primary:        cnEp,
			Secondary:      endpointPtr(globalEp),
			EnableStandby:  false,
			DetectedRegion: "CN",
			ObservedIP:     cRes.observedIP,
			Reason:         "海外 Google 节点当前不可达，已自动接入中国大陆 VPS 服务端",
		}
	}
	if gRes.reachable && !cRes.reachable {
		return GeoDecision{
			Mode:           "auto",
			Primary:        globalEp,
			Secondary:      endpointPtr(cnEp),
			EnableStandby:  false,
			DetectedRegion: "GLOBAL",
			ObservedIP:     gRes.observedIP,
			Reason:         "已自动接入可达的 Google 海外服务端",
		}
	}

	// Private/loopback network fallback (both local or both unreachable): check OS timezone/locale
	if isMainlandTimezone() {
		return GeoDecision{
			Mode:           "auto",
			Primary:        cnEp,
			Secondary:      endpointPtr(globalEp),
			EnableStandby:  false,
			DetectedRegion: "CN",
			ObservedIP:     cRes.observedIP,
			Reason:         "局域网/代理环境按中国大陆时区策略接入大陆 VPS 服务端",
		}
	}
	sec := endpointPtr(cnEp)
	return GeoDecision{
		Mode:           "auto",
		Primary:        globalEp,
		Secondary:      sec,
		EnableStandby:  sec != nil && cRes.reachable,
		DetectedRegion: "GLOBAL",
		ObservedIP:     gRes.observedIP,
		Reason:         "已自动接入 Google 海外服务端",
	}
}
