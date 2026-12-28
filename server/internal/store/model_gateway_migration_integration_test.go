//go:build integration

package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestModelGatewayMigration(t *testing.T) {
	t.Parallel()
	const previousVersion, gatewayVersion = int64(20261021150000), int64(20261021180000)
	ctx := context.Background()
	s, migrationDB, migrator := startMigratedPostgresAt(t, gatewayVersion)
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
	err := s.WithScopeTx(ctx, Scope{TenantID: tenant}, func(_ *sqlc.Queries, tx pgx.Tx) error {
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
