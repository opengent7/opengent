package tunnel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/opengent7/opengent/server/internal/cache"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

type batchTestValidator struct {
	*instanceRecorder
	batchCalls   atomic.Int64
	singleCalls  atomic.Int64
	lastBatchLen atomic.Int64

	hookMu   sync.Mutex
	onBatch  func(ctx context.Context, checks []InstanceTunnelCheck) (map[InstanceTunnelCheck]bool, error, bool)
	failNext atomic.Bool
	seenIDs  map[string]int
}

func newBatchTestValidator(rec *instanceRecorder) *batchTestValidator {
	if rec == nil {
		rec = newInstanceRecorder()
	}
	return &batchTestValidator{
		instanceRecorder: rec,
		seenIDs:          make(map[string]int),
	}
}

func (v *batchTestValidator) ValidateInstanceTunnel(_ context.Context, id, serial string) error {
	v.singleCalls.Add(1)
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.serials[id] == "" || v.serials[id] != serial {
		return errors.New("serial mismatch")
	}
	return nil
}

func (v *batchTestValidator) ClaimInstanceTunnel(ctx context.Context, id, serial string, publish func() error) error {
	if err := v.ValidateInstanceTunnel(ctx, id, serial); err != nil {
		return err
	}
	return publish()
}

func (v *batchTestValidator) ValidateInstanceTunnels(ctx context.Context, checks []InstanceTunnelCheck) (map[InstanceTunnelCheck]bool, error) {
	v.batchCalls.Add(1)
	v.lastBatchLen.Store(int64(len(checks)))
	v.hookMu.Lock()
	for _, c := range checks {
		v.seenIDs[c.ID]++
	}
	hook := v.onBatch
	v.hookMu.Unlock()

	if hook != nil {
		res, err, handled := hook(ctx, checks)
		if handled {
			return res, err
		}
	}
	if v.failNext.Load() {
		return nil, errors.New("batch db failure")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	res := make(map[InstanceTunnelCheck]bool, len(checks))
	for _, c := range checks {
		res[c] = c.Serial != "" && v.serials[c.ID] == c.Serial
	}
	return res, nil
}

func newTestWatchedSession(t *testing.T, h *Hub, id, serial string, expiresAt time.Time) (*session, context.Context, context.CancelFunc, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	s := &session{
		nodeID:        id,
		certSerial:    serial,
		certExpiresAt: expiresAt,
		gen:           "1",
		instance:      true,
		send:          make(chan queuedControl, 1),
		done:          make(chan struct{}),
		cancel:        cancel,
	}
	context.AfterFunc(ctx, func() { close(s.done) })
	h.install(s)
	ownerDone := h.watchInstance(ctx, s)
	return s, ctx, cancel, ownerDone
}

func TestHubBatchWatchFiftySessionsSingleBatchAndSelectiveRevocation(t *testing.T) {
	v := newBatchTestValidator(nil)
	h := NewHub(HubConfig{
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Instances: v,
		OwnerTTL:  90 * time.Millisecond,
	})

	const n = 50
	type sessRec struct {
		id        string
		ctx       context.Context
		cancel    context.CancelFunc
		ownerDone <-chan struct{}
	}
	recs := make([]sessRec, n)
	for i := range n {
		id := fmt.Sprintf("ins_batch_%02d", i)
		ser := fmt.Sprintf("ser_%02d", i)
		v.mu.Lock()
		v.serials[id] = ser
		v.mu.Unlock()
		_, ctx, cancel, done := newTestWatchedSession(t, h, id, ser, time.Now().Add(time.Hour))
		recs[i] = sessRec{id: id, ctx: ctx, cancel: cancel, ownerDone: done}
	}
	t.Cleanup(func() {
		for _, r := range recs {
			r.cancel()
			<-r.ownerDone
		}
	})

	deadline := time.Now().Add(2 * time.Second)
	for v.batchCalls.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("expected >= 2 batch ticks, got %d", v.batchCalls.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := v.singleCalls.Load(); got != 0 {
		t.Fatalf("ValidateInstanceTunnel called %d times, want 0", got)
	}
	if got := v.lastBatchLen.Load(); got != n {
		t.Fatalf("batch size = %d, want %d", got, n)
	}

	revokedIdx := 17
	v.mu.Lock()
	delete(v.serials, recs[revokedIdx].id)
	v.mu.Unlock()

	select {
	case <-recs[revokedIdx].ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("revoked session was not canceled within 2s SLA")
	}
	select {
	case <-recs[revokedIdx].ownerDone:
	case <-time.After(time.Second):
		t.Fatal("revoked session ownerDone did not close")
	}

	before := v.batchCalls.Load()
	deadline = time.Now().Add(2 * time.Second)
	for v.batchCalls.Load() < before+2 {
		if time.Now().After(deadline) {
			t.Fatal("subsequent ticks did not run")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for i, r := range recs {
		if i == revokedIdx {
			continue
		}
		if r.ctx.Err() != nil {
			t.Fatalf("healthy session %d (%s) was unexpectedly canceled", i, r.id)
		}
	}
}

func TestHubBatchWatchReplacementSessionFencing(t *testing.T) {
	id := "ins_replace_1"
	v := newBatchTestValidator(nil)
	v.serials[id] = "serial-1"

	inFlight := make(chan struct{}, 1)
	release := make(chan struct{})
	var pausedOnce atomic.Bool

	v.hookMu.Lock()
	v.onBatch = func(ctx context.Context, checks []InstanceTunnelCheck) (map[InstanceTunnelCheck]bool, error, bool) {
		for _, c := range checks {
			if c.ID == id && c.Serial == "serial-1" && pausedOnce.CompareAndSwap(false, true) {
				select {
				case inFlight <- struct{}{}:
				default:
				}
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err(), true
				}
				return map[InstanceTunnelCheck]bool{c: false}, nil, true
			}
		}
		return nil, nil, false
	}
	v.hookMu.Unlock()

	h := NewHub(HubConfig{
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Instances: v,
		OwnerTTL:  60 * time.Millisecond,
	})

	_, ctx1, cancel1, done1 := newTestWatchedSession(t, h, id, "serial-1", time.Now().Add(time.Hour))
	defer func() {
		cancel1()
		<-done1
	}()

	select {
	case <-inFlight:
	case <-time.After(2 * time.Second):
		t.Fatal("s1 batch check did not start")
	}

	v.mu.Lock()
	v.serials[id] = "serial-2"
	v.mu.Unlock()
	s2, ctx2, cancel2, done2 := newTestWatchedSession(t, h, id, "serial-2", time.Now().Add(time.Hour))
	defer func() {
		cancel2()
		<-done2
	}()

	close(release)

	select {
	case <-ctx1.Done():
	case <-time.After(time.Second):
		t.Fatal("s1 was not canceled on replacement")
	}
	select {
	case <-done1:
	case <-time.After(time.Second):
		t.Fatal("s1 ownerDone did not close after batch release")
	}

	before := v.batchCalls.Load()
	deadline := time.Now().Add(2 * time.Second)
	for v.batchCalls.Load() < before+2 {
		if time.Now().After(deadline) {
			t.Fatal("s2 ticks did not run")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if ctx2.Err() != nil {
		t.Fatal("stale invalidation of s1 canceled replacement session s2")
	}
	h.mu.RLock()
	cur := h.sessions[id]
	h.mu.RUnlock()
	if cur != s2 {
		t.Fatal("h.sessions[id] is no longer s2")
	}
}

func TestHubBatchWatchRenewalInFlightProtection(t *testing.T) {
	id := "ins_renew_1"
	v := newBatchTestValidator(nil)
	v.serials[id] = "serial-old"

	inFlight := make(chan struct{}, 1)
	release := make(chan struct{})
	var pausedOnce atomic.Bool
	var sawNewSerial atomic.Bool

	v.hookMu.Lock()
	v.onBatch = func(ctx context.Context, checks []InstanceTunnelCheck) (map[InstanceTunnelCheck]bool, error, bool) {
		for _, c := range checks {
			if c.ID == id && c.Serial == "serial-old" && pausedOnce.CompareAndSwap(false, true) {
				select {
				case inFlight <- struct{}{}:
				default:
				}
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err(), true
				}
				return map[InstanceTunnelCheck]bool{c: false}, nil, true
			}
			if c.ID == id && c.Serial == "serial-new" {
				sawNewSerial.Store(true)
			}
		}
		return nil, nil, false
	}
	v.hookMu.Unlock()

	h := NewHub(HubConfig{
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Instances: v,
		OwnerTTL:  60 * time.Millisecond,
	})

	s, ctx, cancel, done := newTestWatchedSession(t, h, id, "serial-old", time.Now().Add(time.Hour))
	defer func() {
		cancel()
		<-done
	}()

	select {
	case <-inFlight:
	case <-time.After(2 * time.Second):
		t.Fatal("initial batch check did not start")
	}

	newSerial := "serial-new"
	v.mu.Lock()
	v.serials[id] = newSerial
	v.mu.Unlock()
	if !s.setReplacement(newSerial) {
		t.Fatal("setReplacement returned false unexpectedly")
	}

	close(release)

	deadline := time.Now().Add(2 * time.Second)
	for !sawNewSerial.Load() {
		if time.Now().After(deadline) {
			t.Fatal("watcher did not validate replacement serial on subsequent tick")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if ctx.Err() != nil {
		t.Fatal("session was prematurely canceled during in-flight certificate renewal")
	}

	v.mu.Lock()
	v.serials[id] = "serial-revoked"
	v.mu.Unlock()

	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("session was not canceled when replacement serial was revoked")
	}
}

func TestHubBatchWatchLocalCertExpiryFastFail(t *testing.T) {
	v := newBatchTestValidator(nil)
	v.serials["ins_expired"] = "ser-exp"
	v.serials["ins_valid"] = "ser-ok"

	h := NewHub(HubConfig{
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Instances: v,
		OwnerTTL:  60 * time.Millisecond,
	})

	_, expCtx, expCancel, expDone := newTestWatchedSession(t, h, "ins_expired", "ser-exp", time.Now().Add(-time.Second))
	defer func() {
		expCancel()
		<-expDone
	}()
	_, okCtx, okCancel, okDone := newTestWatchedSession(t, h, "ins_valid", "ser-ok", time.Now().Add(time.Hour))
	defer func() {
		okCancel()
		<-okDone
	}()

	select {
	case <-expCtx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("expired session was not canceled")
	}
	select {
	case <-expDone:
	case <-time.After(time.Second):
		t.Fatal("expired session ownerDone did not close")
	}
	if okCtx.Err() != nil {
		t.Fatal("valid session was canceled")
	}
	v.hookMu.Lock()
	seenExpired := v.seenIDs["ins_expired"]
	v.hookMu.Unlock()
	if seenExpired != 0 {
		t.Fatalf("expired session triggered %d DB batch checks, want 0", seenExpired)
	}
}

func TestHubBatchWatchDBErrorFailsClosedPerChunk(t *testing.T) {
	v := newBatchTestValidator(nil)
	const total = 260

	var failChunk atomic.Bool
	failedChunkIDs := make(map[string]bool)
	var chunkMu sync.Mutex

	v.hookMu.Lock()
	v.onBatch = func(_ context.Context, checks []InstanceTunnelCheck) (map[InstanceTunnelCheck]bool, error, bool) {
		if failChunk.Load() && len(checks) == total-instanceWatchBatchChunkSize {
			chunkMu.Lock()
			for _, c := range checks {
				failedChunkIDs[c.ID] = true
			}
			chunkMu.Unlock()
			return nil, errors.New("chunk db error"), true
		}
		return nil, nil, false
	}
	v.hookMu.Unlock()

	h := NewHub(HubConfig{
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Instances: v,
		OwnerTTL:  90 * time.Millisecond,
	})

	type rec struct {
		id     string
		ctx    context.Context
		cancel context.CancelFunc
		done   <-chan struct{}
	}
	recs := make([]rec, total)
	for i := range total {
		id := fmt.Sprintf("ins_chunk_%03d", i)
		ser := fmt.Sprintf("ser_%03d", i)
		v.mu.Lock()
		v.serials[id] = ser
		v.mu.Unlock()
		_, ctx, cancel, done := newTestWatchedSession(t, h, id, ser, time.Now().Add(time.Hour))
		recs[i] = rec{id: id, ctx: ctx, cancel: cancel, done: done}
	}
	t.Cleanup(func() {
		for _, r := range recs {
			r.cancel()
			<-r.done
		}
	})

	deadline := time.Now().Add(2 * time.Second)
	for v.batchCalls.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("expected 2 initial chunk calls, got %d", v.batchCalls.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}

	failChunk.Store(true)

	deadline = time.Now().Add(2 * time.Second)
	for {
		chunkMu.Lock()
		nFailed := len(failedChunkIDs)
		chunkMu.Unlock()
		if nFailed == total-instanceWatchBatchChunkSize {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("failed chunk did not execute, recorded=%d", nFailed)
		}
		time.Sleep(10 * time.Millisecond)
	}

	chunkMu.Lock()
	snapshot := make(map[string]bool, len(failedChunkIDs))
	for k, val := range failedChunkIDs {
		snapshot[k] = val
	}
	chunkMu.Unlock()

	for _, r := range recs {
		if snapshot[r.id] {
			select {
			case <-r.ctx.Done():
			case <-time.After(2 * time.Second):
				t.Fatalf("session %s in failed chunk did not fail closed", r.id)
			}
		} else if r.ctx.Err() != nil {
			t.Fatalf("session %s in healthy chunk was unexpectedly canceled", r.id)
		}
	}
}

type selectiveOwners struct {
	*cache.Memory
	mu        sync.Mutex
	blockKey  string
	blockedCh chan struct{}
	releaseCh chan struct{}
	failKey   string
	renewHits map[string]int
}

func (o *selectiveOwners) CompareAndExpire(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	o.mu.Lock()
	blockKey := o.blockKey
	blockedCh := o.blockedCh
	releaseCh := o.releaseCh
	failKey := o.failKey
	if o.renewHits == nil {
		o.renewHits = make(map[string]int)
	}
	o.renewHits[key]++
	o.mu.Unlock()

	if key == blockKey {
		select {
		case blockedCh <- struct{}{}:
		default:
		}
		select {
		case <-releaseCh:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	if key == failKey {
		return false, errors.New("redis owner check failed")
	}
	return o.Memory.CompareAndExpire(ctx, key, value, ttl)
}

func (o *selectiveOwners) hits(key string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.renewHits[key]
}

func TestHubBatchWatchSlowAndFailingRedisIsolation(t *testing.T) {
	t.Run("slow_redis_does_not_block_other_sessions", func(t *testing.T) {
		v := newBatchTestValidator(nil)
		idA, idB := "ins_slow_a", "ins_fast_b"
		v.serials[idA] = "ser-a"
		v.serials[idB] = "ser-b"

		owners := &selectiveOwners{
			Memory:    cache.NewMemory(),
			blockKey:  ownerKey(idA),
			blockedCh: make(chan struct{}, 1),
			releaseCh: make(chan struct{}),
		}
		defer close(owners.releaseCh)

		if err := owners.Set(t.Context(), ownerKey(idA), "hub-1", time.Minute); err != nil {
			t.Fatal(err)
		}
		if err := owners.Set(t.Context(), ownerKey(idB), "hub-1", time.Minute); err != nil {
			t.Fatal(err)
		}

		h := NewHub(HubConfig{
			Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
			Instances: v,
			Owners:    owners,
			Self:      "hub-1",
			OwnerTTL:  60 * time.Millisecond,
		})

		_, ctxA, cancelA, doneA := newTestWatchedSession(t, h, idA, "ser-a", time.Now().Add(time.Hour))
		defer func() {
			cancelA()
			<-doneA
		}()
		_, ctxB, cancelB, doneB := newTestWatchedSession(t, h, idB, "ser-b", time.Now().Add(time.Hour))
		defer func() {
			cancelB()
			<-doneB
		}()

		select {
		case <-owners.blockedCh:
		case <-time.After(2 * time.Second):
			t.Fatal("session A did not enter blocked CompareAndExpire")
		}

		deadline := time.Now().Add(2 * time.Second)
		for owners.hits(ownerKey(idB)) < 3 {
			if time.Now().After(deadline) {
				t.Fatalf("session B Redis renewals = %d, want >= 3 while session A is blocked", owners.hits(ownerKey(idB)))
			}
			time.Sleep(10 * time.Millisecond)
		}

		v.mu.Lock()
		delete(v.serials, idB)
		v.mu.Unlock()
		select {
		case <-ctxB.Done():
		case <-time.After(500 * time.Millisecond):
			t.Fatal("slow Redis for session A blocked DB revocation of session B")
		}
		if ctxA.Err() != nil {
			t.Fatal("session A should still be alive while blocked within 2s timeout")
		}
	})

	t.Run("redis_failure_isolates_to_failed_session_end_to_end", func(t *testing.T) {
		p := startPlatform(t)
		idA, idB := ids.New(ids.Instance), ids.New(ids.Instance)
		owners := &selectiveOwners{Memory: cache.NewMemory()}
		r := p.startReplica(owners)
		v := newBatchTestValidator(p.instances)
		r.hub.cfg.Instances = v

		eA := p.enrollInstance(t, idA)
		eB := p.enrollInstance(t, idB)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		_, ctlA := connectTunnel(ctx, t, r.hubAddr, eA)
		_, _ = connectTunnel(ctx, t, r.hubAddr, eB)

		owners.mu.Lock()
		owners.failKey = ownerKey(idA)
		owners.mu.Unlock()

		if _, err := ctlA.Recv(); status.Code(err) != codes.Aborted {
			t.Fatalf("session A after owner store failure: %v, want Aborted", err)
		}
		if _, err := r.hub.OpenStream(ctx, idA, idA, 7443); !errors.Is(err, ErrNodeOffline) {
			t.Fatalf("stream after owner loss: %v, want ErrNodeOffline", err)
		}
		if !r.hub.Connected(idB) {
			t.Fatal("healthy session B was closed when only session A failed owner check")
		}
	})
}

func TestHubBatchWatchTeardownSyncAndZeroGoroutineLeak(t *testing.T) {
	t.Run("waits_for_inflight_batch_before_ownerDone", func(t *testing.T) {
		id1, id2 := "ins_sync_1", "ins_sync_2"
		v := newBatchTestValidator(nil)
		v.serials[id1] = "ser-1"
		v.serials[id2] = "ser-2"

		inFlight := make(chan struct{}, 1)
		release := make(chan struct{})
		var pausedOnce atomic.Bool
		v.hookMu.Lock()
		v.onBatch = func(ctx context.Context, _ []InstanceTunnelCheck) (map[InstanceTunnelCheck]bool, error, bool) {
			if pausedOnce.CompareAndSwap(false, true) {
				select {
				case inFlight <- struct{}{}:
				default:
				}
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err(), true
				}
			}
			return nil, nil, false
		}
		v.hookMu.Unlock()

		h := NewHub(HubConfig{
			Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
			Instances: v,
			OwnerTTL:  60 * time.Millisecond,
		})

		_, _, cancel1, done1 := newTestWatchedSession(t, h, id1, "ser-1", time.Now().Add(time.Hour))
		_, _, cancel2, done2 := newTestWatchedSession(t, h, id2, "ser-2", time.Now().Add(time.Hour))
		defer func() {
			cancel2()
			<-done2
		}()

		select {
		case <-inFlight:
		case <-time.After(2 * time.Second):
			t.Fatal("batch did not enter in-flight state")
		}

		cancel1()
		select {
		case <-done1:
			t.Fatal("ownerDone closed while in-flight DB batch still referenced session 1")
		case <-time.After(60 * time.Millisecond):
		}

		close(release)
		select {
		case <-done1:
		case <-time.After(time.Second):
			t.Fatal("ownerDone did not close after in-flight batch finished")
		}
	})

	t.Run("waits_for_inflight_redis_and_stops_watcher_without_leak", func(t *testing.T) {
		v := newBatchTestValidator(nil)
		id := "ins_leak_1"
		v.serials[id] = "ser-1"

		entered := make(chan struct{}, 1)
		redisCtxCanceled := make(chan struct{}, 1)
		allowReturn := make(chan struct{})
		owners := &teardownTrackingOwners{
			Memory:      cache.NewMemory(),
			entered:     entered,
			canceled:    redisCtxCanceled,
			allowReturn: allowReturn,
		}
		if err := owners.Set(t.Context(), ownerKey(id), "hub-1", time.Minute); err != nil {
			t.Fatal(err)
		}

		h := NewHub(HubConfig{
			Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
			Instances: v,
			Owners:    owners,
			Self:      "hub-1",
			OwnerTTL:  60 * time.Millisecond,
		})

		runtime.GC()
		baseline := runtime.NumGoroutine()

		_, _, cancel, done := newTestWatchedSession(t, h, id, "ser-1", time.Now().Add(time.Hour))

		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("Redis CompareAndExpire did not start")
		}

		cancel()
		select {
		case <-redisCtxCanceled:
		case <-time.After(time.Second):
			t.Fatal("in-flight Redis check ctx was not canceled on session cancel")
		}
		select {
		case <-done:
			t.Fatal("ownerDone closed before in-flight Redis check returned")
		case <-time.After(50 * time.Millisecond):
		}

		close(allowReturn)
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("ownerDone did not close after Redis check returned")
		}

		h.watcher.mu.Lock()
		remaining := len(h.watcher.watched)
		hasStop := h.watcher.stopCancel != nil
		hasDone := h.watcher.watcherDone != nil
		h.watcher.mu.Unlock()
		if remaining != 0 || hasStop || hasDone {
			t.Fatalf("watcher not cleanly stopped: remaining=%d hasStop=%v hasDone=%v", remaining, hasStop, hasDone)
		}

		deadline := time.Now().Add(time.Second)
		for runtime.NumGoroutine() > baseline+2 {
			if time.Now().After(deadline) {
				t.Fatalf("goroutine leak detected: baseline=%d current=%d", baseline, runtime.NumGoroutine())
			}
			runtime.Gosched()
			time.Sleep(10 * time.Millisecond)
		}

		beforeCalls := v.batchCalls.Load()
		_, _, cancel2, done2 := newTestWatchedSession(t, h, id, "ser-1", time.Now().Add(time.Hour))
		defer func() {
			cancel2()
			<-done2
		}()
		deadline = time.Now().Add(2 * time.Second)
		for v.batchCalls.Load() <= beforeCalls {
			if time.Now().After(deadline) {
				t.Fatal("watcher did not restart after re-registration")
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
}

type teardownTrackingOwners struct {
	*cache.Memory
	entered     chan struct{}
	canceled    chan struct{}
	allowReturn chan struct{}
	once        sync.Once
}

func (o *teardownTrackingOwners) CompareAndExpire(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	intercept := false
	o.once.Do(func() { intercept = true })
	if intercept {
		select {
		case o.entered <- struct{}{}:
		default:
		}
		<-ctx.Done()
		select {
		case o.canceled <- struct{}{}:
		default:
		}
		<-o.allowReturn
		return false, ctx.Err()
	}
	return o.Memory.CompareAndExpire(ctx, key, value, ttl)
}

func TestHubBatchWatchSmallOwnerTTLCadence(t *testing.T) {
	v := newBatchTestValidator(nil)
	id := "ins_fast_ttl"
	v.serials[id] = "ser-1"

	h := NewHub(HubConfig{
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Instances: v,
		OwnerTTL:  30 * time.Millisecond,
	})

	_, ctx, cancel, done := newTestWatchedSession(t, h, id, "ser-1", time.Now().Add(time.Hour))
	defer func() {
		cancel()
		<-done
	}()

	start := time.Now()
	v.mu.Lock()
	delete(v.serials, id)
	v.mu.Unlock()

	select {
	case <-ctx.Done():
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("small OwnerTTL (30ms) revocation took > 500ms")
	}
	if elapsed := time.Since(start); elapsed >= 500*time.Millisecond {
		t.Fatalf("elapsed = %v, expected well below 500ms", elapsed)
	}
}

func TestHubWatchFallbackNonBatchValidator(t *testing.T) {
	rec := newInstanceRecorder()
	id := "ins_fallback"
	rec.serials[id] = "ser-1"
	v := &countingSessionValidator{instanceRecorder: rec}

	h := NewHub(HubConfig{
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Instances: v,
		OwnerTTL:  60 * time.Millisecond,
	})

	_, ctx, cancel, done := newTestWatchedSession(t, h, id, "ser-1", time.Now().Add(time.Hour))
	defer func() {
		cancel()
		<-done
	}()

	deadline := time.Now().Add(2 * time.Second)
	for v.validateCalls.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("fallback validator calls = %d, want >= 2", v.validateCalls.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}

	v.mu.Lock()
	delete(v.serials, id)
	v.mu.Unlock()

	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("fallback non-batch validator did not cancel revoked session")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("fallback watcher ownerDone did not close")
	}
}

type postIdleBlockingOwners struct {
	*cache.Memory
	mu                  sync.Mutex
	blockEnabled        atomic.Bool
	firstBlocked        bool
	blockedKey          string
	firstEntered        chan struct{}
	releaseFirst        chan struct{}
	completedHits       map[string]int
	concurrentCompleted map[string]bool
	activeCalls         atomic.Int64
}

func (o *postIdleBlockingOwners) CompareAndExpire(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	o.activeCalls.Add(1)
	defer o.activeCalls.Add(-1)

	inPostIdle := o.blockEnabled.Load()
	isFirst := false
	if inPostIdle {
		o.mu.Lock()
		if !o.firstBlocked {
			o.firstBlocked = true
			o.blockedKey = key
			isFirst = true
			close(o.firstEntered)
		}
		o.mu.Unlock()
	}
	if isFirst {
		select {
		case <-o.releaseFirst:
		case <-ctx.Done():
			return false, ctx.Err()
		}
		return o.Memory.CompareAndExpire(ctx, key, value, ttl)
	}

	ok, err := o.Memory.CompareAndExpire(ctx, key, value, ttl)
	if err == nil && ok {
		o.mu.Lock()
		if o.completedHits == nil {
			o.completedHits = make(map[string]int)
		}
		o.completedHits[key]++
		if inPostIdle && o.firstBlocked && key != o.blockedKey {
			select {
			case <-o.releaseFirst:
			default:
				if o.concurrentCompleted == nil {
					o.concurrentCompleted = make(map[string]bool)
				}
				o.concurrentCompleted[key] = true
			}
		}
		o.mu.Unlock()
	}
	return ok, err
}

func (o *postIdleBlockingOwners) completed(key string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.completedHits[key]
}

func (o *postIdleBlockingOwners) concurrentCount() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.concurrentCompleted)
}

func TestHubBatchWatchRedisPoolParallelWakeupAfterIdle(t *testing.T) {
	v := newBatchTestValidator(nil)
	const n = 5
	idsList := make([]string, n)
	for i := range n {
		id := fmt.Sprintf("ins_idle_wake_%d", i)
		idsList[i] = id
		v.serials[id] = fmt.Sprintf("ser_%d", i)
	}

	owners := &postIdleBlockingOwners{
		Memory:       cache.NewMemory(),
		firstEntered: make(chan struct{}),
		releaseFirst: make(chan struct{}),
	}
	defer close(owners.releaseFirst)

	for _, id := range idsList {
		if err := owners.Set(t.Context(), ownerKey(id), "hub-1", time.Minute); err != nil {
			t.Fatal(err)
		}
	}

	h := NewHub(HubConfig{
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Instances: v,
		Owners:    owners,
		Self:      "hub-1",
		OwnerTTL:  180 * time.Millisecond,
	})

	type rec struct {
		cancel context.CancelFunc
		done   <-chan struct{}
	}
	recs := make([]rec, n)
	for i, id := range idsList {
		_, _, cancel, done := newTestWatchedSession(t, h, id, v.serials[id], time.Now().Add(time.Hour))
		recs[i] = rec{cancel: cancel, done: done}
	}
	t.Cleanup(func() {
		for _, r := range recs {
			r.cancel()
			<-r.done
		}
	})

	deadline := time.Now().Add(2 * time.Second)
	for {
		allDone := true
		for _, id := range idsList {
			if owners.completed(ownerKey(id)) < 1 {
				allDone = false
				break
			}
		}
		if allDone && owners.activeCalls.Load() == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("initial tick did not complete for all sessions")
		}
		time.Sleep(5 * time.Millisecond)
	}

	owners.blockEnabled.Store(true)

	select {
	case <-owners.firstEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("no session entered blocked CompareAndExpire after idle")
	}

	deadline = time.Now().Add(500 * time.Millisecond)
	for owners.concurrentCount() < n-1 {
		if time.Now().After(deadline) {
			t.Fatalf("only %d/%d remaining sessions completed while first session stayed blocked after idle",
				owners.concurrentCount(), n-1)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := owners.concurrentCount(); got != n-1 {
		t.Fatalf("concurrentCompleted = %d, want %d", got, n-1)
	}
}

func TestHubBatchWatchSerialFencingAtomicWithReplacement(t *testing.T) {
	const iterations = 500
	for i := range iterations {
		var canceled atomic.Bool
		var failed atomic.Bool
		s := &session{
			nodeID:     fmt.Sprintf("ins_race_%d", i),
			certSerial: "serial-old",
			instance:   true,
			done:       make(chan struct{}),
			cancel: func() {
				canceled.Store(true)
			},
		}

		start := make(chan struct{})
		var (
			replaced  bool
			didCancel bool
			wg        sync.WaitGroup
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			replaced = s.setReplacement("serial-new")
		}()
		go func() {
			defer wg.Done()
			<-start
			didCancel = s.cancelIfSerial("serial-old", func() { failed.Store(true) })
		}()
		close(start)
		wg.Wait()

		if replaced == didCancel {
			t.Fatalf("iteration %d: expected exactly one winner, got replaced=%v didCancel=%v", i, replaced, didCancel)
		}
		if replaced {
			if canceled.Load() || failed.Load() {
				t.Fatalf("iteration %d: replacement won but session was canceled (canceled=%v failed=%v)", i, canceled.Load(), failed.Load())
			}
			if got := effectiveSessionSerial(s); got != "serial-new" {
				t.Fatalf("iteration %d: effective serial = %q, want serial-new", i, got)
			}
			if s.cancelIfSerial("serial-old", func() { failed.Store(true) }) {
				t.Fatalf("iteration %d: stale old-serial invalidation succeeded after replacement", i)
			}
			if canceled.Load() {
				t.Fatalf("iteration %d: stale old-serial invalidation canceled renewed session", i)
			}
			if !s.cancelIfSerial("serial-new", func() { failed.Store(true) }) || !canceled.Load() {
				t.Fatalf("iteration %d: new-serial invalidation failed to cancel session", i)
			}
		} else {
			if !canceled.Load() || !failed.Load() {
				t.Fatalf("iteration %d: cancelIfSerial won without canceling (canceled=%v failed=%v)", i, canceled.Load(), failed.Load())
			}
			if s.replacement.Load() != nil {
				t.Fatalf("iteration %d: replacement was stored after cancelIfSerial won", i)
			}
			if s.setReplacement("serial-new") {
				t.Fatalf("iteration %d: setReplacement succeeded after cancelIfSerial", i)
			}
		}
	}
}

type countingLeaseOwners struct {
	*cache.Memory
	mu   sync.Mutex
	hits map[string]int
}

func (o *countingLeaseOwners) CompareAndExpire(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	ok, err := o.Memory.CompareAndExpire(ctx, key, value, ttl)
	if err == nil && ok {
		o.mu.Lock()
		if o.hits == nil {
			o.hits = make(map[string]int)
		}
		o.hits[key]++
		o.mu.Unlock()
	}
	return ok, err
}

func (o *countingLeaseOwners) renewals(key string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.hits[key]
}

var _ BatchOwnerStore = (*cache.Redis)(nil)

type batchTestOwners struct {
	*cache.Memory
	batchCalls   atomic.Int64
	singleCalls  atomic.Int64
	lastBatchLen atomic.Int64

	mu      sync.Mutex
	onBatch func(ctx context.Context, keys []string, value string, ttl time.Duration) ([]bool, error, bool)
	hits    map[string]int
}

func newBatchTestOwners() *batchTestOwners {
	return &batchTestOwners{
		Memory: cache.NewMemory(),
		hits:   make(map[string]int),
	}
}

func (o *batchTestOwners) CompareAndExpire(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	o.singleCalls.Add(1)
	return o.Memory.CompareAndExpire(ctx, key, value, ttl)
}

func (o *batchTestOwners) CompareAndExpireBatch(ctx context.Context, keys []string, value string, ttl time.Duration) ([]bool, error) {
	o.batchCalls.Add(1)
	o.lastBatchLen.Store(int64(len(keys)))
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
			o.hits[k]++
			o.mu.Unlock()
		}
	}
	return res, nil
}

func (o *batchTestOwners) renewals(key string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.hits[key]
}

func TestHubBatchOwnerStoreSelectiveEvictionIn256Chunk(t *testing.T) {
	const total = instanceWatchBatchChunkSize
	v := newBatchTestValidator(nil)
	owners := newBatchTestOwners()

	h := NewHub(HubConfig{
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Instances: v,
		Owners:    owners,
		Self:      "hub-1",
		OwnerTTL:  120 * time.Millisecond,
	})

	type rec struct {
		id     string
		ctx    context.Context
		cancel context.CancelFunc
		done   <-chan struct{}
	}
	recs := make([]rec, total)
	for i := range total {
		id := fmt.Sprintf("ins_bowner_sel_%03d", i)
		ser := fmt.Sprintf("ser_%03d", i)
		v.mu.Lock()
		v.serials[id] = ser
		v.mu.Unlock()
		if err := owners.Set(t.Context(), ownerKey(id), "hub-1", time.Minute); err != nil {
			t.Fatal(err)
		}
		_, ctx, cancel, done := newTestWatchedSession(t, h, id, ser, time.Now().Add(time.Hour))
		recs[i] = rec{id: id, ctx: ctx, cancel: cancel, done: done}
	}
	t.Cleanup(func() {
		for _, r := range recs {
			r.cancel()
		}
		for _, r := range recs {
			<-r.done
		}
	})

	deadline := time.Now().Add(2 * time.Second)
	for owners.batchCalls.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("expected >= 2 batch owner ticks, got %d", owners.batchCalls.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := owners.singleCalls.Load(); got != 0 {
		t.Fatalf("single CompareAndExpire called %d times, want 0", got)
	}
	if got := owners.lastBatchLen.Load(); got != total {
		t.Fatalf("lastBatchLen = %d, want %d", got, total)
	}

	evicted := map[int]bool{0: true, 1: true, 127: true, 254: true, 255: true}
	for idx := range evicted {
		if err := owners.Set(t.Context(), ownerKey(recs[idx].id), "hub-other", time.Minute); err != nil {
			t.Fatal(err)
		}
	}

	for idx := range evicted {
		select {
		case <-recs[idx].ctx.Done():
		case <-time.After(2 * time.Second):
			t.Fatalf("evicted session %d (%s) was not canceled", idx, recs[idx].id)
		}
		select {
		case <-recs[idx].done:
		case <-time.After(time.Second):
			t.Fatalf("evicted session %d (%s) ownerDone did not close", idx, recs[idx].id)
		}
	}

	before := owners.batchCalls.Load()
	deadline = time.Now().Add(2 * time.Second)
	for owners.batchCalls.Load() < before+2 {
		if time.Now().After(deadline) {
			t.Fatal("subsequent batch owner ticks did not run")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for i, r := range recs {
		if evicted[i] {
			continue
		}
		if r.ctx.Err() != nil {
			t.Fatalf("healthy session %d (%s) was unexpectedly canceled", i, r.id)
		}
	}
}

func TestHubBatchOwnerStoreSingleDisconnectMidBatchDoesNotAbortChunkOrHang(t *testing.T) {
	t.Run("one_of_256_disconnects_mid_batch", func(t *testing.T) {
		const total = instanceWatchBatchChunkSize
		v := newBatchTestValidator(nil)
		owners := newBatchTestOwners()

		inFlight := make(chan struct{}, 1)
		release := make(chan struct{})
		var pausedOnce atomic.Bool
		var ctxCanceledInFlight atomic.Bool

		owners.mu.Lock()
		owners.onBatch = func(ctx context.Context, keys []string, value string, ttl time.Duration) ([]bool, error, bool) {
			if pausedOnce.CompareAndSwap(false, true) {
				select {
				case inFlight <- struct{}{}:
				default:
				}
				select {
				case <-release:
				case <-ctx.Done():
					ctxCanceledInFlight.Store(true)
					return nil, ctx.Err(), true
				}
			}
			res := make([]bool, len(keys))
			for i, k := range keys {
				ok, err := owners.Memory.CompareAndExpire(ctx, k, value, ttl)
				if err != nil {
					return nil, err, true
				}
				res[i] = ok
			}
			return res, nil, true
		}
		owners.mu.Unlock()

		h := NewHub(HubConfig{
			Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
			Instances: v,
			Owners:    owners,
			Self:      "hub-1",
			OwnerTTL:  120 * time.Millisecond,
		})

		type rec struct {
			id     string
			ctx    context.Context
			cancel context.CancelFunc
			done   <-chan struct{}
		}
		recs := make([]rec, total)
		for i := range total {
			id := fmt.Sprintf("ins_bowner_disc_%03d", i)
			ser := fmt.Sprintf("ser_%03d", i)
			v.mu.Lock()
			v.serials[id] = ser
			v.mu.Unlock()
			if err := owners.Set(t.Context(), ownerKey(id), "hub-1", time.Minute); err != nil {
				t.Fatal(err)
			}
			_, ctx, cancel, done := newTestWatchedSession(t, h, id, ser, time.Now().Add(time.Hour))
			recs[i] = rec{id: id, ctx: ctx, cancel: cancel, done: done}
		}
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(func() {
			unblock()
			for _, r := range recs {
				r.cancel()
			}
			for _, r := range recs {
				<-r.done
			}
		})

		select {
		case <-inFlight:
		case <-time.After(2 * time.Second):
			t.Fatal("batch owner RPC did not enter in-flight state")
		}

		const victim = 42
		recs[victim].cancel()

		select {
		case <-recs[victim].done:
			t.Fatal("disconnected session ownerDone closed while batch RPC still referenced it")
		case <-time.After(60 * time.Millisecond):
		}
		if ctxCanceledInFlight.Load() {
			t.Fatal("single session disconnect aborted the shared chunk RPC for 255 healthy sessions")
		}

		unblock()

		select {
		case <-recs[victim].done:
		case <-time.After(time.Second):
			t.Fatal("disconnected session ownerDone hung after batch RPC finished")
		}

		before := owners.batchCalls.Load()
		deadline := time.Now().Add(2 * time.Second)
		for owners.batchCalls.Load() < before+2 {
			if time.Now().After(deadline) {
				t.Fatal("subsequent batch ticks did not run for remaining 255 sessions")
			}
			time.Sleep(10 * time.Millisecond)
		}
		for i, r := range recs {
			if i == victim {
				continue
			}
			if r.ctx.Err() != nil {
				t.Fatalf("healthy session %d (%s) was canceled when session %d disconnected", i, r.id, victim)
			}
		}
	})

	t.Run("last_session_disconnect_cancels_chunk_and_leaks_zero_goroutines", func(t *testing.T) {
		v := newBatchTestValidator(nil)
		id := "ins_bowner_last_1"
		v.serials[id] = "ser-1"

		entered := make(chan struct{}, 1)
		chunkCanceled := make(chan struct{}, 1)
		allowReturn := make(chan struct{})

		owners := newBatchTestOwners()
		if err := owners.Set(t.Context(), ownerKey(id), "hub-1", time.Minute); err != nil {
			t.Fatal(err)
		}
		var interceptOnce sync.Once
		owners.mu.Lock()
		owners.onBatch = func(ctx context.Context, _ []string, _ string, _ time.Duration) ([]bool, error, bool) {
			intercept := false
			interceptOnce.Do(func() { intercept = true })
			if intercept {
				select {
				case entered <- struct{}{}:
				default:
				}
				<-ctx.Done()
				select {
				case chunkCanceled <- struct{}{}:
				default:
				}
				<-allowReturn
				return nil, ctx.Err(), true
			}
			return nil, nil, false
		}
		owners.mu.Unlock()

		h := NewHub(HubConfig{
			Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
			Instances: v,
			Owners:    owners,
			Self:      "hub-1",
			OwnerTTL:  60 * time.Millisecond,
		})

		runtime.GC()
		baseline := runtime.NumGoroutine()

		_, _, cancel, done := newTestWatchedSession(t, h, id, "ser-1", time.Now().Add(time.Hour))

		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("batch owner RPC did not start")
		}

		cancel()
		select {
		case <-chunkCanceled:
		case <-time.After(time.Second):
			t.Fatal("chunk ctx was not canceled when last session disconnected")
		}
		select {
		case <-done:
			t.Fatal("ownerDone closed before in-flight batch owner RPC returned")
		case <-time.After(50 * time.Millisecond):
		}

		close(allowReturn)
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("ownerDone did not close after batch owner RPC returned")
		}

		deadline := time.Now().Add(time.Second)
		for runtime.NumGoroutine() > baseline+2 {
			if time.Now().After(deadline) {
				t.Fatalf("goroutine leak detected: baseline=%d current=%d", baseline, runtime.NumGoroutine())
			}
			runtime.Gosched()
			time.Sleep(10 * time.Millisecond)
		}
	})
}

func TestHubBatchOwnerStoreFailureModesFailClosedPerChunk(t *testing.T) {
	const total = instanceWatchBatchChunkSize + 4
	const smallChunkLen = total - instanceWatchBatchChunkSize

	for _, tc := range []struct {
		name  string
		reply func(keys []string) ([]bool, error)
	}{
		{
			name: "redis_connection_drop",
			reply: func(_ []string) ([]bool, error) {
				return nil, io.EOF
			},
		},
		{
			name: "short_results_slice",
			reply: func(keys []string) ([]bool, error) {
				res := make([]bool, len(keys)-1)
				for i := range res {
					res[i] = true
				}
				return res, nil
			},
		},
		{
			name: "oversized_results_slice",
			reply: func(keys []string) ([]bool, error) {
				res := make([]bool, len(keys)+1)
				for i := range res {
					res[i] = true
				}
				return res, nil
			},
		},
		{
			name: "chunk_timeout",
			reply: func(_ []string) ([]bool, error) {
				return nil, context.DeadlineExceeded
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := newBatchTestValidator(nil)
			owners := newBatchTestOwners()

			var failArmed atomic.Bool
			failedChunkKeys := make(map[string]bool)
			var chunkMu sync.Mutex

			owners.mu.Lock()
			owners.onBatch = func(_ context.Context, keys []string, _ string, _ time.Duration) ([]bool, error, bool) {
				if failArmed.Load() && len(keys) == smallChunkLen {
					chunkMu.Lock()
					for _, k := range keys {
						failedChunkKeys[k] = true
					}
					chunkMu.Unlock()
					res, err := tc.reply(keys)
					return res, err, true
				}
				return nil, nil, false
			}
			owners.mu.Unlock()

			h := NewHub(HubConfig{
				Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
				Instances: v,
				Owners:    owners,
				Self:      "hub-1",
				OwnerTTL:  90 * time.Millisecond,
			})

			type rec struct {
				id     string
				ctx    context.Context
				cancel context.CancelFunc
				done   <-chan struct{}
			}
			recs := make([]rec, total)
			for i := range total {
				id := fmt.Sprintf("ins_bowner_fail_%s_%03d", tc.name, i)
				ser := fmt.Sprintf("ser_%03d", i)
				v.mu.Lock()
				v.serials[id] = ser
				v.mu.Unlock()
				if err := owners.Set(t.Context(), ownerKey(id), "hub-1", time.Minute); err != nil {
					t.Fatal(err)
				}
				_, ctx, cancel, done := newTestWatchedSession(t, h, id, ser, time.Now().Add(time.Hour))
				recs[i] = rec{id: id, ctx: ctx, cancel: cancel, done: done}
			}
			t.Cleanup(func() {
				for _, r := range recs {
					r.cancel()
				}
				for _, r := range recs {
					<-r.done
				}
			})

			deadline := time.Now().Add(2 * time.Second)
			for owners.batchCalls.Load() < 2 {
				if time.Now().After(deadline) {
					t.Fatalf("expected >= 2 initial batch calls, got %d", owners.batchCalls.Load())
				}
				time.Sleep(10 * time.Millisecond)
			}

			failArmed.Store(true)

			deadline = time.Now().Add(2 * time.Second)
			for {
				chunkMu.Lock()
				nFailed := len(failedChunkKeys)
				chunkMu.Unlock()
				if nFailed == smallChunkLen {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("failing chunk did not execute, recorded=%d", nFailed)
				}
				time.Sleep(10 * time.Millisecond)
			}

			chunkMu.Lock()
			snapshot := make(map[string]bool, len(failedChunkKeys))
			for k, val := range failedChunkKeys {
				snapshot[k] = val
			}
			chunkMu.Unlock()

			for _, r := range recs {
				if snapshot[ownerKey(r.id)] {
					select {
					case <-r.ctx.Done():
					case <-time.After(2 * time.Second):
						t.Fatalf("session %s in failed chunk did not fail closed", r.id)
					}
				} else if r.ctx.Err() != nil {
					t.Fatalf("session %s in healthy chunk was unexpectedly canceled", r.id)
				}
			}
		})
	}
}

func TestHubBatchOwnerStoreWatcherLockReduction(t *testing.T) {
	const total = 4 * instanceWatchBatchChunkSize

	measure := func(t *testing.T, owners OwnerStore) (locks uint64, rpcs int64) {
		t.Helper()
		h := NewHub(HubConfig{
			Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
			Owners:   owners,
			Self:     "hub-1",
			OwnerTTL: time.Minute,
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		h.watcher.watched = make(map[*session]*watchedInstanceSession, total)
		for i := range total {
			id := fmt.Sprintf("ins_locks_%04d", i)
			if err := owners.Set(ctx, ownerKey(id), "hub-1", time.Minute); err != nil {
				t.Fatal(err)
			}
			s := &session{
				nodeID:        id,
				certSerial:    "ser-1",
				certExpiresAt: time.Now().Add(time.Hour),
				gen:           "1",
				instance:      true,
				done:          make(chan struct{}),
				cancel:        func() {},
			}
			h.sessions[id] = s
			h.watcher.watched[s] = &watchedInstanceSession{
				session:  s,
				ownerKey: ownerKey(id),
				ctxDone:  ctx.Done(),
				active:   true,
			}
		}

		pool := newOwnerCheckPool(h)
		defer func() {
			cancel()
			pool.drainAndWait()
		}()

		locksBefore := h.watcher.mu.lockCount()
		h.runInstanceFastTick(ctx, pool)
		pool.waitIdle()
		locksAfter := h.watcher.mu.lockCount()

		switch o := owners.(type) {
		case *batchTestOwners:
			return locksAfter - locksBefore, o.batchCalls.Load()
		case *countingLeaseOwners:
			return locksAfter - locksBefore, int64(total)
		default:
			t.Fatalf("unexpected owners type %T", owners)
			return 0, 0
		}
	}

	batchOwners := newBatchTestOwners()
	batchLocks, batchRPCs := measure(t, batchOwners)
	if batchRPCs != 4 {
		t.Fatalf("batch RPCs = %d, want 4", batchRPCs)
	}
	if batchLocks != 5 {
		t.Fatalf("batch watcher.mu locks = %d, want 5 (1 snapshot + 4 chunk releases)", batchLocks)
	}

	serialOwners := &countingLeaseOwners{Memory: cache.NewMemory()}
	serialLocks, _ := measure(t, serialOwners)
	wantSerialLocks := uint64(1 + 3*total)
	if serialLocks != wantSerialLocks {
		t.Fatalf("serial watcher.mu locks = %d, want %d", serialLocks, wantSerialLocks)
	}
}

func TestHubBatchOwnerStoreSlowChunkDoesNotStarveOtherChunksOrDB(t *testing.T) {
	const total = instanceWatchBatchChunkSize + 4
	const smallChunkLen = total - instanceWatchBatchChunkSize

	v := newBatchTestValidator(nil)
	owners := newBatchTestOwners()

	slowEntered := make(chan struct{}, 1)
	releaseSlow := make(chan struct{})
	var releaseOnce sync.Once
	unblockSlow := func() { releaseOnce.Do(func() { close(releaseSlow) }) }
	defer unblockSlow()

	var pausedOnce atomic.Bool
	var fastKeyMu sync.Mutex
	var fastKey string

	owners.mu.Lock()
	owners.onBatch = func(ctx context.Context, keys []string, _ string, _ time.Duration) ([]bool, error, bool) {
		if len(keys) == smallChunkLen && pausedOnce.CompareAndSwap(false, true) {
			select {
			case slowEntered <- struct{}{}:
			default:
			}
			select {
			case <-releaseSlow:
			case <-ctx.Done():
				return nil, ctx.Err(), true
			}
		}
		if len(keys) == instanceWatchBatchChunkSize {
			fastKeyMu.Lock()
			if fastKey == "" {
				fastKey = keys[0]
			}
			fastKeyMu.Unlock()
		}
		return nil, nil, false
	}
	owners.mu.Unlock()

	h := NewHub(HubConfig{
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Instances: v,
		Owners:    owners,
		Self:      "hub-1",
		OwnerTTL:  90 * time.Millisecond,
	})

	type rec struct {
		id     string
		ctx    context.Context
		cancel context.CancelFunc
		done   <-chan struct{}
	}
	recs := make([]rec, total)
	byKey := make(map[string]rec, total)
	for i := range total {
		id := fmt.Sprintf("ins_bowner_slow_%03d", i)
		ser := fmt.Sprintf("ser_%03d", i)
		v.mu.Lock()
		v.serials[id] = ser
		v.mu.Unlock()
		if err := owners.Set(t.Context(), ownerKey(id), "hub-1", time.Minute); err != nil {
			t.Fatal(err)
		}
		_, ctx, cancel, done := newTestWatchedSession(t, h, id, ser, time.Now().Add(time.Hour))
		r := rec{id: id, ctx: ctx, cancel: cancel, done: done}
		recs[i] = r
		byKey[ownerKey(id)] = r
	}
	t.Cleanup(func() {
		unblockSlow()
		for _, r := range recs {
			r.cancel()
		}
		for _, r := range recs {
			<-r.done
		}
	})

	select {
	case <-slowEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("slow chunk did not enter CompareAndExpireBatch")
	}

	var targetKey string
	deadline := time.Now().Add(2 * time.Second)
	for {
		fastKeyMu.Lock()
		targetKey = fastKey
		fastKeyMu.Unlock()
		if targetKey != "" && owners.renewals(targetKey) >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("healthy chunk did not renew >= 3 times while slow chunk was blocked (key=%q hits=%d)",
				targetKey, owners.renewals(targetKey))
		}
		time.Sleep(10 * time.Millisecond)
	}

	targetRec := byKey[targetKey]
	v.mu.Lock()
	delete(v.serials, targetRec.id)
	v.mu.Unlock()

	select {
	case <-targetRec.ctx.Done():
	case <-time.After(500 * time.Millisecond):
		t.Fatal("slow Redis owner chunk blocked DB revocation of healthy session")
	}
}

func TestHubBatchOwnerStoreChunkCompactionAndDrainEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name           string
		cancelIndices  []int
		wantRPCs       int64
		wantKeysPassed int
	}{
		{name: "none_canceled", cancelIndices: nil, wantRPCs: 1, wantKeysPassed: 4},
		{name: "first_canceled", cancelIndices: []int{0}, wantRPCs: 1, wantKeysPassed: 3},
		{name: "middle_canceled", cancelIndices: []int{1, 2}, wantRPCs: 1, wantKeysPassed: 2},
		{name: "last_canceled", cancelIndices: []int{3}, wantRPCs: 1, wantKeysPassed: 3},
		{name: "all_canceled_skips_rpc", cancelIndices: []int{0, 1, 2, 3}, wantRPCs: 0, wantKeysPassed: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owners := newBatchTestOwners()
			var seenKeys []string
			owners.mu.Lock()
			owners.onBatch = func(_ context.Context, keys []string, _ string, _ time.Duration) ([]bool, error, bool) {
				seenKeys = append([]string(nil), keys...)
				res := make([]bool, len(keys))
				for i := range res {
					res[i] = true
				}
				return res, nil, true
			}
			owners.mu.Unlock()

			h := NewHub(HubConfig{
				Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
				Owners:   owners,
				Self:     "hub-1",
				OwnerTTL: time.Minute,
			})
			wCtx, wCancel := context.WithCancel(t.Context())
			pool := newOwnerCheckPool(h)
			defer func() {
				wCancel()
				pool.drainAndWait()
			}()

			canceledSet := make(map[int]bool, len(tc.cancelIndices))
			for _, idx := range tc.cancelIndices {
				canceledSet[idx] = true
			}

			chunk := make([]*watchedInstanceSession, 4)
			for i := range 4 {
				id := fmt.Sprintf("ins_compact_%d", i)
				sCtx, sCancel := context.WithCancel(t.Context())
				if canceledSet[i] {
					sCancel()
				} else {
					t.Cleanup(sCancel)
				}
				s := &session{
					nodeID:        id,
					certSerial:    "ser-1",
					certExpiresAt: time.Now().Add(time.Hour),
					gen:           "1",
					instance:      true,
					done:          make(chan struct{}),
					cancel:        sCancel,
				}
				h.sessions[id] = s
				entry := &watchedInstanceSession{
					session:  s,
					ownerKey: ownerKey(id),
					ctxDone:  sCtx.Done(),
					active:   !canceledSet[i],
					inFlight: 1,
				}
				entry.ownerCheckInFlight.Store(true)
				chunk[i] = entry
			}

			pool.enqueue(wCtx, chunk)
			pool.waitIdle()

			if got := owners.batchCalls.Load(); got != tc.wantRPCs {
				t.Fatalf("batchCalls = %d, want %d", got, tc.wantRPCs)
			}
			if len(seenKeys) != tc.wantKeysPassed {
				t.Fatalf("seenKeys len = %d (%v), want %d", len(seenKeys), seenKeys, tc.wantKeysPassed)
			}
			for i, entry := range chunk {
				h.watcher.mu.Lock()
				inFlight := entry.inFlight
				h.watcher.mu.Unlock()
				if inFlight != 0 {
					t.Fatalf("entry %d inFlight = %d, want 0", i, inFlight)
				}
				if entry.ownerCheckInFlight.Load() {
					t.Fatalf("entry %d ownerCheckInFlight still true", i)
				}
			}
		})
	}

	t.Run("canceled_ctx_enqueue_and_drain_release_entries", func(t *testing.T) {
		owners := newBatchTestOwners()
		h := NewHub(HubConfig{
			Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
			Owners:   owners,
			Self:     "hub-1",
			OwnerTTL: time.Minute,
		})
		pool := newOwnerCheckPool(h)
		canceledCtx, cancel := context.WithCancel(t.Context())
		cancel()

		s := &session{nodeID: "ins_drain", done: make(chan struct{}), cancel: func() {}}
		entry := &watchedInstanceSession{
			session:  s,
			ownerKey: ownerKey(s.nodeID),
			ctxDone:  t.Context().Done(),
			active:   true,
			inFlight: 1,
			drained:  make(chan struct{}),
		}
		entry.ownerCheckInFlight.Store(true)
		drained := entry.drained

		pool.enqueue(canceledCtx, []*watchedInstanceSession{entry})
		select {
		case <-drained:
		default:
			t.Fatal("drained was not closed when enqueueing on canceled ctx")
		}
		if entry.ownerCheckInFlight.Load() {
			t.Fatal("ownerCheckInFlight was not cleared")
		}
		if owners.batchCalls.Load() != 0 {
			t.Fatalf("batchCalls = %d, want 0", owners.batchCalls.Load())
		}
	})

	t.Run("queue_drain_after_cancellation_with_all_workers_busy", func(t *testing.T) {
		owners := newBatchTestOwners()
		var activeWorkers atomic.Int64
		allBusy := make(chan struct{})
		var allBusyOnce sync.Once
		releaseWorkers := make(chan struct{})
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(releaseWorkers) }) }
		defer unblock()

		owners.mu.Lock()
		owners.onBatch = func(_ context.Context, keys []string, _ string, _ time.Duration) ([]bool, error, bool) {
			if activeWorkers.Add(1) == instanceWatchOwnerBatchConcurrency {
				allBusyOnce.Do(func() { close(allBusy) })
			}
			<-releaseWorkers
			res := make([]bool, len(keys))
			for i := range res {
				res[i] = true
			}
			return res, nil, true
		}
		owners.mu.Unlock()

		h := NewHub(HubConfig{
			Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
			Owners:   owners,
			Self:     "hub-1",
			OwnerTTL: time.Minute,
		})
		wCtx, wCancel := context.WithCancel(t.Context())
		pool := newOwnerCheckPool(h)

		makeEntries := func(prefix string, count int) ([]*watchedInstanceSession, []chan struct{}) {
			entries := make([]*watchedInstanceSession, count)
			drainedChs := make([]chan struct{}, count)
			for i := range count {
				id := fmt.Sprintf("%s_%04d", prefix, i)
				s := &session{
					nodeID:        id,
					certSerial:    "ser-1",
					certExpiresAt: time.Now().Add(time.Hour),
					gen:           "1",
					instance:      true,
					done:          make(chan struct{}),
					cancel:        func() {},
				}
				h.sessions[id] = s
				drained := make(chan struct{})
				entry := &watchedInstanceSession{
					session:  s,
					ownerKey: ownerKey(id),
					ctxDone:  t.Context().Done(),
					active:   true,
					inFlight: 1,
					drained:  drained,
				}
				entry.ownerCheckInFlight.Store(true)
				entries[i] = entry
				drainedChs[i] = drained
			}
			return entries, drainedChs
		}

		busyCount := instanceWatchOwnerBatchConcurrency * instanceWatchBatchChunkSize
		busyEntries, busyDrained := makeEntries("ins_qbusy", busyCount)
		pool.enqueue(wCtx, busyEntries)

		select {
		case <-allBusy:
		case <-time.After(2 * time.Second):
			t.Fatalf("expected %d busy workers, got %d", instanceWatchOwnerBatchConcurrency, activeWorkers.Load())
		}

		queuedEntries, queuedDrained := makeEntries("ins_qextra", 32)
		pool.enqueue(wCtx, queuedEntries)

		pool.mu.Lock()
		queuedChunks := len(pool.batchQueue)
		pool.mu.Unlock()
		if queuedChunks != 1 {
			t.Fatalf("batchQueue len = %d, want 1 while all %d workers are busy", queuedChunks, instanceWatchOwnerBatchConcurrency)
		}

		wCancel()
		unblock()
		pool.drainAndWait()
		pool.waitIdle()

		if got := owners.batchCalls.Load(); got != instanceWatchOwnerBatchConcurrency {
			t.Fatalf("batchCalls = %d, want %d (queued chunk should be drained, not executed)", got, instanceWatchOwnerBatchConcurrency)
		}

		checkAllReleased := func(label string, entries []*watchedInstanceSession, drainedChs []chan struct{}) {
			t.Helper()
			for i, entry := range entries {
				h.watcher.mu.Lock()
				inFlight := entry.inFlight
				h.watcher.mu.Unlock()
				if inFlight != 0 {
					t.Fatalf("%s[%d]: inFlight = %d, want 0", label, i, inFlight)
				}
				if entry.ownerCheckInFlight.Load() {
					t.Fatalf("%s[%d]: ownerCheckInFlight still true", label, i)
				}
				select {
				case <-drainedChs[i]:
				default:
					t.Fatalf("%s[%d]: drained channel was not closed", label, i)
				}
			}
		}
		checkAllReleased("busy", busyEntries, busyDrained)
		checkAllReleased("queued", queuedEntries, queuedDrained)
	})
}

