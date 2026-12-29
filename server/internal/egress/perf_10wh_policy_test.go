package egress

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func referenceDigestEgressRules(r *tunnelv1.EgressRules) [32]byte {
	var buf []byte
	rules := r.GetRules()
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(rules))) //nolint:gosec // test helper
	for _, pr := range rules {
		if pr == nil {
			buf = append(buf, 0)
			continue
		}
		buf = append(buf, 1)
		domain := pr.GetDomain()
		buf = binary.LittleEndian.AppendUint32(buf, uint32(len(domain))) //nolint:gosec // test helper
		buf = append(buf, domain...)
		cidr := pr.GetCidr()
		buf = binary.LittleEndian.AppendUint32(buf, uint32(len(cidr))) //nolint:gosec // test helper
		buf = append(buf, cidr...)
		action := pr.GetAction()
		buf = binary.LittleEndian.AppendUint32(buf, uint32(len(action))) //nolint:gosec // test helper
		buf = append(buf, action...)
		buf = binary.LittleEndian.AppendUint64(buf, uint64(pr.GetExpiresAtUnix())) //nolint:gosec // test helper
		if pr.GetPlatform() {
			buf = append(buf, 1)
		} else {
			buf = append(buf, 0)
		}
		ports := pr.GetPorts()
		buf = binary.LittleEndian.AppendUint32(buf, uint32(len(ports))) //nolint:gosec // test helper
		for _, port := range ports {
			buf = binary.LittleEndian.AppendUint32(buf, port)
		}
	}
	return sha256.Sum256(buf)
}

