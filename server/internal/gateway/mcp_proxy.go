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

// MCPProxyTestPath 是控制面测试远程 MCP Server 连通性（`POST /mcp-servers/{id}:test`，D-126）时调用的 Gateway 内部端点。
// 与模型供应商测试同监听、同样只接受控制面平台组件证书；引用的密钥只在 Gateway 内存中解密，正文限量丢弃且不回显。
const MCPProxyTestPath = "/internal/mcp-proxy/test"

// MCPTestTimeout 是单次远程 MCP Server 连通性探测的上限。
const MCPTestTimeout = 10 * time.Second

const (
	mcpSSEEndpointPrefix     = "__ep/"
	maxSSEEndpointBlockBytes = 8 << 10
	maxSSELineChunk          = 16 << 10
	mcpSSEKeyLabel           = "opengent-mcp-sse-endpoint-v1"
	forbiddenMCPAddressMsg   = "remote MCP server address is not allowed: private, loopback, link-local, and cloud metadata destinations are blocked"
)

// ErrMCPServerNotFound 表示租户内没有这个远程 MCP Server（含其他租户）。
var ErrMCPServerNotFound = errors.New("mcp server not found")

// ErrMCPMissingSecret 表示远程 MCP Server 引用的密钥已删除、类型不合法或不再允许当前作用域使用。
var ErrMCPMissingSecret = errors.New("mcp server referenced secret unavailable")

var (
	errCrossOriginMCPEndpoint = errors.New("upstream SSE endpoint points to a different origin or invalid path")
	errUnsupportedSSEEncoding = errors.New("upstream SSE response uses an unsupported content encoding")
	errUpstreamMCPRedirect    = errors.New("upstream MCP server returned a redirect")
	errUpstreamMCPUpgrade     = errors.New("upstream MCP server returned protocol upgrade")
)

// MCPMethodNotAllowedError 表示客户端使用了当前远程 MCP 传输方式 / 路径形态不允许的 HTTP 方法（在解密凭据前拒绝，D-126）。
type MCPMethodNotAllowedError struct {
	Allow string
}

// Error 返回固定文案。
func (e *MCPMethodNotAllowedError) Error() string { return "mcp proxy method not allowed" }

// MCPMethodProxyResolver 在解析远程 MCP 时先按传输方式校验 HTTP 方法，拒绝时不解密任何密钥（可选实现）。
type MCPMethodProxyResolver interface {
	ResolveMCPForMethod(ctx context.Context, instanceID, certSerial, mcpID, method string, isSSEEndpoint bool) (MCPUpstream, error)
}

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
	ConfigVersion int32
	Transport     string
	// Authorized 标记该实例经完整可见性与启用态校验有权访问此 MCP（不解密密钥）；提前拒绝路径仅在 Authorized=true 时在 Allow 头反映传输专属方法，防跨项目元数据披露。
	Authorized bool
	BaseURL    *url.URL
	Headers    []MCPHeader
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

// MCPProxyResolver 按实例证书与路径中的 MCP Server ID 校验访问权并在 Gateway 内存中解密凭据（service 层实现）。
type MCPProxyResolver interface {
	ResolveMCP(ctx context.Context, instanceID, certSerial, mcpID string) (MCPUpstream, error)
}

