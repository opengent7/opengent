package domain

import (
	"testing"
	"time"
)

func TestVirtualKeyTTLDays(t *testing.T) {
	n := func(v int) *int { return &v }
	for _, c := range []struct {
		name      string
		requested *int
		max, want int
		err       bool
	}{
		{"default", nil, 90, 30, false},
		{"default capped by policy", nil, 7, 7, false},
		{"explicit", n(60), 90, 60, false},
		{"at max", n(90), 90, 90, false},
		{"over max", n(91), 90, 0, true},
		{"zero", n(0), 90, 0, true},
		{"negative", n(-1), 90, 0, true},
		{"invalid policy falls back to 90", n(90), 0, 90, false},
		{"policy 365", n(365), 365, 365, false},
	} {
		got, err := VirtualKeyTTLDays(c.requested, c.max)
		if (err != nil) != c.err || got != c.want {
			t.Errorf("%s: got %d, %v", c.name, got, err)
		}
	}
}

func TestVirtualKeyRestrictions(t *testing.T) {
	if _, err := NormalizeModelPatterns([]string{"claude-[", ""}); err == nil {
		t.Fatal("malformed pattern accepted")
	}
	p, err := NormalizeModelPatterns([]string{" claude-* ", "claude-*", "gpt-5"})
	if err != nil || len(p) != 2 {
		t.Fatalf("patterns %v %v", p, err)
	}
	for model, want := range map[string]bool{"claude-sonnet": true, "gpt-5": true, "gpt-5-mini": false, "x": false} {
		if VirtualKeyAllowsModel(p, model) != want {
			t.Errorf("model %s", model)
		}
	}
	if !VirtualKeyAllowsModel(nil, "anything") || !VirtualKeyAllowsRouteGroup(nil, "mrg_x") {
		t.Fatal("no restriction allows everything")
	}
	if VirtualKeyAllowsRouteGroup([]string{"mrg_a"}, "mrg_b") || !VirtualKeyAllowsRouteGroup([]string{"mrg_a"}, "mrg_a") {
		t.Fatal("route group restriction")
	}
	if _, err := NormalizeVirtualKeyName("a\nb"); err == nil {
		t.Fatal("control characters accepted")
	}
}

func TestVirtualKeyDenyReason(t *testing.T) {
	now := time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)
	ok := VirtualKeyAuthState{
		SecretMatches: true, ExpiresAt: now.Add(time.Hour), PolicyEnabled: true, TenantStatus: "active", ProjectStatus: "active",
		UserStatus: "active", MembershipStatus: "active", InProject: true, UserID: "usr_a", ProjectID: "prj_a",
	}
	if r := ok.DenyReason(now); r != "" {
		t.Fatalf("valid key denied: %s", r)
	}
	bound := ok
	bound.InstanceID, bound.InstanceFound, bound.InstanceState, bound.InstanceOwnerID, bound.InstanceProjectID = "ins_a", true, "stopped", "usr_a", "prj_a"
	if r := bound.DenyReason(now); r != "" {
		t.Fatalf("a stopped bound instance is fine (the caller is outside it): %s", r)
	}
	cases := map[string]func(s *VirtualKeyAuthState){
		VirtualKeyDenySecret:           func(s *VirtualKeyAuthState) { s.SecretMatches = false; s.Revoked = true },
		VirtualKeyDenyRevoked:          func(s *VirtualKeyAuthState) { s.Revoked = true },
		VirtualKeyDenyExpired:          func(s *VirtualKeyAuthState) { s.ExpiresAt = now },
		VirtualKeyDenyPolicy:           func(s *VirtualKeyAuthState) { s.PolicyEnabled = false },
		VirtualKeyDenyTenant:           func(s *VirtualKeyAuthState) { s.TenantStatus = "suspended" },
		VirtualKeyDenyProject:          func(s *VirtualKeyAuthState) { s.ProjectStatus = "archived" },
		VirtualKeyDenyMember:           func(s *VirtualKeyAuthState) { s.MembershipStatus = "disabled" },
		VirtualKeyDenyNotProjectMember: func(s *VirtualKeyAuthState) { s.InProject = false },
		VirtualKeyDenyInstance: func(s *VirtualKeyAuthState) {
			*s = bound
			s.InstanceState = "delete_pending"
		},
	}
	for want, mutate := range cases {
		s := ok
		mutate(&s)
		if got := s.DenyReason(now); got != want {
			t.Errorf("want %s, got %q", want, got)
		}
	}
	for name, mutate := range map[string]func(s *VirtualKeyAuthState){
		"missing":     func(s *VirtualKeyAuthState) { s.InstanceFound = false },
		"other owner": func(s *VirtualKeyAuthState) { s.InstanceOwnerID = "usr_b" },
		"other proj":  func(s *VirtualKeyAuthState) { s.InstanceProjectID = "prj_b" },
	} {
		s := bound
		mutate(&s)
		if s.DenyReason(now) != VirtualKeyDenyInstance {
			t.Errorf("bound instance %s accepted", name)
		}
	}
	if VirtualKeyStatusAt(now, false, now) != VirtualKeyExpired || VirtualKeyStatusAt(now.Add(time.Hour), true, now) != VirtualKeyRevoked ||
		VirtualKeyStatusAt(now.Add(time.Hour), false, now) != VirtualKeyActive {
		t.Fatal("status")
	}
}
