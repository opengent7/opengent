package runtimeagent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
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
	env, files, err := Expand(req)
	if err != nil {
		t.Fatal(err)
	}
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
	codexCfg := byPath[".codex/config.toml"]
	for _, s := range []string{`model = "gpt-6-luna"`, `base_url = "https://llm.example.com/v1"`, `env_key = "OPENAI_API_KEY"`, `wire_api = "responses"`} {
		if !strings.Contains(codexCfg, s) {
			t.Errorf("codex config missing %q:\n%s", s, codexCfg)
		}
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
	env, _, err := Expand(ConfigRequest{ModelProviders: []adapter.ModelProvider{{Type: "anthropic", APIKey: "k"}}})
	if err != nil {
		t.Fatal(err)
	}
	if env["ANTHROPIC_API_KEY"] != "k" || env["ANTHROPIC_AUTH_TOKEN"] != "" || env["ANTHROPIC_BASE_URL"] != "" {
		t.Fatalf("official endpoint env: %v", env)
	}
}

func TestExpandRejectsUnknownAndDuplicateProviders(t *testing.T) {
	for _, ps := range [][]adapter.ModelProvider{
		{{Type: "gemini"}},
		{{Type: "openai"}, {Type: "openai"}},
	} {
		if _, _, err := Expand(ConfigRequest{ModelProviders: ps}); err == nil {
			t.Fatalf("expected an error for %+v", ps)
		}
	}
	env, files, err := Expand(ConfigRequest{})
	if err != nil || len(env) != 0 || len(files) != 2 {
		t.Fatalf("empty config: %v %v %v", env, files, err)
	}
	if files[0].Path != T3SettingsPath || !files[0].MergeJSON || files[1].Path != ".codex/config.toml" || !files[1].Delete {
		t.Fatalf("empty config files: %+v", files)
	}
}

func TestExpandSecrets(t *testing.T) {
	env, files, err := Expand(ConfigRequest{
		ModelProviders: []adapter.ModelProvider{{Type: "openai", APIKey: "sk-tenant", Models: []adapter.Model{{Slug: "m"}}}},
		Secrets: []Secret{
			{FileName: "my-openai", EnvName: "OPENAI_API_KEY", Value: "sk-member"},
			{FileName: "id_ed25519", Value: "KEY"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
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
	if env2, _, _ := Expand(ConfigRequest{}); env2["OPENGENT_SECRETS_DIR"] != "" {
		t.Fatal("no secrets, no secrets dir")
	}
}
