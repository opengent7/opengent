package domain

import (
	"errors"
	"testing"
	"time"
)

// TestSandboxUpgradeApplyPolicy 覆盖第 145 项的租户策略：缺省与未知取值读成 on_rebuild（不会自动发起重建），两个取值都能保存
// 与读回，API 输入只接受已知取值。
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

// TestSandboxImageUpgradePending 覆盖"待重建后生效"的判定：还没有沙箱时不算；沙箱运行的镜像或 Runtime 版本与实例记录不同、
// 或已有沙箱而还有待生效的变更时算。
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

// TestEgressWarningRoundTrip 覆盖第 117 项：保存的警告可以读回，空值与没有代码的值读成 nil，未知键被忽略。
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

// TestSandboxInstanceSettings 覆盖第 106、137 项的平台设置：默认全部关闭；读取忽略未知键、超出范围的提醒时间按不提醒；API
// 输入校验范围；提醒窗口的边界。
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
