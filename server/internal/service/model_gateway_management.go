package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/catalog"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 实时读取后端数据不入账不缓存，仅租户管理员可见，审计仅记能力/分类/数量。

type ModelManagementReader interface {
	ManageModelConnection(ctx context.Context, req gateway.ManagementRequest) (gateway.ManagementResult, error)
}

func (s *ModelGatewayService) WithManagementReader(m ModelManagementReader) *ModelGatewayService {
	s.manager = m
	return s
}

func (s *ModelGatewayService) WithPluginCatalog(entries []catalog.Entry) *ModelGatewayService {
	s.catalog = make(map[string]catalog.Entry, len(entries))
	for _, e := range entries {
		s.catalog[e.Manifest.PluginKey] = e
	}
	return s
}

// 设置平台自带 Sub2API 地址；指向这些地址的连接禁止使用 dedicated 管理级别。
func (s *ModelGatewayService) WithBundledBackends(urls []string) *ModelGatewayService {
	s.bundledKeys = nil
	for _, u := range urls {
		if k := domain.BackendHostKey(u); k != "" && !slices.Contains(s.bundledKeys, k) {
			s.bundledKeys = append(s.bundledKeys, k)
		}
	}
	return s
}

func (s *ModelGatewayService) bundledHost(keys ...string) bool {
	for _, k := range keys {
		if k != "" && slices.Contains(s.bundledKeys, k) {
			return true
		}
	}
	return false
}

func connectionHostKeys(p sqlc.ModelGatewayProvider) []string {
	var out []string
	for _, k := range []string{p.InferenceHostKey.String, p.ManagementHostKey.String, p.ManagementBackendKey} {
		if k != "" && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

// Returns boolean only in read-only platform scope to avoid cross-tenant leak (best-effort on URL key).
func (s *ModelGatewayService) backendShared(ctx context.Context, tenantID string, keys []string) (bool, error) {
	if len(keys) == 0 {
		return false, nil
	}
	var shared bool
	err := s.store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		shared, err = q.ModelGatewayBackendSharedAcrossTenants(ctx, sqlc.ModelGatewayBackendSharedAcrossTenantsParams{TenantID: tenantID, Keys: keys})
		return err
	})
	if err != nil {
		return false, fmt.Errorf("model gateway uniqueness check: %w", err)
	}
	return shared, nil
}

func (s *ModelGatewayService) scopeState(p sqlc.ModelGatewayProvider, dedicatedAllowed bool) domain.ManagementScopeState {
	return domain.ManagementScopeState{
		Scope: p.ManagementScope, Result: p.ManagementResult, DedicatedAllowed: dedicatedAllowed,
		Attested: p.DedicatedAttestedAt.Valid, Bundled: s.bundledHost(connectionHostKeys(p)...),
	}
}

type ProviderCapabilities struct {
	ProviderID, PluginKey, PluginVersion string
	AvailableTiers                       []string
	Items                                []domain.ConnectionCapability
	ManagementScope                      string
}

func (s *ModelGatewayService) connectionCapabilities(ctx context.Context, q *sqlc.Queries, tenantID string, p sqlc.ModelGatewayProvider) (ProviderCapabilities, error) {
	out := ProviderCapabilities{ProviderID: p.ID, PluginKey: p.PluginKey, PluginVersion: p.PluginVersion, ManagementScope: p.ManagementScope}
	entry, known := s.catalog[p.PluginKey]
	states, err := q.ListTenantModelGatewayPluginStates(ctx, tenantID)
	if err != nil {
		return out, err
	}
	state := domain.GatewayPluginState{Kind: p.ProviderKind, PlatformStatus: domain.GatewayPluginDenied}
	dedicatedAllowed := false
	for _, r := range states {
		if r.PluginKey == p.PluginKey {
			dedicatedAllowed = r.AllowDedicatedManagement
			state = domain.GatewayPluginState{
				Kind: p.ProviderKind, PlatformStatus: r.PlatformStatus, TenantDefault: r.TenantDefaultStatus, TenantStatus: r.TenantStatus.String,
				IntegrityFailed: slices.Contains(s.failedPlugins, p.PluginKey) || (known && !entry.Verified()),
			}
		}
	}
	external := p.ProviderKind == domain.GatewayKindExternal
	in := domain.ConnectionCapabilityInput{
		External: external, Active: p.Status == domain.GatewayStatusActive, AvailableTiers: domain.ExternalAvailableTiers(external, s.scopeState(p, dedicatedAllowed).Effective()),
		HasManagementCredential: p.ManagementSecretID.Valid, Plugin: state, Grants: p.ManagementGrants,
	}
	for _, c := range modelgateway.ManagementCapabilities {
		if domain.CapabilityGrantRequired(p.PluginKey, c) {
			in.NeedsGrant = append(in.NeedsGrant, c)
		}
	}
	if known {
		m := entry.Manifest
		out.PluginVersion = m.Version
		in.Supported, in.Declared, in.Verified = m.Capabilities, entry.Declared(), entry.Compatibility.VerifiedCapabilities
		in.Tiers = make(map[string]string, len(m.CapabilityTiers))
		for k, v := range m.CapabilityTiers {
			in.Tiers[k] = string(v)
		}
	}
	out.AvailableTiers = in.AvailableTiers
	out.Items = domain.EffectiveConnectionCapabilities(in, modelgateway.DataPlaneCapabilities, modelgateway.ManagementCapabilities)
	return out, nil
}

