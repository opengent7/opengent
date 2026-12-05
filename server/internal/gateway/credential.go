package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
)

// ErrCredentialDenied 表示不能为该实例代换该供应商的凭据：证书已被取代、实例不在运行、所有者被停用或移出项目、项目归档、
// 供应商不存在或不允许实例所在项目使用。代换端点对这些情形一律返回 403，不区分原因。
var ErrCredentialDenied = errors.New("credential substitution denied")

// Upstream 是一次代换的目标：供应商地址与真实认证，以及写模型请求账本用的归属。Key 是明文，只在本次请求中使用，不得记录。
// 解析方拒绝或出错时仍可返回归属字段（Key 为空），这样被拒绝的请求也能记入账本。
type Upstream struct {
	TenantID  string
	ProjectID string
	// UserID 是实例所有者（D-066：实例不归属服务账号）。
	UserID string
	// TargetScope 为 tenant 或 platform（资源池实例）。
	TargetScope string
	// ProviderID 只有在找到供应商时才填写；路径中的 ID 不存在时为空。
	ProviderID string
	BaseURL    *url.URL
	// Bearer 为 true 时写入 Authorization: Bearer，否则写入 x-api-key（Anthropic 官方地址）。
	Bearer bool
	Key    string
}

// UsageSink 接收模型请求的终态元数据（M6 L 阶段 0，service 层实现）。
type UsageSink interface {
	RecordModelRequest(ctx context.Context, event ModelRequestEvent) error
}

// ModelRequestEvent 是一次模型请求的终态元数据。只有归属、状态、耗时与字节数：不含请求 / 响应正文、任何请求头的值与
// 完整路径（ProtocolPath 只是路径类别）。
type ModelRequestEvent struct {
	RequestID string
	TenantID  string
	ProjectID string
	UserID    string
	// InstanceID 是实例证书的实例；虚拟 Key 调用没有绑定实例时为空。
	InstanceID string
	// CallerKind 为 instance（默认，空值同此）或 virtual_key；VirtualKeyID 是虚拟 Key 调用的 Key。
	CallerKind   string
	VirtualKeyID string
	TargetScope  string
	ProviderID   string
	// Status 与 ErrorClass 取 domain.LLMStatus* / domain.LLMError*。
	Status       string
	ErrorClass   string
	Method       string
	ProtocolPath string
	// StatusCode 是写给实例的状态码。
	StatusCode    int32
	LatencyMS     int64
	BytesIn       int64
	BytesOut      int64
	ClientAborted bool
	OccurredAt    time.Time
	// ClientProtocol 是实例内 Agent 使用的客户端协议（domain.LLMClient*）：模型网关路径取自 `/m/{protocol}`，代换路径按请求
	// 路径归类，无法判断时为空。用于请求明细推断调用方应用。
	ClientProtocol string
	// FirstByteMS 是从收到请求到向实例写出首个字节（状态行或正文）的毫秒数（与 LatencyMS 同一起点，只计时、不读正文）；
	// HasFirstByte 为 false 时没有写出上游响应（拒绝、上游不可达等），列为空。
	FirstByteMS  int64
	HasFirstByte bool

	// 以下只由模型网关路径（`/m/`）填写，都是 D-076 白名单内的元数据：路由组与发布版本、最终尝试的连接账户、请求的模型 slug、
	// 上游回答的模型与响应 ID、各项 Token。代换路径为空，UsageStatus 为空时按 unknown 记。
	RouteGroupID     string
	RevisionID       string
	AccountID        string
	RequestedModel   string
	ServedModel      string
	BackendRequestID string
	// UsageStatus 取 domain.LLMUsage*；unknown 时 Token 列为空（不能当作 0）。
	UsageStatus       string
	InputTokens       int64
	OutputTokens      int64
	CacheReadTokens   int64
	CacheWriteTokens  int64
	WebSearchRequests int64
	// Price 是最后一条尝试所用目录条目的价格快照（模型网关路径；没有价格或代换路径为 nil）：service 层据此估算费用。
	Price *ModelPriceSnapshot
	// FinalAttempt 是模型网关最后一条尝试的结果（llm_attempts，不是 nil 时事件的 attempt_id 指向它）：与终态事件在同一事务
	// 中提交（plan §5.4）。代换路径与没有调用过上游的请求为 nil。
	FinalAttempt *ModelAttemptResult
}

