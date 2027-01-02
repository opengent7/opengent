package egress

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type slowSlogHandler struct {
	delay time.Duration
	count atomic.Int64
}

func (h *slowSlogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *slowSlogHandler) Handle(context.Context, slog.Record) error {
	h.count.Add(1)
	if h.delay > 0 {
		time.Sleep(h.delay)
	}
	return nil
}

func (h *slowSlogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *slowSlogHandler) WithGroup(string) slog.Handler { return h }

func buildDistinctProtoRules(count, rulesPerPolicy int) []*tunnelv1.EgressRules {
	base := buildProtoRules(rulesPerPolicy)
	out := make([]*tunnelv1.EgressRules, count)
	for i := range count {
		rules := make([]*tunnelv1.EgressRule, rulesPerPolicy)
		copy(rules, base.Rules)
		rules[0] = &tunnelv1.EgressRule{
			Domain: fmt.Sprintf("tenant-%04d.api.github.com", i),
			Action: ActionAllow,
			Ports:  []uint32{443},
		}
		out[i] = &tunnelv1.EgressRules{Rules: rules}
	}
	return out
}

func build200BridgePrefixes() []netip.Prefix {
	prefixes := make([]netip.Prefix, 200)
	for i := range 200 {
		b2 := byte(16 + (i / 16))
		b3 := byte((i % 16) * 16)
		ip := netip.AddrFrom4([4]byte{172, b2, b3, 1})
		prefixes[i] = netip.PrefixFrom(ip, 28)
	}
	return prefixes
}

