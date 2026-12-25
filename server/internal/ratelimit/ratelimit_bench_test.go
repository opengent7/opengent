package ratelimit

import (
	"context"
	"io"
	"log/slog"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
)

func BenchmarkMemorySweepPause_100kLiveKeys(b *testing.B) {
	clk := clocktest.New(time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC))
	m := NewMemory(1_000_000_000, 24*time.Hour, clk)
	const totalKeys = 100_000
	keys := make([]string, totalKeys)
	for i := range totalKeys {
		k := "tenant_key_" + strconv.Itoa(i)
		keys[i] = k
		m.Allow(k)
	}
	b.ReportAllocs()
	b.ResetTimer()
	i := 0
	for b.Loop() {
		clk.Advance(2 * time.Second)
		m.AllowN(keys[i%totalKeys], 1)
		i++
	}
}

func BenchmarkMemoryAllowN_Parallel32(b *testing.B) {
	m := NewMemory(1_000_000_000, time.Hour, clock.Real{})
	const totalKeys = 100_000
	keys := make([]string, totalKeys)
	for i := range totalKeys {
		k := "tenant_key_" + strconv.Itoa(i)
		keys[i] = k
		m.Allow(k)
	}
	var workerID atomic.Uint64
	b.SetParallelism(32)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		idx := int((workerID.Add(1) * 1543) % totalKeys)
		for pb.Next() {
			m.AllowN(keys[idx], 1)
			idx++
			if idx == totalKeys {
				idx = 0
			}
		}
	})
}

type blackholeWindowStore struct{}

func (blackholeWindowStore) WindowAllow(ctx context.Context, _ string, _ int, _ time.Duration, _ int) (bool, time.Duration, error) {
	<-ctx.Done()
	return false, 0, ctx.Err()
}

func (blackholeWindowStore) WindowBlocked(ctx context.Context, _ string, _ int) (bool, time.Duration, error) {
	<-ctx.Done()
	return false, 0, ctx.Err()
}

func (blackholeWindowStore) WindowReset(ctx context.Context, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

func BenchmarkSharedAllow_BlackholeRedis(b *testing.B) {
	clk := clocktest.New(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	lim := NewShared(blackholeWindowStore{}, "og:rl:bench", 1_000_000_000, time.Minute, clk, slog.New(slog.NewTextHandler(io.Discard, nil)))
	for range 3 {
		lim.Allow("k_warmup")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		lim.Allow("k_hot")
	}
}
