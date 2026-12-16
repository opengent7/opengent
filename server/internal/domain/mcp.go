package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	egress "github.com/opengent7/opengent/server/internal/egress/policy"
)

type MCPValue struct {
	Name     string `json:"name"`
	SecretID string `json:"secret_id,omitempty"`
	Value    string `json:"value,omitempty"`
	Prefix   string `json:"prefix,omitempty"`
}

type MCPInstall struct {
	Type    string `json:"type"`
	Package string `json:"package"`
	Version string `json:"version"`
}

type MCPStdio struct {
	Command string      `json:"command"`
	Args    []string    `json:"args,omitempty"`
	Env     []MCPValue  `json:"env,omitempty"`
	Install *MCPInstall `json:"install,omitempty"`
}

const (
	MCPDeliveryDirect  = "direct"
	MCPDeliveryGateway = "gateway"
)

const (
	MCPProxyStatusOK            = "ok"
	MCPProxyStatusDenied        = "denied"
	MCPProxyStatusUpstreamError = "upstream_error"
	MCPProxyStatusFailed        = "failed"
	MCPProxyStatusAborted       = "aborted"

	MCPProxyErrorDenied              = "denied"
	MCPProxyErrorForbiddenAddress    = "forbidden_address"
	MCPProxyErrorForbiddenTool       = "forbidden_tool"
	MCPProxyErrorBadRequest          = "bad_request"
	MCPProxyErrorAuth                = "auth"
	MCPProxyErrorRateLimited         = "rate_limited"
	MCPProxyErrorTimeout             = "timeout"
	MCPProxyErrorUpstreamUnreachable = "upstream_unreachable"
	MCPProxyErrorUpstreamHTTP        = "upstream_http"
	MCPProxyErrorMissingSecret       = "missing_secret"
	MCPProxyErrorClientAborted       = "client_aborted"
	MCPProxyErrorInternal            = "internal"
)

const (
	WebSearchProviderTavily  = "tavily"
	WebSearchProviderBrave   = "brave"
	WebSearchProviderExa     = "exa"
	WebSearchProviderSearXNG = "searxng"

	MCPOAuthTokenScopeShared  = "shared"
	MCPOAuthTokenScopePerUser = "per_user"
)

type MCPBuiltinWebSearch struct {
	Provider   string `json:"provider"`
	SecretID   string `json:"secret_id,omitempty"`
	BaseURL    string `json:"base_url,omitempty"`
	MaxResults int    `json:"max_results,omitempty"`
}

func (w *MCPBuiltinWebSearch) EffectiveMaxResults() int {
	if w == nil || w.MaxResults < 1 || w.MaxResults > 20 {
		return 5
	}
	return w.MaxResults
}

func BuiltinWebSearchCanonicalURL(provider, baseURL string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case WebSearchProviderTavily:
		return "https://api.tavily.com/search"
	case WebSearchProviderBrave:
		return "https://api.search.brave.com/res/v1/web/search"
	case WebSearchProviderExa:
		return "https://api.exa.ai/search"
	case WebSearchProviderSearXNG:
		return strings.TrimSpace(baseURL)
	default:
		return ""
	}
}

// MCPOAuthConfigFingerprint returns a stable SHA-256 fingerprint binding stored OAuth tokens
// to the MCP server's remote origin and OAuth endpoint/client configuration.
func MCPOAuthConfigFingerprint(remoteURL string, oa *MCPRemoteOAuth) string {
	if oa == nil {
		return ""
	}
	origin := ""
	if u, err := url.Parse(strings.TrimSpace(remoteURL)); err == nil && u.Scheme != "" && u.Host != "" {
		port := u.Port()
		if port == "" && strings.EqualFold(u.Scheme, "https") {
			port = "443"
		}
		origin = strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Hostname()) + ":" + port
	}
	raw := strings.Join([]string{
		origin,
		strings.TrimSpace(oa.IssuerURL),
		strings.TrimSpace(oa.AuthorizationURL),
		strings.TrimSpace(oa.TokenURL),
		strings.TrimSpace(oa.ClientID),
		oa.EffectiveTokenScope(),
	}, "\x00")
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

