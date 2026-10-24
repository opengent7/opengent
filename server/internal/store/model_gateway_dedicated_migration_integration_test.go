//go:build integration

package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 专属后端级别的迁移（PR E.5，20261025030000）：已有连接升级后没有确认、平台开关默认关闭，生成列给出推理 / 管理地址的主机比较键；
// SQL 函数 og_backend_host_key 与 Go 的 domain.BackendHostKey 对同一组用例逐字相同；确认人与时间必须同时有或同时没有；跨租户唯一性
// 查询只在平台作用域内看到其他租户（租户作用域内什么也看不到）；回退删除列与函数，并能再次前进。
func TestModelGatewayDedicatedMigration(t *testing.T) {
	const previousVersion, version = int64(20261025020000), int64(20261025030000)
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
	tenantA, tenantB, user := seed(t, s)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	cpaA, cpaB := ids.New(ids.ModelGatewayProvider), ids.New(ids.ModelGatewayProvider)
	insert := func(tenant, id, inference string) {
		must(s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			secret := ids.New(ids.Secret)
			if _, err := tx.Exec(ctx, `INSERT INTO secrets (id, tenant_id, scope, name, type, value_enc, last4, purpose)
				VALUES ($1, $2, 'tenant', $1, 'api_key', '\x01', 'abcd', 'backend_inference')`, secret, tenant); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO model_gateway_providers (id, tenant_id, plugin_key, provider_kind, name, inference_base_url,
				inference_secret_id) VALUES ($1, $2, 'cliproxyapi', 'external_connector', $1, $3, $4)`, id, tenant, inference, secret)
			return err
		}))
	}
	insert(tenantA, cpaA, "https://CPA.example.com/v1")
	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	insert(tenantB, cpaB, "http://cpa-b.example.com:8317")
	// tenant B's backend reported the address tenant A uses (a DNS alias of the same backend)
	must(s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET management_backend_key = 'cpa.example.com:443' WHERE id = $1`, cpaB)
		return err
	}))

	// the existing connection: no attestation, keys generated; the switch is off for every plugin
	must(s.WithScopeTx(ctx, Scope{TenantID: tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		// raw SQL: the generated row type follows the newest schema (later migrations add columns)
		var attestedAt pgtype.Timestamptz
		var attestedBy, inferenceKey, managementKey pgtype.Text
		var backendKey string
		if err := tx.QueryRow(ctx, `SELECT dedicated_attested_at, dedicated_attested_by, inference_host_key, management_host_key,
			management_backend_key FROM model_gateway_providers WHERE tenant_id = $1 AND id = $2`, tenantA, cpaA).
			Scan(&attestedAt, &attestedBy, &inferenceKey, &managementKey, &backendKey); err != nil {
			return err
		}
		if attestedAt.Valid || attestedBy.Valid || inferenceKey.String != "cpa.example.com:443" || managementKey.String != "" || backendKey != "" {
			t.Errorf("upgraded connection %v %v %q %q %q", attestedAt, attestedBy, inferenceKey.String, managementKey.String, backendKey)
		}
		states, err := q.ListTenantModelGatewayPluginStates(ctx, tenantA)
		for _, st := range states {
			if st.AllowDedicatedManagement {
				t.Errorf("switch on after the upgrade: %+v", st)
			}
		}
		return err
	}))

	// SQL and Go agree on the comparison key
	for _, in := range []string{
		"https://API.Example.com/v1", "https://api.example.com.:8443/x", "http://api.example.com", "HTTPS://user:pw@api.example.com/",
		"https://[2001:db8::1]:9000/v1", "http://10.0.0.5:", "https://api.example.com?x=1", "https://api.example.com#frag", "",
		"api.example.com", "https://", "https://./", "ftp://files.example.com/a", "https://sub2api:8080", "http://opengent-sub2api.ns.svc:8080/v1",
		"https://a.example.com:443", "http://A.EXAMPLE.COM:80/", "https://xn--fiq228c.example.com/", "https://api.example.com:/",
	} {
		var got string
		must(s.Pool().QueryRow(ctx, `SELECT og_backend_host_key($1)`, in).Scan(&got))
		if want := domain.BackendHostKey(in); got != want {
			t.Errorf("%q: SQL %q, Go %q", in, got, want)
		}
	}

	// attestation: both or neither
	err = s.WithScope(ctx, Scope{TenantID: tenantA}, func(q *sqlc.Queries) error {
		_, err := q.SetModelGatewayProviderDedicatedAttestation(ctx, sqlc.SetModelGatewayProviderDedicatedAttestationParams{
			TenantID: tenantA, ID: cpaA, DedicatedAttestedBy: pgtype.Text{String: user, Valid: true},
		})
		return err
	})
	if err == nil {
		t.Fatal("an attestation without a time must be rejected")
	}

	// the uniqueness check: only the platform scope sees other tenants; it is a boolean
	shared := func(scope Scope, tenant string, keys ...string) bool {
		var out bool
		must(s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			var err error
			out, err = q.ModelGatewayBackendSharedAcrossTenants(ctx, sqlc.ModelGatewayBackendSharedAcrossTenantsParams{TenantID: tenant, Keys: keys})
			return err
		}))
		return out
	}
	platform := Scope{Platform: true, ReadOnly: true}
	if !shared(platform, tenantA, "cpa.example.com:443") || shared(platform, tenantB, "cpa-b.example.com:8317") ||
		!shared(platform, tenantA, "cpa-b.example.com:8317") || shared(platform, tenantA, "other.example.com:443") {
		t.Fatal("platform-scope uniqueness check")
	}
	if shared(Scope{TenantID: tenantA}, tenantA, "cpa.example.com:443") {
		t.Fatal("a tenant scope sees other tenants' connections")
	}

	// down and up again
	if _, err := migrator.DownTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	var cols int
	must(s.Pool().QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'model_gateway_providers'
		AND column_name IN ('dedicated_attested_by', 'dedicated_attested_at', 'management_backend_key', 'inference_host_key', 'management_host_key')`).Scan(&cols))
	var fn int
	must(s.Pool().QueryRow(ctx, `SELECT count(*) FROM pg_proc WHERE proname = 'og_backend_host_key'`).Scan(&fn))
	if cols != 0 || fn != 0 {
		t.Fatalf("down left %d columns, %d functions", cols, fn)
	}
	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
}
