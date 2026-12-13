package service

import (
	"encoding/json"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestClassifyInstanceDelete(t *testing.T) {
	cases := []struct {
		name        string
		state       domain.InstanceState
		admin       bool
		force       bool
		graceHours  int64
		hasRecovery bool
		hasActiveOp bool
		wantOutcome DeletePreviewOutcome
		wantGrace   int64
	}{
		{
			name:        "running zero grace no recovery -> immediate purge",
			state:       domain.StateRunning,
			graceHours:  0,
			wantOutcome: DeleteOutcomeImmediatePurge,
			wantGrace:   0,
		},
		{
			name:        "running positive grace -> grace period",
			state:       domain.StateRunning,
			graceHours:  24,
			wantOutcome: DeleteOutcomeGracePeriod,
			wantGrace:   24,
		},
		{
			name:        "running zero grace with recovery -> recovery protected 24h",
			state:       domain.StateRunning,
			graceHours:  0,
			hasRecovery: true,
			wantOutcome: DeleteOutcomeRecoveryProtected,
			wantGrace:   24,
		},
		{
			name:        "delete_pending without force -> ineligible",
			state:       domain.StateDeletePending,
			admin:       true,
			force:       false,
			wantOutcome: DeleteOutcomeIneligible,
			wantGrace:   0,
		},
		{
			name:        "delete_pending force without recovery -> immediate purge",
			state:       domain.StateDeletePending,
			admin:       true,
			force:       true,
			wantOutcome: DeleteOutcomeImmediatePurge,
			wantGrace:   0,
		},
		{
			name:        "delete_pending force with active op -> ineligible",
			state:       domain.StateDeletePending,
			admin:       true,
			force:       true,
			hasActiveOp: true,
			wantOutcome: DeleteOutcomeIneligible,
			wantGrace:   0,
		},
		{
			name:        "delete_pending force with recovery and active op -> recovery blocked",
			state:       domain.StateDeletePending,
			admin:       true,
			force:       true,
			hasRecovery: true,
			hasActiveOp: true,
			wantOutcome: DeleteOutcomeRecoveryBlocked,
			wantGrace:   0,
		},
		{
			name:        "delete_pending force with recovery -> recovery blocked",
			state:       domain.StateDeletePending,
			admin:       true,
			force:       true,
			hasRecovery: true,
			wantOutcome: DeleteOutcomeRecoveryBlocked,
			wantGrace:   0,
		},
		{
			name:        "stopped positive grace with active op -> grace period via Complete",
			state:       domain.StateStopped,
			graceHours:  24,
			hasActiveOp: true,
			wantOutcome: DeleteOutcomeGracePeriod,
			wantGrace:   24,
		},
		{
			name:        "stopped zero grace with recovery and active op -> recovery protected via Complete",
			state:       domain.StateStopped,
			graceHours:  0,
			hasRecovery: true,
			hasActiveOp: true,
			wantOutcome: DeleteOutcomeRecoveryProtected,
			wantGrace:   24,
		},
		{
			name:        "stopped force without recovery and active op -> ineligible",
			state:       domain.StateStopped,
			admin:       true,
			force:       true,
			hasActiveOp: true,
			wantOutcome: DeleteOutcomeIneligible,
			wantGrace:   0,
		},
		{
			name:        "running positive grace with active op -> ineligible",
			state:       domain.StateRunning,
			graceHours:  24,
			hasActiveOp: true,
			wantOutcome: DeleteOutcomeIneligible,
			wantGrace:   0,
		},
		{
			name:        "archived -> immediate purge",
			state:       domain.StateArchived,
			admin:       true,
			graceHours:  72,
			wantOutcome: DeleteOutcomeImmediatePurge,
			wantGrace:   0,
		},
		{
			name:        "deleting -> ineligible",
			state:       domain.StateDeleting,
			admin:       true,
			wantOutcome: DeleteOutcomeIneligible,
			wantGrace:   0,
		},
		{
			name:        "force delete by non-admin -> ineligible",
			state:       domain.StateRunning,
			admin:       false,
			force:       true,
			graceHours:  24,
			wantOutcome: DeleteOutcomeIneligible,
			wantGrace:   0,
		},
		{
			name:        "force delete by admin bypasses grace",
			state:       domain.StateRunning,
			admin:       true,
			force:       true,
			graceHours:  24,
			wantOutcome: DeleteOutcomeImmediatePurge,
			wantGrace:   0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotOutcome, gotGrace := classifyInstanceDelete(tc.state, tc.admin, tc.force, tc.graceHours, tc.hasRecovery, tc.hasActiveOp)
			if gotOutcome != tc.wantOutcome || gotGrace != tc.wantGrace {
				t.Fatalf("classifyInstanceDelete() = (%q, %d), want (%q, %d)", gotOutcome, gotGrace, tc.wantOutcome, tc.wantGrace)
			}
		})
	}
}

