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
		"SetLifecyclePolicy": "lifecycle_policy",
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
