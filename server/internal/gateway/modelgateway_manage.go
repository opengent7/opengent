package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
)

// ManagementPath 是控制面经连接插件的管理通道读取后端上报的额度、用量与价格，以及保存管理凭据后做级别探测（plan-model-gateway-plugins.md
// §6.1.1）时调用的 Gateway 内部端点：与 ConnectionTestPath 同一个监听、同样只接受控制面证书。inference 级别用连接的推理凭据；self / dedicated 级别用管理凭据
// （ModelManagementResolver），两者都只在 Gateway 内存中解密使用。
const ManagementPath = "/internal/model-gateway/manage"

// DefaultManagementTimeout 是一次管理读取的上限（connector 的管理客户端另有同样的上限）。
const DefaultManagementTimeout = 10 * time.Second

// ReconcileTimeout 是对账报告读取后端请求记录（usage.reconcile，分页读取多页，每页仍受管理客户端 10 秒的上限）的总上限。
const ReconcileTimeout = 30 * time.Second

// MaxReconcileSpan 是对账报告一次读取的最长时间范围（控制面按 UTC 日期校验，最多 7 天，另加两端的宽限）。
const MaxReconcileSpan = 8 * 24 * time.Hour

// ErrManagementNotConfigured 表示连接没有可用的管理凭据（没有配置、连接停用或密钥用途不符）。
var ErrManagementNotConfigured = errors.New("model gateway connection has no management credential")

// ManagementRequest 是 ManagementPath 的请求体（连接测试与模型发现只用其中的租户与连接）。Op 取 domain.GatewayManage*；From / To 是
// usage.read 的 UTC 日期（YYYY-MM-DD，含两端，控制面已校验范围）。
type ManagementRequest struct {
	ConnectionTestRequest
	Op   string `json:"op,omitempty"`
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	// RequestID / TokenName 筛选 usage.read 的请求明细（后端提供时）。
	RequestID string `json:"request_id,omitempty"`
	TokenName string `json:"token_name,omitempty"`
	// Since / Until 是对账报告（op usage.reconcile）读取后端请求记录的时间范围 [Since, Until)（UTC，控制面计算，含宽限）。
	Since *time.Time `json:"since,omitempty"`
	Until *time.Time `json:"until,omitempty"`
	// OperationID 是托管轮换（op tokens.rotate）的操作 ID：托管对象登记在它名下。
	OperationID string `json:"operation_id,omitempty"`
	// KeepOriginalKey 是托管轮换（op tokens.rotate）中保留管理员原有的推理 Key（连接选项 rotation_delete_original_key = false，第 182 项）：
	// 不删除 adopted 的托管对象，标为 detached。省略（旧版本控制面）为删除，即原有行为。
	KeepOriginalKey bool `json:"keep_original_key,omitempty"`
	// ReconcileScope / ReconcileQuotaPerUnit 是对账（op usage.reconcile）的连接选项（第 180、179 项，只对 New API 有意义）：
	// current_token 只读连接当前推理令牌的记录；QuotaPerUnit 另读后端的 QuotaPerUnit。省略为原有行为。
	ReconcileScope        string `json:"reconcile_scope,omitempty"`
	ReconcileQuotaPerUnit bool   `json:"reconcile_quota_per_unit,omitempty"`
	// Dedicated 表示控制面在这次调用前确认了连接满足专属后端的隔离条件（平台开关、租户确认、不是平台自带的后端、跨租户唯一性检查
	// 无冲突）。为 false 时 Gateway 不以 dedicated 级别解密管理凭据（isolation_required），即使连接已确认该级别——控制面掌握 Gateway
	// 不知道的部署配置与跨租户数据。
	Dedicated bool `json:"dedicated,omitempty"`
}

