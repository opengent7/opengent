package service

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type agentDeliveryCatalog struct {
	agents          []sqlc.AgentDefinition
	versions        []sqlc.AgentVersion
	versionsByAgent map[string][]sqlc.AgentVersion
	byAgent         map[string]sqlc.TenantAgent
	overrideBlocks  map[string]domain.AgentBuildBlocks
}

func (c agentDeliveryCatalog) agentVersions(agentID string) []sqlc.AgentVersion {
	if c.versionsByAgent != nil {
		return c.versionsByAgent[agentID]
	}
	return versionsForAgent(c.versions, agentID)
}

func loadAgentDeliveryCatalog(ctx context.Context, q *sqlc.Queries, tenantID string, overrides []sqlc.RuntimeCliOverride) (agentDeliveryCatalog, error) {
	return loadAgentDeliveryCatalogWithPreloaded(ctx, q, tenantID, overrides, nil)
}

func loadAgentDeliveryCatalogWithPreloaded(ctx context.Context, q *sqlc.Queries, tenantID string, overrides []sqlc.RuntimeCliOverride, preloaded *preloadedAgentCatalogRows) (agentDeliveryCatalog, error) {
	var c agentDeliveryCatalog
	var agents []sqlc.AgentDefinition
	var rows []sqlc.TenantAgent
	var err error
	if preloaded != nil {
		agents = slices.Clone(preloaded.agents)
		rows = preloaded.tenantAgents
	} else {
		agents, err = q.ListAgentDefinitions(ctx)
		if err != nil {
			return c, err
		}
		rows, err = q.ListTenantAgents(ctx, tenantID)
		if err != nil {
			return c, err
		}
	}
	versions, err := q.ListAllAgentVersions(ctx)
	if err != nil {
		return c, err
	}
	if overrides == nil {
		overrides, err = q.ListRuntimeCLIOverrides(ctx)
		if err != nil {
			return c, err
		}
	}
	c.overrideBlocks = applyOverrideBlocks(agents, versions, overrides)
	c.agents, c.versions = agents, versions
	c.versionsByAgent = groupVersionsByAgent(versions)
	c.byAgent = make(map[string]sqlc.TenantAgent, len(rows))
	for _, row := range rows {
		c.byAgent[row.AgentID] = row
	}
	return c, nil
}

func rejectsManagedVersion(v sqlc.AgentVersion, runtimeVersion string) bool {
	return v.Status == domain.AgentVersionBlocked || v.Status == domain.AgentVersionDeprecated ||
		!domain.AgentVersionCompatible(v.Version, v.CompatibleRuntime, runtimeVersion, "")
}

func managedBuildRestrictions(versions []sqlc.AgentVersion, runtimeVersion string) domain.AgentBuildBlocks {
	restricted := domain.AgentBuildBlocks{}
	for _, v := range versions {
		if !rejectsManagedVersion(v, runtimeVersion) {
			continue
		}
		restricted.Add(v.Version)
	}
	return restricted
}

func (c agentDeliveryCatalog) allowsOverride(key, version, runtimeVersion string) bool {
	sv, _ := domain.ParseAgentSemver(version)
	for _, a := range c.agents {
		if a.Key != key || a.Kind != domain.AgentKindBuiltin {
			continue
		}
		for _, v := range c.agentVersions(a.ID) {
			if v.Version != version {
				other, err := domain.ParseAgentSemver(v.Version)
				if err != nil || !domain.SameAgentBuild(sv, other) {
					continue
				}
			}
			if rejectsManagedVersion(v, runtimeVersion) {
				return false
			}
		}
		return true
	}
	return false
}

func agentPackagePlatforms(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) ([]string, error) {
	if inst.NodeID.Valid {
		node, err := q.GetNodeArchAndCluster(ctx, sqlc.GetNodeArchAndClusterParams{TenantID: inst.TenantID, ID: inst.NodeID.String})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return packagePlatformsForArches(lifecycle.CandidateArches(node.Arch, node.Cluster)), nil
	}
	if !inst.TargetID.Valid {
		return agentartifact.Platforms, nil
	}
	target, err := q.GetTargetType(ctx, sqlc.GetTargetTypeParams{TenantID: inst.TenantID, ID: inst.TargetID.String})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if target == "sandbox" {
		return packagePlatformsForArches([]string{domain.SandboxImageArch}), nil
	}
	nodes, err := q.ListTargetNodesArchAndCluster(ctx, sqlc.ListTargetNodesArchAndClusterParams{TenantID: inst.TenantID, TargetID: inst.TargetID.String})
	if err != nil {
		return nil, err
	}
	var arches []string
	for _, node := range nodes {
		candidates := lifecycle.CandidateArches(node.Arch, node.Cluster)
		if len(candidates) == 0 {
			return agentartifact.Platforms, nil
		}
		for _, arch := range candidates {
			if !slices.Contains(arches, arch) {
				arches = append(arches, arch)
			}
		}
	}
	if len(arches) == 0 {
		return agentartifact.Platforms, nil
	}
	return packagePlatformsForArches(arches), nil
}

