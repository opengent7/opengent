package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestInstanceProxyModifyResponseSanitizesRuntimeHeaders(t *testing.T) {
	tests := []struct {
		name          string
		origin        string
		wantOrigin    string
		wantCreds     string
		wantSetCookie []string
	}{
		{
			name:          "allowed origin",
			origin:        "https://app.example",
			wantOrigin:    "https://app.example",
			wantCreds:     "true",
			wantSetCookie: []string{"t3=ok; Path=/"},
		},
		{
			name:          "disallowed origin",
			origin:        "https://evil.example",
			wantSetCookie: []string{"t3=ok; Path=/"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &instanceProxy{o: InstanceOptions{AllowedOrigins: []string{"https://app.example"}}}
			req := httptest.NewRequest(http.MethodGet, "https://ins_01.env.example/", nil)
			req.Header.Set("Origin", tt.origin)
			resp := &http.Response{
				Request: req,
				Header: http.Header{
					"Access-Control-Allow-Origin":          {"*"},
					"Access-Control-Allow-Credentials":     {"true"},
					"Access-Control-Allow-Headers":         {"X-OpenGent-Authorization"},
					"Access-Control-Allow-Methods":         {"GET"},
					"Access-Control-Allow-Private-Network": {"true"},
					"Access-Control-Expose-Headers":        {"X-Request-ID"},
					"Access-Control-Max-Age":               {"600"},
					"Set-Cookie":                           {"og_gw = forged; Domain=env.example; Path=/", "t3=ok; Path=/"},
				},
			}

			if err := p.modifyResponse(resp); err != nil {
				t.Fatal(err)
			}
			if got := resp.Header.Get("Access-Control-Allow-Origin"); got != tt.wantOrigin {
				t.Fatalf("allow origin = %q, want %q", got, tt.wantOrigin)
			}
			if got := resp.Header.Get("Access-Control-Allow-Credentials"); got != tt.wantCreds {
				t.Fatalf("allow credentials = %q, want %q", got, tt.wantCreds)
			}
			for _, name := range []string{
				"Access-Control-Allow-Headers",
				"Access-Control-Allow-Methods",
				"Access-Control-Allow-Private-Network",
				"Access-Control-Max-Age",
			} {
				if got := resp.Header.Get(name); got != "" {
					t.Errorf("%s = %q, want empty", name, got)
				}
			}
			if got := resp.Header.Get("Access-Control-Expose-Headers"); got != "X-Request-ID" {
				t.Fatalf("expose headers = %q, want preserved Runtime value", got)
			}
			if got := resp.Header.Values("Set-Cookie"); len(got) != len(tt.wantSetCookie) || got[0] != tt.wantSetCookie[0] {
				t.Fatalf("set-cookie = %v, want %v", got, tt.wantSetCookie)
			}
		})
	}
}
