package operator

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type opCaptureSender struct {
	mu   sync.Mutex
	msgs []*tunnelv1.AgentMessage
}

func (s *opCaptureSender) Send(_ context.Context, msg *tunnelv1.AgentMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.msgs = append(s.msgs, msg)
	return nil
}

type fakeOpSealer struct {
	identityMismatch bool
	releaseReport    *SourceVolumeSealReport
	acquireCalls     int
	verifyCalls      int
	releaseCalls     int
}

func (f *fakeOpSealer) AcquireSeal(_ context.Context, _ *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error) {
	f.acquireCalls++
	return SourceVolumeSealReport{VolumeTreeDigest: "sha256:k8s", ReadOnlySealed: true, SealedCRUID: "cr-uid-1"}, nil
}

func (f *fakeOpSealer) VerifyDigest(_ context.Context, _ *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error) {
	f.verifyCalls++
	return SourceVolumeSealReport{IdentityMismatch: f.identityMismatch, ErrorMessage: "CR UID changed"}, nil
}

func (f *fakeOpSealer) ReleaseSeal(_ context.Context, _ *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error) {
	f.releaseCalls++
	if f.releaseReport != nil {
		return *f.releaseReport, nil
	}
	return SourceVolumeSealReport{SealedCRUID: "cr-uid-1"}, nil
}

type fakeOpProber struct {
	calls int
	resp  *tunnelv1.ProbeInstanceStorageSealResponse
	err   error
}

func (f *fakeOpProber) InspectInstanceResourcesReadOnly(_ context.Context, req *tunnelv1.ProbeInstanceStorageSealRequest) (*tunnelv1.ProbeInstanceStorageSealResponse, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	if f.resp != nil {
		cp := proto.Clone(f.resp).(*tunnelv1.ProbeInstanceStorageSealResponse)
		cp.RequestId = req.GetRequestId()
		return cp, nil
	}
	return &tunnelv1.ProbeInstanceStorageSealResponse{
		RequestId:       req.GetRequestId(),
		Ok:              true,
		StorageSealMode: "k8s_readonly_probe",
	}, nil
}

func TestOperatorMigrationLeaseAndSealHandlers(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := &Agent{logger: logger}
	sender := &opCaptureSender{}
	a.SetSender(sender)
	prober := &fakeOpProber{}
	a.SetMigrationHandlers(prober, &fakeOpSealer{identityMismatch: true})

	ctx := context.Background()
	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
			SyncMigrationLease: &tunnelv1.SyncMigrationLease{
				RequestId:          "kreq-1",
				InstanceId:         "ins_k1",
				MigrationId:        "mig_k1",
				MigrationLeaseId:   "nml_k1",
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
				MigrationFenceSeq:  2,
			},
		},
	})
	a.Wait()
	if len(sender.msgs) != 1 || !sender.msgs[0].GetSyncMigrationLeaseResult().GetOk() {
		t.Fatalf("expected sync lease ok, got %+v", sender.msgs)
	}

	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
			ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
				RequestId:  "probe-1",
				InstanceId: "ins_k1",
			},
		},
	})
	a.Wait()
	if len(sender.msgs) != 2 || !sender.msgs[1].GetProbeInstanceStorageSealResult().GetOk() {
		t.Fatalf("expected probe ok, got %+v", sender.msgs)
	}

	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
			VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
				OperationId:        "opr_k1.1",
				InstanceId:         "ins_k1",
				MigrationId:        "mig_k1",
				MigrationLeaseId:   "nml_k1",
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
				MigrationFenceSeq:  2,
				Action:             tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_VERIFY_DIGEST,
			},
		},
	})
	a.Wait()
	res := sender.msgs[2].GetResult()
	if res == nil || res.GetOk() || res.GetErrorCode() != "SOURCE_IDENTITY_MISMATCH" {
		t.Fatalf("expected SOURCE_IDENTITY_MISMATCH, got %+v", res)
	}
	if prober.calls != 1 {
		t.Fatalf("expected explicit fake prober to be invoked once, got %d", prober.calls)
	}
}

