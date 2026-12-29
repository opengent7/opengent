package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

type dedupTestAuthorizer struct {
	mu          sync.Mutex
	reauthCalls int
	callTimes   []time.Time
	lastAccess  AccessRequest
	fn          func(ctx context.Context, userID, sessionID, instanceID string) (Route, error)
}

func (*dedupTestAuthorizer) AuthorizeToken(context.Context, string, string, bool) (Route, error) {
	return Route{}, nil
}

func (*dedupTestAuthorizer) AuthorizeTicket(context.Context, string, string, bool) (Route, error) {
	return Route{}, nil
}

func (*dedupTestAuthorizer) AuthorizePreviewTicket(context.Context, string, string, int, bool) (Route, error) {
	return Route{}, nil
}

func (*dedupTestAuthorizer) AuthorizeSession(context.Context, string, string, string, bool) (Route, error) {
	return Route{}, nil
}

func (a *dedupTestAuthorizer) ReauthorizeSession(ctx context.Context, userID, sessionID, instanceID string) (Route, error) {
	a.mu.Lock()
	a.reauthCalls++
	a.callTimes = append(a.callTimes, time.Now())
	a.lastAccess = cloneAccessRequest(RequestAccess(ctx))
	fn := a.fn
	a.mu.Unlock()
	if fn != nil {
		return fn(ctx, userID, sessionID, instanceID)
	}
	if bound := RequestAccess(ctx).Binding; bound != nil {
		return cloneRoute(*bound), nil
	}
	return Route{InstanceID: instanceID, UserID: userID, SessionID: sessionID}, nil
}

func (a *dedupTestAuthorizer) calls() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reauthCalls
}

func (a *dedupTestAuthorizer) snapshotCallTimes() []time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]time.Time, len(a.callTimes))
	copy(out, a.callTimes)
	return out
}

type mutableStreamGenOpener struct {
	mu  sync.Mutex
	gen map[string]string
}

func (*mutableStreamGenOpener) OpenStream(context.Context, string, string, uint32) (net.Conn, error) {
	return nil, errors.New("not implemented")
}

func (s *mutableStreamGenOpener) StreamGeneration(nodeID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gen[nodeID]
}

func (s *mutableStreamGenOpener) Set(nodeID, gen string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen == nil {
		s.gen = make(map[string]string)
	}
	s.gen[nodeID] = gen
}

func baseDedupRoute() Route {
	return Route{
		InstanceID:       "ins_01j23456789abcdefghjkmnp",
		TenantID:         "tnt_01j23456789abcdefghjkmnp",
		NodeID:           "nod_01j23456789abcdefghjkmnp",
		UserID:           "usr_01j23456789abcdefghjkmnp",
		SessionID:        "ses_01j23456789abcdefghjkmnp",
		Grant:            false,
		GrantID:          "",
		SessionLabel:     "",
		AllowedScopes:    []string{"orchestration:read", "terminal:operate"},
		AccessKind:       "owner",
		Version:          domain.ParseClientVersionEvidence("1.2.3"),
		RequestVersion:   domain.ParseClientVersionEvidence("1.2.3"),
		APITokenID:       "",
		APITokenScopes:   nil,
		TokenExpires:     1_900_000_000,
		Run:              RunGeneration{OperationID: "op_1", RuntimeID: "rt_1", MutationSeq: 7, PolicyGeneration: 3},
		TunnelGeneration: "gen-1",
		RefreshCookie:    false,
		hasTunnelGen:     true,
	}
}

func withAccessReq(ctx context.Context, req AccessRequest) context.Context {
	return context.WithValue(ctx, accessRequestKey{}, req)
}

func TestStreamGroupKeyCoversAllRouteAndAccessRequestFields(t *testing.T) {
	if got := reflect.TypeFor[Route]().NumField(); got != 20 {
		t.Fatalf("Route field count = %d, want 20; update streamGroupKey to include any new Route fields", got)
	}
	if got := reflect.TypeFor[AccessRequest]().NumField(); got != 5 {
		t.Fatalf("AccessRequest field count = %d, want 5; update streamGroupKey to include any new AccessRequest fields", got)
	}
	if got := reflect.TypeFor[RunGeneration]().NumField(); got != 4 {
		t.Fatalf("RunGeneration field count = %d, want 4; verify streamGroupKey covers all fields", got)
	}
	if got := reflect.TypeFor[domain.ClientVersionEvidence]().NumField(); got != 2 {
		t.Fatalf("ClientVersionEvidence field count = %d, want 2; verify streamGroupKey covers all fields", got)
	}
}

