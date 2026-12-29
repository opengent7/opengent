package nodeagent

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type captureSender struct {
	mu   sync.Mutex
	msgs []*tunnelv1.AgentMessage
}

func (s *captureSender) Send(_ context.Context, msg *tunnelv1.AgentMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.msgs = append(s.msgs, msg)
	return nil
}

type fakeSealer struct {
	acquireDigest string
	verifyDigest  string
	verifyCalls   int
	releaseCalls  int
}

func (f *fakeSealer) AcquireSeal(_ context.Context, _ *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error) {
	return SourceVolumeSealReport{
		VolumeTreeDigest: f.acquireDigest,
		ReadOnlySealed:   true,
		AllVolumesUnmod:  true,
		SealedBootEpoch:  "boot-1",
	}, nil
}

func (f *fakeSealer) VerifyDigest(_ context.Context, _ *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error) {
	f.verifyCalls++
	return SourceVolumeSealReport{
		VolumeTreeDigest: f.verifyDigest,
		ReadOnlySealed:   true,
		AllVolumesUnmod:  f.verifyDigest == f.acquireDigest,
	}, nil
}

func (f *fakeSealer) ReleaseSeal(_ context.Context, _ *tunnelv1.VerifySourceVolumeSeal) error {
	f.releaseCalls++
	return nil
}

func TestNormalizeLinuxMachineID(t *testing.T) {
	got := NormalizeLinuxMachineID("  01234567-89AB-CDEF-0123-456789abcdef\n")
	if got != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("got %q", got)
	}
	if bad := NormalizeLinuxMachineID("short"); bad != "" {
		t.Fatalf("expected empty for short id, got %q", bad)
	}
}

