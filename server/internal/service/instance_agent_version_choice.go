package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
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
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("instance")
		}
		if err != nil {
			return err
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
	out := AgentVersionChoice{MemberVersionChoice: tenant.MemberVersionChoice}
	rvID := inst.RuntimeVersionID
	if inst.PendingRuntimeVersionID.Valid && inst.PendingRuntimeVersionID.String != "" {
		rvID = inst.PendingRuntimeVersionID.String
	}
	var rv sqlc.RuntimeVersion
	switch rv, err = q.GetRuntimeVersionByID(ctx, rvID); {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return out, err
	default:
		out.RuntimeVersion = rv.Version
	}
	objects, targetType := false, ""
	if d != nil {
		objects = d.objects != nil
		targetType = d.targetType(ctx, inst)
	}
	out.NotApplied = domain.MemberVersionNotApplied(domain.EffectiveAgentCLISource(settings, tenant), objects, rv.Features, targetType)
	if !tenant.MemberVersionChoice {
		return out, nil
	}
	constraints := map[string]string{}
	if len(rv.AgentConstraints) > 0 {
		if err := json.Unmarshal(rv.AgentConstraints, &constraints); err != nil {
			return out, fmt.Errorf("decode agent constraints of %s: %w", rv.Version, err)
		}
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
	fallback := domain.EffectiveCompatibleFallback(settings, tenant)
	member := domain.ParseMemberAgentVersions(inst.AgentVersions)
	type agentOptions struct {
		agent   sqlc.AgentDefinition
		def     string
		options []domain.AgentVersionRef
	}
	var picked []agentOptions
	var ids []string
	for _, a := range agents {
		if a.Kind != domain.AgentKindBuiltin || !slices.Contains(domain.AgentPackageAgents, a.Key) {
			continue
		}
		compatible := func(v domain.AgentVersionRef) bool {
			return rv.Version != "" && domain.AgentVersionCompatible(v.Version, byID[v.ID].CompatibleRuntime, rv.Version, constraints[a.Key])
		}
		pinned, channel := "", "stable"
		if row, ok := byAgent[a.ID]; ok {
			if row.PinnedVersionID.Valid {
				pinned = row.PinnedVersionID.String
			}
			if row.Channel != "" {
				channel = row.Channel
			}
		}
		refs := agentVersionRefs(versions, a.ID)
		def := domain.ResolveBuiltinAgentVersion(refs, "", pinned, channel)
		if def.ID != "" && fallback && !compatible(def) {
			if alt := domain.CompatibleChannelVersion(refs, channel, compatible); alt.ID != "" {
				def = alt
			}
		}
		options := domain.MemberAgentVersionOptions(refs, compatible)
		for _, v := range options {
			ids = append(ids, v.ID)
		}
		picked = append(picked, agentOptions{agent: a, def: def.Version, options: options})
	}
	ready := map[string]bool{}
	if len(ids) > 0 {
		arts, err := q.ListReadyAgentArtifacts(ctx, ids)
		if err != nil {
			return out, err
		}
		for _, it := range arts {
			ready[it.AgentVersionID] = true
		}
	}
	out.Agents = []AgentVersionChoiceAgent{}
	for _, p := range picked {
		ag := AgentVersionChoiceAgent{
			Key: p.agent.Key, DisplayName: p.agent.DisplayName, Selected: member[p.agent.Key], Default: p.def,
			Versions: []AgentVersionChoiceOption{},
		}
		for _, v := range p.options {
			ag.Versions = append(ag.Versions, AgentVersionChoiceOption{
				Version: v.Version, Channel: v.Channel, ReleasedAt: utcTimePtr(byID[v.ID].ReleasedAt), Ready: ready[v.ID],
			})
		}
		out.Agents = append(out.Agents, ag)
	}
	return out, nil
}
