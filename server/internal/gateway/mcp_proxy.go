package gateway

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

// 控制面内部 mTLS 探测端点：仅内存解密密钥，严禁回显上游正文。
const MCPProxyTestPath = "/internal/mcp-proxy/test"

const MCPTestTimeout = 10 * time.Second

const (
	mcpSSEEndpointPrefix     = "__ep/"
	maxSSEEndpointBlockBytes = 8 << 10
	maxSSELineChunk          = 16 << 10
	mcpSSEKeyLabel           = "opengent-mcp-sse-endpoint-v1"
	forbiddenMCPAddressMsg   = "remote MCP server address is not allowed: private, loopback, link-local, and cloud metadata destinations are blocked"
)

var ErrMCPServerNotFound = errors.New("mcp server not found")

var ErrMCPMissingSecret = errors.New("mcp server referenced secret unavailable")

var (
	errCrossOriginMCPEndpoint = errors.New("upstream SSE endpoint points to a different origin or invalid path")
	errUnsupportedSSEEncoding = errors.New("upstream SSE response uses an unsupported content encoding")
	errUpstreamMCPRedirect    = errors.New("upstream MCP server returned a redirect")
	errUpstreamMCPUpgrade     = errors.New("upstream MCP server returned protocol upgrade")
)

type MCPMethodNotAllowedError struct {
	Allow string
}

func (e *MCPMethodNotAllowedError) Error() string { return "mcp proxy method not allowed" }

// 先校验传输方式与 HTTP 方法，拒绝前不解密密钥。
type MCPMethodProxyResolver interface {
	ResolveMCPForMethod(ctx context.Context, instanceID, certSerial, mcpID, method string, isSSEEndpoint bool) (MCPUpstream, error)
}

// Value 可能为明文密钥，仅驻留请求内存且严禁记录。
type MCPHeader struct {
	Name  string
	Value string
}

type MCPUpstream struct {
	TenantID      string
	ProjectID     string
	UserID        string
	MCPServerID   string
	MCPServerName string
	ConfigVersion int32
	Transport     string
	// 仅 Authorized=true 时在 405 Allow 头暴露传输方法，防跨项目元数据泄露。
	Authorized       bool
	BaseURL          *url.URL
	Headers          []MCPHeader
	DisabledTools    []string
	BuiltinWebSearch *MCPBuiltinWebSearchUpstream
}

// 仅含元数据审计字段，严禁包含正文、工具参数、URL 或请求头值。
type MCPProxyEvent struct {
	ID            string
	TenantID      string
	ProjectID     string
	UserID        string
	InstanceID    string
	MCPServerID   string
	MCPServerName string
	ConfigVersion int32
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

type MCPProxyResolver interface {
	ResolveMCP(ctx context.Context, instanceID, certSerial, mcpID string) (MCPUpstream, error)
}

type MCPAttributionResolver interface {
	ResolveMCPAttribution(ctx context.Context, instanceID, certSerial, mcpID string) (MCPUpstream, error)
}

type MCPProxyUsageSink interface {
	RecordMCPProxyRequest(ctx context.Context, event MCPProxyEvent) error
}

type MCPProbeRequest struct {
	TenantID    string `json:"tenant_id"`
	MCPServerID string `json:"mcp_server_id"`
}

type MCPProbeResult struct {
	OK             bool             `json:"ok"`
	ErrorClass     string           `json:"error_class,omitempty"`
	Transport      string           `json:"transport"`
	StatusCode     int              `json:"status_code,omitempty"`
	LatencyMS      int64            `json:"latency_ms"`
	CheckedAt      time.Time        `json:"checked_at"`
	Tools          []MCPToolSummary `json:"tools,omitempty"`
	ToolsTruncated bool             `json:"tools_truncated,omitempty"`
}

type MCPProbeResolver interface {
	MCPServerProbe(ctx context.Context, tenantID, mcpID string) (MCPUpstream, error)
}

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

func (p *CredentialProxy) signSSEEndpoint(instanceID, mcpID, upstreamOrigin string, configVersion int32, cleanPath, rawQuery string) string {
	mac := hmac.New(sha256.New, p.sseEndpointKey())
	_, _ = mac.Write([]byte(instanceID))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(mcpID))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(upstreamOrigin))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(strconv.FormatInt(int64(configVersion), 10)))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(cleanPath))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(rawQuery))
	sum := mac.Sum(nil)
	return base64.RawURLEncoding.EncodeToString(sum[:16])
}

