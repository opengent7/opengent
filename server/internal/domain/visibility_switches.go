package domain

type VisibilitySwitches struct {
	HideTenantEgressRules           bool `json:"hide_tenant_egress_rules"`
	TargetsRequireProjectMembership bool `json:"targets_require_project_membership"`
}
