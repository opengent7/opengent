//go:build integration

// 模型网关调用前持久的尝试记录（llm_attempts，M6 L 阶段 1，plan-model-gateway-plugins.md §5.4）：崩溃模拟（dispatching
// 记录超过阈值后被标为 unknown）、最后一条尝试与请求终态同一事务提交、跨租户读写被 RLS 拒绝、30 天保留期清理边界。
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

func llmAttempt(tenantID, requestID string, no int, at time.Time) gateway.ModelAttempt {
	return gateway.ModelAttempt{
		AttemptID: ids.New(ids.LLMAttempt), RequestID: requestID, AttemptNo: no, TenantID: tenantID, ProjectID: "prj_llm",
		UserID: "usr_llm", InstanceID: "ins_llm", TargetScope: "tenant", RouteGroupID: "mrg_llm", RevisionID: "mrr_llm",
		ProviderID: "mgw_llm", AccountID: fmt.Sprintf("mga_%d", no), RequestedModel: "claude-slug", StartedAt: at,
	}
}

func llmAttemptResult(a gateway.ModelAttempt, status, class string, code int32, at time.Time) gateway.ModelAttemptResult {
	return gateway.ModelAttemptResult{
		TenantID: a.TenantID, RequestID: a.RequestID, AttemptID: a.AttemptID, Status: status, ErrorClass: class,
		StatusCode: code, Wrote: status == "succeeded", FirstByteMS: 5, LatencyMS: 20, FinishedAt: at,
	}
}

type llmAttemptRow struct {
	status, errorClass string
	statusCode         *int32
	finished           bool
}

