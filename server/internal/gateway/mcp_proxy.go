package gateway

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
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
			for _, h := range append(placeholderHeaders, internalHeaders...) {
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

const (
	mcpProbeInitBody     = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"opengent-probe","version":"1.0"}}}`
	mcpProbeMaxBodyBytes = 64 << 10
)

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
	if up.BuiltinWebSearch != nil {
		return p.probeBuiltinWebSearch(ctx, up)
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
	applyMCPUpstreamHeaders(req.Header, up.Headers)
	client := &http.Client{
		Transport:     p.mcpTransport(),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		switch {
		case errors.Is(err, egress.ErrForbiddenDestination):
			return done(domain.MCPProxyErrorForbiddenAddress, 0)
		case errors.Is(ctx.Err(), context.DeadlineExceeded) || classifyMCPTransportError(err) == domain.MCPProxyErrorTimeout:
			return done(domain.MCPProxyErrorTimeout, 0)
		default:
			return done(domain.MCPProxyErrorUpstreamUnreachable, 0)
		}
	}
	defer func() { _ = resp.Body.Close() }()
	// 拒绝 1xx 且不读正文：Go net/http 的 101 响应体脱离 req.Context，读取会永久阻塞泄漏 Socket。
	if resp.StatusCode < 200 {
		return done(domain.MCPProxyErrorUpstreamHTTP, resp.StatusCode)
	}
	ct := resp.Header.Get("Content-Type")
	eventStream := isEventStream(ct)
	var (
		bodyBytes   int64
		bodyReadErr error
	)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && transport != "sse" && !eventStream && isJSONMediaType(ct) {
		bodyBytes, bodyReadErr = io.Copy(io.Discard, io.LimitReader(resp.Body, mcpProbeMaxBodyBytes+1))
	}
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		if transport == "sse" {
			if !eventStream {
				return done(domain.MCPProxyErrorUpstreamHTTP, resp.StatusCode)
			}
			tools, truncated := p.probeMCPSSETools(ctx, client, up, resp.Body)
			res := done("", resp.StatusCode)
			res.Tools = tools
			res.ToolsTruncated = truncated
			return res
		}
		if !isJSONMediaType(ct) && !eventStream {
			return done(domain.MCPProxyErrorUpstreamHTTP, resp.StatusCode)
		}
		if !eventStream && bodyReadErr != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) || classifyMCPTransportError(bodyReadErr) == domain.MCPProxyErrorTimeout {
				return done(domain.MCPProxyErrorTimeout, resp.StatusCode)
			}
			return done(domain.MCPProxyErrorUpstreamUnreachable, resp.StatusCode)
		}
		if !eventStream && bodyBytes > mcpProbeMaxBodyBytes {
			return done(domain.MCPProxyErrorUpstreamHTTP, resp.StatusCode)
		}
		sessionID := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id"))
		tools, truncated := p.probeMCPStreamableTools(ctx, client, up, sessionID)
		res := done("", resp.StatusCode)
		res.Tools = tools
		res.ToolsTruncated = truncated
		return res
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return done(domain.MCPProxyErrorAuth, resp.StatusCode)
	case resp.StatusCode == http.StatusTooManyRequests:
		return done(domain.MCPProxyErrorRateLimited, resp.StatusCode)
	default:
		return done(domain.MCPProxyErrorUpstreamHTTP, resp.StatusCode)
	}
}

func isEventStream(contentType string) bool {
	mt, _, err := mime.ParseMediaType(contentType)
	return err == nil && strings.EqualFold(mt, "text/event-stream")
}

func isJSONMediaType(contentType string) bool {
	mt, _, err := mime.ParseMediaType(contentType)
	return err == nil && strings.EqualFold(mt, "application/json")
}

type errTrackingReadCloser struct {
	io.ReadCloser
	onReadErr func(error)
}

func (e *errTrackingReadCloser) Read(p []byte) (int, error) {
	n, err := e.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && e.onReadErr != nil {
		e.onReadErr(err)
	}
	return n, err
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

// 仅允许同源、无凭据、无路径穿越的 endpoint，并对原始转义路径签名以防跨源 SSRF 与任意路径探测。
func rewriteSSEEndpointURL(rawData string, baseURL *url.URL, instanceID, mcpID string, sign func(instanceID, mcpID, rawEscaped, rawQuery string) string) (string, error) {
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
	var rawEscaped string
	switch {
	case ref.IsAbs() || ref.Host != "" || strings.HasPrefix(ref.EscapedPath(), "/"):
		rawEscaped = ref.EscapedPath()
		if rawEscaped == "" {
			rawEscaped = "/"
		}
	case ref.EscapedPath() == "":
		rawEscaped = baseURL.EscapedPath()
		if rawEscaped == "" {
			rawEscaped = "/"
		}
	default:
		baseEsc := baseURL.EscapedPath()
		baseDir := "/"
		if idx := strings.LastIndexByte(baseEsc, '/'); idx >= 0 {
			baseDir = baseEsc[:idx+1]
		}
		rawEscaped = baseDir + ref.EscapedPath()
	}
	if !strings.HasPrefix(rawEscaped, "/") || !safeEscapedSubPath(rawEscaped) {
		return "", errCrossOriginMCPEndpoint
	}
	decodedPath, err := url.PathUnescape(rawEscaped)
	if err != nil || !safeSubSegments(strings.TrimPrefix(decodedPath, "/")) {
		return "", errCrossOriginMCPEndpoint
	}
	sig := sign(instanceID, mcpID, rawEscaped, resolved.RawQuery)
	rewritten := fmt.Sprintf("/mcp/%s/%s%s%s", mcpID, mcpSSEEndpointPrefix, sig, rawEscaped)
	if resolved.RawQuery != "" {
		rewritten += "?" + resolved.RawQuery
	}
	return rewritten, nil
}

func classifyMCPTransportError(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, egress.ErrForbiddenDestination):
		return domain.MCPProxyErrorForbiddenAddress
	case errors.Is(err, errUnsupportedSSEEncoding):
		return "unsupported_encoding"
	case errors.Is(err, context.DeadlineExceeded):
		return domain.MCPProxyErrorTimeout
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return domain.MCPProxyErrorTimeout
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "dns_error"
	}
	var tlsRecordErr tls.RecordHeaderError
	var unknownAuthErr x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var certInvalidErr x509.CertificateInvalidError
	if errors.As(err, &tlsRecordErr) || errors.As(err, &unknownAuthErr) || errors.As(err, &hostErr) || errors.As(err, &certInvalidErr) {
		return "tls_error"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return "connection_error"
	}
	return domain.MCPProxyErrorUpstreamUnreachable
}

type gzipReadCloser struct {
	gr         *gzip.Reader
	underlying io.ReadCloser
}

func (g *gzipReadCloser) Read(p []byte) (int, error) { return g.gr.Read(p) }

func (g *gzipReadCloser) Close() error {
	return errors.Join(g.gr.Close(), g.underlying.Close())
}

// 仅放行无编码/单一 identity/单一 gzip，链式或未知编码 fail-closed 拒绝，防压缩绕过 SSE 改写。
func decodeSSEBody(resp *http.Response) (io.ReadCloser, error) {
	var encodings []string
	for _, hdr := range resp.Header.Values("Content-Encoding") {
		for _, tok := range strings.Split(hdr, ",") {
			enc := strings.ToLower(strings.TrimSpace(tok))
			if enc == "" {
				continue
			}
			encodings = append(encodings, enc)
		}
	}
	if len(encodings) == 0 || (len(encodings) == 1 && encodings[0] == "identity") {
		return resp.Body, nil
	}
	if len(encodings) == 1 && encodings[0] == "gzip" {
		gr, err := gzip.NewReader(resp.Body)
		if err != nil {
			_ = resp.Body.Close()
			return nil, errUnsupportedSSEEncoding
		}
		resp.Header.Del("Content-Encoding")
		resp.Uncompressed = true
		return &gzipReadCloser{gr: gr, underlying: resp.Body}, nil
	}
	_ = resp.Body.Close()
	return nil, errUnsupportedSSEEncoding
}

var (
	sseLFBytes       = []byte("\n")
	sseCRLFBytes     = []byte("\r\n")
	sseCRBytes       = []byte("\r")
	sseBOMBytes      = []byte{0xEF, 0xBB, 0xBF}
	sseFieldEvent    = []byte("event")
	sseFieldData     = []byte("data")
	sseEventEndpoint = []byte("endpoint")
)

func trimSSELineEnd(line []byte) []byte {
	for len(line) > 0 && (line[len(line)-1] == '\n' || line[len(line)-1] == '\r') {
		line = line[:len(line)-1]
	}
	return line
}

func parseSSEFieldBytes(line []byte) (name, value []byte, ok bool) {
	if len(line) == 0 || line[0] == ':' {
		return nil, nil, false
	}
	if idx := bytes.IndexByte(line, ':'); idx >= 0 {
		val := line[idx+1:]
		if len(val) > 0 && val[0] == ' ' {
			val = val[1:]
		}
		return line[:idx], val, true
	}
	return line, nil, true
}

func indexCRLF(b []byte) int {
	nl := bytes.IndexByte(b, '\n')
	if nl >= 0 {
		if cr := bytes.IndexByte(b[:nl], '\r'); cr >= 0 {
			return cr
		}
		return nl
	}
	return bytes.IndexByte(b, '\r')
}

// 按 WHATWG EventSource 流式改写 event: endpoint：块内末个 event 生效；超 8 KiB 非 endpoint 块直通，
// 直通期间行首再遇 event: endpoint 则 fail-closed 断流。
type sseEndpointRewriter struct {
	src        io.ReadCloser
	br         *bufio.Reader
	baseURL    *url.URL
	instanceID string
	mcpID      string
	sign       func(instanceID, mcpID, cleanPath, rawQuery string) string
	onReject   func()

	out              bytes.Buffer
	lineBuf          []byte
	pendingBuf       []byte
	pendingEnds      []int
	pendingBytes     int
	eventType        string
	blockPassthrough bool
	inLongLine       bool
	pendingCR        bool
	started          bool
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
		br:         bufio.NewReaderSize(src, maxSSELineChunk),
		baseURL:    baseURL,
		instanceID: instanceID,
		mcpID:      mcpID,
		sign:       sign,
		onReject:   onReject,
	}
}

func (s *sseEndpointRewriter) Close() error { return s.src.Close() }

func (s *sseEndpointRewriter) reject() error {
	if s.onReject != nil {
		s.onReject()
	}
	return errCrossOriginMCPEndpoint
}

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

func (s *sseEndpointRewriter) resetPending() {
	s.pendingBuf = s.pendingBuf[:0]
	s.pendingEnds = s.pendingEnds[:0]
	s.pendingBytes = 0
	s.eventType = ""
}

func (s *sseEndpointRewriter) flushPending() {
	if len(s.pendingBuf) > 0 {
		s.out.Write(s.pendingBuf)
	}
	s.resetPending()
}

// 遇 \r 立即返回不预读下一字节（防开放 SSE 流卡在独立 \r），可选的后续 \n 留给下次读取经 crTrailLF 续接。
func (s *sseEndpointRewriter) readSSELine() (chunk []byte, hitLimit, crTrailLF bool, err error) {
	out := s.lineBuf[:0]
	if s.pendingCR {
		b, rerr := s.br.ReadByte()
		if rerr != nil {
			s.lineBuf = out
			return nil, false, false, rerr
		}
		s.pendingCR = false
		if b == '\n' {
			s.lineBuf = out
			return sseLFBytes, false, true, nil
		}
		out = append(out, b)
		if b == '\r' {
			s.pendingCR = true
			s.lineBuf = out
			return out, false, false, nil
		}
	}
	for len(out) < maxSSELineChunk {
		avail := s.br.Buffered()
		if avail == 0 {
			if _, perr := s.br.Peek(1); perr != nil {
				s.lineBuf = out
				return out, false, false, perr
			}
			avail = s.br.Buffered()
		}
		need := maxSSELineChunk - len(out)
		if avail > need {
			avail = need
		}
		buf, _ := s.br.Peek(avail)
		if idx := indexCRLF(buf); idx >= 0 {
			end := idx + 1
			isCR := buf[idx] == '\r'
			_, _ = s.br.Discard(end)
			if isCR {
				s.pendingCR = true
			}
			if len(out) == 0 {
				s.lineBuf = out
				return buf[:end], false, false, nil
			}
			out = append(out, buf[:end]...)
			s.lineBuf = out
			return out, false, false, nil
		}
		_, _ = s.br.Discard(len(buf))
		if len(out) == 0 && len(buf) == maxSSELineChunk {
			s.lineBuf = out
			return buf, true, false, nil
		}
		out = append(out, buf...)
	}
	s.lineBuf = out
	return out, true, false, nil
}

func (s *sseEndpointRewriter) pump() error {
	chunk, hitLimit, crTrailLF, err := s.readSSELine()
	if crTrailLF {
		// 紧随上一行 \r 之后的 \n 是 CRLF 的后半部分：既不是新行也不是空行。
		if len(s.pendingEnds) > 0 {
			s.pendingBuf = append(s.pendingBuf, '\n')
			s.pendingEnds[len(s.pendingEnds)-1]++
			s.pendingBytes++
		} else {
			s.out.WriteByte('\n')
		}
		return nil
	}
	if len(chunk) > 0 {
		if !s.started {
			s.started = true
			// 忽略流首单个 UTF-8 BOM，防借 BOM 绕过 event: endpoint 识别。
			chunk = bytes.TrimPrefix(chunk, sseBOMBytes)
		}
		if len(chunk) > 0 {
			if perr := s.processChunk(chunk, hitLimit); perr != nil {
				return perr
			}
		}
	}
	if err != nil {
		if errors.Is(err, io.EOF) {
			if len(s.pendingEnds) > 0 {
				if s.eventType == "endpoint" {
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

func isSSEBlankLine(line []byte) bool {
	return (len(line) == 1 && (line[0] == '\n' || line[0] == '\r')) ||
		(len(line) == 2 && line[0] == '\r' && line[1] == '\n')
}

func (s *sseEndpointRewriter) processChunk(chunk []byte, hitLimit bool) error {
	atLineStart := !s.inLongLine
	s.inLongLine = hitLimit
	isBlank := atLineStart && !hitLimit && isSSEBlankLine(chunk)

	if s.blockPassthrough {
		if isBlank {
			s.out.Write(chunk)
			s.blockPassthrough = false
			s.eventType = ""
			return nil
		}
		if atLineStart && !hitLimit {
			if name, val, ok := parseSSEFieldBytes(trimSSELineEnd(chunk)); ok && bytes.Equal(name, sseFieldEvent) && bytes.Equal(val, sseEventEndpoint) {
				return s.reject()
			}
		}
		s.out.Write(chunk)
		return nil
	}

	if isBlank {
		if s.eventType == "endpoint" {
			return s.emitEndpointBlock(chunk)
		}
		s.flushPending()
		s.out.Write(chunk)
		return nil
	}
	if hitLimit {
		if s.eventType == "endpoint" {
			return s.reject()
		}
		s.flushPending()
		s.blockPassthrough = true
		s.out.Write(chunk)
		return nil
	}
	if len(s.pendingEnds) == 0 && len(chunk) > 0 && chunk[0] == ':' {
		// SSE 保活注释行立即刷出，不在缓冲区滞留。
		s.out.Write(chunk)
		return nil
	}
	if name, val, ok := parseSSEFieldBytes(trimSSELineEnd(chunk)); ok && bytes.Equal(name, sseFieldEvent) {
		if bytes.Equal(val, sseEventEndpoint) {
			s.eventType = "endpoint"
		} else {
			s.eventType = ""
		}
	}
	if s.pendingBytes+len(chunk) > maxSSEEndpointBlockBytes {
		if s.eventType == "endpoint" {
			return s.reject()
		}
		s.flushPending()
		s.blockPassthrough = true
		s.out.Write(chunk)
		return nil
	}
	s.pendingBuf = append(s.pendingBuf, chunk...)
	s.pendingEnds = append(s.pendingEnds, len(s.pendingBuf))
	s.pendingBytes += len(chunk)
	return nil
}

func (s *sseEndpointRewriter) emitEndpointBlock(blank []byte) error {
	var dataParts []string
	type span struct{ start, end int }
	var otherSpans []span
	eol := "\n"
	start := 0
	for _, end := range s.pendingEnds {
		ln := s.pendingBuf[start:end]
		switch {
		case bytes.HasSuffix(ln, sseCRLFBytes):
			eol = "\r\n"
		case bytes.HasSuffix(ln, sseCRBytes):
			eol = "\r"
		case bytes.HasSuffix(ln, sseLFBytes):
			eol = "\n"
		}
		if name, val, ok := parseSSEFieldBytes(trimSSELineEnd(ln)); ok && bytes.Equal(name, sseFieldData) {
			dataParts = append(dataParts, string(val))
		} else {
			otherSpans = append(otherSpans, span{start: start, end: end})
		}
		start = end
	}
	// 结束空行以 \n 开头时，改写行不能以独立 \r 结尾，否则合并成单个 CRLF 丢失空行。
	if bytes.HasPrefix(blank, sseLFBytes) && eol == "\r" {
		eol = "\n"
	}
	if len(dataParts) == 0 {
		for i, sp := range otherSpans {
			ln := s.pendingBuf[sp.start:sp.end]
			if i == len(otherSpans)-1 && bytes.HasPrefix(blank, sseLFBytes) && bytes.HasSuffix(ln, sseCRBytes) && !bytes.HasSuffix(ln, sseCRLFBytes) {
				s.out.Write(ln[:len(ln)-1])
				s.out.WriteByte('\n')
				continue
			}
			s.out.Write(ln)
		}
		s.out.Write(blank)
		s.resetPending()
		return nil
	}
	rewritten, err := rewriteSSEEndpointURL(strings.Join(dataParts, "\n"), s.baseURL, s.instanceID, s.mcpID, s.sign)
	if err != nil {
		s.resetPending()
		return s.reject()
	}
	for _, sp := range otherSpans {
		s.out.Write(s.pendingBuf[sp.start:sp.end])
	}
	s.out.WriteString("data: ")
	s.out.WriteString(rewritten)
	s.out.WriteString(eol)
	s.out.Write(blank)
	s.resetPending()
	return nil
}