func (p *CredentialProxy) verifySSEEndpoint(instanceID, mcpID, upstreamOrigin string, configVersion int32, cleanPath, rawQuery, sig string) bool {
	if sig == "" || upstreamOrigin == "" {
		return false
	}
	want := p.signSSEEndpoint(instanceID, mcpID, upstreamOrigin, configVersion, cleanPath, rawQuery)
	return hmac.Equal([]byte(sig), []byte(want))
}

func canonicalOrigin(u *url.URL) string {
	scheme, hostPort, ok := normalizedOrigin(u)
	if !ok {
		return ""
	}
	return scheme + "://" + hostPort
}

func (p *CredentialProxy) checkMCPURL(u *url.URL) error {
	if u == nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return egress.ErrForbiddenDestination
	}
	if egress.CheckURL(u) != nil {
		return egress.ErrForbiddenDestination
	}
	host := u.Hostname()
	if egress.IsPrivateHost(host) {
		if p.AllowLoopbackMCP {
			if a, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil && a.IsLoopback() {
				return nil
			}
		}
		return egress.ErrForbiddenDestination
	}
	return nil
}

// 过滤逐跳、升级与帧边界头，防异常配置回填 Connection/Upgrade。
func applyMCPUpstreamHeaders(dst http.Header, headers []MCPHeader) {
	for _, h := range headers {
		if domain.IsForbiddenMCPHeader(h.Name) {
			continue
		}
		dst.Del(h.Name)
	}
	for _, h := range headers {
		if domain.IsForbiddenMCPHeader(h.Name) {
			continue
		}
		dst.Set(h.Name, h.Value)
	}
	dst.Del("Connection")
	dst.Del("Upgrade")
}

