//go:build integration

package test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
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

	expect(t, del(w.memberA, w.slugA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, del(w.adminA, "wrong"), http.StatusBadRequest, "INVALID_ARGUMENT")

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
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.adminA)), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/tenants/"+w.slugA+":restore", nil, bearer(w.memberA)), http.StatusForbidden, "TENANT_SUSPENDED")
	expect(t, c.do(http.MethodPost, "/tenants/"+w.slugA+":restore", nil, bearer(w.memberB)), http.StatusNotFound, "NOT_FOUND")
	if !hasNotification(t, c, w.adminA, "tenant.tenant_deletion_scheduled") {
		t.Fatal("tenant admins must be notified")
	}

	r = c.do(http.MethodPost, "/tenants/"+w.slugA+":restore", nil, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "active" || r.body["delete_after"] != nil {
		t.Fatalf("restored tenant: %v", r.body)
	}
	expect(t, c.do(http.MethodGet, "/instances", nil, bearer(w.adminA), h), http.StatusOK, "")
	if !hasNotification(t, c, w.adminA, "tenant.tenant_deletion_cancelled") {
		t.Fatal("tenant admins must be notified when deletion is cancelled")
	}

	expect(t, del(w.adminA, w.slugA), http.StatusOK, "")
	if err := db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), "UPDATE tenants SET delete_after = $1 WHERE id = $2", time.Now().Add(-time.Hour), w.tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodPost, "/tenants/"+w.slugA+":restore", nil, bearer(w.adminA)), http.StatusConflict, "INVALID_STATE")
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
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugB, nil, bearer(w.super)), http.StatusOK, "")
}
