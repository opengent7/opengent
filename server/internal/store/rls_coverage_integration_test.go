//go:build integration

package store

import (
	"context"
	"testing"
)

// platformTables 是带 tenant_id 但有意不按租户启用 RLS 的平台级表，只经平台作用域的代码访问；新增条目须写明原因。
var platformTables = map[string]string{
	"signup_requests":       "自助注册申请：租户在批准后才创建，tenant_id 只回填结果（20261020000000_signup.sql）",
	"runtime_verifications": "Runtime 版本的平台验证记录，tenant_id 只是验证所用的租户（20261020030000_runtime_verifications.sql）",
}

// TestTenantTablesHaveRLS 检查 AGENTS.md §3.5 的两条约定覆盖整个库：带 tenant_id 的表开启并强制 RLS 且至少有一条策略；
// 带 project_id 的表同时带 tenant_id。新表遗漏时这里失败，不必为每张表单独写测试。
func TestTenantTablesHaveRLS(t *testing.T) {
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
