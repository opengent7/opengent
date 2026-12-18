//go:build integration

package test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestACPAgentInstanceConfig(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()

	newRuntime := func(features []string) string {
		r := c.do(http.MethodPost, "/runtimes", map[string]any{
			"version": "test-" + ids.New(ids.RuntimeVersion)[4:16], "image": fakeDigestImage(), "t3_version": "test", "features": features,
		}, bearer(w.super))
		expect(t, r, http.StatusCreated, "")
		id := r.str("id")
		expect(t, c.do(http.MethodPost, "/runtimes/"+id+":publish", nil, bearer(w.super)), http.StatusOK, "")
		return id
	}
	expect(t, c.do(http.MethodPost, "/runtimes", map[string]any{
		"version": "test-bad", "image": fakeDigestImage(), "t3_version": "test", "features": []string{"acp:gemini"},
	}, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	rvACP := newRuntime([]string{"acp:qwen-code"})
	rvOld := newRuntime(nil)
	expect(t, c.do(http.MethodPost, "/runtimes/"+rvACP+":set-default", runtimeTestOverride(), bearer(w.super)), http.StatusOK, "")

	ver := strings.ReplaceAll(uniqueSlug("0.25"), "-", ".")
	integrity := "sha512-" + strings.Repeat("Z", 86) + "=="
	base := "/agents/qwen-code/versions"
	expect(t, c.do(http.MethodPost, base, map[string]any{"version": ver, "packages": map[string]any{
		"npm": "@qwen-code/qwen-code@" + ver, "integrity": integrity,
	}}, bearer(w.super)), http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, base+"/"+ver+":verify", nil, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, base+"/"+ver+":publish", map[string]any{"channel": "stable"}, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/tenant-agents/qwen-code", map[string]any{"enabled": true, "pinned_version": ver}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "instance_model_gateway": false,
	}, bearer(w.adminA)), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/model-providers", map[string]any{
		"type": "openai", "name": "qwen", "api_key": "sk-qwen-0001", "base_url": "https://dashscope.example.com/compatible-mode/v1",
		"models": []map[string]any{{"slug": "qwen3-coder-plus"}},
	}, bearer(w.adminA), h), http.StatusCreated, "")

	presetDomains := func() []string {
		r := c.do(http.MethodGet, "/egress-presets", nil, bearer(w.adminA), h)
		expect(t, r, http.StatusOK, "")
		for _, it := range r.body["items"].([]any) {
			p := it.(map[string]any)
			if p["key"] == "agent_packages" {
				var out []string
				for _, d := range p["domains"].([]any) {
					out = append(out, d.(string))
				}
				return out
			}
		}
		t.Fatal("agent_packages preset missing")
		return nil
	}
	require.Equal(t, []string{"registry.npmjs.org"}, presetDomains())

	f, _, _ := lp.setupFakeNode(t)
	f.rt.acpInstallFails.Store(true)
	cr := c.do(http.MethodPost, "/instances", map[string]any{"name": "qwen", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, cr, http.StatusAccepted, "")
	instID := instOf(cr)["id"].(string)
	lp.waitState(t, instID, "running")
	cfg := f.rt.lastConfig()
	require.Len(t, cfg.ACPAgents, 1)
	a := cfg.ACPAgents[0]
	require.Equal(t, "qwen-code", a.Key)
	require.Equal(t, ver, a.Version)
	require.Equal(t, "@qwen-code/qwen-code@"+ver, a.Package.NPM)
	require.Equal(t, integrity, a.Package.Integrity)
	require.Equal(t, "https://registry.npmjs.org/", a.Package.Registry)
	require.Equal(t, "openai", a.ModelProviderType)
	require.Equal(t, "openai", a.AuthMethodID)
	require.Equal(t, "qwen", a.Wrapper)
	require.Equal(t, []string{"--acp"}, a.Args)
	require.True(t, slices.ContainsFunc(cfg.ModelProviders, func(p adapter.ModelProvider) bool { return p.Type == "openai" }))

	var inst sqlc.AgentInstance
	require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		var err error
		inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: w.tenantA, ID: instID})
		return err
	}))
	require.Equal(t, rvACP, inst.RuntimeVersionID)

	warnings := func() []map[string]any {
		var out []map[string]any
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT data FROM instance_events WHERE tenant_id = $1 AND instance_id = $2 AND type = 'instance.warning' AND data->>'agent' = 'qwen-code' ORDER BY seq`, w.tenantA, instID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var raw []byte
				if err := rows.Scan(&raw); err != nil {
					return err
				}
				var m map[string]any
				if err := json.Unmarshal(raw, &m); err != nil {
					return err
				}
				out = append(out, m)
			}
			return rows.Err()
		}))
		return out
	}
	ws := warnings()
	require.Len(t, ws, 1)
	require.Equal(t, "acp_install_failed", ws[0]["code"])
	require.Equal(t, "qwen-code", ws[0]["agent"])
	require.Equal(t, ver, ws[0]["version"])
	require.Equal(t, "integrity mismatch", ws[0]["message"])

	svc := service.NewACPDelivery(db, "", discard)
	old := inst
	old.RuntimeVersionID = rvOld
	cases := []struct {
		name      string
		inst      sqlc.AgentInstance
		providers []string
		want      int
		warning   string
	}{
		{name: "delivered", inst: inst, providers: []string{"anthropic", "openai"}, want: 1},
		{name: "runtime without acp:qwen-code", inst: old, providers: []string{"openai"}},
		{name: "openai provider not delivered to this project", inst: inst, providers: []string{"anthropic"}, warning: "model_provider_missing"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := len(warnings())
			got, err := svc.InstanceAgents(ctx, tc.inst, tc.providers)
			require.NoError(t, err)
			require.Len(t, got, tc.want)
			ws := warnings()
			if tc.warning == "" {
				require.Len(t, ws, before)
				return
			}
			require.Len(t, ws, before+1)
			last := ws[len(ws)-1]
			require.Equal(t, "acp_agent_unavailable", last["code"])
			require.Equal(t, "qwen-code", last["agent"])
			require.Equal(t, tc.warning, last["reason"])
		})
	}

	gwChat := adapter.ModelProvider{Gateway: adapter.GatewayChat, Type: "openai", Models: []adapter.Model{{Slug: "chat-route"}}}
	gwResponses := adapter.ModelProvider{Gateway: adapter.GatewayResponses, Type: "openai", Models: []adapter.Model{{Slug: "codex-route"}}}
	legacyOpenAI := adapter.ModelProvider{ID: "mdp_x", Substitute: true, Type: "openai"}
	for _, tc := range []struct {
		name   string
		cfg    runtimeagent.ConfigRequest
		want   int
		reason string
	}{
		{name: "gateway-only with chat route", cfg: runtimeagent.ConfigRequest{ModelGatewayOnly: true, ModelProviders: []adapter.ModelProvider{gwChat}}, want: 1},
		{name: "gateway-only with responses route only", cfg: runtimeagent.ConfigRequest{ModelGatewayOnly: true, ModelProviders: []adapter.ModelProvider{gwResponses}}, reason: "no_route_group"},
		{name: "gateway-only ignores providers", cfg: runtimeagent.ConfigRequest{ModelGatewayOnly: true, ModelProviders: []adapter.ModelProvider{legacyOpenAI}}, reason: "no_route_group"},
		{name: "gateway unavailable", cfg: runtimeagent.ConfigRequest{ModelGatewayOnly: true, ModelGatewayUnavailable: true}, reason: "gateway_unavailable"},
		{name: "policy off keeps providers", cfg: runtimeagent.ConfigRequest{ModelProviders: []adapter.ModelProvider{legacyOpenAI}}, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(warnings())
			got, err := svc.InstanceAgentsForConfig(ctx, inst, tc.cfg)
			require.NoError(t, err)
			require.Len(t, got, tc.want)
			ws := warnings()
			if tc.reason == "" {
				require.Len(t, ws, before)
				return
			}
			require.Len(t, ws, before+1)
			last := ws[len(ws)-1]
			require.Equal(t, "no_model_route", last["code"])
			require.Equal(t, "qwen-code", last["agent"])
			require.Equal(t, "chat", last["protocol"])
			require.Equal(t, tc.reason, last["reason"])
			require.NotEmpty(t, last["message"])
		})
	}

	other := inst
	other.TenantID, other.ProjectID, other.ID = w.tenantB, "prj_other", ids.New(ids.Instance)
	got, err := svc.InstanceAgents(ctx, other, []string{"openai"})
	require.NoError(t, err)
	require.Empty(t, got)

	expect(t, c.do(http.MethodPatch, "/tenant-agents/qwen-code", map[string]any{"enabled": false}, bearer(w.adminA), h), http.StatusOK, "")
	before := len(warnings())
	got, err = svc.InstanceAgents(ctx, inst, []string{"openai"})
	require.NoError(t, err)
	require.Empty(t, got)
	require.Len(t, warnings(), before)
	require.Empty(t, presetDomains())

	expect(t, c.do(http.MethodPatch, "/tenant-agents/qwen-code", map[string]any{"enabled": true}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, base+"/"+ver+":block", map[string]any{"reason": "test"}, bearer(w.super)), http.StatusOK, "")
	got, err = svc.InstanceAgents(ctx, inst, []string{"openai"})
	require.NoError(t, err)
	require.Empty(t, got)
	ws = warnings()
	require.Equal(t, "no_version", ws[len(ws)-1]["reason"])
	expect(t, c.do(http.MethodPatch, "/tenant-agents/qwen-code", map[string]any{"enabled": false, "pinned_version": ""}, bearer(w.adminA), h), http.StatusOK, "")
}
