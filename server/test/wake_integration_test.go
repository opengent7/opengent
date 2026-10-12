//go:build integration

// 访问唤醒（M1b 任务 L4，需求文档 §5.3.3、§7.4）：经 Gateway 访问休眠的实例时唤醒（并发只唤醒一次），
// 未通过平台层鉴权的访问不触发唤醒，唤醒失败返回 INSTANCE_WAKE_FAILED。
package test

import (
	"net/http"
	"sync"
	"testing"
)

func TestWakeOnAccess(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	f.forward = startFakeForward(t, lp.nodePlatform)
	gw := startGateway(t, lp)

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "sleepy", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	host := id + "." + envDomain
	owner := map[string]string{"X-OpenGent-Authorization": "Bearer " + w.memberA}
	hibernate := func() {
		t.Helper()
		expect(t, c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
		lp.waitState(t, id, "hibernated")
	}
	wakes := func() int {
		t.Helper()
		r := c.do(http.MethodGet, "/audit-logs?action=wakeInstance&resource_id="+id, nil, bearer(w.adminA), h)
		return len(r.body["items"].([]any))
	}
	hibernate()

	// 未通过鉴权的访问不触发唤醒。
	if resp, _ := gwRequest(t, gw, http.MethodGet, host, "/", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d", resp.StatusCode)
	}
	if resp, _ := gwRequest(t, gw, http.MethodGet, host, "/", map[string]string{"X-OpenGent-Authorization": "Bearer " + w.adminA}); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("non-owner: %d", resp.StatusCode)
	}
	if s := lp.instance(w.memberA, id).str("state"); s != "hibernated" || wakes() != 0 {
		t.Fatalf("unauthorized access must not wake the instance: %s", s)
	}

	// 并发访问：都返回 503 INSTANCE_WAKING（Retry-After: 3），只发起一次唤醒。
	var wg sync.WaitGroup
	codes := make([]string, 8)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, body := gwRequest(t, gw, http.MethodGet, host, "/", owner)
			if resp.StatusCode == http.StatusServiceUnavailable && resp.Header.Get("Retry-After") == "3" {
				codes[i] = errCode(body)
			}
		}()
	}
	wg.Wait()
	for i, code := range codes {
		if code != "INSTANCE_WAKING" {
			t.Fatalf("request %d: %q", i, code)
		}
	}
	lp.waitState(t, id, "running")
	if n := wakes(); n != 1 {
		t.Fatalf("concurrent access must wake once, got %d", n)
	}
	if resp, _ := gwRequest(t, gw, http.MethodGet, host, "/", owner); resp.StatusCode != http.StatusOK {
		t.Fatalf("after wake: %d", resp.StatusCode)
	}

	// :connect 对休眠的实例同样触发唤醒。
	hibernate()
	r = c.do(http.MethodPost, "/instances/"+id+":connect", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusServiceUnavailable, "INSTANCE_WAKING")
	lp.waitState(t, id, "running")
	if n := wakes(); n != 2 {
		t.Fatalf(":connect must wake the instance, got %d wakes", n)
	}

	// 唤醒被拒绝（项目同时运行实例数为 0）：INSTANCE_WAKE_FAILED，原因 QUOTA_EXCEEDED，实例保持休眠。
	hibernate()
	expect(t, c.do(http.MethodPut, "/projects/"+w.p1+"/quota", map[string]any{"running_instances": 0}, bearer(w.adminA), h), http.StatusOK, "")
	resp, body := gwRequest(t, gw, http.MethodGet, host, "/", owner)
	if resp.StatusCode != http.StatusConflict || errCode(body) != "INSTANCE_WAKE_FAILED" || errDetails(body)["reason"] != "QUOTA_EXCEEDED" {
		t.Fatalf("quota-rejected wake: %d %v", resp.StatusCode, body)
	}
	if s := lp.instance(w.memberA, id).str("state"); s != "hibernated" {
		t.Fatalf("a rejected wake must leave the instance hibernated: %s", s)
	}
	expect(t, c.do(http.MethodPut, "/projects/"+w.p1+"/quota", map[string]any{}, bearer(w.adminA), h), http.StatusOK, "")

	// 唤醒在节点上失败：实例转为 failed，之后的访问返回 INSTANCE_WAKE_FAILED 与失败原因。
	f.failEnsure.Store(true)
	resp, body = gwRequest(t, gw, http.MethodGet, host, "/", owner)
	if resp.StatusCode != http.StatusServiceUnavailable || errCode(body) != "INSTANCE_WAKING" {
		t.Fatalf("wake start: %d %v", resp.StatusCode, body)
	}
	lp.waitState(t, id, "failed")
	resp, body = gwRequest(t, gw, http.MethodGet, host, "/", owner)
	if resp.StatusCode != http.StatusConflict || errCode(body) != "INSTANCE_WAKE_FAILED" || errDetails(body)["reason"] == "" {
		t.Fatalf("failed wake: %d %v", resp.StatusCode, body)
	}
	r = c.do(http.MethodPost, "/instances/"+id+":connect", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusConflict, "INSTANCE_WAKE_FAILED")
}

func errDetails(body map[string]any) map[string]any {
	e, _ := body["error"].(map[string]any)
	d, _ := e["details"].(map[string]any)
	return d
}
