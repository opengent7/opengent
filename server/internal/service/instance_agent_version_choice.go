package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type AgentVersionChoice struct {
	MemberVersionChoice bool
	NotApplied          string
	RuntimeVersion      string
	Agents              []AgentVersionChoiceAgent
}

type AgentVersionChoiceAgent struct {
	Key, DisplayName  string
	Selected, Default string
	Resolved, Latest  string
	UpgradeAvailable  bool
	Versions          []AgentVersionChoiceOption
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
	var out AgentVersionChoice
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
		inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if err != nil {
			return notFoundOr(err, "instance")
		}
		if _, err := instanceAccess(ctx, q, inst, p); err != nil {
			return err
		}
		out, err = s.agentPackages.versionChoice(ctx, q, inst)
		return err
	})
	if err != nil {
		return AgentVersionChoice{}, fmt.Errorf("agent version choice of instance %s: %w", instanceID, err)
	}
	return out, nil
}

func (d *AgentPackageDelivery) versionChoice(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (AgentVersionChoice, error) {
	settings, tenant, err := loadAgentPackagePolicies(ctx, q, inst.TenantID)
	if err != nil {
		return AgentVersionChoice{}, err
	}
	effectiveSource := domain.EffectiveAgentCLISource(settings, tenant)
	out := AgentVersionChoice{MemberVersionChoice: tenant.MemberVersionChoice, Agents: []AgentVersionChoiceAgent{}}
	rvID := inst.RuntimeVersionID
	if inst.PendingRuntimeVersionID.Valid && inst.PendingRuntimeVersionID.String != "" {
		rvID = inst.PendingRuntimeVersionID.String
	}
	var rv sqlc.RuntimeVersion
	var rtCtx runtimeVersionContext
	switch rv, err = q.GetRuntimeVersionByID(ctx, rvID); {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return out, err
	default:
		out.RuntimeVersion = rv.Version
		rtCtx = runtimeVersionContextFromRow(rv)
	}
	objects, targetType := false, ""
	if d != nil {
		objects = d.objects != nil
		targetType = d.targetType(ctx, inst)
	}
	out.NotApplied = domain.MemberVersionNotApplied(effectiveSource, objects, rv.Features, targetType)
	resolved := domain.ParseMemberAgentVersions(inst.ResolvedAgentVersions)
	if !tenant.MemberVersionChoice && effectiveSource != domain.AgentCLISourceManaged && len(resolved) == 0 {
		return out, nil
	}

	agents, err := q.ListAgentDefinitions(ctx)
	if err != nil {
		return out, err
	}
	rows, err := q.ListTenantAgents(ctx, inst.TenantID)
	if err != nil {
		return out, err
	}
	byAgent := map[string]sqlc.TenantAgent{}
	for _, r := range rows {
		byAgent[r.AgentID] = r
	}
	versions, err := q.ListAllAgentVersions(ctx)
	if err != nil {
		return out, err
	}
	byID := map[string]sqlc.AgentVersion{}
	for _, v := range versions {
		byID[v.ID] = v
	}
	member := domain.ParseMemberAgentVersions(inst.AgentVersions)
	allowInstanceChoice := tenant.MemberVersionChoice || domain.IsEphemeral(inst.DataClass)
	managed := effectiveSource == domain.AgentCLISourceManaged

	type agentOptions struct {
		agent            sqlc.AgentDefinition
		def              string
		resolvedVer      string
		latestVer        string
		upgradeAvailable bool
		options          []domain.AgentVersionRef
	}
	var picked []agentOptions
	var ids []string
	for _, a := range agents {
		if a.Kind != domain.AgentKindBuiltin {
			continue
		}
		if managed {
			if _, ok := domain.LookupCLIOverrideSpecByKey(a.Key); !ok {
				continue
			}
		} else if !slices.Contains(domain.AgentPackageAgents, a.Key) {
			continue
		}
		policy, _ := domain.ParseAgentVersionPolicy(a.VersionPolicy)
		pinned, channel, versionRange, upgradePolicy := "", "stable", "", domain.TenantAgentUpgradeKeep
		if row, ok := byAgent[a.ID]; ok {
			if row.PinnedVersionID.Valid {
				pinned = row.PinnedVersionID.String
			}
			if row.Channel != "" {
				channel = row.Channel
			}
			versionRange = row.VersionRange
			upgradePolicy = domain.NormalizeTenantAgentUpgradePolicy(row.UpgradePolicy)
		}
		agentVers := versionsForAgent(versions, a.ID)
		imageVer := rtCtx.installedCLIs[a.Key]
		recordedVer := resolved[a.Key]
		if !allowInstanceChoice && recordedVer != "" && recordedVer == member[a.Key] {
			recordedVer = ""
		}
		res := domain.ResolveAgentVersion(domain.AgentVersionResolveInput{
			Candidates:        buildAgentCandidates(agentVers, imageVer),
			PlatformRange:     policy.Range,
			TenantRange:       versionRange,
			PinnedVersionID:   pinned,
			Channel:           channel,
			RuntimeVersion:    rtCtx.version,
			RuntimeConstraint: rtCtx.constraints[a.Key],
			UpgradePolicy:     upgradePolicy,
			RecordedVersion:   recordedVer,
		})
		catalogCandidates := buildAgentCandidates(agentVers, "")
		compatible := func(v domain.AgentVersionRef) bool {
			if rv.Version != "" && !domain.AgentVersionCompatible(v.Version, byID[v.ID].CompatibleRuntime, rv.Version, rtCtx.constraints[a.Key]) {
				return false
			}
			return memberVersionAllowed(catalogCandidates, v.ID, v.Version, policy.Range, versionRange, pinned, channel, rtCtx.version, rtCtx.constraints[a.Key])
		}
		refs := agentVersionRefs(versions, a.ID)
		domain.SortBySemverDesc(refs, func(r domain.AgentVersionRef) string { return r.Version }, nil)
		options := domain.MemberAgentVersionOptions(refs, compatible)
		for _, v := range options {
			ids = append(ids, v.ID)
		}
		picked = append(picked, agentOptions{
			agent:            a,
			def:              res.Candidate.Version,
			resolvedVer:      resolved[a.Key],
			latestVer:        res.LatestVersion,
			upgradeAvailable: res.UpgradeAvailable,
			options:          options,
		})
	}
	ready := map[string]bool{}
	if !managed && len(ids) > 0 {
		arts, err := q.ListReadyAgentArtifacts(ctx, ids)
		if err != nil {
			return out, err
		}
		for _, it := range arts {
			ready[it.AgentVersionID] = true
		}
	}
	for _, p := range picked {
		ag := AgentVersionChoiceAgent{
			Key: p.agent.Key, DisplayName: p.agent.DisplayName,
			Selected: member[p.agent.Key], Default: p.def,
			Resolved: p.resolvedVer, Latest: p.latestVer, UpgradeAvailable: p.upgradeAvailable,
			Versions: []AgentVersionChoiceOption{},
		}
		for _, v := range p.options {
			isReady := ready[v.ID]
			if managed {
				pkgs, _ := PackagesOf(byID[v.ID])
				isReady = !pkgs.Empty() || v.Version == rtCtx.installedCLIs[p.agent.Key]
			}
			ag.Versions = append(ag.Versions, AgentVersionChoiceOption{
				Version: v.Version, Channel: v.Channel, ReleasedAt: utcTimePtr(byID[v.ID].ReleasedAt), Ready: isReady,
			})
		}
		out.Agents = append(out.Agents, ag)
	}
	return out, nil
}
