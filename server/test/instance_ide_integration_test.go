//go:build integration

package test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

// IDE 联动（M6 C17）：Runtime 声明 ide:code-server 时，所有者经 :open-ide 让实例内启动 code-server，拿到与端口预览相同的
// 一次性票据与预览地址；非所有者、其他租户、API Token、分享持有人都不能打开；Runtime 不支持时 INVALID_STATE。
func TestOpenInstanceIDE(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)

	version := "test-" + ids.New(ids.RuntimeVersion)[4:16]
	r := c.do(http.MethodPost, "/runtimes", map[string]any{
		"version": version, "image": fakeDigestImage(), "t3_version": "test", "features": []string{"ide:code-server"},
	}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	if fs, _ := r.body["features"].([]any); len(fs) != 1 || fs[0] != "ide:code-server" {
		t.Fatalf("runtime features: %v", r.body)
	}
	rv := r.str("id")
	expect(t, c.do(http.MethodPost, "/runtimes/"+rv+":publish", nil, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/runtimes/"+rv+":set-default", runtimeTestOverride(), bearer(w.super)), http.StatusOK, "")

	f, _, _ := lp.setupFakeNode(t)
	f.forward = startFakeForward(t, lp.nodePlatform)
	cr := c.do(http.MethodPost, "/instances", map[string]any{"name": "ide", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, cr, http.StatusAccepted, "")
	inst := instOf(cr)["id"].(string)
	lp.waitState(t, inst, "running")
	gw := startGateway(t, lp)
	open := func(token, id string, hdr opt) response {
		t.Helper()
		return c.do(http.MethodPost, "/instances/"+id+":open-ide", nil, bearer(token), hdr)
	}

	// 只有所有者（登录会话）：管理员 403，其他租户 404，不存在的实例 404，个人 API Token 403；都不启动 code-server。
	expect(t, open(w.adminA, inst, h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, open(w.memberB, inst, tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, open(w.memberA, ids.New(ids.Instance), h), http.StatusNotFound, "NOT_FOUND")
	tok := c.do(http.MethodPost, "/me/api-tokens", map[string]any{"name": "ide", "scopes": []string{"read", "write"}, "expires_in_days": 30}, bearer(w.memberA))
	expect(t, tok, http.StatusCreated, "")
	expect(t, open(tok.str("token"), inst, h), http.StatusForbidden, "PERMISSION_DENIED")
	if n := f.rt.ideStarts.Load(); n != 0 {
		t.Fatalf("denied requests started the IDE %d times", n)
	}

	// 所有者：启动 code-server，返回 13337 端口的预览地址；审计不含票据。
	r = open(w.memberA, inst, h)
	expect(t, r, http.StatusOK, "")
	previewHost := "13337-" + inst + "." + previewDomain
	u, err := url.Parse(r.str("url"))
	if err != nil || u.Host != previewHost || u.Path != "/_og/preview-session" || u.Query().Get("og_ticket") == "" ||
		r.body["port"] != float64(13337) || r.str("expires_at") == "" {
		t.Fatalf("ide url: %v", r.body)
	}
	if f.rt.ideStarts.Load() != 1 || auditCount(t, "openInstanceIde", inst, "success") != 1 ||
		auditParamsContaining(t, u.Query().Get("og_ticket")) != 0 {
		t.Fatal("opening the IDE must start code-server once and be audited without the ticket")
	}

	// 与端口预览相同：兑换票据建立 og_pv，之后的请求经 ALPN / SNI 转到实例内 13337 端口。
	resp, _ := gwRequest(t, gw, http.MethodGet, previewHost, u.RequestURI(), nil)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/" {
		t.Fatalf("ide session: %d %v", resp.StatusCode, resp.Header)
	}
	var pv *http.Cookie
	for _, ck := range resp.Cookies() {
		if ck.Name == "og_pv" {
			pv = ck
		}
	}
	if pv == nil {
		t.Fatal("og_pv cookie missing")
	}
	resp, body := gwRequest(t, gw, http.MethodGet, previewHost, "/", map[string]string{"Cookie": "og_pv=" + pv.Value})
	if resp.StatusCode != http.StatusOK || body["alpn"] != "opengent-preview" || body["sni"] != "port-13337.preview.opengent" {
		t.Fatalf("ide request: %d %v", resp.StatusCode, body)
	}

	// 重复打开：Runtime Agent 再次调用（og-init 幂等），每次签发新的票据并审计。
	r = open(w.memberA, inst, h)
	expect(t, r, http.StatusOK, "")
	if f.rt.ideStarts.Load() != 2 || auditCount(t, "openInstanceIde", inst, "success") != 2 {
		t.Fatal("reopening the IDE")
	}

	// 只读分享的持有人能只读进入实例，但不能打开 IDE。
	adminID := mustUserID(t, c, w.adminA)
	expect(t, c.do(http.MethodPost, "/projects/"+w.p1+"/members", map[string]any{"user_id": adminID, "role": "project_member"}, bearer(w.adminA), h), http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/instances/"+inst+"/shares", map[string]any{"grantee_id": adminID}, bearer(w.memberA), h), http.StatusCreated, "")
	expect(t, open(w.adminA, inst, h), http.StatusForbidden, "PERMISSION_DENIED")
	if f.rt.ideStarts.Load() != 2 {
		t.Fatal("share holders must not start the IDE")
	}

	// 租户的 IDE 设置（待确认第 29 项①③）：默认不带请求体；不是默认值而 Runtime Agent 不支持时 INVALID_STATE
	// （runtime_upgrade_required），不启动 code-server；支持时把设置交给 Runtime Agent。
	policy := func(extra map[string]any) response {
		t.Helper()
		body := map[string]any{"min_sandbox_level": "standard", "allow_member_capabilities": true}
		for k, v := range extra {
			body[k] = v
		}
		return c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", body, bearer(w.adminA))
	}
	f.rt.mu.Lock()
	lastIDE := f.rt.lastIDE
	f.rt.mu.Unlock()
	if lastIDE != (runtimeagent.IDEOptions{}) {
		t.Fatalf("default settings must not send options: %+v", lastIDE)
	}
	for _, bad := range []map[string]any{
		{"ide_terminal_env": "all"},
		{"ide_extension_marketplace": "custom"},
		{"ide_extension_marketplace": "custom", "ide_extension_gallery_url": "http://vsx.example.com"},
		{"ide_extension_gallery_url": "https://169.254.169.254/x"},
	} {
		expect(t, policy(bad), http.StatusBadRequest, "INVALID_ARGUMENT")
	}
	r = policy(map[string]any{"ide_terminal_env": "inherit_t3", "ide_extension_marketplace": "custom", "ide_extension_gallery_url": "https://vsx.example.com/"})
	expect(t, r, http.StatusOK, "")
	sp := r.body["security_policy"].(map[string]any)
	if sp["ide_terminal_env"] != "inherit_t3" || sp["ide_extension_marketplace"] != "custom" || sp["ide_extension_gallery_url"] != "https://vsx.example.com" ||
		sp["rebuild_snapshot_fallback"] != "auto_restore_latest" || sp["model_gateway_unrouted_keys"] != "allow_member_keys" {
		t.Fatalf("security policy: %v", sp)
	}
	if auditParamsContaining(t, `"ide_terminal_env": "inherit_t3"`) == 0 && auditParamsContaining(t, `"ide_terminal_env":"inherit_t3"`) == 0 {
		t.Fatal("the IDE settings change must be audited")
	}
	// 省略这些字段的旧客户端保持当前值。
	if r = policy(nil); r.body["security_policy"].(map[string]any)["ide_terminal_env"] != "inherit_t3" {
		t.Fatalf("omitted fields must keep the current value: %v", r.body)
	}
	r = open(w.memberA, inst, h)
	expect(t, r, http.StatusConflict, "INVALID_STATE")
	if d, _ := r.body["error"].(map[string]any)["details"].(map[string]any); d["reason"] != "runtime_upgrade_required" {
		t.Fatalf("details: %v", r.body)
	}
	if f.rt.ideStarts.Load() != 2 {
		t.Fatal("an old runtime must not start the IDE with default settings")
	}
	f.rt.ideOptions.Store(true)
	expect(t, open(w.memberA, inst, h), http.StatusOK, "")
	f.rt.mu.Lock()
	lastIDE = f.rt.lastIDE
	f.rt.mu.Unlock()
	if f.rt.ideStarts.Load() != 3 || lastIDE != (runtimeagent.IDEOptions{
		TerminalEnv: "inherit_t3", ExtensionMarketplace: "custom", ExtensionGalleryURL: "https://vsx.example.com",
	}) {
		t.Fatalf("IDE settings: %+v", lastIDE)
	}
	// 关闭市场（不需要地址）；恢复默认后旧版 Runtime 也能打开。
	expect(t, policy(map[string]any{"ide_extension_marketplace": "disabled", "ide_terminal_env": "proxy_only"}), http.StatusOK, "")
	expect(t, open(w.memberA, inst, h), http.StatusOK, "")
	f.rt.mu.Lock()
	lastIDE = f.rt.lastIDE
	f.rt.mu.Unlock()
	if lastIDE != (runtimeagent.IDEOptions{TerminalEnv: "proxy_only", ExtensionMarketplace: "disabled"}) {
		t.Fatalf("disabled marketplace: %+v", lastIDE)
	}
	expect(t, policy(map[string]any{"ide_extension_marketplace": "default"}), http.StatusOK, "")
	f.rt.ideOptions.Store(false)
	expect(t, open(w.memberA, inst, h), http.StatusOK, "")
	if f.rt.ideStarts.Load() != 5 {
		t.Fatalf("ide starts: %d", f.rt.ideStarts.Load())
	}

	// 实例内启动失败：INSTANCE_UNAVAILABLE，不签发票据。
	f.rt.ideFails.Store(true)
	expect(t, open(w.memberA, inst, h), http.StatusConflict, "INSTANCE_UNAVAILABLE")
	f.rt.ideFails.Store(false)
	if auditCount(t, "openInstanceIde", inst, "success") != 5 {
		t.Fatal("a failed start must not issue a ticket")
	}

	// 实例停止后不能打开。
	expect(t, c.do(http.MethodPost, "/instances/"+inst+":stop", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, inst, "stopped")
	expect(t, open(w.memberA, inst, h), http.StatusConflict, "INSTANCE_STOPPED")

	// 未声明 ide:code-server 的 Runtime：INVALID_STATE（runtime_unsupported），不调用 Runtime Agent。
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	cr = c.do(http.MethodPost, "/instances", map[string]any{"name": "legacy", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, cr, http.StatusAccepted, "")
	legacy := instOf(cr)["id"].(string)
	lp.waitState(t, legacy, "running")
	r = open(w.memberA, legacy, h)
	expect(t, r, http.StatusConflict, "INVALID_STATE")
	if d, _ := r.body["error"].(map[string]any)["details"].(map[string]any); d["reason"] != "runtime_unsupported" {
		t.Fatalf("details: %v", r.body)
	}
	if f.rt.ideStarts.Load() != 5 {
		t.Fatal("unsupported runtimes must not be asked to start the IDE")
	}
}
