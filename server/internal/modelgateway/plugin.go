// Package modelgateway 是 Gateway 模型网关插件（M6 L，D-077）的契约 og-model-gateway-plugin-v1：自有内核（native，
// Magpie fork 派生）与外部 connector（CLIProxyAPI / New API / Sub2API）实现同一组接口，Host（Gateway 代换监听上的
// `/m/{protocol}/…`）负责鉴权、配置解析、路由预算与落账。本包只有新写的契约，不含 Magpie 代码；协议层在 wire，
// D-076 元数据提取在 meter。设计见 docs/design/plan-model-gateway-plugins.md §6.1–6.3。
package modelgateway

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// ContractVersion 是插件契约版本，写在插件 manifest 的 contract_version 中。
const ContractVersion = "og-model-gateway-plugin-v1"

// Kind 是插件种类。
type Kind string

const (
	// KindNative 是随 Gateway 编译注册的自有内核。
	KindNative Kind = "native"
	// KindExternalConnector 是经受控 worker 接入的外部模型网关。
	KindExternalConnector Kind = "external_connector"
)

// ConnectionMode 是插件与 Host 的连接方式。
type ConnectionMode string

const (
	// ConnectionBundled 表示插件随 Gateway 编译注册。
	ConnectionBundled ConnectionMode = "bundled"
	// ConnectionExternalService 表示插件连接独立部署的外部服务。
	ConnectionExternalService ConnectionMode = "external_service"
)

// 插件能力名（manifest 的 capabilities，plan §6.1）。数据通道的 inference / health 是契约的最小要求；其余是可选的
// 管理或计量能力（词表与级别见 management.go），没有在 Capabilities 中声明的一律视为 unsupported（不以空列表或 0 伪装成功）。
const (
	// CapabilityInference 表示插件提供模型推理数据通道。
	CapabilityInference = "inference"
	// CapabilityHealth 表示插件可以检查上游健康状态。
	CapabilityHealth = "health"
	// CapabilityModels 表示插件可以发现上游提供的模型。
	CapabilityModels = "models"
	// CapabilityAccountsRead 表示插件可以读取脱敏后的上游账户信息。
	CapabilityAccountsRead = "accounts.read"
	// CapabilityOAuth 表示插件提供后端账户的 OAuth 授权能力。
	CapabilityOAuth = "oauth"
	// CapabilityUsageRead 表示插件可以读取后端上报的用量。
	CapabilityUsageRead = "usage.read"
	// CapabilityResponsesContinuation 是有状态 continuation（plan §4.4、§5.2，D-085）：插件保证同协议直通的 Responses 回复被上游
	// 保存在 Host 选定的那个账户上，之后带 previous_response_id 的请求也只到那个账户。只有声明它的插件的回复才登记绑定；
	// 外部后端自己在多个渠道 / 账户之间调度，不能保证粘滞，不声明（2026-10-25 真实上游实测，见 arch-model-gateway.md）。
	CapabilityResponsesContinuation = "responses.continuation"
)

const (
	// CapabilitySupported 表示能力已在 Manifest.Capabilities 中声明。
	CapabilitySupported = "supported"
	// CapabilityUnsupported 表示能力未声明或仍只是候选能力。
	CapabilityUnsupported = "unsupported"
)

// Manifest 是插件的注册信息（plan §6.1）。有效能力 = 声明 ∩ 已验证版本能力 ∩ 租户配置权限，由 Host 计算。
type Manifest struct {
	PluginKey               string          `json:"plugin_key"`
	Version                 string          `json:"version"`
	Kind                    Kind            `json:"plugin_kind"`
	ContractVersion         string          `json:"contract_version"`
	SHA256                  string          `json:"sha256,omitempty"`
	ConnectionMode          ConnectionMode  `json:"connection_mode"`
	Capabilities            []string        `json:"capabilities"`
	OptionalCapabilities    []string        `json:"optional_capabilities,omitempty"`
	CredentialPurposes      []string        `json:"credential_purposes"`
	SupportedProtocols      []wire.Protocol `json:"supported_protocols"`
	BackendCompatibilityRef string          `json:"backend_compatibility_ref,omitempty"`
	// BackendVersions 是外部 connector 已验证的后端版本（tag）；native 为空。
	BackendVersions []string `json:"backend_versions,omitempty"`
	// CapabilityTiers 是外部 connector 的每项管理能力（ManagementCapabilities 中后端提供的）需要的级别（plan §6.1.1）；
	// 不在其中的管理能力该后端在锁定版本上不提供。数据通道能力不在其中（级别总是 inference）。
	CapabilityTiers map[string]ManagementTier `json:"capability_tiers,omitempty"`
}

