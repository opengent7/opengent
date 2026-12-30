package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type recordingActivity struct {
	mu    sync.Mutex
	calls []string
	done  chan struct{}
}

func (r *recordingActivity) TouchActivity(_ context.Context, tenantID, instanceID string) error {
	r.mu.Lock()
	r.calls = append(r.calls, tenantID+"/"+instanceID)
	r.mu.Unlock()
	r.done <- struct{}{}
	return nil
}

func TestTouchIsThrottledPerInstance(t *testing.T) {
	rec := &recordingActivity{done: make(chan struct{}, 10)}
	now := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	p := NewInstanceProxy(InstanceOptions{
		Logger: slog.New(slog.DiscardHandler), EnvDomain: "env.test", Activity: rec,
		Now: func() time.Time { return now },
	}).(*instanceProxy)
	a := Route{InstanceID: "ins_a", TenantID: "tnt_1"}
	wait := func(n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			select {
			case <-rec.done:
			case <-time.After(2 * time.Second):
				t.Fatalf("expected %d touches", n)
			}
		}
	}
	p.touch(a, false)
	p.touch(a, false)
	p.touch(Route{InstanceID: "ins_b", TenantID: "tnt_1"}, false)
	wait(2)
	now = now.Add(activityInterval)
	p.touch(a, false)
	p.touch(a, true)
	wait(2)
	p.touch(Route{InstanceID: "ins_c"}, true)
	select {
	case <-rec.done:
		t.Fatal("route without tenant must not be recorded")
	case <-time.After(100 * time.Millisecond):
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	count := map[string]int{}
	for _, c := range rec.calls {
		count[c]++
	}
	if len(rec.calls) != 4 || count["tnt_1/ins_a"] != 3 || count["tnt_1/ins_b"] != 1 {
		t.Fatalf("touches: %v", rec.calls)
	}
}

func TestTouchDebounceIsTenantScoped(t *testing.T) {
	rec := &recordingActivity{done: make(chan struct{}, 10)}
	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	p := NewInstanceProxy(InstanceOptions{
		Logger: slog.New(slog.DiscardHandler), EnvDomain: "env.test", Activity: rec,
		Now: func() time.Time { return now },
	}).(*instanceProxy)

	tenantA := Route{TenantID: "tenant-a", InstanceID: "ins_shared"}
	tenantB := Route{TenantID: "tenant-b", InstanceID: "ins_shared"}

	p.touch(tenantA, false)
	p.touch(tenantB, false)
	p.touch(tenantA, false)
	p.touch(tenantB, false)

	for range 2 {
		select {
		case <-rec.done:
		case <-time.After(2 * time.Second):
			t.Fatal("expected TouchActivity for both tenant-a and tenant-b")
		}
	}
	waitTouchWorkersIdle(t, p)

	rec.mu.Lock()
	defer rec.mu.Unlock()
	count := map[string]int{}
	for _, c := range rec.calls {
		count[c]++
	}
	if len(rec.calls) != 2 || count["tenant-a/ins_shared"] != 1 || count["tenant-b/ins_shared"] != 1 {
		t.Fatalf("tenant-scoped touches = %v, want 1 each for tenant-a/ins_shared and tenant-b/ins_shared", rec.calls)
	}
}

func countTouchedEntries(p *instanceProxy) int {
	total := 0
	for i := range touchShardCount {
		s := &p.touched[i]
		s.mu.Lock()
		total += len(s.entries)
		s.mu.Unlock()
	}
	return total
}

func waitTouchWorkersIdle(t *testing.T, p *instanceProxy) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		p.touchQMu.Lock()
		workers, qCount := p.touchWorkers, p.touchQCount
		p.touchQMu.Unlock()
		if workers == 0 && qCount == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	p.touchQMu.Lock()
	defer p.touchQMu.Unlock()
	t.Fatalf("touch workers did not drain: workers=%d qCount=%d busy=%d", p.touchWorkers, p.touchQCount, p.touchBusy)
}

