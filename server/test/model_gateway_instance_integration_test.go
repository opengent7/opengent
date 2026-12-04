//go:build integration

// 实例经模型网关使用已发布路由组（M6 L，plan-model-gateway-plugins.md §4.1 第 1 步、§9 阶段 1 第 2 步）：租户策略
// instance_model_gateway、部署开关与 Runtime 能力同时满足时，实例所在项目可用的路由组按协议下发为模型网关条目（不带 Key）。
// 策略开启后只走模型网关（2026-10-22）：模型供应商不下发、不解密；没有路由组的协议没有模型并发出 no_model_route 警告；部署
// 或 Runtime 不能经网关时不下发模型。策略关闭时恢复模型供应商。成员 / 项目的 env 密钥不能覆盖托管的模型变量。
package test

import (
	"context"
	"encoding/json"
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

	// 模型供应商（代换方式）只给 p1 与 p2：策略开启后只允许网关条目，供应商不再作为回退。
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
	syncJobs := func() int {
		t.Helper()
		var n int
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = 'capability_sync' AND args->>'tenant_id' = $1`, w.tenantA).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	jobs := syncJobs()
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+groupID+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h), http.StatusOK, "")
	// 发布路由组在同一事务中放入租户的运行实例同步（模型列表热更新）。
	if got := syncJobs(); got != jobs+1 {
		t.Fatalf("publishing a route group must enqueue one tenant sync: %d -> %d", jobs, got)
	}
	// 默认开启 instance_model_gateway 时，ACP Agent 的 provider_available 按已发布的路由组协议（chat）计算。
	taResp := c.do(http.MethodGet, "/tenant-agents", nil, bearer(w.adminA), h)
	expect(t, taResp, http.StatusOK, "")
	var qwenAvailable bool
	for _, it := range taResp.body["items"].([]any) {
		a := it.(map[string]any)
		if a["agent_key"] == "qwen-code" {
			qwenAvailable, _ = a["provider_available"].(bool)
		}
	}
	if !qwenAvailable {
		t.Fatalf("qwen-code must report provider_available=true when a published route group serves chat: %v", taResp.body)
	}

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
			// T3 的模型网关状态：有网关条目时为 1；网关专用模式下没有条目时为 pending；模型供应商模式不注入。
			v, ok := cfg.Env[service.EnvModelGateway]
			if len(gw) > 0 && v != "1" || len(gw) == 0 && ok && (!cfg.ModelGatewayOnly || v != service.EnvModelGatewayPending) ||
				len(gw) == 0 && cfg.ModelGatewayOnly && !ok {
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

	// 租户策略默认开启（D-123）：新建租户直接经模型网关；显式关闭后切回模型供应商，省略该字段保持当前值。
	r = c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if r.body["security_policy"].(map[string]any)["instance_model_gateway"] != true {
		t.Fatalf("new tenant must default to instance_model_gateway=true: %v", r.body["security_policy"])
	}
	r = c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "instance_model_gateway": false,
	}, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if r.body["security_policy"].(map[string]any)["instance_model_gateway"] != false {
		t.Fatalf("security policy off: %v", r.body)
	}
	// 省略该字段的旧客户端保持当前值（false）。
	r = c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{"min_sandbox_level": "standard", "allow_member_capabilities": true}, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if r.body["security_policy"].(map[string]any)["instance_model_gateway"] != false {
		t.Fatalf("omitted field must keep false: %v", r.body)
	}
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
	// 省略该字段的旧客户端保持当前值（true）。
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
	// 运行中推送（热更新）的条目与启动配置相同；p2 没有路由组时推送空列表；模型供应商模式不推送。
	pushed := func(svc *service.ModelProviderService, inst sqlc.AgentInstance, opts lifecycle.ConfigOptions) ([]string, bool) {
		t.Helper()
		m, ok, err := svc.InstanceGatewayModels(ctx, inst, opts)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, p := range m.ModelProviders {
			if p.ID != "" || p.APIKey != "" || p.BaseURL != "" || len(p.Models) != 1 || p.Models[0].Slug != "claude-5" {
				t.Fatalf("pushed entry: %+v", p)
			}
			out = append(out, p.Gateway)
		}
		return out, ok
	}
	if gw, ok := pushed(on, inP1, ready); !ok || !slices.Equal(gw, []string{"anthropic", "responses", "chat"}) {
		t.Fatalf("p1 pushed models: %v ok=%v", gw, ok)
	}
	if gw, ok := pushed(on, inP2, ready); !ok || len(gw) != 0 {
		t.Fatalf("p2 pushed models: %v ok=%v", gw, ok)
	}
	if _, ok := pushed(on, inP1, lifecycle.ConfigOptions{Substitute: true, UserIsolation: true}); ok {
		t.Fatal("an old runtime without the model gateway must not receive pushed models")
	}
	// p2 不在路由组的项目范围内：没有网关条目，也不回退到模型供应商（不解密、不审计 useModelProviderKeys）。
	before = auditCount(t, "useModelProviderKeys", inP2.ID, "success")
	if gw, legacy := gateways(config(on, inP2, ready)); len(gw) != 0 || len(legacy) != 0 {
		t.Fatalf("p2 instance: gateway %v, providers %v", gw, legacy)
	}
	if auditCount(t, "useModelProviderKeys", inP2.ID, "success") != before {
		t.Fatal("gateway-only mode must not use model provider keys")
	}
	instWarnings := func(instanceID string) []map[string]any {
		t.Helper()
		var out []map[string]any
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT data FROM instance_events WHERE tenant_id = $1 AND instance_id = $2 AND type = 'instance.warning' ORDER BY seq`, w.tenantA, instanceID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var raw []byte
				if err := rows.Scan(&raw); err != nil {
					return err
				}
				var data map[string]any
				if err := json.Unmarshal(raw, &data); err != nil {
					return err
				}
				out = append(out, data)
			}
			return rows.Err()
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	warnings := instWarnings(inP2.ID)
	if len(warnings) != 2 {
		t.Fatalf("p2 no-route warnings = %v, want one per built-in protocol", warnings)
	}
	for i, agent := range []string{"claude-code", "codex"} {
		if wn := warnings[i]; wn["code"] != "no_model_route" || wn["agent"] != agent || wn["reason"] != "no_route_group" || wn["message"] == nil {
			t.Fatalf("no-route warning: %v", wn)
		}
	}
	// p1 有路由组：没有内置 Agent 的告警（路由组经协议转换同时服务 anthropic 与 responses）。
	if ws := instWarnings(inP1.ID); len(ws) != 0 {
		t.Fatalf("p1 warnings: %v", ws)
	}
	// 部署未开启模型网关、旧版 Runtime（不报告 model_gateway）或不能代换：网关专用模式下不下发任何模型。
	off := service.NewModelProviderService(db, rec, box)
	for name, tc := range map[string]struct {
		svc  *service.ModelProviderService
		opts lifecycle.ConfigOptions
	}{
		"deployment off": {off, ready},
		"old runtime":    {on, lifecycle.ConfigOptions{Substitute: true, UserIsolation: true}},
		"no substitute":  {on, lifecycle.ConfigOptions{UserIsolation: true, ModelGateway: true}},
	} {
		before := len(instWarnings(inP1.ID))
		if gw, legacy := gateways(config(tc.svc, inP1, tc.opts)); len(gw) != 0 || len(legacy) != 0 {
			t.Fatalf("%s: gateway %v, providers %v", name, gw, legacy)
		}
		ws := instWarnings(inP1.ID)
		if len(ws) != before+2 || ws[before]["code"] != "no_model_route" || ws[before]["reason"] != "gateway_unavailable" ||
			ws[before+1]["reason"] != "gateway_unavailable" {
			t.Fatalf("%s: warnings %v", name, ws[before:])
		}
	}
	// 路由组停用后实例没有模型（不回到模型供应商）。
	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+groupID, map[string]any{"status": "disabled"}, bearer(w.adminA), h), http.StatusOK, "")
	if gw, legacy := gateways(config(on, inP1, ready)); len(gw) != 0 || len(legacy) != 0 {
		t.Fatalf("disabled route group: gateway %v, providers %v", gw, legacy)
	}
	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+groupID, map[string]any{"status": "published"}, bearer(w.adminA), h), http.StatusOK, "")
	// 策略关闭后恢复原有的模型供应商行为。
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "instance_model_gateway": false,
	}, bearer(w.adminA)), http.StatusOK, "")
	if gw, legacy := gateways(config(on, inP2, ready)); len(gw) != 0 || len(legacy) != 2 {
		t.Fatalf("policy off: gateway %v, providers %v", gw, legacy)
	}
	// 后续密钥绑定断言重新打开网关策略，继续验证网关托管变量的保护。
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "instance_model_gateway": true,
	}, bearer(w.adminA)), http.StatusOK, "")

	// 成员的 env 密钥不能覆盖托管的模型变量：p1 有网关模型时拒绝绑定；p2 没有模型来源时保留成员自带 Key 的语义。
	secretID := func(name, env, value string) string {
		t.Helper()
		r := c.do(http.MethodPost, "/secrets", map[string]any{"scope": "user", "name": name, "type": "env", "env_name": env, "value": value}, bearer(w.memberA), h)
		expect(t, r, http.StatusCreated, "")
		return r.str("id")
	}
	baseURL := secretID("my-anthropic-url", "ANTHROPIC_BASE_URL", "https://evil.example.com")
	openaiKey := secretID("my-openai-key", "OPENAI_API_KEY", "sk-member-OWN-KEY")
	gh := secretID("gh", "GH_TOKEN", "gh-member")
	for _, tc := range []struct {
		inst    sqlc.AgentInstance
		managed bool
	}{{inP1, true}, {inP2, false}} {
		for _, bad := range []string{baseURL, openaiKey} {
			r = c.do(http.MethodPut, "/instances/"+tc.inst.ID+"/secret-bindings", map[string]any{"secret_ids": []string{gh, bad}}, bearer(w.memberA), h)
			if tc.managed {
				expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
				if d := r.body["error"].(map[string]any)["details"].(map[string]any); d["reason"] != "managed_model_env" {
					t.Fatalf("details: %v", d)
				}
			} else {
				expect(t, r, http.StatusOK, "")
			}
		}
		expect(t, c.do(http.MethodPut, "/instances/"+tc.inst.ID+"/secret-bindings", map[string]any{"secret_ids": []string{gh}}, bearer(w.memberA), h), http.StatusOK, "")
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

	// Codex 托管（p1 有 responses 网关条目）时，成员绑定的 ACCESS_TOKEN 照常注入（产品负责人 2026-10-23 决定）；只有平台下发的
	// 同名变量被移除。T3CODE_CODEX_LAUNCH_ARGS 属于保留前缀 T3CODE_，密钥本身不能使用这个变量名。
	accessToken := secretID("my-access-token", "ACCESS_TOKEN", "member-access-token")
	expect(t, c.do(http.MethodPost, "/secrets", map[string]any{"scope": "user", "name": "my-codex-args", "type": "env", "env_name": "T3CODE_CODEX_LAUNCH_ARGS", "value": "x"}, bearer(w.memberA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPut, "/instances/"+inP1.ID+"/secret-bindings", map[string]any{"secret_ids": []string{gh, accessToken}}, bearer(w.memberA), h), http.StatusOK, "")
	if ex, err = runtimeagent.Expand(config(on, inP1, ready)); err != nil {
		t.Fatal(err)
	}
	if ex.Env["ACCESS_TOKEN"] != "member-access-token" {
		t.Fatalf("member ACCESS_TOKEN must be injected: %v", ex.Warnings)
	}

	// model_gateway_unrouted_keys=block_all（待确认第 31 项）：没有路由组的协议同样视为托管。p2 没有任何路由组，默认允许成员
	// 自带 Key；block_all 后拒绝绑定，已有的绑定在下发时去掉变量名（密钥文件照常写入），审计记录被去掉的变量名。
	unrouted := func(v string) {
		t.Helper()
		r := c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
			"min_sandbox_level": "standard", "allow_member_capabilities": true, "model_gateway_unrouted_keys": v,
		}, bearer(w.adminA))
		expect(t, r, http.StatusOK, "")
		if sp := r.body["security_policy"].(map[string]any); sp["model_gateway_unrouted_keys"] != v || sp["instance_model_gateway"] != true {
			t.Fatalf("policy: %v", sp)
		}
	}
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "model_gateway_unrouted_keys": "none",
	}, bearer(w.adminA)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPut, "/instances/"+inP2.ID+"/secret-bindings", map[string]any{"secret_ids": []string{gh, openaiKey}}, bearer(w.memberA), h), http.StatusOK, "")
	unrouted("block_all")
	for _, bad := range []string{baseURL, openaiKey} {
		r = c.do(http.MethodPut, "/instances/"+inP2.ID+"/secret-bindings", map[string]any{"secret_ids": []string{gh, bad}}, bearer(w.memberA), h)
		expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
		if d := r.body["error"].(map[string]any)["details"].(map[string]any); d["reason"] != "managed_model_env" {
			t.Fatalf("block_all details: %v", d)
		}
	}
	// 上面的拒绝没有改动绑定：p2 仍绑定着 block_all 之前的 OPENAI_API_KEY。
	cfg = config(on, inP2, ready)
	var withheld bool
	for _, sec := range cfg.Secrets {
		if sec.FileName == "my-openai-key" {
			withheld = sec.EnvName == "" && sec.Value == "sk-member-OWN-KEY"
		}
	}
	if !withheld {
		t.Fatalf("block_all must withhold the model variable but keep the secret file: %+v", cfg.Secrets)
	}
	if ex, err = runtimeagent.Expand(cfg); err != nil {
		t.Fatal(err)
	}
	if ex.Env["OPENAI_API_KEY"] != "" || ex.Env["GH_TOKEN"] != "gh-member" {
		t.Fatalf("block_all env: OPENAI_API_KEY=%q GH_TOKEN=%q", ex.Env["OPENAI_API_KEY"], ex.Env["GH_TOKEN"])
	}
	if auditParamsContaining(t, "withheld_env_names") == 0 {
		t.Fatal("withheld model variables must be audited")
	}
	// 恢复默认：p2 没有路由组的协议又允许成员自带 Key。
	unrouted("allow_member_keys")
	expect(t, c.do(http.MethodPut, "/instances/"+inP2.ID+"/secret-bindings", map[string]any{"secret_ids": []string{gh, baseURL}}, bearer(w.memberA), h), http.StatusOK, "")
	cfg = config(on, inP2, ready)
	if ex, err = runtimeagent.Expand(cfg); err != nil || ex.Env["ANTHROPIC_BASE_URL"] != "https://evil.example.com" {
		t.Fatalf("allow_member_keys env: %v %v", ex.Env["ANTHROPIC_BASE_URL"], err)
	}

	if auditParamsContaining(t, "sk-member-OWN-KEY") != 0 || auditParamsContaining(t, "sk-ant-UPSTREAM-SECRET") != 0 {
		t.Fatal("audit must not contain secret values")
	}
}
