package service

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

func TestUsageDailyTimezoneParity(t *testing.T) {
	now := time.Date(2026, 10, 23, 2, 30, 0, 0, time.UTC)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := dashboardCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	validCases := []struct {
		name      string
		tz        string
		wantTZ    string
		wantDates []string
	}{
		{name: "empty_defaults_utc", tz: "", wantTZ: "UTC", wantDates: []string{"2026-10-22", "2026-10-23"}},
		{name: "utc", tz: "UTC", wantTZ: "UTC", wantDates: []string{"2026-10-22", "2026-10-23"}},
		{name: "los_angeles_previous_day", tz: "America/Los_Angeles", wantTZ: "America/Los_Angeles", wantDates: []string{"2026-10-21", "2026-10-22"}},
		{name: "shanghai_same_day", tz: "Asia/Shanghai", wantTZ: "Asia/Shanghai", wantDates: []string{"2026-10-22", "2026-10-23"}},
		{name: "etc_gmt_plus_5", tz: "Etc/GMT+5", wantTZ: "Etc/GMT+5", wantDates: []string{"2026-10-21", "2026-10-22"}},
	}

	for _, tc := range validCases {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			for attempt := range 2 {
				db := &dashboardUsageFakeDB{}
				st := &dashboardBatchStore{dashboardBaseStore: dashboardBaseStore{db: db}}
				svc := NewUsageService(st, discard)

				got, err := svc.Daily(ctx, 2, tc.tz, "", now)
				if err != nil {
					t.Fatalf("attempt %d: Daily(%q): %v", attempt, tc.tz, err)
				}
				if len(got) != len(tc.wantDates) {
					t.Fatalf("attempt %d: len(got) = %d, want %d", attempt, len(got), len(tc.wantDates))
				}
				for i, wantDate := range tc.wantDates {
					if gotDate := got[i].Date.Format(time.DateOnly); gotDate != wantDate {
						t.Fatalf("attempt %d: got[%d].Date = %s, want %s", attempt, i, gotDate, wantDate)
					}
				}
				if db.lastDailyUsageParams == nil || db.lastDailyUsageParams.Tz != tc.wantTZ {
					t.Fatalf("attempt %d: DailyUsage Tz = %+v, want %q", attempt, db.lastDailyUsageParams, tc.wantTZ)
				}
				if db.lastDailyWakeParams == nil || db.lastDailyWakeParams.Tz != tc.wantTZ {
					t.Fatalf("attempt %d: DailyWake Tz = %+v, want %q", attempt, db.lastDailyWakeParams, tc.wantTZ)
				}
			}
		})
	}

	invalidZones := []string{"Mars/Olympus", "invalid/tz", "../etc/passwd", "\x00", "Invalid/" + strings.Repeat("x", 160)}
	for _, tz := range invalidZones {
		t.Run("invalid/"+tz, func(t *testing.T) {
			for attempt := range 2 {
				db := &dashboardUsageFakeDB{}
				st := &dashboardBatchStore{dashboardBaseStore: dashboardBaseStore{db: db}}
				svc := NewUsageService(st, discard)

				_, err := svc.Daily(ctx, 2, tz, "", now)
				if !dashboardHasErrCode(err, errs.CodeInvalidArgument) {
					t.Fatalf("attempt %d: Daily(%q) err = %v, want CodeInvalidArgument", attempt, tz, err)
				}
				if db.queries.Load() != 0 {
					t.Fatalf("attempt %d: invalid tz must fail before DB queries, got %d", attempt, db.queries.Load())
				}
			}
		})
	}
}

func TestPlatformOverviewTimezoneParity(t *testing.T) {
	now := time.Date(2026, 10, 23, 2, 30, 0, 0, time.UTC)
	ctx := auth.WithIdentity(t.Context(), auth.Identity{UserID: "usr_root", IsSuperAdmin: true})

	for _, tc := range []struct {
		name      string
		tz        string
		wantDates []string
	}{
		{name: "empty_defaults_utc", tz: "", wantDates: []string{"2026-10-22", "2026-10-23"}},
		{name: "los_angeles_previous_day", tz: "America/Los_Angeles", wantDates: []string{"2026-10-21", "2026-10-22"}},
		{name: "shanghai_same_day", tz: "Asia/Shanghai", wantDates: []string{"2026-10-22", "2026-10-23"}},
	} {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			for attempt := range 2 {
				st := &overviewFakeStore{}
				svc := NewPlatformService(st, nil, DeploymentInfo{})
				got, err := svc.Overview(ctx, 2, tc.tz, now)
				if err != nil {
					t.Fatalf("attempt %d: Overview(%q): %v", attempt, tc.tz, err)
				}
				if len(got.Daily) != len(tc.wantDates) {
					t.Fatalf("attempt %d: len(Daily) = %d, want %d", attempt, len(got.Daily), len(tc.wantDates))
				}
				for i, wantDate := range tc.wantDates {
					if gotDate := got.Daily[i].Date.Format(time.DateOnly); gotDate != wantDate {
						t.Fatalf("attempt %d: Daily[%d].Date = %s, want %s", attempt, i, gotDate, wantDate)
					}
				}
			}
		})
	}

	for _, tz := range []string{"Mars/Olympus", "../etc/passwd", "\x00"} {
		t.Run("invalid/"+tz, func(t *testing.T) {
			for attempt := range 2 {
				st := &overviewFakeStore{}
				svc := NewPlatformService(st, nil, DeploymentInfo{})
				_, err := svc.Overview(ctx, 2, tz, now)
				if !dashboardHasErrCode(err, errs.CodeInvalidArgument) {
					t.Fatalf("attempt %d: Overview(%q) err = %v, want CodeInvalidArgument", attempt, tz, err)
				}
				if st.queuedQueries != 0 {
					t.Fatalf("attempt %d: invalid tz must not hit DB, got %d queries", attempt, st.queuedQueries)
				}
			}
		})
	}
}
