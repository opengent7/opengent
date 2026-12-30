package tunnel

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/opengent7/opengent/server/internal/cache"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type gatedSessionValidator struct {
	*instanceRecorder
	validateCalls atomic.Int64
	bindingCalls  atomic.Int64

	mu           sync.Mutex
	entered      chan struct{}
	release      chan struct{}
	ctxDone      chan struct{}
	failErr      error
	blockMap     map[string]bool
	blockAll     bool
	blockOnce    bool
	returnNilFor map[int64]bool
}

func newGatedSessionValidator() *gatedSessionValidator {
	return &gatedSessionValidator{
		instanceRecorder: newInstanceRecorder(),
		entered:          make(chan struct{}, 64),
		release:          make(chan struct{}),
		ctxDone:          make(chan struct{}, 16),
		blockMap:         make(map[string]bool),
		returnNilFor:     make(map[int64]bool),
	}
}

func (v *gatedSessionValidator) maybeBlock(ctx context.Context, id string) error {
	v.mu.Lock()
	shouldBlock := v.blockAll || v.blockMap[id]
	if shouldBlock && v.blockOnce {
		v.blockAll = false
		delete(v.blockMap, id)
		v.blockOnce = false
	}
	entered := v.entered
	release := v.release
	ctxDone := v.ctxDone
	v.mu.Unlock()
	if !shouldBlock {
		return nil
	}
	select {
	case entered <- struct{}{}:
	default:
	}
	select {
	case <-release:
		return nil
	case <-ctx.Done():
		select {
		case ctxDone <- struct{}{}:
		default:
		}
		return ctx.Err()
	}
}

func (v *gatedSessionValidator) ValidateInstanceTunnel(ctx context.Context, id, serial string) error {
	callNum := v.validateCalls.Add(1)
	if err := v.maybeBlock(ctx, id); err != nil {
		return err
	}
	v.mu.Lock()
	failErr := v.failErr
	forceNil := v.returnNilFor[callNum]
	v.mu.Unlock()
	if forceNil {
		return nil
	}
	if failErr != nil {
		return failErr
	}
	v.instanceRecorder.mu.Lock()
	defer v.instanceRecorder.mu.Unlock()
	if v.serials[id] != serial {
		return errors.New("serial mismatch")
	}
	return nil
}

func (v *gatedSessionValidator) ClaimInstanceTunnel(ctx context.Context, id, serial string, publish func() error) error {
	if err := v.ValidateInstanceTunnel(ctx, id, serial); err != nil {
		return err
	}
	return publish()
}

type gatedBindingSessionValidator struct {
	*gatedSessionValidator
	bindings map[string]string
}

func (v *gatedBindingSessionValidator) ValidateInstanceTunnelWithBinding(ctx context.Context, id, serial, bindingClaim string) error {
	v.bindingCalls.Add(1)
	if err := v.maybeBlock(ctx, id); err != nil {
		return err
	}
	v.mu.Lock()
	failErr := v.failErr
	wantBinding := v.bindings[id]
	v.mu.Unlock()
	if failErr != nil {
		return failErr
	}
	v.instanceRecorder.mu.Lock()
	defer v.instanceRecorder.mu.Unlock()
	if v.serials[id] != serial || wantBinding != bindingClaim {
		return errors.New("binding or serial mismatch")
	}
	return nil
}

func (v *gatedBindingSessionValidator) ClaimInstanceTunnelWithBinding(ctx context.Context, id, serial, bindingClaim string, publish func() error) error {
	if err := v.ValidateInstanceTunnelWithBinding(ctx, id, serial, bindingClaim); err != nil {
		return err
	}
	return publish()
}

type countingGetOwners struct {
	*cache.Memory
	getCalls           atomic.Int64
	compareExpireCalls atomic.Int64

	mu      sync.Mutex
	block   bool
	entered chan struct{}
	release chan struct{}
}

func (o *countingGetOwners) Get(ctx context.Context, key string) (string, bool, error) {
	o.getCalls.Add(1)
	o.mu.Lock()
	block := o.block
	entered := o.entered
	release := o.release
	o.mu.Unlock()
	if block {
		if entered != nil {
			select {
			case entered <- struct{}{}:
			default:
			}
		}
		select {
		case <-release:
		case <-ctx.Done():
			return "", false, ctx.Err()
		}
	}
	return o.Memory.Get(ctx, key)
}

func (o *countingGetOwners) CompareAndExpire(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	o.compareExpireCalls.Add(1)
	return o.Memory.CompareAndExpire(ctx, key, value, ttl)
}

func waitForSignal(t *testing.T, ch <-chan struct{}, desc string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", desc)
	}
}

func waitForError(t *testing.T, ch <-chan error, desc string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", desc)
		return nil
	}
}

func waitForGroup(t *testing.T, wg *sync.WaitGroup, desc string) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", desc)
	}
}

