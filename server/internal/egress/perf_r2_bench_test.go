package egress

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type discardReporter struct{}

func (discardReporter) Blocked(BlockEvent) {}

func buildProtoRules(n int) *tunnelv1.EgressRules {
	rules := make([]*tunnelv1.EgressRule, 0, n)
	for i := range n {
		switch i % 4 {
		case 0:
			rules = append(rules, &tunnelv1.EgressRule{
				Domain: fmt.Sprintf("svc-%04d.prod.example.net", i),
				Action: ActionAllow,
				Ports:  []uint32{80, 443},
			})
		case 1:
			rules = append(rules, &tunnelv1.EgressRule{
				Domain: fmt.Sprintf("*.team-%04d.corp.example.org", i),
				Action: ActionAllow,
				Ports:  []uint32{443},
			})
		case 2:
			b1 := byte(10 + (i/256)%10)
			b2 := byte(i % 256)
			rules = append(rules, &tunnelv1.EgressRule{
				Cidr:   fmt.Sprintf("%d.%d.0.0/24", b1, b2),
				Action: ActionAllow,
				Ports:  []uint32{443, 5432},
			})
		case 3:
			b2 := byte((i / 256) % 256)
			b3 := byte(i % 256)
			rules = append(rules, &tunnelv1.EgressRule{
				Cidr:   fmt.Sprintf("198.51.%d.%d/32", b2, b3),
				Action: ActionDeny,
				Ports:  []uint32{80, 443},
			})
		}
	}
	if n > 0 {
		rules[0] = &tunnelv1.EgressRule{
			Domain: "api.github.com",
			Action: ActionAllow,
			Ports:  []uint32{443},
		}
	}
	return &tunnelv1.EgressRules{Rules: rules}
}

func BenchmarkProxyDNS_Stampede500(b *testing.B) {
	const concurrency = 500
	var lookups atomic.Int64
	resolve := func(_ context.Context, _ string) ([]netip.Addr, error) {
		lookups.Add(1)
		time.Sleep(1 * time.Millisecond)
		return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
	}
	dial := func(_ context.Context, _, _ string) (net.Conn, error) {
		return scriptConn{r: bytes.NewReader(nil)}, nil
	}
	pol := Policy{Rules: []Rule{{Domain: "api.github.com", Ports: []uint16{443}, Action: ActionAllow}}}
	client := Client{IP: loopback, InstanceID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", Policy: "p"}
	tbl, err := NewTable(PolicyFile{Instances: []Client{client}, Policies: map[string]Policy{"p": pol}})
	if err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		ts := &Tables{}
		ts.Set(tbl)
		p := &Proxy{
			Tables: ts, Resolve: resolve, Dial: dial,
			Report: discardReporter{}, Now: time.Now, Logger: slog.New(slog.DiscardHandler),
			SniffTimeout: time.Second, DialTimeout: 5 * time.Second, BlockPrivate: true,
		}
		fp := ts.flowPolicy(client)
		var wg sync.WaitGroup
		wg.Add(concurrency)
		for range concurrency {
			go func() {
				defer wg.Done()
				flow, _, ok := p.connectTarget(context.Background(), fp, "api.github.com", 443, false)
				if !ok {
					b.Error("connectTarget failed")
					return
				}
				flow.close()
			}()
		}
		wg.Wait()
	}
	b.ReportMetric(float64(lookups.Load())/float64(b.N), "dns_lookups/op")
}

func BenchmarkProxyDNS_WarmCache(b *testing.B) {
	var lookups atomic.Int64
	resolve := func(_ context.Context, _ string) ([]netip.Addr, error) {
		lookups.Add(1)
		time.Sleep(200 * time.Microsecond)
		return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
	}
	dial := func(_ context.Context, _, _ string) (net.Conn, error) {
		return scriptConn{r: bytes.NewReader(nil)}, nil
	}
	pol := Policy{Rules: []Rule{{Domain: "api.github.com", Ports: []uint16{443}, Action: ActionAllow}}}
	client := Client{IP: loopback, InstanceID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", Policy: "p"}
	tbl, err := NewTable(PolicyFile{Instances: []Client{client}, Policies: map[string]Policy{"p": pol}})
	if err != nil {
		b.Fatal(err)
	}
	ts := &Tables{}
	ts.Set(tbl)
	p := &Proxy{
		Tables: ts, Resolve: resolve, Dial: dial,
		Report: discardReporter{}, Now: func() time.Time { return now }, Logger: slog.New(slog.DiscardHandler),
		SniffTimeout: time.Second, DialTimeout: 5 * time.Second, BlockPrivate: true,
	}
	fp := ts.flowPolicy(client)
	if f, _, ok := p.connectTarget(context.Background(), fp, "api.github.com", 443, false); ok {
		f.close()
	}
	lookups.Store(0)

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		f, _, ok := p.connectTarget(context.Background(), fp, "api.github.com", 443, false)
		if !ok {
			b.Fatal("connectTarget failed")
		}
		f.close()
	}
	b.ReportMetric(float64(lookups.Load())/float64(b.N), "dns_lookups/op")
}

