package ratelimit

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/cache"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
)

func TestNewFactoryValidationAndCredentialRedaction(t *testing.T) {
	if f, err := NewFactory(Config{Driver: ""}, nil, nil); err != nil {
		t.Fatalf("default memory driver failed: %v", err)
	} else if err := f.Close(); err != nil {
		t.Fatalf("close memory factory: %v", err)
	}
	if _, err := NewFactory(Config{Driver: "unknown"}, nil, nil); err == nil {
		t.Fatal("unknown driver must fail")
	}
	if _, err := NewFactory(Config{Driver: DriverRedis}, nil, nil); err == nil {
		t.Fatal("redis without url must fail")
	}
	const secret = "super-secret-redis-password"
	for _, raw := range []string{
		"redis://user:" + secret + "@localhost:invalid/0",
		"redis://user:" + secret + "@localhost/%zz",
		"redis://user:" + secret + "@localhost/0?read_timeout=" + secret,
	} {
		f, err := NewFactory(Config{Driver: DriverRedis, RedisURL: raw}, nil, nil)
		if err == nil {
			_ = f.Close()
			t.Fatalf("invalid redis url %q accepted", raw)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaked redis credentials: %v", err)
		}
	}
}

type failingWindowStore struct {
	err error
}

func (f failingWindowStore) WindowAllow(context.Context, string, int, time.Duration, int) (bool, time.Duration, error) {
	return false, 0, f.err
}

func (f failingWindowStore) WindowBlocked(context.Context, string, int) (bool, time.Duration, error) {
	return false, 0, f.err
}

func (f failingWindowStore) WindowReset(context.Context, string) error {
	return f.err
}

