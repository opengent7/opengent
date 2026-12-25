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

func TestRejectUnknownConnectBodyAndConcurrentPoolReuse(t *testing.T) {
	p := &Proxy{SniffTimeout: 500 * time.Millisecond}

	cases := []struct {
		name       string
		raw        string
		wantStatus int
	}{
		{
			name:       "standard_connect",
			raw:        "CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\n\r\n",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "nonzero_content_length",
			raw:        "POST / HTTP/1.1\r\nHost: api.github.com\r\nContent-Length: 16\r\n\r\n0123456789abcdef",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "chunked_body",
			raw:        "POST / HTTP/1.1\r\nHost: api.github.com\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nhello\r\n6\r\n world\r\n0\r\n\r\n",
			wantStatus: http.StatusForbidden,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, server := net.Pipe()
			defer func() { _ = client.Close() }()
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer func() { _ = server.Close() }()
				p.RejectUnknownConnect(server)
			}()
			go func() {
				_, _ = io.WriteString(client, tc.raw)
			}()
			_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
			resp, err := http.ReadResponse(bufio.NewReader(client), &http.Request{Method: http.MethodConnect})
			if err != nil {
				t.Fatalf("read 403 response: %v", err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.wantStatus)
			}
			<-done
		})
	}

	t.Run("stalled_body_bounded_by_deadline", func(t *testing.T) {
		shortProxy := &Proxy{SniffTimeout: 40 * time.Millisecond}
		client, server := net.Pipe()
		defer func() { _ = client.Close() }()
		done := make(chan struct{})
		start := time.Now()
		go func() {
			defer close(done)
			defer func() { _ = server.Close() }()
			shortProxy.RejectUnknownConnect(server)
		}()
		_, _ = io.WriteString(client, "POST / HTTP/1.1\r\nHost: api.github.com\r\nContent-Length: 1000\r\n\r\npart")
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("RejectUnknownConnect stalled beyond SniffTimeout on truncated body")
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("RejectUnknownConnect took %v, expected bounded by SniffTimeout", elapsed)
		}
	})

	t.Run("concurrent_pool_reuse_race", func(t *testing.T) {
		var wg sync.WaitGroup
		errCh := make(chan error, 64*8)
		for g := range 64 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := range 8 {
					tc := cases[(id+i)%len(cases)]
					client, server := net.Pipe()
					done := make(chan struct{})
					go func() {
						defer close(done)
						defer func() { _ = server.Close() }()
						p.RejectUnknownConnect(server)
					}()
					go func() {
						_, _ = io.WriteString(client, tc.raw)
					}()
					_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))
					resp, err := http.ReadResponse(bufio.NewReader(client), &http.Request{Method: http.MethodConnect})
					_ = client.Close()
					<-done
					if err != nil {
						errCh <- fmt.Errorf("%s: %w", tc.name, err)
						return
					}
					_ = resp.Body.Close()
					if resp.StatusCode != http.StatusForbidden {
						errCh <- fmt.Errorf("%s: status %d", tc.name, resp.StatusCode)
						return
					}
				}
			}(g)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}
	})
}

type blockingCloseConn struct {
	net.Conn
	startedOnce sync.Once
	started     chan struct{}
	release     <-chan struct{}
	closed      atomic.Bool
}

func (c *blockingCloseConn) Close() error {
	c.startedOnce.Do(func() { close(c.started) })
	<-c.release
	c.closed.Store(true)
	return c.Conn.Close()
}

type trackedCloseConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func newTrackedCloseConn(c net.Conn) *trackedCloseConn {
	return &trackedCloseConn{Conn: c, closed: make(chan struct{})}
}

func (c *trackedCloseConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { close(c.closed) })
	return err
}

