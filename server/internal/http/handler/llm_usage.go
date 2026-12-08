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

func llmUsageInput(groupBy string, from, to *openapi_types.Date, tz, projectID *string, pageSize *int, pageToken *string) service.LLMUsageReportInput {
	return service.LLMUsageReportInput{
		GroupBy: groupBy, From: optDateVal(from), To: optDateVal(to),
		TZ: deref(tz), ProjectID: deref(projectID), PageSize: deref(pageSize), PageToken: deref(pageToken),
	}
}

func llmMetricsDTO(m service.LLMUsageMetrics) gen.LlmUsageMetrics {
	return gen.LlmUsageMetrics{
		RequestCount: m.RequestCount, FailedCount: m.FailedCount, DeniedCount: m.DeniedCount, AbortedCount: m.AbortedCount,
		AttemptCount: m.AttemptCount, UsageReportedCount: m.UsageReportedCount, InputTokens: m.InputTokens, OutputTokens: m.OutputTokens,
		CacheReadTokens: m.CacheReadTokens, CacheWriteTokens: m.CacheWriteTokens, WebSearchRequests: optPos(m.WebSearchRequests), AvgLatencyMs: m.AvgLatencyMS(),
	}
}

func llmCostDTO(c *service.LLMCosts) *gen.LlmUsageCost {
	if c == nil {
		return nil
	}
	return &gen.LlmUsageCost{
		Estimated: mapSlice(c.Estimated, func(e service.LLMCostTotal) gen.LlmCostTotal {
			return gen.LlmCostTotal{Currency: gen.LlmCostTotalCurrency(e.Currency), Amount: e.Amount, RequestCount: e.RequestCount}
		}),
		UnpricedRequestCount: c.UnpricedRequestCount,
	}
}

func llmOverviewDTO(r *service.LLMUsageReport) gen.LlmUsageOverview {
	out := gen.LlmUsageOverview{
		From: openapi_types.Date{Time: r.From}, To: openapi_types.Date{Time: r.To}, Tz: r.TZ, CostVisible: r.CostVisible,
		Totals: llmMetricsDTO(r.Totals), TotalCost: llmCostDTO(r.TotalCost), Daily: make([]gen.LlmUsageDay, 0, len(r.Items)),
	}
	for _, row := range r.Items {
		if day, err := time.Parse(time.DateOnly, row.Key); err == nil {
			out.Daily = append(out.Daily, gen.LlmUsageDay{Date: openapi_types.Date{Time: day}, Metrics: llmMetricsDTO(row.Metrics), Cost: llmCostDTO(row.Cost)})
		}
	}
	return out
}

func (a *API) GetLlmUsageOverview(ctx context.Context, req gen.GetLlmUsageOverviewRequestObject) (gen.GetLlmUsageOverviewResponseObject, error) {
	p := req.Params
	r, err := a.LLMUsage.Report(ctx, llmUsageInput(service.LLMGroupDay, p.From, p.To, p.Tz, p.ProjectId, nil, nil), a.Clock.Now())
	if err != nil {
		return nil, err
	}
	return gen.GetLlmUsageOverview200JSONResponse(llmOverviewDTO(r)), nil
}

func (a *API) GetMyLlmUsage(ctx context.Context, req gen.GetMyLlmUsageRequestObject) (gen.GetMyLlmUsageResponseObject, error) {
	p := req.Params
	r, err := a.LLMUsage.MyUsage(ctx, llmUsageInput(service.LLMGroupDay, p.From, p.To, p.Tz, p.ProjectId, nil, nil), a.Clock.Now())
	if err != nil {
		return nil, err
	}
	return gen.GetMyLlmUsage200JSONResponse(llmOverviewDTO(r)), nil
}

