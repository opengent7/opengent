package migrationlease

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type spyWAL struct {
	mu          sync.Mutex
	saves       int
	verifyCalls int
	saveErr     error
	verifyErr   error
	loadSnap    WALSnapshot
	savedSnaps  []WALSnapshot
}

func (w *spyWAL) Load(context.Context) (WALSnapshot, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.loadSnap, nil
}

func (w *spyWAL) Save(_ context.Context, snap WALSnapshot) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.saves++
	if w.saveErr != nil {
		return w.saveErr
	}
	w.savedSnaps = append(w.savedSnaps, snap)
	return nil
}

func (w *spyWAL) VerifyOwnership(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.verifyCalls++
	if w.verifyErr != nil {
		return w.verifyErr
	}
	return ctx.Err()
}

type borrowedSpyWAL struct {
	*spyWAL
}

func (*borrowedSpyWAL) BorrowedSnapshotWAL() {}

func TestStoreNoOpSkipFieldMatrixAndStaleFastPath(t *testing.T) {
	ctx := context.Background()

	t.Run("k8s_tracked_field_matrix_and_noop_skip", func(t *testing.T) {
		base := &spyWAL{}
		wal := &borrowedSpyWAL{spyWAL: base}
		s := NewStore("operator", WithTrackK8sUIDs())
		if err := s.LoadFromStore(ctx, wal); err != nil {
			t.Fatal(err)
		}
		initial := &tunnelv1.SyncMigrationLease{
			InstanceId:             "ins_1",
			MigrationId:            "mig_1",
			MigrationLeaseId:       "nml_1",
			MigrationLeaseRole:     tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
			MigrationFenceSeq:      5,
			ExpectedDataGeneration: 2,
			ExpectedDataOwnerOpId:  "op_1",
			ExpectedCrUid:          "cr-1",
			ExpectedPvcUid:         "pvc-1",
			ExpectedPodUid:         "pod-1",
		}
		if err := s.SyncContext(ctx, initial); err != nil {
			t.Fatalf("initial sync failed: %v", err)
		}
		if base.saves != 1 {
			t.Fatalf("expected 1 save on initial sync, got %d", base.saves)
		}

		if err := s.SyncContext(ctx, initial); err != nil {
			t.Fatalf("noop resync failed: %v", err)
		}
		if base.saves != 1 || base.verifyCalls != 1 {
			t.Fatalf("noop resync expected saves=1 verifyCalls=1, got saves=%d verifyCalls=%d", base.saves, base.verifyCalls)
		}

		staleReq := &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_1",
			MigrationId:       "mig_1",
			MigrationLeaseId:  "nml_1",
			MigrationFenceSeq: 4,
		}
		if err := s.SyncContext(ctx, staleReq); !errors.Is(err, ErrStaleFence) {
			t.Fatalf("expected ErrStaleFence, got %v", err)
		}
		if base.saves != 1 || base.verifyCalls != 1 {
			t.Fatalf("stale reject must not touch WAL, got saves=%d verifyCalls=%d", base.saves, base.verifyCalls)
		}

		mutations := []struct {
			name   string
			mutate func(*tunnelv1.SyncMigrationLease)
		}{
			{"migration_id", func(r *tunnelv1.SyncMigrationLease) { r.MigrationId = "mig_2" }},
			{"role", func(r *tunnelv1.SyncMigrationLease) {
				r.MigrationLeaseRole = tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP
			}},
			{"data_generation", func(r *tunnelv1.SyncMigrationLease) { r.ExpectedDataGeneration = 3 }},
			{"data_owner_op_id", func(r *tunnelv1.SyncMigrationLease) { r.ExpectedDataOwnerOpId = "op_2" }},
			{"cr_uid", func(r *tunnelv1.SyncMigrationLease) { r.ExpectedCrUid = "cr-2" }},
			{"pvc_uid", func(r *tunnelv1.SyncMigrationLease) { r.ExpectedPvcUid = "pvc-2" }},
			{"pod_uid", func(r *tunnelv1.SyncMigrationLease) { r.ExpectedPodUid = "pod-2" }},
			{"fence_seq", func(r *tunnelv1.SyncMigrationLease) { r.MigrationFenceSeq = 6 }},
		}
		cur := &tunnelv1.SyncMigrationLease{
			InstanceId:             initial.InstanceId,
			MigrationId:            initial.MigrationId,
			MigrationLeaseId:       initial.MigrationLeaseId,
			MigrationLeaseRole:     initial.MigrationLeaseRole,
			MigrationFenceSeq:      initial.MigrationFenceSeq,
			ExpectedDataGeneration: initial.ExpectedDataGeneration,
			ExpectedDataOwnerOpId:  initial.ExpectedDataOwnerOpId,
			ExpectedCrUid:          initial.ExpectedCrUid,
			ExpectedPvcUid:         initial.ExpectedPvcUid,
			ExpectedPodUid:         initial.ExpectedPodUid,
		}
		for _, tc := range mutations {
			beforeSaves := base.saves
			tc.mutate(cur)
			if err := s.SyncContext(ctx, cur); err != nil {
				t.Fatalf("%s mutation failed: %v", tc.name, err)
			}
			if base.saves != beforeSaves+1 {
				t.Fatalf("%s mutation did not persist: saves before=%d after=%d", tc.name, beforeSaves, base.saves)
			}
			if err := s.SyncContext(ctx, cur); err != nil {
				t.Fatalf("%s noop repeat failed: %v", tc.name, err)
			}
			if base.saves != beforeSaves+1 {
				t.Fatalf("%s noop repeat unexpectedly saved: saves=%d", tc.name, base.saves)
			}
		}

		revokeReq := &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_1",
			MigrationId:       cur.MigrationId,
			MigrationLeaseId:  "nml_1",
			MigrationFenceSeq: 7,
			Revoke:            true,
		}
		beforeSaves := base.saves
		if err := s.SyncContext(ctx, revokeReq); err != nil {
			t.Fatalf("revoke failed: %v", err)
		}
		if base.saves != beforeSaves+1 {
			t.Fatalf("revoke did not save: saves=%d", base.saves)
		}
		beforeVerify := base.verifyCalls
		if err := s.SyncContext(ctx, revokeReq); err != nil {
			t.Fatalf("noop revoke failed: %v", err)
		}
		if base.saves != beforeSaves+1 || base.verifyCalls != beforeVerify+1 {
			t.Fatalf("noop revoke expected no save + 1 verify, got saves=%d verify=%d", base.saves, base.verifyCalls)
		}

		canceledCtx, cancel := context.WithCancel(ctx)
		cancel()
		if err := s.SyncContext(canceledCtx, revokeReq); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled on canceled noop revoke, got %v", err)
		}

		base.verifyErr = errors.New("fenced leader")
		if err := s.SyncContext(ctx, revokeReq); !errors.Is(err, base.verifyErr) {
			t.Fatalf("expected verifyErr on noop revoke, got %v", err)
		}
		base.verifyErr = nil

		staleRevoke := &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_1",
			MigrationId:       cur.MigrationId,
			MigrationLeaseId:  "nml_1",
			MigrationFenceSeq: 6,
			Revoke:            true,
		}
		if err := s.SyncContext(ctx, staleRevoke); !errors.Is(err, ErrStaleFence) {
			t.Fatalf("expected ErrStaleFence on stale revoke, got %v", err)
		}

		higherRevoke := &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_1",
			MigrationId:       cur.MigrationId,
			MigrationLeaseId:  "nml_1",
			MigrationFenceSeq: 8,
			Revoke:            true,
		}
		if err := s.SyncContext(ctx, higherRevoke); err != nil {
			t.Fatalf("higher revoke failed: %v", err)
		}
		if base.saves != beforeSaves+2 {
			t.Fatalf("higher revoke must persist new fence, saves=%d want=%d", base.saves, beforeSaves+2)
		}

		s.opMu.Lock()
		opLocksLen := len(s.opLocks)
		s.opMu.Unlock()
		if opLocksLen != 0 {
			t.Fatalf("expected opLocks cleaned up to 0, got %d", opLocksLen)
		}
	})

	t.Run("node_without_k8s_uid_tracking_ignores_uid_fields_on_noop", func(t *testing.T) {
		wal := &borrowedSpyWAL{spyWAL: &spyWAL{}}
		s := NewStore("node")
		if err := s.LoadFromStore(ctx, wal); err != nil {
			t.Fatal(err)
		}
		req := &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_n1",
			MigrationId:       "mig_n1",
			MigrationLeaseId:  "nml_n1",
			MigrationFenceSeq: 3,
			ExpectedCrUid:     "cr-ignored",
		}
		if err := s.SyncContext(ctx, req); err != nil {
			t.Fatal(err)
		}
		if err := s.SyncContext(ctx, req); err != nil {
			t.Fatal(err)
		}
		if wal.saves != 1 {
			t.Fatalf("expected 1 save when trackK8sUIDs is false, got %d", wal.saves)
		}
	})
}

