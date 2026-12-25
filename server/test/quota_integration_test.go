//go:build integration

package test

import (
	"fmt"
	"net/http"
	"testing"
)

func TestQuotaManagement(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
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

func TestQuotaConcurrentCreateWakeAndPurge(t *testing.T) {
	for _, scope := range []string{"tenant", "member"} {
		t.Run(scope, func(t *testing.T) {
			lp := startLifecyclePlatform(t)
			c, w := lp.c, lp.w
			h := tenantHeader(w.slugA)
			useDefaultRuntime(t, c, w.super, fakeDigestImage())
			node, _, _ := lp.setupFakeNode(t)
			memberID := mustUserID(t, c, w.memberA)
			prefix := ""
			if scope == "member" {
				prefix = "member_"
			}
			limits := map[string]any{prefix + "running_instances": 1, prefix + "instances": 2}
			expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/plan", map[string]any{
				"plan_id": "pln_default", "quota_overrides": limits,
			}, bearer(w.super)), http.StatusOK, "")

			checkUsage := func(total, running int) {
				t.Helper()
				tenant := c.do(http.MethodGet, "/quotas", nil, bearer(w.adminA), h)
				member := c.do(http.MethodGet, "/tenants/"+w.slugA+"/members/"+memberID+"/quota", nil, bearer(w.memberA))
				project := c.do(http.MethodGet, "/projects/"+w.p1+"/quota", nil, bearer(w.memberA), h)
				for _, r := range []response{tenant, member, project} {
					expect(t, r, http.StatusOK, "")
				}
				for level, body := range map[string]map[string]any{
					"tenant": tenant.body["tenant"].(map[string]any), "member": member.body, "project": project.body,
				} {
					u := body["usage"].(map[string]any)
					if u["instances"] != float64(total) || u["running_instances"] != float64(running) ||
						(u["cpu_millis"].(float64) > 0) != (running > 0) || (u["memory_bytes"].(float64) > 0) != (running > 0) ||
						(u["disk_bytes"].(float64) > 0) != (total > 0) {
						t.Fatalf("%s usage = %v, want total=%d running=%d", level, u, total, running)
					}
				}
			}
			create := func(i int) response {
				return c.do(http.MethodPost, "/instances", map[string]any{
					"name": fmt.Sprintf("quota-%d", i), "project_id": w.p1,
				}, bearer(w.memberA), h)
			}
			denied := func(r response, quota string) {
				t.Helper()
				expect(t, r, http.StatusUnprocessableEntity, "QUOTA_EXCEEDED")
				d := r.body["error"].(map[string]any)["details"].(map[string]any)
				if d["scope"] != scope || d["quota"] != quota || d["limit"] != float64(limits[prefix+quota].(int)) {
					t.Fatalf("quota details = %v, want %s %s", d, scope, quota)
				}
			}
			race := func(n int, request func(int) response) string {
				t.Helper()
				start := make(chan struct{})
				results := make(chan response, n)
				for i := range n {
					go func() {
						<-start
						results <- request(i)
					}()
				}
				close(start)
				var accepted []string
				for range n {
					r := <-results
					if r.status == http.StatusAccepted {
						accepted = append(accepted, instOf(r)["id"].(string))
					} else {
						denied(r, "running_instances")
					}
				}
				if len(accepted) != 1 {
					t.Fatalf("accepted %d of %d concurrent requests, want 1", len(accepted), n)
				}
				return accepted[0]
			}
			hibernate := func(id string) {
				t.Helper()
				lp.waitState(t, id, "running")
				expect(t, c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
				lp.waitState(t, id, "hibernated")
			}
			first := race(6, create)
			checkUsage(1, 1)
			hibernate(first)
			checkUsage(1, 0)
			second := create(6)
			expect(t, second, http.StatusAccepted, "")
			ids := []string{first, instOf(second)["id"].(string)}
			hibernate(ids[1])
			checkUsage(2, 0)
			denied(create(7), "instances")
			winner := race(len(ids), func(i int) response {
				return c.do(http.MethodPost, "/instances/"+ids[i]+":wake", nil, bearer(w.memberA), h)
			})
			checkUsage(2, 1)
			hibernate(winner)
			for i, id := range ids {
				func() {
					node.mu.Lock()
					defer node.mu.Unlock()
					r := c.do(http.MethodDelete, "/instances/"+id, nil, bearer(w.memberA), h)
					expect(t, r, http.StatusAccepted, "")
					if instOf(r)["state"] != "deleting" {
						t.Fatal("expected a pending purge")
					}
					checkUsage(2-i, 0)
					if i == 0 {
						denied(create(8), "instances")
					}
				}()
				eventually(t, "storage purged", func() bool { return lp.instance(w.adminA, id).status == http.StatusNotFound })
				checkUsage(1-i, 0)
			}
			expect(t, create(9), http.StatusAccepted, "")
			checkUsage(1, 1)
		})
	}
}