// MCPAttributionResolver 在本地限流等提前拒绝路径中解析归属与 MCP 元数据，不解密任何密钥（可选实现）。
type MCPAttributionResolver interface {
	ResolveMCPAttribution(ctx context.Context, instanceID, certSerial, mcpID string) (MCPUpstream, error)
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

// applyMCPUpstreamHeaders 将远程 MCP 配置头写入上游请求，跳过任何逐跳/协议升级/帧边界保留头，
// 防止历史配置或异常配置向 Gateway 出站连接回填 Connection / Upgrade 等保留头（D-126）。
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

// serveMCPProxy 处理实例经 mTLS 发来的远程 MCP 代理请求（`/mcp/{mcp_id}` 与 `/mcp/{mcp_id}/{rest...}`，D-126）。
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
	// 先按路径形态与全局允许方法在解密任何密钥前拦截（SSE 签名端点仅允许 POST，其余路径按传输方式给出准确 Allow，D-126）。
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
			// 剥离 ReverseProxy 在 Rewrite 前回填的协议升级头，并在写入配置头时过滤逐跳/升级头，禁止沙箱经 MCP HTTP 代理穿透为 WebSocket / 任意原始 TCP 隧道（D-126）。
			pr.Out.Header.Del("Connection")
			pr.Out.Header.Del("Upgrade")
			// 先按配置头名（不区分大小写）删除实例发来的同名头，防止覆盖或拼接认证头，再写入真实值。
			applyMCPUpstreamHeaders(pr.Out.Header, up.Headers)
			if up.Transport == "sse" {
				// 强制向 SSE 上游请求未压缩流，防止压缩编码绕过 event: endpoint 改写与同源校验（D-126）。
				pr.Out.Header.Set("Accept-Encoding", "identity")
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			// 拒绝上游 1xx 协议升级（如 101 Switching Protocols）并立即关闭底层连接，防止 ReverseProxy 卸载连接后因 Body 包装而泄漏上游 TLS Socket（D-126）。
			if resp.StatusCode < 200 {
				_ = resp.Body.Close()
				return errUpstreamMCPUpgrade
			}
			// 禁止把上游 3xx 重定向与原始 Location 透传给实例，且立即关闭响应体（不读取重定向正文，避免慢速重定向正文拖住请求与审计记录，D-126）。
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
				resp.Header.Del("Content-Length")
				resp.ContentLength = -1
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
			// 只记录固定枚举错误分类，不记录 err.Error()：上游畸形 HTTP 响应头或 *url.Error 可能携带上游文本或查询参数（D-126）。
			p.Logger.WarnContext(r.Context(), "remote mcp server unreachable",
				"instance_id", instanceID, "mcp_server_id", mcpID, "error_class", class)
			if class == domain.MCPProxyErrorTimeout {
				proxyTimeout = true
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			}
			w.WriteHeader(http.StatusBadGateway)
		},
		// 错误与状态已由 ErrorHandler 与 defer 结构化日志记录，禁用 ReverseProxy 原始文本日志避免输出上游 URL 或查询参数（D-126）。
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

func (p *CredentialProxy) recordMCPRateLimited(r *http.Request, instanceID, serial, mcpID string, start time.Time) {
	p.recordMCPRejected(r, instanceID, serial, mcpID, start, http.StatusTooManyRequests, domain.MCPProxyStatusDenied, domain.MCPProxyErrorRateLimited)
}

// rejectMCPDisallowedMethod 在不解密任何密钥的前提下，按传输方式元数据选择精确 Allow 响应头返回 405，并共用本次归属查询落账（D-126）。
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
	// 归属查询与审计入库共用脱离客户端取消的有界总预算，并为归属查询切分更短的子超时，
	// 保证即使元数据查库超时耗尽子预算，审计写入仍保有足够预算把已取得的归属落账；严禁回退调用会解密密钥的 ResolveMCP（D-126）。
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
		// 从原始转义路径（EscapedPath）提取 sig 与目标路径，保留 %3A 与连续斜杠 //，与 rewriteSSEEndpointURL 签名输入严格一致（D-126）。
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

// joinEscapedUnder 将已校验的转义子路径拼接在 base 之后，同时保留基址与子路径中的转义形式（如 %3A、末尾 %2F）与连续斜杠（D-126）。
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
	// 立即拒绝 1xx（尤其是 101 Switching Protocols）并不读取正文：Go net/http 会将 101 响应体包装为脱离 req.Context 的原始连接，
	// 直接读取会在上游不关连接时永久阻塞并泄漏 Goroutine 与 TLS Socket（D-126）。
	if resp.StatusCode < 200 {
		return done(domain.MCPProxyErrorUpstreamHTTP, resp.StatusCode)
	}
	ct := resp.Header.Get("Content-Type")
	eventStream := isEventStream(ct)
	// SSE 事件流与非 2xx JSON 响应不读取正文；仅对 2xx 非 SSE JSON 响应最多读取 mcpProbeMaxBodyBytes+1 字节以校验完整性与预算（D-126）。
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
			return done("", resp.StatusCode)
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

// rewriteSSEEndpointURL 校验并改写 SSE `event: endpoint` 的目标地址：只允许与 baseURL 同源、不含用户凭据、无路径穿越的地址，
// 并对保留原始转义与连续斜杠的路径计算 HMAC 签名 `/mcp/{mcpID}/__ep/{sig}{rawEscaped}[?{query}]`，阻断跨源 SSRF 劫持与任意路径探测。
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

// classifyMCPTransportError 将远程 MCP 代理传输错误映射为封闭枚举标签，确保上游响应头、URL 查询参数与正文绝不进入 Gateway 日志（D-126）。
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

// decodeSSEBody 确保进入 sseEndpointRewriter 的一定是未压缩事件流：
// 严格只接受无 Content-Encoding、单一 identity 或单一 gzip（解压并剥离 Content-Encoding 头）；
// 任何链式编码（含 "gzip, identity"、"identity, gzip"、"gzip, gzip"）或未知编码（br、deflate、zstd 等）
// 立即关闭响应体并 fail-closed 拒绝，杜绝压缩绕过（D-126）。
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

// parseSSEField 按 WHATWG EventSource 规范解析单行字段（已去除行尾 \r/\n）。
// 注释行与空行返回 ok=false；无冒号行视为值为空的字段名；冒号后最多剥离一个 U+0020 空格。
func parseSSEField(line string) (name, value string, ok bool) {
	if line == "" || line[0] == ':' {
		return "", "", false
	}
	if idx := strings.IndexByte(line, ':'); idx >= 0 {
		return line[:idx], strings.TrimPrefix(line[idx+1:], " "), true
	}
	return line, "", true
}

// sseEndpointRewriter 在流式透传 SSE 响应时严格遵循 WHATWG EventSource 块语义检查与改写 `event: endpoint`：
// 1. 支持 \r\n、\n、独立 \r 行尾与流首 UTF-8 BOM，且不对开放流上的独立 \r 阻塞预读；
// 2. 块内遵循"最后一个 event 字段生效"，不会在看到非 endpoint 事件时提前关闭对后续字段的检查；
// 3. 体积超过 8 KiB 的非 endpoint 块切入零缓冲直通（支持任意大块 message），但直通期间仍在每个行首拦截被夹带的 `event: endpoint` 并立即 fail-closed 中断流，空行后对下一块恢复正常检查（D-076 / D-126）。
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

func (s *sseEndpointRewriter) flushPending() {
	for _, ln := range s.pending {
		s.out.Write(ln)
	}
	s.pending = nil
	s.pendingBytes = 0
	s.eventType = ""
}

// readSSELine 按 WHATWG EventSource 规范读取一行（支持 \r\n、\n、独立 \r 行尾），单次最多返回 maxSSELineChunk 字节。
// 遇到 \r 时立即返回而不预读下一字节（防止开放 SSE 流在独立 \r 处卡住握手），把可选的后续 \n 留给下一次读取通过 crTrailLF 标记续接。
func (s *sseEndpointRewriter) readSSELine() (chunk []byte, hitLimit, crTrailLF bool, err error) {
	var out []byte
	if s.pendingCR {
		b, rerr := s.br.ReadByte()
		if rerr != nil {
			return nil, false, false, rerr
		}
		s.pendingCR = false
		if b == '\n' {
			return []byte{'\n'}, false, true, nil
		}
		out = append(out, b)
		if b == '\r' {
			s.pendingCR = true
			return out, false, false, nil
		}
	}
	for len(out) < maxSSELineChunk {
		b, rerr := s.br.ReadByte()
		if rerr != nil {
			return out, false, false, rerr
		}
		out = append(out, b)
		if b == '\n' {
			return out, false, false, nil
		}
		if b == '\r' {
			s.pendingCR = true
			return out, false, false, nil
		}
	}
	return out, true, false, nil
}

func (s *sseEndpointRewriter) pump() error {
	chunk, hitLimit, crTrailLF, err := s.readSSELine()
	if crTrailLF {
		// 紧随上一行 \r 之后的 \n 是 CRLF 的后半部分：既不是新行也不是空行。
		if len(s.pending) > 0 {
			last := len(s.pending) - 1
			s.pending[last] = append(s.pending[last], '\n')
			s.pendingBytes++
		} else {
			s.out.WriteByte('\n')
		}
		return nil
	}
	if len(chunk) > 0 {
		if !s.started {
			s.started = true
			// WHATWG EventSource 规范要求忽略流开头的单个 UTF-8 BOM，避免借 BOM 绕过 `event: endpoint` 识别。
			chunk = bytes.TrimPrefix(chunk, []byte{0xEF, 0xBB, 0xBF})
		}
		if len(chunk) > 0 {
			if perr := s.processChunk(chunk, hitLimit); perr != nil {
				return perr
			}
		}
	}
	if err != nil {
		if errors.Is(err, io.EOF) {
			if len(s.pending) > 0 {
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
	return bytes.Equal(line, []byte("\n")) || bytes.Equal(line, []byte("\r\n")) || bytes.Equal(line, []byte("\r"))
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
			trimmed := strings.TrimRight(string(chunk), "\r\n")
			if name, val, ok := parseSSEField(trimmed); ok && name == "event" && val == "endpoint" {
				// 已切入超长块直通后在同一块内夹带 event: endpoint：无法安全改写已刷出的块，立即 fail-closed 阻断流。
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
	if len(s.pending) == 0 && bytes.HasPrefix(chunk, []byte(":")) {
		// SSE 保活注释行立即刷出，不在缓冲区滞留。
		s.out.Write(chunk)
		return nil
	}
	trimmed := strings.TrimRight(string(chunk), "\r\n")
	if name, val, ok := parseSSEField(trimmed); ok && name == "event" {
		s.eventType = val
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
	cp := append([]byte(nil), chunk...)
	s.pending = append(s.pending, cp)
	s.pendingBytes += len(cp)
	return nil
}

func (s *sseEndpointRewriter) emitEndpointBlock(blank []byte) error {
	var dataParts []string
	var otherLines [][]byte
	eol := "\n"
	for _, ln := range s.pending {
		switch {
		case bytes.HasSuffix(ln, []byte("\r\n")):
			eol = "\r\n"
		case bytes.HasSuffix(ln, []byte("\r")):
			eol = "\r"
		case bytes.HasSuffix(ln, []byte("\n")):
			eol = "\n"
		}
		trimmed := strings.TrimRight(string(ln), "\r\n")
		if name, val, ok := parseSSEField(trimmed); ok && name == "data" {
			dataParts = append(dataParts, val)
			continue
		}
		otherLines = append(otherLines, ln)
	}
	// 混用 CR/LF 行尾时：若事件结束空行以 \n 开头，紧邻其前的改写行绝不能以独立 \r 结尾，否则 \r 与 \n 会合并成单个 CRLF 而丢失空行。
	if bytes.HasPrefix(blank, []byte("\n")) && eol == "\r" {
		eol = "\n"
	}
	s.pending = nil
	s.pendingBytes = 0
	s.eventType = ""
	if len(dataParts) == 0 {
		for i, ln := range otherLines {
			if i == len(otherLines)-1 && bytes.HasPrefix(blank, []byte("\n")) && bytes.HasSuffix(ln, []byte("\r")) && !bytes.HasSuffix(ln, []byte("\r\n")) {
				s.out.Write(ln[:len(ln)-1])
				s.out.WriteByte('\n')
				continue
			}
			s.out.Write(ln)
		}
		s.out.Write(blank)
		return nil
	}
	rewritten, err := rewriteSSEEndpointURL(strings.Join(dataParts, "\n"), s.baseURL, s.instanceID, s.mcpID, s.sign)
	if err != nil {
		return s.reject()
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
