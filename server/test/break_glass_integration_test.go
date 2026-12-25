//go:build integration

package test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBreakGlass(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	runtimeID := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	execPlatform(t, "UPDATE runtime_versions SET controlled_access_v2_known=true WHERE id=$1", runtimeID)
	f, _, _ := lp.setupFakeNode(t)
	f.forward = startFakeForward(t, lp.nodePlatform)
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "owned", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	inst := instOf(r)["id"].(string)
	lp.waitState(t, inst, "running")
	gw := startGatewayWithReauthorizeInterval(t, lp, 100*time.Millisecond)
	host := inst + "." + envDomain
	gateway := func(token string) int {
		t.Helper()
		resp, _ := gwRequest(t, gw, http.MethodGet, host, "/api", map[string]string{"X-OpenGent-Authorization": "Bearer " + token})
		return resp.StatusCode
	}
	post := func(token, path string, body map[string]any) response {
		return c.do(http.MethodPost, path, body, bearer(token), h)
	}
	grantOf := func(token string, body map[string]any) response {
		return post(token, "/instances/"+inst+"/break-glass-grants", body)
	}
	reason := map[string]any{"reason": "investigate a stuck turn reported in OPS-123", "duration_minutes": 30}

	expect(t, grantOf(w.adminA, map[string]any{"reason": "short"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, grantOf(w.adminA, map[string]any{"reason": "investigate a stuck turn", "duration_minutes": 300}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, grantOf(w.memberA, reason), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, grantOf(w.auditorA, reason), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/instances/"+inst+"/break-glass-grants", reason, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	if gateway(w.adminA) != http.StatusNotFound {
		t.Fatal("an admin without a grant must not reach the instance")
	}

	r = grantOf(w.adminA, reason)
	expect(t, r, http.StatusCreated, "")
	g1 := r.str("id")
	if r.str("status") != "active" || r.str("approval_mode") != "notify" || r.body["expires_at"] == nil || r.body["include_filesystem"] != false {
		t.Fatalf("notify grant: %v", r.body)
	}
	expect(t, grantOf(w.adminA, reason), http.StatusConflict, "CONFLICT")
	if !hasNotification(t, c, w.memberA, "break_glass.break_glass_granted") {
		t.Fatal("the owner must be notified of break-glass access")
	}

	if gateway(w.adminA) != http.StatusOK || gateway(w.super) != http.StatusNotFound {
		t.Fatal("only the requester holding an active grant may reach the instance")
	}
	expect(t, post(w.memberA, "/break-glass-grants/"+g1+":connect", nil), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, post(w.memberA, "/instances/"+inst+":hibernate", nil), http.StatusAccepted, "")
	lp.waitState(t, inst, "hibernated")
	execPlatform(t, "UPDATE runtime_versions SET min_client_version='2.0.0' WHERE id=$1", runtimeID)
	connectPath := "/break-glass-grants/" + g1 + ":connect"
	expect(t, c.do(http.MethodPost, connectPath, nil, bearer(w.adminA), h, func(req *http.Request) {
		req.Header.Set("X-OpenGent-Client-Version", "1.5")
	}), http.StatusConflict, "CLIENT_UPGRADE_REQUIRED")
	if auditCount(t, "wakeInstance", inst, "success") != 0 {
		t.Fatal("incompatible client woke a hibernated instance")
	}
	expect(t, post(w.adminA, connectPath, nil), http.StatusServiceUnavailable, "INSTANCE_WAKING")
	lp.waitState(t, inst, "running")
	r = post(w.adminA, connectPath, nil)
	expect(t, r, http.StatusOK, "")
	if !strings.HasPrefix(r.str("pairing_credential"), "PAIRING-SECRET-") || r.str("environment_url") != "https://"+host {
		t.Fatalf("break-glass connect: %v", r.body)
	}
	f.rt.mu.Lock()
	labels := slices.Clone(f.rt.pairingLabels)
	f.rt.mu.Unlock()
	if !slices.Contains(labels, "opengent-break-glass-"+g1) {
		t.Fatalf("break-glass pairing labels: %v", labels)
	}
	expect(t, post(w.adminA, "/instances/"+inst+"/gateway-tickets", nil), http.StatusCreated, "")
	if auditCount(t, "connectBreakGlassGrant", inst, "success") != 1 || auditParamsContaining(t, "PAIRING-SECRET") != 0 {
		t.Fatal("break-glass connect must be audited without the credential")
	}

	for _, tok := range []string{w.adminA, w.memberA} {
		if l := c.do(http.MethodGet, "/break-glass-grants?instance_id="+inst, nil, bearer(tok), h); len(l.body["items"].([]any)) != 1 {
			t.Fatalf("list as %s: %v", tok[:8], l.body)
		}
	}
	expect(t, c.do(http.MethodGet, "/break-glass-grants/"+g1, nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")

	r = post(w.memberA, "/break-glass-grants/"+g1+":revoke", nil)
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "revoked" || gateway(w.adminA) != http.StatusNotFound {
		t.Fatalf("revoked grant: %v", r.body)
	}
	waitFor(t, func() bool {
		f.rt.mu.Lock()
		defer f.rt.mu.Unlock()
		return slices.Contains(f.rt.revokeLabels, "opengent-break-glass-"+g1)
	})
	expect(t, post(w.adminA, "/break-glass-grants/"+g1+":connect", nil), http.StatusConflict, "INVALID_STATE")
	expect(t, post(w.adminA, "/break-glass-grants/"+g1+":revoke", nil), http.StatusConflict, "INVALID_STATE")

	policy := func(mode string) response {
		body := map[string]any{"min_sandbox_level": "standard", "allow_member_capabilities": true}
		if mode != "" {
			body["break_glass_approval"] = mode
		}
		return c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", body, bearer(w.adminA))
	}
	expect(t, policy("auto"), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = policy("owner_approval")
	expect(t, r, http.StatusOK, "")
	if r.body["security_policy"].(map[string]any)["break_glass_approval"] != "owner_approval" {
		t.Fatalf("policy: %v", r.body)
	}
	if !hasNotification(t, c, w.memberA, "break_glass.policy_changed") || !hasNotification(t, c, w.auditorA, "break_glass.policy_changed") {
		t.Fatal("changing the approval mode must notify every member")
	}
	if r = policy(""); r.body["security_policy"].(map[string]any)["break_glass_approval"] != "owner_approval" {
		t.Fatalf("omitting break_glass_approval must keep it: %v", r.body)
	}

	r = grantOf(w.adminA, map[string]any{"reason": "check the workspace after the failed deploy", "include_filesystem": true})
	expect(t, r, http.StatusCreated, "")
	g2 := r.str("id")
	if r.str("status") != "pending" || r.body["approval_deadline"] == nil || r.body["duration_minutes"].(float64) != 60 {
		t.Fatalf("pending grant: %v", r.body)
	}
	if gateway(w.adminA) != http.StatusNotFound || !hasNotification(t, c, w.memberA, "break_glass.break_glass_approval_requested") {
		t.Fatal("a pending grant must not open the gateway, and the owner must be asked to approve")
	}
	expect(t, post(w.adminA, "/break-glass-grants/"+g2+":approve", nil), http.StatusForbidden, "PERMISSION_DENIED")
	r = post(w.memberA, "/break-glass-grants/"+g2+":approve", nil)
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "active" || r.str("decided_by") == "" || gateway(w.adminA) != http.StatusOK {
		t.Fatalf("approved grant: %v", r.body)
	}
	r = post(w.adminA, "/break-glass-grants/"+g2+":connect", nil)
	expect(t, r, http.StatusOK, "")
	ctx := context.Background()
	if err := lp.built.BreakGlass.Sweep(ctx, time.Now().Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if g := c.do(http.MethodGet, "/break-glass-grants/"+g2, nil, bearer(w.adminA), h); g.str("status") != "expired" {
		t.Fatalf("expired grant: %v", g.body)
	}
	f.rt.mu.Lock()
	revoked := slices.Contains(f.rt.revokeLabels, "opengent-break-glass-"+g2)
	f.rt.mu.Unlock()
	if !revoked || !hasNotification(t, c, w.adminA, "break_glass.break_glass_expired") {
		t.Fatal("expiry must revoke the grant's sessions and notify the requester")
	}

	r = grantOf(w.adminA, reason)
	expect(t, r, http.StatusCreated, "")
	g3 := r.str("id")
	if err := lp.built.BreakGlass.Sweep(ctx, time.Now().Add(31*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if g := c.do(http.MethodGet, "/break-glass-grants/"+g3, nil, bearer(w.adminA), h); g.str("status") != "denied" || g.body["decided_by"] != nil {
		t.Fatalf("timed-out grant: %v", g.body)
	}
	expect(t, post(w.memberA, "/break-glass-grants/"+g3+":approve", nil), http.StatusConflict, "INVALID_STATE")

	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "admins", "project_id": w.p2}, bearer(w.adminA), h)
	expect(t, r, http.StatusAccepted, "")
	other := instOf(r)["id"].(string)
	lp.waitState(t, other, "running")
	r = post(w.memberA, "/instances/"+other+"/break-glass-grants", reason)
	expect(t, r, http.StatusCreated, "")
	g4 := r.str("id")
	expect(t, post(w.adminA, "/break-glass-grants/"+g4+":approve", nil), http.StatusOK, "")
	f.rt.legacyPairing.Store(true)
	expect(t, post(w.memberA, "/break-glass-grants/"+g4+":connect", nil), http.StatusConflict, "INSTANCE_UNAVAILABLE")
	f.rt.legacyPairing.Store(false)

	for _, action := range []string{"createBreakGlassGrant", "revokeBreakGlassGrant", "approveBreakGlassGrant", "expireBreakGlassGrant", "timeoutBreakGlassGrant"} {
		if n := auditCountAction(t, action); n == 0 {
			t.Fatalf("%s must be audited", action)
		}
	}
}

func hasNotification(t *testing.T, c *client, token, typ string) bool {
	t.Helper()
	r := c.do(http.MethodGet, "/me/notifications?page_size=100", nil, bearer(token))
	for _, it := range r.body["items"].([]any) {
		if it.(map[string]any)["type"] == typ {
			return true
		}
	}
	return false
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func auditCountAction(t *testing.T, action string) int {
	t.Helper()
	ctx := context.Background()
	tx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM audit_logs WHERE action = $1`, action).Scan(&n); err != nil {
		t.Fatal(fmt.Errorf("count %s: %w", action, err))
	}
	return n
}
