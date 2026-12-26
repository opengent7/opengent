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
	thisNetwork           = netip.MustParsePrefix("0.0.0.0/8")
	v4Mapped              = netip.MustParsePrefix("::ffff:0:0/96")
	siitTranslated        = netip.MustParsePrefix("::ffff:0:0:0/96")
	nat64                 = netip.MustParsePrefix("64:ff9b::/96")
	nat64Local            = netip.MustParsePrefix("64:ff9b:1::/48")
	sixToFour             = netip.MustParsePrefix("2002::/16")
	teredo                = netip.MustParsePrefix("2001:0000::/32")
	v4Compatible          = netip.MustParsePrefix("::/96")
	isatapLinkLocalLocal  = netip.MustParsePrefix("fe80::5efe:0:0/96")
	isatapLinkLocalGlobal = netip.MustParsePrefix("fe80::200:5efe:0:0/96")
	isatapUnspecLocal     = netip.MustParsePrefix("::5efe:0:0/96")
	isatapUnspecGlobal    = netip.MustParsePrefix("::200:5efe:0:0/96")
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
		v4s, n := embeddedIPv4s(a)
		for i := range n {
			if v4s[i].IsLoopback() {
				return true
			}
		}
	}
	return false
}

func mightBeIP(h string) bool {
	return (len(h) > 0 && h[0] >= '0' && h[0] <= '9') || strings.IndexByte(h, ':') >= 0
}

func hostCandidates(host string) ([2]string, int) {
	var out [2]string
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if i := strings.IndexByte(host, '%'); i >= 0 {
		host = host[:i]
	}
	if host == "" {
		return out, 0
	}
	out[0] = host
	n := 1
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
				out[1] = ascii
				n = 2
			}
		}
	}
	return out, n
}

func IsLoopbackHost(host string) bool {
	cands, n := hostCandidates(host)
	for _, h := range cands[:n] {
		if h == "localhost" || strings.HasSuffix(h, ".localhost") {
			return true
		}
		if !mightBeIP(h) {
			continue
		}
		if a, err := netip.ParseAddr(h); err == nil {
			if IsLoopbackAddr(a) {
				return true
			}
		} else if a, ok := parseLegacyIPv4(h); ok && IsLoopbackAddr(a) {
			return true
		}
	}
	return false
}

func IsPrivateHost(host string) bool {
	cands, n := hostCandidates(host)
	for _, h := range cands[:n] {
		if h == "localhost" || strings.HasSuffix(h, ".localhost") {
			return true
		}
		if !mightBeIP(h) {
			continue
		}
		if a, err := netip.ParseAddr(h); err == nil {
			if IsLoopbackAddr(a) || IsPrivate(a) {
				return true
			}
		} else if a, ok := parseLegacyIPv4(h); ok && (IsLoopbackAddr(a) || IsPrivate(a)) {
			return true
		}
	}
	return false
}

func ForbiddenAddr(a netip.Addr) bool {
	if !a.IsValid() {
		return true
	}
	a = a.WithZone("").Unmap()
	if a.Is6() {
		v4s, n := embeddedIPv4s(a)
		for i := range n {
			if forbiddenUnmapped(v4s[i]) {
				return true
			}
		}
	}
	return forbiddenUnmapped(a)
}

func forbiddenUnmapped(a netip.Addr) bool {
	return isMetadataUnmapped(a) || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsMulticast() || a.IsUnspecified() ||
		(a.Is4() && thisNetwork.Contains(a))
}

func embeddedIPv4s(a netip.Addr) ([4]netip.Addr, int) {
	var out [4]netip.Addr
	b := a.As16()
	switch {
	case nat64.Contains(a),
		siitTranslated.Contains(a),
		isatapLinkLocalLocal.Contains(a),
		isatapLinkLocalGlobal.Contains(a),
		isatapUnspecLocal.Contains(a),
		isatapUnspecGlobal.Contains(a),
		v4Compatible.Contains(a) && !a.IsUnspecified() && !a.IsLoopback():
		out[0] = netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
		return out, 1
	case nat64Local.Contains(a):
		// external: RFC 8215/6052 prefix 64:ff9b:1::/96 embeds IPv4 only when bytes 6..11 are zero.
		// 其余 u==0 地址按 /48、/56、/64 全量提取（含 0.0.0.0/8 前导零），且不校验尾部零字节（非零后缀亦按 /96 提取）。
		if b[6] == 0 && b[7] == 0 && b[8] == 0 && b[9] == 0 && b[10] == 0 && b[11] == 0 {
			out[0] = netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
			return out, 1
		}
		n := 0
		if b[8] == 0 {
			out[0] = netip.AddrFrom4([4]byte{b[6], b[7], b[9], b[10]})
			out[1] = netip.AddrFrom4([4]byte{b[7], b[9], b[10], b[11]})
			out[2] = netip.AddrFrom4([4]byte{b[9], b[10], b[11], b[12]})
			n = 3
		}
		if n == 0 || b[12] != 0 || b[13] != 0 || b[14] != 0 || b[15] != 0 {
			out[n] = netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
			n++
		}
		return out, n
	case sixToFour.Contains(a):
		out[0] = netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]})
		return out, 1
	case teredo.Contains(a):
		// external: RFC 4380 Teredo encodes server IPv4 in bytes 4..7 and bitwise-inverted client IPv4 in bytes 12..15.
		out[0] = netip.AddrFrom4([4]byte{b[4], b[5], b[6], b[7]})
		out[1] = netip.AddrFrom4([4]byte{^b[12], ^b[13], ^b[14], ^b[15]})
		return out, 2
	}
	return out, 0
}

func ForbiddenHost(host string) bool {
	cands, n := hostCandidates(host)
	if n == 0 {
		return true
	}
	for _, h := range cands[:n] {
		if IsMetadataHost(h) {
			return true
		}
		if !mightBeIP(h) {
			continue
		}
		if a, err := netip.ParseAddr(h); err == nil {
			if ForbiddenAddr(a) {
				return true
			}
		} else if a, ok := parseLegacyIPv4(h); ok && ForbiddenAddr(a) {
			return true
		}
	}
	return false
}

// external: Match glibc/macOS getaddrinfo inet_aton parsing for 1-4 part decimal/octal/hex IPv4 forms.
func parseLegacyIPv4(s string) (netip.Addr, bool) {
	if len(s) == 0 || s[0] < '0' || s[0] > '9' {
		return netip.Addr{}, false
	}
	var vals [4]uint64
	count := 0
	rem := s
	for {
		if count == 4 {
			return netip.Addr{}, false
		}
		part, rest, hasDot := strings.Cut(rem, ".")
		if len(part) == 0 || part[0] < '0' || part[0] > '9' {
			return netip.Addr{}, false
		}
		base := 10
		switch {
		case len(part) >= 2 && part[0] == '0' && part[1] == 'x':
			part, base = part[2:], 16
		case len(part) > 1 && part[0] == '0':
			part, base = part[1:], 8
		}
		var v uint64
		if part == "" && base == 16 {
			v = 0
		} else {
			var err error
			v, err = strconv.ParseUint(part, base, 32)
			if err != nil {
				return netip.Addr{}, false
			}
		}
		vals[count] = v
		count++
		if !hasDot {
			break
		}
		rem = rest
	}
	var n uint64
	for i := range count - 1 {
		if vals[i] > 0xff {
			return netip.Addr{}, false
		}
		n |= vals[i] << (8 * (3 - i))
	}
	last := vals[count-1]
	if last >= 1<<(8*(5-count)) {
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
