package domain

import (
	"errors"
	"testing"
)

func TestParseRelaySettingsIsLenient(t *testing.T) {
	def := DefaultRelaySettings()
	cases := map[string]RelaySettings{
		``:         def,
		`{}`:       def,
		`not json`: def,
		`[]`:       def,
		`{"platform_entry_chooser":"by_plan","cert_renewal":"manual"}`:   {PlatformEntryChooser: PlatformEntryChooserByPlan, CertRenewal: RelayCertRenewalManual},
		`{"platform_entry_chooser":"everyone","cert_renewal":"manual"}`:  {PlatformEntryChooser: PlatformEntryChooserTenantAdmin, CertRenewal: RelayCertRenewalManual},
		`{"platform_entry_chooser":"super_admin_only","cert_renewal":7}`: {PlatformEntryChooser: PlatformEntryChooserSuperAdminOnly, CertRenewal: RelayCertRenewalAuto},
		`{"cert_renewal":"manual","future_field":true}`:                  {PlatformEntryChooser: PlatformEntryChooserTenantAdmin, CertRenewal: RelayCertRenewalManual},
	}
	for raw, want := range cases {
		if got := ParseRelaySettings([]byte(raw)); got != want {
			t.Fatalf("%s: %+v", raw, got)
		}
	}
	if def.PlatformEntryChooser != PlatformEntryChooserTenantAdmin || def.CertRenewal != RelayCertRenewalAuto {
		t.Fatalf("defaults must keep the confirmed behaviour: %+v", def)
	}
}

func TestRelaySettingsValidate(t *testing.T) {
	for _, s := range []RelaySettings{
		{PlatformEntryChooser: PlatformEntryChooserTenantAdmin, CertRenewal: RelayCertRenewalAuto},
		{PlatformEntryChooser: PlatformEntryChooserSuperAdminOnly, CertRenewal: RelayCertRenewalManual},
		{PlatformEntryChooser: PlatformEntryChooserByPlan, CertRenewal: RelayCertRenewalAuto},
	} {
		if err := s.Validate(); err != nil {
			t.Fatalf("%+v: %v", s, err)
		}
	}
	for _, s := range []RelaySettings{
		{},
		{PlatformEntryChooser: PlatformEntryChooserTenantAdmin},
		{CertRenewal: RelayCertRenewalAuto},
		{PlatformEntryChooser: "anyone", CertRenewal: RelayCertRenewalAuto},
		{PlatformEntryChooser: PlatformEntryChooserByPlan, CertRenewal: "never"},
	} {
		if err := s.Validate(); !errors.Is(err, ErrInvalidRelaySettings) {
			t.Fatalf("%+v must be rejected: %v", s, err)
		}
	}
}

func TestCheckPlatformEntryChoice(t *testing.T) {
	const d, r = PlatformEntryDirect, PlatformEntryRelay
	cases := []struct {
		chooser           string
		super, plan       bool
		from, to          string
		want              error
		editable, relayOK bool
	}{
		// tenant_admin（默认）：租户管理员两个方向都可以。
		{chooser: PlatformEntryChooserTenantAdmin, from: d, to: r, editable: true, relayOK: true},
		{chooser: PlatformEntryChooserTenantAdmin, from: r, to: d, editable: true, relayOK: true},
		{chooser: PlatformEntryChooserTenantAdmin, from: "", to: r, editable: true, relayOK: true},
		// super_admin_only：租户管理员不能改（两个方向），入口不变（包括新建时选直连）允许；超级管理员可以。
		{chooser: PlatformEntryChooserSuperAdminOnly, from: d, to: r, want: ErrPlatformEntrySuperAdminOnly},
		{chooser: PlatformEntryChooserSuperAdminOnly, from: r, to: d, want: ErrPlatformEntrySuperAdminOnly},
		{chooser: PlatformEntryChooserSuperAdminOnly, from: "", to: "", relayOK: false},
		{chooser: PlatformEntryChooserSuperAdminOnly, from: r, to: r},
		{chooser: PlatformEntryChooserSuperAdminOnly, super: true, from: d, to: r, editable: true, relayOK: true},
		// by_plan：套餐允许时可以选中继；改回直连总是允许；超级管理员不受限。
		{chooser: PlatformEntryChooserByPlan, from: d, to: r, want: ErrRelayNotInPlan, editable: true},
		{chooser: PlatformEntryChooserByPlan, from: "", to: r, want: ErrRelayNotInPlan, editable: true},
		{chooser: PlatformEntryChooserByPlan, plan: true, from: d, to: r, editable: true, relayOK: true},
		{chooser: PlatformEntryChooserByPlan, from: r, to: d, editable: true},
		{chooser: PlatformEntryChooserByPlan, from: r, to: r, editable: true},
		{chooser: PlatformEntryChooserByPlan, super: true, from: d, to: r, editable: true, relayOK: true},
	}
	for _, tc := range cases {
		s := RelaySettings{PlatformEntryChooser: tc.chooser, CertRenewal: RelayCertRenewalAuto}
		if err := s.CheckPlatformEntryChoice(tc.super, tc.plan, tc.from, tc.to); !errors.Is(err, tc.want) {
			t.Fatalf("%+v: %v", tc, err)
		}
		if tc.from == d && tc.to == r || tc.from == "" && tc.to == "" {
			if got := s.PlatformEntryEditable(tc.super); got != (tc.chooser != PlatformEntryChooserSuperAdminOnly || tc.super) {
				t.Fatalf("%+v editable: %v", tc, got)
			}
			if got := s.RelaySelectable(tc.super, tc.plan); got != tc.relayOK {
				t.Fatalf("%+v relay selectable: %v", tc, got)
			}
		}
	}
}

func TestPlatformEntryMigration(t *testing.T) {
	for v, ok := range map[string]bool{"": true, PlatformEntryKeepUntilRebuild: true, PlatformEntryRebuildOnNextWake: true, "rebuild_now": false} {
		if err := ValidatePlatformEntryMigration(v); (err == nil) != ok {
			t.Fatalf("%q: %v", v, err)
		}
	}
	cases := []struct {
		migration, target, instance string
		due                         bool
	}{
		{PlatformEntryKeepUntilRebuild, PlatformEntryRelay, PlatformEntryDirect, false},
		{"", PlatformEntryRelay, PlatformEntryDirect, false},
		{PlatformEntryRebuildOnNextWake, PlatformEntryRelay, PlatformEntryDirect, true},
		{PlatformEntryRebuildOnNextWake, PlatformEntryDirect, PlatformEntryRelay, true},
		{PlatformEntryRebuildOnNextWake, "", PlatformEntryRelay, true},
		{PlatformEntryRebuildOnNextWake, PlatformEntryRelay, PlatformEntryRelay, false},
		{PlatformEntryRebuildOnNextWake, PlatformEntryRelay, "", false}, // 还没有沙箱：按目标当前的入口创建
	}
	for _, tc := range cases {
		if got := PlatformEntryRebuildDue(tc.migration, tc.target, tc.instance); got != tc.due {
			t.Fatalf("%+v: %v", tc, got)
		}
	}
	if err := (SandboxTarget{
		Driver: SandboxDriverE2B, Hosting: SandboxSelfHosted, Endpoint: "https://e2b.example.com", MaxConcurrency: 1,
		PlatformEntryMigration: "sometimes",
	}).Validate(); !errors.Is(err, ErrInvalidPlatformEntryMigration) {
		t.Fatalf("invalid migration in the sandbox input: %v", err)
	}
}
