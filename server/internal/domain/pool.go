package domain

import "errors"

// PoolMinSandboxLevel 是平台资源池实例的最低沙箱等级（需求文档 §8.6.2、§6.8.7）：资源池机器由多个租户共享，
// 实例至少运行在 gVisor 中；Kata 规格保持 Kata。
const PoolMinSandboxLevel = "gvisor"

// ErrPoolTargetType 表示资源池只接入 Agent 模式的 Docker 与 K8s / K3s 机器（SSH 主机只支持 L1 隔离，沙箱平台由第三方隔离）。
var ErrPoolTargetType = errors.New("platform pool targets must be docker or kubernetes in agent mode")

// ValidatePoolTarget 校验资源池目标的类型与接入方式。
func ValidatePoolTarget(targetType, accessMode string) error {
	if (targetType != "docker" && targetType != "kubernetes") || (accessMode != "" && accessMode != "agent") {
		return ErrPoolTargetType
	}
	return nil
}

// PoolSandboxLevel 返回资源池目标的最低沙箱等级：至少 gVisor。
func PoolSandboxLevel(level string) string { return StrongerSandbox(level, PoolMinSandboxLevel) }