func (p *CredentialProxy) serveMCPProxy(w http.ResponseWriter, r *http.Request, instanceID, serial, rest string) {
	mcpID, subPath, hasSlash := strings.Cut(rest, "/")
	if !ids.Valid(ids.MCPServer, mcpID) {
		p.Logger.WarnContext(r.Context(), "mcp proxy rejected invalid server id",
			"instance_id", instanceID, "error_class", domain.MCPProxyErrorBadRequest)
		http.Error(w, "invalid mcp server id", http.StatusBadRequest)
		return
	}
	start := time.Now()
	if p.Limiter != nil {
		if allowed, retry := p.Limiter.Allow("mcp:" + instanceID); !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
			http.Error(w, "too many mcp proxy requests from this instance", http.StatusTooManyRequests)
			p.recordMCPRateLimited(r, instanceID, serial, mcpID, start)
			return
		}
	}
	isSSEEndpoint := hasSlash && strings.HasPrefix(subPath, mcpSSEEndpointPrefix)
	if isSSEEndpoint && r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		p.recordMCPRejected(r, instanceID, serial, mcpID, start, http.StatusMethodNotAllowed, domain.MCPProxyStatusDenied, domain.MCPProxyErrorBadRequest)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost && r.Method != http.MethodDelete {
		p.rejectMCPDisallowedMethod(w, r, instanceID, serial, mcpID, start)
		return
	}
	var (
		up  MCPUpstream
		err error
	)
	if mr, ok := p.MCPProxy.(MCPMethodProxyResolver); ok {
		up, err = mr.ResolveMCPForMethod(r.Context(), instanceID, serial, mcpID, r.Method, isSSEEndpoint)
	} else {
		up, err = p.MCPProxy.ResolveMCP(r.Context(), instanceID, serial, mcpID)
	}
	var methodErr *MCPMethodNotAllowedError
	if errors.As(err, &methodErr) {
		if methodErr.Allow != "" {
			w.Header().Set("Allow", methodErr.Allow)
		}
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		p.recordMCPRequest(r, up, instanceID, mcpID, start, http.StatusMethodNotAllowed, domain.MCPProxyStatusDenied, domain.MCPProxyErrorBadRequest, 0, 0)
		return
	}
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
	if allowed, allowHdr := domain.MCPProxyMethodAllowed(up.Transport, isSSEEndpoint, r.Method); !allowed {
		if allowHdr != "" {
			w.Header().Set("Allow", allowHdr)
		}
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		p.recordMCPRequest(r, up, instanceID, mcpID, start, http.StatusMethodNotAllowed, domain.MCPProxyStatusDenied, domain.MCPProxyErrorBadRequest, 0, 0)
		return
	}
	if up.BuiltinWebSearch != nil {
		p.serveBuiltinWebSearchMCP(w, r, up, instanceID, mcpID, start)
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

	var isToolsListReq bool
	if len(up.DisabledTools) > 0 && r.Method == http.MethodPost && r.Body != nil {
		if enc := strings.TrimSpace(r.Header.Get("Content-Encoding")); enc != "" && !strings.EqualFold(enc, "identity") {
			cw := &countingWriter{ResponseWriter: w, status: http.StatusUnsupportedMediaType}
			http.Error(cw, "compressed MCP request body is not allowed when disabled_tools is enabled", http.StatusUnsupportedMediaType)
			p.recordMCPRequest(r, up, instanceID, mcpID, start, cw.status, domain.MCPProxyStatusDenied, domain.MCPProxyErrorForbiddenTool, 0, cw.n)
			return
		}
		rawReq, rerr := io.ReadAll(io.LimitReader(r.Body, mcpCallPeekMaxBytes+1))
		_ = r.Body.Close()
		if rerr != nil {
			cw := &countingWriter{ResponseWriter: w, status: http.StatusBadRequest}
			http.Error(cw, "failed to read MCP request body", http.StatusBadRequest)
			p.recordMCPRequest(r, up, instanceID, mcpID, start, cw.status, domain.MCPProxyStatusFailed, domain.MCPProxyErrorForbiddenTool, int64(len(rawReq)), cw.n)
			return
		}
		if len(rawReq) > mcpCallPeekMaxBytes {
			cw := &countingWriter{ResponseWriter: w, status: http.StatusRequestEntityTooLarge}
			http.Error(cw, "MCP request body exceeds inspection limit", http.StatusRequestEntityTooLarge)
			p.recordMCPRequest(r, up, instanceID, mcpID, start, cw.status, domain.MCPProxyStatusDenied, domain.MCPProxyErrorForbiddenTool, int64(len(rawReq)), cw.n)
			return
		}
		blocked, blockedID, isList, invalid := inspectMCPRequestBody(rawReq, up.DisabledTools)
		isToolsListReq = isList
		if invalid {
			cw := &countingWriter{ResponseWriter: w, status: http.StatusOK}
			writeJSONRPCError(cw, nil, -32700, "invalid JSON-RPC request")
			p.recordMCPRequest(r, up, instanceID, mcpID, start, cw.status, domain.MCPProxyStatusDenied, domain.MCPProxyErrorForbiddenTool, int64(len(rawReq)), cw.n)
			return
		}
		if blocked {
			cw := &countingWriter{ResponseWriter: w, status: http.StatusOK}
			writeJSONRPCError(cw, blockedID, -32601, mcpDisabledToolRPCReason)
			p.recordMCPRequest(r, up, instanceID, mcpID, start, cw.status, domain.MCPProxyStatusDenied, domain.MCPProxyErrorForbiddenTool, int64(len(rawReq)), cw.n)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(rawReq))
		r.ContentLength = int64(len(rawReq))
	}

	cw := &countingWriter{ResponseWriter: w, status: http.StatusOK}
	var (
		proxyFailed     bool
		proxyTimeout    bool
		forbidden       bool
		crossOriginSSE  bool
		redirectBlocked bool
		upstreamBodyErr error
	)
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = target
			pr.Out.Host = target.Host
			for _, h := range strippedProxyHeaders {
				pr.Out.Header.Del(h)
			}
			pr.Out.Header.Del("Cookie")
			pr.Out.Header.Del("X-OpenGent-Authorization")
			// 剥离升级头，禁止沙箱借 MCP HTTP 代理升级为 WS/原始 TCP 隧道。
			pr.Out.Header.Del("Connection")
			pr.Out.Header.Del("Upgrade")
			applyMCPUpstreamHeaders(pr.Out.Header, up.Headers)
			if up.Transport == "sse" || len(up.DisabledTools) > 0 {
				// 强制未压缩响应，防止压缩编码绕过 SSE endpoint 改写或 disabled_tools 过滤。
				pr.Out.Header.Set("Accept-Encoding", "identity")
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			// 拒绝 1xx（如 101）并立即关闭连接，防止 ReverseProxy 包装响应体导致上游 TLS Socket 泄漏。
			if resp.StatusCode < 200 {
				_ = resp.Body.Close()
				return errUpstreamMCPUpgrade
			}
			// 禁止透传 3xx/Location 并立即关闭响应体，防止慢速重定向正文阻塞请求与审计。
			if resp.StatusCode >= 300 && resp.StatusCode < 400 {
				_ = resp.Body.Close()
				return errUpstreamMCPRedirect
			}
			if up.Transport == "sse" && resp.StatusCode >= 200 && resp.StatusCode < 300 && isEventStream(resp.Header.Get("Content-Type")) {
				decoded, err := decodeSSEBody(resp)
				if err != nil {
					return err
				}
				upstreamOrigin := canonicalOrigin(up.BaseURL)
				resp.Body = newSSEEndpointRewriter(decoded, up.BaseURL, instanceID, mcpID, func(inst, id, cleanPath, rawQuery string) string {
					return p.signSSEEndpoint(inst, id, upstreamOrigin, up.ConfigVersion, cleanPath, rawQuery)
				}, func() {
					crossOriginSSE = true
					p.Logger.WarnContext(r.Context(), "rejected cross-origin SSE endpoint from remote MCP server",
						"instance_id", instanceID, "tenant_id", up.TenantID, "mcp_server_id", mcpID)
				})
				if len(up.DisabledTools) > 0 {
					resp.Body = newSSEToolsListFilter(resp.Body, up.DisabledTools)
				}
				resp.Header.Del("Content-Length")
				resp.ContentLength = -1
			} else if len(up.DisabledTools) > 0 && resp.StatusCode >= 200 && resp.StatusCode < 300 {
				respCT := resp.Header.Get("Content-Type")
				if isEventStream(respCT) {
					decoded, err := decodeSSEBody(resp)
					if err != nil {
						return err
					}
					resp.Body = newSSEToolsListFilter(decoded, up.DisabledTools)
					resp.Header.Del("Content-Length")
					resp.ContentLength = -1
				} else if isJSONMediaType(respCT) && isToolsListReq {
					decoded, err := decodeSSEBody(resp)
					if err != nil {
						return err
					}
					rawResp, rerr := io.ReadAll(io.LimitReader(decoded, mcpToolsFilterMaxBytes+1))
					_ = decoded.Close()
					if rerr != nil {
						return rerr
					}
					if len(rawResp) > mcpToolsFilterMaxBytes {
						return errMCPSSEEventTooLarge
					}
					if filtered, changed := filterMCPToolsListJSON(rawResp, up.DisabledTools); changed {
						rawResp = filtered
					}
					resp.Body = io.NopCloser(bytes.NewReader(rawResp))
					resp.Header.Del("Content-Encoding")
					resp.Header.Del("Content-Length")
					resp.ContentLength = int64(len(rawResp))
				}
			}
			resp.Body = &errTrackingReadCloser{
				ReadCloser: resp.Body,
				onReadErr: func(err error) {
					if upstreamBodyErr == nil {
						upstreamBodyErr = err
					}
				},
			}
			return nil
		},
		FlushInterval: -1,
		Transport:     p.mcpTransport(),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, egress.ErrForbiddenDestination) {
				p.Logger.WarnContext(r.Context(), "remote mcp server resolves to a forbidden destination",
					"instance_id", instanceID, "mcp_server_id", mcpID, "error_class", "forbidden_address")
				forbidden = true
				cw.Header().Set("Content-Type", "text/plain; charset=utf-8")
				cw.Header().Set("X-Content-Type-Options", "nosniff")
				cw.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(cw, forbiddenMCPAddressMsg+"\n")
				return
			}
			if errors.Is(err, errUpstreamMCPUpgrade) {
				p.Logger.WarnContext(r.Context(), "remote mcp server protocol upgrade blocked",
					"instance_id", instanceID, "mcp_server_id", mcpID, "error_class", domain.MCPProxyErrorUpstreamHTTP)
				redirectBlocked = true
				cw.Header().Set("Content-Type", "text/plain; charset=utf-8")
				cw.Header().Set("X-Content-Type-Options", "nosniff")
				cw.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(cw, "remote MCP server protocol upgrade is not allowed\n")
				return
			}
			if errors.Is(err, errUpstreamMCPRedirect) {
				p.Logger.WarnContext(r.Context(), "remote mcp server redirect blocked",
					"instance_id", instanceID, "mcp_server_id", mcpID, "error_class", domain.MCPProxyErrorUpstreamHTTP)
				redirectBlocked = true
				cw.Header().Set("Content-Type", "text/plain; charset=utf-8")
				cw.Header().Set("X-Content-Type-Options", "nosniff")
				cw.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(cw, "remote MCP server redirect is not allowed\n")
				return
			}
			proxyFailed = true
			class := classifyMCPTransportError(err)
			// 仅记录枚举错误分类，不记录 err.Error()，防止畸形上游头或 *url.Error 泄露上游文本或查询串。
			p.Logger.WarnContext(r.Context(), "remote mcp server unreachable",
				"instance_id", instanceID, "mcp_server_id", mcpID, "error_class", class)
			if class == domain.MCPProxyErrorTimeout {
				proxyTimeout = true
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			}
			w.WriteHeader(http.StatusBadGateway)
		},
		// 禁用 ReverseProxy 原始错误日志，避免输出上游 URL 或查询参数。
		ErrorLog: log.New(io.Discard, "", 0),
	}
	body := &countingReader{ReadCloser: r.Body}
	r.Body = body
	defer func() {
		v := recover()
		clientGone := r.Context().Err() != nil || errors.Is(upstreamBodyErr, context.Canceled)
		upstreamStreamErr := upstreamBodyErr != nil && !clientGone && !crossOriginSSE
		outcome, errClass := domain.MCPProxyOutcome(cw.status, proxyFailed, upstreamStreamErr, v != nil, clientGone)
		if upstreamStreamErr && classifyMCPTransportError(upstreamBodyErr) == domain.MCPProxyErrorTimeout {
			errClass = domain.MCPProxyErrorTimeout
		}
		if proxyTimeout && !clientGone {
			outcome, errClass = domain.MCPProxyStatusFailed, domain.MCPProxyErrorTimeout
		}
		if redirectBlocked {
			outcome, errClass = domain.MCPProxyStatusUpstreamError, domain.MCPProxyErrorUpstreamHTTP
		}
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

const (
	mcpRateLimitAuditWindow     = 15 * time.Second
	mcpRateLimitAuditMaxEntries = 4096
)

// 同实例同 MCP 在时间窗内合并 429 审计写入，防止恶意实例借 429 洪水耗尽数据库写连接与磁盘。
func (p *CredentialProxy) shouldAuditMCPRateLimit(instanceID, mcpID string) bool {
	now := p.now()
	key := instanceID + "\x00" + mcpID
	p.mcpRLAuditMu.Lock()
	defer p.mcpRLAuditMu.Unlock()
	if p.mcpRLAudit == nil {
		p.mcpRLAudit = make(map[string]time.Time)
	}
	if last, ok := p.mcpRLAudit[key]; ok && now.Sub(last) < mcpRateLimitAuditWindow {
		return false
	}
	if len(p.mcpRLAudit) >= mcpRateLimitAuditMaxEntries {
		for k, ts := range p.mcpRLAudit {
			if now.Sub(ts) >= mcpRateLimitAuditWindow {
				delete(p.mcpRLAudit, k)
			}
		}
		if len(p.mcpRLAudit) >= mcpRateLimitAuditMaxEntries {
			clear(p.mcpRLAudit)
		}
	}
	p.mcpRLAudit[key] = now
	return true
}

func (p *CredentialProxy) recordMCPRateLimited(r *http.Request, instanceID, serial, mcpID string, start time.Time) {
	if !p.shouldAuditMCPRateLimit(instanceID, mcpID) {
		return
	}
	p.recordMCPRejected(r, instanceID, serial, mcpID, start, http.StatusTooManyRequests, domain.MCPProxyStatusDenied, domain.MCPProxyErrorRateLimited)
}

func (p *CredentialProxy) rejectMCPDisallowedMethod(w http.ResponseWriter, r *http.Request, instanceID, serial, mcpID string, start time.Time) {
	totalBudget := p.usageTimeout()
	lookupBudget := max(totalBudget/2, time.Millisecond)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), totalBudget)
	defer cancel()
	lookupCtx, lookupCancel := context.WithTimeout(ctx, lookupBudget)
	defer lookupCancel()
	up, hasResolver, err := p.resolveMCPAttributionForRejection(lookupCtx, instanceID, serial, mcpID)
	allowHdr := "GET, POST, DELETE"
	if err == nil && up.Authorized && up.Transport != "" {
		if _, hdr := domain.MCPProxyMethodAllowed(up.Transport, false, r.Method); hdr != "" {
			allowHdr = hdr
		}
	}
	w.Header().Set("Allow", allowHdr)
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	if p.MCPUsage == nil {
		return
	}
	if !hasResolver {
		p.Logger.WarnContext(ctx, "mcp proxy early rejection skipped audit: no attribution resolver configured",
			"instance_id", instanceID, "mcp_server_id", mcpID, "status", http.StatusMethodNotAllowed)
		return
	}
	if err != nil && !errors.Is(err, ErrCredentialDenied) {
		p.Logger.WarnContext(ctx, "resolve mcp proxy attribution for rejected request",
			"instance_id", instanceID, "mcp_server_id", mcpID, "status", http.StatusMethodNotAllowed, "error", err)
	}
	if up.TenantID == "" || up.ProjectID == "" || up.UserID == "" {
		p.Logger.WarnContext(ctx, "mcp proxy early rejection skipped audit: incomplete caller attribution",
			"instance_id", instanceID, "mcp_server_id", mcpID, "status", http.StatusMethodNotAllowed)
		return
	}
	p.recordMCPRequestWithContext(ctx, r, up, instanceID, mcpID, start, http.StatusMethodNotAllowed, domain.MCPProxyStatusDenied, domain.MCPProxyErrorBadRequest, 0, 0)
}

