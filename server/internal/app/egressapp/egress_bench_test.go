package egressapp

import (
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/opengent7/opengent/server/internal/egress"
)

func buildBench200Prefixes() []netip.Prefix {
	prefixes := make([]netip.Prefix, 200)
	for i := range 200 {
		b2 := byte(16 + (i / 16))
		b3 := byte((i % 16) * 16)
		prefixes[i] = netip.PrefixFrom(netip.AddrFrom4([4]byte{172, b2, b3, 1}), 28)
	}
	return prefixes
}

func buildBenchDNSQuery(tb testing.TB, host string, typ dnsmessage.Type) []byte {
	tb.Helper()
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 1, RecursionDesired: true})
	if err := b.StartQuestions(); err != nil {
		tb.Fatal(err)
	}
	if err := b.Question(dnsmessage.Question{
		Name:  dnsmessage.MustNewName(host),
		Type:  typ,
		Class: dnsmessage.ClassINET,
	}); err != nil {
		tb.Fatal(err)
	}
	out, err := b.Finish()
	if err != nil {
		tb.Fatal(err)
	}
	return out
}

func Benchmark10WH_EgressApp_AutoProxyIP_DNSAnswer(b *testing.B) {
	allowedClient := netip.AddrFrom4([4]byte{172, 28, 112, 7})
	unknownClient := netip.AddrFrom4([4]byte{198, 51, 100, 9})
	tbl, err := egress.NewTable(egress.PolicyFile{
		Instances: []egress.Client{{IP: allowedClient, InstanceID: "ins_1", Policy: "p"}},
		Policies: map[string]egress.Policy{
			"p": {Rules: []egress.Rule{{Domain: "github.com", Action: egress.ActionAllow}}},
		},
	})
	if err != nil {
		b.Fatal(err)
	}
	tables := &egress.Tables{}
	tables.Set(tbl)

	qAllowedA := buildBenchDNSQuery(b, "github.com.", dnsmessage.TypeA)
	qAllowedAAAA := buildBenchDNSQuery(b, "github.com.", dnsmessage.TypeAAAA)
	qDeniedA := buildBenchDNSQuery(b, "blocked.example.com.", dnsmessage.TypeA)
	fixedNow := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)

	b.Run("Unknown_REFUSED_RealInterfaceAddrs", func(b *testing.B) {
		cache := newInterfacePrefixCache(3 * time.Second)
		dns := &egress.DNSServer{
			Tables:     tables,
			ProxyIPFor: cache.lookup,
			TTL:        30,
			Report:     egress.LogReporter{Logger: slog.New(slog.DiscardHandler)},
			Now:        func() time.Time { return fixedNow },
			Logger:     slog.New(slog.DiscardHandler),
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := dns.Answer(unknownClient, qAllowedA); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("Allowed_AAAA_RealInterfaceAddrs", func(b *testing.B) {
		cache := newInterfacePrefixCache(3 * time.Second)
		dns := &egress.DNSServer{
			Tables:     tables,
			ProxyIPFor: cache.lookup,
			TTL:        30,
			Report:     egress.LogReporter{Logger: slog.New(slog.DiscardHandler)},
			Now:        func() time.Time { return fixedNow },
			Logger:     slog.New(slog.DiscardHandler),
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := dns.Answer(allowedClient, qAllowedAAAA); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("Denied_NXDOMAIN_RealInterfaceAddrs", func(b *testing.B) {
		cache := newInterfacePrefixCache(3 * time.Second)
		dns := &egress.DNSServer{
			Tables:     tables,
			ProxyIPFor: cache.lookup,
			TTL:        30,
			Report:     egress.LogReporter{Logger: slog.New(slog.DiscardHandler)},
			Now:        func() time.Time { return fixedNow },
			Logger:     slog.New(slog.DiscardHandler),
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := dns.Answer(allowedClient, qDeniedA); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("Allowed_A_200Bridges_LastSubnet", func(b *testing.B) {
		prefixes := buildBench200Prefixes()
		cache := newInterfacePrefixCache(3 * time.Second)
		cache.load = func() []netip.Prefix { return prefixes }
		dns := &egress.DNSServer{
			Tables:     tables,
			ProxyIPFor: cache.lookup,
			TTL:        30,
			Report:     egress.LogReporter{Logger: slog.New(slog.DiscardHandler)},
			Now:        func() time.Time { return fixedNow },
			Logger:     slog.New(slog.DiscardHandler),
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := dns.Answer(allowedClient, qAllowedA); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("PrefixCache_MissFlood_200Bridges", func(b *testing.B) {
		prefixes := buildBench200Prefixes()
		cache := newInterfacePrefixCache(3 * time.Second)
		cache.load = func() []netip.Prefix { return prefixes }
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_ = cache.lookup(unknownClient)
		}
	})
}
