package litellm

import (
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const PluginKey = "litellm"

const Version = "1.1.0"

const BackendVersion = "v1.83.14"

var BackendVersions = []string{BackendVersion, "v1.72.2"}

var CapabilityTiers = map[string]modelgateway.ManagementTier{
	modelgateway.CapabilityQuotaRead:   modelgateway.TierInference,
	modelgateway.CapabilityPricingRead: modelgateway.TierInference,
}

func Backend() connector.Backend {
	return connector.Backend{
		PluginKey:        PluginKey,
		Version:          Version,
		BackendVersions:  BackendVersions,
		Protocols:        []wire.Protocol{wire.Chat, wire.Responses, wire.Anthropic},
		AuthHeader:       native.HeaderAuthorization,
		CompatibilityRef: "compatibility/litellm.json",
		Capabilities: []string{
			modelgateway.CapabilityModels,
			modelgateway.CapabilityQuotaRead,
			modelgateway.CapabilityPricingRead,
		},
		CapabilityTiers:     CapabilityTiers,
		ManagementEndpoints: ManagementEndpoints,
		Management: connector.ManagementOps{
			Quota:   readQuota,
			Pricing: readPricing,
		},
		TraceHeader: "X-LiteLLM-Call-Id",
	}
}

func New(opt connector.Options) *connector.Connector {
	return connector.New(Backend(), opt)
}
