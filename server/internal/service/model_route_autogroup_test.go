package service

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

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

func TestBuildAutoGroupCandidatesModelAlias(t *testing.T) {
	entries := []sqlc.ListEnabledCatalogEntriesForAutoGroupsRow{
		{
			ProviderID:       "mgw_a",
			BackendModel:     "deepseek-v4-1-flash-1017",
			ModelSlug:        "deepseek-flash",
			DisplayName:      "DeepSeek V4.1 Flash 1017",
			Protocols:        []string{"chat"},
			ProviderKind:     domain.GatewayKindNative,
			UpstreamProvider: domain.UpstreamOpenAICompatible,
			ChatBaseUrl:      "https://a.example.com/v1",
		},
		{
			ProviderID:       "mgw_b",
			BackendModel:     "ds-flash-v4",
			ModelSlug:        "deepseek-flash",
			DisplayName:      "DS Flash V4",
			Protocols:        []string{"chat"},
			ProviderKind:     domain.GatewayKindNative,
			UpstreamProvider: domain.UpstreamOpenAICompatible,
			ChatBaseUrl:      "https://b.example.com/v1",
		},
	}

	cands := buildAutoGroupCandidates(entries)
	aliasCand, ok := cands["deepseek-flash"]
	if !ok {
		t.Fatalf("expected deepseek-flash alias candidate, got keys: %v", cands)
	}
	if _, leaked := cands["deepseek-v4-1-flash-1017"]; leaked {
		t.Fatalf("aliased model should group under alias key, not backend model key")
	}
	if aliasCand.displayName != "deepseek-flash" {
		t.Fatalf("alias displayName = %q, want %q", aliasCand.displayName, "deepseek-flash")
	}
	if len(aliasCand.members) != 2 {
		t.Fatalf("expected 2 merged members under alias deepseek-flash, got %d", len(aliasCand.members))
	}
	if aliasCand.members[0].ProviderID != "mgw_a" || aliasCand.members[0].BackendModel != "deepseek-v4-1-flash-1017" {
		t.Fatalf("member 0 = %+v, want mgw_a/deepseek-v4-1-flash-1017", aliasCand.members[0])
	}
	if aliasCand.members[1].ProviderID != "mgw_b" || aliasCand.members[1].BackendModel != "ds-flash-v4" {
		t.Fatalf("member 1 = %+v, want mgw_b/ds-flash-v4", aliasCand.members[1])
	}
}

func TestManualRouteGroupCanonicalDedup(t *testing.T) {
	groups := []sqlc.ModelRouteGroup{
		{
			ID:          "mrg_manual_dot",
			Name:        "DeepSeek V4.1",
			ModelSlug:   "deepseek-v4.1-flash-1017",
			ManagedMode: domain.RouteGroupManagedManual,
		},
		{
			ID:          "mrg_manual_gpt",
			Name:        "GPT-6.2 Sol",
			ModelSlug:   "gpt-6.2-sol",
			ManagedMode: domain.RouteGroupManagedManual,
		},
		{
			ID:           "mrg_existing_auto",
			Name:         "GPT-6.2 Sol (Auto)",
			ModelSlug:    "gpt-6-2-sol",
			ManagedMode:  domain.RouteGroupManagedAuto,
			AutoModelKey: "gpt-6-2-sol",
		},
	}

	idx := indexExistingRouteGroupsForAuto(groups)
	cases := []struct {
		name   string
		key    string
		wantID string
		wantOK bool
	}{
		{name: "matches dotted manual slug via canonical key when no auto exists", key: "deepseek-v4-1-flash-1017", wantID: "mrg_manual_dot", wantOK: true},
		{name: "matches exact manual slug", key: "deepseek-v4.1-flash-1017", wantID: "mrg_manual_dot", wantOK: true},
		{name: "preserves already-existing auto group even if dotted manual slug exists", key: "gpt-6-2-sol", wantOK: false},
		{name: "allows unrelated model key", key: "glm-5-3-flash", wantOK: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, hasExisting := idx.autoByKey[tc.key]
			got, ok := idx.matchManualGroup(tc.key, hasExisting)
			if ok != tc.wantOK || got.ID != tc.wantID {
				t.Fatalf("matchManualGroup(%q, hasExisting=%v) = (%q, %v), want (%q, %v)", tc.key, hasExisting, got.ID, ok, tc.wantID, tc.wantOK)
			}
		})
	}
}

