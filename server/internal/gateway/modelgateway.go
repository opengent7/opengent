package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/contentroute"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/pii"
	mgpolicy "github.com/opengent7/opengent/server/internal/modelgateway/policy"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

// ErrModelRouteNotFound 表示请求的模型不是租户已发布的路由组，或路由组不允许实例所在的项目使用。模型网关对这些情形一律
// 返回 404，不区分原因（不泄露其他项目的路由组是否存在）。
var ErrModelRouteNotFound = errors.New("model route not found")

// errAttemptNotPersisted 表示调用上游之前没能写入尝试记录：此时不调用上游（"调用前持久"，plan §5.4），请求以 503 结束。
var errAttemptNotPersisted = errors.New("model attempt not persisted")

// AttemptRecorder 持久化模型网关的上游尝试（llm_attempts，service 层实现），在尝试所属租户的作用域内写入。
type AttemptRecorder interface {
	// StartAttempt 在调用上游之前写入一条 dispatching 记录；返回错误时 Host 不调用上游。
	StartAttempt(ctx context.Context, a ModelAttempt) error
	// FinishAttempt 把尝试改为终态（只改 dispatching / unknown 的记录）。最后一条尝试通常随请求终态事件一起提交
	// （ModelRequestEvent.FinalAttempt），只有事件没有写入时才单独调用。
	FinishAttempt(ctx context.Context, r ModelAttemptResult) error
}

// ModelAttempt 是一次上游尝试开始时的元数据：归属、路由组与版本、连接与账户、请求的模型 slug。不含正文、请求头与凭据。
// 外部连接的尝试 AccountID 为空（凭据在连接上，外部账户池由后端调度）。
type ModelAttempt struct {
	AttemptID string
	RequestID string
	// AttemptNo 是同一请求中真正发往上游的第几次尝试（从 1 开始）。
	AttemptNo int
	TenantID  string
	ProjectID string
	UserID    string
	// InstanceID 是实例证书的实例；虚拟 Key 没有绑定实例时为空（CallerKind = virtual_key）。
	InstanceID     string
	CallerKind     string
	VirtualKeyID   string
	TargetScope    string
	RouteGroupID   string
	RevisionID     string
	ProviderID     string
	AccountID      string
	RequestedModel string
	StartedAt      time.Time
	// Continuation 表示请求继续上游已保存的回复（previous_response_id）：RevisionID 是绑定的发布版本，不是当前发布版本。
	Continuation bool
}

// ModelAttemptResult 是一次上游尝试的终态。
type ModelAttemptResult struct {
	TenantID  string
	RequestID string
	AttemptID string
	// Status 为 succeeded / failed / aborted，ErrorClass 取 domain.LLMError*（与请求终态同一套分类）。
	Status     string
	ErrorClass string
	// StatusCode 是上游的状态码（成功时为写给实例的状态码）；没有上游响应时为 0。
	StatusCode int32
	// Wrote 表示已经向实例写出了字节；FirstByteMS 是从发出到写出首字节的耗时（没有写出时为 0）。
	Wrote       bool
	FirstByteMS int64
	LatencyMS   int64
	FinishedAt  time.Time
	// BackendTraceID 是外部后端在响应头报告的请求 ID（modelgateway.CallResult.BackendTraceID）；没有时为空。
	BackendTraceID string
	// Usage 只在尝试被失败切换替换（不是请求的最后一条尝试）时设置：该尝试的用量与所用目录条目的价格，与尝试终态同一事务写入
	// 一条尝试用量事件（llm_attempt_usage_events）。最后一条尝试的用量在请求终态事件上，不设置，因此一次尝试的 Token 与费用只记一次。
	Usage *ModelAttemptUsage
}

// ModelAttemptUsage 是被替换的尝试的用量（meter 从上游响应中提取，D-076 白名单）与估算费用所用的价格快照。UsageStatus 为
// unknown 时 Token 为 0（账本中为空，不是 0）。
type ModelAttemptUsage struct {
	ServedModel                       string
	UsageStatus                       string
	InputTokens, OutputTokens         int64
	CacheReadTokens, CacheWriteTokens int64
	WebSearchRequests                 int64
	Price                             *ModelPriceSnapshot
}

// ModelGateway 是模型网关路径（`/m/{protocol}/…`，M6 L，D-077）的 Host：配置来自 config.ModelGateway，依赖由 app 注入。
type ModelGateway struct {
	// Limits 是请求体大小与读取时限。
	Limits wire.Limits
	// Routes 解析路由组与账户凭据（service 层实现）；为 nil 时开关打开也只鉴权，之后一律 404。
	Routes ModelRouteResolver
	// Plugins 按 plugin_key 注册的插件（自有内核 native.PluginKey 与外部 connector，如 cliproxyapi.PluginKey）；没有
	// 注册插件的连接不参与路由。
	Plugins map[string]modelgateway.Plugin
	// Registry 持有按租户隔离的路由状态（冷却、轮转、并发、每分钟请求数、会话粘连）。为 nil 时每个请求使用新的状态。
	Registry *route.Registry
	// MaxAttempts 是一次请求在首字节之前最多尝试的上游次数（≤ 0 时为 3）。
	MaxAttempts int
	// AccountLimits 是账户的同时请求数与每分钟请求数上限的默认值（0 为不限）；账户自己设置了限制时以账户为准
	// （ModelRoute.AccountLimits）。
	AccountLimits route.Limits
	// Attempts 持久化每次上游尝试（调用前写 dispatching，结束后写终态）；写入失败时拒绝调用上游并返回 503。为 nil 时不记录
	// （只在测试中；应用组装时总是注入）。
	Attempts AttemptRecorder
	// Connections 读取连接供控制面的连接测试（ConnectionTestPath）使用；为 nil 时该端点 404。
	Connections ModelConnectionResolver
	// TestTimeout 是一次连接测试的上限（≤ 0 时为 DefaultConnectionTestTimeout）。
	TestTimeout time.Duration
	// Management 解密外部连接的管理凭据（只供管理端点 ManagementPath 的 self / dedicated 级别使用；`/m/` 不经过它）；为 nil 时这些
	// 级别为 management_not_configured。
	Management ModelManagementResolver
	// ManagementTimeout 是一次管理读取的上限（≤ 0 时为 DefaultManagementTimeout）。
	ManagementTimeout time.Duration
	// KeyRotations 是托管轮换推理 Key（op tokens.rotate，PR E.7）读写的托管对象与推理密钥；为 nil 时轮换为 unsupported。
	KeyRotations ModelKeyRotationStore
	// RotationVerifyWindow 是新 Key 推理探测的重试时间（≤ 0 时为 DefaultRotationVerifyWindow）。
	RotationVerifyWindow time.Duration
	// breaker 在后端拒绝管理凭据后熔断（见 managementBreaker）。
	breaker managementBreaker
	// Metrics 计数允许列表之外被拒的端点并节流记日志；为 nil 时不计数（只在测试中；应用组装时总是注入）。
	Metrics *ModelGatewayMetrics
	// Continuations 保存与解析有状态 continuation 的绑定（Responses 的 previous_response_id，见 modelgateway_continuation.go）；为 nil
	// 时不登记绑定，带 previous_response_id 的请求一律 CONTINUATION_EXPIRED。
	Continuations ContinuationResolver
	// RevisionFencer 在 Gateway 施加冷却清理的瞬间以行级共享锁校验路由组当前已发布版本仍等于请求版本（D-125）。
	// 为 nil 时跳过数据库校验（仅限无数据库单元测试；生产由 app.NewCredentialProxy 注入）。
	RevisionFencer RouteRevisionFencer
	// ContinuationTTL 是绑定的有效期（≤ 0 时为 domain.DefaultContinuationTTL）。
	ContinuationTTL time.Duration
	// PIIRegistry 持有按租户隔离、有界容量的纯内存 PII HMAC 密钥（D-122，不落盘，由 Host 注入）。
	PIIRegistry *pii.Registry
	// ProbeClient 是瞬态协议探测与模型拉取使用的 HTTP 客户端；为 nil 时使用拒绝回环与云元数据的直连客户端（D-124）。
	ProbeClient *http.Client
	// SavedNativeProbeClient 是已保存自有供应商连接测试与模型发现使用的 HTTP 客户端；为 nil 时使用禁用环境代理并阻断 DNS 解析到回环的直连客户端（D-124）。
	SavedNativeProbeClient *http.Client
	// AllowLoopbackProbe 仅供单元测试显式放行 httptest 本地回环地址；生产代码永远为 false，即使设置了 ProbeClient 也会执行 URL 校验。
	AllowLoopbackProbe bool
	// InstanceID 标识当前 Gateway 进程副本（为空时自动生成进程内唯一随机 ID），用于多副本分片健康读取与分片冷却重置的一致性校验（D-125）。
	InstanceID                    string
	instanceIDOnce                sync.Once
	autoInstanceID                string
	probeClientOnce               sync.Once
	defaultProbeClient            *http.Client
	savedNativeProbeOnce          sync.Once
	defaultSavedNativeProbeClient *http.Client
}

