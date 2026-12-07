package policy

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// lastPrefixAddr returns the highest address contained in p (all host bits set to 1).
func lastPrefixAddr(p netip.Prefix) netip.Addr {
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
		v := binary.BigEndian.Uint32(b[:]) | mask
		binary.BigEndian.PutUint32(b[:], v)
		return netip.AddrFrom4(b)
	}
	b := p.Addr().As16()
	hi := binary.BigEndian.Uint64(b[:8])
	lo := binary.BigEndian.Uint64(b[8:])
	hostBits := 128 - p.Bits()
	switch {
	case hostBits == 128:
		hi, lo = ^uint64(0), ^uint64(0)
	case hostBits >= 64:
		lo = ^uint64(0)
		if rem := hostBits - 64; rem > 0 {
			hi |= (uint64(1) << rem) - 1
		}
	case hostBits > 0:
		lo |= (uint64(1) << hostBits) - 1
	}
	binary.BigEndian.PutUint64(b[:8], hi)
	binary.BigEndian.PutUint64(b[8:], lo)
	return netip.AddrFrom16(b)
}

// patternAddr fills the host bits of p with the repeating byte pat.
func patternAddr(p netip.Prefix, pat byte) netip.Addr {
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
		fill := uint32(pat)<<24 | uint32(pat)<<16 | uint32(pat)<<8 | uint32(pat)
		v := (binary.BigEndian.Uint32(b[:]) &^ mask) | (fill & mask)
		binary.BigEndian.PutUint32(b[:], v)
		return netip.AddrFrom4(b)
	}
	b := p.Addr().As16()
	hi := binary.BigEndian.Uint64(b[:8])
	lo := binary.BigEndian.Uint64(b[8:])
	fill64 := uint64(pat) * 0x0101010101010101
	hostBits := 128 - p.Bits()
	switch {
	case hostBits == 128:
		hi, lo = fill64, fill64
	case hostBits >= 64:
		lo = fill64
		if rem := hostBits - 64; rem > 0 {
			m := (uint64(1) << rem) - 1
			hi = (hi &^ m) | (fill64 & m)
		}
	case hostBits > 0:
		m := (uint64(1) << hostBits) - 1
		lo = (lo &^ m) | (fill64 & m)
	}
	binary.BigEndian.PutUint64(b[:8], hi)
	binary.BigEndian.PutUint64(b[8:], lo)
	return netip.AddrFrom16(b)
}

func intersectPrefixes(a, b netip.Prefix) (netip.Prefix, bool) {
	a, b = a.Masked(), b.Masked()
	if !a.Overlaps(b) {
		return netip.Prefix{}, false
	}
	if a.Bits() >= b.Bits() {
		return a, true
	}
	return b, true
}

func samplePrefixAddrs(p netip.Prefix) []netip.Addr {
	p = p.Masked()
	first := p.Addr()
	last := lastPrefixAddr(p)
	out := []netip.Addr{first, last}
	if next := first.Next(); next.IsValid() && p.Contains(next) {
		out = append(out, next)
		if next2 := next.Next(); next2.IsValid() && p.Contains(next2) {
			out = append(out, next2)
		}
	}
	if prev := last.Prev(); prev.IsValid() && p.Contains(prev) {
		out = append(out, prev)
	}
	for _, pat := range []byte{0x55, 0xaa, 0x80, 0x01} {
		a := patternAddr(p, pat)
		if p.Contains(a) {
			out = append(out, a)
		}
	}
	return out
}

type independentV4Codec struct {
	container  netip.Prefix
	byteOffset int
	bitOffset  int
	invert     bool
}

// independentCodecs is deliberately defined separately from embeddedV4Spaces so
// TestFormalPrefixBoundaryInvariants verifies implementation against an independent spec.
var independentCodecs = []independentV4Codec{
	{container: netip.MustParsePrefix("::ffff:0:0/96"), byteOffset: 12, bitOffset: 96},
	{container: netip.MustParsePrefix("::ffff:0:0:0/96"), byteOffset: 12, bitOffset: 96},
	{container: netip.MustParsePrefix("64:ff9b::/96"), byteOffset: 12, bitOffset: 96},
	{container: netip.MustParsePrefix("2002::/16"), byteOffset: 2, bitOffset: 16},
	{container: netip.MustParsePrefix("2001:0000::/32"), byteOffset: 4, bitOffset: 32},
	{container: netip.MustParsePrefix("2001:0000::/32"), byteOffset: 12, bitOffset: 96, invert: true},
	{container: netip.MustParsePrefix("::/96"), byteOffset: 12, bitOffset: 96},
	{container: netip.MustParsePrefix("fe80::5efe:0:0/96"), byteOffset: 12, bitOffset: 96},
	{container: netip.MustParsePrefix("fe80::200:5efe:0:0/96"), byteOffset: 12, bitOffset: 96},
	{container: netip.MustParsePrefix("::5efe:0:0/96"), byteOffset: 12, bitOffset: 96},
	{container: netip.MustParsePrefix("::200:5efe:0:0/96"), byteOffset: 12, bitOffset: 96},
}

