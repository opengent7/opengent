// Package connector 是外部模型网关 connector（plugin_kind=external_connector，connection_mode=external_service，
// plan §6.1、§6.2、§6.4，阶段 2 第 1 步）的公共框架：CLIProxyAPI / New API / Sub2API 各自只描述后端（Backend），
// 数据通道、错误分类、取消与期限由这里统一实现，三个 connector 遵循同一契约 og-model-gateway-plugin-v1。
//
// 边界：
//   - 外部后端是独立部署的服务，OpenGent 不链接其代码，只经它的推理 API（HTTP）调用；它的内部账户池、订阅刷新与
//     协议转换留在后端。
//   - 推理只用连接的推理凭据（Host 解密后经 Upstream.Credential 交给本次调用，只在 Gateway 内存中）；管理凭据与
//     管理通道不经过 Call / Health / ValidateConnection。管理能力按统一词表与级别声明（Backend.CapabilityTiers，plan §6.1.1），
//     经 ManagementPlugin 的方法与带允许列表的管理客户端执行（management.go），未实现的一律是 unsupported。
//   - 数据通道复用自有内核（native）的 HTTP 发送、同协议直通、流式复制与 meter 计量；Host 给出的上游协议
//     （Upstream.Protocol）与客户端协议不同时的正文转换在 modelgateway/translate（D-078），connector 本身不读、不改正文。
//     连接的 conversion=backend 时 Host 把客户端协议作为上游协议（manifest 声明支持时），由后端转换。
//   - 上游错误只按状态码与错误对象的 type / code 分类（native），错误正文、请求头值与凭据不进入错误、日志与结果。
//
// 当前形态是 Gateway 进程内的 connector（不另起 worker 进程），见 plan §6.2 的说明。
package connector

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

// 发给外部后端的关联头：Host 的请求与尝试 ID（不透明，不含正文派生内容），供结果未知的尝试按后端日志对账。
const (
	// HeaderRequestID 关联 Host 请求，供后端按不透明 ID 对账。
	HeaderRequestID = "X-OpenGent-Request-Id"
	// HeaderAttemptID 区分同一 Host 请求中的多次上游尝试。
	HeaderAttemptID = "X-OpenGent-Attempt-Id"
)

// 外部 connector 的凭据用途（与 domain.SecretPurposeBackend* 一致）：推理与管理分开保存，不能互相借用。
const (
	// PurposeBackendInference 标记只能用于推理通道的后端凭据。
	PurposeBackendInference = "backend_inference"
	// PurposeBackendManagement 标记只能用于管理通道的后端凭据。
	PurposeBackendManagement = "backend_management"
)

// Backend 描述一个外部后端：插件 key、connector 版本、已验证的后端版本与协议、推理凭据的请求头。
type Backend struct {
	PluginKey string
	// Version 是 connector 自身的版本（写在 manifest 中）。
	Version string
	// BackendVersions 是已验证的后端版本（tag）。
	BackendVersions []string
	// Protocols 是后端推理 API 已验证的协议；成员协议不在其中的调用返回 unsupported。
	Protocols []wire.Protocol
	// Capabilities 是 inference、health 之外已验证的能力（管理与计量能力）；为空表示只有数据通道。
	Capabilities []string
	// OptionalCapabilities 是后端可能提供、但 connector 尚未实现或尚未验收的能力（状态仍为 unsupported）。
	OptionalCapabilities []string
	// AuthHeader 是推理凭据写入的请求头（native.HeaderAuthorization / HeaderXAPIKey / HeaderAPIKey），不由管理员选择。
	AuthHeader string
	// CapabilityTiers 是后端在锁定版本上提供的管理能力（modelgateway.ManagementCapabilities 中的名称）与各自需要的级别
	// （plan §6.1.1）；写进 manifest。
	CapabilityTiers map[string]modelgateway.ManagementTier
	// ManagementEndpoints 是管理客户端的"方法 + 路径"允许列表；列表之外的请求在发出前拒绝。
	ManagementEndpoints []Endpoint
	// AuthFailures 限制同一后端地址上连续被拒的管理请求（CLIProxyAPI 连续失败 5 次封禁客户端 IP）；零值不限制。
	AuthFailures AuthFailureLimit
	// Management 是已实现的管理读取；为 nil 的项是 unsupported。
	Management ManagementOps
	// CompatibilityRef 是兼容性记录的引用（manifest 的 backend_compatibility_ref）。
	CompatibilityRef string
	// TraceHeader 是后端在响应头报告自己请求 ID 的头（New API X-Oneapi-Request-Id、Sub2API X-Client-Request-ID）；数据通道把它的值
	// 放进 CallResult.BackendTraceID，Host 记入 llm_attempts.backend_trace_id 供按请求对账。为空时不采集。
	TraceHeader string
}

// Options 配置 connector。
type Options struct {
	// Client 是访问外部后端的 HTTP 客户端（Host 注入）；nil 时用不跟随重定向的默认客户端。不设 Client.Timeout：
	// 流式回复可以很长，期限由调用方的 ctx 决定（与外部后端的内层重试共用同一期限）。
	Client *http.Client
	// Clock 用于 Retry-After 与健康检查时间；nil 时用系统时钟。
	Clock clock.Clock
	// Logger 只记录协议、状态码、错误分类与耗时；nil 时不记录。
	Logger *slog.Logger
	// ProbeTimeout 是 ValidateConnection / Health 的上限；0 时为 10 秒。
	ProbeTimeout time.Duration
	// AuthFailureCooldown 覆盖后端 AuthFailureLimit 的自动解除时间（第 172 项）；0 为直到 Gateway 重启（默认）。只对设置了
	// AuthFailures 的后端（CLIProxyAPI）有作用。
	AuthFailureCooldown time.Duration
}

