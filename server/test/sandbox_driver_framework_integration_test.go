//go:build integration

package test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// limitedSandboxPlatform 是声明单实例资源上限（sandbox.Limits）、并在凭据校验时报告账号上限的假平台（M7-1）。
type limitedSandboxPlatform struct {
	*fakeSandboxPlatform
	mu      sync.Mutex
	limits  provider.ResourceLimits
	checked *provider.ResourceLimits
}

var (
	_ sandbox.Driver = (*limitedSandboxPlatform)(nil)
	_ sandbox.Limits = (*limitedSandboxPlatform)(nil)
)

func (l *limitedSandboxPlatform) Capabilities() provider.Capabilities {
	return provider.Capabilities{Persistence: provider.PersistenceDisk, Hibernate: provider.HibernatePause, Hosting: provider.HostingSelfHosted, UserIsolation: true}
}

func (l *limitedSandboxPlatform) Limits(sandbox.Target) provider.ResourceLimits {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.limits
}

func (l *limitedSandboxPlatform) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	c := l.fakeSandboxPlatform.Check(ctx, t)
	l.mu.Lock()
	defer l.mu.Unlock()
	c.Limits = l.checked
	return c
}

func (l *limitedSandboxPlatform) set(limits provider.ResourceLimits, checked *provider.ResourceLimits) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.limits, l.checked = limits, checked
}

