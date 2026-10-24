package connector

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
)

// 管理通道（plan-model-gateway-plugins.md §6.1.1）：每个 connector 声明管理能力的级别（Backend.CapabilityTiers）、管理客户端的
// "方法 + 路径"允许列表（Backend.ManagementEndpoints）与各项读取（Backend.Management）。管理客户端只发允许列表中的请求，
// 列表之外的请求在发出之前拒绝；上限、重定向与出站与推理相同（同一个 HTTP 客户端）。

// 管理请求的上限（plan §6.1.1）。
const (
	// ManagementTimeout 是一次管理请求的上限（Host 另有同样的总上限）。
	ManagementTimeout = 10 * time.Second
	// MaxManagementBody 是管理响应正文最多读取的字节数；更大的响应视为 upstream_http。
	MaxManagementBody = 8 << 20
)

// ErrEndpointNotAllowed 表示请求不在 connector 的管理允许列表中（没有发出）。
var ErrEndpointNotAllowed = errors.New("management endpoint not in the connector allowlist")

// Endpoint 是管理允许列表中的一项：方法与路径逐字相同（路径以 / 开头，接在后端地址之后，不含查询串）。
type Endpoint struct {
	Method string
	Path   string
}

// ManagementOps 是一个后端的管理读取（插件按 ManagementTarget 调用，函数为 nil 时该项不支持）。实现只经 ManagementClient
// 访问后端，把响应投影到 modelgateway 的固定类型。
type ManagementOps struct {
	Quota   func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendQuota, error)
	Usage   func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget, r modelgateway.UsageRange) (modelgateway.BackendUsage, error)
	Pricing func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendPricing, error)
	// ProbeScope 读取管理凭据所属的后端身份（级别探测，PR E.3）；只有提供 self 级别的后端实现。
	ProbeScope func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget) (modelgateway.ScopeIdentity, error)
	// Routes 读取调用者可用的分组与模型（routes.read）。
	Routes func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendRoutes, error)
	// UserQuota 在 self 级别读取后端用户的钱包额度（modelgateway.UserQuotaPlugin）。
	UserQuota func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendQuota, error)
}

// ManagementClient 是管理请求的 HTTP 客户端：只发允许列表中的请求，10 秒、8 MiB、不跟随重定向；后端错误只按状态码分类，错误正文
// 不读取、不进入错误。它不保存请求之间的状态，也不持有凭据。
type ManagementClient struct {
	http   *http.Client
	allow  []Endpoint
	agent  string
	locked []string
	clock  func() time.Time
}

// ManagementRequest 是一次管理请求。Header 只放认证头（由读取实现按后端要求写入），其他请求头由客户端统一设置。
type ManagementRequest struct {
	Method string
	Path   string
	Query  url.Values
	Header http.Header
}

// ManagementResponse 是一次成功（2xx）的管理响应：状态、响应头与正文（最多 MaxManagementBody 字节）。
type ManagementResponse struct {
	Status int
	Header http.Header
	Body   []byte
}

// Allowed 判定请求是否在允许列表中。
func (c *ManagementClient) Allowed(method, path string) bool {
	return slices.Contains(c.allow, Endpoint{Method: method, Path: path})
}

// Now 是客户端时钟的当前时间（UTC）。
func (c *ManagementClient) Now() time.Time { return c.clock().UTC() }

// Endpoints 返回允许列表（测试断言 fixture 收到的每个管理请求都在其中）。
func (c *ManagementClient) Endpoints() []Endpoint { return slices.Clone(c.allow) }

// Do 发出一次管理请求。不在允许列表中时不发请求，返回 internal（包装 ErrEndpointNotAllowed）。非 2xx 按 ClassifyManagementStatus
// 分类；3xx（不跟随重定向）为 upstream_http；正文超过上限为 upstream_http。错误不含地址、正文与凭据。
func (c *ManagementClient) Do(ctx context.Context, base *url.URL, req ManagementRequest) (ManagementResponse, error) {
	if !c.Allowed(req.Method, req.Path) {
		return ManagementResponse{}, modelgateway.NewError(modelgateway.ErrorInternal, 0, ErrEndpointNotAllowed)
	}
	target, ok := managementURL(base, req.Path, req.Query)
	if !ok {
		return ManagementResponse{}, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	ctx, cancel := context.WithTimeout(ctx, ManagementTimeout)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, req.Method, target.String(), nil)
	if err != nil {
		return ManagementResponse{}, modelgateway.NewError(modelgateway.ErrorInternal, 0, nil)
	}
	for k, v := range req.Header {
		r.Header[http.CanonicalHeaderKey(k)] = slices.Clone(v)
	}
	r.Header.Set("Accept", "application/json")
	r.Header.Set("User-Agent", c.agent)
	res, err := c.http.Do(r)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return ManagementResponse{}, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, 0, context.DeadlineExceeded)
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return ManagementResponse{}, modelgateway.NewError(modelgateway.ErrorClientAborted, 0, context.Canceled)
		}
		// not wrapped: a *url.Error names the backend's address
		return ManagementResponse{}, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, 0, nil)
	}
	defer func() { _ = res.Body.Close() }()
	if class := ClassifyManagementStatus(res.StatusCode); class != "" {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
		return ManagementResponse{Status: res.StatusCode}, modelgateway.NewError(class, res.StatusCode, nil)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, MaxManagementBody+1))
	switch {
	case err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		return ManagementResponse{}, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, res.StatusCode, context.DeadlineExceeded)
	case err != nil:
		return ManagementResponse{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.StatusCode, nil)
	case len(body) > MaxManagementBody:
		return ManagementResponse{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.StatusCode, nil)
	}
	return ManagementResponse{Status: res.StatusCode, Header: res.Header, Body: body}, nil
}

