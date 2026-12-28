package cliproxyapi

import (
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const PluginKey = "cliproxyapi"

const Version = "1.4.0"

const BackendVersion = "v8.1.40"

var BackendVersions = []string{BackendVersion, "v8.0.36"}

func Backend() connector.Backend {
	return connector.Backend{
		PluginKey: PluginKey, Version: Version, BackendVersions: BackendVersions,
		Protocols:        []wire.Protocol{wire.Chat, wire.Responses, wire.Anthropic, wire.Gemini},
		AuthHeader:       native.HeaderAuthorization,
		CompatibilityRef: "compatibility/cliproxyapi.json",
		Capabilities: []string{
			modelgateway.CapabilityModels, modelgateway.CapabilityQuotaRead, modelgateway.CapabilityUsageRead,
			modelgateway.CapabilityAccountsRead, modelgateway.CapabilityTokensIssue,
		},
		OptionalCapabilities: []string{modelgateway.CapabilityOAuth},
		CapabilityTiers:      CapabilityTiers,
		ManagementEndpoints:  ManagementEndpoints,
		AuthFailures:         connector.AuthFailureLimit{Limit: 4},
		Management: connector.ManagementOps{
			Quota: readQuota, Usage: readUsage, Accounts: listAccounts, ProbeScope: probeScope,
			CurrentToken: currentToken, IssueToken: issueToken, RevokeToken: revokeToken,
		},
	}
}

var CapabilityTiers = map[string]modelgateway.ManagementTier{
	modelgateway.CapabilityQuotaRead:    modelgateway.TierDedicated,
	modelgateway.CapabilityUsageRead:    modelgateway.TierDedicated,
	modelgateway.CapabilityAccountsRead: modelgateway.TierDedicated,
	modelgateway.CapabilityTokensIssue:  modelgateway.TierDedicated,
	modelgateway.CapabilityOAuth:        modelgateway.TierDedicated,
}

func New(opt connector.Options) *connector.Connector {
	return connector.New(Backend(), opt)
}
