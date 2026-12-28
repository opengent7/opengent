package service

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type mcpPolicyMockState struct {
	mu           sync.RWMutex
	state        string
	allowMCP     bool
	policyErr    error
	policyNoRows bool
	instanceID   string
	tenantID     string
	userID       string
	sessionID    string
	apiTokenID   string
	apiToken     string
	ticket       string
	now          time.Time

	txCalls       atomic.Int64
	queryCalls    atomic.Int64
	policyQueries atomic.Int64
	rtts          atomic.Int64
	rttDelay      time.Duration
}

func (m *mcpPolicyMockState) sleepRTT() {
	m.rtts.Add(1)
	if m.rttDelay > 0 {
		time.Sleep(m.rttDelay)
	}
}

func (m *mcpPolicyMockState) getPolicy() (bool, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.allowMCP, m.policyNoRows, m.policyErr
}

func (m *mcpPolicyMockState) setAllowMCP(allowed bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.allowMCP = allowed
}

func (m *mcpPolicyMockState) getInstanceState() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.state
}

func (m *mcpPolicyMockState) setInstanceState(st string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state = st
}

func (m *mcpPolicyMockState) resetCounters() {
	m.txCalls.Store(0)
	m.queryCalls.Store(0)
	m.policyQueries.Store(0)
	m.rtts.Store(0)
}

type mcpPolicyMockDB struct {
	sqlc.DBTX
	st *mcpPolicyMockState
}

func (d mcpPolicyMockDB) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	d.st.queryCalls.Add(1)
	d.st.sleepRTT()
	return pgconn.NewCommandTag("OK"), nil
}

func (d mcpPolicyMockDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	d.st.queryCalls.Add(1)
	d.st.sleepRTT()
	if strings.Contains(query, "-- name: ListUserApiTokens ") {
		return &singleAPITokenRows{
			token: sqlc.ApiToken{
				ID:        d.st.apiTokenID,
				UserID:    d.st.userID,
				Scopes:    []string{ScopeWrite},
				ExpiresAt: pgtype.Timestamptz{Time: d.st.now.Add(time.Hour), Valid: true},
			},
		}, nil
	}
	return emptyRows{}, nil
}

func (d mcpPolicyMockDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	d.st.queryCalls.Add(1)
	d.st.sleepRTT()
	switch {
	case strings.Contains(query, "-- name: GetActiveApiTokenByID "):
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = d.st.apiTokenID
			*dest[1].(*[]string) = []string{ScopeWrite}
			*dest[2].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: d.st.now.Add(time.Hour), Valid: true}
			return nil
		}}
	case strings.Contains(query, "-- name: GetActiveApiTokenUser "):
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = d.st.apiTokenID
			*dest[1].(*[]string) = []string{ScopeWrite}
			*dest[3].(*string) = d.st.userID
			*dest[4].(*string) = "owner@example.com"
			*dest[5].(*string) = "active"
			*dest[6].(*bool) = false
			*dest[7].(*bool) = false
			return nil
		}}
	case strings.Contains(query, "-- name: GetActiveSessionUser "), strings.Contains(query, "-- name: GetUser "):
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = d.st.userID
			*dest[4].(*string) = "active"
			*dest[6].(*bool) = false
			return nil
		}}
	case strings.Contains(query, "-- name: GetInstanceRoute "):
		instState := d.st.getInstanceState()
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = d.st.instanceID
			*dest[1].(*string) = d.st.tenantID
			*dest[2].(*string) = "prj_1"
			*dest[3].(*string) = d.st.userID
			*dest[4].(*string) = instState
			*dest[5].(*pgtype.Text) = pgtype.Text{String: "nod_1", Valid: true}
			*dest[6].(*string) = "rtv_1"
			*dest[8].(*pgtype.Text) = pgtype.Text{String: "op_1", Valid: true}
			*dest[9].(*bool) = false
			*dest[10].(*int64) = 1
			*dest[11].(*int64) = 1
			*dest[12].(*string) = "active"
			*dest[13].(*string) = "active"
			*dest[14].(*string) = "active"
			*dest[15].(*bool) = true
			return nil
		}}
	case strings.Contains(query, "-- name: GetTenantSecurityPolicy "):
		d.st.policyQueries.Add(1)
		allowed, noRows, perr := d.st.getPolicy()
		if perr != nil {
			return funcRow{scan: func(...any) error { return perr }}
		}
		if noRows {
			return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		raw := []byte(`{"allow_mcp_endpoint":false}`)
		if allowed {
			raw = []byte(`{"allow_mcp_endpoint":true}`)
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = raw
			return nil
		}}
	case strings.Contains(query, "-- name: GetPlatformT3Policy "), strings.Contains(query, "-- name: GetTenantT3Policy "):
		return allowRemotePolicyRow()
	case strings.Contains(query, "-- name: GetRuntimeVersionByID "):
		return runtimeVersionTestRow{rv: sqlc.RuntimeVersion{ID: "rtv_1"}}
	case strings.Contains(query, "-- name: ConsumeGatewayTicket "):
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = d.st.instanceID
			*dest[1].(*string) = d.st.userID
			*dest[2].(*string) = d.st.sessionID
			*dest[3].(*string) = GatewayTicketPurposeInstance
			*dest[4].(*int32) = 0
			*dest[5].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: d.st.now.Add(time.Minute), Valid: true}
			*dest[6].(*pgtype.Text) = pgtype.Text{String: "owner", Valid: true}
			*dest[7].(*pgtype.Text) = pgtype.Text{Valid: false}
			*dest[8].(*[]string) = []string{"orchestration:read", "orchestration:operate", "settings:write", "providers:manage", "environment:maintain", "preview:operate", "diagnostics:read", "terminal:read", "terminal:operate", "source-control:write", "filesystem:read", "filesystem:write"}
			*dest[9].(*pgtype.Text) = pgtype.Text{String: "absent", Valid: true}
			*dest[10].(*[]byte) = nil
			*dest[11].(*pgtype.Text) = pgtype.Text{String: "op_1", Valid: true}
			*dest[12].(*pgtype.Text) = pgtype.Text{String: "rtv_1", Valid: true}
			*dest[13].(*pgtype.Int8) = pgtype.Int8{Int64: 1, Valid: true}
			*dest[14].(*pgtype.Int8) = pgtype.Int8{Int64: 1, Valid: true}
			return nil
		}}
	default:
		return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
	}
}