// ManagementResult 是一次管理读取的结果：只有插件投影后的白名单字段与失败分类，不回显后端原始响应、地址与凭据。失败时
// ErrorClass 取连接测试的分类或 domain.GatewayManagement* / GatewayIsolationRequired / GatewayBackendPrecondition。
type ManagementResult struct {
	OK         bool                          `json:"ok"`
	ErrorClass string                        `json:"error_class,omitempty"`
	CheckedAt  time.Time                     `json:"checked_at"`
	Quota      *modelgateway.BackendQuota    `json:"quota,omitempty"`
	Usage      *modelgateway.BackendUsage    `json:"usage,omitempty"`
	Pricing    *modelgateway.BackendPricing  `json:"pricing,omitempty"`
	Routes     *modelgateway.BackendRoutes   `json:"routes,omitempty"`
	Accounts   *modelgateway.BackendAccounts `json:"accounts,omitempty"`
	// Reconciliation 是对账报告（usage.reconcile）读到的后端请求记录（只有白名单字段，控制面据此与账本逐条比对）。
	Reconciliation *modelgateway.BackendRequests `json:"reconciliation,omitempty"`
	// RequestsErrorClass 是 usage.read 另读请求明细（usage.reconcile 级别不同的后端，modelgateway.RequestsPlugin）失败的分类；
	// 不影响用量本身。
	RequestsErrorClass string `json:"requests_error_class,omitempty"`
	// UserQuota 是 quota.read 在连接确认了 self 级别时另用管理凭据读到的后端用户钱包额度（modelgateway.UserQuotaPlugin）；读取失败时
	// 为空、UserQuotaErrorClass 给出分类，不影响 Quota。
	UserQuota           *modelgateway.BackendQuota `json:"user_quota,omitempty"`
	UserQuotaErrorClass string                     `json:"user_quota_error_class,omitempty"`
	// Identity 是级别探测（scope.probe）读到的后端身份；只给控制面比对，不进入对外接口。
	Identity *modelgateway.ScopeIdentity `json:"identity,omitempty"`
	// Rotation 是托管轮换（tokens.rotate）的结果：失败代码、警告与清理数；没有 Key。
	Rotation *KeyRotationOutcome `json:"rotation,omitempty"`
	// Cleanup 是删除 OpenGent 新建的推理 Key（tokens.cleanup）的结果：数量与失败代码；没有 Key。
	Cleanup *KeyCleanupOutcome `json:"cleanup,omitempty"`
}

// ManagementCredential 是连接的管理凭据与管理地址（明文只在本次调用的内存中）。
type ManagementCredential struct {
	BaseURL    *url.URL
	Credential modelgateway.Credential
	ScopeRef   string
}

// ModelManagementResolver 解密外部连接的管理凭据（service 层实现，密钥用途 backend_management）。只有 ManagementPath 使用它：`/m/`
// 的 ModelRouteResolver 不包含这个方法，推理路径没有任何途径拿到管理凭据。
type ModelManagementResolver interface {
	// ModelManagementCredential 在租户作用域内读取连接的管理地址与凭据：连接启用、是外部连接、密钥用途为 backend_management。
	// 没有时返回 ErrManagementNotConfigured。
	ModelManagementCredential(ctx context.Context, tenantID, providerID string) (ManagementCredential, error)
}

// ModelCleanupResolver is optionally implemented by the ModelManagementResolver: the management credential of a
// connection that may be disabled, used only by tokens.cleanup (the control plane disables a connection before
// deleting its keys, item 331). Without it the cleanup of a disabled connection finds no credential
// (management_not_configured) and deletes nothing.
type ModelCleanupResolver interface {
	ModelCleanupCredential(ctx context.Context, tenantID, providerID string) (ManagementCredential, error)
}

// managementBreaker 在后端拒绝管理请求后，对同一连接、级别与凭据（只记凭据的 SHA-256 前缀）熔断，直到凭据被更新（摘要不同即不受
// 影响）、级别探测再次确认凭据或进程重启（CLIProxyAPI 对同一 IP 失败 5 次会封 30 分钟，plan §6.1.1）。401（凭据无效）熔断该凭据
// 的全部操作；403（凭据有效但不允许这个操作，如 New API PAT 缺少 scope）只熔断这一项操作，其余操作照常。只在本进程内存中。
// 条目按租户分开、上限按租户计：一个租户的大量被拒凭据只会挤掉自己的熔断，不会让另一个租户已熔断的凭据重新请求后端。
type managementBreaker struct {
	mu sync.Mutex
	// open maps a tenant to its breaker keys and each key to its tripped operations; "" is every operation (a
	// rejected credential).
	open map[string]map[string]map[string]struct{}
}

// maxBreakerEntries 是每个租户最多保存的熔断条目数；超出时清空该租户的条目（之后被拒的凭据会再被拒一次并重新熔断）。
const maxBreakerEntries = 4096

// breakerID 是一个熔断条目：租户与租户内的键（连接、级别与凭据摘要）。
type breakerID struct {
	tenant, key string
}