func (a *API) GetLlmUsageReport(ctx context.Context, req gen.GetLlmUsageReportRequestObject) (gen.GetLlmUsageReportResponseObject, error) {
	p := req.Params
	pageSize := pagination.DefaultPageSize
	if p.PageSize != nil {
		pageSize = *p.PageSize
	}
	r, err := a.LLMUsage.Report(ctx, llmUsageInput(string(p.GroupBy), p.From, p.To, p.Tz, p.ProjectId, &pageSize, p.PageToken), a.Clock.Now())
	if err != nil {
		return nil, err
	}
	return gen.GetLlmUsageReport200JSONResponse{
		GroupBy: gen.LlmUsageReportGroupBy(r.GroupBy), From: openapi_types.Date{Time: r.From}, To: openapi_types.Date{Time: r.To},
		Tz: r.TZ, CostVisible: r.CostVisible, Totals: llmMetricsDTO(r.Totals), TotalCost: llmCostDTO(r.TotalCost), NextPageToken: optStr(r.NextPageToken),
		Items: mapSlice(r.Items, func(row service.LLMUsageReportRow) gen.LlmUsageReportRow {
			return gen.LlmUsageReportRow{
				Key: row.Key, Label: row.Label, RequestedModel: optStr(row.RequestedModel), ServedModel: optStr(row.ServedModel),
				Metrics: llmMetricsDTO(row.Metrics), Cost: llmCostDTO(row.Cost),
			}
		}),
	}, nil
}

func (a *API) ExportLlmUsageReport(ctx context.Context, req gen.ExportLlmUsageReportRequestObject) (gen.ExportLlmUsageReportResponseObject, error) {
	p := req.Params
	body, r, err := a.LLMUsage.ExportCSV(ctx, llmUsageInput(string(p.GroupBy), p.From, p.To, p.Tz, p.ProjectId, nil, nil), a.Clock.Now())
	if err != nil {
		return nil, err
	}
	name := fmt.Sprintf(`attachment; filename="llm-usage-%s-%s-%s.csv"`, r.GroupBy, r.From.Format(time.DateOnly), r.To.Format(time.DateOnly))
	return gen.ExportLlmUsageReport200TextcsvResponse{
		Body: bytes.NewReader(body), ContentLength: int64(len(body)),
		Headers: gen.ExportLlmUsageReport200ResponseHeaders{ContentDisposition: &name},
	}, nil
}

func llmRequestsInput(from, to *openapi_types.Date, tz, projectID, userID, model *string, status string, pageSize *int, pageToken *string) service.LLMUsageRequestsInput {
	return service.LLMUsageRequestsInput{
		From: optDateVal(from), To: optDateVal(to), TZ: deref(tz), ProjectID: deref(projectID), UserID: deref(userID),
		Model: deref(model), Status: status, PageSize: deref(pageSize), PageToken: deref(pageToken),
	}
}

func llmRequestsDTO(r *service.LLMUsageRequests) gen.LlmUsageRequestList {
	return gen.LlmUsageRequestList{
		From: openapi_types.Date{Time: r.From}, To: openapi_types.Date{Time: r.To}, Tz: r.TZ, NextPageToken: optStr(r.NextPageToken),
		Items: mapSlice(r.Items, func(it service.LLMUsageRequest) gen.LlmUsageRequest {
			row := gen.LlmUsageRequest{
				RequestId: it.RequestID, OccurredAt: it.OccurredAt, ProjectId: it.ProjectID, ProjectLabel: it.ProjectLabel,
				UserId: it.UserID, MemberLabel: it.MemberLabel, ProtocolPath: gen.LlmUsageRequestProtocolPath(it.ProtocolPath),
				RequestedModel: optStr(it.RequestedModel), ServedModel: optStr(it.ServedModel),
				InputTokens: it.InputTokens, OutputTokens: it.OutputTokens, CacheReadTokens: it.CacheReadTokens,
				WebSearchRequests: it.WebSearchRequests, UsageStatus: gen.LlmUsageRequestUsageStatus(it.UsageStatus),
				CostUsd: optStr(it.CostUSD), TokensPerSecond: it.TokensPerSecond, FirstByteMs: it.FirstByteMS, LatencyMs: it.LatencyMS,
				Status: gen.LlmUsageRequestStatus(it.Status), ErrorClass: gen.LlmUsageRequestErrorClass(it.ErrorClass),
				StatusCode: it.StatusCode, App: optEnum[gen.LlmUsageRequestApp](it.App),
				ClientProtocol: optEnum[gen.LlmUsageRequestClientProtocol](it.ClientProtocol), AttemptCount: optPos(it.AttemptCount),
			}
			if f := it.Failover; f != nil {
				row.FailoverUsage = &gen.LlmFailoverUsage{
					AttemptCount: f.AttemptCount, UsageReportedCount: f.UsageReportedCount, InputTokens: f.InputTokens,
					OutputTokens: f.OutputTokens, CacheReadTokens: f.CacheReadTokens, CacheWriteTokens: f.CacheWriteTokens,
					WebSearchRequests: f.WebSearchRequests, CostUsd: optStr(f.CostUSD),
				}
			}
			return row
		}),
	}
}