type singleAPITokenRows struct {
	pgx.Rows
	token sqlc.ApiToken
	read  bool
}

func (r *singleAPITokenRows) Close()     {}
func (r *singleAPITokenRows) Err() error { return nil }
func (r *singleAPITokenRows) Next() bool {
	if r.read {
		return false
	}
	r.read = true
	return true
}

func (r *singleAPITokenRows) Scan(dest ...any) error {
	*dest[0].(*string) = r.token.ID
	*dest[1].(*string) = r.token.UserID
	*dest[2].(*string) = r.token.Name
	*dest[3].(*string) = r.token.TokenHash
	*dest[4].(*string) = r.token.Prefix
	*dest[5].(*string) = r.token.Last4
	*dest[6].(*[]string) = r.token.Scopes
	*dest[7].(*pgtype.Timestamptz) = r.token.ExpiresAt
	*dest[8].(*pgtype.Timestamptz) = r.token.LastUsedAt
	*dest[9].(*pgtype.Timestamptz) = r.token.RevokedAt
	*dest[10].(*pgtype.Timestamptz) = r.token.CreatedAt
	*dest[11].(*pgtype.Timestamptz) = r.token.UpdatedAt
	return nil
}

type mcpPolicyMockStore struct {
	st *mcpPolicyMockState
	q  *sqlc.Queries
}

func newMCPPolicyMockStore(st *mcpPolicyMockState) *mcpPolicyMockStore {
	return &mcpPolicyMockStore{st: st, q: sqlc.New(mcpPolicyMockDB{st: st})}
}

func (s *mcpPolicyMockStore) Queries() *sqlc.Queries { return s.q }

func (s *mcpPolicyMockStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	s.st.txCalls.Add(1)
	s.st.sleepRTT()
	if err := fn(s.q); err != nil {
		s.st.sleepRTT()
		return err
	}
	s.st.sleepRTT()
	return nil
}

func (s *mcpPolicyMockStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	s.st.txCalls.Add(1)
	s.st.sleepRTT()
	if err := fn(s.q); err != nil {
		s.st.sleepRTT()
		return err
	}
	s.st.sleepRTT()
	return nil
}

func (s *mcpPolicyMockStore) WithScopeTx(context.Context, store.Scope, func(*sqlc.Queries, pgx.Tx) error) error {
	return errors.New("not implemented")
}

func (s *mcpPolicyMockStore) WithAdvisoryLock(context.Context, string, func(store.SessionTxRunner) error) error {
	return errors.New("not implemented")
}

func (s *mcpPolicyMockStore) TryWithAdvisoryLock(context.Context, string, func() error) (bool, error) {
	return false, errors.New("not implemented")
}