func TestMigrationLeaseWALAndSealVerification(t *testing.T) {
	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := &Agent{logger: logger}
	a.SetStateDir(dir)
	sender := &captureSender{}
	a.SetSender(sender)
	sealer := &fakeSealer{acquireDigest: "sha256:aaa", verifyDigest: "sha256:bbb"}
	a.SetMigrationHandlers(nil, sealer)

	ctx := context.Background()
	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
			SyncMigrationLease: &tunnelv1.SyncMigrationLease{
				RequestId:          "req-1",
				InstanceId:         "ins_1",
				MigrationId:        "mig_1",
				MigrationLeaseId:   "nml_1",
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
				MigrationFenceSeq:  5,
			},
		},
	})
	if len(sender.msgs) != 1 || !sender.msgs[0].GetSyncMigrationLeaseResult().GetOk() {
		t.Fatalf("expected sync lease ok, got %+v", sender.msgs)
	}

	reloaded := NewMigrationLeaseStore()
	if err := reloaded.LoadFromDir(dir); err != nil {
		t.Fatalf("LoadFromDir: %v", err)
	}
	rec, ok := reloaded.Get("ins_1", "nml_1")
	if !ok || rec.FenceSeq != 5 {
		t.Fatalf("reloaded lease = %+v ok=%v", rec, ok)
	}

	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
			SyncMigrationLease: &tunnelv1.SyncMigrationLease{
				RequestId:          "req-stale",
				InstanceId:         "ins_1",
				MigrationId:        "mig_1",
				MigrationLeaseId:   "nml_1",
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
				MigrationFenceSeq:  3,
			},
		},
	})
	if sender.msgs[1].GetSyncMigrationLeaseResult().GetOk() {
		t.Fatalf("expected stale fence seq to be rejected")
	}

	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
			VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
				OperationId:          "opr_1.1",
				InstanceId:           "ins_1",
				MigrationId:          "mig_1",
				MigrationLeaseId:     "nml_1",
				MigrationLeaseRole:   tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
				MigrationFenceSeq:    5,
				ExpectedVolumeDigest: "sha256:aaa",
				Action:               tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_VERIFY_DIGEST,
			},
		},
	})
	res := sender.msgs[2].GetResult()
	if res == nil || res.GetOk() || res.GetErrorCode() != "SOURCE_VOLUME_MODIFIED_POST_CUTOVER" {
		t.Fatalf("expected SOURCE_VOLUME_MODIFIED_POST_CUTOVER, got %+v", res)
	}
	if sealer.verifyCalls != 1 {
		t.Fatalf("expected live verify call, got %d", sealer.verifyCalls)
	}

	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
			SyncMigrationLease: &tunnelv1.SyncMigrationLease{
				RequestId:         "req-stale-revoke",
				InstanceId:        "ins_1",
				MigrationId:       "mig_1",
				MigrationLeaseId:  "nml_1",
				MigrationFenceSeq: 4,
				Revoke:            true,
			},
		},
	})
	if sender.msgs[3].GetSyncMigrationLeaseResult().GetOk() {
		t.Fatalf("expected stale revoke with lower fence to be rejected")
	}

	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
			SyncMigrationLease: &tunnelv1.SyncMigrationLease{
				RequestId:         "req-revoke-ok",
				InstanceId:        "ins_1",
				MigrationId:       "mig_1",
				MigrationLeaseId:  "nml_1",
				MigrationFenceSeq: 6,
				Revoke:            true,
			},
		},
	})
	if !sender.msgs[4].GetSyncMigrationLeaseResult().GetOk() {
		t.Fatalf("expected valid revoke to succeed")
	}

	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
			SyncMigrationLease: &tunnelv1.SyncMigrationLease{
				RequestId:          "req-resurrect-stale",
				InstanceId:         "ins_1",
				MigrationId:        "mig_1",
				MigrationLeaseId:   "nml_1",
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
				MigrationFenceSeq:  6,
			},
		},
	})
	if sender.msgs[5].GetSyncMigrationLeaseResult().GetOk() {
		t.Fatalf("expected stale sync at/below revoked fence to be rejected")
	}

	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
			VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
				OperationId:        "opr_rev.1",
				InstanceId:         "ins_1",
				MigrationId:        "mig_1",
				MigrationLeaseId:   "nml_1",
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
				MigrationFenceSeq:  6,
				Action:             tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_RELEASE,
			},
		},
	})
	revRes := sender.msgs[6].GetResult()
	if revRes == nil || revRes.GetOk() || revRes.GetErrorCode() != "STALE_MIGRATION_FENCE_SEQ" {
		t.Fatalf("expected STALE_MIGRATION_FENCE_SEQ for revoked lease release, got %+v", revRes)
	}
	if sealer.releaseCalls != 0 {
		t.Fatalf("revoked lease must not invoke ReleaseSeal, got %d calls", sealer.releaseCalls)
	}

	sealerBind := &fakeSealer{acquireDigest: "sha256:x", verifyDigest: "sha256:x"}
	a.SetMigrationHandlers(nil, sealerBind)
	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
			SyncMigrationLease: &tunnelv1.SyncMigrationLease{
				RequestId:              "req-bind",
				InstanceId:             "ins_bind",
				MigrationId:            "mig_bind",
				MigrationLeaseId:       "nml_bind",
				MigrationLeaseRole:     tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
				MigrationFenceSeq:      2,
				ExpectedDataGeneration: 7,
				ExpectedDataOwnerOpId:  "op-A",
			},
		},
	})
	for _, tc := range []struct {
		gen    int32
		owner  string
		action tunnelv1.SourceSealAction
	}{
		{0, "", tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE},
		{7, "", tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_VERIFY_DIGEST},
		{0, "op-A", tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_RELEASE},
		{8, "op-A", tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_VERIFY_DIGEST},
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
					MigrationFenceSeq:      2,
					ExpectedDataGeneration: tc.gen,
					ExpectedDataOwnerOpId:  tc.owner,
					Action:                 tc.action,
				},
			},
		})
		res := sender.msgs[before].GetResult()
		if res == nil || res.GetOk() || res.GetErrorCode() != "SOURCE_IDENTITY_MISMATCH" {
			t.Fatalf("expected SOURCE_IDENTITY_MISMATCH for %+v, got %+v", tc, res)
		}
	}
	if sealerBind.verifyCalls != 0 || sealerBind.releaseCalls != 0 {
		t.Fatalf("omitted/wrong identity must never invoke nodeagent sealer, got verify=%d release=%d", sealerBind.verifyCalls, sealerBind.releaseCalls)
	}

	t.Run("authorize_delete_and_wal_preserves_migration_fields", func(t *testing.T) {
		s := NewMigrationLeaseStore()
		req := &tunnelv1.DeleteInstance{
			OperationId:        "opr_ndel.1",
			InstanceId:         "ins_ndel",
			MigrationId:        "mig_ndel",
			MigrationLeaseId:   "nml_ndel",
			MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
			MigrationFenceSeq:  3,
		}
		if code, err := s.AuthorizeDelete(req); err == nil || code != "MIGRATION_LEASE_NOT_ACTIVE" {
			t.Fatalf("expected MIGRATION_LEASE_NOT_ACTIVE, got code=%q err=%v", code, err)
		}
		if err := s.Sync(&tunnelv1.SyncMigrationLease{
			InstanceId:         "ins_ndel",
			MigrationId:        "mig_ndel",
			MigrationLeaseId:   "nml_ndel",
			MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
			MigrationFenceSeq:  3,
		}); err != nil {
			t.Fatal(err)
		}
		if code, err := s.AuthorizeDelete(req); err != nil || code != "" {
			t.Fatalf("expected authorized delete, got code=%q err=%v", code, err)
		}
		orig := &tunnelv1.OperationResult{
			OperationId:           "opr_ndel.1",
			Ok:                    true,
			StorageAbsentVerified: true,
			MigrationId:           "mig_ndel",
			MigrationLeaseRole:    tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
			MigrationFenceSeq:     3,
		}
		replayed := toStoredResult(orig, 3).toProto()
		if replayed.GetMigrationId() != "mig_ndel" || replayed.GetMigrationLeaseRole() != orig.GetMigrationLeaseRole() ||
			replayed.GetMigrationFenceSeq() != 3 || !replayed.GetStorageAbsentVerified() {
			t.Fatalf("storedResult lost migration fields: %+v", replayed)
		}
	})
}

