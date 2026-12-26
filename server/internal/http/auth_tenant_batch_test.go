package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/http/handler"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type spyFailureRecorder struct {
	mu      sync.Mutex
	entries []audit.Entry
}

func (r *spyFailureRecorder) RecordFailure(_ context.Context, e audit.Entry) error {
	r.mu.Lock()
	r.entries = append(r.entries, e)
	r.mu.Unlock()
	return nil
}

func (r *spyFailureRecorder) snapshot() []audit.Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]audit.Entry, len(r.entries))
	copy(out, r.entries)
	return out
}

type denyAllLimiter struct{ retry time.Duration }

func (l denyAllLimiter) Allow(string) (bool, time.Duration) { return false, l.retry }

type spyTenantAuthn struct {
	id               auth.Identity
	authErr          error
	resolution       tenant.Resolution
	authCalls        atomic.Int64
	authWithTenCalls atomic.Int64
	mu               sync.Mutex
	lastTenantRef    string
}

func (s *spyTenantAuthn) Authenticate(_ context.Context, _ string) (auth.Identity, error) {
	s.authCalls.Add(1)
	return s.id, s.authErr
}

func (s *spyTenantAuthn) AuthenticateWithTenant(_ context.Context, _, ref string) (auth.Identity, tenant.Resolution, error) {
	s.authWithTenCalls.Add(1)
	s.mu.Lock()
	s.lastTenantRef = ref
	s.mu.Unlock()
	if s.authErr != nil {
		return auth.Identity{}, tenant.Resolution{}, s.authErr
	}
	return s.id, s.resolution, nil
}

type spyTenantResolver struct {
	scope tenant.Scope
	err   error
	calls atomic.Int64
}

func (r *spyTenantResolver) Resolve(_ context.Context, _ auth.Identity, _ string) (tenant.Scope, error) {
	r.calls.Add(1)
	return r.scope, r.err
}

type middlewareProbeAPI struct {
	handler.API
	mu        sync.Mutex
	lastScope tenant.Scope
	lastID    auth.Identity
	lastOp    string
}

func (a *middlewareProbeAPI) record(ctx context.Context, op string) {
	sc, _ := tenant.FromContext(ctx)
	id, _ := auth.FromContext(ctx)
	a.mu.Lock()
	a.lastScope = sc
	a.lastID = id
	a.lastOp = op
	a.mu.Unlock()
}

func (a *middlewareProbeAPI) ListProjects(ctx context.Context, _ gen.ListProjectsRequestObject) (gen.ListProjectsResponseObject, error) {
	a.record(ctx, "ListProjects")
	return gen.ListProjects200JSONResponse{Items: []gen.Project{}}, nil
}

func (a *middlewareProbeAPI) CreateProject(ctx context.Context, _ gen.CreateProjectRequestObject) (gen.CreateProjectResponseObject, error) {
	a.record(ctx, "CreateProject")
	return gen.CreateProject201JSONResponse{}, nil
}

func (a *middlewareProbeAPI) GetTenant(ctx context.Context, _ gen.GetTenantRequestObject) (gen.GetTenantResponseObject, error) {
	a.record(ctx, "GetTenant")
	return gen.GetTenant200JSONResponse{}, nil
}

func (a *middlewareProbeAPI) UpdateTenant(ctx context.Context, _ gen.UpdateTenantRequestObject) (gen.UpdateTenantResponseObject, error) {
	a.record(ctx, "UpdateTenant")
	return gen.UpdateTenant200JSONResponse{}, nil
}

func (a *middlewareProbeAPI) SuspendTenant(ctx context.Context, _ gen.SuspendTenantRequestObject) (gen.SuspendTenantResponseObject, error) {
	a.record(ctx, "SuspendTenant")
	return gen.SuspendTenant200JSONResponse{}, nil
}

func (a *middlewareProbeAPI) RestoreTenant(ctx context.Context, _ gen.RestoreTenantRequestObject) (gen.RestoreTenantResponseObject, error) {
	a.record(ctx, "RestoreTenant")
	return gen.RestoreTenant200JSONResponse{}, nil
}

func (a *middlewareProbeAPI) SetTenantPlan(ctx context.Context, _ gen.SetTenantPlanRequestObject) (gen.SetTenantPlanResponseObject, error) {
	a.record(ctx, "SetTenantPlan")
	return gen.SetTenantPlan200JSONResponse{}, nil
}

