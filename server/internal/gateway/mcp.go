package gateway

import (
	"context"
	"net/http"
	"path"
	"strings"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

// 平台模式禁用 T3 浏览器 OAuth（/oauth/mcp/*），防止绕过平台 Cookie 防线。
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

// 先清理并转小写，防止 //mcp、/./mcp、/MCP 绕过策略拦截。
func classifyMCPPath(p string) mcpPathKind {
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

// 仅所有者且非 WS 升级可访问 MCP，所有拒绝统一 404（与 T3 未注册端点一致）。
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
	allowed, err := p.o.MCP.TenantAllowsMCP(r.Context(), route.TenantID)
	if err != nil {
		return Route{}, err
	}
	if !allowed {
		return Route{}, notFound
	}
	return route, nil
}
