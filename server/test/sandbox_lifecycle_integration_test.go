//go:build integration

package test

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type fakeSandboxPlatform struct {
	t           *testing.T
	runtime     string
	enroll, hub string

	mu                   sync.Mutex
	dirs                 map[string]string
	running              map[string]context.CancelFunc
	calls                map[string]int
	env                  map[string]string
	stopGenerationFenced bool
}

func (f *fakeSandboxPlatform) StopGenerationFenced() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stopGenerationFenced
}

func (f *fakeSandboxPlatform) Capabilities() provider.Capabilities { return provider.Capabilities{} }

func (f *fakeSandboxPlatform) Check(_ context.Context, t sandbox.Target) provider.SandboxCheck {
	return provider.SandboxCheck{Reachable: true, Authorized: t.APIKey == "good-key"}
}

func (f *fakeSandboxPlatform) count(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[call]
}

func (f *fakeSandboxPlatform) Ensure(ctx context.Context, tgt sandbox.Target, r provider.EnsureRequest) error {
	if tgt.APIKey != "good-key" {
		return fmt.Errorf("unexpected API key")
	}
	id := r.Instance.ID
	f.mu.Lock()
	f.calls["ensure"]++
	f.env = r.Env
	if _, ok := f.running[id]; ok {
		f.mu.Unlock()
		return nil
	}
	dir, ok := f.dirs[id]
	if !ok {
		dir = f.t.TempDir()
		f.dirs[id] = dir
	}
	f.mu.Unlock()
	identity, err := runtimeagent.LoadOrEnrollIdentity(ctx, runtimeagent.IdentityConfig{
		InstanceID: id, EnrollAddr: f.enroll, ServerName: r.Env[service.EnvTunnelServerName],
		CAFingerprint: r.Env[service.EnvTunnelCAFingerprint], Token: r.Env[service.EnvTunnelToken], Dir: dir, Version: "test", Logger: discard,
	})
	if err != nil {
		return err
	}
	tctx, cancel := context.WithCancel(context.Background())
	go func() {
		_ = runtimeagent.RunInstanceTunnel(tctx, runtimeagent.TunnelConfig{
			InstanceID: id, HubAddr: f.hub, ServerName: r.Env[service.EnvTunnelServerName], Identity: identity,
			Version: "test", Targets: map[uint32]string{runtimeagent.ControlPort: f.runtime}, Logger: discard,
		})
	}()
	f.mu.Lock()
	f.running[id] = cancel
	f.mu.Unlock()
	return nil
}

func (f *fakeSandboxPlatform) stopTunnel(id, call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[call]++
	if cancel, ok := f.running[id]; ok {
		cancel()
		delete(f.running, id)
	}
}

func (f *fakeSandboxPlatform) Stop(_ context.Context, _ sandbox.Target, r provider.StopRequest) error {
	f.stopTunnel(r.Instance.ID, "stop")
	return nil
}

func (f *fakeSandboxPlatform) Delete(_ context.Context, _ sandbox.Target, r provider.DeleteRequest) error {
	f.stopTunnel(r.Instance.ID, "delete")
	return nil
}

func newFakeSandboxPlatform(t *testing.T, lp *lifecyclePlatform, runtimeAddr string) *fakeSandboxPlatform {
	t.Helper()
	p := &fakeSandboxPlatform{
		t:       t,
		runtime: runtimeAddr,
		enroll:  lp.enrollAddr,
		hub:     lp.hubAddr,
		dirs:    map[string]string{},
		running: map[string]context.CancelFunc{},
		calls:   map[string]int{},
	}
	t.Cleanup(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, cancel := range p.running {
			cancel()
		}
	})
	return p
}

