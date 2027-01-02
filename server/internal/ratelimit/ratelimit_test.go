package ratelimit

import (
	"math"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
)

func TestMemoryFixedWindow(t *testing.T) {
	c := clocktest.New(time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC))
	m := NewMemory(2, time.Minute, c)
	for i := range 2 {
		if ok, _ := m.Allow("a"); !ok {
			t.Fatalf("request %d must be allowed", i)
		}
	}
	c.Advance(20 * time.Second)
	ok, retry := m.Allow("a")
	if ok || retry != 40*time.Second {
		t.Fatalf("third request: ok=%v retry=%v", ok, retry)
	}
	if ok, _ := m.Allow("b"); !ok {
		t.Fatal("keys must be counted independently")
	}
	c.Advance(40 * time.Second)
	if ok, _ := m.Allow("a"); !ok {
		t.Fatal("window must reset after the period")
	}
}

func TestMemorySweepsExpiredWindows(t *testing.T) {
	c := clocktest.New(time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC))
	m := NewMemory(1, time.Minute, c)
	for i := range sweepThreshold * 2 {
		m.Allow("k_" + strconv.Itoa(i))
	}
	before := m.totalWindows()
	c.Advance(time.Minute)
	for i := range memoryShardCount * 16 {
		m.Allow("fresh_" + strconv.Itoa(i))
	}
	after := m.totalWindows()
	if after >= before {
		t.Fatalf("expired windows must be swept: before=%d after=%d", before, after)
	}
}

func TestMemoryThrottlesSweepsWithinInterval(t *testing.T) {
	c := clocktest.New(time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC))
	m := NewMemory(10, time.Minute, c)
	var targetKey string
	var targetShard *memoryShard
	for i := range sweepThreshold * 2 {
		k := "k_" + strconv.Itoa(i)
		m.Allow(k)
		if targetShard == nil {
			s := m.shard(k)
			if !s.lastSweep.IsZero() {
				targetKey = k
				targetShard = s
			}
		}
	}
	if targetShard == nil {
		t.Fatal("expected at least one shard to record initial sweep timestamp at threshold")
	}
	firstSweep := targetShard.lastSweep
	c.Advance(sweepInterval / 2)
	m.Allow(targetKey)
	if !targetShard.lastSweep.Equal(firstSweep) {
		t.Fatalf("must not re-sweep within %v: got %v, want %v", sweepInterval, targetShard.lastSweep, firstSweep)
	}
	c.Advance(time.Minute)
	before := len(targetShard.windows)
	for i := range 8 {
		m.Allow(targetKey)
		_ = i
	}
	if len(targetShard.windows) >= before {
		t.Fatalf("expired windows in shard must be swept after interval+period: before=%d after=%d", before, len(targetShard.windows))
	}
}

func TestMemory100kKeysConcurrent32Workers(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC))
	m := NewMemory(5, time.Minute, clk)

	const (
		totalKeys = 100_000
		workers   = 32
	)
	var wg sync.WaitGroup
	perWorker := totalKeys / workers
	for w := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			start := id * perWorker
			end := start + perWorker
			for i := start; i < end; i++ {
				k := "tenant_" + strconv.Itoa(i)
				if ok, _ := m.Allow(k); !ok {
					t.Errorf("first allow for %s must succeed", k)
					return
				}
			}
		}(w)
	}
	wg.Wait()

	var allowedCount atomic.Int64
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				if ok, _ := m.Allow("hot_contended_key"); ok {
					allowedCount.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	if got := allowedCount.Load(); got != 5 {
		t.Fatalf("expected exactly 5 allowed calls for hot_contended_key, got %d", got)
	}
	if blocked, retry := m.Blocked("hot_contended_key"); !blocked || retry != time.Minute {
		t.Fatalf("expected hot_contended_key blocked=true retry=1m, got blocked=%v retry=%v", blocked, retry)
	}
	if ok, _ := m.Allow("isolated_other_tenant"); !ok {
		t.Fatal("other tenant key must remain unaffected")
	}

	clk.Advance(2 * time.Minute)
	before := m.totalWindows()
	for w := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 256 {
				m.Allow("post_expire_" + strconv.Itoa(id) + "_" + strconv.Itoa(i))
			}
		}(w)
	}
	wg.Wait()
	after := m.totalWindows()
	if after >= before/2 {
		t.Fatalf("expected amortized sweep to reclaim expired 100k keys: before=%d after=%d", before, after)
	}
}

