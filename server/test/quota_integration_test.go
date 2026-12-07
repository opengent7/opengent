//go:build integration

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
	// 需有可用节点保持运行中计数，否则异步 NO_CAPACITY 会提前释放运行配额导致 CI 抖动。
	lp.setupFakeNode(t)
	memberID := mustUserID(t, c, w.memberA)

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