func (a *API) ListLlmUsageRequestAttempts(ctx context.Context, req gen.ListLlmUsageRequestAttemptsRequestObject) (gen.ListLlmUsageRequestAttemptsResponseObject, error) {
	res, err := a.LLMUsage.ListRequestAttempts(ctx, req.RequestId)
	if err != nil {
		return nil, err
	}
	return gen.ListLlmUsageRequestAttempts200JSONResponse{
		RequestId: res.RequestID,
		Items: mapSlice(res.Items, func(it service.LLMRequestAttemptView) gen.LlmRequestAttempt {
			return gen.LlmRequestAttempt{
				AttemptId:          it.AttemptID,
				AttemptNo:          it.AttemptNo,
				RouteGroupId:       it.RouteGroupID,
				RouteGroupName:     optStr(it.RouteGroupName),
				RevisionId:         it.RevisionID,
				ProviderId:         it.ProviderID,
				ProviderName:       optStr(it.ProviderName),
				AccountId:          optStr(it.AccountID),
				AccountLabel:       optStr(it.AccountLabel),
				RequestedModel:     it.RequestedModel,
				Status:             it.Status,
				ErrorClass:         optStr(it.ErrorClass),
				StatusCode:         it.StatusCode,
				Wrote:              it.Wrote,
				FirstByteMs:        it.FirstByteMS,
				LatencyMs:          it.LatencyMS,
				StartedAt:          it.StartedAt.UTC(),
				FinishedAt:         it.FinishedAt,
				BackendTraceId:     optStr(it.BackendTraceID),
				Continuation:       it.Continuation,
				MatchedPolicyIds:   nonNil(it.MatchedPolicyIDs),
				ContentRouteSource: optEnum[gen.LlmRequestAttemptContentRouteSource](it.ContentRouteSource),
			}
		}),
	}, nil
}

func (a *API) ListLlmUsageRequests(ctx context.Context, req gen.ListLlmUsageRequestsRequestObject) (gen.ListLlmUsageRequestsResponseObject, error) {
	p := req.Params
	r, err := a.LLMUsage.ListRequests(ctx, llmRequestsInput(p.From, p.To, p.Tz, p.ProjectId, p.UserId, p.Model, enumStr(p.Status), p.PageSize, p.PageToken), a.Clock.Now())
	if err != nil {
		return nil, err
	}
	return gen.ListLlmUsageRequests200JSONResponse(llmRequestsDTO(r)), nil
}

func (a *API) ListMyLlmUsageRequests(ctx context.Context, req gen.ListMyLlmUsageRequestsRequestObject) (gen.ListMyLlmUsageRequestsResponseObject, error) {
	p := req.Params
	r, err := a.LLMUsage.MyRequests(ctx, llmRequestsInput(p.From, p.To, p.Tz, p.ProjectId, nil, p.Model, enumStr(p.Status), p.PageSize, p.PageToken), a.Clock.Now())
	if err != nil {
		return nil, err
	}
	return gen.ListMyLlmUsageRequests200JSONResponse(llmRequestsDTO(r)), nil
}
