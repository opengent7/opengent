package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type TenantAgentView struct {
	Agent                AgentView
	Enabled              bool
	PinnedVersion        string
	Channel              string
	EffectiveVersion     string
	EffectiveSource      string
	VersionRange         string
	UpgradePolicy        string
	PlatformRange        string
	ImageVersion         string
	RequiredProviderType string
	ProviderAvailable    bool
	UpdatedAt            *time.Time
}

type TenantAgentUpdate struct {
	Enabled       *bool
	PinnedVersion *string
	Channel       *string
	VersionRange  *string
	UpgradePolicy *string
}

type UpgradeTenantAgentInstancesResult struct {
	AgentKey          string
	AffectedInstances int64
}

func (s *CatalogService) ListTenantAgents(ctx context.Context) ([]TenantAgentView, error) {
	var out []TenantAgentView
	err := s.tenantAgentsReadTx(ctx, func(q *sqlc.Queries, tx pgx.Tx, tenantID string) error {
		var (
			agents    []sqlc.AgentDefinition
			rows      []sqlc.TenantAgent
			versions  []sqlc.AgentVersion
			rawPolicy []byte
			rtCtx     runtimeVersionContext
			overrides []sqlc.RuntimeCliOverride
		)
		if err := store.Batch(ctx, tx, q,
			func(bq *sqlc.Queries) (err error) {
				agents, err = bq.ListAgentDefinitions(ctx)
				return err
			},
			func(bq *sqlc.Queries) (err error) {
				rows, err = bq.ListTenantAgents(ctx, tenantID)
				return err
			},
			func(bq *sqlc.Queries) (err error) {
				versions, err = bq.ListAllAgentVersions(ctx)
				return err
			},
			func(bq *sqlc.Queries) (err error) {
				rawPolicy, err = bq.GetTenantSecurityPolicy(ctx, tenantID)
				return err
			},
			func(bq *sqlc.Queries) error {
				rtCtx = loadDefaultRuntimeVersionContext(ctx, bq)
				return nil
			},
			func(bq *sqlc.Queries) (err error) {
				overrides, err = bq.ListRuntimeCLIOverrides(ctx)
				return err
			},
		); err != nil {
			return err
		}
		types, err := tenantAvailableModelProviderTypesFromPolicy(ctx, tx, q, tenantID, rawPolicy)
		if err != nil {
			return err
		}
		rtCtx.overrideBlocks = applyOverrideBlocks(agents, versions, overrides)
		versionsByAgent := groupVersionsByAgent(versions)
		activeOverrideByKey := catalogOverrides(overrides, rtCtx, agentDeliveryCatalog{
			agents:          agents,
			versions:        versions,
			versionsByAgent: versionsByAgent,
		})

		byAgent := make(map[string]sqlc.TenantAgent, len(rows))
		for _, r := range rows {
			byAgent[r.AgentID] = r
		}
		out = make([]TenantAgentView, 0, len(agents))
		for _, a := range agents {
			row, configured := byAgent[a.ID]
			v, err := tenantAgentView(a, row, configured, versionsByAgent[a.ID], types, rtCtx, activeOverrideByKey[a.Key].version)
			if err != nil {
				return err
			}
			out = append(out, v)
		}
		return nil
	})
	return out, err
}

