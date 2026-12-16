package ratelimit

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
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
