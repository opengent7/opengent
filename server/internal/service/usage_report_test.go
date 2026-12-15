package service

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func TestCSVSafe(t *testing.T) {
	for in, want := range map[string]string{
		"p1": "p1", "": "", "=HYPERLINK(1)": "'=HYPERLINK(1)", "+1": "'+1", "-2": "'-2", "@SUM(A1)": "'@SUM(A1)",
		"\tx": "'\tx", "a=b": "a=b",
	} {
		if got := csvSafe(in); got != want {
			t.Errorf("csvSafe(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPaginateUsageRows(t *testing.T) {
	rows := []UsageReportRow{
		{Key: "a", Metrics: UsageMetrics{InstanceRunningSeconds: 30}},
		{Key: "b", Metrics: UsageMetrics{InstanceRunningSeconds: 20.5}},
		{Key: "c", Metrics: UsageMetrics{InstanceRunningSeconds: 20.5}},
		{Key: "d", Metrics: UsageMetrics{InstanceRunningSeconds: 1}},
	}
	var got []string
	token := ""
	for pages := 0; ; pages++ {
		if pages > 3 {
			t.Fatal("pagination did not terminate")
		}
		page, next, err := paginateUsageRows(rows, 3, token)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range page {
			got = append(got, r.Key)
		}
		if next == "" {
			break
		}
		token = next
	}
	if strings.Join(got, ",") != "a,b,c,d" {
		t.Fatalf("pages = %v", got)
	}
	if _, _, err := paginateUsageRows(rows, 3, "not-base64!"); err == nil {
		t.Fatal("expected invalid page_token error")
	}
	missingID := base64.RawURLEncoding.EncodeToString([]byte(`{"c":"10"}`))
	if _, _, err := paginateUsageRows(rows, 3, missingID); err == nil {
		t.Fatal("expected missing cursor id to fail")
	}
}

func TestPaginateLLMRowsAllowsEmptyGroupKey(t *testing.T) {
	rows := []LLMUsageReportRow{
		{Key: "", Metrics: LLMUsageMetrics{RequestCount: 5}},
		{Key: "m1", Metrics: LLMUsageMetrics{RequestCount: 5}},
		{Key: "m2", Metrics: LLMUsageMetrics{RequestCount: 2}},
	}
	var got []string
	token := ""
	for pages := 0; ; pages++ {
		if pages > 4 {
			t.Fatal("pagination did not terminate")
		}
		page, next, err := paginateLLMRows(rows, LLMGroupProvider, 1, token)
		if err != nil {
			t.Fatalf("page %d (token=%q): %v", pages, token, err)
		}
		if len(page) != 1 {
			t.Fatalf("page %d size = %d", pages, len(page))
		}
		got = append(got, page[0].Key)
		if next == "" {
			break
		}
		token = next
	}
	if strings.Join(got, "|") != "|m1|m2" {
		t.Fatalf("pages = %q, want |m1|m2", strings.Join(got, "|"))
	}
}

func TestAlignedUTCHourBoundsFractionalTimezones(t *testing.T) {
	now := time.Date(2026, time.October, 25, 12, 0, 0, 0, time.UTC)
	day := time.Date(2026, time.October, 20, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		tz        string
		wantSince string
		wantUntil string
		wantCount int
	}{
		{"UTC", "2026-10-20T00:00:00Z", "2026-10-21T00:00:00Z", 24},
		{"Asia/Kolkata", "2026-10-19T19:00:00Z", "2026-10-20T19:00:00Z", 24},
		{"Asia/Kathmandu", "2026-10-19T19:00:00Z", "2026-10-20T19:00:00Z", 24},
	} {
		t.Run(tc.tz, func(t *testing.T) {
			win, err := newReportWindow(day, day, tc.tz, now)
			if err != nil {
				t.Fatal(err)
			}
			sinceH, untilH := alignedUTCHourBounds(win.Since, win.Until, now)
			if sinceH.Format(time.RFC3339) != tc.wantSince || untilH.Format(time.RFC3339) != tc.wantUntil {
				t.Fatalf("bounds = [%s, %s), want [%s, %s)",
					sinceH.Format(time.RFC3339), untilH.Format(time.RFC3339), tc.wantSince, tc.wantUntil)
			}
			count := 0
			for h := sinceH; h.Before(untilH); h = h.Add(time.Hour) {
				if h.Before(win.Since) || !h.Before(win.Until) {
					t.Fatalf("hour %s outside SQL window [%s, %s)", h, win.Since, win.Until)
				}
				count++
			}
			if count != tc.wantCount {
				t.Fatalf("count = %d, want %d", count, tc.wantCount)
			}
		})
	}
}

func TestPaginateLLMRows(t *testing.T) {
	byCount := []LLMUsageReportRow{
		{Key: "m1", Metrics: LLMUsageMetrics{RequestCount: 9}},
		{Key: "m2", Metrics: LLMUsageMetrics{RequestCount: 4}},
		{Key: "m3", Metrics: LLMUsageMetrics{RequestCount: 4}},
	}
	days := []LLMUsageReportRow{
		{Key: "2026-10-01", Metrics: LLMUsageMetrics{RequestCount: 1}},
		{Key: "2026-10-02", Metrics: LLMUsageMetrics{RequestCount: 7}},
		{Key: "2026-10-03"},
	}
	for _, tc := range []struct {
		name, groupBy string
		rows          []LLMUsageReportRow
		want          string
	}{
		{"model", LLMGroupModel, byCount, "m1,m2,m3"},
		{"day", LLMGroupDay, days, "2026-10-01,2026-10-02,2026-10-03"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			token := ""
			for pages := 0; ; pages++ {
				if pages > 3 {
					t.Fatal("pagination did not terminate")
				}
				page, next, err := paginateLLMRows(tc.rows, tc.groupBy, 1, token)
				if err != nil {
					t.Fatal(err)
				}
				if len(page) != 1 {
					t.Fatalf("page size = %d", len(page))
				}
				got = append(got, page[0].Key)
				if next == "" {
					break
				}
				token = next
			}
			if strings.Join(got, ",") != tc.want {
				t.Fatalf("pages = %v, want %s", got, tc.want)
			}
		})
	}
}

func TestUsageMetricsAdd(t *testing.T) {
	var m UsageMetrics
	for _, r := range []struct {
		metric string
		v      float64
	}{
		{"instance_running_seconds", 10},
		{"image_build_seconds", 120},
		{"image_build_seconds", 30},
		{"image_storage_gib_hours", 2.5},
		{"image_build_vcpu_seconds", 999},
		{"snapshot_storage_gib_hours", 1},
	} {
		m.add(r.metric, r.v)
	}
	if m.InstanceRunningSeconds != 10 || m.ImageBuildSeconds != 150 || m.ImageStorageGiBHours != 2.5 || m.SnapshotStorageGiBHours != 1 {
		t.Fatalf("metrics: %+v", m)
	}
}
