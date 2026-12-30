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
	loadErr     error
	saveErr     error
	verifyErr   error
	persisted   bool
	leaderCtx   context.Context
	loadSnap    WALSnapshot
	savedSnaps  []WALSnapshot
}

func (w *spyWAL) Load(context.Context) (WALSnapshot, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.loadErr != nil {
		return WALSnapshot{}, w.loadErr
	}
	return w.loadSnap, nil
}

func (w *spyWAL) Save(_ context.Context, snap WALSnapshot) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.saves++
	if w.leaderCtx != nil && w.leaderCtx.Err() != nil {
		return w.leaderCtx.Err()
	}
	if w.saveErr != nil {
		return w.saveErr
	}
	w.persisted = true
	w.savedSnaps = append(w.savedSnaps, snap)
	return nil
}

type borrowedSpyWAL struct {
	*spyWAL
}

func (*borrowedSpyWAL) BorrowedSnapshotWAL() {}

type verifyingBorrowedSpyWAL struct {
	*spyWAL
}

func (*verifyingBorrowedSpyWAL) BorrowedSnapshotWAL() {}

func (w *verifyingBorrowedSpyWAL) VerifyNoOpPersisted(ctx context.Context) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.verifyCalls++
	if w.verifyErr != nil {
		return false, w.verifyErr
	}
	if ctx != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	return w.persisted, nil
}

