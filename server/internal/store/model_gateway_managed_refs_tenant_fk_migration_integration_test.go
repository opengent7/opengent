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

// 托管对象的操作外键按租户约束（20261025113000）：迁移之前，租户 B 的托管对象可以引用租户 A 的操作（外键检查不经过 RLS）；迁移之后
// 被外键拒绝，同租户的引用照常、删除操作仍级联删除其托管对象；回退恢复原外键，并能再次前进。
func TestModelGatewayManagedRefsTenantFKMigration(t *testing.T) {
	const previousVersion, version = int64(20261025050000), int64(20261025113000)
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
	tenantA, tenantB, _ := seed(t, s)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	exec := func(scope Scope, sql string, args ...any) error {
		return s.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql, args...)
			return err
		})
	}
	provA, provB := ids.New(ids.ModelGatewayProvider), ids.New(ids.ModelGatewayProvider)
	for tenant, id := range map[string]string{tenantA: provA, tenantB: provB} {
		secret := ids.New(ids.Secret)
		must(exec(Scope{Platform: true}, `INSERT INTO secrets (id, tenant_id, scope, name, type, value_enc, last4, purpose)
			VALUES ($1, $2, 'tenant', $1, 'api_key', '\x01', 'abcd', 'backend_inference')`, secret, tenant))
		must(exec(Scope{Platform: true}, `INSERT INTO model_gateway_providers (id, tenant_id, plugin_key, provider_kind, name, inference_base_url,
			inference_secret_id) VALUES ($1, $2, 'cliproxyapi', 'external_connector', $1, 'https://cpa.example.com', $3)`, id, tenant, secret))
	}
	opA, opB := ids.New(ids.Operation), ids.New(ids.Operation)
	must(exec(Scope{TenantID: tenantA}, `INSERT INTO model_gateway_operations (id, tenant_id, provider_id, type) VALUES ($1, $2, $3, 'rotate_inference_key')`,
		opA, tenantA, provA))
	must(exec(Scope{TenantID: tenantB}, `INSERT INTO model_gateway_operations (id, tenant_id, provider_id, type) VALUES ($1, $2, $3, 'rotate_inference_key')`,
		opB, tenantB, provB))
	const insertRef = `INSERT INTO model_gateway_managed_refs (id, tenant_id, provider_id, kind, seq, origin, status, operation_id)
		VALUES ($1, $2, $3, 'backend_token', $4, 'issued', 'creating', $5)`
	// before: tenant B's ref may point at tenant A's operation
	crossRef := ids.New(ids.ModelGatewayManagedRef)
	must(exec(Scope{TenantID: tenantB}, insertRef, crossRef, tenantB, provB, 1, opA))
	must(exec(Scope{TenantID: tenantB}, `DELETE FROM model_gateway_managed_refs WHERE id = $1`, crossRef))

	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	if err := exec(Scope{TenantID: tenantB}, insertRef, ids.New(ids.ModelGatewayManagedRef), tenantB, provB, 1, opA); err == nil {
		t.Fatal("tenant B's managed ref must not reference tenant A's operation")
	}
	must(exec(Scope{TenantID: tenantB}, insertRef, ids.New(ids.ModelGatewayManagedRef), tenantB, provB, 1, opB))
	// deleting the operation still removes its refs
	must(exec(Scope{TenantID: tenantB}, `DELETE FROM model_gateway_operations WHERE id = $1`, opB))
	var n int
	must(s.WithScopeTx(ctx, Scope{TenantID: tenantB}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM model_gateway_managed_refs`).Scan(&n)
	}))
	if n != 0 {
		t.Fatalf("%d refs left after their operation was deleted", n)
	}
	if _, err := migrator.DownTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
}
