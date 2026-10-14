//go:build integration

// 审计查询（M1b 任务 G5）：租户内查询、筛选、分页、权限与跨租户隔离；超级管理员的跨租户查询本身被审计。
package test

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestAuditLogs(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	hA, hB := tenantHeader(w.slugA), tenantHeader(w.slugB)

	// 租户 A：两次成功写入、一次失败写入（成员无权修改项目配额）；租户 B：一次成功写入。
	expect(t, c.do(http.MethodPut, "/projects/"+w.p1+"/quota", map[string]any{"instances": 5}, bearer(w.adminA), hA), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/projects/"+w.p2+"/quota", map[string]any{"instances": 6}, bearer(w.adminA), hA), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/projects/"+w.p1+"/quota", map[string]any{}, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/projects/"+w.pB+"/quota", map[string]any{"instances": 7}, bearer(w.super), hB), http.StatusOK, "")

	list := func(token, path string, opts ...opt) []map[string]any {
		t.Helper()
		r := c.do(http.MethodGet, path, nil, append([]opt{bearer(token)}, opts...)...)
		expect(t, r, http.StatusOK, "")
		var out []map[string]any
		for _, it := range r.body["items"].([]any) {
			out = append(out, it.(map[string]any))
		}
		return out
	}

	// 租户管理员与审计员可以查看；只看到本租户的记录，最新在前。
	all := list(w.adminA, "/audit-logs?action=setProjectQuota", hA)
	if len(all) != 3 || all[0]["result"] != "failure" || all[0]["actor_role"] != "member" {
		t.Fatalf("tenant A setProjectQuota logs: %v", all)
	}
	for _, l := range all {
		if l["tenant_id"] != w.tenantA || l["resource_id"] == w.pB {
			t.Fatalf("cross-tenant log leaked: %v", l)
		}
	}
	if l := all[2]; l["resource_id"] != w.p1 || l["params"].(map[string]any)["instances"] != float64(5) {
		t.Fatalf("oldest log: %v", l)
	}
	if got := list(w.auditorA, "/audit-logs?action=setProjectQuota&result=success&resource_id="+w.p2, hA); len(got) != 1 {
		t.Fatalf("filtered logs: %v", got)
	}
	since := url.QueryEscape(time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	if got := list(w.adminA, "/audit-logs?since="+since, hA); len(got) != 0 {
		t.Fatalf("future since: %v", got)
	}
	adminID := mustUserID(t, c, w.adminA)
	for _, l := range list(w.adminA, "/audit-logs?actor_id="+adminID, hA) {
		if l["actor_id"] != adminID {
			t.Fatalf("actor filter: %v", l)
		}
	}

	// 游标分页。
	var seen []string
	token := ""
	for page := 0; page < 5; page++ {
		path := "/audit-logs?action=setProjectQuota&page_size=2"
		if token != "" {
			path += "&page_token=" + token
		}
		r := c.do(http.MethodGet, path, nil, bearer(w.adminA), hA)
		expect(t, r, http.StatusOK, "")
		for _, it := range r.body["items"].([]any) {
			seen = append(seen, it.(map[string]any)["id"].(string))
		}
		if token = r.str("next_page_token"); token == "" {
			break
		}
	}
	if len(seen) != 3 || seen[0] != all[0]["id"] || seen[2] != all[2]["id"] {
		t.Fatalf("paged logs: %v", seen)
	}

	// 权限：成员 403；其他租户 404；参数错误 400。
	expect(t, c.do(http.MethodGet, "/audit-logs", nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/audit-logs", nil, bearer(w.memberB), hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/audit-logs", nil, bearer(w.adminA), hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/audit-logs?page_token=garbage", nil, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodGet, "/audit-logs?result=maybe", nil, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 超级管理员以租户视图查看：本次查询写入该租户的审计。
	if auditCount(t, "listAuditLogs", w.tenantA, "success") != 0 {
		t.Fatal("tenant admin reads must not be audited")
	}
	list(w.super, "/audit-logs?action=setProjectQuota", hA)
	if auditCount(t, "listAuditLogs", w.tenantA, "success") != 1 {
		t.Fatal("super admin tenant-view read must be audited")
	}

	// 跨租户查询：只允许超级管理员；可按租户筛选；每次查询都被审计并记在所筛选的租户下。
	expect(t, c.do(http.MethodGet, "/platform/audit-logs", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	both := list(w.super, "/platform/audit-logs?action=setProjectQuota&resource_id="+w.pB)
	if len(both) != 1 || both[0]["tenant_id"] != w.tenantB {
		t.Fatalf("platform logs for B: %v", both)
	}
	onlyA := list(w.super, "/platform/audit-logs?action=setProjectQuota&tenant_id="+w.tenantA)
	if len(onlyA) != 3 {
		t.Fatalf("platform logs for A: %v", onlyA)
	}
	audited := list(w.adminA, "/audit-logs?action=listPlatformAuditLogs", hA)
	if len(audited) != 1 || audited[0]["actor_role"] != "super_admin" || audited[0]["params"].(map[string]any)["tenant_id"] != w.tenantA {
		t.Fatalf("platform read audit visible to tenant A: %v", audited)
	}
	list(w.super, "/platform/audit-logs?tenant_id=tnt_missing")
	if got := list(w.super, "/platform/audit-logs?action=listPlatformAuditLogs"); len(got) < 3 {
		t.Fatalf("platform reads must be audited: %v", got)
	}
}

func TestSuperAdminMembershipAudit(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	userID := mustUserID(t, c, w.super)
	if err := db.WithTenant(ctx, w.tenantA, userID, func(q *sqlc.Queries) error {
		_, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: w.tenantA, UserID: userID, Role: "tenant_admin"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodPut, "/projects/"+w.p1+"/quota", map[string]any{"instances": 5}, bearer(w.super), h), http.StatusOK, "")
	rows := auditRows(t, "setProjectQuota", w.p1, "")
	if len(rows) != 1 || rows[0].actorRole != "super_admin" {
		t.Fatalf("dual-role write audit: %+v", rows)
	}
	expect(t, c.do(http.MethodGet, "/audit-logs", nil, bearer(w.super), h), http.StatusOK, "")
	rows = auditRows(t, "listAuditLogs", w.tenantA, "")
	if len(rows) != 1 || rows[0].actorRole != "super_admin" {
		t.Fatalf("dual-role read audit: %+v", rows)
	}
	// 普通租户管理员的查询仍不额外写审计。
	expect(t, c.do(http.MethodGet, "/audit-logs", nil, bearer(w.adminA), h), http.StatusOK, "")
	if auditCount(t, "listAuditLogs", w.tenantA, "success") != 1 {
		t.Fatal("tenant admin read added an audit entry")
	}
}