func (s *CatalogService) UpdateTenantAgent(ctx context.Context, ref string, in TenantAgentUpdate) (TenantAgentView, error) {
	var out TenantAgentView
	err := s.tenantAgentsWrite(ctx, func(q *sqlc.Queries, tx pgx.Tx, tenantID, userID string) error {
		a, err := agentByRef(ctx, q, ref)
		if err != nil {
			return err
		}
		channelIn := ""
		if in.Channel != nil {
			channelIn = *in.Channel
		}
		if err := domain.ValidateTenantAgentUpdate(a.Kind, in.Enabled != nil, "", channelIn); err != nil {
			field := "agent"
			if in.Channel != nil {
				field = "channel"
			}
			return invalidArgument(field, err)
		}
		if in.VersionRange != nil {
			if err := domain.ValidateVersionRange(*in.VersionRange); err != nil {
				return invalidArgument("version_range", err)
			}
		}
		if in.UpgradePolicy != nil {
			if err := domain.ValidateTenantAgentUpgradePolicy(strings.TrimSpace(*in.UpgradePolicy)); err != nil {
				return invalidArgument("upgrade_policy", err)
			}
		}
		if err := q.LockTenantSettings(ctx, tenantID); err != nil {
			return err
		}
		cur, err := q.GetTenantAgent(ctx, sqlc.GetTenantAgentParams{TenantID: tenantID, AgentID: a.ID})
		configured := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		enabled, pinned, channel, versionRange, upgradePolicy := cur.Enabled, cur.PinnedVersionID, cur.Channel, cur.VersionRange, cur.UpgradePolicy
		if !configured {
			channel = "stable"
			upgradePolicy = domain.TenantAgentUpgradeKeep
		}
		if upgradePolicy == "" {
			upgradePolicy = domain.TenantAgentUpgradeKeep
		}
		if in.Enabled != nil {
			enabled = *in.Enabled
		}
		params := map[string]any{"agent": a.Key}
		if in.Enabled != nil {
			params["enabled"] = *in.Enabled
		}
		if in.Channel != nil {
			channel = *in.Channel
			params["channel"] = channel
		}
		if in.VersionRange != nil && in.PinnedVersion != nil &&
			strings.TrimSpace(*in.VersionRange) != "" && strings.TrimSpace(*in.PinnedVersion) != "" {
			return invalidArgument("version_range", errors.New("version_range and pinned_version cannot both be set"))
		}
		if in.VersionRange != nil {
			versionRange = strings.TrimSpace(*in.VersionRange)
			params["version_range"] = versionRange
			if versionRange != "" && in.PinnedVersion == nil && pinned.Valid {
				pinned = pgtype.Text{}
				params["pinned_version"] = ""
			}
		}
		if in.UpgradePolicy != nil {
			upgradePolicy = domain.NormalizeTenantAgentUpgradePolicy(strings.TrimSpace(*in.UpgradePolicy))
			params["upgrade_policy"] = upgradePolicy
		}
		if in.PinnedVersion != nil {
			ver := strings.TrimSpace(*in.PinnedVersion)
			params["pinned_version"] = ver
			pinned = pgtype.Text{}
			if ver != "" {
				v, err := q.GetAgentVersion(ctx, sqlc.GetAgentVersionParams{AgentID: a.ID, Version: ver})
				if err != nil {
					return notFoundOr(err, "agent version")
				}
				if v.Status == domain.AgentVersionPublished {
					versions, err := q.ListAgentVersions(ctx, a.ID)
					if err != nil {
						return err
					}
					overrides, err := q.ListRuntimeCLIOverrides(ctx)
					if err != nil {
						return err
					}
					applyOverrideBlocks([]sqlc.AgentDefinition{a}, versions, overrides)
					if domain.BlockedAgentBuilds(buildAgentCandidates(versions, "")).Contains(ver) {
						return invalidArgument("pinned_version", domain.ErrPinnedVersionNotPublished)
					}
				}
				if err := domain.ValidateTenantAgentUpdate(a.Kind, false, v.Status, ""); err != nil {
					return errs.Wrap(errs.CodeInvalidArgument, err.Error(), err).WithDetails(map[string]any{"field": "pinned_version", "status": v.Status})
				}
				pinned = text(v.ID)
				if (in.VersionRange == nil || strings.TrimSpace(*in.VersionRange) == "") && versionRange != "" {
					versionRange = ""
					params["version_range"] = ""
				}
			}
		}
		if !configured && in.Enabled == nil && in.PinnedVersion == nil && in.Channel == nil && in.VersionRange == nil && in.UpgradePolicy == nil {
			if err := s.loadTenantAgent(ctx, q, tenantID, a, &out); err != nil {
				return err
			}
			params["noop"] = true
			return s.audit.Record(ctx, q, audit.Entry{Action: "updateTenantAgent", ResourceType: "tenant_agent", ResourceID: a.ID, Params: params})
		}
		if _, err := q.UpsertTenantAgent(ctx, sqlc.UpsertTenantAgentParams{
			TenantID:        tenantID,
			AgentID:         a.ID,
			Enabled:         enabled,
			PinnedVersionID: pinned,
			UpdatedBy:       text(userID),
			Channel:         channel,
			VersionRange:    versionRange,
			UpgradePolicy:   upgradePolicy,
		}); err != nil {
			return err
		}
		if a.Kind == domain.AgentKindACP && in.Enabled != nil {
			if err := syncTenantProviderForACP(ctx, q, tenantID, a.Key, enabled, userID); err != nil {
				return err
			}
		}
		if err := s.loadTenantAgent(ctx, q, tenantID, a, &out); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{Action: "updateTenantAgent", ResourceType: "tenant_agent", ResourceID: a.ID, Params: params}); err != nil {
			return err
		}
		if a.Kind == domain.AgentKindACP && s.instanceSync != nil &&
			(in.Enabled != nil || in.PinnedVersion != nil || in.Channel != nil || in.VersionRange != nil || in.UpgradePolicy != nil) {
			return s.instanceSync.EnqueueCapabilitySync(ctx, tx, tenantID, "")
		}
		return nil
	})
	return out, err
}

