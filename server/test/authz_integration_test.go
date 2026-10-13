//go:build integration

// 授权与审计的端到端集成测试（M1a 任务 A4、A9）：租户解析（ID / slug / 头 / 路径）、
// 四种角色在租户与项目接口上的成功 / 无权限（403）/ 跨租户（404）三类结果，以及写操作的审计。
package test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// world 是两个租户的测试数据。
type world struct {
	tenantA, tenantB, slugA, slugB string
	// 租户 A 中的项目：成员是 p1 的项目成员、p2 的项目管理员，不在 p3 中。
	p1, p2, p3 string
	// 租户 B 中的项目。
	pB string
	// 各角色的 Access Token。
	super, adminA, memberA, auditorA, memberB string
}

var worldSeq int

func setupWorld(t *testing.T, c *client) world {
	t.Helper()
	ctx := context.Background()
	worldSeq++
	w := world{
		tenantA: ids.New(ids.Tenant), tenantB: ids.New(ids.Tenant),
		slugA: fmt.Sprintf("acme-%d", worldSeq), slugB: fmt.Sprintf("globex-%d", worldSeq),
		p1: ids.New(ids.Project), p2: ids.New(ids.Project), p3: ids.New(ids.Project), pB: ids.New(ids.Project),
	}
	mail := func(name string) string { return name + "-" + w.slugA + "@example.com" }
	const pw = "authz-password-1"
	superID := createUser(t, mail("super"), pw)
	adminA := createUser(t, mail("admin"), pw)
	memberA := createUser(t, mail("member"), pw)
	auditorA := createUser(t, mail("auditor"), pw)
	memberB := createUser(t, mail("memberb"), pw)
	if _, err := db.DB().ExecContext(ctx, `UPDATE users SET is_super_admin = true WHERE id = $1`, superID); err != nil {
		t.Fatal(err)
	}
	err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		for _, tn := range []struct{ id, slug string }{{w.tenantA, w.slugA}, {w.tenantB, w.slugB}} {
			if _, err := q.CreateTenant(ctx, sqlc.CreateTenantParams{
				ID: tn.id, Name: tn.slug, Slug: tn.slug, PlanID: "pln_default", DefaultLocale: "zh-CN", DefaultTimezone: "Asia/Shanghai",
			}); err != nil {
				return err
			}
		}
		for _, m := range []struct{ tenant, user, role string }{
			{w.tenantA, adminA, "tenant_admin"},
			{w.tenantA, memberA, "member"},
			{w.tenantA, auditorA, "auditor"},
			{w.tenantB, memberB, "member"},
		} {
			if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: m.tenant, UserID: m.user, Role: m.role}); err != nil {
				return err
			}
		}
		for _, p := range []struct{ tenant, id, slug string }{
			{w.tenantA, w.p1, "p1"}, {w.tenantA, w.p2, "p2"}, {w.tenantA, w.p3, "p3"}, {w.tenantB, w.pB, "pb"},
		} {
			if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: p.id, TenantID: p.tenant, Name: p.slug, Slug: p.slug}); err != nil {
				return err
			}
		}
		for _, pm := range []struct{ tenant, project, user, role string }{
			{w.tenantA, w.p1, memberA, "project_member"},
			{w.tenantA, w.p2, memberA, "project_admin"},
			{w.tenantB, w.pB, memberB, "project_admin"},
		} {
			if _, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{
				ProjectID: pm.project, TenantID: pm.tenant, UserID: pm.user, Role: pm.role,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	token := func(name string) string {
		r := c.login(mail(name), pw)
		expect(t, r, http.StatusOK, "")
		return r.str("access_token")
	}
	w.super, w.adminA, w.memberA, w.auditorA, w.memberB = token("super"), token("admin"), token("member"), token("auditor"), token("memberb")
	return w
}

func TestTenantResolution(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)

	// 路径参数可以是 ID 或 slug。
	for _, ref := range []string{w.tenantA, w.slugA} {
		r := c.do(http.MethodGet, "/tenants/"+ref, nil, bearer(w.memberA))
		expect(t, r, http.StatusOK, "")
		if r.str("id") != w.tenantA || r.str("slug") != w.slugA {
			t.Fatalf("tenant %s: %v", ref, r.body)
		}
	}
	// 请求头同样接受 ID 或 slug。
	for _, ref := range []string{w.tenantA, w.slugA} {
		expect(t, c.do(http.MethodGet, "/projects", nil, bearer(w.memberA), tenantHeader(ref)), http.StatusOK, "")
	}
	// 缺少请求头。
	expect(t, c.do(http.MethodGet, "/projects", nil, bearer(w.memberA)), http.StatusBadRequest, "INVALID_ARGUMENT")
	// 跨租户、不存在的租户：一律 404，不泄露租户是否存在。
	for _, ref := range []string{w.tenantB, w.slugB, ids.New(ids.Tenant), "no-such-tenant"} {
		expect(t, c.do(http.MethodGet, "/tenants/"+ref, nil, bearer(w.memberA)), http.StatusNotFound, "NOT_FOUND")
		expect(t, c.do(http.MethodGet, "/projects", nil, bearer(w.memberA), tenantHeader(ref)), http.StatusNotFound, "NOT_FOUND")
	}
	// 超级管理员不是成员也能进入任一租户。
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugB, nil, bearer(w.super)), http.StatusOK, "")
	// 未认证。
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugA, nil), http.StatusUnauthorized, "UNAUTHENTICATED")
}

