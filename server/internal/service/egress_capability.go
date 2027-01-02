package service

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type CapabilityEgress struct {
	domain.EgressTarget
	Status    string
	RequestID string
}

func buildEffectiveRules(rows []sqlc.EgressRule, presets []EgressPresetView) []domain.EgressRule {
	out := mapRows(rows, ruleFromRow)
	for _, p := range presets {
		if p.Enabled {
			out = append(out, domain.PresetRules(p.Domains)...)
		}
	}
	return out
}

func evaluateTargetStatuses(rules []domain.EgressRule, pendingReqs []sqlc.ListProjectPendingEgressRequestsRow, targets []domain.EgressTarget, now time.Time) []CapabilityEgress {
	pending := make(map[domain.EgressTarget]string, len(pendingReqs))
	for _, r := range pendingReqs {
		for _, port := range effectiveRequestPorts(r.Ports) {
			pending[domain.EgressTarget{Domain: r.Domain, Port: port}] = r.ID
		}
	}
	out := make([]CapabilityEgress, 0, len(targets))
	for _, t := range targets {
		c := CapabilityEgress{EgressTarget: t, Status: domain.EgressTargetStatus(t, rules, now)}
		if id, ok := pending[t]; ok && c.Status == domain.EgressMissing {
			c.Status, c.RequestID = domain.EgressPending, id
		}
		out = append(out, c)
	}
	return out
}

