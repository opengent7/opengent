package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// llmUsageRecompute 是汇总时在最近已汇总小时之前额外重算的小时数：覆盖整点附近才提交的事件。
const llmUsageRecompute = time.Hour

// LLMUsageService 是模型请求账本（M6 L 阶段 0，plan-model-gateway-plugins.md §5.4）：Gateway 代换端点每个请求结束后
// 写一条元数据事件，River 选主节点按小时汇总到 llm_usage_hourly。与资源用量（usage_events / usage_records）分开存放。
// 事件只有归属、状态、耗时与字节数，不含正文与请求头值（D-057）；模型网关路径另有路由、账户、模型与 Token（D-076 白名单）。
type LLMUsageService struct {
	store  Store
	logger *slog.Logger
}

// NewLLMUsageService 创建 LLMUsageService。
func NewLLMUsageService(s Store, logger *slog.Logger) *LLMUsageService {
	return &LLMUsageService{store: s, logger: logger}
}

var _ gateway.UsageSink = (*LLMUsageService)(nil)

// RecordModelRequest 实现 gateway.UsageSink：在事件所属租户的作用域内追加一条终态事件。
func (s *LLMUsageService) RecordModelRequest(ctx context.Context, e gateway.ModelRequestEvent) error {
	if e.TenantID == "" || e.ProjectID == "" || e.UserID == "" || e.InstanceID == "" || e.RequestID == "" {
		return errors.New("model request event without attribution")
	}
	if err := domain.ValidateLLMRequest(e.Status, e.ErrorClass, e.Method, e.ProtocolPath, e.TargetScope, e.StatusCode); err != nil {
		return err
	}
	if e.LatencyMS < 0 || e.BytesIn < 0 || e.BytesOut < 0 || e.OccurredAt.IsZero() {
		return domain.ErrInvalidLLMRequest
	}
	if err := domain.ValidateLLMUsage(e.UsageStatus, e.InputTokens, e.OutputTokens, e.CacheReadTokens, e.CacheWriteTokens); err != nil {
		return err
	}
	usage := e.UsageStatus
	if usage == "" {
		usage = domain.LLMUsageUnknown
	}
	// unknown 时 Token 为空（不是 0）
	tokens := func(n int64) pgtype.Int8 { return pgtype.Int8{Int64: n, Valid: usage != domain.LLMUsageUnknown} }
	err := s.store.WithScope(ctx, store.Scope{TenantID: e.TenantID}, func(q *sqlc.Queries) error {
		return q.InsertModelRequest(ctx, sqlc.InsertModelRequestParams{
			RequestID: e.RequestID, TenantID: e.TenantID, ProjectID: e.ProjectID, UserID: e.UserID,
			InstanceID: e.InstanceID, TargetScope: e.TargetScope, ProviderID: optText(e.ProviderID),
			RouteGroupID: optText(e.RouteGroupID), RevisionID: optText(e.RevisionID), AccountID: optText(e.AccountID),
			RequestedModel: optText(e.RequestedModel), ServedModel: optText(e.ServedModel),
			BackendRequestID: optText(e.BackendRequestID), InputTokens: tokens(e.InputTokens),
			OutputTokens: tokens(e.OutputTokens), CacheReadTokens: tokens(e.CacheReadTokens),
			CacheWriteTokens: tokens(e.CacheWriteTokens), UsageStatus: usage, Status: e.Status,
			ErrorClass: e.ErrorClass, Method: e.Method, ProtocolPath: e.ProtocolPath, StatusCode: e.StatusCode,
			LatencyMs: e.LatencyMS, BytesIn: e.BytesIn, BytesOut: e.BytesOut, ClientAborted: e.ClientAborted,
			OccurredAt: ts(e.OccurredAt.UTC()),
		})
	})
	if err != nil {
		return fmt.Errorf("record model request %s: %w", e.RequestID, err)
	}
	return nil
}

// RollupUsage 汇总各租户 now 之前的完整小时：从租户最近已汇总小时的前一小时开始重算（首次汇总从保留期起点开始），
// 只处理有事件的小时。汇总是幂等的（同一小时重跑覆盖，不放大）。由 River 的选主节点周期执行。
func (s *LLMUsageService) RollupUsage(ctx context.Context, now time.Time) error {
	current := now.UTC().Truncate(time.Hour)
	// 保留期起点向后取整：部分事件已被清理的小时不再重算，以免把历史合计改小。
	floor := now.UTC().Add(-UsageEventRetention).Truncate(time.Hour).Add(time.Hour)
	tenants, err := s.tenants(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, tenantID := range tenants {
		if err := s.rollupTenant(ctx, tenantID, floor, current); err != nil {
			errs = append(errs, fmt.Errorf("roll up model usage for tenant %s: %w", tenantID, err))
		}
	}
	return errors.Join(errs...)
}

func (s *LLMUsageService) rollupTenant(ctx context.Context, tenantID string, floor, until time.Time) error {
	var periods []pgtype.Timestamptz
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
		return err
	})
	if err != nil {
		return err
	}
	for _, p := range periods {
		if _, err := s.RollupPeriod(ctx, tenantID, p.Time); err != nil {
			return err
		}
	}
	return nil
}

// RollupPeriod 重算租户从 start 开始的一小时，返回写入的汇总行数。
func (s *LLMUsageService) RollupPeriod(ctx context.Context, tenantID string, start time.Time) (int, error) {
	start = start.UTC().Truncate(time.Hour)
	var n int
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		rows, err := q.ModelUsageForPeriod(ctx, sqlc.ModelUsageForPeriodParams{
			TenantID: tenantID, PeriodStart: ts(start), PeriodEnd: ts(start.Add(time.Hour)),
		})
		if err != nil {
			return err
		}
		for _, r := range rows {
			if err := q.UpsertModelUsageHourly(ctx, sqlc.UpsertModelUsageHourlyParams{
				ID: ids.New(ids.LLMUsageHourly), TenantID: tenantID, UserID: r.UserID, ProjectID: r.ProjectID,
				InstanceID: r.InstanceID, ProviderID: r.ProviderID, Model: r.Model, TargetScope: r.TargetScope,
				PeriodStart: ts(start), RequestCount: r.RequestCount, FailedCount: r.FailedCount,
				DeniedCount: r.DeniedCount, AbortedCount: r.AbortedCount, LatencyMs: r.LatencyMs,
				BytesIn: r.BytesIn, BytesOut: r.BytesOut, UsageReportedCount: r.UsageReportedCount,
				InputTokens: r.InputTokens, OutputTokens: r.OutputTokens, CacheReadTokens: r.CacheReadTokens,
				CacheWriteTokens: r.CacheWriteTokens,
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

// PruneUsage 删除超过保留期的模型请求事件（30 天）与小时汇总（13 个月），返回删除的行数。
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
			n = a + b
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
