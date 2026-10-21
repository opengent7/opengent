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
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
)

// ErrCredentialDenied 表示不能为该实例代换该供应商的凭据：证书已被取代、实例不在运行、供应商不存在或不允许实例所在
// 项目使用。代换端点对这些情形一律返回 403，不区分原因。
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
	RequestID   string
	TenantID    string
	ProjectID   string
	UserID      string
	InstanceID  string
	TargetScope string
	ProviderID  string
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
}

// CredentialResolver 按实例证书与路径中的供应商找到代换目标（service 层实现）。
type CredentialResolver interface {
	ResolveCredential(ctx context.Context, instanceID, certSerial, providerID string) (Upstream, error)
	// ResolveCaller 只做第一段校验（模型网关 `/m/` 用）：证书是实例当前的证书、实例占用计算资源；返回请求归属（不含供应商与
	// Key）。不满足时返回 ErrCredentialDenied，实例存在时仍带归属。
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

// CredentialProxy 是模型凭据代换端点（需求文档 §6.5；D-057，M2 V2）。只接受实例证书（mTLS，由监听方校验链）：
//
//   - `/p/{provider}/{path...}`：按证书中的实例与路径中的供应商找到真实 Key，剥离实例发来的占位凭据，写入真实认证头，
//     转发到供应商地址。请求与响应正文只流式转发（SSE 立即刷新、WebSocket 升级直通），不记录、不保存、不解析；日志只有
//     实例、供应商、状态码、耗时与字节数。响应结束后向 Usage 写一条同样只有元数据的模型请求事件（M6 L 阶段 0）。
//   - `/m/{protocol}/{path...}`：模型网关插件（M6 L，D-077）。ModelGateway 为 nil（默认，配置 model_gateway.enabled
//     关闭）时一律 404，与没有这条路径时相同；开启时以同一实例证书鉴权、按实例限流并写请求账本（路径类别 model_gateway），
//     目前只返回按协议格式的 501（尚未实现）。不读取请求正文。
//   - `POST /v1/certificate`：节点型目标的实例没有隧道，经这里续期实例证书（请求体为 CSR 的 DER）。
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
}

// ModelGateway 是模型网关路径的设置（来自 config.ModelGateway）。
type ModelGateway struct {
	// Limits 是请求体大小与读取时限（阶段 1 第二个 PR 读取请求体时使用）。
	Limits wire.Limits
}

// 代换端点剥离的认证头：实例发来的只是占位凭据。
var placeholderHeaders = []string{"Authorization", "X-Api-Key", "Api-Key", "Proxy-Authorization"}

// 不转发给供应商的头：平台内部信息与客户端地址。
var internalHeaders = []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip"}

