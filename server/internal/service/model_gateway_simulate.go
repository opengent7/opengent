package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/contentroute"
	mgpolicy "github.com/opengent7/opengent/server/internal/modelgateway/policy"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type SimulateRoutingInput struct {
	CallerKind      string
	ProjectID       string
	RouteGroupID    string
	ModelSlug       string
	Protocol        string
	Stream          bool
	RequestBytes    int64
	EvaluatedAt     *time.Time
	HasTools        bool
	HasImages       bool
	MessageChars    int
	MatchedKeywords []string
	PromptText      string
}

type SimulatedRouteCandidateView struct {
	MemberIndex     int32
	MemberID        string
	ProviderID      string
	ProviderName    string
	BackendModel    string
	Protocol        string
	Priority        int32
	Weight          int32
	ReasoningEffort string
	PromotedBy      string
}

type SimulateContentRouteStageView struct {
	Evaluated               bool
	Matched                 bool
	Source                  string
	RuleName                string
	TargetMemberIndex       *int32
	TargetMemberID          string
	ReasoningEffort         string
	DecisionModelConfigured bool
}

type SimulateEffectiveOutcomeView struct {
	Allowed                  bool
	SelectedProviderID       string
	SelectedProviderName     string
	SelectedBackendModel     string
	SelectedProtocol         string
	EffectiveReasoningEffort string
	CapMaxTokens             *int
	PIIMaskingEffective      bool
	InjectSystemPrompt       *domain.PolicySystemPromptAction
}

type SimulateRoutingResult struct {
	RouteGroupID          string
	RouteGroupName        string
	Strategy              string
	ContentRoutingEnabled bool
	PolicyStage           EvaluatePolicyResult
	ContentRouteStage     SimulateContentRouteStageView
	CandidateOrder        []SimulatedRouteCandidateView
	EffectiveOutcome      SimulateEffectiveOutcomeView
	Overrides             []string
}

