//go:build integration

package test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type imageFixture struct {
	t         *testing.T
	lp        *lifecyclePlatform
	discarded *[]string
}

func (f imageFixture) db() *store.Store {
	if f.lp != nil && f.lp.nodePlatform != nil && f.lp.built != nil && f.lp.built.DB != nil {
		return f.lp.built.DB
	}
	return db
}

func (f imageFixture) exec(sql string, args ...any) {
	f.t.Helper()
	require.NoError(f.t, f.db().WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), sql, args...)
		return err
	}))
}

func (f imageFixture) createImage(key string) string {
	f.t.Helper()
	r := f.lp.c.do(http.MethodPost, "/custom-images", map[string]any{"key": key, "name": key, "spec": map[string]any{"version": 1, "apt": []string{"jq"}}},
		bearer(f.lp.w.adminA), tenantHeader(f.lp.w.slugA))
	expect(f.t, r, http.StatusCreated, "")
	return r.str("id")
}

func (f imageFixture) seedBuild(imageID string, revision int, runtimeID string) (string, string) {
	f.t.Helper()
	id := ids.New(ids.CustomImageBuild)
	ref := fmt.Sprintf("registry.test/opengent/t-%s/img@sha256:%064x", f.lp.w.tenantA[4:], time.Now().UnixNano())
	f.exec(`INSERT INTO custom_image_builds (id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger,
	        status, image_ref, scan_status, verification_status, started_at, finished_at)
	        SELECT $1, $2, $3, $4, rv.id, rv.image_ref, 'linux/amd64', 'manual', 'succeeded', $5, 'passed', 'skipped', now(), now()
	        FROM runtime_versions rv WHERE rv.id = $6`, id, f.lp.w.tenantA, imageID, revision, ref, runtimeID)
	return id, ref
}

func (f imageFixture) recordPass(buildID, runtimeID string) string {
	f.t.Helper()
	id := ids.New(ids.RuntimeVerification)
	f.exec(`INSERT INTO runtime_verifications (id, runtime_version_id, tenant_id, status, created_by, custom_image_build_id, metadata_revision, finished_at)
		SELECT $1, rv.id, $2, 'passed', 'test', $3, rv.metadata_revision, now() FROM runtime_versions rv WHERE rv.id = $4`,
		id, f.lp.w.tenantA, buildID, runtimeID)
	f.exec(`UPDATE custom_image_builds SET verification_status = 'passed', verification_id = $1 WHERE id = $2`, id, buildID)
	return id
}

func (f imageFixture) publish(imageID string, revision int) {
	f.t.Helper()
	expect(f.t, f.lp.c.do(http.MethodPost, "/custom-images/"+imageID+":publish", map[string]any{"revision": revision},
		bearer(f.lp.w.adminA), tenantHeader(f.lp.w.slugA)), http.StatusOK, "")
}

func (f imageFixture) create(token, project string, body map[string]any) response {
	f.t.Helper()
	b := map[string]any{"name": "img-" + ids.New(ids.Instance)[4:14], "project_id": project}
	for k, v := range body {
		b[k] = v
	}
	return f.lp.c.do(http.MethodPost, "/instances", b, bearer(token), tenantHeader(f.lp.w.slugA))
}

func (f imageFixture) discard(r response) {
	f.t.Helper()
	id := instOf(r)["id"].(string)
	f.lp.waitState(f.t, id, "running")
	expect(f.t, f.lp.c.do(http.MethodDelete, "/instances/"+id+"?force=true", nil, bearer(f.lp.w.adminA), tenantHeader(f.lp.w.slugA)), http.StatusAccepted, "")
	if f.discarded != nil {
		*f.discarded = append(*f.discarded, id)
	}
}

func (f imageFixture) waitDiscarded() {
	f.t.Helper()
	for _, id := range *f.discarded {
		var last response
		deadline := time.Now().Add(90 * time.Second)
		for {
			last = f.lp.instance(f.lp.w.adminA, id)
			if last.status == http.StatusNotFound {
				break
			}
			if time.Now().After(deadline) {
				f.t.Fatalf("discarded instance %s was not purged: %d %v", id, last.status, last.body)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	*f.discarded = nil
}

func (f imageFixture) lastEnsureImage(node *fakeNode) string {
	node.mu.Lock()
	defer node.mu.Unlock()
	return node.lastEnsure.GetImage()
}

func (f imageFixture) lastEnsureArch(node *fakeNode) string {
	node.mu.Lock()
	defer node.mu.Unlock()
	return node.lastEnsure.GetArch()
}

func (f imageFixture) count(sql string, args ...any) int {
	f.t.Helper()
	var n int
	require.NoError(f.t, f.db().WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), sql, args...).Scan(&n)
	}))
	return n
}

