package ratelimit

import (
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
