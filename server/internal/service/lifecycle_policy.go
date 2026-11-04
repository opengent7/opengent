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

// PolicyRef 指定计算生效策略的对象；空字段表示不涉及该层。
type PolicyRef struct {
	ProjectID  string
	TargetID   string
	ClassID    string
	InstanceID string
}

// lifecycleLayers 读取 ref 适用的各层策略，按层级顺序返回；upTo 非空时只返回该层级之上的层（用于计算"上级生效值"）。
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

// effectiveLifecycle 返回 ref 的生效策略。
func effectiveLifecycle(ctx context.Context, q *sqlc.Queries, tenantID string, ref PolicyRef) (domain.Lifecycle, error) {
	layers, err := lifecycleLayers(ctx, q, tenantID, ref, "")
	if err != nil {
		return domain.Lifecycle{}, err
	}
	return domain.MergeLifecycle(layers), nil
}

// instancePolicyRef 返回实例适用的各层对象（规格按 key 查找；规格已删除时不参与合并）。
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

// instanceLifecycle 返回实例的生效策略。
func instanceLifecycle(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (domain.Lifecycle, error) {
	ref, err := instancePolicyRef(ctx, q, inst)
	if err != nil {
		return domain.Lifecycle{}, err
	}
	return effectiveLifecycle(ctx, q, inst.TenantID, ref)
}

// LifecyclePolicyService 维护生命周期策略（需求文档 §5.3.6、§10.2.7）。
type LifecyclePolicyService struct {
	store Store
	audit *audit.Recorder
	clock clock.Clock
}

// NewLifecyclePolicyService 创建 LifecyclePolicyService。
func NewLifecyclePolicyService(s Store, rec *audit.Recorder, c clock.Clock) *LifecyclePolicyService {
	return &LifecyclePolicyService{store: s, audit: rec, clock: c}
}

// resetIdleClock 让受该层策略影响的运行中实例从现在起重新计算空闲时长（修改存活时间立即生效，需求文档 §5.3.1）。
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

// LifecyclePolicyView 是一层策略（未保存时 Policy.ID 为空）。
type LifecyclePolicyView struct {
	Policy   sqlc.LifecyclePolicy
	Settings domain.LifecycleSettings
}

// EffectiveLifecycle 是生效策略与成员可设置的存活时间范围。
type EffectiveLifecycle struct {
	Values domain.Lifecycle
	// MemberAdjustable、MemberMaxMinutes 描述成员（实例层）可设置的存活时间；MemberMaxMinutes 为 0 表示不限。
	MemberAdjustable bool
	MemberMaxMinutes int64
	// HibernateAt 是按策略预计的休眠时间（只在按实例查询且实例运行中、会自动休眠时给出）。
	HibernateAt *time.Time
}

// policyAccess 是调用者对某一层的读写能力。
type policyAccess struct {
	writer   domain.PolicyWriter
	canWrite bool
	ref      PolicyRef // 计算上级生效值使用
}

// access 校验对象存在且调用者可见，返回读写能力。不可见的对象一律 NOT_FOUND。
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

// List 返回本租户保存的全部策略（租户管理员）。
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
			out = append(out, LifecyclePolicyView{Policy: r, Settings: st})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list lifecycle policies: %w", err)
	}
	return out, nil
}

// Get 返回某一层保存的策略。
func (s *LifecyclePolicyService) Get(ctx context.Context, level domain.PolicyLevel, scopeID string) (*LifecyclePolicyView, error) {
	var out *LifecyclePolicyView
	err := s.scoped(ctx, func(q *sqlc.Queries, sc policyScope) error {
		if _, err := s.access(ctx, q, sc, level, scopeID); err != nil {
			return err
		}
		r, err := q.GetLifecyclePolicy(ctx, sqlc.GetLifecyclePolicyParams{TenantID: sc.tenantID, Level: string(level), ScopeID: scopeID})
		if errors.Is(err, pgx.ErrNoRows) {
			out = &LifecyclePolicyView{Policy: sqlc.LifecyclePolicy{Level: string(level), ScopeID: scopeID}}
			return nil
		}
		if err != nil {
			return err
		}
		st, err := domain.ParseLifecycleSettings(r.Settings)
		out = &LifecyclePolicyView{Policy: r, Settings: st}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("get lifecycle policy: %w", err)
	}
	return out, nil
}

// Set 整体替换某一层的设置，按写入者与上级生效值校验（domain.CheckPolicyWrite）。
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
		out = &LifecyclePolicyView{Policy: r, Settings: st}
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

// Delete 删除某一层的策略（该层改为继承上一层）。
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

// Effective 返回生效策略：instanceID 非空时为该实例（所有者或管理员），否则为项目（项目成员可见）与可选的目标、规格。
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
				// 机器必须对项目可见（与调度器、机器列表同一个可见范围查询，第 334 项），否则与不存在相同：知道机器 ID 不能读到它的策略。
				targets, err := q.ListVisibleTargets(ctx, sqlc.ListVisibleTargetsParams{
					TenantID: sc.tenantID, ProjectIds: []string{projectID}, TargetID: text(targetID), OwnerID: text(sc.p.UserID),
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

// projectRole 返回用户在项目中的角色；不是项目成员时为空字符串。
func projectRole(ctx context.Context, q *sqlc.Queries, tenantID, projectID, userID string) (string, error) {
	role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{TenantID: tenantID, ProjectID: projectID, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return role, err
}

// HibernateGrace 返回实例当前生效的休眠停止宽限时间。
func (s *LifecyclePolicyService) HibernateGrace(ctx context.Context, inst sqlc.AgentInstance) (time.Duration, error) {
	var policy domain.Lifecycle
	err := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		var err error
		policy, err = instanceLifecycle(ctx, q, inst)
		return err
	})
	return time.Duration(policy.HibernateGraceSeconds) * time.Second, err
}
