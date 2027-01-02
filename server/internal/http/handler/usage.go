package handler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/service"
)

type exportCSVStreamResponse struct {
	disposition string
	stream      func(io.Writer) error
}

func (r exportCSVStreamResponse) writeCSV(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", r.disposition)
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	return r.stream(httpResponseFlushWriter{
		Writer: w,
		flush: func() error {
			err := rc.Flush()
			if errors.Is(err, http.ErrNotSupported) {
				return nil
			}
			return err
		},
	})
}

func (r exportCSVStreamResponse) VisitExportUsageReportResponse(w http.ResponseWriter) error {
	return r.writeCSV(w)
}

func (r exportCSVStreamResponse) VisitExportLlmUsageReportResponse(w http.ResponseWriter) error {
	return r.writeCSV(w)
}

func usageReportInput(groupBy string, from, to *openapi_types.Date, tz, projectID *string, pageSize *int, pageToken *string) service.UsageReportInput {
	return service.UsageReportInput{
		GroupBy: groupBy, From: optDateVal(from), To: optDateVal(to),
		TZ: deref(tz), ProjectID: deref(projectID), PageSize: deref(pageSize), PageToken: deref(pageToken),
	}
}

func usageMetricsDTO(m service.UsageMetrics) gen.UsageMetrics {
	return gen.UsageMetrics{
		InstanceRunningSeconds: m.InstanceRunningSeconds, VcpuSeconds: m.VCPUSeconds,
		MemoryGibSeconds: m.MemoryGiBSeconds, StorageGibHours: m.StorageGiBHours, WakeCount: m.WakeCount,
		SnapshotStorageGibHours: m.SnapshotStorageGiBHours, ImageBuildSeconds: m.ImageBuildSeconds, ImageStorageGibHours: m.ImageStorageGiBHours,
	}
}

func (a *API) GetUsageReport(ctx context.Context, req gen.GetUsageReportRequestObject) (gen.GetUsageReportResponseObject, error) {
	p := req.Params
	pageSize, token := pageParams(p.PageSize, p.PageToken)
	if pageSize == 0 {
		pageSize = pagination.DefaultPageSize
	}
	r, err := a.Usage.Report(ctx, usageReportInput(string(p.GroupBy), p.From, p.To, p.Tz, p.ProjectId, &pageSize, optStr(token)), a.Clock.Now())
	if err != nil {
		return nil, err
	}
	return gen.GetUsageReport200JSONResponse{
		GroupBy: gen.UsageReportGroupBy(r.GroupBy), From: openapi_types.Date{Time: r.From}, To: openapi_types.Date{Time: r.To},
		Tz: r.TZ, Totals: usageMetricsDTO(r.Totals), NextPageToken: optStr(r.NextPageToken),
		Items: mapSlice(r.Items, func(row service.UsageReportRow) gen.UsageReportRow {
			return gen.UsageReportRow{Key: row.Key, Label: row.Label, Metrics: usageMetricsDTO(row.Metrics)}
		}),
	}, nil
}

func (a *API) ExportUsageReport(ctx context.Context, req gen.ExportUsageReportRequestObject) (gen.ExportUsageReportResponseObject, error) {
	reqCtx := requestContext(ctx)
	p := req.Params
	prep, err := a.Usage.PrepareExportCSV(reqCtx, usageReportInput(string(p.GroupBy), p.From, p.To, p.Tz, p.ProjectId, nil, nil), a.now())
	if err != nil {
		return nil, err
	}
	name := fmt.Sprintf(`attachment; filename="usage-%s-%s-%s.csv"`, prep.GroupBy, prep.From.Format(time.DateOnly), prep.To.Format(time.DateOnly))
	return exportCSVStreamResponse{
		disposition: name,
		stream: func(w io.Writer) error {
			return a.Usage.WritePreparedExportCSV(reqCtx, prep, w)
		},
	}, nil
}

func (a *API) GetDailyUsage(ctx context.Context, req gen.GetDailyUsageRequestObject) (gen.GetDailyUsageResponseObject, error) {
	p := req.Params
	days, err := a.Usage.Daily(ctx, deref(p.Days), deref(p.Tz), deref(p.ProjectId), a.Clock.Now())
	if err != nil {
		return nil, err
	}
	return gen.GetDailyUsage200JSONResponse{Items: dailyUsageSliceDTO(days)}, nil
}

func dailyUsageSliceDTO(days []service.DailyUsage) []gen.DailyUsage {
	return mapSlice(days, func(d service.DailyUsage) gen.DailyUsage {
		return gen.DailyUsage{
			Date: openapi_types.Date{Time: d.Date}, InstanceRunningSeconds: d.InstanceRunningSeconds,
			VcpuSeconds: d.VCPUSeconds, MemoryGibSeconds: d.MemoryGiBSeconds, StorageGibHours: d.StorageGiBHours,
			WakeCount: d.WakeCount, WakeDurationMs: d.WakeDurationMS, WakeDurationCount: d.WakeDurationCount,
			WakeFailedCount: ptr(d.WakeFailedCount),
		}
	})
}