func (s *EgressService) buildCapabilityPresetViews(
	settings []sqlc.EgressPresetSetting,
	modelProviders []sqlc.ListModelProviderEndpointsRow,
	overrides []sqlc.RuntimeCliOverride,
	pkgSettings domain.AgentPackageSettings,
	tenantPolicy domain.TenantAgentPackagePolicy,
	agents []sqlc.AgentDefinition,
	tenantAgents []sqlc.TenantAgent,
	versions []sqlc.AgentVersion,
	tenantProviders []sqlc.TenantProvider,
	runtimes []sqlc.ListEgressPackageRuntimesRow,
	pkgTargets []sqlc.ListEgressPackageTargetsRow,
) ([]EgressPresetView, error) {
	enabled := make(map[string]bool, len(settings))
	for _, st := range settings {
		enabled[st.Preset] = st.Enabled
	}
	out := make([]EgressPresetView, 0, len(domain.EgressPresets))
	for _, preset := range domain.EgressPresets {
		v := EgressPresetView{Key: preset.Key, Enabled: true, Domains: slices.Clone(preset.Domains)}
		if e, ok := enabled[preset.Key]; ok {
			v.Enabled = e
		}
		if preset.Key == domain.PresetModelProviders {
			for _, provider := range modelProviders {
				if !domain.ModelProviderReachedDirectly(provider.CredentialMode, s.substitution) {
					continue
				}
				if d := domain.ModelProviderDomain(provider.Type, provider.BaseUrl); d != "" && !slices.Contains(v.Domains, d) {
					v.Domains = append(v.Domains, d)
				}
			}
		}
		if preset.Key == domain.PresetAgentPackages {
			registry := s.npmRegistry
			if registry == "" {
				registry = DefaultNPMRegistry
			}
			managed := domain.EffectiveAgentCLISource(pkgSettings, tenantPolicy) == domain.AgentCLISourceManaged
			catalog := buildAgentDeliveryCatalog(agents, tenantAgents, versions, overrides)
			hosts, err := deliveryPackageDomainsFromData(registry, overrides, catalog, managed, tenantProviders, runtimes, pkgTargets)
			if err != nil {
				return nil, err
			}
			for _, host := range hosts {
				if !slices.Contains(v.Domains, host) {
					v.Domains = append(v.Domains, host)
				}
			}
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *EgressService) effectiveRules(ctx context.Context, q *sqlc.Queries, tenantID, projectID string) ([]domain.EgressRule, error) {
	rows, err := q.ListEgressRules(ctx, sqlc.ListEgressRulesParams{TenantID: tenantID, ProjectID: optText(projectID)})
	if err != nil {
		return nil, err
	}
	presets, err := s.presetDomains(ctx, q, tenantID)
	if err != nil {
		return nil, err
	}
	return buildEffectiveRules(rows, presets), nil
}

func (s *EgressService) targetStatuses(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, targets []domain.EgressTarget) ([]CapabilityEgress, error) {
	rules, err := s.effectiveRules(ctx, q, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	var pendingReqs []sqlc.ListProjectPendingEgressRequestsRow
	if projectID != "" {
		pendingReqs, err = q.ListProjectPendingEgressRequests(ctx, sqlc.ListProjectPendingEgressRequestsParams{TenantID: tenantID, ProjectID: projectID})
		if err != nil {
			return nil, err
		}
	}
	return evaluateTargetStatuses(rules, pendingReqs, targets, s.clock.Now()), nil
}

func effectiveRequestPorts(ports []int32) []int32 {
	if len(ports) == 0 {
		return []int32{80, 443}
	}
	return ports
}

func (s *EgressService) CapabilityEgress(ctx context.Context, projectID string, targets []domain.EgressTarget) ([]CapabilityEgress, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return []CapabilityEgress{}, nil
	}
	var (
		ruleRows        []sqlc.EgressRule
		presetSettings  []sqlc.EgressPresetSetting
		modelProviders  []sqlc.ListModelProviderEndpointsRow
		overrides       []sqlc.RuntimeCliOverride
		pkgSettings     domain.AgentPackageSettings
		tenantPolicy    domain.TenantAgentPackagePolicy
		agents          []sqlc.AgentDefinition
		tenantAgents    []sqlc.TenantAgent
		versions        []sqlc.AgentVersion
		tenantProviders []sqlc.TenantProvider
		runtimes        []sqlc.ListEgressPackageRuntimesRow
		pkgTargets      []sqlc.ListEgressPackageTargetsRow
		presets         []EgressPresetView
		pendingReqs     []sqlc.ListProjectPendingEgressRequestsRow
	)
	steps := make([]func(q *sqlc.Queries) error, 0, 13)
	steps = append(steps,
		func(q *sqlc.Queries) error {
			var qerr error
			ruleRows, qerr = q.ListEgressRules(ctx, sqlc.ListEgressRulesParams{TenantID: sc.TenantID, ProjectID: optText(projectID)})
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			presetSettings, qerr = q.ListEgressPresetSettings(ctx, sc.TenantID)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			modelProviders, qerr = q.ListModelProviderEndpoints(ctx, sc.TenantID)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			overrides, qerr = q.ListRuntimeCLIOverrides(ctx)
			if qerr != nil {
				return qerr
			}
			if overrides == nil {
				overrides = []sqlc.RuntimeCliOverride{}
			}
			return nil
		},
		func(q *sqlc.Queries) error {
			raw, qerr := q.GetAgentPackageSettings(ctx)
			if qerr != nil {
				return qerr
			}
			pkgSettings, qerr = domain.ParseAgentPackageSettings(raw)
			return qerr
		},
		func(q *sqlc.Queries) error {
			raw, qerr := q.GetTenantAgentPackagePolicy(ctx, sc.TenantID)
			if qerr != nil {
				return qerr
			}
			tenantPolicy, qerr = domain.ParseTenantAgentPackagePolicy(raw)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			agents, qerr = q.ListAgentDefinitions(ctx)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			tenantAgents, qerr = q.ListTenantAgents(ctx, sc.TenantID)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			versions, qerr = q.ListAllAgentVersions(ctx)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			tenantProviders, qerr = q.ListTenantProviders(ctx, sc.TenantID)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			runtimes, qerr = q.ListEgressPackageRuntimes(ctx, sc.TenantID)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			pkgTargets, qerr = q.ListEgressPackageTargets(ctx, sc.TenantID)
			if qerr != nil {
				return qerr
			}
			presets, qerr = s.buildCapabilityPresetViews(
				presetSettings, modelProviders, overrides, pkgSettings, tenantPolicy,
				agents, tenantAgents, versions, tenantProviders, runtimes, pkgTargets,
			)
			return qerr
		},
	)
	if projectID != "" {
		steps = append(steps, func(q *sqlc.Queries) error {
			var qerr error
			pendingReqs, qerr = q.ListProjectPendingEgressRequests(ctx, sqlc.ListProjectPendingEgressRequestsParams{
				TenantID: sc.TenantID, ProjectID: projectID,
			})
			return qerr
		})
	}
	err = withScopeReadBatch(ctx, s.store, store.Scope{
		TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true, RepeatableRead: true,
	}, steps...)
	if err != nil {
		return nil, fmt.Errorf("capability egress: %w", err)
	}
	rules := buildEffectiveRules(ruleRows, presets)
	return evaluateTargetStatuses(rules, pendingReqs, targets, s.clock.Now()), nil
}

type AllowEgressInput struct {
	ProjectID                        string
	Targets                          []domain.EgressTarget
	Description                      string
	Action, ResourceType, ResourceID string
}

func (s *EgressService) AllowCapabilityEgress(ctx context.Context, in AllowEgressInput) ([]CapabilityEgress, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	tenantAdmin := authz.CanTenant(p, authz.EgressManage) == nil
	if in.ProjectID == "" && !tenantAdmin {
		return nil, authz.CanTenant(p, authz.EgressManage)
	}
	var missing []domain.EgressTarget
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if in.ProjectID != "" && !tenantAdmin {
			role, err := projectRole(ctx, q, sc.TenantID, in.ProjectID, p.UserID)
			if err != nil {
				return err
			}
			if err := authz.CanProject(p, role, authz.ProjectUpdate); err != nil {
				return err
			}
		}
		statuses, err := s.targetStatuses(ctx, q, sc.TenantID, in.ProjectID, in.Targets)
		if err != nil {
			return err
		}
		for _, st := range statuses {
			if st.Status == domain.EgressMissing {
				missing = append(missing, st.EgressTarget)
			}
		}
		if !tenantAdmin {
			return nil
		}
		return s.allowCapabilityEgressTx(ctx, q, tx, sc.TenantID, p.UserID, in, missing)
	})
	if err != nil {
		return nil, fmt.Errorf("allow capability egress: %w", err)
	}
	if !tenantAdmin {
		var requests []string
		for _, t := range missing {
			r, err := s.CreateRequest(ctx, EgressRequestInput{ProjectID: in.ProjectID, Rule: t.Rule(), Reason: in.Description})
			if err != nil {
				return nil, err
			}
			requests = append(requests, r.ID)
		}
		if err := s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
			return s.audit.Record(ctx, q, audit.Entry{
				Action: in.Action, ResourceType: in.ResourceType, ResourceID: in.ResourceID,
				Params: map[string]any{"project_id": in.ProjectID, "targets": targetNames(missing), "egress_request_ids": requests},
			})
		}); err != nil {
			return nil, err
		}
	}
	return s.CapabilityEgress(ctx, in.ProjectID, in.Targets)
}

