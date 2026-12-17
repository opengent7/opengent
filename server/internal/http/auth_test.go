package http

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/handler"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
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
		{
			name:       "token denied on InviteTenantMember (session-only, AUTH-01)",
			id:         auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{"read", "write"}},
			method:     http.MethodPost,
			path:       "/api/v1/tenants/acme/members",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
		},
		{
			name:       "token denied on DisableTenantMember (session-only, AUTH-01)",
			id:         auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{"read", "write"}},
			method:     http.MethodDelete,
			path:       "/api/v1/tenants/acme/members/usr_2",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
		},
		{
			name:       "token denied on RevokeInvitation (session-only, AUTH-01)",
			id:         auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{"read", "write"}},
			method:     http.MethodDelete,
			path:       "/api/v1/tenants/acme/invitations/inv_01j9z3k6x8q2w5e7r9t1y3u5i7",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
		},
		{
			name:       "superadmin token denied on UpdateModelGatewaySettings (session-only, AUTHZ-01)",
			id:         auth.Identity{UserID: "usr_1", IsSuperAdmin: true, TokenID: "tok_1", Scopes: []string{"read", "write"}},
			method:     http.MethodPatch,
			path:       "/api/v1/platform/model-gateway-settings",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
		},
		{
			name:       "superadmin token denied on UpdatePlatformProviderPolicy (session-only, AUTHZ-01)",
			id:         auth.Identity{UserID: "usr_1", IsSuperAdmin: true, TokenID: "tok_1", Scopes: []string{"read", "write"}},
			method:     http.MethodPut,
			path:       "/api/v1/platform/provider-policy",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
		},
		{
			name:       "token denied on CreateTenantDomain (session-only, AUTHZ-04)",
			id:         auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{"read", "write"}},
			method:     http.MethodPost,
			path:       "/api/v1/tenant-domains",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
		},
		{
			name:       "token denied on UpdateTenantDomain (session-only, AUTHZ-04)",
			id:         auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{"read", "write"}},
			method:     http.MethodPatch,
			path:       "/api/v1/tenant-domains/tdm_01j9z3k6x8q2w5e7r9t1y3u5i7",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
		},
		{
			name:       "token denied on VerifyTenantDomain (session-only, AUTHZ-04)",
			id:         auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{"read", "write"}},
			method:     http.MethodPost,
			path:       "/api/v1/tenant-domains/tdm_01j9z3k6x8q2w5e7r9t1y3u5i7:verify",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
		},
		{
			name:       "token denied on DeleteTenantDomain (session-only, AUTHZ-04)",
			id:         auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{"read", "write"}},
			method:     http.MethodDelete,
			path:       "/api/v1/tenant-domains/tdm_01j9z3k6x8q2w5e7r9t1y3u5i7",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
		},
		{
			name:       "token denied on TransferInstance (session-only, AUTHZ-03)",
			id:         auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{"read", "write"}},
			method:     http.MethodPost,
			path:       "/api/v1/instances/ins_01j9z3k6x8q2w5e7r9t1y3u5i7:transfer",
			wantStatus: http.StatusForbidden,
			wantCode:   errs.CodePermissionDenied,
		},
		{
			name:       "superadmin token denied on ApproveSignupRequest (session-only)",
			id:         auth.Identity{UserID: "usr_1", IsSuperAdmin: true, TokenID: "tok_1", Scopes: []string{"read", "write"}},
			method:     http.MethodPost,
			path:       "/api/v1/signup-requests/req_01j9z3k6x8q2w5e7r9t1y3u5i7:approve",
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

// 机械守护：凡属平台级安全设置、租户域名/SSO/成员治理、注册审批、服务账号、Break-glass、SSH 安装及实例转移的写接口必须纳入 sessionOnlyOperations；
// 同时所有敏感治理/凭据路径前缀下的非公开写接口都必须显式归类到 sessionOnlyOperations 或经审计的 tokenAllowedSensitiveWriteOps，杜绝新增接口漏配。
func TestSessionOnlyOperationsGuard(t *testing.T) {
	ops, err := loadOperations()
	if err != nil {
		t.Fatalf("loadOperations: %v", err)
	}
	for opID := range sessionOnlyOperations {
		if _, ok := ops[opID]; !ok {
			t.Errorf("sessionOnlyOperations contains unknown operationId %q", opID)
		}
	}
	guardedResourceTypes := map[string]bool{
		"platform_settings":      true,
		"system_settings":        true,
		"desktop_channel_policy": true,
		"tenant_domain":          true,
		"break_glass":            true,
		"service_account":        true,
		"signup_request":         true,
		"invitation":             true,
	}
	explicitRequired := map[string]bool{
		"InviteTenantMember":      true,
		"UpdateTenantMember":      true,
		"DisableTenantMember":     true,
		"TransferInstance":        true,
		"CreateSSHInstall":        true,
		"PutTenantSSO":            true,
		"TestTenantSSO":           true,
		"SetTenantSecurityPolicy": true,
		"CreateTenant":            true,
		"DeleteTenant":            true,
		"UpdatePlan":              true,
	}
	// 明确允许个人 API Token / Service Account 自动化运维（ogctl / CI）的敏感路径写操作清单。
	// 新增任何敏感路径写操作时，必须显式加入 sessionOnlyOperations 或经安全评审后登记到此表。
	tokenAllowedSensitiveWriteOps := map[string]string{
		"SuspendTenant":                            "ogctl platform tenant lifecycle",
		"ResumeTenant":                             "ogctl platform tenant lifecycle",
		"RestoreTenant":                            "ogctl platform tenant lifecycle",
		"EnterTenantView":                          "ogctl platform tenant inspection",
		"SetTenantPlan":                            "ogctl platform plan assignment",
		"ChangeTenantPlan":                         "ogctl tenant self-service plan change",
		"UpdateTenant":                             "ogctl tenant metadata update",
		"SetTenantBranding":                        "ogctl tenant branding update",
		"SetTenantImagePolicy":                     "ogctl tenant image policy automation",
		"CreateTenantBrandAsset":                   "ogctl tenant brand asset upload",
		"SetMemberQuota":                           "ogctl tenant quota automation",
		"AddProjectMember":                         "ogctl/CI project membership automation",
		"UpdateProjectMember":                      "ogctl/CI project membership automation",
		"RemoveProjectMember":                      "ogctl/CI project membership automation",
		"CreateRegistrationToken":                  "ogctl/CI node enrollment automation",
		"CreateSecret":                             "ogctl/CI secret provisioning automation",
		"UpdateSecret":                             "ogctl/CI secret rotation automation",
		"DeleteSecret":                             "ogctl/CI secret lifecycle automation",
		"AllowModelGatewayPlugin":                  "ogctl platform plugin catalog ops",
		"DenyModelGatewayPlugin":                   "ogctl platform plugin catalog ops",
		"SetModelGatewayPluginTenantDefault":       "ogctl platform plugin catalog ops",
		"SetModelGatewayPluginDedicatedManagement": "ogctl platform plugin catalog ops",
		"CreatePlatformBrandAsset":                 "ogctl platform brand asset upload",
		"CreateRuntimeCliOverride":                 "ogctl platform runtime CLI override ops",
		"DeleteRuntimeCliOverride":                 "ogctl platform runtime CLI override ops",
		"BlockRuntimeCliOverride":                  "ogctl platform runtime CLI override ops",
		"ApproveRelayCertRenewal":                  "ogctl platform relay cert renewal ops",
		"RejectRelayCertRenewal":                   "ogctl platform relay cert renewal ops",
	}
	for opID := range tokenAllowedSensitiveWriteOps {
		if _, ok := ops[opID]; !ok {
			t.Errorf("tokenAllowedSensitiveWriteOps contains unknown operationId %q", opID)
		}
		if sessionOnlyOperations[opID] {
			t.Errorf("operation %q must not appear in both sessionOnlyOperations and tokenAllowedSensitiveWriteOps", opID)
		}
	}
	sensitiveRouteFragments := []string{
		"/platform/", "/tenants", "/tenant-domains", "/signup-requests",
		"/break-glass-grants", "/service-accounts", "/me/sessions",
		"/me/api-tokens", "/me/password", "/secrets", "/sso",
		"/security-policy", "/members", "/invitations",
		"/ssh-installs", "/registration-tokens", "/transfer", "/shares",
	}
	isSensitiveRoute := func(route string) bool {
		for _, frag := range sensitiveRouteFragments {
			if strings.Contains(route, frag) {
				return true
			}
		}
		return false
	}
	for name, op := range ops {
		if op.public || !op.write {
			continue
		}
		if guardedResourceTypes[op.resourceType] || explicitRequired[name] {
			if !sessionOnlyOperations[name] {
				t.Errorf("sensitive write operation %s (route=%s, resource_type=%s) must be listed in sessionOnlyOperations", name, op.route, op.resourceType)
			}
			continue
		}
		if isSensitiveRoute(op.route) && !sessionOnlyOperations[name] {
			if _, allowed := tokenAllowedSensitiveWriteOps[name]; !allowed {
				t.Errorf("unclassified sensitive write operation %s (route=%s, resource_type=%s): add it to sessionOnlyOperations or explicitly document why API tokens may call it in tokenAllowedSensitiveWriteOps", name, op.route, op.resourceType)
			}
		}
	}
}

type fakeAuthService struct {
	handler.AuthService
	gotLoginPassword string
	gotLogoutID      auth.Identity
	gotLogoutOK      bool
}

func (f *fakeAuthService) Login(_ context.Context, in service.LoginInput) (*service.Tokens, error) {
	f.gotLoginPassword = in.Password
	now := time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)
	return &service.Tokens{
		AccessToken:      "acc",
		AccessExpiresAt:  now.Add(15 * time.Minute),
		RefreshToken:     "ogr_refresh",
		RefreshExpiresAt: now.Add(24 * time.Hour),
	}, nil
}

