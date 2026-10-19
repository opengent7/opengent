//go:build integration

// 租户删除（M5 T1，需求文档 §6.8.2）：租户管理员确认 slug 后进入宽限期（实例停止、成员不能进入），超级管理员可以恢复；
// 到期后清除实例与租户记录，审计保留，其他租户不受影响。
package test

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestTenantDeletion(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	lp.setupFakeNode(t)
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "doomed", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	inst := instOf(r)["id"].(string)
	lp.waitState(t, inst, "running")
	del := func(token, slug string) response {
		return c.do(http.MethodPost, "/tenants/"+w.slugA+":delete", map[string]any{"confirm_slug": slug, "reason": "contract ended"}, bearer(token))
	}

	// 权限与确认：成员 403，slug 不一致 400。
	expect(t, del(w.memberA, w.slugA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, del(w.adminA, "wrong"), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 进入宽限期：状态 deleting，实例停止，成员与租户管理员都不能再进入；租户管理员收到通知。
	r = del(w.adminA, w.slugA)
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "deleting" || r.body["delete_after"] == nil {
		t.Fatalf("deleting tenant: %v", r.body)
	}
	eventually(t, "instance stopped", func() bool {
		return c.do(http.MethodGet, "/instances/"+inst, nil, bearer(w.super), h).str("state") == "stopped"
	})
	expect(t, c.do(http.MethodGet, "/instances", nil, bearer(w.adminA), h), http.StatusForbidden, "TENANT_SUSPENDED")
	expect(t, del(w.super, w.slugA), http.StatusConflict, "INVALID_STATE")
	if !hasNotification(t, c, w.adminA, "tenant.tenant_deletion_scheduled") {
		t.Fatal("tenant admins must be notified")
	}

	// 超级管理员恢复：回到删除前的状态；租户管理员不能恢复。
	expect(t, c.do(http.MethodPost, "/tenants/"+w.slugA+":restore", nil, bearer(w.adminA)), http.StatusForbidden, "TENANT_SUSPENDED")
	r = c.do(http.MethodPost, "/tenants/"+w.slugA+":restore", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "active" || r.body["delete_after"] != nil {
		t.Fatalf("restored tenant: %v", r.body)
	}
	expect(t, c.do(http.MethodGet, "/instances", nil, bearer(w.adminA), h), http.StatusOK, "")

	// 再次删除，宽限期到期后清除：实例先被强制删除，然后删除租户记录。
	expect(t, del(w.adminA, w.slugA), http.StatusOK, "")
	ctx := context.Background()
	later := time.Now().Add(31 * 24 * time.Hour)
	if err := lp.built.TenantDeletion.SweepDeletions(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if g := c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.super)); g.status != http.StatusOK {
		t.Fatalf("the tenant must survive until its grace period ends: %v", g.body)
	}
	eventually(t, "tenant purged", func() bool {
		if err := lp.built.TenantDeletion.SweepDeletions(ctx, later); err != nil {
			t.Fatal(err)
		}
		return c.do(http.MethodGet, "/tenants/"+w.tenantA, nil, bearer(w.super)).status == http.StatusNotFound
	})
	if auditCountAction(t, "purgeTenant") == 0 || auditCountAction(t, "deleteTenant") < 2 || auditCountAction(t, "restoreTenant") == 0 {
		t.Fatal("tenant deletion must be audited and the audit kept")
	}
	// 其他租户不受影响。
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugB, nil, bearer(w.super)), http.StatusOK, "")
}
