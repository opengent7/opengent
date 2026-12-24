package handler

import (
	"context"
	"slices"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) ListModelGatewayPolicies(ctx context.Context, req gen.ListModelGatewayPoliciesRequestObject) (gen.ListModelGatewayPoliciesResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.ModelGatewayPolicies.List(ctx, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListModelGatewayPolicies200JSONResponse{Items: mapSlice(page.Items, modelGatewayPolicyDTO), NextPageToken: optStr(page.NextPageToken)}, nil
}

func (a *API) CreateModelGatewayPolicy(ctx context.Context, req gen.CreateModelGatewayPolicyRequestObject) (gen.CreateModelGatewayPolicyResponseObject, error) {
	p, err := requireBody(req.Body, func(b *gen.CreateModelGatewayPolicyRequest) (*domain.ModelGatewayPolicy, error) {
		acts, err := policyActionsIn(b.Actions)
		if err != nil {
			return nil, err
		}
		var cond *domain.ModelGatewayPolicyConditions
		if b.Conditions != nil {
			cond = ptr(policyConditionsIn(*b.Conditions))
		}
		return a.ModelGatewayPolicies.Create(ctx, service.ModelGatewayPolicyInput{
			Name: &b.Name, Description: b.Description, Enabled: b.Enabled, Priority: b.Priority,
			Mode: strPtr(b.Mode), Conditions: cond, Actions: &acts,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateModelGatewayPolicy201JSONResponse(modelGatewayPolicyDTO(p)), nil
}

func (a *API) GetModelGatewayPolicy(ctx context.Context, req gen.GetModelGatewayPolicyRequestObject) (gen.GetModelGatewayPolicyResponseObject, error) {
	p, err := a.ModelGatewayPolicies.Get(ctx, req.Policy)
	if err != nil {
		return nil, err
	}
	return gen.GetModelGatewayPolicy200JSONResponse(modelGatewayPolicyDTO(p)), nil
}

func (a *API) UpdateModelGatewayPolicy(ctx context.Context, req gen.UpdateModelGatewayPolicyRequestObject) (gen.UpdateModelGatewayPolicyResponseObject, error) {
	p, err := requireBody(req.Body, func(b *gen.UpdateModelGatewayPolicyRequest) (*domain.ModelGatewayPolicy, error) {
		var cond *domain.ModelGatewayPolicyConditions
		if b.Conditions != nil {
			cond = ptr(policyConditionsIn(*b.Conditions))
		}
		var acts *domain.ModelGatewayPolicyActions
		if b.Actions != nil {
			v, err := policyActionsIn(*b.Actions)
			if err != nil {
				return nil, err
			}
			acts = &v
		}
		return a.ModelGatewayPolicies.Update(ctx, req.Policy, service.ModelGatewayPolicyInput{
			Name: b.Name, Description: b.Description, Enabled: b.Enabled, Priority: b.Priority,
			Mode: strPtr(b.Mode), Conditions: cond, Actions: acts,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateModelGatewayPolicy200JSONResponse(modelGatewayPolicyDTO(p)), nil
}

func (a *API) DeleteModelGatewayPolicy(ctx context.Context, req gen.DeleteModelGatewayPolicyRequestObject) (gen.DeleteModelGatewayPolicyResponseObject, error) {
	if err := a.ModelGatewayPolicies.Delete(ctx, req.Policy); err != nil {
		return nil, err
	}
	return gen.DeleteModelGatewayPolicy204Response{}, nil
}

func (a *API) TestModelGatewayPiiMasking(ctx context.Context, req gen.TestModelGatewayPiiMaskingRequestObject) (gen.TestModelGatewayPiiMaskingResponseObject, error) {
	res, err := requireBody(req.Body, func(b *gen.TestModelGatewayPiiRequest) (service.TestPIIMaskingResult, error) {
		return a.ModelRouteGroups.TestPIIMasking(requestContext(ctx), b.Text, piiConfigFromDTO(b.Config))
	})
	if err != nil {
		return nil, err
	}
	return gen.TestModelGatewayPiiMasking200JSONResponse{
		MaskedText:       res.MaskedText,
		ReplacementCount: res.ReplacementCount,
		CategoriesHit:    nonNil(res.CategoriesHit),
	}, nil
}

func (a *API) SimulateModelGatewayRouting(ctx context.Context, req gen.SimulateModelGatewayRoutingRequestObject) (gen.SimulateModelGatewayRoutingResponseObject, error) {
	res, err := requireBody(req.Body, func(b *gen.SimulateModelGatewayRoutingRequest) (service.SimulateRoutingResult, error) {
		return a.ModelGatewayPolicies.SimulateRouting(ctx, service.SimulateRoutingInput{
			CallerKind:      enumStr(b.CallerKind),
			ProjectID:       deref(b.ProjectId),
			RouteGroupID:    deref(b.RouteGroupId),
			ModelSlug:       b.ModelSlug,
			Protocol:        string(b.Protocol),
			Stream:          deref(b.Stream),
			RequestBytes:    deref(b.RequestBytes),
			EvaluatedAt:     b.EvaluatedAt,
			HasTools:        deref(b.HasTools),
			HasImages:       deref(b.HasImages),
			MessageChars:    deref(b.MessageChars),
			MatchedKeywords: slices.Clone(deref(b.MatchedKeywords)),
			PromptText:      deref(b.PromptText),
		})
	})
	if err != nil {
		return nil, err
	}
	matched := make([]gen.ModelGatewayPolicyMatch, len(res.PolicyStage.Result.Matched))
	for i, m := range res.PolicyStage.Result.Matched {
		matched[i] = gen.ModelGatewayPolicyMatch{
			PolicyId: m.PolicyID, Name: m.Name, Priority: m.Priority,
			Mode: gen.ModelGatewayPolicyMode(m.Mode), Actions: policyActionsDTO(m.Actions),
		}
	}
	policyStage := gen.EvaluateModelGatewayPoliciesResponse{
		ContentInspectionEnabled: res.PolicyStage.ContentInspectionEnabled,
		SkippedContentPolicies:   res.PolicyStage.Result.SkippedContentPolicies,
		Denied:                   res.PolicyStage.Result.Denied,
		CapMaxTokens:             res.PolicyStage.Result.CapMaxTokens,
		RequirePiiRedaction:      res.PolicyStage.Result.RequirePIIRedaction,
		DeniedByPolicyId:         optStr(res.PolicyStage.Result.DeniedByPolicyID),
		DeniedByPolicyName:       optStr(res.PolicyStage.Result.DeniedByPolicyName),
		SetReasoningEffort:       optEnum[gen.ModelGatewayPolicyEffort](res.PolicyStage.Result.SetReasoningEffort),
		PreferProviderIds:        optSliceClone(res.PolicyStage.Result.PreferProviderIDs),
		InjectSystemPrompt:       policySystemPromptDTO(res.PolicyStage.Result.InjectSystemPrompt),
		Matched:                  matched,
	}
	candidates := mapSlice(res.CandidateOrder, func(c service.SimulatedRouteCandidateView) gen.SimulatedRouteCandidate {
		return gen.SimulatedRouteCandidate{
			MemberIndex:     c.MemberIndex,
			MemberId:        optStr(c.MemberID),
			ProviderId:      c.ProviderID,
			ProviderName:    c.ProviderName,
			BackendModel:    c.BackendModel,
			Protocol:        gen.ModelGatewayPolicyProtocol(c.Protocol),
			Priority:        c.Priority,
			Weight:          c.Weight,
			ReasoningEffort: optStr(c.ReasoningEffort),
			PromotedBy:      optEnum[gen.SimulatedRouteCandidatePromotedBy](c.PromotedBy),
		}
	})
	return gen.SimulateModelGatewayRouting200JSONResponse{
		RouteGroupId:          optStr(res.RouteGroupID),
		RouteGroupName:        optStr(res.RouteGroupName),
		Strategy:              optStr(res.Strategy),
		ContentRoutingEnabled: res.ContentRoutingEnabled,
		PolicyStage:           policyStage,
		ContentRouteStage: gen.SimulateContentRouteStage{
			Evaluated:               res.ContentRouteStage.Evaluated,
			Matched:                 res.ContentRouteStage.Matched,
			Source:                  optEnum[gen.SimulateContentRouteStageSource](res.ContentRouteStage.Source),
			RuleName:                optStr(res.ContentRouteStage.RuleName),
			TargetMemberIndex:       res.ContentRouteStage.TargetMemberIndex,
			TargetMemberId:          optStr(res.ContentRouteStage.TargetMemberID),
			ReasoningEffort:         optStr(res.ContentRouteStage.ReasoningEffort),
			DecisionModelConfigured: res.ContentRouteStage.DecisionModelConfigured,
		},
		CandidateOrder: candidates,
		EffectiveOutcome: gen.SimulateEffectiveOutcome{
			Allowed:                  res.EffectiveOutcome.Allowed,
			SelectedProviderId:       optStr(res.EffectiveOutcome.SelectedProviderID),
			SelectedProviderName:     optStr(res.EffectiveOutcome.SelectedProviderName),
			SelectedBackendModel:     optStr(res.EffectiveOutcome.SelectedBackendModel),
			SelectedProtocol:         optStr(res.EffectiveOutcome.SelectedProtocol),
			EffectiveReasoningEffort: optStr(res.EffectiveOutcome.EffectiveReasoningEffort),
			CapMaxTokens:             res.EffectiveOutcome.CapMaxTokens,
			PiiMaskingEffective:      res.EffectiveOutcome.PIIMaskingEffective,
			InjectSystemPrompt:       policySystemPromptDTO(res.EffectiveOutcome.InjectSystemPrompt),
		},
		Overrides: nonNil(res.Overrides),
	}, nil
}

func (a *API) EvaluateModelGatewayPolicies(ctx context.Context, req gen.EvaluateModelGatewayPoliciesRequestObject) (gen.EvaluateModelGatewayPoliciesResponseObject, error) {
	res, err := requireBody(req.Body, func(b *gen.EvaluateModelGatewayPoliciesRequest) (service.EvaluatePolicyResult, error) {
		if b.CallerKind != nil && strings.TrimSpace(string(*b.CallerKind)) == "" {
			return service.EvaluatePolicyResult{}, errs.New(errs.CodeInvalidArgument, "caller_kind must be instance or virtual_key").
				WithDetails(map[string]any{"field": "caller_kind"})
		}
		if b.Protocol != nil && strings.TrimSpace(string(*b.Protocol)) == "" {
			return service.EvaluatePolicyResult{}, errs.New(errs.CodeInvalidArgument, "protocol must be anthropic, chat, responses or gemini").
				WithDetails(map[string]any{"field": "protocol"})
		}
		return a.ModelGatewayPolicies.Evaluate(ctx, service.EvaluatePolicyInput{
			CallerKind: enumStr(b.CallerKind), ProjectID: deref(b.ProjectId), RouteGroupID: deref(b.RouteGroupId),
			ModelSlug: deref(b.ModelSlug), Protocol: enumStr(b.Protocol), Stream: deref(b.Stream),
			RequestBytes: deref(b.RequestBytes), EvaluatedAt: b.EvaluatedAt,
			HasTools: deref(b.HasTools), HasImages: deref(b.HasImages), MessageChars: deref(b.MessageChars),
			PromptText: deref(b.PromptText),
		})
	})
	if err != nil {
		return nil, err
	}
	matched := make([]gen.ModelGatewayPolicyMatch, len(res.Result.Matched))
	for i, m := range res.Result.Matched {
		matched[i] = gen.ModelGatewayPolicyMatch{
			PolicyId: m.PolicyID, Name: m.Name, Priority: m.Priority,
			Mode: gen.ModelGatewayPolicyMode(m.Mode), Actions: policyActionsDTO(m.Actions),
		}
	}
	return gen.EvaluateModelGatewayPolicies200JSONResponse{
		ContentInspectionEnabled: res.ContentInspectionEnabled, SkippedContentPolicies: res.Result.SkippedContentPolicies,
		Denied: res.Result.Denied, CapMaxTokens: res.Result.CapMaxTokens, RequirePiiRedaction: res.Result.RequirePIIRedaction,
		DeniedByPolicyId: optStr(res.Result.DeniedByPolicyID), DeniedByPolicyName: optStr(res.Result.DeniedByPolicyName),
		SetReasoningEffort: optEnum[gen.ModelGatewayPolicyEffort](res.Result.SetReasoningEffort),
		PreferProviderIds:  optSliceClone(res.Result.PreferProviderIDs),
		InjectSystemPrompt: policySystemPromptDTO(res.Result.InjectSystemPrompt),
		Matched:            matched,
	}, nil
}

func policyConditionsIn(in gen.ModelGatewayPolicyConditions) domain.ModelGatewayPolicyConditions {
	out := domain.ModelGatewayPolicyConditions{
		Stream: in.Stream, RequestBytesGT: in.RequestBytesGt, HasTools: in.HasTools, HasImages: in.HasImages,
		MinMessageChars: in.MinMessageChars, MaxMessageChars: in.MaxMessageChars,
		ProjectIDs: slices.Clone(deref(in.ProjectIds)), RouteGroupIDs: slices.Clone(deref(in.RouteGroupIds)), ModelSlugs: slices.Clone(deref(in.ModelSlugs)),
		PromptRegexes: slices.Clone(deref(in.PromptRegexes)),
	}
	if in.CallerKinds != nil {
		out.CallerKinds = strs(*in.CallerKinds)
	}
	if in.Protocols != nil {
		out.Protocols = strs(*in.Protocols)
	}
	if in.TimeWindowUtc != nil {
		out.TimeWindowUTC = &domain.PolicyTimeWindowUTC{StartHour: in.TimeWindowUtc.StartHour, EndHour: in.TimeWindowUtc.EndHour}
	}
	return out
}

func policyActionsIn(in gen.ModelGatewayPolicyActions) (domain.ModelGatewayPolicyActions, error) {
	if in.SetReasoningEffort != nil && strings.TrimSpace(string(*in.SetReasoningEffort)) == "" {
		return domain.ModelGatewayPolicyActions{}, errs.New(errs.CodeInvalidArgument, "actions.set_reasoning_effort must be none, low, medium, high, xhigh or max").
			WithDetails(map[string]any{"field": "actions.set_reasoning_effort"})
	}
	var sysPrompt *domain.PolicySystemPromptAction
	if in.InjectSystemPrompt != nil {
		sysPrompt = &domain.PolicySystemPromptAction{
			Mode:    string(in.InjectSystemPrompt.Mode),
			Content: in.InjectSystemPrompt.Content,
		}
	}
	return domain.ModelGatewayPolicyActions{
		Deny: deref(in.Deny), CapMaxTokens: in.CapMaxTokens, SetReasoningEffort: enumStr(in.SetReasoningEffort),
		RequirePIIRedaction: deref(in.RequirePiiRedaction), PreferProviderIDs: slices.Clone(deref(in.PreferProviderIds)),
		InjectSystemPrompt: sysPrompt,
	}, nil
}

func policyConditionsDTO(c domain.ModelGatewayPolicyConditions) gen.ModelGatewayPolicyConditions {
	out := gen.ModelGatewayPolicyConditions{
		Stream: c.Stream, RequestBytesGt: c.RequestBytesGT, HasTools: c.HasTools, HasImages: c.HasImages,
		MinMessageChars: c.MinMessageChars, MaxMessageChars: c.MaxMessageChars,
		CallerKinds:   optTyped[gen.ModelGatewayPolicyCallerKind](c.CallerKinds),
		ProjectIds:    optSliceClone(c.ProjectIDs),
		RouteGroupIds: optSliceClone(c.RouteGroupIDs),
		ModelSlugs:    optSliceClone(c.ModelSlugs),
		Protocols:     optTyped[gen.ModelGatewayPolicyProtocol](c.Protocols),
		PromptRegexes: optSliceClone(c.PromptRegexes),
	}
	if c.TimeWindowUTC != nil {
		out.TimeWindowUtc = &gen.ModelGatewayPolicyTimeWindowUTC{StartHour: c.TimeWindowUTC.StartHour, EndHour: c.TimeWindowUTC.EndHour}
	}
	return out
}

func policySystemPromptDTO(sp *domain.PolicySystemPromptAction) *gen.ModelGatewayPolicySystemPrompt {
	if sp == nil {
		return nil
	}
	return &gen.ModelGatewayPolicySystemPrompt{
		Mode:    gen.ModelGatewayPolicySystemPromptMode(sp.Mode),
		Content: sp.Content,
	}
}

func policyActionsDTO(a domain.ModelGatewayPolicyActions) gen.ModelGatewayPolicyActions {
	out := gen.ModelGatewayPolicyActions{
		CapMaxTokens: a.CapMaxTokens, Deny: optBool(a.Deny),
		SetReasoningEffort: optEnum[gen.ModelGatewayPolicyEffort](a.SetReasoningEffort),
		PreferProviderIds:  optSliceClone(a.PreferProviderIDs), RequirePiiRedaction: optBool(a.RequirePIIRedaction),
		InjectSystemPrompt: policySystemPromptDTO(a.InjectSystemPrompt),
	}
	return out
}

func modelGatewayPolicyDTO(p *domain.ModelGatewayPolicy) gen.ModelGatewayPolicy {
	return gen.ModelGatewayPolicy{
		Id: p.ID, TenantId: p.TenantID, Name: p.Name, Enabled: p.Enabled, Priority: p.Priority,
		Mode: gen.ModelGatewayPolicyMode(p.Mode), Conditions: policyConditionsDTO(p.Conditions),
		Actions: policyActionsDTO(p.Actions), Description: optStr(p.Description), CreatedBy: optStr(p.CreatedBy),
		CreatedAt: p.CreatedAt.UTC(), UpdatedAt: p.UpdatedAt.UTC(),
	}
}