func (s *CatalogService) UpgradeTenantAgentInstances(ctx context.Context, ref string) (UpgradeTenantAgentInstancesResult, error) {
	var out UpgradeTenantAgentInstancesResult
	err := s.tenantAgentsWrite(ctx, func(q *sqlc.Queries, tx pgx.Tx, tenantID, _ string) error {
		a, err := agentByRef(ctx, q, ref)
		if err != nil {
			return err
		}
		affected, err := q.ClearTenantResolvedAgentVersion(ctx, sqlc.ClearTenantResolvedAgentVersionParams{
			TenantID: tenantID,
			AgentKey: a.Key,
		})
		if err != nil {
			return err
		}
		out = UpgradeTenantAgentInstancesResult{AgentKey: a.Key, AffectedInstances: affected}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action:       "upgradeTenantAgentInstances",
			ResourceType: "tenant_agent",
			ResourceID:   a.ID,
			Params:       map[string]any{"agent": a.Key, "affected_instances": affected},
		}); err != nil {
			return err
		}
		if a.Kind == domain.AgentKindACP && affected > 0 && s.instanceSync != nil {
			return s.instanceSync.EnqueueCapabilitySync(ctx, tx, tenantID, "")
		}
		return nil
	})
	return out, err
}

func (s *CatalogService) loadTenantAgent(ctx context.Context, q *sqlc.Queries, tenantID string, a sqlc.AgentDefinition, out *TenantAgentView) error {
	row, err := q.GetTenantAgent(ctx, sqlc.GetTenantAgentParams{TenantID: tenantID, AgentID: a.ID})
	configured := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	versions, err := q.ListAgentVersions(ctx, a.ID)
	if err != nil {
		return err
	}
	types, err := tenantAvailableModelProviderTypes(ctx, q, tenantID)
	if err != nil {
		return err
	}
	rtCtx := loadDefaultRuntimeVersionContext(ctx, q)
	overrides, err := q.ListRuntimeCLIOverrides(ctx)
	if err != nil {
		return err
	}
	rtCtx.overrideBlocks = applyOverrideBlocks([]sqlc.AgentDefinition{a}, versions, overrides)
	activeOverrideByKey := catalogOverrides(overrides, rtCtx, agentDeliveryCatalog{agents: []sqlc.AgentDefinition{a}, versions: versions})
	*out, err = tenantAgentView(a, row, configured, versions, types, rtCtx, activeOverrideByKey[a.Key].version)
	return err
}

func (s *CatalogService) tenantAgents(ctx context.Context, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	sc, p, err := tenantAuth(ctx, authz.AgentManage)
	if err != nil {
		return err
	}
	if err := s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		return fn(q, sc.TenantID, p.UserID)
	}); err != nil {
		return fmt.Errorf("tenant agents: %w", err)
	}
	return nil
}

func (s *CatalogService) tenantAgentsWrite(ctx context.Context, fn func(q *sqlc.Queries, tx pgx.Tx, tenantID, userID string) error) error {
	sc, p, err := tenantAuth(ctx, authz.AgentManage)
	if err != nil {
		return err
	}
	if s.instanceSync != nil {
		if err := s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, tx pgx.Tx) error {
			return fn(q, tx, sc.TenantID, p.UserID)
		}); err != nil {
			return fmt.Errorf("tenant agents: %w", err)
		}
		return nil
	}
	if err := s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		return fn(q, nil, sc.TenantID, p.UserID)
	}); err != nil {
		return fmt.Errorf("tenant agents: %w", err)
	}
	return nil
}

func (s *CatalogService) tenantAgentsReadTx(ctx context.Context, fn func(q *sqlc.Queries, tx pgx.Tx, tenantID string) error) error {
	sc, _, err := tenantAuth(ctx, authz.AgentManage)
	if err != nil {
		return err
	}
	sc.ReadOnly = true
	sc.RepeatableRead = true
	if err := s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, tx pgx.Tx) error {
		return fn(q, tx, sc.TenantID)
	}); err != nil {
		return fmt.Errorf("tenant agents: %w", err)
	}
	return nil
}

