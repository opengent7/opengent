//go:build integration

package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

// LLM 用量费用的迁移（M6 L 阶段 3）：旧的小时汇总行保留（新维度为空）；新唯一键允许只在路由组 / 费用口径上不同的行；
// 估算费用必须有金额与币种；回退把只在新维度上不同的行合并回旧键（合计相加），并能再次前进。
func TestLLMUsageCostMigration(t *testing.T) {
	const previousVersion, version = int64(20261021220000), int64(20261022090000)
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
	tenant, _, _ := seed(t, s)
	// platform scope: the tables force row level security even for their owner
	exec := func(query string, args ...any) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return err
		}
		return tx.Commit()
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const hourly = `INSERT INTO llm_usage_hourly (id, tenant_id, user_id, project_id, instance_id, provider_id, model, target_scope,
		period_start, request_count, failed_count, denied_count, aborted_count, latency_ms, bytes_in, bytes_out, input_tokens)
		VALUES ($1, $2, 'usr_x', 'prj_x', 'ins_x', 'mgw_x', 'm', 'tenant', '2026-10-18T09:00:00Z', $3, 0, 0, 0, 10, 0, 0, $4)`
	must(exec(hourly, ids.New(ids.LLMUsageHourly), tenant, 2, 100))

	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	// 同一旧键、不同费用口径：新键下是两行。
	must(exec(`INSERT INTO llm_usage_hourly (id, tenant_id, user_id, project_id, instance_id, provider_id, model, route_group_id,
		cost_currency, cost_source, cost_status, target_scope, period_start, request_count, failed_count, denied_count, aborted_count,
		latency_ms, bytes_in, bytes_out, input_tokens, cost_amount)
		VALUES ($1, $2, 'usr_x', 'prj_x', 'ins_x', 'mgw_x', 'm', 'mrg_x', 'USD', 'catalog_estimate', 'estimated', 'tenant',
		'2026-10-18T09:00:00Z', 3, 1, 0, 0, 30, 0, 0, 300, 0.5)`, ids.New(ids.LLMUsageHourly), tenant))
	if exec(hourly, ids.New(ids.LLMUsageHourly), tenant, 1, 1) == nil {
		t.Fatal("a duplicate of the same dimensions must be rejected")
	}
	if exec(`INSERT INTO llm_usage_events (event_id, event_kind, request_id, tenant_id, project_id, user_id, instance_id, caller_kind,
		target_scope, usage_status, status, error_class, method, protocol_path, status_code, latency_ms, bytes_in, bytes_out,
		client_aborted, cost_status, occurred_at) VALUES ('lrq_m', 'request_terminal', 'lrq_m', $1, 'prj_x', 'usr_x', 'ins_x',
		'instance', 'tenant', 'complete', 'succeeded', 'none', 'POST', 'model_gateway', 200, 0, 0, 0, false, 'estimated', now())`, tenant) == nil {
		t.Fatal("an estimated cost without an amount must be rejected")
	}

	if _, err := migrator.DownTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	var rows, requests, failed, tokens int
	tx, err := db.BeginTx(ctx, nil)
	must(err)
	_, err = tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`)
	must(err)
	must(tx.QueryRowContext(ctx, `SELECT count(*), sum(request_count), sum(failed_count), sum(input_tokens) FROM llm_usage_hourly
		WHERE tenant_id = $1`, tenant).Scan(&rows, &requests, &failed, &tokens))
	_ = tx.Rollback()
	if rows != 1 || requests != 5 || failed != 1 || tokens != 400 {
		t.Fatalf("down must merge the rows: %d rows, %d requests, %d failed, %d tokens", rows, requests, failed, tokens)
	}
	if exec(hourly, ids.New(ids.LLMUsageHourly), tenant, 1, 1) == nil {
		t.Fatal("the old unique key must be back after down")
	}
	if _, err := migrator.Up(ctx); err != nil {
		t.Fatal(err)
	}
}
