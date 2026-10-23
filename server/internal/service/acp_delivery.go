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

// DefaultNPMRegistry 是 ACP Agent npm 制品的默认来源（config agents.npm_registry）。
const DefaultNPMRegistry = "https://registry.npmjs.org/"

// ACPDelivery 决定实例启动时下发哪些经审核的 ACP Agent（M6 A2，D-074，plan-m6-p2.md 第八节）：租户启用、有生效的
// 发布版本与制品、实例的 Runtime 声明了 acp:<key>，且本次下发的模型供应商中有所需的类型。凭据不单独下发，Runtime
// Agent 从同类型的模型供应商（默认代换方式，D-057）生成 Agent 的认证变量。
type ACPDelivery struct {
	store    Store
	registry string
	logger   *slog.Logger
}

// acpGatewayProtocol 是 ACP Agent 所需供应商类型对应的模型网关客户端协议：anthropic → anthropic，其余（openai 兼容）→ chat。
func acpGatewayProtocol(providerType string) string {
	if providerType == "anthropic" {
		return adapter.GatewayAnthropic
	}
	return adapter.GatewayChat
}

// acpGatewayOnlyMissing 判定网关专用模式下 ACP Agent 是否因没有本协议的网关条目而不能下发：只在 domain.ACPDelivery 已通过
// 或只缺模型来源时改判（Runtime 不支持、缺版本等原因保持不变）。
func acpGatewayOnlyMissing(requiredType string, ok bool, reason string, gatewayProtocols map[string]bool) bool {
	return requiredType != "" && (ok || reason == domain.ACPSkipModelProviderMissing) && !gatewayProtocols[acpGatewayProtocol(requiredType)]
}

// NewACPDelivery 创建 ACPDelivery；registry 是 npm 制品的来源（为空时为 DefaultNPMRegistry）。
func NewACPDelivery(s Store, registry string, logger *slog.Logger) *ACPDelivery {
	if registry == "" {
		registry = DefaultNPMRegistry
	}
	return &ACPDelivery{store: s, registry: registry, logger: logger}
}

// Registry 返回 npm 制品的来源（出站预设 agent_packages 使用）。
func (d *ACPDelivery) Registry() string { return d.registry }

// InstanceAgents 返回下发到实例的 ACP Agent。providerTypes 是本次实际下发的模型供应商类型（已按项目与下发方式过滤）。
// 已启用但不能下发的 Agent 不导致失败：记录日志，并在缺少版本或供应商时发出 instance.warning 事件（Runtime 不支持时
// 只记日志，旧镜像本来就没有这个 Agent）。
func (d *ACPDelivery) InstanceAgents(ctx context.Context, inst sqlc.AgentInstance, providerTypes []string) ([]adapter.ACPAgent, error) {
	return d.instanceAgents(ctx, inst, providerTypes, nil)
}

// InstanceAgentsForConfig 按本次实例配置的实际模型来源下发 ACP Agent。网关专用模式（cfg.ModelGatewayOnly）下 Agent 的模型
// 只能来自其协议的网关条目（openai 类型的 responses 条目不服务 chat 协议的 ACP Agent），没有时跳过并发出 no_model_route 警告。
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

// acpGatewayOnly 是网关专用模式下可用的网关协议与 no_model_route 警告的原因。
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

// acpCandidate 是租户目录中的一个 ACP Agent 与它在租户中的设置。
type acpCandidate struct {
	agent    sqlc.AgentDefinition
	spec     domain.ACPSpec
	enabled  bool
	version  string
	packages domain.AgentPackages
}

// tenantACPAgents 返回目录中全部 ACP Agent 在租户中的启用状态、生效版本与制品（调用方已在租户作用域中）。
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
		c := acpCandidate{agent: a, spec: *spec, enabled: domain.TenantAgentEnabled(a.Kind, configured, row.Enabled)}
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

// TypesOf 返回模型供应商的类型列表（ACP Agent 按类型匹配所需的供应商）。
func TypesOf(providers []adapter.ModelProvider) []string {
	out := make([]string, 0, len(providers))
	for _, p := range providers {
		out = append(out, p.Type)
	}
	return out
}
