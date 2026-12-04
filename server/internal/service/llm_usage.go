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
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// llmUsageRecompute 是汇总时在最近已汇总小时之前额外重算的小时数：覆盖整点附近才提交的事件。
const llmUsageRecompute = time.Hour

// LLMAttemptUnknownAfter 是默认的模型网关尝试未知阈值。
const LLMAttemptUnknownAfter = time.Hour

// LLMUsageService 是模型请求账本（M6 L 阶段 0，plan-model-gateway-plugins.md §5.4）：Gateway 代换端点每个请求结束后
// 写一条元数据事件，River 选主节点按小时汇总到 llm_usage_hourly。与资源用量（usage_events / usage_records）分开存放。
// 事件只有归属、状态、耗时与字节数，不含正文与请求头值（D-057）；模型网关路径另有路由、账户、模型与 Token（D-076 白名单）。
type LLMUsageService struct {
	store               Store
	logger              *slog.Logger
	audit               *audit.Recorder
	attemptUnknownAfter time.Duration
}

// NewLLMUsageService 创建 LLMUsageService。
func NewLLMUsageService(s Store, logger *slog.Logger) *LLMUsageService {
	return NewLLMUsageServiceWithUnknownAfter(s, logger, LLMAttemptUnknownAfter)
}

// NewLLMUsageServiceWithUnknownAfter 创建带有可配置尝试未知阈值的 LLM 用量服务。
func NewLLMUsageServiceWithUnknownAfter(s Store, logger *slog.Logger, after time.Duration) *LLMUsageService {
	if after <= 0 {
		after = LLMAttemptUnknownAfter
	}
	return &LLMUsageService{store: s, logger: logger, attemptUnknownAfter: after}
}

var (
	_ gateway.UsageSink       = (*LLMUsageService)(nil)
	_ gateway.AttemptRecorder = (*LLMUsageService)(nil)
)

// StartAttempt 实现 gateway.AttemptRecorder：在尝试所属租户的作用域内写入一条 dispatching 记录（调用上游之前）。外部连接的
// 尝试没有 OpenGent 账户，account_id 写为空字符串。
func (s *LLMUsageService) StartAttempt(ctx context.Context, a gateway.ModelAttempt) error {
	callerKind, ok := llmCallerKind(a.CallerKind, a.InstanceID, a.VirtualKeyID)
	if !ok || a.TenantID == "" || a.ProjectID == "" || a.UserID == "" || a.RequestID == "" || a.AttemptID == "" ||
		a.RouteGroupID == "" || a.RevisionID == "" || a.ProviderID == "" || a.RequestedModel == "" ||
		a.AttemptNo < 1 || a.AttemptNo > math.MaxInt32 || a.StartedAt.IsZero() ||
		(a.TargetScope != domain.LLMTargetTenant && a.TargetScope != domain.LLMTargetPlatform) {
		return domain.ErrInvalidLLMRequest
	}
	err := s.store.WithScope(ctx, store.Scope{TenantID: a.TenantID}, func(q *sqlc.Queries) error {
		return q.StartLLMAttempt(ctx, sqlc.StartLLMAttemptParams{
			AttemptID: a.AttemptID, TenantID: a.TenantID, RequestID: a.RequestID, AttemptNo: int32(a.AttemptNo), //nolint:gosec // 上面已校验 1..MaxInt32
			ProjectID: a.ProjectID, UserID: a.UserID, InstanceID: a.InstanceID, CallerKind: callerKind,
			VirtualKeyID: optText(a.VirtualKeyID), TargetScope: a.TargetScope,
			RouteGroupID: a.RouteGroupID, RevisionID: a.RevisionID, ProviderID: a.ProviderID, AccountID: a.AccountID,
			RequestedModel: a.RequestedModel, StartedAt: ts(a.StartedAt.UTC()), Continuation: a.Continuation,
		})
	})
	if err != nil {
		return fmt.Errorf("start model attempt %s: %w", a.AttemptID, err)
	}
	return nil
}