func TestOperatorProbeNilProberFailsClosed(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := &Agent{logger: logger}
	sender := &opCaptureSender{}
	a.SetSender(sender)

	ctx := context.Background()
	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
			ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
				RequestId:  "probe-nil",
				InstanceId: "ins_k1",
			},
		},
	})
	a.Wait()
	if len(sender.msgs) != 1 {
		t.Fatalf("expected 1 probe response, got %d", len(sender.msgs))
	}
	res := sender.msgs[0].GetProbeInstanceStorageSealResult()
	if res == nil || res.GetOk() || res.GetRequestId() != "probe-nil" || res.GetErrorCode() != "STORAGE_SEAL_PROBER_UNSUPPORTED" {
		t.Fatalf("expected fail-closed STORAGE_SEAL_PROBER_UNSUPPORTED when prober is nil, got %+v", res)
	}
}

type failingMigrationLeaseWAL struct {
	err error
}

func (f *failingMigrationLeaseWAL) Load(context.Context) (MigrationLeaseWALSnapshot, error) {
	return MigrationLeaseWALSnapshot{}, nil
}

func (f *failingMigrationLeaseWAL) Save(context.Context, MigrationLeaseWALSnapshot) error {
	return f.err
}

func TestOperatorMigrationLeaseWALPersistenceAcrossRestart(t *testing.T) {
	ctx := context.Background()

	t.Run("configmap_wal_persists_revoked_fence_across_restart", func(t *testing.T) {
		scheme := runtime.NewScheme()
		if err := corev1.AddToScheme(scheme); err != nil {
			t.Fatal(err)
		}
		k8sCli := fake.NewClientBuilder().WithScheme(scheme).Build()

		wal1 := NewConfigMapMigrationLeaseWALStore(k8sCli, k8sCli, "opengent-system", DefaultMigrationLeaseConfigMap).WithLeaderContext(ctx)
		s1 := NewMigrationLeaseStore()
		if err := s1.LoadFromStore(ctx, wal1); err != nil {
			t.Fatalf("LoadFromStore: %v", err)
		}
		if err := s1.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_cm1",
			MigrationId:       "mig_cm1",
			MigrationLeaseId:  "nml_cm1",
			MigrationFenceSeq: 4,
			Revoke:            true,
		}); err != nil {
			t.Fatalf("SyncContext revoke: %v", err)
		}

		wal2 := NewConfigMapMigrationLeaseWALStore(k8sCli, k8sCli, "opengent-system", DefaultMigrationLeaseConfigMap).WithLeaderContext(ctx)
		s2 := NewMigrationLeaseStore()
		if err := s2.LoadFromStore(ctx, wal2); err != nil {
			t.Fatalf("restart LoadFromStore: %v", err)
		}
		err := s2.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_cm1",
			MigrationId:       "mig_cm1",
			MigrationLeaseId:  "nml_cm1",
			MigrationFenceSeq: 4,
		})
		if err == nil || !strings.Contains(err.Error(), "STALE_MIGRATION_FENCE_SEQ") {
			t.Fatalf("expected STALE_MIGRATION_FENCE_SEQ from ConfigMap WAL after restart, got %v", err)
		}
	})

	t.Run("wal_save_failure_does_not_mutate_memory", func(t *testing.T) {
		s := NewMigrationLeaseStore()
		walErr := errors.New("apiserver unavailable")
		if err := s.LoadFromStore(ctx, &failingMigrationLeaseWAL{err: walErr}); err != nil {
			t.Fatal(err)
		}
		err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_fail",
			MigrationId:       "mig_fail",
			MigrationLeaseId:  "nml_fail",
			MigrationFenceSeq: 1,
		})
		if !errors.Is(err, walErr) {
			t.Fatalf("expected WAL save error, got %v", err)
		}
		if _, ok := s.Get("ins_fail", "nml_fail"); ok {
			t.Fatal("failed WAL Save must not mutate in-memory leases")
		}
	})

	t.Run("revoked_fence_blocks_seal_actions_after_restart", func(t *testing.T) {
		scheme := runtime.NewScheme()
		if err := corev1.AddToScheme(scheme); err != nil {
			t.Fatal(err)
		}
		k8sCli := fake.NewClientBuilder().WithScheme(scheme).Build()
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		a1 := &Agent{logger: logger}
		if err := a1.SetMigrationLeaseStore(ctx, NewConfigMapMigrationLeaseWALStore(k8sCli, k8sCli, "opengent-system", DefaultMigrationLeaseConfigMap).WithLeaderContext(ctx)); err != nil {
			t.Fatal(err)
		}
		a1.SetSender(&opCaptureSender{})
		a1.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:          "rev-7",
					InstanceId:         "ins_rev",
					MigrationId:        "mig_rev",
					MigrationLeaseId:   "nml_rev",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
					MigrationFenceSeq:  7,
					Revoke:             true,
				},
			},
		})
		a1.Wait()

		a2 := &Agent{logger: logger}
		if err := a2.SetMigrationLeaseStore(ctx, NewConfigMapMigrationLeaseWALStore(k8sCli, k8sCli, "opengent-system", DefaultMigrationLeaseConfigMap).WithLeaderContext(ctx)); err != nil {
			t.Fatal(err)
		}
		sender := &opCaptureSender{}
		sealer := &fakeOpSealer{}
		a2.SetSender(sender)
		a2.SetMigrationHandlers(nil, sealer)
		a2.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
				VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
					OperationId:        "opr_rev.1",
					InstanceId:         "ins_rev",
					MigrationId:        "mig_rev",
					MigrationLeaseId:   "nml_rev",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
					MigrationFenceSeq:  7,
					Action:             tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_RELEASE,
				},
			},
		})
		a2.Wait()
		if len(sender.msgs) != 1 || sender.msgs[0].GetResult().GetOk() || sender.msgs[0].GetResult().GetErrorCode() != "STALE_MIGRATION_FENCE_SEQ" {
			t.Fatalf("expected STALE_MIGRATION_FENCE_SEQ rejection after restart, got %+v", sender.msgs)
		}
		if sealer.releaseCalls != 0 || sealer.acquireCalls != 0 || sealer.verifyCalls != 0 {
			t.Fatalf("revoked fence must never invoke sealer, got acquire=%d verify=%d release=%d", sealer.acquireCalls, sealer.verifyCalls, sealer.releaseCalls)
		}
	})

	t.Run("bound_identity_omitted_or_wrong_rejected_across_all_seal_actions", func(t *testing.T) {
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		a := &Agent{logger: logger}
		sender := &opCaptureSender{}
		sealer := &fakeOpSealer{}
		a.SetSender(sender)
		a.SetMigrationHandlers(nil, sealer)

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:              "bind-1",
					InstanceId:             "ins_bind",
					MigrationId:            "mig_bind",
					MigrationLeaseId:       "nml_bind",
					MigrationLeaseRole:     tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
					MigrationFenceSeq:      3,
					ExpectedDataGeneration: 7,
					ExpectedDataOwnerOpId:  "op-A",
				},
			},
		})
		a.Wait()
		for _, tc := range []struct {
			gen    int32
			owner  string
			action tunnelv1.SourceSealAction
		}{
			{0, "", tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE},
			{7, "", tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_VERIFY_DIGEST},
			{0, "op-A", tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_RELEASE},
			{8, "op-A", tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE},
			{7, "op-B", tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_RELEASE},
		} {
			before := len(sender.msgs)
			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
					VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
						OperationId:            "opr_bind.1",
						InstanceId:             "ins_bind",
						MigrationId:            "mig_bind",
						MigrationLeaseId:       "nml_bind",
						MigrationLeaseRole:     tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
						MigrationFenceSeq:      3,
						ExpectedDataGeneration: tc.gen,
						ExpectedDataOwnerOpId:  tc.owner,
						Action:                 tc.action,
					},
				},
			})
			a.Wait()
			res := sender.msgs[before].GetResult()
			if res == nil || res.GetOk() || res.GetErrorCode() != "SOURCE_IDENTITY_MISMATCH" {
				t.Fatalf("expected SOURCE_IDENTITY_MISMATCH for %+v, got %+v", tc, res)
			}
		}
		if sealer.acquireCalls != 0 || sealer.verifyCalls != 0 || sealer.releaseCalls != 0 {
			t.Fatalf("omitted/wrong identity must never invoke sealer, got acquire=%d verify=%d release=%d", sealer.acquireCalls, sealer.verifyCalls, sealer.releaseCalls)
		}
	})

	t.Run("release_receipt_populates_and_enforces_sealed_cr_uid", func(t *testing.T) {
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		a := &Agent{logger: logger}
		sender := &opCaptureSender{}
		sealer := &fakeOpSealer{}
		a.SetSender(sender)
		a.SetMigrationHandlers(nil, sealer)

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:          "rel-sync-1",
					InstanceId:         "ins_rel",
					MigrationId:        "mig_rel",
					MigrationLeaseId:   "nml_rel",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
					MigrationFenceSeq:  5,
					ExpectedCrUid:      "cr-uid-expected",
				},
			},
		})
		a.Wait()

		sealer.releaseReport = &SourceVolumeSealReport{SealedCRUID: ""}
		before := len(sender.msgs)
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
				VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
					OperationId:        "opr_rel.1",
					InstanceId:         "ins_rel",
					MigrationId:        "mig_rel",
					MigrationLeaseId:   "nml_rel",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
					MigrationFenceSeq:  5,
					Action:             tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_RELEASE,
				},
			},
		})
		a.Wait()
		res := sender.msgs[before].GetResult()
		if res == nil || res.GetOk() || res.GetErrorCode() != "SOURCE_IDENTITY_MISMATCH" {
			t.Fatalf("empty CR UID on release must fail closed, got %+v", res)
		}

		sealer.releaseReport = &SourceVolumeSealReport{SealedCRUID: "cr-uid-wrong"}
		before = len(sender.msgs)
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
				VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
					OperationId:        "opr_rel.2",
					InstanceId:         "ins_rel",
					MigrationId:        "mig_rel",
					MigrationLeaseId:   "nml_rel",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
					MigrationFenceSeq:  5,
					Action:             tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_RELEASE,
				},
			},
		})
		a.Wait()
		res = sender.msgs[before].GetResult()
		if res == nil || res.GetOk() || res.GetErrorCode() != "SOURCE_IDENTITY_MISMATCH" {
			t.Fatalf("mismatched CR UID on release must fail closed, got %+v", res)
		}

		sealer.releaseReport = &SourceVolumeSealReport{
			SealedCRUID:  "cr-uid-expected",
			SealedPVCUID: "pvc-uid-1",
			SealedPodUID: "pod-uid-1",
		}
		before = len(sender.msgs)
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
				VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
					OperationId:        "opr_rel.3",
					InstanceId:         "ins_rel",
					MigrationId:        "mig_rel",
					MigrationLeaseId:   "nml_rel",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
					MigrationFenceSeq:  5,
					Action:             tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_RELEASE,
				},
			},
		})
		a.Wait()
		res = sender.msgs[before].GetResult()
		if res == nil || !res.GetOk() || res.GetSealedCrUid() != "cr-uid-expected" || res.GetSealedPvcUid() != "pvc-uid-1" || res.GetSealedPodUid() != "pod-uid-1" {
			t.Fatalf("expected valid release receipt with UIDs, got %+v", res)
		}
	})

	t.Run("authorize_delete_and_stored_result_preserves_migration_fields", func(t *testing.T) {
		s := NewMigrationLeaseStore()
		req := &tunnelv1.DeleteInstance{
			OperationId:        "opr_del.1",
			InstanceId:         "ins_del",
			MigrationId:        "mig_del",
			MigrationLeaseId:   "nml_del",
			MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
			MigrationFenceSeq:  4,
		}
		if code, err := s.AuthorizeDelete(req); err == nil || code != "MIGRATION_LEASE_NOT_ACTIVE" {
			t.Fatalf("expected MIGRATION_LEASE_NOT_ACTIVE, got code=%q err=%v", code, err)
		}
		if err := s.Sync(&tunnelv1.SyncMigrationLease{
			InstanceId:         "ins_del",
			MigrationId:        "mig_del",
			MigrationLeaseId:   "nml_del",
			MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_CANDIDATE_RESTORE_ONLY,
			MigrationFenceSeq:  4,
		}); err != nil {
			t.Fatal(err)
		}
		if code, err := s.AuthorizeDelete(req); err == nil || code != "STALE_MIGRATION_FENCE_SEQ" {
			t.Fatalf("expected STALE_MIGRATION_FENCE_SEQ for mismatched role, got code=%q err=%v", code, err)
		}
		if err := s.Sync(&tunnelv1.SyncMigrationLease{
			InstanceId:         "ins_del",
			MigrationId:        "mig_del",
			MigrationLeaseId:   "nml_del",
			MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
			MigrationFenceSeq:  5,
		}); err != nil {
			t.Fatal(err)
		}
		req.MigrationFenceSeq = 5
		if code, err := s.AuthorizeDelete(req); err != nil || code != "" {
			t.Fatalf("expected authorized migration delete, got code=%q err=%v", code, err)
		}
		orig := &tunnelv1.OperationResult{
			OperationId:           "opr_del.1",
			Ok:                    true,
			StorageAbsentVerified: true,
			MigrationId:           "mig_del",
			MigrationLeaseRole:    tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
			MigrationFenceSeq:     5,
		}
		stored := toStoredOperatorResult(orig, 5, true)
		replayed := stored.toProto()
		if !sameResult(orig, replayed) || replayed.GetMigrationId() != "mig_del" || replayed.GetMigrationFenceSeq() != 5 {
			t.Fatalf("StoredOperatorResult lost migration fields: %+v", replayed)
		}
	})
}

