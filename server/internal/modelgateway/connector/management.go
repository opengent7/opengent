package connector

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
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

// Endpoint 是管理允许列表中的一项：方法与路径逐字相同（路径以 / 开头，接在后端地址之后，不含查询串）。路径中的 `{id}` 段只匹配
// 1–19 位十进制数字（后端的数字资源 ID，如 Sub2API 的分组），不匹配其他内容。
type Endpoint struct {
	Method string
	Path   string
}

// IDSegment 是 Endpoint.Path 中匹配数字资源 ID 的段。
const IDSegment = "{id}"

func (e Endpoint) matches(method, path string) bool {
	if e.Method != method {
		return false
	}
	if !strings.Contains(e.Path, IDSegment) {
		return e.Path == path
	}
	want, got := strings.Split(e.Path, "/"), strings.Split(path, "/")
	if len(want) != len(got) {
		return false
	}
	for i, w := range want {
		if w == IDSegment {
			if !numericID(got[i]) {
				return false
			}
			continue
		}
		if w != got[i] {
			return false
		}
	}
	return true
}

func numericID(s string) bool {
	if s == "" || len(s) > 19 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// AuthFailureLimit 限制同一后端地址上连续被拒（401）的管理请求（plan §6.1.1 的熔断之外的地址级保护）：CLIProxyAPI 对同一客户端 IP
// 连续失败 5 次会封禁 30 分钟（AuthenticateManagementKey），计数只在成功或封禁过期后清零。Limit 为 0 时不限制。连续失败达到
// Limit-1 次后只允许此前没有失败过的凭据再试一次；达到 Limit 次后不再向该地址发管理请求，直到成功（不可能再发生）或 Gateway 重启。
// 在途的请求预先占用名额：没有失败记录时，已被接受过的凭据直接发送；其余请求（未确认的凭据，或地址已有失败）连同在途的一起计数，
// 名额只被在途请求占满时等待它们结束（随 ctx 取消），所以并发请求也不会让失败次数越过 Limit。只在本进程内存中，按地址（主机与端口）计算。
type AuthFailureLimit struct {
	Limit int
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
	// Accounts 读取后端的上游账户 / 渠道（accounts.read）。
	Accounts func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendAccounts, error)
	// Requests 读取按请求对账的请求明细（usage.reconcile），用于它与 usage.read 级别不同的后端（modelgateway.RequestsPlugin）。
	Requests func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget, r modelgateway.UsageRange) (modelgateway.BackendRequests, error)
	// Reconcile 读取对账报告的后端请求记录（usage.reconcile，PR E.6）：范围内的全部记录，分页到 modelgateway.MaxReconcileRequests 条。
	Reconcile func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget, r modelgateway.ReconcileRange) (modelgateway.BackendRequests, error)
	// CurrentToken / IssueToken / RevokeToken 是托管轮换推理 Key 的三步（tokens.issue，PR E.7，modelgateway.TokenIssuerPlugin）。
	CurrentToken func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget, current modelgateway.Credential) (modelgateway.BackendTokenRef, error)
	IssueToken   func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget, name string, like modelgateway.BackendTokenRef, record func(modelgateway.BackendTokenRef) error) (modelgateway.BackendTokenRef, modelgateway.Credential, error)
	RevokeToken  func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget, ref modelgateway.BackendTokenRef) error
}

// ManagementClient 是管理请求的 HTTP 客户端：只发允许列表中的请求，10 秒、8 MiB、不跟随重定向；后端错误只按状态码分类，错误正文
// 不读取、不进入错误。它不持有凭据；请求之间只保存按地址的连续认证失败计数（AuthFailureLimit，只有凭据摘要）。
type ManagementClient struct {
	http   *http.Client
	allow  []Endpoint
	agent  string
	locked []string
	clock  func() time.Time
	limit  AuthFailureLimit
	mu     sync.Mutex
	// failures maps a backend address (host:port) to its consecutive rejected requests.
	failures map[string]*hostFailures
}

type hostFailures struct {
	count int
	// inflight is the requests sent under a reservation and not yet answered; changed is closed when one ends.
	inflight int
	changed  chan struct{}
	// digests failed since the count was last cleared; accepted ones were accepted since their last failure.
	digests  map[string]struct{}
	accepted map[string]struct{}
}

