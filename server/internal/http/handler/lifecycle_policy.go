package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// LifecyclePolicyService 是生命周期策略接口依赖的用例。
type LifecyclePolicyService interface {
	List(ctx context.Context, level string) ([]service.LifecyclePolicyView, error)
	Get(ctx context.Context, level domain.PolicyLevel, scopeID string) (*service.LifecyclePolicyView, error)
	Set(ctx context.Context, level domain.PolicyLevel, scopeID string, st domain.LifecycleSettings) (*service.LifecyclePolicyView, error)
	Delete(ctx context.Context, level domain.PolicyLevel, scopeID string) error
	Effective(ctx context.Context, instanceID, projectID, targetID, classKey string) (*service.EffectiveLifecycle, error)
}

// ListLifecyclePolicies 返回本租户的策略。
func (a *API) ListLifecyclePolicies(ctx context.Context, req gen.ListLifecyclePoliciesRequestObject) (gen.ListLifecyclePoliciesResponseObject, error) {
	views, err := a.LifecyclePolicies.List(ctx, string(deref(req.Params.Level)))
	if err != nil {
		return nil, err
	}
	resp := gen.ListLifecyclePolicies200JSONResponse{Items: make([]gen.LifecyclePolicy, 0, len(views))}
	for i := range views {
		resp.Items = append(resp.Items, lifecyclePolicyDTO(&views[i]))
	}
	return resp, nil
}

// GetLifecyclePolicy 返回某一层的策略。
func (a *API) GetLifecyclePolicy(ctx context.Context, req gen.GetLifecyclePolicyRequestObject) (gen.GetLifecyclePolicyResponseObject, error) {
	v, err := a.LifecyclePolicies.Get(ctx, domain.PolicyLevel(req.Level), req.ScopeId)
	if err != nil {
		return nil, err
	}
	return gen.GetLifecyclePolicy200JSONResponse(lifecyclePolicyDTO(v)), nil
}

// SetLifecyclePolicy 设置某一层的策略。
func (a *API) SetLifecyclePolicy(ctx context.Context, req gen.SetLifecyclePolicyRequestObject) (gen.SetLifecyclePolicyResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	v, err := a.LifecyclePolicies.Set(ctx, domain.PolicyLevel(req.Level), req.ScopeId, lifecycleSettingsFrom(*req.Body))
	if err != nil {
		return nil, err
	}
	return gen.SetLifecyclePolicy200JSONResponse(lifecyclePolicyDTO(v)), nil
}

// DeleteLifecyclePolicy 删除某一层的策略。
func (a *API) DeleteLifecyclePolicy(ctx context.Context, req gen.DeleteLifecyclePolicyRequestObject) (gen.DeleteLifecyclePolicyResponseObject, error) {
	if err := a.LifecyclePolicies.Delete(ctx, domain.PolicyLevel(req.Level), req.ScopeId); err != nil {
		return nil, err
	}
	return gen.DeleteLifecyclePolicy204Response{}, nil
}

// GetEffectiveLifecyclePolicy 返回生效策略。
func (a *API) GetEffectiveLifecyclePolicy(ctx context.Context, req gen.GetEffectiveLifecyclePolicyRequestObject) (gen.GetEffectiveLifecyclePolicyResponseObject, error) {
	p := req.Params
	e, err := a.LifecyclePolicies.Effective(ctx, deref(p.InstanceId), deref(p.ProjectId), deref(p.TargetId), deref(p.InstanceClass))
	if err != nil {
		return nil, err
	}
	resp := gen.GetEffectiveLifecyclePolicy200JSONResponse{
		Values: lifecycleValuesDTO(e.Values), Sources: map[string]gen.EffectiveLifecyclePolicySources{},
	}
	for k, v := range e.Values.Sources {
		resp.Sources[k] = gen.EffectiveLifecyclePolicySources(v)
	}
	resp.MemberIdleTimeout.Adjustable = e.MemberAdjustable
	resp.MemberIdleTimeout.MinMinutes = domain.MinIdleTimeoutMinutes
	resp.MemberIdleTimeout.MaxMinutes = e.MemberMaxMinutes
	if e.HibernateAt != nil {
		at := e.HibernateAt.UTC()
		resp.HibernateAt = &at
	}
	return resp, nil
}

