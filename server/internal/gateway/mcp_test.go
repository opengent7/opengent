package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func TestClassifyMCPPath(t *testing.T) {
	for _, tt := range []struct {
		path string
		want mcpPathKind
	}{
		{"/mcp", mcpEndpoint},
		{"/mcp/", mcpEndpoint},
		{"//mcp", mcpEndpoint},
		{"/./mcp", mcpEndpoint},
		{"/MCP", mcpEndpoint},
		{"/x/../mcp", mcpEndpoint},
		{"/mcpx", mcpNone},
		{"/api/opengent/mcp-client-session", mcpExchange},
		{"/api/opengent/mcp-client-session/", mcpExchange},
		{"/api/opengent/drain", mcpBlocked},
		{"/api/opengent/pairing", mcpBlocked},
		{"/api/opengent/sessions/revoke", mcpBlocked},
		{"/API/OpenGent/Pairing", mcpBlocked},
		{"/oauth/mcp/authorize", mcpBlocked},
		{"/oauth/mcp", mcpBlocked},
		{"/OAuth/MCP/register", mcpBlocked},
		{"/.well-known/oauth-protected-resource/mcp", mcpBlocked},
		{"/oauth/token", mcpNone},
		{"/.well-known/oauth-protected-resource", mcpNone},
		{"/api/rpc", mcpNone},
		{"/files/hello%20world.txt", mcpNone},
		{"/mcp/v1%20test", mcpEndpoint},
		{"/%6fauth/mcp/%ZZ", mcpBlocked},
		{"/%256fauth/mcp/%25ZZ", mcpBlocked},
		{"/%61pi/opengent/secret/%ZZ", mcpBlocked},
		{"/%2561pi/opengent/secret/%25ZZ", mcpBlocked},
		{"/mcp/%ZZ", mcpBlocked},
		{"/api/opengent/mcp-client-session/%ZZ", mcpBlocked},
		{"/%", mcpBlocked},
		{"/files/100%.txt", mcpBlocked},
		{"/a/b/%2", mcpBlocked},
		{"/%252525256fauth/mcp", mcpBlocked},
	} {
		if got := classifyMCPPath(tt.path); got != tt.want {
			t.Errorf("classifyMCPPath(%q) = %v, want %v", tt.path, got, tt.want)
		}
	}
}

type fakeMCPAuthorizer struct {
	allowed bool
	routes  map[string]Route
}

func (f fakeMCPAuthorizer) AuthorizeAPIToken(_ context.Context, token, _ string) (Route, error) {
	if r, ok := f.routes[token]; ok {
		return r, nil
	}
	return Route{}, errs.New(errs.CodeUnauthenticated, "invalid API token")
}

func (f fakeMCPAuthorizer) TenantAllowsMCP(context.Context, string) (bool, error) {
	return f.allowed, nil
}

type tokenAuthorizer struct {
	*reauthOnlyAuthorizer
	routes map[string]Route
}

func (a tokenAuthorizer) AuthorizeToken(_ context.Context, token, _ string, _ bool) (Route, error) {
	if r, ok := a.routes[token]; ok {
		return r, nil
	}
	return Route{}, errs.New(errs.CodeUnauthenticated, "invalid access token")
}

