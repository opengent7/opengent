package tunnel

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/cache"
)

type serialOnlyNodeOwners struct {
	*cache.Memory
	rtt         time.Duration
	singleCalls atomic.Int64
	deleteCalls atomic.Int64
	inFlight    atomic.Int64
	maxInFlight atomic.Int64
	getCalls    atomic.Int64
	setCalls    atomic.Int64
	mu          sync.Mutex
	renewHits   map[string]int
}

func newSerialOnlyNodeOwners(rtt time.Duration) *serialOnlyNodeOwners {
	return &serialOnlyNodeOwners{
		Memory:    cache.NewMemory(),
		rtt:       rtt,
		renewHits: make(map[string]int),
	}
}

func (o *serialOnlyNodeOwners) Get(ctx context.Context, key string) (string, bool, error) {
	o.getCalls.Add(1)
	return o.Memory.Get(ctx, key)
}

func (o *serialOnlyNodeOwners) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	o.setCalls.Add(1)
	return o.Memory.Set(ctx, key, value, ttl)
}

func (o *serialOnlyNodeOwners) CompareAndDelete(ctx context.Context, key, value string) (bool, error) {
	o.deleteCalls.Add(1)
	return o.Memory.CompareAndDelete(ctx, key, value)
}

func (o *serialOnlyNodeOwners) CompareAndExpire(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	o.singleCalls.Add(1)
	cur := o.inFlight.Add(1)
	for {
		prev := o.maxInFlight.Load()
		if cur <= prev || o.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer o.inFlight.Add(-1)
	if o.rtt > 0 {
		timer := time.NewTimer(o.rtt)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return false, ctx.Err()
		}
	}
	ok, err := o.Memory.CompareAndExpire(ctx, key, value, ttl)
	if err == nil && ok {
		o.mu.Lock()
		o.renewHits[key]++
		o.mu.Unlock()
	}
	return ok, err
}

func (o *serialOnlyNodeOwners) minRenewals(keys []string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(keys) == 0 {
		return 0
	}
	m := o.renewHits[keys[0]]
	for _, k := range keys[1:] {
		if h := o.renewHits[k]; h < m {
			m = h
		}
	}
	return m
}

type nodeBatchOwners struct {
	*cache.Memory
	setCalls    atomic.Int64
	singleCalls atomic.Int64
	batchCalls  atomic.Int64
	deleteCalls atomic.Int64
	getCalls    atomic.Int64
	maxBatchLen atomic.Int64

	mu        sync.Mutex
	onBatch   func(ctx context.Context, keys []string, value string, ttl time.Duration) ([]bool, error, bool)
	renewHits map[string]int
}

func newNodeBatchOwners() *nodeBatchOwners {
	return &nodeBatchOwners{
		Memory:    cache.NewMemory(),
		renewHits: make(map[string]int),
	}
}

func (o *nodeBatchOwners) Get(ctx context.Context, key string) (string, bool, error) {
	o.getCalls.Add(1)
	return o.Memory.Get(ctx, key)
}

func (o *nodeBatchOwners) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	o.setCalls.Add(1)
	return o.Memory.Set(ctx, key, value, ttl)
}

func (o *nodeBatchOwners) CompareAndDelete(ctx context.Context, key, value string) (bool, error) {
	o.deleteCalls.Add(1)
	return o.Memory.CompareAndDelete(ctx, key, value)
}

func (o *nodeBatchOwners) CompareAndExpire(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	o.singleCalls.Add(1)
	return o.Memory.CompareAndExpire(ctx, key, value, ttl)
}

func (o *nodeBatchOwners) CompareAndExpireBatch(ctx context.Context, keys []string, value string, ttl time.Duration) ([]bool, error) {
	o.batchCalls.Add(1)
	n := int64(len(keys))
	for {
		prev := o.maxBatchLen.Load()
		if n <= prev || o.maxBatchLen.CompareAndSwap(prev, n) {
			break
		}
	}
	o.mu.Lock()
	hook := o.onBatch
	o.mu.Unlock()
	if hook != nil {
		res, err, handled := hook(ctx, keys, value, ttl)
		if handled {
			return res, err
		}
	}
	res := make([]bool, len(keys))
	for i, k := range keys {
		ok, err := o.Memory.CompareAndExpire(ctx, k, value, ttl)
		if err != nil {
			return nil, err
		}
		res[i] = ok
		if ok {
			o.mu.Lock()
			o.renewHits[k]++
			o.mu.Unlock()
		}
	}
	return res, nil
}