func TestStreamMonitorDedupIdenticalStreamsRunOncePerInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			k        = 10
			interval = 30 * time.Second
		)
		baseRoute := baseDedupRoute()
		streams := &mutableStreamGenOpener{gen: map[string]string{baseRoute.NodeID: baseRoute.TunnelGeneration}}
		authz := &dedupTestAuthorizer{}
		var onSuccessCalls atomic.Int64
		m := &streamMonitor{
			interval:   interval,
			authorizer: authz,
			streams:    streams,
			logMsg:     "closing unauthorized instance stream",
			onSuccess: func(Route) {
				onSuccessCalls.Add(1)
			},
		}

		ctxs := make([]context.Context, k)
		cancels := make([]context.CancelCauseFunc, k)
		unregs := make([]func(), k)
		for i := range k {
			boundCopy := cloneRoute(baseRoute)
			req := AccessRequest{
				Version:     baseRoute.Version,
				PreviewPort: 0,
				MCP:         false,
				Binding:     &boundCopy,
			}
			ctxs[i], cancels[i] = context.WithCancelCause(withAccessReq(t.Context(), req))
			routeCopy := cloneRoute(baseRoute)
			unregs[i] = m.register(ctxs[i], cancels[i], routeCopy)
		}
		defer func() {
			for i := range k {
				unregs[i]()
				cancels[i](nil)
			}
		}()
		synctest.Wait()

		m.mu.Lock()
		gotGroups, gotEntries := len(m.groups), m.entryCountLocked()
		m.mu.Unlock()
		if gotGroups != 1 || gotEntries != k {
			t.Fatalf("groups=%d (want 1), entries=%d (want %d)", gotGroups, gotEntries, k)
		}

		for tick := 1; tick <= 3; tick++ {
			time.Sleep(interval)
			synctest.Wait()
			if got := authz.calls(); got != tick {
				t.Fatalf("tick %d: reauthCalls = %d, want %d", tick, got, tick)
			}
			if got := onSuccessCalls.Load(); got != int64(tick) {
				t.Fatalf("tick %d: onSuccessCalls = %d, want %d", tick, got, tick)
			}
			for i, ctx := range ctxs {
				if ctx.Err() != nil {
					t.Fatalf("tick %d: stream #%d canceled unexpectedly: %v", tick, i, context.Cause(ctx))
				}
			}
		}
	})
}

