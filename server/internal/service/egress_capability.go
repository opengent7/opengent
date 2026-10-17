package service

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// CapabilityEgress 是条目需要的一个远程目标与它在出站白名单中的状态（M1b S3）。
type CapabilityEgress struct {
	domain.EgressTarget
	Status    string
	RequestID string
}

// effectiveRules 返回 projectID 适用的规则：租户级与该项目的项目级规则，加上启用的预设（projectID 为空时只有租户级）。
func (s *EgressService) effectiveRules(ctx context.Context, q *sqlc.Queries, tenantID, projectID string) ([]domain.EgressRule, error) {
	rows, err := q.ListEgressRules(ctx, sqlc.ListEgressRulesParams{TenantID: tenantID, ProjectID: pgText(projectID)})
	if err != nil {
		return nil, err
	}
	out := make([]domain.EgressRule, 0, len(rows))
	for _, r := range rows {
		out = append(out, ruleFromRow(r))
	}
	presets, err := s.presetDomains(ctx, q, tenantID)
	if err != nil {
		return nil, err
	}
	for _, p := range presets {
		if p.Enabled {
			out = append(out, domain.PresetRules(p.Domains)...)
		}
	}
	return out, nil
}

func pgText(s string) pgtype.Text { return pgtype.Text{String: s, Valid: s != ""} }

// targetStatuses 计算目标的状态；项目的待审批申请覆盖 missing。
func (s *EgressService) targetStatuses(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, targets []domain.EgressTarget) ([]CapabilityEgress, error) {
	rules, err := s.effectiveRules(ctx, q, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	pending := map[domain.EgressTarget]string{}
	if projectID != "" {
		reqs, err := q.ListEgressRequests(ctx, sqlc.ListEgressRequestsParams{TenantID: tenantID, ProjectID: pgText(projectID), Status: pgText("pending")})
		if err != nil {
			return nil, err
		}
		for _, r := range reqs {
			for _, port := range effectiveRequestPorts(r.Ports) {
				pending[domain.EgressTarget{Domain: r.Domain, Port: port}] = r.ID
			}
		}
	}
	now := s.clock.Now()
	out := make([]CapabilityEgress, 0, len(targets))
	for _, t := range targets {
		c := CapabilityEgress{EgressTarget: t, Status: domain.EgressTargetStatus(t, rules, now)}
		if id, ok := pending[t]; ok && c.Status == domain.EgressMissing {
			c.Status, c.RequestID = domain.EgressPending, id
		}
		out = append(out, c)
	}
	return out, nil
}

func effectiveRequestPorts(ports []int32) []int32 {
	if len(ports) == 0 {
		return []int32{80, 443}
	}
	return ports
}

// CapabilityEgress 返回目标在 projectID（空为租户级）适用的白名单中的状态。调用方负责条目的访问检查。
func (s *EgressService) CapabilityEgress(ctx context.Context, projectID string, targets []domain.EgressTarget) ([]CapabilityEgress, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	var out []CapabilityEgress
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		var err error
		out, err = s.targetStatuses(ctx, q, sc.TenantID, projectID, targets)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("capability egress: %w", err)
	}
	return out, nil
}

// AllowEgressInput 是确认放行条目需要的域名。
type AllowEgressInput struct {
	// ProjectID 为空时加入租户级规则（租户公用条目）；否则为项目级（项目自用条目）。
	ProjectID string
	Targets   []domain.EgressTarget
	// Description 记录在规则或申请中（例如"MCP Server jira"）。
	Description string
	// Action、ResourceType、ResourceID 是审计（接口的 operationId 与条目）。
	Action, ResourceType, ResourceID string
}

