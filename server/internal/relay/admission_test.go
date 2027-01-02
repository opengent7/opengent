package relay

import (
	"encoding/binary"
	"math/rand/v2"
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestAdmissionCIDR(t *testing.T) {
	a := newAdmission([]netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}, 100, 100, 100, 100)
	now := time.Now()
	if _, r := a.admit(netip.MustParseAddr("198.51.100.1"), now); r != resultCIDRDenied {
		t.Fatalf("outside allow_cidrs: %q", r)
	}
	if _, r := a.admit(netip.Addr{}, now); r != resultCIDRDenied {
		t.Fatalf("unknown source: %q", r)
	}
	release, r := a.admit(netip.MustParseAddr("203.0.113.9"), now)
	if r != "" {
		t.Fatalf("inside allow_cidrs: %q", r)
	}
	release()
	release()
	if a.total != 0 {
		t.Fatalf("total %d", a.total)
	}
}

func TestAdmissionPerIPRate(t *testing.T) {
	a := newAdmission(nil, 10, 3, 100, 100)
	ip := netip.MustParseAddr("198.51.100.1")
	now := time.Now()
	for i := range 3 {
		release, r := a.admit(ip, now)
		if r != "" {
			t.Fatalf("burst %d: %q", i, r)
		}
		release()
	}
	if _, r := a.admit(ip, now); r != resultRateLimited {
		t.Fatalf("over burst: %q", r)
	}
	if release, r := a.admit(netip.MustParseAddr("198.51.100.2"), now); r != "" {
		t.Fatalf("other source: %q", r)
	} else {
		release()
	}
	if release, r := a.admit(ip, now.Add(110*time.Millisecond)); r != "" {
		t.Fatalf("after refill: %q", r)
	} else {
		release()
	}
}

func TestAdmissionConcurrency(t *testing.T) {
	a := newAdmission(nil, 1000, 1000, 2, 3)
	now := time.Now()
	ip1, ip2 := netip.MustParseAddr("198.51.100.1"), netip.MustParseAddr("198.51.100.2")
	r1, _ := a.admit(ip1, now)
	_, _ = a.admit(ip1, now)
	if _, r := a.admit(ip1, now); r != resultRateLimited {
		t.Fatalf("per-IP concurrent: %q", r)
	}
	_, _ = a.admit(ip2, now)
	if _, r := a.admit(ip2, now); r != resultRateLimited {
		t.Fatalf("global concurrent: %q", r)
	}
	r1()
	if release, r := a.admit(ip2, now); r != "" {
		t.Fatalf("after release: %q", r)
	} else {
		release()
	}
}

func TestAdmissionIPv6GroupsBy64AndSweeps(t *testing.T) {
	a := newAdmission(nil, 1000, 1000, 1, 100)
	now := time.Now()
	release, r := a.admit(netip.MustParseAddr("2001:db8:1:2::1"), now)
	if r != "" {
		t.Fatal(r)
	}
	if _, r := a.admit(netip.MustParseAddr("2001:db8:1:2::ffff"), now); r != resultRateLimited {
		t.Fatalf("same /64 must share the per-IP limit: %q", r)
	}
	if rel, r := a.admit(netip.MustParseAddr("2001:db8:1:3::1"), now); r != "" {
		t.Fatalf("another /64: %q", r)
	} else {
		rel()
	}
	if sourceKey(netip.MustParseAddr("::ffff:198.51.100.1")) != netip.MustParseAddr("198.51.100.1") {
		t.Fatal("IPv4-mapped addresses must count as IPv4")
	}
	a.sweep(now.Add(2 * sourceIdle))
	if len(a.sources) != 1 {
		t.Fatalf("sweep must keep sources with active connections only: %d", len(a.sources))
	}
	release()
	a.sweep(now.Add(2 * sourceIdle))
	if len(a.sources) != 0 {
		t.Fatalf("idle sources must be swept: %d", len(a.sources))
	}
}