func TestStoreNoOpSkipFieldMatrixAndStaleFastPath(t *testing.T) {
	ctx := context.Background()

	t.Run("k8s_tracked_field_matrix_and_noop_verifier", func(t *testing.T) {
		base := &spyWAL{}
		wal := &verifyingBorrowedSpyWAL{spyWAL: base}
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

		base.persisted = false
		if err := s.SyncContext(ctx, initial); err != nil {
			t.Fatalf("noop resync with missing persistence failed: %v", err)
		}
		if base.saves != 2 || base.verifyCalls != 2 {
			t.Fatalf("noop resync with persisted=false must fall back to Save: saves=%d verifyCalls=%d", base.saves, base.verifyCalls)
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
		if base.saves != 2 || base.verifyCalls != 2 {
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

		base.persisted = false
		if err := s.SyncContext(ctx, revokeReq); err != nil {
			t.Fatalf("noop revoke with missing persistence failed: %v", err)
		}
		if base.saves != beforeSaves+2 || base.verifyCalls != beforeVerify+2 {
			t.Fatalf("noop revoke with persisted=false must fall back to Save: saves=%d verify=%d", base.saves, base.verifyCalls)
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
		if base.saves != beforeSaves+3 {
			t.Fatalf("higher revoke must persist new fence, saves=%d want=%d", base.saves, beforeSaves+3)
		}

		s.opMu.Lock()
		opLocksLen := len(s.opLocks)
		s.opMu.Unlock()
		if opLocksLen != 0 {
			t.Fatalf("expected opLocks cleaned up to 0, got %d", opLocksLen)
		}
	})

	t.Run("node_without_k8s_uid_tracking_ignores_uid_fields_on_noop", func(t *testing.T) {
		wal := &verifyingBorrowedSpyWAL{spyWAL: &spyWAL{}}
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

	t.Run("non_verifier_wal_always_invokes_save_and_surfaces_fenced_leader_ctx", func(t *testing.T) {
		leaderCtx, cancelLeader := context.WithCancel(ctx)
		wal := &spyWAL{leaderCtx: leaderCtx}
		s := NewStore("operator", WithTrackK8sUIDs())
		if err := s.LoadFromStore(ctx, wal); err != nil {
			t.Fatal(err)
		}
		req := &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_op",
			MigrationId:       "mig_op",
			MigrationLeaseId:  "nml_op",
			MigrationFenceSeq: 2,
		}
		if err := s.SyncContext(ctx, req); err != nil {
			t.Fatal(err)
		}
		if err := s.SyncContext(ctx, req); err != nil {
			t.Fatal(err)
		}
		if wal.saves != 2 {
			t.Fatalf("non-NoOpPersistVerifier WAL must still call Save on noop resync, got saves=%d", wal.saves)
		}

		cancelLeader()
		if err := s.SyncContext(ctx, req); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected fenced leaderCtx error on noop resync with live caller ctx, got %v", err)
		}

		wal.leaderCtx = ctx
		revokeReq := &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_op",
			MigrationId:       "mig_op",
			MigrationLeaseId:  "nml_op",
			MigrationFenceSeq: 3,
			Revoke:            true,
		}
		if err := s.SyncContext(ctx, revokeReq); err != nil {
			t.Fatal(err)
		}
		savesAfterRevoke := wal.saves
		if err := s.SyncContext(ctx, revokeReq); err != nil {
			t.Fatal(err)
		}
		if wal.saves != savesAfterRevoke+1 {
			t.Fatalf("non-NoOpPersistVerifier WAL must still call Save on noop revoke, got saves=%d want=%d", wal.saves, savesAfterRevoke+1)
		}

		wal.leaderCtx = leaderCtx
		if err := s.SyncContext(ctx, revokeReq); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected fenced leaderCtx error on noop revoke with live caller ctx, got %v", err)
		}
	})

	t.Run("nil_wal_honors_canceled_ctx_on_noop_resync_and_revoke", func(t *testing.T) {
		s := NewStore("node")
		req := &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_mem",
			MigrationId:       "mig_mem",
			MigrationLeaseId:  "nml_mem",
			MigrationFenceSeq: 4,
		}
		if err := s.SyncContext(ctx, req); err != nil {
			t.Fatal(err)
		}
		canceledCtx, cancel := context.WithCancel(ctx)
		cancel()
		if err := s.SyncContext(canceledCtx, req); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled on nil-WAL noop resync, got %v", err)
		}

		revokeReq := &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_mem",
			MigrationId:       "mig_mem",
			MigrationLeaseId:  "nml_mem",
			MigrationFenceSeq: 5,
			Revoke:            true,
		}
		if err := s.SyncContext(ctx, revokeReq); err != nil {
			t.Fatal(err)
		}
		if err := s.SyncContext(canceledCtx, revokeReq); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled on nil-WAL noop revoke, got %v", err)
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

func TestStoreRollbackEmptyNilAndMultiLeaseMatrix(t *testing.T) {
	ctx := context.Background()
	walErr := errors.New("save failed")

	type matrixCase struct {
		name  string
		setup func(*Store)
		req   *tunnelv1.SyncMigrationLease
	}

	cases := []matrixCase{
		{
			name: "sync_preserves_preexisting_empty_active_bucket",
			setup: func(s *Store) {
				s.leases["ins_empty"] = map[string]*Record{}
			},
			req: &tunnelv1.SyncMigrationLease{
				InstanceId:        "ins_empty",
				MigrationId:       "mig_1",
				MigrationLeaseId:  "nml_1",
				MigrationFenceSeq: 2,
			},
		},
		{
			name: "revoke_preserves_preexisting_empty_active_and_revoked_buckets",
			setup: func(s *Store) {
				s.leases["ins_empty"] = map[string]*Record{}
				s.revokedFences["ins_empty"] = map[string]uint64{}
			},
			req: &tunnelv1.SyncMigrationLease{
				InstanceId:        "ins_empty",
				MigrationId:       "mig_1",
				MigrationLeaseId:  "nml_1",
				MigrationFenceSeq: 2,
				Revoke:            true,
			},
		},
		{
			name: "sync_preserves_nil_inner_active_bucket",
			setup: func(s *Store) {
				s.leases["ins_nil"] = nil
			},
			req: &tunnelv1.SyncMigrationLease{
				InstanceId:        "ins_nil",
				MigrationId:       "mig_1",
				MigrationLeaseId:  "nml_1",
				MigrationFenceSeq: 2,
			},
		},
		{
			name: "revoke_preserves_nil_inner_active_and_revoked_buckets",
			setup: func(s *Store) {
				s.leases["ins_nil"] = nil
				s.revokedFences["ins_nil"] = nil
			},
			req: &tunnelv1.SyncMigrationLease{
				InstanceId:        "ins_nil",
				MigrationId:       "mig_1",
				MigrationLeaseId:  "nml_1",
				MigrationFenceSeq: 2,
				Revoke:            true,
			},
		},
		{
			name: "sync_preserves_nil_top_level_maps",
			setup: func(s *Store) {
				s.leases = nil
				s.revokedFences = nil
			},
			req: &tunnelv1.SyncMigrationLease{
				InstanceId:        "ins_zero",
				MigrationId:       "mig_1",
				MigrationLeaseId:  "nml_1",
				MigrationFenceSeq: 2,
			},
		},
		{
			name: "revoke_preserves_nil_top_level_maps",
			setup: func(s *Store) {
				s.leases = nil
				s.revokedFences = nil
			},
			req: &tunnelv1.SyncMigrationLease{
				InstanceId:        "ins_zero",
				MigrationId:       "mig_1",
				MigrationLeaseId:  "nml_1",
				MigrationFenceSeq: 2,
				Revoke:            true,
			},
		},
		{
			name: "sync_insert_second_lease_preserves_sibling",
			setup: func(s *Store) {
				s.leases["ins_multi"] = map[string]*Record{
					"nml_a": {LeaseID: "nml_a", MigrationID: "mig_a", InstanceID: "ins_multi", FenceSeq: 3},
				}
			},
			req: &tunnelv1.SyncMigrationLease{
				InstanceId:        "ins_multi",
				MigrationId:       "mig_b",
				MigrationLeaseId:  "nml_b",
				MigrationFenceSeq: 4,
			},
		},
		{
			name: "revoke_one_of_two_leases_preserves_both_and_sibling_revoked",
			setup: func(s *Store) {
				s.leases["ins_multi"] = map[string]*Record{
					"nml_a": {LeaseID: "nml_a", MigrationID: "mig_a", InstanceID: "ins_multi", FenceSeq: 3},
					"nml_b": {LeaseID: "nml_b", MigrationID: "mig_b", InstanceID: "ins_multi", FenceSeq: 5},
				}
				s.revokedFences["ins_multi"] = map[string]uint64{"nml_old": 1}
			},
			req: &tunnelv1.SyncMigrationLease{
				InstanceId:        "ins_multi",
				MigrationId:       "mig_a",
				MigrationLeaseId:  "nml_a",
				MigrationFenceSeq: 4,
				Revoke:            true,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wal := &borrowedSpyWAL{spyWAL: &spyWAL{saveErr: walErr}}
			s := NewStore("node")
			s.wal = wal
			tc.setup(s)

			leasesWasNil := s.leases == nil
			revokedWasNil := s.revokedFences == nil
			var beforeL map[string]map[string]*Record
			var beforeR map[string]map[string]uint64
			if !leasesWasNil {
				beforeL = cloneLeaseMap(s.leases)
			}
			if !revokedWasNil {
				beforeR = cloneRevokedMap(s.revokedFences)
			}

			if err := s.SyncContext(ctx, tc.req); !errors.Is(err, walErr) {
				t.Fatalf("expected walErr, got %v", err)
			}
			if (s.leases == nil) != leasesWasNil || (s.revokedFences == nil) != revokedWasNil {
				t.Fatalf("top-level nil parity mismatch: leasesNil=%v want=%v, revokedNil=%v want=%v",
					s.leases == nil, leasesWasNil, s.revokedFences == nil, revokedWasNil)
			}
			if !leasesWasNil && !reflect.DeepEqual(s.leases, beforeL) {
				t.Fatalf("leases rollback mismatch: got %#v want %#v", s.leases, beforeL)
			}
			if !revokedWasNil && !reflect.DeepEqual(s.revokedFences, beforeR) {
				t.Fatalf("revoked rollback mismatch: got %#v want %#v", s.revokedFences, beforeR)
			}
		})
	}
}

func TestStoreLoadFromStoreRejectsNilRecordWithoutMutation(t *testing.T) {
	ctx := context.Background()
	badSnap := WALSnapshot{
		Version: 1,
		ActiveMigrationLeases: map[string]map[string]*Record{
			"ins_bad": {"nml_bad": nil},
		},
	}

	for _, tc := range []struct {
		name string
		wal  WALStore
	}{
		{"normal_wal", &spyWAL{loadSnap: badSnap}},
		{"borrowed_wal", &borrowedSpyWAL{spyWAL: &spyWAL{loadSnap: badSnap}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			origWAL := &verifyingBorrowedSpyWAL{spyWAL: &spyWAL{}}
			s := NewStore("node")
			if err := s.LoadFromStore(ctx, origWAL); err != nil {
				t.Fatal(err)
			}
			if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
				InstanceId:        "ins_keep",
				MigrationId:       "mig_keep",
				MigrationLeaseId:  "nml_keep",
				MigrationFenceSeq: 9,
			}); err != nil {
				t.Fatal(err)
			}

			if err := s.LoadFromStore(ctx, tc.wal); err == nil {
				t.Fatalf("expected LoadFromStore to reject nil *Record snapshot")
			}

			if s.wal != origWAL {
				t.Fatalf("LoadFromStore mutated s.wal on validation failure")
			}
			if s.walLoadErr != nil {
				t.Fatalf("LoadFromStore set walLoadErr on reload failure over valid WAL: %v", s.walLoadErr)
			}
			rec, ok := s.Get("ins_keep", "nml_keep")
			if !ok || rec.FenceSeq != 9 {
				t.Fatalf("LoadFromStore mutated prior leases on failure: ok=%v rec=%+v", ok, rec)
			}
			if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
				InstanceId:        "ins_keep",
				MigrationId:       "mig_keep",
				MigrationLeaseId:  "nml_keep",
				MigrationFenceSeq: 10,
			}); err != nil {
				t.Fatalf("store with valid prior WAL must keep working after failed reload: %v", err)
			}
		})
	}

	t.Run("reload_load_error_over_valid_wal_preserves_prior_state", func(t *testing.T) {
		origWAL := &verifyingBorrowedSpyWAL{spyWAL: &spyWAL{}}
		s := NewStore("node")
		if err := s.LoadFromStore(ctx, origWAL); err != nil {
			t.Fatal(err)
		}
		if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_keep",
			MigrationId:       "mig_keep",
			MigrationLeaseId:  "nml_keep",
			MigrationFenceSeq: 4,
		}); err != nil {
			t.Fatal(err)
		}
		loadErr := errors.New("io error")
		if err := s.LoadFromStore(ctx, &spyWAL{loadErr: loadErr}); !errors.Is(err, loadErr) {
			t.Fatalf("expected loadErr, got %v", err)
		}
		if s.wal != origWAL || s.walLoadErr != nil {
			t.Fatalf("failed reload over valid WAL corrupted wal/walLoadErr: walMatch=%v err=%v", s.wal == origWAL, s.walLoadErr)
		}
		if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_keep",
			MigrationId:       "mig_keep",
			MigrationLeaseId:  "nml_keep",
			MigrationFenceSeq: 5,
		}); err != nil {
			t.Fatalf("subsequent sync after failed reload over valid WAL failed: %v", err)
		}
	})
}

