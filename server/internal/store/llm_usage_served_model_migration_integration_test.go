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

// 小时汇总的服务模型维度：旧行保留（served_model 为空）；新唯一键允许只在服务模型上不同的行；回退把它们合并回旧键（合计与
// 费用相加），并能再次前进。
func TestLLMUsageServedModelMigration(t *testing.T) {
	const previousVersion, version = int64(20261022200000), int64(20261023100000)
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
	const oldHourly = `INSERT INTO llm_usage_hourly (id, tenant_id, user_id, project_id, instance_id, provider_id, model,
		route_group_id, cost_currency, cost_status, target_scope, period_start, request_count, failed_count, denied_count,
		aborted_count, latency_ms, bytes_in, bytes_out, input_tokens, cost_amount)
		VALUES ($1, $2, 'usr_x', 'prj_x', 'ins_x', 'mgw_x', 'm', 'mrg_x', 'USD', 'estimated', 'tenant', '2026-10-18T09:00:00Z',
		$3, 0, 0, 0, 10, 0, 0, $4, 0.25)`
	must(exec(oldHourly, ids.New(ids.LLMUsageHourly), tenant, 2, 100))

	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	// 同一旧键、不同服务模型：新键下是两行。
	must(exec(`INSERT INTO llm_usage_hourly (id, tenant_id, user_id, project_id, instance_id, provider_id, model, served_model,
		route_group_id, cost_currency, cost_status, target_scope, period_start, request_count, failed_count, denied_count,
		aborted_count, latency_ms, bytes_in, bytes_out, input_tokens, cost_amount)
		VALUES ($1, $2, 'usr_x', 'prj_x', 'ins_x', 'mgw_x', 'm', 'm-2026', 'mrg_x', 'USD', 'estimated', 'tenant',
		'2026-10-18T09:00:00Z', 3, 1, 0, 0, 30, 0, 0, 300, 0.5)`, ids.New(ids.LLMUsageHourly), tenant))
	if exec(oldHourly, ids.New(ids.LLMUsageHourly), tenant, 1, 1) == nil {
		t.Fatal("a duplicate of the same dimensions must be rejected")
	}

	if _, err := migrator.DownTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	var rows, requests, failed, tokens int
	var cost string
	tx, err := db.BeginTx(ctx, nil)
	must(err)
	_, err = tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`)
	must(err)
	must(tx.QueryRowContext(ctx, `SELECT count(*), sum(request_count), sum(failed_count), sum(input_tokens), sum(cost_amount)::text
		FROM llm_usage_hourly WHERE tenant_id = $1`, tenant).Scan(&rows, &requests, &failed, &tokens, &cost))
	_ = tx.Rollback()
	if rows != 1 || requests != 5 || failed != 1 || tokens != 400 || cost != "0.75" {
		t.Fatalf("down must merge the rows: %d rows, %d requests, %d failed, %d tokens, cost %s", rows, requests, failed, tokens, cost)
	}
	if exec(oldHourly, ids.New(ids.LLMUsageHourly), tenant, 1, 1) == nil {
		t.Fatal("the old unique key must be back after down")
	}
	if _, err := migrator.Up(ctx); err != nil {
		t.Fatal(err)
	}
}
