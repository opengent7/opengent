package service

import (
	"context"
	"strings"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type AgentVersionResolutionOutcome struct {
	Version string
	Source  string
	Warning string
}

type AgentTenantResolutionPreview struct {
	TenantID        string
	TenantSlug      string
	TenantName      string
	Channel         string
	VersionRange    string
	PinnedVersion   string
	UpgradePolicy   string
	ResolvedVersion string
	Source          string
	Warning         string
}

type AgentVersionResolutionPreview struct {
	AgentKey        string
	RuntimeVersion  string
	ImageVersion    string
	PlatformRange   string
	OverrideVersion string
	DefaultStable   AgentVersionResolutionOutcome
	DefaultBeta     AgentVersionResolutionOutcome
	Tenants         []AgentTenantResolutionPreview
}

// PreviewAgentVersionResolution 为超级管理员只读预览指定 Agent 在默认通道与各活跃租户上的版本解析结果（D-146 §8）。
func (s *CatalogService) PreviewAgentVersionResolution(ctx context.Context, ref string, rangeOverride *string, channelFilter string) (AgentVersionResolutionPreview, error) {
	if err := requireCatalogAdmin(ctx); err != nil {
		return AgentVersionResolutionPreview{}, err
	}
	if rangeOverride != nil {
		if err := domain.ValidateVersionRange(*rangeOverride); err != nil {
			return AgentVersionResolutionPreview{}, invalidArgument("range", err)
		}
	}
	if channelFilter != "" {
		if err := domain.ValidateChannel(channelFilter); err != nil {
			return AgentVersionResolutionPreview{}, invalidArgument("channel", err)
		}
	}

	var out AgentVersionResolutionPreview
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		a, err := agentByRef(ctx, q, ref)
		if err != nil {
			return err
		}
		policy, err := domain.ParseAgentVersionPolicy(a.VersionPolicy)
		if err != nil {
			policy = domain.DefaultAgentVersionPolicy()
		}
		platformRange := policy.Range
		if rangeOverride != nil {
			platformRange = strings.TrimSpace(*rangeOverride)
		}

		versions, err := q.ListAgentVersions(ctx, a.ID)
		if err != nil {
			return err
		}
		verByID := make(map[string]string, len(versions))
		for _, v := range versions {
			verByID[v.ID] = v.Version
		}

		rtCtx := loadDefaultRuntimeVersionContext(ctx, q)
		imageVer := ""
		if a.Kind != domain.AgentKindACP {
			imageVer = rtCtx.installedCLIs[a.Key]
		}
		overrides, err := q.ListRuntimeCLIOverrides(ctx)
		if err != nil {
			return err
		}
		overrideVer := ""
		if a.Kind != domain.AgentKindACP {
			overrideVer = activeOverrideVersionByKey(overrides)[a.Key]
		}

		cands := buildAgentCandidates(versions, imageVer)
		resolveOne := func(ch, tenantRange, pinnedID string) AgentVersionResolutionOutcome {
			if overrideVer != "" {
				return AgentVersionResolutionOutcome{Version: overrideVer, Source: domain.VersionSourceOverride}
			}
			res := domain.ResolveAgentVersion(domain.AgentVersionResolveInput{
				Candidates:        cands,
				PlatformRange:     platformRange,
				TenantRange:       tenantRange,
				PinnedVersionID:   pinnedID,
				Channel:           ch,
				RuntimeVersion:    rtCtx.version,
				RuntimeConstraint: rtCtx.constraints[a.Key],
				UpgradePolicy:     domain.TenantAgentUpgradeFollowLatest,
			})
			return AgentVersionResolutionOutcome{
				Version: res.Candidate.Version,
				Source:  res.Source,
				Warning: res.Warning,
			}
		}

		tenantRows, err := q.ListTenantAgentConfigsForPreview(ctx, sqlc.ListTenantAgentConfigsForPreviewParams{
			AgentID:   a.ID,
			PageLimit: 200,
		})
		if err != nil {
			return err
		}
		tenants := make([]AgentTenantResolutionPreview, 0, len(tenantRows))
		for _, tr := range tenantRows {
			ch := tr.Channel
			if ch == "" || a.Kind == domain.AgentKindACP {
				ch = "stable"
			}
			if channelFilter != "" && ch != channelFilter {
				continue
			}
			pinnedID := ""
			pinnedVer := ""
			if tr.PinnedVersionID.Valid {
				pinnedID = tr.PinnedVersionID.String
				pinnedVer = verByID[pinnedID]
			}
			outcome := resolveOne(ch, tr.VersionRange, pinnedID)
			tenants = append(tenants, AgentTenantResolutionPreview{
				TenantID:        tr.TenantID,
				TenantSlug:      tr.TenantSlug,
				TenantName:      tr.TenantName,
				Channel:         ch,
				VersionRange:    tr.VersionRange,
				PinnedVersion:   pinnedVer,
				UpgradePolicy:   domain.NormalizeTenantAgentUpgradePolicy(tr.UpgradePolicy),
				ResolvedVersion: outcome.Version,
				Source:          outcome.Source,
				Warning:         outcome.Warning,
			})
		}

		out = AgentVersionResolutionPreview{
			AgentKey:        a.Key,
			RuntimeVersion:  rtCtx.version,
			ImageVersion:    imageVer,
			PlatformRange:   platformRange,
			OverrideVersion: overrideVer,
			DefaultStable:   resolveOne("stable", "", ""),
			DefaultBeta:     resolveOne("beta", "", ""),
			Tenants:         tenants,
		}
		if s.audit != nil {
			params := map[string]any{
				"agent_key":    a.Key,
				"tenant_count": len(tenants),
			}
			if rangeOverride != nil {
				params["range"] = strings.TrimSpace(*rangeOverride)
			}
			if channelFilter != "" {
				params["channel"] = channelFilter
			}
			return s.audit.Record(ctx, q, audit.Entry{
				ActorRole:    "super_admin",
				Action:       "previewAgentVersionResolution",
				ResourceType: "agent",
				ResourceID:   a.ID,
				Params:       params,
			})
		}
		return nil
	})
	return out, err
}
