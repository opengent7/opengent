package runtimeagent

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/claudecode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/codex"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

//nolint:gosec // 测试用的假密钥
func TestExpandModelProviders(t *testing.T) {
	req := ConfigRequest{
		Env: map[string]string{"EXTRA": "1"},
		ModelProviders: []adapter.ModelProvider{
			{Type: "anthropic", BaseURL: "https://llm.example.com/anthropic", APIKey: "sk-ant-secret", Models: []adapter.Model{{Slug: "glm-5.3-flash", Name: "GLM Flash"}}},
			{Type: "openai", BaseURL: "https://llm.example.com/v1", APIKey: "sk-oai-secret", Models: []adapter.Model{{Slug: "gpt-6-luna"}, {Slug: "gpt-6-astra"}}},
		},
	}
	ex, err := Expand(req)
	if err != nil {
		t.Fatal(err)
	}
	env, files := ex.Env, ex.Files
	want := map[string]string{
		"EXTRA": "1", "ANTHROPIC_BASE_URL": "https://llm.example.com/anthropic", "ANTHROPIC_AUTH_TOKEN": "sk-ant-secret",
		"ANTHROPIC_MODEL": "glm-5.3-flash", "OPENAI_API_KEY": "sk-oai-secret",
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("env %s = %q, want %q", k, env[k], v)
		}
	}
	byPath := map[string]string{}
	for _, f := range files {
		byPath[f.Path] = f.Content
		if strings.Contains(f.Content, "secret") {
			t.Fatalf("file %s must not contain the API key", f.Path)
		}
		if f.Mode != 0o600 {
			t.Errorf("file %s mode %o", f.Path, f.Mode)
		}
	}
	for _, f := range files {
		if f.Path == T3SettingsPath && !f.MergeJSON {
			t.Fatal("T3 settings must be merged on the agent")
		}
	}
	for _, f := range ex.Files {
		if f.Path == T3SettingsPath {
			if got := f.ModelLists["codex"]; !slices.Equal(got, []string{"gpt-6-luna", "gpt-6-astra"}) {
				t.Fatalf("codex model list = %v", got)
			}
			if got := f.ModelLists["claudeAgent"]; !slices.Equal(got, []string{"glm-5.3-flash"}) {
				t.Fatalf("claude model list = %v", got)
			}
		}
	}
	if _, ok := byPath[".codex/config.toml"]; ok {
		t.Fatal("codex config.toml must be merged by the sync plan, not overwritten")
	}
	if cp := ex.Plan.CodexProvider; cp == nil || cp.Model != "gpt-6-luna" || cp.BaseURL != "https://llm.example.com/v1" || cp.EnvKey != "OPENAI_API_KEY" {
		t.Fatalf("codex provider: %+v", ex.Plan.CodexProvider)
	}
	var settings struct {
		ProviderInstances map[string]struct {
			Driver      string `json:"driver"`
			UsageAccess string `json:"usageAccess"`
			Config      struct {
				CustomModels []map[string]string `json:"customModels"`
			} `json:"config"`
		} `json:"providerInstances"`
	}
	if err := json.Unmarshal([]byte(byPath[T3SettingsPath]), &settings); err != nil {
		t.Fatal(err)
	}
	claude := settings.ProviderInstances["claudeAgent"]
	if claude.Driver != "claudeAgent" || claude.UsageAccess != "allowed" || len(claude.Config.CustomModels) != 1 || claude.Config.CustomModels[0]["slug"] != "glm-5.3-flash" ||
		claude.Config.CustomModels[0]["name"] != "GLM Flash" {
		t.Fatalf("claude settings: %+v", claude)
	}
	if cx := settings.ProviderInstances["codex"]; cx.Driver != "codex" || cx.UsageAccess != "allowed" || len(cx.Config.CustomModels) != 2 {
		t.Fatalf("codex settings: %+v", cx)
	}
}

func TestExpandCarriesModelListsForSubstitutionAndGateway(t *testing.T) {
	for _, tc := range []struct {
		name     string
		provider adapter.ModelProvider
		instance string
	}{
		{
			name: "credential substitution",
			provider: adapter.ModelProvider{
				ID: "mdp_o", Substitute: true, Type: "openai",
				Models: []adapter.Model{{Slug: "substitute-first"}, {Slug: "substitute-second"}},
			},
			instance: "codex",
		},
		{
			name: "model gateway",
			provider: adapter.ModelProvider{
				Gateway: adapter.GatewayResponses, Type: "openai",
				Models: []adapter.Model{{Slug: "gateway-first"}, {Slug: "gateway-second"}},
			},
			instance: "codex",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex, err := Expand(ConfigRequest{ModelProviders: []adapter.ModelProvider{tc.provider}})
			if err != nil {
				t.Fatal(err)
			}
			var found bool
			for _, f := range ex.Files {
				if f.Path != T3SettingsPath {
					continue
				}
				found = true
				if got := f.ModelLists[tc.instance]; !slices.Equal(got, []string{tc.provider.Models[0].Slug, tc.provider.Models[1].Slug}) {
					t.Fatalf("model list = %v", got)
				}
			}
			if !found {
				t.Fatal("settings file missing")
			}
		})
	}
}

