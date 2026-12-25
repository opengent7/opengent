package service

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func currentPolicyInstance(t *testing.T) sqlc.AgentInstance {
	t.Helper()
	r := domain.PolicyReceipt{ProjectionVersion: 1, RunOpID: "run_8", BootEpoch: "boot_8", ConfigSeq: 14, PolicyGeneration: 8, CapabilityRevision: 3, NormalizedDigest: strings.Repeat("a", 64), Loaded: true}
	return sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1", OwnerID: "usr_owner", ProjectID: "prj_1", State: "running", RuntimeRunOpID: pgtype.Text{String: r.RunOpID, Valid: true}, T3MigrationObservedRunOpID: r.RunOpID, T3MigrationBootEpoch: r.BootEpoch, T3MigrationConfigSeq: r.ConfigSeq, PolicyReceiptSeq: r.ConfigSeq, PolicyGeneration: r.PolicyGeneration, CapabilitySyncRevision: r.CapabilityRevision, PolicyReceipt: []byte(mustJSON(t, r))}
}

func TestPolicyApplicationReceiptMatrix(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*domain.PolicyReceipt)
		want   string
	}{
		{"ok", func(*domain.PolicyReceipt) {}, "loaded"},
		{"old run", func(r *domain.PolicyReceipt) { r.RunOpID = "older" }, "unknown"},
		{"old boot", func(r *domain.PolicyReceipt) { r.BootEpoch = "earlier" }, "unknown"},
		{"old sequence", func(r *domain.PolicyReceipt) { r.ConfigSeq-- }, "unknown"},
		{"future sequence", func(r *domain.PolicyReceipt) { r.ConfigSeq++ }, "unknown"},
		{"unsupported", func(r *domain.PolicyReceipt) { r.ProjectionVersion++ }, "unknown"},
		{"revision", func(r *domain.PolicyReceipt) { r.CapabilityRevision-- }, "unknown"},
		{"malformed digest", func(r *domain.PolicyReceipt) { r.NormalizedDigest = "abc" }, "unknown"},
		{"upper case", func(r *domain.PolicyReceipt) { r.NormalizedDigest = strings.Repeat("B", 64) }, "unknown"},
		{"not loaded", func(r *domain.PolicyReceipt) { r.Loaded = false }, "pending"},
		{"retryable", func(r *domain.PolicyReceipt) { r.Retryable = true }, "pending"},
		{"partial", func(r *domain.PolicyReceipt) { r.Failures = []string{"reload_failed", "arbitrary details"} }, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := currentPolicyInstance(t)
			var r domain.PolicyReceipt
			if err := json.Unmarshal(inst.PolicyReceipt, &r); err != nil {
				t.Fatal(err)
			}
			tc.change(&r)
			inst.PolicyReceipt = []byte(mustJSON(t, r))
			view := policyApplicationView(inst)
			if view.State != tc.want || strings.Contains(mustJSON(t, view), "arbitrary details") {
				t.Fatalf("state=%s want %s or unsanitized failure", view.State, tc.want)
			}
		})
	}
}

