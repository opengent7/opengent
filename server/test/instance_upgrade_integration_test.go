//go:build integration

// 实例升级（M5 V1，需求文档 §5.2.1、§9.6）：运行中的实例以重启立即换到新 Runtime；停止的实例记录待生效版本，下次启动时生效；
// 未发布、已是该版本或其他租户的请求被拒绝。
package test

import (
	"net/http"
	"testing"
)

func TestInstanceUpgrade(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	oldImage := fakeDigestImage()
	oldRuntime := useDefaultRuntime(t, c, w.super, oldImage)
	f, _, _ := lp.setupFakeNode(t)
	create := func(name string) string {
		r := c.do(http.MethodPost, "/instances", map[string]any{"name": name, "project_id": w.p1}, bearer(w.memberA), h)
		expect(t, r, http.StatusAccepted, "")
		id := instOf(r)["id"].(string)
		lp.waitState(t, id, "running")
		return id
	}
	running, stopped := create("run"), create("stop")
	r := c.do(http.MethodPost, "/instances/"+stopped+":stop", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	lp.waitState(t, stopped, "stopped")
	upgrade := func(token, id string, body map[string]any, hdr ...opt) response {
		return c.do(http.MethodPost, "/instances/"+id+":upgrade", body, append([]opt{bearer(token), h}, hdr...)...)
	}

	// 已是默认版本；其他租户 404；未发布的版本 400。
	expect(t, upgrade(w.memberA, running, nil), http.StatusConflict, "INVALID_STATE")
	expect(t, c.do(http.MethodPost, "/instances/"+running+":upgrade", nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	draft := c.do(http.MethodPost, "/runtimes", map[string]any{"version": "test-draft-" + oldRuntime[4:12], "image": fakeDigestImage(), "t3_version": "test"}, bearer(w.super))
	expect(t, draft, http.StatusCreated, "")
	expect(t, upgrade(w.memberA, running, map[string]any{"runtime_version_id": draft.str("id")}), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 新的默认版本：运行中的实例重启后换镜像。
	newImage := fakeDigestImage()
	newRuntime := useDefaultRuntime(t, c, w.super, newImage)
	r = upgrade(w.memberA, running, nil)
	expect(t, r, http.StatusAccepted, "")
	if r.body["operation"].(map[string]any)["type"] != "restart" || r.body["instance"].(map[string]any)["pending_runtime_version_id"] != newRuntime {
		t.Fatalf("upgrade running: %v", r.body)
	}
	lp.waitState(t, running, "running")
	eventually(t, "running instance upgraded", func() bool {
		g := c.do(http.MethodGet, "/instances/"+running, nil, bearer(w.memberA), h)
		return g.str("runtime_version_id") == newRuntime && g.body["pending_runtime_version_id"] == nil
	})
	f.mu.Lock()
	image := f.lastEnsure.GetImage()
	f.mu.Unlock()
	if image != newImage {
		t.Fatalf("ensure image = %s, want %s", image, newImage)
	}

	// 停止的实例：只记录待生效版本（200，没有操作），启动时生效。
	r = upgrade(w.adminA, stopped, map[string]any{"runtime_version_id": newRuntime})
	expect(t, r, http.StatusOK, "")
	if r.body["operation"] != nil || r.body["instance"].(map[string]any)["runtime_version_id"] != oldRuntime {
		t.Fatalf("upgrade stopped: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+stopped+":start", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, stopped, "running")
	if g := c.do(http.MethodGet, "/instances/"+stopped, nil, bearer(w.memberA), h); g.str("runtime_version_id") != newRuntime {
		t.Fatalf("stopped instance after start: %v", g.body)
	}
	if auditCount(t, "upgradeInstance", running, "success") != 1 || auditCount(t, "upgradeInstance", stopped, "success") != 1 {
		t.Fatal("upgrades must be audited")
	}
}
