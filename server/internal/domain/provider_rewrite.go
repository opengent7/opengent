package domain

import (
	"encoding/json"
	"slices"
	"strings"
)

const (
	RewritePlaceholderBaseURL      = "{{base_url}}"
	RewritePlaceholderAPIKey       = "{{api_key}}" //nolint:gosec // 模板占位符，非凭据
	RewritePlaceholderDefaultModel = "{{default_model}}"
	RewritePlaceholderModels       = "{{models}}"

	OpenCodeProviderID   = "opengent"
	OpenCodeConfigEnv    = "OPENCODE_CONFIG_CONTENT"
	OpenCodeAPIKeyEnv    = "OPENGENT_OPENCODE_API_KEY" //nolint:gosec // 环境变量名，不是凭据
	PiProviderID         = "opengent"
	PiAPIKeyEnv          = "OPENGENT_PI_API_KEY" //nolint:gosec // 环境变量名，不是凭据
	PiModelsFilePath     = ".pi/agent/models.json"
	CodexLocalAPIKeyEnv  = "OPENGENT_API_KEY" //nolint:gosec // 环境变量名，不是凭据
	QwenCodeKey          = "qwen-code"
	QwenCodeAuthMethodID = "openai"
	QwenCodeCommandPath  = "/opt/opengent/bin/qwen"
	QwenCodeBaseURLEnv   = "OPENGENT_QWEN_BASE_URL"
	QwenCodeAPIKeyEnv    = "OPENGENT_QWEN_API_KEY" //nolint:gosec // 环境变量名，不是凭据
	QwenCodeModelEnv     = "OPENGENT_QWEN_MODEL"
)

type ProviderRewriteModel struct {
	Slug        string `json:"slug"`
	Name        string `json:"name,omitempty"`
	Default     bool   `json:"default,omitempty"`
	DisplaySlug string `json:"display_slug,omitempty"`
}

type ProviderRewriteEnv struct {
	Name      string `json:"name"`
	Template  string `json:"template"`
	Sensitive bool   `json:"sensitive"`
}

type ProviderRewriteFile struct {
	Path      string `json:"path"`
	Template  string `json:"template"`
	MergeJSON bool   `json:"merge_json,omitempty"`
}

type ProviderRewritePayload struct {
	Env    []ProviderRewriteEnv  `json:"env"`
	Config map[string]any        `json:"config"`
	Files  []ProviderRewriteFile `json:"files"`
}

type ProviderRewriteSpec struct {
	Driver               string                 `json:"driver"`
	ACPKey               string                 `json:"acp_key,omitempty"`
	InstanceID           string                 `json:"instance_id"`
	LocalInstanceID      string                 `json:"local_instance_id"`
	DisplayName          string                 `json:"display_name"`
	Mode                 string                 `json:"mode"`
	Protocol             string                 `json:"protocol"`
	Models               []ProviderRewriteModel `json:"models"`
	Rewrite              ProviderRewritePayload `json:"rewrite"`
	LockFields           []string               `json:"lock_fields"`
	PersonalLoginAllowed bool                   `json:"personal_login_allowed"`
}

type ProviderRewriteInput struct {
	Driver       string
	ACPKey       string
	DisplayName  string
	Protocol     string
	DefaultModel string
	Models       []ProviderRewriteModel
	CommandPath  string
	CommandArgs  []string
	AuthMethodID string
}

// ReorderRewriteModels 将 defaultModel 置顶并标记 Default=true；不修改原切片。
func ReorderRewriteModels(models []ProviderRewriteModel, defaultModel string) []ProviderRewriteModel {
	if len(models) == 0 {
		return nil
	}
	out := make([]ProviderRewriteModel, 0, len(models))
	seen := make(map[string]bool, len(models))
	for _, m := range models {
		if m.Slug == "" || seen[m.Slug] {
			continue
		}
		seen[m.Slug] = true
		m.Default = false
		out = append(out, m)
	}
	if len(out) == 0 {
		return nil
	}
	if defaultModel != "" {
		if idx := slices.IndexFunc(out, func(m ProviderRewriteModel) bool { return m.Slug == defaultModel }); idx > 0 {
			picked := out[idx]
			reordered := make([]ProviderRewriteModel, 0, len(out))
			reordered = append(reordered, picked)
			reordered = append(reordered, out[:idx]...)
			reordered = append(reordered, out[idx+1:]...)
			out = reordered
		}
	}
	out[0].Default = true
	return out
}

func OpenCodeModelSlug(slug string) string {
	return OpenCodeProviderID + "/" + slug
}

func PiModelSlug(slug string) string {
	return PiProviderID + "/" + slug
}

// QwenCodeACPModelID 须与 runtimeagent/adapter/qwencode 的格式保持一致。
func QwenCodeACPModelID(slug, authMethodID string) string {
	if authMethodID == "" {
		authMethodID = QwenCodeAuthMethodID
	}
	return "$runtime|" + authMethodID + "|" + slug + "(" + authMethodID + ")"
}

