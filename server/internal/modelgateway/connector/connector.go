package connector

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

// 关联头仅含不透明请求/尝试 ID（不含正文派生内容），供结果未知时按后端日志对账。
const (
	HeaderRequestID = "X-OpenGent-Request-Id"
	HeaderAttemptID = "X-OpenGent-Attempt-Id"
)

// 凭据用途与 domain.SecretPurposeBackend* 一致；推理与管理凭据严格隔离，禁止互用。
const (
	PurposeBackendInference  = "backend_inference"
	PurposeBackendManagement = "backend_management"
)

type Backend struct {
	PluginKey            string
	Version              string
	BackendVersions      []string
	Protocols            []wire.Protocol
	Capabilities         []string
	OptionalCapabilities []string
	// 推理凭据头由后端协议固定，不由管理员选择。
	AuthHeader      string
	CapabilityTiers map[string]modelgateway.ManagementTier
	// 管理请求“方法+路径”白名单，列表外请求在发出前拒绝。
	ManagementEndpoints []Endpoint
	AuthFailures        AuthFailureLimit
	Management          ManagementOps
	CompatibilityRef    string
	TraceHeader         string
}

type Options struct {
	// 不可设 Client.Timeout（长流式回复由 ctx 控制期限）；默认客户端不跟随重定向。
	Client              *http.Client
	Clock               clock.Clock
	Logger              *slog.Logger
	ProbeTimeout        time.Duration
	AuthFailureCooldown time.Duration
}

// 跨请求仅保存管理认证失败计数与凭据摘要，绝不持有明文凭据。
type Connector struct {
	backend Backend
	data    *native.Plugin
	mgmt    *ManagementClient
}

var (
	_ modelgateway.Plugin       = (*Connector)(nil)
	_ modelgateway.ModelsPlugin = (*Connector)(nil)
)

func New(b Backend, opt Options) *Connector {
	client := opt.Client
	if client == nil {
		client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	clk := opt.Clock
	if clk == nil {
		clk = clock.Real{}
	}
	agent := "opengent-model-gateway-connector/" + b.PluginKey + "/" + b.Version
	data := native.New(native.Options{
		Client: client, Clock: clk, Logger: opt.Logger, ProbeTimeout: opt.ProbeTimeout,
		UserAgent:      agent,
		RequestHeaders: correlation,
		TraceHeader:    b.TraceHeader,
	})
	mgmt := &ManagementClient{
		http: client, allow: slices.Clone(b.ManagementEndpoints), agent: agent, locked: slices.Clone(b.BackendVersions), clock: clk.Now,
		limit: b.AuthFailures,
	}
	if opt.AuthFailureCooldown > 0 {
		mgmt.limit.Cooldown = opt.AuthFailureCooldown
	}
	return &Connector{backend: b, data: data, mgmt: mgmt}
}

func correlation(req modelgateway.CallRequest) http.Header {
	h := http.Header{}
	if req.RequestID != "" {
		h.Set(HeaderRequestID, req.RequestID)
	}
	if req.AttemptID != "" {
		h.Set(HeaderAttemptID, req.AttemptID)
	}
	return h
}

func (c *Connector) Manifest() modelgateway.Manifest {
	b := c.backend
	caps := append([]string{modelgateway.CapabilityInference, modelgateway.CapabilityHealth}, b.Capabilities...)
	return modelgateway.Manifest{
		PluginKey: b.PluginKey, Version: b.Version, Kind: modelgateway.KindExternalConnector,
		ContractVersion: modelgateway.ContractVersion, ConnectionMode: modelgateway.ConnectionExternalService,
		Capabilities: caps, OptionalCapabilities: slices.Clone(b.OptionalCapabilities),
		CredentialPurposes: []string{PurposeBackendInference, PurposeBackendManagement},
		SupportedProtocols: slices.Clone(b.Protocols), BackendCompatibilityRef: b.CompatibilityRef,
		BackendVersions: slices.Clone(b.BackendVersions), CapabilityTiers: maps.Clone(b.CapabilityTiers),
	}
}

func (c *Connector) Call(ctx context.Context, req modelgateway.CallRequest, w http.ResponseWriter) (modelgateway.CallResult, error) {
	if !slices.Contains(c.backend.Protocols, req.Upstream.Protocol) {
		return modelgateway.CallResult{}, modelgateway.ErrUnsupported
	}
	req.Upstream = c.inference(req.Upstream)
	return c.data.Call(ctx, req, w)
}

func (c *Connector) ValidateConnection(ctx context.Context, up modelgateway.Upstream) error {
	return c.data.ValidateConnection(ctx, c.inference(up))
}

func (c *Connector) ListModels(ctx context.Context, up modelgateway.Upstream) ([]modelgateway.UpstreamModel, error) {
	return c.data.ListModels(ctx, c.inference(up))
}

func (c *Connector) Health(ctx context.Context, up modelgateway.Upstream) (modelgateway.Health, error) {
	return c.data.Health(ctx, c.inference(up))
}

func (c *Connector) inference(up modelgateway.Upstream) modelgateway.Upstream {
	up.Credential.Header = c.backend.AuthHeader
	if up.Protocol == "" && len(c.backend.Protocols) > 0 {
		up.Protocol = c.backend.Protocols[0]
	}
	return up
}
