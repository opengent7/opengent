package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

// MCPProxyTestPath 是控制面测试远程 MCP Server 连通性（`POST /mcp-servers/{id}:test`，D-126）时调用的 Gateway 内部端点。
// 与模型供应商测试同监听、同样只接受控制面平台组件证书；引用的密钥只在 Gateway 内存中解密，正文限量丢弃且不回显。
const MCPProxyTestPath = "/internal/mcp-proxy/test"

// MCPTestTimeout 是单次远程 MCP Server 连通性探测的上限。
const MCPTestTimeout = 10 * time.Second

const (
	mcpSSEEndpointPrefix     = "__ep/"
	maxSSEEndpointBlockBytes = 8 << 10
	mcpSSEKeyLabel           = "opengent-mcp-sse-endpoint-v1"
	forbiddenMCPAddressMsg   = "remote MCP server address is not allowed: private, loopback, link-local, and cloud metadata destinations are blocked"
)

// ErrMCPServerNotFound 表示租户内没有这个远程 MCP Server（含其他租户）。
var ErrMCPServerNotFound = errors.New("mcp server not found")

// ErrMCPMissingSecret 表示远程 MCP Server 引用的密钥已删除、类型不合法或不再允许当前作用域使用。
var ErrMCPMissingSecret = errors.New("mcp server referenced secret unavailable")

var errCrossOriginMCPEndpoint = errors.New("upstream SSE endpoint points to a different origin or invalid path")

// MCPHeader 是一条待注入远程 MCP 上游请求的头（Value 可能为解密后的密钥，只在本次请求内存中持有，不得记录）。
type MCPHeader struct {
	Name  string
	Value string
}

// MCPUpstream 是远程 MCP 代理单次解析的结果：目标地址、传输方式、待注入请求头以及写元数据审计所需的归属信息。
// 鉴权被拒时仍可返回归属字段（BaseURL 与 Headers 为空），以便将拒绝记录写入 mcp_proxy_requests。
type MCPUpstream struct {
	TenantID      string
	ProjectID     string
	UserID        string
	MCPServerID   string
	MCPServerName string
	Transport     string
	BaseURL       *url.URL
	Headers       []MCPHeader
}

// MCPProxyEvent 是远程 MCP Gateway 代理单次请求的元数据审计记录（D-126，不含正文、工具参数、URL 或请求头值）。
type MCPProxyEvent struct {
	ID            string
	TenantID      string
	ProjectID     string
	UserID        string
	InstanceID    string
	MCPServerID   string
	MCPServerName string
	Transport     string
	Method        string
	Status        string
	ErrorClass    string
	StatusCode    int32
	LatencyMS     int64
	BytesIn       int64
	BytesOut      int64
	OccurredAt    time.Time
}

// MCPProxyResolver 按实例证书与路径中的 MCP Server ID 校验访问权并在 Gateway 内存中解密凭据（service 层实现）。
type MCPProxyResolver interface {
	ResolveMCP(ctx context.Context, instanceID, certSerial, mcpID string) (MCPUpstream, error)
}

// MCPProxyUsageSink 持久化远程 MCP Gateway 代理请求的元数据审计记录（service 层实现）。
type MCPProxyUsageSink interface {
	RecordMCPProxyRequest(ctx context.Context, event MCPProxyEvent) error
}

// MCPProbeRequest 是控制面调用 MCPProxyTestPath 的请求体。
type MCPProbeRequest struct {
	TenantID    string `json:"tenant_id"`
	MCPServerID string `json:"mcp_server_id"`
}

// MCPProbeResult 是远程 MCP Server 连通性探测的结果（只含分类、状态码与耗时，不含上游正文、地址与凭据）。
type MCPProbeResult struct {
	OK         bool      `json:"ok"`
	ErrorClass string    `json:"error_class,omitempty"`
	Transport  string    `json:"transport"`
	StatusCode int       `json:"status_code,omitempty"`
	LatencyMS  int64     `json:"latency_ms"`
	CheckedAt  time.Time `json:"checked_at"`
}

// MCPProbeResolver 为控制面发起的连通性探测加载远程 MCP 配置并在内存中解密凭据（service 层实现）。
type MCPProbeResolver interface {
	MCPServerProbe(ctx context.Context, tenantID, mcpID string) (MCPUpstream, error)
}