func TestT3PolicyRemoteAndGeneration(t *testing.T) {
	ctx := t3HumanCtx("usr_platform", true, "", "")
	db := newT3PolicyTestDB()
	db.policyTenants = []string{"tnt_1", "tnt_suspended"}
	for _, tenant := range db.policyTenants {
		db.tenantPolicies[tenant] = []byte("{}")
		db.instances[tenant] = sqlc.AgentInstance{TenantID: tenant, ID: tenant, State: "stopped"}
	}
	svc := NewT3PolicyService(&t3PolicyTestStore{db: db}, audit.NewRecorder(clock.Real{}))
	q := sqlc.New(db)
	for i, clients := range [][]string{{"local-browser"}, {"local-browser"}, {"local-browser", "remote"}} {
		if _, err := svc.UpdatePlatformPolicy(ctx, UpdatePlatformT3PolicyInput{AllowedClients: &clients}); err != nil {
			t.Fatal(err)
		}
		for _, id := range db.policyTenants {
			inst := db.instances[id]
			if inst.PolicyGeneration != []int64{1, 1, 2}[i] || !inst.PolicyRemotePending {
				t.Fatalf("wrong generation or pending on step %d", i)
			}
			if err := checkInstanceRemotePolicy(ctx, q, id, true); !hasErrCode(err, errs.CodeT3PolicyBlocked) {
				t.Fatalf("pending remote allowed: %v", err)
			}
			if err := checkInstanceRemotePolicy(ctx, q, id, false); (err == nil) != (i == 2) {
				t.Fatalf("step %d remote eligibility: %v", i, err)
			}
		}
	}
	db.tenantPolicies["tnt_1"] = []byte(`{"allowed_clients":["desktop"]}`)
	if _, err := svc.EffectivePolicyJSON(ctx, "tnt_1"); !hasErrCode(err, errs.CodeT3PolicyBlocked) {
		t.Fatal("encoded unrunnable policy")
	}
	if err := checkInstanceRemotePolicy(ctx, q, "tnt_1", false); !hasErrCode(err, errs.CodeT3PolicyBlocked) {
		t.Fatal("remote accepted empty intersection")
	}
	db.tenantPolicies["tnt_1"] = []byte("{}")
	raw, err := svc.EffectivePolicyJSON(ctx, "tnt_1")
	if err != nil {
		t.Fatal(err)
	}
	eff, err := domain.ParseEffectiveT3Policy(raw)
	if err != nil || !eff.Runnable || !slices.Equal(eff.Clients, []string{"local-browser", "remote"}) {
		t.Fatalf("wire policy differs: %v", err)
	}
}

