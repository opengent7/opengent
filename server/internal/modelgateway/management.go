package modelgateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// 外部 connector 的管理通道（plan-model-gateway-plugins.md §6.1.1）：管理级别、统一能力词表与只含白名单字段的结果类型。
// 后端的原始 JSON 不离开 connector：connector 把它投影到这里的固定类型，Host 与控制面只看到这些字段。

// ManagementTier 是一项管理能力在某个后端上需要的凭据级别。
type ManagementTier string

const (
	// TierInference 只用连接已有的推理凭据，读后端的"自身"端点（只能看到该推理 Key / 令牌自己的数据），共享后端也可用。
	TierInference ManagementTier = "inference"
	// TierSelf 用后端只授予一个后端用户的凭据（New API 普通用户的 PAT），每个连接对应一个后端用户。
	TierSelf ManagementTier = "self"
	// TierDedicated 用后端的全局管理凭据，只用于只服务本租户的后端（D1）。
	TierDedicated ManagementTier = "dedicated"
)

// ValidTier 判定级别的取值。
func ValidTier(t ManagementTier) bool {
	return t == TierInference || t == TierSelf || t == TierDedicated
}

// 管理能力词表（plan §6.1.1）：三个 connector 统一使用这些名称。CapabilityAccountsRead / CapabilityOAuth / CapabilityUsageRead
// 见 plugin.go。
const (
	// CapabilityQuotaRead 表示插件可以读取后端的额度与限额。
	CapabilityQuotaRead = "quota.read"
	// CapabilityUsageReconcile 表示插件可以读取用于逐请求对账的后端记录。
	CapabilityUsageReconcile = "usage.reconcile"
	// CapabilityPricingRead 表示插件可以读取后端的价格与倍率。
	CapabilityPricingRead = "pricing.read"
	// CapabilityRoutesRead 表示插件可以读取后端分组与可用模型。
	CapabilityRoutesRead = "routes.read"
	// CapabilityRoutesWrite 表示插件可以更新后端路由配置。
	CapabilityRoutesWrite = "routes.write"
	// CapabilityTokensIssue 表示插件可以托管创建与撤销后端推理 Key。
	CapabilityTokensIssue = "tokens.issue"
)

// ManagementCapabilities 是管理能力词表（固定顺序，能力接口按此顺序列出）；调用方不得修改。
var ManagementCapabilities = []string{
	CapabilityQuotaRead, CapabilityUsageRead, CapabilityUsageReconcile, CapabilityPricingRead, CapabilityAccountsRead,
	CapabilityRoutesRead, CapabilityRoutesWrite, CapabilityTokensIssue, CapabilityOAuth,
}

// DataPlaneCapabilities 是数据通道的能力（级别总是 inference）；调用方不得修改。
var DataPlaneCapabilities = []string{CapabilityInference, CapabilityHealth, CapabilityModels}

// SourceBackendReported 是管理读取结果的来源：后端自己上报的数字，不用于结算，从不写入 OpenGent 账本（§5.4）。
const SourceBackendReported = "backend_reported"

// WarningVersionMismatch 表示后端报告的版本与 connector 锁定的版本不同（或读不到版本）：读操作照常返回并带此警告，写操作拒绝（D7）。
const WarningVersionMismatch = "version_mismatch"

// 原始单位（结果中的金额按后端的单位原样给出，不换算）。
const (
	// UnitQuotaPoints 是 New API 的额度点数（受其 QuotaPerUnit 与倍率影响，不是货币）。
	UnitQuotaPoints = "quota_points"
	// UnitUSD 是美元（Sub2API 的余额、额度与费用）。
	UnitUSD = "usd"
	// UnitRequests 表示后端只上报请求数（CLIProxyAPI 按凭据的成功 / 失败次数），没有 Token 与金额。
	UnitRequests = "requests"
	// UnitSignals 表示额度是后端观察到的原始水位信号（CLIProxyAPI 从上游响应头记录的剩余比例、重置时间等），不是金额。
	UnitSignals = "signals"
)

// 额度的归属（BackendQuota.Scope）。
const (
	// QuotaScopeToken 表示推理令牌自身的额度（New API）。
	QuotaScopeToken = "token"
	// QuotaScopeKey 表示推理 Key 的额度与速率窗口（Sub2API quota_limited）。
	QuotaScopeKey = "key"
	// QuotaScopeSubscription 表示 Key 所在分组的订阅限额（Sub2API）。
	QuotaScopeSubscription = "subscription"
	// QuotaScopeBalance 表示 Key 所属后端用户的钱包余额（Sub2API）。
	QuotaScopeBalance = "balance"
	// QuotaScopeAccounts 表示后端各上游账户的额度水位（CLIProxyAPI，dedicated）。
	QuotaScopeAccounts = "accounts"
)

