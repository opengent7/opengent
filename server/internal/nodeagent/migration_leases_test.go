package nodeagent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/opengent7/opengent/server/internal/migrationlease"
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
	a.Wait()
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
	a.Wait()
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
	a.Wait()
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
	a.Wait()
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
	a.Wait()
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
	a.Wait()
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
	a.Wait()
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
	a.Wait()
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
		a.Wait()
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

	t.Run("file_wal_persists_revoked_fence_across_restart", func(t *testing.T) {
		walDir := t.TempDir()
		s1 := NewMigrationLeaseStore()
		if err := s1.LoadFromDir(walDir); err != nil {
			t.Fatalf("LoadFromDir: %v", err)
		}
		if err := s1.Sync(&tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_n1",
			MigrationId:       "mig_n1",
			MigrationLeaseId:  "nml_n1",
			MigrationFenceSeq: 2,
		}); err != nil {
			t.Fatalf("Sync active: %v", err)
		}
		if err := s1.Sync(&tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_n1",
			MigrationId:       "mig_n1",
			MigrationLeaseId:  "nml_n1",
			MigrationFenceSeq: 2,
			Revoke:            true,
		}); err != nil {
			t.Fatalf("Sync revoke: %v", err)
		}

		s2 := NewMigrationLeaseStore()
		if err := s2.LoadFromDir(walDir); err != nil {
			t.Fatalf("restart LoadFromDir: %v", err)
		}
		if _, ok := s2.Get("ins_n1", "nml_n1"); ok {
			t.Fatal("revoked lease must remain absent after restart")
		}
		err := s2.Sync(&tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_n1",
			MigrationId:       "mig_n1",
			MigrationLeaseId:  "nml_n1",
			MigrationFenceSeq: 2,
		})
		if err == nil || !strings.Contains(err.Error(), "STALE_MIGRATION_FENCE_SEQ") {
			t.Fatalf("expected STALE_MIGRATION_FENCE_SEQ after restart for revoked fence 2, got %v", err)
		}
		if err := s2.Sync(&tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_n1",
			MigrationId:       "mig_n1",
			MigrationLeaseId:  "nml_n1",
			MigrationFenceSeq: 3,
		}); err != nil {
			t.Fatalf("higher fence 3 after restart should succeed: %v", err)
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

	revokeApplied := func() bool {
		sender.mu.Lock()
		defer sender.mu.Unlock()
		for _, msg := range sender.msgs {
			if r := msg.GetSyncMigrationLeaseResult(); r != nil && r.GetRequestId() == "sync-race-revoke" {
				return true
			}
		}
		return false
	}

	time.Sleep(50 * time.Millisecond)
	if revokeApplied() {
		t.Fatal("revoke must block on instance op lock until in-flight migration delete finishes")
	}
	close(prov.release)
	a.Wait()
	if !revokeApplied() {
		t.Fatal("revoke did not complete after delete released lock")
	}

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

func TestNodeAgentMigrationMetadataMatrixEnsureStopDelete(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	findResult := func(sender *captureSender, opID string) *tunnelv1.OperationResult {
		sender.mu.Lock()
		defer sender.mu.Unlock()
		for i := len(sender.msgs) - 1; i >= 0; i-- {
			if r := sender.msgs[i].GetResult(); r != nil && r.GetOperationId() == opID {
				return r
			}
		}
		return nil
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

	t.Run("ensure_success_and_stale_reject", func(t *testing.T) {
		dir := t.TempDir()
		prov := newFake()
		a := New(prov, "", logger)
		a.SetStateDir(dir)
		sender := &captureSender{}
		a.SetSender(sender)

		role := tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_CANDIDATE_ACTIVATE
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Ensure{
				Ensure: &tunnelv1.EnsureInstance{
					OperationId:        "opr_ens.1",
					InstanceId:         "ins_m1",
					FenceSeq:           5,
					MigrationId:        "mig_m1",
					MigrationLeaseRole: role,
					MigrationFenceSeq:  5,
				},
			},
		})
		a.wg.Wait()
		r1 := findResult(sender, "opr_ens.1")
		assertMeta(t, r1, "mig_m1", role, 5)
		if !r1.GetOk() {
			t.Fatalf("expected ensure ok, got %+v", r1)
		}

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Ensure{
				Ensure: &tunnelv1.EnsureInstance{
					OperationId:        "opr_ens.2",
					InstanceId:         "ins_m1",
					FenceSeq:           3,
					MigrationId:        "mig_m1",
					MigrationLeaseRole: role,
					MigrationFenceSeq:  5,
				},
			},
		})
		a.wg.Wait()
		r2 := findResult(sender, "opr_ens.2")
		assertMeta(t, r2, "mig_m1", role, 5)
		if r2.GetOk() || r2.GetErrorCode() != "ATTEMPT_SUPERSEDED" {
			t.Fatalf("expected ATTEMPT_SUPERSEDED, got %+v", r2)
		}
	})

	t.Run("stop_success_early_reject_and_wal_reload", func(t *testing.T) {
		dir := t.TempDir()
		prov := newFake()
		prov.instances["ins_m2"] = docker.StateRunning
		a := New(prov, "", logger)
		a.SetStateDir(dir)
		sender := &captureSender{}
		a.SetSender(sender)

		role := tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_TEMP_CAPTURE
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Stop{
				Stop: &tunnelv1.StopInstance{
					OperationId:           "opr_stop_rej.1",
					InstanceId:            "ins_m2",
					FenceSeq:              4,
					RequireDurableStopAck: true,
					MigrationId:           "mig_m2",
					MigrationLeaseRole:    role,
					MigrationFenceSeq:     4,
				},
			},
		})
		a.wg.Wait()
		rRej := findResult(sender, "opr_stop_rej.1")
		assertMeta(t, rRej, "mig_m2", role, 4)
		if rRej.GetOk() || rRej.GetErrorCode() != "STOP_NOT_DISPATCHED" {
			t.Fatalf("expected STOP_NOT_DISPATCHED, got %+v", rRej)
		}

		reloaded := newOpTracker()
		if err := reloaded.loadFromDir(dir); err != nil {
			t.Fatal(err)
		}
		if prev := reloaded.completedStop("ins_m2", "opr_stop_rej.1"); prev == nil {
			t.Fatal("expected pre-dispatch stop rejection persisted in WAL")
		} else {
			assertMeta(t, prev, "mig_m2", role, 4)
		}

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Stop{
				Stop: &tunnelv1.StopInstance{
					OperationId:        "opr_stop_ok.1",
					InstanceId:         "ins_m2",
					FenceSeq:           5,
					MigrationId:        "mig_m2",
					MigrationLeaseRole: role,
					MigrationFenceSeq:  5,
				},
			},
		})
		a.wg.Wait()
		rOK := findResult(sender, "opr_stop_ok.1")
		assertMeta(t, rOK, "mig_m2", role, 5)
		if !rOK.GetOk() {
			t.Fatalf("expected stop ok, got %+v", rOK)
		}
	})

	t.Run("stop_corrupted_wal_preserves_migration_metadata", func(t *testing.T) {
		badDir := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(badDir, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		prov := newFake()
		a := New(prov, "", logger)
		a.SetStateDir(badDir)
		sender := &captureSender{}
		a.SetSender(sender)

		role := tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Stop{
				Stop: &tunnelv1.StopInstance{
					OperationId:           "opr_stop_corrupt.1",
					InstanceId:            "ins_m3",
					FenceSeq:              7,
					RequireDurableStopAck: true,
					ExpectedRunOpId:       "opr_run.1",
					MigrationId:           "mig_m3",
					MigrationLeaseRole:    role,
					MigrationFenceSeq:     7,
				},
			},
		})
		a.wg.Wait()
		r := findResult(sender, "opr_stop_corrupt.1")
		assertMeta(t, r, "mig_m3", role, 7)
		if r.GetOk() || r.GetErrorCode() != "STATE_PERSIST_ERROR" {
			t.Fatalf("expected STATE_PERSIST_ERROR, got %+v", r)
		}
	})
}