// authOutcome is what a management response says about its credential.
type authOutcome int

const (
	authUnknown authOutcome = iota
	authRejected
	authAccepted
)

// ErrAuthFailureLimit 表示同一后端地址连续被拒的管理请求达到上限（AuthFailureLimit），请求没有发出。
var ErrAuthFailureLimit = errors.New("management requests to this backend address are paused after repeated rejected credentials")

// ManagementRequest 是一次管理请求。Header 只放认证头与写操作的前置条件（If-Match，由实现按后端要求写入），其他请求头由客户端统一
// 设置。Body 是写操作的 JSON 正文（不记录、不进入错误）；为 nil 时不带正文。
type ManagementRequest struct {
	Method string
	Path   string
	Query  url.Values
	Header http.Header
	Body   []byte
}

// ManagementResponse 是一次成功（2xx）的管理响应：状态、响应头与正文（最多 MaxManagementBody 字节）。
type ManagementResponse struct {
	Status int
	Header http.Header
	Body   []byte
}

// Allowed 判定请求是否在允许列表中。
func (c *ManagementClient) Allowed(method, path string) bool {
	return slices.ContainsFunc(c.allow, func(e Endpoint) bool { return e.matches(method, path) })
}

// authDigest is a digest of the request's credential headers (empty without any).
func authDigest(h http.Header) string {
	var parts []string
	for _, k := range []string{"Authorization", "X-Management-Key", "X-Api-Key"} {
		if v := h.Get(k); v != "" {
			parts = append(parts, k+"\x00"+v)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:16])
}

// admit waits until a request with credential digest d may be sent to address (AuthFailureLimit) and reports
// whether it holds a reservation (settle releases it). Paused is ErrAuthFailureLimit; a wait ends with ctx.
func (c *ManagementClient) admit(ctx context.Context, address, d string) (bool, error) {
	if c.limit.Limit <= 0 {
		return false, nil
	}
	for {
		c.mu.Lock()
		if c.failures == nil || (c.failures[address] == nil && len(c.failures) >= 4096) {
			for _, f := range c.failures {
				close(f.changed) // waiters retry on the new table
			}
			c.failures = map[string]*hostFailures{}
		}
		f := c.failures[address]
		if f == nil {
			f = &hostFailures{changed: make(chan struct{}), digests: map[string]struct{}{}, accepted: map[string]struct{}{}}
			c.failures[address] = f
		}
		_, failedBefore := f.digests[d]
		_, accepted := f.accepted[d]
		switch used := f.count + f.inflight; {
		case f.count >= c.limit.Limit, f.count >= c.limit.Limit-1 && failedBefore:
			c.mu.Unlock()
			return false, ErrAuthFailureLimit
		case f.count == 0 && accepted:
			c.mu.Unlock()
			return false, nil
		case used < c.limit.Limit-1, used < c.limit.Limit && !failedBefore:
			f.inflight++
			c.mu.Unlock()
			return true, nil
		}
		changed := f.changed
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-changed:
		}
	}
}

