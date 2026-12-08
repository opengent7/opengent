package service

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
)

func TestApplyModelGatewayRoutingDefaultsOmittedUnchanged(t *testing.T) {
	cur := domain.ModelGatewayRoutingDefaults{
		ModelGatewayAutoGroups:            true,
		ModelGatewayAutoGroupMinProviders: 3,
		ModelGatewayAutoGroupStrategy:     domain.RouteStrategyCheapest,
		ModelGatewayDefaultModels: domain.ModelGatewayDefaultModels{
			ClaudeCode: "claude-sonnet-4-5",
			Codex:      "gpt-5.3-codex",
			ACP:        "qwen3-coder",
		},
	}
	params := map[string]any{}
	got, err := (SecurityPolicyOptions{}).applyModelGatewayRoutingDefaults(cur, params)
	if err != nil {
		t.Fatalf("omitted options returned error: %v", err)
	}
	if got != cur {
		t.Fatalf("omitted options mutated stored defaults: got %+v, want %+v", got, cur)
	}

	minOne := 1
	strategy := domain.RouteStrategyFastest
	enabled := false
	defs := domain.ModelGatewayDefaultModels{ClaudeCode: "claude-opus-4-6"}
	got, err = (SecurityPolicyOptions{
		ModelGatewayAutoGroups:            &enabled,
		ModelGatewayAutoGroupMinProviders: &minOne,
		ModelGatewayAutoGroupStrategy:     &strategy,
		ModelGatewayDefaultModels:         &defs,
	}).applyModelGatewayRoutingDefaults(cur, params)
	if err != nil {
		t.Fatalf("explicit update returned error: %v", err)
	}
	if got.ModelGatewayAutoGroups || got.ModelGatewayAutoGroupMinProviders != 1 || got.ModelGatewayAutoGroupStrategy != domain.RouteStrategyFastest || got.ModelGatewayDefaultModels != defs {
		t.Fatalf("unexpected updated defaults: %+v", got)
	}

	zero := 0
	if _, err := (SecurityPolicyOptions{ModelGatewayAutoGroupMinProviders: &zero}).applyModelGatewayRoutingDefaults(cur, map[string]any{}); err == nil {
		t.Fatal("expected min_providers=0 to be rejected")
	}
	empty := ""
	if _, err := (SecurityPolicyOptions{ModelGatewayAutoGroupStrategy: &empty}).applyModelGatewayRoutingDefaults(cur, map[string]any{}); err == nil {
		t.Fatal("expected empty strategy to be rejected")
	}
	manual := domain.RouteStrategyManual
	if _, err := (SecurityPolicyOptions{ModelGatewayAutoGroupStrategy: &manual}).applyModelGatewayRoutingDefaults(cur, map[string]any{}); err == nil {
		t.Fatal("expected manual strategy to be rejected for auto-groups")
	}
}

func TestApplyModelGatewayPIIConfigOmittedUnchanged(t *testing.T) {
	f := false
	cur := &domain.PIIMaskingConfig{
		Emails:         &f,
		CustomTerms:    []string{"ProjectAtlas"},
		AllowlistTerms: []string{"safe@example.com"},
	}
	params := map[string]any{}
	got, err := (SecurityPolicyOptions{}).applyModelGatewayPIIConfig(cur, params)
	if err != nil {
		t.Fatalf("omitted PII config returned error: %v", err)
	}
	if !domain.PIIConfigEqual(got, cur) {
		t.Fatalf("omitted PII config mutated stored config: got %+v, want %+v", got, cur)
	}
	// Audit params must only include counts/booleans, never raw custom or allowlist terms.
	for k, v := range params {
		if s, ok := v.(string); ok && (s == "ProjectAtlas" || s == "safe@example.com") {
			t.Fatalf("audit param %s leaked raw term %q", k, s)
		}
	}
	if params["model_gateway_pii_config_custom_terms_count"] != 1 {
		t.Fatalf("custom_terms_count = %v, want 1", params["model_gateway_pii_config_custom_terms_count"])
	}

	// Control character in custom term must be rejected.
	bad := &domain.PIIMaskingConfig{CustomTerms: []string{"line1\nline2"}}
	if _, err := (SecurityPolicyOptions{ModelGatewayPIIConfig: bad}).applyModelGatewayPIIConfig(cur, map[string]any{}); err == nil {
		t.Fatal("expected newline in custom_terms to be rejected")
	}
}