// CredentialResolver 按实例证书与路径中的供应商找到代换目标（service 层实现）。
type CredentialResolver interface {
	ResolveCredential(ctx context.Context, instanceID, certSerial, providerID string) (Upstream, error)
	// ResolveCaller 只做第一段校验（模型网关 `/m/` 用）：证书是实例当前的证书、实例占用计算资源、所有者仍是租户内启用的成员与
	// 项目成员（项目未归档）；返回请求归属（不含供应商与 Key）。不满足时返回 ErrCredentialDenied，实例存在时仍带归属。
	ResolveCaller(ctx context.Context, instanceID, certSerial string) (Upstream, error)
}

// InstanceCertRenewer 在续期证书签发前登记新序列号：oldSerial 必须仍是实例的当前证书。
type InstanceCertRenewer interface {
	InstanceCertificateRenewed(ctx context.Context, instanceID, oldSerial, newSerial string) error
}

// RateLimiter 按键限流（*ratelimit.Memory 满足）。
type RateLimiter interface {
	Allow(key string) (bool, time.Duration)
}

// CredentialProxy 是模型凭据代换端点（需求文档 §6.5；D-057，M2 V2）。除控制面内部端点外只接受实例证书（mTLS，由监听方校验链）：
//
//   - `/p/{provider}/{path...}`：按证书中的实例与路径中的供应商找到真实 Key，剥离实例发来的占位凭据，写入真实认证头，
//     转发到供应商地址。请求与响应正文只流式转发（SSE 立即刷新、WebSocket 升级直通），不记录、不保存、不解析；日志只有
//     实例、供应商、状态码、耗时与字节数。响应结束后向 Usage 写一条同样只有元数据的模型请求事件（M6 L 阶段 0）。
//   - `/m/{protocol}/{path...}`：模型网关插件（M6 L，D-077）。ModelGateway 为 nil（默认，配置 model_gateway.enabled
//     关闭）时一律 404，与没有这条路径时相同；开启时以同一实例证书鉴权、按实例限流，按请求体的 model 解析租户已发布的
//     路由组，经路由选择账户并调用插件，写请求账本（路径类别 model_gateway，带路由、账户与 Token），见 modelgateway.go。
//   - `POST /v1/certificate`：节点型目标的实例没有隧道，经这里续期实例证书（请求体为 CSR 的 DER）。
//   - `POST /internal/model-gateway/test`（ConnectionTestPath）：控制面的模型网关连接测试，只接受控制面的平台组件证书，
//     见 modelgateway_probe.go；ModelGateway 为 nil 时 404。
//   - `POST /internal/model-gateway/models`（ModelDiscoveryPath）：控制面读取连接的上游模型目录，鉴权与连接测试相同。
//   - `POST /internal/model-providers/test`（ModelProviderTestPath）：控制面的模型供应商连通性测试，鉴权与连接测试相同，
//     见 provider_probe.go；Providers 为 nil 时 404。
//   - `POST /internal/model-gateway/manage`（ManagementPath）：控制面经连接插件的管理通道读取后端上报的额度、用量与价格（plan
//     §6.1.1），鉴权与连接测试相同，见 modelgateway_manage.go。
//
// 每次请求都重新校验实例与供应商，供应商变更、解绑与实例停止立即生效；真实 Key 不在请求之外缓存。
type CredentialProxy struct {
	Resolver CredentialResolver
	Renewer  InstanceCertRenewer
	CA       *pki.CA
	CertTTL  time.Duration
	// Limiter 按实例限流；为 nil 时不限流。
	Limiter   RateLimiter
	Transport http.RoundTripper
	Logger    *slog.Logger
	// Usage 在每个请求结束后记录一条模型请求事件；为 nil 时不记录。写入失败只记日志，不影响响应。
	Usage UsageSink
	// UsageTimeout 是写一条事件的超时（默认 5 秒）。
	UsageTimeout time.Duration
	// Clock 是事件时间的来源；为 nil 时用系统时钟。
	Clock clock.Clock
	// ModelGateway 不为 nil 时启用 `/m/` 路径（配置 model_gateway.enabled）。
	ModelGateway *ModelGateway
	// Providers 不为 nil 时启用模型供应商测试（ModelProviderTestPath，见 provider_probe.go）。
	Providers ModelProviderProbeResolver
	// MCPProxy 不为 nil 时启用实例经 mTLS 访问远程 MCP 的代理路径 `/mcp/{mcp_id}`（D-126，见 mcp_proxy.go）。
	MCPProxy MCPProxyResolver
	// MCPUsage 持久化远程 MCP 代理请求的元数据审计事件；为 nil 时不记录。
	MCPUsage MCPProxyUsageSink
	// MCPProber 不为 nil 时启用控制面发起的远程 MCP 连通性测试（MCPProxyTestPath，D-126）。
	MCPProber MCPProbeResolver
	// MCPTransport 是远程 MCP 代理与探测使用的传输层；为 nil 时默认使用 egress.GuardPublicTransport（禁私网、回环、云元数据与环境代理）。
	MCPTransport http.RoundTripper
	// SSEEndpointKey 是改写 SSE `event: endpoint` 路径使用的 HMAC 密钥（多副本共用 secrets.master_key 派生值）；为空时进程内随机生成。
	SSEEndpointKey []byte
	// AllowLoopbackMCP 仅供自动化测试使用（允许 httptest.NewTLSServer 的回环地址）；生产构建永不启用。
	AllowLoopbackMCP bool
}

