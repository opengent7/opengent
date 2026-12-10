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
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

const (
	CredentialProxyReady   = "ready"
	CredentialProxyPending = "pending"
)

// 与证书同存 tmpfs：容器生命周期内生成一次，Runtime Agent 重启后沿用以匹配 T3 已有环境。
const placeholderFile = "placeholder"

const PlaceholderPrefix = "og-ph-"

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

// 实例回环代理（/p/、/m/、/mcp/）：验占位凭据后以 mTLS 转发至 Gateway，仅流式转发不记录正文。
type modelProxy struct {
	a  *Agent
	mu sync.Mutex
	rp *httputil.ReverseProxy
	id *Identity
}

func (a *Agent) credentialProxyState() string {
	if a.cfg.CredentialEndpoint == "" || a.mdl == nil {
		return ""
	}
	if a.identity.Load() == nil {
		return CredentialProxyPending
	}
	return CredentialProxyReady
}

func (a *Agent) ModelBaseURL() string {
	if a.mdl == nil {
		return ""
	}
	return "http://" + a.mdl.Addr().String()
}

func (a *Agent) modelBaseURL() string { return a.ModelBaseURL() }

// Claude 自拼 /v1/messages；Codex/OpenAI SDK 拼 /responses 或 /chat/completions，故 OpenAI 路径带 /v1。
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

func hasUnsafeModelProxyPath(rawURLPath, rawEscaped string) bool {
	if strings.ContainsAny(rawURLPath, "\\\x00") || strings.ContainsAny(rawEscaped, "\\\x00") {
		return true
	}
	for _, seg := range strings.Split(rawURLPath, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	cleaned := path.Clean(rawURLPath)
	if !strings.HasPrefix(cleaned, "/p/") && !strings.HasPrefix(cleaned, "/m/") && !strings.HasPrefix(cleaned, "/mcp/") {
		return true
	}
	if rawEscaped != "" {
		lower := strings.ToLower(rawEscaped)
		if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") {
			return true
		}
		for _, seg := range strings.Split(lower, "/") {
			if seg == "." || seg == ".." || seg == "%2e" || seg == "%2e%2e" || seg == ".%2e" || seg == "%2e." {
				return true
			}
		}
	}
	return false
}

func (m *modelProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if (!strings.HasPrefix(r.URL.Path, "/p/") && !strings.HasPrefix(r.URL.Path, "/m/") && !strings.HasPrefix(r.URL.Path, "/mcp/")) ||
		hasUnsafeModelProxyPath(r.URL.Path, r.URL.RawPath) {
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
	if token == "" {
		token = strings.TrimSpace(r.Header.Get("X-Goog-Api-Key"))
	}
	if token == "" && r.URL != nil && r.URL.RawQuery != "" {
		token = queryParamValue(r.URL.RawQuery, "key")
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
			// ReverseProxy 在 Rewrite 前会剔除含分号参数，破坏 MCP SSE 签名查询串；仅在 /mcp/ 原样保留，/m/ 与 /p/ 剥离 key/api_key 占位凭据。
			if strings.HasPrefix(pr.In.URL.Path, "/mcp/") {
				pr.Out.URL.RawQuery = pr.In.URL.RawQuery
			} else {
				pr.Out.URL.RawQuery = stripPlaceholderQueryKeys(pr.In.URL.RawQuery)
			}
			pr.Out.URL.RawPath = pr.In.URL.RawPath
			// 占位凭据不离开实例；真实认证头由代换端点或远程 MCP Gateway 代理写入。
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Del("X-Api-Key")
			pr.Out.Header.Del("X-Goog-Api-Key")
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

func queryParamValue(rawQuery, name string) string {
	for _, part := range strings.FieldsFunc(rawQuery, func(c rune) bool { return c == '&' || c == ';' }) {
		k, v, hasEq := strings.Cut(part, "=")
		if !hasEq {
			continue
		}
		if uk, err := url.QueryUnescape(k); err == nil {
			k = uk
		}
		if strings.EqualFold(strings.TrimSpace(k), name) {
			if uv, err := url.QueryUnescape(v); err == nil {
				return strings.TrimSpace(uv)
			}
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func isPlaceholderQueryKey(rawKey string) bool {
	lowerRaw := strings.ToLower(strings.TrimSpace(rawKey))
	if lowerRaw == "key" || lowerRaw == "api_key" {
		return true
	}
	if unescaped, err := url.QueryUnescape(rawKey); err == nil {
		lowerUnescaped := strings.ToLower(strings.TrimSpace(unescaped))
		if lowerUnescaped == "key" || lowerUnescaped == "api_key" {
			return true
		}
	}
	return false
}

// stripPlaceholderQueryKeys removes `key` and `api_key` parameters (case-insensitive,
// raw or percent-encoded) while preserving original `&` and `;` separators byte-for-byte
// on all remaining query parameters (keeping `/p/` passthrough queries like `?q=a;b` intact).
func stripPlaceholderQueryKeys(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	type querySeg struct {
		sep  byte
		part string
	}
	var kept []querySeg
	removed := false
	i := 0
	var pendingSep byte
	for i <= len(rawQuery) {
		start := i
		for i < len(rawQuery) && rawQuery[i] != '&' && rawQuery[i] != ';' {
			i++
		}
		part := rawQuery[start:i]
		var nextSep byte
		if i < len(rawQuery) {
			nextSep = rawQuery[i]
		}
		i++
		if part != "" {
			rawKey, _, _ := strings.Cut(part, "=")
			if isPlaceholderQueryKey(rawKey) {
				removed = true
			} else {
				kept = append(kept, querySeg{sep: pendingSep, part: part})
			}
		}
		pendingSep = nextSep
		if start == len(rawQuery) {
			break
		}
	}
	if !removed {
		return rawQuery
	}
	var b strings.Builder
	b.Grow(len(rawQuery))
	for idx, seg := range kept {
		if idx > 0 {
			sep := seg.sep
			if sep == 0 {
				sep = '&'
			}
			b.WriteByte(sep)
		}
		b.WriteString(seg.part)
	}
	return b.String()
}

// 回环加进大写 NO_PROXY 防截走本地模型端点（og-init 仅接大写，Node.js/Rust 均读取）。
func noProxyLoopback(env map[string]string) {
	parts := []string{"127.0.0.1", "localhost"}
	if v := env["NO_PROXY"]; v != "" {
		parts = append([]string{v}, parts...)
	}
	env["NO_PROXY"] = strings.Join(parts, ",")
}

// 匹配 Node.js v26 NO_PROXY 语义：不把 CIDR（127.0.0.0/8）或前缀（127.0.0.10）当作 127.0.0.1。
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

// 管理员已设代理优先；设 NODE_USE_ENV_PROXY=1 使 Node.js fetch（下载 headless chrome）走代理。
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
