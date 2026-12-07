//go:build integration

package test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/config"
)

func TestServiceAccounts(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h, hB := tenantHeader(w.slugA), tenantHeader(w.slugB)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	post := func(token, path string, body map[string]any, hdr ...opt) response {
		return c.do(http.MethodPost, path, body, append([]opt{bearer(token), h}, hdr...)...)
	}
	get := func(token, path string) response { return c.do(http.MethodGet, path, nil, bearer(token), h) }
	patch := func(id string, body map[string]any) response {
		return c.do(http.MethodPatch, "/service-accounts/"+id, body, bearer(w.adminA), h)
	}
	me := c.do(http.MethodGet, "/me", nil, bearer(w.memberA))
	expect(t, me, http.StatusOK, "")
	memberID, _ := me.body["user"].(map[string]any)["id"].(string)

	body := map[string]any{"name": "ci-bot", "role": "project_admin", "project_ids": []string{w.p1}, "scopes": []string{"read", "write"}}
	expect(t, post(w.memberA, "/service-accounts", body), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/service-accounts", body, bearer(w.adminA), hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, post(w.adminA, "/service-accounts", map[string]any{"name": "x", "role": "tenant_admin", "project_ids": []string{w.p1}, "scopes": []string{"read"}}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, post(w.adminA, "/service-accounts", map[string]any{"name": "x", "role": "project_member", "scopes": []string{"read"}}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, post(w.adminA, "/service-accounts", map[string]any{"name": "x", "role": "project_member", "project_ids": []string{w.pB}, "scopes": []string{"read"}}), http.StatusNotFound, "NOT_FOUND")
	r := post(w.adminA, "/service-accounts", body)
	expect(t, r, http.StatusCreated, "")
	saID := r.str("id")
	if !strings.HasPrefix(saID, "sa_") || r.body["key_count"].(float64) != 0 || len(r.body["project_ids"].([]any)) != 1 {
		t.Fatalf("created service account: %v", r.body)
	}
	expect(t, post(w.adminA, "/service-accounts", body), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodGet, "/service-accounts/"+saID, nil, bearer(w.adminA), hB), http.StatusNotFound, "NOT_FOUND")

	tr := c.do(http.MethodPost, "/me/api-tokens", map[string]any{"name": "adm", "scopes": []string{"read", "write"}, "expires_in_days": 1}, bearer(w.adminA))
	expect(t, tr, http.StatusCreated, "")
	expect(t, post(tr.str("token"), "/service-accounts/"+saID+"/keys", map[string]any{"name": "k", "expires_in_days": 1}), http.StatusForbidden, "PERMISSION_DENIED")

	r = post(w.adminA, "/service-accounts/"+saID+"/keys", map[string]any{"name": "prod", "expires_in_days": 30})
	expect(t, r, http.StatusCreated, "")
	key, keyID := r.str("token"), r.str("id")
	if !strings.HasPrefix(key, "ogsa_") || !strings.HasPrefix(key, r.str("prefix")) {
		t.Fatalf("created key: %v", r.body)
	}
	if l := get(w.adminA, "/service-accounts/"+saID+"/keys"); len(l.body["items"].([]any)) != 1 || l.body["items"].([]any)[0].(map[string]any)["token"] != nil {
		t.Fatalf("key list: %v", l.body)
	}

	expect(t, get(key, "/projects/"+w.p1), http.StatusOK, "")
	expect(t, get(key, "/projects/"+w.p3), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/instances", nil, bearer(key), hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, get(key, "/audit-logs"), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, get(key, "/service-accounts"), http.StatusForbidden, "PERMISSION_DENIED")

	expect(t, post(key, "/instances", map[string]any{"name": "sa-dev", "project_id": w.p1}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, post(key, "/instances", map[string]any{"name": "sa-dev", "project_id": w.p1, "owner_id": saID}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, post(w.adminA, "/instances", map[string]any{"name": "adm-dev", "project_id": w.p1, "owner_id": memberID}), http.StatusForbidden, "PERMISSION_DENIED")
	r = post(key, "/instances", map[string]any{"name": "sa-dev", "project_id": w.p1, "owner_id": memberID})
	expect(t, r, http.StatusAccepted, "")
	inst := instOf(r)
	instID := inst["id"].(string)
	if inst["owner_id"] != memberID {
		t.Fatalf("instance owner: %v", inst)
	}
	expect(t, post(key, "/instances/"+instID+":connect", nil), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, get(key, "/instances/"+instID), http.StatusOK, "")

	if typ, params := auditActor(t, "createInstance", instID); typ != "service_account" || !strings.Contains(params, keyID) {
		t.Fatalf("audit actor %q params %s", typ, params)
	}

	if l := get(w.adminA, "/tenants/"+w.slugA+"/members"); strings.Contains(fmt.Sprint(l.body), saID) {
		t.Fatalf("members must not list service accounts: %v", l.body)
	}
	if l := get(w.adminA, "/projects/"+w.p1+"/members"); strings.Contains(fmt.Sprint(l.body), saID) {
		t.Fatalf("project members must not list service accounts: %v", l.body)
	}
	expect(t, c.do(http.MethodPatch, "/tenants/"+w.slugA+"/members/"+saID, map[string]any{"role": "tenant_admin"}, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")

	expect(t, patch(saID, map[string]any{"scopes": []string{"read"}}), http.StatusOK, "")
	expect(t, post(key, "/instances", map[string]any{"name": "sa-dev2", "project_id": w.p1, "owner_id": memberID}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, get(key, "/instances/"+instID), http.StatusOK, "")

	expect(t, patch(saID, map[string]any{"status": "disabled"}), http.StatusOK, "")
	expect(t, get(key, "/instances"), http.StatusForbidden, "ACCOUNT_DISABLED")
	expect(t, post(w.adminA, "/service-accounts/"+saID+"/keys", map[string]any{"name": "k2", "expires_in_days": 1}), http.StatusConflict, "INVALID_STATE")
	expect(t, patch(saID, map[string]any{"status": "active"}), http.StatusOK, "")
	expect(t, get(key, "/instances"), http.StatusOK, "")

	r = post(w.adminA, "/service-accounts/"+saID+"/keys", map[string]any{"name": "prod-2", "expires_in_days": 30, "rotate_from": keyID, "overlap_hours": 0})
	expect(t, r, http.StatusCreated, "")
	key2, key2ID := r.str("token"), r.str("id")
	expect(t, get(key, "/instances"), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, get(key2, "/instances"), http.StatusOK, "")
	expect(t, c.do(http.MethodDelete, "/service-accounts/"+saID+"/keys/"+key2ID, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	expect(t, get(key2, "/instances"), http.StatusUnauthorized, "UNAUTHENTICATED")

	r = patch(saID, map[string]any{"role": "tenant_admin", "project_ids": []string{}})
	expect(t, r, http.StatusOK, "")
	if len(r.body["project_ids"].([]any)) != 0 {
		t.Fatalf("tenant_admin service account must not keep projects: %v", r.body)
	}
	if auditCount(t, "createServiceAccount", saID, "success") != 1 || auditCount(t, "revokeServiceAccountKey", saID, "success") != 1 {
		t.Fatal("service account changes must be audited")
	}
}

func auditActor(t *testing.T, action, resourceID string) (actorType, params string) {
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
	if err := tx.QueryRowContext(ctx, `
		SELECT actor_type, params_digest::text FROM audit_logs WHERE action = $1 AND resource_id = $2
		ORDER BY created_at DESC, id DESC LIMIT 1`, action, resourceID).Scan(&actorType, &params); err != nil {
		t.Fatal(err)
	}
	return actorType, params
}

func TestServiceAccountRateLimit(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Auth.ServiceAccountRateLimit = 3 })
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	r := c.do(http.MethodPost, "/service-accounts", map[string]any{"name": "rl", "role": "tenant_admin", "scopes": []string{"read"}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	r = c.do(http.MethodPost, "/service-accounts/"+r.str("id")+"/keys", map[string]any{"name": "k", "expires_in_days": 1}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	key := r.str("token")
	for range 3 {
		expect(t, c.do(http.MethodGet, "/projects", nil, bearer(key), h), http.StatusOK, "")
	}
	r = c.do(http.MethodGet, "/projects", nil, bearer(key), h)
	expect(t, r, http.StatusTooManyRequests, "RATE_LIMITED")
	if r.header.Get("Retry-After") == "" {
		t.Fatal("rate limited responses must carry Retry-After")
	}
	expect(t, c.do(http.MethodGet, "/projects", nil, bearer(w.adminA), h), http.StatusOK, "")
}