func TestMemoryColdShardsDrainedUnderSingleHotKey(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC))
	m := NewMemory(1_000_000, time.Minute, clk)

	const totalKeys = 100_000
	for i := range totalKeys {
		m.Allow("cold_tenant_" + strconv.Itoa(i))
	}
	if got := m.totalWindows(); got != totalKeys {
		t.Fatalf("expected %d keys populated across shards, got %d", totalKeys, got)
	}

	clk.Advance(2 * time.Minute)
	for range 2000 {
		if ok, _ := m.Allow("single_hot_key"); !ok {
			t.Fatal("single hot key must be allowed")
		}
	}
	if got := m.totalWindows(); got != 1 {
		t.Fatalf("expected all cold shards to drain expired entries under single-key traffic, got %d remaining", got)
	}
}

func TestBlockedDoesNotCount(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC))
	m := NewMemory(2, time.Minute, clk)
	for range 5 {
		if blocked, _ := m.Blocked("k"); blocked {
			t.Fatal("checking must not use up the window")
		}
	}
	m.Allow("k")
	m.Allow("k")
	if blocked, retry := m.Blocked("k"); !blocked || retry != time.Minute {
		t.Fatalf("blocked=%v retry=%v", blocked, retry)
	}
	clk.Advance(time.Minute)
	if blocked, _ := m.Blocked("k"); blocked {
		t.Fatal("a new window is open")
	}
}

func BenchmarkMemoryAllowN_10kKeys(b *testing.B) {
	clk := clocktest.New(time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC))
	m := NewMemory(1_000_000_000, time.Minute, clk)
	keys := make([]string, sweepThreshold+100)
	for i := range keys {
		keys[i] = "key_" + strconv.Itoa(i)
		m.Allow(keys[i])
	}
	b.ResetTimer()
	i := 0
	for b.Loop() {
		m.AllowN(keys[i%len(keys)], 1)
		i++
	}
}

func TestMemoryShardPaddingAndNonEmptyShardsTracking(t *testing.T) {
	if sz := unsafe.Sizeof(memoryShard{}); sz < 128 || sz%64 != 0 {
		t.Fatalf("memoryShard size = %d, want >= 128 and 64B-aligned", sz)
	}

	clk := clocktest.New(time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC))
	m := NewMemory(5, time.Minute, clk)
	if got := m.nonEmptyShards.v.Load(); got != 0 {
		t.Fatalf("initial nonEmptyShards = %d, want 0", got)
	}

	if ok, _ := m.AllowN("reject_over_limit", 10); ok {
		t.Fatal("cost > limit must be rejected")
	}
	if got := m.nonEmptyShards.v.Load(); got != 0 {
		t.Fatalf("rejected key must not increment nonEmptyShards, got %d", got)
	}

	for i := range 256 {
		m.Allow("k_" + strconv.Itoa(i))
	}
	var actualNonEmpty int32
	for i := range m.shards {
		m.shards[i].mu.RLock()
		if len(m.shards[i].windows) > 0 {
			actualNonEmpty++
		}
		m.shards[i].mu.RUnlock()
	}
	if got := m.nonEmptyShards.v.Load(); got != actualNonEmpty {
		t.Fatalf("nonEmptyShards = %d, want %d", got, actualNonEmpty)
	}

	for i := range 256 {
		m.Reset("k_" + strconv.Itoa(i))
	}
	if got := m.nonEmptyShards.v.Load(); got != 0 {
		t.Fatalf("nonEmptyShards after full Reset = %d, want 0", got)
	}
}

