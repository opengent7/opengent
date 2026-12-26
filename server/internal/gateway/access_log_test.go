package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type gatewayAccessLogEntry struct {
	Level      string `json:"level"`
	Msg        string `json:"msg"`
	Host       string `json:"host"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	Status     int    `json:"status"`
	Bytes      int64  `json:"bytes"`
	DurationMS *int64 `json:"duration_ms"`
	Remote     string `json:"remote"`
	ClientIP   string `json:"client_ip"`
}

func decodeGatewayAccessLogs(t *testing.T, raw string) []gatewayAccessLogEntry {
	t.Helper()
	var entries []gatewayAccessLogEntry
	for line := range strings.SplitSeq(strings.TrimSpace(raw), "\n") {
		if line == "" {
			continue
		}
		var e gatewayAccessLogEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("unmarshal log line %q: %v", line, err)
		}
		if e.Msg == "access" {
			entries = append(entries, e)
		}
	}
	return entries
}

func TestAccessLogLevelMatrix(t *testing.T) {
	cases := []struct {
		name   string
		method string
		path   string
		status int
		want   slog.Level
	}{
		{name: "healthz 200 GET", method: http.MethodGet, path: "/healthz", status: http.StatusOK, want: slog.LevelDebug},
		{name: "healthz 204 HEAD", method: http.MethodHead, path: "/healthz", status: http.StatusNoContent, want: slog.LevelDebug},
		{name: "healthz 304 GET", method: http.MethodGet, path: "/healthz", status: http.StatusNotModified, want: slog.LevelInfo},
		{name: "healthz 200 POST", method: http.MethodPost, path: "/healthz", status: http.StatusOK, want: slog.LevelInfo},
		{name: "healthz 405 POST", method: http.MethodPost, path: "/healthz", status: http.StatusMethodNotAllowed, want: slog.LevelInfo},
		{name: "healthz 503 GET", method: http.MethodGet, path: "/healthz", status: http.StatusServiceUnavailable, want: slog.LevelWarn},
		{name: "api healthz 200 GET", method: http.MethodGet, path: "/api/v1/healthz", status: http.StatusOK, want: slog.LevelDebug},
		{name: "api healthz 502 GET", method: http.MethodGet, path: "/api/v1/healthz", status: http.StatusBadGateway, want: slog.LevelWarn},
		{name: "api livez 200 GET", method: http.MethodGet, path: "/api/v1/livez", status: http.StatusOK, want: slog.LevelDebug},
		{name: "api livez 500 GET", method: http.MethodGet, path: "/api/v1/livez", status: http.StatusInternalServerError, want: slog.LevelWarn},

		{name: "user asset 200 GET", method: http.MethodGet, path: "/assets/index-abc123.js", status: http.StatusOK, want: slog.LevelDebug},
		{name: "user asset 206 GET", method: http.MethodGet, path: "/assets/index-abc123.js", status: http.StatusPartialContent, want: slog.LevelDebug},
		{name: "user asset 304 GET", method: http.MethodGet, path: "/assets/index-abc123.js", status: http.StatusNotModified, want: slog.LevelDebug},
		{name: "user asset 200 HEAD", method: http.MethodHead, path: "/assets/index-abc123.js", status: http.StatusOK, want: slog.LevelDebug},
		{name: "user asset 404 GET", method: http.MethodGet, path: "/assets/missing.js", status: http.StatusNotFound, want: slog.LevelInfo},
		{name: "user asset 500 GET", method: http.MethodGet, path: "/assets/index-abc123.js", status: http.StatusInternalServerError, want: slog.LevelWarn},
		{name: "user asset 200 POST", method: http.MethodPost, path: "/assets/index-abc123.js", status: http.StatusOK, want: slog.LevelInfo},
		{name: "user asset traversal 301", method: http.MethodGet, path: "/assets/../api/v1/projects", status: http.StatusMovedPermanently, want: slog.LevelInfo},
		{name: "admin asset 200 GET", method: http.MethodGet, path: "/admin/assets/index-abc123.js", status: http.StatusOK, want: slog.LevelDebug},
		{name: "admin asset 304 GET", method: http.MethodGet, path: "/admin/assets/index-abc123.js", status: http.StatusNotModified, want: slog.LevelDebug},
		{name: "admin asset 404 GET", method: http.MethodGet, path: "/admin/assets/missing.js", status: http.StatusNotFound, want: slog.LevelInfo},
		{name: "admin asset 502 GET", method: http.MethodGet, path: "/admin/assets/index-abc123.js", status: http.StatusBadGateway, want: slog.LevelWarn},
		{name: "admin asset traversal 200", method: http.MethodGet, path: "/admin/assets/../secret.js", status: http.StatusOK, want: slog.LevelInfo},

		{name: "api projects 200", method: http.MethodGet, path: "/api/v1/projects", status: http.StatusOK, want: slog.LevelInfo},
		{name: "api projects 401", method: http.MethodGet, path: "/api/v1/projects", status: http.StatusUnauthorized, want: slog.LevelInfo},
		{name: "api projects 500", method: http.MethodGet, path: "/api/v1/projects", status: http.StatusInternalServerError, want: slog.LevelWarn},
		{name: "root spa 200", method: http.MethodGet, path: "/", status: http.StatusOK, want: slog.LevelInfo},
		{name: "admin spa 200", method: http.MethodGet, path: "/admin/", status: http.StatusOK, want: slog.LevelInfo},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := accessLogLevel(tc.method, tc.path, tc.status); got != tc.want {
				t.Fatalf("accessLogLevel(%q, %q, %d) = %v, want %v", tc.method, tc.path, tc.status, got, tc.want)
			}
		})
	}
}

func TestAccessLogFilteringAtInfoAndDebugLevels(t *testing.T) {
	_, trustedNet, _ := net.ParseCIDR("10.0.0.0/8")
	trusted := []*net.IPNet{trustedNet}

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
			name: "200 /healthz demoted", method: http.MethodGet, path: "/healthz",
			status: http.StatusOK, body: `{"status":"ok"}`,
			wantInfoEmit: false, wantDebugLevel: "DEBUG",
		},
		{
			name: "200 /api/v1/healthz demoted", method: http.MethodGet, path: "/api/v1/healthz",
			status: http.StatusOK, body: `{"status":"ok"}`,
			wantInfoEmit: false, wantDebugLevel: "DEBUG",
		},
		{
			name: "200 /api/v1/livez demoted", method: http.MethodGet, path: "/api/v1/livez",
			status: http.StatusOK, body: `{"status":"ok"}`,
			wantInfoEmit: false, wantDebugLevel: "DEBUG",
		},
		{
			name: "200 /assets/* demoted", method: http.MethodGet, path: "/assets/app-123.js",
			status: http.StatusOK, body: "console.log(1)",
			wantInfoEmit: false, wantDebugLevel: "DEBUG",
		},
		{
			name: "304 /admin/assets/* demoted", method: http.MethodGet, path: "/admin/assets/admin-123.css",
			status:       http.StatusNotModified,
			wantInfoEmit: false, wantDebugLevel: "DEBUG",
		},
		{
			name: "200 /api/v1/projects kept at INFO", method: http.MethodGet, path: "/api/v1/projects",
			status: http.StatusOK, body: `{"items":[]}`,
			wantInfoEmit: true, wantInfoLevel: "INFO", wantDebugLevel: "INFO",
		},
		{
			name: "404 /assets/missing.js kept at INFO", method: http.MethodGet, path: "/assets/missing.js",
			status: http.StatusNotFound, body: "not found",
			wantInfoEmit: true, wantInfoLevel: "INFO", wantDebugLevel: "INFO",
		},
		{
			name: "404 /admin/assets/missing.js kept at INFO", method: http.MethodGet, path: "/admin/assets/missing.js",
			status: http.StatusNotFound, body: "not found",
			wantInfoEmit: true, wantInfoLevel: "INFO", wantDebugLevel: "INFO",
		},
		{
			name: "503 /healthz kept at WARN", method: http.MethodGet, path: "/healthz",
			status: http.StatusServiceUnavailable, body: `{"status":"degraded"}`,
			wantInfoEmit: true, wantInfoLevel: "WARN", wantDebugLevel: "WARN",
		},
		{
			name: "502 /api/v1/healthz kept at WARN", method: http.MethodGet, path: "/api/v1/healthz",
			status: http.StatusBadGateway, body: `{"error":{"code":"UNAVAILABLE"}}`,
			wantInfoEmit: true, wantInfoLevel: "WARN", wantDebugLevel: "WARN",
		},
	}

	assertFields := func(t *testing.T, got gatewayAccessLogEntry, tc testCase, wantLevel string) {
		t.Helper()
		if got.Level != wantLevel || got.Msg != "access" ||
			got.Host != "opengent.test" || got.Method != tc.method ||
			got.Path != tc.path || got.Status != tc.status ||
			got.Bytes != int64(len(tc.body)) || got.DurationMS == nil ||
			got.Remote != "10.0.0.5:43210" || got.ClientIP != "198.51.100.25" {
			t.Fatalf("unexpected log entry: %+v (want level=%s path=%s status=%d bytes=%d)",
				got, wantLevel, tc.path, tc.status, len(tc.body))
		}
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				if tc.body != "" {
					_, _ = io.WriteString(w, tc.body)
				}
			})

			runAt := func(level slog.Level) []gatewayAccessLogEntry {
				var buf bytes.Buffer
				logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: level}))
				req := httptest.NewRequest(tc.method, "https://opengent.test"+tc.path, nil)
				req.RemoteAddr = "10.0.0.5:43210"
				req.Header.Set("X-Forwarded-For", "198.51.100.25")
				rec := httptest.NewRecorder()
				accessLog(logger, trusted, next).ServeHTTP(rec, req)
				if rec.Code != tc.status {
					t.Fatalf("status = %d, want %d", rec.Code, tc.status)
				}
				return decodeGatewayAccessLogs(t, buf.String())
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
	webDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(webDir, "assets"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte("<html>web</html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webDir, "assets", "app-xyz.js"), []byte("console.log('web')"), 0o600); err != nil {
		t.Fatal(err)
	}

	adminDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(adminDir, "assets"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(adminDir, "index.html"), []byte("<html>admin</html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(adminDir, "assets", "admin-xyz.js"), []byte("console.log('admin')"), 0o600); err != nil {
		t.Fatal(err)
	}

	h, logs := newGateway(t, func(o *Options) {
		o.WebRoot = webDir
		o.AdminRoot = adminDir
	})

	for _, p := range []string{"/healthz", "/api/v1/healthz", "/assets/app-xyz.js", "/admin/assets/admin-xyz.js"} {
		logs.Reset()
		rec := serve(h, http.MethodGet, "https://opengent.test"+p, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d, want 200", p, rec.Code)
		}
		if entries := decodeGatewayAccessLogs(t, logs.String()); len(entries) != 0 {
			t.Fatalf("GET %s emitted %d INFO access logs, want 0: %s", p, len(entries), logs.String())
		}
	}

	for _, p := range []string{"/assets/missing.js", "/admin/assets/missing.js"} {
		logs.Reset()
		rec := serve(h, http.MethodGet, "https://opengent.test"+p, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s: status=%d, want 404", p, rec.Code)
		}
		entries := decodeGatewayAccessLogs(t, logs.String())
		if len(entries) != 1 || entries[0].Level != "INFO" || entries[0].Status != http.StatusNotFound || entries[0].Path != p {
			t.Fatalf("GET %s: got entries %+v", p, entries)
		}
	}
}

func TestAccessLogNilLoggerDoesNotPanic(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "https://opengent.test/api/v1/projects", nil)
	accessLog(nil, nil, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

type discardResponseWriter struct{}

func (discardResponseWriter) Header() http.Header         { return nil }
func (discardResponseWriter) Write(p []byte) (int, error) { return len(p), nil }
func (discardResponseWriter) WriteHeader(int)             {}

func BenchmarkAccessLogAtInfoLevel(b *testing.B) {
	_, trustedNet, _ := net.ParseCIDR("10.0.0.0/8")
	trusted := []*net.IPNet{trustedNet}
	logger := slog.New(slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelInfo}))

	cases := []struct {
		name   string
		method string
		target string
		status int
		body   []byte
	}{
		{name: "Healthz_200", method: http.MethodGet, target: "https://opengent.test/healthz", status: http.StatusOK, body: []byte(`{"status":"ok"}` + "\n")},
		{name: "APIHealthz_200", method: http.MethodGet, target: "https://opengent.test/api/v1/healthz", status: http.StatusOK, body: []byte(`{"status":"ok"}` + "\n")},
		{name: "StaticAsset_200", method: http.MethodGet, target: "https://opengent.test/assets/index-abc123.js", status: http.StatusOK, body: []byte("console.log(1)")},
		{name: "AdminStaticAsset_304", method: http.MethodGet, target: "https://opengent.test/admin/assets/index-abc123.js", status: http.StatusNotModified},
		{name: "APIRequest_200", method: http.MethodGet, target: "https://opengent.test/api/v1/projects", status: http.StatusOK, body: []byte(`{"items":[]}`)},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				if len(tc.body) > 0 {
					_, _ = w.Write(tc.body)
				}
			})
			h := accessLog(logger, trusted, next)
			req, err := http.NewRequest(tc.method, tc.target, nil)
			if err != nil {
				b.Fatal(err)
			}
			req.RemoteAddr = "10.0.0.5:43210"
			req.Header.Set("X-Forwarded-For", "198.51.100.25")
			var w discardResponseWriter

			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				h.ServeHTTP(w, req)
			}
		})
	}
}