func (s *mcpPolicyMockStore) Notify(context.Context, string, string) error { return nil }

type staticTokenVerifier struct {
	userID    string
	sessionID string
	expiresAt time.Time
}

func (v staticTokenVerifier) Verify(token string) (*auth.Claims, error) {
	if token != "owner-jwt" {
		return nil, errors.New("invalid token")
	}
	return &auth.Claims{
		SessionID: v.sessionID,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   v.userID,
			ExpiresAt: jwt.NewNumericDate(v.expiresAt),
		},
	}, nil
}

type funcWaker struct {
	fn func(ctx context.Context, tenantID, instanceID, userID string) error
}

func (w funcWaker) WakeForAccess(ctx context.Context, tenantID, instanceID, userID string) error {
	return w.fn(ctx, tenantID, instanceID, userID)
}

func withMCPRequestContext(t testing.TB, path string, previewPort int) context.Context {
	t.Helper()
	var captured context.Context
	instID := ids.New(ids.Instance)
	proxy := gateway.NewInstanceProxy(gateway.InstanceOptions{
		EnvDomain: "env.example",
		Authorizer: captureContextAuthorizer{onCall: func(ctx context.Context) {
			captured = ctx
		}},
		MCP: captureContextMCPAuthorizer{onCall: func(ctx context.Context) {
			captured = ctx
		}},
	})
	if previewPort != 0 {
		pProxy := gateway.NewPreviewProxy(gateway.PreviewOptions{
			PreviewDomain: "prev.example",
			Authorizer: captureContextAuthorizer{onCall: func(ctx context.Context) {
				captured = ctx
			}},
		})
		req := httptest.NewRequest(http.MethodGet, "https://3000-"+instID+".prev.example"+path, nil)
		req.Header.Set(gateway.AuthorizationHeader, "Bearer tok")
		pProxy.ServeHTTP(httptest.NewRecorder(), req)
		if captured == nil {
			t.Fatalf("PreviewProxy did not invoke authorizer for preview port %d path %s", previewPort, path)
		}
		return captured
	}
	req := httptest.NewRequest(http.MethodPost, "https://"+instID+".env.example"+path, nil)
	req.Header.Set(gateway.AuthorizationHeader, "Bearer tok")
	proxy.ServeHTTP(httptest.NewRecorder(), req)
	if captured == nil {
		t.Fatalf("InstanceProxy did not invoke authorizer for path %s", path)
	}
	return captured
}

type captureContextAuthorizer struct {
	onCall func(context.Context)
}

func (a captureContextAuthorizer) AuthorizeToken(ctx context.Context, _, _ string, _ bool) (gateway.Route, error) {
	a.onCall(ctx)
	return gateway.Route{}, errs.New(errs.CodeUnauthenticated, "stop")
}

func (a captureContextAuthorizer) AuthorizeTicket(ctx context.Context, _, _ string, _ bool) (gateway.Route, error) {
	a.onCall(ctx)
	return gateway.Route{}, errs.New(errs.CodeUnauthenticated, "stop")
}

func (a captureContextAuthorizer) AuthorizePreviewTicket(ctx context.Context, _, _ string, _ int, _ bool) (gateway.Route, error) {
	a.onCall(ctx)
	return gateway.Route{}, errs.New(errs.CodeUnauthenticated, "stop")
}

func (a captureContextAuthorizer) AuthorizeSession(ctx context.Context, _, _, _ string, _ bool) (gateway.Route, error) {
	a.onCall(ctx)
	return gateway.Route{}, errs.New(errs.CodeUnauthenticated, "stop")
}

func (a captureContextAuthorizer) ReauthorizeSession(ctx context.Context, _, _, _ string) (gateway.Route, error) {
	a.onCall(ctx)
	return gateway.Route{}, errs.New(errs.CodeUnauthenticated, "stop")
}

type captureContextMCPAuthorizer struct {
	onCall func(context.Context)
}

func (a captureContextMCPAuthorizer) AuthorizeAPIToken(ctx context.Context, _, _ string) (gateway.Route, error) {
	a.onCall(ctx)
	return gateway.Route{}, errs.New(errs.CodeUnauthenticated, "stop")
}

func (a captureContextMCPAuthorizer) TenantAllowsMCP(context.Context, string) (bool, error) {
	return false, nil
}

