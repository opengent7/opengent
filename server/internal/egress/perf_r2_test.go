package egress

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestProxyDNSSingleflight500AndCancelIsolation(t *testing.T) {
	const concurrency = 500
	var calls atomic.Int64
	started := make(chan struct{}, 1)
	release := make(chan struct{})

	pol := Policy{Rules: []Rule{{Domain: "api.github.com", Ports: []uint16{443}, Action: ActionAllow}}}
	client := Client{IP: loopback, InstanceID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", Policy: "p"}
	tbl, err := NewTable(PolicyFile{Instances: []Client{client}, Policies: map[string]Policy{"p": pol}})
	if err != nil {
		t.Fatal(err)
	}
	ts := &Tables{}
	ts.Set(tbl)

	p := &Proxy{
		Tables: ts,
		Resolve: func(ctx context.Context, _ string) ([]netip.Addr, error) {
			calls.Add(1)
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
		},
		Dial: func(context.Context, string, string) (net.Conn, error) {
			return scriptConn{r: bytes.NewReader(nil)}, nil
		},
		Report:       discardReporter{},
		Now:          time.Now,
		Logger:       slog.New(slog.DiscardHandler),
		SniffTimeout: time.Second,
		DialTimeout:  5 * time.Second,
		BlockPrivate: true,
	}
	defer p.Close()
	fp := ts.flowPolicy(client)

	ctx0, cancel0 := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	firstDone := make(chan bool, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		f, _, ok := p.connectTarget(ctx0, fp, "api.github.com", 443, false)
		if ok {
			f.close()
		}
		firstDone <- ok
	}()
	<-started

	var failed atomic.Int64
	for range concurrency - 1 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f, _, ok := p.connectTarget(context.Background(), fp, "api.github.com", 443, false)
			if !ok {
				failed.Add(1)
				return
			}
			f.close()
		}()
	}

	cancel0()
	if <-firstDone {
		t.Fatal("cancelled caller 0 unexpectedly succeeded")
	}
	close(release)
	wg.Wait()

	if got := failed.Load(); got != 0 {
		t.Fatalf("%d of %d concurrent callers failed", got, concurrency-1)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("DNS lookups across %d concurrent connections = %d, want 1", concurrency, got)
	}
}

