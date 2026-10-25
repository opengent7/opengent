//go:build integration

// Agent 制品的管理员开关（待确认第 243、248–252、262、263 项，plan-execution-runtime.md 6.1）：默认值保持原行为，
// 开关改变行为；平台开关只有超级管理员，租户策略只有租户管理员（跨租户 404），修改写审计。
package test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// resetAgentPackageSettings 把平台设置恢复为默认（测试之间共用同一个库）。
func resetAgentPackageSettings(t *testing.T, c *client, super string) {
	t.Helper()
	expect(t, c.do(http.MethodPut, "/platform/agent-package-settings", map[string]any{
		"cli_source": "image", "auto_fetch_on_publish": false, "allow_tenant_override": false, "start_wait": "bounded",
		"start_wait_seconds": 180, "compatible_fallback": false, "gc_unreferenced_objects": false, "fetch_verified_only": false,
		"fail_on_noncompliant_image": false,
	}, bearer(super)), http.StatusOK, "")
}

func TestAgentPackageSwitchesSettingsAndResolution(t *testing.T) {
	storeCfg, objects := startArtifactStore(t)
	c := newClient(t, func(cfg *config.Server) { cfg.ObjectStore = storeCfg })
	w := setupWorld(t, c)
	ctx := context.Background()
	t.Cleanup(func() { resetAgentPackageSettings(t, c, w.super) })
	resetAgentPackageSettings(t, c, w.super)

	// 平台设置：默认值；旧客户端只给 cli_source 与 auto_fetch_on_publish 时其余开关保持当前值；范围校验；非超级管理员 403。
	r := c.do(http.MethodGet, "/platform/agent-package-settings", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	for k, v := range map[string]any{
		"allow_tenant_override": false, "start_wait": "bounded", "start_wait_seconds": float64(180), "compatible_fallback": false,
		"gc_unreferenced_objects": false, "fetch_verified_only": false, "fail_on_noncompliant_image": false,
	} {
		if r.body[k] != v {
			t.Fatalf("default %s = %v, want %v", k, r.body[k], v)
		}
	}
	put := func(body map[string]any) response {
		return c.do(http.MethodPut, "/platform/agent-package-settings", body, bearer(w.super))
	}
	expect(t, put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false, "fetch_verified_only": true, "start_wait": "never"}), http.StatusOK, "")
	r = put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false})
	expect(t, r, http.StatusOK, "")
	if r.body["fetch_verified_only"] != true || r.str("start_wait") != "never" {
		t.Fatalf("omitted switches must keep their values: %v", r.body)
	}
	expect(t, put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false, "start_wait_seconds": 5}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false, "start_wait": "forever"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPut, "/platform/agent-package-settings", map[string]any{"cli_source": "image", "auto_fetch_on_publish": false, "allow_tenant_override": true},
		bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	resetAgentPackageSettings(t, c, w.super)
	if n := auditCount(t, "updateAgentPackageSettings", "agent_packages", "success"); n < 3 {
		t.Fatalf("settings audits: %d", n)
	}

	// 第 252 项：默认可以为未验证的版本上传制品；fetch_verified_only 打开后拉取与上传都 409，已验证的版本照常。
	unverified := strings.ReplaceAll(uniqueSlug("7"), "-", ".")
	expect(t, c.do(http.MethodPost, "/agents/claude-code/versions", map[string]any{"version": unverified}, bearer(w.super)), http.StatusCreated, "")
	expect(t, c.putGzip("/agents/claude-code/versions/"+unverified+"/artifacts/linux-x64", artifactTarball(t, "claude-code", unverified, "linux-x64"), bearer(w.super)),
		http.StatusOK, "")
	expect(t, put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false, "fetch_verified_only": true}), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/agents/claude-code/versions/"+unverified+":fetch", nil, bearer(w.super)), http.StatusConflict, "INVALID_STATE")
	expect(t, c.putGzip("/agents/claude-code/versions/"+unverified+"/artifacts/linux-arm64", artifactTarball(t, "claude-code", unverified, "linux-arm64"), bearer(w.super)),
		http.StatusConflict, "INVALID_STATE")
	expect(t, c.do(http.MethodPost, "/agents/claude-code/versions/"+unverified+":verify", nil, bearer(w.super)), http.StatusOK, "")
	expect(t, c.putGzip("/agents/claude-code/versions/"+unverified+"/artifacts/linux-arm64", artifactTarball(t, "claude-code", unverified, "linux-arm64"), bearer(w.super)),
		http.StatusOK, "")
	resetAgentPackageSettings(t, c, w.super)

	// 版本：新的 stable 版本要求更新的 Runtime，旧的 stable 版本兼容；都有就绪制品。
	newVersion := func(compat string) string {
		v := strings.ReplaceAll(uniqueSlug("9"), "-", ".")
		expect(t, c.do(http.MethodPost, "/agents/claude-code/versions", map[string]any{"version": v, "compatible_runtime": compat}, bearer(w.super)), http.StatusCreated, "")
		expect(t, c.do(http.MethodPost, "/agents/claude-code/versions/"+v+":verify", nil, bearer(w.super)), http.StatusOK, "")
		expect(t, c.do(http.MethodPost, "/agents/claude-code/versions/"+v+":publish", map[string]any{"channel": "stable"}, bearer(w.super)), http.StatusOK, "")
		for _, p := range []string{"linux-x64", "linux-arm64"} {
			expect(t, c.putGzip("/agents/claude-code/versions/"+v+"/artifacts/"+p, artifactTarball(t, "claude-code", v, p), bearer(w.super)), http.StatusOK, "")
		}
		return v
	}
	older := newVersion("")
	newer := newVersion(">=rt-99.0.0")
	rt := c.do(http.MethodPost, "/runtimes", map[string]any{
		"version": uniqueSlug("rt"), "image": "ghcr.io/opengent7/runtime@sha256:" + strings.Repeat("ab", 32), "t3_version": "0.0.46",
		"features": []string{"agent-packages"},
	}, bearer(w.super))
	expect(t, rt, http.StatusCreated, "")
	inst := sqlc.AgentInstance{ID: "ins_" + strings.Repeat("1", 26), TenantID: w.tenantA, RuntimeVersionID: rt.str("id")}
	d := service.NewAgentPackageDelivery(db, objects, func(context.Context, sqlc.AgentInstance) string { return "docker" }, slog.New(slog.DiscardHandler))
	claudeOf := func() (string, string) {
		want, skips := d.ConfigPackages(ctx, inst)
		for _, p := range want {
			if p.Key == "claude-code" {
				return p.Version, ""
			}
		}
		for _, s := range skips {
			if s.Key == "claude-code" {
				return s.Version, s.Reason
			}
		}
		return "", ""
	}

	// 第 243 项：租户策略。默认跟随平台（image，不下发）；平台不允许覆盖时租户不能改来源（409）；非租户管理员 403；跨租户 404。
	policy := func(token, tenant string, body map[string]any) response {
		if body == nil {
			return c.do(http.MethodGet, "/agent-package-policy", nil, bearer(token), tenantHeader(tenant))
		}
		return c.do(http.MethodPatch, "/agent-package-policy", body, bearer(token), tenantHeader(tenant))
	}
	r = policy(w.adminA, w.slugA, nil)
	expect(t, r, http.StatusOK, "")
	if r.str("cli_source") != "inherit" || r.body["member_version_choice"] != false || r.str("compatible_fallback") != "inherit" ||
		r.str("effective_cli_source") != "image" || r.body["tenant_override_allowed"] != false {
		t.Fatalf("default policy: %v", r.body)
	}
	expect(t, policy(w.memberA, w.slugA, nil), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, policy(w.memberA, w.slugA, map[string]any{"member_version_choice": true}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, policy(w.adminA, w.slugB, nil), http.StatusNotFound, "NOT_FOUND")
	expect(t, policy(w.adminA, w.slugB, map[string]any{"member_version_choice": true}), http.StatusNotFound, "NOT_FOUND")
	r = policy(w.adminA, w.slugA, map[string]any{"cli_source": "package"})
	expect(t, r, http.StatusConflict, "INVALID_STATE")
	if v, _ := claudeOf(); v != "" {
		t.Fatalf("image mode must not deliver: %s", v)
	}
	expect(t, put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false, "allow_tenant_override": true}), http.StatusOK, "")
	r = policy(w.adminA, w.slugA, map[string]any{"cli_source": "package"})
	expect(t, r, http.StatusOK, "")
	if r.str("effective_cli_source") != "package" || r.str("platform_cli_source") != "image" || r.body["effective"] != true {
		t.Fatalf("tenant override: %v", r.body)
	}
	if n := auditCount(t, "updateTenantAgentPackagePolicy", w.tenantA, "success"); n != 1 {
		t.Fatalf("policy audits: %d", n)
	}

	// 第 250 项：默认不在通道中回退，最新版本不兼容时使用镜像 CLI 并告警；平台打开回退后改用兼容的旧版本；租户可以关闭。
	if v, reason := claudeOf(); v != newer || reason != domain.AgentPackageIncompatible {
		t.Fatalf("default incompatible: %s %s", v, reason)
	}
	expect(t, put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false, "compatible_fallback": true}), http.StatusOK, "")
	if v, reason := claudeOf(); v != older || reason != "" {
		t.Fatalf("compatible fallback: %s %s", v, reason)
	}
	expect(t, policy(w.adminA, w.slugA, map[string]any{"compatible_fallback": "disabled"}), http.StatusOK, "")
	if v, reason := claudeOf(); v != newer || reason != domain.AgentPackageIncompatible {
		t.Fatalf("tenant disabled fallback: %s %s", v, reason)
	}
	expect(t, policy(w.adminA, w.slugA, map[string]any{"compatible_fallback": "inherit"}), http.StatusOK, "")

	// 第 248、262、263 项：下发给节点的等待方式与镜像结构检查跟随平台设置；预签名地址的有效期可以单独设置。
	expect(t, put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false, "start_wait": "always", "fail_on_noncompliant_image": true}), http.StatusOK, "")
	pkgs, opts := d.EnsurePackages(ctx, inst)
	if len(pkgs) != 1 || opts.Wait != "always" || !opts.StrictImage {
		t.Fatalf("package options: %v %+v", pkgs, opts)
	}
	if u := pkgs[0].Files[0].URL; !strings.Contains(u, "X-Amz-Expires="+strconv.Itoa(int(storeCfg.PresignTTL.Seconds()))+"&") {
		t.Fatalf("default presign ttl: %s", u)
	}
	d.SetPresignTTL(2 * time.Minute)
	if pkgs, _ := d.EnsurePackages(ctx, inst); len(pkgs) != 1 || !strings.Contains(pkgs[0].Files[0].URL, "X-Amz-Expires=120") {
		t.Fatalf("artifact presign ttl: %v", pkgs)
	}

	// 平台收回覆盖权：租户的 package 不再生效（回到平台的 image）。
	expect(t, put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false, "allow_tenant_override": false}), http.StatusOK, "")
	if v, _ := claudeOf(); v != "" {
		t.Fatalf("override withdrawn: %s", v)
	}
	r = policy(w.adminA, w.slugA, nil)
	if r.str("cli_source") != "package" || r.str("effective_cli_source") != "image" {
		t.Fatalf("withdrawn policy: %v", r.body)
	}
	expect(t, policy(w.adminA, w.slugA, map[string]any{"cli_source": "inherit"}), http.StatusOK, "")

	// 第 251 项：对象回收。默认不回收；打开后不被引用的对象在宽限期后删除，被引用与登记中的对象保留；写系统审计。
	putObject := func() string {
		body := []byte("orphan " + ids.New(ids.AgentArtifact))
		sha := sha256Hex(body)
		key, _ := agentartifact.ObjectKey(sha)
		if _, err := objects.Put(ctx, objectstore.PlatformScope(), key, bytes.NewReader(body), int64(len(body)), "application/gzip"); err != nil {
			t.Fatal(err)
		}
		return sha
	}
	exists := func(sha string) bool {
		key, _ := agentartifact.ObjectKey(sha)
		_, err := objects.Stat(ctx, objectstore.PlatformScope(), key)
		return err == nil
	}
	orphan, held := putObject(), putObject()
	if err := db.Queries().HoldAgentArtifactObject(ctx, sqlc.HoldAgentArtifactObjectParams{Sha256: held, HeldUntil: pgtype.Timestamptz{Time: time.Now().Add(1000 * time.Hour), Valid: true}}); err != nil {
		t.Fatal(err)
	}
	referenced := artifactsOf(t, c, w.super, "claude-code", older)["linux-x64"]["sha256"].(string)
	clk := clocktest.New(time.Now().Add(25 * time.Hour))
	gc := service.NewAgentArtifactGC(db, audit.NewRecorder(clk), clk, objects, slog.New(slog.DiscardHandler))
	if n, err := gc.CollectAgentArtifactObjects(ctx); err != nil || n != 0 {
		t.Fatalf("gc while off: %d %v", n, err)
	}
	clk.Advance(50 * time.Hour)
	if n, err := gc.CollectAgentArtifactObjects(ctx); err != nil || n != 0 || !exists(orphan) {
		t.Fatalf("gc while off (later): %d %v", n, err)
	}
	before := auditCountAction(t, "collectAgentArtifactObjects")
	expect(t, put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false, "gc_unreferenced_objects": true}), http.StatusOK, "")
	if _, err := gc.CollectAgentArtifactObjects(ctx); err != nil || !exists(orphan) {
		t.Fatalf("first sighting only marks: %v exists=%v", err, exists(orphan))
	}
	clk.Advance(25 * time.Hour)
	if _, err := gc.CollectAgentArtifactObjects(ctx); err != nil {
		t.Fatal(err)
	}
	if exists(orphan) || !exists(held) || !exists(referenced) {
		t.Fatalf("after grace: orphan=%v held=%v referenced=%v", exists(orphan), exists(held), exists(referenced))
	}
	if after := auditCountAction(t, "collectAgentArtifactObjects"); after <= before {
		t.Fatalf("gc audits: %d → %d", before, after)
	}
}