// synthesizeCandidates generates concrete addresses inside p targeting every prefix in targets
// directly and through every IPv6 transition encoding.
func synthesizeCandidates(p netip.Prefix, targets []netip.Prefix) []netip.Addr {
	p = p.Masked()
	cands := samplePrefixAddrs(p)
	if p.Addr().Is4() {
		for _, t := range targets {
			if !t.Addr().Is4() {
				continue
			}
			if inter, ok := intersectPrefixes(p, t); ok {
				cands = append(cands, inter.Addr(), lastPrefixAddr(inter))
			}
		}
		return cands
	}
	// IPv6 direct targets.
	for _, t := range targets {
		if !t.Addr().Is6() {
			continue
		}
		if inter, ok := intersectPrefixes(p, t); ok {
			cands = append(cands, inter.Addr(), lastPrefixAddr(inter))
		}
	}
	// Fixed-offset IPv6 transition spaces (independent spec).
	for _, sp := range independentCodecs {
		q, ok := intersectPrefixes(p, sp.container)
		if !ok {
			continue
		}
		var v4Q netip.Prefix
		if q.Bits() <= sp.bitOffset {
			v4Q = allIPv4
		} else {
			qb := q.Addr().As16()
			v4 := [4]byte{qb[sp.byteOffset], qb[sp.byteOffset+1], qb[sp.byteOffset+2], qb[sp.byteOffset+3]}
			if sp.invert {
				v4 = [4]byte{^v4[0], ^v4[1], ^v4[2], ^v4[3]}
			}
			v4Q = netip.PrefixFrom(netip.AddrFrom4(v4), min(q.Bits()-sp.bitOffset, 32)).Masked()
		}
		for _, t := range targets {
			if !t.Addr().Is4() {
				continue
			}
			v4Inter, ok := intersectPrefixes(v4Q, t)
			if !ok {
				continue
			}
			for _, v4 := range samplePrefixAddrs(v4Inter) {
				b := q.Addr().As16()
				raw := v4.As4()
				if sp.invert {
					raw = [4]byte{^raw[0], ^raw[1], ^raw[2], ^raw[3]}
				}
				copy(b[sp.byteOffset:sp.byteOffset+4], raw[:])
				if a := netip.AddrFrom16(b); p.Contains(a) {
					cands = append(cands, a)
				}
			}
		}
	}
	// Local NAT64 (64:ff9b:1::/48) across /48, /56, /64, /96 layouts.
	if q, ok := intersectPrefixes(p, nat64Local); ok {
		if q.Bits() <= 96 {
			for _, t := range targets {
				if !t.Addr().Is4() {
					continue
				}
				for _, v4 := range samplePrefixAddrs(t) {
					b := q.Addr().As16()
					raw := v4.As4()
					copy(b[12:16], raw[:])
					if a := netip.AddrFrom16(b); p.Contains(a) {
						cands = append(cands, a)
					}
				}
			}
		} else {
			qb := q.Addr().As16()
			k := q.Bits() - 96
			// /96 slice intersection.
			v4Q := netip.PrefixFrom(netip.AddrFrom4([4]byte{qb[12], qb[13], qb[14], qb[15]}), k).Masked()
			for _, t := range targets {
				if !t.Addr().Is4() {
					continue
				}
				if v4Inter, ok := intersectPrefixes(v4Q, t); ok {
					for _, v4 := range samplePrefixAddrs(v4Inter) {
						b := qb
						raw := v4.As4()
						copy(b[12:16], raw[:])
						if a := netip.AddrFrom16(b); p.Contains(a) {
							cands = append(cands, a)
						}
					}
				}
			}
			// /64 slice intersection (only byte 12 varies with k bits).
			if qb[8] == 0 && (qb[6] != 0 || qb[7] != 0 || qb[9] != 0 || qb[10] != 0 || qb[11] != 0) {
				v4Q64 := netip.PrefixFrom(netip.AddrFrom4([4]byte{qb[9], qb[10], qb[11], qb[12]}), 24+min(k, 8)).Masked()
				for _, t := range targets {
					if !t.Addr().Is4() {
						continue
					}
					if v4Inter, ok := intersectPrefixes(v4Q64, t); ok {
						for _, v4 := range samplePrefixAddrs(v4Inter) {
							b := qb
							b[12] = v4.As4()[3]
							if a := netip.AddrFrom16(b); p.Contains(a) {
								cands = append(cands, a)
							}
						}
					}
				}
			}
		}
	}
	return cands
}

func findWitness(p netip.Prefix, targets []netip.Prefix, pred func(netip.Addr) bool) (netip.Addr, bool) {
	for _, a := range synthesizeCandidates(p, targets) {
		if p.Contains(a) && pred(a) {
			return a, true
		}
	}
	return netip.Addr{}, false
}

