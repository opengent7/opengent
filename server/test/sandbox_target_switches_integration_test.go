//go:build integration

// 沙箱目标的管理员开关（D-083；用户待确认第 99、119 / 126、121 / 130 / 143、129、140 项）：平台提供哪些驱动（超级管理员），
// 以及目标创建后可以修改的设置（严格账号校验、自定义镜像、Vercel 的快照保留与资源配比）。每个开关的两种取值都覆盖。
package test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel/verceltest"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// accountWarningDriver 的凭据校验总是带一个"无法确认账号条件"的提示（AccountChecker），模拟 Daytona 读不到网络分级。
type accountWarningDriver struct{ fakeSandboxDriver }

func (accountWarningDriver) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	c := fakeSandboxDriver{}.Check(ctx, t)
	if c.OK() {
		c.Warnings = []string{"daytona_network_tier_unknown"}
	}
	return c
}

func (accountWarningDriver) AccountWarnings() map[string]string {
	return map[string]string{"daytona_network_tier_unknown": "the network tier could not be read"}
}

// auditParams 返回租户中最近一条 action 审计的参数。
func auditParams(t *testing.T, tenantID, action string) map[string]any {
	t.Helper()
	ctx := context.Background()
	var raw []byte
	scope := store.Scope{TenantID: tenantID}
	if tenantID == "" {
		scope = store.Scope{Platform: true}
	}
	require.NoError(t, db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT params_digest FROM audit_logs WHERE action = $1 AND ($2 = '' OR tenant_id = $2) ORDER BY created_at DESC, id DESC LIMIT 1`,
			action, tenantID).Scan(&raw)
	}))
	out := map[string]any{}
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

// TestSandboxDriverOfferingSwitch 覆盖第 119 / 126 项：默认提供全部已注册的驱动；超级管理员隐藏的驱动不出现在驱动列表中、
// 不能新建目标（driver_not_offered），已有目标照常（driver_offered=false）；只有超级管理员能读写，写审计，取值校验。
func TestSandboxDriverOfferingSwitch(t *testing.T) {
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": fakeSandboxDriver{}, "e2b": fakeSandboxDriver{}})
	t.Cleanup(func() {
		if _, err := db.DB().ExecContext(context.Background(), `UPDATE platform_settings SET sandbox_drivers = '{}' WHERE id = 'default'`); err != nil {
			t.Errorf("reset sandbox driver settings: %v", err)
		}
	})
	listed := func() []string {
		r := c.do(http.MethodGet, "/sandbox-drivers", nil, bearer(w.adminA), h)
		expect(t, r, http.StatusOK, "")
		var out []string
		for _, it := range r.body["items"].([]any) {
			out = append(out, it.(map[string]any)["driver"].(string))
		}
		return out
	}
	e2b := func(name string) response {
		return c.do(http.MethodPost, "/targets", map[string]any{"name": name, "type": "sandbox", "sandbox": map[string]any{
			"driver": "e2b", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:3000", "max_concurrency": 2,
		}}, bearer(w.adminA), h)
	}

	// 默认：全部提供。
	r := c.do(http.MethodGet, "/platform/sandbox-driver-settings", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if len(r.body["hidden_drivers"].([]any)) != 0 || len(r.body["registered_drivers"].([]any)) != 4 {
		t.Fatalf("defaults: %v", r.body)
	}
	if got := listed(); !slices.Equal(got, []string{"e2b", "opensandbox"}) {
		t.Fatalf("drivers by default: %v", got)
	}
	r = e2b("before")
	expect(t, r, http.StatusCreated, "")
	existing := r.str("id")
	if r.body["sandbox"].(map[string]any)["driver_offered"] != true {
		t.Fatalf("offered: %v", r.body)
	}

	// 权限与校验。
	expect(t, c.do(http.MethodGet, "/platform/sandbox-driver-settings", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/platform/sandbox-driver-settings", map[string]any{"hidden_drivers": []string{}}, bearer(w.adminA)),
		http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/platform/sandbox-driver-settings", map[string]any{"hidden_drivers": []string{"e2b", "e2b"}}, bearer(w.super)),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPut, "/platform/sandbox-driver-settings", map[string]any{"hidden_drivers": []string{"docker"}}, bearer(w.super)),
		http.StatusBadRequest, "INVALID_ARGUMENT")

	// 隐藏 e2b（与未注册的 vercel）。
	r = c.do(http.MethodPut, "/platform/sandbox-driver-settings", map[string]any{"hidden_drivers": []string{"vercel", "e2b"}}, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if got := anyStrings(r.body["hidden_drivers"]); !slices.Equal(got, []string{"e2b", "vercel"}) {
		t.Fatalf("hidden: %v", got)
	}
	if p := auditParams(t, "", "updateSandboxDriverSettings"); len(anyStrings(p["hidden_drivers"])) != 2 || len(anyStrings(p["previous_hidden_drivers"])) != 0 {
		t.Fatalf("audit: %v", p)
	}
	if got := listed(); !slices.Equal(got, []string{"opensandbox"}) {
		t.Fatalf("drivers with e2b hidden: %v", got)
	}
	r = e2b("after")
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	if d := r.body["error"].(map[string]any)["details"].(map[string]any); d["reason"] != "driver_not_offered" || d["field"] != "sandbox.driver" {
		t.Fatalf("details: %v", r.body)
	}
	// 已有目标照常可读、可校验凭据。
	tv := c.do(http.MethodGet, "/targets/"+existing, nil, bearer(w.adminA), h)
	expect(t, tv, http.StatusOK, "")
	if tv.body["sandbox"].(map[string]any)["driver_offered"] != false {
		t.Fatalf("existing target: %v", tv.body)
	}
	expect(t, c.do(http.MethodPut, "/targets/"+existing+"/sandbox-credential", map[string]any{"api_key": "good-key"}, bearer(w.adminA), h), http.StatusOK, "")
	if got := c.do(http.MethodGet, "/targets/"+existing, nil, bearer(w.adminA), h).str("status"); got != "ready" {
		t.Fatalf("an existing target of a hidden driver keeps working: %s", got)
	}

	// 恢复提供。
	expect(t, c.do(http.MethodPut, "/platform/sandbox-driver-settings", map[string]any{"hidden_drivers": []string{}}, bearer(w.super)), http.StatusOK, "")
	expect(t, e2b("again"), http.StatusCreated, "")
}

// TestSandboxTargetSettingsAPI 覆盖目标设置的接口：创建时的默认值与指定值；严格账号校验两种取值下的目标状态（第 121 / 130 /
// 143 项，修改后立即按最近一次校验结果重新判断）；Vercel 专有的项在其他驱动上被拒绝；修改写审计；成员 403、跨租户 404。
func TestSandboxTargetSettingsAPI(t *testing.T) {
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": accountWarningDriver{}})
	create := func(name string, settings map[string]any) response {
		sb := map[string]any{"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:8090", "max_concurrency": 2}
		if settings != nil {
			sb["settings"] = settings
		}
		return c.do(http.MethodPost, "/targets", map[string]any{"name": name, "type": "sandbox", "sandbox": sb}, bearer(w.adminA), h)
	}
	settingsOf := func(r response) map[string]any {
		return r.body["sandbox"].(map[string]any)["settings"].(map[string]any)
	}

	r := create("defaults", nil)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	s := settingsOf(r)
	if s["strict_account_checks"] != false || s["custom_images"] != true || len(s) != 2 {
		t.Fatalf("defaults (vercel-only items omitted): %v", s)
	}
	r = create("vercel-only", map[string]any{"snapshot_retention": 2})
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	if r.body["error"].(map[string]any)["details"].(map[string]any)["field"] != "sandbox.settings" {
		t.Fatalf("details: %v", r.body)
	}
	r = create("strict", map[string]any{"strict_account_checks": true, "custom_images": false})
	expect(t, r, http.StatusCreated, "")
	if s := settingsOf(r); s["strict_account_checks"] != true || s["custom_images"] != false {
		t.Fatalf("created with settings: %v", s)
	}

	// 默认（不严格）：账号提示不影响 ready。
	r = c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": "good-key"}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if chk := r.body["check"].(map[string]any); chk["ok"] != true || !slices.Contains(anyStrings(chk["warnings"]), "daytona_network_tier_unknown") {
		t.Fatalf("lenient check: %v", r.body)
	}
	status := func() (string, map[string]any) {
		r := c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h)
		expect(t, r, http.StatusOK, "")
		return r.str("status"), r.body["sandbox"].(map[string]any)["check"].(map[string]any)
	}
	if st, _ := status(); st != "ready" {
		t.Fatalf("status: %s", st)
	}

	// 开启严格校验：立即 not_ready，原因代码为提示代码。
	r = c.do(http.MethodPatch, "/targets/"+target, map[string]any{"sandbox_settings": map[string]any{"strict_account_checks": true}}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "not_ready" || settingsOf(r)["custom_images"] != true {
		t.Fatalf("strict on: %v", r.body)
	}
	st, chk := status()
	if st != "not_ready" || chk["ok"] != false || !strings.HasPrefix(chk["error"].(string), "daytona_network_tier_unknown: ") ||
		slices.Contains(anyStrings(chk["warnings"]), "daytona_network_tier_unknown") {
		t.Fatalf("strict check: %s %v", st, chk)
	}
	p := auditParams(t, w.tenantA, "updateTarget")
	if p["sandbox_settings"].(map[string]any)["strict_account_checks"] != true ||
		p["previous_sandbox_settings"].(map[string]any)["strict_account_checks"] != false || p["healthy"] != false {
		t.Fatalf("audit: %v", p)
	}
	// 重新校验仍按严格判断；凭据摘要同样显示失败原因。
	r = c.do(http.MethodPost, "/targets/"+target+"/sandbox-credential:verify", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.body["check"].(map[string]any)["ok"] != false {
		t.Fatalf("verify under strict checks: %v", r.body)
	}
	r = c.do(http.MethodGet, "/targets/"+target+"/sandbox-credential", nil, bearer(w.adminA), h)
	if r.body["check"].(map[string]any)["ok"] != false {
		t.Fatalf("credential under strict checks: %v", r.body)
	}

	// 关闭：立即恢复 ready（保存的是驱动的原始结果）。
	r = c.do(http.MethodPatch, "/targets/"+target, map[string]any{"sandbox_settings": map[string]any{"strict_account_checks": false}}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if st, chk := status(); st != "ready" || chk["ok"] != true {
		t.Fatalf("strict off: %s %v", st, chk)
	}

	// Vercel 专有的项、非沙箱目标、成员、跨租户。
	r = c.do(http.MethodPatch, "/targets/"+target, map[string]any{"sandbox_settings": map[string]any{"resource_shape": "reject"}}, bearer(w.adminA), h)
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	if r.body["error"].(map[string]any)["details"].(map[string]any)["field"] != "sandbox_settings" {
		t.Fatalf("details: %v", r.body)
	}
	dr := c.do(http.MethodPost, "/targets", map[string]any{"name": "docker-1", "type": "docker"}, bearer(w.adminA), h)
	expect(t, dr, http.StatusCreated, "")
	expect(t, c.do(http.MethodPatch, "/targets/"+dr.str("id"), map[string]any{"sandbox_settings": map[string]any{"custom_images": false}}, bearer(w.adminA), h),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPatch, "/targets/"+target, map[string]any{"sandbox_settings": map[string]any{"custom_images": false}}, bearer(w.memberA), h),
		http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/targets/"+target, map[string]any{"sandbox_settings": map[string]any{"custom_images": false}}, bearer(w.super), tenantHeader(w.slugB)),
		http.StatusNotFound, "NOT_FOUND")
	if s := settingsOf(c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h)); s["custom_images"] != true {
		t.Fatalf("rejected changes must not apply: %v", s)
	}
}

// TestVercelTargetSwitches 在 Vercel 替身上覆盖第 99、129、130、140 项：快照保留份数与过期时间按设置创建、修改后下一次唤醒
// 改为新设置；规格不符合固定配比时 reject 不调度（NO_CAPACITY）、round_up 向上取整；读不到套餐时严格校验让目标 not_ready；
// 关闭自定义镜像后指定目标创建被拒绝、调度也不选择它，重新开启后正常运行。
func TestVercelTargetSwitches(t *testing.T) {
	p := startCustomImagePlatform(t, func(cfg *config.Server) {
		cfg.Tunnel.EnrollPublicAddr, cfg.Tunnel.HubPublicAddr = "platform.opengent.test:8443", "platform.opengent.test:8444"
	})
	c, w := p.c, p.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	f := verceltest.New(t.TempDir())
	t.Cleanup(f.Close)
	rtID := useDefaultRuntime(t, c, w.super, pushFakeRuntimeImage(t, f))
	runtimeAddr, _ := startFakeRuntimeAgent(t, p.nodePlatform)
	startFakeVercelRuntime(t, p.lifecyclePlatform, f, runtimeAddr)
	driver := &vercel.Driver{
		HTTP: &http.Client{}, Registry: verceltest.Host(f.VCR), RegistryInsecure: true, PollInterval: 20 * time.Millisecond,
		ServerName: "localhost", PurgeWait: 5 * time.Second, Templates: p.built.Targets,
	}
	p.built.Lifecycle.Sandboxes.Drivers["vercel"] = driver
	p.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"vercel": driver})
	p.allowSaaS(t)

	r := c.do(http.MethodPost, "/targets", map[string]any{"name": "vercel", "type": "sandbox", "sandbox": map[string]any{
		"driver": "vercel", "hosting": "saas", "endpoint": "https://api.vercel.com", "max_concurrency": 4, "region": "US East",
		"data_processor": "Vercel Inc.", "acknowledge_data_processing": true, "options": map[string]any{"team_id": f.TeamID, "project_id": f.ProjectID},
		"settings": map[string]any{"snapshot_retention": 3, "snapshot_expiration_days": 7},
	}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	if s := r.body["sandbox"].(map[string]any)["settings"].(map[string]any); s["snapshot_retention"] != float64(3) ||
		s["snapshot_expiration_days"] != float64(7) || s["resource_shape"] != "round_up" {
		t.Fatalf("vercel settings: %v", s)
	}
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE target_sandbox_configs SET endpoint = $1 WHERE target_id = $2`, f.API.URL, target)
		return err
	}))
	patch := func(settings map[string]any) response {
		t.Helper()
		r := c.do(http.MethodPatch, "/targets/"+target, map[string]any{"sandbox_settings": settings}, bearer(w.adminA), h)
		expect(t, r, http.StatusOK, "")
		return r
	}

	// 第 130 项：读不到套餐时默认只提示；严格校验时 not_ready（vercel_plan_unknown），关闭后恢复。
	f.Plan = ""
	r = c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": f.Token}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if chk := r.body["check"].(map[string]any); chk["ok"] != true || !slices.Contains(anyStrings(chk["warnings"]), vercel.WarningPlanUnknown) {
		t.Fatalf("plan unknown: %v", r.body)
	}
	if r := patch(map[string]any{"strict_account_checks": true}); r.str("status") != "not_ready" ||
		!strings.HasPrefix(r.body["sandbox"].(map[string]any)["check"].(map[string]any)["error"].(string), vercel.WarningPlanUnknown) {
		t.Fatalf("strict plan check: %v", r.body)
	}
	if r := patch(map[string]any{"strict_account_checks": false}); r.str("status") != "ready" {
		t.Fatalf("lenient plan check: %v", r.body)
	}
	f.Plan = "pro"
	expect(t, c.do(http.MethodPost, "/targets/"+target+"/sandbox-credential:verify", nil, bearer(w.adminA), h), http.StatusOK, "")

	create := func(name string, extra map[string]any) string {
		t.Helper()
		body := map[string]any{"name": name, "project_id": w.p1}
		for k, v := range extra {
			body[k] = v
		}
		r := c.do(http.MethodPost, "/instances", body, bearer(w.memberA), h)
		expect(t, r, http.StatusAccepted, "")
		return instOf(r)["id"].(string)
	}
	purge := func(id string) {
		t.Helper()
		expect(t, c.do(http.MethodDelete, "/instances/"+id+"?force=true", nil, bearer(w.adminA), h), http.StatusAccepted, "")
		eventually(t, "instance purged", func() bool { return p.instance(w.adminA, id).status == http.StatusNotFound })
	}

	// 第 99 项：按设置创建（保留 3 份、7 天过期）；改回默认后下一次唤醒改为永不过期、1 份。
	id := create("retention", nil)
	require.Equal(t, target, p.waitState(t, id, "running").str("target_id"))
	week := (7 * 24 * time.Hour).Milliseconds()
	sb := f.Get(vercel.SandboxName(id))
	require.NotNil(t, sb)
	require.Equal(t, 3, sb.KeepLast)
	require.Equal(t, week, sb.SnapshotExpiration)
	patch(map[string]any{"snapshot_retention": 1, "snapshot_expiration_days": 0})
	expect(t, c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	p.waitState(t, id, "hibernated")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":wake", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	p.waitState(t, id, "running")
	sb = f.Get(vercel.SandboxName(id))
	require.Equal(t, 1, sb.KeepLast)
	require.Equal(t, int64(0), sb.SnapshotExpiration)
	purge(id)

	// 第 129 项：1 vCPU / 6 GiB 的规格。reject 时不调度（NO_CAPACITY，写明会取整成的资源）；round_up 时取整为 4 vCPU / 8 GB。
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE instance_classes SET memory_bytes = $2 WHERE tenant_id = $1 AND key = 'small-1c2g'`, w.tenantA, int64(6<<30))
		return err
	}))
	patch(map[string]any{"resource_shape": "reject"})
	id = create("reject", map[string]any{"instance_class": "small-1c2g"})
	failed := p.waitState(t, id, "failed")
	if failed.str("status_reason") != "NO_CAPACITY" || !strings.Contains(failed.str("status_message"), "resource shape") ||
		!strings.Contains(failed.str("status_message"), target+" (") || !strings.Contains(failed.str("status_message"), "4 vCPU / 8 GB") {
		t.Fatalf("rejected shape: %v", failed.body)
	}
	if f.Get(vercel.SandboxName(id)) != nil {
		t.Fatal("nothing may be created for a rejected shape")
	}
	patch(map[string]any{"resource_shape": "round_up"})
	id = create("round-up", map[string]any{"instance_class": "small-1c2g"})
	require.Equal(t, target, p.waitState(t, id, "running").str("target_id"))
	if sb := f.Get(vercel.SandboxName(id)); sb.VCPUs != 4 || sb.Memory != 8192 {
		t.Fatalf("rounded up: %d vCPU / %d MB", sb.VCPUs, sb.Memory)
	}
	purge(id)

	// 第 140 项：关闭自定义镜像后，指定目标创建被拒绝，调度也不选择它；重新开启后正常运行。
	ref := p.reg.push(t, tenantRepo(t, w.tenantA, "tools"))
	img, _ := p.seedImage(t, "tools", ref, rtID)
	r = patch(map[string]any{"custom_images": false})
	if r.body["sandbox"].(map[string]any)["capabilities"].(map[string]any)["custom_image"] != false {
		t.Fatalf("capability off: %v", r.body)
	}
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "img-pinned", "project_id": w.p1, "custom_image_id": img, "target_id": target},
		bearer(w.memberA), h)
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	if r.body["error"].(map[string]any)["details"].(map[string]any)["reason"] != "custom_image_unsupported" {
		t.Fatalf("pinned: %v", r.body)
	}
	id = create("img-scheduled", map[string]any{"custom_image_id": img})
	failed = p.waitState(t, id, "failed")
	if failed.str("status_reason") != "NO_CAPACITY" || !strings.Contains(failed.str("status_message"), "custom image") {
		t.Fatalf("scheduled with custom images off: %v", failed.body)
	}
	r = patch(map[string]any{"custom_images": true})
	if r.body["sandbox"].(map[string]any)["capabilities"].(map[string]any)["custom_image"] != true {
		t.Fatalf("capability on: %v", r.body)
	}
	id = create("img-on", map[string]any{"custom_image_id": img, "target_id": target})
	require.Equal(t, target, p.waitState(t, id, "running").str("target_id"))
	purge(id)
}
