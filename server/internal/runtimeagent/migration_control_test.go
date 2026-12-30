package runtimeagent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestMigrationJobCoordinatorThreePhaseCancelNoDeadlock(t *testing.T) {
	store, err := oginit.OpenControlStateStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	coord := NewMigrationJobCoordinator("epoch-1", store)
	st, runCtx, done, err := coord.StartSnapshot(context.Background(), "snp_cancel", "epoch-1")
	if err != nil || st == nil {
		t.Fatalf("StartSnapshot failed: st=%v err=%v", st, err)
	}

	go func() {
		<-runCtx.Done()
		coord.Finish(st, done, func(s *JobStatus) {
			s.State = JobFailed
			s.Error = "cancelled"
		})
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	resp, err := coord.CancelSnapshot(ctx, "snp_cancel", "epoch-1")
	if err != nil {
		t.Fatalf("CancelSnapshot deadlocked or failed: %v", err)
	}
	if !resp.UploadQuiesced || !resp.TombstonePersisted || resp.BootEpoch != "epoch-1" {
		t.Fatalf("unexpected cancel response: %+v", resp)
	}
	if _, _, _, err := coord.StartSnapshot(context.Background(), "snp_cancel", "epoch-1"); !errors.Is(err, ErrSnapshotCancelledTombstone) {
		t.Fatalf("expected ErrSnapshotCancelledTombstone, got %v", err)
	}
	if _, err := coord.CancelSnapshot(ctx, "snp_other", "epoch-wrong"); !errors.Is(err, ErrStaleBootEpoch) {
		t.Fatalf("expected ErrStaleBootEpoch, got %v", err)
	}
}

func TestMigrationJobCoordinatorRestorePreemptionAndLateWritebackIsolation(t *testing.T) {
	store, err := oginit.OpenControlStateStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	coord := NewMigrationJobCoordinator("epoch-1", store)

	id1 := domain.RestoreIdentity{
		DataGeneration: 2, MigrationID: "mig_1",
		CandidateAttemptSeq: 1, CandidateFenceSeq: 1, CandidateRestoreSeq: 1,
		SnapshotID: "snp_1", RestoreJobID: "job_1",
	}
	st1, ctx1, done1, committed, err := coord.StartRestore(context.Background(), id1)
	if err != nil || st1 == nil || committed {
		t.Fatalf("StartRestore seq=1 failed: %v", err)
	}
	go func() {
		<-ctx1.Done()
		coord.Finish(st1, done1, func(s *JobStatus) {
			s.State = JobFailed
			s.Error = "preempted"
		})
	}()

	id2 := id1
	id2.CandidateRestoreSeq = 2
	id2.RestoreJobID = "job_2"
	st2, _, done2, committed, err := coord.StartRestore(context.Background(), id2)
	if err != nil || st2 == nil || committed {
		t.Fatalf("StartRestore seq=2 preempt failed: %v", err)
	}
	if st2 == st1 {
		t.Fatal("preempted restore must allocate an independent JobStatus slot")
	}
	coord.Finish(st2, done2, func(s *JobStatus) { s.State = JobSucceeded })
	if err := store.MarkRestoreCommitted(id2); err != nil {
		t.Fatal(err)
	}
	cur, ok := coord.Status("restore")
	if !ok || cur.State != JobSucceeded {
		t.Fatalf("expected succeeded restore status, got %+v (ok=%v)", cur, ok)
	}

	id3 := domain.RestoreIdentity{
		DataGeneration: 3, MigrationID: "mig_2",
		CandidateAttemptSeq: 1, CandidateFenceSeq: 1, CandidateRestoreSeq: 1,
		SnapshotID: "snp_2", RestoreJobID: "job_3",
	}
	st3, _, done3, committed, err := coord.StartRestore(context.Background(), id3)
	if err != nil || st3 == nil || committed {
		t.Fatalf("higher generation preempt failed: %v", err)
	}
	coord.Finish(st3, done3, func(s *JobStatus) { s.State = JobSucceeded })
}

func TestTunnelConfigValidateMigrationDial(t *testing.T) {
	open := &tunnelv1.OpenStream{
		StreamId:    "s1",
		InstanceId:  "ins_1",
		Port:        tunnel.MigrationManagementPort,
		MigrationId: "mig_1",
		PlacementId: "plm_1",
	}
	cfgPlm := TunnelConfig{InstanceID: "ins_1", IsPlacementCert: true, BindingClaim: "plm_1"}
	if err := cfgPlm.ValidateMigrationDial(open); err != nil {
		t.Fatalf("matching PeerPlacement rejected: %v", err)
	}
	cfgPlmBad := TunnelConfig{InstanceID: "ins_1", IsPlacementCert: true, BindingClaim: ""}
	if err := cfgPlmBad.ValidateMigrationDial(open); err == nil {
		t.Fatal("empty BindingClaim on PeerPlacement must be rejected")
	}

	cfgV1 := TunnelConfig{InstanceID: "ins_1", IsCertV1: true, BindingClaim: "plm:plm_1"}
	if err := cfgV1.ValidateMigrationDial(open); err != nil {
		t.Fatalf("matching v1 sandbox cert rejected: %v", err)
	}
	cfgNodeClaim := TunnelConfig{InstanceID: "ins_1", IsCertV1: true, BindingClaim: "node:tgt_1:nod_1:1"}
	if err := cfgNodeClaim.ValidateMigrationDial(open); err == nil {
		t.Fatal("node binding claim on sandbox stream must be rejected")
	}

	cfgLegacyDenied := TunnelConfig{InstanceID: "ins_1", PrePlacementV1Allowed: false}
	if err := cfgLegacyDenied.ValidateMigrationDial(open); err == nil {
		t.Fatal("legacy cert without HelloAck approval must be rejected")
	}
	cfgLegacyAllowed := TunnelConfig{InstanceID: "ins_1", PrePlacementV1Allowed: true}
	if err := cfgLegacyAllowed.ValidateMigrationDial(open); err != nil {
		t.Fatalf("approved legacy cert rejected: %v", err)
	}
}

func TestMigrationJobCoordinatorStartRestoreRejectsActiveSnapshotWithoutPersistingFence(t *testing.T) {
	dir := t.TempDir()
	store, err := oginit.OpenControlStateStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	coord := NewMigrationJobCoordinator("epoch-1", store)

	snapSt, _, snapDone, err := coord.StartSnapshot(context.Background(), "snp_active", "epoch-1")
	if err != nil || snapSt == nil {
		t.Fatalf("StartSnapshot failed: st=%v err=%v", snapSt, err)
	}

	highGen := domain.RestoreIdentity{
		DataGeneration: 5, MigrationID: "mig_high",
		CandidateAttemptSeq: 1, CandidateFenceSeq: 1, CandidateRestoreSeq: 1,
		SnapshotID: "snp_high", RestoreJobID: "job_high",
	}
	if _, _, _, _, err := coord.StartRestore(context.Background(), highGen); err == nil {
		t.Fatal("StartRestore must fail while snapshot is active")
	}

	coord.Finish(snapSt, snapDone, func(s *JobStatus) { s.State = JobSucceeded })

	reopened, err := oginit.OpenControlStateStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	lowerGen := domain.RestoreIdentity{
		DataGeneration: 2, MigrationID: "mig_lower",
		CandidateAttemptSeq: 1, CandidateFenceSeq: 1, CandidateRestoreSeq: 1,
		SnapshotID: "snp_lower", RestoreJobID: "job_lower",
	}
	coordAfter := NewMigrationJobCoordinator("epoch-1", reopened)
	st, _, done, committed, err := coordAfter.StartRestore(context.Background(), lowerGen)
	if err != nil || st == nil || committed {
		t.Fatalf("StartRestore(lowerGen) failed after rejected highGen during snapshot (fence was polluted): st=%v committed=%v err=%v", st, committed, err)
	}
	coordAfter.Finish(st, done, func(s *JobStatus) { s.State = JobSucceeded })
}

func TestMigrationJobCoordinatorCancelSnapshotNilStoreReportsTombstoneNotPersisted(t *testing.T) {
	coord := NewMigrationJobCoordinator("epoch-nil", nil)
	st, runCtx, done, err := coord.StartSnapshot(context.Background(), "snp_nil_store", "epoch-nil")
	if err != nil || st == nil {
		t.Fatalf("StartSnapshot failed: st=%v err=%v", st, err)
	}
	go func() {
		<-runCtx.Done()
		coord.Finish(st, done, func(s *JobStatus) {
			s.State = JobFailed
			s.Error = "cancelled"
		})
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	resp, err := coord.CancelSnapshot(ctx, "snp_nil_store", "epoch-nil")
	if err != nil {
		t.Fatalf("CancelSnapshot failed: %v", err)
	}
	if !resp.UploadQuiesced || resp.TombstonePersisted || resp.BootEpoch != "epoch-nil" {
		t.Fatalf("unexpected cancel response with nil store: %+v", resp)
	}
	if _, _, _, err := coord.StartSnapshot(context.Background(), "snp_nil_store", "epoch-nil"); !errors.Is(err, ErrSnapshotCancelledTombstone) {
		t.Fatalf("expected ErrSnapshotCancelledTombstone in-memory after cancel, got %v", err)
	}
}
