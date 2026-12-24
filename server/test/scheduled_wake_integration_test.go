//go:build integration

package test

import (
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
)

func TestScheduledWake(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	built := lp.built
	rec := audit.NewRecorder(clock.Real{})
	sweeper := service.NewIdleService(db, built.Lifecycle.Queue, built.Lifecycle.Controller, rec, slog.New(slog.DiscardHandler))
	waker := service.NewInstanceService(db, rec, clock.Real{}, built.Lifecycle.Queue, service.ConnectOptions{})
	sweeper.SetScheduledWaker(waker)
	sweep := func(at time.Time) {
		t.Helper()
		if err := sweeper.SweepIdle(context.Background(), at); err != nil {
			t.Fatal(err)
		}
	}
	nextRun := func(id string) pgtype.Timestamptz {
		t.Helper()
		var at pgtype.Timestamptz
		tx, err := db.DB().Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		_, _ = tx.Exec(`SELECT set_config('app.platform_scope', 'on', true)`)
		if err := tx.QueryRow(`SELECT next_scheduled_run_at FROM agent_instances WHERE id = $1`, id).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}

	expect(t, c.do(http.MethodPut, "/lifecycle-policies/tenant/"+w.tenantA, map[string]any{"idle_timeout_minutes": 10}, bearer(w.adminA), h), http.StatusOK, "")
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "cron", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	start := time.Now()

	soon := start.Add(20 * time.Minute)
	f.rt.activity.Store(&runtimeagent.Activity{Known: true, NextScheduledRunAt: &soon})
	sweep(start.Add(11 * time.Minute))
	if s := lp.instance(w.memberA, id).str("state"); s != "running" {
		t.Fatalf("an imminent scheduled task must keep the instance running: %s", s)
	}

	later := start.Add(60 * time.Minute)
	f.rt.activity.Store(&runtimeagent.Activity{Known: true, NextScheduledRunAt: &later})
	sweep(start.Add(22 * time.Minute))
	lp.waitState(t, id, "hibernated")
	if at := nextRun(id); !at.Valid || !at.Time.Equal(later.Truncate(time.Microsecond)) {
		t.Fatalf("next scheduled run recorded at hibernation: %+v, want %v", at, later)
	}

	sweep(start.Add(50 * time.Minute))
	if s := lp.instance(w.memberA, id).str("state"); s != "hibernated" {
		t.Fatalf("woke too early: %s", s)
	}
	owner := mustUserID(t, c, w.memberA)
	for _, tc := range []struct {
		block, restore, key string
		code                errs.Code
	}{
		{"UPDATE tenants SET status='suspended' WHERE id=$1", "UPDATE tenants SET status='active' WHERE id=$1", w.tenantA, errs.CodeTenantSuspended},
		{"UPDATE users SET status='disabled' WHERE id=$1", "UPDATE users SET status='active' WHERE id=$1", owner, errs.CodeAccountDisabled},
		{"UPDATE agent_instances SET policy_remote_pending=true WHERE id=$1", "UPDATE agent_instances SET policy_remote_pending=false WHERE id=$1", id, errs.CodeT3PolicyBlocked},
	} {
		t.Run(string(tc.code), func(t *testing.T) {
			tx, err := db.DB().Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if _, err := tx.Exec("SELECT set_config('app.platform_scope','on',true)"); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec("SELECT id FROM agent_instances WHERE id=$1 FOR UPDATE", id); err != nil {
				t.Fatal(err)
			}
			result := make(chan error, 1)
			go func() { result <- waker.WakeForSchedule(t.Context(), w.tenantA, id) }()
			waitForBlockedSQL(t, "%LockInstance%", 1)
			if _, err := tx.Exec(tc.block, tc.key); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			defer execPlatform(t, tc.restore, tc.key)
			if err := <-result; err == nil || errs.From(err).Code != tc.code {
				t.Fatalf("scheduled wake after lock wait = %v, want %s", err, tc.code)
			}
			if at := nextRun(id); !at.Valid || !at.Time.Equal(later.Truncate(time.Microsecond)) || auditCount(t, "wakeInstance", id, "success") != 0 {
				t.Fatal("blocked scheduled wake consumed the scheduled run")
			}
		})
	}
	sweep(start.Add(58 * time.Minute))
	lp.waitState(t, id, "running")
	if nextRun(id).Valid {
		t.Fatal("the recorded run must be cleared after waking")
	}
	l := c.do(http.MethodGet, "/audit-logs?action=wakeInstance&resource_id="+id, nil, bearer(w.adminA), h)
	items, _ := l.body["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["actor_type"] != "system" {
		t.Fatalf("scheduled wake audit: %v", l.body)
	}
	sweep(start.Add(59 * time.Minute))
	if n := auditCount(t, "wakeInstance", id, "success"); n != 1 {
		t.Fatalf("wake audits: %d", n)
	}
}
