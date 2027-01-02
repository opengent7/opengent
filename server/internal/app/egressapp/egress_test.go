package egressapp

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/opengent7/opengent/server/internal/egress"
)

func freePort(t *testing.T) uint16 {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return uint16(l.Addr().(*net.TCPAddr).Port) //nolint:gosec // 端口在 uint16 范围内
}

func writePolicy(t *testing.T, path string, domains ...string) {
	t.Helper()
	pol := egress.Policy{}
	for _, d := range domains {
		pol.Rules = append(pol.Rules, egress.Rule{Domain: d, Action: egress.ActionAllow})
	}
	raw, _ := json.Marshal(egress.PolicyFile{
		Instances: []egress.Client{{IP: netip.MustParseAddr("127.0.0.1"), InstanceID: "ins_1", Policy: "p"}},
		Policies:  map[string]egress.Policy{"p": pol},
	})
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

func TestRunEgressDNSAndReload(t *testing.T) {
	dir := t.TempDir()
	policy := filepath.Join(dir, "policy.json")
	writePolicy(t, policy, "github.com")
	dnsPort := freePort(t)
	cfg := EgressConfig{
		PolicyFile: policy, ListenIP: netip.MustParseAddr("127.0.0.1"), ProxyIP: netip.MustParseAddr("172.30.0.2"),
		Ports: []uint16{freePort(t)}, DNSPort: dnsPort, ReloadInterval: 100 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- RunEgress(ctx, cfg, slog.New(slog.DiscardHandler)) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("RunEgress: %v", err)
		}
	})

	lookup := func(network, host string) ([]netip.Addr, error) {
		return queryA(network, net.JoinHostPort("127.0.0.1", strconv.Itoa(int(dnsPort))), host)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		addrs, err := lookup("udp", "github.com")
		if err == nil && len(addrs) == 1 && addrs[0] == cfg.ProxyIP {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("allowed domain over udp: %v %v", addrs, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	for {
		addrs, err := lookup("tcp", "github.com")
		if err == nil && len(addrs) == 1 && addrs[0] == cfg.ProxyIP {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("allowed domain over tcp: %v %v", addrs, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := lookup("udp", "npmjs.org"); err == nil {
		t.Fatal("domain outside the allowlist must not resolve")
	}

	writePolicy(t, policy, "github.com", "npmjs.org")
	deadline = time.Now().Add(5 * time.Second)
	for {
		if _, err := lookup("udp", "npmjs.org"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("policy change must take effect after reload")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestEgressConfigValidatePorts(t *testing.T) {
	base := EgressConfig{
		PolicyFile:     "policy.json",
		ListenIP:       netip.MustParseAddr("127.0.0.1"),
		ProxyIP:        netip.MustParseAddr("172.30.0.2"),
		Ports:          []uint16{8443},
		DNSPort:        5353,
		ReloadInterval: time.Second,
	}
	for name, mutate := range map[string]func(*EgressConfig){
		"zero dns port":                      func(c *EgressConfig) { c.DNSPort = 0 },
		"zero transparent port":              func(c *EgressConfig) { c.Ports = []uint16{0} },
		"duplicate transparent port":         func(c *EgressConfig) { c.Ports = []uint16{8443, 8443} },
		"transparent conflicts with dns":     func(c *EgressConfig) { c.Ports = []uint16{5353} },
		"connect conflicts with dns":         func(c *EgressConfig) { c.ConnectPort = 5353 },
		"connect conflicts with transparent": func(c *EgressConfig) { c.ConnectPort = 8443 },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := base
			mutate(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatal("Validate unexpectedly accepted conflicting port configuration")
			}
		})
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
}

func TestRunEgressCleansUpAfterListenFailure(t *testing.T) {
	dir := t.TempDir()
	policy := filepath.Join(dir, "policy.json")
	writePolicy(t, policy, "github.com")
	blocked, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	blockedPort := uint16(blocked.Addr().(*net.TCPAddr).Port) //nolint:gosec // ephemeral test port is in range
	dnsPort := freePort(t)
	cfg := EgressConfig{
		PolicyFile: policy, ListenIP: netip.MustParseAddr("127.0.0.1"), ProxyIP: netip.MustParseAddr("172.30.0.2"),
		Ports: []uint16{blockedPort}, DNSPort: dnsPort, ReloadInterval: time.Second,
	}
	if err := RunEgress(context.Background(), cfg, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("RunEgress unexpectedly succeeded with an occupied transparent port")
	}
	_ = blocked.Close()

	udp, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: int(dnsPort)})
	if err != nil {
		t.Fatalf("DNS UDP listener leaked after startup failure: %v", err)
	}
	_ = udp.Close()
	tcp, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(dnsPort))))
	if err != nil {
		t.Fatalf("DNS TCP listener leaked after startup failure: %v", err)
	}
	_ = tcp.Close()
}

func queryA(network, server, host string) ([]netip.Addr, error) {
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 1, RecursionDesired: true})
	_ = b.StartQuestions()
	_ = b.Question(dnsmessage.Question{Name: dnsmessage.MustNewName(host + "."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET})
	q, err := b.Finish()
	if err != nil {
		return nil, err
	}
	conn, err := net.DialTimeout(network, server, 2*time.Second)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1500)
	var n int
	if network == "tcp" {
		if _, err := conn.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(q))), q...)); err != nil { //nolint:gosec // 查询很短
			return nil, err
		}
		var size [2]byte
		if _, err := io.ReadFull(conn, size[:]); err != nil {
			return nil, err
		}
		n = int(binary.BigEndian.Uint16(size[:]))
		if _, err := io.ReadFull(conn, buf[:n]); err != nil {
			return nil, err
		}
	} else {
		if _, err := conn.Write(q); err != nil {
			return nil, err
		}
		if n, err = conn.Read(buf); err != nil {
			return nil, err
		}
	}
	var m dnsmessage.Message
	if err := m.Unpack(buf[:n]); err != nil {
		return nil, err
	}
	if m.RCode != dnsmessage.RCodeSuccess {
		return nil, fmt.Errorf("rcode %v", m.RCode)
	}
	var out []netip.Addr
	for _, a := range m.Answers {
		if r, ok := a.Body.(*dnsmessage.AResource); ok {
			out = append(out, netip.AddrFrom4(r.A))
		}
	}
	return out, nil
}

