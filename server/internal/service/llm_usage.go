package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/telemetry"
)

const LLMAttemptUnknownAfter = time.Hour

type LLMUsageService struct {
	store               Store
	logger              *slog.Logger
	audit               *audit.Recorder
	attemptUnknownAfter time.Duration
	otlp                *telemetry.Exporter
}

func (s *LLMUsageService) SetOTLPExporter(exp *telemetry.Exporter) { s.otlp = exp }

func NewLLMUsageService(s Store, logger *slog.Logger) *LLMUsageService {
	return NewLLMUsageServiceWithUnknownAfter(s, logger, LLMAttemptUnknownAfter)
}

func NewLLMUsageServiceWithUnknownAfter(s Store, logger *slog.Logger, after time.Duration) *LLMUsageService {
	if after <= 0 {
		after = LLMAttemptUnknownAfter
	}
	return &LLMUsageService{store: s, logger: logger, audit: audit.NewRecorder(clock.Real{}), attemptUnknownAfter: after}
}

var (
	_ gateway.UsageSink       = (*LLMUsageService)(nil)
	_ gateway.AttemptRecorder = (*LLMUsageService)(nil)
)

func (s *LLMUsageService) StartAttempt(ctx context.Context, a gateway.ModelAttempt) error {
	callerKind, ok := llmCallerKind(a.CallerKind, a.InstanceID, a.VirtualKeyID)
	if !ok || a.TenantID == "" || a.ProjectID == "" || a.UserID == "" || a.RequestID == "" || a.AttemptID == "" ||
		a.RouteGroupID == "" || a.RevisionID == "" || a.ProviderID == "" || a.RequestedModel == "" ||
		a.AttemptNo < 1 || a.AttemptNo > math.MaxInt32 || a.StartedAt.IsZero() ||
		(a.TargetScope != domain.LLMTargetTenant && a.TargetScope != domain.LLMTargetPlatform) {
		return domain.ErrInvalidLLMRequest
	}
	policyIDs := a.MatchedPolicyIDs
	if policyIDs == nil {
		policyIDs = []string{}
	}
	crSource := a.ContentRouteSource
	if crSource != "" && crSource != "rule" && crSource != "decision_model" {
		crSource = ""
	}
	crRuleID := a.ContentRouteRuleID
	if len(crRuleID) > 64 {
		crRuleID = crRuleID[:64]
	}
	crConfidence := a.ContentRouteConfidence
	if !domain.ValidContentRouteConfidence(crConfidence) {
		crConfidence = ""
	}
	err := s.store.WithScope(ctx, store.Scope{TenantID: a.TenantID}, func(q *sqlc.Queries) error {
		return q.StartLLMAttempt(ctx, sqlc.StartLLMAttemptParams{
			AttemptID: a.AttemptID, TenantID: a.TenantID, RequestID: a.RequestID, AttemptNo: int32(a.AttemptNo), //nolint:gosec // 上面已校验 1..MaxInt32
			ProjectID: a.ProjectID, UserID: a.UserID, InstanceID: a.InstanceID, CallerKind: callerKind,
			VirtualKeyID: optText(a.VirtualKeyID), TargetScope: a.TargetScope,
			RouteGroupID: a.RouteGroupID, RevisionID: a.RevisionID, ProviderID: a.ProviderID, AccountID: a.AccountID,
			RequestedModel: a.RequestedModel, StartedAt: ts(a.StartedAt.UTC()), Continuation: a.Continuation,
			MatchedPolicyIds: policyIDs, ContentRouteSource: crSource,
			ContentRouteRuleID: crRuleID, ContentRouteConfidence: crConfidence,
		})
	})
	if err != nil {
		return fmt.Errorf("start model attempt %s: %w", a.AttemptID, err)
	}
	return nil
}

func (s *LLMUsageService) FinishAttempt(ctx context.Context, r gateway.ModelAttemptResult) error {
	if err := validAttemptResult(r); err != nil {
		return err
	}
	finishParams, usageParams, at, err := prepareAttemptWriteParams(r)
	if err != nil {
		return err
	}
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: r.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if usageParams == nil {
			_, err := q.FinishLLMAttempt(ctx, finishParams)
			return err
		}
		var usageInserted bool
		if err := store.Batch(ctx, tx, q,
			func(bq *sqlc.Queries) error {
				_, err := bq.FinishLLMAttempt(ctx, finishParams)
				return err
			},
			func(bq *sqlc.Queries) error {
				n, err := bq.InsertLLMAttemptUsage(ctx, *usageParams)
				if err == nil && n > 0 {
					usageInserted = true
				}
				return err
			},
		); err != nil {
			return err
		}
		if !usageInserted {
			return nil
		}
		return markLateHour(ctx, q, r.TenantID, at)
	})
	if err != nil {
		return fmt.Errorf("finish model attempt %s: %w", r.AttemptID, err)
	}
	return nil
}

