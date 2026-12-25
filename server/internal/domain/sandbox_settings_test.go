package domain

import (
	"errors"
	"strings"
	"testing"
)

func sbPtr[T any](v T) *T { return &v }

func TestSandboxTargetSettingsDefaults(t *testing.T) {
	d := DefaultSandboxTargetSettings()
	if d.StrictAccountChecks || !d.CustomImages || d.SnapshotRetention != 1 || d.SnapshotExpirationDays != 0 || d.ResourceShape != SandboxResourceShapeRoundUp {
		t.Fatalf("defaults must be the confirmed behaviour: %+v", d)
	}
	if got := ParseSandboxTargetSettings([]byte(`{}`)); got != d {
		t.Fatalf("empty settings = %+v", got)
	}
	if got := ParseSandboxTargetSettings(nil); got != d {
		t.Fatalf("missing settings = %+v", got)
	}
}

func TestParseSandboxTargetSettingsIsLenient(t *testing.T) {
	cases := []struct {
		raw  string
		want SandboxTargetSettings
	}{
		{
			`{"strict_account_checks":true,"custom_images":false,"snapshot_retention":5,"snapshot_expiration_days":30,"resource_shape":"reject"}`,
			SandboxTargetSettings{StrictAccountChecks: true, CustomImages: false, SnapshotRetention: 5, SnapshotExpirationDays: 30, ResourceShape: SandboxResourceShapeReject},
		},
		{`{"future":1,"strict_account_checks":"yes","snapshot_retention":11,"snapshot_expiration_days":-1,"resource_shape":"shrink"}`, DefaultSandboxTargetSettings()},
		{`{"snapshot_retention":2.5}`, DefaultSandboxTargetSettings()},
		{`not json`, DefaultSandboxTargetSettings()},
	}
	for _, tc := range cases {
		if got := ParseSandboxTargetSettings([]byte(tc.raw)); got != tc.want {
			t.Errorf("Parse(%s) = %+v, want %+v", tc.raw, got, tc.want)
		}
	}
}

func TestSandboxTargetSettingsApply(t *testing.T) {
	base := DefaultSandboxTargetSettings()
	cases := []struct {
		name   string
		driver string
		patch  SandboxTargetSettingsPatch
		want   SandboxTargetSettings
		errSub string
	}{
		{
			name: "strict on", driver: SandboxDriverDaytona, patch: SandboxTargetSettingsPatch{StrictAccountChecks: sbPtr(true)},
			want: SandboxTargetSettings{StrictAccountChecks: true, CustomImages: true, SnapshotRetention: 1, ResourceShape: SandboxResourceShapeRoundUp},
		},
		{
			name: "custom images off", driver: SandboxDriverE2B, patch: SandboxTargetSettingsPatch{CustomImages: sbPtr(false)},
			want: SandboxTargetSettings{CustomImages: false, SnapshotRetention: 1, ResourceShape: SandboxResourceShapeRoundUp},
		},
		{
			name: "vercel retention bounds", driver: SandboxDriverVercel, patch: SandboxTargetSettingsPatch{SnapshotRetention: sbPtr(10), SnapshotExpirationDays: sbPtr(365), ResourceShape: sbPtr(SandboxResourceShapeReject)},
			want: SandboxTargetSettings{CustomImages: true, SnapshotRetention: 10, SnapshotExpirationDays: 365, ResourceShape: SandboxResourceShapeReject},
		},
		{name: "retention 0", driver: SandboxDriverVercel, patch: SandboxTargetSettingsPatch{SnapshotRetention: sbPtr(0)}, errSub: "snapshot_retention"},
		{name: "retention 11", driver: SandboxDriverVercel, patch: SandboxTargetSettingsPatch{SnapshotRetention: sbPtr(11)}, errSub: "snapshot_retention"},
		{name: "expiration 366", driver: SandboxDriverVercel, patch: SandboxTargetSettingsPatch{SnapshotExpirationDays: sbPtr(366)}, errSub: "snapshot_expiration_days"},
		{name: "expiration negative", driver: SandboxDriverVercel, patch: SandboxTargetSettingsPatch{SnapshotExpirationDays: sbPtr(-1)}, errSub: "snapshot_expiration_days"},
		{name: "bad shape", driver: SandboxDriverVercel, patch: SandboxTargetSettingsPatch{ResourceShape: sbPtr("shrink")}, errSub: "resource_shape"},
		{name: "retention on daytona", driver: SandboxDriverDaytona, patch: SandboxTargetSettingsPatch{SnapshotRetention: sbPtr(2)}, errSub: "only for vercel"},
		{name: "shape on e2b", driver: SandboxDriverE2B, patch: SandboxTargetSettingsPatch{ResourceShape: sbPtr(SandboxResourceShapeRoundUp)}, errSub: "only for vercel"},
		{name: "expiration on opensandbox", driver: SandboxDriverOpenSandbox, patch: SandboxTargetSettingsPatch{SnapshotExpirationDays: sbPtr(0)}, errSub: "only for vercel"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := base.Apply(tc.driver, tc.patch)
			if tc.errSub != "" {
				if !errors.Is(err, ErrInvalidSandboxSettings) || !strings.Contains(err.Error(), tc.errSub) {
					t.Fatalf("err = %v, want %q", err, tc.errSub)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("Apply = %+v %v, want %+v", got, err, tc.want)
			}
		})
	}
	if _, err := base.Apply("unknown", SandboxTargetSettingsPatch{}); !errors.Is(err, ErrInvalidSandboxDriver) {
		t.Fatalf("unknown driver: %v", err)
	}
	if !(SandboxTargetSettingsPatch{}).Empty() || (SandboxTargetSettingsPatch{CustomImages: sbPtr(true)}).Empty() {
		t.Fatal("Empty")
	}
}

