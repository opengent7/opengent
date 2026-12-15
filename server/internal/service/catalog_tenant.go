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
	err := s.tenantAgents(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		agents, err := q.ListAgentDefinitions(ctx)
		if err != nil {
			return err
		}
		rows, err := q.ListTenantAgents(ctx, tenantID)
		if err != nil {
			return err
		}
		versions, err := q.ListAllAgentVersions(ctx)
		if err != nil {
			return err
		}
		types, err := tenantAvailableModelProviderTypes(ctx, q, tenantID)
		if err != nil {
			return err
		}
		rtCtx := loadDefaultRuntimeVersionContext(ctx, q)
		overrides, _ := q.ListRuntimeCLIOverrides(ctx)
		activeOverrideByKey := activeOverrideVersionByKey(overrides)

		byAgent := map[string]sqlc.TenantAgent{}
		for _, r := range rows {
			byAgent[r.AgentID] = r
		}
		out = make([]TenantAgentView, 0, len(agents))
		for _, a := range agents {
			row, configured := byAgent[a.ID]
			v, err := tenantAgentView(a, row, configured, versionsForAgent(versions, a.ID), types, rtCtx, activeOverrideByKey[a.Key])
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
	err := s.tenantAgents(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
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
		// 先锁租户行再读取：tenant_agents 记录可能尚不存在而无法加行锁，避免并发局部更新互相覆盖。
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
			// 显式设置 version_range 时清空旧版 pinned_version 避免歧义，并在审计参数中记录隐式变更。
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
				if err := domain.ValidateTenantAgentUpdate(a.Kind, false, v.Status, ""); err != nil {
					return errs.Wrap(errs.CodeInvalidArgument, err.Error(), err).WithDetails(map[string]any{"field": "pinned_version", "status": v.Status})
				}
				pinned = text(v.ID)
				// 显式设置 pinned_version 时清空旧版 version_range，避免 ResolveAgentVersion 静默忽略固定版本，并在审计参数中记录隐式变更。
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
		return s.audit.Record(ctx, q, audit.Entry{Action: "updateTenantAgent", ResourceType: "tenant_agent", ResourceID: a.ID, Params: params})
	})
	return out, err
}

// UpgradeTenantAgentInstances 批量清除本租户所有持久实例对指定 Agent 的已保留版本记录，下次启动时升级到最新可用版本（D-146 §4）。
func (s *CatalogService) UpgradeTenantAgentInstances(ctx context.Context, ref string) (UpgradeTenantAgentInstancesResult, error) {
	var out UpgradeTenantAgentInstancesResult
	err := s.tenantAgents(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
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
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "upgradeTenantAgentInstances",
			ResourceType: "tenant_agent",
			ResourceID:   a.ID,
			Params:       map[string]any{"agent": a.Key, "affected_instances": affected},
		})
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
	overrides, _ := q.ListRuntimeCLIOverrides(ctx)
	activeOverrideByKey := activeOverrideVersionByKey(overrides)
	*out, err = tenantAgentView(a, row, configured, versions, types, rtCtx, activeOverrideByKey[a.Key])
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

func agentVersionRefs(versions []sqlc.AgentVersion, agentID string) []domain.AgentVersionRef {
	out := []domain.AgentVersionRef{}
	for _, v := range versions {
		if v.AgentID == agentID {
			out = append(out, domain.AgentVersionRef{ID: v.ID, Version: v.Version, Status: v.Status, Channel: v.Channel.String})
		}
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
	version       string
	installedCLIs map[string]string
	constraints   map[string]string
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

func tenantAgentView(
	a sqlc.AgentDefinition,
	row sqlc.TenantAgent,
	configured bool,
	versions []sqlc.AgentVersion,
	providerTypes []string,
	rtCtx runtimeVersionContext,
	overrideVersion string,
) (TenantAgentView, error) {
	policy, err := domain.ParseAgentVersionPolicy(a.VersionPolicy)
	if err != nil {
		policy = domain.DefaultAgentVersionPolicy()
	}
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
		PlatformRange:     policy.Range,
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

	if a.Kind != domain.AgentKindACP && overrideVersion != "" {
		out.EffectiveVersion = overrideVersion
		out.EffectiveSource = domain.VersionSourceOverride
		return out, nil
	}

	res := domain.ResolveAgentVersion(domain.AgentVersionResolveInput{
		Candidates:        buildAgentCandidates(versions, imageVer),
		PlatformRange:     policy.Range,
		TenantRange:       versionRange,
		PinnedVersionID:   pinnedID,
		Channel:           channel,
		RuntimeVersion:    rtCtx.version,
		RuntimeConstraint: rtCtx.constraints[a.Key],
		UpgradePolicy:     domain.TenantAgentUpgradeFollowLatest,
	})
	out.EffectiveVersion = res.Candidate.Version
	out.EffectiveSource = res.Source
	return out, nil
}
