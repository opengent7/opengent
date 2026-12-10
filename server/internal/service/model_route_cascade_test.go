package service

import (
	"slices"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestReplaceExactString(t *testing.T) {
	got, changed := replaceExactString([]string{"old-slug", "old-slug-*", "other"}, "old-slug", "new-slug")
	if !changed {
		t.Fatal("expected changed=true")
	}
	want := []string{"new-slug", "old-slug-*", "other"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	// Dedup when newSlug is already present.
	got, changed = replaceExactString([]string{"old-slug", "new-slug"}, "old-slug", "new-slug")
	if !changed || !slices.Equal(got, []string{"new-slug"}) {
		t.Fatalf("expected deduped [new-slug], got %v (changed=%v)", got, changed)
	}

	// Untouched when no exact match exists.
	got, changed = replaceExactString([]string{"old-slug-*", "other"}, "old-slug", "new-slug")
	if changed || !slices.Equal(got, []string{"old-slug-*", "other"}) {
		t.Fatalf("expected unchanged, got %v (changed=%v)", got, changed)
	}
}

func TestPickUniqueSupportedProtocol(t *testing.T) {
	p := sqlc.ModelGatewayProvider{
		ProviderKind:     domain.GatewayKindNative,
		ChatBaseUrl:      "https://api.example.com/v1",
		AnthropicBaseUrl: "https://api.example.com",
	}
	en := true
	members := []domain.RouteMember{
		{ProviderID: "mgw_1", BackendModel: "m1", Protocol: domain.GatewayProtocolResponses, Enabled: &en},
		{ProviderID: "mgw_1", BackendModel: "m1", Protocol: domain.GatewayProtocolChat, Enabled: &en},
	}

	// Chat is already taken by members[1], so pickUniqueSupportedProtocol skips chat and selects anthropic.
	if got := pickUniqueSupportedProtocol(p, []string{"chat", "anthropic"}, members, 0, members[0]); got != "anthropic" {
		t.Fatalf("got %q, want anthropic", got)
	}
	// When only chat is allowed and already taken by members[1], returns empty so caller disables instead of creating a duplicate.
	if got := pickUniqueSupportedProtocol(p, []string{"chat"}, members, 0, members[0]); got != "" {
		t.Fatalf("got %q, want empty", got)
	}
}

func TestIsActiveManualPick(t *testing.T) {
	enTrue, enFalse := true, false
	members := []domain.RouteMember{
		{ID: "m0", Enabled: &enFalse},
		{ID: "m1", Enabled: &enTrue},
		{ID: "m2", Enabled: &enTrue},
	}
	if isActiveManualPick(domain.RouteStrategyOrder, "m1", members, 1) {
		t.Fatal("non-manual strategy should return false")
	}
	if !isActiveManualPick(domain.RouteStrategyManual, "m2", members, 2) {
		t.Fatal("explicit manual_member_ref should match idx 2")
	}
	if isActiveManualPick(domain.RouteStrategyManual, "m2", members, 1) {
		t.Fatal("explicit manual_member_ref should not match idx 1")
	}
	// Implicit manual pick falls back to first enabled member (idx 1).
	if !isActiveManualPick(domain.RouteStrategyManual, "", members, 1) {
		t.Fatal("implicit manual pick should match first enabled member idx 1")
	}
	if isActiveManualPick(domain.RouteStrategyManual, "", members, 2) {
		t.Fatal("implicit manual pick should not match second enabled member idx 2")
	}
}