func breakerKey(tenantID, providerID string, tier modelgateway.ManagementTier, cred modelgateway.Credential) breakerID {
	sum := sha256.Sum256([]byte(cred.Value))
	return breakerID{tenant: tenantID, key: providerID + "\x00" + string(tier) + "\x00" + hex.EncodeToString(sum[:16])}
}

func (b *managementBreaker) tripped(id breakerID, op string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	ops := b.open[id.tenant][id.key]
	_, all := ops[""]
	_, one := ops[op]
	return all || one
}

// trip opens the breaker for op on id ("" for every operation).
func (b *managementBreaker) trip(id breakerID, op string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.open == nil {
		b.open = map[string]map[string]map[string]struct{}{}
	}
	keys := b.open[id.tenant]
	if keys == nil || len(keys) >= maxBreakerEntries {
		keys = map[string]map[string]struct{}{}
		b.open[id.tenant] = keys
	}
	if keys[id.key] == nil {
		keys[id.key] = map[string]struct{}{}
	}
	keys[id.key][op] = struct{}{}
}

// reset closes every breaker on id (a scope probe confirmed the credential again).
func (b *managementBreaker) reset(id breakerID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	keys := b.open[id.tenant]
	delete(keys, id.key)
	if len(keys) == 0 {
		delete(b.open, id.tenant)
	}
}

// tripOn opens the breaker after a management_forbidden failure: a 403 (the credential is valid but not allowed
// this operation) for op only, anything else (401) for every operation of the credential.
func (b *managementBreaker) tripOn(key breakerID, op string, err error) {
	var e *modelgateway.Error
	if errors.As(err, &e) && e.StatusCode == http.StatusForbidden {
		b.trip(key, op)
		return
	}
	b.trip(key, "")
}

func validManagementRequest(req ManagementRequest) bool {
	if !domain.ValidGatewayManageOp(req.Op) {
		return false
	}
	if req.Op != domain.GatewayManageUsageReconcile && (req.ReconcileScope != "" || req.ReconcileQuotaPerUnit) {
		return false
	}
	if req.Op != domain.GatewayManageTokensRotate && req.KeepOriginalKey {
		return false
	}
	if req.Op == domain.GatewayManageTokensRotate {
		return req.OperationID != "" && len(req.OperationID) <= 64 && req.RequestID == "" && req.TokenName == "" && req.Since == nil &&
			req.Until == nil && req.From == "" && req.To == ""
	}
	if req.OperationID != "" {
		return false
	}
	if req.Op == domain.GatewayManageUsageReconcile {
		return req.RequestID == "" && req.TokenName == "" && req.Since != nil && req.Until != nil && req.Since.Before(*req.Until) &&
			req.Until.Sub(*req.Since) <= MaxReconcileSpan &&
			(req.ReconcileScope == "" || req.ReconcileScope == domain.ReconcileScopeBackendUser || req.ReconcileScope == domain.ReconcileScopeCurrentToken)
	}
	if req.Since != nil || req.Until != nil {
		return false
	}
	if req.Op != domain.GatewayManageUsageRead {
		return req.RequestID == "" && req.TokenName == ""
	}
	if !domain.ValidExternalUsageFilter(req.RequestID, req.TokenName) {
		return false
	}
	from, err1 := time.Parse(time.DateOnly, req.From)
	to, err2 := time.Parse(time.DateOnly, req.To)
	return err1 == nil && err2 == nil && !from.After(to) && to.Sub(from) <= 366*24*time.Hour
}

