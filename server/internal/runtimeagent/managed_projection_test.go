package runtimeagent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

type projectionInit struct {
	fakeInit
	version int
	legacy  bool
	epoch   string
	loaded  *domain.PolicyReceipt
	fail    string
}

func (f *projectionInit) Do(ctx context.Context, req oginit.Request) (*oginit.Response, error) {
	res, err := f.fakeInit.Do(ctx, req)
	if err != nil || !res.OK {
		return res, err
	}
	if res.Status != nil {
		res.Status.ManagedPolicy = true
		res.Status.ManagedProjectionVersion = f.version
		res.Status.PolicyReceipt = f.loaded
		if f.loaded != nil {
			res.Status.AppliedPolicyRunOpID = f.loaded.RunOpID
			res.Status.OgInitBootEpoch = f.epoch
			res.Status.ObservedConfigSeq = f.loaded.ConfigSeq
		}
	}
	if f.legacy {
		return res, nil
	}
	if p := req.ManagedProjection; p != nil {
		f.loaded = &domain.PolicyReceipt{
			ProjectionVersion: p.Version, RunOpID: p.RunOpID, BootEpoch: f.epoch, ConfigSeq: p.ConfigSeq,
			PolicyGeneration: p.PolicyGeneration, CapabilityRevision: p.CapabilityRevision, NormalizedDigest: p.NormalizedDigest, Loaded: true, MCPLimitations: slices.Clone(p.MCPLimitations),
		}
		if f.fail != "" {
			f.loaded.Loaded = false
			f.loaded.Retryable = true
			f.loaded.Failures = []string{f.fail}
			return &oginit.Response{PolicyReceipt: f.loaded, Error: "fixture rejected projection"}, nil
		}
	}
	if req.Op == oginit.OpSyncCapabilities || req.ManagedProjection != nil {
		res.PolicyReceipt = f.loaded
		res.EffectiveRunOpID, res.AppliedPolicyRunOpID = req.RunOpID, req.RunOpID
		res.OgInitBootEpoch, res.ObservedConfigSeq = f.epoch, req.ConfigSeq
	}
	return res, nil
}

func TestManagedProjectionVersionStatusBeforeConfiguration(t *testing.T) {
	for _, version := range []int{0, domain.ManagedProjectionVersion, 2} {
		init := &projectionInit{version: version}
		a := &Agent{cfg: Config{Init: init, Logger: quiet}}
		rec := httptest.NewRecorder()
		a.status(rec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &fields); err != nil {
			t.Fatal(err)
		}
		raw, present := fields["managed_projection_version"]
		var got int
		if present != (version != 0) || (present && (json.Unmarshal(raw, &got) != nil || got != version)) {
			t.Errorf("og-init projection version %d reported as %s", version, raw)
		}
		if _, hasReceipt := fields["policy_receipt"]; hasReceipt {
			t.Error("advertising protocol support created a receipt")
		}
	}
}