// OpenCodeBaseURL 适配 @ai-sdk/anthropic（自动拼 /messages 而非 /v1/messages）、@ai-sdk/google（/v1beta/models/...）与 @ai-sdk/openai-compatible（/v1/chat/completions）。
func OpenCodeBaseURL(protocol, baseURL string) string {
	trimmed := strings.TrimRight(baseURL, "/")
	if trimmed == "" {
		return ""
	}
	switch protocol {
	case GatewayProtocolAnthropic:
		if !strings.HasSuffix(trimmed, "/v1") {
			return trimmed + "/v1"
		}
	case GatewayProtocolGemini:
		if !strings.HasSuffix(trimmed, "/v1beta") && !strings.HasSuffix(trimmed, "/v1") {
			return trimmed + "/v1beta"
		}
	}
	return trimmed
}

// OpenCodeConfigContent 生成不含明文密钥的 OpenCode 内联 JSON 配置（密钥经 {env:OPENGENT_OPENCODE_API_KEY} 引用）。
func OpenCodeConfigContent(protocol, baseURL string, models []ProviderRewriteModel) string {
	npmPkg := "@ai-sdk/openai-compatible"
	switch protocol {
	case GatewayProtocolAnthropic:
		npmPkg = "@ai-sdk/anthropic"
	case GatewayProtocolGemini:
		npmPkg = "@ai-sdk/google"
	}
	modelDefs := make(map[string]map[string]string, len(models))
	for _, m := range models {
		if m.Slug == "" {
			continue
		}
		name := m.Name
		if name == "" {
			name = m.Slug
		}
		modelDefs[m.Slug] = map[string]string{"name": name}
	}
	doc := map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"provider": map[string]any{
			OpenCodeProviderID: map[string]any{
				"npm":  npmPkg,
				"name": "OpenGent",
				"options": map[string]any{
					"baseURL": OpenCodeBaseURL(protocol, baseURL),
					"apiKey":  "{env:" + OpenCodeAPIKeyEnv + "}",
				},
				"models": modelDefs,
			},
		},
	}
	if len(models) > 0 && models[0].Slug != "" {
		doc["model"] = OpenCodeModelSlug(models[0].Slug)
	}
	b, _ := json.Marshal(doc)
	return string(b)
}

// PiModelsJSON 生成不含明文密钥的 Pi models.json 内容（密钥经 $OPENGENT_PI_API_KEY 环境变量引用）。
func PiModelsJSON(protocol, baseURL string, models []ProviderRewriteModel) string {
	api := "openai-completions"
	switch protocol {
	case GatewayProtocolAnthropic:
		api = "anthropic-messages"
	case GatewayProtocolResponses:
		api = "openai-responses"
	}
	entries := make([]map[string]string, 0, len(models))
	for _, m := range models {
		if m.Slug == "" {
			continue
		}
		name := m.Name
		if name == "" {
			name = m.Slug
		}
		entries = append(entries, map[string]string{"id": m.Slug, "name": name})
	}
	doc := map[string]any{
		"providers": map[string]any{
			PiProviderID: map[string]any{
				"baseUrl": strings.TrimRight(baseURL, "/"),
				"apiKey":  "$" + PiAPIKeyEnv,
				"api":     api,
				"models":  entries,
			},
		},
	}
	b, _ := json.MarshalIndent(doc, "", "  ")
	return string(b) + "\n"
}