func TestCloseRevokedFlowsBlockingClientDoesNotStallOthersOrSweeper(t *testing.T) {
	t.Run("same_batch_upstreams_and_fast_clients_close_immediately", func(t *testing.T) {
		release := make(chan struct{})
		blockStarted := make(chan struct{})
		defer func() {
			select {
			case <-release:
			default:
				close(release)
			}
		}()

		const n = 10
		upstreams := make([]*trackedCloseConn, n)
		fastClients := make([]*trackedCloseConn, 0, n-1)
		revoked := make([]revokedFlow, n)

		for i := range n {
			u1, u2 := net.Pipe()
			defer func() { _ = u2.Close() }()
			upstreams[i] = newTrackedCloseConn(u1)

			c1, c2 := net.Pipe()
			defer func() { _ = c2.Close() }()
			var cli net.Conn
			if i == 0 {
				cli = &blockingCloseConn{Conn: c1, started: blockStarted, release: release}
			} else {
				tc := newTrackedCloseConn(c1)
				fastClients = append(fastClients, tc)
				cli = tc
			}
			revoked[i] = revokedFlow{upstream: upstreams[i], client: cli}
		}

		start := time.Now()
		closeRevokedFlows(revoked)
		if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
			t.Fatalf("closeRevokedFlows blocked for %v on slow client.Close()", elapsed)
		}

		for i, up := range upstreams {
			select {
			case <-up.closed:
			default:
				t.Fatalf("upstream %d was not closed synchronously before return", i)
			}
		}
		for i, fc := range fastClients {
			select {
			case <-fc.closed:
			case <-time.After(200 * time.Millisecond):
				t.Fatalf("fast client %d stalled behind blocking client.Close()", i+1)
			}
		}
		select {
		case <-blockStarted:
		case <-time.After(200 * time.Millisecond):
			t.Fatal("blocking client.Close() was never invoked")
		}
		close(release)
	})

	t.Run("shared_sweeper_not_stalled_by_blocking_client_close", func(t *testing.T) {
		var nowUnix atomic.Int64
		nowUnix.Store(time.Unix(1_700_000_000, 0).UnixNano())
		nowFn := func() time.Time { return time.Unix(0, nowUnix.Load()) }

		release := make(chan struct{})
		blockStarted := make(chan struct{})
		defer func() {
			select {
			case <-release:
			default:
				close(release)
			}
		}()

		var upMu sync.Mutex
		upstreams := map[string]*trackedCloseConn{}
		te := NewTunnelEgress(TunnelEgressConfig{
			BlockPrivate: true,
			Logger:       slog.New(slog.DiscardHandler),
			Now:          nowFn,
			Resolve: func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
			},
			Dial: func(_ context.Context, _, _ string) (net.Conn, error) {
				c1, c2 := net.Pipe()
				go func() {
					defer func() { _ = c2.Close() }()
					_, _ = io.Copy(io.Discard, c2)
				}()
				tc := newTrackedCloseConn(c1)
				upMu.Lock()
				upstreams[fmt.Sprintf("%d", len(upstreams))] = tc
				upMu.Unlock()
				return tc, nil
			},
		})
		defer te.Close()

		exp := nowFn().Add(5 * time.Second).Unix()
		r1 := &tunnelv1.EgressRule{Domain: "api.github.com", Action: ActionAllow, Ports: []uint32{443}, ExpiresAtUnix: exp}
		if err := te.SetPolicy("ins_block", flowMessage("ins_block", r1)); err != nil {
			t.Fatal(err)
		}
		if err := te.SetPolicy("ins_other", flowMessage("ins_other", r1)); err != nil {
			t.Fatal(err)
		}

		cBlock, sBlock := net.Pipe()
		defer func() { _ = cBlock.Close() }()
		wrappedBlock := &blockingCloseConn{Conn: sBlock, started: blockStarted, release: release}
		doneBlock := make(chan struct{})
		go func() {
			defer close(doneBlock)
			te.Serve(context.Background(), "ins_block", TunnelModeConnect, 0, wrappedBlock)
		}()
		_, _ = io.WriteString(cBlock, "CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\n\r\n")
		var respBuf [64]byte
		if n, err := cBlock.Read(respBuf[:]); err != nil || !strings.Contains(string(respBuf[:n]), "200") {
			t.Fatalf("ins_block connect: %q (%v)", respBuf[:n], err)
		}

		cOther, sOther := net.Pipe()
		defer func() { _ = cOther.Close() }()
		doneOther := make(chan struct{})
		go func() {
			defer close(doneOther)
			defer func() { _ = sOther.Close() }()
			te.Serve(context.Background(), "ins_other", TunnelModeConnect, 0, sOther)
		}()
		_, _ = io.WriteString(cOther, "CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\n\r\n")
		if n, err := cOther.Read(respBuf[:]); err != nil || !strings.Contains(string(respBuf[:n]), "200") {
			t.Fatalf("ins_other connect: %q (%v)", respBuf[:n], err)
		}

		nowUnix.Add(int64(10 * time.Second))
		sweepStart := time.Now()
		te.proxy.sweeper.sweep(te.proxy)
		if elapsed := time.Since(sweepStart); elapsed > 100*time.Millisecond {
			t.Fatalf("shared sweeper stalled for %v on blocking client.Close()", elapsed)
		}

		select {
		case <-doneOther:
		case <-time.After(300 * time.Millisecond):
			t.Fatal("ins_other flow did not close promptly while ins_block client.Close() blocked")
		}
		select {
		case <-blockStarted:
		case <-time.After(300 * time.Millisecond):
			t.Fatal("ins_block client.Close() was not started by sweeper")
		}
		close(release)
		select {
		case <-doneBlock:
		case <-time.After(2 * time.Second):
			t.Fatal("ins_block did not exit after release")
		}
	})
}

