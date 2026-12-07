package domain

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/egress/policy"
)

// 模型网关的插件与连接（M6 L 阶段 1，plan-model-gateway-plugins.md §5.1）。plugin_key 与 modelgateway 插件 manifest 一致。
const (
	// GatewayPluginOpenGent 标记内置 OpenGent 模型网关插件。
	GatewayPluginOpenGent = "opengent"
	// GatewayPluginCLIProxyAPI 标记 CLIProxyAPI 外部网关插件。
	GatewayPluginCLIProxyAPI = "cliproxyapi"
	// GatewayPluginNewAPI 标记 New API 外部网关插件。
	GatewayPluginNewAPI = "new-api"
	// GatewayPluginSub2API 标记 Sub2API 外部网关插件。
	GatewayPluginSub2API = "sub2api"
	// GatewayPluginLiteLLM 标记 LiteLLM Proxy 外部网关插件（D-127）。
	GatewayPluginLiteLLM = "litellm"

	// GatewayKindNative 是自有内核（Magpie fork）的供应商配置；GatewayKindExternal 是外部模型网关连接。
	GatewayKindNative = "native"
	// GatewayKindExternal 表示接入外部模型网关的连接。
	GatewayKindExternal = "external_connector"

	// GatewayStatusActive 表示模型网关连接已启用。
	GatewayStatusActive = "active"
	// GatewayStatusDisabled 表示模型网关连接已停用。
	GatewayStatusDisabled = "disabled"

	// GatewayConversionOpenGent executes protocol conversion in the OpenGent Gateway.
	GatewayConversionOpenGent = "opengent"
	// GatewayConversionBackend lets an external connector execute conversion when its manifest supports the client protocol.
	GatewayConversionBackend = "backend"
)

// 自有供应商的上游类型：openai_compatible 指经 OpenAI 兼容接口接入的 DeepSeek、通义等。
const (
	// UpstreamAnthropic 标记 Anthropic 上游类型。
	UpstreamAnthropic = "anthropic"
	// UpstreamOpenAI 标记 OpenAI 上游类型。
	UpstreamOpenAI = "openai"
	// UpstreamGemini 标记 Gemini 上游类型。
	UpstreamGemini = "gemini"
	// UpstreamOpenAICompatible 标记兼容 OpenAI 协议的上游类型。
	UpstreamOpenAICompatible = "openai_compatible"

	// GatewayAuthHeaderDefault 沿用 OpenGent 现有单头行为（Anthropic 发 x-api-key，其余发 Bearer）。
	GatewayAuthHeaderDefault = ""
	// GatewayAuthHeaderXAPIKey 显式使用 x-api-key 请求头。
	GatewayAuthHeaderXAPIKey = "x-api-key"
	// GatewayAuthHeaderBearer 显式使用 Authorization: Bearer 请求头。
	GatewayAuthHeaderBearer = "bearer"
	// GatewayAuthHeaderBoth 仅对非官方 Anthropic 兼容端点同时发送 x-api-key 与 Authorization: Bearer（D-124）。
	GatewayAuthHeaderBoth = "both"

	// GatewayPathStyleLegacy 表示旧式 upstream_base_url 拼接（joinUnder，自动避免重复 /v1）。
	GatewayPathStyleLegacy = "legacy"
	// GatewayPathStyleVersioned 表示 Magpie 规则拼接：chat/responses 基址自带版本段直接拼 /chat/completions 或 /responses，
	// anthropic 基址为根地址拼 /v1/messages（D-124）。
	GatewayPathStyleVersioned = "versioned"
)

// 账户的认证方式与状态。
const (
	// AccountAuthAPIKey 表示上游账号通过 API Key 认证。
	AccountAuthAPIKey = "api_key"
	// AccountAuthOAuthSubscription 表示上游账号通过 OAuth 订阅认证。
	AccountAuthOAuthSubscription = "oauth_subscription"
	// AccountAuthDeviceCode 表示上游账号通过设备码授权认证。
	AccountAuthDeviceCode = "device_code"
	// AccountAuthServiceToken 表示上游账号通过服务令牌认证。
	AccountAuthServiceToken = "service_token"

	// AccountStatusActive 表示上游账号已启用。
	AccountStatusActive = "active"
	// AccountStatusDisabled 表示上游账号已停用。
	AccountStatusDisabled = "disabled"
	// AccountStatusPendingAuthorization 表示上游账号仍需完成授权。
	AccountStatusPendingAuthorization = "pending_authorization"
	// AccountStatusError 表示上游账号认证或状态异常。
	AccountStatusError = "error"
)

// 模型网关的客户端协议，与 modelgateway/wire.Protocol 的取值一致（`/m/{protocol}/…`）。
const (
	// GatewayProtocolAnthropic 标记模型网关的 Anthropic Messages 协议入口。
	GatewayProtocolAnthropic = "anthropic"
	// GatewayProtocolChat 标记模型网关的 Chat Completions 协议入口。
	GatewayProtocolChat = "chat"
	// GatewayProtocolResponses 标记模型网关的 Responses 协议入口。
	GatewayProtocolResponses = "responses"
)

// 路由组策略、粘连、限流处理与状态（§5.2、D-124）。
const (
	// RouteStrategyOrder 表示按成员顺序选择上游的路由策略。
	RouteStrategyOrder = "order"
	// RouteStrategyWeighted 表示按成员权重选择上游的路由策略。
	RouteStrategyWeighted = "weighted"
	// RouteStrategyRotate 表示每轮请求轮换下一个候选的路由策略。
	RouteStrategyRotate = "rotate"
	// RouteStrategyLeastUsed 表示按近期衰减 Token 用量最少优先的路由策略。
	RouteStrategyLeastUsed = "least_used"
	// RouteStrategyFastest 表示按近期首内容耗时与输出速度最快的路由策略。
	RouteStrategyFastest = "fastest"
	// RouteStrategyCheapest 表示按目录单价最便宜优先的路由策略。
	RouteStrategyCheapest = "cheapest"
	// RouteStrategyFreeFirst 表示免费目录条目优先的路由策略。
	RouteStrategyFreeFirst = "free_first"
	// RouteStrategyFreeCheapest 表示先选免费目录条目，再按单价最便宜排序。
	RouteStrategyFreeCheapest = "free_cheapest"
	// RouteStrategySmallContextFirst 表示优先选择能容纳请求的最小上下文窗口成员。
	RouteStrategySmallContextFirst = "small_context_first"
	// RouteStrategyDrain 表示停留在当前候选直到额度耗尽再切换下一个。
	RouteStrategyDrain = "drain"
	// RouteStrategyManual 表示手动固定路由到指定成员（保留该成员下的多账户故障切换）。
	RouteStrategyManual = "manual"

	// RouteAffinityAuto 在缓存新鲜时保持上次回答的候选（D-124）。
	RouteAffinityAuto = "auto"
	// RouteAffinitySession 整会话保持上次回答的候选（OpenGent 原有默认行为）。
	RouteAffinitySession = "session"
	// RouteAffinityTurn 仅单轮工具调用内保持，新用户消息重新路由（D-124）。
	RouteAffinityTurn = "turn"
	// RouteAffinityOff 每次请求重新路由。
	RouteAffinityOff = "off"
	// RouteAffinityStrict 严格保持，不切换到其他候选（冷却或失败直接返回错误）。
	RouteAffinityStrict = "strict"

	// RouteSinkSink 限流后沉到顺序末尾（OpenGent 原有默认行为）。
	RouteSinkSink = "sink"
	// RouteSinkKeep 限流冷却结束后保持原位。
	RouteSinkKeep = "keep"

	// RouteGroupDraft 表示路由组尚未发布。
	RouteGroupDraft = "draft"
	// RouteGroupPublished 表示路由组已发布，可处理请求。
	RouteGroupPublished = "published"
	// RouteGroupDisabled 表示路由组已停用。
	RouteGroupDisabled = "disabled"

	// MaxRouteMembers 是一个路由组最多的成员数。
	MaxRouteMembers = 20
	// MaxRouteWeight 是成员权重的上限（weighted 策略使用）。
	MaxRouteWeight = 100
	// MaxFirstTokenTimeoutSec 是流式首内容超时的上限（秒）。
	MaxFirstTokenTimeoutSec = 600
	// MaxPatienceSec 是全员繁忙重试耐心的上限（秒，与 Magpie 240s 对齐）。
	MaxPatienceSec = 240
	// MaxAtomicCreateAccounts 是创建自有供应商时允许附带的最多初始账户数。
	MaxAtomicCreateAccounts = 20
	// MaxAtomicCreateModels 是创建自有供应商时允许附带的最多初始模型数。
	MaxAtomicCreateModels = 500
	// MaxDetectModels 是逐个检测已选模型接口最多接受的模型数。
	MaxDetectModels = 12
)