// FinishAttempt 实现 gateway.AttemptRecorder：把尝试改为终态。已是终态（或已被清理）的尝试不改写，不报错。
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
		if err := domain.ValidateLLMUsage(u.UsageStatus, u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens, u.WebSearchRequests); err != nil {
			return err
		}
	}
	return domain.ValidateLLMAttemptResult(r.Status, r.ErrorClass, r.StatusCode, r.LatencyMS, r.FirstByteMS)
}

// finishAttempt 写入尝试的终态；尝试被失败切换替换（r.Usage 不为空）时在同一事务中写入它的尝试用量事件（归属从尝试记录复制），
// 重复写入（重试）按 (tenant_id, request_id, attempt_id) 忽略。事件落在汇总不会自动重算的小时时标记该小时（跨小时更正）。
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
	cost, err := estimateCost(u.Price, usage, domain.LLMTokens{
		Input: u.InputTokens, Output: u.OutputTokens, CacheRead: u.CacheReadTokens, CacheWrite: u.CacheWriteTokens,
	})
	if err != nil {
		return err
	}
	at := r.FinishedAt.UTC()
	n, err := q.InsertLLMAttemptUsage(ctx, sqlc.InsertLLMAttemptUsageParams{
		TenantID: r.TenantID, RequestID: r.RequestID, AttemptID: r.AttemptID, ServedModel: optText(u.ServedModel),
		Status: r.Status, ErrorClass: r.ErrorClass, UsageStatus: usage, InputTokens: tokens(u.InputTokens),
		OutputTokens: tokens(u.OutputTokens), CacheReadTokens: tokens(u.CacheReadTokens), CacheWriteTokens: tokens(u.CacheWriteTokens),
		WebSearchRequests: tokens(u.WebSearchRequests),
		PriceSnapshot:     cost.snapshot, CostAmount: cost.amount, CostCurrency: optText(cost.Currency),
		CostStatus: optText(cost.Status), CostSource: optText(cost.Source), OccurredAt: ts(at),
	})
	if err != nil || n == 0 {
		return err
	}
	return markLateHour(ctx, q, r.TenantID, at)
}

// markLateHour 标记账本行所在的小时：只有它早于汇总自动重算的范围（数据库时间两小时之前开始的小时）时才写入标记，汇总任务随后
// 重算（保留期之外的只报告、不改写）。与账本行同一事务。
func markLateHour(ctx context.Context, q *sqlc.Queries, tenantID string, at time.Time) error {
	return q.MarkLateModelUsageHour(ctx, sqlc.MarkLateModelUsageHourParams{TenantID: tenantID, PeriodStart: ts(at.UTC().Truncate(time.Hour))})
}

// llmCallerKind 校验账本的调用方：实例调用（caller_kind 为空或 instance）必须有实例、不能有虚拟 Key；虚拟 Key 调用必须有
// Key（实例可选，没有绑定时为空字符串）。
func llmCallerKind(kind, instanceID, virtualKeyID string) (string, bool) {
	switch kind {
	case "", domain.LLMCallerInstance:
		return domain.LLMCallerInstance, instanceID != "" && virtualKeyID == ""
	case domain.LLMCallerVirtualKey:
		return kind, virtualKeyID != ""
	}
	return "", false
}

// MarkUnknownAttempts 把各租户开始早于 now - attempt_unknown_after 仍为 dispatching 的尝试标为 unknown（崩溃恢复，
// plan §5.4：无法确认结果的尝试待对账，不自动重放），返回标记的条数。由用量汇总的 River 周期任务执行（启动时也执行一次）。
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

