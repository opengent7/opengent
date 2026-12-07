//go:build integration

package test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestCustomImageQuotaUsage(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	memberID := mustUserID(t, c, w.memberA)
	exec := func(sql string, args ...any) {
		t.Helper()
		require.NoError(t, db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), sql, args...)
			return err
		}))
	}
	create := func(token, key, project string) response {
		t.Helper()
		body := map[string]any{"key": key, "name": "Image " + key, "spec": map[string]any{"version": 1}}
		if project != "" {
			body["project_id"] = project
		}
		return c.do(http.MethodPost, "/custom-images", body, bearer(token), h)
	}

	r := c.do(http.MethodPut, "/projects/"+w.p2+"/quota", map[string]any{"custom_images": 1, "instances": 5}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	require.Equal(t, float64(1), r.body["limits"].(map[string]any)["custom_images"])
	require.Equal(t, float64(0), r.body["usage"].(map[string]any)["custom_images"])
	expect(t, c.do(http.MethodPut, "/projects/"+w.p2+"/quota", map[string]any{"custom_images": -1}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPut, "/projects/"+w.p2+"/quota", map[string]any{"custom_images": 3}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/projects/"+w.p2+"/quota", map[string]any{"custom_images": 3}, bearer(w.adminA), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	projImage := create(w.memberA, "proj-one", w.p2)
	expect(t, projImage, http.StatusCreated, "")
	r = create(w.memberA, "proj-two", w.p2)
	expect(t, r, http.StatusUnprocessableEntity, "QUOTA_EXCEEDED")
	d := r.body["error"].(map[string]any)["details"].(map[string]any)
	require.Equal(t, "project", d["scope"])
	require.Equal(t, "custom_images", d["quota"])
	require.Equal(t, float64(1), d["limit"])
	require.Equal(t, w.p2, d["project_id"])
	expect(t, create(w.adminA, "proj-three", w.p2), http.StatusUnprocessableEntity, "QUOTA_EXCEEDED")
	expect(t, create(w.adminA, "other-proj", w.p1), http.StatusCreated, "")
	tenantImage := create(w.adminA, "tenant-one", "")
	expect(t, tenantImage, http.StatusCreated, "")
	r = c.do(http.MethodGet, "/projects/"+w.p2+"/quota", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	require.Equal(t, float64(1), r.body["usage"].(map[string]any)["custom_images"])
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/members/"+memberID+"/quota", map[string]any{"custom_images": 1}, bearer(w.adminA)),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPut, "/quotas/member-defaults", map[string]any{"custom_images": 1}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.do(http.MethodGet, "/tenants/"+w.slugA+"/members/"+memberID+"/quota", nil, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	require.NotContains(t, r.body["usage"].(map[string]any), "custom_images", "member usage has no image count")
	if auditCount(t, "setProjectQuota", w.p2, "success") < 1 {
		t.Fatal("project quota changes must be audited")
	}

	rt := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	tenantID, projID := tenantImage.str("id"), projImage.str("id")
	now := time.Now().UTC()
	monthStart := domain.QuotaMonthStart(now)
	seed := func(image, project string, trigger, status, imageRef, layers string, seconds int64, finished time.Time) string {
		t.Helper()
		id := ids.New(ids.CustomImageBuild)
		var proj any
		if project != "" {
			proj = project
		}
		exec(`INSERT INTO custom_image_builds (id, tenant_id, project_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform,
		      trigger, status, image_ref, layers, build_seconds, scan_status, verification_status, started_at, finished_at)
		      SELECT $1, $2, $3, $4, 1, rv.id, rv.image_ref, 'linux/amd64', $5, $6, $7, $8::jsonb, $9, 'passed', 'skipped', $10, $10
		      FROM runtime_versions rv WHERE rv.id = $11`,
			id, w.tenantA, proj, image, trigger, status, imageRef, layers, seconds, finished, rt)
		return id
	}
	shared := `{"digest":"sha256:shared","size":1000,"base":false}`
	base := `{"digest":"sha256:base","size":999999,"base":true}`
	seed(tenantID, "", "manual", "succeeded", "registry.test/a@sha256:1", "["+base+","+shared+`,{"digest":"sha256:a","size":200,"base":false}]`, 600, now)
	seed(tenantID, "", "revision", "succeeded", "registry.test/a@sha256:2", "["+base+","+shared+"]", 300, now)
	seed(projID, w.p2, "manual", "rejected", "registry.test/p@sha256:3", `[{"digest":"sha256:p","size":50,"base":false}]`, 60, now)
	seed(tenantID, "", "runtime_published", "succeeded", "registry.test/a@sha256:4", "["+shared+"]", 9000, now)
	seed(tenantID, "", "manual", "pruned", "", `[{"digest":"sha256:pruned","size":7777,"base":false}]`, 120, now)
	if monthStart.Before(now.Add(-time.Hour)) {
		seed(tenantID, "", "manual", "succeeded", "registry.test/a@sha256:5", "["+shared+"]", 5000, monthStart.Add(-time.Hour))
	}
	expect(t, c.do(http.MethodPut, "/tenants/"+w.tenantA+"/plan", map[string]any{
		"plan_id":         "pln_default",
		"quota_overrides": map[string]any{"custom_images": 8, "image_storage_gib": 5},
	}, bearer(w.super)), http.StatusOK, "")

	r = c.do(http.MethodGet, "/quotas", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	img := r.body["images"].(map[string]any)
	require.Equal(t, float64(3), img["custom_images"])
	require.Equal(t, float64(8), img["custom_images_limit"])
	require.Equal(t, float64(1000+200+50), img["storage_bytes"], "new layers deduplicated by digest; base layers and pruned builds excluded")
	require.Equal(t, float64(5), img["storage_limit_gib"])
	require.Equal(t, float64(600+300+60+120), img["build_seconds"], "only manual and revision builds of this month count")
	require.Equal(t, float64(600), img["build_minutes_limit"])
	start, err := time.Parse(time.RFC3339, img["build_period_start"].(string))
	require.NoError(t, err)
	require.True(t, start.Equal(monthStart), "build period starts at %v", start)
	tenant := r.body["tenant"].(map[string]any)
	require.Equal(t, float64(8), tenant["limits"].(map[string]any)["custom_images"])
	require.Equal(t, float64(3), tenant["usage"].(map[string]any)["custom_images"])
	expect(t, c.do(http.MethodGet, "/quotas", nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/quotas", nil, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")
	r = c.do(http.MethodGet, "/quotas", nil, bearer(w.super), tenantHeader(w.slugB))
	expect(t, r, http.StatusOK, "")
	require.Equal(t, float64(0), r.body["images"].(map[string]any)["custom_images"], "tenant B sees none of tenant A's images")
	require.Equal(t, float64(0), r.body["images"].(map[string]any)["storage_bytes"])

	day := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
	buildID := seed(tenantID, "", "manual", "succeeded", "registry.test/a@sha256:6", "[]", 30, day)
	record := func(project, instance, metric string, value float64) {
		t.Helper()
		exec(`INSERT INTO usage_records (id, tenant_id, project_id, user_id, instance_id, metric, value, period_start, period_end)
		      VALUES ($1, $2, $3, '', $4, $5, $6, $7, $8)`,
			ids.New(ids.UsageRecord), w.tenantA, project, instance, metric, value, day.Add(9*time.Hour), day.Add(10*time.Hour))
	}
	record("", buildID, "image_build_seconds", 180)
	record("", tenantID, "image_storage_gib_hours", 1.5)
	record(w.p2, projID, "image_storage_gib_hours", 0.25)
	report := func(token, query string) response {
		return c.do(http.MethodGet, "/usage/report?from=2026-10-18&to=2026-10-18&"+query, nil, bearer(token), h)
	}
	r = report(w.adminA, "group_by=instance")
	expect(t, r, http.StatusOK, "")
	tot := r.body["totals"].(map[string]any)
	require.Equal(t, float64(180), tot["image_build_seconds"])
	require.Equal(t, 1.75, tot["image_storage_gib_hours"])
	labels := map[string]string{}
	for _, it := range r.body["items"].([]any) {
		m := it.(map[string]any)
		labels[m["key"].(string)] = m["label"].(string)
	}
	require.Equal(t, "Image tenant-one", labels[buildID], "a build row is labelled with its image name")
	require.Equal(t, "Image tenant-one", labels[tenantID])
	require.Equal(t, "Image proj-one", labels[projID])
	r = report(w.memberA, "group_by=project")
	expect(t, r, http.StatusOK, "")
	tot = r.body["totals"].(map[string]any)
	require.Equal(t, float64(0), tot["image_build_seconds"])
	require.Equal(t, 0.25, tot["image_storage_gib_hours"])
	raw := c.raw(http.MethodGet, "/usage/report/export?group_by=instance&from=2026-10-18&to=2026-10-18", bearer(w.adminA), h)
	require.Equal(t, http.StatusOK, raw.status)
	header := strings.SplitN(raw.text, "\n", 2)[0]
	require.True(t, strings.HasSuffix(strings.TrimSpace(header), "snapshot_storage_gib_hours,image_build_seconds,image_storage_gib_hours"), header)
	require.Contains(t, raw.text, buildID+",Image tenant-one,")

	record(w.p1, "ins_not_an_image", "instance_running_seconds", 3600)
	r = report(w.adminA, "group_by=custom_image")
	expect(t, r, http.StatusOK, "")
	require.Equal(t, "custom_image", r.str("group_by"))
	rows := map[string]map[string]any{}
	for _, it := range r.body["items"].([]any) {
		m := it.(map[string]any)
		rows[m["key"].(string)] = m
	}
	require.Len(t, rows, 2, "one row per image: %v", rows)
	require.Equal(t, "Image tenant-one", rows[tenantID]["label"])
	require.Equal(t, float64(180), rows[tenantID]["metrics"].(map[string]any)["image_build_seconds"], "the build is folded into its image")
	require.Equal(t, 1.5, rows[tenantID]["metrics"].(map[string]any)["image_storage_gib_hours"])
	require.Equal(t, 0.25, rows[projID]["metrics"].(map[string]any)["image_storage_gib_hours"])
	tot = r.body["totals"].(map[string]any)
	require.Equal(t, float64(0), tot["instance_running_seconds"], "instance metrics are not part of the image grouping")
	r = report(w.memberA, "group_by=custom_image")
	expect(t, r, http.StatusOK, "")
	items := r.body["items"].([]any)
	require.Len(t, items, 1)
	require.Equal(t, projID, items[0].(map[string]any)["key"])
	expect(t, c.do(http.MethodGet, "/usage/report?group_by=custom_image", nil, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")
	raw = c.raw(http.MethodGet, "/usage/report/export?group_by=custom_image&from=2026-10-18&to=2026-10-18", bearer(w.adminA), h)
	require.Equal(t, http.StatusOK, raw.status)
	require.True(t, strings.HasPrefix(raw.text, "custom_image,label,"), raw.text)
	require.Contains(t, raw.text, tenantID+",Image tenant-one,")
	require.NotContains(t, raw.text, "ins_not_an_image")
}