func TestProxyDNSCacheSecurityInvariantsAndPublicOnlyAAAASeparation(t *testing.T) {
	var nowUnix atomic.Int64
	nowUnix.Store(time.Unix(1_700_000_000, 0).UnixNano())
	nowFn := func() time.Time { return time.Unix(0, nowUnix.Load()) }
	advance := func(d time.Duration) { nowUnix.Add(int64(d)) }

	var (
		mu       sync.Mutex
		v4Resp   = map[string][]netip.Addr{}
		allResp  = map[string][]netip.Addr{}
		errHosts = map[string]error{}
		v4Calls  = map[string]int{}
		allCalls = map[string]int{}
	)

	pol := Policy{Rules: []Rule{
		{Domain: "*.example.com", Ports: []uint16{443}, Action: ActionAllow},
		{Domain: "plat.example.com", Ports: []uint16{443}, Action: ActionAllow, Platform: true},
	}}
	client := Client{IP: loopback, InstanceID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", Policy: "p"}
	tbl, err := NewTable(PolicyFile{Instances: []Client{client}, Policies: map[string]Policy{"p": pol}})
	if err != nil {
		t.Fatal(err)
	}
	ts := &Tables{}
	ts.Set(tbl)
	rep := &recordingReporter{}
	p := &Proxy{
		Tables: ts,
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			mu.Lock()
			defer mu.Unlock()
			v4Calls[host]++
			if err := errHosts[host]; err != nil {
				return nil, err
			}
			return v4Resp[host], nil
		},
		ResolveAll: func(_ context.Context, host string) ([]netip.Addr, error) {
			mu.Lock()
			defer mu.Unlock()
			allCalls[host]++
			if err := errHosts[host]; err != nil {
				return nil, err
			}
			return allResp[host], nil
		},
		Dial: func(context.Context, string, string) (net.Conn, error) {
			return scriptConn{r: bytes.NewReader(nil)}, nil
		},
		Report:       rep,
		Now:          nowFn,
		Logger:       slog.New(slog.DiscardHandler),
		SniffTimeout: time.Second,
		DialTimeout:  time.Second,
		BlockPrivate: true,
	}
	defer p.Close()
	fp := ts.flowPolicy(client)

	for _, tc := range []struct {
		host string
		ip   string
	}{
		{"meta1.example.com", "169.254.169.254"},
		{"meta2.example.com", "100.100.100.200"},
		{"meta3.example.com", "fd00:ec2::254"},
		{"loop1.example.com", "127.0.0.1"},
		{"loop2.example.com", "::1"},
		{"priv1.example.com", "10.0.0.5"},
	} {
		mu.Lock()
		v4Resp[tc.host] = []netip.Addr{netip.MustParseAddr(tc.ip)}
		allResp[tc.host] = []netip.Addr{netip.MustParseAddr(tc.ip)}
		mu.Unlock()
		if f, _, ok := p.connectTarget(context.Background(), fp, tc.host, 443, false); ok {
			f.close()
			t.Fatalf("connectTarget(%s -> %s) succeeded, want rejection", tc.host, tc.ip)
		}
		if _, cached := p.cachedProxyAddrs(proxyDNSKey{host: tc.host, all: false}, nowFn()); cached {
			t.Fatalf("forbidden/loopback/private host %s (%s) must never be cached", tc.host, tc.ip)
		}
		if f, _, ok := p.connectTarget(context.Background(), fp, tc.host, 443, true); ok {
			f.close()
			t.Fatalf("publicOnly connectTarget(%s -> %s) succeeded, want rejection", tc.host, tc.ip)
		}
		if _, cached := p.cachedProxyAddrs(proxyDNSKey{host: tc.host, all: true}, nowFn()); cached {
			t.Fatalf("publicOnly forbidden/loopback/private host %s (%s) must never be cached", tc.host, tc.ip)
		}
	}

	mu.Lock()
	errHosts["flaky.example.com"] = errors.New("servfail")
	mu.Unlock()
	if f, _, ok := p.connectTarget(context.Background(), fp, "flaky.example.com", 443, false); ok {
		f.close()
		t.Fatal("expected error host to fail")
	}
	mu.Lock()
	delete(errHosts, "flaky.example.com")
	v4Resp["flaky.example.com"] = []netip.Addr{netip.MustParseAddr("203.0.113.10")}
	mu.Unlock()
	if f, _, ok := p.connectTarget(context.Background(), fp, "flaky.example.com", 443, false); !ok {
		t.Fatal("host should resolve immediately after previous error was not cached")
	} else {
		f.close()
	}

	mu.Lock()
	v4Resp["dual.example.com"] = []netip.Addr{netip.MustParseAddr("140.82.112.3")}
	allResp["dual.example.com"] = []netip.Addr{netip.MustParseAddr("140.82.112.3"), netip.MustParseAddr("fd12:3456::1")}
	mu.Unlock()
	if f, _, ok := p.connectTarget(context.Background(), fp, "dual.example.com", 443, false); !ok {
		t.Fatal("non-publicOnly connection to dual.example.com should succeed via ip4")
	} else {
		f.close()
	}
	if f, _, ok := p.connectTarget(context.Background(), fp, "dual.example.com", 443, true); ok {
		f.close()
		t.Fatal("publicOnly connection must reject host with private AAAA even when ip4 is cached")
	}
	if _, cached := p.cachedProxyAddrs(proxyDNSKey{host: "dual.example.com", all: true}, nowFn()); cached {
		t.Fatal("publicOnly private AAAA response must not be cached")
	}
	mu.Lock()
	if allCalls["dual.example.com"] != 1 {
		mu.Unlock()
		t.Fatalf("expected ResolveAll to be called once for dual.example.com, got %d", allCalls["dual.example.com"])
	}
	mu.Unlock()

	mu.Lock()
	v4Resp["rebind.example.com"] = []netip.Addr{netip.MustParseAddr("203.0.113.30")}
	mu.Unlock()
	for range 3 {
		f, _, ok := p.connectTarget(context.Background(), fp, "rebind.example.com", 443, false)
		if !ok {
			t.Fatal("rebind.example.com public lookup failed")
		}
		f.close()
	}
	mu.Lock()
	if v4Calls["rebind.example.com"] != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 cached lookup within TTL, got %d", v4Calls["rebind.example.com"])
	}
	v4Resp["rebind.example.com"] = []netip.Addr{netip.MustParseAddr("169.254.169.254")}
	mu.Unlock()
	advance(6 * time.Second)
	if f, _, ok := p.connectTarget(context.Background(), fp, "rebind.example.com", 443, false); ok {
		f.close()
		t.Fatal("rebound metadata IP after TTL expiry must be rejected")
	}

	p.DisableDNSCache = true
	mu.Lock()
	v4Resp["nocache.example.com"] = []netip.Addr{netip.MustParseAddr("203.0.113.50")}
	mu.Unlock()
	for range 3 {
		f, _, ok := p.connectTarget(context.Background(), fp, "nocache.example.com", 443, false)
		if !ok {
			t.Fatal("nocache lookup failed")
		}
		f.close()
	}
	mu.Lock()
	if v4Calls["nocache.example.com"] != 3 {
		mu.Unlock()
		t.Fatalf("DisableDNSCache lookups = %d, want 3", v4Calls["nocache.example.com"])
	}
	mu.Unlock()
	p.DisableDNSCache = false

	for i := range maxProxyDNSCacheEntries + 250 {
		p.storeCachedProxyAddrs(proxyDNSKey{host: fmt.Sprintf("h%d.example.com", i)}, []netip.Addr{netip.MustParseAddr("203.0.113.99")}, nowFn())
	}
	p.dnsMu.RLock()
	size := len(p.dnsCache)
	p.dnsMu.RUnlock()
	if size > maxProxyDNSCacheEntries {
		t.Fatalf("proxy dnsCache size %d exceeded bound %d", size, maxProxyDNSCacheEntries)
	}
}

