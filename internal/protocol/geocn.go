package protocol

import (
	_ "embed"
	"encoding/binary"
	"net"
	"net/netip"
	"strings"
)

//go:embed cn_ipv4.bin
var cnIPv4Bin []byte

//go:embed cn_ipv6.bin
var cnIPv6Bin []byte

// IsMainlandChinaIP reports whether ipStr is a public routable IP allocated to Mainland China (CN).
// Hong Kong (HK), Macau (MO), Taiwan (TW), and all other regions return isCN=false.
// Private, loopback, link-local, and unspecified IPs return (false, false).
func IsMainlandChinaIP(ipStr string) (isCN bool, isPublic bool) {
	s := strings.TrimSpace(ipStr)
	if s == "" {
		return false, false
	}
	if h, _, err := net.SplitHostPort(s); err == nil {
		s = h
	}
	s = strings.Trim(s, "[]")
	if idx := strings.IndexByte(s, '%'); idx >= 0 {
		s = s[:idx]
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return false, false
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsMulticast() || addr.IsUnspecified() {
		return false, false
	}
	if addr.Is4() {
		b := addr.As4()
		// Exclude Carrier-Grade NAT 100.64.0.0/10 and benchmark/reserved blocks
		if b[0] == 100 && (b[1]&0xC0) == 64 {
			return false, false
		}
		val := binary.BigEndian.Uint32(b[:])
		return searchRange32(cnIPv4Bin, val), true
	}
	b16 := addr.As16()
	// Exclude Unique Local fc00::/7
	if (b16[0] & 0xfe) == 0xfc {
		return false, false
	}
	hi := binary.BigEndian.Uint64(b16[:8])
	return searchRange64(cnIPv6Bin, hi), true
}

func searchRange32(table []byte, val uint32) bool {
	n := len(table) / 8
	lo, hi := 0, n-1
	for lo <= hi {
		mid := int(uint(lo+hi) >> 1)
		off := mid * 8
		start := binary.BigEndian.Uint32(table[off : off+4])
		end := binary.BigEndian.Uint32(table[off+4 : off+8])
		if val < start {
			hi = mid - 1
		} else if val > end {
			lo = mid + 1
		} else {
			return true
		}
	}
	return false
}

func searchRange64(table []byte, val uint64) bool {
	n := len(table) / 16
	lo, hi := 0, n-1
	for lo <= hi {
		mid := int(uint(lo+hi) >> 1)
		off := mid * 16
		start := binary.BigEndian.Uint64(table[off : off+8])
		end := binary.BigEndian.Uint64(table[off+8 : off+16])
		if val < start {
			hi = mid - 1
		} else if val > end {
			lo = mid + 1
		} else {
			return true
		}
	}
	return false
}
