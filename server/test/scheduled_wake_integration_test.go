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
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
)

// 定时任务唤醒（M6 J）：T3 定时任务即将到期时不休眠；休眠的实例在下次运行前被平台唤醒。
func TestScheduledWake(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	built := lp.built
	rec := audit.NewRecorder(clock.Real{})
	sweeper := service.NewIdleService(db, built.Lifecycle.Queue, built.Lifecycle.Controller, rec, slog.New(slog.DiscardHandler))
	sweeper.SetScheduledWaker(service.NewInstanceService(db, rec, clock.Real{}, built.Lifecycle.Queue, service.ConnectOptions{}))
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

	// 定时任务 9 分钟后运行：已过存活时间也不休眠（记为活跃）。
	soon := start.Add(20 * time.Minute)
	f.rt.activity.Store(&runtimeagent.Activity{Known: true, NextScheduledRunAt: &soon})
	sweep(start.Add(11 * time.Minute))
	if s := lp.instance(w.memberA, id).str("state"); s != "running" {
		t.Fatalf("an imminent scheduled task must keep the instance running: %s", s)
	}

	// 下一次在 1 小时后：照常休眠，并记下运行时间。
	later := start.Add(60 * time.Minute)
	f.rt.activity.Store(&runtimeagent.Activity{Known: true, NextScheduledRunAt: &later})
	sweep(start.Add(22 * time.Minute))
	lp.waitState(t, id, "hibernated")
	if at := nextRun(id); !at.Valid || !at.Time.Equal(later.Truncate(time.Microsecond)) {
		t.Fatalf("next scheduled run recorded at hibernation: %+v, want %v", at, later)
	}

	// 未到唤醒时刻（运行前 3 分钟）：保持休眠。
	sweep(start.Add(50 * time.Minute))
	if s := lp.instance(w.memberA, id).str("state"); s != "hibernated" {
		t.Fatalf("woke too early: %s", s)
	}
	// 到唤醒时刻：系统唤醒并写审计，清除记录。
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
	// 再次检查不重复唤醒。
	sweep(start.Add(59 * time.Minute))
	if n := auditCount(t, "wakeInstance", id, "success"); n != 1 {
		t.Fatalf("wake audits: %d", n)
	}
}
