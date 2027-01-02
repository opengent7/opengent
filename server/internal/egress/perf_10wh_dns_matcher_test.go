package egress

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func buildRawDNSQuery(t *testing.T, name string, typ dnsmessage.Type, class dnsmessage.Class, opcode dnsmessage.OpCode) []byte {
	t.Helper()
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 42, OpCode: opcode, RecursionDesired: true})
	if err := b.StartQuestions(); err != nil {
		t.Fatal(err)
	}
	if err := b.Question(dnsmessage.Question{
		Name:  dnsmessage.MustNewName(name),
		Type:  typ,
		Class: class,
	}); err != nil {
		t.Fatal(err)
	}
	out, err := b.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDNSServerProxyIPForCalledOnlyOnAllowedA(t *testing.T) {
	knownClient := netip.MustParseAddr("172.28.112.7")
	unknownClient := netip.MustParseAddr("198.51.100.9")
	proxyIP := netip.MustParseAddr("172.28.112.1")
	var proxyIPCalls atomic.Int64

	srv := &DNSServer{
		Tables: testTables(t, knownClient),
		ProxyIPFor: func(client netip.Addr) netip.Addr {
			proxyIPCalls.Add(1)
			if client == knownClient {
				return proxyIP
			}
			return netip.Addr{}
		},
		TTL:    30,
		Report: discardReporter{},
		Now:    func() time.Time { return now },
		Logger: slog.New(slog.DiscardHandler),
	}

	cases := []struct {
		name         string
		client       netip.Addr
		req          []byte
		wantRCode    dnsmessage.RCode
		wantAnswers  int
		wantProxyIP  bool
		wantCallback int64
	}{
		{
			name:         "unknown_client_refused",
			client:       unknownClient,
			req:          buildRawDNSQuery(t, "github.com.", dnsmessage.TypeA, dnsmessage.ClassINET, 0),
			wantRCode:    dnsmessage.RCodeRefused,
			wantCallback: 0,
		},
		{
			name:         "nonzero_opcode_notimp",
			client:       knownClient,
			req:          buildRawDNSQuery(t, "github.com.", dnsmessage.TypeA, dnsmessage.ClassINET, 2),
			wantRCode:    dnsmessage.RCodeNotImplemented,
			wantCallback: 0,
		},
		{
			name:         "non_inet_class_notimp",
			client:       knownClient,
			req:          buildRawDNSQuery(t, "github.com.", dnsmessage.TypeA, dnsmessage.ClassCHAOS, 0),
			wantRCode:    dnsmessage.RCodeNotImplemented,
			wantCallback: 0,
		},
		{
			name:         "denied_A_nxdomain",
			client:       knownClient,
			req:          buildRawDNSQuery(t, "evil.example.com.", dnsmessage.TypeA, dnsmessage.ClassINET, 0),
			wantRCode:    dnsmessage.RCodeNameError,
			wantCallback: 0,
		},
		{
			name:         "denied_AAAA_nxdomain",
			client:       knownClient,
			req:          buildRawDNSQuery(t, "evil.example.com.", dnsmessage.TypeAAAA, dnsmessage.ClassINET, 0),
			wantRCode:    dnsmessage.RCodeNameError,
			wantCallback: 0,
		},
		{
			name:         "allowed_AAAA_noerror_no_answer",
			client:       knownClient,
			req:          buildRawDNSQuery(t, "github.com.", dnsmessage.TypeAAAA, dnsmessage.ClassINET, 0),
			wantRCode:    dnsmessage.RCodeSuccess,
			wantAnswers:  0,
			wantCallback: 0,
		},
		{
			name:         "allowed_TXT_noerror_no_answer",
			client:       knownClient,
			req:          buildRawDNSQuery(t, "github.com.", dnsmessage.TypeTXT, dnsmessage.ClassINET, 0),
			wantRCode:    dnsmessage.RCodeSuccess,
			wantAnswers:  0,
			wantCallback: 0,
		},
		{
			name:         "allowed_A_returns_proxy_ip",
			client:       knownClient,
			req:          buildRawDNSQuery(t, "github.com.", dnsmessage.TypeA, dnsmessage.ClassINET, 0),
			wantRCode:    dnsmessage.RCodeSuccess,
			wantAnswers:  1,
			wantProxyIP:  true,
			wantCallback: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			proxyIPCalls.Store(0)
			raw, err := srv.Answer(tc.client, tc.req)
			if err != nil {
				t.Fatalf("Answer failed: %v", err)
			}
			var msg dnsmessage.Message
			if err := msg.Unpack(raw); err != nil {
				t.Fatalf("Unpack failed: %v", err)
			}
			if msg.RCode != tc.wantRCode {
				t.Fatalf("RCode = %v, want %v", msg.RCode, tc.wantRCode)
			}
			if len(msg.Answers) != tc.wantAnswers {
				t.Fatalf("len(Answers) = %d, want %d", len(msg.Answers), tc.wantAnswers)
			}
			if got := proxyIPCalls.Load(); got != tc.wantCallback {
				t.Fatalf("ProxyIPFor calls = %d, want %d", got, tc.wantCallback)
			}
			if tc.wantProxyIP {
				aRec, ok := msg.Answers[0].Body.(*dnsmessage.AResource)
				if !ok || netip.AddrFrom4(aRec.A) != proxyIP {
					t.Fatalf("answer = %#v, want %v", msg.Answers[0].Body, proxyIP)
				}
			}
		})
	}
}