func TestStreamMonitorDedupKeyBoundaryMatrixDoesNotMergeDistinctKeys(t *testing.T) {
	baseRoute := baseDedupRoute()
	baseReq := AccessRequest{
		Version:     domain.ParseClientVersionEvidence("1.2.3"),
		Ambiguous:   false,
		PreviewPort: 0,
		MCP:         false,
	}

	makeVariant := func(mutate func(r *Route, req *AccessRequest)) (Route, AccessRequest) {
		r := cloneRoute(baseRoute)
		req := cloneAccessRequest(baseReq)
		if mutate != nil {
			mutate(&r, &req)
		}
		return r, req
	}

	type boundaryCase struct {
		name  string
		rA    Route
		reqA  AccessRequest
		rB    Route
		reqB  AccessRequest
		equal bool
	}

	bindingA := cloneRoute(baseRoute)
	bindingB := cloneRoute(baseRoute)
	bindingB.NodeID = "nod_other"
	bindingCopy := cloneRoute(baseRoute)

	grantRouteA := cloneRoute(baseRoute)
	grantRouteA.Grant = true
	grantRouteA.GrantID = "bkg_01j23456789abcdefghjkmnp"
	grantRouteA.AccessKind = domain.GrantKindShare
	grantRouteA.SessionLabel = "opengent-share-" + grantRouteA.GrantID

	cases := []boundaryCase{
		func() boundaryCase {
			rA, reqA := makeVariant(nil)
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.InstanceID = "ins_other" })
			return boundaryCase{name: "InstanceID", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(nil)
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.TenantID = "tnt_other" })
			return boundaryCase{name: "TenantID", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(nil)
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.NodeID = "nod_other" })
			return boundaryCase{name: "NodeID", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(nil)
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.UserID = "usr_other" })
			return boundaryCase{name: "UserID", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(nil)
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.SessionID = "ses_other" })
			return boundaryCase{name: "SessionID", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(nil)
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.APITokenID = "tok_1" })
			return boundaryCase{name: "APITokenID", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(func(r *Route, _ *AccessRequest) { r.APITokenScopes = []string{"a,b"} })
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.APITokenScopes = []string{"a", "b"} })
			return boundaryCase{name: "APITokenScopes_comma_ambiguity", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(func(r *Route, _ *AccessRequest) { r.APITokenScopes = []string{"a", "b"} })
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.APITokenScopes = []string{"b", "a"} })
			return boundaryCase{name: "APITokenScopes_order", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(func(r *Route, _ *AccessRequest) { r.APITokenScopes = nil })
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.APITokenScopes = []string{} })
			return boundaryCase{name: "APITokenScopes_nil_vs_empty", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(func(r *Route, _ *AccessRequest) { r.AllowedScopes = []string{"a,b"} })
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.AllowedScopes = []string{"a", "b"} })
			return boundaryCase{name: "AllowedScopes_comma_ambiguity", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(func(r *Route, _ *AccessRequest) { r.AllowedScopes = nil })
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.AllowedScopes = []string{} })
			return boundaryCase{name: "AllowedScopes_nil_vs_empty", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(nil)
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.AccessKind = "share" })
			return boundaryCase{name: "AccessKind", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		{
			name: "Grant_bool",
			rA:   cloneRoute(baseRoute),
			reqA: baseReq,
			rB: func() Route {
				r := cloneRoute(baseRoute)
				r.Grant = true
				return r
			}(),
			reqB: baseReq,
		},
		{
			name: "GrantID",
			rA:   grantRouteA,
			reqA: baseReq,
			rB: func() Route {
				r := cloneRoute(grantRouteA)
				r.GrantID = "bkg_01j23456789abcdefghjkmnq"
				return r
			}(),
			reqB: baseReq,
		},
		{
			name: "SessionLabel",
			rA:   grantRouteA,
			reqA: baseReq,
			rB: func() Route {
				r := cloneRoute(grantRouteA)
				r.SessionLabel = "opengent-break-glass-" + grantRouteA.GrantID
				return r
			}(),
			reqB: baseReq,
		},
		func() boundaryCase {
			rA, reqA := makeVariant(nil)
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.Run.OperationID = "op_2" })
			return boundaryCase{name: "Run_OperationID", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(nil)
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.Run.RuntimeID = "rt_2" })
			return boundaryCase{name: "Run_RuntimeID", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(nil)
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.Run.MutationSeq = 8 })
			return boundaryCase{name: "Run_MutationSeq", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(nil)
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.Run.PolicyGeneration = 4 })
			return boundaryCase{name: "Run_PolicyGeneration", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(nil)
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.Version = domain.ParseClientVersionEvidence("1.2.4") })
			return boundaryCase{name: "Route_Version", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(nil)
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.RequestVersion = domain.ParseClientVersionEvidence("1.2.4") })
			return boundaryCase{name: "Route_RequestVersion", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(func(r *Route, _ *AccessRequest) { r.TokenExpires = 0 })
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.TokenExpires = 1_900_000_000 })
			return boundaryCase{name: "TokenExpires_zero_vs_set", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(func(r *Route, _ *AccessRequest) { r.TokenExpires = 1_900_000_000 })
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.TokenExpires = 1_900_000_001 })
			return boundaryCase{name: "TokenExpires_distinct", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(func(r *Route, _ *AccessRequest) { r.TunnelGeneration = ""; r.hasTunnelGen = false })
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.TunnelGeneration = ""; r.hasTunnelGen = true })
			return boundaryCase{name: "TunnelGeneration_empty_unset_vs_set", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(func(r *Route, _ *AccessRequest) { r.TunnelGeneration = "0"; r.hasTunnelGen = false })
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.TunnelGeneration = "0"; r.hasTunnelGen = true })
			return boundaryCase{name: "TunnelGeneration_zero_unset_vs_set", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(func(r *Route, _ *AccessRequest) { r.TunnelGeneration = "gen-1"; r.hasTunnelGen = true })
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.TunnelGeneration = "gen-2"; r.hasTunnelGen = true })
			return boundaryCase{name: "TunnelGeneration_distinct", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(func(r *Route, _ *AccessRequest) { r.RefreshCookie = false })
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.RefreshCookie = true })
			return boundaryCase{name: "RefreshCookie", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(func(r *Route, _ *AccessRequest) { r.MCPPolicyChecked = false })
			rB, reqB := makeVariant(func(r *Route, _ *AccessRequest) { r.MCPPolicyChecked = true })
			return boundaryCase{name: "MCPPolicyChecked", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(func(_ *Route, req *AccessRequest) { req.PreviewPort = 0 })
			rB, reqB := makeVariant(func(_ *Route, req *AccessRequest) { req.PreviewPort = 3000 })
			return boundaryCase{name: "AccessRequest_PreviewPort", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(func(_ *Route, req *AccessRequest) { req.MCP = false })
			rB, reqB := makeVariant(func(_ *Route, req *AccessRequest) { req.MCP = true })
			return boundaryCase{name: "AccessRequest_MCP", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(func(_ *Route, req *AccessRequest) { req.Ambiguous = false })
			rB, reqB := makeVariant(func(_ *Route, req *AccessRequest) { req.Ambiguous = true })
			return boundaryCase{name: "AccessRequest_Ambiguous", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(func(_ *Route, req *AccessRequest) { req.Version = domain.ParseClientVersionEvidence("1.2.3") })
			rB, reqB := makeVariant(func(_ *Route, req *AccessRequest) { req.Version = domain.ParseClientVersionEvidence("2.0.0") })
			return boundaryCase{name: "AccessRequest_Version", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(func(_ *Route, req *AccessRequest) { req.Binding = nil })
			rB, reqB := makeVariant(func(_ *Route, req *AccessRequest) { empty := Route{}; req.Binding = &empty })
			return boundaryCase{name: "AccessRequest_Binding_nil_vs_zero", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(func(_ *Route, req *AccessRequest) { req.Binding = &bindingA })
			rB, reqB := makeVariant(func(_ *Route, req *AccessRequest) { req.Binding = &bindingB })
			return boundaryCase{name: "AccessRequest_Binding_distinct_value", rA: rA, reqA: reqA, rB: rB, reqB: reqB}
		}(),
		func() boundaryCase {
			rA, reqA := makeVariant(func(_ *Route, req *AccessRequest) { req.Binding = &bindingA })
			rB, reqB := makeVariant(func(_ *Route, req *AccessRequest) { req.Binding = &bindingCopy })
			return boundaryCase{name: "AccessRequest_Binding_equal_value_distinct_ptr", rA: rA, reqA: reqA, rB: rB, reqB: reqB, equal: true}
		}(),
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				keyA := makeStreamGroupKey(tc.rA, tc.reqA)
				keyB := makeStreamGroupKey(tc.rB, tc.reqB)
				if tc.equal {
					if keyA != keyB {
						t.Fatalf("keys unexpectedly differed for equal values")
					}
				} else if keyA == keyB {
					t.Fatalf("keys unexpectedly collided for distinct field %s", tc.name)
				}

				authz := &dedupTestAuthorizer{}
				const interval = 10 * time.Second
				m := &streamMonitor{
					interval:   interval,
					authorizer: authz,
					logMsg:     "closing unauthorized instance stream",
				}
				ctxA, cancelA := context.WithCancelCause(withAccessReq(t.Context(), tc.reqA))
				ctxB, cancelB := context.WithCancelCause(withAccessReq(t.Context(), tc.reqB))
				unregA := m.register(ctxA, cancelA, tc.rA)
				unregB := m.register(ctxB, cancelB, tc.rB)
				defer func() {
					unregA()
					unregB()
					cancelA(nil)
					cancelB(nil)
				}()
				synctest.Wait()

				wantGroups := 2
				if tc.equal {
					wantGroups = 1
				}
				m.mu.Lock()
				gotGroups := len(m.groups)
				m.mu.Unlock()
				if gotGroups != wantGroups {
					t.Fatalf("groups = %d, want %d", gotGroups, wantGroups)
				}

				time.Sleep(interval)
				synctest.Wait()
				if got := authz.calls(); got != wantGroups {
					t.Fatalf("reauthCalls = %d, want %d", got, wantGroups)
				}
			})
		})
	}
}

