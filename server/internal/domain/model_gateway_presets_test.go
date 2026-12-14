package domain

import (
	"net/url"
	"strings"
	"testing"
)

func TestGatewayPresetsCatalogValid(t *testing.T) {
	presets := GatewayPresets()
	if len(presets) < 15 {
		t.Fatalf("expected curated preset catalog, got only %d entries", len(presets))
	}

	seenIDs := map[string]bool{}
	forbiddenQueryKeys := []string{"aff", "utm_source", "utm_medium", "utm_campaign", "ref", "invite"}

	checkPublicHTTPSURL := func(t *testing.T, label, raw string) {
		t.Helper()
		if raw == "" {
			return
		}
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("%s invalid URL %q: %v", label, raw, err)
		}
		if u.Scheme != "https" || u.Host == "" {
			t.Fatalf("%s must be https with host, got %q", label, raw)
		}
		if _, err := NormalizeGatewayURL("https://" + u.Host); err != nil {
			t.Fatalf("%s host fails NormalizeGatewayURL (%q): %v", label, raw, err)
		}
		for k := range u.Query() {
			lk := strings.ToLower(k)
			for _, bad := range forbiddenQueryKeys {
				if lk == bad {
					t.Fatalf("%s must not carry affiliate/tracking query %q in %q", label, k, raw)
				}
			}
		}
		if strings.Contains(strings.ToLower(u.Path), "/invite/") {
			t.Fatalf("%s must not use an invite URL: %q", label, raw)
		}
	}

	validateSpec := func(t *testing.T, label string, p GatewayPreset, chat, resp, anth, gem, modelsURL, authHdr string) {
		t.Helper()
		spec := GatewayProviderSpec{
			PluginKey:        GatewayPluginOpenGent,
			Name:             p.Name,
			UpstreamProvider: p.UpstreamProvider,
			UpstreamConfig:   p.UpstreamConfig,
			BaseAPI:          p.BaseAPI,
			ChatBaseURL:      chat,
			ResponsesBaseURL: resp,
			AnthropicBaseURL: anth,
			GeminiBaseURL:    gem,
			ModelsURL:        modelsURL,
			AuthHeader:       authHdr,
		}
		if _, _, err := spec.Normalize(); err != nil {
			t.Fatalf("%s failed GatewayProviderSpec.Normalize(): %v", label, err)
		}
		for _, ep := range []struct {
			name, val string
		}{
			{"chat", chat}, {"responses", resp}, {"anthropic", anth}, {"gemini", gem}, {"models_url", modelsURL},
		} {
			if ep.val == "" {
				continue
			}
			checkPublicHTTPSURL(t, label+"."+ep.name, ep.val)
		}
		if chat == "" && resp == "" && anth == "" && gem == "" && !IsSubscriptionUpstreamProvider(p.UpstreamProvider) {
			t.Fatalf("%s must define at least one protocol base URL", label)
		}
	}

	validateModels := func(t *testing.T, label string, models []string) {
		t.Helper()
		seen := map[string]bool{}
		for _, m := range models {
			norm, err := NormalizeBackendModel(m)
			if err != nil {
				t.Fatalf("%s invalid recommended model %q: %v", label, m, err)
			}
			if norm != m {
				t.Fatalf("%s recommended model %q not normalized (%q)", label, m, norm)
			}
			if seen[m] {
				t.Fatalf("%s duplicate recommended model %q", label, m)
			}
			seen[m] = true
		}
	}

	for _, p := range presets {
		if p.ID == "" || seenIDs[p.ID] {
			t.Fatalf("duplicate or empty preset id %q", p.ID)
		}
		seenIDs[p.ID] = true
		if p.Category != PresetCategoryVendor && p.Category != PresetCategoryRelay && p.Category != PresetCategorySubscription {
			t.Fatalf("preset %s invalid category %q", p.ID, p.Category)
		}
		if p.RegionLabel != "" && p.RegionLabel != PresetRegionLabelRegion && p.RegionLabel != PresetRegionLabelPlan {
			t.Fatalf("preset %s invalid region_label %q", p.ID, p.RegionLabel)
		}
		checkPublicHTTPSURL(t, p.ID+".website", p.WebsiteURL)
		checkPublicHTTPSURL(t, p.ID+".keys", p.KeysURL)
		validateSpec(t, p.ID, p, p.ChatBaseURL, p.ResponsesBaseURL, p.AnthropicBaseURL, p.GeminiBaseURL, p.ModelsURL, p.AuthHeader)
		validateModels(t, p.ID, p.RecommendedModels)

		seenReg := map[string]bool{}
		for _, r := range p.Regions {
			if r.ID == "" || r.Name == "" || seenReg[r.ID] {
				t.Fatalf("preset %s invalid/duplicate region %+v", p.ID, r)
			}
			seenReg[r.ID] = true
			checkPublicHTTPSURL(t, p.ID+"."+r.ID+".website", r.WebsiteURL)
			checkPublicHTTPSURL(t, p.ID+"."+r.ID+".keys", r.KeysURL)
			validateSpec(t, p.ID+"."+r.ID, p, r.ChatBaseURL, r.ResponsesBaseURL, r.AnthropicBaseURL, r.GeminiBaseURL, r.ModelsURL, r.AuthHeader)
			validateModels(t, p.ID+"."+r.ID, r.RecommendedModels)
		}
		if len(p.Regions) > 0 {
			first := p.Regions[0]
			if first.ChatBaseURL != p.ChatBaseURL || first.ResponsesBaseURL != p.ResponsesBaseURL ||
				first.AnthropicBaseURL != p.AnthropicBaseURL || first.GeminiBaseURL != p.GeminiBaseURL || first.FetchModels != p.FetchModels {
				t.Fatalf("preset %s default endpoints must match first region %q", p.ID, first.ID)
			}
		}
	}
}

