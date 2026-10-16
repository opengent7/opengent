package handler

import (
	"context"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// UsageService 是用量查询。
type UsageService interface {
	Daily(ctx context.Context, days int, tz, projectID string, now time.Time) ([]service.DailyUsage, error)
}

// GetDailyUsage 返回当前租户的每日用量。
func (a *API) GetDailyUsage(ctx context.Context, req gen.GetDailyUsageRequestObject) (gen.GetDailyUsageResponseObject, error) {
	p := req.Params
	days, err := a.Usage.Daily(ctx, deref(p.Days), deref(p.Tz), deref(p.ProjectId), a.Clock.Now())
	if err != nil {
		return nil, err
	}
	resp := gen.GetDailyUsage200JSONResponse{Items: make([]gen.DailyUsage, 0, len(days))}
	for _, d := range days {
		resp.Items = append(resp.Items, gen.DailyUsage{
			Date:                   openapi_types.Date{Time: d.Date},
			InstanceRunningSeconds: d.InstanceRunningSeconds,
			VcpuSeconds:            d.VCPUSeconds,
			MemoryGibSeconds:       d.MemoryGiBSeconds,
			StorageGibHours:        d.StorageGiBHours,
			WakeCount:              d.WakeCount, WakeDurationMs: d.WakeDurationMS, WakeDurationCount: d.WakeDurationCount,
		})
	}
	return resp, nil
}