func startMockDualStackDNS(t *testing.T, records map[string]struct {
	a    [][4]byte
	aaaa [][16]byte
},
) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var q dnsmessage.Message
			if err := q.Unpack(buf[:n]); err != nil || len(q.Questions) == 0 {
				continue
			}
			quest := q.Questions[0]
			name := quest.Name.String()
			rec := records[name]
			b := dnsmessage.NewBuilder(nil, dnsmessage.Header{
				ID: q.ID, Response: true, RecursionDesired: q.RecursionDesired, RecursionAvailable: true,
			})
			_ = b.StartQuestions()
			_ = b.Question(quest)
			_ = b.StartAnswers()
			hdr := dnsmessage.ResourceHeader{Name: quest.Name, Type: quest.Type, Class: dnsmessage.ClassINET, TTL: 30}
			switch quest.Type {
			case dnsmessage.TypeA:
				for _, ip := range rec.a {
					_ = b.AResource(hdr, dnsmessage.AResource{A: ip})
				}
			case dnsmessage.TypeAAAA:
				for _, ip := range rec.aaaa {
					_ = b.AAAAResource(hdr, dnsmessage.AAAAResource{AAAA: ip})
				}
			}
			if raw, err := b.Finish(); err == nil {
				_, _ = pc.WriteTo(raw, addr)
			}
		}
	}()
	return pc.LocalAddr().String()
}