func Benchmark10WH_DNSServer_Answer_With200Interfaces(b *testing.B) {
	prefixes := build200BridgePrefixes()
	allowedClient := netip.AddrFrom4([4]byte{172, 28, 112, 7})
	unknownClient := netip.AddrFrom4([4]byte{198, 51, 100, 9})
	ts := testTables(b, allowedClient)
	fixedNow := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)

	qAllowedA := dnsQuery(b, "github.com.", dnsmessage.TypeA)
	qAllowedAAAA := dnsQuery(b, "github.com.", dnsmessage.TypeAAAA)
	qDeniedA := dnsQuery(b, "evil.example.com.", dnsmessage.TypeA)

	newServer := func(proxyIPFor func(netip.Addr) netip.Addr) *DNSServer {
		return &DNSServer{
			Tables:     ts,
			ProxyIPFor: proxyIPFor,
			TTL:        30,
			Report:     discardReporter{},
			Now:        func() time.Time { return fixedNow },
			Logger:     slog.New(slog.DiscardHandler),
		}
	}

	b.Run("Unknown_REFUSED_WithInterfaceAddrs", func(b *testing.B) {
		var mu sync.Mutex
		s := newServer(func(client netip.Addr) netip.Addr {
			if addr := LocalAddrFor(client, prefixes); addr.IsValid() {
				return addr
			}
			mu.Lock()
			_, _ = net.InterfaceAddrs()
			mu.Unlock()
			return LocalAddrFor(client, prefixes)
		})
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := s.Answer(unknownClient, qAllowedA); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("Denied_NXDOMAIN_WithLinear200", func(b *testing.B) {
		s := newServer(func(client netip.Addr) netip.Addr {
			return LocalAddrFor(client, prefixes)
		})
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := s.Answer(allowedClient, qDeniedA); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("Allowed_AAAA_WithLinear200", func(b *testing.B) {
		s := newServer(func(client netip.Addr) netip.Addr {
			return LocalAddrFor(client, prefixes)
		})
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := s.Answer(allowedClient, qAllowedAAAA); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("Allowed_A_WithLinear200", func(b *testing.B) {
		s := newServer(func(client netip.Addr) netip.Addr {
			return LocalAddrFor(client, prefixes)
		})
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := s.Answer(allowedClient, qAllowedA); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func Benchmark10WH_DNSServer_ServeUDP_SlowLogger(b *testing.B) {
	runCase := func(b *testing.B, procs int) {
		if procs > 0 {
			prev := runtime.GOMAXPROCS(procs)
			defer runtime.GOMAXPROCS(prev)
		}
		udpConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			b.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		slow := &slowSlogHandler{delay: 10 * time.Millisecond}
		report := NewAsyncLogReporter(ctx, slog.New(slow))
		fixedNow := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
		srv := &DNSServer{
			Tables:  testTables(b, loopback),
			ProxyIP: loopback,
			TTL:     30,
			Report:  report,
			Now:     func() time.Time { return fixedNow },
			Logger:  slog.New(slog.DiscardHandler),
		}
		done := make(chan error, 1)
		go func() { done <- srv.ServeUDP(ctx, udpConn) }()
		var stopOnce sync.Once
		stopServer := func() {
			stopOnce.Do(func() {
				cancel()
				_ = udpConn.Close()
				<-done
				report.Close()
			})
		}
		defer stopServer()

		qAllowed := dnsQuery(b, "github.com.", dnsmessage.TypeA)
		qBlocked := dnsQuery(b, "evil.example.com.", dnsmessage.TypeA)
		srvAddr := udpConn.LocalAddr().String()

		b.ReportAllocs()
		b.ResetTimer()
		var seq atomic.Uint64
		b.RunParallel(func(pb *testing.PB) {
			c, err := net.DialTimeout("udp", srvAddr, 2*time.Second)
			if err != nil {
				b.Error(err)
				return
			}
			defer func() { _ = c.Close() }()
			resp := make([]byte, 512)
			for pb.Next() {
				q := qAllowed
				if seq.Add(1)%4 == 0 {
					q = qBlocked
				}
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))
				if _, err := c.Write(q); err != nil {
					b.Error(err)
					return
				}
				if _, err := c.Read(resp); err != nil {
					b.Error(err)
					return
				}
			}
		})
		b.StopTimer()
		stopServer()
		b.ReportMetric(float64(report.Logged())/float64(b.N), "logged/op")
		b.ReportMetric(float64(report.Dropped())/float64(b.N), "dropped/op")
	}

	b.Run("DefaultProcs", func(b *testing.B) { runCase(b, 0) })
	b.Run("GOMAXPROCS1", func(b *testing.B) { runCase(b, 1) })
}

func Benchmark10WH_TunnelEgress_CompileCachedRules_WorkingSet(b *testing.B) {
	for _, tc := range []struct {
		name     string
		policies int
		rules    int
	}{
		{name: "1025x100", policies: 1025, rules: 100},
		{name: "2048x100", policies: 2048, rules: 100},
		{name: "1025x500", policies: 1025, rules: 500},
		{name: "2048x500", policies: 2048, rules: 500},
	} {
		b.Run(tc.name, func(b *testing.B) {
			sets := buildDistinctProtoRules(tc.policies, tc.rules)
			te := NewTunnelEgress(TunnelEgressConfig{
				BlockPrivate: true,
				Logger:       slog.New(slog.DiscardHandler),
				Now:          time.Now,
			})
			defer te.Close()
			for _, r := range sets {
				if _, err := te.compileCachedRules(r); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			idx := 0
			for b.Loop() {
				if _, err := te.compileCachedRules(sets[idx]); err != nil {
					b.Fatal(err)
				}
				idx++
				if idx == len(sets) {
					idx = 0
				}
			}
		})
	}
}

func Benchmark10WH_FlowSweeper_Contention32(b *testing.B) {
	const workers = 32

	b.Run("SharedPoliciesSteadyState", func(b *testing.B) {
		p := &Proxy{
			Now:          time.Now,
			Logger:       slog.New(slog.DiscardHandler),
			Report:       discardReporter{},
			BlockPrivate: true,
		}
		defer p.Close()

		const numPolicies = 8
		pols := make([]*flowPolicy, numPolicies)
		for i := range numPolicies {
			pol := Policy{Rules: []Rule{{Domain: "api.github.com", Action: ActionAllow, Ports: []uint16{443}}}}
			fp := newFlowPolicy(Client{InstanceID: fmt.Sprintf("ins_%d", i)}, pol.Compile(), time.Time{})
			if !p.sweeper.track(p, fp) {
				b.Fatal("baseline track failed")
			}
			pols[i] = fp
		}
		defer func() {
			for _, fp := range pols {
				p.sweeper.untrack(fp)
			}
		}()

		base := b.N / workers
		extra := b.N % workers
		b.ReportAllocs()
		b.ResetTimer()
		var wg sync.WaitGroup
		for wid := range workers {
			iters := base
			if wid < extra {
				iters++
			}
			if iters == 0 {
				continue
			}
			wg.Add(1)
			go func(id, n int) {
				defer wg.Done()
				fp := pols[id%numPolicies]
				flow := &activeFlow{proxy: p, policy: fp}
				noop := func() {}
				for range n {
					if !p.sweeper.registerDial(flow, noop) {
						b.Error("registerDial failed")
						return
					}
					p.sweeper.unregisterDial(flow)
					if !p.sweeper.track(p, fp) {
						b.Error("track failed")
						return
					}
					p.sweeper.untrack(fp)
				}
			}(wid, iters)
		}
		wg.Wait()
		b.StopTimer()
		b.ReportMetric(workers, "workers")
	})

	b.Run("DistinctPoliciesZeroOneChurn", func(b *testing.B) {
		p := &Proxy{
			Now:          time.Now,
			Logger:       slog.New(slog.DiscardHandler),
			Report:       discardReporter{},
			BlockPrivate: true,
		}
		defer p.Close()

		pols := make([]*flowPolicy, workers)
		for wid := range workers {
			pol := Policy{Rules: []Rule{{Domain: "api.github.com", Action: ActionAllow, Ports: []uint16{443}}}}
			pols[wid] = newFlowPolicy(Client{InstanceID: fmt.Sprintf("ins_%d", wid)}, pol.Compile(), time.Time{})
		}

		base := b.N / workers
		extra := b.N % workers
		b.ReportAllocs()
		b.ResetTimer()
		var wg sync.WaitGroup
		for wid := range workers {
			iters := base
			if wid < extra {
				iters++
			}
			if iters == 0 {
				continue
			}
			wg.Add(1)
			go func(id, n int) {
				defer wg.Done()
				fp := pols[id]
				flow := &activeFlow{proxy: p, policy: fp}
				noop := func() {}
				for range n {
					if !p.sweeper.registerDial(flow, noop) {
						b.Error("registerDial failed")
						return
					}
					p.sweeper.unregisterDial(flow)
					if !p.sweeper.track(p, fp) {
						b.Error("track failed")
						return
					}
					p.sweeper.untrack(fp)
				}
			}(wid, iters)
		}
		wg.Wait()
		b.StopTimer()
		b.ReportMetric(workers, "workers")
	})
}

func Benchmark10WH_Proxy_ConnectTarget_BlackholeFailover(b *testing.B) {
	blackholeIP := netip.MustParseAddr("198.51.100.1")
	healthyIP := netip.MustParseAddr("198.51.100.2")
	pol := Policy{Rules: []Rule{{Domain: "api.github.com", Action: ActionAllow, Ports: []uint16{443}}}}
	fp := newFlowPolicy(Client{InstanceID: "ins_1"}, pol.Compile(), time.Time{})
	p := &Proxy{
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{blackholeIP, healthyIP}, nil
		},
		Dial: func(ctx context.Context, _, addr string) (net.Conn, error) {
			if addr == "198.51.100.1:443" {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			timer := time.NewTimer(5 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-timer.C:
				return scriptConn{r: bytes.NewReader(nil)}, nil
			}
		},
		Report:       discardReporter{},
		Now:          time.Now,
		Logger:       slog.New(slog.DiscardHandler),
		DialTimeout:  2 * time.Second,
		BlockPrivate: true,
	}
	defer p.Close()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		flow, conn, ok := p.connectTarget(context.Background(), fp, "api.github.com", 443, false)
		if !ok || flow == nil || conn == nil {
			b.Fatal(errors.New("connectTarget failover failed"))
		}
		flow.close()
	}
}