func waitForPendingWaiters(t *testing.T, h *Hub, s *session, serial string, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for h.pendingSessionCheckWaiters(s, serial) != want {
		if time.Now().After(deadline) {
			t.Fatalf("pending waiters = %d, want %d", h.pendingSessionCheckWaiters(s, serial), want)
		}
		runtime.Gosched()
		time.Sleep(time.Millisecond)
	}
}

func TestCheckInstanceSessionSingleflightCoalescesStampede(t *testing.T) {
	t.Run("standard_validator_200_concurrent", func(t *testing.T) {
		v := newGatedSessionValidator()
		v.blockAll = true
		v.blockOnce = true
		id := ids.New(ids.Instance)
		v.serials[id] = "ser_1"

		owners := &countingGetOwners{Memory: cache.NewMemory()}
		if err := owners.Set(t.Context(), ownerKey(id), "hub-1", time.Hour); err != nil {
			t.Fatal(err)
		}

		h := NewHub(HubConfig{
			Logger:    quiet,
			Instances: v,
			Owners:    owners,
			Self:      "hub-1",
			OwnerTTL:  time.Hour,
		})
		s := &session{
			nodeID:        id,
			certSerial:    "ser_1",
			certExpiresAt: time.Now().Add(time.Hour),
			gen:           "1",
			instance:      true,
			done:          make(chan struct{}),
			cancel:        func() {},
		}
		h.sessions[id] = s

		const callers = 200
		errs := make([]error, callers)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[0] = h.checkInstanceSession(t.Context(), s, false)
		}()
		waitForSignal(t, v.entered, "leader validator entry")

		for i := 1; i < callers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				errs[idx] = h.checkInstanceSession(t.Context(), s, false)
			}(i)
		}
		waitForPendingWaiters(t, h, s, "ser_1", callers-1)

		close(v.release)
		waitForGroup(t, &wg, "200 stampede callers")

		for i, err := range errs {
			if err != nil {
				t.Fatalf("caller %d error = %v, want nil", i, err)
			}
		}
		if got := v.validateCalls.Load(); got != 2 {
			t.Fatalf("ValidateInstanceTunnel calls = %d, want 2 (1 active + 1 linearizable batch)", got)
		}
		if got := owners.getCalls.Load(); got != 2 {
			t.Fatalf("Owners.Get calls = %d, want 2", got)
		}
	})

	t.Run("binding_validator_100_concurrent", func(t *testing.T) {
		base := newGatedSessionValidator()
		base.blockAll = true
		base.blockOnce = true
		id := ids.New(ids.Instance)
		base.serials[id] = "ser_b1"
		v := &gatedBindingSessionValidator{
			gatedSessionValidator: base,
			bindings:              map[string]string{id: "bind-claim-1"},
		}

		h := NewHub(HubConfig{Logger: quiet, Instances: v})
		s := &session{
			nodeID:        id,
			certSerial:    "ser_b1",
			certBinding:   "bind-claim-1",
			certExpiresAt: time.Now().Add(time.Hour),
			gen:           "1",
			instance:      true,
			done:          make(chan struct{}),
			cancel:        func() {},
		}
		h.sessions[id] = s

		const callers = 100
		errs := make([]error, callers)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[0] = h.checkInstanceSession(t.Context(), s, false)
		}()
		waitForSignal(t, base.entered, "binding leader entry")

		for i := 1; i < callers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				errs[idx] = h.checkInstanceSession(t.Context(), s, false)
			}(i)
		}
		waitForPendingWaiters(t, h, s, "ser_b1", callers-1)

		close(base.release)
		waitForGroup(t, &wg, "100 binding stampede callers")

		for i, err := range errs {
			if err != nil {
				t.Fatalf("caller %d error = %v, want nil", i, err)
			}
		}
		if got := base.bindingCalls.Load(); got != 2 {
			t.Fatalf("ValidateInstanceTunnelWithBinding calls = %d, want 2", got)
		}
	})
}

