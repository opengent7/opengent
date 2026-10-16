//go:build integration

package test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestLifecyclePoliciesFollowAuthorizedResourceDeletion(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	hA, hB := tenantHeader(w.slugA), tenantHeader(w.slugB)
	put := func(token string, h opt, level, id string) response {
		return c.do(http.MethodPut, "/lifecycle-policies/"+level+"/"+id,
			map[string]any{"idle_timeout_minutes": 60}, bearer(token), h)
	}

	// A project administrator cannot delete the project or clear a policy set by
	// the tenant administrator as a side effect of the rejected request.
	expect(t, put(w.adminA, hA, "project", w.p2), http.StatusOK, "")
	expect(t, c.do(http.MethodDelete, "/projects/"+w.p2, nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/lifecycle-policies/project/"+w.p2, nil, bearer(w.memberA), hA), http.StatusOK, "")

	// A project and its policy in another tenant remain hidden and untouched.
	expect(t, put(w.memberB, hB, "project", w.pB), http.StatusOK, "")
	expect(t, c.do(http.MethodDelete, "/projects/"+w.pB, nil, bearer(w.adminA), hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/lifecycle-policies/project/"+w.pB, nil, bearer(w.memberB), hB), http.StatusOK, "")

	// A purged instance remains as a physical row until its project is deleted.
	// Project deletion must cascade both project- and instance-level policies.
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "purged-policy", "project_id": w.p1}, bearer(w.memberA), hA)
	expect(t, r, http.StatusAccepted, "")
	instanceID := instOf(r)["id"].(string)
	expect(t, put(w.adminA, hA, "project", w.p1), http.StatusOK, "")
	expect(t, put(w.memberA, hA, "instance", instanceID), http.StatusOK, "")

	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		result, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'purged' WHERE tenant_id = $1 AND id = $2`, w.tenantA, instanceID)
		if err != nil {
			return err
		}
		if result.RowsAffected() != 1 {
			return fmt.Errorf("updated %d instances, want 1", result.RowsAffected())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodDelete, "/projects/"+w.p1, nil, bearer(w.adminA), hA), http.StatusNoContent, "")

	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var policies, instances int
		if err := tx.QueryRow(ctx, `
			SELECT count(*) FROM lifecycle_policies
			WHERE tenant_id = $1 AND scope_id = ANY($2::text[])`, w.tenantA, []string{w.p1, instanceID}).Scan(&policies); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM agent_instances WHERE tenant_id = $1 AND id = $2`,
			w.tenantA, instanceID).Scan(&instances); err != nil {
			return err
		}
		if policies != 0 || instances != 0 {
			return fmt.Errorf("project deletion left policies=%d instances=%d", policies, instances)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