func TestSuspendedTenant(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	if err := db.WithPlatformScope(context.Background(), func(q *sqlc.Queries) error {
		_, err := q.UpdateTenantStatus(context.Background(), sqlc.UpdateTenantStatusParams{ID: w.tenantA, Status: "suspended"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.adminA)), http.StatusForbidden, "TENANT_SUSPENDED")
	expect(t, c.do(http.MethodGet, "/projects", nil, bearer(w.memberA), tenantHeader(w.slugA)), http.StatusForbidden, "TENANT_SUSPENDED")
	// 超级管理员仍可进入，以便恢复或排查。
	r := c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "suspended" {
		t.Fatalf("status: %v", r.body)
	}
	// 非成员访问停用租户仍是 404，不暴露停用状态。
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.memberB)), http.StatusNotFound, "NOT_FOUND")
}

func TestTenantEndpointsAuthorization(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	patch := func(token, ref string, body map[string]any) response {
		return c.do(http.MethodPatch, "/tenants/"+ref, body, bearer(token))
	}

	// getTenant：所有租户角色可读；跨租户 404。
	for _, tok := range []string{w.super, w.adminA, w.memberA, w.auditorA} {
		expect(t, c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(tok)), http.StatusOK, "")
	}
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.memberB)), http.StatusNotFound, "NOT_FOUND")

	// updateTenant：成功 / 无权限 / 跨租户 / 参数错误。
	r := patch(w.adminA, w.slugA, map[string]any{"name": "  Acme Inc.  ", "default_locale": "en-US", "default_timezone": "Europe/Berlin"})
	expect(t, r, http.StatusOK, "")
	if r.str("name") != "Acme Inc." || r.str("default_locale") != "en-US" || r.str("default_timezone") != "Europe/Berlin" {
		t.Fatalf("update: %v", r.body)
	}
	expect(t, patch(w.super, w.tenantA, map[string]any{"name": "By Super"}), http.StatusOK, "")
	expect(t, patch(w.memberA, w.slugA, map[string]any{"name": "x"}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, patch(w.auditorA, w.slugA, map[string]any{"name": "x"}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, patch(w.memberB, w.slugA, map[string]any{"name": "x"}), http.StatusNotFound, "NOT_FOUND")
	expect(t, patch(w.adminA, w.slugA, map[string]any{"default_timezone": "Mars/Base"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, patch(w.adminA, w.slugA, map[string]any{"name": "   "}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, patch(w.adminA, w.slugA, map[string]any{"default_locale": "fr-FR"}), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 审计：成功记录带租户与角色；超级管理员记为 super_admin；失败（含跨租户）由中间件补记。
	type row struct{ tenantID, actorRole, result, code string }
	rows := auditRows(t, "updateTenant", w.tenantA, w.slugA)
	want := []row{
		{w.tenantA, "tenant_admin", "success", ""},
		{w.tenantA, "super_admin", "success", ""},
		{w.tenantA, "member", "failure", "PERMISSION_DENIED"},
		{w.tenantA, "auditor", "failure", "PERMISSION_DENIED"},
		{"", "", "failure", "NOT_FOUND"},
		{w.tenantA, "tenant_admin", "failure", "INVALID_ARGUMENT"},
		{w.tenantA, "tenant_admin", "failure", "INVALID_ARGUMENT"},
		{w.tenantA, "tenant_admin", "failure", "INVALID_ARGUMENT"},
	}
	if len(rows) != len(want) {
		t.Fatalf("audit rows: got %d, want %d: %+v", len(rows), len(want), rows)
	}
	for i, wr := range want {
		got := rows[i]
		if got.tenantID != wr.tenantID || got.actorRole != wr.actorRole || got.result != wr.result || got.code != wr.code {
			t.Errorf("audit row %d: got %+v, want %+v", i, got, wr)
		}
	}
	if rows[4].requestedTenant != w.slugA {
		t.Errorf("cross-tenant failure must record the requested tenant, got %+v", rows[4])
	}
}

func TestProjectEndpointsAuthorization(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	get := func(token, project string) response {
		return c.do(http.MethodGet, "/projects/"+project, nil, bearer(token), tenantHeader(w.slugA))
	}
	patch := func(token, project string, body map[string]any) response {
		return c.do(http.MethodPatch, "/projects/"+project, body, bearer(token), tenantHeader(w.slugA))
	}
	list := func(token string) []string {
		r := c.do(http.MethodGet, "/projects", nil, bearer(token), tenantHeader(w.slugA))
		expect(t, r, http.StatusOK, "")
		var out []string
		for _, it := range r.body["items"].([]any) {
			out = append(out, it.(map[string]any)["id"].(string))
		}
		return out
	}

	// listProjects：租户管理员与超级管理员看到全部，成员只看到所属项目，审计员不属于任何项目。
	if got := list(w.adminA); len(got) != 3 {
		t.Fatalf("tenant admin sees %v", got)
	}
	if got := list(w.super); len(got) != 3 {
		t.Fatalf("super admin sees %v", got)
	}
	if got := list(w.memberA); !sameSet(got, w.p1, w.p2) {
		t.Fatalf("member sees %v", got)
	}
	if got := list(w.auditorA); len(got) != 0 {
		t.Fatalf("auditor sees %v", got)
	}

	// my_role：调用者在各项目中的角色；租户管理员不是项目成员时缺省。
	roles := func(token string) map[string]any {
		r := c.do(http.MethodGet, "/projects", nil, bearer(token), tenantHeader(w.slugA))
		expect(t, r, http.StatusOK, "")
		out := map[string]any{}
		for _, it := range r.body["items"].([]any) {
			m := it.(map[string]any)
			out[m["id"].(string)] = m["my_role"]
		}
		return out
	}
	if got := roles(w.memberA); got[w.p1] != "project_member" || got[w.p2] != "project_admin" {
		t.Fatalf("member roles: %v", got)
	}
	for id, role := range roles(w.adminA) {
		if role != nil {
			t.Fatalf("tenant admin has role %v in %s", role, id)
		}
	}
	if r := get(w.memberA, w.p2); r.str("my_role") != "project_admin" {
		t.Fatalf("get my_role: %v", r.body)
	}

	// getProject：成功 / 不可见 404 / 跨租户 404（经租户 A 的头访问租户 B 的项目，或以 B 的成员访问 A）。
	expect(t, get(w.memberA, w.p1), http.StatusOK, "")
	expect(t, get(w.adminA, w.p3), http.StatusOK, "")
	expect(t, get(w.memberA, w.p3), http.StatusNotFound, "NOT_FOUND")
	expect(t, get(w.adminA, w.pB), http.StatusNotFound, "NOT_FOUND")
	expect(t, get(w.memberB, w.p1), http.StatusNotFound, "NOT_FOUND")

	// updateProject：项目管理员可改；项目成员 403；不可见 404；跨租户 404。
	r := patch(w.memberA, w.p2, map[string]any{"description": "frontend"})
	expect(t, r, http.StatusOK, "")
	if r.str("description") != "frontend" || r.str("name") != "p2" {
		t.Fatalf("update: %v", r.body)
	}
	expect(t, patch(w.adminA, w.p3, map[string]any{"name": "Renamed"}), http.StatusOK, "")
	expect(t, patch(w.memberA, w.p1, map[string]any{"name": "x"}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, patch(w.memberA, w.p3, map[string]any{"name": "x"}), http.StatusNotFound, "NOT_FOUND")
	expect(t, patch(w.adminA, w.pB, map[string]any{"name": "x"}), http.StatusNotFound, "NOT_FOUND")
	expect(t, patch(w.memberB, w.p2, map[string]any{"name": "x"}), http.StatusNotFound, "NOT_FOUND")
	// 租户 B 中的项目内容未被修改。
	pb := c.do(http.MethodGet, "/projects/"+w.pB, nil, bearer(w.memberB), tenantHeader(w.slugB))
	expect(t, pb, http.StatusOK, "")
	if pb.str("name") != "pb" {
		t.Fatalf("tenant B project changed: %v", pb.body)
	}

	if n := auditCount(t, "updateProject", w.p2, "success"); n != 1 {
		t.Fatalf("expected one success audit for p2, got %d", n)
	}
	if n := auditCount(t, "updateProject", w.p1, "failure"); n != 1 {
		t.Fatalf("expected one failure audit for p1, got %d", n)
	}
}

func TestProjectPagination(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	var seen []string
	token := ""
	for page := 0; page < 5; page++ {
		path := "/projects?page_size=2"
		if token != "" {
			path += "&page_token=" + token
		}
		r := c.do(http.MethodGet, path, nil, bearer(w.adminA), tenantHeader(w.slugA))
		expect(t, r, http.StatusOK, "")
		for _, it := range r.body["items"].([]any) {
			seen = append(seen, it.(map[string]any)["id"].(string))
		}
		if token = r.str("next_page_token"); token == "" {
			break
		}
	}
	// 测试数据在同一事务中写入，created_at 相同，分页依赖 id 作为第二排序键。
	if !sameSet(seen, w.p1, w.p2, w.p3) {
		t.Fatalf("paged projects: %v", seen)
	}
	expect(t, c.do(http.MethodGet, "/projects?page_token=garbage", nil, bearer(w.adminA), tenantHeader(w.slugA)),
		http.StatusBadRequest, "INVALID_ARGUMENT")
}

type auditRow struct {
	tenantID, actorRole, result, code, requestedTenant string
}

// auditRows 返回资源的某个动作的审计记录（按时间顺序）。
func auditRows(t *testing.T, action, resourceID, altResourceID string) []auditRow {
	t.Helper()
	ctx := context.Background()
	tx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT coalesce(tenant_id, ''), actor_role, result,
		       coalesce(params_digest->>'code', ''), coalesce(params_digest->>'requested_tenant', '')
		FROM audit_logs WHERE action = $1 AND (resource_id IN ($2, $3) OR tenant_id = $2)
		ORDER BY created_at, id`, action, resourceID, altResourceID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []auditRow
	for rows.Next() {
		var r auditRow
		if err := rows.Scan(&r.tenantID, &r.actorRole, &r.result, &r.code, &r.requestedTenant); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// sameSet 判断 got 与 want 元素相同且无重复（不计顺序）。
func sameSet(got []string, want ...string) bool {
	if len(got) != len(want) {
		return false
	}
	m := map[string]bool{}
	for _, g := range got {
		m[g] = true
	}
	for _, w := range want {
		if !m[w] {
			return false
		}
	}
	return len(m) == len(want)
}