type migrationAmbiguousStopProvider struct {
	*fakeProvider
	stopErr error
}

func (p *migrationAmbiguousStopProvider) Stop(_ context.Context, id string, grace time.Duration) error {
	p.record("stop:" + id + ":" + grace.String())
	if p.stopErr != nil {
		return p.stopErr
	}
	p.mu.Lock()
	p.instances[id] = docker.StateStopped
	p.mu.Unlock()
	return nil
}

func TestNodeAgentAsyncStopReconciliationPreservesMigrationMetadata(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := t.TempDir()

	prov := &migrationAmbiguousStopProvider{
		fakeProvider: newFake(),
		stopErr:      errors.New("docker daemon timeout"),
	}
	prov.detail = "running"

	a := New(prov, "", logger)
	a.SetStateDir(dir)
	sender := &captureSender{}
	a.SetSender(sender)

	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Ensure{
			Ensure: &tunnelv1.EnsureInstance{
				OperationId: "opr_async_run.1",
				InstanceId:  "ins_async_1",
				FenceSeq:    5,
			},
		},
	})
	a.wg.Wait()

	role := tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_TEMP_CAPTURE
	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Stop{
			Stop: &tunnelv1.StopInstance{
				OperationId:           "opr_async_stop.1",
				InstanceId:            "ins_async_1",
				FenceSeq:              8,
				RequireDurableStopAck: true,
				ExpectedRunOpId:       "opr_async_run",
				MigrationId:           "mig_async_1",
				MigrationLeaseRole:    role,
				MigrationFenceSeq:     8,
			},
		},
	})
	a.wg.Wait()

	prov2 := newFake()
	prov2.instances["ins_async_1"] = docker.StateStopped
	prov2.detail = "exited"

	a2 := New(prov2, "", logger)
	a2.SetStateDir(dir)
	sender2 := &captureSender{}
	a2.SetSender(sender2)
	a2.Reconcile(ctx)

	var promoted *tunnelv1.OperationResult
	sender2.mu.Lock()
	for i := len(sender2.msgs) - 1; i >= 0; i-- {
		if r := sender2.msgs[i].GetResult(); r != nil && r.GetOperationId() == "opr_async_stop.1" {
			promoted = r
			break
		}
	}
	sender2.mu.Unlock()
	if promoted == nil || !promoted.GetOk() {
		t.Fatalf("expected promoted Ok=true OperationResult after async reconcile, got %+v", promoted)
	}
	if promoted.GetMigrationId() != "mig_async_1" ||
		promoted.GetMigrationLeaseRole() != role ||
		promoted.GetMigrationFenceSeq() != 8 {
		t.Fatalf("promoted async stop result lost migration metadata: %+v", promoted)
	}

	reloaded := newOpTracker()
	if err := reloaded.loadFromDir(dir); err != nil {
		t.Fatalf("reload WAL after async reconcile: %v", err)
	}
	completed := reloaded.completedStop("ins_async_1", "opr_async_stop.1")
	if completed == nil || !completed.GetOk() {
		t.Fatalf("expected persisted completed stop in WAL, got %+v", completed)
	}
	if completed.GetMigrationId() != "mig_async_1" ||
		completed.GetMigrationLeaseRole() != role ||
		completed.GetMigrationFenceSeq() != 8 {
		t.Fatalf("persisted WAL completed stop lost migration metadata: %+v", completed)
	}
}

