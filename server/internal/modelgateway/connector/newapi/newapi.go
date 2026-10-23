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
//   - 管理面 /api/*（PAT `nap_…` 或控制台会话，另需 New-Api-User 头）与推理令牌分开。本 connector 未实现任何管理操作：
//     §6.5 的 Token / group / channel 映射、quota 与倍率归一、日志对账在 manifest 中都是 unsupported（ManagementScopes
//     记录每项将来需要申请的 PAT scope），也从不接收管理凭据。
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
const Version = "1.0.0"

// BackendVersion 是已验证的 New API 版本（plan §2.1：tag v1.0.0-rc.44 = 633b4c5b190d，镜像
// calciumion/new-api:v1.0.0-rc.44@sha256:67bf271602177ff31bbb4b34f20d5f33003d3108514bd23412cff66498c05a84）。
const BackendVersion = "v1.0.0-rc.44"

// New API 的管理与计量能力（plan §6.5）：本版本都未实现，manifest 中为 unsupported。
const (
	CapabilityChannelsRead  = "channels.read"
	CapabilityGroupsRead    = "groups.read"
	CapabilityTokensManage  = "tokens.manage"
	CapabilityChannelsWrite = "channels.write"
	CapabilityChannelsOp    = "channels.operate"
	CapabilityGroupsWrite   = "groups.write"
	CapabilityLogsRead      = "logs.read"
	CapabilityQuotaRead     = "quota.read"
)

// ManagementScopes 是每项管理能力将来需要的 New API PAT scope（plan §6.5，按启用的操作最小申请，不申请整表权限；
// 全局倍率与重试配置是 root-only 的 option:write，不作为插件能力）。models（自动发现）不需要 PAT：推理令牌的
// GET /v1/models 已列出令牌可用的模型，只是尚未接入目录，状态同样是 unsupported。
var ManagementScopes = map[string][]string{
	CapabilityChannelsRead:           {"channel:read"},
	CapabilityGroupsRead:             {"group:read"},
	modelgateway.CapabilityUsageRead: {"usage:read"},
	CapabilityLogsRead:               {"log:read"},
	CapabilityQuotaRead:              {"usage:read"},
	CapabilityTokensManage:           {"api_key:read", "api_key:write"},
	CapabilityChannelsWrite:          {"channel:write", "channel:sensitive_write"},
	CapabilityChannelsOp:             {"channel:operate"},
	CapabilityGroupsWrite:            {"group:write"},
}

// Backend 是 New API 的后端描述。
func Backend() connector.Backend {
	return connector.Backend{
		PluginKey: PluginKey, Version: Version, BackendVersions: []string{BackendVersion},
		Protocols:  []wire.Protocol{wire.Chat, wire.Responses, wire.Anthropic},
		AuthHeader: native.HeaderAuthorization,
		// CompatibilityRef 是模型网关插件目录（modelgateway/catalog）中的兼容性记录：锁定的后端版本、已验证能力与已知情况。
		CompatibilityRef: "compatibility/new-api.json",
		Capabilities:     []string{modelgateway.CapabilityModels},
		OptionalCapabilities: []string{
			CapabilityChannelsRead, CapabilityGroupsRead, modelgateway.CapabilityUsageRead,
			CapabilityLogsRead, CapabilityQuotaRead, CapabilityTokensManage, CapabilityChannelsWrite, CapabilityChannelsOp,
			CapabilityGroupsWrite,
		},
	}
}

// New 创建 New API connector。
func New(opt connector.Options) *connector.Connector {
	return connector.New(Backend(), opt)
}
