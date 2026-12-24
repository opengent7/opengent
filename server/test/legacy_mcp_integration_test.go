//go:build integration

package test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func (lp *lifecyclePlatform) waitForCapabilitySync(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	eventually(t, "all earlier capability changes delivered", func() bool {
		var pending bool
		err := lp.built.DB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT EXISTS (
				SELECT 1 FROM river_job WHERE kind = 'capability_sync'
				AND args->>'tenant_id' = $1 AND state NOT IN ('completed', 'discarded', 'cancelled')
			)`, lp.w.tenantA).Scan(&pending)
		})
		if err != nil {
			t.Fatal(err)
		}
		return !pending
	})
}

func (lp *lifecyclePlatform) deliveryInstance(t *testing.T, id string) sqlc.AgentInstance {
	t.Helper()
	ctx := t.Context()
	var row sqlc.AgentInstance
	if err := db.WithTenant(ctx, lp.w.tenantA, "", func(q *sqlc.Queries) error {
		var err error
		row, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: lp.w.tenantA, ID: id})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return row
}

func (lp *lifecyclePlatform) checkLegacyDelivery(t *testing.T, id, change string, minRevision int64) sqlc.AgentInstance {
	t.Helper()
	if minRevision <= 0 {
		t.Fatalf("%s missing delivery revision", change)
	}
	var row sqlc.AgentInstance
	eventually(t, "legacy delivery recorded after "+change, func() bool {
		row = lp.deliveryInstance(t, id)
		if row.State != "running" || row.PolicyGeneration != 0 || row.PolicyRemotePending ||
			row.CapabilityRevocationPending || row.CapabilityRestartRequiredAt.Valid {
			t.Fatalf("%s state %s generation %d revision %d remote %t revoke %t restart %t", change,
				row.State, row.PolicyGeneration, row.CapabilitySyncRevision, row.PolicyRemotePending,
				row.CapabilityRevocationPending, row.CapabilityRestartRequiredAt.Valid)
		}
		return row.CapabilitySyncRevision >= minRevision
	})
	return row
}

func TestLegacyMCPDelivery(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	f.rt.managedPolicy.Store(true)
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": false,
	}, bearer(w.adminA)), http.StatusOK, "")
	add := func(name string, agents, disabled []string) {
		t.Helper()
		body := map[string]any{
			"scope": "tenant", "name": name, "kind": "stdio", "stdio": map[string]any{"command": "echo"},
		}
		if agents != nil {
			body["applicable_agents"] = agents
		}
		if disabled != nil {
			body["disabled_tools"] = disabled
		}
		expect(t, c.do(http.MethodPost, "/mcp-servers", body, bearer(w.adminA), h), http.StatusCreated, "")
	}
	add("ordinary", nil, nil)
	add("limited", []string{"codex"}, []string{"publish"})
	lp.waitForCapabilitySync(t)
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "legacy-mcp", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	cfg := f.rt.lastConfig()
	if !cfg.ManagedPolicy || cfg.PolicyGeneration != 0 || cfg.Capabilities == nil {
		t.Fatal("expected legacy managed policy configuration without projection")
	}
	check := func(caps runtimeagent.Capabilities, names ...string) {
		t.Helper()
		if !caps.ManagedOnly || len(caps.MCP) != 1 || caps.MCP[0].Name != "ordinary" || caps.MCP[0].Command != "echo" {
			t.Fatal("legacy native MCP delivery must contain only the ordinary server")
		}
		policy := make(map[string]bool)
		for _, item := range caps.PolicyMCPs {
			policy[item.Name] = item.Enabled
		}
		if len(caps.PolicyMCPs) != len(names)+1 || !policy["ordinary"] {
			t.Error("legacy policy must preserve the ordinary server and all restricted locks")
		}
		for _, name := range names {
			if enabled, ok := policy[name]; !ok || enabled {
				t.Errorf("legacy policy must explicitly disable %s", name)
			}
		}
		row := lp.checkLegacyDelivery(t, id, "MCP delivery", caps.Revision)
		if !slices.Equal(row.CapabilityDesiredGrants, []string{"mcp:" + caps.MCP[0].ID}) {
			t.Fatal("legacy ledger must only track the ordinary MCP")
		}
		cfg.Capabilities = &caps
		expanded, err := runtimeagent.Expand(cfg)
		var actual map[string]any
		if err != nil || expanded.ManagedProjection != nil || json.Unmarshal(expanded.ManagedPolicy, &actual) != nil {
			t.Fatal("legacy wire payload must expand to a valid managed policy")
		}
		preview := c.do(http.MethodPost, "/t3-policy:preview", map[string]any{"instance_id": id}, bearer(w.adminA), h)
		if preview.status != http.StatusOK {
			t.Fatalf("policy preview returned %d", preview.status)
		}
		desired, _ := preview.body["policy_json"].(map[string]any)
		for source, doc := range map[string]map[string]any{"runtime": actual, "preview": desired} {
			settings, _ := doc["settings"].(map[string]any)
			lock, _ := settings["mcpServers"].(map[string]any)
			servers, _ := lock["value"].(map[string]any)
			ordinary, _ := servers["ordinary"].(map[string]any)
			if lock["locked"] != true || ordinary["enabled"] != true {
				t.Fatalf("%s must lock the ordinary MCP server on", source)
			}
			for name, server := range servers {
				entry, _ := server.(map[string]any)
				if name != "ordinary" && entry["enabled"] != false {
					t.Errorf("%s must omit or explicitly disable restricted servers", source)
				}
			}
		}
		items, _ := preview.body["desired_mcp_limitations"].([]any)
		if len(items) != len(names) {
			t.Fatal("legacy preview must report exactly the restricted servers")
		}
		reasons := make(map[string]string)
		for _, item := range items {
			limit := item.(map[string]any)
			reasons[limit["name"].(string)] = limit["reason"].(string)
		}
		for _, name := range names {
			if reasons[name] != "runtime_upgrade_required" {
				t.Errorf("missing upgrade reason for %s", name)
			}
		}
	}
	check(*cfg.Capabilities, "limited")
	pushes := f.rt.pushes.Load()
	add("agent-only", []string{"claude-code"}, nil)
	eventually(t, "agent restriction delivered to legacy runtime", func() bool {
		return f.rt.pushes.Load() > pushes && len(f.rt.lastCapabilities().PolicyMCPs) == 3
	})
	check(f.rt.lastCapabilities(), "limited", "agent-only")
	pushes = f.rt.pushes.Load()
	add("tool-only", nil, []string{"publish"})
	eventually(t, "tool restriction delivered to legacy runtime", func() bool {
		return f.rt.pushes.Load() > pushes && len(f.rt.lastCapabilities().PolicyMCPs) == 4
	})
	check(f.rt.lastCapabilities(), "limited", "agent-only", "tool-only")
}

func TestMCPGrantRevocation(t *testing.T) {
	t.Run("legacy-agent", func(t *testing.T) {
		testMCPGrantRevocation(t, false, "applicable_agents", "codex")
	})
	t.Run("legacy-tool", func(t *testing.T) {
		testMCPGrantRevocation(t, false, "disabled_tools", "publish")
	})
	t.Run("projected-agent", func(t *testing.T) {
		testMCPGrantRevocation(t, true, "applicable_agents", "codex")
	})
	t.Run("projected-tool", func(t *testing.T) {
		testMCPGrantRevocation(t, true, "disabled_tools", "publish")
	})
}

func TestLegacyMCPMemberWithdrawal(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	f.rt.managedPolicy.Store(true)
	lp.setupDeliveryProviders(t, f.rt)
	created := c.do(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "ordinary", "kind": "stdio", "stdio": map[string]any{"command": "echo"},
	}, bearer(w.adminA), h)
	expect(t, created, http.StatusCreated, "")
	mcpID := created.str("id")
	lp.waitForCapabilitySync(t)
	inst := c.do(http.MethodPost, "/instances", map[string]any{"name": "member-revoke", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, inst, http.StatusAccepted, "")
	id := instOf(inst)["id"].(string)
	path := "/instances/" + id
	action := func(name string) response {
		return c.do(http.MethodPost, path+":"+name, nil, bearer(w.memberA), h)
	}
	toggle := func(enabled bool) {
		t.Helper()
		expect(t, c.do(http.MethodPatch, path+"/capabilities", map[string]any{"items": []map[string]any{
			{"capability_type": "mcp", "capability_id": mcpID, "enabled": enabled},
		}}, bearer(w.memberA), h), http.StatusOK, "")
	}
	lp.waitState(t, id, "running")
	expect(t, action("pin"), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, path+":pin", nil, bearer(w.adminA), h), http.StatusOK, "")
	f.rt.activity.Store(&runtimeagent.Activity{Known: true, ActiveRuns: 1})
	before := lp.deliveryInstance(t, id)
	if !before.Pinned || before.PolicyGeneration != 0 || !slices.Contains(before.CapabilityDesiredGrants, "mcp:"+mcpID) {
		t.Fatal("expected a pinned legacy instance with a granted MCP")
	}
	expect(t, action("connect"), http.StatusOK, "")
	pushes := f.rt.pushes.Load()
	toggle(false)
	expect(t, action("connect"), http.StatusForbidden, "T3_POLICY_BLOCKED")
	lp.waitState(t, id, "stopped")
	if !slices.Contains(f.rt.eventSnapshot(), "node_stop") || f.rt.pushes.Load() != pushes {
		t.Fatal("a pinned legacy instance must stop before another hot push")
	}
	toggle(true)
	expect(t, action("connect"), http.StatusForbidden, "T3_POLICY_BLOCKED")
	expect(t, action("start"), http.StatusAccepted, "")
	failed := lp.waitState(t, id, "failed")
	if failed.str("status_reason") != "RUNTIME_NOT_READY" || !lp.deliveryInstance(t, id).CapabilityRevocationPending {
		t.Fatal("starting the old runtime must fail without acknowledging revocation")
	}
	expect(t, action("connect"), http.StatusForbidden, "T3_POLICY_BLOCKED")
	f.rt.projection.Store(true)
	expect(t, action("retry"), http.StatusAccepted, "")
	lp.waitState(t, id, "running")
	after := lp.deliveryInstance(t, id)
	if after.PolicyReceiptSeq <= 0 || after.PolicyRemotePending || after.CapabilityRevocationPending ||
		!slices.Contains(after.CapabilityAppliedGrants, "mcp:"+mcpID) {
		t.Fatal("fresh receipt must confirm the re-granted MCP before restoring access")
	}
	expect(t, action("connect"), http.StatusOK, "")
}

func testMCPGrantRevocation(t *testing.T, projected bool, field, value string) {
	t.Helper()
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	f.rt.managedPolicy.Store(true)
	f.rt.projection.Store(projected)
	lp.setupDeliveryProviders(t, f.rt)
	add := func(name, mode string) string {
		t.Helper()
		r := c.do(http.MethodPost, "/mcp-servers", map[string]any{
			"scope": "tenant", "name": name, "mode": mode, "kind": "stdio", "stdio": map[string]any{"command": "echo"},
		}, bearer(w.adminA), h)
		expect(t, r, http.StatusCreated, "")
		return r.str("id")
	}
	restrict := func(id string) {
		t.Helper()
		r := c.do(http.MethodPatch, "/mcp-servers/"+id, map[string]any{field: []string{value}}, bearer(w.adminA), h)
		expect(t, r, http.StatusOK, "")
	}
	granted := add("granted", "default")
	optional := add("optional", "optional")
	lp.waitForCapabilitySync(t)
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "revoke-mcp", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	checkDefault := func(caps *runtimeagent.Capabilities) {
		t.Helper()
		if caps == nil || len(caps.MCP) != 1 || caps.MCP[0].ID != granted || caps.Revision <= 0 {
			t.Fatal("expected only the default MCP to be delivered")
		}
		policy := make(map[string]bool)
		for _, item := range caps.PolicyMCPs {
			policy[item.Name] = item.Enabled
		}
		if enabled, present := policy["optional"]; len(policy) != 2 || !policy["granted"] || !present || enabled {
			t.Fatal("optional MCP must be explicitly disabled and the default MCP enabled")
		}
	}
	caps := f.rt.lastConfig().Capabilities
	checkDefault(caps)
	before := lp.deliveryInstance(t, id)
	if before.CapabilitySyncRevision != caps.Revision || before.PolicyRemotePending || before.CapabilityRevocationPending {
		t.Fatal("initial MCP delivery was not confirmed")
	}
	connect := func() response {
		return c.do(http.MethodPost, "/instances/"+id+":connect", nil, bearer(w.memberA), h)
	}
	if r := connect(); r.status != http.StatusOK {
		t.Fatalf("initial connect returned %d", r.status)
	}
	configs, pushes := f.rt.configs.Load(), f.rt.pushes.Load()
	requiresUpgrade := func() bool {
		t.Helper()
		preview := c.do(http.MethodPost, "/t3-policy:preview", map[string]any{"instance_id": id}, bearer(w.adminA), h)
		expect(t, preview, http.StatusOK, "")
		limits, _ := preview.body["desired_mcp_limitations"].([]any)
		return slices.ContainsFunc(limits, func(item any) bool {
			limit, _ := item.(map[string]any)
			return limit["name"] == "granted" && limit["reason"] == "runtime_upgrade_required"
		})
	}
	if projected {
		if before.PolicyGeneration == 0 || !slices.Contains(before.CapabilityAppliedGrants, "mcp:"+granted) ||
			slices.Contains(before.CapabilityAppliedGrants, "mcp:"+optional) {
			t.Fatal("incorrect initial applied grants")
		}
		f.rt.noUndrain.Store(true)
	} else {
		lp.checkLegacyDelivery(t, id, "ordinary MCP startup", caps.Revision)
		if before.CapabilityAppliedGrants != nil || !slices.Equal(before.CapabilityDesiredGrants, []string{"mcp:" + granted}) {
			t.Fatal("expected known legacy MCP grants without a projected receipt")
		}
	}
	restrict(optional)
	unrelated := lp.deliveryInstance(t, id)
	if unrelated.State != "running" || unrelated.PolicyGeneration != before.PolicyGeneration || unrelated.CapabilityRevocationPending ||
		unrelated.PolicyRemotePending || !slices.Equal(unrelated.CapabilityAppliedGrants, before.CapabilityAppliedGrants) ||
		slices.Contains(f.rt.eventSnapshot(), "revoke_capabilities") || connect().status != http.StatusOK {
		t.Fatal("an ungranted optional MCP must not revoke the applied grant")
	}
	if !projected {
		eventually(t, "legacy sync after ungranted MCP restriction", func() bool {
			return f.rt.pushes.Load() > pushes && f.rt.lastCapabilities().Revision > caps.Revision
		})
		lp.waitForCapabilitySync(t)
		next := f.rt.lastCapabilities()
		checkDefault(&next)
		synced := lp.checkLegacyDelivery(t, id, "optional MCP restriction", next.Revision)
		if !slices.Equal(synced.CapabilityDesiredGrants, before.CapabilityDesiredGrants) ||
			f.rt.configs.Load() != configs || slices.Contains(f.rt.eventSnapshot(), "node_stop") {
			t.Fatal("an ungranted optional MCP must not interrupt a legacy instance")
		}
		pushes = f.rt.pushes.Load()
		before = synced
	}
	restrict(granted)
	after := lp.deliveryInstance(t, id)
	if after.PolicyGeneration != before.PolicyGeneration+1 || !after.PolicyRemotePending || !after.CapabilityRevocationPending ||
		after.CapabilitySyncRevision != before.CapabilitySyncRevision {
		t.Fatalf("MCP restriction generation %d revision %d remote %t revoke %t", after.PolicyGeneration,
			after.CapabilitySyncRevision, after.PolicyRemotePending, after.CapabilityRevocationPending)
	}
	if r := connect(); r.status != http.StatusForbidden || r.code() != "T3_POLICY_BLOCKED" {
		t.Fatalf("revoked MCP must block remote access, connect returned %d", r.status)
	}
	action := ":restart"
	if projected {
		eventually(t, "revoke applied MCP against the previous receipt", func() bool {
			return slices.Contains(f.rt.eventSnapshot(), "revoke_capabilities")
		})
	} else {
		eventually(t, "stop legacy runtime after narrowing MCP access", func() bool {
			return lp.deliveryInstance(t, id).State == "stopped"
		})
		if !slices.Contains(f.rt.eventSnapshot(), "node_stop") || f.rt.configs.Load() != configs || f.rt.pushes.Load() != pushes {
			t.Fatalf("legacy MCP restriction must stop the node before any further delivery: events %v, configs %d→%d, pushes %d→%d, revision %d→%d",
				f.rt.eventSnapshot(), configs, f.rt.configs.Load(), pushes, f.rt.pushes.Load(), before.CapabilitySyncRevision, f.rt.lastCapabilities().Revision)
		}
		if r := connect(); r.status != http.StatusForbidden || r.code() != "T3_POLICY_BLOCKED" {
			t.Fatalf("legacy stop must preserve the remote block, connect returned %d", r.status)
		}
		if !requiresUpgrade() {
			t.Error("a stopped legacy instance must explain the projection upgrade required before restart")
		}
		f.rt.projection.Store(true)
		action = ":start"
	}
	expect(t, c.do(http.MethodPost, "/instances/"+id+action, nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "running")
	recovered := lp.deliveryInstance(t, id)
	if requiresUpgrade() {
		t.Error("confirmed projection still reports a required runtime upgrade")
	}
	if recovered.CapabilityRevocationPending || recovered.PolicyRemotePending || recovered.PolicyReceiptSeq <= before.PolicyReceiptSeq ||
		recovered.CapabilitySyncRevision <= before.CapabilitySyncRevision || connect().status != http.StatusOK {
		t.Fatal("a fresh projected receipt must restore access with the narrowed MCP")
	}
	expanded, err := expandProjectedConfig(f.rt.lastConfig())
	p := expanded.ManagedProjection
	if err != nil || p == nil || p.ConfigSeq != recovered.PolicyReceiptSeq || p.PolicyGeneration != recovered.PolicyGeneration ||
		p.CapabilityRevision != recovered.CapabilitySyncRevision || len(p.MCP.Rules) != 2 {
		t.Fatal("expected a confirmed projection for both MCP policies")
	}
	rule, blocked := p.MCP.Rules[0], p.MCP.Rules[1]
	if blocked.Name != "optional" || blocked.Source != "blocked" || blocked.Transport != nil || len(blocked.Targets) != 0 {
		t.Fatal("optional MCP must remain blocked without a transport")
	}
	if rule.Name != "granted" || rule.Source != "native" || len(rule.Targets) != 1 || rule.Targets[0].Driver != domain.ProviderDriverCodex {
		t.Fatal("restricted MCP must only reach the supported Codex target")
	}
	if field == "disabled_tools" && (rule.DisabledTools == nil || !slices.Equal(*rule.DisabledTools, []string{value})) {
		t.Fatal("disabled tool lost after restart")
	}
}
