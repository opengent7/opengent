package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/snapshot"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSnapshotRemoveUsesBatchDeleteForSegmentsAndUnregisteredPacks(t *testing.T) {
	const (
		tenantID = "tnt_01h00000000000000000000001"
		instID   = "ins_1"
		snapID   = "snp_v2"
	)
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	osScope, err := objectstore.TenantScope(tenantID)
	if err != nil {
		t.Fatal(err)
	}
	snapPrefix, err := osScope.Key("instances", instID, "snapshots", snapID)
	if err != nil {
		t.Fatal(err)
	}
	packsPrefix, err := osScope.Key("instances", instID, "packs")
	if err != nil {
		t.Fatal(err)
	}

	var listKeys []string
	for i := range 25 {
		listKeys = append(listKeys, fmt.Sprintf("%s/%05d", snapPrefix, i))
	}
	regPackName := snapID + "-00001.pack"
	listKeys = append(listKeys,
		packsPrefix+"/"+regPackName,
		packsPrefix+"/"+snapID+"-00002.pack",
		packsPrefix+"/"+snapID+"-00003.pack",
		packsPrefix+"/snp_other-00001.pack",
	)

	srv := newSvcMockS3(listKeys, now, 0, nil)
	defer srv.close()

	var deletedRow bool
	q := sqlc.New(mockQueryDB{
		queryRow: func(query string, _ ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: LockSnapshotInstance "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = instID
					*dest[1].(*string) = tenantID
					return nil
				}}
			case strings.Contains(query, "-- name: SnapshotOperationInProgress "),
				strings.Contains(query, "-- name: InstanceSnapshotRestoreGrantReferenced "):
				return funcRow{scan: func(dest ...any) error { *dest[0].(*bool) = false; return nil }}
			case strings.Contains(query, "-- name: GetInstanceRecovery "):
				return instanceErrorRow{err: pgx.ErrNoRows}
			default:
				t.Fatalf("unexpected QueryRow: %s", query)
				return nil
			}
		},
		query: func(query string, _ ...any) (pgx.Rows, error) {
			switch {
			case strings.Contains(query, "-- name: ListInstanceSnapshotPacks "):
				return &snapshotPackSliceRows{items: []sqlc.SnapshotPack{{ID: regPackName}}}, nil
			case strings.Contains(query, "-- name: LockSnapshotPacksForGC "):
				return emptyRows{}, nil
			case strings.Contains(query, "-- name: ClaimOrphanSnapshotPacks "):
				return &snapshotPackSliceRows{}, nil
			default:
				t.Fatalf("unexpected Query: %s", query)
				return emptyRows{}, nil
			}
		},
		exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
			switch {
			case strings.Contains(query, "-- name: DeleteSnapshotPackRefs "):
				return pgconn.NewCommandTag("DELETE 0"), nil
			case strings.Contains(query, "-- name: DeleteSnapshot "):
				deletedRow = true
				return pgconn.NewCommandTag("DELETE 1"), nil
			case strings.Contains(query, "-- name: InsertAuditLog "):
				return pgconn.NewCommandTag("INSERT 1"), nil
			default:
				t.Fatalf("unexpected Exec: %s", query)
				return pgconn.CommandTag{}, nil
			}
		},
	})

	svc := NewSnapshotService(bothScopeMockStore{q: q}, audit.NewRecorder(fixedClock(now)), srv.store(t))
	err = svc.remove(context.Background(), store.Scope{TenantID: tenantID}, sqlc.Snapshot{
		ID:            snapID,
		TenantID:      tenantID,
		InstanceID:    instID,
		ObjectKey:     snapPrefix,
		FormatVersion: snapshot.FormatV2,
	}, audit.Entry{
		TenantID: tenantID, ActorType: audit.ActorSystem, ActorID: "system",
		Action: "deleteInstanceSnapshot", ResourceType: "snapshot", ResourceID: snapID,
	})
	if err != nil {
		t.Fatalf("remove() err = %v", err)
	}
	if !deletedRow {
		t.Fatal("expected DeleteSnapshot DB row deletion")
	}
	if got := srv.singleDeleteReqs.Load(); got != 0 {
		t.Fatalf("singleDeleteReqs = %d, want 0 (expected S3 batch deletes)", got)
	}
	if got := srv.batchDeleteReqs.Load(); got != 2 {
		t.Fatalf("batchDeleteReqs = %d, want 2 (1 for snapshot objects + 1 for unregistered packs)", got)
	}
}

