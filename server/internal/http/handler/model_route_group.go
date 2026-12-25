package handler

import (
	"context"
	"slices"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func routeMembersIn(in *[]gen.ModelRouteMemberInput) *[]domain.RouteMember {
	if in == nil {
		return nil
	}
	return ptr(mapSlice(*in, func(m gen.ModelRouteMemberInput) domain.RouteMember {
		return domain.RouteMember{
			ID: deref(m.Id), ProviderID: m.ProviderId, BackendModel: m.BackendModel, BackendRouteRef: deref(m.BackendRouteRef),
			Protocol: string(m.Protocol), Weight: deref(m.Weight), Enabled: m.Enabled, ReasoningEffort: enumStr(m.ReasoningEffort),
		}
	}))
}

func (a *API) ListModelRouteGroups(ctx context.Context, req gen.ListModelRouteGroupsRequestObject) (gen.ListModelRouteGroupsResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.ModelRouteGroups.List(ctx, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListModelRouteGroups200JSONResponse{Items: mapSlice(page.Items, routeGroupDTO), NextPageToken: optStr(page.NextPageToken)}, nil
}

func (a *API) CreateModelRouteGroup(ctx context.Context, req gen.CreateModelRouteGroupRequestObject) (gen.CreateModelRouteGroupResponseObject, error) {
	g, err := requireBody(req.Body, func(b *gen.CreateModelRouteGroupRequest) (*service.RouteGroup, error) {
		return a.ModelRouteGroups.Create(ctx, service.RouteGroupInput{
			Name: &b.Name, ModelSlug: &b.ModelSlug, Description: b.Description, Strategy: strPtr(b.Strategy),
			AffinityMode: strPtr(b.AffinityMode), SinkMode: strPtr(b.SinkMode),
			FirstTokenTimeoutSec: b.FirstTokenTimeoutSec, PatienceSec: b.PatienceSec,
			ManualMemberRef: b.ManualMemberRef, Publish: deref(b.Publish),
			PIIMaskingOverride: strPtr(b.PiiMaskingOverride),
			Members:            routeMembersIn(b.Members), AllowedProjectIDs: b.AllowedProjectIds,
			ContentRoutingSet: b.ContentRouting != nil, ContentRouting: contentRoutingIn(b.ContentRouting),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateModelRouteGroup201JSONResponse(routeGroupDTO(g)), nil
}

func (a *API) GetModelRouteGroup(ctx context.Context, req gen.GetModelRouteGroupRequestObject) (gen.GetModelRouteGroupResponseObject, error) {
	g, err := a.ModelRouteGroups.Get(ctx, req.RouteGroup)
	if err != nil {
		return nil, err
	}
	return gen.GetModelRouteGroup200JSONResponse(routeGroupDTO(g)), nil
}

func (a *API) UpdateModelRouteGroup(ctx context.Context, req gen.UpdateModelRouteGroupRequestObject) (gen.UpdateModelRouteGroupResponseObject, error) {
	g, err := requireBody(req.Body, func(b *gen.UpdateModelRouteGroupRequest) (*service.RouteGroup, error) {
		return a.ModelRouteGroups.Update(ctx, req.RouteGroup, service.RouteGroupInput{
			Name: b.Name, ModelSlug: b.ModelSlug, Description: b.Description, Strategy: strPtr(b.Strategy), Status: strPtr(b.Status),
			ManagedMode:        strPtr(b.ManagedMode),
			PIIMaskingOverride: strPtr(b.PiiMaskingOverride),
			AffinityMode:       strPtr(b.AffinityMode), SinkMode: strPtr(b.SinkMode),
			FirstTokenTimeoutSec: b.FirstTokenTimeoutSec, PatienceSec: b.PatienceSec,
			ManualMemberRef: b.ManualMemberRef, Publish: deref(b.Publish),
			Members: routeMembersIn(b.Members), AllowedProjectIDs: b.AllowedProjectIds, ExpectedVersion: b.ExpectedVersion,
			ContentRoutingSet: b.ContentRouting != nil, ContentRouting: contentRoutingIn(b.ContentRouting),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateModelRouteGroup200JSONResponse(routeGroupDTO(g)), nil
}

func (a *API) DeleteModelRouteGroup(ctx context.Context, req gen.DeleteModelRouteGroupRequestObject) (gen.DeleteModelRouteGroupResponseObject, error) {
	if err := a.ModelRouteGroups.Delete(ctx, req.RouteGroup); err != nil {
		return nil, err
	}
	return gen.DeleteModelRouteGroup204Response{}, nil
}

func (a *API) PreviewDeleteModelRouteGroup(ctx context.Context, req gen.PreviewDeleteModelRouteGroupRequestObject) (gen.PreviewDeleteModelRouteGroupResponseObject, error) {
	out, err := a.ModelRouteGroups.PreviewDelete(ctx, req.RouteGroup)
	if err != nil {
		return nil, err
	}
	return gen.PreviewDeleteModelRouteGroup200JSONResponse{
		RouteGroupId: out.RouteGroupID,
		Status:       out.Status,
		Published:    out.Published,
		AffectedPolicies: mapSlice(out.AffectedPolicies, func(p service.DeletePreviewPolicyImpact) gen.DeletePreviewPolicyImpact {
			return gen.DeletePreviewPolicyImpact{
				Id:          p.ID,
				Name:        p.Name,
				Enabled:     p.Enabled,
				WillDisable: p.WillDisable,
			}
		}),
		AffectedVirtualKeysCount:   out.AffectedVirtualKeysCount,
		FailClosedVirtualKeysCount: out.FailClosedVirtualKeysCount,
	}, nil
}

func (a *API) PublishModelRouteGroup(ctx context.Context, req gen.PublishModelRouteGroupRequestObject) (gen.PublishModelRouteGroupResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	g, r, err := a.ModelRouteGroups.Publish(ctx, req.RouteGroup, req.Body.ExpectedVersion)
	if err != nil {
		return nil, err
	}
	return gen.PublishModelRouteGroup200JSONResponse{RouteGroup: routeGroupDTO(g), Revision: routeRevisionDTO(r)}, nil
}

func (a *API) ListModelRouteGroupRevisions(ctx context.Context, req gen.ListModelRouteGroupRevisionsRequestObject) (gen.ListModelRouteGroupRevisionsResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.ModelRouteGroups.ListRevisions(ctx, req.RouteGroup, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListModelRouteGroupRevisions200JSONResponse{Items: mapSlice(page.Items, routeRevisionDTO), NextPageToken: optStr(page.NextPageToken)}, nil
}

func (a *API) GetModelRouteGroupRevision(ctx context.Context, req gen.GetModelRouteGroupRevisionRequestObject) (gen.GetModelRouteGroupRevisionResponseObject, error) {
	r, err := a.ModelRouteGroups.GetRevision(ctx, req.RouteGroup, req.Revision)
	if err != nil {
		return nil, err
	}
	return gen.GetModelRouteGroupRevision200JSONResponse(routeRevisionDTO(r)), nil
}

func (a *API) ReconcileModelRouteAutoGroups(ctx context.Context, _ gen.ReconcileModelRouteAutoGroupsRequestObject) (gen.ReconcileModelRouteAutoGroupsResponseObject, error) {
	res, err := a.ModelRouteGroups.ReconcileAutoGroups(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ReconcileModelRouteAutoGroups200JSONResponse{
		Created: res.Created, Updated: res.Updated, Disabled: res.Disabled,
		SkippedManual: res.SkippedManual, TotalAutoGroups: res.TotalAutoGroups,
	}, nil
}

func (a *API) ListModelRouteGroupsHealth(ctx context.Context, _ gen.ListModelRouteGroupsHealthRequestObject) (gen.ListModelRouteGroupsHealthResponseObject, error) {
	h, err := a.ModelRouteGroups.ListGlobalHealth(requestContext(ctx))
	if err != nil {
		return nil, err
	}
	return gen.ListModelRouteGroupsHealth200JSONResponse{
		CheckedAt:         h.CheckedAt.UTC(),
		GatewayReachable:  h.GatewayReachable,
		GatewayInstanceId: optStr(h.GatewayInstanceID),
		Items: mapSlice(h.Items, func(it service.GlobalRouteHealthItem) gen.ModelRouteGroupGlobalHealthItem {
			return gen.ModelRouteGroupGlobalHealthItem{
				RouteGroupId: it.RouteGroupID,
				Name:         it.Name,
				ModelSlug:    it.ModelSlug,
				Strategy:     gen.ModelRouteStrategy(it.Strategy),
				Status:       gen.ModelRouteGroupGlobalHealthItemStatus(it.Status),
				ManagedMode:  optEnum[gen.ModelRouteGroupGlobalHealthItemManagedMode](it.ManagedMode),
				Health:       routeGroupHealthDTO(it.Health),
			}
		}),
	}, nil
}

func (a *API) GetModelRouteGroupHealth(ctx context.Context, req gen.GetModelRouteGroupHealthRequestObject) (gen.GetModelRouteGroupHealthResponseObject, error) {
	h, err := a.ModelRouteGroups.GetHealth(requestContext(ctx), req.RouteGroup)
	if err != nil {
		return nil, err
	}
	return gen.GetModelRouteGroupHealth200JSONResponse(routeGroupHealthDTO(h)), nil
}

func (a *API) ResetModelRouteGroupCooldown(ctx context.Context, req gen.ResetModelRouteGroupCooldownRequestObject) (gen.ResetModelRouteGroupCooldownResponseObject, error) {
	var in service.ResetRouteCooldownInput
	if b := req.Body; b != nil {
		in = service.ResetRouteCooldownInput{
			ExpectedRevisionID: b.ExpectedRevisionId, ExpectedGatewayInstanceID: b.ExpectedGatewayInstanceId,
			MemberID: b.MemberId, MemberIndex: b.MemberIndex, ProviderID: b.ProviderId, AccountID: b.AccountId,
			BackendModel: b.BackendModel, Protocol: strPtr(b.Protocol), ResetDrain: deref(b.ResetDrain), DrainOnly: deref(b.DrainOnly),
		}
	}
	res, err := a.ModelRouteGroups.ResetCooldown(requestContext(ctx), req.RouteGroup, in)
	if err != nil {
		return nil, err
	}
	return gen.ResetModelRouteGroupCooldown200JSONResponse{
		RouteGroupId: res.RouteGroupID, RevisionId: res.RevisionID, ClearedCooldowns: res.ClearedCooldowns,
		ClearedSunk: res.ClearedSunk, ClearedSlowStarts: res.ClearedSlowStarts, DrainReset: res.DrainReset, ResetAt: res.ResetAt.UTC(),
	}, nil
}

func routeGroupHealthDTO(h *service.RouteGroupHealthView) gen.ModelRouteGroupHealth {
	return gen.ModelRouteGroupHealth{
		RouteGroupId: h.RouteGroupID, Published: h.Published, RouteGroupStatus: gen.ModelRouteGroupHealthRouteGroupStatus(h.RouteGroupStatus),
		RevisionId: optStr(h.RevisionID), RevisionNo: h.RevisionNo, Strategy: gen.ModelRouteStrategy(h.Strategy),
		GatewayReachable: h.GatewayReachable, GatewayInstanceId: optStr(h.GatewayInstanceID), CheckedAt: h.CheckedAt.UTC(),
		Members: mapSlice(h.Members, func(m service.RouteMemberHealthView) gen.ModelRouteMemberHealth {
			return gen.ModelRouteMemberHealth{
				MemberIndex: m.MemberIndex, MemberId: optStr(m.MemberID), ProviderId: m.ProviderID, ProviderName: m.ProviderName,
				ProviderKind: gen.ModelRouteMemberHealthProviderKind(m.ProviderKind), ProviderStatus: gen.ModelRouteMemberHealthProviderStatus(m.ProviderStatus),
				BackendModel: m.BackendModel, Protocol: gen.ModelRouteMemberHealthProtocol(m.Protocol), Priority: m.Priority, Weight: m.Weight,
				Enabled: m.Enabled, Status: gen.ModelRouteMemberHealthStatus(m.Status), TtftMs: m.TTFTMS, Tps: m.TPS,
				ActiveCooldownUntil: m.ActiveCooldownUntil,
				DisabledReason:      optEnum[gen.ModelRouteMemberHealthDisabledReason](m.DisabledReason), DrainActive: optBool(m.DrainActive),
				Accounts: mapSlice(m.Accounts, func(ac service.RouteAccountHealthView) gen.ModelRouteAccountHealth {
					ga := gen.ModelRouteAccountHealth{
						AccountId: ac.AccountID, AccountLabel: ac.AccountLabel,
						AccountStatus: gen.ModelRouteAccountHealthAccountStatus(ac.AccountStatus), Status: gen.ModelRouteAccountHealthStatus(ac.Status),
						Inflight: ac.Inflight, Queued: ac.Queued, MaxConcurrency: ac.MaxConcurrency, RecentRpm: ac.RecentRPM, MaxRpm: ac.MaxRPM,
						DecayedTokens: ac.DecayedTokens, Sunk: ac.Sunk, SlowStarts: ac.SlowStarts, TtftMs: ac.TTFTMS, Tps: ac.TPS,
						DrainActive: optBool(ac.DrainActive),
					}
					if ac.Cooldown != nil {
						ga.Cooldown = &gen.ModelRouteCooldown{
							Scope: gen.ModelRouteCooldownScope(ac.Cooldown.Scope), Reason: gen.ModelRouteCooldownReason(ac.Cooldown.Reason),
							By: gen.ModelRouteCooldownBy(ac.Cooldown.By), Until: ac.Cooldown.Until.UTC(),
							RemainingSeconds: ac.Cooldown.RemainingSeconds, Failures: ac.Cooldown.Failures,
							Protocol: optEnum[gen.ModelRouteCooldownProtocol](ac.Cooldown.Protocol),
						}
					}
					return ga
				}),
			}
		}),
	}
}

func routeMembersDTO(in []domain.RouteMember) []gen.ModelRouteMember {
	return mapSlice(in, func(m domain.RouteMember) gen.ModelRouteMember {
		return gen.ModelRouteMember{
			Id: optStr(m.ID), ProviderId: m.ProviderID, BackendModel: m.BackendModel, BackendRouteRef: m.BackendRouteRef,
			Protocol: gen.ModelRouteMemberProtocol(m.Protocol), Priority: m.Priority, Weight: m.Weight,
			Enabled: ptr(m.IsEnabled()), PluginKey: optStr(m.PluginKey),
			ReasoningEffort: optEnum[gen.ModelRouteMemberReasoningEffort](m.ReasoningEffort),
		}
	})
}

func routeGroupDTO(g *service.RouteGroup) gen.ModelRouteGroup {
	out := gen.ModelRouteGroup{
		Id: g.ID, Name: g.Name, ModelSlug: g.ModelSlug, Description: g.Description, Strategy: gen.ModelRouteStrategy(g.Strategy),
		AffinityMode: ptr(gen.ModelRouteAffinityMode(g.AffinityMode)), SinkMode: ptr(gen.ModelRouteSinkMode(g.SinkMode)),
		FirstTokenTimeoutSec: ptr(g.FirstTokenTimeoutSec), PatienceSec: ptr(g.PatienceSec),
		ManualMemberRef: optStr(g.ManualMemberRef), PublishedDraftVersion: g.PublishedDraftVersion, HasUnpublishedChanges: ptr(g.HasUnpublishedChanges),
		Status: gen.ModelRouteGroupStatus(g.Status), ManagedMode: optEnum[gen.ModelRouteGroupManagedMode](g.ManagedMode),
		AutoModelKey: optStr(g.AutoModelKey), PiiMaskingOverride: optEnum[gen.ModelRouteGroupPiiMaskingOverride](g.PIIMaskingOverride),
		DraftVersion: g.DraftVersion, Members: routeMembersDTO(g.Members),
		AllowedProjectIds: nonNil(g.AllowedProjectIDs), ContentRouting: contentRoutingDTO(g.ContentRouting),
		CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt,
	}
	if g.PublishedRevisionID != "" {
		out.PublishedRevisionId, out.PublishedAt = optStr(g.PublishedRevisionID), g.PublishedAt
	}
	return out
}

func routeRevisionDTO(r *service.RouteRevision) gen.ModelRouteRevision {
	return gen.ModelRouteRevision{
		Id: r.ID, RouteGroupId: r.RouteGroupID, RevisionNo: r.RevisionNo, Strategy: gen.ModelRouteStrategy(r.Strategy),
		AffinityMode: ptr(gen.ModelRouteAffinityMode(r.AffinityMode)), SinkMode: ptr(gen.ModelRouteSinkMode(r.SinkMode)),
		FirstTokenTimeoutSec: ptr(r.FirstTokenTimeoutSec), PatienceSec: ptr(r.PatienceSec),
		ManualMemberRef: optStr(r.ManualMemberRef),
		Members:         routeMembersDTO(r.Members), ContentRouting: contentRoutingDTO(r.ContentRouting),
		PublishedBy: r.PublishedBy, PublishedAt: r.PublishedAt, ActiveContinuations: r.ActiveContinuations,
	}
}

func contentRoutingIn(in *gen.ModelRouteContentRouting) *domain.ContentRoutingPolicy {
	if in == nil {
		return nil
	}
	out := &domain.ContentRoutingPolicy{}
	if in.Rules != nil {
		out.Rules = mapSlice(*in.Rules, func(r gen.ModelRouteContentRule) domain.ContentRoutingRule {
			return domain.ContentRoutingRule{
				ID: deref(r.Id), Name: r.Name, HasTools: r.HasTools, HasImages: r.HasImages,
				MinMessageChars: r.MinMessageChars, MaxMessageChars: r.MaxMessageChars,
				Keywords: slices.Clone(deref(r.Keywords)), TargetMemberIndex: r.TargetMemberIndex,
				TargetMemberRef: deref(r.TargetMemberRef), ReasoningEffort: enumStr(r.ReasoningEffort),
			}
		})
	}
	if d := in.DecisionModel; d != nil {
		out.DecisionModel = &domain.DecisionModelConfig{
			ProviderID: d.ProviderId, BackendModel: d.BackendModel, Protocol: string(d.Protocol),
			TimeoutMS: deref(d.TimeoutMs), Hints: slices.Clone(deref(d.Hints)),
		}
	}
	return out
}

func contentRoutingDTO(in *domain.ContentRoutingPolicy) *gen.ModelRouteContentRouting {
	if !in.Active() {
		return nil
	}
	out := &gen.ModelRouteContentRouting{
		Rules: optSlice(mapSlice(in.Rules, func(r domain.ContentRoutingRule) gen.ModelRouteContentRule {
			return gen.ModelRouteContentRule{
				Id: optStr(r.ID), Name: r.Name, HasTools: r.HasTools, HasImages: r.HasImages,
				MinMessageChars: r.MinMessageChars, MaxMessageChars: r.MaxMessageChars,
				TargetMemberIndex: r.TargetMemberIndex, TargetMemberRef: optStr(r.TargetMemberRef),
				Keywords: optSliceClone(r.Keywords), ReasoningEffort: optEnum[gen.ModelRouteContentRuleReasoningEffort](r.ReasoningEffort),
			}
		})),
	}
	if d := in.DecisionModel; d != nil {
		out.DecisionModel = &gen.ModelRouteDecisionModel{
			ProviderId: d.ProviderID, BackendModel: d.BackendModel, Protocol: gen.ModelRouteDecisionModelProtocol(d.Protocol),
			TimeoutMs: optPos(d.TimeoutMS), Hints: optSliceClone(d.Hints),
		}
	}
	return out
}
