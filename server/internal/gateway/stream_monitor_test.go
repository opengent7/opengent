package gateway

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type slowStreamMonitorAuthorizer struct {
	mu              sync.Mutex
	delay           time.Duration
	hangUntilDone   bool
	blockUntil      <-chan struct{}
	reauthCalls     int
	inFlight        int
	peakConcurrency int
}

func (*slowStreamMonitorAuthorizer) AuthorizeToken(context.Context, string, string, bool) (Route, error) {
	return Route{}, nil
}

func (*slowStreamMonitorAuthorizer) AuthorizeTicket(context.Context, string, string, bool) (Route, error) {
	return Route{}, nil
}

func (*slowStreamMonitorAuthorizer) AuthorizePreviewTicket(context.Context, string, string, int, bool) (Route, error) {
	return Route{}, nil
}

func (*slowStreamMonitorAuthorizer) AuthorizeSession(context.Context, string, string, string, bool) (Route, error) {
	return Route{}, nil
}

func (a *slowStreamMonitorAuthorizer) ReauthorizeSession(ctx context.Context, userID, sessionID, instanceID string) (Route, error) {
	a.mu.Lock()
	a.reauthCalls++
	a.inFlight++
	if a.inFlight > a.peakConcurrency {
		a.peakConcurrency = a.inFlight
	}
	delay := a.delay
	hangUntilDone := a.hangUntilDone
	blockUntil := a.blockUntil
	a.mu.Unlock()

	defer func() {
		a.mu.Lock()
		a.inFlight--
		a.mu.Unlock()
	}()

	if blockUntil != nil {
		<-blockUntil
	} else if hangUntilDone {
		<-ctx.Done()
		return Route{}, ctx.Err()
	} else if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return Route{}, ctx.Err()
		}
	}

	return Route{InstanceID: instanceID, UserID: userID, SessionID: sessionID}, nil
}

func (a *slowStreamMonitorAuthorizer) stats() (calls, peak int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reauthCalls, a.peakConcurrency
}

func (a *slowStreamMonitorAuthorizer) inFlightCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.inFlight
}