func packagePlatformsForArches(arches []string) []string {
	var platforms []string
	for _, arch := range arches {
		platform := agentArtifactPlatform(domain.PlatformForArch(arch))
		if platform == "" {
			return nil
		}
		platforms = append(platforms, platform)
	}
	return platforms
}

func readyAgentArtifacts(ctx context.Context, q *sqlc.Queries, agents []sqlc.AgentDefinition, versions []sqlc.AgentVersion, platforms []string) (map[string][]sqlc.AgentArtifact, error) {
	versionsByAgent := groupVersionsByAgent(versions)
	var ids []string
	for _, a := range agents {
		if a.Kind != domain.AgentKindBuiltin || !slices.Contains(domain.AgentPackageAgents, a.Key) {
			continue
		}
		for _, v := range versionsByAgent[a.ID] {
			if v.Status == domain.AgentVersionPublished {
				ids = append(ids, v.ID)
			}
		}
	}
	rows, err := q.ListReadyAgentArtifacts(ctx, ids)
	if err != nil {
		return nil, err
	}
	ready := map[string][]sqlc.AgentArtifact{}
	for _, row := range rows {
		if agentartifact.ValidPlatform(row.Platform) && agentartifact.ValidSHA256(row.Sha256) && row.SizeBytes > 0 && row.SizeBytes <= agentartifact.MaxArchiveBytes {
			ready[row.AgentVersionID] = append(ready[row.AgentVersionID], row)
		}
	}
	for id, files := range ready {
		if !coversPlatforms(platforms, func(p string) bool {
			return slices.ContainsFunc(files, func(file sqlc.AgentArtifact) bool { return file.Platform == p })
		}) {
			delete(ready, id)
		}
	}
	return ready, nil
}

func coversPlatforms(platforms []string, has func(string) bool) bool {
	for _, p := range platforms {
		if !has(p) {
			return false
		}
	}
	return len(platforms) > 0
}

func managedAgentReady(key string, v sqlc.AgentVersion, platforms []string) bool {
	spec, ok := domain.LookupCLIOverrideSpecByKey(key)
	if !ok {
		return false
	}
	pkgs, err := PackagesOf(v)
	if err != nil || pkgs.Empty() {
		return false
	}
	_, normalized, err := domain.NormalizeCLIOverride(spec.Driver, v.Version, pkgs)
	if err != nil {
		return false
	}
	return coversPlatforms(platforms, func(p string) bool {
		if normalized.NPM != "" {
			return len(pkgs.PlatformPackages) == 0 || len(normalized.PlatformPackages[p]) > 0
		}
		_, ok := normalized.Binary[p]
		return ok
	})
}

type agentDeliveryPlan struct {
	input    domain.AgentVersionResolveInput
	eligible map[string]bool
	ready    map[string]bool
}

func (c agentDeliveryCatalog) deliveryPlan(a sqlc.AgentDefinition, versions []sqlc.AgentVersion, rt agentDeliveryRuntime, artifacts map[string][]sqlc.AgentArtifact, managed bool) (agentDeliveryPlan, error) {
	rt.overrideBlocks = c.overrideBlocks
	return newAgentDeliveryPlan(a, c.byAgent[a.ID], versions, rt.runtimeVersionContext, rt.platforms, artifacts, managed)
}

