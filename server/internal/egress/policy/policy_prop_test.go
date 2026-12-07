package policy

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

// Property-based test suite covering the F3 egress bug-fix history
// (commits 4837309d, 2fb071ca, cc0afaf7, 952e24d1, 0154c1c6, 47f7176d,
// e290ea36, 5808cda2, 45a5b738, 00f43c41, 700c17d4, 51dc3ec0).

func genInterestingIPv4(g *proptest.Gen) netip.Addr {
	switch g.Int(0, 9) {
	case 0:
		// Cloud metadata IPv4 endpoints
		return proptest.OneOf(g,
			netip.MustParseAddr("169.254.169.254"),
			netip.MustParseAddr("169.254.0.23"),
			netip.MustParseAddr("169.254.170.2"),
			netip.MustParseAddr("192.0.0.192"),
			netip.MustParseAddr("100.100.100.200"),
		)
	case 1:
		// 0.0.0.0/8 (thisNetwork; cc0afaf7)
		return netip.AddrFrom4([4]byte{0, g.Byte(), g.Byte(), g.Byte()})
	case 2:
		// Loopback 127.0.0.0/8
		return netip.AddrFrom4([4]byte{127, g.Byte(), g.Byte(), g.Byte()})
	case 3:
		// Link-local 169.254.0.0/16
		return netip.AddrFrom4([4]byte{169, 254, g.Byte(), g.Byte()})
	case 4:
		// RFC1918 / CGNAT
		switch g.Int(0, 3) {
		case 0:
			return netip.AddrFrom4([4]byte{10, g.Byte(), g.Byte(), g.Byte()})
		case 1:
			return netip.AddrFrom4([4]byte{172, byte(g.Int(16, 31)), g.Byte(), g.Byte()}) //nolint:gosec // bounded [16,31]
		case 2:
			return netip.AddrFrom4([4]byte{192, 168, g.Byte(), g.Byte()})
		default:
			return netip.AddrFrom4([4]byte{100, byte(g.Int(64, 127)), g.Byte(), g.Byte()}) //nolint:gosec // bounded [64,127]
		}
	case 5:
		// Multicast / reserved 224.0.0.0/3
		return netip.AddrFrom4([4]byte{byte(g.Int(224, 255)), g.Byte(), g.Byte(), g.Byte()}) //nolint:gosec // bounded [224,255]
	case 6:
		// Public boundary neighbors
		return proptest.OneOf(g,
			netip.MustParseAddr("1.1.1.1"),
			netip.MustParseAddr("8.8.8.8"),
			netip.MustParseAddr("9.255.255.255"),
			netip.MustParseAddr("11.0.0.1"),
			netip.MustParseAddr("100.63.255.255"),
			netip.MustParseAddr("100.128.0.1"),
			netip.MustParseAddr("169.253.255.255"),
			netip.MustParseAddr("169.255.0.1"),
			netip.MustParseAddr("172.15.255.255"),
			netip.MustParseAddr("172.32.0.1"),
			netip.MustParseAddr("192.0.0.191"),
			netip.MustParseAddr("192.0.0.193"),
			netip.MustParseAddr("198.51.100.7"),
			netip.MustParseAddr("203.0.113.9"),
		)
	default:
		return g.IPv4()
	}
}

func randomASCIICase(g *proptest.Gen, s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' && g.Bool() {
			b[i] = c - 'a' + 'A'
		} else if c >= 'A' && c <= 'Z' && g.Bool() {
			b[i] = c - 'A' + 'a'
		}
	}
	return string(b)
}

func decorateHostAddr(g *proptest.Gen, raw string, isV6 bool) string {
	s := randomASCIICase(g, raw)
	zone := ""
	if isV6 && g.Bool() {
		zone = "%" + proptest.OneOf(g, "eth0", "en0", ".", " ", ". ", "lo0.", "1.2")
	}
	if isV6 && g.Bool() {
		s = "[" + s + zone + "]"
	} else {
		s += zone
	}
	if g.Bool() {
		s += "."
	}
	if g.Bool() {
		s = proptest.OneOf(g, " ", "\t", "  ") + s + proptest.OneOf(g, " ", "\t", "\n")
	}
	return s
}