// 模型网关用途的密钥（§5.1）：保存为租户级 api_key 密钥，以 purpose 区分，不能被模型供应商、实例绑定、Skill / MCP / 插件选中。
//
//nolint:gosec // G101: 用途名称，不是凭据
const (
	// SecretPurposeGeneral 标记普通用途的平台密钥。
	SecretPurposeGeneral = "general"
	// SecretPurposeUpstreamCredential 标记直连上游账号的凭据。
	SecretPurposeUpstreamCredential = "upstream_credential"
	// SecretPurposeBackendInference 标记外部网关的推理凭据。
	SecretPurposeBackendInference = "backend_inference"
	// SecretPurposeBackendManagement 标记外部网关的管理凭据。
	SecretPurposeBackendManagement = "backend_management"
)

// 连接测试（`:test`，经 Gateway 内部端点执行）的失败分类：只有类别，不含上游正文、地址与凭据。前几项与插件错误分类
// （modelgateway.ErrorClass）同名。
//
//nolint:gosec // G101: 分类名称，不是凭据
const (
	// GatewayTestAuth 表示网关探测被上游认证拒绝。
	GatewayTestAuth = "auth"
	// GatewayTestRateLimited 表示网关探测受到上游限流。
	GatewayTestRateLimited = "rate_limited"
	// GatewayTestUpstreamHTTP 表示网关探测收到上游 HTTP 错误。
	GatewayTestUpstreamHTTP = "upstream_http"
	// GatewayTestUpstreamUnreachable 表示网关探测无法连接上游。
	GatewayTestUpstreamUnreachable = "upstream_unreachable"
	// GatewayTestTimeout 表示网关探测超时。
	GatewayTestTimeout = "timeout"
	// GatewayTestBadRequest 表示网关探测参数不合法。
	GatewayTestBadRequest = "bad_request"
	// GatewayTestUnsupported 表示目标不支持所需探测能力。
	GatewayTestUnsupported = "unsupported"
	// GatewayTestUnhealthy 表示目标健康检查未通过。
	GatewayTestUnhealthy = "unhealthy"
	// GatewayTestDisabled 表示目标已停用，不能探测。
	GatewayTestDisabled = "disabled"
	// GatewayTestNoCredential 表示探测所需凭据尚未配置。
	GatewayTestNoCredential = "no_credential"
	// GatewayTestNoAddress 表示探测所需地址尚未配置。
	GatewayTestNoAddress = "no_address"
	// GatewayTestPluginUnavailable 表示探测所需插件当前不可用。
	GatewayTestPluginUnavailable = "plugin_unavailable"
	// GatewayTestInternal 表示网关探测遇到内部错误。
	GatewayTestInternal = "internal"
)

// ErrInvalidModelGateway 包装模型网关字段的校验错误。
var ErrInvalidModelGateway = errors.New("invalid model gateway configuration")

// ErrRouteGroupNotPublishable 表示路由组的草稿或当前状态不能发布。
var ErrRouteGroupNotPublishable = errors.New("route group cannot be published")

// GatewayFieldError 是某个字段的校验错误。Cause 是可判定的底层原因（例如 egress.ErrForbiddenDestination），可以为 nil。
type GatewayFieldError struct {
	Field, Msg string
	Cause      error
}

// Error 返回字段与校验原因；可判定的错误链由 Unwrap 提供。
func (e *GatewayFieldError) Error() string { return e.Field + " " + e.Msg }

// Unwrap 使 errors.Is(err, ErrInvalidModelGateway) 与 errors.Is(err, Cause) 成立。
func (e *GatewayFieldError) Unwrap() []error {
	if e.Cause == nil {
		return []error{ErrInvalidModelGateway}
	}
	return []error{ErrInvalidModelGateway, e.Cause}
}

func gatewayErr(field, msg string) error { return &GatewayFieldError{Field: field, Msg: msg} }

// gatewayCause 是保留底层原因的字段错误。
func gatewayCause(field string, err error) error {
	return &GatewayFieldError{Field: field, Msg: err.Error(), Cause: err}
}

// SecretSelectable 判定密钥能否被通用接口（密钥列表、模型供应商、实例绑定、Skill / MCP / 插件）看到与引用：
// 模型网关用途的密钥只能经模型网关接口维护。
func SecretSelectable(purpose string) bool { return purpose == "" || purpose == SecretPurposeGeneral }

// GatewayPluginKind 返回插件对应的供应商种类；未知插件返回错误。
func GatewayPluginKind(pluginKey string) (string, error) {
	switch pluginKey {
	case GatewayPluginOpenGent:
		return GatewayKindNative, nil
	case GatewayPluginCLIProxyAPI, GatewayPluginNewAPI, GatewayPluginSub2API, GatewayPluginLiteLLM:
		return GatewayKindExternal, nil
	}
	return "", gatewayErr("plugin_key", "must be opengent, cliproxyapi, new-api, sub2api or litellm")
}

// GatewayProviderSpec 是供应商配置或外部连接的全部可校验字段。修改时由调用方先合并当前值与修改，再整体校验。
// HasInferenceKey / HasManagementKey 表示对应凭据已存在或本次提供。
type GatewayProviderSpec struct {
	PluginKey, Name, Conversion         string
	UpstreamProvider, UpstreamBaseURL   string
	BaseAPI                             string
	ChatBaseURL                         string
	ResponsesBaseURL                    string
	AnthropicBaseURL                    string
	ModelsURL                           string
	AuthHeader                          string
	BackendVersion, ExternalScopeRef    string
	InferenceBaseURL, ManagementBaseURL string
	HasInferenceKey, HasManagementKey   bool
}

// HasProtocolBaseURLs 报告是否配置了至少一个按协议独立的基址（D-124）。
func (s GatewayProviderSpec) HasProtocolBaseURLs() bool {
	return s.ChatBaseURL != "" || s.ResponsesBaseURL != "" || s.AnthropicBaseURL != ""
}

// PrimaryLegacyURL 从按协议独立基址中挑选一个兼容旧版 joinUnder 的主地址用于滚动升级回写（仅根路径或 /v1 结尾）。
func (s GatewayProviderSpec) PrimaryLegacyURL() string {
	order := []string{s.ChatBaseURL, s.ResponsesBaseURL, s.AnthropicBaseURL}
	switch s.BaseAPI {
	case GatewayProtocolResponses:
		order = []string{s.ResponsesBaseURL, s.ChatBaseURL, s.AnthropicBaseURL}
	case GatewayProtocolAnthropic:
		order = []string{s.AnthropicBaseURL, s.ChatBaseURL, s.ResponsesBaseURL}
	}
	for _, raw := range order {
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		p := strings.TrimSuffix(u.Path, "/")
		if p == "" || strings.HasSuffix(p, "/v1") {
			return raw
		}
	}
	return ""
}

// ResolvedProviderURL 是按协议解析后的上游基址及其路径拼接规则（D-124）。
type ResolvedProviderURL struct {
	Raw       string
	PathStyle string
}