func TestStreamMonitorDedupUnregisterWhileInFlight(t *testing.T) {
	t.Run("closing_stream_A_keeps_in_flight_check_alive_for_B", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const interval = 10 * time.Second
			started := make(chan struct{}, 1)
			release := make(chan struct{})
			var ctxCanceledDuringCall atomic.Bool

			authz := &dedupTestAuthorizer{
				fn: func(ctx context.Context, _, _, _ string) (Route, error) {
					select {
					case started <- struct{}{}:
					default:
					}
					select {
					case <-release:
						return cloneRoute(*RequestAccess(ctx).Binding), nil
					case <-ctx.Done():
						ctxCanceledDuringCall.Store(true)
						return Route{}, ctx.Err()
					}
				},
			}
			var onSuccessCalls atomic.Int64
			m := &streamMonitor{
				interval:   interval,
				authorizer: authz,
				logMsg:     "closing unauthorized instance stream",
				onSuccess:  func(Route) { onSuccessCalls.Add(1) },
			}

			route := Route{InstanceID: "ins_1", TenantID: "tnt_1", UserID: "usr_1", SessionID: "ses_1"}
			ctxA, cancelA := context.WithCancelCause(t.Context())
			ctxB, cancelB := context.WithCancelCause(t.Context())
			unregA := m.register(ctxA, cancelA, route)
			unregB := m.register(ctxB, cancelB, route)
			defer func() {
				unregA()
				unregB()
				cancelA(nil)
				cancelB(nil)
			}()
			synctest.Wait()

			time.Sleep(interval)
			<-started

			cancelA(errors.New("client A closed"))
			unregA()
			synctest.Wait()

			if ctxCanceledDuringCall.Load() {
				t.Fatal("in-flight ReauthorizeSession was canceled when Stream A left while Stream B remained")
			}

			close(release)
			synctest.Wait()

			if ctxB.Err() != nil {
				t.Fatalf("Stream B canceled unexpectedly: %v", context.Cause(ctxB))
			}
			if got := authz.calls(); got != 1 {
				t.Fatalf("reauthCalls = %d, want 1", got)
			}
			if got := onSuccessCalls.Load(); got != 1 {
				t.Fatalf("onSuccessCalls = %d, want 1", got)
			}
		})
	})

	t.Run("closing_last_stream_cancels_lifetime_ctx_and_suppresses_onSuccess", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const interval = 10 * time.Second
			started := make(chan struct{}, 1)
			ctxCanceled := make(chan struct{})

			authz := &dedupTestAuthorizer{
				fn: func(ctx context.Context, _, _, _ string) (Route, error) {
					select {
					case started <- struct{}{}:
					default:
					}
					<-ctx.Done()
					close(ctxCanceled)
					return cloneRoute(*RequestAccess(ctx).Binding), nil
				},
			}
			var onSuccessCalls atomic.Int64
			m := &streamMonitor{
				interval:   interval,
				authorizer: authz,
				logMsg:     "closing unauthorized instance stream",
				onSuccess:  func(Route) { onSuccessCalls.Add(1) },
			}

			route := Route{InstanceID: "ins_1", TenantID: "tnt_1", UserID: "usr_1", SessionID: "ses_1"}
			ctxA, cancelA := context.WithCancelCause(t.Context())
			unregA := m.register(ctxA, cancelA, route)
			defer cancelA(nil)
			synctest.Wait()

			time.Sleep(interval)
			<-started

			unregA()
			<-ctxCanceled
			synctest.Wait()

			if got := onSuccessCalls.Load(); got != 0 {
				t.Fatalf("onSuccessCalls = %d, want 0 after last stream left", got)
			}
			if ctxA.Err() != nil {
				t.Fatalf("unregistered stream A canceled unexpectedly: %v", context.Cause(ctxA))
			}
			m.mu.Lock()
			groups, entries, scheduled, timer := len(m.groups), m.entryCountLocked(), m.scheduled, m.timer
			m.mu.Unlock()
			if groups != 0 || entries != 0 || scheduled || timer != nil {
				t.Fatalf("monitor not clean: groups=%d entries=%d scheduled=%v timer=%v", groups, entries, scheduled, timer)
			}
		})
	})
}

