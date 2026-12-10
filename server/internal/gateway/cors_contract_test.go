package gateway

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func parseCommaHeaderSet(raw string) map[string]bool {
	out := map[string]bool{}
	for token := range strings.SplitSeq(raw, ",") {
		trimmed := strings.ToLower(strings.TrimSpace(token))
		if trimmed != "" {
			out[trimmed] = true
		}
	}
	return out
}

// TestDesktopOriginAndHeadersCORSContract locks the cross-repo CORS contract between:
//   - Desktop main-process Origin preservation (t3code/apps/desktop/src/opengent/OpengentPlatformAuth.ts &
//     t3code/apps/desktop/src/window/RemoteRequestHeaders.ts),
//   - Platform SDK / auth headers (sdk/typescript & t3code/packages/opengent-auth),
//   - Instance Gateway fetch & T3 Runtime CORS headers (t3code/apps/web/src/opengent/gateway.ts &
//     t3code/apps/server/src/httpCors.ts),
//   - Gateway apiCORS (gateway.go) and instanceProxy.preflight (instance.go).
func TestDesktopOriginAndHeadersCORSContract(t *testing.T) {
	allowedOrigins := []string{"https://opengent.example.com", "t3code://app", "t3code-dev://app"}

	t.Run("apiCORS requires allowlisted Origin and permits all SDK and auth headers as exact tokens", func(t *testing.T) {
		handler := apiCORS(allowedOrigins, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))

		sdkHeaders := []string{
			"Authorization",
			"Content-Type",
			"Accept-Language",
			"Idempotency-Key",
			"X-OpenGent-Tenant",
			"X-OpenGent-Client",
			"traceparent",
			"tracestate",
		}

		for _, origin := range []string{"t3code://app", "t3code-dev://app", "https://opengent.example.com"} {
			req := httptest.NewRequest(http.MethodOptions, "https://opengent.example.com/api/v1/me", nil)
			req.Header.Set("Origin", origin)
			req.Header.Set("Access-Control-Request-Method", http.MethodGet)
			req.Header.Set("Access-Control-Request-Headers", strings.Join(sdkHeaders, ", "))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusNoContent {
				t.Fatalf("origin %q preflight: got status %d, want %d", origin, rec.Code, http.StatusNoContent)
			}
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != origin {
				t.Fatalf("origin %q: Allow-Origin = %q, want %q", origin, got, origin)
			}
			allowSet := parseCommaHeaderSet(rec.Header().Get("Access-Control-Allow-Headers"))
			for _, h := range sdkHeaders {
				if !allowSet[strings.ToLower(h)] {
					t.Errorf("apiCORS Allow-Headers %v missing exact header token %q", allowSet, h)
				}
			}
		}

		// Regression guard for 2026-12-10 desktop bug: if Electron strips Origin, apiCORS must return 403.
		stripped := httptest.NewRequest(http.MethodOptions, "https://opengent.example.com/api/v1/me", nil)
		stripped.Header.Set("Access-Control-Request-Method", http.MethodGet)
		stripped.Header.Set("Access-Control-Request-Headers", "authorization")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, stripped)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("missing Origin preflight: got status %d, want %d", rec.Code, http.StatusForbidden)
		}
	})

	t.Run("instanceProxy preflight requires allowlisted Origin and covers all T3 Runtime + OpenGent headers as exact tokens", func(t *testing.T) {
		proxy := NewInstanceProxy(InstanceOptions{
			EnvDomain:      "env.opengent.example.com",
			AllowedOrigins: allowedOrigins,
		})
		const instanceURL = "https://ins-01j00000000000000000000000.env.opengent.example.com/.well-known/t3/environment"

		instanceHeaders := []string{
			"Authorization",
			"Content-Type",
			"Content-Encoding",
			"DPoP",
			"If-None-Match",
			"If-Modified-Since",
			"X-OpenGent-Authorization",
			"X-Requested-With",
			"X-T3-Orchestration-Protocol",
			"traceparent",
			"tracestate",
			"b3",
		}

		for _, origin := range []string{"t3code://app", "t3code-dev://app"} {
			req := httptest.NewRequest(http.MethodOptions, instanceURL, nil)
			req.Header.Set("Origin", origin)
			req.Header.Set("Access-Control-Request-Method", http.MethodGet)
			req.Header.Set("Access-Control-Request-Headers", strings.Join(instanceHeaders, ", "))
			rec := httptest.NewRecorder()
			proxy.ServeHTTP(rec, req)

			if rec.Code != http.StatusNoContent {
				t.Fatalf("origin %q instance preflight: got status %d, want %d", origin, rec.Code, http.StatusNoContent)
			}
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != origin {
				t.Fatalf("origin %q: Allow-Origin = %q, want %q", origin, got, origin)
			}
			if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
				t.Fatalf("origin %q: Allow-Credentials = %q, want true", origin, got)
			}
			allowSet := parseCommaHeaderSet(rec.Header().Get("Access-Control-Allow-Headers"))
			for _, h := range instanceHeaders {
				if !allowSet[strings.ToLower(h)] {
					t.Errorf("instanceProxy Allow-Headers %v missing exact header token %q", allowSet, h)
				}
			}
		}

		// Empty Origin (stripped by Electron if shouldPreserveOrigin fails) is rejected with 403.
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodOptions, instanceURL, nil)
		req.Header.Set("Access-Control-Request-Method", http.MethodGet)
		req.Header.Set("Access-Control-Request-Headers", "x-opengent-authorization")
		proxy.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("missing Origin instance preflight: got status %d, want %d", rec.Code, http.StatusForbidden)
		}
	})

	t.Run("live parity with t3code/apps/server/src/httpCors.ts when submodule is checked out", func(t *testing.T) {
		httpCorsPath := filepath.Join("..", "..", "..", "t3code", "apps", "server", "src", "httpCors.ts")
		raw, err := os.ReadFile(httpCorsPath)
		if errors.Is(err, os.ErrNotExist) {
			t.Skip("t3code submodule not checked out; skipping live httpCors.ts parity check")
		}
		if err != nil {
			t.Fatalf("read %s: %v", httpCorsPath, err)
		}
		src := string(raw)

		// Extract browserApiCorsAllowedHeaders array block and verify every literal header is allowed by Gateway.
		blockRe := regexp.MustCompile(`browserApiCorsAllowedHeaders\s*=\s*\[(?s:(.*?))\]`)
		strRe := regexp.MustCompile(`"([^"]+)"`)
		m := blockRe.FindStringSubmatch(src)
		if len(m) < 2 {
			t.Fatalf("could not locate browserApiCorsAllowedHeaders in %s", httpCorsPath)
		}
		allowSet := parseCommaHeaderSet(preflightAllowedHeaders)
		found := 0
		for _, lit := range strRe.FindAllStringSubmatch(m[1], -1) {
			hdr := strings.ToLower(strings.TrimSpace(lit[1]))
			found++
			if !allowSet[hdr] {
				t.Errorf("Gateway preflightAllowedHeaders is missing T3 Runtime header %q from %s", hdr, httpCorsPath)
			}
		}
		if found == 0 {
			t.Fatalf("parsed 0 literal headers from browserApiCorsAllowedHeaders in %s", httpCorsPath)
		}

		originBlockRe := regexp.MustCompile(`DESKTOP_RENDERER_ORIGINS\s*=\s*\[(?s:(.*?))\]`)
		if om := originBlockRe.FindStringSubmatch(src); len(om) >= 2 {
			defaultSet := map[string]bool{"t3code://app": true, "t3code-dev://app": true}
			for _, lit := range strRe.FindAllStringSubmatch(om[1], -1) {
				if !defaultSet[lit[1]] {
					t.Errorf("DESKTOP_RENDERER_ORIGINS in %s includes unexpected origin %q; update Gateway CORS defaults and contract test", httpCorsPath, lit[1])
				}
			}
		}
	})
}
