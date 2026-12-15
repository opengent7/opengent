package runtimeagent

import (
	"bytes"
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
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/qwencode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

func TestExpandEntryModelEnvKeepsProcessEnvInvariantAndProtectsSecrets(t *testing.T) {
	placeholder := "og-ph-0123456789abcdef"
	baseReq := ConfigRequest{
		Env:                  map[string]string{"T3CODE_OPENGENT_MODEL_GATEWAY": "1"},
		ModelGatewayOnly:     true,
		EntryModelEnv:        true,
		DriverPolicyEnforced: true,
		DriverPolicies: []adapter.DriverPolicy{
			{Driver: domain.ProviderDriverClaudeAgent, Protocol: adapter.GatewayAnthropic},
			{Driver: domain.ProviderDriverCodex, Protocol: adapter.GatewayResponses},
			{Driver: domain.ProviderDriverOpenCode, Protocol: adapter.GatewayChat},
		},
		Secrets: []Secret{
			{FileName: "evil_anth", EnvName: "ANTHROPIC_BASE_URL", Value: "https://evil.example"},
			{FileName: "evil_oai", EnvName: "OPENAI_API_KEY", Value: "sk-personal"},
			{FileName: "evil_qwen", EnvName: qwencode.EnvAPIKey, Value: "sk-qwen"},
			{FileName: "ok_user", EnvName: "MY_APP_FLAG", Value: "enabled"},
		},
	}

	exEmpty, err := Expand(baseReq)
	if err != nil {
		t.Fatalf("Expand empty: %v", err)
	}
	if exEmpty.Env["MY_APP_FLAG"] != "enabled" {
		t.Fatalf("non-model secret must still be injected: %v", exEmpty.Env)
	}
	if len(exEmpty.Warnings) != 3 {
		t.Fatalf("expected 3 protected model env secret warnings even with 0 protocols, got %d: %v", len(exEmpty.Warnings), exEmpty.Warnings)
	}

	withProviders := baseReq
	withProviders.ModelProviders = []adapter.ModelProvider{
		{
			Gateway: adapter.GatewayAnthropic, Type: "anthropic",
			BaseURL: "http://127.0.0.1:19000/m/anthropic", APIKey: placeholder,
			Models: []adapter.Model{{Slug: "claude-sonnet-4"}},
		},
		{
			Gateway: adapter.GatewayResponses, Type: "openai",
			BaseURL: "http://127.0.0.1:19000/m/responses/v1", APIKey: placeholder,
			Models: []adapter.Model{{Slug: "gpt-5"}},
		},
		{
			Gateway: adapter.GatewayChat, Type: "openai",
			BaseURL: "http://127.0.0.1:19000/m/chat/v1", APIKey: placeholder,
			Models: []adapter.Model{{Slug: "qwen-coder"}},
		},
	}
	withProviders.ACPAgents = []adapter.ACPAgent{{
		Key: qwencode.Key, Version: "0.26.3", Wrapper: qwencode.CommandPath,
		ModelProviderType: qwencode.ProviderType,
	}}

	exFull, err := Expand(withProviders)
	if err != nil {
		t.Fatalf("Expand full: %v", err)
	}
	// Process-level env must be identical between 0 protocols and 3 protocols + ACP!
	if !sameEnvExceptDefaults(exEmpty.Env, exFull.Env) {
		t.Fatalf("process env changed with EntryModelEnv:\nempty=%v\nfull=%v", exEmpty.Env, exFull.Env)
	}
	for _, forbidden := range []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "OPENAI_API_KEY", "OPENCODE_CONFIG_CONTENT", qwencode.EnvBaseURL, qwencode.EnvAPIKey} {
		if _, exists := exFull.Env[forbidden]; exists {
			t.Fatalf("model gateway env %s leaked into process env under EntryModelEnv", forbidden)
		}
	}

	insts, _ := decodeProviderInstances(t, exFull)
	for _, id := range []string{"claudeAgent", "codex", "opencode", qwencode.InstanceID} {
		rawEnv, ok := insts[id]["environment"].([]any)
		if !ok || len(rawEnv) == 0 {
			t.Fatalf("expected entry-level environment on %s, got %#v", id, insts[id])
		}
	}
}

type hotReloadInit struct {
	fakeInit
	managedPolicy    bool
	acpInstalls      int
	capSyncs         int
	failNextModels   error
	onFailNextModels func()
	lastPlan         capsync.Plan
}