// 费用口径（BackendCost.Basis）：Sub2API 的标准费用与倍率后实际扣除分列，不混加。
const (
	// CostBasisStandard 表示应用倍率之前的标准费用。
	CostBasisStandard = "standard"
	// CostBasisActual 表示应用倍率之后实际扣除的费用。
	CostBasisActual = "actual"
)

// 推理 Key 的状态（BackendQuota.KeyStatus，归一后的取值）。
const (
	// KeyStatusActive 表示后端 Key 已启用。
	KeyStatusActive = "active"
	// KeyStatusDisabled 表示后端 Key 已停用。
	KeyStatusDisabled = "disabled"
	// KeyStatusExpired 表示后端 Key 已过期。
	KeyStatusExpired = "expired"
	// KeyStatusExhausted 表示后端 Key 的额度已用尽。
	KeyStatusExhausted = "exhausted"
	// KeyStatusOther 表示后端 Key 处于未识别的状态。
	KeyStatusOther = "other"
)

// ManagementTarget 是 Host 为一次管理读取解析出的后端：地址、级别与本次授权的凭据（明文只在本次调用的内存中）。
// inference 级别时 BaseURL 是推理地址、Credential 是推理凭据；self / dedicated 时是管理地址与管理凭据。
type ManagementTarget struct {
	BaseURL    *url.URL
	Tier       ManagementTier
	Credential Credential
	// ScopeRef 是连接的隔离范围引用（external_scope_ref，如 Sub2API 的 group），inference 级别不使用。
	ScopeRef string
	// KeySalt 是托管轮换中 Key 摘要的盐（连接 ID，ManagedKeyHash）；读取不使用。
	KeySalt string
}

// Covers 判定以级别 t 执行的目标能否用于需要级别 need 的能力：同级，或 dedicated 覆盖 self（全局凭据能读一个用户能读的一切；
// connector 对 dedicated 目标使用后端的全局端点，见各 connector 的说明）。
func (t ManagementTarget) Covers(need ManagementTier) bool {
	return t.Tier == need || (t.Tier == TierDedicated && need == TierSelf)
}

// UsageRange 是用量读取的日期范围（UTC 日期，含两端）与按请求对账的筛选（只对提供请求明细的后端有意义）。
type UsageRange struct {
	From, To time.Time
	// RequestID 只看后端请求 ID 为它的请求（New API 日志的 request_id，即 llm_attempts.backend_trace_id）；TokenName 只看该推理令牌
	// 名称的请求。为空时不筛选。
	RequestID, TokenName string
}

// ReportMeta 是每个管理读取结果的公共字段。
type ReportMeta struct {
	// Source 恒为 SourceBackendReported。
	Source string `json:"source"`
	// ObservedAt 是 Gateway 读取的时间（实时读取，不缓存，D3）。
	ObservedAt time.Time `json:"observed_at"`
	// BackendVersion 是后端报告的版本（已清理：可打印 ASCII，最多 64 个字符）；读不到时为空。
	BackendVersion string `json:"backend_version,omitempty"`
	// Warnings 是稳定的警告代码（WarningVersionMismatch）。
	Warnings []string `json:"warnings,omitempty"`
}

// QuotaWindow 是一个额度窗口（Sub2API 的 5h / 1d / 7d 速率窗口或日 / 周 / 月订阅限额）。金额为后端原值的十进制字符串。
type QuotaWindow struct {
	Window    string     `json:"window"`
	Limit     string     `json:"limit,omitempty"`
	Used      string     `json:"used,omitempty"`
	Remaining string     `json:"remaining,omitempty"`
	ResetAt   *time.Time `json:"reset_at,omitempty"`
}

