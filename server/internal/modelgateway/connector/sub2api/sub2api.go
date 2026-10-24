// Package sub2api 是 Sub2API（Wei-Shaw/sub2api，LGPL-3.0）的外部 connector（plugin_key=sub2api，plan §2.1、§2.3、
// §6.4，阶段 2 第 3 步）。Sub2API 由服务运维方独立部署，OpenGent 不链接其代码，只调用它的推理 API；依据的是固定版本
// 0.2.16（01842576b3d5）的源码：
//
//   - 推理：POST /v1/messages、/v1/chat/completions、/v1/responses（backend/internal/server/routes/gateway.go 的 /v1
//     组），流式为 SSE；按推理 Key 所属 group 的 platform 分派（anthropic 平台走 GatewayHandler，openai 等走
//     OpenAIGatewayHandler，两者都接受三种协议并在内部转换）。GET /v1/models 列出模型。
//   - 推理鉴权（server/middleware/api_key_auth.go）：依次取 Authorization: Bearer、x-api-key、x-goog-api-key，
//     ?key= / ?api_key= 一律 400；connector 只发 Bearer。Sub2API 只按头白名单（service/gateway_service.go 的
//     allowedHeaders）把请求头转发给它的上游，X-OpenGent-Request-Id / X-OpenGent-Attempt-Id 不在白名单中，不出
//     Sub2API；Sub2API 也不读取它们（它自己的请求 ID 在 X-Client-Request-ID 响应头）。
//   - 错误（只按状态码与错误对象的 type / code 分类，message 不读取、不回显）：鉴权中间件的错误体是顶层
//     `{"code","message"}`（INVALID_API_KEY / API_KEY_DISABLED 401，API_KEY_EXPIRED / INSUFFICIENT_BALANCE /
//     SUBSCRIPTION_NOT_FOUND 403，API_KEY_QUOTA_EXHAUSTED 429），按状态码归为 auth、auth、rate_limited；计费窗口
//     超限 429 `rate_limit_exceeded`（带 Retry-After）为 rate_limited；没有可用账户 503 `api_error` 与它的上游失败
//     （上游 401 / 403 / 5xx 映射成 502 `upstream_error`，上游 429 为 429 `rate_limit_error`，529 为 503
//     `overloaded_error`，handler/gateway_handler.go 的 mapUpstreamError）为 upstream_http 或 rate_limited；group
//     不允许或没有账户支持的模型 404（`not_found_error` / `model_not_found`）为 bad_request。首字节之前的 auth、
//     rate_limited 与 upstream_http 可切换。
//   - 流式请求在等待并发槽位时 Sub2API 先回 200 并写 ping 事件，此后的失败（没有可用账户、上游失败）只能以流内错误
//     事件（Responses 为 response.failed）结束，connector 报 upstream_stream，Host 不再切换。
//   - 管理面 /api/v1/admin/*（admin JWT 或 Admin API Key，x-api-key）与推理 Key 分开。管理能力按统一词表与级别声明
//     （CapabilityTiers，plan §6.1.1）：已实现的是 inference 级别——推理 Key 读 /v1/usage（额度、订阅窗口、余额、用量）与
//     /v1/sub2api/billing（倍率），与 dedicated 级别——Admin API Key 读连接分组的账户、分组与管理员用量（按请求对账），只在
//     连接满足专属后端的隔离条件时由 Host 交给这些读取，见 management.go。
//
// 部署前提与正文日志结论见 plan §2.4：Sub2API 0.2.16 在上游错误路径无条件把上游错误正文（前 1000 字节）写入错误级
// 日志，并经 ops 系统日志落到它自己的 PostgreSQL，没有配置项可以关闭；产品负责人 2026-10-22 接受这一已知情况，
// 由运维方选择启用（Compose profile sub2api、Helm sub2api.enabled）后放行成员流量。
// 内层的账户切换上限 gateway.max_account_switches 建议设为 1（外层失败切换由 OpenGent 负责）。
package sub2api

import (
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// PluginKey 是 Sub2API connector 的稳定 key（与 domain.GatewayPluginSub2API 一致）。
const PluginKey = "sub2api"

// Version 是 connector 的版本。
const Version = "1.2.1"

// BackendVersion 是已验证的 Sub2API 版本（plan §2.1：tag 0.2.16 = 01842576b3d5，镜像
// weishaw/sub2api:0.2.16@sha256:799e9b4ee9e3164f13fe74f4df93022048cb902eda533b98fe5751c883eb1a7c）。
const BackendVersion = "0.2.16"

// CapabilityTiers 是 Sub2API 0.2.16 的管理能力与级别（plan §6.1.1、§6.4）：推理 Key 可读自己的额度、用量与倍率（inference）；
// 按请求对账、账户、分组读取与路由写入需要 Admin API Key（dedicated，路由写入暂缓）。没有 self 级别（用户只有 JWT，不能保存）；
// 推理 Key 签发在 0.2.16 不可行，OAuth 不支持。
var CapabilityTiers = map[string]modelgateway.ManagementTier{
	modelgateway.CapabilityQuotaRead:      modelgateway.TierInference,
	modelgateway.CapabilityUsageRead:      modelgateway.TierInference,
	modelgateway.CapabilityPricingRead:    modelgateway.TierInference,
	modelgateway.CapabilityUsageReconcile: modelgateway.TierDedicated,
	modelgateway.CapabilityAccountsRead:   modelgateway.TierDedicated,
	modelgateway.CapabilityRoutesRead:     modelgateway.TierDedicated,
	modelgateway.CapabilityRoutesWrite:    modelgateway.TierDedicated,
}

// Backend 是 Sub2API 的后端描述。
func Backend() connector.Backend {
	return connector.Backend{
		PluginKey: PluginKey, Version: Version, BackendVersions: []string{BackendVersion},
		Protocols:  []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses},
		AuthHeader: native.HeaderAuthorization,
		// CompatibilityRef 是模型网关插件目录（modelgateway/catalog）中的兼容性记录：锁定的后端版本、已验证能力与已知情况。
		CompatibilityRef: "compatibility/sub2api.json",
		// inference 级别的三项读取（推理 Key 读 /v1/usage 与 /v1/sub2api/billing）与 dedicated 级别的三项读取（Admin API Key 读
		// 连接分组的账户、分组与管理员用量）已实现并验收；路由写入暂缓。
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
		// TraceHeader 是 Sub2API 的请求 ID（响应头 X-Client-Request-ID），供之后按请求对账（dedicated 级别的管理员用量）。
		TraceHeader: "X-Client-Request-ID",
	}
}

// New 创建 Sub2API connector。
func New(opt connector.Options) *connector.Connector {
	return connector.New(Backend(), opt)
}
