package gateway

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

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
