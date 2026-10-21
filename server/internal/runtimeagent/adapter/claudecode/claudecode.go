// Package claudecode 生成 Claude Code 使用 Anthropic 兼容供应商所需的配置。
package claudecode

import (
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

// EnvNames 是 Claude Code 的模型地址、认证与默认模型变量：平台托管模型时（代换或模型网关）成员与项目的 env 密钥不能覆盖
// （与 domain.ModelEnvNames 一致）。
var EnvNames = []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_MODEL"}

// Configure 返回 Claude Code 的配置：密钥与地址只经环境变量传入。
// 自定义地址（兼容接口）使用 ANTHROPIC_AUTH_TOKEN（Bearer），官方地址使用 ANTHROPIC_API_KEY（M0 实测，
// research-t3code-poc 4.8）。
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