func TestStreamMonitorDedupJoinWhileInFlight(t *testing.T) {
	t.Run("success_keeps_B_open_and_schedules_within_inFlightStarted_plus_interval", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const (
				interval   = 10 * time.Second
				reauthSlow = 3 * time.Second
			)
			started := make(chan struct{}, 2)
			var firstCallDone atomic.Bool

			authz := &dedupTestAuthorizer{
				fn: func(ctx context.Context, _, _, _ string) (Route, error) {
					started <- struct{}{}
					if !firstCallDone.Swap(true) {
						timer := time.NewTimer(reauthSlow)
						defer timer.Stop()
						select {
						case <-timer.C:
						case <-ctx.Done():
							return Route{}, ctx.Err()
						}
					}
					return cloneRoute(*RequestAccess(ctx).Binding), nil
				},
			}
			var onSuccessCalls atomic.Int64
			m := &streamMonitor{
				interval:   interval,
				authorizer: authz,
				logMsg:     "closing unauthorized instance stream",
				onSuccess:  func(Route) { onSuccessCalls.Add(1) },
			}

			route := Route{InstanceID: "ins_1", TenantID: "tnt_1", UserID: "usr_1", SessionID: "ses_1"}
			ctxA, cancelA := context.WithCancelCause(t.Context())
			unregA := m.register(ctxA, cancelA, route)
			defer func() {
				unregA()
				cancelA(nil)
			}()
			synctest.Wait()

			time.Sleep(interval)
			<-started

			time.Sleep(time.Second)
			ctxB, cancelB := context.WithCancelCause(t.Context())
			unregB := m.register(ctxB, cancelB, route)
			defer func() {
				unregB()
				cancelB(nil)
			}()
			synctest.Wait()

			time.Sleep(2 * time.Second)
			synctest.Wait()
			if ctxA.Err() != nil || ctxB.Err() != nil {
				t.Fatalf("streams canceled unexpectedly: A=%v B=%v", ctxA.Err(), ctxB.Err())
			}
			if got := authz.calls(); got != 1 {
				t.Fatalf("reauthCalls after first check = %d, want 1", got)
			}
			if got := onSuccessCalls.Load(); got != 1 {
				t.Fatalf("onSuccessCalls after first check = %d, want 1", got)
			}

			time.Sleep(interval - reauthSlow)
			synctest.Wait()
			if got := authz.calls(); got != 2 {
				t.Fatalf("reauthCalls at inFlightStarted+interval = %d, want 2 (must schedule <= inFlightStarted + interval)", got)
			}
			times := authz.snapshotCallTimes()
			if delta := times[1].Sub(times[0]); delta > interval {
				t.Fatalf("gap between rechecks = %v, want <= %v", delta, interval)
			}
		})
	})

	t.Run("failure_cancels_both_A_and_B_immediately", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const interval = 10 * time.Second
			started := make(chan struct{}, 1)
			release := make(chan struct{})

			authz := &dedupTestAuthorizer{
				fn: func(context.Context, string, string, string) (Route, error) {
					started <- struct{}{}
					<-release
					return Route{}, errs.New(errs.CodeUnauthenticated, "session revoked")
				},
			}
			var onSuccessCalls atomic.Int64
			m := &streamMonitor{
				interval:   interval,
				authorizer: authz,
				logMsg:     "closing unauthorized instance stream",
				onSuccess:  func(Route) { onSuccessCalls.Add(1) },
			}

			route := Route{InstanceID: "ins_1", TenantID: "tnt_1", UserID: "usr_1", SessionID: "ses_1"}
			ctxA, cancelA := context.WithCancelCause(t.Context())
			unregA := m.register(ctxA, cancelA, route)
			defer func() {
				unregA()
				cancelA(nil)
			}()
			synctest.Wait()

			time.Sleep(interval)
			<-started

			ctxB, cancelB := context.WithCancelCause(t.Context())
			unregB := m.register(ctxB, cancelB, route)
			defer func() {
				unregB()
				cancelB(nil)
			}()
			synctest.Wait()

			close(release)
			synctest.Wait()

			for name, ctx := range map[string]context.Context{"A": ctxA, "B": ctxB} {
				if ctx.Err() == nil {
					t.Fatalf("stream %s was not canceled on in-flight failure", name)
				}
				var revoked *streamRevokedError
				if !errors.As(context.Cause(ctx), &revoked) || errs.From(revoked.err).Code != errs.CodeUnauthenticated {
					t.Fatalf("stream %s cause = %v, want streamRevokedError(CodeUnauthenticated)", name, context.Cause(ctx))
				}
			}
			if got := onSuccessCalls.Load(); got != 0 {
				t.Fatalf("onSuccessCalls = %d, want 0", got)
			}
		})
	})
}

