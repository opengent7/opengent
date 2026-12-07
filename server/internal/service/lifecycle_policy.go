package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type PolicyRef struct {
	ProjectID  string
	TargetID   string
	ClassID    string
	InstanceID string
}

func lifecycleLayers(ctx context.Context, q *sqlc.Queries, tenantID string, ref PolicyRef, upTo domain.PolicyLevel) ([]domain.PolicyLayer, error) {
	rows, err := q.ListLifecyclePolicyLayers(ctx, sqlc.ListLifecyclePolicyLayersParams{
		TenantID: tenantID, ProjectID: ref.ProjectID, TargetID: ref.TargetID, ClassID: ref.ClassID, InstanceID: ref.InstanceID,
	})
	if err != nil {
		return nil, fmt.Errorf("load lifecycle policies: %w", err)
	}
	byLevel := map[domain.PolicyLevel]sqlc.LifecyclePolicy{}
	for _, r := range rows {
		if r.ScopeID != "" {
			byLevel[domain.PolicyLevel(r.Level)] = r
		}
	}
	var layers []domain.PolicyLayer
	for _, lv := range domain.PolicyLevels {
		if lv == upTo {
			break
		}
		r, ok := byLevel[lv]
		if !ok {
			continue
		}
		s, err := domain.ParseLifecycleSettings(r.Settings)
		if err != nil {
			return nil, fmt.Errorf("policy %s: %w", r.ID, err)
		}
		layers = append(layers, domain.PolicyLayer{Level: lv, Settings: s, Bounded: r.Bounded})
	}
	return layers, nil
}

func effectiveLifecycle(ctx context.Context, q *sqlc.Queries, tenantID string, ref PolicyRef) (domain.Lifecycle, error) {
	layers, err := lifecycleLayers(ctx, q, tenantID, ref, "")
	if err != nil {
		return domain.Lifecycle{}, err
	}
	return domain.MergeLifecycle(layers), nil
}

