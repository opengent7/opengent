//go:build integration

package test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/service"
)

// platformEgressDriver 是支持原生出站策略的假沙箱驱动（M7-6）：在 fakeSandboxPlatform（真实的实例主动隧道）之上记录 Ensure
// 带来的策略与 ApplyEgress 的调用，可以让完整策略或全部下发失败。
type platformEgressDriver struct {
	*fakeSandboxPlatform
	emu      sync.Mutex
	spec     provider.EgressSpec
	ensured  []*provider.NativeEgress
	applied  []provider.NativeEgress
	failFull bool // 非最小策略下发失败
	failAll  bool // 全部下发失败
}

var (
	_ sandbox.Driver        = (*platformEgressDriver)(nil)
	_ sandbox.EgressApplier = (*platformEgressDriver)(nil)
)

func newPlatformEgressDriver(_ *testing.T, base *fakeSandboxPlatform) *platformEgressDriver {
	return &platformEgressDriver{fakeSandboxPlatform: base, spec: provider.EgressSpec{
		Domains: true, Wildcards: true, DomainPorts: []uint16{80, 443}, PlainHTTP: true, DenyCIDRs: true, PrivateDenied: true, OpenResolver: true,
	}}
}

func (d *platformEgressDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{Persistence: provider.PersistencePause, Hibernate: provider.HibernatePause, Hosting: provider.HostingSelfHosted, UserIsolation: true}
}

func (d *platformEgressDriver) Check(_ context.Context, t sandbox.Target) provider.SandboxCheck {
	return provider.SandboxCheck{Reachable: true, Authorized: t.APIKey == "good-key"}
}

func (d *platformEgressDriver) Ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) error {
	d.emu.Lock()
	d.ensured = append(d.ensured, r.Egress)
	d.emu.Unlock()
	if d.fakeSandboxPlatform == nil {
		return nil
	}
	return d.fakeSandboxPlatform.Ensure(ctx, t, r)
}

func (d *platformEgressDriver) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	if d.fakeSandboxPlatform == nil {
		return nil
	}
	return d.fakeSandboxPlatform.Stop(ctx, t, r)
}

func (d *platformEgressDriver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	if d.fakeSandboxPlatform == nil {
		return nil
	}
	return d.fakeSandboxPlatform.Delete(ctx, t, r)
}

func (d *platformEgressDriver) PlatformEgressEnabled() bool { return true }

func (d *platformEgressDriver) EgressSpec() provider.EgressSpec {
	d.emu.Lock()
	defer d.emu.Unlock()
	return d.spec
}

func (d *platformEgressDriver) ApplyEgress(_ context.Context, _ sandbox.Target, _ provider.Instance, p provider.NativeEgress) error {
	d.emu.Lock()
	defer d.emu.Unlock()
	if d.failAll || (d.failFull && !p.Minimal) {
		return errors.New("platform network API unavailable")
	}
	d.applied = append(d.applied, p)
	return nil
}

func (d *platformEgressDriver) set(fn func(d *platformEgressDriver)) {
	d.emu.Lock()
	defer d.emu.Unlock()
	fn(d)
}

func (d *platformEgressDriver) lastApplied() (provider.NativeEgress, int) {
	d.emu.Lock()
	defer d.emu.Unlock()
	if len(d.applied) == 0 {
		return provider.NativeEgress{}, 0
	}
	return d.applied[len(d.applied)-1], len(d.applied)
}

func (d *platformEgressDriver) lastEnsured() (*provider.NativeEgress, int) {
	d.emu.Lock()
	defer d.emu.Unlock()
	if len(d.ensured) == 0 {
		return nil, 0
	}
	return d.ensured[len(d.ensured)-1], len(d.ensured)
}

