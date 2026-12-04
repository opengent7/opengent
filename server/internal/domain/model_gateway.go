package domain

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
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

// 路由组策略与状态（§5.2）：order 按 priority 依次尝试（受限 failover）；weighted 按成员权重平滑加权轮转，失败时按
// priority 切换到其他候选。
const (
	// RouteStrategyOrder 表示按成员顺序选择上游的路由策略。
	RouteStrategyOrder = "order"
	// RouteStrategyWeighted 表示按成员权重选择上游的路由策略。
	RouteStrategyWeighted = "weighted"

	// RouteGroupDraft 表示路由组尚未发布。
	RouteGroupDraft = "draft"
	// RouteGroupPublished 表示路由组已发布，可处理请求。
	RouteGroupPublished = "published"
	// RouteGroupDisabled 表示路由组已停用。
	RouteGroupDisabled = "disabled"

	// MaxRouteMembers 是一个路由组最多的成员数。
	MaxRouteMembers = 20
	// MaxRouteWeight 是成员权重的上限（weighted 策略使用；order 策略下不使用）。
	MaxRouteWeight = 100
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
	case GatewayPluginCLIProxyAPI, GatewayPluginNewAPI, GatewayPluginSub2API:
		return GatewayKindExternal, nil
	}
	return "", gatewayErr("plugin_key", "must be opengent, cliproxyapi, new-api or sub2api")
}

// GatewayProviderSpec 是供应商配置或外部连接的全部可校验字段。修改时由调用方先合并当前值与修改，再整体校验。
// HasInferenceKey / HasManagementKey 表示对应凭据已存在或本次提供。
type GatewayProviderSpec struct {
	PluginKey, Name, Conversion         string
	UpstreamProvider, UpstreamBaseURL   string
	BackendVersion, ExternalScopeRef    string
	InferenceBaseURL, ManagementBaseURL string
	HasInferenceKey, HasManagementKey   bool
}

// Normalize 校验字段组合（§5.1"按类型校验必填和禁止字段"）并规范化：自有类型要求上游类型、只允许可选上游地址，
// 凭据在账户中；外部类型要求推理地址与推理凭据，管理地址与管理凭据同时提供或同时为空。返回供应商种类。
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
	if kind == GatewayKindNative {
		if s.Conversion != GatewayConversionOpenGent {
			return s, "", gatewayErr("conversion", "must be opengent for the native provider")
		}
		switch s.UpstreamProvider {
		case UpstreamAnthropic, UpstreamOpenAI, UpstreamGemini, UpstreamOpenAICompatible:
		default:
			return s, "", gatewayErr("upstream_provider", "must be anthropic, openai, gemini or openai_compatible")
		}
		if s.UpstreamProvider == UpstreamOpenAICompatible && s.UpstreamBaseURL == "" {
			return s, "", gatewayErr("upstream_base_url", "is required for openai_compatible upstreams")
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
	if s.UpstreamProvider != "" {
		return s, "", gatewayErr("upstream_provider", "is only for opengent providers")
	}
	if s.UpstreamBaseURL != "" {
		return s, "", gatewayErr("upstream_base_url", "is only for opengent providers")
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
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return "", errGatewayAddress
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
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
type RouteMember struct {
	ProviderID      string `json:"provider_id"`
	PluginKey       string `json:"plugin_key,omitempty"`
	BackendModel    string `json:"backend_model"`
	BackendRouteRef string `json:"backend_route_ref"`
	Protocol        string `json:"protocol"`
	Priority        int32  `json:"priority"`
	Weight          int32  `json:"weight"`
}

// RouteStrategySnapshot 是发布版本中的策略快照。
type RouteStrategySnapshot struct {
	Strategy       string                `json:"strategy"`
	ContentRouting *ContentRoutingPolicy `json:"content_routing,omitempty"`
}

// NormalizeRouteMembers 校验有序成员列表：最多 MaxRouteMembers 个，priority 按列表顺序从 0 编号，权重缺省为 1，
// 同一 (连接, 后端模型, 后端路由, 协议) 不能重复。草稿可以为空，发布时至少一个。
func NormalizeRouteMembers(members []RouteMember) ([]RouteMember, error) {
	if len(members) > MaxRouteMembers {
		return nil, gatewayErr("members", fmt.Sprintf("must have at most %d members", MaxRouteMembers))
	}
	out := make([]RouteMember, 0, len(members))
	seen := map[[4]string]bool{}
	for i, m := range members {
		field := fmt.Sprintf("members[%d]", i)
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
		key := [4]string{m.ProviderID, model, ref, m.Protocol}
		if seen[key] {
			return nil, gatewayErr(field, "duplicates an earlier member")
		}
		seen[key] = true
		out = append(out, RouteMember{
			ProviderID: m.ProviderID, BackendModel: model, BackendRouteRef: ref, Protocol: m.Protocol,
			Priority: int32(i), Weight: weight, //nolint:gosec // i < MaxRouteMembers
		})
	}
	return out, nil
}

// ValidateRouteStrategy 校验策略；P1 再增加 smart、rotate、usage、pace。
func ValidateRouteStrategy(s string) error {
	if s != RouteStrategyOrder && s != RouteStrategyWeighted {
		return gatewayErr("strategy", "must be order or weighted")
	}
	return nil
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

// ValidatePublish 校验草稿能否发布（§5.2"只引用同租户、启用且项目可见的连接"）：路由组未停用、策略可用、至少一个成员；
// 每个成员的连接存在且启用，项目范围覆盖路由组的项目范围；模型目录中有启用的对应条目且支持该协议；weighted 策略的成员
// 权重在 1–MaxRouteWeight 之内（快照中的权重直接决定分配比例）。
func ValidatePublish(status, strategy string, groupAllowed []string, cands []PublishCandidate) error {
	if status == RouteGroupDisabled {
		return fmt.Errorf("%w: the route group is disabled", ErrRouteGroupNotPublishable)
	}
	if ValidateRouteStrategy(strategy) != nil {
		return fmt.Errorf("%w: strategy %q is not available", ErrRouteGroupNotPublishable, strategy)
	}
	if len(cands) == 0 {
		return fmt.Errorf("%w: at least one member is required", ErrRouteGroupNotPublishable)
	}
	for i, c := range cands {
		switch {
		case strategy == RouteStrategyWeighted && (c.Member.Weight < 1 || c.Member.Weight > MaxRouteWeight):
			return PublishProblem{i, fmt.Sprintf("has weight %d; weighted routing needs 1-%d", c.Member.Weight, MaxRouteWeight)}
		case !c.ProviderFound:
			return PublishProblem{i, "references a provider that no longer exists"}
		case c.ProviderStatus != GatewayStatusActive:
			return PublishProblem{i, "references a disabled provider"}
		case !ProjectScopeCovers(c.ProviderAllowed, groupAllowed):
			return PublishProblem{i, "references a provider that is not available to all projects of the route group"}
		case !c.EntryFound:
			return PublishProblem{i, "references a model that is not in the provider's catalog"}
		case !c.EntryEnabled:
			return PublishProblem{i, "references a disabled catalog entry"}
		case !slices.Contains(c.EntryProtocols, c.Member.Protocol):
			return PublishProblem{i, "uses a protocol the catalog entry does not support"}
		}
	}
	return nil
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