func TestDigestEgressRulesBitForBitParityAndOversizedStreaming(t *testing.T) {
	manyPorts := make([]uint32, 10000)
	for i := range manyPorts {
		manyPorts[i] = uint32(1 + (i % 65535)) //nolint:gosec // bounded port range
	}
	hugeDomain := strings.Repeat("a", 100<<10) + ".example.com"
	hugeCIDR := strings.Repeat("1", 50<<10)
	hugeAction := strings.Repeat("x", 40<<10)

	cases := []struct {
		name  string
		rules *tunnelv1.EgressRules
	}{
		{name: "nil_message", rules: nil},
		{name: "empty", rules: &tunnelv1.EgressRules{}},
		{name: "single_nil_rule", rules: &tunnelv1.EgressRules{Rules: []*tunnelv1.EgressRule{nil}}},
		{
			name: "single_full_fields",
			rules: &tunnelv1.EgressRules{Rules: []*tunnelv1.EgressRule{{
				Domain:        "api.github.com",
				Cidr:          "10.0.0.0/8",
				Action:        ActionAllow,
				ExpiresAtUnix: 1_750_000_000,
				Platform:      true,
				Ports:         []uint32{80, 443, 8443},
			}}},
		},
		{
			name: "negative_expiry_and_nil_interleaved",
			rules: &tunnelv1.EgressRules{Rules: []*tunnelv1.EgressRule{
				nil,
				{Domain: "a.example", Action: ActionDeny, ExpiresAtUnix: -42, Platform: false, Ports: nil},
				nil,
				{Cidr: "203.0.113.0/24", Action: ActionAllow, ExpiresAtUnix: 0, Platform: true, Ports: []uint32{5432}},
			}},
		},
		{name: "below_threshold_400", rules: buildProtoRules(400)},
		{name: "around_chunk_boundary_550", rules: buildProtoRules(550)},
		{name: "above_chunk_boundary_700", rules: buildProtoRules(700)},
		{name: "large_5000_rules", rules: buildProtoRules(5000)},
		{
			name: "oversized_domain_100k",
			rules: &tunnelv1.EgressRules{Rules: []*tunnelv1.EgressRule{
				{Domain: "before.example", Action: ActionAllow, Ports: []uint32{443}},
				{Domain: hugeDomain, Cidr: hugeCIDR, Action: hugeAction, ExpiresAtUnix: 9999, Platform: true, Ports: manyPorts},
				{Domain: "after.example", Action: ActionDeny, Ports: []uint32{80, 443}},
			}},
		},
		{
			name: "oversized_first_rule",
			rules: &tunnelv1.EgressRules{Rules: []*tunnelv1.EgressRule{
				{Domain: hugeDomain, Action: ActionAllow, Ports: []uint32{443}},
			}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := referenceDigestEgressRules(tc.rules)
			got := digestEgressRules(tc.rules)
			if got != want {
				t.Fatalf("digest mismatch for %s: got %x, want %x", tc.name, got, want)
			}
			got2 := digestEgressRules(tc.rules)
			if got2 != want {
				t.Fatalf("second pooled digest mismatch for %s: got %x, want %x", tc.name, got2, want)
			}
		})
	}

	var wg sync.WaitGroup
	for g := range 16 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				tc := cases[(id+i)%len(cases)]
				want := referenceDigestEgressRules(tc.rules)
				if got := digestEgressRules(tc.rules); got != want {
					t.Errorf("concurrent digest mismatch on %s: got %x, want %x", tc.name, got, want)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestTunnelEgressCompileCachedRulesSingleflightAndErrors(t *testing.T) {
	const concurrency = 100
	rules := buildProtoRules(5000)

	var compiles atomic.Int64
	compileStarted := make(chan struct{}, 1)
	releaseCompile := make(chan struct{})

	te := NewTunnelEgress(TunnelEgressConfig{
		BlockPrivate: true,
		Logger:       slog.New(slog.DiscardHandler),
		Now:          func() time.Time { return now },
	})
	te.compileRulesFn = func(r *tunnelv1.EgressRules) (*Matcher, error) {
		compiles.Add(1)
		select {
		case compileStarted <- struct{}{}:
		default:
		}
		<-releaseCompile
		return compileProtoRules(r)
	}

	start := make(chan struct{})
	entered := make(chan struct{}, concurrency)
	matchers := make([]*Matcher, concurrency)
	errs := make([]error, concurrency)
	var wg sync.WaitGroup
	wg.Add(concurrency)
	for i := range concurrency {
		go func(idx int) {
			defer wg.Done()
			<-start
			entered <- struct{}{}
			matchers[idx], errs[idx] = te.compileCachedRules(rules)
		}(i)
	}
	close(start)
	for range concurrency {
		<-entered
	}
	<-compileStarted
	time.Sleep(10 * time.Millisecond)
	close(releaseCompile)
	wg.Wait()

	for i := range concurrency {
		if errs[i] != nil {
			t.Fatalf("worker %d failed: %v", i, errs[i])
		}
		if matchers[i] == nil || matchers[i] != matchers[0] {
			t.Fatalf("worker %d got distinct *Matcher instance", i)
		}
	}
	if got := compiles.Load(); got != 1 {
		t.Fatalf("concurrent cold misses invoked compiler %d times, want 1", got)
	}
	te.matcherMu.RLock()
	cacheLen := len(te.matcherCache)
	te.matcherMu.RUnlock()
	if cacheLen != 1 {
		t.Fatalf("matcherCache len = %d, want 1", cacheLen)
	}

	for range 20 {
		m, err := te.compileCachedRules(rules)
		if err != nil || m != matchers[0] {
			t.Fatalf("warm cache hit failed: m=%v err=%v", m, err)
		}
	}
	if got := compiles.Load(); got != 1 {
		t.Fatalf("warm cache hits triggered extra compilations: got %d, want 1", got)
	}

	te.compileRulesFn = func(r *tunnelv1.EgressRules) (*Matcher, error) {
		compiles.Add(1)
		return compileProtoRules(r)
	}

	invalidCases := []*tunnelv1.EgressRules{
		{Rules: []*tunnelv1.EgressRule{{Cidr: "169.254.169.254/32", Action: ActionAllow}}},
		{Rules: []*tunnelv1.EgressRule{{Domain: "api.github.com", Action: ActionAllow, Ports: []uint32{0}}}},
		{Rules: []*tunnelv1.EgressRule{{Domain: "api.github.com", Action: ActionAllow, ExpiresAtUnix: -1}}},
	}
	for ci, invalid := range invalidCases {
		before := compiles.Load()
		errCh := make(chan error, 32)
		gate := make(chan struct{})
		for range 32 {
			go func() {
				<-gate
				_, err := te.compileCachedRules(invalid)
				errCh <- err
			}()
		}
		close(gate)
		for range 32 {
			if err := <-errCh; err == nil {
				t.Fatalf("invalid case %d unexpectedly succeeded", ci)
			}
		}
		if compiles.Load() == before {
			t.Fatalf("invalid case %d did not invoke compiler", ci)
		}
	}
	te.matcherMu.RLock()
	cacheLenAfterInvalid := len(te.matcherCache)
	te.matcherMu.RUnlock()
	if cacheLenAfterInvalid != 1 {
		t.Fatalf("invalid rules polluted matcherCache: len = %d, want 1", cacheLenAfterInvalid)
	}

	var zeroTE TunnelEgress
	if m, err := zeroTE.compileCachedRules(buildProtoRules(10)); err != nil || m == nil {
		t.Fatalf("zero-value TunnelEgress.compileCachedRules failed: m=%v err=%v", m, err)
	}
}

func TestFlowSweeperAdvancesExpiryAndPreservesExactRevocation(t *testing.T) {
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	var curNow atomic.Int64
	curNow.Store(base.UnixNano())
	nowFn := func() time.Time { return time.Unix(0, curNow.Load()).UTC() }
	setNow := func(at time.Time) { curNow.Store(at.UnixNano()) }

	t1 := base.Add(10 * time.Second)
	t2 := base.Add(30 * time.Second)
	until := base.Add(60 * time.Second)

	pol := Policy{Rules: []Rule{
		{Domain: "perm.example", Action: ActionAllow, Ports: []uint16{443}},
		{Domain: "temp1.example", Action: ActionAllow, Ports: []uint16{443}, ExpiresAt: t1},
		{Domain: "temp2.example", Action: ActionAllow, Ports: []uint16{443}, ExpiresAt: t2},
	}}
	compiled := pol.Compile()

	var nowCalls atomic.Int64
	p := &Proxy{
		Now: func() time.Time {
			nowCalls.Add(1)
			return nowFn()
		},
		Logger:       slog.New(slog.DiscardHandler),
		Report:       discardReporter{},
		BlockPrivate: true,
	}
	client := Client{InstanceID: "ins_1", TenantID: "t1", ProjectID: "p1", Policy: "p"}
	fp := newFlowPolicyAt(client, compiled, until, base)

	addr := netip.MustParseAddr("140.82.112.3")
	addFlow := func(host string) *activeFlow {
		f := &activeFlow{proxy: p, policy: fp, host: host, addr: addr, port: 443, viaDomain: true}
		if _, ok := f.register(context.Background()); !ok {
			t.Fatalf("failed to register flow for %s", host)
		}
		p.sweeper.unregisterDial(f)
		return f
	}
	fPerm := addFlow("perm.example")
	fTemp1 := addFlow("temp1.example")
	fTemp2 := addFlow("temp2.example")

	p.sweeper.mu.Lock()
	p.sweeper.policies = map[*flowPolicy]int{fp: 3}
	p.sweeper.total = 3
	p.sweeper.mu.Unlock()

	setNow(t1.Add(-time.Nanosecond))
	p.sweeper.sweep(p)
	fp.mu.Lock()
	if fPerm.revoked || fTemp1.revoked || fTemp2.revoked {
		fp.mu.Unlock()
		t.Fatal("no flow should be revoked before t1")
	}
	fp.mu.Unlock()

	setNow(t1)
	p.sweeper.sweep(p)
	fp.mu.Lock()
	if !fTemp1.revoked || fTemp2.revoked || fPerm.revoked {
		fp.mu.Unlock()
		t.Fatalf("at t1: revoked state perm=%v temp1=%v temp2=%v, want false/true/false", fPerm.revoked, fTemp1.revoked, fTemp2.revoked)
	}
	fp.mu.Unlock()
	if got := fp.snap.Load().earliestExpiry; !got.Equal(t2) {
		t.Fatalf("earliestExpiry after t1 sweep = %v, want %v", got, t2)
	}

	setNow(t1.Add(5 * time.Second))
	beforeCalls := nowCalls.Load()
	p.sweeper.sweep(p)
	if delta := nowCalls.Load() - beforeCalls; delta != 1 {
		t.Fatalf("steady-state sweep between t1 and t2 called proxy.Now %d times, want 1 (skip p.mu)", delta)
	}

	setNow(t2)
	p.sweeper.sweep(p)
	fp.mu.Lock()
	if !fTemp2.revoked || fPerm.revoked {
		fp.mu.Unlock()
		t.Fatalf("at t2: revoked state perm=%v temp2=%v, want false/true", fPerm.revoked, fTemp2.revoked)
	}
	fp.mu.Unlock()
	if got := fp.snap.Load().earliestExpiry; !got.IsZero() {
		t.Fatalf("earliestExpiry after t2 sweep = %v, want zero", got)
	}
	if got := fp.snap.Load().nextExpiry(); !got.Equal(until) {
		t.Fatalf("nextExpiry after all rule expiries = %v, want until=%v", got, until)
	}

	setNow(t2.Add(5 * time.Second))
	beforeCalls = nowCalls.Load()
	p.sweeper.sweep(p)
	if delta := nowCalls.Load() - beforeCalls; delta != 1 {
		t.Fatalf("steady-state sweep after t2 called proxy.Now %d times, want 1", delta)
	}

	setNow(until)
	p.sweeper.sweep(p)
	fp.mu.Lock()
	if !fPerm.revoked {
		fp.mu.Unlock()
		t.Fatal("flow must be revoked when policy until lifetime expires")
	}
	fp.mu.Unlock()
}

func TestExtendUntilAndSetPolicyAcrossExpiredRuleAndClockJump(t *testing.T) {
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	var curNow atomic.Int64
	curNow.Store(base.UnixNano())
	nowFn := func() time.Time { return time.Unix(0, curNow.Load()).UTC() }
	setNow := func(at time.Time) { curNow.Store(at.UnixNano()) }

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

	t1 := base.Add(10 * time.Second)
	t2 := base.Add(40 * time.Second)
	msg := flowMessage("ins_1",
		flowRule("perm.example"),
		&tunnelv1.EgressRule{Domain: "temp1.example", Action: ActionAllow, Ports: []uint32{443}, ExpiresAtUnix: t1.Unix()},
		&tunnelv1.EgressRule{Domain: "temp2.example", Action: ActionAllow, Ports: []uint32{443}, ExpiresAtUnix: t2.Unix()},
		&tunnelv1.EgressRule{Domain: "already-old.example", Action: ActionAllow, Ports: []uint32{443}, ExpiresAtUnix: base.Add(-time.Minute).Unix()},
	)
	if err := te.SetPolicy("ins_1", msg); err != nil {
		t.Fatal(err)
	}
	te.mu.RLock()
	fp := te.policies["ins_1"]
	te.mu.RUnlock()
	if got := fp.snap.Load().earliestExpiry; !got.Equal(t1) {
		t.Fatalf("initial earliestExpiry = %v, want %v (must skip already-expired rule)", got, t1)
	}

	sPerm := startFlow(t, func(c net.Conn) {
		te.Serve(context.Background(), "ins_1", TunnelModeConnect, 0, c)
	}, "perm.example", false, false, 200)
	sTemp1 := startFlow(t, func(c net.Conn) {
		te.Serve(context.Background(), "ins_1", TunnelModeConnect, 0, c)
	}, "temp1.example", false, false, 200)
	sTemp2 := startFlow(t, func(c net.Conn) {
		te.Serve(context.Background(), "ins_1", TunnelModeConnect, 0, c)
	}, "temp2.example", false, false, 200)
	startFlow(t, func(c net.Conn) {
		te.Serve(context.Background(), "ins_1", TunnelModeConnect, 0, c)
	}, "already-old.example", false, false, 403)

	matcher := fp.snap.Load().matcher.(*Matcher)
	setNow(base.Add(5 * time.Second))
	if !fp.extendUntil(matcher, tunnelPolicyLifetime, nowFn) {
		t.Fatal("extendUntil must succeed before t1")
	}

	setNow(t1)
	if fp.extendUntil(matcher, tunnelPolicyLifetime, nowFn) {
		t.Fatal("extendUntil must return false at t1 before expired flows are swept")
	}
	if err := te.SetPolicy("ins_1", msg); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sTemp1.done:
	case <-time.After(2 * time.Second):
		t.Fatal("temp1 flow was not revoked on SetPolicy at t1")
	}
	sPerm.echo(t, "perm-ok")
	sTemp2.echo(t, "temp2-ok")
	if got := fp.snap.Load().earliestExpiry; !got.Equal(t2) {
		t.Fatalf("earliestExpiry after t1 SetPolicy = %v, want %v", got, t2)
	}

	setNow(base.Add(20 * time.Second))
	if !fp.extendUntil(matcher, tunnelPolicyLifetime, nowFn) {
		t.Fatal("extendUntil must recover and succeed after t1 was swept")
	}

	setNow(t2)
	if err := te.SetPolicy("ins_1", msg); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sTemp2.done:
	case <-time.After(2 * time.Second):
		t.Fatal("temp2 flow was not revoked on SetPolicy at t2")
	}
	sPerm.echo(t, "perm-still-ok")
	if got := fp.snap.Load().earliestExpiry; !got.IsZero() {
		t.Fatalf("earliestExpiry after t2 SetPolicy = %v, want zero", got)
	}

	setNow(base.Add(5 * time.Second))
	sBack := startFlow(t, func(c net.Conn) {
		te.Serve(context.Background(), "ins_1", TunnelModeConnect, 0, c)
	}, "temp1.example", false, false, 200)
	if got := fp.snap.Load().earliestExpiry; !got.Equal(t1) {
		t.Fatalf("earliestExpiry after backward clock jump registration = %v, want %v", got, t1)
	}
	setNow(t1)
	te.proxy.sweeper.sweep(te.proxy)
	select {
	case <-sBack.done:
	case <-time.After(2 * time.Second):
		t.Fatal("flow registered after backward clock jump was not revoked at t1")
	}
}

