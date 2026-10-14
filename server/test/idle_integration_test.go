//go:build integration

// 空闲休眠（M1b 任务 L3，需求文档 §5.3.1、§5.3.2）：按生效的存活时间与实例内活跃度判定，用注入的时间推进。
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
	sweep := func(at time.Time) {
		t.Helper()
		if err := sweeper.SweepIdle(context.Background(), at); err != nil {
			t.Fatal(err)
		}
	}

	// 租户策略：存活时间 10 分钟（最小值）。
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

	// 预计休眠时间：最近活跃 + 10 分钟。
	r := c.do(http.MethodGet, "/lifecycle-policies:effective?instance_id="+id, nil, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	at, err := time.Parse(time.RFC3339Nano, r.str("hibernate_at"))
	if err != nil || at.Before(start.Add(9*time.Minute)) || at.After(start.Add(11*time.Minute)) {
		t.Fatalf("hibernate_at: %v %v", r.body, err)
	}
	// 实例响应中的 hibernate_at（M3 P3）与生效策略预览一致；保持唤醒的实例推迟到保持唤醒截止之后。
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

	// 未到存活时间：不休眠。
	sweep(start.Add(5 * time.Minute))
	if s := lp.instance(w.memberA, id).str("state"); s != "running" {
		t.Fatalf("not idle long enough: %s", s)
	}

	// 已到存活时间但实例内有进行中的回合：保持运行，并记为活跃（推迟空闲计时）。
	f.rt.activity.Store(&runtimeagent.Activity{Known: true, ActiveRuns: 1})
	sweep(start.Add(11 * time.Minute))
	got := lp.instance(w.memberA, id)
	if got.str("state") != "running" {
		t.Fatalf("an active run must keep the instance running: %v", got.body)
	}
	// 读取不到实例内状态：按活跃处理。
	f.rt.activity.Store(&runtimeagent.Activity{Known: false})
	sweep(start.Add(22 * time.Minute))
	if s := lp.instance(w.memberA, id).str("state"); s != "running" {
		t.Fatalf("unknown activity must keep the instance running: %s", s)
	}
	// 终端前台进程同样保持活跃。
	f.rt.activity.Store(&runtimeagent.Activity{Known: true, TerminalProcesses: 2})
	sweep(start.Add(33 * time.Minute))
	if s := lp.instance(w.memberA, id).str("state"); s != "running" {
		t.Fatalf("a terminal process must keep the instance running: %s", s)
	}

	// 空闲：发起休眠（系统操作，写审计）；保持唤醒中的实例不受影响。
	f.rt.activity.Store(nil)
	sweep(start.Add(44 * time.Minute))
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

	// 修改存活时间：从修改时刻重新计算。保持唤醒到期后按新的存活时间休眠。
	expect(t, c.do(http.MethodPut, "/lifecycle-policies/project/"+w.p1, map[string]any{"idle_timeout_minutes": 60}, bearer(w.adminA), h), http.StatusOK, "")
	sweep(start.Add(2*time.Hour + 30*time.Minute))
	if s := lp.instance(w.memberA, keep).str("state"); s != "running" {
		t.Fatalf("keep-awake ended 30 minutes ago, below the 60-minute timeout: %s", s)
	}
	sweep(start.Add(3*time.Hour + 5*time.Minute))
	lp.waitState(t, keep, "hibernated")
}