type MCPRemoteOAuth struct {
	IssuerURL        string   `json:"issuer_url,omitempty"`
	AuthorizationURL string   `json:"authorization_url"`
	TokenURL         string   `json:"token_url"`
	ClientID         string   `json:"client_id"`
	ClientSecretID   string   `json:"client_secret_id,omitempty"`
	Scopes           []string `json:"scopes,omitempty"`
	TokenScope       string   `json:"token_scope,omitempty"`
}

func (o *MCPRemoteOAuth) EffectiveTokenScope() string {
	if o != nil && o.TokenScope == MCPOAuthTokenScopePerUser {
		return MCPOAuthTokenScopePerUser
	}
	return MCPOAuthTokenScopeShared
}

type MCPRemote struct {
	URL              string               `json:"url"`
	Transport        string               `json:"transport"`
	DeliveryMode     string               `json:"delivery_mode,omitempty"`
	Headers          []MCPValue           `json:"headers,omitempty"`
	BuiltinWebSearch *MCPBuiltinWebSearch `json:"builtin_web_search,omitempty"`
	OAuth            *MCPRemoteOAuth      `json:"oauth,omitempty"`
}

func (r *MCPRemote) EffectiveDeliveryMode() string {
	if r != nil && r.DeliveryMode == MCPDeliveryGateway {
		return MCPDeliveryGateway
	}
	return MCPDeliveryDirect
}

func (r *MCPRemote) IsGatewayProxied() bool {
	return r != nil && r.EffectiveDeliveryMode() == MCPDeliveryGateway
}

type MCPConfig struct {
	Stdio         *MCPStdio  `json:"stdio,omitempty"`
	Remote        *MCPRemote `json:"remote,omitempty"`
	DisabledTools []string   `json:"disabled_tools,omitempty"`
}

const mcpGatewayConfigSentinel = "gateway_v1"

// Gateway 代理型远程 MCP 故意使用旧版解码器必拒的格式，防止混部/回滚时旧 worker 忽略 delivery_mode 并将密钥按直连明文下发实例（fail closed）。
// Stdio 与直连远程 MCP 保持原结构向后兼容。
func (c MCPConfig) MarshalJSON() ([]byte, error) {
	if c.Remote != nil && c.Remote.IsGatewayProxied() {
		return json.Marshal(struct {
			Stdio         *MCPStdio  `json:"stdio,omitempty"`
			Remote        string     `json:"remote"`
			RemoteGateway *MCPRemote `json:"remote_gateway"`
			DisabledTools []string   `json:"disabled_tools,omitempty"`
		}{
			Stdio:         c.Stdio,
			Remote:        mcpGatewayConfigSentinel,
			RemoteGateway: c.Remote,
			DisabledTools: c.DisabledTools,
		})
	}
	type plain MCPConfig
	return json.Marshal(plain(c))
}

func (c *MCPConfig) UnmarshalJSON(data []byte) error {
	var raw struct {
		Stdio         *MCPStdio       `json:"stdio,omitempty"`
		Remote        json.RawMessage `json:"remote,omitempty"`
		RemoteGateway *MCPRemote      `json:"remote_gateway,omitempty"`
		DisabledTools []string        `json:"disabled_tools,omitempty"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	out := MCPConfig{Stdio: raw.Stdio, DisabledTools: raw.DisabledTools}
	if raw.RemoteGateway != nil {
		if len(raw.Remote) > 0 && string(raw.Remote) != "null" {
			var sentinel string
			if err := json.Unmarshal(raw.Remote, &sentinel); err != nil || sentinel != mcpGatewayConfigSentinel {
				return fmt.Errorf("invalid gateway mcp remote sentinel")
			}
		}
		rm := *raw.RemoteGateway
		rm.DeliveryMode = MCPDeliveryGateway
		out.Remote = &rm
	} else if len(raw.Remote) > 0 && string(raw.Remote) != "null" {
		var rm MCPRemote
		if err := json.Unmarshal(raw.Remote, &rm); err != nil {
			return err
		}
		out.Remote = &rm
	}
	*c = out
	return nil
}

var (
	headerNamePattern  = regexp.MustCompile(`^[A-Za-z0-9-]{1,128}$`)
	packagePattern     = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[A-Za-z0-9][A-Za-z0-9._-]{0,213}$`)
	exactVersion       = regexp.MustCompile(`^v?[0-9]+(\.[0-9]+){0,3}([.+-][0-9A-Za-z.-]+)?$`)
	controlCharPattern = regexp.MustCompile(`[\x00-\x1f\x7f]`)
)