func TestTunnelEgressMatcherCacheAndExtendUntilInvariants(t *testing.T) {
	var nowUnix atomic.Int64
	nowUnix.Store(time.Unix(1_700_000_000, 0).UnixNano())
	nowFn := func() time.Time { return time.Unix(0, nowUnix.Load()) }
	advance := func(d time.Duration) { nowUnix.Add(int64(d)) }

	te := NewTunnelEgress(TunnelEgressConfig{
		BlockPrivate: true,
		Logger:       slog.New(slog.DiscardHandler),
		Now:          nowFn,
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
		},
		Dial: func(context.Context, string, string) (net.Conn, error) {
			c1, c2 := net.Pipe()
			go func() {
				defer func() { _ = c2.Close() }()
				_, _ = io.Copy(c2, c2)
			}()
			return c1, nil
		},
	})
	defer te.Close()

	rules := &tunnelv1.EgressRules{Rules: []*tunnelv1.EgressRule{
		{Domain: "api.github.com", Action: ActionAllow, Ports: []uint32{443}},
	}}
	msg1 := &tunnelv1.EgressPolicy{
		Instances: []*tunnelv1.EgressInstance{{InstanceId: "ins_1", TenantId: "t1", ProjectId: "p1", Policy: "p"}},
		Policies:  map[string]*tunnelv1.EgressRules{"p": rules},
	}
	msg2 := &tunnelv1.EgressPolicy{
		Instances: []*tunnelv1.EgressInstance{{InstanceId: "ins_2", TenantId: "t1", ProjectId: "p1", Policy: "q"}},
		Policies:  map[string]*tunnelv1.EgressRules{"q": rules},
	}
	if err := te.SetPolicy("ins_1", msg1); err != nil {
		t.Fatal(err)
	}
	if err := te.SetPolicy("ins_2", msg2); err != nil {
		t.Fatal(err)
	}
	te.mu.RLock()
	m1 := te.policies["ins_1"].snap.Load().matcher
	m2 := te.policies["ins_2"].snap.Load().matcher
	te.mu.RUnlock()
	if m1 != m2 {
		t.Fatal("identical EgressRules across instances must share the compiled *Matcher")
	}

	variants := []*tunnelv1.EgressRules{
		{Rules: []*tunnelv1.EgressRule{{Domain: "other.github.com", Action: ActionAllow, Ports: []uint32{443}}}},
		{Rules: []*tunnelv1.EgressRule{{Domain: "api.github.com", Action: ActionAllow, Ports: []uint32{80}}}},
		{Rules: []*tunnelv1.EgressRule{{Domain: "api.github.com", Action: ActionDeny, Ports: []uint32{443}}}},
		{Rules: []*tunnelv1.EgressRule{{Domain: "api.github.com", Action: ActionAllow, Ports: []uint32{443}, Platform: true}}},
		{Rules: []*tunnelv1.EgressRule{{Domain: "api.github.com", Action: ActionAllow, Ports: []uint32{443}, ExpiresAtUnix: nowFn().Add(time.Minute).Unix()}}},
		{Rules: []*tunnelv1.EgressRule{{Cidr: "10.0.0.0/24", Action: ActionAllow, Ports: []uint32{443}}}},
	}
	baseDigest := digestEgressRules(rules)
	for i, v := range variants {
		if digestEgressRules(v) == baseDigest {
			t.Fatalf("variant %d collided with base digest", i)
		}
	}

	expRule := &tunnelv1.EgressRule{
		Domain:        "api.github.com",
		Action:        ActionAllow,
		Ports:         []uint32{443},
		ExpiresAtUnix: nowFn().Add(10 * time.Second).Unix(),
	}
	if err := te.SetPolicy("ins_1", flowMessage("ins_1", expRule)); err != nil {
		t.Fatal(err)
	}
	stream := startFlow(t, func(c net.Conn) {
		te.Serve(context.Background(), "ins_1", TunnelModeConnect, 0, c)
	}, "api.github.com", false, false, 200)
	stream.echo(t, "ok")

	advance(11 * time.Second)
	if err := te.SetPolicy("ins_1", flowMessage("ins_1", expRule)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stream.done:
	case <-time.After(2 * time.Second):
		t.Fatal("expired rule flow was not revoked on unchanged-digest SetPolicy")
	}

	invalid := flowMessage("ins_1", &tunnelv1.EgressRule{Cidr: "169.254.169.254/32", Action: ActionAllow})
	if err := te.SetPolicy("ins_1", invalid); err == nil {
		t.Fatal("metadata CIDR allow rule must fail validation")
	}

	for i := range maxMatcherCacheEntries + 100 {
		r := &tunnelv1.EgressRules{Rules: []*tunnelv1.EgressRule{{
			Domain: fmt.Sprintf("d%d.example.com", i),
			Action: ActionAllow,
			Ports:  []uint32{443},
		}}}
		if _, err := te.compileCachedRules(r); err != nil {
			t.Fatal(err)
		}
	}
	te.matcherMu.RLock()
	cacheLen := len(te.matcherCache)
	te.matcherMu.RUnlock()
	if cacheLen > maxMatcherCacheEntries {
		t.Fatalf("matcherCache size %d exceeded bound %d", cacheLen, maxMatcherCacheEntries)
	}
}