func TestPropTransitionAddressEquivalence(t *testing.T) {
	proptest.Check(t, 400, func(t *testing.T, g *proptest.Gen) {
		v4 := genInterestingIPv4(g)
		b := v4.As4()
		inv := [4]byte{^b[0], ^b[1], ^b[2], ^b[3]}

		wantForb := ForbiddenAddr(v4)
		wantPriv := IsPrivate(v4)
		wantLoop := IsLoopbackAddr(v4)
		wantMeta := IsMetadata(v4)

		if wantMeta && (!wantPriv || !wantForb) {
			t.Fatalf("metadata %s must be both private and forbidden (priv=%v, forb=%v)", v4, wantPriv, wantForb)
		}

		// Exact-equivalence IPv6 transition encodings (outer prefix is neither private nor forbidden).
		exactEncs := []struct {
			name string
			addr netip.Addr
		}{
			{"v4-mapped", netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, b[0], b[1], b[2], b[3]})},
			{"siit", netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 0, 0, b[0], b[1], b[2], b[3]})},
			{"nat64-wk", netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 0, 0, 0, 0, 0, 0, 0, b[0], b[1], b[2], b[3]})},
			{"nat64-local-96", netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, 0, 0, 0, 0, 0, b[0], b[1], b[2], b[3]})},
			{"6to4", netip.AddrFrom16([16]byte{0x20, 0x02, b[0], b[1], b[2], b[3], g.Byte(), g.Byte(), g.Byte(), g.Byte(), g.Byte(), g.Byte(), g.Byte(), g.Byte(), g.Byte(), g.Byte()})},
			{"teredo-server", netip.AddrFrom16([16]byte{0x20, 0x01, 0, 0, b[0], b[1], b[2], b[3], g.Byte(), g.Byte(), g.Byte(), g.Byte(), 0xf7, 0xf7, 0xf7, 0xf7})},
			{"teredo-client", netip.AddrFrom16([16]byte{0x20, 0x01, 0, 0, 8, 8, 8, 8, g.Byte(), g.Byte(), g.Byte(), g.Byte(), inv[0], inv[1], inv[2], inv[3]})},
			{"isatap-unspec-local", netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x5e, 0xfe, b[0], b[1], b[2], b[3]})},
			{"isatap-unspec-global", netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0x02, 0, 0x5e, 0xfe, b[0], b[1], b[2], b[3]})},
		}
		// ::0.0.0.0 (::) and ::0.0.0.1 (::1) are IPv6 unspecified / loopback, not v4-compatible.
		if b != [4]byte{0, 0, 0, 0} && b != [4]byte{0, 0, 0, 1} {
			exactEncs = append(exactEncs, struct {
				name string
				addr netip.Addr
			}{"v4-compat", netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, b[0], b[1], b[2], b[3]})})
		}

		for _, enc := range exactEncs {
			zone := proptest.OneOf(g, "", "eth0", ".", " ")
			zoned := enc.addr.WithZone(zone)
			if got := ForbiddenAddr(zoned); got != wantForb {
				t.Fatalf("%s(%s) zone=%q: ForbiddenAddr=%v, want %v", enc.name, v4, zone, got, wantForb)
			}
			if got := IsPrivate(zoned); got != wantPriv {
				t.Fatalf("%s(%s) zone=%q: IsPrivate=%v, want %v", enc.name, v4, zone, got, wantPriv)
			}
			if got := IsLoopbackAddr(zoned); got != wantLoop {
				t.Fatalf("%s(%s) zone=%q: IsLoopbackAddr=%v, want %v", enc.name, v4, zone, got, wantLoop)
			}
			if got := IsMetadata(zoned); got != wantMeta {
				t.Fatalf("%s(%s) zone=%q: IsMetadata=%v, want %v", enc.name, v4, zone, got, wantMeta)
			}

			host := decorateHostAddr(g, enc.addr.String(), true)
			if got := ForbiddenHost(host); got != wantForb {
				t.Fatalf("%s(%s) host=%q: ForbiddenHost=%v, want %v", enc.name, v4, host, got, wantForb)
			}
			if got := IsPrivateHost(host); got != (wantPriv || wantLoop) {
				t.Fatalf("%s(%s) host=%q: IsPrivateHost=%v, want %v", enc.name, v4, host, got, wantPriv || wantLoop)
			}
			if got := IsLoopbackHost(host); got != wantLoop {
				t.Fatalf("%s(%s) host=%q: IsLoopbackHost=%v, want %v", enc.name, v4, host, got, wantLoop)
			}
		}

		// Link-local ISATAP: outer fe80::/10 is always forbidden & private, while loopback/metadata track embedded IPv4.
		for _, enc := range []netip.Addr{
			netip.AddrFrom16([16]byte{0xfe, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0x5e, 0xfe, b[0], b[1], b[2], b[3]}),
			netip.AddrFrom16([16]byte{0xfe, 0x80, 0, 0, 0, 0, 0, 0, 0x02, 0, 0x5e, 0xfe, b[0], b[1], b[2], b[3]}),
		} {
			zoned := enc.WithZone(proptest.OneOf(g, "", "en0", ".", " "))
			if !ForbiddenAddr(zoned) || !IsPrivate(zoned) {
				t.Fatalf("link-local ISATAP %s must be forbidden and private", zoned)
			}
			if got := IsLoopbackAddr(zoned); got != wantLoop {
				t.Fatalf("link-local ISATAP %s (%s): IsLoopbackAddr=%v, want %v", zoned, v4, got, wantLoop)
			}
			if got := IsMetadata(zoned); got != wantMeta {
				t.Fatalf("link-local ISATAP %s (%s): IsMetadata=%v, want %v", zoned, v4, got, wantMeta)
			}
			if host := decorateHostAddr(g, enc.String(), true); !ForbiddenHost(host) || !IsPrivateHost(host) {
				t.Fatalf("link-local ISATAP host %q must be forbidden and private", host)
			}
		}

		// Local NAT64 (64:ff9b:1::/48) /48, /56, /64 layouts (fail-closed: forbidden/private/loopback/metadata preserved).
		suf := [4]byte{8, 8, 8, 8}
		if g.Bool() {
			suf = [4]byte{0, 0, 0, 0}
		}
		var localNAT64 []netip.Addr
		if b != [4]byte{0, 0, 0, 0} || suf == [4]byte{0, 0, 0, 0} {
			localNAT64 = append(localNAT64,
				netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, b[0], b[1], 0, b[2], b[3], 0, suf[0], suf[1], suf[2], suf[3]}),
				netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, b[0], 0, b[1], b[2], b[3], suf[0], suf[1], suf[2], suf[3]}),
			)
		}
		if b[0]|b[1]|b[2] != 0 {
			localNAT64 = append(localNAT64,
				netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, 0, 0, b[0], b[1], b[2], b[3], suf[1], suf[2], suf[3]}),
			)
		}
		for _, enc := range localNAT64 {
			if wantForb && !ForbiddenAddr(enc) {
				t.Fatalf("local NAT64 %s (%s): ForbiddenAddr=false, want true", enc, v4)
			}
			if wantPriv && !IsPrivate(enc) {
				t.Fatalf("local NAT64 %s (%s): IsPrivate=false, want true", enc, v4)
			}
			if wantLoop && !IsLoopbackAddr(enc) {
				t.Fatalf("local NAT64 %s (%s): IsLoopbackAddr=false, want true", enc, v4)
			}
			if wantMeta && !IsMetadata(enc) {
				t.Fatalf("local NAT64 %s (%s): IsMetadata=false, want true", enc, v4)
			}
		}

		// inet_aton legacy numeric spellings (decimal, hex, octal, 2-part, 3-part, 4-part mixed radix).
		n := binary.BigEndian.Uint32(b[:])
		spellings := []string{
			v4.String(),
			fmt.Sprintf("%d", n),
			fmt.Sprintf("0x%x", n),
			fmt.Sprintf("0%o", n),
			fmt.Sprintf("0x%x.0x%x.0x%x.0x%x", b[0], b[1], b[2], b[3]),
			fmt.Sprintf("0%o.0%o.0%o.0%o", b[0], b[1], b[2], b[3]),
			fmt.Sprintf("%d.0x%x.0%o.%d", b[0], b[1], b[2], b[3]),
			fmt.Sprintf("%d.%d.%d", b[0], b[1], uint32(b[2])<<8|uint32(b[3])),
			fmt.Sprintf("%d.%d", b[0], uint32(b[1])<<16|uint32(b[2])<<8|uint32(b[3])),
		}
		for _, raw := range spellings {
			host := decorateHostAddr(g, raw, false)
			if got := ForbiddenHost(host); got != wantForb {
				t.Fatalf("inet_aton %q (%s): ForbiddenHost=%v, want %v", host, v4, got, wantForb)
			}
			if got := IsPrivateHost(host); got != (wantPriv || wantLoop) {
				t.Fatalf("inet_aton %q (%s): IsPrivateHost=%v, want %v", host, v4, got, wantPriv || wantLoop)
			}
			if got := IsLoopbackHost(host); got != wantLoop {
				t.Fatalf("inet_aton %q (%s): IsLoopbackHost=%v, want %v", host, v4, got, wantLoop)
			}
		}
	})
}

