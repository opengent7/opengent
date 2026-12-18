package claudecode

import (
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

var EnvNames = []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_MODEL"}

func Configure(p adapter.ModelProvider) adapter.Output {
	env := map[string]string{}
	if p.BaseURL != "" {
		env["ANTHROPIC_BASE_URL"] = p.BaseURL
		env["ANTHROPIC_AUTH_TOKEN"] = p.APIKey
	} else {
		env["ANTHROPIC_API_KEY"] = p.APIKey
	}
	if len(p.Models) > 0 {
		env["ANTHROPIC_MODEL"] = p.Models[0].Slug
	}
	return adapter.Output{Env: env, T3Driver: "claudeAgent", CustomModels: adapter.CustomModels(p.Models)}
}