// BackendQuota 是 quota.read 的结果（只有白名单字段）。
type BackendQuota struct {
	ReportMeta
	Scope string `json:"scope"`
	Unit  string `json:"unit"`
	// Unlimited 表示后端没有限额（此时 Limit / Remaining 为空）。
	Unlimited bool       `json:"unlimited"`
	Limit     string     `json:"limit,omitempty"`
	Used      string     `json:"used,omitempty"`
	Remaining string     `json:"remaining,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// KeyStatus 是推理 Key 的状态（KeyStatus*）；后端没有给出时为空。
	KeyStatus string        `json:"key_status,omitempty"`
	Windows   []QuotaWindow `json:"windows,omitempty"`
	// Accounts 是后端各上游账户的额度水位（Scope 为 QuotaScopeAccounts，CLIProxyAPI）；超过 MaxBackendAccounts 时 AccountsTruncated。
	Accounts          []AccountQuota `json:"accounts,omitempty"`
	AccountsTruncated bool           `json:"accounts_truncated,omitempty"`
}

// QuotaSignal 是后端从上游响应头记录的一个额度水位（CLIProxyAPI 的 quota.signals）：名称是小写的头名（如
// `anthropic-ratelimit-unified-5h-utilization`、`x-codex-primary-used-percent`），值是短的数字 / 时间 / 枚举文本。只保留名称与值都
// 符合固定格式的项（CleanQuotaSignals），其余丢弃。
type QuotaSignal struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ModelQuota 是一个模型的额度水位。
type ModelQuota struct {
	Model   string        `json:"model"`
	Signals []QuotaSignal `json:"signals"`
}

// AccountQuota 是后端一个上游账户的额度水位（只有摘要后的 ID、脱敏标签与供应商，见 BackendAccount）。
type AccountQuota struct {
	AccountID  string        `json:"account_id"`
	Label      string        `json:"label,omitempty"`
	Provider   string        `json:"provider,omitempty"`
	ObservedAt *time.Time    `json:"observed_at,omitempty"`
	Signals    []QuotaSignal `json:"signals"`
	Models     []ModelQuota  `json:"models,omitempty"`
}

// BackendCost 是一种费用口径下的金额（十进制字符串，单位见 BackendUsage.Unit）。
type BackendCost struct {
	Basis  string `json:"cost_basis"`
	Amount string `json:"amount"`
}

// UsageFigures 是一组用量数字。
type UsageFigures struct {
	Requests int64 `json:"requests"`
	// FailedRequests 是其中失败的请求数（只有 CLIProxyAPI 按凭据上报）；没有时为 0 且省略。
	FailedRequests   int64         `json:"failed_requests,omitempty"`
	InputTokens      int64         `json:"input_tokens"`
	OutputTokens     int64         `json:"output_tokens"`
	CacheReadTokens  int64         `json:"cache_read_tokens"`
	CacheWriteTokens int64         `json:"cache_write_tokens"`
	TotalTokens      int64         `json:"total_tokens"`
	Costs            []BackendCost `json:"costs,omitempty"`
}

// UsageTotal 是一个时段的合计（UsagePeriod*）。
type UsageTotal struct {
	Period string `json:"period"`
	UsageFigures
}

// 合计的时段。
const (
	// UsagePeriodToday 表示后端划定的当天用量。
	UsagePeriodToday = "today"
	// UsagePeriodAllTime 表示后端报告的历史累计用量。
	UsagePeriodAllTime = "all_time"
	// UsagePeriodRange 是读取范围（From–To）内的合计。
	UsagePeriodRange = "range"
	// UsagePeriodSinceRestart 是后端进程启动以来的合计（CLIProxyAPI 的计数只在内存中，重启归零）。
	UsagePeriodSinceRestart = "since_restart"
)

// UsageDay 是一天的用量（日期按后端的划分）。
type UsageDay struct {
	Date string `json:"date"`
	UsageFigures
}

// UsageModel 是一个模型在范围内的用量。
type UsageModel struct {
	Model string `json:"model"`
	UsageFigures
}

// UsageRequest 是后端上报的一条请求（usage.reconcile，New API 日志的白名单字段）：请求正文、日志 content / other、IP 与用户名不在其中。
type UsageRequest struct {
	// RequestID 是后端的请求 ID（与 llm_attempts.backend_trace_id 对应）。
	RequestID        string    `json:"request_id"`
	CreatedAt        time.Time `json:"created_at"`
	Model            string    `json:"model,omitempty"`
	Group            string    `json:"group,omitempty"`
	TokenID          int64     `json:"token_id,omitempty"`
	PromptTokens     int64     `json:"prompt_tokens"`
	CompletionTokens int64     `json:"completion_tokens"`
	// Quota 是该请求扣除的额度（后端原值，单位见 BackendUsage.Unit）。
	Quota string `json:"quota,omitempty"`
	// UseTimeSeconds 是后端记录的耗时（秒）。
	UseTimeSeconds int64 `json:"use_time_seconds"`
	Stream         bool  `json:"is_stream"`
	// 以下只有 Sub2API 的管理员用量（dedicated）给出：缓存 Token、按口径分列的费用（standard 标准费用、actual 倍率后实际扣除）、
	// 服务该请求的上游账户（摘要后的 ID，与 BackendAccount.ID 相同）与毫秒耗时。
	CacheReadTokens  int64         `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int64         `json:"cache_write_tokens,omitempty"`
	Costs            []BackendCost `json:"costs,omitempty"`
	AccountID        string        `json:"account_id,omitempty"`
	DurationMS       int64         `json:"duration_ms,omitempty"`
}

