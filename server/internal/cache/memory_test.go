package cache

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMemoryHugeKeysetAndAmortizedSweep(t *testing.T) {
	ctx := context.Background()
	var nowUnix atomic.Int64
	nowUnix.Store(time.Unix(1_700_000_000, 0).UnixNano())

	m := NewMemory()
	m.now = func() time.Time { return time.Unix(0, nowUnix.Load()) }
	advance := func(d time.Duration) { nowUnix.Add(int64(d)) }

	const n = 10_000
	for i := range n {
		k := fmt.Sprintf("opengent:tunnel:owner:nod_%06d", i)
		if err := m.Set(ctx, k, fmt.Sprintf("gw-%d", i%4), 10*time.Second); err != nil {
			t.Fatalf("set %d: %v", i, err)
		}
	}

	for i := range n {
		k := fmt.Sprintf("opengent:tunnel:owner:nod_%06d", i)
		want := fmt.Sprintf("gw-%d", i%4)
		got, ok, err := m.Get(ctx, k)
		if err != nil || !ok || got != want {
			t.Fatalf("live get %s: got=%q ok=%v err=%v", k, got, ok, err)
		}
	}

	advance(11 * time.Second)
	for _, i := range []int{0, 123, 4999, 9999} {
		k := fmt.Sprintf("opengent:tunnel:owner:nod_%06d", i)
		want := fmt.Sprintf("gw-%d", i%4)
		if _, ok, err := m.Get(ctx, k); err != nil || ok {
			t.Fatalf("expired get %s returned ok=%v err=%v", k, ok, err)
		}
		if ok, err := m.CompareAndExpire(ctx, k, want, time.Minute); err != nil || ok {
			t.Fatalf("expired CompareAndExpire %s returned ok=%v err=%v", k, ok, err)
		}
		if ok, err := m.CompareAndDelete(ctx, k, want); err != nil || ok {
			t.Fatalf("expired CompareAndDelete %s returned ok=%v err=%v", k, ok, err)
		}
	}

	for i := range memoryShardCount * 4 {
		k := fmt.Sprintf("fresh-key-%d", i)
		if err := m.Set(ctx, k, "gw-new", time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	var totalStored int
	for i := range memoryShardCount {
		m.shards[i].mu.RLock()
		totalStored += len(m.shards[i].items)
		m.shards[i].mu.RUnlock()
	}
	if totalStored > memoryShardCount*8 {
		t.Fatalf("amortized sweep did not reclaim expired entries: %d items remain", totalStored)
	}
}

func TestMemoryConcurrentReconnectStormAndFencing(t *testing.T) {
	ctx := context.Background()
	m := NewMemory()

	const (
		workers = 16
		keys    = 512
		iters   = 400
	)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			owner := fmt.Sprintf("gw-%d", id)
			for i := range iters {
				k := fmt.Sprintf("nod_%04d", (i+id*17)%keys)
				switch i % 10 {
				case 0:
					if err := m.Set(ctx, k, owner, 50*time.Millisecond); err != nil {
						t.Errorf("set: %v", err)
						return
					}
				case 1:
					if _, err := m.CompareAndExpire(ctx, k, owner, 50*time.Millisecond); err != nil {
						t.Errorf("compare and expire: %v", err)
						return
					}
				case 2:
					if _, err := m.CompareAndDelete(ctx, k, owner); err != nil {
						t.Errorf("compare and delete: %v", err)
						return
					}
				default:
					if _, _, err := m.Get(ctx, k); err != nil {
						t.Errorf("get: %v", err)
						return
					}
				}
			}
		}(w)
	}
	wg.Wait()

	if err := m.Set(ctx, "fence", "owner-A", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := m.Set(ctx, "fence", "owner-B", time.Minute); err != nil {
		t.Fatal(err)
	}
	if ok, err := m.CompareAndDelete(ctx, "fence", "owner-A"); err != nil || ok {
		t.Fatalf("stale owner-A deleted owner-B: ok=%v err=%v", ok, err)
	}
	if v, ok, err := m.Get(ctx, "fence"); err != nil || !ok || v != "owner-B" {
		t.Fatalf("after stale delete: v=%q ok=%v err=%v", v, ok, err)
	}
}
