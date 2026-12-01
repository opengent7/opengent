package domain

import "testing"

func TestEnvironmentIDStatusFor(t *testing.T) {
	for _, tc := range []struct {
		rollout, row, want string
		pending            bool
	}{
		{EnvironmentIDRolloutPending, EnvironmentIDApplied, EnvironmentIDConfirming, true},
		{EnvironmentIDRolloutPending, EnvironmentIDOutdated, EnvironmentIDConfirming, true},
		{EnvironmentIDRolloutPending, EnvironmentIDConfirming, EnvironmentIDConfirming, true},
		{"", EnvironmentIDApplied, EnvironmentIDConfirming, true},
		{EnvironmentIDRolloutComplete, EnvironmentIDApplied, EnvironmentIDApplied, false},
		{EnvironmentIDRolloutComplete, EnvironmentIDOutdated, EnvironmentIDOutdated, true},
		{EnvironmentIDRolloutComplete, EnvironmentIDConfirming, EnvironmentIDConfirming, true},
		{EnvironmentIDRolloutComplete, "bogus", EnvironmentIDConfirming, true},
	} {
		got, pending := EnvironmentIDStatusFor(tc.rollout, tc.row)
		if got != tc.want || pending != tc.pending {
			t.Errorf("EnvironmentIDStatusFor(%q, %q) = %q, %v; want %q, %v", tc.rollout, tc.row, got, pending, tc.want, tc.pending)
		}
	}
}

func TestEnvironmentIDObserved(t *testing.T) {
	if got := EnvironmentIDObserved("a", "a"); got != EnvironmentIDApplied {
		t.Errorf("equal: %s", got)
	}
	if got := EnvironmentIDObserved("a", "b"); got != EnvironmentIDOutdated {
		t.Errorf("different: %s", got)
	}
}