func linearPrefixContains(prefixes []netip.Prefix, ip netip.Addr) bool {
	for _, p := range prefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

type fakeTCPAddr string

func (a fakeTCPAddr) Network() string { return "tcp" }
func (a fakeTCPAddr) String() string  { return string(a) }

type fakeRemoteConn struct {
	net.Conn
	remote net.Addr
}

func (c fakeRemoteConn) RemoteAddr() net.Addr { return c.remote }

func TestPrefixSetEdgeCaseMatrix(t *testing.T) {
	probes := []netip.Addr{
		{},
		netip.MustParseAddr("0.0.0.0"),
		netip.MustParseAddr("0.0.0.1"),
		netip.MustParseAddr("10.0.0.0"),
		netip.MustParseAddr("10.0.0.1"),
		netip.MustParseAddr("10.0.1.255"),
		netip.MustParseAddr("10.0.2.0"),
		netip.MustParseAddr("10.1.2.3"),
		netip.MustParseAddr("127.0.0.1"),
		netip.MustParseAddr("128.0.0.0"),
		netip.MustParseAddr("198.51.100.1"),
		netip.MustParseAddr("203.0.113.0"),
		netip.MustParseAddr("203.0.113.9"),
		netip.MustParseAddr("203.0.113.255"),
		netip.MustParseAddr("255.255.255.254"),
		netip.MustParseAddr("255.255.255.255"),
		netip.MustParseAddr("::"),
		netip.MustParseAddr("::1"),
		netip.MustParseAddr("::ffff:0.0.0.0"),
		netip.MustParseAddr("::ffff:203.0.113.9"),
		netip.MustParseAddr("::ffff:198.51.100.1"),
		netip.MustParseAddr("::ffff:255.255.255.255"),
		netip.MustParseAddr("2001:db8::"),
		netip.MustParseAddr("2001:db8::1"),
		netip.MustParseAddr("2001:db8:0:0:ffff:ffff:ffff:ffff"),
		netip.MustParseAddr("2001:db8:0:1::"),
		netip.MustParseAddr("2001:db8:0:1::1"),
		netip.MustParseAddr("2001:db8:0:1:8000::"),
		netip.MustParseAddr("7fff:ffff:ffff:ffff:ffff:ffff:ffff:ffff"),
		netip.MustParseAddr("8000::"),
		netip.MustParseAddr("fe80::1"),
		netip.MustParseAddr("fe80::1%eth0"),
		netip.MustParseAddr("ffff:ffff:ffff:ffff:ffff:ffff:ffff:fffe"),
		netip.MustParseAddr("ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff"),
	}

	large10k, _, _, _, _ := buildBenchAllowPrefixes(10000)
	largeProbes := append([]netip.Addr(nil), probes...)
	for _, idx := range []int{0, 1, 2499, 4999, 5000, 7500, 9999} {
		largeProbes = append(largeProbes, large10k[idx].Addr())
	}

	cases := []struct {
		name     string
		prefixes []netip.Prefix
		addrs    []netip.Addr
	}{
		{name: "nil_set", prefixes: nil, addrs: probes},
		{name: "empty_set", prefixes: []netip.Prefix{}, addrs: probes},
		{name: "invalid_only", prefixes: []netip.Prefix{{}, {}}, addrs: probes},
		{name: "single_v4_0", prefixes: []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}, addrs: probes},
		{name: "single_v6_0", prefixes: []netip.Prefix{netip.MustParsePrefix("::/0")}, addrs: probes},
		{name: "both_0", prefixes: []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0"), netip.MustParsePrefix("::/0")}, addrs: probes},
		{name: "single_v4_32", prefixes: []netip.Prefix{netip.MustParsePrefix("203.0.113.9/32")}, addrs: probes},
		{name: "single_v6_128", prefixes: []netip.Prefix{netip.MustParsePrefix("2001:db8::1/128")}, addrs: probes},
		{name: "extreme_endpoints", prefixes: []netip.Prefix{
			netip.MustParsePrefix("0.0.0.0/32"),
			netip.MustParsePrefix("255.255.255.255/32"),
			netip.MustParsePrefix("::/128"),
			netip.MustParsePrefix("ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff/128"),
		}, addrs: probes},
		{name: "v6_64_bit_boundaries", prefixes: []netip.Prefix{
			netip.MustParsePrefix("2001:db8::/63"),
			netip.MustParsePrefix("2001:db8:0:1:8000::/65"),
			netip.MustParsePrefix("8000::/1"),
			netip.MustParsePrefix("fe80::/10"),
		}, addrs: probes},
		{name: "non_canonical_unmasked", prefixes: []netip.Prefix{
			netip.MustParsePrefix("203.0.113.99/24"),
			netip.MustParsePrefix("2001:db8::abcd/32"),
		}, addrs: probes},
		{name: "overlap_supernet_then_subnet", prefixes: []netip.Prefix{
			netip.MustParsePrefix("10.0.0.0/8"),
			netip.MustParsePrefix("10.0.0.0/16"),
			netip.MustParsePrefix("10.0.1.0/24"),
			netip.MustParsePrefix("10.1.2.3/32"),
			netip.MustParsePrefix("2001:db8::/32"),
			netip.MustParsePrefix("2001:db8::/64"),
			netip.MustParsePrefix("2001:db8::1/128"),
		}, addrs: probes},
		{name: "overlap_subnet_then_supernet", prefixes: []netip.Prefix{
			netip.MustParsePrefix("10.1.2.3/32"),
			netip.MustParsePrefix("10.0.1.0/24"),
			netip.MustParsePrefix("10.0.0.0/16"),
			netip.MustParsePrefix("10.0.0.0/8"),
			netip.MustParsePrefix("2001:db8::1/128"),
			netip.MustParsePrefix("2001:db8::/64"),
			netip.MustParsePrefix("2001:db8::/32"),
		}, addrs: probes},
		{name: "sibling_promotion_to_parent", prefixes: []netip.Prefix{
			netip.MustParsePrefix("10.0.0.0/24"),
			netip.MustParsePrefix("10.0.1.0/24"),
			netip.MustParsePrefix("10.0.0.0/23"),
			netip.MustParsePrefix("2001:db8:0:0::/64"),
			netip.MustParsePrefix("2001:db8:0:1::/64"),
			netip.MustParsePrefix("2001:db8::/63"),
		}, addrs: probes},
		{name: "duplicates_and_mixed_invalid", prefixes: []netip.Prefix{
			{},
			netip.MustParsePrefix("203.0.113.0/24"),
			netip.MustParsePrefix("203.0.113.0/24"),
			netip.MustParsePrefix("203.0.113.7/24"),
			{},
		}, addrs: probes},
		{name: "ipv4_mapped_ipv6_prefixes", prefixes: []netip.Prefix{
			netip.MustParsePrefix("203.0.113.0/24"),
			netip.MustParsePrefix("::ffff:198.51.100.0/120"),
		}, addrs: probes},
		{name: "ipv4_mapped_96", prefixes: []netip.Prefix{
			netip.MustParsePrefix("::ffff:0:0/96"),
		}, addrs: probes},
		{name: "zero_prefix_inserted_last", prefixes: []netip.Prefix{
			netip.MustParsePrefix("10.0.0.0/8"),
			netip.MustParsePrefix("203.0.113.0/24"),
			netip.MustParsePrefix("0.0.0.0/0"),
			netip.MustParsePrefix("2001:db8::/32"),
			netip.MustParsePrefix("::/0"),
		}, addrs: probes},
		{name: "ten_thousand_prefixes", prefixes: large10k, addrs: largeProbes},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ps := compilePrefixSet(tc.prefixes)
			for _, addr := range tc.addrs {
				want := linearPrefixContains(tc.prefixes, addr)
				got := ps.contains(addr)
				if got != want {
					t.Fatalf("contains(%v) = %v, want %v", addr, got, want)
				}
			}
		})
	}

	t.Run("admission_invalid_only_denies_all", func(t *testing.T) {
		a := newAdmission([]netip.Prefix{{}}, 100, 100, 100, 100)
		now := time.Now()
		for _, ip := range []netip.Addr{
			netip.MustParseAddr("203.0.113.9"),
			netip.MustParseAddr("2001:db8::1"),
			{},
		} {
			if _, reason := a.admit(ip, now); reason != resultCIDRDenied {
				t.Fatalf("admit(%v) = %q, want %q", ip, reason, resultCIDRDenied)
			}
		}
	})

	t.Run("remoteIP_unmaps_v4_in_v6_before_admit", func(t *testing.T) {
		a := newAdmission([]netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}, 100, 100, 100, 100)
		ip := remoteIP(fakeRemoteConn{remote: fakeTCPAddr("[::ffff:203.0.113.9]:44321")})
		if ip != netip.MustParseAddr("203.0.113.9") {
			t.Fatalf("remoteIP unmapped = %v, want 203.0.113.9", ip)
		}
		rel, reason := a.admit(ip, time.Now())
		if reason != "" {
			t.Fatalf("admit(unmapped v4-in-v6) = %q, want allow", reason)
		}
		rel()
	})
}