func TestNewTunnelEgressPublicOnlyDualStackAAAARejection(t *testing.T) {
	defaultTE := NewTunnelEgress(TunnelEgressConfig{BlockPrivate: true, Logger: slog.New(slog.DiscardHandler)})
	defer defaultTE.Close()
	if defaultTE.proxy.Resolve == nil || defaultTE.proxy.ResolveAll == nil {
		t.Fatalf("NewTunnelEgress default constructor must wire both Resolve and ResolveAll (Resolve=%v ResolveAll=%v)",
			defaultTE.proxy.Resolve != nil, defaultTE.proxy.ResolveAll != nil)
	}

	dualCases := []struct {
		name      string
		host      string
		aaaa      string
		wantAllow bool
	}{
		{"private_ula_aaaa", "ula.example.com", "fd12:3456::1", false},
		{"metadata_v6_aaaa", "meta6.example.com", "fd00:ec2::254", false},
		{"link_local_aaaa", "ll.example.com", "fe80::1", false},
		{"loopback_aaaa", "lo6.example.com", "::1", false},
		{"v4mapped_private_aaaa", "mapped.example.com", "::ffff:10.0.0.5", false},
		{"public_dual_stack", "pub.example.com", "2606:2800:220:1:248:1893:25c8:1946", true},
	}

	v4Map := map[string][]netip.Addr{}
	allMap := map[string][]netip.Addr{}
	for _, tc := range dualCases {
		v4Map[tc.host] = []netip.Addr{netip.MustParseAddr("140.82.112.3")}
		allMap[tc.host] = []netip.Addr{netip.MustParseAddr("140.82.112.3"), netip.MustParseAddr(tc.aaaa)}
	}

	te := NewTunnelEgress(TunnelEgressConfig{
		BlockPrivate: true,
		Logger:       slog.New(slog.DiscardHandler),
		Now:          func() time.Time { return now },
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			return v4Map[host], nil
		},
		ResolveAll: func(_ context.Context, host string) ([]netip.Addr, error) {
			return allMap[host], nil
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

	if err := te.SetPolicy("ins_1", flowMessage("ins_1", flowRule("*.example.com"))); err != nil {
		t.Fatal(err)
	}

	doConnect := func(host string, publicOnly bool) *http.Response {
		t.Helper()
		client, server := net.Pipe()
		defer func() { _ = client.Close() }()
		go func() {
			defer func() { _ = server.Close() }()
			te.Serve(context.Background(), "ins_1", TunnelModeConnect, 0, server)
		}()
		hdr := ""
		if publicOnly {
			hdr = HeaderPublicOnly + ": 1\r\n"
		}
		go func() {
			_, _ = fmt.Fprintf(client, "CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n%s\r\n", host, host, hdr)
		}()
		_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
		resp, err := http.ReadResponse(bufio.NewReader(client), &http.Request{Method: http.MethodConnect})
		if err != nil {
			t.Fatalf("%s (publicOnly=%v) read response: %v", host, publicOnly, err)
		}
		_ = resp.Body.Close()
		return resp
	}

	for _, tc := range dualCases {
		t.Run(tc.name, func(t *testing.T) {
			normalResp := doConnect(tc.host, false)
			if normalResp.StatusCode != http.StatusOK {
				t.Fatalf("normal CONNECT to %s = %d, want 200", tc.host, normalResp.StatusCode)
			}
			strictResp := doConnect(tc.host, true)
			if tc.wantAllow {
				if strictResp.StatusCode != http.StatusOK || strictResp.Header.Get(HeaderPublicOnly) != HeaderPublicOnlyEnforced {
					t.Fatalf("public dual-stack %s: status=%d header=%q, want 200/enforced",
						tc.host, strictResp.StatusCode, strictResp.Header.Get(HeaderPublicOnly))
				}
				return
			}
			if strictResp.StatusCode != http.StatusForbidden {
				t.Fatalf("publicOnly CONNECT to %s (AAAA=%s) = %d, want 403", tc.host, tc.aaaa, strictResp.StatusCode)
			}
			if got := strictResp.Header.Get(HeaderPublicOnly); got != "" {
				t.Fatalf("rejected publicOnly response must not emit %s header, got %q", HeaderPublicOnly, got)
			}
			if _, cached := te.proxy.cachedProxyAddrs(proxyDNSKey{host: tc.host, all: true}, now); cached {
				t.Fatalf("rejected dual-stack host %s must not be cached under publicOnly key", tc.host)
			}
		})
	}

	for _, disableCache := range []bool{false, true} {
		for _, warmIPv4 := range []bool{false, true} {
			name := fmt.Sprintf("ResolveAll_nil/disableCache=%v/warmIPv4=%v", disableCache, warmIPv4)
			t.Run(name, func(t *testing.T) {
				var calls atomic.Int32
				noAllProxy := &Proxy{
					BlockPrivate:    true,
					DisableDNSCache: disableCache,
					Resolve: func(context.Context, string) ([]netip.Addr, error) {
						calls.Add(1)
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
					Report:       discardReporter{},
					Now:          func() time.Time { return now },
					Logger:       slog.New(slog.DiscardHandler),
					DialTimeout:  time.Second,
					SniffTimeout: time.Second,
				}
				defer noAllProxy.Close()

				pol := Policy{Rules: []Rule{{Domain: "sep.example.com", Ports: []uint16{443}, Action: ActionAllow}}}
				fp := newFlowPolicy(Client{InstanceID: "ins_1"}, pol.Compile(), time.Time{})
				if warmIPv4 {
					f, _, ok := noAllProxy.connectTarget(context.Background(), fp, "sep.example.com", 443, false)
					if !ok {
						t.Fatal("warm ip4 connectTarget failed")
					}
					f.close()
				}
				callsBefore := calls.Load()

				client, server := net.Pipe()
				defer func() { _ = client.Close() }()
				go func() {
					defer func() { _ = server.Close() }()
					noAllProxy.connectWithMatcher(context.Background(), server, fp)
				}()
				go func() {
					_, _ = fmt.Fprintf(client, "CONNECT sep.example.com:443 HTTP/1.1\r\nHost: sep.example.com:443\r\n%s: 1\r\n\r\n", HeaderPublicOnly)
				}()
				_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
				resp, err := http.ReadResponse(bufio.NewReader(client), &http.Request{Method: http.MethodConnect})
				if err != nil {
					t.Fatalf("read response: %v", err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusForbidden {
					t.Fatalf("publicOnly with ResolveAll==nil status = %d, want 403", resp.StatusCode)
				}
				if got := resp.Header.Get(HeaderPublicOnly); got != "" {
					t.Fatalf("publicOnly with ResolveAll==nil must not emit %s header, got %q", HeaderPublicOnly, got)
				}
				if calls.Load() != callsBefore {
					t.Fatalf("publicOnly with ResolveAll==nil must not fall back to Resolve (calls %d -> %d)", callsBefore, calls.Load())
				}
				if _, cached := noAllProxy.cachedProxyAddrs(proxyDNSKey{host: "sep.example.com", all: true}, now); cached {
					t.Fatal("publicOnly with ResolveAll==nil must not populate all:true cache")
				}
			})
		}
	}
}

func TestProxyCloseFailClosedRevokesActiveAndRejectsNew(t *testing.T) {
	t.Run("revokes_existing_and_rejects_subsequent", func(t *testing.T) {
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
					_, _ = io.Copy(c2, c2)
				}()
				return c1, nil
			},
		})
		if err := te.SetPolicy("ins_1", flowMessage("ins_1", flowRule("api.github.com"))); err != nil {
			t.Fatal(err)
		}
		if err := te.SetPolicy("ins_2", flowMessage("ins_2", flowRule("api.github.com"))); err != nil {
			t.Fatal(err)
		}

		const perInstance = 10
		streams := make([]flowStream, 0, perInstance*2)
		for _, id := range []string{"ins_1", "ins_2"} {
			for range perInstance {
				s := startFlow(t, func(c net.Conn) {
					te.Serve(context.Background(), id, TunnelModeConnect, 0, c)
				}, "api.github.com", false, false, 200)
				s.echo(t, "alive")
				streams = append(streams, s)
			}
		}

		te.Close()

		for i, s := range streams {
			select {
			case <-s.done:
			case <-time.After(2 * time.Second):
				t.Fatalf("active flow %d survived Proxy.Close()", i)
			}
		}

		te.proxy.sweeper.mu.Lock()
		running := te.proxy.sweeper.running
		closed := te.proxy.sweeper.closed
		te.proxy.sweeper.mu.Unlock()
		if running || !closed {
			t.Fatalf("after Close(): running=%v closed=%v, want false/true", running, closed)
		}

		startFlow(t, func(c net.Conn) {
			te.Serve(context.Background(), "ins_1", TunnelModeConnect, 0, c)
		}, "api.github.com", false, false, 403)

		te.proxy.sweeper.mu.Lock()
		afterRunning := te.proxy.sweeper.running
		afterTotal := te.proxy.sweeper.total
		te.proxy.sweeper.mu.Unlock()
		if afterRunning || afterTotal != 0 {
			t.Fatalf("new flow tracked after Close(): running=%v total=%d", afterRunning, afterTotal)
		}
	})

	t.Run("concurrent_attach_and_close_race", func(t *testing.T) {
		for range 10 {
			p := &Proxy{
				BlockPrivate: true,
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
				Report:       discardReporter{},
				Now:          time.Now,
				Logger:       slog.New(slog.DiscardHandler),
				DialTimeout:  time.Second,
				SniffTimeout: time.Second,
			}
			fp := newFlowPolicy(
				Client{InstanceID: "ins_1"},
				Policy{Rules: []Rule{{Domain: "api.github.com", Ports: []uint16{443}, Action: ActionAllow}}}.Compile(),
				time.Time{},
			)

			start := make(chan struct{})
			var wg sync.WaitGroup
			for range 24 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					for range 4 {
						f, up, ok := p.connectTarget(context.Background(), fp, "api.github.com", 443, false)
						if !ok {
							continue
						}
						cli, peer := net.Pipe()
						attached := f.attachClient(context.Background(), cli)
						if attached {
							_ = peer.Close()
							_ = up.Close()
						} else {
							_ = peer.Close()
						}
						f.close()
					}
				}()
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				time.Sleep(time.Millisecond)
				p.Close()
			}()
			close(start)
			wg.Wait()

			p.sweeper.mu.Lock()
			remTotal := p.sweeper.total
			remRunning := p.sweeper.running
			p.sweeper.mu.Unlock()
			fp.mu.Lock()
			remActive := len(fp.active)
			fp.mu.Unlock()
			if remTotal != 0 || remRunning || remActive != 0 {
				t.Fatalf("post-Close residual state: total=%d running=%v active=%d", remTotal, remRunning, remActive)
			}
		}
	})
}

