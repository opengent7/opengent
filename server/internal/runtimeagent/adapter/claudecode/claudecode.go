// Package claudecode 生成 Claude Code 使用 Anthropic 兼容供应商所需的配置。
package claudecode

import (
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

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