func validAttemptResult(r gateway.ModelAttemptResult) error {
	if r.TenantID == "" || r.RequestID == "" || r.AttemptID == "" || r.FinishedAt.IsZero() {
		return domain.ErrInvalidLLMRequest
	}
	if u := r.Usage; u != nil {
		if err := domain.ValidateLLMUsage(u.UsageStatus, u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens, u.CacheWrite1hTokens, u.ReasoningTokens, u.WebSearchRequests); err != nil {
			return err
		}
	}
	return domain.ValidateLLMAttemptResult(r.Status, r.ErrorClass, r.StatusCode, r.LatencyMS, r.FirstByteMS)
}

func prepareAttemptWriteParams(r gateway.ModelAttemptResult) (sqlc.FinishLLMAttemptParams, *sqlc.InsertLLMAttemptUsageParams, time.Time, error) {
	at := r.FinishedAt.UTC()
	finishParams := sqlc.FinishLLMAttemptParams{
		TenantID: r.TenantID, RequestID: r.RequestID, AttemptID: r.AttemptID, Status: r.Status,
		ErrorClass: optText(r.ErrorClass), StatusCode: pgtype.Int4{Int32: r.StatusCode, Valid: r.StatusCode != 0},
		Wrote: r.Wrote, FirstByteMs: pgtype.Int8{Int64: r.FirstByteMS, Valid: r.Wrote},
		LatencyMs: pgtype.Int8{Int64: r.LatencyMS, Valid: true}, FinishedAt: ts(at),
		BackendTraceID: optText(modelgateway.CleanTraceID(r.BackendTraceID)),
	}
	u := r.Usage
	if u == nil {
		return finishParams, nil, at, nil
	}
	usage := u.UsageStatus
	if usage == "" {
		usage = domain.LLMUsageUnknown
	}
	tokens := func(n int64) pgtype.Int8 { return pgtype.Int8{Int64: n, Valid: usage != domain.LLMUsageUnknown} }
	var cost eventCost
	var err error
	if u.IsSubscription {
		cost = eventCost{LLMCost: domain.LLMCost{Status: domain.LLMCostSubscription}}
	} else {
		cost, err = estimateCost(u.Price, usage, domain.LLMTokens{
			Input: u.InputTokens, Output: u.OutputTokens, CacheRead: u.CacheReadTokens, CacheWrite: u.CacheWriteTokens, CacheWrite1h: u.CacheWrite1hTokens,
		})
	}
	if err != nil {
		return finishParams, nil, at, err
	}
	usageParams := &sqlc.InsertLLMAttemptUsageParams{
		TenantID: r.TenantID, RequestID: r.RequestID, AttemptID: r.AttemptID, ServedModel: optText(u.ServedModel),
		Status: r.Status, ErrorClass: r.ErrorClass, UsageStatus: usage, InputTokens: tokens(u.InputTokens),
		OutputTokens: tokens(u.OutputTokens), CacheReadTokens: tokens(u.CacheReadTokens), CacheWriteTokens: tokens(u.CacheWriteTokens),
		CacheWrite1hTokens: tokens(u.CacheWrite1hTokens), ReasoningTokens: tokens(u.ReasoningTokens),
		WebSearchRequests: tokens(u.WebSearchRequests),
		PriceSnapshot:     cost.snapshot, CostAmount: cost.amount, CostCurrency: optText(cost.Currency),
		CostStatus: optText(cost.Status), CostSource: optText(cost.Source), OccurredAt: ts(at),
	}
	return finishParams, usageParams, at, nil
}

func markLateHour(ctx context.Context, q *sqlc.Queries, tenantID string, at time.Time) error {
	return q.MarkLateModelUsageHour(ctx, sqlc.MarkLateModelUsageHourParams{TenantID: tenantID, PeriodStart: ts(at.UTC().Truncate(time.Hour))})
}

func llmCallerKind(kind, instanceID, virtualKeyID string) (string, bool) {
	switch kind {
	case "", domain.LLMCallerInstance:
		return domain.LLMCallerInstance, instanceID != "" && virtualKeyID == ""
	case domain.LLMCallerVirtualKey:
		return kind, virtualKeyID != ""
	}
	return "", false
}