func groupVersionsByAgent(versions []sqlc.AgentVersion) map[string][]sqlc.AgentVersion {
	if len(versions) == 0 {
		return nil
	}
	counts := make(map[string]int)
	for i := range versions {
		counts[versions[i].AgentID]++
	}
	buf := make([]sqlc.AgentVersion, len(versions))
	out := make(map[string][]sqlc.AgentVersion, len(counts))
	pos := 0
	for id, n := range counts {
		out[id] = buf[pos : pos : pos+n]
		pos += n
	}
	for i := range versions {
		id := versions[i].AgentID
		out[id] = append(out[id], versions[i])
	}
	return out
}

func versionsForAgent(versions []sqlc.AgentVersion, agentID string) []sqlc.AgentVersion {
	var out []sqlc.AgentVersion
	for _, v := range versions {
		if v.AgentID == agentID {
			out = append(out, v)
		}
	}
	return out
}

type runtimeVersionContext struct {
	version        string
	installedCLIs  map[string]string
	constraints    map[string]string
	overrideBlocks map[string]domain.AgentBuildBlocks
}

func (rt runtimeVersionContext) imageCandidate(a sqlc.AgentDefinition) string {
	version := rt.installedCLIs[a.Key]
	if a.Kind == domain.AgentKindACP || rt.overrideBlocks[a.ID].Contains(version) {
		return ""
	}
	return version
}

func (rt runtimeVersionContext) agentConstraint(a sqlc.AgentDefinition) string {
	canonical, ok := rt.constraints[a.Key]
	legacy, found := rt.constraints[a.ID]
	if !found || a.ID == "" || a.ID == a.Key {
		return canonical
	}
	if ok && canonical != legacy {
		return "conflicting agent constraints"
	}
	return legacy
}

func loadDefaultRuntimeVersionContext(ctx context.Context, q *sqlc.Queries) runtimeVersionContext {
	rv, err := q.GetDefaultRuntimeVersion(ctx)
	if err != nil {
		return runtimeVersionContext{}
	}
	return runtimeVersionContextFromRow(rv)
}

func runtimeVersionContextFromRow(rv sqlc.RuntimeVersion) runtimeVersionContext {
	ctx := runtimeVersionContext{
		version:       rv.Version,
		installedCLIs: map[string]string{},
		constraints:   map[string]string{},
	}
	if len(rv.InstalledClis) > 0 {
		_ = json.Unmarshal(rv.InstalledClis, &ctx.installedCLIs)
	}
	if len(rv.AgentConstraints) > 0 {
		_ = json.Unmarshal(rv.AgentConstraints, &ctx.constraints)
	}
	return ctx
}

func buildAgentCandidates(versions []sqlc.AgentVersion, imageVersion string) []domain.AgentVersionCandidate {
	cands := make([]domain.AgentVersionCandidate, 0, len(versions)+1)
	for _, v := range versions {
		pkgs, _ := PackagesOf(v)
		cands = append(cands, domain.AgentVersionCandidate{
			ID:                v.ID,
			Version:           v.Version,
			Status:            v.Status,
			Channel:           v.Channel.String,
			CompatibleRuntime: v.CompatibleRuntime,
			HasPackages:       !pkgs.Empty(),
		})
	}
	if strings.TrimSpace(imageVersion) != "" {
		cands = append(cands, domain.AgentVersionCandidate{
			Version: strings.TrimSpace(imageVersion),
			IsImage: true,
		})
	}
	return cands
}

