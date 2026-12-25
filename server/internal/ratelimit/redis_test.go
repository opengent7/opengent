package ratelimit

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