type blockingDeleteDockerProvider struct {
	*fakeProvider
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingDeleteDockerProvider) Delete(ctx context.Context, id string, keepVolume bool) error {
	b.once.Do(func() {
		if b.entered != nil {
			close(b.entered)
		}
		if b.release != nil {
			<-b.release
		}
	})
	return b.fakeProvider.Delete(ctx, id, keepVolume)
}

func (b *blockingDeleteDockerProvider) VerifyStorageAbsent(context.Context, string) (bool, error) {
	return true, nil
}

func TestNodeAgentMigrationDeleteSerializationAndErrorMetadata(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	prov := &blockingDeleteDockerProvider{
		fakeProvider: newFake(),
		entered:      make(chan struct{}),
		release:      make(chan struct{}),
	}
	prov.instances["ins_race"] = docker.StateStopped
	a := New(prov, "", logger)
	a.SetStateDir(dir)
	sender := &captureSender{}
	a.SetSender(sender)

	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
			SyncMigrationLease: &tunnelv1.SyncMigrationLease{
				RequestId:          "sync-race-1",
				InstanceId:         "ins_race",
				MigrationId:        "mig_race",
				MigrationLeaseId:   "nml_race",
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
				MigrationFenceSeq:  3,
			},
		},
	})

	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Delete{
			Delete: &tunnelv1.DeleteInstance{
				OperationId:        "opr_race.cleanup.1",
				InstanceId:         "ins_race",
				KeepVolume:         false,
				FenceSeq:           3,
				MigrationId:        "mig_race",
				MigrationLeaseId:   "nml_race",
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
				MigrationFenceSeq:  3,
			},
		},
	})
	select {
	case <-prov.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("delete did not enter provider")
	}

	revokeDone := make(chan struct{})
	go func() {
		defer close(revokeDone)
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:         "sync-race-revoke",
					InstanceId:        "ins_race",
					MigrationId:       "mig_race",
					MigrationLeaseId:  "nml_race",
					MigrationFenceSeq: 4,
					Revoke:            true,
				},
			},
		})
	}()

	select {
	case <-revokeDone:
		t.Fatal("revoke must block on instance op lock until in-flight migration delete finishes")
	case <-time.After(50 * time.Millisecond):
	}
	close(prov.release)
	select {
	case <-revokeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("revoke did not complete after delete released lock")
	}
	a.wg.Wait()

	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Delete{
			Delete: &tunnelv1.DeleteInstance{
				OperationId:        "opr_race.cleanup.2",
				InstanceId:         "ins_race",
				KeepVolume:         false,
				FenceSeq:           2,
				MigrationId:        "mig_race",
				MigrationLeaseId:   "nml_race",
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
				MigrationFenceSeq:  3,
			},
		},
	})
	a.wg.Wait()

	var sawSupersededWithMeta bool
	sender.mu.Lock()
	for _, msg := range sender.msgs {
		if r := msg.GetResult(); r != nil && r.GetOperationId() == "opr_race.cleanup.2" {
			if !r.GetOk() && r.GetErrorCode() == "ATTEMPT_SUPERSEDED" &&
				r.GetMigrationId() == "mig_race" &&
				r.GetMigrationLeaseRole() == tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP &&
				r.GetMigrationFenceSeq() == 3 {
				sawSupersededWithMeta = true
			}
		}
	}
	sender.mu.Unlock()
	if !sawSupersededWithMeta {
		t.Fatalf("ATTEMPT_SUPERSEDED early-exit delete result lost migration metadata: %+v", sender.msgs)
	}
}