func TestDNSServerServeUDPSlowLoggerNoHOLAndCleanShutdown(t *testing.T) {
	for _, procs := range []int{0, 1} {
		name := "default_procs"
		if procs == 1 {
			name = "gomaxprocs_1"
		}
		t.Run(name, func(t *testing.T) {
			if procs > 0 {
				prev := runtime.GOMAXPROCS(procs)
				defer runtime.GOMAXPROCS(prev)
			}
			runtime.GC()
			time.Sleep(15 * time.Millisecond)
			baseG := runtime.NumGoroutine()

			udpConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			slow := &slowSlogHandler{delay: 10 * time.Millisecond}
			report := NewAsyncLogReporter(ctx, slog.New(slow))
			srv := &DNSServer{
				Tables:  testTables(t, loopback),
				ProxyIP: loopback,
				TTL:     30,
				Report:  report,
				Now:     func() time.Time { return now },
				Logger:  slog.New(slog.DiscardHandler),
			}
			done := make(chan error, 1)
			go func() { done <- srv.ServeUDP(ctx, udpConn) }()

			qAllowed := dnsQuery(t, "github.com.", dnsmessage.TypeA)
			qBlocked := dnsQuery(t, "evil.example.com.", dnsmessage.TypeA)
			srvAddr := udpConn.LocalAddr().String()

			const workers = 8
			const perWorker = 25
			start := time.Now()
			var wg sync.WaitGroup
			errCh := make(chan error, workers)
			for w := range workers {
				wg.Add(1)
				go func(id int) {
					defer wg.Done()
					c, err := net.DialTimeout("udp", srvAddr, 2*time.Second)
					if err != nil {
						errCh <- err
						return
					}
					defer func() { _ = c.Close() }()
					buf := make([]byte, 512)
					for i := range perWorker {
						q := qAllowed
						wantRCode := dnsmessage.RCodeSuccess
						if (id+i)%2 == 0 {
							q = qBlocked
							wantRCode = dnsmessage.RCodeNameError
						}
						_ = c.SetDeadline(time.Now().Add(2 * time.Second))
						if _, err := c.Write(q); err != nil {
							errCh <- err
							return
						}
						n, err := c.Read(buf)
						if err != nil {
							errCh <- err
							return
						}
						var m dnsmessage.Message
						if err := m.Unpack(buf[:n]); err != nil {
							errCh <- err
							return
						}
						if m.RCode != wantRCode {
							errCh <- fmt.Errorf("got rcode %v, want %v", m.RCode, wantRCode)
							return
						}
					}
				}(w)
			}
			wg.Wait()
			close(errCh)
			for err := range errCh {
				t.Fatal(err)
			}
			if elapsed := time.Since(start); elapsed > 600*time.Millisecond {
				t.Fatalf("200 UDP queries with 100 blocked under 10ms logger took %v (expected < 600ms without HOL blocking)", elapsed)
			}

			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("ServeUDP returned error on cancel: %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("ServeUDP did not stop after ctx cancel")
			}
			closeStart := time.Now()
			report.Close()
			if closeElapsed := time.Since(closeStart); closeElapsed > 250*time.Millisecond {
				t.Fatalf("report.Close() took %v, expected prompt exit", closeElapsed)
			}

			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				runtime.GC()
				if runtime.NumGoroutine() <= baseG+2 {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if got := runtime.NumGoroutine(); got > baseG+2 {
				t.Fatalf("goroutines leaked: before=%d after=%d", baseG, got)
			}
		})
	}
}

func TestLogReporterZeroValueNoLeakAndAsyncOverflowNonBlocking(t *testing.T) {
	runtime.GC()
	time.Sleep(15 * time.Millisecond)
	baseG := runtime.NumGoroutine()

	bare := &LogReporter{Logger: slog.New(slog.DiscardHandler)}
	for range 100 {
		bare.Blocked(BlockEvent{Host: "evil.example.com", Reason: ReasonDNSNotAllowed})
	}
	bare.Close()
	if got := runtime.NumGoroutine(); got > baseG+1 {
		t.Fatalf("bare LogReporter spawned goroutines: before=%d after=%d", baseG, got)
	}

	slow := &slowSlogHandler{delay: 20 * time.Millisecond}
	async := NewAsyncLogReporter(t.Context(), slog.New(slow))
	start := time.Now()
	const burst = defaultLogReporterQueueSize * 3
	for i := range burst {
		async.Blocked(BlockEvent{Host: fmt.Sprintf("h%d.example.com", i), Reason: ReasonDNSNotAllowed})
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("async Blocked burst blocked caller for %v", elapsed)
	}
	if async.Dropped() == 0 {
		t.Fatalf("expected overflow drops for %d events with queue=%d", burst, defaultLogReporterQueueSize)
	}
	closeStart := time.Now()
	async.Close()
	if elapsed := time.Since(closeStart); elapsed > 300*time.Millisecond {
		t.Fatalf("async.Close() blocked for %v", elapsed)
	}
	async.Blocked(BlockEvent{Host: "post-close.example.com", Reason: ReasonDNSNotAllowed})
}

type accountingSlogHandler struct {
	delay     time.Duration
	onFirst   func()
	firstOnce sync.Once
	blockLogs atomic.Uint64
	warnLogs  atomic.Uint64
	warnTotal atomic.Uint64
}

func (h *accountingSlogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *accountingSlogHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "egress blocked" {
		h.firstOnce.Do(func() {
			if h.onFirst != nil {
				h.onFirst()
			}
		})
		if h.delay > 0 {
			time.Sleep(h.delay)
		}
		h.blockLogs.Add(1)
		return nil
	}
	if r.Level == slog.LevelWarn && r.Message == "egress block logs dropped" {
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "total_dropped" {
				h.warnTotal.Store(a.Value.Uint64())
			}
			return true
		})
		h.warnLogs.Add(1)
	}
	return nil
}

func (h *accountingSlogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *accountingSlogHandler) WithGroup(string) slog.Handler { return h }