func (s *LLMUsageService) MarkUnknownAttempts(ctx context.Context, now time.Time) (int64, error) {
	before := ts(now.UTC().Add(-s.attemptUnknownAfter))
	var tenants []string
	err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		tenants, err = q.ListDispatchingLLMAttemptTenantsBefore(ctx, before)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("list tenants with dispatching model attempts: %w", err)
	}
	var total int64
	var errs []error
	for _, tenantID := range tenants {
		var n int64
		err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
			var err error
			n, err = q.MarkLLMAttemptsUnknown(ctx, sqlc.MarkLLMAttemptsUnknownParams{TenantID: tenantID, Before: before})
			return err
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("mark model attempts unknown for tenant %s: %w", tenantID, err))
			continue
		}
		if n > 0 && s.logger != nil {
			s.logger.WarnContext(ctx, "model attempts left dispatching marked unknown", "tenant_id", tenantID, "count", n)
		}
		total += n
	}
	return total, errors.Join(errs...)
}

func (s *LLMUsageService) RecordModelRequest(ctx context.Context, e gateway.ModelRequestEvent) error {
	callerKind, ok := llmCallerKind(e.CallerKind, e.InstanceID, e.VirtualKeyID)
	if !ok || e.TenantID == "" || e.ProjectID == "" || e.UserID == "" || e.RequestID == "" {
		return errors.New("model request event without attribution")
	}
	if err := domain.ValidateLLMRequest(e.Status, e.ErrorClass, e.Method, e.ProtocolPath, e.TargetScope, e.StatusCode); err != nil {
		return err
	}
	if e.LatencyMS < 0 || e.BytesIn < 0 || e.BytesOut < 0 || e.OccurredAt.IsZero() || e.FirstByteMS < 0 ||
		(!e.HasFirstByte && e.FirstByteMS != 0) || !domain.ValidLLMClientProtocol(e.ClientProtocol) ||
		(e.SystemBytes != nil && *e.SystemBytes < 0) ||
		(e.ToolsBytes != nil && *e.ToolsBytes < 0) ||
		(e.MessagesBytes != nil && *e.MessagesBytes < 0) {
		return domain.ErrInvalidLLMRequest
	}
	if err := domain.ValidateLLMUsage(e.UsageStatus, e.InputTokens, e.OutputTokens, e.CacheReadTokens, e.CacheWriteTokens, e.CacheWrite1hTokens, e.ReasoningTokens, e.WebSearchRequests); err != nil {
		return err
	}
	attemptID := ""
	var (
		hasFinalAttempt   bool
		finalFinishParams sqlc.FinishLLMAttemptParams
		finalUsageParams  *sqlc.InsertLLMAttemptUsageParams
		finalAttemptAt    time.Time
	)
	if a := e.FinalAttempt; a != nil {
		if a.TenantID != e.TenantID || a.RequestID != e.RequestID {
			return domain.ErrInvalidLLMRequest
		}
		if err := validAttemptResult(*a); err != nil {
			return err
		}
		var perr error
		finalFinishParams, finalUsageParams, finalAttemptAt, perr = prepareAttemptWriteParams(*a)
		if perr != nil {
			return perr
		}
		hasFinalAttempt = true
		attemptID = a.AttemptID
	}
	usage := e.UsageStatus
	if usage == "" {
		usage = domain.LLMUsageUnknown
	}
	tokens := func(n int64) pgtype.Int8 { return pgtype.Int8{Int64: n, Valid: usage != domain.LLMUsageUnknown} }
	cost, err := llmCost(e, usage)
	if err != nil {
		return err
	}
	reqParams := sqlc.InsertModelRequestWithLateMarkParams{
		RequestID: e.RequestID, AttemptID: optText(attemptID), TenantID: e.TenantID, ProjectID: e.ProjectID, UserID: e.UserID,
		InstanceID: e.InstanceID, CallerKind: callerKind, VirtualKeyID: optText(e.VirtualKeyID),
		TargetScope: e.TargetScope, ProviderID: optText(e.ProviderID),
		RouteGroupID: optText(e.RouteGroupID), RevisionID: optText(e.RevisionID), AccountID: optText(e.AccountID),
		RequestedModel: optText(e.RequestedModel), ServedModel: optText(e.ServedModel),
		BackendRequestID: optText(e.BackendRequestID), InputTokens: tokens(e.InputTokens),
		OutputTokens: tokens(e.OutputTokens), CacheReadTokens: tokens(e.CacheReadTokens),
		CacheWriteTokens: tokens(e.CacheWriteTokens), CacheWrite1hTokens: tokens(e.CacheWrite1hTokens),
		ReasoningTokens: tokens(e.ReasoningTokens), WebSearchRequests: tokens(e.WebSearchRequests),
		StopReason: optText(e.StopReason), Stream: optBool(e.Stream),
		UsageStatus: usage, Status: e.Status,
		ErrorClass: e.ErrorClass, Method: e.Method, ProtocolPath: e.ProtocolPath, StatusCode: e.StatusCode,
		LatencyMs: e.LatencyMS, BytesIn: e.BytesIn, BytesOut: e.BytesOut,
		SessionHash:   optText(e.SessionHash),
		SystemBytes:   optInt64Ptr(e.SystemBytes),
		ToolsBytes:    optInt64Ptr(e.ToolsBytes),
		MessagesBytes: optInt64Ptr(e.MessagesBytes),
		ClientAborted: e.ClientAborted,
		PriceSnapshot: cost.snapshot, CostAmount: cost.amount, CostCurrency: optText(cost.Currency),
		CostStatus: optText(cost.Status), CostSource: optText(cost.Source), OccurredAt: ts(e.OccurredAt.UTC()),
		FirstByteMs:    pgtype.Int8{Int64: e.FirstByteMS, Valid: e.HasFirstByte},
		ClientProtocol: optText(e.ClientProtocol),
	}
	var inserted bool
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: e.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		var attemptUsageInserted bool
		steps := make([]func(bq *sqlc.Queries) error, 0, 3)
		if hasFinalAttempt {
			steps = append(steps, func(bq *sqlc.Queries) error {
				_, err := bq.FinishLLMAttempt(ctx, finalFinishParams)
				return err
			})
			if finalUsageParams != nil {
				steps = append(steps, func(bq *sqlc.Queries) error {
					n, err := bq.InsertLLMAttemptUsage(ctx, *finalUsageParams)
					if err == nil && n > 0 {
						attemptUsageInserted = true
					}
					return err
				})
			}
		}
		steps = append(steps, func(bq *sqlc.Queries) error {
			n, err := bq.InsertModelRequestWithLateMark(ctx, reqParams)
			if err == nil && n > 0 {
				inserted = true
			}
			return err
		})
		if err := store.Batch(ctx, tx, q, steps...); err != nil {
			return err
		}
		if attemptUsageInserted && (!inserted || !finalAttemptAt.Truncate(time.Hour).Equal(e.OccurredAt.UTC().Truncate(time.Hour))) {
			return markLateHour(ctx, q, e.TenantID, finalAttemptAt)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("record model request %s: %w", e.RequestID, err)
	}
	otlpBodyAllowed := false
	if inserted && e.Payload != nil {
		expiresAt := e.Payload.ExpiresAt
		if expiresAt.IsZero() {
			expiresAt = e.OccurredAt.UTC().AddDate(0, 0, domain.DefaultBodyCaptureRetention)
		}
		txBodyAllowed := false
		if perr := s.store.WithScope(ctx, store.Scope{TenantID: e.TenantID}, func(q *sqlc.Queries) error {
			if err := q.LockPlatformD129RetentionShared(ctx); err != nil {
				return err
			}
			if err := q.LockTenantD129RetentionShared(ctx, e.TenantID); err != nil {
				return err
			}
			plat, err := modelGatewaySettings(ctx, q)
			if err != nil {
				return err
			}
			secPol, err := loadSecurityPolicy(ctx, q, e.TenantID)
			if err != nil {
				return err
			}
			allowBody := plat.AllowBodyCapture && secPol.ModelGatewayBodyCapture &&
				plat.BodyCaptureEpoch == e.Payload.PlatformBodyCaptureEpoch &&
				secPol.ModelGatewayBodyCaptureEpoch == e.Payload.TenantBodyCaptureEpoch
			allowPII := plat.AllowPIIAuditRecords && secPol.ModelGatewayPIIAuditRecords &&
				plat.PIIAuditEpoch == e.Payload.PlatformPIIAuditEpoch &&
				secPol.ModelGatewayPIIAuditEpoch == e.Payload.TenantPIIAuditEpoch
			allowErr := plat.AllowUpstreamErrorEcho && secPol.ModelGatewayUpstreamErrorEcho &&
				plat.UpstreamErrorEchoEpoch == e.Payload.PlatformUpstreamErrorEchoEpoch &&
				secPol.ModelGatewayUpstreamErrorEchoEpoch == e.Payload.TenantUpstreamErrorEchoEpoch
			txBodyAllowed = allowBody

			reqBody := ""
			respBody := ""
			truncated := false
			if allowBody {
				reqBody = e.Payload.RequestBodyPreview
				respBody = e.Payload.ResponseBodyPreview
				truncated = e.Payload.RequestTruncated || e.Payload.ResponseTruncated
			}
			piiJSON := []byte("[]")
			hasPII := false
			if allowPII && len(e.Payload.PIIRecords) > 0 {
				if raw, merr := json.Marshal(e.Payload.PIIRecords); merr == nil {
					piiJSON = raw
					hasPII = true
				}
			}
			errDetail := ""
			if allowErr {
				errDetail = e.Payload.UpstreamErrorDetail
			}
			if reqBody == "" && respBody == "" && !truncated && !hasPII && errDetail == "" {
				return nil
			}
			return q.UpsertLLMRequestPayload(ctx, sqlc.UpsertLLMRequestPayloadParams{
				RequestID:           e.RequestID,
				TenantID:            e.TenantID,
				ProjectID:           e.ProjectID,
				UserID:              e.UserID,
				OccurredAt:          ts(e.OccurredAt.UTC()),
				RequestBody:         optText(reqBody),
				ResponseBody:        optText(respBody),
				Truncated:           truncated,
				PiiRecords:          piiJSON,
				UpstreamErrorDetail: optText(errDetail),
				ExpiresAt:           ts(expiresAt.UTC()),
			})
		}); perr != nil {
			if s.logger != nil {
				s.logger.WarnContext(ctx, "persist d129 llm request payload failed", "tenant_id", e.TenantID, "request_id", e.RequestID, "error", perr)
			}
		} else {
			otlpBodyAllowed = txBodyAllowed
		}
	}
	if s.otlp != nil {
		ev := telemetry.LLMSpanEvent{
			RequestID:        e.RequestID,
			TenantID:         e.TenantID,
			ProjectID:        e.ProjectID,
			UserID:           e.UserID,
			CallerKind:       callerKind,
			RouteGroupID:     e.RouteGroupID,
			ProviderID:       e.ProviderID,
			RequestedModel:   e.RequestedModel,
			ServedModel:      e.ServedModel,
			ClientProtocol:   e.ClientProtocol,
			Status:           e.Status,
			ErrorClass:       e.ErrorClass,
			StopReason:       e.StopReason,
			StatusCode:       e.StatusCode,
			Stream:           e.Stream != nil && *e.Stream,
			LatencyMS:        e.LatencyMS,
			FirstByteMS:      e.FirstByteMS,
			HasFirstByte:     e.HasFirstByte,
			InputTokens:      e.InputTokens,
			OutputTokens:     e.OutputTokens,
			CacheReadTokens:  e.CacheReadTokens,
			CacheWriteTokens: e.CacheWriteTokens,
			ReasoningTokens:  e.ReasoningTokens,
			CostAmount:       cost.Amount,
			CostCurrency:     cost.Currency,
			OccurredAt:       e.OccurredAt.UTC(),
		}
		if e.Payload != nil && otlpBodyAllowed {
			ev.RequestBodyPreview = e.Payload.RequestBodyPreview
			ev.ResponseBodyPreview = e.Payload.ResponseBodyPreview
		}
		s.otlp.Emit(ev)
	}
	return nil
}