func TestPrefixSetDifferentialParity(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x10a7cafe, 0x5eed2026)) //nolint:gosec // deterministic PRNG for reproducible differential parity testing
	const trials = 1500

	randV4 := func() netip.Addr {
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], rng.Uint32())
		return netip.AddrFrom4(b)
	}
	randV6 := func() netip.Addr {
		var b [16]byte
		binary.BigEndian.PutUint64(b[:8], rng.Uint64())
		binary.BigEndian.PutUint64(b[8:], rng.Uint64())
		return netip.AddrFrom16(b)
	}
	randMapped := func() netip.Addr {
		v4 := randV4().As4()
		var b [16]byte
		b[10], b[11] = 0xff, 0xff
		copy(b[12:], v4[:])
		return netip.AddrFrom16(b)
	}

	sizes := []int{0, 1, 2, 3, 5, 12, 32, 80, 200}
	completedTrials := 0
	for trial := range trials {
		n := sizes[trial%len(sizes)]
		prefixes := make([]netip.Prefix, 0, n)
		for range n {
			switch rng.IntN(10) {
			case 0:
				if rng.IntN(5) == 0 {
					prefixes = append(prefixes, netip.Prefix{})
					continue
				}
				bits := 96 + rng.IntN(33)
				prefixes = append(prefixes, netip.PrefixFrom(randMapped(), bits))
			case 1, 2, 3, 4:
				bits := rng.IntN(33)
				if rng.IntN(8) == 0 {
					bits = 32
				}
				p := netip.PrefixFrom(randV4(), bits)
				if rng.IntN(2) == 0 {
					p = p.Masked()
				}
				prefixes = append(prefixes, p)
			default:
				bits := rng.IntN(129)
				switch rng.IntN(10) {
				case 0:
					bits = 0
				case 1:
					bits = 64
				case 2:
					bits = 128
				}
				p := netip.PrefixFrom(randV6(), bits)
				if rng.IntN(2) == 0 {
					p = p.Masked()
				}
				prefixes = append(prefixes, p)
			}
		}

		ps := compilePrefixSet(prefixes)

		var queries []netip.Addr
		queries = append(queries, netip.Addr{}, netip.MustParseAddr("fe80::1%eth0"))
		for range min(len(prefixes), 8) {
			p := prefixes[rng.IntN(len(prefixes))]
			if !p.IsValid() {
				continue
			}
			queries = append(queries, p.Addr())
			if p.Addr().Is4() {
				b := p.Addr().As4()
				b[3] ^= 1
				queries = append(queries, netip.AddrFrom4(b))
				if p.Bits() > 0 && p.Bits() <= 32 {
					b2 := p.Addr().As4()
					bit := p.Bits() - 1
					b2[bit/8] ^= 1 << (7 - bit%8)
					queries = append(queries, netip.AddrFrom4(b2))
				}
			} else {
				b := p.Addr().As16()
				b[15] ^= 1
				queries = append(queries, netip.AddrFrom16(b))
				if p.Bits() > 0 && p.Bits() <= 128 {
					b2 := p.Addr().As16()
					bit := p.Bits() - 1
					b2[bit/8] ^= 1 << (7 - bit%8)
					queries = append(queries, netip.AddrFrom16(b2))
				}
			}
		}
		for range 8 {
			queries = append(queries, randV4(), randV6(), randMapped())
		}

		for _, q := range queries {
			want := linearPrefixContains(prefixes, q)
			got := ps.contains(q)
			if got != want {
				t.Fatalf("trial %d (N=%d): addr=%v got=%v want=%v prefixes=%v",
					trial, len(prefixes), q, got, want, prefixes[:min(len(prefixes), 10)])
			}
		}
		completedTrials++
	}

	if completedTrials != trials {
		t.Fatalf("expected %d completed differential trials, ran %d", trials, completedTrials)
	}
}
