package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 模型供应商测试结果的保存与定期自动测试（产品负责人 2026-10-25，第 233 项）：默认关闭，测试结果只在 `:test` 的响应中返回。
// 租户管理员开启 tenants.model_provider_auto_test 后，结果（是否成功、失败分类、耗时与时间，不含上游正文、地址与 Key）保存在
// 供应商上，周期任务按 autoTestInterval 经 Gateway 自动测试。

// DefaultModelProviderTestInterval 是自动测试的默认间隔（部署配置 model_providers.auto_test_interval）。
const DefaultModelProviderTestInterval = 6 * time.Hour

// modelProviderTestBatch 是一次周期任务最多测试的供应商数，其余的留给下一个周期。
const modelProviderTestBatch = 50

// ModelProviderSettings 是租户的模型供应商设置。
type ModelProviderSettings struct {
	AutoTest         bool
	AutoTestInterval time.Duration
}

// WithAutoTest 设置自动测试的间隔与日志（应用组装时注入）；interval 不大于 0 时取默认值。
func (s *ModelProviderService) WithAutoTest(interval time.Duration, logger *slog.Logger) *ModelProviderService {
	s.testInterval, s.logger = interval, logger
	return s
}

func (s *ModelProviderService) autoTestInterval() time.Duration {
	if s.testInterval <= 0 {
		return DefaultModelProviderTestInterval
	}
	return s.testInterval
}

// GetSettings 返回当前租户的模型供应商设置（租户管理员）。
func (s *ModelProviderService) GetSettings(ctx context.Context) (ModelProviderSettings, error) {
	out := ModelProviderSettings{AutoTestInterval: s.autoTestInterval()}
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		t, err := q.GetTenant(ctx, tenantID)
		out.AutoTest = t.ModelProviderAutoTest
		return err
	})
	return out, err
}

// UpdateSettings 修改当前租户的模型供应商设置（租户管理员），写审计 updateModelProviderSettings。关闭时清除本租户全部测试结果。
func (s *ModelProviderService) UpdateSettings(ctx context.Context, autoTest bool) (ModelProviderSettings, error) {
	out := ModelProviderSettings{AutoTest: autoTest, AutoTestInterval: s.autoTestInterval()}
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		t, err := q.GetTenant(ctx, tenantID)
		if err != nil {
			return err
		}
		if err := q.SetTenantModelProviderAutoTest(ctx, sqlc.SetTenantModelProviderAutoTestParams{ID: tenantID, ModelProviderAutoTest: autoTest}); err != nil {
			return err
		}
		if !autoTest {
			if err := q.ClearModelProviderTests(ctx, tenantID); err != nil {
				return err
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelProviderSettings", ResourceType: "tenant", ResourceID: tenantID,
			Params: map[string]any{"auto_test": autoTest, "previous": t.ModelProviderAutoTest},
		})
	})
	return out, err
}

// recordTest 在租户开启了 model_provider_auto_test 时保存测试结果（在调用方的租户作用域内）；关闭时什么也不做。
func recordTest(ctx context.Context, q *sqlc.Queries, tenantID, id string, res gateway.ConnectionTestResult, automatic bool) error {
	t, err := q.GetTenant(ctx, tenantID)
	if err != nil || !t.ModelProviderAutoTest {
		return err
	}
	at := res.CheckedAt
	if at.IsZero() {
		at = time.Now()
	}
	errorClass := ""
	if !res.OK {
		errorClass = res.ErrorClass
	}
	_, err = q.RecordModelProviderTest(ctx, sqlc.RecordModelProviderTestParams{
		TenantID: tenantID, ID: id, Ok: pgtype.Bool{Bool: res.OK, Valid: true}, ErrorClass: errorClass,
		LatencyMs: res.LatencyMS, Automatic: automatic, TestedAt: pgtype.Timestamptz{Time: at.UTC(), Valid: true},
	})
	return err
}

// SweepModelProviderTests 自动测试到期的供应商（River 周期任务）：只挑选开启了 model_provider_auto_test 的有效租户，从未测试或
// 上次测试早于间隔的供应商。没有配置 Gateway 时什么也不做。Gateway 不可达时结束本轮，保存结果失败时继续测试下一个供应商；
// 这些失败只记录日志，调用方取消则返回取消错误。自动测试不写审计。
func (s *ModelProviderService) SweepModelProviderTests(ctx context.Context, now time.Time) error {
	if s.tester == nil {
		return nil
	}
	var due []sqlc.ListDueModelProviderTestsRow
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		due, err = q.ListDueModelProviderTests(ctx, sqlc.ListDueModelProviderTestsParams{
			DueBefore: pgtype.Timestamptz{Time: now.Add(-s.autoTestInterval()).UTC(), Valid: true}, PageLimit: modelProviderTestBatch,
		})
		return err
	}); err != nil {
		return fmt.Errorf("list due model provider tests: %w", err)
	}
	for _, d := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		res, err := s.tester.TestModelProvider(ctx, d.TenantID, d.ID)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch {
		case errors.Is(err, gateway.ErrModelProviderNotFound):
			continue // 刚被删除
		case err != nil:
			// Gateway 不可达不代表供应商不可用：不写结果，下一个周期再试。
			s.log().WarnContext(ctx, "model provider auto test: gateway unavailable", "tenant_id", d.TenantID, "provider_id", d.ID, "error", err)
			return nil
		}
		if err := s.store.WithScope(ctx, store.Scope{TenantID: d.TenantID}, func(q *sqlc.Queries) error {
			return recordTest(ctx, q, d.TenantID, d.ID, res, true)
		}); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.log().WarnContext(ctx, "model provider auto test: record result", "tenant_id", d.TenantID, "provider_id", d.ID, "error", err)
			continue
		}
		s.log().InfoContext(ctx, "model provider auto test", "tenant_id", d.TenantID, "provider_id", d.ID,
			"ok", res.OK, "error_class", res.ErrorClass, "latency_ms", res.LatencyMS)
	}
	return nil
}

func (s *ModelProviderService) log() *slog.Logger {
	if s.logger == nil {
		return slog.Default()
	}
	return s.logger
}