func llmAttemptRows(t *testing.T, scope store.Scope, tenantID string) map[string]llmAttemptRow {
	t.Helper()
	ctx := context.Background()
	out := map[string]llmAttemptRow{}
	if err := db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT attempt_id, status, coalesce(error_class, ''), status_code, finished_at IS NOT NULL
			FROM llm_attempts WHERE tenant_id = $1`, tenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var r llmAttemptRow
			if err := rows.Scan(&id, &r.status, &r.errorClass, &r.statusCode, &r.finished); err != nil {
				return err
			}
			out[id] = r
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestLLMUsageAttemptsCrashRecovery 模拟进程在调用上游之后、写终态之前崩溃：手工写入的 dispatching 记录在超过阈值后
// 被周期任务（RollupUsage）标为 unknown，阈值之内的不动；unknown 的尝试之后拿到结果仍可改为终态，已是终态的不再改写；
// 最后一条尝试的终态与请求终态事件同一事务提交，事件的 attempt_id 指向它。
func TestLLMUsageAttemptsCrashRecovery(t *testing.T) {
	ctx := context.Background()
	tn := llmTenants(t, 2)
	a, b := tn[0], tn[1]
	svc := service.NewLLMUsageService(db, slog.New(slog.DiscardHandler))
	now := time.Date(2026, 10, 21, 12, 30, 0, 0, time.UTC)
	cutoff := now.Add(-service.LLMAttemptUnknownAfter)

	stale := llmAttempt(a, ids.New(ids.ModelRequest), 1, cutoff.Add(-time.Second))
	boundary := llmAttempt(a, ids.New(ids.ModelRequest), 1, cutoff) // exactly at the threshold: not yet unknown
	fresh := llmAttempt(a, ids.New(ids.ModelRequest), 1, now.Add(-time.Minute))
	otherTenant := llmAttempt(b, ids.New(ids.ModelRequest), 1, cutoff.Add(-time.Hour))
	done := llmAttempt(a, ids.New(ids.ModelRequest), 1, cutoff.Add(-time.Hour))
	// "crash": raw dispatching rows, as a gateway that died after the upstream call would leave them
	for _, at := range []gateway.ModelAttempt{stale, boundary, fresh, otherTenant, done} {
		if err := svc.StartAttempt(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.FinishAttempt(ctx, llmAttemptResult(done, "succeeded", "none", 200, cutoff)); err != nil {
		t.Fatal(err)
	}
	// the same attempt twice is rejected (attempt_no and attempt_id are unique within the request)
	if err := svc.StartAttempt(ctx, stale); err == nil {
		t.Fatal("a duplicate attempt must be rejected")
	}

	for range 2 { // the sweep runs within the ledger's periodic job and is idempotent
		if err := svc.RollupUsage(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	rows := llmAttemptRows(t, store.Scope{TenantID: a}, a)
	for id, want := range map[string]string{stale.AttemptID: "unknown", boundary.AttemptID: "dispatching", fresh.AttemptID: "dispatching", done.AttemptID: "succeeded"} {
		if rows[id].status != want {
			t.Fatalf("attempt %s: status %q, want %q (%v)", id, rows[id].status, want, rows)
		}
	}
	if rows[stale.AttemptID].finished || rows[stale.AttemptID].errorClass != "" {
		t.Fatalf("an unknown attempt has no result: %+v", rows[stale.AttemptID])
	}
	if r := llmAttemptRows(t, store.Scope{TenantID: b}, b)[otherTenant.AttemptID]; r.status != "unknown" {
		t.Fatalf("every tenant is swept: %+v", r)
	}

	// a late result still lands on the unknown attempt; a finished attempt keeps its result
	if err := svc.FinishAttempt(ctx, llmAttemptResult(stale, "failed", "upstream_unreachable", 0, now)); err != nil {
		t.Fatal(err)
	}
	if err := svc.FinishAttempt(ctx, llmAttemptResult(done, "failed", "upstream_http", 500, now)); err != nil {
		t.Fatal(err)
	}
	rows = llmAttemptRows(t, store.Scope{TenantID: a}, a)
	if r := rows[stale.AttemptID]; r.status != "failed" || r.errorClass != "upstream_unreachable" || r.statusCode != nil || !r.finished {
		t.Fatalf("late result: %+v", r)
	}
	if r := rows[done.AttemptID]; r.status != "succeeded" || r.statusCode == nil || *r.statusCode != 200 {
		t.Fatalf("a finished attempt was rewritten: %+v", r)
	}

	// the last attempt's result and the request's terminal event commit together
	ev := llmEvent(a, "mgw_llm", "succeeded", "none", now)
	ev.ProtocolPath = "model_gateway"
	first, last := llmAttempt(a, ev.RequestID, 1, now.Add(-time.Second)), llmAttempt(a, ev.RequestID, 2, now)
	for _, at := range []gateway.ModelAttempt{first, last} {
		if err := svc.StartAttempt(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.FinishAttempt(ctx, llmAttemptResult(first, "failed", "upstream_http", 429, now)); err != nil {
		t.Fatal(err)
	}
	fin := llmAttemptResult(last, "succeeded", "none", 200, now)
	ev.FinalAttempt = &fin
	if err := svc.RecordModelRequest(ctx, ev); err != nil {
		t.Fatal(err)
	}
	rows = llmAttemptRows(t, store.Scope{TenantID: a}, a)
	if rows[first.AttemptID].status != "failed" || rows[last.AttemptID].status != "succeeded" {
		t.Fatalf("attempts of the request: %+v / %+v", rows[first.AttemptID], rows[last.AttemptID])
	}
	var attemptID string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: a}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT attempt_id FROM llm_usage_events WHERE tenant_id = $1 AND request_id = $2`, a, ev.RequestID).Scan(&attemptID)
	}); err != nil || attemptID != last.AttemptID {
		t.Fatalf("event attempt_id %q (%v), want %s", attemptID, err, last.AttemptID)
	}
	// a final attempt of another request is refused, and the event with it (nothing commits)
	bad := llmEvent(a, "mgw_llm", "succeeded", "none", now)
	wrong := llmAttemptResult(fresh, "succeeded", "none", 200, now)
	bad.FinalAttempt = &wrong
	if err := svc.RecordModelRequest(ctx, bad); err == nil {
		t.Fatal("a final attempt of another request must be refused")
	}
	if llmAttemptRows(t, store.Scope{TenantID: a}, a)[fresh.AttemptID].status != "dispatching" {
		t.Fatal("a refused event must not finish an attempt")
	}
}