func TestMemoryClockBoundariesAndBackwardJump(t *testing.T) {
	const sec = int64(time.Second)
	boundaryCases := []struct {
		name         string
		nowNano      int64
		untilNano    int64
		intervalNano int64
		wantCooldown bool
		wantDue      bool
	}{
		{name: "empty sentinel", nowNano: 1000, untilNano: emptySweepNano, intervalNano: sec, wantCooldown: false, wantDue: false},
		{name: "within cooldown", nowNano: 1000, untilNano: 1000 + sec, intervalNano: sec, wantCooldown: true, wantDue: false},
		{name: "exact boundary", nowNano: 1000 + sec, untilNano: 1000 + sec, intervalNano: sec, wantCooldown: false, wantDue: true},
		{name: "past boundary", nowNano: 1000 + 2*sec, untilNano: 1000 + sec, intervalNano: sec, wantCooldown: false, wantDue: true},
		{name: "backward jump exceeds interval", nowNano: 1000 - sec, untilNano: 1000 + sec, intervalNano: sec, wantCooldown: false, wantDue: true},
		{name: "epoch zero boundary within", nowNano: -sec, untilNano: 0, intervalNano: sec, wantCooldown: true, wantDue: false},
		{name: "epoch zero boundary due", nowNano: 0, untilNano: 0, intervalNano: sec, wantCooldown: false, wantDue: true},
		{name: "min int64 underflow guard", nowNano: math.MinInt64 + 1, untilNano: math.MinInt64 + 5, intervalNano: sec, wantCooldown: true, wantDue: false},
		{name: "extreme backward jump overflow guard", nowNano: math.MinInt64 + 1, untilNano: math.MaxInt64, intervalNano: sec, wantCooldown: false, wantDue: true},
	}
	for _, tc := range boundaryCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isWithinCooldown(tc.nowNano, tc.untilNano, tc.intervalNano); got != tc.wantCooldown {
				t.Fatalf("isWithinCooldown = %v, want %v", got, tc.wantCooldown)
			}
			if got := isShardSweepDue(tc.nowNano, tc.untilNano, tc.intervalNano); got != tc.wantDue {
				t.Fatalf("isShardSweepDue = %v, want %v", got, tc.wantDue)
			}
		})
	}

	t.Run("backward clock jump recovers and drains", func(t *testing.T) {
		clk := clocktest.New(time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC))
		m := NewMemory(1_000_000, time.Minute, clk)
		for i := range 2000 {
			m.Allow("cold_" + strconv.Itoa(i))
		}
		clk.Advance(-10 * time.Minute)
		for range 128 {
			if ok, _ := m.Allow("hot"); !ok {
				t.Fatal("hot must be allowed after backward jump")
			}
		}
		clk.Advance(12 * time.Minute)
		for range 512 {
			if ok, _ := m.Allow("hot"); !ok {
				t.Fatal("hot must be allowed after forward advance")
			}
		}
		if got := m.totalWindows(); got != 1 {
			t.Fatalf("expected expired keys drained after backward+forward clock jump, got %d remaining", got)
		}
		if got := m.nonEmptyShards.v.Load(); got != 1 {
			t.Fatalf("nonEmptyShards = %d, want 1", got)
		}
	})

	t.Run("epoch zero clock drains cold shards", func(t *testing.T) {
		clk := clocktest.New(time.Unix(0, 0).UTC())
		m := NewMemory(1_000_000, time.Minute, clk)
		for i := range 1000 {
			m.Allow("epoch_" + strconv.Itoa(i))
		}
		clk.Advance(2 * time.Minute)
		for range 512 {
			m.Allow("epoch_hot")
		}
		if got := m.totalWindows(); got != 1 {
			t.Fatalf("expected 1 window remaining at epoch zero clock, got %d", got)
		}
	})
}

func TestMemoryColdSweepTryLockNeverBlocksHotWriter(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC))
	m := NewMemory(1_000_000, time.Minute, clk)
	for i := range 1000 {
		m.Allow("k_" + strconv.Itoa(i))
	}
	clk.Advance(2 * time.Minute)

	lockedShard := m.shard("k_0")
	var otherKey string
	for i := range 1000 {
		cand := "hot_other_" + strconv.Itoa(i)
		if m.shard(cand) != lockedShard {
			otherKey = cand
			break
		}
	}

	lockedShard.mu.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 256 {
			m.Allow(otherKey)
		}
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		lockedShard.mu.Unlock()
		t.Fatal("cold shard sweep blocked on contended shard lock instead of TryLock")
	}
	lockedShard.mu.Unlock()

	for range 128 {
		m.Allow(otherKey)
	}
	if got := m.totalWindows(); got != 1 {
		t.Fatalf("expected remaining locked shard to drain after unlock, got %d", got)
	}
}

