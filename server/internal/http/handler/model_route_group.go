package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// ModelRouteGroupService 是模型网关路由组接口依赖的用例（M6 L 阶段 1）。
type ModelRouteGroupService interface {
	List(ctx context.Context, pageSize int, pageToken string) (*service.Page[*service.RouteGroup], error)
	Get(ctx context.Context, id string) (*service.RouteGroup, error)
	Create(ctx context.Context, in service.RouteGroupInput) (*service.RouteGroup, error)
	Update(ctx context.Context, id string, in service.RouteGroupInput) (*service.RouteGroup, error)
	Delete(ctx context.Context, id string) error
	Publish(ctx context.Context, id string, expectedVersion int64) (*service.RouteGroup, *service.RouteRevision, error)
	ListRevisions(ctx context.Context, id string, pageSize int, pageToken string) (*service.Page[*service.RouteRevision], error)
	GetRevision(ctx context.Context, id, revisionID string) (*service.RouteRevision, error)
}

func routeMembersIn(in *[]gen.ModelRouteMemberInput) *[]domain.RouteMember {
	if in == nil {
		return nil
	}
	out := make([]domain.RouteMember, 0, len(*in))
	for _, m := range *in {
		out = append(out, domain.RouteMember{
			ID: deref(m.Id), ProviderID: m.ProviderId, BackendModel: m.BackendModel, BackendRouteRef: deref(m.BackendRouteRef),
			Protocol: string(m.Protocol), Weight: deref(m.Weight), Enabled: m.Enabled,
			ReasoningEffort: deref(strPtr(m.ReasoningEffort)),
		})
	}
	return &out
}

