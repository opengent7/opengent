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

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type fakeSessionPlatform struct {
	*fakeSandboxPlatform
	cap time.Duration

	smu       sync.Mutex
	deadlines map[string]time.Time
	disk      map[string]string
	creates   []bool
}

var _ sandbox.SessionLimiter = (*fakeSessionPlatform)(nil)

func newFakeSessionPlatform(t *testing.T, lp *lifecyclePlatform, runtimeAddr string) *fakeSessionPlatform {
	inner := &fakeSandboxPlatform{t: t, runtime: runtimeAddr, enroll: lp.enrollAddr, hub: lp.hubAddr, dirs: map[string]string{}, running: map[string]context.CancelFunc{}, calls: map[string]int{}}
	t.Cleanup(func() {
		inner.mu.Lock()
		defer inner.mu.Unlock()
		for _, cancel := range inner.running {
			cancel()
		}
	})
	return &fakeSessionPlatform{fakeSandboxPlatform: inner, cap: 24 * time.Hour, deadlines: map[string]time.Time{}, disk: map[string]string{}}
}

func (f *fakeSessionPlatform) Ensure(ctx context.Context, tgt sandbox.Target, r provider.EnsureRequest) error {
	id := r.Instance.ID
	f.smu.Lock()
	f.creates = append(f.creates, r.AllowCreateData)
	if _, ok := f.disk[id]; !ok {
		if !r.AllowCreateData {
			f.smu.Unlock()
			return errors.New("fake: the sandbox data is missing and the request does not allow creating it")
		}
		f.disk[id] = "initial"
	}
	f.smu.Unlock()
	if err := f.fakeSandboxPlatform.Ensure(ctx, tgt, r); err != nil {
		return err
	}
	f.smu.Lock()
	defer f.smu.Unlock()
	if _, ok := f.deadlines[id]; !ok {
		f.deadlines[id] = time.Now().UTC().Add(f.cap)
	}
	return nil
}

func (f *fakeSessionPlatform) Stop(ctx context.Context, tgt sandbox.Target, r provider.StopRequest) error {
	f.smu.Lock()
	delete(f.deadlines, r.Instance.ID)
	f.smu.Unlock()
	return f.fakeSandboxPlatform.Stop(ctx, tgt, r)
}

func (f *fakeSessionPlatform) Delete(ctx context.Context, tgt sandbox.Target, r provider.DeleteRequest) error {
	f.smu.Lock()
	delete(f.deadlines, r.Instance.ID)
	delete(f.disk, r.Instance.ID)
	f.smu.Unlock()
	return f.fakeSandboxPlatform.Delete(ctx, tgt, r)
}

func (f *fakeSessionPlatform) SessionDeadline(_ context.Context, _ sandbox.Target, inst provider.Instance) (time.Time, bool, error) {
	f.smu.Lock()
	defer f.smu.Unlock()
	d, ok := f.deadlines[inst.ID]
	return d, ok, nil
}

func (f *fakeSessionPlatform) deadline(id string) time.Time {
	f.smu.Lock()
	defer f.smu.Unlock()
	return f.deadlines[id]
}

func (f *fakeSessionPlatform) write(id, data string) {
	f.smu.Lock()
	defer f.smu.Unlock()
	f.disk[id] = data
}

func (f *fakeSessionPlatform) read(id string) string {
	f.smu.Lock()
	defer f.smu.Unlock()
	return f.disk[id]
}

func (f *fakeSessionPlatform) createFlags() []bool {
	f.smu.Lock()
	defer f.smu.Unlock()
	return slices.Clone(f.creates)
}

func sessionTarget(t *testing.T, lp *lifecyclePlatform, f *fakeSessionPlatform, driver string, body map[string]any) string {
	t.Helper()
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	lp.built.Lifecycle.Sandboxes.Drivers[driver] = f
	lp.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{driver: f})
	r := c.do(http.MethodPost, "/targets", body, bearer(w.adminA), h)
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
	return target
}

func sessionInstance(t *testing.T, lp *lifecyclePlatform, name string) string {
	t.Helper()
	r := lp.c.do(http.MethodPost, "/instances", map[string]any{"name": name, "project_id": lp.w.p1}, bearer(lp.w.memberA), tenantHeader(lp.w.slugA))
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	return id
}