func newAgentDeliveryPlan(a sqlc.AgentDefinition, row sqlc.TenantAgent, versions []sqlc.AgentVersion, rt runtimeVersionContext, platforms []string, artifacts map[string][]sqlc.AgentArtifact, managed bool) (agentDeliveryPlan, error) {
	policy, err := domain.ParseAgentVersionPolicy(a.VersionPolicy)
	if err != nil {
		return agentDeliveryPlan{}, err
	}
	in := domain.AgentVersionResolveInput{
		PlatformRange: policy.Range, TenantRange: row.VersionRange, Channel: row.Channel,
		RuntimeVersion: rt.version, RuntimeConstraint: rt.agentConstraint(a), UpgradePolicy: row.UpgradePolicy,
	}
	if row.PinnedVersionID.Valid {
		in.PinnedVersionID = row.PinnedVersionID.String
	}
	image := ""
	if managed && len(platforms) > 0 {
		image = rt.imageCandidate(a)
	}
	candidates := buildAgentCandidates(versions, "")
	restricted := managedBuildRestrictions(versions, rt.version)
	blocks := domain.BlockedAgentBuilds(candidates)
	for i, c := range candidates {
		if blocks.Contains(c.Version) {
			candidates[i].Status = domain.AgentVersionBlocked
		}
	}
	plan := agentDeliveryPlan{input: in, eligible: map[string]bool{}, ready: map[string]bool{}}
	pinned := in.TenantRange == "" && in.PinnedVersionID != "" && slices.ContainsFunc(candidates, func(c domain.AgentVersionCandidate) bool {
		return c.ID == in.PinnedVersionID && c.Status == domain.AgentVersionPublished
	})
	pinAllowsImage := !pinned
	for i, c := range candidates {
		if pinned && c.ID != in.PinnedVersionID {
			continue
		}
		plan.input.Candidates = append(plan.input.Candidates, c)
		if c.Status == domain.AgentVersionBlocked || restricted.Contains(c.Version) {
			continue
		}
		in.Candidates = []domain.AgentVersionCandidate{c}
		if domain.ResolveAgentVersion(in).Source != domain.VersionSourceVersion || !domain.AgentVersionCompatible(c.Version, c.CompatibleRuntime, rt.version, in.RuntimeConstraint) {
			continue
		}
		plan.eligible[c.ID] = true
		if domain.SameAgentBuildString(c.Version, image) {
			pinAllowsImage = true
		}
		if managed {
			plan.ready[c.ID] = managedAgentReady(a.Key, versions[i], platforms)
		} else {
			plan.ready[c.ID] = len(artifacts[c.ID]) > 0
		}
	}
	if image != "" && pinAllowsImage && plan.imageVersionAllowed(image, candidates, pinned) {
		for _, c := range candidates {
			if domain.SameAgentBuildString(c.Version, image) && plan.eligible[c.ID] {
				plan.ready[c.ID] = true
			}
		}
		plan.input.Candidates = append(plan.input.Candidates, domain.AgentVersionCandidate{Version: image, IsImage: true})
	}
	return plan, nil
}

func (p agentDeliveryPlan) imageVersionAllowed(image string, candidates []domain.AgentVersionCandidate, pinned bool) bool {
	sv, err := domain.ParseAgentSemver(image)
	if err != nil {
		return false
	}
	for _, c := range candidates {
		other, err := domain.ParseAgentSemver(c.Version)
		if err != nil || !domain.SameAgentBuild(sv, other) || p.eligible[c.ID] {
			continue
		}
		publishedAlias := pinned && c.ID != p.input.PinnedVersionID && c.Status == domain.AgentVersionPublished
		if publishedAlias && domain.AgentVersionCompatible(c.Version, c.CompatibleRuntime, p.input.RuntimeVersion, p.input.RuntimeConstraint) {
			continue
		}
		return false
	}
	return true
}

func (p agentDeliveryPlan) resolve(member, recorded string, compatibleFallback bool) (domain.AgentVersionResolveResult, string) {
	in := p.input
	in.MemberVersion = member
	in.RecordedVersion = recorded
	preferred := in
	preferred.RuntimeVersion = ""
	preferred.RuntimeConstraint = ""
	first := domain.ResolveAgentVersion(preferred).Candidate
	reason := domain.AgentPackageNoVersion
	if first.ID != "" {
		reason = domain.AgentPackageNotFetched
		if !p.eligible[first.ID] {
			reason = domain.AgentPackageIncompatible
			if !compatibleFallback {
				return domain.AgentVersionResolveResult{Candidate: first, Source: domain.VersionSourceNone}, reason
			}
		}
	}
	in.Candidates = nil
	for _, c := range p.input.Candidates {
		if c.IsImage || p.ready[c.ID] {
			in.Candidates = append(in.Candidates, c)
		}
	}
	if member != "" && !slices.ContainsFunc(in.Candidates, func(c domain.AgentVersionCandidate) bool { return domain.SameAgentBuildString(c.Version, member) }) {
		in.MemberVersion = ""
	}
	res := domain.ResolveAgentVersion(in)
	if res.Source == domain.VersionSourceImage || res.Source == domain.VersionSourceVersion {
		return res, ""
	}
	return domain.AgentVersionResolveResult{Candidate: first, Source: domain.VersionSourceNone}, reason
}

func (p agentDeliveryPlan) changeReason(selected, recorded, next, unavailable string) string {
	previous := recorded
	if selected != "" && !domain.SameAgentBuildString(selected, next) {
		previous = selected
	}
	if previous == "" || domain.SameAgentBuildString(previous, next) {
		return unavailable
	}
	prior, reason := p.resolve(previous, "", true)
	if reason == "" && domain.SameAgentBuildString(prior.Candidate.Version, previous) {
		if selected != "" && domain.SameAgentBuildString(selected, next) {
			return "member_version_choice"
		}
		if p.input.UpgradePolicy == domain.TenantAgentUpgradeFollowLatest && selected == "" {
			return domain.TenantAgentUpgradeFollowLatest
		}
		return unavailable
	}
	for _, c := range p.input.Candidates {
		if p.eligible[c.ID] && !p.ready[c.ID] && domain.SameAgentBuildString(c.Version, previous) {
			return domain.AgentPackageNotFetched
		}
	}
	return unavailable
}
