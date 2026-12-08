package service

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/capability/magpiemarket"
)

func TestMarketplaceCursorRoundTrip(t *testing.T) {
	id := "skill:anthropics/skills/frontend-design"
	tok := encodeMarketplaceCursor(id)
	got, err := decodeMarketplaceCursor(tok)
	if err != nil || got != id {
		t.Fatalf("cursor roundtrip = (%q, %v), want %q", got, err, id)
	}
	if _, err := decodeMarketplaceCursor("not-valid-base64!!!"); err == nil {
		t.Fatal("expected malformed base64 cursor to fail")
	}
	if _, err := decodeMarketplaceCursor("YWJj"); err == nil {
		t.Fatal("expected cursor without mp1: prefix to fail")
	}
}

func TestBuildMarketplaceMCPValuesSecurityAndDefaults(t *testing.T) {
	specs := []magpiemarket.ParamSpec{
		{Name: "Authorization", Required: true, Secret: true, Prefix: "Bearer "},
		{Name: "OPTIONAL_SECRET", Required: false, Secret: true},
		{Name: "REGION", Required: false, Secret: false, Default: "us-east-1"},
		{Name: "EMPTY_OPT", Required: false, Secret: false},
	}

	// Secret param passed as literal value must be rejected.
	if _, err := buildMarketplaceMCPValues(specs, []MarketplaceBindingInput{
		{Name: "Authorization", Value: "plaintext-token"},
	}, true); err == nil {
		t.Fatal("expected literal value for secret param to be rejected")
	}

	// Missing required secret_id must be rejected.
	if _, err := buildMarketplaceMCPValues(specs, nil, true); err == nil {
		t.Fatal("expected missing required secret param to be rejected")
	}

	// Valid binding: secret_id carries prefix, optional empty omitted, non-secret default applied without prefix.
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
