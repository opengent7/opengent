package gateway

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type slowStreamMonitorAuthorizer struct {
	mu              sync.Mutex
	delay           time.Duration
	hangUntilDone   bool
	ignoreTimeout   bool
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
	ignoreTimeout := a.ignoreTimeout
	a.mu.Unlock()

	defer func() {
		a.mu.Lock()
		a.inFlight--
		a.mu.Unlock()
	}()

	if hangUntilDone {
		<-ctx.Done()
		if !ignoreTimeout {
			return Route{}, ctx.Err()
		}
	} else if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			if !ignoreTimeout {
				return Route{}, ctx.Err()
			}
		}
	}

	return Route{InstanceID: instanceID, UserID: userID, SessionID: sessionID}, nil
}

func (a *slowStreamMonitorAuthorizer) stats() (calls, peak int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reauthCalls, a.peakConcurrency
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

			// All 40 streams become due at t=10s with deadline t=15s.
			// Wave 1 (16 streams) finishes at t=13s (within deadline).
			// Wave 2 (16 streams) starts at t=13s with 2s left (< 3s delay) and times out at t=15s.
			// Wave 3 (8 streams) is picked up at t=15s already at/past deadline and fails closed immediately.
			time.Sleep(interval + routeRecheckTimeout)
			synctest.Wait()

			calls, peak := authz.stats()
			if peak != streamMonitorMaxWorkers {
				t.Fatalf("peakConcurrency = %d, want %d", peak, streamMonitorMaxWorkers)
			}
			// Wave 3 (8 streams) must fail closed before calling ReauthorizeSession.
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

			// All 40 streams must fail closed at exactly interval + routeRecheckTimeout.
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
		synctest.Test(t, func(t *testing.T) {
			const interval = 10 * time.Second
			authz := &slowStreamMonitorAuthorizer{
				delay:         routeRecheckTimeout + time.Second,
				ignoreTimeout: true,
			}
			m := &streamMonitor{
				interval:   interval,
				authorizer: authz,
				logMsg:     "closing unauthorized instance stream",
			}
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			unreg := m.register(ctx, cancel, Route{InstanceID: "ins_1", UserID: "usr_1", SessionID: "ses_1"})
			defer unreg()
			synctest.Wait()

			time.Sleep(interval + routeRecheckTimeout)
			synctest.Wait()

			if ctx.Err() == nil {
				t.Fatal("stream stayed alive when authorizer ignored context deadline")
			}
			var revoked *streamRevokedError
			if !errors.As(context.Cause(ctx), &revoked) || !errors.Is(revoked.err, context.DeadlineExceeded) {
				t.Fatalf("cause = %v, want streamRevokedError(DeadlineExceeded)", context.Cause(ctx))
			}
		})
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
			authz := &slowStreamMonitorAuthorizer{delay: 2 * time.Second}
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

			// Advance to tick start; Wave 1 (16 streams) is now in flight, 4 streams are queued.
			time.Sleep(interval + time.Second)
			synctest.Wait()
			// Unregister every stream while Wave 1 is still in flight.
			for i := range n {
				unregs[i]()
			}
			// Let Wave 1 finish.
			time.Sleep(2 * time.Second)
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

			// Verify zero continued rechecks and empty/stopped monitor state.
			time.Sleep(3 * interval)
			synctest.Wait()
			if calls, _ := authz.stats(); calls != callsAfterUnregister {
				t.Fatalf("rechecks continued after unregister: got %d, want %d", calls, callsAfterUnregister)
			}
			m.mu.Lock()
			entries := len(m.entries)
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