func (g *ModelGateway) instanceID() string {
	if g == nil {
		return ""
	}
	if g.InstanceID != "" {
		return g.InstanceID
	}
	g.instanceIDOnce.Do(func() {
		var buf [12]byte
		_, _ = rand.Read(buf[:])
		g.autoInstanceID = "mgwinst_" + hex.EncodeToString(buf[:])
	})
	return g.autoInstanceID
}

// ResolvedUpstreamURL 是连接在某一协议上的已解析上游基址、路径拼接风格与认证头覆盖（D-124）。
type ResolvedUpstreamURL struct {
	URL        *url.URL
	PathStyle  string
	AuthHeader string
}

// ModelRouteResolver 为模型网关解析路由（service 层实现）。两个方法都在调用方的租户作用域内查询，每次请求都查库校验，
// 路由组停用、改发布版本、连接或账户停用立即生效。
type ModelRouteResolver interface {
	// ResolveModelRoute 按请求的模型 slug 找到租户已发布的路由组及其当前发布版本：路由组必须允许 caller 的项目使用；成员只保留
	// 连接启用、允许该项目、目录条目启用且支持成员协议的，并带上连接下启用的账户。找不到或不允许时返回 ErrModelRouteNotFound。
	ResolveModelRoute(ctx context.Context, caller Upstream, model string) (ModelRoute, error)
	// ModelCredential 解密账户的上游凭据（只在本次尝试的内存中使用）：账户与连接必须仍然启用、密钥用途必须是
	// upstream_credential。账户已不可用时返回 ErrCredentialDenied。
	ModelCredential(ctx context.Context, tenantID, providerID, accountID string) (modelgateway.Credential, error)
}

// ModelRoute 是一次请求解析出的路由：路由组、模型 slug、发布版本、策略与成员（含账户），以及每个连接的上游地址。不含凭据。
type ModelRoute struct {
	RouteGroupID string
	// ModelSlug 是路由组对外发布的模型 slug；在 continuation_model_mismatch=ignore 时仍以路由组 slug 作为策略匹配口径。
	ModelSlug  string
	RevisionID string
	Strategy   string
	Members    []route.Member
	// MemberIndexes 与 Members 一一对应：成员在发布版本快照（members_snapshot）中的序号，continuation 绑定按它找回成员。为空时
	// 按 Members 的序号。
	MemberIndexes []int
	// BaseURLs 是连接 ID → 上游地址（兼容未填写 ProviderURLs 的调用方与测试）。
	BaseURLs map[string]*url.URL
	// ProviderURLs 是连接 ID → 上游协议 → 已解析的上游基址与认证头（D-124）。
	ProviderURLs map[string]map[wire.Protocol]ResolvedUpstreamURL
	// AffinityMode / SinkMode / FirstTokenTimeoutSec / PatienceSec 是路由组的 Magpie 对齐调度策略（D-124）。
	AffinityMode         string
	SinkMode             string
	FirstTokenTimeoutSec int32
	PatienceSec          int32
	// AccountLimits 是设置了调度限制的账户（账户 ID → 限制，字段为 nil 时用 ModelGateway.AccountLimits 的默认值）。
	AccountLimits map[string]domain.AccountLimits
	// Prices 与 Members 一一对应：成员所用目录条目在本次请求时的价格快照（没有价格时为 nil），写入用量事件估算费用（阶段 3）。
	Prices []*ModelPriceSnapshot
	// Skipped 是因插件对租户不可用（租户停用或平台禁止）被跳过的成员（不在 Members 中）。没有其他候选时请求以
	// denied / plugin_disabled 结束。
	Skipped []SkippedMember
	// LoopGuard 表示租户开启了模型回复死循环检测（D-122，默认 false）。
	LoopGuard bool
	// StreamContinuation 表示租户开启了跨协议流中断有界续写（D-122，默认 false）。
	StreamContinuation bool
	// PIIMasking 表示租户开启了纯内存规则 PII 脱敏回填（D-122，默认 false；与 D-085 continuation 互斥）。
	PIIMasking bool
	// ContentRoutingEnabled 与 ContentRouting 控制规则意图路由与自有连接决策模型（D-122；与 D-085 continuation 互斥）。
	ContentRoutingEnabled bool
	ContentRouting        *domain.ContentRoutingPolicy
	// DecisionTarget 是已通过租户/项目/原生连接/目录校验的决策模型目标（未配置或不可用时为 nil）。
	DecisionTarget *DecisionTarget
	// Policies 是租户当前启用的声明式模型网关策略规则（D-127，按 priority ASC, id ASC 排序）。
	Policies []domain.ModelGatewayPolicy
}

