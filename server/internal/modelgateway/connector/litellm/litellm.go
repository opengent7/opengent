// Package litellm 是 LiteLLM Proxy（BerriAI/litellm，MIT）的外部 connector（plugin_key=litellm，D-127）。
// LiteLLM Proxy 由服务运维方独立部署，OpenGent 不链接其代码，只调用其 OpenAI / Anthropic 兼容推理 API 与只读推理级信息端点；
// 依据固定版本 v1.72.2 的公开接口契约：
//
//   - 推理：POST /v1/chat/completions、/v1/responses、/v1/messages，流式为 SSE；GET /v1/models 列出可用模型。
//   - 推理鉴权：Authorization: Bearer <virtual_key>。响应头 X-LiteLLM-Call-Id 作为后端请求追踪 ID（TraceHeader），
//     写入 llm_attempts.backend_trace_id，不记录正文或凭据。
//   - 管理能力（只读、仅 inference 级别）：使用推理 Key 自身权限读取 GET /key/info（预算、已用金额、重置窗口与状态）与
//     GET /model/info（模型级 Token 单价），严格限制在 ManagementEndpoints 白名单内；绝不读取或暴露 litellm_params、
//     master key、消费日志正文或其他租户数据。
package litellm

import (
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// PluginKey 是 LiteLLM Proxy connector 的稳定 key（与 domain.GatewayPluginLiteLLM 一致）。
const PluginKey = "litellm"

// Version 是 connector 自身的版本。
const Version = "1.0.0"

// BackendVersion 是已验证的 LiteLLM Proxy 锁定版本。
const BackendVersion = "v1.72.2"

// CapabilityTiers 声明 LiteLLM Proxy 在锁定版本上提供的管理能力及其凭据级别：
// 仅开放 inference 级别（使用连接自身推理 Key 读取本 Key 预算与可见模型价格），不持有 master key。
var CapabilityTiers = map[string]modelgateway.ManagementTier{
	modelgateway.CapabilityQuotaRead:   modelgateway.TierInference,
	modelgateway.CapabilityPricingRead: modelgateway.TierInference,
}

// Backend 返回 LiteLLM Proxy 的后端描述。
func Backend() connector.Backend {
	return connector.Backend{
		PluginKey:        PluginKey,
		Version:          Version,
		BackendVersions:  []string{BackendVersion},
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

// New 创建 LiteLLM Proxy connector。
func New(opt connector.Options) *connector.Connector {
	return connector.New(Backend(), opt)
}