func TestFlowSweeperMultiProxyLaggingClockAndRawPolicy(t *testing.T) {
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	t1 := base.Add(10 * time.Second)
	t2 := base.Add(20 * time.Second)

	var now1, now2 atomic.Int64
	now1.Store(base.UnixNano())
	now2.Store(base.UnixNano())

	p1 := &Proxy{Now: func() time.Time { return time.Unix(0, now1.Load()).UTC() }, Logger: slog.New(slog.DiscardHandler), Report: discardReporter{}, BlockPrivate: true}
	p2 := &Proxy{Now: func() time.Time { return time.Unix(0, now2.Load()).UTC() }, Logger: slog.New(slog.DiscardHandler), Report: discardReporter{}, BlockPrivate: true}

	rawPol := Policy{Rules: []Rule{
		{Domain: "temp1.example", Action: ActionAllow, Ports: []uint16{443}, ExpiresAt: t1},
		{Domain: "temp2.example", Action: ActionAllow, Ports: []uint16{443}, ExpiresAt: t2},
	}}
	fp := newFlowPolicy(Client{InstanceID: "ins_1"}, rawPol, time.Time{})
	addr := netip.MustParseAddr("140.82.112.3")
	f1 := &activeFlow{proxy: p1, policy: fp, host: "temp1.example", addr: addr, port: 443, viaDomain: true}
	f2 := &activeFlow{proxy: p2, policy: fp, host: "temp1.example", addr: addr, port: 443, viaDomain: true}
	if _, ok := f1.register(context.Background()); !ok {
		t.Fatal("f1 register failed")
	}
	if _, ok := f2.register(context.Background()); !ok {
		t.Fatal("f2 register failed")
	}
	p1.sweeper.unregisterDial(f1)
	p2.sweeper.unregisterDial(f2)

	now1.Store(t1.Add(5 * time.Second).UnixNano())
	now2.Store(base.Add(5 * time.Second).UnixNano())
	p1.sweeper.mu.Lock()
	p1.sweeper.policies = map[*flowPolicy]int{fp: 1}
	p1.sweeper.total = 1
	p1.sweeper.mu.Unlock()

	p1.sweeper.sweep(p1)
	fp.mu.Lock()
	if !f1.revoked || f2.revoked {
		fp.mu.Unlock()
		t.Fatalf("multi-proxy sweep: f1.revoked=%v f2.revoked=%v, want true/false", f1.revoked, f2.revoked)
	}
	fp.mu.Unlock()
	if got := fp.snap.Load().earliestExpiry; !got.Equal(t1) {
		t.Fatalf("earliestExpiry advanced past t1 while lagging proxy flow survived: got %v, want %v", got, t1)
	}

	now2.Store(t1.UnixNano())
	p1.sweeper.sweep(p1)
	fp.mu.Lock()
	if !f2.revoked {
		fp.mu.Unlock()
		t.Fatal("lagging proxy flow was not revoked once its clock reached t1")
	}
	fp.mu.Unlock()
	if got := fp.snap.Load().earliestExpiry; !got.Equal(t2) {
		t.Fatalf("raw Policy earliestExpiry after t1 = %v, want %v", got, t2)
	}
}