func TestMemorySingleShardExpiredWindowsDrainedBelowThreshold(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC))
	m := NewMemory(1_000_000, time.Minute, clk)

	target := &m.shards[0]
	sameShardKeys := make([]string, 0, 51)
	for i := 0; len(sameShardKeys) < 51; i++ {
		cand := "same_shard_" + strconv.Itoa(i)
		if m.shard(cand) == target {
			sameShardKeys = append(sameShardKeys, cand)
		}
	}

	for _, k := range sameShardKeys[:50] {
		if ok, _ := m.Allow(k); !ok {
			t.Fatalf("allow %s failed", k)
		}
	}
	if got := m.nonEmptyShards.v.Load(); got != 1 {
		t.Fatalf("nonEmptyShards = %d, want 1", got)
	}
	if got := m.totalWindows(); got != 50 {
		t.Fatalf("populated totalWindows = %d, want 50", got)
	}

	clk.Advance(2 * time.Minute)
	freshKey := sameShardKeys[50]
	for range 8 {
		if ok, _ := m.Allow(freshKey); !ok {
			t.Fatal("fresh key on same shard must be allowed")
		}
	}
	if got := m.totalWindows(); got != 1 {
		t.Fatalf("single-shard expired windows below threshold must drain, got %d remaining", got)
	}
	if got := m.nonEmptyShards.v.Load(); got != 1 {
		t.Fatalf("nonEmptyShards after drain = %d, want 1", got)
	}
}

func TestMemoryAllowNCostOverflowAndQuotaBoundaries(t *testing.T) {
	tests := []struct {
		name        string
		limit       int
		initialCost int
		nextCost    int
		wantAllow   bool
		wantRetry   time.Duration
	}{
		{
			name:        "max int cost overflows naive addition",
			limit:       10,
			initialCost: 1,
			nextCost:    math.MaxInt,
			wantAllow:   false,
			wantRetry:   40 * time.Second,
		},
		{
			name:        "max int limit with max int second cost denied without overflow",
			limit:       math.MaxInt,
			initialCost: 1,
			nextCost:    math.MaxInt,
			wantAllow:   false,
			wantRetry:   40 * time.Second,
		},
		{
			name:        "max int limit exact remaining quota allowed",
			limit:       math.MaxInt,
			initialCost: 1,
			nextCost:    math.MaxInt - 1,
			wantAllow:   true,
			wantRetry:   0,
		},
		{
			name:        "exact remaining quota allowed",
			limit:       10,
			initialCost: 3,
			nextCost:    7,
			wantAllow:   true,
			wantRetry:   0,
		},
		{
			name:        "one unit over remaining quota denied",
			limit:       10,
			initialCost: 3,
			nextCost:    8,
			wantAllow:   false,
			wantRetry:   40 * time.Second,
		},
		{
			name:        "already at limit rejects cost 1",
			limit:       10,
			initialCost: 10,
			nextCost:    1,
			wantAllow:   false,
			wantRetry:   40 * time.Second,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clk := clocktest.New(time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC))
			m := NewMemory(tc.limit, time.Minute, clk)
			if ok, _ := m.AllowN("x", tc.initialCost); !ok {
				t.Fatalf("initial AllowN(%d) must succeed", tc.initialCost)
			}
			clk.Advance(20 * time.Second)
			ok, retry := m.AllowN("x", tc.nextCost)
			if ok != tc.wantAllow || retry != tc.wantRetry {
				t.Fatalf("AllowN(%d) = (%v, %v), want (%v, %v)", tc.nextCost, ok, retry, tc.wantAllow, tc.wantRetry)
			}
			if !tc.wantAllow && tc.initialCost < tc.limit {
				if ok2, _ := m.AllowN("x", 1); !ok2 {
					t.Fatal("denied overflow request must not corrupt existing window count")
				}
			}
		})
	}
}
