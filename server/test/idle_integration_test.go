//go:build integration

package test

import (
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
)

func TestIdleHibernation(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	built := lp.built
	sweeper := service.NewIdleService(db, built.Lifecycle.Queue, built.Lifecycle.Controller,
		audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
	sweeper.SetIdleDrainer(built.Lifecycle.Controller)
	sweep := func(at time.Time) {
		t.Helper()
		if err := sweeper.SweepIdle(context.Background(), at); err != nil {
			t.Fatal(err)
		}
	}

	expect(t, c.do(http.MethodPut, "/lifecycle-policies/tenant/"+w.tenantA, map[string]any{"idle_timeout_minutes": 10}, bearer(w.adminA), h), http.StatusOK, "")
	create := func(name string) string {
		r := c.do(http.MethodPost, "/instances", map[string]any{"name": name, "project_id": w.p1}, bearer(w.memberA), h)
		expect(t, r, http.StatusAccepted, "")
		id := instOf(r)["id"].(string)
		lp.waitState(t, id, "running")
		return id
	}
	id := create("idle")
	keep := create("awake")
	expect(t, c.do(http.MethodPost, "/instances/"+keep+":keep-awake", map[string]any{"hours": 2}, bearer(w.memberA), h), http.StatusAccepted, "")
	start := time.Now()

	r := c.do(http.MethodGet, "/lifecycle-policies:effective?instance_id="+id, nil, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	at, err := time.Parse(time.RFC3339Nano, r.str("hibernate_at"))
	if err != nil || at.Before(start.Add(9*time.Minute)) || at.After(start.Add(11*time.Minute)) {
		t.Fatalf("hibernate_at: %v %v", r.body, err)
	}
	if got := lp.instance(w.memberA, id).str("hibernate_at"); got != r.str("hibernate_at") {
		t.Fatalf("instance hibernate_at %q, effective %q", got, r.str("hibernate_at"))
	}
	list := c.do(http.MethodGet, "/instances?scope=mine", nil, bearer(w.memberA), h).body["items"].([]any)
	for _, it := range list {
		m := it.(map[string]any)
		hat, _ := m["hibernate_at"].(string)
		switch m["id"] {
		case id:
			if hat != r.str("hibernate_at") {
				t.Fatalf("list hibernate_at %q, effective %q", hat, r.str("hibernate_at"))
			}
		case keep:
			if parsed, err := time.Parse(time.RFC3339Nano, hat); err != nil || parsed.Before(start.Add(2*time.Hour)) {
				t.Fatalf("keep-awake instance hibernate_at: %q", hat)
			}
		}
	}

	sweep(start.Add(5 * time.Minute))
	if s := lp.instance(w.memberA, id).str("state"); s != "running" {
		t.Fatalf("not idle long enough: %s", s)
	}

	f.rt.activity.Store(&runtimeagent.Activity{Known: true, ActiveRuns: 1})
	sweep(start.Add(11 * time.Minute))
	got := lp.instance(w.memberA, id)
	if got.str("state") != "running" {
		t.Fatalf("an active run must keep the instance running: %v", got.body)
	}
	f.rt.activity.Store(&runtimeagent.Activity{Known: false})
	sweep(start.Add(22 * time.Minute))
	if s := lp.instance(w.memberA, id).str("state"); s != "running" {
		t.Fatalf("unknown activity must keep the instance running: %s", s)
	}
	f.rt.activity.Store(&runtimeagent.Activity{Known: true, TerminalProcesses: 2})
	sweep(start.Add(33 * time.Minute))
	if s := lp.instance(w.memberA, id).str("state"); s != "running" {
		t.Fatalf("a terminal process must keep the instance running: %s", s)
	}
	f.rt.activity.Store(&runtimeagent.Activity{Known: true, QueuedRuns: 1})
	sweep(start.Add(44 * time.Minute))
	if s := lp.instance(w.memberA, id).str("state"); s != "running" {
		t.Fatalf("a queued run must keep the instance running: %s", s)
	}
	f.rt.activity.Store(&runtimeagent.Activity{Known: true, BackgroundTasks: 1})
	sweep(start.Add(55 * time.Minute))
	if s := lp.instance(w.memberA, id).str("state"); s != "running" {
		t.Fatalf("a background task must keep the instance running: %s", s)
	}
	recentEnded := start.Add(62 * time.Minute)
	f.rt.activity.Store(&runtimeagent.Activity{Known: true, LastWorkEndedAt: &recentEnded})
	sweep(start.Add(66 * time.Minute))
	if s := lp.instance(w.memberA, id).str("state"); s != "running" {
		t.Fatalf("recent last_work_ended_at must require a full idle window after work ends: %s", s)
	}

	// Simulate a task starting right as the conditional drain runs: hibernation must abort without stopping.
	f.rt.activity.Store(nil)
	f.rt.mu.Lock()
	f.rt.onDrain = func(_ string) {
		f.rt.activity.Store(&runtimeagent.Activity{Known: true, ActiveWorkflows: 1})
	}
	f.rt.mu.Unlock()
	sweep(start.Add(78 * time.Minute))
	if s := lp.instance(w.memberA, id).str("state"); s != "running" {
		t.Fatalf("task arriving during conditional drain must abort hibernation: %s", s)
	}
	f.rt.mu.Lock()
	f.rt.onDrain = nil
	f.rt.mu.Unlock()

	f.rt.activity.Store(nil)
	sweep(start.Add(90 * time.Minute))
	lp.waitState(t, id, "hibernated")
	if s := lp.instance(w.memberA, keep).str("state"); s != "running" {
		t.Fatalf("keep-awake instance must stay running: %s", s)
	}
	if auditCount(t, "hibernateInstance", id, "success") != 1 {
		t.Fatal("idle hibernation must be audited")
	}
	r = c.do(http.MethodGet, "/audit-logs?action=hibernateInstance&resource_id="+id, nil, bearer(w.adminA), h)
	if items := r.body["items"].([]any); len(items) != 1 || items[0].(map[string]any)["actor_type"] != "system" {
		t.Fatalf("idle hibernation audit: %v", r.body)
	}

	expect(t, c.do(http.MethodPut, "/lifecycle-policies/project/"+w.p1, map[string]any{"idle_timeout_minutes": 60}, bearer(w.adminA), h), http.StatusOK, "")
	sweep(start.Add(2*time.Hour + 30*time.Minute))
	if s := lp.instance(w.memberA, keep).str("state"); s != "running" {
		t.Fatalf("keep-awake ended 30 minutes ago, below the 60-minute timeout: %s", s)
	}
	sweep(start.Add(3*time.Hour + 5*time.Minute))
	lp.waitState(t, keep, "hibernated")
}