// settle records a request's outcome on address (a rejection counts, an acceptance clears the count) and
// releases its reservation.
func (c *ManagementClient) settle(address, d string, reserved bool, outcome authOutcome) {
	if c.limit.Limit <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	f := c.failures[address]
	if f == nil {
		return // the table was reset meanwhile
	}
	switch outcome {
	case authRejected:
		f.count++
		f.digests[d] = struct{}{}
		delete(f.accepted, d)
	case authAccepted:
		f.count = 0
		clear(f.digests)
		if len(f.accepted) >= 64 {
			clear(f.accepted)
		}
		f.accepted[d] = struct{}{}
	}
	if reserved {
		f.inflight--
	}
	close(f.changed)
	f.changed = make(chan struct{})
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
	address, digest := strings.ToLower(target.Host), authDigest(req.Header)
	outcome := authUnknown
	if digest != "" {
		reserved, err := c.admit(ctx, address, digest)
		switch {
		case errors.Is(err, ErrAuthFailureLimit):
			return ManagementResponse{}, modelgateway.NewError(modelgateway.ErrorManagementForbidden, 0, ErrAuthFailureLimit)
		case errors.Is(err, context.DeadlineExceeded):
			return ManagementResponse{}, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, 0, context.DeadlineExceeded)
		case err != nil:
			return ManagementResponse{}, modelgateway.NewError(modelgateway.ErrorClientAborted, 0, context.Canceled)
		}
		defer func() { c.settle(address, digest, reserved, outcome) }()
	}
	var payload io.Reader
	if req.Body != nil {
		payload = bytes.NewReader(req.Body)
	}
	r, err := http.NewRequestWithContext(ctx, req.Method, target.String(), payload)
	if err != nil {
		return ManagementResponse{}, modelgateway.NewError(modelgateway.ErrorInternal, 0, nil)
	}
	for k, v := range req.Header {
		r.Header[http.CanonicalHeaderKey(k)] = slices.Clone(v)
	}
	if req.Body != nil {
		r.Header.Set("Content-Type", "application/json")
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
	switch {
	case res.StatusCode == http.StatusUnauthorized:
		outcome = authRejected
	case res.StatusCode >= 200 && res.StatusCode < 300:
		// only an accepted credential clears the count (as CLIProxyAPI does); a 403 (remote management off, a
		// banned address, a missing scope) or any other status leaves it
		outcome = authAccepted
	}
	if class := ClassifyManagementStatus(res.StatusCode); class != "" {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
		return ManagementResponse{Status: res.StatusCode}, modelgateway.NewError(class, res.StatusCode, nil)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, MaxManagementBody+1))
	switch {
	case err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		return ManagementResponse{}, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, res.StatusCode, context.DeadlineExceeded)
	case err != nil && errors.Is(ctx.Err(), context.Canceled):
		return ManagementResponse{}, modelgateway.NewError(modelgateway.ErrorClientAborted, res.StatusCode, context.Canceled)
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

// ErrVersionMismatch 表示后端报告的版本不是锁定版本（或读不到），写操作被版本门拒绝（D7）。
var ErrVersionMismatch = errors.New("backend version is not a locked version")

// WriteAllowed 是写操作的版本门（D7）：只有后端报告锁定版本时允许写；读不到版本或版本不同时拒绝（backend_precondition，包装
// ErrVersionMismatch）。
func WriteAllowed(observed string, locked []string) error {
	if VersionMatches(observed, locked) {
		return nil
	}
	return modelgateway.NewError(modelgateway.ErrorBackendPrecondition, 0, fmt.Errorf("%w: %q", ErrVersionMismatch, modelgateway.CleanVersion(observed)))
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
	_ modelgateway.ManagementPlugin  = (*Connector)(nil)
	_ modelgateway.ScopeProbePlugin  = (*Connector)(nil)
	_ modelgateway.RoutesPlugin      = (*Connector)(nil)
	_ modelgateway.UserQuotaPlugin   = (*Connector)(nil)
	_ modelgateway.AccountsPlugin    = (*Connector)(nil)
	_ modelgateway.RequestsPlugin    = (*Connector)(nil)
	_ modelgateway.ReconcilePlugin   = (*Connector)(nil)
	_ modelgateway.TokenIssuerPlugin = (*Connector)(nil)
)

