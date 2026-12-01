package domain

// 实例环境 ID 的采用状态（plan-client-instance-environment §6.2，agent_instances.environment_id_status）。
const (
	EnvironmentIDConfirming = "confirming"
	EnvironmentIDOutdated   = "outdated"
	EnvironmentIDApplied    = "applied"
)

// 环境 ID 发布闸门（platform_settings.environment_id_rollout）。
const (
	EnvironmentIDRolloutPending  = "pending"
	EnvironmentIDRolloutComplete = "complete"
)

// EnvironmentIDStatusFor 返回接口中实例的环境 ID 状态与 environment_id_pending。闸门不是 complete 时一律为 confirming，
// 不读行上的值：混跑期间旧版或新版写下的结果都不可信。
func EnvironmentIDStatusFor(rollout, rowStatus string) (status string, pending bool) {
	if rollout != EnvironmentIDRolloutComplete {
		return EnvironmentIDConfirming, true
	}
	switch rowStatus {
	case EnvironmentIDApplied:
		return EnvironmentIDApplied, false
	case EnvironmentIDOutdated:
		return EnvironmentIDOutdated, true
	}
	return EnvironmentIDConfirming, true
}

// EnvironmentIDObserved 比较 T3 描述符返回的环境 ID 与平台派生值：相等为 applied，否则为 outdated。
func EnvironmentIDObserved(want, got string) string {
	if got == want {
		return EnvironmentIDApplied
	}
	return EnvironmentIDOutdated
}