func TestResolveRouteMCPPolicyChecked(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	baseRow := sqlc.GetInstanceRouteRow{
		ID:               "ins_1",
		TenantID:         "tnt_1",
		ProjectID:        "prj_1",
		OwnerID:          "usr_owner",
		State:            string(domain.StateRunning),
		TenantStatus:     "active",
		ProjectStatus:    "active",
		MembershipStatus: "active",
		OwnerInProject:   true,
		RuntimeVersionID: "rtv_1",
	}

	mcpCtx := withMCPRequestContext(t, "/mcp", 0)
	exchangeCtx := withMCPRequestContext(t, "/api/opengent/mcp-client-session", 0)
	normalCtx := withMCPRequestContext(t, "/api/rpc", 0)
	previewCtx := withMCPRequestContext(t, "/index.html", 3000)

	if !gateway.RequestAccess(mcpCtx).MCP || !gateway.RequestAccess(exchangeCtx).MCP {
		t.Fatal("expected AccessRequest.MCP=true for /mcp and /api/opengent/mcp-client-session")
	}
	if gateway.RequestAccess(normalCtx).MCP || gateway.RequestAccess(previewCtx).MCP || gateway.RequestAccess(previewCtx).PreviewPort != 3000 {
		t.Fatalf("unexpected non-MCP AccessRequest: normal=%+v preview=%+v", gateway.RequestAccess(normalCtx), gateway.RequestAccess(previewCtx))
	}

	tests := []struct {
		name              string
		ctx               context.Context
		identity          InstanceRoute
		allowMCP          bool
		policyErr         error
		wantCode          errs.Code
		wantChecked       bool
		wantPolicyQueries int64
	}{
		{
			name:              "MCP endpoint with policy enabled sets MCPPolicyChecked=true",
			ctx:               mcpCtx,
			identity:          InstanceRoute{UserID: "usr_owner", SessionID: "ses_1"},
			allowMCP:          true,
			wantChecked:       true,
			wantPolicyQueries: 1,
		},
		{
			name:              "MCP exchange path with policy enabled sets MCPPolicyChecked=true",
			ctx:               exchangeCtx,
			identity:          InstanceRoute{UserID: "usr_owner", SessionID: "ses_1"},
			allowMCP:          true,
			wantChecked:       true,
			wantPolicyQueries: 1,
		},
		{
			name:              "MCP endpoint with API token and policy enabled sets MCPPolicyChecked=true",
			ctx:               mcpCtx,
			identity:          InstanceRoute{UserID: "usr_owner", APITokenID: "tok_1", APITokenScopes: []string{ScopeWrite}},
			allowMCP:          true,
			wantChecked:       true,
			wantPolicyQueries: 1,
		},
		{
			name:              "MCP endpoint with policy disabled returns NotFound(endpoint)",
			ctx:               mcpCtx,
			identity:          InstanceRoute{UserID: "usr_owner", SessionID: "ses_1"},
			allowMCP:          false,
			wantCode:          errs.CodeNotFound,
			wantChecked:       false,
			wantPolicyQueries: 1,
		},
		{
			name:              "MCP endpoint with policy DB error fails closed",
			ctx:               mcpCtx,
			identity:          InstanceRoute{UserID: "usr_owner", SessionID: "ses_1"},
			policyErr:         errors.New("db error"),
			wantCode:          errs.CodeInternal,
			wantChecked:       false,
			wantPolicyQueries: 1,
		},
		{
			name:              "Non-MCP path skips policy query and leaves MCPPolicyChecked=false",
			ctx:               normalCtx,
			identity:          InstanceRoute{UserID: "usr_owner", SessionID: "ses_1"},
			allowMCP:          true,
			wantChecked:       false,
			wantPolicyQueries: 0,
		},
		{
			name:              "Pre-populated identity.MCPPolicyChecked=true is reset to false on non-MCP path",
			ctx:               normalCtx,
			identity:          InstanceRoute{UserID: "usr_owner", SessionID: "ses_1", MCPPolicyChecked: true},
			allowMCP:          true,
			wantChecked:       false,
			wantPolicyQueries: 0,
		},
		{
			name:              "Pre-populated identity.MCPPolicyChecked=true is reset and rejected when policy disabled on MCP path",
			ctx:               mcpCtx,
			identity:          InstanceRoute{UserID: "usr_owner", SessionID: "ses_1", MCPPolicyChecked: true},
			allowMCP:          false,
			wantCode:          errs.CodeNotFound,
			wantChecked:       false,
			wantPolicyQueries: 1,
		},
		{
			name:              "Preview port leaves MCPPolicyChecked=false",
			ctx:               previewCtx,
			identity:          InstanceRoute{UserID: "usr_owner", SessionID: "ses_1", MCPPolicyChecked: true},
			allowMCP:          true,
			wantChecked:       false,
			wantPolicyQueries: 0,
		},
		{
			name:              "API token without req.MCP enforces policy but keeps MCPPolicyChecked=false",
			ctx:               normalCtx,
			identity:          InstanceRoute{UserID: "usr_owner", APITokenID: "tok_1", APITokenScopes: []string{ScopeWrite}},
			allowMCP:          true,
			wantChecked:       false,
			wantPolicyQueries: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := &mcpPolicyMockState{
				state:      string(domain.StateRunning),
				allowMCP:   tc.allowMCP,
				policyErr:  tc.policyErr,
				instanceID: baseRow.ID,
				tenantID:   baseRow.TenantID,
				userID:     baseRow.OwnerID,
				sessionID:  "ses_1",
				now:        now,
			}
			q := sqlc.New(mcpPolicyMockDB{st: st})
			route, err := resolveRoute(tc.ctx, q, baseRow, tc.identity, now)
			if tc.wantCode != "" {
				if err == nil || errs.From(err).Code != tc.wantCode {
					t.Fatalf("resolveRoute err = %v, want code %q", err, tc.wantCode)
				}
				if route.MCPPolicyChecked {
					t.Fatal("failed resolveRoute must return MCPPolicyChecked=false")
				}
			} else {
				if err != nil {
					t.Fatalf("resolveRoute unexpected err = %v", err)
				}
				if route.MCPPolicyChecked != tc.wantChecked {
					t.Fatalf("route.MCPPolicyChecked = %v, want %v", route.MCPPolicyChecked, tc.wantChecked)
				}
			}
			if got := st.policyQueries.Load(); got != tc.wantPolicyQueries {
				t.Fatalf("GetTenantSecurityPolicy queries = %d, want %d", got, tc.wantPolicyQueries)
			}
		})
	}
}