func TestFileMigrationLeaseWALDirRecreationAndNoOpSkip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "leases")
	s := NewMigrationLeaseStore()
	if err := s.LoadFromDir(dir); err != nil {
		t.Fatal(err)
	}
	req := &tunnelv1.SyncMigrationLease{
		InstanceId:             "ins_disk",
		MigrationId:            "mig_disk",
		MigrationLeaseId:       "nml_disk",
		MigrationLeaseRole:     tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
		MigrationFenceSeq:      5,
		ExpectedDataGeneration: 3,
		ExpectedDataOwnerOpId:  "op_disk",
	}
	if err := s.Sync(req); err != nil {
		t.Fatalf("initial disk sync: %v", err)
	}
	walPath := filepath.Join(dir, migrationlease.WALFileName)
	rawBefore, err := os.ReadFile(walPath)
	if err != nil {
		t.Fatalf("read WAL: %v", err)
	}
	if err := s.Sync(req); err != nil {
		t.Fatalf("noop disk resync: %v", err)
	}
	rawAfterNoOp, err := os.ReadFile(walPath)
	if err != nil {
		t.Fatalf("read WAL after noop: %v", err)
	}
	if string(rawAfterNoOp) != string(rawBefore) {
		t.Fatalf("noop resync unexpectedly rewrote WAL bytes")
	}

	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	req2 := &tunnelv1.SyncMigrationLease{
		InstanceId:             "ins_disk",
		MigrationId:            "mig_disk",
		MigrationLeaseId:       "nml_disk",
		MigrationLeaseRole:     tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
		MigrationFenceSeq:      6,
		ExpectedDataGeneration: 3,
		ExpectedDataOwnerOpId:  "op_disk",
	}
	if err := s.Sync(req2); err != nil {
		t.Fatalf("sync after directory removal must recreate dir: %v", err)
	}
	reloaded := NewMigrationLeaseStore()
	if err := reloaded.LoadFromDir(dir); err != nil {
		t.Fatalf("reload after dir recreation: %v", err)
	}
	rec, ok := reloaded.Get("ins_disk", "nml_disk")
	if !ok || rec.FenceSeq != 6 || rec.ExpectedDataGeneration != 3 || rec.ExpectedDataOwnerOpID != "op_disk" {
		t.Fatalf("reloaded lease mismatch: ok=%v rec=%+v", ok, rec)
	}

	if err := os.Remove(walPath); err != nil {
		t.Fatal(err)
	}
	if err := s.Sync(req2); err != nil {
		t.Fatalf("noop resync after WAL file deletion must recreate WAL: %v", err)
	}
	reloadedAfterFileDel := NewMigrationLeaseStore()
	if err := reloadedAfterFileDel.LoadFromDir(dir); err != nil {
		t.Fatalf("reload after file-delete noop resync: %v", err)
	}
	if r, ok := reloadedAfterFileDel.Get("ins_disk", "nml_disk"); !ok || r.FenceSeq != 6 {
		t.Fatalf("expected recreated active lease after file-delete noop resync, got ok=%v rec=%+v", ok, r)
	}

	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := s.Sync(req2); err != nil {
		t.Fatalf("noop resync after WAL dir deletion must recreate dir and WAL: %v", err)
	}
	reloadedAfterDirDel := NewMigrationLeaseStore()
	if err := reloadedAfterDirDel.LoadFromDir(dir); err != nil {
		t.Fatalf("reload after dir-delete noop resync: %v", err)
	}
	if r, ok := reloadedAfterDirDel.Get("ins_disk", "nml_disk"); !ok || r.FenceSeq != 6 {
		t.Fatalf("expected recreated active lease after dir-delete noop resync, got ok=%v rec=%+v", ok, r)
	}

	if err := os.WriteFile(walPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Sync(req2); err != nil {
		t.Fatalf("noop resync after zero-byte WAL truncation must rewrite WAL: %v", err)
	}
	reloadedAfterTrunc := NewMigrationLeaseStore()
	if err := reloadedAfterTrunc.LoadFromDir(dir); err != nil {
		t.Fatalf("reload after truncation noop resync: %v", err)
	}
	if r, ok := reloadedAfterTrunc.Get("ins_disk", "nml_disk"); !ok || r.FenceSeq != 6 {
		t.Fatalf("expected healed active lease after truncation noop resync, got ok=%v rec=%+v", ok, r)
	}

	revokeReq := &tunnelv1.SyncMigrationLease{
		InstanceId:        "ins_disk",
		MigrationId:       "mig_disk",
		MigrationLeaseId:  "nml_disk",
		MigrationFenceSeq: 7,
		Revoke:            true,
	}
	if err := s.Sync(revokeReq); err != nil {
		t.Fatalf("revoke sync: %v", err)
	}

	for _, removeStep := range []struct {
		name string
		fn   func() error
	}{
		{"wal_file_deleted", func() error { return os.Remove(walPath) }},
		{"wal_dir_deleted", func() error { return os.RemoveAll(dir) }},
	} {
		if err := removeStep.fn(); err != nil {
			t.Fatalf("%s remove: %v", removeStep.name, err)
		}
		if err := s.Sync(revokeReq); err != nil {
			t.Fatalf("noop revoke after %s must recreate WAL: %v", removeStep.name, err)
		}
		reloadedRev := NewMigrationLeaseStore()
		if err := reloadedRev.LoadFromDir(dir); err != nil {
			t.Fatalf("reload after %s noop revoke: %v", removeStep.name, err)
		}
		err := reloadedRev.Sync(&tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_disk",
			MigrationId:       "mig_disk",
			MigrationLeaseId:  "nml_disk",
			MigrationFenceSeq: 7,
		})
		if !errors.Is(err, migrationlease.ErrStaleFence) {
			t.Fatalf("%s: expected ErrStaleFence after reload, got %v", removeStep.name, err)
		}
	}

	if err := os.Remove(walPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(walPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.Sync(revokeReq); err == nil {
		t.Fatal("expected error when WAL path is a directory on noop revoke")
	}

	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Sync(revokeReq); err == nil {
		t.Fatal("expected stat error when WAL parent dir is a regular file on noop revoke")
	}

	resyncDir := filepath.Join(t.TempDir(), "resync-parent")
	sResync := NewMigrationLeaseStore()
	if err := sResync.LoadFromDir(resyncDir); err != nil {
		t.Fatal(err)
	}
	if err := sResync.Sync(req); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(resyncDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(resyncDir, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sResync.Sync(req); err == nil {
		t.Fatal("expected stat error when WAL parent dir is a regular file on noop resync")
	}

	nullDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(nullDir, migrationlease.WALFileName), []byte(`{"version":1,"active_migration_leases":{"ins_null":{"nml_null":null}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	nullStore := NewMigrationLeaseStore()
	if err := nullStore.LoadFromDir(nullDir); err == nil {
		t.Fatal("expected LoadFromDir to reject JSON null lease record")
	}
	if err := nullStore.Sync(req); err == nil {
		t.Fatal("expected Sync to fail closed after initial LoadFromDir rejected null record")
	}
}

func TestNodeAgentSetStateDirBadDirFailsClosedOnMigrationLeaseSync(t *testing.T) {
	badDir := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(badDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := New(newFake(), "", logger)
	a.SetStateDir(badDir)
	sender := &captureSender{}
	a.SetSender(sender)

	ctx := context.Background()
	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
			SyncMigrationLease: &tunnelv1.SyncMigrationLease{
				RequestId:          "req-bad-dir-sync",
				InstanceId:         "ins_bad_dir",
				MigrationId:        "mig_bad_dir",
				MigrationLeaseId:   "nml_bad_dir",
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
				MigrationFenceSeq:  1,
			},
		},
	})
	a.Wait()
	if len(sender.msgs) != 1 {
		t.Fatalf("expected 1 sync result message, got %d", len(sender.msgs))
	}
	res := sender.msgs[0].GetSyncMigrationLeaseResult()
	if res == nil || res.GetOk() || res.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
		t.Fatalf("expected MIGRATION_LEASE_SYNC_FAILED on bad state dir, got %+v", res)
	}
}

func TestFileMigrationLeaseWALExternalReplacementAndPartialTruncation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "leases")
	walPath := filepath.Join(dir, migrationlease.WALFileName)

	s := NewMigrationLeaseStore()
	if err := s.LoadFromDir(dir); err != nil {
		t.Fatal(err)
	}
	fence6Req := &tunnelv1.SyncMigrationLease{
		InstanceId:             "ins_tamper",
		MigrationId:            "mig_tamper",
		MigrationLeaseId:       "nml_tamper",
		MigrationLeaseRole:     tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
		MigrationFenceSeq:      6,
		ExpectedDataGeneration: 4,
		ExpectedDataOwnerOpId:  "op_tamper",
	}
	if err := s.Sync(fence6Req); err != nil {
		t.Fatalf("fence 6 active sync: %v", err)
	}
	fence6Bytes, err := os.ReadFile(walPath)
	if err != nil {
		t.Fatalf("read fence 6 WAL: %v", err)
	}

	if err := os.Truncate(walPath, 12); err != nil {
		t.Fatalf("partial truncate active WAL: %v", err)
	}
	if err := s.Sync(fence6Req); err != nil {
		t.Fatalf("noop active resync after partial truncation must rewrite WAL: %v", err)
	}
	reloadedActive := NewMigrationLeaseStore()
	if err := reloadedActive.LoadFromDir(dir); err != nil {
		t.Fatalf("reload after partial truncation active resync: %v", err)
	}
	if rec, ok := reloadedActive.Get("ins_tamper", "nml_tamper"); !ok || rec.FenceSeq != 6 {
		t.Fatalf("reloaded active lease mismatch: ok=%v rec=%+v", ok, rec)
	}

	fence7Revoke := &tunnelv1.SyncMigrationLease{
		InstanceId:        "ins_tamper",
		MigrationId:       "mig_tamper",
		MigrationLeaseId:  "nml_tamper",
		MigrationFenceSeq: 7,
		Revoke:            true,
	}
	if err := s.Sync(fence7Revoke); err != nil {
		t.Fatalf("fence 7 revoke: %v", err)
	}

	assertFence6RejectedAfterReload := func(t *testing.T, label string) {
		t.Helper()
		reloaded := NewMigrationLeaseStore()
		if err := reloaded.LoadFromDir(dir); err != nil {
			t.Fatalf("%s: reload WAL: %v", label, err)
		}
		if _, ok := reloaded.Get("ins_tamper", "nml_tamper"); ok {
			t.Fatalf("%s: revoked lease resurrected after reload", label)
		}
		if err := reloaded.Sync(fence6Req); !errors.Is(err, migrationlease.ErrStaleFence) {
			t.Fatalf("%s: expected ErrStaleFence for fence 6 after reload, got %v", label, err)
		}
	}

	staleTmp := filepath.Join(dir, "stale-fence6.json")
	if err := os.WriteFile(staleTmp, fence6Bytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staleTmp, walPath); err != nil {
		t.Fatal(err)
	}
	if err := s.Sync(fence7Revoke); err != nil {
		t.Fatalf("noop revoke after os.Rename replacement: %v", err)
	}
	assertFence6RejectedAfterReload(t, "rename_replacement")

	if err := os.WriteFile(walPath, fence6Bytes, 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-2 * time.Second)
	if err := os.Chtimes(walPath, past, past); err != nil {
		t.Fatal(err)
	}
	if err := s.Sync(fence7Revoke); err != nil {
		t.Fatalf("noop revoke after in-place overwrite: %v", err)
	}
	assertFence6RejectedAfterReload(t, "inplace_overwrite")

	if err := os.Truncate(walPath, 10); err != nil {
		t.Fatalf("partial truncate revoked WAL: %v", err)
	}
	if err := s.Sync(fence7Revoke); err != nil {
		t.Fatalf("noop revoke after partial truncation: %v", err)
	}
	assertFence6RejectedAfterReload(t, "partial_truncation_revoke")

	reloadedForLoadCache := NewMigrationLeaseStore()
	if err := reloadedForLoadCache.LoadFromDir(dir); err != nil {
		t.Fatalf("reload for load-cache check: %v", err)
	}
	stBefore, err := os.Stat(walPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reloadedForLoadCache.Sync(fence7Revoke); err != nil {
		t.Fatalf("noop revoke right after LoadFromDir: %v", err)
	}
	stAfter, err := os.Stat(walPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(stBefore, stAfter) {
		t.Fatalf("noop revoke right after LoadFromDir unexpectedly rewrote untouched WAL")
	}
	if err := os.WriteFile(staleTmp, fence6Bytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staleTmp, walPath); err != nil {
		t.Fatal(err)
	}
	if err := reloadedForLoadCache.Sync(fence7Revoke); err != nil {
		t.Fatalf("noop revoke after LoadFromDir + rename replacement: %v", err)
	}
	assertFence6RejectedAfterReload(t, "after_load_rename_replacement")

	sameWALDir := t.TempDir()
	sameWALPath := filepath.Join(sameWALDir, migrationlease.WALFileName)
	sameWAL := NewFileMigrationLeaseWALStore(sameWALDir)
	sameStore := NewMigrationLeaseStore()
	if err := sameStore.LoadFromStore(context.Background(), sameWAL); err != nil {
		t.Fatalf("initial LoadFromStore(sameWAL): %v", err)
	}
	if err := sameStore.Sync(fence6Req); err != nil {
		t.Fatalf("sameStore active sync: %v", err)
	}
	if err := sameStore.Sync(fence7Revoke); err != nil {
		t.Fatalf("sameStore revoke sync: %v", err)
	}
	nullRecordJSON := []byte(`{"version":1,"active_migration_leases":{"ins_tamper":{"nml_tamper":null}}}`)
	if err := os.WriteFile(sameWALPath, nullRecordJSON, 0o600); err != nil {
		t.Fatalf("write null-record WAL: %v", err)
	}
	if err := sameStore.LoadFromStore(context.Background(), sameWAL); err == nil {
		t.Fatal("expected reload of null-record WAL via sameWAL to fail")
	}
	if err := sameStore.Sync(fence7Revoke); err != nil {
		t.Fatalf("retry fence7Revoke after failed sameWAL reload: %v", err)
	}
	reloadedSame := NewMigrationLeaseStore()
	if err := reloadedSame.LoadFromDir(sameWALDir); err != nil {
		t.Fatalf("fresh LoadFromDir after sameWAL recovery failed: %v", err)
	}
	if err := reloadedSame.Sync(fence6Req); err == nil || !errors.Is(err, migrationlease.ErrStaleFence) {
		t.Fatalf("expected stale fence rejection after sameWAL recovery, got %v", err)
	}
}

type fakeNodeProber struct {
	calls int
	resp  *tunnelv1.ProbeInstanceStorageSealResponse
	err   error
}

func (f *fakeNodeProber) InspectInstanceResourcesReadOnly(_ context.Context, req *tunnelv1.ProbeInstanceStorageSealRequest) (*tunnelv1.ProbeInstanceStorageSealResponse, error) {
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
		StorageSealMode: nodeStorageSealMode,
	}, nil
}

func TestNodeAgentProbeNilProberFailsClosedAndExplicitProberSucceeds(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := New(newFake(), "", logger)
	sender := &captureSender{}
	a.SetSender(sender)

	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
			ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
				RequestId:  "node-probe-nil",
				InstanceId: "ins_n1",
			},
		},
	})
	a.Wait()
	if len(sender.msgs) != 1 {
		t.Fatalf("expected 1 probe response, got %d", len(sender.msgs))
	}
	nilRes := sender.msgs[0].GetProbeInstanceStorageSealResult()
	if nilRes == nil || nilRes.GetOk() || nilRes.GetRequestId() != "node-probe-nil" || nilRes.GetErrorCode() != "STORAGE_SEAL_PROBER_UNSUPPORTED" {
		t.Fatalf("expected fail-closed STORAGE_SEAL_PROBER_UNSUPPORTED when prober is nil, got %+v", nilRes)
	}

	prober := &fakeNodeProber{
		resp: &tunnelv1.ProbeInstanceStorageSealResponse{
			Ok:                true,
			StorageSealMode:   nodeStorageSealMode,
			PvcExists:         true,
			OwnershipVerified: true,
			CurrentPodUid:     "cid-1",
		},
	}
	a.SetMigrationHandlers(prober, nil)
	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
			ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
				RequestId:  "node-probe-ok",
				InstanceId: "ins_n1",
			},
		},
	})
	a.Wait()
	if len(sender.msgs) != 2 {
		t.Fatalf("expected 2 probe responses, got %d", len(sender.msgs))
	}
	okRes := sender.msgs[1].GetProbeInstanceStorageSealResult()
	if okRes == nil || !okRes.GetOk() || okRes.GetRequestId() != "node-probe-ok" ||
		okRes.GetStorageSealMode() != nodeStorageSealMode || !okRes.GetPvcExists() ||
		!okRes.GetOwnershipVerified() || okRes.GetCurrentPodUid() != "cid-1" {
		t.Fatalf("expected valid node probe response, got %+v", okRes)
	}
	if prober.calls != 1 {
		t.Fatalf("expected explicit fake prober called once, got %d", prober.calls)
	}
}
