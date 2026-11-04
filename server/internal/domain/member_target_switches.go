package domain

// MemberTargetSwitches 是租户成员自助接入执行目标的安全策略。
// 该开关默认开启，以保持成员 SSH 目标在功能引入前的宽松行为。
type MemberTargetSwitches struct {
	AllowMemberSSHTargets bool `json:"allow_member_ssh_targets"`
}

// MemberSSHTargetsAllowed 返回成员是否可以自助接入 SSH 目标。
func (p SecurityPolicy) MemberSSHTargetsAllowed() bool { return p.AllowMemberSSHTargets }