type eventCost struct {
	domain.LLMCost
	snapshot []byte
	amount   pgtype.Numeric
}

func llmCost(e gateway.ModelRequestEvent, usage string) (eventCost, error) {
	if e.RouteGroupID == "" {
		return eventCost{}, nil
	}
	if e.IsSubscription {
		return eventCost{LLMCost: domain.LLMCost{Status: domain.LLMCostSubscription}}, nil
	}
	return estimateCost(e.Price, usage, domain.LLMTokens{
		Input: e.InputTokens, Output: e.OutputTokens, CacheRead: e.CacheReadTokens, CacheWrite: e.CacheWriteTokens, CacheWrite1h: e.CacheWrite1hTokens,
	})
}

func estimateCost(p *gateway.ModelPriceSnapshot, usage string, tokens domain.LLMTokens) (eventCost, error) {
	var price *domain.ModelPrice
	out := eventCost{}
	if p != nil {
		price = &p.Price
		raw, err := json.Marshal(struct {
			CatalogEntryID string `json:"catalog_entry_id"`
			domain.ModelPrice
		}{CatalogEntryID: p.CatalogEntryID, ModelPrice: p.Price})
		if err != nil {
			return out, err
		}
		out.snapshot = raw
	}
	cost, err := domain.EstimateLLMCost(price, usage, tokens)
	if err != nil {
		return out, err
	}
	out.LLMCost = cost
	if cost.Amount != "" {
		if err := out.amount.Scan(cost.Amount); err != nil {
			return out, fmt.Errorf("cost amount: %w", err)
		}
	}
	return out, nil
}

