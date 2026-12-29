package codex

import (
	"strings"

	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

const ConfigPath = ".codex/config.toml"

var EnvNames = []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "OPENAI_MODEL"}

const SetupModeExisting = "existing"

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

func TokenSharingLaunchArgs(args string) bool {
	a := strings.ToLower(args)
	return strings.Contains(a, "openai_token_sharing") || strings.Contains(a, "access_token") ||
		strings.Contains(a, "chatgpt") || strings.Contains(a, "https://api.openai.com/v1")
}
