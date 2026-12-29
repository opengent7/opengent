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