func TestLogReporterExactShutdownAccountingAndConcurrentLifecycle(t *testing.T) {
	t.Run("blocked_handler_shutdown_exact_accounting_and_warn", func(t *testing.T) {
		firstStarted := make(chan struct{})
		releaseFirst := make(chan struct{})
		h := &accountingSlogHandler{
			onFirst: func() {
				close(firstStarted)
				<-releaseFirst
			},
		}
		r := newAsyncLogReporterWithOptions(t.Context(), slog.New(h), 16, 150*time.Millisecond, 5*time.Second)

		const total = 64
		for i := range total {
			r.Blocked(BlockEvent{Host: fmt.Sprintf("host-%d.example.com", i), Reason: ReasonDNSNotAllowed})
		}
		<-firstStarted

		closeDone := make(chan struct{})
		go func() {
			r.Close()
			close(closeDone)
		}()
		time.Sleep(15 * time.Millisecond)
		close(releaseFirst)

		select {
		case <-closeDone:
		case <-time.After(time.Second):
			t.Fatal("Close() did not complete promptly")
		}
		select {
		case <-r.async.doneCh:
		case <-time.After(time.Second):
			t.Fatal("worker did not finish shutdown")
		}

		logged := r.Logged()
		dropped := r.Dropped()
		if logged != h.blockLogs.Load() {
			t.Fatalf("Logged()=%d != handler blockLogs=%d", logged, h.blockLogs.Load())
		}
		if logged+dropped != total {
			t.Fatalf("accounting mismatch: logged(%d) + dropped(%d) = %d, want %d", logged, dropped, logged+dropped, total)
		}
		if dropped == 0 {
			t.Fatal("expected dropped > 0 for blocked handler overflow")
		}
		if h.warnLogs.Load() == 0 {
			t.Fatal("expected warning log reporting dropped egress block events")
		}
		if got := h.warnTotal.Load(); got != dropped {
			t.Fatalf("warn log total_dropped = %d, want %d", got, dropped)
		}
	})

	t.Run("hung_handler_beyond_drain_budget_bounds_close_and_drops_remaining", func(t *testing.T) {
		firstStarted := make(chan struct{})
		releaseFirst := make(chan struct{})
		h := &accountingSlogHandler{
			onFirst: func() {
				close(firstStarted)
				<-releaseFirst
			},
		}
		const budget = 20 * time.Millisecond
		r := newAsyncLogReporterWithOptions(t.Context(), slog.New(h), 16, budget, 5*time.Second)

		const total = 64
		for i := range total {
			r.Blocked(BlockEvent{Host: fmt.Sprintf("hung-%d.example.com", i), Reason: ReasonDNSNotAllowed})
		}
		<-firstStarted

		closeStart := time.Now()
		r.Close()
		closeElapsed := time.Since(closeStart)
		if closeElapsed > 65*time.Millisecond {
			t.Fatalf("Close() waited %v with %v drain budget while handler hung", closeElapsed, budget)
		}

		time.Sleep(60 * time.Millisecond)
		close(releaseFirst)
		select {
		case <-r.async.doneCh:
		case <-time.After(time.Second):
			t.Fatal("worker did not exit after hung handler unblocked")
		}

		if got := r.Logged(); got != 1 {
			t.Fatalf("Logged() = %d, want 1 (queued events after expired deadline must not get an extra budget)", got)
		}
		if got := r.Dropped(); got != total-1 {
			t.Fatalf("Dropped() = %d, want %d", got, total-1)
		}
		if h.blockLogs.Load() != 1 {
			t.Fatalf("handler blockLogs = %d, want 1", h.blockLogs.Load())
		}
		if h.warnLogs.Load() != 0 {
			t.Fatalf("warnLogs = %d, want 0 (must not call hung handler after deadline expired)", h.warnLogs.Load())
		}
	})

	t.Run("periodic_warn_period_elapsed_during_hung_shutdown_skips_warn", func(t *testing.T) {
		firstStarted := make(chan struct{})
		releaseFirst := make(chan struct{})
		h := &accountingSlogHandler{
			onFirst: func() {
				close(firstStarted)
				<-releaseFirst
			},
		}
		const (
			budget        = 20 * time.Millisecond
			dropLogPeriod = 10 * time.Millisecond
		)
		r := newAsyncLogReporterWithOptions(t.Context(), slog.New(h), 16, budget, dropLogPeriod)

		const total = 64
		for i := range total {
			r.Blocked(BlockEvent{Host: fmt.Sprintf("warn-past-deadline-%d.example.com", i), Reason: ReasonDNSNotAllowed})
		}
		<-firstStarted

		closeStart := time.Now()
		r.Close()
		if elapsed := time.Since(closeStart); elapsed > 65*time.Millisecond {
			t.Fatalf("Close() waited %v with %v budget", elapsed, budget)
		}

		time.Sleep(35 * time.Millisecond)
		close(releaseFirst)
		select {
		case <-r.async.doneCh:
		case <-time.After(time.Second):
			t.Fatal("worker did not exit after handler returned")
		}

		if got := h.warnLogs.Load(); got != 0 {
			t.Fatalf("warnLogs = %d, want 0 (periodic warning must not bypass expired shutdown deadline)", got)
		}
		if got := r.Logged(); got != 1 {
			t.Fatalf("Logged() = %d, want 1", got)
		}
		if got := r.Dropped(); got != total-1 {
			t.Fatalf("Dropped() = %d, want %d", got, total-1)
		}
	})

	t.Run("burst_then_idle_fires_periodic_drop_warning_before_close", func(t *testing.T) {
		firstStarted := make(chan struct{})
		releaseFirst := make(chan struct{})
		h := &accountingSlogHandler{
			onFirst: func() {
				close(firstStarted)
				<-releaseFirst
			},
		}
		r := newAsyncLogReporterWithOptions(t.Context(), slog.New(h), 8, 100*time.Millisecond, 25*time.Millisecond)
		defer r.Close()

		const total = 40
		for i := range total {
			r.Blocked(BlockEvent{Host: fmt.Sprintf("burst-%d.example.com", i), Reason: ReasonDNSNotAllowed})
		}
		<-firstStarted
		close(releaseFirst)

		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if h.warnLogs.Load() > 0 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if h.warnLogs.Load() == 0 {
			t.Fatal("expected periodic drop warning to fire while idle after burst before Close()")
		}
		if got, want := h.warnTotal.Load(), r.Dropped(); got != want || want == 0 {
			t.Fatalf("idle warn total_dropped = %d, r.Dropped() = %d (want equal and > 0)", got, want)
		}
	})

	t.Run("concurrent_blocked_and_idempotent_close_race", func(t *testing.T) {
		h := &accountingSlogHandler{delay: 50 * time.Microsecond}
		r := newAsyncLogReporterWithOptions(t.Context(), slog.New(h), 32, 25*time.Millisecond, 10*time.Millisecond)

		const producers = 16
		const perProducer = 100
		var wg sync.WaitGroup
		for p := range producers {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := range perProducer {
					r.Blocked(BlockEvent{Host: fmt.Sprintf("p%d-%d.example.com", id, i), Reason: ReasonDNSNotAllowed})
				}
			}(p)
		}
		var closeWg sync.WaitGroup
		for range 4 {
			closeWg.Add(1)
			go func() {
				defer closeWg.Done()
				time.Sleep(2 * time.Millisecond)
				r.Close()
			}()
		}
		wg.Wait()
		closeWg.Wait()
		r.Close()
		select {
		case <-r.async.doneCh:
		case <-time.After(5 * time.Second):
			t.Fatal("worker did not exit after concurrent Close()")
		}

		const wantTotal = producers * perProducer
		if got := r.Logged() + r.Dropped(); got != wantTotal {
			t.Fatalf("concurrent shutdown accounting mismatch: logged(%d)+dropped(%d)=%d, want %d",
				r.Logged(), r.Dropped(), got, wantTotal)
		}
		if r.Logged() != h.blockLogs.Load() {
			t.Fatalf("Logged()=%d != handler blockLogs=%d", r.Logged(), h.blockLogs.Load())
		}
	})
}