// RecordModelRequest 实现 gateway.UsageSink：在事件所属租户的作用域内追加一条终态事件。
func (s *LLMUsageService) RecordModelRequest(ctx context.Context, e gateway.ModelRequestEvent) error {
	callerKind, ok := llmCallerKind(e.CallerKind, e.InstanceID, e.VirtualKeyID)
	if !ok || e.TenantID == "" || e.ProjectID == "" || e.UserID == "" || e.RequestID == "" {
		return errors.New("model request event without attribution")
	}
	if err := domain.ValidateLLMRequest(e.Status, e.ErrorClass, e.Method, e.ProtocolPath, e.TargetScope, e.StatusCode); err != nil {
		return err
	}
	if e.LatencyMS < 0 || e.BytesIn < 0 || e.BytesOut < 0 || e.OccurredAt.IsZero() || e.FirstByteMS < 0 ||
		(!e.HasFirstByte && e.FirstByteMS != 0) || !domain.ValidLLMClientProtocol(e.ClientProtocol) {
		return domain.ErrInvalidLLMRequest
	}
	if err := domain.ValidateLLMUsage(e.UsageStatus, e.InputTokens, e.OutputTokens, e.CacheReadTokens, e.CacheWriteTokens, e.WebSearchRequests); err != nil {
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
	// 最后一条尝试的终态与请求终态事件同一事务提交（plan §5.4）。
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
			CacheWriteTokens: tokens(e.CacheWriteTokens), WebSearchRequests: tokens(e.WebSearchRequests),
			UsageStatus: usage, Status: e.Status,
			ErrorClass: e.ErrorClass, Method: e.Method, ProtocolPath: e.ProtocolPath, StatusCode: e.StatusCode,
			LatencyMs: e.LatencyMS, BytesIn: e.BytesIn, BytesOut: e.BytesOut, ClientAborted: e.ClientAborted,
			PriceSnapshot: cost.snapshot, CostAmount: cost.amount, CostCurrency: optText(cost.Currency),
			CostStatus: optText(cost.Status), CostSource: optText(cost.Source), OccurredAt: ts(e.OccurredAt.UTC()),
			FirstByteMs:    pgtype.Int8{Int64: e.FirstByteMS, Valid: e.HasFirstByte},
			ClientProtocol: optText(e.ClientProtocol),
		})
		if err != nil || n == 0 {
			return err
		}
		return markLateHour(ctx, q, e.TenantID, e.OccurredAt)
	})
	if err != nil {
		return fmt.Errorf("record model request %s: %w", e.RequestID, err)
	}
	return nil
}

// eventCost 是一条终态事件的费用列。
type eventCost struct {
	domain.LLMCost
	snapshot []byte
	amount   pgtype.Numeric
}

// llmCost 估算终态事件的费用（M6 L 阶段 3）：模型网关路径（有路由组）的请求按最后一条尝试所用目录条目的价格快照估算
// （domain.EstimateLLMCost），没有价格或没有报告用量时为 unpriced（金额为空）；代换路径不计费，费用列都为空。价格快照
// 随事件保存（含目录条目 ID），看板不追溯修改历史价格。
func llmCost(e gateway.ModelRequestEvent, usage string) (eventCost, error) {
	if e.RouteGroupID == "" {
		return eventCost{}, nil
	}
	return estimateCost(e.Price, usage, domain.LLMTokens{
		Input: e.InputTokens, Output: e.OutputTokens, CacheRead: e.CacheReadTokens, CacheWrite: e.CacheWriteTokens,
	})
}

// estimateCost 按价格快照估算一组 Token 的费用（终态事件与尝试用量事件共用），并带上要保存的价格快照（含目录条目 ID）。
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

// RollupUsage 汇总各租户 now 之前的完整小时：从租户最近已汇总小时的前一小时开始重算（首次汇总从保留期起点开始），
// 只处理有事件的小时。汇总是幂等的（同一小时重跑覆盖，不放大）。由 River 的选主节点周期执行。
//
// 汇总之前先把陈旧的 dispatching 尝试标为 unknown（MarkUnknownAttempts，同一个周期任务）。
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