// forbiddenProviderAddress 是供应商地址为红线目标时写给实例的错误（不含地址本身）。
const forbiddenProviderAddress = "model provider address is not allowed: cloud metadata and link-local destinations are blocked; ask a tenant admin to change the provider's base URL"

// 代换端点剥离的认证头：实例发来的只是占位凭据。
var placeholderHeaders = []string{"Authorization", "X-Api-Key", "Api-Key", "Proxy-Authorization"}

// 不转发给供应商的头：平台内部信息与客户端地址。
var internalHeaders = []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip"}

// ServeHTTP 按 mTLS 身份区分实例推理请求与控制面内部请求。
func (p *CredentialProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 {
		http.Error(w, "instance certificate required", http.StatusUnauthorized)
		return
	}
	leaf := r.TLS.VerifiedChains[0][0]
	if r.URL.Path == ConnectionTestPath {
		p.serveConnectionTest(w, r, leaf)
		return
	}
	if r.URL.Path == ModelDiscoveryPath {
		p.serveModelDiscovery(w, r, leaf)
		return
	}
	if r.URL.Path == DetectProtocolsPath {
		p.serveDetectProtocols(w, r, leaf)
		return
	}
	if r.URL.Path == FetchModelsPath {
		p.serveFetchModels(w, r, leaf)
		return
	}
	if r.URL.Path == RouteHealthPath {
		p.serveRouteHealth(w, r, leaf)
		return
	}
	if r.URL.Path == RouteResetCooldownPath {
		p.serveRouteResetCooldown(w, r, leaf)
		return
	}
	if r.URL.Path == ManagementPath {
		p.serveManagement(w, r, leaf)
		return
	}
	if r.URL.Path == ModelProviderTestPath {
		p.serveModelProviderTest(w, r, leaf)
		return
	}
	if r.URL.Path == MCPProxyTestPath {
		p.serveMCPServerTest(w, r, leaf)
		return
	}
	instanceID, err := pki.InstanceIDFromCertificate(leaf)
	if err != nil {
		http.Error(w, "instance certificate required", http.StatusForbidden)
		return
	}
	serial := leaf.SerialNumber.Text(16)
	if r.URL.Path == "/v1/certificate" {
		p.renew(w, r, instanceID, serial)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/m/"); ok && p.ModelGateway != nil {
		p.serveModelGateway(w, r, instanceID, serial, rest)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/mcp/"); ok && p.MCPProxy != nil {
		p.serveMCPProxy(w, r, instanceID, serial, rest)
		return
	}
	providerID, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/p/"), "/")
	if !strings.HasPrefix(r.URL.Path, "/p/") || providerID == "" {
		http.NotFound(w, r)
		return
	}
	if !p.allow(w, instanceID, "") {
		return
	}
	start := time.Now()
	up, err := p.Resolver.ResolveCredential(r.Context(), instanceID, serial, providerID)
	path := domain.LLMProtocolPath(rest)
	rec := modelRequest{proxy: p, r: r, up: up, instanceID: instanceID, path: path, start: start}
	rec.gateway.ClientProtocol = domain.LLMClientProtocolForPath(path)
	if errors.Is(err, ErrCredentialDenied) {
		p.Logger.WarnContext(r.Context(), "credential substitution denied", "instance_id", instanceID, "provider_id", providerID)
		http.Error(w, "credential substitution denied", http.StatusForbidden)
		rec.record(http.StatusForbidden, domain.LLMStatusDenied, domain.LLMErrorDenied, 0, 0)
		return
	}
	if err != nil {
		p.Logger.ErrorContext(r.Context(), "resolve credential", "instance_id", instanceID, "provider_id", providerID, "error", err)
		http.Error(w, "credential substitution unavailable", http.StatusServiceUnavailable)
		rec.record(http.StatusServiceUnavailable, domain.LLMStatusFailed, domain.LLMErrorInternal, 0, 0)
		return
	}
	// 红线（AGENTS.md §3.6）：供应商地址是云元数据、链路本地等地址时一律拒绝，不连接。保存时已经拒绝这类地址，这里兜住此前
	// 保存的记录；域名解析到红线地址与重定向由 Transport 在连接时拒绝（app 组装的是 egress.GuardTransport）。
	if egress.CheckURL(up.BaseURL) != nil {
		p.Logger.WarnContext(r.Context(), "model provider address is not allowed", "instance_id", instanceID, "provider_id", providerID)
		http.Error(w, forbiddenProviderAddress, http.StatusForbidden)
		rec.record(http.StatusForbidden, domain.LLMStatusDenied, domain.LLMErrorDenied, 0, 0)
		return
	}
	target, ok := joinUnder(up.BaseURL, rest)
	if !ok {
		http.Error(w, "invalid path", http.StatusBadRequest)
		rec.record(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, 0, 0)
		return
	}
	cw := &countingWriter{ResponseWriter: w, status: http.StatusOK}
	proxyFailed, forbidden := false, false
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = target
			pr.Out.URL.RawQuery = r.URL.RawQuery
			pr.Out.Host = target.Host
			for _, h := range append(placeholderHeaders, internalHeaders...) {
				pr.Out.Header.Del(h)
			}
			if up.Bearer {
				pr.Out.Header.Set("Authorization", "Bearer "+up.Key)
			} else {
				pr.Out.Header.Set("X-Api-Key", up.Key)
			}
		},
		// SSE 等流式响应逐块到达实例，不缓冲。
		FlushInterval: -1,
		Transport:     p.Transport,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, egress.ErrForbiddenDestination) {
				// 域名解析到红线地址：与地址字面量相同，403 且不算上游不可达。
				p.Logger.WarnContext(r.Context(), "model provider address resolves to a forbidden destination", "instance_id", instanceID, "provider_id", providerID, "error", err)
				forbidden = true
				cw.Header().Set("Content-Type", "text/plain; charset=utf-8")
				cw.Header().Set("X-Content-Type-Options", "nosniff")
				cw.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(cw, forbiddenProviderAddress+"\n")
				return
			}
			proxyFailed = true
			// 错误中可能带目标地址，不含 Key；不把细节返回给实例。
			p.Logger.WarnContext(r.Context(), "model provider unreachable", "instance_id", instanceID, "provider_id", providerID, "error", err)
			w.WriteHeader(http.StatusBadGateway)
		},
		ErrorLog: slog.NewLogLogger(p.Logger.Handler(), slog.LevelDebug),
	}
	body := &countingReader{ReadCloser: r.Body}
	r.Body = body
	// 响应开始后上游或客户端中断时，ReverseProxy 以 http.ErrAbortHandler panic：先记账再继续 panic，让 net/http 断开连接。
	defer func() {
		v := recover()
		clientGone := r.Context().Err() != nil
		outcome, errorClass := domain.LLMOutcome(cw.status, proxyFailed, v != nil, clientGone)
		if forbidden {
			outcome, errorClass = domain.LLMStatusDenied, domain.LLMErrorDenied
		}
		if !proxyFailed && !forbidden {
			// 上游不可达时写出的 502 是 Gateway 自己的响应，不算首字节
			rec.firstByte = cw.first
		}
		rec.record(cw.status, outcome, errorClass, body.n.Load(), cw.n)
		p.Logger.InfoContext(r.Context(), "model request",
			"instance_id", instanceID, "tenant_id", up.TenantID, "provider_id", providerID, "method", r.Method,
			"status", cw.status, "outcome", outcome, "duration_ms", time.Since(rec.start).Milliseconds(),
			"bytes_in", body.n.Load(), "bytes_out", cw.n)
		if v != nil {
			panic(v)
		}
	}()
	rp.ServeHTTP(cw, r)
}

