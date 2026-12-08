//go:build integration

package test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type fakeTemplateDriver struct {
	fakeSandboxDriver
	rec      sandbox.TemplateRecorder
	mu       sync.Mutex
	prepared []string
	done     chan struct{}
}

func (f *fakeTemplateDriver) Prepare(ctx context.Context, t sandbox.Target, image string, res provider.Resources) error {
	f.mu.Lock()
	f.prepared = append(f.prepared, t.SandboxURL+"|"+image)
	f.mu.Unlock()
	err := f.rec.RecordSandboxTemplate(ctx, t, sandbox.Template{
		Name: "opengent-test", Image: image, CPUCount: (res.CPUMillis + 999) / 1000, MemoryMB: res.MemoryBytes >> 20, Status: "ready",
	})
	f.done <- struct{}{}
	return err
}

func TestE2BSandboxTarget(t *testing.T) {
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	drv := &fakeTemplateDriver{rec: built.Targets, done: make(chan struct{}, 4)}
	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": fakeSandboxDriver{}, "e2b": drv})
	create := func(name string, sb map[string]any) response {
		return c.do(http.MethodPost, "/targets", map[string]any{"name": name, "type": "sandbox", "sandbox": sb}, bearer(w.adminA), h)
	}
	embed := map[string]any{
		"driver": "e2b", "hosting": "self-hosted", "endpoint": "http://192.168.31.234:3000", "sandbox_url": "http://192.168.31.234:3002", "max_concurrency": 4,
	}
	with := func(k string, v any) map[string]any {
		m := map[string]any{}
		for kk, vv := range embed {
			m[kk] = vv
		}
		m[k] = v
		return m
	}
	expect(t, create("public-http", with("endpoint", "http://e2b.example.com")), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, create("public-sandbox-url", with("sandbox_url", "http://sandbox.example.com")), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, create("osb-sandbox-url", map[string]any{
		"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:8090", "sandbox_url": "http://10.0.0.5:3002", "max_concurrency": 1,
	}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, create("e2b-cluster-egress", with("egress_policy", "cluster")), http.StatusBadRequest, "INVALID_ARGUMENT")
	r := create("osb-cluster-egress", map[string]any{
		"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:8090", "max_concurrency": 1, "egress_policy": "cluster",
	})
	expect(t, r, http.StatusCreated, "")
	if sb := r.body["sandbox"].(map[string]any); sb["egress_policy"] != "cluster" {
		t.Fatalf("created opensandbox target: %v", r.body)
	}

	r = create("embed", embed)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	if sb := r.body["sandbox"].(map[string]any); sb["sandbox_url"] != "http://192.168.31.234:3002" || sb["templates"] != nil || sb["egress_policy"] != "sandbox" {
		t.Fatalf("created e2b target: %v", r.body)
	}

	image := fakeDigestImage()
	useDefaultRuntime(t, c, w.super, image)
	waitPrepared := func() {
		select {
		case <-drv.done:
		case <-time.After(10 * time.Second):
			t.Fatal("the template was not prepared")
		}
	}
	expect(t, c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": "good-key"}, bearer(w.adminA), h), http.StatusOK, "")
	waitPrepared()
	drv.mu.Lock()
	prepared := append([]string(nil), drv.prepared...)
	drv.mu.Unlock()
	if len(prepared) != 1 || prepared[0] != "http://192.168.31.234:3002|"+image {
		t.Fatalf("prepare calls: %v", prepared)
	}
	r = c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h)
	tpls, _ := r.body["sandbox"].(map[string]any)["templates"].([]any)
	if len(tpls) != 1 {
		t.Fatalf("templates in the target detail: %v", r.body)
	}
	if tp := tpls[0].(map[string]any); tp["name"] != "opengent-test" || tp["status"] != "ready" || tp["cpu_count"].(float64) < 1 || tp["image"] != image {
		t.Fatalf("template: %v", tp)
	}
	expect(t, c.do(http.MethodPost, "/targets/"+target+"/sandbox-credential:verify", nil, bearer(w.adminA), h), http.StatusOK, "")
	waitPrepared()

	count := func(scope store.Scope) int {
		var n int
		if err := db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM sandbox_templates WHERE target_id = $1`, target).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if own, other, none := count(store.Scope{TenantID: w.tenantA}), count(store.Scope{TenantID: w.tenantB}), count(store.Scope{}); own != 1 || other != 0 || none != 0 {
		t.Fatalf("visible templates: own %d, other %d, none %d", own, other, none)
	}
	err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantB}, func(q *sqlc.Queries, _ pgx.Tx) error {
		return q.UpsertSandboxTemplate(ctx, sqlc.UpsertSandboxTemplateParams{
			TargetID: target, TenantID: w.tenantA, Name: "x", Image: "x", CpuCount: 1, MemoryMb: 512, Status: "ready",
		})
	})
	if err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("cross-tenant insert must be rejected by RLS, got %v", err)
	}
}

func TestE2BSessionCapByHosting(t *testing.T) {
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		// 部署默认值（测试配置不经 koanf 加载默认值）。
		cfg.Sandbox.E2BSessionCap, cfg.Sandbox.SessionRestartWindow = 24*time.Hour, 30*time.Minute
		cfg.Sandbox.SessionForceMargin, cfg.Sandbox.SessionRestartJitter = 5*time.Minute, 10*time.Minute
	})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	var planID string
	if err := platformRow(`SELECT plan_id FROM tenants WHERE id = $1`, w.tenantA).Scan(&planID); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodPatch, "/plans/"+planID, map[string]any{"allow_saas_sandbox": true}, bearer(w.super)), http.StatusOK, "")
	t.Cleanup(func() {
		c.do(http.MethodPatch, "/plans/"+planID, map[string]any{"allow_saas_sandbox": false}, bearer(w.super))
	})

	r := c.do(http.MethodGet, "/sandbox-drivers", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	for _, it := range r.body["items"].([]any) {
		if d := it.(map[string]any); d["driver"] == "e2b" && d["capabilities"].(map[string]any)["max_run_seconds"] != float64(0) {
			t.Fatalf("e2b driver defaults: %v", d)
		}
	}

	create := func(name, hosting string, opts map[string]any) response {
		t.Helper()
		sb := map[string]any{"driver": "e2b", "hosting": hosting, "max_concurrency": 2}
		if hosting == "saas" {
			sb["endpoint"], sb["region"], sb["data_processor"], sb["acknowledge_data_processing"] = "https://127.0.0.1:1", "us", "E2B", true
		} else {
			sb["endpoint"], sb["sandbox_url"] = "http://127.0.0.1:1", "http://127.0.0.1:1"
		}
		if opts != nil {
			sb["options"] = opts
		}
		return c.do(http.MethodPost, "/targets", map[string]any{"name": name, "type": "sandbox", "sandbox": sb}, bearer(w.adminA), h)
	}
	maxRun := func(r response) float64 {
		t.Helper()
		return r.body["sandbox"].(map[string]any)["capabilities"].(map[string]any)["max_run_seconds"].(float64)
	}
	cases := []struct {
		name, hosting string
		opts          map[string]any
		want          time.Duration
	}{
		{"e2b-cloud", "saas", nil, 24 * time.Hour},
		{"e2b-cloud-base", "saas", map[string]any{"session_cap": "1h"}, time.Hour},
		{"e2b-cloud-uncapped", "saas", map[string]any{"session_cap": "0"}, 0},
		{"e2b-embed", "self-hosted", nil, 0},
		{"cube-capped", "self-hosted", map[string]any{"session_cap": "6h"}, 6 * time.Hour},
	}
	targets := map[string]string{}
	for _, tc := range cases {
		r := create(tc.name, tc.hosting, tc.opts)
		expect(t, r, http.StatusCreated, "")
		if got := maxRun(r); got != tc.want.Seconds() {
			t.Fatalf("%s: max_run_seconds = %v, want %v", tc.name, got, tc.want.Seconds())
		}
		id := r.str("id")
		targets[tc.name] = id
		if got := maxRun(c.do(http.MethodGet, "/targets/"+id, nil, bearer(w.adminA), h)); got != tc.want.Seconds() {
			t.Fatalf("%s detail: max_run_seconds = %v", tc.name, got)
		}
		if v, ok := tc.opts["session_cap"]; ok && r.body["sandbox"].(map[string]any)["options"].(map[string]any)["session_cap"] != v {
			t.Fatalf("%s options: %v", tc.name, r.body["sandbox"])
		}
	}

	for _, v := range []string{"30m", "10m", "1d", "721h", "abc"} {
		r := create("bad-"+v, "self-hosted", map[string]any{"session_cap": v})
		expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
		if f := r.body["error"].(map[string]any)["details"].(map[string]any)["field"]; f != "sandbox.options" {
			t.Fatalf("session_cap %s: field %v", v, f)
		}
	}
	expect(t, c.do(http.MethodPost, "/targets", map[string]any{"name": "osb", "type": "sandbox", "sandbox": map[string]any{
		"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:8090", "max_concurrency": 1, "options": map[string]any{"session_cap": "1h"},
	}}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	for name, id := range targets {
		expect(t, c.do(http.MethodPut, "/targets/"+id+"/sandbox-credential", map[string]any{"api_key": "key"}, bearer(w.adminA), h), http.StatusOK, "")
		_, ok, err := built.Lifecycle.Sandboxes.SessionDeadline(ctx, provider.Instance{ID: "ins_missing", TenantID: w.tenantA, TargetID: id})
		capped := name == "e2b-cloud" || name == "e2b-cloud-base" || name == "cube-capped"
		if ok || (err != nil) != capped {
			t.Fatalf("%s: SessionDeadline ok=%v err=%v, want a platform read only when capped", name, ok, err)
		}
	}
}

func TestCubeSandboxAndSpaceTargets(t *testing.T) {
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		cfg.Tunnel.EnrollPublicAddr = "10.1.6.6:8443"
		cfg.Tunnel.HubPublicAddr = "10.1.6.6:8444"
		cfg.Sandbox.E2BPlatformEgress = true
		cfg.Sandbox.SessionRestartWindow = 30 * time.Minute
	})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)

	// 验证 /sandbox-drivers 按驱动如实声明能力、托管方式与出站模式。
	r := c.do(http.MethodGet, "/sandbox-drivers", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	byDriver := map[string]map[string]any{}
	for _, it := range r.body["items"].([]any) {
		m := it.(map[string]any)
		byDriver[m["driver"].(string)] = m
	}
	cubeDrv, okCube := byDriver["cubesandbox"]
	spaceDrv, okSpace := byDriver["space"]
	if !okCube || !okSpace {
		t.Fatalf("expected cubesandbox and space in /sandbox-drivers, got %v", byDriver)
	}
	if cubeDrv["capabilities"].(map[string]any)["custom_image"] != true || len(cubeDrv["egress_modes"].([]any)) != 1 || cubeDrv["egress_modes"].([]any)[0] != "tunnel" {
		t.Fatalf("unexpected cubesandbox driver view: %v", cubeDrv)
	}
	if spaceDrv["capabilities"].(map[string]any)["custom_image"] != false || len(spaceDrv["egress_modes"].([]any)) != 1 || spaceDrv["egress_modes"].([]any)[0] != "tunnel" {
		t.Fatalf("unexpected space driver view: %v", spaceDrv)
	}

	create := func(name string, sb map[string]any) response {
		return c.do(http.MethodPost, "/targets", map[string]any{"name": name, "type": "sandbox", "sandbox": sb}, bearer(w.adminA), h)
	}
	// SaaS 托管、公网明文 HTTP 与 cluster 出站均被拒绝。
	for _, drv := range []string{"cubesandbox", "space"} {
		expect(t, create(drv+"-saas", map[string]any{
			"driver": drv, "hosting": "saas", "endpoint": "https://sandbox.example.com", "max_concurrency": 2,
			"region": "us", "data_processor": "Vendor", "acknowledge_data_processing": true,
		}), http.StatusBadRequest, "INVALID_ARGUMENT")
		expect(t, create(drv+"-public-http", map[string]any{
			"driver": drv, "hosting": "self-hosted", "endpoint": "http://sandbox.example.com:8080", "max_concurrency": 2,
		}), http.StatusBadRequest, "INVALID_ARGUMENT")
		expect(t, create(drv+"-cluster", map[string]any{
			"driver": drv, "hosting": "self-hosted", "endpoint": "http://10.0.0.5:8080", "max_concurrency": 2, "egress_policy": "cluster",
		}), http.StatusBadRequest, "INVALID_ARGUMENT")
	}

	// 正常创建 cubesandbox（带 session_cap）与 space 目标。
	cubeRes := create("cube-local", map[string]any{
		"driver": "cubesandbox", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:80",
		"sandbox_url": "http://10.0.0.5:80", "max_concurrency": 4, "options": map[string]any{"session_cap": "6h"},
	})
	expect(t, cubeRes, http.StatusCreated, "")
	cubeID := cubeRes.str("id")
	if caps := cubeRes.body["sandbox"].(map[string]any)["capabilities"].(map[string]any); caps["custom_image"] != true || caps["max_run_seconds"] != (6*time.Hour).Seconds() {
		t.Fatalf("cubesandbox target caps: %v", caps)
	}

	spaceRes := create("space-local", map[string]any{
		"driver": "space", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:8080",
		"sandbox_url": "http://10.0.0.5:8090", "max_concurrency": 4,
	})
	expect(t, spaceRes, http.StatusCreated, "")
	spaceID := spaceRes.str("id")
	if caps := spaceRes.body["sandbox"].(map[string]any)["capabilities"].(map[string]any); caps["custom_image"] != false || caps["max_run_seconds"] != float64(0) {
		t.Fatalf("space target caps: %v", caps)
	}

	// 替换驱动为可校验的 fake 驱动以检查私网入口警告差异（space 告警，cubesandbox 不告警）。
	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{
		"opensandbox": fakeSandboxDriver{},
		"e2b":         fakeSandboxDriver{},
		"cubesandbox": fakeSandboxDriver{},
		"space":       fakeSandboxDriver{},
	})
	cubeCred := c.do(http.MethodPut, "/targets/"+cubeID+"/sandbox-credential", map[string]any{"api_key": "cube-key"}, bearer(w.adminA), h)
	expect(t, cubeCred, http.StatusOK, "")
	if warns, _ := cubeCred.body["check"].(map[string]any)["warnings"].([]any); len(warns) != 0 {
		t.Fatalf("cubesandbox must not emit platform_entry_private, got %v", warns)
	}

	spaceCred := c.do(http.MethodPut, "/targets/"+spaceID+"/sandbox-credential", map[string]any{"api_key": "space-key"}, bearer(w.adminA), h)
	expect(t, spaceCred, http.StatusOK, "")
	spaceWarns, _ := spaceCred.body["check"].(map[string]any)["warnings"].([]any)
	if len(spaceWarns) != 1 || spaceWarns[0] != "platform_entry_private" {
		t.Fatalf("space direct private entry must emit platform_entry_private, got %v", spaceWarns)
	}

	// 即使部署开启 E2BPlatformEgress，cubesandbox 与 space 也拒绝切换到 platform 出站模式。
	for _, id := range []string{cubeID, spaceID} {
		r := c.do(http.MethodPatch, "/targets/"+id, map[string]any{"egress_mode": "platform", "acknowledge_egress_losses": true}, bearer(w.adminA), h)
		expect(t, r, http.StatusConflict, "INVALID_STATE")
	}

	// 无未清除实例时可从旧 e2b 目标迁移切换驱动至 cubesandbox，并清空旧凭据。
	legacy := create("legacy-e2b", map[string]any{
		"driver": "e2b", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:3000", "sandbox_url": "http://10.0.0.5:3002", "max_concurrency": 2,
	})
	expect(t, legacy, http.StatusCreated, "")
	legacyID := legacy.str("id")
	expect(t, c.do(http.MethodPut, "/targets/"+legacyID+"/sandbox-credential", map[string]any{"api_key": "old-key"}, bearer(w.adminA), h), http.StatusOK, "")

	migrated := c.do(http.MethodPatch, "/targets/"+legacyID, map[string]any{"sandbox": map[string]any{
		"driver": "cubesandbox", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:80", "sandbox_url": "http://10.0.0.5:80", "max_concurrency": 2,
	}}, bearer(w.adminA), h)
	expect(t, migrated, http.StatusOK, "")
	sb := migrated.body["sandbox"].(map[string]any)
	if sb["driver"] != "cubesandbox" || sb["key_last4"] != "" || migrated.str("status") != "pending" {
		t.Fatalf("migrated target: %v", migrated.body)
	}
}