func TestHubBatchWatchSlowMultiChunkDBDoesNotStarveRedisLeaseRenewals(t *testing.T) {
	runtime.GC()
	baseline := runtime.NumGoroutine()

	const (
		total    = 9*instanceWatchBatchChunkSize + 10
		ownerTTL = 180 * time.Millisecond
	)

	var (
		armed        atomic.Bool
		armedCalls   atomic.Int64
		inFlightDB   atomic.Int64
		peakDB       atomic.Int64
		releaseSweep = make(chan struct{})
		releaseOnce  sync.Once
		laterMu      sync.Mutex
		laterChunkID string
	)
	unblockSweep := func() { releaseOnce.Do(func() { close(releaseSweep) }) }
	defer unblockSweep()

	v := newBatchTestValidator(nil)
	v.hookMu.Lock()
	v.onBatch = func(ctx context.Context, checks []InstanceTunnelCheck) (map[InstanceTunnelCheck]bool, error, bool) {
		cur := inFlightDB.Add(1)
		for {
			prev := peakDB.Load()
			if cur <= prev || peakDB.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlightDB.Add(-1)

		if armed.Load() {
			seq := armedCalls.Add(1)
			if seq <= instanceWatchDBConcurrency {
				select {
				case <-releaseSweep:
				case <-ctx.Done():
					return nil, ctx.Err(), true
				}
			} else if len(checks) > 0 {
				laterMu.Lock()
				if laterChunkID == "" {
					laterChunkID = checks[0].ID
				}
				laterMu.Unlock()
			}
		}

		v.mu.Lock()
		res := make(map[InstanceTunnelCheck]bool, len(checks))
		for _, c := range checks {
			res[c] = c.Serial != "" && v.serials[c.ID] == c.Serial
		}
		v.mu.Unlock()
		return res, nil, true
	}
	v.hookMu.Unlock()

	owners := &countingLeaseOwners{Memory: cache.NewMemory()}
	h := NewHub(HubConfig{
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Instances: v,
		Owners:    owners,
		Self:      "hub-1",
		OwnerTTL:  ownerTTL,
	})

	type rec struct {
		id     string
		ctx    context.Context
		cancel context.CancelFunc
		done   <-chan struct{}
	}
	recs := make([]rec, total)
	recByID := make(map[string]rec, total)
	for i := range total {
		id := fmt.Sprintf("ins_slowdb_%04d", i)
		ser := fmt.Sprintf("ser_%04d", i)
		v.mu.Lock()
		v.serials[id] = ser
		v.mu.Unlock()
		if err := owners.Set(t.Context(), ownerKey(id), "hub-1", ownerTTL); err != nil {
			t.Fatal(err)
		}
		_, ctx, cancel, done := newTestWatchedSession(t, h, id, ser, time.Now().Add(time.Hour))
		r := rec{id: id, ctx: ctx, cancel: cancel, done: done}
		recs[i] = r
		recByID[id] = r
	}

	cleanupAll := func() {
		unblockSweep()
		for _, r := range recs {
			r.cancel()
		}
		for _, r := range recs {
			<-r.done
		}
	}
	cleaned := false
	t.Cleanup(func() {
		if !cleaned {
			cleanupAll()
		}
	})

	armed.Store(true)

	deadline := time.Now().Add(2 * time.Second)
	for inFlightDB.Load() < instanceWatchDBConcurrency {
		if time.Now().After(deadline) {
			t.Fatalf("expected %d concurrent DB workers at barrier, got inFlight=%d peak=%d",
				instanceWatchDBConcurrency, inFlightDB.Load(), peakDB.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}

	beforeRenewals := make([]int, total)
	for i, r := range recs {
		beforeRenewals[i] = owners.renewals(ownerKey(r.id))
	}

	holdEnd := time.Now().Add(2*ownerTTL + 80*time.Millisecond)
	for time.Now().Before(holdEnd) {
		if got := inFlightDB.Load(); got != instanceWatchDBConcurrency {
			t.Fatalf("expected %d DB workers held at barrier, got %d", instanceWatchDBConcurrency, got)
		}
		time.Sleep(10 * time.Millisecond)
	}

	if got := armedCalls.Load(); got != instanceWatchDBConcurrency {
		t.Fatalf("armed DB chunk calls while barrier held = %d, want %d (remaining chunks must stay queued)",
			got, instanceWatchDBConcurrency)
	}
	if peak := peakDB.Load(); peak != instanceWatchDBConcurrency {
		t.Fatalf("peak concurrent DB chunks = %d, want %d", peak, instanceWatchDBConcurrency)
	}
	for i, r := range recs {
		if r.ctx.Err() != nil {
			t.Fatalf("healthy session %d (%s) was canceled while DB sweep was blocked across >2*OwnerTTL: %v",
				i, r.id, r.ctx.Err())
		}
		if delta := owners.renewals(ownerKey(r.id)) - beforeRenewals[i]; delta < 2 {
			t.Fatalf("healthy session %d (%s) Redis renewals during blocked DB sweep = %d, want >= 2",
				i, r.id, delta)
		}
	}

	unblockSweep()

	var revokedID string
	deadline = time.Now().Add(2 * time.Second)
	for {
		laterMu.Lock()
		revokedID = laterChunkID
		laterMu.Unlock()
		if revokedID != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("queued later DB chunk did not execute after releasing barrier")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if peak := peakDB.Load(); peak != instanceWatchDBConcurrency {
		t.Fatalf("peak concurrent DB chunks after barrier release = %d, want <= %d", peak, instanceWatchDBConcurrency)
	}

	revokedRec, ok := recByID[revokedID]
	if !ok {
		t.Fatalf("unknown later-chunk instance ID %q", revokedID)
	}
	v.mu.Lock()
	delete(v.serials, revokedID)
	v.mu.Unlock()

	select {
	case <-revokedRec.ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatalf("revoked session %s from later chunk was not canceled promptly", revokedID)
	}
	select {
	case <-revokedRec.done:
	case <-time.After(time.Second):
		t.Fatalf("revoked session %s ownerDone did not close", revokedID)
	}

	for i, r := range recs {
		if r.id == revokedID {
			continue
		}
		if r.ctx.Err() != nil {
			t.Fatalf("healthy session %d (%s) was unexpectedly canceled after single revocation", i, r.id)
		}
	}

	cleanupAll()
	cleaned = true

	deadline = time.Now().Add(2 * time.Second)
	for {
		runtime.GC()
		if runtime.NumGoroutine() <= baseline+4 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutine count did not settle after teardown: got=%d baseline=%d", runtime.NumGoroutine(), baseline)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