func TestCheckInstanceSessionLinearizableRevocation(t *testing.T) {
	t.Run("revocation_while_active_flight_blocked_in_owners_get", func(t *testing.T) {
		v := newGatedSessionValidator()
		id := ids.New(ids.Instance)
		v.serials[id] = "ser_1"

		owners := &countingGetOwners{
			Memory:  cache.NewMemory(),
			block:   true,
			entered: make(chan struct{}, 4),
			release: make(chan struct{}),
		}
		if err := owners.Set(t.Context(), ownerKey(id), "hub-1", time.Hour); err != nil {
			t.Fatal(err)
		}

		var cancelCount atomic.Int64
		h := NewHub(HubConfig{
			Logger:    quiet,
			Instances: v,
			Owners:    owners,
			Self:      "hub-1",
			OwnerTTL:  time.Hour,
		})
		s := &session{
			nodeID:        id,
			certSerial:    "ser_1",
			certExpiresAt: time.Now().Add(time.Hour),
			gen:           "1",
			instance:      true,
			done:          make(chan struct{}),
			cancel:        func() { cancelCount.Add(1) },
		}
		h.sessions[id] = s

		errA := make(chan error, 1)
		go func() { errA <- h.checkInstanceSession(t.Context(), s, false) }()
		waitForSignal(t, owners.entered, "caller A Owners.Get entry")

		v.instanceRecorder.mu.Lock()
		v.serials[id] = "ser_revoked"
		v.instanceRecorder.mu.Unlock()

		const lateCallers = 20
		lateErrs := make([]error, lateCallers)
		var wg sync.WaitGroup
		for i := range lateCallers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				lateErrs[idx] = h.checkInstanceSession(t.Context(), s, false)
			}(i)
		}
		waitForPendingWaiters(t, h, s, "ser_1", lateCallers)

		owners.mu.Lock()
		owners.block = false
		owners.mu.Unlock()
		close(owners.release)

		if err := waitForError(t, errA, "caller A result"); err != nil {
			t.Fatalf("caller A (started before revocation) err = %v, want nil", err)
		}
		waitForGroup(t, &wg, "post-revocation callers")
		for i, err := range lateErrs {
			if !errors.Is(err, errInstanceSessionStale) {
				t.Fatalf("post-revocation caller %d err = %v, want errInstanceSessionStale", i, err)
			}
		}
		if got := v.validateCalls.Load(); got != 2 {
			t.Fatalf("ValidateInstanceTunnel calls = %d, want 2 (1 pre-revocation + 1 post-revocation batch)", got)
		}
		if got := owners.getCalls.Load(); got != 1 {
			t.Fatalf("Owners.Get calls = %d, want 1 (post-revocation batch must fail in validator)", got)
		}
		if got := cancelCount.Load(); got != 1 {
			t.Fatalf("session cancel calls = %d, want 1", got)
		}
	})

	t.Run("revocation_mid_validator_flight_never_leaks_to_post_revocation_caller", func(t *testing.T) {
		v := newGatedSessionValidator()
		v.blockAll = true
		v.blockOnce = true
		v.returnNilFor[1] = true
		id := ids.New(ids.Instance)
		v.serials[id] = "ser_1"

		var cancelCount atomic.Int64
		h := NewHub(HubConfig{Logger: quiet, Instances: v})
		s := &session{
			nodeID:        id,
			certSerial:    "ser_1",
			certExpiresAt: time.Now().Add(time.Hour),
			gen:           "1",
			instance:      true,
			done:          make(chan struct{}),
			cancel:        func() { cancelCount.Add(1) },
		}
		h.sessions[id] = s

		errA := make(chan error, 1)
		go func() { errA <- h.checkInstanceSession(t.Context(), s, false) }()
		waitForSignal(t, v.entered, "caller A validator entry")

		v.instanceRecorder.mu.Lock()
		v.serials[id] = "ser_revoked"
		v.instanceRecorder.mu.Unlock()

		errB := make(chan error, 1)
		go func() { errB <- h.checkInstanceSession(t.Context(), s, false) }()
		waitForPendingWaiters(t, h, s, "ser_1", 1)

		close(v.release)
		if err := waitForError(t, errA, "caller A result"); err != nil {
			t.Fatalf("caller A err = %v, want nil", err)
		}
		if err := waitForError(t, errB, "caller B result"); !errors.Is(err, errInstanceSessionStale) {
			t.Fatalf("caller B (started after revocation) err = %v, want errInstanceSessionStale", err)
		}
		if got := v.validateCalls.Load(); got != 2 {
			t.Fatalf("ValidateInstanceTunnel calls = %d, want 2", got)
		}
		if got := cancelCount.Load(); got != 1 {
			t.Fatalf("session cancel calls = %d, want 1", got)
		}
	})
}