func TestStreamMonitorBacklogDeadlineFailClosed(t *testing.T) {
	t.Run("slow_auth_backlog_waves_share_due_deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const (
				n        = 40
				interval = 10 * time.Second
			)
			authz := &slowStreamMonitorAuthorizer{delay: 3 * time.Second}
			m := &streamMonitor{
				interval:   interval,
				authorizer: authz,
				logMsg:     "closing unauthorized instance stream",
			}

			ctxs := make([]context.Context, n)
			unregs := make([]func(), n)
			cancels := make([]context.CancelCauseFunc, n)
			for i := range n {
				ctxs[i], cancels[i] = context.WithCancelCause(t.Context())
				route := Route{
					InstanceID: fmt.Sprintf("ins_%026d", i),
					UserID:     "usr_1",
					SessionID:  fmt.Sprintf("ses_%d", i),
				}
				unregs[i] = m.register(ctxs[i], cancels[i], route)
			}
			defer func() {
				for i := range n {
					unregs[i]()
					cancels[i](nil)
				}
			}()
			synctest.Wait()

			time.Sleep(interval + routeRecheckTimeout)
			synctest.Wait()

			calls, peak := authz.stats()
			if peak != streamMonitorMaxWorkers {
				t.Fatalf("peakConcurrency = %d, want %d", peak, streamMonitorMaxWorkers)
			}
			if calls != 2*streamMonitorMaxWorkers {
				t.Fatalf("reauthCalls = %d, want %d (waves 1 and 2 only)", calls, 2*streamMonitorMaxWorkers)
			}

			var alive, canceled int
			for i, ctx := range ctxs {
				if ctx.Err() == nil {
					alive++
					continue
				}
				var revoked *streamRevokedError
				if !errors.As(context.Cause(ctx), &revoked) || !errors.Is(revoked.err, context.DeadlineExceeded) {
					t.Fatalf("stream #%d cause = %v, want streamRevokedError(DeadlineExceeded)", i, context.Cause(ctx))
				}
				canceled++
			}
			wantAlive := streamMonitorMaxWorkers
			wantCanceled := n - streamMonitorMaxWorkers
			if alive != wantAlive || canceled != wantCanceled {
				t.Fatalf("backlog result: alive=%d (want %d), canceled=%d (want %d)", alive, wantAlive, canceled, wantCanceled)
			}
		})
	})

	t.Run("hanging_auth_backlog_fails_all_streams_within_deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const (
				n        = 40
				interval = 10 * time.Second
			)
			authz := &slowStreamMonitorAuthorizer{hangUntilDone: true}
			m := &streamMonitor{
				interval:   interval,
				authorizer: authz,
				logMsg:     "closing unauthorized instance stream",
			}

			ctxs := make([]context.Context, n)
			unregs := make([]func(), n)
			cancels := make([]context.CancelCauseFunc, n)
			for i := range n {
				ctxs[i], cancels[i] = context.WithCancelCause(t.Context())
				route := Route{
					InstanceID: fmt.Sprintf("ins_%026d", i),
					UserID:     "usr_1",
					SessionID:  fmt.Sprintf("ses_%d", i),
				}
				unregs[i] = m.register(ctxs[i], cancels[i], route)
			}
			defer func() {
				for i := range n {
					unregs[i]()
					cancels[i](nil)
				}
			}()
			synctest.Wait()

			time.Sleep(interval + routeRecheckTimeout)
			synctest.Wait()

			calls, peak := authz.stats()
			if peak != streamMonitorMaxWorkers {
				t.Fatalf("peakConcurrency = %d, want %d", peak, streamMonitorMaxWorkers)
			}
			if calls != streamMonitorMaxWorkers {
				t.Fatalf("reauthCalls = %d, want %d (overdue queued streams must not call authorizer)", calls, streamMonitorMaxWorkers)
			}
			for i, ctx := range ctxs {
				if ctx.Err() == nil {
					t.Fatalf("stream #%d still alive past bounded deadline", i)
				}
				var revoked *streamRevokedError
				if !errors.As(context.Cause(ctx), &revoked) || !errors.Is(revoked.err, context.DeadlineExceeded) {
					t.Fatalf("stream #%d cause = %v, want streamRevokedError(DeadlineExceeded)", i, context.Cause(ctx))
				}
			}
		})
	})

	t.Run("authorizer_ignoring_timeout_still_fails_closed", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			n    int
		}{
			{name: "single_stream", n: 1},
			{name: "backlog_exceeds_workers", n: 40},
		} {
			t.Run(tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					const interval = 10 * time.Second
					release := make(chan struct{})
					var releaseOnce sync.Once
					unblock := func() { releaseOnce.Do(func() { close(release) }) }

					var onSuccessCalls atomic.Int64
					authz := &slowStreamMonitorAuthorizer{blockUntil: release}
					m := &streamMonitor{
						interval:   interval,
						authorizer: authz,
						logMsg:     "closing unauthorized instance stream",
						onSuccess: func(Route) {
							onSuccessCalls.Add(1)
						},
					}

					ctxs := make([]context.Context, tc.n)
					unregs := make([]func(), tc.n)
					cancels := make([]context.CancelCauseFunc, tc.n)
					for i := range tc.n {
						ctxs[i], cancels[i] = context.WithCancelCause(t.Context())
						route := Route{
							InstanceID: fmt.Sprintf("ins_%026d", i),
							UserID:     "usr_1",
							SessionID:  fmt.Sprintf("ses_%d", i),
						}
						unregs[i] = m.register(ctxs[i], cancels[i], route)
					}
					defer func() {
						for i := range tc.n {
							unregs[i]()
							cancels[i](nil)
						}
						unblock()
						synctest.Wait()
					}()
					synctest.Wait()

					time.Sleep(interval + routeRecheckTimeout)
					synctest.Wait()

					wantWorkers := min(tc.n, streamMonitorMaxWorkers)
					calls, peak := authz.stats()
					if peak != wantWorkers {
						t.Fatalf("peakConcurrency = %d, want %d", peak, wantWorkers)
					}
					if calls != wantWorkers {
						t.Fatalf("reauthCalls = %d, want %d", calls, wantWorkers)
					}
					if active := authz.inFlightCount(); active != wantWorkers {
						t.Fatalf("inFlight = %d, want %d (workers should still be blocked in authorizer)", active, wantWorkers)
					}

					for i, ctx := range ctxs {
						if ctx.Err() == nil {
							t.Fatalf("stream #%d stayed alive past deadline while authorizer ignored ctx.Done()", i)
						}
						var revoked *streamRevokedError
						if !errors.As(context.Cause(ctx), &revoked) || !errors.Is(revoked.err, context.DeadlineExceeded) {
							t.Fatalf("stream #%d cause = %v, want streamRevokedError(DeadlineExceeded)", i, context.Cause(ctx))
						}
					}

					m.mu.Lock()
					entries := m.entryCountLocked()
					scheduled := m.scheduled
					timer := m.timer
					m.mu.Unlock()
					if entries != 0 || scheduled || timer != nil {
						t.Fatalf("monitor not clean after deadline cancel: entries=%d scheduled=%v timer=%v", entries, scheduled, timer)
					}

					unblock()
					synctest.Wait()

					if active := authz.inFlightCount(); active != 0 {
						t.Fatalf("inFlight after unblock = %d, want 0", active)
					}
					if callsAfter, _ := authz.stats(); callsAfter != wantWorkers {
						t.Fatalf("reauthCalls after unblock = %d, want %d", callsAfter, wantWorkers)
					}
					if got := onSuccessCalls.Load(); got != 0 {
						t.Fatalf("onSuccessCalls = %d, want 0", got)
					}
				})
			})
		}
	})

	t.Run("overdue_deadline_short_circuits_without_calling_authorizer", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			offset time.Duration
		}{
			{name: "equal_to_now", offset: 0},
			{name: "in_the_past", offset: -time.Millisecond},
		} {
			t.Run(tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					authz := &slowStreamMonitorAuthorizer{}
					err := recheckRouteWithDeadline(t.Context(), authz, nil, Route{InstanceID: "ins_1"}, time.Now().Add(tc.offset))
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("err = %v, want context.DeadlineExceeded", err)
					}
					if calls, _ := authz.stats(); calls != 0 {
						t.Fatalf("reauthCalls = %d, want 0", calls)
					}
				})
			})
		}
	})

	t.Run("unregister_stops_timer_and_skips_queued_streams", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const (
				n        = 20
				interval = 10 * time.Second
			)
			release := make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			defer unblock()

			authz := &slowStreamMonitorAuthorizer{blockUntil: release}
			m := &streamMonitor{
				interval:   interval,
				authorizer: authz,
				logMsg:     "closing unauthorized instance stream",
			}

			ctxs := make([]context.Context, n)
			unregs := make([]func(), n)
			cancels := make([]context.CancelCauseFunc, n)
			for i := range n {
				ctxs[i], cancels[i] = context.WithCancelCause(t.Context())
				route := Route{
					InstanceID: fmt.Sprintf("ins_%026d", i),
					UserID:     "usr_1",
					SessionID:  fmt.Sprintf("ses_%d", i),
				}
				unregs[i] = m.register(ctxs[i], cancels[i], route)
			}
			synctest.Wait()

			time.Sleep(interval + time.Second)
			synctest.Wait()
			for i := range n {
				unregs[i]()
			}
			unblock()
			synctest.Wait()

			callsAfterUnregister, _ := authz.stats()
			if callsAfterUnregister != streamMonitorMaxWorkers {
				t.Fatalf("reauthCalls = %d, want %d (queued unregistered streams must be skipped)", callsAfterUnregister, streamMonitorMaxWorkers)
			}
			for i, ctx := range ctxs {
				if ctx.Err() != nil {
					t.Fatalf("unregistered stream #%d was canceled unexpectedly: %v", i, context.Cause(ctx))
				}
			}

			time.Sleep(3 * interval)
			synctest.Wait()
			if calls, _ := authz.stats(); calls != callsAfterUnregister {
				t.Fatalf("rechecks continued after unregister: got %d, want %d", calls, callsAfterUnregister)
			}
			m.mu.Lock()
			entries := m.entryCountLocked()
			scheduled := m.scheduled
			timer := m.timer
			m.mu.Unlock()
			if entries != 0 || scheduled || timer != nil {
				t.Fatalf("monitor not clean after unregister: entries=%d scheduled=%v timer=%v", entries, scheduled, timer)
			}
			for i := range n {
				cancels[i](nil)
			}
		})
	})
}