func (s *LLMUsageService) RollupUsage(ctx context.Context, now time.Time) error {
	var errs []error
	if _, err := s.MarkUnknownAttempts(ctx, now); err != nil {
		errs = append(errs, err)
	}
	current := now.UTC().Truncate(time.Hour)
	floor := now.UTC().Add(-UsageEventRetention).Truncate(time.Hour).Add(time.Hour)
	var work []sqlc.ListModelUsageRollupWorkPlatformRow
	err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		work, err = q.ListModelUsageRollupWorkPlatform(ctx, sqlc.ListModelUsageRollupWorkPlatformParams{
			Floor: ts(floor),
			Until: ts(current),
		})
		return err
	})
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("list model usage rollup work: %w", err))...)
	}
	cmpWork := func(a, b sqlc.ListModelUsageRollupWorkPlatformRow) int {
		if c := cmp.Compare(a.TenantID, b.TenantID); c != 0 {
			return c
		}
		return a.PeriodStart.Time.UTC().Compare(b.PeriodStart.Time.UTC())
	}
	if !slices.IsSortedFunc(work, cmpWork) {
		work = slices.Clone(work)
		slices.SortFunc(work, cmpWork)
	}
	for i := 0; i < len(work); {
		tenantID := work[i].TenantID
		j := i + 1
		for j < len(work) && work[j].TenantID == tenantID {
			j++
		}
		if err := s.rollupTenantWork(ctx, tenantID, floor, work[i:j]); err != nil {
			errs = append(errs, fmt.Errorf("roll up model usage for tenant %s: %w", tenantID, err))
		}
		i = j
	}
	return errors.Join(errs...)
}

