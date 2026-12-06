package handler

import (
	"context"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

// ModelGatewayPolicyService 是租户级模型网关声明式策略规则接口依赖的用例（D-127）。
type ModelGatewayPolicyService interface {
	List(ctx context.Context, pageSize int, pageToken string) (*service.Page[*domain.ModelGatewayPolicy], error)
	Get(ctx context.Context, id string) (*domain.ModelGatewayPolicy, error)
	Create(ctx context.Context, in service.ModelGatewayPolicyInput) (*domain.ModelGatewayPolicy, error)
	Update(ctx context.Context, id string, in service.ModelGatewayPolicyInput) (*domain.ModelGatewayPolicy, error)
	Delete(ctx context.Context, id string) error
	Evaluate(ctx context.Context, in service.EvaluatePolicyInput) (service.EvaluatePolicyResult, error)
}

// ListModelGatewayPolicies 返回本租户的模型网关声明式策略规则列表。
func (a *API) ListModelGatewayPolicies(ctx context.Context, req gen.ListModelGatewayPoliciesRequestObject) (gen.ListModelGatewayPoliciesResponseObject, error) {
	page, err := a.ModelGatewayPolicies.List(ctx, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	out := gen.ListModelGatewayPolicies200JSONResponse{
		Items:         make([]gen.ModelGatewayPolicy, 0, len(page.Items)),
		NextPageToken: pageToken(&page.NextPageToken),
	}
	for _, p := range page.Items {
		out.Items = append(out.Items, modelGatewayPolicyDTO(p))
	}
	return out, nil
}

// CreateModelGatewayPolicy 创建模型网关声明式策略规则。
func (a *API) CreateModelGatewayPolicy(ctx context.Context, req gen.CreateModelGatewayPolicyRequestObject) (gen.CreateModelGatewayPolicyResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	acts, err := policyActionsIn(b.Actions)
	if err != nil {
		return nil, err
	}
	var cond *domain.ModelGatewayPolicyConditions
	if b.Conditions != nil {
		c := policyConditionsIn(*b.Conditions)
		cond = &c
	}
	p, err := a.ModelGatewayPolicies.Create(ctx, service.ModelGatewayPolicyInput{
		Name:        &b.Name,
		Description: b.Description,
		Enabled:     b.Enabled,
		Priority:    b.Priority,
		Mode:        strPtr(b.Mode),
		Conditions:  cond,
		Actions:     &acts,
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateModelGatewayPolicy201JSONResponse(modelGatewayPolicyDTO(p)), nil
}

// GetModelGatewayPolicy 返回单条模型网关声明式策略规则。
func (a *API) GetModelGatewayPolicy(ctx context.Context, req gen.GetModelGatewayPolicyRequestObject) (gen.GetModelGatewayPolicyResponseObject, error) {
	p, err := a.ModelGatewayPolicies.Get(ctx, req.Policy)
	if err != nil {
		return nil, err
	}
	return gen.GetModelGatewayPolicy200JSONResponse(modelGatewayPolicyDTO(p)), nil
}

// UpdateModelGatewayPolicy 修改模型网关声明式策略规则。
func (a *API) UpdateModelGatewayPolicy(ctx context.Context, req gen.UpdateModelGatewayPolicyRequestObject) (gen.UpdateModelGatewayPolicyResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	var cond *domain.ModelGatewayPolicyConditions
	if b.Conditions != nil {
		c := policyConditionsIn(*b.Conditions)
		cond = &c
	}
	var acts *domain.ModelGatewayPolicyActions
	if b.Actions != nil {
		aVal, err := policyActionsIn(*b.Actions)
		if err != nil {
			return nil, err
		}
		acts = &aVal
	}
	p, err := a.ModelGatewayPolicies.Update(ctx, req.Policy, service.ModelGatewayPolicyInput{
		Name:        b.Name,
		Description: b.Description,
		Enabled:     b.Enabled,
		Priority:    b.Priority,
		Mode:        strPtr(b.Mode),
		Conditions:  cond,
		Actions:     acts,
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateModelGatewayPolicy200JSONResponse(modelGatewayPolicyDTO(p)), nil
}

// DeleteModelGatewayPolicy 删除模型网关声明式策略规则。
func (a *API) DeleteModelGatewayPolicy(ctx context.Context, req gen.DeleteModelGatewayPolicyRequestObject) (gen.DeleteModelGatewayPolicyResponseObject, error) {
	if err := a.ModelGatewayPolicies.Delete(ctx, req.Policy); err != nil {
		return nil, err
	}
	return gen.DeleteModelGatewayPolicy204Response{}, nil
}

// EvaluateModelGatewayPolicies 使用合成请求元数据在纯内存中干跑本租户策略规则。
func (a *API) EvaluateModelGatewayPolicies(ctx context.Context, req gen.EvaluateModelGatewayPoliciesRequestObject) (gen.EvaluateModelGatewayPoliciesResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	if b.CallerKind != nil && strings.TrimSpace(string(*b.CallerKind)) == "" {
		return nil, errs.New(errs.CodeInvalidArgument, "caller_kind must be instance or virtual_key").
			WithDetails(map[string]any{"field": "caller_kind"})
	}
	if b.Protocol != nil && strings.TrimSpace(string(*b.Protocol)) == "" {
		return nil, errs.New(errs.CodeInvalidArgument, "protocol must be anthropic, chat or responses").
			WithDetails(map[string]any{"field": "protocol"})
	}
	res, err := a.ModelGatewayPolicies.Evaluate(ctx, service.EvaluatePolicyInput{
		CallerKind:   deref(strPtr(b.CallerKind)),
		ProjectID:    deref(b.ProjectId),
		RouteGroupID: deref(b.RouteGroupId),
		ModelSlug:    deref(b.ModelSlug),
		Protocol:     deref(strPtr(b.Protocol)),
		Stream:       deref(b.Stream),
		RequestBytes: deref(b.RequestBytes),
		EvaluatedAt:  b.EvaluatedAt,
		HasTools:     deref(b.HasTools),
		HasImages:    deref(b.HasImages),
		MessageChars: deref(b.MessageChars),
	})
	if err != nil {
		return nil, err
	}
	matched := make([]gen.ModelGatewayPolicyMatch, 0, len(res.Result.Matched))
	for _, m := range res.Result.Matched {
		matched = append(matched, gen.ModelGatewayPolicyMatch{
			PolicyId: m.PolicyID,
			Name:     m.Name,
			Priority: m.Priority,
			Mode:     gen.ModelGatewayPolicyMode(m.Mode),
			Actions:  policyActionsDTO(m.Actions),
		})
	}
	out := gen.EvaluateModelGatewayPolicies200JSONResponse{
		ContentInspectionEnabled: res.ContentInspectionEnabled,
		SkippedContentPolicies:   res.Result.SkippedContentPolicies,
		Denied:                   res.Result.Denied,
		CapMaxTokens:             res.Result.CapMaxTokens,
		RequirePiiRedaction:      res.Result.RequirePIIRedaction,
		Matched:                  matched,
	}
	if res.Result.DeniedByPolicyID != "" {
		out.DeniedByPolicyId = &res.Result.DeniedByPolicyID
	}
	if res.Result.DeniedByPolicyName != "" {
		out.DeniedByPolicyName = &res.Result.DeniedByPolicyName
	}
	if res.Result.SetReasoningEffort != "" {
		eff := gen.ModelGatewayPolicyEffort(res.Result.SetReasoningEffort)
		out.SetReasoningEffort = &eff
	}
	if len(res.Result.PreferProviderIDs) > 0 {
		ids := append([]string(nil), res.Result.PreferProviderIDs...)
		out.PreferProviderIds = &ids
	}
	return out, nil
}

func policyConditionsIn(in gen.ModelGatewayPolicyConditions) domain.ModelGatewayPolicyConditions {
	out := domain.ModelGatewayPolicyConditions{
		Stream:          in.Stream,
		RequestBytesGT:  in.RequestBytesGt,
		HasTools:        in.HasTools,
		HasImages:       in.HasImages,
		MinMessageChars: in.MinMessageChars,
		MaxMessageChars: in.MaxMessageChars,
	}
	if in.CallerKinds != nil {
		out.CallerKinds = make([]string, 0, len(*in.CallerKinds))
		for _, ck := range *in.CallerKinds {
			out.CallerKinds = append(out.CallerKinds, string(ck))
		}
	}
	if in.ProjectIds != nil {
		out.ProjectIDs = append([]string(nil), (*in.ProjectIds)...)
	}
	if in.RouteGroupIds != nil {
		out.RouteGroupIDs = append([]string(nil), (*in.RouteGroupIds)...)
	}
	if in.ModelSlugs != nil {
		out.ModelSlugs = append([]string(nil), (*in.ModelSlugs)...)
	}
	if in.Protocols != nil {
		out.Protocols = make([]string, 0, len(*in.Protocols))
		for _, pr := range *in.Protocols {
			out.Protocols = append(out.Protocols, string(pr))
		}
	}
	if in.TimeWindowUtc != nil {
		out.TimeWindowUTC = &domain.PolicyTimeWindowUTC{
			StartHour: in.TimeWindowUtc.StartHour,
			EndHour:   in.TimeWindowUtc.EndHour,
		}
	}
	return out
}

func policyActionsIn(in gen.ModelGatewayPolicyActions) (domain.ModelGatewayPolicyActions, error) {
	if in.SetReasoningEffort != nil && strings.TrimSpace(string(*in.SetReasoningEffort)) == "" {
		return domain.ModelGatewayPolicyActions{}, errs.New(errs.CodeInvalidArgument, "actions.set_reasoning_effort must be none, low, medium, high, xhigh or max").
			WithDetails(map[string]any{"field": "actions.set_reasoning_effort"})
	}
	out := domain.ModelGatewayPolicyActions{
		Deny:                deref(in.Deny),
		CapMaxTokens:        in.CapMaxTokens,
		SetReasoningEffort:  deref(strPtr(in.SetReasoningEffort)),
		RequirePIIRedaction: deref(in.RequirePiiRedaction),
	}
	if in.PreferProviderIds != nil {
		out.PreferProviderIDs = append([]string(nil), (*in.PreferProviderIds)...)
	}
	return out, nil
}

func policyConditionsDTO(c domain.ModelGatewayPolicyConditions) gen.ModelGatewayPolicyConditions {
	out := gen.ModelGatewayPolicyConditions{
		Stream:          c.Stream,
		RequestBytesGt:  c.RequestBytesGT,
		HasTools:        c.HasTools,
		HasImages:       c.HasImages,
		MinMessageChars: c.MinMessageChars,
		MaxMessageChars: c.MaxMessageChars,
	}
	if len(c.CallerKinds) > 0 {
		cks := make([]gen.ModelGatewayPolicyCallerKind, 0, len(c.CallerKinds))
		for _, ck := range c.CallerKinds {
			cks = append(cks, gen.ModelGatewayPolicyCallerKind(ck))
		}
		out.CallerKinds = &cks
	}
	if len(c.ProjectIDs) > 0 {
		ids := append([]string(nil), c.ProjectIDs...)
		out.ProjectIds = &ids
	}
	if len(c.RouteGroupIDs) > 0 {
		ids := append([]string(nil), c.RouteGroupIDs...)
		out.RouteGroupIds = &ids
	}
	if len(c.ModelSlugs) > 0 {
		slugs := append([]string(nil), c.ModelSlugs...)
		out.ModelSlugs = &slugs
	}
	if len(c.Protocols) > 0 {
		ps := make([]gen.ModelGatewayPolicyProtocol, 0, len(c.Protocols))
		for _, pr := range c.Protocols {
			ps = append(ps, gen.ModelGatewayPolicyProtocol(pr))
		}
		out.Protocols = &ps
	}
	if c.TimeWindowUTC != nil {
		out.TimeWindowUtc = &gen.ModelGatewayPolicyTimeWindowUTC{
			StartHour: c.TimeWindowUTC.StartHour,
			EndHour:   c.TimeWindowUTC.EndHour,
		}
	}
	return out
}

func policyActionsDTO(a domain.ModelGatewayPolicyActions) gen.ModelGatewayPolicyActions {
	out := gen.ModelGatewayPolicyActions{
		CapMaxTokens: a.CapMaxTokens,
	}
	if a.Deny {
		v := true
		out.Deny = &v
	}
	if a.SetReasoningEffort != "" {
		eff := gen.ModelGatewayPolicyEffort(a.SetReasoningEffort)
		out.SetReasoningEffort = &eff
	}
	if len(a.PreferProviderIDs) > 0 {
		ids := append([]string(nil), a.PreferProviderIDs...)
		out.PreferProviderIds = &ids
	}
	if a.RequirePIIRedaction {
		v := true
		out.RequirePiiRedaction = &v
	}
	return out
}

func modelGatewayPolicyDTO(p *domain.ModelGatewayPolicy) gen.ModelGatewayPolicy {
	out := gen.ModelGatewayPolicy{
		Id:         p.ID,
		TenantId:   p.TenantID,
		Name:       p.Name,
		Enabled:    p.Enabled,
		Priority:   p.Priority,
		Mode:       gen.ModelGatewayPolicyMode(p.Mode),
		Conditions: policyConditionsDTO(p.Conditions),
		Actions:    policyActionsDTO(p.Actions),
		CreatedAt:  p.CreatedAt.UTC(),
		UpdatedAt:  p.UpdatedAt.UTC(),
	}
	if p.Description != "" {
		out.Description = &p.Description
	}
	if p.CreatedBy != "" {
		out.CreatedBy = &p.CreatedBy
	}
	return out
}
