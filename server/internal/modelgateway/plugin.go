package modelgateway

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const ContractVersion = "og-model-gateway-plugin-v1"

type Kind string

const (
	KindNative            Kind = "native"
	KindExternalConnector Kind = "external_connector"
)

type ConnectionMode string

const (
	ConnectionBundled         ConnectionMode = "bundled"
	ConnectionExternalService ConnectionMode = "external_service"
)

// 未在 Capabilities 中声明的能力一律返回 ErrUnsupported，不得以空结果伪装成功。
const (
	CapabilityInference    = "inference"
	CapabilityHealth       = "health"
	CapabilityModels       = "models"
	CapabilityAccountsRead = "accounts.read"
	CapabilityOAuth        = "oauth"
	CapabilityUsageRead    = "usage.read"
	// 仅同协议直通自有内核声明；外部后端自行多账户调度，不得声明。
	CapabilityResponsesContinuation = "responses.continuation"
)

const (
	CapabilitySupported   = "supported"
	CapabilityUnsupported = "unsupported"
)

type Manifest struct {
	PluginKey               string                    `json:"plugin_key"`
	Version                 string                    `json:"version"`
	Kind                    Kind                      `json:"plugin_kind"`
	ContractVersion         string                    `json:"contract_version"`
	SHA256                  string                    `json:"sha256,omitempty"`
	ConnectionMode          ConnectionMode            `json:"connection_mode"`
	Capabilities            []string                  `json:"capabilities"`
	OptionalCapabilities    []string                  `json:"optional_capabilities,omitempty"`
	CredentialPurposes      []string                  `json:"credential_purposes"`
	SupportedProtocols      []wire.Protocol           `json:"supported_protocols"`
	BackendCompatibilityRef string                    `json:"backend_compatibility_ref,omitempty"`
	BackendVersions         []string                  `json:"backend_versions,omitempty"`
	CapabilityTiers         map[string]ManagementTier `json:"capability_tiers,omitempty"`
}

func (m Manifest) CapabilityStatus(capability string) string {
	for _, c := range m.Capabilities {
		if c == capability {
			return CapabilitySupported
		}
	}
	return CapabilityUnsupported
}

// 内存明文凭据；String/GoString/MarshalJSON 均输出脱敏占位符。
type Credential struct {
	Header           string
	Value            string
	BoundDestination string
	SecretID         string
	SecretUpdatedAt  time.Time
}

const redacted = "[REDACTED]"

func (Credential) String() string { return redacted }

func (Credential) GoString() string { return redacted }

func (Credential) LogValue() slog.Value { return slog.StringValue(redacted) }

func (Credential) MarshalJSON() ([]byte, error) { return []byte(`"` + redacted + `"`), nil }

// 由 Host 注入；插件不得自行查找配置或凭据。
type Upstream struct {
	TenantID           string
	AccountID          string
	BaseURL            *url.URL
	Protocol           wire.Protocol
	Model              string
	Credential         Credential
	PathStyle          string
	ModelsURL          *url.URL
	UpstreamProvider   string
	CloudConfig        domain.UpstreamCloudConfig
	ExternalAccountRef string
	TokenVersion       int64
	PlanType           string
	// 跨协议等距推理强度取舍：true 取较低，false 取较高；直通不改写。
	EffortRoundDown bool
	// Magpie 插件 OAuth 刷新后回写加密凭据的可选回调（仅运行时内存回调，严禁序列化）。
	OnCredentialRefresh func(ctx context.Context, updatedJSON []byte) `json:"-"`
}

type CallRequest struct {
	Upstream Upstream
	Protocol wire.Protocol
	Method   string
	Path     string
	Query    string
	Header   http.Header
	Body     []byte
	Meta     meter.RequestMeta
	// 不透明关联 ID：仅外部 connector 透传对账，自有内核不发往供应商。
	RequestID string
	AttemptID string
	LoopGuard bool
	// 仅跨协议流式路径同账户启用有界续写（最多 2 次），所有轮次 Token 汇总入账。
	StreamContinuation bool
	FirstTokenTimeout  time.Duration
	// D-129 双层开启时回传脱敏有界上游错误摘要，默认 false。
	EchoUpstreamError bool
}

type CallResult struct {
	StatusCode int
	// Complete=false 表示流在终结事件前结束（用量不完整）。
	Usage        meter.Usage
	Complete     bool
	StreamFailed bool
	// Wrote 表示已经向客户端写出了字节：此后 Host 不能再切换上游。
	Wrote                 bool
	FirstContentAt        time.Time
	BackendTraceID        string
	ObservedQuota         []domain.SubscriptionQuotaWindow
	ObservedCreditsActive *bool
}

type HealthStatus string

const (
	HealthOK          HealthStatus = "ok"
	HealthDegraded    HealthStatus = "degraded"
	HealthUnavailable HealthStatus = "unavailable"
)

type Health struct {
	Status    HealthStatus
	CheckedAt time.Time
}

const MaxUpstreamModels = 500

// UpstreamModel 仅含白名单公开元数据，丢弃 owned_by、价格与供应商扩展字段。
type UpstreamModel struct {
	ID                 string          `json:"id"`
	DisplayName        string          `json:"display_name,omitempty"`
	ContextTokens      *int64          `json:"context_tokens,omitempty"`
	SupportedProtocols []wire.Protocol `json:"supported_protocols,omitempty"`
}

type ModelsPlugin interface {
	ListModels(ctx context.Context, up Upstream) ([]UpstreamModel, error)
}

// 返回错误应为（或包装）*Error 且绝不含正文或凭据。
type Plugin interface {
	Manifest() Manifest
	ValidateConnection(ctx context.Context, up Upstream) error
	Health(ctx context.Context, up Upstream) (Health, error)
	Call(ctx context.Context, req CallRequest, w http.ResponseWriter) (CallResult, error)
}

type UsageReport struct {
	RequestID      string
	Protocol       wire.Protocol
	RequestedModel string
	Result         CallResult
}

type UsageSink interface {
	RecordUsage(ctx context.Context, report UsageReport) error
}