// buildBoundaryPrefixCorpus enumerates boundary prefixes across all IPv4, IPv6, and transition spaces.
func buildBoundaryPrefixCorpus() []netip.Prefix {
	seen := make(map[netip.Prefix]struct{})
	add := func(p netip.Prefix) {
		if !p.IsValid() {
			return
		}
		seen[p.Masked()] = struct{}{}
	}
	addAncestors := func(a netip.Addr, minBits int) {
		if !a.IsValid() {
			return
		}
		for bits := minBits; bits <= a.BitLen(); bits++ {
			add(netip.PrefixFrom(a, bits))
		}
	}
	addTargetBoundaries := func(t netip.Prefix) {
		t = t.Masked()
		first := t.Addr()
		last := lastPrefixAddr(t)
		addAncestors(first, 0)
		addAncestors(last, 0)
		if prev := first.Prev(); prev.IsValid() {
			addAncestors(prev, 0)
		}
		if next := last.Next(); next.IsValid() {
			addAncestors(next, 0)
		}
	}

	allTargets := append(slices.Clone(privatePrefixes), metadataPrefixes...)
	for _, t := range allTargets {
		addTargetBoundaries(t)
	}

	// Exhaustive IPv4 /8 sweep and /9../12 around RFC1918/CGNAT/link-local/metadata.
	for i := range 256 {
		add(netip.PrefixFrom(netip.AddrFrom4([4]byte{byte(i), 0, 0, 0}), 8))
	}
	for _, raw := range []string{
		"172.0.0.0/11", "172.0.0.0/12", "172.16.0.0/12", "172.32.0.0/12",
		"192.0.0.0/9", "192.128.0.0/9", "192.0.0.0/24", "192.0.0.192/31", "192.0.0.190/31",
		"100.0.0.0/9", "100.64.0.0/10", "100.128.0.0/10",
		"169.0.0.0/8", "169.254.0.0/16", "169.255.0.0/16",
		"127.0.0.0/8", "126.0.0.0/7", "8.0.0.0/6", "2.0.0.0/7",
		"fe00::/7", "fe00::/8", "fe00::/9", "fe80::/10", "fe80::/11", "fea0::/11", "fe80::/64", "fe80:1::/32",
		"fc00::/6", "fc00::/7", "fc00::/8", "fd00::/8", "fd01::/16", "f800::/6", "ff00::/8",
		"2001:db8::/32", "2001:db8::/64", "2001:db8::1/128",
		"::/0", "::/95", "::/96", "::/126", "::/127", "::/128", "::1/128", "::0.0.0.2/128", "::8.8.8.8/128",
		"::fffe:0:0/95", "::fffe:0:0/96", "::ffff:0:0/95", "::ffff:0:0/96", "::ffff:8.8.8.8/128",
		"::ffff:0:0:0/95", "::ffff:0:0:0/96", "::ffff:0:8.8.8.8/128",
		"::5efe:0:0/95", "::5efe:0:0/96", "::5efe:8.8.8.8/128",
		"::200:5efe:0:0/95", "::200:5efe:0:0/96", "::200:5efe:8.8.8.8/128",
		"fe80::5efe:0:0/96", "fe80::5efe:8.8.8.8/128", "fe80::200:5efe:0:0/96",
		"2001:0000::/31", "2001:0000::/32", "2001:0001::/32",
		"2001:0000:0808:0808::/64", "2001:0000:0808:0808::/96",
		"2001:0000:0808:0808::8000:0000/97", "2001:0000:0808:0808::0000:0000/97",
		"2001:0000:0808:0808::0000:0000/104", "2001:0000:0808:0808::f700:0000/104",
		"2001:0000:0808:0808::f7f7:f7f7/128", "2001:0000:0808:0808:ffff:ffff:f7f7:f7f7/128",
		"2001:0000:0808:0808:0000:5efe:f7f7:f7f7/128",
		"2001:0000:0808:0808::53e0:0000/108", "2001:0000:0808:0808::53d0:0000/108",
		"2001:0000:0808:0808::5601:5600/127", "2001:0000:0808:0808::5601:5600/128",
		"2001:0000:0808:0808::5601:5601/128", "2001:0000:0a00:0000::f7f7:f7f7/128",
		"2001:0000:a9fe:a9fe::f7f7:f7f7/128",
		"64:ff9b:1:0808:0008:0800::/127", "64:ff9b:1:0808:0008:0800::/128",
		"64:ff9b:1:0001:0002:0300::/128", "64:ff9b:1:0000:0001:0203::/128",
		"64:ff9b:1:0000:0000:0102:0300:0000/128", "64:ff9b:1:0000:0000:0001:0200:0000/128",
		"64:ff9b:1::0808:0808/128", "64:ff9b:1::0800:0000/104",
		"64:ff9b:1:0000:0100::0808:0808/128", "64:ff9b:1:0000:0100::0000:0000/128",
	} {
		add(netip.MustParsePrefix(raw))
	}

	// Transition-embedded boundary prefixes for key IPv4 addresses.
	keyV4 := []netip.Addr{
		netip.MustParseAddr("0.0.0.0"),
		netip.MustParseAddr("0.0.0.1"),
		netip.MustParseAddr("0.0.0.2"),
		netip.MustParseAddr("0.1.2.3"),
		netip.MustParseAddr("0.255.255.255"),
		netip.MustParseAddr("1.0.0.0"),
		netip.MustParseAddr("8.8.8.8"),
		netip.MustParseAddr("10.0.0.0"),
		netip.MustParseAddr("10.0.0.1"),
		netip.MustParseAddr("100.64.0.0"),
		netip.MustParseAddr("100.100.100.200"),
		netip.MustParseAddr("127.0.0.1"),
		netip.MustParseAddr("169.254.0.23"),
		netip.MustParseAddr("169.254.169.254"),
		netip.MustParseAddr("169.254.170.2"),
		netip.MustParseAddr("172.16.0.0"),
		netip.MustParseAddr("192.0.0.191"),
		netip.MustParseAddr("192.0.0.192"),
		netip.MustParseAddr("192.0.0.193"),
		netip.MustParseAddr("192.168.0.0"),
		netip.MustParseAddr("224.0.0.1"),
		netip.MustParseAddr("240.0.0.1"),
	}
	for _, v4 := range keyV4 {
		b := v4.As4()
		inv := [4]byte{^b[0], ^b[1], ^b[2], ^b[3]}
		// Fixed-offset spaces.
		addAncestors(netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, b[0], b[1], b[2], b[3]}), 94)
		addAncestors(netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 0, 0, b[0], b[1], b[2], b[3]}), 94)
		addAncestors(netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 0, 0, 0, 0, 0, 0, 0, b[0], b[1], b[2], b[3]}), 94)
		addAncestors(netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, b[0], b[1], b[2], b[3]}), 94)
		addAncestors(netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x5e, 0xfe, b[0], b[1], b[2], b[3]}), 94)
		addAncestors(netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0x02, 0, 0x5e, 0xfe, b[0], b[1], b[2], b[3]}), 94)
		addAncestors(netip.AddrFrom16([16]byte{0xfe, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0x5e, 0xfe, b[0], b[1], b[2], b[3]}), 94)
		addAncestors(netip.AddrFrom16([16]byte{0xfe, 0x80, 0, 0, 0, 0, 0, 0, 0x02, 0, 0x5e, 0xfe, b[0], b[1], b[2], b[3]}), 94)
		// 6to4.
		addAncestors(netip.AddrFrom16([16]byte{0x20, 0x02, b[0], b[1], b[2], b[3], 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}), 14)
		// Teredo server (with public client ^8.8.8.8 = f7f7f7f7) & client (with public server 8.8.8.8).
		addAncestors(netip.AddrFrom16([16]byte{0x20, 0x01, 0, 0, b[0], b[1], b[2], b[3], 0, 0, 0, 0, 0xf7, 0xf7, 0xf7, 0xf7}), 30)
		addAncestors(netip.AddrFrom16([16]byte{0x20, 0x01, 0, 0, 8, 8, 8, 8, 0, 0, 0, 0, inv[0], inv[1], inv[2], inv[3]}), 94)
		// Local NAT64: /96, /48, /56, /64 (with zero & public suffixes, plus u=1).
		addAncestors(netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, 0, 0, 0, 0, 0, b[0], b[1], b[2], b[3]}), 94)
		addAncestors(netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, b[0], b[1], 0, b[2], b[3], 0, 0, 0, 0, 0}), 95)
		addAncestors(netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, b[0], b[1], 0, b[2], b[3], 0, 8, 8, 8, 8}), 95)
		addAncestors(netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, b[0], 0, b[1], b[2], b[3], 0, 0, 0, 0}), 95)
		addAncestors(netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, 0, 0, b[0], b[1], b[2], b[3], 0, 0, 0}), 95)
		addAncestors(netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, 0, 1, 0, 0, 0, b[0], b[1], b[2], b[3]}), 95)
	}

	out := make([]netip.Prefix, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	return out
}

