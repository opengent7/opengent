package relay

import (
	"fmt"
	"net/netip"
	"testing"
	"time"
)

func buildBenchAllowPrefixes(n int) (prefixes []netip.Prefix, firstIP, lastIP, missV4, missV6 netip.Addr) {
	prefixes = make([]netip.Prefix, 0, n)
	v4Count := n / 2
	if v4Count == 0 && n > 0 {
		v4Count = 1
	}
	v6Count := n - v4Count

	for i := range v4Count {
		b0 := byte(100 + (i>>16)&0x3f)
		b1 := byte((i >> 8) & 0xff)
		b2 := byte(i & 0xff)
		addr := netip.AddrFrom4([4]byte{b0, b1, b2, 0})
		prefixes = append(prefixes, netip.PrefixFrom(addr, 24))
	}
	for i := range v6Count {
		var raw [16]byte
		raw[0] = 0x20
		raw[1] = 0x01
		raw[2] = byte(0x0d + (i >> 24))
		raw[3] = byte((i >> 16) & 0xff)
		raw[4] = byte((i >> 8) & 0xff)
		raw[5] = byte(i & 0xff)
		addr := netip.AddrFrom16(raw)
		prefixes = append(prefixes, netip.PrefixFrom(addr, 48))
	}

	if len(prefixes) > 0 {
		firstIP = prefixes[0].Addr()
		last := prefixes[len(prefixes)-1]
		if last.Addr().Is4() {
			b := last.Addr().As4()
			b[3] = 42
			lastIP = netip.AddrFrom4(b)
		} else {
			b := last.Addr().As16()
			b[15] = 42
			lastIP = netip.AddrFrom16(b)
		}
	}
	missV4 = netip.MustParseAddr("198.51.100.77")
	missV6 = netip.MustParseAddr("2606:4700:4700::1111")
	return prefixes, firstIP, lastIP, missV4, missV6
}

func BenchmarkAdmissionCIDR(b *testing.B) {
	now := time.Unix(1_700_000_000, 0)
	for _, n := range []int{10, 500, 5000, 10000} {
		prefixes, firstIP, lastIP, missV4, missV6 := buildBenchAllowPrefixes(n)
		b.Run(fmt.Sprintf("N=%d", n), func(b *testing.B) {
			adm := newAdmission(prefixes, 1e9, 1e9, 1e6, 1e6)

			b.Run("MissIPv4", func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					if _, reason := adm.admit(missV4, now); reason != resultCIDRDenied {
						b.Fatalf("expected cidr_denied, got %q", reason)
					}
				}
			})

			b.Run("MissIPv6", func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					if _, reason := adm.admit(missV6, now); reason != resultCIDRDenied {
						b.Fatalf("expected cidr_denied, got %q", reason)
					}
				}
			})

			b.Run("HitFirst", func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					rel, reason := adm.admit(firstIP, now)
					if reason != "" {
						b.Fatalf("expected allow, got %q", reason)
					}
					rel()
				}
			})

			b.Run("HitLast", func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					rel, reason := adm.admit(lastIP, now)
					if reason != "" {
						b.Fatalf("expected allow, got %q", reason)
					}
					rel()
				}
			})
		})
	}
}
