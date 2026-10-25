package domain

// VisibilitySwitches 是租户安全策略中可见范围的可选行为（产品负责人 2026-10-25，第 197、198 项）。零值即默认值（与开关出现
// 之前的行为相同），旧版本保存的策略没有这些键。
type VisibilitySwitches struct {
	// HideTenantEgressRules 对不能管理租户级出站规则的调用者隐藏租户级规则（第 197 项）：删除返回 NOT_FOUND（默认
	// PERMISSION_DENIED），按项目列出时不包含租户级规则。规则照常生效。
	HideTenantEgressRules bool `json:"hide_tenant_egress_rules"`
	// TargetsRequireProjectMembership 只对至少属于一个项目的成员显示机器与节点（第 198 项）；默认 false，"全租户"可见的机器
	// 对所有成员可见。
	TargetsRequireProjectMembership bool `json:"targets_require_project_membership"`
}