// allow 按实例限流；超出时写 429（proto 为空时是纯文本，否则按协议格式）并返回 false。
func (p *CredentialProxy) allow(w http.ResponseWriter, instanceID string, proto wire.Protocol) bool {
	if p.Limiter == nil {
		return true
	}
	allowed, retry := p.Limiter.Allow(instanceID)
	if allowed {
		return true
	}
	w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
	const msg = "too many model requests from this instance"
	if proto == "" {
		http.Error(w, msg, http.StatusTooManyRequests)
	} else {
		wire.WriteError(w, proto, http.StatusTooManyRequests, errs.CodeRateLimited, msg)
	}
	return false
}

// modelRequest 收集一次代换请求写账本所需的信息。
type modelRequest struct {
	proxy      *CredentialProxy
	r          *http.Request
	up         Upstream
	instanceID string
	// path 是账本的协议路径类别（domain.LLMPath*）。
	path  string
	start time.Time
	// firstByte 是向实例写出首个上游响应字节的时间；为零时没有写出（事件的 first_byte_ms 为空）。
	firstByte time.Time
	// gateway 是模型网关路径补充的字段（路由、账户、模型与 Token）；代换路径为零值。
	gateway ModelRequestEvent
}

// record 在响应结束后写一条模型请求事件：使用脱离请求取消、带超时的 ctx（客户端断开后仍能写入）；失败只记 Warn，
// 不影响已经发出的响应。没有归属（实例不存在等）时不记录。返回事件是否写入（模型网关据此决定是否单独写最后一条尝试的终态）。
func (m modelRequest) record(statusCode int, outcome, errorClass string, bytesIn, bytesOut int64) bool {
	p := m.proxy
	if p.Usage == nil || m.up.TenantID == "" || m.up.ProjectID == "" || m.up.UserID == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(m.r.Context()), p.usageTimeout())
	defer cancel()
	now := p.now()
	scope := m.up.TargetScope
	if scope == "" {
		scope = domain.LLMTargetTenant
	}
	requestID := m.gateway.RequestID
	if requestID == "" {
		requestID = ids.New(ids.ModelRequest)
	}
	e := ModelRequestEvent{
		RequestID: requestID, TenantID: m.up.TenantID, ProjectID: m.up.ProjectID, UserID: m.up.UserID,
		InstanceID: m.instanceID, TargetScope: scope, ProviderID: m.up.ProviderID,
		Status: outcome, ErrorClass: errorClass, Method: domain.LLMMethod(m.r.Method), ProtocolPath: m.path,
		StatusCode: int32(statusCode), //nolint:gosec // HTTP 状态码在 int32 范围内
		LatencyMS:  time.Since(m.start).Milliseconds(), BytesIn: bytesIn, BytesOut: bytesOut,
		ClientAborted: outcome == domain.LLMStatusAborted, OccurredAt: now.UTC(),
	}
	g := m.gateway
	e.RouteGroupID, e.RevisionID, e.AccountID = g.RouteGroupID, g.RevisionID, g.AccountID
	e.RequestedModel, e.ServedModel, e.BackendRequestID = g.RequestedModel, g.ServedModel, g.BackendRequestID
	e.UsageStatus, e.InputTokens, e.OutputTokens = g.UsageStatus, g.InputTokens, g.OutputTokens
	e.CacheReadTokens, e.CacheWriteTokens, e.WebSearchRequests = g.CacheReadTokens, g.CacheWriteTokens, g.WebSearchRequests
	if g.ProviderID != "" {
		e.ProviderID = g.ProviderID
	}
	e.Price, e.FinalAttempt = g.Price, g.FinalAttempt
	e.CallerKind, e.VirtualKeyID = g.CallerKind, g.VirtualKeyID
	e.ClientProtocol = g.ClientProtocol
	if !m.firstByte.IsZero() {
		e.FirstByteMS, e.HasFirstByte = max(m.firstByte.Sub(m.start).Milliseconds(), 0), true
	}
	if err := p.Usage.RecordModelRequest(ctx, e); err != nil {
		p.Logger.WarnContext(ctx, "record model request", "instance_id", m.instanceID, "request_id", e.RequestID, "error", err)
		return false
	}
	return true
}