func (o *nodeBatchOwners) minRenewals(keys []string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(keys) == 0 {
		return 0
	}
	m := o.renewHits[keys[0]]
	for _, k := range keys[1:] {
		if h := o.renewHits[k]; h < m {
			m = h
		}
	}
	return m
}

func waitGoroutinesReturn(t *testing.T, base, slack int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= base+slack {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("goroutine leak: current=%d, baseline=%d (slack=%d)", runtime.NumGoroutine(), base, slack)
}

func TestHubNodeClaimBatchChunkingAndGoroutineBound(t *testing.T) {
	const total = 600
	owners := newNodeBatchOwners()
	h := NewHub(HubConfig{
		Logger:   quiet,
		Owners:   owners,
		Self:     "hub-node-batch",
		OwnerTTL: 120 * time.Millisecond,
	})

	runtime.GC()
	baseG := runtime.NumGoroutine()

	keys := make([]string, total)
	cancels := make([]context.CancelFunc, total)
	dones := make([]<-chan struct{}, total)
	for i := range total {
		nodeID := fmt.Sprintf("nod_batch_%04d", i)
		keys[i] = ownerKey(nodeID)
		ctx, cancel := context.WithCancel(context.Background())
		s := &session{nodeID: nodeID, done: make(chan struct{}), cancel: cancel}
		h.install(s)
		dones[i] = h.claimSession(ctx, s, quiet)
		cancels[i] = cancel
	}

	if got := owners.setCalls.Load(); got != total {
		t.Fatalf("initial synchronous Set calls = %d, want %d", got, total)
	}

	deadline := time.Now().Add(3 * time.Second)
	for owners.minRenewals(keys) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for 2 full renewal cycles; minRenewals=%d batchCalls=%d",
				owners.minRenewals(keys), owners.batchCalls.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}

	activeDelta := runtime.NumGoroutine() - baseG
	if activeDelta > 20 {
		t.Fatalf("steady-state goroutine delta = %d for %d nodes, want <= 20", activeDelta, total)
	}
	if got := owners.singleCalls.Load(); got != 0 {
		t.Fatalf("single CompareAndExpire calls = %d, want 0", got)
	}
	if got := owners.maxBatchLen.Load(); got != nodeWatchBatchChunkSize {
		t.Fatalf("maxBatchLen = %d, want %d", got, nodeWatchBatchChunkSize)
	}

	h.mu.Lock()
	for i := range total {
		delete(h.sessions, fmt.Sprintf("nod_batch_%04d", i))
	}
	h.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	for _, done := range dones {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for node claim teardown")
		}
	}

	if got := owners.deleteCalls.Load(); got != total {
		t.Fatalf("CompareAndDelete calls = %d, want %d", got, total)
	}
	waitGoroutinesReturn(t, baseG, 4)
}

