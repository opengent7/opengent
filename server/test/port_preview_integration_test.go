//go:build integration

package test

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

// 端口预览（M6 P）：所有者经独立预览域名访问实例内端口；Gateway 以 ALPN / SNI 告诉 Runtime Agent 目标端口。
func TestPortPreview(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	f.forward = startFakeForward(t, lp.nodePlatform)
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "dev", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	inst := instOf(r)["id"].(string)
	lp.waitState(t, inst, "running")
	gw := startGateway(t, lp)
	previewHost := "5173-" + inst + "." + previewDomain
	open := func(token string, port any) response {
		t.Helper()
		return c.do(http.MethodPost, "/instances/"+inst+"/previews", map[string]any{"port": port}, bearer(token), h)
	}

	expect(t, open(w.memberA, 80), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, open(w.adminA, 5173), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/instances/"+inst+"/previews", map[string]any{"port": 5173}, bearer(w.memberB), tenantHeader(w.slugB)),
		http.StatusNotFound, "NOT_FOUND")
	r = open(w.memberA, 5173)
	expect(t, r, http.StatusCreated, "")
	u, err := url.Parse(r.str("url"))
	if err != nil || u.Host != previewHost || u.Path != "/_og/preview-session" || u.Query().Get("og_ticket") == "" {
		t.Fatalf("preview url: %v", r.body)
	}
	if auditCount(t, "openInstancePreview", inst, "success") != 1 || auditParamsContaining(t, u.Query().Get("og_ticket")) != 0 {
		t.Fatal("previews must be audited without the ticket")
	}

	// 兑换票据：建立 host-only 的 og_pv Cookie 并跳回首页；票据不能重放。
	resp, _ := gwRequest(t, gw, http.MethodGet, previewHost, u.RequestURI(), nil)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/" {
		t.Fatalf("preview session: %d %v", resp.StatusCode, resp.Header)
	}
	var pv *http.Cookie
	for _, ck := range resp.Cookies() {
		if ck.Name == "og_pv" {
			pv = ck
		}
	}
	if pv == nil || !pv.HttpOnly || pv.SameSite != http.SameSiteLaxMode || pv.Domain != "" {
		t.Fatalf("og_pv cookie: %+v", pv)
	}
	if resp, _ := gwRequest(t, gw, http.MethodGet, previewHost, u.RequestURI(), nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("ticket replay: %d", resp.StatusCode)
	}
	cookie := map[string]string{"Cookie": "og_pv=" + pv.Value + "; app=1"}

	// 预览请求：转到实例内 5173 端口（SNI + ALPN），Host 改为 localhost，og_pv 不转发；Cookie 允许状态变更请求。
	resp, body := gwRequest(t, gw, http.MethodGet, previewHost, "/src/main.ts?v=1", cookie)
	if resp.StatusCode != http.StatusOK || body["alpn"] != "opengent-preview" || body["sni"] != "port-5173.preview.opengent" ||
		body["host"] != "localhost:5173" || body["forwarded_host"] != previewHost || body["path"] != "/src/main.ts" {
		t.Fatalf("preview request: %d %v", resp.StatusCode, body)
	}
	if cs, _ := body["cookies"].([]any); len(cs) != 1 || cs[0] != "app=1" {
		t.Fatalf("og_pv must be stripped: %v", body["cookies"])
	}
	// 预览会话路径之外带上的 og_ticket 不兑换，也不转发给实例内的服务（§7.6）；其他查询参数保留。
	stray := open(w.memberA, 5173)
	expect(t, stray, http.StatusCreated, "")
	strayURL, _ := url.Parse(stray.str("url"))
	resp, body = gwRequest(t, gw, http.MethodGet, previewHost, "/src/main.ts?v=2&og_ticket="+url.QueryEscape(strayURL.Query().Get("og_ticket")), cookie)
	if resp.StatusCode != http.StatusOK || body["query"] != "v=2" {
		t.Fatalf("og_ticket must be stripped from preview requests: %d %v", resp.StatusCode, body)
	}
	if resp, _ := gwRequest(t, gw, http.MethodPost, previewHost, "/api/save", cookie); resp.StatusCode != http.StatusOK {
		t.Fatalf("preview POST with cookie: %d", resp.StatusCode)
	}
	// 其他实例的预览子域与本预览同站，SameSite=Lax 挡不住：凭 Cookie 的跨源状态变更请求与 WebSocket 升级被拒绝。
	sibling := map[string]string{"Cookie": cookie["Cookie"], "Origin": "https://5173-" + ids.New(ids.Instance) + "." + previewDomain}
	if resp, _ := gwRequest(t, gw, http.MethodPost, previewHost, "/api/save", sibling); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin preview POST with cookie: %d", resp.StatusCode)
	}
	sibling["Upgrade"], sibling["Connection"] = "websocket", "Upgrade"
	if resp, _ := gwRequest(t, gw, http.MethodGet, previewHost, "/ws", sibling); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin preview websocket with cookie: %d", resp.StatusCode)
	}
	sameOrigin := map[string]string{"Cookie": cookie["Cookie"], "Origin": "https://" + previewHost, "Sec-Fetch-Site": "same-origin"}
	if resp, _ := gwRequest(t, gw, http.MethodPost, previewHost, "/api/save", sameOrigin); resp.StatusCode != http.StatusOK {
		t.Fatalf("same-origin preview POST with cookie: %d", resp.StatusCode)
	}
	// Cookie 绑定端口：换一个端口无效；没有凭据时 401；平台请求头也可以（被剥离）。
	other := "5174-" + inst + "." + previewDomain
	if resp, _ := gwRequest(t, gw, http.MethodGet, other, "/", cookie); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("cookie for another port: %d", resp.StatusCode)
	}
	if resp, _ := gwRequest(t, gw, http.MethodGet, previewHost, "/", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no credentials: %d", resp.StatusCode)
	}
	resp, body = gwRequest(t, gw, http.MethodGet, other, "/", map[string]string{"X-OpenGent-Authorization": "Bearer " + w.memberA})
	if resp.StatusCode != http.StatusOK || body["platform_auth"] != "" || body["sni"] != "port-5174.preview.opengent" {
		t.Fatalf("preview with the platform header: %d %v", resp.StatusCode, body)
	}
	// 非法端口与非实例主机名：404。
	if resp, _ := gwRequest(t, gw, http.MethodGet, "80-"+inst+"."+previewDomain, "/", map[string]string{"X-OpenGent-Authorization": "Bearer " + w.memberA}); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("privileged port: %d", resp.StatusCode)
	}
	// 受控访问持有人能进入实例（只读），但不能打开预览。
	r = c.do(http.MethodPost, "/instances/"+inst+"/break-glass-grants",
		map[string]any{"reason": "investigate a stuck turn reported in OPS-9", "duration_minutes": 30}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	if resp, _ := gwRequest(t, gw, http.MethodGet, inst+"."+envDomain, "/api", map[string]string{"X-OpenGent-Authorization": "Bearer " + w.adminA}); resp.StatusCode != http.StatusOK {
		t.Fatalf("break-glass access to the instance: %d", resp.StatusCode)
	}
	if resp, _ := gwRequest(t, gw, http.MethodGet, previewHost, "/", map[string]string{"X-OpenGent-Authorization": "Bearer " + w.adminA}); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("break-glass holders must not open previews: %d", resp.StatusCode)
	}
	// 实例域名上的普通请求不协商预览协议。
	if _, body := gwRequest(t, gw, http.MethodGet, inst+"."+envDomain, "/api", map[string]string{"X-OpenGent-Authorization": "Bearer " + w.memberA}); body["alpn"] != "" || strings.HasPrefix(body["sni"].(string), "port-") {
		t.Fatalf("instance requests must not use the preview protocol: %v", body)
	}
}

