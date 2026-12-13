package service

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

func TestFilterInstanceGatewayRoutesForEvalArm(t *testing.T) {
	routes := instanceGatewayRoutes{
		Models: map[string][]adapter.Model{
			"chat": {
				{Slug: "model-a", Name: "Arm A"},
				{Slug: "model-b", Name: "Arm B"},
			},
			"anthropic": {
				{Slug: "model-a", Name: "Arm A"},
				{Slug: "model-b", Name: "Arm B"},
			},
		},
		RouteGroupIDs: []string{"mrg_a", "mrg_b"},
		RouteGroupBySlug: map[string]string{
			"model-a": "mrg_a",
			"model-b": "mrg_b",
		},
	}

	got := filterInstanceGatewayRoutesForEvalArm(routes, "mrg_a", "model-a")
	if len(got.RouteGroupIDs) != 1 || got.RouteGroupIDs[0] != "mrg_a" {
		t.Fatalf("expected strictly mrg_a, got %v", got.RouteGroupIDs)
	}
	for _, proto := range []string{"chat", "anthropic"} {
		if len(got.Models[proto]) != 1 || got.Models[proto][0].Slug != "model-a" {
			t.Fatalf("proto %s: expected only model-a, got %+v", proto, got.Models[proto])
		}
	}
	if _, leaked := got.RouteGroupBySlug["model-b"]; leaked {
		t.Fatalf("model-b must be filtered out of Arm A sandbox routes")
	}
}
