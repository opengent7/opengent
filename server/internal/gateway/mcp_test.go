package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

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
