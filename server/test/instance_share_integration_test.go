//go:build integration

package test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/auth"
)

func TestInstanceShare(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	runtimeID := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	execPlatform(t, "UPDATE runtime_versions SET controlled_access_v2_known=true WHERE id=$1", runtimeID)
	f, _, _ := lp.setupFakeNode(t)
	f.forward = startFakeForward(t, lp.nodePlatform)
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "shared", "project_id": w.p1}, bearer(w.memberA), h)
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
	post := func(token, path string, body any) response {
		t.Helper()
		return c.do(http.MethodPost, path, body, bearer(token), h)
	}
	share := func(token string, body map[string]any) response {
		t.Helper()
		return post(token, "/instances/"+inst+"/shares", body)
	}

	adminID, auditorID, memberID := mustUserID(t, c, w.adminA), mustUserID(t, c, w.auditorA), mustUserID(t, c, w.memberA)
	expect(t, post(w.adminA, "/projects/"+w.p1+"/members", map[string]any{"user_id": adminID, "role": "project_member"}), http.StatusCreated, "")

	expect(t, share(w.adminA, map[string]any{"grantee_id": adminID}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, share(w.memberA, map[string]any{"grantee_id": auditorID}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, share(w.memberA, map[string]any{"grantee_id": memberID}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, share(w.memberA, map[string]any{"grantee_id": adminID, "duration_minutes": 20000}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/instances/"+inst+"/shares", map[string]any{"grantee_id": adminID}, bearer(w.memberB), tenantHeader(w.slugB)),
		http.StatusNotFound, "NOT_FOUND")
	if gateway(w.adminA) != http.StatusNotFound {
		t.Fatal("no access before the share")
	}

	r = share(w.memberA, map[string]any{"grantee_id": adminID, "duration_minutes": 2880})
	expect(t, r, http.StatusCreated, "")
	g := r.str("id")
	if r.str("kind") != "share" || r.str("status") != "active" || r.str("requester_id") != adminID || r.str("reason") != "" {
		t.Fatalf("share: %v", r.body)
	}
	expect(t, share(w.memberA, map[string]any{"grantee_id": adminID}), http.StatusConflict, "CONFLICT")
	if !hasNotification(t, c, w.adminA, "break_glass.share_granted") {
		t.Fatal("the grantee must be notified")
	}
	if gateway(w.adminA) != http.StatusOK || gateway(w.auditorA) != http.StatusNotFound {
		t.Fatal("only the grantee may reach the shared instance")
	}
	expect(t, post(w.memberA, "/break-glass-grants/"+g+":connect", nil), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, post(w.adminA, "/break-glass-grants/"+g+":connect", nil), http.StatusOK, "")
	f.rt.mu.Lock()
	labels := slices.Clone(f.rt.pairingLabels)
	f.rt.mu.Unlock()
	if !slices.Contains(labels, "opengent-share-"+g) {
		t.Fatalf("share pairing labels: %v", labels)
	}
	if l := c.do(http.MethodGet, "/break-glass-grants?kind=share", nil, bearer(w.adminA), h); len(l.body["items"].([]any)) != 1 {
		t.Fatalf("grantee list: %v", l.body)
	}
	if l := c.do(http.MethodGet, "/break-glass-grants?kind=break_glass&instance_id="+inst, nil, bearer(w.memberA), h); len(l.body["items"].([]any)) != 0 {
		t.Fatalf("kind filter: %v", l.body)
	}
	expect(t, c.do(http.MethodGet, "/break-glass-grants?kind=other", nil, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	if auditCount(t, "createInstanceShare", inst, "success") != 1 {
		t.Fatal("share must be audited")
	}

	issue := func() string {
		t.Helper()
		result := post(w.adminA, "/instances/"+inst+"/gateway-tickets", nil)
		expect(t, result, http.StatusCreated, "")
		return result.str("ticket")
	}
	secondLogin := c.login("admin-"+w.slugA+"@example.com", "authz-password-1")
	expect(t, secondLogin, http.StatusOK, "")
	secondTicket := post(secondLogin.str("access_token"), "/instances/"+inst+"/gateway-tickets", nil)
	expect(t, secondTicket, http.StatusCreated, "")
	oldTicket := issue()
	execPlatform(t, "UPDATE auth_sessions SET revoked_at=now() WHERE family_id=(SELECT session_id FROM gateway_tickets WHERE token_hash=$1)", auth.HashToken(secondTicket.str("ticket")))
	if resp, _ := gwRequest(t, gw, http.MethodGet, host, "/_og/session?og_ticket="+secondTicket.str("ticket"), nil); resp.StatusCode != http.StatusUnauthorized || len(resp.Cookies()) != 0 {
		t.Fatal("revoked login could redeem its grant ticket")
	}
	if gateway(w.adminA) != http.StatusOK {
		t.Fatal("revoking the second login affected the original grantee")
	}
	expect(t, c.do(http.MethodDelete, "/projects/"+w.p1+"/members/"+adminID, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	waitFor(t, func() bool { return gateway(w.adminA) == http.StatusNotFound })
	if got := c.do(http.MethodGet, "/break-glass-grants/"+g, nil, bearer(w.adminA), h); got.str("status") != "revoked" {
		t.Fatalf("removing project member must permanently revoke share: %v", got.body)
	}
	expect(t, post(w.adminA, "/projects/"+w.p1+"/members", map[string]any{"user_id": adminID, "role": "project_member"}), http.StatusCreated, "")
	if gateway(w.adminA) != http.StatusNotFound {
		t.Fatal("re-adding project member must not resurrect a revoked share")
	}

	r = share(w.memberA, map[string]any{"grantee_id": adminID, "duration_minutes": 2880})
	expect(t, r, http.StatusCreated, "")
	g2 := r.str("id")
	for ticket, status := range map[string]int{oldTicket: http.StatusUnauthorized, issue(): http.StatusNoContent} {
		res, _ := gwRequest(t, gw, http.MethodGet, host, "/_og/session?og_ticket="+ticket, nil)
		if res.StatusCode != status || (len(res.Cookies()) != 0) != (status == http.StatusNoContent) {
			t.Fatalf("share ticket after grant replacement = %d, want %d", res.StatusCode, status)
		}
	}
	for _, includeFilesystem := range []bool{true, false} {
		prior := issue()
		execPlatform(t, "UPDATE break_glass_grants SET include_filesystem=$1 WHERE id=$2", includeFilesystem, g2)
		if res, _ := gwRequest(t, gw, http.MethodGet, host, "/_og/session?og_ticket="+prior, nil); res.StatusCode != http.StatusUnauthorized || len(res.Cookies()) != 0 {
			t.Fatalf("old share scopes accepted after include_filesystem=%v", includeFilesystem)
		}
	}
	prior := issue()
	execPlatform(t, "UPDATE break_glass_grants SET kind='break_glass',reason='test role transition',duration_minutes=60 WHERE id=$1", g2)
	if res, _ := gwRequest(t, gw, http.MethodGet, host, "/_og/session?og_ticket="+prior, nil); res.StatusCode != http.StatusUnauthorized || len(res.Cookies()) != 0 {
		t.Fatal("share ticket accepted after same-ID role transition")
	}
	execPlatform(t, "UPDATE break_glass_grants SET kind='share',reason='',duration_minutes=2880 WHERE id=$1", g2)
	execPlatform(t, "UPDATE runtime_versions SET min_client_version='2.0.0' WHERE id=$1", runtimeID)
	for _, version := range []string{"bad", "1.5.0", "2.0.0"} {
		access := c.do(http.MethodGet, "/instances/"+inst+"/content-access?expected_access=share%2F"+g, nil, bearer(w.adminA), h, func(req *http.Request) {
			req.Header.Set("X-OpenGent-Client-Version", version)
		})
		expect(t, access, http.StatusNotFound, "NOT_FOUND")
		if access.header.Get("X-OpenGent-Content-Access") != "1" {
			t.Fatal("replaced share must return a verified denial")
		}
	}
	expect(t, c.do(http.MethodGet, "/instances/"+inst+"/content-access?expected_access=share%2F"+g2, nil, bearer(w.adminA), h), http.StatusOK, "")
	if gateway(w.adminA) != http.StatusOK {
		t.Fatal("re-granted share must admit the re-added project member")
	}
	expect(t, post(w.adminA, "/break-glass-grants/"+g2+":connect", nil), http.StatusOK, "")

	r = post(w.memberA, "/break-glass-grants/"+g2+":revoke", nil)
	expect(t, r, http.StatusOK, "")
	if gateway(w.adminA) != http.StatusNotFound {
		t.Fatal("a revoked share must not admit the grantee")
	}
	waitFor(t, func() bool {
		f.rt.mu.Lock()
		defer f.rt.mu.Unlock()
		return slices.Contains(f.rt.revokeLabels, "opengent-share-"+g2)
	})
	if !hasNotification(t, c, w.adminA, "break_glass.share_revoked") {
		t.Fatal("the grantee must be notified of the revocation")
	}
	r = share(w.memberA, map[string]any{"grantee_id": adminID})
	expect(t, r, http.StatusCreated, "")
	g3 := r.str("id")
	pending := issue()
	before := auditCount(t, "revokeBreakGlassGrant", inst, "success")
	execPlatform(t, "UPDATE runtime_versions SET controlled_access_v2=false, controlled_access_v2_known=false WHERE id=$1", runtimeID)
	execPlatform(t, "UPDATE users SET status='disabled' WHERE id=$1", adminID)
	if err := lp.built.BreakGlass.Sweep(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	execPlatform(t, "UPDATE users SET status='active' WHERE id=$1", adminID)
	if gateway(w.adminA) != http.StatusNotFound || gateway(w.memberA) != http.StatusOK {
		t.Fatal("re-enabling grantee revived a terminated grant or disrupted the owner")
	}
	if resp, _ := gwRequest(t, gw, http.MethodGet, host, "/_og/session?og_ticket="+pending, nil); resp.StatusCode != http.StatusNotFound || len(resp.Cookies()) != 0 {
		t.Fatalf("ticket for a terminated grant returned %d", resp.StatusCode)
	}
	label := "opengent-share-" + g3
	revocations := func() int {
		f.rt.mu.Lock()
		defer f.rt.mu.Unlock()
		count := 0
		for _, got := range f.rt.revokeLabels {
			if got == label {
				count++
			}
		}
		return count
	}
	if revocations() != 0 {
		t.Fatal("revocation attempted with unconfirmed capability")
	}
	execPlatform(t, "UPDATE runtime_versions SET controlled_access_v2_known=true WHERE id=$1", runtimeID)
	execPlatform(t, "UPDATE break_glass_grants SET revoke_next_attempt_at=now() WHERE id=$1 AND revoke_attempts=1 AND NOT sessions_revoked", g3)
	for range 2 {
		if err := lp.built.BreakGlass.Sweep(t.Context(), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if revocations() != 1 || auditCount(t, "revokeBreakGlassGrant", inst, "success") != before+1 {
		t.Fatal("pending revocation must retry once with the original grant label and a single transition audit")
	}
	execPlatform(t, "UPDATE break_glass_grants SET legacy_resweep_after=now() WHERE id=$1 AND legacy_resweep_after IS NOT NULL", g3)
	if err := lp.built.BreakGlass.Sweep(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if revocations() != 2 {
		t.Fatal("missing legacy resweep of the revoked grant")
	}
}
