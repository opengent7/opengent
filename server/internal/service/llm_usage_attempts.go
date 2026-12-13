package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/pii"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type LLMRequestAttemptView struct {
	AttemptID              string
	AttemptNo              int32
	RouteGroupID           string
	RouteGroupName         string
	RevisionID             string
	ProviderID             string
	ProviderName           string
	AccountID              string
	AccountLabel           string
	RequestedModel         string
	Status                 string
	ErrorClass             string
	StatusCode             *int32
	Wrote                  bool
	FirstByteMS            *int64
	LatencyMS              *int64
	StartedAt              time.Time
	FinishedAt             *time.Time
	BackendTraceID         string
	Continuation           bool
	MatchedPolicyIDs       []string
	ContentRouteSource     string
	ContentRouteRuleID     string
	ContentRouteConfidence string
	InputTokens            *int64
	OutputTokens           *int64
	CacheReadTokens        *int64
	CacheWriteTokens       *int64
	CacheWrite1hTokens     *int64
	ReasoningTokens        *int64
	WebSearchRequests      *int64
	CostUSD                string
}

type LLMRequestAttemptsView struct {
	RequestID string
	Items     []LLMRequestAttemptView
}

// ListRequestAttempts returns D-076 metadata-only attempt history for one gateway request (tenant admin only, audited).
func (s *LLMUsageService) ListRequestAttempts(ctx context.Context, requestID string) (*LLMRequestAttemptsView, error) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return nil, invalidArgument("request_id", errors.New("request_id is required"))
	}
	sc, p, err := tenantAuth(ctx, authz.RouteGroupManage)
	if err != nil {
		return nil, fmt.Errorf("list llm request attempts: %w", err)
	}
	out := &LLMRequestAttemptsView{RequestID: requestID, Items: []LLMRequestAttemptView{}}
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		resolvedID := requestID
		foundRequest := false
		if foundID, err := q.ResolveLLMUsageRequestID(ctx, sqlc.ResolveLLMUsageRequestIDParams{
			TenantID: sc.TenantID, ID: requestID,
		}); err == nil && foundID != "" {
			resolvedID = foundID
			foundRequest = true
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		rows, err := q.ListLLMAttemptsByRequest(ctx, sqlc.ListLLMAttemptsByRequestParams{
			TenantID: sc.TenantID, RequestID: resolvedID,
		})
		if err != nil {
			return err
		}
		if !foundRequest && len(rows) == 0 {
			return errs.NotFound("llm_request")
		}
		for _, r := range rows {
			item := LLMRequestAttemptView{
				AttemptID:              r.AttemptID,
				AttemptNo:              r.AttemptNo,
				RouteGroupID:           r.RouteGroupID,
				RouteGroupName:         r.RouteGroupName,
				RevisionID:             r.RevisionID,
				ProviderID:             r.ProviderID,
				ProviderName:           r.ProviderName,
				AccountID:              r.AccountID,
				AccountLabel:           r.AccountLabel,
				RequestedModel:         r.RequestedModel,
				Status:                 r.Status,
				ErrorClass:             r.ErrorClass.String,
				StatusCode:             int4Ptr(r.StatusCode),
				Wrote:                  r.Wrote,
				FirstByteMS:            optInt8(r.FirstByteMs),
				LatencyMS:              optInt8(r.LatencyMs),
				StartedAt:              r.StartedAt.Time.UTC(),
				FinishedAt:             utcTimePtr(r.FinishedAt),
				BackendTraceID:         r.BackendTraceID.String,
				Continuation:           r.Continuation,
				MatchedPolicyIDs:       r.MatchedPolicyIds,
				ContentRouteSource:     r.ContentRouteSource,
				ContentRouteRuleID:     r.ContentRouteRuleID,
				ContentRouteConfidence: r.ContentRouteConfidence,
				InputTokens:            optInt8(r.InputTokens),
				OutputTokens:           optInt8(r.OutputTokens),
				CacheReadTokens:        optInt8(r.CacheReadTokens),
				CacheWriteTokens:       optInt8(r.CacheWriteTokens),
				CacheWrite1hTokens:     optPositiveInt8(r.CacheWrite1hTokens),
				ReasoningTokens:        optPositiveInt8(r.ReasoningTokens),
				WebSearchRequests:      optPositiveInt8(r.WebSearchRequests),
			}
			if r.CostStatus.String == domain.LLMCostEstimated && r.CostCurrency.String == "USD" && r.CostAmount.Valid {
				if amount, err := numericRat(r.CostAmount); err == nil {
					item.CostUSD = domain.FormatDecimal(amount, domain.LLMCostScale)
				}
			}
			if item.MatchedPolicyIDs == nil {
				item.MatchedPolicyIDs = []string{}
			}
			out.Items = append(out.Items, item)
		}
		rec := s.audit
		if rec == nil {
			rec = audit.NewRecorder(clock.Real{})
		}
		return rec.Record(ctx, q, audit.Entry{
			Action:       "listLlmUsageRequestAttempts",
			ResourceType: "llm_request",
			ResourceID:   resolvedID,
			Params:       map[string]any{"attempt_count": len(out.Items)},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("list llm request attempts: %w", err)
	}
	return out, nil
}

type LLMRequestPayloadView struct {
	RequestID           string
	RequestBodyPreview  string
	ResponseBodyPreview string
	RequestTruncated    bool
	ResponseTruncated   bool
	PIIRecords          []pii.AuditRecord
	UpstreamErrorDetail string
	CreatedAt           time.Time
	ExpiresAt           time.Time
}

// GetRequestPayload returns the D-129 retained scrubbed payload/PII audit record for one request (tenant admin only, always audited).
func (s *LLMUsageService) GetRequestPayload(ctx context.Context, requestID string) (*LLMRequestPayloadView, error) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return nil, invalidArgument("request_id", errors.New("request_id is required"))
	}
	sc, p, err := tenantAuth(ctx, authz.RouteGroupManage)
	if err != nil {
		return nil, fmt.Errorf("get llm request payload: %w", err)
	}
	var out *LLMRequestPayloadView
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		// Read-side D-129 fail-closed gate (AGENTS.md): once platform or tenant disables inspection switches,
		// previously retained plaintext previews / PII records / upstream error details must no longer be inspectable.
		plat, err := modelGatewaySettings(ctx, q)
		if err != nil {
			return err
		}
		secPol, err := loadSecurityPolicy(ctx, q, sc.TenantID)
		if err != nil {
			return err
		}
		eff := domain.ComputeEffectiveModelGatewayD129(plat, secPol.ModelGatewayD129Switches)
		if !eff.BodyCapture && !eff.PIIAuditRecords && !eff.UpstreamErrorEcho {
			return errs.NotFound("llm_request_payload")
		}

		resolvedID := requestID
		if foundID, err := q.ResolveLLMUsageRequestID(ctx, sqlc.ResolveLLMUsageRequestIDParams{
			TenantID: sc.TenantID, ID: requestID,
		}); err == nil && foundID != "" {
			resolvedID = foundID
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		row, err := q.GetLLMRequestPayload(ctx, sqlc.GetLLMRequestPayloadParams{
			TenantID: sc.TenantID, RequestID: resolvedID,
		})
		if err != nil {
			return notFoundOrWrap(err, "llm_request_payload", fmt.Sprintf("get llm request payload %s", resolvedID))
		}
		var reqPreview, respPreview, errDetail string
		var reqTrunc, respTrunc bool
		if eff.BodyCapture {
			reqPreview = row.RequestBody.String
			respPreview = row.ResponseBody.String
			reqTrunc = row.Truncated && reqPreview != ""
			respTrunc = row.Truncated && respPreview != ""
		}
		recs := []pii.AuditRecord{}
		if eff.PIIAuditRecords && len(row.PiiRecords) > 0 {
			_ = json.Unmarshal(row.PiiRecords, &recs)
			if recs == nil {
				recs = []pii.AuditRecord{}
			}
		}
		if eff.UpstreamErrorEcho {
			errDetail = row.UpstreamErrorDetail.String
		}
		if reqPreview == "" && respPreview == "" && len(recs) == 0 && errDetail == "" {
			return errs.NotFound("llm_request_payload")
		}
		out = &LLMRequestPayloadView{
			RequestID:           row.RequestID,
			RequestBodyPreview:  reqPreview,
			ResponseBodyPreview: respPreview,
			RequestTruncated:    reqTrunc,
			ResponseTruncated:   respTrunc,
			PIIRecords:          recs,
			UpstreamErrorDetail: errDetail,
			CreatedAt:           row.CreatedAt.Time.UTC(),
			ExpiresAt:           row.ExpiresAt.Time.UTC(),
		}
		rec := s.audit
		if rec == nil {
			rec = audit.NewRecorder(clock.Real{})
		}
		return rec.Record(ctx, q, audit.Entry{
			Action:       "getLlmUsageRequestPayload",
			ResourceType: "llm_request",
			ResourceID:   resolvedID,
			Params: map[string]any{
				"has_request_preview":  out.RequestBodyPreview != "",
				"has_response_preview": out.ResponseBodyPreview != "",
				"pii_record_count":     len(out.PIIRecords),
				"has_error_detail":     out.UpstreamErrorDetail != "",
			},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("get llm request payload: %w", err)
	}
	return out, nil
}