func instancePolicyRef(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (PolicyRef, error) {
	ref := PolicyRef{ProjectID: inst.ProjectID, InstanceID: inst.ID, TargetID: inst.TargetID.String}
	c, err := q.GetInstanceClassByKey(ctx, sqlc.GetInstanceClassByKeyParams{TenantID: inst.TenantID, Key: inst.InstanceClass})
	switch {
	case err == nil:
		ref.ClassID = c.ID
	case !errors.Is(err, pgx.ErrNoRows):
		return ref, err
	}
	return ref, nil
}

func instanceLifecycle(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (domain.Lifecycle, error) {
	ref, err := instancePolicyRef(ctx, q, inst)
	if err != nil {
		return domain.Lifecycle{}, err
	}
	return effectiveLifecycle(ctx, q, inst.TenantID, ref)
}

type LifecyclePolicyService struct {
	store Store
	audit *audit.Recorder
	clock clock.Clock
}

func NewLifecyclePolicyService(s Store, rec *audit.Recorder, c clock.Clock) *LifecyclePolicyService {
	return &LifecyclePolicyService{store: s, audit: rec, clock: c}
}

func (s *LifecyclePolicyService) resetIdleClock(ctx context.Context, q *sqlc.Queries, tenantID string, level domain.PolicyLevel, scopeID string) error {
	arg := sqlc.ResetIdleClockParams{TenantID: tenantID, At: ts(s.clock.Now())}
	switch level {
	case domain.PolicyProject:
		arg.ProjectID = text(scopeID)
	case domain.PolicyTarget:
		arg.TargetID = text(scopeID)
	case domain.PolicyInstanceClass:
		c, err := q.GetInstanceClass(ctx, sqlc.GetInstanceClassParams{TenantID: tenantID, ID: scopeID})
		if err != nil {
			return err
		}
		arg.InstanceClass = text(c.Key)
	case domain.PolicyInstance:
		arg.ID = text(scopeID)
	}
	return q.ResetIdleClock(ctx, arg)
}

type EffectiveLifecycle struct {
	Values           domain.Lifecycle
	MemberAdjustable bool
	MemberMaxMinutes int64
	HibernateAt      *time.Time
}

type policyAccess struct {
	writer   domain.PolicyWriter
	canWrite bool
	ref      PolicyRef
}

// 不可见对象一律返回 NOT_FOUND，防存在性泄露。
func (s *LifecyclePolicyService) access(ctx context.Context, q *sqlc.Queries, sc policyScope, level domain.PolicyLevel, scopeID string) (policyAccess, error) {
	p := sc.p
	tenantAdmin := authz.CanTenant(p, authz.LifecyclePolicyManage) == nil
	switch level {
	case domain.PolicyTenant:
		if scopeID != sc.tenantID {
			return policyAccess{}, errs.NotFound("lifecycle_policy")
		}
		if !tenantAdmin {
			return policyAccess{}, authz.CanTenant(p, authz.LifecyclePolicyManage)
		}
		return policyAccess{writer: domain.WriterTenantAdmin, canWrite: true}, nil
	case domain.PolicyTarget, domain.PolicyInstanceClass:
		if !tenantAdmin {
			return policyAccess{}, authz.CanTenant(p, authz.LifecyclePolicyManage)
		}
		var err error
		if level == domain.PolicyTarget {
			_, err = q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: sc.tenantID, ID: scopeID})
		} else {
			_, err = q.GetInstanceClass(ctx, sqlc.GetInstanceClassParams{TenantID: sc.tenantID, ID: scopeID})
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return policyAccess{}, errs.NotFound(string(level))
		}
		return policyAccess{writer: domain.WriterTenantAdmin, canWrite: true}, err
	case domain.PolicyProject:
		if err := projectVisible(ctx, q, sc.tenantID, scopeID, p); err != nil {
			return policyAccess{}, err
		}
		role, err := projectRole(ctx, q, sc.tenantID, scopeID, p.UserID)
		if err != nil {
			return policyAccess{}, err
		}
		a := policyAccess{writer: domain.WriterProjectAdmin, ref: PolicyRef{}}
		if tenantAdmin {
			a.writer = domain.WriterTenantAdmin
		}
		a.canWrite = authz.CanProject(p, role, authz.ProjectUpdate) == nil
		return a, nil
	case domain.PolicyInstance:
		inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.tenantID, ID: scopeID})
		if errors.Is(err, pgx.ErrNoRows) {
			return policyAccess{}, errs.NotFound("instance")
		}
		if err != nil {
			return policyAccess{}, err
		}
		if _, err := instanceAccess(ctx, q, inst, p); err != nil {
			return policyAccess{}, err
		}
		ref, err := instancePolicyRef(ctx, q, inst)
		if err != nil {
			return policyAccess{}, err
		}
		w := domain.WriterMember
		if tenantAdmin {
			w = domain.WriterTenantAdmin
		}
		return policyAccess{writer: w, canWrite: true, ref: ref}, nil
	}
	return policyAccess{}, invalidArgument("level", fmt.Errorf("unknown level %q", level))
}

type policyScope struct {
	tenantID string
	p        authz.Principal
}

func (s *LifecyclePolicyService) scoped(ctx context.Context, fn func(q *sqlc.Queries, sc policyScope) error) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return err
	}
	return s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		return fn(q, policyScope{tenantID: sc.TenantID, p: p})
	})
}