// SkippedMember 是路由时被跳过的成员：连接、插件与原因（domain.GatewayPluginReason*）。
type SkippedMember struct {
	ProviderID string
	PluginKey  string
	Reason     string
}

// ModelPriceSnapshot 是请求时目录条目的价格（随用量事件保存，看板不追溯修改历史价格）。
type ModelPriceSnapshot struct {
	CatalogEntryID string
	Price          domain.ModelPrice
}

// memberLimits 把成员的账户限制解析为调度限制：默认值来自配置，账户设置的字段覆盖默认值。
func (g *ModelGateway) memberLimits(m route.Member, overrides map[string]domain.AccountLimits) route.Member {
	m.Limits = g.AccountLimits
	for _, acct := range m.Accounts {
		l, ok := overrides[acct]
		if !ok {
			continue
		}
		if m.AccountLimits == nil {
			m.AccountLimits = map[string]route.Limits{}
		}
		conc, rpm := l.Effective(g.AccountLimits.MaxConcurrency, g.AccountLimits.MaxRPM)
		m.AccountLimits[acct] = route.Limits{MaxConcurrency: conc, MaxRPM: rpm}
	}
	return m
}

func (g *ModelGateway) attempts() int {
	if g.MaxAttempts <= 0 {
		return 3
	}
	return g.MaxAttempts
}

// upstreamURL resolves the base URL, path style and auth header for providerID on protocol proto.
// When ProviderURLs has an entry for providerID, it is authoritative — missing a protocol must never
// fall back to another protocol's URL in BaseURLs.
func (rt ModelRoute) upstreamURL(providerID string, proto wire.Protocol) (ResolvedUpstreamURL, bool) {
	if byProto, hasMap := rt.ProviderURLs[providerID]; hasMap {
		if u, ok := byProto[proto]; ok && u.URL != nil {
			return u, true
		}
		return ResolvedUpstreamURL{}, false
	}
	if u := rt.BaseURLs[providerID]; u != nil {
		return ResolvedUpstreamURL{URL: u}, true
	}
	return ResolvedUpstreamURL{}, false
}

// candidateProtocol decides whether a connection configured for backend conversion may send the
// client's protocol directly. The fallback protocol remains the route member's declared backend protocol.
func candidateProtocol(plugin modelgateway.Plugin, conversion string, client, fallback wire.Protocol) (wire.Protocol, bool) {
	if conversion == domain.GatewayConversionBackend {
		manifest := plugin.Manifest()
		if manifest.Kind == modelgateway.KindExternalConnector && slices.Contains(manifest.SupportedProtocols, client) {
			return client, true
		}
	}
	return fallback, false
}

// serveModelGateway 处理 `/m/{protocol}/{path}`：
//
//  1. 协议段必须是已开放的协议（否则 404，不鉴权、不记账）；按实例限流；鉴权是 `/p/` 的第一段（实例当前证书、实例占用计算
//     资源），不满足 403。
//  2. 读取请求体（大小与读取时限受 Limits 约束），只经 meter.ReadRequestMeta 取 model 与 stream（D-076）。
//  3. 按 model 解析租户已发布的路由组版本（不在允许的项目内同样 404），展开为"成员 × 账户"候选，排除客户端协议无法转换到的
//     上游协议与未注册插件的连接；插件对租户不可用的成员已被跳过（ModelRoute.Skipped，逐个记 Info 日志），没有其他候选时
//     403 + denied / plugin_disabled。按租户路由状态排序（冷却、沉底、会话粘连）。
//  4. 依次尝试：每次尝试前才解密该账户的上游凭据（只在内存中），在租户作用域写入一条 dispatching 尝试记录（写不进去就
//     不调用上游，请求以 503 结束），调用插件；首字节之前的可切换失败按顺序有界切换（route.Dispatch），每次切换是同一
//     request_id 下的一条新尝试，上一条在下一条开始前写为终态。全部失败时按客户端协议写 OpenGent 的固定错误（上游错误正文
//     不回显）。
//  5. 写一条请求账本事件：最终尝试的连接与账户、路由组与版本、请求与回答的模型、上游响应 ID 与 meter 提取的 Token；最后
//     一条尝试的终态与事件在同一事务提交。进程在此之前崩溃时尝试保持 dispatching，由周期任务标为 unknown。
//
// 正文只在本请求的内存中（用于协议转换与会话前缀哈希，D-078），不进入日志、事件与错误；上游 Key 只在 Gateway 内存中。
func (p *CredentialProxy) serveModelGateway(w http.ResponseWriter, r *http.Request, instanceID, serial, rest string) {
	seg, path, _ := strings.Cut(rest, "/")
	proto, ok := wire.ParseProtocol(seg)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if !wire.AllowedEndpoint(proto, r.Method, path) {
		// only the inference endpoints: batches, files, fine-tuning… would reach other members' data in the
		// tenant's shared upstream account. Refused before authentication and any upstream call; counted and
		// logged (throttled) so operators see what is refused.
		p.ModelGateway.Metrics.endpointBlocked(p.Logger, proto, r.Method, path, entryInstance, instanceID)
		writeEndpointNotFound(w, proto)
		return
	}
	if !p.allow(w, instanceID, proto) {
		return
	}
	start := time.Now()
	caller, err := p.Resolver.ResolveCaller(r.Context(), instanceID, serial)
	p.dispatchModel(w, r, proto, path, ModelCaller{Upstream: caller, InstanceID: instanceID}, err, start)
}

// ModelCaller 是模型网关请求的调用方：账本归属（租户、项目、成员、target_scope）与身份来源。实例流量以实例证书鉴权
// （InstanceID）；实例外的调用方以虚拟 Key 鉴权（VirtualKeyID，可选绑定实例），并可带 Key 的路由组与模型名限制。
type ModelCaller struct {
	Upstream
	// InstanceID 是实例证书中的实例，或虚拟 Key 绑定的实例（没有绑定时为空）。
	InstanceID string
	// VirtualKeyID 不为空时调用方是虚拟 Key（账本 caller_kind = virtual_key）。
	VirtualKeyID string
	// RouteGroupIDs 与 ModelPatterns 是虚拟 Key 的限制（空为不限制）：不允许的模型与不存在的模型一样 404。
	RouteGroupIDs []string
	ModelPatterns []string
}

// callerKind 是账本的 caller_kind。
func (c ModelCaller) callerKind() string {
	if c.VirtualKeyID != "" {
		return domain.LLMCallerVirtualKey
	}
	return domain.LLMCallerInstance
}

// stickyScope 是会话粘连键的调用方部分（同一实例或同一虚拟 Key 的会话才粘连）。
func (c ModelCaller) stickyScope() string {
	if c.VirtualKeyID != "" {
		return "vk:" + c.VirtualKeyID
	}
	return c.InstanceID
}