func TestProxyPolicyForCompilesCachesAndDetectsInPlaceMutation(t *testing.T) {
	p := &Proxy{
		Now:          func() time.Time { return now },
		Logger:       slog.New(slog.DiscardHandler),
		Report:       discardReporter{},
		BlockPrivate: true,
	}
	client := Client{InstanceID: "ins_1", TenantID: "t1", ProjectID: "p1", Policy: "p"}

	emptyFP := p.policyFor(client, Policy{})
	if m, ok := emptyFP.snap.Load().matcher.(*Matcher); !ok || m != emptyPolicyMatcher {
		t.Fatalf("empty Policy must return shared empty *Matcher, got %T", emptyFP.snap.Load().matcher)
	}

	pol := Policy{Rules: []Rule{
		{Domain: "api.github.com", Action: ActionAllow, Ports: []uint16{443}},
		{CIDR: netip.MustParsePrefix("203.0.113.0/24"), Action: ActionAllow, Ports: []uint16{8443}},
	}}
	fp1 := p.policyFor(client, pol)
	fp2 := p.policyFor(client, pol)
	m1, ok := fp1.snap.Load().matcher.(*Matcher)
	if !ok {
		t.Fatalf("policyFor must compile *Matcher, got %T", fp1.snap.Load().matcher)
	}
	m2, ok := fp2.snap.Load().matcher.(*Matcher)
	if !ok || m1 != m2 {
		t.Fatal("identical Policy must hit cached *Matcher")
	}
	if !fp1.domainAllowed("api.github.com", 443, now) {
		t.Fatal("expected api.github.com:443 allowed")
	}

	pol.Rules[0].Action = ActionDeny
	fpDeny := p.policyFor(client, pol)
	if fpDeny.domainAllowed("api.github.com", 443, now) {
		t.Fatal("in-place Action mutation to ActionDeny must not serve stale cached *Matcher")
	}
	pol.Rules[0].Action = ActionAllow

	pol.Rules[0].Ports[0] = 80
	fpPort := p.policyFor(client, pol)
	if fpPort.domainAllowed("api.github.com", 443, now) || !fpPort.domainAllowed("api.github.com", 80, now) {
		t.Fatal("in-place Ports mutation must invalidate cached *Matcher")
	}
	pol.Rules[0].Ports[0] = 443

	pol.Rules[0].Domain = "other.github.com"
	fpDom := p.policyFor(client, pol)
	if fpDom.domainAllowed("api.github.com", 443, now) || !fpDom.domainAllowed("other.github.com", 443, now) {
		t.Fatal("in-place Domain mutation must invalidate cached *Matcher")
	}
	pol.Rules[0].Domain = "api.github.com"

	pol.Rules[0].ExpiresAt = now.Add(-time.Second)
	fpExp := p.policyFor(client, pol)
	if fpExp.domainAllowed("api.github.com", 443, now) {
		t.Fatal("in-place ExpiresAt mutation must invalidate cached *Matcher")
	}
	pol.Rules[0].ExpiresAt = time.Time{}

	pol.Rules[0].Platform = true
	fpPlat := p.policyFor(client, pol)
	if !fpPlat.snap.Load().matcher.PlatformAddressAllowed("api.github.com", netip.MustParseAddr("10.0.0.5"), 443, now) {
		t.Fatal("in-place Platform mutation must invalidate cached *Matcher")
	}
	pol.Rules[0].Platform = false

	pol.Rules[1].CIDR = netip.MustParsePrefix("198.51.100.0/24")
	fpCIDR := p.policyFor(client, pol)
	if fpCIDR.snap.Load().matcher.AddressAllowed(netip.MustParseAddr("203.0.113.5"), 8443, false, now) ||
		!fpCIDR.snap.Load().matcher.AddressAllowed(netip.MustParseAddr("198.51.100.5"), 8443, false, now) {
		t.Fatal("in-place CIDR mutation must invalidate cached *Matcher")
	}

	polA := buildLargePolicy(200)
	polB := buildLargePolicy(200)
	polB.Rules[0].Domain = "alt-0000.prod.example.net"
	mA := p.compilePolicy(polA)
	mB := p.compilePolicy(polB)
	if mA == mB {
		t.Fatal("distinct policies must compile to distinct matchers")
	}
	if p.compilePolicy(polA) != mA || p.compilePolicy(polB) != mB {
		t.Fatal("alternating distinct policies must hit policyCache without recompiling")
	}

	for i := range maxProxyPolicyCacheEntries + 50 {
		dp := Policy{Rules: []Rule{{Domain: fmt.Sprintf("p%d.example.com", i), Action: ActionAllow, Ports: []uint16{443}}}}
		if m := p.compilePolicy(dp); !m.DomainAllowed(fmt.Sprintf("p%d.example.com", i), 443, now) {
			t.Fatalf("policy %d failed to match", i)
		}
	}
	p.policyMu.RLock()
	cacheLen := len(p.policySlots)
	p.policyMu.RUnlock()
	if cacheLen > maxProxyPolicyCacheEntries {
		t.Fatalf("policySlots len %d exceeded bound %d", cacheLen, maxProxyPolicyCacheEntries)
	}

	var wg sync.WaitGroup
	shared := buildLargePolicy(100)
	for g := range 32 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 25 {
				var cur Policy
				if (id+i)%2 == 0 {
					cur = shared
				} else {
					cur = Policy{Rules: []Rule{{Domain: fmt.Sprintf("c%d.example.com", id%8), Action: ActionAllow, Ports: []uint16{443}}}}
				}
				fp := p.policyFor(client, cur)
				if fp == nil {
					t.Error("policyFor returned nil")
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestProxyAndGuardedDialerDNSCacheScanResistanceAndSecurityInvariants(t *testing.T) {
	t.Run("Proxy_hot_survival_and_invariants", func(t *testing.T) {
		var curNow atomic.Int64
		curNow.Store(time.Unix(1_700_000_000, 0).UnixNano())
		nowFn := func() time.Time { return time.Unix(0, curNow.Load()).UTC() }
		advance := func(d time.Duration) { curNow.Add(int64(d)) }

		var (
			mu    sync.Mutex
			calls = map[string]int{}
			resp  = map[string][]netip.Addr{}
		)
		p := &Proxy{
			Now: nowFn,
			Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
				mu.Lock()
				defer mu.Unlock()
				calls[host]++
				if addrs, ok := resp[host]; ok {
					return addrs, nil
				}
				if strings.HasPrefix(host, "err-") {
					return nil, errors.New("nxdomain")
				}
				return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
			},
			ResolveAll: func(_ context.Context, host string) ([]netip.Addr, error) {
				mu.Lock()
				defer mu.Unlock()
				calls["all:"+host]++
				if addrs, ok := resp["all:"+host]; ok {
					return addrs, nil
				}
				return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
			},
			Logger:       slog.New(slog.DiscardHandler),
			DialTimeout:  time.Second,
			BlockPrivate: true,
		}

		hotDomains := make([]string, 10)
		for i := range hotDomains {
			hotDomains[i] = fmt.Sprintf("hot-%d.github.com", i)
			for range 4 {
				if _, err := p.resolveHost(context.Background(), hotDomains[i], false); err != nil {
					t.Fatal(err)
				}
			}
		}

		for i := range 2 * maxProxyDNSCacheEntries {
			h := fmt.Sprintf("scan-%05d.noisy.example", i)
			if _, err := p.resolveHost(context.Background(), h, false); err != nil {
				t.Fatal(err)
			}
		}

		p.dnsMu.RLock()
		size := len(p.dnsCache)
		p.dnsMu.RUnlock()
		if size > maxProxyDNSCacheEntries {
			t.Fatalf("proxy dnsCache size %d > max %d", size, maxProxyDNSCacheEntries)
		}

		for _, hd := range hotDomains {
			if _, err := p.resolveHost(context.Background(), hd, false); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			c := calls[hd]
			mu.Unlock()
			if c != 1 {
				t.Fatalf("hot domain %s was evicted by noisy-tenant scan (lookups=%d, want 1)", hd, c)
			}
		}

		for _, bad := range []struct {
			host string
			ip   string
		}{
			{"meta-aws.example", "169.254.169.254"},
			{"meta-eks.example", "169.254.170.23"},
			{"meta-ali.example", "100.100.100.200"},
			{"meta-oci.example", "192.0.0.192"},
			{"meta-v6.example", "fd00:ec2::254"},
			{"meta-gcp-v6.example", "fd20:ce::254"},
			{"loop-v4.example", "127.0.0.1"},
			{"priv-10.example", "10.0.0.5"},
			{"priv-172.example", "172.16.0.5"},
			{"priv-192.example", "192.168.1.5"},
		} {
			mu.Lock()
			resp[bad.host] = []netip.Addr{netip.MustParseAddr(bad.ip)}
			resp["all:"+bad.host] = []netip.Addr{netip.MustParseAddr(bad.ip)}
			mu.Unlock()
			_, _ = p.resolveHost(context.Background(), bad.host, false)
			_, _ = p.resolveHost(context.Background(), bad.host, true)
			if _, cached := p.cachedProxyAddrs(proxyDNSKey{host: bad.host, all: false}, nowFn()); cached {
				t.Fatalf("forbidden/private host %s (%s) cached in normal cache", bad.host, bad.ip)
			}
			if _, cached := p.cachedProxyAddrs(proxyDNSKey{host: bad.host, all: true}, nowFn()); cached {
				t.Fatalf("forbidden/private host %s (%s) cached in publicOnly cache", bad.host, bad.ip)
			}
		}

		if _, err := p.resolveHost(context.Background(), "err-neg.example", false); err == nil {
			t.Fatal("expected error for err-neg.example")
		}
		if _, cached := p.cachedProxyAddrs(proxyDNSKey{host: "err-neg.example", all: false}, nowFn()); cached {
			t.Fatal("failed DNS lookup must never be cached")
		}

		mu.Lock()
		resp["exact-ttl.example"] = []netip.Addr{netip.MustParseAddr("203.0.113.11")}
		mu.Unlock()
		if _, err := p.resolveHost(context.Background(), "exact-ttl.example", false); err != nil {
			t.Fatal(err)
		}
		advance(defaultProxyDNSCacheTTL)
		mu.Lock()
		resp["exact-ttl.example"] = []netip.Addr{netip.MustParseAddr("169.254.169.254")}
		mu.Unlock()
		addrs, err := p.resolveHost(context.Background(), "exact-ttl.example", false)
		if err != nil || len(addrs) != 1 || addrs[0] != netip.MustParseAddr("169.254.169.254") {
			t.Fatalf("at exact TTL expiry must re-resolve, got addrs=%v err=%v", addrs, err)
		}
		if _, cached := p.cachedProxyAddrs(proxyDNSKey{host: "exact-ttl.example", all: false}, nowFn()); cached {
			t.Fatal("rebound metadata IP after exact TTL expiry must not remain cached")
		}

		for i := range maxProxyDNSCacheEntries {
			k := proxyDNSKey{host: fmt.Sprintf("allhot-%04d.example", i)}
			p.storeCachedProxyAddrs(k, []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nowFn())
			for range maxDNSCacheScore + 2 {
				_, _ = p.cachedProxyAddrs(k, nowFn())
			}
		}
		for i := range 200 {
			k := proxyDNSKey{host: fmt.Sprintf("overflow-%04d.example", i)}
			p.storeCachedProxyAddrs(k, []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nowFn())
		}
		p.dnsMu.RLock()
		if len(p.dnsCache) != maxProxyDNSCacheEntries {
			p.dnsMu.RUnlock()
			t.Fatalf("all-hot overflow cache len = %d, want %d", len(p.dnsCache), maxProxyDNSCacheEntries)
		}
		p.dnsMu.RUnlock()

		var wg sync.WaitGroup
		for g := range 16 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := range 100 {
					h := fmt.Sprintf("race-%d-%d.example", id, i)
					if i%4 == 0 {
						h = "hot-0.github.com"
					}
					_, _ = p.resolveHost(context.Background(), h, i%3 == 0)
				}
			}(g)
		}
		wg.Wait()
	})

	t.Run("GuardedDialer_hot_survival_and_invariants", func(t *testing.T) {
		var curNow atomic.Int64
		curNow.Store(time.Unix(1_700_000_000, 0).UnixNano())
		nowFn := func() time.Time { return time.Unix(0, curNow.Load()).UTC() }
		advance := func(d time.Duration) { curNow.Add(int64(d)) }

		var (
			mu    sync.Mutex
			calls = map[string]int{}
			resp  = map[string][]netip.Addr{}
		)
		d := &GuardedDialer{
			BlockLoopback:    true,
			BlockDNSLoopback: true,
			BlockPrivate:     true,
			now:              nowFn,
			dnsTTL:           5 * time.Second,
			Lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
				mu.Lock()
				defer mu.Unlock()
				calls[host]++
				if addrs, ok := resp[host]; ok {
					return addrs, nil
				}
				return []netip.Addr{netip.MustParseAddr("203.0.113.10")}, nil
			},
		}

		hotDomains := make([]string, 8)
		for i := range hotDomains {
			hotDomains[i] = fmt.Sprintf("hot-%d.example.com", i)
			for range 4 {
				if _, err := d.resolve(context.Background(), hotDomains[i]); err != nil {
					t.Fatal(err)
				}
			}
		}

		for i := range 2 * maxDNSCacheEntries {
			if _, err := d.resolve(context.Background(), fmt.Sprintf("scan-%05d.noisy.example", i)); err != nil {
				t.Fatal(err)
			}
		}

		d.dnsMu.RLock()
		size := len(d.dnsCache)
		d.dnsMu.RUnlock()
		if size > maxDNSCacheEntries {
			t.Fatalf("dialer dnsCache size %d > max %d", size, maxDNSCacheEntries)
		}

		for _, hd := range hotDomains {
			if _, err := d.resolve(context.Background(), hd); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			c := calls[hd]
			mu.Unlock()
			if c != 1 {
				t.Fatalf("dialer hot domain %s was evicted by scan (lookups=%d, want 1)", hd, c)
			}
		}

		mu.Lock()
		resp["meta-gd.example"] = []netip.Addr{netip.MustParseAddr("169.254.169.254")}
		resp["priv-gd.example"] = []netip.Addr{netip.MustParseAddr("10.1.2.3")}
		mu.Unlock()
		for _, bad := range []string{"meta-gd.example", "priv-gd.example"} {
			if _, err := d.DialContext(context.Background(), "tcp", bad+":443"); !errors.Is(err, ErrForbiddenDestination) {
				t.Fatalf("DialContext(%s) = %v, want ErrForbiddenDestination", bad, err)
			}
			if _, cached := d.cachedAddrs(d.dnsCacheKey(bad), nowFn()); cached {
				t.Fatalf("forbidden/private host %s must never be cached", bad)
			}
		}

		advance(6 * time.Second)
		if _, cached := d.cachedAddrs(d.dnsCacheKey(hotDomains[0]), nowFn()); cached {
			t.Fatal("expired entry must not be returned after TTL")
		}

		var wg sync.WaitGroup
		for g := range 16 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := range 100 {
					h := fmt.Sprintf("gd-race-%d-%d.example", id, i)
					if i%4 == 0 {
						h = hotDomains[0]
					}
					_, _ = d.resolve(context.Background(), h)
				}
			}(g)
		}
		wg.Wait()
	})
	t.Run("Expired_entries_evicted_before_live_entries", func(t *testing.T) {
		type layoutCase struct {
			name        string
			reverse     bool
			interleaved bool
			initHand    int
		}
		cases := []layoutCase{
			{name: "expired_before_live_hand_0", reverse: false, initHand: 0},
			{name: "live_before_expired_hand_0", reverse: true, initHand: 0},
			{name: "live_before_expired_nonzero_hand", reverse: true, initHand: maxProxyDNSCacheEntries / 2},
			{name: "interleaved_nonzero_hand", interleaved: true, initHand: maxProxyDNSCacheEntries / 3},
		}

		for _, tc := range cases {
			t.Run("Proxy/"+tc.name, func(t *testing.T) {
				var curNow atomic.Int64
				curNow.Store(time.Unix(1_700_000_000, 0).UnixNano())
				nowFn := func() time.Time { return time.Unix(0, curNow.Load()).UTC() }
				advance := func(d time.Duration) { curNow.Add(int64(d)) }

				p := &Proxy{
					Now:          nowFn,
					dnsTTL:       5 * time.Second,
					Logger:       slog.New(slog.DiscardHandler),
					BlockPrivate: true,
				}
				var liveKeys []proxyDNSKey
				var expKey proxyDNSKey
				switch {
				case tc.interleaved:
					expSlot := 3
					advance(3 * time.Second)
					for i := range maxProxyDNSCacheEntries {
						k := proxyDNSKey{host: fmt.Sprintf("slot-%04d.example", i)}
						if i == expSlot {
							expKey = k
							p.storeCachedProxyAddrs(k, []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nowFn().Add(-3*time.Second))
							continue
						}
						p.storeCachedProxyAddrs(k, []netip.Addr{netip.MustParseAddr("140.82.112.4")}, nowFn())
						liveKeys = append(liveKeys, k)
					}
				case tc.reverse:
					advance(3 * time.Second)
					for i := range maxProxyDNSCacheEntries - 1 {
						k := proxyDNSKey{host: fmt.Sprintf("live-%04d.example", i)}
						p.storeCachedProxyAddrs(k, []netip.Addr{netip.MustParseAddr("140.82.112.4")}, nowFn())
						liveKeys = append(liveKeys, k)
					}
					expKey = proxyDNSKey{host: "expired-tail.example"}
					p.storeCachedProxyAddrs(expKey, []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nowFn().Add(-3*time.Second))
				default:
					for i := range maxProxyDNSCacheEntries - 1 {
						k := proxyDNSKey{host: fmt.Sprintf("old-%04d.example", i)}
						p.storeCachedProxyAddrs(k, []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nowFn())
						for range maxDNSCacheScore {
							_, _ = p.cachedProxyAddrs(k, nowFn())
						}
					}
					expKey = proxyDNSKey{host: "old-0000.example"}
					advance(3 * time.Second)
					freshKey := proxyDNSKey{host: "fresh-unhit.example"}
					p.storeCachedProxyAddrs(freshKey, []netip.Addr{netip.MustParseAddr("140.82.112.4")}, nowFn())
					liveKeys = append(liveKeys, freshKey)
				}

				p.dnsMu.Lock()
				p.dnsHand = tc.initHand
				p.dnsMu.Unlock()

				advance(3 * time.Second)
				p.storeCachedProxyAddrs(proxyDNSKey{host: "new-entry.example"}, []netip.Addr{netip.MustParseAddr("140.82.112.5")}, nowFn())

				if _, stillThere := p.dnsCache[expKey]; stillThere && (tc.reverse || tc.interleaved) {
					t.Fatalf("expired key %v was not evicted", expKey)
				}
				for _, lk := range liveKeys {
					addrs, ok := p.cachedProxyAddrs(lk, nowFn())
					if !ok || len(addrs) != 1 || addrs[0] != netip.MustParseAddr("140.82.112.4") {
						t.Fatalf("live unhit entry %v was evicted instead of expired slot: ok=%v addrs=%v", lk, ok, addrs)
					}
				}
			})

			t.Run("GuardedDialer/"+tc.name, func(t *testing.T) {
				var curNow atomic.Int64
				curNow.Store(time.Unix(1_700_000_000, 0).UnixNano())
				nowFn := func() time.Time { return time.Unix(0, curNow.Load()).UTC() }
				advance := func(d time.Duration) { curNow.Add(int64(d)) }

				d := &GuardedDialer{
					now:    nowFn,
					dnsTTL: 5 * time.Second,
				}
				var liveKeys []string
				var expKey string
				initHand := tc.initHand % maxDNSCacheEntries
				switch {
				case tc.interleaved:
					expSlot := 3
					advance(3 * time.Second)
					for i := range maxDNSCacheEntries {
						k := fmt.Sprintf("slot-%04d.example", i)
						if i == expSlot {
							expKey = k
							d.storeCachedAddrs(k, []netip.Addr{netip.MustParseAddr("203.0.113.1")}, nowFn().Add(-3*time.Second))
							continue
						}
						d.storeCachedAddrs(k, []netip.Addr{netip.MustParseAddr("203.0.113.2")}, nowFn())
						liveKeys = append(liveKeys, k)
					}
				case tc.reverse:
					advance(3 * time.Second)
					for i := range maxDNSCacheEntries - 1 {
						k := fmt.Sprintf("live-%04d.example", i)
						d.storeCachedAddrs(k, []netip.Addr{netip.MustParseAddr("203.0.113.2")}, nowFn())
						liveKeys = append(liveKeys, k)
					}
					expKey = "expired-tail.example"
					d.storeCachedAddrs(expKey, []netip.Addr{netip.MustParseAddr("203.0.113.1")}, nowFn().Add(-3*time.Second))
				default:
					for i := range maxDNSCacheEntries - 1 {
						k := fmt.Sprintf("old-%04d.example", i)
						d.storeCachedAddrs(k, []netip.Addr{netip.MustParseAddr("203.0.113.1")}, nowFn())
						for range maxDNSCacheScore {
							_, _ = d.cachedAddrs(k, nowFn())
						}
					}
					expKey = "old-0000.example"
					advance(3 * time.Second)
					freshKey := "fresh-unhit.example"
					d.storeCachedAddrs(freshKey, []netip.Addr{netip.MustParseAddr("203.0.113.2")}, nowFn())
					liveKeys = append(liveKeys, freshKey)
				}

				d.dnsMu.Lock()
				d.dnsHand = initHand
				d.dnsMu.Unlock()

				advance(3 * time.Second)
				d.storeCachedAddrs("new-entry.example", []netip.Addr{netip.MustParseAddr("203.0.113.3")}, nowFn())

				if _, stillThere := d.dnsCache[expKey]; stillThere && (tc.reverse || tc.interleaved) {
					t.Fatalf("expired key %q was not evicted", expKey)
				}
				for _, lk := range liveKeys {
					addrs, ok := d.cachedAddrs(lk, nowFn())
					if !ok || len(addrs) != 1 || addrs[0] != netip.MustParseAddr("203.0.113.2") {
						t.Fatalf("live unhit dialer entry %q was evicted instead of expired slot: ok=%v addrs=%v", lk, ok, addrs)
					}
				}
			})
		}
	})
	t.Run("Refreshing_oldest_entry_advances_minExp", func(t *testing.T) {
		base := time.Unix(1_700_000_000, 0).UTC()
		var curNow atomic.Int64
		curNow.Store(base.UnixNano())
		nowFn := func() time.Time { return time.Unix(0, curNow.Load()).UTC() }
		advance := func(d time.Duration) { curNow.Add(int64(d)) }

		p := &Proxy{
			Now:          nowFn,
			dnsTTL:       5 * time.Second,
			Logger:       slog.New(slog.DiscardHandler),
			BlockPrivate: true,
		}
		oldestKey := proxyDNSKey{host: "oldest.example"}
		p.storeCachedProxyAddrs(oldestKey, []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nowFn())
		if got := p.dnsMinExp; !got.Equal(base.Add(5 * time.Second)) {
			t.Fatalf("initial proxy dnsMinExp = %v, want %v", got, base.Add(5*time.Second))
		}

		advance(3 * time.Second)
		secondExp := nowFn().Add(5 * time.Second)
		for i := range maxProxyDNSCacheEntries - 1 {
			k := proxyDNSKey{host: fmt.Sprintf("later-%04d.example", i)}
			p.storeCachedProxyAddrs(k, []netip.Addr{netip.MustParseAddr("140.82.112.4")}, nowFn())
		}
		if got := p.dnsMinExp; !got.Equal(base.Add(5 * time.Second)) {
			t.Fatalf("proxy dnsMinExp before refresh = %v, want %v", got, base.Add(5*time.Second))
		}

		advance(3 * time.Second)
		p.storeCachedProxyAddrs(oldestKey, []netip.Addr{netip.MustParseAddr("140.82.112.5")}, nowFn())
		if got := p.dnsMinExp; !got.Equal(secondExp) {
			t.Fatalf("proxy dnsMinExp after refreshing oldest entry = %v, want %v", got, secondExp)
		}
		if !nowFn().Before(p.dnsMinExp) {
			t.Fatalf("expected now (%v) < dnsMinExp (%v) so subsequent inserts bypass expired scan", nowFn(), p.dnsMinExp)
		}

		p.storeCachedProxyAddrs(proxyDNSKey{host: "subsequent.example"}, []netip.Addr{netip.MustParseAddr("140.82.112.6")}, nowFn())
		if got := p.dnsMinExp; !got.Equal(secondExp) {
			t.Fatalf("proxy dnsMinExp after subsequent live insert = %v, want %v", got, secondExp)
		}

		d := &GuardedDialer{
			now:    nowFn,
			dnsTTL: 5 * time.Second,
		}
		curNow.Store(base.UnixNano())
		d.storeCachedAddrs("oldest.example", []netip.Addr{netip.MustParseAddr("203.0.113.1")}, nowFn())
		advance(3 * time.Second)
		dSecondExp := nowFn().Add(5 * time.Second)
		for i := range maxDNSCacheEntries - 1 {
			d.storeCachedAddrs(fmt.Sprintf("later-%04d.example", i), []netip.Addr{netip.MustParseAddr("203.0.113.2")}, nowFn())
		}
		advance(3 * time.Second)
		d.storeCachedAddrs("oldest.example", []netip.Addr{netip.MustParseAddr("203.0.113.3")}, nowFn())
		if got := d.dnsMinExp; !got.Equal(dSecondExp) {
			t.Fatalf("dialer dnsMinExp after refreshing oldest entry = %v, want %v", got, dSecondExp)
		}
		if !nowFn().Before(d.dnsMinExp) {
			t.Fatalf("expected dialer now (%v) < dnsMinExp (%v)", nowFn(), d.dnsMinExp)
		}
	})
}

