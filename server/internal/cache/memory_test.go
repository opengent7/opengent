package cache

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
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

func TestMemorySamplesClockUnderShardLock(t *testing.T) {
	ctx := context.Background()
	base := time.Unix(1_700_000_000, 0)
	var nowUnix atomic.Int64
	var nowCalls atomic.Int64
	nowUnix.Store(base.UnixNano())

	m := NewMemory()
	m.now = func() time.Time {
		nowCalls.Add(1)
		return time.Unix(0, nowUnix.Load())
	}
	advance := func(d time.Duration) { nowUnix.Add(int64(d)) }
	curNow := func() time.Time { return time.Unix(0, nowUnix.Load()) }

	t.Run("CompareAndExpire rejects entry that expires while waiting for shard lock", func(t *testing.T) {
		const key = "lock-contention-cae"
		if err := m.Set(ctx, key, "owner-1", 5*time.Second); err != nil {
			t.Fatal(err)
		}
		s := m.shard(key)
		s.mu.Lock()
		callsBefore := nowCalls.Load()

		entered := make(chan struct{})
		type result struct {
			ok  bool
			err error
		}
		resCh := make(chan result, 1)
		go func() {
			close(entered)
			ok, err := m.CompareAndExpire(ctx, key, "owner-1", 30*time.Second)
			resCh <- result{ok: ok, err: err}
		}()

		<-entered
		time.Sleep(20 * time.Millisecond)
		if got := nowCalls.Load(); got != callsBefore {
			s.mu.Unlock()
			t.Fatalf("CompareAndExpire sampled clock before acquiring shard lock: calls %d -> %d", callsBefore, got)
		}
		advance(6 * time.Second)
		s.mu.Unlock()

		res := <-resCh
		if res.err != nil || res.ok {
			t.Fatalf("CompareAndExpire renewed already-expired entry: ok=%v err=%v", res.ok, res.err)
		}
		if _, ok, err := m.Get(ctx, key); err != nil || ok {
			t.Fatalf("expired entry still present after CompareAndExpire: ok=%v err=%v", ok, err)
		}
	})

	t.Run("CompareAndDelete rejects entry that expires while waiting for shard lock", func(t *testing.T) {
		const key = "lock-contention-cad"
		if err := m.Set(ctx, key, "owner-1", 5*time.Second); err != nil {
			t.Fatal(err)
		}
		s := m.shard(key)
		s.mu.Lock()
		callsBefore := nowCalls.Load()

		entered := make(chan struct{})
		type result struct {
			ok  bool
			err error
		}
		resCh := make(chan result, 1)
		go func() {
			close(entered)
			ok, err := m.CompareAndDelete(ctx, key, "owner-1")
			resCh <- result{ok: ok, err: err}
		}()

		<-entered
		time.Sleep(20 * time.Millisecond)
		if got := nowCalls.Load(); got != callsBefore {
			s.mu.Unlock()
			t.Fatalf("CompareAndDelete sampled clock before acquiring shard lock: calls %d -> %d", callsBefore, got)
		}
		advance(6 * time.Second)
		s.mu.Unlock()

		res := <-resCh
		if res.err != nil || res.ok {
			t.Fatalf("CompareAndDelete deleted already-expired entry: ok=%v err=%v", res.ok, res.err)
		}
		if _, ok, err := m.Get(ctx, key); err != nil || ok {
			t.Fatalf("expired entry still present after CompareAndDelete: ok=%v err=%v", ok, err)
		}
	})

	t.Run("Set TTL starts from under-lock acquisition", func(t *testing.T) {
		const key = "lock-contention-set"
		const ttl = 10 * time.Second
		s := m.shard(key)
		s.mu.Lock()
		callsBefore := nowCalls.Load()

		entered := make(chan struct{})
		errCh := make(chan error, 1)
		go func() {
			close(entered)
			errCh <- m.Set(ctx, key, "owner-2", ttl)
		}()

		<-entered
		time.Sleep(20 * time.Millisecond)
		if got := nowCalls.Load(); got != callsBefore {
			s.mu.Unlock()
			t.Fatalf("Set sampled clock before acquiring shard lock: calls %d -> %d", callsBefore, got)
		}
		advance(6 * time.Second)
		wantExpires := curNow().Add(ttl)
		s.mu.Unlock()

		if err := <-errCh; err != nil {
			t.Fatalf("Set failed: %v", err)
		}
		s.mu.RLock()
		gotItem, ok := s.items[key]
		s.mu.RUnlock()
		if !ok || !gotItem.expires.Equal(wantExpires) {
			t.Fatalf("Set expires=%v ok=%v, want %v", gotItem.expires, ok, wantExpires)
		}

		advance(ttl - time.Second)
		if v, ok, err := m.Get(ctx, key); err != nil || !ok || v != "owner-2" {
			t.Fatalf("entry expired early before under-lock TTL: v=%q ok=%v err=%v", v, ok, err)
		}
		advance(time.Second)
		if _, ok, err := m.Get(ctx, key); err != nil || ok {
			t.Fatalf("entry did not expire at under-lock TTL boundary: ok=%v err=%v", ok, err)
		}
	})
}

