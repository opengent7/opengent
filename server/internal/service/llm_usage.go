package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"time"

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

const llmUsageRecompute = time.Hour

const LLMAttemptUnknownAfter = time.Hour

// 仅记录元数据白名单字段，严禁含正文与请求头值。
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
	err := s.store.WithScope(ctx, store.Scope{TenantID: r.TenantID}, func(q *sqlc.Queries) error {
		return finishAttempt(ctx, q, r)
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

// 失败切换中带用量的被替换尝试同事务记账（幂等去重），跨已汇总小时则标记重算。
func finishAttempt(ctx context.Context, q *sqlc.Queries, r gateway.ModelAttemptResult) error {
	if _, err := q.FinishLLMAttempt(ctx, sqlc.FinishLLMAttemptParams{
		TenantID: r.TenantID, RequestID: r.RequestID, AttemptID: r.AttemptID, Status: r.Status,
		ErrorClass: optText(r.ErrorClass), StatusCode: pgtype.Int4{Int32: r.StatusCode, Valid: r.StatusCode != 0},
		Wrote: r.Wrote, FirstByteMs: pgtype.Int8{Int64: r.FirstByteMS, Valid: r.Wrote},
		LatencyMs: pgtype.Int8{Int64: r.LatencyMS, Valid: true}, FinishedAt: ts(r.FinishedAt.UTC()),
		BackendTraceID: optText(modelgateway.CleanTraceID(r.BackendTraceID)),
	}); err != nil {
		return err
	}
	u := r.Usage
	if u == nil {
		return nil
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
		return err
	}
	at := r.FinishedAt.UTC()
	n, err := q.InsertLLMAttemptUsage(ctx, sqlc.InsertLLMAttemptUsageParams{
		TenantID: r.TenantID, RequestID: r.RequestID, AttemptID: r.AttemptID, ServedModel: optText(u.ServedModel),
		Status: r.Status, ErrorClass: r.ErrorClass, UsageStatus: usage, InputTokens: tokens(u.InputTokens),
		OutputTokens: tokens(u.OutputTokens), CacheReadTokens: tokens(u.CacheReadTokens), CacheWriteTokens: tokens(u.CacheWriteTokens),
		CacheWrite1hTokens: tokens(u.CacheWrite1hTokens), ReasoningTokens: tokens(u.ReasoningTokens),
		WebSearchRequests: tokens(u.WebSearchRequests),
		PriceSnapshot:     cost.snapshot, CostAmount: cost.amount, CostCurrency: optText(cost.Currency),
		CostStatus: optText(cost.Status), CostSource: optText(cost.Source), OccurredAt: ts(at),
	})
	if err != nil || n == 0 {
		return err
	}
	return markLateHour(ctx, q, r.TenantID, at)
}

// 须与账本写入在同一事务内调用（仅事件早于 2h 自动重算窗口时标记）。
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

// 崩溃恢复：将超时仍为 dispatching 的尝试标为 unknown（待对账，不自动重放）。
func (s *LLMUsageService) MarkUnknownAttempts(ctx context.Context, now time.Time) (int64, error) {
	tenants, err := s.tenants(ctx)
	if err != nil {
		return 0, err
	}
	before := ts(now.UTC().Add(-s.attemptUnknownAfter))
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
		if n > 0 {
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
	if a := e.FinalAttempt; a != nil {
		if a.TenantID != e.TenantID || a.RequestID != e.RequestID {
			return domain.ErrInvalidLLMRequest
		}
		if err := validAttemptResult(*a); err != nil {
			return err
		}
		attemptID = a.AttemptID
	}
	usage := e.UsageStatus
	if usage == "" {
		usage = domain.LLMUsageUnknown
	}
	// unknown 时 Token 为空（不是 0）
	tokens := func(n int64) pgtype.Int8 { return pgtype.Int8{Int64: n, Valid: usage != domain.LLMUsageUnknown} }
	cost, err := llmCost(e, usage)
	if err != nil {
		return err
	}
	var inserted bool
	err = s.store.WithScope(ctx, store.Scope{TenantID: e.TenantID}, func(q *sqlc.Queries) error {
		if e.FinalAttempt != nil {
			if err := finishAttempt(ctx, q, *e.FinalAttempt); err != nil {
				return err
			}
		}
		n, err := q.InsertModelRequest(ctx, sqlc.InsertModelRequestParams{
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
		})
		if err != nil || n == 0 {
			return err
		}
		inserted = true
		return markLateHour(ctx, q, e.TenantID, e.OccurredAt)
	})
	if err != nil {
		return fmt.Errorf("record model request %s: %w", e.RequestID, err)
	}
	// Persist optional D-129 body/PII/error preview in an independent transaction so payload failures never roll back billing.
	// 写库前持平台/租户留存共享锁并复核当前开关与策略代次，拒绝跨关闸（含关后重开）窗口的在途请求回写历史正文（D-142）。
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
			// 仅在留存校验事务提交成功后才允许向 OTLP 附加正文预览。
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

// 价格快照随事件落库（不追溯历史价格）；代换路径不计费；原生订阅账户记 cost_status='subscription'。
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
	// 保留期起点向后取整：部分事件已被清理的小时不再重算，以免把历史合计改小。
	floor := now.UTC().Add(-UsageEventRetention).Truncate(time.Hour).Add(time.Hour)
	tenants, err := s.tenants(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, tenantID := range tenants {
		if err := s.rollupTenant(ctx, tenantID, floor, current); err != nil {
			errs = append(errs, fmt.Errorf("roll up model usage for tenant %s: %w", tenantID, err))
		}
	}
	return errors.Join(errs...)
}

func (s *LLMUsageService) rollupTenant(ctx context.Context, tenantID string, floor, until time.Time) error {
	var periods, marks []pgtype.Timestamptz
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		latest, err := q.LatestModelUsageHour(ctx, tenantID)
		if err != nil {
			return err
		}
		since := floor
		if latest.Valid {
			if t := latest.Time.UTC().Add(-llmUsageRecompute); t.After(since) {
				since = t
			}
		}
		periods, err = q.ListModelUsagePeriods(ctx, sqlc.ListModelUsagePeriodsParams{TenantID: tenantID, Since: ts(since), Until: ts(until)})
		if err != nil {
			return err
		}
		marks, err = q.ListModelUsageRollupMarks(ctx, sqlc.ListModelUsageRollupMarksParams{TenantID: tenantID, Until: ts(until)})
		return err
	})
	if err != nil {
		return err
	}
	hours := make([]time.Time, 0, len(periods)+len(marks))
	for _, p := range periods {
		hours = append(hours, p.Time.UTC())
	}
	for _, m := range marks {
		start := m.Time.UTC()
		if !start.Before(floor) {
			hours = append(hours, start)
			continue
		}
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

func (s *LLMUsageService) RollupPeriod(ctx context.Context, tenantID string, start time.Time) (int, error) {
	start = start.UTC().Truncate(time.Hour)
	var n int
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		// 先删标记再读事件：并发写标记持行锁会阻塞删除直至提交，确保本次读到该写入，之后的新标记留待下轮。
		if _, err := q.DeleteModelUsageRollupMark(ctx, sqlc.DeleteModelUsageRollupMarkParams{TenantID: tenantID, PeriodStart: ts(start)}); err != nil {
			return err
		}
		rows, err := q.ModelUsageForPeriod(ctx, sqlc.ModelUsageForPeriodParams{
			TenantID: tenantID, PeriodStart: ts(start), PeriodEnd: ts(start.Add(time.Hour)),
		})
		if err != nil {
			return err
		}
		// 同事务删整小时后重写，防止重跑或维度变化残留旧行。
		if _, err := q.DeleteModelUsageHour(ctx, sqlc.DeleteModelUsageHourParams{TenantID: tenantID, PeriodStart: ts(start)}); err != nil {
			return err
		}
		for _, r := range rows {
			if err := q.InsertModelUsageHourly(ctx, sqlc.InsertModelUsageHourlyParams{
				ID: ids.New(ids.LLMUsageHourly), TenantID: tenantID, UserID: r.UserID, ProjectID: r.ProjectID,
				InstanceID: r.InstanceID, ProviderID: r.ProviderID, Model: r.Model, RouteGroupID: r.RouteGroupID,
				ServedModel:  r.ServedModel,
				CostCurrency: r.CostCurrency, CostBasis: r.CostBasis, CostSource: r.CostSource, CostStatus: r.CostStatus,
				TargetScope: r.TargetScope, PeriodStart: ts(start), RequestCount: r.RequestCount, FailedCount: r.FailedCount,
				DeniedCount: r.DeniedCount, AbortedCount: r.AbortedCount, LatencyMs: r.LatencyMs,
				BytesIn: r.BytesIn, BytesOut: r.BytesOut, UsageReportedCount: r.UsageReportedCount,
				InputTokens: r.InputTokens, OutputTokens: r.OutputTokens, CacheReadTokens: r.CacheReadTokens,
				CacheWriteTokens: r.CacheWriteTokens, CacheWrite1hTokens: r.CacheWrite1hTokens,
				ReasoningTokens: r.ReasoningTokens, WebSearchRequests: r.WebSearchRequests,
				CostAmount: r.CostAmount, AttemptCount: r.AttemptCount,
			}); err != nil {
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

func (s *LLMUsageService) PruneUsage(ctx context.Context, now time.Time) (int64, error) {
	tenants, err := s.tenants(ctx)
	if err != nil {
		return 0, err
	}
	var total int64
	evBefore := ts(now.Add(-UsageEventRetention))
	recBefore := ts(now.Add(-UsageRecordRetention))
	nowTS := ts(now)
	for _, tenantID := range tenants {
		sc := store.Scope{TenantID: tenantID}
		steps := []func(q *sqlc.Queries) (int64, error){
			func(q *sqlc.Queries) (int64, error) {
				return q.PruneModelUsageEvents(ctx, sqlc.PruneModelUsageEventsParams{TenantID: tenantID, Before: evBefore})
			},
			func(q *sqlc.Queries) (int64, error) {
				return q.PruneModelUsageHourly(ctx, sqlc.PruneModelUsageHourlyParams{TenantID: tenantID, Before: recBefore})
			},
			func(q *sqlc.Queries) (int64, error) {
				return q.PruneLLMAttempts(ctx, sqlc.PruneLLMAttemptsParams{TenantID: tenantID, Before: evBefore})
			},
			func(q *sqlc.Queries) (int64, error) {
				return q.PruneLLMAttemptUsageEvents(ctx, sqlc.PruneLLMAttemptUsageEventsParams{TenantID: tenantID, Before: evBefore})
			},
			func(q *sqlc.Queries) (int64, error) {
				return q.PruneLLMBackendCosts(ctx, sqlc.PruneLLMBackendCostsParams{TenantID: tenantID, Before: evBefore})
			},
			func(q *sqlc.Queries) (int64, error) {
				return q.PruneModelContinuationBindings(ctx, sqlc.PruneModelContinuationBindingsParams{TenantID: tenantID, Before: nowTS})
			},
			func(q *sqlc.Queries) (int64, error) {
				return q.PruneExpiredLLMRequestPayloads(ctx, sqlc.PruneExpiredLLMRequestPayloadsParams{TenantID: tenantID, Now: nowTS})
			},
		}
		for _, step := range steps {
			n, err := pruneBatched(ctx, s.store, sc, step)
			total += n
			if err != nil {
				return total, fmt.Errorf("prune model usage for tenant %s: %w", tenantID, err)
			}
		}
	}
	return total, nil
}

func (s *LLMUsageService) tenants(ctx context.Context) ([]string, error) {
	var tenants []string
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		tenants, err = q.ListModelUsageTenants(ctx)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list tenants for model usage: %w", err)
	}
	return tenants, nil
}
