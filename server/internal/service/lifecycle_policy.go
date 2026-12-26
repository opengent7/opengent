package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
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

const sweeperConcurrency = 32

type lifecycleLayerKey struct {
	level   domain.PolicyLevel
	scopeID string
}

type lifecycleScopeKey struct {
	projectID  string
	targetID   string
	classID    string
	instanceID string
}

type tenantLifecycleResolver struct {
	classIDByKey map[string]string
	rawPolicies  map[lifecycleLayerKey]sqlc.LifecyclePolicy

	mu     sync.RWMutex
	parsed map[lifecycleLayerKey]domain.PolicyLayer
	merged map[lifecycleScopeKey]domain.Lifecycle
}

func newTenantLifecycleResolver(classes []sqlc.InstanceClass, policies []sqlc.LifecyclePolicy) *tenantLifecycleResolver {
	classIDByKey := make(map[string]string, len(classes))
	for _, cls := range classes {
		classIDByKey[cls.Key] = cls.ID
	}
	raw := make(map[lifecycleLayerKey]sqlc.LifecyclePolicy, len(policies))
	for _, r := range policies {
		if r.ScopeID == "" {
			continue
		}
		raw[lifecycleLayerKey{level: domain.PolicyLevel(r.Level), scopeID: r.ScopeID}] = r
	}
	return &tenantLifecycleResolver{
		classIDByKey: classIDByKey,
		rawPolicies:  raw,
		parsed:       map[lifecycleLayerKey]domain.PolicyLayer{},
		merged:       map[lifecycleScopeKey]domain.Lifecycle{},
	}
}

func loadTenantLifecycleResolver(ctx context.Context, q *sqlc.Queries, tenantID string) (*tenantLifecycleResolver, error) {
	classes, err := q.ListInstanceClasses(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list instance classes: %w", err)
	}
	policies, err := q.ListLifecyclePolicies(ctx, sqlc.ListLifecyclePoliciesParams{TenantID: tenantID})
	if err != nil {
		return nil, fmt.Errorf("load lifecycle policies: %w", err)
	}
	return newTenantLifecycleResolver(classes, policies), nil
}

func (r *tenantLifecycleResolver) parsedLayer(key lifecycleLayerKey, row sqlc.LifecyclePolicy) (domain.PolicyLayer, error) {
	r.mu.RLock()
	layer, ok := r.parsed[key]
	r.mu.RUnlock()
	if ok {
		return layer, nil
	}
	st, err := domain.ParseLifecycleSettings(row.Settings)
	if err != nil {
		return domain.PolicyLayer{}, fmt.Errorf("policy %s: %w", row.ID, err)
	}
	layer = domain.PolicyLayer{Level: key.level, Settings: st, Bounded: row.Bounded}
	r.mu.Lock()
	r.parsed[key] = layer
	r.mu.Unlock()
	return layer, nil
}

func (r *tenantLifecycleResolver) forInstance(inst sqlc.AgentInstance) (domain.Lifecycle, error) {
	classID := r.classIDByKey[inst.InstanceClass]
	instScopeID := ""
	if _, ok := r.rawPolicies[lifecycleLayerKey{level: domain.PolicyInstance, scopeID: inst.ID}]; ok {
		instScopeID = inst.ID
	}
	scopeKey := lifecycleScopeKey{
		projectID:  inst.ProjectID,
		targetID:   inst.TargetID.String,
		classID:    classID,
		instanceID: instScopeID,
	}
	r.mu.RLock()
	if pol, ok := r.merged[scopeKey]; ok {
		r.mu.RUnlock()
		return pol, nil
	}
	r.mu.RUnlock()

	layers := make([]domain.PolicyLayer, 0, len(domain.PolicyLevels))
	for _, lv := range domain.PolicyLevels {
		var scopeID string
		switch lv {
		case domain.PolicyTenant:
			scopeID = inst.TenantID
		case domain.PolicyProject:
			scopeID = inst.ProjectID
		case domain.PolicyTarget:
			scopeID = inst.TargetID.String
		case domain.PolicyInstanceClass:
			scopeID = classID
		case domain.PolicyInstance:
			scopeID = instScopeID
		}
		if scopeID == "" {
			continue
		}
		key := lifecycleLayerKey{level: lv, scopeID: scopeID}
		row, ok := r.rawPolicies[key]
		if !ok {
			continue
		}
		layer, err := r.parsedLayer(key, row)
		if err != nil {
			return domain.Lifecycle{}, err
		}
		layers = append(layers, layer)
	}
	pol := domain.MergeLifecycle(layers)
	r.mu.Lock()
	r.merged[scopeKey] = pol
	r.mu.Unlock()
	return pol, nil
}

