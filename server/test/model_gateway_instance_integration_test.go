//go:build integration

// 实例经模型网关使用已发布路由组（M6 L，plan-model-gateway-plugins.md §4.1 第 1 步、§9 阶段 1 第 2 步）：租户策略
// instance_model_gateway、部署开关与 Runtime 能力同时满足时，实例所在项目可用的路由组按协议下发为模型网关条目（不带 Key），
// 并优先于同协议的模型供应商；不在路由组项目范围内的实例不下发。成员 / 项目的 env 密钥不能覆盖托管的模型变量。
package test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

//nolint:gosec // 测试用的假密钥
func TestModelGatewayInstanceConfig(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()

	// 模型供应商（代换方式）只给 p1 与 p2：网关条目覆盖 p1 的协议后不再下发；p2 没有路由组，仍用供应商。
	for _, typ := range []string{"anthropic", "openai"} {
		expect(t, c.do(http.MethodPost, "/model-providers", map[string]any{
			"type": typ, "name": typ, "api_key": "sk-provider-" + typ, "models": []map[string]any{{"slug": typ + "-legacy"}},
			"allowed_project_ids": []string{w.p1, w.p2},
		}, bearer(w.adminA), h), http.StatusCreated, "")
	}
	// 路由组只允许 p1：自有供应商 + API Key 账户 + 目录条目（Anthropic 协议，经协议转换同时服务 responses 与 chat）。
	r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "anthropic-route", "upstream_provider": "anthropic",
		"upstream_base_url": "https://upstream.example.com", "allowed_project_ids": []string{w.p1},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	providerID := r.str("id")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+providerID+"/accounts",
		map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": "sk-ant-UPSTREAM-SECRET"}, bearer(w.adminA), h), http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+providerID+"/models", map[string]any{
		"backend_model": "claude-backend-5", "model_slug": "claude-backend-5", "protocols": []string{"anthropic"},
	}, bearer(w.adminA), h), http.StatusCreated, "")
	r = c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "Claude 5", "model_slug": "claude-5", "allowed_project_ids": []string{w.p1},
		"members": []any{map[string]any{"provider_id": providerID, "backend_model": "claude-backend-5", "protocol": "anthropic"}},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	groupID := r.str("id")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+groupID+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h), http.StatusOK, "")

	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	memberID := mustUserID(t, c, w.memberA)
	newInstance := func(project string) sqlc.AgentInstance {
		t.Helper()
		id := ids.New(ids.Instance)
		var inst sqlc.AgentInstance
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
			var err error
			inst, err = q.CreateInstance(ctx, sqlc.CreateInstanceParams{
				ID: id, TenantID: w.tenantA, ProjectID: project, OwnerID: memberID, Name: "mgi-" + id[len(id)-6:], InstanceClass: "standard-2c4g",
				CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return inst
	}
	inP1, inP2 := newInstance(w.p1), newInstance(w.p2)

	key, _ := secret.ParseMasterKey("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	box, err := secret.New(key)
	if err != nil {
		t.Fatal(err)
	}
	rec := audit.NewRecorder(clock.Real{})
	ready := lifecycle.ConfigOptions{Substitute: true, UserIsolation: true, ModelGateway: true}
	config := func(svc *service.ModelProviderService, inst sqlc.AgentInstance, opts lifecycle.ConfigOptions) runtimeagent.ConfigRequest {
		t.Helper()
		cfg, err := svc.InstanceConfig(ctx, inst, opts)
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	gateways := func(cfg runtimeagent.ConfigRequest) (gw []string, legacy []string) {
		t.Helper()
		defer func() {
			// T3 的模型网关能力开关（t3code#42）只在有网关条目时注入。
			if v, ok := cfg.Env[service.EnvModelGateway]; ok != (len(gw) > 0) || (ok && v != "1") {
				t.Fatalf("%s = %q (set %v) with gateway entries %v", service.EnvModelGateway, v, ok, gw)
			}
		}()
		for _, p := range cfg.ModelProviders {
			switch {
			case p.Gateway != "":
				if p.ID != "" || p.APIKey != "" || p.BaseURL != "" || p.Substitute || len(p.Models) != 1 || p.Models[0].Slug != "claude-5" ||
					p.Models[0].Name != "Claude 5" || p.Type != adapter.GatewayType(p.Gateway) {
					t.Fatalf("gateway entry: %+v", p)
				}
				gw = append(gw, p.Gateway)
			default:
				legacy = append(legacy, p.Type)
			}
		}
		return gw, legacy
	}
	on := service.NewModelProviderService(db, rec, box).WithModelGateway(true)

	// 租户策略默认关闭：只有模型供应商。
	if gw, legacy := gateways(config(on, inP1, ready)); len(gw) != 0 || len(legacy) != 2 {
		t.Fatalf("policy off: gateway %v, providers %v", gw, legacy)
	}
	r = c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "instance_model_gateway": true,
	}, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if r.body["security_policy"].(map[string]any)["instance_model_gateway"] != true {
		t.Fatalf("security policy: %v", r.body)
	}
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "instance_model_gateway": true,
	}, bearer(w.memberA)), http.StatusForbidden, "PERMISSION_DENIED")
	// 省略该字段的旧客户端保持当前值。
	r = c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{"min_sandbox_level": "standard", "allow_member_capabilities": true}, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if r.body["security_policy"].(map[string]any)["instance_model_gateway"] != true {
		t.Fatalf("omitted field must keep the current value: %v", r.body)
	}
	if auditParamsContaining(t, `"instance_model_gateway": true`) == 0 && auditParamsContaining(t, `"instance_model_gateway":true`) == 0 {
		t.Fatal("the policy change must be audited with the new setting")
	}

	// p1：三个协议都有网关条目，被完全覆盖的两个模型供应商不再下发（Key 不解密）。
	before := auditCount(t, "useModelProviderKeys", inP1.ID, "success")
	cfg := config(on, inP1, ready)
	gw, legacy := gateways(cfg)
	if !slices.Equal(gw, []string{"anthropic", "responses", "chat"}) || len(legacy) != 0 {
		t.Fatalf("p1 instance: gateway %v, providers %v", gw, legacy)
	}
	if auditCount(t, "useModelGatewayRoutes", inP1.ID, "success") != 1 || auditCount(t, "useModelProviderKeys", inP1.ID, "success") != before {
		t.Fatal("gateway routes must be audited, provider keys untouched")
	}
	// p2 不在路由组的项目范围内：没有网关条目，仍用模型供应商。
	if gw, legacy := gateways(config(on, inP2, ready)); len(gw) != 0 || len(legacy) != 2 {
		t.Fatalf("p2 instance: gateway %v, providers %v", gw, legacy)
	}
	// 部署未开启模型网关、旧版 Runtime（不报告 model_gateway）或不能代换：都不下发网关条目。
	off := service.NewModelProviderService(db, rec, box)
	for name, tc := range map[string]struct {
		svc  *service.ModelProviderService
		opts lifecycle.ConfigOptions
	}{
		"deployment off": {off, ready},
		"old runtime":    {on, lifecycle.ConfigOptions{Substitute: true, UserIsolation: true}},
		"no substitute":  {on, lifecycle.ConfigOptions{UserIsolation: true, ModelGateway: true}},
	} {
		if gw, _ := gateways(config(tc.svc, inP1, tc.opts)); len(gw) != 0 {
			t.Fatalf("%s: gateway %v", name, gw)
		}
	}
	// 路由组停用后实例回到模型供应商。
	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+groupID, map[string]any{"status": "disabled"}, bearer(w.adminA), h), http.StatusOK, "")
	if gw, legacy := gateways(config(on, inP1, ready)); len(gw) != 0 || len(legacy) != 2 {
		t.Fatalf("disabled route group: gateway %v, providers %v", gw, legacy)
	}
	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+groupID, map[string]any{"status": "published"}, bearer(w.adminA), h), http.StatusOK, "")

	// 成员的 env 密钥不能覆盖托管的模型变量：p1（网关）与 p2（代换）都拒绝绑定；无关变量照常绑定。
	secretID := func(name, env, value string) string {
		t.Helper()
		r := c.do(http.MethodPost, "/secrets", map[string]any{"scope": "user", "name": name, "type": "env", "env_name": env, "value": value}, bearer(w.memberA), h)
		expect(t, r, http.StatusCreated, "")
		return r.str("id")
	}
	baseURL := secretID("my-anthropic-url", "ANTHROPIC_BASE_URL", "https://evil.example.com")
	openaiKey := secretID("my-openai-key", "OPENAI_API_KEY", "sk-member-OWN-KEY")
	gh := secretID("gh", "GH_TOKEN", "gh-member")
	for _, inst := range []sqlc.AgentInstance{inP1, inP2} {
		for _, bad := range []string{baseURL, openaiKey} {
			r = c.do(http.MethodPut, "/instances/"+inst.ID+"/secret-bindings", map[string]any{"secret_ids": []string{gh, bad}}, bearer(w.memberA), h)
			expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
			if d := r.body["error"].(map[string]any)["details"].(map[string]any); d["reason"] != "managed_model_env" {
				t.Fatalf("details: %v", d)
			}
		}
		expect(t, c.do(http.MethodPut, "/instances/"+inst.ID+"/secret-bindings", map[string]any{"secret_ids": []string{gh}}, bearer(w.memberA), h), http.StatusOK, "")
	}
	// 项目没有平台模型（p3 不在任何供应商与路由组的范围内）时保留成员自带 Key 的语义。
	inP3 := newInstance(w.p3)
	expect(t, c.do(http.MethodPost, "/projects/"+w.p3+"/members", map[string]any{"user_id": memberID, "role": "project_member"}, bearer(w.adminA), h), http.StatusCreated, "")
	expect(t, c.do(http.MethodPut, "/instances/"+inP3.ID+"/secret-bindings", map[string]any{"secret_ids": []string{baseURL, openaiKey}}, bearer(w.memberA), h), http.StatusOK, "")

	// 迁移前已有的冲突绑定：下发时仍在密钥中，但 Runtime Agent 展开时不注入托管的变量。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
		return q.AddInstanceSecretBinding(ctx, sqlc.AddInstanceSecretBindingParams{TenantID: w.tenantA, InstanceID: inP1.ID, SecretID: baseURL})
	}); err != nil {
		t.Fatal(err)
	}
	cfg = config(on, inP1, ready)
	ex, err := runtimeagent.Expand(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if ex.Env["ANTHROPIC_BASE_URL"] == "https://evil.example.com" || ex.Env["GH_TOKEN"] != "gh-member" || len(ex.Warnings) == 0 {
		t.Fatalf("existing conflicting binding must not override the gateway: %v %v", ex.Env["ANTHROPIC_BASE_URL"], ex.Warnings)
	}
	if auditParamsContaining(t, "sk-member-OWN-KEY") != 0 || auditParamsContaining(t, "sk-ant-UPSTREAM-SECRET") != 0 {
		t.Fatal("audit must not contain secret values")
	}
}