func TestSharedLimiterFallsBackToMemoryOnBackendError(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	lim := NewShared(failingWindowStore{err: errors.New("connection refused")}, "og:rl:test", 2, time.Minute, clk, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if ok, _ := lim.Allow("k1"); !ok {
		t.Fatal("first request must be allowed via memory fallback")
	}
	if ok, _ := lim.Allow("k1"); !ok {
		t.Fatal("second request must be allowed via memory fallback")
	}
	if blocked, retry := lim.Blocked("k1"); !blocked || retry != time.Minute {
		t.Fatalf("expected fallback blocked=true retry=1m, got blocked=%v retry=%v", blocked, retry)
	}
	if ok, retry := lim.Allow("k1"); ok || retry != time.Minute {
		t.Fatalf("third request must be denied via memory fallback: ok=%v retry=%v", ok, retry)
	}
	lim.Reset("k1")
	if blocked, _ := lim.Blocked("k1"); blocked {
		t.Fatal("Reset must clear fallback window")
	}
	if ok, _ := lim.Allow("k1"); !ok {
		t.Fatal("request after Reset must be allowed")
	}
}

func TestMemoryReset(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	m := NewMemory(2, time.Minute, clk)
	m.Allow("k")
	m.Allow("k")
	if blocked, _ := m.Blocked("k"); !blocked {
		t.Fatal("expected blocked after reaching limit")
	}
	m.Reset("k")
	if blocked, _ := m.Blocked("k"); blocked {
		t.Fatal("expected unblocked after Reset")
	}
	if ok, _ := m.Allow("k"); !ok {
		t.Fatal("expected allow after Reset")
	}
}

type toggleWindowStore struct {
	blackhole atomic.Bool
	calls     atomic.Int64
	inFlight  atomic.Int64
	maxFlight atomic.Int64
	mem       *Memory
}

func (s *toggleWindowStore) trackEnter() func() {
	s.calls.Add(1)
	cur := s.inFlight.Add(1)
	for {
		prev := s.maxFlight.Load()
		if cur <= prev || s.maxFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	return func() { s.inFlight.Add(-1) }
}

func (s *toggleWindowStore) WindowAllow(ctx context.Context, key string, _ int, _ time.Duration, cost int) (bool, time.Duration, error) {
	defer s.trackEnter()()
	if s.blackhole.Load() {
		<-ctx.Done()
		return false, 0, ctx.Err()
	}
	ok, retry := s.mem.AllowN(key, cost)
	return ok, retry, nil
}

func (s *toggleWindowStore) WindowBlocked(ctx context.Context, key string, _ int) (bool, time.Duration, error) {
	defer s.trackEnter()()
	if s.blackhole.Load() {
		<-ctx.Done()
		return false, 0, ctx.Err()
	}
	blocked, retry := s.mem.Blocked(key)
	return blocked, retry, nil
}

func (s *toggleWindowStore) WindowReset(ctx context.Context, key string) error {
	defer s.trackEnter()()
	if s.blackhole.Load() {
		<-ctx.Done()
		return ctx.Err()
	}
	s.mem.Reset(key)
	return nil
}

func TestSharedBlackholeRedisCircuitBreakerAndRecovery(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	store := &toggleWindowStore{mem: NewMemory(2, time.Minute, clk)}
	store.blackhole.Store(true)

	lim := NewShared(store, "og:rl:cb", 2, time.Minute, clk, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if lim.effectiveOpTimeout() != redisOpTimeout || redisOpTimeout > 100*time.Millisecond {
		t.Fatalf("expected bounded fast redisOpTimeout <= 100ms, got %v", lim.effectiveOpTimeout())
	}
	lim.opTimeout = 20 * time.Millisecond

	tripStart := time.Now()
	for i := range redisCircuitFailThreshold {
		ok, _ := lim.Allow("trip_key_" + string(rune('a'+i)))
		if !ok {
			t.Fatalf("fallback allow %d must succeed", i)
		}
	}
	if elapsed := time.Since(tripStart); elapsed > 500*time.Millisecond {
		t.Fatalf("tripping circuit took too long: %v", elapsed)
	}
	if got := store.calls.Load(); got != redisCircuitFailThreshold {
		t.Fatalf("expected %d store calls to trip breaker, got %d", redisCircuitFailThreshold, got)
	}

	fastStart := time.Now()
	if ok, _ := lim.Allow("tenant_a"); !ok {
		t.Fatal("tenant_a req 1 must be allowed via fallback")
	}
	if ok, _ := lim.Allow("tenant_a"); !ok {
		t.Fatal("tenant_a req 2 must be allowed via fallback")
	}
	if ok, retry := lim.Allow("tenant_a"); ok || retry != time.Minute {
		t.Fatalf("tenant_a req 3 must be denied via fallback: ok=%v retry=%v", ok, retry)
	}
	for range 1000 {
		lim.Allow("tenant_a")
		lim.Blocked("tenant_a")
	}
	lim.Reset("tenant_a")
	if blocked, _ := lim.Blocked("tenant_a"); blocked {
		t.Fatal("Reset during open circuit must clear fallback window")
	}
	if elapsed := time.Since(fastStart); elapsed > 20*time.Millisecond {
		t.Fatalf("open-circuit fallback must be sub-millisecond per op, 2000 ops took %v", elapsed)
	}
	if got := store.calls.Load(); got != redisCircuitFailThreshold {
		t.Fatalf("open circuit must not call blackholed Redis during cooldown: got %d calls", got)
	}

	clk.Advance(redisCircuitCooldown)
	store.maxFlight.Store(0)
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lim.Allow("probe_race_key")
		}()
	}
	wg.Wait()
	if got := store.calls.Load(); got != redisCircuitFailThreshold+1 {
		t.Fatalf("expected exactly 1 half-open probe call, got %d total calls", got)
	}
	if got := store.maxFlight.Load(); got != 1 {
		t.Fatalf("expected max 1 in-flight probe, got %d", got)
	}

	store.blackhole.Store(false)
	clk.Advance(redisCircuitCooldown)
	if ok, _ := lim.Allow("recovered_key"); !ok {
		t.Fatal("recovery probe must allow request")
	}
	if ok, _ := lim.Allow("recovered_key"); !ok {
		t.Fatal("second request on recovered Redis must pass")
	}
	if ok, _ := lim.Allow("recovered_key"); ok {
		t.Fatal("third request on recovered Redis must be rate-limited by Redis store")
	}
	if got := store.calls.Load(); got != redisCircuitFailThreshold+4 {
		t.Fatalf("expected subsequent calls to hit recovered Redis, got %d total calls", got)
	}
}

func startBlackholeRESPServer(t *testing.T, answerHandshake bool) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		close(done)
		_ = ln.Close()
	})
	go func() {
		for {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				if !answerHandshake {
					<-done
					return
				}
				r := bufio.NewReader(c)
				for {
					cmd, rerr := readRESPCommandName(r)
					if rerr != nil {
						return
					}
					switch cmd {
					case "HELLO":
						_, _ = c.Write([]byte("-ERR unknown command 'HELLO'\r\n"))
					case "CLIENT":
						_, _ = c.Write([]byte("+OK\r\n"))
					case "PING":
						_, _ = c.Write([]byte("+PONG\r\n"))
					default:
						<-done
						return
					}
				}
			}(conn)
		}
	}()
	return ln.Addr().String()
}

