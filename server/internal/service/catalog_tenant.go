package service

import (
	"context"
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
	RequiredProviderType string
	ProviderAvailable    bool
	UpdatedAt            *time.Time
}

type TenantAgentUpdate struct {
	Enabled       *bool
	PinnedVersion *string
	Channel       *string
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
		byAgent := map[string]sqlc.TenantAgent{}
		for _, r := range rows {
			byAgent[r.AgentID] = r
		}
		out = make([]TenantAgentView, 0, len(agents))
		for _, a := range agents {
			row, configured := byAgent[a.ID]
			v, err := tenantAgentView(a, row, configured, agentVersionRefs(versions, a.ID), types)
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
		// 先锁租户行再读取：tenant_agents 记录可能尚不存在而无法加行锁，避免并发局部更新互相覆盖。
		if err := q.LockTenantSettings(ctx, tenantID); err != nil {
			return err
		}
		cur, err := q.GetTenantAgent(ctx, sqlc.GetTenantAgentParams{TenantID: tenantID, AgentID: a.ID})
		configured := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		enabled, pinned, channel := cur.Enabled, cur.PinnedVersionID, cur.Channel
		if !configured {
			channel = "stable"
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
		if in.PinnedVersion != nil {
			ver := strings.TrimSpace(*in.PinnedVersion)
			params["pinned_version"] = ver
			pinned = pgtype.Text{}
			if ver != "" {
				v, err := q.GetAgentVersion(ctx, sqlc.GetAgentVersionParams{AgentID: a.ID, Version: ver})
				if errors.Is(err, pgx.ErrNoRows) {
					return errs.NotFound("agent version")
				}
				if err != nil {
					return err
				}
				if err := domain.ValidateTenantAgentUpdate(a.Kind, false, v.Status, ""); err != nil {
					return errs.Wrap(errs.CodeInvalidArgument, err.Error(), err).WithDetails(map[string]any{"field": "pinned_version", "status": v.Status})
				}
				pinned = text(v.ID)
			}
		}
		if !configured && in.Enabled == nil && in.PinnedVersion == nil && in.Channel == nil {
			return s.loadTenantAgent(ctx, q, tenantID, a, &out)
		}
		if _, err := q.UpsertTenantAgent(ctx, sqlc.UpsertTenantAgentParams{
			TenantID: tenantID, AgentID: a.ID, Enabled: enabled, PinnedVersionID: pinned, UpdatedBy: text(userID), Channel: channel,
		}); err != nil {
			return err
		}
		if err := s.loadTenantAgent(ctx, q, tenantID, a, &out); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "updateTenantAgent", ResourceType: "tenant_agent", ResourceID: a.ID, Params: params})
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
	*out, err = tenantAgentView(a, row, configured, agentVersionRefs(versions, a.ID), types)
	return err
}

func (s *CatalogService) tenantAgents(ctx context.Context, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err := authz.CanTenant(p, authz.AgentManage); err != nil {
		return err
	}
	if err := s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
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

func tenantAgentView(a sqlc.AgentDefinition, row sqlc.TenantAgent, configured bool, versions []domain.AgentVersionRef, providerTypes []string) (TenantAgentView, error) {
	out := TenantAgentView{
		Agent: newAgentView(a), Enabled: domain.TenantAgentEnabled(a.Kind, configured, row.Enabled), ProviderAvailable: true, UpdatedAt: utcTimePtr(row.UpdatedAt),
		Channel: "stable",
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
	if a.Kind != domain.AgentKindACP {
		if configured && row.Channel != "" {
			out.Channel = row.Channel
		}
		out.EffectiveVersion = domain.BuiltinAgentVersion(versions, pinnedID, out.Channel).Version
		return out, nil
	}
	spec, err := ACPSpecOf(a)
	if err != nil {
		return out, err
	}
	if spec != nil {
		out.RequiredProviderType = spec.ModelProviderType
		out.ProviderAvailable = slices.Contains(providerTypes, spec.ModelProviderType)
	}
	out.EffectiveVersion = domain.EffectiveAgentVersion(versions, pinnedID)
	return out, nil
}
