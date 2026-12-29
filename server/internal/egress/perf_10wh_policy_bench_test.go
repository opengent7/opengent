package egress

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

var (
	bench10WHDigestSink [32]byte
	bench10WHBoolSink   bool
)

func buildLargePolicy(n int) Policy {
	rules := make([]Rule, 0, n)
	for i := range n {
		switch i % 4 {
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
				Ports:  []uint16{443},
			})
		case 2:
			b1 := byte(10 + (i/256)%10)
			b2 := byte(i % 256)
			rules = append(rules, Rule{
				CIDR:   netip.PrefixFrom(netip.AddrFrom4([4]byte{b1, b2, 0, 0}), 24),
				Action: ActionAllow,
				Ports:  []uint16{443, 5432},
			})
		case 3:
			b2 := byte((i / 256) % 256)
			b3 := byte(i % 256)
			rules = append(rules, Rule{
				CIDR:   netip.PrefixFrom(netip.AddrFrom4([4]byte{198, 51, b2, b3}), 32),
				Action: ActionDeny,
				Ports:  []uint16{80, 443},
			})
		}
	}
	if n > 0 {
		rules[n-1] = Rule{
			Domain: "api.github.com",
			Action: ActionAllow,
			Ports:  []uint16{443},
		}
	}
	return Policy{Rules: rules}
}

func Benchmark10WH_CompileCachedRules_Stampede100_5000Rules(b *testing.B) {
	const concurrency = 100
	rules := buildProtoRules(5000)

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		te := NewTunnelEgress(TunnelEgressConfig{
			BlockPrivate: true,
			Logger:       slog.New(slog.DiscardHandler),
			Now:          func() time.Time { return now },
		})
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(concurrency)
		for range concurrency {
			go func() {
				defer wg.Done()
				<-start
				if _, err := te.compileCachedRules(rules); err != nil {
					b.Error(err)
				}
			}()
		}
		b.StartTimer()
		close(start)
		wg.Wait()
	}
}

func Benchmark10WH_DigestEgressRules(b *testing.B) {
	for _, n := range []int{10, 500, 5000} {
		rules := buildProtoRules(n)
		b.Run(fmt.Sprintf("rules=%d", n), func(b *testing.B) {
			b.ReportAllocs()
			var sum [32]byte
			b.ResetTimer()
			for range b.N {
				sum = digestEgressRules(rules)
			}
			bench10WHDigestSink = sum
		})
	}
}

func Benchmark10WH_FlowSweeper_10000Flows_OneExpiredRule(b *testing.B) {
	const nFlows = 10000
	base := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	var curNow atomic.Int64
	curNow.Store(base.UnixNano())
	nowFn := func() time.Time { return time.Unix(0, curNow.Load()).UTC() }

	pol := Policy{Rules: []Rule{
		{Domain: "api.github.com", Action: ActionAllow, Ports: []uint16{443}},
		{Domain: "temp.example.com", Action: ActionAllow, Ports: []uint16{443}, ExpiresAt: base.Add(10 * time.Second)},
	}}
	compiled := pol.Compile()
	p := &Proxy{
		Now:          nowFn,
		Logger:       slog.New(slog.DiscardHandler),
		Report:       discardReporter{},
		BlockPrivate: true,
	}
	client := Client{InstanceID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", Policy: "p"}
	fp := newFlowPolicy(client, compiled, base.Add(time.Hour))
	fp.active = make(map[*activeFlow]struct{}, nFlows)
	addr := netip.MustParseAddr("140.82.112.3")
	for range nFlows {
		fp.active[&activeFlow{
			proxy:     p,
			policy:    fp,
			host:      "api.github.com",
			addr:      addr,
			port:      443,
			viaDomain: true,
		}] = struct{}{}
	}
	p.sweeper.mu.Lock()
	p.sweeper.policies = map[*flowPolicy]int{fp: nFlows}
	p.sweeper.total = nFlows
	p.sweeper.mu.Unlock()

	b.Run("before_expiry_normal", func(b *testing.B) {
		curNow.Store(base.Add(5 * time.Second).UnixNano())
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			p.sweeper.sweep(p)
		}
	})

	b.Run("after_expiry_steady_state", func(b *testing.B) {
		curNow.Store(base.Add(20 * time.Second).UnixNano())
		p.sweeper.sweep(p)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			p.sweeper.sweep(p)
		}
	})
}