// MCPSSESecretLabel 返回从 secrets.master_key 派生 SSE endpoint HMAC 密钥使用的固定标签。
func MCPSSESecretLabel() string { return mcpSSEKeyLabel }

var (
	defaultPublicMCPTransport = sync.OnceValue(func() http.RoundTripper {
		return egress.GuardPublicTransport(nil, nil)
	})
	defaultEphemeralSSEKey = sync.OnceValue(func() []byte {
		b := make([]byte, 32)
		_, _ = rand.Read(b)
		return b
	})
)

func (p *CredentialProxy) mcpTransport() http.RoundTripper {
	if p.MCPTransport != nil {
		return p.MCPTransport
	}
	return defaultPublicMCPTransport()
}

func (p *CredentialProxy) sseEndpointKey() []byte {
	if len(p.SSEEndpointKey) > 0 {
		return p.SSEEndpointKey
	}
	return defaultEphemeralSSEKey()
}

func (p *CredentialProxy) signSSEEndpoint(instanceID, mcpID, cleanPath, rawQuery string) string {
	mac := hmac.New(sha256.New, p.sseEndpointKey())
	_, _ = mac.Write([]byte(instanceID))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(mcpID))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(cleanPath))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(rawQuery))
	sum := mac.Sum(nil)
	return base64.RawURLEncoding.EncodeToString(sum[:16])
}

func (p *CredentialProxy) verifySSEEndpoint(instanceID, mcpID, cleanPath, rawQuery, sig string) bool {
	if sig == "" {
		return false
	}
	want := p.signSSEEndpoint(instanceID, mcpID, cleanPath, rawQuery)
	return hmac.Equal([]byte(sig), []byte(want))
}

func (p *CredentialProxy) checkMCPURL(u *url.URL) error {
	if u == nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return egress.ErrForbiddenDestination
	}
	if a, err := netip.ParseAddr(strings.Trim(u.Hostname(), "[]")); err == nil {
		if egress.IsPrivate(a) && (!p.AllowLoopbackMCP || !a.IsLoopback()) {
			return egress.ErrForbiddenDestination
		}
		if egress.ForbiddenAddr(a) {
			return egress.ErrForbiddenDestination
		}
		return nil
	}
	if egress.CheckURL(u) != nil {
		return egress.ErrForbiddenDestination
	}
	return nil
}