func lifecycleSettingsFrom(b gen.LifecycleSettings) domain.LifecycleSettings {
	s := domain.LifecycleSettings{
		IdleTimeoutMinutes: b.IdleTimeoutMinutes, MemberAdjustable: b.MemberAdjustable, KeepAwakeMaxHours: b.KeepAwakeMaxHours,
		PendingApprovalHoldMinutes: b.PendingApprovalHoldMinutes, HibernateGraceSeconds: b.HibernateGraceSeconds,
		MemberPinAllowed: b.MemberPinAllowed, DeletionGraceHours: b.DeletionGraceHours, ReclaimAfterDays: b.ReclaimAfterDays,
		SnapshotOnReclaim: b.SnapshotOnReclaim, ArchiveRetentionDays: b.ArchiveRetentionDays,
		SnapshotIntervalHours: b.SnapshotIntervalHours, SnapshotRetain: b.SnapshotRetain,
	}
	if b.ReclaimNoticeDays != nil {
		s.ReclaimNoticeDays = append([]int64{}, *b.ReclaimNoticeDays...)
	}
	return s
}

func lifecycleSettingsDTO(s domain.LifecycleSettings) gen.LifecycleSettings {
	b := gen.LifecycleSettings{
		IdleTimeoutMinutes: s.IdleTimeoutMinutes, MemberAdjustable: s.MemberAdjustable, KeepAwakeMaxHours: s.KeepAwakeMaxHours,
		PendingApprovalHoldMinutes: s.PendingApprovalHoldMinutes, HibernateGraceSeconds: s.HibernateGraceSeconds,
		MemberPinAllowed: s.MemberPinAllowed, DeletionGraceHours: s.DeletionGraceHours, ReclaimAfterDays: s.ReclaimAfterDays,
		SnapshotOnReclaim: s.SnapshotOnReclaim, ArchiveRetentionDays: s.ArchiveRetentionDays,
		SnapshotIntervalHours: s.SnapshotIntervalHours, SnapshotRetain: s.SnapshotRetain,
	}
	if s.ReclaimNoticeDays != nil {
		d := append([]int64{}, s.ReclaimNoticeDays...)
		b.ReclaimNoticeDays = &d
	}
	return b
}

func lifecycleValuesDTO(l domain.Lifecycle) gen.LifecycleValues {
	return gen.LifecycleValues{
		IdleTimeoutMinutes: l.IdleTimeoutMinutes, MemberAdjustable: l.MemberAdjustable, KeepAwakeMaxHours: l.KeepAwakeMaxHours,
		PendingApprovalHoldMinutes: l.PendingApprovalHoldMinutes, HibernateGraceSeconds: l.HibernateGraceSeconds,
		MemberPinAllowed: l.MemberPinAllowed, DeletionGraceHours: l.DeletionGraceHours, ReclaimAfterDays: l.ReclaimAfterDays,
		ReclaimNoticeDays: append([]int64{}, l.ReclaimNoticeDays...), SnapshotOnReclaim: l.SnapshotOnReclaim,
		ArchiveRetentionDays: l.ArchiveRetentionDays, SnapshotIntervalHours: l.SnapshotIntervalHours, SnapshotRetain: l.SnapshotRetain,
	}
}

func lifecyclePolicyDTO(v *service.LifecyclePolicyView) gen.LifecyclePolicy {
	p := v.Policy
	out := gen.LifecyclePolicy{
		Level: gen.LifecyclePolicyLevel(p.Level), ScopeId: p.ScopeID, Settings: lifecycleSettingsDTO(v.Settings), Bounded: p.Bounded,
	}
	if p.ID != "" {
		id, by, at := p.ID, p.UpdatedBy, p.UpdatedAt.Time.UTC()
		out.Id, out.UpdatedBy, out.UpdatedAt = &id, &by, &at
	}
	return out
}