func (s *ModelGatewayService) ProviderCapabilities(ctx context.Context, id string) (*ProviderCapabilities, error) {
	var out ProviderCapabilities
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		p, err := loadGatewayProvider(ctx, q, tenantID, id, false)
		if err != nil {
			return err
		}
		out, err = s.connectionCapabilities(ctx, q, tenantID, p)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *ModelGatewayService) ExternalQuota(ctx context.Context, id string) (gateway.ManagementResult, error) {
	return s.externalRead(ctx, gateway.ManagementRequest{Op: domain.GatewayManageQuotaRead}, id, "getModelGatewayProviderExternalQuota")
}

func (s *ModelGatewayService) ExternalPricing(ctx context.Context, id string) (gateway.ManagementResult, error) {
	return s.externalRead(ctx, gateway.ManagementRequest{Op: domain.GatewayManagePricingRead}, id, "getModelGatewayProviderExternalPricing")
}

func (s *ModelGatewayService) ExternalRoutes(ctx context.Context, id string) (gateway.ManagementResult, error) {
	return s.externalRead(ctx, gateway.ManagementRequest{Op: domain.GatewayManageRoutesRead}, id, "getModelGatewayProviderExternalRoutes")
}

func (s *ModelGatewayService) ExternalAccounts(ctx context.Context, id string) (gateway.ManagementResult, error) {
	return s.externalRead(ctx, gateway.ManagementRequest{Op: domain.GatewayManageAccountsRead}, id, "getModelGatewayProviderExternalAccounts")
}

type ExternalUsageFilter struct {
	RequestID, TokenName string
}

func (s *ModelGatewayService) ExternalUsage(ctx context.Context, id string, from, to *time.Time, f ExternalUsageFilter) (gateway.ManagementResult, error) {
	// the caller's role first: a member gets 403 / an outsider 404 whatever the range
	_, pr, err := scopeAndPrincipal(ctx)
	if err != nil {
		return gateway.ManagementResult{}, err
	}
	if err := authz.CanTenant(pr, authz.ModelGatewayManage); err != nil {
		return gateway.ManagementResult{}, fmt.Errorf("model gateway: %w", err)
	}
	start, end, err := domain.ExternalUsageRange(from, to, s.now())
	if err != nil {
		return gateway.ManagementResult{}, gatewayFieldErr(err)
	}
	if !domain.ValidExternalUsageFilter(f.RequestID, "") {
		return gateway.ManagementResult{}, invalidArgument("request_id", errors.New("request_id must be at most 128 printable characters without spaces"))
	}
	if !domain.ValidExternalUsageFilter("", f.TokenName) {
		return gateway.ManagementResult{}, invalidArgument("token_name", errors.New("token_name must be at most 128 printable characters"))
	}
	return s.externalRead(ctx, gateway.ManagementRequest{
		Op: domain.GatewayManageUsageRead, From: start.Format(time.DateOnly), To: end.Format(time.DateOnly),
		RequestID: f.RequestID, TokenName: f.TokenName,
	}, id, "getModelGatewayProviderExternalUsage")
}