type chunkedReader struct {
	data  []byte
	chunk int
	off   int
}

func (r *chunkedReader) Read(p []byte) (int, error) {
	if r.off >= len(r.data) {
		return 0, io.EOF
	}
	n := min(len(p), r.chunk, len(r.data)-r.off)
	copy(p, r.data[r.off:r.off+n])
	r.off += n
	return n, nil
}

func TestConnectFallbackPreservesLargePreReadPayloads(t *testing.T) {
	fallbackHeaders := []struct {
		name string
		head string
	}{
		{"host_mismatch", "CONNECT api.github.com:443 HTTP/1.1\r\nHost: other.example.com:443\r\n\r\n"},
		{"transfer_encoding", "CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\nTransfer-Encoding: chunked\r\n\r\n"},
		{"obs_fold", "CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\n continued\r\n\r\n"},
	}
	payloadSizes := []int{4096, 8192, 16384, 24576}
	readModes := []struct {
		name      string
		chunkSize int
	}{
		{"single_large_read", 32768},
		{"chunk_5000", 5000},
		{"chunk_1500", 1500},
	}

	for _, fh := range fallbackHeaders {
		for _, sz := range payloadSizes {
			for _, rm := range readModes {
				t.Run(fmt.Sprintf("%s/%dB/%s", fh.name, sz, rm.name), func(t *testing.T) {
					payload := make([]byte, sz)
					for i := range payload {
						payload[i] = byte((i*31 + 7) & 0xff)
					}
					wire := append([]byte(fh.head), payload...)

					var forwarded bytes.Buffer
					p := &Proxy{
						BlockPrivate: true,
						Resolve: func(context.Context, string) ([]netip.Addr, error) {
							return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
						},
						Dial: func(context.Context, string, string) (net.Conn, error) {
							return scriptConn{r: bytes.NewReader(nil), w: &forwarded}, nil
						},
						Report:       discardReporter{},
						Now:          func() time.Time { return now },
						Logger:       slog.New(slog.DiscardHandler),
						SniffTimeout: time.Second,
						DialTimeout:  time.Second,
					}
					defer p.Close()

					pol := Policy{Rules: []Rule{{Domain: "api.github.com", Ports: []uint16{443}, Action: ActionAllow}}}
					fp := newFlowPolicy(Client{InstanceID: "ins_1"}, pol.Compile(), time.Time{})
					var clientOut bytes.Buffer
					conn := scriptConn{
						r: &chunkedReader{data: wire, chunk: rm.chunkSize},
						w: &clientOut,
					}
					p.connectWithMatcher(context.Background(), conn, fp)

					if !strings.HasPrefix(clientOut.String(), "HTTP/1.1 200 Connection Established\r\n") {
						t.Fatalf("unexpected CONNECT response: %q", clientOut.String())
					}
					if !bytes.Equal(forwarded.Bytes(), payload) {
						t.Fatalf("forwarded payload len=%d, want %d (mismatch at first diff)", forwarded.Len(), len(payload))
					}
				})
			}
		}
	}
}