func TestProxyPolicyCacheIncrementalEvictionCyclic257AndHotInterleaved(t *testing.T) {
	t.Run("cyclic_257_policies", func(t *testing.T) {
		var compiles atomic.Int64
		p := &Proxy{
			Now:          func() time.Time { return now },
			Logger:       slog.New(slog.DiscardHandler),
			Report:       discardReporter{},
			BlockPrivate: true,
			policyCompileFn: func(pol Policy) *Matcher {
				compiles.Add(1)
				return pol.Compile()
			},
		}
		policies := make([]Policy, maxProxyPolicyCacheEntries+1)
		for i := range policies {
			policies[i] = Policy{Rules: []Rule{{
				Domain: fmt.Sprintf("cyc-%03d.example.net", i),
				Action: ActionAllow,
				Ports:  []uint16{443},
			}}}
		}

		for _, pol := range policies {
			_ = p.compilePolicy(pol)
		}
		round1 := compiles.Swap(0)
		if round1 != int64(len(policies)) {
			t.Fatalf("round 1 cold compiles = %d, want %d", round1, len(policies))
		}

		for round := 2; round <= 4; round++ {
			for i, pol := range policies {
				m := p.compilePolicy(pol)
				if !m.DomainAllowed(fmt.Sprintf("cyc-%03d.example.net", i), 443, now) {
					t.Fatalf("round %d policy %d failed match", round, i)
				}
			}
			c := compiles.Swap(0)
			if c > 32 {
				t.Fatalf("round %d cyclic 257 policies triggered %d compiles (cache wipe regression; want <= 32)", round, c)
			}
		}

		p.policyMu.RLock()
		nSlots := len(p.policySlots)
		p.policyMu.RUnlock()
		if nSlots != maxProxyPolicyCacheEntries {
			t.Fatalf("policySlots len = %d, want %d", nSlots, maxProxyPolicyCacheEntries)
		}
	})

	t.Run("hot_policies_survive_cold_interleave_and_working_set_shift", func(t *testing.T) {
		var compiles atomic.Int64
		p := &Proxy{
			Now:          func() time.Time { return now },
			Logger:       slog.New(slog.DiscardHandler),
			Report:       discardReporter{},
			BlockPrivate: true,
			policyCompileFn: func(pol Policy) *Matcher {
				compiles.Add(1)
				return pol.Compile()
			},
		}

		hotPolicies := make([]Policy, 8)
		hotMatchers := make([]*Matcher, len(hotPolicies))
		for i := range hotPolicies {
			hotPolicies[i] = Policy{Rules: []Rule{{
				Domain: fmt.Sprintf("hot-%02d.github.com", i),
				Action: ActionAllow,
				Ports:  []uint16{443},
			}}}
			for range 4 {
				hotMatchers[i] = p.compilePolicy(hotPolicies[i])
			}
		}
		if got := compiles.Load(); got != int64(len(hotPolicies)) {
			t.Fatalf("hot warmup compiles = %d, want %d", got, len(hotPolicies))
		}

		for i := range maxProxyPolicyCacheEntries + 100 {
			cold := Policy{Rules: []Rule{{
				Domain: fmt.Sprintf("cold-%04d.noisy.example", i),
				Action: ActionAllow,
				Ports:  []uint16{443},
			}}}
			_ = p.compilePolicy(cold)
			if i%16 == 0 {
				hIdx := (i / 16) % len(hotPolicies)
				before := compiles.Load()
				m := p.compilePolicy(hotPolicies[hIdx])
				if compiles.Load() != before || m != hotMatchers[hIdx] {
					t.Fatalf("hot policy %d was evicted/recompiled during cold interleave at i=%d", hIdx, i)
				}
			}
		}
		for i, hp := range hotPolicies {
			before := compiles.Load()
			if m := p.compilePolicy(hp); compiles.Load() != before || m != hotMatchers[i] {
				t.Fatalf("hot policy %d failed to survive cold scan", i)
			}
		}

		newSet := make([]Policy, 64)
		for i := range newSet {
			newSet[i] = Policy{Rules: []Rule{{
				Domain: fmt.Sprintf("shifted-%02d.example.org", i),
				Action: ActionAllow,
				Ports:  []uint16{443},
			}}}
			_ = p.compilePolicy(newSet[i])
		}
		compiles.Store(0)
		for range 3 {
			for i, np := range newSet {
				if m := p.compilePolicy(np); !m.DomainAllowed(fmt.Sprintf("shifted-%02d.example.org", i), 443, now) {
					t.Fatalf("shifted policy %d failed match", i)
				}
			}
		}
		if got := compiles.Load(); got != 0 {
			t.Fatalf("shifted working set triggered %d extra compiles, want 0", got)
		}
	})
}

