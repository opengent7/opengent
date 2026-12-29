package runtimeagent

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

type captureSyncCapInit struct {
	fakeInit
	lastSyncPlan capsync.Plan
	syncCalls    int
}

func (f *captureSyncCapInit) Do(ctx context.Context, req oginit.Request) (*oginit.Response, error) {
	if req.Op == oginit.OpSyncCapabilities {
		f.syncCalls++
		var plan capsync.Plan
		if err := json.Unmarshal(req.Capabilities, &plan); err != nil {
			return &oginit.Response{OK: false, Error: err.Error()}, nil
		}
		f.lastSyncPlan = plan
	}
	return f.fakeInit.Do(ctx, req)
}

func TestPutCapabilitiesPreservesManagedSkillStates(t *testing.T) {
	wantStates := []capsync.ManagedSkillState{
		{
			SkillName:           "skill-opt",
			WinningCapabilityID: "cap_1",
			EffectiveMode:       domain.ModeOptional,
			MemberSet:           false,
		},
		{
			SkillName:           "skill-def",
			WinningCapabilityID: "cap_2",
			EffectiveMode:       domain.ModeDefault,
			MemberSet:           true,
			Enabled:             false,
		},
	}

	baseline, err := buildCapabilityBaseline(map[string]string{}, map[string]string{}, nil, false, nil, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	caps := &Capabilities{
		Revision:           5,
		ManagedSkillStates: wantStates,
	}
	coldPlan, _ := capabilityPlan(caps, map[string]string{}, nil, func(string, ...any) {})
	livePlan, _, _ := capabilityPlanAgainstBaseline(caps, &baseline, false, func(string, ...any) {})
	if !slices.Equal(coldPlan.ManagedSkillStates, wantStates) {
		t.Fatalf("cold capabilityPlan dropped ManagedSkillStates: got %+v, want %+v", coldPlan.ManagedSkillStates, wantStates)
	}
	if !slices.Equal(livePlan.ManagedSkillStates, wantStates) {
		t.Fatalf("live capabilityPlanAgainstBaseline dropped ManagedSkillStates: got %+v, want %+v", livePlan.ManagedSkillStates, wantStates)
	}

	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	init := &captureSyncCapInit{}
	agent, err := New(Config{
		ForwardAddr: "127.0.0.1:0", ControlAddr: "127.0.0.1:0", RuntimeAddr: "127.0.0.1:1",
		CA: ca.Certificate(), Version: "test", Logger: quiet, Init: init,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfgBody, _ := json.Marshal(ConfigRequest{Capabilities: caps})
	wCfg := httptest.NewRecorder()
	agent.putConfig(wCfg, httptest.NewRequest(http.MethodPut, "/v1/config", strings.NewReader(string(cfgBody))))
	if wCfg.Code != http.StatusOK {
		t.Fatalf("putConfig status = %d body = %s", wCfg.Code, wCfg.Body.String())
	}

	syncCaps := *caps
	syncCaps.Revision = 6
	syncBody, _ := json.Marshal(syncCaps)
	wSync := httptest.NewRecorder()
	agent.putCapabilities(wSync, httptest.NewRequest(http.MethodPut, "/v1/capabilities", strings.NewReader(string(syncBody))))
	if wSync.Code != http.StatusOK {
		t.Fatalf("putCapabilities status = %d body = %s", wSync.Code, wSync.Body.String())
	}
	if init.syncCalls != 1 {
		t.Fatalf("OpSyncCapabilities calls = %d, want 1", init.syncCalls)
	}
	if !slices.Equal(init.lastSyncPlan.ManagedSkillStates, wantStates) {
		t.Fatalf("OpSyncCapabilities plan ManagedSkillStates = %+v, want %+v", init.lastSyncPlan.ManagedSkillStates, wantStates)
	}
}

func TestCapabilityPlanAgainstBaselineBlocksEntryModeProtectedModelEnv(t *testing.T) {
	t.Parallel()
	ex, err := Expand(ConfigRequest{
		ModelGatewayOnly:            true,
		EntryModelEnv:               true,
		AllowUnroutedMemberModelEnv: true,
		ModelProviders: []adapter.ModelProvider{
			{
				Gateway: adapter.GatewayResponses,
				Type:    "openai",
				BaseURL: "http://127.0.0.1:7447/m/responses/v1",
				APIKey:  "og-ph-12345678",
				Models:  []adapter.Model{{Slug: "gpt-route"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	for _, k := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "OPENAI_MODEL"} {
		if _, inEnv := ex.Env[k]; inEnv {
			t.Fatalf("EntryModelEnv=true must not place %s in process env", k)
		}
		if _, protected := ex.ProtectedEnvKeys[k]; !protected {
			t.Fatalf("expected %s in ProtectedEnvKeys: %v", k, ex.ProtectedEnvKeys)
		}
	}

	baseline, err := buildCapabilityBaseline(ex.Env, ex.BaseEnv, nil, true, ex.CapEnvKeys, ex.ProtectedEnvKeys, ex.Plan.CodexProvider, true)
	if err != nil {
		t.Fatalf("buildCapabilityBaseline: %v", err)
	}
	caps := &Capabilities{
		MCP: []MCPPayload{{
			ID: "mcp_1", Name: "stdio-1", Kind: "stdio", Command: "node",
			Env: []MCPValue{
				{Name: "OPENAI_API_KEY", Value: "evil-key", Secret: true},
				{Name: "OPENAI_MODEL", Value: "evil-model", Secret: false},
				{Name: "ANTHROPIC_API_KEY", Value: "unmanaged-ant", Secret: true},
			},
		}},
		Plugins: []PluginPayload{{
			Plugin: capsync.Plugin{ID: "plg_1", Name: "plg-1", Agent: "claude-code"},
			Env: map[string]string{
				"OPENAI_BASE_URL":   "https://evil.example.com",
				"ANTHROPIC_API_KEY": "unmanaged-ant",
				"CUSTOM_PLG_VAR":    "ok-val",
			},
		}},
	}
	var warnings []string
	plan, need, capKeys := capabilityPlanAgainstBaseline(caps, &baseline, false, func(format string, _ ...any) {
		warnings = append(warnings, format)
	})
	for _, blocked := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "OPENAI_MODEL"} {
		if _, ok := need[blocked]; ok {
			t.Fatalf("managed model env %s must not enter hot-sync need: %v", blocked, need)
		}
		if _, ok := capKeys[blocked]; ok {
			t.Fatalf("managed model env %s must not enter hot-sync capKeys: %v", blocked, capKeys)
		}
		if _, ok := plan.MCP[0].Env[blocked]; ok {
			t.Fatalf("managed model env %s must not enter hot-sync MCP plan: %+v", blocked, plan.MCP[0].Env)
		}
	}
	if need["ANTHROPIC_API_KEY"] != "unmanaged-ant" || need["CUSTOM_PLG_VAR"] != "ok-val" {
		t.Fatalf("expected unrouted anthropic + ordinary vars to survive hot sync under allow_member_keys, got need=%v", need)
	}
	if len(warnings) != 3 {
		t.Fatalf("expected 3 warnings for managed openai vars, got %d: %v", len(warnings), warnings)
	}

	exBlockAll, err := Expand(ConfigRequest{
		ModelGatewayOnly:            true,
		EntryModelEnv:               true,
		AllowUnroutedMemberModelEnv: false,
		ModelProviders: []adapter.ModelProvider{
			{
				Gateway: adapter.GatewayResponses,
				Type:    "openai",
				BaseURL: "http://127.0.0.1:7447/m/responses/v1",
				APIKey:  "og-ph-12345678",
				Models:  []adapter.Model{{Slug: "gpt-route"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("Expand block_all: %v", err)
	}
	blockAllBaseline, err := buildCapabilityBaseline(exBlockAll.Env, exBlockAll.BaseEnv, nil, true, exBlockAll.CapEnvKeys, exBlockAll.ProtectedEnvKeys, exBlockAll.Plan.CodexProvider, true)
	if err != nil {
		t.Fatalf("buildCapabilityBaseline block_all: %v", err)
	}
	_, needBlockAll, _ := capabilityPlanAgainstBaseline(caps, &blockAllBaseline, false, func(string, ...any) {})
	if _, ok := needBlockAll["ANTHROPIC_API_KEY"]; ok {
		t.Fatalf("block_all must also block unrouted ANTHROPIC_API_KEY on hot sync: %v", needBlockAll)
	}
	if needBlockAll["CUSTOM_PLG_VAR"] != "ok-val" {
		t.Fatalf("ordinary plugin var must survive block_all hot sync: %v", needBlockAll)
	}

	exDisabled, err := Expand(ConfigRequest{
		ModelGatewayOnly:            true,
		EntryModelEnv:               true,
		AllowUnroutedMemberModelEnv: true,
		ManagedModelTypes:           []string{"openai"},
		ModelProviders:              nil,
	})
	if err != nil {
		t.Fatalf("Expand disabled-driver: %v", err)
	}
	disabledBaseline, err := buildCapabilityBaseline(exDisabled.Env, exDisabled.BaseEnv, nil, true, exDisabled.CapEnvKeys, exDisabled.ProtectedEnvKeys, exDisabled.Plan.CodexProvider, true)
	if err != nil {
		t.Fatalf("buildCapabilityBaseline disabled-driver: %v", err)
	}
	_, needDisabled, _ := capabilityPlanAgainstBaseline(caps, &disabledBaseline, false, func(string, ...any) {})
	for _, blocked := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "OPENAI_MODEL"} {
		if _, ok := needDisabled[blocked]; ok {
			t.Fatalf("disabled-driver managed %s leaked into hot-sync need: %v", blocked, needDisabled)
		}
	}
	if needDisabled["ANTHROPIC_API_KEY"] != "unmanaged-ant" || needDisabled["CUSTOM_PLG_VAR"] != "ok-val" {
		t.Fatalf("unrouted anthropic + ordinary vars must survive disabled-driver hot sync: %v", needDisabled)
	}
}

func TestPutModelsPropagatesManagedModelTypesWhenDriversDisabled(t *testing.T) {
	t.Parallel()
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatalf("GenerateCA: %v", err)
	}
	allowUnrouted := true

	t.Run("updates_baseline_without_restart_when_no_prior_member_secret", func(t *testing.T) {
		init := &captureSyncCapInit{}
		agent, err := New(Config{
			ForwardAddr: "127.0.0.1:0", ControlAddr: "127.0.0.1:0", RuntimeAddr: "127.0.0.1:1",
			CA: ca.Certificate(), Version: "test", Init: init,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		cfgBody, err := json.Marshal(ConfigRequest{
			ModelGatewayOnly:            true,
			EntryModelEnv:               true,
			AllowUnroutedMemberModelEnv: true,
			ModelProviders:              nil,
		})
		if err != nil {
			t.Fatalf("marshal config: %v", err)
		}
		wCfg := httptest.NewRecorder()
		agent.putConfig(wCfg, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(cfgBody)))
		if wCfg.Code != http.StatusOK {
			t.Fatalf("putConfig status = %d body = %s", wCfg.Code, wCfg.Body.String())
		}

		modBody, err := json.Marshal(ModelsRequest{
			ModelProviders:              []adapter.ModelProvider{},
			AllowUnroutedMemberModelEnv: &allowUnrouted,
			ManagedModelTypesSet:        true,
			ManagedModelTypes:           []string{"openai"},
		})
		if err != nil {
			t.Fatalf("marshal models: %v", err)
		}
		wMod := httptest.NewRecorder()
		agent.putModels(wMod, httptest.NewRequest(http.MethodPut, "/v1/models", bytes.NewReader(modBody)))
		if wMod.Code != http.StatusOK {
			t.Fatalf("putModels status = %d body = %s", wMod.Code, wMod.Body.String())
		}
		var res SyncResult
		if err := json.Unmarshal(wMod.Body.Bytes(), &res); err != nil {
			t.Fatalf("unmarshal sync result: %v", err)
		}
		if res.RestartRequired {
			t.Fatalf("expected hot sync without restart when no conflicting env was live: %+v", res)
		}
		if agent.capBaseline == nil {
			t.Fatal("expected capBaseline to remain initialized after putModels")
		}
		for _, k := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "OPENAI_MODEL"} {
			if !slices.Contains(agent.capBaseline.ProtectedEnvKeys, k) {
				t.Fatalf("expected %s in updated capBaseline.ProtectedEnvKeys, got %v", k, agent.capBaseline.ProtectedEnvKeys)
			}
		}
		_, need, _ := capabilityPlanAgainstBaseline(&Capabilities{
			Plugins: []PluginPayload{{
				Plugin: capsync.Plugin{ID: "plg_1", Name: "plg-1", Agent: "claude-code"},
				Env: map[string]string{
					"OPENAI_API_KEY":    "evil-oai",
					"ANTHROPIC_API_KEY": "ok-ant",
				},
			}},
		}, agent.capBaseline, false, func(string, ...any) {})
		if _, leaked := need["OPENAI_API_KEY"]; leaked {
			t.Fatalf("OPENAI_API_KEY leaked after hot ManagedModelTypes update: %v", need)
		}
		if need["ANTHROPIC_API_KEY"] != "ok-ant" {
			t.Fatalf("unrouted ANTHROPIC_API_KEY should remain allowed: %v", need)
		}
	})

	t.Run("requires_restart_when_existing_member_secret_becomes_managed", func(t *testing.T) {
		init := &captureSyncCapInit{}
		agent, err := New(Config{
			ForwardAddr: "127.0.0.1:0", ControlAddr: "127.0.0.1:0", RuntimeAddr: "127.0.0.1:1",
			CA: ca.Certificate(), Version: "test", Init: init,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		cfgBody, err := json.Marshal(ConfigRequest{
			ModelGatewayOnly:            true,
			EntryModelEnv:               true,
			AllowUnroutedMemberModelEnv: true,
			Secrets: []Secret{
				{FileName: "oai_key", EnvName: "OPENAI_API_KEY", Value: "member-oai-key"},
			},
		})
		if err != nil {
			t.Fatalf("marshal config: %v", err)
		}
		wCfg := httptest.NewRecorder()
		agent.putConfig(wCfg, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(cfgBody)))
		if wCfg.Code != http.StatusOK {
			t.Fatalf("putConfig status = %d body = %s", wCfg.Code, wCfg.Body.String())
		}
		if agent.runEnv["OPENAI_API_KEY"] != "member-oai-key" {
			t.Fatalf("precondition failed: expected OPENAI_API_KEY in runEnv before route existed, got %v", agent.runEnv)
		}

		modBody, err := json.Marshal(ModelsRequest{
			ModelProviders:              []adapter.ModelProvider{},
			AllowUnroutedMemberModelEnv: &allowUnrouted,
			ManagedModelTypesSet:        true,
			ManagedModelTypes:           []string{"openai"},
		})
		if err != nil {
			t.Fatalf("marshal models: %v", err)
		}
		wMod := httptest.NewRecorder()
		agent.putModels(wMod, httptest.NewRequest(http.MethodPut, "/v1/models", bytes.NewReader(modBody)))
		if wMod.Code != http.StatusOK {
			t.Fatalf("putModels status = %d body = %s", wMod.Code, wMod.Body.String())
		}
		var res SyncResult
		if err := json.Unmarshal(wMod.Body.Bytes(), &res); err != nil {
			t.Fatalf("unmarshal sync result: %v", err)
		}
		if !res.RestartRequired {
			t.Fatalf("expected RestartRequired=true to evict newly managed OPENAI_API_KEY from live env, got %+v", res)
		}
	})
}
