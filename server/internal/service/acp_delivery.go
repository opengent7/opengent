package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const DefaultNPMRegistry = "https://registry.npmjs.org/"

// 凭据不单独下发，由 Runtime Agent 从同类型模型供应商派生认证变量。
type ACPDelivery struct {
	store    Store
	audit    *audit.Recorder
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
	return &ACPDelivery{store: s, audit: audit.NewRecorder(clock.Real{}), registry: registry, logger: logger}
}

func (d *ACPDelivery) SetAudit(a *audit.Recorder) {
	if a != nil {
		d.audit = a
	}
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
		var (
			features []string
			rtCtx    runtimeVersionContext
		)
		if inst.RuntimeVersionID != "" {
			rv, err := q.GetRuntimeVersionByID(ctx, inst.RuntimeVersionID)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err == nil {
				features = rv.Features
				rtCtx = runtimeVersionContextFromRow(rv)
			}
		}
		persistedInst, getErr := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		hasPersisted := getErr == nil
		if getErr != nil && !errors.Is(getErr, pgx.ErrNoRows) {
			return getErr
		}
		prevResolved := domain.ParseMemberAgentVersions(inst.ResolvedAgentVersions)
		if hasPersisted {
			prevResolved = domain.ParseMemberAgentVersions(persistedInst.ResolvedAgentVersions)
		}
		nextResolved := maps.Clone(prevResolved)

		candidates, err := tenantACPAgentsWithContext(ctx, q, inst.TenantID, rtCtx, prevResolved)
		if err != nil || len(candidates) == 0 {
			return err
		}
		for _, c := range candidates {
			if c.recordedInvalid && hasPersisted {
				if err := lifecycle.EmitInstanceWarning(ctx, q, persistedInst, map[string]any{
					"code":             lifecycle.WarningAgentVersionChanged,
					"agent":            c.agent.Key,
					"previous_version": prevResolved[c.agent.Key],
					"version":          c.version,
					"reason":           domain.VersionWarningRecordedInvalidated,
				}); err != nil {
					return err
				}
			}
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
			if c.version != "" {
				nextResolved[c.agent.Key] = c.version
			}
			out = append(out, d.agentOf(c))
		}
		if hasPersisted {
			if err := persistResolvedAgentVersions(ctx, q, d.audit, inst, "acp", prevResolved, nextResolved); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("acp agents of %s: %w", inst.ID, err)
	}
	return out, nil
}

func (d *ACPDelivery) agentOf(c acpCandidate) adapter.ACPAgent {
	return adapter.ACPAgent{
		Key: c.agent.Key, DisplayName: c.agent.DisplayName, Version: c.version,
		Args: append([]string{}, c.spec.Args...), AuthMethodID: c.spec.AuthMethodID,
		ModelProviderType: c.spec.ModelProviderType, Wrapper: c.spec.Wrapper,
		Package: adapterACPPackageFromDomain(c.packages, d.registry),
	}
}

type acpCandidate struct {
	agent           sqlc.AgentDefinition
	spec            domain.ACPSpec
	enabled         bool
	version         string
	packages        domain.AgentPackages
	recordedInvalid bool
}

func tenantACPAgents(ctx context.Context, q *sqlc.Queries, tenantID string) ([]acpCandidate, error) {
	return tenantACPAgentsWithContext(ctx, q, tenantID, runtimeVersionContext{}, nil)
}

func tenantACPAgentsWithContext(ctx context.Context, q *sqlc.Queries, tenantID string, rtCtx runtimeVersionContext, recorded map[string]string) ([]acpCandidate, error) {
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
			policy, err := domain.ParseAgentVersionPolicy(a.VersionPolicy)
			if err != nil {
				policy = domain.DefaultAgentVersionPolicy()
			}
			pinned := ""
			if row.PinnedVersionID.Valid {
				pinned = row.PinnedVersionID.String
			}
			upgradePolicy := domain.TenantAgentUpgradeFollowLatest
			if recorded != nil {
				upgradePolicy = domain.NormalizeTenantAgentUpgradePolicy(row.UpgradePolicy)
			}
			res := domain.ResolveAgentVersion(domain.AgentVersionResolveInput{
				Candidates:        buildAgentCandidates(versionsForAgent(versions, a.ID), ""),
				PlatformRange:     policy.Range,
				TenantRange:       row.VersionRange,
				PinnedVersionID:   pinned,
				Channel:           "stable",
				RuntimeVersion:    rtCtx.version,
				RuntimeConstraint: rtCtx.constraints[a.Key],
				UpgradePolicy:     upgradePolicy,
				RecordedVersion:   recorded[a.Key],
			})
			c.version = res.Candidate.Version
			c.recordedInvalid = res.RecordedInvalid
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
