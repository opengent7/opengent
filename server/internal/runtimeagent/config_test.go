package runtimeagent

import (
	"encoding/json"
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
		// 密钥只能出现在环境变量中，不能写入家目录中的文件。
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
	// Codex 的 config.toml 不再整份写入，改由同步计划合并托管键（保留成员的设置）。
	if _, ok := byPath[".codex/config.toml"]; ok {
		t.Fatal("codex config.toml must be merged by the sync plan, not overwritten")
	}
	if cp := ex.Plan.CodexProvider; cp == nil || cp.Model != "gpt-6-luna" || cp.BaseURL != "https://llm.example.com/v1" || cp.EnvKey != "OPENAI_API_KEY" {
		t.Fatalf("codex provider: %+v", ex.Plan.CodexProvider)
	}
	var settings struct {
		ProviderInstances map[string]struct {
			Driver string `json:"driver"`
			Config struct {
				CustomModels []map[string]string `json:"customModels"`
			} `json:"config"`
		} `json:"providerInstances"`
	}
	if err := json.Unmarshal([]byte(byPath[T3SettingsPath]), &settings); err != nil {
		t.Fatal(err)
	}
	claude := settings.ProviderInstances["claudeAgent"]
	if claude.Driver != "claudeAgent" || len(claude.Config.CustomModels) != 1 || claude.Config.CustomModels[0]["slug"] != "glm-5.3-flash" ||
		claude.Config.CustomModels[0]["name"] != "GLM Flash" {
		t.Fatalf("claude settings: %+v", claude)
	}
	if cx := settings.ProviderInstances["codex"]; cx.Driver != "codex" || len(cx.Config.CustomModels) != 2 {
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
	// 绑定的 env 密钥覆盖供应商的同名变量；file 密钥不进入环境变量，也不写入家目录。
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
	// 密钥进入环境变量，计划中只有变量名；冲突的变量跳过并警告。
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

// TestExpandModelGatewayEntries 覆盖模型网关条目（M6 L）：按 T3 Provider 实例取所用协议的来源，网关条目优先于同协议的
// 模型供应商；网关专用模式（model_gateway_only）下忽略模型供应商，没有网关条目的协议没有模型；同协议的网关条目重复或
// 类型不符时报错。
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
			// 网关只有 responses：Codex 走网关，Claude Code 与 Qwen Code 没有模型。
			name: "gateway only for one protocol", providers: []adapter.ModelProvider{legacyAnthropic, legacyOpenAI, gwResponses}, gatewayOnly: true,
			codexURL: gwResponses.BaseURL, codexModel: "codex-route",
		},
		{
			// 网关专用模式且没有网关条目（无路由组，或部署 / Runtime 不能经网关）：即使请求中带了模型供应商也不使用。
			name: "gateway only without entries", providers: []adapter.ModelProvider{legacyAnthropic, legacyOpenAI}, gatewayOnly: true,
		},
		{
			// 未标记网关专用（旧版控制面）：没有网关条目的协议仍用模型供应商。
			name: "mixed sources without gateway-only", providers: []adapter.ModelProvider{legacyAnthropic, legacyOpenAI, gwResponses},
			claudeURL: legacyAnthropic.BaseURL, codexURL: gwResponses.BaseURL, qwenURL: legacyOpenAI.BaseURL,
			claudeModel: "claude-legacy", codexModel: "codex-route", qwen: "gpt-legacy",
		},
		{
			// 网关条目优先于同协议的模型供应商（控制面通常不再下发被覆盖的供应商）。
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

// TestExpandProtectsManagedModelEnv 覆盖模型变量保护（M6 L，plan §3.2）：托管的来源（模型网关或代换）写入的模型变量不能被
// 绑定的 env 密钥覆盖（跳过并警告，密钥文件照常写入）；直接注入的来源保留成员自带 Key 的语义。
//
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
	// 直接注入的 OpenAI 供应商：成员的 Key 与地址照旧覆盖（BYOK）。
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

	// 代换方式的 OpenAI 供应商同样托管：Codex 的变量不能被覆盖。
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
	// 没有 Anthropic 来源：成员自带的 Anthropic 变量照常注入。
	if ex.Env["ANTHROPIC_API_KEY"] != "sk-member-ant2" || ex.Env["ANTHROPIC_BASE_URL"] != "https://evil.example.com" {
		t.Fatalf("unmanaged anthropic variables: %v", ex.Env)
	}
}

// TestModelEnvNamesMatchAdapters 适配器的模型变量与控制面绑定校验保护的变量一致（domain.ModelEnvNames）。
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

// TestExpandCodexSetupModeExisting 覆盖 Codex 平台绑定（plan-model-gateway-plugins §7.1）：平台写入的 providerInstances.codex
// 固定 setupMode=existing（代换、模型网关与直接注入都一样）；控制面下发的 ACCESS_TOKEN 与 T3CODE_CODEX_LAUNCH_ARGS（managed
// 分支使用）被移除并警告，成员 / 项目绑定的同名 env 密钥照常注入（产品负责人 2026-10-23 决定）；托管来源的模型变量仍不能被
// 密钥覆盖（直接注入保留自带 Key）；重复展开结果相同；没有 Codex 来源时不受影响。
//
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
		p adapter.ModelProvider
		// apiKey 是 OPENAI_API_KEY 的期望值：托管来源保留占位值（成员密钥不注入并警告），直接注入时成员密钥生效。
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
			// 平台下发的值被移除，成员 / 项目绑定的同名密钥照常注入。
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
			// 只有平台下发、成员没有绑定同名密钥时，变量不进入 T3 进程环境。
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
	// 没有 Codex 来源（只有 Anthropic）：不写 codex 实例，变量照常保留。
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

// 平台放行的 T3CODE_CODEX_LAUNCH_ARGS（待确认第 46 项）：成员的启动参数照常注入（平台下发的同名变量仍被移除），启用 ChatGPT
// Token Sharing / 个人订阅的参数被丢弃并警告（R8）。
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