// MaxUsageRequests 是一次读取最多返回的请求条数（最近的在前）。
const MaxUsageRequests = 100

// BackendUsage 是 usage.read 的结果（只有白名单字段；账户成本、IP 等不在其中）。Requests 只有提供按请求对账（usage.reconcile）的后端
// 才有：范围内最近的 MaxUsageRequests 条，更多时 RequestsTruncated。
type BackendUsage struct {
	ReportMeta
	Unit   string       `json:"unit"`
	From   string       `json:"from"`
	To     string       `json:"to"`
	Totals []UsageTotal `json:"totals"`
	Daily  []UsageDay   `json:"daily"`
	Models []UsageModel `json:"models"`
	// TotalTokensOnly 表示后端的聚合只有 Token 总数（输入、输出与缓存各项为 0 表示未上报，不是 0）。
	TotalTokensOnly bool `json:"total_tokens_only,omitempty"`
	// RequestCountsOnly 表示后端只上报请求数（CLIProxyAPI），Token 与费用为 0 表示未上报。
	RequestCountsOnly bool           `json:"request_counts_only,omitempty"`
	Requests          []UsageRequest `json:"requests,omitempty"`
	RequestsTruncated bool           `json:"requests_truncated,omitempty"`
}

// BackendRequests 是按请求对账（usage.reconcile）的请求明细，用于 usage.read 与 usage.reconcile 级别不同的后端（Sub2API：用量是推理
// Key 的 inference 级别，请求明细是管理员用量的 dedicated 级别）：Host 把它并入用量结果的 Requests。
type BackendRequests struct {
	ReportMeta
	Unit      string         `json:"unit"`
	Requests  []UsageRequest `json:"requests"`
	Truncated bool           `json:"truncated,omitempty"`
	// QuotaPerUnit 是后端报告的每美元额度点数（New API，十进制）：只在 ReconcileRange.QuotaPerUnit 时读取，读不到时为空。
	QuotaPerUnit string `json:"quota_per_unit,omitempty"`
	// TokenScoped 表示记录只含连接当前推理令牌的请求（ReconcileRange.CurrentToken）。
	TokenScoped bool `json:"token_scoped,omitempty"`
}

// RequestsPlugin 是 usage.reconcile 与 usage.read 级别不同的 connector 的请求明细读取（Host 按 manifest 的级别给出 ManagementTarget）。
type RequestsPlugin interface {
	ReadRequests(ctx context.Context, t ManagementTarget, r UsageRange) (BackendRequests, error)
}

// MaxReconcileRequests 是对账报告（PR E.6）一次最多读取的后端请求记录数（按时间倒序分页读取，到此为止并标注截断）。
const MaxReconcileRequests = 1000

// ReconcileRange 是对账报告读取后端请求记录的时间范围 [Since, Until)（UTC）与连接的对账选项（只对 New API 有意义，其他 connector 忽略）。
type ReconcileRange struct {
	Since, Until time.Time
	// CurrentToken 不为 nil 时只读该推理凭据对应令牌（按令牌名称）的记录（连接选项 reconcile_scope = current_token，第 180 项）；凭据只在
	// 本次调用的内存中，用于读取令牌自己的名称。
	CurrentToken *Credential
	// QuotaPerUnit 要求另读后端报告的 QuotaPerUnit（连接选项 reconcile_quota_per_unit，第 179 项），结果在 BackendRequests.QuotaPerUnit。
	QuotaPerUnit bool
}

// ReconcilePlugin 是提供按请求对账报告（usage.reconcile，PR E.6）的 connector：读取 [Since, Until) 内后端的全部请求记录（最近的在前，
// 最多 MaxReconcileRequests 条，更多时 Truncated），投影与 usage.reconcile 的请求明细相同（只有白名单字段）。Host 按 manifest 的级别给出
// ManagementTarget；结果只用于与 OpenGent 账本逐条比对，不写入账本。
type ReconcilePlugin interface {
	ReadReconciliation(ctx context.Context, t ManagementTarget, r ReconcileRange) (BackendRequests, error)
}

// 倍率的种类（RateMultiplier.Kind）。
const (
	// MultiplierGroup 表示后端分组的计费倍率。
	MultiplierGroup = "group"
	// MultiplierUser 表示后端用户的计费倍率。
	MultiplierUser = "user"
	// MultiplierResolved 表示后端解析分组与用户设置后的倍率。
	MultiplierResolved = "resolved"
	// MultiplierPeak 表示后端配置的高峰时段倍率。
	MultiplierPeak = "peak"
	// MultiplierAppliedPeak 表示后端当前实际应用的高峰倍率。
	MultiplierAppliedPeak = "applied_peak"
	// MultiplierEffective 表示后端报告的最终生效倍率。
	MultiplierEffective = "effective"
)