func (m *streamMonitor) entryCountLocked() int {
	n := 0
	for _, g := range m.groups {
		n += len(g.members)
	}
	return n
}

func assertStreamMonitorHeapInvariants(t *testing.T, m *streamMonitor) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.heap) != len(m.groups) {
		t.Fatalf("heap len = %d, groups len = %d", len(m.heap), len(m.groups))
	}
	for i, g := range m.heap {
		if g == nil {
			t.Fatalf("heap[%d] is nil", i)
		}
		if g.dead {
			t.Fatalf("heap[%d] is marked dead", i)
		}
		if g.heapIdx != i {
			t.Fatalf("heap[%d].heapIdx = %d, want %d", i, g.heapIdx, i)
		}
		if m.groups[g.key] != g {
			t.Fatalf("heap[%d] missing or mismatched in m.groups", i)
		}
		if i > 0 {
			parent := (i - 1) / 2
			if g.wakeAt().Before(m.heap[parent].wakeAt()) {
				t.Fatalf("min-heap violated at %d (%v) < parent %d (%v)", i, g.wakeAt(), parent, m.heap[parent].wakeAt())
			}
		}
	}
	for k, g := range m.groups {
		if g.key != k {
			t.Fatalf("group key mismatch in map")
		}
		if g.heapIdx < 0 || g.heapIdx >= len(m.heap) || m.heap[g.heapIdx] != g {
			t.Fatalf("group heapIdx=%d out of sync with heap", g.heapIdx)
		}
	}
	if len(m.groups) == 0 {
		if m.entryCountLocked() != 0 || m.scheduled || m.timer != nil {
			t.Fatalf("empty monitor left dirty state: entries=%d scheduled=%v timer=%v", m.entryCountLocked(), m.scheduled, m.timer)
		}
	}
}

