package domain

import (
	"slices"
	"time"
)

// 外部 connector 的管理通道（plan-model-gateway-plugins.md §6.1.1）：管理级别、连接的有效能力与管理读取的失败分类。

// 管理级别（与 modelgateway.Tier* 同值）。
const (
	GatewayTierInference = "inference"
	GatewayTierSelf      = "self"
	GatewayTierDedicated = "dedicated"
)

// 管理读取的失败分类（经 Gateway 内部端点 /internal/model-gateway/manage），在连接测试的分类（GatewayTest*）之外新增的四项，与
// modelgateway.ErrorClass 同名。只有类别，不含后端正文、地址与凭据。
const (
	// GatewayManagementNotConfigured：能力需要管理凭据，而连接没有配置。
	GatewayManagementNotConfigured = "management_not_configured"
	// GatewayManagementForbidden：后端拒绝了凭据（401 / 403）；Gateway 对该凭据熔断，直到凭据被更新。
	GatewayManagementForbidden = "management_forbidden"
	// GatewayIsolationRequired：能力需要 self / dedicated 级别，而连接不满足对应的隔离条件。
	GatewayIsolationRequired = "isolation_required"
	// GatewayBackendPrecondition：后端的前置条件未满足（如 Sub2API 423 合规确认）。
	GatewayBackendPrecondition = "backend_precondition"
)

// 连接能力不可用的原因（在插件目录的 GatewayPluginReason* 之外）。
const (
	// GatewayCapabilityReasonNotOffered：插件在锁定版本上不提供该能力（不在 manifest 中）。
	GatewayCapabilityReasonNotOffered = "not_offered"
	// GatewayCapabilityReasonTierUnavailable：能力需要的级别（self / dedicated）连接还不具备。
	GatewayCapabilityReasonTierUnavailable = "tier_unavailable"
	// GatewayCapabilityReasonConnectionDisabled：连接已停用。
	GatewayCapabilityReasonConnectionDisabled = "connection_disabled"
)

// 管理读取（内部端点的 op 与审计参数中的 capability）。
const (
	GatewayManageQuotaRead   = "quota.read"
	GatewayManageUsageRead   = "usage.read"
	GatewayManagePricingRead = "pricing.read"
)

// ValidGatewayManageOp 判定管理读取的取值（本版本只有三项 inference 级别的读取）。
func ValidGatewayManageOp(op string) bool {
	return op == GatewayManageQuotaRead || op == GatewayManageUsageRead || op == GatewayManagePricingRead
}

// MaxExternalUsageDays 是一次后端用量读取最多覆盖的天数（Sub2API 的每日用量最多回溯 90 天）。
const MaxExternalUsageDays = 90

// ConnectionCapabilityInput 是计算连接有效能力的输入（plan §6.1.1：有效 = manifest 声明 ∩ 锁定版本已验证 ∩ 租户启用 ∩ 连接具备的
// 级别）。
type ConnectionCapabilityInput struct {
	// External 为 true 时是外部连接（管理能力只对外部连接有意义）。
	External bool
	// Active 为 false 表示连接已停用。
	Active bool
	// Supported 是 manifest 的 capabilities（已实现），Declared 是 capabilities ∪ optional_capabilities。
	Supported, Declared []string
	// Verified 是兼容性记录的已验证能力。
	Verified []string
	// Tiers 是 manifest 的 capability_tiers（管理能力 → 级别）。
	Tiers map[string]string
	// AvailableTiers 是连接具备的级别（本版本外部连接只有 inference；self / dedicated 待连接的管理级别与探测，PR 3–5）。
	AvailableTiers []string
	// HasManagementCredential 表示连接配置了管理凭据（tier_unavailable 时决定失败分类）。
	HasManagementCredential bool
	// Plugin 是插件对租户的状态。
	Plugin GatewayPluginState
}

// ConnectionCapability 是一项能力对一个连接的有效状态。
type ConnectionCapability struct {
	Name string
	// Tier 是能力需要的级别；数据通道能力为 inference，插件不提供的管理能力为空。
	Tier   string
	Status string
	// Reason 在 unsupported 时给出（not_offered / not_verified / tier_unavailable / 插件不可用的原因 / connection_disabled）。
	Reason string
}

