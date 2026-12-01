package domain

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/provider"
)

func TestWakeKind(t *testing.T) {
	cases := map[string]string{
		provider.HibernateStop:  SandboxWakeCold,
		provider.HibernatePause: SandboxWakeWarm,
		"":                      "",
	}
	for hib, want := range cases {
		if got := WakeKind(provider.Capabilities{Hibernate: hib}); got != want {
			t.Fatalf("WakeKind(%q) = %q, want %q", hib, got, want)
		}
	}
}