// RateMultiplier 是一项计费倍率（十进制字符串）。Group 是分组倍率所属的后端分组（New API 按分组给出，Sub2API 为空）。
type RateMultiplier struct {
	Kind  string `json:"kind"`
	Group string `json:"group,omitempty"`
	Value string `json:"value"`
}

// PeakWindow 是高峰倍率的时段（后端时区的 HH:MM）。
type PeakWindow struct {
	Start    string `json:"start"`
	End      string `json:"end"`
	Timezone string `json:"timezone,omitempty"`
}

// 模型的计费方式（ModelPricing.BillingMode）。
const (
	// BillingModeRatio 按 Token 计费：额度 = Token × ModelRatio（输出另乘 CompletionRatio）× 分组倍率。
	BillingModeRatio = "ratio"
	// BillingModePerRequest 按次计费：每次 ModelPrice（后端的价格单位）× 分组倍率。
	BillingModePerRequest = "per_request"
)

// ModelPricing 是后端对一个模型的计费参数（New API /api/pricing 的白名单字段，十进制字符串；描述、图标、标签、供应商、计费表达式等
// 丢弃）。Groups 是可用该模型的分组（只含调用者可用的分组）。
type ModelPricing struct {
	Model           string   `json:"model"`
	BillingMode     string   `json:"billing_mode"`
	ModelRatio      string   `json:"model_ratio,omitempty"`
	CompletionRatio string   `json:"completion_ratio,omitempty"`
	ModelPrice      string   `json:"model_price,omitempty"`
	CacheRatio      string   `json:"cache_ratio,omitempty"`
	CacheWriteRatio string   `json:"cache_write_ratio,omitempty"`
	Groups          []string `json:"groups,omitempty"`
}

// MaxPricedModels 是一次价格读取最多返回的模型数。
const MaxPricedModels = 500

// BackendPricing 是 pricing.read 的结果（只有白名单字段）。
type BackendPricing struct {
	ReportMeta
	BillingScope string           `json:"billing_scope"`
	Multipliers  []RateMultiplier `json:"multipliers"`
	PeakWindow   *PeakWindow      `json:"peak_window,omitempty"`
	// Models 是按模型的计费参数（New API）；超过 MaxPricedModels 时 ModelsTruncated。
	Models          []ModelPricing `json:"models,omitempty"`
	ModelsTruncated bool           `json:"models_truncated,omitempty"`
}

// RouteGroup 是后端的一个分组（routes.read）：名称与该调用者使用它的倍率；Auto 为自动分组（没有固定倍率）。分组描述（自由文本）丢弃。
// Platform / Status 只有 Sub2API 的管理员分组读取（dedicated）给出。
type RouteGroup struct {
	Name     string `json:"name"`
	Ratio    string `json:"ratio,omitempty"`
	Auto     bool   `json:"auto,omitempty"`
	Platform string `json:"platform,omitempty"`
	Status   string `json:"status,omitempty"`
}

// MaxRouteModels 是一次分组读取最多返回的模型数。
const MaxRouteModels = 500

// BackendRoutes 是 routes.read 的结果：调用者可用的分组与这些分组中启用的模型（只有名称）。
type BackendRoutes struct {
	ReportMeta
	Groups          []RouteGroup `json:"groups"`
	Models          []string     `json:"models"`
	ModelsTruncated bool         `json:"models_truncated,omitempty"`
}

// RoutesPlugin 是提供 routes.read 的 connector（用 Host 按 manifest 级别给出的 ManagementTarget）。
type RoutesPlugin interface {
	ReadRoutes(ctx context.Context, t ManagementTarget) (BackendRoutes, error)
}

// UserQuotaPlugin 是在 self 级别还能读后端用户钱包额度的 connector（New API /api/user/self 的 quota / used_quota）：quota.read 在
// inference 级别读推理令牌的额度，连接确认了 self 级别时 Host 另用管理凭据读这一项，两者分开返回。
type UserQuotaPlugin interface {
	ReadUserQuota(ctx context.Context, t ManagementTarget) (BackendQuota, error)
}