// TestSandboxEgressModeAPI 覆盖 M7-6 的接口：驱动与目标列出支持的出站方式；翻译预览（租户级 + 项目级规则、损失、红线）；
// 改为 platform 需要确认损失、只对支持的驱动开放、租户规则不能翻译时拒绝；权限、跨租户 404 与审计。
func TestSandboxEgressModeAPI(t *testing.T) {
	c, built := newNodeClientWith(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	egressDriver := newPlatformEgressDriver(t, nil)
	built.Lifecycle.Sandboxes.Drivers["e2b"] = egressDriver
	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": fakeSandboxDriver{}, "e2b": egressDriver})

	r := c.do(http.MethodGet, "/sandbox-drivers", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	modes := map[string][]any{}
	for _, it := range r.body["items"].([]any) {
		m := it.(map[string]any)
		modes[m["driver"].(string)] = m["egress_modes"].([]any)
	}
	if !slices.Equal(modes["e2b"], []any{"tunnel", "platform"}) || !slices.Equal(modes["opensandbox"], []any{"tunnel"}) {
		t.Fatalf("driver egress modes: %v", modes)
	}

	create := func(name, driver string) string {
		r := c.do(http.MethodPost, "/targets", map[string]any{"name": name, "type": "sandbox", "sandbox": map[string]any{
			"driver": driver, "hosting": "self-hosted", "endpoint": "http://10.0.0.5:3000", "max_concurrency": 2,
		}}, bearer(w.adminA), h)
		expect(t, r, http.StatusCreated, "")
		sb := r.body["sandbox"].(map[string]any)
		if sb["egress_mode"] != "tunnel" || sb["egress_pending"] != float64(0) || sb["capabilities"].(map[string]any)["egress"] != "tunnel" {
			t.Fatalf("new target egress: %v", sb)
		}
		return r.str("id")
	}
	e2bTarget, osbTarget := create("e2b", "e2b"), create("osb", "opensandbox")

	// 规则：租户级放行 SSH 端口（平台按域名只认 80 / 443，丢弃）、项目级放行一个域名。
	expect(t, c.do(http.MethodPost, "/egress-rules", map[string]any{"domain": "git.example.com", "ports": []int{22}, "action": "allow"}, bearer(w.adminA), h), http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/egress-rules", map[string]any{"project_id": w.p1, "domain": "api.p1.example.com", "action": "allow"}, bearer(w.adminA), h), http.StatusCreated, "")

	preview := func(target, project string, token string, header opt) response {
		path := "/targets/" + target + "/egress-translation"
		if project != "" {
			path += "?project_id=" + project
		}
		return c.do(http.MethodGet, path, nil, bearer(token), header)
	}
	r = preview(e2bTarget, "", w.adminA, h)
	expect(t, r, http.StatusOK, "")
	if r.body["supported"] != true || r.body["egress_mode"] != "tunnel" || r.body["error"] != nil {
		t.Fatalf("preview: %v", r.body)
	}
	allow := r.body["allow_domains"].([]any)
	if !slices.Contains(allow, any("github.com")) || slices.Contains(allow, any("api.p1.example.com")) || slices.Contains(allow, any("git.example.com")) {
		t.Fatalf("tenant-level allow domains: %v", allow)
	}
	losses := map[string]map[string]any{}
	for _, l := range r.body["losses"].([]any) {
		m := l.(map[string]any)
		losses[m["code"].(string)] = m
	}
	if l := losses["port_unreachable"]; l == nil || l["dropped"] != true || !slices.Contains(l["rules"].([]any), any("git.example.com:22")) {
		t.Fatalf("losses: %v", losses)
	}
	if losses["dns_resolver_open"] == nil {
		t.Fatalf("the open resolver must be reported: %v", losses)
	}
	r = preview(e2bTarget, w.p1, w.adminA, h)
	expect(t, r, http.StatusOK, "")
	if !slices.Contains(r.body["allow_domains"].([]any), any("api.p1.example.com")) {
		t.Fatalf("project rules in the preview: %v", r.body["allow_domains"])
	}
	expect(t, preview(e2bTarget, "prj_missing", w.adminA, h), http.StatusNotFound, "NOT_FOUND")
	r = preview(osbTarget, "", w.adminA, h)
	expect(t, r, http.StatusOK, "")
	if r.body["supported"] != false || len(r.body["allow_domains"].([]any)) != 0 {
		t.Fatalf("unsupported driver preview: %v", r.body)
	}
	expect(t, preview(e2bTarget, "", w.memberA, h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, preview(e2bTarget, "", w.super, tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")

	patch := func(target string, body map[string]any, token string, header opt) response {
		return c.do(http.MethodPatch, "/targets/"+target, body, bearer(token), header)
	}
	r = patch(e2bTarget, map[string]any{"egress_mode": "platform"}, w.adminA, h)
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	if r.body["error"].(map[string]any)["details"].(map[string]any)["field"] != "acknowledge_egress_losses" {
		t.Fatalf("missing acknowledgement: %v", r.body)
	}
	expect(t, patch(e2bTarget, map[string]any{"egress_mode": "direct", "acknowledge_egress_losses": true}, w.adminA, h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, patch(e2bTarget, map[string]any{"egress_mode": "platform", "acknowledge_egress_losses": true}, w.memberA, h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, patch(e2bTarget, map[string]any{"egress_mode": "platform", "acknowledge_egress_losses": true}, w.super, tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	r = patch(osbTarget, map[string]any{"egress_mode": "platform", "acknowledge_egress_losses": true}, w.adminA, h)
	expect(t, r, http.StatusConflict, "INVALID_STATE")
	if r.body["error"].(map[string]any)["details"].(map[string]any)["reason"] != "egress_platform_unsupported" {
		t.Fatalf("unsupported driver: %v", r.body)
	}
	r = c.do(http.MethodPost, "/targets", map[string]any{"name": "docker", "type": "docker"}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	expect(t, patch(r.str("id"), map[string]any{"egress_mode": "platform", "acknowledge_egress_losses": true}, w.adminA, h), http.StatusBadRequest, "INVALID_ARGUMENT")

	r = patch(e2bTarget, map[string]any{"egress_mode": "platform", "acknowledge_egress_losses": true}, w.adminA, h)
	expect(t, r, http.StatusOK, "")
	sb := r.body["sandbox"].(map[string]any)
	if sb["egress_mode"] != "platform" || sb["capabilities"].(map[string]any)["egress"] != "platform" {
		t.Fatalf("after switching: %v", sb)
	}
	var audits int
	if err := platformRow(`SELECT count(*) FROM audit_logs WHERE action = 'updateTarget' AND resource_id = $1 AND params_digest->>'egress_mode' = 'platform'`, e2bTarget).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("audit of the switch: %d", audits)
	}
	expect(t, patch(e2bTarget, map[string]any{"egress_mode": "tunnel"}, w.adminA, h), http.StatusOK, "")

	// 租户规则超过平台上限：不能切换，预览给出原因。
	egressDriver.set(func(d *platformEgressDriver) { d.spec.MaxRules = 3 })
	r = preview(e2bTarget, "", w.adminA, h)
	expect(t, r, http.StatusOK, "")
	if r.body["error"] != "egress_policy_too_large" || r.body["max_rules"] != float64(3) {
		t.Fatalf("too large preview: %v", r.body)
	}
	r = patch(e2bTarget, map[string]any{"egress_mode": "platform", "acknowledge_egress_losses": true}, w.adminA, h)
	expect(t, r, http.StatusConflict, "INVALID_STATE")
	if r.body["error"].(map[string]any)["details"].(map[string]any)["reason"] != "egress_policy_too_large" {
		t.Fatalf("too large switch: %v", r.body)
	}
	// 平台不能保证红线：同样拒绝。
	egressDriver.set(func(d *platformEgressDriver) { d.spec = provider.EgressSpec{Domains: true, DenyCIDRs: true} })
	r = patch(e2bTarget, map[string]any{"egress_mode": "platform", "acknowledge_egress_losses": true}, w.adminA, h)
	expect(t, r, http.StatusConflict, "INVALID_STATE")
	if r.body["error"].(map[string]any)["details"].(map[string]any)["reason"] != "egress_red_line_unenforceable" {
		t.Fatalf("red line switch: %v", r.body)
	}
}

// TestSandboxPlatformEgressSync 覆盖 M7-6 的下发与失败收紧：tunnel 实例切到 platform 后由同步任务下发；规则变更后摘要不同才
// 重新下发（幂等）；收紧失败 60 秒内重试，到期后回退到只放行平台地址（实例警告、审计、通知），恢复后重新下发；最小策略也
// 失败则停止实例；再次启动时策略随 Ensure 下发并注入 OPENGENT_EGRESS_MODE；改回 tunnel 后收回并删除记录。
func TestSandboxPlatformEgressSync(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	// 由测试直接驱动同步（控制时间）；后台的周期任务不运行。
	lp.built.Lifecycle.Controller.SetEgressSyncer(noopEgressSyncer{})
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	runtimeAddr, _ := startFakeRuntimeAgent(t, lp.nodePlatform)
	base := &fakeSandboxPlatform{t: t, runtime: runtimeAddr, enroll: lp.enrollAddr, hub: lp.hubAddr, dirs: map[string]string{}, running: map[string]context.CancelFunc{}, calls: map[string]int{}}
	d := newPlatformEgressDriver(t, base)
	lp.built.Lifecycle.Sandboxes.Drivers["e2b"] = d
	lp.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"e2b": d})
	t.Cleanup(func() {
		base.mu.Lock()
		defer base.mu.Unlock()
		for _, cancel := range base.running {
			cancel()
		}
	})
	r := c.do(http.MethodPost, "/targets", map[string]any{"name": "e2b", "type": "sandbox", "sandbox": map[string]any{
		"driver": "e2b", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:3000", "max_concurrency": 5,
	}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	expect(t, c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": "good-key"}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/instance-classes", nil, bearer(w.adminA), h), http.StatusOK, "")
	if _, err := platformExec(`UPDATE instance_classes SET allowed_target_types = ARRAY['sandbox'] WHERE tenant_id = $1`, w.tenantA); err != nil {
		t.Fatal(err)
	}
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "egress", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	if pol, n := d.lastEnsured(); n != 1 || pol != nil {
		t.Fatalf("a tunnel target starts without a native policy: %v", pol)
	}
	base.mu.Lock()
	if base.env[service.EnvEgressMode] != "" {
		t.Fatalf("tunnel env: %v", base.env)
	}
	base.mu.Unlock()

	sync := func(at time.Time) time.Duration {
		t.Helper()
		retry, err := lp.built.Egress.SyncEgressRetry(ctx, at)
		if err != nil {
			t.Fatal(err)
		}
		return retry
	}
	now := time.Now()
	// tunnel 目标上没有记录的实例不同步。
	sync(now)
	if _, n := d.lastApplied(); n != 0 {
		t.Fatalf("tunnel instances must not get native policies: %d", n)
	}

	expect(t, c.do(http.MethodPatch, "/targets/"+target, map[string]any{"egress_mode": "platform", "acknowledge_egress_losses": true}, bearer(w.adminA), h), http.StatusOK, "")
	sync(now)
	pol, n := d.lastApplied()
	if n != 1 || !slices.Contains(pol.AllowDomains, "github.com") || len(pol.Platform) == 0 || pol.Minimal {
		t.Fatalf("first platform policy: %+v (%d)", pol, n)
	}
	sync(now)
	if _, n := d.lastApplied(); n != 1 {
		t.Fatalf("an unchanged policy must not be applied again: %d", n)
	}

	// 放宽：新增规则后下发。
	r = c.do(http.MethodPost, "/egress-rules", map[string]any{"project_id": w.p1, "domain": "api.p1.example.com", "action": "allow"}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	rule := r.str("id")
	sync(now)
	if pol, n = d.lastApplied(); n != 2 || !slices.Contains(pol.AllowDomains, "api.p1.example.com") {
		t.Fatalf("widened policy: %+v (%d)", pol, n)
	}

	// 收紧失败：60 秒内要求 10 秒后重试，到期后回退到最小策略。
	d.set(func(d *platformEgressDriver) { d.failFull = true })
	expect(t, c.do(http.MethodDelete, "/egress-rules/"+rule, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	t0 := time.Now()
	if retry := sync(t0); retry != service.PlatformEgressRetryInterval {
		t.Fatalf("retry after a failed tightening: %v", retry)
	}
	if v := c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h).body["sandbox"].(map[string]any); v["egress_pending"] != float64(1) {
		t.Fatalf("pending instances: %v", v["egress_pending"])
	}
	if retry := sync(t0.Add(30 * time.Second)); retry != service.PlatformEgressRetryInterval {
		t.Fatalf("retry within the deadline: %v", retry)
	}
	if retry := sync(t0.Add(61 * time.Second)); retry != 0 {
		t.Fatalf("no retry after falling back: %v", retry)
	}
	if pol, n = d.lastApplied(); n != 3 || !pol.Minimal || len(pol.AllowDomains) != 0 {
		t.Fatalf("fallback policy: %+v (%d)", pol, n)
	}
	assertCount(t, `SELECT count(*) FROM instance_events WHERE instance_id = $1 AND type = 'instance.warning' AND data->>'code' = 'egress_policy_fallback'`, id, 1)
	assertCount(t, `SELECT count(*) FROM audit_logs WHERE action = 'fallbackPlatformEgress' AND resource_id = $1`, id, 1)
	admins := countRows(t, `SELECT count(*) FROM memberships WHERE tenant_id = $1 AND role = 'tenant_admin' AND status = 'active'`, w.tenantA)
	assertCount(t, `SELECT count(*) FROM notifications WHERE type = 'instance.egress_policy_fallback' AND data->>'instance_id' = $1`, id, admins)
	// 警告保存在实例上（确认事项 117），所有者与管理员都能读到；跨租户 404。
	egressWarning := func(token string) map[string]any {
		t.Helper()
		g := lp.instance(token, id)
		expect(t, g, http.StatusOK, "")
		warning, _ := g.body["egress_warning"].(map[string]any)
		return warning
	}
	if ew := egressWarning(w.memberA); ew == nil || ew["code"] != "egress_policy_fallback" || ew["reason"] != "tighten_timeout" ||
		ew["target_id"] != target || ew["occurred_at"] == nil {
		t.Fatalf("egress warning after fallback: %v", ew)
	}
	if ew := egressWarning(w.adminA); ew == nil {
		t.Fatal("admins see the egress warning")
	}
	expect(t, c.do(http.MethodGet, "/instances/"+id, nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")

	// 平台恢复：目标策略（已不含删除的规则）重新下发。
	d.set(func(d *platformEgressDriver) { d.failFull = false })
	sync(t0.Add(70 * time.Second))
	if pol, n = d.lastApplied(); n != 4 || pol.Minimal || slices.Contains(pol.AllowDomains, "api.p1.example.com") {
		t.Fatalf("recovered policy: %+v (%d)", pol, n)
	}
	if ew := egressWarning(w.memberA); ew != nil {
		t.Fatalf("the warning is cleared once the policy applies: %v", ew)
	}

	// 最小策略也失败：停止实例。
	d.set(func(d *platformEgressDriver) { d.failAll = true })
	expect(t, c.do(http.MethodPut, "/egress-presets/git_hosting", map[string]any{"enabled": false}, bearer(w.adminA), h), http.StatusOK, "")
	t1 := time.Now().Add(2 * time.Minute)
	if retry := sync(t1); retry == 0 {
		t.Fatal("a failed tightening must be retried")
	}
	sync(t1.Add(61 * time.Second))
	lp.waitState(t, id, "stopped")
	assertCount(t, `SELECT count(*) FROM instance_events WHERE instance_id = $1 AND type = 'instance.warning' AND data->>'code' = 'egress_policy_unenforced'`, id, 1)
	assertCount(t, `SELECT count(*) FROM audit_logs WHERE action = 'stopInstance' AND resource_id = $1 AND params_digest->>'reason' = 'egress_policy_unenforced'`, id, 1)
	assertCount(t, `SELECT count(*) FROM notifications WHERE type = 'instance.egress_policy_unenforced' AND data->>'instance_id' = $1`, id, admins+1)
	if ew := egressWarning(w.memberA); ew == nil || ew["code"] != "egress_policy_unenforced" || ew["reason"] != "minimal_policy_failed" {
		t.Fatalf("egress warning after the stop: %v", ew)
	}

	// 再次启动：策略随 Ensure 下发（不含停用的预设），实例环境带 OPENGENT_EGRESS_MODE=platform，并记录为已下发。
	d.set(func(d *platformEgressDriver) { d.failAll = false })
	expect(t, c.do(http.MethodPost, "/instances/"+id+":start", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "running")
	ensured, _ := d.lastEnsured()
	if ensured == nil || slices.Contains(ensured.AllowDomains, "github.com") || ensured.Minimal {
		t.Fatalf("policy at start: %+v", ensured)
	}
	base.mu.Lock()
	if base.env[service.EnvEgressMode] != "platform" {
		t.Fatalf("platform env: %v", base.env)
	}
	base.mu.Unlock()
	if ew := egressWarning(w.memberA); ew != nil {
		t.Fatalf("the policy applied at start clears the warning: %v", ew)
	}
	_, before := d.lastApplied()
	sync(time.Now())
	if _, n := d.lastApplied(); n != before {
		t.Fatalf("the policy applied at start is recorded; sync must not apply it again (%d → %d)", before, n)
	}

	// 改回 tunnel：收回为只放行平台地址并删除记录。
	expect(t, c.do(http.MethodPatch, "/targets/"+target, map[string]any{"egress_mode": "tunnel"}, bearer(w.adminA), h), http.StatusOK, "")
	sync(time.Now())
	if pol, n = d.lastApplied(); n != before+1 || !pol.Minimal {
		t.Fatalf("policy after switching back: %+v", pol)
	}
	assertCount(t, `SELECT count(*) FROM instance_platform_egress WHERE instance_id = $1`, id, 0)
	sync(time.Now())
	if _, n := d.lastApplied(); n != before+1 {
		t.Fatal("instances back on tunnel are no longer synced")
	}
	expect(t, c.do(http.MethodDelete, "/instances/"+id+"?force=true", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	eventually(t, "instance purged", func() bool { return lp.instance(w.adminA, id).status == http.StatusNotFound })
}

type noopEgressSyncer struct{}

func (noopEgressSyncer) SyncEgress(context.Context, time.Time) error { return nil }

func (noopEgressSyncer) NotifyEgressExpiry(context.Context, string, string, time.Time) error {
	return nil
}

func countRows(t *testing.T, query, arg string) int {
	t.Helper()
	var n int
	if err := platformRow(query, arg).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func assertCount(t *testing.T, query, arg string, want int) {
	t.Helper()
	if n := countRows(t, query, arg); n != want {
		t.Fatalf("%s: %d, want %d", query, n, want)
	}
}
