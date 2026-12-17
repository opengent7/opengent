package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) ListEgressRules(ctx context.Context, req gen.ListEgressRulesRequestObject) (gen.ListEgressRulesResponseObject, error) {
	rows, err := a.Egress.ListRules(ctx, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	return gen.ListEgressRules200JSONResponse{Items: mapSlice(rows, egressRuleDTO)}, nil
}

func (a *API) CreateEgressRule(ctx context.Context, req gen.CreateEgressRuleRequestObject) (gen.CreateEgressRuleResponseObject, error) {
	r, err := requireBody(req.Body, func(b *gen.CreateEgressRuleJSONRequestBody) (service.EgressRuleView, error) {
		rule := domain.EgressRule{Domain: deref(b.Domain), CIDR: deref(b.Cidr), Ports: deref(b.Ports), Action: string(b.Action), ExpiresAt: b.ExpiresAt}
		return a.Egress.CreateRule(ctx, service.EgressRuleInput{ProjectID: deref(b.ProjectId), Rule: rule, Description: deref(b.Description)})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateEgressRule201JSONResponse(egressRuleDTO(r)), nil
}

func (a *API) DeleteEgressRule(ctx context.Context, req gen.DeleteEgressRuleRequestObject) (gen.DeleteEgressRuleResponseObject, error) {
	if err := a.Egress.DeleteRule(ctx, req.Rule); err != nil {
		return nil, err
	}
	return gen.DeleteEgressRule204Response{}, nil
}

func (a *API) ListEgressPresets(ctx context.Context, _ gen.ListEgressPresetsRequestObject) (gen.ListEgressPresetsResponseObject, error) {
	views, err := a.Egress.ListPresets(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ListEgressPresets200JSONResponse(egressPresetsDTO(views)), nil
}

func (a *API) SetEgressPreset(ctx context.Context, req gen.SetEgressPresetRequestObject) (gen.SetEgressPresetResponseObject, error) {
	views, err := requireBody(req.Body, func(b *gen.SetEgressPresetJSONRequestBody) ([]service.EgressPresetView, error) {
		return a.Egress.SetPreset(ctx, string(req.Preset), b.Enabled)
	})
	if err != nil {
		return nil, err
	}
	return gen.SetEgressPreset200JSONResponse(egressPresetsDTO(views)), nil
}

func egressRuleDTO(r service.EgressRuleView) gen.EgressRule {
	return gen.EgressRule{
		Id: r.ID, ProjectId: optStr(r.ProjectID), Domain: r.Domain, Cidr: r.CIDR, Ports: r.Ports,
		Action: gen.EgressRuleAction(r.Action), Description: r.Description, Source: gen.EgressRuleSource(r.Source),
		Private: r.Private, CreatedBy: r.CreatedBy, ExpiresAt: r.ExpiresAt, CreatedAt: r.CreatedAt,
	}
}

func egressPresetsDTO(views []service.EgressPresetView) gen.EgressPresetList {
	out := gen.EgressPresetList{}
	for _, v := range views {
		out.Items = append(out.Items, struct {
			Domains []string `json:"domains"`
			Enabled bool     `json:"enabled"`
			Key     string   `json:"key"`
		}{Domains: append([]string{}, v.Domains...), Enabled: v.Enabled, Key: v.Key})
	}
	return out
}

type EgressRequestService interface {
	CreateRequest(ctx context.Context, in service.EgressRequestInput) (service.EgressRuleRequestView, error)
	ListRequests(ctx context.Context, in service.EgressRequestListInput) (*service.EgressRequestPage, error)
	Approve(ctx context.Context, requestID string, d service.EgressDecision) (service.EgressRuleRequestView, error)
	Reject(ctx context.Context, requestID, reason string) (service.EgressRuleRequestView, error)
}

func (a *API) ListEgressRuleRequests(ctx context.Context, req gen.ListEgressRuleRequestsRequestObject) (gen.ListEgressRuleRequestsResponseObject, error) {
	status := ""
	if st := req.Params.Status; st != nil {
		if !st.Valid() {
			return nil, errs.New(errs.CodeInvalidArgument, "invalid status").WithDetails(map[string]any{"field": "status"})
		}
		status = string(*st)
	}
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.EgressRequests.ListRequests(ctx, service.EgressRequestListInput{
		ProjectID: deref(req.Params.ProjectId), Status: status,
		PageSize: size, PageToken: token, IncludeTotal: deref(req.Params.IncludeTotal),
	})
	if err != nil {
		return nil, err
	}
	return gen.ListEgressRuleRequests200JSONResponse{
		Items: mapSlice(page.Items, egressRequestDTO), Total: page.Total, NextPageToken: optStr(page.NextPageToken),
	}, nil
}

func (a *API) CreateEgressRuleRequest(ctx context.Context, req gen.CreateEgressRuleRequestRequestObject) (gen.CreateEgressRuleRequestResponseObject, error) {
	r, err := requireBody(req.Body, func(b *gen.CreateEgressRuleRequestJSONRequestBody) (service.EgressRuleRequestView, error) {
		rule := domain.EgressRule{Domain: deref(b.Domain), CIDR: deref(b.Cidr), Ports: deref(b.Ports), ExpiresAt: b.ExpiresAt}
		return a.EgressRequests.CreateRequest(ctx, service.EgressRequestInput{ProjectID: b.ProjectId, Rule: rule, Reason: b.Reason})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateEgressRuleRequest201JSONResponse(egressRequestDTO(r)), nil
}

func (a *API) ApproveEgressRuleRequest(ctx context.Context, req gen.ApproveEgressRuleRequestRequestObject) (gen.ApproveEgressRuleRequestResponseObject, error) {
	var d service.EgressDecision
	if b := req.Body; b != nil {
		d.ToTenant = deref(b.ToTenant)
		if b.Domain != nil || b.Cidr != nil || b.Ports != nil || b.ExpiresAt != nil {
			d.Rule = &domain.EgressRule{Domain: deref(b.Domain), CIDR: deref(b.Cidr), Ports: deref(b.Ports), ExpiresAt: b.ExpiresAt}
			d.PortsSet = b.Ports != nil
			d.ExpiresAtSet = b.ExpiresAt != nil
		}
	}
	r, err := a.EgressRequests.Approve(ctx, req.EgressRequest, d)
	if err != nil {
		return nil, err
	}
	return gen.ApproveEgressRuleRequest200JSONResponse(egressRequestDTO(r)), nil
}

func (a *API) RejectEgressRuleRequest(ctx context.Context, req gen.RejectEgressRuleRequestRequestObject) (gen.RejectEgressRuleRequestResponseObject, error) {
	r, err := requireBody(req.Body, func(b *gen.RejectEgressRuleRequestJSONRequestBody) (service.EgressRuleRequestView, error) {
		return a.EgressRequests.Reject(ctx, req.EgressRequest, b.Reason)
	})
	if err != nil {
		return nil, err
	}
	return gen.RejectEgressRuleRequest200JSONResponse(egressRequestDTO(r)), nil
}

func egressRequestDTO(r service.EgressRuleRequestView) gen.EgressRuleRequest {
	return gen.EgressRuleRequest{
		Id: r.ID, ProjectId: r.ProjectID, RequestedBy: r.RequestedBy, Domain: r.Domain, Cidr: r.CIDR,
		Ports: r.Ports, Reason: r.Reason, Status: gen.EgressRuleRequestStatus(r.Status),
		Private: r.Private, DecisionReason: r.DecisionReason, CreatedAt: r.CreatedAt,
		ExpiresAt: r.ExpiresAt, DecidedBy: optStr(r.DecidedBy), DecidedAt: r.DecidedAt, RuleId: optStr(r.RuleID),
	}
}

func (a *API) ListEgressBlocks(ctx context.Context, req gen.ListEgressBlocksRequestObject) (gen.ListEgressBlocksResponseObject, error) {
	p := req.Params
	size, token := pageParams(p.PageSize, p.PageToken)
	page, err := a.EgressBlocks.ListBlocks(ctx, service.EgressBlockFilter{
		InstanceID: deref(p.InstanceId), Host: deref(p.Host), Since: deref(p.Since), Until: deref(p.Until),
	}, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListEgressBlocks200JSONResponse{
		Items: mapSlice(page.Items, func(b service.EgressBlockView) gen.EgressBlock {
			return gen.EgressBlock{
				Id: b.ID, InstanceId: b.InstanceID, ProjectId: b.ProjectID, Host: b.Host, Addr: b.Addr, Port: int(b.Port),
				Reason: b.Reason, Count: int(b.Count), FirstSeenAt: b.FirstSeenAt, LastSeenAt: b.LastSeenAt,
			}
		}),
		NextPageToken: optStr(page.NextPageToken),
	}, nil
}
