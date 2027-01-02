//go:build integration

package test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/service"
)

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

func TestSandboxSchedulingLimits(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	runtimeAddr, _ := startFakeRuntimeAgent(t, lp.nodePlatform)
	platform := &limitedSandboxPlatform{fakeSandboxPlatform: newFakeSandboxPlatform(t, lp, runtimeAddr)}
	platform.set(provider.ResourceLimits{MaxCPUMillis: 1000}, nil)
	target := setupFakeSandboxTarget(t, lp, platform.fakeSandboxPlatform, platform, 5)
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

	failedWith(create("over-cpu"), "cpu")
	if platform.count("ensure") != 0 {
		t.Fatalf("nothing may be created on the target: %d", platform.count("ensure"))
	}

	platform.set(provider.ResourceLimits{}, &provider.ResourceLimits{MaxMemoryBytes: 1 << 30})
	r := c.do(http.MethodPost, "/targets/"+target+"/sandbox-credential:verify", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.body["check"].(map[string]any)["limits"].(map[string]any)["max_memory_bytes"] != float64(1<<30) {
		t.Fatalf("check limits: %v", r.body)
	}
	if v := sbView(); v["limits"].(map[string]any)["max_memory_bytes"] != float64(1<<30) || v["limits"].(map[string]any)["max_cpu_millis"] != float64(0) {
		t.Fatalf("effective limits: %v", v["limits"])
	}
	failedWith(create("over-memory"), "memory")

	platform.set(provider.ResourceLimits{MaxCPUMillis: 4000, MaxMemoryBytes: 16 << 30}, nil)
	expect(t, c.do(http.MethodPost, "/targets/"+target+"/sandbox-credential:verify", nil, bearer(w.adminA), h), http.StatusOK, "")
	id := create("within")
	if got := lp.waitState(t, id, "running"); got.str("target_id") != target {
		t.Fatalf("placement within limits: %v", got.body)
	}
	expect(t, c.do(http.MethodDelete, "/instances/"+id+"?force=true", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	eventually(t, "instance purged", func() bool { return lp.instance(w.adminA, id).status == http.StatusNotFound })
}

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
	r = create("vercel-unreg", map[string]any{
		"driver": "vercel", "hosting": "saas", "endpoint": "https://api.example.com", "max_concurrency": 2, "region": "us", "data_processor": "x",
		"acknowledge_data_processing": true, "options": map[string]any{"team_id": "team_1", "project_id": "prj_1"},
	})
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	if d := r.body["error"].(map[string]any)["details"].(map[string]any); d["field"] != "sandbox.driver" {
		t.Fatalf("unregistered vercel driver error details: %v", r.body)
	}
	r = create("daytona-bad-opts", map[string]any{
		"driver": "daytona", "hosting": "saas", "endpoint": "https://api.example.com", "max_concurrency": 2, "region": "us", "data_processor": "x",
		"acknowledge_data_processing": true, "options": map[string]any{"team_id": "team_1", "project_id": "prj_1"},
	})
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	if d := r.body["error"].(map[string]any)["details"].(map[string]any); d["field"] != "sandbox.options" {
		t.Fatalf("daytona options error details: %v", r.body)
	}
	r = create("vercel-missing-opts", map[string]any{
		"driver": "vercel", "hosting": "saas", "endpoint": "https://api.example.com", "max_concurrency": 2, "region": "us", "data_processor": "x",
		"acknowledge_data_processing": true, "options": map[string]any{"team_id": "team_1"},
	})
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	if d := r.body["error"].(map[string]any)["details"].(map[string]any); d["field"] != "sandbox.options" {
		t.Fatalf("vercel missing project_id error details: %v", r.body)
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
