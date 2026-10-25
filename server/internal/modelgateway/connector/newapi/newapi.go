// Package newapi 是 New API（QuantumNous/new-api，AGPL-3.0）的外部 connector（plugin_key=new-api，plan §2.1、§2.3、§6.4、
// §6.5，阶段 2 第 2 步）。New API 由服务运维方独立部署，OpenGent 不链接其代码，只调用它的推理 API；依据的是固定版本
// v1.0.0-rc.44（633b4c5b190d，镜像 calciumion/new-api:v1.0.0-rc.44@sha256:67bf2716…）的源码：
//
//   - 推理：POST /v1/chat/completions、/v1/messages（router/relay-router.go）与 /v1/responses（host protocol 注册，
//     没有插件接管时回落到 Relay），流式为 SSE；GET /v1/models 列出令牌可用的模型。/v1/messages/count_tokens 在该版本
//     未注册（TODO 注释），Gemini、Realtime、Responses WebSocket 与 /v1/responses/compact 不在本 connector 的协议内。
//   - 鉴权：TokenAuth 取 Authorization（Bearer），去掉 `sk-` 前缀后按 `-` 截取第一段为令牌 key（其后的段是管理员令牌
//     指定渠道用的）；/v1/messages 与 /v1/models 上 x-api-key 会覆盖 Authorization。connector 只发 Bearer，令牌原样发送。
//   - 错误：令牌无效 / 过期 / 额度用尽 401 `new_api_error`；令牌无权访问该模型 403；额度不足 403 `insufficient_user_quota`；
//     没有可用渠道（含未知模型）503 `model_not_found`；渠道上游的错误按上游状态码透传（429、5xx 等）；连不上渠道 500
//     `do_request_failed`。分别归为 auth、auth、auth、upstream_http、按状态、upstream_http；只按状态码与 type / code 分类，
//     message 中的模型名、额度与上游原文不读取、不回显。
//   - 管理面 /api/*（PAT `nap_…` 或控制台会话，另需 New-Api-User 头）与推理令牌分开。管理能力按统一词表与级别声明
//     （CapabilityTiers，plan §6.1.1）：inference 级别的 quota.read——推理令牌读 GET /api/usage/token/；self 级别（普通用户的 PAT，
//     个人 scope）的级别探测、钱包额度、用量与按请求对账、价格、分组与模型；dedicated 级别（管理员 PAT）的渠道读取，以及用量、对账与
//     分组改读全部用户的数据（management.go）；self 级别的托管轮换推理令牌（tokens.go，PAT 另需 api_key:reveal）；路由写入在 manifest
//     中仍是 unsupported（ManagementScopes 记录每项需要申请的 PAT scope）。
//
// 部署前提（plan §2.4）：DEBUG=false（DEBUG 时请求正文整段写日志）、ERROR_LOG_ENABLED=false（错误日志表会保存上游错误
// 原文）、`--log-dir=` 不写日志文件，内层重试 RetryTimes=0（外层失败切换由 OpenGent 负责）；关闭 DEBUG 后仍有错误路径把
// 上游错误正文写到标准输出，见 plan §2.4。
package newapi

import (
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// PluginKey 是 New API connector 的稳定 key（与 domain.GatewayPluginNewAPI、OpenAPI 的 plugin_key 枚举一致）。
const PluginKey = "new-api"

// Version 是 connector 的版本。
const Version = "1.4.2"

// BackendVersion 是已验证的 New API 版本（plan §2.1：tag v1.0.0-rc.44 = 633b4c5b190d，镜像
// calciumion/new-api:v1.0.0-rc.44@sha256:67bf271602177ff31bbb4b34f20d5f33003d3108514bd23412cff66498c05a84）。
const BackendVersion = "v1.0.0-rc.44"

// ManagementScopes 是 self / dedicated 级别的每项管理能力将来需要的 New API PAT scope（plan §6.5、§6.1.1；v1.0.0-rc.44 的
// middleware/access_token_routes.go），按启用的操作最小申请，不申请整表权限；空列表表示任何 PAT 都可（accessTokenAnyRule）。
// inference 级别的 quota.read 用推理令牌，不需要 PAT。tokens.issue 另需 api_key:reveal（RevealScope）：只在租户专属的普通用户 PAT 上
// 可选申请（D2，产品决定 159），级别探测确认后才具备。全局倍率与重试配置是 root-only 的 option:write，不作为插件能力。
var ManagementScopes = map[string][]string{
	modelgateway.CapabilityUsageRead:      {"usage:read"},
	modelgateway.CapabilityUsageReconcile: {"usage:read"},
	modelgateway.CapabilityPricingRead:    {},
	modelgateway.CapabilityRoutesRead:     {"profile:read"},
	modelgateway.CapabilityAccountsRead:   {"channel:read"},
	modelgateway.CapabilityRoutesWrite:    {"channel:write", "group:write"},
	modelgateway.CapabilityTokensIssue:    {"api_key:read", "api_key:write"},
}

// DedicatedScopes 是 dedicated 级别（管理员 PAT）每项读取需要的 scope：级别探测 profile:read；用量与对账改读全部用户的聚合与日志
// （log:read）；分组读全部分组与启用的模型（group:read、channel:read）；账户读渠道（channel:read）。
var DedicatedScopes = map[string][]string{
	"scope.probe":                         {"profile:read"},
	modelgateway.CapabilityUsageRead:      {"log:read"},
	modelgateway.CapabilityUsageReconcile: {"log:read"},
	modelgateway.CapabilityPricingRead:    {},
	modelgateway.CapabilityRoutesRead:     {"group:read", "channel:read"},
	modelgateway.CapabilityAccountsRead:   {"channel:read"},
}

// RevealScope 是读取已存推理令牌明文的 scope（POST /api/token/:id/key）：只有托管轮换需要新令牌的明文，可选申请（D2，产品决定
// 159）；级别探测以令牌 ID 0 确认（probeReveal），没有时 tokens.issue 不可用（credential_scope_missing）。
const RevealScope = "api_key:reveal"

// CapabilityTiers 是 New API v1.0.0-rc.44 的管理能力与级别（plan §6.1.1、§6.4）：推理令牌可读自己的额度（quota.read）；用量、
// 对账、价格、分组与令牌签发需要普通用户的 PAT（self）；渠道读取与路由写入需要管理员 PAT（dedicated，路由写入暂缓）。不支持
// OAuth。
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

// Backend 是 New API 的后端描述。
func Backend() connector.Backend {
	return connector.Backend{
		PluginKey: PluginKey, Version: Version, BackendVersions: []string{BackendVersion},
		Protocols:  []wire.Protocol{wire.Chat, wire.Responses, wire.Anthropic},
		AuthHeader: native.HeaderAuthorization,
		// CompatibilityRef 是模型网关插件目录（modelgateway/catalog）中的兼容性记录：锁定的后端版本、已验证能力与已知情况。
		CompatibilityRef: "compatibility/new-api.json",
		// quota.read（inference 级别，推理令牌读 /api/usage/token/）、self 级别的 usage.read、usage.reconcile、pricing.read、
		// routes.read、托管轮换推理令牌 tokens.issue（普通用户 PAT，另需 api_key:reveal，PR E.7）与 dedicated 级别的渠道读取（管理员
		// PAT）已实现并验收；路由写入尚未实现。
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
		// TraceHeader 是 New API 的请求 ID（middleware/request-id.go，与日志表的 request_id 相同），供按请求对账。
		TraceHeader: "X-Oneapi-Request-Id",
	}
}

// New 创建 New API connector。
func New(opt connector.Options) *connector.Connector {
	return connector.New(Backend(), opt)
}
