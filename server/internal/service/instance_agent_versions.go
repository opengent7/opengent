package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func memberVersionAllowed(
	candidates []domain.AgentVersionCandidate,
	targetID, targetVersion string,
	platformRange, tenantRange, pinnedID, channel string,
	runtimeVersion, runtimeConstraint string,
) bool {
	res := domain.ResolveAgentVersion(domain.AgentVersionResolveInput{
		Candidates:        candidates,
		PlatformRange:     platformRange,
		TenantRange:       tenantRange,
		PinnedVersionID:   pinnedID,
		Channel:           channel,
		RuntimeVersion:    runtimeVersion,
		RuntimeConstraint: runtimeConstraint,
		MemberVersion:     targetVersion,
	})
	return res.Source == domain.VersionSourceVersion && res.Candidate.ID == targetID
}

func checkAgentVersions(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, in map[string]string, requireMemberChoice bool) (map[string]string, error) {
	out, err := domain.NormalizeMemberAgentVersions(in)
	if err != nil {
		return nil, invalidArgument("agent_versions", err)
	}
	if len(out) == 0 {
		return out, nil
	}
	tenantID := inst.TenantID
	settings, tenant, err := loadAgentPackagePolicies(ctx, q, tenantID)
	if err != nil {
		return nil, err
	}
	source := domain.EffectiveAgentCLISource(settings, tenant)
	if requireMemberChoice && !tenant.MemberVersionChoice {
		return nil, errs.Wrap(errs.CodePermissionDenied, domain.ErrMemberVersionChoiceOff.Error(), domain.ErrMemberVersionChoiceOff).
			WithDetails(map[string]any{"field": "agent_versions", "reason": "member_version_choice_disabled"})
	}
	_, rv, err := agentRuntimeRow(ctx, q, inst, agentRuntimePreview)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	rtCtx := runtimeVersionContextFromRow(rv)
	allVersions, err := q.ListAllAgentVersions(ctx)
	if err != nil {
		return nil, err
	}
	overrides, err := q.ListRuntimeCLIOverrides(ctx)
	if err != nil {
		return nil, err
	}
	versionsByAgent := groupVersionsByAgent(allVersions)
	for key, version := range out {
		a, err := q.GetAgentDefinition(ctx, key)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && a.Kind != domain.AgentKindBuiltin) {
			return nil, invalidArgument("agent_versions", fmt.Errorf("%w: %q", domain.ErrMemberAgentVersionAgent, key))
		}
		if err != nil {
			return nil, err
		}
		v, err := q.GetAgentVersion(ctx, sqlc.GetAgentVersionParams{AgentID: a.ID, Version: version})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errs.New(errs.CodeInvalidArgument, fmt.Sprintf("%s has no version %s", key, version)).
				WithDetails(map[string]any{"field": "agent_versions", "agent": key, "version": version})
		}
		if err != nil {
			return nil, err
		}
		if v.Status != domain.AgentVersionPublished {
			return nil, errs.New(errs.CodeInvalidArgument, fmt.Sprintf("%s %s is not published", key, version)).
				WithDetails(map[string]any{"field": "agent_versions", "agent": key, "version": version, "status": v.Status})
		}
		policy, err := domain.ParseAgentVersionPolicy(a.VersionPolicy)
		if err != nil {
			return nil, err
		}
		tenantRange, pinnedID, channel := "", "", "stable"
		if ta, taErr := q.GetTenantAgent(ctx, sqlc.GetTenantAgentParams{TenantID: tenantID, AgentID: a.ID}); taErr == nil {
			tenantRange = ta.VersionRange
			if ta.PinnedVersionID.Valid {
				pinnedID = ta.PinnedVersionID.String
			}
			if ta.Channel != "" {
				channel = ta.Channel
			}
		} else if !errors.Is(taErr, pgx.ErrNoRows) {
			return nil, taErr
		}
		versions := versionsByAgent[a.ID]
		applyOverrideBlocks([]sqlc.AgentDefinition{a}, versions, overrides)
		candidates := buildAgentCandidates(versions, "")
		checkBuild := source == domain.AgentCLISourceManaged || (source == domain.AgentCLISourcePackage && slices.Contains(domain.AgentPackageAgents, key))
		restricted := checkBuild && managedBuildRestrictions(versions, rtCtx.version).Contains(v.Version)
		if restricted || !memberVersionAllowed(candidates, v.ID, v.Version, policy.Range, tenantRange, pinnedID, channel, rtCtx.version, rtCtx.agentConstraint(a)) {
			return nil, errs.New(errs.CodeInvalidArgument, fmt.Sprintf("%s %s does not satisfy the allowed version range", key, version)).
				WithDetails(map[string]any{"field": "agent_versions", "agent": key, "version": version})
		}
	}
	return out, nil
}

