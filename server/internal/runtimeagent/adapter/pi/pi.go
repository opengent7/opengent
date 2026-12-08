package pi

import (
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

// 托管模型时禁被成员/项目 env 密钥覆盖或重定向配置目录。
var EnvNames = []string{domain.PiAPIKeyEnv, "PI_CODING_AGENT_DIR"}

// Configure 生成 Pi 的受管配置：真实/占位密钥仅入进程 env（OPENGENT_PI_API_KEY），
// .pi/agent/models.json 仅写 "$OPENGENT_PI_API_KEY" 引用，绝不落盘明文密钥。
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