// dispatchModel 是 `/m/` 鉴权之后的公共部分（实例证书与虚拟 Key 两个入口共用）：authErr 是调用方鉴权的结果
// （ErrCredentialDenied 时 403，其他错误 503）。之后的路由、凭据与账本都只在调用方租户的作用域内进行。
func (p *CredentialProxy) dispatchModel(w http.ResponseWriter, r *http.Request, proto wire.Protocol, path string, mc ModelCaller,
	authErr error, start time.Time,
) {
	g := p.ModelGateway
	caller, instanceID, err := mc.Upstream, mc.InstanceID, authErr
	rec := modelRequest{proxy: p, r: r, up: caller, instanceID: instanceID, path: domain.LLMPathModelGateway, start: start}
	rec.gateway.RequestID = ids.New(ids.ModelRequest)
	rec.gateway.CallerKind, rec.gateway.VirtualKeyID = mc.callerKind(), mc.VirtualKeyID
	rec.gateway.ClientProtocol = string(proto)
	cw := &countingWriter{ResponseWriter: w, status: http.StatusOK}
	var (
		status              int
		outcome, errorClass string
		bytesIn             int64
		attempts            int
		// wrote 表示插件已向实例写出上游响应（OpenGent 自己写的错误不算首字节）。
		wrote bool
		// continuation 表示请求继续上游保存的回复（Responses 的 previous_response_id，按绑定路由）。
		continuation bool
	)
	defer func() {
		if wrote {
			rec.firstByte = cw.first
		}
		if !rec.record(status, outcome, errorClass, bytesIn, cw.n) && rec.gateway.FinalAttempt != nil {
			// the terminal event was not written: still close the last attempt (left dispatching it would turn unknown)
			g.finishAttempt(r.Context(), p, rec.gateway.FinalAttempt)
		}
		p.Logger.InfoContext(r.Context(), "model gateway request",
			"instance_id", instanceID, "virtual_key_id", mc.VirtualKeyID, "tenant_id", caller.TenantID, "protocol", string(proto), "method", r.Method,
			"status", status, "outcome", outcome, "error_class", errorClass, "route_group_id", rec.gateway.RouteGroupID,
			"revision_id", rec.gateway.RevisionID, "provider_id", rec.gateway.ProviderID, "account_id", rec.gateway.AccountID,
			"attempts", attempts, "continuation", continuation, "usage_status", rec.gateway.UsageStatus,
			"duration_ms", time.Since(start).Milliseconds())
	}()
	fail := func(code int, o, class string, e errs.Code, msg string) {
		status, outcome, errorClass = code, o, class
		wire.WriteError(cw, proto, code, e, msg)
	}
	switch {
	case errors.Is(err, ErrCredentialDenied):
		fail(http.StatusForbidden, domain.LLMStatusDenied, domain.LLMErrorDenied, errs.CodePermissionDenied, "model gateway access denied")
		return
	case err != nil:
		p.Logger.ErrorContext(r.Context(), "resolve model gateway caller", "instance_id", instanceID, "error", err)
		fail(http.StatusServiceUnavailable, domain.LLMStatusFailed, domain.LLMErrorInternal, errs.CodeUnavailable, "model gateway unavailable")
		return
	}

	body, code, err := wire.ReadRequestBody(cw, r, g.Limits)
	defer clear(body)
	bytesIn = int64(len(body))
	if err != nil {
		msg, e := "the request body could not be read", errs.CodeInvalidArgument
		if code == http.StatusRequestEntityTooLarge {
			msg, e = "the request body is too large", errs.CodePayloadTooLarge
		}
		fail(code, domain.LLMStatusFailed, domain.LLMErrorBadRequest, e, msg)
		return
	}
	if err := wire.RejectAmbiguousRequestKeys(proto, body); err != nil {
		fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeInvalidArgument,
			"the request must not contain duplicate or non-canonical JSON fields")
		return
	}
	meta, err := meter.ReadRequestMeta(body)
	if err != nil || meta.Model == "" {
		fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeInvalidArgument,
			"the request must be a JSON object naming a model")
		return
	}
	rec.gateway.RequestedModel = meta.Model
	// Responses 的上游保存状态（D-085）：previous_response_id 继续上游保存的回复（按绑定路由，见 modelgateway_continuation.go）；
	// conversation 对象不支持；store 决定回复是否可被继续。Anthropic / Chat 没有服务端状态。
	var rs meter.ResponsesState
	if proto == wire.Responses {
		if rs, err = meter.ReadResponsesState(body); err != nil {
			fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeInvalidArgument,
				"the request must be a JSON object naming a model")
			return
		}
		switch {
		case rs.Conversation:
			fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeContinuationUnsupported,
				"conversation objects are not supported through the model gateway; use previous_response_id or send the full input")
			return
		case rs.PreviousResponseID != "" && !domain.ValidResponseID(rs.PreviousResponseID):
			fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeContinuationExpired, continuationExpiredMessage)
			return
		}
	}
	continuation = rs.PreviousResponseID != ""

	var rt ModelRoute
	switch {
	case g.Routes == nil || !domain.VirtualKeyAllowsModel(mc.ModelPatterns, meta.Model):
		// a model outside the virtual key's patterns is as unavailable as an unknown one
		err = ErrModelRouteNotFound
	case continuation:
		// the bound connection and revision only: no other candidate, never the newest revision
		rt, err = g.continuationRoute(r.Context(), p, mc, meta.Model, rs.PreviousResponseID)
	default:
		rt, err = g.Routes.ResolveModelRoute(r.Context(), caller, meta.Model)
		if err == nil && !domain.VirtualKeyAllowsRouteGroup(mc.RouteGroupIDs, rt.RouteGroupID) {
			rt, err = ModelRoute{}, ErrModelRouteNotFound
		}
	}
	switch {
	case errors.Is(err, ErrContinuationNotFound):
		fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeContinuationExpired, continuationExpiredMessage)
		return
	case errors.Is(err, ErrContinuationRevoked):
		fail(http.StatusForbidden, domain.LLMStatusDenied, domain.LLMErrorDenied, errs.CodeContinuationRevoked, continuationRevokedMessage)
		return
	case errors.Is(err, ErrContinuationModelMismatch):
		fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeInvalidArgument,
			"a continuation must name the model of the response it continues")
		return
	case errors.Is(err, ErrModelRouteNotFound):
		fail(http.StatusNotFound, domain.LLMStatusDenied, domain.LLMErrorDenied, errs.CodeNotFound, "the model is not available to this caller")
		return
	case err != nil:
		p.Logger.ErrorContext(r.Context(), "resolve model route", "instance_id", instanceID, "tenant_id", caller.TenantID, "error", err)
		fail(http.StatusServiceUnavailable, domain.LLMStatusFailed, domain.LLMErrorInternal, errs.CodeUnavailable, "model gateway unavailable")
		return
	}
	rec.gateway.RouteGroupID, rec.gateway.RevisionID = rt.RouteGroupID, rt.RevisionID
	for _, skip := range rt.Skipped {
		p.Logger.InfoContext(r.Context(), "model gateway route member skipped", "instance_id", instanceID, "tenant_id", caller.TenantID,
			"route_group_id", rt.RouteGroupID, "provider_id", skip.ProviderID, "plugin_key", skip.PluginKey, "reason", skip.Reason)
	}

	members := make([]route.Member, len(rt.Members))
	for i, m := range rt.Members {
		members[i] = g.memberLimits(m, rt.AccountLimits)
	}
	// stateless is set when a continuation's bound member is reached through a plugin that cannot keep it on one
	// upstream account (an external backend schedules across its own channels / accounts)
	stateless := false
	cands := route.Candidates(members, func(m route.Member) bool {
		plugin, plugged := g.Plugins[m.PluginKey]
		if !plugged {
			return false
		}
		up, _ := candidateProtocol(plugin, m.Conversion, proto, m.Protocol)
		if _, hasURL := rt.upstreamURL(m.ProviderID, up); !hasURL {
			return false
		}
		if !continuation {
			return up == proto || translate.Supported(proto, up)
		}
		// a continuation is only understood by the upstream that stored the response: same protocol, no translation,
		// and a plugin that keeps it on that upstream account
		if up != proto {
			return false
		}
		if !keepsContinuations(plugin, m.SingleUpstreamAccount) {
			stateless = true
			return false
		}
		return true
	})
	for i := range cands {
		// an external backend may refuse one protocol and serve the others with the same key (Sub2API's
		// allow_messages_dispatch): its 403 rests the connection on the protocol it received only (item 194)
		if plugin := g.Plugins[cands[i].PluginKey]; plugin.Manifest().Kind == modelgateway.KindExternalConnector {
			cands[i].ProtocolScope, _ = candidateProtocol(plugin, cands[i].Conversion, proto, cands[i].Protocol)
		}
	}
	if continuation && len(cands) == 0 && stateless {
		// bound before the plugin stopped declaring the capability: never sent on as if the backend kept it
		fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeContinuationUnsupported, continuationUnsupportedMessage)
		return
	}
	if continuation && len(cands) == 0 {
		fail(http.StatusForbidden, domain.LLMStatusDenied, domain.LLMErrorDenied, errs.CodeContinuationRevoked, continuationRevokedMessage)
		return
	}
	isInferencePath := strings.Trim(path, "/") == translate.Path(proto)
	policyModelSlug := rt.ModelSlug
	if policyModelSlug == "" {
		policyModelSlug = meta.Model
	}
	contentRoutingActive := rt.ContentRoutingEnabled && rt.ContentRouting.Active()
	enforcedContentPolicyActive := rt.ContentRoutingEnabled && mgpolicy.AnyEnforcedNeedsContentFor(
		rt.Policies, mc.callerKind(), caller.ProjectID, rt.RouteGroupID, policyModelSlug, string(proto),
	)
	contentPolicyActive := rt.ContentRoutingEnabled && mgpolicy.AnyNeedsContentFor(
		rt.Policies, mc.callerKind(), caller.ProjectID, rt.RouteGroupID, policyModelSlug, string(proto),
	)
	if continuation && (rt.PIIMasking || contentRoutingActive || enforcedContentPolicyActive) {
		// D-122 §3③ / D-127: PII masking, per-turn content routing, and matching enforced content-inspection policies are mutually exclusive with D-085 stateful continuation.
		fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeContinuationUnsupported, continuationPhase3ConflictMessage)
		return
	}
	// 租户级声明式策略规则预派发评估（D-127）：纯内存 O(N) 有界计算，不记录提示词或正文。
	recordPolicyMatch := func(m mgpolicy.MatchedPolicy, acts []string) {
		if len(acts) == 0 {
			return
		}
		for _, act := range acts {
			g.Metrics.policyEvaluated(m.Mode, act)
		}
		p.Logger.InfoContext(r.Context(), "model gateway policy matched",
			"tenant_id", caller.TenantID, "route_group_id", rt.RouteGroupID,
			"policy_id", m.PolicyID, "mode", m.Mode, "actions", acts)
	}
	var policyRes mgpolicy.Result
	if len(rt.Policies) > 0 {
		pin := mgpolicy.Input{
			CallerKind:   mc.callerKind(),
			ProjectID:    caller.ProjectID,
			RouteGroupID: rt.RouteGroupID,
			ModelSlug:    policyModelSlug,
			Protocol:     string(proto),
			Stream:       meta.Stream,
			RequestBytes: bytesIn,
			NowUTC:       p.now().UTC(),
		}
		if !continuation && contentPolicyActive {
			f, ok := mgpolicy.ExtractFeatures(proto, body)
			if !ok {
				fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeInvalidArgument,
					"the request must be a JSON object naming a model")
				return
			}
			pin.ContentAvailable = true
			pin.HasTools = f.HasTools
			pin.HasImages = f.HasImages
			pin.MessageChars = f.MessageChars
		}
		policyRes = mgpolicy.Evaluate(rt.Policies, pin)
		for _, m := range policyRes.Matched {
			if m.Mode == domain.PolicyModeAuditOnly {
				recordPolicyMatch(m, m.Actions.ActionNames())
			}
		}
		if policyRes.Denied {
			for _, m := range policyRes.Enforced {
				recordPolicyMatch(m, m.Actions.ActionNames())
			}
			fail(http.StatusForbidden, domain.LLMStatusDenied, domain.LLMErrorDenied, errs.CodePolicyDenied,
				"request denied by tenant model gateway policy")
			return
		}
		if continuation && policyRes.RequirePIIRedaction {
			// D-122 §3③ / D-127: policy-enforced PII masking is also mutually exclusive with D-085 stateful continuation.
			fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeContinuationUnsupported, continuationPhase3ConflictMessage)
			return
		}
	}
	if len(cands) == 0 && len(rt.Skipped) > 0 {
		// every usable member was skipped because its plugin is disabled for the tenant (or denied by the platform)
		fail(http.StatusForbidden, domain.LLMStatusDenied, domain.LLMErrorPluginDisabled, errs.CodeModelGatewayPluginDisabled,
			"the model gateway plugin serving this model is disabled for this tenant")
		return
	}
	if len(cands) == 0 {
		fail(http.StatusServiceUnavailable, domain.LLMStatusFailed, domain.LLMErrorUpstreamUnreachable, errs.CodeUnavailable,
			"no upstream is available for this model")
		return
	}
	// Record non-deny enforced policy actions only once dispatch is permitted and only for actions actually applied on this path/turn.
	for _, m := range policyRes.Enforced {
		eff := m.Actions
		if !isInferencePath {
			eff.CapMaxTokens = nil
			eff.SetReasoningEffort = ""
		}
		if continuation {
			eff.PreferProviderIDs = nil
		}
		recordPolicyMatch(m, eff.ActionNames())
	}
	// Compute session prefix hash, turn marker, and token estimate from the original request body BEFORE
	// PII masking or CapMaxTokens JSON compaction so stickiness stays identical across capped/uncapped turns.
	origPrefixHash := translate.PrefixHash(proto, body)
	origIsNewUserTurn := translate.IsNewUserTurn(proto, body)
	origReqTokens := int64(len(body) / 4)

	// PII masking (D-122 §3② / D-127): purely in memory, skips historical thinking blocks,
	// runs before content routing / decision model so even decision excerpts are masked.
	effectivePIIMasking := rt.PIIMasking || policyRes.RequirePIIRedaction
	reqBody := body
	var piiSess *pii.Session
	if effectivePIIMasking {
		piiSess = p.piiSession(caller.TenantID)
		defer piiSess.Clear()
		if masked, changed := pii.MaskRequestBody(proto, body, piiSess); changed {
			reqBody = masked
			defer clear(masked)
		}
	}
	if isInferencePath && policyRes.CapMaxTokens != nil {
		if capped, changed := mgpolicy.CapMaxTokens(proto, reqBody, *policyRes.CapMaxTokens); changed {
			reqBody = capped
			defer clear(capped)
		}
	}

	state := p.routeState(caller.TenantID)
	affinityMode := rt.AffinityMode
	if affinityMode == "" {
		affinityMode = route.AffinitySession
	}
	sticky := ""
	if len(cands) > 1 && !continuation && !contentRoutingActive && affinityMode != route.AffinityOff {
		sticky = route.SessionKey(mc.stickyScope()+"|"+rt.RevisionID, r.Header, origPrefixHash)
	}
	routePolicy := route.Policy{
		Strategy:          rt.Strategy,
		AffinityMode:      affinityMode,
		SinkMode:          rt.SinkMode,
		FirstTokenTimeout: time.Duration(rt.FirstTokenTimeoutSec) * time.Second,
		Patience:          time.Duration(rt.PatienceSec) * time.Second,
		RequestTokens:     origReqTokens,
		IsNewUserTurn:     origIsNewUserTurn,
	}
	ordered := state.OrderWithPolicy(rt.RevisionID, cands, sticky, routePolicy)
	budget := g.attempts()
	contentAppliedEffort := false
	if continuation {
		// no transparent retry or failover: the bound candidate once (plan §4.4)
		ordered, budget = cands[:1], 1
	} else {
		if isInferencePath && contentRoutingActive {
			var routedBody []byte
			ordered, routedBody, _, contentAppliedEffort = g.applyContentRouting(r.Context(), p, r, proto, mc, rt, ordered, reqBody, routePolicy.RequestTokens)
			if len(routedBody) > 0 && (len(reqBody) == 0 || &routedBody[0] != &reqBody[0]) {
				reqBody = routedBody
				defer clear(routedBody)
			}
		}
		if len(policyRes.PreferProviderIDs) > 0 {
			ordered = mgpolicy.PreferProviders(ordered, policyRes.PreferProviderIDs, routePolicy.RequestTokens, func(c route.Candidate) bool {
				_, resting := state.RestOf(c)
				return resting
			})
		}
	}
	if isInferencePath && policyRes.SetReasoningEffort != "" {
		if rewritten := contentroute.ApplyReasoningEffort(proto, reqBody, policyRes.SetReasoningEffort); len(rewritten) > 0 && (len(reqBody) == 0 || &rewritten[0] != &reqBody[0]) {
			reqBody = rewritten
			defer clear(rewritten)
		}
		contentAppliedEffort = true
	}
	// a stored Responses reply can be continued later: bind it to the connection, account and revision that produced it
	// (mutually exclusive with PII masking, per-turn content routing, and enforced content-inspection policies per D-122 §3③ / D-127)
	bindable := g.Continuations != nil && proto == wire.Responses && rs.Stored() &&
		isInferencePath && !effectivePIIMasking && !contentRoutingActive && !enforcedContentPolicyActive
	bindCaller := mc.continuationCaller()

	var (
		// last 是最后一条尝试（rec.gateway.FinalAttempt）的结果，它的用量写在请求终态事件上；被替换的尝试的用量随其终态写入
		// 尝试用量事件（lastUsage），两者不重复。
		last      modelgateway.CallResult
		lastUsage *ModelAttemptUsage
		lastSent  time.Time
		// called 是真正发往上游的尝试数（有持久记录的尝试），lastCalled 是其中最后一个。
		called       int
		lastCalled   route.Candidate
		notPersisted bool
	)
	dispatchOpts := route.DispatchOptions{
		Budget:            budget,
		Group:             rt.RevisionID,
		Strategy:          rt.Strategy,
		FirstTokenTimeout: routePolicy.FirstTokenTimeout,
		Patience:          routePolicy.Patience,
		RequestTokens:     routePolicy.RequestTokens,
	}
	if continuation {
		dispatchOpts.FirstTokenTimeout = 0
		dispatchOpts.Patience = 0
	}
	out := state.DispatchWithOptions(r.Context(), ordered, dispatchOpts, func(ctx context.Context, c route.Candidate, firstTokenTimeout time.Duration) (bool, error) {
		cred, err := g.Routes.ModelCredential(ctx, caller.TenantID, c.ProviderID, c.AccountID)
		switch {
		case errors.Is(err, ErrCredentialDenied):
			// the account was disabled or removed since the route was read: try the next one (the previous attempt, if
			// any, stays the final one and keeps its usage for the terminal event)
			return false, modelgateway.NewError(modelgateway.ErrorAuth, 0, nil)
		case err != nil:
			p.Logger.ErrorContext(ctx, "load model gateway credential", "tenant_id", caller.TenantID,
				"provider_id", c.ProviderID, "account_id", c.AccountID, "error", err)
			return false, modelgateway.NewError(modelgateway.ErrorInternal, 0, nil)
		}
		// the previous attempt failed before its first byte: close it before the next one starts, with its usage as an
		// attempt usage event (it is no longer the final attempt, so the terminal event will not carry it)
		if prev := rec.gateway.FinalAttempt; prev != nil {
			prev.Usage = lastUsage
			g.finishAttempt(ctx, p, prev)
			rec.gateway.FinalAttempt, last, lastUsage = nil, modelgateway.CallResult{}, nil
		}
		attempt := ModelAttempt{
			AttemptID: ids.New(ids.LLMAttempt), RequestID: rec.gateway.RequestID, AttemptNo: called + 1,
			TenantID: caller.TenantID, ProjectID: caller.ProjectID, UserID: caller.UserID, InstanceID: instanceID,
			CallerKind: mc.callerKind(), VirtualKeyID: mc.VirtualKeyID, TargetScope: targetScope(caller), RouteGroupID: rt.RouteGroupID, RevisionID: rt.RevisionID,
			ProviderID: c.ProviderID, AccountID: c.AccountID, RequestedModel: meta.Model, StartedAt: p.now().UTC(),
			Continuation: continuation,
		}
		if err := g.startAttempt(ctx, p, attempt); err != nil {
			last = modelgateway.CallResult{}
			if ctx.Err() != nil {
				return false, modelgateway.NewError(modelgateway.ErrorClientAborted, 0, ctx.Err())
			}
			p.Logger.ErrorContext(ctx, "persist model gateway attempt", "tenant_id", caller.TenantID,
				"request_id", attempt.RequestID, "provider_id", c.ProviderID, "account_id", c.AccountID, "error", err)
			notPersisted = true
			return false, modelgateway.NewError(modelgateway.ErrorInternal, 0, errAttemptNotPersisted)
		}
		called, lastCalled = called+1, c
		sent := time.Now()
		lastSent = sent
		plugin := g.Plugins[c.PluginKey]
		upstreamProtocol, direct := candidateProtocol(plugin, c.Conversion, proto, c.Protocol)
		if c.Conversion == domain.GatewayConversionBackend && !direct {
			p.Logger.DebugContext(ctx, "external connector does not support client protocol; falling back to OpenGent conversion",
				"plugin_key", c.PluginKey, "provider_id", c.ProviderID, "client_protocol", string(proto),
				"backend_protocol", string(c.Protocol))
		}
		resolved, _ := rt.upstreamURL(c.ProviderID, upstreamProtocol)
		if c.PluginKey == native.PluginKey && resolved.AuthHeader != "" {
			cred.Header = resolved.AuthHeader
		}
		callBody := reqBody
		if isInferencePath && c.ReasoningEffort != "" && !contentAppliedEffort && !continuation {
			if rewritten := contentroute.ApplyReasoningEffort(proto, reqBody, c.ReasoningEffort); len(rewritten) > 0 && (len(reqBody) == 0 || &rewritten[0] != &reqBody[0]) {
				callBody = rewritten
				defer clear(rewritten)
			}
		}
		var dst http.ResponseWriter = cw
		var bw *continuationWriter
		if bindable && upstreamProtocol == wire.Responses && keepsContinuations(plugin, c.SingleUpstreamAccount) {
			// only a reply the upstream stored on the same protocol can be continued there (a translated one cannot), and
			// only through a plugin that keeps the continuation on that upstream account (plan §4.4: otherwise the
			// stateful capability is not offered and continuing the reply gets CONTINUATION_EXPIRED)
			bw = &continuationWriter{ResponseWriter: cw, onEnd: func(id string) { g.recordContinuation(ctx, p, bindCaller, rt, c, id) }}
			dst = bw
		}
		var piiRW *pii.ResponseWriter
		if piiSess != nil && piiSess.HasReplacements() {
			piiRW = pii.NewResponseWriter(dst, proto, piiSess)
			dst = piiRW
		}
		res, err := plugin.Call(ctx, modelgateway.CallRequest{
			Upstream: modelgateway.Upstream{
				BaseURL: resolved.URL, PathStyle: resolved.PathStyle, Protocol: upstreamProtocol, Model: c.BackendModel, Credential: cred,
				EffortRoundDown: c.EffortRoundDown,
			},
			Protocol: proto, Method: r.Method, Path: path, Query: r.URL.RawQuery, Header: r.Header, Body: callBody, Meta: meta,
			RequestID: attempt.RequestID, AttemptID: attempt.AttemptID, LoopGuard: rt.LoopGuard,
			StreamContinuation: rt.StreamContinuation, FirstTokenTimeout: firstTokenTimeout,
		}, dst)
		if piiRW != nil && res.Wrote {
			if ferr := piiRW.Finish(); ferr != nil && err == nil {
				err = modelgateway.NewError(modelgateway.ErrorUpstreamStream, res.StatusCode, ferr)
			}
		}
		if bw != nil && !bw.fired && err == nil && res.Complete {
			// a non-streaming reply (or a stream whose last event was not seen on the way): bind it now
			g.recordContinuation(ctx, p, bindCaller, rt, c, res.Usage.ResponseID)
		}
		last = res
		if g.Attempts != nil {
			rec.gateway.FinalAttempt = attemptResult(attempt, res, err, sent, cw.first, p.now())
			lastUsage = attemptUsage(res)
			if c.Member < len(rt.Prices) {
				lastUsage.Price = rt.Prices[c.Member]
			}
		}
		return res.Wrote, err
	})
	attempts, wrote = called, out.Wrote
	switch {
	case called > 0:
		rec.gateway.ProviderID, rec.gateway.AccountID = lastCalled.ProviderID, lastCalled.AccountID
		if lastCalled.Member < len(rt.Prices) {
			rec.gateway.Price = rt.Prices[lastCalled.Member]
		}
	case out.Tried > 0 && !notPersisted:
		// every candidate's credential was refused before any call
		rec.gateway.ProviderID, rec.gateway.AccountID = out.Last.ProviderID, out.Last.AccountID
	}
	usageOf(&rec.gateway, last)
	if proto == wire.Responses {
		// a stored Responses reply's ID reads the reply back from the upstream account: the ledger keeps the hash of
		// every Responses reply's ID (store=false included, one rule for the column)
		rec.gateway.BackendRequestID = domain.ContinuationRef(rec.gateway.BackendRequestID)
	}
	if notPersisted && errors.Is(out.Err, errAttemptNotPersisted) {
		fail(http.StatusServiceUnavailable, domain.LLMStatusFailed, domain.LLMErrorInternal, errs.CodeUnavailable, "model gateway unavailable")
		return
	}
	outcome, errorClass = llmOutcome(out.Err)
	status = cw.status
	if out.Err != nil && !out.Wrote {
		native.WriteError(cw, proto, out.Err)
		status = cw.status
	}
	if out.Err == nil {
		if totalTokens := int64(last.Usage.Input + last.Usage.Output + last.Usage.CacheRead + last.Usage.CacheWrite); totalTokens > 0 {
			state.RecordUsage(out.Last, totalTokens)
		}
		if !last.FirstContentAt.IsZero() && !lastSent.IsZero() {
			ttft := last.FirstContentAt.Sub(lastSent)
			streamDur := time.Since(last.FirstContentAt)
			state.RecordSpeed(out.Last, ttft, int64(last.Usage.Output), streamDur)
		}
		if sticky != "" && !continuation {
			cacheTokens := int64(last.Usage.CacheRead + last.Usage.CacheWrite)
			state.StickWithUsage(sticky, out.Last, cacheTokens)
		}
	}
}