func TestStoreRollbackOnWALFailureBitForBit(t *testing.T) {
	ctx := context.Background()
	wal := &borrowedSpyWAL{spyWAL: &spyWAL{}}
	s := NewStore("node", WithTrackK8sUIDs())
	if err := s.LoadFromStore(ctx, wal); err != nil {
		t.Fatal(err)
	}

	walErr := errors.New("disk full")
	snapshotState := func() (map[string]map[string]*Record, map[string]map[string]uint64) {
		s.mu.RLock()
		defer s.mu.RUnlock()
		return cloneLeaseMap(s.leases), cloneRevokedMap(s.revokedFences)
	}

	beforeL, beforeR := snapshotState()
	wal.saveErr = walErr
	if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
		InstanceId:        "ins_new",
		MigrationId:       "mig_new",
		MigrationLeaseId:  "nml_new",
		MigrationFenceSeq: 1,
	}); !errors.Is(err, walErr) {
		t.Fatalf("expected walErr on new insert, got %v", err)
	}
	afterL, afterR := snapshotState()
	if !reflect.DeepEqual(afterL, beforeL) || !reflect.DeepEqual(afterR, beforeR) {
		t.Fatalf("new insert rollback mismatch: got (%+v, %+v) want (%+v, %+v)", afterL, afterR, beforeL, beforeR)
	}

	wal.saveErr = nil
	if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
		InstanceId:        "ins_rb",
		MigrationId:       "mig_rb",
		MigrationLeaseId:  "nml_rb",
		MigrationFenceSeq: 2,
		ExpectedCrUid:     "cr-v2",
	}); err != nil {
		t.Fatal(err)
	}
	beforeL, beforeR = snapshotState()
	wal.saveErr = walErr
	if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
		InstanceId:        "ins_rb",
		MigrationId:       "mig_rb",
		MigrationLeaseId:  "nml_rb",
		MigrationFenceSeq: 3,
		ExpectedCrUid:     "cr-v3",
	}); !errors.Is(err, walErr) {
		t.Fatalf("expected walErr on update, got %v", err)
	}
	afterL, afterR = snapshotState()
	if !reflect.DeepEqual(afterL, beforeL) || !reflect.DeepEqual(afterR, beforeR) {
		t.Fatalf("update rollback mismatch: got (%+v, %+v) want (%+v, %+v)", afterL, afterR, beforeL, beforeR)
	}

	if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
		InstanceId:        "ins_rb",
		MigrationId:       "mig_rb",
		MigrationLeaseId:  "nml_rb",
		MigrationFenceSeq: 4,
		Revoke:            true,
	}); !errors.Is(err, walErr) {
		t.Fatalf("expected walErr on first revoke, got %v", err)
	}
	afterL, afterR = snapshotState()
	if !reflect.DeepEqual(afterL, beforeL) || !reflect.DeepEqual(afterR, beforeR) {
		t.Fatalf("first revoke rollback mismatch: got (%+v, %+v) want (%+v, %+v)", afterL, afterR, beforeL, beforeR)
	}

	wal.saveErr = nil
	if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
		InstanceId:        "ins_rb",
		MigrationId:       "mig_rb",
		MigrationLeaseId:  "nml_rb",
		MigrationFenceSeq: 4,
		Revoke:            true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
		InstanceId:        "ins_rb",
		MigrationId:       "mig_rb",
		MigrationLeaseId:  "nml_rb",
		MigrationFenceSeq: 5,
	}); err != nil {
		t.Fatal(err)
	}
	beforeL, beforeR = snapshotState()
	wal.saveErr = walErr
	if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
		InstanceId:        "ins_rb",
		MigrationId:       "mig_rb",
		MigrationLeaseId:  "nml_rb",
		MigrationFenceSeq: 6,
		Revoke:            true,
	}); !errors.Is(err, walErr) {
		t.Fatalf("expected walErr on second revoke, got %v", err)
	}
	afterL, afterR = snapshotState()
	if !reflect.DeepEqual(afterL, beforeL) || !reflect.DeepEqual(afterR, beforeR) {
		t.Fatalf("second revoke rollback mismatch: got (%+v, %+v) want (%+v, %+v)", afterL, afterR, beforeL, beforeR)
	}
}