func TestStreamGroupHeapOperationsUnit(t *testing.T) {
	assertHeap := func(t *testing.T, h streamGroupHeap) {
		t.Helper()
		for i, g := range h {
			if g.heapIdx != i {
				t.Fatalf("heap[%d].heapIdx = %d, want %d", i, g.heapIdx, i)
			}
			if i > 0 {
				parent := (i - 1) / 2
				if g.wakeAt().Before(h[parent].wakeAt()) {
					t.Fatalf("min-heap order broken: child[%d]=%v < parent[%d]=%v", i, g.wakeAt(), parent, h[parent].wakeAt())
				}
			}
		}
	}

	base := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	var h streamGroupHeap
	const n = 200
	groups := make([]*streamGroup, n)
	for i := range n {
		offset := time.Duration((i*73)%n) * time.Millisecond
		g := &streamGroup{
			nextCheck: base.Add(offset),
			deadline:  base.Add(offset + 5*time.Second),
			inFlight:  i%3 == 0,
			heapIdx:   -1,
		}
		groups[i] = g
		h.push(g)
		assertHeap(t, h)
	}
	if len(h) != n {
		t.Fatalf("len(h) = %d, want %d", len(h), n)
	}

	h.push(groups[0])
	if len(h) != n {
		t.Fatalf("duplicate push changed len to %d, want %d", len(h), n)
	}
	assertHeap(t, h)

	for i, g := range groups {
		if i%2 == 0 {
			g.inFlight = true
			g.deadline = base.Add(time.Duration(i%11) * time.Millisecond)
		} else {
			g.inFlight = false
			g.nextCheck = base.Add(time.Duration(n-i) * time.Second)
		}
		h.fix(g.heapIdx)
		assertHeap(t, h)
	}

	for _, idx := range []int{0, n / 2, n - 1, 17, 131} {
		g := groups[idx]
		h.remove(g)
		if g.heapIdx != -1 {
			t.Fatalf("removed group heapIdx = %d, want -1", g.heapIdx)
		}
		h.remove(g)
		assertHeap(t, h)
	}

	var prev time.Time
	for len(h) > 0 {
		top := h[0]
		if !prev.IsZero() && top.wakeAt().Before(prev) {
			t.Fatalf("non-monotonic extraction: %v < %v", top.wakeAt(), prev)
		}
		prev = top.wakeAt()
		h.remove(top)
		if top.heapIdx != -1 {
			t.Fatalf("removed top heapIdx = %d, want -1", top.heapIdx)
		}
		assertHeap(t, h)
	}
}

