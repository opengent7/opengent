package service

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/catalog"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 外部连接的管理通道（plan-model-gateway-plugins.md §6.1.1）：连接的有效能力（只读控制面数据）与经 Gateway 实时读取后端上报的额度、
// 用量与价格。读取结果只返回给租户管理员，不写入 OpenGent 账本、不缓存；审计只记能力、结果分类与数量。

// ModelManagementReader 经 Gateway 的内部端点执行管理读取（*gateway.ConnectionTestClient 满足）。
type ModelManagementReader interface {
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

// ProviderCapabilities 是连接的有效能力。
type ProviderCapabilities struct {
	ProviderID, PluginKey, PluginVersion string
	AvailableTiers                       []string
	Items                                []domain.ConnectionCapability
}

// connectionCapabilities computes a connection's effective capabilities from the plugin catalog, the tenant's
// plugin state and the connection (no Gateway call).
func (s *ModelGatewayService) connectionCapabilities(ctx context.Context, q *sqlc.Queries, tenantID string, p sqlc.ModelGatewayProvider) (ProviderCapabilities, error) {
	out := ProviderCapabilities{ProviderID: p.ID, PluginKey: p.PluginKey, PluginVersion: p.PluginVersion}
	entry, known := s.catalog[p.PluginKey]
	states, err := q.ListTenantModelGatewayPluginStates(ctx, tenantID)
	if err != nil {
		return out, err
	}
	state := domain.GatewayPluginState{Kind: p.ProviderKind, PlatformStatus: domain.GatewayPluginDenied}
	for _, r := range states {
		if r.PluginKey == p.PluginKey {
			state = domain.GatewayPluginState{
				Kind: p.ProviderKind, PlatformStatus: r.PlatformStatus, TenantDefault: r.TenantDefaultStatus, TenantStatus: r.TenantStatus.String,
				IntegrityFailed: slices.Contains(s.failedPlugins, p.PluginKey) || (known && !entry.Verified()),
			}
		}
	}
	external := p.ProviderKind == domain.GatewayKindExternal
	in := domain.ConnectionCapabilityInput{
		External: external, Active: p.Status == domain.GatewayStatusActive, AvailableTiers: domain.ExternalAvailableTiers(external),
		HasManagementCredential: p.ManagementSecretID.Valid, Plugin: state,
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
	return s.externalRead(ctx, id, domain.GatewayManageQuotaRead, "getModelGatewayProviderExternalQuota", "", "")
}

// ExternalPricing 读取后端上报的价格与倍率（`GET …/external-pricing`）。
func (s *ModelGatewayService) ExternalPricing(ctx context.Context, id string) (gateway.ManagementResult, error) {
	return s.externalRead(ctx, id, domain.GatewayManagePricingRead, "getModelGatewayProviderExternalPricing", "", "")
}

// ExternalUsage 读取后端上报的用量（`GET …/external-usage`）：日期范围按 domain.ExternalUsageRange 校验与补全。
func (s *ModelGatewayService) ExternalUsage(ctx context.Context, id string, from, to *time.Time) (gateway.ManagementResult, error) {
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
	return s.externalRead(ctx, id, domain.GatewayManageUsageRead, "getModelGatewayProviderExternalUsage",
		start.Format(time.DateOnly), end.Format(time.DateOnly))
}

// externalRead is the common part of the backend-reported reads: the caller is a tenant admin and the
// connection belongs to the tenant (404 otherwise); a capability not effective for the connection answers its
// class without calling the Gateway; otherwise the Gateway reads (UNAVAILABLE without one). Every completed
// read writes an audit entry with the capability, result class and counts only.
func (s *ModelGatewayService) externalRead(ctx context.Context, id, op, action, from, to string) (gateway.ManagementResult, error) {
	sc, pr, err := scopeAndPrincipal(ctx)
	if err != nil {
		return gateway.ManagementResult{}, err
	}
	if err := authz.CanTenant(pr, authz.ModelGatewayManage); err != nil {
		return gateway.ManagementResult{}, fmt.Errorf("model gateway: %w", err)
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: pr.UserID}
	var capability domain.ConnectionCapability
	var hasManagement bool
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		p, err := loadGatewayProvider(ctx, q, sc.TenantID, id, false)
		if err != nil {
			return err
		}
		caps, err := s.connectionCapabilities(ctx, q, sc.TenantID, p)
		if err != nil {
			return err
		}
		hasManagement = p.ManagementSecretID.Valid
		for _, c := range caps.Items {
			if c.Name == op {
				capability = c
			}
		}
		return nil
	}); err != nil {
		return gateway.ManagementResult{}, fmt.Errorf("model gateway: %w", err)
	}
	var res gateway.ManagementResult
	if capability.Status != domain.GatewayCapabilitySupported {
		res = gateway.ManagementResult{ErrorClass: domain.UnavailableCapabilityClass(capability, hasManagement), CheckedAt: s.now().UTC()}
	} else {
		if s.manager == nil {
			return gateway.ManagementResult{}, errGatewayTestUnavailable
		}
		res, err = s.manager.ManageModelConnection(ctx, gateway.ManagementRequest{
			ConnectionTestRequest: gateway.ConnectionTestRequest{TenantID: sc.TenantID, ProviderID: id}, Op: op, From: from, To: to,
		})
		if err := gatewayCallError(err); err != nil {
			return gateway.ManagementResult{}, err
		}
	}
	params := externalReadParams(op, res)
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{Action: action, ResourceType: "model_gateway_provider", ResourceID: id, Params: params})
	}); err != nil {
		return gateway.ManagementResult{}, fmt.Errorf("model gateway: %w", err)
	}
	return res, nil
}

// externalReadParams are a read's audit parameters: the capability, the result class, whether the backend
// version differed and counts — never the figures, model names, addresses or credentials.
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
		params["multipliers"] = len(res.Pricing.Multipliers)
	}
	if slices.Contains(warnings, modelgateway.WarningVersionMismatch) {
		params["version_mismatch"] = true
	}
	return params
}