// continuationExpiredMessage / continuationRevokedMessage 是 continuation 被拒绝时的固定文案（不含响应 ID，不区分查不到的原因）。
const (
	continuationExpiredMessage = "this response cannot be continued through the model gateway (it is unknown, expired or was not stored); start a new conversation"
	continuationRevokedMessage = "the connection or route that served this conversation is no longer available; start a new conversation"
	// continuationUnsupportedMessage is for a binding whose plugin no longer offers stateful continuation.
	continuationUnsupportedMessage = "this connection does not support continuing stored responses through the model gateway; send the full input or start a new conversation"
	// continuationPhase3ConflictMessage is returned when D-085 continuation is used while PII masking or content routing is enabled (D-122 §3③).
	continuationPhase3ConflictMessage = "stateful continuations (previous_response_id) cannot be used when PII masking or content-based routing is enabled; send the full input"
)

// writeEndpointNotFound 拒绝不在允许列表中的模型网关端点（wire.AllowedEndpoint）：404，按协议的错误格式，不鉴权、不记账
// （调用方先经 ModelGatewayMetrics.endpointBlocked 计数并节流记日志）。
func writeEndpointNotFound(w http.ResponseWriter, proto wire.Protocol) {
	wire.WriteError(w, proto, http.StatusNotFound, errs.CodeNotFound, "this endpoint is not available through the model gateway")
}

