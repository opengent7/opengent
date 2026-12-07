package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) ListLifecyclePolicies(ctx context.Context, req gen.ListLifecyclePoliciesRequestObject) (gen.ListLifecyclePoliciesResponseObject, error) {
	views, err := a.LifecyclePolicies.List(ctx, enumStr(req.Params.Level))
	if err != nil {
		return nil, err
	}
	return gen.ListLifecyclePolicies200JSONResponse{
		Items: mapSlice(views, func(v service.LifecyclePolicyView) gen.LifecyclePolicy { return lifecyclePolicyDTO(&v) }),
	}, nil
}

func (a *API) GetLifecyclePolicy(ctx context.Context, req gen.GetLifecyclePolicyRequestObject) (gen.GetLifecyclePolicyResponseObject, error) {
	v, err := a.LifecyclePolicies.Get(ctx, domain.PolicyLevel(req.Level), req.ScopeId)
	if err != nil {
		return nil, err
	}
	return gen.GetLifecyclePolicy200JSONResponse(lifecyclePolicyDTO(v)), nil
}

func (a *API) SetLifecyclePolicy(ctx context.Context, req gen.SetLifecyclePolicyRequestObject) (gen.SetLifecyclePolicyResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.LifecycleSettings) (*service.LifecyclePolicyView, error) {
		return a.LifecyclePolicies.Set(ctx, domain.PolicyLevel(req.Level), req.ScopeId, lifecycleSettingsFrom(*b))
	})
	if err != nil {
		return nil, err
	}
	return gen.SetLifecyclePolicy200JSONResponse(lifecyclePolicyDTO(v)), nil
}

func (a *API) DeleteLifecyclePolicy(ctx context.Context, req gen.DeleteLifecyclePolicyRequestObject) (gen.DeleteLifecyclePolicyResponseObject, error) {
	if err := a.LifecyclePolicies.Delete(ctx, domain.PolicyLevel(req.Level), req.ScopeId); err != nil {
		return nil, err
	}
	return gen.DeleteLifecyclePolicy204Response{}, nil
}

func (a *API) GetEffectiveLifecyclePolicy(ctx context.Context, req gen.GetEffectiveLifecyclePolicyRequestObject) (gen.GetEffectiveLifecyclePolicyResponseObject, error) {
	p := req.Params
	e, err := a.LifecyclePolicies.Effective(ctx, deref(p.InstanceId), deref(p.ProjectId), deref(p.TargetId), deref(p.InstanceClass))
	if err != nil {
		return nil, err
	}
	resp := gen.GetEffectiveLifecyclePolicy200JSONResponse{
		Values: lifecycleValuesDTO(e.Values), Sources: map[string]gen.EffectiveLifecyclePolicySources{}, HibernateAt: optUTC(e.HibernateAt),
	}
	for k, v := range e.Values.Sources {
		resp.Sources[k] = gen.EffectiveLifecyclePolicySources(v)
	}
	resp.MemberIdleTimeout.Adjustable, resp.MemberIdleTimeout.MinMinutes, resp.MemberIdleTimeout.MaxMinutes = e.MemberAdjustable, domain.MinIdleTimeoutMinutes, e.MemberMaxMinutes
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
		b.ReclaimNoticeDays = ptr(append([]int64{}, s.ReclaimNoticeDays...))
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
	out := gen.LifecyclePolicy{
		Level: gen.LifecyclePolicyLevel(v.Level), ScopeId: v.ScopeID, Settings: lifecycleSettingsDTO(v.Settings), Bounded: v.Bounded,
	}
	if v.ID != "" {
		out.Id, out.UpdatedBy, out.UpdatedAt = ptr(v.ID), ptr(v.UpdatedBy), ptr(v.UpdatedAt)
	}
	return out
}
