package ratelimit

import (
	"context"
	"io"
	"log/slog"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

func perfParallelism(targetGoroutines int) int {
	procs := runtime.GOMAXPROCS(0)
	if procs <= 1 {
		return targetGoroutines
	}
	p := (targetGoroutines + procs - 1) / procs
	if p < 1 {
		return 1
	}
	return p
}

func BenchmarkPerf10WH_MemoryAllowN_ExpiringChurn_P32(b *testing.B) {
	m := NewMemory(1_000_000_000, 5*time.Millisecond, clock.Real{})
	const (
		distinctKeys = 65536
		hotKeys      = 16
	)
	keys := make([]string, distinctKeys)
	for i := range distinctKeys {
		keys[i] = "churn_tenant_" + strconv.Itoa(i)
	}
	hot := make([]string, hotKeys)
	for i := range hotKeys {
		hot[i] = "hot_tenant_" + strconv.Itoa(i)
	}

	var workerID atomic.Uint64
	b.SetParallelism(perfParallelism(32))
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		id := workerID.Add(1)
		step := uint64(0)
		cursor := int((id * 2048) % distinctKeys)
		hotIdx := int(id % hotKeys)
		for pb.Next() {
			step++
			if step&3 == 0 {
				m.AllowN(hot[hotIdx], 1)
			} else {
				m.AllowN(keys[cursor], 1)
				cursor++
				if cursor == distinctKeys {
					cursor = 0
				}
			}
		}
	})
}

func BenchmarkPerf10WH_MemoryAllowN_NewKeyStorm_P32(b *testing.B) {
	m := NewMemory(1_000_000_000, 2*time.Millisecond, clock.Real{})
	const keyCount = 131072
	keys := make([]string, keyCount)
	for i := range keyCount {
		keys[i] = "ephemeral_ip_" + strconv.Itoa(i)
	}

	var workerID atomic.Uint64
	b.SetParallelism(perfParallelism(32))
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		id := workerID.Add(1)
		cursor := int((id * 4099) % keyCount)
		for pb.Next() {
			m.AllowN(keys[cursor], 1)
			cursor++
			if cursor == keyCount {
				cursor = 0
			}
		}
	})
}

type noopHealthyWindowStore struct{}

func (noopHealthyWindowStore) WindowAllow(context.Context, string, int, time.Duration, int) (bool, time.Duration, error) {
	return true, 0, nil
}

func (noopHealthyWindowStore) WindowBlocked(context.Context, string, int) (bool, time.Duration, error) {
	return false, 0, nil
}

func (noopHealthyWindowStore) WindowReset(context.Context, string) error {
	return nil
}

func BenchmarkPerf10WH_SharedAllowN_OpenCircuit_P32(b *testing.B) {
	lim := NewShared(blackholeWindowStore{}, "og:rl:perf:open", 1_000_000_000, time.Hour, clock.Real{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	lim.opTimeout = 2 * time.Millisecond
	lim.cooldown = time.Hour
	for i := range redisCircuitFailThreshold {
		lim.Allow("trip_" + strconv.Itoa(i))
	}

	const keyCount = 4096
	keys := make([]string, keyCount)
	for i := range keyCount {
		keys[i] = "open_k_" + strconv.Itoa(i)
	}

	var workerID atomic.Uint64
	b.SetParallelism(perfParallelism(32))
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		id := workerID.Add(1)
		cursor := int((id * 131) % keyCount)
		for pb.Next() {
			lim.AllowN(keys[cursor], 1)
			cursor++
			if cursor == keyCount {
				cursor = 0
			}
		}
	})
}

func BenchmarkPerf10WH_SharedAllowN_HealthyMock_P32(b *testing.B) {
	lim := NewShared(noopHealthyWindowStore{}, "og:rl:perf:ok", 1_000_000_000, time.Hour, clock.Real{}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	const keyCount = 4096
	keys := make([]string, keyCount)
	for i := range keyCount {
		keys[i] = "ok_k_" + strconv.Itoa(i)
	}

	var workerID atomic.Uint64
	b.SetParallelism(perfParallelism(32))
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		id := workerID.Add(1)
		cursor := int((id * 131) % keyCount)
		for pb.Next() {
			lim.AllowN(keys[cursor], 1)
			cursor++
			if cursor == keyCount {
				cursor = 0
			}
		}
	})
}
