package sub2api

import (
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const PluginKey = "sub2api"

const Version = "1.3.0"

const BackendVersion = "0.2.33"

var BackendVersions = []string{BackendVersion, "0.2.16"}

var CapabilityTiers = map[string]modelgateway.ManagementTier{
	modelgateway.CapabilityQuotaRead:      modelgateway.TierInference,
	modelgateway.CapabilityUsageRead:      modelgateway.TierInference,
	modelgateway.CapabilityPricingRead:    modelgateway.TierInference,
	modelgateway.CapabilityUsageReconcile: modelgateway.TierDedicated,
	modelgateway.CapabilityAccountsRead:   modelgateway.TierDedicated,
	modelgateway.CapabilityRoutesRead:     modelgateway.TierDedicated,
	modelgateway.CapabilityRoutesWrite:    modelgateway.TierDedicated,
}

func Backend() connector.Backend {
	return connector.Backend{
		PluginKey: PluginKey, Version: Version, BackendVersions: BackendVersions,
		Protocols:        []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses, wire.Gemini},
		AuthHeader:       native.HeaderAuthorization,
		CompatibilityRef: "compatibility/sub2api.json",
		Capabilities: []string{
			modelgateway.CapabilityModels, modelgateway.CapabilityQuotaRead, modelgateway.CapabilityUsageRead,
			modelgateway.CapabilityPricingRead, modelgateway.CapabilityUsageReconcile, modelgateway.CapabilityAccountsRead,
			modelgateway.CapabilityRoutesRead,
		},
		OptionalCapabilities: []string{modelgateway.CapabilityRoutesWrite},
		CapabilityTiers:      CapabilityTiers,
		ManagementEndpoints:  ManagementEndpoints,
		Management: connector.ManagementOps{
			Quota: readQuota, Usage: readUsage, Pricing: readPricing, ProbeScope: probeScope, Accounts: listAccounts,
			Routes: readRoutes, Requests: readRequests, Reconcile: readReconciliation,
		},
		TraceHeader: "X-Client-Request-ID",
	}
}

func New(opt connector.Options) *connector.Connector {
	return connector.New(Backend(), opt)
}