func (s *LLMUsageService) rollupTenantWork(ctx context.Context, tenantID string, floor time.Time, rows []sqlc.ListModelUsageRollupWorkPlatformRow) error {
	hours := make([]time.Time, 0, len(rows))
	var outside []time.Time
	for _, row := range rows {
		if !row.PeriodStart.Valid {
			continue
		}
		start := row.PeriodStart.Time.UTC()
		if start.Before(floor) {
			outside = append(outside, start)
			continue
		}
		hours = append(hours, start)
	}
	slices.SortFunc(outside, func(a, b time.Time) int { return a.Compare(b) })
	for _, start := range slices.Compact(outside) {
		if err := s.dropOutsideWindowMark(ctx, tenantID, start); err != nil {
			return err
		}
	}
	slices.SortFunc(hours, func(a, b time.Time) int { return a.Compare(b) })
	for _, h := range slices.Compact(hours) {
		if _, err := s.RollupPeriod(ctx, tenantID, h); err != nil {
			return err
		}
	}
	return nil
}

func (s *LLMUsageService) dropOutsideWindowMark(ctx context.Context, tenantID string, start time.Time) error {
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		_, err := q.DeleteModelUsageRollupMark(ctx, sqlc.DeleteModelUsageRollupMarkParams{TenantID: tenantID, PeriodStart: ts(start)})
		return err
	})
	if err != nil {
		return fmt.Errorf("drop model usage rollup mark %s: %w", start.Format(time.RFC3339), err)
	}
	s.logger.WarnContext(ctx, "late model usage outside the raw event retention window was not applied to the hourly rollup",
		"tenant_id", tenantID, "period_start", start)
	return nil
}

var zeroCostNumeric = pgtype.Numeric{Int: big.NewInt(0), Valid: true}

func encodeNullableText(t pgtype.Text) string {
	if !t.Valid {
		return ""
	}
	return "+" + t.String
}