func BenchmarkTunnelEgress_SetPolicy_UnchangedRefresh(b *testing.B) {
	for _, n := range []int{100, 500} {
		b.Run(fmt.Sprintf("rules=%d", n), func(b *testing.B) {
			te := NewTunnelEgress(TunnelEgressConfig{
				BlockPrivate: true,
				Logger:       slog.New(slog.DiscardHandler),
				Now:          func() time.Time { return now },
				Resolve: func(context.Context, string) ([]netip.Addr, error) {
					return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
				},
				Dial: func(context.Context, string, string) (net.Conn, error) {
					return scriptConn{r: bytes.NewReader(nil)}, nil
				},
			})
			msg := &tunnelv1.EgressPolicy{
				Instances: []*tunnelv1.EgressInstance{{InstanceId: "ins_1", TenantId: "tnt_1", ProjectId: "prj_1", Policy: "pol_1"}},
				Policies:  map[string]*tunnelv1.EgressRules{"pol_1": buildProtoRules(n)},
			}
			if err := te.SetPolicy("ins_1", msg); err != nil {
				b.Fatal(err)
			}
			te.mu.RLock()
			fp := te.policies["ins_1"]
			te.mu.RUnlock()
			flows := make([]*activeFlow, 50)
			for i := range flows {
				f, _, ok := te.proxy.connectTarget(context.Background(), fp, "api.github.com", 443, false)
				if !ok {
					b.Fatal("connectTarget failed")
				}
				flows[i] = f
			}
			defer func() {
				for _, f := range flows {
					f.close()
				}
			}()

			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if err := te.SetPolicy("ins_1", msg); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkTunnelEgress_SetPolicy_SharedPolicyFleet(b *testing.B) {
	const instances = 100
	rules := buildProtoRules(200)
	te := NewTunnelEgress(TunnelEgressConfig{
		BlockPrivate: true,
		Logger:       slog.New(slog.DiscardHandler),
		Now:          func() time.Time { return now },
	})
	msgs := make([]*tunnelv1.EgressPolicy, instances)
	ids := make([]string, instances)
	for i := range instances {
		id := fmt.Sprintf("ins_%03d", i)
		ids[i] = id
		msgs[i] = &tunnelv1.EgressPolicy{
			Instances: []*tunnelv1.EgressInstance{{InstanceId: id, TenantId: "tnt_1", ProjectId: "prj_1", Policy: "shared"}},
			Policies:  map[string]*tunnelv1.EgressRules{"shared": rules},
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		for i := range instances {
			if err := te.SetPolicy(ids[i], msgs[i]); err != nil {
				b.Fatal(err)
			}
		}
	}
}

func BenchmarkFlowPolicy_DomainAllowed_Parallel(b *testing.B) {
	pol := Policy{Rules: []Rule{
		{Domain: "api.github.com", Ports: []uint16{443}, Action: ActionAllow},
		{Domain: "*.githubusercontent.com", Ports: []uint16{443}, Action: ActionAllow},
	}}
	client := Client{IP: loopback, InstanceID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", Policy: "p"}
	tbl, err := NewTable(PolicyFile{Instances: []Client{client}, Policies: map[string]Policy{"p": pol}})
	if err != nil {
		b.Fatal(err)
	}
	ts := &Tables{}
	ts.Set(tbl)
	fp := ts.flowPolicy(client)

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if !fp.domainAllowed("raw.githubusercontent.com", 443, now) {
				b.Error("expected allowed")
			}
		}
	})
}

func BenchmarkTables_FlowPolicyLookup_Parallel(b *testing.B) {
	pol := Policy{Rules: []Rule{{Domain: "api.github.com", Ports: []uint16{443}, Action: ActionAllow}}}
	client := Client{IP: loopback, InstanceID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", Policy: "p"}
	tbl, err := NewTable(PolicyFile{Instances: []Client{client}, Policies: map[string]Policy{"p": pol}})
	if err != nil {
		b.Fatal(err)
	}
	ts := &Tables{}
	ts.Set(tbl)
	_ = ts.flowPolicy(client)

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if fp := ts.flowPolicy(client); fp == nil {
				b.Error("expected flowPolicy")
			}
		}
	})
}

func BenchmarkActiveFlows_500_WatcherOverhead(b *testing.B) {
	const nFlows = 500
	b.ReportAllocs()
	var totalExtraG int64
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		te := NewTunnelEgress(TunnelEgressConfig{
			BlockPrivate: true,
			Logger:       slog.New(slog.DiscardHandler),
			Now:          func() time.Time { return now },
			Resolve: func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
			},
			Dial: func(context.Context, string, string) (net.Conn, error) {
				c1, c2 := net.Pipe()
				go func() {
					defer func() { _ = c2.Close() }()
					_, _ = io.Copy(io.Discard, c2)
				}()
				return c1, nil
			},
		})
		if err := te.SetPolicy("ins_1", flowMessage("ins_1", flowRule("api.github.com"))); err != nil {
			b.Fatal(err)
		}
		runtime.GC()
		baseG := runtime.NumGoroutine()
		b.StartTimer()

		var wg sync.WaitGroup
		clients := make([]net.Conn, nFlows)
		ready := make(chan struct{}, nFlows)
		for i := range nFlows {
			c, s := net.Pipe()
			clients[i] = c
			wg.Add(1)
			go func(sc net.Conn) {
				defer wg.Done()
				defer func() { _ = sc.Close() }()
				te.Serve(context.Background(), "ins_1", TunnelModeConnect, 0, sc)
			}(s)
			go func(cc net.Conn) {
				_, _ = io.WriteString(cc, "CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\n\r\n")
				var buf [64]byte
				_, _ = cc.Read(buf[:])
				ready <- struct{}{}
			}(c)
		}
		for range nFlows {
			<-ready
		}
		peakG := runtime.NumGoroutine()
		totalExtraG += int64(peakG - baseG)
		if err := te.SetPolicy("ins_1", flowMessage("ins_1")); err != nil {
			b.Fatal(err)
		}
		for _, c := range clients {
			_ = c.Close()
		}
		wg.Wait()
	}
	b.ReportMetric(float64(totalExtraG)/float64(b.N), "peak_goroutines/op")
}

