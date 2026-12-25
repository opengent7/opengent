package policy

import (
	"fmt"
	"net/netip"
	"testing"
	"time"
)

var (
	benchBoolSink   bool
	benchStringSink string
)

func buildBenchPolicy(n int) Policy {
	rules := make([]Rule, 0, n)
	base := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for i := range n {
		switch i % 5 {
		case 0:
			rules = append(rules, Rule{
				Domain: fmt.Sprintf("svc-%04d.prod.example.net", i),
				Action: ActionAllow,
				Ports:  []uint16{80, 443},
			})
		case 1:
			rules = append(rules, Rule{
				Domain: fmt.Sprintf("*.team-%04d.corp.example.org", i),
				Action: ActionAllow,
			})
		case 2:
			if i%10 == 2 {
				rules = append(rules, Rule{
					Domain: fmt.Sprintf("blocked-%04d.team-%04d.corp.example.org", i, i-1),
					Action: ActionDeny,
				})
			} else {
				rules = append(rules, Rule{
					Domain:    fmt.Sprintf("temp-%04d.staging.example.io", i),
					Action:    ActionAllow,
					Ports:     []uint16{443, 8443},
					ExpiresAt: base.Add(time.Hour),
				})
			}
		case 3:
			b1 := byte(10 + (i/256)%10)
			b2 := byte(i % 256)
			rules = append(rules, Rule{
				CIDR:   netip.PrefixFrom(netip.AddrFrom4([4]byte{b1, b2, 0, 0}), 24),
				Action: ActionAllow,
				Ports:  []uint16{443, 5432},
			})
		case 4:
			if i%20 == 4 {
				rules = append(rules, Rule{
					CIDR:   netip.PrefixFrom(netip.AddrFrom16([16]byte{0x20, 0x01, 0x0d, 0xb8, byte(i >> 8), byte(i), 0, 0}), 48),
					Action: ActionDeny,
					Ports:  []uint16{80, 443},
				})
			} else {
				b2 := byte((i / 256) % 256)
				b3 := byte(i % 256)
				rules = append(rules, Rule{
					CIDR:   netip.PrefixFrom(netip.AddrFrom4([4]byte{198, 51, b2, b3}), 32),
					Action: ActionDeny,
					Ports:  []uint16{80, 443},
				})
			}
		}
	}
	if n >= 10 {
		rules[n-3] = Rule{Domain: "api.github.com", Action: ActionAllow, Ports: []uint16{443}}
		rules[n-2] = Rule{Domain: "*.githubusercontent.com", Action: ActionAllow}
		rules[n-1] = Rule{CIDR: netip.MustParsePrefix("10.200.0.0/16"), Action: ActionAllow, Ports: []uint16{443}}
	}
	return Policy{Rules: rules}
}

func BenchmarkDomainAllowed(b *testing.B) {
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for _, n := range []int{100, 500} {
		pol := buildBenchPolicy(n)
		m := pol.Compile()
		b.Run(fmt.Sprintf("Policy/rules=%d/exact_hit", n), func(b *testing.B) {
			b.ReportAllocs()
			var ok bool
			for b.Loop() {
				ok = pol.DomainAllowed("api.github.com", 443, at)
			}
			benchBoolSink = ok
		})
		b.Run(fmt.Sprintf("Policy/rules=%d/wildcard_hit", n), func(b *testing.B) {
			b.ReportAllocs()
			var ok bool
			for b.Loop() {
				ok = pol.DomainAllowed("raw.githubusercontent.com", 443, at)
			}
			benchBoolSink = ok
		})
		b.Run(fmt.Sprintf("Policy/rules=%d/miss", n), func(b *testing.B) {
			b.ReportAllocs()
			var ok bool
			for b.Loop() {
				ok = pol.DomainAllowed("unknown.sub.unmatched.example", 443, at)
			}
			benchBoolSink = ok
		})
		b.Run(fmt.Sprintf("Matcher/rules=%d/exact_hit", n), func(b *testing.B) {
			b.ReportAllocs()
			var ok bool
			for b.Loop() {
				ok = m.DomainAllowed("api.github.com", 443, at)
			}
			benchBoolSink = ok
		})
		b.Run(fmt.Sprintf("Matcher/rules=%d/wildcard_hit", n), func(b *testing.B) {
			b.ReportAllocs()
			var ok bool
			for b.Loop() {
				ok = m.DomainAllowed("raw.githubusercontent.com", 443, at)
			}
			benchBoolSink = ok
		})
		b.Run(fmt.Sprintf("Matcher/rules=%d/miss", n), func(b *testing.B) {
			b.ReportAllocs()
			var ok bool
			for b.Loop() {
				ok = m.DomainAllowed("unknown.sub.unmatched.example", 443, at)
			}
			benchBoolSink = ok
		})
	}
}