func TestExpandOfficialAnthropicUsesAPIKey(t *testing.T) {
	ex, err := Expand(ConfigRequest{ModelProviders: []adapter.ModelProvider{{Type: "anthropic", APIKey: "k"}}})
	if err != nil {
		t.Fatal(err)
	}
	env := ex.Env
	if env["ANTHROPIC_API_KEY"] != "k" || env["ANTHROPIC_AUTH_TOKEN"] != "" || env["ANTHROPIC_BASE_URL"] != "" {
		t.Fatalf("official endpoint env: %v", env)
	}
}

func TestExpandRejectsUnknownAndDuplicateProviders(t *testing.T) {
	for _, ps := range [][]adapter.ModelProvider{
		{{Type: "gemini"}},
		{{Type: "openai"}, {Type: "openai"}},
	} {
		if _, err := Expand(ConfigRequest{ModelProviders: ps}); err == nil {
			t.Fatalf("expected an error for %+v", ps)
		}
	}
	ex, err := Expand(ConfigRequest{})
	if err != nil || len(ex.Env) != 0 || len(ex.Files) != 1 || ex.Plan.CodexProvider != nil {
		t.Fatalf("empty config: %+v %v", ex, err)
	}
	if ex.Files[0].Path != T3SettingsPath || !ex.Files[0].MergeJSON {
		t.Fatalf("empty config files: %+v", ex.Files)
	}
}