func BenchmarkSniffHost_TLS13(b *testing.B) {
	hello13 := tls13ClientHello(b, "api.github.com")
	b.ReportAllocs()
	var r bytes.Reader
	var host string
	b.ResetTimer()
	for range b.N {
		r.Reset(hello13)
		host, _ = sniffHost(scriptConn{r: &r})
	}
	benchSNISink = host
}

func BenchmarkSniffHostPooled_TLS13(b *testing.B) {
	hello13 := tls13ClientHello(b, "api.github.com")
	b.ReportAllocs()
	var r bytes.Reader
	var host string
	b.ResetTimer()
	for range b.N {
		r.Reset(hello13)
		var sb *tlsSniffBuf
		host, _, sb = sniffHostPooled(scriptConn{r: &r})
		if sb != nil {
			putTLSSniffBuf(sb)
		}
	}
	benchSNISink = host
}

func BenchmarkReadConnectRequest_FastPath(b *testing.B) {
	reqBytes := []byte("CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\nUser-Agent: opengent-bench/1.0\r\nX-OpenGent-Egress-Public-Only: 1\r\n\r\n")
	b.ReportAllocs()
	var r bytes.Reader
	var host string
	b.ResetTimer()
	for range b.N {
		r.Reset(reqBytes)
		req, ok := readConnectRequest(scriptConn{r: &r})
		if !ok {
			b.Fatal("readConnectRequest failed")
		}
		host = req.host
		if req.cb != nil {
			putConnectBuf(req.cb)
		}
	}
	benchSNISink = host
}