func TestActiveFlows1000SimultaneousRevocationNoLeaks(t *testing.T) {
	const nFlows = 1000
	for _, mode := range []string{"SetPolicy", "Tables.Set"} {
		t.Run(mode, func(t *testing.T) {
			runtime.GC()
			time.Sleep(20 * time.Millisecond)
			baseG := runtime.NumGoroutine()

			te := NewTunnelEgress(TunnelEgressConfig{
				BlockPrivate: true,
				Logger:       slog.New(slog.DiscardHandler),
				Now:          time.Now,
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
			defer te.Close()

			var tables *Tables
			client := Client{IP: loopback, InstanceID: "ins_1", TenantID: "t1", ProjectID: "p1", Policy: "p"}
			if mode == "SetPolicy" {
				if err := te.SetPolicy("ins_1", flowMessage("ins_1", flowRule("api.github.com"))); err != nil {
					t.Fatal(err)
				}
			} else {
				tables = &Tables{}
				te.proxy.Tables = tables
				tbl, err := NewTable(PolicyFile{
					Instances: []Client{client},
					Policies: map[string]Policy{
						"p": {Rules: []Rule{{Domain: "api.github.com", Ports: []uint16{443}, Action: ActionAllow}}},
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				tables.Set(tbl)
			}

			var serveWg sync.WaitGroup
			clients := make([]net.Conn, nFlows)
			ready := make(chan error, nFlows)
			for i := range nFlows {
				c, s := net.Pipe()
				clients[i] = c
				serveWg.Add(1)
				go func(sc net.Conn) {
					defer serveWg.Done()
					defer func() { _ = sc.Close() }()
					if mode == "SetPolicy" {
						te.Serve(context.Background(), "ins_1", TunnelModeConnect, 0, sc)
					} else {
						te.proxy.handleConnect(context.Background(), sourceConn{Conn: sc, source: loopback})
					}
				}(s)
				go func(cc net.Conn) {
					if _, err := io.WriteString(cc, "CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\n\r\n"); err != nil {
						ready <- err
						return
					}
					var buf [64]byte
					n, err := cc.Read(buf[:])
					if err != nil || !strings.Contains(string(buf[:n]), "200") {
						ready <- fmt.Errorf("connect response: %q (%v)", buf[:n], err)
						return
					}
					ready <- nil
				}(c)
			}
			for range nFlows {
				if err := <-ready; err != nil {
					t.Fatal(err)
				}
			}

			te.proxy.sweeper.mu.Lock()
			tracked := te.proxy.sweeper.total
			running := te.proxy.sweeper.running
			te.proxy.sweeper.mu.Unlock()
			if tracked != nFlows || !running {
				t.Fatalf("sweeper state: tracked=%d running=%v, want %d/true", tracked, running, nFlows)
			}

			startRevoke := time.Now()
			if mode == "SetPolicy" {
				if err := te.SetPolicy("ins_1", flowMessage("ins_1")); err != nil {
					t.Fatal(err)
				}
			} else {
				emptyTbl, err := NewTable(PolicyFile{})
				if err != nil {
					t.Fatal(err)
				}
				tables.Set(emptyTbl)
			}

			done := make(chan struct{})
			go func() {
				serveWg.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for %d revoked flows to close", nFlows)
			}
			if elapsed := time.Since(startRevoke); elapsed > 2*time.Second {
				t.Fatalf("revoking %d flows took %v, expected immediate close", nFlows, elapsed)
			}
			for _, c := range clients {
				_ = c.Close()
			}

			te.proxy.sweeper.mu.Lock()
			afterTracked := te.proxy.sweeper.total
			afterRunning := te.proxy.sweeper.running
			te.proxy.sweeper.mu.Unlock()
			if afterTracked != 0 || afterRunning {
				t.Fatalf("sweeper leaked after all flows closed: tracked=%d running=%v", afterTracked, afterRunning)
			}

			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				runtime.GC()
				if runtime.NumGoroutine() <= baseG+10 {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if got := runtime.NumGoroutine(); got > baseG+10 {
				t.Fatalf("goroutine count after revoking %d flows = %d (baseline %d)", nFlows, got, baseG)
			}
		})
	}
}

func TestConnectFastPathBadConditionsAndEquivalence(t *testing.T) {
	cases := []struct {
		name           string
		raw            string
		wantOK         bool
		wantStatus     int
		wantHost       string
		wantPort       uint16
		wantPublicOnly bool
		wantTrailing   string
	}{
		{
			name:     "standard_connect",
			raw:      "CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\n\r\n",
			wantOK:   true,
			wantHost: "api.github.com",
			wantPort: 443,
		},
		{
			name:     "no_host_header",
			raw:      "CONNECT api.github.com:443 HTTP/1.1\r\n\r\n",
			wantOK:   true,
			wantHost: "api.github.com",
			wantPort: 443,
		},
		{
			name:           "public_only_standard",
			raw:            "CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\nX-OpenGent-Egress-Public-Only: 1\r\n\r\n",
			wantOK:         true,
			wantHost:       "api.github.com",
			wantPort:       443,
			wantPublicOnly: true,
		},
		{
			name:           "public_only_lowercase_trimmed",
			raw:            "CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\nx-opengent-egress-public-only: \t 1 \t\r\n\r\n",
			wantOK:         true,
			wantHost:       "api.github.com",
			wantPort:       443,
			wantPublicOnly: true,
		},
		{
			name:           "public_only_uppercase_second_header",
			raw:            "CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\nX-OPENGENT-EGRESS-PUBLIC-ONLY: 0\r\nX-OPENGENT-EGRESS-PUBLIC-ONLY: 1\r\n\r\n",
			wantOK:         true,
			wantHost:       "api.github.com",
			wantPort:       443,
			wantPublicOnly: true,
		},
		{
			name:           "public_only_spoofed_10",
			raw:            "CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\nX-OpenGent-Egress-Public-Only: 10\r\n\r\n",
			wantOK:         true,
			wantHost:       "api.github.com",
			wantPort:       443,
			wantPublicOnly: false,
		},
		{
			name:           "public_only_spoofed_comma",
			raw:            "CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\nX-OpenGent-Egress-Public-Only: 1, 1\r\n\r\n",
			wantOK:         true,
			wantHost:       "api.github.com",
			wantPort:       443,
			wantPublicOnly: false,
		},
		{
			name:         "pipelined_trailing_bytes",
			raw:          "CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\n\r\n\x16\x03\x01hello",
			wantOK:       true,
			wantHost:     "api.github.com",
			wantPort:     443,
			wantTrailing: "\x16\x03\x01hello",
		},
		{
			name:     "ipv6_literal_target",
			raw:      "CONNECT [2001:db8::1]:443 HTTP/1.1\r\nHost: [2001:db8::1]:443\r\n\r\n",
			wantOK:   true,
			wantHost: "2001:db8::1",
			wantPort: 443,
		},
		{
			name:       "non_connect_get",
			raw:        "GET / HTTP/1.1\r\nHost: api.github.com\r\n\r\n",
			wantOK:     true,
			wantStatus: http.StatusMethodNotAllowed,
		},
		{
			name:       "bad_port_zero",
			raw:        "CONNECT api.github.com:0 HTTP/1.1\r\nHost: api.github.com:0\r\n\r\n",
			wantOK:     true,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "bad_port_overflow",
			raw:        "CONNECT api.github.com:65536 HTTP/1.1\r\nHost: api.github.com:65536\r\n\r\n",
			wantOK:     true,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "missing_port",
			raw:        "CONNECT api.github.com HTTP/1.1\r\nHost: api.github.com\r\n\r\n",
			wantOK:     true,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:     "host_mismatch_falls_back_to_net_http",
			raw:      "CONNECT api.github.com:443 HTTP/1.1\r\nHost: evil.example.com:8443\r\n\r\n",
			wantOK:   true,
			wantHost: "api.github.com",
			wantPort: 443,
		},
		{
			name:     "smuggling_transfer_encoding_falls_back",
			raw:      "CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\nTransfer-Encoding: chunked\r\n\r\n",
			wantOK:   true,
			wantHost: "api.github.com",
			wantPort: 443,
		},
		{
			name:     "smuggling_content_length_falls_back",
			raw:      "CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\nContent-Length: 0\r\n\r\n",
			wantOK:   true,
			wantHost: "api.github.com",
			wantPort: 443,
		},
		{
			name:   "smuggling_invalid_header_name_rejected",
			raw:    "CONNECT api.github.com:443 HTTP/1.1\r\nBad\x00Header: x\r\n\r\n",
			wantOK: false,
		},
		{
			name:   "smuggling_control_char_in_target_rejected",
			raw:    "CONNECT api.github.com:443\x00 HTTP/1.1\r\nHost: api.github.com:443\r\n\r\n",
			wantOK: false,
		},
		{
			name:     "smuggling_obs_fold_falls_back_to_net_http",
			raw:      "CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\n continued\r\n\r\n",
			wantOK:   true,
			wantHost: "api.github.com",
			wantPort: 443,
		},
		{
			name:   "smuggling_no_colon_header_rejected",
			raw:    "CONNECT api.github.com:443 HTTP/1.1\r\nNoColonHeader\r\n\r\n",
			wantOK: false,
		},
		{
			name:   "truncated_request",
			raw:    "CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\n",
			wantOK: false,
		},
		{
			name:   "oversized_headers_over_32kib",
			raw:    "CONNECT api.github.com:443 HTTP/1.1\r\nX-Pad: " + strings.Repeat("a", maxSniffBytes+100) + "\r\n\r\n",
			wantOK: false,
		},
		{
			name:   "empty",
			raw:    "",
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := readConnectRequest(scriptConn{r: strings.NewReader(tc.raw)})
			if got.cb != nil {
				defer putConnectBuf(got.cb)
			}
			if ok != tc.wantOK {
				t.Fatalf("readConnectRequest ok = %v, want %v (got=%+v)", ok, tc.wantOK, got)
			}
			if !ok {
				return
			}
			if got.status != tc.wantStatus {
				t.Fatalf("status = %d, want %d", got.status, tc.wantStatus)
			}
			if got.status != 0 {
				return
			}
			if got.host != tc.wantHost || got.port != tc.wantPort || got.publicOnly != tc.wantPublicOnly {
				t.Fatalf("got (%q, %d, publicOnly=%v), want (%q, %d, publicOnly=%v)",
					got.host, got.port, got.publicOnly, tc.wantHost, tc.wantPort, tc.wantPublicOnly)
			}
			if string(got.trailing) != tc.wantTrailing {
				t.Fatalf("trailing = %q, want %q", got.trailing, tc.wantTrailing)
			}

			refBr := bufio.NewReaderSize(io.LimitReader(strings.NewReader(tc.raw), maxSniffBytes), 4096)
			refReq, refErr := http.ReadRequest(refBr)
			if refErr != nil {
				t.Fatalf("net/http.ReadRequest disagreed (err=%v) while fast path succeeded", refErr)
			}
			refHost, refPortStr, _ := net.SplitHostPort(refReq.Host)
			if refHost != got.host || refPortStr != fmt.Sprintf("%d", got.port) {
				t.Fatalf("disagreed with net/http: fast=(%s:%d) ref=(%s:%s)", got.host, got.port, refHost, refPortStr)
			}
		})
	}
}

func TestSniffHostPooledBadConditionsAndReplay(t *testing.T) {
	hello13 := tls13ClientHello(t, "api.github.com")
	hello12 := clientHello(t, "raw.githubusercontent.com")
	frag1 := wrapTLSRecords(hello13[5:], 1)
	frag32 := wrapTLSRecords(hello13[5:], 32)
	withTrailing := append(bytes.Clone(hello13), []byte("EARLY-APP-DATA")...)
	oversized := append([]byte{0x16, 0x03, 0x01, 0x40, 0x01}, make([]byte, maxSniffBytes+1024)...)

	cases := []struct {
		name     string
		raw      []byte
		wantHost string
	}{
		{"tls13", hello13, "api.github.com"},
		{"tls12", hello12, "raw.githubusercontent.com"},
		{"frag_1B", frag1, "api.github.com"},
		{"frag_32B", frag32, "api.github.com"},
		{"trailing_bytes", withTrailing, "api.github.com"},
		{"truncated", hello13[:len(hello13)/2], ""},
		{"oversized_record", oversized, ""},
		{"http_get", []byte("GET /v1 HTTP/1.1\r\nHost: api.example.com\r\n\r\n"), "api.example.com"},
		{"http_connect_rejected_in_transparent", []byte("CONNECT api.example.com:443 HTTP/1.1\r\nHost: api.example.com:443\r\n\r\n"), ""},
		{"garbage", []byte("SSH-2.0-OpenSSH_9.6\r\n"), ""},
		{"empty", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host, prefix, sb := sniffHostPooled(scriptConn{r: bytes.NewReader(tc.raw)})
			if sb != nil {
				prefix = bytes.Clone(prefix)
				putTLSSniffBuf(sb)
			}
			if host != tc.wantHost {
				t.Fatalf("sniffHostPooled host = %q, want %q", host, tc.wantHost)
			}
			if len(prefix) > maxSniffBytes {
				t.Fatalf("prefix len %d > maxSniffBytes %d", len(prefix), maxSniffBytes)
			}
			if !bytes.HasPrefix(tc.raw, prefix) {
				t.Fatalf("prefix is not a wire prefix of input")
			}
			if tc.name == "trailing_bytes" && !bytes.Equal(prefix, withTrailing) {
				t.Fatalf("trailing bytes were not preserved in prefix")
			}
		})
	}
}

func TestGuardedDialerAllowedPrivateCIDRs1000AndLazyInit(t *testing.T) {
	cidrs := make([]netip.Prefix, 0, 1002)
	for i := range 1000 {
		b2 := byte((i / 256) % 256)
		b3 := byte(i % 256)
		cidrs = append(cidrs, netip.PrefixFrom(netip.AddrFrom4([4]byte{10, b2, b3, 0}), 24))
	}
	cidrs = append(cidrs,
		netip.MustParsePrefix("fd12:3456:789a::/48"),
		netip.MustParsePrefix("172.20.5.9/32"),
	)
	hosts := []string{"SVC-001.Internal.Corp.", "svc-099.internal.corp"}

	directDialer := &GuardedDialer{
		BlockLoopback:       true,
		BlockDNSLoopback:    true,
		BlockPrivate:        true,
		AllowedPrivateCIDRs: cidrs,
		AllowedPrivateHosts: hosts,
	}
	transportDialer := GuardTransportWithOptions(nil, nil, GuardOptions{
		BlockLoopback:       true,
		BlockDNSLoopback:    true,
		BlockPrivate:        true,
		AllowedPrivateCIDRs: cidrs,
		AllowedPrivateHosts: hosts,
	}).(*guardedTransport).dialer

	for name, d := range map[string]*GuardedDialer{"lazy_direct": directDialer, "eager_transport": transportDialer} {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				ip   string
				want bool
			}{
				{"10.0.0.1", true},
				{"10.3.231.254", true},
				{"10.3.232.1", false},
				{"10.99.0.1", false},
				{"172.20.5.9", true},
				{"172.20.5.10", false},
				{"fd12:3456:789a::42", true},
				{"fd12:3456:789b::1", false},
				{"::ffff:10.3.231.5", true},
				{"169.254.169.254", false},
				{"127.0.0.1", false},
				{"::1", false},
			} {
				if got := d.isAllowedPrivateAddr(netip.MustParseAddr(tc.ip)); got != tc.want {
					t.Errorf("isAllowedPrivateAddr(%s) = %v, want %v", tc.ip, got, tc.want)
				}
			}
			for _, tc := range []struct {
				host string
				want bool
			}{
				{"svc-001.internal.corp", true},
				{"SVC-001.INTERNAL.CORP.", true},
				{"svc-099.internal.corp", true},
				{"unknown.internal.corp", false},
				{"localhost", false},
				{"metadata.google.internal", false},
			} {
				if got := d.isAllowedPrivateHost(tc.host); got != tc.want {
					t.Errorf("isAllowedPrivateHost(%q) = %v, want %v", tc.host, got, tc.want)
				}
			}
		})
	}
}
