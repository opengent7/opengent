//go:build integration

package test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona/daytonatest"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// TestDaytonaSandboxTarget 覆盖 Daytona 驱动的接入与实例生命周期（M7-3，替身 daytonatest）：驱动列表带 stop 能力与单沙箱上限；
// 只能以 SaaS 创建（套餐开放后），Endpoint 必须 https；凭据校验报告组织上限与提示、Tier 1 / 2 组织 not_ready；默认规格
// 磁盘 20 GiB 超出上限时 NO_CAPACITY；小规格实例经 snapshot 创建、经实例主动隧道就绪；休眠为停止、唤醒以新令牌冷启动；
// 清除删除沙箱。
func TestDaytonaSandboxTarget(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f := daytonatest.New()
	t.Cleanup(f.Close)
	runtimeAddr, _ := startFakeRuntimeAgent(t, lp.nodePlatform)
	rt := startFakeDaytonaRuntime(t, lp, f, runtimeAddr)
	driver := &daytona.Driver{HTTP: f.Client(), PollInterval: 20 * time.Millisecond, Resolve: fakeDaytonaResolve, Templates: lp.built.Targets}
	lp.built.Lifecycle.Sandboxes.Drivers["daytona"] = driver
	lp.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"daytona": driver})

	// 驱动列表：SaaS 未开放时没有可用的托管方式；能力为停止 / 持久盘，上限 4 vCPU / 8 GiB / 10 GiB。
	r := c.do(http.MethodGet, "/sandbox-drivers", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	items := r.body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("drivers: %v", items)
	}
	d0 := items[0].(map[string]any)
	caps, limits := d0["capabilities"].(map[string]any), d0["limits"].(map[string]any)
	if d0["driver"] != "daytona" || caps["hibernate"] != "stop" || caps["persistence"] != "disk" || caps["hosting"] != "saas" ||
		limits["max_cpu_millis"] != float64(4000) || limits["max_memory_bytes"] != float64(8<<30) || limits["max_disk_bytes"] != float64(10<<30) {
		t.Fatalf("daytona driver: %v", d0)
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

	body := func(endpoint string) map[string]any {
		return map[string]any{"name": "daytona", "type": "sandbox", "sandbox": map[string]any{
			"driver": "daytona", "hosting": "saas", "endpoint": endpoint, "max_concurrency": 2, "region": "us", "data_processor": "Daytona Platforms Inc.",
			"acknowledge_data_processing": true, "options": map[string]any{"region": "us"},
		}}
	}
	expect(t, c.do(http.MethodPost, "/targets", body(strings.Replace(f.Endpoint(), "https://", "http://", 1)), bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.do(http.MethodPost, "/targets", body(f.Endpoint()), bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")

	// Tier 1 / 2：校验不通过，目标 not_ready，原因写明网络分级。
	limited := true
	f.Mu.Lock()
	f.LimitedEgress = &limited
	f.Mu.Unlock()
	r = c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": daytonatest.Key}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if chk := r.body["check"].(map[string]any); chk["ok"] != false || !strings.HasPrefix(chk["error"].(string), daytona.ReasonNetworkTier) {
		t.Fatalf("tier 1 check: %v", r.body)
	}
	if got := c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h).str("status"); got != "not_ready" {
		t.Fatalf("target status with a tier 1 organization: %s", got)
	}
	// Tier 3：通过；组织的单沙箱上限（2 vCPU）比驱动声明的更严。
	limited = false
	f.Mu.Lock()
	f.LimitedEgress, f.MaxCPU = &limited, 2
	f.Mu.Unlock()
	r = c.do(http.MethodPost, "/targets/"+target+"/sandbox-credential:verify", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if chk := r.body["check"].(map[string]any); chk["ok"] != true {
		t.Fatalf("tier 3 check: %v", r.body)
	}
	tv := c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h)
	sbv := tv.body["sandbox"].(map[string]any)
	if tv.str("status") != "ready" || sbv["limits"].(map[string]any)["max_cpu_millis"] != float64(2000) || sbv["capabilities"].(map[string]any)["hibernate"] != "stop" {
		t.Fatalf("ready target: %v", tv.body)
	}

	expect(t, c.do(http.MethodGet, "/instance-classes", nil, bearer(w.adminA), h), http.StatusOK, "")
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE instance_classes SET allowed_target_types = ARRAY['sandbox'] WHERE tenant_id = $1`, w.tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// 默认规格（2 vCPU / 4 GiB / 20 GiB）超出 Daytona 的磁盘上限：不调度。
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "too-big", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	if got := lp.waitState(t, instOf(r)["id"].(string), "failed"); got.str("status_reason") != "NO_CAPACITY" || !strings.Contains(got.str("status_message"), "disk") {
		t.Fatalf("default class on daytona: %v", got.body)
	}

	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "dtn", "project_id": w.p1, "instance_class": "small-1c2g"}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	running := lp.waitState(t, id, "running")
	if running.str("target_id") != target || running.str("node_id") != "" || !lp.hub.Connected(id) {
		t.Fatalf("placement on daytona: %v", running.body)
	}
	sb := f.ByName(daytona.SandboxName(id))
	if sb == nil {
		t.Fatal("no daytona sandbox")
	}
	f.Mu.Lock()
	create := f.Creates[len(f.Creates)-1]
	firstToken := sb.Token
	f.Mu.Unlock()
	if create["autoStopInterval"] != float64(0) || create["networkAllowList"] != "203.0.113.50/32" || create["target"] != "us" || create["env"] != nil || firstToken == "" {
		t.Fatalf("create request %v, token delivered %q", create, firstToken)
	}
	if tpls, _ := c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h).body["sandbox"].(map[string]any)["templates"].([]any); len(tpls) == 0 ||
		tpls[0].(map[string]any)["status"] != "ready" {
		t.Fatalf("snapshot records: %v", tpls)
	}

	// 休眠为停止：隧道断开，tmpfs 清空；唤醒以新令牌冷启动、重新注册。
	expect(t, c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "hibernated")
	eventually(t, "tunnel closed after stop", func() bool { return !lp.hub.Connected(id) })
	if got := f.ByName(daytona.SandboxName(id)).State; got != "stopped" {
		t.Fatalf("hibernated sandbox state: %s", got)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+id+":wake", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "running")
	eventually(t, "tunnel back after the cold start", func() bool { return lp.hub.Connected(id) })
	f.Mu.Lock()
	secondToken, starts, creates := sb.Token, sb.InitStarts, len(f.Creates)
	f.Mu.Unlock()
	if secondToken == "" || secondToken == firstToken || starts != 2 || rt.enrollments(id) != 2 || creates != 1 {
		t.Fatalf("wake: token re-delivered %v, og-init starts %d, enrollments %d, creates %d", secondToken != firstToken, starts, rt.enrollments(id), creates)
	}

	// 清除：删除 Daytona 沙箱。
	expect(t, c.do(http.MethodDelete, "/instances/"+id+"?force=true", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	eventually(t, "instance purged", func() bool { return lp.instance(w.adminA, id).status == http.StatusNotFound })
	if f.ByName(daytona.SandboxName(id)) != nil {
		t.Fatal("the daytona sandbox must be deleted on purge")
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if !slices.ContainsFunc(f.Calls, func(c string) bool { return strings.HasPrefix(c, "DELETE /api/sandbox/") }) {
		t.Fatalf("calls: %v", f.Calls)
	}
}
