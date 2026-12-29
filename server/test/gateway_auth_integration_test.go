//go:build integration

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
	expect(t, c.do(http.MethodPost, "/instances/"+id+"/gateway-tickets", nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/instances/"+id+"/gateway-tickets", nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")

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
	if resp, _ := gwRequest(t, gw, http.MethodGet, host, "/api?og_ticket="+ticket(id), nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("ticket on a plain request: %d", resp.StatusCode)
	}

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
	if resp, body := gwRequest(t, gw, http.MethodGet, host, "/ws", withCookie(map[string]string{
		"Connection": "Upgrade", "Upgrade": "websocket", "Origin": "https://" + host,
	})); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cookie-only websocket upgrade: got %d %v, want 403", resp.StatusCode, body)
	}
	if resp, _ := gwRequest(t, gw, http.MethodGet, other+"."+envDomain, "/", withCookie(nil)); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("cookie on another instance: %d", resp.StatusCode)
	}
	if resp, _ := gwRequest(t, gw, http.MethodGet, host, "/", map[string]string{"Cookie": "og_gw=" + session.Value + "x"}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("tampered cookie: %d", resp.StatusCode)
	}

	expect(t, c.do(http.MethodPost, "/instances/"+other+":stop", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, other, "stopped")
	expect(t, c.do(http.MethodPost, "/instances/"+other+":connect", nil, bearer(w.memberA), h), http.StatusConflict, "INSTANCE_STOPPED")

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
	time.Sleep(250 * time.Millisecond)
	_ = ws.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = io.WriteString(ws, "still-authorized")
	echo := make([]byte, len("still-authorized"))
	if _, err := io.ReadFull(wsReader, echo); err != nil || string(echo) != "still-authorized" {
		t.Fatalf("authorized websocket did not survive revalidation: %q %v", echo, err)
	}

	beforeRevoke := f.rt.revokeCalls.Load()
	execPlatform(t, `UPDATE auth_sessions SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, mustUserID(t, c, w.memberA))
	expectConnClosed(t, ws, wsReader, 5*time.Second, "websocket remained open after its platform session was revoked")
	if f.rt.revokeCalls.Load() != beforeRevoke {
		t.Fatal("one revoked login triggered instance-wide session revocation")
	}
	if resp, _ := gwRequest(t, gw, http.MethodGet, host, "/", withCookie(nil)); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("cookie of a revoked session: %d", resp.StatusCode)
	}
}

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
	expectConnClosed(t, ws, reader, 10*time.Second, "websocket remained open after authorization-driven backend stop")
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

func preparePinnedMCPRevocation(t *testing.T, lp *lifecyclePlatform, instanceID, mcpID string) func() {
	t.Helper()
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	if mcpID == "" {
		r := c.do(http.MethodPost, "/mcp-servers", map[string]any{
			"scope": "tenant", "mode": "optional", "name": "pinned-stdio", "kind": "stdio", "stdio": map[string]any{"command": "echo"},
		}, bearer(w.adminA), h)
		expect(t, r, http.StatusCreated, "")
		mcpID = r.str("id")
		expect(t, c.do(http.MethodPatch, "/instances/"+instanceID+"/capabilities", map[string]any{
			"items": []map[string]any{{"capability_type": "mcp", "capability_id": mcpID, "enabled": true}},
		}, bearer(w.memberA), h), http.StatusOK, "")
	}
	execPlatform(t, `UPDATE agent_instances SET pinned=true, policy_generation=1,
		capability_desired_revision=1, capability_sync_revision=1, capability_desired_digest=sha256(convert_to($2::text, 'UTF8')),
		capability_desired_grants=ARRAY[$2::text], capability_applied_grants=ARRAY[$2::text]
		WHERE id=$1`, instanceID, "mcp:"+mcpID)
	return func() {
		t.Helper()
		expect(t, c.do(http.MethodDelete, "/mcp-servers/"+mcpID, nil, bearer(w.adminA), h), http.StatusNoContent, "")
		var remote, revoked bool
		var generation int64
		if err := platformRow(`SELECT policy_remote_pending, capability_revocation_pending, policy_generation
			FROM agent_instances WHERE id=$1`, instanceID).Scan(&remote, &revoked, &generation); err != nil {
			t.Fatal(err)
		}
		if !remote || !revoked || generation != 2 {
			t.Fatalf("after deletion remote=%t revoked=%t generation=%d", remote, revoked, generation)
		}
	}
}

func TestGatewayPinnedCapabilityRevocation(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	f.forward = startFakeForward(t, lp.nodePlatform)
	create := func(name string) string {
		t.Helper()
		r := c.do(http.MethodPost, "/instances", map[string]any{"name": name, "project_id": w.p1}, bearer(w.memberA), h)
		expect(t, r, http.StatusAccepted, "")
		id := instOf(r)["id"].(string)
		lp.waitState(t, id, "running")
		return id
	}
	id, other := create("pinned"), create("peer")
	execPlatform(t, `UPDATE agent_instances SET capability_desired_grants = '{}'::text[] WHERE id = $1`, other)
	revoke := preparePinnedMCPRevocation(t, lp, id, "")
	gw := startGatewayWithReauthorizeInterval(t, lp, 100*time.Millisecond)
	host := id + "." + envDomain
	path := "/instances/" + id
	connect := c.do(http.MethodPost, path+":connect", nil, bearer(w.memberA), h)
	expect(t, connect, http.StatusOK, "")
	pair := func(want int) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, gw.URL+"/api/auth/browser-session",
			strings.NewReader(`{"credential":"`+connect.str("pairing_credential")+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		req.Header.Set("X-OpenGent-Authorization", "Bearer "+w.memberA)
		req.Header.Set("Content-Type", "application/json")
		resp, err := gw.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("pairing request through gateway got %d, want %d", resp.StatusCode, want)
		}
	}
	pair(http.StatusOK)
	ticket := func() string {
		t.Helper()
		r := c.do(http.MethodPost, path+"/gateway-tickets", nil, bearer(w.memberA), h)
		expect(t, r, http.StatusCreated, "")
		return r.str("ticket")
	}
	session, _ := gwRequest(t, gw, http.MethodGet, host, "/_og/session?og_ticket="+ticket(), nil)
	if session.StatusCode != http.StatusNoContent || len(session.Cookies()) != 1 {
		t.Fatal("missing gateway cookie")
	}
	stale := ticket()
	ws, err := net.DialTimeout("tcp", strings.TrimPrefix(gw.URL, "http://"), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Close() }()
	_ = ws.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(ws, "GET /ws?og_ticket="+ticket()+" HTTP/1.1\r\nHost: "+host+"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n")
	reader := bufio.NewReader(ws)
	upgraded, err := http.ReadResponse(reader, nil)
	if err != nil || upgraded.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("websocket upgrade failed: %v", err)
	}
	_ = upgraded.Body.Close()
	revoke()
	expectConnClosed(t, ws, reader, 5*time.Second, "old websocket survived capability revocation")
	pair(http.StatusForbidden)
	if resp, _ := gwRequest(t, gw, http.MethodGet, host, "/_og/session?og_ticket="+stale, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("stale ticket got %d", resp.StatusCode)
	}
	if resp, _ := gwRequest(t, gw, http.MethodGet, host, "/", map[string]string{"Cookie": "og_gw=" + session.Cookies()[0].Value}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("stale cookie got %d", resp.StatusCode)
	}
	expect(t, c.do(http.MethodPost, path+":connect", nil, bearer(w.memberA), h), http.StatusForbidden, "T3_POLICY_BLOCKED")
	expect(t, c.do(http.MethodPost, path+"/gateway-tickets", nil, bearer(w.memberA), h), http.StatusForbidden, "T3_POLICY_BLOCKED")
	expect(t, c.do(http.MethodPost, "/instances/"+other+":connect", nil, bearer(w.memberA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, path, nil, bearer(w.memberA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, path+":restart", nil, bearer(w.memberA), h), http.StatusAccepted, "")
}
