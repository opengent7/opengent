//go:build integration

package store

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var platformTables = map[string]string{
	"signup_requests":       "自助注册申请：租户在批准后才创建，tenant_id 只回填结果（20261020000000_signup.sql）",
	"runtime_verifications": "Runtime 版本的平台验证记录，tenant_id 只是验证所用的租户（20261020030000_runtime_verifications.sql）",
}

func TestTenantTablesHaveRLS(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	rows, err := s.Pool().Query(context.Background(), `
		SELECT c.relname,
		       c.relrowsecurity AND c.relforcerowsecurity,
		       EXISTS (SELECT 1 FROM pg_policy p WHERE p.polrelid = c.oid),
		       EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'tenant_id' AND NOT a.attisdropped),
		       EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'project_id' AND NOT a.attisdropped)
		  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p')
		 ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	tenantTables := 0
	for rows.Next() {
		var name string
		var forced, policy, tenant, project bool
		if err := rows.Scan(&name, &forced, &policy, &tenant, &project); err != nil {
			t.Fatal(err)
		}
		if project && !tenant {
			t.Errorf("%s has project_id but no tenant_id", name)
		}
		if !tenant {
			continue
		}
		tenantTables++
		if _, ok := platformTables[name]; ok {
			if forced {
				t.Errorf("%s now has RLS: remove it from platformTables", name)
			}
			continue
		}
		if !forced || !policy {
			t.Errorf("%s has tenant_id but RLS is not enabled and forced with a policy (ENABLE + FORCE ROW LEVEL SECURITY, CREATE POLICY)", name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if tenantTables == 0 {
		t.Fatal("no tables with tenant_id found")
	}
}

func TestAllRLSPoliciesUseInitPlanHelpers(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()

	rows, err := s.Pool().Query(ctx, `
		SELECT tablename, policyname, cmd, COALESCE(qual, ''), COALESCE(with_check, '')
		  FROM pg_catalog.pg_policies
		 WHERE schemaname = 'public'
		 ORDER BY tablename, policyname`)
	if err != nil {
		t.Fatalf("query pg_policies: %v", err)
	}
	defer rows.Close()

	var totalPolicies int
	var sawPoolLock bool
	for rows.Next() {
		var table, policy, cmd, qual, withCheck string
		if err := rows.Scan(&table, &policy, &cmd, &qual, &withCheck); err != nil {
			t.Fatal(err)
		}
		totalPolicies++
		if qual != "" && hasUnwrappedScopeHelper(stripSQLCommentsAndStrings(qual)) {
			t.Errorf("policy %s.%s (%s) USING has unwrapped or double-wrapped scope helper: %s", table, policy, cmd, qual)
		}
		if withCheck != "" && hasUnwrappedScopeHelper(stripSQLCommentsAndStrings(withCheck)) {
			t.Errorf("policy %s.%s (%s) WITH CHECK has unwrapped or double-wrapped scope helper: %s", table, policy, cmd, withCheck)
		}
		if table == "target_nodes" && policy == "target_nodes_pool_lock" {
			sawPoolLock = true
			if withCheck != "false" {
				t.Errorf("target_nodes_pool_lock WITH CHECK mutated to %q, want \"false\"", withCheck)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if totalPolicies == 0 {
		t.Fatal("no RLS policies found in public schema")
	}
	if !sawPoolLock {
		t.Fatal("expected target_nodes_pool_lock policy to exist")
	}

	var fnSrc string
	if err := s.Pool().QueryRow(ctx, `
		SELECT p.prosrc
		  FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		 WHERE n.nspname = 'public' AND p.proname = 'app_pool_target_readable'`).Scan(&fnSrc); err != nil {
		t.Fatalf("query app_pool_target_readable: %v", err)
	}
	if hasUnwrappedScopeHelper(fnSrc) {
		t.Errorf("app_pool_target_readable has unwrapped or double-wrapped scope helper: %s", fnSrc)
	}
}

func TestRLSInitPlanCrossTenantIsolationAndWithCheck(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()

	tenantA, tenantB, userA := seed(t, s)
	var projA string
	if err := s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id FROM projects WHERE tenant_id = $1 LIMIT 1`, tenantA).Scan(&projA)
	}); err != nil {
		t.Fatalf("lookup tenantA project: %v", err)
	}

	if err := s.WithScopeTx(ctx, Scope{}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM projects`).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Fatalf("empty scope saw %d projects, want 0", n)
		}
		return nil
	}); err != nil {
		t.Fatalf("empty scope check: %v", err)
	}

	if err := s.WithScopeTx(ctx, Scope{TenantID: tenantB, UserID: userA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var leaked int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM projects WHERE tenant_id = $1`, tenantA).Scan(&leaked); err != nil {
			return err
		}
		if leaked != 0 {
			t.Fatalf("tenant B saw %d projects belonging to tenant A", leaked)
		}
		tag, err := tx.Exec(ctx, `UPDATE projects SET name = 'hijacked' WHERE id = $1`, projA)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 0 {
			t.Fatalf("tenant B UPDATE against tenant A project affected %d rows, want 0", tag.RowsAffected())
		}
		return nil
	}); err != nil {
		t.Fatalf("cross-tenant select/update check: %v", err)
	}

	err := s.WithScopeTx(ctx, Scope{TenantID: tenantB, UserID: userA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, 'forged', 'forged')`, ids.New(ids.Project), tenantA)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("cross-tenant INSERT must be rejected by RLS WITH CHECK, got %v", err)
	}

	err = s.WithScopeTx(ctx, Scope{TenantID: tenantA, UserID: userA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE projects SET tenant_id = $1 WHERE id = $2`, tenantB, projA)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("cross-tenant UPDATE reassigning tenant_id must be rejected by RLS WITH CHECK, got %v", err)
	}
}

