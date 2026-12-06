//go:build integration

package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 模型网关迁移（M6 L 阶段 1）：新表都开启 ENABLE + FORCE RLS；回退迁移删除模型网关用途的密钥（避免回退后以普通 api_key
// 密钥出现在密钥列表中），并能再次前进。
func TestModelGatewayMigration(t *testing.T) {
	const previousVersion, gatewayVersion = int64(20261021150000), int64(20261021180000)
	ctx := context.Background()
	url := startEmptyPostgres(t)
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	migrationDB := stdlib.OpenDB(*cfg)
	defer func() { _ = migrationDB.Close() }()
	migrator, err := goose.NewProvider(goose.DialectPostgres, migrationDB, mustSub(migrations, "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.UpTo(ctx, gatewayVersion); err != nil {
		t.Fatal(err)
	}
	tables := []string{"model_gateway_providers", "model_gateway_accounts", "model_catalog_entries", "model_route_groups", "model_route_members", "model_route_revisions"}
	for _, table := range tables {
		var enabled, forced bool
		if err := migrationDB.QueryRowContext(ctx, `SELECT relrowsecurity, relforcerowsecurity FROM pg_class WHERE relname = $1`, table).
			Scan(&enabled, &forced); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if !enabled || !forced {
			t.Fatalf("%s: rls enabled=%v forced=%v", table, enabled, forced)
		}
	}

	s, err := Open(ctx, url, 2, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tenant, _, _ := seed(t, s)
	secretID := ids.New(ids.Secret)
	if err := s.WithScopeTx(ctx, Scope{TenantID: tenant}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO secrets (id, tenant_id, scope, name, type, value_enc, last4, purpose)
			VALUES ($1, $2, 'tenant', 'mga_x.upstream_credential', 'api_key', $3, 'abcd', 'upstream_credential')`,
			secretID, tenant, []byte{1})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// 模型网关用途只允许租户级 api_key 密钥。
	err = s.WithScopeTx(ctx, Scope{TenantID: tenant}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO secrets (id, tenant_id, scope, name, type, env_name, value_enc, last4, purpose)
			VALUES ($1, $2, 'tenant', 'bad', 'env', 'BAD', '\x01', 'abcd', 'backend_inference')`, ids.New(ids.Secret), tenant)
		return err
	})
	if err == nil {
		t.Fatal("env secrets must not carry a model gateway purpose")
	}
	s.Close()

	if _, err := migrator.DownTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := migrationDB.QueryRowContext(ctx, `SELECT count(*) FROM secrets WHERE id = $1`, secretID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("down must delete model gateway secrets: n=%d err=%v", n, err)
	}
	if _, err := migrator.UpTo(ctx, gatewayVersion); err != nil {
		t.Fatal(err)
	}
}