func TestStoreInitialLoadFailureFailsClosedUntilValidReload(t *testing.T) {
	ctx := context.Background()
	loadErr := errors.New("not a directory")
	badSnap := WALSnapshot{
		Version: 1,
		ActiveMigrationLeases: map[string]map[string]*Record{
			"ins_bad": {"nml_bad": nil},
		},
	}

	for _, tc := range []struct {
		name string
		wal  WALStore
	}{
		{"initial_wal_load_error", &spyWAL{loadErr: loadErr}},
		{"initial_nil_record_snapshot", &borrowedSpyWAL{spyWAL: &spyWAL{loadSnap: badSnap}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewStore("node")
			if err := s.LoadFromStore(ctx, tc.wal); err == nil {
				t.Fatalf("expected initial LoadFromStore error")
			}

			syncReq := &tunnelv1.SyncMigrationLease{
				RequestId:         "req-sync-fail",
				InstanceId:        "ins_fc",
				MigrationId:       "mig_fc",
				MigrationLeaseId:  "nml_fc",
				MigrationFenceSeq: 2,
			}
			if err := s.SyncContext(ctx, syncReq); err == nil {
				t.Fatalf("expected SyncContext to fail closed after initial WAL load error")
			}
			revokeReq := &tunnelv1.SyncMigrationLease{
				RequestId:         "req-revoke-fail",
				InstanceId:        "ins_fc",
				MigrationId:       "mig_fc",
				MigrationLeaseId:  "nml_fc",
				MigrationFenceSeq: 3,
				Revoke:            true,
			}
			if err := s.SyncContext(ctx, revokeReq); err == nil {
				t.Fatalf("expected revoke SyncContext to fail closed after initial WAL load error")
			}
			msg := HandleSync(ctx, s, syncReq)
			res := msg.GetSyncMigrationLeaseResult()
			if res == nil || res.GetOk() || res.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
				t.Fatalf("expected HandleSync MIGRATION_LEASE_SYNC_FAILED, got %+v", res)
			}
			if _, ok := s.Get("ins_fc", "nml_fc"); ok {
				t.Fatalf("failed-closed store must not record in-memory leases")
			}
			s.mu.RLock()
			leasesLen := len(s.leases)
			revokedLen := len(s.revokedFences)
			s.mu.RUnlock()
			if leasesLen != 0 || revokedLen != 0 {
				t.Fatalf("failed-closed store mutated maps: leases=%d revoked=%d", leasesLen, revokedLen)
			}

			if err := s.LoadFromStore(ctx, &spyWAL{loadErr: errors.New("still broken")}); err == nil {
				t.Fatalf("expected second failing LoadFromStore to fail")
			}
			if err := s.SyncContext(ctx, syncReq); err == nil {
				t.Fatalf("store must remain fail-closed after repeated failed LoadFromStore")
			}

			goodWAL := &verifyingBorrowedSpyWAL{spyWAL: &spyWAL{}}
			if err := s.LoadFromStore(ctx, goodWAL); err != nil {
				t.Fatalf("valid LoadFromStore recovery failed: %v", err)
			}
			if err := s.SyncContext(ctx, syncReq); err != nil {
				t.Fatalf("SyncContext after valid reload failed: %v", err)
			}
			if err := s.SyncContext(ctx, revokeReq); err != nil {
				t.Fatalf("revoke after valid reload failed: %v", err)
			}
		})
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

type fakeStorageSealProber struct {
	calls int
	resp  *tunnelv1.ProbeInstanceStorageSealResponse
	err   error
}

func (f *fakeStorageSealProber) InspectInstanceResourcesReadOnly(_ context.Context, _ *tunnelv1.ProbeInstanceStorageSealRequest) (*tunnelv1.ProbeInstanceStorageSealResponse, error) {
	f.calls++
	return f.resp, f.err
}

func TestHandleProbeFailClosedAndValidation(t *testing.T) {
	ctx := context.Background()

	t.Run("nil_prober_fails_closed_with_unsupported", func(t *testing.T) {
		msg := HandleProbe(ctx, nil, "k8s_readonly_probe", &tunnelv1.ProbeInstanceStorageSealRequest{
			RequestId:  "probe-nil-1",
			InstanceId: "ins_1",
		})
		res := msg.GetProbeInstanceStorageSealResult()
		if res == nil || res.GetOk() || res.GetRequestId() != "probe-nil-1" || res.GetErrorCode() != "STORAGE_SEAL_PROBER_UNSUPPORTED" {
			t.Fatalf("expected fail-closed STORAGE_SEAL_PROBER_UNSUPPORTED, got %+v", res)
		}
		if res.GetStorageSealMode() != "" {
			t.Fatalf("nil prober must not fabricate storage_seal_mode, got %q", res.GetStorageSealMode())
		}
	})

	for _, tc := range []struct {
		name   string
		prober StorageSealProber
		req    *tunnelv1.ProbeInstanceStorageSealRequest
	}{
		{name: "nil_request_with_nil_prober", prober: nil, req: nil},
		{name: "nil_request_with_prober", prober: &fakeStorageSealProber{resp: &tunnelv1.ProbeInstanceStorageSealResponse{Ok: true}}, req: nil},
		{name: "empty_instance_id_with_nil_prober", prober: nil, req: &tunnelv1.ProbeInstanceStorageSealRequest{RequestId: "r-empty", InstanceId: ""}},
		{name: "whitespace_instance_id_with_prober", prober: &fakeStorageSealProber{resp: &tunnelv1.ProbeInstanceStorageSealResponse{Ok: true}}, req: &tunnelv1.ProbeInstanceStorageSealRequest{RequestId: "r-ws", InstanceId: "   \t\n "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := HandleProbe(ctx, tc.prober, "k8s_readonly_probe", tc.req)
			res := msg.GetProbeInstanceStorageSealResult()
			if res == nil || res.GetOk() || res.GetErrorCode() != "PROBE_FAILED: instance_id is required" {
				t.Fatalf("expected PROBE_FAILED instance_id required, got %+v", res)
			}
			if res.GetRequestId() != tc.req.GetRequestId() {
				t.Fatalf("request_id mismatch: got %q want %q", res.GetRequestId(), tc.req.GetRequestId())
			}
			if fp, ok := tc.prober.(*fakeStorageSealProber); ok && fp.calls != 0 {
				t.Fatalf("invalid request must not invoke prober, got calls=%d", fp.calls)
			}
		})
	}

	t.Run("prober_error_and_nil_response_fail_closed", func(t *testing.T) {
		errProber := &fakeStorageSealProber{err: errors.New("apiserver down")}
		msg := HandleProbe(ctx, errProber, "k8s_readonly_probe", &tunnelv1.ProbeInstanceStorageSealRequest{
			RequestId:  "probe-err",
			InstanceId: "ins_1",
		})
		res := msg.GetProbeInstanceStorageSealResult()
		if res == nil || res.GetOk() || res.GetRequestId() != "probe-err" || res.GetErrorCode() != "PROBE_FAILED: apiserver down" {
			t.Fatalf("expected PROBE_FAILED error, got %+v", res)
		}

		nilRespProber := &fakeStorageSealProber{resp: nil, err: nil}
		msg2 := HandleProbe(ctx, nilRespProber, "k8s_readonly_probe", &tunnelv1.ProbeInstanceStorageSealRequest{
			RequestId:  "probe-nil-resp",
			InstanceId: "ins_1",
		})
		res2 := msg2.GetProbeInstanceStorageSealResult()
		if res2 == nil || res2.GetOk() || res2.GetRequestId() != "probe-nil-resp" || res2.GetErrorCode() != "PROBE_FAILED: " {
			t.Fatalf("expected PROBE_FAILED on nil response, got %+v", res2)
		}
	})

	t.Run("prober_success_propagates_request_id_and_default_mode", func(t *testing.T) {
		okProber := &fakeStorageSealProber{
			resp: &tunnelv1.ProbeInstanceStorageSealResponse{
				Ok:                true,
				CrExists:          true,
				PvcExists:         true,
				OwnershipVerified: true,
			},
		}
		msg := HandleProbe(ctx, okProber, "k8s_readonly_probe", &tunnelv1.ProbeInstanceStorageSealRequest{
			RequestId:  "probe-ok",
			InstanceId: "ins_1",
		})
		res := msg.GetProbeInstanceStorageSealResult()
		if res == nil || !res.GetOk() || res.GetRequestId() != "probe-ok" || res.GetStorageSealMode() != "k8s_readonly_probe" || !res.GetOwnershipVerified() {
			t.Fatalf("expected ok probe response, got %+v", res)
		}
	})
}