func (p *CredentialProxy) resolveMCPAttributionForRejection(ctx context.Context, instanceID, serial, mcpID string) (MCPUpstream, bool, error) {
	switch {
	case p.MCPProxy != nil:
		if ar, ok := p.MCPProxy.(MCPAttributionResolver); ok {
			up, err := ar.ResolveMCPAttribution(ctx, instanceID, serial, mcpID)
			return up, true, err
		}
		if p.Resolver != nil {
			caller, err := p.Resolver.ResolveCaller(ctx, instanceID, serial)
			return MCPUpstream{TenantID: caller.TenantID, ProjectID: caller.ProjectID, UserID: caller.UserID, MCPServerID: mcpID}, true, err
		}
		return MCPUpstream{}, false, nil
	case p.Resolver != nil:
		caller, err := p.Resolver.ResolveCaller(ctx, instanceID, serial)
		return MCPUpstream{TenantID: caller.TenantID, ProjectID: caller.ProjectID, UserID: caller.UserID, MCPServerID: mcpID}, true, err
	default:
		return MCPUpstream{}, false, nil
	}
}

func (p *CredentialProxy) recordMCPRejected(r *http.Request, instanceID, serial, mcpID string, start time.Time, statusCode int, outcome, errClass string) {
	if p.MCPUsage == nil {
		return
	}
	// 脱离请求取消共用总预算并为审计留保底时间；严禁回退调用会解密密钥的 ResolveMCP。
	totalBudget := p.usageTimeout()
	lookupBudget := max(totalBudget/2, time.Millisecond)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), totalBudget)
	defer cancel()
	lookupCtx, lookupCancel := context.WithTimeout(ctx, lookupBudget)
	defer lookupCancel()
	up, hasResolver, err := p.resolveMCPAttributionForRejection(lookupCtx, instanceID, serial, mcpID)
	if !hasResolver {
		p.Logger.WarnContext(ctx, "mcp proxy early rejection skipped audit: no attribution resolver configured",
			"instance_id", instanceID, "mcp_server_id", mcpID, "status", statusCode)
		return
	}
	if err != nil && !errors.Is(err, ErrCredentialDenied) {
		p.Logger.WarnContext(ctx, "resolve mcp proxy attribution for rejected request",
			"instance_id", instanceID, "mcp_server_id", mcpID, "status", statusCode, "error", err)
	}
	if up.TenantID == "" || up.ProjectID == "" || up.UserID == "" {
		p.Logger.WarnContext(ctx, "mcp proxy early rejection skipped audit: incomplete caller attribution",
			"instance_id", instanceID, "mcp_server_id", mcpID, "status", statusCode)
		return
	}
	p.recordMCPRequestWithContext(ctx, r, up, instanceID, mcpID, start, statusCode, outcome, errClass, 0, 0)
}

