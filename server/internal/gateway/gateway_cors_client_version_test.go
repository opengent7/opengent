package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAPICORSAllowsClientVersionHeaderOnPreflightAndConnect(t *testing.T) {
	const origin = "https://console.opengent.example"
	called := 0
	var gotVersion string
	handler := apiCORS([]string{origin}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called++
		gotVersion = r.Header.Get("X-OpenGent-Client-Version")
		w.WriteHeader(http.StatusOK)
	}))

	for _, path := range []string{"/api/v1/instances/ins_1:connect", "/api/v1/break-glass-grants/bkg_1:connect"} {
		req := httptest.NewRequest(http.MethodOptions, path, nil)
		req.Header.Set("Origin", origin)
		req.Header.Set("Access-Control-Request-Method", http.MethodPost)
		req.Header.Set("Access-Control-Request-Headers", "Authorization, X-OpenGent-Tenant, X-OpenGent-Client-Version")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("OPTIONS %s status = %d, want 204", path, rec.Code)
		}
		allowHeaders := rec.Header().Get("Access-Control-Allow-Headers")
		if !strings.Contains(allowHeaders, "X-OpenGent-Client-Version") {
			t.Fatalf("OPTIONS %s Access-Control-Allow-Headers = %q, missing X-OpenGent-Client-Version", path, allowHeaders)
		}

		postReq := httptest.NewRequest(http.MethodPost, path, nil)
		postReq.Header.Set("Origin", origin)
		postReq.Header.Set("X-OpenGent-Client-Version", "0.2.3")
		postRec := httptest.NewRecorder()
		handler.ServeHTTP(postRec, postReq)
		if postRec.Code != http.StatusOK || gotVersion != "0.2.3" {
			t.Fatalf("POST %s status=%d version=%q", path, postRec.Code, gotVersion)
		}
		if postRec.Header().Get("Access-Control-Allow-Origin") != origin {
			t.Fatalf("POST %s missing allow-origin header", path)
		}
	}
	if called != 2 {
		t.Fatalf("expected 2 downstream connect calls, got %d", called)
	}
}