func (p *CredentialProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 {
		http.Error(w, "instance certificate required", http.StatusUnauthorized)
		return
	}
	leaf := r.TLS.VerifiedChains[0][0]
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
	rec := modelRequest{proxy: p, r: r, up: up, instanceID: instanceID, path: domain.LLMProtocolPath(rest), start: start}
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
	target, ok := joinUnder(up.BaseURL, rest)
	if !ok {
		http.Error(w, "invalid path", http.StatusBadRequest)
		rec.record(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, 0, 0)
		return
	}
	cw := &countingWriter{ResponseWriter: w, status: http.StatusOK}
	proxyFailed := false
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
		rec.record(cw.status, outcome, errorClass, body.n, cw.n)
		p.Logger.InfoContext(r.Context(), "model request",
			"instance_id", instanceID, "tenant_id", up.TenantID, "provider_id", providerID, "method", r.Method,
			"status", cw.status, "outcome", outcome, "duration_ms", time.Since(rec.start).Milliseconds(),
			"bytes_in", body.n, "bytes_out", cw.n)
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

// serveModelGateway 处理 `/m/{protocol}/…`（阶段 1 骨架）：协议段必须是已开放的协议（否则 404）；鉴权与 `/p/` 的第一段
// 相同（实例当前证书、实例占用计算资源），拒绝时 403；通过后暂时返回 501。错误都按协议格式写出，文案是固定的；不读取
// 请求正文。每个有归属的请求写一条账本事件（路径类别 model_gateway）。
func (p *CredentialProxy) serveModelGateway(w http.ResponseWriter, r *http.Request, instanceID, serial, rest string) {
	seg, _, _ := strings.Cut(rest, "/")
	proto, ok := wire.ParseProtocol(seg)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if !p.allow(w, instanceID, proto) {
		return
	}
	start := time.Now()
	up, err := p.Resolver.ResolveCaller(r.Context(), instanceID, serial)
	rec := modelRequest{proxy: p, r: r, up: up, instanceID: instanceID, path: domain.LLMPathModelGateway, start: start}
	status, outcome, errorClass := http.StatusNotImplemented, domain.LLMStatusFailed, domain.LLMErrorInternal
	switch {
	case errors.Is(err, ErrCredentialDenied):
		status, outcome, errorClass = http.StatusForbidden, domain.LLMStatusDenied, domain.LLMErrorDenied
		wire.WriteError(w, proto, status, errs.CodePermissionDenied, "model gateway access denied")
	case err != nil:
		p.Logger.ErrorContext(r.Context(), "resolve model gateway caller", "instance_id", instanceID, "error", err)
		status = http.StatusServiceUnavailable
		wire.WriteError(w, proto, status, errs.CodeUnavailable, "model gateway unavailable")
	default:
		wire.WriteError(w, proto, status, errs.CodeUnavailable, "the model gateway is not implemented yet")
	}
	rec.record(status, outcome, errorClass, 0, 0)
	p.Logger.InfoContext(r.Context(), "model gateway request",
		"instance_id", instanceID, "tenant_id", up.TenantID, "protocol", string(proto), "method", r.Method,
		"status", status, "outcome", outcome, "duration_ms", time.Since(start).Milliseconds())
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
}

// record 在响应结束后写一条模型请求事件：使用脱离请求取消、带超时的 ctx（客户端断开后仍能写入）；失败只记 Warn，
// 不影响已经发出的响应。没有归属（实例不存在等）时不记录。
func (m modelRequest) record(statusCode int, outcome, errorClass string, bytesIn, bytesOut int64) {
	p := m.proxy
	if p.Usage == nil || m.up.TenantID == "" || m.up.ProjectID == "" || m.up.UserID == "" {
		return
	}
	timeout := p.UsageTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(m.r.Context()), timeout)
	defer cancel()
	now := time.Now()
	if p.Clock != nil {
		now = p.Clock.Now()
	}
	scope := m.up.TargetScope
	if scope == "" {
		scope = domain.LLMTargetTenant
	}
	e := ModelRequestEvent{
		RequestID: ids.New(ids.ModelRequest), TenantID: m.up.TenantID, ProjectID: m.up.ProjectID, UserID: m.up.UserID,
		InstanceID: m.instanceID, TargetScope: scope, ProviderID: m.up.ProviderID,
		Status: outcome, ErrorClass: errorClass, Method: domain.LLMMethod(m.r.Method), ProtocolPath: m.path,
		StatusCode: int32(statusCode), //nolint:gosec // HTTP 状态码在 int32 范围内
		LatencyMS:  time.Since(m.start).Milliseconds(), BytesIn: bytesIn, BytesOut: bytesOut,
		ClientAborted: outcome == domain.LLMStatusAborted, OccurredAt: now.UTC(),
	}
	if err := p.Usage.RecordModelRequest(ctx, e); err != nil {
		p.Logger.WarnContext(ctx, "record model request", "instance_id", m.instanceID, "request_id", e.RequestID, "error", err)
	}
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

// countingWriter 记录状态码与响应字节数；Unwrap 让 ReverseProxy 能刷新与升级（http.ResponseController）。
type countingWriter struct {
	http.ResponseWriter
	status int
	n      int64
}

func (c *countingWriter) WriteHeader(code int) {
	c.status = code
	c.ResponseWriter.WriteHeader(code)
}

func (c *countingWriter) Write(b []byte) (int, error) {
	n, err := c.ResponseWriter.Write(b)
	c.n += int64(n)
	return n, err
}

func (c *countingWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

type countingReader struct {
	io.ReadCloser
	n int64
}

func (c *countingReader) Read(b []byte) (int, error) {
	n, err := c.ReadCloser.Read(b)
	c.n += int64(n)
	return n, err
}
