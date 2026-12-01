package domain

import "github.com/opengent7/opengent/server/internal/provider"

// 沙箱目标上实例的唤醒方式（实例响应的 sandbox.wake）：成员据此在唤醒前提示是否冷启动。只依据目标的能力，不暴露目标的
// 其他配置（成员可能无权查看目标，例如目标已不再分配给实例所在项目）。
const (
	// SandboxWakeWarm 表示休眠为平台暂停，唤醒后进程保留。
	SandboxWakeWarm = "warm"
	// SandboxWakeCold 表示休眠时停止沙箱，唤醒是冷启动：文件保留，运行中的进程与终端会重启。
	SandboxWakeCold = "cold"
)

// SandboxWake 返回按目标能力（sandbox.CapabilitiesFor）计算的唤醒方式：Hibernate=stop 为冷启动，其余为热唤醒。
func SandboxWake(c provider.Capabilities) string {
	if c.Hibernate == provider.HibernateStop {
		return SandboxWakeCold
	}
	return SandboxWakeWarm
}

// WakeKind 返回按目标能力判断的唤醒耗时分组（客户端融合方案 6.13 W2）：休眠为停止计算资源的（Node 的 HibernateStop、SSH
// 停服务、K8s 缩到零、停止型沙箱）为 cold，平台暂停为 warm；能力未声明休眠方式时返回空串，该次唤醒不作为样本。
func WakeKind(c provider.Capabilities) string {
	switch c.Hibernate {
	case provider.HibernateStop:
		return SandboxWakeCold
	case provider.HibernatePause:
		return SandboxWakeWarm
	}
	return ""
}
