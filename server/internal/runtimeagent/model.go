package runtimeagent

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

// 模型凭据代换的就绪状态（GET /v1/status 的 credential_proxy；D-057）：平台没有配置代换端点时为空，控制面直接注入 Key。
const (
	// CredentialProxyReady 表示实例证书与本地凭据代换入口都已就绪。
	CredentialProxyReady = "ready"
	// CredentialProxyPending 表示凭据代换仍在等待实例证书或本地入口。
	CredentialProxyPending = "pending"
)

// placeholderFile 保存占位凭据（与实例证书同目录）：每次容器启动生成一次，Runtime Agent 重启后沿用（T3 进程环境中的占位
// 值不变）。
const placeholderFile = "placeholder"

// PlaceholderPrefix 是占位凭据的前缀：实例内的 Agent 只拿到它，真实 Key 只在 Gateway 的代换端点中使用。
const PlaceholderPrefix = "og-ph-"

// Placeholder 返回本实例的占位凭据（不存在时生成）。占位值只在本实例的回环端点有效，泄露到实例之外没有用处。
func (i *Identity) Placeholder() (string, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	path := filepath.Join(i.dir, placeholderFile)
	if b, err := os.ReadFile(path); err == nil && strings.HasPrefix(string(b), PlaceholderPrefix) { //nolint:gosec // 固定的本机目录
		return string(b), nil
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	v := PlaceholderPrefix + hex.EncodeToString(buf)
	if err := writeFileAtomic(path, []byte(v), 0o600); err != nil {
		return "", err
	}
	return v, nil
}

// modelProxy 是实例回环地址上的模型端点（D-057，M2 V3）：Agent 的 Base URL 指向 http://<回环>/p/<供应商>，Key 为占位值；
// 校验占位值后以实例证书把请求转给 Gateway 的凭据代换端点（节点型目标经出站代理）。正文只流式转发，不记录。
// 模型网关路径 `/m/{protocol}/…`（M6 L，D-077）同样转发，是否开启由 Gateway 的 model_gateway.enabled 决定（关闭时 404）。
type modelProxy struct {
	a  *Agent
	mu sync.Mutex
	// rp 按实例证书懒创建（证书兑换完成之前没有）。
	rp *httputil.ReverseProxy
	id *Identity
}

// credentialProxyState 返回代换的就绪状态。
func (a *Agent) credentialProxyState() string {
	if a.cfg.CredentialEndpoint == "" || a.mdl == nil {
		return ""
	}
	if a.identity.Load() == nil {
		return CredentialProxyPending
	}
	return CredentialProxyReady
}

// ModelBaseURL 返回本地模型与远程 MCP 代理回环端点的地址（未监听时为空）。
func (a *Agent) ModelBaseURL() string {
	if a.mdl == nil {
		return ""
	}
	return "http://" + a.mdl.Addr().String()
}

// modelBaseURL 是本地模型端点的地址。
func (a *Agent) modelBaseURL() string { return a.ModelBaseURL() }

// gatewayPath 是模型网关条目在本地端点上的基础路径：Claude Code 自己在地址后接 /v1/messages；Codex（wire_api=responses）与
// OpenAI SDK（Qwen Code）在地址后接 /responses、/chat/completions，所以 OpenAI 协议的地址带 /v1。
func gatewayPath(protocol string) (string, bool) {
	switch protocol {
	case adapter.GatewayAnthropic:
		return "/m/anthropic", true
	case adapter.GatewayResponses:
		return "/m/responses/v1", true
	case adapter.GatewayChat:
		return "/m/chat/v1", true
	}
	return "", false
}

// substituteProviders 把代换方式的供应商（`/p/{供应商}`）与模型网关条目（`/m/{protocol}`，M6 L）改为指向本地端点、Key 为
// 占位值；代换未就绪时返回错误（控制面稍后重试）。
func (a *Agent) substituteProviders(providers []adapter.ModelProvider) ([]adapter.ModelProvider, bool, error) {
	out := make([]adapter.ModelProvider, len(providers))
	used := false
	for i, p := range providers {
		if p.Managed() {
			if a.credentialProxyState() != CredentialProxyReady {
				return nil, false, errors.New("model credential substitution is not ready")
			}
			ph, err := a.identity.Load().Placeholder()
			if err != nil {
				return nil, false, fmt.Errorf("placeholder credential: %w", err)
			}
			if p.Gateway != "" {
				path, ok := gatewayPath(p.Gateway)
				if !ok || p.Substitute || p.Type != adapter.GatewayType(p.Gateway) {
					return nil, false, fmt.Errorf("invalid model gateway entry %q", p.Gateway)
				}
				p.BaseURL, p.APIKey, used = a.modelBaseURL()+path, ph, true
				out[i] = p
				continue
			}
			if p.ID == "" || strings.ContainsAny(p.ID, "/?#") {
				return nil, false, fmt.Errorf("invalid model provider id %q", p.ID)
			}
			p.BaseURL, p.APIKey, used = a.modelBaseURL()+"/p/"+p.ID, ph, true
		}
		out[i] = p
	}
	return out, used, nil
}

// substituteMCPCapabilities 把经 Gateway 代理的远程 MCP Server（GatewayProxy=true，D-126）改为指向本地回环端点
// `http://<回环>/mcp/{mcp_id}` 并写入占位凭据头；实例证书与本地端点未就绪时返回错误（控制面稍后重试）。
// 仅改写 GatewayProxy=true 的远程条目；stdio 与 direct 远程条目原样保留，实现无缝共存。
func (a *Agent) substituteMCPCapabilities(caps *Capabilities) (*Capabilities, bool, error) {
	if caps == nil {
		return nil, false, nil
	}
	if !hasGatewayProxyMCP(caps) {
		return caps, false, nil
	}
	if a.credentialProxyState() != CredentialProxyReady {
		return nil, false, errors.New("mcp gateway proxy is not ready")
	}
	ph, err := a.identity.Load().Placeholder()
	if err != nil {
		return nil, false, fmt.Errorf("placeholder credential: %w", err)
	}
	cloned := *caps
	cloned.MCP = append([]MCPPayload(nil), caps.MCP...)
	used := false
	for i := range cloned.MCP {
		m := &cloned.MCP[i]
		if m.Kind != "remote" || !m.GatewayProxy {
			continue
		}
		if m.ID == "" || strings.ContainsAny(m.ID, "/?#") {
			return nil, false, fmt.Errorf("invalid mcp server id %q", m.ID)
		}
		m.URL = a.modelBaseURL() + "/mcp/" + m.ID
		m.Headers = []MCPValue{{Name: "Authorization", Value: "Bearer " + ph, Secret: true}}
		used = true
	}
	return &cloned, used, nil
}

// ServeHTTP 验证占位凭据并经实例 mTLS 连接转发模型与远程 MCP 代理请求，不读取正文。
func (m *modelProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, "/p/") && !strings.HasPrefix(r.URL.Path, "/m/") && !strings.HasPrefix(r.URL.Path, "/mcp/") {
		http.NotFound(w, r)
		return
	}
	id := m.a.identity.Load()
	if id == nil {
		http.Error(w, "model credential substitution is not ready", http.StatusServiceUnavailable)
		return
	}
	ph, err := id.Placeholder()
	if err != nil {
		http.Error(w, "model credential substitution is not ready", http.StatusServiceUnavailable)
		return
	}
	token := r.Header.Get("X-Api-Key")
	if auth := r.Header.Get("Authorization"); len(auth) >= len("Bearer ") && strings.EqualFold(auth[:len("Bearer ")], "Bearer ") {
		token = auth[len("Bearer "):]
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(ph)) != 1 {
		http.Error(w, "invalid credential", http.StatusUnauthorized)
		return
	}
	rp, err := m.proxy(id)
	if err != nil {
		m.a.cfg.Logger.Error("model endpoint", "error", err)
		http.Error(w, "model credential substitution is not ready", http.StatusServiceUnavailable)
		return
	}
	rp.ServeHTTP(w, r)
}