func TestQuotaWritesSerializeWithAdmission(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	uid := mustUserID(t, c, w.memberA)
	for _, tc := range []struct{ name, path, field string }{
		{"defaults", "/quotas/member-defaults", "admin_member_defaults"},
		{"member", "/tenants/" + w.slugA + "/members/" + uid + "/quota", "override"},
		{"project", "/projects/" + w.p1 + "/quota", "limits"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := requestBehindLock(t, `SELECT pg_advisory_xact_lock(hashtextextended('opengent.instances:' || $1::text,0))`, []any{w.tenantA}, func() response {
				return c.do(http.MethodPut, tc.path, map[string]any{"instances": 7}, bearer(w.adminA), tenantHeader(w.slugA))
			})
			expect(t, r, http.StatusOK, "")
			limits, ok := r.body[tc.field].(map[string]any)
			if !ok || limits["instances"] != float64(7) {
				t.Fatalf("missing updated %s", tc.field)
			}
		})
	}
}

func TestQuotaConcurrentReplacement(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	uid := mustUserID(t, c, w.memberA)
	for _, tc := range []struct{ name, path, field, write string }{
		{"defaults", "/quotas/member-defaults", "admin_member_defaults", `UPDATE tenants SET member_quota_defaults='{"instances":5}' FROM locked WHERE id=$1`},
		{"member", "/tenants/" + w.slugA + "/members/" + uid + "/quota", "override", `UPDATE memberships SET quota_overrides='{"instances":5}' FROM locked WHERE tenant_id=$1 AND role='member'`},
		{"project", "/projects/" + w.p1 + "/quota", "limits", `UPDATE projects SET quota_overrides='{"instances":5}' FROM locked WHERE tenant_id=$1 AND slug='p1'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stmt := `WITH locked AS MATERIALIZED (SELECT pg_advisory_xact_lock(hashtextextended('opengent.instances:' || $1::text,0))) ` + tc.write
			request := func() response {
				return c.do(http.MethodPut, tc.path, map[string]any{"instances": 7}, bearer(w.adminA), tenantHeader(w.slugA))
			}
			r := requestBehindLock(t, stmt, []any{w.tenantA}, request)
			expect(t, r, http.StatusConflict, "CONFLICT")
			readPath := tc.path
			if tc.name == "defaults" {
				readPath = "/quotas"
			}
			current := c.do(http.MethodGet, readPath, nil, bearer(w.adminA), tenantHeader(w.slugA))
			expect(t, current, http.StatusOK, "")
			if current.body[tc.field].(map[string]any)["instances"] != float64(5) {
				t.Fatal("concurrent write overwritten")
			}
			expect(t, request(), http.StatusOK, "")
		})
	}
}

func TestQuotaAdmissionReadsProjectAfterLock(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	r := requestBehindLock(t, `WITH locked AS MATERIALIZED (SELECT pg_advisory_xact_lock(hashtextextended('opengent.instances:' || $1::text,0)))
		UPDATE projects SET quota_overrides='{"instances":0}' FROM locked WHERE tenant_id=$1 AND id=$2`, []any{w.tenantA, w.p1}, func() response {
		return c.do(http.MethodPost, "/instances", map[string]any{"name": "quota-after-wait", "project_id": w.p1}, bearer(w.memberA), tenantHeader(w.slugA))
	})
	expect(t, r, http.StatusUnprocessableEntity, "QUOTA_EXCEEDED")
	if r.body["error"].(map[string]any)["details"].(map[string]any)["scope"] != "project" {
		t.Fatal("stale project quota used after lock wait")
	}
}
