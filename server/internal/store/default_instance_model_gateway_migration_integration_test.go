//go:build integration

package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func TestDefaultInstanceModelGatewayMigration(t *testing.T) {
	const previousVersion, version = int64(20261202120000), int64(20261204180000)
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
	exec := func(query string, args ...any) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	newTenant := func(slug, policy string) string {
		id := ids.New(ids.Tenant)
		exec(`INSERT INTO tenants (id, slug, name, plan_id, security_policy) VALUES ($1, $2, $2, 'pln_default', $3::jsonb)`, id, slug, policy)
		return id
	}
	addLegacyProvider := func(tenantID string) {
		exec(`INSERT INTO model_providers (id, tenant_id, type, name, api_key_enc, api_key_last4, models)
			VALUES ($1, $2, 'openai', 'legacy', decode('00', 'hex'), '0000', '[{"slug":"gpt-6"}]'::jsonb)`,
			ids.New(ids.ModelProvider), tenantID)
	}
	tLegacy := newTenant("legacy-only", `{}`)
	addLegacyProvider(tLegacy)

	tFresh := newTenant("fresh-empty", `{}`)

	tPublished := newTenant("already-published", `{}`)
	addLegacyProvider(tPublished)
	groupID := ids.New(ids.ModelRouteGroup)
	revID := ids.New(ids.ModelRouteRevision)
	exec(`INSERT INTO model_route_groups (id, tenant_id, name, model_slug, status) VALUES ($1, $2, 'g', 'g', 'draft')`,
		groupID, tPublished)
	exec(`INSERT INTO model_route_revisions (id, tenant_id, route_group_id, revision_no, strategy_snapshot, members_snapshot, published_at)
		VALUES ($1, $2, $3, 1, '{"strategy":"order"}'::jsonb, '[]'::jsonb, now())`,
		revID, tPublished, groupID)
	exec(`UPDATE model_route_groups SET status = 'published', published_revision_id = $1, published_at = now() WHERE tenant_id = $2 AND id = $3`,
		revID, tPublished, groupID)

	tExplicitOn := newTenant("explicit-on", `{"instance_model_gateway": true}`)
	addLegacyProvider(tExplicitOn)

	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}

	readPolicy := func(tenantID string) domain.SecurityPolicy {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
			t.Fatal(err)
		}
		var raw []byte
		if err := tx.QueryRowContext(ctx, `SELECT security_policy FROM tenants WHERE id = $1`, tenantID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		p, err := domain.ParseSecurityPolicy(raw)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	if readPolicy(tLegacy).InstanceModelGateway {
		t.Fatal("legacy tenant with model_providers and no published route group must keep instance_model_gateway=false")
	}
	if !readPolicy(tFresh).InstanceModelGateway {
		t.Fatal("empty tenant must inherit default instance_model_gateway=true")
	}
	if !readPolicy(tPublished).InstanceModelGateway {
		t.Fatal("tenant with a published route group must inherit default instance_model_gateway=true")
	}
	if !readPolicy(tExplicitOn).InstanceModelGateway {
		t.Fatal("tenant with explicit instance_model_gateway=true must keep true")
	}

	if _, err := migrator.DownTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.Up(ctx); err != nil {
		t.Fatal(err)
	}
}
