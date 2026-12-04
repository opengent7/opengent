//go:build integration

package test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

// TestModelProviderCredentialMode 覆盖供应商的凭据使用方式与租户策略（M2 V4，D-057）：默认代换；直接注入要求租户允许；
// 关闭"允许直接注入"前不能存在直接注入的供应商；代换方式的供应商不进入"模型供应商"出站预设；实例不能代换且不允许直接
// 注入时不下发该供应商。
func TestModelProviderCredentialMode(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Tunnel.CredentialPublicAddr = "credentials.opengent.test:8446"
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	models := []map[string]any{{"slug": "m1"}}

	r := c.do(http.MethodPost, "/model-providers", map[string]any{"type": "anthropic", "name": "a", "api_key": "sk-ant-0001", "models": models}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	anthropic := r.str("id")
	if r.str("credential_mode") != "substitute" {
		t.Fatalf("default credential mode: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/model-providers", map[string]any{
		"type": "openai", "name": "o", "api_key": "sk-0002", "models": models, "credential_mode": "proxy",
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.do(http.MethodPost, "/model-providers", map[string]any{
		"type": "openai", "name": "o", "base_url": "https://llm.example.com/v1", "api_key": "sk-0002", "models": models, "credential_mode": "direct",
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	openai := r.str("id")

	// 出站预设：直接注入的供应商地址在预设中，代换方式的（Anthropic 官方地址）不在。
	presets := c.do(http.MethodGet, "/egress-presets", nil, bearer(w.adminA), h)
	var domains []any
	for _, p := range presets.body["items"].([]any) {
		if p.(map[string]any)["key"] == "model_providers" {
			domains, _ = p.(map[string]any)["domains"].([]any)
		}
	}
	if !slices.Contains(domains, any("llm.example.com")) || slices.Contains(domains, any("api.anthropic.com")) {
		t.Fatalf("model provider preset domains: %v", domains)
	}

	// 关闭"允许直接注入"：存在直接注入的供应商时拒绝，改为代换后可以关闭；之后不能再选直接注入。
	// 本用例验证单连接模型供应商的代换 / 直接注入下发，因此关闭模型网关开关。
	policy := func(allowDirect bool) response {
		return c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
			"min_sandbox_level": "standard", "allow_member_capabilities": true, "allow_direct_model_keys": allowDirect, "instance_model_gateway": false,
		}, bearer(w.adminA))
	}
	r = policy(false)
	expect(t, r, http.StatusConflict, "INVALID_STATE")
	if ids, _ := r.body["error"].(map[string]any)["details"].(map[string]any)["model_provider_ids"].([]any); len(ids) != 1 || ids[0] != openai {
		t.Fatalf("details: %v", r.body)
	}
	expect(t, c.do(http.MethodPatch, "/model-providers/"+openai, map[string]any{"credential_mode": "substitute"}, bearer(w.adminA), h), http.StatusOK, "")
	r = policy(false)
	expect(t, r, http.StatusOK, "")
	if sp := r.body["security_policy"].(map[string]any); sp["allow_direct_model_keys"] != false {
		t.Fatalf("security policy: %v", sp)
	}
	expect(t, c.do(http.MethodPatch, "/model-providers/"+openai, map[string]any{"credential_mode": "direct"}, bearer(w.adminA), h), http.StatusConflict, "INVALID_STATE")
	expect(t, c.do(http.MethodPatch, "/model-providers/"+openai, map[string]any{"credential_mode": "direct"}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/model-providers/"+openai, map[string]any{"credential_mode": "direct"}, bearer(w.adminA), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	// 省略该字段的旧客户端不会关闭直接注入。
	r = c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{"min_sandbox_level": "standard", "allow_member_capabilities": true}, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if r.body["security_policy"].(map[string]any)["allow_direct_model_keys"] != true {
		t.Fatalf("omitted field must mean allowed: %v", r.body)
	}
	expect(t, policy(false), http.StatusOK, "")

	// 下发：旧版 Runtime（不能代换）且不允许直接注入 → 不下发；Runtime 报告就绪 → 两个都代换。
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "legacy", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	lp.waitState(t, instOf(r)["id"].(string), "running")
	if cfg := f.rt.lastConfig(); len(cfg.ModelProviders) != 0 {
		t.Fatalf("providers must not be injected when substitution is unavailable and direct injection is not allowed: %+v", cfg.ModelProviders)
	}
	f.rt.credentialProxy.Store(runtimeagent.CredentialProxyReady)
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "ready", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	lp.waitState(t, instOf(r)["id"].(string), "running")
	cfg := f.rt.lastConfig()
	if len(cfg.ModelProviders) != 2 {
		t.Fatalf("providers: %+v", cfg.ModelProviders)
	}
	for _, p := range cfg.ModelProviders {
		if !p.Substitute || p.APIKey != "" || (p.ID != anthropic && p.ID != openai) {
			t.Fatalf("provider must be substituted: %+v", p)
		}
	}
}