func TestInstanceAccessServiceWakeReauthorizesMCPPolicy(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	mcpCtx := withMCPRequestContext(t, "/mcp", 0)

	t.Run("policy stays enabled across wake and re-checks post-wake", func(t *testing.T) {
		st := &mcpPolicyMockState{
			state:      string(domain.StateHibernated),
			allowMCP:   true,
			instanceID: ids.New(ids.Instance),
			tenantID:   ids.New(ids.Tenant),
			userID:     ids.New(ids.User),
			apiTokenID: "tok_1",
			apiToken:   APITokenPrefix + "valid-token",
			now:        now,
		}
		ms := newMCPPolicyMockStore(st)
		var woke bool
		waker := funcWaker{fn: func(ctx context.Context, _, _, _ string) error {
			woke = true
			if bound := gateway.RequestAccess(ctx).Binding; bound == nil || bound.MCPPolicyChecked {
				t.Fatalf("wake binding must NEVER carry MCPPolicyChecked=true, got %+v", bound)
			}
			st.setInstanceState(string(domain.StateRunning))
			return nil
		}}
		svc := NewInstanceAccessService(ms, nil, fixedClock(now), waker)
		route, err := svc.AuthorizeAPIToken(mcpCtx, st.apiToken, st.instanceID)
		if err != nil {
			t.Fatalf("AuthorizeAPIToken across wake failed: %v", err)
		}
		if !woke {
			t.Fatal("expected WakeForAccess to be called")
		}
		if !route.MCPPolicyChecked {
			t.Fatal("post-wake route must have MCPPolicyChecked=true")
		}
		if got := st.policyQueries.Load(); got != 2 {
			t.Fatalf("expected 2 GetTenantSecurityPolicy checks (pre-wake + post-wake), got %d", got)
		}
	})

	t.Run("policy disabled during wake rejects post-wake authorization", func(t *testing.T) {
		st := &mcpPolicyMockState{
			state:      string(domain.StateHibernated),
			allowMCP:   true,
			instanceID: ids.New(ids.Instance),
			tenantID:   ids.New(ids.Tenant),
			userID:     ids.New(ids.User),
			apiTokenID: "tok_1",
			apiToken:   APITokenPrefix + "valid-token",
			now:        now,
		}
		ms := newMCPPolicyMockStore(st)
		waker := funcWaker{fn: func(_ context.Context, _, _, _ string) error {
			st.setAllowMCP(false)
			st.setInstanceState(string(domain.StateRunning))
			return nil
		}}
		svc := NewInstanceAccessService(ms, nil, fixedClock(now), waker)
		route, err := svc.AuthorizeAPIToken(mcpCtx, st.apiToken, st.instanceID)
		if err == nil || errs.From(err).Code != errs.CodeNotFound {
			t.Fatalf("expected NOT_FOUND when policy disabled during wake, got route=%+v err=%v", route, err)
		}
		if route.MCPPolicyChecked {
			t.Fatal("rejected wake route must have MCPPolicyChecked=false")
		}
		if got := st.policyQueries.Load(); got != 2 {
			t.Fatalf("expected 2 GetTenantSecurityPolicy checks (pre-wake + post-wake), got %d", got)
		}
	})
}

