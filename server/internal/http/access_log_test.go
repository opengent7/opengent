package http

import (
	"bytes"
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
	"github.com/opengent7/opengent/server/internal/pkg/logx"
)

type httpAccessLogEntry struct {
	Level      string `json:"level"`
	Msg        string `json:"msg"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	Status     int    `json:"status"`
	DurationMS *int64 `json:"duration_ms"`
	Bytes      *int   `json:"bytes"`
	RequestID  string `json:"request_id"`
}

func decodeHTTPAccessLogs(t *testing.T, raw string) []httpAccessLogEntry {
	t.Helper()
	var entries []httpAccessLogEntry
	for line := range strings.SplitSeq(strings.TrimSpace(raw), "\n") {
		if line == "" {
			continue
		}
		var e httpAccessLogEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("unmarshal log line %q: %v", line, err)
		}
		if e.Msg == "http request" {
			entries = append(entries, e)
		}
	}
	return entries
}

func TestAccessLogLevelMatrix(t *testing.T) {
	cases := []struct {
		status int
		want   slog.Level
	}{
		{status: http.StatusOK, want: slog.LevelDebug},
		{status: http.StatusCreated, want: slog.LevelDebug},
		{status: http.StatusNoContent, want: slog.LevelDebug},
		{status: http.StatusMovedPermanently, want: slog.LevelDebug},
		{status: http.StatusNotModified, want: slog.LevelDebug},
		{status: http.StatusBadRequest, want: slog.LevelInfo},
		{status: http.StatusUnauthorized, want: slog.LevelInfo},
		{status: http.StatusForbidden, want: slog.LevelInfo},
		{status: http.StatusNotFound, want: slog.LevelInfo},
		{status: http.StatusTooManyRequests, want: slog.LevelInfo},
		{status: http.StatusInternalServerError, want: slog.LevelWarn},
		{status: http.StatusBadGateway, want: slog.LevelWarn},
		{status: http.StatusServiceUnavailable, want: slog.LevelWarn},
	}

	for _, tc := range cases {
		if got := accessLogLevel(tc.status); got != tc.want {
			t.Errorf("accessLogLevel(%d) = %v, want %v", tc.status, got, tc.want)
		}
	}
}

func TestAccessLogFilteringAtInfoAndDebugLevels(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)

	type testCase struct {
		name           string
		method         string
		path           string
		status         int
		body           string
		wantInfoEmit   bool
		wantInfoLevel  string
		wantDebugLevel string
	}

	cases := []testCase{
		{
			name: "200 /api/v1/healthz demoted", method: http.MethodGet, path: "/api/v1/healthz",
			status: http.StatusOK, body: `{"status":"ok"}`,
			wantInfoEmit: false, wantDebugLevel: "DEBUG",
		},
		{
			name: "200 /healthz demoted", method: http.MethodGet, path: "/healthz",
			status: http.StatusOK, body: `{"status":"ok"}`,
			wantInfoEmit: false, wantDebugLevel: "DEBUG",
		},
		{
			name: "200 normal backend API demoted", method: http.MethodGet, path: "/api/v1/projects",
			status: http.StatusOK, body: `{"items":[]}`,
			wantInfoEmit: false, wantDebugLevel: "DEBUG",
		},
		{
			name: "304 backend response demoted", method: http.MethodGet, path: "/api/v1/projects",
			status:       http.StatusNotModified,
			wantInfoEmit: false, wantDebugLevel: "DEBUG",
		},
		{
			name: "400 client error kept at INFO", method: http.MethodPost, path: "/api/v1/projects",
			status: http.StatusBadRequest, body: `{"error":{"code":"INVALID_ARGUMENT"}}`,
			wantInfoEmit: true, wantInfoLevel: "INFO", wantDebugLevel: "INFO",
		},
		{
			name: "404 not found kept at INFO", method: http.MethodGet, path: "/api/v1/missing",
			status: http.StatusNotFound, body: `{"error":{"code":"NOT_FOUND"}}`,
			wantInfoEmit: true, wantInfoLevel: "INFO", wantDebugLevel: "INFO",
		},
		{
			name: "500 internal error kept at WARN", method: http.MethodPost, path: "/api/v1/projects",
			status: http.StatusInternalServerError, body: `{"error":{"code":"INTERNAL"}}`,
			wantInfoEmit: true, wantInfoLevel: "WARN", wantDebugLevel: "WARN",
		},
		{
			name: "503 unhealthy healthz kept at WARN", method: http.MethodGet, path: "/api/v1/healthz",
			status: http.StatusServiceUnavailable, body: `{"error":{"code":"UNAVAILABLE"}}`,
			wantInfoEmit: true, wantInfoLevel: "WARN", wantDebugLevel: "WARN",
		},
	}

	assertFields := func(t *testing.T, got httpAccessLogEntry, tc testCase, wantLevel string) {
		t.Helper()
		if got.Level != wantLevel || got.Msg != "http request" ||
			got.Method != tc.method || got.Path != tc.path ||
			got.Status != tc.status || got.DurationMS == nil || got.Bytes == nil {
			t.Fatalf("unexpected log entry: %+v (want level=%s method=%s path=%s status=%d)",
				got, wantLevel, tc.method, tc.path, tc.status)
		}
		if tc.body != "" && *got.Bytes != len(tc.body) {
			t.Fatalf("bytes = %d, want %d", *got.Bytes, len(tc.body))
		}
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runAt := func(level slog.Level) []httpAccessLogEntry {
				var buf bytes.Buffer
				logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: level}))
				engine := gin.New()
				engine.Use(accessLog(logger))
				engine.Handle(tc.method, tc.path, func(c *gin.Context) {
					if tc.body != "" {
						c.Data(tc.status, "application/json", []byte(tc.body))
						return
					}
					c.Status(tc.status)
				})
				rec := httptest.NewRecorder()
				engine.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
				if rec.Code != tc.status {
					t.Fatalf("status = %d, want %d", rec.Code, tc.status)
				}
				return decodeHTTPAccessLogs(t, buf.String())
			}

			infoEntries := runAt(slog.LevelInfo)
			if tc.wantInfoEmit {
				if len(infoEntries) != 1 {
					t.Fatalf("at INFO: got %d entries, want 1", len(infoEntries))
				}
				assertFields(t, infoEntries[0], tc, tc.wantInfoLevel)
			} else if len(infoEntries) != 0 {
				t.Fatalf("at INFO: got %d entries (%+v), want 0", len(infoEntries), infoEntries)
			}

			debugEntries := runAt(slog.LevelDebug)
			if len(debugEntries) != 1 {
				t.Fatalf("at DEBUG: got %d entries, want 1", len(debugEntries))
			}
			assertFields(t, debugEntries[0], tc, tc.wantDebugLevel)
		})
	}
}

func TestAccessLogEndToEndThroughNewHandler(t *testing.T) {
	t.Run("INFO suppresses 2xx probes and preserves 4xx/5xx with request_id", func(t *testing.T) {
		var buf bytes.Buffer
		h, err := NewHandler(logx.New(&buf, "json", "info"), &handler.API{DB: fakeDB{}}, Options{})
		if err != nil {
			t.Fatal(err)
		}

		for _, p := range []string{"/api/v1/healthz", "/api/v1/livez"} {
			buf.Reset()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d, want 200", p, rec.Code)
			}
			if entries := decodeHTTPAccessLogs(t, buf.String()); len(entries) != 0 {
				t.Fatalf("GET %s emitted %d INFO access logs, want 0: %s", p, len(entries), buf.String())
			}
		}

		buf.Reset()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/does-not-exist", nil)
		req.Header.Set(requestIDHeader, "req-404-check")
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
		entries := decodeHTTPAccessLogs(t, buf.String())
		if len(entries) != 1 || entries[0].Level != "INFO" || entries[0].Status != http.StatusNotFound ||
			entries[0].Path != "/api/v1/does-not-exist" || entries[0].RequestID != "req-404-check" {
			t.Fatalf("404 access log = %+v", entries)
		}

		buf.Reset()
		unhealthy, err := NewHandler(logx.New(&buf, "json", "info"), &handler.API{DB: fakeDB{err: errors.New("db down")}}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, "/api/v1/healthz", nil)
		req.Header.Set(requestIDHeader, "req-503-check")
		unhealthy.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("unhealthy status = %d, want 503", rec.Code)
		}
		entries = decodeHTTPAccessLogs(t, buf.String())
		if len(entries) != 1 || entries[0].Level != "WARN" || entries[0].Status != http.StatusServiceUnavailable ||
			entries[0].Path != "/api/v1/healthz" || entries[0].RequestID != "req-503-check" {
			t.Fatalf("503 access log = %+v", entries)
		}
	})

	t.Run("DEBUG logs 2xx probes with full fields and request_id", func(t *testing.T) {
		var buf bytes.Buffer
		h, err := NewHandler(logx.New(&buf, "json", "debug"), &handler.API{DB: fakeDB{}}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/healthz", nil)
		req.Header.Set(requestIDHeader, "req-debug-check")
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		entries := decodeHTTPAccessLogs(t, buf.String())
		if len(entries) != 1 || entries[0].Level != "DEBUG" || entries[0].Status != http.StatusOK ||
			entries[0].Path != "/api/v1/healthz" || entries[0].RequestID != "req-debug-check" ||
			entries[0].DurationMS == nil || entries[0].Bytes == nil || *entries[0].Bytes <= 0 {
			t.Fatalf("debug access log = %+v", entries)
		}
	})
}

func TestAccessLogNilLoggerDoesNotPanic(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	engine := gin.New()
	engine.Use(accessLog(nil))
	engine.GET("/api/v1/healthz", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

type discardResponseWriter struct {
	header http.Header
}

func (w *discardResponseWriter) Header() http.Header         { return w.header }
func (w *discardResponseWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w *discardResponseWriter) WriteHeader(int)             {}

func BenchmarkAccessLogAtInfoLevel(b *testing.B) {
	gin.SetMode(gin.ReleaseMode)
	logger := slog.New(slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelInfo}))

	engine := gin.New()
	engine.Use(accessLog(logger))
	engine.GET("/api/v1/healthz", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	engine.GET("/api/v1/projects", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	engine.GET("/api/v1/missing", func(c *gin.Context) {
		c.Status(http.StatusNotFound)
	})

	cases := []struct {
		name   string
		target string
	}{
		{name: "Healthz_200", target: "http://server.internal/api/v1/healthz"},
		{name: "APIRequest_200", target: "http://server.internal/api/v1/projects"},
		{name: "ClientError_404", target: "http://server.internal/api/v1/missing"},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			req, err := http.NewRequest(http.MethodGet, tc.target, nil)
			if err != nil {
				b.Fatal(err)
			}
			w := &discardResponseWriter{header: make(http.Header)}

			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				engine.ServeHTTP(w, req)
			}
		})
	}
}
