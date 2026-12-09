package domain

import (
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

type MCPRemote struct {
	URL          string     `json:"url"`
	Transport    string     `json:"transport"`
	DeliveryMode string     `json:"delivery_mode,omitempty"`
	Headers      []MCPValue `json:"headers,omitempty"`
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
	Stdio  *MCPStdio  `json:"stdio,omitempty"`
	Remote *MCPRemote `json:"remote,omitempty"`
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
		}{
			Stdio:         c.Stdio,
			Remote:        mcpGatewayConfigSentinel,
			RemoteGateway: c.Remote,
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
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	out := MCPConfig{Stdio: raw.Stdio}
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
	for _, v := range vals {
		if v.SecretID != "" && !seen[v.SecretID] {
			seen[v.SecretID] = true
			out = append(out, v.SecretID)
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
	return nil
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

func validMCPHeaderName(name string) bool {
	return headerNamePattern.MatchString(name) && !IsForbiddenMCPHeader(name)
}

func validRemoteURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || strings.Contains(raw, "#") || len(raw) > 512 {
		return mcpErr("remote.url", "must be an https URL without credentials or fragment")
	}
	if egress.IsPrivateHost(u.Hostname()) || egress.CheckURL(u) != nil {
		return mcpErr("remote.url", "must not point to a private or metadata address")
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