// ScopeIdentity 是级别探测确认的后端身份（plan §6.1.1，PR E.3）：只经 Gateway 内部端点交给控制面，用于与连接的 external_scope_ref
// 比对；控制面只保存 ID（management_identity），Name 不保存、不记录。
type ScopeIdentity struct {
	// ID 是后端用户的 ID（New API 的用户 ID，十进制）；dedicated 级别时是凭据确认的范围（Sub2API 的分组 ID，CLIProxyAPI 为空）。
	ID string `json:"id"`
	// Name 是后端用户名（已清理），只用于比对。
	Name string `json:"name,omitempty"`
	// Privileged 表示凭据属于后端的管理员 / root 用户：这样的凭据是全局凭据，不能作为 self 级别使用；dedicated 级别要求它为 true。
	Privileged bool `json:"privileged"`
	// BackendAddress 是后端自己报告的对外地址（New API /api/status 的 server_address、Sub2API 公开设置的 api_base_url；已清理），
	// 控制面把它的主机作为后端身份参与 dedicated 的跨租户唯一性检查（经不同 DNS 名指向同一后端时也能发现）；读不到时为空。
	BackendAddress string `json:"backend_address,omitempty"`
	// Grants 是探测另外确认的凭据权限（GrantTokenIssue）：探测只用不改变后端状态的请求确认（New API 以令牌 ID 0 调用 Key 读取端点，
	// 缺少 api_key:reveal 时 403，有时后端回答令牌不存在）。
	Grants []string `json:"grants,omitempty"`
}

// ScopeProbePlugin 是有 self 级别的 connector 的级别探测：用 Host 给出的管理凭据（Tier 为连接申请的级别）读取凭据所属的后端身份，
// 不读取其他数据。Host 据此确认连接是否具备该级别（身份与 external_scope_ref 一致、不是特权用户）。
type ScopeProbePlugin interface {
	ProbeScope(ctx context.Context, t ManagementTarget) (ScopeIdentity, error)
}

// 上游账户的状态（BackendAccount.Status，归一后的取值）。
const (
	// AccountStatusActive 表示后端账户已启用。
	AccountStatusActive = "active"
	// AccountStatusDisabled 表示后端账户已停用。
	AccountStatusDisabled = "disabled"
	// AccountStatusError 表示后端账户报告了错误。
	AccountStatusError = "error"
	// AccountStatusUnavailable 表示后端账户当前不可用。
	AccountStatusUnavailable = "unavailable"
	// AccountStatusRateLimited 表示后端账户处于限流状态。
	AccountStatusRateLimited = "rate_limited"
	// AccountStatusPending 表示后端账户仍处于待处理状态。
	AccountStatusPending = "pending"
	// AccountStatusOther 表示后端账户处于未识别的状态。
	AccountStatusOther = "other"
)

// BackendAccount 是后端的一个上游账户 / 渠道（accounts.read，dedicated）。只有白名单字段（产品决定 161：脱敏标签、供应商与状态）：
// ID 是后端账户 ID 的摘要（AccountRef，稳定、不可逆向为原值以外的信息），Label 是脱敏后的名称（MaskLabel）；邮箱、project_id、
// id_token 声明、账户标识、文件路径、错误文本、凭据与上游地址都不在其中。
type BackendAccount struct {
	ID       string `json:"id"`
	Label    string `json:"label,omitempty"`
	Provider string `json:"provider,omitempty"`
	Type     string `json:"type,omitempty"`
	Status   string `json:"status"`
	// Schedulable 是后端能否调度该账户（Sub2API）；没有给出时省略。
	Schedulable *bool `json:"schedulable,omitempty"`
	// NextRetryAfter / RateLimitResetAt / OverloadUntil 是冷却、限流与过载的结束时间；LastRefreshAt 是最近一次刷新凭据的时间。
	NextRetryAfter   *time.Time `json:"next_retry_after,omitempty"`
	RateLimitResetAt *time.Time `json:"rate_limit_reset_at,omitempty"`
	OverloadUntil    *time.Time `json:"overload_until,omitempty"`
	LastRefreshAt    *time.Time `json:"last_refresh_at,omitempty"`
	ExpiresAt        *time.Time `json:"expires_at,omitempty"`
	// SuccessRequests / FailedRequests 是后端进程启动以来经该账户成功 / 失败的请求数（CLIProxyAPI）。
	SuccessRequests *int64 `json:"success_requests,omitempty"`
	FailedRequests  *int64 `json:"failed_requests,omitempty"`
	// Groups 是账户所属的后端分组（New API 渠道的 group）。
	Groups []string `json:"groups,omitempty"`
}

// MaxBackendAccounts 是一次读取最多返回的账户数（分页读取到此为止）。
const MaxBackendAccounts = 500

// BackendAccounts 是 accounts.read 的结果。
type BackendAccounts struct {
	ReportMeta
	Accounts  []BackendAccount `json:"accounts"`
	Truncated bool             `json:"truncated,omitempty"`
}

// AccountsPlugin 是提供 accounts.read 的 connector。
type AccountsPlugin interface {
	ListAccounts(ctx context.Context, t ManagementTarget) (BackendAccounts, error)
}

