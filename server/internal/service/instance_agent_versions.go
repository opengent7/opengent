package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 成员为自己的实例选择 Agent 版本（PRD §9.5"成员选择"，待确认第 249 项，租户策略 member_version_choice，默认关）。

// checkMemberAgentVersions 校验成员选择的版本，返回去掉空值后的结果：非空时要求租户策略允许成员选择（PERMISSION_DENIED，
// details.reason=member_version_choice_disabled），版本必须属于该内置 Agent 且已发布（INVALID_ARGUMENT）。
func checkMemberAgentVersions(ctx context.Context, q *sqlc.Queries, tenantID string, in map[string]string) (map[string]string, error) {
	out, err := domain.NormalizeMemberAgentVersions(in)
	if err != nil {
		return nil, invalidArgument("agent_versions", err)
	}
	if len(out) == 0 {
		return out, nil
	}
	raw, err := q.GetTenantAgentPackagePolicy(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	policy, err := domain.ParseTenantAgentPackagePolicy(raw)
	if err != nil {
		return nil, err
	}
	if !policy.MemberVersionChoice {
		return nil, errs.Wrap(errs.CodePermissionDenied, domain.ErrMemberVersionChoiceOff.Error(), domain.ErrMemberVersionChoiceOff).
			WithDetails(map[string]any{"field": "agent_versions", "reason": "member_version_choice_disabled"})
	}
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
	}
	return out, nil
}

func memberAgentVersionsJSON(m map[string]string) []byte {
	if m == nil {
		m = map[string]string{}
	}
	raw, _ := json.Marshal(m) // 字符串映射，不会失败
	return raw
}

// SetAgentVersions 设置成员为实例选择的 Agent 版本（整体替换，第 249 项）。所有者与管理员可以修改；空映射清除选择（总是允许）。
// 在实例下次启动、唤醒或重启时生效。写审计。
func (s *InstanceService) SetAgentVersions(ctx context.Context, instanceID string, in map[string]string) (sqlc.AgentInstance, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return sqlc.AgentInstance{}, err
	}
	var out sqlc.AgentInstance
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("instance")
		}
		if err != nil {
			return err
		}
		if _, err := instanceAccess(ctx, q, inst, p); err != nil {
			return err
		}
		switch domain.InstanceState(inst.State) {
		case domain.StateDeleting, domain.StateReclaiming, domain.StateArchived, domain.StatePurged:
			return stateErr(domain.ErrInvalidState, inst.State)
		}
		versions, err := checkMemberAgentVersions(ctx, q, sc.TenantID, in)
		if err != nil {
			return err
		}
		if out, err = q.SetInstanceAgentVersions(ctx, sqlc.SetInstanceAgentVersionsParams{
			TenantID: inst.TenantID, ID: inst.ID, AgentVersions: memberAgentVersionsJSON(versions),
		}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "setInstanceAgentVersions", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"agent_versions": versions, "previous": domain.ParseMemberAgentVersions(inst.AgentVersions)},
		})
	})
	if err != nil {
		return sqlc.AgentInstance{}, fmt.Errorf("set agent versions of instance %s: %w", instanceID, instanceErr(err))
	}
	return out, nil
}
