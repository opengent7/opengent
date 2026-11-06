//go:build integration

// 三级配额管理（M1b 任务 G3）：租户概览、成员默认配额、项目配额、单个成员配额，以及它们对创建实例的影响。
package test

import (
	"net/http"
	"testing"
)

func TestQuotaManagement(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	// 实例要运行在一台机器上并保持"运行中"计数：没有机器时实例会异步以 NO_CAPACITY 失败、不再占用运行配额，
	// 负载高的 CI 上可能早于后续的创建请求发生，配额断言因此不确定。
	lp.setupFakeNode(t)
	memberID := mustUserID(t, c, w.memberA)

	// 租户概览：套餐默认的成员配额 3 / 2；只有租户管理员可以查看与修改。
	r := c.do(http.MethodGet, "/quotas", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	md, _ := r.body["member_defaults"].(map[string]any)
	if md["instances"] != float64(3) || md["running_instances"] != float64(2) {
		t.Fatalf("plan member defaults: %v", r.body)
	}
	expect(t, c.do(http.MethodGet, "/quotas", nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/quotas", nil, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPut, "/quotas/member-defaults", map[string]any{"instances": 5}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/quotas/member-defaults", map[string]any{"instances": -1}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 租户管理员把成员默认的同时运行数降为 1：成员的第二个实例被拒绝。
	r = c.do(http.MethodPut, "/quotas/member-defaults", map[string]any{"running_instances": 1}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	md, _ = r.body["member_defaults"].(map[string]any)
	if md["instances"] != float64(3) || md["running_instances"] != float64(1) {
		t.Fatalf("member defaults overlay: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/instances", map[string]any{"name": "one", "project_id": w.p1}, bearer(w.memberA), h), http.StatusAccepted, "")
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "two", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusUnprocessableEntity, "QUOTA_EXCEEDED")
	if d := r.body["error"].(map[string]any)["details"].(map[string]any); d["scope"] != "member" || d["quota"] != "running_instances" || d["limit"] != float64(1) {
		t.Fatalf("details: %v", d)
	}

	// 单个成员的配额覆盖默认值；成员本人可以查看自己的配额。
	r = c.do(http.MethodPut, "/tenants/"+w.slugA+"/members/"+memberID+"/quota", map[string]any{"running_instances": 3}, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	eff, _ := r.body["effective"].(map[string]any)
	if eff["running_instances"] != float64(3) || eff["instances"] != float64(3) {
		t.Fatalf("member effective: %v", r.body)
	}
	r = c.do(http.MethodGet, "/tenants/"+w.slugA+"/members/"+memberID+"/quota", nil, bearer(w.memberA))
	expect(t, r, http.StatusOK, "")
	if u, _ := r.body["usage"].(map[string]any); u["instances"] != float64(1) {
		t.Fatalf("member usage: %v", r.body)
	}
	adminID := mustUserID(t, c, w.adminA)
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugA+"/members/"+adminID+"/quota", nil, bearer(w.memberA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/members/"+memberID+"/quota", map[string]any{}, bearer(w.memberA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugB+"/members/"+memberID+"/quota", nil, bearer(w.adminA)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugA+"/members/"+mustUserID(t, c, w.memberB)+"/quota", nil, bearer(w.adminA)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/instances", map[string]any{"name": "two", "project_id": w.p1}, bearer(w.memberA), h), http.StatusAccepted, "")

	// 项目配额：p1 最多 2 个实例，第三个被拒绝（项目级）。
	r = c.do(http.MethodPut, "/projects/"+w.p1+"/quota", map[string]any{"instances": 2, "cpu_cores": 100}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if u, _ := r.body["usage"].(map[string]any); u["instances"] != float64(2) {
		t.Fatalf("project usage: %v", r.body)
	}
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "three", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusUnprocessableEntity, "QUOTA_EXCEEDED")
	if d := r.body["error"].(map[string]any)["details"].(map[string]any); d["scope"] != "project" || d["quota"] != "instances" {
		t.Fatalf("project quota details: %v", d)
	}
	// 项目成员可以查看项目配额，不能修改；看不到的项目 404。
	expect(t, c.do(http.MethodGet, "/projects/"+w.p1+"/quota", nil, bearer(w.memberA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/projects/"+w.p1+"/quota", map[string]any{}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/projects/"+w.p3+"/quota", nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/projects/"+w.p1+"/quota", nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPut, "/projects/"+w.pB+"/quota", map[string]any{}, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")

	for _, a := range []string{"setMemberQuotaDefaults", "setMemberQuota", "setProjectQuota"} {
		id := map[string]string{"setMemberQuotaDefaults": w.tenantA, "setMemberQuota": memberID, "setProjectQuota": w.p1}[a]
		if auditCount(t, a, id, "success") != 1 {
			t.Fatalf("%s must be audited", a)
		}
	}
}