// AccountRef 是后端账户 ID 的摘要（SHA-256 前 16 个十六进制字符）：同一后端账户在账户列表、额度与请求明细中相同，原值不出 connector。
func AccountRef(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("og-backend-account\x00" + raw))
	return hex.EncodeToString(sum[:8])
}

// MaskLabel 脱敏后端账户的名称（产品决定 161）：邮箱形式只留本地部分与域名的首字符和顶级域（`j***@e***.com`）；其他名称最多留首尾
// 各两个字符（短名称只留首字符）。结果最多 64 个字符；含控制字符或为空时返回空串。
func MaskLabel(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || !utf8.ValidString(s) {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	const mask = "***"
	head := func(v string, n int) string {
		r := []rune(v)
		if len(r) <= n {
			return string(r[:min(len(r), 1)])
		}
		return string(r[:n])
	}
	if at := strings.LastIndex(s, "@"); at > 0 && at < len(s)-1 {
		local, domain := s[:at], s[at+1:]
		out := head(local, 1) + mask + "@" + head(domain, 1) + mask
		if dot := strings.LastIndex(domain, "."); dot > 0 && dot < len(domain)-1 && len(domain)-dot <= 12 {
			out += domain[dot:]
		}
		return out
	}
	r := []rune(s)
	switch {
	case len(r) <= 4:
		return string(r[:1]) + mask
	case len(r) <= 8:
		return string(r[:2]) + mask
	}
	out := string(r[:2]) + mask + string(r[len(r)-2:])
	if len(out) > 64 {
		return string(r[:2]) + mask
	}
	return out
}

var (
	signalNameRE  = regexp.MustCompile(`^(retry-after|anthropic-ratelimit-unified-[a-z0-9-]{1,64}|x-codex-[a-z0-9-]{1,96}|x-ratelimit-[a-z0-9-]{1,64})$`)
	signalValueRE = regexp.MustCompile(`^[A-Za-z0-9._:+-]{1,64}$`)
)

// MaxQuotaSignals 是一个账户（或模型）最多保留的水位信号数。
const MaxQuotaSignals = 32

// CleanQuotaSignals 把后端的水位信号（头名 → 值）投影为固定格式：名称小写后须是已知的额度头族，值须是不含空格的短文本（数字、时间戳、
// 枚举），其余丢弃；按名称排序，最多 MaxQuotaSignals 项。
func CleanQuotaSignals(in map[string]string) []QuotaSignal {
	out := make([]QuotaSignal, 0, len(in))
	for k, v := range in {
		name, value := strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		if signalNameRE.MatchString(name) && signalValueRE.MatchString(value) {
			out = append(out, QuotaSignal{Name: name, Value: value})
		}
	}
	slices.SortFunc(out, func(a, b QuotaSignal) int { return strings.Compare(a.Name, b.Name) })
	if len(out) > MaxQuotaSignals {
		out = out[:MaxQuotaSignals]
	}
	return out
}

// ManagementPlugin 是外部 connector 的管理通道（plan §6.1.1）：每个方法只用 Host 给出的 ManagementTarget（级别与凭据由 Host
// 按 manifest 的 CapabilityTiers 解析），返回只含白名单字段的固定类型。connector 只调用自己允许列表中的"方法 + 路径"，
// 后端错误按状态码分类（不读取、不回显错误正文）；不支持的能力返回 ErrUnsupported。账户、路由与令牌托管能力分别由
// AccountsPlugin、RoutesPlugin 与 TokenIssuerPlugin 提供。
type ManagementPlugin interface {
	ReadQuota(ctx context.Context, t ManagementTarget) (BackendQuota, error)
	ReadUsage(ctx context.Context, t ManagementTarget, r UsageRange) (BackendUsage, error)
	ReadPricing(ctx context.Context, t ManagementTarget) (BackendPricing, error)
}

var decimalRE = regexp.MustCompile(`^-?[0-9]{1,30}(\.[0-9]{1,30})?([eE][-+]?[0-9]{1,3})?$`)

// Decimal 返回 s 作为十进制数的原文（后端 JSON 中的数字），不是数字或过长时返回空串。
func Decimal(s string) string {
	s = strings.TrimSpace(s)
	if !decimalRE.MatchString(s) {
		return ""
	}
	return s
}

// CleanVersion 清理后端报告的版本：只保留可打印 ASCII，最多 64 个字符；含其他字符时返回空串。
func CleanVersion(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > 64 {
		return ""
	}
	for _, r := range v {
		if r < 0x21 || r > 0x7e {
			return ""
		}
	}
	return v
}

// CleanLabel 清理后端给出的短文本（模型名、窗口名、时区等）：可打印字符、不含控制字符，最多 limit 字节；否则返回空串。
func CleanLabel(s string, limit int) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > limit {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == '�' {
			return ""
		}
	}
	return s
}

