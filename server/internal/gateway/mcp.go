package gateway

import (
	"context"
	"net/http"
	"path"
	"strings"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

// MCP 端点（M6 M，D-073）在实例域名上的路径。T3 的浏览器 OAuth 授权（/oauth/mcp/*）在平台模式下一律拒绝：
// 它依赖平台 Cookie 之外的浏览器会话，放行会绕过 D-038 的防线；MCP 客户端改用平台签发的断言兑换会话。
const (
	mcpPath         = "/mcp"
	mcpExchangePath = "/api/opengent/mcp-client-session"
	// apiTokenPrefix 是个人 API Token 的前缀（service.APITokenPrefix），只在 /mcp 上接受。
	apiTokenPrefix = "ogt_"
)

// MCPAuthorizer 是 MCP 端点需要的额外授权：个人 API Token 与租户策略。
type MCPAuthorizer interface {
	// AuthorizeAPIToken 以个人 API Token（write 范围）授权对实例的访问。
	AuthorizeAPIToken(ctx context.Context, token, instanceID string) (Route, error)
	// TenantAllowsMCP 报告租户安全策略是否开启了 MCP 端点。
	TenantAllowsMCP(ctx context.Context, tenantID string) (bool, error)
}

type mcpPathKind int

const (
	mcpNone mcpPathKind = iota
	// mcpEndpoint 是 /mcp：接受个人 API Token。
	mcpEndpoint
	// mcpExchange 是断言兑换端点：只接受登录会话的平台凭据。
	mcpExchange
	// mcpBlocked 是 T3 的 MCP 浏览器授权与发现端点：一律 404。
	mcpBlocked
)

// classifyMCPPath 按清理后的小写路径分类，避免 //mcp、/./mcp、/MCP 之类的写法绕过策略判断。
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
	}
	return mcpNone
}

// authorizeMCP 校验 MCP 路径的访问：所有者本人（受控访问与分享的持有人不行）、租户策略开启、不是 WebSocket 升级。
// /mcp 额外接受个人 API Token。所有拒绝都返回 404，与 T3 未注册该端点时一致。
func (p *instanceProxy) authorizeMCP(w http.ResponseWriter, r *http.Request, id string, c Credentials, kind mcpPathKind) (Route, error) {
	notFound := errs.NotFound("endpoint")
	if kind == mcpBlocked || p.o.MCP == nil || isUpgrade(r) {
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