func TestGatewayPresetsDefensiveCopy(t *testing.T) {
	first := GatewayPresets()
	first[0].Name = "mutated"
	for i := range first {
		if len(first[i].Regions) > 0 {
			first[i].Regions[0].Name = "mutated"
		}
		if len(first[i].RecommendedModels) > 0 {
			first[i].RecommendedModels[0] = "mutated"
		}
	}
	second := GatewayPresets()
	if second[0].Name == "mutated" {
		t.Fatal("GatewayPresets returned shared top-level slice")
	}
	for i := range second {
		if len(second[i].Regions) > 0 && second[i].Regions[0].Name == "mutated" {
			t.Fatalf("preset %s returned shared Regions slice", second[i].ID)
		}
		if len(second[i].RecommendedModels) > 0 && second[i].RecommendedModels[0] == "mutated" {
			t.Fatalf("preset %s returned shared RecommendedModels slice", second[i].ID)
		}
	}
}

func TestBaiduQianfanPlanModelsSeparated(t *testing.T) {
	var qf *GatewayPreset
	for _, p := range GatewayPresets() {
		if p.ID == "baidu-qianfan" {
			cp := p
			qf = &cp
			break
		}
	}
	if qf == nil {
		t.Fatal("baidu-qianfan preset not found")
	}
	enterpriseOnly := []string{"deepseek-v4-flash", "deepseek-v3.2", "glm-5"}
	contains := func(list []string, target string) bool {
		for _, m := range list {
			if m == target {
				return true
			}
		}
		return false
	}
	for _, m := range enterpriseOnly {
		if contains(qf.RecommendedModels, m) {
			t.Fatalf("baidu-qianfan default (personal) recommended_models must not contain enterprise-only model %q", m)
		}
	}
	var sawPersonal, sawTeam bool
	for _, r := range qf.Regions {
		switch r.ID {
		case "personal":
			sawPersonal = true
			for _, m := range enterpriseOnly {
				if contains(r.RecommendedModels, m) {
					t.Fatalf("baidu-qianfan personal region must not contain enterprise-only model %q", m)
				}
			}
		case "team":
			sawTeam = true
			for _, m := range enterpriseOnly {
				if !contains(r.RecommendedModels, m) {
					t.Fatalf("baidu-qianfan enterprise (team) region missing expected model %q", m)
				}
			}
		}
	}
	if !sawPersonal || !sawTeam {
		t.Fatalf("expected personal and team regions, got personal=%v team=%v", sawPersonal, sawTeam)
	}
}
