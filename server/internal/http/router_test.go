package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/http/handler"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type fakeDB struct{ err error }

func (f fakeDB) Ping(context.Context) error { return f.err }

func serve(t *testing.T, db fakeDB, method, path string) (*httptest.ResponseRecorder, errs.Body) {
	t.Helper()
	h, err := NewHandler(slog.New(slog.NewTextHandler(io.Discard, nil)), &handler.API{DB: db}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	var body errs.Body
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec, body
}

func TestHealthOK(t *testing.T) {
	rec, _ := serve(t, fakeDB{}, http.MethodGet, "/api/v1/healthz")
	if rec.Code != http.StatusOK || rec.Header().Get(requestIDHeader) == "" {
		t.Fatalf("status %d, request id %q", rec.Code, rec.Header().Get(requestIDHeader))
	}
}

func TestHealthUnavailable(t *testing.T) {
	rec, body := serve(t, fakeDB{err: errors.New("connection refused")}, http.MethodGet, "/api/v1/healthz")
	if rec.Code != http.StatusServiceUnavailable || body.Error.Code != errs.CodeUnavailable {
		t.Fatalf("status %d, body %+v", rec.Code, body)
	}
	if body.Error.Message != "服务暂时不可用" || body.Error.RequestID == "" {
		t.Fatalf("unexpected body %+v", body)
	}
}

func TestUnknownRouteUsesErrorFormat(t *testing.T) {
	rec, body := serve(t, fakeDB{}, http.MethodPost, "/api/v1/widgets/wdg_1:frobnicate")
	if rec.Code != http.StatusNotFound || body.Error.Code != errs.CodeNotFound {
		t.Fatalf("status %d, body %+v", rec.Code, body)
	}
}

func TestErrorMessageIsLocalized(t *testing.T) {
	h, err := NewHandler(slog.New(slog.NewTextHandler(io.Discard, nil)), &handler.API{DB: fakeDB{}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for lang, want := range map[string]string{"": "请先登录", "en-US,en;q=0.9": "Please sign in", "fr": "请先登录"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		if lang != "" {
			req.Header.Set("Accept-Language", lang)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var body errs.Body
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if body.Error.Code != errs.CodeUnauthenticated || body.Error.Message != want {
			t.Errorf("Accept-Language %q: got %q %q, want %q", lang, body.Error.Code, body.Error.Message, want)
		}
	}
}

func TestWriteLocalizedErrorFallbackAndSanitized5xxLogging(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tr := i18n.MustNew()

	// Unrecognized error code must fall back to localized generic message and never echo e.Message.
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/demo", nil)
	c.Request.Header.Set("Accept-Language", "en-US")
	c.Set("request_id", "req_unmapped_1")

	secretErr := errs.Wrap(errs.Code("UNKNOWN_FUTURE_CODE"), "raw internal message sk-secret-1234", errors.New("upstream bearer=top-secret-token"))
	writeLocalizedError(c, logger, tr, secretErr)

	var body errs.Body
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if strings.Contains(body.Error.Message, "sk-secret-1234") || strings.Contains(body.Error.Message, "top-secret-token") {
		t.Fatalf("response echoed raw error text: %q", body.Error.Message)
	}
	if body.Error.Message == "" {
		t.Fatal("expected non-empty fallback message")
	}

	logged := logBuf.String()
	if !strings.Contains(logged, "req_unmapped_1") || !strings.Contains(logged, "UNKNOWN_FUTURE_CODE") {
		t.Fatalf("expected request_id and code in 5xx log, got: %s", logged)
	}
	if strings.Contains(logged, "sk-secret-1234") || strings.Contains(logged, "top-secret-token") {
		t.Fatalf("5xx log leaked raw cause or message: %s", logged)
	}
}

type stubAuth struct {
	id  auth.Identity
	err error
}

func (s stubAuth) Authenticate(context.Context, string) (auth.Identity, error) { return s.id, s.err }

type stubTenants struct {
	scope tenant.Scope
	err   error
}

func (s stubTenants) Resolve(context.Context, auth.Identity, string) (tenant.Scope, error) {
	return s.scope, s.err
}

type contentAccessStubAPI struct {
	handler.API
	resp gen.GetInstanceContentAccessResponseObject
	err  error
}

func (a *contentAccessStubAPI) GetInstanceContentAccess(
	context.Context, gen.GetInstanceContentAccessRequestObject,
) (gen.GetInstanceContentAccessResponseObject, error) {
	return a.resp, a.err
}

func TestContentAccessSupportHeadersOnSuccessAndErrors(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("200 success sets X-OpenGent-Content-Access and Cache-Control", func(t *testing.T) {
		api := &contentAccessStubAPI{
			resp: gen.GetInstanceContentAccess200JSONResponse{
				Body: gen.InstanceContentAccess{
					Access: gen.InstanceContentAccessAccessOwner,
					Scopes: []string{"orchestration:read"},
					Instance: gen.InstanceContentAccessInstance{
						State:               gen.InstanceContentAccessInstanceStateRunning,
						EnvironmentId:       "env_1",
						EnvironmentIdStatus: gen.InstanceContentAccessInstanceEnvironmentIdStatusApplied,
					},
				},
				Headers: gen.GetInstanceContentAccess200ResponseHeaders{
					CacheControl:           "no-store",
					XOpenGentContentAccess: "1",
				},
			},
		}
		h, err := NewHandler(logger, api, Options{
			Authenticator: stubAuth{id: auth.Identity{UserID: "usr_1", SessionID: "ses_1"}},
			Tenants:       stubTenants{scope: tenant.Scope{TenantID: "tnt_1", Role: "member"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/instances/ins_1/content-access", nil)
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set("X-OpenGent-Tenant", "tnt_1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get(contentAccessHeader) != "1" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status=%d headers=%v", rec.Code, rec.Header())
		}
	})

	t.Run("401 unauthenticated retains X-OpenGent-Content-Access and Cache-Control", func(t *testing.T) {
		h, err := NewHandler(logger, &contentAccessStubAPI{}, Options{
			Authenticator: stubAuth{err: errs.New(errs.CodeUnauthenticated, "expired")},
		})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/instances/ins_1/content-access", nil)
		req.Header.Set("Authorization", "Bearer expired")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || rec.Header().Get(contentAccessHeader) != "1" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status=%d headers=%v", rec.Code, rec.Header())
		}
	})

	t.Run("404 user removed from tenant retains X-OpenGent-Content-Access and Cache-Control", func(t *testing.T) {
		h, err := NewHandler(logger, &contentAccessStubAPI{}, Options{
			Authenticator: stubAuth{id: auth.Identity{UserID: "usr_1", SessionID: "ses_1"}},
			Tenants:       stubTenants{err: errs.NotFound("tenant")},
		})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/instances/ins_1/content-access", nil)
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set("X-OpenGent-Tenant", "tnt_removed")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound || rec.Header().Get(contentAccessHeader) != "1" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status=%d headers=%v", rec.Code, rec.Header())
		}
	})

	t.Run("403 TENANT_SUSPENDED retains X-OpenGent-Content-Access and Cache-Control", func(t *testing.T) {
		h, err := NewHandler(logger, &contentAccessStubAPI{err: errs.New(errs.CodeTenantSuspended, "suspended")}, Options{
			Authenticator: stubAuth{id: auth.Identity{UserID: "usr_1", SessionID: "ses_1"}},
			Tenants:       stubTenants{scope: tenant.Scope{TenantID: "tnt_1", Role: "member"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/instances/ins_1/content-access", nil)
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set("X-OpenGent-Tenant", "tnt_1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || rec.Header().Get(contentAccessHeader) != "1" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status=%d headers=%v", rec.Code, rec.Header())
		}
	})

	t.Run("NoRoute 404 omits X-OpenGent-Content-Access", func(t *testing.T) {
		rec, _ := serve(t, fakeDB{}, http.MethodGet, "/api/v1/instances/ins_1/does-not-exist")
		if rec.Code != http.StatusNotFound || rec.Header().Get(contentAccessHeader) != "" {
			t.Fatalf("NoRoute status=%d contentAccessHeader=%q", rec.Code, rec.Header().Get(contentAccessHeader))
		}
	})
}