func Benchmark10WH_TunnelEgress_SetPolicy_RefreshAfterExpiredRule(b *testing.B) {
	const nFlows = 1000
	base := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	var curNow atomic.Int64
	curNow.Store(base.UnixNano())
	nowFn := func() time.Time { return time.Unix(0, curNow.Load()).UTC() }

	te := NewTunnelEgress(TunnelEgressConfig{
		BlockPrivate: true,
		Logger:       slog.New(slog.DiscardHandler),
		Now:          nowFn,
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
		},
		Dial: func(context.Context, string, string) (net.Conn, error) {
			return scriptConn{r: bytes.NewReader(nil)}, nil
		},
	})
	rules := buildProtoRules(5000)
	rules.Rules[1] = &tunnelv1.EgressRule{
		Domain:        "temp.example.com",
		Action:        ActionAllow,
		Ports:         []uint32{443},
		ExpiresAtUnix: base.Add(10 * time.Second).Unix(),
	}
	msg := &tunnelv1.EgressPolicy{
		Instances: []*tunnelv1.EgressInstance{{InstanceId: "ins_1", TenantId: "t1", ProjectId: "p1", Policy: "p"}},
		Policies:  map[string]*tunnelv1.EgressRules{"p": rules},
	}
	if err := te.SetPolicy("ins_1", msg); err != nil {
		b.Fatal(err)
	}
	te.mu.RLock()
	fp := te.policies["ins_1"]
	te.mu.RUnlock()
	fp.active = make(map[*activeFlow]struct{}, nFlows)
	addr := netip.MustParseAddr("140.82.112.3")
	for range nFlows {
		fp.active[&activeFlow{
			proxy:     te.proxy,
			policy:    fp,
			host:      "api.github.com",
			addr:      addr,
			port:      443,
			viaDomain: true,
		}] = struct{}{}
	}

	curNow.Store(base.Add(20 * time.Second).UnixNano())
	if err := te.SetPolicy("ins_1", msg); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if err := te.SetPolicy("ins_1", msg); err != nil {
			b.Fatal(err)
		}
	}
}

func Benchmark10WH_ProxyPolicyFor_5000Rules(b *testing.B) {
	pol := buildLargePolicy(5000)
	polAlt := buildLargePolicy(5000)
	polAlt.Rules[0].Domain = "alt-0000.prod.example.net"
	hello13 := tls13ClientHello(b, "api.github.com")
	p := &Proxy{
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
		},
		Dial: func(context.Context, string, string) (net.Conn, error) {
			return scriptConn{r: bytes.NewReader(nil), w: io.Discard}, nil
		},
		Report:       discardReporter{},
		Now:          func() time.Time { return now },
		Logger:       slog.New(slog.DiscardHandler),
		SniffTimeout: time.Second,
		DialTimeout:  time.Second,
		BlockPrivate: true,
	}
	client := Client{InstanceID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", Policy: "p"}

	b.Run("TransparentAs_per_conn", func(b *testing.B) {
		p.TransparentAs(context.Background(), scriptConn{r: bytes.NewReader(hello13), w: io.Discard}, 443, client, pol)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			p.TransparentAs(context.Background(), scriptConn{r: bytes.NewReader(hello13), w: io.Discard}, 443, client, pol)
		}
	})

	b.Run("policyFor_same_policy_mru", func(b *testing.B) {
		_ = p.policyFor(client, pol)
		var ok bool
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			fp := p.policyFor(client, pol)
			ok = fp.domainAllowed("api.github.com", 443, now)
		}
		bench10WHBoolSink = ok
	})

	b.Run("policyFor_alternating_2_policies", func(b *testing.B) {
		_ = p.policyFor(client, pol)
		_ = p.policyFor(client, polAlt)
		var ok bool
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			cur := pol
			if i&1 == 1 {
				cur = polAlt
			}
			fp := p.policyFor(client, cur)
			ok = fp.domainAllowed("api.github.com", 443, now)
		}
		bench10WHBoolSink = ok
	})

	b.Run("matcher_domainAllowed_only", func(b *testing.B) {
		fp := p.policyFor(client, pol)
		var ok bool
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			ok = fp.domainAllowed("api.github.com", 443, now)
		}
		bench10WHBoolSink = ok
	})
}

func Benchmark10WH_ProxyCompilePolicy_ColdStampede100_5000Rules(b *testing.B) {
	const concurrency = 100
	pol := buildLargePolicy(5000)
	var compiles atomic.Int64

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		p := &Proxy{
			Now:          func() time.Time { return now },
			Logger:       slog.New(slog.DiscardHandler),
			Report:       discardReporter{},
			BlockPrivate: true,
			policyCompileFn: func(in Policy) *Matcher {
				compiles.Add(1)
				return in.Compile()
			},
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(concurrency)
		for range concurrency {
			go func() {
				defer wg.Done()
				<-start
				_ = p.compilePolicy(pol)
			}()
		}
		b.StartTimer()
		close(start)
		wg.Wait()
	}
	b.ReportMetric(float64(compiles.Load())/float64(b.N), "compiles/op")
}

