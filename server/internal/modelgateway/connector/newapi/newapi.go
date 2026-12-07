package newapi

import (
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const PluginKey = "new-api"

const Version = "1.4.2"

const BackendVersion = "v1.0.0-rc.44"

// 各管理能力最小 PAT scope（空列表表示任意有效 PAT）；全局 option:write 严禁纳入。
var ManagementScopes = map[string][]string{
	modelgateway.CapabilityUsageRead:      {"usage:read"},
	modelgateway.CapabilityUsageReconcile: {"usage:read"},
	modelgateway.CapabilityPricingRead:    {},
	modelgateway.CapabilityRoutesRead:     {"profile:read"},
	modelgateway.CapabilityAccountsRead:   {"channel:read"},
	modelgateway.CapabilityRoutesWrite:    {"channel:write", "group:write"},
	modelgateway.CapabilityTokensIssue:    {"api_key:read", "api_key:write"},
}

var DedicatedScopes = map[string][]string{
	"scope.probe":                         {"profile:read"},
	modelgateway.CapabilityUsageRead:      {"log:read"},
	modelgateway.CapabilityUsageReconcile: {"log:read"},
	modelgateway.CapabilityPricingRead:    {},
	modelgateway.CapabilityRoutesRead:     {"group:read", "channel:read"},
	modelgateway.CapabilityAccountsRead:   {"channel:read"},
}

const RevealScope = "api_key:reveal"

var CapabilityTiers = map[string]modelgateway.ManagementTier{
	modelgateway.CapabilityQuotaRead:      modelgateway.TierInference,
	modelgateway.CapabilityUsageRead:      modelgateway.TierSelf,
	modelgateway.CapabilityUsageReconcile: modelgateway.TierSelf,
	modelgateway.CapabilityPricingRead:    modelgateway.TierSelf,
	modelgateway.CapabilityAccountsRead:   modelgateway.TierDedicated,
	modelgateway.CapabilityRoutesRead:     modelgateway.TierSelf,
	modelgateway.CapabilityRoutesWrite:    modelgateway.TierDedicated,
	modelgateway.CapabilityTokensIssue:    modelgateway.TierSelf,
}

func Backend() connector.Backend {
	return connector.Backend{
		PluginKey: PluginKey, Version: Version, BackendVersions: []string{BackendVersion},
		Protocols:        []wire.Protocol{wire.Chat, wire.Responses, wire.Anthropic},
		AuthHeader:       native.HeaderAuthorization,
		CompatibilityRef: "compatibility/new-api.json",
		Capabilities: []string{
			modelgateway.CapabilityModels, modelgateway.CapabilityQuotaRead, modelgateway.CapabilityUsageRead,
			modelgateway.CapabilityUsageReconcile, modelgateway.CapabilityPricingRead, modelgateway.CapabilityAccountsRead,
			modelgateway.CapabilityRoutesRead, modelgateway.CapabilityTokensIssue,
		},
		OptionalCapabilities: []string{modelgateway.CapabilityRoutesWrite},
		CapabilityTiers:      CapabilityTiers,
		ManagementEndpoints:  ManagementEndpoints,
		Management: connector.ManagementOps{
			Quota: readQuota, ProbeScope: probeScope, Usage: readSelfUsage, Pricing: readPricing, Routes: readRoutes,
			UserQuota: readUserQuota, Accounts: listAccounts, Reconcile: readReconciliation,
			CurrentToken: currentToken, IssueToken: issueToken, RevokeToken: revokeToken,
		},
		TraceHeader: "X-Oneapi-Request-Id",
	}
}

func New(opt connector.Options) *connector.Connector {
	return connector.New(Backend(), opt)
}