func (s *EgressService) AllowCapabilityEgressTx(
	ctx context.Context, q *sqlc.Queries, tx pgx.Tx, tenantID, userID string, in AllowEgressInput,
) error {
	statuses, err := s.targetStatuses(ctx, q, tenantID, in.ProjectID, in.Targets)
	if err != nil {
		return err
	}
	var missing []domain.EgressTarget
	for _, st := range statuses {
		if st.Status == domain.EgressMissing {
			missing = append(missing, st.EgressTarget)
		}
	}
	return s.allowCapabilityEgressTx(ctx, q, tx, tenantID, userID, in, missing)
}

func (s *EgressService) allowCapabilityEgressTx(
	ctx context.Context, q *sqlc.Queries, tx pgx.Tx, tenantID, userID string, in AllowEgressInput, missing []domain.EgressTarget,
) error {
	added := make([]string, 0, len(missing))
	for _, t := range missing {
		rule, err := t.Rule().Normalize()
		if err != nil {
			return egressRuleErr(err)
		}
		r, err := insertEgressRule(ctx, q, tenantID, in.ProjectID, rule, in.Description, "capability", userID)
		if err != nil {
			return err
		}
		added = append(added, r.ID)
	}
	if len(added) > 0 {
		if err := s.changed(ctx, tx); err != nil {
			return err
		}
	}
	return s.audit.Record(ctx, q, audit.Entry{
		Action: in.Action, ResourceType: in.ResourceType, ResourceID: in.ResourceID,
		Params: map[string]any{"project_id": in.ProjectID, "targets": targetNames(missing), "egress_rule_ids": added},
	})
}

func targetNames(ts []domain.EgressTarget) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		out = append(out, fmt.Sprintf("%s:%d", t.Domain, t.Port))
	}
	slices.Sort(out)
	return out
}
