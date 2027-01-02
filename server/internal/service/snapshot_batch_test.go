package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type batchCapableProjectCleaner struct {
	mu               sync.Mutex
	batchSnapIDs     []string
	batchReasons     []string
	collectedReturn  map[string]struct{}
	collectedCalled  []string
	singleRemoveCall int
	batchErr         error
	collectErr       error
}

func (f *batchCapableProjectCleaner) RemoveSystem(_ context.Context, _, _, _ string) error {
	f.mu.Lock()
	f.singleRemoveCall++
	f.mu.Unlock()
	return nil
}

func (f *batchCapableProjectCleaner) removeSystemBatch(_ context.Context, _ string, snapIDs []string, reason string) (map[string]struct{}, error) {
	f.mu.Lock()
	f.batchSnapIDs = append(f.batchSnapIDs, snapIDs...)
	f.batchReasons = append(f.batchReasons, reason)
	err := f.batchErr
	ret := f.collectedReturn
	f.mu.Unlock()
	return ret, err
}

func (f *batchCapableProjectCleaner) CollectInstancePacks(_ context.Context, _, instanceID string) error {
	f.mu.Lock()
	f.collectedCalled = append(f.collectedCalled, instanceID)
	err := f.collectErr
	f.mu.Unlock()
	return err
}

func TestProjectDeleteBatchCleanerSkipsAlreadyCollectedInstances(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin"})
	ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

	cleaner := &batchCapableProjectCleaner{
		collectedReturn: map[string]struct{}{"ins_1": {}, "ins_2": {}},
	}
	deletedProject := false
	q := sqlc.New(mockExecQueryDB{
		queryRow: func(query string, _ ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: GetProject "):
				return projectRow("prj_1", "tnt_1", "demo")
			case strings.Contains(query, "-- name: GetProjectMemberRole "):
				return instanceErrorRow{err: pgx.ErrNoRows}
			case strings.Contains(query, "-- name: CountProjectInstances "):
				return funcRow{scan: func(dest ...any) error { *dest[0].(*int64) = 0; return nil }}
			default:
				t.Fatalf("unexpected QueryRow: %s", query)
				return nil
			}
		},
		query: func(query string, _ ...any) (pgx.Rows, error) {
			switch {
			case strings.Contains(query, "-- name: ListProjectSnapshotIDs "):
				return &stringSliceRows{items: []string{"snp_1", "snp_2", "snp_3"}}, nil
			case strings.Contains(query, "-- name: ListProjectSnapshotPackInstanceIDs "):
				return &stringSliceRows{items: []string{"ins_1", "ins_2", "ins_orphan_1", "ins_orphan_2"}}, nil
			default:
				t.Fatalf("unexpected Query: %s", query)
				return emptyRows{}, nil
			}
		},
		exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
			switch {
			case strings.Contains(query, "-- name: LockProject "):
				return pgconn.NewCommandTag("SELECT 1"), nil
			case strings.Contains(query, "-- name: DeleteProject "):
				deletedProject = true
				return pgconn.NewCommandTag("DELETE 1"), nil
			case strings.Contains(query, "-- name: InsertAuditLog "):
				return pgconn.NewCommandTag("INSERT 1"), nil
			default:
				t.Fatalf("unexpected Exec: %s", query)
				return pgconn.CommandTag{}, nil
			}
		},
	})
	svc := &ProjectService{store: bothScopeMockStore{q: q}, audit: audit.NewRecorder(fixedClock(now)), snapshots: cleaner}

	if err := svc.Delete(ctx, "prj_1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if !deletedProject {
		t.Fatal("project was not deleted")
	}
	if cleaner.singleRemoveCall != 0 {
		t.Fatalf("single RemoveSystem calls = %d, want 0", cleaner.singleRemoveCall)
	}
	if !slices.Equal(cleaner.batchSnapIDs, []string{"snp_1", "snp_2", "snp_3"}) {
		t.Fatalf("batchSnapIDs = %v, want [snp_1 snp_2 snp_3]", cleaner.batchSnapIDs)
	}
	slices.Sort(cleaner.collectedCalled)
	if !slices.Equal(cleaner.collectedCalled, []string{"ins_orphan_1", "ins_orphan_2"}) {
		t.Fatalf("CollectInstancePacks called for %v, want only uncollected [ins_orphan_1 ins_orphan_2]", cleaner.collectedCalled)
	}
}