type gatewayAppAuthorizerAdapter struct {
	s *InstanceAccessService
}

func (a gatewayAppAuthorizerAdapter) AuthorizeToken(ctx context.Context, token, instanceID string, wake bool) (gateway.Route, error) {
	return a.s.AuthorizeToken(ctx, token, instanceID, wake)
}

func (a gatewayAppAuthorizerAdapter) AuthorizeTicket(ctx context.Context, ticket, instanceID string, wake bool) (gateway.Route, error) {
	return a.s.AuthorizeTicket(ctx, ticket, instanceID, wake)
}

func (a gatewayAppAuthorizerAdapter) AuthorizePreviewTicket(ctx context.Context, ticket, instanceID string, port int, wake bool) (gateway.Route, error) {
	return a.s.AuthorizePreviewTicket(ctx, ticket, instanceID, port, wake)
}

func (a gatewayAppAuthorizerAdapter) AuthorizeSession(ctx context.Context, userID, sessionID, instanceID string, wake bool) (gateway.Route, error) {
	return a.s.AuthorizeSession(ctx, userID, sessionID, instanceID, wake)
}

func (a gatewayAppAuthorizerAdapter) ReauthorizeSession(ctx context.Context, userID, sessionID, instanceID string) (gateway.Route, error) {
	return a.s.ReauthorizeSession(ctx, userID, sessionID, instanceID)
}

type gatewayAppMCPAdapter struct {
	access               *InstanceAccessService
	policy               *MCPEndpointService
	tenantAllowsMCPCalls atomic.Int64
	stripPolicyChecked   bool
}

func (a *gatewayAppMCPAdapter) AuthorizeAPIToken(ctx context.Context, token, instanceID string) (gateway.Route, error) {
	r, err := a.access.AuthorizeAPIToken(ctx, token, instanceID)
	if a.stripPolicyChecked {
		r.MCPPolicyChecked = false
	}
	return r, err
}

func (a *gatewayAppMCPAdapter) TenantAllowsMCP(ctx context.Context, tenantID string) (bool, error) {
	a.tenantAllowsMCPCalls.Add(1)
	return a.policy.TenantAllowsMCP(ctx, tenantID)
}

type legacyStripAuthorizer struct {
	gateway.Authorizer
}

func (a legacyStripAuthorizer) AuthorizeToken(ctx context.Context, token, instanceID string, wake bool) (gateway.Route, error) {
	r, err := a.Authorizer.AuthorizeToken(ctx, token, instanceID, wake)
	r.MCPPolicyChecked = false
	return r, err
}

func (a legacyStripAuthorizer) AuthorizeSession(ctx context.Context, userID, sessionID, instanceID string, wake bool) (gateway.Route, error) {
	r, err := a.Authorizer.AuthorizeSession(ctx, userID, sessionID, instanceID, wake)
	r.MCPPolicyChecked = false
	return r, err
}

type errStreamOpener struct {
	calls atomic.Int64
}

func (s *errStreamOpener) OpenStream(context.Context, string, string, uint32) (net.Conn, error) {
	s.calls.Add(1)
	return nil, errors.New("authorized-sentinel-stream-stop")
}