func readRESPCommandName(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return "", err
	}
	line = strings.TrimRight(line, "\r\n")
	if !strings.HasPrefix(line, "*") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			return "", io.EOF
		}
		return strings.ToUpper(fields[0]), nil
	}
	argc, err := strconv.Atoi(line[1:])
	if err != nil || argc <= 0 {
		return "", io.EOF
	}
	var cmd string
	for i := range argc {
		hdr, herr := r.ReadString('\n')
		if herr != nil {
			return "", herr
		}
		hdr = strings.TrimRight(hdr, "\r\n")
		if !strings.HasPrefix(hdr, "$") {
			return "", io.EOF
		}
		n, perr := strconv.Atoi(hdr[1:])
		if perr != nil || n < 0 {
			return "", io.EOF
		}
		buf := make([]byte, n+2)
		if _, rerr := io.ReadFull(r, buf); rerr != nil {
			return "", rerr
		}
		if i == 0 {
			cmd = strings.ToUpper(string(buf[:n]))
		}
	}
	return cmd, nil
}

func TestSharedRealGoRedisTCPBlackholeBoundsTimeoutAndTripsBreaker(t *testing.T) {
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, tc := range []struct {
		name            string
		answerHandshake bool
		viaCache        bool
	}{
		{name: "factory_stall_on_connect", answerHandshake: false, viaCache: false},
		{name: "factory_stall_mid_command", answerHandshake: true, viaCache: false},
		{name: "factory_from_cache_stall_mid_command", answerHandshake: true, viaCache: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := startBlackholeRESPServer(t, tc.answerHandshake)
			url := "redis://" + addr + "/0"
			clk := clocktest.New(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))

			var f *Factory
			if tc.viaCache {
				rc, err := cache.NewRedis(url)
				if err != nil {
					t.Fatalf("cache.NewRedis: %v", err)
				}
				t.Cleanup(func() { _ = rc.Close() })
				f = NewFactoryFromCache(rc, "og:rl:tcp", clk, discard)
			} else {
				var err error
				f, err = NewFactory(Config{Driver: DriverRedis, RedisURL: url, KeyPrefix: "og:rl:tcp"}, clk, discard)
				if err != nil {
					t.Fatalf("NewFactory: %v", err)
				}
				t.Cleanup(func() { _ = f.Close() })
			}

			lim := f.New("login", 2, time.Minute)
			tripStart := time.Now()
			for i := range redisCircuitFailThreshold {
				if ok, _ := lim.Allow("trip_" + strconv.Itoa(i)); !ok {
					t.Fatalf("fallback allow %d must succeed", i)
				}
			}
			tripElapsed := time.Since(tripStart)
			if tripElapsed > 1500*time.Millisecond {
				t.Fatalf("real go-redis TCP blackhole took %v to trip breaker (must enforce ~100ms ctx timeout, not 5s socket timeout)", tripElapsed)
			}

			fastStart := time.Now()
			for range 50 {
				lim.Allow("fast_key")
			}
			if fastElapsed := time.Since(fastStart); fastElapsed > 20*time.Millisecond {
				t.Fatalf("open circuit after real go-redis TCP blackhole must fall back in sub-ms, 50 calls took %v", fastElapsed)
			}
		})
	}
}

