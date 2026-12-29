package app

import "testing"

func TestParseOpenSandboxMigrationAttemptMatrix(t *testing.T) {
	cases := []struct {
		suffix     string
		wantAction string
		wantFence  uint64
		wantOK     bool
	}{
		{"cand.1", "cand", 1, true},
		{"act.2", "act", 2, true},
		{"freeze.3", "freeze", 3, true},
		{"park.4", "park", 4, true},
		{"cleanup.5", "cleanup", 5, true},
		{"restore.6", "restore", 6, true},
		{"", "", 0, false},
		{"cand", "", 0, false},
		{"cand.", "", 0, false},
		{"cand.0", "", 0, false},
		{"cand.-1", "", 0, false},
		{"cand.01", "", 0, false},
		{"cand.1.extra", "", 0, false},
		{"unknown.1", "", 0, false},
		{"cleanup.foo", "", 0, false},
		{"restore.1.2", "", 0, false},
		{"1", "", 0, false},
	}
	for _, tc := range cases {
		act, fence, ok := parseOpenSandboxMigrationAttempt(tc.suffix)
		if act != tc.wantAction || fence != tc.wantFence || ok != tc.wantOK {
			t.Errorf("parseOpenSandboxMigrationAttempt(%q) = (%q, %d, %v), want (%q, %d, %v)",
				tc.suffix, act, fence, ok, tc.wantAction, tc.wantFence, tc.wantOK)
		}
	}
}