// serveManagement 处理 ManagementPath：与连接测试相同的鉴权与连接解析，按 manifest 的能力级别取凭据，熔断检查后在超时内调用插件的
// 管理读取。日志只有操作、级别、结果分类与警告数，不含后端正文、地址、凭据与读取到的数字。
func (p *CredentialProxy) serveManagement(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	p.serveInternal(w, r, leaf, func(ctx context.Context, g *ModelGateway, req ManagementRequest, probe ModelConnectionProbe) any {
		res, tier := g.manage(ctx, p, req, probe)
		warnings := 0
		switch {
		case res.Quota != nil:
			warnings = len(res.Quota.Warnings)
		case res.Usage != nil:
			warnings = len(res.Usage.Warnings)
		case res.Pricing != nil:
			warnings = len(res.Pricing.Warnings)
		case res.Routes != nil:
			warnings = len(res.Routes.Warnings)
		case res.Accounts != nil:
			warnings = len(res.Accounts.Warnings)
		case res.Reconciliation != nil:
			warnings = len(res.Reconciliation.Warnings)
		}
		attrs := []any{
			"tenant_id", req.TenantID, "provider_id", req.ProviderID, "plugin_key", probe.PluginKey, "op", req.Op, "tier", tier,
			"ok", res.OK, "error_class", res.ErrorClass, "warnings", warnings,
		}
		if res.Rotation != nil {
			attrs = append(attrs, "operation_id", req.OperationID, "rotation_code", res.Rotation.Code, "rotation_warnings", len(res.Rotation.Warnings),
				"cleaned", res.Rotation.Cleaned)
		}
		if res.Cleanup != nil {
			attrs = append(attrs, "deleted", res.Cleanup.Deleted, "failed", res.Cleanup.Failed, "cleanup_code", res.Cleanup.Code)
		}
		p.Logger.InfoContext(ctx, "model gateway management read", attrs...)
		return res
	}, validManagementRequest)
}

func (g *ModelGateway) managementTimeout() time.Duration {
	if g.ManagementTimeout <= 0 {
		return DefaultManagementTimeout
	}
	return g.ManagementTimeout
}