func TestGatewayMCPFullPipelineDedupsSecondPolicyTX(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	st := &mcpPolicyMockState{
		state:      string(domain.StateRunning),
		allowMCP:   true,
		instanceID: ids.New(ids.Instance),
		tenantID:   ids.New(ids.Tenant),
		userID:     ids.New(ids.User),
		sessionID:  ids.New(ids.Session),
		apiTokenID: "tok_1",
		apiToken:   APITokenPrefix + "valid-token",
		ticket:     GatewayTicketPrefix + "valid-ticket",
		now:        now,
	}
	ms := newMCPPolicyMockStore(st)
	verifier := staticTokenVerifier{userID: st.userID, sessionID: st.sessionID, expiresAt: now.Add(time.Hour)}
	access := NewInstanceAccessService(ms, verifier, fixedClock(now), nil)
	mcpSvc := NewMCPEndpointService(ms, nil, nil)
	cookieKey := gateway.DeriveCookieKey([]byte("mcp-pipeline-test-seed-32-bytes!"))

	t.Run("AuthorizeTicket with AccessRequest.MCP sets MCPPolicyChecked=true", func(t *testing.T) {
		st.resetCounters()
		mcpCtx := withMCPRequestContext(t, "/mcp", 0)
		route, err := access.AuthorizeTicket(mcpCtx, st.ticket, st.instanceID, false)
		if err != nil {
			t.Fatalf("AuthorizeTicket: %v", err)
		}
		if !route.MCPPolicyChecked {
			t.Fatal("AuthorizeTicket with AccessRequest.MCP=true must set MCPPolicyChecked=true")
		}
		if got := st.policyQueries.Load(); got != 1 {
			t.Fatalf("policy queries = %d, want 1", got)
		}
	})

	for _, tc := range []struct {
		name   string
		method string
		path   string
		auth   string
	}{
		{"/mcp with API token", http.MethodPost, "/mcp", st.apiToken},
		{"/mcp with JWT", http.MethodPost, "/mcp", "owner-jwt"},
		{"/api/opengent/mcp-client-session with JWT", http.MethodPost, "/api/opengent/mcp-client-session", "owner-jwt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st.resetCounters()
			st.setAllowMCP(true)
			mcpAdapter := &gatewayAppMCPAdapter{access: access, policy: mcpSvc}
			streams := &errStreamOpener{}
			proxy := gateway.NewInstanceProxy(gateway.InstanceOptions{
				EnvDomain:    "env.example",
				Authorizer:   gatewayAppAuthorizerAdapter{s: access},
				MCP:          mcpAdapter,
				Streams:      streams,
				PublicScheme: "https",
				CookieKey:    cookieKey,
				Now:          func() time.Time { return now },
			})
			req := httptest.NewRequest(tc.method, "https://"+st.instanceID+".env.example"+tc.path, nil)
			req.Header.Set(gateway.AuthorizationHeader, "Bearer "+tc.auth)
			rec := httptest.NewRecorder()
			proxy.ServeHTTP(rec, req)

			if streams.calls.Load() != 1 {
				t.Fatalf("expected OpenStream to be called once after authorization, got %d (status=%d body=%s)", streams.calls.Load(), rec.Code, rec.Body.String())
			}
			if got := mcpAdapter.tenantAllowsMCPCalls.Load(); got != 0 {
				t.Fatalf("duplicate MCPEndpointService.TenantAllowsMCP calls = %d, want 0", got)
			}
			if got := st.txCalls.Load(); got != 1 {
				t.Fatalf("DB WithScope TX calls = %d, want 1", got)
			}
			if got := st.policyQueries.Load(); got != 1 {
				t.Fatalf("GetTenantSecurityPolicy queries = %d, want 1", got)
			}

			st.resetCounters()
			st.setAllowMCP(false)
			streams.calls.Store(0)
			rec2 := httptest.NewRecorder()
			proxy.ServeHTTP(rec2, req.Clone(context.Background()))
			if rec2.Code != http.StatusNotFound {
				t.Fatalf("policy-off status = %d, want 404", rec2.Code)
			}
			if streams.calls.Load() != 0 {
				t.Fatal("policy-off request must never reach OpenStream")
			}
			if got := mcpAdapter.tenantAllowsMCPCalls.Load(); got != 0 {
				t.Fatalf("policy-off TenantAllowsMCP calls = %d, want 0", got)
			}
			if got := st.txCalls.Load(); got != 1 {
				t.Fatalf("policy-off DB TX calls = %d, want 1", got)
			}
		})
	}

	t.Run("og_gw cookie on /mcp and /api/opengent/mcp-client-session", func(t *testing.T) {
		st.setAllowMCP(true)
		mcpAdapter := &gatewayAppMCPAdapter{access: access, policy: mcpSvc}
		streams := &errStreamOpener{}
		proxy := gateway.NewInstanceProxy(gateway.InstanceOptions{
			EnvDomain:    "env.example",
			Authorizer:   gatewayAppAuthorizerAdapter{s: access},
			MCP:          mcpAdapter,
			Streams:      streams,
			PublicScheme: "https",
			CookieKey:    cookieKey,
			Now:          func() time.Time { return now },
		})
		sessReq := httptest.NewRequest(http.MethodGet, "https://"+st.instanceID+".env.example/_og/session", nil)
		sessReq.Header.Set(gateway.AuthorizationHeader, "Bearer owner-jwt")
		sessRec := httptest.NewRecorder()
		proxy.ServeHTTP(sessRec, sessReq)
		if sessRec.Code != http.StatusNoContent {
			t.Fatalf("/_og/session status = %d, want 204 (body=%s)", sessRec.Code, sessRec.Body.String())
		}
		var gwCookie *http.Cookie
		for _, ck := range sessRec.Result().Cookies() {
			if ck.Name == gateway.SessionCookie {
				gwCookie = ck
			}
		}
		if gwCookie == nil {
			t.Fatal("expected og_gw cookie from /_og/session")
		}

		for _, path := range []string{"/mcp", "/api/opengent/mcp-client-session"} {
			st.resetCounters()
			mcpAdapter.tenantAllowsMCPCalls.Store(0)
			streams.calls.Store(0)
			req := httptest.NewRequest(http.MethodGet, "https://"+st.instanceID+".env.example"+path, nil)
			req.AddCookie(gwCookie)
			rec := httptest.NewRecorder()
			proxy.ServeHTTP(rec, req)
			if streams.calls.Load() != 1 {
				t.Fatalf("%s cookie: OpenStream calls = %d, want 1 (status=%d body=%s)", path, streams.calls.Load(), rec.Code, rec.Body.String())
			}
			if got := mcpAdapter.tenantAllowsMCPCalls.Load(); got != 0 {
				t.Fatalf("%s cookie: duplicate TenantAllowsMCP calls = %d, want 0", path, got)
			}
			if got := st.txCalls.Load(); got != 1 {
				t.Fatalf("%s cookie: DB TX calls = %d, want 1", path, got)
			}
			if got := st.policyQueries.Load(); got != 1 {
				t.Fatalf("%s cookie: GetTenantSecurityPolicy queries = %d, want 1", path, got)
			}
		}
	})
}

