//go:build integration

package test

import (
	"net/http"
	"slices"
	"testing"
	"time"
)

func TestInstanceShare(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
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
}