// MaxTraceIDLength 是后端请求 ID（llm_attempts.backend_trace_id）的最大长度。
const MaxTraceIDLength = 128

// CleanTraceID 清理外部后端在响应头报告的请求 ID：只保留可打印 ASCII（不含空格），最多 MaxTraceIDLength 个字符；否则返回空串。
func CleanTraceID(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > MaxTraceIDLength {
		return ""
	}
	for _, r := range v {
		if r < 0x21 || r > 0x7e {
			return ""
		}
	}
	return v
}

// 托管轮换推理 Key（tokens.issue，plan §6.1.1、§9 阶段 2 第 6.7 项 PR E.7）：Host 编排"登记 → 新建 → 推理探测验证 → 存入 Secret Box → 删除旧
// Key"，每一步之间把托管对象登记到 model_gateway_managed_refs；connector 只实现与后端相关的三步，只动 Host 交给它的对象。

// ErrBackendTokenNotFound 表示在后端找不到连接当前的推理 Key（CLIProxyAPI 的 access.api-keys 中没有它，New API 的令牌不属于管理 PAT 的
// 用户）：轮换在新建任何东西之前停止。
var ErrBackendTokenNotFound = errors.New("the connection's inference key is not found on the backend")

// ErrBackendTokenAmbiguous 表示后端有多个对象与连接当前的推理 Key 对应（New API 同名且脱敏 Key 相同的令牌），轮换在新建任何东西之前停止。
var ErrBackendTokenAmbiguous = errors.New("more than one backend token matches the connection's inference key")

// BackendTokenRef 是后端的一个推理 Key 对象（只有非秘密的标识）：ExternalID 是后端的对象 ID（New API 令牌 ID，十进制），KeyHash 是 Key 的
// 摘要（ManagedKeyHash，CLIProxyAPI 的 access.api-keys 只有 Key 本身），Name 是后端的名称（New API 令牌名；托管新建的为
// opengent-<连接>-<序号>）。Template 是新建继任者时沿用的非秘密设置（New API 令牌的分组、额度、有效期、模型与 IP 限制，后端原样的 JSON），
// 只在一次轮换的内存中使用，不登记、不返回。
type BackendTokenRef struct {
	ExternalID string
	KeyHash    string
	Name       string
	Template   []byte
}

// TokenIssuerPlugin 是提供 tokens.issue 的 connector（Host 按 manifest 的级别给出 ManagementTarget；ManagementTarget.KeySalt 是 Key 摘要的盐，
// 即连接 ID）。写操作有版本门：后端报告的版本不是锁定版本时返回 backend_precondition（connector.WriteAllowed），不做任何写入。
type TokenIssuerPlugin interface {
	// CurrentToken 找到连接当前推理 Key（current）在后端对应的对象；找不到为 ErrBackendTokenNotFound。只读。
	CurrentToken(ctx context.Context, t ManagementTarget, current Credential) (BackendTokenRef, error)
	// IssueToken 在后端新建名为 name 的推理 Key（沿用 like 的设置），返回对象与 Key（明文只在本次调用的内存中）。record 在能标识新对象时
	// 立即调用（CLIProxyAPI 在写入之前给出摘要，New API 在新建之后给出令牌 ID），Host 据此登记，使中途失败的对象之后能被清理；record
	// 返回错误时不再继续。同名对象已存在时（之前中断的同一次新建）沿用它。
	IssueToken(ctx context.Context, t ManagementTarget, name string, like BackendTokenRef, record func(BackendTokenRef) error) (BackendTokenRef, Credential, error)
	// RevokeToken 删除 ref 对应的后端对象（只删 Host 登记过的对象）；对象已不存在时成功（幂等）。
	RevokeToken(ctx context.Context, t ManagementTarget, ref BackendTokenRef) error
}

// GrantTokenIssue 是级别探测确认的凭据权限（ScopeIdentity.Grants）：管理凭据可以托管轮换推理 Key（New API PAT 有 api_key:reveal，产品决定
// 159）。
const GrantTokenIssue = "tokens.issue"

// ManagedKeyHash 是托管对象中推理 Key 的摘要（加连接 ID 为盐的 SHA-256，十六进制）：只用于在后端的 Key 列表中找到同一个 Key，不能还原 Key。
func ManagedKeyHash(salt, key string) string {
	if key == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("og-managed-key\x00" + salt + "\x00" + key))
	return hex.EncodeToString(sum[:])
}
