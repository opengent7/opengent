package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const DefaultNPMRegistry = "https://registry.npmjs.org/"

// 凭据不单独下发，由 Runtime Agent 从同类型模型供应商派生认证变量。
type ACPDelivery struct {
	store    Store
	registry string
	logger   *slog.Logger
}

func acpGatewayProtocol(providerType string) string {
	if providerType == "anthropic" {
		return adapter.GatewayAnthropic
	}
	return adapter.GatewayChat
}

func acpGatewayOnlyMissing(requiredType string, ok bool, reason string, gatewayProtocols map[string]bool) bool {
	return requiredType != "" && (ok || reason == domain.ACPSkipModelProviderMissing) && !gatewayProtocols[acpGatewayProtocol(requiredType)]
}

func NewACPDelivery(s Store, registry string, logger *slog.Logger) *ACPDelivery {
	if registry == "" {
		registry = DefaultNPMRegistry
	}
	return &ACPDelivery{store: s, registry: registry, logger: logger}
}

func (d *ACPDelivery) Registry() string { return d.registry }

// 已启用但不可下发时不阻塞启动；旧镜像不含该 Agent 时仅记日志不发警告。
func (d *ACPDelivery) InstanceAgents(ctx context.Context, inst sqlc.AgentInstance, providerTypes []string) ([]adapter.ACPAgent, error) {
	return d.instanceAgents(ctx, inst, providerTypes, nil)
}

// 网关专用模式下仅匹配同协议网关条目（openai 的 responses 条目不服务 chat 协议）。
func (d *ACPDelivery) InstanceAgentsForConfig(ctx context.Context, inst sqlc.AgentInstance, cfg runtimeagent.ConfigRequest) ([]adapter.ACPAgent, error) {
	if !cfg.ModelGatewayOnly {
		return d.instanceAgents(ctx, inst, TypesOf(cfg.ModelProviders), nil)
	}
	gw := &acpGatewayOnly{protocols: map[string]bool{}, reason: noModelRouteNoRouteGroup}
	if cfg.ModelGatewayUnavailable {
		gw.reason = noModelRouteGatewayUnavailable
	}
	for _, p := range cfg.ModelProviders {
		if p.Gateway != "" {
			gw.protocols[p.Gateway] = true
		}
	}
	return d.instanceAgents(ctx, inst, TypesOf(cfg.ModelProviders), gw)
}

type acpGatewayOnly struct {
	protocols map[string]bool
	reason    string
}