func TestStoreCustomRetainingWALNoAliasingOrRace(t *testing.T) {
	ctx := context.Background()
	initialSnap := WALSnapshot{
		Version: 1,
		ActiveMigrationLeases: map[string]map[string]*Record{
			"ins_ext": {
				"nml_ext": {
					LeaseID:     "nml_ext",
					MigrationID: "mig_ext",
					InstanceID:  "ins_ext",
					FenceSeq:    1,
				},
			},
		},
		RevokedFences: map[string]map[string]uint64{
			"ins_ext": {"nml_old": 1},
		},
	}
	retainingWAL := &spyWAL{loadSnap: initialSnap}
	s := NewStore("node")
	if err := s.LoadFromStore(ctx, retainingWAL); err != nil {
		t.Fatal(err)
	}

	initialSnap.ActiveMigrationLeases["ins_ext"]["nml_ext"].FenceSeq = 999
	initialSnap.RevokedFences["ins_ext"]["nml_old"] = 999
	rec, ok := s.Get("ins_ext", "nml_ext")
	if !ok || rec.FenceSeq != 1 {
		t.Fatalf("LoadFromStore aliased custom WAL snapshot: ok=%v rec=%+v", ok, rec)
	}

	var stop atomic.Bool
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for !stop.Load() {
			retainingWAL.mu.Lock()
			snaps := append([]WALSnapshot(nil), retainingWAL.savedSnaps...)
			retainingWAL.mu.Unlock()
			for _, snap := range snaps {
				for _, byLease := range snap.ActiveMigrationLeases {
					for _, r := range byLease {
						_ = r.FenceSeq
					}
				}
				for _, byRev := range snap.RevokedFences {
					for _, f := range byRev {
						_ = f
					}
				}
			}
		}
	}()

	for i := range 20 {
		fence := uint64(i + 2)
		if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
			InstanceId:        fmt.Sprintf("ins_c_%d", i%4),
			MigrationId:       "mig_c",
			MigrationLeaseId:  "nml_c",
			MigrationFenceSeq: fence,
		}); err != nil {
			t.Fatal(err)
		}
	}
	stop.Store(true)
	wg.Wait()

	retainingWAL.mu.Lock()
	defer retainingWAL.mu.Unlock()
	if len(retainingWAL.savedSnaps) != 20 {
		t.Fatalf("expected 20 retained snapshots, got %d", len(retainingWAL.savedSnaps))
	}
	firstSnap := retainingWAL.savedSnaps[0]
	if got := firstSnap.ActiveMigrationLeases["ins_c_0"]["nml_c"].FenceSeq; got != 2 {
		t.Fatalf("retained first snapshot mutated by later Sync: got fence=%d want=2", got)
	}
}