// OfficialProviderURL 返回自有供应商未填写自定义地址时的官方基址（D-124 修复了 Gemini OpenAI 兼容基址）。
func OfficialProviderURL(upstreamProvider, protocol string) (ResolvedProviderURL, bool) {
	switch upstreamProvider {
	case UpstreamAnthropic:
		if protocol == GatewayProtocolAnthropic {
			return ResolvedProviderURL{Raw: "https://api.anthropic.com", PathStyle: GatewayPathStyleVersioned}, true
		}
		return ResolvedProviderURL{Raw: "https://api.anthropic.com", PathStyle: GatewayPathStyleLegacy}, true
	case UpstreamOpenAI:
		return ResolvedProviderURL{Raw: "https://api.openai.com/v1", PathStyle: GatewayPathStyleVersioned}, true
	case UpstreamGemini:
		if protocol == GatewayProtocolChat {
			return ResolvedProviderURL{Raw: "https://generativelanguage.googleapis.com/v1beta/openai", PathStyle: GatewayPathStyleVersioned}, true
		}
	}
	return ResolvedProviderURL{}, false
}

// ResolveNativeProviderURL 按优先级解析自有供应商在 protocol 上的上游地址：
//  1. 若配置了任意按协议独立基址（chat / responses / anthropic），则严格只使用对应协议自己的独立基址（versioned 规则），
//     不再回退到 legacy upstream_base_url 或官方地址，避免未配置协议误发往其他后端或官方域名；
//  2. 否则（纯旧版供应商），优先使用 upstream_base_url（legacy 规则），为空时再回退到显式 upstream_provider 的官方地址。
func ResolveNativeProviderURL(upstreamProvider, legacyBase, chatBase, responsesBase, anthropicBase, protocol string) (ResolvedProviderURL, bool) {
	if chatBase != "" || responsesBase != "" || anthropicBase != "" {
		switch protocol {
		case GatewayProtocolChat:
			if chatBase != "" {
				return ResolvedProviderURL{Raw: chatBase, PathStyle: GatewayPathStyleVersioned}, true
			}
		case GatewayProtocolResponses:
			if responsesBase != "" {
				return ResolvedProviderURL{Raw: responsesBase, PathStyle: GatewayPathStyleVersioned}, true
			}
		case GatewayProtocolAnthropic:
			if anthropicBase != "" {
				return ResolvedProviderURL{Raw: anthropicBase, PathStyle: GatewayPathStyleVersioned}, true
			}
		}
		return ResolvedProviderURL{}, false
	}
	if legacyBase != "" {
		return ResolvedProviderURL{Raw: legacyBase, PathStyle: GatewayPathStyleLegacy}, true
	}
	return OfficialProviderURL(upstreamProvider, protocol)
}

// canonicalWirePath 返回 u 的规范化转义路径（与 native.sendDirect / joinEndpoint 清除 RawPath 后在线路上
// 发送的路径完全一致），拒绝携带非规范转义（如 %2f 编码斜杠）或相对段（. / ..）的地址，同时放行普通空格 %20 等标准转义。
func canonicalWirePath(u *url.URL) (string, bool) {
	if u == nil || u.RawPath != "" {
		return "", false
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return "", false
		}
	}
	clean := *u
	clean.RawPath = ""
	return clean.EscapedPath(), true
}

// SameOriginAndPrefix 报告两个规范化后的 HTTP(S) URL 是否指向同一个源（scheme + 小写 host + 规范化端口）且去掉末尾常见
// 版本段（/v1、/v1beta）后的规范化线路路径前缀完全一致。用于允许对同一后端填充空的兄弟协议地址，同时防止跨主机或跨租户路径跳转。
func SameOriginAndPrefix(a, b string) bool {
	ua, err := url.Parse(strings.TrimSpace(a))
	if err != nil || ua.Host == "" {
		return false
	}
	pa, ok := canonicalWirePath(ua)
	if !ok {
		return false
	}
	ub, err := url.Parse(strings.TrimSpace(b))
	if err != nil || ub.Host == "" {
		return false
	}
	pb, ok := canonicalWirePath(ub)
	if !ok {
		return false
	}
	if !strings.EqualFold(ua.Scheme, ub.Scheme) {
		return false
	}
	if BackendHostKey(a) != BackendHostKey(b) {
		return false
	}
	stripVersion := func(p string) string {
		p = strings.TrimRight(p, "/")
		for _, suffix := range []string{"/v1beta", "/v1"} {
			if strings.HasSuffix(p, suffix) {
				p = strings.TrimRight(strings.TrimSuffix(p, suffix), "/")
				break
			}
		}
		return p
	}
	return stripVersion(pa) == stripVersion(pb)
}

// SavedProviderURLSet 描述已保存自有供应商的端点集合，用于校验复用已保存凭据的探测 / 更新是否试图改变目标后端。
type SavedProviderURLSet struct {
	UpstreamProvider string
	UpstreamBaseURL  string
	ChatBaseURL      string
	ResponsesBaseURL string
	AnthropicBaseURL string
	ModelsURL        string
}

// PrimaryConfiguredURL 返回已保存供应商中所有非空端点共享的唯一前缀基址（若有多个不同源或前缀则返回 false）。
func (s SavedProviderURLSet) PrimaryConfiguredURL() (string, bool) {
	var first string
	for _, raw := range []string{s.ChatBaseURL, s.ResponsesBaseURL, s.AnthropicBaseURL, s.UpstreamBaseURL} {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if first == "" {
			first = raw
			continue
		}
		if !SameOriginAndPrefix(first, raw) {
			return "", false
		}
	}
	if first == "" {
		// 纯官方地址供应商：检查官方地址是否唯一。
		for _, proto := range []string{GatewayProtocolChat, GatewayProtocolResponses, GatewayProtocolAnthropic} {
			if off, ok := OfficialProviderURL(s.UpstreamProvider, proto); ok {
				if first == "" {
					first = off.Raw
				} else if !SameOriginAndPrefix(first, off.Raw) {
					return "", false
				}
			}
		}
	}
	return first, first != ""
}

// DefaultCatalogProtocol 返回自有供应商在无显式 models_url 时模型发现与连通性探测选用的默认协议（与 service.probeProtocol 一致）。
func DefaultCatalogProtocol(baseAPI, upstreamProvider, chatBase, responsesBase, anthropicBase string) string {
	switch {
	case baseAPI == GatewayProtocolAnthropic:
		return GatewayProtocolAnthropic
	case baseAPI == GatewayProtocolResponses:
		return GatewayProtocolResponses
	case baseAPI == GatewayProtocolChat:
		return GatewayProtocolChat
	case strings.TrimSpace(chatBase) != "":
		return GatewayProtocolChat
	case strings.TrimSpace(responsesBase) != "":
		return GatewayProtocolResponses
	case strings.TrimSpace(anthropicBase) != "":
		return GatewayProtocolAnthropic
	case upstreamProvider == UpstreamAnthropic:
		return GatewayProtocolAnthropic
	default:
		return GatewayProtocolChat
	}
}

// EffectiveCatalogURL 按照 native.joinEndpoint / joinUnder 的精确规则，返回单个已解析基址在无显式 models_url 时
// 实际请求的模型目录端点 (scheme, hostKey, wirePath)。不剥离 /v1 或 /v1beta 版本段，确保不会把 /v1/models 放宽为 /v1beta/models。
func EffectiveCatalogURL(baseRaw, proto, pathStyle string) (scheme, hostKey, catalogPath string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(baseRaw))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", "", "", false
	}
	wirePath, pok := canonicalWirePath(u)
	if !pok {
		return "", "", "", false
	}
	hk := BackendHostKey(baseRaw)
	if hk == "" {
		return "", "", "", false
	}
	prefix := strings.TrimRight(wirePath, "/")
	if pathStyle == GatewayPathStyleVersioned && (proto == GatewayProtocolChat || proto == GatewayProtocolResponses) {
		if prefix != "" {
			catalogPath = prefix + "/models"
		} else {
			catalogPath = "/v1/models"
		}
	} else {
		if strings.HasSuffix(prefix, "/v1") {
			catalogPath = prefix + "/models"
		} else {
			catalogPath = prefix + "/v1/models"
		}
	}
	return strings.ToLower(u.Scheme), hk, catalogPath, true
}