func (s *ModelGatewayPolicyService) SimulateRouting(ctx context.Context, in SimulateRoutingInput) (SimulateRoutingResult, error) {
	modelSlug := strings.TrimSpace(in.ModelSlug)
	if modelSlug == "" || len(modelSlug) > domain.MaxPolicyModelSlugLen {
		return SimulateRoutingResult{}, errs.New(errs.CodeInvalidArgument, "model_slug is required")
	}
	callerKind := strings.TrimSpace(in.CallerKind)
	if callerKind == "" {
		callerKind = domain.LLMCallerInstance
	}
	if callerKind != domain.LLMCallerInstance && callerKind != domain.LLMCallerVirtualKey {
		return SimulateRoutingResult{}, errs.New(errs.CodeInvalidArgument, "caller_kind must be instance or virtual_key")
	}
	proto := strings.TrimSpace(in.Protocol)
	if !domain.ValidGatewayProtocol(proto) {
		return SimulateRoutingResult{}, errs.New(errs.CodeInvalidArgument, "protocol must be anthropic, chat, responses or gemini")
	}
	projectID := strings.TrimSpace(in.ProjectID)
	if projectID != "" && !ids.Valid(ids.Project, projectID) {
		return SimulateRoutingResult{}, errs.New(errs.CodeInvalidArgument, "project_id is invalid")
	}
	routeGroupID := strings.TrimSpace(in.RouteGroupID)
	if routeGroupID != "" && !ids.Valid(ids.ModelRouteGroup, routeGroupID) {
		return SimulateRoutingResult{}, errs.New(errs.CodeInvalidArgument, "route_group_id is invalid")
	}
	if in.RequestBytes < 0 || in.RequestBytes > domain.MaxPolicyRequestBytes {
		return SimulateRoutingResult{}, errs.New(errs.CodeInvalidArgument, "request_bytes out of range")
	}
	if in.MessageChars < 0 || in.MessageChars > domain.MaxPolicyMessageChars {
		return SimulateRoutingResult{}, errs.New(errs.CodeInvalidArgument, "message_chars out of range")
	}
	if len(in.MatchedKeywords) > 16 {
		return SimulateRoutingResult{}, errs.New(errs.CodeInvalidArgument, "at most 16 matched_keywords allowed")
	}
	if len(in.PromptText) > 16384 {
		return SimulateRoutingResult{}, errs.New(errs.CodeInvalidArgument, "prompt_text exceeds 16384 bytes")
	}
	evalAt := s.clock.Now().UTC()
	if in.EvaluatedAt != nil && !in.EvaluatedAt.IsZero() {
		evalAt = in.EvaluatedAt.UTC()
	}

	var out SimulateRoutingResult
	err := withGatewayAction(ctx, s.store, authz.ModelGatewayPolicyRead, func(q *sqlc.Queries, tenantID, _ string) error {
		secPolicy, err := loadSecurityPolicy(ctx, q, tenantID)
		if err != nil {
			return err
		}
		policyRows, err := q.ListEnabledModelGatewayPolicies(ctx, tenantID)
		if err != nil {
			return fmt.Errorf("list enabled model gateway policies: %w", err)
		}
		policies, err := decodeModelGatewayPolicies(policyRows)
		if err != nil {
			return err
		}

		// Resolve published route group by slug (matching runtime GetPublishedModelRoute).
		var (
			rgID            string
			rgName          string
			rgPIIOverride   string
			rgStrategy      domain.RouteStrategySnapshot
			rgMembers       []domain.RouteMember
			provNames       = map[string]string{}
			projectExcluded bool
		)
		pub, err := q.GetPublishedModelRoute(ctx, sqlc.GetPublishedModelRouteParams{
			TenantID: tenantID, ModelSlug: modelSlug,
		})
		if err == nil {
			if routeGroupID != "" && routeGroupID != pub.RouteGroupID {
				return invalidArgument("route_group_id", errors.New("route_group_id does not match the published route group for model_slug"))
			}
			if projectID != "" && !domain.ProjectAllowed(pub.AllowedProjectIds, projectID) {
				projectExcluded = true
			} else {
				rgID = pub.RouteGroupID
				rgPIIOverride = domain.NormalizeRoutePIIOverride(pub.PiiMaskingOverride)
				if gRow, gerr := q.GetModelRouteGroup(ctx, sqlc.GetModelRouteGroupParams{TenantID: tenantID, ID: rgID}); gerr == nil {
					rgName = gRow.Name
				}
				_ = json.Unmarshal(pub.StrategySnapshot, &rgStrategy)
				_ = json.Unmarshal(pub.MembersSnapshot, &rgMembers)
				var pids []string
				for _, m := range rgMembers {
					if !slices.Contains(pids, m.ProviderID) {
						pids = append(pids, m.ProviderID)
					}
				}
				if len(pids) > 0 {
					if prs, perr := q.ListModelRouteProviders(ctx, sqlc.ListModelRouteProvidersParams{
						TenantID: tenantID, ProviderIds: pids,
					}); perr == nil {
						for _, pr := range prs {
							provNames[pr.ID] = pr.Name
						}
					}
				}
			}
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("load published route group for simulate: %w", err)
		}

		platSettings, err := modelGatewaySettings(ctx, q)
		if err != nil {
			return err
		}
		d129 := domain.ComputeEffectiveModelGatewayD129(platSettings, secPolicy.ModelGatewayD129Switches)

		out = simulateRoutingPipeline(simulatePipelineArgs{
			secPolicy:          secPolicy,
			d129:               d129,
			policies:           policies,
			routeGroupID:       rgID,
			routeGroupName:     rgName,
			piiMaskingOverride: rgPIIOverride,
			projectExcluded:    projectExcluded,
			strategy:           rgStrategy,
			members:            rgMembers,
			providerNames:      provNames,
			callerKind:         callerKind,
			projectID:          projectID,
			modelSlug:          modelSlug,
			protocol:           proto,
			stream:             in.Stream,
			requestBytes:       in.RequestBytes,
			evalAt:             evalAt,
			hasTools:           in.HasTools,
			hasImages:          in.HasImages,
			messageChars:       in.MessageChars,
			matchedKeywords:    in.MatchedKeywords,
			promptText:         in.PromptText,
		})
		return nil
	})
	return out, err
}

type simulatePipelineArgs struct {
	secPolicy          domain.SecurityPolicy
	d129               domain.EffectiveModelGatewayD129
	policies           []domain.ModelGatewayPolicy
	routeGroupID       string
	routeGroupName     string
	piiMaskingOverride string
	projectExcluded    bool
	strategy           domain.RouteStrategySnapshot
	members            []domain.RouteMember
	providerNames      map[string]string
	callerKind         string
	projectID          string
	modelSlug          string
	protocol           string
	stream             bool
	requestBytes       int64
	evalAt             time.Time
	hasTools           bool
	hasImages          bool
	messageChars       int
	matchedKeywords    []string
	promptText         string
}