func TestExtendUntilSamplesNowAfterLockAndRevokesExpired(t *testing.T) {
	for _, tc := range []struct {
		name        string
		ruleExpiry  time.Duration
		advanceWait time.Duration
	}{
		{"crosses_until_during_lock_wait", 0, tunnelPolicyLifetime + time.Second},
		{"crosses_rule_expiry_during_lock_wait", 10 * time.Second, 11 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var nowUnix atomic.Int64
			nowUnix.Store(time.Unix(1_700_000_000, 0).UnixNano())
			nowFn := func() time.Time { return time.Unix(0, nowUnix.Load()) }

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

			rule := flowRule("api.github.com")
			if tc.ruleExpiry > 0 {
				rule.ExpiresAtUnix = nowFn().Add(tc.ruleExpiry).Unix()
			}
			msg := flowMessage("ins_1", rule)
			if err := te.SetPolicy("ins_1", msg); err != nil {
				t.Fatal(err)
			}

			s := startFlow(t, func(c net.Conn) {
				te.Serve(context.Background(), "ins_1", TunnelModeConnect, 0, c)
			}, "api.github.com", false, false, 200)
			s.echo(t, "before")

			te.mu.RLock()
			fp := te.policies["ins_1"]
			te.mu.RUnlock()

			fp.mu.Lock()
			setErr := make(chan error, 1)
			go func() {
				setErr <- te.SetPolicy("ins_1", msg)
			}()
			time.Sleep(25 * time.Millisecond)
			nowUnix.Add(int64(tc.advanceWait))
			fp.mu.Unlock()

			if err := <-setErr; err != nil {
				t.Fatalf("SetPolicy failed: %v", err)
			}
			select {
			case <-s.done:
			case <-time.After(2 * time.Second):
				t.Fatal("expired flow survived SetPolicy after clock crossed expiry while waiting on fp.mu")
			}
		})
	}
}

