package service

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type AgentVersionChoice struct {
	MemberVersionChoice bool
	NotApplied          string
	RuntimeVersion      string
	Agents              []AgentVersionChoiceAgent
}

type agentVersionChoiceSnapshot struct {
	AgentVersionChoice
	settings domain.AgentPackageSettings
	tenant   domain.TenantAgentPackagePolicy
}

type AgentVersionChoiceAgent struct {
	Key, DisplayName      string
	Selected, Default     string
	Resolved, Latest      string
	Delivered, Installed  string
	SelectedInvalidReason string
	UpgradeAvailable      bool
	Versions              []AgentVersionChoiceOption
}

type AgentVersionChoiceOption struct {
	Version, Channel string
	ReleasedAt       *time.Time
	Ready            bool
}

func (s *InstanceService) SetAgentPackageDelivery(d *AgentPackageDelivery) { s.agentPackages = d }

func (s *InstanceService) AgentVersionChoice(ctx context.Context, instanceID string) (AgentVersionChoice, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return AgentVersionChoice{}, err
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true, RepeatableRead: true}
	var out agentVersionChoiceSnapshot
	var probe *sqlc.AgentInstance
	var status *runtimeagent.StatusResponse
	read := func(q *sqlc.Queries) error {
		inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if err != nil {
			return notFoundOr(err, "instance")
		}
		if probe != nil && inst.OwnerID != p.UserID {
			return errs.NotFound("instance")
		}
		if _, err := instanceAccess(ctx, q, inst, p); err != nil {
			return err
		}
		choice, err := s.agentPackages.versionChoice(ctx, q, inst)
		if err != nil {
			return err
		}
		if probe == nil && !s.canObserveAgentVersions(ctx, inst, choice.AgentVersionChoice) {
			out = choice
			return nil
		}
		if err := authorizePolicyObservation(ctx, q, inst); err != nil {
			return err
		}
		if probe == nil {
			out = choice
			probe = &inst
			return nil
		}
		if sameAgentObservation(*probe, inst, out, choice) {
			applyAgentVersionObservation(status, &choice.AgentVersionChoice, domain.EffectiveAgentCLISource(choice.settings, choice.tenant) == domain.AgentCLISourcePackage)
		}
		out = choice
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "getInstanceAgentVersions", ResourceType: "instance", ResourceID: inst.ID,
		})
	}
	err = s.store.WithScope(ctx, scope, read)
	if err == nil && probe != nil {
		status = currentRuntimeObservation(ctx, *probe, s.conn.RuntimeStatus)
		scope.ReadOnly = false
		err = s.store.WithScope(ctx, scope, read)
	}
	if err != nil {
		return AgentVersionChoice{}, fmt.Errorf("agent version choice of instance %s: %w", instanceID, err)
	}
	return out.AgentVersionChoice, nil
}

func (d *AgentPackageDelivery) versionChoice(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (agentVersionChoiceSnapshot, error) {
	settings, tenant, err := loadAgentPackagePolicies(ctx, q, inst.TenantID)
	if err != nil {
		return agentVersionChoiceSnapshot{}, err
	}
	effectiveSource := domain.EffectiveAgentCLISource(settings, tenant)
	out := agentVersionChoiceSnapshot{
		AgentVersionChoice: AgentVersionChoice{MemberVersionChoice: tenant.MemberVersionChoice, Agents: []AgentVersionChoiceAgent{}},
		settings:           settings, tenant: tenant,
	}
	managed := effectiveSource == domain.AgentCLISourceManaged
	rt, err := loadAgentDeliveryRuntime(ctx, q, inst, agentRuntimePreview)
	if err != nil {
		return out, err
	}
	out.RuntimeVersion = rt.version
	objects, targetType := false, ""
	if d != nil {
		objects = d.objects != nil
		targetType = d.targetType(ctx, inst)
	}
	out.NotApplied = domain.MemberVersionNotApplied(effectiveSource, objects, rt.features, targetType)
	if !tenant.MemberVersionChoice {
		return out, nil
	}

	catalog, err := loadAgentDeliveryCatalog(ctx, q, inst.TenantID, nil)
	if err != nil {
		return out, err
	}
	drivers, err := agentDeliveryDrivers(ctx, q, inst)
	if err != nil {
		return out, err
	}
	var ready map[string][]sqlc.AgentArtifact
	if !managed {
		ready, err = readyAgentArtifacts(ctx, q, catalog.agents, catalog.versions, rt.platforms)
		if err != nil {
			return out, err
		}
	}
	member := domain.ParseMemberAgentVersions(inst.AgentVersions)
	resolved := domain.ParseMemberAgentVersions(inst.ResolvedAgentVersions)
	fallback := managed || domain.EffectiveCompatibleFallback(settings, tenant)
	for _, a := range catalog.agents {
		if a.Kind != domain.AgentKindBuiltin {
			continue
		}
		spec, ok := domain.LookupCLIOverrideSpecByKey(a.Key)
		if !ok {
			continue
		}
		ag := AgentVersionChoiceAgent{
			Key: a.Key, DisplayName: a.DisplayName, Selected: member[a.Key], Resolved: resolved[a.Key], Versions: []AgentVersionChoiceOption{},
		}
		if !drivers[spec.Driver] || (!managed && !slices.Contains(domain.AgentPackageAgents, a.Key)) || len(rt.platforms) == 0 {
			if ag.Selected != "" {
				ag.SelectedInvalidReason = "policy"
				if drivers[spec.Driver] && len(rt.platforms) == 0 {
					ag.SelectedInvalidReason = "artifact"
				}
			}
			if ag.Selected != "" || ag.Resolved != "" {
				out.Agents = append(out.Agents, ag)
			}
			continue
		}
		agentVersions := slices.Clone(catalog.agentVersions(a.ID))
		plan, err := catalog.deliveryPlan(a, agentVersions, rt, ready, managed)
		if err != nil {
			return out, err
		}
		ag.SelectedInvalidReason = plan.selectedInvalidReason(ag.Selected, agentVersions)
		recorded := ag.Resolved
		if domain.SameAgentBuildString(recorded, ag.Selected) {
			recorded = ""
		}
		if inherited, reason := plan.resolve("", recorded, fallback); reason == "" {
			ag.Default = inherited.Candidate.Version
			ag.Latest = inherited.LatestVersion
			latest, latestErr := domain.ParseAgentSemver(ag.Latest)
			resolved, resolvedErr := domain.ParseAgentSemver(ag.Resolved)
			ag.UpgradeAvailable = latestErr == nil && resolvedErr == nil && latest.GreaterThan(resolved)
		}
		domain.SortBySemverDesc(agentVersions, func(v sqlc.AgentVersion) string { return v.Version }, nil)
		for _, v := range agentVersions {
			if !plan.eligible[v.ID] {
				continue
			}
			ag.Versions = append(ag.Versions, AgentVersionChoiceOption{
				Version: v.Version, Channel: v.Channel.String, ReleasedAt: utcTimePtr(v.ReleasedAt), Ready: plan.ready[v.ID],
			})
		}
		out.Agents = append(out.Agents, ag)
	}
	return out, nil
}

func (p agentDeliveryPlan) selectedInvalidReason(selected string, versions []sqlc.AgentVersion) string {
	if selected == "" {
		return ""
	}
	for _, v := range versions {
		if v.Version != selected || v.Status != domain.AgentVersionPublished {
			continue
		}
		if !p.eligible[v.ID] {
			return "policy"
		}
		if !p.ready[v.ID] {
			return "artifact"
		}
		return ""
	}
	return "unavailable"
}