// Invariant 1, 2, 3:
//   - OverlapsMetadata(P) <=> exists a in P: IsMetadata(a)
//   - OverlapsPrivate(P)  <=> exists a in P: IsPrivate(a)
//   - IsMetadata(a)       =>  IsPrivate(a)
//   - OverlapsMetadata(P) =>  OverlapsPrivate(P)
//   - WithinPrivate(P)    =>  forall a in P: IsPrivate(a)
func TestFormalPrefixBoundaryInvariants(t *testing.T) {
	corpus := buildBoundaryPrefixCorpus()
	allPrivateTargets := append(slices.Clone(privatePrefixes), metadataPrefixes...)

	for _, p := range corpus {
		// Unmasked host-bit invariance.
		unmasked := netip.PrefixFrom(lastPrefixAddr(p), p.Bits())
		if OverlapsMetadata(unmasked) != OverlapsMetadata(p) {
			t.Fatalf("OverlapsMetadata not mask-invariant for %s vs %s", unmasked, p)
		}
		if OverlapsPrivate(unmasked) != OverlapsPrivate(p) {
			t.Fatalf("OverlapsPrivate not mask-invariant for %s vs %s", unmasked, p)
		}
		if WithinPrivate(unmasked) != WithinPrivate(p) {
			t.Fatalf("WithinPrivate not mask-invariant for %s vs %s", unmasked, p)
		}

		// Invariant 1: OverlapsMetadata(P) <=> exists a in P: IsMetadata(a).
		gotMeta := OverlapsMetadata(p)
		wMeta, hasMeta := findWitness(p, metadataPrefixes, IsMetadata)
		if gotMeta && !hasMeta {
			t.Fatalf("SOUNDNESS VIOLATION: OverlapsMetadata(%s) = true, but no metadata witness found", p)
		}
		if !gotMeta && hasMeta {
			t.Fatalf("COMPLETENESS VIOLATION: OverlapsMetadata(%s) = false, but witness %s has IsMetadata=true", p, wMeta)
		}

		// Invariant 2: OverlapsPrivate(P) <=> exists a in P: IsPrivate(a).
		gotPriv := OverlapsPrivate(p)
		wPriv, hasPriv := findWitness(p, allPrivateTargets, IsPrivate)
		if gotPriv && !hasPriv {
			t.Fatalf("SOUNDNESS VIOLATION: OverlapsPrivate(%s) = true, but no private witness found", p)
		}
		if !gotPriv && hasPriv {
			t.Fatalf("COMPLETENESS VIOLATION: OverlapsPrivate(%s) = false, but witness %s has IsPrivate=true", p, wPriv)
		}

		// Implication: OverlapsMetadata => OverlapsPrivate.
		if gotMeta && !gotPriv {
			t.Fatalf("MONOTONICITY VIOLATION: OverlapsMetadata(%s) = true, but OverlapsPrivate = false", p)
		}

		// Invariant 3: WithinPrivate(P) => forall a in P: IsPrivate(a).
		if WithinPrivate(p) {
			if !gotPriv {
				t.Fatalf("WithinPrivate(%s) = true, but OverlapsPrivate = false", p)
			}
			for _, a := range samplePrefixAddrs(p) {
				if !IsPrivate(a) {
					t.Fatalf("WITHIN-PRIVATE VIOLATION: WithinPrivate(%s) = true, but %s has IsPrivate=false", p, a)
				}
			}
		}

		// Monotonicity on immediate parent prefix: P subset parent(P).
		if p.Bits() > 0 {
			parent := netip.PrefixFrom(p.Addr(), p.Bits()-1).Masked()
			if gotMeta && !OverlapsMetadata(parent) {
				t.Fatalf("PARENT MONOTONICITY VIOLATION: OverlapsMetadata(%s)=true, OverlapsMetadata(%s)=false", p, parent)
			}
			if gotPriv && !OverlapsPrivate(parent) {
				t.Fatalf("PARENT MONOTONICITY VIOLATION: OverlapsPrivate(%s)=true, OverlapsPrivate(%s)=false", p, parent)
			}
			if WithinPrivate(parent) && !WithinPrivate(p) {
				t.Fatalf("WITHIN-PRIVATE MONOTONICITY VIOLATION: WithinPrivate(%s)=true, WithinPrivate(%s)=false", parent, p)
			}
		}

		// Pointwise IsMetadata(a) => IsPrivate(a) across samples.
		for _, a := range samplePrefixAddrs(p) {
			if IsMetadata(a) && !IsPrivate(a) {
				t.Fatalf("METADATA-PRIVATE VIOLATION: IsMetadata(%s)=true, IsPrivate(%s)=false", a, a)
			}
		}
	}

	// Verify non-link-local transition prefixes are never WithinPrivate (sandbox red-line translation invariant).
	for _, raw := range []string{
		"64:ff9b::10.0.0.0/104",
		"64:ff9b:1::10.0.0.0/104",
		"2002:0a00::/24",
		"2001:0000:0a00:0000::f7f7:f7f7/128",
		"2001:0000:0808:0808::f5ff:fffe/128",
		"::ffff:0:10.0.0.0/104",
		"::10.0.0.0/104",
		"::5efe:10.0.0.0/104",
		"::200:5efe:10.0.0.0/104",
	} {
		if WithinPrivate(netip.MustParsePrefix(raw)) {
			t.Fatalf("transition prefix %s must not be WithinPrivate", raw)
		}
	}

	// Invalid prefix must fail closed to false on all prefix predicates.
	if OverlapsMetadata(netip.Prefix{}) || OverlapsPrivate(netip.Prefix{}) || WithinPrivate(netip.Prefix{}) {
		t.Fatal("invalid prefix must return false for prefix predicates")
	}
}

