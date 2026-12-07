package claudecode

import (
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

// 托管模型时禁被成员/项目 env 密钥覆盖（须与 domain.ModelEnvNames 一致）。
var EnvNames = []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_MODEL"}

// 自定义地址使用 ANTHROPIC_AUTH_TOKEN（Bearer），官方地址使用 ANTHROPIC_API_KEY；密钥仅经环境变量传入。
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