func TestTunnelEgressMatcherCacheCLOCKEviction(t *testing.T) {
	t.Run("default_4096_holds_2048_without_eviction", func(t *testing.T) {
		sets := buildDistinctProtoRules(2048, 20)
		var compiles atomic.Int64
		te := NewTunnelEgress(TunnelEgressConfig{
			BlockPrivate: true,
			Logger:       slog.New(slog.DiscardHandler),
			Now:          time.Now,
		})
		defer te.Close()
		te.compileRulesFn = func(r *tunnelv1.EgressRules) (*Matcher, error) {
			compiles.Add(1)
			return compileProtoRules(r)
		}
		for _, r := range sets {
			if _, err := te.compileCachedRules(r); err != nil {
				t.Fatal(err)
			}
		}
		if got := compiles.Load(); got != 2048 {
			t.Fatalf("cold compiles = %d, want 2048", got)
		}
		for range 2 {
			for _, r := range sets {
				if _, err := te.compileCachedRules(r); err != nil {
					t.Fatal(err)
				}
			}
		}
		if got := compiles.Load(); got != 2048 {
			t.Fatalf("warm passes triggered extra compiles: got %d, want 2048", got)
		}
	})

	t.Run("cyclic_cap_plus_one_avoids_clear_cliff", func(t *testing.T) {
		const cacheCap = 64
		sets := buildDistinctProtoRules(cacheCap+1, 10)
		var compiles atomic.Int64
		te := NewTunnelEgress(TunnelEgressConfig{
			BlockPrivate: true,
			Logger:       slog.New(slog.DiscardHandler),
			Now:          time.Now,
		})
		defer te.Close()
		te.matcherCacheCap = cacheCap
		te.compileRulesFn = func(r *tunnelv1.EgressRules) (*Matcher, error) {
			compiles.Add(1)
			return compileProtoRules(r)
		}

		for _, r := range sets {
			if _, err := te.compileCachedRules(r); err != nil {
				t.Fatal(err)
			}
		}
		compiles.Store(0)

		const rounds = 5
		for range rounds {
			for _, r := range sets {
				if _, err := te.compileCachedRules(r); err != nil {
					t.Fatal(err)
				}
			}
		}
		te.matcherMu.RLock()
		gotLen := len(te.matcherCache)
		te.matcherMu.RUnlock()
		if gotLen != cacheCap {
			t.Fatalf("matcherCache len = %d, want %d", gotLen, cacheCap)
		}
		totalLookups := rounds * len(sets)
		misses := int(compiles.Load())
		if misses*10 > totalLookups {
			t.Fatalf("cyclic cap+1 misses = %d / %d (CLOCK eviction should keep >90%% hit rate vs 0%% clear() thrash)", misses, totalLookups)
		}
	})

	t.Run("hot_entries_survive_cold_scan_concurrent", func(t *testing.T) {
		const cacheCap = 32
		hot := buildDistinctProtoRules(8, 10)
		cold := buildDistinctProtoRules(128, 10)
		for i := range cold {
			cold[i].Rules[0].Domain = fmt.Sprintf("cold-%04d.example.net", i)
		}
		var hotCompiles atomic.Int64
		te := NewTunnelEgress(TunnelEgressConfig{
			BlockPrivate: true,
			Logger:       slog.New(slog.DiscardHandler),
			Now:          time.Now,
		})
		defer te.Close()
		te.matcherCacheCap = cacheCap
		te.compileRulesFn = func(r *tunnelv1.EgressRules) (*Matcher, error) {
			if len(r.Rules) > 0 && strings.HasPrefix(r.Rules[0].Domain, "tenant-") {
				hotCompiles.Add(1)
			}
			return compileProtoRules(r)
		}

		for range 4 {
			for _, r := range hot {
				if _, err := te.compileCachedRules(r); err != nil {
					t.Fatal(err)
				}
			}
		}
		if got := hotCompiles.Load(); got != int64(len(hot)) {
			t.Fatalf("initial hot compiles = %d, want %d", got, len(hot))
		}
		hotCompiles.Store(0)

		for i, r := range cold {
			if _, err := te.compileCachedRules(r); err != nil {
				t.Fatal(err)
			}
			if i%4 == 0 {
				for _, hr := range hot {
					if _, err := te.compileCachedRules(hr); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		for _, hr := range hot {
			if _, err := te.compileCachedRules(hr); err != nil {
				t.Fatal(err)
			}
		}
		if got := hotCompiles.Load(); got != 0 {
			t.Fatalf("hot entries were evicted during cold scan: hotCompiles = %d, want 0", got)
		}

		var wg sync.WaitGroup
		for g := range 8 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := range len(cold) {
					if _, err := te.compileCachedRules(cold[(i+id)%len(cold)]); err != nil {
						t.Error(err)
						return
					}
					if i%4 == 0 {
						if _, err := te.compileCachedRules(hot[(i+id)%len(hot)]); err != nil {
							t.Error(err)
							return
						}
					}
				}
			}(g)
		}
		wg.Wait()
		te.matcherMu.RLock()
		gotLen := len(te.matcherCache)
		te.matcherMu.RUnlock()
		if gotLen > cacheCap {
			t.Fatalf("matcherCache len = %d exceeded cap %d", gotLen, cacheCap)
		}
	})
}

func TestFlowSweeperShardedContentionMultiProxyAndClose(t *testing.T) {
	t.Run("parallel_32_contention_and_clean_close", func(t *testing.T) {
		p := &Proxy{
			Now:          time.Now,
			Logger:       slog.New(slog.DiscardHandler),
			Report:       discardReporter{},
			BlockPrivate: true,
		}
		const numPols = 16
		pols := make([]*flowPolicy, numPols)
		for i := range numPols {
			pol := Policy{Rules: []Rule{{Domain: "api.github.com", Action: ActionAllow, Ports: []uint16{443}}}}
			pols[i] = newFlowPolicy(Client{InstanceID: fmt.Sprintf("ins_%d", i)}, pol.Compile(), time.Time{})
		}

		var wg sync.WaitGroup
		for g := range 32 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := range 200 {
					fp := pols[(id+i)%numPols]
					flow := &activeFlow{proxy: p, policy: fp}
					ctx, cancel := context.WithCancel(context.Background())
					if p.sweeper.registerDial(flow, cancel) {
						p.sweeper.unregisterDial(flow)
					}
					cancel()
					_ = ctx
					if p.sweeper.track(p, fp) {
						p.sweeper.untrack(fp)
					}
				}
			}(g)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				p.sweeper.sweep(p)
				time.Sleep(time.Millisecond)
			}
		}()
		wg.Wait()

		if got := p.sweeper.trackedCount(); got != 0 {
			t.Fatalf("trackedCount = %d, want 0", got)
		}
		if got := p.sweeper.dialingCount(); got != 0 {
			t.Fatalf("dialingCount = %d, want 0", got)
		}
		p.Close()
		running, closed := p.sweeper.loopState()
		if running || !closed {
			t.Fatalf("after Close(): running=%v closed=%v, want false/true", running, closed)
		}
		if p.sweeper.track(p, pols[0]) {
			t.Fatal("track succeeded after Close()")
		}
		if p.sweeper.registerDial(&activeFlow{proxy: p, policy: pols[0]}, func() {}) {
			t.Fatal("registerDial succeeded after Close()")
		}
	})

	t.Run("shared_flowPolicy_across_two_proxies_independent_close", func(t *testing.T) {
		pol := Policy{Rules: []Rule{{Domain: "api.github.com", Action: ActionAllow, Ports: []uint16{443}}}}
		fp := newFlowPolicy(Client{InstanceID: "shared"}, pol.Compile(), time.Time{})
		addr := netip.MustParseAddr("140.82.112.3")
		makeProxy := func() *Proxy {
			return &Proxy{
				Now:          time.Now,
				Logger:       slog.New(slog.DiscardHandler),
				Report:       discardReporter{},
				BlockPrivate: true,
			}
		}
		p1 := makeProxy()
		p2 := makeProxy()
		defer p1.Close()

		f1 := &activeFlow{proxy: p1, policy: fp, host: "api.github.com", addr: addr, port: 443, viaDomain: true}
		f2 := &activeFlow{proxy: p2, policy: fp, host: "api.github.com", addr: addr, port: 443, viaDomain: true}
		if _, ok := f1.register(context.Background()); !ok {
			t.Fatal("f1 register failed")
		}
		p1.sweeper.unregisterDial(f1)
		if _, ok := f2.register(context.Background()); !ok {
			t.Fatal("f2 register failed")
		}
		p2.sweeper.unregisterDial(f2)

		c1, peer1 := net.Pipe()
		c2, peer2 := net.Pipe()
		defer func() { _ = peer1.Close(); _ = peer2.Close() }()
		if !f1.attachClient(context.Background(), c1) {
			t.Fatal("f1 attachClient failed")
		}
		defer f1.close()
		if !f2.attachClient(context.Background(), c2) {
			t.Fatal("f2 attachClient failed")
		}

		p2.Close()
		f2.close()

		fp.mu.Lock()
		f1Revoked := f1.revoked
		f2Revoked := f2.revoked
		fp.mu.Unlock()
		if f1Revoked || !f2Revoked {
			t.Fatalf("f1Revoked=%v f2Revoked=%v, want false/true", f1Revoked, f2Revoked)
		}
		if got := p1.sweeper.trackedCount(); got != 1 {
			t.Fatalf("p1 trackedCount = %d, want 1", got)
		}
		if got := p2.sweeper.trackedCount(); got != 0 {
			t.Fatalf("p2 trackedCount = %d, want 0", got)
		}
	})
}