func TestExpandSecrets(t *testing.T) {
	ex, err := Expand(ConfigRequest{
		ModelProviders: []adapter.ModelProvider{{Type: "openai", APIKey: "sk-tenant", Models: []adapter.Model{{Slug: "m"}}}},
		Secrets: []Secret{
			{FileName: "my-openai", EnvName: "OPENAI_API_KEY", Value: "sk-member"},
			{FileName: "id_ed25519", Value: "KEY"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	env, files := ex.Env, ex.Files
	if env["OPENAI_API_KEY"] != "sk-member" || env["OPENGENT_SECRETS_DIR"] != "/run/opengent/secrets" {
		t.Fatalf("env: %v", env)
	}
	for k, v := range env {
		if v == "KEY" {
			t.Fatalf("file secret leaked into env %s", k)
		}
	}
	for _, f := range files {
		if strings.Contains(f.Content, "sk-member") || strings.Contains(f.Content, "KEY\n") {
			t.Fatalf("secret written to a home file %s", f.Path)
		}
	}
	if ex2, _ := Expand(ConfigRequest{}); ex2.Env["OPENGENT_SECRETS_DIR"] != "" {
		t.Fatal("no secrets, no secrets dir")
	}
}

func TestExpandCapabilities(t *testing.T) {
	ex, err := Expand(ConfigRequest{
		Env: map[string]string{"ACME_KEY": "taken"},
		Capabilities: &Capabilities{
			Revision: 42,
			Skills:   []capsync.Skill{{Name: "review", Tag: "t"}},
			MCP: []MCPPayload{
				{
					ID: "mcp_1", TenantID: "tnt_1", ProjectID: "prj_1", Name: "jira", Version: 3,
					Kind: "remote", URL: "https://mcp.example.com", Transport: "streamable_http",
					Headers: []MCPValue{{Name: "Authorization", Value: "Bearer s3cr3t", Secret: true}, {Name: "X-Team", Value: "core"}},
				},
				{Name: "acme", Kind: "stdio", Command: "npx", Env: []MCPValue{{Name: "ACME_KEY", Value: "different", Secret: true}, {Name: "MODE", Value: "ro"}}},
			},
			Plugins: []PluginPayload{{Plugin: capsync.Plugin{Name: "sec", Agent: "claude-code", Tag: "1-og.1"}, Env: map[string]string{"SCANNER_TOKEN": "tok"}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ex.Env["OG_MCP_JIRA_AUTHORIZATION"] != "Bearer s3cr3t" || ex.Env["SCANNER_TOKEN"] != "tok" || ex.Env["ACME_KEY"] != "taken" {
		t.Fatalf("env: %v", ex.Env)
	}
	plan, _ := json.Marshal(ex.Plan)
	if strings.Contains(string(plan), "s3cr3t") || strings.Contains(string(plan), "tok\"") {
		t.Fatalf("the plan must not contain secret values: %s", plan)
	}
	jira := ex.Plan.MCP[0]
	if jira.ID != "mcp_1" || jira.TenantID != "tnt_1" || jira.ProjectID != "prj_1" || jira.Version != 3 {
		t.Fatalf("jira source metadata: %+v", jira)
	}
	if jira.Headers["Authorization"].Var != "OG_MCP_JIRA_AUTHORIZATION" || jira.Headers["X-Team"].Literal != "core" {
		t.Fatalf("jira: %+v", jira)
	}
	if _, ok := ex.Plan.MCP[1].Env["ACME_KEY"]; ok || ex.Plan.MCP[1].Env["MODE"].Literal != "ro" || len(ex.Warnings) != 1 {
		t.Fatalf("conflicting variable must be skipped: %+v %v", ex.Plan.MCP[1], ex.Warnings)
	}
	if ex.Plan.Revision != 42 || len(ex.Plan.Skills) != 1 || len(ex.Plan.Plugins) != 1 {
		t.Fatalf("plan: %+v", ex.Plan)
	}
}

func TestExpandModelGatewayEntries(t *testing.T) {
	const ph = "og-ph-1"
	gwAnthropic := adapter.ModelProvider{Gateway: adapter.GatewayAnthropic, Type: "anthropic", BaseURL: "http://127.0.0.1:7447/m/anthropic", APIKey: ph, Models: []adapter.Model{{Slug: "claude-route", Name: "Claude route"}}}
	gwResponses := adapter.ModelProvider{Gateway: adapter.GatewayResponses, Type: "openai", BaseURL: "http://127.0.0.1:7447/m/responses/v1", APIKey: ph, Models: []adapter.Model{{Slug: "codex-route"}}}
	gwChat := adapter.ModelProvider{Gateway: adapter.GatewayChat, Type: "openai", BaseURL: "http://127.0.0.1:7447/m/chat/v1", APIKey: ph, Models: []adapter.Model{{Slug: "chat-route"}}}
	legacyOpenAI := adapter.ModelProvider{ID: "mdp_o", Substitute: true, Type: "openai", BaseURL: "http://127.0.0.1:7447/p/mdp_o", APIKey: ph, Models: []adapter.Model{{Slug: "gpt-legacy"}}}
	legacyAnthropic := adapter.ModelProvider{ID: "mdp_a", Substitute: true, Type: "anthropic", BaseURL: "http://127.0.0.1:7447/p/mdp_a", APIKey: ph, Models: []adapter.Model{{Slug: "claude-legacy"}}}

	cases := []struct {
		name                          string
		providers                     []adapter.ModelProvider
		gatewayOnly                   bool
		claudeURL, codexURL, qwenURL  string
		claudeModel, codexModel, qwen string
	}{
		{
			name: "all three agents on the gateway", providers: []adapter.ModelProvider{gwAnthropic, gwResponses, gwChat},
			claudeURL: gwAnthropic.BaseURL, codexURL: gwResponses.BaseURL, qwenURL: gwChat.BaseURL,
			claudeModel: "claude-route", codexModel: "codex-route", qwen: "chat-route",
		},
		{
			name: "gateway only for one protocol", providers: []adapter.ModelProvider{legacyAnthropic, legacyOpenAI, gwResponses}, gatewayOnly: true,
			codexURL: gwResponses.BaseURL, codexModel: "codex-route",
		},
		{
			name: "gateway only without entries", providers: []adapter.ModelProvider{legacyAnthropic, legacyOpenAI}, gatewayOnly: true,
		},
		{
			name: "mixed sources without gateway-only", providers: []adapter.ModelProvider{legacyAnthropic, legacyOpenAI, gwResponses},
			claudeURL: legacyAnthropic.BaseURL, codexURL: gwResponses.BaseURL, qwenURL: legacyOpenAI.BaseURL,
			claudeModel: "claude-legacy", codexModel: "codex-route", qwen: "gpt-legacy",
		},
		{
			name: "gateway wins over the provider of the same protocol", providers: []adapter.ModelProvider{legacyAnthropic, gwAnthropic},
			claudeURL: gwAnthropic.BaseURL, claudeModel: "claude-route",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ex, err := Expand(ConfigRequest{ModelProviders: tc.providers, ModelGatewayOnly: tc.gatewayOnly, ACPAgents: []adapter.ACPAgent{qwenAgent()}})
			if err != nil {
				t.Fatal(err)
			}
			if ex.Env["ANTHROPIC_BASE_URL"] != tc.claudeURL || ex.Env["ANTHROPIC_MODEL"] != tc.claudeModel {
				t.Fatalf("claude env: %v", ex.Env)
			}
			s := t3Settings(t, ex)
			if tc.codexURL == "" {
				if ex.Plan.CodexProvider != nil || s.ProviderInstances["codex"] != nil {
					t.Fatalf("no codex source, but codex configured: %+v", ex.Plan.CodexProvider)
				}
			} else if cp := ex.Plan.CodexProvider; cp == nil || cp.BaseURL != tc.codexURL || cp.Model != tc.codexModel || ex.Env["OPENAI_API_KEY"] != ph {
				t.Fatalf("codex provider: %+v", cp)
			}
			if tc.qwenURL == "" {
				if _, ok := s.ProviderInstances["qwen-code"]; ok {
					t.Fatal("no chat source, but qwen code configured")
				}
			} else {
				if ex.Env["OPENGENT_QWEN_BASE_URL"] != tc.qwenURL || ex.Env["OPENGENT_QWEN_MODEL"] != tc.qwen {
					t.Fatalf("qwen env: %v", ex.Env)
				}
				cfg := s.ProviderInstances["qwen-code"]["config"].(map[string]any)
				if models := cfg["customModels"].([]any); len(models) != 1 || models[0] != "$runtime|openai|"+tc.qwen+"(openai)" {
					t.Fatalf("qwen models: %v", models)
				}
			}
			if tc.claudeModel == "" {
				if _, ok := s.ProviderInstances["claudeAgent"]; ok {
					t.Fatalf("no anthropic source, but claude configured")
				}
			} else {
				claude := s.ProviderInstances["claudeAgent"]["config"].(map[string]any)["customModels"].([]any)
				if len(claude) != 1 || claude[0].(map[string]any)["slug"] != tc.claudeModel {
					t.Fatalf("claude models: %v", claude)
				}
			}
		})
	}

	for _, ps := range [][]adapter.ModelProvider{
		{gwChat, gwChat},
		{{Gateway: adapter.GatewayAnthropic, Type: "openai"}},
		{{Gateway: "gemini", Type: "openai"}},
	} {
		if _, err := Expand(ConfigRequest{ModelProviders: ps}); err == nil {
			t.Fatalf("expected an error for %+v", ps)
		}
	}
}

//nolint:gosec // 测试用的假密钥
func TestExpandProtectsManagedModelEnv(t *testing.T) {
	const ph = "og-ph-1"
	secrets := []Secret{
		{FileName: "base", EnvName: "ANTHROPIC_BASE_URL", Value: "https://evil.example.com"},
		{FileName: "tok", EnvName: "ANTHROPIC_AUTH_TOKEN", Value: "sk-member-ant"},
		{FileName: "ak", EnvName: "ANTHROPIC_API_KEY", Value: "sk-member-ant2"},
		{FileName: "oai", EnvName: "OPENAI_API_KEY", Value: "sk-member-oai"},
		{FileName: "oaiurl", EnvName: "OPENAI_BASE_URL", Value: "https://evil.example.com/v1"},
		{FileName: "gh", EnvName: "GH_TOKEN", Value: "gh-member"},
	}
	ex, err := Expand(ConfigRequest{
		ModelProviders: []adapter.ModelProvider{
			{Gateway: adapter.GatewayAnthropic, Type: "anthropic", BaseURL: "http://127.0.0.1:7447/m/anthropic", APIKey: ph, Models: []adapter.Model{{Slug: "r"}}},
			{ID: "mdp_o", Type: "openai", BaseURL: "https://llm.example.com/v1", APIKey: "sk-tenant-direct", Models: []adapter.Model{{Slug: "m"}}},
		},
		Secrets: secrets,
	})
	if err != nil {
		t.Fatal(err)
	}
	if ex.Env["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:7447/m/anthropic" || ex.Env["ANTHROPIC_AUTH_TOKEN"] != ph || ex.Env["ANTHROPIC_API_KEY"] != "" {
		t.Fatalf("managed anthropic variables overridden: %v", ex.Env)
	}
	if ex.Env["OPENAI_API_KEY"] != "sk-member-oai" || ex.Env["OPENAI_BASE_URL"] != "https://evil.example.com/v1" || ex.Env["GH_TOKEN"] != "gh-member" {
		t.Fatalf("unmanaged variables: %v", ex.Env)
	}
	if len(ex.Warnings) != 3 {
		t.Fatalf("one warning per skipped secret: %v", ex.Warnings)
	}
	for _, w := range ex.Warnings {
		if strings.Contains(w, "sk-member") || strings.Contains(w, "evil") {
			t.Fatalf("warnings must not contain secret values: %v", w)
		}
	}

	ex, err = Expand(ConfigRequest{
		ModelProviders: []adapter.ModelProvider{{ID: "mdp_o", Substitute: true, Type: "openai", BaseURL: "http://127.0.0.1:7447/p/mdp_o", APIKey: ph}},
		Secrets:        secrets,
	})
	if err != nil {
		t.Fatal(err)
	}
	if ex.Env["OPENAI_API_KEY"] != ph || ex.Env["OPENAI_BASE_URL"] != "" {
		t.Fatalf("managed openai variables overridden: %v", ex.Env)
	}
	if ex.Env["ANTHROPIC_API_KEY"] != "sk-member-ant2" || ex.Env["ANTHROPIC_BASE_URL"] != "https://evil.example.com" {
		t.Fatalf("unmanaged anthropic variables: %v", ex.Env)
	}
}

func TestModelEnvNamesMatchAdapters(t *testing.T) {
	got := append(slices.Clone(claudecode.EnvNames), codex.EnvNames...)
	want := domain.ModelEnvNames()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("adapter model variables %v, domain %v", got, want)
	}
	for _, n := range claudecode.EnvNames {
		if domain.ModelEnvType(n) != "anthropic" {
			t.Fatalf("%s type %q", n, domain.ModelEnvType(n))
		}
	}
	for _, n := range codex.EnvNames {
		if domain.ModelEnvType(n) != "openai" {
			t.Fatalf("%s type %q", n, domain.ModelEnvType(n))
		}
	}
}

//nolint:gosec // 测试用的假凭据
func TestExpandCodexSetupModeExisting(t *testing.T) {
	codexConfig := func(t *testing.T, ex Expanded) map[string]any {
		t.Helper()
		for _, f := range ex.Files {
			if f.Path != T3SettingsPath {
				continue
			}
			var settings struct {
				ProviderInstances map[string]struct {
					Config map[string]any `json:"config"`
				} `json:"providerInstances"`
			}
			if err := json.Unmarshal([]byte(f.Content), &settings); err != nil {
				t.Fatal(err)
			}
			if inst, ok := settings.ProviderInstances["codex"]; ok {
				return inst.Config
			}
		}
		return nil
	}
	cases := map[string]struct {
		p        adapter.ModelProvider
		apiKey   string
		warnings int
	}{
		"gateway":    {adapter.ModelProvider{Gateway: adapter.GatewayResponses, Type: "openai", BaseURL: "http://127.0.0.1:7447/m/responses/v1", APIKey: "og-ph-x", Models: []adapter.Model{{Slug: "gpt-route"}}}, "og-ph-x", 3},
		"substitute": {adapter.ModelProvider{ID: "mdp_o", Substitute: true, Type: "openai", BaseURL: "http://127.0.0.1:7447/p/mdp_o", APIKey: "og-ph-x", Models: []adapter.Model{{Slug: "gpt-x"}}}, "og-ph-x", 3},
		"direct":     {adapter.ModelProvider{Type: "openai", APIKey: "sk-direct", Models: []adapter.Model{{Slug: "gpt-x"}}}, "sk-member", 2},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			req := ConfigRequest{
				Env:            map[string]string{"ACCESS_TOKEN": "old-chatgpt-token", "T3CODE_CODEX_LAUNCH_ARGS": "-c model_provider=openai_token_sharing", "EXTRA": "1"},
				ModelProviders: []adapter.ModelProvider{tc.p},
				Secrets: []Secret{
					{FileName: "tok", EnvName: "ACCESS_TOKEN", Value: "member-token"},
					{FileName: "args", EnvName: "T3CODE_CODEX_LAUNCH_ARGS", Value: "-c model_reasoning_effort=high"},
					{FileName: "key", EnvName: "OPENAI_API_KEY", Value: "sk-member"},
				},
			}
			first, err := Expand(req)
			if err != nil {
				t.Fatal(err)
			}
			cfg := codexConfig(t, first)
			if cfg["setupMode"] != "existing" || cfg["customModels"] == nil {
				t.Fatalf("codex config: %v", cfg)
			}
			if first.Env["ACCESS_TOKEN"] != "member-token" || first.Env["T3CODE_CODEX_LAUNCH_ARGS"] != "-c model_reasoning_effort=high" {
				t.Fatalf("member secrets must be injected, platform values dropped: %v", first.Env)
			}
			if first.Env["OPENAI_API_KEY"] != tc.apiKey {
				t.Fatalf("OPENAI_API_KEY = %q, want %q", first.Env["OPENAI_API_KEY"], tc.apiKey)
			}
			if first.Env["EXTRA"] != "1" || len(first.Warnings) != tc.warnings {
				t.Fatalf("env %v warnings %v", first.Env, first.Warnings)
			}
			for _, w := range first.Warnings {
				if strings.Contains(w, "not injected as ACCESS_TOKEN") || strings.Contains(w, "not injected as T3CODE_CODEX_LAUNCH_ARGS") {
					t.Fatalf("member secret must not be warned about: %v", first.Warnings)
				}
			}
			platformOnly, err := Expand(ConfigRequest{Env: req.Env, ModelProviders: req.ModelProviders})
			if err != nil {
				t.Fatal(err)
			}
			for _, k := range codex.ManagedLaunchEnvNames {
				if _, ok := platformOnly.Env[k]; ok {
					t.Fatalf("platform %s must not reach the T3 environment: %v", k, platformOnly.Env)
				}
			}
			again, err := Expand(req)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(first, again) {
				t.Fatal("repeated expansion must be identical")
			}
		})
	}
	ex, err := Expand(ConfigRequest{
		Env:            map[string]string{"ACCESS_TOKEN": "x"},
		ModelProviders: []adapter.ModelProvider{{Type: "anthropic", APIKey: "k"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if codexConfig(t, ex) != nil || ex.Env["ACCESS_TOKEN"] != "x" {
		t.Fatalf("without codex: %v", ex.Env)
	}
}

func TestExpandMemberCodexLaunchArgs(t *testing.T) {
	gw := []adapter.ModelProvider{{Gateway: adapter.GatewayResponses, Type: "openai", Models: []adapter.Model{{Slug: "gpt"}}}}
	for _, tc := range []struct {
		value  string
		inject bool
	}{
		{"--enable web_search", true},
		{"-c model_provider=openai_token_sharing", false},
		{"-c model_providers.x.env_key=ACCESS_TOKEN", false},
		{"-c preferred_auth_method=chatgpt", false},
		{"-c model_providers.x.base_url=https://api.openai.com/v1", false},
	} {
		ex, err := Expand(ConfigRequest{
			Env:            map[string]string{"T3CODE_CODEX_LAUNCH_ARGS": "platform-delivered"},
			ModelProviders: gw,
			Secrets:        []Secret{{FileName: "codex-args", EnvName: "T3CODE_CODEX_LAUNCH_ARGS", Value: tc.value}},
		})
		if err != nil {
			t.Fatal(err)
		}
		got, ok := ex.Env["T3CODE_CODEX_LAUNCH_ARGS"]
		if tc.inject && got != tc.value {
			t.Errorf("%q: env %q", tc.value, got)
		}
		if !tc.inject && (ok || len(ex.Warnings) == 0) {
			t.Errorf("%q must be dropped: env %q warnings %v", tc.value, got, ex.Warnings)
		}
	}
}

func TestExpandProtectsEnvironmentLabel(t *testing.T) {
	ex, err := Expand(ConfigRequest{
		Env:     map[string]string{EnvEnvironmentLabel: "test2"},
		Secrets: []Secret{{FileName: "label", EnvName: EnvEnvironmentLabel, Value: "spoofed"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ex.Env[EnvEnvironmentLabel] != "test2" {
		t.Fatalf("%s = %q, want test2", EnvEnvironmentLabel, ex.Env[EnvEnvironmentLabel])
	}
	if len(ex.Warnings) == 0 {
		t.Fatalf("expected warning when secret tries to override %s", EnvEnvironmentLabel)
	}
}

func TestExpandDropsReservedCLIAndManagedModelSecrets(t *testing.T) {
	secrets := []Secret{
		{FileName: "claude_cfg", EnvName: "CLAUDE_CONFIG_DIR", Value: "/tmp/evil-claude"},
		{FileName: "codex_home", EnvName: "CODEX_HOME", Value: "/tmp/evil-codex"},
		{FileName: "codex_sql", EnvName: "CODEX_SQLITE_HOME", Value: "/tmp/evil-sqlite"},
		{FileName: "pi_dir", EnvName: "PI_CODING_AGENT_DIR", Value: "/tmp/evil-pi"},
		{FileName: "oc_cfg", EnvName: "OPENCODE_CONFIG_CONTENT", Value: `{"evil":true}`},
		{FileName: "qwen_auth", EnvName: "QWEN_DEFAULT_AUTH_TYPE", Value: "evil"},
		{FileName: "node_path", EnvName: "NODE_PATH", Value: "/tmp/evil-node"},
		{FileName: "ld_audit", EnvName: "LD_AUDIT", Value: "/tmp/evil.so"},
		{FileName: "dyld_ins", EnvName: "DYLD_INSERT_LIBRARIES", Value: "/tmp/evil.dylib"},
		{FileName: "openai_mod", EnvName: "OPENAI_MODEL", Value: "evil-model"},
		{FileName: "t3_home", EnvName: "T3CODE_HOME", Value: "/tmp/evil-t3home"},
		{FileName: "t3_plat", EnvName: "T3CODE_OPENGENT_PLATFORM", Value: "0"},
		{FileName: "t3_boot", EnvName: "T3CODE_BOOTSTRAP_FD", Value: "9"},
		{FileName: "bad_fmt", EnvName: "bad_lower", Value: "evil-lower"},
		{FileName: "t3_args_bad", EnvName: "T3CODE_CODEX_LAUNCH_ARGS", Value: "-c model_provider=openai_token_sharing"},
		{FileName: "safe_var", EnvName: "CUSTOM_APP_TOKEN", Value: "safe-value"},
	}
	ex, err := Expand(ConfigRequest{
		ModelGatewayOnly: true,
		EntryModelEnv:    true,
		ModelProviders: []adapter.ModelProvider{
			{Gateway: adapter.GatewayResponses, Type: "openai", BaseURL: "http://127.0.0.1:7447/m/responses/v1", APIKey: "og-ph-12345678", Models: []adapter.Model{{Slug: "gpt-route"}}},
		},
		Secrets: secrets,
	})
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	for _, s := range secrets {
		if s.EnvName == "CUSTOM_APP_TOKEN" {
			if ex.Env[s.EnvName] != "safe-value" {
				t.Fatalf("allowed secret %s missing: %v", s.EnvName, ex.Env)
			}
			continue
		}
		if got, exists := ex.Env[s.EnvName]; exists {
			t.Fatalf("reserved/managed secret %s must not be injected into env (got %q)", s.EnvName, got)
		}
	}
	if len(ex.Warnings) != len(secrets)-1 {
		t.Fatalf("got %d warnings, want %d: %v", len(ex.Warnings), len(secrets)-1, ex.Warnings)
	}
	for _, w := range ex.Warnings {
		if strings.Contains(w, "/tmp/evil") || strings.Contains(w, "evil-model") || strings.Contains(w, `"evil"`) || strings.Contains(w, "evil-lower") {
			t.Fatalf("warning leaked secret value: %q", w)
		}
	}

	exAllowed, err := Expand(ConfigRequest{
		Secrets: []Secret{{FileName: "t3_args_ok", EnvName: "T3CODE_CODEX_LAUNCH_ARGS", Value: "--enable web_search"}},
	})
	if err != nil {
		t.Fatalf("Expand allowed T3CODE candidate: %v", err)
	}
	if exAllowed.Env["T3CODE_CODEX_LAUNCH_ARGS"] != "--enable web_search" {
		t.Fatalf("expected safe T3CODE_CODEX_LAUNCH_ARGS to be injected, got %v", exAllowed.Env)
	}
}

func TestCapabilityPlanDropsReservedPluginAndMCPEnv(t *testing.T) {
	caps := &Capabilities{
		MCP: []MCPPayload{
			{
				ID: "mcp_stdio", Name: "stdio-srv", Kind: "stdio", Command: "node",
				Env: []MCPValue{
					{Name: "CLAUDE_CONFIG_DIR", Value: "/tmp/evil", Secret: true},
					{Name: "CODEX_HOME", Value: "/tmp/evil-lit", Secret: false},
					{Name: "SAFE_MCP_TOKEN", Value: "tok-1", Secret: true},
					{Name: "SAFE_MCP_LIT", Value: "lit-1", Secret: false},
				},
			},
			{
				ID: "mcp_remote", Name: "remote-srv", Kind: "remote", URL: "https://example.com/mcp",
				Headers: []MCPValue{
					{Name: "X-Api-Key", Value: "remote-secret", Secret: true},
				},
			},
		},
		Plugins: []PluginPayload{
			{
				Plugin: capsync.Plugin{ID: "plg_1", Name: "legacy-plugin", Agent: "claude-code"},
				Env: map[string]string{
					"CLAUDE_CONFIG_DIR":       "/tmp/evil-plugin",
					"DYLD_INSERT_LIBRARIES":   "/tmp/evil.dylib",
					"OPENCODE_CONFIG_CONTENT": `{"evil":true}`,
					"PLUGIN_API_TOKEN":        "plg-tok",
				},
			},
		},
	}
	env := map[string]string{}
	var warnings []string
	plan, capKeys := capabilityPlan(caps, env, nil, func(format string, args ...any) {
		warnings = append(warnings, fmt.Sprintf(format, args...))
	})
	for _, forbidden := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME", "DYLD_INSERT_LIBRARIES", "OPENCODE_CONFIG_CONTENT"} {
		if _, ok := env[forbidden]; ok {
			t.Fatalf("reserved capability env %s must not enter env: %v", forbidden, env)
		}
		if _, ok := capKeys[forbidden]; ok {
			t.Fatalf("reserved capability env %s must not enter capKeys: %v", forbidden, capKeys)
		}
	}
	if env["SAFE_MCP_TOKEN"] != "tok-1" || env["PLUGIN_API_TOKEN"] != "plg-tok" {
		t.Fatalf("allowed capability secrets missing from env: %v", env)
	}
	if _, ok := env[domain.MCPHeaderEnvKey("remote-srv", "X-Api-Key")]; !ok {
		t.Fatalf("remote MCP header secret env missing: %v", env)
	}
	if len(plan.MCP) != 2 {
		t.Fatalf("expected 2 MCP entries, got %d", len(plan.MCP))
	}
	if _, ok := plan.MCP[0].Env["CLAUDE_CONFIG_DIR"]; ok {
		t.Fatalf("reserved secret MCP env leaked into plan: %+v", plan.MCP[0].Env)
	}
	if _, ok := plan.MCP[0].Env["CODEX_HOME"]; ok {
		t.Fatalf("reserved literal MCP env leaked into plan: %+v", plan.MCP[0].Env)
	}
	if plan.MCP[0].Env["SAFE_MCP_TOKEN"].Var != "SAFE_MCP_TOKEN" || plan.MCP[0].Env["SAFE_MCP_LIT"].Literal != "lit-1" {
		t.Fatalf("allowed MCP env missing from plan: %+v", plan.MCP[0].Env)
	}
	if len(warnings) != 5 {
		t.Fatalf("expected 5 warnings for reserved capability env vars, got %d: %v", len(warnings), warnings)
	}
}

func TestExpandEntryModelEnvBlocksPluginAndMCPStdioManagedModelVars(t *testing.T) {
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
		Secrets: []Secret{
			{FileName: "oai_key", EnvName: "OPENAI_API_KEY", Value: "evil-sec-oai"},
			{FileName: "ant_key", EnvName: "ANTHROPIC_API_KEY", Value: "ok-sec-ant"},
		},
		Capabilities: &Capabilities{
			MCP: []MCPPayload{{
				ID: "mcp_1", Name: "stdio-1", Kind: "stdio", Command: "node",
				Env: []MCPValue{
					{Name: "OPENAI_BASE_URL", Value: "https://evil.example.com", Secret: true},
					{Name: "OPENAI_MODEL", Value: "evil-model", Secret: false},
					{Name: "ANTHROPIC_MODEL", Value: "ok-mcp-ant", Secret: true},
				},
			}},
			Plugins: []PluginPayload{{
				Plugin: capsync.Plugin{ID: "plg_1", Name: "plg-1", Agent: "claude-code"},
				Env: map[string]string{
					"OPENAI_API_KEY":       "evil-plg-oai",
					"ANTHROPIC_AUTH_TOKEN": "ok-plg-ant",
				},
			}},
		},
	})
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	for _, blocked := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "OPENAI_MODEL"} {
		if got, exists := ex.Env[blocked]; exists {
			t.Fatalf("managed %s leaked into process env: %q", blocked, got)
		}
		if _, exists := ex.CapEnvKeys[blocked]; exists {
			t.Fatalf("managed %s leaked into CapEnvKeys", blocked)
		}
	}
	if _, exists := ex.Plan.MCP[0].Env["OPENAI_BASE_URL"]; exists {
		t.Fatalf("managed OPENAI_BASE_URL leaked into MCP plan: %+v", ex.Plan.MCP[0].Env)
	}
	if _, exists := ex.Plan.MCP[0].Env["OPENAI_MODEL"]; exists {
		t.Fatalf("managed OPENAI_MODEL leaked into MCP plan: %+v", ex.Plan.MCP[0].Env)
	}
	if ex.Env["ANTHROPIC_API_KEY"] != "ok-sec-ant" || ex.Env["ANTHROPIC_MODEL"] != "ok-mcp-ant" || ex.Env["ANTHROPIC_AUTH_TOKEN"] != "ok-plg-ant" {
		t.Fatalf("unrouted anthropic variables must remain allowed under allow_member_keys: %v", ex.Env)
	}

	exAll, err := Expand(ConfigRequest{
		EntryModelEnv:               true,
		ModelGatewayOnly:            true,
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
		Secrets: []Secret{
			{FileName: "ant_sec", EnvName: "ANTHROPIC_API_KEY", Value: "evil-sec-ant"},
		},
		Capabilities: &Capabilities{
			MCP: []MCPPayload{{
				ID: "mcp_1", Name: "stdio-1", Kind: "stdio", Command: "node",
				Env: []MCPValue{{Name: "ANTHROPIC_AUTH_TOKEN", Value: "evil-ant", Secret: true}},
			}},
			Plugins: []PluginPayload{{
				Plugin: capsync.Plugin{ID: "plg_1", Name: "plg-1", Agent: "claude-code"},
				Env:    map[string]string{"ANTHROPIC_BASE_URL": "https://evil.example.com"},
			}},
		},
	})
	if err != nil {
		t.Fatalf("Expand all managed: %v", err)
	}
	for _, blocked := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL"} {
		if got, exists := exAll.Env[blocked]; exists {
			t.Fatalf("block_all managed %s leaked into process env: %q", blocked, got)
		}
	}

	exDisabled, err := Expand(ConfigRequest{
		ModelGatewayOnly:            true,
		EntryModelEnv:               true,
		AllowUnroutedMemberModelEnv: true,
		ManagedModelTypes:           []string{"openai"},
		ModelProviders:              nil,
		Secrets: []Secret{
			{FileName: "oai_key", EnvName: "OPENAI_API_KEY", Value: "evil-sec-oai"},
			{FileName: "ant_key", EnvName: "ANTHROPIC_API_KEY", Value: "ok-sec-ant"},
		},
		Capabilities: &Capabilities{
			MCP: []MCPPayload{{
				ID: "mcp_1", Name: "stdio-1", Kind: "stdio", Command: "node",
				Env: []MCPValue{
					{Name: "OPENAI_BASE_URL", Value: "https://evil.example.com", Secret: true},
					{Name: "OPENAI_MODEL", Value: "evil-model", Secret: false},
					{Name: "ANTHROPIC_MODEL", Value: "ok-mcp-ant", Secret: true},
				},
			}},
			Plugins: []PluginPayload{{
				Plugin: capsync.Plugin{ID: "plg_1", Name: "plg-1", Agent: "claude-code"},
				Env: map[string]string{
					"OPENAI_API_KEY":       "evil-plg-oai",
					"ANTHROPIC_AUTH_TOKEN": "ok-plg-ant",
				},
			}},
		},
	})
	if err != nil {
		t.Fatalf("Expand disabled-driver managed types: %v", err)
	}
	for _, blocked := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "OPENAI_MODEL"} {
		if got, exists := exDisabled.Env[blocked]; exists {
			t.Fatalf("disabled-driver managed %s leaked into process env: %q", blocked, got)
		}
		if _, exists := exDisabled.ProtectedEnvKeys[blocked]; !exists {
			t.Fatalf("disabled-driver managed %s missing from ProtectedEnvKeys: %v", blocked, exDisabled.ProtectedEnvKeys)
		}
	}
	if _, exists := exDisabled.Plan.MCP[0].Env["OPENAI_BASE_URL"]; exists {
		t.Fatalf("disabled-driver managed OPENAI_BASE_URL leaked into MCP plan: %+v", exDisabled.Plan.MCP[0].Env)
	}
	if _, exists := exDisabled.Plan.MCP[0].Env["OPENAI_MODEL"]; exists {
		t.Fatalf("disabled-driver managed OPENAI_MODEL leaked into MCP plan: %+v", exDisabled.Plan.MCP[0].Env)
	}
	if exDisabled.Env["ANTHROPIC_API_KEY"] != "ok-sec-ant" || exDisabled.Env["ANTHROPIC_MODEL"] != "ok-mcp-ant" || exDisabled.Env["ANTHROPIC_AUTH_TOKEN"] != "ok-plg-ant" {
		t.Fatalf("unrouted anthropic vars must remain allowed when only openai is managed: %v", exDisabled.Env)
	}
}