func TestSharedResetDuringOpenCircuitClearsStaleRedisCountOnRecovery(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	store := &toggleWindowStore{mem: NewMemory(3, time.Minute, clk)}
	lim := NewShared(store, "og:rl:reset", 3, time.Minute, clk, slog.New(slog.NewTextHandler(io.Discard, nil)))
	lim.opTimeout = 20 * time.Millisecond

	if ok, _ := lim.Allow("user_login"); !ok {
		t.Fatal("pre-outage failure 1 must pass")
	}
	if ok, _ := lim.Allow("user_login"); !ok {
		t.Fatal("pre-outage failure 2 must pass")
	}

	store.blackhole.Store(true)
	for i := range redisCircuitFailThreshold {
		lim.Allow("other_" + strconv.Itoa(i))
	}

	store.blackhole.Store(false)
	lim.Reset("user_login")

	clk.Advance(redisCircuitCooldown)

	if blocked, _ := lim.Blocked("user_login"); blocked {
		t.Fatal("Blocked after recovery must flush deferred Reset and not observe stale pre-login failures")
	}
	if ok, _ := lim.Allow("user_login"); !ok {
		t.Fatal("post-login failure 1 must pass (stale pre-login count must be cleared)")
	}
	if ok, _ := lim.Allow("user_login"); !ok {
		t.Fatal("post-login failure 2 must pass")
	}
	if ok, _ := lim.Allow("user_login"); !ok {
		t.Fatal("post-login failure 3 must pass")
	}
	if ok, _ := lim.Allow("user_login"); ok {
		t.Fatal("post-login failure 4 must be denied at limit=3")
	}

	lim.Reset("user_blocked_only")
	if ok, _ := lim.Allow("user_blocked_only"); !ok {
		t.Fatal("setup failure 1")
	}
	if ok, _ := lim.Allow("user_blocked_only"); !ok {
		t.Fatal("setup failure 2")
	}
	if ok, _ := lim.Allow("user_blocked_only"); !ok {
		t.Fatal("setup failure 3")
	}
	store.blackhole.Store(true)
	for i := range redisCircuitFailThreshold {
		lim.Allow("trip2_" + strconv.Itoa(i))
	}
	store.blackhole.Store(false)
	lim.Reset("user_blocked_only")
	clk.Advance(redisCircuitCooldown)
	if ok, _ := lim.Allow("probe_other_key"); !ok {
		t.Fatal("other key recovery probe must pass")
	}
	if blocked, _ := lim.Blocked("user_blocked_only"); blocked {
		t.Fatal("Blocked must still flush deferred Reset even when another key closed the circuit")
	}
	if ok, _ := lim.Allow("user_blocked_only"); !ok {
		t.Fatal("Allow after deferred Reset flush must pass")
	}
}

type scriptedCall struct {
	started chan struct{}
	release chan error
}

type gatedWindowStore struct {
	mu      sync.Mutex
	scripts map[string]*scriptedCall
	calls   atomic.Int64
	mem     *Memory
}

func (g *gatedWindowStore) arm(fullKey string) *scriptedCall {
	sc := &scriptedCall{
		started: make(chan struct{}),
		release: make(chan error, 1),
	}
	g.mu.Lock()
	if g.scripts == nil {
		g.scripts = make(map[string]*scriptedCall)
	}
	g.scripts[fullKey] = sc
	g.mu.Unlock()
	return sc
}

func (g *gatedWindowStore) take(fullKey string) *scriptedCall {
	g.mu.Lock()
	sc := g.scripts[fullKey]
	if sc != nil {
		delete(g.scripts, fullKey)
	}
	g.mu.Unlock()
	return sc
}

func (g *gatedWindowStore) WindowAllow(ctx context.Context, key string, _ int, _ time.Duration, cost int) (bool, time.Duration, error) {
	g.calls.Add(1)
	if sc := g.take(key); sc != nil {
		close(sc.started)
		select {
		case err := <-sc.release:
			if err != nil {
				return false, 0, err
			}
		case <-ctx.Done():
			return false, 0, ctx.Err()
		}
	}
	ok, retry := g.mem.AllowN(key, cost)
	return ok, retry, nil
}

func (g *gatedWindowStore) WindowBlocked(_ context.Context, key string, _ int) (bool, time.Duration, error) {
	g.calls.Add(1)
	blocked, retry := g.mem.Blocked(key)
	return blocked, retry, nil
}

func (g *gatedWindowStore) WindowReset(_ context.Context, key string) error {
	g.calls.Add(1)
	g.mem.Reset(key)
	return nil
}

