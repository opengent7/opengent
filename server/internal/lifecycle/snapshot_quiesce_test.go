package lifecycle

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestCancellableCoversFourHopAndMigration(t *testing.T) {
	if !Cancellable(sqlc.Operation{Type: OpCreate, Status: OpStatusRunning, CreateFallbackCancellable: true}) {
		t.Fatal("four-hop create with CreateFallbackCancellable must be cancellable")
	}
	if !Cancellable(sqlc.Operation{Type: OpRebuild, Status: OpStatusRunning, MigrationCancellable: true}) {
		t.Fatal("pre-cutover migration with MigrationCancellable must be cancellable")
	}
	if Cancellable(sqlc.Operation{Type: OpRebuild, Status: OpStatusRunning, MigrationCancellable: false}) {
		t.Fatal("regular rebuild without MigrationCancellable must not be cancellable")
	}
}

func TestEvaluateSnapshotQuiescenceUnifiedDrainAndQuarantine(t *testing.T) {
	now := time.Now().UTC()
	tCancel := now.Add(-20 * time.Second)

	v := EvaluateSnapshotQuiescence(SnapshotQuiescenceEvidence{
		Now:                     now,
		PresignState:            "presigned",
		CaptureRuntimeTrack:     domain.RuntimeTrack1,
		SourceBootEpoch:         "ep1",
		RuntimeCancelQuiescedAt: &tCancel,
	})
	if v.Quiesced {
		t.Fatalf("Track 1 Proof 1 without Condition (B) drain must NOT quiesce: %+v", v)
	}

	tOld := now.Add(-10 * time.Minute)
	v = EvaluateSnapshotQuiescence(SnapshotQuiescenceEvidence{
		Now:                     now,
		PresignState:            "presigned",
		CaptureRuntimeTrack:     domain.RuntimeTrack1,
		SourceBootEpoch:         "ep1",
		RuntimeCancelQuiescedAt: &tOld,
		Drain: StorageDrainConfig{
			EnforcedMaxPutDuration: 5 * time.Minute,
			CommitDrainMargin:      time.Minute,
		},
	})
	if !v.Quiesced || v.Proof != "proof_1_runtime_cancel" {
		t.Fatalf("expected quiesced with B1 drain, got %+v", v)
	}

	v = EvaluateSnapshotQuiescence(SnapshotQuiescenceEvidence{
		Now:                     now,
		PresignState:            "presigned",
		CaptureRuntimeTrack:     domain.RuntimeTrack1,
		SourceBootEpoch:         "ep1",
		SourceLeaseQuarantined:  true,
		RuntimeCancelQuiescedAt: &tOld,
		Drain:                   StorageDrainConfig{EnforcedMaxPutDuration: 5 * time.Minute},
	})
	if v.Quiesced {
		t.Fatalf("quarantined source lease must forbid Proof 1, got %+v", v)
	}

	v = EvaluateSnapshotQuiescence(SnapshotQuiescenceEvidence{
		Now:                  now,
		PresignState:         "presigned",
		CaptureRuntimeTrack:  domain.RuntimeTrack2B,
		ExternalTerminatedAt: &tOld,
		Drain:                StorageDrainConfig{EnforcedMaxPutDuration: 5 * time.Minute},
	})
	if v.Quiesced {
		t.Fatalf("Track 2B bare external termination must NOT satisfy Condition (A), got %+v", v)
	}

	v = EvaluateSnapshotQuiescence(SnapshotQuiescenceEvidence{
		Now:                 now,
		PresignState:        "never_presigned",
		CaptureRuntimeTrack: domain.RuntimeTrack2B,
	})
	if !v.Quiesced || v.Proof != "proof_0_never_presigned" {
		t.Fatalf("Proof 0 failed: %+v", v)
	}
}

type memS3SnapshotStorage struct {
	fakeSnapshotStorage
	objects map[string]bool
}

func (m *memS3SnapshotStorage) ListKeys(_ context.Context, _ string, prefix string) ([]string, error) {
	dirPrefix := strings.TrimSuffix(prefix, "/") + "/"
	var out []string
	for k := range m.objects {
		if strings.HasPrefix(k, dirPrefix) {
			out = append(out, k)
		}
	}
	return out, nil
}

func (m *memS3SnapshotStorage) DeleteKeys(_ context.Context, _ string, keys []string) error {
	for _, k := range keys {
		delete(m.objects, k)
	}
	return nil
}

func TestSweepFailedSnapshotObjectsV2SharedPacksListPrefixSemantics(t *testing.T) {
	ctx := context.Background()
	tenantID := ids.New(ids.Tenant)
	packsDir, err := packsPrefix(tenantID, "ins_1")
	if err != nil {
		t.Fatalf("packsPrefix: %v", err)
	}
	snapPrefix := "tenants/" + tenantID + "/snapshots/ins_1/snp_fail"
	st := &memS3SnapshotStorage{
		objects: map[string]bool{
			snapPrefix + "/index":              true,
			packsDir + "/snp_fail-00001.pack":  true,
			packsDir + "/snp_fail-00002.pack":  true,
			packsDir + "/snp_other-00001.pack": true,
		},
	}

	registered := map[string]bool{"snp_fail-00001": true}
	absent, deleted, err := SweepFailedSnapshotObjects(ctx, st, tenantID, true, "ins_1", "snp_fail", snapPrefix, registered)
	if err != nil {
		t.Fatalf("SweepFailedSnapshotObjects: %v", err)
	}
	if !absent {
		t.Fatal("expected failed snapshot objects to be absent after sweep")
	}
	if deleted != 2 {
		t.Fatalf("deleted = %d, want 2 (index + unregistered snp_fail-00002.pack)", deleted)
	}
	remaining, err := st.ListKeys(ctx, tenantID, packsDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 2 {
		t.Fatalf("remaining packs = %v, want 2 protected packs preserved", remaining)
	}
}
