package service

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/capability/magpiemarket"
)

func TestBuildMarketplaceMCPValuesSecurityAndDefaults(t *testing.T) {
	specs := []magpiemarket.ParamSpec{
		{Name: "Authorization", Required: true, Secret: true, Prefix: "Bearer "},
		{Name: "OPTIONAL_SECRET", Required: false, Secret: true},
		{Name: "REGION", Required: false, Secret: false, Default: "us-east-1"},
		{Name: "EMPTY_OPT", Required: false, Secret: false},
	}

	if _, err := buildMarketplaceMCPValues(specs, []MarketplaceBindingInput{
		{Name: "Authorization", Value: "plaintext-token"},
	}, true); err == nil {
		t.Fatal("expected literal value for secret param to be rejected")
	}

	if _, err := buildMarketplaceMCPValues(specs, nil, true); err == nil {
		t.Fatal("expected missing required secret param to be rejected")
	}

	vals, err := buildMarketplaceMCPValues(specs, []MarketplaceBindingInput{
		{Name: "Authorization", SecretID: "sec_01abc"},
	}, true)
	if err != nil {
		t.Fatalf("buildMarketplaceMCPValues valid case failed: %v", err)
	}
	if len(vals) != 2 {
		t.Fatalf("got %d values (%+v), want 2 (Authorization + REGION; empty optionals omitted)", len(vals), vals)
	}
	if vals[0].Name != "Authorization" || vals[0].SecretID != "sec_01abc" || vals[0].Prefix != "Bearer " || vals[0].Value != "" {
		t.Fatalf("unexpected secret binding: %+v", vals[0])
	}
	if vals[1].Name != "REGION" || vals[1].Value != "us-east-1" || vals[1].SecretID != "" || vals[1].Prefix != "" {
		t.Fatalf("unexpected non-secret binding: %+v", vals[1])
	}
}