// BuildProviderRewriteSpec 构造声明式改写清单（仅含占位符，不含真实密钥或主机地址），供远端与桌面本地端统一消费。
func BuildProviderRewriteSpec(in ProviderRewriteInput) (ProviderRewriteSpec, bool) {
	def, ok := LookupProviderDefinition(in.Driver)
	if !ok {
		return ProviderRewriteSpec{}, false
	}
	models := ReorderRewriteModels(in.Models, in.DefaultModel)
	displayName := strings.TrimSpace(in.DisplayName)
	if displayName == "" {
		displayName = def.DisplayName
	}
	protocol := in.Protocol
	if protocol == "" {
		protocol = def.DefaultProtocol
	}

	spec := ProviderRewriteSpec{
		Driver:               def.Driver,
		ACPKey:               in.ACPKey,
		InstanceID:           def.Driver,
		LocalInstanceID:      "opengent-" + def.Driver,
		DisplayName:          displayName,
		Mode:                 ProviderModeGateway,
		Protocol:             protocol,
		LockFields:           slices.Clone(def.LockFields),
		PersonalLoginAllowed: false,
		Rewrite: ProviderRewritePayload{
			Env:    []ProviderRewriteEnv{},
			Config: map[string]any{},
			Files:  []ProviderRewriteFile{},
		},
	}

	switch def.Driver {
	case ProviderDriverClaudeAgent:
		spec.LocalInstanceID = "opengent-claude"
		for i := range models {
			models[i].DisplaySlug = models[i].Slug
		}
		spec.Models = models
		spec.Rewrite.Env = []ProviderRewriteEnv{
			{Name: "ANTHROPIC_BASE_URL", Template: RewritePlaceholderBaseURL, Sensitive: false},
			{Name: "ANTHROPIC_AUTH_TOKEN", Template: RewritePlaceholderAPIKey, Sensitive: true},
		}
		if len(models) > 0 {
			spec.Rewrite.Env = append(spec.Rewrite.Env, ProviderRewriteEnv{
				Name: "ANTHROPIC_MODEL", Template: RewritePlaceholderDefaultModel, Sensitive: false,
			})
		}
		spec.Rewrite.Config = map[string]any{"customModels": []string{RewritePlaceholderModels}}
		return spec, true

	case ProviderDriverCodex:
		spec.LocalInstanceID = "opengent-codex"
		for i := range models {
			models[i].DisplaySlug = models[i].Slug
		}
		spec.Models = models
		spec.Rewrite.Env = []ProviderRewriteEnv{
			{Name: CodexLocalAPIKeyEnv, Template: RewritePlaceholderAPIKey, Sensitive: true},
		}
		launchArgs := strings.Join([]string{
			`-c "model_provider='opengent'"`,
			`-c "model_providers.opengent.name='OpenGent'"`,
			`-c "model_providers.opengent.base_url='` + RewritePlaceholderBaseURL + `'"`,
			`-c "model_providers.opengent.env_key='` + CodexLocalAPIKeyEnv + `'"`,
			`-c "model_providers.opengent.wire_api='responses'"`,
		}, " ")
		spec.Rewrite.Config = map[string]any{
			"setupMode":    "existing",
			"launchArgs":   launchArgs,
			"customModels": []string{RewritePlaceholderModels},
		}
		return spec, true

	case ProviderDriverOpenCode:
		for i := range models {
			models[i].DisplaySlug = OpenCodeModelSlug(models[i].Slug)
		}
		spec.Models = models
		spec.Rewrite.Env = []ProviderRewriteEnv{
			{Name: OpenCodeAPIKeyEnv, Template: RewritePlaceholderAPIKey, Sensitive: true},
			{Name: OpenCodeConfigEnv, Template: OpenCodeConfigContent(protocol, RewritePlaceholderBaseURL, models), Sensitive: false},
		}
		spec.Rewrite.Config = map[string]any{
			"serverUrl":    "",
			"customModels": []string{RewritePlaceholderModels},
		}
		return spec, true

	case ProviderDriverPi:
		for i := range models {
			models[i].DisplaySlug = PiModelSlug(models[i].Slug)
		}
		spec.Models = models
		spec.Rewrite.Env = []ProviderRewriteEnv{
			{Name: PiAPIKeyEnv, Template: RewritePlaceholderAPIKey, Sensitive: true},
		}
		spec.Rewrite.Config = map[string]any{
			"customModels": []string{RewritePlaceholderModels},
		}
		spec.Rewrite.Files = []ProviderRewriteFile{
			{
				Path:      PiModelsFilePath,
				Template:  PiModelsJSON(protocol, RewritePlaceholderBaseURL, models),
				MergeJSON: true,
			},
		}
		return spec, true

	case ProviderDriverACPRegistry:
		if in.ACPKey != QwenCodeKey {
			return ProviderRewriteSpec{}, false
		}
		authMethod := in.AuthMethodID
		if authMethod == "" {
			authMethod = QwenCodeAuthMethodID
		}
		cmdPath := in.CommandPath
		if cmdPath == "" {
			cmdPath = QwenCodeCommandPath
		}
		cmdArgs := slices.Clone(in.CommandArgs)
		if len(cmdArgs) == 0 {
			cmdArgs = []string{"--acp"}
		}
		if displayName == def.DisplayName {
			spec.DisplayName = "Qwen Code"
		}
		spec.InstanceID = QwenCodeKey
		spec.LocalInstanceID = "opengent-" + QwenCodeKey
		if len(models) > 0 {
			// Qwen Code 仅支持单模型环境变量，保留首项并标出 ACP 内部格式 ID。
			first := models[0]
			first.DisplaySlug = QwenCodeACPModelID(first.Slug, authMethod)
			models = []ProviderRewriteModel{first}
		}
		spec.Models = models
		spec.Rewrite.Env = []ProviderRewriteEnv{
			{Name: QwenCodeBaseURLEnv, Template: RewritePlaceholderBaseURL, Sensitive: false},
			{Name: QwenCodeAPIKeyEnv, Template: RewritePlaceholderAPIKey, Sensitive: true},
		}
		if len(models) > 0 {
			spec.Rewrite.Env = append(spec.Rewrite.Env, ProviderRewriteEnv{
				Name: QwenCodeModelEnv, Template: RewritePlaceholderDefaultModel, Sensitive: false,
			})
		}
		spec.Rewrite.Config = map[string]any{
			"source":       "local",
			"commandPath":  cmdPath,
			"commandArgs":  cmdArgs,
			"authMethodId": authMethod,
			"customModels": []string{RewritePlaceholderModels},
		}
		return spec, true
	}

	return ProviderRewriteSpec{}, false
}
