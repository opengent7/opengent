package cliproxyapi

import (
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const PluginKey = "cliproxyapi"

const Version = "1.3.2"

const BackendVersion = "v8.0.36"

func Backend() connector.Backend {
	return connector.Backend{
		PluginKey: PluginKey, Version: Version, BackendVersions: []string{BackendVersion},
		Protocols:        []wire.Protocol{wire.Chat, wire.Responses, wire.Anthropic},
		AuthHeader:       native.HeaderAuthorization,
		CompatibilityRef: "compatibility/cliproxyapi.json",
		Capabilities: []string{
			modelgateway.CapabilityModels, modelgateway.CapabilityQuotaRead, modelgateway.CapabilityUsageRead,
			modelgateway.CapabilityAccountsRead, modelgateway.CapabilityTokensIssue,
		},
		OptionalCapabilities: []string{modelgateway.CapabilityOAuth},
		CapabilityTiers:      CapabilityTiers,
		ManagementEndpoints:  ManagementEndpoints,
		// 同一客户端 IP 连续 5 次管理密钥错误会被封禁 30 分钟：本进程对同一地址最多发出 4 次连续被拒的请求。
		AuthFailures: connector.AuthFailureLimit{Limit: 4},
		Management: connector.ManagementOps{
			Quota: readQuota, Usage: readUsage, Accounts: listAccounts, ProbeScope: probeScope,
			CurrentToken: currentToken, IssueToken: issueToken, RevokeToken: revokeToken,
		},
	}
}

// 全部限定为 dedicated：CLIProxyAPI 仅单一全局管理密钥，可改写全部配置与客户端 Key。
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