func randomAddrInPrefix(g *proptest.Gen, p netip.Prefix) netip.Addr {
	p = p.Masked()
	if p.Addr().Is4() {
		b := p.Addr().As4()
		hostBits := 32 - p.Bits()
		var mask uint32
		if hostBits == 32 {
			mask = ^uint32(0)
		} else if hostBits > 0 {
			mask = (uint32(1) << hostBits) - 1
		}
		v := (binary.BigEndian.Uint32(b[:]) &^ mask) | (g.Uint32() & mask)
		binary.BigEndian.PutUint32(b[:], v)
		return netip.AddrFrom4(b)
	}
	b := p.Addr().As16()
	hi := binary.BigEndian.Uint64(b[:8])
	lo := binary.BigEndian.Uint64(b[8:])
	rHi, rLo := g.Uint64(), g.Uint64()
	hostBits := 128 - p.Bits()
	switch {
	case hostBits == 128:
		hi, lo = rHi, rLo
	case hostBits >= 64:
		lo = rLo
		if rem := hostBits - 64; rem > 0 {
			m := (uint64(1) << rem) - 1
			hi = (hi &^ m) | (rHi & m)
		}
	case hostBits > 0:
		m := (uint64(1) << hostBits) - 1
		lo = (lo &^ m) | (rLo & m)
	}
	binary.BigEndian.PutUint64(b[:8], hi)
	binary.BigEndian.PutUint64(b[8:], lo)
	return netip.AddrFrom16(b)
}

func genRandomPrefix(g *proptest.Gen) netip.Prefix {
	switch g.Int(0, 6) {
	case 0:
		// Random IPv4 prefix (with optional unmasked host bits)
		return netip.PrefixFrom(genInterestingIPv4(g), g.Int(0, 32))
	case 1:
		// Random IPv4-mapped IPv6 prefix
		v4 := genInterestingIPv4(g).As4()
		a := netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, v4[0], v4[1], v4[2], v4[3]})
		return netip.PrefixFrom(a, g.Int(80, 128))
	case 2:
		// Random IPv6 private/metadata/public prefix
		base := proptest.OneOf(g,
			netip.MustParseAddr("::"),
			netip.MustParseAddr("::1"),
			netip.MustParseAddr("fc00::1"),
			netip.MustParseAddr("fd00:ec2::254"),
			netip.MustParseAddr("fd20:ce::254"),
			netip.MustParseAddr("fe80::1"),
			netip.MustParseAddr("ff02::1"),
			netip.MustParseAddr("2001:db8::1"),
		)
		return netip.PrefixFrom(base, g.Int(0, 128))
	case 3:
		// Random NAT64 / SIIT / ISATAP / v4-compat transition prefix
		v4 := genInterestingIPv4(g).As4()
		var raw [16]byte
		switch g.Int(0, 5) {
		case 0:
			raw = [16]byte{0, 0x64, 0xff, 0x9b, 0, 0, 0, 0, 0, 0, 0, 0, v4[0], v4[1], v4[2], v4[3]}
		case 1:
			raw = [16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, 0, 0, 0, 0, 0, v4[0], v4[1], v4[2], v4[3]}
		case 2:
			raw = [16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 0, 0, v4[0], v4[1], v4[2], v4[3]}
		case 3:
			raw = [16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x5e, 0xfe, v4[0], v4[1], v4[2], v4[3]}
		case 4:
			raw = [16]byte{0xfe, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0x5e, 0xfe, v4[0], v4[1], v4[2], v4[3]}
		default:
			raw = [16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, v4[0], v4[1], v4[2], v4[3]}
		}
		return netip.PrefixFrom(netip.AddrFrom16(raw), g.Int(48, 128))
	case 4:
		// Random 6to4 or Teredo prefix
		v4 := genInterestingIPv4(g).As4()
		inv := [4]byte{^v4[0], ^v4[1], ^v4[2], ^v4[3]}
		if g.Bool() {
			raw := [16]byte{0x20, 0x02, v4[0], v4[1], v4[2], v4[3], g.Byte(), g.Byte(), 0, 0, 0, 0, 0, 0, 0, 1}
			return netip.PrefixFrom(netip.AddrFrom16(raw), g.Int(16, 128))
		}
		raw := [16]byte{0x20, 0x01, 0, 0, v4[0], v4[1], v4[2], v4[3], g.Byte(), g.Byte(), g.Byte(), g.Byte(), inv[0], inv[1], inv[2], inv[3]}
		return netip.PrefixFrom(netip.AddrFrom16(raw), g.Int(32, 128))
	default:
		// Completely uniform random IPv6 prefix
		var raw [16]byte
		for i := range raw {
			raw[i] = g.Byte()
		}
		return netip.PrefixFrom(netip.AddrFrom16(raw), g.Int(0, 128))
	}
}