func TestNewEgressProxyPublicOnlyRejectsMixedPublicAAndPrivateAAAA(t *testing.T) {
	dnsAddr := startMockDualStackDNS(t, map[string]struct {
		a    [][4]byte
		aaaa [][16]byte
	}{
		"mixed-v6.example.": {
			a:    [][4]byte{{140, 82, 121, 4}},
			aaaa: [][16]byte{netip.MustParseAddr("fd00::1").As16()},
		},
		"linklocal-v6.example.": {
			a:    [][4]byte{{140, 82, 121, 4}},
			aaaa: [][16]byte{netip.MustParseAddr("fe80::1").As16()},
		},
		"public-dual.example.": {
			a:    [][4]byte{{140, 82, 121, 4}},
			aaaa: [][16]byte{netip.MustParseAddr("2606:4700::1111").As16()},
		},
	})
	resolver := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, dnsAddr)
		},
	}
	tables := &egress.Tables{}
	tbl, err := egress.NewTable(egress.PolicyFile{
		Instances: []egress.Client{{IP: netip.MustParseAddr("127.0.0.1"), InstanceID: "ins_1", TenantID: "tnt_1", Policy: "p"}},
		Policies: map[string]egress.Policy{
			"p": {Rules: []egress.Rule{
				{Domain: "mixed-v6.example", Ports: []uint16{443}, Action: egress.ActionAllow},
				{Domain: "linklocal-v6.example", Ports: []uint16{443}, Action: egress.ActionAllow},
				{Domain: "public-dual.example", Ports: []uint16{443}, Action: egress.ActionAllow},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	tables.Set(tbl)

	var dialed string
	proxy := newEgressProxy(
		tables,
		resolver,
		&net.Dialer{Timeout: time.Second},
		egress.LogReporter{Logger: slog.New(slog.DiscardHandler)},
		func() time.Time { return time.Now().UTC() },
		slog.New(slog.DiscardHandler),
	)
	proxy.Dial = func(_ context.Context, _, address string) (net.Conn, error) {
		dialed = address
		c1, c2 := net.Pipe()
		_ = c2.Close()
		return c1, nil
	}
	lc, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = proxy.ServeConnect(ctx, lc) }()

	doPublicConnect := func(target string) *http.Response {
		t.Helper()
		conn, err := net.DialTimeout("tcp", lc.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		_, err = io.WriteString(conn, fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n%s: 1\r\n\r\n", target, target, egress.HeaderPublicOnly))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	if resp := doPublicConnect("mixed-v6.example:443"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("public A + private AAAA must be rejected, got %d", resp.StatusCode)
	}
	if resp := doPublicConnect("linklocal-v6.example:443"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("public A + link-local AAAA must be rejected, got %d", resp.StatusCode)
	}
	resp := doPublicConnect("public-dual.example:443")
	if resp.StatusCode != http.StatusOK || resp.Header.Get(egress.HeaderPublicOnly) != egress.HeaderPublicOnlyEnforced {
		t.Fatalf("public A + public AAAA should succeed, got status=%d hdr=%q", resp.StatusCode, resp.Header.Get(egress.HeaderPublicOnly))
	}
	if dialed != "140.82.121.4:443" {
		t.Fatalf("expected IPv4 dial target 140.82.121.4:443, got %q", dialed)
	}
}

func TestInterfacePrefixCacheLookupAndCooldown(t *testing.T) {
	prefixes := buildBench200Prefixes()
	prefixes = append(prefixes,
		netip.MustParsePrefix("10.0.0.1/24"),
		netip.MustParsePrefix("10.0.0.17/28"),
		netip.MustParsePrefix("10.0.0.19/32"),
		netip.MustParsePrefix("127.0.0.1/8"),
		netip.MustParsePrefix("fd00::1/64"),
	)

	var (
		mu         sync.Mutex
		curList    = append([]netip.Prefix(nil), prefixes...)
		loads      atomic.Int64
		curNowNano atomic.Int64
	)
	base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	curNowNano.Store(base.UnixNano())

	cache := newInterfacePrefixCache(3 * time.Second)
	cache.negTTL = 500 * time.Millisecond
	cache.now = func() time.Time { return time.Unix(0, curNowNano.Load()).UTC() }
	cache.load = func() []netip.Prefix {
		loads.Add(1)
		mu.Lock()
		defer mu.Unlock()
		return append([]netip.Prefix(nil), curList...)
	}

	for i := range 200 {
		b2 := byte(16 + (i / 16))
		b3 := byte((i % 16) * 16)
		client := netip.AddrFrom4([4]byte{172, b2, b3, 7})
		want := netip.AddrFrom4([4]byte{172, b2, b3, 1})
		if got := cache.lookup(client); got != want {
			t.Fatalf("bridge %d: lookup(%v) = %v, want %v", i, client, got, want)
		}
		if got := cache.lookup(netip.AddrFrom16(client.As16())); got != want {
			t.Fatalf("bridge %d mapped v6: lookup = %v, want %v", i, got, want)
		}
	}
	if got := loads.Load(); got != 1 {
		t.Fatalf("200 hits triggered %d loads, want 1", got)
	}

	if got := cache.lookup(netip.MustParseAddr("10.0.0.19")); got != netip.MustParseAddr("10.0.0.19") {
		t.Fatalf("exact /32 should beat /28 and /24: got %v, want 10.0.0.19", got)
	}
	if got := cache.lookup(netip.MustParseAddr("10.0.0.20")); got != netip.MustParseAddr("10.0.0.17") {
		t.Fatalf("longest prefix /28 should beat /24: got %v, want 10.0.0.17", got)
	}
	if got := cache.lookup(netip.MustParseAddr("10.0.0.200")); got != netip.MustParseAddr("10.0.0.1") {
		t.Fatalf("fallback /24 lookup: got %v, want 10.0.0.1", got)
	}

	if got := cache.lookup(netip.MustParseAddr("fd00::99")); got.IsValid() {
		t.Fatalf("IPv6 client should return invalid addr, got %v", got)
	}
	if got := cache.lookup(netip.Addr{}); got.IsValid() {
		t.Fatalf("invalid client should return invalid addr, got %v", got)
	}
	if got := loads.Load(); got != 1 {
		t.Fatalf("IPv6/invalid clients triggered refresh: loads=%d, want 1", got)
	}

	unknown := netip.MustParseAddr("198.51.100.9")
	for range 1000 {
		if got := cache.lookup(unknown); got.IsValid() {
			t.Fatalf("unknown client unexpectedly matched %v", got)
		}
	}
	if got := loads.Load(); got != 2 {
		t.Fatalf("1000 misses for same unknown client triggered %d loads, want 2 (initial + 1 miss refresh)", got)
	}

	curNowNano.Store(base.Add(100 * time.Millisecond).UnixNano())
	newBridge := netip.MustParsePrefix("172.31.240.1/28")
	mu.Lock()
	curList = append(curList, newBridge)
	mu.Unlock()

	curNowNano.Store(base.Add(150 * time.Millisecond).UnixNano())
	newClient := netip.MustParseAddr("172.31.240.5")
	if got := cache.lookup(newClient); got != netip.MustParseAddr("172.31.240.1") {
		t.Fatalf("brand-new client inside another client's negative cache TTL got %v, want 172.31.240.1", got)
	}
	if got := loads.Load(); got != 3 {
		t.Fatalf("new bridge discovery loads = %d, want 3", got)
	}

	tbl, err := egress.NewTable(egress.PolicyFile{
		Instances: []egress.Client{{IP: newClient, InstanceID: "ins_new", Policy: "p"}},
		Policies: map[string]egress.Policy{
			"p": {Rules: []egress.Rule{{Domain: "github.com", Action: egress.ActionAllow}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	tables := &egress.Tables{}
	tables.Set(tbl)
	dnsSrv := &egress.DNSServer{
		Tables:     tables,
		ProxyIPFor: cache.lookup,
		TTL:        30,
		Report:     egress.LogReporter{Logger: slog.New(slog.DiscardHandler)},
		Now:        func() time.Time { return time.Unix(0, curNowNano.Load()).UTC() },
		Logger:     slog.New(slog.DiscardHandler),
	}
	rawResp, err := dnsSrv.Answer(newClient, buildBenchDNSQuery(t, "github.com.", dnsmessage.TypeA))
	if err != nil {
		t.Fatalf("DNS Answer failed: %v", err)
	}
	var dnsMsg dnsmessage.Message
	if err := dnsMsg.Unpack(rawResp); err != nil {
		t.Fatalf("Unpack failed: %v", err)
	}
	if dnsMsg.RCode != dnsmessage.RCodeSuccess || len(dnsMsg.Answers) != 1 {
		t.Fatalf("brand-new client DNS response: rcode=%v answers=%d, want NOERROR/1", dnsMsg.RCode, len(dnsMsg.Answers))
	}
	aRec, ok := dnsMsg.Answers[0].Body.(*dnsmessage.AResource)
	if !ok || netip.AddrFrom4(aRec.A) != netip.MustParseAddr("172.31.240.1") {
		t.Fatalf("brand-new client DNS A record = %#v, want 172.31.240.1", dnsMsg.Answers[0].Body)
	}

	curNowNano.Store(base.Add(600 * time.Millisecond).UnixNano())
	mu.Lock()
	curList = append(curList, netip.MustParsePrefix("198.51.100.1/28"))
	mu.Unlock()
	if got := cache.lookup(unknown); got != netip.MustParseAddr("198.51.100.1") {
		t.Fatalf("miss after negative cache TTL did not rediscover subnet: got %v", got)
	}
	if got := loads.Load(); got != 4 {
		t.Fatalf("post-negative-TTL loads = %d, want 4", got)
	}

	curNowNano.Store(base.Add(4 * time.Second).UnixNano())
	if got := cache.lookup(newClient); got != netip.MustParseAddr("172.31.240.1") {
		t.Fatalf("post-TTL lookup = %v, want 172.31.240.1", got)
	}
	if got := loads.Load(); got != 5 {
		t.Fatalf("post-TTL loads = %d, want 5", got)
	}

	var wg sync.WaitGroup
	for g := range 16 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 200 {
				if (id+i)%2 == 0 {
					_ = cache.lookup(netip.MustParseAddr("172.28.112.7"))
				} else {
					_ = cache.lookup(netip.MustParseAddr("203.0.113.9"))
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestInterfacePrefixCacheCoalescesConcurrentRefreshesAndBoundsNegativeCache(t *testing.T) {
	var (
		loads      atomic.Int64
		curNowNano atomic.Int64
		loadGate   = make(chan struct{})
		loadActive = make(chan struct{}, 1)
	)
	base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	curNowNano.Store(base.UnixNano())

	cache := newInterfacePrefixCache(3 * time.Second)
	cache.negTTL = 500 * time.Millisecond
	cache.negCap = 32
	cache.now = func() time.Time { return time.Unix(0, curNowNano.Load()).UTC() }
	cache.load = func() []netip.Prefix {
		n := loads.Add(1)
		if n == 1 {
			return []netip.Prefix{netip.MustParsePrefix("172.16.0.1/28")}
		}
		select {
		case loadActive <- struct{}{}:
		default:
		}
		<-loadGate
		return []netip.Prefix{
			netip.MustParsePrefix("172.16.0.1/28"),
			netip.MustParsePrefix("172.31.250.1/28"),
		}
	}

	if got := cache.lookup(netip.MustParseAddr("172.16.0.5")); got != netip.MustParseAddr("172.16.0.1") {
		t.Fatalf("warm hit = %v, want 172.16.0.1", got)
	}

	const concurrent = 16
	results := make([]netip.Addr, concurrent)
	var wg sync.WaitGroup
	for i := range concurrent {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = cache.lookup(netip.MustParseAddr("172.31.250.7"))
		}(i)
	}
	<-loadActive
	time.Sleep(10 * time.Millisecond)
	close(loadGate)
	wg.Wait()

	for i, got := range results {
		if got != netip.MustParseAddr("172.31.250.1") {
			t.Fatalf("worker %d got %v, want 172.31.250.1", i, got)
		}
	}
	if got := loads.Load(); got != 2 {
		t.Fatalf("concurrent misses invoked load %d times, want 2 (1 initial + 1 coalesced refresh)", got)
	}

	cache.load = func() []netip.Prefix { return nil }
	for i := range 100 {
		_ = cache.lookup(netip.AddrFrom4([4]byte{198, 51, 100, byte(i + 1)}))
	}
	cache.negMu.RLock()
	negLen := len(cache.neg)
	cache.negMu.RUnlock()
	if negLen > cache.negCap {
		t.Fatalf("negative cache size %d exceeded cap %d", negLen, cache.negCap)
	}
}