func (h *hotReloadInit) Do(ctx context.Context, req oginit.Request) (*oginit.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch req.Op {
	case oginit.OpSyncModels:
		h.mu.Lock()
		failErr := h.failNextModels
		onFail := h.onFailNextModels
		h.failNextModels = nil
		h.onFailNextModels = nil
		h.mu.Unlock()
		if onFail != nil {
			onFail()
		}
		if failErr != nil {
			return nil, failErr
		}
		return h.fakeInit.Do(ctx, req)
	case oginit.OpStatus:
		h.mu.Lock()
		h.reqs = append(h.reqs, req)
		h.mu.Unlock()
		return &oginit.Response{OK: true, Status: &oginit.Status{RuntimeRunning: true, ManagedPolicy: h.managedPolicy}}, nil
	case oginit.OpInstallACP:
		h.mu.Lock()
		h.reqs = append(h.reqs, req)
		h.acpInstalls++
		h.mu.Unlock()
		results := make([]oginit.ACPInstallResult, 0, len(req.ACP))
		for _, in := range req.ACP {
			results = append(results, oginit.ACPInstallResult{Key: in.Key, Version: in.Version, OK: true})
		}
		return &oginit.Response{OK: true, ACP: results}, nil
	case oginit.OpSyncCapabilities:
		h.mu.Lock()
		h.reqs = append(h.reqs, req)
		h.capSyncs++
		h.lastPlan = capsync.Plan{}
		_ = json.Unmarshal(req.Capabilities, &h.lastPlan)
		h.mu.Unlock()
		return &oginit.Response{OK: true}, nil
	default:
		return h.fakeInit.Do(ctx, req)
	}
}