// EffectiveProviderCatalogURL 返回供应商当前配置下实际使用的模型目录端点 (scheme, hostKey, wirePath)：
// 配置了显式 models_url 时按显式地址解析（拒绝查询串、片段、用户信息与非规范转义）；否则按 DefaultCatalogProtocol 选中的槽位推导。
func EffectiveProviderCatalogURL(s SavedProviderURLSet, baseAPI string) (scheme, hostKey, catalogPath string, ok bool) {
	if raw := strings.TrimSpace(s.ModelsURL); raw != "" {
		mu, err := url.Parse(raw)
		if err != nil || mu.Host == "" || (mu.Scheme != "http" && mu.Scheme != "https") ||
			mu.RawQuery != "" || mu.Fragment != "" || mu.User != nil {
			return "", "", "", false
		}
		mp, pok := canonicalWirePath(mu)
		if !pok {
			return "", "", "", false
		}
		hk := BackendHostKey(raw)
		mp = strings.TrimRight(mp, "/")
		if hk == "" || mp == "" {
			return "", "", "", false
		}
		return strings.ToLower(mu.Scheme), hk, mp, true
	}
	proto := DefaultCatalogProtocol(baseAPI, s.UpstreamProvider, s.ChatBaseURL, s.ResponsesBaseURL, s.AnthropicBaseURL)
	eff, ok := ResolveNativeProviderURL(s.UpstreamProvider, s.UpstreamBaseURL, s.ChatBaseURL, s.ResponsesBaseURL, s.AnthropicBaseURL, proto)
	if !ok || eff.Raw == "" {
		return "", "", "", false
	}
	return EffectiveCatalogURL(eff.Raw, proto, eff.PathStyle)
}

// MatchesEffectiveCatalogURL 校验显式 models_url 是否严格匹配本供应商某个已配置协议槽位经 native 请求构建器实际推导出的
// 模型目录端点（scheme、规范化主机端口、规范化线路路径完全一致，且不含额外查询串或片段）。
func (s SavedProviderURLSet) MatchesEffectiveCatalogURL(modelsURL string) bool {
	mu, err := url.Parse(strings.TrimSpace(modelsURL))
	if err != nil || mu.Host == "" || (mu.Scheme != "http" && mu.Scheme != "https") ||
		mu.RawQuery != "" || mu.Fragment != "" || mu.User != nil {
		return false
	}
	mPath, pok := canonicalWirePath(mu)
	if !pok {
		return false
	}
	mScheme := strings.ToLower(mu.Scheme)
	mHost := BackendHostKey(modelsURL)
	mPath = strings.TrimRight(mPath, "/")
	if mHost == "" || mPath == "" {
		return false
	}
	for _, proto := range []string{GatewayProtocolChat, GatewayProtocolResponses, GatewayProtocolAnthropic} {
		eff, ok := ResolveNativeProviderURL(s.UpstreamProvider, s.UpstreamBaseURL, s.ChatBaseURL, s.ResponsesBaseURL, s.AnthropicBaseURL, proto)
		if !ok || eff.Raw == "" {
			continue
		}
		scheme, hostKey, catPath, cok := EffectiveCatalogURL(eff.Raw, proto, eff.PathStyle)
		if cok && scheme == mScheme && hostKey == mHost && catPath == mPath {
			return true
		}
	}
	return false
}

// ValidateSavedProbeOverrides 校验在复用已保存供应商写不可读凭据（provider_id != "" 且 api_key == ""）时，请求中携带的覆盖
// URL 是否严格绑定到该供应商已保存的目标地址：
// - 已配置的协议槽位或 models_url 不允许改为任何不同的 URL；
// - 原本为空的兄弟协议槽位或 base_url 仅在已保存供应商具有唯一源与路径前缀且覆盖地址与之完全同源同前缀时放行。
// 违反时返回冲突字段名与错误，阻止在加载或发送已保存凭据前外发到第三方地址。
func ValidateSavedProbeOverrides(saved SavedProviderURLSet, baseURL, chatURL, responsesURL, anthropicURL, modelsURL string) (string, error) {
	primary, hasSinglePrimary := saved.PrimaryConfiguredURL()
	checkSlot := func(field, reqVal, savedVal string) (string, error) {
		reqVal = strings.TrimSpace(reqVal)
		savedVal = strings.TrimSpace(savedVal)
		if reqVal == "" {
			return "", nil
		}
		if savedVal != "" {
			if reqVal != savedVal {
				return field, gatewayErr(field, "changing a saved endpoint requires providing a transient api_key")
			}
			return "", nil
		}
		if hasSinglePrimary && SameOriginAndPrefix(reqVal, primary) {
			return "", nil
		}
		return field, gatewayErr(field, "endpoint does not match the saved provider destination; provide a transient api_key to probe another host")
	}
	if modelsURL = strings.TrimSpace(modelsURL); modelsURL != "" {
		savedModels := strings.TrimSpace(saved.ModelsURL)
		if savedModels != "" {
			if modelsURL != savedModels {
				return "models_url", gatewayErr("models_url", "changing models_url requires providing a transient api_key")
			}
		} else {
			// 未配置独立 models_url 时，仅允许精确匹配已保存槽位按 native 请求构建规则推导出的实际目录端点。
			if !hasSinglePrimary || !saved.MatchesEffectiveCatalogURL(modelsURL) {
				return "models_url", gatewayErr("models_url", "models_url does not match the saved provider destination; provide a transient api_key")
			}
		}
	}
	chatEff, _ := ResolveNativeProviderURL(saved.UpstreamProvider, saved.UpstreamBaseURL, saved.ChatBaseURL, saved.ResponsesBaseURL, saved.AnthropicBaseURL, GatewayProtocolChat)
	respEff, _ := ResolveNativeProviderURL(saved.UpstreamProvider, saved.UpstreamBaseURL, saved.ChatBaseURL, saved.ResponsesBaseURL, saved.AnthropicBaseURL, GatewayProtocolResponses)
	anthEff, _ := ResolveNativeProviderURL(saved.UpstreamProvider, saved.UpstreamBaseURL, saved.ChatBaseURL, saved.ResponsesBaseURL, saved.AnthropicBaseURL, GatewayProtocolAnthropic)
	for _, slot := range []struct {
		field, reqVal, savedVal string
	}{
		{"chat_base_url", chatURL, chatEff.Raw},
		{"responses_base_url", responsesURL, respEff.Raw},
		{"anthropic_base_url", anthropicURL, anthEff.Raw},
	} {
		if f, err := checkSlot(slot.field, slot.reqVal, slot.savedVal); err != nil {
			return f, err
		}
	}
	if baseURL = strings.TrimSpace(baseURL); baseURL != "" {
		matchesExisting := baseURL == saved.UpstreamBaseURL || baseURL == chatEff.Raw || baseURL == respEff.Raw || baseURL == anthEff.Raw
		if !matchesExisting && (!hasSinglePrimary || !SameOriginAndPrefix(baseURL, primary)) {
			return "base_url", gatewayErr("base_url", "base_url does not match the saved provider destination; provide a transient api_key")
		}
	}
	return "", nil
}