func registerSandboxTarget(t *testing.T, lp *lifecyclePlatform, body map[string]any) string {
	t.Helper()
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	r := c.do(http.MethodPost, "/targets", body, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	expect(t, c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": "good-key"}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/instance-classes", nil, bearer(w.adminA), h), http.StatusOK, "")
	if err := lp.built.DB.WithScopeTx(context.Background(), store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `UPDATE instance_classes SET allowed_target_types = ARRAY['sandbox'] WHERE tenant_id = $1`, w.tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return target
}

func TestSandboxInstanceLifecycle(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	runtimeAddr, _ := startFakeRuntimeAgent(t, lp.nodePlatform)
	platform := newFakeSandboxPlatform(t, lp, runtimeAddr)
	target := setupFakeSandboxTarget(t, lp, platform, platform, 1)

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "sb", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	running := lp.waitState(t, id, "running")
	if running.str("target_id") != target || running.str("node_id") != "" {
		t.Fatalf("placement on the sandbox target: %v", running.body)
	}
	platform.mu.Lock()
	env := platform.env
	platform.mu.Unlock()
	if platform.count("ensure") != 1 || env[service.EnvInstanceTunnel] != "1" || env[service.EnvTunnelToken] == "" {
		t.Fatalf("ensure calls %d, env %v", platform.count("ensure"), env)
	}
	if !lp.hub.Connected(id) {
		t.Fatal("the instance must be connected through its tunnel")
	}
	expect(t, c.do(http.MethodPost, "/instances/"+id+":connect", nil, bearer(w.memberA), h), http.StatusOK, "")
	if got := c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h).body["sandbox"].(map[string]any)["running_instances"]; got != float64(1) {
		t.Fatalf("running instances on the target: %v", got)
	}

	var renewed []provider.Instance
	renew := func(_ context.Context, inst provider.Instance) error {
		if inst.TenantID == w.tenantA {
			renewed = append(renewed, inst)
		}
		return nil
	}
	if err := service.NewSandboxRenewer(db, []string{"e2b"}, renew, discard).RenewOnce(ctx); err != nil || len(renewed) != 0 {
		t.Fatalf("renew on other drivers: %v %v", renewed, err)
	}
	if err := service.NewSandboxRenewer(db, []string{"opensandbox"}, renew, discard).RenewOnce(ctx); err != nil ||
		len(renewed) != 1 || renewed[0].ID != id || renewed[0].TargetID != target || renewed[0].TenantID != w.tenantA {
		t.Fatalf("renew running instance: %v %v", renewed, err)
	}

	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "sb2", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	if got := lp.waitState(t, instOf(r)["id"].(string), "failed"); got.str("status_reason") != "NO_CAPACITY" {
		t.Fatalf("second instance over the concurrency limit: %v", got.body)
	}

	expect(t, c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "hibernated")
	eventually(t, "tunnel closed after pause", func() bool { return !lp.hub.Connected(id) })
	if platform.count("stop") != 1 {
		t.Fatalf("stop calls: %d", platform.count("stop"))
	}
	expect(t, c.do(http.MethodPost, "/instances/"+id+":wake", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "running")
	if platform.count("ensure") != 2 || !lp.hub.Connected(id) {
		t.Fatalf("wake: ensure calls %d, connected %v", platform.count("ensure"), lp.hub.Connected(id))
	}

	expect(t, c.do(http.MethodPut, "/lifecycle-policies/tenant/"+w.tenantA, map[string]any{"deletion_grace_hours": 24}, bearer(w.adminA), h), http.StatusOK, "")
	r = c.do(http.MethodDelete, "/instances/"+id, nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	deleteOp := opOf(r)["id"].(string)
	eventually(t, "delete operation finished", func() bool {
		return c.do(http.MethodGet, "/operations/"+deleteOp, nil, bearer(w.memberA), h).str("status") == "succeeded"
	})
	lp.waitState(t, id, "delete_pending")
	if platform.count("stop") != 2 || lp.hub.Connected(id) {
		t.Fatalf("delete must stop the sandbox: stop calls %d, connected %v", platform.count("stop"), lp.hub.Connected(id))
	}

	expect(t, c.do(http.MethodPost, "/instances/"+id+":undelete", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	expect(t, c.do(http.MethodDelete, "/lifecycle-policies/tenant/"+w.tenantA, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	expect(t, c.do(http.MethodDelete, "/instances/"+id, nil, bearer(w.memberA), h), http.StatusAccepted, "")
	eventually(t, "instance purged", func() bool { return lp.instance(w.adminA, id).status == http.StatusNotFound })
	if platform.count("delete") != 1 {
		t.Fatalf("purge must delete the sandbox once: %d", platform.count("delete"))
	}
	if got := c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h).body["sandbox"].(map[string]any)["running_instances"]; got != float64(0) {
		t.Fatalf("running instances after purge: %v", got)
	}
}
