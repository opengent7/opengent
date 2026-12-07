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

const (
	ManagementTimeout = 10 * time.Second
	MaxManagementBody = 8 << 20
)

var ErrEndpointNotAllowed = errors.New("management endpoint not in the connector allowlist")

// 方法与路径精确匹配（不含查询串）；`{id}` 段仅匹配 1–19 位十进制数字。
type Endpoint struct {
	Method string
	Path   string
}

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

// 限制同 host:port 连续 401 次数防上游封禁 IP：达 Limit-1 后仅放行新凭据，达 Limit 暂停至重启或 Cooldown（仅清本地计数）。
// 发送前占名额（含在途），收到状态码即记账释放，保证并发不越界。
type AuthFailureLimit struct {
	Limit    int
	Cooldown time.Duration
}

// 与 CLIProxyAPI IP 封禁时长一致。
const (
	DefaultAuthFailureCooldown = 30 * time.Minute
	defaultMaxBreakerEntries   = 4096
)

type breakerTenantKey struct{}

// WithTenant 将 ManagementClient 的认证失败熔断表限定到指定租户，防止跨租户地址洪泛驱逐或重置其他租户的熔断状态。
func WithTenant(ctx context.Context, tenantID string) context.Context {
	return context.WithValue(ctx, breakerTenantKey{}, tenantID)
}

func breakerTenant(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(breakerTenantKey{}).(string); ok {
		return v
	}
	return ""
}

type ManagementOps struct {
	Quota        func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendQuota, error)
	Usage        func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget, r modelgateway.UsageRange) (modelgateway.BackendUsage, error)
	Pricing      func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendPricing, error)
	ProbeScope   func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget) (modelgateway.ScopeIdentity, error)
	Routes       func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendRoutes, error)
	UserQuota    func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendQuota, error)
	Accounts     func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendAccounts, error)
	Requests     func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget, r modelgateway.UsageRange) (modelgateway.BackendRequests, error)
	Reconcile    func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget, r modelgateway.ReconcileRange) (modelgateway.BackendRequests, error)
	CurrentToken func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget, current modelgateway.Credential) (modelgateway.BackendTokenRef, error)
	IssueToken   func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget, name string, like modelgateway.BackendTokenRef, record func(modelgateway.BackendTokenRef) error) (modelgateway.BackendTokenRef, modelgateway.Credential, error)
	RevokeToken  func(ctx context.Context, c *ManagementClient, t modelgateway.ManagementTarget, ref modelgateway.BackendTokenRef) error
}

// 仅发白名单请求、不跟随重定向、不读取/包装错误体，跨请求仅存按租户与地址隔离的失败计数与凭据摘要。
type ManagementClient struct {
	http       *http.Client
	allow      []Endpoint
	agent      string
	locked     []string
	clock      func() time.Time
	limit      AuthFailureLimit
	maxEntries int
	mu         sync.Mutex
	// tenant -> address -> *hostFailures
	failures map[string]map[string]*hostFailures
}

type hostFailures struct {
	count int
	last  time.Time
	// changed 在有在途请求结束时 close 以广播唤醒等待者。
	inflight int
	changed  chan struct{}
	digests  map[string]struct{}
}

type authOutcome int

const (
	authUnknown authOutcome = iota
	authRejected
	authAccepted
)

var ErrAuthFailureLimit = errors.New("management requests to this backend address are paused after repeated rejected credentials")

// Header 仅放认证头与前置条件（如 If-Match）；Body 为写操作 JSON，不记录、不进入错误。
type ManagementRequest struct {
	Method string
	Path   string
	Query  url.Values
	Header http.Header
	Body   []byte
}

type ManagementResponse struct {
	Status int
	Header http.Header
	Body   []byte
}

func (c *ManagementClient) Allowed(method, path string) bool {
	return slices.ContainsFunc(c.allow, func(e Endpoint) bool { return e.matches(method, path) })
}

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

func (c *ManagementClient) maxBreakerEntries() int {
	if c.maxEntries > 0 {
		return c.maxEntries
	}
	return defaultMaxBreakerEntries
}

func (c *ManagementClient) hasActiveFailuresLocked(e *hostFailures, now time.Time) bool {
	if e.count <= 0 {
		return false
	}
	if c.limit.Cooldown > 0 && e.count >= c.limit.Limit-1 && !now.Before(e.last.Add(c.limit.Cooldown)) {
		return false
	}
	return true
}

