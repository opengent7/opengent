package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type LLMRequestAttemptView struct {
	AttemptID          string
	AttemptNo          int32
	RouteGroupID       string
	RouteGroupName     string
	RevisionID         string
	ProviderID         string
	ProviderName       string
	AccountID          string
	AccountLabel       string
	RequestedModel     string
	Status             string
	ErrorClass         string
	StatusCode         *int32
	Wrote              bool
	FirstByteMS        *int64
	LatencyMS          *int64
	StartedAt          time.Time
	FinishedAt         *time.Time
	BackendTraceID     string
	Continuation       bool
	MatchedPolicyIDs   []string
	ContentRouteSource string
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
		if foundID, err := q.ResolveLLMUsageRequestID(ctx, sqlc.ResolveLLMUsageRequestIDParams{
			TenantID: sc.TenantID, ID: requestID,
		}); err == nil && foundID != "" {
			resolvedID = foundID
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		rows, err := q.ListLLMAttemptsByRequest(ctx, sqlc.ListLLMAttemptsByRequestParams{
			TenantID: sc.TenantID, RequestID: resolvedID,
		})
		if err != nil {
			return err
		}
		for _, r := range rows {
			item := LLMRequestAttemptView{
				AttemptID:          r.AttemptID,
				AttemptNo:          r.AttemptNo,
				RouteGroupID:       r.RouteGroupID,
				RouteGroupName:     r.RouteGroupName,
				RevisionID:         r.RevisionID,
				ProviderID:         r.ProviderID,
				ProviderName:       r.ProviderName,
				AccountID:          r.AccountID,
				AccountLabel:       r.AccountLabel,
				RequestedModel:     r.RequestedModel,
				Status:             r.Status,
				ErrorClass:         r.ErrorClass.String,
				StatusCode:         int4Ptr(r.StatusCode),
				Wrote:              r.Wrote,
				FirstByteMS:        optInt8(r.FirstByteMs),
				LatencyMS:          optInt8(r.LatencyMs),
				StartedAt:          r.StartedAt.Time.UTC(),
				FinishedAt:         utcTimePtr(r.FinishedAt),
				BackendTraceID:     r.BackendTraceID.String,
				Continuation:       r.Continuation,
				MatchedPolicyIDs:   r.MatchedPolicyIds,
				ContentRouteSource: r.ContentRouteSource,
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