func TestCheckInstanceSessionSingleflightCanceledCallerDoesNotPoisonWaiters(t *testing.T) {
	t.Run("canceled_leader_unblocks_pending_waiters_without_canceling_session", func(t *testing.T) {
		v := newGatedSessionValidator()
		v.blockAll = true
		v.blockOnce = true
		id := ids.New(ids.Instance)
		v.serials[id] = "ser_1"

		owners := &countingGetOwners{Memory: cache.NewMemory()}
		if err := owners.Set(t.Context(), ownerKey(id), "hub-1", time.Hour); err != nil {
			t.Fatal(err)
		}

		var canceled atomic.Int64
		h := NewHub(HubConfig{
			Logger:    quiet,
			Instances: v,
			Owners:    owners,
			Self:      "hub-1",
			OwnerTTL:  time.Hour,
		})
		s := &session{
			nodeID:        id,
			certSerial:    "ser_1",
			certExpiresAt: time.Now().Add(time.Hour),
			gen:           "1",
			instance:      true,
			done:          make(chan struct{}),
			cancel:        func() { canceled.Add(1) },
		}
		h.sessions[id] = s

		leaderCtx, leaderCancel := context.WithCancel(t.Context())
		leaderErr := make(chan error, 1)
		go func() {
			leaderErr <- h.checkInstanceSession(leaderCtx, s, false)
		}()
		waitForSignal(t, v.entered, "leader validator entry")

		const waiters = 20
		waiterErrs := make([]error, waiters)
		var wg sync.WaitGroup
		for i := range waiters {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				waiterErrs[idx] = h.checkInstanceSession(t.Context(), s, false)
			}(i)
		}
		waitForPendingWaiters(t, h, s, "ser_1", waiters)

		leaderCancel()
		if err := waitForError(t, leaderErr, "canceled leader result"); !errors.Is(err, context.Canceled) || errors.Is(err, ErrNodeOffline) {
			t.Fatalf("leader err = %v, want context.Canceled", err)
		}
		waitForSignal(t, v.ctxDone, "solo leader flight ctx cancel")

		waitForGroup(t, &wg, "promoted pending waiters")
		for i, err := range waiterErrs {
			if err != nil {
				t.Fatalf("waiter %d error = %v, want nil", i, err)
			}
		}
		if got := v.validateCalls.Load(); got != 2 {
			t.Fatalf("ValidateInstanceTunnel calls = %d, want 2 (canceled leader + promoted pending batch)", got)
		}
		if got := owners.getCalls.Load(); got != 1 {
			t.Fatalf("Owners.Get calls = %d, want 1", got)
		}
		if canceled.Load() != 0 {
			t.Fatalf("session cancel called %d times, want 0", canceled.Load())
		}
	})

	t.Run("all_pending_waiters_canceled_skips_second_rpc", func(t *testing.T) {
		v := newGatedSessionValidator()
		v.blockAll = true
		v.blockOnce = true
		id := ids.New(ids.Instance)
		v.serials[id] = "ser_1"

		h := NewHub(HubConfig{Logger: quiet, Instances: v})
		s := &session{
			nodeID:        id,
			certSerial:    "ser_1",
			certExpiresAt: time.Now().Add(time.Hour),
			gen:           "1",
			instance:      true,
			done:          make(chan struct{}),
			cancel:        func() {},
		}
		h.sessions[id] = s

		errA := make(chan error, 1)
		go func() { errA <- h.checkInstanceSession(t.Context(), s, false) }()
		waitForSignal(t, v.entered, "caller A entry")

		bCtx, bCancel := context.WithCancel(t.Context())
		errB := make(chan error, 1)
		go func() { errB <- h.checkInstanceSession(bCtx, s, false) }()
		waitForPendingWaiters(t, h, s, "ser_1", 1)

		bCancel()
		if err := waitForError(t, errB, "canceled pending waiter result"); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled pending waiter err = %v, want context.Canceled", err)
		}
		waitForPendingWaiters(t, h, s, "ser_1", 0)

		close(v.release)
		if err := waitForError(t, errA, "caller A result"); err != nil {
			t.Fatalf("caller A err = %v, want nil", err)
		}
		if got := v.validateCalls.Load(); got != 1 {
			t.Fatalf("ValidateInstanceTunnel calls = %d, want 1 (abandoned pending batch skipped)", got)
		}
	})

	t.Run("one_canceled_waiter_in_shared_active_batch_does_not_poison_siblings", func(t *testing.T) {
		v := newGatedSessionValidator()
		v.blockAll = true
		id := ids.New(ids.Instance)
		v.serials[id] = "ser_1"

		h := NewHub(HubConfig{Logger: quiet, Instances: v})
		s := &session{
			nodeID:        id,
			certSerial:    "ser_1",
			certExpiresAt: time.Now().Add(time.Hour),
			gen:           "1",
			instance:      true,
			done:          make(chan struct{}),
			cancel:        func() {},
		}
		h.sessions[id] = s

		errLeader := make(chan error, 1)
		go func() { errLeader <- h.checkInstanceSession(t.Context(), s, false) }()
		waitForSignal(t, v.entered, "first flight entry")

		batchRelease := make(chan struct{})
		c1Ctx, c1Cancel := context.WithCancel(t.Context())
		errC1 := make(chan error, 1)
		errC2 := make(chan error, 1)
		go func() { errC1 <- h.checkInstanceSession(c1Ctx, s, false) }()
		go func() { errC2 <- h.checkInstanceSession(t.Context(), s, false) }()
		waitForPendingWaiters(t, h, s, "ser_1", 2)

		v.mu.Lock()
		firstRelease := v.release
		v.release = batchRelease
		v.mu.Unlock()
		close(firstRelease)

		if err := waitForError(t, errLeader, "first flight result"); err != nil {
			t.Fatalf("first flight err = %v", err)
		}
		waitForSignal(t, v.entered, "shared batch active entry")

		c1Cancel()
		if err := waitForError(t, errC1, "canceled sibling c1 result"); !errors.Is(err, context.Canceled) {
			t.Fatalf("c1 err = %v, want context.Canceled", err)
		}
		select {
		case <-v.ctxDone:
			t.Fatal("canceling one waiter poisoned shared active batch ctx")
		default:
		}
		close(batchRelease)
		if err := waitForError(t, errC2, "surviving sibling c2 result"); err != nil {
			t.Fatalf("c2 err = %v, want nil", err)
		}
	})
}