// Normalize 校验字段组合（§5.1"按类型校验必填和禁止字段"、D-124）并规范化：自有类型支持按协议独立基址与旧版
// upstream_provider + upstream_base_url；外部类型要求推理地址与推理凭据，管理地址与管理凭据同时提供或同时为空。
func (s GatewayProviderSpec) Normalize() (GatewayProviderSpec, string, error) {
	kind, err := GatewayPluginKind(s.PluginKey)
	if err != nil {
		return s, "", err
	}
	if s.Name, err = NormalizeName(s.Name); err != nil {
		return s, "", gatewayErr("name", "must be 1-100 characters")
	}
	if s.Conversion == "" {
		s.Conversion = GatewayConversionOpenGent
	}
	if s.Conversion != GatewayConversionOpenGent && s.Conversion != GatewayConversionBackend {
		return s, "", gatewayErr("conversion", "must be opengent or backend")
	}
	if s.UpstreamBaseURL, err = NormalizeGatewayURL(s.UpstreamBaseURL); err != nil {
		return s, "", gatewayCause("upstream_base_url", err)
	}
	if s.ChatBaseURL, err = NormalizeGatewayURL(s.ChatBaseURL); err != nil {
		return s, "", gatewayCause("chat_base_url", err)
	}
	if s.ResponsesBaseURL, err = NormalizeGatewayURL(s.ResponsesBaseURL); err != nil {
		return s, "", gatewayCause("responses_base_url", err)
	}
	if s.AnthropicBaseURL, err = NormalizeGatewayURL(s.AnthropicBaseURL); err != nil {
		return s, "", gatewayCause("anthropic_base_url", err)
	}
	if s.ModelsURL, err = NormalizeGatewayURL(s.ModelsURL); err != nil {
		return s, "", gatewayCause("models_url", err)
	}
	if s.InferenceBaseURL, err = NormalizeGatewayURL(s.InferenceBaseURL); err != nil {
		return s, "", gatewayCause("inference_base_url", err)
	}
	if s.ManagementBaseURL, err = NormalizeGatewayURL(s.ManagementBaseURL); err != nil {
		return s, "", gatewayCause("management_base_url", err)
	}
	if s.BackendVersion, err = normalizeRef(s.BackendVersion, 64); err != nil {
		return s, "", gatewayErr("backend_version", err.Error())
	}
	if s.ExternalScopeRef, err = normalizeRef(s.ExternalScopeRef, 256); err != nil {
		return s, "", gatewayErr("external_scope_ref", err.Error())
	}
	s.BaseAPI = strings.ToLower(strings.TrimSpace(s.BaseAPI))
	if s.BaseAPI != "" && !ValidGatewayProtocol(s.BaseAPI) {
		return s, "", gatewayErr("base_api", "must be chat, responses or anthropic")
	}
	s.AuthHeader = strings.ToLower(strings.TrimSpace(s.AuthHeader))
	switch s.AuthHeader {
	case GatewayAuthHeaderDefault, GatewayAuthHeaderXAPIKey, GatewayAuthHeaderBearer, GatewayAuthHeaderBoth:
	default:
		return s, "", gatewayErr("auth_header", "must be empty, x-api-key, bearer or both")
	}
	if kind == GatewayKindNative {
		if s.Conversion != GatewayConversionOpenGent {
			return s, "", gatewayErr("conversion", "must be opengent for the native provider")
		}
		if s.UpstreamProvider == "" && s.HasProtocolBaseURLs() {
			// 未显式指定 upstream_provider 的按协议多端点供应商统一归为 openai_compatible（无官方地址回退），
			// 避免第三方中转仅配置 anthropic_base_url 时误推断官方 api.anthropic.com。
			s.UpstreamProvider = UpstreamOpenAICompatible
		}
		switch s.UpstreamProvider {
		case UpstreamAnthropic, UpstreamOpenAI, UpstreamGemini, UpstreamOpenAICompatible:
		default:
			return s, "", gatewayErr("upstream_provider", "must be anthropic, openai, gemini or openai_compatible")
		}
		if s.UpstreamProvider == UpstreamOpenAICompatible && s.UpstreamBaseURL == "" && !s.HasProtocolBaseURLs() {
			return s, "", gatewayErr("upstream_base_url", "is required for openai_compatible upstreams")
		}
		// 滚动升级兼容：仅填了按协议基址且兼容旧 joinUnder（根路径或 /v1）时，同步回写 upstream_base_url。
		if s.UpstreamBaseURL == "" && s.HasProtocolBaseURLs() {
			s.UpstreamBaseURL = s.PrimaryLegacyURL()
		}
		for field, v := range map[string]string{
			"inference_base_url": s.InferenceBaseURL, "management_base_url": s.ManagementBaseURL,
			"backend_version": s.BackendVersion, "external_scope_ref": s.ExternalScopeRef,
		} {
			if v != "" {
				return s, "", gatewayErr(field, "is only for external connections")
			}
		}
		if s.HasInferenceKey {
			return s, "", gatewayErr("inference_api_key", "is only for external connections; add an account instead")
		}
		if s.HasManagementKey {
			return s, "", gatewayErr("management_api_key", "is only for external connections")
		}
		return s, kind, nil
	}
	for field, v := range map[string]string{
		"upstream_provider": s.UpstreamProvider, "upstream_base_url": s.UpstreamBaseURL,
		"base_api": s.BaseAPI, "chat_base_url": s.ChatBaseURL, "responses_base_url": s.ResponsesBaseURL,
		"anthropic_base_url": s.AnthropicBaseURL, "models_url": s.ModelsURL, "auth_header": s.AuthHeader,
	} {
		if v != "" {
			return s, "", gatewayErr(field, "is only for opengent providers")
		}
	}
	if s.InferenceBaseURL == "" {
		return s, "", gatewayErr("inference_base_url", "is required for external connections")
	}
	if !s.HasInferenceKey {
		return s, "", gatewayErr("inference_api_key", "is required for external connections")
	}
	if (s.ManagementBaseURL == "") != !s.HasManagementKey {
		return s, "", gatewayErr("management_base_url", "and management_api_key must be provided together")
	}
	return s, kind, nil
}

// NormalizeGatewayURL 校验模型网关的上游或后端地址：规则同 NormalizeBaseURL（含红线地址：云元数据、链路本地等，错误包装
// egress.ErrForbiddenDestination），另外按模型网关自己的策略拒绝回环与 localhost。空串表示未设置。
func NormalizeGatewayURL(raw string) (string, error) {
	out, err := NormalizeBaseURL(raw)
	if err != nil || out == "" {
		return out, err
	}
	u, err := url.Parse(out)
	if err != nil {
		return "", ErrInvalidBaseURL
	}
	if policy.IsLoopbackHost(u.Hostname()) {
		return "", errGatewayAddress
	}
	return out, nil
}

var errGatewayAddress = errors.New("must not point to loopback addresses")

// normalizeRef 校验外部引用、版本等不透明字符串：去掉首尾空白，不超过 max 个字符，不含控制字符。
func normalizeRef(v string, maxRunes int) (string, error) {
	v = strings.TrimSpace(v)
	if utf8.RuneCountInString(v) > maxRunes {
		return "", fmt.Errorf("must be at most %d characters", maxRunes)
	}
	if strings.IndexFunc(v, unicode.IsControl) >= 0 {
		return "", errors.New("must not contain control characters")
	}
	return v, nil
}

// NormalizeAccountLabel 校验账户名称：1–100 个字符，不含控制字符。
func NormalizeAccountLabel(label string) (string, error) {
	label = strings.TrimSpace(label)
	if n := utf8.RuneCountInString(label); n == 0 || n > MaxNameLength || strings.IndexFunc(label, unicode.IsControl) >= 0 {
		return "", gatewayErr("account_label", "must be 1-100 characters without control characters")
	}
	return label, nil
}

