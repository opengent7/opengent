package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

type reauthOnlyAuthorizer struct {
	authorizeCalls atomic.Int32
	reauthCalls    atomic.Int32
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

func (a *reauthOnlyAuthorizer) ReauthorizeSession(_ context.Context, userID, sessionID, instanceID string) (Route, error) {
	a.reauthCalls.Add(1)
	return Route{InstanceID: instanceID, UserID: userID, SessionID: sessionID}, nil
}

func TestWebSocketRevalidationHasNoInitialAccessSideEffects(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		authorizer := &reauthOnlyAuthorizer{}
		interval := 10 * time.Millisecond
		p := NewInstanceProxy(InstanceOptions{
			Authorizer:                   authorizer,
			Logger:                       slog.New(slog.NewTextHandler(io.Discard, nil)),
			WebSocketReauthorizeInterval: interval,
		}).(*instanceProxy)
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		unregister := p.monitor.register(ctx, cancel, Route{InstanceID: "ins_test", UserID: "usr_test", SessionID: "ses_test"})
		synctest.Wait()

		time.Sleep(interval)
		synctest.Wait()
		if calls := authorizer.reauthCalls.Load(); calls != 1 {
			t.Fatalf("reauth calls = %d, want 1", calls)
		}
		if calls := authorizer.authorizeCalls.Load(); calls != 0 {
			t.Fatalf("revalidation used initial authorization and may enqueue a wake, calls=%d", calls)
		}
		if ctx.Err() != nil {
			t.Fatalf("healthy stream canceled unexpectedly: %v", context.Cause(ctx))
		}

		unregister()
		synctest.Wait()
		callsAfterUnregister := authorizer.reauthCalls.Load()
		time.Sleep(5 * interval)
		synctest.Wait()
		if got := authorizer.reauthCalls.Load(); got != callsAfterUnregister {
			t.Fatalf("rechecks continued after unregister: got %d calls, want %d", got, callsAfterUnregister)
		}
	})
}

type deniedStream struct {
	*routeReturningAuthorizer
	deniedInstanceID string
	code             errs.Code
	deniedCalls      atomic.Int32
	allowedCalls     atomic.Int32
}

func (d *deniedStream) ReauthorizeSession(_ context.Context, _, _, instanceID string) (Route, error) {
	if d.deniedInstanceID == "" || instanceID == d.deniedInstanceID {
		d.deniedCalls.Add(1)
		return Route{}, errs.New(d.code, "denied")
	}
	d.allowedCalls.Add(1)
	return Route{InstanceID: instanceID}, nil
}

func TestStreamFailureOnlyCancelsCurrentRequest(t *testing.T) {
	for _, code := range []errs.Code{
		errs.CodeUnauthenticated, errs.CodePermissionDenied, errs.CodeNotFound, errs.CodeAccountDisabled,
		errs.CodePasswordChangeRequired, errs.CodeTenantSuspended, errs.CodeInternal, errs.CodeUnavailable, errs.CodeInstanceStopped, errs.CodeClientUpgradeRequired,
	} {
		t.Run(string(code), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				interval := 10 * time.Millisecond
				authz := &deniedStream{
					routeReturningAuthorizer: &routeReturningAuthorizer{},
					deniedInstanceID:         "ins_1",
					code:                     code,
				}
				p := NewInstanceProxy(InstanceOptions{
					WebSocketReauthorizeInterval: interval,
					Authorizer:                   authz,
				}).(*instanceProxy)
				root, stop := context.WithCancel(t.Context())
				defer stop()
				deniedCtx, cancelDenied := context.WithCancelCause(root)
				defer cancelDenied(nil)
				otherCtx, cancelOther := context.WithCancelCause(root)
				defer cancelOther(nil)

				unregDenied := p.monitor.register(deniedCtx, cancelDenied, Route{InstanceID: "ins_1"})
				defer unregDenied()
				unregOther := p.monitor.register(otherCtx, cancelOther, Route{InstanceID: "ins_2"})
				synctest.Wait()

				time.Sleep(interval)
				synctest.Wait()
				if deniedCtx.Err() == nil {
					t.Fatalf("did not terminate for %s", code)
				}
				var revoked *streamRevokedError
				if !errors.As(context.Cause(deniedCtx), &revoked) || errs.From(revoked.err).Code != code {
					t.Fatalf("cause = %v, want streamRevokedError(%s)", context.Cause(deniedCtx), code)
				}
				if root.Err() != nil {
					t.Fatal("other sessions canceled via root context")
				}
				if otherCtx.Err() != nil {
					t.Fatalf("sibling stream canceled unexpectedly: %v", context.Cause(otherCtx))
				}
				if got := authz.deniedCalls.Load(); got != 1 {
					t.Fatalf("denied calls = %d, want 1", got)
				}

				unregOther()
				synctest.Wait()
				allowedAfterUnregister := authz.allowedCalls.Load()
				time.Sleep(3 * interval)
				synctest.Wait()
				if got := authz.deniedCalls.Load(); got != 1 {
					t.Fatalf("revoked stream continued rechecking: calls=%d, want 1", got)
				}
				if got := authz.allowedCalls.Load(); got != allowedAfterUnregister {
					t.Fatalf("unregistered sibling stream continued rechecking: calls=%d, want %d", got, allowedAfterUnregister)
				}
			})
		})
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
	authorizer := &routeReturningAuthorizer{route: testBoundRoute("ins_a", "usr_a", "ses_a", "")}
	p := &instanceProxy{
		o:       InstanceOptions{Authorizer: authorizer, CookieKey: key, PublicScheme: "https", Now: func() time.Time { return now }},
		cookies: cookieCodec{key: key},
	}
	session := testCookie(t, p.cookies, authorizer.route, 0, now)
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
			_, err := p.authorize(httptest.NewRecorder(), r, authorizer.route.InstanceID, Credentials{Session: session})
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