func TestCheckInstanceSessionSingleflightErrorCancelOnceAndNoNegativeCaching(t *testing.T) {
	v := newGatedSessionValidator()
	v.blockAll = true
	v.blockOnce = true
	id := ids.New(ids.Instance)
	v.serials[id] = "ser_other"

	var cancelCount atomic.Int64
	h := NewHub(HubConfig{Logger: quiet, Instances: v})
	s := &session{
		nodeID:        id,
		certSerial:    "ser_1",
		certExpiresAt: time.Now().Add(time.Hour),
		gen:           "1",
		instance:      true,
		done:          make(chan struct{}),
		cancel:        func() { cancelCount.Add(1) },
	}
	h.sessions[id] = s

	const callers = 50
	errs := make([]error, callers)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		errs[0] = h.checkInstanceSession(t.Context(), s, false)
	}()
	waitForSignal(t, v.entered, "leader validator entry")

	for i := 1; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = h.checkInstanceSession(t.Context(), s, false)
		}(i)
	}
	waitForPendingWaiters(t, h, s, "ser_1", callers-1)

	close(v.release)
	waitForGroup(t, &wg, "50 error callers")

	for i, err := range errs {
		if !errors.Is(err, errInstanceSessionStale) {
			t.Fatalf("caller %d err = %v, want errInstanceSessionStale", i, err)
		}
	}
	if got := v.validateCalls.Load(); got != 2 {
		t.Fatalf("ValidateInstanceTunnel calls = %d, want 2", got)
	}
	if got := cancelCount.Load(); got != 2 {
		t.Fatalf("session cancel called %d times across 2 flights (50 callers), want 2", got)
	}

	v.instanceRecorder.mu.Lock()
	v.serials[id] = "ser_1"
	v.instanceRecorder.mu.Unlock()

	if err := h.checkInstanceSession(t.Context(), s, false); err != nil {
		t.Fatalf("post-recovery checkInstanceSession err = %v, want nil", err)
	}
	if got := v.validateCalls.Load(); got != 3 {
		t.Fatalf("ValidateInstanceTunnel calls after recovery = %d, want 3", got)
	}
}

func TestCheckInstanceSessionSingleflightSessionAndTenantIsolation(t *testing.T) {
	v := newGatedSessionValidator()
	idA, idB := ids.New(ids.Instance), ids.New(ids.Instance)
	v.serials[idA] = "ser_A"
	v.serials[idB] = "ser_revoked"
	v.blockMap[idA] = true

	h := NewHub(HubConfig{Logger: quiet, Instances: v})
	sA1 := &session{
		nodeID:        idA,
		certSerial:    "ser_A",
		certExpiresAt: time.Now().Add(time.Hour),
		gen:           "1",
		instance:      true,
		done:          make(chan struct{}),
		cancel:        func() {},
	}
	sA2 := &session{
		nodeID:        idA,
		certSerial:    "ser_A",
		certExpiresAt: time.Now().Add(time.Hour),
		gen:           "1",
		instance:      true,
		done:          make(chan struct{}),
		cancel:        func() {},
	}
	sB := &session{
		nodeID:        idB,
		certSerial:    "ser_B",
		certExpiresAt: time.Now().Add(time.Hour),
		gen:           "1",
		instance:      true,
		done:          make(chan struct{}),
		cancel:        func() {},
	}
	h.sessions[idA] = sA1
	h.sessions[idB] = sB

	errA1 := make(chan error, 1)
	go func() { errA1 <- h.checkInstanceSession(t.Context(), sA1, false) }()
	waitForSignal(t, v.entered, "sA1 validator entry")

	if err := h.checkInstanceSession(t.Context(), sB, false); !errors.Is(err, errInstanceSessionStale) {
		t.Fatalf("sB err = %v, want errInstanceSessionStale", err)
	}

	errA2 := make(chan error, 1)
	go func() { errA2 <- h.checkInstanceSession(t.Context(), sA2, false) }()
	waitForSignal(t, v.entered, "sA2 independent flight entry")

	close(v.release)
	if err := waitForError(t, errA1, "sA1 result"); err != nil {
		t.Fatalf("sA1 err = %v, want nil", err)
	}
	if err := waitForError(t, errA2, "sA2 result"); !errors.Is(err, errInstanceSessionStale) {
		t.Fatalf("sA2 err = %v, want errInstanceSessionStale", err)
	}
	if got := v.validateCalls.Load(); got != 3 {
		t.Fatalf("ValidateInstanceTunnel calls = %d, want 3 (sA1, sB, sA2)", got)
	}
}