func (c MCPConfig) Kind() string {
	if c.Remote != nil {
		return "remote"
	}
	return "stdio"
}

func (c MCPConfig) SecretIDs() []string {
	var vals []MCPValue
	if c.Stdio != nil {
		vals = c.Stdio.Env
	}
	if c.Remote != nil {
		vals = c.Remote.Headers
	}
	seen := map[string]bool{}
	out := []string{}
	addSecret := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, v := range vals {
		addSecret(v.SecretID)
	}
	if c.Remote != nil {
		if c.Remote.BuiltinWebSearch != nil {
			addSecret(c.Remote.BuiltinWebSearch.SecretID)
		}
		if c.Remote.OAuth != nil {
			addSecret(c.Remote.OAuth.ClientSecretID)
		}
	}
	return out
}

func (c MCPConfig) Validate(kind string) error {
	switch {
	case kind == "stdio" && (c.Stdio == nil || c.Remote != nil):
		return mcpErr("stdio", "is required for stdio servers")
	case kind == "remote" && (c.Remote == nil || c.Stdio != nil):
		return mcpErr("remote", "is required for remote servers")
	case kind != "stdio" && kind != "remote":
		return mcpErr("kind", "must be stdio or remote")
	}
	if s := c.Stdio; s != nil {
		if s.Command == "" || len(s.Command) > 256 || controlCharPattern.MatchString(s.Command) {
			return mcpErr("stdio.command", "must be 1-256 printable characters")
		}
		if len(s.Args) > 50 {
			return mcpErr("stdio.args", "at most 50 arguments")
		}
		for _, a := range s.Args {
			if len(a) > 1024 || controlCharPattern.MatchString(a) {
				return mcpErr("stdio.args", "arguments must be printable and at most 1024 characters")
			}
		}
		if err := validValues("stdio.env", s.Env, func(n string) bool { return ValidEnvName(n) == nil }); err != nil {
			return err
		}
		if in := s.Install; in != nil {
			switch {
			case in.Type != "npm" && in.Type != "pypi":
				return mcpErr("stdio.install.type", "must be npm or pypi")
			case !packagePattern.MatchString(in.Package):
				return mcpErr("stdio.install.package", "is not a valid package name")
			case !exactVersion.MatchString(in.Version):
				return mcpErr("stdio.install.version", "must be an exact version (no ranges)")
			}
		}
	}
	if r := c.Remote; r != nil {
		if r.BuiltinWebSearch != nil && r.OAuth != nil {
			return mcpErr("remote.builtin_web_search", "cannot be combined with remote.oauth")
		}
		if r.BuiltinWebSearch != nil {
			if r.EffectiveDeliveryMode() != MCPDeliveryGateway {
				return mcpErr("remote.builtin_web_search", "requires delivery_mode=gateway")
			}
			if r.Transport != "streamable_http" {
				return mcpErr("remote.transport", "builtin_web_search requires streamable_http transport")
			}
			ws := r.BuiltinWebSearch
			switch ws.Provider {
			case WebSearchProviderTavily, WebSearchProviderBrave, WebSearchProviderExa:
				if strings.TrimSpace(ws.SecretID) == "" {
					return mcpErr("remote.builtin_web_search.secret_id", "is required for "+ws.Provider)
				}
				if strings.TrimSpace(ws.BaseURL) != "" {
					return mcpErr("remote.builtin_web_search.base_url", "is only allowed for searxng")
				}
			case WebSearchProviderSearXNG:
				if strings.TrimSpace(ws.BaseURL) == "" {
					return mcpErr("remote.builtin_web_search.base_url", "is required for searxng")
				}
			default:
				return mcpErr("remote.builtin_web_search.provider", "must be tavily, brave, exa or searxng")
			}
			if ws.BaseURL != "" {
				if err := validRemoteURLField("remote.builtin_web_search.base_url", ws.BaseURL); err != nil {
					return err
				}
			}
			canonical := BuiltinWebSearchCanonicalURL(ws.Provider, ws.BaseURL)
			if canonical == "" || strings.TrimSpace(r.URL) != canonical {
				return mcpErr("remote.url", "must match the canonical URL for builtin_web_search")
			}
			if ws.MaxResults != 0 && (ws.MaxResults < 1 || ws.MaxResults > 20) {
				return mcpErr("remote.builtin_web_search.max_results", "must be between 1 and 20")
			}
		}
		if r.OAuth != nil {
			if r.EffectiveDeliveryMode() != MCPDeliveryGateway {
				return mcpErr("remote.oauth", "requires delivery_mode=gateway")
			}
			oa := r.OAuth
			if oa.IssuerURL != "" {
				if err := validRemoteURLField("remote.oauth.issuer_url", oa.IssuerURL); err != nil {
					return err
				}
			}
			if err := validRemoteURLField("remote.oauth.authorization_url", oa.AuthorizationURL); err != nil {
				return err
			}
			if err := validRemoteURLField("remote.oauth.token_url", oa.TokenURL); err != nil {
				return err
			}
			if strings.TrimSpace(oa.ClientID) == "" || len(oa.ClientID) > 256 || controlCharPattern.MatchString(oa.ClientID) {
				return mcpErr("remote.oauth.client_id", "must be 1-256 printable characters")
			}
			if oa.TokenScope != "" && oa.TokenScope != MCPOAuthTokenScopeShared && oa.TokenScope != MCPOAuthTokenScopePerUser {
				return mcpErr("remote.oauth.token_scope", "must be shared or per_user")
			}
			if len(oa.Scopes) > 32 {
				return mcpErr("remote.oauth.scopes", "at most 32 scopes")
			}
			for _, sc := range oa.Scopes {
				if strings.TrimSpace(sc) == "" || len(sc) > 128 || controlCharPattern.MatchString(sc) {
					return mcpErr("remote.oauth.scopes", "contains invalid scope")
				}
			}
		}
		if err := validRemoteURL(r.URL); err != nil {
			return err
		}
		if r.Transport != "streamable_http" && r.Transport != "sse" {
			return mcpErr("remote.transport", "must be streamable_http or sse")
		}
		if r.DeliveryMode != "" && r.DeliveryMode != MCPDeliveryDirect && r.DeliveryMode != MCPDeliveryGateway {
			return mcpErr("remote.delivery_mode", "must be direct or gateway")
		}
		if err := validValues("remote.headers", r.Headers, validMCPHeaderName); err != nil {
			return err
		}
	}
	if _, err := NormalizeMCPDisabledTools(c.DisabledTools); err != nil {
		return err
	}
	return nil
}