func (p *CredentialProxy) resolveMCPTarget(r *http.Request, up MCPUpstream, instanceID, mcpID, subPath string, hasSlash bool) (*url.URL, int, string, bool) {
	escapedAfter, ok := strings.CutPrefix(r.URL.EscapedPath(), "/mcp/"+mcpID)
	if !ok || !safeEscapedSubPath(escapedAfter) {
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
		// 从 EscapedPath 提取 sig 与目标路径，保留 %3A 与连续斜杠，与 rewriteSSEEndpointURL 签名输入严格一致。
		escSub := strings.TrimPrefix(escapedAfter, "/")
		if !strings.HasPrefix(escSub, mcpSSEEndpointPrefix) {
			return nil, http.StatusBadRequest, domain.MCPProxyErrorBadRequest, false
		}
		escRest := strings.TrimPrefix(escSub, mcpSSEEndpointPrefix)
		sig, escEpPath, _ := strings.Cut(escRest, "/")
		rawEscaped := "/" + escEpPath
		if sig == "" || !safeEscapedSubPath(rawEscaped) {
			return nil, http.StatusBadRequest, domain.MCPProxyErrorBadRequest, false
		}
		decodedPath, err := url.PathUnescape(rawEscaped)
		if err != nil || !safeSubSegments(strings.TrimPrefix(decodedPath, "/")) {
			return nil, http.StatusBadRequest, domain.MCPProxyErrorBadRequest, false
		}
		if !p.verifySSEEndpoint(instanceID, mcpID, canonicalOrigin(up.BaseURL), up.ConfigVersion, rawEscaped, r.URL.RawQuery, sig) {
			return nil, http.StatusForbidden, domain.MCPProxyErrorDenied, false
		}
		u := *up.BaseURL
		u.Path = decodedPath
		u.RawPath = rawEscaped
		u.RawQuery = r.URL.RawQuery
		u.Fragment = ""
		return &u, 0, "", true
	}
	if up.Transport == "sse" {
		return nil, http.StatusBadRequest, domain.MCPProxyErrorBadRequest, false
	}
	escapedSub := strings.TrimPrefix(escapedAfter, "/")
	target, ok := joinEscapedUnder(up.BaseURL, escapedSub)
	if !ok {
		return nil, http.StatusBadRequest, domain.MCPProxyErrorBadRequest, false
	}
	target.RawQuery = mergeRawQuery(up.BaseURL.RawQuery, r.URL.RawQuery)
	return target, 0, "", true
}