// ClassifyManagementStatus 只按状态码分类管理请求的失败（2xx 返回 ""）：401 / 403 为 management_forbidden（Host 随即熔断），
// 404 / 405 为 unsupported（后端没有这个端点或该模式不提供），409 / 412 / 423 / 428 为 backend_precondition，429 为
// rate_limited，其他 4xx 为 bad_request，3xx（不跟随重定向）与 5xx 为 upstream_http。
func ClassifyManagementStatus(status int) modelgateway.ErrorClass {
	switch {
	case status >= 200 && status < 300:
		return ""
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return modelgateway.ErrorManagementForbidden
	case status == http.StatusNotFound, status == http.StatusMethodNotAllowed:
		return modelgateway.ErrorUnsupported
	case status == http.StatusConflict, status == http.StatusPreconditionFailed, status == http.StatusLocked,
		status == http.StatusPreconditionRequired:
		return modelgateway.ErrorBackendPrecondition
	case status == http.StatusTooManyRequests:
		return modelgateway.ErrorRateLimited
	case status >= 400 && status < 500:
		return modelgateway.ErrorBadRequest
	default:
		return modelgateway.ErrorUpstreamHTTP
	}
}

// managementURL joins path and query under base. Management APIs live at the backend's root, so a base that
// ends in /v1 (the form inference addresses are usually configured with) drops it; any other path prefix (a
// reverse-proxy subpath) is kept. path must start with / and carry no "." or ".." segment.
func managementURL(base *url.URL, path string, query url.Values) (*url.URL, bool) {
	if base == nil || (base.Scheme != "https" && base.Scheme != "http") || base.Host == "" || !strings.HasPrefix(path, "/") {
		return nil, false
	}
	for _, seg := range strings.Split(path, "/") {
		if seg == "." || seg == ".." {
			return nil, false
		}
	}
	u := *base
	prefix := strings.TrimSuffix(base.Path, "/")
	prefix = strings.TrimSuffix(prefix, "/v1")
	u.Path = prefix + path
	u.RawPath, u.Fragment, u.User = "", "", nil
	u.RawQuery = query.Encode()
	return &u, true
}

// Meta 返回一次读取的公共字段：来源、读取时间与后端版本；版本与锁定版本不同（或读不到）时带 version_mismatch 警告（D7）。
func (c *ManagementClient) Meta(observedVersion string) modelgateway.ReportMeta {
	v := modelgateway.CleanVersion(observedVersion)
	m := modelgateway.ReportMeta{Source: modelgateway.SourceBackendReported, ObservedAt: c.clock().UTC(), BackendVersion: v}
	if !VersionMatches(v, c.locked) {
		m.Warnings = []string{modelgateway.WarningVersionMismatch}
	}
	return m
}

// VersionMatches 判定后端报告的版本是否是锁定版本之一（忽略前缀 v 与大小写）；读不到版本时为 false。
func VersionMatches(observed string, locked []string) bool {
	norm := func(v string) string { return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(v)), "v") }
	o := norm(observed)
	if o == "" {
		return false
	}
	for _, l := range locked {
		if norm(l) == o {
			return true
		}
	}
	return false
}

// WriteAllowed 是写操作的版本门（D7）：只有后端报告锁定版本时允许写；读不到版本或版本不同时拒绝（backend_precondition）。
func WriteAllowed(observed string, locked []string) error {
	if VersionMatches(observed, locked) {
		return nil
	}
	return modelgateway.NewError(modelgateway.ErrorBackendPrecondition, 0, fmt.Errorf("backend version %q is not a locked version", modelgateway.CleanVersion(observed)))
}

// BearerHeader 是只含 Authorization: Bearer 的请求头。
func BearerHeader(cred modelgateway.Credential) http.Header {
	h := http.Header{}
	if cred.Value != "" {
		h.Set("Authorization", "Bearer "+cred.Value)
	}
	return h
}

var (
	_ modelgateway.ManagementPlugin = (*Connector)(nil)
	_ modelgateway.ScopeProbePlugin = (*Connector)(nil)
	_ modelgateway.RoutesPlugin     = (*Connector)(nil)
	_ modelgateway.UserQuotaPlugin  = (*Connector)(nil)
)