// EffectiveConnectionCapabilities 计算连接的有效能力：先列 manifest 声明的数据通道能力，再按词表 management 的顺序列出全部管理能力
// （插件不提供的也列出，原因 not_offered，不以缺项表示不支持）。原因的优先级：not_offered > not_verified（未实现或锁定版本上未验收）
// > tier_unavailable > 插件对租户不可用 > connection_disabled。
func EffectiveConnectionCapabilities(in ConnectionCapabilityInput, dataPlane, management []string) []ConnectionCapability {
	available, pluginReason := in.Plugin.Available()
	out := make([]ConnectionCapability, 0, len(dataPlane)+len(management))
	item := func(name, tier string, offered bool) ConnectionCapability {
		c := ConnectionCapability{Name: name, Tier: tier, Status: GatewayCapabilityUnsupported}
		switch {
		case !offered || !slices.Contains(in.Declared, name):
			c.Reason = GatewayCapabilityReasonNotOffered
		case !slices.Contains(in.Supported, name) || !slices.Contains(in.Verified, name):
			c.Reason = GatewayPluginReasonNotVerified
		case !slices.Contains(in.AvailableTiers, tier):
			c.Reason = GatewayCapabilityReasonTierUnavailable
		case !available:
			c.Reason = pluginReason
		case !in.Active:
			c.Reason = GatewayCapabilityReasonConnectionDisabled
		default:
			c.Status = GatewayCapabilitySupported
		}
		return c
	}
	for _, name := range dataPlane {
		if slices.Contains(in.Declared, name) {
			// the data plane runs on the inference credential, whatever the connection's management tier
			c := item(name, GatewayTierInference, true)
			if c.Reason == GatewayCapabilityReasonTierUnavailable {
				c.Status, c.Reason = GatewayCapabilitySupported, ""
			}
			out = append(out, c)
		}
	}
	for _, name := range management {
		tier, offered := in.Tiers[name]
		offered = offered && in.External
		if !offered {
			tier = ""
		}
		out = append(out, item(name, tier, offered))
	}
	return out
}

// ExternalAvailableTiers 是连接具备的管理级别。本版本外部连接总有推理凭据（inference）；self / dedicated 要等连接的管理级别、身份
// 探测与隔离确认（plan §6.1.1 的 PR 3–5）。自有内核没有外部管理级别。
func ExternalAvailableTiers(external bool) []string {
	if !external {
		return nil
	}
	return []string{GatewayTierInference}
}

// UnavailableCapabilityClass 是能力不可用时管理读取返回的失败分类（不调用 Gateway）：插件不提供或未实现为 unsupported；级别不具备时，
// 没有管理凭据为 management_not_configured，否则为 isolation_required；插件对租户不可用或连接停用为 disabled。
func UnavailableCapabilityClass(c ConnectionCapability, hasManagementCredential bool) string {
	switch c.Reason {
	case GatewayCapabilityReasonNotOffered, GatewayPluginReasonNotVerified:
		return GatewayTestUnsupported
	case GatewayCapabilityReasonTierUnavailable:
		if !hasManagementCredential {
			return GatewayManagementNotConfigured
		}
		return GatewayIsolationRequired
	}
	return GatewayTestDisabled
}

// ExternalUsageRange 校验并补全后端用量读取的日期范围（UTC 日期，含两端）：没有给出时为截至今天的近 30 天；结束不能早于开始、不能
// 晚于今天，开始不能早于今天之前 MaxExternalUsageDays-1 天。返回的错误是带字段的 *GatewayFieldError。
func ExternalUsageRange(from, to *time.Time, now time.Time) (time.Time, time.Time, error) {
	day := func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC) }
	today := day(now.UTC())
	end := today
	if to != nil {
		end = day(*to)
	}
	start := end.AddDate(0, 0, -29)
	if from != nil {
		start = day(*from)
	}
	oldest := today.AddDate(0, 0, -(MaxExternalUsageDays - 1))
	switch {
	case end.After(today):
		return time.Time{}, time.Time{}, gatewayErr("to", "must not be after today")
	case end.Before(oldest):
		return time.Time{}, time.Time{}, gatewayErr("to", "must be within the last 90 days")
	case start.After(end):
		return time.Time{}, time.Time{}, gatewayErr("from", "must not be after to")
	case start.Before(oldest):
		if from == nil {
			start = oldest
			break
		}
		return time.Time{}, time.Time{}, gatewayErr("from", "must be within the last 90 days")
	}
	return start, end, nil
}
