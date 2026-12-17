//go:build integration

package test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestModelGatewayCascadeAndFullEditability(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = gatewayMasterKey
		cfg.ModelGateway.Enabled, cfg.ModelGateway.PublicURL = true, vkPublicURL
	})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)

	// Enable external connector plugins cliproxyapi & litellm for tenant A.
	pl := c.do(http.MethodGet, "/model-gateway/plugins", nil, bearer(w.adminA), h)
	expect(t, pl, http.StatusOK, "")
	for _, raw := range pl.body["items"].([]any) {
		it := raw.(map[string]any)
		pk := it["plugin_key"].(string)
		if pk == "cliproxyapi" || pk == "litellm" {
			expect(t, c.do(http.MethodPost, "/model-gateway/plugins/"+it["id"].(string)+":enable", nil, bearer(w.adminA), h), http.StatusOK, "")
		}
	}

	// 1. Native provider with chat + responses + anthropic URLs and an active account.
	r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key":         "opengent",
		"name":               "cascade-native",
		"upstream_provider":  "openai_compatible",
		"base_api":           "responses",
		"chat_base_url":      "https://native.example.com/v1",
		"responses_base_url": "https://native.example.com/v1",
		"anthropic_base_url": "https://native.example.com",
		"accounts": []map[string]any{
			{"account_label": "k1", "auth_kind": "api_key", "api_key": "sk-cascade-1111"},
		},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	pNative := r.str("id")

	// 2. External connector starting as cliproxyapi.
	r = c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key":         "cliproxyapi",
		"name":               "cascade-ext",
		"inference_base_url": "https://ext.example.com",
		"inference_api_key":  "ext-key-2222",
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	pExt := r.str("id")

	// Add catalog entries on both providers.
	r = c.do(http.MethodPost, "/model-gateway/providers/"+pNative+"/models", map[string]any{
		"backend_model": "gpt-old",
		"model_slug":    "gpt-old",
		"protocols":     []string{"responses", "chat"},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	mNativeID := r.str("id")

	r = c.do(http.MethodPost, "/model-gateway/providers/"+pNative+"/models", map[string]any{
		"backend_model": "decider-old",
		"model_slug":    "decider-old",
		"protocols":     []string{"chat"},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	mDeciderID := r.str("id")

	r = c.do(http.MethodPost, "/model-gateway/providers/"+pExt+"/models", map[string]any{
		"backend_model":     "ext-old",
		"backend_route_ref": "grp-a",
		"model_slug":        "ext-old",
		"protocols":         []string{"chat"},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	mExtID := r.str("id")

	// Create and publish route group G1 using both pNative (responses) and pExt (chat), plus decision_model.
	r = c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name":       "Cascade G1",
		"model_slug": "slug-v1",
		"strategy":   "order",
		"members": []map[string]any{
			{"provider_id": pNative, "backend_model": "gpt-old", "protocol": "responses"},
			{"provider_id": pExt, "backend_model": "ext-old", "backend_route_ref": "grp-a", "protocol": "chat"},
		},
		"content_routing": map[string]any{
			"decision_model": map[string]any{
				"provider_id":   pNative,
				"backend_model": "decider-old",
				"protocol":      "chat",
			},
		},
		"publish": true,
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	g1 := r.str("id")
	revBefore := r.str("published_revision_id")
	if r.str("status") != "published" || revBefore == "" {
		t.Fatalf("expected published G1, got %v", r.body)
	}

	// Scenario A: Edit catalog backend_model & protocols (remove "responses", leaving "chat") -> auto-updates & republishes G1!
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+pNative+"/models/"+mNativeID, map[string]any{
		"backend_model": "gpt-new",
		"protocols":     []string{"chat"},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("backend_model") != "gpt-new" {
		t.Fatalf("expected backend_model=gpt-new, got %v", r.body)
	}

	g1Get := c.do(http.MethodGet, "/model-route-groups/"+g1, nil, bearer(w.adminA), h)
	expect(t, g1Get, http.StatusOK, "")
	if g1Get.str("published_revision_id") == revBefore {
		t.Fatalf("catalog edit must auto-republish G1: rev stayed %s", revBefore)
	}
	revAfterCatalog := g1Get.str("published_revision_id")
	mems := g1Get.body["members"].([]any)
	m0 := mems[0].(map[string]any)
	if m0["backend_model"] != "gpt-new" || m0["protocol"] != "chat" {
		t.Fatalf("expected member 0 remapped to gpt-new/chat, got %v", m0)
	}

	// Edit decider catalog backend_model -> auto-updates content_routing.decision_model on G1.
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+pNative+"/models/"+mDeciderID, map[string]any{
		"backend_model": "decider-new",
	}, bearer(w.adminA), h), http.StatusOK, "")
	g1Get = c.do(http.MethodGet, "/model-route-groups/"+g1, nil, bearer(w.adminA), h)
	expect(t, g1Get, http.StatusOK, "")
	cr := g1Get.body["content_routing"].(map[string]any)
	dm := cr["decision_model"].(map[string]any)
	if dm["backend_model"] != "decider-new" {
		t.Fatalf("expected decision_model updated to decider-new, got %v", dm)
	}

	// Edit external catalog backend_model + backend_route_ref -> auto-updates G1 member 1.
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+pExt+"/models/"+mExtID, map[string]any{
		"backend_model":     "ext-new",
		"backend_route_ref": "grp-b",
	}, bearer(w.adminA), h), http.StatusOK, "")
	g1Get = c.do(http.MethodGet, "/model-route-groups/"+g1, nil, bearer(w.adminA), h)
	expect(t, g1Get, http.StatusOK, "")
	m1 := g1Get.body["members"].([]any)[1].(map[string]any)
	if m1["backend_model"] != "ext-new" || m1["backend_route_ref"] != "grp-b" {
		t.Fatalf("expected member 1 updated to ext-new/grp-b, got %v", m1)
	}
	revBeforePluginSwitch := g1Get.str("published_revision_id")

	// Scenario B: Switch external connector plugin_key cliproxyapi -> litellm -> D-150 requires re-keying inference_api_key;
	// once re-keyed, auto-republishes G1 with plugin_key="litellm" in revision snapshot!
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+pExt, map[string]any{
		"plugin_key": "litellm",
	}, bearer(w.adminA), h), http.StatusConflict, "CREDENTIAL_REBIND_REQUIRED")
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+pExt, map[string]any{
		"plugin_key":        "litellm",
		"inference_api_key": "ext-litellm-key-3333",
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("plugin_key") != "litellm" {
		t.Fatalf("expected plugin_key=litellm, got %v", r.body)
	}
	g1Get = c.do(http.MethodGet, "/model-route-groups/"+g1, nil, bearer(w.adminA), h)
	expect(t, g1Get, http.StatusOK, "")
	revAfterPluginSwitch := g1Get.str("published_revision_id")
	if revAfterPluginSwitch == revBeforePluginSwitch || revAfterPluginSwitch == revAfterCatalog {
		t.Fatalf("plugin_key switch must auto-republish G1: got %s", revAfterPluginSwitch)
	}
	revDetail := c.do(http.MethodGet, "/model-route-groups/"+g1+"/revisions/"+revAfterPluginSwitch, nil, bearer(w.adminA), h)
	expect(t, revDetail, http.StatusOK, "")
	revM1 := revDetail.body["members"].([]any)[1].(map[string]any)
	if revM1["plugin_key"] != "litellm" {
		t.Fatalf("expected published snapshot member 1 plugin_key=litellm, got %v", revM1)
	}

	// Scenario C: Switch native provider upstream_provider and clear chat_base_url (after allowing anthropic on catalog) -> auto-remaps member 0 to anthropic!
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+pNative+"/models/"+mNativeID, map[string]any{
		"protocols": []string{"chat", "anthropic"},
	}, bearer(w.adminA), h), http.StatusOK, "")
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+pNative, map[string]any{
		"upstream_provider":  "anthropic",
		"chat_base_url":      "",
		"responses_base_url": "",
		"base_api":           "anthropic",
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("upstream_provider") != "anthropic" {
		t.Fatalf("expected upstream_provider=anthropic, got %v", r.body)
	}
	g1Get = c.do(http.MethodGet, "/model-route-groups/"+g1, nil, bearer(w.adminA), h)
	expect(t, g1Get, http.StatusOK, "")
	m0 = g1Get.body["members"].([]any)[0].(map[string]any)
	if m0["protocol"] != "anthropic" {
		t.Fatalf("expected member 0 protocol remapped to anthropic after clearing chat_base_url, got %v", m0)
	}

	// Scenario D: Disable both catalog entries -> G1 automatically transitions to disabled (preserving draft members).
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+pNative+"/models/"+mNativeID, map[string]any{"enabled": false}, bearer(w.adminA), h), http.StatusOK, "")
	g1Get = c.do(http.MethodGet, "/model-route-groups/"+g1, nil, bearer(w.adminA), h)
	expect(t, g1Get, http.StatusOK, "")
	if g1Get.str("status") != "published" {
		t.Fatalf("G1 should remain published while member 1 is still active, got %v", g1Get.body["status"])
	}
	if g1Get.body["members"].([]any)[0].(map[string]any)["enabled"] != false {
		t.Fatalf("member 0 should be disabled in draft: %v", g1Get.body["members"])
	}
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+pExt+"/models/"+mExtID, map[string]any{"enabled": false}, bearer(w.adminA), h), http.StatusOK, "")
	g1Get = c.do(http.MethodGet, "/model-route-groups/"+g1, nil, bearer(w.adminA), h)
	expect(t, g1Get, http.StatusOK, "")
	if g1Get.str("status") != "disabled" {
		t.Fatalf("G1 should auto-disable when last enabled member's catalog is disabled, got %v", g1Get.body["status"])
	}

	// Re-enable catalog entries and re-enable/publish G1 for policy & virtual key tests, plus create G2.
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+pNative+"/models/"+mNativeID, map[string]any{"enabled": true}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+pExt+"/models/"+mExtID, map[string]any{"enabled": true}, bearer(w.adminA), h), http.StatusOK, "")
	g1Get = c.do(http.MethodGet, "/model-route-groups/"+g1, nil, bearer(w.adminA), h)
	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+g1, map[string]any{
		"status": "draft",
		"members": []map[string]any{
			{"provider_id": pNative, "backend_model": "gpt-new", "protocol": "anthropic", "enabled": true},
			{"provider_id": pExt, "backend_model": "ext-new", "backend_route_ref": "grp-b", "protocol": "chat", "enabled": true},
		},
		"expected_version": g1Get.body["draft_version"],
		"publish":          true,
	}, bearer(w.adminA), h), http.StatusOK, "")

	r = c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name":       "Cascade G2",
		"model_slug": "slug-g2",
		"strategy":   "order",
		"members": []map[string]any{
			{"provider_id": pNative, "backend_model": "gpt-new", "protocol": "anthropic"},
		},
		"publish": true,
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	g2 := r.str("id")

	// Enable virtual keys for tenant A and create two virtual keys + three policies.
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level":                      "standard",
		"allow_member_capabilities":              true,
		"allow_model_virtual_keys":               true,
		"model_gateway_auto_groups":              true,
		"model_gateway_auto_group_min_providers": 1,
	}, bearer(w.adminA)), http.StatusOK, "")

	vkMultiRes := c.do(http.MethodPost, "/me/model-keys", map[string]any{
		"project_id":      w.p1,
		"name":            "vk-multi",
		"route_group_ids": []string{g1, g2},
		"model_patterns":  []string{"slug-v1", "slug-v1-*"},
	}, bearer(w.memberA), h)
	expect(t, vkMultiRes, http.StatusCreated, "")
	vkMulti := vkMultiRes.str("id")

	vkSingleRes := c.do(http.MethodPost, "/me/model-keys", map[string]any{
		"project_id":      w.p1,
		"name":            "vk-single",
		"route_group_ids": []string{g1},
		"model_patterns":  []string{"slug-v1"},
	}, bearer(w.memberA), h)
	expect(t, vkSingleRes, http.StatusCreated, "")
	vkSingle := vkSingleRes.str("id")

	polSingleGroupRes := c.do(http.MethodPost, "/model-gateway/policies", map[string]any{
		"name":       "pol-single-group",
		"enabled":    true,
		"priority":   10,
		"mode":       "enforce",
		"conditions": map[string]any{"route_group_ids": []string{g1}, "model_slugs": []string{"slug-v1", "slug-v1-*"}},
		"actions":    map[string]any{"cap_max_tokens": 1000},
	}, bearer(w.adminA), h)
	expect(t, polSingleGroupRes, http.StatusCreated, "")
	polSingleGroup := polSingleGroupRes.str("id")

	polMultiGroupRes := c.do(http.MethodPost, "/model-gateway/policies", map[string]any{
		"name":       "pol-multi-group",
		"enabled":    true,
		"priority":   20,
		"mode":       "enforce",
		"conditions": map[string]any{"route_group_ids": []string{g1, g2}},
		"actions":    map[string]any{"prefer_provider_ids": []string{pExt}},
	}, bearer(w.adminA), h)
	expect(t, polMultiGroupRes, http.StatusCreated, "")
	polMultiGroup := polMultiGroupRes.str("id")

	// Scenario E: Rename G1 model_slug slug-v1 -> slug-v2 -> exact matches updated in policies and virtual keys (prefix wildcard untouched)!
	g1Get = c.do(http.MethodGet, "/model-route-groups/"+g1, nil, bearer(w.adminA), h)
	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+g1, map[string]any{
		"model_slug":       "slug-v2",
		"expected_version": g1Get.body["draft_version"],
	}, bearer(w.adminA), h), http.StatusOK, "")

	pol1Get := c.do(http.MethodGet, "/model-gateway/policies/"+polSingleGroup, nil, bearer(w.adminA), h)
	expect(t, pol1Get, http.StatusOK, "")
	gotSlugs := toStringSlice(pol1Get.body["conditions"].(map[string]any)["model_slugs"])
	if !slices.Equal(gotSlugs, []string{"slug-v2", "slug-v1-*"}) {
		t.Fatalf("policy model_slugs expected [slug-v2 slug-v1-*], got %v", gotSlugs)
	}
	vks := c.do(http.MethodGet, "/me/model-keys", nil, bearer(w.memberA), h)
	expect(t, vks, http.StatusOK, "")
	vkByID := map[string]map[string]any{}
	for _, raw := range vks.body["items"].([]any) {
		m := raw.(map[string]any)
		vkByID[m["id"].(string)] = m
	}
	if got := toStringSlice(vkByID[vkMulti]["model_patterns"]); !slices.Equal(got, []string{"slug-v2", "slug-v1-*"}) {
		t.Fatalf("vkMulti model_patterns expected [slug-v2 slug-v1-*], got %v", got)
	}
	if got := toStringSlice(vkByID[vkSingle]["model_patterns"]); !slices.Equal(got, []string{"slug-v2"}) {
		t.Fatalf("vkSingle model_patterns expected [slug-v2], got %v", got)
	}

	// Scenario F: Delete published route group G1 directly (204) -> polSingleGroup auto-disabled (fail-closed!),
	// polMultiGroup pruned to [g2] & stays enabled, vkMulti pruned to [g2], vkSingle keeps [g1] (fail-closed, never widened to [])!
	expect(t, c.do(http.MethodDelete, "/model-route-groups/"+g1, nil, bearer(w.adminA), h), http.StatusNoContent, "")

	pol1Get = c.do(http.MethodGet, "/model-gateway/policies/"+polSingleGroup, nil, bearer(w.adminA), h)
	expect(t, pol1Get, http.StatusOK, "")
	if pol1Get.body["enabled"] != false {
		t.Fatalf("polSingleGroup must auto-disable when its only route group is deleted, got %v", pol1Get.body)
	}
	if got := toStringSlice(pol1Get.body["conditions"].(map[string]any)["route_group_ids"]); len(got) != 0 {
		t.Fatalf("polSingleGroup route_group_ids expected empty, got %v", got)
	}

	pol2Get := c.do(http.MethodGet, "/model-gateway/policies/"+polMultiGroup, nil, bearer(w.adminA), h)
	expect(t, pol2Get, http.StatusOK, "")
	if pol2Get.body["enabled"] != true {
		t.Fatalf("polMultiGroup must stay enabled with remaining g2, got %v", pol2Get.body)
	}
	if got := toStringSlice(pol2Get.body["conditions"].(map[string]any)["route_group_ids"]); !slices.Equal(got, []string{g2}) {
		t.Fatalf("polMultiGroup route_group_ids expected [%s], got %v", g2, got)
	}

	vks = c.do(http.MethodGet, "/me/model-keys", nil, bearer(w.memberA), h)
	expect(t, vks, http.StatusOK, "")
	vkByID = map[string]map[string]any{}
	for _, raw := range vks.body["items"].([]any) {
		m := raw.(map[string]any)
		vkByID[m["id"].(string)] = m
	}
	if got := toStringSlice(vkByID[vkMulti]["route_group_ids"]); !slices.Equal(got, []string{g2}) {
		t.Fatalf("vkMulti route_group_ids expected [%s], got %v", g2, got)
	}
	if got := toStringSlice(vkByID[vkSingle]["route_group_ids"]); !slices.Equal(got, []string{g1}) {
		t.Fatalf("vkSingle must stay fail-closed with [%s] (never widened to []), got %v", g1, got)
	}

	// Scenario G: Delete provider pExt -> polMultiGroup has prefer_provider_ids=[pExt] as its only action -> pruned & auto-disabled!
	expect(t, c.do(http.MethodDelete, "/model-gateway/providers/"+pExt, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	pol2Get = c.do(http.MethodGet, "/model-gateway/policies/"+polMultiGroup, nil, bearer(w.adminA), h)
	expect(t, pol2Get, http.StatusOK, "")
	if pol2Get.body["enabled"] != false {
		t.Fatalf("polMultiGroup must auto-disable when its only action (prefer_provider_ids) becomes empty, got %v", pol2Get.body)
	}
	if got := toStringSlice(pol2Get.body["actions"].(map[string]any)["prefer_provider_ids"]); len(got) != 0 {
		t.Fatalf("polMultiGroup prefer_provider_ids expected empty, got %v", got)
	}

	// Scenario H: Account disable / delete / create automatically reconciles Auto-Groups!
	r = c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key":        "opengent",
		"name":              "auto-acc-provider",
		"upstream_provider": "openai_compatible",
		"base_api":          "chat",
		"chat_base_url":     "https://auto.example.com/v1",
		"models":            []map[string]any{{"backend_model": "auto-model-x", "model_slug": "auto-model-x", "protocols": []string{"chat"}}},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	pAuto := r.str("id")

	// Without accounts, auto-group for auto-model-x does not exist yet.
	if findRouteGroupBySlug(t, c, w.adminA, h, "auto-model-x") != nil {
		t.Fatal("auto-group should not exist before an active account is added")
	}
	// Adding an account triggers Auto-Groups reconciliation automatically!
	accRes := c.do(http.MethodPost, "/model-gateway/providers/"+pAuto+"/accounts", map[string]any{
		"account_label": "auto-k1",
		"auth_kind":     "api_key",
		"api_key":       "sk-auto-3333",
	}, bearer(w.adminA), h)
	expect(t, accRes, http.StatusCreated, "")
	accID := accRes.str("id")

	autoGrp := findRouteGroupBySlug(t, c, w.adminA, h, "auto-model-x")
	if autoGrp == nil || autoGrp["status"] != "published" {
		t.Fatalf("adding an account must auto-create & publish auto-group, got %v", autoGrp)
	}
	// Disabling the sole account auto-disables the auto-group!
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+pAuto+"/accounts/"+accID, map[string]any{
		"status": "disabled",
	}, bearer(w.adminA), h), http.StatusOK, "")
	autoGrp = findRouteGroupBySlug(t, c, w.adminA, h, "auto-model-x")
	if autoGrp == nil || autoGrp["status"] != "disabled" {
		t.Fatalf("disabling last account must auto-disable auto-group, got %v", autoGrp)
	}
	// Re-enabling then deleting the sole account auto-disables it again!
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+pAuto+"/accounts/"+accID, map[string]any{
		"status": "active",
	}, bearer(w.adminA), h), http.StatusOK, "")
	autoGrp = findRouteGroupBySlug(t, c, w.adminA, h, "auto-model-x")
	if autoGrp == nil || autoGrp["status"] != "published" {
		t.Fatalf("re-enabling account must auto-republish auto-group, got %v", autoGrp)
	}
	expect(t, c.do(http.MethodDelete, "/model-gateway/providers/"+pAuto+"/accounts/"+accID, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	autoGrp = findRouteGroupBySlug(t, c, w.adminA, h, "auto-model-x")
	if autoGrp == nil || autoGrp["status"] != "disabled" {
		t.Fatalf("deleting last account must auto-disable auto-group, got %v", autoGrp)
	}

	// Scenario I: Uninstalling a Magpie provider plugin cascades deletion of referencing providers, route group members, and policies!
	pluginID := ids.New(ids.ProviderPlugin)
	pluginProvID := ids.New(ids.ModelGatewayProvider)
	cfgBytes, _ := json.Marshal(domain.UpstreamCloudConfig{
		PluginID:         pluginID,
		PluginSpec:       "@magpie-community/test-cascade-auth",
		PluginProviderID: "test-cascade",
	})
	if err := db.WithScopeTx(context.Background(), store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.CreateTenantProviderPlugin(context.Background(), sqlc.CreateTenantProviderPluginParams{
			ID:                  pluginID,
			TenantID:            w.tenantA,
			Spec:                "@magpie-community/test-cascade-auth",
			PackageName:         "@magpie-community/test-cascade-auth",
			ResolvedVersion:     "1.0.0",
			PackageDigest:       "sha256:0123456789abcdef",
			ProviderID:          "test-cascade",
			DisplayName:         "Test Cascade Plugin",
			DefaultApiUrl:       "https://plugin.example.com/v1",
			Status:              domain.ProviderPluginStatusReady,
			AuthMethods:         []byte("[]"),
			PluginOptionsSchema: []byte("[]"),
			PluginOptions:       []byte("{}"),
			DiscoveredModels:    []byte("[]"),
			Capabilities:        []byte("{}"),
		}); err != nil {
			return err
		}
		_, err := q.CreateModelGatewayProvider(context.Background(), sqlc.CreateModelGatewayProviderParams{
			ID:                pluginProvID,
			TenantID:          w.tenantA,
			PluginKey:         domain.GatewayPluginOpenGent,
			ProviderKind:      domain.GatewayKindNative,
			Name:              "plugin-backed-provider",
			UpstreamProvider:  domain.UpstreamMagpiePlugin,
			UpstreamBaseUrl:   domain.MagpiePluginSentinelBaseURL,
			UpstreamConfig:    cfgBytes,
			BaseApi:           domain.GatewayProtocolChat,
			ChatBaseUrl:       domain.MagpiePluginSentinelBaseURL,
			Status:            domain.GatewayStatusActive,
			AllowedProjectIds: []string{},
			CreatedBy:         pgtype.Text{},
			Conversion:        domain.GatewayConversionOpenGent,
			ModelSync:         domain.ModelSyncOff,
			FetchModels:       false,
		})
		return err
	}); err != nil {
		t.Fatalf("seed magpie provider plugin + provider: %v", err)
	}
	polPluginRes := c.do(http.MethodPost, "/model-gateway/policies", map[string]any{
		"name":       "pol-plugin-provider",
		"enabled":    true,
		"priority":   30,
		"mode":       "enforce",
		"conditions": map[string]any{"route_group_ids": []string{g2}},
		"actions":    map[string]any{"prefer_provider_ids": []string{pluginProvID}},
	}, bearer(w.adminA), h)
	expect(t, polPluginRes, http.StatusCreated, "")
	polPluginID := polPluginRes.str("id")

	// Uninstalling the plugin must succeed with 204 (not 412 plugin_in_use) and cascade-delete pluginProvID & disable polPluginID!
	expect(t, c.do(http.MethodDelete, "/model-gateway/provider-plugins/"+pluginID, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+pluginProvID, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	polPluginGet := c.do(http.MethodGet, "/model-gateway/policies/"+polPluginID, nil, bearer(w.adminA), h)
	expect(t, polPluginGet, http.StatusOK, "")
	if polPluginGet.body["enabled"] != false {
		t.Fatalf("polPluginID must auto-disable after plugin cascade-deletes its preferred provider, got %v", polPluginGet.body)
	}
}

func toStringSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, x := range arr {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func findRouteGroupBySlug(t *testing.T, c *client, token string, h opt, slug string) map[string]any {
	t.Helper()
	r := c.do(http.MethodGet, "/model-route-groups?page_size=100", nil, bearer(token), h)
	expect(t, r, http.StatusOK, "")
	for _, raw := range r.body["items"].([]any) {
		g := raw.(map[string]any)
		if g["model_slug"] == slug {
			return g
		}
	}
	return nil
}

// TestModelGatewayConcurrentCascadeAndRouteGroupNoDeadlock 并发运行 Provider 协议变更级联、模型目录更新（含自动分组 Reconcile）
// 与手动路由组更新发布（lookupCatalog FOR SHARE），验证统一锁顺序下既不会产生 40P01 死锁 / 500 错误，也不会发生写偏斜
// （Provider 移除 responses 协议后，手动路由组与自动路由组均不会残留指向 responses 的已发布成员）。
func TestModelGatewayConcurrentCascadeAndRouteGroupNoDeadlock(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = gatewayMasterKey
		cfg.ModelGateway.Enabled, cfg.ModelGateway.PublicURL = true, vkPublicURL
	})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)

	r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key":         "opengent",
		"name":               "conc-native",
		"upstream_provider":  "openai_compatible",
		"base_api":           "chat",
		"chat_base_url":      "https://native.example.com/v1",
		"responses_base_url": "https://native.example.com/v1",
		"accounts": []map[string]any{
			{"account_label": "k1", "auth_kind": "api_key", "api_key": "sk-conc-1111"},
		},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	pID := r.str("id")

	r = c.do(http.MethodPost, "/model-gateway/providers/"+pID+"/models", map[string]any{
		"backend_model": "gpt-conc",
		"model_slug":    "gpt-conc",
		"protocols":     []string{"chat", "responses"},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	mID := r.str("id")

	r = c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name":       "Conc Manual Group",
		"model_slug": "conc-manual",
		"strategy":   "order",
		"members": []map[string]any{
			{"provider_id": pID, "backend_model": "gpt-conc", "protocol": "responses"},
		},
		"publish": true,
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	gID := r.str("id")

	doSafe := func(method, path string, body any) (int, string, string) {
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		req := httptest.NewRequest(method, "/api/v1"+path, rd)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("User-Agent", "integration-test")
		bearer(w.adminA)(req)
		h(req)
		rec := httptest.NewRecorder()
		c.h.ServeHTTP(rec, req)
		var decoded map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &decoded)
		code := ""
		if e, ok := decoded["error"].(map[string]any); ok {
			code, _ = e["code"].(string)
		}
		return rec.Code, code, rec.Body.String()
	}

	type callResult struct {
		op     string
		status int
		code   string
		raw    string
	}

	for round := range 12 {
		removeResponses := round%2 == 0
		respURL := "https://native.example.com/v1"
		targetProto := "chat"
		if removeResponses {
			respURL = ""
			// 故意在移除 Provider 的 responses_base_url 时并发将手动路由组更新并发布为 responses，
			// 直接触发写偏斜与双向锁竞争窗口。
			targetProto = "responses"
		}

		start := make(chan struct{})
		results := make(chan callResult, 4)
		var wg sync.WaitGroup

		wg.Add(3)
		go func() {
			defer wg.Done()
			<-start
			st, code, raw := doSafe(http.MethodPatch, "/model-gateway/providers/"+pID, map[string]any{
				"responses_base_url": respURL,
			})
			results <- callResult{op: "patch-provider", status: st, code: code, raw: raw}
		}()
		go func() {
			defer wg.Done()
			<-start
			st, code, raw := doSafe(http.MethodPatch, "/model-route-groups/"+gID, map[string]any{
				"members": []map[string]any{
					{"provider_id": pID, "backend_model": "gpt-conc", "protocol": targetProto},
				},
			})
			results <- callResult{op: "patch-route-group", status: st, code: code, raw: raw}
			if st == http.StatusOK {
				pst, pcode, praw := doSafe(http.MethodPost, "/model-route-groups/"+gID+":publish", nil)
				results <- callResult{op: "publish-route-group", status: pst, code: pcode, raw: praw}
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			st, code, raw := doSafe(http.MethodPatch, "/model-gateway/providers/"+pID+"/models/"+mID, map[string]any{
				"display_name": fmt.Sprintf("GPT Conc %d", round),
				"protocols":    []string{"chat", "responses"},
			})
			results <- callResult{op: "patch-catalog", status: st, code: code, raw: raw}
		}()

		close(start)
		wg.Wait()
		close(results)

		for res := range results {
			if res.status == http.StatusInternalServerError {
				t.Fatalf("round %d %s returned 500 INTERNAL (deadlock/unhandled error): code=%q body=%s", round, res.op, res.code, res.raw)
			}
			if res.op == "patch-provider" && res.status != http.StatusOK {
				t.Fatalf("round %d patch-provider unexpected %d %q: %s", round, res.status, res.code, res.raw)
			}
			if res.op == "patch-catalog" && res.status != http.StatusOK {
				t.Fatalf("round %d patch-catalog unexpected %d %q: %s", round, res.status, res.code, res.raw)
			}
		}

		if removeResponses {
			// Provider 当前已移除 responses_base_url：无论并发先后顺序如何，手动路由组已发布快照中绝不能含有 responses 协议成员（防写偏斜）。
			gGet := c.do(http.MethodGet, "/model-route-groups/"+gID, nil, bearer(w.adminA), h)
			expect(t, gGet, http.StatusOK, "")
			if gGet.str("status") == "published" {
				revID := gGet.str("published_revision_id")
				revGet := c.do(http.MethodGet, "/model-route-groups/"+gID+"/revisions/"+revID, nil, bearer(w.adminA), h)
				expect(t, revGet, http.StatusOK, "")
				for _, raw := range revGet.body["members"].([]any) {
					mem := raw.(map[string]any)
					if mem["protocol"] == "responses" {
						t.Fatalf("round %d write skew detected: published revision %s still uses removed responses protocol: %v", round, revID, mem)
					}
				}
			}
		}
	}
}
