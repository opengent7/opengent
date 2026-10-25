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

// 外部连接的管理通道（plan-model-gateway-plugins.md §6.1.1）：连接的有效能力（只读控制面数据）与经 Gateway 实时读取后端上报的额度、
// 用量与价格。读取结果只返回给租户管理员，不写入 OpenGent 账本、不缓存；审计只记能力、结果分类与数量。

// ModelManagementReader 经 Gateway 的内部端点执行管理读取（*gateway.ConnectionTestClient 满足）。
type ModelManagementReader interface {
	// ManageModelConnection 读取后端管理数据或执行托管轮换，只返回允许公开的结果元数据。
	ManageModelConnection(ctx context.Context, req gateway.ManagementRequest) (gateway.ManagementResult, error)
}

// WithManagementReader 设置管理读取的执行方（与连接测试同一个 Gateway 客户端）；未设置时能力可用的读取返回 UNAVAILABLE。
func (s *ModelGatewayService) WithManagementReader(m ModelManagementReader) *ModelGatewayService {
	s.manager = m
	return s
}

// WithPluginCatalog 设置插件目录（catalog.LoadWithPolicy 的结果），用于计算连接的有效能力；组装时调用一次。
func (s *ModelGatewayService) WithPluginCatalog(entries []catalog.Entry) *ModelGatewayService {
	s.catalog = make(map[string]catalog.Entry, len(entries))
	for _, e := range entries {
		s.catalog[e.Manifest.PluginKey] = e
	}
	return s
}

// WithBundledBackends 设置平台自带的 Sub2API 的地址（部署配置 model_gateway.bundled_sub2api_urls）：指向它们的连接不能使用 dedicated
// 级别（产品决定 165）。组装时调用一次。
func (s *ModelGatewayService) WithBundledBackends(urls []string) *ModelGatewayService {
	s.bundledKeys = nil
	for _, u := range urls {
		if k := domain.BackendHostKey(u); k != "" && !slices.Contains(s.bundledKeys, k) {
			s.bundledKeys = append(s.bundledKeys, k)
		}
	}
	return s
}

// bundledHost reports whether any of the host keys is a platform-bundled backend.
func (s *ModelGatewayService) bundledHost(keys ...string) bool {
	for _, k := range keys {
		if k != "" && slices.Contains(s.bundledKeys, k) {
			return true
		}
	}
	return false
}