func TestStreamMonitorHeapTransitionsAndExactWakeups(t *testing.T) {
	t.Run("short_interval_sifts_down_while_inFlight_and_back_up_on_success", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const interval = 2 * time.Second
			releaseG0 := make(chan struct{})
			startedG0 := make(chan struct{}, 1)
			var g0Calls, g1Calls atomic.Int32
			authz := &dedupTestAuthorizer{
				fn: func(ctx context.Context, _, _, instanceID string) (Route, error) {
					switch instanceID {
					case "ins_g0":
						if g0Calls.Add(1) == 1 {
							startedG0 <- struct{}{}
							<-releaseG0
						}
					case "ins_g1":
						g1Calls.Add(1)
					}
					return cloneRoute(*RequestAccess(ctx).Binding), nil
				},
			}
			m := &streamMonitor{
				interval:   interval,
				authorizer: authz,
				logMsg:     "closing unauthorized instance stream",
			}

			r0 := Route{InstanceID: "ins_g0", UserID: "usr_1", SessionID: "ses_0"}
			r1 := Route{InstanceID: "ins_g1", UserID: "usr_1", SessionID: "ses_1"}
			ctx0, cancel0 := context.WithCancelCause(t.Context())
			unreg0 := m.register(ctx0, cancel0, r0)
			defer func() {
				unreg0()
				cancel0(nil)
			}()
			assertStreamMonitorHeapInvariants(t, m)

			time.Sleep(1500 * time.Millisecond)
			ctx1, cancel1 := context.WithCancelCause(t.Context())
			unreg1 := m.register(ctx1, cancel1, r1)
			defer func() {
				unreg1()
				cancel1(nil)
			}()
			assertStreamMonitorHeapInvariants(t, m)

			time.Sleep(500 * time.Millisecond)
			<-startedG0
			assertStreamMonitorHeapInvariants(t, m)

			m.mu.Lock()
			topInst := m.heap[0].route.InstanceID
			m.mu.Unlock()
			if topInst != "ins_g1" {
				t.Fatalf("while g0 inFlight (deadline +5s), heap top = %q, want ins_g1 (nextCheck +1.5s)", topInst)
			}

			close(releaseG0)
			synctest.Wait()
			assertStreamMonitorHeapInvariants(t, m)

			time.Sleep(1500 * time.Millisecond)
			synctest.Wait()
			if got := g1Calls.Load(); got != 1 {
				t.Fatalf("g1Calls = %d, want 1", got)
			}

			time.Sleep(500 * time.Millisecond)
			synctest.Wait()
			if got := g0Calls.Load(); got != 2 {
				t.Fatalf("g0Calls = %d, want 2 (second wakeup must not be missed after sift-up)", got)
			}
			assertStreamMonitorHeapInvariants(t, m)

			unreg1()
			assertStreamMonitorHeapInvariants(t, m)
			unreg0()
			synctest.Wait()
			assertStreamMonitorHeapInvariants(t, m)
		})
	})

	t.Run("unregister_root_and_revoke_mid_heap_preserve_remaining_wakeups", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const interval = 10 * time.Second
			var calls [3]atomic.Int32
			authz := &dedupTestAuthorizer{
				fn: func(ctx context.Context, _, _, instanceID string) (Route, error) {
					switch instanceID {
					case "ins_0":
						calls[0].Add(1)
					case "ins_1":
						calls[1].Add(1)
						return Route{}, errors.New("revoked")
					case "ins_2":
						calls[2].Add(1)
					}
					return cloneRoute(*RequestAccess(ctx).Binding), nil
				},
			}
			m := &streamMonitor{
				interval:   interval,
				authorizer: authz,
				logMsg:     "closing unauthorized instance stream",
			}

			ctx0, cancel0 := context.WithCancelCause(t.Context())
			unreg0 := m.register(ctx0, cancel0, Route{InstanceID: "ins_0", UserID: "u", SessionID: "s0"})
			time.Sleep(time.Second)
			ctx1, cancel1 := context.WithCancelCause(t.Context())
			unreg1 := m.register(ctx1, cancel1, Route{InstanceID: "ins_1", UserID: "u", SessionID: "s1"})
			time.Sleep(time.Second)
			ctx2, cancel2 := context.WithCancelCause(t.Context())
			unreg2 := m.register(ctx2, cancel2, Route{InstanceID: "ins_2", UserID: "u", SessionID: "s2"})
			defer func() {
				unreg0()
				unreg1()
				unreg2()
				cancel0(nil)
				cancel1(nil)
				cancel2(nil)
			}()
			assertStreamMonitorHeapInvariants(t, m)

			unreg0()
			assertStreamMonitorHeapInvariants(t, m)

			time.Sleep(interval)
			synctest.Wait()
			assertStreamMonitorHeapInvariants(t, m)

			if calls[0].Load() != 0 {
				t.Fatalf("unregistered root ins_0 got %d reauth calls, want 0", calls[0].Load())
			}
			if ctx1.Err() == nil {
				t.Fatal("revoked ins_1 was not canceled")
			}
			if ctx2.Err() != nil {
				t.Fatalf("healthy ins_2 was canceled unexpectedly: %v", context.Cause(ctx2))
			}
			if calls[2].Load() != 1 {
				t.Fatalf("ins_2 calls = %d, want 1", calls[2].Load())
			}

			m.mu.Lock()
			firstTimer := m.timer
			m.mu.Unlock()
			time.Sleep(interval)
			synctest.Wait()
			if calls[2].Load() != 2 {
				t.Fatalf("ins_2 calls after second interval = %d, want 2", calls[2].Load())
			}
			m.mu.Lock()
			secondTimer := m.timer
			m.mu.Unlock()
			if firstTimer == nil || firstTimer != secondTimer {
				t.Fatalf("expected steady-state timer reuse across ticks: first=%p second=%p", firstTimer, secondTimer)
			}

			unreg2()
			synctest.Wait()
			assertStreamMonitorHeapInvariants(t, m)
		})
	})

	t.Run("overdue_clock_jump_fails_closed_and_cleans_heap", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const interval = 10 * time.Second
			authz := &dedupTestAuthorizer{}
			m := &streamMonitor{
				interval:   interval,
				authorizer: authz,
				logMsg:     "closing unauthorized instance stream",
			}
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			unreg := m.register(ctx, cancel, Route{InstanceID: "ins_jump", UserID: "u", SessionID: "s"})
			defer unreg()
			assertStreamMonitorHeapInvariants(t, m)

			m.mu.Lock()
			if m.timer != nil {
				m.timer.Stop()
				m.timer = nil
			}
			for _, g := range m.groups {
				g.nextCheck = time.Now().Add(-(routeRecheckTimeout + time.Second))
				m.heap.fix(g.heapIdx)
			}
			m.timerGen++
			gen := m.timerGen
			m.scheduled = true
			m.fireAt = time.Now().Add(-time.Second)
			m.mu.Unlock()

			m.onTick(gen)
			synctest.Wait()

			if ctx.Err() == nil {
				t.Fatal("overdue group was not failed closed")
			}
			var revoked *streamRevokedError
			if !errors.As(context.Cause(ctx), &revoked) || !errors.Is(revoked.err, context.DeadlineExceeded) {
				t.Fatalf("cause = %v, want streamRevokedError(DeadlineExceeded)", context.Cause(ctx))
			}
			if got := authz.calls(); got != 0 {
				t.Fatalf("overdue group called authorizer %d times, want 0", got)
			}
			assertStreamMonitorHeapInvariants(t, m)
		})
	})
}

