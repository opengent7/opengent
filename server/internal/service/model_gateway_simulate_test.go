package service

import (
	"slices"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/contentroute"
	mgpolicy "github.com/opengent7/opengent/server/internal/modelgateway/policy"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestSimulateRoutingPipelinePrecedenceParity(t *testing.T) {
	hasTools := true
	members := []domain.RouteMember{
		{ID: "mrm_1", ProviderID: "mgw_a", BackendModel: "claude-a", Protocol: "anthropic", Priority: 1, Weight: 1, ReasoningEffort: "low"},
		{ID: "mrm_2", ProviderID: "mgw_b", BackendModel: "claude-b", Protocol: "anthropic", Priority: 2, Weight: 1, ReasoningEffort: "medium"},
	}
	strategy := domain.RouteStrategySnapshot{
		Strategy: domain.RouteStrategyOrder,
		ContentRouting: &domain.ContentRoutingPolicy{
			Rules: []domain.ContentRoutingRule{
				{
					Name:              "tools-to-b",
					HasTools:          &hasTools,
					Keywords:          []string{"urgent"},
					TargetMemberIndex: 1,
					ReasoningEffort:   "high",
				},
			},
		},
	}

	// 1. Policy prefer_provider_ids + set_reasoning_effort override content rule (matching modelgateway.go dispatch order).
	res := simulateRoutingPipeline(simulatePipelineArgs{
		secPolicy: domain.SecurityPolicy{ModelGatewayContentRouting: true, ModelGatewayPIIMasking: false},
		policies: []domain.ModelGatewayPolicy{
			{
				ID: "mgp_1", Name: "prefer-a-max", Enabled: true, Priority: 10, Mode: domain.PolicyModeEnforce,
				Conditions: domain.ModelGatewayPolicyConditions{ModelSlugs: []string{"claude-sonnet"}},
				Actions: domain.ModelGatewayPolicyActions{
					PreferProviderIDs:   []string{"mgw_a"},
					SetReasoningEffort:  "max",
					RequirePIIRedaction: true,
				},
			},
		},
		routeGroupID:    "mrg_1",
		routeGroupName:  "Claude Sonnet",
		strategy:        strategy,
		members:         members,
		providerNames:   map[string]string{"mgw_a": "Provider A", "mgw_b": "Provider B"},
		callerKind:      domain.LLMCallerInstance,
		modelSlug:       "claude-sonnet",
		protocol:        "anthropic",
		evalAt:          time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
		hasTools:        true,
		matchedKeywords: []string{"urgent"},
	})

	if !res.EffectiveOutcome.Allowed {
		t.Fatal("expected request allowed")
	}
	if !res.ContentRouteStage.Matched || res.ContentRouteStage.RuleName != "tools-to-b" {
		t.Fatalf("expected content rule tools-to-b to match, got %+v", res.ContentRouteStage)
	}
	if res.EffectiveOutcome.SelectedProviderID != "mgw_a" {
		t.Fatalf("expected policy prefer_provider_ids to pick mgw_a, got %q", res.EffectiveOutcome.SelectedProviderID)
	}
	if res.EffectiveOutcome.EffectiveReasoningEffort != "max" {
		t.Fatalf("expected policy effort 'max' to win over content rule 'high', got %q", res.EffectiveOutcome.EffectiveReasoningEffort)
	}
	if !res.EffectiveOutcome.PIIMaskingEffective {
		t.Fatal("expected require_pii_redaction to enable pii_masking_effective")
	}
	if !slices.Contains(res.Overrides, "policy_prefer_overrides_content_rule") {
		t.Fatalf("expected policy_prefer_overrides_content_rule in overrides, got %v", res.Overrides)
	}
	if !slices.Contains(res.Overrides, "policy_effort_overrides_content_rule") {
		t.Fatalf("expected policy_effort_overrides_content_rule in overrides, got %v", res.Overrides)
	}

	// 2. Tenant content routing disabled surfaces explicit warning override.
	resOff := simulateRoutingPipeline(simulatePipelineArgs{
		secPolicy:       domain.SecurityPolicy{ModelGatewayContentRouting: false},
		routeGroupID:    "mrg_1",
		strategy:        strategy,
		members:         members,
		providerNames:   map[string]string{"mgw_a": "A", "mgw_b": "B"},
		callerKind:      domain.LLMCallerInstance,
		modelSlug:       "claude-sonnet",
		protocol:        "anthropic",
		evalAt:          time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
		hasTools:        true,
		matchedKeywords: []string{"urgent"},
	})
	if resOff.ContentRouteStage.Evaluated || !slices.Contains(resOff.Overrides, "content_routing_disabled_by_tenant") {
		t.Fatalf("expected content_routing_disabled_by_tenant, got stage=%+v overrides=%v", resOff.ContentRouteStage, resOff.Overrides)
	}

	// 3. Project excluded from route group's allowed_project_ids fails closed.
	resExcluded := simulateRoutingPipeline(simulatePipelineArgs{
		secPolicy:       domain.SecurityPolicy{ModelGatewayContentRouting: true},
		routeGroupID:    "mrg_1",
		routeGroupName:  "Claude Sonnet",
		strategy:        strategy,
		members:         members,
		providerNames:   map[string]string{"mgw_a": "A", "mgw_b": "B"},
		callerKind:      domain.LLMCallerInstance,
		projectID:       "prj_other",
		projectExcluded: true,
		modelSlug:       "claude-sonnet",
		protocol:        "anthropic",
		evalAt:          time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
	})
	if resExcluded.EffectiveOutcome.Allowed {
		t.Fatal("expected project_excluded route group to deny request")
	}
	if !slices.Contains(resExcluded.Overrides, "project_not_allowed_on_route_group") {
		t.Fatalf("expected project_not_allowed_on_route_group in overrides, got %v", resExcluded.Overrides)
	}
}

func TestContentRouteAndPolicyImageDetectionParity(t *testing.T) {
	payloads := []struct {
		name  string
		proto wire.Protocol
		body  string
	}{
		{
			name:  "anthropic document block",
			proto: wire.Anthropic,
			body:  `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":[{"type":"document","source":{"type":"text","data":"hello"}}]}]}`,
		},
		{
			name:  "chat input_audio block",
			proto: wire.Chat,
			body:  `{"model":"gpt-4o","messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"abc","format":"wav"}}]}]}`,
		},
		{
			name:  "responses input_image",
			proto: wire.Responses,
			body:  `{"model":"gpt-5","input":[{"role":"user","content":[{"type":"input_image","image_url":"https://example.com/a.png"}]}]}`,
		},
	}
	for _, tc := range payloads {
		pf, ok := mgpolicy.ExtractFeatures(tc.proto, []byte(tc.body))
		if !ok {
			t.Fatalf("%s: policy.ExtractFeatures failed", tc.name)
		}
		cf := contentroute.ExtractFeatures(tc.proto, []byte(tc.body))
		if cf.HasImages != pf.HasImages {
			t.Fatalf("%s: parity mismatch: contentroute.HasImages=%v, policy.HasImages=%v", tc.name, cf.HasImages, pf.HasImages)
		}
		if !cf.HasImages {
			t.Fatalf("%s: expected HasImages=true", tc.name)
		}
	}
}