// TestAgentPackageMemberVersionChoice 走启动链路（第 249、248、262 项）：成员为自己的实例选择版本（租户允许时），重启后节点
// 收到所选版本与平台的等待方式；租户关闭开关后选择被忽略。
func TestAgentPackageMemberVersionChoice(t *testing.T) {
	storeCfg, _ := startArtifactStore(t)
	lp := startLifecyclePlatform(t, func(cfg *config.Server) { cfg.ObjectStore = storeCfg })
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	t.Cleanup(func() { resetAgentPackageSettings(t, c, w.super) })
	resetAgentPackageSettings(t, c, w.super)
	expect(t, c.do(http.MethodPut, "/platform/agent-package-settings", map[string]any{"cli_source": "package", "auto_fetch_on_publish": false}, bearer(w.super)), http.StatusOK, "")

	r := c.do(http.MethodPost, "/runtimes", map[string]any{
		"version": "test-" + ids.New(ids.RuntimeVersion)[4:16], "image": fakeDigestImage(), "t3_version": "test", "features": []string{"agent-packages"},
	}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	rv := r.str("id")
	expect(t, c.do(http.MethodPost, "/runtimes/"+rv+":publish", nil, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/runtimes/"+rv+":set-default", runtimeTestOverride(), bearer(w.super)), http.StatusOK, "")
	publishWith := func(compatible string) string {
		v := strings.ReplaceAll(uniqueSlug("8"), "-", ".")
		expect(t, c.do(http.MethodPost, "/agents/claude-code/versions", map[string]any{"version": v, "compatible_runtime": compatible}, bearer(w.super)), http.StatusCreated, "")
		expect(t, c.do(http.MethodPost, "/agents/claude-code/versions/"+v+":verify", nil, bearer(w.super)), http.StatusOK, "")
		expect(t, c.do(http.MethodPost, "/agents/claude-code/versions/"+v+":publish", map[string]any{"channel": "stable"}, bearer(w.super)), http.StatusOK, "")
		for _, p := range []string{"linux-x64", "linux-arm64"} {
			expect(t, c.putGzip("/agents/claude-code/versions/"+v+"/artifacts/"+p, artifactTarball(t, "claude-code", v, p), bearer(w.super)), http.StatusOK, "")
		}
		return v
	}
	publish := func() string { return publishWith("") }
	chosen := publish()
	incompatible := publishWith(">=rt-999.0.0")
	latest := publish()
	draft := strings.ReplaceAll(uniqueSlug("8"), "-", ".")
	expect(t, c.do(http.MethodPost, "/agents/claude-code/versions", map[string]any{"version": draft}, bearer(w.super)), http.StatusCreated, "")

	node, _, _ := lp.setupFakeNode(t)
	// 默认：租户不允许成员选择。
	expect(t, c.do(http.MethodPost, "/instances", map[string]any{"name": "pick", "project_id": w.p1, "agent_versions": map[string]string{"claude-code": chosen}},
		bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	cr := c.do(http.MethodPost, "/instances", map[string]any{"name": "pick", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, cr, http.StatusAccepted, "")
	instID := instOf(cr)["id"].(string)
	lp.waitState(t, instID, "running")
	ensured := func() (string, string, bool) {
		node.mu.Lock()
		defer node.mu.Unlock()
		e := node.lastEnsure
		for _, p := range e.GetAgentPackages() {
			if p.GetAgent() == "claude-code" {
				return p.GetVersion(), e.GetAgentPackageWait(), e.GetAgentPackageStrictImage()
			}
		}
		return "", e.GetAgentPackageWait(), e.GetAgentPackageStrictImage()
	}
	if v, wait, strict := ensured(); v != latest || wait != "bounded" || strict {
		t.Fatalf("default ensure: %s %s %v", v, wait, strict)
	}
	setVersions := func(token, tenant string, versions map[string]string) response {
		return c.do(http.MethodPut, "/instances/"+instID+"/agent-versions", map[string]any{"agent_versions": versions}, bearer(token), tenantHeader(tenant))
	}
	r = setVersions(w.memberA, w.slugA, map[string]string{"claude-code": chosen})
	expect(t, r, http.StatusForbidden, "PERMISSION_DENIED")
	if d, _ := r.body["error"].(map[string]any)["details"].(map[string]any); d["reason"] != "member_version_choice_disabled" {
		t.Fatalf("disabled details: %v", r.body)
	}
	expect(t, setVersions(w.memberA, w.slugA, map[string]string{}), http.StatusOK, "") // 清除总是允许
	// 界面数据（第 321 项）：开关关闭时只给出开关与是否起作用，不给候选版本。
	choice := func(token, tenant string) response {
		return c.do(http.MethodGet, "/instances/"+instID+"/agent-versions", nil, bearer(token), tenantHeader(tenant))
	}
	r = choice(w.memberA, w.slugA)
	expect(t, r, http.StatusOK, "")
	if r.body["member_version_choice"] != false || r.body["applies"] != true || r.body["not_applied_reason"] != nil {
		t.Fatalf("choice when disabled: %v", r.body)
	}
	if agents, _ := r.body["agents"].([]any); len(agents) != 0 {
		t.Fatalf("choice agents when disabled: %v", r.body)
	}
	expect(t, choice(w.memberB, w.slugB), http.StatusNotFound, "NOT_FOUND")

	expect(t, c.do(http.MethodPatch, "/agent-package-policy", map[string]any{"member_version_choice": true}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, setVersions(w.memberA, w.slugA, map[string]string{"claude-code": draft}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, setVersions(w.memberA, w.slugA, map[string]string{"opencode": chosen}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, setVersions(w.memberB, w.slugB, map[string]string{"claude-code": chosen}), http.StatusNotFound, "NOT_FOUND")
	r = setVersions(w.memberA, w.slugA, map[string]string{"claude-code": chosen})
	expect(t, r, http.StatusOK, "")
	if av, _ := r.body["agent_versions"].(map[string]any); av["claude-code"] != chosen {
		t.Fatalf("instance agent_versions: %v", r.body)
	}
	if n := auditCount(t, "setInstanceAgentVersions", instID, "success"); n != 2 {
		t.Fatalf("agent version audits: %d", n)
	}
	// 开关打开：每个内置 Agent 的选择、默认版本与可选版本（已发布且与 Runtime 兼容，不含草稿与不兼容的版本）。
	r = choice(w.memberA, w.slugA)
	expect(t, r, http.StatusOK, "")
	if r.body["member_version_choice"] != true || r.body["applies"] != true || r.str("runtime_version") == "" {
		t.Fatalf("choice when enabled: %v", r.body)
	}
	var claude map[string]any
	for _, a := range r.body["agents"].([]any) {
		if m := a.(map[string]any); m["agent_key"] == "claude-code" {
			claude = m
		}
	}
	if claude == nil || claude["selected_version"] != chosen || claude["default_version"] != latest || claude["display_name"] == "" {
		t.Fatalf("claude-code choice: %v", r.body)
	}
	offered := map[string]bool{}
	for _, v := range claude["versions"].([]any) {
		m := v.(map[string]any)
		offered[m["version"].(string)] = m["ready"] == true && m["channel"] == "stable"
	}
	if !offered[chosen] || !offered[latest] {
		t.Fatalf("offered versions: %v", claude["versions"])
	}
	if _, ok := offered[incompatible]; ok {
		t.Fatalf("incompatible version offered: %v", claude["versions"])
	}
	if _, ok := offered[draft]; ok {
		t.Fatalf("unpublished version offered: %v", claude["versions"])
	}

	// 等待方式与镜像结构检查随 Ensure 下发。
	expect(t, c.do(http.MethodPut, "/platform/agent-package-settings", map[string]any{
		"cli_source": "package", "auto_fetch_on_publish": false, "start_wait": "never", "fail_on_noncompliant_image": true,
	}, bearer(w.super)), http.StatusOK, "")
	restart := func() {
		t.Helper()
		expect(t, c.do(http.MethodPost, "/instances/"+instID+":restart", nil, bearer(w.memberA), h), http.StatusAccepted, "")
		lp.waitState(t, instID, "running")
	}
	restart()
	if v, wait, strict := ensured(); v != chosen || wait != "never" || !strict {
		t.Fatalf("member choice ensure: %s %s %v", v, wait, strict)
	}

	// 租户关闭开关：选择保留但被忽略。
	expect(t, c.do(http.MethodPatch, "/agent-package-policy", map[string]any{"member_version_choice": false}, bearer(w.adminA), h), http.StatusOK, "")
	restart()
	if v, _, _ := ensured(); v != latest {
		t.Fatalf("choice ignored when disabled: %s", v)
	}

	// 创建时选择（租户允许时）。
	expect(t, c.do(http.MethodPatch, "/agent-package-policy", map[string]any{"member_version_choice": true}, bearer(w.adminA), h), http.StatusOK, "")
	cr = c.do(http.MethodPost, "/instances", map[string]any{"name": "pick2", "project_id": w.p1, "agent_versions": map[string]string{"claude-code": chosen}},
		bearer(w.memberA), h)
	expect(t, cr, http.StatusAccepted, "")
	if av, _ := instOf(cr)["agent_versions"].(map[string]any); av["claude-code"] != chosen {
		t.Fatalf("created with agent_versions: %v", instOf(cr))
	}
}

// TestAgentPackageSettingsConcurrentUpdates: two administrators changing different switches at the same time both
// keep their change (the settings are read and written under a row lock; a partial update must not overwrite the
// other one's switch with the value it read before).
func TestAgentPackageSettingsConcurrentUpdates(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	t.Cleanup(func() { resetAgentPackageSettings(t, c, w.super) })
	both := func(a, b func() response) {
		t.Helper()
		var wg sync.WaitGroup
		res := make([]response, 2)
		for i, f := range []func() response{a, b} {
			wg.Add(1)
			go func() { defer wg.Done(); res[i] = f() }()
		}
		wg.Wait()
		for _, r := range res {
			expect(t, r, http.StatusOK, "")
		}
	}
	h := tenantHeader(w.slugA)
	for round := range 15 {
		resetAgentPackageSettings(t, c, w.super)
		both(func() response {
			return c.do(http.MethodPut, "/platform/agent-package-settings", map[string]any{
				"cli_source": "image", "auto_fetch_on_publish": false, "gc_unreferenced_objects": true,
			}, bearer(w.super))
		}, func() response {
			return c.do(http.MethodPut, "/platform/agent-package-settings", map[string]any{
				"cli_source": "image", "auto_fetch_on_publish": false, "fetch_verified_only": true,
			}, bearer(w.super))
		})
		r := c.do(http.MethodGet, "/platform/agent-package-settings", nil, bearer(w.super))
		if r.body["gc_unreferenced_objects"] != true || r.body["fetch_verified_only"] != true {
			t.Fatalf("round %d: a concurrent update was lost: %v", round, r.body)
		}

		expect(t, c.do(http.MethodPatch, "/agent-package-policy", map[string]any{"member_version_choice": false, "compatible_fallback": "inherit"},
			bearer(w.adminA), h), http.StatusOK, "")
		both(func() response {
			return c.do(http.MethodPatch, "/agent-package-policy", map[string]any{"member_version_choice": true}, bearer(w.adminA), h)
		}, func() response {
			return c.do(http.MethodPatch, "/agent-package-policy", map[string]any{"compatible_fallback": "enabled"}, bearer(w.adminA), h)
		})
		r = c.do(http.MethodGet, "/agent-package-policy", nil, bearer(w.adminA), h)
		if r.body["member_version_choice"] != true || r.str("compatible_fallback") != "enabled" {
			t.Fatalf("round %d: a concurrent tenant policy update was lost: %v", round, r.body)
		}
	}
	expect(t, c.do(http.MethodPatch, "/agent-package-policy", map[string]any{"member_version_choice": false, "compatible_fallback": "inherit"},
		bearer(w.adminA), h), http.StatusOK, "")
}
