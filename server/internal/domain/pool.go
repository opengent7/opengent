package domain

import "errors"

const PoolMinSandboxLevel = "gvisor"

var ErrPoolTargetType = errors.New("platform pool targets must be docker or kubernetes in agent mode")

func ValidatePoolTarget(targetType, accessMode string) error {
	if (targetType != "docker" && targetType != "kubernetes") || (accessMode != "" && accessMode != "agent") {
		return ErrPoolTargetType
	}
	return nil
}

func PoolSandboxLevel(level string) string { return StrongerSandbox(level, PoolMinSandboxLevel) }
