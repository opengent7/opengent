//go:build integration

// 服务账号（M5 A2，需求文档 §6.2、§10.2.16）：租户管理员以登录会话管理；角色与项目范围限制；scope；不能进入实例；
// 创建实例必须指定归属成员；停用、轮换与吊销；审计主体为 service_account；不出现在成员列表中。
package test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/config"
)

func TestServiceAccounts(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h, hB := tenantHeader(w.slugA), tenantHeader(w.slugB)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	post := func(token, path string, body map[string]any, hdr ...opt) response {
		return c.do(http.MethodPost, path, body, append([]opt{bearer(token), h}, hdr...)...)
	}
	get := func(token, path string) response { return c.do(http.MethodGet, path, nil, bearer(token), h) }
	patch := func(id string, body map[string]any) response {
		return c.do(http.MethodPatch, "/service-accounts/"+id, body, bearer(w.adminA), h)
	}
	me := c.do(http.MethodGet, "/me", nil, bearer(w.memberA))
	expect(t, me, http.StatusOK, "")
	memberID, _ := me.body["user"].(map[string]any)["id"].(string)

	// 创建：只有租户管理员；参数校验。
	body := map[string]any{"name": "ci-bot", "role": "project_admin", "project_ids": []string{w.p1}, "scopes": []string{"read", "write"}}
	expect(t, post(w.memberA, "/service-accounts", body), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/service-accounts", body, bearer(w.adminA), hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, post(w.adminA, "/service-accounts", map[string]any{"name": "x", "role": "tenant_admin", "project_ids": []string{w.p1}, "scopes": []string{"read"}}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, post(w.adminA, "/service-accounts", map[string]any{"name": "x", "role": "project_member", "scopes": []string{"read"}}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, post(w.adminA, "/service-accounts", map[string]any{"name": "x", "role": "project_member", "project_ids": []string{w.pB}, "scopes": []string{"read"}}), http.StatusNotFound, "NOT_FOUND")
	r := post(w.adminA, "/service-accounts", body)
	expect(t, r, http.StatusCreated, "")
	saID := r.str("id")
	if !strings.HasPrefix(saID, "sa_") || r.body["key_count"].(float64) != 0 || len(r.body["project_ids"].([]any)) != 1 {
		t.Fatalf("created service account: %v", r.body)
	}
	expect(t, post(w.adminA, "/service-accounts", body), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodGet, "/service-accounts/"+saID, nil, bearer(w.adminA), hB), http.StatusNotFound, "NOT_FOUND")

	// 管理员的个人 API Token 不能管理服务账号。
	tr := c.do(http.MethodPost, "/me/api-tokens", map[string]any{"name": "adm", "scopes": []string{"read", "write"}, "expires_in_days": 1}, bearer(w.adminA))
	expect(t, tr, http.StatusCreated, "")
	expect(t, post(tr.str("token"), "/service-accounts/"+saID+"/keys", map[string]any{"name": "k", "expires_in_days": 1}), http.StatusForbidden, "PERMISSION_DENIED")

	// Key：只显示一次，ogsa_ 前缀。
	r = post(w.adminA, "/service-accounts/"+saID+"/keys", map[string]any{"name": "prod", "expires_in_days": 30})
	expect(t, r, http.StatusCreated, "")
	key, keyID := r.str("token"), r.str("id")
	if !strings.HasPrefix(key, "ogsa_") || !strings.HasPrefix(key, r.str("prefix")) {
		t.Fatalf("created key: %v", r.body)
	}
	if l := get(w.adminA, "/service-accounts/"+saID+"/keys"); len(l.body["items"].([]any)) != 1 || l.body["items"].([]any)[0].(map[string]any)["token"] != nil {
		t.Fatalf("key list: %v", l.body)
	}

	// 角色与项目范围：项目管理员只看到 p1；其他租户 404；租户管理员接口 403。
	expect(t, get(key, "/projects/"+w.p1), http.StatusOK, "")
	expect(t, get(key, "/projects/"+w.p3), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/instances", nil, bearer(key), hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, get(key, "/audit-logs"), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, get(key, "/service-accounts"), http.StatusForbidden, "PERMISSION_DENIED")

	// 创建实例：必须给出归属成员，且该成员能在项目中创建实例；用户不能替他人创建。
	expect(t, post(key, "/instances", map[string]any{"name": "sa-dev", "project_id": w.p1}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, post(key, "/instances", map[string]any{"name": "sa-dev", "project_id": w.p1, "owner_id": saID}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, post(w.adminA, "/instances", map[string]any{"name": "adm-dev", "project_id": w.p1, "owner_id": memberID}), http.StatusForbidden, "PERMISSION_DENIED")
	r = post(key, "/instances", map[string]any{"name": "sa-dev", "project_id": w.p1, "owner_id": memberID})
	expect(t, r, http.StatusAccepted, "")
	inst := instOf(r)
	instID := inst["id"].(string)
	if inst["owner_id"] != memberID {
		t.Fatalf("instance owner: %v", inst)
	}
	// 不能进入实例；项目管理员可以管理实例生命周期。
	expect(t, post(key, "/instances/"+instID+":connect", nil), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, get(key, "/instances/"+instID), http.StatusOK, "")

	// 审计主体为 service_account，参数带 Key ID。
	if typ, params := auditActor(t, "createInstance", instID); typ != "service_account" || !strings.Contains(params, keyID) {
		t.Fatalf("audit actor %q params %s", typ, params)
	}

	// 服务账号不出现在成员列表与项目成员中，也不能被当作成员管理。
	if l := get(w.adminA, "/tenants/"+w.slugA+"/members"); strings.Contains(fmt.Sprint(l.body), saID) {
		t.Fatalf("members must not list service accounts: %v", l.body)
	}
	if l := get(w.adminA, "/projects/"+w.p1+"/members"); strings.Contains(fmt.Sprint(l.body), saID) {
		t.Fatalf("project members must not list service accounts: %v", l.body)
	}
	expect(t, c.do(http.MethodPatch, "/tenants/"+w.slugA+"/members/"+saID, map[string]any{"role": "tenant_admin"}, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")

	// scope 收窄对已有 Key 立即生效。
	expect(t, patch(saID, map[string]any{"scopes": []string{"read"}}), http.StatusOK, "")
	expect(t, post(key, "/instances", map[string]any{"name": "sa-dev2", "project_id": w.p1, "owner_id": memberID}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, get(key, "/instances/"+instID), http.StatusOK, "")

	// 停用：Key 立即失效，恢复后重新可用。
	expect(t, patch(saID, map[string]any{"status": "disabled"}), http.StatusOK, "")
	expect(t, get(key, "/instances"), http.StatusForbidden, "ACCOUNT_DISABLED")
	expect(t, post(w.adminA, "/service-accounts/"+saID+"/keys", map[string]any{"name": "k2", "expires_in_days": 1}), http.StatusConflict, "INVALID_STATE")
	expect(t, patch(saID, map[string]any{"status": "active"}), http.StatusOK, "")
	expect(t, get(key, "/instances"), http.StatusOK, "")

	// 轮换（重叠 0 小时）：旧 Key 立即失效，新 Key 可用；吊销后失效。
	r = post(w.adminA, "/service-accounts/"+saID+"/keys", map[string]any{"name": "prod-2", "expires_in_days": 30, "rotate_from": keyID, "overlap_hours": 0})
	expect(t, r, http.StatusCreated, "")
	key2, key2ID := r.str("token"), r.str("id")
	expect(t, get(key, "/instances"), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, get(key2, "/instances"), http.StatusOK, "")
	expect(t, c.do(http.MethodDelete, "/service-accounts/"+saID+"/keys/"+key2ID, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	expect(t, get(key2, "/instances"), http.StatusUnauthorized, "UNAUTHENTICATED")

	// 改为租户管理员：项目范围清空，可以看到全部项目。
	r = patch(saID, map[string]any{"role": "tenant_admin", "project_ids": []string{}})
	expect(t, r, http.StatusOK, "")
	if len(r.body["project_ids"].([]any)) != 0 {
		t.Fatalf("tenant_admin service account must not keep projects: %v", r.body)
	}
	if auditCount(t, "createServiceAccount", saID, "success") != 1 || auditCount(t, "revokeServiceAccountKey", saID, "success") != 1 {
		t.Fatal("service account changes must be audited")
	}
}

func auditActor(t *testing.T, action, resourceID string) (actorType, params string) {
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
	if err := tx.QueryRowContext(ctx, `
		SELECT actor_type, params_digest::text FROM audit_logs WHERE action = $1 AND resource_id = $2
		ORDER BY created_at DESC, id DESC LIMIT 1`, action, resourceID).Scan(&actorType, &params); err != nil {
		t.Fatal(err)
	}
	return actorType, params
}

// 按服务账号单独限流：超过后 429 并带 Retry-After，不影响其他调用者。
func TestServiceAccountRateLimit(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Auth.ServiceAccountRateLimit = 3 })
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	r := c.do(http.MethodPost, "/service-accounts", map[string]any{"name": "rl", "role": "tenant_admin", "scopes": []string{"read"}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	r = c.do(http.MethodPost, "/service-accounts/"+r.str("id")+"/keys", map[string]any{"name": "k", "expires_in_days": 1}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	key := r.str("token")
	for range 3 {
		expect(t, c.do(http.MethodGet, "/projects", nil, bearer(key), h), http.StatusOK, "")
	}
	r = c.do(http.MethodGet, "/projects", nil, bearer(key), h)
	expect(t, r, http.StatusTooManyRequests, "RATE_LIMITED")
	if r.header.Get("Retry-After") == "" {
		t.Fatal("rate limited responses must carry Retry-After")
	}
	expect(t, c.do(http.MethodGet, "/projects", nil, bearer(w.adminA), h), http.StatusOK, "")
}