// CapabilityStatus 返回能力的状态：只有 Capabilities 中声明的是 supported；OptionalCapabilities 是尚未逐格验收的
// 候选能力，与未声明的能力一样是 unsupported。
func (m Manifest) CapabilityStatus(capability string) string {
	for _, c := range m.Capabilities {
		if c == capability {
			return CapabilitySupported
		}
	}
	return CapabilityUnsupported
}

// Credential 是本次调用授权的上游凭据。Value 是明文，只在本次调用中使用；String / GoString / LogValue 都不输出它，
// 防止经 fmt 或 slog 进入日志与错误。
type Credential struct {
	// Header 是写入凭据的请求头（x-api-key 或 Authorization）；Authorization 时 Value 前加 "Bearer "。
	Header string
	Value  string
}

const redacted = "[REDACTED]"

// String 不输出凭据。
func (Credential) String() string { return redacted }

// GoString 让 %#v 也不输出凭据。
func (Credential) GoString() string { return redacted }

// LogValue 让 slog 只记录占位文字。
func (Credential) LogValue() slog.Value { return slog.StringValue(redacted) }

// MarshalJSON 让 JSON 序列化只输出占位文字。
func (Credential) MarshalJSON() ([]byte, error) { return []byte(`"` + redacted + `"`), nil }

// Upstream 是 Host 解析出的一个候选上游：地址、协议、上游模型名与本次授权的凭据。插件不自行查找配置与凭据。
type Upstream struct {
	BaseURL    *url.URL
	Protocol   wire.Protocol
	Model      string
	Credential Credential
	// PathStyle 控制路径拼接规则（D-124）："" 或 "legacy" 沿用 joinUnder（自动去重 /v1）；
	// "versioned" 按 Magpie 规则（chat/responses 直接拼 /chat/completions 或 /responses，anthropic 拼 /v1/messages）。
	PathStyle string
	// ModelsURL 可选的自定义模型列表 URL；非空时 ListModels 直接请求该地址（D-124）。
	ModelsURL *url.URL
	// EffortRoundDown 是协议转换时推理强度的取舍方向（连接覆盖或平台设置，D-084 第 155 项）：上游模型家族不接受客户端的
	// 取值、两个最近的取值距离相同时取较低的；false（默认）取较高的。只影响 translate，同协议直通不改写。
	EffortRoundDown bool
}

// CallRequest 是一次调用。Body 已按 wire.ReadRequestBody 限制大小并解码；Meta 是 meter.ReadRequestMeta 的结果。
// Protocol 是客户端协议（`/m/{protocol}/` 的协议段）；与 Upstream.Protocol 不同时由插件做协议转换（D-078）。
type CallRequest struct {
	Upstream Upstream
	// Protocol 是客户端协议；为空时视为与 Upstream.Protocol 相同。
	Protocol wire.Protocol
	// Method 是 HTTP 方法；为空时为 POST。
	Method string
	// Path 是 `/m/{protocol}/` 之后的路径（例如 v1/messages）；Query 原样转发。
	Path   string
	Query  string
	Header http.Header
	Body   []byte
	Meta   meter.RequestMeta
	// RequestID / AttemptID 是 Host 的请求与本次尝试的标识（llm_usage_events / llm_attempts），只是不透明 ID。外部
	// connector 把它们作为关联头发给外部后端，供崩溃后的对账（plan §4.1 第 5 步）；自有内核不发给供应商。
	RequestID string
	AttemptID string
	// LoopGuard 表示租户开启了模型回复死循环检测（D-122，默认 false）：在内存中只做哈希指纹检测，检测到死循环时立即中止
	// 上游流并向客户端返回固定错误事件，截断前已消耗的 Token 照常入账。
	LoopGuard bool
	// StreamContinuation 表示租户开启了跨协议流中断有界续写（D-122，默认 false）：仅在 translate 流式路径、同账户、
	// 支持前缀续写的模型且输入 Token 未超限时生效，最多续写 2 次，所有轮次 Token 汇总入账。
	StreamContinuation bool
	// FirstTokenTimeout > 0 时为流式非末尾候选启用首内容超时（D-124）：在收到首个文本/思考/工具调用增量事件前
	// 暂存前置事件；超时仍无内容时取消上游并返回 SlowStart=true、Wrote=false 供调度器切换下一个候选。
	FirstTokenTimeout time.Duration
}