func TestPropWithinPrivateSoundness(t *testing.T) {
	nonLinkLocalTransitionContainers := []netip.Prefix{
		nat64,
		nat64Local,
		sixToFour,
		teredo,
		siitTranslated,
		isatapUnspecLocal,
		isatapUnspecGlobal,
	}

	proptest.Check(t, 500, func(t *testing.T, g *proptest.Gen) {
		p := genRandomPrefix(g)
		masked := p.Masked()

		// Mask invariance across all prefix predicates.
		if WithinPrivate(p) != WithinPrivate(masked) {
			t.Fatalf("WithinPrivate not mask-invariant: %s vs %s", p, masked)
		}
		if OverlapsPrivate(p) != OverlapsPrivate(masked) {
			t.Fatalf("OverlapsPrivate not mask-invariant: %s vs %s", p, masked)
		}
		if OverlapsMetadata(p) != OverlapsMetadata(masked) {
			t.Fatalf("OverlapsMetadata not mask-invariant: %s vs %s", p, masked)
		}
		if OverlapsMetadata(p) && !OverlapsPrivate(p) {
			t.Fatalf("OverlapsMetadata(%s)=true but OverlapsPrivate=false", p)
		}

		// Soundness: WithinPrivate(p) => forall sampled a in p, IsPrivate(a) == true.
		if WithinPrivate(p) {
			if !OverlapsPrivate(p) {
				t.Fatalf("WithinPrivate(%s)=true but OverlapsPrivate=false", p)
			}
			samples := []netip.Addr{
				masked.Addr(),
				lastPrefixAddr(masked),
				patternAddr(masked, 0x80),
				patternAddr(masked, 0x55),
				patternAddr(masked, 0xaa),
			}
			for range 16 {
				samples = append(samples, randomAddrInPrefix(g, masked))
			}
			for _, a := range samples {
				if !masked.Contains(a) {
					t.Fatalf("internal sampler bug: %s not in %s", a, masked)
				}
				if !IsPrivate(a) {
					t.Fatalf("WithinPrivate(%s)=true but sampled %s has IsPrivate=false", p, a)
				}
			}
		}

		// Commit 4837309d: non-link-local transition sub-prefixes must never be classified WithinPrivate.
		if masked.Addr().Is6() {
			for _, c := range nonLinkLocalTransitionContainers {
				if c.Bits() <= masked.Bits() && c.Contains(masked.Addr()) {
					if WithinPrivate(p) {
						t.Fatalf("transition prefix %s inside %s must not be WithinPrivate", p, c)
					}
				}
			}
		}

		// Sub-prefix monotonicity: child subset p.
		maxBits := masked.Addr().BitLen()
		if masked.Bits() < maxBits {
			childAddr := randomAddrInPrefix(g, masked)
			childBits := g.Int(masked.Bits()+1, maxBits)
			child := netip.PrefixFrom(childAddr, childBits).Masked()
			if WithinPrivate(p) && !WithinPrivate(child) {
				t.Fatalf("WithinPrivate(%s)=true but WithinPrivate(child %s)=false", p, child)
			}
			if OverlapsPrivate(child) && !OverlapsPrivate(p) {
				t.Fatalf("OverlapsPrivate(child %s)=true but OverlapsPrivate(%s)=false", child, p)
			}
			if OverlapsMetadata(child) && !OverlapsMetadata(p) {
				t.Fatalf("OverlapsMetadata(child %s)=true but OverlapsMetadata(%s)=false", child, p)
			}
		}
	})
}

var (
	propDomainPool = []string{
		"github.com",
		"api.github.com",
		"raw.githubusercontent.com",
		"a.b.githubusercontent.com",
		"sub.example.com",
		"evil.example.com",
		"deep.evil.example.com",
		"enroll.corp.test",
		"snaps.minio.corp.test",
		"service.internal",
		"svc.google.internal",
		"storage.goog",
		"unknown.other.org",
	}
	propWildcardPool = []string{
		"*.github.com",
		"*.githubusercontent.com",
		"*.example.com",
		"*.evil.example.com",
		"*.corp.test",
		"*.minio.corp.test",
		"*.com",
		"*.internal",
		"*.goog",
	}
	propPortPool = []uint16{22, 80, 443, 5432, 8080, 8443, 9000}
)

func genPorts(g *proptest.Gen) []uint16 {
	switch g.Int(0, 3) {
	case 0:
		return nil // defaults to DefaultPorts (80, 443)
	case 1:
		return []uint16{proptest.OneOf(g, propPortPool...)}
	case 2:
		return []uint16{proptest.OneOf(g, propPortPool...), proptest.OneOf(g, propPortPool...)}
	default:
		n := g.Int(3, 5)
		out := make([]uint16, n)
		for i := range out {
			out[i] = proptest.OneOf(g, propPortPool...)
		}
		return out
	}
}

func genExpiry(g *proptest.Gen, now time.Time) time.Time {
	switch g.Int(0, 4) {
	case 0, 1:
		return time.Time{} // never expires
	case 2:
		return now.Add(time.Duration(g.Int(1, 3600)) * time.Second) // active
	case 3:
		return now // boundary: now.Before(now) == false -> expired
	default:
		return now.Add(-time.Duration(g.Int(1, 3600)) * time.Second) // expired
	}
}

func genRandomRule(g *proptest.Gen, now time.Time) Rule {
	action := proptest.OneOf(g, ActionAllow, ActionAllow, ActionDeny)
	if g.Int(0, 29) == 0 {
		action = "unknown" // test unvalidated unknown-action parity
	}
	r := Rule{
		Action:    action,
		Ports:     genPorts(g),
		ExpiresAt: genExpiry(g, now),
	}
	switch g.Int(0, 3) {
	case 0:
		// Exact domain (occasionally mixed case or metadata to test unvalidated immunity)
		if g.Int(0, 9) == 0 {
			r.Domain = randomASCIICase(g, proptest.OneOf(g, metadataHosts...))
		} else {
			r.Domain = randomASCIICase(g, proptest.OneOf(g, propDomainPool...))
		}
		r.Platform = g.Bool()
	case 1:
		// Wildcard domain
		if g.Int(0, 9) == 0 {
			r.Domain = "*." + randomASCIICase(g, proptest.OneOf(g, metadataHosts...))
		} else {
			r.Domain = randomASCIICase(g, proptest.OneOf(g, propWildcardPool...))
		}
		r.Platform = g.Bool()
	default:
		// CIDR (IPv4, IPv6, or IPv4-mapped IPv6 including supernets like ::ffff:0:0/95)
		if g.Int(0, 9) == 0 {
			r.CIDR = proptest.OneOf(g,
				netip.MustParsePrefix("0.0.0.0/0"),
				netip.MustParsePrefix("::/0"),
				netip.MustParsePrefix("::ffff:0:0/96"),
				netip.MustParsePrefix("::ffff:0:0/95"),
				netip.MustParsePrefix("169.254.169.254/32"),
				netip.MustParsePrefix("192.0.0.192/32"),
			)
		} else {
			r.CIDR = genRandomPrefix(g)
		}
		if g.Int(0, 29) == 0 {
			// Also test unvalidated dual Domain+CIDR parity
			r.Domain = proptest.OneOf(g, propDomainPool...)
		}
	}
	return r
}