func (s *ModelGatewayService) externalRead(ctx context.Context, req gateway.ManagementRequest, id, action string) (gateway.ManagementResult, error) {
	call, err := s.externalCall(ctx, req, id)
	if err != nil {
		return gateway.ManagementResult{}, err
	}
	params := externalReadParams(req.Op, call.res)
	if req.RequestID != "" || req.TokenName != "" {
		params["filtered"] = true
	}
	if call.shared {
		params["shared_backend"] = true
	}
	if err := s.store.WithScope(ctx, call.scope, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{Action: action, ResourceType: "model_gateway_provider", ResourceID: id, Params: params})
	}); err != nil {
		return gateway.ManagementResult{}, fmt.Errorf("model gateway: %w", err)
	}
	return call.res, nil
}

type externalCallResult struct {
	res    gateway.ManagementResult
	scope  store.Scope
	shared bool
}

func (s *ModelGatewayService) externalCall(ctx context.Context, req gateway.ManagementRequest, id string) (externalCallResult, error) {
	sc, pr, err := scopeAndPrincipal(ctx)
	if err != nil {
		return externalCallResult{}, err
	}
	if err := authz.CanTenant(pr, authz.ModelGatewayManage); err != nil {
		return externalCallResult{}, fmt.Errorf("model gateway: %w", err)
	}
	return s.externalCallAs(ctx, store.Scope{TenantID: sc.TenantID, UserID: pr.UserID}, req, id)
}

// Precondition: caller is already authorized for scope.TenantID (used by system periodic sync without a principal).
func (s *ModelGatewayService) externalCallAs(ctx context.Context, scope store.Scope, req gateway.ManagementRequest, id string) (externalCallResult, error) {
	op := req.Op
	var err error
	var capability, reconcile domain.ConnectionCapability
	var hasManagement bool
	var caps ProviderCapabilities
	var hostKeys []string
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		p, err := loadGatewayProvider(ctx, q, scope.TenantID, id, false)
		if err != nil {
			return err
		}
		if caps, err = s.connectionCapabilities(ctx, q, scope.TenantID, p); err != nil {
			return err
		}
		hasManagement, hostKeys = p.ManagementSecretID.Valid, connectionHostKeys(p)
		for _, c := range caps.Items {
			switch c.Name {
			case op:
				capability = c
			case domain.GatewayManageUsageReconcile:
				reconcile = c
			}
		}
		return nil
	}); err != nil {
		return externalCallResult{}, fmt.Errorf("model gateway: %w", err)
	}
	// Re-check cross-tenant uniqueness on every read using a dedicated credential; any conflict blocks it.
	dedicated := slices.Contains(caps.AvailableTiers, domain.GatewayTierDedicated) && capability.Status == domain.GatewayCapabilitySupported &&
		(capability.Tier == domain.GatewayTierDedicated || capability.Tier == domain.GatewayTierSelf ||
			(op == domain.GatewayManageUsageRead && reconcile.Status == domain.GatewayCapabilitySupported && reconcile.Tier == domain.GatewayTierDedicated))
	shared := false
	if dedicated {
		if shared, err = s.backendShared(ctx, scope.TenantID, hostKeys); err != nil {
			return externalCallResult{}, err
		}
	}
	var res gateway.ManagementResult
	switch {
	case capability.Status != domain.GatewayCapabilitySupported:
		res = gateway.ManagementResult{ErrorClass: domain.UnavailableCapabilityClass(capability, hasManagement), CheckedAt: s.now().UTC()}
	case shared && capability.Tier != domain.GatewayTierInference:
		res = gateway.ManagementResult{ErrorClass: domain.GatewayIsolationRequired, CheckedAt: s.now().UTC()}
	default:
		req.Dedicated = dedicated && !shared
		if s.manager == nil {
			return externalCallResult{}, errGatewayTestUnavailable
		}
		req.ConnectionTestRequest = gateway.ConnectionTestRequest{TenantID: scope.TenantID, ProviderID: id}
		res, err = s.manager.ManageModelConnection(ctx, req)
		if err := gatewayCallError(err); err != nil {
			return externalCallResult{}, err
		}
	}
	return externalCallResult{res: res, scope: scope, shared: shared}, nil
}