type blockingOpDeleter struct {
	*fakeInstances
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingOpDeleter) DeleteFor(ctx context.Context, _, _, id, opID string, _ uint64) error {
	b.once.Do(func() {
		if b.entered != nil {
			close(b.entered)
		}
		if b.release != nil {
			<-b.release
		}
	})
	return b.Delete(ctx, id, opID)
}

func (b *blockingOpDeleter) WaitGoneFor(context.Context, string, string, string) (bool, error) {
	return true, nil
}

type failingOpResultStore struct {
	err error
}

func (f *failingOpResultStore) Load(context.Context) (ResultSnapshot, error) {
	return ResultSnapshot{}, nil
}

func (f *failingOpResultStore) Save(context.Context, ResultSnapshot) error {
	return f.err
}

func TestOperatorMigrationDeleteSerializationAndPersistErrorMetadata(t *testing.T) {
	ctx := context.Background()
	inst := &blockingOpDeleter{
		fakeInstances: newFake(),
		entered:       make(chan struct{}),
		release:       make(chan struct{}),
	}
	a := New(inst, nil, quietOpLog)
	if err := a.SetResultStore(ctx, &failingOpResultStore{err: errors.New("configmap write failed")}); err != nil {
		t.Fatal(err)
	}
	sender := &opCaptureSender{}
	a.SetSender(sender)

	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
			SyncMigrationLease: &tunnelv1.SyncMigrationLease{
				RequestId:          "op-sync-1",
				InstanceId:         "ins_op_race",
				MigrationId:        "mig_op_race",
				MigrationLeaseId:   "nml_op_race",
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
				MigrationFenceSeq:  5,
			},
		},
	})

	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Delete{
			Delete: &tunnelv1.DeleteInstance{
				OperationId:        "opr_op.cleanup.1",
				InstanceId:         "ins_op_race",
				KeepVolume:         false,
				FenceSeq:           5,
				MigrationId:        "mig_op_race",
				MigrationLeaseId:   "nml_op_race",
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
				MigrationFenceSeq:  5,
			},
		},
	})
	select {
	case <-inst.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("operator delete did not enter DeleteFor")
	}

	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
			SyncMigrationLease: &tunnelv1.SyncMigrationLease{
				RequestId:         "op-sync-revoke",
				InstanceId:        "ins_op_race",
				MigrationId:       "mig_op_race",
				MigrationLeaseId:  "nml_op_race",
				MigrationFenceSeq: 6,
				Revoke:            true,
			},
		},
	})

	revokeApplied := func() bool {
		sender.mu.Lock()
		defer sender.mu.Unlock()
		for _, msg := range sender.msgs {
			if r := msg.GetSyncMigrationLeaseResult(); r != nil && r.GetRequestId() == "op-sync-revoke" {
				return true
			}
		}
		return false
	}

	time.Sleep(50 * time.Millisecond)
	if revokeApplied() {
		t.Fatal("operator revoke must block on instance op lock until in-flight migration delete finishes")
	}
	close(inst.release)
	a.Wait()
	if !revokeApplied() {
		t.Fatal("operator revoke did not finish after delete completed")
	}

	var sawPersistErrWithMeta bool
	sender.mu.Lock()
	for _, msg := range sender.msgs {
		if r := msg.GetResult(); r != nil && r.GetOperationId() == "opr_op.cleanup.1" {
			if !r.GetOk() && r.GetErrorCode() == "STATE_PERSIST_ERROR" &&
				r.GetMigrationId() == "mig_op_race" &&
				r.GetMigrationLeaseRole() == tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP &&
				r.GetMigrationFenceSeq() == 5 {
				sawPersistErrWithMeta = true
			}
		}
	}
	sender.mu.Unlock()
	if !sawPersistErrWithMeta {
		t.Fatalf("STATE_PERSIST_ERROR on operator migration delete lost migration metadata: %+v", sender.msgs)
	}
}

