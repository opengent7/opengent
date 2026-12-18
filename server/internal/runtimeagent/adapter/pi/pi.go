package pi

import (
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

var EnvNames = []string{domain.PiAPIKeyEnv, "PI_CODING_AGENT_DIR"}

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
		entry := map[string]string{"slug": domain.PiModelSlug(m.Slug)}
		if m.Name != "" {
			entry["name"] = m.Name
		}
		custom = append(custom, entry)
	}
	return adapter.Output{
		Env: map[string]string{
			domain.PiAPIKeyEnv: p.APIKey,
		},
		Files: []oginit.File{
			{
				Path:    domain.PiModelsFilePath,
				Content: domain.PiModelsJSON(protocol, p.BaseURL, rewriteModels),
				Mode:    0o600,
			},
		},
		T3Driver:     domain.ProviderDriverPi,
		CustomModels: custom,
	}
}