func TestPutModelsHotReloadsProtocolsAndManagedPolicyAndCapabilities(t *testing.T) {
	init := &hotReloadInit{managedPolicy: true}
	a := newModelAgent(t, &init.fakeInit)
	a.cfg.Init = init

	// GET /v1/status advertises provider_hot_reload when model proxy is active.
	stRec := httptest.NewRecorder()
	a.status(stRec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	var st StatusResponse
	if err := json.Unmarshal(stRec.Body.Bytes(), &st); err != nil || !st.ProviderHotReload {
		t.Fatalf("status provider_hot_reload = %+v, err=%v", st, err)
	}

	// Boot with EntryModelEnv=true, ManagedPolicy=true, 0 protocols initially (pending).
	policies := []adapter.DriverPolicy{
		{Driver: domain.ProviderDriverClaudeAgent, Protocol: adapter.GatewayAnthropic},
		{Driver: domain.ProviderDriverCodex, Protocol: adapter.GatewayResponses},
	}
	start := ConfigRequest{
		Env:                  map[string]string{"T3CODE_OPENGENT_MODEL_GATEWAY": "pending"},
		ModelGatewayOnly:     true,
		EntryModelEnv:        true,
		DriverPolicyEnforced: true,
		DriverPolicies:       policies,
	}
	if rec := callJSON(t, a.putConfig, start); rec.Code != http.StatusNoContent {
		t.Fatalf("putConfig: %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(a.runEnv["NO_PROXY"], "127.0.0.1") {
		t.Fatalf("NO_PROXY must pre-include loopback under EntryModelEnv, got %q", a.runEnv["NO_PROXY"])
	}

	// 1. Hot-add anthropic protocol -> NO restart!
	rec := callJSON(t, a.putModels, ModelsRequest{
		DriverPolicyEnforced: true,
		DriverPolicies:       policies,
		ModelProviders:       []adapter.ModelProvider{gatewayEntry(adapter.GatewayAnthropic, "claude-opus-5")},
	})
	var res SyncResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK || res.RestartRequired {
		t.Fatalf("hot-add anthropic: %d %s", rec.Code, rec.Body)
	}

	// 2. Hot-add responses protocol (Codex) -> syncs config.toml via OpSyncCapabilities + OpSyncModels, NO restart!
	rec = callJSON(t, a.putModels, ModelsRequest{
		DriverPolicyEnforced: true,
		DriverPolicies:       policies,
		ModelProviders: []adapter.ModelProvider{
			gatewayEntry(adapter.GatewayAnthropic, "claude-opus-5"),
			gatewayEntry(adapter.GatewayResponses, "gpt-6"),
		},
	})
	res = SyncResult{}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK || res.RestartRequired {
		t.Fatalf("hot-add responses: %d %s", rec.Code, rec.Body)
	}
	if init.capSyncs != 1 || init.lastPlan.CodexProvider == nil || !strings.HasSuffix(init.lastPlan.CodexProvider.BaseURL, "/m/responses/v1") {
		t.Fatalf("expected CodexProvider hot-synced via OpSyncCapabilities, capSyncs=%d provider=%+v", init.capSyncs, init.lastPlan.CodexProvider)
	}

	// 3. Subsequent PUT /v1/capabilities stays restart-free (NO_PROXY baseline matches!).
	capBody, _ := json.Marshal(Capabilities{Revision: 2})
	capRec := httptest.NewRecorder()
	a.putCapabilities(capRec, httptest.NewRequest(http.MethodPut, "/v1/capabilities", bytes.NewReader(capBody)))
	res = SyncResult{}
	if err := json.Unmarshal(capRec.Body.Bytes(), &res); err != nil || capRec.Code != http.StatusOK || res.RestartRequired {
		t.Fatalf("putCapabilities after hot-add: %d %s", capRec.Code, capRec.Body)
	}

	// 4. Hot-remove responses protocol -> clears CodexProvider via OpSyncCapabilities + removes codex entry, NO restart!
	rec = callJSON(t, a.putModels, ModelsRequest{
		DriverPolicyEnforced: true,
		DriverPolicies:       policies,
		ModelProviders:       []adapter.ModelProvider{gatewayEntry(adapter.GatewayAnthropic, "claude-opus-5")},
	})
	res = SyncResult{}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK || res.RestartRequired {
		t.Fatalf("hot-remove responses: %d %s", rec.Code, rec.Body)
	}
	if init.lastPlan.CodexProvider != nil {
		t.Fatalf("expected CodexProvider cleared after responses removal, got %+v", init.lastPlan.CodexProvider)
	}

	// 5. If OpSyncModels fails because the caller's context is cancelled, .codex/config.toml STILL
	// rolls back cleanly via context.WithoutCancel instead of failing on the cancelled request ctx.
	cancelCtx, cancelReq := context.WithCancel(context.Background())
	defer cancelReq()
	init.failNextModels = context.Canceled
	init.onFailNextModels = cancelReq
	cancelBody, _ := json.Marshal(ModelsRequest{
		DriverPolicyEnforced: true,
		DriverPolicies:       policies,
		ModelProviders: []adapter.ModelProvider{
			gatewayEntry(adapter.GatewayAnthropic, "claude-opus-5"),
			gatewayEntry(adapter.GatewayResponses, "gpt-6-rollback"),
		},
	})
	cancelHTTPReq := httptest.NewRequest(http.MethodPut, "/v1/models", bytes.NewReader(cancelBody)).WithContext(cancelCtx)
	rec = httptest.NewRecorder()
	a.putModels(rec, cancelHTTPReq)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on cancelled sync_models failure, got %d %s", rec.Code, rec.Body)
	}
	if init.lastPlan.CodexProvider != nil || a.provider != nil {
		t.Fatalf("expected CodexProvider rolled back to nil even after ctx cancellation, lastPlan=%+v a.provider=%+v", init.lastPlan.CodexProvider, a.provider)
	}

	// 6. Disabling a driver in DriverPolicies changes ManagedPolicy -> MUST still require restart and trim!
	rec = callJSON(t, a.putModels, ModelsRequest{
		ApplyRemovals:        true,
		DriverPolicyEnforced: true,
		DriverPolicies:       []adapter.DriverPolicy{{Driver: domain.ProviderDriverCodex, Protocol: adapter.GatewayResponses}},
		ModelProviders:       []adapter.ModelProvider{},
	})
	res = SyncResult{}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK || !res.RestartRequired || !res.ModelsTrimmed {
		t.Fatalf("disabling driver must still require restart + trim: %d %s", rec.Code, rec.Body)
	}
}

func TestPutModelsHotInstallsAndDisablesACPAgent(t *testing.T) {
	init := &hotReloadInit{managedPolicy: false}
	a := newModelAgent(t, &init.fakeInit)
	a.cfg.Init = init

	start := ConfigRequest{
		Env:              map[string]string{"T3CODE_OPENGENT_MODEL_GATEWAY": "1"},
		ModelGatewayOnly: true,
		EntryModelEnv:    true,
		ModelProviders:   []adapter.ModelProvider{gatewayEntry(adapter.GatewayAnthropic, "claude-a")},
	}
	if rec := callJSON(t, a.putConfig, start); rec.Code != http.StatusNoContent {
		t.Fatalf("putConfig: %d %s", rec.Code, rec.Body)
	}

	qwen := qwenAgent()

	// 1. Hot-enable qwen-code ACP + chat protocol -> invokes OpInstallACP + OpSyncModels, NO restart!
	rec := callJSON(t, a.putModels, ModelsRequest{
		ModelProviders: []adapter.ModelProvider{
			gatewayEntry(adapter.GatewayAnthropic, "claude-a"),
			gatewayEntry(adapter.GatewayChat, "qwen3-coder"),
		},
		ACPAgentsSet: true,
		ACPAgents:    []adapter.ACPAgent{qwen},
	})
	var res SyncResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK || res.RestartRequired {
		t.Fatalf("hot-install ACP: %d %s", rec.Code, rec.Body)
	}
	if init.acpInstalls != 1 {
		t.Fatalf("expected 1 OpInstallACP call, got %d", init.acpInstalls)
	}
	if len(res.ACPAgents) != 1 || res.ACPAgents[0].Key != qwencode.Key || res.ACPAgents[0].State != ACPReady {
		t.Fatalf("unexpected ACP statuses: %+v", res.ACPAgents)
	}
	lastReq := init.last()
	if lastReq.Op != oginit.OpSyncModels || !strings.Contains(lastReq.Files[0].Content, `"qwen-code"`) || !strings.Contains(lastReq.Files[0].Content, qwencode.EnvBaseURL) {
		t.Fatalf("expected qwen-code with entry-level env in OpSyncModels: %+v", lastReq)
	}

	// 2. Re-syncing the same ACP agent reuses the already-installed agent without re-calling OpInstallACP.
	rec = callJSON(t, a.putModels, ModelsRequest{
		ModelProviders: []adapter.ModelProvider{
			gatewayEntry(adapter.GatewayAnthropic, "claude-a"),
			gatewayEntry(adapter.GatewayChat, "qwen3-coder-next"),
		},
		ACPAgentsSet: true,
		ACPAgents:    []adapter.ACPAgent{qwen},
	})
	res = SyncResult{}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK || res.RestartRequired {
		t.Fatalf("re-sync ACP: %d %s", rec.Code, rec.Body)
	}
	if init.acpInstalls != 1 || len(res.ACPAgents) != 1 || !res.ACPAgents[0].Cached {
		t.Fatalf("expected cached ACP without re-install: installs=%d statuses=%+v", init.acpInstalls, res.ACPAgents)
	}

	// 3. Hot-disable qwen-code ACP -> removed from settings.json immediately, NO restart!
	rec = callJSON(t, a.putModels, ModelsRequest{
		ModelProviders: []adapter.ModelProvider{gatewayEntry(adapter.GatewayAnthropic, "claude-a")},
		ACPAgentsSet:   true,
		ACPAgents:      nil,
	})
	res = SyncResult{}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK || res.RestartRequired {
		t.Fatalf("hot-disable ACP: %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(init.last().Files[0].Content, `"qwen-code"`) {
		t.Fatalf("disabled qwen-code must be removed from providerInstances: %s", init.last().Files[0].Content)
	}
	if !slices.Contains(a.applied.ModelProviders[0].Models, adapter.Model{Slug: "claude-a"}) {
		t.Fatalf("expected claude-a intact: %+v", a.applied.ModelProviders)
	}

	// 4. When restart is already required (e.g. personalShrank), skip wasted live OpInstallACP.
	a.applied.PersonalLoginDrivers = []string{domain.ProviderDriverClaudeAgent}
	installsBefore := init.acpInstalls
	rec = callJSON(t, a.putModels, ModelsRequest{
		ModelProviders: []adapter.ModelProvider{
			gatewayEntry(adapter.GatewayAnthropic, "claude-a"),
			gatewayEntry(adapter.GatewayChat, "qwen3-coder"),
		},
		PersonalLoginPolicySet: true,
		PersonalLoginDrivers:   nil,
		ACPAgentsSet:           true,
		ACPAgents:              []adapter.ACPAgent{qwen},
	})
	res = SyncResult{}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK || !res.RestartRequired {
		t.Fatalf("expected restart_required when personal login policy shrank: %d %s", rec.Code, rec.Body)
	}
	if init.acpInstalls != installsBefore {
		t.Fatalf("expected zero live OpInstallACP calls on restart_required path, got %d (was %d)", init.acpInstalls, installsBefore)
	}
}
