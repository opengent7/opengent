package domain

import (
	"errors"
	"testing"
)

func i64(v int64) *int64 { return &v }

func TestParseQuotas(t *testing.T) {
	q, err := ParseQuotas([]byte(`{"member_instances": 3, "member_running_instances": 2}`))
	if err != nil || *q.MemberInstances != 3 || *q.MemberRunningInstances != 2 || q.Instances != nil {
		t.Fatalf("got %+v, %v", q, err)
	}
	for _, raw := range []string{`{"unknown": 1}`, `{"instances": -1}`, `{"instances": "x"}`, `[1]`} {
		if _, err := ParseQuotas([]byte(raw)); !errors.Is(err, ErrInvalidQuotas) {
			t.Errorf("%s must be rejected, got %v", raw, err)
		}
	}
	if q, err := ParseQuotas(nil); err != nil || q.Instances != nil {
		t.Fatalf("empty input: %+v %v", q, err)
	}
}

func TestQuotasOverlay(t *testing.T) {
	plan := Quotas{Instances: i64(100), MemberInstances: i64(3), MemberRunningInstances: i64(2)}
	override := Quotas{Instances: i64(500), CPUCores: i64(64)}
	got := plan.Overlay(override)
	if *got.Instances != 500 || *got.CPUCores != 64 || *got.MemberInstances != 3 || got.MemoryGiB != nil {
		t.Fatalf("overlay: %+v", got)
	}
	if *plan.Instances != 100 {
		t.Fatal("overlay must not modify the base")
	}
	back, err := ParseQuotas(got.JSON())
	if err != nil || *back.Instances != 500 || back.StorageGiB != nil {
		t.Fatalf("round trip: %+v %v", back, err)
	}
}

func TestNextTenantStatus(t *testing.T) {
	cases := []struct {
		current, op, want string
		ok                bool
	}{
		{TenantActive, "suspend", TenantSuspended, true},
		{TenantSuspended, "resume", TenantActive, true},
		{TenantSuspended, "suspend", "", false},
		{TenantActive, "resume", "", false},
		{TenantDeleting, "suspend", "", false},
		{TenantDeleting, "resume", "", false},
	}
	for _, tc := range cases {
		got, err := NextTenantStatus(tc.current, tc.op)
		if got != tc.want || (err == nil) != tc.ok {
			t.Errorf("%s %s: got %q, %v", tc.current, tc.op, got, err)
		}
	}
}

func TestValidateTenantSlug(t *testing.T) {
	for slug, want := range map[string]error{
		"acme": nil, "a1": nil, "acme-corp": nil, "9lives": nil,
		"a": ErrInvalidSlug, "-acme": ErrInvalidSlug, "Acme": ErrInvalidSlug, "ac_me": ErrInvalidSlug,
		"acme corp": ErrInvalidSlug, string(make([]byte, 64)): ErrInvalidSlug, "admin": ErrReservedSlug, "platform": ErrReservedSlug,
	} {
		if err := ValidateTenantSlug(slug); !errors.Is(err, want) {
			t.Errorf("%q: got %v, want %v", slug, err, want)
		}
	}
}

func TestCheckInstanceQuota(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	class := InstanceClass{Key: DefaultInstanceClass, CPUMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30}
	tenant := Quotas{
		Instances: n(10), RunningInstances: n(4), CPUCores: n(8), MemoryGiB: n(16), StorageGiB: n(100),
		MemberInstances: n(3), MemberRunningInstances: n(2),
	}
	project := Quotas{Instances: n(5), RunningInstances: n(3)}
	cases := []struct {
		name     string
		u        InstanceUsage
		creating bool
		scope    string
		quota    string
	}{
		{"within limits", InstanceUsage{MemberInstances: 2, MemberRunning: 1}, true, "", ""},
		{"member instances", InstanceUsage{MemberInstances: 3}, true, "member", "member_instances"},
		{"member running", InstanceUsage{MemberRunning: 2}, true, "member", "member_running_instances"},
		{"start ignores instance count", InstanceUsage{MemberInstances: 3, MemberRunning: 1}, false, "", ""},
		{"project instances", InstanceUsage{ProjectInstances: 5}, true, "project", "instances"},
		{"project running", InstanceUsage{ProjectRunning: 3}, false, "project", "running_instances"},
		{"tenant running", InstanceUsage{TenantRunning: 4}, false, "tenant", "running_instances"},
		{"tenant cpu", InstanceUsage{TenantCPUMillis: 7000}, false, "tenant", "cpu_cores"},
		{"tenant memory", InstanceUsage{TenantMemoryBytes: 13 << 30}, false, "tenant", "memory_gib"},
		{"tenant storage", InstanceUsage{TenantDiskBytes: 90 << 30}, true, "tenant", "storage_gib"},
		{"tenant storage not checked on start", InstanceUsage{TenantDiskBytes: 90 << 30}, false, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckInstanceQuota(tenant, project, tc.u, class, tc.creating)
			if tc.scope == "" {
				if err != nil {
					t.Fatalf("unexpected %v", err)
				}
				return
			}
			var qe *QuotaExceededError
			if !errors.As(err, &qe) || qe.Scope != tc.scope || qe.Quota != tc.quota {
				t.Fatalf("got %v, want %s/%s", err, tc.scope, tc.quota)
			}
		})
	}
	// 未设置的配额不限制。
	if err := CheckInstanceQuota(Quotas{}, Quotas{}, InstanceUsage{MemberInstances: 1000}, class, true); err != nil {
		t.Fatal(err)
	}
	var qe *QuotaExceededError
	if err := CheckInstanceQuota(tenant, project, InstanceUsage{TenantCPUMillis: 7000}, class, false); !errors.As(err, &qe) || qe.Limit != 8 {
		t.Fatalf("cpu limit must be reported in cores: %v", err)
	}
}