func (p *CredentialProxy) usageTimeout() time.Duration {
	if p.UsageTimeout <= 0 {
		return 5 * time.Second
	}
	return p.UsageTimeout
}

func (p *CredentialProxy) now() time.Time {
	if p.Clock != nil {
		return p.Clock.Now()
	}
	return time.Now()
}

// renew 续期实例证书：先登记新序列号（只有当前证书可以换新、实例未删除），成功后才交出新证书。
func (p *CredentialProxy) renew(w http.ResponseWriter, r *http.Request, instanceID, serial string) {
	if r.Method != http.MethodPost || p.CA == nil || p.Renewer == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	csr, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
	if err != nil {
		http.Error(w, "invalid CSR", http.StatusBadRequest)
		return
	}
	cert, err := p.CA.SignInstance(csr, instanceID, p.CertTTL)
	if err != nil {
		http.Error(w, "invalid CSR", http.StatusBadRequest)
		return
	}
	if err := p.Renewer.InstanceCertificateRenewed(r.Context(), instanceID, serial, cert.SerialNumber.Text(16)); err != nil {
		p.Logger.WarnContext(r.Context(), "instance certificate renewal rejected", "instance_id", instanceID, "error", err)
		http.Error(w, "certificate renewal rejected", http.StatusForbidden)
		return
	}
	p.Logger.InfoContext(r.Context(), "instance certificate renewed", "instance_id", instanceID, "expires_at", cert.NotAfter)
	w.Header().Set("Content-Type", "application/pkix-cert")
	_, _ = w.Write(cert.Raw)
}