func BenchmarkAddressAllowed(b *testing.B) {
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	pubAddr := netip.MustParseAddr("140.82.112.3")
	privAllow := netip.MustParseAddr("10.200.1.5")
	deniedV4 := netip.MustParseAddr("198.51.0.9")
	nat64Pub := netip.MustParseAddr("64:ff9b::140.82.112.3")

	for _, n := range []int{100, 500} {
		pol := buildBenchPolicy(n)
		m := pol.Compile()
		b.Run(fmt.Sprintf("Policy/rules=%d/public_via_domain", n), func(b *testing.B) {
			b.ReportAllocs()
			var ok bool
			for b.Loop() {
				ok = pol.AddressAllowed(pubAddr, 443, true, at)
			}
			benchBoolSink = ok
		})
		b.Run(fmt.Sprintf("Policy/rules=%d/private_allow_hit", n), func(b *testing.B) {
			b.ReportAllocs()
			var ok bool
			for b.Loop() {
				ok = pol.AddressAllowed(privAllow, 443, false, at)
			}
			benchBoolSink = ok
		})
		b.Run(fmt.Sprintf("Policy/rules=%d/deny_hit", n), func(b *testing.B) {
			b.ReportAllocs()
			var ok bool
			for b.Loop() {
				ok = pol.AddressAllowed(deniedV4, 443, true, at)
			}
			benchBoolSink = ok
		})
		b.Run(fmt.Sprintf("Policy/rules=%d/nat64_v6", n), func(b *testing.B) {
			b.ReportAllocs()
			var ok bool
			for b.Loop() {
				ok = pol.AddressAllowed(nat64Pub, 443, true, at)
			}
			benchBoolSink = ok
		})
		b.Run(fmt.Sprintf("Matcher/rules=%d/public_via_domain", n), func(b *testing.B) {
			b.ReportAllocs()
			var ok bool
			for b.Loop() {
				ok = m.AddressAllowed(pubAddr, 443, true, at)
			}
			benchBoolSink = ok
		})
		b.Run(fmt.Sprintf("Matcher/rules=%d/private_allow_hit", n), func(b *testing.B) {
			b.ReportAllocs()
			var ok bool
			for b.Loop() {
				ok = m.AddressAllowed(privAllow, 443, false, at)
			}
			benchBoolSink = ok
		})
		b.Run(fmt.Sprintf("Matcher/rules=%d/deny_hit", n), func(b *testing.B) {
			b.ReportAllocs()
			var ok bool
			for b.Loop() {
				ok = m.AddressAllowed(deniedV4, 443, true, at)
			}
			benchBoolSink = ok
		})
		b.Run(fmt.Sprintf("Matcher/rules=%d/nat64_v6", n), func(b *testing.B) {
			b.ReportAllocs()
			var ok bool
			for b.Loop() {
				ok = m.AddressAllowed(nat64Pub, 443, true, at)
			}
			benchBoolSink = ok
		})
	}
}

func BenchmarkNormalizeHost(b *testing.B) {
	cases := []struct {
		name string
		host string
	}{
		{"lowercase", "raw.githubusercontent.com"},
		{"with_port_dot", "api.github.com.:443"},
		{"mixed_case", "Api.GitHub.COM."},
		{"invalid_ipv6", "[2001:db8::1]:443"},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var s string
			for b.Loop() {
				s = NormalizeHost(tc.host)
			}
			benchStringSink = s
		})
	}
}

func BenchmarkWithinPrivate(b *testing.B) {
	cases := []struct {
		name   string
		prefix netip.Prefix
	}{
		{"v4_private", netip.MustParsePrefix("10.20.0.0/16")},
		{"v4_public", netip.MustParsePrefix("140.82.112.0/24")},
		{"v4_metadata", netip.MustParsePrefix("192.0.0.192/32")},
		{"v4_mapped", netip.MustParsePrefix("::ffff:10.0.0.0/104")},
		{"v6_public", netip.MustParsePrefix("2001:db8::/32")},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var ok bool
			for b.Loop() {
				ok = WithinPrivate(tc.prefix)
			}
			benchBoolSink = ok
		})
	}
}

func BenchmarkForbiddenHost(b *testing.B) {
	cases := []struct {
		name string
		host string
	}{
		{"hostname_allowed", "api.openai.com"},
		{"ipv4_literal", "140.82.112.3"},
		{"legacy_ipv4_hex", "0xa9fea9fe"},
		{"legacy_ipv4_octal", "0251.0376.0251.0376"},
		{"ipv6_mapped", "[::ffff:169.254.169.254]"},
		{"idna_unicode", "例子.测试"},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var ok bool
			for b.Loop() {
				ok = ForbiddenHost(tc.host)
			}
			benchBoolSink = ok
		})
	}
}

func BenchmarkIsPrivateHost(b *testing.B) {
	cases := []struct {
		name string
		host string
	}{
		{"hostname_public", "api.anthropic.com"},
		{"ipv4_private", "10.0.0.5"},
		{"legacy_loopback", "0177.0.0.1"},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var ok bool
			for b.Loop() {
				ok = IsPrivateHost(tc.host)
			}
			benchBoolSink = ok
		})
	}
}

func BenchmarkParseLegacyIPv4(b *testing.B) {
	cases := []struct {
		name string
		host string
	}{
		{"hostname_reject", "api.openai.com"},
		{"decimal_4part", "169.254.169.254"},
		{"hex_1part", "0xa9fea9fe"},
		{"octal_4part", "0251.0376.0251.0376"},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var ok bool
			for b.Loop() {
				_, ok = parseLegacyIPv4(tc.host)
			}
			benchBoolSink = ok
		})
	}
}