func TestRLSInitPlanMigrationEmptySearchPathAndStringLiterals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, url := startPostgres(t)

	raw, err := fs.ReadFile(migrations, "migrations/20261230030000_rls_initplan_policies.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	upSection, downSection, ok := strings.Cut(string(raw), "-- +goose Down")
	if !ok {
		t.Fatal("missing -- +goose Down")
	}
	stripGoose := func(s string) string {
		var b strings.Builder
		for _, line := range strings.Split(s, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "-- +goose ") {
				continue
			}
			b.WriteString(line)
			b.WriteByte('\n')
		}
		return b.String()
	}
	upSQL := stripGoose(upSection)
	downSQL := stripGoose(downSection)

	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		CREATE TABLE public.rls_literal_guard_probe (
			tenant_id text NOT NULL,
			note text NOT NULL,
			"user's_tag" text NOT NULL,
			"x (SELECT app_tenant_id()) y" text NOT NULL,
			"app_tenant_id()" text NOT NULL,
			"a""b app_tenant_id()" text NOT NULL
		);
		ALTER TABLE public.rls_literal_guard_probe ENABLE ROW LEVEL SECURITY;
		ALTER TABLE public.rls_literal_guard_probe FORCE ROW LEVEL SECURITY;
		CREATE POLICY probe_literal_mix ON public.rls_literal_guard_probe
			USING (
				note = 'x app_tenant_id()'
				OR note = 'it''s app_platform_scope()'
				OR note = E'it\'s app_user_id() \\'' end'
				OR note = E'line1\n\'app_user_id()\' \\'
				OR note = '租户 app_tenant_id()'
				OR "user's_tag" = '(SELECT app_tenant_id())'
				OR "x (SELECT app_tenant_id()) y" = '__og_tok_q1__'
				OR "app_tenant_id()" = 'ok'
				OR "a""b app_tenant_id()" = 'ok'
				OR app_platform_scope()
				OR tenant_id = app_tenant_id()
			)
			WITH CHECK (
				note <> 'x app_tenant_id()'
				AND "x (SELECT app_tenant_id()) y" <> ''
				AND (app_platform_scope() OR tenant_id = app_tenant_id())
			);
		CREATE POLICY probe_literal_only ON public.rls_literal_guard_probe FOR SELECT
			USING (note = 'x app_tenant_id()' OR "app_tenant_id()" = 'y' OR "x (SELECT app_tenant_id()) y" = 'z');
	`); err != nil {
		t.Fatalf("create probe table/policies: %v", err)
	}

	if _, err := tx.Exec(ctx, `SET LOCAL search_path = ''`); err != nil {
		t.Fatalf("set empty search_path: %v", err)
	}
	var initialSearchPath string
	if err := tx.QueryRow(ctx, `SELECT pg_catalog.current_setting('search_path')`).Scan(&initialSearchPath); err != nil {
		t.Fatalf("read initial search_path: %v", err)
	}
	assertSearchPathEmpty := func(step string) {
		t.Helper()
		var sp string
		var schemas []string
		if err := tx.QueryRow(ctx, `SELECT pg_catalog.current_setting('search_path'), pg_catalog.current_schemas(false)`).Scan(&sp, &schemas); err != nil {
			t.Fatalf("%s: read search_path: %v", step, err)
		}
		if len(schemas) != 0 || sp != initialSearchPath {
			t.Fatalf("%s: search_path leaked as %q (schemas=%v), want %q ([])", step, sp, schemas, initialSearchPath)
		}
	}

	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("down under empty search_path: %v", err)
	}
	assertSearchPathEmpty("after down")

	var mixQualDown, mixCheckDown string
	if err := tx.QueryRow(ctx, `SELECT qual, with_check FROM pg_catalog.pg_policies WHERE schemaname = 'public' AND tablename = 'rls_literal_guard_probe' AND policyname = 'probe_literal_mix'`).Scan(&mixQualDown, &mixCheckDown); err != nil {
		t.Fatalf("query probe_literal_mix after down: %v", err)
	}
	for _, wantPreservedDown := range []string{
		"'(SELECT app_tenant_id())'",
		`"x (SELECT app_tenant_id()) y"`,
		`"app_tenant_id()"`,
		`"a""b app_tenant_id()"`,
	} {
		if !strings.Contains(mixQualDown, wantPreservedDown) {
			t.Fatalf("down altered protected token %s in probe_literal_mix USING:\n%s", wantPreservedDown, mixQualDown)
		}
	}
	if !strings.Contains(mixCheckDown, `"x (SELECT app_tenant_id()) y"`) {
		t.Fatalf("down altered double-quoted ident in probe_literal_mix WITH CHECK:\n%s", mixCheckDown)
	}

	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("first up under empty search_path: %v", err)
	}
	assertSearchPathEmpty("after first up")

	var mixQualUp, mixCheckUp, litOnlyQualUp string
	if err := tx.QueryRow(ctx, `SELECT qual, with_check FROM pg_catalog.pg_policies WHERE schemaname = 'public' AND tablename = 'rls_literal_guard_probe' AND policyname = 'probe_literal_mix'`).Scan(&mixQualUp, &mixCheckUp); err != nil {
		t.Fatalf("query probe_literal_mix after up: %v", err)
	}
	if err := tx.QueryRow(ctx, `SELECT qual FROM pg_catalog.pg_policies WHERE schemaname = 'public' AND tablename = 'rls_literal_guard_probe' AND policyname = 'probe_literal_only'`).Scan(&litOnlyQualUp); err != nil {
		t.Fatalf("query probe_literal_only after up: %v", err)
	}

	for _, wantProtected := range []string{
		"'x app_tenant_id()'",
		"'it''s app_platform_scope()'",
		`'it''s app_user_id() \'' end'`,
		"'line1\n''app_user_id()'' \\'",
		"'租户 app_tenant_id()'",
		"'(SELECT app_tenant_id())'",
		`"x (SELECT app_tenant_id()) y"`,
		"'__og_tok_q1__'",
		`"app_tenant_id()"`,
		`"a""b app_tenant_id()"`,
	} {
		if !strings.Contains(mixQualUp, wantProtected) {
			t.Errorf("up mutated or lost protected token %s in probe_literal_mix USING:\n%s", wantProtected, mixQualUp)
		}
	}
	if !strings.Contains(mixCheckUp, "'x app_tenant_id()'") || !strings.Contains(mixCheckUp, `"x (SELECT app_tenant_id()) y"`) {
		t.Errorf("up mutated protected token in probe_literal_mix WITH CHECK:\n%s", mixCheckUp)
	}
	if !strings.Contains(litOnlyQualUp, `"x (SELECT app_tenant_id()) y"`) ||
		!strings.Contains(litOnlyQualUp, `"app_tenant_id()"`) ||
		!strings.Contains(litOnlyQualUp, "'x app_tenant_id()'") ||
		strings.Contains(litOnlyQualUp, "public.app_") {
		t.Errorf("up should leave literal-and-quoted-ident-only policy untouched, got: %s", litOnlyQualUp)
	}
	if hasUnwrappedScopeHelper(stripSQLCommentsAndStrings(mixQualUp)) {
		t.Errorf("probe_literal_mix USING still has unwrapped code helper: %s", mixQualUp)
	}
	if hasUnwrappedScopeHelper(stripSQLCommentsAndStrings(mixCheckUp)) {
		t.Errorf("probe_literal_mix WITH CHECK still has unwrapped code helper: %s", mixCheckUp)
	}

	for _, pol := range []string{"target_nodes_pool_read", "target_nodes_pool_lock"} {
		var q, wc string
		if err := tx.QueryRow(ctx, `SELECT COALESCE(qual, ''), COALESCE(with_check, '') FROM pg_catalog.pg_policies WHERE schemaname = 'public' AND tablename = 'target_nodes' AND policyname = $1`, pol).Scan(&q, &wc); err != nil {
			t.Fatalf("query %s: %v", pol, err)
		}
		if hasUnwrappedScopeHelper(stripSQLCommentsAndStrings(q)) {
			t.Errorf("%s still has unwrapped helper after up under empty search_path: %s", pol, q)
		}
		if pol == "target_nodes_pool_lock" && wc != "false" {
			t.Errorf("target_nodes_pool_lock WITH CHECK = %q, want false", wc)
		}
	}

	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("second up under empty search_path: %v", err)
	}
	assertSearchPathEmpty("after second up")
	var mixQualUp2 string
	if err := tx.QueryRow(ctx, `SELECT qual FROM pg_catalog.pg_policies WHERE schemaname = 'public' AND tablename = 'rls_literal_guard_probe' AND policyname = 'probe_literal_mix'`).Scan(&mixQualUp2); err != nil {
		t.Fatalf("query probe_literal_mix after second up: %v", err)
	}
	if mixQualUp2 != mixQualUp {
		t.Fatalf("second up changed policy expression:\nbefore: %s\nafter:  %s", mixQualUp, mixQualUp2)
	}

	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("second down under empty search_path: %v", err)
	}
	assertSearchPathEmpty("after second down")
	var mixQualDown2, mixCheckDown2 string
	if err := tx.QueryRow(ctx, `SELECT qual, with_check FROM pg_catalog.pg_policies WHERE schemaname = 'public' AND tablename = 'rls_literal_guard_probe' AND policyname = 'probe_literal_mix'`).Scan(&mixQualDown2, &mixCheckDown2); err != nil {
		t.Fatalf("query probe_literal_mix after second down: %v", err)
	}
	if mixQualDown2 != mixQualDown || mixCheckDown2 != mixCheckDown {
		t.Fatalf("second down diverged from first down:\nqual1:  %s\nqual2:  %s\ncheck1: %s\ncheck2: %s", mixQualDown, mixQualDown2, mixCheckDown, mixCheckDown2)
	}
}

