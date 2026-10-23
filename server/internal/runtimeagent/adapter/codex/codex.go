// Package codex 生成 Codex 使用 OpenAI 兼容供应商所需的配置。
package codex

import (
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

// ConfigPath 是 Codex 配置文件相对 agent 家目录的路径。
const ConfigPath = ".codex/config.toml"

// EnvNames 是 Codex 的模型地址与认证变量：平台托管模型时（代换或模型网关）成员与项目的 env 密钥不能覆盖（与
// domain.ModelEnvNames 一致）。
var EnvNames = []string{"OPENAI_API_KEY", "OPENAI_BASE_URL"}

// SetupModeExisting 是平台写入 T3 Codex Provider 实例的 setupMode（plan-model-gateway-plugins §7.1）：T3 的 CodexDriver 走
// 非 managed 分支，使用平台下发的 CLI、config.toml 中的托管供应商（base_url 指向回环模型端点）与占位凭据。不能保留
// managed：CodexManagedRuntime 会强制官方地址与 Token Sharing 启动参数，并移除 OPENAI_API_KEY / OPENAI_BASE_URL。
const SetupModeExisting = "existing"

// ManagedLaunchEnvNames 是 T3 的 managed 分支（ChatGPT Token Sharing）使用的变量：ACCESS_TOKEN 是 Token Sharing 供应商的
// env_key，T3CODE_CODEX_LAUNCH_ARGS 覆盖 Codex 的启动参数。平台配置 Codex 时控制面下发的同名变量被移除（不继承旧的
// managed 启动参数与令牌）；成员 / 项目绑定的同名 env 密钥照常注入（产品负责人 2026-10-23 决定）。
var ManagedLaunchEnvNames = []string{"ACCESS_TOKEN", "T3CODE_CODEX_LAUNCH_ARGS"}

// Configure 返回 Codex 使用平台供应商所需的环境变量、T3 模型列表与 setupMode=existing。config.toml 中的供应商由同步计划
// （Provider）以托管键合并写入，保留成员的其他设置（M1b S2，D-034）；密钥只在 OPENAI_API_KEY 中。
func Configure(p adapter.ModelProvider) adapter.Output {
	return adapter.Output{
		Env:          map[string]string{"OPENAI_API_KEY": p.APIKey},
		T3Driver:     "codex",
		CustomModels: adapter.CustomModels(p.Models),
		T3Config:     map[string]any{"setupMode": SetupModeExisting},
		DropEnv:      ManagedLaunchEnvNames,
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