func TestSnapshotCollectPacksRealStorePartialAndScopeIsolation(t *testing.T) {
	const (
		tenantA = "tnt_01h00000000000000000000001"
		tenantB = "tnt_01h00000000000000000000002"
		instID  = "ins_1"
	)
	scopeA, err := objectstore.TenantScope(tenantA)
	if err != nil {
		t.Fatal(err)
	}
	scopeB, err := objectstore.TenantScope(tenantB)
	if err != nil {
		t.Fatal(err)
	}

	buildQueries := func(t *testing.T, orphans []sqlc.SnapshotPack, deletedInDB *[]string, batchCalls *int) *sqlc.Queries {
		t.Helper()
		return sqlc.New(mockQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: LockSnapshotInstance "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = instID
						*dest[1].(*string) = tenantA
						return nil
					}}
				case strings.Contains(query, "-- name: SnapshotOperationInProgress "),
					strings.Contains(query, "-- name: InstanceSnapshotRestoreGrantReferenced "):
					return funcRow{scan: func(dest ...any) error { *dest[0].(*bool) = false; return nil }}
				case strings.Contains(query, "-- name: GetInstanceRecovery "):
					return instanceErrorRow{err: pgx.ErrNoRows}
				default:
					t.Fatalf("unexpected QueryRow: %s", query)
					return nil
				}
			},
			query: func(query string, _ ...any) (pgx.Rows, error) {
				switch {
				case strings.Contains(query, "-- name: LockSnapshotPacksForGC "):
					return &stringSliceRows{items: []string{orphans[0].ID}}, nil
				case strings.Contains(query, "-- name: ClaimOrphanSnapshotPacks "):
					return &snapshotPackSliceRows{items: orphans}, nil
				default:
					t.Fatalf("unexpected Query: %s", query)
					return emptyRows{}, nil
				}
			},
			exec: func(query string, args ...any) (pgconn.CommandTag, error) {
				if strings.Contains(query, "-- name: DeleteSnapshotPacksBatch ") {
					*batchCalls++
					*deletedInDB = append(*deletedInDB, args[1].([]string)...)
					return pgconn.NewCommandTag("DELETE"), nil
				}
				t.Fatalf("unexpected Exec: %s", query)
				return pgconn.CommandTag{}, nil
			},
		})
	}

	t.Run("partial S3 DeleteBatch failure only deletes confirmed pack rows in Postgres", func(t *testing.T) {
		const numPacks = 100
		orphans := make([]sqlc.SnapshotPack, 0, numPacks)
		failKeys := map[string]string{}
		failIDs := map[string]bool{"pck_005": true, "pck_042": true, "pck_099": true}
		wantDeleted := make([]string, 0, numPacks-len(failIDs))

		for i := range numPacks {
			id := fmt.Sprintf("pck_%03d", i)
			k, kerr := scopeA.Key("instances", instID, "packs", id+".pack")
			if kerr != nil {
				t.Fatal(kerr)
			}
			orphans = append(orphans, sqlc.SnapshotPack{
				ID: id, TenantID: tenantA, ProjectID: "prj_1", InstanceID: instID, ObjectKey: k, Deleting: true,
			})
			if failIDs[id] {
				failKeys[k] = "AccessDenied"
			} else {
				wantDeleted = append(wantDeleted, id)
			}
		}

		srv := newSvcMockS3(nil, time.Now(), 0, failKeys)
		defer srv.close()

		var (
			deletedInDB []string
			batchCalls  int
		)
		svc := NewSnapshotService(bothScopeMockStore{q: buildQueries(t, orphans, &deletedInDB, &batchCalls)}, nil, srv.store(t))
		err := svc.CollectInstancePacks(context.Background(), tenantA, instID)
		if errs.From(err).Code != errs.CodeUnavailable {
			t.Fatalf("CollectInstancePacks() err = %v, want UNAVAILABLE", err)
		}
		if got := srv.batchDeleteReqs.Load(); got != 1 {
			t.Fatalf("batchDeleteReqs = %d, want 1", got)
		}
		if got := srv.singleDeleteReqs.Load(); got != 0 {
			t.Fatalf("singleDeleteReqs = %d, want 0", got)
		}
		if batchCalls != 1 {
			t.Fatalf("DeleteSnapshotPacksBatch calls = %d, want 1", batchCalls)
		}
		slices.Sort(deletedInDB)
		slices.Sort(wantDeleted)
		if !slices.Equal(deletedInDB, wantDeleted) {
			t.Fatalf("DB deleted pack IDs mismatch: got %d, want %d", len(deletedInDB), len(wantDeleted))
		}
		for id := range failIDs {
			if slices.Contains(deletedInDB, id) {
				t.Fatalf("failed pack %s must NEVER be deleted from DB", id)
			}
		}
	})

	t.Run("cross-tenant pack key fails closed with zero S3 deletes and zero DB deletes", func(t *testing.T) {
		goodKey, _ := scopeA.Key("instances", instID, "packs", "pck_001.pack")
		badKey, _ := scopeB.Key("instances", instID, "packs", "pck_evil.pack")
		orphans := []sqlc.SnapshotPack{
			{ID: "pck_001", TenantID: tenantA, ProjectID: "prj_1", InstanceID: instID, ObjectKey: goodKey, Deleting: true},
			{ID: "pck_evil", TenantID: tenantA, ProjectID: "prj_1", InstanceID: instID, ObjectKey: badKey, Deleting: true},
		}

		srv := newSvcMockS3(nil, time.Now(), 0, nil)
		defer srv.close()

		var (
			deletedInDB []string
			batchCalls  int
		)
		svc := NewSnapshotService(bothScopeMockStore{q: buildQueries(t, orphans, &deletedInDB, &batchCalls)}, nil, srv.store(t))
		err := svc.CollectInstancePacks(context.Background(), tenantA, instID)
		if !errors.Is(err, objectstore.ErrOutOfScope) {
			t.Fatalf("CollectInstancePacks() err = %v, want ErrOutOfScope", err)
		}
		if got := srv.totalReqs.Load(); got != 0 {
			t.Fatalf("totalReqs = %d, want 0", got)
		}
		if batchCalls != 0 || len(deletedInDB) != 0 {
			t.Fatalf("DB rows must NOT be deleted when scope check fails: batchCalls=%d deleted=%v", batchCalls, deletedInDB)
		}
	})

	t.Run("empty DeleteResult XML marks all packs unconfirmed with zero DB rows deleted", func(t *testing.T) {
		orphans := make([]sqlc.SnapshotPack, 5)
		for i := range orphans {
			id := fmt.Sprintf("pck_%03d", i)
			k, _ := scopeA.Key("instances", instID, "packs", id+".pack")
			orphans[i] = sqlc.SnapshotPack{
				ID: id, TenantID: tenantA, ProjectID: "prj_1", InstanceID: instID, ObjectKey: k, Deleting: true,
			}
		}

		srv := newSvcMockS3(nil, time.Now(), 0, nil)
		srv.rawDeleteBody = `<?xml version="1.0" encoding="UTF-8"?><DeleteResult></DeleteResult>`
		defer srv.close()

		var (
			deletedInDB []string
			batchCalls  int
		)
		svc := NewSnapshotService(bothScopeMockStore{q: buildQueries(t, orphans, &deletedInDB, &batchCalls)}, nil, srv.store(t))
		err := svc.CollectInstancePacks(context.Background(), tenantA, instID)
		if !errors.Is(err, objectstore.ErrUnconfirmedDelete) {
			t.Fatalf("CollectInstancePacks() err = %v, want ErrUnconfirmedDelete", err)
		}
		if batchCalls != 0 || len(deletedInDB) != 0 {
			t.Fatalf("zero DB pack rows must be deleted on empty DeleteResult: batchCalls=%d deleted=%v", batchCalls, deletedInDB)
		}
	})

	t.Run("partial DeleteResult omitting 3 of 5 keys only deletes the 2 confirmed pack rows in DB", func(t *testing.T) {
		orphans := make([]sqlc.SnapshotPack, 5)
		for i := range orphans {
			id := fmt.Sprintf("pck_%03d", i)
			k, _ := scopeA.Key("instances", instID, "packs", id+".pack")
			orphans[i] = sqlc.SnapshotPack{
				ID: id, TenantID: tenantA, ProjectID: "prj_1", InstanceID: instID, ObjectKey: k, Deleting: true,
			}
		}

		spuriousKey, _ := scopeB.Key("instances", instID, "packs", "evil.pack")
		srv := newSvcMockS3(nil, time.Now(), 0, nil)
		srv.rawDeleteBody = fmt.Sprintf(
			`<?xml version="1.0" encoding="UTF-8"?><DeleteResult><Deleted><Key>%s</Key></Deleted><Deleted><Key>%s</Key></Deleted><Deleted><Key>%s</Key></Deleted></DeleteResult>`,
			orphans[1].ObjectKey, orphans[4].ObjectKey, spuriousKey,
		)
		defer srv.close()

		var (
			deletedInDB []string
			batchCalls  int
		)
		svc := NewSnapshotService(bothScopeMockStore{q: buildQueries(t, orphans, &deletedInDB, &batchCalls)}, nil, srv.store(t))
		err := svc.CollectInstancePacks(context.Background(), tenantA, instID)
		if !errors.Is(err, objectstore.ErrUnconfirmedDelete) {
			t.Fatalf("CollectInstancePacks() err = %v, want ErrUnconfirmedDelete", err)
		}
		if batchCalls != 1 {
			t.Fatalf("DeleteSnapshotPacksBatch calls = %d, want 1", batchCalls)
		}
		slices.Sort(deletedInDB)
		want := []string{"pck_001", "pck_004"}
		if !slices.Equal(deletedInDB, want) {
			t.Fatalf("DB deleted pack IDs = %v, want %v", deletedInDB, want)
		}
	})
}

type fakePresignerNoBatch struct {
	mu          sync.Mutex
	deleted     []string
	inFlight    atomic.Int32
	maxInFlight atomic.Int32
	delay       time.Duration
}

func (f *fakePresignerNoBatch) PresignPutFor(context.Context, objectstore.Scope, string, time.Duration) (*url.URL, error) {
	return &url.URL{Scheme: "https", Host: "example.invalid"}, nil
}

func (f *fakePresignerNoBatch) PresignGetFor(context.Context, objectstore.Scope, string, time.Duration) (*url.URL, error) {
	return &url.URL{Scheme: "https", Host: "example.invalid"}, nil
}

func (f *fakePresignerNoBatch) List(context.Context, objectstore.Scope, string) ([]objectstore.ObjectInfo, error) {
	return nil, nil
}

