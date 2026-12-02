package handler

import (
	"context"
	"time"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

// SystemStatusService 是系统状态接口依赖的用例（*service.SystemStatusService 满足）。
type SystemStatusService interface {
	Get(ctx context.Context, now time.Time) (*service.SystemStatusView, error)
}

// GetSystemStatus 返回租户概览的系统状态。
func (a *API) GetSystemStatus(ctx context.Context, _ gen.GetSystemStatusRequestObject) (gen.GetSystemStatusResponseObject, error) {
	if a.SystemStatus == nil {
		return nil, errs.New(errs.CodeUnavailable, "system status unavailable")
	}
	now := time.Now().UTC()
	if a.Clock != nil {
		now = a.Clock.Now()
	}
	out, err := a.SystemStatus.Get(ctx, now)
	if err != nil {
		return nil, err
	}
	return gen.GetSystemStatus200JSONResponse(systemStatusDTO(out)), nil
}

func systemStatusDTO(out *service.SystemStatusView) gen.SystemStatus {
	items := make([]gen.SystemStatusItem, 0, len(out.Items))
	for _, it := range out.Items {
		items = append(items, gen.SystemStatusItem{
			Key:        gen.SystemStatusItemKey(it.Key),
			Status:     gen.SystemComponentStatus(it.Status),
			ReadyCount: it.ReadyCount,
			TotalCount: it.TotalCount,
		})
	}
	return gen.SystemStatus{
		Status:    gen.SystemComponentStatus(out.Status),
		Items:     items,
		CheckedAt: out.CheckedAt,
	}
}