func genQueryAddr(g *proptest.Gen) netip.Addr {
	switch g.Int(0, 5) {
	case 0:
		return genInterestingIPv4(g)
	case 1:
		v4 := genInterestingIPv4(g).As4()
		return netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, v4[0], v4[1], v4[2], v4[3]})
	case 2:
		v4 := genInterestingIPv4(g).As4()
		inv := [4]byte{^v4[0], ^v4[1], ^v4[2], ^v4[3]}
		return proptest.OneOf(g,
			netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 0, 0, 0, 0, 0, 0, 0, v4[0], v4[1], v4[2], v4[3]}),
			netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, 0, 0, 0, 0, 0, v4[0], v4[1], v4[2], v4[3]}),
			netip.AddrFrom16([16]byte{0x20, 0x02, v4[0], v4[1], v4[2], v4[3], 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}),
			netip.AddrFrom16([16]byte{0x20, 0x01, 0, 0, 8, 8, 8, 8, 0, 0, 0, 0, inv[0], inv[1], inv[2], inv[3]}),
			netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x5e, 0xfe, v4[0], v4[1], v4[2], v4[3]}),
			netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 0, 0, v4[0], v4[1], v4[2], v4[3]}),
		)
	case 3:
		return proptest.OneOf(g,
			netip.MustParseAddr("2001:db8::1"),
			netip.MustParseAddr("2001:db8::1%eth0"),
			netip.MustParseAddr("fd12:3456::1"),
			netip.MustParseAddr("fd00:ec2::254%en0"),
			netip.MustParseAddr("fe80::1%eth0"),
			netip.MustParseAddr("::1"),
			netip.MustParseAddr("::"),
		)
	case 4:
		return netip.Addr{}
	default:
		var raw [16]byte
		for i := range raw {
			raw[i] = g.Byte()
		}
		return netip.AddrFrom16(raw)
	}
}