// managementTarget checks that the Host resolved the target at the tier the manifest gives the capability
// (a capability the backend does not offer, or a target at another tier, is unsupported) and that it carries
// a credential and an address.
func (c *Connector) managementTarget(capability string, t modelgateway.ManagementTarget) error {
	tier, ok := c.backend.CapabilityTiers[capability]
	switch {
	case !ok || tier != t.Tier:
		return modelgateway.ErrUnsupported
	case t.BaseURL == nil:
		return modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	case t.Credential.Value == "":
		return modelgateway.NewError(modelgateway.ErrorManagementNotConfigured, 0, nil)
	}
	return nil
}

// ReadQuota 见 modelgateway.ManagementPlugin。
func (c *Connector) ReadQuota(ctx context.Context, t modelgateway.ManagementTarget) (modelgateway.BackendQuota, error) {
	if c.backend.Management.Quota == nil {
		return modelgateway.BackendQuota{}, modelgateway.ErrUnsupported
	}
	if err := c.managementTarget(modelgateway.CapabilityQuotaRead, t); err != nil {
		return modelgateway.BackendQuota{}, err
	}
	return c.backend.Management.Quota(ctx, c.mgmt, t)
}

// ReadUsage 见 modelgateway.ManagementPlugin。
func (c *Connector) ReadUsage(ctx context.Context, t modelgateway.ManagementTarget, r modelgateway.UsageRange) (modelgateway.BackendUsage, error) {
	if c.backend.Management.Usage == nil {
		return modelgateway.BackendUsage{}, modelgateway.ErrUnsupported
	}
	if err := c.managementTarget(modelgateway.CapabilityUsageRead, t); err != nil {
		return modelgateway.BackendUsage{}, err
	}
	return c.backend.Management.Usage(ctx, c.mgmt, t, r)
}

// ReadPricing 见 modelgateway.ManagementPlugin。
func (c *Connector) ReadPricing(ctx context.Context, t modelgateway.ManagementTarget) (modelgateway.BackendPricing, error) {
	if c.backend.Management.Pricing == nil {
		return modelgateway.BackendPricing{}, modelgateway.ErrUnsupported
	}
	if err := c.managementTarget(modelgateway.CapabilityPricingRead, t); err != nil {
		return modelgateway.BackendPricing{}, err
	}
	return c.backend.Management.Pricing(ctx, c.mgmt, t)
}

// ManagementEndpoints 返回 connector 的管理允许列表（测试与文档用）。
func (c *Connector) ManagementEndpoints() []Endpoint { return c.mgmt.Endpoints() }

// OffersTier 判定后端是否有能力需要级别 tier（manifest 的 capability_tiers 中出现）。
func (c *Connector) OffersTier(tier modelgateway.ManagementTier) bool {
	for _, t := range c.backend.CapabilityTiers {
		if t == tier {
			return true
		}
	}
	return false
}

// ProbeScope 见 modelgateway.ScopeProbePlugin：只对后端提供的 self / dedicated 级别探测（inference 级别不需要探测）；没有实现探测的
// 后端为 unsupported。
func (c *Connector) ProbeScope(ctx context.Context, t modelgateway.ManagementTarget) (modelgateway.ScopeIdentity, error) {
	switch {
	case c.backend.Management.ProbeScope == nil || t.Tier == modelgateway.TierInference || !c.OffersTier(t.Tier):
		return modelgateway.ScopeIdentity{}, modelgateway.ErrUnsupported
	case t.BaseURL == nil:
		return modelgateway.ScopeIdentity{}, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	case t.Credential.Value == "":
		return modelgateway.ScopeIdentity{}, modelgateway.NewError(modelgateway.ErrorManagementNotConfigured, 0, nil)
	}
	return c.backend.Management.ProbeScope(ctx, c.mgmt, t)
}

// ReadRoutes 见 modelgateway.RoutesPlugin。
func (c *Connector) ReadRoutes(ctx context.Context, t modelgateway.ManagementTarget) (modelgateway.BackendRoutes, error) {
	if c.backend.Management.Routes == nil {
		return modelgateway.BackendRoutes{}, modelgateway.ErrUnsupported
	}
	if err := c.managementTarget(modelgateway.CapabilityRoutesRead, t); err != nil {
		return modelgateway.BackendRoutes{}, err
	}
	return c.backend.Management.Routes(ctx, c.mgmt, t)
}

// ReadUserQuota 见 modelgateway.UserQuotaPlugin：只在 self 级别（后端提供该级别时）读取。
func (c *Connector) ReadUserQuota(ctx context.Context, t modelgateway.ManagementTarget) (modelgateway.BackendQuota, error) {
	switch {
	case c.backend.Management.UserQuota == nil || t.Tier != modelgateway.TierSelf || !c.OffersTier(t.Tier):
		return modelgateway.BackendQuota{}, modelgateway.ErrUnsupported
	case t.BaseURL == nil:
		return modelgateway.BackendQuota{}, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	case t.Credential.Value == "":
		return modelgateway.BackendQuota{}, modelgateway.NewError(modelgateway.ErrorManagementNotConfigured, 0, nil)
	}
	return c.backend.Management.UserQuota(ctx, c.mgmt, t)
}
