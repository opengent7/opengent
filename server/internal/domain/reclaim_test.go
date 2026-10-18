package domain

import (
	"testing"
	"time"
)

func TestPlanReclaim(t *testing.T) {
	since := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	policy := PlatformLifecycleDefaults() // 30 天，提前 7 天、1 天提醒
	due := since.Add(30 * day)
	sent := func(d int64, at time.Time) ReclaimNotice { return ReclaimNotice{Ref: since, Day: d, At: at, Set: true} }
	noNotice := policy
	noNotice.ReclaimNoticeDays = nil
	for _, tc := range []struct {
		name   string
		policy Lifecycle
		notice ReclaimNotice
		now    time.Time
		want   ReclaimStep
		day    int64
	}{
		{"long before", policy, ReclaimNotice{}, since.Add(10 * day), ReclaimNone, 0},
		{"seven days before", policy, ReclaimNotice{}, due.Add(-7 * day), ReclaimNotify, 7},
		{"seven-day notice already sent", policy, sent(7, due.Add(-7*day)), due.Add(-3 * day), ReclaimNone, 0},
		{"one day before", policy, sent(7, due.Add(-7*day)), due.Add(-day), ReclaimNotify, 1},
		{"both points crossed at once: only the nearest", policy, ReclaimNotice{}, due.Add(-12 * time.Hour), ReclaimNotify, 1},
		{"due after the last notice", policy, sent(1, due.Add(-day)), due, ReclaimNow, 0},
		{"due but the last notice was late", policy, sent(1, due.Add(2*day)), due.Add(2*day + 12*time.Hour), ReclaimNone, 0},
		{"late notice has waited a day", policy, sent(1, due.Add(2*day)), due.Add(3 * day), ReclaimNow, 0},
		{"overdue without any notice", policy, ReclaimNotice{}, due.Add(5 * day), ReclaimNotify, 1},
		{
			"notice for an older activity is ignored", policy,
			ReclaimNotice{Ref: since.Add(-day), Day: 1, At: due.Add(-2 * day), Set: true},
			due, ReclaimNotify, 1,
		},
		{"no notices configured", noNotice, ReclaimNotice{}, due, ReclaimNow, 0},
		{"no notices, not due", noNotice, ReclaimNotice{}, due.Add(-time.Second), ReclaimNone, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, d := PlanReclaim(since, tc.policy, tc.notice, tc.now)
			if got != tc.want || d != tc.day {
				t.Fatalf("PlanReclaim = %v, %d; want %v, %d", got, d, tc.want, tc.day)
			}
		})
	}
}

func TestReclaimSince(t *testing.T) {
	created := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	later := created.Add(time.Hour)
	if got := ReclaimSince(nil, created); !got.Equal(created) {
		t.Fatal(got)
	}
	if got := ReclaimSince(&later, created); !got.Equal(later) {
		t.Fatal(got)
	}
}