func TestTouchOver10kActiveDebounceAndBoundedEviction(t *testing.T) {
	var calls atomic.Int64
	act := activityFunc(func(context.Context, string, string) error {
		calls.Add(1)
		return nil
	})
	baseNow := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	var clockNano atomic.Int64
	clockNano.Store(baseNow.UnixNano())
	p := NewInstanceProxy(InstanceOptions{
		Logger:   slog.New(slog.DiscardHandler),
		Activity: act,
		Now:      func() time.Time { return time.Unix(0, clockNano.Load()) },
	}).(*instanceProxy)

	const total = 15000
	routes := make([]Route, total)
	for i := range total {
		routes[i] = Route{TenantID: "tnt_1", InstanceID: fmt.Sprintf("ins_%026d", i)}
	}
	for _, r := range routes {
		key := touchKey{tenantID: r.TenantID, instanceID: r.InstanceID}
		s := &p.touched[touchShardIndex(key.tenantID, key.instanceID)]
		s.mu.Lock()
		if s.entries == nil {
			s.entries = make(map[touchKey]time.Time)
		}
		s.entries[key] = baseNow
		s.mu.Unlock()
	}

	clockNano.Store(baseNow.Add(10 * time.Second).UnixNano())
	p.touch(routes[0], false)
	waitTouchWorkersIdle(t, p)
	if got := calls.Load(); got != 0 {
		t.Fatalf("active instance touched within activityInterval: calls=%d, want 0", got)
	}

	p.touch(routes[0], true)
	waitTouchWorkersIdle(t, p)
	if got := calls.Load(); got != 1 {
		t.Fatalf("force=true touch did not fire: calls=%d, want 1", got)
	}
	if got := countTouchedEntries(p); got != total {
		t.Fatalf("active entries evicted prematurely: got %d, want %d", got, total)
	}

	clockNano.Store(baseNow.Add(2 * activityInterval).UnixNano())
	for i := range 2000 {
		p.touch(Route{TenantID: "tnt_1", InstanceID: fmt.Sprintf("ins_fresh_%020d", i)}, false)
	}
	waitTouchWorkersIdle(t, p)
	afterEvict := countTouchedEntries(p)
	if afterEvict >= total {
		t.Fatalf("expired entries were not incrementally evicted: got %d (started %d)", afterEvict, total)
	}
	maxExpected := touchShardCount*touchShardEvictThreshold + 2000
	if afterEvict > maxExpected {
		t.Fatalf("entries after eviction = %d, want <= %d", afterEvict, maxExpected)
	}

	t.Run("backward_clock_step_does_not_wedge_eviction", func(t *testing.T) {
		var s touchShard
		t0 := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		s.entries = make(map[touchKey]time.Time, touchShardEvictThreshold+40)
		for i := range touchShardEvictThreshold + 40 {
			s.entries[touchKey{tenantID: "tnt_1", instanceID: fmt.Sprintf("ins_%d", i)}] = t0
		}
		s.lastSweep = t0.Add(time.Hour)
		s.record(touchKey{tenantID: "tnt_1", instanceID: "ins_new"}, t0.Add(2*activityInterval), false)
		if len(s.entries) >= touchShardEvictThreshold+40 {
			t.Fatalf("backward clock step wedged sweep: len=%d", len(s.entries))
		}
	})

	t.Run("hard_cap_bounds_memory_under_extreme_unique_churn", func(t *testing.T) {
		var s touchShard
		t0 := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		for i := range touchShardHardMax + 250 {
			s.record(touchKey{tenantID: "tnt_1", instanceID: fmt.Sprintf("ins_%d", i)}, t0, false)
		}
		if len(s.entries) > touchShardHardMax {
			t.Fatalf("shard exceeded hard cap: len=%d, cap=%d", len(s.entries), touchShardHardMax)
		}
	})
}

type activityFunc func(ctx context.Context, tenantID, instanceID string) error

func (f activityFunc) TouchActivity(ctx context.Context, tenantID, instanceID string) error {
	return f(ctx, tenantID, instanceID)
}

