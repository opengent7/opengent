package qwencode

import (
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

// 与 runtime/bin/qwen 及预置 agent_definitions 一致。
const (
	Key          = "qwen-code"
	InstanceID   = "qwen-code"
	CommandPath  = "/opt/opengent/bin/qwen"
	ProviderType = "openai"

	EnvBaseURL = "OPENGENT_QWEN_BASE_URL"
	EnvAPIKey  = "OPENGENT_QWEN_API_KEY" //nolint:gosec // 变量名，不是凭据
	EnvModel   = "OPENGENT_QWEN_MODEL"

	defaultDisplayName  = "Qwen Code"
	defaultAuthMethodID = "openai"
	defaultBaseURL      = "https://api.openai.com/v1"
)

func Configure(a adapter.ACPAgent, p adapter.ModelProvider) adapter.ACPOutput {
	baseURL := p.BaseURL
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	env := map[string]string{EnvBaseURL: baseURL, EnvAPIKey: p.APIKey}
	// Qwen Code 仅支持 OPENAI_MODEL 单模型，customModels 须写其 ACP 内部 ID 而非供应商模型名。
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

// Qwen Code 0.26.3 ACP 强制格式 "$runtime|<auth>|<model>(<auth>)"，不符会拒建会话（升级须复核）。
func acpModelID(model string) string {
	return "$runtime|" + defaultAuthMethodID + "|" + model + "(" + defaultAuthMethodID + ")"
}