func (f *fakePresignerNoBatch) Delete(_ context.Context, _ objectstore.Scope, key string) error {
	cur := f.inFlight.Add(1)
	for {
		prev := f.maxInFlight.Load()
		if cur <= prev || f.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer f.inFlight.Add(-1)
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	f.mu.Lock()
	f.deleted = append(f.deleted, key)
	f.mu.Unlock()
	return nil
}

func TestSnapshotStorageDeleteKeysBatchAndFallback(t *testing.T) {
	const (
		tenantA = "tnt_01h00000000000000000000001"
		tenantB = "tnt_01h00000000000000000000002"
	)
	scopeA, _ := objectstore.TenantScope(tenantA)
	scopeB, _ := objectstore.TenantScope(tenantB)

	t.Run("real objectstore uses DeleteBatch in <=1000 chunks and rejects cross-tenant key", func(t *testing.T) {
		keys := make([]string, 1200)
		for i := range keys {
			k, _ := scopeA.Key("instances", "ins_1", "packs", fmt.Sprintf("pck_%04d.pack", i))
			keys[i] = k
		}
		srv := newSvcMockS3(keys, time.Now(), 0, nil)
		defer srv.close()
		st := NewSnapshotStorage(srv.store(t), nil)

		if err := st.DeleteKeys(context.Background(), tenantA, keys); err != nil {
			t.Fatalf("DeleteKeys() err = %v", err)
		}
		if got := srv.batchDeleteReqs.Load(); got != 2 {
			t.Fatalf("batchDeleteReqs = %d, want 2", got)
		}
		if got := srv.singleDeleteReqs.Load(); got != 0 {
			t.Fatalf("singleDeleteReqs = %d, want 0", got)
		}

		evilKey, _ := scopeB.Key("instances", "ins_1", "packs", "secret.pack")
		before := srv.totalReqs.Load()
		chunk2Evil := append(append(slices.Clone(keys[:1001]), evilKey), keys[1001:]...)
		err := st.DeleteKeys(context.Background(), tenantA, chunk2Evil)
		if !errors.Is(err, objectstore.ErrOutOfScope) {
			t.Fatalf("DeleteKeys(cross-tenant at index 1001) err = %v, want ErrOutOfScope", err)
		}
		if srv.totalReqs.Load() != before {
			t.Fatal("cross-tenant DeleteKeys at index 1001 must issue zero HTTP requests")
		}
	})

	t.Run("non-batch SnapshotPresigner falls back to bounded-concurrent Delete", func(t *testing.T) {
		keys := make([]string, 32)
		for i := range keys {
			k, _ := scopeA.Key("instances", "ins_1", "packs", fmt.Sprintf("pck_%04d.pack", i))
			keys[i] = k
		}
		fake := &fakePresignerNoBatch{delay: 2 * time.Millisecond}
		st := NewSnapshotStorage(fake, nil)
		if err := st.DeleteKeys(context.Background(), tenantA, keys); err != nil {
			t.Fatalf("DeleteKeys() err = %v", err)
		}
		if len(fake.deleted) != len(keys) {
			t.Fatalf("deleted = %d, want %d", len(fake.deleted), len(keys))
		}
		if got := fake.maxInFlight.Load(); got < 2 || got > fallbackObjectDeleteConcurrency {
			t.Fatalf("maxInFlight = %d, want in [2, %d]", got, fallbackObjectDeleteConcurrency)
		}
	})
}

func TestTenantDeletionPurgeBatchDeleteAndContextCancellation(t *testing.T) {
	const tenantID = "tnt_01h00000000000000000000001"
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	osScope, _ := objectstore.TenantScope(tenantID)

	keys := make([]string, 1200)
	for i := range keys {
		k, _ := osScope.Key("instances", "ins_1", "packs", fmt.Sprintf("pck_%04d.pack", i))
		keys[i] = k
	}

	newPurgeService := func(t *testing.T, objects SnapshotObjects, tenantDeleted *bool) *TenantDeletionService {
		t.Helper()
		q := sqlc.New(mockQueryDB{
			query: func(query string, _ ...any) (pgx.Rows, error) {
				switch {
				case strings.Contains(query, "-- name: ListUnpurgedTenantInstances "),
					strings.Contains(query, "-- name: ListTenantSnapshotIDs "):
					return emptyRows{}, nil
				default:
					t.Fatalf("unexpected Query: %s", query)
					return emptyRows{}, nil
				}
			},
			exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
				switch {
				case strings.Contains(query, "-- name: InsertAuditLog "):
					return pgconn.NewCommandTag("INSERT 1"), nil
				case strings.Contains(query, "-- name: DeleteTenant "):
					*tenantDeleted = true
					return pgconn.NewCommandTag("DELETE 1"), nil
				default:
					t.Fatalf("unexpected Exec: %s", query)
					return pgconn.CommandTag{}, nil
				}
			},
		})
		return NewTenantDeletionService(
			bothScopeMockStore{q: q},
			audit.NewRecorder(fixedClock(now)),
			fixedClock(now),
			nil, nil, nil, objects, nil,
			DefaultTenantDeletionGrace,
			slog.New(slog.NewTextHandler(io.Discard, nil)),
		)
	}

	t.Run("batches 1200 tenant objects into 2 POST ?delete= requests", func(t *testing.T) {
		srv := newSvcMockS3(keys, now, 0, nil)
		defer srv.close()
		tenantDeleted := false
		svc := newPurgeService(t, srv.store(t), &tenantDeleted)

		if err := svc.purge(context.Background(), sqlc.Tenant{ID: tenantID, Slug: "acme", Name: "Acme"}); err != nil {
			t.Fatalf("purge() err = %v", err)
		}
		if !tenantDeleted {
			t.Fatal("expected DeleteTenant to run after objects purged")
		}
		if got := srv.batchDeleteReqs.Load(); got != 2 {
			t.Fatalf("batchDeleteReqs = %d, want 2", got)
		}
		if got := srv.singleDeleteReqs.Load(); got != 0 {
			t.Fatalf("singleDeleteReqs = %d, want 0", got)
		}
	})

	t.Run("canceled context stops before listing/deleting objects and preserves tenant row", func(t *testing.T) {
		srv := newSvcMockS3(keys, now, 0, nil)
		defer srv.close()
		tenantDeleted := false
		svc := newPurgeService(t, srv.store(t), &tenantDeleted)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := svc.purge(ctx, sqlc.Tenant{ID: tenantID, Slug: "acme", Name: "Acme"})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("purge(canceled) err = %v, want context.Canceled", err)
		}
		if tenantDeleted {
			t.Fatal("DeleteTenant must NOT run when ctx is canceled")
		}
		if got := srv.totalReqs.Load(); got != 0 {
			t.Fatalf("totalReqs = %d, want 0 on pre-canceled ctx", got)
		}
	})

	t.Run("partial S3 delete failure aborts DeleteTenant", func(t *testing.T) {
		srv := newSvcMockS3(keys[:10], now, 0, map[string]string{keys[4]: "AccessDenied"})
		defer srv.close()
		tenantDeleted := false
		svc := newPurgeService(t, srv.store(t), &tenantDeleted)

		err := svc.purge(context.Background(), sqlc.Tenant{ID: tenantID, Slug: "acme", Name: "Acme"})
		if err == nil || !strings.Contains(err.Error(), "delete tenant object") {
			t.Fatalf("purge() err = %v, want delete tenant object error", err)
		}
		if tenantDeleted {
			t.Fatal("DeleteTenant must NOT run when object deletion fails")
		}
	})
}

