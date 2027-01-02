package gateway

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
)

type slowVirtualKeyTouchStub struct {
	delay      time.Duration
	inFlight   atomic.Int64
	peak       atomic.Int64
	totalCalls atomic.Int64
}

func (s *slowVirtualKeyTouchStub) AuthenticateVirtualKey(context.Context, string) (ModelCaller, error) {
	return ModelCaller{}, nil
}

func (s *slowVirtualKeyTouchStub) TouchVirtualKey(ctx context.Context, _, _ string, _ time.Time) error {
	cur := s.inFlight.Add(1)
	s.totalCalls.Add(1)
	for {
		old := s.peak.Load()
		if cur <= old || s.peak.CompareAndSwap(old, cur) {
			break
		}
	}
	defer s.inFlight.Add(-1)
	if s.delay > 0 {
		timer := time.NewTimer(s.delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func waitModelKeyTouchWorkersIdle(t *testing.T, entry *ModelKeyEntry, stub *slowVirtualKeyTouchStub, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		entry.touchQMu.Lock()
		workers := entry.touchWorkers
		qCount := entry.touchQCount
		entry.touchQMu.Unlock()
		if workers == 0 && qCount == 0 && stub.inFlight.Load() == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("touch workers did not drain within %v", timeout)
}

func TestModelKeyEntryTouchDedupIncrementalEvictionAndZeroValue(t *testing.T) {
	t.Run("dedup_and_retrigger_after_interval", func(t *testing.T) {
		clk := clocktest.New(time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC))
		stub := &slowVirtualKeyTouchStub{}
		entry := &ModelKeyEntry{
			Proxy: &CredentialProxy{
				Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
				Clock:  clk,
			},
			Keys:       stub,
			TouchEvery: time.Minute,
		}

		entry.touch(context.Background(), "tnt_1", "mvk_1")
		entry.touch(context.Background(), "tnt_1", "mvk_1")
		waitModelKeyTouchWorkersIdle(t, entry, stub, 2*time.Second)
		if got := stub.totalCalls.Load(); got != 1 {
			t.Fatalf("throttled touches = %d, want 1", got)
		}

		clk.Advance(time.Minute)
		entry.touch(context.Background(), "tnt_1", "mvk_1")
		waitModelKeyTouchWorkersIdle(t, entry, stub, 2*time.Second)
		if got := stub.totalCalls.Load(); got != 2 {
			t.Fatalf("post-interval touches = %d, want 2", got)
		}
	})

	t.Run("zero_value_entry_without_proxy_does_not_panic", func(t *testing.T) {
		stub := &slowVirtualKeyTouchStub{}
		entry := &ModelKeyEntry{Keys: stub}
		entry.touch(context.Background(), "tnt_1", "mvk_nil_proxy")
		waitModelKeyTouchWorkersIdle(t, entry, stub, 2*time.Second)
		if got := stub.totalCalls.Load(); got != 1 {
			t.Fatalf("touches = %d, want 1", got)
		}
	})

	t.Run("shard_hard_max_evicts_incrementally_without_map_wipe", func(t *testing.T) {
		clk := clocktest.New(time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC))
		stub := &slowVirtualKeyTouchStub{}
		entry := &ModelKeyEntry{
			Proxy: &CredentialProxy{
				Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
				Clock:  clk,
			},
			Keys:       stub,
			TouchEvery: time.Hour,
		}

		targetShard := modelKeyTouchShardIndex("mvk_hot_anchor")
		entry.touch(context.Background(), "tnt_1", "mvk_hot_anchor")
		sameShard := make([]string, 0, modelKeyTouchShardHardMax+20)
		for seq := 0; len(sameShard) < modelKeyTouchShardHardMax+20; seq++ {
			id := fmt.Sprintf("mvk_same_%020d", seq)
			if modelKeyTouchShardIndex(id) == targetShard {
				sameShard = append(sameShard, id)
				entry.touch(context.Background(), "tnt_1", id)
			}
		}
		waitModelKeyTouchWorkersIdle(t, entry, stub, 5*time.Second)

		shard := &entry.touched[targetShard]
		shard.mu.Lock()
		n := len(shard.entries)
		shard.mu.Unlock()
		if n > modelKeyTouchShardHardMax {
			t.Fatalf("shard entries = %d, exceeds hard max %d", n, modelKeyTouchShardHardMax)
		}
		if n < modelKeyTouchShardHardMax-4 {
			t.Fatalf("shard entries = %d, looks like full wipe instead of incremental eviction (hard max %d)", n, modelKeyTouchShardHardMax)
		}
	})
}

func TestModelKeyEntryTouch105kCliffBoundedGoroutines(t *testing.T) {
	stub := &slowVirtualKeyTouchStub{delay: 25 * time.Millisecond}
	entry := &ModelKeyEntry{
		Proxy:      &CredentialProxy{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))},
		Keys:       stub,
		TouchEvery: time.Hour,
	}

	const totalKeys = 105000
	baseG := runtime.NumGoroutine()
	peakG := baseG
	for i := range totalKeys {
		entry.touch(context.Background(), "tnt_1", fmt.Sprintf("mvk_cliff_%019d", i))
		if i%5000 == 0 {
			if g := runtime.NumGoroutine(); g > peakG {
				peakG = g
			}
		}
	}
	if g := runtime.NumGoroutine(); g > peakG {
		peakG = g
	}

	waitModelKeyTouchWorkersIdle(t, entry, stub, 10*time.Second)

	if peak := stub.peak.Load(); peak > modelKeyTouchMaxWorkers {
		t.Fatalf("peak concurrent TouchVirtualKey = %d, want <= %d", peak, modelKeyTouchMaxWorkers)
	}
	if peakG > baseG+modelKeyTouchMaxWorkers+32 {
		t.Fatalf("peak goroutines = %d (base=%d), exceeded bounded worker cap", peakG, baseG)
	}

	beforeRetouch := stub.totalCalls.Load()
	for i := range 1000 {
		entry.touch(context.Background(), "tnt_1", fmt.Sprintf("mvk_cliff_%019d", i))
	}
	waitModelKeyTouchWorkersIdle(t, entry, stub, 5*time.Second)
	retouchCalls := stub.totalCalls.Load() - beforeRetouch
	if retouchCalls > 100 {
		t.Fatalf("105k-key cliff wiped hot throttle state: retouchCalls=%d/1000", retouchCalls)
	}
	t.Logf("ModelKeyEntry 105k cliff: baseG=%d peakG=%d peakTouchInFlight=%d retouchCalls=%d/1000",
		baseG, peakG, stub.peak.Load(), retouchCalls)
}

func BenchmarkModelKeyEntryTouchParallel(b *testing.B) {
	for _, keysCount := range []int{1000, 10000, 100000} {
		b.Run(fmt.Sprintf("Keys=%d/HotThrottled", keysCount), func(b *testing.B) {
			stub := &slowVirtualKeyTouchStub{}
			entry := &ModelKeyEntry{
				Proxy:      &CredentialProxy{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))},
				Keys:       stub,
				TouchEvery: time.Hour,
			}
			ids := make([]string, keysCount)
			for i := range keysCount {
				ids[i] = fmt.Sprintf("mvk_%026d", i)
				shard := &entry.touched[modelKeyTouchShardIndex(ids[i])]
				shard.mu.Lock()
				if shard.entries == nil {
					shard.entries = make(map[string]time.Time)
				}
				shard.entries[ids[i]] = time.Now()
				shard.mu.Unlock()
			}

			var seq atomic.Int64
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				i := int((seq.Add(1) - 1) % int64(keysCount))
				for pb.Next() {
					entry.touch(context.Background(), "tnt_1", ids[i])
					i++
					if i == keysCount {
						i = 0
					}
				}
			})
		})
	}
}