func TestHubNodeClaimFallbackNonBatchOwnerStore(t *testing.T) {
	const total = 80
	owners := newSerialOnlyNodeOwners(2 * time.Millisecond)
	h := NewHub(HubConfig{
		Logger:   quiet,
		Owners:   owners,
		Self:     "hub-node-serial",
		OwnerTTL: 150 * time.Millisecond,
	})

	runtime.GC()
	baseG := runtime.NumGoroutine()

	keys := make([]string, total)
	cancels := make([]context.CancelFunc, total)
	dones := make([]<-chan struct{}, total)
	for i := range total {
		nodeID := fmt.Sprintf("nod_serial_%03d", i)
		keys[i] = ownerKey(nodeID)
		ctx, cancel := context.WithCancel(context.Background())
		s := &session{nodeID: nodeID, done: make(chan struct{}), cancel: cancel}
		h.install(s)
		dones[i] = h.claimSession(ctx, s, quiet)
		cancels[i] = cancel
	}

	deadline := time.Now().Add(3 * time.Second)
	for owners.minRenewals(keys) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for serial fallback renewals; min=%d calls=%d",
				owners.minRenewals(keys), owners.singleCalls.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if maxIn := owners.maxInFlight.Load(); maxIn > nodeWatchOwnerConcurrency {
		t.Fatalf("max concurrent CompareAndExpire = %d, want <= %d", maxIn, nodeWatchOwnerConcurrency)
	}

	h.mu.Lock()
	for i := range total {
		delete(h.sessions, fmt.Sprintf("nod_serial_%03d", i))
	}
	h.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	for _, done := range dones {
		<-done
	}
	if got := owners.deleteCalls.Load(); got != total {
		t.Fatalf("CompareAndDelete calls = %d, want %d", got, total)
	}
	waitGoroutinesReturn(t, baseG, 4)
}

func TestHubNodeClaimRecoveryWhenMissingAndRespectsForeignOwner(t *testing.T) {
	for _, batched := range []bool{true, false} {
		name := "serial_fallback"
		if batched {
			name = "batch_store"
		}
		t.Run(name, func(t *testing.T) {
			var owners OwnerStore
			if batched {
				owners = newNodeBatchOwners()
			} else {
				owners = newSerialOnlyNodeOwners(0)
			}
			h := NewHub(HubConfig{
				Logger:   quiet,
				Owners:   owners,
				Self:     "hub-a",
				OwnerTTL: 90 * time.Millisecond,
			})

			ctxA, cancelA := context.WithCancel(context.Background())
			sA := &session{nodeID: "nod_rec_a", done: make(chan struct{}), cancel: cancelA}
			h.install(sA)
			doneA := h.claimSession(ctxA, sA, quiet)

			ctxB, cancelB := context.WithCancel(context.Background())
			sB := &session{nodeID: "nod_rec_b", done: make(chan struct{}), cancel: cancelB}
			h.install(sB)
			doneB := h.claimSession(ctxB, sB, quiet)

			t.Cleanup(func() {
				h.mu.Lock()
				delete(h.sessions, "nod_rec_a")
				delete(h.sessions, "nod_rec_b")
				h.mu.Unlock()
				cancelA()
				cancelB()
				<-doneA
				<-doneB
			})

			if ok, err := owners.CompareAndDelete(context.Background(), ownerKey("nod_rec_a"), "hub-a"); err != nil || !ok {
				t.Fatalf("delete nod_rec_a key: ok=%v err=%v", ok, err)
			}
			if err := owners.Set(context.Background(), ownerKey("nod_rec_b"), "hub-other", time.Minute); err != nil {
				t.Fatalf("set foreign owner: %v", err)
			}

			waitOwner(t, owners, "nod_rec_a", "hub-a")
			time.Sleep(100 * time.Millisecond)
			gotB, foundB, err := owners.Get(context.Background(), ownerKey("nod_rec_b"))
			if err != nil || !foundB || gotB != "hub-other" {
				t.Fatalf("foreign owner overwritten: got=%q found=%v err=%v", gotB, foundB, err)
			}
		})
	}
}

