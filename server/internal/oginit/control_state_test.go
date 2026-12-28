package oginit

import (
	"errors"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
)

func TestControlStateStorePersistenceAndFences(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenControlStateStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	if err := st.RecordCancelledSnapshot("snp_1", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	st2, err := OpenControlStateStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !st2.IsSnapshotCancelled("snp_1") || st2.IsSnapshotCancelled("snp_2") {
		t.Fatal("cancelled snapshot tombstone did not persist cleanly")
	}

	id1 := domain.RestoreIdentity{
		DataGeneration: 2, MigrationID: "mig_1",
		CandidateAttemptSeq: 3, CandidateFenceSeq: 8, CandidateRestoreSeq: 5,
		SnapshotID: "snp_1", RestoreJobID: "job_1",
	}
	cmp, committed, err := st2.PrepareRestoreFence(id1)
	if err != nil || cmp != domain.RestorePreemptUpgrade || committed {
		t.Fatalf("first restore failed: cmp=%v committed=%v err=%v", cmp, committed, err)
	}
	if err := st2.MarkRestoreCommitted(id1); err != nil {
		t.Fatal(err)
	}
	cmp, committed, err = st2.PrepareRestoreFence(id1)
	if err != nil || cmp != domain.RestoreIdempotentReplay || !committed {
		t.Fatalf("committed replay failed: cmp=%v committed=%v err=%v", cmp, committed, err)
	}
	badMig := id1
	badMig.MigrationID = "mig_other"
	if _, _, err := st2.PrepareRestoreFence(badMig); !errors.Is(err, ErrRestoreIdentityMismatch) {
		t.Fatalf("expected ErrRestoreIdentityMismatch, got %v", err)
	}
	idNextGen := domain.RestoreIdentity{
		DataGeneration: 3, MigrationID: "mig_2",
		CandidateAttemptSeq: 1, CandidateFenceSeq: 1, CandidateRestoreSeq: 1,
		SnapshotID: "snp_2", RestoreJobID: "job_2",
	}
	cmp, committed, err = st2.PrepareRestoreFence(idNextGen)
	if err != nil || cmp != domain.RestorePreemptUpgrade || committed {
		t.Fatalf("higher generation preempt failed: cmp=%v committed=%v err=%v", cmp, committed, err)
	}
	if err := st2.SealActivated(3); err != nil {
		t.Fatal(err)
	}
	st3, err := OpenControlStateStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st3.PrepareRestoreFence(idNextGen); !errors.Is(err, ErrRestoreFenceActivated) {
		t.Fatalf("expected ErrRestoreFenceActivated after restart, got %v", err)
	}

	if err := st3.QuiesceCleanSnapshot("op_1", "snp_1", 10); err != nil {
		t.Fatal(err)
	}
	if err := st3.AuthorizeRunOrUnlock(10); !errors.Is(err, ErrStaleConfigDuringCleanFreeze) {
		t.Fatalf("equal fence must be rejected during clean freeze, got %v", err)
	}
	if err := st3.AuthorizeRunOrUnlock(11); err != nil {
		t.Fatalf("strictly higher fence should unlock clean freeze, got %v", err)
	}
	if st3.FreezeState().CleanSnapshotQuiesced {
		t.Fatal("clean freeze should be unlocked after higher fence")
	}
}
