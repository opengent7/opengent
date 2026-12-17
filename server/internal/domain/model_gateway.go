package domain

import (
	"bytes"
	"encoding/json"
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

const (
	GatewayPluginOpenGent    = "opengent"
	GatewayPluginCLIProxyAPI = "cliproxyapi"
	GatewayPluginNewAPI      = "new-api"
	GatewayPluginSub2API     = "sub2api"
	GatewayPluginLiteLLM     = "litellm"
	// GatewayPluginReplay is reserved strictly for platform RuntimeVerification Gate B (D-144).
	// Tenants can never select or create routes targeting this plugin.
	GatewayPluginReplay = "replay"

	GatewayKindNative   = "native"
	GatewayKindExternal = "external_connector"

	GatewayStatusActive   = "active"
	GatewayStatusDisabled = "disabled"

	GatewayConversionOpenGent = "opengent"
	GatewayConversionBackend  = "backend"

	// MaxModelGatewayAccountsPerProvider 限制单个自有供应商的账户总数，与 D-150 跨目标原子换钥
	// （UpdateModelGatewayProviderRequest.account_keys maxItems）保持同一上限。
	MaxModelGatewayAccountsPerProvider = 200
)

const (
	UpstreamAnthropic        = "anthropic"
	UpstreamOpenAI           = "openai"
	UpstreamGemini           = "gemini"
	UpstreamOpenAICompatible = "openai_compatible"
	UpstreamBedrock          = "bedrock"
	UpstreamVertex           = "vertex"
	UpstreamAzure            = "azure"
	UpstreamMagpiePlugin     = "magpie_plugin"
	UpstreamChatGPT          = "chatgpt"
	UpstreamCopilot          = "copilot"

	AWSAuthModeSigV4  = "sigv4"
	AWSAuthModeBearer = "bearer"

	AWSAPIModeInvokeModel = "invoke_model"
	AWSAPIModeConverse    = "converse"
	AWSAPIModeMantle      = "mantle"

	GCPPublisherAnthropic = "anthropic"
	GCPPublisherGoogle    = "google"
	GCPPublisherOpenAI    = "openai"

	GCPAuthModeServiceAccount = "service_account"
	GCPAuthModeAPIKey         = "api_key"

	DefaultAzureAPIVersion = "2025-04-01-preview"

	GatewayAuthHeaderDefault     = ""
	GatewayAuthHeaderXAPIKey     = "x-api-key"
	GatewayAuthHeaderXGoogAPIKey = "x-goog-api-key" //nolint:gosec // G101: HTTP header name, not a credential
	GatewayAuthHeaderBearer      = "bearer"
	GatewayAuthHeaderAPIKey      = "api-key"
	// 仅限非官方 Anthropic 兼容端点同时发 x-api-key 与 Bearer。
	GatewayAuthHeaderBoth = "both"

	GatewayPathStyleLegacy = "legacy"
	// chat/responses 基址含版本段直拼端点；anthropic 为根地址拼 /v1/messages。
	GatewayPathStyleVersioned = "versioned"
)

const (
	AccountAuthAPIKey            = "api_key"
	AccountAuthOAuthSubscription = "oauth_subscription"
	AccountAuthDeviceCode        = "device_code"
	AccountAuthServiceToken      = "service_token"

	AccountStatusActive      = "active"
	AccountStatusDisabled    = "disabled"
	AccountStatusPendingAuth = "pending_authorization"
	AccountStatusError       = "error"

	SigninFlowDeviceCode = "device_code"
	SigninFlowOAuthPKCE  = "oauth_pkce"

	SigninStatusWaiting   = "waiting"
	SigninStatusCompleted = "completed"
	SigninStatusExpired   = "expired"
	SigninStatusFailed    = "failed"
	SigninStatusCancelled = "cancelled"
)

const (
	GatewayProtocolAnthropic = "anthropic"
	GatewayProtocolChat      = "chat"
	GatewayProtocolResponses = "responses"
	GatewayProtocolGemini    = "gemini"
)

const (
	RouteStrategyOrder             = "order"
	RouteStrategySmart             = "smart"
	RouteStrategyWeighted          = "weighted"
	RouteStrategyRotate            = "rotate"
	RouteStrategyLeastUsed         = "least_used"
	RouteStrategyPace              = "pace"
	RouteStrategyPaceDrain         = "pace_drain"
	RouteStrategyFastest           = "fastest"
	RouteStrategyCheapest          = "cheapest"
	RouteStrategyFreeFirst         = "free_first"
	RouteStrategyFreeExpiring      = "free_expiring"
	RouteStrategyFreeCheapest      = "free_cheapest"
	RouteStrategySmallContextFirst = "small_context_first"
	RouteStrategyDrain             = "drain"
	// 固定成员，但保留该成员下的多账户故障切换。
	RouteStrategyManual = "manual"

	RouteAffinityAuto    = "auto"
	RouteAffinitySession = "session"
	RouteAffinityTurn    = "turn"
	RouteAffinityOff     = "off"
	RouteAffinityStrict  = "strict"

	RouteSinkSink = "sink"
	RouteSinkKeep = "keep"

	RouteGroupDraft     = "draft"
	RouteGroupPublished = "published"
	RouteGroupDisabled  = "disabled"

	MaxRouteMembers         = 20
	MaxRouteWeight          = 100
	MaxFirstTokenTimeoutSec = 600
	MaxPatienceSec          = 240
)

// 网关专用密钥按 purpose 隔离，禁止被通用供应商、实例或能力选中。
//
//nolint:gosec // G101: 用途名称，不是凭据
const (
	SecretPurposeGeneral            = "general"
	SecretPurposeUpstreamCredential = "upstream_credential"
	SecretPurposeUpstreamOAuth      = "upstream_oauth"
	SecretPurposeBackendInference   = "backend_inference"
	SecretPurposeBackendManagement  = "backend_management"
)

// 与 modelgateway.ErrorClass 同名；仅含类别，严禁携带上游正文、地址或凭据。
//
//nolint:gosec // G101: 分类名称，不是凭据
const (
	GatewayTestAuth                = "auth"
	GatewayTestRateLimited         = "rate_limited"
	GatewayTestUpstreamHTTP        = "upstream_http"
	GatewayTestUpstreamUnreachable = "upstream_unreachable"
	GatewayTestTimeout             = "timeout"
	GatewayTestBadRequest          = "bad_request"
	GatewayTestUnsupported         = "unsupported"
	GatewayTestUnhealthy           = "unhealthy"
	GatewayTestDisabled            = "disabled"
	GatewayTestNoCredential        = "no_credential"
	GatewayTestNoAddress           = "no_address"
	GatewayTestPluginUnavailable   = "plugin_unavailable"
	GatewayTestInternal            = "internal"
)

var ErrInvalidModelGateway = errors.New("invalid model gateway configuration")

var ErrRouteGroupNotPublishable = errors.New("route group cannot be published")

type GatewayFieldError struct {
	Field, Msg string
	Cause      error
}

func (e *GatewayFieldError) Error() string { return e.Field + " " + e.Msg }

func (e *GatewayFieldError) Unwrap() []error {
	if e.Cause == nil {
		return []error{ErrInvalidModelGateway}
	}
	return []error{ErrInvalidModelGateway, e.Cause}
}

func gatewayErr(field, msg string) error { return &GatewayFieldError{Field: field, Msg: msg} }

func gatewayCause(field string, err error) error {
	return &GatewayFieldError{Field: field, Msg: err.Error(), Cause: err}
}

func SecretSelectable(purpose string) bool { return purpose == "" || purpose == SecretPurposeGeneral }

func GatewayPluginKind(pluginKey string) (string, error) {
	switch pluginKey {
	case GatewayPluginOpenGent:
		return GatewayKindNative, nil
	case GatewayPluginCLIProxyAPI, GatewayPluginNewAPI, GatewayPluginSub2API, GatewayPluginLiteLLM:
		return GatewayKindExternal, nil
	}
	return "", gatewayErr("plugin_key", "must be opengent, cliproxyapi, new-api, sub2api or litellm")
}

// IsPlatformOnlyGatewayPlugin returns true for internal verification-only plugins
// that tenants are structurally prevented from selecting (D-144).
func IsPlatformOnlyGatewayPlugin(pluginKey string) bool {
	return pluginKey == GatewayPluginReplay
}

// CatalogPluginKind validates any catalog-registered plugin key including platform-only
// plugins such as replay. Tenant APIs must keep using GatewayPluginKind so replay is rejected.
func CatalogPluginKind(pluginKey string) (string, error) {
	if pluginKey == GatewayPluginReplay {
		return GatewayKindNative, nil
	}
	return GatewayPluginKind(pluginKey)
}

var (
	awsRegionRE       = regexp.MustCompile(`^[a-z]{2}(-[a-z0-9]+)+-\d+$`)
	gcpProjectIDRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	gcpLocationRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	azureAPIVersionRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	azureDeploymentRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
)

// UpstreamCloudConfig 保存 AWS Bedrock / GCP Vertex AI / Azure OpenAI 及 Magpie 插件供应商的非敏感上游配置。
type UpstreamCloudConfig struct {
	AWSRegion        string          `json:"aws_region,omitempty"`
	AWSAuthMode      string          `json:"aws_auth_mode,omitempty"`
	AWSAPIMode       string          `json:"aws_api_mode,omitempty"`
	GCPProjectID     string          `json:"gcp_project_id,omitempty"`
	GCPLocation      string          `json:"gcp_location,omitempty"`
	GCPPublisher     string          `json:"gcp_publisher,omitempty"`
	GCPAuthMode      string          `json:"gcp_auth_mode,omitempty"`
	AzureAPIVersion  string          `json:"azure_api_version,omitempty"`
	AzureDeployment  string          `json:"azure_deployment,omitempty"`
	PluginID         string          `json:"plugin_id,omitempty"`
	PluginSpec       string          `json:"plugin_spec,omitempty"`
	PluginProviderID string          `json:"plugin_provider_id,omitempty"`
	PluginNPM        string          `json:"plugin_npm,omitempty"`
	PluginOptions    map[string]bool `json:"plugin_options,omitempty"`
	PluginVersion    string          `json:"plugin_version,omitempty"`
	PluginDigest     string          `json:"plugin_digest,omitempty"`
}

func (c UpstreamCloudConfig) IsEmpty() bool {
	return c.AWSRegion == "" && c.AWSAuthMode == "" && c.AWSAPIMode == "" &&
		c.GCPProjectID == "" && c.GCPLocation == "" && c.GCPPublisher == "" && c.GCPAuthMode == "" &&
		c.AzureAPIVersion == "" && c.AzureDeployment == "" &&
		c.PluginID == "" && c.PluginSpec == "" && c.PluginProviderID == "" &&
		c.PluginNPM == "" && len(c.PluginOptions) == 0 &&
		c.PluginVersion == "" && c.PluginDigest == ""
}

func ParseUpstreamCloudConfig(raw []byte) (UpstreamCloudConfig, error) {
	var cfg UpstreamCloudConfig
	if len(bytes.TrimSpace(raw)) == 0 {
		return cfg, nil
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return UpstreamCloudConfig{}, fmt.Errorf("parse upstream_config: %w", err)
	}
	return cfg, nil
}

func (c UpstreamCloudConfig) JSON() []byte {
	if c.IsEmpty() {
		return []byte("{}")
	}
	raw, _ := json.Marshal(c)
	return raw
}

func (c UpstreamCloudConfig) Normalize(upstreamProvider string) (UpstreamCloudConfig, error) {
	c.AWSRegion = strings.ToLower(strings.TrimSpace(c.AWSRegion))
	c.AWSAuthMode = strings.ToLower(strings.TrimSpace(c.AWSAuthMode))
	c.AWSAPIMode = strings.ToLower(strings.TrimSpace(c.AWSAPIMode))
	c.GCPProjectID = strings.TrimSpace(c.GCPProjectID)
	c.GCPLocation = strings.ToLower(strings.TrimSpace(c.GCPLocation))
	c.GCPPublisher = strings.ToLower(strings.TrimSpace(c.GCPPublisher))
	c.GCPAuthMode = strings.ToLower(strings.TrimSpace(c.GCPAuthMode))
	c.AzureAPIVersion = strings.TrimSpace(c.AzureAPIVersion)
	c.AzureDeployment = strings.TrimSpace(c.AzureDeployment)
	c.PluginID = strings.TrimSpace(c.PluginID)
	c.PluginSpec = strings.TrimSpace(c.PluginSpec)
	c.PluginProviderID = strings.TrimSpace(c.PluginProviderID)
	c.PluginNPM = strings.TrimSpace(c.PluginNPM)

	hasPluginFields := c.PluginID != "" || c.PluginSpec != "" || c.PluginProviderID != "" || c.PluginNPM != "" || len(c.PluginOptions) > 0

	switch upstreamProvider {
	case UpstreamBedrock:
		if c.GCPProjectID != "" || c.GCPLocation != "" || c.GCPPublisher != "" || c.GCPAuthMode != "" || c.AzureAPIVersion != "" || c.AzureDeployment != "" || hasPluginFields {
			return UpstreamCloudConfig{}, gatewayErr("upstream_config", "contains non-Bedrock fields")
		}
		if c.AWSRegion == "" || !awsRegionRE.MatchString(c.AWSRegion) {
			return UpstreamCloudConfig{}, gatewayErr("upstream_config.aws_region", "must be a valid AWS region such as us-east-1")
		}
		if c.AWSAuthMode == "" {
			c.AWSAuthMode = AWSAuthModeSigV4
		}
		if c.AWSAuthMode != AWSAuthModeSigV4 && c.AWSAuthMode != AWSAuthModeBearer {
			return UpstreamCloudConfig{}, gatewayErr("upstream_config.aws_auth_mode", "must be sigv4 or bearer")
		}
		if c.AWSAPIMode == "" {
			c.AWSAPIMode = AWSAPIModeInvokeModel
		}
		switch c.AWSAPIMode {
		case AWSAPIModeInvokeModel, AWSAPIModeConverse, AWSAPIModeMantle:
		default:
			return UpstreamCloudConfig{}, gatewayErr("upstream_config.aws_api_mode", "must be invoke_model, converse or mantle")
		}
		return c, nil
	case UpstreamVertex:
		if c.AWSRegion != "" || c.AWSAuthMode != "" || c.AWSAPIMode != "" || c.AzureAPIVersion != "" || c.AzureDeployment != "" || hasPluginFields {
			return UpstreamCloudConfig{}, gatewayErr("upstream_config", "contains non-Vertex fields")
		}
		if c.GCPAuthMode == "" {
			c.GCPAuthMode = GCPAuthModeServiceAccount
		}
		if c.GCPAuthMode != GCPAuthModeServiceAccount && c.GCPAuthMode != GCPAuthModeAPIKey {
			return UpstreamCloudConfig{}, gatewayErr("upstream_config.gcp_auth_mode", "must be service_account or api_key")
		}
		if c.GCPAuthMode == GCPAuthModeAPIKey {
			// Vertex Express Mode allows omitting gcp_project_id (global publishers/google).
			if c.GCPProjectID != "" && !gcpProjectIDRE.MatchString(c.GCPProjectID) {
				return UpstreamCloudConfig{}, gatewayErr("upstream_config.gcp_project_id", "must be a valid GCP project id")
			}
			if c.GCPLocation == "" {
				c.GCPLocation = "global"
			}
		} else if !gcpProjectIDRE.MatchString(c.GCPProjectID) {
			return UpstreamCloudConfig{}, gatewayErr("upstream_config.gcp_project_id", "is required for vertex upstreams")
		}
		if !gcpLocationRE.MatchString(c.GCPLocation) {
			return UpstreamCloudConfig{}, gatewayErr("upstream_config.gcp_location", "is required for vertex upstreams (e.g. global, us, eu or us-east5)")
		}
		if c.GCPPublisher == "" {
			if c.GCPAuthMode == GCPAuthModeAPIKey {
				c.GCPPublisher = GCPPublisherGoogle
			} else {
				c.GCPPublisher = GCPPublisherAnthropic
			}
		}
		switch c.GCPPublisher {
		case GCPPublisherAnthropic, GCPPublisherGoogle, GCPPublisherOpenAI:
		default:
			return UpstreamCloudConfig{}, gatewayErr("upstream_config.gcp_publisher", "must be anthropic, google or openai")
		}
		return c, nil
	case UpstreamAzure:
		if c.AWSRegion != "" || c.AWSAuthMode != "" || c.AWSAPIMode != "" || c.GCPProjectID != "" || c.GCPLocation != "" || c.GCPPublisher != "" || c.GCPAuthMode != "" || hasPluginFields {
			return UpstreamCloudConfig{}, gatewayErr("upstream_config", "contains non-Azure fields")
		}
		if c.AzureAPIVersion == "" {
			c.AzureAPIVersion = DefaultAzureAPIVersion
		}
		if !azureAPIVersionRE.MatchString(c.AzureAPIVersion) {
			return UpstreamCloudConfig{}, gatewayErr("upstream_config.azure_api_version", "must be a valid Azure OpenAI API version")
		}
		if c.AzureDeployment != "" && !azureDeploymentRE.MatchString(c.AzureDeployment) {
			return UpstreamCloudConfig{}, gatewayErr("upstream_config.azure_deployment", "must be 1-128 letters, digits, ., _ or -")
		}
		return c, nil
	case UpstreamMagpiePlugin:
		if c.AWSRegion != "" || c.AWSAuthMode != "" || c.AWSAPIMode != "" || c.GCPProjectID != "" || c.GCPLocation != "" || c.GCPPublisher != "" || c.GCPAuthMode != "" || c.AzureAPIVersion != "" || c.AzureDeployment != "" {
			return UpstreamCloudConfig{}, gatewayErr("upstream_config", "contains non-plugin fields")
		}
		if c.PluginID == "" {
			return UpstreamCloudConfig{}, gatewayErr("upstream_config.plugin_id", "is required for magpie_plugin upstreams")
		}
		if len(c.PluginID) > 64 {
			return UpstreamCloudConfig{}, gatewayErr("upstream_config.plugin_id", "must be at most 64 characters")
		}
		if c.PluginSpec != "" {
			spec, err := ValidateMagpiePluginSpec(c.PluginSpec)
			if err != nil {
				return UpstreamCloudConfig{}, gatewayCause("upstream_config.plugin_spec", err)
			}
			c.PluginSpec = spec
		}
		if len(c.PluginProviderID) > 128 {
			return UpstreamCloudConfig{}, gatewayErr("upstream_config.plugin_provider_id", "must be at most 128 characters")
		}
		if len(c.PluginNPM) > 128 {
			return UpstreamCloudConfig{}, gatewayErr("upstream_config.plugin_npm", "must be at most 128 characters")
		}
		if len(c.PluginOptions) > 0 {
			opts, err := ValidateMagpiePluginOptions(c.PluginOptions)
			if err != nil {
				return UpstreamCloudConfig{}, gatewayCause("upstream_config.plugin_options", err)
			}
			c.PluginOptions = opts
		}
		return c, nil
	default:
		if !c.IsEmpty() {
			return UpstreamCloudConfig{}, gatewayErr("upstream_config", "is only allowed for bedrock, vertex, azure or magpie_plugin upstreams")
		}
		return UpstreamCloudConfig{}, nil
	}
}

func IsCloudUpstreamProvider(upstreamProvider string) bool {
	return upstreamProvider == UpstreamBedrock || upstreamProvider == UpstreamVertex || upstreamProvider == UpstreamAzure
}

func IsMagpiePluginProvider(upstreamProvider string) bool {
	return upstreamProvider == UpstreamMagpiePlugin
}

// IsSubscriptionUpstreamProvider returns true for native OAuth/Device-Code subscription upstreams (ChatGPT / Copilot).
func IsSubscriptionUpstreamProvider(upstreamProvider string) bool {
	return upstreamProvider == UpstreamChatGPT || upstreamProvider == UpstreamCopilot
}

// SubscriptionQuotaWindow represents a single rolling allowance window reported by a subscription upstream.
type SubscriptionQuotaWindow struct {
	Name          string  `json:"name"`
	UsedPercent   float64 `json:"used_percent"`
	WindowSeconds int64   `json:"window_seconds,omitempty"`
	ResetsAt      string  `json:"resets_at,omitempty"`
	Unlimited     bool    `json:"unlimited,omitempty"`
	HasCredits    bool    `json:"has_credits,omitempty"`
	Aside         bool    `json:"aside,omitempty"`
	Remaining     *int64  `json:"remaining,omitempty"`
	Entitlement   *int64  `json:"entitlement,omitempty"`
}

// SubscriptionQuotaSnapshot is stored as JSONB in model_gateway_accounts.quota_snapshot.
type SubscriptionQuotaSnapshot struct {
	PlanType   string                    `json:"plan_type,omitempty"`
	HasCredits bool                      `json:"has_credits,omitempty"`
	ObservedAt string                    `json:"observed_at,omitempty"`
	Windows    []SubscriptionQuotaWindow `json:"windows,omitempty"`
}

// ParseSubscriptionQuotaSnapshot parses model_gateway_accounts.quota_snapshot JSONB leniently.
func ParseSubscriptionQuotaSnapshot(raw []byte) *SubscriptionQuotaSnapshot {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var snap SubscriptionQuotaSnapshot
	if err := json.Unmarshal(trimmed, &snap); err != nil {
		return nil
	}
	if snap.PlanType == "" && len(snap.Windows) == 0 && !snap.HasCredits && snap.ObservedAt == "" {
		return nil
	}
	return &snap
}

// MaskEmailAddress masks an email or account handle for safe display as a default account_label.
func MaskEmailAddress(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	local, domainPart, hasAt := strings.Cut(s, "@")
	if !hasAt {
		r := []rune(s)
		if len(r) <= 2 {
			return s
		}
		return string(r[:1]) + "***" + string(r[len(r)-1:])
	}
	lr := []rune(local)
	maskedLocal := "***"
	if len(lr) >= 1 {
		maskedLocal = string(lr[:1]) + "***"
	}
	host, tld, hasDot := strings.Cut(domainPart, ".")
	if !hasDot {
		return maskedLocal + "@" + domainPart
	}
	hr := []rune(host)
	maskedHost := "***"
	if len(hr) >= 1 {
		maskedHost = string(hr[:1]) + "***"
	}
	return maskedLocal + "@" + maskedHost + "." + tld
}

type GatewayProviderSpec struct {
	PluginKey, Name, Conversion         string
	UpstreamProvider, UpstreamBaseURL   string
	UpstreamConfig                      UpstreamCloudConfig
	BaseAPI                             string
	ChatBaseURL                         string
	ResponsesBaseURL                    string
	AnthropicBaseURL                    string
	GeminiBaseURL                       string
	ModelsURL                           string
	AuthHeader                          string
	BackendVersion, ExternalScopeRef    string
	InferenceBaseURL, ManagementBaseURL string
	HasInferenceKey, HasManagementKey   bool
}

func (s GatewayProviderSpec) HasProtocolBaseURLs() bool {
	return s.ChatBaseURL != "" || s.ResponsesBaseURL != "" || s.AnthropicBaseURL != "" || s.GeminiBaseURL != ""
}

// 滚动升级回写用：仅挑选根路径或 /v1 结尾的地址以兼容旧版 joinUnder。
func (s GatewayProviderSpec) PrimaryLegacyURL() string {
	order := []string{s.ChatBaseURL, s.ResponsesBaseURL, s.AnthropicBaseURL, s.GeminiBaseURL}
	switch s.BaseAPI {
	case GatewayProtocolResponses:
		order = []string{s.ResponsesBaseURL, s.ChatBaseURL, s.AnthropicBaseURL, s.GeminiBaseURL}
	case GatewayProtocolAnthropic:
		order = []string{s.AnthropicBaseURL, s.ChatBaseURL, s.ResponsesBaseURL, s.GeminiBaseURL}
	case GatewayProtocolGemini:
		order = []string{s.GeminiBaseURL, s.ChatBaseURL, s.ResponsesBaseURL, s.AnthropicBaseURL}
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

type ResolvedProviderURL struct {
	Raw       string
	PathStyle string
}

// VertexHost returns Google Vertex AI's hostname for a location:
// global -> aiplatform.googleapis.com, us/eu -> aiplatform.<loc>.rep.googleapis.com, regional -> <loc>-aiplatform.googleapis.com.
func VertexHost(location string) string {
	loc := strings.ToLower(strings.TrimSpace(location))
	switch loc {
	case "", "global":
		return "aiplatform.googleapis.com"
	case "us", "eu":
		return "aiplatform." + loc + ".rep.googleapis.com"
	default:
		return loc + "-aiplatform.googleapis.com"
	}
}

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
		if protocol == GatewayProtocolGemini {
			return ResolvedProviderURL{Raw: "https://generativelanguage.googleapis.com", PathStyle: GatewayPathStyleVersioned}, true
		}
		if protocol == GatewayProtocolChat {
			return ResolvedProviderURL{Raw: "https://generativelanguage.googleapis.com/v1beta/openai", PathStyle: GatewayPathStyleVersioned}, true
		}
	case UpstreamChatGPT:
		// ChatGPT Codex backend speaks Responses natively; other client protocols translate to Responses.
		if protocol == GatewayProtocolResponses || protocol == "" {
			return ResolvedProviderURL{Raw: "https://chatgpt.com/backend-api/codex", PathStyle: GatewayPathStyleVersioned}, true
		}
	case UpstreamCopilot:
		switch protocol {
		case GatewayProtocolChat, GatewayProtocolResponses, GatewayProtocolAnthropic, "":
			return ResolvedProviderURL{Raw: "https://api.githubcopilot.com", PathStyle: GatewayPathStyleVersioned}, true
		}
	}
	return ResolvedProviderURL{}, false
}

func OfficialCloudProviderURL(upstreamProvider string, cfg UpstreamCloudConfig) (ResolvedProviderURL, bool) {
	switch upstreamProvider {
	case UpstreamBedrock:
		if cfg.AWSRegion != "" {
			if cfg.AWSAPIMode == AWSAPIModeMantle {
				return ResolvedProviderURL{
					Raw:       "https://bedrock-mantle." + cfg.AWSRegion + ".api.aws",
					PathStyle: GatewayPathStyleVersioned,
				}, true
			}
			return ResolvedProviderURL{
				Raw:       "https://bedrock-runtime." + cfg.AWSRegion + ".amazonaws.com",
				PathStyle: GatewayPathStyleVersioned,
			}, true
		}
	case UpstreamVertex:
		if cfg.GCPLocation != "" || cfg.GCPAuthMode == GCPAuthModeAPIKey {
			return ResolvedProviderURL{
				Raw:       "https://" + VertexHost(cfg.GCPLocation),
				PathStyle: GatewayPathStyleVersioned,
			}, true
		}
	}
	return ResolvedProviderURL{}, false
}

// 一旦配置任一协议独立基址即严禁回退 legacy 或官方地址，防止将未配协议的密钥发往第三方或官方域名。
func ResolveNativeProviderURL(upstreamProvider, legacyBase, chatBase, responsesBase, anthropicBase, protocol string) (ResolvedProviderURL, bool) {
	return ResolveNativeProviderURLWithGemini(upstreamProvider, UpstreamCloudConfig{}, legacyBase, chatBase, responsesBase, anthropicBase, "", protocol)
}

func ResolveNativeProviderURLWithConfig(upstreamProvider string, cfg UpstreamCloudConfig, legacyBase, chatBase, responsesBase, anthropicBase, protocol string) (ResolvedProviderURL, bool) {
	return ResolveNativeProviderURLWithGemini(upstreamProvider, cfg, legacyBase, chatBase, responsesBase, anthropicBase, "", protocol)
}

func ResolveNativeProviderURLWithGemini(upstreamProvider string, cfg UpstreamCloudConfig, legacyBase, chatBase, responsesBase, anthropicBase, geminiBase, protocol string) (ResolvedProviderURL, bool) {
	if chatBase != "" || responsesBase != "" || anthropicBase != "" || geminiBase != "" {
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
		case GatewayProtocolGemini:
			if geminiBase != "" {
				return ResolvedProviderURL{Raw: geminiBase, PathStyle: GatewayPathStyleVersioned}, true
			}
		}
		return ResolvedProviderURL{}, false
	}
	if legacyBase != "" {
		return ResolvedProviderURL{Raw: legacyBase, PathStyle: GatewayPathStyleLegacy}, true
	}
	if u, ok := OfficialCloudProviderURL(upstreamProvider, cfg); ok {
		return u, true
	}
	if upstreamProvider == UpstreamMagpiePlugin {
		return ResolvedProviderURL{Raw: MagpiePluginSentinelBaseURL, PathStyle: GatewayPathStyleVersioned}, true
	}
	return OfficialProviderURL(upstreamProvider, protocol)
}

