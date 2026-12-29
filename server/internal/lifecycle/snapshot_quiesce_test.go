package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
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

type quiesceSweepTestDB struct {
	benchSweepFakeDB
	quiescedBatches       [][]string
	quiesceErrTenants     map[string]error
	packLookupCalls       int
	packLookupErrTenants  map[string]error
	deletedBatches        [][]string
	deletedSingles        []string
	failBatchDeleteForIDs map[string]error
	failSingleDeleteForID map[string]error
	concurrentPinnedIDs   map[string]bool
	quiescedIDs           map[string]bool
	quiescedRefreshCalled int
}

func (db *quiesceSweepTestDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(query, "MarkSnapshotObjectCleanupQuiescedBatch"):
		db.sqlQueries.Add(1)
		tenantID := args[0].(string)
		ids := slices.Clone(args[1].([]string))
		if err := db.quiesceErrTenants[tenantID]; err != nil {
			return pgconn.CommandTag{}, err
		}
		db.quiescedBatches = append(db.quiescedBatches, ids)
		if db.quiescedIDs == nil {
			db.quiescedIDs = map[string]bool{}
		}
		for _, id := range ids {
			db.quiescedIDs[id] = true
		}
		return pgconn.NewCommandTag(fmt.Sprintf("UPDATE %d", len(ids))), nil
	case strings.Contains(query, "DeleteSnapshotsBatch"):
		db.sqlQueries.Add(1)
		ids := slices.Clone(args[1].([]string))
		for _, id := range ids {
			if err := db.failBatchDeleteForIDs[id]; err != nil {
				return pgconn.CommandTag{}, err
			}
		}
		db.deletedBatches = append(db.deletedBatches, ids)
		return pgconn.NewCommandTag(fmt.Sprintf("DELETE %d", len(ids))), nil
	case strings.Contains(query, "DeleteSnapshot"):
		db.sqlQueries.Add(1)
		id := args[1].(string)
		if err := db.failSingleDeleteForID[id]; err != nil {
			return pgconn.CommandTag{}, err
		}
		db.deletedSingles = append(db.deletedSingles, id)
		return pgconn.NewCommandTag("DELETE 1"), nil
	default:
		return db.benchSweepFakeDB.Exec(ctx, query, args...)
	}
}

func (db *quiesceSweepTestDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "ListInstancesSnapshotPackIDs"):
		db.sqlQueries.Add(1)
		db.packLookupCalls++
		tenantID := args[0].(string)
		if err := db.packLookupErrTenants[tenantID]; err != nil {
			return nil, err
		}
		instIDs := args[1].([]string)
		var out []sqlc.ListInstancesSnapshotPackIDsRow
		for _, instID := range instIDs {
			for _, p := range db.instancePacks[tenantID+"/"+instID] {
				out = append(out, sqlc.ListInstancesSnapshotPackIDsRow{InstanceID: instID, ID: p.ID})
			}
		}
		return &sweepIdleStructRows[sqlc.ListInstancesSnapshotPackIDsRow]{rows: out}, nil
	case strings.Contains(query, "ListUnpinnedDeferredDeleteSnapshots"):
		db.quiescedRefreshCalled++
		return db.benchSweepFakeDB.Query(ctx, query, args...)
	case strings.Contains(query, "ListTenantActiveCopyProofPinnedSnapshotIDs"):
		db.sqlQueries.Add(1)
		snapIDs := args[0].([]string)
		var out []string
		for _, id := range snapIDs {
			if db.pinnedSnapshots[id] || db.concurrentPinnedIDs[id] {
				out = append(out, id)
			}
		}
		rows := make([][]any, len(out))
		for i, id := range out {
			rows[i] = []any{id}
		}
		return &capFanoutFakeRows{rows: rows}, nil
	default:
		return db.benchSweepFakeDB.Query(ctx, query, args...)
	}
}

func (db *quiesceSweepTestDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if strings.Contains(query, "HasActiveCopyProofPin") {
		db.sqlQueries.Add(1)
		snapID := args[1].(pgtype.Text).String
		return benchScalarRow{vals: []any{db.pinnedSnapshots[snapID] || db.concurrentPinnedIDs[snapID]}}
	}
	return db.benchSweepFakeDB.QueryRow(ctx, query, args...)
}

type quiesceSweepTestStore struct {
	db             *quiesceSweepTestDB
	writeTxScopes  []store.Scope
	readBatchCalls int
	rtts           int
}

func (s *quiesceSweepTestStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	s.rtts += 3
	return fn(sqlc.New(s.db))
}