// serveMCPProxy 处理实例经 mTLS 发来的远程 MCP 代理请求（`/mcp/{mcp_id}` 与 `/mcp/{mcp_id}/{rest...}`，D-126）。
func (p *CredentialProxy) serveMCPProxy(w http.ResponseWriter, r *http.Request, instanceID, serial, rest string) {
	mcpID, subPath, hasSlash := strings.Cut(rest, "/")
	if mcpID == "" || strings.ContainsAny(mcpID, "/?#\\") {
		http.NotFound(w, r)
		return
	}
	if !p.allow(w, "mcp:"+instanceID, "") {
		return
	}
	start := time.Now()
	up, err := p.MCPProxy.ResolveMCP(r.Context(), instanceID, serial, mcpID)
	if errors.Is(err, ErrCredentialDenied) {
		p.Logger.WarnContext(r.Context(), "mcp proxy denied", "instance_id", instanceID, "mcp_server_id", mcpID)
		http.Error(w, "mcp gateway proxy denied", http.StatusForbidden)
		p.recordMCPRequest(r, up, instanceID, mcpID, start, http.StatusForbidden, domain.MCPProxyStatusDenied, domain.MCPProxyErrorDenied, 0, 0)
		return
	}
	if err != nil {
		p.Logger.ErrorContext(r.Context(), "resolve mcp proxy", "instance_id", instanceID, "mcp_server_id", mcpID, "error", err)
		http.Error(w, "mcp gateway proxy unavailable", http.StatusServiceUnavailable)
		p.recordMCPRequest(r, up, instanceID, mcpID, start, http.StatusServiceUnavailable, domain.MCPProxyStatusFailed, domain.MCPProxyErrorInternal, 0, 0)
		return
	}
	if p.checkMCPURL(up.BaseURL) != nil {
		p.Logger.WarnContext(r.Context(), "remote mcp server address is not allowed", "instance_id", instanceID, "mcp_server_id", mcpID)
		http.Error(w, forbiddenMCPAddressMsg, http.StatusForbidden)
		p.recordMCPRequest(r, up, instanceID, mcpID, start, http.StatusForbidden, domain.MCPProxyStatusDenied, domain.MCPProxyErrorForbiddenAddress, 0, 0)
		return
	}
	target, status, errClass, ok := p.resolveMCPTarget(r, up, instanceID, mcpID, subPath, hasSlash)
	if !ok {
		http.Error(w, "invalid mcp proxy path", status)
		outcome := domain.MCPProxyStatusFailed
		if status == http.StatusForbidden {
			outcome = domain.MCPProxyStatusDenied
		}
		p.recordMCPRequest(r, up, instanceID, mcpID, start, status, outcome, errClass, 0, 0)
		return
	}

	cw := &countingWriter{ResponseWriter: w, status: http.StatusOK}
	proxyFailed, forbidden, crossOriginSSE := false, false, false
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = target
			pr.Out.Host = target.Host
			for _, h := range append(placeholderHeaders, internalHeaders...) {
				pr.Out.Header.Del(h)
			}
			pr.Out.Header.Del("Cookie")
			pr.Out.Header.Del("X-OpenGent-Authorization")
			// 先按配置头名（不区分大小写）删除实例发来的同名头，防止覆盖或拼接认证头，再写入真实值。
			for _, h := range up.Headers {
				pr.Out.Header.Del(h.Name)
			}
			for _, h := range up.Headers {
				pr.Out.Header.Set(h.Name, h.Value)
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			if up.Transport == "sse" && resp.StatusCode >= 200 && resp.StatusCode < 300 && isEventStream(resp.Header.Get("Content-Type")) {
				resp.Body = newSSEEndpointRewriter(resp.Body, up.BaseURL, instanceID, mcpID, p.signSSEEndpoint, func() {
					crossOriginSSE = true
					p.Logger.WarnContext(r.Context(), "rejected cross-origin SSE endpoint from remote MCP server",
						"instance_id", instanceID, "tenant_id", up.TenantID, "mcp_server_id", mcpID)
				})
				resp.Header.Del("Content-Length")
				resp.ContentLength = -1
			}
			return nil
		},
		FlushInterval: -1,
		Transport:     p.mcpTransport(),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, egress.ErrForbiddenDestination) {
				p.Logger.WarnContext(r.Context(), "remote mcp server resolves to a forbidden destination",
					"instance_id", instanceID, "mcp_server_id", mcpID, "error", err)
				forbidden = true
				cw.Header().Set("Content-Type", "text/plain; charset=utf-8")
				cw.Header().Set("X-Content-Type-Options", "nosniff")
				cw.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(cw, forbiddenMCPAddressMsg+"\n")
				return
			}
			proxyFailed = true
			p.Logger.WarnContext(r.Context(), "remote mcp server unreachable", "instance_id", instanceID, "mcp_server_id", mcpID, "error", err)
			w.WriteHeader(http.StatusBadGateway)
		},
		ErrorLog: slog.NewLogLogger(p.Logger.Handler(), slog.LevelDebug),
	}
	body := &countingReader{ReadCloser: r.Body}
	r.Body = body
	defer func() {
		v := recover()
		clientGone := r.Context().Err() != nil
		outcome, errClass := domain.MCPProxyOutcome(cw.status, proxyFailed, v != nil, clientGone)
		if forbidden || crossOriginSSE {
			outcome, errClass = domain.MCPProxyStatusDenied, domain.MCPProxyErrorForbiddenAddress
		}
		p.recordMCPRequest(r, up, instanceID, mcpID, start, cw.status, outcome, errClass, body.n.Load(), cw.n)
		p.Logger.InfoContext(r.Context(), "mcp proxy request",
			"instance_id", instanceID, "tenant_id", up.TenantID, "mcp_server_id", mcpID,
			"transport", up.Transport, "method", domain.MCPProxyMethod(r.Method),
			"status", cw.status, "outcome", outcome, "duration_ms", time.Since(start).Milliseconds(),
			"bytes_in", body.n.Load(), "bytes_out", cw.n)
		if v != nil {
			panic(v)
		}
	}()
	rp.ServeHTTP(cw, r)
}