type tenantLifecycleCache struct {
	mu       sync.Mutex
	loaded   bool
	resolver *tenantLifecycleResolver
}

type sweepLifecycleCache struct {
	store   Store
	mu      sync.Mutex
	tenants map[string]*tenantLifecycleCache
}

func newSweepLifecycleCache(s Store) *sweepLifecycleCache {
	return &sweepLifecycleCache{
		store:   s,
		tenants: map[string]*tenantLifecycleCache{},
	}
}

func (c *sweepLifecycleCache) tenantEntry(tenantID string) *tenantLifecycleCache {
	c.mu.Lock()
	entry := c.tenants[tenantID]
	if entry == nil {
		entry = &tenantLifecycleCache{}
		c.tenants[tenantID] = entry
	}
	c.mu.Unlock()
	return entry
}

func (c *sweepLifecycleCache) ensureLoaded(ctx context.Context, tenantID string, entry *tenantLifecycleCache) error {
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.loaded {
		return nil
	}
	var (
		classes  []sqlc.InstanceClass
		policies []sqlc.LifecyclePolicy
	)
	if err := withScopeReadBatch(ctx, c.store, store.Scope{TenantID: tenantID, ReadOnly: true},
		func(q *sqlc.Queries) error {
			var err error
			classes, err = q.ListInstanceClasses(ctx, tenantID)
			if err != nil {
				return fmt.Errorf("list instance classes: %w", err)
			}
			return nil
		},
		func(q *sqlc.Queries) error {
			var err error
			policies, err = q.ListLifecyclePolicies(ctx, sqlc.ListLifecyclePoliciesParams{TenantID: tenantID})
			if err != nil {
				return fmt.Errorf("load lifecycle policies: %w", err)
			}
			return nil
		},
	); err != nil {
		return err
	}
	entry.resolver = newTenantLifecycleResolver(classes, policies)
	entry.loaded = true
	return nil
}

func (c *sweepLifecycleCache) forInstance(ctx context.Context, inst sqlc.AgentInstance) (domain.Lifecycle, error) {
	entry := c.tenantEntry(inst.TenantID)
	if err := c.ensureLoaded(ctx, inst.TenantID, entry); err != nil {
		return domain.Lifecycle{}, err
	}
	return entry.resolver.forInstance(inst)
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
		if err != nil {
			return policyAccess{}, notFoundOr(err, "instance")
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
		if err != nil {
			return notFoundOr(err, "lifecycle_policy")
		}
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
			if err != nil {
				return notFoundOr(err, "instance")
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
				if err != nil {
					return notFoundOr(err, "instance_class")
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

func (s *LifecyclePolicyService) LifecyclePolicy(ctx context.Context, inst sqlc.AgentInstance) (domain.Lifecycle, error) {
	var policy domain.Lifecycle
	err := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		var err error
		policy, err = instanceLifecycle(ctx, q, inst)
		return err
	})
	return policy, err
}

func (s *LifecyclePolicyService) HibernateGrace(ctx context.Context, inst sqlc.AgentInstance) (time.Duration, error) {
	policy, err := s.LifecyclePolicy(ctx, inst)
	return time.Duration(policy.HibernateGraceSeconds) * time.Second, err
}