// Invariant 4: Transition-address equivalence across ALL encodings:
// v4-mapped, v4-compat, SIIT, NAT64 wk+local, 6to4, Teredo (server & client), ISATAP, inet_aton.
func TestFormalTransitionAddressEquivalence(t *testing.T) {
	addrs := []string{
		// Cloud metadata (all 5 IPv4 endpoints)
		"169.254.169.254", "169.254.0.23", "169.254.170.2", "192.0.0.192", "100.100.100.200",
		// thisNetwork 0.0.0.0/8
		"0.0.0.0", "0.0.0.1", "0.0.0.2", "0.1.2.3", "0.255.255.255",
		// RFC1918, CGNAT, loopback, link-local, multicast, reserved
		"10.0.0.0", "10.0.0.1", "10.255.255.255",
		"100.64.0.0", "100.64.0.1", "100.127.255.255",
		"127.0.0.0", "127.0.0.1", "127.255.255.255",
		"169.254.0.1", "169.254.169.253", "169.254.169.255",
		"172.16.0.0", "172.16.0.1", "172.31.255.255",
		"192.168.0.1", "192.168.255.255",
		"224.0.0.1", "239.255.255.255", "240.0.0.1", "255.255.255.255",
		// Public boundary neighbors
		"1.0.0.0", "1.1.1.1", "8.0.0.0", "8.8.8.8", "9.255.255.255", "11.0.0.0",
		"100.63.255.255", "100.128.0.0", "126.255.255.255", "128.0.0.0",
		"169.253.255.255", "169.255.0.0", "172.15.255.255", "172.32.0.0",
		"192.0.0.191", "192.0.0.193", "192.167.255.255", "192.169.0.0",
		"203.0.113.9", "223.255.255.255",
	}

	for _, raw := range addrs {
		v4 := netip.MustParseAddr(raw)
		b := v4.As4()
		inv := [4]byte{^b[0], ^b[1], ^b[2], ^b[3]}
		wantMeta := IsMetadata(v4)
		wantPriv := IsPrivate(v4)
		wantLoop := IsLoopbackAddr(v4)
		wantForb := ForbiddenAddr(v4)

		if wantMeta && !wantPriv {
			t.Fatalf("IsMetadata(%s) = true but IsPrivate = false", v4)
		}

		// Exact-equivalence IPv6 transition encodings.
		exactEncodings := []struct {
			name string
			addr netip.Addr
		}{
			{"v4-mapped", netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, b[0], b[1], b[2], b[3]})},
			{"siit", netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 0, 0, b[0], b[1], b[2], b[3]})},
			{"nat64-wk", netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 0, 0, 0, 0, 0, 0, 0, b[0], b[1], b[2], b[3]})},
			{"nat64-local-96", netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, 0, 0, 0, 0, 0, b[0], b[1], b[2], b[3]})},
			{"6to4", netip.AddrFrom16([16]byte{0x20, 0x02, b[0], b[1], b[2], b[3], 0, 0, 0, 0, 0, 0, 0, 0, 0, 1})},
			{"teredo-server", netip.AddrFrom16([16]byte{0x20, 0x01, 0, 0, b[0], b[1], b[2], b[3], 0, 0, 0, 0, 0xf7, 0xf7, 0xf7, 0xf7})},
			{"teredo-client", netip.AddrFrom16([16]byte{0x20, 0x01, 0, 0, 8, 8, 8, 8, 0, 0, 0, 0, inv[0], inv[1], inv[2], inv[3]})},
			{"isatap-unspec-local", netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x5e, 0xfe, b[0], b[1], b[2], b[3]})},
			{"isatap-unspec-global", netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0x02, 0, 0x5e, 0xfe, b[0], b[1], b[2], b[3]})},
		}
		if raw != "0.0.0.0" && raw != "0.0.0.1" {
			exactEncodings = append(exactEncodings, struct {
				name string
				addr netip.Addr
			}{"v4-compat", netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, b[0], b[1], b[2], b[3]})})
		}

		for _, enc := range exactEncodings {
			if got := IsMetadata(enc.addr); got != wantMeta {
				t.Errorf("%s(%s)=%s: IsMetadata=%v, want %v", enc.name, v4, enc.addr, got, wantMeta)
			}
			if got := IsPrivate(enc.addr); got != wantPriv {
				t.Errorf("%s(%s)=%s: IsPrivate=%v, want %v", enc.name, v4, enc.addr, got, wantPriv)
			}
			if got := IsLoopbackAddr(enc.addr); got != wantLoop {
				t.Errorf("%s(%s)=%s: IsLoopbackAddr=%v, want %v", enc.name, v4, enc.addr, got, wantLoop)
			}
			if got := ForbiddenAddr(enc.addr); got != wantForb {
				t.Errorf("%s(%s)=%s: ForbiddenAddr=%v, want %v", enc.name, v4, enc.addr, got, wantForb)
			}
			// Host-level equivalence (with brackets and zone stripping).
			bracketed := "[" + enc.addr.String() + "]"
			if got := ForbiddenHost(bracketed); got != wantForb {
				t.Errorf("%s(%s): ForbiddenHost(%q)=%v, want %v", enc.name, v4, bracketed, got, wantForb)
			}
			if got := IsPrivateHost(bracketed); got != (wantPriv || wantLoop) {
				t.Errorf("%s(%s): IsPrivateHost(%q)=%v, want %v", enc.name, v4, bracketed, got, wantPriv || wantLoop)
			}
			if got := IsLoopbackHost(bracketed); got != wantLoop {
				t.Errorf("%s(%s): IsLoopbackHost(%q)=%v, want %v", enc.name, v4, bracketed, got, wantLoop)
			}
		}

		// Link-local ISATAP (outer fe80::/10 is link-local, so IsPrivate & ForbiddenAddr are always true;
		// IsMetadata & IsLoopbackAddr match the embedded IPv4 exactly).
		for _, enc := range []struct {
			name string
			addr netip.Addr
		}{
			{"isatap-ll-local", netip.AddrFrom16([16]byte{0xfe, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0x5e, 0xfe, b[0], b[1], b[2], b[3]})},
			{"isatap-ll-global", netip.AddrFrom16([16]byte{0xfe, 0x80, 0, 0, 0, 0, 0, 0, 0x02, 0, 0x5e, 0xfe, b[0], b[1], b[2], b[3]})},
		} {
			if got := IsMetadata(enc.addr); got != wantMeta {
				t.Errorf("%s(%s)=%s: IsMetadata=%v, want %v", enc.name, v4, enc.addr, got, wantMeta)
			}
			if got := IsLoopbackAddr(enc.addr); got != wantLoop {
				t.Errorf("%s(%s)=%s: IsLoopbackAddr=%v, want %v", enc.name, v4, enc.addr, got, wantLoop)
			}
			if !IsPrivate(enc.addr) || !ForbiddenAddr(enc.addr) {
				t.Errorf("%s(%s)=%s: link-local ISATAP must be private and forbidden", enc.name, v4, enc.addr)
			}
		}

		// Local NAT64 /48, /56, /64 layouts (fail-closed: any forbidden/metadata/private/loopback v4 stays blocked,
		// including 0.x.y.z in non-/96 layouts).
		localLayouts := []struct {
			name string
			addr netip.Addr
			// skipSuffixCollision is true when the address is bit-for-bit identical to a public /96 address.
			skip bool
		}{
			{"nat64-local-48-zero", netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, b[0], b[1], 0, b[2], b[3], 0, 0, 0, 0, 0}), false},
			{"nat64-local-48-suf", netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, b[0], b[1], 0, b[2], b[3], 0, 8, 8, 8, 8}), b == [4]byte{0, 0, 0, 0}},
			{"nat64-local-56-zero", netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, b[0], 0, b[1], b[2], b[3], 0, 0, 0, 0}), false},
			{"nat64-local-56-suf", netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, b[0], 0, b[1], b[2], b[3], 8, 8, 8, 8}), b == [4]byte{0, 0, 0, 0}},
			{"nat64-local-64-zero", netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, 0, 0, b[0], b[1], b[2], b[3], 0, 0, 0}), b[0] == 0 && b[1] == 0 && b[2] == 0 && b[3] != 0},
			{"nat64-local-64-suf", netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, 0, 0, b[0], b[1], b[2], b[3], 0, 8, 8}), b[0] == 0 && b[1] == 0 && b[2] == 0},
		}
		for _, enc := range localLayouts {
			if enc.skip {
				continue
			}
			if wantMeta && !IsMetadata(enc.addr) {
				t.Errorf("%s(%s)=%s: IsMetadata=false, want true", enc.name, v4, enc.addr)
			}
			if wantPriv && !IsPrivate(enc.addr) {
				t.Errorf("%s(%s)=%s: IsPrivate=false, want true", enc.name, v4, enc.addr)
			}
			if wantLoop && !IsLoopbackAddr(enc.addr) {
				t.Errorf("%s(%s)=%s: IsLoopbackAddr=false, want true", enc.name, v4, enc.addr)
			}
			if wantForb && !ForbiddenAddr(enc.addr) {
				t.Errorf("%s(%s)=%s: ForbiddenAddr=false, want true", enc.name, v4, enc.addr)
			}
		}

		// inet_aton legacy spellings (decimal, hex, octal, 2-part, 3-part, mixed).
		n := binary.BigEndian.Uint32(b[:])
		spellings := []string{
			v4.String(),
			fmt.Sprintf("%d", n),
			fmt.Sprintf("0x%x", n),
			fmt.Sprintf("0X%X.", n),
			fmt.Sprintf("0%o", n),
			fmt.Sprintf("0x%x.0x%x.0x%x.0x%x", b[0], b[1], b[2], b[3]),
			fmt.Sprintf("0%o.0%o.0%o.0%o", b[0], b[1], b[2], b[3]),
			fmt.Sprintf("%d.0x%x.0%o.%d", b[0], b[1], b[2], b[3]),
			fmt.Sprintf("%d.%d.%d", b[0], b[1], uint32(b[2])<<8|uint32(b[3])),
			fmt.Sprintf("%d.%d", b[0], uint32(b[1])<<16|uint32(b[2])<<8|uint32(b[3])),
			" " + v4.String() + ". ",
		}
		for _, s := range spellings {
			if got := ForbiddenHost(s); got != wantForb {
				t.Errorf("inet_aton %q (%s): ForbiddenHost=%v, want %v", s, v4, got, wantForb)
			}
			if got := IsPrivateHost(s); got != (wantPriv || wantLoop) {
				t.Errorf("inet_aton %q (%s): IsPrivateHost=%v, want %v", s, v4, got, wantPriv || wantLoop)
			}
			if got := IsLoopbackHost(s); got != wantLoop {
				t.Errorf("inet_aton %q (%s): IsLoopbackHost=%v, want %v", s, v4, got, wantLoop)
			}
		}
	}
}

