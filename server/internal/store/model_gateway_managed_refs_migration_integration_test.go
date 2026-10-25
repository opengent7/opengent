//go:build integration

package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 托管轮换的迁移（PR E.7，20261025040000）：已有连接的 management_grants 为空；操作与托管对象两张表 FORCE RLS——租户作用域只看到
// 自己的行、写不进其他租户、没有作用域时什么也看不到；同一连接同时只有一个进行中的操作与一个 active 的托管 Key；key_hash 只能是 64 位
// 十六进制、external_id 只能是数字（Key 原文写不进去）；删除连接时级联删除；回退删除表与列，并能再次前进。
func TestModelGatewayManagedRefsMigration(t *testing.T) {
	const previousVersion, version = int64(20261025030000), int64(20261025040000)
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
	provA, provB := ids.New(ids.ModelGatewayProvider), ids.New(ids.ModelGatewayProvider)
	for tenant, id := range map[string]string{tenantA: provA, tenantB: provB} {
		must(s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			secret := ids.New(ids.Secret)
			if _, err := tx.Exec(ctx, `INSERT INTO secrets (id, tenant_id, scope, name, type, value_enc, last4, purpose)
				VALUES ($1, $2, 'tenant', $1, 'api_key', '\x01', 'abcd', 'backend_inference')`, secret, tenant); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO model_gateway_providers (id, tenant_id, plugin_key, provider_kind, name, inference_base_url,
				inference_secret_id) VALUES ($1, $2, 'cliproxyapi', 'external_connector', $1, 'https://cpa.example.com', $3)`, id, tenant, secret)
			return err
		}))
	}
	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	// (a plain query: the generated SELECT * reads columns that later migrations add)
	must(s.WithScopeTx(ctx, Scope{TenantID: tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var grants []string
		err := tx.QueryRow(ctx, `SELECT management_grants FROM model_gateway_providers WHERE tenant_id = $1 AND id = $2`, tenantA, provA).Scan(&grants)
		if err == nil && len(grants) != 0 {
			t.Errorf("grants %v", grants)
		}
		return err
	}))
	opA := ids.New(ids.Operation)
	must(s.WithScope(ctx, Scope{TenantID: tenantA}, func(q *sqlc.Queries) error {
		if _, err := q.CreateModelGatewayOperation(ctx, sqlc.CreateModelGatewayOperationParams{
			ID: opA, TenantID: tenantA, ProviderID: provA, Type: "rotate_inference_key",
		}); err != nil {
			return err
		}
		_, err := q.CreateModelGatewayManagedRef(ctx, sqlc.CreateModelGatewayManagedRefParams{
			ID: ids.New(ids.ModelGatewayManagedRef), TenantID: tenantA, ProviderID: provA, Seq: 1, Origin: "adopted",
			KeyHash: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", Status: "active", OperationID: opA,
		})
		return err
	}))
	violates := func(scope Scope, sql string, args ...any) {
		t.Helper()
		err := s.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql, args...)
			return err
		})
		var pg *pgconn.PgError
		if !errors.As(err, &pg) {
			t.Fatalf("%s: %v, want a database error", sql, err)
		}
	}
	// one active operation and one active key per connection
	violates(Scope{TenantID: tenantA}, `INSERT INTO model_gateway_operations (id, tenant_id, provider_id, type) VALUES ($1, $2, $3, 'rotate_inference_key')`,
		ids.New(ids.Operation), tenantA, provA)
	violates(Scope{TenantID: tenantA}, `INSERT INTO model_gateway_managed_refs (id, tenant_id, provider_id, kind, seq, origin, status, operation_id)
		VALUES ($1, $2, $3, 'backend_token', 2, 'issued', 'active', $4)`, ids.New(ids.ModelGatewayManagedRef), tenantA, provA, opA)
	// key material does not fit the columns
	violates(Scope{TenantID: tenantA}, `INSERT INTO model_gateway_managed_refs (id, tenant_id, provider_id, kind, seq, origin, status, operation_id, key_hash)
		VALUES ($1, $2, $3, 'backend_token', 3, 'issued', 'creating', $4, 'sk-raw-key')`, ids.New(ids.ModelGatewayManagedRef), tenantA, provA, opA)
	violates(Scope{TenantID: tenantA}, `INSERT INTO model_gateway_managed_refs (id, tenant_id, provider_id, kind, seq, origin, status, operation_id, external_id)
		VALUES ($1, $2, $3, 'backend_token', 3, 'issued', 'creating', $4, 'sk-raw-key')`, ids.New(ids.ModelGatewayManagedRef), tenantA, provA, opA)
	// RLS: tenant B sees nothing of tenant A, cannot write into it; no scope sees nothing
	count := func(scope Scope) (ops, refs int) {
		t.Helper()
		must(s.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM model_gateway_operations), (SELECT count(*) FROM model_gateway_managed_refs)`).Scan(&ops, &refs)
		}))
		return ops, refs
	}
	if o, r := count(Scope{TenantID: tenantB}); o != 0 || r != 0 {
		t.Fatalf("tenant B sees %d operations, %d refs", o, r)
	}
	if o, r := count(Scope{}); o != 0 || r != 0 {
		t.Fatalf("no scope sees %d operations, %d refs", o, r)
	}
	if o, r := count(Scope{TenantID: tenantA}); o != 1 || r != 1 {
		t.Fatalf("tenant A sees %d operations, %d refs", o, r)
	}
	violates(Scope{TenantID: tenantB}, `INSERT INTO model_gateway_operations (id, tenant_id, provider_id, type) VALUES ($1, $2, $3, 'rotate_inference_key')`,
		ids.New(ids.Operation), tenantA, provA)
	// deleting the connection removes its operations and refs
	must(s.WithScopeTx(ctx, Scope{TenantID: tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM model_gateway_providers WHERE id = $1`, provA)
		return err
	}))
	if o, r := count(Scope{TenantID: tenantA}); o != 0 || r != 0 {
		t.Fatalf("after delete %d operations, %d refs", o, r)
	}
	// down and up again
	if _, err := migrator.DownTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
}
