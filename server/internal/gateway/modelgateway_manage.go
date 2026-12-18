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
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
)

const ManagementPath = "/internal/model-gateway/manage"

const DefaultManagementTimeout = 10 * time.Second

const ReconcileTimeout = 30 * time.Second

const MaxReconcileSpan = 8 * 24 * time.Hour

var ErrManagementNotConfigured = errors.New("model gateway connection has no management credential")

type ManagementRequest struct {
	ConnectionTestRequest
	Op                    string     `json:"op,omitempty"`
	From                  string     `json:"from,omitempty"`
	To                    string     `json:"to,omitempty"`
	RequestID             string     `json:"request_id,omitempty"`
	TokenName             string     `json:"token_name,omitempty"`
	Since                 *time.Time `json:"since,omitempty"`
	Until                 *time.Time `json:"until,omitempty"`
	OperationID           string     `json:"operation_id,omitempty"`
	KeepOriginalKey       bool       `json:"keep_original_key,omitempty"`
	ReconcileScope        string     `json:"reconcile_scope,omitempty"`
	ReconcileQuotaPerUnit bool       `json:"reconcile_quota_per_unit,omitempty"`
	Dedicated             bool       `json:"dedicated,omitempty"`
}

type ManagementResult struct {
	OK                  bool                          `json:"ok"`
	ErrorClass          string                        `json:"error_class,omitempty"`
	CheckedAt           time.Time                     `json:"checked_at"`
	Quota               *modelgateway.BackendQuota    `json:"quota,omitempty"`
	Usage               *modelgateway.BackendUsage    `json:"usage,omitempty"`
	Pricing             *modelgateway.BackendPricing  `json:"pricing,omitempty"`
	Routes              *modelgateway.BackendRoutes   `json:"routes,omitempty"`
	Accounts            *modelgateway.BackendAccounts `json:"accounts,omitempty"`
	Reconciliation      *modelgateway.BackendRequests `json:"reconciliation,omitempty"`
	RequestsErrorClass  string                        `json:"requests_error_class,omitempty"`
	UserQuota           *modelgateway.BackendQuota    `json:"user_quota,omitempty"`
	UserQuotaErrorClass string                        `json:"user_quota_error_class,omitempty"`
	Identity            *modelgateway.ScopeIdentity   `json:"identity,omitempty"`
	Rotation            *KeyRotationOutcome           `json:"rotation,omitempty"`
	Cleanup             *KeyCleanupOutcome            `json:"cleanup,omitempty"`
}

type ManagementCredential struct {
	BaseURL    *url.URL
	Credential modelgateway.Credential
	ScopeRef   string
}

type ModelManagementResolver interface {
	ModelManagementCredential(ctx context.Context, tenantID, providerID string) (ManagementCredential, error)
}

type ModelCleanupResolver interface {
	ModelCleanupCredential(ctx context.Context, tenantID, providerID string) (ManagementCredential, error)
}

type managementBreaker struct {
	mu   sync.Mutex
	open map[string]map[string]map[string]struct{}
}

const maxBreakerEntries = 4096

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

func (b *managementBreaker) reset(id breakerID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	keys := b.open[id.tenant]
	delete(keys, id.key)
	if len(keys) == 0 {
		delete(b.open, id.tenant)
	}
}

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

func (g *ModelGateway) manage(ctx context.Context, p *CredentialProxy, req ManagementRequest, probe ModelConnectionProbe) (ManagementResult, modelgateway.ManagementTier) {
	ctx = connector.WithTenant(ctx, req.TenantID)
	done := func(class string) ManagementResult {
		return ManagementResult{OK: class == "", ErrorClass: class, CheckedAt: p.now().UTC()}
	}
	plugin, ok := g.Plugins[probe.PluginKey]
	switch {
	case !probe.Active && req.Op != domain.GatewayManageTokensCleanup:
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
			cred, cerr := g.loadProbeCredential(ctx, req.TenantID, req.ProviderID, "", probe.ProviderUpdatedAt)
			switch {
			case errors.Is(cerr, ErrCredentialDenied):
				return done(domain.GatewayTestNoCredential), tier
			case cerr != nil:
				p.Logger.ErrorContext(ctx, "load the inference credential for a token-scoped reconciliation", "tenant_id", req.TenantID,
					"provider_id", req.ProviderID, "error", cerr)
				return done(domain.GatewayTestInternal), tier
			}
			if target.BaseURL == nil || !domain.BoundDestinationAllowsURL(cred.BoundDestination, target.BaseURL.String(), false) {
				return done(domain.GatewayTestNoCredential), tier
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

func (g *ModelGateway) resolveTarget(ctx context.Context, p *CredentialProxy, req ManagementRequest, probe ModelConnectionProbe, tier modelgateway.ManagementTier) (modelgateway.ManagementTarget, string) {
	target := modelgateway.ManagementTarget{Tier: tier}
	switch tier {
	case modelgateway.TierInference:
		if probe.BaseURL == nil {
			return target, domain.GatewayTestNoAddress
		}
		cred, err := g.loadProbeCredential(ctx, req.TenantID, req.ProviderID, "", probe.ProviderUpdatedAt)
		switch {
		case errors.Is(err, ErrCredentialDenied):
			return target, domain.GatewayTestNoCredential
		case err != nil:
			p.Logger.ErrorContext(ctx, "load model gateway credential for a management read", "tenant_id", req.TenantID,
				"provider_id", req.ProviderID, "error", err)
			return target, domain.GatewayTestInternal
		}
		if !domain.BoundDestinationAllowsURL(cred.BoundDestination, probe.BaseURL.String(), false) {
			return target, domain.GatewayTestNoCredential
		}
		target.BaseURL, target.Credential = probe.BaseURL, cred
		return target, ""
	}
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
	if mc.BaseURL == nil || !domain.BoundDestinationAllowsURL(mc.Credential.BoundDestination, mc.BaseURL.String(), false) {
		return target, domain.GatewayTestNoCredential
	}
	target.BaseURL, target.Credential, target.ScopeRef = mc.BaseURL, mc.Credential, mc.ScopeRef
	return target, ""
}

func (g *ModelGateway) requests(ctx context.Context, p *CredentialProxy, req ManagementRequest, probe ModelConnectionProbe, plugin modelgateway.Plugin, usageTier modelgateway.ManagementTier, res *ManagementResult) {
	rp, ok := plugin.(modelgateway.RequestsPlugin)
	manifest := plugin.Manifest()
	tier := manifest.CapabilityTiers[modelgateway.CapabilityUsageReconcile]
	if !ok || res.Usage == nil || tier == "" || tier == usageTier || manifest.CapabilityStatus(modelgateway.CapabilityUsageReconcile) != modelgateway.CapabilitySupported ||
		g.Management == nil {
		return
	}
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