// manage runs one management read: the connection must be active with a registered external plugin that
// implements the management channel and supports the op; the credential is the inference one for an
// inference-tier op, else the management one once the connection's management scope covers the tier.
func (g *ModelGateway) manage(ctx context.Context, p *CredentialProxy, req ManagementRequest, probe ModelConnectionProbe) (ManagementResult, modelgateway.ManagementTier) {
	done := func(class string) ManagementResult {
		return ManagementResult{OK: class == "", ErrorClass: class, CheckedAt: p.now().UTC()}
	}
	plugin, ok := g.Plugins[probe.PluginKey]
	switch {
	case !probe.Active && req.Op != domain.GatewayManageTokensCleanup:
		// tokens.cleanup runs on a disabled connection: the control plane disables it before deleting its keys (item 331)
		return done(domain.GatewayTestDisabled), ""
	case !ok:
		return done(domain.GatewayTestPluginUnavailable), ""
	}
	if req.Op == domain.GatewayManageScopeProbe {
		return g.probeScope(ctx, p, req, probe, plugin)
	}
	if req.Op == domain.GatewayManageTokensRotate {
		return g.rotateKey(ctx, p, req, probe)
	}
	if req.Op == domain.GatewayManageTokensCleanup {
		return g.cleanupKeys(ctx, p, req, probe)
	}
	mp, ok := plugin.(modelgateway.ManagementPlugin)
	manifest := plugin.Manifest()
	tier := manifest.CapabilityTiers[req.Op]
	if !ok || !probe.External || tier == "" || manifest.CapabilityStatus(req.Op) != modelgateway.CapabilitySupported {
		return done(domain.GatewayTestUnsupported), tier
	}
	timeout := g.managementTimeout()
	if req.Op == domain.GatewayManageUsageReconcile {
		timeout = max(timeout, ReconcileTimeout)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	target, class := g.resolveTarget(ctx, p, req, probe, tier)
	if class != "" {
		return done(class), tier
	}
	key := breakerKey(req.TenantID, req.ProviderID, target.Tier, target.Credential)
	if g.breaker.tripped(key, req.Op) {
		return done(domain.GatewayManagementForbidden), tier
	}
	res := done("")
	var err error
	switch req.Op {
	case domain.GatewayManageQuotaRead:
		var q modelgateway.BackendQuota
		if q, err = mp.ReadQuota(ctx, target); err == nil {
			res.Quota = &q
		}
	case domain.GatewayManageUsageRead:
		from, _ := time.Parse(time.DateOnly, req.From)
		to, _ := time.Parse(time.DateOnly, req.To)
		var u modelgateway.BackendUsage
		r := modelgateway.UsageRange{From: from, To: to, RequestID: req.RequestID, TokenName: req.TokenName}
		if u, err = mp.ReadUsage(ctx, target, r); err == nil {
			res.Usage = &u
		}
	case domain.GatewayManagePricingRead:
		var pr modelgateway.BackendPricing
		if pr, err = mp.ReadPricing(ctx, target); err == nil {
			res.Pricing = &pr
		}
	case domain.GatewayManageRoutesRead:
		rp, ok := plugin.(modelgateway.RoutesPlugin)
		if !ok {
			return done(domain.GatewayTestUnsupported), tier
		}
		var rt modelgateway.BackendRoutes
		if rt, err = rp.ReadRoutes(ctx, target); err == nil {
			res.Routes = &rt
		}
	case domain.GatewayManageAccountsRead:
		ap, ok := plugin.(modelgateway.AccountsPlugin)
		if !ok {
			return done(domain.GatewayTestUnsupported), tier
		}
		var ac modelgateway.BackendAccounts
		if ac, err = ap.ListAccounts(ctx, target); err == nil {
			res.Accounts = &ac
		}
	case domain.GatewayManageUsageReconcile:
		rp, ok := plugin.(modelgateway.ReconcilePlugin)
		if !ok {
			return done(domain.GatewayTestUnsupported), tier
		}
		rr := modelgateway.ReconcileRange{Since: req.Since.UTC(), Until: req.Until.UTC(), QuotaPerUnit: req.ReconcileQuotaPerUnit}
		if req.ReconcileScope == domain.ReconcileScopeCurrentToken {
			// the connection's inference credential, only to read its own token's name
			cred, cerr := g.Routes.ModelCredential(ctx, req.TenantID, req.ProviderID, "")
			switch {
			case errors.Is(cerr, ErrCredentialDenied):
				return done(domain.GatewayTestNoCredential), tier
			case cerr != nil:
				p.Logger.ErrorContext(ctx, "load the inference credential for a token-scoped reconciliation", "tenant_id", req.TenantID,
					"provider_id", req.ProviderID, "error", cerr)
				return done(domain.GatewayTestInternal), tier
			}
			rr.CurrentToken = &cred
		}
		var br modelgateway.BackendRequests
		if br, err = rp.ReadReconciliation(ctx, target, rr); err == nil {
			res.Reconciliation = &br
		}
	}
	if err != nil {
		class := managementErrorClass(ctx, err)
		if class == domain.GatewayManagementForbidden {
			g.breaker.tripOn(key, req.Op, err)
		}
		return done(class), tier
	}
	if req.Op == domain.GatewayManageQuotaRead {
		g.userQuota(ctx, p, req, probe, plugin, &res)
	}
	if req.Op == domain.GatewayManageUsageRead {
		g.requests(ctx, p, req, probe, plugin, tier, &res)
	}
	return res, tier
}

// resolveTarget resolves the target of an op needing tier: the inference credential and address at the inference
// tier; otherwise the connection's confirmed management scope must cover the tier (dedicated covers self, and a
// dedicated scope needs the control plane's isolation confirmation) and the management credential is decrypted.
// class is the failure class when there is no target.
func (g *ModelGateway) resolveTarget(ctx context.Context, p *CredentialProxy, req ManagementRequest, probe ModelConnectionProbe, tier modelgateway.ManagementTier) (modelgateway.ManagementTarget, string) {
	target := modelgateway.ManagementTarget{Tier: tier}
	switch tier {
	case modelgateway.TierInference:
		if probe.BaseURL == nil {
			return target, domain.GatewayTestNoAddress
		}
		cred, err := g.Routes.ModelCredential(ctx, req.TenantID, req.ProviderID, "")
		switch {
		case errors.Is(err, ErrCredentialDenied):
			return target, domain.GatewayTestNoCredential
		case err != nil:
			p.Logger.ErrorContext(ctx, "load model gateway credential for a management read", "tenant_id", req.TenantID,
				"provider_id", req.ProviderID, "error", err)
			return target, domain.GatewayTestInternal
		}
		target.BaseURL, target.Credential = probe.BaseURL, cred
		return target, ""
	}
	// self / dedicated need the connection's confirmed management scope (dedicated covers self: a dedicated
	// connection reads a self-tier capability with its global credential, and the connector uses the
	// backend's global endpoints)
	if probe.ManagementScope != string(modelgateway.TierDedicated) && probe.ManagementScope != string(tier) {
		return target, domain.GatewayIsolationRequired
	}
	if probe.ManagementScope == string(modelgateway.TierDedicated) {
		target.Tier = modelgateway.TierDedicated
		if !req.Dedicated {
			return target, domain.GatewayIsolationRequired
		}
	}
	if g.Management == nil {
		return target, domain.GatewayManagementNotConfigured
	}
	load := g.Management.ModelManagementCredential
	if cr, ok := g.Management.(ModelCleanupResolver); ok && req.Op == domain.GatewayManageTokensCleanup {
		load = cr.ModelCleanupCredential
	}
	mc, err := load(ctx, req.TenantID, req.ProviderID)
	switch {
	case errors.Is(err, ErrManagementNotConfigured):
		return target, domain.GatewayManagementNotConfigured
	case err != nil:
		p.Logger.ErrorContext(ctx, "load model gateway management credential", "tenant_id", req.TenantID,
			"provider_id", req.ProviderID, "error", err)
		return target, domain.GatewayTestInternal
	}
	target.BaseURL, target.Credential, target.ScopeRef = mc.BaseURL, mc.Credential, mc.ScopeRef
	return target, ""
}

// requests adds the request details to a usage read when usage.reconcile needs another tier than usage.read
// (Sub2API: the usage of the inference key, the details from the admin usage at the dedicated tier) and the
// connection has it: a separate read with the management credential, its own breaker and failure class; it
// never changes the usage figures.
func (g *ModelGateway) requests(ctx context.Context, p *CredentialProxy, req ManagementRequest, probe ModelConnectionProbe, plugin modelgateway.Plugin, usageTier modelgateway.ManagementTier, res *ManagementResult) {
	rp, ok := plugin.(modelgateway.RequestsPlugin)
	manifest := plugin.Manifest()
	tier := manifest.CapabilityTiers[modelgateway.CapabilityUsageReconcile]
	if !ok || res.Usage == nil || tier == "" || tier == usageTier || manifest.CapabilityStatus(modelgateway.CapabilityUsageReconcile) != modelgateway.CapabilitySupported ||
		g.Management == nil {
		return
	}
	// only the dedicated tier is offered this way today
	if tier != modelgateway.TierDedicated || probe.ManagementScope != string(modelgateway.TierDedicated) || !req.Dedicated {
		return
	}
	mc, err := g.Management.ModelManagementCredential(ctx, req.TenantID, req.ProviderID)
	switch {
	case errors.Is(err, ErrManagementNotConfigured):
		res.RequestsErrorClass = domain.GatewayManagementNotConfigured
		return
	case err != nil:
		p.Logger.ErrorContext(ctx, "load model gateway management credential for the request details", "tenant_id", req.TenantID,
			"provider_id", req.ProviderID, "error", err)
		res.RequestsErrorClass = domain.GatewayTestInternal
		return
	}
	target := modelgateway.ManagementTarget{BaseURL: mc.BaseURL, Tier: tier, Credential: mc.Credential, ScopeRef: mc.ScopeRef}
	const op = "usage.reconcile"
	key := breakerKey(req.TenantID, req.ProviderID, tier, target.Credential)
	if g.breaker.tripped(key, op) {
		res.RequestsErrorClass = domain.GatewayManagementForbidden
		return
	}
	from, _ := time.Parse(time.DateOnly, req.From)
	to, _ := time.Parse(time.DateOnly, req.To)
	br, err := rp.ReadRequests(ctx, target, modelgateway.UsageRange{From: from, To: to, RequestID: req.RequestID, TokenName: req.TokenName})
	if err != nil {
		res.RequestsErrorClass = managementErrorClass(ctx, err)
		if res.RequestsErrorClass == domain.GatewayManagementForbidden {
			g.breaker.tripOn(key, op, err)
		}
		return
	}
	res.Usage.Requests, res.Usage.RequestsTruncated = br.Requests, br.Truncated
}

// userQuota adds the backend user's wallet to a quota read when the connection has a confirmed self scope and
// the plugin reads it (modelgateway.UserQuotaPlugin): a separate read with the management credential, its own
// breaker and failure class; it never changes the main result. A dedicated (global) credential is not used here:
// its user is the backend's administrator, not the connection's.
func (g *ModelGateway) userQuota(ctx context.Context, p *CredentialProxy, req ManagementRequest, probe ModelConnectionProbe, plugin modelgateway.Plugin, res *ManagementResult) {
	uq, ok := plugin.(modelgateway.UserQuotaPlugin)
	if !ok || g.Management == nil || probe.ManagementScope != string(modelgateway.TierSelf) {
		return
	}
	mc, err := g.Management.ModelManagementCredential(ctx, req.TenantID, req.ProviderID)
	switch {
	case errors.Is(err, ErrManagementNotConfigured):
		res.UserQuotaErrorClass = domain.GatewayManagementNotConfigured
		return
	case err != nil:
		p.Logger.ErrorContext(ctx, "load model gateway management credential for the user quota", "tenant_id", req.TenantID,
			"provider_id", req.ProviderID, "error", err)
		res.UserQuotaErrorClass = domain.GatewayTestInternal
		return
	}
	target := modelgateway.ManagementTarget{BaseURL: mc.BaseURL, Tier: modelgateway.TierSelf, Credential: mc.Credential, ScopeRef: mc.ScopeRef}
	const op = "quota.read.user"
	key := breakerKey(req.TenantID, req.ProviderID, modelgateway.TierSelf, target.Credential)
	if g.breaker.tripped(key, op) {
		res.UserQuotaErrorClass = domain.GatewayManagementForbidden
		return
	}
	q, err := uq.ReadUserQuota(ctx, target)
	if err != nil {
		res.UserQuotaErrorClass = managementErrorClass(ctx, err)
		if res.UserQuotaErrorClass == domain.GatewayManagementForbidden {
			g.breaker.tripOn(key, op, err)
		}
		return
	}
	res.UserQuota = &q
}

// probeScope runs the scope probe of a connection's requested management scope (self / dedicated, recorded
// even before it is confirmed): the plugin reads the identity behind the management credential, which the
// control plane compares with the connection's external_scope_ref. The probe always reaches the backend (it is
// how a fixed credential gets confirmed again): a success closes the credential's breakers, a rejection opens
// them as a read's would.
func (g *ModelGateway) probeScope(ctx context.Context, p *CredentialProxy, req ManagementRequest, probe ModelConnectionProbe, plugin modelgateway.Plugin) (ManagementResult, modelgateway.ManagementTier) {
	done := func(class string) ManagementResult {
		return ManagementResult{OK: class == "", ErrorClass: class, CheckedAt: p.now().UTC()}
	}
	tier := modelgateway.ManagementTier(probe.RequestedManagementScope)
	sp, ok := plugin.(modelgateway.ScopeProbePlugin)
	switch {
	case tier != modelgateway.TierSelf && tier != modelgateway.TierDedicated:
		return done(domain.GatewayTestUnsupported), ""
	case !ok || !probe.External || !slices.Contains(slices.Collect(maps.Values(plugin.Manifest().CapabilityTiers)), tier):
		// the plugin offers nothing at the requested tier: no credential is resolved
		return done(domain.GatewayTestUnsupported), tier
	case g.Management == nil:
		return done(domain.GatewayManagementNotConfigured), tier
	}
	ctx, cancel := context.WithTimeout(ctx, g.managementTimeout())
	defer cancel()
	mc, err := g.Management.ModelManagementCredential(ctx, req.TenantID, req.ProviderID)
	switch {
	case errors.Is(err, ErrManagementNotConfigured):
		return done(domain.GatewayManagementNotConfigured), tier
	case err != nil:
		p.Logger.ErrorContext(ctx, "load model gateway management credential for a scope probe", "tenant_id", req.TenantID,
			"provider_id", req.ProviderID, "error", err)
		return done(domain.GatewayTestInternal), tier
	}
	target := modelgateway.ManagementTarget{BaseURL: mc.BaseURL, Tier: tier, Credential: mc.Credential, ScopeRef: mc.ScopeRef}
	key := breakerKey(req.TenantID, req.ProviderID, tier, target.Credential)
	id, err := sp.ProbeScope(ctx, target)
	if err != nil {
		class := managementErrorClass(ctx, err)
		if class == domain.GatewayManagementForbidden {
			g.breaker.tripOn(key, req.Op, err)
		}
		return done(class), tier
	}
	g.breaker.reset(key)
	res := done("")
	res.Identity = &id
	return res, tier
}

// managementErrorClass maps a management read's error: the read's own deadline is a timeout; the management
// classes keep their names; a plugin's auth class (a rejected credential) is management_forbidden.
func managementErrorClass(ctx context.Context, err error) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return domain.GatewayTestTimeout
	}
	switch c := modelgateway.Classify(err); c {
	case modelgateway.ErrorManagementForbidden, modelgateway.ErrorAuth:
		return domain.GatewayManagementForbidden
	case modelgateway.ErrorManagementNotConfigured, modelgateway.ErrorIsolationRequired, modelgateway.ErrorBackendPrecondition:
		return string(c)
	}
	return testErrorClass(ctx, err)
}