func BenchmarkGatewayMCPAuthorizePolicyDedup(b *testing.B) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			for _, sc := range []struct {
				name string
				path string
				auth string
			}{
				{name: "MCP_APIToken", path: "/mcp", auth: APITokenPrefix + "valid-token"},
				{name: "MCP_JWT", path: "/mcp", auth: "owner-jwt"},
				{name: "Exchange_JWT", path: "/api/opengent/mcp-client-session", auth: "owner-jwt"},
			} {
				b.Run(sc.name, func(b *testing.B) {
					for _, mode := range []struct {
						name   string
						before bool
					}{
						{name: "Before_DuplicatePolicyTX", before: true},
						{name: "After_DedupPolicyCheck", before: false},
					} {
						b.Run(mode.name, func(b *testing.B) {
							st := &mcpPolicyMockState{
								state:      string(domain.StateRunning),
								allowMCP:   true,
								instanceID: ids.New(ids.Instance),
								tenantID:   ids.New(ids.Tenant),
								userID:     ids.New(ids.User),
								sessionID:  ids.New(ids.Session),
								apiTokenID: "tok_1",
								apiToken:   APITokenPrefix + "valid-token",
								now:        now,
								rttDelay:   rtt.delay,
							}
							ms := newMCPPolicyMockStore(st)
							verifier := staticTokenVerifier{userID: st.userID, sessionID: st.sessionID, expiresAt: now.Add(time.Hour)}
							access := NewInstanceAccessService(ms, verifier, fixedClock(now), nil)
							mcpSvc := NewMCPEndpointService(ms, nil, nil)

							var authz gateway.Authorizer = gatewayAppAuthorizerAdapter{s: access}
							mcpAdapter := &gatewayAppMCPAdapter{access: access, policy: mcpSvc, stripPolicyChecked: mode.before}
							if mode.before {
								authz = legacyStripAuthorizer{Authorizer: authz}
							}
							streams := &errStreamOpener{}
							proxy := gateway.NewInstanceProxy(gateway.InstanceOptions{
								EnvDomain:    "env.example",
								Authorizer:   authz,
								MCP:          mcpAdapter,
								Streams:      streams,
								PublicScheme: "https",
								Now:          func() time.Time { return now },
							})
							url := "https://" + st.instanceID + ".env.example" + sc.path

							b.ResetTimer()
							for range b.N {
								req := httptest.NewRequest(http.MethodPost, url, nil)
								req.Header.Set(gateway.AuthorizationHeader, "Bearer "+sc.auth)
								rec := httptest.NewRecorder()
								proxy.ServeHTTP(rec, req)
							}
							b.StopTimer()
							if streams.calls.Load() != int64(b.N) {
								b.Fatalf("OpenStream calls = %d, want %d", streams.calls.Load(), b.N)
							}
							b.ReportMetric(float64(st.txCalls.Load())/float64(b.N), "txs/op")
							b.ReportMetric(float64(st.policyQueries.Load())/float64(b.N), "policy_queries/op")
							b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
						})
					}
				})
			}
		})
	}
}
