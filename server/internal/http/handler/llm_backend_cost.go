package handler

import (
	"context"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// SyncModelGatewayProviderBackendCosts 同步连接的后端实际费用（第 202 项，租户管理员，租户策略 record_backend_cost 开启时）。
func (a *API) SyncModelGatewayProviderBackendCosts(ctx context.Context, req gen.SyncModelGatewayProviderBackendCostsRequestObject) (gen.SyncModelGatewayProviderBackendCostsResponseObject, error) {
	var from, to *time.Time
	if req.Body != nil {
		if req.Body.From != nil {
			from = &req.Body.From.Time
		}
		if req.Body.To != nil {
			to = &req.Body.To.Time
		}
	}
	res, err := a.ModelGateway.SyncBackendCosts(ctx, req.Provider, from, to)
	if err != nil {
		return nil, err
	}
	return gen.SyncModelGatewayProviderBackendCosts200JSONResponse(backendCostSyncDTO(res)), nil
}

func backendCostSyncDTO(res *service.BackendCostSync) gen.ModelGatewayBackendCostSync {
	fromDay, _ := time.Parse(time.DateOnly, res.From)
	toDay, _ := time.Parse(time.DateOnly, res.To)
	out := gen.ModelGatewayBackendCostSync{
		Ok: res.Result.OK, ErrorClass: managementErrorClass(res.Result.ErrorClass), CheckedAt: res.Result.CheckedAt.UTC(),
		From: openapi_types.Date{Time: fromDay}, To: openapi_types.Date{Time: toDay},
		BackendRecords: res.BackendRecords, Recorded: res.Recorded, Unmatched: res.Unmatched, BackendTruncated: res.BackendTruncated,
	}
	if res.Unit != "" {
		out.Unit = enumPtr(gen.ModelGatewayBackendCostSyncUnit(res.Unit))
	}
	return out
}

// ListLlmUsageBackendCosts 列出记录的后端实际费用（第 202 项，只有租户管理员）。
func (a *API) ListLlmUsageBackendCosts(ctx context.Context, req gen.ListLlmUsageBackendCostsRequestObject) (gen.ListLlmUsageBackendCostsResponseObject, error) {
	p := req.Params
	var from, to *time.Time
	if p.From != nil {
		from = &p.From.Time
	}
	if p.To != nil {
		to = &p.To.Time
	}
	list, err := a.ModelGateway.ListBackendCosts(ctx, from, to, deref(p.ProviderId), deref(p.PageSize), deref(p.PageToken))
	if err != nil {
		return nil, err
	}
	fromDay, _ := time.Parse(time.DateOnly, list.From)
	toDay, _ := time.Parse(time.DateOnly, list.To)
	out := gen.LlmBackendCostList{
		From: openapi_types.Date{Time: fromDay}, To: openapi_types.Date{Time: toDay}, NextPageToken: optStr(list.NextPageToken),
		Totals: make([]gen.LlmBackendCostTotal, 0, len(list.Totals)), Items: make([]gen.LlmBackendCost, 0, len(list.Items)),
	}
	for _, t := range list.Totals {
		out.Totals = append(out.Totals, gen.LlmBackendCostTotal{
			ProviderId: t.ProviderID, ProviderName: t.ProviderName, Unit: gen.LlmBackendCostTotalUnit(t.Unit), RecordCount: t.RecordCount,
			ActualCost: optStr(t.Actual), StandardCost: optStr(t.Standard), ActualUsd: optStr(t.ActualUSD),
			ReversedEstimateUsd: optStr(t.ReversedEstimateUSD),
		})
	}
	for _, i := range list.Items {
		out.Items = append(out.Items, gen.LlmBackendCost{
			ProviderId: i.ProviderID, ProviderName: i.ProviderName, RequestId: i.RequestID, AttemptId: i.AttemptID,
			BackendRequestId: i.BackendRequestID, StartedAt: i.StartedAt, SyncedAt: i.SyncedAt, Unit: gen.LlmBackendCostUnit(i.Unit),
			Currency: optStr(i.Currency), ActualCost: optStr(i.Actual), StandardCost: optStr(i.Standard), ActualUsd: optStr(i.ActualUSD),
			QuotaPerUnit: optStr(i.QuotaPerUnit), EstimateReversed: i.ReversedEstimateUSD != "", ReversedEstimateUsd: optStr(i.ReversedEstimateUSD),
		})
	}
	return gen.ListLlmUsageBackendCosts200JSONResponse(out), nil
}