func memberAgentVersionsJSON(m map[string]string) []byte {
	if m == nil {
		m = map[string]string{}
	}
	raw, _ := json.Marshal(m)
	return raw
}

func (s *InstanceService) SetAgentVersions(ctx context.Context, instanceID string, in, expected map[string]string) (InstanceView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return InstanceView{}, err
	}
	var out sqlc.AgentInstance
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if err != nil {
			return notFoundOr(err, "instance")
		}
		if _, err := instanceAccess(ctx, q, inst, p); err != nil {
			return err
		}
		switch domain.InstanceState(inst.State) {
		case domain.StateDeleting, domain.StateReclaiming, domain.StateArchived, domain.StatePurged:
			return stateErr(domain.ErrInvalidState, inst.State)
		}
		prevMember := domain.ParseMemberAgentVersions(inst.AgentVersions)
		if expected != nil {
			normalized, err := domain.NormalizeMemberAgentVersions(expected)
			if err != nil {
				return invalidArgument("expected_agent_versions", err)
			}
			if !maps.Equal(prevMember, normalized) {
				return errs.New(errs.CodeConflict, "instance agent versions have changed").
					WithDetails(map[string]any{"reason": "agent_versions_changed"})
			}
		}
		versions, err := checkAgentVersions(ctx, q, inst, in, true)
		if err != nil {
			return err
		}
		if out, err = q.SetInstanceAgentVersions(ctx, sqlc.SetInstanceAgentVersionsParams{
			TenantID: inst.TenantID, ID: inst.ID, AgentVersions: memberAgentVersionsJSON(versions),
		}); err != nil {
			return err
		}
		resolved := domain.ParseMemberAgentVersions(out.ResolvedAgentVersions)
		nextResolved := maps.Clone(resolved)
		for k, prevV := range prevMember {
			if _, kept := versions[k]; !kept && domain.SameAgentBuildString(nextResolved[k], prevV) {
				delete(nextResolved, k)
			}
		}
		for k, v := range versions {
			nextResolved[k] = v
		}
		if !maps.Equal(resolved, nextResolved) {
			if out, err = q.SetInstanceResolvedAgentVersions(ctx, sqlc.SetInstanceResolvedAgentVersionsParams{
				TenantID: inst.TenantID, ID: inst.ID, ResolvedAgentVersions: memberAgentVersionsJSON(nextResolved),
			}); err != nil {
				return err
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "setInstanceAgentVersions", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"agent_versions": versions, "previous": domain.ParseMemberAgentVersions(inst.AgentVersions)},
		})
	})
	if err != nil {
		return InstanceView{}, fmt.Errorf("set agent versions of instance %s: %w", instanceID, instanceErr(err))
	}
	return newInstanceView(out), nil
}

func (s *InstanceService) UpgradeAgentVersions(ctx context.Context, instanceID string, agentKeys []string) (InstanceView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return InstanceView{}, err
	}
	cleanKeys := make([]string, 0, len(agentKeys))
	for _, k := range agentKeys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if len(k) > 64 {
			return InstanceView{}, invalidArgument("agent_keys", errors.New("agent key is too long"))
		}
		if !slices.Contains(cleanKeys, k) {
			cleanKeys = append(cleanKeys, k)
		}
	}
	var out sqlc.AgentInstance
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if err != nil {
			return notFoundOr(err, "instance")
		}
		if _, err := instanceAccess(ctx, q, inst, p); err != nil {
			return err
		}
		switch domain.InstanceState(inst.State) {
		case domain.StateDeleting, domain.StateReclaiming, domain.StateArchived, domain.StatePurged:
			return stateErr(domain.ErrInvalidState, inst.State)
		}
		prev := domain.ParseMemberAgentVersions(inst.ResolvedAgentVersions)
		if out, err = q.ClearInstanceResolvedAgentVersions(ctx, sqlc.ClearInstanceResolvedAgentVersionsParams{
			TenantID: inst.TenantID,
			ID:       inst.ID,
			Keys:     cleanKeys,
		}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "upgradeInstanceAgentVersions",
			ResourceType: "instance",
			ResourceID:   inst.ID,
			Params: map[string]any{
				"agent_keys": cleanKeys,
				"previous":   prev,
			},
		})
	})
	if err != nil {
		return InstanceView{}, fmt.Errorf("upgrade agent versions of instance %s: %w", instanceID, instanceErr(err))
	}
	return newInstanceView(out), nil
}
