package domain

import (
	"errors"
	"testing"
	"time"
)

func TestBackendCostSwitchDefault(t *testing.T) {
	if DefaultSecurityPolicy().RecordBackendCost {
		t.Fatal("recording backend costs must be off by default")
	}
	p, err := ParseSecurityPolicy([]byte(`{"record_backend_cost":true}`))
	if err != nil || !p.RecordBackendCost {
		t.Fatalf("parse: %+v %v", p, err)
	}
	if p, _ := ParseSecurityPolicy([]byte(`{}`)); p.RecordBackendCost {
		t.Fatal("a stored policy without the key must not record backend costs")
	}
}

func TestBackendCostDayRange(t *testing.T) {
	now := time.Date(2026, 10, 25, 8, 0, 0, 0, time.UTC)
	d := func(s string) *time.Time {
		v, _ := time.Parse(time.DateOnly, s)
		return &v
	}
	for _, tc := range []struct {
		name       string
		from, to   *time.Time
		start, end string
		field      string
	}{
		{name: "default last 7 days", start: "2026-10-19", end: "2026-10-25"},
		{name: "only to", to: d("2026-10-10"), start: "2026-10-04", end: "2026-10-10"},
		{name: "default clipped to retention", to: d("2026-09-27"), start: "2026-09-26", end: "2026-09-27"},
		{name: "30 days", from: d("2026-09-26"), to: d("2026-10-25"), start: "2026-09-26", end: "2026-10-25"},
		{name: "future", to: d("2026-10-26"), field: "to"},
		{name: "reversed", from: d("2026-10-25"), to: d("2026-10-24"), field: "from"},
		{name: "too old", from: d("2026-09-25"), to: d("2026-09-30"), field: "from"},
	} {
		start, end, err := BackendCostDayRange(tc.from, tc.to, now)
		if tc.field != "" {
			var fe *GatewayFieldError
			if !errors.As(err, &fe) || fe.Field != tc.field {
				t.Errorf("%s: err = %v, want field %s", tc.name, err, tc.field)
			}
			continue
		}
		if err != nil || start.Format(time.DateOnly) != tc.start || end.Format(time.DateOnly) != tc.end {
			t.Errorf("%s: %s..%s %v, want %s..%s", tc.name, start.Format(time.DateOnly), end.Format(time.DateOnly), err, tc.start, tc.end)
		}
	}
}

func TestBackendCostFrom(t *testing.T) {
	for _, tc := range []struct {
		name                               string
		unit, standard, actual, quota, qpu string
		want                               BackendCostAmounts
	}{
		{
			name: "sub2api", unit: "usd", standard: "0.013", actual: "0.0155",
			want: BackendCostAmounts{Unit: "usd", Currency: "USD", Actual: "0.0155", Standard: "0.013", ActualUSD: "0.0155"},
		},
		{
			name: "new api without conversion", unit: "quota_points", actual: "7500",
			want: BackendCostAmounts{Unit: "quota_points", Actual: "7500"},
		},
		{
			name: "new api quota field", unit: "quota_points", quota: "500000", qpu: "500000",
			want: BackendCostAmounts{Unit: "quota_points", Actual: "500000", ActualUSD: "1", QuotaPerUnit: "500000"},
		},
		{
			name: "new api invalid quota per unit", unit: "quota_points", actual: "7500", qpu: "0",
			want: BackendCostAmounts{Unit: "quota_points", Actual: "7500"},
		},
		{
			name: "not a number", unit: "usd", standard: "n/a", actual: "",
			want: BackendCostAmounts{Unit: "usd", Currency: "USD"},
		},
	} {
		if got := BackendCostFrom(tc.unit, tc.standard, tc.actual, tc.quota, tc.qpu); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}
