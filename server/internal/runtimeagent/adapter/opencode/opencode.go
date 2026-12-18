package opencode

import (
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

var EnvNames = []string{domain.OpenCodeConfigEnv, domain.OpenCodeAPIKeyEnv, "OPENCODE_CONFIG", "OPENCODE_CONFIG_DIR"}

func Configure(p adapter.ModelProvider, protocol string) adapter.Output {
	if protocol == "" {
		protocol = p.Gateway
	}
	if protocol == "" {
		if p.Type == "anthropic" {
			protocol = domain.GatewayProtocolAnthropic
		} else {
			protocol = domain.GatewayProtocolChat
		}
	}
	rewriteModels := make([]domain.ProviderRewriteModel, 0, len(p.Models))
	custom := make([]map[string]string, 0, len(p.Models))
	for _, m := range p.Models {
		if m.Slug == "" {
			continue
		}
		rewriteModels = append(rewriteModels, domain.ProviderRewriteModel{Slug: m.Slug, Name: m.Name})
		entry := map[string]string{"slug": domain.OpenCodeModelSlug(m.Slug)}
		if m.Name != "" {
			entry["name"] = m.Name
		}
		custom = append(custom, entry)
	}
	env := map[string]string{
		domain.OpenCodeAPIKeyEnv: p.APIKey,
		domain.OpenCodeConfigEnv: domain.OpenCodeConfigContent(protocol, p.BaseURL, rewriteModels),
	}
	return adapter.Output{
		Env:          env,
		T3Driver:     domain.ProviderDriverOpenCode,
		CustomModels: custom,
		T3Config:     map[string]any{"serverUrl": ""},
	}
}
