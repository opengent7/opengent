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
