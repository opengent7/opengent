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
	gw := startGatewayWithReauthorizeInterval(t, lp, 100*time.Millisecond)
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
	// 状态变更：只有 Cookie 时一律拒绝，包括实例自身来源（D-038）。
	for origin, want := range map[string]int{
		"https://" + host:                    http.StatusForbidden,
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
	// WebSocket 升级：只有 Cookie 时拒绝，必须用票据。
	if resp, body := gwRequest(t, gw, http.MethodGet, host, "/ws", withCookie(map[string]string{
		"Connection": "Upgrade", "Upgrade": "websocket", "Origin": "https://" + host,
	})); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cookie-only websocket upgrade: got %d %v, want 403", resp.StatusCode, body)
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
	ws, err := net.Dial("tcp", strings.TrimPrefix(gw.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Close() }()
	_, _ = io.WriteString(ws, "GET /ws?og_ticket="+ticket(id)+" HTTP/1.1\r\nHost: "+host+"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n")
	wsReader := bufio.NewReader(ws)
	line, err := wsReader.ReadString('\n')
	if err != nil || !strings.Contains(line, "101") {
		t.Fatalf("persistent websocket upgrade: %q %v", line, err)
	}
	for {
		line, err = wsReader.ReadString('\n')
		if err != nil || line == "\r\n" {
			break
		}
	}
	// 至少经过一次重验，正常授权的连接仍应保持双向可用。
	time.Sleep(250 * time.Millisecond)
	_ = ws.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = io.WriteString(ws, "still-authorized")
	echo := make([]byte, len("still-authorized"))
	if _, err := io.ReadFull(wsReader, echo); err != nil || string(echo) != "still-authorized" {
		t.Fatalf("authorized websocket did not survive revalidation: %q %v", echo, err)
	}

	f.rt.revokeFailures.Store(2)
	execPlatform(t, `UPDATE auth_sessions SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, mustUserID(t, c, w.memberA))
	_ = ws.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := wsReader.ReadByte(); err == nil {
		t.Fatal("websocket remained open after its platform session was revoked")
	}
	eventually(t, "runtime session revocation retried", func() bool { return f.rt.revokeCalls.Load() == 3 })
	if resp, _ := gwRequest(t, gw, http.MethodGet, host, "/", withCookie(nil)); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("cookie of a revoked session: %d", resp.StatusCode)
	}
}

// 撤权事务会立即排队停止实例。即使后端先于 Gateway 的下一次周期重验断流，控制器也必须先经 Runtime Agent
// 清理持久化的 T3 会话，再向 Node 下发 Stop。
func TestProjectMemberRemovalRevokesRuntimeSessionsBeforeBackendStops(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	f.forward, f.closeForward = startClosableFakeForward(t, lp.nodePlatform)

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "revoked-owner", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")

	// 一小时重验间隔保证下面的断开来自 Node Stop 关闭后端，而不是 Gateway 周期检查抢先执行。
	gw := startGatewayWithReauthorizeInterval(t, lp, time.Hour)
	ticket := c.do(http.MethodPost, "/instances/"+id+"/gateway-tickets", nil, bearer(w.memberA), h).str("ticket")
	ws, err := net.Dial("tcp", strings.TrimPrefix(gw.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Close() }()
	_, _ = io.WriteString(ws, "GET /ws?og_ticket="+ticket+" HTTP/1.1\r\nHost: "+id+"."+envDomain+"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n")
	reader := bufio.NewReader(ws)
	line, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(line, "101") {
		t.Fatalf("websocket upgrade: %q %v", line, err)
	}
	for {
		line, err = reader.ReadString('\n')
		if err != nil || line == "\r\n" {
			break
		}
	}

	memberID := mustUserID(t, c, w.memberA)
	expect(t, c.do(http.MethodDelete, "/projects/"+w.p1+"/members/"+memberID, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	_ = ws.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := reader.ReadByte(); err == nil {
		t.Fatal("websocket remained open after authorization-driven backend stop")
	}
	lp.waitState(t, id, "stopped")

	events := f.rt.eventSnapshot()
	revokeAt, stopAt := -1, -1
	for i, event := range events {
		switch event {
		case "revoke":
			if revokeAt < 0 {
				revokeAt = i
			}
		case "node_stop":
			if stopAt < 0 {
				stopAt = i
			}
		}
	}
	if revokeAt < 0 || stopAt < 0 || revokeAt > stopAt {
		t.Fatalf("runtime session revocation must precede Node Stop: %v", events)
	}
}
