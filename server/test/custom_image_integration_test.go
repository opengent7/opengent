//go:build integration

// 自定义镜像（PRD §9.6，D-081，plan-custom-images.md CI1）：规范预览、镜像与修订的维护、项目自用镜像的审批、
// 构建开关（关闭时 503）与构建记录；每个接口覆盖成功、无权限（403）与跨租户（404）。
package test

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestCustomImages(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	hA, hB := tenantHeader(w.slugA), tenantHeader(w.slugB)
	do := func(method, token, path string, body any, h opt) response {
		t.Helper()
		return c.do(method, path, body, bearer(token), h)
	}
	spec := map[string]any{"version": 1, "apt": []string{"postgresql-client"}, "env": map[string]string{"PGCONNECT_TIMEOUT": "10"}}

	// --- 规范预览：租户管理员与项目管理员；审计员 403；其他租户 404。
	r := do(http.MethodPost, w.adminA, "/custom-images:render", map[string]any{"spec": spec}, hA)
	expect(t, r, http.StatusOK, "")
	if r.body["valid"] != true || r.str("dockerfile") == "" || r.str("profile_script") == "" || len(r.str("spec_hash")) != 64 {
		t.Fatalf("render: %v", r.body)
	}
	r = do(http.MethodPost, w.memberA, "/custom-images:render", map[string]any{"spec": map[string]any{"version": 1, "apt": []string{"BAD"}, "env": map[string]string{"PATH": "/x"}}}, hA)
	expect(t, r, http.StatusOK, "")
	if r.body["valid"] != false || r.str("dockerfile") != "" || len(r.body["violations"].([]any)) != 2 {
		t.Fatalf("render invalid: %v", r.body)
	}
	expect(t, do(http.MethodPost, w.auditorA, "/custom-images:render", map[string]any{"spec": spec}, hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, do(http.MethodPost, w.memberB, "/custom-images:render", map[string]any{"spec": spec}, hA), http.StatusNotFound, "NOT_FOUND")

	// --- 新建：租户公用镜像只能由租户管理员创建；项目自用镜像由该项目的项目管理员创建（memberA 是 p2 的项目管理员）。
	tenantBody := map[string]any{"key": "java-21", "name": "Java 21", "spec": spec}
	expect(t, do(http.MethodPost, w.memberA, "/custom-images", tenantBody, hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, do(http.MethodPost, w.memberB, "/custom-images", tenantBody, hA), http.StatusNotFound, "NOT_FOUND")
	r = do(http.MethodPost, w.adminA, "/custom-images", tenantBody, hA)
	expect(t, r, http.StatusCreated, "")
	tenantImage := r.str("id")
	if r.str("scope") != "tenant" || r.body["latest_revision"] != float64(1) || r.body["pending_revisions"] != float64(0) || r.body["published_revision"] != nil {
		t.Fatalf("tenant image: %v", r.body)
	}
	expect(t, do(http.MethodPost, w.adminA, "/custom-images", tenantBody, hA), http.StatusConflict, "CONFLICT")
	expect(t, do(http.MethodPost, w.adminA, "/custom-images", map[string]any{"key": "Bad Key", "name": "x", "spec": spec}, hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = do(http.MethodPost, w.adminA, "/custom-images", map[string]any{"key": "bad", "name": "x", "spec": map[string]any{
		"version": 1, "files": []map[string]any{{"path": "/opt/opengent/runtime/og-init", "content": "x"}},
	}}, hA)
	expect(t, r, http.StatusBadRequest, "IMAGE_SPEC_INVALID")
	if v := r.body["error"].(map[string]any)["details"].(map[string]any)["violations"].([]any); len(v) != 1 ||
		v[0].(map[string]any)["field"] != "files[0].path" {
		t.Fatalf("violations: %v", r.body)
	}
	projBody := func(project string) map[string]any {
		return map[string]any{"key": "tools-" + project[len(project)-6:], "name": "Tools", "project_id": project, "spec": spec}
	}
	r = do(http.MethodPost, w.memberA, "/custom-images", projBody(w.p2), hA)
	expect(t, r, http.StatusCreated, "")
	projImage := r.str("id")
	if r.str("scope") != "project" || r.str("project_id") != w.p2 || r.body["pending_revisions"] != float64(1) {
		t.Fatalf("project image: %v", r.body)
	}
	expect(t, do(http.MethodPost, w.memberA, "/custom-images", projBody(w.p1), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, do(http.MethodPost, w.memberA, "/custom-images", projBody(w.p3), hA), http.StatusNotFound, "NOT_FOUND")
	r = do(http.MethodPost, w.adminA, "/custom-images", map[string]any{"key": "x", "name": "x", "project_id": w.p2, "allowed_project_ids": []string{w.p1}, "spec": spec}, hA)
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	// 租户管理员创建的项目自用镜像修订直接为已批准。
	r = do(http.MethodPost, w.adminA, "/custom-images", projBody(w.p3), hA)
	expect(t, r, http.StatusCreated, "")
	p3Image := r.str("id")
	r = do(http.MethodGet, w.adminA, "/custom-images/"+p3Image+"/revisions/1", nil, hA)
	expect(t, r, http.StatusOK, "")
	if r.str("approval_status") != "approved" || r.str("reviewed_by") == "" {
		t.Fatalf("admin-created project revision: %v", r.body)
	}

	// --- 读取：项目管理员可以只读查看对其项目可用的租户公用镜像；审计员（不在任何项目）看不到未发布的镜像；跨租户 404。
	expect(t, do(http.MethodGet, w.adminA, "/custom-images/"+tenantImage, nil, hA), http.StatusOK, "")
	expect(t, do(http.MethodGet, w.memberA, "/custom-images/"+tenantImage, nil, hA), http.StatusOK, "")
	expect(t, do(http.MethodGet, w.auditorA, "/custom-images/"+tenantImage, nil, hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, do(http.MethodGet, w.memberB, "/custom-images/"+tenantImage, nil, hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, do(http.MethodGet, w.memberB, "/custom-images/"+tenantImage, nil, hA), http.StatusNotFound, "NOT_FOUND")
	listKeys := func(token, query string, h opt) int {
		t.Helper()
		r := do(http.MethodGet, token, "/custom-images"+query, nil, h)
		expect(t, r, http.StatusOK, "")
		return len(r.body["items"].([]any))
	}
	if n := listKeys(w.adminA, "", hA); n != 3 {
		t.Fatalf("admin list: %d", n)
	}
	if n := listKeys(w.memberA, "", hA); n != 2 {
		t.Fatalf("project admin list: %d", n)
	}
	if n := listKeys(w.memberA, "?project_id="+w.p1, hA); n != 1 {
		t.Fatalf("project admin list for p1: %d", n)
	}
	if n := listKeys(w.auditorA, "", hA); n != 0 {
		t.Fatalf("auditor list: %d", n)
	}
	if n := listKeys(w.memberB, "", hB); n != 0 {
		t.Fatalf("tenant B list: %d", n)
	}
	expect(t, do(http.MethodGet, w.memberA, "/custom-images?project_id="+w.p3, nil, hA), http.StatusNotFound, "NOT_FOUND")

	// --- 修改：可用项目只用于租户公用镜像；验证所有者必须是项目成员。
	expect(t, do(http.MethodPatch, w.memberA, "/custom-images/"+tenantImage, map[string]any{"description": "x"}, hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, do(http.MethodPatch, w.memberB, "/custom-images/"+tenantImage, map[string]any{"description": "x"}, hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, do(http.MethodPatch, w.adminA, "/custom-images/"+tenantImage, map[string]any{"allowed_project_ids": []string{ids.New(ids.Project)}}, hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = do(http.MethodPatch, w.adminA, "/custom-images/"+tenantImage, map[string]any{"allowed_project_ids": []string{w.p1, w.p1}, "auto_rebuild": false}, hA)
	expect(t, r, http.StatusOK, "")
	if ap := r.body["allowed_project_ids"].([]any); len(ap) != 1 || ap[0] != w.p1 || r.body["auto_rebuild"] != false {
		t.Fatalf("update: %v", r.body)
	}
	// memberA 只是 p1 的成员：镜像不再对其管理的 p2 可用，未发布时看不到。
	expect(t, do(http.MethodGet, w.memberA, "/custom-images/"+tenantImage, nil, hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, do(http.MethodPatch, w.memberA, "/custom-images/"+projImage, map[string]any{"verification": map[string]any{"project_id": w.p2, "owner_id": mustUserID(t, c, w.adminA)}}, hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = do(http.MethodPatch, w.memberA, "/custom-images/"+projImage, map[string]any{"name": "Tools 2", "verification": map[string]any{"project_id": w.p2, "owner_id": mustUserID(t, c, w.memberA)}}, hA)
	expect(t, r, http.StatusOK, "")
	if r.str("name") != "Tools 2" || r.body["verification"].(map[string]any)["project_id"] != w.p2 {
		t.Fatalf("update project image: %v", r.body)
	}
	expect(t, do(http.MethodPatch, w.memberA, "/custom-images/"+projImage, map[string]any{"allowed_project_ids": []string{w.p1}}, hA), http.StatusBadRequest, "INVALID_ARGUMENT")

	// --- 修订：相同规范 409；新规范递增；项目自用镜像的修订待审批。
	expect(t, do(http.MethodPost, w.adminA, "/custom-images/"+tenantImage+"/revisions", map[string]any{"spec": spec}, hA), http.StatusConflict, "CONFLICT")
	spec2 := map[string]any{"version": 1, "apt": []string{"postgresql-client", "maven"}}
	r = do(http.MethodPost, w.adminA, "/custom-images/"+tenantImage+"/revisions", map[string]any{"spec": spec2}, hA)
	expect(t, r, http.StatusCreated, "")
	if r.body["revision"] != float64(2) || r.str("approval_status") != "not_required" || r.str("dockerfile") == "" {
		t.Fatalf("revision 2: %v", r.body)
	}
	expect(t, do(http.MethodPost, w.memberA, "/custom-images/"+tenantImage+"/revisions", map[string]any{"spec": spec2}, hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, do(http.MethodPost, w.memberB, "/custom-images/"+tenantImage+"/revisions", map[string]any{"spec": spec2}, hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, do(http.MethodPost, w.adminA, "/custom-images/"+tenantImage+"/revisions", map[string]any{"spec": map[string]any{"version": 2}}, hA), http.StatusBadRequest, "IMAGE_SPEC_INVALID")
	r = do(http.MethodGet, w.adminA, "/custom-images/"+tenantImage+"/revisions", nil, hA)
	expect(t, r, http.StatusOK, "")
	if items := r.body["items"].([]any); len(items) != 2 || items[0].(map[string]any)["revision"] != float64(2) {
		t.Fatalf("revisions: %v", r.body)
	}
	expect(t, do(http.MethodGet, w.memberB, "/custom-images/"+tenantImage+"/revisions", nil, hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, do(http.MethodGet, w.adminA, "/custom-images/"+tenantImage+"/revisions/9", nil, hA), http.StatusNotFound, "NOT_FOUND")
	r = do(http.MethodPost, w.memberA, "/custom-images/"+projImage+"/revisions", map[string]any{"spec": spec2}, hA)
	expect(t, r, http.StatusCreated, "")
	if r.str("approval_status") != "pending" {
		t.Fatalf("project revision 2: %v", r.body)
	}
	expect(t, do(http.MethodGet, w.memberA, "/custom-images/"+projImage+"/revisions/2", nil, hA), http.StatusOK, "")

	// --- 审批：只有租户管理员；只有待审批的修订；驳回必须填写原因。
	approve := func(token, image, rev string, h opt) response {
		return do(http.MethodPost, token, "/custom-images/"+image+"/revisions/"+rev+":approve", nil, h)
	}
	reject := func(token, image, rev, reason string, h opt) response {
		return do(http.MethodPost, token, "/custom-images/"+image+"/revisions/"+rev+":reject", map[string]any{"reason": reason}, h)
	}
	expect(t, approve(w.memberA, projImage, "1", hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, approve(w.memberB, projImage, "1", hB), http.StatusNotFound, "NOT_FOUND")
	r = approve(w.adminA, projImage, "1", hA)
	expect(t, r, http.StatusOK, "")
	if r.str("approval_status") != "approved" || r.str("reviewed_by") == "" {
		t.Fatalf("approve: %v", r.body)
	}
	expect(t, approve(w.adminA, projImage, "1", hA), http.StatusConflict, "INVALID_STATE")
	expect(t, approve(w.adminA, tenantImage, "1", hA), http.StatusConflict, "INVALID_STATE")
	expect(t, reject(w.adminA, projImage, "2", "", hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, reject(w.memberA, projImage, "2", "no", hA), http.StatusForbidden, "PERMISSION_DENIED")
	r = reject(w.adminA, projImage, "2", "maven is not allowed", hA)
	expect(t, r, http.StatusOK, "")
	if r.str("approval_status") != "rejected" || r.str("reject_reason") != "maven is not allowed" {
		t.Fatalf("reject: %v", r.body)
	}
	if auditCount(t, "approveCustomImageRevision", projImage, "success") != 1 || auditCount(t, "rejectCustomImageRevision", projImage, "success") != 1 ||
		auditCount(t, "createCustomImage", tenantImage, "success") != 1 {
		t.Fatal("missing custom image audit records")
	}

	// --- 构建：部署没有开启时 503；权限在开关之前判定。
	expect(t, do(http.MethodPost, w.adminA, "/custom-images/"+tenantImage+":build", nil, hA), http.StatusServiceUnavailable, "BUILD_SERVICE_UNAVAILABLE")
	expect(t, do(http.MethodPost, w.memberA, "/custom-images/"+projImage+":build", nil, hA), http.StatusServiceUnavailable, "BUILD_SERVICE_UNAVAILABLE")
	expect(t, do(http.MethodPost, w.memberB, "/custom-images/"+tenantImage+":build", nil, hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, do(http.MethodPost, w.auditorA, "/custom-images/"+tenantImage+":build", nil, hA), http.StatusNotFound, "NOT_FOUND")

	// 开启构建服务：排队一次构建（执行在 CI3）。
	// 构建服务需要平台仓库（CI3）：只开启构建、没有仓库时仍为 503。
	cb := newClient(t, func(cfg *config.Server) {
		cfg.ImageBuild.Enabled = true
		cfg.Registry = newRegistryEnv(t, "registry.test", "").cfg
	})
	runtimeID := useDefaultRuntime(t, cb, w.super, fakeDigestImage())
	build := func(token, image string, body any, h opt) response {
		return cb.do(http.MethodPost, "/custom-images/"+image+":build", body, bearer(token), h)
	}
	r = build(w.adminA, tenantImage, nil, hA)
	expect(t, r, http.StatusAccepted, "")
	tenantBuild := r.str("id")
	if r.str("status") != "queued" || r.body["revision"] != float64(2) || r.str("runtime_version_id") != runtimeID ||
		r.str("platform") != "linux/amd64" || r.str("trigger") != "manual" || r.str("scan_status") != "pending" {
		t.Fatalf("build: %v", r.body)
	}
	expect(t, build(w.adminA, tenantImage, nil, hA), http.StatusConflict, "CONFLICT")
	expect(t, build(w.adminA, tenantImage, map[string]any{"revision": 1}, hA), http.StatusAccepted, "")
	expect(t, build(w.adminA, tenantImage, map[string]any{"runtime_version_id": "no-such-runtime"}, hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, build(w.adminA, tenantImage, map[string]any{"revision": 7}, hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, build(w.memberA, projImage, map[string]any{"revision": 2}, hA), http.StatusConflict, "INVALID_STATE")
	r = build(w.memberA, projImage, map[string]any{"revision": 1}, hA)
	expect(t, r, http.StatusAccepted, "")
	projBuild := r.str("id")
	expect(t, build(w.memberB, tenantImage, nil, hB), http.StatusNotFound, "NOT_FOUND")

	// 构建记录：只有能管理该镜像的角色可见。
	r = do(http.MethodGet, w.adminA, "/custom-images/"+tenantImage+"/builds?page_size=1", nil, hA)
	expect(t, r, http.StatusOK, "")
	if len(r.body["items"].([]any)) != 1 || r.str("next_page_token") == "" {
		t.Fatalf("builds page 1: %v", r.body)
	}
	r = do(http.MethodGet, w.adminA, "/custom-images/"+tenantImage+"/builds?page_size=1&page_token="+r.str("next_page_token"), nil, hA)
	expect(t, r, http.StatusOK, "")
	if len(r.body["items"].([]any)) != 1 || r.body["next_page_token"] != nil {
		t.Fatalf("builds page 2: %v", r.body)
	}
	r = do(http.MethodGet, w.memberA, "/custom-images/"+projImage+"/builds", nil, hA)
	expect(t, r, http.StatusOK, "")
	if len(r.body["items"].([]any)) != 1 {
		t.Fatalf("project builds: %v", r.body)
	}
	expect(t, do(http.MethodGet, w.memberB, "/custom-images/"+projImage+"/builds", nil, hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, do(http.MethodGet, w.adminA, "/custom-image-builds/"+projBuild, nil, hA), http.StatusOK, "")
	expect(t, do(http.MethodGet, w.memberA, "/custom-image-builds/"+projBuild, nil, hA), http.StatusOK, "")
	expect(t, do(http.MethodGet, w.memberA, "/custom-image-builds/"+tenantBuild, nil, hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, do(http.MethodGet, w.memberB, "/custom-image-builds/"+tenantBuild, nil, hB), http.StatusNotFound, "NOT_FOUND")
	// 项目管理员可以只读查看对其项目可用的租户公用镜像，但不能看它的构建。
	expect(t, do(http.MethodPatch, w.adminA, "/custom-images/"+tenantImage, map[string]any{"allowed_project_ids": []string{}}, hA), http.StatusOK, "")
	expect(t, do(http.MethodGet, w.memberA, "/custom-images/"+tenantImage+"/revisions", nil, hA), http.StatusOK, "")
	expect(t, do(http.MethodGet, w.memberA, "/custom-images/"+tenantImage+"/builds", nil, hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, do(http.MethodGet, w.memberA, "/custom-image-builds/"+tenantBuild, nil, hA), http.StatusForbidden, "PERMISSION_DENIED")

	// --- 删除：仍被实例使用时 409 IMAGE_IN_USE；权限同创建。
	ctx := context.Background()
	instanceID := ids.New(ids.Instance)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, instance_class, cpu_millis, memory_bytes, disk_bytes,
			    runtime_version_id, image, sandbox_level, custom_image_id, state, desired_state, actual_state)
			SELECT $1, $2, $3, $4, $1, 'standard-2c4g', 2000, 4294967296, 21474836480, id, image_ref, 'standard', $5,
			    'stopped', 'stopped', 'stopped'
			FROM runtime_versions WHERE is_default LIMIT 1`, instanceID, w.tenantA, w.p2, mustUserID(t, c, w.memberA), projImage)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, do(http.MethodDelete, w.memberB, "/custom-images/"+projImage, nil, hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, do(http.MethodDelete, w.memberA, "/custom-images/"+tenantImage, nil, hA), http.StatusForbidden, "PERMISSION_DENIED")
	r = do(http.MethodDelete, w.memberA, "/custom-images/"+projImage, nil, hA)
	expect(t, r, http.StatusConflict, "IMAGE_IN_USE")
	if r.body["error"].(map[string]any)["details"].(map[string]any)["instances"] != float64(1) {
		t.Fatalf("in use: %v", r.body)
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM agent_instances WHERE id = $1`, instanceID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, do(http.MethodDelete, w.memberA, "/custom-images/"+projImage, nil, hA), http.StatusNoContent, "")
	expect(t, do(http.MethodGet, w.memberA, "/custom-images/"+projImage, nil, hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, do(http.MethodGet, w.adminA, "/custom-image-builds/"+projBuild, nil, hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, do(http.MethodDelete, w.adminA, "/custom-images/"+tenantImage, nil, hA), http.StatusNoContent, "")
	if auditCount(t, "deleteCustomImage", tenantImage, "success") != 1 || auditCount(t, "buildCustomImage", tenantImage, "success") != 2 {
		t.Fatal("missing delete / build audit records")
	}
}

// 租户配额 custom_images：达到上限后新建返回 QUOTA_EXCEEDED。
func TestCustomImageQuota(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	expect(t, c.do(http.MethodPut, "/tenants/"+w.tenantA+"/plan", map[string]any{"plan_id": "pln_default", "quota_overrides": map[string]any{"custom_images": 1}}, bearer(w.super)), http.StatusOK, "")
	body := func(key string) map[string]any {
		return map[string]any{"key": key, "name": key, "spec": map[string]any{"version": 1}}
	}
	expect(t, c.do(http.MethodPost, "/custom-images", body("one"), bearer(w.adminA), tenantHeader(w.slugA)), http.StatusCreated, "")
	r := c.do(http.MethodPost, "/custom-images", body("two"), bearer(w.adminA), tenantHeader(w.slugA))
	expect(t, r, http.StatusUnprocessableEntity, "QUOTA_EXCEEDED")
	if d := r.body["error"].(map[string]any)["details"].(map[string]any); d["quota"] != "custom_images" || d["limit"] != float64(1) {
		t.Fatalf("quota details: %v", r.body)
	}
	// 默认套餐给出镜像配额（第 45 项）。
	r = c.do(http.MethodGet, "/tenants/"+w.tenantB, nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if q := r.body["quotas"].(map[string]any); q["custom_images"] != float64(10) || q["image_storage_gib"] != float64(20) || q["image_build_minutes"] != float64(600) {
		t.Fatalf("default plan image quotas: %v", q)
	}
}

// 已保存的租户镜像策略与平台构建设置中出现较新版本增加的键（滚动升级窗口或回退，AGENTS.md §3.8）：本版本忽略未知键，
// 已知字段照常生效，读取接口与依赖策略的写操作都不失败。
func TestCustomImageStoredSettingsForwardCompatible(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	hA := tenantHeader(w.slugA)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql, args...)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	// platform_settings 是全局单行，测试结束后恢复，避免影响其他用例。
	var original []byte
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		ps, err := q.GetPlatformSettings(ctx)
		original = ps.ImageBuild
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { exec(`UPDATE platform_settings SET image_build = $1 WHERE id = 'default'`, original) })
	exec(`UPDATE tenants SET image_policy = '{"require_project_approval": false, "scan_block_severity": "HIGH", "future_policy_key": {"x": 1}}' WHERE id = $1`, w.tenantA)
	exec(`UPDATE platform_settings SET image_build = '{"max_concurrent_per_tenant": 2, "future_setting": {"gpu": true}}' WHERE id = 'default'`)

	r := c.do(http.MethodGet, "/tenants/"+w.slugA+"/image-policy", nil, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if r.body["require_project_approval"] != false || r.str("scan_block_severity") != "HIGH" || r.body["future_policy_key"] != nil {
		t.Fatalf("stored policy with unknown key: %v", r.body)
	}
	r = c.do(http.MethodGet, "/platform/image-build-settings", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.body["max_concurrent_per_tenant"] != float64(2) || r.body["cpu_cores"] != float64(2) || r.body["future_setting"] != nil {
		t.Fatalf("stored build settings with unknown key: %v", r.body)
	}
	// 新建修订读取租户策略：已知字段 require_project_approval=false 生效，项目自用镜像不需要审批。
	spec := map[string]any{"version": 1, "apt": []string{"git"}}
	r = c.do(http.MethodPost, "/custom-images", map[string]any{"key": "fwd-compat", "name": "Fwd", "project_id": w.p2, "spec": spec}, bearer(w.memberA), hA)
	expect(t, r, http.StatusCreated, "")
	if r.body["pending_revisions"] != float64(0) {
		t.Fatalf("project image under stored policy: %v", r.body)
	}
	// 写入仍以本版本认识的字段整体替换，校验不变。
	r = c.do(http.MethodPut, "/tenants/"+w.slugA+"/image-policy", map[string]any{
		"require_project_approval": true, "scan_block_severity": "CRITICAL", "scan_block_unfixed": false, "allow_scan_waiver": true,
	}, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/image-policy", map[string]any{
		"require_project_approval": true, "scan_block_severity": "SEVERE", "scan_block_unfixed": false, "allow_scan_waiver": true,
	}, bearer(w.adminA)), http.StatusBadRequest, "INVALID_ARGUMENT")
}
