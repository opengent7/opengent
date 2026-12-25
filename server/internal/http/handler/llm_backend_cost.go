package handler

import (
	"context"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) SyncModelGatewayProviderBackendCosts(ctx context.Context, req gen.SyncModelGatewayProviderBackendCostsRequestObject) (gen.SyncModelGatewayProviderBackendCostsResponseObject, error) {
	var from, to *time.Time
	if req.Body != nil {
		from, to = optDate(req.Body.From), optDate(req.Body.To)
	}
	res, err := a.ModelGateway.SyncBackendCosts(requestContext(ctx), req.Provider, from, to)
	if err != nil {
		return nil, err
	}
	return gen.SyncModelGatewayProviderBackendCosts200JSONResponse(backendCostSyncDTO(res)), nil
}

func backendCostSyncDTO(res *service.BackendCostSync) gen.ModelGatewayBackendCostSync {
	fromDay, _ := time.Parse(time.DateOnly, res.From)
	toDay, _ := time.Parse(time.DateOnly, res.To)
	return gen.ModelGatewayBackendCostSync{
		Ok: res.Result.OK, ErrorClass: managementErrorClass(res.Result.ErrorClass), CheckedAt: res.Result.CheckedAt.UTC(),
		From: openapi_types.Date{Time: fromDay}, To: openapi_types.Date{Time: toDay},
		BackendRecords: res.BackendRecords, Recorded: res.Recorded, Unmatched: res.Unmatched, BackendTruncated: res.BackendTruncated,
		Unit: optEnum[gen.ModelGatewayBackendCostSyncUnit](res.Unit),
	}
}

func (a *API) ListLlmUsageBackendCosts(ctx context.Context, req gen.ListLlmUsageBackendCostsRequestObject) (gen.ListLlmUsageBackendCostsResponseObject, error) {
	p := req.Params
	size, token := pageParams(p.PageSize, p.PageToken)
	list, err := a.ModelGateway.ListBackendCosts(ctx, optDate(p.From), optDate(p.To), deref(p.ProviderId), size, token)
	if err != nil {
		return nil, err
	}
	fromDay, _ := time.Parse(time.DateOnly, list.From)
	toDay, _ := time.Parse(time.DateOnly, list.To)
	return gen.ListLlmUsageBackendCosts200JSONResponse{
		From: openapi_types.Date{Time: fromDay}, To: openapi_types.Date{Time: toDay}, NextPageToken: optStr(list.NextPageToken),
		Totals: mapSlice(list.Totals, func(t service.BackendCostTotal) gen.LlmBackendCostTotal {
			return gen.LlmBackendCostTotal{
				ProviderId: t.ProviderID, ProviderName: t.ProviderName, Unit: gen.LlmBackendCostTotalUnit(t.Unit), RecordCount: t.RecordCount,
				ActualCost: optStr(t.Actual), StandardCost: optStr(t.Standard), ActualUsd: optStr(t.ActualUSD),
				ReversedEstimateUsd: optStr(t.ReversedEstimateUSD),
			}
		}),
		Items: mapSlice(list.Items, func(i service.BackendCostItem) gen.LlmBackendCost {
			return gen.LlmBackendCost{
				ProviderId: i.ProviderID, ProviderName: i.ProviderName, RequestId: i.RequestID, AttemptId: i.AttemptID,
				BackendRequestId: i.BackendRequestID, StartedAt: i.StartedAt, SyncedAt: i.SyncedAt, Unit: gen.LlmBackendCostUnit(i.Unit),
				Currency: optStr(i.Currency), ActualCost: optStr(i.Actual), StandardCost: optStr(i.Standard), ActualUsd: optStr(i.ActualUSD),
				QuotaPerUnit: optStr(i.QuotaPerUnit), EstimateReversed: i.ReversedEstimateUSD != "", ReversedEstimateUsd: optStr(i.ReversedEstimateUSD),
			}
		}),
	}, nil
}
