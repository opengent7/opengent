//go:build integration

// 平台管理（M1b 任务 G6）：系统设置与平台品牌、套餐、跨租户的项目与用户列表、进入租户视图的审计标记。
package test

import (
	"context"
	"net/http"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func TestSystemSettingsAndPublicBranding(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)

	r := c.do(http.MethodGet, "/settings", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	original := map[string]any{"branding": r.body["branding"], "default_locale": r.body["default_locale"], "default_timezone": r.body["default_timezone"]}
	t.Cleanup(func() { c.do(http.MethodPut, "/settings", original, bearer(w.super)) })
	if _, ok := r.body["public_url"]; !ok {
		t.Fatalf("settings must show deployment info: %v", r.body)
	}
	expect(t, c.do(http.MethodGet, "/settings", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")

	// 平台素材：只允许超级管理员；租户素材不能用作平台 Logo。
	png := map[string]any{"content_type": "image/png", "data": tinyPNGBase64}
	r = c.do(http.MethodPost, "/platform/brand-assets", png, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	platformAsset := r.str("id")
	expect(t, c.do(http.MethodPost, "/platform/brand-assets", png, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodPost, "/tenants/"+w.slugA+"/brand-assets", png, bearer(w.adminA))
	expect(t, r, http.StatusCreated, "")
	tenantAsset := r.str("id")

	update := map[string]any{
		"branding":       map[string]any{"display_name": "Example Cloud", "primary_color": "#0EA5E9", "logo_light_asset_id": platformAsset},
		"default_locale": "en-US", "default_timezone": "UTC",
	}
	r = c.do(http.MethodPut, "/settings", update, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if b := r.body["branding"].(map[string]any); b["primary_color"] != "#0ea5e9" || r.body["default_locale"] != "en-US" {
		t.Fatalf("updated settings: %v", r.body)
	}
	expect(t, c.do(http.MethodPut, "/settings", update, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	bad := map[string]any{"branding": map[string]any{"logo_dark_asset_id": tenantAsset}, "default_locale": "en-US", "default_timezone": "UTC"}
	expect(t, c.do(http.MethodPut, "/settings", bad, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	bad = map[string]any{"branding": map[string]any{}, "default_locale": "en-US", "default_timezone": "Nowhere/City"}
	expect(t, c.do(http.MethodPut, "/settings", bad, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 公开品牌：无需认证。
	r = c.do(http.MethodGet, "/branding", nil)
	expect(t, r, http.StatusOK, "")
	if b := r.body["branding"].(map[string]any); b["display_name"] != "Example Cloud" || b["logo_light_asset_id"] != platformAsset || r.body["default_locale"] != "en-US" {
		t.Fatalf("public branding: %v", r.body)
	}
	if auditCount(t, "updateSystemSettings", "default", "success") < 1 || auditCount(t, "createPlatformBrandAsset", platformAsset, "success") != 1 {
		t.Fatal("system settings writes must be audited")
	}
}

func TestUpdatePlan(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	planID := ids.New(ids.Plan)
	if _, err := db.Pool().Exec(context.Background(),
		`INSERT INTO plans (id, key, name, default_quotas, max_projects) VALUES ($1, $1, 'Test', '{"instances": 5}', 3)`, planID); err != nil {
		t.Fatal(err)
	}

	r := c.do(http.MethodPatch, "/plans/"+planID, map[string]any{"name": "Team", "default_quotas": map[string]any{"instances": 9, "member_instances": 4}}, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.body["name"] != "Team" || r.body["max_projects"] != float64(3) || r.body["default_quotas"].(map[string]any)["instances"] != float64(9) {
		t.Fatalf("updated plan: %v", r.body)
	}
	r = c.do(http.MethodPatch, "/plans/"+planID, map[string]any{"max_projects": 0}, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if _, ok := r.body["max_projects"]; ok || r.body["name"] != "Team" {
		t.Fatalf("max_projects 0 means unlimited: %v", r.body)
	}
	expect(t, c.do(http.MethodPatch, "/plans/"+planID, map[string]any{"default_quotas": map[string]any{"instances": -1}}, bearer(w.super)),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPatch, "/plans/"+planID, map[string]any{"name": "x"}, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/plans/pln_missing", map[string]any{"name": "x"}, bearer(w.super)), http.StatusNotFound, "NOT_FOUND")
	if auditCount(t, "updatePlan", planID, "success") != 2 {
		t.Fatal("updatePlan must be audited")
	}
}

func TestPlatformListsAndTenantView(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)

	// 跨租户项目：能看到两个租户的项目；按租户筛选；搜索词中的通配符按字面匹配。
	list := func(path string) []map[string]any {
		t.Helper()
		r := c.do(http.MethodGet, path, nil, bearer(w.super))
		expect(t, r, http.StatusOK, "")
		var out []map[string]any
		for _, it := range r.body["items"].([]any) {
			out = append(out, it.(map[string]any))
		}
		return out
	}
	onlyB := list("/platform/projects?page_size=200&tenant_id=" + w.tenantB)
	if len(onlyB) != 1 || onlyB[0]["id"] != w.pB || onlyB[0]["tenant_slug"] != w.slugB {
		t.Fatalf("projects of B: %v", onlyB)
	}
	onlyA := list("/platform/projects?page_size=200&tenant_id=" + w.tenantA)
	if len(onlyA) != 3 {
		t.Fatalf("projects of A: %v", onlyA)
	}
	if got := list("/platform/projects?tenant_id=" + w.tenantA + "&q=%25"); len(got) != 0 {
		t.Fatalf("%% must match literally: %v", got)
	}
	expect(t, c.do(http.MethodGet, "/platform/projects", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")

	// 跨租户用户：按邮箱搜索，带所属租户。
	users := list("/platform/users?q=member-" + w.slugA + "%40")
	if len(users) != 1 {
		t.Fatalf("search users: %v", users)
	}
	tenants := users[0]["tenants"].([]any)
	if len(tenants) != 1 || tenants[0].(map[string]any)["id"] != w.tenantA || tenants[0].(map[string]any)["role"] != "member" {
		t.Fatalf("user tenants: %v", users[0])
	}
	expect(t, c.do(http.MethodGet, "/platform/users", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	if auditCount(t, "listPlatformProjects", "", "success") < 3 || auditCount(t, "listPlatformUsers", "", "success") < 1 {
		t.Fatal("platform lists must be audited")
	}

	// 进入租户视图：只允许超级管理员；写入该租户的审计。
	expect(t, c.do(http.MethodPost, "/tenants/"+w.slugB+":enter-view", nil, bearer(w.super)), http.StatusNoContent, "")
	expect(t, c.do(http.MethodPost, "/tenants/"+w.slugA+":enter-view", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/tenants/"+w.slugB+":enter-view", nil, bearer(w.adminA)), http.StatusNotFound, "NOT_FOUND")
	r := c.do(http.MethodGet, "/audit-logs?action=enterTenantView", nil, bearer(w.super), tenantHeader(w.slugB))
	expect(t, r, http.StatusOK, "")
	if items := r.body["items"].([]any); len(items) != 1 || items[0].(map[string]any)["actor_role"] != "super_admin" {
		t.Fatalf("enterTenantView audit: %v", r.body)
	}
}
