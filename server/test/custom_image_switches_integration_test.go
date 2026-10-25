//go:build integration

// 自定义镜像的管理开关（产品负责人 2026-10-24，待确认第 41、42、50、52、57、64、65、76、77、78 项；第 88 项见
// target_k8s_credential_integration_test.go）：每个开关的默认值（已确认的行为）与替代做法、平台下限、权限与跨租户、审计，以及
// 已保存 JSON 的宽松读取。构建产物用 SQL 写入成功的构建记录模拟，节点为模拟节点（与 custom_image_instance_integration_test.go
// 相同）；在线验证使用 CI4 的构建机替身。
package test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// preserveImageBuildSettings 在测试结束时恢复平台镜像构建设置（平台设置是全局的，同一数据库中的其他测试不能受影响）。
func preserveImageBuildSettings(t *testing.T) {
	t.Helper()
	var raw []byte
	require.NoError(t, platformRow(`SELECT image_build FROM platform_settings WHERE id = 'default'`).Scan(&raw))
	t.Cleanup(func() {
		require.NoError(t, db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `UPDATE platform_settings SET image_build = $1 WHERE id = 'default'`, raw)
			return err
		}))
	})
}

// imageSettingsClient 修改平台镜像构建设置：在当前设置上覆盖给出的字段。
func setImageBuildSwitches(t *testing.T, c *client, super string, fields map[string]any) response {
	t.Helper()
	cur := c.do(http.MethodGet, "/platform/image-build-settings", nil, bearer(super))
	expect(t, cur, http.StatusOK, "")
	for k, v := range fields {
		cur.body[k] = v
	}
	return c.do(http.MethodPut, "/platform/image-build-settings", cur.body, bearer(super))
}

// imagePolicyBody 是只含扫描策略（旧客户端）的租户镜像策略请求体，再覆盖给出的开关。
func imagePolicyBody(fields map[string]any) map[string]any {
	b := map[string]any{"require_project_approval": true, "scan_block_severity": "CRITICAL", "scan_block_unfixed": false, "allow_scan_waiver": true}
	for k, v := range fields {
		b[k] = v
	}
	return b
}

