package runtimeagent

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

func decodeProviderInstances(t *testing.T, ex Expanded) (map[string]map[string]any, map[string][]string) {
	t.Helper()
	for _, f := range ex.Files {
		if f.Path != T3SettingsPath {
			continue
		}
		var doc struct {
			ProviderInstances map[string]map[string]any `json:"providerInstances"`
		}
		if err := json.Unmarshal([]byte(f.Content), &doc); err != nil {
			t.Fatalf("decode %s: %v", T3SettingsPath, err)
		}
		return doc.ProviderInstances, f.ModelLists
	}
	t.Fatalf("missing %s in expanded files", T3SettingsPath)
	return nil, nil
}

func TestExpandDriverPolicyDisablesBuiltinCodexAndAllProviders(t *testing.T) {
	providers := []adapter.ModelProvider{
		{
			Gateway: adapter.GatewayAnthropic, Type: "anthropic",
			BaseURL: "http://127.0.0.1:18080/m/anthropic", APIKey: "og-ph-secret",
			Models: []adapter.Model{{Slug: "claude-sonnet", Name: "Claude Sonnet"}},
		},
		{
			Gateway: adapter.GatewayResponses, Type: "openai",
			BaseURL: "http://127.0.0.1:18080/m/responses/v1", APIKey: "og-ph-secret",
			Models: []adapter.Model{{Slug: "gpt-5", Name: "GPT-5"}},
		},
	}

	// Only claudeAgent enabled (codex disabled by tenant)
	ex, err := Expand(ConfigRequest{
		ModelGatewayOnly:     true,
		ModelProviders:       providers,
		DriverPolicyEnforced: true,
		DriverPolicies:       []adapter.DriverPolicy{{Driver: domain.ProviderDriverClaudeAgent, Protocol: adapter.GatewayAnthropic}},
	})
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	insts, lists := decodeProviderInstances(t, ex)
	if _, ok := insts["claudeAgent"]; !ok {
		t.Fatal("expected claudeAgent in providerInstances")
	}
	if _, ok := insts["codex"]; ok {
		t.Fatal("disabled codex must not appear in providerInstances")
	}
	if ex.Plan.CodexProvider != nil {
		t.Fatalf("disabled codex must not populate Plan.CodexProvider: %+v", ex.Plan.CodexProvider)
	}
	if _, ok := ex.Env["OPENAI_API_KEY"]; ok {
		t.Fatal("disabled codex must not set OPENAI_API_KEY")
	}
	if !slices.Equal(lists["claudeAgent"], []string{"claude-sonnet"}) {
		t.Fatalf("claudeAgent model list = %v", lists["claudeAgent"])
	}

	// All providers disabled -> empty providerInstances, clean boot for terminal/files/IDE
	exEmpty, err := Expand(ConfigRequest{
		ModelGatewayOnly:     true,
		ModelProviders:       providers,
		DriverPolicyEnforced: true,
		DriverPolicies:       nil,
	})
	if err != nil {
		t.Fatalf("Expand all disabled: %v", err)
	}
	emptyInsts, emptyLists := decodeProviderInstances(t, exEmpty)
	if len(emptyInsts) != 0 {
		t.Fatalf("expected empty providerInstances when all drivers disabled, got %v", emptyInsts)
	}
	if len(emptyLists) != 0 {
		t.Fatalf("expected empty ModelLists when all drivers disabled, got %v", emptyLists)
	}
}

