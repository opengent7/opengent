package policy

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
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

// ForbiddenAddr 报告地址是否永远不能作为出站目标：云元数据地址、链路本地单播与组播（169.254.0.0/16、fe80::/10）、组播、
// 未指定与 0.0.0.0/8，以及以 IPv4 映射 / 兼容、NAT64、6to4 形式内嵌这些 IPv4 地址的 IPv6 地址。无效地址视为禁止。
func ForbiddenAddr(a netip.Addr) bool {
	if !a.IsValid() {
		return true
	}
	a = a.WithZone("").Unmap()
	if a.Is6() {
		if v4, ok := embeddedIPv4(a); ok && forbiddenUnmapped(v4) {
			return true
		}
	}
	return forbiddenUnmapped(a)
}

func forbiddenUnmapped(a netip.Addr) bool {
	return IsMetadata(a) || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsMulticast() || a.IsUnspecified() ||
		(a.Is4() && thisNetwork.Contains(a))
}

func embeddedIPv4(a netip.Addr) (netip.Addr, bool) {
	b := a.As16()
	switch {
	case nat64.Contains(a), v4Compatible.Contains(a) && !a.IsUnspecified() && !a.IsLoopback():
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), true
	case nat64Local.Contains(a):
		// RFC 8215 本地 NAT64 前缀常用 /96 长度
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), true
	case sixToFour.Contains(a):
		return netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}), true
	}
	return netip.Addr{}, false
}

func normalizeHostLiteral(host string) string {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	// zone 不改变地址本身，先去掉再判断：以点或空白结尾的 zone（fe80::1%.、"::% "）会被上面的清理截成无法解析的
	// 字面量，从而被当作普通域名放行；拨号器（netip.ParseAddr）仍把它当作带 zone 的地址。
	if i := strings.IndexByte(host, '%'); i >= 0 {
		host = host[:i]
	}
	return host
}

func parseNormalizedHostAddr(host string) (netip.Addr, bool) {
	if host == "" {
		return netip.Addr{}, false
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return a.WithZone("").Unmap(), true
	}
	if a, ok := parseLegacyIPv4(host); ok {
		return a, true
	}
	return netip.Addr{}, false
}

// ParseHostAddr parses a host string as a canonical IP literal (IPv4/IPv6, optionally bracketed or
// zoned) or legacy inet_aton numeric IPv4 (decimal integer, octal, hex, or shorthand dotted form),
// returning the unmapped address with zone stripped. Non-IP hostnames return (zero, false).
func ParseHostAddr(host string) (netip.Addr, bool) {
	return parseNormalizedHostAddr(normalizeHostLiteral(host))
}

// PrivateHost reports whether host is an IP literal (canonical or legacy inet_aton numeric IPv4)
// that falls in a private or special-use address range (RFC 1918, loopback, CGNAT, ULA, link-local,
// or IPv6 transition prefixes embedding such an IPv4 address).
func PrivateHost(host string) bool {
	a, ok := ParseHostAddr(host)
	return ok && IsPrivate(a)
}

// ForbiddenHost 报告 URL 的主机（u.Hostname()，也接受带方括号与 IPv6 zone 的写法、结尾的点与大小写变化）是否是红线目标：
// 元数据主机名（含其子域名）、红线 IP 字面量，或者按 inet_aton 规则（十进制整数、八进制、十六进制、省略的段）解析为红线地址的
// 数字写法。空主机视为禁止。域名解析后的地址只能在连接时检查（GuardedDialer）。
func ForbiddenHost(host string) bool {
	host = normalizeHostLiteral(host)
	if host == "" {
		return true
	}
	if IsMetadataHost(host) {
		return true
	}
	if a, ok := parseNormalizedHostAddr(host); ok {
		return ForbiddenAddr(a)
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