func TestManagedProjectionSyncAndStatus(t *testing.T) {
	init := &projectionInit{epoch: "boot-1", legacy: true}
	a := newModelAgent(t, &init.fakeInit)
	a.cfg.Init = init
	caps := Capabilities{Revision: 7, MCP: []MCPPayload{
		{Name: "tools", Kind: "stdio", Command: "tools", Agents: []string{"codex", "claude-code"}, DisabledTools: []string{"write"}},
		{Name: "shared", Kind: "stdio", Command: "shared"},
	}}
	start := ConfigRequest{
		RunOpID: "run-1", ConfigSeq: 4, PolicyGeneration: 3, ModelGatewayOnly: true, EntryModelEnv: true, Capabilities: &caps,
		ModelProviders: []adapter.ModelProvider{gatewayEntry(adapter.GatewayResponses, "gpt-a"), gatewayEntry(adapter.GatewayAnthropic, "claude-a")},
	}
	if rec := callJSON(t, a.putConfig, start); rec.Code != http.StatusServiceUnavailable || init.last().Op != oginit.OpStatus {
		t.Fatalf("attempted projection on legacy og-init: %d", rec.Code)
	}
	init.version = domain.ManagedProjectionVersion
	if rec := callJSON(t, a.putConfig, start); rec.Code != http.StatusUnprocessableEntity || a.applied != nil {
		t.Fatalf("legacy start with no receipt: %d", rec.Code)
	}
	init.legacy = false
	check := func(rec *httptest.ResponseRecorder, seq int64) {
		t.Helper()
		var res SyncResult
		want := []domain.MCPLimitation{{Name: "tools", Driver: "claudeAgent", Reason: "tool_filter_unsupported"}}
		if json.Unmarshal(rec.Body.Bytes(), &res) != nil || rec.Code != http.StatusOK || res.RestartRequired || res.PolicyReceipt == nil || !slices.Equal(res.PolicyReceipt.MCPLimitations, want) || res.ObservedConfigSeq != seq || res.OgInitBootEpoch != init.epoch || validateProjectionReceipt(res.PolicyReceipt, a.appliedProjection) != nil {
			t.Fatalf("missing verified handshake at seq %d: code %d, receipt=%v, restart=%v, observed=%d", seq, rec.Code, res.PolicyReceipt != nil, res.RestartRequired, res.ObservedConfigSeq)
		}
	}
	check(callJSON(t, a.putConfig, start), 4)
	assertNoCLI := func() {
		t.Helper()
		var plan capsync.Plan
		if err := json.Unmarshal(init.last().Capabilities, &plan); err != nil || len(plan.MCP) != 0 || plan.Revision != 7 {
			t.Fatal("managed MCP was duplicated in CLI plan")
		}
	}
	assertNoCLI()
	if rules := a.appliedProjection.MCP.Rules; len(rules) != 2 || rules[0].Source != "t3" || rules[1].Source != "native" {
		t.Fatalf("unexpected rule routing: %+v", rules)
	}
	models := ModelsRequest{RunOpID: start.RunOpID, ConfigSeq: 5, PolicyGeneration: 3, ModelProviders: []adapter.ModelProvider{gatewayEntry(adapter.GatewayResponses, "gpt-a"), gatewayEntry(adapter.GatewayAnthropic, "claude-a", "claude-b")}}
	init.legacy = true
	if rec := callJSON(t, a.putModels, models); rec.Code != http.StatusUnprocessableEntity || a.appliedProjection.ConfigSeq != 4 {
		t.Fatalf("legacy reload advanced configuration: %d", rec.Code)
	}
	init.legacy = false
	check(callJSON(t, a.putModels, models), 5)
	check(callJSON(t, a.putCapabilities, caps), 5)
	assertNoCLI()
	status := func() StatusResponse {
		t.Helper()
		rec := httptest.NewRecorder()
		a.status(rec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
		var st StatusResponse
		if json.Unmarshal(rec.Body.Bytes(), &st) != nil {
			t.Fatal("invalid status")
		}
		return st
	}
	if st := status(); st.PolicyReceipt == nil || !st.ConfigApplied {
		t.Fatal("missing applied status")
	}
	saved := init.loaded.MCPLimitations
	init.loaded.MCPLimitations = nil
	if st := status(); st.PolicyReceipt != nil || st.ConfigApplied {
		t.Error("accepted status without the expected limitations")
	}
	if rec := callJSON(t, a.putCapabilities, caps); rec.Code != http.StatusUnprocessableEntity {
		t.Error("accepted capability sync without the expected limitations")
	}
	init.loaded.MCPLimitations = saved
	init.epoch = "boot-2"
	if st := status(); st.PolicyReceipt != nil || st.ConfigApplied {
		t.Error("used previous boot's confirmation")
	}
	init.epoch = "boot-1"
	for _, change := range []func(*ModelsRequest){
		func(m *ModelsRequest) { m.ConfigSeq-- }, func(m *ModelsRequest) { m.PolicyGeneration-- }, func(m *ModelsRequest) { m.RunOpID = "other" }, func(m *ModelsRequest) { m.ModelProviders = start.ModelProviders },
	} {
		bad := models
		change(&bad)
		if rec := callJSON(t, a.putModels, bad); rec.Code != http.StatusConflict {
			t.Errorf("accepted stale model sync: %d", rec.Code)
		}
	}
	models.ConfigSeq++
	models.ModelProviders = start.ModelProviders
	caps.Revision++
	for _, rec := range []*httptest.ResponseRecorder{callJSON(t, a.putModels, models), callJSON(t, a.putCapabilities, caps)} {
		var res SyncResult
		if json.Unmarshal(rec.Body.Bytes(), &res) != nil || !res.SecurityRestartRequired || res.PolicyReceipt != nil || a.appliedProjection.ConfigSeq != 5 {
			t.Fatal("downgrade or capability change bypassed restart")
		}
	}
}

func TestManagedProjectionFailureStatus(t *testing.T) {
	init := &projectionInit{version: domain.ManagedProjectionVersion, epoch: "boot-1", fail: "projection_load_failed"}
	a := newModelAgent(t, &init.fakeInit)
	a.cfg.Init = init
	start := ConfigRequest{
		RunOpID: "run", ConfigSeq: 7, PolicyGeneration: 3, EntryModelEnv: true, ModelGatewayOnly: true,
		ModelProviders: []adapter.ModelProvider{gatewayEntry(adapter.GatewayResponses, "gpt-a")},
		Capabilities:   &Capabilities{Revision: 9, MCP: []MCPPayload{{Name: "tools", Kind: "stdio", Command: "tools", Agents: []string{"pi"}}}},
	}
	status := func() StatusResponse {
		t.Helper()
		rec := httptest.NewRecorder()
		a.status(rec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
		var st StatusResponse
		if json.Unmarshal(rec.Body.Bytes(), &st) != nil {
			t.Fatal("invalid status")
		}
		return st
	}
	checkFailure := func(rec *httptest.ResponseRecorder, seq int64) {
		t.Helper()
		var result SyncResult
		if rec.Code != http.StatusUnprocessableEntity || json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.PolicyReceipt == nil {
			t.Fatalf("expected a failed projection receipt, got status %d", rec.Code)
		}
		st := status()
		if st.ConfigApplied || st.PolicyReceipt == nil || st.PolicyReceipt.Loaded || !st.PolicyReceipt.Retryable ||
			st.PolicyReceipt.ConfigSeq != seq || !slices.Equal(st.PolicyReceipt.Failures, []string{init.fail}) ||
			!slices.Equal(st.PolicyReceipt.MCPLimitations, result.PolicyReceipt.MCPLimitations) {
			t.Errorf("failed receipt missing or inconsistent at sequence %d", seq)
		}
	}
	checkFailure(callJSON(t, a.putConfig, start), 7)
	first := *init.loaded
	for _, tc := range []struct {
		name   string
		change func(*domain.PolicyReceipt)
	}{
		{"boot", func(r *domain.PolicyReceipt) { r.BootEpoch = "other" }},
		{"run", func(r *domain.PolicyReceipt) { r.RunOpID = "other" }},
		{"generation", func(r *domain.PolicyReceipt) { r.PolicyGeneration++ }},
		{"sequence", func(r *domain.PolicyReceipt) { r.ConfigSeq++ }},
		{"revision", func(r *domain.PolicyReceipt) { r.CapabilityRevision++ }},
		{"digest", func(r *domain.PolicyReceipt) { r.NormalizedDigest = "other" }},
		{"limits", func(r *domain.PolicyReceipt) { r.MCPLimitations = nil }},
		{"failure", func(r *domain.PolicyReceipt) { r.Failures = []string{"other"} }},
		{"loaded", func(r *domain.PolicyReceipt) { r.Loaded = true }},
	} {
		changed := first
		tc.change(&changed)
		init.loaded = &changed
		if st := status(); st.PolicyReceipt != nil || st.ConfigApplied {
			t.Errorf("accepted mismatched %s", tc.name)
		}
	}
	init.loaded, init.fail = &first, ""
	if rec := callJSON(t, a.putConfig, start); rec.Code != http.StatusOK || !status().ConfigApplied {
		t.Fatalf("retry failed with status %d", rec.Code)
	}
	models := ModelsRequest{RunOpID: start.RunOpID, ConfigSeq: 8, PolicyGeneration: 3, ModelProviders: []adapter.ModelProvider{gatewayEntry(adapter.GatewayResponses, "gpt-a", "gpt-b")}}
	init.fail = "reload_failed"
	checkFailure(callJSON(t, a.putModels, models), 8)
	init.fail = ""
	if rec := callJSON(t, a.putModels, models); rec.Code != http.StatusOK || !status().ConfigApplied {
		t.Fatalf("reload retry failed with status %d", rec.Code)
	}
	init.loaded = &first
	if st := status(); st.PolicyReceipt != nil || st.ConfigApplied {
		t.Error("replayed obsolete failure after confirmed reload")
	}
}

func TestManagedProjectionWireAndLegacyHandshake(t *testing.T) {
	legacy, err := Expand(ConfigRequest{ManagedPolicy: true})
	if err != nil || legacy.ManagedProjection != nil {
		t.Errorf("legacy request enabled projection: %v", err)
	}
	ex, err := Expand(ConfigRequest{ManagedPolicy: true, PolicyGeneration: 1, ConfigSeq: 2, RunOpID: "run-1", DriverPolicyEnforced: true})
	if err != nil {
		t.Fatal(err)
	}
	if ex.ManagedProjection.Providers == nil || ex.ManagedProjection.MCP.Rules == nil {
		t.Error("empty revocations must be arrays on the wire")
	}
	var m ModelsRequest
	if err := json.Unmarshal([]byte(`{"config_seq":3,"policy_generation":2}`), &m); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(m)
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil || fields["policy_generation"] != float64(2) || fields["config_seq"] != float64(3) {
		t.Error("model sync drops generation fields")
	}
}

func TestManagedProjectionProxyNormalizationAndACP(t *testing.T) {
	expand := func(base string) Expanded {
		t.Helper()
		providers := []adapter.ModelProvider{gatewayEntry(adapter.GatewayAnthropic, "m1"), gatewayEntry(adapter.GatewayChat, "qwen-model")}
		for i := range providers {
			path, _ := gatewayPath(providers[i].Gateway)
			providers[i].BaseURL = base + path
			providers[i].APIKey = "og-ph-placeholder"
		}
		ex, err := Expand(ConfigRequest{
			RunOpID: "run-1", ConfigSeq: 2, PolicyGeneration: 1, ManagedPolicy: true, EntryModelEnv: true, ModelGatewayOnly: true, ModelBaseURL: base,
			ModelProviders: providers, ACPAgents: []adapter.ACPAgent{{Key: domain.QwenCodeKey, ModelProviderType: "openai"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return ex
	}
	a, b := expand("http://127.0.0.1:17771"), expand("http://127.0.0.1:17772")
	if a.ManagedProjection.NormalizedDigest != b.ManagedProjection.NormalizedDigest || a.ManagedPolicyDigest() != b.ManagedPolicyDigest() || string(a.ManagedPolicy) == string(b.ManagedPolicy) {
		t.Error("policy and projection must normalize proxy ports for comparison only")
	}
	if len(a.ManagedProjection.Providers) != 2 || a.ManagedProjection.Providers[1].InstanceID != domain.QwenCodeKey || !slices.Contains(a.ManagedProjection.Providers[1].Environment, domain.ManagedProviderEnvVar{Name: domain.QwenCodeModelEnv, Value: "qwen-model"}) {
		t.Error("Qwen model was not projected into the provider instance")
	}
}

func TestBuildManagedProjectionUsesNativeCapabilityLimits(t *testing.T) {
	disabled := []string{"read_file"}
	caps := &Capabilities{ManagedOnly: true, Revision: 7, MCP: []MCPPayload{
		{Name: "codex-mcp", Kind: "stdio", Command: "mcp-codex", Agents: []string{domain.ProviderDriverCodex}, DisabledTools: disabled},
		{Name: "claude-mcp", Kind: "stdio", Command: "mcp-claude", Agents: []string{domain.ProviderDriverClaudeAgent}, DisabledTools: disabled},
	}}
	projection := &domain.ManagedProjection{Version: domain.ManagedProjectionVersion, RunOpID: "run-1", ConfigSeq: 1, PolicyGeneration: 1, CapabilityRevision: 7}
	for _, driver := range []string{domain.ProviderDriverClaudeAgent, domain.ProviderDriverCodex} {
		addProjectedProvider(projection, driver, driver, []domain.ProjectedModel{}, nil)
	}
	err := finalizeManagedProjection(ConfigRequest{Capabilities: caps}, projection)
	if err != nil {
		t.Fatal(err)
	}
	if projection.MCP.ManagedOnly != true || len(projection.MCP.Rules) != 2 {
		t.Fatalf("unexpected MCP projection: %+v", projection.MCP)
	}
	codex := projection.MCP.Rules[0]
	claude := projection.MCP.Rules[1]
	if codex.Name == "claude-mcp" {
		codex, claude = claude, codex
	}
	if codex.Source != "native" || codex.Transport["type"] != "stdio" || codex.DisabledTools == nil || !slices.Equal(*codex.DisabledTools, disabled) {
		t.Fatalf("codex native rule lost its restriction: %+v", codex)
	}
	if claude.Source != "blocked" {
		t.Fatalf("claude must be blocked when disabled_tools is non-empty: %+v", claude)
	}
	if err := domain.ValidateManagedProjection(projection); err != nil {
		t.Fatal(err)
	}
}

func TestExpandManagedModeKeepsMCPOutOfPersonalCapabilityPlan(t *testing.T) {
	ex, err := Expand(ConfigRequest{
		ManagedPolicy:    true,
		PolicyGeneration: 1, ConfigSeq: 1, RunOpID: "run-1",
		ModelGatewayOnly:     true,
		DriverPolicyEnforced: true,
		DriverPolicies:       []adapter.DriverPolicy{{Driver: domain.ProviderDriverClaudeAgent, Protocol: adapter.GatewayAnthropic}},
		ModelProviders:       []adapter.ModelProvider{{Gateway: adapter.GatewayAnthropic, Type: "anthropic", BaseURL: "http://127.0.0.1:7447", Models: []adapter.Model{{Slug: "m1"}}}},
		Capabilities:         &Capabilities{MCP: []MCPPayload{{Name: "managed", Kind: "remote", URL: "https://mcp.example.com", Transport: "streamable_http", GatewayProxy: true}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ex.Plan.MCP) != 0 {
		t.Fatalf("managed MCP must not be materialized in the personal capability plan: %+v", ex.Plan.MCP)
	}
	for _, file := range ex.Files {
		if file.Path == T3SettingsPath {
			t.Fatalf("R6 managed projection must own provider settings: %+v", file)
		}
	}
	if ex.ManagedProjection == nil || len(ex.ManagedProjection.Providers) != 1 {
		t.Fatalf("expected managed provider projection: %+v", ex.ManagedProjection)
	}
}

func TestManagedProjectionMCPRoutingMatrix(t *testing.T) {
	claude := domain.ProviderDriverClaudeAgent
	codex := domain.ProviderDriverCodex
	for _, tc := range []struct {
		name                               string
		agents, drivers, disabled, allowed []string
		reason, driver                     string
	}{
		{"mixed", []string{"codex", "claude-code", "claudeAgent"}, []string{claude, codex}, []string{"write"}, []string{codex}, "tool_filter_unsupported", claude},
		{"implicit", nil, []string{claude, codex}, []string{"write"}, []string{codex}, "tool_filter_unsupported", claude},
		{"all unsupported", []string{"claude-code"}, []string{claude}, []string{"write"}, nil, "tool_filter_unsupported", ""},
		{"explicit without filter", []string{"claude-code", "codex"}, []string{claude, codex}, nil, []string{claude, codex}, "", ""},
		{"absent", []string{"codex", "claude-code"}, []string{codex}, nil, []string{codex}, "agent_unavailable", claude},
		{"uninstalled", []string{"claude-code"}, []string{codex}, nil, nil, "agent_unavailable", ""},
		{"unsupported", []string{"pi", "codex"}, []string{"pi", codex}, nil, []string{codex}, "agent_unsupported", "pi"},
		{"unsupported alone", []string{"pi"}, []string{"pi"}, nil, nil, "agent_unsupported", ""},
		{"no agents", nil, nil, []string{"write"}, nil, "agent_unavailable", ""},
		{"unknown agent", []string{"unknown"}, []string{codex}, nil, nil, "agent_unsupported", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caps := &Capabilities{MCP: []MCPPayload{{Name: "tools", Kind: "stdio", Command: "tools", Agents: tc.agents, DisabledTools: tc.disabled}}}
			p := &domain.ManagedProjection{Version: 1, RunOpID: "run", ConfigSeq: 1, PolicyGeneration: 1}
			for _, driver := range tc.drivers {
				addProjectedProvider(p, driver, driver, []domain.ProjectedModel{}, nil)
			}
			if err := finalizeManagedProjection(ConfigRequest{Capabilities: caps}, p); err != nil {
				t.Fatal(err)
			}
			rule := p.MCP.Rules[0]
			var allowed []string
			for _, target := range rule.Targets {
				allowed = append(allowed, target.Driver)
			}
			if !slices.Equal(allowed, tc.allowed) || (len(allowed) == 0 && rule.Source != "blocked") ||
				(len(allowed) > 0 && (rule.Source != "native" || rule.DisabledTools == nil || !slices.Equal(*rule.DisabledTools, tc.disabled))) {
				t.Fatalf("unexpected native targets %v or disabled tools", allowed)
			}
			var want []domain.MCPLimitation
			if tc.reason != "" {
				want = []domain.MCPLimitation{{Name: "tools", Reason: tc.reason, Driver: tc.driver}}
			}
			if !slices.Equal(p.MCPLimitations, want) {
				t.Fatalf("unexpected limits: %+v", p.MCPLimitations)
			}
			actual := authorizedCapabilities(caps, p)
			if len(allowed) == 0 && len(actual.MCP) != 0 {
				t.Error("denied capability was materialized")
			}
			if len(allowed) > 0 && !slices.Equal(projectedTargets(actual.MCP[0]), rule.Targets) {
				t.Error("capability recipients differ from projection")
			}
		})
	}
}

func TestManagedProjectionMCPGlobalSettingsAndSecrets(t *testing.T) {
	caps := &Capabilities{ManagedOnly: true, LegacyUnsupportedMCPs: []string{"legacy"}, MCP: []MCPPayload{
		{Name: "shared", Kind: "stdio", Command: "shared"},
		{Name: "mixed", Kind: "stdio", Command: "private-command", Agents: []string{"claude-code", "codex"}, DisabledTools: []string{"write"}, Env: []MCPValue{{Name: "PRIVATE_TOKEN", Value: "fixture-private", Secret: true}}},
		{Name: "blocked", Kind: "stdio", Command: "blocked-command", Agents: []string{"claude-code"}, DisabledTools: []string{"write"}, Env: []MCPValue{{Name: "BLOCKED_TOKEN", Value: "fixture-blocked", Secret: true}}},
		{Name: "sse", Kind: "remote", Transport: "sse", URL: "https://example.com/sse", Headers: []MCPValue{{Name: "Authorization", Secret: true, Value: "fixture-sse"}}},
		{Name: "9legacy", Kind: "stdio", Command: "unsupported-name", Env: []MCPValue{{Name: "OLD_TOKEN", Value: "fixture-old", Secret: true}}},
	}}
	caps.PolicyMCPs = managedPolicyMCPsFromCapabilities(caps, "", false)
	caps.PolicyMCPs = append(caps.PolicyMCPs,
		domain.ManagedPolicyMCP{Name: "off", Kind: "stdio", Command: "disabled-command"},
		domain.ManagedPolicyMCP{Name: "gateway", Enabled: true, Kind: "remote", Transport: "http", URL: domain.DefaultModelProxyBaseURL + "/mcp/m1", Headers: []domain.ManagedPolicyMCPVar{{Name: "Authorization", Value: "${" + MCPGatewayAuthEnv + "}"}}},
	)
	req := ConfigRequest{
		ManagedPolicy: true, RunOpID: "run", ConfigSeq: 2, PolicyGeneration: 1, Capabilities: caps,
		PersonalLoginDrivers: []string{domain.ProviderDriverCodex, domain.ProviderDriverClaudeAgent},
	}
	ex, err := Expand(req)
	if err != nil {
		t.Fatal(err)
	}
	want := []domain.MCPLimitation{
		{Name: "9legacy", Reason: "name_unsupported"},
		{Name: "blocked", Reason: "tool_filter_unsupported"},
		{Name: "gateway", Reason: "gateway_unsupported"},
		{Name: "mixed", Driver: "claudeAgent", Reason: "tool_filter_unsupported"},
		{Name: "off", Reason: "policy_disabled"},
		{Name: "sse", Reason: "transport_unsupported"},
	}
	if !slices.Equal(ex.ManagedProjection.MCPLimitations, want) {
		t.Fatalf("limits: %+v", ex.ManagedProjection.MCPLimitations)
	}
	raw, err := json.Marshal(ex.ManagedProjection)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "fixture-") || strings.Contains(string(ex.ManagedPolicy), "fixture-") || !strings.Contains(string(raw), "${PRIVATE_TOKEN}") ||
		ex.Env["PRIVATE_TOKEN"] != "fixture-private" || ex.Env["BLOCKED_TOKEN"] != "" || ex.Env["OLD_TOKEN"] != "" || ex.Env[domain.MCPHeaderEnvKey("sse", "Authorization")] != "" || len(ex.Plan.MCP) != 0 {
		t.Fatal("capability secrets crossed projection boundaries")
	}
	var policy domain.ManagedPolicyDocument
	if err := json.Unmarshal(ex.ManagedPolicy, &policy); err != nil {
		t.Fatal(err)
	}
	servers, ok := policy.Settings["mcpServers"].Value.(map[string]any)
	if !ok || !policy.Settings["mcpServers"].Locked || len(servers) != 1 || servers["shared"] == nil {
		t.Fatal("managed settings must lock only the unrestricted server")
	}
	caps.LegacyUnsupportedMCPs[0] = "changed"
	if !slices.Equal(ex.LegacyUnsupportedMCPs, []string{"legacy"}) {
		t.Error("legacy diagnostics were not cloned")
	}
	caps.MCP = append(caps.MCP, caps.MCP[1])
	if _, err := Expand(req); err == nil {
		t.Error("ambiguous same-name credentials were accepted")
	}
	req.Capabilities = &Capabilities{ManagedOnly: true}
	empty, err := Expand(req)
	if err != nil || len(empty.ManagedProjection.MCP.Rules) != 0 || !empty.ManagedProjection.MCP.ManagedOnly || len(empty.ManagedProjection.MCPLimitations) != 0 {
		t.Fatal("empty managed set left stale rules")
	}
	var doc domain.ManagedPolicyDocument
	if json.Unmarshal(empty.ManagedPolicy, &doc) != nil || !doc.Settings["mcpServers"].Locked {
		t.Error("empty managed set was not locked")
	}
}