// joinUnder 把实例请求的路径接在供应商地址之后（例如 https://api.openai.com/v1 + chat/completions），拒绝越出供应商
// 地址路径的写法。
func joinUnder(base *url.URL, rest string) (*url.URL, bool) {
	for _, seg := range strings.Split(rest, "/") {
		if seg == ".." || seg == "." {
			return nil, false
		}
	}
	u := *base
	u.Path = strings.TrimSuffix(base.Path, "/") + "/" + rest
	u.RawPath = ""
	u.RawQuery, u.Fragment = "", ""
	return &u, true
}

// countingWriter 记录状态码、响应字节数与首次写出的时间；Unwrap 让 ReverseProxy 能刷新与升级（http.ResponseController）。
type countingWriter struct {
	http.ResponseWriter
	status int
	n      int64
	// first 是第一次写出状态行或正文的时间（模型网关尝试的首字节耗时）。
	first time.Time
}

// WriteHeader 记录响应状态与首字节时间，供模型请求账本使用。
func (c *countingWriter) WriteHeader(code int) {
	c.mark()
	c.status = code
	c.ResponseWriter.WriteHeader(code)
}

func (c *countingWriter) mark() {
	if c.first.IsZero() {
		c.first = time.Now()
	}
}

// Write 只计量已写出的字节数，不保留响应正文。
func (c *countingWriter) Write(b []byte) (int, error) {
	c.mark()
	n, err := c.ResponseWriter.Write(b)
	c.n += int64(n)
	return n, err
}

// Unwrap 让 ResponseController 透传刷新与升级能力。
func (c *countingWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// countingReader 的计数用原子量：上游提前响应时，Transport 可能在 ServeHTTP 返回后仍在另一个 goroutine 读取请求正文。
type countingReader struct {
	io.ReadCloser
	n atomic.Int64
}

// Read 只计量已读入的字节数，不保留请求正文。
func (c *countingReader) Read(b []byte) (int, error) {
	n, err := c.ReadCloser.Read(b)
	c.n.Add(int64(n))
	return n, err
}