const (
	MaxMCPDisabledTools       = 256
	MaxMCPDisabledToolNameLen = 128
)

// NormalizeMCPDisabledTools validates, trims, deduplicates, and sorts disabled MCP tool names.
func NormalizeMCPDisabledTools(tools []string) ([]string, error) {
	if len(tools) == 0 {
		return nil, nil
	}
	if len(tools) > MaxMCPDisabledTools {
		return nil, mcpErr("disabled_tools", fmt.Sprintf("at most %d tools allowed", MaxMCPDisabledTools))
	}
	seen := make(map[string]struct{}, len(tools))
	out := make([]string, 0, len(tools))
	for _, raw := range tools {
		name := strings.TrimSpace(raw)
		if name == "" || len(name) > MaxMCPDisabledToolNameLen || controlCharPattern.MatchString(name) {
			return nil, mcpErr("disabled_tools", "tool name must be 1-128 printable characters")
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out, nil
}

func validValues(field string, vals []MCPValue, validName func(string) bool) error {
	limit := 50
	if strings.HasSuffix(field, "headers") {
		limit = 20
	}
	if len(vals) > limit {
		return mcpErr(field, "too many entries")
	}
	seen := map[string]bool{}
	for _, v := range vals {
		switch {
		case !validName(v.Name) || seen[strings.ToLower(v.Name)]:
			return mcpErr(field, "invalid or duplicate name "+v.Name)
		case (v.SecretID == "") == (v.Value == ""):
			return mcpErr(field, v.Name+": exactly one of secret_id and value is required")
		case len(v.Value) > 1024 || controlCharPattern.MatchString(v.Value) || len(v.Prefix) > 32 || controlCharPattern.MatchString(v.Prefix):
			return mcpErr(field, v.Name+": value or prefix is too long or not printable")
		case v.Prefix != "" && v.SecretID == "":
			return mcpErr(field, v.Name+": prefix is only for secret values")
		}
		seen[strings.ToLower(v.Name)] = true
	}
	return nil
}

func IsForbiddenMCPHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "connection", "upgrade", "proxy-connection", "keep-alive",
		"transfer-encoding", "te", "trailer", "host", "content-length", "proxy-authorization":
		return true
	default:
		return false
	}
}