func TestOperatorMigrationMetadataMatrixEnsureStopDelete(t *testing.T) {
	ctx := context.Background()

	findResult := func(sender *opCaptureSender, opID string) *tunnelv1.OperationResult {
		sender.mu.Lock()
		defer sender.mu.Unlock()
		for i := len(sender.msgs) - 1; i >= 0; i-- {
			if r := sender.msgs[i].GetResult(); r != nil && r.GetOperationId() == opID {
				return r
			}
		}
		return nil
	}

	countResults := func(sender *opCaptureSender, opID string) int {
		sender.mu.Lock()
		defer sender.mu.Unlock()
		n := 0
		for _, m := range sender.msgs {
			if r := m.GetResult(); r != nil && r.GetOperationId() == opID {
				n++
			}
		}
		return n
	}

	assertMeta := func(t *testing.T, r *tunnelv1.OperationResult, migID string, role tunnelv1.MigrationLeaseRole, fence uint64) {
		t.Helper()
		if r == nil {
			t.Fatal("missing OperationResult")
		}
		if r.GetMigrationId() != migID || r.GetMigrationLeaseRole() != role || r.GetMigrationFenceSeq() != fence {
			t.Fatalf("migration metadata mismatch: got (id=%q role=%v fence=%d), want (id=%q role=%v fence=%d)",
				r.GetMigrationId(), r.GetMigrationLeaseRole(), r.GetMigrationFenceSeq(), migID, role, fence)
		}
	}

	inst := newFake()
	a := New(inst, nil, quietOpLog)
	sender := &opCaptureSender{}
	a.SetSender(sender)

	ensRole := tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_CANDIDATE_ACTIVATE
	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Ensure{
			Ensure: &tunnelv1.EnsureInstance{
				OperationId:        "opr_op_ens.1",
				InstanceId:         "ins_opm1",
				FenceSeq:           2,
				MigrationId:        "mig_opm1",
				MigrationLeaseRole: ensRole,
				MigrationFenceSeq:  2,
			},
		},
	})
	a.wg.Wait()
	rEns := findResult(sender, "opr_op_ens.1")
	assertMeta(t, rEns, "mig_opm1", ensRole, 2)
	if !rEns.GetOk() {
		t.Fatalf("expected operator ensure ok, got %+v", rEns)
	}

	stopRole := tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_TEMP_CAPTURE
	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Stop{
			Stop: &tunnelv1.StopInstance{
				OperationId:           "opr_op_stop_rej.1",
				InstanceId:            "ins_opm1",
				FenceSeq:              3,
				RequireDurableStopAck: true,
				MigrationId:           "mig_opm1",
				MigrationLeaseRole:    stopRole,
				MigrationFenceSeq:     3,
			},
		},
	})
	a.wg.Wait()
	rStopRej := findResult(sender, "opr_op_stop_rej.1")
	assertMeta(t, rStopRej, "mig_opm1", stopRole, 3)
	if rStopRej.GetOk() || rStopRej.GetErrorCode() != "STOP_NOT_DISPATCHED" {
		t.Fatalf("expected STOP_NOT_DISPATCHED, got %+v", rStopRej)
	}

	beforeReplay := countResults(sender, "opr_op_stop_rej.1")
	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Stop{
			Stop: &tunnelv1.StopInstance{
				OperationId:           "opr_op_stop_rej.1",
				InstanceId:            "ins_opm1",
				FenceSeq:              3,
				RequireDurableStopAck: true,
				MigrationId:           "mig_opm1",
				MigrationLeaseRole:    stopRole,
				MigrationFenceSeq:     3,
			},
		},
	})
	a.wg.Wait()
	if got := countResults(sender, "opr_op_stop_rej.1"); got != beforeReplay+1 {
		t.Fatalf("duplicate stop replay emitted %d results, want 1", got-beforeReplay)
	}
	rStopCached := findResult(sender, "opr_op_stop_rej.1")
	if rStopCached == rStopRej {
		t.Fatalf("duplicate stop replay did not emit a new result message")
	}
	assertMeta(t, rStopCached, "mig_opm1", stopRole, 3)
	if rStopCached.GetOk() || rStopCached.GetErrorCode() != "STOP_NOT_DISPATCHED" {
		t.Fatalf("expected replayed STOP_NOT_DISPATCHED, got %+v", rStopCached)
	}

	if err := a.SetResultStore(ctx, &failingOpResultStore{err: errors.New("result store down")}); err != nil {
		t.Fatal(err)
	}
	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Stop{
			Stop: &tunnelv1.StopInstance{
				OperationId:           "opr_op_stop_persist.1",
				InstanceId:            "ins_opm1",
				FenceSeq:              4,
				RequireDurableStopAck: true,
				ExpectedRunOpId:       "opr_op_ens.1",
				MigrationId:           "mig_opm1",
				MigrationLeaseRole:    stopRole,
				MigrationFenceSeq:     4,
			},
		},
	})
	a.wg.Wait()
	rStopPersist := findResult(sender, "opr_op_stop_persist.1")
	assertMeta(t, rStopPersist, "mig_opm1", stopRole, 4)
	if rStopPersist.GetOk() || rStopPersist.GetErrorCode() != "STATE_PERSIST_ERROR" {
		t.Fatalf("expected STATE_PERSIST_ERROR on operator stop, got %+v", rStopPersist)
	}
}

