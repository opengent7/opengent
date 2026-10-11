package http

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/opengent7/opengent/server/internal/http/handler"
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
	if body.Error.Message != "服务暂时不可用" || body.Error.RequestID == "" { // 默认 zh-CN 文案，不暴露内部原因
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
