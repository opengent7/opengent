package adapter

import (
	"slices"

	"github.com/opengent7/opengent/server/internal/oginit"
)

type DriverPolicy struct {
	Driver       string `json:"driver"`
	Protocol     string `json:"protocol,omitempty"`
	DefaultModel string `json:"default_model,omitempty"`
}

type ModelProvider struct {
	ID         string  `json:"id,omitempty"`
	Substitute bool    `json:"substitute,omitempty"`
	Gateway    string  `json:"gateway,omitempty"`
	Type       string  `json:"type"`
	BaseURL    string  `json:"base_url"`
	APIKey     string  `json:"api_key"`
	Models     []Model `json:"models"`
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

func (p ModelProvider) Managed() bool { return p.Substitute || p.Gateway != "" }

type Model struct {
	Slug string `json:"slug"`
	Name string `json:"name,omitempty"`
}

type Output struct {
	Env          map[string]string
	Files        []oginit.File
	T3Driver     string
	CustomModels []map[string]string
	T3Config     map[string]any
	DropEnv      []string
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
	Env        map[string]string
	Files      []oginit.File
	InstanceID string
	Instance   map[string]any
	Models     []string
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