func (c *ManagementClient) pruneBucketLocked(bucket map[string]*hostFailures) map[string]*hostFailures {
	capPerTenant := c.maxBreakerEntries()
	now := c.clock()
	// 先清理本租户健康或冷却已过期的空闲条目，保留有在途请求及活跃失败计数的条目；绝不触碰其他租户。
	kept := make(map[string]*hostFailures, min(len(bucket), capPerTenant))
	for a, e := range bucket {
		if e.inflight > 0 || c.hasActiveFailuresLocked(e, now) {
			kept[a] = e
		}
	}
	if len(kept) < capPerTenant {
		return kept
	}
	// 本租户自身活跃失败条目已满上限：仅重置本租户空闲条目控内存，仍严格保留所有在途请求条目。
	inflightOnly := make(map[string]*hostFailures)
	for a, e := range kept {
		if e.inflight > 0 {
			inflightOnly[a] = e
		}
	}
	return inflightOnly
}

func (c *ManagementClient) admit(ctx context.Context, address, d string) (*hostFailures, error) {
	if c.limit.Limit <= 0 {
		return nil, nil
	}
	tenant := breakerTenant(ctx)
	for {
		c.mu.Lock()
		bucket := c.failures[tenant]
		f := bucket[address]
		if f == nil {
			if len(bucket) >= c.maxBreakerEntries() {
				bucket = c.pruneBucketLocked(bucket)
				c.failures[tenant] = bucket
			}
			if bucket == nil {
				if c.failures == nil {
					c.failures = map[string]map[string]*hostFailures{}
				}
				bucket = map[string]*hostFailures{}
				c.failures[tenant] = bucket
			}
			f = &hostFailures{changed: make(chan struct{}), digests: map[string]struct{}{}}
			bucket[address] = f
		}
		if c.limit.Cooldown > 0 && f.count >= c.limit.Limit-1 && f.count > 0 && !c.clock().Before(f.last.Add(c.limit.Cooldown)) {
			f.count = 0
			clear(f.digests)
		}
		_, failedBefore := f.digests[d]
		switch used := f.count + f.inflight; {
		case f.count >= c.limit.Limit, f.count >= c.limit.Limit-1 && failedBefore:
			c.mu.Unlock()
			return nil, ErrAuthFailureLimit
		case used < c.limit.Limit-1, used < c.limit.Limit && !failedBefore:
			f.inflight++
			c.mu.Unlock()
			return f, nil
		}
		changed := f.changed
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-changed:
		}
	}
}

func (c *ManagementClient) settle(f *hostFailures, d string, outcome authOutcome) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch outcome {
	case authRejected:
		f.count++
		f.digests[d] = struct{}{}
		f.last = c.clock()
	case authAccepted:
		f.count = 0
		clear(f.digests)
	}
	f.inflight--
	close(f.changed)
	f.changed = make(chan struct{})
}

func (c *ManagementClient) Now() time.Time { return c.clock().UTC() }

func (c *ManagementClient) Endpoints() []Endpoint { return slices.Clone(c.allow) }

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
	digest := authDigest(req.Header)
	var hold *hostFailures
	if digest != "" {
		var err error
		hold, err = c.admit(ctx, strings.ToLower(target.Host), digest)
		switch {
		case errors.Is(err, ErrAuthFailureLimit):
			return ManagementResponse{}, modelgateway.NewError(modelgateway.ErrorManagementForbidden, 0, ErrAuthFailureLimit)
		case errors.Is(err, context.DeadlineExceeded):
			return ManagementResponse{}, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, 0, context.DeadlineExceeded)
		case err != nil:
			return ManagementResponse{}, modelgateway.NewError(modelgateway.ErrorClientAborted, 0, context.Canceled)
		}
	}
	// the outcome is recorded once the status is known (a slow body must not clear failures counted meanwhile)
	settle := func(o authOutcome) {
		if hold != nil {
			c.settle(hold, digest, o)
			hold = nil
		}
	}
	defer settle(authUnknown)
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
		settle(authRejected)
	case res.StatusCode >= 200 && res.StatusCode < 300:
		// 仅成功鉴权清零计数（与 CLIProxyAPI 一致）；403（已封禁/缺权限/禁远程）及其他状态均不动计数。
		settle(authAccepted)
	default:
		settle(authUnknown)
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

// 管理 API 在后端根路径：剥离推理地址常见的末尾 /v1（保留其他反代前缀），并拒绝含 . / .. 的 path。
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

