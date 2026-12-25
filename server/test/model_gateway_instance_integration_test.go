//go:build integration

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

	for _, typ := range []string{"anthropic", "openai"} {
		expect(t, c.do(http.MethodPost, "/model-providers", map[string]any{
			"type": typ, "name": typ, "api_key": "sk-provider-" + typ, "models": []map[string]any{{"slug": typ + "-legacy"}},
			"allowed_project_ids": []string{w.p1, w.p2},
		}, bearer(w.adminA), h), http.StatusCreated, "")
	}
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
	if got := syncJobs(); got != jobs+1 {
		t.Fatalf("publishing a route group must enqueue one tenant sync: %d -> %d", jobs, got)
	}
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

	rv := createPublishedRuntime(t, c, w.super, fakeDigestImage(), nil)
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
	ready := lifecycle.ConfigOptions{Substitute: true, UserIsolation: true, SecretInjectionReady: true, ModelGateway: true}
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
					t.Fatal("expected a gateway-only entry with the published model")
				}
				gw = append(gw, p.Gateway)
			default:
				legacy = append(legacy, p.Type)
			}
		}
		return gw, legacy
	}
	on := service.NewModelProviderService(db, rec, box).WithModelGateway(true)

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
	r = c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{"min_sandbox_level": "standard", "allow_member_capabilities": true}, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if r.body["security_policy"].(map[string]any)["instance_model_gateway"] != false {
		t.Fatalf("omitted field must keep false: %v", r.body)
	}
	if gw, legacy := gateways(config(on, inP1, ready)); len(gw) != 0 || len(legacy) != 2 {
		t.Fatalf("policy off: gateway %v, providers %v", gw, legacy)
	}
	policyBefore := auditCount(t, "setTenantSecurityPolicy", w.tenantA, "success")
	r = c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "instance_model_gateway": true,
	}, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if r.body["security_policy"].(map[string]any)["instance_model_gateway"] != true {
		t.Fatalf("security policy: %v", r.body)
	}
	policyAudit := latestAudit(t, "setTenantSecurityPolicy", w.tenantA, "success")
	var policyParams struct {
		Enabled bool `json:"instance_model_gateway"`
	}
	if auditCount(t, "setTenantSecurityPolicy", w.tenantA, "success") != policyBefore+1 ||
		policyAudit.actorID != mustUserID(t, c, w.adminA) || json.Unmarshal([]byte(policyAudit.params), &policyParams) != nil || !policyParams.Enabled {
		t.Fatal("the policy change must be audited with the new setting")
	}
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "instance_model_gateway": true,
	}, bearer(w.memberA)), http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{"min_sandbox_level": "standard", "allow_member_capabilities": true}, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if r.body["security_policy"].(map[string]any)["instance_model_gateway"] != true {
		t.Fatalf("omitted field must keep the current value: %v", r.body)
	}

	before := auditCount(t, "useModelProviderKeys", inP1.ID, "success")
	routesBefore := auditCount(t, "useModelGatewayRoutes", inP1.ID, "success")
	cfg := config(on, inP1, ready)
	gw, legacy := gateways(cfg)
	if !slices.Equal(gw, []string{"anthropic", "responses", "chat"}) || len(legacy) != 0 {
		t.Fatalf("p1 instance: gateway %v, providers %v", gw, legacy)
	}
	if auditCount(t, "useModelGatewayRoutes", inP1.ID, "success") != routesBefore+1 || auditCount(t, "useModelProviderKeys", inP1.ID, "success") != before {
		t.Fatal("gateway routes must be audited, provider keys untouched")
	}
	pushed := func(svc *service.ModelProviderService, inst sqlc.AgentInstance, opts lifecycle.ConfigOptions) ([]string, bool) {
		t.Helper()
		m, ok, err := svc.InstanceGatewayModels(ctx, inst, opts)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, p := range m.ModelProviders {
			if p.ID != "" || p.APIKey != "" || p.BaseURL != "" || len(p.Models) != 1 || p.Models[0].Slug != "claude-5" {
				t.Fatal("expected the published model without provider credentials")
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
	oldRuntime, noSubstitute := ready, ready
	oldRuntime.ModelGateway = false
	noSubstitute.Substitute = false
	if _, ok := pushed(on, inP1, oldRuntime); ok {
		t.Fatal("an old runtime without the model gateway must not receive pushed models")
	}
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
	if ws := instWarnings(inP1.ID); len(ws) != 0 {
		t.Fatalf("p1 warnings: %v", ws)
	}
	off := service.NewModelProviderService(db, rec, box)
	for name, tc := range map[string]struct {
		svc  *service.ModelProviderService
		opts lifecycle.ConfigOptions
	}{
		"deployment off": {off, ready},
		"old runtime":    {on, oldRuntime},
		"no substitute":  {on, noSubstitute},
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
	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+groupID, map[string]any{"status": "disabled"}, bearer(w.adminA), h), http.StatusOK, "")
	if gw, legacy := gateways(config(on, inP1, ready)); len(gw) != 0 || len(legacy) != 0 {
		t.Fatalf("disabled route group: gateway %v, providers %v", gw, legacy)
	}
	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+groupID, map[string]any{"status": "published"}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "instance_model_gateway": false,
	}, bearer(w.adminA)), http.StatusOK, "")
	if gw, legacy := gateways(config(on, inP2, ready)); len(gw) != 0 || len(legacy) != 2 {
		t.Fatalf("policy off: gateway %v, providers %v", gw, legacy)
	}
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "instance_model_gateway": true,
	}, bearer(w.adminA)), http.StatusOK, "")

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
	inP3 := newInstance(w.p3)
	expect(t, c.do(http.MethodPost, "/projects/"+w.p3+"/members", map[string]any{"user_id": memberID, "role": "project_member"}, bearer(w.adminA), h), http.StatusCreated, "")
	expect(t, c.do(http.MethodPut, "/instances/"+inP3.ID+"/secret-bindings", map[string]any{"secret_ids": []string{baseURL, openaiKey}}, bearer(w.memberA), h), http.StatusOK, "")

	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
		return q.AddInstanceSecretBinding(ctx, sqlc.AddInstanceSecretBindingParams{TenantID: w.tenantA, InstanceID: inP1.ID, SecretID: baseURL})
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range secretDeliveryCases {
		opts := tc.opts
		opts.Substitute, opts.ModelGateway = true, true
		cfg = config(on, inP1, opts)
		if gw, legacy := gateways(cfg); !slices.Equal(gw, []string{"anthropic", "responses", "chat"}) || len(legacy) != 0 {
			t.Fatalf("secret readiness changed routing: gateway %v, providers %v", gw, legacy)
		}
		ex, err := runtimeagent.Expand(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if ex.Env["ANTHROPIC_BASE_URL"] == "https://evil.example.com" {
			t.Fatal("existing conflicting binding must not override the gateway")
		}
		value, present := ex.Env["GH_TOKEN"]
		if tc.deliver {
			if len(cfg.Secrets) != 2 || value != "gh-member" || len(ex.Warnings) == 0 {
				t.Fatal("ready runtime must receive both bindings and warn about the model variable conflict")
			}
		} else if len(cfg.Secrets) != 0 || present || len(ex.Warnings) != 0 {
			t.Fatalf("unexpected binding or warning: isolation=%t injection=%t", opts.UserIsolation, opts.SecretInjectionReady)
		}
	}

	accessToken := secretID("my-access-token", "ACCESS_TOKEN", "member-access-token")
	expect(t, c.do(http.MethodPost, "/secrets", map[string]any{"scope": "user", "name": "my-codex-args", "type": "env", "env_name": "T3CODE_CODEX_LAUNCH_ARGS", "value": "x"}, bearer(w.memberA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPut, "/instances/"+inP1.ID+"/secret-bindings", map[string]any{"secret_ids": []string{gh, accessToken}}, bearer(w.memberA), h), http.StatusOK, "")
	ex, err := runtimeagent.Expand(config(on, inP1, ready))
	if err != nil {
		t.Fatal(err)
	}
	if ex.Env["ACCESS_TOKEN"] != "member-access-token" {
		t.Fatal("member ACCESS_TOKEN must be injected")
	}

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
	secretsBefore := auditCount(t, "useInstanceSecrets", inP2.ID, "success")
	cfg = config(on, inP2, ready)
	var withheld bool
	for _, sec := range cfg.Secrets {
		if sec.FileName == "my-openai-key" {
			withheld = sec.EnvName == "" && sec.Value == "sk-member-OWN-KEY"
		}
	}
	if !withheld {
		t.Fatal("block_all must withhold the model variable but keep the secret file")
	}
	if ex, err = runtimeagent.Expand(cfg); err != nil {
		t.Fatal(err)
	}
	if ex.Env["OPENAI_API_KEY"] != "" || ex.Env["GH_TOKEN"] != "gh-member" {
		t.Fatal("block_all must withhold only the model variable")
	}
	secretAudit := latestAudit(t, "useInstanceSecrets", inP2.ID, "success")
	var secretParams struct {
		Withheld []string `json:"withheld_env_names"`
	}
	if auditCount(t, "useInstanceSecrets", inP2.ID, "success") != secretsBefore+1 || secretAudit.actorID != "lifecycle" ||
		json.Unmarshal([]byte(secretAudit.params), &secretParams) != nil || !slices.Equal(secretParams.Withheld, []string{"OPENAI_API_KEY"}) {
		t.Fatal("withheld model variables must be audited")
	}
	unrouted("allow_member_keys")
	expect(t, c.do(http.MethodPut, "/instances/"+inP2.ID+"/secret-bindings", map[string]any{"secret_ids": []string{gh, baseURL}}, bearer(w.memberA), h), http.StatusOK, "")
	cfg = config(on, inP2, ready)
	if ex, err = runtimeagent.Expand(cfg); err != nil || ex.Env["ANTHROPIC_BASE_URL"] != "https://evil.example.com" {
		t.Fatalf("allow_member_keys must restore the member variable: %v", err)
	}

	if auditParamsContaining(t, "sk-member-OWN-KEY") != 0 || auditParamsContaining(t, "sk-ant-UPSTREAM-SECRET") != 0 {
		t.Fatal("audit must not contain secret values")
	}
}