// Audit metadata whitelist only: never include figures, model/group names, request IDs, addresses, or credentials.
func externalReadParams(op string, res gateway.ManagementResult) map[string]any {
	params := map[string]any{"capability": op, "ok": res.OK}
	if res.ErrorClass != "" {
		params["error_class"] = res.ErrorClass
	}
	var warnings []string
	switch {
	case res.Quota != nil:
		warnings = res.Quota.Warnings
		params["windows"] = len(res.Quota.Windows)
	case res.Usage != nil:
		warnings = res.Usage.Warnings
		params["days"], params["models"] = len(res.Usage.Daily), len(res.Usage.Models)
	case res.Pricing != nil:
		warnings = res.Pricing.Warnings
		params["multipliers"], params["models"] = len(res.Pricing.Multipliers), len(res.Pricing.Models)
	case res.Routes != nil:
		warnings = res.Routes.Warnings
		params["groups"], params["models"] = len(res.Routes.Groups), len(res.Routes.Models)
	case res.Accounts != nil:
		warnings = res.Accounts.Warnings
		params["accounts"], params["truncated"] = len(res.Accounts.Accounts), res.Accounts.Truncated
	}
	if res.Usage != nil {
		params["requests"] = len(res.Usage.Requests)
	}
	if res.Quota != nil && len(res.Quota.Accounts) > 0 {
		params["accounts"] = len(res.Quota.Accounts)
	}
	if res.RequestsErrorClass != "" {
		params["requests_error_class"] = res.RequestsErrorClass
	}
	if res.UserQuota != nil {
		params["user_quota"] = true
	} else if res.UserQuotaErrorClass != "" {
		params["user_quota_error_class"] = res.UserQuotaErrorClass
	}
	if slices.Contains(warnings, modelgateway.WarningVersionMismatch) {
		params["version_mismatch"] = true
	}
	return params
}

func (s *ModelGatewayService) offeredTiers(pluginKey string) []string {
	e, ok := s.catalog[pluginKey]
	if !ok {
		return nil
	}
	var out []string
	for _, t := range e.Manifest.CapabilityTiers {
		if !slices.Contains(out, string(t)) {
			out = append(out, string(t))
		}
	}
	slices.Sort(out)
	return out
}

// Must exceed Gateway's 10s probe timeout.
const managementProbeTimeout = 15 * time.Second

func (s *ModelGatewayService) probeAfterSave(ctx context.Context, v *GatewayProvider) (*GatewayProvider, error) {
	sc, pr, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: pr.UserID}
	if err := s.probeManagement(ctx, scope, sc.TenantID, v.ID, false); err != nil {
		s.log().WarnContext(ctx, "model gateway management scope probe", "tenant_id", sc.TenantID, "provider_id", v.ID, "error", err)
	}
	var out *GatewayProvider
	err = s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		p, err := loadGatewayProvider(ctx, q, sc.TenantID, v.ID, false)
		if err != nil {
			return err
		}
		out, err = gatewayProviderView(ctx, q, p)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("model gateway: %w", err)
	}
	return out, nil
}