// Connector 是一个外部后端的 connector；只在请求之间保存管理认证失败计数与凭据摘要，不持有明文凭据。
type Connector struct {
	backend Backend
	data    *native.Plugin
	mgmt    *ManagementClient
}

var (
	_ modelgateway.Plugin       = (*Connector)(nil)
	_ modelgateway.ModelsPlugin = (*Connector)(nil)
)

// New 创建 connector。
func New(b Backend, opt Options) *Connector {
	client := opt.Client
	if client == nil {
		client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	clk := opt.Clock
	if clk == nil {
		clk = clock.Real{}
	}
	agent := "opengent-model-gateway-connector/" + b.PluginKey + "/" + b.Version
	data := native.New(native.Options{
		Client: client, Clock: clk, Logger: opt.Logger, ProbeTimeout: opt.ProbeTimeout,
		UserAgent:      agent,
		RequestHeaders: correlation,
		TraceHeader:    b.TraceHeader,
	})
	// the management client shares the inference client (same egress, no redirects) and allows only the
	// backend's own endpoints
	mgmt := &ManagementClient{
		http: client, allow: slices.Clone(b.ManagementEndpoints), agent: agent, locked: slices.Clone(b.BackendVersions), clock: clk.Now,
		limit: b.AuthFailures,
	}
	if opt.AuthFailureCooldown > 0 {
		mgmt.limit.Cooldown = opt.AuthFailureCooldown
	}
	return &Connector{backend: b, data: data, mgmt: mgmt}
}

// correlation is the Host's request and attempt IDs as headers for the backend.
func correlation(req modelgateway.CallRequest) http.Header {
	h := http.Header{}
	if req.RequestID != "" {
		h.Set(HeaderRequestID, req.RequestID)
	}
	if req.AttemptID != "" {
		h.Set(HeaderAttemptID, req.AttemptID)
	}
	return h
}

// Manifest 返回 connector 的注册信息（plan §6.1）：数据通道之外只声明已验证的能力。
func (c *Connector) Manifest() modelgateway.Manifest {
	b := c.backend
	caps := append([]string{modelgateway.CapabilityInference, modelgateway.CapabilityHealth}, b.Capabilities...)
	return modelgateway.Manifest{
		PluginKey: b.PluginKey, Version: b.Version, Kind: modelgateway.KindExternalConnector,
		ContractVersion: modelgateway.ContractVersion, ConnectionMode: modelgateway.ConnectionExternalService,
		Capabilities: caps, OptionalCapabilities: slices.Clone(b.OptionalCapabilities),
		CredentialPurposes: []string{PurposeBackendInference, PurposeBackendManagement},
		SupportedProtocols: slices.Clone(b.Protocols), BackendCompatibilityRef: b.CompatibilityRef,
		BackendVersions: slices.Clone(b.BackendVersions), CapabilityTiers: maps.Clone(b.CapabilityTiers),
	}
}

// Call 见 modelgateway.Plugin：按 Host 给出的上游协议调用外部后端的推理 API（与客户端协议不同时由 translate 转换），推理凭据写入
// 后端要求的请求头，附带请求与尝试的关联头。
func (c *Connector) Call(ctx context.Context, req modelgateway.CallRequest, w http.ResponseWriter) (modelgateway.CallResult, error) {
	if !slices.Contains(c.backend.Protocols, req.Upstream.Protocol) {
		return modelgateway.CallResult{}, modelgateway.ErrUnsupported
	}
	req.Upstream = c.inference(req.Upstream)
	return c.data.Call(ctx, req, w)
}

// ValidateConnection 用推理凭据读取后端的模型列表（GET v1/models），校验推理地址与凭据；不使用管理凭据。
func (c *Connector) ValidateConnection(ctx context.Context, up modelgateway.Upstream) error {
	return c.data.ValidateConnection(ctx, c.inference(up))
}

// ListModels 见 modelgateway.ModelsPlugin：用推理凭据读取后端的模型列表（GET v1/models，OpenAI 兼容格式），不使用管理凭据
// 与管理通道。
func (c *Connector) ListModels(ctx context.Context, up modelgateway.Upstream) ([]modelgateway.UpstreamModel, error) {
	return c.data.ListModels(ctx, c.inference(up))
}

// Health 用同样的探测判断后端健康（见 native.Plugin.Health）。
func (c *Connector) Health(ctx context.Context, up modelgateway.Upstream) (modelgateway.Health, error) {
	return c.data.Health(ctx, c.inference(up))
}

// inference is up with the backend's credential header (whatever the Host passed) and, for a probe that names
// no protocol, the backend's first one.
func (c *Connector) inference(up modelgateway.Upstream) modelgateway.Upstream {
	up.Credential.Header = c.backend.AuthHeader
	if up.Protocol == "" && len(c.backend.Protocols) > 0 {
		up.Protocol = c.backend.Protocols[0]
	}
	return up
}