func TestPropPolicyAlgebraAndMetadataImmunity(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	type domainQuery struct {
		host string
		port uint16
	}
	type addrQuery struct {
		addr      netip.Addr
		port      uint16
		viaDomain bool
	}
	type platQuery struct {
		host string
		addr netip.Addr
		port uint16
	}

	proptest.Check(t, 250, func(t *testing.T, g *proptest.Gen) {
		nRules := g.Int(0, 40)
		rules := make([]Rule, nRules)
		for i := range rules {
			rules[i] = genRandomRule(g, now)
		}
		pol := Policy{Rules: rules}
		m := pol.Compile()

		// Build random query sets.
		dQueries := make([]domainQuery, 16)
		for i := range dQueries {
			h := randomASCIICase(g, proptest.OneOf(g, propDomainPool...))
			if g.Bool() {
				h += "."
			}
			port := uint16(0)
			if g.Int(0, 4) > 0 {
				port = proptest.OneOf(g, propPortPool...)
			}
			dQueries[i] = domainQuery{host: h, port: port}
		}
		aQueries := make([]addrQuery, 16)
		for i := range aQueries {
			aQueries[i] = addrQuery{
				addr:      genQueryAddr(g),
				port:      proptest.OneOf(g, propPortPool...),
				viaDomain: g.Bool(),
			}
		}
		pQueries := make([]platQuery, 12)
		for i := range pQueries {
			pQueries[i] = platQuery{
				host: randomASCIICase(g, proptest.OneOf(g, propDomainPool...)),
				addr: genQueryAddr(g),
				port: proptest.OneOf(g, propPortPool...),
			}
		}

		// 1. Metadata immunity (hosts + direct & transition-wrapped IPs) on both Policy and Matcher.
		metaHost := proptest.OneOf(g, metadataHosts...)
		if g.Bool() {
			metaHost = "sub." + metaHost
		}
		metaHost = randomASCIICase(g, metaHost)
		if g.Bool() {
			metaHost += ".:80"
		}
		for _, port := range []uint16{0, 80, 443} {
			if pol.DomainAllowed(metaHost, port, now) || m.DomainAllowed(metaHost, port, now) {
				t.Fatalf("metadata host %q port=%d allowed", metaHost, port)
			}
		}
		metaPrefix := proptest.OneOf(g, metadataPrefixes...)
		metaAddr := metaPrefix.Addr()
		metaTargets := []netip.Addr{metaAddr, metaAddr.WithZone("eth0")}
		if metaAddr.Is4() {
			b := metaAddr.As4()
			inv := [4]byte{^b[0], ^b[1], ^b[2], ^b[3]}
			metaTargets = append(metaTargets,
				netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, b[0], b[1], b[2], b[3]}),
				netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 0, 0, 0, 0, 0, 0, 0, b[0], b[1], b[2], b[3]}),
				netip.AddrFrom16([16]byte{0x20, 0x01, 0, 0, 8, 8, 8, 8, 0, 0, 0, 0, inv[0], inv[1], inv[2], inv[3]}),
				netip.AddrFrom16([16]byte{0x20, 0x02, b[0], b[1], b[2], b[3], 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}),
				netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x5e, 0xfe, b[0], b[1], b[2], b[3]}),
			)
		}
		for _, ma := range metaTargets {
			port := proptest.OneOf(g, propPortPool...)
			for _, via := range []bool{false, true} {
				if pol.AddressAllowed(ma, port, via, now) || m.AddressAllowed(ma, port, via, now) {
					t.Fatalf("metadata addr %s port=%d via=%v allowed", ma, port, via)
				}
			}
			if pol.PlatformAddressAllowed("enroll.corp.test", ma, port, now) || m.PlatformAddressAllowed("enroll.corp.test", ma, port, now) {
				t.Fatalf("metadata addr %s allowed via PlatformAddressAllowed", ma)
			}
		}
		// Commit cc0afaf7: 0.0.0.0/8 must never pass PlatformAddressAllowed.
		thisNetAddr := netip.AddrFrom4([4]byte{0, g.Byte(), g.Byte(), g.Byte()})
		if pol.PlatformAddressAllowed("enroll.corp.test", thisNetAddr, 8443, now) || m.PlatformAddressAllowed("enroll.corp.test", thisNetAddr, 8443, now) {
			t.Fatalf("0.0.0.0/8 addr %s allowed via PlatformAddressAllowed", thisNetAddr)
		}

		// 2. Compiled *Matcher agrees 100% with Policy (and nil *Matcher agrees with empty Policy{}).
		baseDomain := make([]bool, len(dQueries))
		for i, q := range dQueries {
			gotP := pol.DomainAllowed(q.host, q.port, now)
			gotM := m.DomainAllowed(q.host, q.port, now)
			if gotP != gotM {
				t.Fatalf("Matcher.DomainAllowed(%q, %d) = %v, Policy = %v", q.host, q.port, gotM, gotP)
			}
			baseDomain[i] = gotP
			var nilM *Matcher
			if nilM.DomainAllowed(q.host, q.port, now) != (Policy{}).DomainAllowed(q.host, q.port, now) {
				t.Fatalf("nil Matcher.DomainAllowed disagreed with empty Policy")
			}
		}
		baseAddr := make([]bool, len(aQueries))
		for i, q := range aQueries {
			gotP := pol.AddressAllowed(q.addr, q.port, q.viaDomain, now)
			gotM := m.AddressAllowed(q.addr, q.port, q.viaDomain, now)
			if gotP != gotM {
				t.Fatalf("Matcher.AddressAllowed(%s, %d, %v) = %v, Policy = %v", q.addr, q.port, q.viaDomain, gotM, gotP)
			}
			baseAddr[i] = gotP
			var nilM *Matcher
			if nilM.AddressAllowed(q.addr, q.port, q.viaDomain, now) != (Policy{}).AddressAllowed(q.addr, q.port, q.viaDomain, now) {
				t.Fatalf("nil Matcher.AddressAllowed(%s) disagreed with empty Policy", q.addr)
			}
		}
		basePlat := make([]bool, len(pQueries))
		for i, q := range pQueries {
			gotP := pol.PlatformAddressAllowed(q.host, q.addr, q.port, now)
			gotM := m.PlatformAddressAllowed(q.host, q.addr, q.port, now)
			if gotP != gotM {
				t.Fatalf("Matcher.PlatformAddressAllowed(%q, %s, %d) = %v, Policy = %v", q.host, q.addr, q.port, gotM, gotP)
			}
			basePlat[i] = gotP
		}

		// 3a. Adding an active matching domain ActionDeny rule never flips false->true and always flips true->false.
		targetD := dQueries[0]
		normD := NormalizeHost(targetD.host)
		denyPattern := normD
		if idx := strings.IndexByte(normD, '.'); idx > 0 && g.Bool() {
			denyPattern = "*." + normD[idx+1:]
		}
		var denyPorts []uint16
		if targetD.port != 0 {
			denyPorts = []uint16{targetD.port}
		}
		polDenyD := Policy{Rules: append(slices.Clone(rules), Rule{
			Domain: denyPattern,
			Ports:  denyPorts,
			Action: ActionDeny,
		})}
		mDenyD := polDenyD.Compile()
		if polDenyD.DomainAllowed(targetD.host, targetD.port, now) || mDenyD.DomainAllowed(targetD.host, targetD.port, now) {
			t.Fatalf("adding matching deny %q failed to deny (%q, %d)", denyPattern, targetD.host, targetD.port)
		}
		for i, q := range dQueries {
			gotP := polDenyD.DomainAllowed(q.host, q.port, now)
			gotM := mDenyD.DomainAllowed(q.host, q.port, now)
			if gotP != gotM {
				t.Fatalf("polDenyD mismatch on (%q, %d): P=%v M=%v", q.host, q.port, gotP, gotM)
			}
			if !baseDomain[i] && gotP {
				t.Fatalf("adding domain deny flipped false->true on (%q, %d)", q.host, q.port)
			}
		}

		// 3b. Adding an active matching CIDR ActionDeny rule never flips false->true and always flips true->false.
		for _, targetA := range aQueries {
			if !targetA.addr.IsValid() {
				continue
			}
			unmapped := targetA.addr.WithZone("").Unmap()
			var denyCIDR netip.Prefix
			if unmapped.Is4() {
				if g.Bool() {
					// Also exercise ::ffff: mapped CIDR deny (EG-1)
					b := unmapped.As4()
					mapped := netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, b[0], b[1], b[2], b[3]})
					denyCIDR = netip.PrefixFrom(mapped, g.Int(96, 128))
				} else {
					denyCIDR = netip.PrefixFrom(unmapped, g.Int(0, 32))
				}
			} else {
				v4s, v4n := embeddedIPv4s(unmapped)
				if v4n > 0 && g.Bool() {
					// Deny via embedded IPv4 CIDR (EG-5)
					denyCIDR = netip.PrefixFrom(v4s[0], g.Int(0, 32))
				} else {
					denyCIDR = netip.PrefixFrom(unmapped, g.Int(0, 128))
				}
			}
			polDenyA := Policy{Rules: append(slices.Clone(rules), Rule{
				CIDR:   denyCIDR,
				Ports:  []uint16{targetA.port},
				Action: ActionDeny,
			})}
			mDenyA := polDenyA.Compile()
			if polDenyA.AddressAllowed(targetA.addr, targetA.port, targetA.viaDomain, now) ||
				mDenyA.AddressAllowed(targetA.addr, targetA.port, targetA.viaDomain, now) {
				t.Fatalf("adding CIDR deny %s failed to block (%s, %d, %v)", denyCIDR, targetA.addr, targetA.port, targetA.viaDomain)
			}
			for i, q := range aQueries {
				gotP := polDenyA.AddressAllowed(q.addr, q.port, q.viaDomain, now)
				gotM := mDenyA.AddressAllowed(q.addr, q.port, q.viaDomain, now)
				if gotP != gotM {
					t.Fatalf("polDenyA mismatch on (%s, %d, %v): P=%v M=%v", q.addr, q.port, q.viaDomain, gotP, gotM)
				}
				if !baseAddr[i] && gotP {
					t.Fatalf("adding CIDR deny %s flipped false->true on (%s, %d, %v)", denyCIDR, q.addr, q.port, q.viaDomain)
				}
			}
			for i, q := range pQueries {
				gotP := polDenyA.PlatformAddressAllowed(q.host, q.addr, q.port, now)
				gotM := mDenyA.PlatformAddressAllowed(q.host, q.addr, q.port, now)
				if gotP != gotM {
					t.Fatalf("polDenyA platform mismatch on (%q, %s, %d): P=%v M=%v", q.host, q.addr, q.port, gotP, gotM)
				}
				if !basePlat[i] && gotP {
					t.Fatalf("adding CIDR deny %s flipped platform false->true on (%q, %s, %d)", denyCIDR, q.host, q.addr, q.port)
				}
			}
			break
		}

		// 4. Adding expired rules (ExpiresAt <= now) must never alter any decision.
		expRules := slices.Clone(rules)
		for range g.Int(1, 5) {
			er := genRandomRule(g, now)
			if g.Bool() {
				er.ExpiresAt = now // exact boundary
			} else {
				er.ExpiresAt = now.Add(-time.Duration(g.Int(1, 3600)) * time.Second)
			}
			expRules = append(expRules, er)
		}
		polExp := Policy{Rules: expRules}
		mExp := polExp.Compile()
		for i, q := range dQueries {
			if got := polExp.DomainAllowed(q.host, q.port, now); got != baseDomain[i] {
				t.Fatalf("expired rule altered Policy.DomainAllowed(%q, %d): %v -> %v", q.host, q.port, baseDomain[i], got)
			}
			if got := mExp.DomainAllowed(q.host, q.port, now); got != baseDomain[i] {
				t.Fatalf("expired rule altered Matcher.DomainAllowed(%q, %d): %v -> %v", q.host, q.port, baseDomain[i], got)
			}
		}
		for i, q := range aQueries {
			if got := polExp.AddressAllowed(q.addr, q.port, q.viaDomain, now); got != baseAddr[i] {
				t.Fatalf("expired rule altered Policy.AddressAllowed(%s, %d, %v): %v -> %v", q.addr, q.port, q.viaDomain, baseAddr[i], got)
			}
			if got := mExp.AddressAllowed(q.addr, q.port, q.viaDomain, now); got != baseAddr[i] {
				t.Fatalf("expired rule altered Matcher.AddressAllowed(%s, %d, %v): %v -> %v", q.addr, q.port, q.viaDomain, baseAddr[i], got)
			}
		}
		for i, q := range pQueries {
			if got := polExp.PlatformAddressAllowed(q.host, q.addr, q.port, now); got != basePlat[i] {
				t.Fatalf("expired rule altered Policy.PlatformAddressAllowed(%q, %s, %d): %v -> %v", q.host, q.addr, q.port, basePlat[i], got)
			}
			if got := mExp.PlatformAddressAllowed(q.host, q.addr, q.port, now); got != basePlat[i] {
				t.Fatalf("expired rule altered Matcher.PlatformAddressAllowed(%q, %s, %d): %v -> %v", q.host, q.addr, q.port, basePlat[i], got)
			}
		}
		// 5. Commit 952e24d1 & 51dc3ec0: Platform flag allows RFC1918/CGNAT/ULA private addresses
		// (never public, loopback, link-local, 0.0.0.0/8, multicast, or metadata).
		platOnly := Policy{Rules: []Rule{
			{Domain: "plat.corp.test", Action: ActionAllow, Ports: []uint16{8443}, Platform: true},
		}}
		platM := platOnly.Compile()
		privOK := proptest.OneOf(g,
			netip.AddrFrom4([4]byte{10, g.Byte(), g.Byte(), g.Byte()}),
			netip.AddrFrom4([4]byte{172, byte(g.Int(16, 31)), g.Byte(), g.Byte()}), //nolint:gosec // bounded [16,31]
			netip.AddrFrom4([4]byte{192, 168, g.Byte(), g.Byte()}),
			netip.AddrFrom4([4]byte{100, byte(g.Int(64, 127)), g.Byte(), g.Byte()}), //nolint:gosec // bounded [64,127]
			netip.AddrFrom16([16]byte{0xfd, 0x12, g.Byte(), g.Byte(), 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}),
		)
		if !IsMetadata(privOK) {
			if !platOnly.PlatformAddressAllowed("plat.corp.test", privOK, 8443, now) ||
				!platM.PlatformAddressAllowed("plat.corp.test", privOK, 8443, now) {
				t.Fatalf("platform endpoint must allow private addr %s", privOK)
			}
		}
	})

	// Concurrent read safety on compiled *Matcher under -race.
	pol := buildBenchPolicy(120)
	m := pol.Compile()
	var wg sync.WaitGroup
	for worker := range uint8(8) {
		wg.Add(1)
		go func(id uint8) {
			defer wg.Done()
			for i := range uint8(200) {
				_ = m.DomainAllowed(propDomainPool[int(id+i)%len(propDomainPool)], 443, now)
				_ = m.AddressAllowed(netip.AddrFrom4([4]byte{10, 200, id, i}), 443, true, now)
				_ = m.PlatformAddressAllowed("api.github.com", netip.AddrFrom4([4]byte{10, 0, 0, 1}), 443, now)
			}
		}(worker)
	}
	wg.Wait()
}