func (p *CredentialProxy) resolveMCPTarget(r *http.Request, up MCPUpstream, instanceID, mcpID, subPath string, hasSlash bool) (*url.URL, int, string, bool) {
	escapedAfter := strings.TrimPrefix(r.URL.EscapedPath(), "/mcp/"+mcpID)
	if !safeEscapedSubPath(escapedAfter) {
		return nil, http.StatusBadRequest, domain.MCPProxyErrorBadRequest, false
	}
	if !hasSlash || subPath == "" {
		u := *up.BaseURL
		u.RawQuery = mergeRawQuery(up.BaseURL.RawQuery, r.URL.RawQuery)
		u.Fragment = ""
		return &u, 0, "", true
	}
	if strings.HasPrefix(subPath, mcpSSEEndpointPrefix) {
		if up.Transport != "sse" {
			return nil, http.StatusBadRequest, domain.MCPProxyErrorBadRequest, false
		}
		rest := strings.TrimPrefix(subPath, mcpSSEEndpointPrefix)
		sig, epPath, _ := strings.Cut(rest, "/")
		if sig == "" || !safeSubSegments(epPath) {
			return nil, http.StatusBadRequest, domain.MCPProxyErrorBadRequest, false
		}
		cleanPath := "/" + epPath
		if !p.verifySSEEndpoint(instanceID, mcpID, cleanPath, r.URL.RawQuery, sig) {
			return nil, http.StatusForbidden, domain.MCPProxyErrorDenied, false
		}
		u := *up.BaseURL
		u.Path = cleanPath
		u.RawPath = ""
		u.RawQuery = r.URL.RawQuery
		u.Fragment = ""
		return &u, 0, "", true
	}
	target, ok := joinUnder(up.BaseURL, subPath)
	if !ok {
		return nil, http.StatusBadRequest, domain.MCPProxyErrorBadRequest, false
	}
	target.RawQuery = mergeRawQuery(up.BaseURL.RawQuery, r.URL.RawQuery)
	return target, 0, "", true
}

func safeEscapedSubPath(escaped string) bool {
	if escaped == "" || escaped == "/" {
		return true
	}
	lower := strings.ToLower(escaped)
	if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") ||
		strings.Contains(escaped, "\\") || strings.ContainsRune(escaped, 0) {
		return false
	}
	for _, seg := range strings.Split(escaped, "/") {
		if seg == "." || seg == ".." || strings.EqualFold(seg, "%2e") || strings.EqualFold(seg, "%2e%2e") ||
			strings.EqualFold(seg, ".%2e") || strings.EqualFold(seg, "%2e.") {
			return false
		}
	}
	return true
}

