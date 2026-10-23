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

// 连接级协议转换位置的迁移（产品决策 2026-10-22）：已有连接默认 opengent；取值只能是 opengent / backend，自有内核不能是
// backend（外部连接设为 backend 由 API 集成测试覆盖）；回退删除该列，并能再次前进。
func TestModelGatewayConversionMigration(t *testing.T) {
	const previousVersion, version = int64(20261023100000), int64(20261023110000)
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
	provider := ids.New(ids.ModelGatewayProvider)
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

	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	var conversion string
	tx, err := db.BeginTx(ctx, nil)
	must(err)
	_, err = tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`)
	must(err)
	must(tx.QueryRowContext(ctx, `SELECT conversion FROM model_gateway_providers WHERE id = $1`, provider).Scan(&conversion))
	_ = tx.Rollback()
	if conversion != "opengent" {
		t.Fatalf("existing connection conversion %q", conversion)
	}
	for _, bad := range []string{
		`UPDATE model_gateway_providers SET conversion = 'backend' WHERE id = $1`,
		`UPDATE model_gateway_providers SET conversion = 'relay' WHERE id = $1`,
	} {
		if exec(bad, provider) == nil {
			t.Fatalf("%s must be rejected", bad)
		}
	}

	if _, err := migrator.DownTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	var cols int
	must(db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns
		WHERE table_name = 'model_gateway_providers' AND column_name = 'conversion'`).Scan(&cols))
	if cols != 0 {
		t.Fatal("down must drop the conversion column")
	}
	if _, err := migrator.Up(ctx); err != nil {
		t.Fatal(err)
	}
}
