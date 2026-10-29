// Package qwencode 生成 Qwen Code（经审核的 ACP Agent，M6 A2，D-074）使用 OpenAI 兼容供应商所需的配置，以及 T3
// acpRegistry 驱动以 source=local 启动它的 Provider 实例。
//
// 认证只走 API Key（R8）：包装脚本 /opt/opengent/bin/qwen 把 OPENGENT_QWEN_* 映射为 Qwen Code 读取的 OPENAI_*，
// 镜像中的系统级设置 /etc/qwen-code/settings.json 强制 security.auth.enforcedType=openai，成员改不了。
// 变量加前缀，避免 OPENAI_BASE_URL 等通用变量影响终端中的其他工具（Codex 的供应商在 config.toml 中单独配置）。
package qwencode

import (
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

// 与 runtime/bin/qwen 和 agent_definitions 预置条目（迁移 20261020130000）一致。
const (
	// Key 是目录中的 key，也是实例内安装目录 ~/.opengent/acp/<key> 的名字。
	Key = "qwen-code"
	// InstanceID 是 T3 settings.json 中 providerInstances 的键（字母开头，字母、数字、- 与 _，不超过 64 个字符）。
	InstanceID = "qwen-code"
	// CommandPath 是 Runtime 镜像中的包装脚本。
	CommandPath = "/opt/opengent/bin/qwen"
	// ProviderType 是所需的模型供应商类型（OpenAI 兼容的 Chat Completions）。
	ProviderType = "openai"

	EnvBaseURL = "OPENGENT_QWEN_BASE_URL"
	// EnvAPIKey 是包装脚本读取模型认证凭据的环境变量名。
	EnvAPIKey = "OPENGENT_QWEN_API_KEY" //nolint:gosec // 变量名，不是凭据
	// EnvModel 是包装脚本读取默认模型的环境变量名。
	EnvModel = "OPENGENT_QWEN_MODEL"

	defaultDisplayName  = "Qwen Code"
	defaultAuthMethodID = "openai"
	defaultBaseURL      = "https://api.openai.com/v1"
)

// Configure 返回 Qwen Code 的环境变量与 T3 Provider 实例。p 已经过代换处理（代换方式下 BaseURL 指向本地模型端点、
// APIKey 为占位值，D-057）。
func Configure(a adapter.ACPAgent, p adapter.ModelProvider) adapter.ACPOutput {
	baseURL := p.BaseURL
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	env := map[string]string{EnvBaseURL: baseURL, EnvAPIKey: p.APIKey}
	// Qwen Code 只能使用经 OPENAI_MODEL 指定的这一个模型；T3 平台模式只允许选择 customModels 中的模型，并把所选的值原样
	// 作为 ACP 的 model 选项发给 Qwen Code，所以这里写 Qwen Code 自己的模型 ID，而不是供应商的模型名。
	models := []string{}
	if len(p.Models) > 0 && p.Models[0].Slug != "" {
		env[EnvModel] = p.Models[0].Slug
		models = append(models, acpModelID(p.Models[0].Slug))
	}
	name := a.DisplayName
	if name == "" {
		name = defaultDisplayName
	}
	authMethod := a.AuthMethodID
	if authMethod == "" {
		authMethod = defaultAuthMethodID
	}
	args := append([]string{}, a.Args...)
	if len(args) == 0 {
		args = []string{"--acp"}
	}
	return adapter.ACPOutput{
		Env:        env,
		InstanceID: InstanceID,
		Models:     models,
		Instance: map[string]any{
			"driver":      "acpRegistry",
			"enabled":     true,
			"displayName": name,
			"config": map[string]any{
				"source":       "local",
				"commandPath":  CommandPath,
				"commandArgs":  args,
				"authMethodId": authMethod,
				"customModels": models,
			},
		},
	}
}

// acpModelID 返回 Qwen Code 在 ACP 中给经 OPENAI_MODEL 指定的模型使用的 ID（2026-10-29 按 0.26.3 核对）：
// "$runtime|<认证方式>|<模型>(<认证方式>)"。其他写法（例如供应商的模型名）在打开会话时被拒绝（"Invalid value … for session
// config option model"），线程无法开始。上架新版本时需按验收清单复核这个格式。
func acpModelID(model string) string {
	return "$runtime|" + defaultAuthMethodID + "|" + model + "(" + defaultAuthMethodID + ")"
}