// ValidateNewAccount 校验新建账户：本阶段只支持自有供应商的 API Key 账户；OAuth / 设备码在阶段 1 第 4 步接入，
// 外部连接的账户只从外部平台同步投影（阶段 2），不能在 OpenGent 中创建。
func ValidateNewAccount(providerKind, authKind string) error {
	switch authKind {
	case AccountAuthAPIKey, AccountAuthOAuthSubscription, AccountAuthDeviceCode, AccountAuthServiceToken:
	default:
		return gatewayErr("auth_kind", "must be api_key, oauth_subscription, device_code or service_token")
	}
	if providerKind != GatewayKindNative {
		return gatewayErr("provider_id", "accounts of external connections are synchronized from the backend")
	}
	if authKind != AccountAuthAPIKey {
		return gatewayErr("auth_kind", "only api_key accounts are supported for now")
	}
	return nil
}

// ValidateAccountStatus 校验管理员可以设置的账户状态（其余状态由授权与刷新流程设置）。
func ValidateAccountStatus(status string) error {
	if status != AccountStatusActive && status != AccountStatusDisabled {
		return gatewayErr("status", "must be active or disabled")
	}
	return nil
}

// ValidateGatewayStatus 校验供应商配置或外部连接的状态。
func ValidateGatewayStatus(status string) error {
	if status != GatewayStatusActive && status != GatewayStatusDisabled {
		return gatewayErr("status", "must be active or disabled")
	}
	return nil
}

var (
	modelSlugPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$`)
	backendModelPattern = regexp.MustCompile(`^[^\s"\\]{1,256}$`)
)

// NormalizeModelSlug 校验对外模型名：字母或数字开头，1–128 个字母、数字或 . _ : / @ + -。
func NormalizeModelSlug(slug string) (string, error) {
	slug = strings.TrimSpace(slug)
	if !modelSlugPattern.MatchString(slug) {
		return "", gatewayErr("model_slug", "must be 1-128 letters, digits or . _ : / @ + - and start with a letter or digit")
	}
	return slug, nil
}

// NormalizeBackendModel 校验后端模型名：1–256 个字符，不含空白、引号与反斜杠。
func NormalizeBackendModel(model string) (string, error) {
	model = strings.TrimSpace(model)
	if !backendModelPattern.MatchString(model) || strings.IndexFunc(model, unicode.IsControl) >= 0 {
		return "", gatewayErr("backend_model", "must be 1-256 characters without whitespace, quotes or backslashes")
	}
	return model, nil
}

// ValidGatewayProtocol 判定协议取值。
func ValidGatewayProtocol(p string) bool {
	return p == GatewayProtocolAnthropic || p == GatewayProtocolChat || p == GatewayProtocolResponses
}

// NormalizeGatewayProtocols 校验协议列表：至少一个，去重排序。
func NormalizeGatewayProtocols(protocols []string) ([]string, error) {
	out := slices.Clone(protocols)
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) == 0 {
		return nil, gatewayErr("protocols", "must contain at least one protocol")
	}
	for _, p := range out {
		if !ValidGatewayProtocol(p) {
			return nil, gatewayErr("protocols", "must be anthropic, chat or responses")
		}
	}
	return out, nil
}

// CatalogEntrySpec 是模型目录条目的可校验字段。
type CatalogEntrySpec struct {
	BackendModel, BackendRouteRef, ModelSlug, DisplayName string
	Protocols                                             []string
	// ContextTokens 为 0 表示未知。
	ContextTokens int64
}

// MaxContextTokens 是上下文长度的上限。
const MaxContextTokens = 100_000_000

// Normalize 校验目录条目；backend_route_ref 是外部平台的分组 / 通道引用，自有供应商不使用。
func (s CatalogEntrySpec) Normalize(providerKind string) (CatalogEntrySpec, error) {
	var err error
	if s.BackendModel, err = NormalizeBackendModel(s.BackendModel); err != nil {
		return s, err
	}
	if s.BackendRouteRef, err = normalizeRef(s.BackendRouteRef, 256); err != nil {
		return s, gatewayErr("backend_route_ref", err.Error())
	}
	if providerKind == GatewayKindNative && s.BackendRouteRef != "" {
		return s, gatewayErr("backend_route_ref", "is only for external connections")
	}
	if s.ModelSlug, err = NormalizeModelSlug(s.ModelSlug); err != nil {
		return s, err
	}
	if s.DisplayName, err = normalizeRef(s.DisplayName, 128); err != nil {
		return s, gatewayErr("display_name", err.Error())
	}
	if s.Protocols, err = NormalizeGatewayProtocols(s.Protocols); err != nil {
		return s, err
	}
	if s.ContextTokens < 0 || s.ContextTokens > MaxContextTokens {
		return s, gatewayErr("context_tokens", fmt.Sprintf("must be between 1 and %d", MaxContextTokens))
	}
	return s, nil
}