func (f *fakeAuthService) Logout(ctx context.Context, _, _ string) error {
	f.gotLogoutID, f.gotLogoutOK = auth.FromContext(ctx)
	return nil
}

// 回归验证 AUTH-02：登录接口须与 domain.ValidateNewPassword 一致按 Unicode 字符计数（86 汉字 / 258 字节须放行，257 汉字须拒绝）。
func TestLoginMultibytePasswordRuneLimit(t *testing.T) {
	now := time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)
	cjk86 := strings.Repeat("密", 86) // 86 runes, 258 UTF-8 bytes
	if err := domain.ValidateNewPassword(cjk86, ""); err != nil {
		t.Fatalf("ValidateNewPassword(86 CJK) = %v, want nil", err)
	}
	svc := &fakeAuthService{}
	h, err := NewHandler(slog.New(slog.NewTextHandler(io.Discard, nil)),
		&handler.API{DB: fakeDB{}, Auth: svc, Clock: clocktest.New(now)}, Options{})
	if err != nil {
		t.Fatal(err)
	}

	body86, _ := json.Marshal(map[string]string{"email": "u@example.com", "password": cjk86})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(string(body86)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || svc.gotLoginPassword != cjk86 {
		t.Fatalf("86-rune (258-byte) password login got %d (%s), want 200", rec.Code, rec.Body.String())
	}

	cjk257 := strings.Repeat("密", domain.MaxPasswordLength+1)
	body257, _ := json.Marshal(map[string]string{"email": "u@example.com", "password": cjk257})
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(string(body257)))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	var errBody errs.Body
	_ = json.Unmarshal(rec2.Body.Bytes(), &errBody)
	if rec2.Code != http.StatusBadRequest || errBody.Error.Code != errs.CodeInvalidArgument {
		t.Fatalf("257-rune password login got %d %q, want 400 INVALID_ARGUMENT", rec2.Code, errBody.Error.Code)
	}
}

