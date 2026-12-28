//go:build integration

package store

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

func migrateAsAdminThenHandOverToNoBypassOwner(t *testing.T, version int64) (*sql.DB, string) {
	t.Helper()
	ctx := context.Background()
	adminURL := startEmptyPostgres(t)
	adminCfg, err := pgx.ParseConfig(adminURL)
	if err != nil {
		t.Fatal(err)
	}
	adminDB := stdlib.OpenDB(*adminCfg)
	t.Cleanup(func() { _ = adminDB.Close() })
	migrator, err := goose.NewProvider(goose.DialectPostgres, adminDB, mustSub(migrations, "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatalf("up to %d: %v", version, err)
	}
	role := uniqueTestRole("og_nobypass")
	if _, err := adminDB.ExecContext(ctx, `CREATE ROLE `+role+` LOGIN PASSWORD 'secret' NOSUPERUSER NOBYPASSRLS`); err != nil {
		t.Fatalf("create role %s: %v", role, err)
	}
	cleanupTestRole(t, adminDB, role)
	for _, stmt := range []string{
		`GRANT CREATE, USAGE ON SCHEMA public TO ` + role,
		`DO $$ DECLARE r record; BEGIN
			FOR r IN SELECT tablename FROM pg_tables WHERE schemaname = 'public' LOOP
				EXECUTE format('ALTER TABLE public.%I OWNER TO ` + role + `', r.tablename);
			END LOOP;
			FOR r IN SELECT sequencename FROM pg_sequences WHERE schemaname = 'public' LOOP
				EXECUTE format('ALTER SEQUENCE public.%I OWNER TO ` + role + `', r.sequencename);
			END LOOP;
			FOR r IN SELECT p.oid::regprocedure AS sig FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = 'public' LOOP
				EXECUTE format('ALTER FUNCTION %s OWNER TO ` + role + `', r.sig);
			END LOOP;
		END $$`,
	} {
		if _, err := adminDB.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	ownerURL, err := storetest.ReplaceCredentials(adminURL, role, "secret")
	if err != nil {
		t.Fatalf("rewrite owner credentials: %v", err)
	}
	return adminDB, ownerURL
}

func execPlatformScoped(t *testing.T, db *sql.DB, stmts ...string) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	for _, s := range stmts {
		if _, err := tx.ExecContext(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestLifecyclePolicyCheckpointUnderNoBypassRLSOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	adminDB, ownerURL := migrateAsAdminThenHandOverToNoBypassOwner(t, 20261015153641)
	tenant, user := ids.New(ids.Tenant), ids.New(ids.User)
	execPlatformScoped(t, adminDB,
		`INSERT INTO users (id, email, name) VALUES ('`+user+`', 'u@example.com', 'U')`,
		`INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone) VALUES ('`+tenant+`', 'ta', 'ta', 'pln_default', 'zh-CN', 'Asia/Shanghai')`,
		`INSERT INTO lifecycle_policies (id, tenant_id, level, scope_id, updated_by) VALUES
			('lcp_tenant', '`+tenant+`', 'tenant', '`+tenant+`', '`+user+`'),
			('lcp_orphan_project', '`+tenant+`', 'project', 'prj_missing', '`+user+`'),
			('lcp_orphan_instance', '`+tenant+`', 'instance', 'ins_missing', '`+user+`')`,
	)

	if err := Migrate(ctx, ownerURL, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("Migrate under NOBYPASSRLS owner failed: %v", err)
	}

	var ids []string
	rows, err := adminDB.QueryContext(ctx, `SELECT id FROM lifecycle_policies ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if got := strings.Join(ids, ","); got != "lcp_tenant" {
		t.Fatalf("lifecycle policies after migrate = %q, want only lcp_tenant", got)
	}
}

func TestSnapshotPackOwnerRepairUnderNoBypassRLSOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	adminDB, ownerURL := migrateAsAdminThenHandOverToNoBypassOwner(t, 20261217164500)
	tenant, project, inst := ids.New(ids.Tenant), ids.New(ids.Project), ids.New(ids.Instance)
	oldOwner, newOwner, runtimeID := ids.New(ids.User), ids.New(ids.User), ids.New(ids.RuntimeVersion)
	image := "registry.test/runtime@sha256:" + strings.Repeat("a", 64)
	execPlatformScoped(t, adminDB,
		`INSERT INTO users (id, email, name) VALUES ('`+oldOwner+`', 'old@example.com', 'O'), ('`+newOwner+`', 'new@example.com', 'N')`,
		`INSERT INTO runtime_versions (id, version, image_ref, t3_version, agent_constraints) VALUES ('`+runtimeID+`', 'test', '`+image+`', 'test', '{}')`,
		`INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone) VALUES ('`+tenant+`', 'ta', 'ta', 'pln_default', 'zh-CN', 'Asia/Shanghai')`,
		`INSERT INTO projects (id, tenant_id, name, slug) VALUES ('`+project+`', '`+tenant+`', 'P', 'p')`,
		`INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level)
			VALUES ('`+inst+`', '`+tenant+`', '`+project+`', '`+newOwner+`', 'i', 'stopped', 'small', 1000, 1073741824, 1073741824, '`+runtimeID+`', '`+image+`', 'standard')`,
		`INSERT INTO snapshot_packs (id, tenant_id, project_id, instance_id, owner_id, object_key, size_bytes)
			VALUES ('pack_stale', '`+tenant+`', '`+project+`', '`+inst+`', '`+oldOwner+`', 'k', 64)`,
	)

	if err := Migrate(ctx, ownerURL, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("Migrate under NOBYPASSRLS owner failed: %v", err)
	}

	var owner string
	if err := adminDB.QueryRowContext(ctx, `SELECT owner_id FROM snapshot_packs WHERE id = 'pack_stale'`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner != newOwner {
		t.Fatalf("pack owner = %s, want current instance owner %s", owner, newOwner)
	}
}
