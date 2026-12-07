package domain

type VisibilitySwitches struct {
	// 对无权者隐藏规则（删改返 NOT_FOUND 防枚举），规则仍照常生效。
	HideTenantEgressRules           bool `json:"hide_tenant_egress_rules"`
	TargetsRequireProjectMembership bool `json:"targets_require_project_membership"`
}