// rollupTenant 重算租户最近的小时，以及被跨小时更正标记的小时（llm_usage_rollup_marks）：账本行落在已汇总的旧小时时由写入方标记。
// 保留期之内的标记小时整体重算；保留期起点之前的标记（原始事件已部分清理，重算会把合计改小）只记 Warn 报告差异并删除标记，
// 不改写小时汇总（plan §5.4：窗口外只报告差异）。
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

// dropOutsideWindowMark 处理保留期之外的跨小时更正标记：不重算该小时（原始事件已部分清理），记 Warn 报告差异并删除标记。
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

// RollupPeriod 重算租户从 start 开始的一小时，返回写入的汇总行数。
func (s *LLMUsageService) RollupPeriod(ctx context.Context, tenantID string, start time.Time) (int, error) {
	start = start.UTC().Truncate(time.Hour)
	var n int
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		// 先删除跨小时更正的标记再读取事件：并发写入的标记持有行锁，删除会等它提交，之后的读取就包含那次写入；删除之后才写入的
		// 标记留到下一次汇总。
		if _, err := q.DeleteModelUsageRollupMark(ctx, sqlc.DeleteModelUsageRollupMarkParams{TenantID: tenantID, PeriodStart: ts(start)}); err != nil {
			return err
		}
		rows, err := q.ModelUsageForPeriod(ctx, sqlc.ModelUsageForPeriodParams{
			TenantID: tenantID, PeriodStart: ts(start), PeriodEnd: ts(start.Add(time.Hour)),
		})
		if err != nil {
			return err
		}
		// 整小时替换：删除该小时的全部汇总行后写入新的合计（同一事务），重跑与维度变化都不会放大或留下旧行。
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
				CacheWriteTokens: r.CacheWriteTokens, WebSearchRequests: r.WebSearchRequests,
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

// PruneUsage 删除超过保留期的模型请求事件、尝试用量事件与尝试记录（30 天）、小时汇总（13 个月）与已过期的 continuation 绑定，返回删除的行数。
func (s *LLMUsageService) PruneUsage(ctx context.Context, now time.Time) (int64, error) {
	tenants, err := s.tenants(ctx)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, tenantID := range tenants {
		var n int64
		err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
			a, err := q.PruneModelUsageEvents(ctx, sqlc.PruneModelUsageEventsParams{TenantID: tenantID, Before: ts(now.Add(-UsageEventRetention))})
			if err != nil {
				return err
			}
			b, err := q.PruneModelUsageHourly(ctx, sqlc.PruneModelUsageHourlyParams{TenantID: tenantID, Before: ts(now.Add(-UsageRecordRetention))})
			if err != nil {
				return err
			}
			c, err := q.PruneLLMAttempts(ctx, sqlc.PruneLLMAttemptsParams{TenantID: tenantID, Before: ts(now.Add(-UsageEventRetention))})
			if err != nil {
				return err
			}
			au, err := q.PruneLLMAttemptUsageEvents(ctx, sqlc.PruneLLMAttemptUsageEventsParams{TenantID: tenantID, Before: ts(now.Add(-UsageEventRetention))})
			if err != nil {
				return err
			}
			c += au
			// 后端实际费用（第 202 项）与尝试记录同样保留 30 天
			bc, err := q.PruneLLMBackendCosts(ctx, sqlc.PruneLLMBackendCostsParams{TenantID: tenantID, Before: ts(now.Add(-UsageEventRetention))})
			if err != nil {
				return err
			}
			c += bc
			// continuation 绑定过期即删除（Gateway 查询时也按失效时间判断，这里只回收存储）
			d, err := q.PruneModelContinuationBindings(ctx, sqlc.PruneModelContinuationBindingsParams{TenantID: tenantID, Before: ts(now)})
			n = a + b + c + d
			return err
		})
		if err != nil {
			return total, fmt.Errorf("prune model usage for tenant %s: %w", tenantID, err)
		}
		total += n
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
