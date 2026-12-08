package modelmeta

import "testing"

func TestSameModel(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"anthropic/claude-sonnet-4.5", "claude-sonnet-4-5"},
		{"claude-opus-5-5-20260801", "claude-opus-5-5"},
		{"vertex/claude-opus-5-5@20260801", "claude-opus-5-5"},
		{"accounts/fireworks/models/deepseek-v4p1", "deepseek-v4-1"},
		{"deepseek-v4-1-flash-260910", "deepseek-v4-1-flash"},
		{"GPT-6 Sol", "gpt-6-sol"},
		{"gpt-4o-2024-08-06", "gpt-4o-2024-08-06"},
		{"deepseek/deepseek-chat:free", "deepseek-chat:free"},
	}
	for _, tc := range cases {
		if got := SameModel(tc.in); got != tc.want {
			t.Errorf("SameModel(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBundledCatalogLookup(t *testing.T) {
	provs, models := Stats()
	if provs < 50 || models < 500 {
		t.Fatalf("unexpected bundled catalog size: providers=%d models=%d", provs, models)
	}

	m, ok := Lookup("anthropic", "claude-opus-5")
	if !ok {
		t.Fatal("expected claude-opus-5 in bundled catalog")
	}
	if m.ContextTokens <= 0 || !m.HasPrice || m.InputPerMTok == "" || m.OutputPerMTok == "" {
		t.Fatalf("expected context and price for claude-opus-5, got %+v", m)
	}

	// Cross-vendor / dotted spelling / snapshot date lookup via SameModel.
	m2, ok := Lookup("openai_compatible", "anthropic/claude-opus-5-20260724")
	if !ok || !m2.HasPrice {
		t.Fatalf("expected SameModel lookup for prefixed+dated model, got ok=%v meta=%+v", ok, m2)
	}

	// Unknown model returns false cleanly without error.
	if _, ok := Lookup("openai", "totally-nonexistent-model-xyz-9999"); ok {
		t.Fatal("expected unknown model to return false")
	}
}
