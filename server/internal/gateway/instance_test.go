package gateway

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

type reauthOnlyAuthorizer struct {
	authorizeCalls atomic.Int32
	reauthorized   chan struct{}
}

func (*reauthOnlyAuthorizer) AuthorizeToken(context.Context, string, string, bool) (Route, error) {
	return Route{}, nil
}

func (*reauthOnlyAuthorizer) AuthorizeTicket(context.Context, string, string, bool) (Route, error) {
	return Route{}, nil
}

func (*reauthOnlyAuthorizer) AuthorizePreviewTicket(context.Context, string, string, int, bool) (Route, error) {
	return Route{}, nil
}

func (a *reauthOnlyAuthorizer) AuthorizeSession(context.Context, string, string, string, bool) (Route, error) {
	a.authorizeCalls.Add(1)
	return Route{}, nil
}

func (a *reauthOnlyAuthorizer) ReauthorizeSession(context.Context, string, string, string) (Route, error) {
	select {
	case a.reauthorized <- struct{}{}:
	default:
	}
	return Route{}, nil
}

func TestWebSocketRevalidationHasNoInitialAccessSideEffects(t *testing.T) {
	authorizer := &reauthOnlyAuthorizer{reauthorized: make(chan struct{}, 1)}
	p := &instanceProxy{o: InstanceOptions{
		Authorizer: authorizer, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		WebSocketReauthorizeInterval: time.Millisecond,
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.monitorWebSocket(ctx, cancel, Route{InstanceID: "ins_test", UserID: "usr_test", SessionID: "ses_test"})
	select {
	case <-authorizer.reauthorized:
	case <-time.After(time.Second):
		t.Fatal("websocket was not revalidated")
	}
	if calls := authorizer.authorizeCalls.Load(); calls != 0 {
		t.Fatalf("revalidation used initial authorization and may enqueue a wake, calls=%d", calls)
	}
}

func TestRuntimeSessionRevocationOnlyForAuthorizationLoss(t *testing.T) {
	for _, tt := range []struct {
		code errs.Code
		want bool
	}{
		{errs.CodeUnauthenticated, true},
		{errs.CodePermissionDenied, true},
		{errs.CodeNotFound, true},
		{errs.CodeAccountDisabled, true},
		{errs.CodePasswordChangeRequired, true},
		{errs.CodeTenantSuspended, true},
		{errs.CodeInternal, false},
		{errs.CodeUnavailable, false},
		{errs.CodeInstanceStopped, false},
	} {
		if got := revokesRuntimeSessions(tt.code); got != tt.want {
			t.Errorf("code %s: got %v, want %v", tt.code, got, tt.want)
		}
	}
}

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

func TestCookieOnlyAllowsReadsOnly(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	key := DeriveCookieKey([]byte("seed-0123456789abcdef0123456789ab"))
	authorizer := &reauthOnlyAuthorizer{}
	p := &instanceProxy{
		o:       InstanceOptions{Authorizer: authorizer, CookieKey: key, PublicScheme: "https", Now: func() time.Time { return now }},
		cookies: cookieCodec{key: key},
	}
	session := p.cookies.encode(sessionClaims{InstanceID: "ins_a", UserID: "usr_a", SessionID: "ses_a", Expires: now.Add(SessionTTL).Unix()})
	for _, tt := range []struct {
		name    string
		method  string
		headers map[string]string
		want    errs.Code
	}{
		{"read", http.MethodGet, nil, ""},
		{"head", http.MethodHead, nil, ""},
		{"write from the instance itself", http.MethodPost, map[string]string{"Origin": "https://ins_a.env.example", "Sec-Fetch-Site": "same-origin"}, errs.CodePermissionDenied},
		{"write from elsewhere", http.MethodDelete, map[string]string{"Origin": "https://evil.example"}, errs.CodePermissionDenied},
		{"websocket upgrade", http.MethodGet, map[string]string{"Upgrade": "websocket", "Connection": "Upgrade"}, errs.CodePermissionDenied},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, "https://ins_a.env.example/api/rpc", nil)
			for k, v := range tt.headers {
				r.Header.Set(k, v)
			}
			_, err := p.authorize(httptest.NewRecorder(), r, "ins_a", Credentials{Session: session})
			var got errs.Code
			if err != nil {
				got = errs.From(err).Code
			}
			if got != tt.want {
				t.Fatalf("code = %q, want %q (err %v)", got, tt.want, err)
			}
		})
	}
}

func TestInstanceAndPreviewHostAcceptsHyphenID(t *testing.T) {
	ip := &instanceProxy{o: InstanceOptions{EnvDomain: ".env.example"}}
	for _, tt := range []struct {
		host string
		want string
	}{
		{"ins_01m905xemfyzgvfw5b4q8gkjhz.env.example", "ins_01m905xemfyzgvfw5b4q8gkjhz"},
		{"ins-01m905xemfyzgvfw5b4q8gkjhz.env.example:443", "ins_01m905xemfyzgvfw5b4q8gkjhz"},
		{"INS-01M905XEMFYZGVFW5B4Q8GKJHZ.env.example", "ins_01m905xemfyzgvfw5b4q8gkjhz"},
		{"ins-.env.example", ""},
		{"other.env.example", ""},
		{"a.ins-01m905xemfyzgvfw5b4q8gkjhz.env.example", ""},
	} {
		if got := ip.instanceID(tt.host); got != tt.want {
			t.Errorf("instanceID(%q) = %q, want %q", tt.host, got, tt.want)
		}
	}

	pp := &previewProxy{o: PreviewOptions{PreviewDomain: ".preview.example"}}
	for _, tt := range []struct {
		host     string
		wantPort int
		wantID   string
	}{
		{"3000-ins_01m905xemfyzgvfw5b4q8gkjhz.preview.example", 3000, "ins_01m905xemfyzgvfw5b4q8gkjhz"},
		{"3000-ins-01m905xemfyzgvfw5b4q8gkjhz.preview.example:443", 3000, "ins_01m905xemfyzgvfw5b4q8gkjhz"},
		{"0-ins-01m905xemfyzgvfw5b4q8gkjhz.preview.example", 0, ""},
		{"3000-ins-.preview.example", 0, ""},
	} {
		port, id := pp.target(tt.host)
		if port != tt.wantPort || id != tt.wantID {
			t.Errorf("target(%q) = (%d, %q), want (%d, %q)", tt.host, port, id, tt.wantPort, tt.wantID)
		}
	}
}
