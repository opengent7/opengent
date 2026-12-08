package domain

import "testing"

func TestModelGatewayDefaultModelsNormalizeAndOverlay(t *testing.T) {
	base, err := (ModelGatewayDefaultModels{
		ClaudeCode: " claude-sonnet ",
		Codex:      "gpt-5-codex",
	}).NormalizeAndValidate()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if base.ClaudeCode != "claude-sonnet" || base.Codex != "gpt-5-codex" || base.ACP != "" {
		t.Fatalf("unexpected normalized defaults: %+v", base)
	}
	over := base.Overlay(ModelGatewayDefaultModels{Codex: "gpt-6-sol", ACP: "deepseek-v4"})
	if over.ForProtocol(GatewayProtocolAnthropic) != "claude-sonnet" ||
		over.ForProtocol(GatewayProtocolResponses) != "gpt-6-sol" ||
		over.ForProtocol(GatewayProtocolChat) != "deepseek-v4" {
		t.Fatalf("unexpected overlaid defaults: %+v", over)
	}
	if _, err := (ModelGatewayDefaultModels{ClaudeCode: "bad slug with spaces"}).NormalizeAndValidate(); err == nil {
		t.Fatal("expected error for invalid slug")
	}
}

func TestModelGatewayRoutingDefaultsValidation(t *testing.T) {
	d := DefaultModelGatewayRoutingDefaults()
	if err := d.Validate(); err != nil {
		t.Fatalf("default valid: %v", err)
	}
	d.ModelGatewayAutoGroupStrategy = RouteStrategyManual
	if err := d.Validate(); err == nil {
		t.Fatal("expected manual strategy to be rejected for auto groups")
	}
	d = DefaultModelGatewayRoutingDefaults()
	d.ModelGatewayAutoGroupMinProviders = 25
	if err := d.Validate(); err == nil {
		t.Fatal("expected min_providers > 20 to be rejected")
	}
}
