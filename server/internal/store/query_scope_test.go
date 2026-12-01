package store

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// queryScopes 是不按租户过滤的查询必须声明的作用域（"-- scope: <作用域> <原因>"）：
// platform 平台作用域的后台任务与超级管理员操作；user 按用户读写自己跨租户的数据；credential 以凭据摘要定位、尚不知道租户；
// identity 以节点或实例证书中的 ID 定位；public 公开读取。
var queryScopes = []string{"platform", "user", "credential", "identity", "public"}

// TestTenantQueriesFilterByTenant 检查 AGENTS.md §3.5：涉及租户表的 sqlc 查询，WHERE 中带 tenant_id，或者以
// "-- scope:" 注释写明为什么不按租户过滤。RLS 仍是兜底；这里让每个例外都经过审查并留下原因。
func TestTenantQueriesFilterByTenant(t *testing.T) {
	tenantTables := map[string]bool{}
	createRE := regexp.MustCompile(`(?s)CREATE TABLE (?:IF NOT EXISTS )?(\w+)\s*\((.*?)\n\);`)
	alterRE := regexp.MustCompile(`ALTER TABLE (?:IF EXISTS )?(\w+)\s+ADD COLUMN (?:IF NOT EXISTS )?tenant_id\b`)
	columnRE := regexp.MustCompile(`(?m)^\s*tenant_id\b`)
	migrations, err := filepath.Glob("migrations/*.sql")
	if err != nil || len(migrations) == 0 {
		t.Fatalf("no migrations: %v", err)
	}
	for _, name := range migrations {
		raw, err := os.ReadFile(name) //nolint:gosec // 测试读取仓库内的迁移文件
		if err != nil {
			t.Fatal(err)
		}
		up, _, _ := strings.Cut(string(raw), "-- +goose Down")
		for _, m := range createRE.FindAllStringSubmatch(up, -1) {
			if columnRE.MatchString(m[2]) {
				tenantTables[m[1]] = true
			}
		}
		for _, m := range alterRE.FindAllStringSubmatch(up, -1) {
			tenantTables[m[1]] = true
		}
	}
	// 有意不启用 RLS 的平台级表（见 rls_coverage_integration_test.go 的 platformTables）。
	delete(tenantTables, "signup_requests")
	delete(tenantTables, "runtime_verifications")
	if len(tenantTables) < 50 {
		t.Fatalf("found only %d tenant tables; the migration parser is broken", len(tenantTables))
	}

	files, err := filepath.Glob("queries/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	nameRE := regexp.MustCompile(`^-- name: (\w+)`)
	scopeRE := regexp.MustCompile(`(?m)^-- scope: (\w+) \S`)
	commentRE := regexp.MustCompile(`--[^\n]*`)
	// 按租户过滤是 tenant_id 的等值或 IN 条件；只出现在列表、排序或游标中不算。
	tenantFilterRE := regexp.MustCompile(`(?i)\btenant_id\s*(=|IN\b)|=\s*(\w+\.)?tenant_id\b`)
	checked := 0
	// 跨租户扫描必须声明作用域：tenant_id 只出现在列表、排序或游标中，不能代替作用域声明（回归：删去注释时检查失败）。
	mustScope := map[string]bool{"ListEnvironmentConfirmingInstances": false, "ResetInstanceEnvironmentRuns": false}
	for _, file := range files {
		raw, err := os.ReadFile(file) //nolint:gosec // 测试读取仓库内的查询文件
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range regexp.MustCompile(`(?m)^-- name: `).Split(string(raw), -1)[1:] {
			q = "-- name: " + q
			name := nameRE.FindStringSubmatch(q)[1]
			body := commentRE.ReplaceAllString(q, "")
			var used []string
			for table := range tenantTables {
				if regexp.MustCompile(`(?i)\b(FROM|JOIN|UPDATE|INTO)\s+` + table + `\b`).MatchString(body) {
					used = append(used, table)
				}
			}
			if len(used) == 0 {
				continue
			}
			checked++
			scope := scopeRE.FindStringSubmatch(q)
			if _, ok := mustScope[name]; ok {
				mustScope[name] = true
				if scope == nil {
					t.Errorf("%s %s scans across tenants and must declare -- scope:", file, name)
				}
			}
			switch {
			case scope != nil && tenantFilterRE.MatchString(body):
				t.Errorf("%s %s filters by tenant_id; remove its -- scope: comment", file, name)
			case scope != nil:
				// tenant_id 只出现在列表、排序或游标中，跨租户的查询仍需声明作用域。
				if !slices.Contains(queryScopes, scope[1]) {
					t.Errorf("%s %s: unknown scope %q (one of %v)", file, name, scope[1], queryScopes)
				}
			case strings.Contains(body, "tenant_id"):
			case scope == nil:
				slices.Sort(used)
				t.Errorf("%s %s reads or writes %v without a tenant_id condition: add one, or declare why with \"-- scope: <%s> <reason>\"",
					file, name, used, strings.Join(queryScopes, "|"))
			case !slices.Contains(queryScopes, scope[1]):
				t.Errorf("%s %s: unknown scope %q (one of %v)", file, name, scope[1], queryScopes)
			}
		}
	}
	for name, seen := range mustScope {
		if !seen {
			t.Errorf("query %s not found", name)
		}
	}
	if checked < 100 {
		t.Fatalf("checked only %d queries; the query parser is broken", checked)
	}
}