func (d *ACPDelivery) instanceAgents(ctx context.Context, inst sqlc.AgentInstance, providerTypes []string, gw *acpGatewayOnly) ([]adapter.ACPAgent, error) {
	var out []adapter.ACPAgent
	err := d.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		candidates, err := tenantACPAgents(ctx, q, inst.TenantID)
		if err != nil || len(candidates) == 0 {
			return err
		}
		var features []string
		if inst.RuntimeVersionID != "" {
			features, err = q.GetRuntimeVersionFeatures(ctx, inst.RuntimeVersionID)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		for _, c := range candidates {
			ok, reason := domain.ACPDelivery(domain.ACPDeliveryInput{
				Key: c.agent.Key, Enabled: c.enabled, RuntimeFeatures: features, Version: c.version, Packages: c.packages,
				RequiredProviderType: c.spec.ModelProviderType, ProviderTypes: providerTypes,
			})
			if gw != nil && acpGatewayOnlyMissing(c.spec.ModelProviderType, ok, reason, gw.protocols) {
				d.logger.WarnContext(ctx, "acp agent not delivered", "instance_id", inst.ID, "agent", c.agent.Key, "reason", lifecycle.WarningNoModelRoute)
				if err := lifecycle.EmitInstanceWarning(ctx, q, inst,
					noModelRouteWarning(c.agent.Key, acpGatewayProtocol(c.spec.ModelProviderType), gw.reason)); err != nil {
					return err
				}
				continue
			}
			if !ok {
				if reason == "" {
					continue
				}
				if reason == domain.ACPSkipRuntimeUnsupported {
					d.logger.InfoContext(ctx, "acp agent not delivered", "instance_id", inst.ID, "agent", c.agent.Key, "reason", reason)
					continue
				}
				d.logger.WarnContext(ctx, "acp agent not delivered", "instance_id", inst.ID, "agent", c.agent.Key, "reason", reason)
				if err := lifecycle.EmitInstanceWarning(ctx, q, inst, map[string]any{
					"code": lifecycle.WarningACPAgentUnavailable, "agent": c.agent.Key, "reason": reason,
				}); err != nil {
					return err
				}
				continue
			}
			out = append(out, d.agentOf(c))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("acp agents of %s: %w", inst.ID, err)
	}
	return out, nil
}

func (d *ACPDelivery) agentOf(c acpCandidate) adapter.ACPAgent {
	a := adapter.ACPAgent{
		Key: c.agent.Key, DisplayName: c.agent.DisplayName, Version: c.version,
		Args: append([]string{}, c.spec.Args...), AuthMethodID: c.spec.AuthMethodID,
		ModelProviderType: c.spec.ModelProviderType, Wrapper: c.spec.Wrapper,
	}
	if c.packages.NPM != "" {
		a.Package = adapter.ACPPackage{NPM: c.packages.NPM, Integrity: c.packages.Integrity, Registry: d.registry}
		return a
	}
	a.Package.Binary = map[string]adapter.ACPBinaryArtifact{}
	for platform, b := range c.packages.Binary {
		a.Package.Binary[platform] = adapter.ACPBinaryArtifact{URL: b.URL, SHA256: b.SHA256, Command: b.Command}
	}
	return a
}

type acpCandidate struct {
	agent    sqlc.AgentDefinition
	spec     domain.ACPSpec
	enabled  bool
	version  string
	packages domain.AgentPackages
}

func tenantACPAgents(ctx context.Context, q *sqlc.Queries, tenantID string) ([]acpCandidate, error) {
	agents, err := q.ListAgentDefinitions(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := q.ListTenantAgents(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	byAgent := map[string]sqlc.TenantAgent{}
	for _, r := range rows {
		byAgent[r.AgentID] = r
	}
	tpRows, err := q.ListTenantProviders(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	tpByACP := map[string]sqlc.TenantProvider{}
	for _, tp := range tpRows {
		if tp.Driver == domain.ProviderDriverACPRegistry && tp.AcpKey != "" {
			tpByACP[tp.AcpKey] = tp
		}
	}
	var versions []sqlc.AgentVersion
	var out []acpCandidate
	for _, a := range agents {
		if a.Kind != domain.AgentKindACP {
			continue
		}
		spec, err := ACPSpecOf(a)
		if err != nil {
			return nil, err
		}
		if spec == nil {
			continue
		}
		row, configured := byAgent[a.ID]
		enabled := domain.TenantAgentEnabled(a.Kind, configured, row.Enabled)
		if tp, ok := tpByACP[a.Key]; ok {
			enabled = tp.Enabled
		}
		c := acpCandidate{agent: a, spec: *spec, enabled: enabled}
		if c.enabled {
			if versions == nil {
				if versions, err = q.ListAllAgentVersions(ctx); err != nil {
					return nil, err
				}
			}
			pinned := ""
			if row.PinnedVersionID.Valid {
				pinned = row.PinnedVersionID.String
			}
			c.version = domain.EffectiveAgentVersion(agentVersionRefs(versions, a.ID), pinned)
			for _, v := range versions {
				if v.AgentID == a.ID && v.Version == c.version && c.version != "" {
					if c.packages, err = PackagesOf(v); err != nil {
						return nil, err
					}
				}
			}
		}
		out = append(out, c)
	}
	return out, nil
}

func TypesOf(providers []adapter.ModelProvider) []string {
	out := make([]string, 0, len(providers))
	for _, p := range providers {
		out = append(out, p.Type)
	}
	return out
}
