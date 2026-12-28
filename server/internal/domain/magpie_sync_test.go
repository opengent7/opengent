package domain

import (
	"slices"
	"testing"
)

func TestMagpieSyncPresetsAndPluginOptions(t *testing.T) {
	presets := GatewayPresets()
	byID := map[string]GatewayPreset{}
	for _, p := range presets {
		byID[p.ID] = p
	}
	if p, ok := byID["perplexity"]; !ok || p.ChatBaseURL == "" || p.AnthropicBaseURL == "" {
		t.Fatalf("missing or incomplete perplexity preset: %+v", p)
	}
	if p, ok := byID["packyapi"]; !ok || p.ChatBaseURL == "" || p.ResponsesBaseURL == "" || p.AnthropicBaseURL == "" {
		t.Fatalf("missing or incomplete packyapi preset: %+v", p)
	}
	ms := byID["modelscope"]
	if len(ms.Regions) < 2 || ms.Regions[0].ID != "cn" || ms.Regions[1].ID != "intl" {
		t.Fatalf("expected modelscope cn/intl regions, got %+v", ms.Regions)
	}
	qwen := byID["qwen"]
	foundBailianResp := false
	for _, r := range qwen.Regions {
		if r.ID == "bailian-plan" && r.ResponsesBaseURL != "" {
			foundBailianResp = true
		}
	}
	if !foundBailianResp {
		t.Fatal("expected bailian-plan region to include ResponsesBaseURL")
	}
	if !slices.Contains(byID["aws-bedrock"].RecommendedModels, "global.anthropic.claude-opus-5-6") {
		t.Fatal("expected aws-bedrock recommended models to include global.anthropic.claude-opus-5-6")
	}
	if !slices.Contains(byID["google-vertex"].RecommendedModels, "gemini-helium") {
		t.Fatal("expected google-vertex recommended models to include gemini-helium")
	}
	if !slices.Contains(volcenginePlanModels, "deepseek-v4.1-flash-1214") || !slices.Contains(volcenginePlanModels, "doubao-seed-2.2-turbo") {
		t.Fatal("expected updated volcenginePlanModels")
	}
	if !optKeyRE.MatchString("useExtendedContext") {
		t.Fatal("expected optKeyRE to accept uppercase letters in plugin option keys")
	}
}
