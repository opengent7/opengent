//go:build integration

package store

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestProjectDeleteCascadesMigrationAndInvariants(t *testing.T) {
	const previousVersion, cascadeVersion = int64(20261211120000), int64(20261212120000)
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
	if _, err := migrator.UpTo(ctx, previousVersion); err != nil {
		t.Fatalf("up to previous version: %v", err)
	}
	app, err := Open(ctx, url, 2, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	tenantA, tenantB := ids.New(ids.Tenant), ids.New(ids.Tenant)
	projectA, projectB := ids.New(ids.Project), ids.New(ids.Project)
	orphanProject := ids.New(ids.Project)
	userID := ids.New(ids.User)
	runtimeID := ids.New(ids.RuntimeVersion)
	instID := ids.New(ids.Instance)
	snapID := ids.New(ids.Snapshot)
	packID := snapID + "-0001"
	image := "registry.test/runtime@sha256:" + strings.Repeat("a", 64)

	// 1. Seed pre-migration data including historical orphan rows in all 6 sentinel project_id='' tables.
	if err := app.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name) VALUES ($1, 'u@example.com', 'U')`, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, agent_constraints)
			VALUES ($1, 'test', $2, 'test', '{}')`, runtimeID, image); err != nil {
			return err
		}
		for _, pair := range [][2]string{{tenantA, "ta"}, {tenantB, "tb"}} {
			if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone)
				VALUES ($1, $2, $2, 'pln_default', 'zh-CN', 'Asia/Shanghai')`, pair[0], pair[1]); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, 'tenant_admin')`, pair[0], userID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, 'PA', 'pa'), ($3, $4, 'PB', 'pb')`,
			projectA, tenantA, projectB, tenantB); err != nil {
			return err
		}

		// Seed tenant-scoped (project_id=''), projectA-scoped, and historical orphan rows across all 6 sentinel tables.
		for _, s := range []struct {
			id, scope, pid, name string
		}{
			{"sec_tenant", "tenant", "", "T_SEC"},
			{"sec_proj", "project", projectA, "P_SEC"},
			{"sec_orphan", "project", orphanProject, "O_SEC"},
		} {
			allowed := []string{}
			if s.scope == "tenant" {
				allowed = []string{projectA}
			}
			if _, err := tx.Exec(ctx, `INSERT INTO secrets (id, tenant_id, scope, project_id, name, type, env_name, value_enc, last4, allowed_project_ids)
				VALUES ($1, $2, $3, $4, $5, 'env', 'MY_ENV', '\x01', '1234', $6)`,
				s.id, tenantA, s.scope, s.pid, s.name, allowed); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO model_providers (id, tenant_id, type, name, api_key_enc, api_key_last4, allowed_project_ids)
			VALUES ('mpr_1', $1, 'anthropic', 'Anthropic', '\x01', '9999', $2)`, tenantA, []string{projectA}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO instance_classes (id, tenant_id, key, name, cpu_millis, memory_bytes, disk_bytes, allowed_project_ids)
			VALUES ('cls_1', $1, 'small', 'Small', 1000, $2, $3, $4)`, tenantA, int64(2<<30), int64(10<<30), []string{projectA}); err != nil {
			return err
		}
		for _, c := range []struct {
			pid, cid string
		}{
			{"", "cap_tenant"},
			{projectA, "cap_proj"},
			{orphanProject, "cap_orphan"},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO capability_assignments (tenant_id, project_id, capability_type, capability_id, mode)
				VALUES ($1, $2, 'skill', $3, 'default')`, tenantA, c.pid, c.cid); err != nil {
				return err
			}
		}
		for _, sk := range []struct {
			id, scope, pid, name string
		}{
			{"skl_tenant", "tenant", "", "t-skill"},
			{"skl_proj", "project", projectA, "p-skill"},
			{"skl_orphan", "project", orphanProject, "o-skill"},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO skills (id, tenant_id, scope, project_id, name)
				VALUES ($1, $2, $3, $4, $5)`, sk.id, tenantA, sk.scope, sk.pid, sk.name); err != nil {
				return err
			}
		}
		for _, m := range []struct {
			id, scope, pid, name string
		}{
			{"mcp_tenant", "tenant", "", "t-mcp"},
			{"mcp_proj", "project", projectA, "p-mcp"},
			{"mcp_orphan", "project", orphanProject, "o-mcp"},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO mcp_servers (id, tenant_id, scope, project_id, name, kind, config)
				VALUES ($1, $2, $3, $4, $5, 'remote', '{}')`, m.id, tenantA, m.scope, m.pid, m.name); err != nil {
				return err
			}
		}
		for _, ins := range []struct {
			id, scope, pid, name string
		}{
			{"ist_tenant", "tenant", "", "t-ins"},
			{"ist_proj", "project", projectA, "p-ins"},
			{"ist_orphan", "project", orphanProject, "o-ins"},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO instructions (id, tenant_id, scope, project_id, name, content, created_by)
				VALUES ($1, $2, $3, $4, $5, 'hello', $6)`, ins.id, tenantA, ins.scope, ins.pid, ins.name, userID); err != nil {
				return err
			}
		}
		for _, sub := range []struct {
			id, scope, pid, name string
		}{
			{"sba_tenant", "tenant", "", "t-sub"},
			{"sba_proj", "project", projectA, "p-sub"},
			{"sba_orphan", "project", orphanProject, "o-sub"},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO subagents (id, tenant_id, scope, project_id, name, prompt, created_by)
				VALUES ($1, $2, $3, $4, $5, 'prompt', $6)`, sub.id, tenantA, sub.scope, sub.pid, sub.name, userID); err != nil {
				return err
			}
		}

		// Seed a purged instance with rows across all 5 child tables whose FKs previously lacked ON DELETE CASCADE.
		if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
			(id, tenant_id, project_id, owner_id, name, state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level)
			VALUES ($1, $2, $3, $4, 'purged-inst', 'purged', 'small', 1000, $5, $6, $7, $8, 'standard')`,
			instID, tenantA, projectA, userID, int64(2<<30), int64(10<<30), runtimeID, image); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO instance_tunnel_tokens (id, tenant_id, instance_id, token_hash, expires_at)
			VALUES ('itt_1', $1, $2, 'hash_1', $3)`, tenantA, instID, time.Now().Add(time.Hour)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO snapshots (id, tenant_id, project_id, instance_id, owner_id, type, status, object_key, size_bytes, format_version, completed_at)
			VALUES ($1, $2, $3, $4, $5, 'manual', 'available', 'key_1', 128, 2, now())`,
			snapID, tenantA, projectA, instID, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO snapshot_packs (id, tenant_id, project_id, instance_id, owner_id, object_key, size_bytes)
			VALUES ($1, $2, $3, $4, $5, 'pack_key_1', 64)`, packID, tenantA, projectA, instID, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO snapshot_pack_refs (tenant_id, snapshot_id, pack_id) VALUES ($1, $2, $3)`, tenantA, snapID, packID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO instance_recoveries (instance_id, tenant_id, project_id, snapshot_id, backup_snapshot_id)
			VALUES ($1, $2, $3, $4, $4)`, instID, tenantA, projectA, snapID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed pre-migration fixtures: %v", err)
	}

	// 2. Apply migration 20261212120000 Up.
	if _, err := migrator.UpTo(ctx, cascadeVersion); err != nil {
		t.Fatalf("migrate up to %d: %v", cascadeVersion, err)
	}

	// Verify historical orphan rows were deleted while valid rows survived.
	for _, table := range []string{"secrets", "capability_assignments", "skills", "mcp_servers", "instructions", "subagents"} {
		if err := app.WithScopeTx(ctx, Scope{TenantID: tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			var orphanCount, validCount int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE tenant_id = $1 AND project_id = $2", tenantA, orphanProject).Scan(&orphanCount); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE tenant_id = $1", tenantA).Scan(&validCount); err != nil {
				return err
			}
			if orphanCount != 0 || validCount != 2 {
				t.Errorf("%s after migration: orphanCount=%d (want 0), validCount=%d (want 2)", table, orphanCount, validCount)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 3. Verify D-068 invariant: direct DELETE FROM snapshots is still blocked (NO ACTION) by instance_recoveries!
	err = app.WithScopeTx(ctx, Scope{TenantID: tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM snapshots WHERE tenant_id = $1 AND id = $2`, tenantA, snapID)
		return err
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
		t.Fatalf("direct DELETE FROM snapshots while referenced by instance_recoveries must fail with 23503 (D-068), got %v", err)
	}

	// 4. Verify cross-tenant project_id reference is rejected on generated column FK.
	err = app.WithScopeTx(ctx, Scope{TenantID: tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO secrets (id, tenant_id, scope, project_id, name, type, env_name, value_enc, last4)
			VALUES ('sec_xtenant', $1, 'project', $2, 'X', 'env', 'X', '\x01', '1234')`, tenantA, projectB)
		return err
	})
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
		t.Fatalf("cross-tenant project secret insert must fail with 23503, got %v", err)
	}

	// 5. Delete projectA and verify all child tables & project-scoped sentinel rows cascade cleanly.
	if err := app.WithScopeTx(ctx, Scope{TenantID: tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
		n, err := q.DeleteProject(ctx, sqlc.DeleteProjectParams{TenantID: tenantA, ID: projectA})
		if err != nil {
			return err
		}
		if n != 1 {
			t.Fatalf("DeleteProject rows = %d, want 1", n)
		}
		return nil
	}); err != nil {
		t.Fatalf("DeleteProject failed: %v", err)
	}

	if err := app.WithScopeTx(ctx, Scope{TenantID: tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for _, table := range []string{"agent_instances", "instance_tunnel_tokens", "snapshots", "snapshot_packs", "snapshot_pack_refs", "instance_recoveries"} {
			var c int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE tenant_id = $1", tenantA).Scan(&c); err != nil {
				return err
			}
			if c != 0 {
				t.Errorf("%s has %d rows after project delete, want 0", table, c)
			}
		}
		for _, table := range []string{"secrets", "capability_assignments", "skills", "mcp_servers", "instructions", "subagents"} {
			var projCount, tenantCount int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE tenant_id = $1 AND project_id <> ''", tenantA).Scan(&projCount); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE tenant_id = $1 AND project_id = ''", tenantA).Scan(&tenantCount); err != nil {
				return err
			}
			if projCount != 0 || tenantCount != 1 {
				t.Errorf("%s after project delete: projCount=%d (want 0), tenantCount=%d (want 1)", table, projCount, tenantCount)
			}
		}
		// Security red line: allowed_project_ids MUST NOT be array_removed to '{}' (which would open access to ALL projects!).
		for _, q := range []struct {
			name, sql string
		}{
			{"secrets", `SELECT allowed_project_ids FROM secrets WHERE tenant_id = $1 AND id = 'sec_tenant'`},
			{"model_providers", `SELECT allowed_project_ids FROM model_providers WHERE tenant_id = $1 AND id = 'mpr_1'`},
			{"instance_classes", `SELECT allowed_project_ids FROM instance_classes WHERE tenant_id = $1 AND id = 'cls_1'`},
		} {
			var allowed []string
			if err := tx.QueryRow(ctx, q.sql, tenantA).Scan(&allowed); err != nil {
				return err
			}
			if !slices.Equal(allowed, []string{projectA}) {
				t.Errorf("%s.allowed_project_ids = %v, want [%s] (must never be cleared to '{}')", q.name, allowed, projectA)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 6. Verify migration Down + Up roundtrip cleanly.
	if _, err := migrator.DownTo(ctx, previousVersion); err != nil {
		t.Fatalf("migrate down to %d: %v", previousVersion, err)
	}
	if _, err := migrator.UpTo(ctx, cascadeVersion); err != nil {
		t.Fatalf("re-migrate up to %d: %v", cascadeVersion, err)
	}
}

func TestProjectDeleteCascadesMigrateUnderNoBypassRLSOwner(t *testing.T) {
	const previousVersion = int64(20261211120000)
	ctx := context.Background()
	adminURL := startEmptyPostgres(t)

	// 1. Initialize database up to pre-cascade version using privileged role (historical 20261020070000 seeds platform pool under FORCE RLS).
	adminCfg, err := pgx.ParseConfig(adminURL)
	if err != nil {
		t.Fatal(err)
	}
	adminDB := stdlib.OpenDB(*adminCfg)
	defer func() { _ = adminDB.Close() }()
	migrator, err := goose.NewProvider(goose.DialectPostgres, adminDB, mustSub(migrations, "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.UpTo(ctx, previousVersion); err != nil {
		t.Fatalf("up to previous version: %v", err)
	}

	// 2. Create a NOSUPERUSER NOBYPASSRLS role and transfer ownership of all objects in public so it represents a non-superuser table owner upgrading to 20261212120000.
	adminConn, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = adminConn.Close(ctx) }()
	for _, stmt := range []string{
		`CREATE ROLE og_nobypass LOGIN PASSWORD 'secret' NOSUPERUSER NOBYPASSRLS`,
		`GRANT CREATE, USAGE ON SCHEMA public TO og_nobypass`,
		`DO $$ DECLARE r record; BEGIN
			FOR r IN SELECT tablename FROM pg_tables WHERE schemaname = 'public' LOOP
				EXECUTE format('ALTER TABLE public.%I OWNER TO og_nobypass', r.tablename);
			END LOOP;
			FOR r IN SELECT sequencename FROM pg_sequences WHERE schemaname = 'public' LOOP
				EXECUTE format('ALTER SEQUENCE public.%I OWNER TO og_nobypass', r.sequencename);
			END LOOP;
			FOR r IN SELECT p.oid::regprocedure AS sig FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = 'public' LOOP
				EXECUTE format('ALTER FUNCTION %s OWNER TO og_nobypass', r.sig);
			END LOOP;
		END $$`,
	} {
		if _, err := adminConn.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	// 3. Seed historical orphan rows across all 6 FORCE RLS sentinel tables.
	tx, err := adminDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	tenantA, orphanProj, userID := ids.New(ids.Tenant), ids.New(ids.Project), ids.New(ids.User)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`SELECT set_config('app.platform_scope', 'on', true)`, nil},
		{`INSERT INTO users (id, email, name) VALUES ($1, 'u@example.com', 'U')`, []any{userID}},
		{`INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone) VALUES ($1, 'ta', 'ta', 'pln_default', 'zh-CN', 'Asia/Shanghai')`, []any{tenantA}},
		{`INSERT INTO secrets (id, tenant_id, scope, project_id, name, type, env_name, value_enc, last4, allowed_project_ids) VALUES ('sec_o', $1, 'project', $2, 'O', 'env', 'E', '\x01', '1234', '{}')`, []any{tenantA, orphanProj}},
		{`INSERT INTO capability_assignments (tenant_id, project_id, capability_type, capability_id, mode) VALUES ($1, $2, 'skill', 'cap_o', 'default')`, []any{tenantA, orphanProj}},
		{`INSERT INTO skills (id, tenant_id, scope, project_id, name) VALUES ('skl_o', $1, 'project', $2, 'o-skill')`, []any{tenantA, orphanProj}},
		{`INSERT INTO mcp_servers (id, tenant_id, scope, project_id, name, kind, config) VALUES ('mcp_o', $1, 'project', $2, 'o-mcp', 'remote', '{}')`, []any{tenantA, orphanProj}},
		{`INSERT INTO instructions (id, tenant_id, scope, project_id, name, content, created_by) VALUES ('ist_o', $1, 'project', $2, 'o-ins', 'x', $3)`, []any{tenantA, orphanProj, userID}},
		{`INSERT INTO subagents (id, tenant_id, scope, project_id, name, prompt, created_by) VALUES ('sba_o', $1, 'project', $2, 'o-sub', 'x', $3)`, []any{tenantA, orphanProj, userID}},
	} {
		if _, err := tx.ExecContext(ctx, q.sql, q.args...); err != nil {
			_ = tx.Rollback()
			t.Fatalf("seed %s: %v", q.sql, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// 4. store.Migrate must succeed as NOSUPERUSER NOBYPASSRLS table owner despite historical orphan rows.
	ownerURL := "postgres://og_nobypass:secret@" + adminCfg.Host + ":" + strconv.Itoa(int(adminCfg.Port)) + "/" + adminCfg.Database + "?sslmode=disable"
	if err := Migrate(ctx, ownerURL, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("Migrate under NOBYPASSRLS owner failed: %v", err)
	}
}