func TestHubNodeClaimBatchErrorAndShortResultDoNotDisconnectNodes(t *testing.T) {
	owners := newNodeBatchOwners()
	var step atomic.Int32
	var okTicks atomic.Int32
	owners.onBatch = func(_ context.Context, _ []string, _ string, _ time.Duration) ([]bool, error, bool) {
		switch step.Add(1) {
		case 1:
			return nil, errors.New("transient redis error"), true
		case 2:
			return []bool{}, nil, true
		default:
			okTicks.Add(1)
			return nil, nil, false
		}
	}

	h := NewHub(HubConfig{
		Logger:   quiet,
		Owners:   owners,
		Self:     "hub-err",
		OwnerTTL: 60 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	s := &session{nodeID: "nod_err_1", done: make(chan struct{}), cancel: cancel}
	h.install(s)
	done := h.claimSession(ctx, s, quiet)
	t.Cleanup(func() {
		h.mu.Lock()
		delete(h.sessions, "nod_err_1")
		h.mu.Unlock()
		cancel()
		<-done
	})

	deadline := time.Now().Add(2 * time.Second)
	for okTicks.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for healthy batch ticks after errors; step=%d okTicks=%d", step.Load(), okTicks.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if ctx.Err() != nil {
		t.Fatalf("node session was unexpectedly canceled after batch error: %v", ctx.Err())
	}
}

func TestHubNodeClaimSingleDisconnectMidBatchDoesNotAbortChunk(t *testing.T) {
	const total = nodeWatchBatchChunkSize
	owners := newNodeBatchOwners()

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var pausedOnce atomic.Bool
	var batchCanceled atomic.Bool
	owners.onBatch = func(ctx context.Context, _ []string, _ string, _ time.Duration) ([]bool, error, bool) {
		if pausedOnce.CompareAndSwap(false, true) {
			select {
			case entered <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-ctx.Done():
				batchCanceled.Store(true)
				return nil, ctx.Err(), true
			}
		}
		return nil, nil, false
	}

	h := NewHub(HubConfig{
		Logger:   quiet,
		Owners:   owners,
		Self:     "hub-mid",
		OwnerTTL: 300 * time.Millisecond,
	})

	type rec struct {
		id     string
		cancel context.CancelFunc
		done   <-chan struct{}
	}
	recs := make([]rec, total)
	for i := range total {
		id := fmt.Sprintf("nod_mid_%03d", i)
		ctx, cancel := context.WithCancel(context.Background())
		s := &session{nodeID: id, done: make(chan struct{}), cancel: cancel}
		h.install(s)
		recs[i] = rec{id: id, cancel: cancel, done: h.claimSession(ctx, s, quiet)}
	}
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(func() {
		unblock()
		h.mu.Lock()
		for _, r := range recs {
			delete(h.sessions, r.id)
		}
		h.mu.Unlock()
		for _, r := range recs {
			r.cancel()
		}
		for _, r := range recs {
			<-r.done
		}
	})

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("batch did not enter in-flight state")
	}

	const victim = 42
	h.mu.Lock()
	delete(h.sessions, recs[victim].id)
	h.mu.Unlock()
	recs[victim].cancel()

	select {
	case <-recs[victim].done:
		t.Fatal("victim done closed before in-flight batch finished")
	case <-time.After(60 * time.Millisecond):
	}
	if batchCanceled.Load() {
		t.Fatal("single node disconnect canceled shared batch RPC")
	}

	unblock()
	select {
	case <-recs[victim].done:
	case <-time.After(2 * time.Second):
		t.Fatal("victim done hung after batch unblocked")
	}
	if _, found, err := owners.Get(context.Background(), ownerKey(recs[victim].id)); err != nil || found {
		t.Fatalf("victim owner key still present after disconnect: found=%v err=%v", found, err)
	}
	if got, found, err := owners.Get(context.Background(), ownerKey(recs[0].id)); err != nil || !found || got != "hub-mid" {
		t.Fatalf("healthy peer owner key damaged: got=%q found=%v err=%v", got, found, err)
	}
}