// 回归验证 AUTH-04：公开的 POST /api/v1/auth/logout 收到 Bearer 登录会话时应向服务层注入会话身份，但不为 API Token 注入。
func TestLogoutAttachesBearerSessionIdentity(t *testing.T) {
	t.Run("session bearer attaches identity", func(t *testing.T) {
		svc := &fakeAuthService{}
		h, err := NewHandler(slog.New(slog.NewTextHandler(io.Discard, nil)),
			&handler.API{DB: fakeDB{}, Auth: svc},
			Options{Authenticator: fakeAuthn{id: auth.Identity{UserID: "usr_1", SessionID: "ses_1"}}})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer good")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d (%s), want 204", rec.Code, rec.Body.String())
		}
		if !svc.gotLogoutOK || svc.gotLogoutID.SessionID != "ses_1" || svc.gotLogoutID.UserID != "usr_1" {
			t.Fatalf("logout identity = %+v (ok=%v), want usr_1/ses_1", svc.gotLogoutID, svc.gotLogoutOK)
		}
	})

	t.Run("api token bearer does not attach session identity", func(t *testing.T) {
		svc := &fakeAuthService{}
		h, err := NewHandler(slog.New(slog.NewTextHandler(io.Discard, nil)),
			&handler.API{DB: fakeDB{}, Auth: svc},
			Options{Authenticator: fakeAuthn{id: auth.Identity{UserID: "usr_1", TokenID: "apt_1", SessionID: "ses_1"}}})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer good")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent || svc.gotLogoutOK {
			t.Fatalf("status=%d gotLogoutOK=%v, want 204/false", rec.Code, svc.gotLogoutOK)
		}
	})
}
