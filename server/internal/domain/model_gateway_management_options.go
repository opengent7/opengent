package domain

import (
	"math/big"
	"strings"
)

// 外部连接管理通道的连接选项（产品负责人 2026-10-25 确认第 179、180、182、186 项，D-083：确认的做法为默认，另一种做法做成开关）。

// 对账读取的后端记录范围（model_gateway_providers.reconcile_scope，第 180 项）。
const (
	// ReconcileScopeBackendUser 读整个后端用户（self）或全部用户（dedicated）的消费日志（默认）。
	ReconcileScopeBackendUser = "backend_user"
	// ReconcileScopeCurrentToken 只读连接当前推理令牌名称的记录：同一后端用户的其他令牌不再显示为 OpenGent 缺失，但轮换前旧令牌的请求
	// 显示为后端缺失。
	ReconcileScopeCurrentToken = "current_token"
)

// 对账报告的说明（ReconcileReport 之外，随报告返回的稳定代码）。
const (
	// ReconcileNoteQuotaPerUnitUnavailable：连接打开了按 QuotaPerUnit 比较费用，但后端没有报告可用的 QuotaPerUnit，本次没有比较费用。
	ReconcileNoteQuotaPerUnitUnavailable = "quota_per_unit_unavailable"
	// ReconcileNoteRotatedTokensMissing：只读当前推理令牌时，轮换前旧令牌的请求显示为后端缺失。
	ReconcileNoteRotatedTokensMissing = "rotated_tokens_missing"
)

// ConnectionManagementOptions 是外部连接管理通道的连接选项。
type ConnectionManagementOptions struct {
	// ReconcileQuotaPerUnit：对账时按后端报告的 QuotaPerUnit 把额度点数换算为美元并比较费用（第 179 项，New API，默认 false）。
	ReconcileQuotaPerUnit bool
	// ReconcileScope 是对账读取的后端记录范围（第 180 项，New API，默认 backend_user）。
	ReconcileScope string
	// RotationDeleteOriginalKey：第一次托管轮换后删除管理员原有的推理 Key（第 182 项，默认 true）。
	RotationDeleteOriginalKey bool
}

// DefaultConnectionManagementOptions 是选项的默认值（原有行为）。
func DefaultConnectionManagementOptions() ConnectionManagementOptions {
	return ConnectionManagementOptions{ReconcileScope: ReconcileScopeBackendUser, RotationDeleteOriginalKey: true}
}

// ValidateConnectionManagementOptions 校验连接的选项：取值合法；非默认值只用于外部连接，对账的两项只用于 New API（只有它的对账以额度
// 点数计、读后端用户的全部日志）。返回的错误是带字段的 *GatewayFieldError。
func ValidateConnectionManagementOptions(kind, pluginKey string, o ConnectionManagementOptions) error {
	def := DefaultConnectionManagementOptions()
	switch {
	case o.ReconcileScope != ReconcileScopeBackendUser && o.ReconcileScope != ReconcileScopeCurrentToken:
		return gatewayErr("reconcile_scope", "must be backend_user or current_token")
	case o.ReconcileScope != def.ReconcileScope && pluginKey != GatewayPluginNewAPI:
		return gatewayErr("reconcile_scope", "applies to New API connections only")
	case o.ReconcileQuotaPerUnit != def.ReconcileQuotaPerUnit && pluginKey != GatewayPluginNewAPI:
		return gatewayErr("reconcile_quota_per_unit", "applies to New API connections only")
	case o.RotationDeleteOriginalKey != def.RotationDeleteOriginalKey && kind != GatewayKindExternal:
		return gatewayErr("rotation_delete_original_key", "applies to external connections only")
	}
	return nil
}

// QuotaToUSD 把 New API 的额度点数按 QuotaPerUnit（每美元的额度点数）换算为美元（十进制，LLMCostScale 位小数）。quota 为空或不是数字、
// quotaPerUnit 不是正数时返回空串（不比较）。
func QuotaToUSD(quota, quotaPerUnit string) string {
	q, ok := new(big.Rat).SetString(strings.TrimSpace(quota))
	if quota == "" || !ok {
		return ""
	}
	u, ok := ValidQuotaPerUnit(quotaPerUnit)
	if !ok {
		return ""
	}
	return FormatDecimal(new(big.Rat).Quo(q, u), LLMCostScale)
}

// ValidQuotaPerUnit 解析后端报告的 QuotaPerUnit：正数（New API 默认 500000）。
func ValidQuotaPerUnit(v string) (*big.Rat, bool) {
	u, ok := new(big.Rat).SetString(strings.TrimSpace(v))
	if v == "" || !ok || u.Sign() <= 0 {
		return nil, false
	}
	return u, true
}
