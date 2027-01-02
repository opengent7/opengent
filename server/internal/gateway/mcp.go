package gateway

import (
	"context"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

const (
	mcpPath         = "/mcp"
	mcpExchangePath = "/api/opengent/mcp-client-session"
	apiTokenPrefix  = "ogt_"
)

type MCPAuthorizer interface {
	AuthorizeAPIToken(ctx context.Context, token, instanceID string) (Route, error)
	TenantAllowsMCP(ctx context.Context, tenantID string) (bool, error)
}

type mcpPathKind int

const (
	mcpNone mcpPathKind = iota
	mcpEndpoint
	mcpExchange
	mcpBlocked
)

var runtimePathAliases = strings.NewReplacer("\\", "/", "\t", "", "\r", "", "\n", "")

func classifyMCPPath(p string) mcpPathKind {
	kind := classifyRuntimePath(p)
	if kind == mcpBlocked {
		return kind
	}
	alias := runtimePathAliases.Replace(p)
	for depth := 0; depth < 4; depth++ {
		if classifyRuntimePath(alias) != kind {
			return mcpBlocked
		}
		if !strings.Contains(alias, "%") {
			return kind
		}
		decoded, err := url.PathUnescape(alias)
		if err != nil {
			return mcpBlocked
		}
		alias = runtimePathAliases.Replace(decoded)
	}
	return mcpBlocked
}

func classifyRuntimePath(p string) mcpPathKind {
	clean := strings.ToLower(path.Clean("/" + p))
	under := func(prefix string) bool { return clean == prefix || strings.HasPrefix(clean, prefix+"/") }
	switch {
	case under("/oauth/mcp"), under("/.well-known/oauth-protected-resource/mcp"):
		return mcpBlocked
	case under(mcpPath):
		return mcpEndpoint
	case clean == mcpExchangePath:
		return mcpExchange
	case under("/api/opengent"):
		return mcpBlocked
	}
	return mcpNone
}

func (p *instanceProxy) authorizeMCP(w http.ResponseWriter, r *http.Request, id string, c Credentials, kind mcpPathKind) (Route, error) {
	notFound := errs.NotFound("endpoint")
	if kind == mcpBlocked || p.o.MCP == nil || hasUpgradeRequest(r) || hasUpgradeHeader(r) {
		return Route{}, notFound
	}
	var (
		route Route
		err   error
	)
	if kind == mcpEndpoint && strings.HasPrefix(c.AccessToken, apiTokenPrefix) {
		route, err = p.o.MCP.AuthorizeAPIToken(r.Context(), c.AccessToken, id)
	} else {
		route, err = p.authorize(w, r, id, c)
	}
	if err != nil {
		return Route{}, err
	}
	if route.Grant {
		return Route{}, notFound
	}
	if !route.MCPPolicyChecked {
		allowed, err := p.o.MCP.TenantAllowsMCP(r.Context(), route.TenantID)
		if err != nil {
			return Route{}, err
		}
		if !allowed {
			return Route{}, notFound
		}
	}
	return route, nil
}