func TestSharedCircuitBreakerGenerationGuardsStaleCompletions(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	store := &gatedWindowStore{mem: NewMemory(10, time.Minute, clk)}
	lim := NewShared(store, "og:rl:gen", 10, time.Minute, clk, slog.New(slog.NewTextHandler(io.Discard, nil)))
	lim.opTimeout = 2 * time.Second

	lateOK := store.arm("og:rl:gen:late_ok")
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		lim.Allow("late_ok")
	}()
	<-lateOK.started

	for i := range redisCircuitFailThreshold {
		k := "fail_" + strconv.Itoa(i)
		sc := store.arm("og:rl:gen:" + k)
		sc.release <- errors.New("redis down")
		lim.Allow(k)
	}

	lateOK.release <- nil
	wg.Wait()

	callsBefore := store.calls.Load()
	lim.Allow("during_open")
	if store.calls.Load() != callsBefore {
		t.Fatal("stale pre-open success must not close newly-opened circuit breaker")
	}

	clk.Advance(redisCircuitCooldown)
	probeFail := store.arm("og:rl:gen:probe_fail")
	wg.Add(1)
	go func() {
		defer wg.Done()
		lim.Allow("probe_fail")
	}()
	<-probeFail.started

	callsDuringProbe := store.calls.Load()
	lim.Allow("concurrent_during_probe")
	if store.calls.Load() != callsDuringProbe {
		t.Fatal("concurrent call during active half-open probe must stay on fallback")
	}

	probeFail.release <- errors.New("still down")
	wg.Wait()

	callsAfterProbeFail := store.calls.Load()
	lim.Allow("still_open_after_probe_fail")
	if store.calls.Load() != callsAfterProbeFail {
		t.Fatal("failed half-open probe must re-open circuit for another cooldown")
	}

	clk.Advance(redisCircuitCooldown)
	probeOK := store.arm("og:rl:gen:probe_ok")
	probeOK.release <- nil
	lim.Allow("probe_ok")

	lateFail := store.arm("og:rl:gen:late_fail")
	wg.Add(1)
	go func() {
		defer wg.Done()
		lim.Allow("late_fail")
	}()
	<-lateFail.started

	for i := range redisCircuitFailThreshold {
		k := "retrip_" + strconv.Itoa(i)
		sc := store.arm("og:rl:gen:" + k)
		sc.release <- errors.New("redis down again")
		lim.Allow(k)
	}
	clk.Advance(redisCircuitCooldown)
	probeRecover := store.arm("og:rl:gen:probe_recover")
	probeRecover.release <- nil
	lim.Allow("probe_recover")

	lateFail.release <- errors.New("stale failure")
	wg.Wait()

	for i := range redisCircuitFailThreshold - 1 {
		k := "post_recover_fail_" + strconv.Itoa(i)
		sc := store.arm("og:rl:gen:" + k)
		sc.release <- errors.New("transient error")
		lim.Allow(k)
	}
	callsAfterTwo := store.calls.Load()
	lim.Allow("must_still_hit_redis")
	if store.calls.Load() != callsAfterTwo+1 {
		t.Fatal("stale pre-recovery failure must not poison consecutive count and prematurely re-trip breaker")
	}
}

type barrierResetStore struct {
	mu           sync.Mutex
	resetScripts []*scriptedCall
	resetCalls   atomic.Int64
	allowCalls   atomic.Int64
	mem          *Memory
}

func (b *barrierResetStore) pushResetScript() *scriptedCall {
	sc := &scriptedCall{
		started: make(chan struct{}),
		release: make(chan error, 1),
	}
	b.mu.Lock()
	b.resetScripts = append(b.resetScripts, sc)
	b.mu.Unlock()
	return sc
}

func (b *barrierResetStore) popResetScript() *scriptedCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.resetScripts) == 0 {
		return nil
	}
	sc := b.resetScripts[0]
	b.resetScripts = b.resetScripts[1:]
	return sc
}

func (b *barrierResetStore) WindowAllow(_ context.Context, key string, _ int, _ time.Duration, cost int) (bool, time.Duration, error) {
	b.allowCalls.Add(1)
	ok, retry := b.mem.AllowN(key, cost)
	return ok, retry, nil
}

func (b *barrierResetStore) WindowBlocked(_ context.Context, key string, _ int) (bool, time.Duration, error) {
	blocked, retry := b.mem.Blocked(key)
	return blocked, retry, nil
}

