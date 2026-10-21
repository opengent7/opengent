//go:build integration

// 模型请求账本（M6 L 阶段 0，plan-model-gateway-plugins.md §9 PR 2）：跨租户读写被 RLS 拒绝、小时汇总幂等、
// 保留期清理边界（原始事件 30 天、小时汇总 13 个月，时间由调用方注入）。
package test

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var llmTenantSeq int

// llmTenants 创建 n 个只有租户行的租户（账本表除租户外没有外键）。
func llmTenants(t *testing.T, n int) []string {
	t.Helper()
	ctx := context.Background()
	out := make([]string, n)
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		for i := range out {
			llmTenantSeq++
			out[i] = ids.New(ids.Tenant)
			slug := fmt.Sprintf("llm-%d-%s", llmTenantSeq, strings.ToLower(out[i][len(out[i])-6:]))
			if _, err := q.CreateTenant(ctx, sqlc.CreateTenantParams{
				ID: out[i], Name: slug, Slug: slug, PlanID: "pln_default", DefaultLocale: "zh-CN", DefaultTimezone: "Asia/Shanghai",
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func llmEvent(tenantID, provider, status, errorClass string, at time.Time) gateway.ModelRequestEvent {
	code := int32(200)
	if status != "succeeded" {
		code = 503
	}
	return gateway.ModelRequestEvent{
		RequestID: ids.New(ids.ModelRequest), TenantID: tenantID, ProjectID: "prj_llm", UserID: "usr_llm", InstanceID: "ins_llm",
		TargetScope: "tenant", ProviderID: provider, Status: status, ErrorClass: errorClass, Method: "POST",
		ProtocolPath: "messages", StatusCode: code, LatencyMS: 100, BytesIn: 10, BytesOut: 20, OccurredAt: at,
	}
}

type llmHourly struct {
	period                                       time.Time
	provider                                     string
	requests, failed, denied, aborted, latencyMS int64
}

func llmHourlyRows(t *testing.T, tenantID string) []llmHourly {
	t.Helper()
	ctx := context.Background()
	var out []llmHourly
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT period_start, coalesce(provider_id, ''), request_count, failed_count, denied_count,
			aborted_count, latency_ms FROM llm_usage_hourly WHERE tenant_id = $1 ORDER BY period_start, provider_id NULLS FIRST`, tenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h llmHourly
			if err := rows.Scan(&h.period, &h.provider, &h.requests, &h.failed, &h.denied, &h.aborted, &h.latencyMS); err != nil {
				return err
			}
			h.period = h.period.UTC()
			out = append(out, h)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func llmCount(t *testing.T, scope store.Scope, table, tenantID string) int {
	t.Helper()
	ctx := context.Background()
	var n int
	if err := db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM `+pgx.Identifier{table}.Sanitize()+` WHERE tenant_id = $1`, tenantID).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestLLMUsageLedgerRLS(t *testing.T) {
	ctx := context.Background()
	tn := llmTenants(t, 2)
	a, b := tn[0], tn[1]
	svc := service.NewLLMUsageService(db, slog.New(slog.DiscardHandler))
	now := time.Now().UTC()
	if err := svc.RecordModelRequest(ctx, llmEvent(a, "mdp_a", "succeeded", "none", now.Add(-2*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := svc.RollupUsage(ctx, now); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"llm_usage_events", "llm_usage_hourly"} {
		if llmCount(t, store.Scope{TenantID: a}, table, a) != 1 {
			t.Fatalf("%s: tenant A must see its own row", table)
		}
		if llmCount(t, store.Scope{TenantID: b}, table, a) != 0 {
			t.Fatalf("%s: tenant B must not read tenant A's rows", table)
		}
		if llmCount(t, store.Scope{}, table, a) != 0 {
			t.Fatalf("%s: no scope must read nothing", table)
		}
	}
	// 跨租户写入：在租户 B 的作用域写租户 A 的行。
	writes := map[string]string{
		"llm_usage_events": `INSERT INTO llm_usage_events (event_id, event_kind, request_id, tenant_id, project_id, user_id, instance_id,
			caller_kind, target_scope, usage_status, status, error_class, method, protocol_path, status_code, latency_ms, bytes_in,
			bytes_out, client_aborted, occurred_at) VALUES ('lrq_x', 'request_terminal', 'lrq_x', $1, 'prj_x', 'usr_x', 'ins_x',
			'instance', 'tenant', 'unknown', 'succeeded', 'none', 'POST', 'messages', 200, 0, 0, 0, false, now())`,
		"llm_usage_hourly": `INSERT INTO llm_usage_hourly (id, tenant_id, user_id, project_id, instance_id, target_scope, period_start,
			request_count, failed_count, denied_count, aborted_count, latency_ms, bytes_in, bytes_out)
			VALUES ('luh_x', $1, 'usr_x', 'prj_x', 'ins_x', 'tenant', date_trunc('hour', now()), 1, 0, 0, 0, 0, 0, 0)`,
	}
	for table, stmt := range writes {
		err := db.WithScopeTx(ctx, store.Scope{TenantID: b}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt, a)
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "row-level security") {
			t.Fatalf("%s: cross-tenant insert must be rejected by RLS, got %v", table, err)
		}
		err = db.WithScopeTx(ctx, store.Scope{TenantID: b}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `DELETE FROM `+pgx.Identifier{table}.Sanitize()+` WHERE tenant_id = $1`, a)
			if err == nil && tag.RowsAffected() != 0 {
				return fmt.Errorf("deleted %d rows of another tenant", tag.RowsAffected())
			}
			return err
		})
		if err != nil {
			t.Fatalf("%s: cross-tenant delete: %v", table, err)
		}
	}
	if llmCount(t, store.Scope{TenantID: a}, "llm_usage_events", a) != 1 || llmCount(t, store.Scope{TenantID: a}, "llm_usage_hourly", a) != 1 {
		t.Fatal("tenant A's rows must survive tenant B's writes")
	}
}

func TestLLMUsageRollupIsIdempotent(t *testing.T) {
	ctx := context.Background()
	tn := llmTenants(t, 2)
	a, b := tn[0], tn[1]
	svc := service.NewLLMUsageService(db, slog.New(slog.DiscardHandler))
	now := time.Date(2026, 10, 21, 12, 30, 0, 0, time.UTC)
	h1, h2 := now.Truncate(time.Hour).Add(-3*time.Hour), now.Truncate(time.Hour).Add(-2*time.Hour)
	for _, e := range []gateway.ModelRequestEvent{
		llmEvent(a, "mdp_a", "succeeded", "none", h1.Add(time.Minute)),
		llmEvent(a, "mdp_a", "failed", "upstream_http", h1.Add(2*time.Minute)),
		llmEvent(a, "mdp_a", "aborted", "client_aborted", h1.Add(3*time.Minute)),
		llmEvent(a, "", "denied", "denied", h1.Add(4*time.Minute)), // 未找到供应商的拒绝：provider_id 为空
		llmEvent(a, "mdp_a", "succeeded", "none", h2.Add(59*time.Minute)),
		llmEvent(a, "mdp_a", "succeeded", "none", now.Add(-time.Minute)), // 当前小时未结束，不汇总
		llmEvent(b, "mdp_b", "succeeded", "none", h1.Add(time.Minute)),
	} {
		if err := svc.RecordModelRequest(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	want := []llmHourly{
		{period: h1, provider: "", requests: 1, denied: 1, latencyMS: 100},
		{period: h1, provider: "mdp_a", requests: 3, failed: 1, aborted: 1, latencyMS: 300},
		{period: h2, provider: "mdp_a", requests: 1, latencyMS: 100},
	}
	check := func(stage string, want []llmHourly) {
		t.Helper()
		got := llmHourlyRows(t, a)
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("%s: hourly rows\n got %v\nwant %v", stage, got, want)
		}
	}
	for i := range 3 {
		if err := svc.RollupUsage(ctx, now); err != nil {
			t.Fatal(err)
		}
		check(fmt.Sprintf("run %d", i+1), want)
	}
	if rows := llmHourlyRows(t, b); len(rows) != 1 || rows[0].requests != 1 || rows[0].provider != "mdp_b" {
		t.Fatalf("tenant B hourly rows: %v", rows)
	}
	// 整点附近才写入的事件：下一次汇总重算最近已汇总的小时，覆盖而不累加。
	if err := svc.RecordModelRequest(ctx, llmEvent(a, "mdp_a", "failed", "upstream_unreachable", h2.Add(59*time.Minute+30*time.Second))); err != nil {
		t.Fatal(err)
	}
	want[2] = llmHourly{period: h2, provider: "mdp_a", requests: 2, failed: 1, latencyMS: 200}
	for range 2 {
		if err := svc.RollupUsage(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	check("late event", want)
	// 下一小时：上一小时（当前小时）的事件进入汇总。
	if err := svc.RollupUsage(ctx, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	want = append(want, llmHourly{period: now.Truncate(time.Hour), provider: "mdp_a", requests: 1, latencyMS: 100})
	check("next hour", want)
	// 同一请求的终态只记一次。
	dup := llmEvent(a, "mdp_a", "succeeded", "none", now.Add(10*time.Minute))
	for range 2 {
		if err := svc.RecordModelRequest(ctx, dup); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.RollupUsage(ctx, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	want[3].requests, want[3].latencyMS = 2, 200
	check("duplicate terminal event", want)
}

func TestLLMUsagePruneBoundaries(t *testing.T) {
	ctx := context.Background()
	a := llmTenants(t, 1)[0]
	svc := service.NewLLMUsageService(db, slog.New(slog.DiscardHandler))
	now := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	eventCutoff, hourlyCutoff := now.Add(-service.UsageEventRetention), now.Add(-service.UsageRecordRetention)
	for _, at := range []time.Time{eventCutoff.Add(-time.Second), eventCutoff, eventCutoff.Add(time.Second)} {
		if err := svc.RecordModelRequest(ctx, llmEvent(a, "mdp_a", "succeeded", "none", at)); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.WithScope(ctx, store.Scope{TenantID: a}, func(q *sqlc.Queries) error {
		for _, p := range []time.Time{hourlyCutoff.Add(-time.Hour), hourlyCutoff, hourlyCutoff.Add(time.Hour)} {
			if err := q.UpsertModelUsageHourly(ctx, sqlc.UpsertModelUsageHourlyParams{
				ID: ids.New(ids.LLMUsageHourly), TenantID: a, UserID: "usr_llm", ProjectID: "prj_llm", InstanceID: "ins_llm",
				TargetScope: "tenant", PeriodStart: pgtype.Timestamptz{Time: p, Valid: true}, RequestCount: 1,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	n, err := svc.PruneUsage(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	// 早于保留期起点的删除，恰好在起点及之后的保留。
	if n < 2 || llmCount(t, store.Scope{TenantID: a}, "llm_usage_events", a) != 2 || llmCount(t, store.Scope{TenantID: a}, "llm_usage_hourly", a) != 2 {
		t.Fatalf("prune: removed %d, events %d, hourly %d", n,
			llmCount(t, store.Scope{TenantID: a}, "llm_usage_events", a), llmCount(t, store.Scope{TenantID: a}, "llm_usage_hourly", a))
	}
	// 汇总不会重算保留期起点所在、事件已部分清理的小时。
	if err := svc.RollupUsage(ctx, now); err != nil {
		t.Fatal(err)
	}
	for _, h := range llmHourlyRows(t, a) {
		if h.period.Before(eventCutoff.Add(time.Hour)) && h.period.After(hourlyCutoff.Add(time.Hour)) {
			t.Fatalf("a partially pruned hour was recomputed: %v", h)
		}
	}
	// 再次清理是幂等的。
	if _, err := svc.PruneUsage(ctx, now); err != nil {
		t.Fatal(err)
	}
	if llmCount(t, store.Scope{TenantID: a}, "llm_usage_events", a) != 2 {
		t.Fatal("a second prune must not remove retained events")
	}
}
