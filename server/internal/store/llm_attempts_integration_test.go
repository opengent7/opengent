//go:build integration

package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 模型网关尝试记录（llm_attempts，M6 L 阶段 1）：ENABLE + FORCE RLS，跨租户与无作用域写入被拒绝；状态与终态字段的
// CHECK 约束拒绝不一致的组合（例如 succeeded 却没有结束时间）。
func TestRLSLLMAttempts(t *testing.T) {
	s, _ := startPostgres(t)
	ctx := context.Background()
	tenantA, tenantB, user := seed(t, s)
	var enabled, forced bool
	if err := s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT relrowsecurity, relforcerowsecurity FROM pg_class WHERE relname = 'llm_attempts'`).Scan(&enabled, &forced)
	}); err != nil || !enabled || !forced {
		t.Fatalf("llm_attempts rls enabled=%v forced=%v (%v)", enabled, forced, err)
	}
	start := func(scope Scope, tenantID string) error {
		return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			return q.StartLLMAttempt(ctx, sqlc.StartLLMAttemptParams{
				CallerKind: "instance",
				AttemptID:  ids.New(ids.LLMAttempt), TenantID: tenantID, RequestID: ids.New(ids.ModelRequest), AttemptNo: 1,
				ProjectID: "prj_x", UserID: user, InstanceID: "ins_x", TargetScope: "tenant", RouteGroupID: "mrg_x",
				RevisionID: "mrr_x", ProviderID: "mgw_x", AccountID: "mga_x", RequestedModel: "m",
				StartedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
			})
		})
	}
	if err := start(Scope{TenantID: tenantB}, tenantB); err != nil {
		t.Fatalf("own tenant write: %v", err)
	}
	if err := start(Scope{TenantID: tenantA}, tenantB); err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("cross-tenant write must be rejected by RLS, got %v", err)
	}
	if err := start(Scope{}, tenantB); err == nil {
		t.Fatal("a write without scope must be rejected")
	}
	err := s.WithScopeTx(ctx, Scope{TenantID: tenantB}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE llm_attempts SET status = 'succeeded' WHERE tenant_id = $1`, tenantB)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "check constraint") {
		t.Fatalf("a terminal status without a result must be rejected, got %v", err)
	}
}