func TestStreamMonitorDedupLastMemberRemovalRacingWithNewRegister(t *testing.T) {
	t.Run("deterministic_old_group_cancel_cannot_affect_new_group", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const interval = 10 * time.Second
			started1 := make(chan struct{}, 1)
			releaseOld := make(chan struct{})
			var callNum atomic.Int32

			authz := &dedupTestAuthorizer{
				fn: func(ctx context.Context, _, _, _ string) (Route, error) {
					n := callNum.Add(1)
					if n == 1 {
						started1 <- struct{}{}
						<-ctx.Done()
						<-releaseOld
						return Route{}, errs.New(errs.CodeUnauthenticated, "old check failed late")
					}
					return cloneRoute(*RequestAccess(ctx).Binding), nil
				},
			}
			var onSuccessCalls atomic.Int64
			m := &streamMonitor{
				interval:   interval,
				authorizer: authz,
				logMsg:     "closing unauthorized instance stream",
				onSuccess:  func(Route) { onSuccessCalls.Add(1) },
			}

			route := Route{InstanceID: "ins_1", TenantID: "tnt_1", UserID: "usr_1", SessionID: "ses_1"}
			ctxOld, cancelOld := context.WithCancelCause(t.Context())
			unregOld := m.register(ctxOld, cancelOld, route)
			defer cancelOld(nil)
			synctest.Wait()

			time.Sleep(interval)
			<-started1

			unregOld()

			ctxNew, cancelNew := context.WithCancelCause(t.Context())
			unregNew := m.register(ctxNew, cancelNew, route)
			defer func() {
				unregNew()
				cancelNew(nil)
			}()

			close(releaseOld)
			synctest.Wait()

			if ctxNew.Err() != nil {
				t.Fatalf("new group stream canceled by departing old group: %v", context.Cause(ctxNew))
			}

			time.Sleep(interval)
			synctest.Wait()
			if ctxNew.Err() != nil {
				t.Fatalf("new group stream canceled after its own recheck: %v", context.Cause(ctxNew))
			}
			if got := onSuccessCalls.Load(); got != 1 {
				t.Fatalf("onSuccessCalls = %d, want 1 (from new group only)", got)
			}
		})
	})

	t.Run("concurrent_register_unregister_race_stress", func(t *testing.T) {
		authz := &dedupTestAuthorizer{}
		m := &streamMonitor{
			interval:   2 * time.Millisecond,
			authorizer: authz,
			logMsg:     "closing unauthorized instance stream",
		}
		defer m.Stop()

		route := Route{InstanceID: "ins_race", TenantID: "tnt_1", UserID: "usr_1", SessionID: "ses_1"}
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 60 {
					ctx, cancel := context.WithCancelCause(context.Background())
					unreg := m.register(ctx, cancel, route)
					time.Sleep(50 * time.Microsecond)
					if ctx.Err() != nil {
						t.Errorf("healthy stream canceled during register/unregister churn: %v", context.Cause(ctx))
					}
					unreg()
					cancel(nil)
				}
			}()
		}
		wg.Wait()

		m.mu.Lock()
		groups, entries := len(m.groups), m.entryCountLocked()
		m.mu.Unlock()
		if groups != 0 || entries != 0 {
			t.Fatalf("leaked state after churn: groups=%d entries=%d", groups, entries)
		}
	})
}

func TestStreamMonitorDedupStreamGenerationMismatchCancelsAllMembers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			k        = 5
			interval = 10 * time.Second
		)
		route := baseDedupRoute()
		streams := &mutableStreamGenOpener{gen: map[string]string{route.NodeID: route.TunnelGeneration}}
		authz := &dedupTestAuthorizer{}
		var onSuccessCalls atomic.Int64
		m := &streamMonitor{
			interval:   interval,
			authorizer: authz,
			streams:    streams,
			logMsg:     "closing unauthorized instance stream",
			onSuccess:  func(Route) { onSuccessCalls.Add(1) },
		}

		ctxs := make([]context.Context, k)
		cancels := make([]context.CancelCauseFunc, k)
		unregs := make([]func(), k)
		for i := range k {
			ctxs[i], cancels[i] = context.WithCancelCause(t.Context())
			unregs[i] = m.register(ctxs[i], cancels[i], cloneRoute(route))
		}
		defer func() {
			for i := range k {
				unregs[i]()
				cancels[i](nil)
			}
		}()
		synctest.Wait()

		time.Sleep(interval)
		synctest.Wait()
		if got := onSuccessCalls.Load(); got != 1 {
			t.Fatalf("tick 1 onSuccessCalls = %d, want 1", got)
		}

		streams.Set(route.NodeID, "gen-2")
		time.Sleep(interval)
		synctest.Wait()

		for i, ctx := range ctxs {
			if ctx.Err() == nil {
				t.Fatalf("stream #%d stayed open after StreamGeneration mismatch", i)
			}
			var revoked *streamRevokedError
			if !errors.As(context.Cause(ctx), &revoked) || errs.From(revoked.err).Code != errs.CodeUnauthenticated {
				t.Fatalf("stream #%d cause = %v, want streamRevokedError(CodeUnauthenticated)", i, context.Cause(ctx))
			}
		}
		if got := authz.calls(); got != 2 {
			t.Fatalf("reauthCalls = %d, want 2", got)
		}
		if got := onSuccessCalls.Load(); got != 1 {
			t.Fatalf("onSuccessCalls = %d, want 1 (tick 2 failed closed)", got)
		}
		m.mu.Lock()
		groups, entries := len(m.groups), m.entryCountLocked()
		m.mu.Unlock()
		if groups != 0 || entries != 0 {
			t.Fatalf("dead group not cleaned up: groups=%d entries=%d", groups, entries)
		}
	})
}

func TestStreamMonitorStopCleansUpWithoutGoroutineLeaks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = 10 * time.Second
		started := make(chan struct{}, 1)
		authz := &dedupTestAuthorizer{
			fn: func(ctx context.Context, _, _, _ string) (Route, error) {
				select {
				case started <- struct{}{}:
				default:
				}
				<-ctx.Done()
				return Route{}, ctx.Err()
			},
		}
		m := &streamMonitor{
			interval:   interval,
			authorizer: authz,
			logMsg:     "closing unauthorized instance stream",
		}
		route := Route{InstanceID: "ins_1", TenantID: "tnt_1", UserID: "usr_1", SessionID: "ses_1"}
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		_ = m.register(ctx, cancel, route)
		synctest.Wait()

		time.Sleep(interval)
		<-started

		m.Stop()
		synctest.Wait()

		m.mu.Lock()
		groups, entries, scheduled, timer := len(m.groups), m.entryCountLocked(), m.scheduled, m.timer
		m.mu.Unlock()
		if groups != 0 || entries != 0 || scheduled || timer != nil {
			t.Fatalf("monitor not clean after Stop: groups=%d entries=%d scheduled=%v timer=%v", groups, entries, scheduled, timer)
		}
		if ctx.Err() != nil {
			t.Fatalf("Stop unexpectedly canceled member stream: %v", context.Cause(ctx))
		}
	})
}

