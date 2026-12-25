package sandbox

import (
	"slices"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider"
)

type accountDriver struct{ plainDriver }

func (*accountDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{CustomImage: true}
}

func (*accountDriver) AccountWarnings() map[string]string {
	return map[string]string{"z_unknown": "cannot confirm z", "a_unknown": "cannot confirm a"}
}

func TestStrictCheck(t *testing.T) {
	warned := provider.SandboxCheck{Reachable: true, Authorized: true, Warnings: []string{"other", "z_unknown", "a_unknown"}}
	if got := StrictCheck(&accountDriver{}, Settings{}, warned); !got.OK() || len(got.Warnings) != 3 {
		t.Fatalf("strict off: %+v", got)
	}
	got := StrictCheck(&accountDriver{}, Settings{StrictAccountChecks: true}, warned)
	if got.OK() || !strings.HasPrefix(got.Error, "a_unknown: ") || !strings.Contains(got.Error, "cannot confirm a") ||
		!slices.Equal(got.Warnings, []string{"other", "z_unknown"}) {
		t.Fatalf("strict on: %+v", got)
	}
	if !slices.Equal(warned.Warnings, []string{"other", "z_unknown", "a_unknown"}) {
		t.Fatal("the input must not be modified")
	}
	clean := provider.SandboxCheck{Reachable: true, Authorized: true, Warnings: []string{"other"}}
	if got := StrictCheck(&accountDriver{}, Settings{StrictAccountChecks: true}, clean); !got.OK() {
		t.Fatalf("no account warnings: %+v", got)
	}
	if got := StrictCheck(&plainDriver{}, Settings{StrictAccountChecks: true}, warned); !got.OK() {
		t.Fatalf("driver without AccountChecker: %+v", got)
	}
	failed := warned
	failed.Error = "daytona_network_tier: tier 1"
	if got := StrictCheck(&accountDriver{}, Settings{StrictAccountChecks: true}, failed); got.Error != failed.Error {
		t.Fatalf("already failed: %+v", got)
	}
}
