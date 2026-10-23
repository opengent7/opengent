package service

import (
	"strings"
	"testing"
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

// TestUsageMetricsAdd：报表合计包含自定义镜像的构建耗时与镜像存储（第 82 项），未知指标忽略。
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
