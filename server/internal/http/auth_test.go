package http

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/http/handler"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

type fakeAuthn struct{ id auth.Identity }

func (f fakeAuthn) Authenticate(_ context.Context, token string) (auth.Identity, error) {
	if token != "good" {
		return auth.Identity{}, errs.New(errs.CodeUnauthenticated, "bad token")
	}
	return f.id, nil
}

type fakeMe struct{}

func (fakeMe) Get(_ context.Context, id auth.Identity) (*service.Me, error) {
	me := &service.Me{}
	me.User.ID = id.UserID
	return me, nil
}

func (f fakeMe) Update(ctx context.Context, id auth.Identity, _ service.MeUpdate) (*service.Me, error) {
	return f.Get(ctx, id)
}

func TestOperationsFromSpec(t *testing.T) {
	ops, err := loadOperations()
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"GetHealth", "Login", "RefreshToken", "Logout"} {
		if !ops[op].public {
			t.Errorf("%s must be public", op)
		}
	}
	for _, op := range []string{"GetMe", "ChangeMyPassword", "ListMySessions", "RevokeMySession", "GetTenant", "ListProjects"} {
		if ops[op].public {
			t.Errorf("%s must require authentication", op)
		}
	}
	want := map[string]tenantSource{
		"GetMe": tenantNone, "GetTenant": tenantFromPath, "UpdateTenant": tenantFromPath,
		"ListProjects": tenantFromHeader, "GetProject": tenantFromHeader, "UpdateProject": tenantFromHeader,
		"SuspendTenant": tenantFromPath, "ResumeTenant": tenantFromPath, "SetTenantPlan": tenantFromPath,
		"CreateTenant": tenantNone, "ListTenants": tenantNone, "ListPlans": tenantNone,
	}
	for op, src := range want {
		if ops[op].tenant != src {
			t.Errorf("%s tenant source: got %d, want %d", op, ops[op].tenant, src)
		}
	}
	if u := ops["UpdateProject"]; !u.write || u.id != "updateProject" || u.resourceType != "project" || u.resourceParam != "project" {
		t.Errorf("UpdateProject metadata: %+v", u)
	}
	if s := ops["SuspendTenant"]; !s.write || s.id != "suspendTenant" || s.resourceParam != "tenant" {
		t.Errorf("SuspendTenant metadata: %+v", s)
	}
	if ops["GetProject"].write {
		t.Error("GET must not be a write operation")
	}
}

func TestAuthenticateMiddleware(t *testing.T) {
	cases := []struct {
		name       string
		id         auth.Identity
		header     string
		path       string
		wantStatus int
		wantCode   errs.Code
	}{
		{"missing token", auth.Identity{UserID: "usr_1"}, "", "/api/v1/me", 401, errs.CodeUnauthenticated},
		{"wrong scheme", auth.Identity{UserID: "usr_1"}, "Basic good", "/api/v1/me", 401, errs.CodeUnauthenticated},
		{"invalid token", auth.Identity{UserID: "usr_1"}, "Bearer bad", "/api/v1/me", 401, errs.CodeUnauthenticated},
		{"valid token", auth.Identity{UserID: "usr_1"}, "Bearer good", "/api/v1/me", 200, ""},
		{"scheme is case-insensitive", auth.Identity{UserID: "usr_1"}, "bearer good", "/api/v1/me", 200, ""},
		{"must change password may read me", auth.Identity{UserID: "usr_1", MustChangePassword: true}, "Bearer good", "/api/v1/me", 200, ""},
		{"must change password blocks others", auth.Identity{UserID: "usr_1", MustChangePassword: true}, "Bearer good", "/api/v1/me/sessions", 403, errs.CodePasswordChangeRequired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, err := NewHandler(slog.New(slog.NewTextHandler(io.Discard, nil)),
				&handler.API{DB: fakeDB{}, Me: fakeMe{}}, Options{Authenticator: fakeAuthn{id: tc.id}})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			var body errs.Body
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if rec.Code != tc.wantStatus || body.Error.Code != tc.wantCode {
				t.Fatalf("got %d %q, want %d %q", rec.Code, body.Error.Code, tc.wantStatus, tc.wantCode)
			}
		})
	}
}