func TestCheckInstanceSessionSingleflightInvalidationFencing(t *testing.T) {
	t.Run("replacement_serial_mid_flight", func(t *testing.T) {
		v := newGatedSessionValidator()
		v.blockAll = true
		v.blockOnce = true
		id := ids.New(ids.Instance)
		v.serials[id] = "ser_old"

		h := NewHub(HubConfig{Logger: quiet, Instances: v})
		s := &session{
			nodeID:        id,
			certSerial:    "ser_old",
			certExpiresAt: time.Now().Add(time.Hour),
			gen:           "1",
			instance:      true,
			done:          make(chan struct{}),
			cancel:        func() {},
		}
		h.sessions[id] = s

		const callers = 10
		errs := make([]error, callers)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[0] = h.checkInstanceSession(t.Context(), s, false)
		}()
		waitForSignal(t, v.entered, "leader validator entry")

		for i := 1; i < callers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				errs[idx] = h.checkInstanceSession(t.Context(), s, false)
			}(i)
		}
		waitForPendingWaiters(t, h, s, "ser_old", callers-1)

		if !s.setReplacement("ser_new") {
			t.Fatal("setReplacement returned false")
		}
		close(v.release)
		waitForGroup(t, &wg, "replacement mid-flight callers")

		for i, err := range errs {
			if !errors.Is(err, errInstanceSessionStale) {
				t.Fatalf("caller %d err = %v, want errInstanceSessionStale after mid-flight replacement", i, err)
			}
		}
	})

	t.Run("replacement_serial_mid_flight_error_preserves_renewal_grace", func(t *testing.T) {
		v := newGatedSessionValidator()
		v.blockAll = true
		v.blockOnce = true
		id := ids.New(ids.Instance)
		v.serials[id] = "ser_new"

		var cancelCount atomic.Int64
		h := NewHub(HubConfig{Logger: quiet, Instances: v})
		s := &session{
			nodeID:        id,
			certSerial:    "ser_old",
			certExpiresAt: time.Now().Add(time.Hour),
			gen:           "1",
			instance:      true,
			done:          make(chan struct{}),
			cancel:        func() { cancelCount.Add(1) },
		}
		h.sessions[id] = s

		const callers = 10
		errs := make([]error, callers)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[0] = h.checkInstanceSession(t.Context(), s, false)
		}()
		waitForSignal(t, v.entered, "leader validator entry")

		for i := 1; i < callers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				errs[idx] = h.checkInstanceSession(t.Context(), s, false)
			}(i)
		}
		waitForPendingWaiters(t, h, s, "ser_old", callers-1)

		if !s.setReplacement("ser_new") {
			t.Fatal("setReplacement returned false")
		}
		close(v.release)
		waitForGroup(t, &wg, "replacement error callers")

		for i, err := range errs {
			if !errors.Is(err, errInstanceSessionStale) {
				t.Fatalf("caller %d err = %v, want errInstanceSessionStale", i, err)
			}
		}
		if got := cancelCount.Load(); got != 0 {
			t.Fatalf("old serial validation failure canceled renewed session %d times, want 0", got)
		}
	})

	t.Run("session_replaced_in_hub_mid_flight", func(t *testing.T) {
		v := newGatedSessionValidator()
		v.blockAll = true
		id := ids.New(ids.Instance)
		v.serials[id] = "ser_1"

		h := NewHub(HubConfig{Logger: quiet, Instances: v})
		s1 := &session{
			nodeID:        id,
			certSerial:    "ser_1",
			certExpiresAt: time.Now().Add(time.Hour),
			gen:           "1",
			instance:      true,
			done:          make(chan struct{}),
			cancel:        func() {},
		}
		s2 := &session{
			nodeID:        id,
			certSerial:    "ser_1",
			certExpiresAt: time.Now().Add(time.Hour),
			gen:           "2",
			instance:      true,
			done:          make(chan struct{}),
			cancel:        func() {},
		}
		h.sessions[id] = s1

		errCh := make(chan error, 1)
		go func() { errCh <- h.checkInstanceSession(t.Context(), s1, false) }()
		waitForSignal(t, v.entered, "s1 validator entry")

		h.mu.Lock()
		h.sessions[id] = s2
		h.mu.Unlock()
		close(v.release)

		if err := waitForError(t, errCh, "s1 swap result"); !errors.Is(err, errInstanceSessionStale) {
			t.Fatalf("s1 err = %v, want errInstanceSessionStale after session swap", err)
		}
	})

	t.Run("session_done_cancels_inflight_check_and_waiters", func(t *testing.T) {
		v := newGatedSessionValidator()
		v.blockAll = true
		id := ids.New(ids.Instance)
		v.serials[id] = "ser_1"

		h := NewHub(HubConfig{Logger: quiet, Instances: v})
		s := &session{
			nodeID:        id,
			certSerial:    "ser_1",
			certExpiresAt: time.Now().Add(time.Hour),
			gen:           "1",
			instance:      true,
			done:          make(chan struct{}),
			cancel:        func() {},
		}
		h.sessions[id] = s

		errCh := make(chan error, 1)
		go func() { errCh <- h.checkInstanceSession(t.Context(), s, false) }()
		waitForSignal(t, v.entered, "s validator entry")

		close(s.done)
		if err := waitForError(t, errCh, "waiter unblock on s.done"); !errors.Is(err, errInstanceSessionStale) {
			t.Fatalf("err = %v, want errInstanceSessionStale", err)
		}
		waitForSignal(t, v.ctxDone, "in-flight validator ctx cancel on s.done")
	})

	t.Run("post_flight_revocation_detected_immediately_without_stale_cache", func(t *testing.T) {
		v := newGatedSessionValidator()
		id := ids.New(ids.Instance)
		v.serials[id] = "ser_1"

		var canceled atomic.Bool
		h := NewHub(HubConfig{Logger: quiet, Instances: v})
		s := &session{
			nodeID:        id,
			certSerial:    "ser_1",
			certExpiresAt: time.Now().Add(time.Hour),
			gen:           "1",
			instance:      true,
			done:          make(chan struct{}),
			cancel:        func() { canceled.Store(true) },
		}
		h.sessions[id] = s

		if err := h.checkInstanceSession(t.Context(), s, false); err != nil {
			t.Fatalf("initial check err = %v", err)
		}
		v.instanceRecorder.mu.Lock()
		v.serials[id] = "ser_revoked"
		v.instanceRecorder.mu.Unlock()

		if err := h.checkInstanceSession(t.Context(), s, false); !errors.Is(err, errInstanceSessionStale) {
			t.Fatalf("post-revocation check err = %v, want errInstanceSessionStale", err)
		}
		if !canceled.Load() {
			t.Fatal("session was not canceled on post-revocation check")
		}
		if got := v.validateCalls.Load(); got != 2 {
			t.Fatalf("validateCalls = %d, want 2", got)
		}
	})
}

