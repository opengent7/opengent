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

// ErrForbiddenDestination 表示目标是云元数据、链路本地、未指定或组播地址，任何规则都不能放行。
var ErrForbiddenDestination = errors.New("destination is a cloud metadata, link-local or reserved address and is never allowed")

var (
	thisNetwork = netip.MustParsePrefix("0.0.0.0/8")
	// 内嵌 IPv4 的 IPv6 写法：NAT64 知名前缀、6to4 与已废弃的 IPv4 兼容地址。经这些地址可能到达内嵌的 IPv4 地址。
	nat64        = netip.MustParsePrefix("64:ff9b::/96")
	nat64Local   = netip.MustParsePrefix("64:ff9b:1::/48")
	sixToFour    = netip.MustParsePrefix("2002::/16")
	v4Compatible = netip.MustParsePrefix("::/96")
)

// IsLoopbackAddr 报告地址是否是回环地址：127.0.0.0/8、::1，以及以 IPv4 映射、兼容、NAT64（含本地 NAT64
// 64:ff9b:1::/48）与 6to4 形式内嵌 127.0.0.0/8 的 IPv6 地址。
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

// hostCandidates strips whitespace, brackets, IPv6 zone and trailing dot, and appends the IDNA ASCII form
// (matching net/http's idnaASCII normalization) so full-width / Unicode spellings like "１２７.０.０.１" or
// "127。0。0。1" are evaluated consistently at both save time and transport time.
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

// IsLoopbackHost 报告 URL 的主机名是否是回环目标（localhost、*.localhost、回环 IP 字面量、inet_aton 数字写法或 IDNA 规范化为回环的写法）。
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

// IsPrivateHost 报告 URL 的主机名是否是回环或私有/内网目标（localhost、*.localhost、回环或私有 IP 字面量、
// inet_aton 数字写法以及 IDNA / 全角 Unicode 规范化为回环或私有的写法），保证保存期与传输期判定一致（D-126）。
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

// ForbiddenAddr 报告地址是否永远不能作为出站目标：云元数据地址、链路本地单播与组播（169.254.0.0/16、fe80::/10）、组播、
// 未指定与 0.0.0.0/8，以及以 IPv4 映射 / 兼容、NAT64、6to4 形式内嵌这些 IPv4 地址的 IPv6 地址。无效地址视为禁止。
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

// embeddedIPv4s extracts any IPv4 address(es) embedded inside IPv6 transition mechanisms:
// well-known NAT64 (64:ff9b::/96), IPv4-compatible (::/96), 6to4 (2002::/16), and RFC 8215 / RFC 6052
// local-use NAT64 (64:ff9b:1::/48 across /48, /56, /64, and /96 prefix lengths).
func embeddedIPv4s(a netip.Addr) []netip.Addr {
	b := a.As16()
	switch {
	case nat64.Contains(a), v4Compatible.Contains(a) && !a.IsUnspecified() && !a.IsLoopback():
		return []netip.Addr{netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})}
	case nat64Local.Contains(a):
		// RFC 8215 / RFC 6052 §2.2 layouts valid under 64:ff9b:1::/48: /48, /56, /64 (requiring reserved u octet
		// b[8]==0 and non-zero leading IPv4 octet; trailing suffix bytes are NOT required to be zero because
		// translators may ignore nonzero RFC 6052 §2.2 suffixes) plus /96.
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

// ForbiddenHost 报告 URL 的主机（u.Hostname()，也接受带方括号与 IPv6 zone 的写法、结尾的点与大小写变化）是否是红线目标：
// 元数据主机名（含其子域名）、红线 IP 字面量，或者按 inet_aton 规则（十进制整数、八进制、十六进制、省略的段）解析为红线地址的
// 数字写法。空主机视为禁止。域名解析后的地址只能在连接时检查（GuardedDialer）。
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

// parseLegacyIPv4 按 inet_aton 解析数字写法的 IPv4（1–4 段，每段十进制、0 开头的八进制或 0x 开头的十六进制，最后一段填满余下
// 字节）。部分系统解析器（例如 glibc / macOS 的 getaddrinfo）接受这些写法。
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

// CheckURL 在 u 的主机是红线目标时返回包装了 ErrForbiddenDestination 的错误。
func CheckURL(u *url.URL) error {
	if u == nil || ForbiddenHost(u.Hostname()) {
		return ErrForbiddenDestination
	}
	return nil
}

// CheckRawURL 解析 raw 并调用 CheckURL；解析失败返回解析错误（格式校验由调用方负责）。
func CheckRawURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	return CheckURL(u)
}
