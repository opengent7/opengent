package policy

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

var ErrForbiddenDestination = errors.New("destination is a cloud metadata, link-local or reserved address and is never allowed")

var (
	thisNetwork  = netip.MustParsePrefix("0.0.0.0/8")
	nat64        = netip.MustParsePrefix("64:ff9b::/96")
	nat64Local   = netip.MustParsePrefix("64:ff9b:1::/48")
	sixToFour    = netip.MustParsePrefix("2002::/16")
	v4Compatible = netip.MustParsePrefix("::/96")
)

func IsLoopbackAddr(a netip.Addr) bool {
	if !a.IsValid() {
		return false
	}
	a = a.WithZone("").Unmap()
	if a.IsLoopback() {
		return true
	}
	if a.Is6() {
		for _, v4 := range embeddedIPv4s(a) {
			if v4.IsLoopback() {
				return true
			}
		}
	}
	return false
}

// 追加与 net/http 一致的 IDNA ASCII 形态，确保全角/Unicode 写法（如 "１２７.０.０.１"）在保存与传输层判定一致。
func hostCandidates(host string) []string {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if i := strings.IndexByte(host, '%'); i >= 0 {
		host = host[:i]
	}
	if host == "" {
		return nil
	}
	out := []string{host}
	hasNonASCII := false
	for i := 0; i < len(host); i++ {
		if host[i] >= 0x80 {
			hasNonASCII = true
			break
		}
	}
	if hasNonASCII {
		if ascii, err := idna.Lookup.ToASCII(host); err == nil {
			ascii = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(ascii)), ".")
			if ascii != "" && ascii != host {
				out = append(out, ascii)
			}
		}
	}
	return out
}

func IsLoopbackHost(host string) bool {
	for _, h := range hostCandidates(host) {
		if h == "localhost" || strings.HasSuffix(h, ".localhost") {
			return true
		}
		if a, err := netip.ParseAddr(h); err == nil && IsLoopbackAddr(a) {
			return true
		}
		if a, ok := parseLegacyIPv4(h); ok && IsLoopbackAddr(a) {
			return true
		}
	}
	return false
}

func IsPrivateHost(host string) bool {
	for _, h := range hostCandidates(host) {
		if h == "localhost" || strings.HasSuffix(h, ".localhost") {
			return true
		}
		if a, err := netip.ParseAddr(h); err == nil && (IsLoopbackAddr(a) || IsPrivate(a)) {
			return true
		}
		if a, ok := parseLegacyIPv4(h); ok && (IsLoopbackAddr(a) || IsPrivate(a)) {
			return true
		}
	}
	return false
}

// 永不放行：云元数据、链路本地、组播、未指定（含 0.0.0.0/8）及内嵌它们的 IPv6 过渡地址；无效地址视为禁止。
func ForbiddenAddr(a netip.Addr) bool {
	if !a.IsValid() {
		return true
	}
	a = a.WithZone("").Unmap()
	if a.Is6() {
		for _, v4 := range embeddedIPv4s(a) {
			if forbiddenUnmapped(v4) {
				return true
			}
		}
	}
	return forbiddenUnmapped(a)
}

func forbiddenUnmapped(a netip.Addr) bool {
	return IsMetadata(a) || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsMulticast() || a.IsUnspecified() ||
		(a.Is4() && thisNetwork.Contains(a))
}

func embeddedIPv4s(a netip.Addr) []netip.Addr {
	b := a.As16()
	switch {
	case nat64.Contains(a), v4Compatible.Contains(a) && !a.IsUnspecified() && !a.IsLoopback():
		return []netip.Addr{netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})}
	case nat64Local.Contains(a):
		// RFC 8215/6052 布局（/48、/56、/64 要求 u 字节为 0 且不校验尾部零字节，因转换器可能忽略非零后缀）及 /96。
		var out []netip.Addr
		if b[8] == 0 {
			if b[6] != 0 {
				out = append(out, netip.AddrFrom4([4]byte{b[6], b[7], b[9], b[10]})) // /48
			}
			if b[7] != 0 {
				out = append(out, netip.AddrFrom4([4]byte{b[7], b[9], b[10], b[11]})) // /56
			}
			if b[9] != 0 {
				out = append(out, netip.AddrFrom4([4]byte{b[9], b[10], b[11], b[12]})) // /64
			}
		}
		if len(out) == 0 || b[12] != 0 || b[13] != 0 || b[14] != 0 || b[15] != 0 {
			out = append(out, netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})) // /96
		}
		return out
	case sixToFour.Contains(a):
		return []netip.Addr{netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]})}
	}
	return nil
}

// 检查元数据主机名、红线 IP 及 inet_aton 数字写法（空主机禁止）；域名解析结果须在连接期由 GuardedDialer 检查。
func ForbiddenHost(host string) bool {
	cands := hostCandidates(host)
	if len(cands) == 0 {
		return true
	}
	for _, h := range cands {
		if IsMetadataHost(h) {
			return true
		}
		if a, err := netip.ParseAddr(h); err == nil && ForbiddenAddr(a) {
			return true
		}
		if a, ok := parseLegacyIPv4(h); ok && ForbiddenAddr(a) {
			return true
		}
	}
	return false
}

// 按 glibc/macOS getaddrinfo 兼容的 inet_aton 规则解析 1-4 段（十/八/十六进制）数字 IPv4。
func parseLegacyIPv4(s string) (netip.Addr, bool) {
	parts := strings.Split(s, ".")
	if len(parts) == 0 || len(parts) > 4 {
		return netip.Addr{}, false
	}
	vals := make([]uint64, len(parts))
	for i, p := range parts {
		base := 10
		switch {
		case strings.HasPrefix(p, "0x"):
			p, base = p[2:], 16
		case len(p) > 1 && p[0] == '0':
			p, base = p[1:], 8
		}
		if p == "" && base == 16 {
			// "0x" 本身是 0
			p = "0"
		}
		v, err := strconv.ParseUint(p, base, 32)
		if err != nil {
			return netip.Addr{}, false
		}
		vals[i] = v
	}
	var n uint64
	for i, v := range vals[:len(vals)-1] {
		if v > 0xff {
			return netip.Addr{}, false
		}
		n |= v << (8 * (3 - i))
	}
	last := vals[len(vals)-1]
	if last >= 1<<(8*(5-len(vals))) {
		return netip.Addr{}, false
	}
	n |= last
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(n)) //nolint:gosec // n < 1<<32：每段与最后一段的上限已检查
	return netip.AddrFrom4(b), true
}

func CheckURL(u *url.URL) error {
	if u == nil || ForbiddenHost(u.Hostname()) {
		return ErrForbiddenDestination
	}
	return nil
}

func CheckRawURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	return CheckURL(u)
}