func resolveCatalogVersion(kind string, versions []sqlc.AgentVersion, in domain.AgentVersionResolveInput) domain.AgentVersionResolveResult {
	if kind != domain.AgentKindBuiltin {
		return domain.ResolveAgentVersion(in)
	}
	restricted := managedBuildRestrictions(versions, in.RuntimeVersion)
	pinnedVersion := ""
	if in.TenantRange == "" && in.PinnedVersionID != "" {
		blocks := domain.BlockedAgentBuilds(in.Candidates)
		for _, c := range in.Candidates {
			if c.ID != in.PinnedVersionID || c.Status != domain.AgentVersionPublished || blocks.Contains(c.Version) {
				continue
			}
			if restricted.Contains(c.Version) {
				return domain.ResolveAgentVersion(domain.AgentVersionResolveInput{})
			}
			pinnedVersion = c.Version
			break
		}
	}
	if len(restricted) > 0 {
		in.Candidates = slices.DeleteFunc(slices.Clone(in.Candidates), func(c domain.AgentVersionCandidate) bool {
			return restricted.Contains(c.Version)
		})
	}
	result := domain.ResolveAgentVersion(in)
	if !result.Candidate.IsImage {
		return result
	}
	image := result.Candidate.Version
	in.Candidates = slices.DeleteFunc(slices.Clone(in.Candidates), func(c domain.AgentVersionCandidate) bool {
		return c.IsImage
	})
	pinned := pinnedVersion != ""
	if result.Source == domain.VersionSourceFallbackImage || (pinned && !domain.SameAgentBuildString(pinnedVersion, image)) {
		return domain.ResolveAgentVersion(in)
	}
	plan := agentDeliveryPlan{input: in, eligible: make(map[string]bool)}
	sv, _ := domain.ParseAgentSemver(image)
	for _, c := range in.Candidates {
		other, err := domain.ParseAgentSemver(c.Version)
		if err != nil || !domain.SameAgentBuild(sv, other) || (pinned && c.ID != in.PinnedVersionID) {
			continue
		}
		single := in
		single.Candidates = []domain.AgentVersionCandidate{c}
		plan.eligible[c.ID] = domain.ResolveAgentVersion(single).Source == domain.VersionSourceVersion &&
			domain.AgentVersionCompatible(c.Version, c.CompatibleRuntime, in.RuntimeVersion, in.RuntimeConstraint)
	}
	if plan.imageVersionAllowed(image, in.Candidates, pinned) {
		return result
	}
	return domain.ResolveAgentVersion(in)
}

func tenantAgentView(
	a sqlc.AgentDefinition,
	row sqlc.TenantAgent,
	configured bool,
	versions []sqlc.AgentVersion,
	providerTypes []string,
	rtCtx runtimeVersionContext,
	overrideVersion string,
) (TenantAgentView, error) {
	policy, policyErr := domain.ParseAgentVersionPolicy(a.VersionPolicy)
	imageVer := ""
	if a.Kind != domain.AgentKindACP {
		imageVer = rtCtx.installedCLIs[a.Key]
	}
	upgradePolicy := domain.TenantAgentUpgradeKeep
	versionRange := ""
	channel := "stable"
	if configured {
		if row.Channel != "" && a.Kind != domain.AgentKindACP {
			channel = row.Channel
		}
		versionRange = row.VersionRange
		upgradePolicy = domain.NormalizeTenantAgentUpgradePolicy(row.UpgradePolicy)
	}

	out := TenantAgentView{
		Agent:             newAgentView(a),
		Enabled:           domain.TenantAgentEnabled(a.Kind, configured, row.Enabled),
		ProviderAvailable: true,
		UpdatedAt:         utcTimePtr(row.UpdatedAt),
		Channel:           channel,
		VersionRange:      versionRange,
		UpgradePolicy:     upgradePolicy,
		ImageVersion:      imageVer,
	}

	pinnedID := ""
	if configured && row.PinnedVersionID.Valid {
		pinnedID = row.PinnedVersionID.String
		for _, v := range versions {
			if v.ID == pinnedID {
				out.PinnedVersion = v.Version
			}
		}
	}

	if a.Kind == domain.AgentKindACP {
		spec, err := ACPSpecOf(a)
		if err != nil {
			return out, err
		}
		if spec != nil {
			out.RequiredProviderType = spec.ModelProviderType
			out.ProviderAvailable = slices.Contains(providerTypes, spec.ModelProviderType)
		}
	}

	if policyErr != nil {
		out.EffectiveSource = domain.VersionSourceNone
		return out, nil
	}
	out.PlatformRange = policy.Range
	candidates := buildAgentCandidates(versions, rtCtx.imageCandidate(a))
	if a.Kind != domain.AgentKindACP && overrideVersion != "" {
		out.EffectiveVersion = overrideVersion
		out.EffectiveSource = domain.VersionSourceOverride
		return out, nil
	}

	res := resolveCatalogVersion(a.Kind, versions, domain.AgentVersionResolveInput{
		Candidates:        candidates,
		PlatformRange:     policy.Range,
		TenantRange:       versionRange,
		PinnedVersionID:   pinnedID,
		Channel:           channel,
		RuntimeVersion:    rtCtx.version,
		RuntimeConstraint: rtCtx.agentConstraint(a),
		UpgradePolicy:     domain.TenantAgentUpgradeFollowLatest,
	})
	out.EffectiveVersion = res.Candidate.Version
	out.EffectiveSource = res.Source
	return out, nil
}