func countDrains(rt *fakeRuntime) int {
	n := 0
	for _, e := range rt.eventSnapshot() {
		if e == "drain" {
			n++
		}
	}
	return n
}

func TestSandboxSessionIdleRestart(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	runtimeAddr, rt := startFakeRuntimeAgent(t, lp.nodePlatform)
	f := newFakeSessionPlatform(t, lp, runtimeAddr)
	sessionTarget(t, lp, f, "e2b", map[string]any{"name": "e2b", "type": "sandbox", "sandbox": map[string]any{
		"driver": "e2b", "hosting": "self-hosted", "endpoint": "http://10.20.0.5:3000", "max_concurrency": 2,
	}})
	id := sessionInstance(t, lp, "sess")
	f.write(id, "workspace edits")
	sweep := lp.built.SandboxSessions

	if got := lp.instance(w.memberA, id); got.body["session_deadline"] != nil {
		t.Fatalf("the deadline is shown before it was read: %v", got.body)
	}
	if err := sweep.SweepSessions(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	deadline := f.deadline(id)
	r := lp.instance(w.memberA, id)
	gotDeadline, _ := time.Parse(time.RFC3339Nano, r.str("session_deadline"))
	planned, _ := time.Parse(time.RFC3339Nano, r.str("planned_restart_at"))
	if !gotDeadline.Equal(deadline.Truncate(time.Microsecond)) || planned.Before(deadline.Add(-31*time.Minute)) || !planned.Before(deadline.Add(-19*time.Minute)) {
		t.Fatalf("session times: deadline %v (want %v), planned %v", r.body["session_deadline"], deadline, r.body["planned_restart_at"])
	}
	list := c.do(http.MethodGet, "/instances?scope=tenant", nil, bearer(w.adminA), h)
	expect(t, list, http.StatusOK, "")
	found := false
	for _, it := range list.body["items"].([]any) {
		if m := it.(map[string]any); m["id"] == id {
			found = m["session_deadline"] == r.body["session_deadline"] && m["planned_restart_at"] == r.body["planned_restart_at"]
		}
	}
	if !found {
		t.Fatalf("list: %v", list.body)
	}
	expect(t, c.do(http.MethodGet, "/instances/"+id, nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/instances/"+id, nil, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")

	stops, drains := f.count("stop"), countDrains(rt)
	if err := sweep.SweepSessions(ctx, deadline.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	rt.activity.Store(&runtimeagent.Activity{Known: true, ActiveRuns: 1})
	if err := sweep.SweepSessions(ctx, deadline.Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := lp.instance(w.adminA, id).str("state"); got != "running" || f.count("stop") != stops {
		t.Fatalf("a busy instance in the window must not restart: %s, stops %d", got, f.count("stop"))
	}

	rt.activity.Store(nil)
	if err := sweep.SweepSessions(ctx, deadline.Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := lp.instance(w.adminA, id).str("state"); got != "restarting" && got != "running" {
		t.Fatalf("idle restart not started: %s", got)
	}
	eventually(t, "restart completes", func() bool {
		return f.count("stop") == stops+1 && lp.instance(w.adminA, id).str("state") == "running"
	})
	if f.count("delete") != 0 || f.read(id) != "workspace edits" || countDrains(rt) != drains+1 {
		t.Fatalf("restart must keep data: deletes %d, data %q, drains %d→%d", f.count("delete"), f.read(id), drains, countDrains(rt))
	}
	creates := f.createFlags()
	if len(creates) != 2 || !creates[0] || creates[1] {
		t.Fatalf("only the first start may create data: %v", creates)
	}
	if !lp.hub.Connected(id) {
		t.Fatal("the instance must reconnect after the restart")
	}
	assertCount(t, `SELECT count(*) FROM audit_logs WHERE action = 'restartInstance' AND resource_id = $1 AND params_digest->>'mode' = 'idle' AND params_digest->>'reason' = 'platform_session_limit'`, id, 1)
	assertCount(t, `SELECT count(*) FROM notifications WHERE type = 'instance.platform_session_limit' AND data->>'instance_id' = $1`, id, 0)
	assertCount(t, `SELECT count(*) FROM instance_events WHERE instance_id = $1 AND type = 'instance.warning' AND data->>'code' = 'platform_session_limit'`, id, 0)

	if got := lp.instance(w.memberA, id); got.body["session_deadline"] != nil {
		t.Fatalf("the deadline of the previous session is still shown: %v", got.body)
	}
	if err := sweep.SweepSessions(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	next, _ := time.Parse(time.RFC3339Nano, lp.instance(w.memberA, id).str("session_deadline"))
	if !next.After(deadline) {
		t.Fatalf("new session deadline %v must be after %v", next, deadline)
	}
}

func TestSandboxSessionForcedRestart(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	ctx := context.Background()
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	runtimeAddr, rt := startFakeRuntimeAgent(t, lp.nodePlatform)
	f := newFakeSessionPlatform(t, lp, runtimeAddr)
	var planID string
	if err := platformRow(`SELECT plan_id FROM tenants WHERE id = $1`, w.tenantA).Scan(&planID); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodPatch, "/plans/"+planID, map[string]any{"allow_saas_sandbox": true}, bearer(w.super)), http.StatusOK, "")
	t.Cleanup(func() {
		c.do(http.MethodPatch, "/plans/"+planID, map[string]any{"allow_saas_sandbox": false}, bearer(w.super))
	})
	target := sessionTarget(t, lp, f, "vercel", map[string]any{"name": "vercel", "type": "sandbox", "sandbox": map[string]any{
		"driver": "vercel", "hosting": "saas", "endpoint": "https://api.vercel.com", "max_concurrency": 2, "region": "US East",
		"data_processor": "Vercel Inc.", "acknowledge_data_processing": true, "options": map[string]any{"team_id": "team_x", "project_id": "prj_x"},
	}})
	id := sessionInstance(t, lp, "busy")
	f.write(id, "long task state")
	rt.activity.Store(&runtimeagent.Activity{Known: true, ActiveRuns: 1, TerminalProcesses: 1})
	sweep := lp.built.SandboxSessions
	if err := sweep.SweepSessions(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	deadline := f.deadline(id)
	if lp.instance(w.memberA, id).body["session_deadline"] == nil {
		t.Fatal("session deadline not recorded")
	}

	var projectID string
	if err := platformRow(`SELECT project_id FROM agent_instances WHERE id = $1`, id).Scan(&projectID); err != nil {
		t.Fatal(err)
	}
	opID := ids.New(ids.Operation)
	if _, err := platformExec(`INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, actor_type) VALUES ($1, $2, $3, $4, 'stop', 'running', 'system')`,
		opID, w.tenantA, projectID, id); err != nil {
		t.Fatal(err)
	}
	stops := f.count("stop")
	if err := sweep.SweepSessions(ctx, deadline.Add(-4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := lp.instance(w.adminA, id).str("state"); got != "running" || f.count("stop") != stops {
		t.Fatalf("a conflicting operation must postpone the restart: %s", got)
	}
	assertCount(t, `SELECT count(*) FROM audit_logs WHERE action = 'restartInstance' AND resource_id = $1`, id, 0)
	if _, err := platformExec(`UPDATE operations SET status = 'succeeded', finished_at = now() WHERE id = $1`, opID); err != nil {
		t.Fatal(err)
	}

	if err := sweep.SweepSessions(ctx, deadline.Add(-4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "forced restart completes", func() bool {
		return f.count("stop") == stops+1 && lp.instance(w.adminA, id).str("state") == "running"
	})
	if f.count("delete") != 0 || f.read(id) != "long task state" {
		t.Fatalf("forced restart must keep data: deletes %d, data %q", f.count("delete"), f.read(id))
	}
	assertCount(t, `SELECT count(*) FROM audit_logs WHERE action = 'restartInstance' AND resource_id = $1 AND params_digest->>'mode' = 'forced'`, id, 1)
	assertCount(t, `SELECT count(*) FROM instance_events WHERE instance_id = $1 AND type = 'instance.warning' AND data->>'code' = 'platform_session_limit'`, id, 1)
	assertCount(t, `SELECT count(*) FROM instance_events WHERE instance_id = $1 AND type = 'instance.warning' AND data->>'target_id' = '`+target+`'`, id, 1)
	r := c.do(http.MethodGet, "/me/notifications", nil, bearer(w.memberA))
	expect(t, r, http.StatusOK, "")
	var note map[string]any
	for _, it := range r.body["items"].([]any) {
		if m := it.(map[string]any); m["type"] == "instance.platform_session_limit" {
			note = m
		}
	}
	if note == nil || note["title"] == "" || note["body"] == "" {
		t.Fatalf("owner notification: %v", r.body)
	}
	assertCount(t, `SELECT count(*) FROM notifications WHERE type = 'instance.platform_session_limit' AND data->>'instance_id' = $1`, id, 1)
}

func TestSandboxSessionRestartConcurrency(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) { cfg.Sandbox.SessionMaxRestarts = 1 })
	c, w := lp.c, lp.w
	ctx := context.Background()
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	runtimeAddr, _ := startFakeRuntimeAgent(t, lp.nodePlatform)
	f := newFakeSessionPlatform(t, lp, runtimeAddr)
	sessionTarget(t, lp, f, "e2b", map[string]any{"name": "e2b", "type": "sandbox", "sandbox": map[string]any{
		"driver": "e2b", "hosting": "self-hosted", "endpoint": "http://10.20.0.6:3000", "max_concurrency": 3,
	}})
	a, b := sessionInstance(t, lp, "a"), sessionInstance(t, lp, "b")
	sweep := lp.built.SandboxSessions
	if err := sweep.SweepSessions(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := platformExec(`UPDATE agent_instances SET state = 'restarting' WHERE id = $1`, a); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = platformExec(`UPDATE agent_instances SET state = 'running' WHERE id = $1`, a) })
	deadline := f.deadline(b)
	if err := sweep.SweepSessions(ctx, deadline.Add(-15*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := lp.instance(w.adminA, b).str("state"); got != "running" {
		t.Fatalf("the idle restart must wait for the target's restart slot: %s", got)
	}
	if err := sweep.SweepSessions(ctx, deadline.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := lp.instance(w.adminA, b).str("state"); got != "restarting" && got != "running" {
		t.Fatalf("forced restart: %s", got)
	}
	assertCount(t, `SELECT count(*) FROM audit_logs WHERE action = 'restartInstance' AND resource_id = $1 AND params_digest->>'mode' = 'forced'`, b, 1)
	eventually(t, "forced restart completes", func() bool { return lp.instance(w.adminA, b).str("state") == "running" })
}

type stopCaps struct{ *fakeSessionPlatform }

func (stopCaps) Capabilities() provider.Capabilities {
	return provider.Capabilities{Hibernate: provider.HibernateStop}
}

func insertHibernatedInstance(t *testing.T, lp *lifecyclePlatform, target string) string {
	t.Helper()
	id := ids.New(ids.Instance)
	if _, err := platformExec(`
		INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, instance_class, cpu_millis, memory_bytes, disk_bytes,
		    runtime_version_id, image, sandbox_level, target_id, state, desired_state, actual_state)
		SELECT $1, $2, $3, $4, $1, 'standard-2c4g', 2000, 4294967296, 21474836480, id, image_ref, 'standard', $5,
		    'hibernated', 'hibernated', 'hibernated'
		FROM runtime_versions WHERE is_default LIMIT 1`, id, lp.w.tenantA, lp.w.p1, mustUserID(t, lp.c, lp.w.memberA), target); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestSandboxInstanceWakeHints(t *testing.T) {
	const margin = 12 * time.Minute
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		// 测试配置不经 koanf 默认值，须同时补全窗口设置。
		cfg.Sandbox.SessionRestartWindow, cfg.Sandbox.SessionForceMargin = 30*time.Minute, margin
		cfg.Sandbox.SessionIdleQuiet, cfg.Sandbox.SessionRestartJitter = 10*time.Minute, 10*time.Minute
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	runtimeAddr, _ := startFakeRuntimeAgent(t, lp.nodePlatform)
	f := newFakeSessionPlatform(t, lp, runtimeAddr)
	target := sessionTarget(t, lp, f, "e2b", map[string]any{"name": "e2b", "type": "sandbox", "sandbox": map[string]any{
		"driver": "e2b", "hosting": "self-hosted", "endpoint": "http://10.20.0.7:3000", "max_concurrency": 2,
	}})
	id := sessionInstance(t, lp, "hints")

	sandboxOf := func(r response) map[string]any {
		t.Helper()
		expect(t, r, http.StatusOK, "")
		m, _ := r.body["sandbox"].(map[string]any)
		return m
	}
	r := lp.instance(w.memberA, id)
	if s := sandboxOf(r); s["wake"] != "warm" || s["upgrade_apply"] != "on_rebuild" || len(s) != 2 || r.body["forced_restart_at"] != nil {
		t.Fatalf("pause target: %v", r.body)
	}

	if err := lp.built.SandboxSessions.SweepSessions(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	r = lp.instance(w.memberA, id)
	deadline, _ := time.Parse(time.RFC3339Nano, r.str("session_deadline"))
	planned, _ := time.Parse(time.RFC3339Nano, r.str("planned_restart_at"))
	forced, err := time.Parse(time.RFC3339Nano, r.str("forced_restart_at"))
	if err != nil || deadline.IsZero() || !forced.Equal(deadline.Add(-margin)) || !planned.Before(forced) {
		t.Fatalf("forced restart: deadline %v, planned %v, forced %v (%v)", deadline, planned, forced, err)
	}
	listed := func(token string, hdr opt) map[string]any {
		t.Helper()
		l := c.do(http.MethodGet, "/instances", nil, bearer(token), hdr)
		expect(t, l, http.StatusOK, "")
		for _, it := range l.body["items"].([]any) {
			if m := it.(map[string]any); m["id"] == id {
				return m
			}
		}
		return nil
	}
	if m := listed(w.memberA, h); m == nil || m["forced_restart_at"] != r.body["forced_restart_at"] || m["sandbox"].(map[string]any)["wake"] != "warm" ||
		m["sandbox"].(map[string]any)["upgrade_apply"] != "on_rebuild" {
		t.Fatalf("list: %v", m)
	}

	expect(t, putSandboxUpgradeApply(c, w, w.adminA, "auto_rebuild"), http.StatusOK, "")
	if s := sandboxOf(lp.instance(w.memberA, id)); s["upgrade_apply"] != "auto_rebuild" || s["upgrade_pending"] != nil {
		t.Fatalf("upgrade_apply follows the tenant policy: %v", s)
	}
	if m := listed(w.memberA, h); m == nil || m["sandbox"].(map[string]any)["upgrade_apply"] != "auto_rebuild" {
		t.Fatalf("list upgrade_apply: %v", m)
	}
	expect(t, putSandboxUpgradeApply(c, w, w.adminA, "on_rebuild"), http.StatusOK, "")

	lp.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"e2b": stopCaps{f}})
	if s := sandboxOf(lp.instance(w.memberA, id)); s["wake"] != "cold" {
		t.Fatalf("stop target: %v", s)
	}

	expect(t, c.do(http.MethodPut, "/targets/"+target+"/visibility", map[string]any{"mode": "projects", "project_ids": []string{w.p3}}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	if s := sandboxOf(lp.instance(w.memberA, id)); s["wake"] != "cold" || s["upgrade_apply"] != "on_rebuild" || len(s) != 2 {
		t.Fatalf("an unassigned target still gives the wake hint, and nothing else: %v", s)
	}

	expect(t, c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "hibernated")
	r = lp.instance(w.memberA, id)
	if s := sandboxOf(r); s["wake"] != "cold" || r.body["forced_restart_at"] != nil || r.body["session_deadline"] != nil {
		t.Fatalf("hibernated: %v", r.body)
	}

	expect(t, c.do(http.MethodGet, "/instances/"+id, nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/instances/"+id, nil, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")
	if m := listed(w.memberB, tenantHeader(w.slugB)); m != nil {
		t.Fatalf("another tenant lists the instance: %v", m)
	}

	pool := c.do(http.MethodPost, "/targets", map[string]any{"name": "pool-" + ids.New(ids.Target)[4:12], "type": "docker"}, bearer(w.super), tenantHeader("platform-pool"))
	expect(t, pool, http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/pool-grants", map[string]any{"target_id": pool.str("id"), "tenant_id": w.tenantA}, bearer(w.super)), http.StatusCreated, "")
	docker := c.do(http.MethodPost, "/targets", map[string]any{"name": "docker", "type": "docker"}, bearer(w.adminA), h)
	expect(t, docker, http.StatusCreated, "")
	for _, tgt := range []string{pool.str("id"), docker.str("id")} {
		other := insertHibernatedInstance(t, lp, tgt)
		r := lp.instance(w.memberA, other)
		expect(t, r, http.StatusOK, "")
		if _, ok := r.body["sandbox"]; ok || r.body["forced_restart_at"] != nil || r.str("target_id") != tgt {
			t.Fatalf("instance on non-sandbox target %s: %v", tgt, r.body)
		}
	}
}
