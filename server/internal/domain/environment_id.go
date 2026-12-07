package domain

const (
	EnvironmentIDConfirming = "confirming"
	EnvironmentIDOutdated   = "outdated"
	EnvironmentIDApplied    = "applied"
)

const (
	EnvironmentIDRolloutPending  = "pending"
	EnvironmentIDRolloutComplete = "complete"
)

// 闸门未 complete 时忽略行状态一律返回 confirming（混跑期新旧写入均不可信）。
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

func EnvironmentIDObserved(want, got string) string {
	if got == want {
		return EnvironmentIDApplied
	}
	return EnvironmentIDOutdated
}
