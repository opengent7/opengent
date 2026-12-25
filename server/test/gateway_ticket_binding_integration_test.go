//go:build integration

package test

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/service"
)

func TestGatewayTicketBinding(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	runtimeID := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, target, node := lp.setupFakeNode(t)
	f.forward = startFakeForward(t, lp.nodePlatform)
	owner := mustUserID(t, c, w.memberA)
	instance := insertRecoverableInstance(t, w, target, node, owner)
	host := instance + "." + envDomain
	path := "/instances/" + instance
	gw := startGatewayWithReauthorizeInterval(t, lp, 100*time.Millisecond)
	version := func(v string) opt {
		return func(r *http.Request) {
			if v != "" {
				r.Header.Set(service.ClientVersionHeader, v)
			}
		}
	}
	ticket := func(token, v string) string {
		t.Helper()
		r := c.do(http.MethodPost, path+"/gateway-tickets", nil, bearer(token), h, version(v))
		expect(t, r, http.StatusCreated, "")
		return r.str("ticket")
	}
	exchange := func(tk string, status int) *http.Response {
		t.Helper()
		resp, body := gwRequest(t, gw, http.MethodGet, host, "/_og/session?og_ticket="+tk, map[string]string{service.ClientVersionHeader: "3.0.0"})
		if resp.StatusCode != status || (len(resp.Cookies()) != 0) != (status == http.StatusNoContent) {
			t.Fatalf("exchange got %d %s, want %d", resp.StatusCode, errCode(body), status)
		}
		return resp
	}
	setMin := func(minimum string) {
		execPlatform(t, "UPDATE runtime_versions SET min_client_version=$1 WHERE id=$2", minimum, runtimeID)
	}
	for _, raw := range []string{"", "?expected_access=owner", "?expected_access=owner&expected_access=owner", "?expected_access=%ZZ", "?%65xpected_access=owner", "?expected_access="} {
		r := c.do(http.MethodGet, path+"/content-access"+raw, nil, bearer(w.memberA), h, version("2.0"))
		if raw == "" || raw == "?expected_access=owner" {
			expect(t, r, http.StatusOK, "")
		} else {
			expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
		}
		if r.header.Get("X-OpenGent-Content-Access") != "1" || !strings.Contains(r.header.Get("Cache-Control"), "no-store") {
			t.Fatal("content-access missing verification headers")
		}
	}
	legacy := ticket(w.memberA, "")
	execPlatform(t, "UPDATE gateway_tickets SET access_kind=NULL,access_scopes=NULL,client_version_state=NULL,run_op_id=NULL,runtime_id=NULL,mutation_seq=NULL,policy_generation=NULL WHERE token_hash=$1", auth.HashToken(legacy))
	exchange(legacy, http.StatusUnauthorized)
	exchange(ticket(w.memberA, ""), http.StatusNoContent)
	oldRun := ticket(w.memberA, "3.0")
	execPlatform(t, "UPDATE agent_instances SET policy_generation=policy_generation+1 WHERE id=$1", instance)
	exchange(oldRun, http.StatusUnauthorized)
	exchange(ticket(w.memberA, "3"), http.StatusNoContent)
	low := ticket(w.memberA, "1.5.0")
	prerelease := ticket(w.memberA, "2.0.0-rc.1")
	invalid := ticket(w.memberA, "invalid")
	absent := ticket(w.memberA, "")
	current := ticket(w.memberA, "2.0")
	cookie := exchange(ticket(w.memberA, "1.5"), http.StatusNoContent).Cookies()[0]
	preview := c.do(http.MethodPost, path+"/previews", map[string]int{"port": 5173}, bearer(w.memberA), h, version("1.5"))
	expect(t, preview, http.StatusCreated, "")
	u, err := url.Parse(preview.str("url"))
	if err != nil {
		t.Fatal("invalid preview URL")
	}
	if resp, _ := gwRequest(t, gw, http.MethodGet, "5174-"+instance+"."+previewDomain, u.RequestURI(), nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong port: %d", resp.StatusCode)
	}
	type socket struct {
		net.Conn
		reader *bufio.Reader
	}
	open := func(v string) socket {
		t.Helper()
		conn, err := net.DialTimeout("tcp", strings.TrimPrefix(gw.URL, "http://"), 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		_, err = io.WriteString(conn, "GET /ws?og_ticket="+ticket(w.memberA, v)+" HTTP/1.1\r\nHost: "+host+"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n")
		if err != nil {
			t.Fatal(err)
		}
		reader := bufio.NewReader(conn)
		line, err := reader.ReadString('\n')
		if err != nil || !strings.Contains(line, " 101 ") {
			t.Fatalf("stream upgrade: %q %v", line, err)
		}
		for {
			line, err = reader.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			if line == "\r\n" {
				break
			}
		}
		return socket{conn, reader}
	}
	prior, modern, noHeader := open("1.5"), open("2"), open("")
	tx, err := db.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.Exec("SELECT set_config('app.platform_scope','on',true)"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec("SELECT id FROM gateway_tickets WHERE instance_id=$1 AND used_at IS NULL FOR UPDATE", instance); err != nil {
		t.Fatal(err)
	}
	type result struct {
		index, status int
		cookie        bool
	}
	results := make(chan result, 6)
	for i, tk := range []string{low, low, prerelease, invalid, absent, current} {
		go func() {
			req, _ := http.NewRequest(http.MethodGet, gw.URL+"/_og/session?og_ticket="+tk, nil)
			req.Host = host
			req.Header.Set(service.ClientVersionHeader, "3.0")
			resp, err := gw.Client().Do(req)
			if err != nil {
				results <- result{index: i}
				return
			}
			_ = resp.Body.Close()
			results <- result{i, resp.StatusCode, len(resp.Cookies()) != 0}
		}()
	}
	waitForBlockedSQL(t, "%ConsumeGatewayTicket%", 6)
	setMin("2.0.0")
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var lowRejected, duplicateRejected bool
	for range 6 {
		got := <-results
		if got.cookie != (got.index >= 4) {
			t.Fatalf("wrong cookie delivery at %d, status=%d", got.index, got.status)
		}
		switch got.index {
		case 0, 1:
			lowRejected = lowRejected || got.status == 409
			duplicateRejected = duplicateRejected || got.status == 401
		case 2, 3, 4, 5:
			if got.status != []int{409, 400, 204, 204}[got.index-2] {
				t.Fatalf("exchange %d status %d", got.index, got.status)
			}
		}
	}
	if !lowRejected || !duplicateRejected {
		t.Fatal("one-time consumption did not survive lock wait")
	}
	expectConnClosed(t, prior.Conn, prior.reader, 3*time.Second, "prior version remained connected")
	time.Sleep(250 * time.Millisecond)
	for _, s := range []socket{modern, noHeader} {
		_ = s.SetDeadline(time.Now().Add(2 * time.Second))
		_, _ = io.WriteString(s, "ok")
		b := make([]byte, 2)
		if _, err := io.ReadFull(s.reader, b); err != nil || string(b) != "ok" {
			t.Fatal("compatible stream closed")
		}
	}
	if resp, _ := gwRequest(t, gw, http.MethodGet, host, "/", map[string]string{"Cookie": cookie.Name + "=" + cookie.Value}); resp.StatusCode != 409 || len(resp.Cookies()) != 0 {
		t.Fatalf("cookie upgrade status=%d", resp.StatusCode)
	}
	if resp, _ := gwRequest(t, gw, http.MethodGet, u.Host, u.RequestURI(), nil); resp.StatusCode != 409 || len(resp.Cookies()) != 0 {
		t.Fatalf("preview upgrade status=%d", resp.StatusCode)
	}
	setMin("")
	exchange(low, http.StatusUnauthorized)
	exchange(ticket(w.memberA, "1.5"), http.StatusNoContent)
	if f.rt.revokeCalls.Load() != 0 {
		t.Fatal("version gates revoked other sessions")
	}
}