// TestSandboxSchedulingLimits 覆盖 M7-1 的调度过滤：驱动声明的单实例上限与凭据校验读到的账号上限（取较严者）超出时，实例
// 不调度到该沙箱目标，失败原因 NO_CAPACITY 并写明超出的项；机器详情返回目标的能力与上限；上限放宽后正常调度。
func TestSandboxSchedulingLimits(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	runtimeAddr, _ := startFakeRuntimeAgent(t, lp.nodePlatform)
	platform := &limitedSandboxPlatform{fakeSandboxPlatform: &fakeSandboxPlatform{
		t: t, runtime: runtimeAddr, enroll: lp.enrollAddr, hub: lp.hubAddr, dirs: map[string]string{}, running: map[string]context.CancelFunc{}, calls: map[string]int{},
	}}
	platform.set(provider.ResourceLimits{MaxCPUMillis: 1000}, nil)
	lp.built.Lifecycle.Sandboxes.Drivers["opensandbox"] = platform
	lp.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": platform})
	t.Cleanup(func() {
		platform.mu.Lock()
		defer platform.mu.Unlock()
		for _, cancel := range platform.running {
			cancel()
		}
	})

	r := c.do(http.MethodPost, "/targets", map[string]any{"name": "osb", "type": "sandbox", "sandbox": map[string]any{
		"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://opensandbox.test:8090", "max_concurrency": 5,
	}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	expect(t, c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": "good-key"}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/instance-classes", nil, bearer(w.adminA), h), http.StatusOK, "")
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE instance_classes SET allowed_target_types = ARRAY['sandbox'] WHERE tenant_id = $1`, w.tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sbView := func() map[string]any {
		return c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h).body["sandbox"].(map[string]any)
	}
	if v := sbView(); v["limits"].(map[string]any)["max_cpu_millis"] != float64(1000) ||
		v["capabilities"].(map[string]any)["hibernate"] != "pause" || v["capabilities"].(map[string]any)["persistence"] != "disk" {
		t.Fatalf("target limits and capabilities: %v", v)
	}
	create := func(name string) string {
		r := c.do(http.MethodPost, "/instances", map[string]any{"name": name, "project_id": w.p1}, bearer(w.memberA), h)
		expect(t, r, http.StatusAccepted, "")
		return instOf(r)["id"].(string)
	}
	failedWith := func(id, field string) {
		t.Helper()
		got := lp.waitState(t, id, "failed")
		msg := got.str("status_message")
		if got.str("status_reason") != "NO_CAPACITY" || !strings.Contains(msg, "resource limits") || !strings.Contains(msg, target+" ("+field) {
			t.Fatalf("instance over the %s limit: %v", field, got.body)
		}
	}

	// 驱动声明 1 vCPU，默认规格 2 vCPU：不调度。
	failedWith(create("over-cpu"), "cpu")
	if platform.count("ensure") != 0 {
		t.Fatalf("nothing may be created on the target: %d", platform.count("ensure"))
	}

	// 账号上限（凭据校验读到）比驱动声明更严时取账号上限。
	platform.set(provider.ResourceLimits{}, &provider.ResourceLimits{MaxMemoryBytes: 1 << 30})
	r = c.do(http.MethodPost, "/targets/"+target+"/sandbox-credential:verify", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.body["check"].(map[string]any)["limits"].(map[string]any)["max_memory_bytes"] != float64(1<<30) {
		t.Fatalf("check limits: %v", r.body)
	}
	if v := sbView(); v["limits"].(map[string]any)["max_memory_bytes"] != float64(1<<30) || v["limits"].(map[string]any)["max_cpu_millis"] != float64(0) {
		t.Fatalf("effective limits: %v", v["limits"])
	}
	failedWith(create("over-memory"), "memory")

	// 放宽后正常调度。
	platform.set(provider.ResourceLimits{MaxCPUMillis: 4000, MaxMemoryBytes: 16 << 30}, nil)
	expect(t, c.do(http.MethodPost, "/targets/"+target+"/sandbox-credential:verify", nil, bearer(w.adminA), h), http.StatusOK, "")
	id := create("within")
	if got := lp.waitState(t, id, "running"); got.str("target_id") != target {
		t.Fatalf("placement within limits: %v", got.body)
	}
	// 清除：续期等跨租户的测试只应看到自己的运行中实例。
	expect(t, c.do(http.MethodDelete, "/instances/"+id+"?force=true", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	eventually(t, "instance purged", func() bool { return lp.instance(w.adminA, id).status == http.StatusNotFound })
}

// TestSandboxDriverOptionsAPI 覆盖 M7-1 的接口：驱动列表带默认能力与上限；options 按驱动校验（e2b 没有选项，未注册的
// vercel / daytona 不能创建）；目标视图返回 options、能力与上限。
func TestSandboxDriverOptionsAPI(t *testing.T) {
	c, built := newNodeClientWith(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": fakeSandboxDriver{}, "e2b": fakeSandboxDriver{}})

	r := c.do(http.MethodGet, "/sandbox-drivers", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	for _, it := range r.body["items"].([]any) {
		m := it.(map[string]any)
		caps := m["capabilities"].(map[string]any)
		if caps["hibernate"] != "pause" || caps["egress"] != "tunnel" || m["limits"].(map[string]any)["max_cpu_millis"] != float64(0) {
			t.Fatalf("driver %v", m)
		}
	}

	create := func(name string, sb map[string]any) response {
		return c.do(http.MethodPost, "/targets", map[string]any{"name": name, "type": "sandbox", "sandbox": sb}, bearer(w.adminA), h)
	}
	r = create("e2b-opts", map[string]any{
		"driver": "e2b", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:3000", "max_concurrency": 2, "options": map[string]any{"region": "eu"},
	})
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	if d := r.body["error"].(map[string]any)["details"].(map[string]any); d["field"] != "sandbox.options" {
		t.Fatalf("options error details: %v", r.body)
	}
	for _, drv := range []string{"vercel", "daytona"} {
		expect(t, create(drv, map[string]any{
			"driver": drv, "hosting": "saas", "endpoint": "https://api.example.com", "max_concurrency": 2, "region": "us", "data_processor": "x",
			"acknowledge_data_processing": true, "options": map[string]any{"team_id": "team_1", "project_id": "prj_1"},
		}), http.StatusBadRequest, "INVALID_ARGUMENT")
	}

	r = create("osb", map[string]any{"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:8090", "max_concurrency": 2, "options": map[string]any{}})
	expect(t, r, http.StatusCreated, "")
	sb := r.body["sandbox"].(map[string]any)
	if opts, ok := sb["options"].(map[string]any); !ok || len(opts) != 0 {
		t.Fatalf("options of an opensandbox target: %v", sb)
	}
	if caps := sb["capabilities"].(map[string]any); caps["persistence"] != "disk" || caps["hosting"] != "self-hosted" || caps["user_isolation"] != true || caps["max_run_seconds"] != float64(0) {
		t.Fatalf("target capabilities: %v", caps)
	}
	if l := sb["limits"].(map[string]any); l["max_cpu_millis"] != float64(0) || l["max_memory_bytes"] != float64(0) || l["max_disk_bytes"] != float64(0) {
		t.Fatalf("target limits: %v", l)
	}
}