func TestStreamMonitorRegisterShortCircuitAndDeferredClone(t *testing.T) {
	t.Run("all_canceled_members_triggers_becameEmpty_replacement", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const interval = 10 * time.Second
			authz := &dedupTestAuthorizer{}
			m := &streamMonitor{
				interval:   interval,
				authorizer: authz,
				logMsg:     "closing unauthorized instance stream",
			}
			route := baseDedupRoute()
			route.TunnelGeneration = ""
			key := makeStreamGroupKey(route, AccessRequest{})

			cancels := make([]context.CancelCauseFunc, 100)
			for i := range cancels {
				ctx, cancel := context.WithCancelCause(t.Context())
				cancels[i] = cancel
				_ = m.register(ctx, cancel, cloneRoute(route))
			}
			m.mu.Lock()
			oldGroup := m.groups[key]
			m.mu.Unlock()
			oldDone := oldGroup.lifetimeDone

			for _, cancel := range cancels {
				cancel(context.Canceled)
			}

			liveCtx, liveCancel := context.WithCancelCause(t.Context())
			unregLive := m.register(liveCtx, liveCancel, cloneRoute(route))
			defer func() {
				unregLive()
				liveCancel(nil)
			}()
			synctest.Wait()

			select {
			case <-oldDone:
			default:
				t.Fatal("old group lifetimeCtx was not canceled when all members were dead")
			}
			m.mu.Lock()
			newGroup := m.groups[key]
			entries := m.entryCountLocked()
			m.mu.Unlock()
			if newGroup == nil || newGroup == oldGroup {
				t.Fatal("register did not replace dead group with a fresh group")
			}
			if entries != 1 {
				t.Fatalf("entries = %d, want 1", entries)
			}
			assertStreamMonitorHeapInvariants(t, m)
		})
	})

	t.Run("mixed_canceled_and_live_keeps_group_and_prunes_on_tick", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const interval = 10 * time.Second
			authz := &dedupTestAuthorizer{}
			m := &streamMonitor{
				interval:   interval,
				authorizer: authz,
				logMsg:     "closing unauthorized instance stream",
			}
			route := baseDedupRoute()
			route.TunnelGeneration = ""
			key := makeStreamGroupKey(route, AccessRequest{})

			liveA, cancelA := context.WithCancelCause(t.Context())
			unregA := m.register(liveA, cancelA, cloneRoute(route))
			defer func() {
				unregA()
				cancelA(nil)
			}()
			deadCancels := make([]context.CancelCauseFunc, 50)
			for i := range deadCancels {
				ctx, cancel := context.WithCancelCause(t.Context())
				deadCancels[i] = cancel
				_ = m.register(ctx, cancel, cloneRoute(route))
			}
			m.mu.Lock()
			origGroup := m.groups[key]
			m.mu.Unlock()
			for _, cancel := range deadCancels {
				cancel(context.Canceled)
			}

			liveB, cancelB := context.WithCancelCause(t.Context())
			unregB := m.register(liveB, cancelB, cloneRoute(route))
			defer func() {
				unregB()
				cancelB(nil)
			}()
			synctest.Wait()

			select {
			case <-origGroup.lifetimeDone:
				t.Fatal("group with live member was unexpectedly killed")
			default:
			}

			time.Sleep(interval)
			synctest.Wait()

			m.mu.Lock()
			entries := m.entryCountLocked()
			members := len(origGroup.members)
			m.mu.Unlock()
			if entries != 2 || members != 2 {
				t.Fatalf("after tick prune: entries=%d members=%d, want 2/2", entries, members)
			}
			if liveA.Err() != nil || liveB.Err() != nil {
				t.Fatalf("live streams canceled unexpectedly: A=%v B=%v", liveA.Err(), liveB.Err())
			}
			assertStreamMonitorHeapInvariants(t, m)
		})
	})

	t.Run("caller_slice_mutation_does_not_corrupt_stored_group", func(t *testing.T) {
		m := &streamMonitor{
			interval:   time.Hour,
			authorizer: &dedupTestAuthorizer{},
		}
		defer m.Stop()

		route := baseDedupRoute()
		bound := cloneRoute(route)
		req := AccessRequest{Version: route.Version, Binding: &bound}
		ctx1, cancel1 := context.WithCancelCause(withAccessReq(t.Context(), req))
		defer cancel1(nil)
		unreg1 := m.register(ctx1, cancel1, route)
		defer unreg1()

		route.AllowedScopes[0] = "mutated_scope"
		bound.AllowedScopes[0] = "mutated_bound_scope"

		m.mu.Lock()
		var stored *streamGroup
		for _, g := range m.groups {
			stored = g
		}
		m.mu.Unlock()
		if stored.route.AllowedScopes[0] != "orchestration:read" {
			t.Fatalf("stored route AllowedScopes mutated to %q", stored.route.AllowedScopes[0])
		}
		storedReq := RequestAccess(stored.lifetimeCtx())
		if storedReq.Binding == nil || storedReq.Binding.AllowedScopes[0] != "orchestration:read" {
			t.Fatalf("stored binding AllowedScopes mutated to %v", storedReq.Binding)
		}
	})
}