// Invariant 5: NormalizeHost idempotence, IPv6 literal non-corruption, and metadata host + trailing dot + port.
func TestFormalNormalizeHostInvariants(t *testing.T) {
	corpus := []string{
		"", " ", ".", "..", ":", "::", "::1", "2001:db8::1", "fd00:ec2::254", "fd20:ce::254",
		"fe80::1", "fe80::1%eth0", "::ffff:169.254.169.254", "[::1]:443", "[2001:db8::1]:80",
		"[fd00:ec2::254]:80", "2001:0000:0808:0808::5601:5601", "64:ff9b::10.0.0.1",
		"github.com", "GitHub.COM.", "github.com:443", "github.com.:443", " GitHub.com.:80 ",
		"example.com:80:evil", "metadata:80:evil", "example.com:0", "example.com:65536",
		"example.com:abc", "example.com:", "example.com:-1", "example.com:+80", "example.com..:80",
		"*.example.com", "*.metadata.google.internal", "a..b", "-a.com", "a-.com", "a_b.example.com:8443",
		"127.0.0.1", "127.0.0.1:80", "169.254.169.254.:80",
		strings.Repeat("a", 63) + ".com", strings.Repeat("a", 64) + ".com",
		"例子.测试", "a.com:1", "a.com:65535",
	}
	for _, h := range corpus {
		n := NormalizeHost(h)
		if nn := NormalizeHost(n); nn != n {
			t.Errorf("IDEMPOTENCE VIOLATION: NormalizeHost(%q) = %q, NormalizeHost(%q) = %q", h, n, n, nn)
		}
		if n != "" {
			if n != strings.ToLower(n) || len(n) > 253 || strings.ContainsAny(n, ":*/ \t\r\n[]%") || strings.HasSuffix(n, ".") {
				t.Errorf("CANONICAL FORM VIOLATION: NormalizeHost(%q) = %q", h, n)
			}
		}
	}

	// IPv6 literals and malformed multi-colon / invalid-port inputs must never be corrupted into valid hostnames.
	mustBeEmpty := []string{
		"2001:db8::1", "fd00:ec2::254", "fd20:ce::254", "fe80::1", "fe80::1%eth0",
		"::1", "::", "::ffff:169.254.169.254", "::ffff:8.8.8.8", "64:ff9b::10.0.0.1",
		"2002:a9fe:a9fe::1", "2001:0000:0808:0808::5601:5601", "fe80::5efe:169.254.169.254",
		"[2001:db8::1]:443", "[fd00:ec2::254]:80", "[::1]:80",
		"example.com:80:evil", "metadata:80:evil", "a.com:443:1",
		"example.com:", "example.com:0", "example.com:65536", "example.com:abc",
		"example.com:+80", "example.com:-80", "example.com..:80", "metadata.google.internal..:80",
	}
	for _, h := range mustBeEmpty {
		if got := NormalizeHost(h); got != "" {
			t.Errorf("CORRUPTION VIOLATION: NormalizeHost(%q) = %q, want empty", h, got)
		}
	}

	// All metadata hosts (and subdomains, mixed case) with trailing dot + port must normalize cleanly and be blocked.
	wide := Policy{Rules: []Rule{
		{Domain: "*.com", Action: ActionAllow, Ports: []uint16{1, 80, 443, 8080, 65535}},
		{Domain: "*.internal", Action: ActionAllow, Ports: []uint16{1, 80, 443, 8080, 65535}},
		{Domain: "*.goog", Action: ActionAllow, Ports: []uint16{1, 80, 443, 8080, 65535}},
		{Domain: "metadata", Action: ActionAllow, Ports: []uint16{1, 80, 443, 8080, 65535}},
	}}
	at := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	for _, m := range metadataHosts {
		for _, variant := range []string{m, "sub." + m, strings.ToUpper(m), "Sub." + strings.ToUpper(m)} {
			wantNorm := strings.ToLower(variant)
			for _, port := range []uint16{1, 80, 443, 8080, 65535} {
				ps := strconv.Itoa(int(port))
				for _, spelled := range []string{
					variant + ".:" + ps,
					variant + ":" + ps,
					variant + ".",
					" " + variant + ".:" + ps + " ",
				} {
					if got := NormalizeHost(spelled); got != wantNorm {
						t.Errorf("NormalizeHost(%q) = %q, want %q", spelled, got, wantNorm)
					}
					if !IsMetadataHost(spelled) {
						t.Errorf("IsMetadataHost(%q) = false, want true", spelled)
					}
					if !ForbiddenHost(spelled) {
						t.Errorf("ForbiddenHost(%q) = false, want true", spelled)
					}
					if wide.DomainAllowed(spelled, port, at) || wide.DomainAllowed(spelled, 0, at) {
						t.Errorf("DomainAllowed(%q, %d) = true, want false", spelled, port)
					}
				}
			}
		}
	}
}