func TestAuthenticateAPITokenScopesAndSessionOnly(t *testing.T) {
	cases := []struct {
		name       string
		id         auth.Identity
		method     string
		path       string
		wantStatus int
		wantCode   errs.Code
		wantScope  string
	}{
		{
			name:       "write-only token denied on GET",
			id:         auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{"write"}},
			method:     http.MethodGet,
			path:       "/api/v1/me",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
			wantScope:  "read",
		},
		{
			name:       "empty-scope token denied on GET",
			id:         auth.Identity{UserID: "usr_1", TokenID: "tok_1"},
			method:     http.MethodGet,
			path:       "/api/v1/me",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
			wantScope:  "read",
		},
		{
			name:       "read-only token allowed on GET",
			id:         auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{"read"}},
			method:     http.MethodGet,
			path:       "/api/v1/me",
			wantStatus: http.StatusOK,
		},
		{
			name:       "read-only token denied on write",
			id:         auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{"read"}},
			method:     http.MethodPatch,
			path:       "/api/v1/me",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
			wantScope:  "write",
		},
		{
			name:       "read-write token denied on CreateInstanceShare (session-only)",
			id:         auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{"read", "write"}},
			method:     http.MethodPost,
			path:       "/api/v1/instances/ins_01j9z3k6x8q2w5e7r9t1y3u5i7/shares",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
		},
		{
			name:       "read-write token denied on ListMySessions (session-only)",
			id:         auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{"read", "write"}},
			method:     http.MethodGet,
			path:       "/api/v1/me/sessions",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
		},
		{
			name:       "read-write token denied on ListMyAPITokens (session-only)",
			id:         auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{"read", "write"}},
			method:     http.MethodGet,
			path:       "/api/v1/me/api-tokens",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
		},
		{
			name:       "read-write token denied on RevokeInstanceSessions (session-only)",
			id:         auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{"read", "write"}},
			method:     http.MethodPost,
			path:       "/api/v1/instances/ins_01j9z3k6x8q2w5e7r9t1y3u5i7:revoke-sessions",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
		},
		{
			name:       "superadmin token denied on CreateTenant (session-only)",
			id:         auth.Identity{UserID: "usr_1", IsSuperAdmin: true, TokenID: "tok_1", Scopes: []string{"read", "write"}},
			method:     http.MethodPost,
			path:       "/api/v1/tenants",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
		},
		{
			name:       "superadmin token denied on UpdatePlan (session-only)",
			id:         auth.Identity{UserID: "usr_1", IsSuperAdmin: true, TokenID: "tok_1", Scopes: []string{"read", "write"}},
			method:     http.MethodPatch,
			path:       "/api/v1/plans/pln_default",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
		},
		{
			name:       "token denied on UpdateTenantMember (session-only)",
			id:         auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{"read", "write"}},
			method:     http.MethodPatch,
			path:       "/api/v1/tenants/acme/members/usr_2",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
		},
		{
			name:       "token denied on PutTenantSSO (session-only)",
			id:         auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{"read", "write"}},
			method:     http.MethodPut,
			path:       "/api/v1/tenants/acme/sso",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
		},
		{
			name:       "token denied on SetTenantSecurityPolicy (session-only)",
			id:         auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{"read", "write"}},
			method:     http.MethodPut,
			path:       "/api/v1/tenants/acme/security-policy",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, err := NewHandler(slog.New(slog.NewTextHandler(io.Discard, nil)),
				&handler.API{DB: fakeDB{}, Me: fakeMe{}}, Options{Authenticator: fakeAuthn{id: tc.id}})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.Header.Set("Authorization", "Bearer good")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			var body errs.Body
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if rec.Code != tc.wantStatus || body.Error.Code != tc.wantCode {
				t.Fatalf("got %d %q (%s), want %d %q", rec.Code, body.Error.Code, rec.Body.String(), tc.wantStatus, tc.wantCode)
			}
			if tc.wantScope != "" && body.Error.Details["scope"] != tc.wantScope {
				t.Fatalf("details = %v, want scope=%q", body.Error.Details, tc.wantScope)
			}
		})
	}
}

func TestRetryAfterHeader(t *testing.T) {
	h, _ := NewHandler(slog.New(slog.NewTextHandler(io.Discard, nil)), &handler.API{DB: fakeDB{}},
		Options{Authenticator: lockedAuthn{}})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer x")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "7" {
		t.Fatalf("status %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
}

type lockedAuthn struct{}

func (lockedAuthn) Authenticate(context.Context, string) (auth.Identity, error) {
	return auth.Identity{}, errs.New(errs.CodeRateLimited, "slow down").WithDetails(map[string]any{"retry_after_seconds": 7})
}

func TestErrorCodeEnumMatchesErrs(t *testing.T) {
	// 内嵌的 spec 经 oapi-codegen 裁剪，不含未被引用的 ErrorCode，因此读取源文件。
	spec, err := openapi3.NewLoader().LoadFromFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	schema := spec.Components.Schemas["ErrorCode"]
	if schema == nil {
		t.Fatal("ErrorCode schema missing")
	}
	inSpec := map[string]bool{}
	for _, v := range schema.Value.Enum {
		inSpec[v.(string)] = true
	}
	for _, c := range errs.Codes() {
		if !inSpec[string(c)] {
			t.Errorf("error code %s is not in the ErrorCode enum", c)
		}
		delete(inSpec, string(c))
	}
	for c := range inSpec {
		t.Errorf("ErrorCode enum has unknown code %s", c)
	}
}