// 与 native 线路路径一致；拒绝 %2f 等非规范转义及 ./.. 相对段，防路径穿越绕过同前缀校验。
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

func canonicalDestinationHost(u *url.URL) (string, bool) {
	if u == nil || u.User != nil {
		return "", false
	}
	host := strings.ToLower(strings.TrimRight(u.Hostname(), "."))
	if host == "" {
		return "", false
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	isDefaultPort := (scheme == "https" && port == "443") || (scheme == "http" && port == "80")
	if port != "" && !isDefaultPort {
		host += ":" + port
	}
	return host, true
}

// CredentialDestinationKey 返回规范化的凭据目标键（scheme://host[:port]+剥离末尾 /v1、/v1beta 的路径前缀）。
// 用于 D-150 凭据目标绑定与跨目标校验；拒绝 userinfo、非规范转义与 ./.. 相对路径段。
func CredentialDestinationKey(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || (!strings.EqualFold(u.Scheme, "https") && !strings.EqualFold(u.Scheme, "http")) {
		return "", false
	}
	p, ok := canonicalWirePath(u)
	if !ok {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	host, ok := canonicalDestinationHost(u)
	if !ok {
		return "", false
	}
	p = stripTrailingAPIVersion(p)
	return scheme + "://" + host + p, true
}

// CatalogDestinationKey 对自定义 models_url 剥离末尾 /models 后再剥离 /v1、/v1beta，
// 使同源同前缀的 /v1/models 与协议基址 /v1 对齐，同时拦截跨路径前缀（如共享代理的其他租户路径）。
func CatalogDestinationKey(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || (!strings.EqualFold(u.Scheme, "https") && !strings.EqualFold(u.Scheme, "http")) {
		return "", false
	}
	p, ok := canonicalWirePath(u)
	if !ok {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	host, ok := canonicalDestinationHost(u)
	if !ok {
		return "", false
	}
	p = strings.TrimRight(p, "/")
	if strings.HasSuffix(p, "/models") {
		p = strings.TrimRight(strings.TrimSuffix(p, "/models"), "/")
	}
	p = stripTrailingAPIVersion(p)
	return scheme + "://" + host + p, true
}

func stripTrailingAPIVersion(p string) string {
	p = strings.TrimRight(p, "/")
	for _, suffix := range []string{"/v1beta", "/v1"} {
		if strings.HasSuffix(p, suffix) {
			p = strings.TrimRight(strings.TrimSuffix(p, suffix), "/")
			break
		}
	}
	return p
}

// 同源且剥离末尾 /v1、/v1beta 后路径前缀完全一致，防复用凭据时跨主机或跨租户路径跳转。
func SameOriginAndPrefix(a, b string) bool {
	ka, oka := CredentialDestinationKey(a)
	kb, okb := CredentialDestinationKey(b)
	return oka && okb && ka == kb
}

// LegacyModelProviderEffectiveURL 解析兼容单连接模型供应商的有效上游地址（空 base_url 时取官方默认地址）。
func LegacyModelProviderEffectiveURL(providerType, baseURL string) string {
	if raw := strings.TrimSpace(baseURL); raw != "" {
		return raw
	}
	if providerType == ModelProviderAnthropic {
		return "https://api.anthropic.com"
	}
	return "https://api.openai.com/v1"
}

// PluginUsesInferenceOnManagement 标记推理密钥会被发送到管理端点的外部连接器（如 New API tokenName 校验）。
func PluginUsesInferenceOnManagement(pluginKey string) bool {
	return pluginKey == GatewayPluginNewAPI
}

// UpstreamDestinationKey 在 CredentialDestinationKey 基础上叠加云平台项目级路径隔离（如 Vertex GCPProjectID），
// 防止同区域跨云项目/跨租户路径复用已存凭据。
func UpstreamDestinationKey(raw, upstreamProvider string, cfg UpstreamCloudConfig) (string, bool) {
	k, ok := CredentialDestinationKey(raw)
	if !ok {
		return "", false
	}
	if upstreamProvider == UpstreamVertex && strings.TrimSpace(cfg.GCPProjectID) != "" {
		return k + "/projects/" + strings.TrimSpace(cfg.GCPProjectID), true
	}
	return k, true
}

// NativeProviderDestinationKeys 计算自有供应商当前全部有效上游端点（含云配置、订阅/插件信任域与自定义 models_url）的规范目标键集合。
func NativeProviderDestinationKeys(s SavedProviderURLSet, cloudCfg UpstreamCloudConfig) ([]string, bool) {
	var keys []string
	addKey := func(k string) {
		if k != "" && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	if IsMagpiePluginProvider(s.UpstreamProvider) {
		switch {
		case strings.TrimSpace(cloudCfg.PluginID) != "":
			addKey("magpie-plugin:" + strings.TrimSpace(cloudCfg.PluginID))
		case strings.TrimSpace(cloudCfg.PluginSpec) != "":
			addKey("magpie-plugin-spec:" + strings.TrimSpace(cloudCfg.PluginSpec))
		default:
			return nil, false
		}
		for _, proto := range []string{GatewayProtocolChat, GatewayProtocolResponses, GatewayProtocolAnthropic, GatewayProtocolGemini} {
			eff, ok := ResolveNativeProviderURLWithGemini(
				s.UpstreamProvider, cloudCfg, s.UpstreamBaseURL, s.ChatBaseURL, s.ResponsesBaseURL, s.AnthropicBaseURL, s.GeminiBaseURL, proto,
			)
			if !ok {
				continue
			}
			raw := strings.TrimSpace(eff.Raw)
			if raw == "" || raw == MagpiePluginSentinelBaseURL {
				continue
			}
			k, valid := CredentialDestinationKey(raw)
			if !valid {
				return nil, false
			}
			addKey(k)
		}
		if rawModels := strings.TrimSpace(s.ModelsURL); rawModels != "" && rawModels != MagpiePluginSentinelBaseURL {
			k, valid := CatalogDestinationKey(rawModels)
			if !valid {
				return nil, false
			}
			addKey(k)
		}
		slices.Sort(keys)
		return keys, true
	}
	if IsSubscriptionUpstreamProvider(s.UpstreamProvider) {
		return []string{"subscription:" + s.UpstreamProvider}, true
	}
	for _, proto := range []string{GatewayProtocolChat, GatewayProtocolResponses, GatewayProtocolAnthropic, GatewayProtocolGemini} {
		eff, ok := ResolveNativeProviderURLWithGemini(
			s.UpstreamProvider, cloudCfg, s.UpstreamBaseURL, s.ChatBaseURL, s.ResponsesBaseURL, s.AnthropicBaseURL, s.GeminiBaseURL, proto,
		)
		if !ok || strings.TrimSpace(eff.Raw) == "" {
			continue
		}
		k, valid := UpstreamDestinationKey(eff.Raw, s.UpstreamProvider, cloudCfg)
		if !valid {
			return nil, false
		}
		addKey(k)
	}
	if rawModels := strings.TrimSpace(s.ModelsURL); rawModels != "" {
		k, valid := CatalogDestinationKey(rawModels)
		if !valid {
			return nil, false
		}
		if s.UpstreamProvider == UpstreamVertex && strings.TrimSpace(cloudCfg.GCPProjectID) != "" {
			k += "/projects/" + strings.TrimSpace(cloudCfg.GCPProjectID)
		}
		addKey(k)
	}
	if len(keys) == 0 {
		return nil, false
	}
	slices.Sort(keys)
	return keys, true
}

func SerializeBoundDestinations(keys []string) string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k != "" && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func ParseBoundDestinations(bound string) []string {
	if strings.TrimSpace(bound) == "" {
		return nil
	}
	parts := strings.Split(bound, "\n")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// AuthorizeCredentialDestinations 仅当新目标集合非空且全部落入原已授权目标集合内时返回 true（fail-closed）。
func AuthorizeCredentialDestinations(oldKeys, newKeys []string) bool {
	if len(oldKeys) == 0 || len(newKeys) == 0 {
		return false
	}
	for _, nk := range newKeys {
		if nk == "" || !slices.Contains(oldKeys, nk) {
			return false
		}
	}
	return true
}

// BoundDestinationAllowsKey 校验已持久化绑定目标是否放行给定目标键；空 bound 表示未绑定的历史旧行。
func BoundDestinationAllowsKey(bound, targetKey string) bool {
	if strings.TrimSpace(bound) == "" {
		return true
	}
	targetKey = strings.TrimSpace(targetKey)
	if targetKey == "" {
		return false
	}
	return slices.Contains(ParseBoundDestinations(bound), targetKey)
}

// BoundDestinationAllowsURL 校验已持久化绑定目标是否放行给定 URL；空 bound 表示未绑定的历史旧行。
func BoundDestinationAllowsURL(bound, targetRaw string, isCatalog bool) bool {
	if strings.TrimSpace(bound) == "" {
		return true
	}
	var (
		key string
		ok  bool
	)
	if isCatalog {
		key, ok = CatalogDestinationKey(targetRaw)
	} else {
		key, ok = CredentialDestinationKey(targetRaw)
	}
	if !ok {
		return false
	}
	return slices.Contains(ParseBoundDestinations(bound), key)
}

type SavedProviderURLSet struct {
	UpstreamProvider string
	UpstreamBaseURL  string
	ChatBaseURL      string
	ResponsesBaseURL string
	AnthropicBaseURL string
	GeminiBaseURL    string
	ModelsURL        string
}

func (s SavedProviderURLSet) PrimaryConfiguredURL() (string, bool) {
	var first string
	for _, raw := range []string{s.ChatBaseURL, s.ResponsesBaseURL, s.AnthropicBaseURL, s.GeminiBaseURL, s.UpstreamBaseURL} {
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
		for _, proto := range []string{GatewayProtocolChat, GatewayProtocolResponses, GatewayProtocolAnthropic, GatewayProtocolGemini} {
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

// 无显式 models_url 时的默认探测协议，须与 service.probeProtocol 保持一致。
func DefaultCatalogProtocol(baseAPI, upstreamProvider, chatBase, responsesBase, anthropicBase string) string {
	return DefaultCatalogProtocolWithGemini(baseAPI, upstreamProvider, chatBase, responsesBase, anthropicBase, "")
}

func DefaultCatalogProtocolWithGemini(baseAPI, upstreamProvider, chatBase, responsesBase, anthropicBase, geminiBase string) string {
	switch {
	case baseAPI == GatewayProtocolAnthropic:
		return GatewayProtocolAnthropic
	case baseAPI == GatewayProtocolResponses:
		return GatewayProtocolResponses
	case baseAPI == GatewayProtocolGemini:
		return GatewayProtocolGemini
	case baseAPI == GatewayProtocolChat:
		return GatewayProtocolChat
	case strings.TrimSpace(chatBase) != "":
		return GatewayProtocolChat
	case strings.TrimSpace(responsesBase) != "":
		return GatewayProtocolResponses
	case strings.TrimSpace(anthropicBase) != "":
		return GatewayProtocolAnthropic
	case strings.TrimSpace(geminiBase) != "":
		return GatewayProtocolGemini
	case upstreamProvider == UpstreamAnthropic:
		return GatewayProtocolAnthropic
	case upstreamProvider == UpstreamGemini:
		return GatewayProtocolGemini
	default:
		return GatewayProtocolChat
	}
}

// 精确对齐 native.joinEndpoint/joinUnder，返回某协议最终发往上游的规范化推理端点（scheme、hostKey、path）。
func EffectiveWireEndpointURL(baseRaw, proto, pathStyle string) (scheme, hostKey, endpointPath string, ok bool) {
	var rest string
	switch proto {
	case GatewayProtocolChat:
		rest = "v1/chat/completions"
	case GatewayProtocolResponses:
		rest = "v1/responses"
	case GatewayProtocolAnthropic:
		rest = "v1/messages"
	case GatewayProtocolGemini:
		rest = "v1beta/models"
	default:
		return "", "", "", false
	}
	u, err := url.Parse(strings.TrimSpace(baseRaw))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.RawQuery != "" || u.Fragment != "" || u.User != nil {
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
	switch {
	case proto == GatewayProtocolGemini:
		prefix = strings.TrimSuffix(prefix, "/v1beta")
	case pathStyle == GatewayPathStyleVersioned && (proto == GatewayProtocolChat || proto == GatewayProtocolResponses):
		if prefix != "" {
			rest = strings.TrimPrefix(rest, "v1/")
		}
	case strings.HasSuffix(prefix, "/v1"):
		prefix = strings.TrimSuffix(prefix, "/v1")
	}
	return strings.ToLower(u.Scheme), hk, prefix + "/" + rest, true
}

// 精确对齐 native.joinEndpoint/joinUnder，不剥离 /v1、/v1beta，防止放宽目录端点路径。
func EffectiveCatalogURL(baseRaw, proto, pathStyle string) (scheme, hostKey, catalogPath string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(baseRaw))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.RawQuery != "" || u.Fragment != "" || u.User != nil {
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
	switch {
	case proto == GatewayProtocolGemini:
		if strings.HasSuffix(prefix, "/v1beta") {
			catalogPath = prefix + "/models"
		} else {
			catalogPath = prefix + "/v1beta/models"
		}
	case pathStyle == GatewayPathStyleVersioned && (proto == GatewayProtocolChat || proto == GatewayProtocolResponses):
		if prefix != "" {
			catalogPath = prefix + "/models"
		} else {
			catalogPath = "/v1/models"
		}
	default:
		if strings.HasSuffix(prefix, "/v1") {
			catalogPath = prefix + "/models"
		} else {
			catalogPath = prefix + "/v1/models"
		}
	}
	return strings.ToLower(u.Scheme), hk, catalogPath, true
}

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
	proto := DefaultCatalogProtocolWithGemini(baseAPI, s.UpstreamProvider, s.ChatBaseURL, s.ResponsesBaseURL, s.AnthropicBaseURL, s.GeminiBaseURL)
	eff, ok := ResolveNativeProviderURLWithGemini(s.UpstreamProvider, UpstreamCloudConfig{}, s.UpstreamBaseURL, s.ChatBaseURL, s.ResponsesBaseURL, s.AnthropicBaseURL, s.GeminiBaseURL, proto)
	if !ok || eff.Raw == "" {
		return "", "", "", false
	}
	return EffectiveCatalogURL(eff.Raw, proto, eff.PathStyle)
}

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
	if s.GeminiBaseURL, err = NormalizeGatewayURL(s.GeminiBaseURL); err != nil {
		return s, "", gatewayCause("gemini_base_url", err)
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
		return s, "", gatewayErr("base_api", "must be chat, responses, anthropic or gemini")
	}
	s.AuthHeader = strings.ToLower(strings.TrimSpace(s.AuthHeader))
	switch s.AuthHeader {
	case GatewayAuthHeaderDefault, GatewayAuthHeaderXAPIKey, GatewayAuthHeaderXGoogAPIKey, GatewayAuthHeaderBearer, GatewayAuthHeaderAPIKey, GatewayAuthHeaderBoth:
	default:
		return s, "", gatewayErr("auth_header", "must be empty, x-api-key, x-goog-api-key, bearer, api-key or both")
	}
	if kind == GatewayKindNative {
		if s.Conversion != GatewayConversionOpenGent {
			return s, "", gatewayErr("conversion", "must be opengent for the native provider")
		}
		if s.UpstreamProvider == "" && s.HasProtocolBaseURLs() {
			// 归为 openai_compatible（无官方回退），防第三方中转仅配 anthropic_base_url 时误发官方域名。
			s.UpstreamProvider = UpstreamOpenAICompatible
		}
		switch s.UpstreamProvider {
		case UpstreamAnthropic, UpstreamOpenAI, UpstreamGemini, UpstreamOpenAICompatible, UpstreamBedrock, UpstreamVertex, UpstreamAzure, UpstreamMagpiePlugin, UpstreamChatGPT, UpstreamCopilot:
		default:
			return s, "", gatewayErr("upstream_provider", "must be anthropic, openai, gemini, openai_compatible, bedrock, vertex, azure, magpie_plugin, chatgpt or copilot")
		}
		if IsSubscriptionUpstreamProvider(s.UpstreamProvider) {
			if s.UpstreamBaseURL != "" || s.HasProtocolBaseURLs() || s.ModelsURL != "" {
				return s, "", gatewayErr("upstream_base_url", "subscription upstreams use fixed official endpoints and do not accept custom URLs")
			}
			if s.UpstreamProvider == UpstreamChatGPT && s.BaseAPI == "" {
				s.BaseAPI = GatewayProtocolResponses
			}
			if s.UpstreamProvider == UpstreamCopilot && s.BaseAPI == "" {
				s.BaseAPI = GatewayProtocolChat
			}
		}
		cfg, cfgErr := s.UpstreamConfig.Normalize(s.UpstreamProvider)
		if cfgErr != nil {
			return s, "", cfgErr
		}
		s.UpstreamConfig = cfg
		if (s.UpstreamProvider == UpstreamOpenAICompatible || s.UpstreamProvider == UpstreamAzure) && s.UpstreamBaseURL == "" && !s.HasProtocolBaseURLs() {
			return s, "", gatewayErr("upstream_base_url", "is required for "+s.UpstreamProvider+" upstreams")
		}
		// 滚动升级兼容：按协议基址兼容旧 joinUnder 时同步回写 upstream_base_url。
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
	if !s.UpstreamConfig.IsEmpty() {
		return s, "", gatewayErr("upstream_config", "is only for opengent providers")
	}
	for field, v := range map[string]string{
		"upstream_provider": s.UpstreamProvider, "upstream_base_url": s.UpstreamBaseURL,
		"base_api": s.BaseAPI, "chat_base_url": s.ChatBaseURL, "responses_base_url": s.ResponsesBaseURL,
		"anthropic_base_url": s.AnthropicBaseURL, "gemini_base_url": s.GeminiBaseURL, "models_url": s.ModelsURL, "auth_header": s.AuthHeader,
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

// 同 NormalizeBaseURL，额外拒绝回环与 localhost。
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

func NormalizeAccountLabel(label string) (string, error) {
	label = strings.TrimSpace(label)
	if n := utf8.RuneCountInString(label); n == 0 || n > MaxNameLength || strings.IndexFunc(label, unicode.IsControl) >= 0 {
		return "", gatewayErr("account_label", "must be 1-100 characters without control characters")
	}
	return label, nil
}

func ValidateNewAccount(providerKind, authKind string) error {
	switch authKind {
	case AccountAuthAPIKey, AccountAuthOAuthSubscription, AccountAuthDeviceCode, AccountAuthServiceToken:
	default:
		return gatewayErr("auth_kind", "must be api_key, oauth_subscription, device_code or service_token")
	}
	if providerKind != GatewayKindNative {
		return gatewayErr("provider_id", "accounts of external connections are synchronized from the backend")
	}
	if authKind != AccountAuthAPIKey && authKind != AccountAuthServiceToken {
		return gatewayErr("auth_kind", "only api_key and service_token accounts are supported for now")
	}
	return nil
}

const MaxServiceTokenBytes = 16384

// ValidateGatewayCredential 校验自有模型网关账户凭据，返回归一化后的凭据与脱敏末 4 位标识（永不回显私密内容）。
func ValidateGatewayCredential(upstreamProvider, authKind, raw string) (credential, last4 string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", gatewayErr("api_key", "is required")
	}
	isJSONCred := authKind == AccountAuthServiceToken ||
		((upstreamProvider == UpstreamBedrock || upstreamProvider == UpstreamVertex || upstreamProvider == UpstreamMagpiePlugin) && strings.HasPrefix(trimmed, "{"))
	if !isJSONCred {
		if err := ValidateAPIKey(trimmed); err != nil {
			return "", "", gatewayCause("api_key", err)
		}
		return trimmed, safeLast4(trimmed), nil
	}
	if len(trimmed) > MaxServiceTokenBytes {
		return "", "", gatewayErr("api_key", fmt.Sprintf("must be at most %d bytes", MaxServiceTokenBytes))
	}
	switch upstreamProvider {
	case UpstreamBedrock:
		var awsCred struct {
			AccessKeyID     string `json:"access_key_id"`
			SecretAccessKey string `json:"secret_access_key"`
			SessionToken    string `json:"session_token"`
		}
		if err := json.Unmarshal([]byte(trimmed), &awsCred); err != nil {
			return "", "", gatewayErr("api_key", "must be valid JSON with access_key_id and secret_access_key")
		}
		if strings.TrimSpace(awsCred.AccessKeyID) == "" || strings.TrimSpace(awsCred.SecretAccessKey) == "" {
			return "", "", gatewayErr("api_key", "must include non-empty access_key_id and secret_access_key")
		}
		return trimmed, safeLast4(strings.TrimSpace(awsCred.AccessKeyID)), nil
	case UpstreamVertex:
		var sa struct {
			ClientEmail  string `json:"client_email"`
			PrivateKey   string `json:"private_key"`
			PrivateKeyID string `json:"private_key_id"`
			TokenURI     string `json:"token_uri"`
		}
		if err := json.Unmarshal([]byte(trimmed), &sa); err != nil {
			return "", "", gatewayErr("api_key", "must be valid GCP service account JSON")
		}
		if strings.TrimSpace(sa.ClientEmail) == "" || !strings.Contains(sa.PrivateKey, "PRIVATE KEY") {
			return "", "", gatewayErr("api_key", "must include client_email and PEM private_key")
		}
		label := strings.TrimSpace(sa.PrivateKeyID)
		if label == "" {
			label = strings.TrimSpace(sa.ClientEmail)
		}
		return trimmed, safeLast4(label), nil
	case UpstreamMagpiePlugin:
		var obj map[string]any
		if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || len(obj) == 0 {
			return "", "", gatewayErr("api_key", "must be a valid Magpie/OpenCode auth JSON object")
		}
		for _, k := range []string{"key", "access", "refresh", "accountId"} {
			if v, ok := obj[k].(string); ok && strings.TrimSpace(v) != "" {
				return trimmed, safeLast4(strings.TrimSpace(v)), nil
			}
		}
		return trimmed, "json", nil
	default:
		return "", "", gatewayErr("auth_kind", "service_token JSON credentials are only supported for bedrock, vertex and magpie_plugin upstreams")
	}
}

func safeLast4(s string) string {
	r := []rune(s)
	if len(r) <= 4 {
		return s
	}
	return string(r[len(r)-4:])
}

func ValidateAccountStatus(status string) error {
	if status != AccountStatusActive && status != AccountStatusDisabled {
		return gatewayErr("status", "must be active or disabled")
	}
	return nil
}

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

func NormalizeModelSlug(slug string) (string, error) {
	slug = strings.TrimSpace(slug)
	if !modelSlugPattern.MatchString(slug) {
		return "", gatewayErr("model_slug", "must be 1-128 letters, digits or . _ : / @ + - and start with a letter or digit")
	}
	return slug, nil
}

func NormalizeBackendModel(model string) (string, error) {
	model = strings.TrimSpace(model)
	if !backendModelPattern.MatchString(model) || strings.IndexFunc(model, unicode.IsControl) >= 0 {
		return "", gatewayErr("backend_model", "must be 1-256 characters without whitespace, quotes or backslashes")
	}
	return model, nil
}

func ValidGatewayProtocol(p string) bool {
	return p == GatewayProtocolAnthropic || p == GatewayProtocolChat || p == GatewayProtocolResponses || p == GatewayProtocolGemini
}

func NormalizeGatewayProtocols(protocols []string) ([]string, error) {
	out := slices.Clone(protocols)
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) == 0 {
		return nil, gatewayErr("protocols", "must contain at least one protocol")
	}
	for _, p := range out {
		if !ValidGatewayProtocol(p) {
			return nil, gatewayErr("protocols", "must be anthropic, chat, responses or gemini")
		}
	}
	return out, nil
}

type CatalogEntrySpec struct {
	BackendModel, BackendRouteRef, ModelSlug, DisplayName string
	Protocols                                             []string
	ContextTokens                                         int64
}

const MaxContextTokens = 100_000_000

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

// 旧快照中 Enabled 为 nil 视为 true，草稿与新快照总是显式设置。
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

func (m RouteMember) IsEnabled() bool {
	return m.Enabled == nil || *m.Enabled
}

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

func (s RouteStrategySnapshot) EffectiveStrategy() string {
	if s.DisplayStrategy != "" {
		return s.DisplayStrategy
	}
	if s.Strategy == "" {
		return RouteStrategyOrder
	}
	return s.Strategy
}

func (s RouteStrategySnapshot) EffectiveAffinity() string {
	if s.AffinityMode == "" {
		return RouteAffinitySession
	}
	return s.AffinityMode
}

func (s RouteStrategySnapshot) EffectiveSink() string {
	if s.SinkMode == "" {
		return RouteSinkSink
	}
	return s.SinkMode
}

var validMemberEfforts = []string{"", "low", "medium", "high", "xhigh", "max"}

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
			return nil, gatewayErr(field+".protocol", "must be anthropic, chat, responses or gemini")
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

func ValidateRouteStrategy(s string) error {
	switch s {
	case RouteStrategyOrder, RouteStrategySmart, RouteStrategyWeighted, RouteStrategyRotate,
		RouteStrategyLeastUsed, RouteStrategyPace, RouteStrategyPaceDrain,
		RouteStrategyFastest, RouteStrategyCheapest,
		RouteStrategyFreeFirst, RouteStrategyFreeExpiring, RouteStrategyFreeCheapest,
		RouteStrategySmallContextFirst, RouteStrategyDrain, RouteStrategyManual:
		return nil
	}
	return gatewayErr("strategy", "must be a supported routing strategy")
}

func ValidateRouteAffinity(s string) error {
	switch s {
	case RouteAffinityAuto, RouteAffinitySession, RouteAffinityTurn, RouteAffinityOff, RouteAffinityStrict:
		return nil
	}
	return gatewayErr("affinity_mode", "must be auto, session, turn, off or strict")
}

func ValidateRouteSink(s string) error {
	switch s {
	case RouteSinkSink, RouteSinkKeep:
		return nil
	}
	return gatewayErr("sink_mode", "must be sink or keep")
}

func ValidateFirstTokenTimeout(sec int32) error {
	if sec < 0 || sec > MaxFirstTokenTimeoutSec {
		return gatewayErr("first_token_timeout_sec", fmt.Sprintf("must be between 0 and %d", MaxFirstTokenTimeoutSec))
	}
	return nil
}

func ValidatePatience(sec int32) error {
	if sec < 0 || sec > MaxPatienceSec {
		return gatewayErr("patience_sec", fmt.Sprintf("must be between 0 and %d", MaxPatienceSec))
	}
	return nil
}

func SinkableStrategy(strategy string) bool {
	return strategy != RouteStrategyRotate && strategy != RouteStrategyWeighted && strategy != RouteStrategyManual
}

const (
	MaxAccountConcurrency = 1000
	MaxAccountRPM         = 10000
)

// nil 使用默认配置，0 表示不限。
type AccountLimits struct {
	MaxConcurrency, MaxRPM *int32
}

func (l AccountLimits) Validate() error {
	if v := l.MaxConcurrency; v != nil && (*v < 0 || *v > MaxAccountConcurrency) {
		return gatewayErr("limits.max_concurrency", fmt.Sprintf("must be between 0 and %d", MaxAccountConcurrency))
	}
	if v := l.MaxRPM; v != nil && (*v < 0 || *v > MaxAccountRPM) {
		return gatewayErr("limits.max_rpm", fmt.Sprintf("must be between 0 and %d", MaxAccountRPM))
	}
	return nil
}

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

type PublishCandidate struct {
	Member            RouteMember
	ProviderFound     bool
	ProviderStatus    string
	ProviderAllowed   []string
	ProviderHasURL    *bool // nil 跳过 URL 校验以兼容旧构造
	EntryFound        bool
	EntryEnabled      bool
	EntryProtocols    []string
	ProviderPluginKey string
}

type PublishProblem struct {
	Index  int
	Reason string
}

func (p PublishProblem) Error() string {
	return fmt.Sprintf("%v: members[%d] %s", ErrRouteGroupNotPublishable, p.Index, p.Reason)
}

func (p PublishProblem) Unwrap() error { return ErrRouteGroupNotPublishable }

func ValidatePublish(status, strategy string, groupAllowed []string, cands []PublishCandidate) error {
	return ValidatePublishWithManual(status, strategy, "", groupAllowed, cands)
}

// manual 模式仅校验选中的 manual_member_ref，其余停用或异常成员不阻塞发布。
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

// manual 模式仅留选中成员并将 Strategy 编译为 order（保多账户切换且兼容旧 Gateway），DisplayStrategy 保留 manual 且禁内容路由。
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