// Invariant 6: Policy deny-dominance (including IPv4 deny blocking transition IPv6 & IPv4-mapped CIDR deny)
// and absolute metadata immunity.
func TestFormalPolicyDenyDominanceAndMetadataImmunity(t *testing.T) {
	at := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)

	// 6a. Metadata immunity even under maximally permissive (unvalidated) allow policies.
	allMetaAddrs := []string{
		"169.254.169.254", "169.254.0.23", "169.254.170.2", "192.0.0.192", "100.100.100.200",
		"fd00:ec2::254", "fd20:ce::254", "fd00:ec2::254%eth0",
		"::ffff:169.254.169.254", "::ffff:192.0.0.192",
		"::169.254.169.254", "::192.0.0.192",
		"::ffff:0:169.254.169.254", "::ffff:0:192.0.0.192",
		"64:ff9b::169.254.169.254", "64:ff9b::192.0.0.192",
		"64:ff9b:1::169.254.169.254", "64:ff9b:1:a9fe:00a9:fe00:0808:0808",
		"64:ff9b:1:00a9:00fe:a9fe:0808:0808", "64:ff9b:1::00a9:fea9:fe08:0808",
		"2002:a9fe:a9fe::1", "2002:c000:00c0::1",
		"2001:0000:a9fe:a9fe::f7f7:f7f7", "2001:0000:0808:0808::5601:5601",
		"2001:0000:c000:00c0::f7f7:f7f7", "2001:0000:0808:0808::3fff:ff3f",
		"::5efe:169.254.169.254", "::200:5efe:192.0.0.192",
		"fe80::5efe:169.254.169.254", "fe80::200:5efe:192.0.0.192",
	}
	permissive := Policy{Rules: []Rule{
		{CIDR: netip.MustParsePrefix("0.0.0.0/0"), Action: ActionAllow, Ports: []uint16{80, 443}},
		{CIDR: netip.MustParsePrefix("::/0"), Action: ActionAllow, Ports: []uint16{80, 443}},
		{CIDR: netip.MustParsePrefix("::ffff:0:0/96"), Action: ActionAllow, Ports: []uint16{80, 443}},
		{Domain: "plat.internal", Action: ActionAllow, Ports: []uint16{80, 443}, Platform: true},
	}}
	for _, raw := range allMetaAddrs {
		addr := netip.MustParseAddr(raw)
		for _, viaDomain := range []bool{false, true} {
			if permissive.AddressAllowed(addr, 80, viaDomain, at) {
				t.Fatalf("METADATA IMMUNITY VIOLATION: AddressAllowed(%s, viaDomain=%v) = true", raw, viaDomain)
			}
		}
		if permissive.PlatformAddressAllowed("plat.internal", addr, 80, at) {
			t.Fatalf("METADATA IMMUNITY VIOLATION: PlatformAddressAllowed(%s) = true", raw)
		}
	}

	// 6b. IPv4 deny rules (including ::ffff:-mapped CIDRs and supernets) dominate allows across ALL transition encodings.
	v4Target := netip.MustParseAddr("198.51.100.7")
	b := v4Target.As4()
	inv := [4]byte{^b[0], ^b[1], ^b[2], ^b[3]}
	allReps := []netip.Addr{
		v4Target,
		netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, b[0], b[1], b[2], b[3]}),
		netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, b[0], b[1], b[2], b[3]}),
		netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 0, 0, b[0], b[1], b[2], b[3]}),
		netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 0, 0, 0, 0, 0, 0, 0, b[0], b[1], b[2], b[3]}),
		netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, 0, 0, 0, 0, 0, b[0], b[1], b[2], b[3]}),
		netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, b[0], b[1], 0, b[2], b[3], 0, 8, 8, 8, 8}),
		netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, b[0], 0, b[1], b[2], b[3], 8, 8, 8, 8}),
		netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, 0, 0, b[0], b[1], b[2], b[3], 8, 8, 8}),
		netip.AddrFrom16([16]byte{0x20, 0x02, b[0], b[1], b[2], b[3], 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}),
		netip.AddrFrom16([16]byte{0x20, 0x01, 0, 0, b[0], b[1], b[2], b[3], 0, 0, 0, 0, 0xf7, 0xf7, 0xf7, 0xf7}),
		netip.AddrFrom16([16]byte{0x20, 0x01, 0, 0, 8, 8, 8, 8, 0, 0, 0, 0, inv[0], inv[1], inv[2], inv[3]}),
		netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x5e, 0xfe, b[0], b[1], b[2], b[3]}),
		netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0x02, 0, 0x5e, 0xfe, b[0], b[1], b[2], b[3]}),
	}

	denyRules := []Rule{
		{CIDR: netip.MustParsePrefix("198.51.100.0/24"), Action: ActionDeny, Ports: []uint16{443}},
		{CIDR: netip.MustParsePrefix("::ffff:198.51.100.7/128"), Action: ActionDeny, Ports: []uint16{443}},
		{CIDR: netip.MustParsePrefix("::ffff:198.51.100.0/120"), Action: ActionDeny, Ports: []uint16{443}},
		{CIDR: netip.MustParsePrefix("::ffff:0:0/96"), Action: ActionDeny, Ports: []uint16{443}},
		{CIDR: netip.MustParsePrefix("::ffff:0:0/95"), Action: ActionDeny, Ports: []uint16{443}},
	}
	for _, deny := range denyRules {
		for _, rep := range allReps {
			explicitAllow := Rule{CIDR: netip.PrefixFrom(rep, rep.BitLen()), Action: ActionAllow, Ports: []uint16{443}}
			for _, order := range [][]Rule{{explicitAllow, deny}, {deny, explicitAllow}} {
				pol := Policy{Rules: order}
				for _, viaDomain := range []bool{false, true} {
					if pol.AddressAllowed(rep, 443, viaDomain, at) {
						t.Fatalf("DENY-DOMINANCE VIOLATION: deny=%s failed to block %s (viaDomain=%v)", deny.CIDR, rep, viaDomain)
					}
				}
			}
		}
		// Unrelated public IPv6 must remain allowed for all these deny rules.
		pol := Policy{Rules: []Rule{deny}}
		if !pol.AddressAllowed(netip.MustParseAddr("2001:db8::1"), 443, true, at) {
			t.Fatalf("deny=%s unexpectedly blocked unrelated IPv6 2001:db8::1", deny.CIDR)
		}
	}

	// 6c. PlatformAddressAllowed deny-dominance across transition encodings of denied private IPv4.
	privTarget := netip.MustParseAddr("10.66.1.1")
	pb := privTarget.As4()
	pinv := [4]byte{^pb[0], ^pb[1], ^pb[2], ^pb[3]}
	privReps := []netip.Addr{
		privTarget,
		netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, pb[0], pb[1], pb[2], pb[3]}),
		netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, pb[0], pb[1], pb[2], pb[3]}),
		netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 0, 0, pb[0], pb[1], pb[2], pb[3]}),
		netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 0, 0, 0, 0, 0, 0, 0, pb[0], pb[1], pb[2], pb[3]}),
		netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, 0, 0, 0, 0, 0, pb[0], pb[1], pb[2], pb[3]}),
		netip.AddrFrom16([16]byte{0x20, 0x02, pb[0], pb[1], pb[2], pb[3], 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}),
		netip.AddrFrom16([16]byte{0x20, 0x01, 0, 0, pb[0], pb[1], pb[2], pb[3], 0, 0, 0, 0, 0xf7, 0xf7, 0xf7, 0xf7}),
		netip.AddrFrom16([16]byte{0x20, 0x01, 0, 0, 8, 8, 8, 8, 0, 0, 0, 0, pinv[0], pinv[1], pinv[2], pinv[3]}),
		netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x5e, 0xfe, pb[0], pb[1], pb[2], pb[3]}),
	}
	for _, denyCIDR := range []string{"10.66.0.0/16", "::ffff:10.66.0.0/112", "::ffff:0:0/96", "::ffff:0:0/95"} {
		pol := Policy{Rules: []Rule{
			{Domain: "enroll.corp.test", Action: ActionAllow, Ports: []uint16{8443}, Platform: true},
			{CIDR: netip.MustParsePrefix(denyCIDR), Action: ActionDeny, Ports: []uint16{8443}},
		}}
		for _, rep := range privReps {
			if pol.PlatformAddressAllowed("enroll.corp.test", rep, 8443, at) {
				t.Fatalf("PLATFORM DENY-DOMINANCE VIOLATION: deny=%s failed to block %s", denyCIDR, rep)
			}
		}
	}

	// 6d. IPv4 / v4-mapped allow CIDR never allows outer IPv6 transition addresses (only v4 and ::ffff:v4).
	for _, allowCIDR := range []string{"10.20.0.0/16", "::ffff:10.20.0.0/112"} {
		pol := Policy{Rules: []Rule{
			{CIDR: netip.MustParsePrefix(allowCIDR), Action: ActionAllow, Ports: []uint16{22}},
		}}
		if !pol.AddressAllowed(netip.MustParseAddr("10.20.1.5"), 22, false, at) {
			t.Fatalf("allow=%s must allow 10.20.1.5", allowCIDR)
		}
		if !pol.AddressAllowed(netip.MustParseAddr("::ffff:10.20.1.5"), 22, false, at) {
			t.Fatalf("allow=%s must allow ::ffff:10.20.1.5", allowCIDR)
		}
		for _, trans := range []string{
			"64:ff9b::10.20.1.5", "64:ff9b:1::10.20.1.5", "::10.20.1.5",
			"::ffff:0:10.20.1.5", "2002:0a14:0105::1", "2001:0000:0a14:0105::f7f7:f7f7",
			"::5efe:10.20.1.5",
		} {
			if pol.AddressAllowed(netip.MustParseAddr(trans), 22, false, at) {
				t.Fatalf("ALLOW-LEAK VIOLATION: IPv4 allow %s must not allow transition IPv6 %s", allowCIDR, trans)
			}
		}
	}

	// 6e. Monotone tightening: adding any active deny rule never loosens a decision,
	// and port-scoped deny only affects its configured ports (not other ports).
	basePol := Policy{Rules: []Rule{
		{CIDR: netip.MustParsePrefix("10.20.0.0/16"), Action: ActionAllow, Ports: []uint16{80, 443}},
		{Domain: "enroll.corp.test", Action: ActionAllow, Ports: []uint16{8443}, Platform: true},
	}}
	extraDenies := []Rule{
		{CIDR: netip.MustParsePrefix("10.20.1.0/24"), Action: ActionDeny, Ports: []uint16{80}},
		{CIDR: netip.MustParsePrefix("::ffff:10.20.1.5/128"), Action: ActionDeny, Ports: []uint16{443}},
		{CIDR: netip.MustParsePrefix("198.51.100.0/24"), Action: ActionDeny, Ports: []uint16{443}},
	}
	probeAddrs := []netip.Addr{
		netip.MustParseAddr("10.20.1.5"),
		netip.MustParseAddr("::ffff:10.20.1.5"),
		netip.MustParseAddr("10.20.2.5"),
		netip.MustParseAddr("198.51.100.7"),
		netip.MustParseAddr("64:ff9b::198.51.100.7"),
		netip.MustParseAddr("2001:0000:c633:6407::f7f7:f7f7"),
		netip.MustParseAddr("8.8.8.8"),
	}
	tighter := Policy{Rules: append(slices.Clone(basePol.Rules), extraDenies...)}
	for _, a := range probeAddrs {
		for _, port := range []uint16{80, 443, 8443} {
			for _, viaDomain := range []bool{false, true} {
				if tighter.AddressAllowed(a, port, viaDomain, at) && !basePol.AddressAllowed(a, port, viaDomain, at) {
					t.Fatalf("MONOTONICITY VIOLATION: adding deny loosened AddressAllowed(%s, %d, %v)", a, port, viaDomain)
				}
			}
			if tighter.PlatformAddressAllowed("enroll.corp.test", a, port, at) && !basePol.PlatformAddressAllowed("enroll.corp.test", a, port, at) {
				t.Fatalf("MONOTONICITY VIOLATION: adding deny loosened PlatformAddressAllowed(%s, %d)", a, port)
			}
		}
	}
	// Port scoping: denying 198.51.100.0/24 on 443 must not deny port 80.
	if !tighter.AddressAllowed(netip.MustParseAddr("64:ff9b::198.51.100.7"), 80, true, at) {
		t.Fatal("port-443 deny unexpectedly blocked port 80 on NAT64 address")
	}
	if tighter.AddressAllowed(netip.MustParseAddr("64:ff9b::198.51.100.7"), 443, true, at) {
		t.Fatal("port-443 deny failed to block port 443 on NAT64 address")
	}
	// Expired deny must not block.
	expiredDeny := Policy{Rules: []Rule{
		{CIDR: netip.MustParsePrefix("::ffff:8.8.8.8/128"), Action: ActionDeny, Ports: []uint16{443}, ExpiresAt: at.Add(-time.Second)},
	}}
	if !expiredDeny.AddressAllowed(netip.MustParseAddr("8.8.8.8"), 443, true, at) {
		t.Fatal("expired deny rule must not block")
	}
}
