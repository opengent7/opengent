//go:build integration

// 跨租户构建队列（CI6c，listPlatformImageBuilds）：超级管理员看到所有租户的构建，按状态（可重复）、租户与构建机筛选，
// 新的在前、游标分页；只含元数据；租户管理员 403；每次查询写审计。构建记录用 SQL 写入（流水线见 CI3 / CI4 的测试）。
package test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestCustomImagePlatformBuildQueue(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	hA, hB, ph := tenantHeader(w.slugA), tenantHeader(w.slugB), tenantHeader("platform-pool")
	exec := func(sql string, args ...any) {
		t.Helper()
		require.NoError(t, db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), sql, args...)
			return err
		}))
	}

	// Runtime 版本（只发布，不设为默认）与资源池中的构建机。
	version := "test-" + ids.New(ids.RuntimeVersion)[4:16]
	r := c.do(http.MethodPost, "/runtimes", map[string]any{"version": version, "image": fakeDigestImage(), "t3_version": "test"}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	runtimeID := r.str("id")
	expect(t, c.do(http.MethodPost, "/runtimes/"+runtimeID+":publish", nil, bearer(w.super)), http.StatusOK, "")
	builder := c.do(http.MethodPost, "/targets", map[string]any{"name": "builder-" + w.slugA, "type": "docker"}, bearer(w.super), ph).str("id")
	require.NotEmpty(t, builder)

	spec := map[string]any{"version": 1, "apt": []string{"jq"}}
	r = c.do(http.MethodPost, "/custom-images", map[string]any{"key": "queue-a", "name": "Queue A", "spec": spec}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	imgA := r.str("id")
	r = c.do(http.MethodPost, "/custom-images", map[string]any{"key": "queue-b", "name": "Queue B", "spec": spec}, bearer(w.super), hB)
	expect(t, r, http.StatusCreated, "")
	imgB := r.str("id")

	// A：一个排队、一个构建中（派发到构建机，arm64：进行中的构建按"修订 × Runtime × 架构"唯一）、一个失败；B：一个成功。
	// 创建时间依次递增。
	base := time.Now().UTC().Add(-time.Hour)
	seed := func(tenant, image, status, errorCode, target string, offset time.Duration) string {
		platform := "linux/amd64"
		if status == "building" {
			platform = "linux/arm64"
		}
		t.Helper()
		id := ids.New(ids.CustomImageBuild)
		var tgt any
		if target != "" {
			tgt = target
		}
		imageRef := ""
		if status == "succeeded" {
			imageRef = "registry.test/opengent/t/img@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		}
		exec(`INSERT INTO custom_image_builds (id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, status,
		        error_code, error, image_ref, builder_target_id, created_at, updated_at)
		      SELECT $1, $2, $3, 1, rv.id, rv.image_ref, $10, 'manual', $4, $5, CASE WHEN $5 = '' THEN '' ELSE 'secret build output' END, $6, $7, $8, $8
		      FROM runtime_versions rv WHERE rv.id = $9`, id, tenant, image, status, errorCode, imageRef, tgt, base.Add(offset), runtimeID, platform)
		return id
	}
	queued := seed(w.tenantA, imgA, "queued", "", "", time.Minute)
	building := seed(w.tenantA, imgA, "building", "", builder, 2*time.Minute)
	failed := seed(w.tenantA, imgA, "failed", "BUILD_FAILED", builder, 3*time.Minute)
	succeeded := seed(w.tenantB, imgB, "succeeded", "", "", 4*time.Minute)

	list := func(query string) ([]map[string]any, string) {
		t.Helper()
		r := c.do(http.MethodGet, "/platform/image-builds"+query, nil, bearer(w.super))
		expect(t, r, http.StatusOK, "")
		var out []map[string]any
		for _, it := range r.body["items"].([]any) {
			out = append(out, it.(map[string]any))
		}
		next, _ := r.body["next_page_token"].(string)
		return out, next
	}
	idsOf := func(items []map[string]any) []string {
		out := make([]string, 0, len(items))
		for _, it := range items {
			out = append(out, it["id"].(string))
		}
		return out
	}

	// 两个租户、新的在前；元数据带租户、镜像、Runtime 版本与构建机名称，不含失败说明正文与产物。
	items, _ := list("?page_size=200&tenant_id=" + w.tenantA)
	require.Equal(t, []string{failed, building, queued}, idsOf(items))
	f := items[0]
	require.Equal(t, w.slugA, f["tenant_slug"])
	require.Equal(t, "queue-a", f["custom_image_key"])
	require.Equal(t, "Queue A", f["custom_image_name"])
	require.Equal(t, version, f["runtime_version"])
	require.Equal(t, builder, f["builder_target_id"])
	require.Equal(t, "builder-"+w.slugA, f["builder_target_name"])
	require.Equal(t, "BUILD_FAILED", f["error_code"])
	require.NotContains(t, f, "error")
	require.NotContains(t, f, "image_ref")
	require.NotContains(t, items[2], "builder_target_id")
	items, _ = list("?page_size=200&tenant_id=" + w.tenantB)
	require.Equal(t, []string{succeeded}, idsOf(items))

	// 状态可重复；构建机筛选；状态与租户组合。
	items, _ = list("?page_size=200&status=queued&status=building&tenant_id=" + w.tenantA)
	require.Equal(t, []string{building, queued}, idsOf(items))
	items, _ = list("?page_size=200&builder_target_id=" + builder)
	require.Equal(t, []string{failed, building}, idsOf(items))
	items, _ = list("?page_size=200&status=succeeded&tenant_id=" + w.tenantA)
	require.Empty(t, items)

	// 游标分页。
	page1, next := list("?page_size=2&tenant_id=" + w.tenantA)
	require.Equal(t, []string{failed, building}, idsOf(page1))
	require.NotEmpty(t, next)
	page2, next := list("?page_size=2&tenant_id=" + w.tenantA + "&page_token=" + next)
	require.Equal(t, []string{queued}, idsOf(page2))
	require.Empty(t, next)

	// 参数错误与权限：未知状态 400；租户管理员、成员 403（平台接口不带租户，不存在跨租户 404）。
	expect(t, c.do(http.MethodGet, "/platform/image-builds?status=running", nil, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodGet, "/platform/image-builds?page_token=bogus", nil, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodGet, "/platform/image-builds", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/platform/image-builds", nil, bearer(w.memberB), hB), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/platform/image-builds", nil), http.StatusUnauthorized, "UNAUTHENTICATED")

	if auditCount(t, "listPlatformImageBuilds", "", "success") < 7 {
		t.Fatal("platform build queue reads must be audited")
	}
}
