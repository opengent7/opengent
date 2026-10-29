// Package adapter 把与 Agent 无关的平台配置转换为各 Agent 需要的环境变量与配置文件（AGENTS.md §3.2：
// Agent 之间的格式差异只在 Runtime Agent 的适配层处理）。每个 Agent 一个子包。
package adapter

import "github.com/opengent7/opengent/server/internal/oginit"

// ModelProvider 是平台下发的模型供应商（需求文档 §6.5）。APIKey 是明文，只在内存中经过，不写入文件。
type ModelProvider struct {
	// ID 是供应商 ID（凭据代换端点按它找到真实 Key）。
	ID string `json:"id,omitempty"`
	// Substitute 为 true 时平台不下发 Key（D-057）：Runtime Agent 把 BaseURL 改为本地模型端点、APIKey 改为占位值后再交给适配器。
	Substitute bool `json:"substitute,omitempty"`
	// Gateway 不为空时是模型网关条目（M6 L）：取值为客户端协议 anthropic / responses / chat（GatewayAnthropic 等），平台
	// 不下发 ID 与 Key；Runtime Agent 把 BaseURL 改为本地模型端点的 `/m/{protocol}`、APIKey 改为占位值。Models 是实例所在
	// 项目可用的已发布路由组的模型名。网关条目只给使用该协议的 Agent，优先于同协议的模型供应商（ID 为空）。
	Gateway string `json:"gateway,omitempty"`
	// Type 是接口类型：anthropic（Anthropic 兼容）或 openai（OpenAI 兼容）。
	Type    string  `json:"type"`
	BaseURL string  `json:"base_url"`
	APIKey  string  `json:"api_key"`
	Models  []Model `json:"models"`
}

// 模型网关条目的客户端协议（与 Gateway 的 `/m/{protocol}` 一致）。
const (
	// GatewayAnthropic 选择 Anthropic Messages 协议入口。
	GatewayAnthropic = "anthropic"
	// GatewayResponses 选择 OpenAI Responses 协议入口。
	GatewayResponses = "responses"
	// GatewayChat 选择 OpenAI Chat Completions 协议入口。
	GatewayChat = "chat"
)

// GatewayType 返回网关协议对应的接口类型（anthropic 或 openai）；未知协议返回空。
func GatewayType(protocol string) string {
	switch protocol {
	case GatewayAnthropic:
		return "anthropic"
	case GatewayResponses, GatewayChat:
		return "openai"
	}
	return ""
}

// Managed 表示条目由平台托管（凭据代换或模型网关，实例内只有占位凭据）：成员与项目的 env 密钥不能覆盖它写入的模型变量。
// 直接注入的条目不托管，保留成员自带 Key 的语义。
func (p ModelProvider) Managed() bool { return p.Substitute || p.Gateway != "" }

// Model 是供应商提供的模型；第一个为默认模型。
type Model struct {
	Slug string `json:"slug"`
	Name string `json:"name,omitempty"`
}

// Output 是一个 Agent 的配置结果。
type Output struct {
	// Env 进入 T3 进程环境（Agent 子进程继承），可含密钥。
	Env map[string]string
	// Files 写入 agent 家目录（相对路径），不得含密钥。
	Files []oginit.File
	// T3Driver 是 T3 中对应的 Provider 驱动（settings.json 的 providerInstances 键）。
	T3Driver string
	// CustomModels 写入 T3 设置，使模型选择器列出供应商提供的模型（需求文档 §6.5"模型列表"）。
	CustomModels []map[string]string
	// T3Config 是 providerInstances.<driver>.config 中除 customModels 之外由平台固定的字段（例如 Codex 的 setupMode）。
	T3Config map[string]any
	// DropEnv 是平台配置这个 Agent 时不能由平台带入 T3 进程环境的变量：只从控制面下发的环境变量中移除；成员 / 项目绑定的
	// 同名 env 密钥照常注入（产品负责人 2026-10-23 决定）。
	DropEnv []string
}

// CustomModels 把模型列表转换为 T3 settings.json 中 customModels 的条目。
func CustomModels(models []Model) []map[string]string {
	out := make([]map[string]string, 0, len(models))
	for _, m := range models {
		e := map[string]string{"slug": m.Slug}
		if m.Name != "" {
			e["name"] = m.Name
		}
		out = append(out, e)
	}
	return out
}

// ACPAgent 是租户启用、下发到实例的经审核 ACP Agent（M6 A2，D-074）。控制面只下发与 Agent 无关的条目：启动约定、
// 固定的制品与所需的供应商类型；凭据来自同类型的 ModelProvider，不单独下发。
type ACPAgent struct {
	// Key 是目录中的 key（qwen-code），决定使用哪个适配器与安装目录。
	Key         string `json:"key"`
	DisplayName string `json:"display_name"`
	// Version 是固定的版本号；Package 是该版本的制品。
	Version string     `json:"version"`
	Package ACPPackage `json:"package"`
	// Args 是 ACP 启动参数（例如 --acp）；AuthMethodID 是会话唯一允许使用的认证方式（R8）。
	Args         []string `json:"args"`
	AuthMethodID string   `json:"auth_method_id"`
	// ModelProviderType 是所需的模型供应商类型（与 ModelProvider.Type 对应）。
	ModelProviderType string `json:"model_provider_type"`
	// Wrapper 是 Runtime 镜像中 /opt/opengent/bin 下的包装脚本名。
	Wrapper string `json:"wrapper"`
}

// ACPPackage 是 ACP Agent 版本固定的制品：npm（精确规格 + dist.integrity）与 binary（按平台的下载地址 + sha256）二选一。
type ACPPackage struct {
	NPM       string `json:"npm,omitempty"`
	Integrity string `json:"integrity,omitempty"`
	// Registry 是 npm 源（平台配置，默认 https://registry.npmjs.org/）。
	Registry string                       `json:"registry,omitempty"`
	Binary   map[string]ACPBinaryArtifact `json:"binary,omitempty"`
}

// ACPBinaryArtifact 是某个平台（linux-x64 / linux-arm64）的二进制制品。
type ACPBinaryArtifact struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	// Command 是解压后可执行文件的相对路径。
	Command string `json:"command"`
}

// ACPOutput 是一个 ACP Agent 的配置结果。
type ACPOutput struct {
	// Env 进入 T3 进程环境（包装脚本据此设置 Agent 的认证变量），可含占位凭据。
	Env map[string]string
	// Files 写入 agent 家目录（相对路径），不得含密钥。
	Files []oginit.File
	// InstanceID 是 T3 settings.json 中 providerInstances 的键；Instance 是该项的内容。
	InstanceID string
	Instance   map[string]any
	// Models 是写入 Instance 的 customModels（Agent 自己的模型 ID），也是 og-init 校正默认 / 辅助模型选择时用的列表。
	Models []string
}

// ModelSlugs 返回模型 slug 列表（acpRegistry 驱动的 customModels 是字符串数组）。
func ModelSlugs(models []Model) []string {
	out := make([]string, 0, len(models))
	for _, m := range models {
		if m.Slug != "" {
			out = append(out, m.Slug)
		}
	}
	return out
}
