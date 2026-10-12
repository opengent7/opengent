//go:build integration

// 租户与套餐的端到端集成测试（M1a 任务 A5）：创建租户（首个管理员 + default 项目）、
// 停用 / 恢复、套餐与配额覆盖，以及各接口的成功 / 无权限 / 跨租户三类结果与审计。
package test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

var slugSeq int

func uniqueSlug(prefix string) string {
	slugSeq++
	return fmt.Sprintf("%s-%d", prefix, slugSeq)
}

func TestCreateTenantWithNewAdmin(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	slug := uniqueSlug("newco")
	email := slug + "-owner@example.com"

	r := c.do(http.MethodPost, "/tenants", map[string]any{
		"name": "NewCo", "slug": slug, "default_locale": "en-US", "default_timezone": "Europe/London",
		"admin": map[string]any{"email": "  " + email + " ", "name": "Owner"},
	}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	tn := r.body["tenant"].(map[string]any)
	admin := r.body["admin"].(map[string]any)
	if tn["slug"] != slug || tn["status"] != "active" || tn["plan_id"] != "pln_default" || tn["default_locale"] != "en-US" {
		t.Fatalf("tenant: %v", tn)
	}
	q := tn["quotas"].(map[string]any)
	if q["member_instances"] != float64(3) || q["member_running_instances"] != float64(2) {
		t.Fatalf("tenant quotas must come from the default plan: %v", q)
	}
	pw, _ := admin["initial_password"].(string)
	if admin["created"] != true || admin["email"] != email || pw == "" {
		t.Fatalf("admin: %v", admin)
	}
	tenantID := tn["id"].(string)
	if n := auditCount(t, "createTenant", tenantID, "success"); n != 1 {
		t.Fatalf("expected one createTenant audit, got %d", n)
	}

	// 新管理员用初始密码登录，必须先改密码，然后以租户管理员身份看到 default 项目。
	login := c.login(email, pw)
	expect(t, login, http.StatusOK, "")
	if login.body["must_change_password"] != true {
		t.Fatalf("new admin must change password: %v", login.body)
	}
	tok := login.str("access_token")
	expect(t, c.do(http.MethodGet, "/projects", nil, bearer(tok), tenantHeader(slug)), http.StatusForbidden, "PASSWORD_CHANGE_REQUIRED")
	expect(t, c.do(http.MethodPut, "/me/password", map[string]any{"current_password": pw, "new_password": "owner-password-12"}, bearer(tok)),
		http.StatusNoContent, "")
	projects := c.do(http.MethodGet, "/projects", nil, bearer(tok), tenantHeader(slug))
	expect(t, projects, http.StatusOK, "")
	items := projects.body["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["slug"] != "default" || items[0].(map[string]any)["id"] != r.str("default_project_id") {
		t.Fatalf("default project: %v (id %v)", items, r.body["default_project_id"])
	}
	me := c.do(http.MethodGet, "/me", nil, bearer(tok))
	if ts := me.body["tenants"].([]any); len(ts) != 1 || ts[0].(map[string]any)["role"] != "tenant_admin" {
		t.Fatalf("me tenants: %v", ts)
	}
	// 新租户管理员可以修改自己的租户，但不能管理别的租户。
	expect(t, c.do(http.MethodPatch, "/tenants/"+slug, map[string]any{"name": "NewCo Ltd"}, bearer(tok)), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(tok)), http.StatusNotFound, "NOT_FOUND")
}