func TestProxyConnectTargetHappyEyeballs(t *testing.T) {
	blackholeIP := netip.MustParseAddr("198.51.100.1")
	healthyIP := netip.MustParseAddr("198.51.100.2")
	thirdIP := netip.MustParseAddr("198.51.100.3")
	pol := Policy{Rules: []Rule{{Domain: "api.github.com", Action: ActionAllow, Ports: []uint16{443}}}}

	t.Run("blackhole_ip1_fails_over_to_ip2_quickly_no_leaks", func(t *testing.T) {
		runtime.GC()
		time.Sleep(15 * time.Millisecond)
		baseG := runtime.NumGoroutine()

		var ip1Canceled atomic.Bool
		fp := newFlowPolicy(Client{InstanceID: "ins_1"}, pol.Compile(), time.Time{})
		p := &Proxy{
			Resolve: func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{blackholeIP, healthyIP}, nil
			},
			Dial: func(ctx context.Context, _, addr string) (net.Conn, error) {
				if addr == "198.51.100.1:443" {
					<-ctx.Done()
					ip1Canceled.Store(true)
					return nil, ctx.Err()
				}
				timer := time.NewTimer(5 * time.Millisecond)
				defer timer.Stop()
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-timer.C:
					c1, c2 := net.Pipe()
					go func() {
						defer func() { _ = c2.Close() }()
						_, _ = io.Copy(io.Discard, c2)
					}()
					return c1, nil
				}
			},
			Report:       discardReporter{},
			Now:          time.Now,
			Logger:       slog.New(slog.DiscardHandler),
			DialTimeout:  10 * time.Second,
			BlockPrivate: true,
		}
		defer p.Close()

		start := time.Now()
		flow, conn, ok := p.connectTarget(context.Background(), fp, "api.github.com", 443, false)
		elapsed := time.Since(start)
		if !ok || flow == nil || conn == nil {
			t.Fatal("connectTarget failed to fail over to healthy IP #2")
		}
		if flow.addr != healthyIP {
			t.Fatalf("connected addr = %v, want %v", flow.addr, healthyIP)
		}
		if elapsed > 800*time.Millisecond {
			t.Fatalf("failover took %v (expected ~255ms, not 10s)", elapsed)
		}
		if !ip1Canceled.Load() {
			t.Fatal("losing blackhole IP #1 dial context was not cancelled before return")
		}
		if got := p.sweeper.dialingCount(); got != 0 {
			t.Fatalf("dialingCount = %d, want 0", got)
		}
		flow.close()

		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			runtime.GC()
			if runtime.NumGoroutine() <= baseG+2 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if got := runtime.NumGoroutine(); got > baseG+2 {
			t.Fatalf("goroutines leaked: before=%d after=%d", baseG, got)
		}
	})

	t.Run("dropped_client_context_mid_dial_zero_leaks", func(t *testing.T) {
		runtime.GC()
		time.Sleep(15 * time.Millisecond)
		baseG := runtime.NumGoroutine()

		var dialed atomic.Int32
		bothDialing := make(chan struct{})
		fp := newFlowPolicy(Client{InstanceID: "ins_2"}, pol.Compile(), time.Time{})
		p := &Proxy{
			Resolve: func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{blackholeIP, healthyIP, thirdIP}, nil
			},
			Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
				if dialed.Add(1) == 2 {
					close(bothDialing)
				}
				<-ctx.Done()
				return nil, ctx.Err()
			},
			Report:            discardReporter{},
			Now:               time.Now,
			Logger:            slog.New(slog.DiscardHandler),
			DialTimeout:       10 * time.Second,
			dialFallbackDelay: 20 * time.Millisecond,
			BlockPrivate:      true,
		}
		defer p.Close()

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan bool, 1)
		go func() {
			f, _, ok := p.connectTarget(ctx, fp, "api.github.com", 443, false)
			if f != nil {
				f.close()
			}
			done <- ok
		}()

		select {
		case <-bothDialing:
		case <-time.After(time.Second):
			t.Fatal("second dial did not start")
		}
		cancel()

		select {
		case ok := <-done:
			if ok {
				t.Fatal("connectTarget unexpectedly succeeded after context cancel")
			}
		case <-time.After(time.Second):
			t.Fatal("connectTarget did not exit after client context cancel")
		}
		fp.mu.Lock()
		active := len(fp.active)
		fp.mu.Unlock()
		if active != 0 || p.sweeper.dialingCount() != 0 {
			t.Fatalf("residual state after cancel: active=%d dialing=%d", active, p.sweeper.dialingCount())
		}

		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			runtime.GC()
			if runtime.NumGoroutine() <= baseG+2 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if got := runtime.NumGoroutine(); got > baseG+2 {
			t.Fatalf("goroutines leaked: before=%d after=%d", baseG, got)
		}
	})

	t.Run("simultaneous_winners_close_losing_conn", func(t *testing.T) {
		var openConns atomic.Int32
		release := make(chan struct{})
		var dialed atomic.Int32
		fp := newFlowPolicy(Client{InstanceID: "ins_3"}, pol.Compile(), time.Time{})
		p := &Proxy{
			Resolve: func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{blackholeIP, healthyIP}, nil
			},
			Dial: func(_ context.Context, _, _ string) (net.Conn, error) {
				if dialed.Add(1) == 2 {
					close(release)
				}
				<-release
				openConns.Add(1)
				return &trackingCloseConn{onClose: func() { openConns.Add(-1) }}, nil
			},
			Report:            discardReporter{},
			Now:               time.Now,
			Logger:            slog.New(slog.DiscardHandler),
			DialTimeout:       5 * time.Second,
			dialFallbackDelay: 10 * time.Millisecond,
			BlockPrivate:      true,
		}
		defer p.Close()

		flow, conn, ok := p.connectTarget(context.Background(), fp, "api.github.com", 443, false)
		if !ok || flow == nil || conn == nil {
			t.Fatal("connectTarget failed")
		}
		if got := openConns.Load(); got != 1 {
			t.Fatalf("openConns = %d, want 1 (losing winner conn must be closed)", got)
		}
		fp.mu.Lock()
		active := len(fp.active)
		fp.mu.Unlock()
		if active != 1 {
			t.Fatalf("fp.active = %d, want 1", active)
		}
		flow.close()
		if got := openConns.Load(); got != 0 {
			t.Fatalf("openConns after close = %d, want 0", got)
		}
	})

	t.Run("fast_error_on_ip1_skips_stagger_delay", func(t *testing.T) {
		fp := newFlowPolicy(Client{InstanceID: "ins_4"}, pol.Compile(), time.Time{})
		p := &Proxy{
			Resolve: func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{blackholeIP, healthyIP}, nil
			},
			Dial: func(_ context.Context, _, addr string) (net.Conn, error) {
				if addr == "198.51.100.1:443" {
					return nil, errors.New("connection refused")
				}
				return scriptConn{r: bytes.NewReader(nil)}, nil
			},
			Report:            discardReporter{},
			Now:               time.Now,
			Logger:            slog.New(slog.DiscardHandler),
			DialTimeout:       5 * time.Second,
			dialFallbackDelay: 500 * time.Millisecond,
			BlockPrivate:      true,
		}
		defer p.Close()

		start := time.Now()
		flow, _, ok := p.connectTarget(context.Background(), fp, "api.github.com", 443, false)
		if !ok || flow == nil {
			t.Fatal("connectTarget failed")
		}
		flow.close()
		if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
			t.Fatalf("fast ECONNREFUSED failover took %v, should not wait for stagger delay", elapsed)
		}
	})

	t.Run("public_only_blocks_before_dialing_any_ip", func(t *testing.T) {
		var dialCalls atomic.Int32
		fp := newFlowPolicy(Client{InstanceID: "ins_5"}, pol.Compile(), time.Time{})
		p := &Proxy{
			ResolveAll: func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{healthyIP, netip.MustParseAddr("169.254.169.254")}, nil
			},
			Dial: func(context.Context, string, string) (net.Conn, error) {
				dialCalls.Add(1)
				return scriptConn{r: bytes.NewReader(nil)}, nil
			},
			Report:       discardReporter{},
			Now:          time.Now,
			Logger:       slog.New(slog.DiscardHandler),
			DialTimeout:  time.Second,
			BlockPrivate: true,
		}
		defer p.Close()

		if f, _, ok := p.connectTarget(context.Background(), fp, "api.github.com", 443, true); ok {
			f.close()
			t.Fatal("publicOnly unexpectedly allowed mixed public + metadata IPs")
		}
		if got := dialCalls.Load(); got != 0 {
			t.Fatalf("dialCalls = %d, want 0", got)
		}
	})

	t.Run("policy_blocked_ip1_skips_immediately_to_allowed_ip2", func(t *testing.T) {
		rep := &recordingReporter{}
		fp := newFlowPolicy(Client{InstanceID: "ins_6"}, pol.Compile(), time.Time{})
		p := &Proxy{
			Resolve: func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("10.0.0.5"), healthyIP}, nil
			},
			Dial: func(_ context.Context, _, addr string) (net.Conn, error) {
				if addr != "198.51.100.2:443" {
					t.Errorf("dialed disallowed addr %s", addr)
				}
				return scriptConn{r: bytes.NewReader(nil)}, nil
			},
			Report:            rep,
			Now:               time.Now,
			Logger:            slog.New(slog.DiscardHandler),
			DialTimeout:       5 * time.Second,
			dialFallbackDelay: 500 * time.Millisecond,
			BlockPrivate:      true,
		}
		defer p.Close()

		start := time.Now()
		flow, _, ok := p.connectTarget(context.Background(), fp, "api.github.com", 443, false)
		if !ok || flow == nil {
			t.Fatal("connectTarget failed")
		}
		flow.close()
		if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
			t.Fatalf("policy-blocked ip1 skip took %v, should not wait for stagger delay", elapsed)
		}
		if got := rep.last(); got.Reason != ReasonAddressNotAllow || got.Addr != netip.MustParseAddr("10.0.0.5") {
			t.Fatalf("blocked event = %+v, want ReasonAddressNotAllow for 10.0.0.5", got)
		}
	})

	t.Run("policy_revocation_mid_multi_dial_aborts_cleanly", func(t *testing.T) {
		var dialed atomic.Int32
		bothDialing := make(chan struct{})
		fp := newFlowPolicy(Client{InstanceID: "ins_7"}, pol.Compile(), time.Time{})
		p := &Proxy{
			Resolve: func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{blackholeIP, healthyIP}, nil
			},
			Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
				if dialed.Add(1) == 2 {
					close(bothDialing)
				}
				<-ctx.Done()
				return nil, ctx.Err()
			},
			Report:            discardReporter{},
			Now:               time.Now,
			Logger:            slog.New(slog.DiscardHandler),
			DialTimeout:       10 * time.Second,
			dialFallbackDelay: 20 * time.Millisecond,
			BlockPrivate:      true,
		}
		defer p.Close()

		done := make(chan bool, 1)
		go func() {
			f, _, ok := p.connectTarget(context.Background(), fp, "api.github.com", 443, false)
			if f != nil {
				f.close()
			}
			done <- ok
		}()

		select {
		case <-bothDialing:
		case <-time.After(time.Second):
			t.Fatal("dials did not start")
		}
		revoked := fp.replaceCollect(nil, time.Time{})
		closeRevokedFlows(revoked)

		select {
		case ok := <-done:
			if ok {
				t.Fatal("connectTarget succeeded despite policy revocation")
			}
		case <-time.After(time.Second):
			t.Fatal("connectTarget did not abort after policy revocation")
		}
		if p.sweeper.dialingCount() != 0 {
			t.Fatalf("dialingCount = %d, want 0", p.sweeper.dialingCount())
		}
	})

	t.Run("partial_cidr_revocation_of_ip2_does_not_abort_authorized_ip1", func(t *testing.T) {
		var dialed atomic.Int32
		bothDialing := make(chan struct{})
		releaseIP1 := make(chan struct{})
		fp := newFlowPolicy(Client{InstanceID: "ins_8"}, pol.Compile(), time.Time{})
		p := &Proxy{
			Resolve: func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{blackholeIP, healthyIP}, nil
			},
			Dial: func(ctx context.Context, _, addr string) (net.Conn, error) {
				if dialed.Add(1) == 2 {
					close(bothDialing)
				}
				if addr == "198.51.100.2:443" {
					<-ctx.Done()
					return nil, ctx.Err()
				}
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-releaseIP1:
					return scriptConn{r: bytes.NewReader(nil)}, nil
				}
			},
			Report:            discardReporter{},
			Now:               time.Now,
			Logger:            slog.New(slog.DiscardHandler),
			DialTimeout:       5 * time.Second,
			dialFallbackDelay: 15 * time.Millisecond,
			BlockPrivate:      true,
		}
		defer p.Close()

		type outcome struct {
			flow *activeFlow
			ok   bool
		}
		done := make(chan outcome, 1)
		go func() {
			f, _, ok := p.connectTarget(context.Background(), fp, "api.github.com", 443, false)
			done <- outcome{flow: f, ok: ok}
		}()

		select {
		case <-bothDialing:
		case <-time.After(time.Second):
			t.Fatal("dials did not start")
		}

		partialPol := Policy{Rules: []Rule{
			{Domain: "api.github.com", Action: ActionAllow, Ports: []uint16{443}},
			{CIDR: netip.MustParsePrefix("198.51.100.2/32"), Action: ActionDeny},
		}}.Compile()
		revoked := fp.replaceCollect(partialPol, time.Time{})
		closeRevokedFlows(revoked)
		time.Sleep(15 * time.Millisecond)
		close(releaseIP1)

		select {
		case out := <-done:
			if !out.ok || out.flow == nil {
				t.Fatal("authorized IP #1 was aborted by partial CIDR revocation of IP #2")
			}
			if out.flow.addr != blackholeIP {
				out.flow.close()
				t.Fatalf("connected addr = %v, want %v", out.flow.addr, blackholeIP)
			}
			out.flow.close()
		case <-time.After(time.Second):
			t.Fatal("connectTarget timed out waiting for authorized IP #1")
		}
		if p.sweeper.dialingCount() != 0 {
			t.Fatalf("dialingCount = %d, want 0", p.sweeper.dialingCount())
		}
	})

	t.Run("simultaneous_success_stale_ip1_does_not_steal_claim_from_authorized_ip2", func(t *testing.T) {
		var (
			dialed    atomic.Int32
			openConns atomic.Int32
		)
		bothDialing := make(chan struct{})
		releaseIP1 := make(chan struct{})
		releaseIP2 := make(chan struct{})
		staleClosed := make(chan struct{})
		fp := newFlowPolicy(Client{InstanceID: "ins_9"}, pol.Compile(), time.Time{})
		p := &Proxy{
			Resolve: func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{blackholeIP, healthyIP}, nil
			},
			Dial: func(_ context.Context, _, addr string) (net.Conn, error) {
				if dialed.Add(1) == 2 {
					close(bothDialing)
				}
				if addr == "198.51.100.1:443" {
					<-releaseIP1
					openConns.Add(1)
					return &trackingCloseConn{onClose: func() {
						openConns.Add(-1)
						close(staleClosed)
					}}, nil
				}
				<-releaseIP2
				openConns.Add(1)
				return &trackingCloseConn{onClose: func() { openConns.Add(-1) }}, nil
			},
			Report:            discardReporter{},
			Now:               time.Now,
			Logger:            slog.New(slog.DiscardHandler),
			DialTimeout:       5 * time.Second,
			dialFallbackDelay: 15 * time.Millisecond,
			BlockPrivate:      true,
		}
		defer p.Close()

		type outcome struct {
			flow *activeFlow
			ok   bool
		}
		done := make(chan outcome, 1)
		go func() {
			f, _, ok := p.connectTarget(context.Background(), fp, "api.github.com", 443, false)
			done <- outcome{flow: f, ok: ok}
		}()

		select {
		case <-bothDialing:
		case <-time.After(time.Second):
			t.Fatal("dials did not start")
		}

		denyIP1 := Policy{Rules: []Rule{
			{Domain: "api.github.com", Action: ActionAllow, Ports: []uint16{443}},
			{CIDR: netip.MustParsePrefix("198.51.100.1/32"), Action: ActionDeny},
		}}.Compile()
		revoked := fp.replaceCollect(denyIP1, time.Time{})
		closeRevokedFlows(revoked)

		close(releaseIP1)
		select {
		case <-staleClosed:
		case <-time.After(time.Second):
			t.Fatal("stale IP #1 connection was not closed")
		}
		close(releaseIP2)

		select {
		case out := <-done:
			if !out.ok || out.flow == nil {
				t.Fatal("authorized IP #2 failed after stale IP #1 completed dial")
			}
			if out.flow.addr != healthyIP {
				out.flow.close()
				t.Fatalf("connected addr = %v, want authorized %v", out.flow.addr, healthyIP)
			}
			if got := openConns.Load(); got != 1 {
				out.flow.close()
				t.Fatalf("openConns = %d, want 1 (stale IP #1 conn must be closed)", got)
			}
			out.flow.close()
		case <-time.After(time.Second):
			t.Fatal("connectTarget timed out")
		}
		if got := openConns.Load(); got != 0 {
			t.Fatalf("openConns after close = %d, want 0", got)
		}
		if p.sweeper.dialingCount() != 0 {
			t.Fatalf("dialingCount = %d, want 0", p.sweeper.dialingCount())
		}
	})
}

type trackingCloseConn struct {
	once    sync.Once
	onClose func()
}

func (c *trackingCloseConn) Read([]byte) (int, error)         { return 0, io.EOF }
func (c *trackingCloseConn) Write(p []byte) (int, error)      { return len(p), nil }
func (c *trackingCloseConn) Close() error                     { c.once.Do(c.onClose); return nil }
func (c *trackingCloseConn) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (c *trackingCloseConn) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (c *trackingCloseConn) SetDeadline(time.Time) error      { return nil }
func (c *trackingCloseConn) SetReadDeadline(time.Time) error  { return nil }
func (c *trackingCloseConn) SetWriteDeadline(time.Time) error { return nil }