func TestImageSwitchesPolicyAndSettings(t *testing.T) {
	preserveImageBuildSettings(t)
	c := newClient(t, nil)
	w := setupWorld(t, c)
	hA := tenantHeader(w.slugA)
	policyPath := "/tenants/" + w.slugA + "/image-policy"

	// ---- 默认值：已确认的行为；项目管理员可读，成员不可读，其他租户 404。
	r := c.do(http.MethodGet, policyPath, nil, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	require.Equal(t, true, r.body["build_before_approval"])
	require.Equal(t, "files_env_run", r.str("secret_scan_scope"))
	require.Equal(t, "first_build_per_revision", r.str("verification_mode"))
	require.Equal(t, false, r.body["require_tenant_image_verification"])
	require.Equal(t, "fallback", r.str("blocked_runtime_action"))
	require.Equal(t, float64(24), r.body["blocked_runtime_grace_hours"])
	require.Equal(t, "error", r.str("upgrade_when_image_not_ready"))
	require.Equal(t, "on_next_start", r.str("revision_rollout"))
	require.Equal(t, map[string]any{"verification_mode": "first_build_per_revision", "blocked_runtime_action": "fallback", "blocked_runtime_grace_hours": float64(24)}, r.body["effective_switches"])
	require.Equal(t, map[string]any{"verification_min_mode": "first_build_per_revision", "allow_blocked_runtime_stay": false, "blocked_runtime_max_grace_hours": float64(24)}, r.body["switch_floor"])
	expect(t, c.do(http.MethodGet, policyPath, nil, bearer(w.memberA)), http.StatusOK, "") // memberA 是 p2 的项目管理员
	expect(t, c.do(http.MethodGet, policyPath, nil, bearer(w.auditorA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, policyPath, nil, bearer(w.memberB)), http.StatusNotFound, "NOT_FOUND")

	// ---- 修改不受平台限制的开关；旧客户端省略开关时保持当前值。
	alt := map[string]any{
		"build_before_approval": false, "secret_scan_scope": "files_only", "require_tenant_image_verification": true,
		"upgrade_when_image_not_ready": "wait", "revision_rollout": "when_idle", "verification_mode": "every_build", "blocked_runtime_grace_hours": 6,
	}
	r = c.do(http.MethodPut, policyPath, imagePolicyBody(alt), bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	for k, v := range alt {
		if n, ok := v.(int); ok {
			require.Equal(t, float64(n), r.body[k], k)
		} else {
			require.Equal(t, v, r.body[k], k)
		}
	}
	require.Equal(t, "every_build", r.body["effective_switches"].(map[string]any)["verification_mode"])
	r = c.do(http.MethodPut, policyPath, imagePolicyBody(map[string]any{"scan_block_severity": "HIGH"}), bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	require.Equal(t, false, r.body["build_before_approval"], "omitted switches keep their value")
	require.Equal(t, "files_only", r.str("secret_scan_scope"))
	require.Equal(t, "HIGH", r.str("scan_block_severity"))
	require.Equal(t, 1, f2count(t, `SELECT count(*) FROM audit_logs WHERE action = 'setTenantImagePolicy' AND resource_id = $1
	    AND params_digest->>'secret_scan_scope' = 'files_only' AND params_digest->'previous'->>'secret_scan_scope' = 'files_env_run'`, w.tenantA))

	// ---- 平台下限：never、stay、超过上限的等待时长被拒绝（details.field / floor）；无效取值 INVALID_ARGUMENT。
	for _, tc := range []struct {
		field string
		value any
	}{
		{"verification_mode", "never"}, {"blocked_runtime_action", "stay"}, {"blocked_runtime_grace_hours", 48},
	} {
		r = c.do(http.MethodPut, policyPath, imagePolicyBody(map[string]any{tc.field: tc.value}), bearer(w.adminA))
		expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
		require.Equal(t, tc.field, errDetails(r.body)["field"], tc.field)
	}
	expect(t, c.do(http.MethodPut, policyPath, imagePolicyBody(map[string]any{"blocked_runtime_grace_hours": 0}), bearer(w.adminA)), http.StatusBadRequest, "INVALID_ARGUMENT")
	// 权限：项目管理员与成员 403，其他租户 404。
	expect(t, c.do(http.MethodPut, policyPath, imagePolicyBody(nil), bearer(w.memberA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, policyPath, imagePolicyBody(nil), bearer(w.memberB)), http.StatusNotFound, "NOT_FOUND")

	// 平台放宽后允许；之后再收紧时，已保存的宽松值在执行时按下限处理（effective_switches）。
	expect(t, setImageBuildSwitches(t, c, w.super, map[string]any{
		"verification_min_mode": "never", "allow_blocked_runtime_stay": true, "blocked_runtime_max_grace_hours": 168,
	}), http.StatusOK, "")
	r = c.do(http.MethodPut, policyPath, imagePolicyBody(map[string]any{"verification_mode": "never", "blocked_runtime_action": "stay", "blocked_runtime_grace_hours": 48}), bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	require.Equal(t, map[string]any{"verification_mode": "never", "blocked_runtime_action": "stay", "blocked_runtime_grace_hours": float64(48)}, r.body["effective_switches"])
	expect(t, setImageBuildSwitches(t, c, w.super, map[string]any{
		"verification_min_mode": "first_build_per_revision", "allow_blocked_runtime_stay": false, "blocked_runtime_max_grace_hours": 24,
	}), http.StatusOK, "")
	r = c.do(http.MethodGet, policyPath, nil, bearer(w.adminA))
	require.Equal(t, "never", r.str("verification_mode"), "the saved tenant value is kept")
	require.Equal(t, map[string]any{"verification_mode": "first_build_per_revision", "blocked_runtime_action": "fallback", "blocked_runtime_grace_hours": float64(24)}, r.body["effective_switches"])

	// ---- 已保存 JSON 的宽松读取：未知键忽略，已知开关的未知取值取默认值（较新版本写入、回退后仍能读取）。
	f2exec(t, `UPDATE tenants SET image_policy = image_policy || '{"verification_mode":"sampled","future_switch":{"x":1},"revision_rollout":"canary"}'::jsonb WHERE id = $1`, w.tenantA)
	f2exec(t, `UPDATE platform_settings SET image_build = image_build || '{"super_admin_tenant_image_access":"deny_all","future":1,"node_image_gc":{"max_cache_gib":30}}'::jsonb WHERE id = 'default'`)
	r = c.do(http.MethodGet, policyPath, nil, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	require.Equal(t, "first_build_per_revision", r.str("verification_mode"))
	require.Equal(t, "on_next_start", r.str("revision_rollout"))
	require.Equal(t, "files_only", r.str("secret_scan_scope"))
	s := c.do(http.MethodGet, "/platform/image-build-settings", nil, bearer(w.super))
	expect(t, s, http.StatusOK, "")
	require.Equal(t, "full", s.str("super_admin_tenant_image_access"))
	require.Equal(t, map[string]any{"min_idle_minutes": float64(60), "max_idle_hours": float64(168), "max_cache_gib": float64(30), "rootfs_unreferenced_hours": float64(24)}, s.body["node_image_gc"])

	// ---- 平台设置：省略开关保持当前值；无效的回收阈值拒绝；租户管理员 403；修改写审计。
	expect(t, setImageBuildSwitches(t, c, w.super, map[string]any{"audit_registry_tokens": true, "notify_existing_k8s_warnings": true}), http.StatusOK, "")
	legacy := map[string]any{}
	for k, v := range s.body {
		switch k {
		case "verification_min_mode", "allow_blocked_runtime_stay", "blocked_runtime_max_grace_hours", "super_admin_tenant_image_access",
			"audit_registry_tokens", "notify_existing_k8s_warnings", "node_image_gc":
		default:
			legacy[k] = v
		}
	}
	s = c.do(http.MethodPut, "/platform/image-build-settings", legacy, bearer(w.super))
	expect(t, s, http.StatusOK, "")
	require.Equal(t, true, s.body["audit_registry_tokens"], "omitted switches keep their value")
	require.Equal(t, true, s.body["notify_existing_k8s_warnings"])
	r = setImageBuildSwitches(t, c, w.super, map[string]any{"node_image_gc": map[string]any{"min_idle_minutes": 0, "max_idle_hours": 1, "max_cache_gib": 1, "rootfs_unreferenced_hours": 1}})
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPut, "/platform/image-build-settings", legacy, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	require.GreaterOrEqual(t, f2count(t, `SELECT count(*) FROM audit_logs WHERE action = 'updateImageBuildSettings'
	    AND params_digest->'settings'->>'audit_registry_tokens' = 'true'`), 1)

	// ---- 第 64 项：超级管理员在租户视图中只读。默认 full 与租户管理员相同。
	spec := map[string]any{"version": 1, "apt": []string{"jq"}}
	r = c.do(http.MethodPost, "/custom-images", map[string]any{"key": "super-full", "name": "S", "spec": spec}, bearer(w.super), hA)
	expect(t, r, http.StatusCreated, "")
	image := r.str("id")
	expect(t, setImageBuildSwitches(t, c, w.super, map[string]any{"super_admin_tenant_image_access": "read_only"}), http.StatusOK, "")
	for _, call := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, "/custom-images", map[string]any{"key": "super-ro", "name": "S", "spec": spec}},
		{http.MethodPatch, "/custom-images/" + image, map[string]any{"name": "renamed"}},
		{http.MethodPost, "/custom-images/" + image + "/revisions", map[string]any{"spec": map[string]any{"version": 1, "apt": []string{"git"}}}},
		{http.MethodPost, "/custom-images/" + image + ":deprecate", nil},
		{http.MethodDelete, "/custom-images/" + image, nil},
	} {
		r = c.do(call.method, call.path, call.body, bearer(w.super), hA)
		expect(t, r, http.StatusForbidden, "PERMISSION_DENIED")
		require.Equal(t, "super_admin_read_only", errDetails(r.body)["reason"], call.path)
	}
	r = c.do(http.MethodPut, policyPath, imagePolicyBody(nil), bearer(w.super))
	expect(t, r, http.StatusForbidden, "PERMISSION_DENIED")
	require.Equal(t, "super_admin_read_only", errDetails(r.body)["reason"])
	// 读取不受影响；租户管理员不受影响；其他租户仍是 404 / 本租户管理员范围。
	expect(t, c.do(http.MethodGet, "/custom-images/"+image, nil, bearer(w.super), hA), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, policyPath, nil, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/custom-images/"+image, map[string]any{"name": "by admin"}, bearer(w.adminA), hA), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/custom-images/"+image, map[string]any{"name": "x"}, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	// 恢复 full：超级管理员又能写。
	expect(t, setImageBuildSwitches(t, c, w.super, map[string]any{"super_admin_tenant_image_access": "full"}), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/custom-images/"+image, map[string]any{"name": "by super"}, bearer(w.super), hA), http.StatusOK, "")
}

func f2exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	require.NoError(t, db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), sql, args...)
		return err
	}))
}

func f2count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, platformRow(sql, args...).Scan(&n))
	return n
}

