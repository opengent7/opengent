package handler

import (
	"context"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func TestBreakGlassDTOAndAttachClientVersion(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	exp := now.Add(30 * time.Minute)
	dto := breakGlassDTO(service.BreakGlassGrantView{
		ID:                "bkg_1",
		Kind:              "break_glass",
		InstanceID:        "ins_1",
		InstanceName:      "dev-box",
		ProjectID:         "prj_1",
		ProjectName:       "core",
		OwnerID:           "usr_1",
		RequesterID:       "usr_2",
		RequesterName:     "Admin",
		RequesterEmail:    "admin@example.com",
		Reason:            "incident",
		DurationMinutes:   30,
		IncludeFilesystem: true,
		ApprovalMode:      "owner_approval",
		Status:            "active",
		ExpiresAt:         &exp,
		CreatedAt:         now,
	})
	if dto.Id != "bkg_1" || dto.DurationMinutes != 30 || !dto.IncludeFilesystem || dto.ExpiresAt == nil || !dto.ExpiresAt.Equal(exp) {
		t.Fatalf("breakGlassDTO = %+v", dto)
	}

	ctx := attachClientVersion(headerContext{
		Context: context.Background(),
		headers: map[string]string{service.ClientVersionHeader: "2.3.4"},
	})
	if got := service.ClientVersionFromContext(ctx); got != "2.3.4" {
		t.Fatalf("ClientVersionFromContext = %q, want 2.3.4", got)
	}

	plainCtx := attachClientVersion(context.Background())
	if got := service.ClientVersionFromContext(plainCtx); got != "" {
		t.Fatalf("ClientVersionFromContext without header = %q, want empty", got)
	}

	api := &API{}
	if _, err := api.CreateBreakGlassGrant(context.Background(), gen.CreateBreakGlassGrantRequestObject{Instance: "ins_1"}); err == nil {
		t.Fatal("CreateBreakGlassGrant with nil body must error")
	}
	if _, err := api.CreateInstanceShare(context.Background(), gen.CreateInstanceShareRequestObject{Instance: "ins_1"}); err == nil {
		t.Fatal("CreateInstanceShare with nil body must error")
	}
}
