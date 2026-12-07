package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) GetSystemStatus(ctx context.Context, _ gen.GetSystemStatusRequestObject) (gen.GetSystemStatusResponseObject, error) {
	if a.SystemStatus == nil {
		return nil, errs.New(errs.CodeUnavailable, "system status unavailable")
	}
	out, err := a.SystemStatus.Get(ctx, a.now())
	if err != nil {
		return nil, err
	}
	return gen.GetSystemStatus200JSONResponse(systemStatusDTO(out)), nil
}

func systemStatusDTO(out *service.SystemStatusView) gen.SystemStatus {
	return gen.SystemStatus{
		Status: gen.SystemComponentStatus(out.Status), CheckedAt: out.CheckedAt,
		Items: mapSlice(out.Items, func(it service.SystemStatusItemView) gen.SystemStatusItem {
			return gen.SystemStatusItem{
				Key: gen.SystemStatusItemKey(it.Key), Status: gen.SystemComponentStatus(it.Status),
				ReadyCount: it.ReadyCount, TotalCount: it.TotalCount,
			}
		}),
	}
}
