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
	err := d.store.WithScopeTx(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		current, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		hasPersisted := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if hasPersisted {
			inst = current
		}
		rv, _, err := agentRuntimeMetadata(ctx, q, inst, agentRuntimeRunning)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if rv.Status == domain.RuntimeBlocked {
			rv = sqlc.RuntimeVersion{}
		}
		rtCtx := runtimeVersionContextFromRow(rv)
		prevResolved := domain.ParseMemberAgentVersions(inst.ResolvedAgentVersions)
		nextResolved := maps.Clone(prevResolved)

		candidates, err := tenantACPAgentsWithContextTx(ctx, tx, q, inst.TenantID, rtCtx, prevResolved)
		if err != nil || len(candidates) == 0 {
			return err
		}
		var changes []map[string]any
		for _, c := range candidates {
			ok, reason := c.delivery(rv.Features, providerTypes)
			if gw != nil && acpGatewayOnlyMissing(c.spec.ModelProviderType, ok, reason, gw.protocols) {
				d.logger.WarnContext(ctx, "acp agent not delivered", "instance_id", inst.ID, "agent", c.agent.Key, "reason", lifecycle.WarningNoModelRoute)
				if err := lifecycle.EmitInstanceWarning(ctx, q, inst,
					noModelRouteWarning(c.agent.Key, acpGatewayProtocol(c.spec.ModelProviderType), gw.reason)); err != nil {
					return err
				}
				continue
			}
			if ok {
				nextResolved[c.agent.Key] = c.version
			} else if !c.enabled || reason == domain.ACPSkipNoVersion {
				delete(nextResolved, c.agent.Key)
			}
			if c.recordedInvalid && prevResolved[c.agent.Key] != nextResolved[c.agent.Key] {
				changes = append(changes, map[string]any{
					"code":             lifecycle.WarningAgentVersionChanged,
					"agent":            c.agent.Key,
					"previous_version": prevResolved[c.agent.Key],
					"version":          nextResolved[c.agent.Key],
					"reason":           domain.VersionWarningRecordedInvalidated,
				})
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
		if hasPersisted {
			if err := persistResolvedAgentVersions(ctx, q, d.audit, inst, "acp", prevResolved, nextResolved, changes...); err != nil {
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

func (c acpCandidate) delivery(features, providerTypes []string) (bool, string) {
	return domain.ACPDelivery(domain.ACPDeliveryInput{
		Key: c.agent.Key, Enabled: c.enabled, RuntimeFeatures: features, Version: c.version, Packages: c.packages,
		RequiredProviderType: c.spec.ModelProviderType, ProviderTypes: providerTypes,
	})
}

func tenantACPAgentsWithContext(ctx context.Context, q *sqlc.Queries, tenantID string, rtCtx runtimeVersionContext, recorded map[string]string) ([]acpCandidate, error) {
	return tenantACPAgentsWithContextTx(ctx, nil, q, tenantID, rtCtx, recorded)
}

func tenantACPAgentsWithContextTx(ctx context.Context, tx pgx.Tx, q *sqlc.Queries, tenantID string, rtCtx runtimeVersionContext, recorded map[string]string) ([]acpCandidate, error) {
	var (
		agents    []sqlc.AgentDefinition
		rows      []sqlc.TenantAgent
		versions  []sqlc.AgentVersion
		providers []sqlc.TenantProvider
	)
	if err := store.Batch(ctx, tx, q,
		func(bq *sqlc.Queries) error {
			got, err := bq.ListAgentDefinitions(ctx)
			if err != nil {
				return err
			}
			agents = got
			return nil
		},
		func(bq *sqlc.Queries) error {
			got, err := bq.ListTenantAgents(ctx, tenantID)
			if err != nil {
				return err
			}
			rows = got
			return nil
		},
		func(bq *sqlc.Queries) error {
			got, err := bq.ListAllAgentVersions(ctx)
			if err != nil {
				return err
			}
			versions = got
			return nil
		},
		func(bq *sqlc.Queries) error {
			got, err := bq.ListTenantProviders(ctx, tenantID)
			if err != nil {
				return err
			}
			providers = got
			return nil
		},
	); err != nil {
		return nil, err
	}
	overrideBlocks := applyOverrideBlocks(agents, versions, []sqlc.RuntimeCliOverride{})
	catalog := agentDeliveryCatalog{
		agents:          agents,
		versions:        versions,
		versionsByAgent: groupVersionsByAgent(versions),
		byAgent:         make(map[string]sqlc.TenantAgent, len(rows)),
		overrideBlocks:  overrideBlocks,
	}
	for _, row := range rows {
		catalog.byAgent[row.AgentID] = row
	}
	return catalog.resolveACPAgents(providers, rtCtx, recorded)
}

func (catalog agentDeliveryCatalog) resolveACPAgents(tpRows []sqlc.TenantProvider, rtCtx runtimeVersionContext, recorded map[string]string) ([]acpCandidate, error) {
	tpByACP := map[string]sqlc.TenantProvider{}
	for _, tp := range tpRows {
		if tp.Driver == domain.ProviderDriverACPRegistry && tp.AcpKey != "" {
			tpByACP[tp.AcpKey] = tp
		}
	}
	versionsByAgent := catalog.versionsByAgent
	if versionsByAgent == nil {
		versionsByAgent = groupVersionsByAgent(catalog.versions)
	}
	var out []acpCandidate
	for _, a := range catalog.agents {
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
		row, configured := catalog.byAgent[a.ID]
		enabled := domain.TenantAgentEnabled(a.Kind, configured, row.Enabled)
		if tp, ok := tpByACP[a.Key]; ok {
			enabled = tp.Enabled
		}
		c := acpCandidate{agent: a, spec: *spec, enabled: enabled}
		if c.enabled {
			policy, err := domain.ParseAgentVersionPolicy(a.VersionPolicy)
			if err != nil {
				return nil, fmt.Errorf("resolve ACP version policy for %s: %w", a.Key, err)
			}
			pinned := ""
			if row.PinnedVersionID.Valid {
				pinned = row.PinnedVersionID.String
			}
			upgradePolicy := domain.TenantAgentUpgradeFollowLatest
			if recorded != nil {
				upgradePolicy = domain.NormalizeTenantAgentUpgradePolicy(row.UpgradePolicy)
			}
			agentVersions := versionsByAgent[a.ID]
			res := domain.ResolveAgentVersion(domain.AgentVersionResolveInput{
				Candidates:        buildAgentCandidates(agentVersions, ""),
				PlatformRange:     policy.Range,
				TenantRange:       row.VersionRange,
				PinnedVersionID:   pinned,
				Channel:           "stable",
				RuntimeVersion:    rtCtx.version,
				RuntimeConstraint: rtCtx.agentConstraint(a),
				UpgradePolicy:     upgradePolicy,
				RecordedVersion:   recorded[a.Key],
			})
			c.version = res.Candidate.Version
			c.recordedInvalid = res.RecordedInvalid
			for _, v := range agentVersions {
				if v.Version == c.version && c.version != "" {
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