// simulateRoutingPipeline mirrors gateway/modelgateway.go dispatch precedence exactly:
// 1. Policy evaluation (deny / cap_max_tokens / prefer_provider_ids / set_reasoning_effort / require_pii_redaction)
// 2. Route group candidates -> content routing rules promotion
// 3. Policy prefer_provider_ids promotion (runs AFTER content routing in modelgateway.go)
// 4. Effective reasoning effort: policy > content rule > selected member
func simulateRoutingPipeline(a simulatePipelineArgs) SimulateRoutingResult {
	polRes := mgpolicy.Evaluate(a.policies, mgpolicy.Input{
		CallerKind:        a.callerKind,
		ProjectID:         a.projectID,
		RouteGroupID:      a.routeGroupID,
		ModelSlug:         a.modelSlug,
		Protocol:          a.protocol,
		Stream:            a.stream,
		RequestBytes:      a.requestBytes,
		NowUTC:            a.evalAt,
		ContentAvailable:  a.secPolicy.ModelGatewayContentRouting,
		HasTools:          a.hasTools,
		HasImages:         a.hasImages,
		MessageChars:      a.messageChars,
		PromptText:        a.promptText,
		AllowRegex:        a.d129.PolicyRegex,
		AllowSystemPrompt: a.d129.PolicySystemPrompt,
	})

	out := SimulateRoutingResult{
		RouteGroupID:          a.routeGroupID,
		RouteGroupName:        a.routeGroupName,
		Strategy:              a.strategy.EffectiveStrategy(),
		ContentRoutingEnabled: a.secPolicy.ModelGatewayContentRouting,
		PolicyStage: EvaluatePolicyResult{
			ContentInspectionEnabled: a.secPolicy.ModelGatewayContentRouting,
			Result:                   polRes,
		},
		CandidateOrder: []SimulatedRouteCandidateView{},
		Overrides:      []string{},
	}

	if a.routeGroupID == "" {
		out.Strategy = ""
	}

	// Build enabled candidate list in snapshot order.
	candidates := make([]SimulatedRouteCandidateView, 0, len(a.members))
	for idx, m := range a.members {
		if !m.IsEnabled() {
			continue
		}
		pName := a.providerNames[m.ProviderID]
		if pName == "" {
			pName = m.ProviderID
		}
		candidates = append(candidates, SimulatedRouteCandidateView{
			MemberIndex:     int32(idx), //nolint:gosec // bounded by domain.MaxRouteMembers
			MemberID:        m.ID,
			ProviderID:      m.ProviderID,
			ProviderName:    pName,
			BackendModel:    m.BackendModel,
			Protocol:        m.Protocol,
			Priority:        m.Priority,
			Weight:          m.Weight,
			ReasoningEffort: m.ReasoningEffort,
		})
	}

	// If strategy == manual, put manual member first.
	if a.strategy.EffectiveStrategy() == domain.RouteStrategyManual && a.strategy.ManualMemberRef != "" {
		if idx := slices.IndexFunc(candidates, func(c SimulatedRouteCandidateView) bool {
			return c.MemberID == a.strategy.ManualMemberRef
		}); idx > 0 {
			picked := candidates[idx]
			candidates = append([]SimulatedRouteCandidateView{picked}, append(candidates[:idx], candidates[idx+1:]...)...)
		}
	}

	if a.projectExcluded {
		out.Overrides = append(out.Overrides, "project_not_allowed_on_route_group")
		out.EffectiveOutcome = SimulateEffectiveOutcomeView{
			Allowed:             false,
			PIIMaskingEffective: domain.EffectiveRoutePIIMasking(a.secPolicy.ModelGatewayPIIMasking, a.piiMaskingOverride, polRes.RequirePIIRedaction),
		}
		return out
	}

	if polRes.Denied {
		out.CandidateOrder = candidates
		out.EffectiveOutcome = SimulateEffectiveOutcomeView{
			Allowed:             false,
			PIIMaskingEffective: domain.EffectiveRoutePIIMasking(a.secPolicy.ModelGatewayPIIMasking, a.piiMaskingOverride, polRes.RequirePIIRedaction),
		}
		return out
	}

	// Stage 2: Content routing.
	cr := a.strategy.ContentRouting
	crHasRules := cr != nil && len(cr.Rules) > 0
	crHasDecision := cr != nil && cr.DecisionModel != nil && cr.DecisionModel.ProviderID != ""
	out.ContentRouteStage.DecisionModelConfigured = crHasDecision

	contentPromotedIdx := -1
	contentEffort := ""
	if crHasRules || crHasDecision {
		if !a.secPolicy.ModelGatewayContentRouting {
			out.Overrides = append(out.Overrides, "content_routing_disabled_by_tenant")
		} else {
			out.ContentRouteStage.Evaluated = true
			features := contentroute.Features{
				HasTools:     a.hasTools,
				HasImages:    a.hasImages,
				MessageChars: a.messageChars,
				LastUserText: strings.Join(a.matchedKeywords, " "),
			}
			if dec, ruleIdx, ok := contentroute.MatchRuleWithIndex(cr.Rules, features); ok {
				out.ContentRouteStage.Matched = true
				out.ContentRouteStage.Source = "rule"
				out.ContentRouteStage.RuleName = cr.Rules[ruleIdx].Name
				tIdx := int32(dec.MemberIndex) //nolint:gosec // bounded by domain.MaxRouteMembers
				out.ContentRouteStage.TargetMemberIndex = &tIdx
				if dec.MemberIndex >= 0 && dec.MemberIndex < len(a.members) {
					out.ContentRouteStage.TargetMemberID = a.members[dec.MemberIndex].ID
				}
				out.ContentRouteStage.ReasoningEffort = dec.ReasoningEffort
				contentEffort = dec.ReasoningEffort
				contentPromotedIdx = dec.MemberIndex

				if pos := slices.IndexFunc(candidates, func(c SimulatedRouteCandidateView) bool {
					return int(c.MemberIndex) == dec.MemberIndex
				}); pos >= 0 {
					picked := candidates[pos]
					picked.PromotedBy = "content_rule"
					if pos > 0 {
						candidates = append([]SimulatedRouteCandidateView{picked}, append(candidates[:pos], candidates[pos+1:]...)...)
					} else {
						candidates[0] = picked
					}
				}
			} else if crHasDecision {
				out.Overrides = append(out.Overrides, "decision_model_not_invoked_in_dry_run")
			}
		}
	}

	// Stage 3: Policy prefer_provider_ids (runs AFTER content routing in modelgateway.go:646).
	if len(polRes.PreferProviderIDs) > 0 && len(candidates) > 0 {
		rank := make(map[string]int, len(polRes.PreferProviderIDs))
		for i, pid := range polRes.PreferProviderIDs {
			if _, exists := rank[pid]; !exists {
				rank[pid] = i
			}
		}
		preferred := make([]SimulatedRouteCandidateView, 0, len(candidates))
		rest := make([]SimulatedRouteCandidateView, 0, len(candidates))
		for _, c := range candidates {
			if _, ok := rank[c.ProviderID]; ok {
				c.PromotedBy = "policy_prefer"
				preferred = append(preferred, c)
			} else {
				rest = append(rest, c)
			}
		}
		if len(preferred) > 0 {
			slices.SortStableFunc(preferred, func(x, y SimulatedRouteCandidateView) int {
				return rank[x.ProviderID] - rank[y.ProviderID]
			})
			candidates = append(preferred, rest...)
			if contentPromotedIdx >= 0 && int(candidates[0].MemberIndex) != contentPromotedIdx {
				out.Overrides = append(out.Overrides, "policy_prefer_overrides_content_rule")
			}
		}
	}

	out.CandidateOrder = candidates

	// Stage 4: Effective outcome & reasoning effort precedence (policy > content_rule > member).
	effectivePII := domain.EffectiveRoutePIIMasking(a.secPolicy.ModelGatewayPIIMasking, a.piiMaskingOverride, polRes.RequirePIIRedaction)
	if polRes.RequirePIIRedaction && a.piiMaskingOverride == domain.RoutePIIBypass {
		out.Overrides = append(out.Overrides, "policy_pii_overrides_route_bypass")
	}
	outcome := SimulateEffectiveOutcomeView{
		Allowed:             true,
		CapMaxTokens:        polRes.CapMaxTokens,
		PIIMaskingEffective: effectivePII,
		InjectSystemPrompt:  polRes.InjectSystemPrompt,
	}
	if len(candidates) > 0 {
		first := candidates[0]
		outcome.SelectedProviderID = first.ProviderID
		outcome.SelectedProviderName = first.ProviderName
		outcome.SelectedBackendModel = first.BackendModel
		outcome.SelectedProtocol = first.Protocol
		outcome.EffectiveReasoningEffort = first.ReasoningEffort
	}
	if contentEffort != "" {
		outcome.EffectiveReasoningEffort = contentEffort
	}
	if polRes.SetReasoningEffort != "" {
		if contentEffort != "" && contentEffort != polRes.SetReasoningEffort {
			out.Overrides = append(out.Overrides, "policy_effort_overrides_content_rule")
		}
		outcome.EffectiveReasoningEffort = polRes.SetReasoningEffort
	}
	out.EffectiveOutcome = outcome
	return out
}