func TestMemoryShardPaddingAndBoundedSweep(t *testing.T) {
	if sz := unsafe.Sizeof(memoryShard{}); sz < 128 || sz%64 != 0 {
		t.Fatalf("memoryShard size = %d, want >= 128 and 64B-aligned", sz)
	}

	ctx := context.Background()
	var nowUnix atomic.Int64
	nowUnix.Store(time.Unix(1_700_000_000, 0).UnixNano())
	m := NewMemory()
	m.now = func() time.Time { return time.Unix(0, nowUnix.Load()) }

	if err := m.Set(ctx, "bad-ttl", "v", 0); !errors.Is(err, ErrInvalidTTL) {
		t.Fatalf("Set ttl=0 err=%v, want ErrInvalidTTL", err)
	}
	if err := m.Set(ctx, "bad-ttl", "v", -time.Second); !errors.Is(err, ErrInvalidTTL) {
		t.Fatalf("Set ttl<0 err=%v, want ErrInvalidTTL", err)
	}
	if _, err := m.CompareAndExpire(ctx, "bad-ttl", "v", 0); !errors.Is(err, ErrInvalidTTL) {
		t.Fatalf("CompareAndExpire ttl=0 err=%v, want ErrInvalidTTL", err)
	}

	shardKeys := collectSingleShardKeys(m, 1024)
	for _, k := range shardKeys {
		if err := m.Set(ctx, k, "v1", 5*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	if got := m.nonEmptyShards.v.Load(); got != 1 {
		t.Fatalf("nonEmptyShards = %d, want 1", got)
	}

	nowUnix.Add(int64(10 * time.Second))
	if err := m.Set(ctx, shardKeys[0], "fresh", time.Minute); err != nil {
		t.Fatal(err)
	}
	s := &m.shards[0]
	s.mu.RLock()
	afterOneStep := len(s.items)
	s.mu.RUnlock()
	if afterOneStep < 1024-memoryShardSweepBudget-1 || afterOneStep >= 1024 {
		t.Fatalf("single sweep step should remove bounded budget (%d), remaining=%d", memoryShardSweepBudget, afterOneStep)
	}

	for range 16 {
		if err := m.Set(ctx, shardKeys[0], "fresh", time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	s.mu.RLock()
	afterDrain := len(s.items)
	s.mu.RUnlock()
	if afterDrain != 1 {
		t.Fatalf("incremental bounded sweep did not finish draining expired shard: remaining=%d", afterDrain)
	}
}

func TestMemoryColdShardsDrainedUnderSingleHotKeyAndTryLock(t *testing.T) {
	ctx := context.Background()
	var nowUnix atomic.Int64
	nowUnix.Store(time.Unix(1_700_000_000, 0).UnixNano())
	m := NewMemory()
	m.now = func() time.Time { return time.Unix(0, nowUnix.Load()) }

	const n = 20_000
	for i := range n {
		if err := m.Set(ctx, "cold_"+strconv.Itoa(i), "v", 10*time.Second); err != nil {
			t.Fatal(err)
		}
	}

	nowUnix.Add(int64(20 * time.Second))

	lockedShard := m.shard("cold_0")
	var hotKey string
	for i := range 1000 {
		cand := "single_hot_" + strconv.Itoa(i)
		if m.shard(cand) != lockedShard {
			hotKey = cand
			break
		}
	}

	lockedShard.mu.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 256 {
			if err := m.Set(ctx, hotKey, "hot", time.Hour); err != nil {
				t.Errorf("Set hotKey: %v", err)
				return
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		lockedShard.mu.Unlock()
		t.Fatal("cold shard probe blocked on locked shard instead of TryLock")
	}
	lockedShard.mu.Unlock()

	for range 512 {
		if err := m.Set(ctx, hotKey, "hot", time.Hour); err != nil {
			t.Fatal(err)
		}
	}

	total := 0
	for i := range m.shards {
		m.shards[i].mu.RLock()
		total += len(m.shards[i].items)
		m.shards[i].mu.RUnlock()
	}
	if total != 1 {
		t.Fatalf("expected all cold shards drained leaving only hot key, got %d items", total)
	}
	if got := m.nonEmptyShards.v.Load(); got != 1 {
		t.Fatalf("nonEmptyShards = %d, want 1", got)
	}
}

func TestMemoryZeroNegativeAndBackwardClocks(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		name  string
		start time.Time
	}{
		{name: "zero_time", start: time.Time{}},
		{name: "unix_epoch_zero", start: time.Unix(0, 0).UTC()},
		{name: "negative_unix", start: time.Unix(-100, 0).UTC()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cur atomic.Value
			cur.Store(tc.start)
			m := NewMemory()
			m.now = func() time.Time { return cur.Load().(time.Time) }

			if err := m.Set(ctx, "a", "1", 5*time.Second); err != nil {
				t.Fatal(err)
			}
			if err := m.Set(ctx, "b", "2", 5*time.Second); err != nil {
				t.Fatal(err)
			}
			if v, ok, err := m.Get(ctx, "a"); err != nil || !ok || v != "1" {
				t.Fatalf("live Get a: v=%q ok=%v err=%v", v, ok, err)
			}
			cur.Store(tc.start.Add(6 * time.Second))
			if _, ok, err := m.Get(ctx, "a"); err != nil || ok {
				t.Fatalf("expired Get a: ok=%v err=%v", ok, err)
			}
			if ok, err := m.CompareAndExpire(ctx, "b", "2", 5*time.Second); err != nil || ok {
				t.Fatalf("expired CompareAndExpire b: ok=%v err=%v", ok, err)
			}
			if got := m.nonEmptyShards.v.Load(); got != 0 {
				t.Fatalf("nonEmptyShards after all entries expired via Get/CAE = %d, want 0", got)
			}
		})
	}

	t.Run("backward_clock_jump_recovers", func(t *testing.T) {
		var nowUnix atomic.Int64
		nowUnix.Store(time.Unix(1_700_000_000, 0).UnixNano())
		m := NewMemory()
		m.now = func() time.Time { return time.Unix(0, nowUnix.Load()) }

		for i := range 2000 {
			if err := m.Set(ctx, "bk_"+strconv.Itoa(i), "v", 30*time.Second); err != nil {
				t.Fatal(err)
			}
		}
		nowUnix.Add(int64(-10 * time.Minute))
		for range 128 {
			if err := m.Set(ctx, "hot_bk", "v", time.Hour); err != nil {
				t.Fatal(err)
			}
		}
		nowUnix.Add(int64(11 * time.Minute))
		for range 512 {
			if err := m.Set(ctx, "hot_bk", "v", time.Hour); err != nil {
				t.Fatal(err)
			}
		}
		total := 0
		for i := range m.shards {
			m.shards[i].mu.RLock()
			total += len(m.shards[i].items)
			m.shards[i].mu.RUnlock()
		}
		if total != 1 {
			t.Fatalf("expected expired entries drained after backward+forward clock jump, remaining=%d", total)
		}
		if ok, err := m.CompareAndDelete(ctx, "hot_bk", "v"); err != nil || !ok {
			t.Fatalf("CompareAndDelete hot_bk: ok=%v err=%v", ok, err)
		}
		if got := m.nonEmptyShards.v.Load(); got != 0 {
			t.Fatalf("nonEmptyShards after deleting last key = %d, want 0", got)
		}
	})
}
