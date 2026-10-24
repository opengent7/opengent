package modelgateway

import (
	"context"
	"net/url"
	"regexp"
	"strings"
	"time"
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
	CapabilityQuotaRead      = "quota.read"
	CapabilityUsageReconcile = "usage.reconcile"
	CapabilityPricingRead    = "pricing.read"
	CapabilityRoutesRead     = "routes.read"
	CapabilityRoutesWrite    = "routes.write"
	CapabilityTokensIssue    = "tokens.issue"
)

// ManagementCapabilities 是管理能力词表（固定顺序，能力接口按此顺序列出）。
var ManagementCapabilities = []string{
	CapabilityQuotaRead, CapabilityUsageRead, CapabilityUsageReconcile, CapabilityPricingRead, CapabilityAccountsRead,
	CapabilityRoutesRead, CapabilityRoutesWrite, CapabilityTokensIssue, CapabilityOAuth,
}

// DataPlaneCapabilities 是数据通道的能力（级别总是 inference）。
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
)

// 额度的归属（BackendQuota.Scope）。
const (
	QuotaScopeToken        = "token"        // 推理令牌自身的额度（New API）
	QuotaScopeKey          = "key"          // 推理 Key 的额度与速率窗口（Sub2API quota_limited）
	QuotaScopeSubscription = "subscription" // Key 所在分组的订阅限额（Sub2API）
	QuotaScopeBalance      = "balance"      // Key 所属后端用户的钱包余额（Sub2API）
)

// 费用口径（BackendCost.Basis）：Sub2API 的标准费用与倍率后实际扣除分列，不混加。
const (
	CostBasisStandard = "standard"
	CostBasisActual   = "actual"
)

// 推理 Key 的状态（BackendQuota.KeyStatus，归一后的取值）。
const (
	KeyStatusActive    = "active"
	KeyStatusDisabled  = "disabled"
	KeyStatusExpired   = "expired"
	KeyStatusExhausted = "exhausted"
	KeyStatusOther     = "other"
)

// ManagementTarget 是 Host 为一次管理读取解析出的后端：地址、级别与本次授权的凭据（明文只在本次调用的内存中）。
// inference 级别时 BaseURL 是推理地址、Credential 是推理凭据；self / dedicated 时是管理地址与管理凭据。
type ManagementTarget struct {
	BaseURL    *url.URL
	Tier       ManagementTier
	Credential Credential
	// ScopeRef 是连接的隔离范围引用（external_scope_ref，如 Sub2API 的 group），inference 级别不使用。
	ScopeRef string
}

// UsageRange 是用量读取的日期范围（UTC 日期，含两端）。
type UsageRange struct {
	From, To time.Time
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
}

// BackendCost 是一种费用口径下的金额（十进制字符串，单位见 BackendUsage.Unit）。
type BackendCost struct {
	Basis  string `json:"cost_basis"`
	Amount string `json:"amount"`
}

// UsageFigures 是一组用量数字。
type UsageFigures struct {
	Requests         int64         `json:"requests"`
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
	UsagePeriodToday   = "today"
	UsagePeriodAllTime = "all_time"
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

// BackendUsage 是 usage.read 的结果（只有白名单字段；账户成本、请求明细、IP 等不在其中）。
type BackendUsage struct {
	ReportMeta
	Unit   string       `json:"unit"`
	From   string       `json:"from"`
	To     string       `json:"to"`
	Totals []UsageTotal `json:"totals"`
	Daily  []UsageDay   `json:"daily"`
	Models []UsageModel `json:"models"`
}

// 倍率的种类（RateMultiplier.Kind）。
const (
	MultiplierGroup       = "group"
	MultiplierUser        = "user"
	MultiplierResolved    = "resolved"
	MultiplierPeak        = "peak"
	MultiplierAppliedPeak = "applied_peak"
	MultiplierEffective   = "effective"
)

// RateMultiplier 是一项计费倍率（十进制字符串）。
type RateMultiplier struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// PeakWindow 是高峰倍率的时段（后端时区的 HH:MM）。
type PeakWindow struct {
	Start    string `json:"start"`
	End      string `json:"end"`
	Timezone string `json:"timezone,omitempty"`
}

// BackendPricing 是 pricing.read 的结果（只有白名单字段）。
type BackendPricing struct {
	ReportMeta
	BillingScope string           `json:"billing_scope"`
	Multipliers  []RateMultiplier `json:"multipliers"`
	PeakWindow   *PeakWindow      `json:"peak_window,omitempty"`
}

// ScopeIdentity 是级别探测确认的后端身份（plan §6.1.1，PR E.3）：只经 Gateway 内部端点交给控制面，用于与连接的 external_scope_ref
// 比对；控制面只保存 ID（management_identity），Name 不保存、不记录。
type ScopeIdentity struct {
	// ID 是后端用户的 ID（New API 的用户 ID，十进制）。
	ID string `json:"id"`
	// Name 是后端用户名（已清理），只用于比对。
	Name string `json:"name,omitempty"`
	// Privileged 表示凭据属于后端的管理员 / root 用户：这样的凭据是全局凭据，不能作为 self 级别使用。
	Privileged bool `json:"privileged"`
}

// ScopeProbePlugin 是有 self 级别的 connector 的级别探测：用 Host 给出的管理凭据（Tier 为连接申请的级别）读取凭据所属的后端身份，
// 不读取其他数据。Host 据此确认连接是否具备该级别（身份与 external_scope_ref 一致、不是特权用户）。
type ScopeProbePlugin interface {
	ProbeScope(ctx context.Context, t ManagementTarget) (ScopeIdentity, error)
}

// ManagementPlugin 是外部 connector 的管理通道（plan §6.1.1）：每个方法只用 Host 给出的 ManagementTarget（级别与凭据由 Host
// 按 manifest 的 CapabilityTiers 解析），返回只含白名单字段的固定类型。connector 只调用自己允许列表中的"方法 + 路径"，
// 后端错误按状态码分类（不读取、不回显错误正文）；不支持的能力返回 ErrUnsupported。之后的 PR 增加 ListAccounts、ListRoutes、
// RotateBackendToken 与 ConfigureRoute。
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