func TestTouchBoundedWorkersNoHeadOfLineBlocking(t *testing.T) {
	t.Run("slow_first_touch_does_not_block_second_touch", func(t *testing.T) {
		blockFirst := make(chan struct{})
		firstStarted := make(chan struct{}, 1)
		secondDone := make(chan struct{}, 1)
		p := NewInstanceProxy(InstanceOptions{
			Logger: slog.New(slog.DiscardHandler),
			Activity: activityFunc(func(_ context.Context, _, instanceID string) error {
				if instanceID == "ins_slow" {
					firstStarted <- struct{}{}
					<-blockFirst
					return nil
				}
				if instanceID == "ins_fast" {
					secondDone <- struct{}{}
				}
				return nil
			}),
		}).(*instanceProxy)

		p.touch(Route{TenantID: "tnt_1", InstanceID: "ins_slow"}, true)
		<-firstStarted
		p.touch(Route{TenantID: "tnt_1", InstanceID: "ins_fast"}, true)

		select {
		case <-secondDone:
		case <-time.After(2 * time.Second):
			close(blockFirst)
			t.Fatal("fast touch was head-of-line blocked behind slow touch")
		}
		close(blockFirst)
		waitTouchWorkersIdle(t, p)
	})

	t.Run("worker_concurrency_and_queue_stay_strictly_bounded", func(t *testing.T) {
		release := make(chan struct{})
		var (
			inFlight atomic.Int32
			peak     atomic.Int32
			doneCnt  atomic.Int64
		)
		p := NewInstanceProxy(InstanceOptions{
			Logger: slog.New(slog.DiscardHandler),
			Activity: activityFunc(func(context.Context, string, string) error {
				cur := inFlight.Add(1)
				for {
					prev := peak.Load()
					if cur <= prev || peak.CompareAndSwap(prev, cur) {
						break
					}
				}
				<-release
				inFlight.Add(-1)
				doneCnt.Add(1)
				return nil
			}),
		}).(*instanceProxy)

		totalSent := touchQueueLimit + touchMaxWorkers + 500
		for i := range totalSent {
			p.touch(Route{TenantID: "tnt_1", InstanceID: fmt.Sprintf("ins_%d", i)}, true)
		}

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && inFlight.Load() < touchMaxWorkers {
			time.Sleep(2 * time.Millisecond)
		}
		if got := peak.Load(); got > touchMaxWorkers {
			close(release)
			t.Fatalf("peak workers = %d, exceeds bound %d", got, touchMaxWorkers)
		}
		if got := inFlight.Load(); got != touchMaxWorkers {
			close(release)
			t.Fatalf("inFlight = %d, want %d while saturated", got, touchMaxWorkers)
		}

		close(release)
		waitTouchWorkersIdle(t, p)
		if got := peak.Load(); got > touchMaxWorkers {
			t.Fatalf("peak workers after drain = %d, exceeds bound %d", got, touchMaxWorkers)
		}
		if got := doneCnt.Load(); got == 0 || got > int64(totalSent) {
			t.Fatalf("unexpected completed touch count: %d", got)
		}
	})

	t.Run("zero_value_instance_proxy_touch_and_ws_do_not_panic", func(t *testing.T) {
		done := make(chan struct{}, 1)
		p := &instanceProxy{
			o: InstanceOptions{
				Activity: activityFunc(func(context.Context, string, string) error {
					done <- struct{}{}
					return nil
				}),
				MaxWebSockets: 2,
			},
		}
		p.touch(Route{TenantID: "tnt_1", InstanceID: "ins_zero"}, true)
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("zero-value proxy touch did not execute")
		}
		rel1, ok1 := p.acquireWebSocket("ins_zero")
		rel2, ok2 := p.acquireWebSocket("ins_zero")
		_, ok3 := p.acquireWebSocket("ins_zero")
		if !ok1 || !ok2 || ok3 {
			t.Fatalf("acquireWebSocket = (%v, %v, %v), want (true, true, false)", ok1, ok2, ok3)
		}
		rel1()
		rel2()
		waitTouchWorkersIdle(t, p)
	})
}

func TestAcquireWebSocketMaxLimitConcurrentWithTouchRace(t *testing.T) {
	const (
		maxWS  = 5
		active = 15000
	)
	baseNow := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	p := NewInstanceProxy(InstanceOptions{
		Logger:        slog.New(slog.DiscardHandler),
		Activity:      benchNoopActivity{},
		MaxWebSockets: maxWS,
		Now:           func() time.Time { return baseNow.Add(10 * time.Second) },
	}).(*instanceProxy)

	routes := make([]Route, active)
	for i := range active {
		routes[i] = Route{TenantID: "tnt_1", InstanceID: fmt.Sprintf("ins_%026d", i)}
	}
	benchSeedTouched(p, routes, func(int) time.Time { return baseNow })

	var (
		currentWS atomic.Int32
		peakWS    atomic.Int32
		acquired  atomic.Int64
		rejected  atomic.Int64
		wg        sync.WaitGroup
	)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				rel, ok := p.acquireWebSocket("ins_hot")
				if !ok {
					rejected.Add(1)
					continue
				}
				cur := currentWS.Add(1)
				for {
					prev := peakWS.Load()
					if cur <= prev || peakWS.CompareAndSwap(prev, cur) {
						break
					}
				}
				if cur > maxWS {
					t.Errorf("concurrent WebSockets = %d, exceeded MaxWebSockets=%d", cur, maxWS)
				}
				acquired.Add(1)
				time.Sleep(20 * time.Microsecond)
				currentWS.Add(-1)
				rel()
			}
		}()
	}
	for worker := range 10 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for iter := range 300 {
				idx := (id*997 + iter) % active
				p.touch(routes[idx], iter%3 == 0)
			}
		}(worker)
	}
	wg.Wait()
	waitTouchWorkersIdle(t, p)

	if acquired.Load() == 0 || rejected.Load() == 0 {
		t.Fatalf("expected both acquires and rejections under contention: acquired=%d rejected=%d", acquired.Load(), rejected.Load())
	}
	if peakWS.Load() > maxWS {
		t.Fatalf("peakWS = %d, want <= %d", peakWS.Load(), maxWS)
	}
	p.wsMu.Lock()
	remaining := len(p.ws)
	p.wsMu.Unlock()
	if remaining != 0 {
		t.Fatalf("leaked ws map entries = %d, want 0", remaining)
	}
}
