package handler

import (
	"bytes"
	"context"
	"fmt"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/service"
)

// UsageService 是用量查询。
type UsageService interface {
	Daily(ctx context.Context, days int, tz, projectID string, now time.Time) ([]service.DailyUsage, error)
	Report(ctx context.Context, in service.UsageReportInput, now time.Time) (*service.UsageReport, error)
	ExportCSV(ctx context.Context, in service.UsageReportInput, now time.Time) ([]byte, *service.UsageReport, error)
}

func usageReportInput(groupBy string, from, to *openapi_types.Date, tz, projectID *string, pageSize *int, pageToken *string) service.UsageReportInput {
	in := service.UsageReportInput{GroupBy: groupBy, TZ: deref(tz), ProjectID: deref(projectID), PageSize: deref(pageSize), PageToken: deref(pageToken)}
	if from != nil {
		in.From = from.Time
	}
	if to != nil {
		in.To = to.Time
	}
	return in
}

func usageMetricsDTO(m service.UsageMetrics) gen.UsageMetrics {
	return gen.UsageMetrics{
		InstanceRunningSeconds: m.InstanceRunningSeconds, VcpuSeconds: m.VCPUSeconds,
		MemoryGibSeconds: m.MemoryGiBSeconds, StorageGibHours: m.StorageGiBHours, WakeCount: m.WakeCount,
		SnapshotStorageGibHours: m.SnapshotStorageGiBHours, ImageBuildSeconds: m.ImageBuildSeconds, ImageStorageGibHours: m.ImageStorageGiBHours,
	}
}

// GetUsageReport 返回用量报表。
func (a *API) GetUsageReport(ctx context.Context, req gen.GetUsageReportRequestObject) (gen.GetUsageReportResponseObject, error) {
	p := req.Params
	pageSize := pagination.DefaultPageSize
	if p.PageSize != nil {
		pageSize = *p.PageSize
	}
	r, err := a.Usage.Report(ctx, usageReportInput(string(p.GroupBy), p.From, p.To, p.Tz, p.ProjectId, &pageSize, p.PageToken), a.Clock.Now())
	if err != nil {
		return nil, err
	}
	items := make([]gen.UsageReportRow, 0, len(r.Items))
	for _, row := range r.Items {
		items = append(items, gen.UsageReportRow{Key: row.Key, Label: row.Label, Metrics: usageMetricsDTO(row.Metrics)})
	}
	return gen.GetUsageReport200JSONResponse{
		GroupBy: gen.UsageReportGroupBy(r.GroupBy), From: openapi_types.Date{Time: r.From}, To: openapi_types.Date{Time: r.To},
		Tz: r.TZ, Items: items, Totals: usageMetricsDTO(r.Totals), NextPageToken: pageToken(&r.NextPageToken),
	}, nil
}

// ExportUsageReport 以 CSV 导出用量报表。
func (a *API) ExportUsageReport(ctx context.Context, req gen.ExportUsageReportRequestObject) (gen.ExportUsageReportResponseObject, error) {
	p := req.Params
	body, r, err := a.Usage.ExportCSV(ctx, usageReportInput(string(p.GroupBy), p.From, p.To, p.Tz, p.ProjectId, nil, nil), a.Clock.Now())
	if err != nil {
		return nil, err
	}
	name := fmt.Sprintf(`attachment; filename="usage-%s-%s-%s.csv"`, r.GroupBy, r.From.Format(time.DateOnly), r.To.Format(time.DateOnly))
	return gen.ExportUsageReport200TextcsvResponse{
		Body: bytes.NewReader(body), ContentLength: int64(len(body)),
		Headers: gen.ExportUsageReport200ResponseHeaders{ContentDisposition: &name},
	}, nil
}

// GetDailyUsage 返回当前租户的每日用量。
func (a *API) GetDailyUsage(ctx context.Context, req gen.GetDailyUsageRequestObject) (gen.GetDailyUsageResponseObject, error) {
	p := req.Params
	days, err := a.Usage.Daily(ctx, deref(p.Days), deref(p.Tz), deref(p.ProjectId), a.Clock.Now())
	if err != nil {
		return nil, err
	}
	return gen.GetDailyUsage200JSONResponse{Items: dailyUsageSliceDTO(days)}, nil
}

func dailyUsageSliceDTO(days []service.DailyUsage) []gen.DailyUsage {
	out := make([]gen.DailyUsage, 0, len(days))
	for _, d := range days {
		wfc := d.WakeFailedCount
		out = append(out, gen.DailyUsage{
			Date:                   openapi_types.Date{Time: d.Date},
			InstanceRunningSeconds: d.InstanceRunningSeconds,
			VcpuSeconds:            d.VCPUSeconds,
			MemoryGibSeconds:       d.MemoryGiBSeconds,
			StorageGibHours:        d.StorageGiBHours,
			WakeCount:              d.WakeCount,
			WakeDurationMs:         d.WakeDurationMS,
			WakeDurationCount:      d.WakeDurationCount,
			WakeFailedCount:        &wfc,
		})
	}
	return out
}