func TestRewriteStripsAllOpenGentHeadersAndInjectsExpectedGrant(t *testing.T) {
	p := &instanceProxy{o: InstanceOptions{PublicScheme: "https"}}
	cases := []struct {
		name       string
		route      Route
		wantGrant  string
		wantScopes string
	}{
		{
			name:       "owner",
			route:      Route{InstanceID: "ins_1", UserID: "usr_1"},
			wantGrant:  "owner",
			wantScopes: "",
		},
		{
			name: "break_glass",
			route: Route{
				InstanceID: "ins_1", UserID: "usr_2", Grant: true, GrantID: "bkg_1",
				SessionLabel:  "opengent-break-glass-bkg_1",
				AllowedScopes: []string{"env:read", "threads:read"},
			},
			wantGrant:  "opengent-break-glass-bkg_1",
			wantScopes: "env:read threads:read",
		},
		{
			name: "share",
			route: Route{
				InstanceID: "ins_1", UserID: "usr_3", Grant: true, GrantID: "bkg_2",
				SessionLabel:  "opengent-share-bkg_2",
				AllowedScopes: []string{"env:read", "files:read"},
			},
			wantGrant:  "opengent-share-bkg_2",
			wantScopes: "env:read files:read",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := httptest.NewRequest(http.MethodGet, "https://ins_1.env.example/api/state?og_ticket=secret", nil)
			in.Header.Set("X-OpenGent-Authorization", "Bearer spoof")
			in.Header.Set("X-OpenGent-Expected-Grant", "owner")
			in.Header.Set("X-OpenGent-Expected-Scopes", "admin:all")
			in.Header.Set("X-OpenGent-Custom", "spoof")
			in = in.WithContext(context.WithValue(in.Context(), routeKey{}, tc.route))
			out := in.Clone(in.Context())
			pr := &httputil.ProxyRequest{In: in, Out: out}
			p.rewrite(pr)
			if got := pr.Out.Header.Get(ExpectedGrantHeader); got != tc.wantGrant {
				t.Fatalf("ExpectedGrant = %q, want %q", got, tc.wantGrant)
			}
			if got := pr.Out.Header.Get(ExpectedScopesHeader); got != tc.wantScopes {
				t.Fatalf("ExpectedScopes = %q, want %q", got, tc.wantScopes)
			}
			if got := pr.Out.Header.Get("X-OpenGent-Custom"); got != "" {
				t.Fatalf("X-OpenGent-Custom leaked: %q", got)
			}
			if got := pr.Out.Header.Get(AuthorizationHeader); got != "" {
				t.Fatalf("AuthorizationHeader leaked: %q", got)
			}
		})
	}
}

type routeReturningAuthorizer struct {
	route       Route
	reauthCalls atomic.Int32
}

func (a *routeReturningAuthorizer) AuthorizeToken(context.Context, string, string, bool) (Route, error) {
	return a.route, nil
}

func (a *routeReturningAuthorizer) AuthorizeTicket(context.Context, string, string, bool) (Route, error) {
	return a.route, nil
}

func (a *routeReturningAuthorizer) AuthorizePreviewTicket(context.Context, string, string, int, bool) (Route, error) {
	return a.route, nil
}

func (a *routeReturningAuthorizer) AuthorizeSession(context.Context, string, string, string, bool) (Route, error) {
	return a.route, nil
}

func (a *routeReturningAuthorizer) ReauthorizeSession(context.Context, string, string, string) (Route, error) {
	a.reauthCalls.Add(1)
	return a.route, nil
}

