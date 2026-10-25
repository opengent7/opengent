// Package cliproxyapi 是 CLIProxyAPI（router-for-me/CLIProxyAPI，MIT）的外部 connector（plugin_key=cliproxyapi，
// plan §2.1、§2.3、§6.4，阶段 2 第 1 步）。CLIProxyAPI 由服务运维方独立部署（建议租户专用实例，plan §2.3），OpenGent
// 不链接其代码，只调用它的推理 API；依据的是固定版本 v8.0.36（20c9095cac08）的源码：
//
//   - 推理：POST /v1/chat/completions、/v1/responses、/v1/messages（internal/api/server_routes.go 的 v1 组），
//     流式为 SSE；GET /v1/models 列出模型。v1 组经 AuthMiddleware 校验 access.api-keys 中的推理 Key，
//     Authorization: Bearer 优先于 X-Api-Key（internal/access/config_access/provider.go），connector 只发 Bearer。
//   - 错误：推理 Key 无效为 401 `{"error":"Invalid API key"}`；后端内部账户需要重新授权为 401
//     `authentication_error / upstream_authentication_required`；403 `permission_error`；限流 429（带 Retry-After）；
//     未知模型 404 `model_not_found`；没有可用账户 5xx（sdk/api/handlers/handlers.go 的
//     BuildErrorResponseBodyWithError）。分别归为 auth、auth、rate_limited、bad_request、upstream_http；只按状态码与
//     type / code 分类，message 中的模型名与上游摘要不读取、不回显。
//   - 管理面 /v8/management（另有兼容的 /v0/management）使用单独的 Management Key（management.secret-key），与推理
//     Key 分开。它是全局权限，管理能力全部是 dedicated 级别（CapabilityTiers，plan §6.1.1）：只在连接满足专属后端的隔离条件
//     （平台开关、租户确认、唯一性检查）时由 Host 交给管理读取；已实现只读凭据列表上的 accounts.read、quota.read 与
//     usage.read（只有请求数），见 management.go；托管轮换推理 Key（tokens.issue：客户端 Key 列表带 If-Match 的读取与整体替换），
//     见 tokens.go。没有 inference 级别的管理读取。
//
// 部署前提（plan §2.4）：server.commercial-mode=true、observability.logs.request-log=false、logging-to-file=false，
// 并把 routing.retry.request-retry 设为 0、max-retry-credentials 设为 1（外层失败切换由 OpenGent 负责）。
package cliproxyapi

import (
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// PluginKey 是 CLIProxyAPI connector 的稳定 key（与 domain.GatewayPluginCLIProxyAPI 一致）。
const PluginKey = "cliproxyapi"

// Version 是 connector 的版本。
const Version = "1.3.2"

// BackendVersion 是已验证的 CLIProxyAPI 版本（plan §2.1：tag v8.0.36 = 20c9095cac08，镜像
// eceasy/cli-proxy-api:v8.0.36@sha256:bc25ea627f675e4e3714f48d3b1dd22643e45464dcc1c3c7c5688f51bc6b49fb）。
const BackendVersion = "v8.0.36"

// Backend 是 CLIProxyAPI 的后端描述。
func Backend() connector.Backend {
	return connector.Backend{
		PluginKey: PluginKey, Version: Version, BackendVersions: []string{BackendVersion},
		Protocols:  []wire.Protocol{wire.Chat, wire.Responses, wire.Anthropic},
		AuthHeader: native.HeaderAuthorization,
		// CompatibilityRef 是模型网关插件目录（modelgateway/catalog）中的兼容性记录：锁定的后端版本、已验证能力与已知情况。
		CompatibilityRef: "compatibility/cliproxyapi.json",
		// dedicated 级别的三项只读能力（凭据列表）与托管轮换推理 Key（access.api-keys，PR E.7）已实现并验收；OAuth（暂缓，D6）未实现。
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

// CapabilityTiers 是 CLIProxyAPI v8.0.36 的管理能力与级别（plan §6.1.1、§6.4）：只有一个全局管理密钥（/v8/management），能改写
// 全部配置、OAuth 文件与客户端 Key，因此全部是 dedicated；没有 inference 级别的管理读取。价格、对账与路由不支持；OAuth 暂缓（D6）。
var CapabilityTiers = map[string]modelgateway.ManagementTier{
	modelgateway.CapabilityQuotaRead:    modelgateway.TierDedicated,
	modelgateway.CapabilityUsageRead:    modelgateway.TierDedicated,
	modelgateway.CapabilityAccountsRead: modelgateway.TierDedicated,
	modelgateway.CapabilityTokensIssue:  modelgateway.TierDedicated,
	modelgateway.CapabilityOAuth:        modelgateway.TierDedicated,
}

// New 创建 CLIProxyAPI connector。
func New(opt connector.Options) *connector.Connector {
	return connector.New(Backend(), opt)
}