func TestAgentArtifactGCBatchDeleteLockOrderAndPartialFailure(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	oldMod := now.Add(-72 * time.Hour)
	markedOld := now.Add(-48 * time.Hour)
	markedRecent := now.Add(-2 * time.Hour)

	makeSHA := func(n int) string { return fmt.Sprintf("%064x", n) }
	keyOf := func(sha string) string {
		k, err := agentartifact.ObjectKey(sha)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}

	eligibleSHAs := make([]string, 10)
	for i := range 10 {
		eligibleSHAs[i] = makeSHA(100 + i)
	}
	failSHA1, failSHA2 := eligibleSHAs[2], eligibleSHAs[7]
	referencedSHA := makeSHA(50)
	heldSHA := makeSHA(51)
	unmarkedSHA := makeSHA(52)
	withinGraceSHA := makeSHA(53)

	allSHAs := append([]string{withinGraceSHA, unmarkedSHA, heldSHA, referencedSHA}, eligibleSHAs...)
	slices.Reverse(allSHAs)
	listKeys := make([]string, len(allSHAs))
	for i, sha := range allSHAs {
		listKeys[i] = keyOf(sha)
	}

	srv := newSvcMockS3(listKeys, oldMod, 0, map[string]string{
		keyOf(failSHA1): "AccessDenied",
		keyOf(failSHA2): "AccessDenied",
	})
	defer srv.close()

	var (
		lockedOrder  []string
		clearedMarks []string
		markedUnref  []string
		deletedHolds []string
		auditCount   int
		txCount      int
	)
	q := sqlc.New(mockQueryDB{
		queryRow: func(query string, args ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: GetAgentPackageSettings "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*[]byte) = []byte(`{"gc_unreferenced_objects":true}`)
					return nil
				}}
			case strings.Contains(query, "-- name: AgentArtifactObjectReferenced "):
				sha := args[0].(string)
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*bool) = sha == referencedSHA
					return nil
				}}
			case strings.Contains(query, "-- name: GetAgentArtifactHold "):
				sha := args[0].(string)
				switch sha {
				case unmarkedSHA:
					return instanceErrorRow{err: pgx.ErrNoRows}
				case heldSHA:
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = sha
						*dest[1].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: now.Add(24 * time.Hour), Valid: true}
						*dest[2].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: markedOld, Valid: true}
						return nil
					}}
				case withinGraceSHA:
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = sha
						*dest[1].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: oldMod, Valid: true}
						*dest[2].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: markedRecent, Valid: true}
						return nil
					}}
				default:
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = sha
						*dest[1].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: oldMod, Valid: true}
						*dest[2].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: markedOld, Valid: true}
						return nil
					}}
				}
			default:
				t.Fatalf("unexpected QueryRow: %s", query)
				return nil
			}
		},
		exec: func(query string, args ...any) (pgconn.CommandTag, error) {
			switch {
			case strings.Contains(query, "-- name: LockAgentArtifactObject "):
				lockedOrder = append(lockedOrder, args[0].(string))
				return pgconn.NewCommandTag("SELECT 1"), nil
			case strings.Contains(query, "-- name: ClearAgentArtifactObjectMark "):
				clearedMarks = append(clearedMarks, args[0].(string))
				return pgconn.NewCommandTag("UPDATE 1"), nil
			case strings.Contains(query, "-- name: MarkAgentArtifactObjectUnreferenced "):
				markedUnref = append(markedUnref, args[0].(string))
				return pgconn.NewCommandTag("INSERT 1"), nil
			case strings.Contains(query, "-- name: DeleteAgentArtifactHold "):
				deletedHolds = append(deletedHolds, args[0].(string))
				return pgconn.NewCommandTag("DELETE 1"), nil
			case strings.Contains(query, "-- name: DeleteExpiredAgentArtifactHolds "):
				return pgconn.NewCommandTag("DELETE 0"), nil
			case strings.Contains(query, "-- name: InsertAuditLog "):
				auditCount++
				return pgconn.NewCommandTag("INSERT 1"), nil
			default:
				t.Fatalf("unexpected Exec: %s", query)
				return pgconn.CommandTag{}, nil
			}
		},
	})

	st := countingArtifactGCStore{q: q, txCount: &txCount}
	gc := NewAgentArtifactGC(st, audit.NewRecorder(fixedClock(now)), fixedClock(now), srv.store(t), slog.New(slog.NewTextHandler(io.Discard, nil)))
	deleted, err := gc.CollectAgentArtifactObjects(context.Background())
	if err != nil {
		t.Fatalf("CollectAgentArtifactObjects() err = %v", err)
	}
	if deleted != 8 {
		t.Fatalf("deleted = %d, want 8 (10 eligible - 2 S3 failures)", deleted)
	}
	if !slices.IsSorted(lockedOrder) || len(lockedOrder) != len(allSHAs) {
		t.Fatalf("advisory locks must be acquired in ascending sha order for all %d candidates; got %d sorted=%v",
			len(allSHAs), len(lockedOrder), slices.IsSorted(lockedOrder))
	}
	if !slices.Equal(clearedMarks, []string{referencedSHA}) {
		t.Fatalf("clearedMarks = %v, want [%s]", clearedMarks, referencedSHA)
	}
	if !slices.Equal(markedUnref, []string{unmarkedSHA}) {
		t.Fatalf("markedUnref = %v, want [%s]", markedUnref, unmarkedSHA)
	}
	if len(deletedHolds) != 8 {
		t.Fatalf("deletedHolds = %d, want 8", len(deletedHolds))
	}
	if slices.Contains(deletedHolds, failSHA1) || slices.Contains(deletedHolds, failSHA2) {
		t.Fatalf("failed S3 objects must NOT have their hold rows deleted: %v", deletedHolds)
	}
	if got := srv.batchDeleteReqs.Load(); got != 1 {
		t.Fatalf("batchDeleteReqs = %d, want 1", got)
	}
	if got := srv.singleDeleteReqs.Load(); got != 0 {
		t.Fatalf("singleDeleteReqs = %d, want 0", got)
	}
	if auditCount != 1 {
		t.Fatalf("auditCount = %d, want 1", auditCount)
	}
	if txCount != 2 {
		t.Fatalf("txCount = %d, want 2", txCount)
	}
}

type countingArtifactGCStore struct {
	Store
	q       *sqlc.Queries
	txCount *int
}

func (s countingArtifactGCStore) Queries() *sqlc.Queries { return s.q }
func (s countingArtifactGCStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	*s.txCount++
	return fn(s.q)
}

func TestAgentArtifactGCMultiChunkAndCancellation(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	oldMod := now.Add(-72 * time.Hour)
	markedOld := now.Add(-48 * time.Hour)

	const total = 300
	listKeys := make([]string, total)
	for i := range total {
		sha := fmt.Sprintf("%064x", i+1)
		k, err := agentartifact.ObjectKey(sha)
		if err != nil {
			t.Fatal(err)
		}
		listKeys[i] = k
	}

	makeQueries := func(t *testing.T) *sqlc.Queries {
		t.Helper()
		return sqlc.New(mockQueryDB{
			queryRow: func(query string, args ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetAgentPackageSettings "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*[]byte) = []byte(`{"gc_unreferenced_objects":true}`)
						return nil
					}}
				case strings.Contains(query, "-- name: AgentArtifactObjectReferenced "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*bool) = false
						return nil
					}}
				case strings.Contains(query, "-- name: GetAgentArtifactHold "):
					sha := args[0].(string)
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = sha
						*dest[1].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: oldMod, Valid: true}
						*dest[2].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: markedOld, Valid: true}
						return nil
					}}
				default:
					t.Fatalf("unexpected QueryRow: %s", query)
					return nil
				}
			},
			exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
				switch {
				case strings.Contains(query, "-- name: LockAgentArtifactObject "),
					strings.Contains(query, "-- name: DeleteAgentArtifactHold "),
					strings.Contains(query, "-- name: DeleteExpiredAgentArtifactHolds "),
					strings.Contains(query, "-- name: InsertAuditLog "):
					return pgconn.NewCommandTag("OK 1"), nil
				default:
					t.Fatalf("unexpected Exec: %s", query)
					return pgconn.CommandTag{}, nil
				}
			},
		})
	}

	t.Run("300 eligible objects run in bounded chunk transactions and POST ?delete= requests", func(t *testing.T) {
		srv := newSvcMockS3(listKeys, oldMod, 0, nil)
		defer srv.close()
		var txCount int
		gc := NewAgentArtifactGC(
			countingArtifactGCStore{q: makeQueries(t), txCount: &txCount},
			audit.NewRecorder(fixedClock(now)),
			fixedClock(now),
			srv.store(t),
			slog.New(slog.NewTextHandler(io.Discard, nil)),
		)
		deleted, err := gc.CollectAgentArtifactObjects(context.Background())
		if err != nil {
			t.Fatalf("CollectAgentArtifactObjects() err = %v", err)
		}
		if deleted != total {
			t.Fatalf("deleted = %d, want %d", deleted, total)
		}
		wantChunks := (total + artifactGCBatchSize - 1) / artifactGCBatchSize
		if got := srv.batchDeleteReqs.Load(); got != int64(wantChunks) {
			t.Fatalf("batchDeleteReqs = %d, want %d", got, wantChunks)
		}
		if txCount != wantChunks+1 {
			t.Fatalf("txCount = %d, want %d", txCount, wantChunks+1)
		}
	})

	t.Run("context canceled after chunk 1 stops cleanly with chunk 1 count", func(t *testing.T) {
		srv := newSvcMockS3(listKeys, oldMod, 0, nil)
		defer srv.close()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var txCount int
		st := cancelAfterTxStore{
			q:           makeQueries(t),
			txCount:     &txCount,
			cancelAfter: 1,
			cancel:      cancel,
		}
		gc := NewAgentArtifactGC(
			st,
			audit.NewRecorder(fixedClock(now)),
			fixedClock(now),
			srv.store(t),
			slog.New(slog.NewTextHandler(io.Discard, nil)),
		)
		deleted, err := gc.CollectAgentArtifactObjects(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("CollectAgentArtifactObjects() err = %v, want context.Canceled", err)
		}
		if deleted != artifactGCBatchSize {
			t.Fatalf("deleted = %d, want %d (chunk 1 only)", deleted, artifactGCBatchSize)
		}
		if got := srv.batchDeleteReqs.Load(); got != 1 {
			t.Fatalf("batchDeleteReqs = %d, want 1", got)
		}
	})
}

type fakeBatchCollector struct {
	listObjs       []objectstore.ObjectInfo
	deleteBatchErr error
}

func (f *fakeBatchCollector) List(context.Context, objectstore.Scope, string) ([]objectstore.ObjectInfo, error) {
	return f.listObjs, nil
}

func (f *fakeBatchCollector) Delete(context.Context, objectstore.Scope, string) error {
	return f.deleteBatchErr
}

func (f *fakeBatchCollector) DeleteBatch(context.Context, objectstore.Scope, []string) error {
	return f.deleteBatchErr
}