type threadSafePrefixSnapshotObjects struct {
	mu              sync.Mutex
	objects         []objectstore.ObjectInfo
	listCalls       int
	listPrefixCalls int
	deleted         []string
}

func (p *threadSafePrefixSnapshotObjects) List(_ context.Context, _ objectstore.Scope, prefix string) ([]objectstore.ObjectInfo, error) {
	p.mu.Lock()
	p.listCalls++
	dirPrefix := strings.TrimSuffix(prefix, "/") + "/"
	var out []objectstore.ObjectInfo
	for _, o := range p.objects {
		if strings.HasPrefix(o.Key, dirPrefix) {
			out = append(out, o)
		}
	}
	p.mu.Unlock()
	return out, nil
}

func (p *threadSafePrefixSnapshotObjects) ListKeyPrefix(_ context.Context, _ objectstore.Scope, keyPrefix string) ([]objectstore.ObjectInfo, error) {
	p.mu.Lock()
	p.listPrefixCalls++
	var out []objectstore.ObjectInfo
	for _, o := range p.objects {
		if strings.HasPrefix(o.Key, keyPrefix) {
			out = append(out, o)
		}
	}
	p.mu.Unlock()
	return out, nil
}

func (p *threadSafePrefixSnapshotObjects) Delete(_ context.Context, _ objectstore.Scope, key string) error {
	p.mu.Lock()
	p.deleted = append(p.deleted, key)
	p.mu.Unlock()
	return nil
}

func (p *threadSafePrefixSnapshotObjects) deletedSnapshot() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.deleted)
}