func TestCloseRevokedFlowsGlobalConcurrencyCapAndDrain(t *testing.T) {
	runtime.GC()
	time.Sleep(20 * time.Millisecond)
	baseG := runtime.NumGoroutine()

	p := &Proxy{Logger: slog.New(slog.DiscardHandler)}
	defer p.Close()

	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()

	const (
		singleRevocations = 100
		batchCount        = 4
		batchSize         = 25
		totalFlows        = singleRevocations + batchCount*batchSize
	)

	upstreams := make([]*trackedCloseConn, 0, totalFlows)
	clients := make([]*blockingCloseConn, 0, totalFlows)
	makePair := func() revokedFlow {
		u1, u2 := net.Pipe()
		t.Cleanup(func() { _ = u2.Close() })
		up := newTrackedCloseConn(u1)
		c1, c2 := net.Pipe()
		t.Cleanup(func() { _ = c2.Close() })
		cli := &blockingCloseConn{Conn: c1, started: make(chan struct{}), release: release}
		upstreams = append(upstreams, up)
		clients = append(clients, cli)
		return revokedFlow{proxy: p, upstream: up, client: cli}
	}

	singles := make([]revokedFlow, singleRevocations)
	for i := range singles {
		singles[i] = makePair()
	}
	batches := make([][]revokedFlow, batchCount)
	for b := range batches {
		batch := make([]revokedFlow, batchSize)
		for i := range batch {
			batch[i] = makePair()
		}
		batches[b] = batch
	}

	var wg sync.WaitGroup
	start := time.Now()
	for i := range singles {
		wg.Add(1)
		go func(r revokedFlow) {
			defer wg.Done()
			closeRevokedFlows([]revokedFlow{r})
		}(singles[i])
	}
	for b := range batches {
		wg.Add(1)
		go func(batch []revokedFlow) {
			defer wg.Done()
			closeRevokedFlows(batch)
		}(batches[b])
	}
	wg.Wait()
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("concurrent closeRevokedFlows took %v, expected non-blocking", elapsed)
	}

	for i, up := range upstreams {
		select {
		case <-up.closed:
		default:
			t.Fatalf("upstream %d was not closed synchronously", i)
		}
	}

	time.Sleep(30 * time.Millisecond)
	p.sweeper.clientCloser.mu.Lock()
	activeWorkers := p.sweeper.clientCloser.workers
	p.sweeper.clientCloser.mu.Unlock()
	if activeWorkers > maxRevokeCloseWorkers {
		t.Fatalf("active close workers = %d, exceeded cap %d", activeWorkers, maxRevokeCloseWorkers)
	}
	if peakG := runtime.NumGoroutine(); peakG > baseG+maxRevokeCloseWorkers+16 {
		t.Fatalf("goroutine growth unbounded: peak=%d base=%d cap=%d", peakG, baseG, maxRevokeCloseWorkers)
	}

	close(release)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		p.sweeper.clientCloser.mu.Lock()
		w := p.sweeper.clientCloser.workers
		q := len(p.sweeper.clientCloser.queue)
		p.sweeper.clientCloser.mu.Unlock()
		if w == 0 && q == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	p.sweeper.clientCloser.mu.Lock()
	remW := p.sweeper.clientCloser.workers
	remQ := len(p.sweeper.clientCloser.queue)
	p.sweeper.clientCloser.mu.Unlock()
	if remW != 0 || remQ != 0 {
		t.Fatalf("clientCloser did not drain cleanly: workers=%d queue=%d", remW, remQ)
	}
	for i, cli := range clients {
		if !cli.closed.Load() {
			t.Fatalf("client %d was never closed", i)
		}
	}
}

