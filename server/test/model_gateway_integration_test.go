//go:build integration

package test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const gatewayMasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="

func newGatewayClient(t *testing.T) (*client, *syncBuffer) {
	t.Helper()
	cfg := testConfig()
	cfg.Secrets.MasterKey = gatewayMasterKey
	logs := &syncBuffer{}
	h, err := app.NewServerHandler(context.Background(), cfg, db, fastArgon, newTestLogger(logs))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { checkAuditLogs(t, logs) })
	return &client{t: t, h: h}, logs
}

func items(r response) []map[string]any {
	raw, _ := r.body["items"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, it := range raw {
		out = append(out, it.(map[string]any))
	}
	return out
}

func TestModelGatewayProvidersAndAccounts(t *testing.T) {
	c, logs := newGatewayClient(t)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	const (
		inferenceKey  = "cpa-INFERENCE-SECRET-1111"
		managementKey = "cpa-MANAGEMENT-SECRET-2222"
		upstreamKey   = "sk-ant-UPSTREAM-SECRET-3333"
		rotatedKey    = "sk-ant-ROTATED-SECRET-4444"
	)
	native := map[string]any{"plugin_key": "opengent", "name": "Anthropic 主账号", "upstream_provider": "anthropic"}

	for _, tok := range []string{w.memberA, w.auditorA} {
		expect(t, c.do(http.MethodPost, "/model-gateway/providers", native, bearer(tok), h), http.StatusForbidden, "PERMISSION_DENIED")
		expect(t, c.do(http.MethodGet, "/model-gateway/providers", nil, bearer(tok), h), http.StatusForbidden, "PERMISSION_DENIED")
	}
	expect(t, c.do(http.MethodGet, "/model-gateway/providers", nil, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")

	r := c.do(http.MethodPost, "/model-gateway/providers", native, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	nativeID := r.str("id")
	if r.str("provider_kind") != "native" || !ids.Valid(ids.ModelGatewayProvider, nativeID) {
		t.Fatalf("native provider: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/model-gateway/providers", native, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	second := map[string]any{"plugin_key": "opengent", "name": "Anthropic 备用", "upstream_provider": "anthropic"}
	expect(t, c.do(http.MethodPost, "/model-gateway/providers", second, bearer(w.adminA), h), http.StatusCreated, "")
	for _, bad := range []map[string]any{
		{"plugin_key": "opengent", "name": "x1"},
		{"plugin_key": "opengent", "name": "x2", "upstream_provider": "anthropic", "inference_api_key": "k"},
		{"plugin_key": "cliproxyapi", "name": "x3", "inference_base_url": "https://cpa.example.com"},
		{"plugin_key": "cliproxyapi", "name": "x5", "inference_base_url": "https://cpa.example.com", "inference_api_key": "k", "management_api_key": "m"},
	} {
		expect(t, c.do(http.MethodPost, "/model-gateway/providers", bad, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	}
	expect(t, c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "cliproxyapi", "name": "x4", "inference_base_url": "http://169.254.169.254", "inference_api_key": "k",
	}, bearer(w.adminA), h), http.StatusBadRequest, "ADDRESS_NOT_ALLOWED")

	ext := map[string]any{
		"plugin_key": "cliproxyapi", "name": "CLIProxy", "inference_base_url": "https://cpa.example.com/",
		"inference_api_key": inferenceKey, "management_base_url": "https://cpa.example.com/admin", "management_api_key": managementKey,
	}
	expect(t, c.do(http.MethodPost, "/model-gateway/providers", ext, bearer(w.adminA), h), http.StatusConflict, "MODEL_GATEWAY_PLUGIN_DISABLED")
	enableGatewayPlugin(t, c, w.adminA, h, "cliproxyapi")
	r = c.do(http.MethodPost, "/model-gateway/providers", ext, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	extID := r.str("id")
	if r.str("inference_key_last4") != "1111" || r.str("management_key_last4") != "2222" || r.str("inference_base_url") != "https://cpa.example.com" {
		t.Fatalf("external provider: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+extID+"/accounts",
		map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": "k"}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+extID, map[string]any{"management_base_url": ""}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("management_key_last4") != "" || r.str("management_base_url") != "" || r.str("inference_key_last4") != "1111" {
		t.Fatalf("remove management: %v", r.body)
	}
	// D-150: cross-host external inference_base_url change without rotating inference_api_key must fail with 409 CREDENTIAL_REBIND_REQUIRED.
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+extID, map[string]any{"inference_base_url": "https://cpa-new.example.com/v1"}, bearer(w.adminA), h),
		http.StatusConflict, "CREDENTIAL_REBIND_REQUIRED")
	// Same-origin /v1 path adjustment preserves inference_api_key without re-entry.
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+extID, map[string]any{"inference_base_url": "https://cpa.example.com/v1"}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("inference_base_url") != "https://cpa.example.com/v1" || r.str("inference_key_last4") != "1111" {
		t.Fatalf("same-origin external inference_base_url update: %v", r.body)
	}
	// Cross-host external inference_base_url update with a fresh inference_api_key succeeds and rotates last4.
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+extID, map[string]any{
		"inference_base_url": "https://cpa-new.example.com/v1",
		"inference_api_key":  "sk-cpa-inf-rotated-5555",
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("inference_base_url") != "https://cpa-new.example.com/v1" || r.str("inference_key_last4") != "5555" {
		t.Fatalf("cross-host external inference_base_url update with new key: %v", r.body)
	}

	acct := map[string]any{"account_label": "研发主 Key", "auth_kind": "api_key", "api_key": upstreamKey}
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/accounts", acct, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/accounts", acct, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	acctID := r.str("id")
	if r.str("credential_last4") != "3333" {
		t.Fatalf("account: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/accounts", acct, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/accounts",
		map[string]any{"account_label": "oauth", "auth_kind": "oauth_subscription", "api_key": "k"}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+nativeID+"/accounts/"+acctID, map[string]any{"api_key": rotatedKey}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("credential_last4") != "4444" {
		t.Fatalf("rotate: %v", r.body)
	}
	if lim, ok := r.body["limits"].(map[string]any); !ok || len(lim) != 0 {
		t.Fatalf("default limits: %v", r.body)
	}
	for _, bad := range []map[string]any{{"max_concurrency": 1001}, {"max_rpm": 10001}, {"max_concurrency": -1}} {
		expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+nativeID+"/accounts/"+acctID, map[string]any{"limits": bad}, bearer(w.adminA), h),
			http.StatusBadRequest, "INVALID_ARGUMENT")
	}
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+nativeID+"/accounts/"+acctID,
		map[string]any{"limits": map[string]any{"max_concurrency": 2, "max_rpm": 0}}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if lim := r.body["limits"].(map[string]any); lim["max_concurrency"] != float64(2) || lim["max_rpm"] != float64(0) {
		t.Fatalf("set limits: %v", r.body)
	}
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+nativeID+"/accounts/"+acctID, map[string]any{"status": "active"}, bearer(w.adminA), h)
	if lim := r.body["limits"].(map[string]any); lim["max_concurrency"] != float64(2) {
		t.Fatalf("a patch without limits must keep them: %v", r.body)
	}
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+nativeID+"/accounts/"+acctID, map[string]any{"limits": map[string]any{"max_rpm": 30}}, bearer(w.adminA), h)
	if lim := r.body["limits"].(map[string]any); len(lim) != 1 || lim["max_rpm"] != float64(30) {
		t.Fatalf("limits are replaced as a whole: %v", r.body)
	}
	r = c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/accounts", map[string]any{
		"account_label": "limited", "auth_kind": "api_key", "api_key": "sk-limited-0000", "limits": map[string]any{"max_concurrency": 5},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	if lim := r.body["limits"].(map[string]any); len(lim) != 1 || lim["max_concurrency"] != float64(5) {
		t.Fatalf("create with limits: %v", r.body)
	}
	expect(t, c.do(http.MethodDelete, "/model-gateway/providers/"+nativeID+"/accounts/"+r.str("id"), nil, bearer(w.adminA), h), http.StatusNoContent, "")
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+extID+"/accounts/"+acctID, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")

	secretID := gatewayAccountSecret(t, w.tenantA, acctID)
	secrets := c.do(http.MethodGet, "/secrets", nil, bearer(w.adminA), h)
	expect(t, secrets, http.StatusOK, "")
	if strings.Contains(secrets.raw(), secretID) {
		t.Fatalf("gateway secrets must not be listed: %s", secrets.raw())
	}
	expect(t, c.do(http.MethodGet, "/secrets/"+secretID, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodDelete, "/secrets/"+secretID, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/model-providers", map[string]any{
		"type": "anthropic", "name": "borrow", "secret_id": secretID, "models": []map[string]any{{"slug": "m"}},
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	rb := c.do(http.MethodPost, "/model-gateway/providers", native, bearer(w.super), tenantHeader(w.slugB))
	expect(t, rb, http.StatusCreated, "")
	idB := rb.str("id")
	for _, m := range []string{http.MethodGet, http.MethodPatch, http.MethodDelete} {
		expect(t, c.do(m, "/model-gateway/providers/"+idB, map[string]any{"name": "x"}, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	}
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+nativeID, nil, bearer(w.super), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+idB+"/accounts", nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")

	r = c.do(http.MethodGet, "/model-gateway/providers?page_size=2", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if len(items(r)) != 2 || r.str("next_page_token") == "" {
		t.Fatalf("page 1: %v", r.body)
	}
	r2 := c.do(http.MethodGet, "/model-gateway/providers?page_size=2&page_token="+r.str("next_page_token"), nil, bearer(w.adminA), h)
	expect(t, r2, http.StatusOK, "")
	if len(items(r2)) != 1 || r2.body["next_page_token"] != nil {
		t.Fatalf("page 2: %v", r2.body)
	}

	for _, path := range []string{"/model-gateway/providers", "/model-gateway/providers/" + extID, "/model-gateway/providers/" + nativeID + "/accounts"} {
		rr := c.do(http.MethodGet, path, nil, bearer(w.adminA), h)
		expect(t, rr, http.StatusOK, "")
		for _, k := range []string{inferenceKey, managementKey, upstreamKey, rotatedKey} {
			if strings.Contains(rr.raw(), k) {
				t.Fatalf("%s leaks a credential", path)
			}
		}
	}
	for _, k := range []string{"INFERENCE-SECRET", "MANAGEMENT-SECRET", "UPSTREAM-SECRET", "ROTATED-SECRET"} {
		if n := auditParamsContaining(t, k); n != 0 {
			t.Fatalf("audit params contain %s (%d rows)", k, n)
		}
		if strings.Contains(logs.String(), k) {
			t.Fatalf("logs contain %s", k)
		}
	}
	for action, want := range map[string]struct {
		id    string
		count int
	}{
		"createModelGatewayProvider": {extID, 1},
		"updateModelGatewayProvider": {extID, 3},
		"createModelGatewayAccount":  {acctID, 1},
		"updateModelGatewayAccount":  {acctID, 4},
	} {
		if got := auditCount(t, action, want.id, "success"); got != want.count {
			t.Fatalf("%s must be audited %d times, got %d", action, want.count, got)
		}
	}

	expect(t, c.do(http.MethodDelete, "/model-gateway/providers/"+nativeID, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+nativeID+"/accounts/"+acctID, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	if gatewaySecretCount(t, w.tenantA, secretID) != 0 {
		t.Fatal("the account secret must be deleted with the provider")
	}
	if auditCount(t, "deleteModelGatewayProvider", nativeID, "success") != 1 {
		t.Fatal("delete must be audited")
	}
}

func TestModelRouteGroupRevisions(t *testing.T) {
	c, _ := newGatewayClient(t)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	mk := func(name string) string {
		r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{"plugin_key": "opengent", "name": name, "upstream_provider": "anthropic"}, bearer(w.adminA), h)
		expect(t, r, http.StatusCreated, "")
		id := r.str("id")
		expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+id+"/models", map[string]any{
			"backend_model": "claude-sonnet-5", "model_slug": "claude-sonnet", "protocols": []string{"anthropic", "chat"},
		}, bearer(w.adminA), h), http.StatusCreated, "")
		return id
	}
	pA, pB := mk("primary"), mk("secondary")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+pA+"/models", map[string]any{
		"backend_model": "claude-sonnet-5", "model_slug": "x", "protocols": []string{"anthropic"},
	}, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+pA+"/models", map[string]any{
		"backend_model": "m2", "backend_route_ref": "g", "model_slug": "x", "protocols": []string{"anthropic"},
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	cat := c.do(http.MethodGet, "/model-gateway/providers/"+pA+"/models", nil, bearer(w.adminA), h)
	expect(t, cat, http.StatusOK, "")
	if len(items(cat)) != 1 {
		t.Fatalf("expected 1 catalog entry for pA, got %v", cat.body)
	}

	member := func(p string) map[string]any {
		return map[string]any{"provider_id": p, "backend_model": "claude-sonnet-5", "protocol": "anthropic"}
	}
	body := map[string]any{"name": "Claude", "model_slug": "claude-sonnet", "members": []any{member(pA), member(pB)}}
	expect(t, c.do(http.MethodPost, "/model-route-groups", body, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/model-route-groups", body, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")
	bad := map[string]any{"name": "bad", "model_slug": "bad", "members": []any{map[string]any{"provider_id": pA, "backend_model": "nope", "protocol": "anthropic"}}}
	expect(t, c.do(http.MethodPost, "/model-route-groups", bad, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	bad = map[string]any{"name": "bad", "model_slug": "bad", "members": []any{map[string]any{"provider_id": pA, "backend_model": "claude-sonnet-5", "protocol": "responses"}}}
	expect(t, c.do(http.MethodPost, "/model-route-groups", bad, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	r := c.do(http.MethodPost, "/model-route-groups", body, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	gid := r.str("id")
	if r.str("status") != "draft" || r.body["draft_version"].(float64) != 1 || len(r.body["members"].([]any)) != 2 {
		t.Fatalf("create group: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/model-route-groups", body, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")

	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":publish", map[string]any{"expected_version": 7}, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":publish", map[string]any{"expected_version": 1}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodPost, "/model-route-groups/"+gid+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	group, rev := r.body["route_group"].(map[string]any), r.body["revision"].(map[string]any)
	rev1 := rev["id"].(string)
	if group["status"] != "published" || group["published_revision_id"] != rev1 || rev["revision_no"].(float64) != 1 ||
		len(rev["members"].([]any)) != 2 || group["draft_version"].(float64) != 2 {
		t.Fatalf("publish: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")

	r = c.do(http.MethodPatch, "/model-route-groups/"+gid, map[string]any{"expected_version": 2, "members": []any{member(pB)}}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.body["draft_version"].(float64) != 3 || r.str("published_revision_id") != rev1 || len(r.body["members"].([]any)) != 1 {
		t.Fatalf("edit draft: %v", r.body)
	}
	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+gid, map[string]any{"expected_version": 2, "name": "x"}, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	r = c.do(http.MethodGet, "/model-route-groups/"+gid+"/revisions/"+rev1, nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if ms := r.body["members"].([]any); len(ms) != 2 || ms[0].(map[string]any)["provider_id"] != pA || ms[0].(map[string]any)["plugin_key"] != "opengent" {
		t.Fatalf("revision 1 must keep its snapshot: %v", r.body)
	}
	// D-150: updating Base URL on a referenced provider requires atomic key replacement when crossing destinations,
	// while preserving account IDs, labels, limits, and route references (same-origin path tweaks stay frictionless).
	rAcct := c.do(http.MethodPost, "/model-gateway/providers/"+pA+"/accounts", map[string]any{
		"account_label": "primary-key", "auth_kind": "api_key", "api_key": "sk-ant-PRIMARY-KEEP-1234",
	}, bearer(w.adminA), h)
	expect(t, rAcct, http.StatusCreated, "")
	pAAcctID := rAcct.str("id")
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+pA, map[string]any{"upstream_base_url": "https://other.example.com"}, bearer(w.adminA), h),
		http.StatusConflict, "CREDENTIAL_REBIND_REQUIRED")
	rURLUpdate := c.do(http.MethodPatch, "/model-gateway/providers/"+pA, map[string]any{
		"upstream_base_url": "https://other.example.com",
		"account_keys":      []map[string]any{{"account_id": pAAcctID, "api_key": "sk-ant-REBOUND-5678"}},
	}, bearer(w.adminA), h)
	expect(t, rURLUpdate, http.StatusOK, "")
	if rURLUpdate.str("upstream_base_url") != "https://other.example.com" {
		t.Fatalf("updated upstream_base_url = %q, want https://other.example.com", rURLUpdate.str("upstream_base_url"))
	}
	acctsAfterURLUpdate := c.do(http.MethodGet, "/model-gateway/providers/"+pA+"/accounts", nil, bearer(w.adminA), h)
	expect(t, acctsAfterURLUpdate, http.StatusOK, "")
	if len(items(acctsAfterURLUpdate)) != 1 || items(acctsAfterURLUpdate)[0]["id"] != pAAcctID || items(acctsAfterURLUpdate)[0]["credential_last4"] != "5678" {
		t.Fatalf("updating Base URL with account_keys must preserve account ID and rotate key, got %v", acctsAfterURLUpdate.body)
	}
	// Same-origin /v1 tweak keeps rotated key without re-entering credentials.
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+pA, map[string]any{"upstream_base_url": "https://other.example.com/v1"}, bearer(w.adminA), h), http.StatusOK, "")

	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+pB, map[string]any{"status": "disabled"}, bearer(w.adminA), h), http.StatusOK, "")
	r = c.do(http.MethodPost, "/model-route-groups/"+gid+":publish", map[string]any{"expected_version": 3}, bearer(w.adminA), h)
	expect(t, r, http.StatusConflict, "INVALID_STATE")
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+pB, map[string]any{"status": "active"}, bearer(w.adminA), h), http.StatusOK, "")
	r = c.do(http.MethodPost, "/model-route-groups/"+gid+":publish", map[string]any{"expected_version": 3}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	rev2 := r.body["revision"].(map[string]any)["id"].(string)
	if r.body["revision"].(map[string]any)["revision_no"].(float64) != 2 {
		t.Fatalf("second publish: %v", r.body)
	}
	r = c.do(http.MethodGet, "/model-route-groups/"+gid+"/revisions?page_size=1", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if its := items(r); len(its) != 1 || its[0]["id"] != rev2 || r.str("next_page_token") == "" {
		t.Fatalf("revisions page 1: %v", r.body)
	}
	r = c.do(http.MethodGet, "/model-route-groups/"+gid+"/revisions?page_size=1&page_token="+r.str("next_page_token"), nil, bearer(w.adminA), h)
	if its := items(r); len(its) != 1 || its[0]["id"] != rev1 {
		t.Fatalf("revisions page 2: %v", r.body)
	}
	expect(t, c.do(http.MethodDelete, "/model-gateway/providers/"+pA, nil, bearer(w.adminA), h), http.StatusNoContent, "")

	// Magpie-aligned auto-detach: deleting a catalog entry or provider referenced by a published route group
	// detaches the member automatically, republishing when surviving members exist and disabling when empty.
	pDetachA, pDetachB := mk("detach-a"), mk("detach-b")
	catDetachA := c.do(http.MethodGet, "/model-gateway/providers/"+pDetachA+"/models", nil, bearer(w.adminA), h)
	expect(t, catDetachA, http.StatusOK, "")
	detachEntryA := items(catDetachA)[0]["id"].(string)
	rDetach := c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "DetachTest", "model_slug": "detach-test",
		"members": []any{member(pDetachA), member(pDetachB)},
		"publish": true,
	}, bearer(w.adminA), h)
	expect(t, rDetach, http.StatusCreated, "")
	detachGID := rDetach.str("id")
	detachRev1 := rDetach.str("published_revision_id")
	// Delete catalog entry on pDetachA -> detaches pDetachA and republishes with pDetachB.
	expect(t, c.do(http.MethodDelete, "/model-gateway/providers/"+pDetachA+"/models/"+detachEntryA, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	rAfterEntry := c.do(http.MethodGet, "/model-route-groups/"+detachGID, nil, bearer(w.adminA), h)
	expect(t, rAfterEntry, http.StatusOK, "")
	if rAfterEntry.str("status") != "published" || rAfterEntry.str("published_revision_id") == detachRev1 || len(rAfterEntry.body["members"].([]any)) != 1 {
		t.Fatalf("expected auto-republish after deleting catalog entry: %v", rAfterEntry.body)
	}
	// Delete remaining provider pDetachB -> detaches last member and auto-disables the group.
	expect(t, c.do(http.MethodDelete, "/model-gateway/providers/"+pDetachB, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	rAfterProv := c.do(http.MethodGet, "/model-route-groups/"+detachGID, nil, bearer(w.adminA), h)
	expect(t, rAfterProv, http.StatusOK, "")
	if rAfterProv.str("status") != "disabled" || len(rAfterProv.body["members"].([]any)) != 0 {
		t.Fatalf("expected auto-disable after deleting last provider: %v", rAfterProv.body)
	}
	expect(t, c.do(http.MethodDelete, "/model-gateway/providers/"+pDetachA, nil, bearer(w.adminA), h), http.StatusNoContent, "")

	wm := func(p string, weight int) map[string]any { m := member(p); m["weight"] = weight; return m }
	expect(t, c.do(http.MethodPost, "/model-route-groups", map[string]any{"name": "w", "model_slug": "w", "strategy": "bogus"}, bearer(w.adminA), h),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "w", "model_slug": "w", "strategy": "weighted", "members": []any{wm(pB, 101)},
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	pC := mk("tertiary")
	r = c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "w", "model_slug": "w", "strategy": "weighted", "members": []any{wm(pB, 3), wm(pC, 1)},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	wid := r.str("id")
	if r.str("strategy") != "weighted" {
		t.Fatalf("weighted group: %v", r.body)
	}
	r = c.do(http.MethodPost, "/model-route-groups/"+wid+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	wrev := r.body["revision"].(map[string]any)
	if ms := wrev["members"].([]any); wrev["strategy"] != "weighted" || len(ms) != 2 ||
		ms[0].(map[string]any)["weight"] != float64(3) || ms[1].(map[string]any)["weight"] != float64(1) {
		t.Fatalf("weighted revision: %v", wrev)
	}
	r = c.do(http.MethodPatch, "/model-route-groups/"+wid, map[string]any{"strategy": "order"}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("strategy") != "order" {
		t.Fatalf("switch strategy: %v", r.body)
	}
	r = c.do(http.MethodGet, "/model-route-groups/"+wid+"/revisions/"+wrev["id"].(string), nil, bearer(w.adminA), h)
	if r.str("strategy") != "weighted" {
		t.Fatalf("the published revision keeps its strategy: %v", r.body)
	}

	r = c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "swap-clean", "model_slug": "swap-clean", "strategy": "manual",
		"members": []any{member(pB), member(pC)},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	sid := r.str("id")
	sms := r.body["members"].([]any)
	m0ID := sms[0].(map[string]any)["id"].(string)
	m1ID := sms[1].(map[string]any)["id"].(string)
	r = c.do(http.MethodPatch, "/model-route-groups/"+sid, map[string]any{
		"expected_version": 1, "manual_member_ref": m0ID, "publish": true,
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	pubVer := r.body["draft_version"].(float64)
	if r.body["published_draft_version"] != pubVer {
		t.Fatalf("expected published_draft_version=%v after publish, got %v", pubVer, r.body)
	}
	r = c.do(http.MethodPatch, "/model-route-groups/"+sid, map[string]any{
		"expected_version": int(pubVer), "name": "swap-clean-renamed",
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	pubVer = r.body["draft_version"].(float64)
	if r.body["published_draft_version"] != pubVer {
		t.Fatalf("rename-only must keep published_draft_version clean: %v", r.body)
	}
	mSwap0 := member(pB)
	mSwap0["id"] = m1ID
	mSwap1 := member(pC)
	mSwap1["id"] = m0ID
	r = c.do(http.MethodPatch, "/model-route-groups/"+sid, map[string]any{
		"expected_version": int(pubVer), "members": []any{mSwap0, mSwap1},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("manual_member_ref") != m1ID || r.body["published_draft_version"] == r.body["draft_version"] {
		t.Fatalf("swapped member IDs remapping manual_member_ref must mark draft dirty: %v", r.body)
	}

	rb := c.do(http.MethodPost, "/model-route-groups", map[string]any{"name": "b", "model_slug": "b"}, bearer(w.super), tenantHeader(w.slugB))
	expect(t, rb, http.StatusCreated, "")
	for _, p := range []string{"/model-route-groups/" + rb.str("id"), "/model-route-groups/" + rb.str("id") + "/revisions"} {
		expect(t, c.do(http.MethodGet, p, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	}
	expect(t, c.do(http.MethodGet, "/model-route-groups/"+gid+"/revisions/"+rev1, nil, bearer(w.super), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+rb.str("id"), map[string]any{"members": []any{member(pB)}}, bearer(w.super), tenantHeader(w.slugB)),
		http.StatusBadRequest, "INVALID_ARGUMENT")

	err := db.WithScopeTx(context.Background(), store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `UPDATE model_route_revisions SET members_snapshot = '[]' WHERE id = $1`, rev1)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("revisions must be immutable, got %v", err)
	}

	r = c.do(http.MethodPatch, "/model-route-groups/"+gid, map[string]any{"status": "disabled"}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":publish", map[string]any{"expected_version": r.body["draft_version"]}, bearer(w.adminA), h),
		http.StatusConflict, "INVALID_STATE")
	// D-137: 已发布的路由组无需先停用即可直接删除。
	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+gid, map[string]any{"status": "published"}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodDelete, "/model-route-groups/"+gid, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	for _, a := range []string{"createModelRouteGroup", "updateModelRouteGroup", "publishModelRouteGroup", "deleteModelRouteGroup"} {
		if auditCount(t, a, gid, "success") == 0 {
			t.Fatalf("%s must be audited", a)
		}
	}
}

func TestModelGatewayRLS(t *testing.T) {
	c, _ := newGatewayClient(t)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{"plugin_key": "opengent", "name": "p", "upstream_provider": "openai"}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	pid := r.str("id")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+pid+"/accounts", map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": "sk-rls-0000"}, bearer(w.adminA), h), http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+pid+"/models", map[string]any{"backend_model": "gpt", "model_slug": "gpt", "protocols": []string{"responses"}}, bearer(w.adminA), h), http.StatusCreated, "")
	r = c.do(http.MethodPost, "/model-route-groups", map[string]any{"name": "g", "model_slug": "gpt", "members": []any{
		map[string]any{"provider_id": pid, "backend_model": "gpt", "protocol": "responses"},
	}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+r.str("id")+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h), http.StatusOK, "")

	ctx := context.Background()
	count := func(scope store.Scope, table string) int {
		var n int
		if err := db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM `+pgx.Identifier{table}.Sanitize()+` WHERE tenant_id = $1`, w.tenantA).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, table := range []string{"model_gateway_providers", "model_gateway_accounts", "model_catalog_entries", "model_route_groups", "model_route_members", "model_route_revisions"} {
		if count(store.Scope{TenantID: w.tenantA}, table) == 0 {
			t.Fatalf("%s: tenant A must see its rows", table)
		}
		if n := count(store.Scope{TenantID: w.tenantB}, table); n != 0 {
			t.Fatalf("%s: tenant B reads %d rows of tenant A", table, n)
		}
		if n := count(store.Scope{}, table); n != 0 {
			t.Fatalf("%s: no scope reads %d rows", table, n)
		}
		err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantB}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `DELETE FROM `+pgx.Identifier{table}.Sanitize()+` WHERE tenant_id = $1`, w.tenantA)
			if err == nil && tag.RowsAffected() != 0 {
				return fmt.Errorf("deleted %d rows of another tenant", tag.RowsAffected())
			}
			return err
		})
		if err != nil {
			t.Fatalf("%s: cross-tenant delete: %v", table, err)
		}
	}
	err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantB}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO model_gateway_providers (id, tenant_id, plugin_key, provider_kind, name, upstream_provider)
			VALUES ($1, $2, 'opengent', 'native', 'evil', 'openai')`, ids.New(ids.ModelGatewayProvider), w.tenantA)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("cross-tenant insert must be rejected by RLS, got %v", err)
	}
}

func gatewayAccountSecret(t *testing.T, tenantID, accountID string) string {
	t.Helper()
	var id string
	if err := db.WithScopeTx(context.Background(), store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT s.id FROM model_gateway_accounts a JOIN secrets s ON s.id = a.secret_id
			WHERE a.tenant_id = $1 AND a.id = $2 AND s.purpose = 'upstream_credential'`, tenantID, accountID).Scan(&id)
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func gatewaySecretCount(t *testing.T, tenantID, secretID string) int {
	t.Helper()
	var n int
	if err := db.WithScopeTx(context.Background(), store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM secrets WHERE tenant_id = $1 AND id = $2`, tenantID, secretID).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}
