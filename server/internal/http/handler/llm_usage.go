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

// LLMUsageService 是 LLM 用量查询（M6 L 阶段 3）。
type LLMUsageService interface {
	Report(ctx context.Context, in service.LLMUsageReportInput, now time.Time) (*service.LLMUsageReport, error)
	MyUsage(ctx context.Context, in service.LLMUsageReportInput, now time.Time) (*service.LLMUsageReport, error)
	ExportCSV(ctx context.Context, in service.LLMUsageReportInput, now time.Time) ([]byte, *service.LLMUsageReport, error)
	ListRequests(ctx context.Context, in service.LLMUsageRequestsInput, now time.Time) (*service.LLMUsageRequests, error)
	MyRequests(ctx context.Context, in service.LLMUsageRequestsInput, now time.Time) (*service.LLMUsageRequests, error)
}

func llmUsageInput(groupBy string, from, to *openapi_types.Date, tz, projectID *string, pageSize *int, pageToken *string) service.LLMUsageReportInput {
	in := service.LLMUsageReportInput{GroupBy: groupBy, TZ: deref(tz), ProjectID: deref(projectID), PageSize: deref(pageSize), PageToken: deref(pageToken)}
	if from != nil {
		in.From = from.Time
	}
	if to != nil {
		in.To = to.Time
	}
	return in
}

func llmMetricsDTO(m service.LLMUsageMetrics) gen.LlmUsageMetrics {
	var webSearch *int64
	if m.WebSearchRequests > 0 {
		v := m.WebSearchRequests
		webSearch = &v
	}
	return gen.LlmUsageMetrics{
		RequestCount: m.RequestCount, FailedCount: m.FailedCount, DeniedCount: m.DeniedCount, AbortedCount: m.AbortedCount,
		AttemptCount: m.AttemptCount, UsageReportedCount: m.UsageReportedCount, InputTokens: m.InputTokens, OutputTokens: m.OutputTokens,
		CacheReadTokens: m.CacheReadTokens, CacheWriteTokens: m.CacheWriteTokens, WebSearchRequests: webSearch, AvgLatencyMs: m.AvgLatencyMS(),
	}
}

func llmCostDTO(c *service.LLMCosts) *gen.LlmUsageCost {
	if c == nil {
		return nil
	}
	out := &gen.LlmUsageCost{Estimated: make([]gen.LlmCostTotal, 0, len(c.Estimated)), UnpricedRequestCount: c.UnpricedRequestCount}
	for _, e := range c.Estimated {
		out.Estimated = append(out.Estimated, gen.LlmCostTotal{Currency: gen.LlmCostTotalCurrency(e.Currency), Amount: e.Amount, RequestCount: e.RequestCount})
	}
	return out
}

func llmOverviewDTO(r *service.LLMUsageReport) gen.LlmUsageOverview {
	out := gen.LlmUsageOverview{
		From: openapi_types.Date{Time: r.From}, To: openapi_types.Date{Time: r.To}, Tz: r.TZ, CostVisible: r.CostVisible,
		Totals: llmMetricsDTO(r.Totals), TotalCost: llmCostDTO(r.TotalCost), Daily: make([]gen.LlmUsageDay, 0, len(r.Items)),
	}
	for _, row := range r.Items {
		day, err := time.Parse(time.DateOnly, row.Key)
		if err != nil {
			continue
		}
		out.Daily = append(out.Daily, gen.LlmUsageDay{
			Date: openapi_types.Date{Time: day}, Metrics: llmMetricsDTO(row.Metrics), Cost: llmCostDTO(row.Cost),
		})
	}
	return out
}

// GetLlmUsageOverview 返回 LLM 用量总览（合计与按天）。
func (a *API) GetLlmUsageOverview(ctx context.Context, req gen.GetLlmUsageOverviewRequestObject) (gen.GetLlmUsageOverviewResponseObject, error) {
	p := req.Params
	r, err := a.LLMUsage.Report(ctx, llmUsageInput(service.LLMGroupDay, p.From, p.To, p.Tz, p.ProjectId, nil, nil), a.Clock.Now())
	if err != nil {
		return nil, err
	}
	return gen.GetLlmUsageOverview200JSONResponse(llmOverviewDTO(r)), nil
}

// GetMyLlmUsage 返回调用者本人的 LLM 用量（包含内部估算费用）。
func (a *API) GetMyLlmUsage(ctx context.Context, req gen.GetMyLlmUsageRequestObject) (gen.GetMyLlmUsageResponseObject, error) {
	p := req.Params
	r, err := a.LLMUsage.MyUsage(ctx, llmUsageInput(service.LLMGroupDay, p.From, p.To, p.Tz, p.ProjectId, nil, nil), a.Clock.Now())
	if err != nil {
		return nil, err
	}
	return gen.GetMyLlmUsage200JSONResponse(llmOverviewDTO(r)), nil
}