func TestSnapshotRemoveSystemBatchMockUnitMatrix(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	tenantID := ids.New(ids.Tenant)
	osScope, err := objectstore.TenantScope(tenantID)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("EmptyAndMissingReturnNilWithoutObjectCalls", func(t *testing.T) {
		t.Parallel()
		objs := &fakeSnapshotObjects{}
		q := sqlc.New(mockExecQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				if strings.Contains(query, "-- name: GetSnapshotByID ") {
					return instanceErrorRow{err: pgx.ErrNoRows}
				}
				t.Fatalf("unexpected QueryRow: %s", query)
				return nil
			},
		})
		svc := NewSnapshotService(bothScopeMockStore{q: q}, audit.NewRecorder(fixedClock(now)), objs)
		if err := svc.RemoveSystemBatch(t.Context(), tenantID, nil, "test"); err != nil {
			t.Fatalf("RemoveSystemBatch(nil): %v", err)
		}
		if err := svc.RemoveSystemBatch(t.Context(), tenantID, []string{"snp_missing_1", "snp_missing_1"}, "test"); err != nil {
			t.Fatalf("RemoveSystemBatch(missing): %v", err)
		}
		if len(objs.deleted) != 0 {
			t.Fatalf("deleted = %v, want empty", objs.deleted)
		}
	})

	t.Run("CollectPacksCalledOncePerV2InstanceAndAuditBatchPreserved", func(t *testing.T) {
		t.Parallel()
		const snapCount = 5
		snapIDs := make([]string, snapCount)
		snapsByID := make(map[string]sqlc.Snapshot, snapCount)
		var allKeys []objectstore.ObjectInfo
		for i := range snapCount {
			sid := fmt.Sprintf("snp_%02d", i)
			snapIDs[i] = sid
			key, kerr := osScope.Key("instances", "ins_1", "snapshots", sid)
			if kerr != nil {
				t.Fatal(kerr)
			}
			snapsByID[sid] = sqlc.Snapshot{
				ID:            sid,
				TenantID:      tenantID,
				InstanceID:    "ins_1",
				Type:          "manual",
				Status:        SnapshotAvailable,
				ObjectKey:     key,
				SizeBytes:     int64(1000 + i),
				FormatVersion: 2,
			}
			allKeys = append(allKeys, objectstore.ObjectInfo{Key: key + "/index.enc"})
		}
		packsDir, _ := osScope.Key("instances", "ins_1", "packs")
		unregPackKey := packsDir + "/snp_01-99999"
		regPackKey := packsDir + "/snp_01-00001"
		allKeys = append(allKeys,
			objectstore.ObjectInfo{Key: unregPackKey},
			objectstore.ObjectInfo{Key: regPackKey},
		)

		objs := &threadSafePrefixSnapshotObjects{objects: allKeys}
		var (
			claimCalls         atomic.Int64
			listPacksCalls     atomic.Int64
			deleteBatchCalls   atomic.Int64
			auditBatchCalls    atomic.Int64
			deletedSnapshotIDs []string
			auditedIDs         []string
			mu                 sync.Mutex
		)
		q := sqlc.New(mockExecQueryDB{
			queryRow: func(query string, args ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetSnapshotByID "):
					s := snapsByID[args[1].(string)]
					return breakGlassScanRow{val: s}
				case strings.Contains(query, "-- name: LockSnapshotInstance "):
					return lockSnapshotInstanceRow("ins_1", tenantID, "prj_1", "usr_1", domain.StatePurged, "")
				case strings.Contains(query, "-- name: LockSnapshot "):
					s := snapsByID[args[2].(string)]
					return breakGlassScanRow{val: s}
				case strings.Contains(query, "-- name: GetInstanceRecovery "):
					return instanceErrorRow{err: pgx.ErrNoRows}
				case strings.Contains(query, "-- name: SnapshotRestoreGrantReferenced "),
					strings.Contains(query, "-- name: SnapshotOperationInProgress "),
					strings.Contains(query, "-- name: InstanceSnapshotRestoreGrantReferenced "):
					return funcRow{scan: func(dest ...any) error { *dest[0].(*bool) = false; return nil }}
				case strings.Contains(query, "-- name: SetSnapshotStatus "):
					s := snapsByID[args[1].(string)]
					s.Status = SnapshotDeleting
					return breakGlassScanRow{val: s}
				default:
					t.Fatalf("unexpected QueryRow: %s", query)
					return nil
				}
			},
			query: func(query string, _ ...any) (pgx.Rows, error) {
				switch {
				case strings.Contains(query, "-- name: ListTenantActiveCopyProofPinnedSnapshotIDs "):
					return &stringSliceRows{}, nil
				case strings.Contains(query, "-- name: ListInstanceSnapshotPacks "):
					listPacksCalls.Add(1)
					return &snapshotPackSliceRows{items: []sqlc.SnapshotPack{{
						ID: "snp_01-00001", TenantID: tenantID, InstanceID: "ins_1", ObjectKey: regPackKey,
					}}}, nil
				case strings.Contains(query, "-- name: LockSnapshotPacksForGC "):
					return &stringSliceRows{items: []string{"snp_01-00001"}}, nil
				case strings.Contains(query, "-- name: ClaimOrphanSnapshotPacks "):
					claimCalls.Add(1)
					return &snapshotPackSliceRows{items: []sqlc.SnapshotPack{{
						ID: "snp_01-00001", TenantID: tenantID, InstanceID: "ins_1", ObjectKey: regPackKey, Deleting: true,
					}}}, nil
				default:
					t.Fatalf("unexpected Query: %s", query)
					return emptyRows{}, nil
				}
			},
			exec: func(query string, args ...any) (pgconn.CommandTag, error) {
				switch {
				case strings.Contains(query, "-- name: DeleteSnapshotPackRefs "):
					return pgconn.NewCommandTag("DELETE 1"), nil
				case strings.Contains(query, "-- name: DeleteSnapshotPacksBatch "):
					return pgconn.NewCommandTag("DELETE 1"), nil
				case strings.Contains(query, "-- name: DeleteSnapshotsBatch "):
					deleteBatchCalls.Add(1)
					mu.Lock()
					deletedSnapshotIDs = append(deletedSnapshotIDs, args[1].([]string)...)
					mu.Unlock()
					return pgconn.NewCommandTag(fmt.Sprintf("DELETE %d", len(args[1].([]string)))), nil
				case strings.Contains(query, "-- name: InsertAuditLogsBatch "):
					auditBatchCalls.Add(1)
					mu.Lock()
					auditedIDs = append(auditedIDs, args[9].([]string)...)
					mu.Unlock()
					return pgconn.NewCommandTag(fmt.Sprintf("INSERT %d", len(args[0].([]string)))), nil
				default:
					t.Fatalf("unexpected Exec: %s", query)
					return pgconn.CommandTag{}, nil
				}
			},
		})
		svc := NewSnapshotService(bothScopeMockStore{q: q}, audit.NewRecorder(fixedClock(now)), objs)
		if err := svc.RemoveSystemBatch(t.Context(), tenantID, snapIDs, "project_deleted"); err != nil {
			t.Fatalf("RemoveSystemBatch: %v", err)
		}
		if got := claimCalls.Load(); got != 1 {
			t.Fatalf("collectPacks ClaimOrphanSnapshotPacks calls = %d, want 1 (O(S), not O(S^2))", got)
		}
		if got := listPacksCalls.Load(); got != 1 {
			t.Fatalf("ListInstanceSnapshotPacks calls = %d, want 1", got)
		}
		if got := deleteBatchCalls.Load(); got != 1 || auditBatchCalls.Load() != 1 {
			t.Fatalf("deleteBatch=%d auditBatch=%d, want 1/1", got, auditBatchCalls.Load())
		}
		slices.Sort(deletedSnapshotIDs)
		slices.Sort(auditedIDs)
		if !slices.Equal(deletedSnapshotIDs, snapIDs) || !slices.Equal(auditedIDs, snapIDs) {
			t.Fatalf("deleted=%v audited=%v want=%v", deletedSnapshotIDs, auditedIDs, snapIDs)
		}
		gotDeleted := objs.deletedSnapshot()
		if !slices.Contains(gotDeleted, unregPackKey) || !slices.Contains(gotDeleted, regPackKey) {
			t.Fatalf("expected both unregistered and orphan registered packs deleted; got %v", gotDeleted)
		}
	})

	t.Run("S3FailureKeepsDeletingRowForCrashSafeRetry", func(t *testing.T) {
		t.Parallel()
		objKey, _ := osScope.Key("instances", "ins_1", "snapshots", "snp_1")
		objs := &fakeSnapshotObjects{
			listed: []objectstore.ObjectInfo{{Key: objKey + "/index.enc"}},
			delErr: errors.New("s3 503"),
		}
		var (
			markedDeleting bool
			deletedRow     bool
		)
		snap := sqlc.Snapshot{ID: "snp_1", TenantID: tenantID, InstanceID: "ins_1", Status: SnapshotAvailable, ObjectKey: objKey, FormatVersion: 1}
		q := sqlc.New(mockExecQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetSnapshotByID "), strings.Contains(query, "-- name: LockSnapshot "):
					return breakGlassScanRow{val: snap}
				case strings.Contains(query, "-- name: LockSnapshotInstance "):
					return lockSnapshotInstanceRow("ins_1", tenantID, "prj_1", "usr_1", domain.StatePurged, "")
				case strings.Contains(query, "-- name: GetInstanceRecovery "):
					return instanceErrorRow{err: pgx.ErrNoRows}
				case strings.Contains(query, "-- name: SnapshotRestoreGrantReferenced "),
					strings.Contains(query, "-- name: SnapshotOperationInProgress "):
					return funcRow{scan: func(dest ...any) error { *dest[0].(*bool) = false; return nil }}
				case strings.Contains(query, "-- name: SetSnapshotStatus "):
					markedDeleting = true
					s := snap
					s.Status = SnapshotDeleting
					return breakGlassScanRow{val: s}
				default:
					t.Fatalf("unexpected QueryRow: %s", query)
					return nil
				}
			},
			query: func(query string, _ ...any) (pgx.Rows, error) {
				if strings.Contains(query, "-- name: ListTenantActiveCopyProofPinnedSnapshotIDs ") {
					return &stringSliceRows{}, nil
				}
				t.Fatalf("unexpected Query: %s", query)
				return emptyRows{}, nil
			},
			exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
				if strings.Contains(query, "-- name: DeleteSnapshot") {
					deletedRow = true
				}
				return pgconn.NewCommandTag("DELETE 1"), nil
			},
		})
		svc := NewSnapshotService(bothScopeMockStore{q: q}, audit.NewRecorder(fixedClock(now)), objs)
		err := svc.RemoveSystemBatch(t.Context(), tenantID, []string{"snp_1"}, "project_deleted")
		if errs.From(err).Code != errs.CodeUnavailable {
			t.Fatalf("err = %v, want UNAVAILABLE", err)
		}
		if !markedDeleting {
			t.Fatal("snapshot must be marked deleting before S3 delete")
		}
		if deletedRow {
			t.Fatal("snapshot DB row must remain intact after S3 delete failure")
		}
	})
}