func TestProxyCompilePolicySingleflightAndConcurrentMutation(t *testing.T) {
	t.Run("cold_stampede_compiles_once", func(t *testing.T) {
		const concurrency = 100
		pol := buildLargePolicy(500)

		var compiles atomic.Int64
		started := make(chan struct{}, 1)
		release := make(chan struct{})

		p := &Proxy{
			Now:          func() time.Time { return now },
			Logger:       slog.New(slog.DiscardHandler),
			Report:       discardReporter{},
			BlockPrivate: true,
			policyCompileFn: func(in Policy) *Matcher {
				compiles.Add(1)
				select {
				case started <- struct{}{}:
				default:
				}
				<-release
				return in.Compile()
			},
		}

		start := make(chan struct{})
		entered := make(chan struct{}, concurrency)
		out := make([]*Matcher, concurrency)
		var wg sync.WaitGroup
		wg.Add(concurrency)
		for i := range concurrency {
			go func(idx int) {
				defer wg.Done()
				<-start
				entered <- struct{}{}
				out[idx] = p.compilePolicy(pol)
			}(i)
		}
		close(start)
		for range concurrency {
			<-entered
		}
		<-started
		time.Sleep(10 * time.Millisecond)
		close(release)
		wg.Wait()

		if got := compiles.Load(); got != 1 {
			t.Fatalf("100 concurrent cold compilePolicy calls compiled %d times, want 1", got)
		}
		for i := range concurrency {
			if out[i] == nil || out[i] != out[0] {
				t.Fatalf("worker %d received distinct *Matcher", i)
			}
		}
	})

	t.Run("concurrent_mutation_falls_back_safely", func(t *testing.T) {
		leaderStarted := make(chan struct{}, 1)
		releaseLeader := make(chan struct{})
		var calls atomic.Int64

		leaderPol := Policy{Rules: []Rule{{Domain: "api.github.com", Action: ActionAllow, Ports: []uint16{443}}}}
		waiterPol := Policy{Rules: []Rule{{Domain: "api.github.com", Action: ActionAllow, Ports: []uint16{443}}}}

		p := &Proxy{
			Now:          func() time.Time { return now },
			Logger:       slog.New(slog.DiscardHandler),
			Report:       discardReporter{},
			BlockPrivate: true,
			policyCompileFn: func(in Policy) *Matcher {
				if calls.Add(1) == 1 {
					select {
					case leaderStarted <- struct{}{}:
					default:
					}
					<-releaseLeader
					leaderPol.Rules[0].Action = ActionDeny
				}
				return in.Compile()
			},
		}

		var (
			leaderM *Matcher
			waiterM *Matcher
			wg      sync.WaitGroup
		)
		wg.Add(1)
		go func() {
			defer wg.Done()
			leaderM = p.compilePolicy(leaderPol)
		}()
		<-leaderStarted

		wg.Add(1)
		go func() {
			defer wg.Done()
			waiterM = p.compilePolicy(waiterPol)
		}()
		time.Sleep(10 * time.Millisecond)
		close(releaseLeader)
		wg.Wait()

		if leaderM.DomainAllowed("api.github.com", 443, now) {
			t.Fatal("caller whose Policy was mutated in place during singleflight must not receive stale Allow matcher")
		}
		if !waiterM.DomainAllowed("api.github.com", 443, now) {
			t.Fatal("unmutated waiter must still receive shared Allow matcher")
		}
		if got := calls.Load(); got != 2 {
			t.Fatalf("compile count = %d, want 2 (1 shared Allow + 1 fallback Deny)", got)
		}
	})
}

