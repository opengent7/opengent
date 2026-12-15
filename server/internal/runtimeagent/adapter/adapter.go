package adapter

import (
	"slices"

	"github.com/opengent7/opengent/server/internal/oginit"
)

// DriverPolicy 描述单个网关型 T3 Provider 驱动在当前实例的启用协议与默认模型（D-131）。
type DriverPolicy struct {
	Driver       string `json:"driver"`
	Protocol     string `json:"protocol,omitempty"`
	DefaultModel string `json:"default_model,omitempty"`
}

// APIKey 为明文，仅在内存中流转，不得写入文件。
type ModelProvider struct {
	ID         string `json:"id,omitempty"`
	Substitute bool   `json:"substitute,omitempty"`
	// 模型网关协议（anthropic/responses/chat），优先于同协议模型供应商（ID 与 Key 为空）。
	Gateway string  `json:"gateway,omitempty"`
	Type    string  `json:"type"`
	BaseURL string  `json:"base_url"`
	APIKey  string  `json:"api_key"`
	Models  []Model `json:"models"`
}

const (
	GatewayAnthropic = "anthropic"
	GatewayResponses = "responses"
	GatewayChat      = "chat"
)

func GatewayType(protocol string) string {
	switch protocol {
	case GatewayAnthropic:
		return "anthropic"
	case GatewayResponses, GatewayChat:
		return "openai"
	}
	return ""
}

// 平台托管（代换或模型网关）写入的模型变量禁被成员/项目 env 密钥覆盖；直接注入保留自带 Key 覆盖。
func (p ModelProvider) Managed() bool { return p.Substitute || p.Gateway != "" }

// 切片首项为默认模型。
type Model struct {
	Slug string `json:"slug"`
	Name string `json:"name,omitempty"`
}

type Output struct {
	// Env 进入 T3 进程环境（Agent 子进程继承），可含密钥。
	Env map[string]string
	// Files 写入 agent 家目录（相对路径），不得含密钥。
	Files        []oginit.File
	T3Driver     string
	CustomModels []map[string]string
	T3Config     map[string]any
	// 仅从控制面下发的环境变量中移除；成员/项目绑定的同名 env 密钥照常注入。
	DropEnv []string
}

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

type ACPAgent struct {
	Key               string     `json:"key"`
	DisplayName       string     `json:"display_name"`
	Version           string     `json:"version"`
	Package           ACPPackage `json:"package"`
	Args              []string   `json:"args"`
	AuthMethodID      string     `json:"auth_method_id"`
	ModelProviderType string     `json:"model_provider_type"`
	Wrapper           string     `json:"wrapper"`
}

// CLIOverride 描述通道 C 通用应急/长尾 CLI 覆盖包（D-131 Phase 3），所有目标（Docker/SSH/K8s/沙箱）通用。
type CLIOverride struct {
	Driver  string     `json:"driver"`
	Key     string     `json:"key"`
	Version string     `json:"version"`
	Bin     string     `json:"bin"`
	Package ACPPackage `json:"package"`
}

type ACPPackage struct {
	NPM              string                       `json:"npm,omitempty"`
	Integrity        string                       `json:"integrity,omitempty"`
	PlatformPackages map[string][]ACPPlatformNPM  `json:"platform_packages,omitempty"`
	Registry         string                       `json:"registry,omitempty"`
	Binary           map[string]ACPBinaryArtifact `json:"binary,omitempty"`
}

type ACPPlatformNPM struct {
	NPM       string `json:"npm"`
	Integrity string `json:"integrity"`
}

type ACPBinaryArtifact struct {
	URL     string `json:"url"`
	SHA256  string `json:"sha256,omitempty"`
	SHA512  string `json:"sha512,omitempty"`
	Command string `json:"command"`
}

type ACPOutput struct {
	Env map[string]string
	// Files 写入 agent 家目录（相对路径），不得含密钥。
	Files      []oginit.File
	InstanceID string
	Instance   map[string]any
	// Agent 自身格式的模型 ID，写入 customModels 并供 og-init 校正默认选择。
	Models []string
}

func ModelSlugs(models []Model) []string {
	out := make([]string, 0, len(models))
	for _, m := range models {
		if m.Slug != "" {
			out = append(out, m.Slug)
		}
	}
	return out
}

func CustomModelSlugs(customModels []map[string]string) []string {
	out := make([]string, 0, len(customModels))
	for _, m := range customModels {
		if s := m["slug"]; s != "" {
			out = append(out, s)
		}
	}
	return out
}

// ReorderModels 将 defaultModel 置顶返回新切片，不修改原切片。
func ReorderModels(models []Model, defaultModel string) []Model {
	if len(models) <= 1 || defaultModel == "" {
		return slices.Clone(models)
	}
	idx := slices.IndexFunc(models, func(m Model) bool { return m.Slug == defaultModel })
	if idx <= 0 {
		return slices.Clone(models)
	}
	out := make([]Model, 0, len(models))
	out = append(out, models[idx])
	out = append(out, models[:idx]...)
	out = append(out, models[idx+1:]...)
	return out
}
