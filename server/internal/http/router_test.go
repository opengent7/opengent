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
	if body.Error.Message != "database unavailable" || body.Error.RequestID == "" {
		t.Fatalf("unexpected body %+v", body)
	}
}

func TestUnknownRouteUsesErrorFormat(t *testing.T) {
	rec, body := serve(t, fakeDB{}, http.MethodPost, "/api/v1/instances/ins_1:start")
	if rec.Code != http.StatusNotFound || body.Error.Code != errs.CodeNotFound {
		t.Fatalf("status %d, body %+v", rec.Code, body)
	}
}