type policyCatalogMeta struct {
	schema     string
	table      string
	policy     string
	permissive string
	roles      string
	cmd        string
}

type policyCatalogEntry struct {
	meta      policyCatalogMeta
	qual      string
	withCheck string
}

type rlsProbeOutcome struct {
	name      string
	rows      int64
	rlsDenied bool
	errCode   string
}

type rlsEquivalenceFixture struct {
	tenantA    string
	tenantB    string
	userA      string
	projA      string
	poolTarget string
	poolNode   string
	grantA     string
}

func snapshotPublicPolicies(ctx context.Context, t *testing.T, db *sql.DB) ([]policyCatalogMeta, []policyCatalogEntry) {
	t.Helper()
	rows, err := db.QueryContext(ctx, `
		SELECT schemaname, tablename, policyname, permissive,
		       array_to_string(roles, ','), cmd,
		       COALESCE(qual, ''), COALESCE(with_check, '')
		  FROM pg_catalog.pg_policies
		 WHERE schemaname = 'public'
		 ORDER BY tablename, policyname`)
	if err != nil {
		t.Fatalf("snapshot pg_policies: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var metas []policyCatalogMeta
	var entries []policyCatalogEntry
	for rows.Next() {
		var e policyCatalogEntry
		if err := rows.Scan(&e.meta.schema, &e.meta.table, &e.meta.policy, &e.meta.permissive, &e.meta.roles, &e.meta.cmd, &e.qual, &e.withCheck); err != nil {
			t.Fatalf("scan pg_policies: %v", err)
		}
		metas = append(metas, e.meta)
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate pg_policies: %v", err)
	}
	return metas, entries
}

var errRollbackProbe = errors.New("rollback rls equivalence probe")

func runRLSProbe(ctx context.Context, t *testing.T, s *Store, scope Scope, name string, fn func(pgx.Tx) (int64, error)) rlsProbeOutcome {
	t.Helper()
	var out rlsProbeOutcome
	out.name = name
	err := s.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		n, execErr := fn(tx)
		out.rows = n
		if execErr != nil {
			return execErr
		}
		return errRollbackProbe
	})
	if err == nil || errors.Is(err, errRollbackProbe) {
		return out
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		out.errCode = pgErr.Code
		if pgErr.Code == "42501" && strings.Contains(pgErr.Message, "row-level security") {
			out.rlsDenied = true
			return out
		}
	}
	t.Fatalf("probe %s returned unexpected non-RLS error: %v", name, err)
	return out
}

