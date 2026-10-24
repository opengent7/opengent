//go:build integration

// 沙箱实例的管理开关（D-084，确认事项 106、117、137、145）。
package test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
)

// putSandboxUpgradeApply 设置租户策略 sandbox_upgrade_apply（第 145 项）。
func putSandboxUpgradeApply(c *client, w world, token, value string) response {
	return c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "sandbox_upgrade_apply": value,
	}, bearer(token))
}

// TestSandboxUpgradeApply 覆盖第 145 项：on_rebuild（默认）时运行中实例的 :upgrade 照常重启，沙箱仍运行原镜像，实例接口给出
// sandbox.upgrade_pending；只有租户管理员能改为 auto_rebuild（写审计）；之后有待生效变更的实例下一次唤醒改为受保护的重建
// （重建前快照、审计 reason=sandbox_image_changed），运行中实例的 :upgrade 直接返回重建操作，重建后不再提示；跨租户 404。
// 实例响应的 sandbox.upgrade_apply 在没有待生效变更时也给出生效方式（t3code#56）；改回 on_rebuild 后，所有者自己发起的
// :rebuild（不带参数）让沙箱换到新镜像。
func TestSandboxUpgradeApply(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.ObjectStore = config.ObjectStore{Endpoint: "objects.example.test", Secure: true, Bucket: "snapshots", AccessKey: "ak", SecretKey: "sk", Region: "us-east-1", AddressingStyle: config.AddressingVirtual, PresignTTL: time.Hour}
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	oldImage := fakeDigestImage()
	oldRuntime := useDefaultRuntime(t, c, w.super, oldImage)
	runtimeAddr, _ := startFakeRuntimeAgent(t, lp.nodePlatform)
	platform := &entryRecordingPlatform{
		fakeSandboxPlatform: &fakeSandboxPlatform{t: t, runtime: runtimeAddr, enroll: lp.enrollAddr, hub: lp.hubAddr, dirs: map[string]string{}, running: map[string]context.CancelFunc{}, calls: map[string]int{}},
		ensures:             map[string][]provider.EnsureRequest{},
	}
	lp.built.Lifecycle.Sandboxes.Drivers["opensandbox"] = platform
	lp.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": platform})
	t.Cleanup(func() {
		platform.fakeSandboxPlatform.mu.Lock()
		defer platform.fakeSandboxPlatform.mu.Unlock()
		for _, cancel := range platform.running {
			cancel()
		}
	})
	r := c.do(http.MethodPost, "/targets", map[string]any{"name": "osb", "type": "sandbox", "sandbox": map[string]any{
		"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://opensandbox.test:8090", "max_concurrency": 4,
	}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	expect(t, c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": "good-key"}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/instance-classes", nil, bearer(w.adminA), h), http.StatusOK, "")
	if _, err := platformExec(`UPDATE instance_classes SET allowed_target_types = ARRAY['sandbox'] WHERE tenant_id = $1`, w.tenantA); err != nil {
		t.Fatal(err)
	}
	lastImage := func(id string) string {
		platform.mu.Lock()
		defer platform.mu.Unlock()
		e := platform.ensures[id]
		if len(e) == 0 {
			return ""
		}
		return e[len(e)-1].Image
	}
	upgradePending := func(id string) map[string]any {
		t.Helper()
		g := lp.instance(w.memberA, id)
		expect(t, g, http.StatusOK, "")
		sb, _ := g.body["sandbox"].(map[string]any)
		if sb == nil {
			t.Fatalf("sandbox hints missing: %v", g.body)
		}
		u, _ := sb["upgrade_pending"].(map[string]any)
		return u
	}
	upgradeApply := func(id string) any {
		t.Helper()
		g := lp.instance(w.memberA, id)
		expect(t, g, http.StatusOK, "")
		sb, _ := g.body["sandbox"].(map[string]any)
		return sb["upgrade_apply"]
	}
	waitOp := func(opID string) {
		t.Helper()
		eventually(t, "operation "+opID+" succeeded", func() bool {
			return c.do(http.MethodGet, "/operations/"+opID, nil, bearer(w.memberA), h).str("status") == "succeeded"
		})
	}

	id := sessionInstance(t, lp, "upgrade")
	if u := upgradePending(id); u != nil {
		t.Fatalf("a new sandbox runs its image: %v", u)
	}
	if got := upgradeApply(id); got != "on_rebuild" {
		t.Fatalf("upgrade_apply before any upgrade: %v", got)
	}

	// on_rebuild（默认）：:upgrade 照常重启，沙箱仍是原镜像，提示待重建后生效。
	newImage := fakeDigestImage()
	newRuntime := useDefaultRuntime(t, c, w.super, newImage)
	r = c.do(http.MethodPost, "/instances/"+id+":upgrade", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	op := r.body["operation"].(map[string]any)
	if op["type"] != "restart" {
		t.Fatalf("on_rebuild restarts: %v", op)
	}
	waitOp(op["id"].(string))
	lp.waitState(t, id, "running")
	u := upgradePending(id)
	if u == nil || u["apply"] != "on_rebuild" || u["sandbox_runtime_version_id"] != oldRuntime {
		t.Fatalf("upgrade pending after on_rebuild: %v", u)
	}
	if g := lp.instance(w.memberA, id); g.str("runtime_version_id") != newRuntime {
		t.Fatalf("the instance record has the new runtime: %v", g.body)
	}
	expect(t, c.do(http.MethodGet, "/instances/"+id, nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")

	// 只有租户管理员能修改；取值校验；写审计。
	expect(t, putSandboxUpgradeApply(c, w, w.memberA, "auto_rebuild"), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, putSandboxUpgradeApply(c, w, w.adminA, "always"), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = putSandboxUpgradeApply(c, w, w.adminA, "auto_rebuild")
	expect(t, r, http.StatusOK, "")
	if r.body["security_policy"].(map[string]any)["sandbox_upgrade_apply"] != "auto_rebuild" {
		t.Fatalf("policy: %v", r.body["security_policy"])
	}
	if a := latestAudit(t, "setTenantSecurityPolicy", w.tenantA, "success"); !strings.Contains(a.params, "auto_rebuild") {
		t.Fatalf("policy audit: %+v", a)
	}
	if u := upgradePending(id); u == nil || u["apply"] != "auto_rebuild" {
		t.Fatalf("hint follows the policy: %v", u)
	}
	if got := upgradeApply(id); got != "auto_rebuild" {
		t.Fatalf("upgrade_apply follows the policy: %v", got)
	}

	// auto_rebuild：下一次唤醒改为受保护的重建。
	expect(t, c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "hibernated")
	r = c.do(http.MethodPost, "/instances/"+id+":wake", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	op = r.body["operation"].(map[string]any)
	if op["type"] != "rebuild" {
		t.Fatalf("auto_rebuild rebuilds on wake: %v", op)
	}
	waitOp(op["id"].(string))
	lp.waitState(t, id, "running")
	if u := upgradePending(id); u != nil {
		t.Fatalf("the rebuilt sandbox runs the new image: %v", u)
	}
	if got := lastImage(id); got != newImage {
		t.Fatalf("rebuilt with %s, want %s", got, newImage)
	}
	if a := latestAudit(t, "rebuildInstance", id, "success"); !strings.Contains(a.params, "sandbox_image_changed") {
		t.Fatalf("rebuild audit: %+v", a)
	}
	assertCount(t, `SELECT count(*) FROM snapshots WHERE instance_id = $1 AND type = 'pre_rebuild'`, id, 1)

	// 已是新镜像：再次休眠与唤醒是普通唤醒。
	expect(t, c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "hibernated")
	r = c.do(http.MethodPost, "/instances/"+id+":wake", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	if typ := r.body["operation"].(map[string]any)["type"]; typ != "wake" {
		t.Fatalf("an up-to-date sandbox wakes normally: %v", typ)
	}
	lp.waitState(t, id, "running")

	// auto_rebuild 时运行中实例的 :upgrade 直接返回重建操作。
	thirdImage := fakeDigestImage()
	thirdRuntime := useDefaultRuntime(t, c, w.super, thirdImage)
	r = c.do(http.MethodPost, "/instances/"+id+":upgrade", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	op = r.body["operation"].(map[string]any)
	if op["type"] != "rebuild" {
		t.Fatalf("auto_rebuild upgrade rebuilds: %v", op)
	}
	waitOp(op["id"].(string))
	lp.waitState(t, id, "running")
	if g := lp.instance(w.memberA, id); g.str("runtime_version_id") != thirdRuntime || lastImage(id) != thirdImage {
		t.Fatalf("after the upgrade rebuild: %v (%s)", g.body, lastImage(id))
	}
	if u := upgradePending(id); u != nil {
		t.Fatalf("no pending upgrade after the rebuild: %v", u)
	}
	if a := latestAudit(t, "upgradeInstance", id, "success"); !strings.Contains(a.params, `"rebuild": true`) && !strings.Contains(a.params, `"rebuild":true`) {
		t.Fatalf("upgrade audit marks the rebuild: %+v", a)
	}
	if got := upgradeApply(id); got != "auto_rebuild" {
		t.Fatalf("upgrade_apply without a pending change: %v", got)
	}

	// on_rebuild：所有者自己发起 :rebuild（不带参数，运行中的实例先做重建前快照）后沙箱换到新镜像；其他租户 404。
	expect(t, putSandboxUpgradeApply(c, w, w.adminA, "on_rebuild"), http.StatusOK, "")
	fourthImage := fakeDigestImage()
	fourthRuntime := useDefaultRuntime(t, c, w.super, fourthImage)
	r = c.do(http.MethodPost, "/instances/"+id+":upgrade", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	if op = r.body["operation"].(map[string]any); op["type"] != "restart" {
		t.Fatalf("on_rebuild upgrade restarts: %v", op)
	}
	waitOp(op["id"].(string))
	lp.waitState(t, id, "running")
	if u := upgradePending(id); u == nil || u["apply"] != "on_rebuild" || upgradeApply(id) != "on_rebuild" {
		t.Fatalf("pending until rebuild: %v", u)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+id+":rebuild", nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	r = c.do(http.MethodPost, "/instances/"+id+":rebuild", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	if op = r.body["operation"].(map[string]any); op["type"] != "rebuild" {
		t.Fatalf("owner rebuild: %v", op)
	}
	waitOp(op["id"].(string))
	lp.waitState(t, id, "running")
	if g := lp.instance(w.memberA, id); g.str("runtime_version_id") != fourthRuntime || lastImage(id) != fourthImage {
		t.Fatalf("after the owner rebuild: %v (%s)", g.body, lastImage(id))
	}
	if u := upgradePending(id); u != nil || upgradeApply(id) != "on_rebuild" {
		t.Fatalf("no pending upgrade after the owner rebuild: %v", u)
	}
	assertCount(t, `SELECT count(*) FROM snapshots WHERE instance_id = $1 AND type = 'pre_rebuild'`, id, 3)
}

// TestSandboxSessionRestartNotifications 覆盖第 137 项：平台设置只有超级管理员能读写（取值校验、写审计）；提前提醒在强制
// 时间前的窗口内给所有者发一次（实例警告 platform_session_restart_soon、站内通知、审计），同一次运行不重复；打开"通知租户
// 管理员"后强制重启同时通知租户管理员。
func TestSandboxSessionRestartNotifications(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	ctx := context.Background()

	expect(t, c.do(http.MethodGet, "/platform/sandbox-instance-settings", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	r := c.do(http.MethodGet, "/platform/sandbox-instance-settings", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.body["session_restart_notify_tenant_admins"] != false || r.body["session_restart_warning_minutes"] != float64(0) || r.body["egress_reapply_on_startup"] != false {
		t.Fatalf("defaults: %v", r.body)
	}
	expect(t, c.do(http.MethodPatch, "/platform/sandbox-instance-settings", map[string]any{"session_restart_warning_minutes": 15}, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/platform/sandbox-instance-settings", map[string]any{"session_restart_warning_minutes": 241}, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.do(http.MethodPatch, "/platform/sandbox-instance-settings", map[string]any{"session_restart_warning_minutes": 15, "session_restart_notify_tenant_admins": true}, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.body["session_restart_warning_minutes"] != float64(15) || r.body["session_restart_notify_tenant_admins"] != true || r.body["egress_reapply_on_startup"] != false {
		t.Fatalf("updated: %v", r.body)
	}
	t.Cleanup(func() {
		c.do(http.MethodPatch, "/platform/sandbox-instance-settings", map[string]any{"session_restart_warning_minutes": 0, "session_restart_notify_tenant_admins": false}, bearer(w.super))
	})
	if a := latestAudit(t, "updateSandboxInstanceSettings", "sandbox_instance", "success"); !strings.Contains(a.params, "session_restart_warning_minutes") {
		t.Fatalf("settings audit: %+v", a)
	}

	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	runtimeAddr, rt := startFakeRuntimeAgent(t, lp.nodePlatform)
	f := newFakeSessionPlatform(t, lp, runtimeAddr)
	sessionTarget(t, lp, f, "e2b", map[string]any{"name": "e2b", "type": "sandbox", "sandbox": map[string]any{
		"driver": "e2b", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:3000", "max_concurrency": 2,
	}})
	id := sessionInstance(t, lp, "busy")
	rt.activity.Store(&runtimeagent.Activity{Known: true, ActiveRuns: 1})
	sweep := lp.built.SandboxSessions
	if err := sweep.SweepSessions(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	deadline := f.deadline(id)
	if deadline.IsZero() {
		t.Fatal("no session deadline")
	}
	forced := deadline.Add(-5 * time.Minute)
	warnings := `SELECT count(*) FROM instance_events WHERE instance_id = $1 AND type = 'instance.warning' AND data->>'code' = 'platform_session_restart_soon'`

	// 提醒窗口之前不提醒。
	if err := sweep.SweepSessions(ctx, forced.Add(-16*time.Minute)); err != nil {
		t.Fatal(err)
	}
	assertCount(t, warnings, id, 0)
	// 进入窗口：提醒所有者一次。
	if err := sweep.SweepSessions(ctx, forced.Add(-15*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := sweep.SweepSessions(ctx, forced.Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	assertCount(t, warnings, id, 1)
	assertCount(t, `SELECT count(*) FROM notifications WHERE type = 'instance.platform_session_restart_soon' AND data->>'instance_id' = $1`, id, 1)
	assertCount(t, `SELECT count(*) FROM audit_logs WHERE action = 'warnInstanceRestart' AND resource_id = $1`, id, 1)
	if lp.instance(w.adminA, id).str("state") != "running" {
		t.Fatal("the warning does not restart the instance")
	}

	// 强制重启：所有者与租户管理员都收到通知。
	if err := sweep.SweepSessions(ctx, forced.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	assertCount(t, `SELECT count(*) FROM instance_events WHERE instance_id = $1 AND type = 'instance.warning' AND data->>'code' = 'platform_session_limit'`, id, 1)
	admins := countRows(t, `SELECT count(*) FROM memberships m JOIN users u ON u.id = m.user_id WHERE m.tenant_id = $1 AND m.role = 'tenant_admin' AND m.status = 'active' AND u.status = 'active' AND u.kind = 'human'`, w.tenantA)
	if admins == 0 {
		t.Fatal("the tenant has no admins")
	}
	assertCount(t, `SELECT count(*) FROM notifications WHERE type = 'instance.platform_session_limit' AND data->>'instance_id' = $1`, id, admins+1)
	r = c.do(http.MethodGet, "/me/notifications", nil, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	found := false
	for _, it := range r.body["items"].([]any) {
		found = found || it.(map[string]any)["type"] == "instance.platform_session_limit"
	}
	if !found {
		t.Fatalf("tenant admin notification: %v", r.body)
	}
	lp.waitState(t, id, "running")
}

// reapplyDriver 是能重新下发 tunnel 方式出站规则的假沙箱驱动（第 106 项）：运行中的沙箱记录下发的平台地址，没有运行的返回
// ErrNoRunningSandbox。
type reapplyDriver struct {
	*fakeSandboxPlatform
	rmu     sync.Mutex
	applied map[string][]string
}

var _ sandbox.TunnelEgressReapplier = (*reapplyDriver)(nil)

func (d *reapplyDriver) ReapplyTunnelEgress(_ context.Context, t sandbox.Target, inst provider.Instance, platform []string) error {
	if t.APIKey != "good-key" {
		return sandbox.ErrEgressReapplyUnsupported
	}
	d.fakeSandboxPlatform.mu.Lock()
	_, running := d.running[inst.ID]
	d.fakeSandboxPlatform.mu.Unlock()
	if !running {
		return sandbox.ErrNoRunningSandbox
	}
	d.rmu.Lock()
	defer d.rmu.Unlock()
	d.applied[inst.ID] = platform
	return nil
}

// TestSandboxEgressReapply 覆盖第 106 项：租户管理员对沙箱目标重新下发出站规则，运行中的实例为 applied、休眠的为
// not_running（逐个返回、写审计）；成员 403、其他租户 404；驱动不支持时全部 unsupported；平台设置
// egress_reapply_on_startup 打开时启动处理对 tunnel 目标执行一次并写系统审计，关闭时不执行。
func TestSandboxEgressReapply(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	runtimeAddr, _ := startFakeRuntimeAgent(t, lp.nodePlatform)
	base := &fakeSandboxPlatform{t: t, runtime: runtimeAddr, enroll: lp.enrollAddr, hub: lp.hubAddr, dirs: map[string]string{}, running: map[string]context.CancelFunc{}, calls: map[string]int{}}
	d := &reapplyDriver{fakeSandboxPlatform: base, applied: map[string][]string{}}
	lp.built.Lifecycle.Sandboxes.Drivers["opensandbox"] = d
	lp.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": d})
	t.Cleanup(func() {
		base.mu.Lock()
		defer base.mu.Unlock()
		for _, cancel := range base.running {
			cancel()
		}
	})
	r := c.do(http.MethodPost, "/targets", map[string]any{"name": "osb", "type": "sandbox", "sandbox": map[string]any{
		"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://opensandbox.test:8090", "max_concurrency": 4,
	}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	expect(t, c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": "good-key"}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/instance-classes", nil, bearer(w.adminA), h), http.StatusOK, "")
	if _, err := platformExec(`UPDATE instance_classes SET allowed_target_types = ARRAY['sandbox'] WHERE tenant_id = $1`, w.tenantA); err != nil {
		t.Fatal(err)
	}
	running := sessionInstance(t, lp, "running")
	sleeping := sessionInstance(t, lp, "sleeping")
	expect(t, c.do(http.MethodPost, "/instances/"+sleeping+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, sleeping, "hibernated")

	reapply := func(token string, hdr opt) response {
		return c.do(http.MethodPost, "/targets/"+target+":reapply-egress", nil, bearer(token), hdr)
	}
	expect(t, reapply(w.memberA, h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, reapply(w.super, tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND") // 其他租户（有管理权限）看不到该目标
	r = reapply(w.adminA, h)
	expect(t, r, http.StatusOK, "")
	statuses := map[string]string{}
	for _, it := range r.body["items"].([]any) {
		m := it.(map[string]any)
		statuses[m["instance_id"].(string)] = m["status"].(string)
	}
	if r.body["supported"] != true || statuses[running] != "applied" || statuses[sleeping] != "not_running" || len(statuses) != 2 {
		t.Fatalf("reapply results: %v", r.body)
	}
	d.rmu.Lock()
	addrs := d.applied[running]
	d.rmu.Unlock()
	if len(addrs) == 0 {
		t.Fatal("the platform addresses of the instance's entry are applied")
	}
	if a := latestAudit(t, "reapplyTargetSandboxEgress", target, "success"); !strings.Contains(a.params, running) || !strings.Contains(a.params, "manual") {
		t.Fatalf("reapply audit: %+v", a)
	}

	// 驱动不支持：全部 unsupported（需要重建）。
	lp.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": base})
	r = reapply(w.adminA, h)
	expect(t, r, http.StatusOK, "")
	if r.body["supported"] != false {
		t.Fatalf("unsupported driver: %v", r.body)
	}
	for _, it := range r.body["items"].([]any) {
		if it.(map[string]any)["status"] != "unsupported" {
			t.Fatalf("unsupported driver: %v", r.body)
		}
	}
	lp.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": d})

	// 启动时的自动处理：默认关闭时不执行；打开后对 tunnel 目标执行一次，写系统审计。
	before := auditCount(t, "reapplyTargetSandboxEgress", target, "success")
	if err := lp.built.Targets.ReapplyEgressOnStartup(ctx); err != nil {
		t.Fatal(err)
	}
	if got := auditCount(t, "reapplyTargetSandboxEgress", target, "success"); got != before {
		t.Fatalf("startup pass is off by default: %d → %d", before, got)
	}
	expect(t, c.do(http.MethodPatch, "/platform/sandbox-instance-settings", map[string]any{"egress_reapply_on_startup": true}, bearer(w.super)), http.StatusOK, "")
	t.Cleanup(func() {
		c.do(http.MethodPatch, "/platform/sandbox-instance-settings", map[string]any{"egress_reapply_on_startup": false}, bearer(w.super))
	})
	d.rmu.Lock()
	d.applied = map[string][]string{}
	d.rmu.Unlock()
	if err := lp.built.Targets.ReapplyEgressOnStartup(ctx); err != nil {
		t.Fatal(err)
	}
	if got := auditCount(t, "reapplyTargetSandboxEgress", target, "success"); got != before+1 {
		t.Fatalf("startup pass audits once per target: %d → %d", before, got)
	}
	if a := latestAudit(t, "reapplyTargetSandboxEgress", target, "success"); !strings.Contains(a.params, "startup") {
		t.Fatalf("startup audit: %+v", a)
	}
	d.rmu.Lock()
	_, ok := d.applied[running]
	d.rmu.Unlock()
	if !ok {
		t.Fatal("the startup pass applies the rules to running sandboxes")
	}

	// 出站方式为 platform 的目标由同步任务调和。
	if _, err := platformExec(`UPDATE target_sandbox_configs SET egress_mode = 'platform' WHERE target_id = $1`, target); err != nil {
		t.Fatal(err)
	}
	expect(t, reapply(w.adminA, h), http.StatusConflict, "INVALID_STATE")
	if _, err := platformExec(`UPDATE target_sandbox_configs SET egress_mode = 'tunnel' WHERE target_id = $1`, target); err != nil {
		t.Fatal(err)
	}
}
