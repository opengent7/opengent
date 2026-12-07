package domain

import (
	"errors"
	"testing"
	"time"
)

func TestSandboxUpgradeApplyPolicy(t *testing.T) {
	for _, tc := range []struct {
		raw, want string
	}{
		{``, SandboxUpgradeOnRebuild},
		{`{}`, SandboxUpgradeOnRebuild},
		{`{"sandbox_upgrade_apply":"on_rebuild"}`, SandboxUpgradeOnRebuild},
		{`{"sandbox_upgrade_apply":"auto_rebuild"}`, SandboxUpgradeAutoRebuild},
		{`{"sandbox_upgrade_apply":"rebuild_later_v2","unknown_key":1}`, SandboxUpgradeOnRebuild},
	} {
		p, err := ParseSecurityPolicy([]byte(tc.raw))
		if err != nil {
			t.Fatalf("%s: %v", tc.raw, err)
		}
		if p.SandboxUpgradeApply != tc.want {
			t.Errorf("%s: got %q, want %q", tc.raw, p.SandboxUpgradeApply, tc.want)
		}
		back, err := ParseSecurityPolicy(p.JSON())
		if err != nil || back.SandboxUpgradeApply != tc.want {
			t.Errorf("%s: round trip %q (%v)", tc.raw, back.SandboxUpgradeApply, err)
		}
	}
	for _, v := range []string{"", SandboxUpgradeOnRebuild, SandboxUpgradeAutoRebuild} {
		if err := ValidateSandboxUpgradeApply(v); err != nil {
			t.Errorf("%q: %v", v, err)
		}
	}
	if err := ValidateSandboxUpgradeApply("always"); !errors.Is(err, ErrInvalidSandboxUpgradeApply) {
		t.Errorf("unknown value: %v", err)
	}
	p := DefaultSecurityPolicy()
	p.SandboxUpgradeApply = "always"
	if err := p.Validate(); !errors.Is(err, ErrInvalidSandboxUpgradeApply) {
		t.Errorf("policy validate: %v", err)
	}
}

func TestSandboxImageUpgradePending(t *testing.T) {
	cur := SandboxImage{Image: "img@2", RuntimeVersionID: "rtv_2", SandboxImage: "img@2", SandboxRuntimeVersionID: "rtv_2"}
	for _, tc := range []struct {
		name           string
		in             SandboxImage
		stale, pending bool
	}{
		{"no sandbox yet", SandboxImage{Image: "img@2", RuntimeVersionID: "rtv_2", PendingRuntime: true}, false, false},
		{"up to date", cur, false, false},
		{"image changed", SandboxImage{Image: "img@3", RuntimeVersionID: "rtv_2", SandboxImage: "img@2", SandboxRuntimeVersionID: "rtv_2"}, true, true},
		{"runtime changed", SandboxImage{Image: "img@2", RuntimeVersionID: "rtv_3", SandboxImage: "img@2", SandboxRuntimeVersionID: "rtv_2"}, true, true},
		{"pending runtime", func() SandboxImage { s := cur; s.PendingRuntime = true; return s }(), false, true},
		{"pending image", func() SandboxImage { s := cur; s.PendingImage = true; return s }(), false, true},
	} {
		if got := tc.in.Stale(); got != tc.stale {
			t.Errorf("%s: stale = %v", tc.name, got)
		}
		if got := tc.in.UpgradePending(); got != tc.pending {
			t.Errorf("%s: pending = %v", tc.name, got)
		}
	}
}

func TestEgressWarningRoundTrip(t *testing.T) {
	at := time.Date(2026, 10, 24, 8, 0, 0, 0, time.FixedZone("CST", 8*3600))
	w, err := ParseEgressWarning(MarshalEgressWarning(InstanceEgressWarning{
		Code: "egress_policy_fallback", Reason: EgressWarningReasonTightenTimeout, TargetID: "tgt_1", OccurredAt: at,
	}))
	if err != nil || w == nil || w.Code != "egress_policy_fallback" || w.Reason != EgressWarningReasonTightenTimeout ||
		w.TargetID != "tgt_1" || !w.OccurredAt.Equal(at) || w.OccurredAt.Location() != time.UTC {
		t.Fatalf("round trip: %+v (%v)", w, err)
	}
	for _, raw := range []string{"", "null", " ", `{"reason":"x"}`} {
		if w, err := ParseEgressWarning([]byte(raw)); err != nil || w != nil {
			t.Errorf("%q: %+v (%v)", raw, w, err)
		}
	}
	if w, err := ParseEgressWarning([]byte(`{"code":"egress_policy_unenforced","reason":"r","future":true}`)); err != nil || w == nil {
		t.Errorf("unknown keys: %+v (%v)", w, err)
	}
	if _, err := ParseEgressWarning([]byte(`{`)); err == nil {
		t.Error("broken JSON must fail")
	}
}

func TestSandboxInstanceSettings(t *testing.T) {
	for _, raw := range []string{"", "{}"} {
		s, err := ParseSandboxInstanceSettings([]byte(raw))
		if err != nil || s != (SandboxInstanceSettings{}) {
			t.Fatalf("%q: %+v (%v)", raw, s, err)
		}
	}
	s, err := ParseSandboxInstanceSettings([]byte(`{"session_restart_notify_tenant_admins":true,"session_restart_warning_minutes":15,"egress_reapply_on_startup":true,"x":1}`))
	if err != nil || !s.SessionRestartNotifyTenantAdmins || s.SessionRestartWarningMinutes != 15 || !s.EgressReapplyOnStartup {
		t.Fatalf("parse: %+v (%v)", s, err)
	}
	if back, _ := ParseSandboxInstanceSettings(s.JSON()); back != s {
		t.Fatalf("round trip: %+v", back)
	}
	if s, _ := ParseSandboxInstanceSettings([]byte(`{"session_restart_warning_minutes":9999}`)); s.SessionRestartWarningMinutes != 0 {
		t.Errorf("out of range is read as off: %d", s.SessionRestartWarningMinutes)
	}
	for _, m := range []int{-1, MaxSessionRestartWarningMinutes + 1} {
		if err := (SandboxInstanceSettings{SessionRestartWarningMinutes: m}).Validate(); !errors.Is(err, ErrInvalidSandboxInstanceSettings) {
			t.Errorf("%d: %v", m, err)
		}
	}
	for _, m := range []int{0, 1, MaxSessionRestartWarningMinutes} {
		if err := (SandboxInstanceSettings{SessionRestartWarningMinutes: m}).Validate(); err != nil {
			t.Errorf("%d: %v", m, err)
		}
	}

	forced := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	on := SandboxInstanceSettings{SessionRestartWarningMinutes: 10}
	for _, tc := range []struct {
		name string
		s    SandboxInstanceSettings
		now  time.Time
		want bool
	}{
		{"off", SandboxInstanceSettings{}, forced.Add(-time.Minute), false},
		{"before the window", on, forced.Add(-10*time.Minute - time.Second), false},
		{"window start", on, forced.Add(-10 * time.Minute), true},
		{"inside", on, forced.Add(-time.Second), true},
		{"at the forced time", on, forced, false},
	} {
		if got := tc.s.SessionRestartWarnDue(forced, tc.now); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
	if on.SessionRestartWarnDue(time.Time{}, forced) {
		t.Error("unknown forced time")
	}
}
