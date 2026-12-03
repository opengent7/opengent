package http

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/http/handler"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type bindingAudit struct {
	entries []audit.Entry
	ctxErr  error
}

func (a *bindingAudit) RecordFailure(ctx context.Context, e audit.Entry) error {
	a.entries = append(a.entries, e)
	a.ctxErr = ctx.Err()
	return nil
}

type panicMe struct{ fakeMe }

func (panicMe) Update(context.Context, auth.Identity, service.MeUpdate) (*service.Me, error) {
	panic("test panic")
}

func TestRecoveryOmitsPanicPayload(t *testing.T) {
	for _, guarded := range []bool{false, true} {
		name := "middleware"
		if guarded {
			name = "guarded operation"
		}
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logs, nil))
			var h http.Handler
			if guarded {
				var err error
				h, err = NewHandler(logger, &handler.API{Me: panicMe{}}, Options{
					Authenticator: fakeAuthn{id: auth.Identity{UserID: "usr_panic"}},
				})
				if err != nil {
					t.Fatal(err)
				}
			} else {
				engine := gin.New()
				engine.Use(recovery(logger, func(c *gin.Context, _ *slog.Logger, e *errs.Error) {
					c.AbortWithStatus(e.Status())
				}))
				engine.PATCH("/api/v1/me", func(*gin.Context) { panic("test panic") })
				h = engine
			}
			req := httptest.NewRequest(http.MethodPatch, "/api/v1/me", strings.NewReader(`{"name":"test"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer good")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d", rec.Code)
			}
			if strings.Contains(logs.String(), "test panic") || strings.Contains(rec.Body.String(), "test panic") {
				t.Fatal("panic payload must not enter logs or the response")
			}
			if !strings.Contains(logs.String(), "panic recovered") {
				t.Fatal("panic recovery must still be logged")
			}
		})
	}
}

func TestAuthenticationAndAuditBeforeBodyBinding(t *testing.T) {
	for _, tc := range []struct {
		name, token, body string
		status, audits    int
	}{
		{"anonymous malformed", "", "{", 401, 0},
		{"authenticated malformed", "good", "{", 400, 1},
		{"anonymous oversized", "", strings.Repeat("x", 33), 401, 0},
		{"authenticated oversized", "good", strings.Repeat("x", 33), 413, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &bindingAudit{}
			h, err := NewHandler(slog.New(slog.NewTextHandler(io.Discard, nil)), &handler.API{}, Options{
				Authenticator: fakeAuthn{id: auth.Identity{UserID: "usr_binding"}}, Audit: rec, MaxBodyBytes: 32,
			})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPatch, "/api/v1/me", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			out := httptest.NewRecorder()
			h.ServeHTTP(out, req)
			if out.Code != tc.status || len(rec.entries) != tc.audits {
				t.Fatalf("status=%d audits=%v", out.Code, rec.entries)
			}
			if len(rec.entries) > 0 && rec.entries[0].Action != "updateMe" {
				t.Fatalf("action=%s", rec.entries[0].Action)
			}
		})
	}
}

func TestAuditResourceTypes(t *testing.T) {
	ops, err := loadOperations()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"CreateEgressRule": "egress_rule", "DeleteEgressRule": "egress_rule", "SetEgressPreset": "egress_preset",
		"CreateEgressRuleRequest": "egress_rule_request", "ApproveEgressRuleRequest": "egress_rule_request", "RejectEgressRuleRequest": "egress_rule_request",
		"CreateSkill": "skill", "CreateMcpServer": "mcp_server", "CreateAgentPlugin": "agent_plugin",
		"SetCapabilityAssignment": "capability_assignment", "SetInstanceCapabilities": "instance",
		"DeleteTargetNode": "node", "CordonNode": "node", "UncordonNode": "node", "DrainNode": "node",
		"UpdateMe": "user", "ChangeMyPassword": "user", "RevokeMySession": "session", "RefreshToken": "session",
		"SetLifecyclePolicy": "lifecycle_policy", "GetOperation": "operation", "CancelOperation": "operation",
	} {
		op, ok := ops[name]
		if !ok {
			t.Errorf("operation %s missing from actual contract", name)
			continue
		}
		if op.resourceType != want {
			t.Errorf("%s resource type = %q, want %q", name, op.resourceType, want)
		}
	}
}

func TestMalformedRefreshRequestIsNotAudited(t *testing.T) {
	for _, body := range []string{"{", `{"refresh_token":123}`} {
		t.Run(body, func(t *testing.T) {
			rec := &bindingAudit{}
			h, err := NewHandler(slog.New(slog.NewTextHandler(io.Discard, nil)), &handler.API{}, Options{Audit: rec})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			out := httptest.NewRecorder()
			h.ServeHTTP(out, req)
			if out.Code != http.StatusBadRequest || len(rec.entries) != 0 {
				t.Fatalf("status=%d audits=%v", out.Code, rec.entries)
			}
		})
	}
}

func TestPanicInIdempotentWriteReturns500AndFailureAudit(t *testing.T) {
	audits := &bindingAudit{}
	idempotency := &fakeIdempotencyStore{}
	h, err := NewHandler(slog.New(slog.NewTextHandler(io.Discard, nil)), &handler.API{Me: panicMe{}}, Options{
		Authenticator: fakeAuthn{id: auth.Identity{UserID: "usr_panic"}}, Audit: audits, Idempotency: idempotency,
		IdempotencyFingerprintKey: testFingerprintKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	requestCtx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/me", strings.NewReader(`{"name":"panic"}`)).WithContext(requestCtx)
	req.Header.Set("Authorization", "Bearer good")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(idempotencyHeader, "panic-key")
	out := httptest.NewRecorder()
	h.ServeHTTP(out, req)
	if out.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d body=%s", out.Code, out.Body.String())
	}
	if len(audits.entries) != 1 || audits.entries[0].Action != "updateMe" || audits.entries[0].Result != audit.ResultFailure {
		t.Fatalf("failure audits: %+v", audits.entries)
	}
	if audits.ctxErr != nil {
		t.Fatalf("failure audit inherited request cancellation: %v", audits.ctxErr)
	}
	if idempotency.completed != nil {
		t.Fatalf("panic response must leave reservation pending, completed=%+v", idempotency.completed)
	}
}

type fakeBindingTenantResolver struct{}

func (fakeBindingTenantResolver) Resolve(_ context.Context, _ auth.Identity, ref string) (tenant.Scope, error) {
	return tenant.Scope{TenantID: ref}, nil
}

type fakeBindingEgressRequests struct{ handler.EgressRequestService }

func (fakeBindingEgressRequests) ListRequests(context.Context, service.EgressRequestListInput) (*service.EgressRequestPage, error) {
	return &service.EgressRequestPage{}, nil
}

type fakeBindingMembers struct{ handler.MemberService }

func (fakeBindingMembers) List(context.Context, string, []string, int, string) (*service.MemberPage, error) {
	return &service.MemberPage{}, nil
}

type fakeBindingTenants struct{ handler.TenantService }

func (fakeBindingTenants) List(context.Context, service.TenantListInput) (*service.TenantPage, error) {
	return &service.TenantPage{}, nil
}

type fakeBindingProjects struct{ handler.ProjectService }

func (fakeBindingProjects) ListMembers(context.Context, string, string, []string, int, string) (*service.ProjectMemberPage, error) {
	return &service.ProjectMemberPage{}, nil
}

type fakeBindingAuth struct {
	handler.AuthService
	err error
}

func (f fakeBindingAuth) ChangePassword(context.Context, auth.Identity, string, string) error {
	return f.err
}

func TestListQueryValidationThroughRouter(t *testing.T) {
	h, err := NewHandler(slog.New(slog.NewTextHandler(io.Discard, nil)), &handler.API{
		EgressRequests: fakeBindingEgressRequests{},
		Members:        fakeBindingMembers{},
		Tenants:        fakeBindingTenants{},
		Projects:       fakeBindingProjects{},
	}, Options{
		Authenticator: fakeAuthn{id: auth.Identity{UserID: "usr_1"}},
		Tenants:       fakeBindingTenantResolver{},
	})
	if err != nil {
		t.Fatal(err)
	}

	many := func(param string, n int) string {
		parts := make([]string, n)
		for i := range n {
			parts[i] = param + "=id_" + strings.Repeat("a", 4) + string(rune('a'+i%26))
		}
		return strings.Join(parts, "&")
	}

	for _, tc := range []struct {
		name   string
		path   string
		tenant string
		status int
	}{
		{"egress valid status", "/api/v1/egress-rule-requests?status=pending", "tnt_1", http.StatusOK},
		{"egress invalid status", "/api/v1/egress-rule-requests?status=bogus", "tnt_1", http.StatusBadRequest},
		{"tenant members 200 ids", "/api/v1/tenants/tnt_1/members?" + many("user_id", 200), "", http.StatusOK},
		{"tenant members 201 ids", "/api/v1/tenants/tnt_1/members?" + many("user_id", 201), "", http.StatusBadRequest},
		{"tenants 200 ids", "/api/v1/tenants?" + many("id", 200), "", http.StatusOK},
		{"tenants 201 ids", "/api/v1/tenants?" + many("id", 201), "", http.StatusBadRequest},
		{"project members 200 ids", "/api/v1/projects/prj_1/members?" + many("user_id", 200), "tnt_1", http.StatusOK},
		{"project members 201 ids", "/api/v1/projects/prj_1/members?" + many("user_id", 201), "tnt_1", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Header.Set("Authorization", "Bearer good")
			if tc.tenant != "" {
				req.Header.Set(TenantHeader, tc.tenant)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("%s: status = %d, want %d; body = %s", tc.path, rec.Code, tc.status, rec.Body.String())
			}
		})
	}
}

func TestMeAuditResourceIDAndChangePasswordShortCircuit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		audits int
	}{
		{"wrong password audited with user id", errs.New(errs.CodeInvalidCredentials, "wrong password"), 1},
		{"rate limited skips failure audit", errs.New(errs.CodeRateLimited, "too many attempts"), 0},
		{"account locked skips failure audit", errs.New(errs.CodeAccountLocked, "locked"), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			audits := &bindingAudit{}
			h, err := NewHandler(slog.New(slog.NewTextHandler(io.Discard, nil)), &handler.API{
				Auth: fakeBindingAuth{err: tc.err},
			}, Options{
				Authenticator: fakeAuthn{id: auth.Identity{UserID: "usr_me"}},
				Audit:         audits,
			})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPut, "/api/v1/me/password", strings.NewReader(`{"current_password":"old","new_password":"new-password-123"}`))
			req.Header.Set("Authorization", "Bearer good")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if len(audits.entries) != tc.audits {
				t.Fatalf("audits = %+v, want %d", audits.entries, tc.audits)
			}
			if tc.audits > 0 && audits.entries[0].ResourceID != "usr_me" {
				t.Fatalf("audit ResourceID = %q, want usr_me", audits.entries[0].ResourceID)
			}
		})
	}
}