func (s *quiesceSweepTestStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	s.writeTxScopes = append(s.writeTxScopes, scope)
	s.rtts += 3
	return fn(sqlc.New(s.db), nil)
}

func (s *quiesceSweepTestStore) WithScopeReadBatch(_ context.Context, _ store.Scope, steps ...func(*sqlc.Queries) error) error {
	s.readBatchCalls++
	s.rtts++
	capDB := &sweepIdleCaptureDBTX{}
	capQ := sqlc.New(capDB)
	for _, step := range steps {
		err := step(capQ)
		if err != nil && !errors.Is(err, errSweepIdleBatchQueued) {
			return err
		}
	}
	repQ := sqlc.New(s.db)
	for _, step := range steps {
		if err := step(repQ); err != nil {
			return err
		}
	}
	return nil
}

func TestSweepFailedSnapshotCleanupsBatchingAndIsolation(t *testing.T) {
	fixedNow := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	origNow := timeNow
	timeNow = func() time.Time { return fixedNow }
	t.Cleanup(func() { timeNow = origNow })

	t.Run("idle_uses_single_1rtt_read_batch_and_zero_write_tx", func(t *testing.T) {
		db := &quiesceSweepTestDB{}
		st := &quiesceSweepTestStore{db: db}
		ctrl := NewController(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Store: st})
		if err := ctrl.SweepFailedSnapshotCleanups(context.Background()); err != nil {
			t.Fatalf("SweepFailedSnapshotCleanups idle: %v", err)
		}
		if st.readBatchCalls != 1 || st.rtts != 1 || len(st.writeTxScopes) != 0 {
			t.Fatalf("idle stats: readBatch=%d rtts=%d writeTxs=%d, want 1/1/0",
				st.readBatchCalls, st.rtts, len(st.writeTxScopes))
		}
	})

	t.Run("phase1_batches_v2_pack_lookup_and_quiesce_per_tenant_with_error_isolation", func(t *testing.T) {
		tA := ids.New(ids.Tenant)
		tB := ids.New(ids.Tenant)
		packsDirA1, _ := packsPrefix(tA, "ins_a1")
		packsDirA2, _ := packsPrefix(tA, "ins_a2")
		snapA1Prefix := "tenants/" + tA + "/snapshots/ins_a1/snp_a1"
		snapA2Prefix := "tenants/" + tA + "/snapshots/ins_a2/snp_a2"
		objStore := &memS3SnapshotStorage{
			objects: map[string]bool{
				snapA1Prefix + "/index":           true,
				packsDirA1 + "/snp_a1-00001.pack": true,
				packsDirA1 + "/snp_a1-00002.pack": true,
				snapA2Prefix + "/index":           true,
				packsDirA2 + "/snp_a2-00001.pack": true,
			},
		}
		past := pgtype.Timestamptz{Time: fixedNow.Add(-4 * time.Hour), Valid: true}
		future := pgtype.Timestamptz{Time: fixedNow.Add(1 * time.Hour), Valid: true}
		db := &quiesceSweepTestDB{
			benchSweepFakeDB: benchSweepFakeDB{
				pendingCleanups: []sqlc.Snapshot{
					{ID: "snp_a1", TenantID: tA, InstanceID: "ins_a1", Status: "failed", FormatVersion: 2, ObjectKey: snapA1Prefix, PresignState: "never_presigned", ObjectCleanupPending: true, UpdatedAt: past},
					{ID: "snp_a2", TenantID: tA, InstanceID: "ins_a2", Status: "failed", FormatVersion: 2, ObjectKey: snapA2Prefix, PresignState: "never_presigned", ObjectCleanupPending: true, UpdatedAt: past},
					{ID: "snp_a3_not_quiesced", TenantID: tA, InstanceID: "ins_a2", Status: "failed", FormatVersion: 2, PresignState: "presigned", MaxUploadUrlExpiresAt: future, ObjectCleanupPending: true, UpdatedAt: past},
					{ID: "snp_b1", TenantID: tB, InstanceID: "ins_b1", Status: "failed", PresignState: "never_presigned", ObjectCleanupPending: true, UpdatedAt: past},
				},
				instancePacks: map[string][]sqlc.SnapshotPack{
					tA + "/ins_a1": {{ID: "snp_a1-00001", TenantID: tA, InstanceID: "ins_a1"}},
				},
			},
			quiesceErrTenants: map[string]error{tB: errors.New("tenant B write failure")},
		}
		st := &quiesceSweepTestStore{db: db}
		ctrl := NewController(Options{
			Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
			Store:     st,
			Snapshots: objStore,
		})
		err := ctrl.SweepFailedSnapshotCleanups(context.Background())
		if err == nil || !strings.Contains(err.Error(), "tenant B write failure") {
			t.Fatalf("err = %v, want tenant B error preserved", err)
		}
		if db.packLookupCalls != 1 {
			t.Fatalf("packLookupCalls = %d, want 1 (single tenant-scoped batch for ins_a1+ins_a2)", db.packLookupCalls)
		}
		if len(db.quiescedBatches) != 1 || !slices.Equal(db.quiescedBatches[0], []string{"snp_a1", "snp_a2"}) {
			t.Fatalf("quiescedBatches = %v, want [[snp_a1 snp_a2]]", db.quiescedBatches)
		}
		if !objStore.objects[packsDirA1+"/snp_a1-00001.pack"] {
			t.Fatal("registered pack snp_a1-00001.pack must be preserved")
		}
		if objStore.objects[packsDirA1+"/snp_a1-00002.pack"] || objStore.objects[snapA1Prefix+"/index"] {
			t.Fatal("unregistered V2 objects for snp_a1 must be deleted")
		}
		if db.quiescedRefreshCalled != 2 {
			t.Fatalf("ListUnpinnedDeferredDeleteSnapshots calls = %d, want 2 (initial + refresh after Phase 1 quiesced rows)", db.quiescedRefreshCalled)
		}
	})

	t.Run("phase2_skips_pinned_batches_per_instance_and_falls_back_on_trigger_error", func(t *testing.T) {
		quiescedAt := pgtype.Timestamptz{Time: fixedNow.Add(-10 * time.Minute), Valid: true}
		db := &quiesceSweepTestDB{
			benchSweepFakeDB: benchSweepFakeDB{
				deferredDeletes: []sqlc.Snapshot{
					{ID: "snp_01_pinned", TenantID: "tnt_1", InstanceID: "ins_pin", Status: "failed", DeleteAfterCleanup: true, UploadQuiescedAt: quiescedAt},
					{ID: "snp_02_ok", TenantID: "tnt_1", InstanceID: "ins_batch", Status: "failed", DeleteAfterCleanup: true, UploadQuiescedAt: quiescedAt},
					{ID: "snp_03_concpin", TenantID: "tnt_1", InstanceID: "ins_batch", Status: "failed", DeleteAfterCleanup: true, UploadQuiescedAt: quiescedAt},
					{ID: "snp_04_ok", TenantID: "tnt_1", InstanceID: "ins_batch", Status: "failed", DeleteAfterCleanup: true, UploadQuiescedAt: quiescedAt},
					{ID: "snp_05_ok", TenantID: "tnt_1", InstanceID: "ins_fallback", Status: "failed", DeleteAfterCleanup: true, UploadQuiescedAt: quiescedAt},
					{ID: "snp_06_grant", TenantID: "tnt_1", InstanceID: "ins_fallback", Status: "failed", DeleteAfterCleanup: true, UploadQuiescedAt: quiescedAt},
				},
				pinnedSnapshots: map[string]bool{"snp_01_pinned": true},
			},
			concurrentPinnedIDs:   map[string]bool{"snp_03_concpin": true},
			failBatchDeleteForIDs: map[string]error{"snp_06_grant": errors.New("active cross-instance restore grant")},
			failSingleDeleteForID: map[string]error{"snp_06_grant": errors.New("active cross-instance restore grant")},
		}
		st := &quiesceSweepTestStore{db: db}
		ctrl := NewController(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Store: st})
		err := ctrl.SweepFailedSnapshotCleanups(context.Background())
		if err == nil || !strings.Contains(err.Error(), "active cross-instance restore grant") {
			t.Fatalf("err = %v, want restore grant error isolated", err)
		}
		if len(db.deletedBatches) != 1 || !slices.Equal(db.deletedBatches[0], []string{"snp_02_ok", "snp_04_ok"}) {
			t.Fatalf("deletedBatches = %v, want [[snp_02_ok snp_04_ok]]", db.deletedBatches)
		}
		if !slices.Equal(db.deletedSingles, []string{"snp_05_ok"}) {
			t.Fatalf("deletedSingles = %v, want [snp_05_ok]", db.deletedSingles)
		}
		if db.quiescedRefreshCalled != 1 {
			t.Fatalf("ListUnpinnedDeferredDeleteSnapshots calls = %d, want 1 (reused initial read batch when Phase 1 quiesced nothing)", db.quiescedRefreshCalled)
		}
	})
}
