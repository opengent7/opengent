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

	"github.com/opengent7/opengent/server/internal/http/handler"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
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
