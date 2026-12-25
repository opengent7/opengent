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

const (
	CapabilityInference             = "inference"
	CapabilityHealth                = "health"
	CapabilityModels                = "models"
	CapabilityAccountsRead          = "accounts.read"
	CapabilityOAuth                 = "oauth"
	CapabilityUsageRead             = "usage.read"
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

type Upstream struct {
	TenantID            string
	AccountID           string
	BaseURL             *url.URL
	Protocol            wire.Protocol
	Model               string
	Credential          Credential
	PathStyle           string
	ModelsURL           *url.URL
	UpstreamProvider    string
	CloudConfig         domain.UpstreamCloudConfig
	ExternalAccountRef  string
	TokenVersion        int64
	PlanType            string
	EffortRoundDown     bool
	OnCredentialRefresh func(ctx context.Context, updatedJSON []byte) `json:"-"`
}

type CallRequest struct {
	Upstream           Upstream
	Protocol           wire.Protocol
	Method             string
	Path               string
	Query              string
	Header             http.Header
	Body               []byte
	Meta               meter.RequestMeta
	RequestID          string
	AttemptID          string
	LoopGuard          bool
	StreamContinuation bool
	FirstTokenTimeout  time.Duration
	EchoUpstreamError  bool
	OnStreamEnded      func(responseID string) `json:"-"`
}

type CallResult struct {
	StatusCode            int
	Usage                 meter.Usage
	Complete              bool
	StreamFailed          bool
	UpstreamSSE           bool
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

type UpstreamModel struct {
	ID                 string          `json:"id"`
	DisplayName        string          `json:"display_name,omitempty"`
	ContextTokens      *int64          `json:"context_tokens,omitempty"`
	SupportedProtocols []wire.Protocol `json:"supported_protocols,omitempty"`
}

type ModelsPlugin interface {
	ListModels(ctx context.Context, up Upstream) ([]UpstreamModel, error)
}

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
