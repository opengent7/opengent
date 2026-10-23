package domain

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/provider"
)

func TestSandboxWake(t *testing.T) {
	cases := []struct {
		hibernate string
		want      string
	}{
		{provider.HibernateStop, SandboxWakeCold},
		{provider.HibernatePause, SandboxWakeWarm},
		{"", SandboxWakeWarm}, // CapabilitiesFor 把未声明的休眠方式补为 pause
	}
	for _, c := range cases {
		if got := SandboxWake(provider.Capabilities{Hibernate: c.hibernate}); got != c.want {
			t.Errorf("hibernate %q: got %s, want %s", c.hibernate, got, c.want)
		}
	}
}