// TestImageSwitchesSpecAndApproval：疑似密钥检测范围（第 52 项）与待审批修订能否先构建（第 50 项）。
func TestImageSwitchesSpecAndApproval(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) {
		cfg.ImageBuild.Enabled = true
		cfg.Registry = newRegistryEnv(t, "registry.test", "").cfg
	})
	w := setupWorld(t, c)
	hA := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	policyPath := "/tenants/" + w.slugA + "/image-policy"
	// 本测试排队的构建没有构建机执行（基础镜像是假的）：结束时取消，不占用之后测试的构建机。
	t.Cleanup(func() {
		f2exec(t, `UPDATE custom_image_builds SET status = 'cancelled', finished_at = now() WHERE tenant_id = $1 AND status = 'queued'`, w.tenantA)
	})

	// ---- 第 52 项：默认检测环境变量值与构建命令；files_only 时只检测文件内容。
	secretSpec := map[string]any{
		"version": 1, "env": map[string]any{"MIRROR_URL": "https://user:pass@mirror.example.com/simple"},
		"run": []string{"curl -fsSL https://deploy:hunter2@example.com/tool.tgz -o /opt/tool.tgz"},
	}
	r := c.do(http.MethodPost, "/custom-images", map[string]any{"key": "mirror", "name": "Mirror", "spec": secretSpec}, bearer(w.adminA), hA)
	expect(t, r, http.StatusBadRequest, "IMAGE_SPEC_INVALID")
	require.Len(t, errDetails(r.body)["violations"], 2)
	r = c.do(http.MethodPost, "/custom-images:render", map[string]any{"spec": secretSpec}, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	require.Equal(t, false, r.body["valid"])
	expect(t, c.do(http.MethodPut, policyPath, imagePolicyBody(map[string]any{"secret_scan_scope": "files_only"}), bearer(w.adminA)), http.StatusOK, "")
	r = c.do(http.MethodPost, "/custom-images:render", map[string]any{"spec": secretSpec}, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	require.Equal(t, true, r.body["valid"])
	r = c.do(http.MethodPost, "/custom-images", map[string]any{"key": "mirror", "name": "Mirror", "spec": secretSpec}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	mirror := r.str("id")
	// 文件内容在两种范围下都检测；修订同样按租户策略校验。
	fileSecret := map[string]any{"version": 1, "files": []any{map[string]any{"path": "/etc/npmrc", "content": "//registry.npmjs.org/:_authToken=abc"}}}
	expect(t, c.do(http.MethodPost, "/custom-images/"+mirror+"/revisions", map[string]any{"spec": fileSecret}, bearer(w.adminA), hA), http.StatusBadRequest, "IMAGE_SPEC_INVALID")
	secretSpec["apt"] = []string{"jq"}
	expect(t, c.do(http.MethodPost, "/custom-images/"+mirror+"/revisions", map[string]any{"spec": secretSpec}, bearer(w.adminA), hA), http.StatusCreated, "")
	// 其他租户的策略不受影响（租户 B 仍按默认范围检测）。
	expect(t, c.do(http.MethodPost, "/custom-images:render", map[string]any{"spec": secretSpec}, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusOK, "")
	require.Equal(t, false, c.do(http.MethodPost, "/custom-images:render", map[string]any{"spec": secretSpec}, bearer(w.memberB), tenantHeader(w.slugB)).body["valid"])
	expect(t, c.do(http.MethodPut, policyPath, imagePolicyBody(map[string]any{"secret_scan_scope": "files_env_run"}), bearer(w.adminA)), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/custom-images/"+mirror+"/revisions", map[string]any{"spec": map[string]any{
		"version": 1, "env": map[string]any{"MIRROR_URL": "https://user:pass@mirror.example.com/simple"}, "apt": []string{"git"},
	}}, bearer(w.adminA), hA), http.StatusBadRequest, "IMAGE_SPEC_INVALID")

	// ---- 第 50 项：项目管理员提交的修订待审批；默认审批前可以构建。
	r = c.do(http.MethodPost, "/custom-images", map[string]any{"key": "proj", "name": "Proj", "project_id": w.p2, "spec": map[string]any{"version": 1, "apt": []string{"git"}}}, bearer(w.memberA), hA)
	expect(t, r, http.StatusCreated, "")
	proj := r.str("id")
	r = c.do(http.MethodPost, "/custom-images/"+proj+":build", map[string]any{"revision": 1}, bearer(w.memberA), hA)
	expect(t, r, http.StatusAccepted, "")
	expect(t, c.do(http.MethodPost, "/custom-image-builds/"+r.str("id")+":cancel", nil, bearer(w.memberA), hA), http.StatusAccepted, "")
	// 关闭"审批前可构建"：待审批修订不能构建；批准后可以。
	expect(t, c.do(http.MethodPut, policyPath, imagePolicyBody(map[string]any{"build_before_approval": false}), bearer(w.adminA)), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/custom-images/"+proj+"/revisions", map[string]any{"spec": map[string]any{"version": 1, "apt": []string{"git", "jq"}}}, bearer(w.memberA), hA), http.StatusCreated, "")
	r = c.do(http.MethodPost, "/custom-images/"+proj+":build", map[string]any{"revision": 2}, bearer(w.memberA), hA)
	expect(t, r, http.StatusConflict, "IMAGE_APPROVAL_REQUIRED")
	require.Equal(t, "build_before_approval_disabled", errDetails(r.body)["reason"])
	expect(t, c.do(http.MethodPost, "/custom-images/"+proj+":build", map[string]any{"revision": 2}, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/custom-images/"+proj+"/revisions/2:approve", nil, bearer(w.adminA), hA), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/custom-images/"+proj+":build", map[string]any{"revision": 2}, bearer(w.memberA), hA), http.StatusAccepted, "")
	// 租户管理员自己创建的修订直接批准，不受影响。
	expect(t, c.do(http.MethodPost, "/custom-images/"+mirror+":build", nil, bearer(w.adminA), hA), http.StatusAccepted, "")
}

// TestImageSwitchesVerification：在线验证频率（第 42 项）与租户公用镜像必须验证（第 65 项），使用 CI4 的构建机替身。
func TestImageSwitchesVerification(t *testing.T) {
	preserveImageBuildSettings(t)
	reg := startTokenRegistry(t)
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.ImageBuild.Enabled = true
		cfg.ImageBuild.RequireSandboxedBuilders = true
		cfg.ImageBuild.TrivyDBRepository, cfg.ImageBuild.TrivyJavaDBRepository = "", ""
		cfg.Registry = config.Registry{
			Enabled: true, Host: reg.host, URL: "http://" + reg.host, Namespace: "opengent", Service: "opengent-registry", Issuer: "opengent",
			TokenKeyFile: reg.keyFile, TokenCertFile: reg.certFile, PullTokenTTL: 10 * time.Minute, RobotTokenTTL: 5 * time.Minute,
			RobotTTL: 60 * 24 * time.Hour, RobotRotateBefore: 30 * 24 * time.Hour,
		}
	})
	c, w := lp.c, lp.w
	hA, ph := tenantHeader(w.slugA), tenantHeader("platform-pool")
	// 构建队列是平台级的：同一数据库中之前的测试留下、没有构建机能执行的排队构建先取消，避免本测试的构建排在它们之后。
	f2exec(t, `UPDATE custom_image_builds SET status = 'cancelled', finished_at = now() WHERE status = 'queued'`)
	pushTestRuntime(t, reg, c, w.super)
	builder := c.do(http.MethodPost, "/targets", map[string]any{"name": "builder-sw-" + w.slugA, "type": "docker"}, bearer(w.super), ph).str("id")
	expect(t, c.do(http.MethodPatch, "/targets/"+builder, map[string]any{"role": "builder"}, bearer(w.super), ph), http.StatusOK, "")
	runBuilderNode(t, lp.nodePlatform, c.do(http.MethodPost, "/targets/"+builder+"/registration-tokens", nil, bearer(w.super), ph).str("token"), &fakeBuildKit{}, &fakeScanner{})
	policyPath := "/tenants/" + w.slugA + "/image-policy"
	waitBuild := func(id string) response {
		t.Helper()
		var last response
		deadline := time.Now().Add(60 * time.Second)
		for time.Now().Before(deadline) {
			last = c.do(http.MethodGet, "/custom-image-builds/"+id, nil, bearer(w.adminA), hA)
			switch last.str("status") {
			case domain.BuildSucceeded, domain.BuildRejected, domain.BuildFailed, domain.BuildVerifying:
				return last
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatalf("build %s did not finish: %v", id, last.body)
		return last
	}
	build := func(token, image string) response {
		t.Helper()
		r := c.do(http.MethodPost, "/custom-images/"+image+":build", nil, bearer(token), hA)
		expect(t, r, http.StatusAccepted, "")
		return waitBuild(r.str("id"))
	}

	// ---- 第 65 项：租户公用镜像没有验证项目。默认跳过在线验证；开启"必须验证"后构建被拒绝，修订不能发布。
	img := c.do(http.MethodPost, "/custom-images", map[string]any{"key": "tw", "name": "TW", "spec": map[string]any{"version": 1, "apt": []string{"jq"}}}, bearer(w.adminA), hA).str("id")
	r := build(w.adminA, img)
	require.Equal(t, domain.BuildSucceeded, r.str("status"))
	require.Equal(t, domain.VerificationSkipped, r.str("verification_status"))
	expect(t, c.do(http.MethodPut, policyPath, imagePolicyBody(map[string]any{"require_tenant_image_verification": true}), bearer(w.adminA)), http.StatusOK, "")
	img2 := c.do(http.MethodPost, "/custom-images", map[string]any{"key": "tw2", "name": "TW2", "spec": map[string]any{"version": 1, "apt": []string{"git"}}}, bearer(w.adminA), hA).str("id")
	r = build(w.adminA, img2)
	require.Equal(t, domain.BuildRejected, r.str("status"))
	require.Equal(t, domain.BuildErrVerificationNotConfigured, r.str("error_code"))
	r = c.do(http.MethodPost, "/custom-images/"+img2+":publish", map[string]any{"revision": 1}, bearer(w.adminA), hA)
	expect(t, r, http.StatusConflict, "IMAGE_NOT_READY")
	require.Equal(t, domain.BuildRejected, errDetails(r.body)["build_status"])
	// 已判定的构建不变（与扫描策略相同，只对之后判定的构建生效）：之前跳过验证的修订仍可发布。
	expect(t, c.do(http.MethodPost, "/custom-images/"+img+":publish", map[string]any{"revision": 1}, bearer(w.adminA), hA), http.StatusOK, "")

	// ---- 第 42 项：never（平台下限允许时）不做在线验证；项目自用镜像默认会验证。
	expect(t, c.do(http.MethodPut, policyPath, imagePolicyBody(map[string]any{"require_tenant_image_verification": false, "verification_mode": "never"}), bearer(w.adminA)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, setImageBuildSwitches(t, c, w.super, map[string]any{"verification_min_mode": "never"}), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, policyPath, imagePolicyBody(map[string]any{"require_tenant_image_verification": false, "verification_mode": "never"}), bearer(w.adminA)), http.StatusOK, "")
	proj := c.do(http.MethodPost, "/custom-images", map[string]any{"key": "pv", "name": "PV", "project_id": w.p2, "spec": map[string]any{"version": 1, "apt": []string{"git"}}}, bearer(w.memberA), hA).str("id")
	expect(t, c.do(http.MethodPost, "/custom-images/"+proj+"/revisions/1:approve", nil, bearer(w.adminA), hA), http.StatusOK, "")
	r = build(w.memberA, proj)
	require.Equal(t, domain.BuildSucceeded, r.str("status"), "never: no online verification")
	require.Equal(t, domain.VerificationSkipped, r.str("verification_status"))
	// 平台下限收紧后，已保存的 never 按下限执行：项目自用镜像的修订（尚未验证）需要验证。
	expect(t, setImageBuildSwitches(t, c, w.super, map[string]any{"verification_min_mode": "first_build_per_revision"}), http.StatusOK, "")
	r = build(w.memberA, proj)
	require.Equal(t, domain.BuildVerifying, r.str("status"), "first build of the revision under the tightened floor: %v", r.body)
	require.Equal(t, domain.VerificationRunning, r.str("verification_status"))

	// every_build：已验证过的修订也再验证。先把修订标为已验证（与首个构建验证通过相同），first_build_per_revision 不再验证。
	f2exec(t, `UPDATE custom_image_builds SET status = 'succeeded', verification_status = 'passed' WHERE id = $1`, r.str("id"))
	expect(t, c.do(http.MethodPut, policyPath, imagePolicyBody(map[string]any{"verification_mode": "first_build_per_revision"}), bearer(w.adminA)), http.StatusOK, "")
	r = build(w.memberA, proj)
	require.Equal(t, domain.BuildSucceeded, r.str("status"))
	require.Equal(t, domain.VerificationSkipped, r.str("verification_status"))
	expect(t, c.do(http.MethodPut, policyPath, imagePolicyBody(map[string]any{"verification_mode": "every_build"}), bearer(w.adminA)), http.StatusOK, "")
	r = build(w.memberA, proj)
	require.Equal(t, domain.BuildVerifying, r.str("status"), "every_build verifies a verified revision again")
}

// TestImageSwitchesInstances：显式选择标准镜像（第 77 项）、:upgrade 等待镜像构建（第 76 项）、修订发布的 when_idle（第 78 项）
// 与节点回收阈值的下发（第 78 项）。
func TestImageSwitchesInstances(t *testing.T) {
	preserveImageBuildSettings(t)
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.ImageBuild.Enabled = true
		// 构建服务需要平台仓库；仓库地址与模拟镜像（registry.test）不同，模拟节点拉取时不需要令牌。
		cfg.Registry = newRegistryEnv(t, "images.switches.test", "").cfg
		cfg.Lifecycle.IdleCheckInterval = time.Hour
	})
	c, w := lp.c, lp.w
	hA := tenantHeader(w.slugA)
	f := imageFixture{t: t, lp: lp, discarded: new([]string)}
	rtA := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	node, target, _ := lp.setupFakeNode(t)
	raiseQuota(t, lp)
	policyPath := "/tenants/" + w.slugA + "/image-policy"
	img := f.createImage("sw-img")
	f.seedBuild(img, 1, rtA)
	f.publish(img, 1)

	// ---- 第 77 项：项目默认镜像存在时，成员默认不能显式选择标准镜像；管理员可以；项目开启后成员可以。
	expect(t, c.do(http.MethodPatch, "/projects/"+w.p1, map[string]any{"default_custom_image_id": img}, bearer(w.adminA), hA), http.StatusOK, "")
	r := f.create(w.memberA, w.p1, map[string]any{"use_standard_image": true, "target_id": target})
	expect(t, r, http.StatusForbidden, "PERMISSION_DENIED")
	require.Equal(t, domain.StandardImageChoiceBlocked, errDetails(r.body)["reason"])
	expect(t, f.create(w.memberA, w.p1, map[string]any{"use_standard_image": true, "custom_image_id": img}), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.do(http.MethodGet, "/projects/"+w.p1+"/images", nil, bearer(w.memberA), hA)
	require.Equal(t, false, r.body["standard_image_choice"])
	require.Equal(t, false, r.body["can_choose_standard"])
	r = f.create(w.adminA, w.p1, map[string]any{"use_standard_image": true, "target_id": target})
	expect(t, r, http.StatusAccepted, "")
	require.Nil(t, instOf(r)["custom_image_id"])
	require.Equal(t, 1, f.count(`SELECT count(*) FROM audit_logs WHERE action = 'createInstance' AND resource_id = $1 AND params_digest->>'image_source' = 'member_standard'`, instOf(r)["id"]))
	f.discard(r)
	expect(t, c.do(http.MethodPatch, "/projects/"+w.p1, map[string]any{"standard_image_choice": true}, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodPatch, "/projects/"+w.p1, map[string]any{"standard_image_choice": true}, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	require.Equal(t, true, r.body["standard_image_choice"])
	require.Equal(t, 1, f.count(`SELECT count(*) FROM audit_logs WHERE action = 'updateProject' AND resource_id = $1 AND params_digest->>'standard_image_choice' = 'true'`, w.p1))
	r = c.do(http.MethodGet, "/projects/"+w.p1+"/images", nil, bearer(w.memberA), hA)
	require.Equal(t, true, r.body["can_choose_standard"])
	r = f.create(w.memberA, w.p1, map[string]any{"use_standard_image": true, "target_id": target})
	expect(t, r, http.StatusAccepted, "")
	require.Nil(t, instOf(r)["custom_image_id"])
	f.discard(r)
	// 不选择时仍是项目默认镜像；关闭"允许成员选择镜像"后成员也不能选择标准镜像。
	r = f.create(w.memberA, w.p1, map[string]any{"target_id": target})
	expect(t, r, http.StatusAccepted, "")
	require.Equal(t, img, instOf(r)["custom_image_id"])
	f.discard(r)
	expect(t, c.do(http.MethodPatch, "/projects/"+w.p1, map[string]any{"member_image_choice": false}, bearer(w.adminA), hA), http.StatusOK, "")
	expect(t, f.create(w.memberA, w.p1, map[string]any{"use_standard_image": true}), http.StatusForbidden, "PERMISSION_DENIED")
	// 跨租户：看不到项目时 404。
	expect(t, c.do(http.MethodPost, "/instances", map[string]any{"name": "x", "project_id": w.p1, "use_standard_image": true}, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	// 没有默认镜像时显式选择标准镜像总是允许（与不选择相同）。
	expect(t, c.do(http.MethodPatch, "/projects/"+w.p1, map[string]any{"default_custom_image_id": nil, "member_image_choice": true, "standard_image_choice": false}, bearer(w.adminA), hA), http.StatusOK, "")
	r = f.create(w.memberA, w.p1, map[string]any{"use_standard_image": true, "target_id": target})
	expect(t, r, http.StatusAccepted, "")
	f.discard(r)

	// ---- 第 76 项：:upgrade 时镜像在目标版本上没有构建。默认 IMAGE_NOT_READY；wait 时记为待生效并排队构建，不重启。
	r = f.create(w.memberA, w.p1, map[string]any{"custom_image_id": img, "target_id": target})
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	expect(t, c.do(http.MethodPatch, "/custom-images/"+img, map[string]any{"auto_rebuild": false}, bearer(w.adminA), hA), http.StatusOK, "")
	rtB := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	expect(t, c.do(http.MethodPost, "/instances/"+id+":upgrade", map[string]any{"runtime_version_id": rtB}, bearer(w.memberA), hA), http.StatusConflict, "IMAGE_NOT_READY")
	expect(t, c.do(http.MethodPut, policyPath, imagePolicyBody(map[string]any{"upgrade_when_image_not_ready": "wait"}), bearer(w.adminA)), http.StatusOK, "")
	r = c.do(http.MethodPost, "/instances/"+id+":upgrade", map[string]any{"runtime_version_id": rtB}, bearer(w.memberA), hA)
	expect(t, r, http.StatusOK, "")
	require.Equal(t, true, r.body["waiting_image"])
	require.Nil(t, r.body["operation"], "a waiting upgrade does not restart the instance")
	require.Equal(t, rtB, instOf(r)["pending_runtime_version_id"])
	require.Equal(t, "running", lp.instance(w.memberA, id).str("state"))
	// 镜像关闭了自动重建，这个构建只能来自 :upgrade 的等待（状态不断言：同一数据库中其他测试的构建机可能已接手）。
	require.Equal(t, 1, f.count(`SELECT count(*) FROM custom_image_builds WHERE custom_image_id = $1 AND runtime_version_id = $2
	    AND trigger = 'runtime_published'`, img, rtB))
	require.Equal(t, 1, f.count(`SELECT count(*) FROM audit_logs WHERE action = 'upgradeInstance' AND resource_id = $1 AND params_digest->>'waiting_image' = 'true'`, id))
	expect(t, c.do(http.MethodPost, "/instances/"+id+":upgrade", map[string]any{"runtime_version_id": rtB}, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	// 构建就绪后，下次启动时生效。
	f.exec(`UPDATE custom_image_builds SET status = 'succeeded', image_ref = $3, finished_at = now(), scan_status = 'passed', verification_status = 'skipped'
	        WHERE custom_image_id = $1 AND runtime_version_id = $2`, img, rtB, "registry.test/opengent/t-x/sw@sha256:"+strings.Repeat("b", 64))
	expect(t, c.do(http.MethodPost, "/instances/"+id+":restart", nil, bearer(w.memberA), hA), http.StatusAccepted, "")
	eventually(t, "waiting upgrade applied", func() bool {
		got := lp.instance(w.memberA, id)
		return got.str("state") == "running" && got.str("runtime_version_id") == rtB && got.body["pending_runtime_version_id"] == nil
	})

	// ---- 第 78 项：修订发布的 when_idle。运行中的实例空闲且构建就绪时由周期任务重启生效；活跃时不打断。
	expect(t, c.do(http.MethodPost, "/custom-images/"+img+"/revisions", map[string]any{"spec": map[string]any{"version": 1, "apt": []string{"jq", "git"}}}, bearer(w.adminA), hA), http.StatusCreated, "")
	build2, _ := f.seedBuild(img, 2, rtB)
	expect(t, c.do(http.MethodPost, "/custom-images/"+img+":publish", map[string]any{"revision": 2, "rollout": "when_idle"}, bearer(w.adminA), hA), http.StatusOK, "")
	require.Equal(t, map[string]any{"custom_image_id": img, "when_idle": true}, lp.instance(w.memberA, id).body["pending_image"])
	setActive := func(at *time.Time) {
		f.exec(`UPDATE agent_instances SET last_active_at = $2 WHERE id = $1`, id, at)
	}
	now := time.Now().UTC()
	setActive(&now)
	require.NoError(t, lp.built.RuntimeRollouts.Sweep(context.Background(), now))
	require.Equal(t, "running", lp.instance(w.memberA, id).str("state"), "an active instance is not restarted")
	require.NotNil(t, lp.instance(w.memberA, id).body["pending_image"])
	old := now.Add(-24 * time.Hour)
	setActive(&old)
	// 第 329 项：没有最近访问，但实例内仍有进行中的回合（成员关闭了浏览器）或活跃度未知时不重启。
	for _, a := range []runtimeagent.Activity{{Known: true, ActiveRuns: 1}, {Known: false}} {
		node.rt.activity.Store(&a)
		require.NoError(t, lp.built.RuntimeRollouts.Sweep(context.Background(), now))
		require.Equal(t, "running", lp.instance(w.memberA, id).str("state"), "an instance in use is not restarted: %+v", a)
		require.NotNil(t, lp.instance(w.memberA, id).body["pending_image"])
	}
	require.Equal(t, 0, auditCount(t, "applyCustomImageWhenIdle", id, "success"))
	node.rt.activity.Store(nil)
	require.NoError(t, lp.built.RuntimeRollouts.Sweep(context.Background(), now))
	eventually(t, "when-idle revision applied", func() bool {
		got := lp.instance(w.memberA, id)
		return got.str("state") == "running" && got.str("custom_image_build_id") == build2 && got.body["pending_image"] == nil
	})
	require.Equal(t, 1, auditCount(t, "applyCustomImageWhenIdle", id, "success"))
	// 默认（on_next_start，租户策略）发布：空闲也不重启；租户策略改为 when_idle 后省略 rollout 时按策略。
	expect(t, c.do(http.MethodPost, "/custom-images/"+img+"/revisions", map[string]any{"spec": map[string]any{"version": 1, "apt": []string{"curl"}}}, bearer(w.adminA), hA), http.StatusCreated, "")
	f.seedBuild(img, 3, rtB)
	expect(t, c.do(http.MethodPost, "/custom-images/"+img+":publish", map[string]any{"revision": 3}, bearer(w.adminA), hA), http.StatusOK, "")
	require.Equal(t, map[string]any{"custom_image_id": img}, lp.instance(w.memberA, id).body["pending_image"])
	setActive(&old)
	require.NoError(t, lp.built.RuntimeRollouts.Sweep(context.Background(), now))
	require.Equal(t, build2, lp.instance(w.memberA, id).str("custom_image_build_id"), "on_next_start does not restart")
	expect(t, c.do(http.MethodPut, policyPath, imagePolicyBody(map[string]any{"revision_rollout": "when_idle"}), bearer(w.adminA)), http.StatusOK, "")
	f.exec(`UPDATE agent_instances SET pending_image = NULL WHERE id = $1`, id)
	expect(t, c.do(http.MethodPost, "/custom-images/"+img+":publish", map[string]any{"revision": 3}, bearer(w.adminA), hA), http.StatusOK, "")
	require.Equal(t, map[string]any{"custom_image_id": img, "when_idle": true}, lp.instance(w.memberA, id).body["pending_image"])
	require.Equal(t, 1, f.count(`SELECT count(*) FROM audit_logs WHERE action = 'publishCustomImage' AND resource_id = $1 AND params_digest->>'rollout' = 'when_idle' AND params_digest->>'revision' = '3'`, img))
	expect(t, c.do(http.MethodPost, "/custom-images/"+img+":publish", map[string]any{"revision": 3, "rollout": "sometime"}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")

	// ---- 第 78 项：节点回收阈值经隧道下发（默认值，修改后下发新值）。
	syncer := service.NewNodeSettingsSyncer(db, lp.built.Lifecycle.Controller, slog.New(slog.NewTextHandler(io.Discard, nil)))
	gcOf := func() map[string]int64 {
		ns := node.nodeSettings.Load()
		if ns == nil {
			return nil
		}
		g := ns.GetImageGc()
		return map[string]int64{"min": g.GetMinIdleSeconds(), "max": g.GetMaxIdleSeconds(), "bytes": g.GetMaxCacheBytes(), "rootfs": g.GetRootfsUnreferencedSeconds()}
	}
	require.NoError(t, syncer.SyncNodeSettings(context.Background(), time.Now()))
	eventually(t, "default node settings delivered", func() bool {
		g := gcOf()
		return g != nil && g["min"] == 3600 && g["max"] == 7*24*3600 && g["bytes"] == 20<<30 && g["rootfs"] == 24*3600
	})
	expect(t, setImageBuildSwitches(t, c, w.super, map[string]any{"node_image_gc": map[string]any{
		"min_idle_minutes": 30, "max_idle_hours": 48, "max_cache_gib": 50, "rootfs_unreferenced_hours": 6,
	}}), http.StatusOK, "")
	require.NoError(t, syncer.SyncNodeSettings(context.Background(), time.Now()))
	eventually(t, "changed node settings delivered", func() bool {
		g := gcOf()
		return g != nil && g["min"] == 1800 && g["max"] == 48*3600 && g["bytes"] == 50<<30 && g["rootfs"] == 6*3600
	})
	var hash string
	require.NoError(t, platformRow(`SELECT node_settings_hash FROM target_nodes WHERE target_id = $1`, target).Scan(&hash))
	require.NotEmpty(t, hash)
}

// TestImageSwitchesBlockedRuntime：Runtime 被拉黑时的处理（第 41 项）——stay 不回退、平台允许才可选；fallback 的等待时长。
func TestImageSwitchesBlockedRuntime(t *testing.T) {
	preserveImageBuildSettings(t)
	rf := newRolloutFixture(t)
	lp := rf.lp
	c, w := lp.c, lp.w
	f := imageFixture{t: t, lp: lp}
	policyPath := "/tenants/" + w.slugA + "/image-policy"
	img := f.createImage("blocked-sw")
	f.seedBuild(img, 1, rf.old)
	f.publish(img, 1)
	r := f.create(w.memberA, w.p1, map[string]any{"custom_image_id": img, "target_id": rf.target})
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")

	// 租户选择 stay：平台默认不允许；平台允许后可以保存。
	expect(t, c.do(http.MethodPut, policyPath, imagePolicyBody(map[string]any{"blocked_runtime_action": "stay"}), bearer(w.adminA)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, setImageBuildSwitches(t, c, w.super, map[string]any{"allow_blocked_runtime_stay": true, "blocked_runtime_max_grace_hours": 72}), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, policyPath, imagePolicyBody(map[string]any{"blocked_runtime_action": "stay"}), bearer(w.adminA)), http.StatusOK, "")

	target := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	lp.built.RuntimeRollouts.SetImageBuilds(true, nil)
	expect(t, c.do(http.MethodPost, "/runtimes/"+rf.old+":block", map[string]any{"reason": "CVE"}, bearer(w.super)), http.StatusOK, "")
	rf.sweep(rf.now)
	require.Equal(t, 1, f.count(`SELECT count(*) FROM custom_image_builds WHERE custom_image_id = $1 AND runtime_version_id = $2 AND trigger = 'runtime_blocked'`, img, target))
	// 重建失败：stay 不回退（不发警告、不记待生效），时间过去很久也不回退。
	f.exec(`UPDATE custom_image_builds SET status = 'failed', error_code = 'BUILD_FAILED', finished_at = now() WHERE custom_image_id = $1 AND runtime_version_id = $2`, img, target)
	for _, at := range []time.Time{rf.now, rf.now.Add(100 * time.Hour)} {
		rf.sweep(at)
		got := lp.instance(w.memberA, id)
		require.Nil(t, got.body["pending_image"])
		require.Nil(t, got.body["pending_runtime_version_id"])
		require.Equal(t, img, got.str("custom_image_id"))
	}
	require.Equal(t, 0, f.count(`SELECT count(*) FROM instance_events WHERE instance_id = $1 AND data->>'code' = 'custom_image_unavailable'`, id))
	require.Equal(t, 0, auditCount(t, "fallbackCustomImage", id, "success"))

	// 平台之后不再允许 stay：已保存的 stay 按 fallback 执行（构建失败立即回退）——先用等待时长验证超时：构建进行中。
	f.exec(`UPDATE custom_image_builds SET status = 'building', error_code = '', finished_at = NULL WHERE custom_image_id = $1 AND runtime_version_id = $2`, img, target)
	expect(t, c.do(http.MethodPut, policyPath, imagePolicyBody(map[string]any{"blocked_runtime_action": "fallback", "blocked_runtime_grace_hours": 48}), bearer(w.adminA)), http.StatusOK, "")
	rf.sweep(rf.now.Add(30 * time.Hour))
	require.Nil(t, lp.instance(w.memberA, id).body["pending_image"], "within the 48h grace the instance keeps waiting")
	expect(t, c.do(http.MethodPut, policyPath, imagePolicyBody(map[string]any{"blocked_runtime_grace_hours": 2}), bearer(w.adminA)), http.StatusOK, "")
	rf.sweep(rf.now.Add(3 * time.Hour))
	require.Equal(t, 1, f.count(`SELECT count(*) FROM instance_events WHERE instance_id = $1 AND type = 'instance.warning'
	    AND data->>'code' = 'custom_image_unavailable' AND data->>'reason' = 'build_timeout'`, id))
	require.Equal(t, 1, auditCount(t, "fallbackCustomImage", id, "success"))
}

// TestImageSwitchesRegistryTokenAudit：仓库令牌签发的逐次审计（第 57 项），默认只写 Debug 日志。
func TestImageSwitchesRegistryTokenAudit(t *testing.T) {
	preserveImageBuildSettings(t)
	ctx := context.Background()
	env := newRegistryEnv(t, "registry.test", "")
	c := newClient(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = testMasterKey
		cfg.Registry = env.cfg
	})
	w := setupWorld(t, c)
	k8sA := createTargetOfType(t, w.tenantA, "kubernetes")
	repoA, _ := domain.RegistryTenantRepository("opengent", w.tenantA, "java-21")
	user, pass, err := env.svc.RobotCredential(ctx, w.tenantA, k8sA)
	require.NoError(t, err)
	robotID := strings.TrimPrefix(user, w.tenantA+".")
	issue := func() {
		t.Helper()
		expect(t, c.do(http.MethodGet, tokenPath("", "repository:"+repoA+":pull"), nil, basicAuth(user, pass)), http.StatusOK, "")
	}
	issue()
	require.Equal(t, 0, auditCount(t, "issueRegistryToken", robotID, "success"), "token issuance is not audited by default")
	expect(t, setImageBuildSwitches(t, c, w.super, map[string]any{"audit_registry_tokens": true}), http.StatusOK, "")
	issue()
	issue()
	require.Equal(t, 2, auditCount(t, "issueRegistryToken", robotID, "success"))
	var params []byte
	require.NoError(t, platformRow(`SELECT params_digest FROM audit_logs WHERE action = 'issueRegistryToken' AND resource_id = $1 LIMIT 1`, robotID).Scan(&params))
	var p map[string]any
	require.NoError(t, json.Unmarshal(params, &p))
	require.Equal(t, k8sA, p["target_id"])
	require.Contains(t, p["access"], "repository:"+repoA+":pull")
	require.NotContains(t, string(params), pass, "the robot secret must not be audited")
	// 认证失败不签发、不审计。
	expect(t, c.do(http.MethodGet, tokenPath("", "repository:"+repoA+":pull"), nil, basicAuth(user, "wrong")), http.StatusUnauthorized, "UNAUTHENTICATED")
	require.Equal(t, 2, auditCount(t, "issueRegistryToken", robotID, "success"))
	expect(t, setImageBuildSwitches(t, c, w.super, map[string]any{"audit_registry_tokens": false}), http.StatusOK, "")
	issue()
	require.Equal(t, 2, auditCount(t, "issueRegistryToken", robotID, "success"))
}

// pushTestRuntime 把随机的基础镜像推送到测试仓库的平台命名空间，并设为默认 Runtime（与 CI4 的测试相同）。
func pushTestRuntime(t *testing.T, reg tokenRegistry, c *client, super string) string {
	t.Helper()
	baseImg, err := random.Image(2048, 2)
	require.NoError(t, err)
	baseTag, err := name.NewTag(reg.host + "/opengent/platform/runtime:test")
	require.NoError(t, err)
	require.NoError(t, remote.Write(baseTag, baseImg, reg.auth(t, "opengent/platform/runtime", "push", "pull")))
	baseDigest, err := baseImg.Digest()
	require.NoError(t, err)
	return useDefaultRuntime(t, c, super, reg.host+"/opengent/platform/runtime@"+baseDigest.String())
}