func TestProxyPolicyForTransparentAsEndToEnd(t *testing.T) {
	pol := buildLargePolicy(500)
	hello13 := tls13ClientHello(t, "api.github.com")

	var (
		mu        sync.Mutex
		dialAddrs []string
		payloads  [][]byte
		compiles  atomic.Int64
	)
	rep := &recordingReporter{}
	p := &Proxy{
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
		},
		Dial: func(_ context.Context, _, addr string) (net.Conn, error) {
			var received bytes.Buffer
			mu.Lock()
			dialAddrs = append(dialAddrs, addr)
			idx := len(payloads)
			payloads = append(payloads, nil)
			mu.Unlock()
			c1, c2 := net.Pipe()
			go func() {
				defer func() { _ = c2.Close() }()
				_, _ = io.Copy(&received, c2)
				mu.Lock()
				payloads[idx] = bytes.Clone(received.Bytes())
				mu.Unlock()
			}()
			return c1, nil
		},
		Report:       rep,
		Now:          func() time.Time { return now },
		Logger:       slog.New(slog.DiscardHandler),
		SniffTimeout: time.Second,
		DialTimeout:  time.Second,
		BlockPrivate: true,
		policyCompileFn: func(in Policy) *Matcher {
			compiles.Add(1)
			return in.Compile()
		},
	}
	client := Client{InstanceID: "ins_1", TenantID: "t1", ProjectID: "p1", Policy: "p"}

	for i := range 5 {
		c, s := net.Pipe()
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() { _ = s.Close() }()
			p.TransparentAs(context.Background(), s, 443, client, pol)
		}()
		if _, err := c.Write(hello13); err != nil {
			t.Fatalf("iter %d write ClientHello: %v", i, err)
		}
		_ = c.Close()
		<-done
	}

	mu.Lock()
	if len(dialAddrs) != 5 {
		mu.Unlock()
		t.Fatalf("phase 1 dial calls = %d, want 5", len(dialAddrs))
	}
	for i, addr := range dialAddrs {
		if addr != "140.82.112.3:443" {
			mu.Unlock()
			t.Fatalf("phase 1 dial[%d] = %q, want 140.82.112.3:443", i, addr)
		}
	}
	mu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		allMatch := len(payloads) == 5
		for i := range payloads {
			if !bytes.Equal(payloads[i], hello13) {
				allMatch = false
				break
			}
		}
		mu.Unlock()
		if allMatch || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	for i, got := range payloads {
		if !bytes.Equal(got, hello13) {
			mu.Unlock()
			t.Fatalf("phase 1 upstream[%d] received %d bytes, want complete ClientHello (%d bytes)", i, len(got), len(hello13))
		}
	}
	mu.Unlock()

	rep.mu.Lock()
	blockCount := len(rep.events)
	rep.mu.Unlock()
	if blockCount != 0 {
		t.Fatalf("phase 1 unexpected block events = %d, want 0", blockCount)
	}
	p.policyMu.RLock()
	cached := len(p.policySlots)
	p.policyMu.RUnlock()
	if cached != 1 || compiles.Load() != 1 {
		t.Fatalf("phase 1 cache state: slots=%d compiles=%d, want 1/1", cached, compiles.Load())
	}

	lastIdx := len(pol.Rules) - 1
	pol.Rules[lastIdx].Action = ActionDeny
	cDeny, sDeny := net.Pipe()
	doneDeny := make(chan struct{})
	go func() {
		defer close(doneDeny)
		defer func() { _ = sDeny.Close() }()
		p.TransparentAs(context.Background(), sDeny, 443, client, pol)
	}()
	_, _ = cDeny.Write(hello13)
	_ = cDeny.Close()
	<-doneDeny

	mu.Lock()
	dialsAfterDeny := len(dialAddrs)
	mu.Unlock()
	if dialsAfterDeny != 5 {
		t.Fatalf("phase 2 mutated ActionDeny still dialed upstream (dials=%d, want 5)", dialsAfterDeny)
	}
	if lastBlock := rep.last(); lastBlock.Reason != ReasonDomainNotAllow || lastBlock.Host != "api.github.com" {
		t.Fatalf("phase 2 block event = %+v, want ReasonDomainNotAllow for api.github.com", lastBlock)
	}
	if got := compiles.Load(); got != 2 {
		t.Fatalf("phase 2 compiles = %d, want 2 after in-place mutation", got)
	}

	pol.Rules[lastIdx].Action = ActionAllow
	pol.Rules[lastIdx].Ports[0] = 8443
	cPort443, sPort443 := net.Pipe()
	donePort443 := make(chan struct{})
	go func() {
		defer close(donePort443)
		defer func() { _ = sPort443.Close() }()
		p.TransparentAs(context.Background(), sPort443, 443, client, pol)
	}()
	_, _ = cPort443.Write(hello13)
	_ = cPort443.Close()
	<-donePort443
	mu.Lock()
	dialsAfterPort443 := len(dialAddrs)
	mu.Unlock()
	if dialsAfterPort443 != 5 {
		t.Fatalf("phase 3 port 443 dialed after mutating port to 8443 (dials=%d, want 5)", dialsAfterPort443)
	}

	cPort8443, sPort8443 := net.Pipe()
	donePort8443 := make(chan struct{})
	go func() {
		defer close(donePort8443)
		defer func() { _ = sPort8443.Close() }()
		p.TransparentAs(context.Background(), sPort8443, 8443, client, pol)
	}()
	if _, err := cPort8443.Write(hello13); err != nil {
		t.Fatalf("phase 3 write ClientHello on 8443: %v", err)
	}
	_ = cPort8443.Close()
	<-donePort8443

	mu.Lock()
	if len(dialAddrs) != 6 || dialAddrs[5] != "140.82.112.3:8443" {
		mu.Unlock()
		t.Fatalf("phase 3 dialAddrs = %v, want 6th dial to 140.82.112.3:8443", dialAddrs)
	}
	mu.Unlock()
	deadline = time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		ok := len(payloads) == 6 && bytes.Equal(payloads[5], hello13)
		mu.Unlock()
		if ok || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	if !bytes.Equal(payloads[5], hello13) {
		mu.Unlock()
		t.Fatalf("phase 3 upstream[5] did not receive full ClientHello (%d bytes)", len(payloads[5]))
	}
	mu.Unlock()
}
