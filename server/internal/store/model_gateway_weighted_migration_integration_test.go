//go:build integration

package store

import (
	"context"
	"database/sql"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

// 路由组 weighted 策略与账户限额的迁移（M6 L 阶段 1 遗留）：已有草稿中大于 100 的权重收紧为 100，weighted 与账户限额可以写入；
// 回退把 weighted 草稿改回 order、删除限额列，并能再次前进。
func TestModelGatewayWeightedLimitsMigration(t *testing.T) {
	const previousVersion, version = int64(20261021200000), int64(20261021210000)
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
	provider, group, account := ids.New(ids.ModelGatewayProvider), ids.New(ids.ModelRouteGroup), ids.New(ids.ModelGatewayAccount)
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
	must(exec(`INSERT INTO model_gateway_providers (id, tenant_id, plugin_key, provider_kind, name, upstream_provider)
		VALUES ($1, $2, 'opengent', 'native', 'p', 'anthropic')`, provider, tenant))
	must(exec(`INSERT INTO model_gateway_accounts (id, tenant_id, provider_id, external_account_ref, account_label, auth_kind)
		VALUES ($1, $2, $3, 'ext', 'a', 'api_key')`, account, tenant, provider))
	must(exec(`INSERT INTO model_route_groups (id, tenant_id, name, model_slug) VALUES ($1, $2, 'g', 'g')`, group, tenant))
	for i, w := range []int{500, 7} {
		must(exec(`INSERT INTO model_route_members (id, tenant_id, route_group_id, provider_id, backend_model, protocol, priority, weight)
			VALUES ($1, $2, $3, $4, $5, 'anthropic', $6, $7)`, ids.New(ids.ModelRouteMember), tenant, group, provider, "m"+string(rune('a'+i)), i, w))
	}
	if exec(`UPDATE model_route_groups SET strategy = 'weighted' WHERE id = $1`, group) == nil {
		t.Fatal("weighted must be rejected before the migration")
	}

	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	weights := func() []int {
		t.Helper()
		var out []int
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		must(err)
		defer func() { _ = tx.Rollback() }()
		_, err = tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`)
		must(err)
		rows, err := tx.QueryContext(ctx, `SELECT weight FROM model_route_members WHERE route_group_id = $1 ORDER BY priority`, group)
		must(err)
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var w int
			must(rows.Scan(&w))
			out = append(out, w)
		}
		must(rows.Err())
		return out
	}
	if w := weights(); len(w) != 2 || w[0] != 100 || w[1] != 7 {
		t.Fatalf("weights after the migration: %v", w)
	}
	must(exec(`UPDATE model_route_groups SET strategy = 'weighted' WHERE id = $1`, group))
	must(exec(`UPDATE model_gateway_accounts SET max_concurrency = 3, max_rpm = 0 WHERE id = $1`, account))
	for _, bad := range []string{
		`UPDATE model_route_members SET weight = 101 WHERE route_group_id = $1`,
		`UPDATE model_route_groups SET strategy = 'smart' WHERE id = $1`,
	} {
		if exec(bad, group) == nil {
			t.Fatalf("%s must be rejected", bad)
		}
	}
	for _, bad := range []string{
		`UPDATE model_gateway_accounts SET max_concurrency = 1001 WHERE id = $1`,
		`UPDATE model_gateway_accounts SET max_rpm = -1 WHERE id = $1`,
	} {
		if exec(bad, account) == nil {
			t.Fatalf("%s must be rejected", bad)
		}
	}

	if _, err := migrator.DownTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	var strategy string
	tx, err := db.BeginTx(ctx, nil)
	must(err)
	_, err = tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`)
	must(err)
	must(tx.QueryRowContext(ctx, `SELECT strategy FROM model_route_groups WHERE id = $1`, group).Scan(&strategy))
	_ = tx.Rollback()
	if strategy != "order" {
		t.Fatalf("down must turn weighted drafts back to order, got %s", strategy)
	}
	var cols int
	must(db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns
		WHERE table_name = 'model_gateway_accounts' AND column_name IN ('max_concurrency', 'max_rpm')`).Scan(&cols))
	if cols != 0 {
		t.Fatal("down must drop the account limit columns")
	}
	if _, err := migrator.Up(ctx); err != nil {
		t.Fatal(err)
	}
}