func genHostString(g *proptest.Gen) string {
	switch g.Int(0, 7) {
	case 0, 1:
		// Valid-ish multi-label domain with optional mixed case, dot, port, spaces
		labels := g.Int(1, 4)
		parts := make([]string, labels)
		for i := range parts {
			parts[i] = g.AlphaNum(1, 12)
		}
		h := strings.Join(parts, ".")
		if g.Bool() {
			h += "."
		}
		if g.Bool() {
			h += ":" + strconv.Itoa(g.Int(1, 65535))
		}
		if g.Bool() {
			h = " " + h + " "
		}
		return h
	case 2:
		// Invalid ports / multi-colon / trailing double dot
		base := proptest.OneOf(g, "example.com", "metadata.google.internal", "api.github.com")
		return base + proptest.OneOf(g, ":0", ":65536", ":abc", ":", ":80:evil", "..:80", ":-1", ":+443")
	case 3:
		// IPv6 literal (must never be corrupted into a valid domain by NormalizeHost)
		a := genQueryAddr(g)
		if !a.IsValid() || a.Is4() {
			a = netip.MustParseAddr("fd00:ec2::254")
		}
		s := a.String()
		if g.Bool() {
			return "[" + s + "]:443"
		}
		return s
	case 4:
		// Wildcard or label edge cases
		return proptest.OneOf(g,
			"*.example.com",
			"*.metadata.google.internal",
			"-leading.com",
			"trailing-.com",
			"a..b.com",
			strings.Repeat("a", 63)+".com",
			strings.Repeat("a", 64)+".com",
			strings.Repeat("a.", 130)+"com",
		)
	case 5:
		// Metadata host with variations
		m := randomASCIICase(g, proptest.OneOf(g, metadataHosts...))
		if g.Bool() {
			m = "sub." + m
		}
		return m + proptest.OneOf(g, "", ".", ":80", ".:443")
	case 6:
		return g.UTF8(0, 24)
	default:
		return genInterestingIPv4(g).String() + proptest.OneOf(g, "", ".", ":80", ".:443")
	}
}

