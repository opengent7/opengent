package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizeBaseURL(t *testing.T) {
	for in, want := range map[string]string{
		"":                                 "",
		"https://llm.example.com/v1/":      "https://llm.example.com/v1",
		" http://10.0.0.1:8000/anthropic ": "http://10.0.0.1:8000/anthropic",
	} {
		if got, err := NormalizeBaseURL(in); err != nil || got != want {
			t.Errorf("%q: got %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"llm.example.com", "ftp://x", "https://", "https://a/?k=v", "https://user:pw@a/", "https://a/#x"} {
		if _, err := NormalizeBaseURL(bad); !errors.Is(err, ErrInvalidBaseURL) {
			t.Errorf("%q must be rejected", bad)
		}
	}
}

func TestNormalizeProviderModels(t *testing.T) {
	got, err := NormalizeProviderModels([]ProviderModel{{Slug: " glm-5 ", Name: " GLM "}, {Slug: "b"}})
	if err != nil || got[0].Slug != "glm-5" || got[0].Name != "GLM" || len(got) != 2 {
		t.Fatalf("got %v %v", got, err)
	}
	many := make([]ProviderModel, MaxProviderModels+1)
	for i := range many {
		many[i].Slug = strings.Repeat("m", i+1)
	}
	for name, models := range map[string][]ProviderModel{
		"empty":     nil,
		"too many":  many,
		"blank":     {{Slug: " "}},
		"spaces":    {{Slug: "a b"}},
		"quote":     {{Slug: `a"b`}},
		"duplicate": {{Slug: "a"}, {Slug: "a "}},
		"long name": {{Slug: "a", Name: strings.Repeat("n", 129)}},
	} {
		if _, err := NormalizeProviderModels(models); !errors.Is(err, ErrInvalidProviderModel) {
			t.Errorf("%s must be rejected: %v", name, err)
		}
	}
}

func TestValidateAPIKeyAndType(t *testing.T) {
	if ValidateAPIKey("sk-abc") != nil || ValidateAPIKey("") == nil || ValidateAPIKey("a b") == nil || ValidateAPIKey("a\nb") == nil {
		t.Fatal("api key validation")
	}
	if ValidateModelProviderType("openai") != nil || ValidateModelProviderType("anthropic") != nil || ValidateModelProviderType("gemini") == nil {
		t.Fatal("type validation")
	}
}