func (a *middlewareProbeAPI) ListTargets(ctx context.Context, _ gen.ListTargetsRequestObject) (gen.ListTargetsResponseObject, error) {
	a.record(ctx, "ListTargets")
	return gen.ListTargets200JSONResponse{Items: []gen.Target{}}, nil
}

func (a *middlewareProbeAPI) GetMe(ctx context.Context, _ gen.GetMeRequestObject) (gen.GetMeResponseObject, error) {
	a.record(ctx, "GetMe")
	return gen.GetMe200JSONResponse{}, nil
}

func (a *middlewareProbeAPI) Logout(ctx context.Context, _ gen.LogoutRequestObject) (gen.LogoutResponseObject, error) {
	a.record(ctx, "Logout")
	return gen.Logout204Response{}, nil
}

func TestFusedAuthTenantMiddlewarePrecedenceAndAudit(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	validTID := ids.New(ids.Tenant)
	longRef := strings.Repeat("a", 80)

	t.Run("header route uses AuthenticateWithTenant and skips TenantResolver.Resolve", func(t *testing.T) {
		api := &middlewareProbeAPI{}
		authn := &spyTenantAuthn{
			id: auth.Identity{UserID: "usr_1", SessionID: "ses_1"},
			resolution: tenant.Resolution{
				Scope:    tenant.Scope{TenantID: validTID, Slug: "acme", Status: domain.TenantActive, Role: authz.Member},
				Resolved: true,
			},
		}
		resolver := &spyTenantResolver{}
		h, err := NewHandler(logger, api, Options{Authenticator: authn, Tenants: resolver})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, BaseURL+"/projects", nil)
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set(TenantHeader, validTID)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if authn.authWithTenCalls.Load() != 1 || authn.authCalls.Load() != 0 || resolver.calls.Load() != 0 {
			t.Fatalf("calls authWithTen=%d auth=%d resolve=%d", authn.authWithTenCalls.Load(), authn.authCalls.Load(), resolver.calls.Load())
		}
		if api.lastScope.TenantID != validTID || api.lastID.UserID != "usr_1" {
			t.Fatalf("probe scope=%+v id=%+v", api.lastScope, api.lastID)
		}
	})

	t.Run("path-param platform routes (SuspendTenant, SetTenantPlan) use raw :tenant and skip Resolve", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			method string
			path   string
			body   string
		}{
			{"SuspendTenant", http.MethodPost, BaseURL + "/tenants/" + validTID + ":suspend", `{}`},
			{"SetTenantPlan", http.MethodPut, BaseURL + "/tenants/" + validTID + "/plan", `{"plan_id":"pln_default"}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				api := &middlewareProbeAPI{}
				authn := &spyTenantAuthn{
					id: auth.Identity{UserID: "usr_super", SessionID: "ses_1", IsSuperAdmin: true},
					resolution: tenant.Resolution{
						Scope:    tenant.Scope{TenantID: validTID, Slug: "acme", Status: domain.TenantActive, SuperAdmin: true},
						Resolved: true,
					},
				}
				resolver := &spyTenantResolver{}
				aud := &spyFailureRecorder{}
				h, err := NewHandler(logger, api, Options{Authenticator: authn, Tenants: resolver, Audit: aud})
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
				req.Header.Set("Authorization", "Bearer tok")
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
				}
				if authn.authWithTenCalls.Load() != 1 || resolver.calls.Load() != 0 {
					t.Fatalf("authWithTen=%d resolve=%d, want 1/0", authn.authWithTenCalls.Load(), resolver.calls.Load())
				}
				if authn.lastTenantRef != validTID {
					t.Fatalf("lastTenantRef=%q, want %q", authn.lastTenantRef, validTID)
				}
			})
		}
	})

	t.Run("long >64-byte tenant header passes raw ref to AuthenticateWithTenant while audit truncates requested_tenant", func(t *testing.T) {
		api := &middlewareProbeAPI{}
		authn := &spyTenantAuthn{
			id:         auth.Identity{UserID: "usr_1", SessionID: "ses_1"},
			resolution: tenant.Resolution{Err: errs.NotFound("tenant"), Resolved: true},
		}
		resolver := &spyTenantResolver{}
		aud := &spyFailureRecorder{}
		h, err := NewHandler(logger, api, Options{Authenticator: authn, Tenants: resolver, Audit: aud})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, BaseURL+"/projects", strings.NewReader(`{"name":"p","slug":"p"}`))
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(TenantHeader, longRef)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status=%d body=%s, want 404", rec.Code, rec.Body.String())
		}
		if authn.lastTenantRef != longRef {
			t.Fatalf("lastTenantRef len=%d, want full %d", len(authn.lastTenantRef), len(longRef))
		}
		if resolver.calls.Load() != 0 {
			t.Fatalf("resolver called %d times, want 0", resolver.calls.Load())
		}
		entries := aud.snapshot()
		if len(entries) != 1 || entries[0].Result != audit.ResultFailure || entries[0].Params["requested_tenant"] != longRef[:64] {
			t.Fatalf("unexpected failure audit entries: %+v", entries)
		}
	})

	t.Run("tenantNone routes (GetMe, Logout) ignore X-OpenGent-Tenant and call Authenticate only", func(t *testing.T) {
		for _, tc := range []struct {
			method string
			path   string
			body   string
			want   int
		}{
			{http.MethodGet, BaseURL + "/me", "", http.StatusOK},
			{http.MethodPost, BaseURL + "/auth/logout", `{}`, http.StatusNoContent},
		} {
			api := &middlewareProbeAPI{}
			authn := &spyTenantAuthn{
				id: auth.Identity{UserID: "usr_1", SessionID: "ses_1"},
			}
			resolver := &spyTenantResolver{}
			h, err := NewHandler(logger, api, Options{Authenticator: authn, Tenants: resolver})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer tok")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(TenantHeader, validTID)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("%s %s status=%d body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
			}
			if authn.authCalls.Load() != 1 || authn.authWithTenCalls.Load() != 0 || resolver.calls.Load() != 0 {
				t.Fatalf("%s %s calls auth=%d authWithTen=%d resolve=%d", tc.method, tc.path, authn.authCalls.Load(), authn.authWithTenCalls.Load(), resolver.calls.Load())
			}
		}
	})

	t.Run("empty X-OpenGent-Tenant calls Authenticate only and returns 400 inside auditWrites", func(t *testing.T) {
		api := &middlewareProbeAPI{}
		authn := &spyTenantAuthn{id: auth.Identity{UserID: "usr_1", SessionID: "ses_1"}}
		resolver := &spyTenantResolver{}
		aud := &spyFailureRecorder{}
		h, err := NewHandler(logger, api, Options{Authenticator: authn, Tenants: resolver, Audit: aud})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, BaseURL+"/projects", strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var body errs.Body
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != http.StatusBadRequest || body.Error.Code != errs.CodeInvalidArgument {
			t.Fatalf("got %d %q, want 400 INVALID_ARGUMENT", rec.Code, body.Error.Code)
		}
		if authn.authCalls.Load() != 1 || authn.authWithTenCalls.Load() != 0 || resolver.calls.Load() != 0 {
			t.Fatalf("calls auth=%d authWithTen=%d resolve=%d", authn.authCalls.Load(), authn.authWithTenCalls.Load(), resolver.calls.Load())
		}
		if len(aud.snapshot()) != 1 {
			t.Fatalf("expected 1 failure audit entry for missing tenant header, got %+v", aud.snapshot())
		}
	})

	t.Run("authenticate errors precede tenant errors and are NOT recorded by auditWrites", func(t *testing.T) {
		cases := []struct {
			name       string
			id         auth.Identity
			authErr    error
			limiter    RateLimiter
			method     string
			path       string
			wantStatus int
			wantCode   errs.Code
		}{
			{
				name:       "invalid session (401) not audited",
				authErr:    errs.New(errs.CodeUnauthenticated, "invalid"),
				method:     http.MethodPost,
				path:       BaseURL + "/projects",
				wantStatus: http.StatusUnauthorized,
				wantCode:   errs.CodeUnauthenticated,
			},
			{
				name:       "MustChangePassword precedes stashed tenant NotFound and not audited",
				id:         auth.Identity{UserID: "usr_1", SessionID: "ses_1", MustChangePassword: true},
				method:     http.MethodPost,
				path:       BaseURL + "/projects",
				wantStatus: http.StatusForbidden,
				wantCode:   errs.CodePasswordChangeRequired,
			},
			{
				name:       "SA rate limit precedes stashed tenant NotFound and not audited",
				id:         auth.Identity{UserID: "sa_01j9z3k6x8q2w5e7r9t1y3u5i7", TokenID: "apt_1", Scopes: []string{"read", "write"}},
				limiter:    denyAllLimiter{retry: 3 * time.Second},
				method:     http.MethodPost,
				path:       BaseURL + "/projects",
				wantStatus: http.StatusTooManyRequests,
				wantCode:   errs.CodeRateLimited,
			},
			{
				name:       "session-only denial precedes stashed tenant NotFound and not audited",
				id:         auth.Identity{UserID: "usr_1", TokenID: "apt_1", Scopes: []string{"read", "write"}},
				method:     http.MethodPost,
				path:       BaseURL + "/tenants/" + validTID + "/members",
				wantStatus: http.StatusForbidden,
				wantCode:   errs.CodePermissionDenied,
			},
			{
				name:       "missing write scope precedes stashed tenant NotFound and not audited",
				id:         auth.Identity{UserID: "usr_1", TokenID: "apt_1", Scopes: []string{"read"}},
				method:     http.MethodPost,
				path:       BaseURL + "/projects",
				wantStatus: http.StatusForbidden,
				wantCode:   errs.CodePermissionDenied,
			},
			{
				name:       "missing read scope precedes stashed tenant NotFound",
				id:         auth.Identity{UserID: "usr_1", TokenID: "apt_1", Scopes: []string{"write"}},
				method:     http.MethodGet,
				path:       BaseURL + "/projects",
				wantStatus: http.StatusForbidden,
				wantCode:   errs.CodePermissionDenied,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				api := &middlewareProbeAPI{}
				authn := &spyTenantAuthn{
					id:         tc.id,
					authErr:    tc.authErr,
					resolution: tenant.Resolution{Err: errs.NotFound("tenant"), Resolved: true},
				}
				resolver := &spyTenantResolver{}
				aud := &spyFailureRecorder{}
				h, err := NewHandler(logger, api, Options{
					Authenticator:         authn,
					ServiceAccountLimiter: tc.limiter,
					Tenants:               resolver,
					Audit:                 aud,
				})
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
				req.Header.Set("Authorization", "Bearer tok")
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set(TenantHeader, validTID)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				var body errs.Body
				_ = json.Unmarshal(rec.Body.Bytes(), &body)
				if rec.Code != tc.wantStatus || body.Error.Code != tc.wantCode {
					t.Fatalf("got %d %q (%s), want %d %q", rec.Code, body.Error.Code, rec.Body.String(), tc.wantStatus, tc.wantCode)
				}
				if resolver.calls.Load() != 0 {
					t.Fatalf("resolver called %d times, want 0", resolver.calls.Load())
				}
				if len(aud.snapshot()) != 0 {
					t.Fatalf("authenticate error must not trigger auditWrites, got %+v", aud.snapshot())
				}
			})
		}
	})

	t.Run("resolveTenant errors (NotFound, Suspended, Deleting non-allowed, Pool non-allowed) ARE audited on writes", func(t *testing.T) {
		cases := []struct {
			name       string
			resolution tenant.Resolution
			method     string
			path       string
			headerRef  string
			wantStatus int
			wantCode   errs.Code
		}{
			{
				name:       "stashed NotFound",
				resolution: tenant.Resolution{Err: errs.NotFound("tenant"), Resolved: true},
				method:     http.MethodPost,
				path:       BaseURL + "/projects",
				headerRef:  validTID,
				wantStatus: http.StatusNotFound,
				wantCode:   errs.CodeNotFound,
			},
			{
				name:       "stashed TenantSuspended",
				resolution: tenant.Resolution{Err: errs.New(errs.CodeTenantSuspended, "tenant is suspended"), Resolved: true},
				method:     http.MethodPost,
				path:       BaseURL + "/projects",
				headerRef:  validTID,
				wantStatus: http.StatusForbidden,
				wantCode:   errs.CodeTenantSuspended,
			},
			{
				name: "pool tenant rejected on non-allowlisted write op",
				resolution: tenant.Resolution{
					Scope:    tenant.Scope{TenantID: ids.PoolTenant, Slug: "pool", Status: domain.TenantActive, SuperAdmin: true},
					Resolved: true,
				},
				method:     http.MethodPost,
				path:       BaseURL + "/projects",
				headerRef:  ids.PoolTenant,
				wantStatus: http.StatusNotFound,
				wantCode:   errs.CodeNotFound,
			},
			{
				name: "deleting tenant_admin rejected on UpdateTenant",
				resolution: tenant.Resolution{
					Scope:    tenant.Scope{TenantID: validTID, Slug: "acme", Status: domain.TenantDeleting, Role: authz.TenantAdmin},
					Resolved: true,
				},
				method:     http.MethodPatch,
				path:       BaseURL + "/tenants/" + validTID,
				wantStatus: http.StatusForbidden,
				wantCode:   errs.CodeTenantSuspended,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				api := &middlewareProbeAPI{}
				authn := &spyTenantAuthn{
					id:         auth.Identity{UserID: "usr_1", SessionID: "ses_1"},
					resolution: tc.resolution,
				}
				resolver := &spyTenantResolver{}
				aud := &spyFailureRecorder{}
				h, err := NewHandler(logger, api, Options{Authenticator: authn, Tenants: resolver, Audit: aud})
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
				req.Header.Set("Authorization", "Bearer tok")
				req.Header.Set("Content-Type", "application/json")
				if tc.headerRef != "" {
					req.Header.Set(TenantHeader, tc.headerRef)
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				var body errs.Body
				_ = json.Unmarshal(rec.Body.Bytes(), &body)
				if rec.Code != tc.wantStatus || body.Error.Code != tc.wantCode {
					t.Fatalf("got %d %q, want %d %q", rec.Code, body.Error.Code, tc.wantStatus, tc.wantCode)
				}
				if resolver.calls.Load() != 0 {
					t.Fatalf("resolver called %d times, want 0", resolver.calls.Load())
				}
				entries := aud.snapshot()
				if len(entries) != 1 || entries[0].Result != audit.ResultFailure {
					t.Fatalf("expected 1 failure audit entry, got %+v", entries)
				}
			})
		}
	})

	t.Run("deleting tenant_admin allowed on GetTenant and RestoreTenant; pool tenant allowed on ListTargets", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			scope     tenant.Scope
			method    string
			path      string
			headerRef string
		}{
			{
				name:   "deleting tenant_admin GetTenant",
				scope:  tenant.Scope{TenantID: validTID, Slug: "acme", Status: domain.TenantDeleting, Role: authz.TenantAdmin},
				method: http.MethodGet,
				path:   BaseURL + "/tenants/" + validTID,
			},
			{
				name:   "deleting tenant_admin RestoreTenant",
				scope:  tenant.Scope{TenantID: validTID, Slug: "acme", Status: domain.TenantDeleting, Role: authz.TenantAdmin},
				method: http.MethodPost,
				path:   BaseURL + "/tenants/" + validTID + ":restore",
			},
			{
				name:      "pool tenant ListTargets",
				scope:     tenant.Scope{TenantID: ids.PoolTenant, Slug: "pool", Status: domain.TenantActive, SuperAdmin: true},
				method:    http.MethodGet,
				path:      BaseURL + "/targets",
				headerRef: ids.PoolTenant,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				api := &middlewareProbeAPI{}
				authn := &spyTenantAuthn{
					id:         auth.Identity{UserID: "usr_1", SessionID: "ses_1", IsSuperAdmin: tc.scope.SuperAdmin},
					resolution: tenant.Resolution{Scope: tc.scope, Resolved: true},
				}
				resolver := &spyTenantResolver{}
				h, err := NewHandler(logger, api, Options{Authenticator: authn, Tenants: resolver})
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(tc.method, tc.path, nil)
				req.Header.Set("Authorization", "Bearer tok")
				if tc.headerRef != "" {
					req.Header.Set(TenantHeader, tc.headerRef)
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s, want 200", rec.Code, rec.Body.String())
				}
				if resolver.calls.Load() != 0 {
					t.Fatalf("resolver called %d times, want 0", resolver.calls.Load())
				}
			})
		}
	})

	t.Run("unresolved or empty pre-resolved result falls back to TenantResolver.Resolve", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			res  tenant.Resolution
		}{
			{"Resolved=false", tenant.Resolution{Resolved: false}},
			{"Resolved=true with zero scope and nil err", tenant.Resolution{Resolved: true}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				api := &middlewareProbeAPI{}
				authn := &spyTenantAuthn{
					id:         auth.Identity{UserID: "usr_super", SessionID: "ses_1", IsSuperAdmin: true},
					resolution: tc.res,
				}
				resolver := &spyTenantResolver{
					scope: tenant.Scope{TenantID: validTID, Slug: "acme", Status: domain.TenantActive, SuperAdmin: true},
				}
				h, err := NewHandler(logger, api, Options{Authenticator: authn, Tenants: resolver})
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(http.MethodGet, BaseURL+"/projects", nil)
				req.Header.Set("Authorization", "Bearer tok")
				req.Header.Set(TenantHeader, validTID)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK || resolver.calls.Load() != 1 {
					t.Fatalf("status=%d resolveCalls=%d, want 200/1", rec.Code, resolver.calls.Load())
				}
			})
		}
	})

	t.Run("Tenants nil skips AuthenticateWithTenant and returns 401 in resolveTenant", func(t *testing.T) {
		api := &middlewareProbeAPI{}
		authn := &spyTenantAuthn{id: auth.Identity{UserID: "usr_1", SessionID: "ses_1"}}
		h, err := NewHandler(logger, api, Options{Authenticator: authn, Tenants: nil})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, BaseURL+"/projects", nil)
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set(TenantHeader, validTID)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status=%d, want 401", rec.Code)
		}
		if authn.authCalls.Load() != 1 || authn.authWithTenCalls.Load() != 0 {
			t.Fatalf("auth=%d authWithTen=%d, want 1/0", authn.authCalls.Load(), authn.authWithTenCalls.Load())
		}
	})

	t.Run("resolveTenant ignores stashed resolution when rawRef, userID, isServiceAccount, or isSuperAdmin mismatches", func(t *testing.T) {
		ops, err := loadOperations()
		if err != nil {
			t.Fatal(err)
		}
		goodScope := tenant.Scope{TenantID: validTID, Slug: "acme", Status: domain.TenantActive, Role: authz.Member}
		cases := []struct {
			name string
			pre  preResolvedTenant
			id   auth.Identity
			ref  string
		}{
			{
				name: "rawRef mismatch",
				pre:  preResolvedTenant{rawRef: "other", userID: "usr_1", resolution: tenant.Resolution{Scope: goodScope, Resolved: true}},
				id:   auth.Identity{UserID: "usr_1"},
				ref:  validTID,
			},
			{
				name: "userID mismatch",
				pre:  preResolvedTenant{rawRef: validTID, userID: "usr_other", resolution: tenant.Resolution{Scope: goodScope, Resolved: true}},
				id:   auth.Identity{UserID: "usr_1"},
				ref:  validTID,
			},
			{
				name: "isServiceAccount mismatch",
				pre:  preResolvedTenant{rawRef: validTID, userID: "sa_1", isServiceAccount: false, resolution: tenant.Resolution{Scope: goodScope, Resolved: true}},
				id:   auth.Identity{UserID: "sa_1"},
				ref:  validTID,
			},
			{
				name: "isSuperAdmin mismatch",
				pre:  preResolvedTenant{rawRef: validTID, userID: "usr_1", isSuperAdmin: true, resolution: tenant.Resolution{Scope: goodScope, Resolved: true}},
				id:   auth.Identity{UserID: "usr_1", IsSuperAdmin: false},
				ref:  validTID,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resolver := &spyTenantResolver{scope: goodScope}
				mw := resolveTenant(resolver, ops)(func(_ *gin.Context, _ any) (any, error) { return "ok", nil }, "ListProjects")
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				req := httptest.NewRequest(http.MethodGet, BaseURL+"/projects", nil)
				req.Header.Set(TenantHeader, tc.ref)
				ctx := withPreResolvedTenant(auth.WithIdentity(req.Context(), tc.id), tc.pre)
				c.Request = req.WithContext(ctx)
				if _, err := mw(c, nil); err != nil {
					t.Fatalf("mw err: %v", err)
				}
				if resolver.calls.Load() != 1 {
					t.Fatalf("expected fallback to resolver.Resolve on mismatch, calls=%d", resolver.calls.Load())
				}
			})
		}
	})
}

type httpBenchStructRow[T any] struct {
	item T
	err  error
}

func (r httpBenchStructRow[T]) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	v := reflect.ValueOf(r.item)
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
	}
	return nil
}

type httpBenchCaptureDB struct {
	sentinel error
	queued   int
}

func (c *httpBenchCaptureDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	c.queued++
	return pgconn.CommandTag{}, c.sentinel
}

func (c *httpBenchCaptureDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	c.queued++
	return nil, c.sentinel
}

func (c *httpBenchCaptureDB) QueryRow(context.Context, string, ...any) pgx.Row {
	c.queued++
	return httpBenchStructRow[struct{}]{err: c.sentinel}
}

type httpBenchDB struct {
	sessionUser    sqlc.User
	tenantByID     sqlc.ResolveTenantByIDRow
	apiToken       sqlc.GetActiveApiTokenUserRow
	apiTokenTenant sqlc.GetActiveApiTokenUserWithTenantByIDRow
	queries        atomic.Int64
}

func (db *httpBenchDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, fmt.Errorf("unexpected exec: %s", query)
}

func (db *httpBenchDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	return nil, fmt.Errorf("unexpected query: %s", query)
}

func (db *httpBenchDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	db.queries.Add(1)
	switch {
	case strings.Contains(query, "-- name: GetActiveSessionUser "):
		return httpBenchStructRow[sqlc.User]{item: db.sessionUser}
	case strings.Contains(query, "-- name: ResolveTenantByID "):
		return httpBenchStructRow[sqlc.ResolveTenantByIDRow]{item: db.tenantByID}
	case strings.Contains(query, "-- name: GetActiveApiTokenUser "):
		return httpBenchStructRow[sqlc.GetActiveApiTokenUserRow]{item: db.apiToken}
	case strings.Contains(query, "-- name: GetActiveApiTokenUserWithTenantByID "):
		return httpBenchStructRow[sqlc.GetActiveApiTokenUserWithTenantByIDRow]{item: db.apiTokenTenant}
	default:
		return httpBenchStructRow[struct{}]{err: fmt.Errorf("unexpected queryRow: %s", query)}
	}
}

type httpBenchStore struct {
	db       *httpBenchDB
	rttDelay time.Duration
	rtts     atomic.Int64
}

func (s *httpBenchStore) Queries() *sqlc.Queries {
	s.rtts.Add(1)
	if s.rttDelay > 0 {
		time.Sleep(s.rttDelay)
	}
	return sqlc.New(s.db)
}

func (s *httpBenchStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *httpBenchStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	s.rtts.Add(1)
	if s.rttDelay > 0 {
		time.Sleep(s.rttDelay)
	}
	return fn(sqlc.New(s.db))
}

func (s *httpBenchStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func (s *httpBenchStore) WithScopeReadBatch(_ context.Context, _ store.Scope, steps ...func(*sqlc.Queries) error) error {
	sentinel := errors.New("capture")
	capDB := &httpBenchCaptureDB{sentinel: sentinel}
	capQ := sqlc.New(capDB)
	for _, step := range steps {
		if err := step(capQ); err != nil && !errors.Is(err, sentinel) {
			return err
		}
	}
	if capDB.queued == 0 {
		return nil
	}
	s.rtts.Add(1)
	if s.rttDelay > 0 {
		time.Sleep(s.rttDelay)
	}
	repQ := sqlc.New(s.db)
	for _, step := range steps {
		if err := step(repQ); err != nil {
			return err
		}
	}
	return nil
}

type authOnlyWrapper struct{ inner Authenticator }

func (w authOnlyWrapper) Authenticate(ctx context.Context, token string) (auth.Identity, error) {
	return w.inner.Authenticate(ctx, token)
}

func TestHTTPRealAuthAndTenantServiceSingleRTT(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	seed, err := auth.GenerateSeed()
	if err != nil {
		t.Fatal(err)
	}
	clk := clocktest.New(now)
	signer, err := auth.NewTokenSigner(seed, 15*time.Minute, clk)
	if err != nil {
		t.Fatal(err)
	}
	validTID := ids.New(ids.Tenant)
	const (
		userID    = "usr_01j9z3k6x8q2w5e7r9t1y3u5i7"
		sessionID = "ses_01j9z3k6x8q2w5e7r9t1y3u5i7"
		tokID     = "apt_01j9z3k6x8q2w5e7r9t1y3u5i7"
	)
	jwtTok, _, err := signer.Issue(userID, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	apiTok := service.APITokenPrefix + "integration-style-token"
	recentTouch := pgtype.Timestamptz{Time: now.Add(-15 * time.Second), Valid: true}

	for _, tc := range []struct {
		name  string
		token string
	}{
		{"JWT+TenantID", jwtTok},
		{"APIToken+TenantID", apiTok},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &httpBenchDB{
				sessionUser: sqlc.User{ID: userID, Email: "u@example.test", Status: "active"},
				tenantByID: sqlc.ResolveTenantByIDRow{
					ID: validTID, Slug: "acme", Status: domain.TenantActive, Role: authz.Member, MembershipStatus: "active",
				},
				apiTokenTenant: sqlc.GetActiveApiTokenUserWithTenantByIDRow{
					TokenID: tokID, Scopes: []string{service.ScopeRead}, LastUsedAt: recentTouch,
					ID: userID, Email: "u@example.test", Status: "active",
					TenantID: validTID, TenantSlug: "acme", TenantStatus: domain.TenantActive,
					Role: authz.Member, MembershipStatus: "active",
				},
			}
			st := &httpBenchStore{db: db}
			authSvc := service.NewAuthService(st, nil, signer, nil, nil, clk, service.AuthConfig{})
			tenantSvc := service.NewTenantService(st, nil, nil, nil)
			api := &middlewareProbeAPI{}
			h, err := NewHandler(slog.New(slog.NewTextHandler(io.Discard, nil)), api, Options{
				Authenticator: authSvc,
				Tenants:       tenantSvc,
			})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodGet, BaseURL+"/projects", nil)
			req.Header.Set("Authorization", "Bearer "+tc.token)
			req.Header.Set(TenantHeader, validTID)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			if got := st.rtts.Load(); got != 1 {
				t.Fatalf("rtts=%d, want 1", got)
			}
			if api.lastScope.TenantID != validTID || api.lastID.UserID != userID {
				t.Fatalf("scope=%+v id=%+v", api.lastScope, api.lastID)
			}
		})
	}
}

func BenchmarkHTTPAuthTenantMiddleware1msRTT(b *testing.B) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	seed, err := auth.GenerateSeed()
	if err != nil {
		b.Fatal(err)
	}
	clk := clocktest.New(now)
	signer, err := auth.NewTokenSigner(seed, 15*time.Minute, clk)
	if err != nil {
		b.Fatal(err)
	}
	validTID := ids.New(ids.Tenant)
	const (
		userID    = "usr_01j9z3k6x8q2w5e7r9t1y3u5i7"
		sessionID = "ses_01j9z3k6x8q2w5e7r9t1y3u5i7"
		tokID     = "apt_01j9z3k6x8q2w5e7r9t1y3u5i7"
	)
	jwtTok, _, err := signer.Issue(userID, sessionID)
	if err != nil {
		b.Fatal(err)
	}
	apiTok := service.APITokenPrefix + "bench-http-token"
	recentTouch := pgtype.Timestamptz{Time: now.Add(-15 * time.Second), Valid: true}

	makeDB := func() *httpBenchDB {
		return &httpBenchDB{
			sessionUser: sqlc.User{ID: userID, Email: "bench@example.test", Status: "active"},
			tenantByID: sqlc.ResolveTenantByIDRow{
				ID: validTID, Slug: "acme", Status: domain.TenantActive, Role: authz.Member, MembershipStatus: "active",
			},
			apiToken: sqlc.GetActiveApiTokenUserRow{
				TokenID: tokID, Scopes: []string{service.ScopeRead}, LastUsedAt: recentTouch,
				ID: userID, Email: "bench@example.test", Status: "active",
			},
			apiTokenTenant: sqlc.GetActiveApiTokenUserWithTenantByIDRow{
				TokenID: tokID, Scopes: []string{service.ScopeRead}, LastUsedAt: recentTouch,
				ID: userID, Email: "bench@example.test", Status: "active",
				TenantID: validTID, TenantSlug: "acme", TenantStatus: domain.TenantActive,
				Role: authz.Member, MembershipStatus: "active",
			},
		}
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cases := []struct {
		name  string
		token string
		fused bool
	}{
		{"JWT_TenantID_Before_2RTTs", jwtTok, false},
		{"JWT_TenantID_After_1RTT", jwtTok, true},
		{"APIToken_TenantID_Before_2RTTs", apiTok, false},
		{"APIToken_TenantID_After_1RTT", apiTok, true},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			db := makeDB()
			st := &httpBenchStore{db: db, rttDelay: time.Millisecond}
			authSvc := service.NewAuthService(st, nil, signer, nil, nil, clk, service.AuthConfig{})
			tenantSvc := service.NewTenantService(st, nil, nil, nil)
			var authn Authenticator = authSvc
			if !tc.fused {
				authn = authOnlyWrapper{inner: authSvc}
			}
			h, err := NewHandler(logger, &middlewareProbeAPI{}, Options{
				Authenticator: authn,
				Tenants:       tenantSvc,
			})
			if err != nil {
				b.Fatal(err)
			}

			b.ResetTimer()
			for range b.N {
				req := httptest.NewRequest(http.MethodGet, BaseURL+"/projects", nil)
				req.Header.Set("Authorization", "Bearer "+tc.token)
				req.Header.Set(TenantHeader, validTID)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					b.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})
	}
}