// GetLlmUsageReport 返回分组的 LLM 用量报表。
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
	items := make([]gen.LlmUsageReportRow, 0, len(r.Items))
	for _, row := range r.Items {
		var requestedModel, servedModel *string
		if row.RequestedModel != "" {
			requestedModel = &row.RequestedModel
		}
		if row.ServedModel != "" {
			servedModel = &row.ServedModel
		}
		items = append(items, gen.LlmUsageReportRow{Key: row.Key, Label: row.Label, RequestedModel: requestedModel, ServedModel: servedModel, Metrics: llmMetricsDTO(row.Metrics), Cost: llmCostDTO(row.Cost)})
	}
	return gen.GetLlmUsageReport200JSONResponse{
		GroupBy: gen.LlmUsageReportGroupBy(r.GroupBy), From: openapi_types.Date{Time: r.From}, To: openapi_types.Date{Time: r.To},
		Tz: r.TZ, CostVisible: r.CostVisible, Items: items, Totals: llmMetricsDTO(r.Totals), TotalCost: llmCostDTO(r.TotalCost), NextPageToken: pageToken(&r.NextPageToken),
	}, nil
}

// ExportLlmUsageReport 以 CSV 导出 LLM 用量报表。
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
	in := service.LLMUsageRequestsInput{
		TZ: deref(tz), ProjectID: deref(projectID), UserID: deref(userID), Model: deref(model), Status: status,
		PageSize: deref(pageSize), PageToken: deref(pageToken),
	}
	if from != nil {
		in.From = from.Time
	}
	if to != nil {
		in.To = to.Time
	}
	return in
}

func optString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func llmRequestsDTO(r *service.LLMUsageRequests) gen.LlmUsageRequestList {
	out := gen.LlmUsageRequestList{
		From: openapi_types.Date{Time: r.From}, To: openapi_types.Date{Time: r.To}, Tz: r.TZ,
		Items: make([]gen.LlmUsageRequest, 0, len(r.Items)), NextPageToken: pageToken(&r.NextPageToken),
	}
	for _, it := range r.Items {
		row := gen.LlmUsageRequest{
			RequestId: it.RequestID, OccurredAt: it.OccurredAt, ProjectId: it.ProjectID, ProjectLabel: it.ProjectLabel,
			UserId: it.UserID, MemberLabel: it.MemberLabel, ProtocolPath: gen.LlmUsageRequestProtocolPath(it.ProtocolPath),
			RequestedModel: optString(it.RequestedModel), ServedModel: optString(it.ServedModel),
			InputTokens: it.InputTokens, OutputTokens: it.OutputTokens, CacheReadTokens: it.CacheReadTokens,
			WebSearchRequests: it.WebSearchRequests,
			UsageStatus:       gen.LlmUsageRequestUsageStatus(it.UsageStatus), CostUsd: optString(it.CostUSD),
			TokensPerSecond: it.TokensPerSecond, FirstByteMs: it.FirstByteMS, LatencyMs: it.LatencyMS,
			Status: gen.LlmUsageRequestStatus(it.Status), ErrorClass: gen.LlmUsageRequestErrorClass(it.ErrorClass),
			StatusCode: it.StatusCode,
		}
		if it.App != "" {
			app := gen.LlmUsageRequestApp(it.App)
			row.App = &app
		}
		if it.ClientProtocol != "" {
			cp := gen.LlmUsageRequestClientProtocol(it.ClientProtocol)
			row.ClientProtocol = &cp
		}
		if it.AttemptCount > 0 {
			n := it.AttemptCount
			row.AttemptCount = &n
		}
		if f := it.Failover; f != nil {
			row.FailoverUsage = &gen.LlmFailoverUsage{
				AttemptCount: f.AttemptCount, UsageReportedCount: f.UsageReportedCount, InputTokens: f.InputTokens,
				OutputTokens: f.OutputTokens, CacheReadTokens: f.CacheReadTokens, CacheWriteTokens: f.CacheWriteTokens,
				WebSearchRequests: f.WebSearchRequests,
				CostUsd:           optString(f.CostUSD),
			}
		}
		out.Items = append(out.Items, row)
	}
	return out
}

// ListLlmUsageRequests 返回 LLM 请求明细（原始事件，保留 30 天）。
func (a *API) ListLlmUsageRequests(ctx context.Context, req gen.ListLlmUsageRequestsRequestObject) (gen.ListLlmUsageRequestsResponseObject, error) {
	p := req.Params
	status := ""
	if p.Status != nil {
		status = string(*p.Status)
	}
	r, err := a.LLMUsage.ListRequests(ctx, llmRequestsInput(p.From, p.To, p.Tz, p.ProjectId, p.UserId, p.Model, status, p.PageSize, p.PageToken), a.Clock.Now())
	if err != nil {
		return nil, err
	}
	return gen.ListLlmUsageRequests200JSONResponse(llmRequestsDTO(r)), nil
}

// ListMyLlmUsageRequests 返回调用者本人的 LLM 请求明细。
func (a *API) ListMyLlmUsageRequests(ctx context.Context, req gen.ListMyLlmUsageRequestsRequestObject) (gen.ListMyLlmUsageRequestsResponseObject, error) {
	p := req.Params
	status := ""
	if p.Status != nil {
		status = string(*p.Status)
	}
	r, err := a.LLMUsage.MyRequests(ctx, llmRequestsInput(p.From, p.To, p.Tz, p.ProjectId, nil, p.Model, status, p.PageSize, p.PageToken), a.Clock.Now())
	if err != nil {
		return nil, err
	}
	return gen.ListMyLlmUsageRequests200JSONResponse(llmRequestsDTO(r)), nil
}