func (c *ManagementClient) Meta(observedVersion string) modelgateway.ReportMeta {
	v := modelgateway.CleanVersion(observedVersion)
	m := modelgateway.ReportMeta{Source: modelgateway.SourceBackendReported, ObservedAt: c.clock().UTC(), BackendVersion: v}
	if !VersionMatches(v, c.locked) {
		m.Warnings = []string{modelgateway.WarningVersionMismatch}
	}
	return m
}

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

var ErrVersionMismatch = errors.New("backend version is not a locked version")

// 写操作版本门：仅后端版本匹配锁定列表时放行，否则返回 backend_precondition。
func WriteAllowed(observed string, locked []string) error {
	if VersionMatches(observed, locked) {
		return nil
	}
	return modelgateway.NewError(modelgateway.ErrorBackendPrecondition, 0, fmt.Errorf("%w: %q", ErrVersionMismatch, modelgateway.CleanVersion(observed)))
}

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

func (c *Connector) ReadQuota(ctx context.Context, t modelgateway.ManagementTarget) (modelgateway.BackendQuota, error) {
	if c.backend.Management.Quota == nil {
		return modelgateway.BackendQuota{}, modelgateway.ErrUnsupported
	}
	if err := c.managementTarget(modelgateway.CapabilityQuotaRead, t); err != nil {
		return modelgateway.BackendQuota{}, err
	}
	return c.backend.Management.Quota(ctx, c.mgmt, t)
}

func (c *Connector) ReadUsage(ctx context.Context, t modelgateway.ManagementTarget, r modelgateway.UsageRange) (modelgateway.BackendUsage, error) {
	if c.backend.Management.Usage == nil {
		return modelgateway.BackendUsage{}, modelgateway.ErrUnsupported
	}
	if err := c.managementTarget(modelgateway.CapabilityUsageRead, t); err != nil {
		return modelgateway.BackendUsage{}, err
	}
	return c.backend.Management.Usage(ctx, c.mgmt, t, r)
}

func (c *Connector) ReadPricing(ctx context.Context, t modelgateway.ManagementTarget) (modelgateway.BackendPricing, error) {
	if c.backend.Management.Pricing == nil {
		return modelgateway.BackendPricing{}, modelgateway.ErrUnsupported
	}
	if err := c.managementTarget(modelgateway.CapabilityPricingRead, t); err != nil {
		return modelgateway.BackendPricing{}, err
	}
	return c.backend.Management.Pricing(ctx, c.mgmt, t)
}

func (c *Connector) ManagementEndpoints() []Endpoint { return c.mgmt.Endpoints() }

func (c *Connector) OffersTier(tier modelgateway.ManagementTier) bool {
	for _, t := range c.backend.CapabilityTiers {
		if t == tier {
			return true
		}
	}
	return false
}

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

func (c *Connector) ReadRoutes(ctx context.Context, t modelgateway.ManagementTarget) (modelgateway.BackendRoutes, error) {
	if c.backend.Management.Routes == nil {
		return modelgateway.BackendRoutes{}, modelgateway.ErrUnsupported
	}
	if err := c.managementTarget(modelgateway.CapabilityRoutesRead, t); err != nil {
		return modelgateway.BackendRoutes{}, err
	}
	return c.backend.Management.Routes(ctx, c.mgmt, t)
}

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

func (c *Connector) ListAccounts(ctx context.Context, t modelgateway.ManagementTarget) (modelgateway.BackendAccounts, error) {
	if c.backend.Management.Accounts == nil {
		return modelgateway.BackendAccounts{}, modelgateway.ErrUnsupported
	}
	if err := c.managementTarget(modelgateway.CapabilityAccountsRead, t); err != nil {
		return modelgateway.BackendAccounts{}, err
	}
	return c.backend.Management.Accounts(ctx, c.mgmt, t)
}

func (c *Connector) ReadRequests(ctx context.Context, t modelgateway.ManagementTarget, r modelgateway.UsageRange) (modelgateway.BackendRequests, error) {
	if c.backend.Management.Requests == nil {
		return modelgateway.BackendRequests{}, modelgateway.ErrUnsupported
	}
	if err := c.managementTarget(modelgateway.CapabilityUsageReconcile, t); err != nil {
		return modelgateway.BackendRequests{}, err
	}
	return c.backend.Management.Requests(ctx, c.mgmt, t, r)
}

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

func (c *Connector) tokenTarget(t modelgateway.ManagementTarget) error {
	if err := c.managementTarget(modelgateway.CapabilityTokensIssue, t); err != nil {
		return err
	}
	if t.KeySalt == "" {
		return modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	return nil
}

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

func (c *Connector) AllowedEndpoint(method, path string) bool { return c.mgmt.Allowed(method, path) }
