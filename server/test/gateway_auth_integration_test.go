//go:build integration

// 两层鉴权（M1a 任务 C3）：:connect 只对所有者签发配对凭据；一次性票据（WebSocket 升级、建立 og_gw）；og_gw Cookie
// 绑定实例；只有 Cookie 时状态变更请求只接受来自实例自身来源的请求（D-023）；会话吊销后 Cookie 立即失效。
package test

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestConnectAndGatewayAuth(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	f.forward = startFakeForward(t, lp.nodePlatform)
	create := func(project, name string) string {
		r := c.do(http.MethodPost, "/instances", map[string]any{"name": name, "project_id": project}, bearer(w.memberA), h)
		expect(t, r, http.StatusAccepted, "")
		return instOf(r)["id"].(string)
	}
	id, other := create(w.p1, "main"), create(w.p2, "second")
	lp.waitState(t, id, "running")
	lp.waitState(t, other, "running")
	gw := startGateway(t, lp)
	host := id + "." + envDomain

	// :connect：只有所有者；返回实例地址与 T3 配对链接；凭据不进入审计。
	r := c.do(http.MethodPost, "/instances/"+id+":connect", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	cred := r.str("pairing_credential")
	if !strings.HasPrefix(cred, "PAIRING-SECRET-") || r.str("environment_url") != "https://"+host ||
		r.str("pairing_url") != "https://"+host+"/pair#token="+cred {
		t.Fatalf("connect: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+id+":connect", nil, bearer(w.adminA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":connect", nil, bearer(w.super), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":connect", nil, bearer(w.auditorA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":connect", nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	if auditCount(t, "connectInstance", id, "success") != 1 || auditParamsContaining(t, "PAIRING-SECRET") != 0 {
		t.Fatal("connect must be audited without the credential")
	}

	ticket := func(instance string) string {
		t.Helper()
		r := c.do(http.MethodPost, "/instances/"+instance+"/gateway-tickets", nil, bearer(w.memberA), h)
		expect(t, r, http.StatusCreated, "")
		return r.str("ticket")
	}
	expect(t, c.do(http.MethodPost, "/instances/"+id+"/gateway-tickets", nil, bearer(w.adminA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/instances/"+id+"/gateway-tickets", nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")

	// WebSocket 升级：og_ticket 一次有效，不能重放，不能用于其他实例。
	upgrade := func(host, query string) string {
		t.Helper()
		conn, err := net.Dial("tcp", strings.TrimPrefix(gw.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		_, _ = io.WriteString(conn, "GET /ws"+query+" HTTP/1.1\r\nHost: "+host+"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
			"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n")
		line, _ := bufio.NewReader(conn).ReadString('\n')
		return line
	}
	tk := ticket(id)
	if line := upgrade(host, "?og_ticket="+tk); !strings.Contains(line, "101") {
		t.Fatalf("websocket with ticket: %q", line)
	}
	if line := upgrade(host, "?og_ticket="+tk); !strings.Contains(line, "401") {
		t.Fatalf("replayed ticket must be rejected: %q", line)
	}
	crossInstanceTicket := ticket(id)
	if line := upgrade(other+"."+envDomain, "?og_ticket="+crossInstanceTicket); !strings.Contains(line, "401") {
		t.Fatalf("ticket for another instance must be rejected: %q", line)
	}
	if line := upgrade(host, "?og_ticket="+crossInstanceTicket); !strings.Contains(line, "101") {
		t.Fatalf("cross-instance rejection must not burn the ticket: %q", line)
	}
	// 票据不能代替请求头用于普通请求。
	if resp, _ := gwRequest(t, gw, http.MethodGet, host, "/api?og_ticket="+ticket(id), nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("ticket on a plain request: %d", resp.StatusCode)
	}

	// /_og/session：用票据建立 og_gw（host-only，HttpOnly，Secure，SameSite=None），并跳转到站内路径。
	resp, _ := gwRequest(t, gw, http.MethodGet, host, "/_og/session?og_ticket="+ticket(id)+"&return_to=%2Fpair%23token%3Dabc", nil)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/pair#token=abc" {
		t.Fatalf("session endpoint: %d %v", resp.StatusCode, resp.Header)
	}
	var session *http.Cookie
	for _, ck := range resp.Cookies() {
		if ck.Name == "og_gw" {
			session = ck
		}
	}
	if session == nil || !session.HttpOnly || !session.Secure || session.Domain != "" || session.SameSite != http.SameSiteNoneMode || session.Path != "/" {
		t.Fatalf("og_gw cookie attributes: %+v", session)
	}
	withCookie := func(extra map[string]string) map[string]string {
		m := map[string]string{"Cookie": "og_gw=" + session.Value}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	if resp, body := gwRequest(t, gw, http.MethodGet, host, "/asset.png", withCookie(nil)); resp.StatusCode != http.StatusOK || len(body["cookies"].([]any)) != 0 {
		t.Fatalf("cookie read must pass and the cookie must not reach the runtime: %d %v", resp.StatusCode, body)
	}
	// 状态变更：只有 Cookie 时只接受实例自身来源；其他实例、平台域名、缺少 Origin 一律拒绝。
	for origin, want := range map[string]int{
		"https://" + host:                    http.StatusOK,
		"https://" + other + "." + envDomain: http.StatusForbidden,
		"https://opengent.test":              http.StatusForbidden,
		"":                                   http.StatusForbidden,
	} {
		hdr := withCookie(nil)
		if origin != "" {
			hdr["Origin"] = origin
		}
		if resp, body := gwRequest(t, gw, http.MethodPost, host, "/api/rpc", hdr); resp.StatusCode != want {
			t.Fatalf("cookie-only POST from %q: got %d %v, want %d", origin, resp.StatusCode, body, want)
		}
	}
	// Cookie 绑定实例：在其他实例上无效。
	if resp, _ := gwRequest(t, gw, http.MethodGet, other+"."+envDomain, "/", withCookie(nil)); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("cookie on another instance: %d", resp.StatusCode)
	}
	// 篡改的 Cookie。
	if resp, _ := gwRequest(t, gw, http.MethodGet, host, "/", map[string]string{"Cookie": "og_gw=" + session.Value + "x"}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("tampered cookie: %d", resp.StatusCode)
	}

	// 实例停止后不能连接。
	expect(t, c.do(http.MethodPost, "/instances/"+other+":stop", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, other, "stopped")
	expect(t, c.do(http.MethodPost, "/instances/"+other+":connect", nil, bearer(w.memberA), h), http.StatusConflict, "INSTANCE_STOPPED")

	// 登录会话被吊销后 Cookie 立即失效（不等 15 分钟过期）。
	execPlatform(t, `UPDATE auth_sessions SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, mustUserID(t, c, w.memberA))
	if resp, _ := gwRequest(t, gw, http.MethodGet, host, "/", withCookie(nil)); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("cookie of a revoked session: %d", resp.StatusCode)
	}
}
