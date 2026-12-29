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

func TestBoundRestoreProofEncodingAndTamperMatrix(t *testing.T) {
	cases := []struct {
		name   string
		jobID  string
		snapID string
		refID  string
		handle string
		gen    int32
	}{
		{"plain", "rjob_1", "snp_1", "plm_1", "sbx_1", 2},
		{"pipes_and_colons", "restore|42", "snp|a:b", "plm|c:d", "sbx|h:1", 3},
		{"spaces_and_unicode", "job 99|x", "snp 1", "plm_u", "sbx:🚀|v2", 4},
		{"empty_handle_for_node", "restore|node:1", "snp_n", "nml_1", "", 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			encoded := formatBoundRestoreProof(tc.jobID, tc.snapID, tc.refID, tc.handle, tc.gen)
			if !verifyBoundRestoreProof(encoded, tc.snapID, tc.refID, tc.handle, tc.gen) {
				t.Fatalf("expected valid proof for %q", encoded)
			}
			if verifyBoundRestoreProof(encoded, tc.snapID+"_tamper", tc.refID, tc.handle, tc.gen) {
				t.Fatal("tampered snapshot must fail")
			}
			if verifyBoundRestoreProof(encoded, tc.snapID, tc.refID+"_tamper", tc.handle, tc.gen) {
				t.Fatal("tampered refID must fail")
			}
			if verifyBoundRestoreProof(encoded, tc.snapID, tc.refID, tc.handle+"_tamper", tc.gen) {
				t.Fatal("tampered handle must fail")
			}
			if verifyBoundRestoreProof(encoded, tc.snapID, tc.refID, tc.handle, tc.gen+1) {
				t.Fatal("tampered generation must fail")
			}
		})
	}
	emptyJob := formatBoundRestoreProof("", "snp_1", "plm_1", "sbx_1", 2)
	if verifyBoundRestoreProof(emptyJob, "snp_1", "plm_1", "sbx_1", 2) {
		t.Fatal("empty jobID must fail")
	}
	if verifyBoundRestoreProof("v1|job1|snp_1|plm_1|sbx_1|2", "snp_1", "plm_1", "sbx_1", 2) {
		t.Fatal("legacy v1 format must fail")
	}
	if verifyBoundRestoreProof("", "snp_1", "plm_1", "sbx_1", 2) {
		t.Fatal("empty stored proof must fail")
	}
}

func TestPlanSourcePlacementRetirementBYOCAndNonBYOC(t *testing.T) {
	byocDrivers := []string{
		domain.CloudVMDriverAliyunECS,
		domain.CloudVMDriverTencentCVM,
		domain.CloudVMDriverVolcengineECS,
		domain.CloudVMDriverHuaweicloudECS,
		domain.CloudVMDriverAWSEC2,
		domain.CloudVMDriverGCPGCE,
		domain.CloudVMDriverAzureVM,
		domain.CloudVMDriverHetzner,
		domain.CloudVMDriverDigitalOcean,
		domain.CloudVMDriverVultr,
		domain.CloudVMDriverLinode,
	}
	for _, drv := range byocDrivers {
		fresh := planSourcePlacementRetirement(drv, false)
		wantFresh := sourcePlacementRetirementPlan{
			role:                 "retired_byoc_pending_confirm",
			cleanupState:         "pending_confirm",
			retirementReason:     "post_cutover_retired_source",
			pinCopyProofSnapshot: true,
		}
		if fresh != wantFresh {
			t.Fatalf("driver=%q fresh plan = %+v, want %+v", drv, fresh, wantFresh)
		}

		explicit := planSourcePlacementRetirement(drv, true)
		wantExplicit := sourcePlacementRetirementPlan{
			role:                      "retired_byoc_pending_confirm",
			cleanupState:              "pending_confirm",
			retainedForManualRecovery: true,
			retirementReason:          "d079_explicit_snapshot_migration_source",
		}
		if explicit != wantExplicit {
			t.Fatalf("driver=%q explicit plan = %+v, want %+v", drv, explicit, wantExplicit)
		}
	}

	nonBYOCDrivers := []string{
		domain.SandboxDriverE2B,
		domain.SandboxDriverOpenSandbox,
		domain.SandboxDriverModal,
		domain.GPUDriverVastAI,
		domain.GPUDriverRunPod,
		"docker",
		"",
		"cloudvm",
	}
	for _, drv := range nonBYOCDrivers {
		fresh := planSourcePlacementRetirement(drv, false)
		wantFresh := sourcePlacementRetirementPlan{
			role:             "retired_awaiting_recovery_release",
			retirementReason: "post_cutover_retired_source",
		}
		if fresh != wantFresh {
			t.Fatalf("non-BYOC driver=%q fresh plan = %+v, want %+v", drv, fresh, wantFresh)
		}

		explicit := planSourcePlacementRetirement(drv, true)
		wantExplicit := sourcePlacementRetirementPlan{
			role:                      "retired_awaiting_recovery_release",
			cleanupState:              "pending_confirm",
			retainedForManualRecovery: true,
			retirementReason:          "d079_explicit_snapshot_migration_source",
		}
		if explicit != wantExplicit {
			t.Fatalf("non-BYOC driver=%q explicit plan = %+v, want %+v", drv, explicit, wantExplicit)
		}
	}

	for _, entry := range domain.AllDriverCatalogEntries() {
		got := planSourcePlacementRetirement(entry.Driver, false)
		if entry.Family == domain.DriverFamilyCloudVM {
			if got.role != "retired_byoc_pending_confirm" || got.cleanupState != "pending_confirm" || !got.pinCopyProofSnapshot {
				t.Fatalf("catalog CloudVM driver %q not classified as BYOC: %+v", entry.Driver, got)
			}
		} else if got.role != "retired_awaiting_recovery_release" || got.pinCopyProofSnapshot {
			t.Fatalf("catalog non-CloudVM driver %q misclassified as BYOC: %+v", entry.Driver, got)
		}
	}
}