func TestOperatorAsyncStopReconciliationPreservesMigrationMetadata(t *testing.T) {
	ctx := context.Background()
	role := tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY

	assertMetaOK := func(t *testing.T, r *tunnelv1.OperationResult, opID, migID string, wantRole tunnelv1.MigrationLeaseRole, fence uint64) {
		t.Helper()
		if r == nil || !r.GetOk() || r.GetOperationId() != opID {
			t.Fatalf("expected Ok=true result for %s, got %+v", opID, r)
		}
		if r.GetMigrationId() != migID || r.GetMigrationLeaseRole() != wantRole || r.GetMigrationFenceSeq() != fence {
			t.Fatalf("promoted operator stop lost migration metadata: got (id=%q role=%v fence=%d), want (id=%q role=%v fence=%d)",
				r.GetMigrationId(), r.GetMigrationLeaseRole(), r.GetMigrationFenceSeq(), migID, wantRole, fence)
		}
	}

	for _, tc := range []struct {
		name           string
		useStore       bool
		requireDurable bool
		deleteCR       bool
	}{
		{name: "durable_settled_stopped_cr", useStore: true, requireDurable: true, deleteCR: false},
		{name: "durable_missing_cr", useStore: true, requireDurable: true, deleteCR: true},
		{name: "in_memory_settled_stopped_cr", useStore: false, requireDurable: false, deleteCR: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := newFake()
			a := New(inst, nil, quietOpLog)
			var store *memOperatorResultStore
			if tc.useStore {
				store = &memOperatorResultStore{}
				if err := a.SetResultStore(ctx, store); err != nil {
					t.Fatal(err)
				}
			}
			sender := &opCaptureSender{}
			a.SetSender(sender)

			id := "ins_op_async_" + tc.name
			migID := "mig_op_async_" + tc.name
			stopOpID := "opr_op_async_stop.1"

			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_Ensure{
					Ensure: &tunnelv1.EnsureInstance{
						OperationId: "opr_op_async_run.1",
						InstanceId:  id,
						FenceSeq:    3,
					},
				},
			})
			a.wg.Wait()

			inst.mu.Lock()
			inst.stopErr = errors.New("apiserver timeout")
			inst.mu.Unlock()

			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_Stop{
					Stop: &tunnelv1.StopInstance{
						OperationId:           stopOpID,
						InstanceId:            id,
						FenceSeq:              9,
						RequireDurableStopAck: tc.requireDurable,
						ExpectedRunOpId:       "opr_op_async_run",
						MigrationId:           migID,
						MigrationLeaseRole:    role,
						MigrationFenceSeq:     9,
					},
				},
			})
			a.wg.Wait()

			inst.mu.Lock()
			inst.stopErr = nil
			if tc.deleteCR {
				delete(inst.items, id)
			} else {
				ai := inst.items[id]
				ai.Spec.Running = false
				ai.Spec.AttemptID = stopOpID
				ai.Status = v1alpha1.AgentInstanceStatus{
					Phase:             v1alpha1.PhaseStopped,
					ObservedAttemptID: stopOpID,
				}
			}
			inst.mu.Unlock()

			a.SetSender(&captureSender{failErr: context.DeadlineExceeded})
			a.Reconcile(ctx)

			if store != nil {
				store.mu.Lock()
				saved, ok := store.snap.Pending[id]
				store.mu.Unlock()
				if !ok || !saved.Ok || saved.OperationID != stopOpID {
					t.Fatalf("expected promoted durable stop in ResultStore, ok=%v saved=%+v", ok, saved)
				}
				if saved.MigrationID != migID ||
					tunnelv1.MigrationLeaseRole(saved.MigrationLeaseRole) != role ||
					saved.MigrationFenceSeq != 9 {
					t.Fatalf("durable ResultStore promoted stop lost migration metadata: %+v", saved)
				}

				restarted := New(inst, nil, quietOpLog)
				if err := restarted.SetResultStore(ctx, store); err != nil {
					t.Fatal(err)
				}
				replaySender := &captureSender{}
				restarted.SetSender(replaySender)
				restarted.ReplayResults(ctx, true)
				if len(replaySender.results) != 1 {
					t.Fatalf("expected 1 replayed result after restart, got %+v", replaySender.results)
				}
				assertMetaOK(t, replaySender.results[0], stopOpID, migID, role, 9)
			} else {
				replaySender := &captureSender{}
				a.SetSender(replaySender)
				a.ReplayResults(ctx, true)
				var promoted *tunnelv1.OperationResult
				for _, r := range replaySender.results {
					if r.GetOperationId() == stopOpID {
						promoted = r
					}
				}
				assertMetaOK(t, promoted, stopOpID, migID, role, 9)
			}
		})
	}
}
