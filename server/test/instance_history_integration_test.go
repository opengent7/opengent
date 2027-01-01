//go:build integration

package test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func TestInstanceEventsAndOperations(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	lp.setupFakeNode(t)

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "history", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "hibernated")

	ops := c.do(http.MethodGet, "/instances/"+id+"/operations", nil, bearer(w.memberA), h)
	expect(t, ops, http.StatusOK, "")
	items, _ := ops.body["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("operations: %v", ops.body)
	}
	first, second := items[0].(map[string]any), items[1].(map[string]any)
	if first["type"] != "hibernate" || first["status"] != "succeeded" || first["actor_type"] != "user" ||
		second["type"] != "create" || second["instance_id"] != id {
		t.Fatalf("operations: %v", ops.body)
	}
	page := c.do(http.MethodGet, "/instances/"+id+"/operations?page_size=1", nil, bearer(w.adminA), h)
	expect(t, page, http.StatusOK, "")
	next := page.str("next_page_token")
	if p, _ := page.body["items"].([]any); len(p) != 1 || next == "" {
		t.Fatalf("operations page 1: %v", page.body)
	}
	page = c.do(http.MethodGet, "/instances/"+id+"/operations?page_size=1&page_token="+next, nil, bearer(w.adminA), h)
	if p, _ := page.body["items"].([]any); len(p) != 1 || p[0].(map[string]any)["type"] != "create" || page.str("next_page_token") != "" {
		t.Fatalf("operations page 2: %v", page.body)
	}

	ev := c.do(http.MethodGet, "/instances/"+id+"/events", nil, bearer(w.memberA), h)
	expect(t, ev, http.StatusOK, "")
	all, _ := ev.body["items"].([]any)
	if len(all) < 4 {
		t.Fatalf("events: %v", ev.body)
	}
	var lastSeq float64
	seen := map[string]bool{}
	for i, it := range all {
		e := it.(map[string]any)
		seq, _ := e["seq"].(float64)
		if i > 0 && seq >= lastSeq {
			t.Fatalf("events must be newest first: %v", ev.body)
		}
		lastSeq = seq
		seen[e["type"].(string)] = true
		if d, _ := e["data"].(map[string]any); d == nil || (e["type"] == "instance.updated" && d["id"] != id) {
			t.Fatalf("event data: %v", e)
		}
	}
	if !seen["instance.updated"] || !seen["operation.updated"] {
		t.Fatalf("event types: %v", seen)
	}
	only := c.do(http.MethodGet, "/instances/"+id+"/events?type=instance.updated&page_size=2", nil, bearer(w.adminA), h)
	expect(t, only, http.StatusOK, "")
	onlyItems, _ := only.body["items"].([]any)
	if len(onlyItems) != 2 || only.str("next_page_token") == "" {
		t.Fatalf("filtered events: %v", only.body)
	}
	for _, it := range onlyItems {
		if it.(map[string]any)["type"] != "instance.updated" {
			t.Fatalf("filtered events: %v", only.body)
		}
	}
	if onlyItems[0].(map[string]any)["data"].(map[string]any)["state"] != "hibernated" {
		t.Fatalf("latest state event: %v", onlyItems[0])
	}
	rest := c.do(http.MethodGet, "/instances/"+id+"/events?type=instance.updated&page_token="+only.str("next_page_token"), nil, bearer(w.adminA), h)
	expect(t, rest, http.StatusOK, "")
	if r, _ := rest.body["items"].([]any); len(r) == 0 || r[0].(map[string]any)["seq"].(float64) >= onlyItems[1].(map[string]any)["seq"].(float64) {
		t.Fatalf("events page 2: %v", rest.body)
	}
	expect(t, c.do(http.MethodGet, "/instances/"+id+"/events?type=bogus", nil, bearer(w.memberA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodGet, "/instances/"+id+"/events?page_token=bad", nil, bearer(w.memberA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	for _, path := range []string{"/events", "/operations"} {
		expect(t, c.do(http.MethodGet, "/instances/"+id+path, nil, bearer(w.auditorA), h), http.StatusNotFound, "NOT_FOUND")
		expect(t, c.do(http.MethodGet, "/instances/"+id+path, nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
		expect(t, c.do(http.MethodGet, "/instances/"+ids.New(ids.Instance)+path, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	}
}

func TestRevokeInstanceSessions(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "revoke", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	revoke := func(token string, hdr opt) response {
		t.Helper()
		return c.do(http.MethodPost, "/instances/"+id+":revoke-sessions", nil, bearer(token), hdr)
	}

	expect(t, revoke(w.memberB, tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, revoke(w.auditorA, h), http.StatusNotFound, "NOT_FOUND")
	ro := c.do(http.MethodPost, "/me/api-tokens", map[string]any{"name": "ro", "scopes": []string{"read"}, "expires_in_days": 30}, bearer(w.memberA))
	expect(t, ro, http.StatusCreated, "")
	expect(t, revoke(ro.str("token"), h), http.StatusForbidden, "PERMISSION_DENIED")
	if n := f.rt.revokeCalls.Load(); n != 0 {
		t.Fatalf("denied requests revoked sessions %d times", n)
	}

	r = revoke(w.memberA, h)
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "revoked" || r.body["revoked_count"] != float64(1) || f.rt.revokeCalls.Load() != 1 {
		t.Fatalf("revoke: %v (calls %d)", r.body, f.rt.revokeCalls.Load())
	}
	if instanceSessionRevokeVersionInDB(t, id) != 0 {
		t.Fatal("an immediate revocation must clear the pending marker")
	}

	failures := auditCount(t, "revokeInstanceSessions", id, "failure")
	f.rt.revokeFailures.Store(1)
	expect(t, revoke(w.adminA, h), http.StatusConflict, "INSTANCE_UNAVAILABLE")
	if instanceSessionRevokeVersionInDB(t, id) == 0 {
		t.Fatal("a failed revocation must keep the pending marker")
	}
	if auditCount(t, "revokeInstanceSessions", id, "success") != 1 || auditCount(t, "revokeInstanceSessions", id, "failure") != failures+1 {
		t.Fatal("revocations must be audited with their result")
	}

	expect(t, c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "hibernated")
	calls := f.rt.revokeCalls.Load()
	r = revoke(w.memberA, h)
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "pending" || r.body["revoked_count"] != nil || f.rt.revokeCalls.Load() != calls {
		t.Fatalf("pending revoke: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+id+":wake", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "running")
	if f.rt.revokeCalls.Load() <= calls || instanceSessionRevokeVersionInDB(t, id) != 0 {
		t.Fatal("the pending revocation must run before the runtime is configured again")
	}
	if auditCount(t, "revokeInstanceSessions", id, "success") != 2 {
		t.Fatal("the pending revocation must be audited")
	}
}

const fakeLogToken = "ogt_LOGREDACTIONTESTTOKEN000000000001"

func TestInstanceLogs(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "logs", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	logs := func(token, query string, hdr opt) response {
		t.Helper()
		return c.do(http.MethodGet, "/instances/"+id+"/logs"+query, nil, bearer(token), hdr)
	}

	expect(t, logs(w.memberA, "", h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, logs(w.auditorA, "", h), http.StatusNotFound, "NOT_FOUND")
	expect(t, logs(w.memberB, "", tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, logs(w.adminA, "?tail=0", h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, logs(w.adminA, "?tail=1001", h), http.StatusBadRequest, "INVALID_ARGUMENT")

	r = logs(w.adminA, "", h)
	expect(t, r, http.StatusOK, "")
	lines, _ := r.body["lines"].([]any)
	if len(lines) != 3 || r.body["truncated"] != false || r.str("collected_at") == "" || f.rt.lastLogTail.Load() != 200 {
		t.Fatalf("logs: %v (tail %d)", r.body, f.rt.lastLogTail.Load())
	}
	if strings.Contains(r.raw(), fakeLogToken) || !strings.Contains(r.raw(), "Bearer [REDACTED]") || r.body["redactions"] != float64(1) {
		t.Fatalf("default logs must redact secrets: %s", r.raw())
	}
	expect(t, logs(w.adminA, "?tail=50", h), http.StatusOK, "")
	if f.rt.lastLogTail.Load() != 50 || auditCount(t, "getInstanceLogs", id, "success") != 2 {
		t.Fatal("logs must pass tail through and be audited")
	}

	logSettings := func(token string, on bool) response {
		t.Helper()
		return c.do(http.MethodPut, "/platform/instance-log-settings", map[string]any{"redact_secrets": on}, bearer(token))
	}
	expect(t, c.do(http.MethodGet, "/platform/instance-log-settings", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, logSettings(w.adminA, true), http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodGet, "/platform/instance-log-settings", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.body["redact_secrets"] != true {
		t.Fatalf("default settings: %v", r.body)
	}
	t.Cleanup(func() { logSettings(w.super, true) })
	expect(t, logSettings(w.super, false), http.StatusOK, "")
	if auditCount(t, "updateInstanceLogSettings", "instance_logs", "success") < 1 {
		t.Fatal("the setting change must be audited")
	}
	r = logs(w.adminA, "", h)
	expect(t, r, http.StatusOK, "")
	if !strings.Contains(r.raw(), fakeLogToken) || r.body["redactions"] != nil {
		t.Fatalf("unredacted logs when disabled: %s", r.raw())
	}
	expect(t, logSettings(w.super, true), http.StatusOK, "")

	f.rt.noLogs.Store(true)
	r = logs(w.adminA, "", h)
	expect(t, r, http.StatusConflict, "INVALID_STATE")
	if d, _ := r.body["error"].(map[string]any)["details"].(map[string]any); d["reason"] != "runtime_unsupported" {
		t.Fatalf("old runtime: %v", r.body)
	}

	expect(t, c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "hibernated")
	r = logs(w.adminA, "", h)
	expect(t, r, http.StatusConflict, "INVALID_STATE")
	if d, _ := r.body["error"].(map[string]any)["details"].(map[string]any); d["reason"] != "not_running" {
		t.Fatalf("not running: %v", r.body)
	}
}