func (m *modelProxy) proxy(id *Identity) (*httputil.ReverseProxy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rp != nil && m.id == id {
		return m.rp, nil
	}
	client, err := id.CredentialClient(m.a.cfg.CredentialServerName, m.a.cfg.EgressProxy)
	if err != nil {
		return nil, err
	}
	endpoint := m.a.cfg.CredentialEndpoint
	logger := m.a.cfg.Logger
	m.rp = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host = "https", endpoint
			pr.Out.Host = endpoint
			// ReverseProxy.ServeHTTP 在 Rewrite 前会用 cleanQueryParams 剔除含分号的查询参数，破坏 Gateway 已签名的
			// 远程 MCP SSE endpoint 查询串；原样恢复 pr.In.URL 的 RawQuery 与 RawPath（D-126）。
			pr.Out.URL.RawQuery = pr.In.URL.RawQuery
			pr.Out.URL.RawPath = pr.In.URL.RawPath
			// 占位凭据不离开实例；真实认证头由代换端点或远程 MCP Gateway 代理写入。
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Del("X-Api-Key")
			pr.Out.Header.Del("Api-Key")
			pr.Out.Header.Del("Proxy-Authorization")
		},
		FlushInterval: -1,
		Transport:     client.Transport,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			logger.Warn("credential endpoint unreachable", "error", err)
			w.WriteHeader(http.StatusBadGateway)
		},
		ErrorLog: slog.NewLogLogger(logger.Handler(), slog.LevelDebug),
	}
	m.id = id
	return m.rp, nil
}

// noProxyLoopback 把回环地址加入 NO_PROXY：Agent 自行设置的代理环境变量不能截走本地模型端点的请求。只写大写形式：
// og-init 只接受大写的变量名，Node.js 与 Rust 的 HTTP 客户端都读取它。
func noProxyLoopback(env map[string]string) {
	parts := []string{"127.0.0.1", "localhost"}
	if v := env["NO_PROXY"]; v != "" {
		parts = append([]string{v}, parts...)
	}
	env["NO_PROXY"] = strings.Join(parts, ",")
}

// hasNoProxyEntry 判断逗号分隔的 NO_PROXY 值中是否包含指定主机（精确条目或通配 "*"），
// 与沙箱内 Node.js（v26）实际支持的 NO_PROXY 语法保持一致：不把 CIDR（如 127.0.0.0/8）或子串（如 127.0.0.10）视为匹配 127.0.0.1。
func hasNoProxyEntry(raw, host string) bool {
	for _, entry := range strings.Split(raw, ",") {
		e := strings.TrimSpace(entry)
		if e == "" {
			continue
		}
		if e == "*" || strings.EqualFold(e, host) {
			return true
		}
	}
	return false
}

// agentProxyEnv 让 Agent 进程经 proxy 出站：管理员在环境变量中已设置的代理优先。Node.js 的 fetch 只在
// NODE_USE_ENV_PROXY=1 时读取代理变量（T3 首次打开浏览器标签页时下载 chrome-headless-shell 用的就是它）。
func agentProxyEnv(env map[string]string, proxy string) {
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY"} {
		if env[k] == "" {
			env[k] = proxy
		}
	}
	if env["NODE_USE_ENV_PROXY"] == "" {
		env["NODE_USE_ENV_PROXY"] = "1"
	}
}
