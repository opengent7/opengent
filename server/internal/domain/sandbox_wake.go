package domain

import "github.com/opengent7/opengent/server/internal/provider"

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

func WakeKind(c provider.Capabilities) string {
	switch c.Hibernate {
	case provider.HibernateStop:
		return SandboxWakeCold
	case provider.HibernatePause:
		return SandboxWakeWarm
	}
	return ""
}
