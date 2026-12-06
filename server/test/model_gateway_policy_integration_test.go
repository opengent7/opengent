//go:build integration

package test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestModelGatewayPhase4LiteLLMPluginAndPolicies(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = gatewayMasterKey
		cfg.ModelGateway.Enabled = true
		cfg.ModelGateway.PublicURL = "https://llm.opengent.test"
	})
	w := setupWorld(t, c)
	ctx := context.Background()

	// Create a tenant_admin in tenant B for cross-tenant isolation checks.
	const pw = "authz-password-1"
	adminBEmail := "adminb-p4-" + w.slugA + "@example.com"
	adminBID := createUser(t, adminBEmail, pw)
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{
			TenantID: w.tenantB, UserID: adminBID, Role: "tenant_admin",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	loginB := c.login(adminBEmail, pw)
	expect(t, loginB, http.StatusOK, "")
	adminB := loginB.str("access_token")

	hA := tenantHeader(w.slugA)
	hB := tenantHeader(w.slugB)

	// 1. LiteLLM plugin is present in platform and tenant catalogs, default disabled for tenants.
	platRes := c.do(http.MethodGet, "/platform/model-gateway/plugins", nil, bearer(w.super))
	expect(t, platRes, http.StatusOK, "")
	var foundPlatformLiteLLM bool
	for _, item := range items(platRes) {
		if item["plugin_key"] == domain.GatewayPluginLiteLLM {
			foundPlatformLiteLLM = true
			if item["id"] != domain.GatewayPluginIDs[domain.GatewayPluginLiteLLM] {
				t.Fatalf("unexpected litellm plugin id: %v", item["id"])
			}
			if item["tenant_default_status"] != "disabled" {
				t.Fatalf("expected litellm default disabled, got %v", item["tenant_default_status"])
			}
		}
	}
	if !foundPlatformLiteLLM {
		t.Fatal("litellm plugin missing from platform catalog")
	}

	// Creating a litellm provider before enabling the plugin fails closed with 409 MODEL_GATEWAY_PLUGIN_DISABLED.
	createLiteLLM := map[string]any{
		"plugin_key":         "litellm",
		"name":               "LiteLLM Corp",
		"inference_base_url": "https://litellm.example.com/v1",
		"inference_api_key":  "sk-litellm-test-1234",
	}
	expect(t, c.do(http.MethodPost, "/model-gateway/providers", createLiteLLM, bearer(w.adminA), hA), http.StatusConflict, "MODEL_GATEWAY_PLUGIN_DISABLED")

	// Enable litellm for tenant A, then creating the provider succeeds.
	litellmID := domain.GatewayPluginIDs[domain.GatewayPluginLiteLLM]
	expect(t, c.do(http.MethodPost, "/model-gateway/plugins/"+litellmID+":enable", nil, bearer(w.adminA), hA), http.StatusOK, "")
	provRes := c.do(http.MethodPost, "/model-gateway/providers", createLiteLLM, bearer(w.adminA), hA)
	expect(t, provRes, http.StatusCreated, "")
	provA, _ := provRes.body["id"].(string)
	if !ids.Valid(ids.ModelGatewayProvider, provA) {
		t.Fatalf("unexpected provider id: %q", provA)
	}

	// 2. Strict JSON binding rejects typos, explicit nulls, missing time_window_utc end_hour, and empty enum strings.
	rawPost := func(method, path, rawJSON, tok string, h opt) int {
		req := httptest.NewRequestWithContext(ctx, method, "/api/v1"+path, bytes.NewBufferString(rawJSON))
		req.Header.Set("Content-Type", "application/json")
		bearer(tok)(req)
		h(req)
		rec := httptest.NewRecorder()
		c.h.ServeHTTP(rec, req)
		return rec.Code
	}
	for _, tc := range []struct {
		name string
		body string
	}{
		{"unknown condition typo", `{"name":"Typo","conditions":{"model_slug":["claude-*"]},"actions":{"deny":true}}`},
		{"unknown action typo", `{"name":"Typo2","actions":{"cap_max_tokens":100,"require_pii":true}}`},
		{"missing time_window_utc end_hour", `{"name":"Window","conditions":{"time_window_utc":{"start_hour":22}},"actions":{"deny":true}}`},
		{"explicit null conditions", `{"name":"NullCond","conditions":null,"actions":{"deny":true}}`},
		{"explicit empty mode", `{"name":"EmptyMode","mode":"","actions":{"deny":true}}`},
		{"explicit empty effort", `{"name":"EmptyEff","actions":{"cap_max_tokens":512,"set_reasoning_effort":""}}`},
	} {
		if code := rawPost(http.MethodPost, "/model-gateway/policies", tc.body, w.adminA, hA); code != http.StatusBadRequest {
			t.Fatalf("strict POST %s: status=%d want 400", tc.name, code)
		}
	}

	// 3. Policy CRUD, priority ordering, pagination, cross-tenant 404, reference validation, auditor RBAC, dry-run evaluate.
	pol1Res := c.do(http.MethodPost, "/model-gateway/policies", map[string]any{
		"name":        "Prefer LiteLLM for Claude",
		"description": "Route claude models to LiteLLM first and cap tokens",
		"enabled":     true,
		"priority":    20,
		"mode":        "enforce",
		"conditions": map[string]any{
			"caller_kinds": []string{"instance"},
			"project_ids":  []string{w.p1},
			"model_slugs":  []string{"claude-*"},
			"protocols":    []string{"anthropic"},
		},
		"actions": map[string]any{
			"cap_max_tokens":      4096,
			"prefer_provider_ids": []string{provA},
		},
	}, bearer(w.adminA), hA)
	expect(t, pol1Res, http.StatusCreated, "")
	pol1ID, _ := pol1Res.body["id"].(string)
	if !ids.Valid(ids.ModelGatewayPolicy, pol1ID) {
		t.Fatalf("unexpected policy id: %q", pol1ID)
	}

	// Strict PATCH rejects explicit null and empty mode.
	for _, badPatch := range []string{`null`, `{"conditions":null}`, `{"mode":""}`, `{"conditions":{"model_slug":["x"]}}`} {
		if code := rawPost(http.MethodPatch, "/model-gateway/policies/"+pol1ID, badPatch, w.adminA, hA); code != http.StatusBadRequest {
			t.Fatalf("strict PATCH %s: status=%d want 400", badPatch, code)
		}
	}

	// Duplicate name in same tenant -> 409 CONFLICT.
	expect(t, c.do(http.MethodPost, "/model-gateway/policies", map[string]any{
		"name":    "Prefer LiteLLM for Claude",
		"actions": map[string]any{"deny": true},
	}, bearer(w.adminA), hA), http.StatusConflict, "CONFLICT")

	// Cross-tenant project reference rejected with 400 INVALID_ARGUMENT.
	expect(t, c.do(http.MethodPost, "/model-gateway/policies", map[string]any{
		"name":       "Cross Tenant Project Ref",
		"conditions": map[string]any{"project_ids": []string{w.pB}},
		"actions":    map[string]any{"deny": true},
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")

	// Higher-priority content-inspection policy (priority 10).
	pol2Res := c.do(http.MethodPost, "/model-gateway/policies", map[string]any{
		"name":     "Deny Tool Calls When Content Routing Enabled",
		"enabled":  true,
		"priority": 10,
		"mode":     "enforce",
		"conditions": map[string]any{
			"has_tools": true,
		},
		"actions": map[string]any{
			"deny": true,
		},
	}, bearer(w.adminA), hA)
	expect(t, pol2Res, http.StatusCreated, "")
	pol2ID, _ := pol2Res.body["id"].(string)

	// List with page_size=1 returns policies in priority ASC order (pol2 then pol1).
	page1 := c.do(http.MethodGet, "/model-gateway/policies?page_size=1", nil, bearer(w.auditorA), hA)
	expect(t, page1, http.StatusOK, "")
	p1Items := items(page1)
	if len(p1Items) != 1 || p1Items[0]["id"] != pol2ID {
		t.Fatalf("expected pol2 first by priority, got %+v", p1Items)
	}
	tok, _ := page1.body["next_page_token"].(string)
	if tok == "" {
		t.Fatal("expected next_page_token")
	}
	page2 := c.do(http.MethodGet, "/model-gateway/policies?page_size=1&page_token="+tok, nil, bearer(w.auditorA), hA)
	expect(t, page2, http.StatusOK, "")
	p2Items := items(page2)
	if len(p2Items) != 1 || p2Items[0]["id"] != pol1ID {
		t.Fatalf("expected pol1 second by priority, got %+v", p2Items)
	}

	// Auditor can read & evaluate, but cannot create/update/delete (403).
	expect(t, c.do(http.MethodGet, "/model-gateway/policies/"+pol1ID, nil, bearer(w.auditorA), hA), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/model-gateway/policies", map[string]any{
		"name": "Auditor Write", "actions": map[string]any{"deny": true},
	}, bearer(w.auditorA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/model-gateway/policies/"+pol1ID, map[string]any{"enabled": false}, bearer(w.auditorA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodDelete, "/model-gateway/policies/"+pol1ID, nil, bearer(w.auditorA), hA), http.StatusForbidden, "PERMISSION_DENIED")

	// Cross-tenant GET/PATCH/DELETE returns 404.
	expect(t, c.do(http.MethodGet, "/model-gateway/policies/"+pol1ID, nil, bearer(adminB), hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPatch, "/model-gateway/policies/"+pol1ID, map[string]any{"enabled": false}, bearer(adminB), hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodDelete, "/model-gateway/policies/"+pol1ID, nil, bearer(adminB), hB), http.StatusNotFound, "NOT_FOUND")

	// Strict :evaluate rejects unknown typo field without polluting audit logs.
	if code := rawPost(http.MethodPost, "/model-gateway/policies:evaluate", `{"model":"claude-sonnet-4-5"}`, w.auditorA, hA); code != http.StatusBadRequest {
		t.Fatalf("strict :evaluate unknown field status=%d want 400", code)
	}

	// Dry-Run Simulator before enabling content routing: content policy is skipped, pol1 matches.
	evalInput := map[string]any{
		"caller_kind":   "instance",
		"project_id":    w.p1,
		"model_slug":    "claude-sonnet-4-5",
		"protocol":      "anthropic",
		"stream":        true,
		"request_bytes": 2048,
		"has_tools":     true,
		"message_chars": 500,
	}
	eval1 := c.do(http.MethodPost, "/model-gateway/policies:evaluate", evalInput, bearer(w.auditorA), hA)
	expect(t, eval1, http.StatusOK, "")
	if eval1.body["content_inspection_enabled"] != false || eval1.body["denied"] != false {
		t.Fatalf("unexpected eval1 result: %+v", eval1.body)
	}
	if int(eval1.body["skipped_content_policies"].(float64)) != 1 {
		t.Fatalf("expected 1 skipped content policy, got %+v", eval1.body)
	}
	if int(eval1.body["cap_max_tokens"].(float64)) != 4096 {
		t.Fatalf("expected cap_max_tokens=4096, got %+v", eval1.body)
	}

	// Enable tenant model_gateway_content_routing -> now pol2 (priority 10) denies in dry-run!
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level":             "standard",
		"allow_member_capabilities":     true,
		"model_gateway_content_routing": true,
	}, bearer(w.adminA)), http.StatusOK, "")
	eval2 := c.do(http.MethodPost, "/model-gateway/policies:evaluate", evalInput, bearer(w.adminA), hA)
	expect(t, eval2, http.StatusOK, "")
	if eval2.body["content_inspection_enabled"] != true || eval2.body["denied"] != true || eval2.body["denied_by_policy_id"] != pol2ID {
		t.Fatalf("expected deny by pol2 once content routing enabled, got %+v", eval2.body)
	}

	// Update pol2 to audit_only -> no longer denies!
	expect(t, c.do(http.MethodPatch, "/model-gateway/policies/"+pol2ID, map[string]any{
		"mode": "audit_only",
	}, bearer(w.adminA), hA), http.StatusOK, "")
	eval3 := c.do(http.MethodPost, "/model-gateway/policies:evaluate", evalInput, bearer(w.adminA), hA)
	expect(t, eval3, http.StatusOK, "")
	if eval3.body["denied"] != false {
		t.Fatalf("audit_only pol2 must not deny, got %+v", eval3.body)
	}

	// Deleting a referenced provider must not trap toggling enabled=false on pol1 (partial PATCH skips untouched actions).
	expect(t, c.do(http.MethodDelete, "/model-gateway/providers/"+provA, nil, bearer(w.adminA), hA), http.StatusNoContent, "")
	expect(t, c.do(http.MethodPatch, "/model-gateway/policies/"+pol1ID, map[string]any{
		"enabled": false,
	}, bearer(w.adminA), hA), http.StatusOK, "")

	// Delete pol2 -> 204, subsequent GET -> 404.
	expect(t, c.do(http.MethodDelete, "/model-gateway/policies/"+pol2ID, nil, bearer(w.adminA), hA), http.StatusNoContent, "")
	expect(t, c.do(http.MethodGet, "/model-gateway/policies/"+pol2ID, nil, bearer(w.adminA), hA), http.StatusNotFound, "NOT_FOUND")

	// Confirm read-only :evaluate wrote zero audit_logs entries (selfAudited).
	var evalAuditCount int
	if err := db.DB().QueryRowContext(ctx, `SELECT count(*) FROM audit_logs WHERE action = 'evaluateModelGatewayPolicies'`).Scan(&evalAuditCount); err != nil {
		t.Fatal(err)
	}
	if evalAuditCount != 0 {
		t.Fatalf("evaluateModelGatewayPolicies should not write audit_logs, found %d", evalAuditCount)
	}
}