func Benchmark10WH_ProxyPolicyCache_Eviction(b *testing.B) {
	b.Run("cyclic_257_policies", func(b *testing.B) {
		policies := make([]Policy, maxProxyPolicyCacheEntries+1)
		for i := range policies {
			policies[i] = buildLargePolicy(128)
			policies[i].Rules[0].Domain = fmt.Sprintf("cyc-%03d.prod.example.net", i)
		}
		var (
			measuring atomic.Bool
			compiles  atomic.Int64
		)
		p := &Proxy{
			Now:          func() time.Time { return now },
			Logger:       slog.New(slog.DiscardHandler),
			Report:       discardReporter{},
			BlockPrivate: true,
			policyCompileFn: func(in Policy) *Matcher {
				if measuring.Load() {
					compiles.Add(1)
				}
				return in.Compile()
			},
		}
		for _, pol := range policies {
			_ = p.compilePolicy(pol)
		}
		measuring.Store(true)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			for _, pol := range policies {
				_ = p.compilePolicy(pol)
			}
		}
		b.ReportMetric(float64(compiles.Load())/float64(b.N), "compiles/round")
	})

	b.Run("hot_5000rules_interleaved_300_cold", func(b *testing.B) {
		hotPol := buildLargePolicy(5000)
		coldPolicies := make([]Policy, 300)
		for i := range coldPolicies {
			coldPolicies[i] = Policy{Rules: []Rule{{
				Domain: fmt.Sprintf("cold-%04d.example.net", i),
				Action: ActionAllow,
				Ports:  []uint16{443},
			}}}
		}
		var (
			measuring   atomic.Bool
			hotCompiles atomic.Int64
		)
		p := &Proxy{
			Now:          func() time.Time { return now },
			Logger:       slog.New(slog.DiscardHandler),
			Report:       discardReporter{},
			BlockPrivate: true,
			policyCompileFn: func(in Policy) *Matcher {
				if measuring.Load() && len(in.Rules) == 5000 {
					hotCompiles.Add(1)
				}
				return in.Compile()
			},
		}
		for range 5 {
			_ = p.compilePolicy(hotPol)
		}
		measuring.Store(true)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			for i, cp := range coldPolicies {
				_ = p.compilePolicy(cp)
				if i%16 == 0 {
					_ = p.compilePolicy(hotPol)
				}
			}
			_ = p.compilePolicy(hotPol)
		}
		b.ReportMetric(float64(hotCompiles.Load())/float64(b.N), "hot_compiles/op")
	})
}

func Benchmark10WH_ProxyDNSCache_NoisyTenantThrash(b *testing.B) {
	const scanDomains = maxProxyDNSCacheEntries + 512
	var (
		measuring atomic.Bool
		hotMisses atomic.Int64
	)
	resolve := func(_ context.Context, host string) ([]netip.Addr, error) {
		if host == "api.github.com" && measuring.Load() {
			hotMisses.Add(1)
			time.Sleep(100 * time.Microsecond)
		}
		return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
	}
	scanHosts := make([]string, scanDomains)
	for i := range scanDomains {
		scanHosts[i] = fmt.Sprintf("scan-%05d.noisy.example.net", i)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		measuring.Store(false)
		p := &Proxy{
			Resolve:      resolve,
			Now:          func() time.Time { return now },
			Logger:       slog.New(slog.DiscardHandler),
			DialTimeout:  time.Second,
			BlockPrivate: true,
		}
		for range 5 {
			if _, err := p.resolveHost(context.Background(), "api.github.com", false); err != nil {
				b.Fatal(err)
			}
		}
		measuring.Store(true)
		b.StartTimer()
		for i, h := range scanHosts {
			if _, err := p.resolveHost(context.Background(), h, false); err != nil {
				b.Fatal(err)
			}
			if i%256 == 0 {
				if _, err := p.resolveHost(context.Background(), "api.github.com", false); err != nil {
					b.Fatal(err)
				}
			}
		}
		if _, err := p.resolveHost(context.Background(), "api.github.com", false); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(hotMisses.Load())/float64(b.N), "hot_dns_misses/op")
}

func Benchmark10WH_GuardedDialerDNSCache_NoisyTenantThrash(b *testing.B) {
	const scanDomains = maxDNSCacheEntries + 256
	var (
		measuring atomic.Bool
		hotMisses atomic.Int64
	)
	lookup := func(_ context.Context, host string) ([]netip.Addr, error) {
		if host == "api.example.com" && measuring.Load() {
			hotMisses.Add(1)
			time.Sleep(100 * time.Microsecond)
		}
		return []netip.Addr{netip.MustParseAddr("203.0.113.10")}, nil
	}
	scanHosts := make([]string, scanDomains)
	for i := range scanDomains {
		scanHosts[i] = fmt.Sprintf("scan-%05d.noisy.example.net", i)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		measuring.Store(false)
		d := &GuardedDialer{
			Lookup:           lookup,
			BlockLoopback:    true,
			BlockDNSLoopback: true,
			BlockPrivate:     true,
			now:              func() time.Time { return now },
		}
		for range 5 {
			if _, err := d.resolve(context.Background(), "api.example.com"); err != nil {
				b.Fatal(err)
			}
		}
		measuring.Store(true)
		b.StartTimer()
		for i, h := range scanHosts {
			if _, err := d.resolve(context.Background(), h); err != nil {
				b.Fatal(err)
			}
			if i%128 == 0 {
				if _, err := d.resolve(context.Background(), "api.example.com"); err != nil {
					b.Fatal(err)
				}
			}
		}
		if _, err := d.resolve(context.Background(), "api.example.com"); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(hotMisses.Load())/float64(b.N), "hot_dns_misses/op")
}
