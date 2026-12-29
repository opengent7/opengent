//go:build integration

package store

import (
	"context"
	"io/fs"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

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

	raw, err := fs.ReadFile(migrations, "migrations/20261230020000_rls_initplan_policies.sql")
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