func (s *LLMUsageService) RollupPeriod(ctx context.Context, tenantID string, start time.Time) (int, error) {
	start = start.UTC().Truncate(time.Hour)
	var n int
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		if _, err := q.DeleteModelUsageRollupMark(ctx, sqlc.DeleteModelUsageRollupMarkParams{TenantID: tenantID, PeriodStart: ts(start)}); err != nil {
			return err
		}
		rows, err := q.ModelUsageForPeriod(ctx, sqlc.ModelUsageForPeriodParams{
			TenantID: tenantID, PeriodStart: ts(start), PeriodEnd: ts(start.Add(time.Hour)),
		})
		if err != nil {
			return err
		}
		if _, err := q.DeleteModelUsageHour(ctx, sqlc.DeleteModelUsageHourParams{TenantID: tenantID, PeriodStart: ts(start)}); err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		capSize := min(len(rows), rollupBatchSize)
		params := sqlc.InsertModelUsageHourlyBatchParams{
			Ids:                    make([]string, 0, capSize),
			TenantID:               tenantID,
			UserIds:                make([]string, 0, capSize),
			ProjectIds:             make([]string, 0, capSize),
			InstanceIds:            make([]string, 0, capSize),
			ProviderIds:            make([]string, 0, capSize),
			Models:                 make([]string, 0, capSize),
			ServedModels:           make([]string, 0, capSize),
			RouteGroupIds:          make([]string, 0, capSize),
			CostCurrencies:         make([]string, 0, capSize),
			CostBases:              make([]string, 0, capSize),
			CostSources:            make([]string, 0, capSize),
			CostStatuses:           make([]string, 0, capSize),
			TargetScopes:           make([]string, 0, capSize),
			PeriodStart:            ts(start),
			RequestCounts:          make([]int64, 0, capSize),
			FailedCounts:           make([]int64, 0, capSize),
			DeniedCounts:           make([]int64, 0, capSize),
			AbortedCounts:          make([]int64, 0, capSize),
			LatencyMsList:          make([]int64, 0, capSize),
			BytesInList:            make([]int64, 0, capSize),
			BytesOutList:           make([]int64, 0, capSize),
			UsageReportedCounts:    make([]int64, 0, capSize),
			InputTokensList:        make([]int64, 0, capSize),
			OutputTokensList:       make([]int64, 0, capSize),
			CacheReadTokensList:    make([]int64, 0, capSize),
			CacheWriteTokensList:   make([]int64, 0, capSize),
			CacheWrite1hTokensList: make([]int64, 0, capSize),
			ReasoningTokensList:    make([]int64, 0, capSize),
			WebSearchRequestsList:  make([]int64, 0, capSize),
			CostAmounts:            make([]pgtype.Numeric, 0, capSize),
			AttemptCounts:          make([]int64, 0, capSize),
		}
		for off := 0; off < len(rows); off += rollupBatchSize {
			if err := ctx.Err(); err != nil {
				return err
			}
			chunk := rows[off:min(off+rollupBatchSize, len(rows))]
			params.Ids = params.Ids[:0]
			params.UserIds = params.UserIds[:0]
			params.ProjectIds = params.ProjectIds[:0]
			params.InstanceIds = params.InstanceIds[:0]
			params.ProviderIds = params.ProviderIds[:0]
			params.Models = params.Models[:0]
			params.ServedModels = params.ServedModels[:0]
			params.RouteGroupIds = params.RouteGroupIds[:0]
			params.CostCurrencies = params.CostCurrencies[:0]
			params.CostBases = params.CostBases[:0]
			params.CostSources = params.CostSources[:0]
			params.CostStatuses = params.CostStatuses[:0]
			params.TargetScopes = params.TargetScopes[:0]
			params.RequestCounts = params.RequestCounts[:0]
			params.FailedCounts = params.FailedCounts[:0]
			params.DeniedCounts = params.DeniedCounts[:0]
			params.AbortedCounts = params.AbortedCounts[:0]
			params.LatencyMsList = params.LatencyMsList[:0]
			params.BytesInList = params.BytesInList[:0]
			params.BytesOutList = params.BytesOutList[:0]
			params.UsageReportedCounts = params.UsageReportedCounts[:0]
			params.InputTokensList = params.InputTokensList[:0]
			params.OutputTokensList = params.OutputTokensList[:0]
			params.CacheReadTokensList = params.CacheReadTokensList[:0]
			params.CacheWriteTokensList = params.CacheWriteTokensList[:0]
			params.CacheWrite1hTokensList = params.CacheWrite1hTokensList[:0]
			params.ReasoningTokensList = params.ReasoningTokensList[:0]
			params.WebSearchRequestsList = params.WebSearchRequestsList[:0]
			params.CostAmounts = params.CostAmounts[:0]
			params.AttemptCounts = params.AttemptCounts[:0]
			for _, r := range chunk {
				params.Ids = append(params.Ids, ids.New(ids.LLMUsageHourly))
				params.UserIds = append(params.UserIds, r.UserID)
				params.ProjectIds = append(params.ProjectIds, r.ProjectID)
				params.InstanceIds = append(params.InstanceIds, r.InstanceID)
				params.ProviderIds = append(params.ProviderIds, encodeNullableText(r.ProviderID))
				params.Models = append(params.Models, encodeNullableText(r.Model))
				params.ServedModels = append(params.ServedModels, encodeNullableText(r.ServedModel))
				params.RouteGroupIds = append(params.RouteGroupIds, encodeNullableText(r.RouteGroupID))
				params.CostCurrencies = append(params.CostCurrencies, encodeNullableText(r.CostCurrency))
				params.CostBases = append(params.CostBases, encodeNullableText(r.CostBasis))
				params.CostSources = append(params.CostSources, encodeNullableText(r.CostSource))
				params.CostStatuses = append(params.CostStatuses, encodeNullableText(r.CostStatus))
				params.TargetScopes = append(params.TargetScopes, r.TargetScope)
				params.RequestCounts = append(params.RequestCounts, r.RequestCount)
				params.FailedCounts = append(params.FailedCounts, r.FailedCount)
				params.DeniedCounts = append(params.DeniedCounts, r.DeniedCount)
				params.AbortedCounts = append(params.AbortedCounts, r.AbortedCount)
				params.LatencyMsList = append(params.LatencyMsList, r.LatencyMs)
				params.BytesInList = append(params.BytesInList, r.BytesIn)
				params.BytesOutList = append(params.BytesOutList, r.BytesOut)
				params.UsageReportedCounts = append(params.UsageReportedCounts, r.UsageReportedCount)
				params.InputTokensList = append(params.InputTokensList, r.InputTokens)
				params.OutputTokensList = append(params.OutputTokensList, r.OutputTokens)
				params.CacheReadTokensList = append(params.CacheReadTokensList, r.CacheReadTokens)
				params.CacheWriteTokensList = append(params.CacheWriteTokensList, r.CacheWriteTokens)
				params.CacheWrite1hTokensList = append(params.CacheWrite1hTokensList, r.CacheWrite1hTokens)
				params.ReasoningTokensList = append(params.ReasoningTokensList, r.ReasoningTokens)
				params.WebSearchRequestsList = append(params.WebSearchRequestsList, r.WebSearchRequests)
				cost := r.CostAmount
				if !cost.Valid {
					cost = zeroCostNumeric
				}
				params.CostAmounts = append(params.CostAmounts, cost)
				params.AttemptCounts = append(params.AttemptCounts, r.AttemptCount)
			}
			if err := q.InsertModelUsageHourlyBatch(ctx, params); err != nil {
				return err
			}
		}
		n = len(rows)
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("roll up model usage for %s: %w", start.Format(time.RFC3339), err)
	}
	if n > 0 {
		s.logger.DebugContext(ctx, "model usage rolled up", "tenant_id", tenantID, "period_start", start, "records", n)
	}
	return n, nil
}

