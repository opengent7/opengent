package domain

import "errors"

// 多租户共享资源池至少强制 gVisor（Kata 规格保持 Kata）。
const PoolMinSandboxLevel = "gvisor"

// 资源池仅限 Agent 模式 Docker/K8s（SSH 仅 L1 隔离，沙箱由第三方隔离）。
var ErrPoolTargetType = errors.New("platform pool targets must be docker or kubernetes in agent mode")

func ValidatePoolTarget(targetType, accessMode string) error {
	if (targetType != "docker" && targetType != "kubernetes") || (accessMode != "" && accessMode != "agent") {
		return ErrPoolTargetType
	}
	return nil
}

func PoolSandboxLevel(level string) string { return StrongerSandbox(level, PoolMinSandboxLevel) }