func TestWatchInstanceAndControlStreamPreserveRenewalGrace(t *testing.T) {
	t.Run("watchInstance_continues_after_mid_flight_replacement_then_cancels_on_new_serial_revocation", func(t *testing.T) {
		v := newGatedSessionValidator()
		v.blockAll = true
		v.blockOnce = true
		id := ids.New(ids.Instance)
		v.serials[id] = "ser_new"

		watchCtx, watchCancel := context.WithCancel(t.Context())
		defer watchCancel()

		var cancelCount atomic.Int64
		h := NewHub(HubConfig{
			Logger:    quiet,
			Instances: v,
			OwnerTTL:  30 * time.Millisecond,
		})
		s := &session{
			nodeID:        id,
			certSerial:    "ser_old",
			certExpiresAt: time.Now().Add(time.Hour),
			gen:           "1",
			instance:      true,
			done:          make(chan struct{}),
			cancel: func() {
				cancelCount.Add(1)
				watchCancel()
			},
		}
		h.sessions[id] = s

		done := h.watchInstance(watchCtx, s)
		waitForSignal(t, v.entered, "watchInstance first tick entry")

		if !s.setReplacement("ser_new") {
			t.Fatal("setReplacement returned false")
		}
		close(v.release)

		deadline := time.Now().Add(2 * time.Second)
		for v.validateCalls.Load() < 3 {
			if time.Now().After(deadline) {
				t.Fatalf("watchInstance stopped after mid-flight replacement; validateCalls=%d cancelCount=%d", v.validateCalls.Load(), cancelCount.Load())
			}
			time.Sleep(5 * time.Millisecond)
		}
		if got := cancelCount.Load(); got != 0 {
			t.Fatalf("watchInstance canceled renewed session %d times, want 0", got)
		}

		v.instanceRecorder.mu.Lock()
		v.serials[id] = "ser_revoked"
		v.instanceRecorder.mu.Unlock()

		waitForSignal(t, done, "watchInstance exit after new serial revocation")
		if got := cancelCount.Load(); got == 0 {
			t.Fatal("watchInstance did not cancel session after replacement serial was revoked")
		}
	})

	t.Run("watchInstance_cancels_immediately_on_cert_expiry_even_with_replacement", func(t *testing.T) {
		v := newGatedSessionValidator()
		v.blockAll = true
		v.blockOnce = true
		id := ids.New(ids.Instance)
		v.serials[id] = "ser_new"

		watchCtx, watchCancel := context.WithCancel(t.Context())
		defer watchCancel()

		var cancelCount atomic.Int64
		h := NewHub(HubConfig{
			Logger:    quiet,
			Instances: v,
			OwnerTTL:  30 * time.Millisecond,
		})
		s := &session{
			nodeID:        id,
			certSerial:    "ser_old",
			certExpiresAt: time.Now().Add(25 * time.Millisecond),
			gen:           "1",
			instance:      true,
			done:          make(chan struct{}),
			cancel: func() {
				cancelCount.Add(1)
				watchCancel()
			},
		}
		h.sessions[id] = s

		done := h.watchInstance(watchCtx, s)
		waitForSignal(t, v.entered, "watchInstance cert expiry entry")
		if !s.setReplacement("ser_new") {
			t.Fatal("setReplacement returned false")
		}
		time.Sleep(35 * time.Millisecond)
		close(v.release)

		waitForSignal(t, done, "watchInstance exit on expired cert")
		if got := cancelCount.Load(); got == 0 {
			t.Fatal("watchInstance did not cancel session when certificate expired")
		}
	})

	t.Run("control_stream_recv_continues_after_mid_flight_replacement", func(t *testing.T) {
		p := startPlatform(t)
		v := newGatedSessionValidator()
		v.instanceRecorder = p.instances
		p.hub.cfg.Instances = v

		id := ids.New(ids.Instance)
		e := p.enrollInstance(t, id)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		_, ctl := connectTunnel(ctx, t, p.hubAddr, e)
		waitFor(t, p.instances.connected, "instance connected")

		p.hub.mu.RLock()
		s := p.hub.sessions[id]
		p.hub.mu.RUnlock()
		if s == nil {
			t.Fatal("missing hub session")
		}

		v.mu.Lock()
		v.blockAll = true
		v.blockOnce = true
		v.mu.Unlock()
		v.instanceRecorder.mu.Lock()
		v.serials[id] = "ser_new"
		v.instanceRecorder.mu.Unlock()

		if err := ctl.Send(&tunnelv1.AgentMessage{
			Payload: &tunnelv1.AgentMessage_NodeInfo{NodeInfo: &tunnelv1.NodeInfo{}},
		}); err != nil {
			t.Fatalf("send NodeInfo: %v", err)
		}
		waitForSignal(t, v.entered, "control stream checkInstanceSession entry")

		if !s.setReplacement("ser_new") {
			t.Fatal("setReplacement returned false")
		}
		close(v.release)

		if err := ctl.Send(&tunnelv1.AgentMessage{
			Payload: &tunnelv1.AgentMessage_Heartbeat{Heartbeat: &tunnelv1.Heartbeat{}},
		}); err != nil {
			t.Fatalf("send Heartbeat after mid-flight replacement: %v", err)
		}

		select {
		case <-s.done:
			t.Fatal("control stream prematurely closed session during renewal grace")
		case <-time.After(100 * time.Millisecond):
		}

		recvDone := make(chan error, 1)
		go func() {
			_, err := ctl.Recv()
			recvDone <- err
		}()
		s.cancel()
		err := waitForError(t, recvDone, "control stream close after explicit cancel")
		if status.Code(err) != codes.Aborted {
			t.Fatalf("control stream close code = %v, want Aborted (not PermissionDenied)", err)
		}
	})
}