// 已建立的预览 WebSocket 与实例 WebSocket 一样定期重验：平台会话吊销后连接被关闭。
func TestPortPreviewWebSocketReauthorization(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	f.forward = startFakeForward(t, lp.nodePlatform)
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "dev", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	inst := instOf(r)["id"].(string)
	lp.waitState(t, inst, "running")
	gw := startGatewayWithReauthorizeInterval(t, lp, 100*time.Millisecond)

	ws, err := net.Dial("tcp", strings.TrimPrefix(gw.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Close() }()
	_ = ws.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = io.WriteString(ws, "GET /ws HTTP/1.1\r\nHost: 5173-"+inst+"."+previewDomain+"\r\nX-OpenGent-Authorization: Bearer "+w.memberA+
		"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n")
	reader := bufio.NewReader(ws)
	line, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(line, "101") {
		t.Fatalf("preview websocket upgrade: %q %v", line, err)
	}
	for {
		line, err = reader.ReadString('\n')
		if err != nil || line == "\r\n" {
			break
		}
	}
	// 至少经过一次重验，正常授权的连接保持可用。
	time.Sleep(250 * time.Millisecond)
	_ = ws.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = io.WriteString(ws, "still-authorized")
	echo := make([]byte, len("still-authorized"))
	if _, err := io.ReadFull(reader, echo); err != nil || string(echo) != "still-authorized" {
		t.Fatalf("authorized preview websocket did not survive revalidation: %q %v", echo, err)
	}

	execPlatform(t, `UPDATE auth_sessions SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, mustUserID(t, c, w.memberA))
	_ = ws.SetDeadline(time.Now().Add(5 * time.Second))
	// 读超时说明连接仍然打开；只有被 Gateway 关闭（EOF / 重置）才算通过。
	var ne net.Error
	if _, err := reader.ReadByte(); err == nil || (errors.As(err, &ne) && ne.Timeout()) {
		t.Fatalf("preview websocket remained open after its platform session was revoked: %v", err)
	}
}