func TestExpandDriverPolicyOpenCodeAndPiAdapters(t *testing.T) {
	placeholder := "og-ph-1234567890abcdef"
	providers := []adapter.ModelProvider{
		{
			Gateway: adapter.GatewayAnthropic, Type: "anthropic",
			BaseURL: "http://127.0.0.1:19000/m/anthropic", APIKey: placeholder,
			Models: []adapter.Model{
				{Slug: "claude-a", Name: "Claude A"},
				{Slug: "claude-b", Name: "Claude B"},
			},
		},
		{
			Gateway: adapter.GatewayChat, Type: "openai",
			BaseURL: "http://127.0.0.1:19000/m/chat/v1", APIKey: placeholder,
			Models: []adapter.Model{
				{Slug: "gpt-a", Name: "GPT A"},
				{Slug: "gpt-b", Name: "GPT B"},
			},
		},
	}

	ex, err := Expand(ConfigRequest{
		ModelGatewayOnly:     true,
		ModelProviders:       providers,
		DriverPolicyEnforced: true,
		DriverPolicies: []adapter.DriverPolicy{
			{Driver: domain.ProviderDriverOpenCode, Protocol: adapter.GatewayAnthropic, DefaultModel: "claude-b"},
			{Driver: domain.ProviderDriverPi, Protocol: adapter.GatewayChat, DefaultModel: "gpt-b"},
		},
		Secrets: []Secret{
			{FileName: "evil_oc", EnvName: domain.OpenCodeConfigEnv, Value: "{}"},
			{FileName: "evil_oc_key", EnvName: domain.OpenCodeAPIKeyEnv, Value: "stolen"},
			{FileName: "evil_pi_key", EnvName: domain.PiAPIKeyEnv, Value: "stolen"},
		},
	})
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}

	insts, lists := decodeProviderInstances(t, ex)
	if _, ok := insts["claudeAgent"]; ok {
		t.Fatal("claudeAgent was not enabled in DriverPolicies")
	}
	if _, ok := insts["codex"]; ok {
		t.Fatal("codex was not enabled in DriverPolicies")
	}

	// OpenCode assertions
	ocInst, ok := insts[domain.ProviderDriverOpenCode]
	if !ok {
		t.Fatal("missing opencode in providerInstances")
	}
	ocCfg, _ := ocInst["config"].(map[string]any)
	if ocCfg["serverUrl"] != "" {
		t.Fatalf("opencode serverUrl = %v, want empty string", ocCfg["serverUrl"])
	}
	if !slices.Equal(lists[domain.ProviderDriverOpenCode], []string{"opengent/claude-b", "opengent/claude-a"}) {
		t.Fatalf("opencode ModelLists = %v", lists[domain.ProviderDriverOpenCode])
	}
	if ex.Env[domain.OpenCodeAPIKeyEnv] != placeholder {
		t.Fatalf("OPENGENT_OPENCODE_API_KEY = %q, want placeholder", ex.Env[domain.OpenCodeAPIKeyEnv])
	}
	ocJSON := ex.Env[domain.OpenCodeConfigEnv]
	if strings.Contains(ocJSON, placeholder) {
		t.Fatal("OPENCODE_CONFIG_CONTENT must reference env var, never embed raw key/placeholder")
	}
	if !strings.Contains(ocJSON, `"baseURL":"http://127.0.0.1:19000/m/anthropic/v1"`) ||
		!strings.Contains(ocJSON, `"npm":"@ai-sdk/anthropic"`) ||
		!strings.Contains(ocJSON, `"model":"opengent/claude-b"`) {
		t.Fatalf("unexpected OPENCODE_CONFIG_CONTENT: %s", ocJSON)
	}

	// Pi assertions
	if _, ok := insts[domain.ProviderDriverPi]; !ok {
		t.Fatal("missing pi in providerInstances")
	}
	if !slices.Equal(lists[domain.ProviderDriverPi], []string{"opengent/gpt-b", "opengent/gpt-a"}) {
		t.Fatalf("pi ModelLists = %v", lists[domain.ProviderDriverPi])
	}
	if ex.Env[domain.PiAPIKeyEnv] != placeholder {
		t.Fatalf("OPENGENT_PI_API_KEY = %q, want placeholder", ex.Env[domain.PiAPIKeyEnv])
	}
	var piModelsContent string
	for _, f := range ex.Files {
		if f.Path == domain.PiModelsFilePath {
			piModelsContent = f.Content
		}
	}
	if piModelsContent == "" {
		t.Fatalf("missing %s file for pi adapter", domain.PiModelsFilePath)
	}
	if strings.Contains(piModelsContent, placeholder) {
		t.Fatal(".pi/agent/models.json must never contain literal credential")
	}
	if !strings.Contains(piModelsContent, `"api": "openai-completions"`) ||
		!strings.Contains(piModelsContent, `"baseUrl": "http://127.0.0.1:19000/m/chat/v1"`) ||
		!strings.Contains(piModelsContent, `"apiKey": "$OPENGENT_PI_API_KEY"`) {
		t.Fatalf("unexpected .pi/agent/models.json:\n%s", piModelsContent)
	}

	// Verify all managed env secret overrides were blocked with warnings
	if len(ex.Warnings) != 3 {
		t.Fatalf("expected 3 secret override warnings, got %d: %v", len(ex.Warnings), ex.Warnings)
	}
}

