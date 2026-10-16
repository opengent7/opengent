package runtimeagent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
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