// startAttempt 在调用上游之前写入尝试记录（带超时；客户端断开时随请求取消，此时不再调用上游）。Attempts 为 nil 时不记录。
func (g *ModelGateway) startAttempt(ctx context.Context, p *CredentialProxy, a ModelAttempt) error {
	if g.Attempts == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, p.usageTimeout())
	defer cancel()
	return g.Attempts.StartAttempt(ctx, a)
}

// finishAttempt 写入一条尝试的终态：脱离请求取消（客户端中止的尝试也要记为 aborted）；失败只记 Warn（记录保持
// dispatching，由周期任务标为 unknown）。
func (g *ModelGateway) finishAttempt(ctx context.Context, p *CredentialProxy, r *ModelAttemptResult) {
	if g.Attempts == nil || r == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.usageTimeout())
	defer cancel()
	if err := g.Attempts.FinishAttempt(ctx, *r); err != nil {
		p.Logger.WarnContext(ctx, "finish model gateway attempt", "tenant_id", r.TenantID, "request_id", r.RequestID,
			"attempt_id", r.AttemptID, "error", err)
	}
}

// attemptResult is the attempt's terminal state from the plugin's result: its outcome and error class as the
// ledger's (llmOutcome), the upstream status code (the code written to the client on success), and the time
// to the first byte written to the client when it wrote any.
func attemptResult(a ModelAttempt, res modelgateway.CallResult, err error, sent, first, now time.Time) *ModelAttemptResult {
	status, class := llmOutcome(err)
	code := res.StatusCode
	var e *modelgateway.Error
	if errors.As(err, &e) && e.StatusCode != 0 {
		code = e.StatusCode
	}
	if code < 100 || code > 599 {
		code = 0
	}
	r := &ModelAttemptResult{
		TenantID: a.TenantID, RequestID: a.RequestID, AttemptID: a.AttemptID, Status: status, ErrorClass: class,
		StatusCode: int32(code), //nolint:gosec // HTTP 状态码在 int32 范围内
		Wrote:      res.Wrote, LatencyMS: max(now.Sub(a.StartedAt).Milliseconds(), 0), FinishedAt: now.UTC(),
		BackendTraceID: modelgateway.CleanTraceID(res.BackendTraceID),
	}
	if res.Wrote && !first.IsZero() {
		r.FirstByteMS = max(first.Sub(sent).Milliseconds(), 0)
	}
	return r
}