func TestProxyCloseCancelsInFlightDialBeforeAttach(t *testing.T) {
	dialStarted := make(chan struct{})
	dialErr := make(chan error, 1)

	p := &Proxy{
		BlockPrivate: true,
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
		},
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			close(dialStarted)
			<-ctx.Done()
			err := ctx.Err()
			dialErr <- err
			return nil, err
		},
		Report:       discardReporter{},
		Now:          time.Now,
		Logger:       slog.New(slog.DiscardHandler),
		DialTimeout:  10 * time.Second,
		SniffTimeout: time.Second,
	}
	fp := newFlowPolicy(
		Client{InstanceID: "ins_1"},
		Policy{Rules: []Rule{{Domain: "api.github.com", Ports: []uint16{443}, Action: ActionAllow}}}.Compile(),
		time.Time{},
	)

	connectDone := make(chan bool, 1)
	go func() {
		f, _, ok := p.connectTarget(context.Background(), fp, "api.github.com", 443, false)
		if ok {
			f.close()
		}
		connectDone <- ok
	}()

	select {
	case <-dialStarted:
	case <-time.After(time.Second):
		t.Fatal("Dial did not start")
	}

	closeStart := time.Now()
	p.Close()

	select {
	case err := <-dialErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Dial err = %v, want context.Canceled", err)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("Proxy.Close() did not cancel in-flight Dial promptly")
	}
	if elapsed := time.Since(closeStart); elapsed > 200*time.Millisecond {
		t.Fatalf("in-flight Dial cancellation took %v, expected <200ms", elapsed)
	}

	select {
	case ok := <-connectDone:
		if ok {
			t.Fatal("connectTarget unexpectedly succeeded after Proxy.Close()")
		}
	case <-time.After(time.Second):
		t.Fatal("connectTarget did not return after Dial cancellation")
	}

	fp.mu.Lock()
	active := len(fp.active)
	fp.mu.Unlock()
	p.sweeper.mu.Lock()
	dialing := len(p.sweeper.dialing)
	total := p.sweeper.total
	running := p.sweeper.running
	p.sweeper.mu.Unlock()
	if active != 0 || dialing != 0 || total != 0 || running {
		t.Fatalf("residual state after mid-dial Proxy.Close(): active=%d dialing=%d total=%d running=%v",
			active, dialing, total, running)
	}
}

func TestCloseRevokedFlowsSecondSingleRevokeNotStarvedByFirst(t *testing.T) {
	p := &Proxy{}
	releaseA := make(chan struct{})
	defer close(releaseA)

	aPeer, aClient := net.Pipe()
	defer func() { _ = aPeer.Close() }()
	aBlocking := &blockingCloseConn{
		Conn:    aClient,
		started: make(chan struct{}),
		release: releaseA,
	}

	bPeer, bClient := net.Pipe()
	defer func() { _ = bPeer.Close() }()
	bDone := make(chan struct{})
	bFast := &blockingCloseConn{
		Conn:    bClient,
		started: bDone,
		release: bDone,
	}

	closeRevokedFlows([]revokedFlow{{proxy: p, client: aBlocking}})
	select {
	case <-aBlocking.started:
	case <-time.After(time.Second):
		t.Fatal("first revoked client Close did not start")
	}

	closeRevokedFlows([]revokedFlow{{proxy: p, client: bFast}})
	select {
	case <-bDone:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("second single-flow revoke was starved by first blocked Close worker")
	}
}