// AllowCapabilityEgress 把管理员确认的目标加入出站白名单（需求文档 §9.8"启用远程 MCP 时……由租户管理员确认"）：
// 租户级由租户管理员直接添加；项目级由租户管理员直接添加，项目管理员为每个目标提交放行申请（N4）。已放行、待审批与被拒绝
// 规则拦截的目标不处理。规则来源记为 capability，60 秒内下发到节点。
func (s *EgressService) AllowCapabilityEgress(ctx context.Context, in AllowEgressInput) ([]CapabilityEgress, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	tenantAdmin := authz.CanTenant(p, authz.EgressManage) == nil
	if in.ProjectID == "" && !tenantAdmin {
		return nil, authz.CanTenant(p, authz.EgressManage)
	}
	var missing []domain.EgressTarget
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if in.ProjectID != "" && !tenantAdmin {
			role, err := projectRole(ctx, q, sc.TenantID, in.ProjectID, p.UserID)
			if err != nil {
				return err
			}
			if err := authz.CanProject(p, role, authz.ProjectUpdate); err != nil {
				return err
			}
		}
		statuses, err := s.targetStatuses(ctx, q, sc.TenantID, in.ProjectID, in.Targets)
		if err != nil {
			return err
		}
		for _, st := range statuses {
			if st.Status == domain.EgressMissing {
				missing = append(missing, st.EgressTarget)
			}
		}
		if !tenantAdmin {
			return nil // 项目管理员：在事务之外逐个提交申请
		}
		return s.allowCapabilityEgressTx(ctx, q, tx, sc.TenantID, p.UserID, in, missing)
	})
	if err != nil {
		return nil, fmt.Errorf("allow capability egress: %w", err)
	}
	if !tenantAdmin {
		var requests []string
		for _, t := range missing {
			r, err := s.CreateRequest(ctx, EgressRequestInput{ProjectID: in.ProjectID, Rule: t.Rule(), Reason: in.Description})
			if err != nil {
				return nil, err
			}
			requests = append(requests, r.ID)
		}
		if err := s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
			return s.audit.Record(ctx, q, audit.Entry{
				Action: in.Action, ResourceType: in.ResourceType, ResourceID: in.ResourceID,
				Params: map[string]any{"project_id": in.ProjectID, "targets": targetNames(missing), "egress_request_ids": requests},
			})
		}); err != nil {
			return nil, err
		}
	}
	return s.CapabilityEgress(ctx, in.ProjectID, in.Targets)
}

// AllowCapabilityEgressTx 在调用方事务中放行租户管理员已确认的目标。
func (s *EgressService) AllowCapabilityEgressTx(
	ctx context.Context, q *sqlc.Queries, tx pgx.Tx, tenantID, userID string, in AllowEgressInput,
) error {
	statuses, err := s.targetStatuses(ctx, q, tenantID, in.ProjectID, in.Targets)
	if err != nil {
		return err
	}
	var missing []domain.EgressTarget
	for _, st := range statuses {
		if st.Status == domain.EgressMissing {
			missing = append(missing, st.EgressTarget)
		}
	}
	return s.allowCapabilityEgressTx(ctx, q, tx, tenantID, userID, in, missing)
}

func (s *EgressService) allowCapabilityEgressTx(
	ctx context.Context, q *sqlc.Queries, tx pgx.Tx, tenantID, userID string, in AllowEgressInput, missing []domain.EgressTarget,
) error {
	added := make([]string, 0, len(missing))
	for _, t := range missing {
		rule, err := t.Rule().Normalize()
		if err != nil {
			return egressRuleErr(err)
		}
		r, err := insertEgressRule(ctx, q, tenantID, in.ProjectID, rule, in.Description, "capability", userID)
		if err != nil {
			return err
		}
		added = append(added, r.ID)
	}
	if len(added) > 0 {
		if err := s.changed(ctx, tx); err != nil {
			return err
		}
	}
	return s.audit.Record(ctx, q, audit.Entry{
		Action: in.Action, ResourceType: in.ResourceType, ResourceID: in.ResourceID,
		Params: map[string]any{"project_id": in.ProjectID, "targets": targetNames(missing), "egress_rule_ids": added},
	})
}

func targetNames(ts []domain.EgressTarget) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		out = append(out, fmt.Sprintf("%s:%d", t.Domain, t.Port))
	}
	slices.Sort(out)
	return out
}