// connectionHostKeys are a connection's comparison keys for the isolation checks: the inference and management
// hosts and the backend's own reported address (dedicated probe).
func connectionHostKeys(p sqlc.ModelGatewayProvider) []string {
	var out []string
	for _, k := range []string{p.InferenceHostKey.String, p.ManagementHostKey.String, p.ManagementBackendKey} {
		if k != "" && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

// backendShared runs the cross-tenant uniqueness check (plan §6.1.1, D1): whether a connection of another tenant
// uses any of the keys. It reads in a read-only platform-scope transaction and returns a boolean only; best
// effort (DNS aliases, other ports or an IP for a name get other keys).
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

// scopeState is the connection's management scope state for the effective tier: the platform switch of its
// plugin, the tenant's attestation and whether it points at the platform-bundled Sub2API.
func (s *ModelGatewayService) scopeState(p sqlc.ModelGatewayProvider, dedicatedAllowed bool) domain.ManagementScopeState {
	return domain.ManagementScopeState{
		Scope: p.ManagementScope, Result: p.ManagementResult, DedicatedAllowed: dedicatedAllowed,
		Attested: p.DedicatedAttestedAt.Valid, Bundled: s.bundledHost(connectionHostKeys(p)...),
	}
}

// ProviderCapabilities 是连接的有效能力。
type ProviderCapabilities struct {
	ProviderID, PluginKey, PluginVersion string
	AvailableTiers                       []string
	Items                                []domain.ConnectionCapability
	// ManagementScope 是连接申请的管理级别（用于判断读取是否会用到全局凭据）。
	ManagementScope string
}

// connectionCapabilities computes a connection's effective capabilities from the plugin catalog, the tenant's
// plugin state and the connection (no Gateway call).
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

// ProviderCapabilities 返回连接的有效能力（租户管理员，`GET …/capabilities`）：只读控制面数据，不调用 Gateway，不写审计。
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

// ExternalQuota 读取后端上报的额度（`GET …/external-quota`）。
func (s *ModelGatewayService) ExternalQuota(ctx context.Context, id string) (gateway.ManagementResult, error) {
	return s.externalRead(ctx, gateway.ManagementRequest{Op: domain.GatewayManageQuotaRead}, id, "getModelGatewayProviderExternalQuota")
}

// ExternalPricing 读取后端上报的价格与倍率（`GET …/external-pricing`）。
func (s *ModelGatewayService) ExternalPricing(ctx context.Context, id string) (gateway.ManagementResult, error) {
	return s.externalRead(ctx, gateway.ManagementRequest{Op: domain.GatewayManagePricingRead}, id, "getModelGatewayProviderExternalPricing")
}

// ExternalRoutes 读取后端的分组与可用模型（`GET …/external-routes`，routes.read）。
func (s *ModelGatewayService) ExternalRoutes(ctx context.Context, id string) (gateway.ManagementResult, error) {
	return s.externalRead(ctx, gateway.ManagementRequest{Op: domain.GatewayManageRoutesRead}, id, "getModelGatewayProviderExternalRoutes")
}

// ExternalAccounts 读取后端的上游账户 / 渠道（`GET …/external-accounts`，accounts.read，dedicated）。
func (s *ModelGatewayService) ExternalAccounts(ctx context.Context, id string) (gateway.ManagementResult, error) {
	return s.externalRead(ctx, gateway.ManagementRequest{Op: domain.GatewayManageAccountsRead}, id, "getModelGatewayProviderExternalAccounts")
}

// ExternalUsageFilter 是后端用量读取中请求明细的筛选（只对提供请求明细的后端有意义）。
type ExternalUsageFilter struct {
	RequestID, TokenName string
}

// ExternalUsage 读取后端上报的用量（`GET …/external-usage`）：日期范围按 domain.ExternalUsageRange 校验与补全，请求明细的筛选按
// domain.ValidExternalUsageFilter 校验。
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

// externalRead is the common part of the backend-reported reads: the caller is a tenant admin and the
// connection belongs to the tenant (404 otherwise); a capability not effective for the connection answers its
// class without calling the Gateway; otherwise the Gateway reads (UNAVAILABLE without one). Every completed
// read writes an audit entry with the capability, result class and counts only.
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

// externalCallResult is a completed management call: its result, the caller's tenant scope and whether the
// cross-tenant uniqueness check stopped a dedicated read.
type externalCallResult struct {
	res    gateway.ManagementResult
	scope  store.Scope
	shared bool
}

// externalCall checks the caller and the capability and runs the management call (no audit): see externalRead.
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

// externalCallAs is externalCall for a caller already authorised in scope (scope.TenantID is the connection's tenant):
// the periodic backend cost sync (item 202) runs it as the system without a principal.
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
	// a read that would use the global (dedicated) credential: the capability needs dedicated, or a self-tier
	// capability read on a dedicated connection, or the usage read with dedicated request details (Sub2API). The
	// uniqueness check runs again on every such read; a conflict found since the probe stops it.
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
		// the Gateway uses the dedicated (global) credential only when the control plane confirmed the isolation now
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

// externalReadParams are a read's audit parameters: the capability, the result class, whether the backend
// version differed and counts — never the figures, model names, group names, request IDs, addresses or
// credentials.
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

// offeredTiers are the management tiers the plugin's manifest names (capability_tiers); none for an unknown
// plugin.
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

// managementProbeTimeout bounds a scope probe run on save (the Gateway's own limit is 10 s).
const managementProbeTimeout = 15 * time.Second

// probeAfterSave runs the scope probe of a connection just saved with a requested management scope and returns
// the connection as it is afterwards. The save has committed: a probe that cannot run leaves the result
// unavailable (or pending), never fails the save.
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

// CheckManagement 重新探测连接的管理级别（租户管理员，`:check-management`）：连接没有申请级别时为 INVALID_STATE；部署未开启模型网关或
// Gateway 不可达时为 UNAVAILABLE（不改动已有结果）；否则写入新的探测结果并返回连接。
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

// probeManagement runs one scope probe and records its result: it snapshots the connection's requested scope,
// backend identity reference, management address and credential; asks the Gateway for the identity behind the
// credential (op scope.probe); compares it with external_scope_ref (domain.ManagementProbeResult); and writes the
// result only if nothing it rests on changed meanwhile (a later save probes on its own). The identity kept is the
// backend user's ID (never its name); the audit entry carries the scope and result only. An unreachable Gateway
// is recorded as unavailable, or with strict (an explicit re-check) returned as UNAVAILABLE leaving the result.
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
		return nil // no management credential (removed meanwhile): nothing to probe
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
			return nil // deleted meanwhile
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
		// the credential's extra permissions the probe confirmed (tokens.issue: a New API PAT with api_key:reveal), kept
		// only with a confirmed scope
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
			Action: "probeModelGatewayProviderManagement", ResourceType: "model_gateway_provider", ResourceID: id,
			Params: map[string]any{"management_scope": snap.ManagementScope, "result": result, "grants": grants},
		})
	})
}