func TestAgentArtifactGCFatalErrorOmittedConfirmationAndTimeout(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	oldMod := now.Add(-72 * time.Hour)
	markedOld := now.Add(-48 * time.Hour)

	shas := make([]string, 5)
	keys := make([]string, 5)
	objs := make([]objectstore.ObjectInfo, 5)
	for i := range 5 {
		shas[i] = fmt.Sprintf("%064x", i+1)
		k, err := agentartifact.ObjectKey(shas[i])
		if err != nil {
			t.Fatal(err)
		}
		keys[i] = k
		objs[i] = objectstore.ObjectInfo{Key: k, Size: 1024, LastModified: oldMod}
	}

	buildGC := func(t *testing.T, collector ArtifactObjectCollector, deletedHolds *[]string, auditCount *int) *AgentArtifactGC {
		t.Helper()
		q := sqlc.New(mockQueryDB{
			queryRow: func(query string, args ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetAgentPackageSettings "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*[]byte) = []byte(`{"gc_unreferenced_objects":true}`)
						return nil
					}}
				case strings.Contains(query, "-- name: AgentArtifactObjectReferenced "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*bool) = false
						return nil
					}}
				case strings.Contains(query, "-- name: GetAgentArtifactHold "):
					sha := args[0].(string)
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = sha
						*dest[1].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: oldMod, Valid: true}
						*dest[2].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: markedOld, Valid: true}
						return nil
					}}
				default:
					t.Fatalf("unexpected QueryRow: %s", query)
					return nil
				}
			},
			exec: func(query string, args ...any) (pgconn.CommandTag, error) {
				switch {
				case strings.Contains(query, "-- name: LockAgentArtifactObject "),
					strings.Contains(query, "-- name: DeleteExpiredAgentArtifactHolds "):
					return pgconn.NewCommandTag("OK 1"), nil
				case strings.Contains(query, "-- name: DeleteAgentArtifactHold "):
					*deletedHolds = append(*deletedHolds, args[0].(string))
					return pgconn.NewCommandTag("DELETE 1"), nil
				case strings.Contains(query, "-- name: InsertAuditLog "):
					*auditCount++
					return pgconn.NewCommandTag("INSERT 1"), nil
				default:
					t.Fatalf("unexpected Exec: %s", query)
					return pgconn.CommandTag{}, nil
				}
			},
		})
		return NewAgentArtifactGC(
			benchArtifactGCStore{q: q},
			audit.NewRecorder(fixedClock(now)),
			fixedClock(now),
			collector,
			slog.New(slog.NewTextHandler(io.Discard, nil)),
		)
	}

	unclassifiedErr := errors.New("storage backend fatal error")
	for _, tc := range []struct {
		name    string
		retErr  error
		wantErr error
	}{
		{name: "ErrOutOfScope fatal error", retErr: fmt.Errorf("%w: bad", objectstore.ErrOutOfScope), wantErr: objectstore.ErrOutOfScope},
		{name: "unclassified storage fatal error", retErr: unclassifiedErr, wantErr: unclassifiedErr},
		{name: "DeleteBatchError with unrelated failed key fails closed", retErr: &objectstore.DeleteBatchError{Failed: map[string]error{"other/key": unclassifiedErr}}, wantErr: unclassifiedErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				deletedHolds []string
				auditCount   int
			)
			gc := buildGC(t, &fakeBatchCollector{listObjs: objs, deleteBatchErr: tc.retErr}, &deletedHolds, &auditCount)
			deleted, err := gc.CollectAgentArtifactObjects(context.Background())
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("CollectAgentArtifactObjects() err = %v, want %v", err, tc.wantErr)
			}
			if deleted != 0 {
				t.Fatalf("deleted = %d, want 0", deleted)
			}
			if len(deletedHolds) != 0 {
				t.Fatalf("zero holds must be deleted on fatal error, got %v", deletedHolds)
			}
			if auditCount != 0 {
				t.Fatalf("auditCount = %d, want 0", auditCount)
			}
		})
	}

	t.Run("empty DeleteResult XML leaves zero holds deleted and zero delete audits", func(t *testing.T) {
		srv := newSvcMockS3(keys, oldMod, 0, nil)
		srv.rawDeleteBody = `<?xml version="1.0" encoding="UTF-8"?><DeleteResult></DeleteResult>`
		defer srv.close()

		var (
			deletedHolds []string
			auditCount   int
		)
		gc := buildGC(t, srv.store(t), &deletedHolds, &auditCount)
		deleted, err := gc.CollectAgentArtifactObjects(context.Background())
		if err != nil {
			t.Fatalf("CollectAgentArtifactObjects() err = %v", err)
		}
		if deleted != 0 {
			t.Fatalf("deleted = %d, want 0", deleted)
		}
		if len(deletedHolds) != 0 {
			t.Fatalf("zero holds must be deleted on empty DeleteResult, got %v", deletedHolds)
		}
		if auditCount != 0 {
			t.Fatalf("auditCount = %d, want 0", auditCount)
		}
	})

	t.Run("partial DeleteResult confirming 2 of 5 keys only deletes 2 holds", func(t *testing.T) {
		srv := newSvcMockS3(keys, oldMod, 0, nil)
		srv.rawDeleteBody = fmt.Sprintf(
			`<?xml version="1.0" encoding="UTF-8"?><DeleteResult><Deleted><Key>%s</Key></Deleted><Deleted><Key>%s</Key></Deleted></DeleteResult>`,
			keys[0], keys[3],
		)
		defer srv.close()

		var (
			deletedHolds []string
			auditCount   int
		)
		gc := buildGC(t, srv.store(t), &deletedHolds, &auditCount)
		deleted, err := gc.CollectAgentArtifactObjects(context.Background())
		if err != nil {
			t.Fatalf("CollectAgentArtifactObjects() err = %v", err)
		}
		if deleted != 2 {
			t.Fatalf("deleted = %d, want 2", deleted)
		}
		slices.Sort(deletedHolds)
		want := []string{shas[0], shas[3]}
		if !slices.Equal(deletedHolds, want) {
			t.Fatalf("deletedHolds = %v, want %v", deletedHolds, want)
		}
		if auditCount != 1 {
			t.Fatalf("auditCount = %d, want 1", auditCount)
		}
	})

	t.Run("hung S3 server trips bounded per-chunk deleteTimeout without deleting holds", func(t *testing.T) {
		srv := newSvcMockS3(keys, oldMod, 0, nil)
		defer srv.close()

		var (
			deletedHolds []string
			auditCount   int
		)
		gc := buildGC(t, srv.store(t), &deletedHolds, &auditCount)
		gc.deleteTimeout = 25 * time.Millisecond

		srv.deleteRTT = 150 * time.Millisecond
		deleted, err := gc.CollectAgentArtifactObjects(context.Background())
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("CollectAgentArtifactObjects() err = %v, want context.DeadlineExceeded", err)
		}
		if deleted != 0 {
			t.Fatalf("deleted = %d, want 0", deleted)
		}
		if len(deletedHolds) != 0 {
			t.Fatalf("zero holds must be deleted on hung S3 timeout, got %v", deletedHolds)
		}
		if auditCount != 0 {
			t.Fatalf("auditCount = %d, want 0", auditCount)
		}
	})

	t.Run("partial confirmation before deleteTimeout rolls back chunk with zero holds deleted", func(t *testing.T) {
		var (
			deletedHolds     []string
			expiredHoldCalls int
			auditCount       int
		)
		collector := &funcBatchCollector{
			listObjs: objs,
			deleteBatch: func(ctx context.Context, _ objectstore.Scope, reqKeys []string) error {
				<-ctx.Done()
				failed := make(map[string]error, len(reqKeys)-1)
				for _, k := range reqKeys[1:] {
					failed[k] = ctx.Err()
				}
				return &objectstore.DeleteBatchError{Failed: failed}
			},
		}
		q := sqlc.New(mockQueryDB{
			queryRow: func(query string, args ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetAgentPackageSettings "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*[]byte) = []byte(`{"gc_unreferenced_objects":true}`)
						return nil
					}}
				case strings.Contains(query, "-- name: AgentArtifactObjectReferenced "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*bool) = false
						return nil
					}}
				case strings.Contains(query, "-- name: GetAgentArtifactHold "):
					sha := args[0].(string)
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = sha
						*dest[1].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: oldMod, Valid: true}
						*dest[2].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: markedOld, Valid: true}
						return nil
					}}
				default:
					t.Fatalf("unexpected QueryRow: %s", query)
					return nil
				}
			},
			exec: func(query string, args ...any) (pgconn.CommandTag, error) {
				switch {
				case strings.Contains(query, "-- name: LockAgentArtifactObject "):
					return pgconn.NewCommandTag("OK 1"), nil
				case strings.Contains(query, "-- name: DeleteExpiredAgentArtifactHolds "):
					expiredHoldCalls++
					return pgconn.NewCommandTag("DELETE 0"), nil
				case strings.Contains(query, "-- name: DeleteAgentArtifactHold "):
					deletedHolds = append(deletedHolds, args[0].(string))
					return pgconn.NewCommandTag("DELETE 1"), nil
				case strings.Contains(query, "-- name: InsertAuditLog "):
					auditCount++
					return pgconn.NewCommandTag("INSERT 1"), nil
				default:
					t.Fatalf("unexpected Exec: %s", query)
					return pgconn.CommandTag{}, nil
				}
			},
		})
		gc := NewAgentArtifactGC(
			benchArtifactGCStore{q: q},
			audit.NewRecorder(fixedClock(now)),
			fixedClock(now),
			collector,
			slog.New(slog.NewTextHandler(io.Discard, nil)),
		)
		gc.deleteTimeout = 20 * time.Millisecond

		deleted, err := gc.CollectAgentArtifactObjects(context.Background())
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("CollectAgentArtifactObjects() err = %v, want context.DeadlineExceeded", err)
		}
		if deleted != 0 {
			t.Fatalf("deleted = %d, want 0", deleted)
		}
		if len(deletedHolds) != 0 {
			t.Fatalf("zero holds must be deleted when deleteTimeout expires mid-batch, got %v", deletedHolds)
		}
		if expiredHoldCalls != 0 {
			t.Fatalf("DeleteExpiredAgentArtifactHolds must not run after chunk failure, got %d calls", expiredHoldCalls)
		}
		if auditCount != 0 {
			t.Fatalf("auditCount = %d, want 0", auditCount)
		}
	})

	t.Run("multi-chunk fatal error stops before chunk 2 with zero holds deleted", func(t *testing.T) {
		const multiTotal = artifactGCBatchSize + 6
		multiObjs := make([]objectstore.ObjectInfo, multiTotal)
		for i := range multiTotal {
			sha := fmt.Sprintf("%064x", 1000+i)
			k, err := agentartifact.ObjectKey(sha)
			if err != nil {
				t.Fatal(err)
			}
			multiObjs[i] = objectstore.ObjectInfo{Key: k, Size: 1024, LastModified: oldMod}
		}

		chunk1Err := errors.New("chunk 1 fatal storage error")
		var (
			batchCalls       atomic.Int32
			deletedHolds     []string
			expiredHoldCalls int
			auditCount       int
		)
		collector := &funcBatchCollector{
			listObjs: multiObjs,
			deleteBatch: func(context.Context, objectstore.Scope, []string) error {
				if batchCalls.Add(1) == 1 {
					return chunk1Err
				}
				return nil
			},
		}
		q := sqlc.New(mockQueryDB{
			queryRow: func(query string, args ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetAgentPackageSettings "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*[]byte) = []byte(`{"gc_unreferenced_objects":true}`)
						return nil
					}}
				case strings.Contains(query, "-- name: AgentArtifactObjectReferenced "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*bool) = false
						return nil
					}}
				case strings.Contains(query, "-- name: GetAgentArtifactHold "):
					sha := args[0].(string)
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = sha
						*dest[1].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: oldMod, Valid: true}
						*dest[2].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: markedOld, Valid: true}
						return nil
					}}
				default:
					t.Fatalf("unexpected QueryRow: %s", query)
					return nil
				}
			},
			exec: func(query string, args ...any) (pgconn.CommandTag, error) {
				switch {
				case strings.Contains(query, "-- name: LockAgentArtifactObject "):
					return pgconn.NewCommandTag("OK 1"), nil
				case strings.Contains(query, "-- name: DeleteExpiredAgentArtifactHolds "):
					expiredHoldCalls++
					return pgconn.NewCommandTag("DELETE 0"), nil
				case strings.Contains(query, "-- name: DeleteAgentArtifactHold "):
					deletedHolds = append(deletedHolds, args[0].(string))
					return pgconn.NewCommandTag("DELETE 1"), nil
				case strings.Contains(query, "-- name: InsertAuditLog "):
					auditCount++
					return pgconn.NewCommandTag("INSERT 1"), nil
				default:
					t.Fatalf("unexpected Exec: %s", query)
					return pgconn.CommandTag{}, nil
				}
			},
		})
		gc := NewAgentArtifactGC(
			benchArtifactGCStore{q: q},
			audit.NewRecorder(fixedClock(now)),
			fixedClock(now),
			collector,
			slog.New(slog.NewTextHandler(io.Discard, nil)),
		)

		deleted, err := gc.CollectAgentArtifactObjects(context.Background())
		if !errors.Is(err, chunk1Err) {
			t.Fatalf("CollectAgentArtifactObjects() err = %v, want %v", err, chunk1Err)
		}
		if got := batchCalls.Load(); got != 1 {
			t.Fatalf("batchCalls = %d, want 1 (chunk 2 must not be invoked after chunk 1 fatal error)", got)
		}
		if deleted != 0 {
			t.Fatalf("deleted = %d, want 0", deleted)
		}
		if len(deletedHolds) != 0 {
			t.Fatalf("zero holds must be deleted after chunk 1 fatal error, got %v", deletedHolds)
		}
		if expiredHoldCalls != 0 {
			t.Fatalf("DeleteExpiredAgentArtifactHolds must not run after chunk 1 fatal error, got %d calls", expiredHoldCalls)
		}
		if auditCount != 0 {
			t.Fatalf("auditCount = %d, want 0", auditCount)
		}
	})
}

