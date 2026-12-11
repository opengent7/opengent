//go:build integration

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
	pvHost := "8080-" + id + "." + previewDomain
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

	if resp, _ := gwRequest(t, gw, http.MethodGet, host, "/", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d", resp.StatusCode)
	}
	if resp, _ := gwRequest(t, gw, http.MethodGet, host, "/", map[string]string{"X-OpenGent-Authorization": "Bearer " + w.adminA}); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("non-owner: %d", resp.StatusCode)
	}
	if s := lp.instance(w.memberA, id).str("state"); s != "hibernated" || wakes() != 0 {
		t.Fatalf("unauthorized access must not wake the instance: %s", s)
	}

	// 普通实例 Gateway 被动访问与 :connect?wake=false 不得自动唤醒休眠实例（防客户端后台重连幽灵唤醒）。
	resp, body := gwRequest(t, gw, http.MethodGet, host, "/", owner)
	if resp.StatusCode != http.StatusConflict || errCode(body) != "INSTANCE_UNAVAILABLE" || errDetails(body)["state"] != "hibernated" {
		t.Fatalf("passive instance gateway access on hibernated: %d %v", resp.StatusCode, body)
	}
	r = c.do(http.MethodPost, "/instances/"+id+":connect?wake=false", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusConflict, "INSTANCE_UNAVAILABLE")
	if s := lp.instance(w.memberA, id).str("state"); s != "hibernated" || wakes() != 0 {
		t.Fatalf("passive access must leave the instance hibernated without waking: state=%s wakes=%d", s, wakes())
	}

	// 端口预览入口（用户显式打开预览链接）保持自动唤醒，并发访问只唤醒一次。
	var wg sync.WaitGroup
	codes := make([]string, 8)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, body := gwRequest(t, gw, http.MethodGet, pvHost, "/", owner)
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

	hibernate()
	r = c.do(http.MethodPost, "/instances/"+id+":connect", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusServiceUnavailable, "INSTANCE_WAKING")
	lp.waitState(t, id, "running")
	if n := wakes(); n != 2 {
		t.Fatalf(":connect must wake the instance, got %d wakes", n)
	}

	hibernate()
	expect(t, c.do(http.MethodPut, "/projects/"+w.p1+"/quota", map[string]any{"running_instances": 0}, bearer(w.adminA), h), http.StatusOK, "")
	resp, body = gwRequest(t, gw, http.MethodGet, pvHost, "/", owner)
	if resp.StatusCode != http.StatusConflict || errCode(body) != "INSTANCE_WAKE_FAILED" || errDetails(body)["reason"] != "QUOTA_EXCEEDED" {
		t.Fatalf("quota-rejected wake: %d %v", resp.StatusCode, body)
	}
	if s := lp.instance(w.memberA, id).str("state"); s != "hibernated" {
		t.Fatalf("a rejected wake must leave the instance hibernated: %s", s)
	}
	expect(t, c.do(http.MethodPut, "/projects/"+w.p1+"/quota", map[string]any{}, bearer(w.adminA), h), http.StatusOK, "")

	f.failEnsure.Store(true)
	resp, body = gwRequest(t, gw, http.MethodGet, pvHost, "/", owner)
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
