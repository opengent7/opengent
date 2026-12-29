package lifecycle

import (
	"context"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestDefaultMigrationDriverValidationGuards(t *testing.T) {
	drv := NewDefaultMigrationDriver(nil, nil, nil)
	if _, err := drv.FreezeAndCaptureSource(context.Background(), sqlc.InstanceTargetMigration{}); err == nil {
		t.Fatal("expected ErrMigrationDriverNotConfigured when controller is nil")
	}
	if _, err := drv.ProvisionCandidate(context.Background(), sqlc.InstanceTargetMigration{}); err == nil {
		t.Fatal("expected ErrMigrationDriverNotConfigured when controller is nil")
	}
	if err := drv.RestoreCandidate(context.Background(), sqlc.InstanceTargetMigration{}); err == nil {
		t.Fatal("expected ErrMigrationDriverNotConfigured when controller is nil")
	}
	if _, err := drv.VerifyCandidateAndSourceSeal(context.Background(), sqlc.InstanceTargetMigration{}); err == nil {
		t.Fatal("expected ErrMigrationDriverNotConfigured when controller is nil")
	}
	if err := drv.ActivateDestination(context.Background(), sqlc.InstanceTargetMigration{}); err == nil {
		t.Fatal("expected ErrMigrationDriverNotConfigured when controller is nil")
	}
	if _, err := drv.ParkDestinationOffline(context.Background(), sqlc.InstanceTargetMigration{}); err == nil {
		t.Fatal("expected ErrMigrationDriverNotConfigured when controller is nil")
	}
	if err := drv.CleanupCandidate(context.Background(), sqlc.InstanceTargetMigration{}); err != nil {
		t.Fatalf("CleanupCandidate with nil controller should be no-op, got %v", err)
	}
	if res, err := drv.RestoreSourceAfterRollback(context.Background(), sqlc.InstanceTargetMigration{}); err != nil || res.VerifiedState != "" {
		t.Fatalf("RestoreSourceAfterRollback with nil controller = (%+v, %v), want empty/nil", res, err)
	}
	if MigrationVerifyMaxWindow != 30*time.Second || MigrationCutoverSafetyMargin != 2*time.Second {
		t.Fatalf("unexpected verify window constants: max=%v margin=%v", MigrationVerifyMaxWindow, MigrationCutoverSafetyMargin)
	}
	if domain.MigrationRPOExplicitSnapshot != "explicit_snapshot" {
		t.Fatal("unexpected explicit_snapshot constant")
	}
}