// targetScope is the caller's target scope as the ledger records it (tenant when unset).
func targetScope(up Upstream) string {
	if up.TargetScope == "" {
		return domain.LLMTargetTenant
	}
	return up.TargetScope
}

// routeState 是租户的路由状态；没有注入 Registry 时每个请求用新的状态（只在测试中）。
func (p *CredentialProxy) routeState(tenantID string) *route.State {
	if p.ModelGateway.Registry == nil {
		return route.NewRegistry(route.Options{Clock: p.Clock}).Tenant(tenantID)
	}
	return p.ModelGateway.Registry.Tenant(tenantID)
}

// usageOf fills the event's served model, response ID and tokens from the last attempt's metered usage
// (D-076): complete when the reply reported its usage and ended whole, partial when it reported some and
// was cut short, unknown when it reported none (never counted as 0).
func usageOf(e *ModelRequestEvent, res modelgateway.CallResult) {
	u := attemptUsage(res)
	e.ServedModel, e.BackendRequestID = u.ServedModel, res.Usage.ResponseID
	e.UsageStatus = u.UsageStatus
	e.InputTokens, e.OutputTokens = u.InputTokens, u.OutputTokens
	e.CacheReadTokens, e.CacheWriteTokens = u.CacheReadTokens, u.CacheWriteTokens
	e.WebSearchRequests = u.WebSearchRequests
}

