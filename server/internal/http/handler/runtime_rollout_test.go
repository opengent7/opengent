package handler

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func TestRuntimeRolloutDTOPreservesFourStatusEnumAndRollbackFields(t *testing.T) {
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	rbAt := now.Add(15 * time.Minute)
	v := service.RuntimeRolloutView{
		ID:                      "rro_1",
		RuntimeVersionID:        "rtv_2",
		Strategy:                "canary",
		CanaryPercent:           25,
		FailureThresholdPercent: 20,
		Status:                  "cancelled",
		PauseReason:             "rollback initiated",
		RollbackStatus:          domain.RuntimeRolloutRollbackRollingBack,
		RollbackSummary: &service.RuntimeRolloutRollbackSummary{
			Pending:             1,
			RollingBack:         2,
			RolledBack:          3,
			Failed:              4,
			SkippedIncompatible: 5,
			SkippedOverridden:   6,
			SkippedNotApplied:   7,
			WaitingActiveOp:     8,
		},
		RolledBackAt:      &rbAt,
		RolledBackBy:      "usr_admin",
		CreatedBy:         "usr_admin",
		CreatedAt:         now,
		UpdatedAt:         rbAt,
		Progress:          service.RuntimeRolloutProgress{Pending: 1, WaitingImage: 2, Upgrading: 3, Applied: 4, Failed: 5},
		RemainingEligible: 6,
	}

	dto := runtimeRolloutDTO(v)
	if dto.Status != gen.RuntimeRolloutStatusCancelled {
		t.Fatalf("Status = %q, want cancelled", dto.Status)
	}
	if dto.RollbackStatus == nil || *dto.RollbackStatus != gen.RollingBack {
		t.Fatalf("RollbackStatus = %v, want rolling_back", dto.RollbackStatus)
	}
	if dto.RollbackSummary == nil || dto.RollbackSummary.WaitingActiveOp != 8 || dto.RollbackSummary.SkippedIncompatible != 5 {
		t.Fatalf("RollbackSummary = %+v", dto.RollbackSummary)
	}
	if dto.RolledBackBy == nil || *dto.RolledBackBy != "usr_admin" || dto.RolledBackAt == nil || !dto.RolledBackAt.Equal(rbAt) {
		t.Fatalf("RolledBack metadata = %v / %v", dto.RolledBackAt, dto.RolledBackBy)
	}
	if dto.Progress.WaitingImage == nil || *dto.Progress.WaitingImage != 2 || dto.Progress.RemainingEligible != 6 {
		t.Fatalf("Progress = %+v", dto.Progress)
	}

	v.RollbackStatus = ""
	v.RollbackSummary = nil
	v.RolledBackAt = nil
	v.RolledBackBy = ""
	plain := runtimeRolloutDTO(v)
	raw, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, omitted := range []string{"rollback_status", "rollback_summary", "rolled_back_at", "rolled_back_by"} {
		if _, exists := decoded[omitted]; exists {
			t.Fatalf("field %s must be omitted when not rolled back: %s", omitted, raw)
		}
	}
}

func TestRuntimeRolloutHandlersRejectNilBody(t *testing.T) {
	api := &API{}
	if _, err := api.CreateRuntimeRollout(context.Background(), gen.CreateRuntimeRolloutRequestObject{}); err == nil {
		t.Fatal("CreateRuntimeRollout with nil body must error")
	}
	if _, err := api.PromoteRuntimeRollout(context.Background(), gen.PromoteRuntimeRolloutRequestObject{Rollout: "rro_1"}); err == nil {
		t.Fatal("PromoteRuntimeRollout with nil body must error")
	}
}