// IsCredentialMCPHeader 标识必须通过平台密钥（secret_id）而非明文字面值配置的敏感请求头。
func IsCredentialMCPHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "authorization", "cookie", "proxy-authorization", "x-api-key", "x-auth-token", "api-key":
		return true
	default:
		return false
	}
}

// IsCredentialMCPEnv 标识疑似凭据的 stdio 环境变量（名称含凭据关键词或值命中常见密钥前缀），
// 须引用平台密钥（secret_id）而非明文字面值。
func IsCredentialMCPEnv(name, value string) bool {
	upper := strings.ToUpper(strings.TrimSpace(name))
	for _, kw := range []string{"SECRET", "TOKEN", "PASSWORD", "PASSWD", "API_KEY", "APIKEY", "ACCESS_KEY", "PRIVATE_KEY", "CREDENTIAL", "COOKIE", "AUTH"} {
		if strings.Contains(upper, kw) {
			return true
		}
	}
	v := strings.TrimSpace(value)
	for _, prefix := range []string{"sk-", "ghp_", "gho_", "ghu_", "ghs_", "github_pat_", "glpat-", "xoxb-", "xoxp-", "xoxa-", "AIza", "AKIA", "ASIA", "ogt_", "ogsa_", "ogvk.", "Bearer ", "Basic "} {
		if strings.HasPrefix(v, prefix) {
			return true
		}
	}
	return false
}

// RedactMCPConfigForViewer 对无管理权限的普通成员脱敏 MCP 配置中的明文字面量（保留键名与 secret_id）。
func RedactMCPConfigForViewer(cfg MCPConfig) MCPConfig {
	if cfg.Stdio != nil {
		stdio := *cfg.Stdio
		if len(stdio.Env) > 0 {
			env := make([]MCPValue, len(stdio.Env))
			for i, v := range stdio.Env {
				if v.SecretID == "" && v.Value != "" {
					v.Value = ""
				}
				env[i] = v
			}
			stdio.Env = env
		}
		cfg.Stdio = &stdio
	}
	if cfg.Remote != nil {
		remote := *cfg.Remote
		if len(remote.Headers) > 0 {
			headers := make([]MCPValue, len(remote.Headers))
			for i, h := range remote.Headers {
				if h.SecretID == "" && h.Value != "" {
					h.Value = ""
				}
				headers[i] = h
			}
			remote.Headers = headers
		}
		cfg.Remote = &remote
	}
	return cfg
}