// ListModelRouteGroups 返回路由组。
func (a *API) ListModelRouteGroups(ctx context.Context, req gen.ListModelRouteGroupsRequestObject) (gen.ListModelRouteGroupsResponseObject, error) {
	page, err := a.ModelRouteGroups.List(ctx, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	out := gen.ListModelRouteGroups200JSONResponse{Items: make([]gen.ModelRouteGroup, 0, len(page.Items)), NextPageToken: pageToken(&page.NextPageToken)}
	for _, g := range page.Items {
		out.Items = append(out.Items, routeGroupDTO(g))
	}
	return out, nil
}

// CreateModelRouteGroup 新建路由组草稿。
func (a *API) CreateModelRouteGroup(ctx context.Context, req gen.CreateModelRouteGroupRequestObject) (gen.CreateModelRouteGroupResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	g, err := a.ModelRouteGroups.Create(ctx, service.RouteGroupInput{
		Name: &b.Name, ModelSlug: &b.ModelSlug, Description: b.Description, Strategy: strPtr(b.Strategy),
		AffinityMode: strPtr(b.AffinityMode), SinkMode: strPtr(b.SinkMode),
		FirstTokenTimeoutSec: b.FirstTokenTimeoutSec, PatienceSec: b.PatienceSec,
		ManualMemberRef: b.ManualMemberRef, Publish: deref(b.Publish),
		Members: routeMembersIn(b.Members), AllowedProjectIDs: b.AllowedProjectIds,
		ContentRoutingSet: b.ContentRouting != nil, ContentRouting: contentRoutingIn(b.ContentRouting),
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateModelRouteGroup201JSONResponse(routeGroupDTO(g)), nil
}

// GetModelRouteGroup 返回路由组。
func (a *API) GetModelRouteGroup(ctx context.Context, req gen.GetModelRouteGroupRequestObject) (gen.GetModelRouteGroupResponseObject, error) {
	g, err := a.ModelRouteGroups.Get(ctx, req.RouteGroup)
	if err != nil {
		return nil, err
	}
	return gen.GetModelRouteGroup200JSONResponse(routeGroupDTO(g)), nil
}

// UpdateModelRouteGroup 修改路由组草稿或状态。
func (a *API) UpdateModelRouteGroup(ctx context.Context, req gen.UpdateModelRouteGroupRequestObject) (gen.UpdateModelRouteGroupResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	g, err := a.ModelRouteGroups.Update(ctx, req.RouteGroup, service.RouteGroupInput{
		Name: b.Name, ModelSlug: b.ModelSlug, Description: b.Description, Strategy: strPtr(b.Strategy), Status: strPtr(b.Status),
		AffinityMode: strPtr(b.AffinityMode), SinkMode: strPtr(b.SinkMode),
		FirstTokenTimeoutSec: b.FirstTokenTimeoutSec, PatienceSec: b.PatienceSec,
		ManualMemberRef: b.ManualMemberRef, Publish: deref(b.Publish),
		Members: routeMembersIn(b.Members), AllowedProjectIDs: b.AllowedProjectIds, ExpectedVersion: b.ExpectedVersion,
		ContentRoutingSet: b.ContentRouting != nil, ContentRouting: contentRoutingIn(b.ContentRouting),
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateModelRouteGroup200JSONResponse(routeGroupDTO(g)), nil
}

// DeleteModelRouteGroup 删除路由组。
func (a *API) DeleteModelRouteGroup(ctx context.Context, req gen.DeleteModelRouteGroupRequestObject) (gen.DeleteModelRouteGroupResponseObject, error) {
	if err := a.ModelRouteGroups.Delete(ctx, req.RouteGroup); err != nil {
		return nil, err
	}
	return gen.DeleteModelRouteGroup204Response{}, nil
}

// PublishModelRouteGroup 发布路由组草稿。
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

// ListModelRouteGroupRevisions 返回路由组的发布版本。
func (a *API) ListModelRouteGroupRevisions(ctx context.Context, req gen.ListModelRouteGroupRevisionsRequestObject) (gen.ListModelRouteGroupRevisionsResponseObject, error) {
	page, err := a.ModelRouteGroups.ListRevisions(ctx, req.RouteGroup, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	out := gen.ListModelRouteGroupRevisions200JSONResponse{Items: make([]gen.ModelRouteRevision, 0, len(page.Items)), NextPageToken: pageToken(&page.NextPageToken)}
	for _, r := range page.Items {
		out.Items = append(out.Items, routeRevisionDTO(r))
	}
	return out, nil
}

// GetModelRouteGroupRevision 返回路由组的一个发布版本。
func (a *API) GetModelRouteGroupRevision(ctx context.Context, req gen.GetModelRouteGroupRevisionRequestObject) (gen.GetModelRouteGroupRevisionResponseObject, error) {
	r, err := a.ModelRouteGroups.GetRevision(ctx, req.RouteGroup, req.Revision)
	if err != nil {
		return nil, err
	}
	return gen.GetModelRouteGroupRevision200JSONResponse(routeRevisionDTO(r)), nil
}

func routeMembersDTO(in []domain.RouteMember) []gen.ModelRouteMember {
	out := make([]gen.ModelRouteMember, 0, len(in))
	for _, m := range in {
		enabled := m.IsEnabled()
		gm := gen.ModelRouteMember{
			Id: optStr(m.ID), ProviderId: m.ProviderID, BackendModel: m.BackendModel, BackendRouteRef: m.BackendRouteRef,
			Protocol: gen.ModelRouteMemberProtocol(m.Protocol), Priority: m.Priority, Weight: m.Weight,
			Enabled: &enabled,
		}
		if m.PluginKey != "" {
			k := m.PluginKey
			gm.PluginKey = &k
		}
		if m.ReasoningEffort != "" {
			e := gen.ModelRouteMemberReasoningEffort(m.ReasoningEffort)
			gm.ReasoningEffort = &e
		}
		out = append(out, gm)
	}
	return out
}

func routeGroupDTO(g *service.RouteGroup) gen.ModelRouteGroup {
	aff := gen.ModelRouteAffinityMode(g.AffinityMode)
	sink := gen.ModelRouteSinkMode(g.SinkMode)
	ft := g.FirstTokenTimeoutSec
	pat := g.PatienceSec
	unpub := g.HasUnpublishedChanges
	out := gen.ModelRouteGroup{
		Id: g.ID, Name: g.Name, ModelSlug: g.ModelSlug, Description: g.Description, Strategy: gen.ModelRouteStrategy(g.Strategy),
		AffinityMode: &aff, SinkMode: &sink, FirstTokenTimeoutSec: &ft, PatienceSec: &pat,
		ManualMemberRef: optStr(g.ManualMemberRef), PublishedDraftVersion: g.PublishedDraftVersion, HasUnpublishedChanges: &unpub,
		Status: gen.ModelRouteGroupStatus(g.Status), DraftVersion: g.DraftVersion, Members: routeMembersDTO(g.Members),
		AllowedProjectIds: nonNil(g.AllowedProjectIDs), ContentRouting: contentRoutingDTO(g.ContentRouting),
		CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt,
	}
	if g.PublishedRevisionID != "" {
		out.PublishedRevisionId, out.PublishedAt = optStr(g.PublishedRevisionID), g.PublishedAt
	}
	return out
}

func routeRevisionDTO(r *service.RouteRevision) gen.ModelRouteRevision {
	aff := gen.ModelRouteAffinityMode(r.AffinityMode)
	sink := gen.ModelRouteSinkMode(r.SinkMode)
	ft := r.FirstTokenTimeoutSec
	pat := r.PatienceSec
	return gen.ModelRouteRevision{
		Id: r.ID, RouteGroupId: r.RouteGroupID, RevisionNo: r.RevisionNo, Strategy: gen.ModelRouteStrategy(r.Strategy),
		AffinityMode: &aff, SinkMode: &sink, FirstTokenTimeoutSec: &ft, PatienceSec: &pat,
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
		for _, r := range *in.Rules {
			var kws []string
			if r.Keywords != nil {
				kws = append([]string(nil), *r.Keywords...)
			}
			effort := ""
			if r.ReasoningEffort != nil {
				effort = string(*r.ReasoningEffort)
			}
			out.Rules = append(out.Rules, domain.ContentRoutingRule{
				Name: r.Name, HasTools: r.HasTools, HasImages: r.HasImages,
				MinMessageChars: r.MinMessageChars, MaxMessageChars: r.MaxMessageChars,
				Keywords: kws, TargetMemberIndex: r.TargetMemberIndex, TargetMemberRef: deref(r.TargetMemberRef), ReasoningEffort: effort,
			})
		}
	}
	if d := in.DecisionModel; d != nil {
		var hints []string
		if d.Hints != nil {
			hints = append([]string(nil), *d.Hints...)
		}
		out.DecisionModel = &domain.DecisionModelConfig{
			ProviderID: d.ProviderId, BackendModel: d.BackendModel, Protocol: string(d.Protocol),
			TimeoutMS: deref(d.TimeoutMs), Hints: hints,
		}
	}
	return out
}

func contentRoutingDTO(in *domain.ContentRoutingPolicy) *gen.ModelRouteContentRouting {
	if !in.Active() {
		return nil
	}
	out := &gen.ModelRouteContentRouting{}
	if len(in.Rules) > 0 {
		rules := make([]gen.ModelRouteContentRule, 0, len(in.Rules))
		for _, r := range in.Rules {
			gr := gen.ModelRouteContentRule{
				Name: r.Name, HasTools: r.HasTools, HasImages: r.HasImages,
				MinMessageChars: r.MinMessageChars, MaxMessageChars: r.MaxMessageChars,
				TargetMemberIndex: r.TargetMemberIndex, TargetMemberRef: optStr(r.TargetMemberRef),
			}
			if len(r.Keywords) > 0 {
				kws := append([]string(nil), r.Keywords...)
				gr.Keywords = &kws
			}
			if r.ReasoningEffort != "" {
				e := gen.ModelRouteContentRuleReasoningEffort(r.ReasoningEffort)
				gr.ReasoningEffort = &e
			}
			rules = append(rules, gr)
		}
		out.Rules = &rules
	}
	if d := in.DecisionModel; d != nil {
		gd := &gen.ModelRouteDecisionModel{
			ProviderId: d.ProviderID, BackendModel: d.BackendModel,
			Protocol: gen.ModelRouteDecisionModelProtocol(d.Protocol),
		}
		if d.TimeoutMS > 0 {
			ms := d.TimeoutMS
			gd.TimeoutMs = &ms
		}
		if len(d.Hints) > 0 {
			hints := append([]string(nil), d.Hints...)
			gd.Hints = &hints
		}
		out.DecisionModel = gd
	}
	return out
}
