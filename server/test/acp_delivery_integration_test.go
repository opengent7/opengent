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
	for _, policy := range []string{"keep", "follow_latest"} {
		t.Run(policy, func(t *testing.T) { testACPAgentInstanceConfig(t, policy) })
	}
}

func testACPAgentInstanceConfig(t *testing.T, policy string) {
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
	expect(t, c.do(http.MethodPatch, "/tenant-agents/qwen-code", map[string]any{"enabled": true, "pinned_version": ver, "upgrade_policy": policy}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "instance_model_gateway": false,
	}, bearer(w.adminA)), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/model-providers", map[string]any{
		"type": "openai", "name": "qwen", "api_key": "sk-qwen-0001", "base_url": "https://dashscope.example.com/compatible-mode/v1",
		"models": []map[string]any{{"slug": "qwen3-coder-plus"}},
	}, bearer(w.adminA), h), http.StatusCreated, "")

	const path = "/agents/qwen-code"
	q := db.Queries()
	agent, err := q.GetAgentDefinition(ctx, "qwen-code")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, restoreErr := q.UpdateAgentDefinition(ctx, sqlc.UpdateAgentDefinitionParams{ID: agent.ID, VersionPolicy: agent.VersionPolicy})
		require.NoError(t, restoreErr)
	})
	_, err = q.UpdateAgentDefinition(ctx, sqlc.UpdateAgentDefinitionParams{
		ID: agent.ID, VersionPolicy: []byte(`{"range":"<91.0.0","auto_publish":"invalid"}`),
	})
	require.NoError(t, err)
	read := c.do(http.MethodGet, path, nil, bearer(w.super))
	expect(t, read, http.StatusOK, "")
	require.Equal(t, []any{"auto_publish"}, read.body["invalid_policy_fields"])
	require.Equal(t, "<91.0.0", read.body["version_policy"].(map[string]any)["range"])
	expect(t, c.do(http.MethodPatch, path, map[string]any{
		"version_policy": map[string]any{"auto_publish": "off"},
	}, bearer(w.super)), http.StatusOK, "")
	read = c.do(http.MethodGet, path, nil, bearer(w.super))
	expect(t, read, http.StatusOK, "")
	require.NotContains(t, read.body, "invalid_policy_fields")
	require.Equal(t, "<91.0.0", read.body["version_policy"].(map[string]any)["range"])
	preview := c.do(http.MethodGet, path+"/resolution-preview", nil, bearer(w.super))
	expect(t, preview, http.StatusOK, "")
	require.Equal(t, "<91.0.0", preview.str("platform_range"))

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
	instanceAgents := func(target sqlc.AgentInstance, providerTypes []string) ([]adapter.ACPAgent, error) {
		providers := make([]adapter.ModelProvider, 0, len(providerTypes))
		for _, typ := range providerTypes {
			providers = append(providers, adapter.ModelProvider{Type: typ})
		}
		return svc.InstanceAgentsForConfig(ctx, target, runtimeagent.ConfigRequest{ModelProviders: providers})
	}
	old := inst
	old.RuntimeVersionID = rvOld
	setRunning := func(runtimeID string) {
		t.Helper()
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE agent_instances SET sandbox_runtime_version_id=$3 WHERE tenant_id=$1 AND id=$2`, w.tenantA, instID, runtimeID)
			return err
		}))
	}
	t.Run("blocked running runtime", func(t *testing.T) {
		blocked := newRuntime([]string{"acp:qwen-code"})
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE runtime_versions SET status='blocked',blocked_reason='test' WHERE id=$1`, blocked)
			return err
		}))
		setRunning(blocked)
		defer setRunning(rvACP)
		agents, err := instanceAgents(inst, []string{"openai"})
		require.NoError(t, err)
		require.Empty(t, agents)
	})
	cases := []struct {
		name      string
		inst      sqlc.AgentInstance
		providers []string
		want      int
		warning   string
	}{
		{name: "stale caller uses running version", inst: old, providers: []string{"openai"}, want: 1},
		{name: "delivered", inst: inst, providers: []string{"anthropic", "openai"}, want: 1},
		{name: "runtime without acp:qwen-code", inst: inst, providers: []string{"openai"}},
		{name: "openai provider not delivered to this project", inst: inst, providers: []string{"anthropic"}, warning: "model_provider_missing"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "runtime without acp:qwen-code" {
				setRunning(rvOld)
				defer setRunning(rvACP)
			}
			before := len(warnings())
			got, err := instanceAgents(tc.inst, tc.providers)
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

	t.Run("custom image evidence", func(t *testing.T) {
		fixture := imageFixture{t: t, lp: lp}
		imageID := fixture.createImage("acp-custom")
		buildID, ref := fixture.seedBuild(imageID, 1, rvACP)
		proofID := fixture.recordPass(buildID, rvACP)
		fixture.exec(`UPDATE agent_instances SET image=$1, sandbox_image=$1, custom_image_id=$2, custom_image_build_id=$3
			WHERE tenant_id=$4 AND id=$5`, ref, imageID, buildID, w.tenantA, instID)
		defer fixture.exec(`UPDATE agent_instances SET image=$1, sandbox_image=$2, custom_image_id=NULL, custom_image_build_id=NULL
			WHERE tenant_id=$3 AND id=$4`, inst.Image, inst.SandboxImage, w.tenantA, instID)
		check := func(want int) {
			t.Helper()
			agents, err := svc.InstanceAgentsForConfig(ctx, inst, cfg)
			require.NoError(t, err)
			require.Len(t, agents, want)
		}
		check(1)
		fixture.exec(`UPDATE custom_images SET allowed_project_ids=ARRAY[$1]::text[] WHERE id=$2`, ids.New(ids.Project), imageID)
		check(1)
		fixture.exec(`UPDATE custom_images SET status='deprecated', allowed_project_ids='{}' WHERE id=$1`, imageID)
		check(1)
		t.Run("paused sandbox retains custom image", func(t *testing.T) {
			defer fixture.exec(`UPDATE agent_instances SET image=$1, custom_image_id=$2, custom_image_build_id=$3,
				runtime_version_id=$4, sandbox_runtime_version_id=$4 WHERE tenant_id=$5 AND id=$6`, ref, imageID, buildID, rvACP, w.tenantA, instID)
			fixture.exec(`UPDATE agent_instances SET image=$1, custom_image_id=NULL, custom_image_build_id=NULL,
				runtime_version_id=$2, sandbox_runtime_version_id=$3 WHERE tenant_id=$4 AND id=$5`, fakeDigestImage(), rvOld, rvACP, w.tenantA, instID)
			agents, err := svc.InstanceAgentsForConfig(ctx, inst, cfg)
			require.NoError(t, err)
			require.Len(t, agents, 1)
			require.Equal(t, ver, agents[0].Version)
			require.NoError(t, db.WithTenant(ctx, w.tenantA, "", func(q *sqlc.Queries) error {
				count, err := q.CountCustomImageInstances(ctx, sqlc.CountCustomImageInstancesParams{TenantID: w.tenantA, CustomImageID: imageID})
				require.Positive(t, count)
				return err
			}))
			rescan, _ := fixture.seedBuild(imageID, 1, rvACP)
			fixture.exec(`UPDATE custom_image_builds SET image_ref=$1, verification_id=$2 WHERE id=$3`, ref, proofID, rescan)
			check(1)
			fixture.exec(`UPDATE custom_image_builds SET base_image_ref=$1 WHERE id=$2`, fakeDigestImage(), rescan)
			check(0)
			fixture.exec(`UPDATE custom_image_builds SET status='rejected' WHERE id=$1`, rescan)
			check(1)
			fixture.exec(`UPDATE runtime_versions SET metadata_revision=metadata_revision+1 WHERE id=$1`, rvACP)
			agents, err = svc.InstanceAgentsForConfig(ctx, inst, cfg)
			require.NoError(t, err)
			require.Empty(t, agents)
			fixture.exec(`UPDATE runtime_verifications SET metadata_revision=metadata_revision+1 WHERE id=$1`, proofID)
		})
		fixture.exec(`UPDATE runtime_versions SET metadata_revision=metadata_revision+1 WHERE id=$1`, rvACP)
		check(0)
		fixture.exec(`UPDATE custom_image_builds SET status='verifying',verification_status='running' WHERE id=$1`, buildID)
		fixture.exec(`UPDATE runtime_verifications SET status='running',instance_id=$1 WHERE id=$2`, instID, proofID)
		check(0)
		fixture.exec(`UPDATE runtime_verifications SET metadata_revision=metadata_revision+1,instance_id=$1 WHERE id=$2`, ids.New(ids.Instance), proofID)
		check(0)
		fixture.exec(`UPDATE runtime_verifications SET instance_id=$1 WHERE id=$2`, instID, proofID)
		check(1)
		fixture.exec(`UPDATE runtime_verifications SET status='passed',instance_id=NULL WHERE id=$1`, proofID)
		fixture.exec(`UPDATE custom_image_builds SET status='succeeded',verification_status='passed' WHERE id=$1`, buildID)
		check(1)
	})

	other := inst
	other.TenantID, other.ProjectID, other.ID = w.tenantB, "prj_other", ids.New(ids.Instance)
	got, err := instanceAgents(other, []string{"openai"})
	require.NoError(t, err)
	require.Empty(t, got)

	expect(t, c.do(http.MethodPatch, "/tenant-agents/qwen-code", map[string]any{"enabled": false}, bearer(w.adminA), h), http.StatusOK, "")
	before := len(warnings())
	got, err = instanceAgents(inst, []string{"openai"})
	require.NoError(t, err)
	require.Empty(t, got)
	require.Len(t, warnings(), before)
	require.Empty(t, presetDomains())
	var retained bool
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT resolved_agent_versions ? 'qwen-code' FROM agent_instances WHERE tenant_id=$1 AND id=$2`, w.tenantA, instID).Scan(&retained)
	}))
	require.False(t, retained)

	expect(t, c.do(http.MethodPatch, "/tenant-agents/qwen-code", map[string]any{"enabled": true}, bearer(w.adminA), h), http.StatusOK, "")
	checkRecord := func(want string, changesExpected int) {
		t.Helper()
		var recorded string
		var audits int
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT coalesce(resolved_agent_versions->>'qwen-code',''),
            (SELECT count(*) FROM audit_logs WHERE tenant_id=$1 AND resource_id=$2 AND action='agent_version_changed')
            FROM agent_instances WHERE tenant_id=$1 AND id=$2`, w.tenantA, instID).Scan(&recorded, &audits)
		}))
		require.Equal(t, want, recorded)
		require.Equal(t, changesExpected, audits)
	}
	checkMissingChat := func(want string) {
		t.Helper()
		agents, err := svc.InstanceAgentsForConfig(ctx, inst, runtimeagent.ConfigRequest{ModelGatewayOnly: true, ModelProviders: []adapter.ModelProvider{gwResponses}})
		require.NoError(t, err)
		require.Empty(t, agents)
		checkRecord(want, 0)
	}
	checkMissingChat("")
	restored, err := instanceAgents(inst, []string{"openai"})
	require.NoError(t, err)
	require.Len(t, restored, 1)
	require.Equal(t, ver, restored[0].Version)
	fallback := strings.ReplaceAll(uniqueSlug("0.26"), "-", ".")
	expect(t, c.do(http.MethodPost, base, map[string]any{"version": fallback, "packages": map[string]any{
		"npm": "@qwen-code/qwen-code@" + fallback, "integrity": integrity,
	}}, bearer(w.super)), http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, base+"/"+fallback+":verify", nil, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, base+"/"+fallback+":publish", map[string]any{"channel": "stable"}, bearer(w.super)), http.StatusOK, "")
	checkBlocked := func(block, want string, changesExpected int) {
		t.Helper()
		expect(t, c.do(http.MethodPost, base+"/"+block+":block", map[string]any{"reason": "test"}, bearer(w.super)), http.StatusOK, "")
		catalog := c.do(http.MethodGet, "/tenant-agents", nil, bearer(w.adminA), h)
		expect(t, catalog, http.StatusOK, "")
		var entry map[string]any
		for _, item := range catalog.body["items"].([]any) {
			if row := item.(map[string]any); row["agent_key"] == "qwen-code" {
				entry = row
			}
		}
		require.NotNil(t, entry)
		require.Equal(t, ver, entry["pinned_version"])
		if want == "" {
			require.Nil(t, entry["effective_version"])
			require.Empty(t, presetDomains())
		} else {
			checkMissingChat(block)
			require.Equal(t, want, entry["effective_version"])
			require.Equal(t, []string{"registry.npmjs.org"}, presetDomains())
		}
		for range 2 {
			agents, err := instanceAgents(inst, []string{"openai"})
			require.NoError(t, err)
			if want == "" {
				require.Empty(t, agents)
			} else {
				require.Len(t, agents, 1)
				require.Equal(t, want, agents[0].Version)
			}
		}
		checkRecord(want, changesExpected)
		ws = warnings()
		changes := 0
		for _, warning := range ws {
			if warning["code"] == "agent_version_changed" {
				changes++
			}
		}
		require.Equal(t, changesExpected, changes)
	}
	checkBlocked(ver, fallback, 1)
	checkBlocked(fallback, "", 2)
	require.Equal(t, "no_version", ws[len(ws)-1]["reason"])
	expect(t, c.do(http.MethodPatch, "/tenant-agents/qwen-code", map[string]any{"enabled": false, "pinned_version": ""}, bearer(w.adminA), h), http.StatusOK, "")
}
