//go:build integration

package store

import (
	"context"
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
		if qual != "" && hasUnwrappedScopeHelper(qual) {
			t.Errorf("policy %s.%s (%s) USING has unwrapped or double-wrapped scope helper: %s", table, policy, cmd, qual)
		}
		if withCheck != "" && hasUnwrappedScopeHelper(withCheck) {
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