func TestSnapshotRemoveSystemBatchCopyProofPinBlocked(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	tenantID := ids.New(ids.Tenant)
	snap := sqlc.Snapshot{ID: "snp_pinned", TenantID: tenantID, InstanceID: "ins_1", Status: SnapshotAvailable, FormatVersion: 2}
	q := sqlc.New(mockExecQueryDB{
		queryRow: func(query string, _ ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: GetSnapshotByID "), strings.Contains(query, "-- name: LockSnapshot "):
				return breakGlassScanRow{val: snap}
			case strings.Contains(query, "-- name: LockSnapshotInstance "):
				return lockSnapshotInstanceRow("ins_1", tenantID, "prj_1", "usr_1", domain.StatePurged, "")
			case strings.Contains(query, "-- name: GetInstanceRecovery "):
				return instanceErrorRow{err: pgx.ErrNoRows}
			case strings.Contains(query, "-- name: SnapshotRestoreGrantReferenced "),
				strings.Contains(query, "-- name: SnapshotOperationInProgress "):
				return funcRow{scan: func(dest ...any) error { *dest[0].(*bool) = false; return nil }}
			default:
				t.Fatalf("unexpected QueryRow: %s", query)
				return nil
			}
		},
		query: func(query string, _ ...any) (pgx.Rows, error) {
			if strings.Contains(query, "-- name: ListTenantActiveCopyProofPinnedSnapshotIDs ") {
				return &stringSliceRows{items: []string{"snp_pinned"}}, nil
			}
			t.Fatalf("unexpected Query: %s", query)
			return emptyRows{}, nil
		},
	})
	svc := NewSnapshotService(bothScopeMockStore{q: q}, audit.NewRecorder(fixedClock(now)), &fakeSnapshotObjects{})
	err := svc.RemoveSystemBatch(t.Context(), tenantID, []string{"snp_pinned"}, "project_deleted")
	if errs.From(err).Code != errs.CodeInvalidState || !strings.Contains(err.Error(), "SNAPSHOT_PINNED_BY_RECOVERY_OR_MIGRATION") {
		t.Fatalf("err = %v, want INVALID_STATE SNAPSHOT_PINNED_BY_RECOVERY_OR_MIGRATION", err)
	}
}
