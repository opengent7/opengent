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
