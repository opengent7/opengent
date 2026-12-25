package gateway

import (
	"net/http"
	"net/http/httptest"
	"net/url"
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

func TestGatewayContentAccessQueryPreservesAuthorizationErrors(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Forwarded-Query", r.URL.RawQuery)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := apiProxy(target, nil, nil)
	for _, tc := range []struct{ path, query, want string }{
		{"/api/v1/instances/ins_1/content-access", "expected_access=%zz", "expected_access="},
		{"/api/v1/instances/ins_1/%63ontent-access", "expected_access=owner;", "expected_access="},
		{"/api/v1/instances/ins_1/content-access/", "expected_access=owner&bad=%zz", "expected_access="},
		{"/api/v1/instances/ins_1/content-access", "%65xpected_access=owner", "%65xpected_access=owner"},
		{"/api/v1/instances/ins_1/content-access", "expected_access=share%2Fbkg_1", "expected_access=share%2Fbkg_1"},
		{"/api/v1/instances/ins_1/content-access", "expected_access=owner&expected_access=owner", "expected_access=owner&expected_access=owner"},
		{"/api/v1/instances/ins_1", "expected_access=%zz&other=ok", "other=ok"},
	} {
		w := httptest.NewRecorder()
		proxy.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path+"?"+tc.query, nil))
		if got := w.Header().Get("X-Forwarded-Query"); w.Code != http.StatusNoContent || got != tc.want {
			t.Errorf("%s?%s: forwarded %q, want %q", tc.path, tc.query, got, tc.want)
		}
	}
}