func (s *ModelGatewayService) CheckManagement(ctx context.Context, id string) (*GatewayProvider, error) {
	if err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		p, err := loadGatewayProvider(ctx, q, tenantID, id, false)
		if err != nil {
			return err
		}
		if p.ManagementScope == domain.GatewayManagementScopeNone || !p.ManagementSecretID.Valid {
			return errs.New(errs.CodeInvalidState, "the connection has no management scope to check").
				WithDetails(map[string]any{"field": "management_scope"})
		}
		if p.ManagementScope != domain.GatewayManagementScopeDedicated {
			return nil
		}
		// the global credential is not decrypted for a probe while the platform disallows dedicated management
		row, err := q.GetTenantModelGatewayPluginState(ctx, sqlc.GetTenantModelGatewayPluginStateParams{TenantID: tenantID, PluginKey: p.PluginKey})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if !row.AllowDedicatedManagement {
			return errs.New(errs.CodeModelGatewayDedicatedNotAllowed, "the platform does not allow dedicated management for this plugin").
				WithDetails(map[string]any{"reason": "platform_disallowed", "plugin_key": p.PluginKey})
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if s.manager == nil {
		return nil, errGatewayTestUnavailable
	}
	sc, pr, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.probeManagement(ctx, store.Scope{TenantID: sc.TenantID, UserID: pr.UserID}, sc.TenantID, id, true); err != nil {
		return nil, fmt.Errorf("model gateway: %w", err)
	}
	return s.GetProvider(ctx, id)
}

// Probes via Gateway and CAS-writes only if unchanged; stores backend user ID only (never name).
func (s *ModelGatewayService) probeManagement(ctx context.Context, scope store.Scope, tenantID, id string, strict bool) error {
	// A committed save still needs its probe result; an explicit re-check follows the caller's cancellation.
	if !strict {
		ctx = context.WithoutCancel(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, managementProbeTimeout)
	defer cancel()
	var snap sqlc.GetModelGatewayManagementProbeStateRow
	err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		var err error
		snap, err = q.GetModelGatewayManagementProbeState(ctx, sqlc.GetModelGatewayManagementProbeStateParams{TenantID: tenantID, ID: id})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load management probe state of %s: %w", id, err)
	}
	if snap.ManagementScope == domain.GatewayManagementScopeNone {
		return nil
	}
	result, identity, backendKey := domain.GatewayManagementProbeUnavailable, "", ""
	grants := []string{}
	if s.manager != nil {
		res, err := s.manager.ManageModelConnection(ctx, gateway.ManagementRequest{
			ConnectionTestRequest: gateway.ConnectionTestRequest{TenantID: tenantID, ProviderID: id}, Op: domain.GatewayManageScopeProbe,
		})
		switch {
		case errors.Is(err, gateway.ErrModelConnectionNotFound):
			return nil
		case err != nil && strict:
			return gatewayCallError(err)
		case err != nil:
			s.log().WarnContext(ctx, "model gateway management scope probe unavailable", "tenant_id", tenantID, "provider_id", id, "error", err)
		case res.OK && res.Identity != nil && snap.ManagementScope == domain.GatewayManagementScopeDedicated:
			identity = modelgateway.CleanLabel(res.Identity.ID, 128)
			backendKey = domain.BackendIdentityKey(res.Identity.BackendAddress)
			ref := ""
			if domain.DedicatedScopeRefRequired(snap.PluginKey) {
				ref = snap.ExternalScopeRef
			}
			keys := []string{snap.InferenceHostKey.String, snap.ManagementHostKey.String, backendKey}
			shared, err := s.backendShared(ctx, tenantID, slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return k == "" }))
			if err != nil {
				return err
			}
			result = domain.DedicatedProbeResult(res.Identity.Privileged, identity, ref, s.bundledHost(keys...), shared)
		case res.OK && res.Identity != nil:
			identity = modelgateway.CleanLabel(res.Identity.ID, 128)
			result = domain.ManagementProbeResult(identity, res.Identity.Name, res.Identity.Privileged, snap.ExternalScopeRef)
		default:
			result = domain.ManagementProbeFailure(res.ErrorClass)
		}
		// Extra probe-confirmed perms (e.g. New API PAT api_key:reveal) are stored only with a confirmed scope.
		if result == domain.GatewayManagementProbeOK && res.Identity != nil {
			for _, g := range res.Identity.Grants {
				if g == modelgateway.GrantTokenIssue && !slices.Contains(grants, g) {
					grants = append(grants, g)
				}
			}
		}
	}
	return s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		n, err := q.RecordModelGatewayManagementProbe(ctx, sqlc.RecordModelGatewayManagementProbeParams{
			TenantID: tenantID, ID: id, ManagementIdentity: identity, ManagementResult: result, ManagementBackendKey: backendKey,
			ManagementCheckedAt: ts(s.now().UTC()), ManagementScope: snap.ManagementScope, ExternalScopeRef: snap.ExternalScopeRef,
			ManagementGrants:  grants,
			ManagementBaseUrl: snap.ManagementBaseUrl, ManagementSecretID: snap.ManagementSecretID, SecretUpdatedAt: snap.SecretUpdatedAt,
		})
		if err != nil || n == 0 {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "checkModelGatewayProviderManagement", ResourceType: "model_gateway_provider", ResourceID: id,
			Params: map[string]any{"management_scope": snap.ManagementScope, "result": result, "grants": grants},
		})
	})
}
