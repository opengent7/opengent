package domain

import (
	"testing"
	"time"
)

func TestScheduledSnapshotDue(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := now.Add(-d); return &v }
	created := now.Add(-30 * 24 * time.Hour)
	tests := []struct {
		name string
		in   ScheduledSnapshotInput
		want bool
	}{
		{"disabled", ScheduledSnapshotInput{IntervalHours: 0, Created: created}, false},
		{"never snapshotted, old enough", ScheduledSnapshotInput{IntervalHours: 24, Created: created}, true},
		{"never snapshotted, too new", ScheduledSnapshotInput{IntervalHours: 24, Created: now.Add(-time.Hour)}, false},
		{"interval not elapsed", ScheduledSnapshotInput{IntervalHours: 24, LastSnapshot: at(12 * time.Hour), LastActive: at(time.Hour), Created: created}, false},
		{"no activity since last snapshot", ScheduledSnapshotInput{IntervalHours: 24, LastSnapshot: at(48 * time.Hour), LastActive: at(50 * time.Hour), Created: created}, false},
		{"never active since last snapshot", ScheduledSnapshotInput{IntervalHours: 24, LastSnapshot: at(48 * time.Hour), Created: created}, false},
		{"due, stopped", ScheduledSnapshotInput{IntervalHours: 24, LastSnapshot: at(48 * time.Hour), LastActive: at(5 * time.Minute), Created: created}, true},
		{"running and in use", ScheduledSnapshotInput{IntervalHours: 24, Running: true, LastSnapshot: at(48 * time.Hour), LastActive: at(5 * time.Minute), Created: created}, false},
		{"running and idle", ScheduledSnapshotInput{IntervalHours: 24, Running: true, LastSnapshot: at(48 * time.Hour), LastActive: at(40 * time.Minute), Created: created}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ScheduledSnapshotDue(tt.in, now); got != tt.want {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSnapshotPolicyFields(t *testing.T) {
	i := func(v int64) *int64 { return &v }
	for _, tc := range []struct {
		s  LifecycleSettings
		ok bool
	}{
		{LifecycleSettings{SnapshotIntervalHours: i(0)}, true},
		{LifecycleSettings{SnapshotIntervalHours: i(24), SnapshotRetain: i(7)}, true},
		{LifecycleSettings{SnapshotIntervalHours: i(5)}, false},
		{LifecycleSettings{SnapshotIntervalHours: i(721)}, false},
		{LifecycleSettings{SnapshotRetain: i(0)}, false},
		{LifecycleSettings{SnapshotRetain: i(31)}, false},
	} {
		if err := tc.s.Validate(); (err == nil) != tc.ok {
			t.Errorf("%+v: err = %v", tc.s, err)
		}
	}
	l := MergeLifecycle([]PolicyLayer{{Level: PolicyTenant, Settings: LifecycleSettings{SnapshotIntervalHours: i(24)}}})
	if l.SnapshotIntervalHours != 24 || l.SnapshotRetain != DefaultSnapshotRetain || l.Sources["snapshot_interval_hours"] != PolicyTenant {
		t.Fatalf("merged: %+v", l)
	}
	if err := CheckPolicyWrite(WriterProjectAdmin, PolicyProject, LifecycleSettings{SnapshotRetain: i(3)}, PlatformLifecycleDefaults()); err == nil {
		t.Fatal("project admins must not set snapshot fields")
	}
}
