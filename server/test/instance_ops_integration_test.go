//go:build integration

// 休眠、唤醒、重启、保持唤醒与钉住（M1b 任务 L1，需求文档 §5.2.1、§5.3）。
package test

import (
	"net/http"
	"testing"
	"time"
)

func TestInstanceHibernateWakeRestart(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "ops", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	act := func(token, action string, body any) response {
		t.Helper()
		return c.do(http.MethodPost, "/instances/"+id+":"+action, body, bearer(token), h)
	}

	// 矩阵：运行中不能唤醒；休眠中的实例不能重启；跨租户 / 看不到的成员 404。
	expect(t, act(w.memberA, "wake", nil), http.StatusConflict, "INVALID_STATE")
	expect(t, act(w.auditorA, "hibernate", nil), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")

	// 休眠：停止容器，结束于 hibernated。
	r = act(w.memberA, "hibernate", nil)
	expect(t, r, http.StatusAccepted, "")
	if instOf(r)["state"] != "hibernating" || opOf(r)["type"] != "hibernate" {
		t.Fatalf("hibernate response: %v", r.body)
	}
	lp.waitState(t, id, "hibernated")
	expect(t, act(w.memberA, "restart", nil), http.StatusConflict, "INVALID_STATE")
	expect(t, act(w.memberA, "start", nil), http.StatusConflict, "INVALID_STATE")

	// 唤醒：再次 Ensure，结束于 running。
	ensures := f.count(f.ensures, id)
	r = act(w.memberA, "wake", nil)
	expect(t, r, http.StatusAccepted, "")
	if instOf(r)["state"] != "waking" || opOf(r)["type"] != "wake" {
		t.Fatalf("wake response: %v", r.body)
	}
	lp.waitState(t, id, "running")
	if f.count(f.ensures, id) != ensures+1 {
		t.Fatal("wake must ensure the container again")
	}

	// 重启：先停止再启动，期间为 restarting；管理员也可以重启成员的实例。
	r = act(w.adminA, "restart", nil)
	expect(t, r, http.StatusAccepted, "")
	if instOf(r)["state"] != "restarting" || opOf(r)["type"] != "restart" {
		t.Fatalf("restart response: %v", r.body)
	}
	lp.waitState(t, id, "running")
	if f.count(f.ensures, id) != ensures+2 {
		t.Fatal("restart must ensure the container again")
	}
	op := c.do(http.MethodGet, "/operations/"+opOf(r)["id"].(string), nil, bearer(w.memberA), h)
	if op.str("status") != "succeeded" {
		t.Fatalf("restart operation: %v", op.body)
	}

	// 休眠的实例被停止：直接转 stopped（不需要唤醒）。
	expect(t, act(w.memberA, "hibernate", nil), http.StatusAccepted, "")
	lp.waitState(t, id, "hibernated")
	expect(t, act(w.memberA, "stop", nil), http.StatusAccepted, "")
	lp.waitState(t, id, "stopped")

	for _, a := range []string{"hibernateInstance", "wakeInstance", "restartInstance"} {
		if auditCount(t, a, id, "success") < 1 {
			t.Fatalf("%s must be audited", a)
		}
	}
}

func TestInstanceKeepAwakeAndPin(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "awake", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	act := func(token, action string, body any) response {
		t.Helper()
		return c.do(http.MethodPost, "/instances/"+id+":"+action, body, bearer(token), h)
	}

	// 运行中：同步完成，记录截止时间。
	r = act(w.memberA, "keep-awake", map[string]any{"hours": 8})
	expect(t, r, http.StatusAccepted, "")
	until, err := time.Parse(time.RFC3339Nano, instOf(r)["keep_awake_until"].(string))
	if err != nil || opOf(r)["type"] != "keep_awake" || opOf(r)["status"] != "succeeded" ||
		until.Before(time.Now().Add(7*time.Hour)) || until.After(time.Now().Add(9*time.Hour)) {
		t.Fatalf("keep-awake response: %v", r.body)
	}
	expect(t, act(w.memberA, "keep-awake", map[string]any{"hours": 50}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, act(w.auditorA, "keep-awake", map[string]any{"hours": 1}), http.StatusNotFound, "NOT_FOUND")
	r = act(w.memberA, "keep-awake", map[string]any{"hours": 0})
	expect(t, r, http.StatusAccepted, "")
	if _, ok := instOf(r)["keep_awake_until"]; ok {
		t.Fatalf("hours 0 must clear keep-awake: %v", r.body)
	}

	// 休眠中 hours=0 只清除设置，不唤醒；正时长才同时唤醒。
	expect(t, act(w.memberA, "hibernate", nil), http.StatusAccepted, "")
	lp.waitState(t, id, "hibernated")
	ensures := f.count(f.ensures, id)
	r = act(w.memberA, "keep-awake", map[string]any{"hours": 0})
	expect(t, r, http.StatusAccepted, "")
	if instOf(r)["state"] != "hibernated" || opOf(r)["type"] != "keep_awake" || opOf(r)["status"] != "succeeded" {
		t.Fatalf("clear keep-awake on hibernated instance: %v", r.body)
	}
	if got := f.count(f.ensures, id); got != ensures {
		t.Fatalf("hours 0 woke a hibernated instance: Ensure calls %d, want %d", got, ensures)
	}
	r = act(w.memberA, "keep-awake", map[string]any{"hours": 2})
	expect(t, r, http.StatusAccepted, "")
	if instOf(r)["state"] != "waking" || opOf(r)["type"] != "wake" || instOf(r)["keep_awake_until"] == nil {
		t.Fatalf("keep-awake on hibernated: %v", r.body)
	}
	lp.waitState(t, id, "running")
	if auditCount(t, "keepInstanceAwake", id, "success") != 4 {
		t.Fatal("keepInstanceAwake must be audited")
	}

	// 钉住：只有管理员；所有者 403；过渡状态也可以操作。
	expect(t, act(w.memberA, "pin", nil), http.StatusForbidden, "PERMISSION_DENIED")
	r = act(w.adminA, "pin", nil)
	expect(t, r, http.StatusOK, "")
	if r.body["pinned"] != true {
		t.Fatalf("pin: %v", r.body)
	}
	expect(t, act(w.memberA, "stop", nil), http.StatusAccepted, "")
	r = act(w.adminA, "unpin", nil)
	expect(t, r, http.StatusOK, "")
	if r.body["pinned"] != false {
		t.Fatalf("unpin: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+id+":pin", nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	if auditCount(t, "pinInstance", id, "success") != 1 || auditCount(t, "unpinInstance", id, "success") != 1 ||
		auditCount(t, "pinInstance", id, "failure") != 2 { // 所有者 403 与跨租户 404 都记为失败
		t.Fatal("pin / unpin must be audited")
	}
}