func validMCPHeaderName(name string) bool {
	return headerNamePattern.MatchString(name) && !IsForbiddenMCPHeader(name)
}

func validRemoteURL(raw string) error {
	return validRemoteURLField("remote.url", raw)
}

func validRemoteURLField(field, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || strings.Contains(raw, "#") || len(raw) > 512 {
		return mcpErr(field, "must be an https URL without credentials or fragment")
	}
	if egress.IsPrivateHost(u.Hostname()) || egress.CheckURL(u) != nil {
		return mcpErr(field, "must not point to a private or metadata address")
	}
	return nil
}

type MCPFieldError struct{ Field, Msg string }

func (e *MCPFieldError) Error() string { return e.Field + " " + e.Msg }

func (e *MCPFieldError) Unwrap() error { return ErrInvalidCapability }

func mcpErr(field, msg string) error { return &MCPFieldError{Field: field, Msg: msg} }

func IsMCPFieldError(err error) (*MCPFieldError, bool) {
	var fe *MCPFieldError
	ok := errors.As(err, &fe)
	return fe, ok
}

func MCPProxyMethod(method string) string {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case "GET":
		return "GET"
	case "POST":
		return "POST"
	case "DELETE":
		return "DELETE"
	default:
		return "OTHER"
	}
}

func MCPProxyMethodAllowed(transport string, isSSEEndpoint bool, method string) (allowed bool, allowHeader string) {
	m := strings.ToUpper(strings.TrimSpace(method))
	switch transport {
	case "sse":
		if isSSEEndpoint {
			return m == "POST", "POST"
		}
		return m == "GET", "GET"
	case "streamable_http":
		switch m {
		case "GET", "POST", "DELETE":
			return true, "GET, POST, DELETE"
		default:
			return false, "GET, POST, DELETE"
		}
	default:
		return false, ""
	}
}

func ValidMCPProxyStatus(s string) bool {
	switch s {
	case MCPProxyStatusOK, MCPProxyStatusDenied, MCPProxyStatusUpstreamError, MCPProxyStatusFailed, MCPProxyStatusAborted:
		return true
	default:
		return false
	}
}

// 显式区分下游取消（clientGone）与上游断流（upstreamStreamErr），避免误将上游故障记为客户端中止。
func MCPProxyOutcome(statusCode int, proxyFailed, upstreamStreamErr, panicked, clientGone bool) (status, errClass string) {
	switch {
	case clientGone:
		return MCPProxyStatusAborted, MCPProxyErrorClientAborted
	case upstreamStreamErr:
		return MCPProxyStatusUpstreamError, MCPProxyErrorUpstreamUnreachable
	case panicked:
		return MCPProxyStatusAborted, MCPProxyErrorClientAborted
	case proxyFailed:
		return MCPProxyStatusFailed, MCPProxyErrorUpstreamUnreachable
	case statusCode >= 200 && statusCode < 300:
		return MCPProxyStatusOK, ""
	case statusCode >= 300 && statusCode < 400:
		return MCPProxyStatusUpstreamError, MCPProxyErrorUpstreamHTTP
	case statusCode == 401 || statusCode == 403:
		return MCPProxyStatusUpstreamError, MCPProxyErrorAuth
	case statusCode == 429:
		return MCPProxyStatusUpstreamError, MCPProxyErrorRateLimited
	case statusCode >= 400:
		return MCPProxyStatusUpstreamError, MCPProxyErrorUpstreamHTTP
	default:
		return MCPProxyStatusFailed, MCPProxyErrorInternal
	}
}