func TestSandboxTargetValidateSettings(t *testing.T) {
	tgt := SandboxTarget{
		Driver: SandboxDriverDaytona, Hosting: SandboxSaaS, Endpoint: "https://app.daytona.io/api", Region: "us", DataProcessor: "Daytona",
		Acknowledged: true, MaxConcurrency: 1, Settings: SandboxTargetSettingsPatch{SnapshotRetention: sbPtr(3)},
	}
	if err := tgt.Validate(); !errors.Is(err, ErrInvalidSandboxSettings) {
		t.Fatalf("daytona with snapshot_retention: %v", err)
	}
	tgt.Settings = SandboxTargetSettingsPatch{StrictAccountChecks: sbPtr(true)}
	if err := tgt.Validate(); err != nil {
		t.Fatal(err)
	}
	desc, ok := LookupSandboxDriverDescriptor(tgt.Driver)
	if !ok {
		t.Fatalf("descriptor missing for %q", tgt.Driver)
	}
	if s := tgt.ResolvedSettingsWithDescriptor(desc); !s.StrictAccountChecks || !s.CustomImages || s.SnapshotRetention != 1 {
		t.Fatalf("resolved: %+v", s)
	}
}

func TestSandboxDriverSettings(t *testing.T) {
	if s := StoredSandboxDriverSettings([]byte(`{}`)); s.Invalid || len(s.Hidden) != 0 || !s.Offered(SandboxDriverVercel) {
		t.Fatalf("default offers every driver: %+v", s)
	}
	s := StoredSandboxDriverSettings([]byte(`{"hidden_drivers":["vercel","daytona"]}`))
	if s.Invalid || strings.Join(s.Hidden, ",") != "daytona,vercel" || s.Offered(SandboxDriverDaytona) || !s.Offered(SandboxDriverE2B) {
		t.Fatalf("stored parse: %+v", s)
	}
	for _, raw := range []string{`bad`, `{"hidden_drivers":["vercel","vercel"]}`, `{"hidden_drivers":["Bad"]}`, `{"hidden_drivers":[3]}`} {
		if got := StoredSandboxDriverSettings([]byte(raw)); !got.Invalid || got.Hidden == nil || got.Offered(SandboxDriverE2B) {
			t.Errorf("StoredSandboxDriverSettings(%s) = %+v, want invalid", raw, got)
		}
	}
	for _, tc := range []struct {
		hidden []string
		ok     bool
	}{
		{nil, true},
		{[]string{"vercel", "daytona"}, true},
		{[]string{"cubesandbox", "space"}, true},
		{[]string{"vercel", "vercel"}, false},
		{[]string{"k8s"}, false},
	} {
		if err := (SandboxDriverSettings{Hidden: tc.hidden}).Validate(); (err == nil) != tc.ok {
			t.Errorf("Validate(%v) = %v", tc.hidden, err)
		}
	}
}

func TestPickSandboxTargetResourceShape(t *testing.T) {
	cands := []SandboxCandidate{
		{TargetID: "tgt_a", Healthy: true, MaxConcurrency: 5, ShapeMismatch: "round up to 4 vCPU / 8 GB"},
	}
	_, err := PickSandboxTarget(cands, SandboxSpec{CPUMillis: 1000, MemoryBytes: 6 << 30})
	var le *SandboxLimitsError
	if !errors.As(err, &le) || !errors.Is(err, ErrNoCapacity) || !strings.Contains(err.Error(), "tgt_a (round up to 4 vCPU / 8 GB)") ||
		!strings.Contains(err.Error(), "resource shape") || strings.Contains(err.Error(), "per-instance resource limits") {
		t.Fatalf("shape-only exclusion: %v", err)
	}
	cands = append(cands, SandboxCandidate{TargetID: "tgt_b", Healthy: true, MaxConcurrency: 5})
	if got, err := PickSandboxTarget(cands, SandboxSpec{}); err != nil || got != "tgt_b" {
		t.Fatalf("pick = %q %v", got, err)
	}
	cands = []SandboxCandidate{
		{TargetID: "tgt_a", Healthy: true, MaxConcurrency: 5, ShapeMismatch: "x"},
		{TargetID: "tgt_c", Healthy: true, MaxConcurrency: 5, Limits: SandboxLimits{MaxCPUMillis: 500}},
	}
	_, err = PickSandboxTarget(cands, SandboxSpec{CPUMillis: 1000})
	if !strings.Contains(err.Error(), "tgt_c (cpu)") || !strings.Contains(err.Error(), "tgt_a (x)") {
		t.Fatalf("both: %v", err)
	}
}