func (s *LifecyclePolicyService) List(ctx context.Context, level string) ([]LifecyclePolicyView, error) {
	var out []LifecyclePolicyView
	err := s.scoped(ctx, func(q *sqlc.Queries, sc policyScope) error {
		if err := authz.CanTenant(sc.p, authz.LifecyclePolicyManage); err != nil {
			return err
		}
		rows, err := q.ListLifecyclePolicies(ctx, sqlc.ListLifecyclePoliciesParams{TenantID: sc.tenantID, Level: optText(level)})
		if err != nil {
			return err
		}
		for _, r := range rows {
			st, err := domain.ParseLifecycleSettings(r.Settings)
			if err != nil {
				return err
			}
			out = append(out, newLifecyclePolicyView(r, st))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list lifecycle policies: %w", err)
	}
	return out, nil
}

func (s *LifecyclePolicyService) Get(ctx context.Context, level domain.PolicyLevel, scopeID string) (*LifecyclePolicyView, error) {
	var out *LifecyclePolicyView
	err := s.scoped(ctx, func(q *sqlc.Queries, sc policyScope) error {
		if _, err := s.access(ctx, q, sc, level, scopeID); err != nil {
			return err
		}
		r, err := q.GetLifecyclePolicy(ctx, sqlc.GetLifecyclePolicyParams{TenantID: sc.tenantID, Level: string(level), ScopeID: scopeID})
		if errors.Is(err, pgx.ErrNoRows) {
			out = &LifecyclePolicyView{Level: string(level), ScopeID: scopeID}
			return nil
		}
		if err != nil {
			return err
		}
		st, err := domain.ParseLifecycleSettings(r.Settings)
		if err != nil {
			return err
		}
		v := newLifecyclePolicyView(r, st)
		out = &v
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("get lifecycle policy: %w", err)
	}
	return out, nil
}

func (s *LifecyclePolicyService) Set(ctx context.Context, level domain.PolicyLevel, scopeID string, st domain.LifecycleSettings) (*LifecyclePolicyView, error) {
	var out *LifecyclePolicyView
	err := s.scoped(ctx, func(q *sqlc.Queries, sc policyScope) error {
		a, err := s.access(ctx, q, sc, level, scopeID)
		if err != nil {
			return err
		}
		if !a.canWrite {
			return errs.New(errs.CodePermissionDenied, "permission denied").WithDetails(map[string]any{"action": "lifecycle_policy.write"})
		}
		if level == domain.PolicyProject && a.writer == domain.WriterProjectAdmin {
			cur, err := q.GetLifecyclePolicy(ctx, sqlc.GetLifecyclePolicyParams{TenantID: sc.tenantID, Level: string(level), ScopeID: scopeID})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err == nil && !cur.Bounded {
				return errs.New(errs.CodePermissionDenied, "this policy was set by a tenant admin").WithDetails(map[string]any{"action": "lifecycle_policy.write"})
			}
		}
		ref := a.ref
		if level == domain.PolicyProject {
			ref = PolicyRef{ProjectID: scopeID}
		}
		layers, err := lifecycleLayers(ctx, q, sc.tenantID, ref, level)
		if err != nil {
			return err
		}
		if err := domain.CheckPolicyWrite(a.writer, level, st, domain.MergeLifecycle(layers)); err != nil {
			notAdjustable := errors.Is(err, domain.ErrPolicyNotAdjustable)
			fieldForbidden := errors.Is(err, domain.ErrPolicyFieldNotHere) &&
				a.writer != domain.WriterTenantAdmin && level != domain.PolicyInstance
			if notAdjustable || fieldForbidden {
				return errs.Wrap(errs.CodePermissionDenied, err.Error(), err)
			}
			return invalidArgument("settings", err)
		}
		r, err := q.UpsertLifecyclePolicy(ctx, sqlc.UpsertLifecyclePolicyParams{
			ID: ids.New(ids.LifecyclePolicy), TenantID: sc.tenantID, Level: string(level), ScopeID: scopeID,
			Settings: st.JSON(), Bounded: a.writer == domain.WriterProjectAdmin, UpdatedBy: sc.p.UserID,
		})
		if err != nil {
			var constraint *pgconn.PgError
			if errors.As(err, &constraint) && constraint.Code == "23503" && constraint.TableName == "lifecycle_policies" {
				// 对象可能在 access 检查之后被并发删除；外键保证不会写入孤儿策略。
				return errs.NotFound(string(level))
			}
			return err
		}
		v := newLifecyclePolicyView(r, st)
		out = &v
		if err := s.resetIdleClock(ctx, q, sc.tenantID, level, scopeID); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "setLifecyclePolicy", ResourceType: "lifecycle_policy", ResourceID: r.ID,
			Params: map[string]any{"level": level, "scope_id": scopeID, "settings": st},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("set lifecycle policy: %w", err)
	}
	return out, nil
}

func (s *LifecyclePolicyService) Delete(ctx context.Context, level domain.PolicyLevel, scopeID string) error {
	err := s.scoped(ctx, func(q *sqlc.Queries, sc policyScope) error {
		a, err := s.access(ctx, q, sc, level, scopeID)
		if err != nil {
			return err
		}
		if !a.canWrite {
			return errs.New(errs.CodePermissionDenied, "permission denied").WithDetails(map[string]any{"action": "lifecycle_policy.write"})
		}
		r, err := q.GetLifecyclePolicy(ctx, sqlc.GetLifecyclePolicyParams{TenantID: sc.tenantID, Level: string(level), ScopeID: scopeID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("lifecycle_policy")
		}
		if err != nil {
			return err
		}
		// 项目管理员不能删除租户管理员为项目设置的策略（可能比租户值更宽松）。
		if level == domain.PolicyProject && a.writer == domain.WriterProjectAdmin && !r.Bounded {
			return errs.New(errs.CodePermissionDenied, "this policy was set by a tenant admin").WithDetails(map[string]any{"action": "lifecycle_policy.write"})
		}
		if _, err := q.DeleteLifecyclePolicy(ctx, sqlc.DeleteLifecyclePolicyParams{TenantID: sc.tenantID, Level: string(level), ScopeID: scopeID}); err != nil {
			return err
		}
		if err := s.resetIdleClock(ctx, q, sc.tenantID, level, scopeID); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteLifecyclePolicy", ResourceType: "lifecycle_policy", ResourceID: r.ID,
			Params: map[string]any{"level": level, "scope_id": scopeID},
		})
	})
	if err != nil {
		return fmt.Errorf("delete lifecycle policy: %w", err)
	}
	return nil
}

func (s *LifecyclePolicyService) Effective(ctx context.Context, instanceID, projectID, targetID, classKey string) (*EffectiveLifecycle, error) {
	var out *EffectiveLifecycle
	err := s.scoped(ctx, func(q *sqlc.Queries, sc policyScope) error {
		var (
			ref  PolicyRef
			inst *sqlc.AgentInstance
		)
		switch {
		case instanceID != "":
			i, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.tenantID, ID: instanceID})
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("instance")
			}
			if err != nil {
				return err
			}
			if _, err := instanceAccess(ctx, q, i, sc.p); err != nil {
				return err
			}
			if ref, err = instancePolicyRef(ctx, q, i); err != nil {
				return err
			}
			inst = &i
		case projectID != "":
			if err := projectVisible(ctx, q, sc.tenantID, projectID, sc.p); err != nil {
				return err
			}
			if targetID != "" {
				// 复用调度器可见范围查询，不可见时按不存在处理以防借 ID 探测策略。
				targets, err := q.ListVisibleTargets(ctx, sqlc.ListVisibleTargetsParams{
					TenantID: sc.tenantID, ProjectIds: []string{projectID}, TargetID: text(targetID),
				})
				if err != nil {
					return err
				}
				if len(targets) == 0 {
					return errs.NotFound("target")
				}
			}
			ref = PolicyRef{ProjectID: projectID, TargetID: targetID}
			if classKey != "" {
				c, err := q.GetInstanceClassByKey(ctx, sqlc.GetInstanceClassByKeyParams{TenantID: sc.tenantID, Key: classKey})
				if errors.Is(err, pgx.ErrNoRows) {
					return errs.NotFound("instance_class")
				}
				if err != nil {
					return err
				}
				ref.ClassID = c.ID
			}
		default:
			return invalidArgument("project_id", errors.New("instance_id or project_id is required"))
		}
		layers, err := lifecycleLayers(ctx, q, sc.tenantID, ref, "")
		if err != nil {
			return err
		}
		upperLayers, err := lifecycleLayers(ctx, q, sc.tenantID, ref, domain.PolicyInstance)
		if err != nil {
			return err
		}
		upper := domain.MergeLifecycle(upperLayers)
		out = &EffectiveLifecycle{
			Values: domain.MergeLifecycle(layers), MemberAdjustable: upper.MemberAdjustable, MemberMaxMinutes: upper.IdleTimeoutMinutes,
		}
		if inst != nil {
			out.HibernateAt = HibernateAt(*inst, out.Values)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("effective lifecycle policy: %w", err)
	}
	return out, nil
}

func projectRole(ctx context.Context, q *sqlc.Queries, tenantID, projectID, userID string) (string, error) {
	role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{TenantID: tenantID, ProjectID: projectID, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return role, err
}

func (s *LifecyclePolicyService) HibernateGrace(ctx context.Context, inst sqlc.AgentInstance) (time.Duration, error) {
	var policy domain.Lifecycle
	err := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		var err error
		policy, err = instanceLifecycle(ctx, q, inst)
		return err
	})
	return time.Duration(policy.HibernateGraceSeconds) * time.Second, err
}