func TestPutModelsPropagatesDriverPolicyChangesAndTrimsDisabledDriver(t *testing.T) {
	init := &fakeInit{}
	a := newModelAgent(t, init)

	// Boot with both claudeAgent and opencode sharing the anthropic gateway protocol.
	start := ConfigRequest{
		Env:                  map[string]string{"T3CODE_OPENGENT_MODEL_GATEWAY": "1"},
		ModelGatewayOnly:     true,
		DriverPolicyEnforced: true,
		DriverPolicies: []adapter.DriverPolicy{
			{Driver: domain.ProviderDriverClaudeAgent, Protocol: adapter.GatewayAnthropic},
			{Driver: domain.ProviderDriverOpenCode, Protocol: adapter.GatewayAnthropic},
		},
		ModelProviders: []adapter.ModelProvider{
			gatewayEntry(adapter.GatewayAnthropic, "claude-a", "claude-b"),
		},
	}
	if rec := callJSON(t, a.putConfig, start); rec.Code != http.StatusNoContent {
		t.Fatalf("put config: %d %s", rec.Code, rec.Body)
	}

	// Repro A (R2): disable claudeAgent while opencode still needs anthropic.
	// Gateway ModelProviders list is unchanged, but DriverPolicies changed -> MUST report RestartRequired and trim claudeAgent models!
	rec := callJSON(t, a.putModels, ModelsRequest{
		ApplyRemovals:        true,
		DriverPolicyEnforced: true,
		DriverPolicies: []adapter.DriverPolicy{
			{Driver: domain.ProviderDriverOpenCode, Protocol: adapter.GatewayAnthropic},
		},
		ModelProviders: []adapter.ModelProvider{
			gatewayEntry(adapter.GatewayAnthropic, "claude-a", "claude-b"),
		},
	})
	var res SyncResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("put models (disable claudeAgent): %d %s", rec.Code, rec.Body)
	}
	if !res.RestartRequired || !res.ModelsTrimmed {
		t.Fatalf("expected RestartRequired=true and ModelsTrimmed=true when disabling claudeAgent, got %+v", res)
	}
	lastFile := init.last().Files[0]
	if len(lastFile.ModelLists[domain.ProviderDriverClaudeAgent]) != 0 {
		t.Fatalf("expected claudeAgent model list to be emptied immediately, got %v", lastFile.ModelLists[domain.ProviderDriverClaudeAgent])
	}
	if !slices.Equal(lastFile.ModelLists[domain.ProviderDriverOpenCode], []string{"opengent/claude-a", "opengent/claude-b"}) {
		t.Fatalf("opencode model list should remain intact, got %v", lastFile.ModelLists[domain.ProviderDriverOpenCode])
	}

	// Repro B (R2): enable pi on the already-present anthropic protocol -> MUST report RestartRequired=true!
	rec = callJSON(t, a.putModels, ModelsRequest{
		DriverPolicyEnforced: true,
		DriverPolicies: []adapter.DriverPolicy{
			{Driver: domain.ProviderDriverClaudeAgent, Protocol: adapter.GatewayAnthropic},
			{Driver: domain.ProviderDriverOpenCode, Protocol: adapter.GatewayAnthropic},
			{Driver: domain.ProviderDriverPi, Protocol: adapter.GatewayAnthropic},
		},
		ModelProviders: []adapter.ModelProvider{
			gatewayEntry(adapter.GatewayAnthropic, "claude-a", "claude-b"),
		},
	})
	res = SyncResult{}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("put models (enable pi): %d %s", rec.Code, rec.Body)
	}
	if !res.RestartRequired {
		t.Fatalf("expected RestartRequired=true when enabling pi on existing protocol, got %+v", res)
	}
}