func TestPlanManualGroupAppend(t *testing.T) {
	en := true
	dis := false
	colab := domain.RouteMember{ID: "mrm_colab", ProviderID: "mgw_colab", BackendModel: "qwen4-35b-a3b", Protocol: "chat", Priority: 0, Weight: 2, Enabled: &en}
	adaption := autoGroupCandidateMember{
		member:          domain.RouteMember{ProviderID: "mgw_adapt", BackendModel: "qwen4-35b-a3b", Protocol: "chat"},
		allowedProjects: nil,
	}
	narrowScope := autoGroupCandidateMember{
		member:          domain.RouteMember{ProviderID: "mgw_narrow", BackendModel: "qwen4-35b-a3b", Protocol: "chat"},
		allowedProjects: []string{"prj_only_1"},
	}

	t.Run("appends missing eligible provider to clean published manual group preserving existing members", func(t *testing.T) {
		g := sqlc.ModelRouteGroup{ID: "mrg_qwen", Status: domain.RouteGroupPublished, DraftVersion: 7, PublishedDraftVersion: pgtype.Int8{Int64: 7, Valid: true}}
		next, ok := planManualGroupAppend(g, []domain.RouteMember{colab}, []autoGroupCandidateMember{adaption, narrowScope})
		if !ok || len(next) != 2 {
			t.Fatalf("planManualGroupAppend = (%d members, %v), want (2, true)", len(next), ok)
		}
		if next[0].ID != "mrm_colab" || next[0].Weight != 2 {
			t.Fatalf("existing member mutated: %+v", next[0])
		}
		if next[1].ProviderID != "mgw_adapt" || next[1].Priority != 1 || !next[1].IsEnabled() {
			t.Fatalf("appended member = %+v", next[1])
		}
	})

	t.Run("skips when member already exists even if manually disabled", func(t *testing.T) {
		g := sqlc.ModelRouteGroup{ID: "mrg_qwen", Status: domain.RouteGroupPublished, DraftVersion: 7, PublishedDraftVersion: pgtype.Int8{Int64: 7, Valid: true}}
		disabledAdapt := domain.RouteMember{ID: "mrm_adapt", ProviderID: "mgw_adapt", BackendModel: "qwen4-35b-a3b", Protocol: "chat", Enabled: &dis}
		if _, ok := planManualGroupAppend(g, []domain.RouteMember{colab, disabledAdapt}, []autoGroupCandidateMember{adaption}); ok {
			t.Fatal("expected no append when provider+model already present in manual group")
		}
	})

	t.Run("skips dirty published manual group and non-empty disabled manual group", func(t *testing.T) {
		dirty := sqlc.ModelRouteGroup{ID: "mrg_dirty", Status: domain.RouteGroupPublished, DraftVersion: 8, PublishedDraftVersion: pgtype.Int8{Int64: 7, Valid: true}}
		if _, ok := planManualGroupAppend(dirty, []domain.RouteMember{colab}, []autoGroupCandidateMember{adaption}); ok {
			t.Fatal("expected dirty manual group to be skipped")
		}
		paused := sqlc.ModelRouteGroup{ID: "mrg_paused", Status: domain.RouteGroupDisabled, DraftVersion: 8, PublishedDraftVersion: pgtype.Int8{Int64: 7, Valid: true}}
		if _, ok := planManualGroupAppend(paused, []domain.RouteMember{colab}, []autoGroupCandidateMember{adaption}); ok {
			t.Fatal("expected non-empty disabled manual group to be skipped")
		}
	})

	t.Run("revives empty disabled manual group", func(t *testing.T) {
		emptyDisabled := sqlc.ModelRouteGroup{ID: "mrg_empty", Status: domain.RouteGroupDisabled, DraftVersion: 5, PublishedDraftVersion: pgtype.Int8{Int64: 4, Valid: true}}
		next, ok := planManualGroupAppend(emptyDisabled, nil, []autoGroupCandidateMember{adaption})
		if !ok || len(next) != 1 || next[0].ProviderID != "mgw_adapt" {
			t.Fatalf("expected empty disabled manual group to revive with mgw_adapt, got (%+v, %v)", next, ok)
		}
	})

	t.Run("assigns strictly higher priorities than existing sparse priorities", func(t *testing.T) {
		g := sqlc.ModelRouteGroup{ID: "mrg_sparse", Status: domain.RouteGroupPublished, DraftVersion: 3, PublishedDraftVersion: pgtype.Int8{Int64: 3, Valid: true}}
		existing := []domain.RouteMember{
			{ID: "mrm_0", ProviderID: "mgw_p0", BackendModel: "qwen4-35b-a3b", Protocol: "chat", Priority: 0, Weight: 1, Enabled: &en},
			{ID: "mrm_10", ProviderID: "mgw_p10", BackendModel: "qwen4-35b-a3b", Protocol: "chat", Priority: 10, Weight: 1, Enabled: &en},
		}
		second := autoGroupCandidateMember{
			member: domain.RouteMember{ProviderID: "mgw_extra", BackendModel: "qwen4-35b-a3b", Protocol: "chat"},
		}
		next, ok := planManualGroupAppend(g, existing, []autoGroupCandidateMember{adaption, second})
		if !ok || len(next) != 4 {
			t.Fatalf("planManualGroupAppend = (%d members, %v), want (4, true)", len(next), ok)
		}
		if next[0].Priority != 0 || next[1].Priority != 10 || next[2].Priority != 11 || next[3].Priority != 12 {
			t.Fatalf("priorities = [%d %d %d %d], want [0 10 11 12]", next[0].Priority, next[1].Priority, next[2].Priority, next[3].Priority)
		}
	})
}
