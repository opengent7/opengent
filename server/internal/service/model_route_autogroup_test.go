package service

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestBuildAutoGroupCandidates(t *testing.T) {
	entries := []sqlc.ListEnabledCatalogEntriesForAutoGroupsRow{
		{
			ProviderID:       "mgw_anth",
			BackendModel:     "claude-opus-5.5",
			ModelSlug:        "claude-opus-5.5",
			DisplayName:      "Claude Opus 5.5",
			Protocols:        []string{"anthropic"},
			ProviderKind:     domain.GatewayKindNative,
			UpstreamProvider: domain.UpstreamAnthropic,
			AnthropicBaseUrl: "https://api.anthropic.com",
		},
		{
			ProviderID:       "mgw_relay",
			BackendModel:     "anthropic/claude-opus-5-5-20260801",
			ModelSlug:        "claude-opus-5-5",
			DisplayName:      "Claude Opus 5.5 Relay",
			Protocols:        []string{"chat", "anthropic"},
			ProviderKind:     domain.GatewayKindNative,
			UpstreamProvider: domain.UpstreamOpenAICompatible,
			ChatBaseUrl:      "https://relay.example.com/v1",
			AnthropicBaseUrl: "https://relay.example.com",
		},
		{
			ProviderID:       "mgw_oai",
			BackendModel:     "gpt-5-codex",
			ModelSlug:        "gpt-5-codex",
			DisplayName:      "GPT-5 Codex",
			Protocols:        []string{"responses", "chat"},
			ProviderKind:     domain.GatewayKindNative,
			UpstreamProvider: domain.UpstreamOpenAI,
			ResponsesBaseUrl: "https://api.openai.com/v1",
			ChatBaseUrl:      "https://api.openai.com/v1",
		},
	}

	cands := buildAutoGroupCandidates(entries)
	opus, ok := cands["claude-opus-5-5"]
	if !ok {
		t.Fatalf("expected claude-opus-5-5 candidate, got keys: %v", cands)
	}
	if len(opus.providerIDs) != 2 || len(opus.members) != 2 {
		t.Fatalf("expected 2 merged providers/members for claude-opus-5-5, got %d/%d", len(opus.providerIDs), len(opus.members))
	}
	for _, m := range opus.members {
		if m.Protocol != domain.GatewayProtocolAnthropic {
			t.Fatalf("expected anthropic protocol preference for claude model, got %q", m.Protocol)
		}
	}

	codex, ok := cands["gpt-5-codex"]
	if !ok || len(codex.members) != 1 || codex.members[0].Protocol != domain.GatewayProtocolResponses {
		t.Fatalf("expected gpt-5-codex with responses protocol, got %+v", codex)
	}
}

func TestIntersectAllowedProjects(t *testing.T) {
	if out, conflict := intersectAllowedProjects(nil, []string{"prj_2", "prj_1"}); conflict || len(out) != 2 || out[0] != "prj_1" || out[1] != "prj_2" {
		t.Fatalf("all ∩ [prj_2,prj_1] = (%v, %v), want sorted", out, conflict)
	}
	if out, conflict := intersectAllowedProjects([]string{"prj_1", "prj_2"}, []string{"prj_2", "prj_3"}); conflict || len(out) != 1 || out[0] != "prj_2" {
		t.Fatalf("[1,2] ∩ [2,3] = (%v, %v)", out, conflict)
	}
	if _, conflict := intersectAllowedProjects([]string{"prj_1"}, []string{"prj_2"}); !conflict {
		t.Fatal("expected disjoint project sets to conflict")
	}
}

func TestUniqueAutoGroupNameCollisions(t *testing.T) {
	used := map[string]bool{
		"claude sonnet":        true,
		"claude sonnet (auto)": true,
		"claude-sonnet-auto":   true,
		"claude-sonnet-auto-2": true,
	}
	got := uniqueAutoGroupName("Claude Sonnet", "claude-sonnet", used)
	if got != "claude-sonnet-auto-3" {
		t.Fatalf("uniqueAutoGroupName = %q, want %q", got, "claude-sonnet-auto-3")
	}
}