func joinEscapedUnder(base *url.URL, escapedSub string) (*url.URL, bool) {
	if !safeEscapedSubPath(escapedSub) {
		return nil, false
	}
	decodedSub, err := url.PathUnescape(escapedSub)
	if err != nil || !safeSubSegments(decodedSub) {
		return nil, false
	}
	baseEsc := strings.TrimSuffix(base.EscapedPath(), "/")
	rawEscaped := baseEsc + "/" + escapedSub
	decodedPath, err := url.PathUnescape(rawEscaped)
	if err != nil {
		return nil, false
	}
	u := *base
	u.Path = decodedPath
	u.RawPath = rawEscaped
	u.RawQuery, u.Fragment = "", ""
	return &u, true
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
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), p.usageTimeout())
	defer cancel()
	p.recordMCPRequestWithContext(ctx, r, up, instanceID, mcpID, start, statusCode, outcome, errClass, bytesIn, bytesOut)
}

func (p *CredentialProxy) recordMCPRequestWithContext(
	ctx context.Context,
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
	if transport != "streamable_http" && transport != "sse" {
		transport = "unknown"
	}
	serverID := up.MCPServerID
	if serverID == "" {
		serverID = mcpID
	}
	ev := MCPProxyEvent{
		ID:            ids.New(ids.MCPProxyRequest),
		TenantID:      up.TenantID,
		ProjectID:     up.ProjectID,
		UserID:        up.UserID,
		InstanceID:    instanceID,
		MCPServerID:   serverID,
		MCPServerName: up.MCPServerName,
		ConfigVersion: up.ConfigVersion,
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