func TestComputeProviderPolicyDeleteImpact(t *testing.T) {
	mustJSON := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	policies := []sqlc.ModelGatewayPolicy{
		{
			ID:      "mgpol_only",
			Name:    "Prefer Only P1",
			Enabled: true,
			Actions: mustJSON(domain.ModelGatewayPolicyActions{PreferProviderIDs: []string{"mgw_1"}}),
		},
		{
			ID:      "mgpol_multi",
			Name:    "Prefer P1 or P2",
			Enabled: true,
			Actions: mustJSON(domain.ModelGatewayPolicyActions{PreferProviderIDs: []string{"mgw_1", "mgw_2"}}),
		},
		{
			ID:      "mgpol_other_action",
			Name:    "Prefer P1 and PII",
			Enabled: true,
			Actions: mustJSON(domain.ModelGatewayPolicyActions{PreferProviderIDs: []string{"mgw_1"}, RequirePIIRedaction: true}),
		},
		{
			ID:      "mgpol_unrelated",
			Name:    "Prefer P2",
			Enabled: true,
			Actions: mustJSON(domain.ModelGatewayPolicyActions{PreferProviderIDs: []string{"mgw_2"}}),
		},
	}

	got := computeProviderPolicyDeleteImpact(policies, "mgw_1")
	if len(got) != 3 {
		t.Fatalf("affected policies = %d, want 3: %+v", len(got), got)
	}
	if got[0].ID != "mgpol_only" || !got[0].WillDisable {
		t.Fatalf("mgpol_only should be marked WillDisable=true: %+v", got[0])
	}
	if got[1].ID != "mgpol_multi" || got[1].WillDisable {
		t.Fatalf("mgpol_multi should remain enabled: %+v", got[1])
	}
	if got[2].ID != "mgpol_other_action" || got[2].WillDisable {
		t.Fatalf("mgpol_other_action should remain enabled: %+v", got[2])
	}
}

func TestComputeRouteGroupCascadePreview(t *testing.T) {
	mustJSON := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	policies := []sqlc.ModelGatewayPolicy{
		{
			ID:         "mgpol_single",
			Name:       "Single RG Policy",
			Enabled:    true,
			Conditions: mustJSON(domain.ModelGatewayPolicyConditions{RouteGroupIDs: []string{"mrg_1"}}),
		},
		{
			ID:         "mgpol_shared",
			Name:       "Shared RG Policy",
			Enabled:    true,
			Conditions: mustJSON(domain.ModelGatewayPolicyConditions{RouteGroupIDs: []string{"mrg_1", "mrg_2"}}),
		},
	}
	pols := computeRouteGroupPolicyDeleteImpact(policies, "mrg_1")
	if len(pols) != 2 || !pols[0].WillDisable || pols[1].WillDisable {
		t.Fatalf("unexpected policy impacts: %+v", pols)
	}

	keys := []sqlc.ModelVirtualKey{
		{ID: "mvk_fail_closed", RouteGroupIds: []string{"mrg_1"}},
		{ID: "mvk_updated", RouteGroupIds: []string{"mrg_1", "mrg_2"}},
		{ID: "mvk_other", RouteGroupIds: []string{"mrg_2"}},
	}
	updated, failClosed := computeRouteGroupVirtualKeyDeleteImpact(keys, "mrg_1")
	if updated != 1 || failClosed != 1 {
		t.Fatalf("virtual key impact = (%d updated, %d failClosed), want (1, 1)", updated, failClosed)
	}
}