func TestAuthorizeMCP(t *testing.T) {
	owner := Route{InstanceID: "ins_a", TenantID: "tnt_a", UserID: "usr_a", SessionID: "ses_a"}
	grant := Route{InstanceID: "ins_a", TenantID: "tnt_a", UserID: "usr_b", Grant: true}
	sessions := tokenAuthorizer{reauthOnlyAuthorizer: &reauthOnlyAuthorizer{}, routes: map[string]Route{"owner-jwt": owner, "grant-jwt": grant}}
	tokens := map[string]Route{"ogt_owner": {InstanceID: "ins_a", TenantID: "tnt_a", UserID: "usr_a"}, "ogt_grant": grant}
	for _, tt := range []struct {
		name    string
		path    string
		token   string
		allowed bool
		upgrade bool
		noMCP   bool
		want    errs.Code
	}{
		{"owner session on /mcp", "/mcp", "owner-jwt", true, false, false, ""},
		{"owner API token on /mcp", "/mcp", "ogt_owner", true, false, false, ""},
		{"owner session exchanges an assertion", "/api/opengent/mcp-client-session", "owner-jwt", true, false, false, ""},
		{"API token cannot exchange", "/api/opengent/mcp-client-session", "ogt_owner", true, false, false, errs.CodeUnauthenticated},
		{"policy off", "/mcp", "owner-jwt", false, false, false, errs.CodeNotFound},
		{"policy off for API tokens", "/mcp", "ogt_owner", false, false, false, errs.CodeNotFound},
		{"break-glass or share holder", "/mcp", "grant-jwt", true, false, false, errs.CodeNotFound},
		{"grant via API token", "/mcp", "ogt_grant", true, false, false, errs.CodeNotFound},
		{"browser OAuth is blocked", "/oauth/mcp/authorize", "owner-jwt", true, false, false, errs.CodeNotFound},
		{"OAuth discovery is blocked", "/.well-known/oauth-protected-resource/mcp", "owner-jwt", true, false, false, errs.CodeNotFound},
		{"websocket upgrade", "/mcp", "owner-jwt", true, true, false, errs.CodeNotFound},
		{"not configured", "/mcp", "owner-jwt", true, false, true, errs.CodeNotFound},
		{"bad API token", "/mcp", "ogt_nope", true, false, false, errs.CodeUnauthenticated},
	} {
		t.Run(tt.name, func(t *testing.T) {
			o := InstanceOptions{Authorizer: sessions, PublicScheme: "https"}
			if !tt.noMCP {
				o.MCP = fakeMCPAuthorizer{allowed: tt.allowed, routes: tokens}
			}
			p := &instanceProxy{o: o}
			r := httptest.NewRequest(http.MethodPost, "https://ins_a.env.example"+tt.path, nil)
			if tt.upgrade {
				r.Header.Set("Upgrade", "websocket")
			}
			_, err := p.authorizeMCP(httptest.NewRecorder(), r, "ins_a", Credentials{AccessToken: tt.token}, classifyMCPPath(tt.path))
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

func TestManagedProjectionIsInternal(t *testing.T) {
	host := ids.New(ids.Instance) + ".env.example"
	proxy := NewInstanceProxy(InstanceOptions{EnvDomain: "env.example", Authorizer: &stubRouteAuthorizer{}, MCP: fakeMCPAuthorizer{allowed: true}})
	for _, alias := range []string{
		"/api/opengent/managed-projection", "/API/OpenGent/MANAGED-PROJECTION/", "/api//opengent/./managed-projection",
		"/x/../api/%6fpengent/managed-projection", "/api%2Fopengent%2Fmanaged-projection", "/api%5Copengent%5Cmanaged-projection",
		"/api%252Fopengent%252Fmanaged-projection", "/api%09/opengent/managed-projection",
		"/%256fauth/mcp/%25ZZ", "/%2561pi/opengent/secret/%25ZZ",
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			r := httptest.NewRequest(method, "https://"+host+alias, nil)
			rec := httptest.NewRecorder()
			proxy.ServeHTTP(rec, r)
			if rec.Code != http.StatusNotFound {
				t.Errorf("%s %s = %d", method, alias, rec.Code)
			}
		}
	}
}

type countingMCPAuthorizer struct {
	allowed     bool
	policyErr   error
	policyCalls atomic.Int32
	routes      map[string]Route
}

func (c *countingMCPAuthorizer) AuthorizeAPIToken(_ context.Context, token, _ string) (Route, error) {
	if r, ok := c.routes[token]; ok {
		return r, nil
	}
	return Route{}, errs.New(errs.CodeUnauthenticated, "invalid API token")
}

func (c *countingMCPAuthorizer) TenantAllowsMCP(context.Context, string) (bool, error) {
	c.policyCalls.Add(1)
	if c.policyErr != nil {
		return false, c.policyErr
	}
	return c.allowed, nil
}

type sessionAndTokenAuthorizer struct {
	*reauthOnlyAuthorizer
	tokenRoutes   map[string]Route
	sessionRoute  Route
	lastSessionIn context.Context
}

func (a *sessionAndTokenAuthorizer) AuthorizeToken(_ context.Context, token, _ string, _ bool) (Route, error) {
	if r, ok := a.tokenRoutes[token]; ok {
		return r, nil
	}
	return Route{}, errs.New(errs.CodeUnauthenticated, "invalid access token")
}

func (a *sessionAndTokenAuthorizer) AuthorizeSession(ctx context.Context, _, _, _ string, _ bool) (Route, error) {
	a.lastSessionIn = ctx
	return a.sessionRoute, nil
}

func TestAuthorizeMCPPolicyDedupAndFailClosed(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	cookieKey := DeriveCookieKey([]byte("mcp-dedup-test-seed-32-bytes-000"))
	instID := ids.New(ids.Instance)
	tenantID := ids.New(ids.Tenant)
	userID := ids.New(ids.User)
	sessionID := ids.New(ids.Session)

	baseOwner := Route{
		InstanceID:    instID,
		TenantID:      tenantID,
		UserID:        userID,
		SessionID:     sessionID,
		AccessKind:    "owner",
		AllowedScopes: []string{"orchestration:read"},
		Version:       domain.ParseClientVersionEvidence("2.0.0"),
		Run:           RunGeneration{OperationID: "op_1", RuntimeID: "rtv_1", MutationSeq: 1, PolicyGeneration: 1},
	}
	checkedOwner := baseOwner
	checkedOwner.MCPPolicyChecked = true

	checkedAPIToken := Route{
		InstanceID:       instID,
		TenantID:         tenantID,
		UserID:           userID,
		AccessKind:       "owner",
		APITokenID:       "tok_1",
		APITokenScopes:   []string{"write"},
		MCPPolicyChecked: true,
	}
	uncheckedAPIToken := checkedAPIToken
	uncheckedAPIToken.MCPPolicyChecked = false

	claims, err := claimsForRoute(checkedOwner, 0, now.Add(SessionTTL))
	if err != nil {
		t.Fatalf("claimsForRoute: %v", err)
	}
	if claims.binding().MCPPolicyChecked {
		t.Fatal("sessionClaims.binding() must never carry MCPPolicyChecked=true")
	}
	cookieVal, err := (cookieCodec{key: cookieKey}).encode(claims)
	if err != nil {
		t.Fatalf("encode cookie: %v", err)
	}

	boundCtx := WithBinding(context.Background(), checkedOwner)
	if bound := RequestAccess(boundCtx).Binding; bound == nil || bound.MCPPolicyChecked {
		t.Fatalf("WithBinding must strip MCPPolicyChecked, got %+v", bound)
	}

	dbErr := errors.New("policy db unavailable")

	tests := []struct {
		name            string
		method          string
		path            string
		creds           Credentials
		tokenRoute      Route
		sessionRoute    Route
		apiTokenRoute   Route
		mcpAllowed      bool
		mcpErr          error
		wantCode        errs.Code
		wantErr         error
		wantPolicyCalls int32
	}{
		{
			name:            "MCPPolicyChecked=true skips duplicate TenantAllowsMCP on /mcp with API token",
			method:          http.MethodPost,
			path:            "/mcp",
			creds:           Credentials{AccessToken: "ogt_owner"},
			apiTokenRoute:   checkedAPIToken,
			mcpAllowed:      false,
			wantPolicyCalls: 0,
		},
		{
			name:            "MCPPolicyChecked=true skips duplicate TenantAllowsMCP on /mcp with JWT",
			method:          http.MethodPost,
			path:            "/mcp",
			creds:           Credentials{AccessToken: "owner-jwt"},
			tokenRoute:      checkedOwner,
			mcpAllowed:      false,
			wantPolicyCalls: 0,
		},
		{
			name:            "MCPPolicyChecked=true skips duplicate TenantAllowsMCP on /mcp with og_gw cookie",
			method:          http.MethodGet,
			path:            "/mcp",
			creds:           Credentials{Session: cookieVal},
			sessionRoute:    checkedOwner,
			mcpAllowed:      false,
			wantPolicyCalls: 0,
		},
		{
			name:            "MCPPolicyChecked=true skips duplicate TenantAllowsMCP on /api/opengent/mcp-client-session with JWT",
			method:          http.MethodPost,
			path:            "/api/opengent/mcp-client-session",
			creds:           Credentials{AccessToken: "owner-jwt"},
			tokenRoute:      checkedOwner,
			mcpAllowed:      false,
			wantPolicyCalls: 0,
		},
		{
			name:            "MCPPolicyChecked=true skips duplicate TenantAllowsMCP on /api/opengent/mcp-client-session with og_gw cookie",
			method:          http.MethodGet,
			path:            "/api/opengent/mcp-client-session",
			creds:           Credentials{Session: cookieVal},
			sessionRoute:    checkedOwner,
			mcpAllowed:      false,
			wantPolicyCalls: 0,
		},
		{
			name:            "MCPPolicyChecked=false fail-closed calls TenantAllowsMCP and allows when true (API token)",
			method:          http.MethodPost,
			path:            "/mcp",
			creds:           Credentials{AccessToken: "ogt_owner"},
			apiTokenRoute:   uncheckedAPIToken,
			mcpAllowed:      true,
			wantPolicyCalls: 1,
		},
		{
			name:            "MCPPolicyChecked=false fail-closed calls TenantAllowsMCP and rejects when false (API token)",
			method:          http.MethodPost,
			path:            "/mcp",
			creds:           Credentials{AccessToken: "ogt_owner"},
			apiTokenRoute:   uncheckedAPIToken,
			mcpAllowed:      false,
			wantCode:        errs.CodeNotFound,
			wantPolicyCalls: 1,
		},
		{
			name:            "MCPPolicyChecked=false fail-closed propagates TenantAllowsMCP error (API token)",
			method:          http.MethodPost,
			path:            "/mcp",
			creds:           Credentials{AccessToken: "ogt_owner"},
			apiTokenRoute:   uncheckedAPIToken,
			mcpErr:          dbErr,
			wantErr:         dbErr,
			wantPolicyCalls: 1,
		},
		{
			name:            "MCPPolicyChecked=false fail-closed calls TenantAllowsMCP on /api/opengent/mcp-client-session and rejects when false",
			method:          http.MethodPost,
			path:            "/api/opengent/mcp-client-session",
			creds:           Credentials{AccessToken: "owner-jwt"},
			tokenRoute:      baseOwner,
			mcpAllowed:      false,
			wantCode:        errs.CodeNotFound,
			wantPolicyCalls: 1,
		},
		{
			name:            "MCPPolicyChecked=false fail-closed calls TenantAllowsMCP on /mcp cookie and rejects when false",
			method:          http.MethodGet,
			path:            "/mcp",
			creds:           Credentials{Session: cookieVal},
			sessionRoute:    baseOwner,
			mcpAllowed:      false,
			wantCode:        errs.CodeNotFound,
			wantPolicyCalls: 1,
		},
		{
			name:            "MCPPolicyChecked=false fail-closed propagates error on /api/opengent/mcp-client-session",
			method:          http.MethodPost,
			path:            "/api/opengent/mcp-client-session",
			creds:           Credentials{AccessToken: "owner-jwt"},
			tokenRoute:      baseOwner,
			mcpErr:          dbErr,
			wantErr:         dbErr,
			wantPolicyCalls: 1,
		},
		{
			name:   "break-glass/share grant is still rejected even if MCPPolicyChecked=true",
			method: http.MethodPost,
			path:   "/mcp",
			creds:  Credentials{AccessToken: "grant-jwt"},
			tokenRoute: Route{
				InstanceID:       instID,
				TenantID:         tenantID,
				UserID:           ids.New(ids.User),
				Grant:            true,
				GrantID:          ids.New(ids.BreakGlassGrant),
				MCPPolicyChecked: true,
			},
			mcpAllowed:      true,
			wantCode:        errs.CodeNotFound,
			wantPolicyCalls: 0,
		},
		{
			name:   "grant via API token is still rejected even if MCPPolicyChecked=true",
			method: http.MethodPost,
			path:   "/mcp",
			creds:  Credentials{AccessToken: "ogt_grant"},
			apiTokenRoute: Route{
				InstanceID:       instID,
				TenantID:         tenantID,
				UserID:           ids.New(ids.User),
				Grant:            true,
				GrantID:          ids.New(ids.BreakGlassGrant),
				MCPPolicyChecked: true,
			},
			mcpAllowed:      true,
			wantCode:        errs.CodeNotFound,
			wantPolicyCalls: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mcpAuth := &countingMCPAuthorizer{
				allowed:   tc.mcpAllowed,
				policyErr: tc.mcpErr,
				routes: map[string]Route{
					"ogt_owner": tc.apiTokenRoute,
					"ogt_grant": tc.apiTokenRoute,
				},
			}
			authz := &sessionAndTokenAuthorizer{
				reauthOnlyAuthorizer: &reauthOnlyAuthorizer{},
				tokenRoutes: map[string]Route{
					"owner-jwt": tc.tokenRoute,
					"grant-jwt": tc.tokenRoute,
				},
				sessionRoute: tc.sessionRoute,
			}
			p := &instanceProxy{
				o: InstanceOptions{
					Authorizer:   authz,
					MCP:          mcpAuth,
					PublicScheme: "https",
					CookieKey:    cookieKey,
					Now:          func() time.Time { return now },
				},
				cookies: cookieCodec{key: cookieKey},
			}
			r := httptest.NewRequest(tc.method, "https://"+instID+".env.example"+tc.path, nil)
			r = accessRequest(r, 0)
			_, err := p.authorizeMCP(httptest.NewRecorder(), r, instID, tc.creds, classifyMCPPath(tc.path))
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
			} else if tc.wantCode != "" {
				if err == nil || errs.From(err).Code != tc.wantCode {
					t.Fatalf("err = %v, want code %q", err, tc.wantCode)
				}
			} else if err != nil {
				t.Fatalf("unexpected err = %v", err)
			}
			if got := mcpAuth.policyCalls.Load(); got != tc.wantPolicyCalls {
				t.Fatalf("TenantAllowsMCP calls = %d, want %d", got, tc.wantPolicyCalls)
			}
			if tc.creds.Session != "" && authz.lastSessionIn != nil {
				reqAccess := RequestAccess(authz.lastSessionIn)
				if !reqAccess.MCP {
					t.Fatal("cookie AuthorizeSession must preserve AccessRequest.MCP=true")
				}
				if reqAccess.Binding == nil || reqAccess.Binding.MCPPolicyChecked {
					t.Fatalf("cookie binding passed to AuthorizeSession must never carry MCPPolicyChecked=true, got %+v", reqAccess.Binding)
				}
			}
		})
	}
}