func raiseQuota(t *testing.T, lp *lifecyclePlatform) {
	t.Helper()
	expect(t, lp.c.do(http.MethodPut, "/tenants/"+lp.w.slugA+"/plan", map[string]any{"plan_id": "pln_default", "quota_overrides": map[string]any{
		"instances": 100, "running_instances": 100, "member_instances": 100, "member_running_instances": 100, "storage_gib": 10000,
	}}, bearer(lp.w.super)), http.StatusOK, "")
}

func TestCustomImageInstanceResolution(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	hA := tenantHeader(w.slugA)
	f := imageFixture{t: t, lp: lp, discarded: new([]string)}
	rtA := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	node, target, _ := lp.setupFakeNode(t)
	raiseQuota(t, lp)

	img1, img2, unpublished := f.createImage("img-one"), f.createImage("img-two"), f.createImage("img-draft")
	build1, ref1 := f.seedBuild(img1, 1, rtA)
	build2, ref2 := f.seedBuild(img2, 1, rtA)
	f.publish(img1, 1)
	f.publish(img2, 1)

	r := f.create(w.memberA, w.p1, map[string]any{"target_id": target})
	expect(t, r, http.StatusAccepted, "")
	std := instOf(r)
	require.Nil(t, std["custom_image_id"])
	f.discard(r)

	r = f.create(w.memberA, w.p1, map[string]any{"custom_image_id": img1, "target_id": target})
	expect(t, r, http.StatusAccepted, "")
	inst := instOf(r)
	require.Equal(t, img1, inst["custom_image_id"])
	require.Equal(t, build1, inst["custom_image_build_id"])
	require.Equal(t, rtA, inst["runtime_version_id"])
	lp.waitState(t, inst["id"].(string), "running")
	require.Equal(t, ref1, f.lastEnsureImage(node))
	require.Equal(t, "amd64", f.lastEnsureArch(node), "custom image builds are single-arch")
	require.Equal(t, 1, f.count(`SELECT count(*) FROM audit_logs WHERE action = 'createInstance' AND resource_id = $1 AND params_digest->>'image_source' = 'member'`, inst["id"]))

	expect(t, c.do(http.MethodPatch, "/custom-images/"+unpublished, map[string]any{"allowed_project_ids": []string{w.p1}}, bearer(w.adminA), hA), http.StatusOK, "")
	expect(t, f.create(w.memberA, w.p1, map[string]any{"custom_image_id": unpublished}), http.StatusNotFound, "NOT_FOUND")
	r = f.create(w.adminA, w.p1, map[string]any{"custom_image_id": unpublished})
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	require.Equal(t, domain.ImageNotPublished, r.body["error"].(map[string]any)["details"].(map[string]any)["reason"])
	expect(t, c.do(http.MethodPost, "/instances", map[string]any{"name": "x", "project_id": w.pB, "custom_image_id": img1}, bearer(w.memberB), tenantHeader(w.slugB)),
		http.StatusNotFound, "NOT_FOUND")

	expect(t, c.do(http.MethodPatch, "/tenants/"+w.slugA, map[string]any{"default_custom_image_id": img2}, bearer(w.memberA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/tenants/"+w.slugA, map[string]any{"default_custom_image_id": unpublished}, bearer(w.adminA)), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.do(http.MethodPatch, "/tenants/"+w.slugA, map[string]any{"default_custom_image_id": img2}, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	require.Equal(t, img2, r.str("default_custom_image_id"))
	r = f.create(w.memberA, w.p1, nil)
	expect(t, r, http.StatusAccepted, "")
	require.Equal(t, img2, instOf(r)["custom_image_id"])
	require.Equal(t, build2, instOf(r)["custom_image_build_id"])
	f.discard(r)

	expect(t, c.do(http.MethodPatch, "/projects/"+w.p1, map[string]any{"default_custom_image_id": img1}, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodPatch, "/projects/"+w.p1, map[string]any{"default_custom_image_id": img1, "member_image_choice": false}, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	require.Equal(t, img1, r.str("default_custom_image_id"))
	require.Equal(t, false, r.body["member_image_choice"])
	expect(t, c.do(http.MethodPatch, "/projects/"+w.p1, map[string]any{"default_custom_image_id": ids.New(ids.CustomImage)}, bearer(w.adminA), hA), http.StatusNotFound, "NOT_FOUND")
	r = f.create(w.memberA, w.p1, nil)
	expect(t, r, http.StatusAccepted, "")
	require.Equal(t, img1, instOf(r)["custom_image_id"])
	f.discard(r)
	r = f.create(w.memberA, w.p1, map[string]any{"custom_image_id": img2})
	expect(t, r, http.StatusForbidden, "PERMISSION_DENIED")
	require.Equal(t, domain.ImageChoiceBlocked, r.body["error"].(map[string]any)["details"].(map[string]any)["reason"])
	r = f.create(w.adminA, w.p1, map[string]any{"custom_image_id": img2})
	expect(t, r, http.StatusAccepted, "")
	require.Equal(t, img2, instOf(r)["custom_image_id"])
	f.discard(r)

	r = c.do(http.MethodGet, "/projects/"+w.p1+"/images", nil, bearer(w.memberA), hA)
	expect(t, r, http.StatusOK, "")
	require.Len(t, r.body["items"], 2)
	require.Equal(t, map[string]any{"custom_image_id": img1, "source": "project_default"}, r.body["effective_default"])
	require.Equal(t, false, r.body["can_choose"])
	expect(t, c.do(http.MethodGet, "/projects/"+w.p3+"/images", nil, bearer(w.memberA), hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/projects/"+w.p1+"/images", nil, bearer(w.memberB), hA), http.StatusNotFound, "NOT_FOUND")

	expect(t, c.do(http.MethodPost, "/custom-images/"+img1+":deprecate", nil, bearer(w.adminA), hA), http.StatusOK, "")
	r = f.create(w.memberA, w.p1, nil)
	expect(t, r, http.StatusAccepted, "")
	fallback := instOf(r)
	require.Equal(t, img2, fallback["custom_image_id"])
	require.Equal(t, 1, f.count(`SELECT count(*) FROM audit_logs WHERE action = 'createInstance' AND resource_id = $1
	    AND params_digest->>'image_source' = 'tenant_default' AND params_digest->'skipped_default_images'->0->>'reason' = 'deprecated'`, fallback["id"]))
	f.discard(r)
	r = c.do(http.MethodGet, "/projects/"+w.p1+"/images", nil, bearer(w.memberA), hA)
	require.Equal(t, map[string]any{"custom_image_id": img2, "source": "tenant_default"}, r.body["effective_default"])
	require.Len(t, r.body["items"], 1)

	rtB := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	r = f.create(w.memberA, w.p1, nil)
	expect(t, r, http.StatusAccepted, "")
	require.Equal(t, rtA, instOf(r)["runtime_version_id"])
	f.discard(r)
	expect(t, c.do(http.MethodPost, "/runtimes/"+rtA+":deprecate", nil, bearer(w.super)), http.StatusOK, "")
	r = f.create(w.memberA, w.p1, nil)
	expect(t, r, http.StatusConflict, "IMAGE_NOT_READY")
	require.Equal(t, rtB, r.body["error"].(map[string]any)["details"].(map[string]any)["runtime_version_id"])
	expect(t, c.do(http.MethodPatch, "/projects/"+w.p1, map[string]any{"default_custom_image_id": nil, "member_image_choice": true, "standard_image_choice": true}, bearer(w.adminA), hA), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/tenants/"+w.slugA, map[string]any{"default_custom_image_id": nil}, bearer(w.adminA)), http.StatusOK, "")
	r = f.create(w.memberA, w.p1, nil)
	expect(t, r, http.StatusAccepted, "")
	require.Nil(t, instOf(r)["custom_image_id"])
	require.Equal(t, rtB, instOf(r)["runtime_version_id"])
	f.discard(r)

	id := inst["id"].(string)
	expect(t, c.do(http.MethodPost, "/instances/"+id+":upgrade", map[string]any{"runtime_version_id": rtB}, bearer(w.memberA), hA), http.StatusConflict, "IMAGE_NOT_READY")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":upgrade", map[string]any{"custom_image_id": unpublished}, bearer(w.memberA), hA), http.StatusNotFound, "NOT_FOUND")
	build2b, ref2b := f.seedBuild(img2, 1, rtB)
	r = c.do(http.MethodPost, "/instances/"+id+":upgrade", map[string]any{"custom_image_id": img2}, bearer(w.memberA), hA)
	expect(t, r, http.StatusAccepted, "")
	require.Equal(t, map[string]any{"custom_image_id": img2}, instOf(r)["pending_image"])
	require.Equal(t, rtB, instOf(r)["pending_runtime_version_id"])
	eventually(t, "image switched", func() bool {
		got := lp.instance(w.memberA, id)
		return got.str("state") == "running" && got.str("custom_image_build_id") == build2b && got.body["pending_image"] == nil
	})
	require.Equal(t, rtB, lp.instance(w.memberA, id).str("runtime_version_id"))
	require.Equal(t, ref2b, f.lastEnsureImage(node))
	expect(t, c.do(http.MethodPost, "/instances/"+id+":upgrade", map[string]any{"custom_image_id": img2}, bearer(w.memberA), hA), http.StatusConflict, "INVALID_STATE")
	r = c.do(http.MethodPost, "/instances/"+id+":upgrade", map[string]any{"custom_image_id": nil}, bearer(w.memberA), hA)
	expect(t, r, http.StatusAccepted, "")
	require.Equal(t, map[string]any{"custom_image_id": nil}, instOf(r)["pending_image"])
	eventually(t, "back to the standard image", func() bool {
		got := lp.instance(w.memberA, id)
		return got.str("state") == "running" && got.body["custom_image_id"] == nil && got.body["pending_image"] == nil
	})
	var rv sqlc.RuntimeVersion
	require.NoError(t, db.WithTx(context.Background(), func(q *sqlc.Queries) error {
		var err error
		rv, err = q.GetRuntimeVersion(context.Background(), rtB)
		return err
	}))
	require.Equal(t, rv.ImageRef, f.lastEnsureImage(node))
	require.Empty(t, f.lastEnsureArch(node), "standard images are multi-arch")
	_ = ref2

	r = f.create(w.memberA, w.p1, map[string]any{"custom_image_id": img2, "target_id": target})
	expect(t, r, http.StatusAccepted, "")
	rev := instOf(r)["id"].(string)
	lp.waitState(t, rev, "running")
	expect(t, c.do(http.MethodPost, "/custom-images/"+img2+"/revisions", map[string]any{"spec": map[string]any{"version": 1, "apt": []string{"jq", "git"}}}, bearer(w.adminA), hA), http.StatusCreated, "")
	build3, ref3 := f.seedBuild(img2, 2, rtB)
	f.publish(img2, 2)
	require.Equal(t, map[string]any{"custom_image_id": img2}, lp.instance(w.memberA, rev).body["pending_image"])
	expect(t, c.do(http.MethodPost, "/instances/"+rev+":restart", nil, bearer(w.memberA), hA), http.StatusAccepted, "")
	eventually(t, "new revision applied", func() bool {
		got := lp.instance(w.memberA, rev)
		return got.str("state") == "running" && got.str("custom_image_build_id") == build3
	})
	require.Equal(t, ref3, f.lastEnsureImage(node))

	f.waitDiscarded()
	f.exec(`UPDATE agent_instances SET pending_image = jsonb_build_object('custom_image_id', $2::text) WHERE id = $1`, id, img2)
	byImage := func(token, image, scope string, h opt) response {
		t.Helper()
		return c.do(http.MethodGet, "/instances?scope="+scope+"&page_size=1&custom_image_id="+image, nil, bearer(token), h)
	}
	idsOf := func(token, image, scope string) []string {
		t.Helper()
		var out []string
		token0 := ""
		for range 10 {
			path := "/instances?scope=" + scope + "&page_size=1&custom_image_id=" + image
			if token0 != "" {
				path += "&page_token=" + token0
			}
			r := c.do(http.MethodGet, path, nil, bearer(token), hA)
			expect(t, r, http.StatusOK, "")
			for _, it := range r.body["items"].([]any) {
				out = append(out, it.(map[string]any)["id"].(string))
			}
			next, _ := r.body["next_page_token"].(string)
			if next == "" {
				return out
			}
			token0 = next
		}
		t.Fatal("too many pages")
		return nil
	}
	require.ElementsMatch(t, []string{rev, id}, idsOf(w.adminA, img2, "tenant"), "current and pending users of the image, paginated")
	require.ElementsMatch(t, []string{rev, id}, idsOf(w.memberA, img2, "mine"))
	expect(t, byImage(w.auditorA, img2, "mine", hA), http.StatusNotFound, "NOT_FOUND")
	require.Empty(t, idsOf(w.adminA, img1, "tenant"), "no instance uses img1 any more")
	require.NotContains(t, idsOf(w.adminA, unpublished, "tenant"), rev)
	expect(t, byImage(w.adminA, "cim_does_not_exist", "tenant", hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, byImage(w.memberB, img2, "mine", tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, byImage(w.super, img2, "tenant", tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
}

func TestCustomImageRegistrySecretForbidden(t *testing.T) {
	lp := startLifecyclePlatform(t)
	w := lp.w
	f := imageFixture{t: t, lp: lp}
	rt := useDefaultRuntime(t, lp.c, w.super, fakeDigestImage())
	node, target, _ := lp.setupFakeNode(t)
	img := f.createImage("img-forbidden")
	f.seedBuild(img, 1, rt)
	f.publish(img, 1)

	node.mu.Lock()
	node.ensureErrorCode = "REGISTRY_SECRET_FORBIDDEN"
	node.mu.Unlock()
	node.failEnsure.Store(true)
	r := f.create(w.memberA, w.p1, map[string]any{"custom_image_id": img, "target_id": target})
	expect(t, r, http.StatusAccepted, "")
	id, opID := instOf(r)["id"].(string), opOf(r)["id"].(string)
	lp.waitState(t, id, "failed")
	require.Equal(t, 1, node.count(node.ensures, id), "a permission failure must not be retried")
	var code, msg string
	require.NoError(t, db.WithScopeTx(context.Background(), store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT error_code, error_message FROM operations WHERE tenant_id = $1 AND id = $2`, w.tenantA, opID).
			Scan(&code, &msg)
	}))
	require.Equal(t, "REGISTRY_SECRET_FORBIDDEN", code)
	require.Contains(t, msg, "REGISTRY_SECRET_FORBIDDEN")
}

func TestCustomImageRolloutWaitsForBuild(t *testing.T) {
	rf := newRolloutFixture(t)
	lp := rf.lp
	f := imageFixture{t: t, lp: lp}
	img := f.createImage("rollout-img")
	oldBuild, _ := f.seedBuild(img, 1, rf.old)
	f.recordPass(oldBuild, rf.old)
	f.publish(img, 1)
	r := f.create(lp.w.memberA, lp.w.p1, map[string]any{"custom_image_id": img, "target_id": rf.target})
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	std := rf.create()

	lp.built.RuntimeRollouts.SetImageBuilds(true, nil)
	target := rf.begin("on_next_start", 100)
	rf.sweep(rf.now)
	row, err := rf.row(id)
	require.NoError(t, err)
	require.Equal(t, "waiting_image", row.Status)
	got := lp.instance(lp.w.memberA, id)
	require.Nil(t, got.body["pending_runtime_version_id"])
	require.Equal(t, target, lp.instance(lp.w.memberA, std).str("pending_runtime_version_id"))
	require.Equal(t, 1, f.count(`SELECT count(*) FROM custom_image_builds WHERE custom_image_id = $1 AND runtime_version_id = $2
	    AND trigger = 'runtime_published' AND status = 'queued'`, img, target))
	rf.sweep(rf.now)
	require.Equal(t, 1, f.count(`SELECT count(*) FROM custom_image_builds WHERE custom_image_id = $1 AND runtime_version_id = $2`, img, target))
	p := lp.c.do(http.MethodGet, "/runtime-rollouts/"+rf.rollout, nil, bearer(lp.w.super))
	require.GreaterOrEqual(t, p.body["progress"].(map[string]any)["waiting_image"], float64(1))
	require.Equal(t, float64(0), p.body["progress"].(map[string]any)["failed"])

	f.exec(`UPDATE custom_image_builds SET status = 'succeeded', image_ref = $3, finished_at = now()
	        WHERE custom_image_id = $1 AND runtime_version_id = $2`, img, target, fmt.Sprintf("registry.test/opengent/t-x/img@sha256:%064x", 7))
	rf.sweep(rf.now)
	row, err = rf.row(id)
	require.NoError(t, err)
	require.Equal(t, "waiting_image", row.Status)
	require.Nil(t, lp.instance(lp.w.memberA, id).body["pending_runtime_version_id"])
	f.exec(`UPDATE custom_image_builds SET verification_status = 'skipped'
	        WHERE custom_image_id = $1 AND runtime_version_id = $2`, img, target)
	rf.sweep(rf.now)
	row, err = rf.row(id)
	require.NoError(t, err)
	require.Equal(t, "pending", row.Status)
	require.Equal(t, target, lp.instance(lp.w.memberA, id).str("pending_runtime_version_id"))
	rf.action(id, "restart")
	rf.waitApplied(id, target)
	require.Equal(t, img, lp.instance(lp.w.memberA, id).str("custom_image_id"))

	rf.change("pause", http.StatusOK, "")
	f.exec(`UPDATE runtime_versions SET metadata_revision = metadata_revision + 1 WHERE id = $1`, rf.old)
	rf.change("rollback", http.StatusOK, "")
	rf.sweep(rf.now)
	row, err = rf.row(id)
	require.NoError(t, err)
	require.Equal(t, oldBuild, row.PreviousCustomImageBuildID.String)
	require.Equal(t, domain.RuntimeRolloutRollbackStateSkippedIncompatible, row.RollbackState)
	require.Equal(t, "previous_custom_image_build_unavailable", row.RollbackReason)
	require.Equal(t, target, rf.instanceRow(id).RuntimeVersionID)
	require.False(t, rf.instanceRow(id).PendingRuntimeVersionID.Valid)
}

func TestCustomImageBlockedRuntimeFallback(t *testing.T) {
	rf := newRolloutFixture(t)
	lp := rf.lp
	f := imageFixture{t: t, lp: lp}
	img := f.createImage("blocked-img")
	f.seedBuild(img, 1, rf.old)
	f.publish(img, 1)
	r := f.create(lp.w.memberA, lp.w.p1, map[string]any{"custom_image_id": img, "target_id": rf.target})
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")

	target := useDefaultRuntime(t, lp.c, lp.w.super, fakeDigestImage())
	lp.built.RuntimeRollouts.SetImageBuilds(true, nil)
	expect(t, lp.c.do(http.MethodPost, "/runtimes/"+rf.old+":block", map[string]any{"reason": "CVE"}, bearer(lp.w.super)), http.StatusOK, "")
	rf.sweep(rf.now)
	require.Equal(t, 1, f.count(`SELECT count(*) FROM custom_image_builds WHERE custom_image_id = $1 AND runtime_version_id = $2
	    AND trigger = 'runtime_blocked' AND status = 'queued'`, img, target))
	got := lp.instance(lp.w.memberA, id)
	require.Nil(t, got.body["pending_runtime_version_id"])
	require.Nil(t, got.body["pending_image"])

	f.exec(`UPDATE custom_image_builds SET status = 'failed', error_code = 'BUILD_FAILED', finished_at = now()
	        WHERE custom_image_id = $1 AND runtime_version_id = $2`, img, target)
	rf.sweep(rf.now.Add(domain.ScheduledSnapshotIdle + time.Minute))
	require.Equal(t, 1, f.count(`SELECT count(*) FROM instance_events WHERE instance_id = $1 AND type = 'instance.warning'
	    AND data->>'code' = 'custom_image_unavailable' AND data->>'reason' = 'build_failed'`, id))
	require.Equal(t, 1, f.count(`SELECT count(*) FROM notifications WHERE type = 'custom_image.unavailable' AND data->>'instance_id' = $1`, id))
	require.Equal(t, 1, rf.auditCount("fallbackCustomImage", id, "success"))
	require.Equal(t, 1, f.count(`SELECT count(*) FROM notifications WHERE type = 'custom_image.build_failed' AND tenant_id = $1`, lp.w.tenantA))
	eventually(t, "fallback applied", func() bool {
		got := lp.instance(lp.w.memberA, id)
		return got.str("state") == "running" && got.str("runtime_version_id") == target && got.body["custom_image_id"] == nil
	})
	rf.sweep(rf.now.Add(time.Hour))
	require.Equal(t, 1, f.count(`SELECT count(*) FROM instance_events WHERE instance_id = $1 AND data->>'code' = 'custom_image_unavailable'`, id))
	require.Equal(t, 1, f.count(`SELECT count(*) FROM notifications WHERE type = 'custom_image.build_failed' AND tenant_id = $1`, lp.w.tenantA))

	require.Equal(t, 1, f.count(`SELECT count(*) FROM instance_events WHERE instance_id = $1 AND type = 'instance.warning'
	    AND data->>'instance_id' = $1 AND data->>'custom_image_id' = $2`, id, img))
	warning := func(token string) map[string]any {
		t.Helper()
		w, _ := lp.instance(token, id).body["image_warning"].(map[string]any)
		return w
	}
	for _, token := range []string{lp.w.memberA, lp.w.adminA} {
		w := warning(token)
		require.NotNil(t, w, "image_warning must be persisted on the instance")
		require.Equal(t, "custom_image_unavailable", w["code"])
		require.Equal(t, img, w["custom_image_id"])
		require.Equal(t, target, w["runtime_version_id"])
		require.Equal(t, "build_failed", w["reason"])
		require.NotEmpty(t, w["occurred_at"])
	}
	list := lp.c.do(http.MethodGet, "/instances?scope=mine", nil, bearer(lp.w.memberA), tenantHeader(lp.w.slugA))
	expect(t, list, http.StatusOK, "")
	found := false
	for _, it := range list.body["items"].([]any) {
		if m := it.(map[string]any); m["id"] == id {
			found = m["image_warning"] != nil
		}
	}
	require.True(t, found, "the instance list carries image_warning too")

	f.seedBuild(img, 1, target)
	expect(t, lp.c.do(http.MethodPost, "/instances/"+id+":upgrade", map[string]any{"custom_image_id": img}, bearer(lp.w.memberA),
		tenantHeader(lp.w.slugA)), http.StatusAccepted, "")
	require.Nil(t, warning(lp.w.memberA))
	eventually(t, "custom image applied again", func() bool {
		got := lp.instance(lp.w.memberA, id)
		return got.str("state") == "running" && got.body["custom_image_id"] == img && got.body["image_warning"] == nil
	})
}

func TestCustomImageVerificationRevision(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	ctx := t.Context()
	f := imageFixture{t: t, lp: lp}
	ref := fakeDigestImage()
	runtimeID := useDefaultRuntime(t, c, w.super, ref)
	imageID := f.createImage("verified-image")
	buildID, buildRef := f.seedBuild(imageID, 1, runtimeID)
	proof := f.recordPass(buildID, runtimeID)
	reused, _ := f.seedBuild(imageID, 1, runtimeID)
	f.exec(`UPDATE custom_image_builds SET verification_id = $1 WHERE id = $2`, proof, reused)
	publish := func() response {
		return c.do(http.MethodPost, "/custom-images/"+imageID+":publish", map[string]any{"revision": 1}, bearer(w.adminA), tenantHeader(w.slugA))
	}
	check := func(wantProof string, builds ...string) {
		t.Helper()
		require.NoError(t, db.WithTenant(ctx, w.tenantA, "", func(q *sqlc.Queries) error {
			got, err := q.GetRevisionVerification(ctx, sqlc.GetRevisionVerificationParams{
				TenantID: w.tenantA, CustomImageID: imageID, Revision: 1, RuntimeVersionID: runtimeID,
			})
			if wantProof == "" {
				require.ErrorIs(t, err, pgx.ErrNoRows)
			} else {
				require.NoError(t, err)
				require.Equal(t, wantProof, got.String)
			}
			rows, err := q.ListResolvableImageBuilds(ctx, sqlc.ListResolvableImageBuildsParams{
				TenantID: w.tenantA, CustomImageID: imageID, Revision: 1,
			})
			require.NoError(t, err)
			var actual []string
			for _, row := range rows {
				actual = append(actual, row.ID)
			}
			require.ElementsMatch(t, builds, actual)
			return nil
		}))
	}
	check(proof, buildID, reused)
	f.exec(`UPDATE runtime_verifications SET tenant_id = $1 WHERE id = $2`, w.tenantB, proof)
	check("")
	f.exec(`UPDATE runtime_verifications SET tenant_id = $1, custom_image_build_id = $2 WHERE id = $3`, w.tenantA, reused, proof)
	check("")
	f.exec(`UPDATE runtime_verifications SET custom_image_build_id = $1, status = 'failed' WHERE id = $2`, buildID, proof)
	check("")
	f.exec(`UPDATE runtime_verifications SET status = 'passed' WHERE id = $1`, proof)
	require.NoError(t, db.WithTenant(ctx, w.tenantB, "", func(q *sqlc.Queries) error {
		_, err := q.GetUsableCustomImageBuild(ctx, sqlc.GetUsableCustomImageBuildParams{TenantID: w.tenantA, ID: buildID})
		require.ErrorIs(t, err, pgx.ErrNoRows)
		return nil
	}))
	expect(t, publish(), http.StatusOK, "")
	legacy, _ := f.seedBuild(imageID, 1, runtimeID)
	check(proof, buildID, reused, legacy)
	published := auditCount(t, "publishCustomImage", imageID, "success")
	before, err := db.Queries().GetRuntimeVersionByID(ctx, runtimeID)
	require.NoError(t, err)
	expect(t, c.do(http.MethodPost, "/runtimes:register-from-image", map[string]any{
		"image": ref, "auto_verify": false, "manifest": map[string]any{
			"schema": 1, "version": before.Version, "t3_version": before.T3Version, "features": []string{}, "clis_known": true,
		},
	}, bearer(w.super)), http.StatusOK, "")
	after, err := db.Queries().GetRuntimeVersionByID(ctx, runtimeID)
	require.NoError(t, err)
	require.Equal(t, before.MetadataRevision+1, after.MetadataRevision)
	check("")
	expect(t, publish(), http.StatusConflict, "IMAGE_NOT_READY")
	require.Equal(t, published, auditCount(t, "publishCustomImage", imageID, "success"))
	require.NoError(t, db.WithTenant(ctx, w.tenantA, "", func(q *sqlc.Queries) error {
		_, err := q.GetEnsureImageBuild(ctx, sqlc.GetEnsureImageBuildParams{
			TenantID: w.tenantA, ID: buildID, RuntimeVersionID: runtimeID, CustomImageID: imageID, ImageRef: buildRef,
		})
		require.ErrorIs(t, err, pgx.ErrNoRows)
		pending, err := json.Marshal(domain.PendingImage{CustomImageID: &imageID, CustomImageBuildID: buildID})
		require.NoError(t, err)
		inst := sqlc.AgentInstance{ID: ids.New(ids.Instance), TenantID: w.tenantA, RuntimeVersionID: runtimeID, Image: ref, PendingImage: pending}
		eff, _, err := lifecycle.EffectiveEnsureInstance(ctx, q, inst)
		require.NoError(t, err)
		require.Equal(t, ref, eff.Image)
		current, res, err := lifecycle.ApplyPending(ctx, q, inst)
		require.NoError(t, err)
		require.True(t, res.Waiting)
		require.Equal(t, inst, current)
		return nil
	}))
	newBuild, _ := f.seedBuild(imageID, 1, runtimeID)
	fresh := f.recordPass(newBuild, runtimeID)
	check(fresh, newBuild)
	expect(t, publish(), http.StatusOK, "")
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	result := make(chan response, 1)
	require.NoError(t, db.WithScopeTx(waitCtx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(waitCtx, `UPDATE runtime_versions SET metadata_revision = metadata_revision + 1 WHERE id = $1`, runtimeID); err != nil {
			return err
		}
		go func() { result <- publish() }()
		for {
			var waiting bool
			err := db.Pool().QueryRow(waitCtx, `SELECT EXISTS (SELECT 1 FROM pg_locks
				WHERE NOT granted AND $1::int = ANY(pg_blocking_pids(pid)))`, tx.Conn().PgConn().PID()).Scan(&waiting)
			if err != nil || waiting {
				return err
			}
			select {
			case r := <-result:
				return fmt.Errorf("publish returned %d before the metadata transaction finished", r.status)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}))
	select {
	case r := <-result:
		expect(t, r, http.StatusConflict, "IMAGE_NOT_READY")
	case <-waitCtx.Done():
		t.Fatal(waitCtx.Err())
	}
	check("")
	require.Equal(t, published+1, auditCount(t, "publishCustomImage", imageID, "success"))
}