func TestCookieGrantIDBindingRejectsMismatch(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	key := DeriveCookieKey([]byte("seed-0123456789abcdef0123456789ab"))
	cases := []struct {
		name         string
		cookieGrant  string
		routeGrantID string
		wantErr      bool
	}{
		{name: "matching_owner", cookieGrant: "", routeGrantID: "", wantErr: false},
		{name: "matching_grant", cookieGrant: "bkg_1", routeGrantID: "bkg_1", wantErr: false},
		{name: "owner_cookie_on_grant_route", cookieGrant: "", routeGrantID: "bkg_1", wantErr: true},
		{name: "grant_cookie_on_owner_route", cookieGrant: "bkg_1", routeGrantID: "", wantErr: true},
		{name: "old_grant_cookie_on_new_grant", cookieGrant: "bkg_1", routeGrantID: "bkg_2", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			authz := &routeReturningAuthorizer{route: testBoundRoute("ins_a", "usr_a", "ses_a", tc.routeGrantID)}
			p := &instanceProxy{
				o:       InstanceOptions{Authorizer: authz, CookieKey: key, PublicScheme: "https", Now: func() time.Time { return now }},
				cookies: cookieCodec{key: key},
			}
			bound := testBoundRoute(authz.route.InstanceID, authz.route.UserID, authz.route.SessionID, tc.cookieGrant)
			tok := testCookie(t, p.cookies, bound, 0, now)
			req := httptest.NewRequest(http.MethodGet, "https://ins_a.env.example/api/state", nil)
			_, err := p.authorize(httptest.NewRecorder(), req, authz.route.InstanceID, Credentials{Session: tok})
			if tc.wantErr {
				if err == nil || errs.From(err).Code != errs.CodeUnauthenticated {
					t.Fatalf("err = %v, want CodeUnauthenticated", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
		})
	}
}

func TestStreamMonitorCancelsOnGrantOrScopeChange(t *testing.T) {
	initial := testBoundRoute("ins_1", "usr_1", "ses_1", "bkg_1")
	initial.SessionLabel = "opengent-share-" + initial.GrantID
	changedID := initial
	changedID.GrantID = validCookieTestID(ids.BreakGlassGrant, "bkg_2")
	changedFlag := initial
	changedFlag.Grant = false
	changedScopes := initial
	changedScopes.AllowedScopes = []string{"orchestration:read", "filesystem:read"}
	cases := []struct {
		name string
		next Route
	}{
		{name: "grant_flag_flipped", next: changedFlag},
		{name: "grant_id_changed", next: changedID},
		{name: "scopes_changed", next: changedScopes},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				interval := 10 * time.Millisecond
				authz := &routeReturningAuthorizer{route: tc.next}
				p := NewInstanceProxy(InstanceOptions{
					Authorizer:                   authz,
					Logger:                       slog.New(slog.NewTextHandler(io.Discard, nil)),
					WebSocketReauthorizeInterval: interval,
				}).(*instanceProxy)
				ctx, cancel := context.WithCancelCause(t.Context())
				defer cancel(nil)
				unregister := p.monitor.register(ctx, cancel, initial)
				defer unregister()
				synctest.Wait()

				time.Sleep(interval)
				synctest.Wait()
				if ctx.Err() == nil {
					t.Fatal("stream context was not canceled after grant/scope change")
				}
				var revoked *streamRevokedError
				if !errors.As(context.Cause(ctx), &revoked) || errs.From(revoked.err).Code != errs.CodeUnauthenticated {
					t.Fatalf("cause = %v, want streamRevokedError(CodeUnauthenticated)", context.Cause(ctx))
				}
				unregister()
				synctest.Wait()
				callsAfter := authz.reauthCalls.Load()
				time.Sleep(3 * interval)
				synctest.Wait()
				if got := authz.reauthCalls.Load(); got != callsAfter {
					t.Fatalf("rechecks continued after cancellation/unregister: got %d, want %d", got, callsAfter)
				}
			})
		})
	}
}

func TestGatewayRecheckRequiresVerifiedGrantLabel(t *testing.T) {
	r := testBoundRoute("ins_1", "usr_1", "ses_1", "bkg_1")
	for _, label := range []string{"", "owner", "opengent-break-glass-" + r.GrantID, "opengent-share-" + r.GrantID} {
		r.SessionLabel = label
		err := recheckRoute(t.Context(), &routeReturningAuthorizer{route: r}, nil, r)
		if (err == nil) != (label == "opengent-share-"+r.GrantID) {
			t.Errorf("share route with label %q: %v", label, err)
		}
	}
}