func TestInstanceProxyDedupTouchesActivityOncePerGroup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			k        = 10
			interval = 10 * time.Second
		)
		rec := &recordingActivity{done: make(chan struct{}, k*2)}
		authz := &dedupTestAuthorizer{}
		p := NewInstanceProxy(InstanceOptions{
			Logger:                       slog.New(slog.NewTextHandler(io.Discard, nil)),
			EnvDomain:                    "env.test",
			Authorizer:                   authz,
			Activity:                     rec,
			WebSocketReauthorizeInterval: interval,
		}).(*instanceProxy)

		route := baseDedupRoute()
		route.TunnelGeneration = ""
		ctxs := make([]context.Context, k)
		cancels := make([]context.CancelCauseFunc, k)
		unregs := make([]func(), k)
		for i := range k {
			ctxs[i], cancels[i] = context.WithCancelCause(t.Context())
			unregs[i] = p.monitor.register(ctxs[i], cancels[i], cloneRoute(route))
		}
		defer func() {
			for i := range k {
				unregs[i]()
				cancels[i](nil)
			}
		}()
		synctest.Wait()

		time.Sleep(interval)
		synctest.Wait()
		<-rec.done

		if got := authz.calls(); got != 1 {
			t.Fatalf("reauthCalls = %d, want 1", got)
		}
		rec.mu.Lock()
		gotTouches := len(rec.calls)
		rec.mu.Unlock()
		if gotTouches != 1 {
			t.Fatalf("TouchActivity calls = %d, want 1 (k=%d streams deduplicated into 1 group)", gotTouches, k)
		}
	})
}

func BenchmarkStreamMonitorDedup(b *testing.B) {
	const (
		k             = 10
		reauthLatency = time.Millisecond
		interval      = 24 * time.Hour
	)

	runBench := func(b *testing.B, identical bool) {
		var (
			reauthCalls atomic.Int64
			touchCalls  atomic.Int64
			tickWG      sync.WaitGroup
		)
		wantPerTick := k
		if identical {
			wantPerTick = 1
		}
		authz := &dedupTestAuthorizer{
			fn: func(ctx context.Context, _, _, _ string) (Route, error) {
				reauthCalls.Add(1)
				time.Sleep(reauthLatency)
				return cloneRoute(*RequestAccess(ctx).Binding), nil
			},
		}
		m := &streamMonitor{
			interval:   interval,
			authorizer: authz,
			onSuccess: func(Route) {
				touchCalls.Add(1)
				tickWG.Done()
			},
		}
		defer m.Stop()

		base := baseDedupRoute()
		base.TunnelGeneration = ""
		unregs := make([]func(), k)
		cancels := make([]context.CancelCauseFunc, k)
		for i := range k {
			r := cloneRoute(base)
			if !identical {
				r.SessionID = fmt.Sprintf("ses_%d", i)
			}
			ctx, cancel := context.WithCancelCause(context.Background())
			cancels[i] = cancel
			unregs[i] = m.register(ctx, cancel, r)
		}
		defer func() {
			for i := range k {
				unregs[i]()
				cancels[i](nil)
			}
		}()

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			tickWG.Add(wantPerTick)
			past := time.Now().Add(-time.Millisecond)
			m.mu.Lock()
			if m.timer != nil {
				m.timer.Stop()
				m.timer = nil
			}
			for _, g := range m.groups {
				g.nextCheck = past
			}
			m.timerGen++
			gen := m.timerGen
			m.scheduled = true
			m.fireAt = past
			m.mu.Unlock()

			m.onTick(gen)
			tickWG.Wait()
		}
		b.StopTimer()

		b.ReportMetric(float64(reauthCalls.Load())/float64(b.N), "reauth_calls/op")
		b.ReportMetric(float64(touchCalls.Load())/float64(b.N), "touch_calls/op")
	}

	b.Run("Before_10DistinctKeys", func(b *testing.B) {
		runBench(b, false)
	})
	b.Run("After_10IdenticalDedup", func(b *testing.B) {
		runBench(b, true)
	})
}