// CallResult 是一次调用的终态元数据（不含正文）。
type CallResult struct {
	// StatusCode 是写给客户端的状态码。
	StatusCode int
	// Usage 只有 D-076 白名单内的值；Complete 为 false 表示流在最后一个事件之前结束（用量不完整）。
	Usage    meter.Usage
	Complete bool
	// StreamFailed 表示流内出现了错误事件（只有标志）。
	StreamFailed bool
	// Wrote 表示已经向客户端写出了字节：此后 Host 不能再切换上游。
	Wrote bool
	// FirstContentAt 是流式回复中首次看到内容（文本/思考/工具调用）的时间，供 fastest 路由测速（D-124）。
	FirstContentAt time.Time
	// BackendTraceID 是外部后端在响应头报告的请求 ID（connector 声明的头，已清理，CleanTraceID），用于之后按请求对账；没有时为空。
	// 错误回复上同样采集。
	BackendTraceID string
}

// HealthStatus 是插件或上游的健康状态。
type HealthStatus string

const (
	// HealthOK 表示上游通过健康检查。
	HealthOK HealthStatus = "ok"
	// HealthDegraded 表示上游可达，但未通过健康检查。
	HealthDegraded HealthStatus = "degraded"
	// HealthUnavailable 表示上游不可达或连接配置不可用。
	HealthUnavailable HealthStatus = "unavailable"
)

// Health 是一次健康检查的结果。
type Health struct {
	Status    HealthStatus
	CheckedAt time.Time
}

// MaxUpstreamModels 是一次模型发现最多返回的模型数（plan §6.4）。
const MaxUpstreamModels = 500

// UpstreamModel 是上游模型目录中的一项公开元数据（plan §6.4 的 models 能力）：只有模型 ID、可选的显示名与上下文长度；
// 上游响应的其余字段（owned_by、价格、供应商扩展字段等）不进入此结构。
type UpstreamModel struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name,omitempty"`
	// ContextTokens 是上游声明的上下文长度；没有声明时为 nil。
	ContextTokens *int64 `json:"context_tokens,omitempty"`
}

// ModelsPlugin 是声明了 models 能力（CapabilityModels）的插件的模型发现：用本次调用授权的推理凭据读取上游模型目录，按上游
// 顺序返回、按 ID 去重（Host 再截断到 MaxUpstreamModels 条）。返回的错误同 Plugin（*Error，不含上游正文与凭据）。它与
// Plugin 分离，没有声明 models 能力的插件只提供数据通道；Host 同时检查 manifest 的能力状态与本接口。
type ModelsPlugin interface {
	ListModels(ctx context.Context, up Upstream) ([]UpstreamModel, error)
}

// Plugin 是 og-model-gateway-plugin-v1 的数据通道（native 与 connector 共用）。所有方法都尊重 ctx 的取消与期限；
// 返回的错误应为 *Error（或包装了 *Error），且不得包含请求 / 响应正文与凭据。
type Plugin interface {
	Manifest() Manifest
	// ValidateConnection 校验上游地址与凭据可用（管理员保存配置时调用）。
	ValidateConnection(ctx context.Context, up Upstream) error
	// Health 检查上游的健康状态。
	Health(ctx context.Context, up Upstream) (Health, error)
	// Call 把请求转发到上游（客户端协议与上游协议不同时先做协议转换），并把响应流式写给 w（SSE 逐块刷新）。客户端
	// 断开或 ctx 取消时尽快返回，并带回已经看到的部分用量。返回错误且 CallResult.Wrote 为 false 时插件没有写出任何
	// 字节，由 Host 决定换上游重试或按客户端协议写出 OpenGent 的错误（上游错误正文不回显）。
	Call(ctx context.Context, req CallRequest, w http.ResponseWriter) (CallResult, error)
}

// UsageReport 是 Host 在一次调用结束后落账的用量（在请求级账本事件之外补充 Token 与模型）。
type UsageReport struct {
	RequestID      string
	Protocol       wire.Protocol
	RequestedModel string
	Result         CallResult
}

// UsageSink 接收调用的用量，由 Host 侧实现写入请求账本。
type UsageSink interface {
	RecordUsage(ctx context.Context, report UsageReport) error
}