func TestCheckInstanceSessionKeepAliveBypassesReadCoalescing(t *testing.T) {
	v := newGatedSessionValidator()
	id := ids.New(ids.Instance)
	v.serials[id] = "ser_1"
	v.blockAll = true

	owners := &countingGetOwners{Memory: cache.NewMemory()}
	if err := owners.Set(t.Context(), ownerKey(id), "hub-1", time.Hour); err != nil {
		t.Fatal(err)
	}

	h := NewHub(HubConfig{
		Logger:    quiet,
		Instances: v,
		Owners:    owners,
		Self:      "hub-1",
		OwnerTTL:  time.Hour,
	})
	s := &session{
		nodeID:        id,
		certSerial:    "ser_1",
		certExpiresAt: time.Now().Add(time.Hour),
		gen:           "1",
		instance:      true,
		done:          make(chan struct{}),
		cancel:        func() {},
	}
	h.sessions[id] = s

	readErr := make(chan error, 1)
	go func() { readErr <- h.checkInstanceSession(t.Context(), s, false) }()
	waitForSignal(t, v.entered, "read check entry")

	v.mu.Lock()
	v.blockAll = false
	v.mu.Unlock()

	if err := h.checkInstanceSession(t.Context(), s, true); err != nil {
		t.Fatalf("keepAlive check err = %v, want nil", err)
	}
	if got := owners.compareExpireCalls.Load(); got != 1 {
		t.Fatalf("CompareAndExpire calls = %d, want 1", got)
	}

	close(v.release)
	if err := waitForError(t, readErr, "read check result"); err != nil {
		t.Fatalf("read check err = %v, want nil", err)
	}
	if got := owners.getCalls.Load(); got != 1 {
		t.Fatalf("Owners.Get calls = %d, want 1", got)
	}
	if got := v.validateCalls.Load(); got != 2 {
		t.Fatalf("ValidateInstanceTunnel calls = %d, want 2 (1 read + 1 keepAlive)", got)
	}
}

func TestCheckInstanceSessionSingleflightZeroGoroutineLeak(t *testing.T) {
	runtime.GC()
	baseline := runtime.NumGoroutine()

	v := newGatedSessionValidator()
	id := ids.New(ids.Instance)
	v.serials[id] = "ser_1"

	h := NewHub(HubConfig{Logger: quiet, Instances: v})
	s := &session{
		nodeID:        id,
		certSerial:    "ser_1",
		certExpiresAt: time.Now().Add(time.Hour),
		gen:           "1",
		instance:      true,
		done:          make(chan struct{}),
		cancel:        func() {},
	}
	h.sessions[id] = s

	for range 20 {
		var wg sync.WaitGroup
		for range 32 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_ = h.checkInstanceSession(t.Context(), s, false)
			}()
		}
		waitForGroup(t, &wg, "goroutine leak wave")
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		runtime.GC()
		if runtime.NumGoroutine() <= baseline+2 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutine leak: baseline=%d current=%d", baseline, runtime.NumGoroutine())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
