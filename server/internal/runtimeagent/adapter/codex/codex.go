// Package codex 生成 Codex 使用 OpenAI 兼容供应商所需的配置。
package codex

import (
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

// ConfigPath 是 Codex 配置文件相对 agent 家目录的路径。
const ConfigPath = ".codex/config.toml"

// Configure 返回 Codex 使用平台供应商所需的环境变量与 T3 模型列表。config.toml 中的供应商由同步计划（Provider）以托管键
// 合并写入，保留成员的其他设置（M1b S2，D-034）；密钥只在 OPENAI_API_KEY 中。
func Configure(p adapter.ModelProvider) adapter.Output {
	return adapter.Output{
		Env:          map[string]string{"OPENAI_API_KEY": p.APIKey},
		T3Driver:     "codex",
		CustomModels: adapter.CustomModels(p.Models),
	}
}

// Provider 返回 config.toml 中的平台供应商（只引用环境变量名）。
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