func safeSubSegments(p string) bool {
	if strings.ContainsAny(p, "\\\r\n\x00") {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func mergeRawQuery(baseQuery, clientQuery string) string {
	switch {
	case baseQuery == "":
		return clientQuery
	case clientQuery == "":
		return baseQuery
	default:
		return baseQuery + "&" + clientQuery
	}
}

func (p *CredentialProxy) recordMCPRequest(
	r *http.Request,
	up MCPUpstream,
	instanceID, mcpID string,
	start time.Time,
	statusCode int,
	outcome, errClass string,
	bytesIn, bytesOut int64,
) {
	if p.MCPUsage == nil || up.TenantID == "" || up.ProjectID == "" || up.UserID == "" {
		return
	}
	transport := up.Transport
	if transport != "sse" {
		transport = "streamable_http"
	}
	serverID := up.MCPServerID
	if serverID == "" {
		serverID = mcpID
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), p.usageTimeout())
	defer cancel()
	ev := MCPProxyEvent{
		ID:            ids.New(ids.MCPProxyRequest),
		TenantID:      up.TenantID,
		ProjectID:     up.ProjectID,
		UserID:        up.UserID,
		InstanceID:    instanceID,
		MCPServerID:   serverID,
		MCPServerName: up.MCPServerName,
		Transport:     transport,
		Method:        domain.MCPProxyMethod(r.Method),
		Status:        outcome,
		ErrorClass:    errClass,
		StatusCode:    int32(statusCode), //nolint:gosec // HTTP 状态码在 int32 范围内
		LatencyMS:     max(time.Since(start).Milliseconds(), 0),
		BytesIn:       bytesIn,
		BytesOut:      bytesOut,
		OccurredAt:    p.now().UTC(),
	}
	if err := p.MCPUsage.RecordMCPProxyRequest(ctx, ev); err != nil {
		p.Logger.WarnContext(ctx, "record mcp proxy request", "instance_id", instanceID, "mcp_server_id", serverID, "error", err)
	}
}

// serveMCPServerTest 处理 MCPProxyTestPath：只接受控制面证书与 POST，校验后返回结构化连通性结果（不含上游正文）。
func (p *CredentialProxy) serveMCPServerTest(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	if p.MCPProber == nil {
		http.NotFound(w, r)
		return
	}
	if !isControlPlane(leaf) {
		http.Error(w, "control plane certificate required", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req MCPProbeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil || req.TenantID == "" || req.MCPServerID == "" {
		http.Error(w, "tenant_id and mcp_server_id are required", http.StatusBadRequest)
		return
	}
	start := p.now()
	up, err := p.MCPProber.MCPServerProbe(r.Context(), req.TenantID, req.MCPServerID)
	var res MCPProbeResult
	switch {
	case errors.Is(err, ErrMCPServerNotFound):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(connectionNotFoundBody))
		return
	case errors.Is(err, ErrMCPMissingSecret):
		end := p.now()
		res = MCPProbeResult{
			OK: false, ErrorClass: domain.MCPProxyErrorMissingSecret, Transport: normalizeMCPTransport(up.Transport),
			LatencyMS: max(end.Sub(start).Milliseconds(), 0), CheckedAt: end.UTC(),
		}
	case err != nil:
		p.Logger.ErrorContext(r.Context(), "load mcp server for test", "tenant_id", req.TenantID, "mcp_server_id", req.MCPServerID, "error", err)
		end := p.now()
		res = MCPProbeResult{
			OK: false, ErrorClass: domain.MCPProxyErrorInternal, Transport: normalizeMCPTransport(up.Transport),
			LatencyMS: max(end.Sub(start).Milliseconds(), 0), CheckedAt: end.UTC(),
		}
	default:
		res = p.probeMCPServer(r.Context(), up)
	}
	p.Logger.InfoContext(r.Context(), "mcp server test", "tenant_id", req.TenantID, "mcp_server_id", req.MCPServerID,
		"transport", res.Transport, "ok", res.OK, "error_class", res.ErrorClass, "status_code", res.StatusCode, "latency_ms", res.LatencyMS)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

func normalizeMCPTransport(t string) string {
	if t == "sse" {
		return "sse"
	}
	return "streamable_http"
}

const mcpProbeInitBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"opengent-probe","version":"1.0"}}}`

func (p *CredentialProxy) probeMCPServer(ctx context.Context, up MCPUpstream) MCPProbeResult {
	start := p.now()
	transport := normalizeMCPTransport(up.Transport)
	done := func(class string, status int) MCPProbeResult {
		end := p.now()
		return MCPProbeResult{
			OK:         class == "",
			ErrorClass: class,
			Transport:  transport,
			StatusCode: status,
			LatencyMS:  max(end.Sub(start).Milliseconds(), 0),
			CheckedAt:  end.UTC(),
		}
	}
	if p.checkMCPURL(up.BaseURL) != nil {
		return done(domain.MCPProxyErrorForbiddenAddress, 0)
	}
	ctx, cancel := context.WithTimeout(ctx, MCPTestTimeout)
	defer cancel()
	var (
		req *http.Request
		err error
	)
	if transport == "sse" {
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, up.BaseURL.String(), nil)
		if err == nil {
			req.Header.Set("Accept", "text/event-stream")
		}
	} else {
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, up.BaseURL.String(), strings.NewReader(mcpProbeInitBody))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
		}
	}
	if err != nil {
		return done(domain.MCPProxyErrorForbiddenAddress, 0)
	}
	for _, h := range up.Headers {
		req.Header.Set(h.Name, h.Value)
	}
	client := &http.Client{
		Transport:     p.mcpTransport(),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		switch {
		case errors.Is(err, egress.ErrForbiddenDestination):
			return done(domain.MCPProxyErrorForbiddenAddress, 0)
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			return done(domain.MCPProxyErrorTimeout, 0)
		default:
			return done(domain.MCPProxyErrorUpstreamUnreachable, 0)
		}
	}
	// SSE 事件流不会主动结束：收到响应头后直接关闭即可；普通响应限量丢弃正文以复用连接，不解析、不回显。
	if !isEventStream(resp.Header.Get("Content-Type")) {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	}
	_ = resp.Body.Close()
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return done("", resp.StatusCode)
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return done(domain.MCPProxyErrorAuth, resp.StatusCode)
	case resp.StatusCode == http.StatusTooManyRequests:
		return done(domain.MCPProxyErrorRateLimited, resp.StatusCode)
	default:
		return done(domain.MCPProxyErrorUpstreamHTTP, resp.StatusCode)
	}
}

func isEventStream(contentType string) bool {
	ct, _, _ := strings.Cut(contentType, ";")
	return strings.EqualFold(strings.TrimSpace(ct), "text/event-stream")
}

func normalizedOrigin(u *url.URL) (scheme, hostPort string, ok bool) {
	if u == nil || u.Host == "" {
		return "", "", false
	}
	scheme = strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", "", false
	}
	port := u.Port()
	if port == "" {
		switch scheme {
		case "https":
			port = "443"
		case "http":
			port = "80"
		default:
			return "", "", false
		}
	}
	return scheme, host + ":" + port, true
}

func sameOrigin(a, b *url.URL) bool {
	sa, ha, oka := normalizedOrigin(a)
	sb, hb, okb := normalizedOrigin(b)
	return oka && okb && sa == sb && ha == hb
}

// rewriteSSEEndpointURL 校验并改写 SSE `event: endpoint` 的目标地址：只允许与 baseURL 同源、不含用户凭据、无路径穿越的地址，
// 并绑定 HMAC 签名到 `/mcp/{mcpID}/__ep/{sig}{cleanPath}[?{query}]`，阻断跨源 SSRF 劫持与任意路径探测。
func rewriteSSEEndpointURL(rawData string, baseURL *url.URL, instanceID, mcpID string, sign func(instanceID, mcpID, cleanPath, rawQuery string) string) (string, error) {
	trimmed := strings.TrimSpace(rawData)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n\x00\\") {
		return "", errCrossOriginMCPEndpoint
	}
	ref, err := url.Parse(trimmed)
	if err != nil || ref.User != nil || ref.Fragment != "" {
		return "", errCrossOriginMCPEndpoint
	}
	if !safeEscapedSubPath(ref.EscapedPath()) {
		return "", errCrossOriginMCPEndpoint
	}
	resolved := baseURL.ResolveReference(ref)
	if resolved.User != nil || resolved.Fragment != "" || !sameOrigin(baseURL, resolved) {
		return "", errCrossOriginMCPEndpoint
	}
	cleanPath := resolved.Path
	if cleanPath == "" {
		cleanPath = "/"
	}
	trailingSlash := strings.HasSuffix(cleanPath, "/") && cleanPath != "/"
	cleanPath = path.Clean(cleanPath)
	if trailingSlash && cleanPath != "/" {
		cleanPath += "/"
	}
	if !strings.HasPrefix(cleanPath, "/") || !safeSubSegments(strings.TrimPrefix(cleanPath, "/")) {
		return "", errCrossOriginMCPEndpoint
	}
	sig := sign(instanceID, mcpID, cleanPath, resolved.RawQuery)
	escapedPath := (&url.URL{Path: cleanPath}).EscapedPath()
	rewritten := fmt.Sprintf("/mcp/%s/%s%s%s", mcpID, mcpSSEEndpointPrefix, sig, escapedPath)
	if resolved.RawQuery != "" {
		rewritten += "?" + resolved.RawQuery
	}
	return rewritten, nil
}

// sseEndpointRewriter 在流式透传 SSE 响应时仅检查与改写 `event: endpoint` 事件块；
// 所有 `event: message` 及超过 8 KiB 的行零缓冲直通，绝不缓存或记录消息正文（D-076 / D-126）。
type sseEndpointRewriter struct {
	src        io.ReadCloser
	br         *bufio.Reader
	baseURL    *url.URL
	instanceID string
	mcpID      string
	sign       func(instanceID, mcpID, cleanPath, rawQuery string) string
	onReject   func()

	out              bytes.Buffer
	pending          [][]byte
	pendingBytes     int
	blockPassthrough bool
	sawEndpoint      bool
	eof              bool
	err              error
}

func newSSEEndpointRewriter(
	src io.ReadCloser,
	baseURL *url.URL,
	instanceID, mcpID string,
	sign func(instanceID, mcpID, cleanPath, rawQuery string) string,
	onReject func(),
) *sseEndpointRewriter {
	return &sseEndpointRewriter{
		src:        src,
		br:         bufio.NewReaderSize(src, 16<<10),
		baseURL:    baseURL,
		instanceID: instanceID,
		mcpID:      mcpID,
		sign:       sign,
		onReject:   onReject,
	}
}

func (s *sseEndpointRewriter) Close() error { return s.src.Close() }

func (s *sseEndpointRewriter) Read(p []byte) (int, error) {
	for s.out.Len() == 0 {
		if s.err != nil {
			return 0, s.err
		}
		if s.eof {
			return 0, io.EOF
		}
		if err := s.pump(); err != nil {
			if errors.Is(err, io.EOF) {
				s.eof = true
				if s.out.Len() > 0 {
					break
				}
				return 0, io.EOF
			}
			s.err = err
			return 0, err
		}
	}
	return s.out.Read(p)
}

func (s *sseEndpointRewriter) flushPending() {
	for _, ln := range s.pending {
		s.out.Write(ln)
	}
	s.pending = nil
	s.pendingBytes = 0
	s.sawEndpoint = false
}

func (s *sseEndpointRewriter) pump() error {
	line, err := s.br.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		// 单行超出缓冲：不可能是短 endpoint URL，立即直通以支持任意大块 message 行。
		s.flushPending()
		s.blockPassthrough = true
		s.out.Write(line)
		return nil
	}
	if len(line) > 0 {
		if perr := s.processLine(line); perr != nil {
			return perr
		}
	}
	if err != nil {
		if errors.Is(err, io.EOF) {
			if len(s.pending) > 0 {
				if s.sawEndpoint {
					if rerr := s.emitEndpointBlock(nil); rerr != nil {
						return rerr
					}
				} else {
					s.flushPending()
				}
			}
			return io.EOF
		}
		return err
	}
	return nil
}

func (s *sseEndpointRewriter) processLine(line []byte) error {
	isBlank := bytes.Equal(line, []byte("\n")) || bytes.Equal(line, []byte("\r\n"))
	if s.blockPassthrough {
		s.out.Write(line)
		if isBlank {
			s.blockPassthrough = false
		}
		return nil
	}
	if isBlank {
		if s.sawEndpoint {
			return s.emitEndpointBlock(line)
		}
		s.flushPending()
		s.out.Write(line)
		return nil
	}
	if !s.sawEndpoint && len(s.pending) == 0 && bytes.HasPrefix(line, []byte(":")) {
		// SSE 保活注释行立即刷出，不在缓冲区滞留。
		s.out.Write(line)
		return nil
	}
	trimmed := strings.TrimRight(string(line), "\r\n")
	if ev, ok := strings.CutPrefix(trimmed, "event:"); ok {
		evName := strings.TrimPrefix(ev, " ")
		if evName == "endpoint" {
			s.sawEndpoint = true
		} else {
			// 非 endpoint 事件（如 message、ping）立即切换到零缓冲直通。
			s.flushPending()
			s.blockPassthrough = true
			s.out.Write(line)
			return nil
		}
	}
	if s.pendingBytes+len(line) > maxSSEEndpointBlockBytes {
		if s.sawEndpoint {
			if s.onReject != nil {
				s.onReject()
			}
			return errCrossOriginMCPEndpoint
		}
		s.flushPending()
		s.blockPassthrough = true
		s.out.Write(line)
		return nil
	}
	cp := append([]byte(nil), line...)
	s.pending = append(s.pending, cp)
	s.pendingBytes += len(cp)
	return nil
}

func (s *sseEndpointRewriter) emitEndpointBlock(blank []byte) error {
	var dataParts []string
	var otherLines [][]byte
	eol := "\n"
	for _, ln := range s.pending {
		if bytes.HasSuffix(ln, []byte("\r\n")) {
			eol = "\r\n"
		}
		trimmed := strings.TrimRight(string(ln), "\r\n")
		if val, ok := strings.CutPrefix(trimmed, "data:"); ok {
			dataParts = append(dataParts, strings.TrimPrefix(val, " "))
			continue
		}
		otherLines = append(otherLines, ln)
	}
	s.pending = nil
	s.pendingBytes = 0
	s.sawEndpoint = false
	if len(dataParts) == 0 {
		for _, ln := range otherLines {
			s.out.Write(ln)
		}
		s.out.Write(blank)
		return nil
	}
	rewritten, err := rewriteSSEEndpointURL(strings.Join(dataParts, "\n"), s.baseURL, s.instanceID, s.mcpID, s.sign)
	if err != nil {
		if s.onReject != nil {
			s.onReject()
		}
		return err
	}
	for _, ln := range otherLines {
		s.out.Write(ln)
	}
	s.out.WriteString("data: ")
	s.out.WriteString(rewritten)
	s.out.WriteString(eol)
	s.out.Write(blank)
	return nil
}