func TestCreateTenantWithExistingUser(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	slug := uniqueSlug("second")
	// memberB 已有账号（租户 B 的成员），成为新租户的管理员。
	email := "memberb-" + w.slugA + "@example.com"
	r := c.do(http.MethodPost, "/tenants", map[string]any{"name": "Second", "slug": slug, "admin": map[string]any{"email": email}}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	admin := r.body["admin"].(map[string]any)
	if admin["created"] != false || admin["initial_password"] != nil {
		t.Fatalf("existing user must not get a new account or password: %v", admin)
	}
	me := c.do(http.MethodGet, "/me", nil, bearer(w.memberB))
	roles := map[string]string{}
	for _, it := range me.body["tenants"].([]any) {
		m := it.(map[string]any)
		roles[m["slug"].(string)] = m["role"].(string)
	}
	if roles[slug] != "tenant_admin" || roles[w.slugB] != "member" {
		t.Fatalf("roles per tenant: %v", roles)
	}
}

func TestCreateTenantValidationAndAuthorization(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	create := func(token string, body map[string]any) response {
		return c.do(http.MethodPost, "/tenants", body, bearer(token))
	}
	body := func(slug string) map[string]any {
		return map[string]any{"name": "X", "slug": slug, "admin": map[string]any{"email": slug + "@example.com"}}
	}
	expect(t, create(w.adminA, body(uniqueSlug("deny"))), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, create(w.memberA, body(uniqueSlug("deny"))), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/tenants", body(uniqueSlug("anon"))), http.StatusUnauthorized, "UNAUTHENTICATED")

	expect(t, create(w.super, body(w.slugA)), http.StatusConflict, "CONFLICT")
	expect(t, create(w.super, body("admin")), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, create(w.super, body("Bad_Slug")), http.StatusBadRequest, "INVALID_ARGUMENT")
	bad := body(uniqueSlug("tz"))
	bad["default_timezone"] = "Mars/Base"
	expect(t, create(w.super, bad), http.StatusBadRequest, "INVALID_ARGUMENT")
	bad = body(uniqueSlug("mail"))
	bad["admin"] = map[string]any{"email": "not-an-email"}
	expect(t, create(w.super, bad), http.StatusBadRequest, "INVALID_ARGUMENT")
	bad = body(uniqueSlug("plan"))
	bad["plan_id"] = "pln_missing"
	expect(t, create(w.super, bad), http.StatusNotFound, "NOT_FOUND")

	// 失败的尝试（包括冲突后回滚）没有留下租户，审计中有失败记录。
	list := c.do(http.MethodGet, "/tenants?page_size=200", nil, bearer(w.super))
	for _, it := range list.body["items"].([]any) {
		if s := it.(map[string]any)["slug"].(string); s == "admin" || s == "Bad_Slug" {
			t.Fatalf("invalid tenant was created: %s", s)
		}
	}
	if n := auditCount(t, "createTenant", "", "failure"); n < 8 {
		t.Fatalf("expected failure audits for rejected creations, got %d", n)
	}
}

func TestListTenantsAndPlans(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)

	var seen []string
	token := ""
	// 其他测试也会创建租户，页数上限只用于防止死循环，不能依赖租户总数。
	for range 10000 {
		path := "/tenants?page_size=2"
		if token != "" {
			path += "&page_token=" + token
		}
		r := c.do(http.MethodGet, path, nil, bearer(w.super))
		expect(t, r, http.StatusOK, "")
		for _, it := range r.body["items"].([]any) {
			seen = append(seen, it.(map[string]any)["id"].(string))
		}
		if token = r.str("next_page_token"); token == "" {
			break
		}
	}
	found := map[string]bool{}
	for _, id := range seen {
		if found[id] {
			t.Fatalf("tenant %s listed twice", id)
		}
		found[id] = true
	}
	if !found[w.tenantA] || !found[w.tenantB] {
		t.Fatalf("paged tenant list misses the world tenants: %v", seen)
	}
	expect(t, c.do(http.MethodGet, "/tenants", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")

	plans := c.do(http.MethodGet, "/plans", nil, bearer(w.super))
	expect(t, plans, http.StatusOK, "")
	p := plans.body["items"].([]any)[0].(map[string]any)
	if p["id"] != "pln_default" || p["is_default"] != true || p["default_quotas"].(map[string]any)["member_instances"] != float64(3) {
		t.Fatalf("plans: %v", plans.body)
	}
	expect(t, c.do(http.MethodGet, "/plans", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
}

func TestSuspendAndResumeTenant(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	action := func(token, ref, op string) response {
		return c.do(http.MethodPost, "/tenants/"+ref+":"+op, map[string]any{"reason": "contract " + op}, bearer(token))
	}

	// 无权限 / 跨租户。
	expect(t, action(w.adminA, w.slugA, "suspend"), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, action(w.memberA, w.slugA, "suspend"), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, action(w.memberB, w.slugA, "suspend"), http.StatusNotFound, "NOT_FOUND")

	r := action(w.super, w.slugA, "suspend")
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "suspended" {
		t.Fatalf("suspend: %v", r.body)
	}
	// 停用后成员（含租户管理员）无法进入租户；其他租户不受影响。
	expect(t, c.do(http.MethodGet, "/projects", nil, bearer(w.memberA), tenantHeader(w.slugA)), http.StatusForbidden, "TENANT_SUSPENDED")
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.adminA)), http.StatusForbidden, "TENANT_SUSPENDED")
	expect(t, c.do(http.MethodGet, "/projects", nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusOK, "")
	// 状态不允许时返回 INVALID_STATE。
	expect(t, action(w.super, w.slugA, "suspend"), http.StatusConflict, "INVALID_STATE")

	r = action(w.super, w.tenantA, "resume")
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "active" {
		t.Fatalf("resume: %v", r.body)
	}
	expect(t, c.do(http.MethodGet, "/projects", nil, bearer(w.memberA), tenantHeader(w.slugA)), http.StatusOK, "")
	expect(t, action(w.super, w.slugA, "resume"), http.StatusConflict, "INVALID_STATE")

	if n := auditCount(t, "suspendTenant", w.tenantA, "success"); n != 1 {
		t.Fatalf("suspend success audits: %d", n)
	}
	if n := auditCount(t, "resumeTenant", w.tenantA, "success"); n != 1 {
		t.Fatalf("resume success audits: %d", n)
	}
	if n := auditCount(t, "suspendTenant", w.tenantA, "failure"); n != 3 {
		t.Fatalf("suspend failure audits (2 denied + 1 invalid state): %d", n)
	}
}

func TestSetTenantPlanAndQuotaOverrides(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	set := func(token string, body map[string]any) response {
		return c.do(http.MethodPut, "/tenants/"+w.slugA+"/plan", body, bearer(token))
	}

	expect(t, set(w.adminA, map[string]any{"plan_id": "pln_default", "quota_overrides": map[string]any{}}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, set(w.memberB, map[string]any{"plan_id": "pln_default", "quota_overrides": map[string]any{}}), http.StatusNotFound, "NOT_FOUND")

	r := set(w.super, map[string]any{"plan_id": "pln_default", "quota_overrides": map[string]any{"instances": 200, "member_instances": 5}})
	expect(t, r, http.StatusOK, "")
	ov, q := r.body["quota_overrides"].(map[string]any), r.body["quotas"].(map[string]any)
	if len(ov) != 2 || ov["instances"] != float64(200) {
		t.Fatalf("overrides: %v", ov)
	}
	// 生效配额 = 套餐默认值叠加覆盖：覆盖的键取覆盖值，未覆盖的沿用套餐，未设置的不限制（缺失）。
	if q["instances"] != float64(200) || q["member_instances"] != float64(5) || q["member_running_instances"] != float64(2) || q["cpu_cores"] != nil {
		t.Fatalf("effective quotas: %v", q)
	}
	// 租户成员读取租户时能看到生效配额。
	got := c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.memberA))
	if got.body["quotas"].(map[string]any)["member_instances"] != float64(5) {
		t.Fatalf("member view of quotas: %v", got.body)
	}

	expect(t, set(w.super, map[string]any{"plan_id": "pln_default", "quota_overrides": map[string]any{"instances": -1}}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, set(w.super, map[string]any{"plan_id": ids.New(ids.Plan), "quota_overrides": map[string]any{}}), http.StatusNotFound, "NOT_FOUND")

	// 整体替换：空覆盖恢复为套餐默认值。
	r = set(w.super, map[string]any{"plan_id": "pln_default", "quota_overrides": map[string]any{}})
	expect(t, r, http.StatusOK, "")
	if q := r.body["quotas"].(map[string]any); q["instances"] != nil || q["member_instances"] != float64(3) {
		t.Fatalf("after reset: %v", q)
	}
	if n := auditCount(t, "setTenantPlan", w.tenantA, "success"); n != 2 {
		t.Fatalf("setTenantPlan success audits: %d", n)
	}
}