func TestHubNodeClaimSessionReplacementAndLastDisconnectAndCanceledCtx(t *testing.T) {
	t.Run("session_replacement_preserves_owner_key", func(t *testing.T) {
		owners := newNodeBatchOwners()
		h := NewHub(HubConfig{
			Logger:   quiet,
			Owners:   owners,
			Self:     "hub-rep",
			OwnerTTL: 90 * time.Millisecond,
		})
		ctx1, cancel1 := context.WithCancel(context.Background())
		s1 := &session{nodeID: "nod_rep_1", done: make(chan struct{}), cancel: cancel1}
		h.install(s1)
		done1 := h.claimSession(ctx1, s1, quiet)

		ctx2, cancel2 := context.WithCancel(context.Background())
		s2 := &session{nodeID: "nod_rep_1", done: make(chan struct{}), cancel: cancel2}
		h.install(s2)
		done2 := h.claimSession(ctx2, s2, quiet)

		select {
		case <-done1:
		case <-time.After(2 * time.Second):
			t.Fatal("replaced session claim did not finish")
		}
		if got := owners.deleteCalls.Load(); got != 0 {
			t.Fatalf("replaced session called CompareAndDelete %d times, want 0", got)
		}
		if got, found, err := owners.Get(context.Background(), ownerKey("nod_rep_1")); err != nil || !found || got != "hub-rep" {
			t.Fatalf("owner after replacement: got=%q found=%v err=%v", got, found, err)
		}

		h.mu.Lock()
		delete(h.sessions, "nod_rep_1")
		h.mu.Unlock()
		cancel2()
		<-done2
		if got := owners.deleteCalls.Load(); got != 1 {
			t.Fatalf("final disconnect CompareAndDelete calls = %d, want 1", got)
		}
	})

	t.Run("last_disconnect_cancels_in_flight_batch_and_leaks_zero_goroutines", func(t *testing.T) {
		owners := newNodeBatchOwners()
		entered := make(chan struct{}, 1)
		canceled := make(chan struct{}, 1)
		owners.onBatch = func(ctx context.Context, _ []string, _ string, _ time.Duration) ([]bool, error, bool) {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-ctx.Done()
			select {
			case canceled <- struct{}{}:
			default:
			}
			return nil, ctx.Err(), true
		}
		h := NewHub(HubConfig{
			Logger:   quiet,
			Owners:   owners,
			Self:     "hub-last",
			OwnerTTL: 60 * time.Millisecond,
		})
		runtime.GC()
		baseG := runtime.NumGoroutine()

		ctx, cancel := context.WithCancel(context.Background())
		s := &session{nodeID: "nod_last_1", done: make(chan struct{}), cancel: cancel}
		h.install(s)
		done := h.claimSession(ctx, s, quiet)

		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("last node did not enter batch")
		}

		h.mu.Lock()
		delete(h.sessions, "nod_last_1")
		h.mu.Unlock()
		cancel()

		select {
		case <-canceled:
		case <-time.After(2 * time.Second):
			t.Fatal("last node disconnect did not cancel in-flight batch")
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("last node done did not close")
		}
		if got := owners.deleteCalls.Load(); got != 1 {
			t.Fatalf("CompareAndDelete calls = %d, want 1", got)
		}
		waitGoroutinesReturn(t, baseG, 4)
	})

	t.Run("already_canceled_context_and_concurrent_churn", func(t *testing.T) {
		owners := newNodeBatchOwners()
		h := NewHub(HubConfig{
			Logger:   quiet,
			Owners:   owners,
			Self:     "hub-churn",
			OwnerTTL: 60 * time.Millisecond,
		})
		runtime.GC()
		baseG := runtime.NumGoroutine()

		cctx, ccancel := context.WithCancel(context.Background())
		ccancel()
		cdone := h.claim(cctx, "nod_pre_canceled", quiet)
		select {
		case <-cdone:
		case <-time.After(time.Second):
			t.Fatal("already-canceled claim must return closed done channel")
		}

		var wg sync.WaitGroup
		for i := range 32 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				nodeID := fmt.Sprintf("nod_churn_%02d", idx)
				for range 5 {
					ctx, cancel := context.WithCancel(context.Background())
					s := &session{nodeID: nodeID, done: make(chan struct{}), cancel: cancel}
					h.install(s)
					done := h.claimSession(ctx, s, quiet)
					time.Sleep(15 * time.Millisecond)
					h.mu.Lock()
					if h.sessions[nodeID] == s {
						delete(h.sessions, nodeID)
					}
					h.mu.Unlock()
					cancel()
					<-done
				}
			}(i)
		}
		wg.Wait()
		waitGoroutinesReturn(t, baseG, 4)
	})
}
