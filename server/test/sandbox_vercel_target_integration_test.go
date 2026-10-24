//go:build integration

package test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel/verceltest"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// TestVercelSandboxTarget 覆盖 Vercel 驱动的接入与实例生命周期（M7-4，替身 verceltest）：驱动列表带 stop / snapshot 能力、
// 24 小时会话上限与单沙箱上限；只能以 SaaS 创建，选项含可选的区域；凭据校验报告 Pro 的上限、Hobby 不通过；校验通过后
// Runtime 镜像同步到 VCR（机器详情的镜像同步记录）；实例以持久沙箱创建（快照永不过期、只保留 1 份）、经实例主动隧道就绪；
// 休眠为停止（快照），唤醒为冷启动并以新令牌重新注册；清除删除沙箱与快照。
func TestVercelSandboxTarget(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		// Vercel 只能按域名放行平台地址：测试平台以主机名公布（替身中的 Runtime Agent 连接实际的监听地址）。
		cfg.Tunnel.EnrollPublicAddr, cfg.Tunnel.HubPublicAddr = "platform.opengent.test:8443", "platform.opengent.test:8444"
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	f := verceltest.New(t.TempDir())
	t.Cleanup(f.Close)
	useDefaultRuntime(t, c, w.super, pushFakeRuntimeImage(t, f))
	runtimeAddr, _ := startFakeRuntimeAgent(t, lp.nodePlatform)
	rt := startFakeVercelRuntime(t, lp, f, runtimeAddr)
	driver := &vercel.Driver{
		HTTP: &http.Client{}, Registry: verceltest.Host(f.VCR), RegistryInsecure: true, PollInterval: 20 * time.Millisecond,
		ServerName: "localhost", PurgeWait: 5 * time.Second, Templates: lp.built.Targets,
	}
	lp.built.Lifecycle.Sandboxes.Drivers["vercel"] = driver
	lp.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"vercel": driver})

	r := c.do(http.MethodGet, "/sandbox-drivers", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	items := r.body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("drivers: %v", items)
	}
	d0 := items[0].(map[string]any)
	caps, limits := d0["capabilities"].(map[string]any), d0["limits"].(map[string]any)
	if d0["driver"] != "vercel" || caps["hibernate"] != "stop" || caps["persistence"] != "snapshot" || caps["max_run_seconds"] != float64(86400) ||
		limits["max_cpu_millis"] != float64(32000) || d0["egress_modes"].([]any)[0] != "tunnel" || len(d0["egress_modes"].([]any)) != 1 {
		t.Fatalf("vercel driver: %v", d0)
	}
	var planID string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT plan_id FROM tenants WHERE id = $1`, w.tenantA).Scan(&planID)
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodPatch, "/plans/"+planID, map[string]any{"allow_saas_sandbox": true}, bearer(w.super)), http.StatusOK, "")
	t.Cleanup(func() {
		c.do(http.MethodPatch, "/plans/"+planID, map[string]any{"allow_saas_sandbox": false}, bearer(w.super))
	})

	body := func(opts map[string]any) map[string]any {
		return map[string]any{"name": "vercel", "type": "sandbox", "sandbox": map[string]any{
			"driver": "vercel", "hosting": "saas", "endpoint": "https://api.vercel.com", "max_concurrency": 2, "region": "US East",
			"data_processor": "Vercel Inc.", "acknowledge_data_processing": true, "options": opts,
		}}
	}
	expect(t, c.do(http.MethodPost, "/targets", body(map[string]any{"team_id": f.TeamID}), bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.do(http.MethodPost, "/targets", body(map[string]any{"team_id": f.TeamID, "project_id": f.ProjectID, "region": "fra1"}), bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	// 替身的 API 地址是明文的本地地址（创建时只接受 https）：直接改写保存的 Endpoint。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE target_sandbox_configs SET endpoint = $1 WHERE target_id = $2`, f.API.URL, target)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	f.Plan = "hobby"
	r = c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": f.Token}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if chk := r.body["check"].(map[string]any); chk["ok"] != false || !strings.HasPrefix(chk["error"].(string), vercel.CheckPlanHobby) {
		t.Fatalf("hobby check: %v", r.body)
	}
	f.Plan = "pro"
	r = c.do(http.MethodPost, "/targets/"+target+"/sandbox-credential:verify", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if chk := r.body["check"].(map[string]any); chk["ok"] != true || !strings.Contains(strings.Join(anyStrings(chk["warnings"]), ","), vercel.WarningTokenNoExpiry) {
		t.Fatalf("pro check: %v", r.body)
	}
	eventually(t, "runtime image synced to the VCR", func() bool {
		tpls, _ := c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h).body["sandbox"].(map[string]any)["templates"].([]any)
		return len(tpls) == 1 && tpls[0].(map[string]any)["status"] == "ready" && strings.HasPrefix(tpls[0].(map[string]any)["name"].(string), vercel.RuntimeRepository+":rt-")
	})
	tv := c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h)
	sbv := tv.body["sandbox"].(map[string]any)
	if tv.str("status") != "ready" || sbv["limits"].(map[string]any)["max_cpu_millis"] != float64(8000) || sbv["options"].(map[string]any)["region"] != "fra1" {
		t.Fatalf("ready target: %v", tv.body)
	}

	expect(t, c.do(http.MethodGet, "/instance-classes", nil, bearer(w.adminA), h), http.StatusOK, "")
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE instance_classes SET allowed_target_types = ARRAY['sandbox'] WHERE tenant_id = $1`, w.tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "vcl", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	running := lp.waitState(t, id, "running")
	if running.str("target_id") != target || !lp.hub.Connected(id) {
		t.Fatalf("placement on vercel: %v", running.body)
	}
	name := vercel.SandboxName(id)
	sb := f.Get(name)
	if sb == nil || sb.SnapshotExpiration != 0 || sb.KeepLast != 1 || !sb.Persistent || sb.Region != "fra1" || sb.CreateBody["env"] != nil {
		t.Fatalf("sandbox: %+v", sb)
	}
	first, _ := f.Session(name)

	expect(t, c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "hibernated")
	eventually(t, "tunnel closed after stop", func() bool { return !lp.hub.Connected(id) })
	if got := f.Get(name).Status; got != "stopped" || len(f.Snapshots(name)) != 1 {
		t.Fatalf("hibernated sandbox: %s, %d snapshots", got, len(f.Snapshots(name)))
	}
	expect(t, c.do(http.MethodPost, "/instances/"+id+":wake", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "running")
	eventually(t, "tunnel back after the cold start", func() bool { return lp.hub.Connected(id) })
	second, _ := f.Session(name)
	if second.ID == first.ID || len(second.Tokens) != 1 || len(first.Tokens) != 1 || second.Tokens[0] == first.Tokens[0] ||
		second.InitEnv[service.EnvTunnelToken] != second.Tokens[0] || rt.enrollments(id) != 2 || f.Resumes() != 1 {
		t.Fatalf("wake: sessions %s → %s, tokens %v → %v, enrollments %d, resumes %d", first.ID, second.ID, first.Tokens, second.Tokens, rt.enrollments(id), f.Resumes())
	}

	expect(t, c.do(http.MethodDelete, "/instances/"+id+"?force=true", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	eventually(t, "instance purged", func() bool { return lp.instance(w.adminA, id).status == http.StatusNotFound })
	if f.Get(name) != nil || len(f.Snapshots(name)) != 0 {
		t.Fatalf("the purge left the sandbox or its snapshots: %+v %v", f.Get(name), f.Snapshots(name))
	}
}