func TestStreamMonitorConcurrentHeapStressRace(t *testing.T) {
	var callNum atomic.Int64
	authz := &dedupTestAuthorizer{
		fn: func(ctx context.Context, _, _, _ string) (Route, error) {
			if callNum.Add(1)%17 == 0 {
				return Route{}, errors.New("revoked")
			}
			return cloneRoute(*RequestAccess(ctx).Binding), nil
		},
	}
	m := &streamMonitor{
		interval:   3 * time.Millisecond,
		authorizer: authz,
		logMsg:     "closing unauthorized instance stream",
	}

	var wg sync.WaitGroup
	for worker := range 16 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for iter := range 120 {
				r := Route{
					InstanceID:    fmt.Sprintf("ins_%d", (id*7+iter)%40),
					TenantID:      "tnt_1",
					UserID:        "usr_1",
					SessionID:     fmt.Sprintf("ses_%d", iter%15),
					AllowedScopes: []string{"orchestration:read"},
				}
				ctx, cancel := context.WithCancelCause(context.Background())
				unreg := m.register(ctx, cancel, r)
				if iter%5 == 0 {
					cancel(context.Canceled)
				}
				if iter%3 == 0 {
					time.Sleep(time.Millisecond)
				}
				unreg()
				cancel(nil)
			}
		}(worker)
	}
	wg.Wait()

	m.Stop()
	assertStreamMonitorHeapInvariants(t, m)
}
