// Package codex 生成 Codex 使用 OpenAI 兼容供应商所需的配置。
package codex

import (
	"fmt"
	"strconv"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

// ConfigPath 是 Codex 配置文件相对 agent 家目录的路径。
const ConfigPath = ".codex/config.toml"

// Configure 返回 Codex 的配置：config.toml 声明平台供应商并只引用环境变量名，密钥只在 OPENAI_API_KEY 中。
func Configure(p adapter.ModelProvider) adapter.Output {
	baseURL := p.BaseURL
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	toml := ""
	if len(p.Models) > 0 {
		toml += fmt.Sprintf("model = %s\n", strconv.Quote(p.Models[0].Slug))
	}
	toml += fmt.Sprintf(`model_provider = "opengent"

# 由 OpenGent 平台管理，实例启动时覆盖。
[model_providers.opengent]
name = "OpenGent"
base_url = %s
env_key = "OPENAI_API_KEY"
wire_api = "responses"
`, strconv.Quote(baseURL))
	return adapter.Output{
		Env:          map[string]string{"OPENAI_API_KEY": p.APIKey},
		Files:        []oginit.File{{Path: ConfigPath, Content: toml, Mode: 0o600}},
		T3Driver:     "codex",
		CustomModels: adapter.CustomModels(p.Models),
	}
}