func captureRLSBehaviorMatrix(ctx context.Context, t *testing.T, s *Store, fx rlsEquivalenceFixture) []rlsProbeOutcome {
	t.Helper()
	scopes := []struct {
		label string
		scope Scope
	}{
		{label: "same_tenant", scope: Scope{TenantID: fx.tenantA, UserID: fx.userA}},
		{label: "cross_tenant", scope: Scope{TenantID: fx.tenantB, UserID: fx.userA}},
		{label: "empty_scope", scope: Scope{}},
		{label: "platform_scope", scope: Scope{Platform: true}},
	}

	const poolTenant = "tnt_0000000000000000000000000p"
	var results []rlsProbeOutcome
	for _, sc := range scopes {
		pfx := sc.label + "/"

		results = append(results,
			runRLSProbe(ctx, t, s, sc.scope, pfx+"tenant_projects_select_a", func(tx pgx.Tx) (int64, error) {
				var n int64
				err := tx.QueryRow(ctx, `SELECT count(*) FROM projects WHERE id = $1`, fx.projA).Scan(&n)
				return n, err
			}),
			runRLSProbe(ctx, t, s, sc.scope, pfx+"tenant_projects_insert_a", func(tx pgx.Tx) (int64, error) {
				tag, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, 'probe-a', 'probe-a')`, ids.New(ids.Project), fx.tenantA)
				return tag.RowsAffected(), err
			}),
			runRLSProbe(ctx, t, s, sc.scope, pfx+"tenant_projects_insert_b", func(tx pgx.Tx) (int64, error) {
				tag, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, 'probe-b', 'probe-b')`, ids.New(ids.Project), fx.tenantB)
				return tag.RowsAffected(), err
			}),
			runRLSProbe(ctx, t, s, sc.scope, pfx+"tenant_projects_update_a", func(tx pgx.Tx) (int64, error) {
				tag, err := tx.Exec(ctx, `UPDATE projects SET name = 'renamed' WHERE id = $1`, fx.projA)
				return tag.RowsAffected(), err
			}),
			runRLSProbe(ctx, t, s, sc.scope, pfx+"tenant_projects_update_reassign_tenant", func(tx pgx.Tx) (int64, error) {
				tag, err := tx.Exec(ctx, `UPDATE projects SET tenant_id = $1 WHERE id = $2`, fx.tenantB, fx.projA)
				return tag.RowsAffected(), err
			}),
			runRLSProbe(ctx, t, s, sc.scope, pfx+"tenant_projects_delete_a", func(tx pgx.Tx) (int64, error) {
				tag, err := tx.Exec(ctx, `DELETE FROM projects WHERE id = $1`, fx.projA)
				return tag.RowsAffected(), err
			}),

			runRLSProbe(ctx, t, s, sc.scope, pfx+"platform_pool_grants_select_a", func(tx pgx.Tx) (int64, error) {
				var n int64
				err := tx.QueryRow(ctx, `SELECT count(*) FROM target_pool_grants WHERE id = $1`, fx.grantA).Scan(&n)
				return n, err
			}),
			runRLSProbe(ctx, t, s, sc.scope, pfx+"platform_pool_grants_insert", func(tx pgx.Tx) (int64, error) {
				tag, err := tx.Exec(ctx, `INSERT INTO target_pool_grants (id, target_id, tenant_id) VALUES ($1, $2, $3)`, ids.New(ids.Target), fx.poolTarget, fx.tenantB)
				return tag.RowsAffected(), err
			}),
			runRLSProbe(ctx, t, s, sc.scope, pfx+"platform_pool_grants_update_a", func(tx pgx.Tx) (int64, error) {
				tag, err := tx.Exec(ctx, `UPDATE target_pool_grants SET updated_at = now() WHERE id = $1`, fx.grantA)
				return tag.RowsAffected(), err
			}),
			runRLSProbe(ctx, t, s, sc.scope, pfx+"platform_pool_grants_delete_a", func(tx pgx.Tx) (int64, error) {
				tag, err := tx.Exec(ctx, `DELETE FROM target_pool_grants WHERE id = $1`, fx.grantA)
				return tag.RowsAffected(), err
			}),

			runRLSProbe(ctx, t, s, sc.scope, pfx+"pool_targets_select", func(tx pgx.Tx) (int64, error) {
				var n int64
				err := tx.QueryRow(ctx, `SELECT count(*) FROM execution_targets WHERE id = $1`, fx.poolTarget).Scan(&n)
				return n, err
			}),
			runRLSProbe(ctx, t, s, sc.scope, pfx+"pool_nodes_select", func(tx pgx.Tx) (int64, error) {
				var n int64
				err := tx.QueryRow(ctx, `SELECT count(*) FROM target_nodes WHERE id = $1`, fx.poolNode).Scan(&n)
				return n, err
			}),
			runRLSProbe(ctx, t, s, sc.scope, pfx+"pool_nodes_for_share", func(tx pgx.Tx) (int64, error) {
				var id string
				err := tx.QueryRow(ctx, `SELECT id FROM target_nodes WHERE id = $1 FOR SHARE`, fx.poolNode).Scan(&id)
				if errors.Is(err, pgx.ErrNoRows) {
					return 0, nil
				}
				return 1, err
			}),
			runRLSProbe(ctx, t, s, sc.scope, pfx+"pool_nodes_insert", func(tx pgx.Tx) (int64, error) {
				tag, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'probe-node')`, ids.New(ids.Node), poolTenant, fx.poolTarget)
				return tag.RowsAffected(), err
			}),
			runRLSProbe(ctx, t, s, sc.scope, pfx+"pool_nodes_update", func(tx pgx.Tx) (int64, error) {
				tag, err := tx.Exec(ctx, `UPDATE target_nodes SET hostname = 'mutated' WHERE id = $1`, fx.poolNode)
				return tag.RowsAffected(), err
			}),
			runRLSProbe(ctx, t, s, sc.scope, pfx+"pool_nodes_delete", func(tx pgx.Tx) (int64, error) {
				tag, err := tx.Exec(ctx, `DELETE FROM target_nodes WHERE id = $1`, fx.poolNode)
				return tag.RowsAffected(), err
			}),
		)
	}
	return results
}

func TestRLSInitPlanFullSchemaEquivalenceAndZeroDrift(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	const (
		preVersion     int64 = 20261230020000
		initPlanTarget int64 = 20261230030000
		poolTenant           = "tnt_0000000000000000000000000p"
	)

	url := startEmptyPostgres(t)
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	adminDB := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = adminDB.Close() })

	provider, err := goose.NewProvider(goose.DialectPostgres, adminDB, mustSub(migrations, "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, preVersion); err != nil {
		t.Fatalf("migrate up to pre-initplan %d: %v", preVersion, err)
	}

	s, err := Open(ctx, url, 5, "opengent_app")
	if err != nil {
		t.Fatalf("open app store: %v", err)
	}
	t.Cleanup(s.Close)

	tenantA, tenantB, userA := seed(t, s)
	fx := rlsEquivalenceFixture{
		tenantA:    tenantA,
		tenantB:    tenantB,
		userA:      userA,
		projA:      ids.New(ids.Project),
		poolTarget: ids.New(ids.Target),
		poolNode:   ids.New(ids.Node),
		grantA:     "tpg_" + ids.New(ids.Target)[4:],
	}
	if err := s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, 'eq-probe-a', 'eq-probe-a')`, fx.projA, tenantA); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1, $2, 'pool-target-eq', 'docker')`, fx.poolTarget, poolTenant); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'pool-node-eq')`, fx.poolNode, poolTenant, fx.poolTarget); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_pool_grants (id, target_id, tenant_id) VALUES ($1, $2, $3)`, fx.grantA, fx.poolTarget, tenantA); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed equivalence fixtures: %v", err)
	}

	preMeta, preFull := snapshotPublicPolicies(ctx, t, adminDB)
	if len(preMeta) < 130 {
		t.Fatalf("expected >=130 public RLS policies before migration, got %d", len(preMeta))
	}
	preBehavior := captureRLSBehaviorMatrix(ctx, t, s, fx)

	byName := make(map[string]rlsProbeOutcome, len(preBehavior))
	for _, r := range preBehavior {
		byName[r.name] = r
	}
	assertOutcome := func(name string, wantRows int64, wantDenied bool) {
		t.Helper()
		got, ok := byName[name]
		if !ok {
			t.Fatalf("missing probe %s", name)
		}
		if got.rows != wantRows || got.rlsDenied != wantDenied {
			t.Fatalf("sanity check %s: got rows=%d denied=%v, want rows=%d denied=%v", name, got.rows, got.rlsDenied, wantRows, wantDenied)
		}
	}
	assertOutcome("same_tenant/tenant_projects_select_a", 1, false)
	assertOutcome("same_tenant/tenant_projects_insert_a", 1, false)
	assertOutcome("same_tenant/tenant_projects_insert_b", 0, true)
	assertOutcome("same_tenant/tenant_projects_update_reassign_tenant", 0, true)
	assertOutcome("same_tenant/platform_pool_grants_select_a", 1, false)
	assertOutcome("same_tenant/platform_pool_grants_insert", 0, true)
	assertOutcome("same_tenant/pool_targets_select", 1, false)
	assertOutcome("same_tenant/pool_nodes_select", 1, false)
	assertOutcome("same_tenant/pool_nodes_for_share", 1, false)
	assertOutcome("same_tenant/pool_nodes_update", 0, true)
	assertOutcome("same_tenant/pool_nodes_delete", 0, false)
	assertOutcome("cross_tenant/tenant_projects_select_a", 0, false)
	assertOutcome("cross_tenant/tenant_projects_insert_a", 0, true)
	assertOutcome("cross_tenant/platform_pool_grants_select_a", 0, false)
	assertOutcome("cross_tenant/pool_targets_select", 0, false)
	assertOutcome("cross_tenant/pool_nodes_select", 0, false)
	assertOutcome("cross_tenant/pool_nodes_for_share", 0, false)
	assertOutcome("empty_scope/tenant_projects_select_a", 0, false)
	assertOutcome("empty_scope/tenant_projects_insert_a", 0, true)
	assertOutcome("empty_scope/platform_pool_grants_select_a", 0, false)
	assertOutcome("empty_scope/pool_targets_select", 0, false)
	assertOutcome("empty_scope/pool_nodes_select", 0, false)
	assertOutcome("platform_scope/tenant_projects_select_a", 1, false)
	assertOutcome("platform_scope/tenant_projects_delete_a", 1, false)
	assertOutcome("platform_scope/platform_pool_grants_insert", 1, false)
	assertOutcome("platform_scope/platform_pool_grants_delete_a", 1, false)
	assertOutcome("platform_scope/pool_nodes_update", 1, false)
	assertOutcome("platform_scope/pool_nodes_delete", 1, false)

	if _, err := provider.UpTo(ctx, initPlanTarget); err != nil {
		t.Fatalf("first up to %d: %v", initPlanTarget, err)
	}
	up1Meta, up1Full := snapshotPublicPolicies(ctx, t, adminDB)
	if !slices.Equal(up1Meta, preMeta) {
		t.Fatalf("first up altered policy metadata (count/names/permissive/roles/cmd): pre=%d up1=%d", len(preMeta), len(up1Meta))
	}
	for _, e := range up1Full {
		if e.qual != "" && hasUnwrappedScopeHelper(stripSQLCommentsAndStrings(e.qual)) {
			t.Errorf("first up left unwrapped helper in %s.%s USING: %s", e.meta.table, e.meta.policy, e.qual)
		}
		if e.withCheck != "" && hasUnwrappedScopeHelper(stripSQLCommentsAndStrings(e.withCheck)) {
			t.Errorf("first up left unwrapped helper in %s.%s WITH CHECK: %s", e.meta.table, e.meta.policy, e.withCheck)
		}
	}
	up1Behavior := captureRLSBehaviorMatrix(ctx, t, s, fx)
	if !slices.Equal(up1Behavior, preBehavior) {
		for i := range preBehavior {
			if up1Behavior[i] != preBehavior[i] {
				t.Errorf("behavior drift after first up on %s: pre=%+v up1=%+v", preBehavior[i].name, preBehavior[i], up1Behavior[i])
			}
		}
	}

	if _, err := provider.DownTo(ctx, preVersion); err != nil {
		t.Fatalf("down to %d: %v", preVersion, err)
	}
	downMeta, downFull := snapshotPublicPolicies(ctx, t, adminDB)
	if !slices.Equal(downMeta, preMeta) {
		t.Fatalf("down altered policy metadata: pre=%d down=%d", len(preMeta), len(downMeta))
	}
	if !slices.Equal(downFull, preFull) {
		for i := range preFull {
			if downFull[i] != preFull[i] {
				t.Errorf("policy expression drift after down on %s.%s:\npre:  %+v\ndown: %+v", preFull[i].meta.table, preFull[i].meta.policy, preFull[i], downFull[i])
			}
		}
	}
	downBehavior := captureRLSBehaviorMatrix(ctx, t, s, fx)
	if !slices.Equal(downBehavior, preBehavior) {
		for i := range preBehavior {
			if downBehavior[i] != preBehavior[i] {
				t.Errorf("behavior drift after down on %s: pre=%+v down=%+v", preBehavior[i].name, preBehavior[i], downBehavior[i])
			}
		}
	}

	if _, err := provider.UpTo(ctx, initPlanTarget); err != nil {
		t.Fatalf("second up to %d: %v", initPlanTarget, err)
	}
	up2Meta, up2Full := snapshotPublicPolicies(ctx, t, adminDB)
	if !slices.Equal(up2Meta, preMeta) {
		t.Fatalf("second up altered policy metadata: pre=%d up2=%d", len(preMeta), len(up2Meta))
	}
	if !slices.Equal(up2Full, up1Full) {
		for i := range up1Full {
			if up2Full[i] != up1Full[i] {
				t.Errorf("policy expression drift after Up->Down->Up on %s.%s:\nup1: %+v\nup2: %+v", up1Full[i].meta.table, up1Full[i].meta.policy, up1Full[i], up2Full[i])
			}
		}
	}
	up2Behavior := captureRLSBehaviorMatrix(ctx, t, s, fx)
	if !slices.Equal(up2Behavior, preBehavior) {
		for i := range preBehavior {
			if up2Behavior[i] != preBehavior[i] {
				t.Errorf("behavior drift after second up on %s: pre=%+v up2=%+v", preBehavior[i].name, preBehavior[i], up2Behavior[i])
			}
		}
	}
}
