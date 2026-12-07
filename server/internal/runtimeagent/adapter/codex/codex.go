package codex

import (
	"strings"

	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

const ConfigPath = ".codex/config.toml"

// 托管模型时禁被成员/项目 env 密钥覆盖（须与 domain.ModelEnvNames 一致）。
var EnvNames = []string{"OPENAI_API_KEY", "OPENAI_BASE_URL"}

// 必须用 existing 走 config.toml 托管；managed 会强制官方地址并清除 OPENAI_API_KEY/BASE_URL。
const SetupModeExisting = "existing"

// T3 managed 分支变量：仅从控制面下发环境移除，成员/项目 env 密钥照常注入。
var ManagedLaunchEnvNames = []string{"ACCESS_TOKEN", "T3CODE_CODEX_LAUNCH_ARGS"}

func Configure(p adapter.ModelProvider) adapter.Output {
	return adapter.Output{
		Env:          map[string]string{"OPENAI_API_KEY": p.APIKey},
		T3Driver:     "codex",
		CustomModels: adapter.CustomModels(p.Models),
		T3Config:     map[string]any{"setupMode": SetupModeExisting},
		DropEnv:      ManagedLaunchEnvNames,
	}
}

func Provider(p adapter.ModelProvider) *capsync.CodexProvider {
	baseURL := p.BaseURL
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	cp := &capsync.CodexProvider{BaseURL: baseURL, EnvKey: "OPENAI_API_KEY"}
	if len(p.Models) > 0 {
		cp.Model = p.Models[0].Slug
	}
	return cp
}

const LaunchArgsEnv = "T3CODE_CODEX_LAUNCH_ARGS"

// 检测是否启用 ChatGPT Token Sharing 或官方地址（须与 t3code hasCodexTokenSharingLaunchArgs 一致）。
func TokenSharingLaunchArgs(args string) bool {
	a := strings.ToLower(args)
	return strings.Contains(a, "openai_token_sharing") || strings.Contains(a, "access_token") ||
		strings.Contains(a, "chatgpt") || strings.Contains(a, "https://api.openai.com/v1")
}
