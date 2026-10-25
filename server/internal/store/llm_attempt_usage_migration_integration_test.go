//go:build integration

package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 尝试级用量与跨小时更正的迁移（20261025150000）：已有的小时汇总 attempt_count 为 0；上一版本不写 attempt_count 的汇总写入照常
// 成功（向前兼容一个版本）；尝试用量事件的 unknown 必须没有 Token；回退删除两张表与列，并能再次前进。
func TestLLMAttemptUsageMigration(t *testing.T) {
	const previousVersion, version = int64(20261025050000), int64(20261025150000)
	ctx := context.Background()
	url := startEmptyPostgres(t)
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	db := stdlib.OpenDB(*cfg)
	defer func() { _ = db.Close() }()
	migrator, err := goose.NewProvider(goose.DialectPostgres, db, mustSub(migrations, "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.UpTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, url, 2, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tenantA, _, _ := seed(t, s)
	exec := func(stmt string, args ...any) error {
		return s.WithScopeTx(ctx, Scope{TenantID: tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt, args...)
			return err
		})
	}
	// 上一版本的汇总写入（没有 attempt_count）
	oldHourly := `INSERT INTO llm_usage_hourly (id, tenant_id, user_id, project_id, instance_id, target_scope, period_start,
		request_count, failed_count, denied_count, aborted_count, latency_ms, bytes_in, bytes_out)
		VALUES ($2, $1, 'usr_x', 'prj_x', 'ins_x', 'tenant', date_trunc('hour', now()) - $3 * interval '1 hour', 1, 0, 0, 0, 0, 0, 0)`
	if err := exec(oldHourly, tenantA, "luh_old", 3); err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	if err := exec(oldHourly, tenantA, "luh_prev_version", 4); err != nil {
		t.Fatalf("the previous version's rollup write must still succeed: %v", err)
	}
	var attempts int64
	if err := s.WithScopeTx(ctx, Scope{TenantID: tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT sum(attempt_count) FROM llm_usage_hourly WHERE tenant_id = $1`, tenantA).Scan(&attempts)
	}); err != nil || attempts != 0 {
		t.Fatalf("existing rows' attempt_count %d, %v", attempts, err)
	}
	attemptEvent := `INSERT INTO llm_attempt_usage_events (event_id, tenant_id, request_id, attempt_id, attempt_no, project_id, user_id,
		instance_id, caller_kind, target_scope, route_group_id, revision_id, provider_id, account_id, requested_model, status,
		error_class, usage_status, input_tokens, occurred_at) VALUES ($2, $1, 'lrq_x', $2, 1, 'prj_x', 'usr_x', 'ins_x', 'instance',
		'tenant', 'mrg_x', 'mrr_x', 'mgw_x', '', 'm', 'failed', 'upstream_http', $3, $4, now())`
	if err := exec(attemptEvent, tenantA, "lat_bad", "unknown", 5); err == nil {
		t.Fatal("an unknown attempt usage must not carry tokens")
	}
	if err := exec(attemptEvent, tenantA, "lat_ok", "unknown", nil); err != nil {
		t.Fatal(err)
	}
	if err := exec(`INSERT INTO llm_usage_rollup_marks (tenant_id, period_start) VALUES ($1, date_trunc('hour', now()) - interval '5 hours')`, tenantA); err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.DownTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	if err := exec(oldHourly, tenantA, "luh_after_down", 5); err != nil {
		t.Fatalf("hourly after down: %v", err)
	}
	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
}