// RouteMember 是路由组的一个成员（草稿或发布快照）。快照中 PluginKey 记录发布时的插件，便于解释历史路由。
// Enabled 为 nil 在旧快照中视为 true；草稿与新快照总是显式设置。
type RouteMember struct {
	ID              string `json:"id,omitempty"`
	ProviderID      string `json:"provider_id"`
	PluginKey       string `json:"plugin_key,omitempty"`
	BackendModel    string `json:"backend_model"`
	BackendRouteRef string `json:"backend_route_ref"`
	Protocol        string `json:"protocol"`
	Priority        int32  `json:"priority"`
	Weight          int32  `json:"weight"`
	Enabled         *bool  `json:"enabled,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

// IsEnabled 报告成员是否启用（兼容未携带 enabled 字段的旧快照，默认为 true）。
func (m RouteMember) IsEnabled() bool {
	return m.Enabled == nil || *m.Enabled
}

// RouteStrategySnapshot 是发布版本中的策略快照（D-124）。
// CompiledStrategy 在 manual 模式下为 order（快照已编译为单成员），DisplayStrategy 保留原始策略供版本历史展示。
type RouteStrategySnapshot struct {
	Strategy             string                `json:"strategy"`
	DisplayStrategy      string                `json:"display_strategy,omitempty"`
	AffinityMode         string                `json:"affinity_mode,omitempty"`
	SinkMode             string                `json:"sink_mode,omitempty"`
	FirstTokenTimeoutSec int32                 `json:"first_token_timeout_sec,omitempty"`
	PatienceSec          int32                 `json:"patience_sec,omitempty"`
	ManualMemberRef      string                `json:"manual_member_ref,omitempty"`
	ContentRouting       *ContentRoutingPolicy `json:"content_routing,omitempty"`
}

// EffectiveStrategy 返回展示给管理员的策略（兼容 manual 编译为 order 的快照）。
func (s RouteStrategySnapshot) EffectiveStrategy() string {
	if s.DisplayStrategy != "" {
		return s.DisplayStrategy
	}
	if s.Strategy == "" {
		return RouteStrategyOrder
	}
	return s.Strategy
}

// EffectiveAffinity 返回生效的会话粘连模式（旧快照为空时回退为 session）。
func (s RouteStrategySnapshot) EffectiveAffinity() string {
	if s.AffinityMode == "" {
		return RouteAffinitySession
	}
	return s.AffinityMode
}

// EffectiveSink 返回生效的限流顺序模式（旧快照为空时回退为 sink）。
func (s RouteStrategySnapshot) EffectiveSink() string {
	if s.SinkMode == "" {
		return RouteSinkSink
	}
	return s.SinkMode
}

var validMemberEfforts = []string{"", "low", "medium", "high", "xhigh", "max"}

// NormalizeRouteMembers 校验有序成员列表：最多 MaxRouteMembers 个，priority 按列表顺序从 0 编号，权重缺省为 1，
// 同一 (连接, 后端模型, 后端路由, 协议) 不能重复。草稿可以为空，发布时至少一个启用成员。
func NormalizeRouteMembers(members []RouteMember) ([]RouteMember, error) {
	if len(members) > MaxRouteMembers {
		return nil, gatewayErr("members", fmt.Sprintf("must have at most %d members", MaxRouteMembers))
	}
	out := make([]RouteMember, 0, len(members))
	seen := map[[4]string]bool{}
	seenID := map[string]bool{}
	for i, m := range members {
		field := fmt.Sprintf("members[%d]", i)
		id, err := normalizeRef(m.ID, 64)
		if err != nil {
			return nil, gatewayErr(field+".id", err.Error())
		}
		if id != "" {
			if seenID[id] {
				return nil, gatewayErr(field+".id", "duplicates an earlier member id")
			}
			seenID[id] = true
		}
		if strings.TrimSpace(m.ProviderID) == "" {
			return nil, gatewayErr(field+".provider_id", "is required")
		}
		model, err := NormalizeBackendModel(m.BackendModel)
		if err != nil {
			return nil, gatewayErr(field+".backend_model", "must be 1-256 characters without whitespace, quotes or backslashes")
		}
		ref, err := normalizeRef(m.BackendRouteRef, 256)
		if err != nil {
			return nil, gatewayErr(field+".backend_route_ref", err.Error())
		}
		if !ValidGatewayProtocol(m.Protocol) {
			return nil, gatewayErr(field+".protocol", "must be anthropic, chat or responses")
		}
		weight := m.Weight
		if weight == 0 {
			weight = 1
		}
		if weight < 1 || weight > MaxRouteWeight {
			return nil, gatewayErr(field+".weight", fmt.Sprintf("must be between 1 and %d", MaxRouteWeight))
		}
		effort := strings.ToLower(strings.TrimSpace(m.ReasoningEffort))
		if !slices.Contains(validMemberEfforts, effort) {
			return nil, gatewayErr(field+".reasoning_effort", "must be empty, low, medium, high, xhigh or max")
		}
		key := [4]string{m.ProviderID, model, ref, m.Protocol}
		if seen[key] {
			return nil, gatewayErr(field, "duplicates an earlier member")
		}
		seen[key] = true
		enabled := m.IsEnabled()
		out = append(out, RouteMember{
			ID: id, ProviderID: m.ProviderID, BackendModel: model, BackendRouteRef: ref, Protocol: m.Protocol,
			Priority: int32(i), Weight: weight, Enabled: &enabled, ReasoningEffort: effort, //nolint:gosec // i < MaxRouteMembers
		})
	}
	return out, nil
}

// ValidateRouteStrategy 校验路由模式（D-124）。
func ValidateRouteStrategy(s string) error {
	switch s {
	case RouteStrategyOrder, RouteStrategyWeighted, RouteStrategyRotate,
		RouteStrategyLeastUsed, RouteStrategyFastest, RouteStrategyCheapest,
		RouteStrategyFreeFirst, RouteStrategyFreeCheapest, RouteStrategySmallContextFirst,
		RouteStrategyDrain, RouteStrategyManual:
		return nil
	}
	return gatewayErr("strategy", "must be a supported routing strategy")
}

// ValidateRouteAffinity 校验会话粘连模式（D-124）。
func ValidateRouteAffinity(s string) error {
	switch s {
	case RouteAffinityAuto, RouteAffinitySession, RouteAffinityTurn, RouteAffinityOff, RouteAffinityStrict:
		return nil
	}
	return gatewayErr("affinity_mode", "must be auto, session, turn, off or strict")
}

// ValidateRouteSink 校验限流后顺序处理模式（D-124）。
func ValidateRouteSink(s string) error {
	switch s {
	case RouteSinkSink, RouteSinkKeep:
		return nil
	}
	return gatewayErr("sink_mode", "must be sink or keep")
}

// ValidateFirstTokenTimeout 校验流式首内容超时（秒）。
func ValidateFirstTokenTimeout(sec int32) error {
	if sec < 0 || sec > MaxFirstTokenTimeoutSec {
		return gatewayErr("first_token_timeout_sec", fmt.Sprintf("must be between 0 and %d", MaxFirstTokenTimeoutSec))
	}
	return nil
}

// ValidatePatience 校验全员繁忙重试耐心（秒）。
func ValidatePatience(sec int32) error {
	if sec < 0 || sec > MaxPatienceSec {
		return gatewayErr("patience_sec", fmt.Sprintf("must be between 0 and %d", MaxPatienceSec))
	}
	return nil
}

// SinkableStrategy 报告该路由模式下限流沉底是否有意义（rotate / weighted / manual 下忽略，与 Magpie sinkable 对齐）。
func SinkableStrategy(strategy string) bool {
	return strategy != RouteStrategyRotate && strategy != RouteStrategyWeighted && strategy != RouteStrategyManual
}

// 账户调度限制的上限（与配置 model_gateway.account_max_concurrency / account_max_rpm 的取值范围一致）。
const (
	// MaxAccountConcurrency 是单个上游账号允许配置的并发请求上限。
	MaxAccountConcurrency = 1000
	// MaxAccountRPM 是单个上游账号允许配置的每分钟请求上限。
	MaxAccountRPM = 10000
)

// AccountLimits 是账户的调度限制：nil 表示使用配置的默认值，0 表示不限。
type AccountLimits struct {
	MaxConcurrency, MaxRPM *int32
}

// Validate 校验账户的调度限制：同时请求数 0–1000、每分钟请求数 0–10000。
func (l AccountLimits) Validate() error {
	if v := l.MaxConcurrency; v != nil && (*v < 0 || *v > MaxAccountConcurrency) {
		return gatewayErr("limits.max_concurrency", fmt.Sprintf("must be between 0 and %d", MaxAccountConcurrency))
	}
	if v := l.MaxRPM; v != nil && (*v < 0 || *v > MaxAccountRPM) {
		return gatewayErr("limits.max_rpm", fmt.Sprintf("must be between 0 and %d", MaxAccountRPM))
	}
	return nil
}

// Effective 返回生效的限制：未设置的字段取 defaults。
func (l AccountLimits) Effective(defConcurrency, defRPM int) (concurrency, rpm int) {
	concurrency, rpm = defConcurrency, defRPM
	if l.MaxConcurrency != nil {
		concurrency = int(*l.MaxConcurrency)
	}
	if l.MaxRPM != nil {
		rpm = int(*l.MaxRPM)
	}
	return concurrency, rpm
}

// RouteGroupStatusChange 计算管理员修改路由组状态后的状态：可以停用任意路由组；启用时有发布版本的回到 published，
// 从未发布的回到 draft。published 与 draft 都表示"启用"，由是否有发布版本决定。
func RouteGroupStatusChange(want string, hasRevision bool) (string, error) {
	switch want {
	case RouteGroupDisabled:
		return RouteGroupDisabled, nil
	case RouteGroupPublished, RouteGroupDraft:
		if hasRevision {
			return RouteGroupPublished, nil
		}
		return RouteGroupDraft, nil
	}
	return "", gatewayErr("status", "must be draft, published or disabled")
}

// CanDeleteRouteGroup 判定路由组能否删除：已发布的路由组要先停用，避免直接删除仍在使用的发布版本（§5.2 旧版本保留规则）。
func CanDeleteRouteGroup(status string) error {
	if status == RouteGroupPublished {
		return fmt.Errorf("%w: disable the route group before deleting it", ErrRouteGroupInUse)
	}
	return nil
}

// ErrRouteGroupInUse 表示路由组仍处于发布状态。
var ErrRouteGroupInUse = errors.New("route group is published")

// PublishCandidate 是发布校验所需的一个成员及其引用对象的当前状态。
type PublishCandidate struct {
	Member RouteMember
	// ProviderFound 为假表示连接已删除。
	ProviderFound     bool
	ProviderStatus    string
	ProviderAllowed   []string
	ProviderHasURL    *bool // nil 时跳过 URL 校验（兼容旧测试构造）
	EntryFound        bool
	EntryEnabled      bool
	EntryProtocols    []string
	ProviderPluginKey string
}

// PublishProblem 描述某个成员不能发布的原因。
type PublishProblem struct {
	Index  int
	Reason string
}

// Error 标明阻止发布的成员下标与原因。
func (p PublishProblem) Error() string {
	return fmt.Sprintf("%v: members[%d] %s", ErrRouteGroupNotPublishable, p.Index, p.Reason)
}

// Unwrap 使 errors.Is(err, ErrRouteGroupNotPublishable) 成立。
func (p PublishProblem) Unwrap() error { return ErrRouteGroupNotPublishable }

// ValidatePublish 校验草稿能否发布（§5.2、D-124）：路由组未停用、策略可用、至少一个启用成员；
// 每个启用成员的连接存在且启用、项目范围覆盖路由组、存在可用协议地址、模型目录条目启用且支持该协议；
// weighted 策略的启用成员权重在 1–MaxRouteWeight 之内；停用成员跳过校验。
func ValidatePublish(status, strategy string, groupAllowed []string, cands []PublishCandidate) error {
	return ValidatePublishWithManual(status, strategy, "", groupAllowed, cands)
}

// ValidatePublishWithManual 在 ValidatePublish 基础上额外校验 manual 策略下的 manual_member_ref 指向已启用成员；
// manual 模式下仅校验最终编译进快照的那个目标成员。
func ValidatePublishWithManual(status, strategy, manualMemberRef string, groupAllowed []string, cands []PublishCandidate) error {
	if status == RouteGroupDisabled {
		return fmt.Errorf("%w: the route group is disabled", ErrRouteGroupNotPublishable)
	}
	if ValidateRouteStrategy(strategy) != nil {
		return fmt.Errorf("%w: strategy %q is not available", ErrRouteGroupNotPublishable, strategy)
	}
	checkCandidate := func(i int, c PublishCandidate) error {
		switch {
		case strategy == RouteStrategyWeighted && (c.Member.Weight < 1 || c.Member.Weight > MaxRouteWeight):
			return PublishProblem{i, fmt.Sprintf("has weight %d; weighted routing needs 1-%d", c.Member.Weight, MaxRouteWeight)}
		case !c.ProviderFound:
			return PublishProblem{i, "references a provider that no longer exists"}
		case c.ProviderStatus != GatewayStatusActive:
			return PublishProblem{i, "references a disabled provider"}
		case !ProjectScopeCovers(c.ProviderAllowed, groupAllowed):
			return PublishProblem{i, "references a provider that is not available to all projects of the route group"}
		case c.ProviderHasURL != nil && !*c.ProviderHasURL:
			return PublishProblem{i, fmt.Sprintf("has no upstream URL configured for protocol %s", c.Member.Protocol)}
		case !c.EntryFound:
			return PublishProblem{i, "references a model that is not in the provider's catalog"}
		case !c.EntryEnabled:
			return PublishProblem{i, "references a disabled catalog entry"}
		case !slices.Contains(c.EntryProtocols, c.Member.Protocol):
			return PublishProblem{i, "uses a protocol the catalog entry does not support"}
		}
		return nil
	}
	if strategy == RouteStrategyManual {
		targetIdx := -1
		for i, c := range cands {
			if !c.Member.IsEnabled() {
				continue
			}
			if manualMemberRef == "" {
				targetIdx = i
				break
			}
			if c.Member.ID == manualMemberRef {
				targetIdx = i
				break
			}
		}
		if targetIdx < 0 {
			if manualMemberRef != "" {
				return fmt.Errorf("%w: manual_member_ref must reference an enabled member", ErrRouteGroupNotPublishable)
			}
			return fmt.Errorf("%w: at least one enabled member is required", ErrRouteGroupNotPublishable)
		}
		return checkCandidate(targetIdx, cands[targetIdx])
	}
	enabledCount := 0
	for i, c := range cands {
		if !c.Member.IsEnabled() {
			continue
		}
		enabledCount++
		if err := checkCandidate(i, c); err != nil {
			return err
		}
	}
	if enabledCount == 0 {
		return fmt.Errorf("%w: at least one enabled member is required", ErrRouteGroupNotPublishable)
	}
	return nil
}

// CompilePublishSnapshot 将草稿策略与成员编译为不可变发布快照（D-124）：
//   - 仅保留已启用成员（priority 重排为 0..N-1）；
//   - manual 模式下仅保留选中的那 1 个启用成员（未指定 ref 时默认首个启用成员），运行时策略编译为 order（保留该成员多账户故障切换，兼容旧版 Gateway），
//     DisplayStrategy 保留 manual，暂停规则与决策模型；
//   - 内容路由规则按 target_member_ref（或旧版草稿下标）重映射到快照下标，指向停用成员的规则在快照中省略。
func CompilePublishSnapshot(
	strategy, affinity, sink string,
	firstTokenSec, patienceSec int32,
	manualMemberRef string,
	draftMembers []RouteMember,
	pluginByProvider map[string]string,
	cr *ContentRoutingPolicy,
) (RouteStrategySnapshot, []RouteMember) {
	if affinity == "" {
		affinity = RouteAffinitySession
	}
	if sink == "" {
		sink = RouteSinkSink
	}
	if !SinkableStrategy(strategy) {
		sink = RouteSinkKeep
	}
	// 构建草稿启用成员列表与 ID/下标 -> 快照下标映射。
	enabledMembers := make([]RouteMember, 0, len(draftMembers))
	draftIdxToSnap := make(map[int]int, len(draftMembers))
	memberIDToSnap := make(map[string]int, len(draftMembers))
	for i, m := range draftMembers {
		if !m.IsEnabled() {
			continue
		}
		snapIdx := len(enabledMembers)
		draftIdxToSnap[i] = snapIdx
		if m.ID != "" {
			memberIDToSnap[m.ID] = snapIdx
		}
		t := true
		cp := m
		cp.PluginKey = pluginByProvider[m.ProviderID]
		cp.Priority = int32(snapIdx) //nolint:gosec // snapIdx < MaxRouteMembers
		cp.Enabled = &t
		enabledMembers = append(enabledMembers, cp)
	}

	snapStrategy := RouteStrategySnapshot{
		Strategy:             strategy,
		AffinityMode:         affinity,
		SinkMode:             sink,
		FirstTokenTimeoutSec: firstTokenSec,
		PatienceSec:          patienceSec,
		ManualMemberRef:      manualMemberRef,
	}

	if strategy == RouteStrategyManual && len(enabledMembers) > 0 {
		chosenIdx := 0
		if manualMemberRef != "" {
			if idx, ok := memberIDToSnap[manualMemberRef]; ok {
				chosenIdx = idx
			}
		}
		chosen := enabledMembers[chosenIdx]
		chosen.Priority = 0
		snapStrategy.Strategy = RouteStrategyOrder
		snapStrategy.DisplayStrategy = RouteStrategyManual
		snapStrategy.ManualMemberRef = chosen.ID
		snapStrategy.ContentRouting = nil
		return snapStrategy, []RouteMember{chosen}
	}

	if cr.Active() {
		compiled := &ContentRoutingPolicy{DecisionModel: cr.DecisionModel}
		for _, r := range cr.Rules {
			var snapIdx int
			var ok bool
			if r.TargetMemberRef != "" {
				snapIdx, ok = memberIDToSnap[r.TargetMemberRef]
			} else {
				snapIdx, ok = draftIdxToSnap[r.TargetMemberIndex]
			}
			if !ok {
				continue
			}
			rc := r
			rc.TargetMemberIndex = snapIdx
			compiled.Rules = append(compiled.Rules, rc)
		}
		if compiled.Active() {
			snapStrategy.ContentRouting = compiled
		}
	}
	return snapStrategy, enabledMembers
}

// ProjectScopeCovers 判定外层项目范围（例如连接）覆盖内层范围（例如路由组）：空列表表示全部项目。
func ProjectScopeCovers(outer, inner []string) bool {
	if len(outer) == 0 {
		return true
	}
	if len(inner) == 0 {
		return false
	}
	for _, p := range inner {
		if !slices.Contains(outer, p) {
			return false
		}
	}
	return true
}