type funcBatchCollector struct {
	listObjs    []objectstore.ObjectInfo
	deleteBatch func(context.Context, objectstore.Scope, []string) error
}

func (f *funcBatchCollector) List(context.Context, objectstore.Scope, string) ([]objectstore.ObjectInfo, error) {
	return f.listObjs, nil
}

func (f *funcBatchCollector) Delete(ctx context.Context, scope objectstore.Scope, key string) error {
	return f.deleteBatch(ctx, scope, []string{key})
}

func (f *funcBatchCollector) DeleteBatch(ctx context.Context, scope objectstore.Scope, keys []string) error {
	return f.deleteBatch(ctx, scope, keys)
}

type singleDeleteOnlyStore struct {
	st *objectstore.Store
}

func (s *singleDeleteOnlyStore) List(ctx context.Context, scope objectstore.Scope, prefix string) ([]objectstore.ObjectInfo, error) {
	return s.st.List(ctx, scope, prefix)
}

func (s *singleDeleteOnlyStore) Delete(ctx context.Context, scope objectstore.Scope, key string) error {
	return s.st.Delete(ctx, scope, key)
}

func TestObjectStoreServiceBatchVsSequentialDBAndAuditParity(t *testing.T) {
	const (
		tenantID = "tnt_01h00000000000000000000001"
		instID   = "ins_parity"
		snapID   = "snp_parity"
	)
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	osScope, err := objectstore.TenantScope(tenantID)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("SnapshotService.remove parity under NoSuchKey, partial failure, and fatal failure", func(t *testing.T) {
		snapPrefix, _ := osScope.Key("instances", instID, "snapshots", snapID)
		segKeys := make([]string, 10)
		for i := range segKeys {
			segKeys[i] = fmt.Sprintf("%s/%05d", snapPrefix, i)
		}

		type removeOutcome struct {
			errCode      errs.Code
			deletedSnaps int
			auditActions []string
		}
		runRemove := func(t *testing.T, useBatch bool, failKeys map[string]string, httpStatus int) removeOutcome {
			t.Helper()
			srv := newSvcMockS3(segKeys, now, 0, failKeys)
			srv.batchHTTPStatus = httpStatus
			srv.batchErrorCode = "AccessDenied"
			defer srv.close()

			var objects SnapshotObjects = srv.store(t)
			if !useBatch {
				objects = &singleDeleteOnlyStore{st: srv.store(t)}
			}

			var out removeOutcome
			q := sqlc.New(mockQueryDB{
				exec: func(query string, args ...any) (pgconn.CommandTag, error) {
					switch {
					case strings.Contains(query, "-- name: DeleteSnapshot "):
						out.deletedSnaps++
						return pgconn.NewCommandTag("DELETE 1"), nil
					case strings.Contains(query, "-- name: InsertAuditLog "):
						out.auditActions = append(out.auditActions, fmt.Sprintf("%v:%v:%v:%v", args[7], args[8], args[9], args[11]))
						return pgconn.NewCommandTag("INSERT 1"), nil
					default:
						t.Fatalf("unexpected Exec: %s", query)
						return pgconn.CommandTag{}, nil
					}
				},
			})
			svc := NewSnapshotService(bothScopeMockStore{q: q}, audit.NewRecorder(fixedClock(now)), objects)
			err := svc.remove(context.Background(), store.Scope{TenantID: tenantID}, sqlc.Snapshot{
				ID:            snapID,
				TenantID:      tenantID,
				InstanceID:    instID,
				ObjectKey:     snapPrefix,
				FormatVersion: 1,
			}, audit.Entry{
				TenantID: tenantID, ActorType: audit.ActorSystem, ActorID: "system",
				Action: "deleteInstanceSnapshot", ResourceType: "snapshot", ResourceID: snapID,
			})
			if err != nil {
				out.errCode = errs.From(err).Code
			}
			return out
		}

		for _, sc := range []struct {
			name       string
			failKeys   map[string]string
			httpStatus int
			wantCode   errs.Code
			wantSnaps  int
			wantAudits []string
		}{
			{
				name:       "idempotent_NoSuchKey",
				failKeys:   map[string]string{segKeys[2]: "NoSuchKey", segKeys[7]: "NoSuchKey"},
				wantCode:   "",
				wantSnaps:  1,
				wantAudits: []string{"deleteInstanceSnapshot:snapshot:" + snapID + ":success"},
			},
			{name: "partial_failure", failKeys: map[string]string{segKeys[4]: "AccessDenied"}, wantCode: errs.CodeUnavailable, wantSnaps: 0},
			{name: "fatal_failure", httpStatus: 403, wantCode: errs.CodeUnavailable, wantSnaps: 0},
		} {
			t.Run(sc.name, func(t *testing.T) {
				batchOut := runRemove(t, true, sc.failKeys, sc.httpStatus)
				seqOut := runRemove(t, false, sc.failKeys, sc.httpStatus)
				if batchOut.errCode != sc.wantCode || batchOut.deletedSnaps != sc.wantSnaps || !slices.Equal(batchOut.auditActions, sc.wantAudits) {
					t.Fatalf("batch outcome = %+v, want code=%q snaps=%d audits=%v", batchOut, sc.wantCode, sc.wantSnaps, sc.wantAudits)
				}
				if batchOut.errCode != seqOut.errCode || batchOut.deletedSnaps != seqOut.deletedSnaps || !slices.Equal(batchOut.auditActions, seqOut.auditActions) {
					t.Fatalf("batch vs sequential parity mismatch: batch=%+v seq=%+v", batchOut, seqOut)
				}
			})
		}
	})

	t.Run("SnapshotService.collectPacks parity under NoSuchKey, partial failure, and fatal failure", func(t *testing.T) {
		orphans := make([]sqlc.SnapshotPack, 12)
		for i := range orphans {
			id := fmt.Sprintf("pck_%02d", i)
			k, _ := osScope.Key("instances", instID, "packs", id+".pack")
			orphans[i] = sqlc.SnapshotPack{
				ID: id, TenantID: tenantID, ProjectID: "prj_1", InstanceID: instID, ObjectKey: k, Deleting: true,
			}
		}

		type collectOutcome struct {
			errCode     errs.Code
			deletedPack []string
		}
		runCollect := func(t *testing.T, useBatch bool, failKeys map[string]string, httpStatus int) collectOutcome {
			t.Helper()
			srv := newSvcMockS3(nil, now, 0, failKeys)
			srv.batchHTTPStatus = httpStatus
			srv.batchErrorCode = "AccessDenied"
			defer srv.close()

			var objects SnapshotObjects = srv.store(t)
			if !useBatch {
				objects = &singleDeleteOnlyStore{st: srv.store(t)}
			}

			var out collectOutcome
			q := sqlc.New(mockQueryDB{
				queryRow: func(query string, _ ...any) pgx.Row {
					switch {
					case strings.Contains(query, "-- name: LockSnapshotInstance "):
						return funcRow{scan: func(dest ...any) error {
							*dest[0].(*string) = instID
							*dest[1].(*string) = tenantID
							return nil
						}}
					case strings.Contains(query, "-- name: SnapshotOperationInProgress "),
						strings.Contains(query, "-- name: InstanceSnapshotRestoreGrantReferenced "):
						return funcRow{scan: func(dest ...any) error { *dest[0].(*bool) = false; return nil }}
					case strings.Contains(query, "-- name: GetInstanceRecovery "):
						return instanceErrorRow{err: pgx.ErrNoRows}
					default:
						t.Fatalf("unexpected QueryRow: %s", query)
						return nil
					}
				},
				query: func(query string, _ ...any) (pgx.Rows, error) {
					switch {
					case strings.Contains(query, "-- name: LockSnapshotPacksForGC "):
						return &stringSliceRows{items: []string{orphans[0].ID}}, nil
					case strings.Contains(query, "-- name: ClaimOrphanSnapshotPacks "):
						return &snapshotPackSliceRows{items: orphans}, nil
					default:
						t.Fatalf("unexpected Query: %s", query)
						return emptyRows{}, nil
					}
				},
				exec: func(query string, args ...any) (pgconn.CommandTag, error) {
					if strings.Contains(query, "-- name: DeleteSnapshotPacksBatch ") {
						out.deletedPack = append(out.deletedPack, args[1].([]string)...)
						return pgconn.NewCommandTag("DELETE"), nil
					}
					t.Fatalf("unexpected Exec: %s", query)
					return pgconn.CommandTag{}, nil
				},
			})
			svc := NewSnapshotService(bothScopeMockStore{q: q}, nil, objects)
			if err := svc.CollectInstancePacks(context.Background(), tenantID, instID); err != nil {
				out.errCode = errs.From(err).Code
			}
			slices.Sort(out.deletedPack)
			return out
		}

		for _, sc := range []struct {
			name        string
			failKeys    map[string]string
			httpStatus  int
			wantCode    errs.Code
			wantDeleted int
		}{
			{name: "idempotent_NoSuchKey", failKeys: map[string]string{orphans[1].ObjectKey: "NoSuchKey", orphans[9].ObjectKey: "NoSuchKey"}, wantCode: "", wantDeleted: 12},
			{name: "partial_failure", failKeys: map[string]string{orphans[3].ObjectKey: "AccessDenied", orphans[8].ObjectKey: "AccessDenied"}, wantCode: errs.CodeUnavailable, wantDeleted: 10},
			{name: "fatal_failure", httpStatus: 403, wantCode: errs.CodeUnavailable, wantDeleted: 0},
		} {
			t.Run(sc.name, func(t *testing.T) {
				batchOut := runCollect(t, true, sc.failKeys, sc.httpStatus)
				seqOut := runCollect(t, false, sc.failKeys, sc.httpStatus)
				if batchOut.errCode != sc.wantCode || len(batchOut.deletedPack) != sc.wantDeleted {
					t.Fatalf("batch outcome = %+v, want code=%q deleted=%d", batchOut, sc.wantCode, sc.wantDeleted)
				}
				if batchOut.errCode != seqOut.errCode || !slices.Equal(batchOut.deletedPack, seqOut.deletedPack) {
					t.Fatalf("batch vs sequential parity mismatch: batch=%+v seq=%+v", batchOut, seqOut)
				}
			})
		}
	})

	t.Run("TenantDeletionService.purge parity under NoSuchKey, partial failure, and fatal failure", func(t *testing.T) {
		tenantKeys := make([]string, 10)
		for i := range tenantKeys {
			k, _ := osScope.Key("instances", instID, "packs", fmt.Sprintf("pck_%02d.pack", i))
			tenantKeys[i] = k
		}

		type purgeOutcome struct {
			hasErr         bool
			deletedTenants int
			auditActions   []string
		}
		runPurge := func(t *testing.T, useBatch bool, failKeys map[string]string, httpStatus int) purgeOutcome {
			t.Helper()
			srv := newSvcMockS3(tenantKeys, now, 0, failKeys)
			srv.batchHTTPStatus = httpStatus
			srv.batchErrorCode = "AccessDenied"
			defer srv.close()

			var objects SnapshotObjects = srv.store(t)
			if !useBatch {
				objects = &singleDeleteOnlyStore{st: srv.store(t)}
			}

			var out purgeOutcome
			q := sqlc.New(mockQueryDB{
				query: func(query string, _ ...any) (pgx.Rows, error) {
					switch {
					case strings.Contains(query, "-- name: ListUnpurgedTenantInstances "),
						strings.Contains(query, "-- name: ListTenantSnapshotIDs "):
						return emptyRows{}, nil
					default:
						t.Fatalf("unexpected Query: %s", query)
						return emptyRows{}, nil
					}
				},
				exec: func(query string, args ...any) (pgconn.CommandTag, error) {
					switch {
					case strings.Contains(query, "-- name: InsertAuditLog "):
						out.auditActions = append(out.auditActions, fmt.Sprintf("%v:%v:%v:%v", args[7], args[8], args[9], args[11]))
						return pgconn.NewCommandTag("INSERT 1"), nil
					case strings.Contains(query, "-- name: DeleteTenant "):
						out.deletedTenants++
						return pgconn.NewCommandTag("DELETE 1"), nil
					default:
						t.Fatalf("unexpected Exec: %s", query)
						return pgconn.CommandTag{}, nil
					}
				},
			})
			svc := NewTenantDeletionService(
				bothScopeMockStore{q: q},
				audit.NewRecorder(fixedClock(now)),
				fixedClock(now),
				nil, nil, nil, objects, nil,
				DefaultTenantDeletionGrace,
				slog.New(slog.NewTextHandler(io.Discard, nil)),
			)
			out.hasErr = svc.purge(context.Background(), sqlc.Tenant{ID: tenantID, Slug: "acme", Name: "Acme"}) != nil
			return out
		}

		for _, sc := range []struct {
			name        string
			failKeys    map[string]string
			httpStatus  int
			wantErr     bool
			wantTenants int
			wantAudits  []string
		}{
			{
				name:        "idempotent_NoSuchKey",
				failKeys:    map[string]string{tenantKeys[0]: "NoSuchKey", tenantKeys[6]: "NoSuchKey"},
				wantErr:     false,
				wantTenants: 1,
				wantAudits:  []string{"purgeTenant:tenant:" + tenantID + ":success"},
			},
			{name: "partial_failure", failKeys: map[string]string{tenantKeys[5]: "AccessDenied"}, wantErr: true, wantTenants: 0},
			{name: "fatal_failure", httpStatus: 403, wantErr: true, wantTenants: 0},
		} {
			t.Run(sc.name, func(t *testing.T) {
				batchOut := runPurge(t, true, sc.failKeys, sc.httpStatus)
				seqOut := runPurge(t, false, sc.failKeys, sc.httpStatus)
				if batchOut.hasErr != sc.wantErr || batchOut.deletedTenants != sc.wantTenants || !slices.Equal(batchOut.auditActions, sc.wantAudits) {
					t.Fatalf("batch outcome = %+v, want err=%v tenants=%d audits=%v", batchOut, sc.wantErr, sc.wantTenants, sc.wantAudits)
				}
				if batchOut.hasErr != seqOut.hasErr || batchOut.deletedTenants != seqOut.deletedTenants || !slices.Equal(batchOut.auditActions, seqOut.auditActions) {
					t.Fatalf("batch vs sequential parity mismatch: batch=%+v seq=%+v", batchOut, seqOut)
				}
			})
		}
	})

	t.Run("AgentArtifactGC parity under NoSuchKey, partial failure, and fatal failure", func(t *testing.T) {
		oldMod := now.Add(-72 * time.Hour)
		markedOld := now.Add(-48 * time.Hour)
		shas := make([]string, 8)
		keys := make([]string, 8)
		for i := range 8 {
			shas[i] = fmt.Sprintf("%064x", 200+i)
			k, _ := agentartifact.ObjectKey(shas[i])
			keys[i] = k
		}

		type gcOutcome struct {
			deleted      int
			deletedHolds []string
			auditActions []string
		}
		runGC := func(t *testing.T, useBatch bool, failKeys map[string]string, httpStatus int) gcOutcome {
			t.Helper()
			srv := newSvcMockS3(keys, oldMod, 0, failKeys)
			srv.batchHTTPStatus = httpStatus
			srv.batchErrorCode = "AccessDenied"
			defer srv.close()

			var collector ArtifactObjectCollector = srv.store(t)
			if !useBatch {
				collector = &singleDeleteOnlyStore{st: srv.store(t)}
			}

			var out gcOutcome
			q := sqlc.New(mockQueryDB{
				queryRow: func(query string, args ...any) pgx.Row {
					switch {
					case strings.Contains(query, "-- name: GetAgentPackageSettings "):
						return funcRow{scan: func(dest ...any) error {
							*dest[0].(*[]byte) = []byte(`{"gc_unreferenced_objects":true}`)
							return nil
						}}
					case strings.Contains(query, "-- name: AgentArtifactObjectReferenced "):
						return funcRow{scan: func(dest ...any) error {
							*dest[0].(*bool) = false
							return nil
						}}
					case strings.Contains(query, "-- name: GetAgentArtifactHold "):
						sha := args[0].(string)
						return funcRow{scan: func(dest ...any) error {
							*dest[0].(*string) = sha
							*dest[1].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: oldMod, Valid: true}
							*dest[2].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: markedOld, Valid: true}
							return nil
						}}
					default:
						t.Fatalf("unexpected QueryRow: %s", query)
						return nil
					}
				},
				exec: func(query string, args ...any) (pgconn.CommandTag, error) {
					switch {
					case strings.Contains(query, "-- name: LockAgentArtifactObject "),
						strings.Contains(query, "-- name: DeleteExpiredAgentArtifactHolds "):
						return pgconn.NewCommandTag("OK 1"), nil
					case strings.Contains(query, "-- name: DeleteAgentArtifactHold "):
						out.deletedHolds = append(out.deletedHolds, args[0].(string))
						return pgconn.NewCommandTag("DELETE 1"), nil
					case strings.Contains(query, "-- name: InsertAuditLog "):
						out.auditActions = append(out.auditActions, fmt.Sprintf("%v:%v:%v:%v", args[7], args[8], args[9], args[11]))
						return pgconn.NewCommandTag("INSERT 1"), nil
					default:
						t.Fatalf("unexpected Exec: %s", query)
						return pgconn.CommandTag{}, nil
					}
				},
			})
			gc := NewAgentArtifactGC(
				benchArtifactGCStore{q: q},
				audit.NewRecorder(fixedClock(now)),
				fixedClock(now),
				collector,
				slog.New(slog.NewTextHandler(io.Discard, nil)),
			)
			deleted, err := gc.CollectAgentArtifactObjects(context.Background())
			if err != nil {
				t.Fatalf("CollectAgentArtifactObjects() err = %v", err)
			}
			out.deleted = deleted
			slices.Sort(out.deletedHolds)
			return out
		}

		for _, sc := range []struct {
			name        string
			failKeys    map[string]string
			httpStatus  int
			wantDeleted int
			wantAudits  []string
		}{
			{
				name:        "idempotent_NoSuchKey",
				failKeys:    map[string]string{keys[1]: "NoSuchKey", keys[5]: "NoSuchKey"},
				wantDeleted: 8,
				wantAudits:  []string{"collectAgentArtifactObjects:platform_settings:agent_packages:success"},
			},
			{
				name:        "partial_failure",
				failKeys:    map[string]string{keys[2]: "AccessDenied", keys[6]: "AccessDenied"},
				wantDeleted: 6,
				wantAudits:  []string{"collectAgentArtifactObjects:platform_settings:agent_packages:success"},
			},
			{name: "fatal_failure", httpStatus: 403, wantDeleted: 0},
		} {
			t.Run(sc.name, func(t *testing.T) {
				batchOut := runGC(t, true, sc.failKeys, sc.httpStatus)
				seqOut := runGC(t, false, sc.failKeys, sc.httpStatus)
				if batchOut.deleted != sc.wantDeleted || len(batchOut.deletedHolds) != sc.wantDeleted || !slices.Equal(batchOut.auditActions, sc.wantAudits) {
					t.Fatalf("batch outcome = %+v, want deleted=%d audits=%v", batchOut, sc.wantDeleted, sc.wantAudits)
				}
				if batchOut.deleted != seqOut.deleted || !slices.Equal(batchOut.deletedHolds, seqOut.deletedHolds) || !slices.Equal(batchOut.auditActions, seqOut.auditActions) {
					t.Fatalf("batch vs sequential parity mismatch: batch=%+v seq=%+v", batchOut, seqOut)
				}
			})
		}
	})
}

type cancelAfterTxStore struct {
	Store
	q           *sqlc.Queries
	txCount     *int
	cancelAfter int
	cancel      context.CancelFunc
}

func (s cancelAfterTxStore) Queries() *sqlc.Queries { return s.q }
func (s cancelAfterTxStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	*s.txCount++
	err := fn(s.q)
	if *s.txCount == s.cancelAfter && s.cancel != nil {
		s.cancel()
	}
	return err
}