// attemptUsage is one attempt's metered usage by the same rule as usageOf (tokens are 0 when unknown).
func attemptUsage(res modelgateway.CallResult) *ModelAttemptUsage {
	u := res.Usage
	out := &ModelAttemptUsage{ServedModel: u.Served, UsageStatus: domain.LLMUsageUnknown}
	if u.Input+u.Output+u.CacheRead+u.CacheWrite+u.WebSearchRequests == 0 {
		return out
	}
	out.UsageStatus = domain.LLMUsagePartial
	if res.Complete && !res.StreamFailed {
		out.UsageStatus = domain.LLMUsageComplete
	}
	out.InputTokens, out.OutputTokens = int64(u.Input), int64(u.Output)
	out.CacheReadTokens, out.CacheWriteTokens = int64(u.CacheRead), int64(u.CacheWrite)
	out.WebSearchRequests = int64(u.WebSearchRequests)
	return out
}

// llmOutcome maps a plugin error to the ledger's status and error class (domain.LLM*): credential refusals
// and rate limits are upstream_http failures, an unsupported request a bad request.
func llmOutcome(err error) (outcome, errorClass string) {
	switch modelgateway.Classify(err) {
	case "":
		return domain.LLMStatusSucceeded, domain.LLMErrorNone
	case modelgateway.ErrorClientAborted:
		return domain.LLMStatusAborted, domain.LLMErrorClientAborted
	case modelgateway.ErrorBadRequest, modelgateway.ErrorUnsupported:
		return domain.LLMStatusFailed, domain.LLMErrorBadRequest
	case modelgateway.ErrorAuth, modelgateway.ErrorRateLimited, modelgateway.ErrorUpstreamHTTP:
		return domain.LLMStatusFailed, domain.LLMErrorUpstreamHTTP
	case modelgateway.ErrorUpstreamUnreachable:
		return domain.LLMStatusFailed, domain.LLMErrorUpstreamUnreachable
	case modelgateway.ErrorUpstreamStream:
		return domain.LLMStatusFailed, domain.LLMErrorUpstreamStream
	case modelgateway.ErrorLoopDetected:
		return domain.LLMStatusFailed, domain.LLMErrorLoopDetected
	}
	return domain.LLMStatusFailed, domain.LLMErrorInternal
}
