package domain

import "github.com/opengent7/opengent/server/internal/provider"

// 仅基于目标能力返回冷/热唤醒，严禁暴露目标其他配置（成员可能无权查看目标）。
const (
	SandboxWakeWarm = "warm"
	SandboxWakeCold = "cold"
)

func SandboxWake(c provider.Capabilities) string {
	if c.Hibernate == provider.HibernateStop {
		return SandboxWakeCold
	}
	return SandboxWakeWarm
}

// 未声明休眠方式时返回空串，使该次唤醒不计入统计样本。
func WakeKind(c provider.Capabilities) string {
	switch c.Hibernate {
	case provider.HibernateStop:
		return SandboxWakeCold
	case provider.HibernatePause:
		return SandboxWakeWarm
	}
	return ""
}