func TestT3PolicyPreviewMatchesRuntimeAndDegrades(t *testing.T) {
	inst := currentPolicyInstance(t)
	db := newT3PolicyTestDB()
	inst.RuntimeVersionID = "base"
	db.runtimeVersion = sqlc.RuntimeVersion{ID: inst.RuntimeVersionID}
	db.agents = []sqlc.AgentDefinition{{ID: "agt_codex", Key: "codex", Kind: domain.AgentKindBuiltin}}
	db.overrides = []sqlc.RuntimeCliOverride{{
		Driver: domain.ProviderDriverCodex, Version: "1.0.0", Status: domain.CLIOverrideStatusPublished,
		Packages: []byte(mustJSON(t, domain.AgentPackages{NPM: "@openai/codex@1.0.0", Integrity: "sha512-" + strings.Repeat("A", 86) + "=="})),
	}}
	db.tenantPolicies[inst.TenantID] = []byte("{}")
	svc := NewT3PolicyService(&t3PolicyTestStore{db: db}, audit.NewRecorder(clock.Real{}))
	ctx := t3HumanCtx(inst.OwnerID, false, inst.TenantID, authz.Member)
	raw, err := svc.EffectivePolicyJSON(ctx, inst.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	cfg := runtimeagent.ConfigRequest{ManagedPolicy: true, RunOpID: inst.T3MigrationObservedRunOpID, ConfigSeq: 14, PolicyGeneration: 8, TenantT3Policy: raw, ModelGatewayOnly: true, EntryModelEnv: true, ModelBaseURL: domain.DefaultModelProxyBaseURL, Capabilities: &runtimeagent.Capabilities{Revision: 3}, InstalledCLIs: map[string]bool{"codex": true}}
	ex, err := runtimeagent.Expand(cfg)
	if err != nil || ex.ManagedProjection == nil {
		t.Fatalf("runtime expansion: %v", err)
	}
	r := domain.PolicyReceipt{ProjectionVersion: 1, RunOpID: cfg.RunOpID, BootEpoch: inst.T3MigrationBootEpoch, ConfigSeq: 14, PolicyGeneration: 8, CapabilityRevision: 3, NormalizedDigest: ex.ManagedProjection.NormalizedDigest, Loaded: true}
	inst.AppliedManagedPolicyDigest = ex.ManagedPolicyDigest()
	inst.PolicyReceipt = []byte(mustJSON(t, r))
	db.instances[inst.ID] = inst
	status := runtimeagent.StatusResponse{ManagedPolicy: true, RuntimeRunning: true, Ready: true, ConfigApplied: true, PolicyReceipt: &r, AppliedPolicyRunOpID: cfg.RunOpID, DrainRunID: cfg.RunOpID, ObservedRunOpID: cfg.RunOpID, ObservedConfigSeq: 14, OgInitBootEpoch: r.BootEpoch, ManagedPolicyDigest: ex.ManagedPolicyDigest(), Manifest: &domain.RuntimeManifest{Variant: "base"}, CLIOverrides: []runtimeagent.ACPAgentStatus{{Key: "codex", Version: "1.0.0", State: runtimeagent.ACPReady}}, CredentialProxy: runtimeagent.CredentialProxyReady, ProviderHotReload: true, ModelGateway: true}
	var statusErr error
	svc.SetPolicyRuntime(func(context.Context, sqlc.AgentInstance) (runtimeagent.StatusResponse, error) {
		return status, statusErr
	}, true)
	preview := func(want string) TenantT3PolicyPreviewView {
		t.Helper()
		v, err := svc.PreviewTenantPolicy(ctx, PreviewTenantT3PolicyInput{InstanceID: inst.ID})
		if err != nil {
			t.Fatal(err)
		}
		if v.PolicyApplication == nil || v.PolicyApplication.State != want {
			t.Fatalf("application state=%v, want %s", v.PolicyApplication, want)
		}
		if want == "loaded" && (v.RestartRequired || v.EffectiveDigest != ex.ManagedPolicyDigest()) {
			t.Fatal("native digest mismatch")
		}
		return v
	}
	preview("loaded")
	for _, tc := range []struct {
		name              string
		capability, model bool
	}{
		{"capability restart", true, false},
		{"model restart", false, true},
		{"both restarts", true, true},
	} {
		pending := inst
		pending.CapabilityRestartRequiredAt.Valid = tc.capability
		pending.ModelRestartRequiredAt.Valid = tc.model
		db.instances[inst.ID] = pending
		if !preview("pending").RestartRequired {
			t.Errorf("%s: preview omitted restart_required", tc.name)
		}
	}
	inst.CapabilityDesiredRevision = 4
	db.instances[inst.ID] = inst
	if preview("pending").RestartRequired {
		t.Fatal("a pending revision alone should not request a restart")
	}
	inst.CapabilitySyncRevision = inst.CapabilityDesiredRevision
	cfg.Capabilities.Revision = inst.CapabilitySyncRevision
	cfg.ConfigSeq++
	ex, err = runtimeagent.Expand(cfg)
	if err != nil || ex.ManagedProjection == nil {
		t.Fatalf("updated runtime expansion: %v", err)
	}
	inst.T3MigrationConfigSeq = cfg.ConfigSeq
	inst.PolicyReceiptSeq = cfg.ConfigSeq
	status.ObservedConfigSeq = cfg.ConfigSeq
	r.ConfigSeq = cfg.ConfigSeq
	r.CapabilityRevision = inst.CapabilitySyncRevision
	r.NormalizedDigest = ex.ManagedProjection.NormalizedDigest
	inst.PolicyReceipt = []byte(mustJSON(t, r))
	inst.AppliedManagedPolicyDigest = ex.ManagedPolicyDigest()
	db.instances[inst.ID] = inst
	status.ManagedPolicyDigest = inst.AppliedManagedPolicyDigest
	preview("loaded")
	status.DrainRunID = "previous"
	preview("unknown")
	status.DrainRunID = cfg.RunOpID
	status.ManagedPolicy = false
	preview("unknown")
	status.ManagedPolicy = true
	status.PolicyReceipt = nil
	preview("unknown")
	status.PolicyReceipt = &r
	status.ConfigApplied = false
	preview("pending")
	status.ConfigApplied = true
	status.CredentialProxy = runtimeagent.CredentialProxyPending
	preview("unknown")
	status.CredentialProxy = runtimeagent.CredentialProxyReady
	draft := domain.T3RuntimeModeApprovalRequired
	v, err := svc.PreviewTenantPolicy(ctx, PreviewTenantT3PolicyInput{InstanceID: inst.ID, DraftPolicy: &UpdateTenantT3PolicyInput{MaxRuntimeMode: &draft}})
	if err != nil || !v.RestartRequired || v.PolicyApplication.State != "pending" {
		t.Fatalf("draft inherited the loaded state: %v", err)
	}
	r.NormalizedDigest = strings.Repeat("b", 64)
	preview("pending")
	r.Loaded = false
	r.Failures = []string{"projection_load_failed"}
	preview("failed")
	status.ObservedConfigSeq--
	preview("unknown")
	statusErr = errors.New("agent unavailable")
	preview("unknown")
}

func TestT3PolicyProviderProxyParity(t *testing.T) {
	var digest, native string
	for _, base := range []string{domain.DefaultModelProxyBaseURL, "http://127.0.0.1:52192"} {
		cfg := runtimeagent.ConfigRequest{ManagedPolicy: true, RunOpID: "run_8", ConfigSeq: 14, PolicyGeneration: 8, ModelGatewayOnly: true, EntryModelEnv: true, ModelBaseURL: base, ModelProviders: []adapter.ModelProvider{{Gateway: adapter.GatewayAnthropic, Type: "anthropic", BaseURL: base + "/m/anthropic", APIKey: "og-ph-placeholder", Models: []adapter.Model{{Slug: "model-one"}}}}}
		ex, err := runtimeagent.Expand(cfg)
		if err != nil || ex.ManagedProjection == nil {
			t.Fatalf("gateway projection: %v", err)
		}
		if digest != "" && digest != ex.ManagedProjection.NormalizedDigest {
			t.Fatal("loopback address affected provider projection")
		}
		if native != "" && native != ex.ManagedPolicyDigest() {
			t.Fatal("loopback address affected canonical native digest")
		}
		if !strings.Contains(string(ex.ManagedPolicy), base+"/m/anthropic") {
			t.Fatal("canonical address replaced the live native policy address")
		}
		native = ex.ManagedPolicyDigest()
		digest = ex.ManagedProjection.NormalizedDigest
	}
}

func TestT3PolicyRuntimeVariantAndLegacyCredentials(t *testing.T) {
	inst := currentPolicyInstance(t)
	inst.RuntimeVersionID = "normal"
	inst.SandboxRuntimeVersionID = pgtype.Text{String: "sandbox", Valid: true}
	inst.SandboxImage = pgtype.Text{String: "registry.test/variant@sha256:" + strings.Repeat("1", 64), Valid: true}
	db := newT3PolicyTestDB()
	db.runtimeVersion = sqlc.RuntimeVersion{ID: "sandbox", ImageRef: "registry.test/full@sha256:" + strings.Repeat("2", 64), InstalledClis: []byte(`{"codex":"1","claude-code":"1"}`)}
	for _, arch := range []string{domain.PlatformAMD64, domain.PlatformARM64} {
		db.variants = append(db.variants, sqlc.RuntimeVersionVariant{
			RuntimeVersionID: "sandbox", Platform: arch, ImageRef: inst.SandboxImage.String, InstalledClis: []byte(`{"codex":"1"}`),
		})
	}
	db.tenantSecPolicies[inst.TenantID] = []byte(`{"instance_model_gateway":false}`)
	db.providers = []sqlc.ListModelProvidersWithKeysRow{
		{ID: "anthropic", Type: "anthropic", CredentialMode: domain.CredentialDirect, Models: []byte(`[{"slug":"anthropic-model"}]`), KeyEnc: []byte("unreadable")},
		{ID: "openai", Type: "openai", CredentialMode: domain.CredentialSubstitute, Models: []byte(`[{"slug":"openai-model"}]`), ApiKeyEnc: []byte("unreadable")},
	}
	svc := NewT3PolicyService(&t3PolicyTestStore{db: db}, audit.NewRecorder(clock.Real{}))
	q := sqlc.New(db)
	st := &runtimeagent.StatusResponse{CredentialProxy: runtimeagent.CredentialProxyReady}
	eff := domain.ResolveEffectiveT3Policy(domain.DefaultPlatformT3Policy(), domain.DefaultTenantT3Policy())
	expect := func(drivers ...string) {
		t.Helper()
		ex, err := svc.projectInstancePolicy(context.Background(), q, inst, eff, st)
		if err != nil {
			t.Fatal(err)
		}
		if ex.ManagedProjection == nil || len(ex.ManagedProjection.Providers) != len(drivers) {
			t.Fatal("unexpected provider count")
		}
		for _, p := range ex.ManagedProjection.Providers {
			if !slices.Contains(drivers, p.Driver) || len(p.Models) != 1 {
				t.Fatal("unexpected provider binding or model list")
			}
		}
		if strings.Contains(string(ex.ManagedPolicy), "unreadable") || strings.Contains(mustJSON(t, ex.ManagedProjection), "unreadable") {
			t.Fatal("credential bytes reached policy")
		}
	}
	expect(domain.ProviderDriverCodex)
	db.packageSettings = []byte(`{"cli_source":"package"}`)
	db.agents = []sqlc.AgentDefinition{{ID: "agt_claude", Key: "claude-code", Kind: domain.AgentKindBuiltin}}
	db.agentVersions = []sqlc.AgentVersion{{ID: "ver_claude", AgentID: "agt_claude", Version: "1.0.0", Status: domain.AgentVersionDiscovered}}
	st.AgentPackages = []runtimeagent.AgentPackageStatus{{Key: "claude-code", Version: "1.0.0", State: runtimeagent.AgentPackageReady}}
	expect(domain.ProviderDriverCodex)
	db.agentVersions[0].Status = domain.AgentVersionPublished
	expect(domain.ProviderDriverCodex, domain.ProviderDriverClaudeAgent)
	st.CredentialProxy = ""
	expect()
	st.SecretInjectionReady = true
	expect(domain.ProviderDriverCodex, domain.ProviderDriverClaudeAgent)
	db.providers[0].KeyAllowedProjectIds = []string{"different"}
	expect(domain.ProviderDriverCodex)
	st.AgentPackages = nil
	st.Manifest = &domain.RuntimeManifest{Variant: "base"}
	expect()
	if policyInstalledCLIs(sqlc.RuntimeVersion{InstalledClis: []byte("{}")}, nil) != nil || policyInstalledCLIs(sqlc.RuntimeVersion{InstalledClis: []byte("{}"), InstalledClisKnown: true}, nil) == nil {
		t.Fatal("empty and unknown CLI inventory collapsed")
	}
}

func TestLegacyMCPDisabledTransport(t *testing.T) {
	for _, tc := range []struct {
		name    string
		agents  []string
		tools   []string
		off     bool
		gateway bool
	}{
		{name: "agent", agents: []string{"codex"}},
		{name: "tool", tools: []string{"publish"}},
		{name: "both", agents: []string{"codex"}, tools: []string{"publish"}},
		{name: "off", off: true},
		{name: "missing gateway", gateway: true},
	} {
		for _, managedOnly := range []bool{false, true} {
			for _, kind := range []string{"stdio", "remote"} {
				if tc.gateway && kind == "stdio" {
					continue
				}
				mode := "mixed"
				if managedOnly {
					mode = "managed"
				}
				t.Run(tc.name+"/"+kind+"/"+mode, func(t *testing.T) {
					cfg := domain.MCPConfig{DisabledTools: tc.tools}
					values := []domain.MCPValue{{Name: "LANG", Value: "forbidden-value"}}
					if kind == "stdio" {
						cfg.Stdio = &domain.MCPStdio{Command: "forbidden-cmd", Args: []string{"forbidden-arg"}, Env: values}
					} else {
						cfg.Remote = &domain.MCPRemote{Transport: "http", URL: "https://forbidden.example", Headers: values}
						if tc.gateway {
							cfg.Remote.DeliveryMode = domain.MCPDeliveryGateway
						}
					}
					db := newT3PolicyTestDB()
					db.mcps = []sqlc.McpServer{{
						ID: "mcp_one", Name: "tool", Kind: kind, ApplicableAgents: tc.agents, Config: []byte(mustJSON(t, cfg)),
					}}
					items := []InstanceCapability{{Type: domain.CapabilityMCP, ID: "mcp_one", Name: "tool", Enabled: !tc.off}}
					caps := runtimeagent.Capabilities{ManagedOnly: managedOnly}
					if err := projectSelectedMCPs(t.Context(), sqlc.New(db), sqlc.AgentInstance{}, items, false, false, &caps, nil); err != nil {
						t.Fatal(err)
					}
					raw := mustJSON(t, caps)
					if len(caps.MCP) != 0 || len(caps.PolicyMCPs) != 1 || caps.PolicyMCPs[0].Enabled || strings.Contains(raw, "forbidden") {
						t.Fatal("disabled MCP disclosed its transport or remained enabled")
					}
					var wire runtimeagent.Capabilities
					if err := json.Unmarshal([]byte(raw), &wire); err != nil {
						t.Fatal(err)
					}
					expand := func(c *runtimeagent.Capabilities) domain.ManagedPolicyDocument {
						ex, err := runtimeagent.Expand(runtimeagent.ConfigRequest{ManagedPolicy: true, Capabilities: c})
						if err != nil {
							t.Fatal(err)
						}
						var doc domain.ManagedPolicyDocument
						if err := json.Unmarshal(ex.ManagedPolicy, &doc); err != nil {
							t.Fatal(err)
						}
						return doc
					}
					doc := expand(&wire)
					if mustJSON(t, doc) != mustJSON(t, expand(&caps)) {
						t.Fatal("preview and wire expansion disagree")
					}
					if managedOnly {
						lock := doc.Settings["mcpServers"]
						if !lock.Locked || mustJSON(t, lock.Value) != "{}" {
							t.Fatal("expected a locked empty allowlist")
						}
						return
					}
					lock := doc.Settings["mcpServers.tool"]
					entry, _ := lock.Value.(map[string]any)
					transport, _ := entry["transport"].(map[string]any)
					if !lock.Locked || entry["enabled"] != false || transport["command"] != "/bin/false" {
						t.Fatal("the disabled name must remain locked against personal overrides")
					}
				})
			}
		}
	}
}

func TestT3PolicyMCPProjectionAndDeliveryAgree(t *testing.T) {
	inst := currentPolicyInstance(t)
	db := newT3PolicyTestDB()
	tenant := sqlc.McpServer{ID: "mcp_a", Name: "tool", Kind: "stdio", Scope: "tenant", Status: domain.CapabilityActive, Config: []byte(`{"stdio":{"command":"tenant"}}`)}
	project := tenant
	project.Scope, project.ProjectID, project.ID = "project", inst.ProjectID, "mcp_b"
	project.ApplicableAgents = []string{"codex"}
	project.Config = []byte(`{"stdio":{"command":"project","env":[{"name":"TOOL_TOKEN","secret_id":"secret_ref"}]},"disabled_tools":["write"]}`)
	for _, rows := range [][]sqlc.McpServer{{tenant, project}, {project, tenant}} {
		db.mcps = rows
		caps := runtimeagent.Capabilities{ManagedOnly: true}
		q := sqlc.New(db)
		if err := projectPolicyMCPs(context.Background(), q, inst, true, false, &caps); err != nil {
			t.Fatal(err)
		}
		d := delivery{q: q, inst: inst}
		var payload runtimeagent.Capabilities
		items, err := instanceCapabilities(t.Context(), q, inst)
		if err != nil {
			t.Fatal(err)
		}
		err = projectSelectedMCPs(t.Context(), q, inst, items, true, true, &payload, &d)
		delivered := payload.PolicyMCPs
		if err != nil || len(delivered) != 1 || len(payload.MCP) != 1 || !slices.Equal(payload.MCP[0].DisabledTools, []string{"write"}) || len(caps.MCP) != 1 || caps.MCP[0].ID != project.ID || !slices.Equal(caps.MCP[0].DisabledTools, []string{"write"}) || delivered[0].Command != "project" || mustJSON(t, caps.PolicyMCPs) != mustJSON(t, delivered) || strings.Contains(mustJSON(t, caps), "secret_ref") {
			t.Fatal("MCP scope, restrictions or secret reference mismatch")
		}
	}
}

func TestT3PolicyFullRepairAndPreview(t *testing.T) {
	db := newT3PolicyTestDB()
	platform := domain.DefaultPlatformT3Policy()
	platform.MaxRuntimeModeCeiling = domain.T3RuntimeModeAuto
	platform.AllowedClients = []string{domain.T3PolicyClientLocalBrowser}
	platform.AllowWebhookTasks = false
	platform.ManagedSettings["workflowsEnabled"] = domain.T3ManagedSettingRule{Value: false, Locked: true}
	db.platformPolicy = []byte(mustJSON(t, platform))
	tenant := domain.DefaultTenantT3Policy()
	tenant.MaxRuntimeMode = domain.T3RuntimeModeFullAccess
	tenant.AllowWebhookTasks = domain.T3PolicyToggleEnabled
	tenant.AllowedClients = []string{domain.T3PolicyClientRemote}
	tenant.ManagedSettings["workflowsEnabled"] = domain.T3ManagedSettingRule{Value: true}
	tenant.ManagedSettings["defaultRuntimeMode"] = domain.T3ManagedSettingRule{Value: domain.T3RuntimeModeFullAccess}
	db.tenantPolicies["tnt_1"] = []byte(mustJSON(t, tenant))
	ctx := t3HumanCtx("usr_admin", false, "tnt_1", authz.TenantAdmin)
	svc := NewT3PolicyService(&t3PolicyTestStore{db: db}, audit.NewRecorder(clock.Real{}))
	view, err := svc.GetTenantPolicy(ctx)
	if err != nil || view.Runnable || len(view.EffectiveClients) != 0 || len(view.Conflicts) != 7 || !view.PlatformManagedSettings["workflowsEnabled"].Locked {
		t.Fatalf("historical conflicts: %v %v", view.Conflicts, err)
	}
	inherit := domain.T3PolicyInherit
	patch := UpdateTenantT3PolicyInput{MaxRuntimeMode: &inherit}
	_, draftErr := svc.PreviewTenantPolicy(ctx, PreviewTenantT3PolicyInput{DraftPolicy: &patch})
	_, writeErr := svc.UpdateTenantPolicy(ctx, patch)
	for _, err := range []error{draftErr, writeErr} {
		if !hasErrCode(err, errs.CodeInvalidArgument) {
			t.Fatalf("accepted partial patch: %v", err)
		}
		conflicts, _ := errs.From(err).Details["conflicts"].([]domain.T3PolicyConflict)
		if len(conflicts) != 6 {
			t.Fatalf("missing partial update conflicts: %v", conflicts)
		}
	}
	if len(db.auditActions) != 0 || string(db.tenantPolicies["tnt_1"]) != mustJSON(t, tenant) {
		t.Fatal("partial repair persisted")
	}
	patch.AllowWebhookTasks = &inherit
	patch.AllowedClients = &[]string{}
	patch.ManagedSettings = &map[string]T3ManagedSettingRuleView{}
	if _, err := svc.PreviewTenantPolicy(ctx, PreviewTenantT3PolicyInput{DraftPolicy: &patch}); err != nil {
		t.Fatal(err)
	}
	updated, err := svc.UpdateTenantPolicy(ctx, patch)
	if err != nil || !updated.Runnable || len(updated.Conflicts) != 0 || len(updated.ManagedSettings) != 0 || !slices.Equal(updated.EffectiveClients, platform.AllowedClients) {
		t.Fatalf("inheritance repair: %v", err)
	}
}

func TestT3PolicyObservedACP(t *testing.T) {
	inst := currentPolicyInstance(t)
	inst.RuntimeVersionID = "running"
	inst.ResolvedAgentVersions = []byte(`{"qwen-code":"8.1.0+aaa"}`)
	db := newT3PolicyTestDB()
	db.runtimeVersion = sqlc.RuntimeVersion{ID: "running", Features: []string{"acp:qwen-code"}}
	db.tenantSecPolicies[inst.TenantID] = []byte(`{"instance_model_gateway":false}`)
	db.providers = []sqlc.ListModelProvidersWithKeysRow{{ID: "openai", Type: "openai", CredentialMode: domain.CredentialSubstitute, Models: []byte(`[{"slug":"qwen"}]`), ApiKeyEnc: []byte("unreadable")}}
	db.agents = []sqlc.AgentDefinition{{ID: "agt_qwen", Key: domain.QwenCodeKey, Kind: domain.AgentKindACP, Acp: []byte(`{"model_provider_type":"openai","wrapper":"qwen"}`)}}
	db.tenantAgents = []sqlc.TenantAgent{{AgentID: "agt_qwen", Enabled: true, UpgradePolicy: domain.TenantAgentUpgradeKeep}}
	current := sqlc.AgentVersion{ID: "v1", AgentID: "agt_qwen", Version: "8.1.0+aaa", Status: domain.AgentVersionPublished, Packages: []byte(`{"npm":"@qwen-code/qwen-code@8.1.0+aaa"}`)}
	fallback := current
	fallback.ID, fallback.Version = "v2", "8.2.0"
	db.agentVersions = []sqlc.AgentVersion{current, fallback}
	svc := NewT3PolicyService(&t3PolicyTestStore{db: db}, audit.NewRecorder(clock.Real{}))
	eff := domain.ResolveEffectiveT3Policy(domain.DefaultPlatformT3Policy(), domain.DefaultTenantT3Policy())
	ready := runtimeagent.ACPAgentStatus{Key: domain.QwenCodeKey, Version: "8.1+aaa", State: runtimeagent.ACPReady}
	st := runtimeagent.StatusResponse{CredentialProxy: runtimeagent.CredentialProxyReady, ACPAgents: []runtimeagent.ACPAgentStatus{ready}}
	check := func(want bool) string {
		t.Helper()
		ex, err := svc.projectInstancePolicy(t.Context(), sqlc.New(db), inst, eff, &st)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(ex.ACPAgents, ready.Key) != want {
			t.Errorf("ACP agents=%v, want qwen enabled=%v", ex.ACPAgents, want)
		}
		return ex.ManagedPolicyDigest()
	}
	loaded := check(true)
	delivery := NewACPDelivery(&t3PolicyTestStore{db: db}, "", slog.Default())
	compare := func(want bool) {
		t.Helper()
		check(want)
		agents, err := delivery.InstanceAgentsForConfig(t.Context(), inst, runtimeagent.ConfigRequest{ModelProviders: []adapter.ModelProvider{{Type: "openai"}}})
		if err != nil {
			t.Fatal(err)
		}
		if (len(agents) == 1) != want {
			t.Errorf("delivered %d ACP agents, want qwen enabled=%t", len(agents), want)
		}
	}
	inst.Image = "registry.test/full@sha256:" + strings.Repeat("2", 64)
	db.runtimeVersion.ImageRef = inst.Image
	inst.SandboxImage = text("registry.test/variant@sha256:" + strings.Repeat("1", 64))
	compare(false)
	for _, arch := range []string{domain.PlatformAMD64, domain.PlatformARM64} {
		db.variants = append(db.variants, sqlc.RuntimeVersionVariant{RuntimeVersionID: inst.RuntimeVersionID, Platform: arch, ImageRef: inst.SandboxImage.String})
	}
	compare(false)
	for i := range db.variants {
		db.variants[i].Features = db.runtimeVersion.Features
	}
	compare(true)
	db.runtimeVersion.Status = domain.RuntimeBlocked
	compare(false)
	db.runtimeVersion.Status = domain.RuntimePublished
	inst.SandboxImage = pgtype.Text{}
	compare(true)
	db.agentVersions[0].Status = domain.AgentVersionBlocked
	if check(false) == loaded {
		t.Error("blocked ACP kept the prior policy digest")
	}
	st.ACPAgents[0].Version = fallback.Version
	check(true)
	db.agentVersions[1].Status = domain.AgentVersionDeprecated
	check(false)
	db.agentVersions[0] = current
	st.ACPAgents[0] = ready
	db.tenantAgents[0].VersionRange = ">=8.2.0"
	check(false)
	db.tenantAgents[0].VersionRange = ""
	st.ACPAgents = append(st.ACPAgents, ready)
	check(false)
	st.ACPAgents = []runtimeagent.ACPAgentStatus{ready}
	st.ACPAgents[0].Version = ""
	check(false)
	st.ACPAgents[0] = ready
	db.runtimeVersion.Status = domain.RuntimeBlocked
	check(false)
}