// managementTarget checks that the Host resolved the target at the tier the manifest gives the capability
// (a capability the backend does not offer, or a target at another tier, is unsupported) and that it carries
// a credential and an address.
func (c *Connector) managementTarget(capability string, t modelgateway.ManagementTarget) error {
	tier, ok := c.backend.CapabilityTiers[capability]
	switch {
	case !ok || !t.Covers(tier) || (t.Tier != tier && !c.OffersTier(t.Tier)):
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

// ListAccounts 见 modelgateway.AccountsPlugin。
func (c *Connector) ListAccounts(ctx context.Context, t modelgateway.ManagementTarget) (modelgateway.BackendAccounts, error) {
	if c.backend.Management.Accounts == nil {
		return modelgateway.BackendAccounts{}, modelgateway.ErrUnsupported
	}
	if err := c.managementTarget(modelgateway.CapabilityAccountsRead, t); err != nil {
		return modelgateway.BackendAccounts{}, err
	}
	return c.backend.Management.Accounts(ctx, c.mgmt, t)
}

// ReadRequests 见 modelgateway.RequestsPlugin。
func (c *Connector) ReadRequests(ctx context.Context, t modelgateway.ManagementTarget, r modelgateway.UsageRange) (modelgateway.BackendRequests, error) {
	if c.backend.Management.Requests == nil {
		return modelgateway.BackendRequests{}, modelgateway.ErrUnsupported
	}
	if err := c.managementTarget(modelgateway.CapabilityUsageReconcile, t); err != nil {
		return modelgateway.BackendRequests{}, err
	}
	return c.backend.Management.Requests(ctx, c.mgmt, t, r)
}

// ReadReconciliation 见 modelgateway.ReconcilePlugin。
func (c *Connector) ReadReconciliation(ctx context.Context, t modelgateway.ManagementTarget, r modelgateway.ReconcileRange) (modelgateway.BackendRequests, error) {
	if c.backend.Management.Reconcile == nil {
		return modelgateway.BackendRequests{}, modelgateway.ErrUnsupported
	}
	if err := c.managementTarget(modelgateway.CapabilityUsageReconcile, t); err != nil {
		return modelgateway.BackendRequests{}, err
	}
	if !r.Since.Before(r.Until) {
		return modelgateway.BackendRequests{}, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	return c.backend.Management.Reconcile(ctx, c.mgmt, t, r)
}

// tokenTarget checks a token-issuance target: tokens.issue at its manifest tier, an address, a credential and the
// key salt (the connection ID).
func (c *Connector) tokenTarget(t modelgateway.ManagementTarget) error {
	if err := c.managementTarget(modelgateway.CapabilityTokensIssue, t); err != nil {
		return err
	}
	if t.KeySalt == "" {
		return modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	return nil
}

// CurrentToken 见 modelgateway.TokenIssuerPlugin。
func (c *Connector) CurrentToken(ctx context.Context, t modelgateway.ManagementTarget, current modelgateway.Credential) (modelgateway.BackendTokenRef, error) {
	if c.backend.Management.CurrentToken == nil {
		return modelgateway.BackendTokenRef{}, modelgateway.ErrUnsupported
	}
	if err := c.tokenTarget(t); err != nil {
		return modelgateway.BackendTokenRef{}, err
	}
	if current.Value == "" {
		return modelgateway.BackendTokenRef{}, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	return c.backend.Management.CurrentToken(ctx, c.mgmt, t, current)
}

// IssueToken 见 modelgateway.TokenIssuerPlugin。
func (c *Connector) IssueToken(ctx context.Context, t modelgateway.ManagementTarget, name string, like modelgateway.BackendTokenRef, record func(modelgateway.BackendTokenRef) error) (modelgateway.BackendTokenRef, modelgateway.Credential, error) {
	if c.backend.Management.IssueToken == nil {
		return modelgateway.BackendTokenRef{}, modelgateway.Credential{}, modelgateway.ErrUnsupported
	}
	if err := c.tokenTarget(t); err != nil {
		return modelgateway.BackendTokenRef{}, modelgateway.Credential{}, err
	}
	if name == "" || record == nil {
		return modelgateway.BackendTokenRef{}, modelgateway.Credential{}, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	ref, cred, err := c.backend.Management.IssueToken(ctx, c.mgmt, t, name, like, record)
	if err != nil {
		return ref, modelgateway.Credential{}, err
	}
	cred.Header = c.backend.AuthHeader
	return ref, cred, nil
}

// RevokeToken 见 modelgateway.TokenIssuerPlugin。
func (c *Connector) RevokeToken(ctx context.Context, t modelgateway.ManagementTarget, ref modelgateway.BackendTokenRef) error {
	if c.backend.Management.RevokeToken == nil {
		return modelgateway.ErrUnsupported
	}
	if err := c.tokenTarget(t); err != nil {
		return err
	}
	if ref.ExternalID == "" && ref.KeyHash == "" && ref.Name == "" {
		return modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	return c.backend.Management.RevokeToken(ctx, c.mgmt, t, ref)
}

// AllowedEndpoint 判定 method + path 是否在 connector 的管理允许列表中（测试断言永远不可达的端点不在其中）。
func (c *Connector) AllowedEndpoint(method, path string) bool { return c.mgmt.Allowed(method, path) }