func TestPropNormalizeHostAndCheckRawURL(t *testing.T) {
	proptest.Check(t, 500, func(t *testing.T, g *proptest.Gen) {
		// 1. NormalizeHost idempotence and canonical invariants.
		h := genHostString(g)
		n := NormalizeHost(h)
		if nn := NormalizeHost(n); nn != n {
			t.Fatalf("NormalizeHost not idempotent: NormalizeHost(%q)=%q, NormalizeHost(%q)=%q", h, n, n, nn)
		}
		if n != "" {
			if n != strings.ToLower(n) || len(n) > 253 || strings.ContainsAny(n, ":*/ \t\r\n[]%") || strings.HasSuffix(n, ".") {
				t.Fatalf("NormalizeHost(%q) = %q violated canonical form", h, n)
			}
			// Equivalence under ASCII case, whitespace, single trailing dot, and valid port.
			port := strconv.Itoa(g.Int(1, 65535))
			redecorated := " \t" + randomASCIICase(g, n) + ".:" + port + " "
			if got := NormalizeHost(redecorated); got != n {
				t.Fatalf("NormalizeHost(%q) = %q, want %q", redecorated, got, n)
			}
		}

		// Any valid IPv6 literal must always normalize to "".
		v6 := genQueryAddr(g)
		if v6.IsValid() && v6.Is6() {
			if got := NormalizeHost(v6.String()); got != "" {
				t.Fatalf("NormalizeHost(%q) corrupted IPv6 literal into %q", v6.String(), got)
			}
			if got := NormalizeHost("[" + v6.String() + "]:443"); got != "" {
				t.Fatalf("NormalizeHost([%s]:443) corrupted IPv6 literal into %q", v6.String(), got)
			}
		}

		// 2. CheckRawURL(u) == nil => !ForbiddenHost(host) (commits 0154c1c6, 2fb071ca, cc0afaf7).
		scheme := proptest.OneOf(g, "http://", "https://", "//", "ws://", "")
		userinfo := ""
		if scheme != "" && g.Int(0, 4) == 0 {
			userinfo = "user:pass@"
		}
		var urlHost string
		switch g.Int(0, 5) {
		case 0:
			urlHost = genHostString(g)
		case 1:
			v4 := genInterestingIPv4(g)
			b := v4.As4()
			n32 := binary.BigEndian.Uint32(b[:])
			urlHost = proptest.OneOf(g,
				v4.String(),
				fmt.Sprintf("%d", n32),
				fmt.Sprintf("0x%x", n32),
				fmt.Sprintf("0%o.0%o.0%o.0%o", b[0], b[1], b[2], b[3]),
			)
		case 2:
			v4 := genInterestingIPv4(g).As4()
			inv := [4]byte{^v4[0], ^v4[1], ^v4[2], ^v4[3]}
			a := proptest.OneOf(g,
				netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, v4[0], v4[1], v4[2], v4[3]}),
				netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 0, 0, 0, 0, 0, 0, 0, v4[0], v4[1], v4[2], v4[3]}),
				netip.AddrFrom16([16]byte{0x20, 0x02, v4[0], v4[1], v4[2], v4[3], 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}),
				netip.AddrFrom16([16]byte{0x20, 0x01, 0, 0, 8, 8, 8, 8, 0, 0, 0, 0, inv[0], inv[1], inv[2], inv[3]}),
				netip.AddrFrom16([16]byte{0xfe, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}),
			)
			zone := proptest.OneOf(g, "", "%25eth0", "%25.", "%25%20")
			urlHost = "[" + a.String() + zone + "]"
		case 3:
			urlHost = randomASCIICase(g, proptest.OneOf(g, metadataHosts...)) + proptest.OneOf(g, "", ".")
		case 4:
			urlHost = proptest.OneOf(g, propDomainPool...)
		default:
			urlHost = g.UTF8(0, 16)
		}
		portPart := ""
		if g.Bool() && !strings.Contains(urlHost, ":") {
			portPart = ":" + strconv.Itoa(g.Int(1, 65535))
		}
		rawURL := scheme + userinfo + urlHost + portPart + proptest.OneOf(g, "", "/", "/v1/meta?k=v#frag")
		if g.Bool() {
			rawURL = " " + rawURL + " "
		}

		err := CheckRawURL(rawURL)
		if err == nil {
			u, perr := url.Parse(strings.TrimSpace(rawURL))
			if perr != nil {
				t.Fatalf("CheckRawURL(%q) == nil but url.Parse failed: %v", rawURL, perr)
			}
			host := u.Hostname()
			if host == "" {
				t.Fatalf("CheckRawURL(%q) == nil for empty hostname", rawURL)
			}
			if ForbiddenHost(host) {
				t.Fatalf("CheckRawURL(%q) == nil but ForbiddenHost(%q) == true", rawURL, host)
			}
			if IsMetadataHost(host) {
				t.Fatalf("CheckRawURL(%q) == nil but IsMetadataHost(%q) == true", rawURL, host)
			}
			if a, aerr := netip.ParseAddr(host); aerr == nil && ForbiddenAddr(a) {
				t.Fatalf("CheckRawURL(%q) == nil for forbidden address %s", rawURL, a)
			}
			if a, ok := parseLegacyIPv4(host); ok && ForbiddenAddr(a) {
				t.Fatalf("CheckRawURL(%q) == nil for forbidden legacy IPv4 %s", rawURL, a)
			}
		}

		// Explicitly verify forbidden destination URLs always yield ErrForbiddenDestination.
		forbV4 := proptest.OneOf(g,
			netip.MustParseAddr("169.254.169.254"),
			netip.MustParseAddr("169.254.0.23"),
			netip.MustParseAddr("192.0.0.192"),
			netip.MustParseAddr("100.100.100.200"),
			netip.AddrFrom4([4]byte{0, g.Byte(), g.Byte(), g.Byte()}),
			netip.AddrFrom4([4]byte{169, 254, g.Byte(), g.Byte()}),
			netip.AddrFrom4([4]byte{224, g.Byte(), g.Byte(), g.Byte()}),
		)
		fb := forbV4.As4()
		forbURL := proptest.OneOf(g,
			"http://"+forbV4.String()+"/latest",
			fmt.Sprintf("http://0x%x/", binary.BigEndian.Uint32(fb[:])),
			fmt.Sprintf("https://[::ffff:%s]:443/", forbV4),
			fmt.Sprintf("http://[64:ff9b::%s]/", forbV4),
			"http://[fe80::1%25.]/",
			"http://１６９.２５４.１６９.２５４/latest",
			"http://"+randomASCIICase(g, proptest.OneOf(g, metadataHosts...))+".:80/",
		)
		if ferr := CheckRawURL(forbURL); !errors.Is(ferr, ErrForbiddenDestination) {
			t.Fatalf("CheckRawURL(%q) = %v, want ErrForbiddenDestination", forbURL, ferr)
		}
	})
}