// TestLLMUsageAttemptsRLS：尝试记录只在所属租户的作用域内可读写；其他租户与无作用域读不到，跨租户写入、改写与删除无效。
func TestLLMUsageAttemptsRLS(t *testing.T) {
	ctx := context.Background()
	tn := llmTenants(t, 2)
	a, b := tn[0], tn[1]
	svc := service.NewLLMUsageService(db, slog.New(slog.DiscardHandler))
	at := llmAttempt(a, ids.New(ids.ModelRequest), 1, time.Now().UTC())
	if err := svc.StartAttempt(ctx, at); err != nil {
		t.Fatal(err)
	}
	if llmCount(t, store.Scope{TenantID: a}, "llm_attempts", a) != 1 {
		t.Fatal("tenant A must see its own attempt")
	}
	if llmCount(t, store.Scope{TenantID: b}, "llm_attempts", a) != 0 || llmCount(t, store.Scope{}, "llm_attempts", a) != 0 {
		t.Fatal("another tenant or no scope must not read tenant A's attempts")
	}
	// writing tenant A's attempt from tenant B's scope
	err := db.WithScopeTx(ctx, store.Scope{TenantID: b}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO llm_attempts (attempt_id, tenant_id, request_id, attempt_no, project_id, user_id,
			instance_id, caller_kind, target_scope, route_group_id, revision_id, provider_id, account_id, requested_model, status,
			started_at) VALUES ('lat_x', $1, 'lrq_x', 1, 'prj_x', 'usr_x', 'ins_x', 'instance', 'tenant', 'mrg_x', 'mrr_x', 'mgw_x',
			'mga_x', 'm', 'dispatching', now())`, a)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("cross-tenant insert must be rejected by RLS, got %v", err)
	}
	if err := db.WithScope(ctx, store.Scope{TenantID: b}, func(q *sqlc.Queries) error {
		for _, f := range []func() (int64, error){
			func() (int64, error) {
				return q.FinishLLMAttempt(ctx, sqlc.FinishLLMAttemptParams{
					TenantID: a, RequestID: at.RequestID, AttemptID: at.AttemptID, Status: "succeeded",
					ErrorClass: pgText("none"), LatencyMs: pgInt8(1), FinishedAt: pgTime(time.Now()),
				})
			},
			func() (int64, error) {
				return q.MarkLLMAttemptsUnknown(ctx, sqlc.MarkLLMAttemptsUnknownParams{TenantID: a, Before: pgTime(time.Now().Add(time.Hour))})
			},
			func() (int64, error) {
				return q.PruneLLMAttempts(ctx, sqlc.PruneLLMAttemptsParams{TenantID: a, Before: pgTime(time.Now().Add(time.Hour))})
			},
		} {
			if n, err := f(); err != nil || n != 0 {
				return fmt.Errorf("cross-tenant write changed %d rows (%v)", n, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if r := llmAttemptRows(t, store.Scope{TenantID: a}, a)[at.AttemptID]; r.status != "dispatching" {
		t.Fatalf("tenant A's attempt must survive tenant B's writes: %+v", r)
	}
}

// TestLLMUsageAttemptsPruneBoundaries：尝试记录与原始事件一样保留 30 天（按开始时间），接入同一个清理。
func TestLLMUsageAttemptsPruneBoundaries(t *testing.T) {
	ctx := context.Background()
	a := llmTenants(t, 1)[0]
	svc := service.NewLLMUsageService(db, slog.New(slog.DiscardHandler))
	now := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-service.UsageEventRetention)
	var kept []string
	for i, at := range []time.Time{cutoff.Add(-time.Second), cutoff, cutoff.Add(time.Second)} {
		x := llmAttempt(a, ids.New(ids.ModelRequest), 1, at)
		if err := svc.StartAttempt(ctx, x); err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			kept = append(kept, x.AttemptID)
		}
	}
	if _, err := svc.PruneUsage(ctx, now); err != nil {
		t.Fatal(err)
	}
	rows := llmAttemptRows(t, store.Scope{TenantID: a}, a)
	if len(rows) != 2 {
		t.Fatalf("after prune: %v", rows)
	}
	for _, id := range kept {
		if _, ok := rows[id]; !ok {
			t.Fatalf("attempt %s at or after the cutoff was pruned", id)
		}
	}
	if _, err := svc.PruneUsage(ctx, now); err != nil || llmCount(t, store.Scope{TenantID: a}, "llm_attempts", a) != 2 {
		t.Fatalf("a second prune must keep the retained attempts (%v)", err)
	}
}

func pgText(s string) pgtype.Text           { return pgtype.Text{String: s, Valid: true} }
func pgInt8(n int64) pgtype.Int8            { return pgtype.Int8{Int64: n, Valid: true} }
func pgTime(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }
