// Package sub2api 对接外部 Sub2API 0.2.16；该版本上游错误路径会无条件记录前 1000 字节上游错误体且无法关闭。
package sub2api

import (
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const PluginKey = "sub2api"

const Version = "1.2.2"

const BackendVersion = "0.2.16"

// 不提供 self（仅支持 JWT，不宜持久化）与 tokens.issue（0.2.16 不支持）。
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
		PluginKey: PluginKey, Version: Version, BackendVersions: []string{BackendVersion},
		Protocols:        []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses},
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