func (b *barrierResetStore) WindowReset(ctx context.Context, key string) error {
	b.resetCalls.Add(1)
	if sc := b.popResetScript(); sc != nil {
		close(sc.started)
		select {
		case err := <-sc.release:
			if err != nil {
				return err
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	b.mem.Reset(key)
	return nil
}

func TestSharedConcurrentFlushPendingResetSerializesPerKey(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	store := &barrierResetStore{mem: NewMemory(1, time.Minute, clk)}
	lim := NewShared(store, "og:rl:ser", 1, time.Minute, clk, slog.New(slog.NewTextHandler(io.Discard, nil)))
	lim.opTimeout = 2 * time.Second

	if ok, _ := lim.Allow("k"); !ok {
		t.Fatal("initial allow must succeed")
	}
	if ok, _ := lim.Allow("k"); ok {
		t.Fatal("second allow must hit limit=1")
	}

	lim.cbMu.Lock()
	lim.setOpenUntilLocked(clk.Now(), clk.Now().Add(redisCircuitCooldown))
	lim.cbMu.Unlock()
	lim.Reset("k")
	clk.Advance(redisCircuitCooldown)

	if ok, _ := lim.Allow("probe_other"); !ok {
		t.Fatal("recovery probe on other key must succeed")
	}

	sc := store.pushResetScript()
	var (
		wg      sync.WaitGroup
		allowed atomic.Int64
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		if ok, _ := lim.Allow("k"); ok {
			allowed.Add(1)
		}
	}()
	<-sc.started

	wg.Add(1)
	go func() {
		defer wg.Done()
		if ok, _ := lim.Allow("k"); ok {
			allowed.Add(1)
		}
	}()

	time.Sleep(15 * time.Millisecond)
	sc.release <- nil
	wg.Wait()

	if got := store.resetCalls.Load(); got != 1 {
		t.Fatalf("expected WindowReset to execute exactly once for concurrent AllowN flush, got %d", got)
	}
	if got := allowed.Load(); got != 1 {
		t.Fatalf("expected exactly 1 of 2 concurrent AllowN calls to be allowed at limit=1, got %d", got)
	}
}

func TestSharedConcurrentDirectResetInterleavingDoesNotResurrectStalePendingReset(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	store := &barrierResetStore{mem: NewMemory(1, time.Minute, clk)}
	lim := NewShared(store, "og:rl:rst", 1, time.Minute, clk, slog.New(slog.NewTextHandler(io.Discard, nil)))
	lim.opTimeout = 2 * time.Second

	scA := store.pushResetScript()
	scB := store.pushResetScript()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		lim.Reset("k")
	}()
	<-scA.started

	wg.Add(1)
	go func() {
		defer wg.Done()
		lim.Reset("k")
	}()
	time.Sleep(15 * time.Millisecond)

	scA.release <- errors.New("reset A failed")
	<-scB.started
	scB.release <- nil
	wg.Wait()

	if got := lim.pendingResetCount.Load(); got != 0 {
		t.Fatalf("expected pendingResets empty after newer Reset B succeeded, got %d", got)
	}
	if ok, _ := lim.Allow("k"); !ok {
		t.Fatal("first Allow after Reset B must succeed")
	}
	if ok, _ := lim.Allow("k"); ok {
		t.Fatal("second Allow at limit=1 must be denied (stale Reset A must not wipe fresh count)")
	}
	if got := store.resetCalls.Load(); got != 2 {
		t.Fatalf("expected exactly 2 WindowReset calls (failed A + succeeded B), got %d", got)
	}
}

func TestSharedPendingResetsOverflowProtectionExpiryAndRetry(t *testing.T) {
	t.Run("overflow_protects_all_keys_until_window_expires", func(t *testing.T) {
		clk := clocktest.New(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
		store := &toggleWindowStore{mem: NewMemory(2, time.Minute, clk)}
		lim := NewShared(store, "og:rl:ovf", 2, time.Minute, clk, slog.New(slog.NewTextHandler(io.Discard, nil)))
		lim.opTimeout = 20 * time.Millisecond

		if ok, _ := lim.Allow("k_0"); !ok {
			t.Fatal("pre-outage fail 1")
		}
		if ok, _ := lim.Allow("k_0"); !ok {
			t.Fatal("pre-outage fail 2")
		}
		if blocked, _ := lim.Blocked("k_0"); !blocked {
			t.Fatal("k_0 must be blocked in Redis pre-outage")
		}

		store.blackhole.Store(true)
		for i := range redisCircuitFailThreshold {
			lim.Allow("trip_" + strconv.Itoa(i))
		}

		for i := range maxPendingResets + 10 {
			lim.Reset("k_" + strconv.Itoa(i))
		}
		if !lim.inResetOverflow() {
			t.Fatal("expected reset overflow guard active after exceeding maxPendingResets live entries")
		}
		if got := lim.pendingResetCount.Load(); got != 0 {
			t.Fatalf("expected pendingResets cleared on overflow, got %d", got)
		}

		store.blackhole.Store(false)
		clk.Advance(redisCircuitCooldown)
		callsBefore := store.calls.Load()

		if blocked, _ := lim.Blocked("k_0"); blocked {
			t.Fatal("k_0 must not observe stale pre-reset Redis lockout during overflow window")
		}
		if ok, _ := lim.Allow("k_0"); !ok {
			t.Fatal("k_0 must be allowed via local fallback during overflow window")
		}
		if store.calls.Load() != callsBefore {
			t.Fatal("overflow window must bypass Redis so no evicted key reads stale pre-reset counts")
		}

		clk.Advance(time.Minute)
		if lim.inResetOverflow() {
			t.Fatal("overflow guard must clear once full window period elapsed")
		}
		if ok, _ := lim.Allow("k_0"); !ok {
			t.Fatal("post-expiry request must succeed on Redis")
		}
		if store.calls.Load() == callsBefore {
			t.Fatal("expected Redis traffic to resume cleanly once overflow window expired")
		}
	})

	t.Run("expired_entries_reclaimed_without_overflow", func(t *testing.T) {
		clk := clocktest.New(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
		store := &toggleWindowStore{mem: NewMemory(2, time.Minute, clk)}
		lim := NewShared(store, "og:rl:exp", 2, time.Minute, clk, slog.New(slog.NewTextHandler(io.Discard, nil)))
		lim.cbMu.Lock()
		lim.setOpenUntilLocked(clk.Now(), clk.Now().Add(10*time.Minute))
		lim.cbMu.Unlock()

		for i := range maxPendingResets {
			lim.Reset("old_" + strconv.Itoa(i))
		}
		clk.Advance(2 * time.Minute)
		lim.Reset("fresh_after_expiry")
		if lim.inResetOverflow() {
			t.Fatal("expired pendingResets must be pruned without triggering overflow")
		}
		if got := lim.pendingResetCount.Load(); got >= maxPendingResets {
			t.Fatalf("expected bounded prune to reclaim expired entries, got %d", got)
		}
	})

	t.Run("flush_failure_preserves_pending_reset_for_retry", func(t *testing.T) {
		clk := clocktest.New(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
		store := &barrierResetStore{mem: NewMemory(2, time.Minute, clk)}
		lim := NewShared(store, "og:rl:retry", 2, time.Minute, clk, slog.New(slog.NewTextHandler(io.Discard, nil)))
		lim.opTimeout = 2 * time.Second

		if ok, _ := lim.Allow("u1"); !ok {
			t.Fatal("setup 1")
		}
		if ok, _ := lim.Allow("u1"); !ok {
			t.Fatal("setup 2")
		}

		failScript := store.pushResetScript()
		failScript.release <- errors.New("transient del error")
		lim.Reset("u1")
		if got := lim.pendingResetCount.Load(); got != 1 {
			t.Fatalf("failed remote Reset must preserve pendingReset, got %d", got)
		}

		if ok, _ := lim.Allow("u1"); !ok {
			t.Fatal("next Allow must retry pending DEL before counting and allow request")
		}
		if got := lim.pendingResetCount.Load(); got != 0 {
			t.Fatalf("pendingReset must clear after retry succeeds, got %d", got)
		}
		if ok, _ := lim.Allow("u1"); !ok {
			t.Fatal("second post-reset Allow at limit=2 must succeed")
		}
		if ok, _ := lim.Allow("u1"); ok {
			t.Fatal("third post-reset Allow at limit=2 must be denied")
		}
	})
}

func TestSharedCircuitBreakerStateMachineTable(t *testing.T) {
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("closed_transient_error_reset_on_success", func(t *testing.T) {
		clk := clocktest.New(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
		store := &gatedWindowStore{mem: NewMemory(10, time.Minute, clk)}
		lim := NewShared(store, "og:rl:sm:transient", 10, time.Minute, clk, discard)

		for i := range redisCircuitFailThreshold - 1 {
			k := "err_" + strconv.Itoa(i)
			sc := store.arm("og:rl:sm:transient:" + k)
			sc.release <- errors.New("blip")
			lim.Allow(k)
		}
		if got := lim.consecutiveAtomic.Load(); got != redisCircuitFailThreshold-1 {
			t.Fatalf("consecutiveAtomic = %d, want %d", got, redisCircuitFailThreshold-1)
		}
		if got := lim.stateGen.Load() & cbStateMask; got != cbStateClosed {
			t.Fatalf("state = %d, want closed", got)
		}

		lim.Allow("ok_resets_counter")
		if got := lim.consecutiveAtomic.Load(); got != 0 {
			t.Fatalf("consecutiveAtomic after success = %d, want 0", got)
		}
		if got := lim.openUntilNano.Load(); got != cbClosedNano {
			t.Fatalf("openUntilNano = %d, want cbClosedNano", got)
		}

		for i := range redisCircuitFailThreshold - 1 {
			k := "err2_" + strconv.Itoa(i)
			sc := store.arm("og:rl:sm:transient:" + k)
			sc.release <- errors.New("blip2")
			lim.Allow(k)
		}
		if got := lim.stateGen.Load() & cbStateMask; got != cbStateClosed {
			t.Fatalf("state after reset + threshold-1 errors = %d, want closed", got)
		}
	})

	t.Run("probe_release_allows_immediate_reprobe", func(t *testing.T) {
		clk := clocktest.New(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
		store := &gatedWindowStore{mem: NewMemory(10, time.Minute, clk)}
		lim := NewShared(store, "og:rl:sm:release", 10, time.Minute, clk, discard)

		for i := range redisCircuitFailThreshold {
			k := "trip_" + strconv.Itoa(i)
			sc := store.arm("og:rl:sm:release:" + k)
			sc.release <- errors.New("down")
			lim.Allow(k)
		}
		if got := lim.stateGen.Load() & cbStateMask; got != cbStateOpen {
			t.Fatalf("state = %d, want open", got)
		}

		clk.Advance(redisCircuitCooldown)
		gen, useRedis, isProbe := lim.beginRedisCall()
		if !useRedis || !isProbe {
			t.Fatalf("expected probe claim, got useRedis=%v isProbe=%v", useRedis, isProbe)
		}
		if got := lim.stateGen.Load() & cbStateMask; got != cbStateProbing {
			t.Fatalf("state during probe = %d, want probing", got)
		}
		if _, use2, isProbe2 := lim.beginRedisCall(); use2 || isProbe2 {
			t.Fatalf("concurrent caller during probe must fast-path fallback: use=%v probe=%v", use2, isProbe2)
		}

		lim.releaseProbe(gen)
		if got := lim.stateGen.Load() & cbStateMask; got != cbStateOpen {
			t.Fatalf("state after releaseProbe = %d, want open", got)
		}
		gen2, useRedis2, isProbe2 := lim.beginRedisCall()
		if !useRedis2 || !isProbe2 || gen2 == gen {
			t.Fatalf("expected fresh probe claim after releaseProbe: gen=%d prev=%d use=%v probe=%v", gen2, gen, useRedis2, isProbe2)
		}
		lim.endRedisCall(gen2, true, true)
		if got := lim.stateGen.Load() & cbStateMask; got != cbStateClosed {
			t.Fatalf("state after probe success = %d, want closed", got)
		}
	})

	t.Run("backward_clock_jump_during_open_clamps_cooldown", func(t *testing.T) {
		clk := clocktest.New(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
		store := &toggleWindowStore{mem: NewMemory(10, time.Minute, clk)}
		store.blackhole.Store(true)
		lim := NewShared(store, "og:rl:sm:clock", 10, time.Minute, clk, discard)
		lim.opTimeout = 10 * time.Millisecond

		for i := range redisCircuitFailThreshold {
			lim.Allow("trip_" + strconv.Itoa(i))
		}
		callsAfterTrip := store.calls.Load()

		clk.Advance(-time.Hour)
		store.blackhole.Store(false)

		lim.Allow("during_backward_jump")
		if store.calls.Load() != callsAfterTrip {
			t.Fatal("backward clock jump must clamp cooldown rather than immediately stampeding Redis")
		}

		clk.Advance(redisCircuitCooldown - time.Millisecond)
		lim.Allow("just_before_clamped_cooldown")
		if store.calls.Load() != callsAfterTrip {
			t.Fatal("must remain open until clamped cooldown elapses")
		}

		clk.Advance(time.Millisecond)
		lim.Allow("after_clamped_cooldown")
		if store.calls.Load() != callsAfterTrip+1 {
			t.Fatalf("expected probe right after clamped cooldown (not 1h wedge), calls=%d want %d", store.calls.Load(), callsAfterTrip+1)
		}
		if got := lim.stateGen.Load() & cbStateMask; got != cbStateClosed {
			t.Fatalf("state after recovery = %d, want closed", got)
		}
	})

	t.Run("concurrent_state_transitions_race_free", func(_ *testing.T) {
		clk := clocktest.New(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
		store := &toggleWindowStore{mem: NewMemory(1_000_000, time.Minute, clk)}
		lim := NewShared(store, "og:rl:sm:race", 1_000_000, time.Minute, clk, discard)
		lim.opTimeout = 5 * time.Millisecond

		var wg sync.WaitGroup
		stop := make(chan struct{})
		for w := range 16 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := 0; ; i++ {
					select {
					case <-stop:
						return
					default:
					}
					k := "rk_" + strconv.Itoa((id*31+i)%64)
					switch i % 8 {
					case 0:
						lim.Blocked(k)
					case 1:
						lim.Reset(k)
					default:
						lim.Allow(k)
					}
				}
			}(w)
		}

		for cycle := range 6 {
			store.blackhole.Store(cycle%2 == 0)
			time.Sleep(15 * time.Millisecond)
			clk.Advance(redisCircuitCooldown + time.Second)
		}
		store.blackhole.Store(false)
		time.Sleep(15 * time.Millisecond)
		close(stop)
		wg.Wait()
	})
}