const maxPlatformPruneBatches = 200

func pruneBatchedLimit(ctx context.Context, s Store, scope store.Scope, maxBatches int, step func(q *sqlc.Queries) (int64, error)) (int64, error) {
	var total int64
	for range maxBatches {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		var n int64
		if err := s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			var err error
			n, err = step(q)
			return err
		}); err != nil {
			return total, err
		}
		total += n
		if n < pruneBatchLimit {
			break
		}
	}
	return total, nil
}

func (s *LLMUsageService) PruneUsage(ctx context.Context, now time.Time) (int64, error) {
	var total int64
	evBefore := ts(now.Add(-UsageEventRetention))
	recBefore := ts(now.Add(-UsageRecordRetention))
	nowTS := ts(now)
	sc := store.Scope{Platform: true}
	steps := []struct {
		name string
		run  func(q *sqlc.Queries) (int64, error)
	}{
		{"events", func(q *sqlc.Queries) (int64, error) { return q.PruneModelUsageEventsPlatform(ctx, evBefore) }},
		{"hourly", func(q *sqlc.Queries) (int64, error) { return q.PruneModelUsageHourlyPlatform(ctx, recBefore) }},
		{"attempts", func(q *sqlc.Queries) (int64, error) { return q.PruneLLMAttemptsPlatform(ctx, evBefore) }},
		{"attempt_usage", func(q *sqlc.Queries) (int64, error) { return q.PruneLLMAttemptUsageEventsPlatform(ctx, evBefore) }},
		{"backend_costs", func(q *sqlc.Queries) (int64, error) { return q.PruneLLMBackendCostsPlatform(ctx, evBefore) }},
		{"continuations", func(q *sqlc.Queries) (int64, error) { return q.PruneModelContinuationBindingsPlatform(ctx, nowTS) }},
		{"payloads", func(q *sqlc.Queries) (int64, error) { return q.PruneExpiredLLMRequestPayloadsPlatform(ctx, nowTS) }},
	}
	for _, step := range steps {
		n, err := pruneBatchedLimit(ctx, s.store, sc, maxPlatformPruneBatches, step.run)
		total += n
		if err != nil {
			return total, fmt.Errorf("prune model usage %s: %w", step.name, err)
		}
	}
	return total, nil
}
