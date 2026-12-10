package domain

import (
	"errors"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func TestModelGatewayPolicySpecValidation(t *testing.T) {
	prjID := ids.New(ids.Project)
	rgID := ids.New(ids.ModelRouteGroup)
	provID := ids.New(ids.ModelGatewayProvider)
	cap4096 := 4096
	bytes10K := int64(10240)
	minChars := 100
	maxChars := 2000

	valid := ModelGatewayPolicySpec{
		Name:        "  Cap Nightly Output  ",
		Description: "Limit runaway generation overnight",
		Enabled:     true,
		Priority:    50,
		Mode:        PolicyModeEnforce,
		Conditions: ModelGatewayPolicyConditions{
			CallerKinds:     []string{LLMCallerInstance, LLMCallerInstance},
			ProjectIDs:      []string{prjID, prjID},
			RouteGroupIDs:   []string{rgID},
			ModelSlugs:      []string{"claude-*", "gpt-4o", "claude-*"},
			Protocols:       []string{GatewayProtocolAnthropic, GatewayProtocolChat},
			RequestBytesGT:  &bytes10K,
			TimeWindowUTC:   &PolicyTimeWindowUTC{StartHour: 22, EndHour: 6},
			MinMessageChars: &minChars,
			MaxMessageChars: &maxChars,
		},
		Actions: ModelGatewayPolicyActions{
			CapMaxTokens:        &cap4096,
			SetReasoningEffort:  "MEDIUM",
			PreferProviderIDs:   []string{provID, provID},
			RequirePIIRedaction: true,
		},
	}

	got, err := valid.NormalizeAndValidate()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Name != "Cap Nightly Output" || got.Actions.SetReasoningEffort != "medium" {
		t.Fatalf("unexpected normalization: %+v", got)
	}
	if len(got.Conditions.CallerKinds) != 1 || len(got.Conditions.ProjectIDs) != 1 || len(got.Conditions.ModelSlugs) != 2 || len(got.Actions.PreferProviderIDs) != 1 {
		t.Fatalf("expected deduplicated slices: %+v", got)
	}
	if !got.Conditions.RequiresContentInspection() {
		t.Fatal("expected RequiresContentInspection=true")
	}

	neg := -1
	zero := 0
	tooHigh := MaxPolicyCapTokens + 1
	badCases := []struct {
		name string
		edit func(*ModelGatewayPolicySpec)
	}{
		{"empty name", func(s *ModelGatewayPolicySpec) { s.Name = "   " }},
		{"control char in name", func(s *ModelGatewayPolicySpec) { s.Name = "bad\nname" }},
		{"negative priority", func(s *ModelGatewayPolicySpec) { s.Priority = -1 }},
		{"priority above max", func(s *ModelGatewayPolicySpec) { s.Priority = MaxModelGatewayPolicyPriority + 1 }},
		{"empty mode", func(s *ModelGatewayPolicySpec) { s.Mode = "" }},
		{"invalid mode", func(s *ModelGatewayPolicySpec) { s.Mode = "log" }},
		{"invalid caller kind", func(s *ModelGatewayPolicySpec) { s.Conditions.CallerKinds = []string{"other"} }},
		{"invalid project id", func(s *ModelGatewayPolicySpec) { s.Conditions.ProjectIDs = []string{"bad_id"} }},
		{"invalid route group id", func(s *ModelGatewayPolicySpec) { s.Conditions.RouteGroupIDs = []string{prjID} }},
		{"bare wildcard model slug", func(s *ModelGatewayPolicySpec) { s.Conditions.ModelSlugs = []string{"*"} }},
		{"internal wildcard model slug", func(s *ModelGatewayPolicySpec) { s.Conditions.ModelSlugs = []string{"claude-*-sonnet"} }},
		{"invalid protocol", func(s *ModelGatewayPolicySpec) { s.Conditions.Protocols = []string{"unknown_proto"} }},
		{"negative request bytes", func(s *ModelGatewayPolicySpec) {
			s.Conditions.RequestBytesGT = &bytes10K
			n := int64(-5)
			s.Conditions.RequestBytesGT = &n
		}},
		{"equal time window hours", func(s *ModelGatewayPolicySpec) {
			s.Conditions.TimeWindowUTC = &PolicyTimeWindowUTC{StartHour: 8, EndHour: 8}
		}},
		{"out of range time window", func(s *ModelGatewayPolicySpec) {
			s.Conditions.TimeWindowUTC = &PolicyTimeWindowUTC{StartHour: 0, EndHour: 24}
		}},
		{"min > max message chars", func(s *ModelGatewayPolicySpec) {
			hi := 500
			lo := 100
			s.Conditions.MinMessageChars = &hi
			s.Conditions.MaxMessageChars = &lo
		}},
		{"negative min message chars", func(s *ModelGatewayPolicySpec) { s.Conditions.MinMessageChars = &neg }},
		{"no actions", func(s *ModelGatewayPolicySpec) { s.Actions = ModelGatewayPolicyActions{} }},
		{"deny combined with cap", func(s *ModelGatewayPolicySpec) {
			s.Actions = ModelGatewayPolicyActions{Deny: true, CapMaxTokens: &cap4096}
		}},
		{"cap zero", func(s *ModelGatewayPolicySpec) { s.Actions = ModelGatewayPolicyActions{CapMaxTokens: &zero} }},
		{"cap too high", func(s *ModelGatewayPolicySpec) { s.Actions = ModelGatewayPolicyActions{CapMaxTokens: &tooHigh} }},
		{"invalid effort", func(s *ModelGatewayPolicySpec) { s.Actions = ModelGatewayPolicyActions{SetReasoningEffort: "ultra"} }},
		{"invalid prefer provider", func(s *ModelGatewayPolicySpec) {
			s.Actions = ModelGatewayPolicyActions{PreferProviderIDs: []string{prjID}}
		}},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			s := valid
			tc.edit(&s)
			if _, err := s.NormalizeAndValidate(); !errors.Is(err, ErrInvalidModelGatewayPolicy) {
				t.Fatalf("got %v, want ErrInvalidModelGatewayPolicy", err)
			}
		})
	}
}

func TestPolicyTimeWindowAndModelMatch(t *testing.T) {
	day := PolicyTimeWindowUTC{StartHour: 9, EndHour: 17}
	if !day.ContainsUTC(time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)) {
		t.Fatal("09:00 should be inside [9, 17)")
	}
	if day.ContainsUTC(time.Date(2026, 12, 7, 17, 0, 0, 0, time.UTC)) {
		t.Fatal("17:00 should be outside [9, 17)")
	}

	night := PolicyTimeWindowUTC{StartHour: 22, EndHour: 6}
	for _, h := range []int{22, 23, 0, 5} {
		if !night.ContainsUTC(time.Date(2026, 12, 7, h, 30, 0, 0, time.UTC)) {
			t.Fatalf("hour %d should be inside [22, 6)", h)
		}
	}
	for _, h := range []int{6, 12, 21} {
		if night.ContainsUTC(time.Date(2026, 12, 7, h, 0, 0, 0, time.UTC)) {
			t.Fatalf("hour %d should be outside [22, 6)", h)
		}
	}

	if !MatchPolicyModelPattern("claude-*", "claude-sonnet-4-5") || MatchPolicyModelPattern("claude-*", "gpt-4o") {
		t.Fatal("prefix match failed")
	}
	if !MatchPolicyModelPattern("gpt-4o", "gpt-4o") || MatchPolicyModelPattern("gpt-4o", "gpt-4o-mini") {
		t.Fatal("exact match failed")
	}
}