func BenchmarkTransparentTLS_SniffAndReplay(b *testing.B) {
	hello13 := tls13ClientHello(b, "api.github.com")
	pol := Policy{Rules: []Rule{{Domain: "api.github.com", Ports: []uint16{443}, Action: ActionAllow}}}
	client := Client{IP: loopback, InstanceID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", Policy: "p"}
	tbl, err := NewTable(PolicyFile{Instances: []Client{client}, Policies: map[string]Policy{"p": pol}})
	if err != nil {
		b.Fatal(err)
	}
	ts := &Tables{}
	ts.Set(tbl)
	p := &Proxy{
		Tables: ts,
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
		},
		Dial: func(context.Context, string, string) (net.Conn, error) {
			return scriptConn{r: bytes.NewReader(nil), w: io.Discard}, nil
		},
		Report: discardReporter{}, Now: func() time.Time { return now }, Logger: slog.New(slog.DiscardHandler),
		SniffTimeout: time.Second, DialTimeout: time.Second, BlockPrivate: true,
	}
	fp := ts.flowPolicy(client)

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		conn := scriptConn{r: bytes.NewReader(hello13), w: io.Discard}
		p.transparentWithMatcher(context.Background(), conn, 443, fp)
	}
}

func BenchmarkConnectWithMatcher_FastPath(b *testing.B) {
	reqBytes := []byte("CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\nUser-Agent: opengent-bench/1.0\r\nX-OpenGent-Egress-Public-Only: 1\r\n\r\n")
	pol := Policy{Rules: []Rule{{Domain: "api.github.com", Ports: []uint16{443}, Action: ActionAllow}}}
	client := Client{IP: loopback, InstanceID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", Policy: "p"}
	tbl, err := NewTable(PolicyFile{Instances: []Client{client}, Policies: map[string]Policy{"p": pol}})
	if err != nil {
		b.Fatal(err)
	}
	ts := &Tables{}
	ts.Set(tbl)
	p := &Proxy{
		Tables: ts,
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
		},
		ResolveAll: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
		},
		Dial: func(context.Context, string, string) (net.Conn, error) {
			return scriptConn{r: bytes.NewReader(nil), w: io.Discard}, nil
		},
		Report: discardReporter{}, Now: func() time.Time { return now }, Logger: slog.New(slog.DiscardHandler),
		SniffTimeout: time.Second, DialTimeout: time.Second, BlockPrivate: true,
	}
	fp := ts.flowPolicy(client)

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		conn := scriptConn{r: bytes.NewReader(reqBytes), w: io.Discard}
		p.connectWithMatcher(context.Background(), conn, fp)
	}
}

func BenchmarkGuardedDialer_AllowedPrivateCIDRs_1000(b *testing.B) {
	cidrs := make([]netip.Prefix, 0, 1000)
	for i := range 1000 {
		b1 := byte(10)
		b2 := byte((i / 256) % 256)
		b3 := byte(i % 256)
		cidrs = append(cidrs, netip.PrefixFrom(netip.AddrFrom4([4]byte{b1, b2, b3, 0}), 24))
	}
	hosts := make([]string, 0, 100)
	for i := range 100 {
		hosts = append(hosts, fmt.Sprintf("svc-%03d.internal.corp", i))
	}
	tr := GuardTransportWithOptions(nil, nil, GuardOptions{
		BlockLoopback:       true,
		BlockDNSLoopback:    true,
		BlockPrivate:        true,
		AllowedPrivateCIDRs: cidrs,
		AllowedPrivateHosts: hosts,
	}).(*guardedTransport)

	hitAddr := netip.MustParseAddr("10.3.231.42")
	missAddr := netip.MustParseAddr("10.99.99.99")
	hitHost := "svc-099.internal.corp"
	missHost := "unknown.internal.corp"

	b.Run("cidr_hit_end", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			if !tr.dialer.isAllowedPrivateAddr(hitAddr) {
				b.Fatal("expected hit")
			}
		}
	})
	b.Run("cidr_miss", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			if tr.dialer.isAllowedPrivateAddr(missAddr) {
				b.Fatal("expected miss")
			}
		}
	})
	b.Run("host_hit_end", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			if !tr.dialer.isAllowedPrivateHost(hitHost) {
				b.Fatal("expected hit")
			}
		}
	})
	b.Run("host_miss", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			if tr.dialer.isAllowedPrivateHost(missHost) {
				b.Fatal("expected miss")
			}
		}
	})
}
