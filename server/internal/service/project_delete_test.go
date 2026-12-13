package service

import (
	"context"
	"errors"
	"strings"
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
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type bothScopeMockStore struct {
	Store
	q *sqlc.Queries
}

func (s bothScopeMockStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(s.q)
}

func (s bothScopeMockStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(s.q, nil)
}

type stringSliceRows struct {
	pgx.Rows
	items []string
	idx   int
}

func (r *stringSliceRows) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}

func (r *stringSliceRows) Scan(dest ...any) error {
	*dest[0].(*string) = r.items[r.idx-1]
	return nil
}

func (r *stringSliceRows) Close()     {}
func (r *stringSliceRows) Err() error { return nil }

type snapshotPackSliceRows struct {
	pgx.Rows
	items []sqlc.SnapshotPack
	idx   int
}

func (r *snapshotPackSliceRows) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}

func (r *snapshotPackSliceRows) Scan(dest ...any) error {
	p := r.items[r.idx-1]
	*dest[0].(*string) = p.ID
	*dest[1].(*string) = p.TenantID
	*dest[2].(*string) = p.ProjectID
	*dest[3].(*string) = p.InstanceID
	*dest[4].(*string) = p.OwnerID
	*dest[5].(*string) = p.ObjectKey
	*dest[6].(*int64) = p.SizeBytes
	*dest[9].(*bool) = p.Deleting
	return nil
}

func (r *snapshotPackSliceRows) Close()     {}
func (r *snapshotPackSliceRows) Err() error { return nil }

type fakeProjectSnapshotCleaner struct {
	removedSnapshots []string
	removeReasons    []string
	collectedInsts   []string
	removeErr        error
	collectErr       error
}

func (f *fakeProjectSnapshotCleaner) RemoveSystem(_ context.Context, _, snapshotID, reason string) error {
	f.removedSnapshots = append(f.removedSnapshots, snapshotID)
	f.removeReasons = append(f.removeReasons, reason)
	return f.removeErr
}

func (f *fakeProjectSnapshotCleaner) CollectInstancePacks(_ context.Context, _, instanceID string) error {
	f.collectedInsts = append(f.collectedInsts, instanceID)
	return f.collectErr
}

type fakeSnapshotObjects struct {
	listed  []objectstore.ObjectInfo
	deleted []string
	delErr  error
}

func (f *fakeSnapshotObjects) List(_ context.Context, _ objectstore.Scope, _ string) ([]objectstore.ObjectInfo, error) {
	return f.listed, nil
}

func (f *fakeSnapshotObjects) Delete(_ context.Context, _ objectstore.Scope, key string) error {
	f.deleted = append(f.deleted, key)
	return f.delErr
}

func projectRow(id, tenantID, slug string) pgx.Row {
	return funcRow{scan: func(dest ...any) error {
		*dest[0].(*string) = id
		*dest[1].(*string) = tenantID
		*dest[2].(*string) = "Demo"
		*dest[3].(*string) = slug
		*dest[5].(*string) = domain.ProjectActive
		return nil
	}}
}

func TestProjectDeleteSnapshotAndPackGC(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin"})
	ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

	t.Run("rejects immediately when non-purged instances exist without touching snapshots", func(t *testing.T) {
		cleaner := &fakeProjectSnapshotCleaner{}
		deletedProject := false
		q := sqlc.New(mockExecQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetProject "):
					return projectRow("prj_1", "tnt_1", "demo")
				case strings.Contains(query, "-- name: GetProjectMemberRole "):
					return instanceErrorRow{err: pgx.ErrNoRows}
				case strings.Contains(query, "-- name: CountProjectInstances "):
					return funcRow{scan: func(dest ...any) error { *dest[0].(*int64) = 2; return nil }}
				default:
					t.Fatalf("unexpected QueryRow: %s", query)
					return nil
				}
			},
			query: func(query string, _ ...any) (pgx.Rows, error) {
				t.Fatalf("must not list snapshots or packs while non-purged instances exist: %s", query)
				return emptyRows{}, nil
			},
			exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
				if strings.Contains(query, "-- name: DeleteProject ") {
					deletedProject = true
				}
				return pgconn.CommandTag{}, nil
			},
		})
		svc := &ProjectService{store: bothScopeMockStore{q: q}, audit: audit.NewRecorder(fixedClock(now)), snapshots: cleaner}

		err := svc.Delete(ctx, "prj_1")
		e := errs.From(err)
		if e.Code != errs.CodeInvalidState || e.Details["instances"] != int64(2) {
			t.Fatalf("Delete() err = %v (code=%q details=%v), want INVALID_STATE instances=2", err, e.Code, e.Details)
		}
		if deletedProject || len(cleaner.removedSnapshots) != 0 || len(cleaner.collectedInsts) != 0 {
			t.Fatalf("unexpected side effects: deleted=%v snaps=%v packs=%v", deletedProject, cleaner.removedSnapshots, cleaner.collectedInsts)
		}
	})

	t.Run("cleans residual snapshots and orphan packs then re-verifies count before delete", func(t *testing.T) {
		cleaner := &fakeProjectSnapshotCleaner{}
		lockCalls := 0
		countCalls := 0
		deletedProject := false
		auditedDelete := false

		q := sqlc.New(mockExecQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetProject "):
					return projectRow("prj_1", "tnt_1", "demo")
				case strings.Contains(query, "-- name: GetProjectMemberRole "):
					return instanceErrorRow{err: pgx.ErrNoRows}
				case strings.Contains(query, "-- name: CountProjectInstances "):
					countCalls++
					return funcRow{scan: func(dest ...any) error { *dest[0].(*int64) = 0; return nil }}
				default:
					t.Fatalf("unexpected QueryRow: %s", query)
					return nil
				}
			},
			query: func(query string, _ ...any) (pgx.Rows, error) {
				switch {
				case strings.Contains(query, "-- name: ListProjectSnapshotIDs "):
					return &stringSliceRows{items: []string{"snp_1", "snp_2"}}, nil
				case strings.Contains(query, "-- name: ListProjectSnapshotPackInstanceIDs "):
					return &stringSliceRows{items: []string{"ins_purged_1"}}, nil
				default:
					t.Fatalf("unexpected Query: %s", query)
					return emptyRows{}, nil
				}
			},
			exec: func(query string, args ...any) (pgconn.CommandTag, error) {
				switch {
				case strings.Contains(query, "-- name: LockProject "):
					lockCalls++
					return pgconn.NewCommandTag("SELECT 1"), nil
				case strings.Contains(query, "-- name: DeleteProject "):
					deletedProject = true
					return pgconn.NewCommandTag("DELETE 1"), nil
				case strings.Contains(query, "-- name: InsertAuditLog "):
					for _, a := range args {
						if s, ok := a.(string); ok && s == "deleteProject" {
							auditedDelete = true
						}
					}
					return pgconn.NewCommandTag("INSERT 1"), nil
				default:
					t.Fatalf("unexpected Exec: %s", query)
					return pgconn.CommandTag{}, nil
				}
			},
		})
		svc := &ProjectService{store: bothScopeMockStore{q: q}, audit: audit.NewRecorder(fixedClock(now)), snapshots: cleaner}

		if err := svc.Delete(ctx, "prj_1"); err != nil {
			t.Fatalf("Delete() err = %v", err)
		}
		if lockCalls != 2 || countCalls != 2 {
			t.Fatalf("LockProject=%d CountProjectInstances=%d, want 2 each (pre-check + TOCTOU re-check)", lockCalls, countCalls)
		}
		if len(cleaner.removedSnapshots) != 2 || cleaner.removedSnapshots[0] != "snp_1" || cleaner.removedSnapshots[1] != "snp_2" {
			t.Fatalf("removedSnapshots = %v, want [snp_1 snp_2]", cleaner.removedSnapshots)
		}
		if cleaner.removeReasons[0] != "project_deleted" || cleaner.removeReasons[1] != "project_deleted" {
			t.Fatalf("removeReasons = %v, want [project_deleted project_deleted]", cleaner.removeReasons)
		}
		if len(cleaner.collectedInsts) != 1 || cleaner.collectedInsts[0] != "ins_purged_1" {
			t.Fatalf("collectedInsts = %v, want [ins_purged_1]", cleaner.collectedInsts)
		}
		if !deletedProject || !auditedDelete {
			t.Fatalf("deletedProject=%v auditedDelete=%v, want both true", deletedProject, auditedDelete)
		}
	})

	t.Run("aborts delete if concurrent instance creation happens during snapshot GC (TOCTOU)", func(t *testing.T) {
		cleaner := &fakeProjectSnapshotCleaner{}
		countCalls := 0
		deletedProject := false

		q := sqlc.New(mockExecQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetProject "):
					return projectRow("prj_1", "tnt_1", "demo")
				case strings.Contains(query, "-- name: GetProjectMemberRole "):
					return instanceErrorRow{err: pgx.ErrNoRows}
				case strings.Contains(query, "-- name: CountProjectInstances "):
					countCalls++
					n := int64(0)
					if countCalls == 2 {
						n = 1
					}
					return funcRow{scan: func(dest ...any) error { *dest[0].(*int64) = n; return nil }}
				default:
					t.Fatalf("unexpected QueryRow: %s", query)
					return nil
				}
			},
			query: func(query string, _ ...any) (pgx.Rows, error) {
				switch {
				case strings.Contains(query, "-- name: ListProjectSnapshotIDs "):
					return &stringSliceRows{items: []string{"snp_1"}}, nil
				case strings.Contains(query, "-- name: ListProjectSnapshotPackInstanceIDs "):
					return emptyRows{}, nil
				default:
					t.Fatalf("unexpected Query: %s", query)
					return emptyRows{}, nil
				}
			},
			exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
				if strings.Contains(query, "-- name: DeleteProject ") {
					deletedProject = true
				}
				return pgconn.CommandTag{}, nil
			},
		})
		svc := &ProjectService{store: bothScopeMockStore{q: q}, audit: audit.NewRecorder(fixedClock(now)), snapshots: cleaner}

		err := svc.Delete(ctx, "prj_1")
		e := errs.From(err)
		if e.Code != errs.CodeInvalidState || e.Details["instances"] != int64(1) {
			t.Fatalf("Delete() err = %v (code=%q details=%v), want INVALID_STATE instances=1", err, e.Code, e.Details)
		}
		if deletedProject {
			t.Fatal("DeleteProject must not execute when TOCTOU re-check detects a new instance")
		}
	})

	t.Run("aborts project delete when orphan pack GC fails so S3 blobs are not leaked", func(t *testing.T) {
		cleaner := &fakeProjectSnapshotCleaner{collectErr: errs.New(errs.CodeUnavailable, "s3 unreachable")}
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
					return emptyRows{}, nil
				case strings.Contains(query, "-- name: ListProjectSnapshotPackInstanceIDs "):
					return &stringSliceRows{items: []string{"ins_purged_1"}}, nil
				default:
					t.Fatalf("unexpected Query: %s", query)
					return emptyRows{}, nil
				}
			},
			exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
				if strings.Contains(query, "-- name: DeleteProject ") {
					deletedProject = true
				}
				return pgconn.CommandTag{}, nil
			},
		})
		svc := &ProjectService{store: bothScopeMockStore{q: q}, audit: audit.NewRecorder(fixedClock(now)), snapshots: cleaner}

		err := svc.Delete(ctx, "prj_1")
		if errs.From(err).Code != errs.CodeUnavailable {
			t.Fatalf("Delete() err = %v, want UNAVAILABLE", err)
		}
		if deletedProject {
			t.Fatal("DeleteProject must not execute when pack GC fails")
		}
	})

	t.Run("deletes in a single tx when project has no residual snapshots or packs", func(t *testing.T) {
		cleaner := &fakeProjectSnapshotCleaner{}
		countCalls := 0
		deletedProject := false

		q := sqlc.New(mockExecQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetProject "):
					return projectRow("prj_1", "tnt_1", "demo")
				case strings.Contains(query, "-- name: GetProjectMemberRole "):
					return instanceErrorRow{err: pgx.ErrNoRows}
				case strings.Contains(query, "-- name: CountProjectInstances "):
					countCalls++
					return funcRow{scan: func(dest ...any) error { *dest[0].(*int64) = 0; return nil }}
				default:
					t.Fatalf("unexpected QueryRow: %s", query)
					return nil
				}
			},
			query: func(query string, _ ...any) (pgx.Rows, error) {
				switch {
				case strings.Contains(query, "-- name: ListProjectSnapshotIDs "),
					strings.Contains(query, "-- name: ListProjectSnapshotPackInstanceIDs "):
					return emptyRows{}, nil
				default:
					t.Fatalf("unexpected Query: %s", query)
					return emptyRows{}, nil
				}
			},
			exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
				if strings.Contains(query, "-- name: DeleteProject ") {
					deletedProject = true
					return pgconn.NewCommandTag("DELETE 1"), nil
				}
				return pgconn.NewCommandTag("INSERT 1"), nil
			},
		})
		svc := &ProjectService{store: bothScopeMockStore{q: q}, audit: audit.NewRecorder(fixedClock(now)), snapshots: cleaner}

		if err := svc.Delete(ctx, "prj_1"); err != nil {
			t.Fatalf("Delete() err = %v", err)
		}
		if countCalls != 1 || !deletedProject || len(cleaner.removedSnapshots) != 0 || len(cleaner.collectedInsts) != 0 {
			t.Fatalf("countCalls=%d deleted=%v snaps=%v packs=%v", countCalls, deletedProject, cleaner.removedSnapshots, cleaner.collectedInsts)
		}
	})
}

func TestSnapshotServiceCollectInstancePacks(t *testing.T) {
	tenantID := ids.New(ids.Tenant)
	packKey := "tenants/" + tenantID + "/instances/ins_1/packs/pck_1"

	t.Run("deletes residual deleting=true pack from object storage and database", func(t *testing.T) {
		objs := &fakeSnapshotObjects{}
		var deletedPackIDs []string
		q := sqlc.New(mockExecQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: LockSnapshotInstance "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "ins_1"
						*dest[1].(*string) = tenantID
						*dest[5].(*string) = string(domain.StatePurged)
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
					return &stringSliceRows{items: []string{"pck_1"}}, nil
				case strings.Contains(query, "-- name: ClaimOrphanSnapshotPacks "):
					return &snapshotPackSliceRows{items: []sqlc.SnapshotPack{
						{ID: "pck_1", TenantID: tenantID, ProjectID: "prj_1", InstanceID: "ins_1", ObjectKey: packKey, Deleting: true},
					}}, nil
				default:
					t.Fatalf("unexpected Query: %s", query)
					return emptyRows{}, nil
				}
			},
			exec: func(query string, args ...any) (pgconn.CommandTag, error) {
				if strings.Contains(query, "-- name: DeleteSnapshotPack ") {
					deletedPackIDs = append(deletedPackIDs, args[1].(string))
					return pgconn.NewCommandTag("DELETE 1"), nil
				}
				t.Fatalf("unexpected Exec: %s", query)
				return pgconn.CommandTag{}, nil
			},
		})
		svc := NewSnapshotService(bothScopeMockStore{q: q}, nil, objs)
		if err := svc.CollectInstancePacks(context.Background(), tenantID, "ins_1"); err != nil {
			t.Fatalf("CollectInstancePacks() err = %v", err)
		}
		if len(objs.deleted) != 1 || objs.deleted[0] != packKey {
			t.Fatalf("deleted S3 objects = %v, want [%s]", objs.deleted, packKey)
		}
		if len(deletedPackIDs) != 1 || deletedPackIDs[0] != "pck_1" {
			t.Fatalf("deleted pack DB rows = %v", deletedPackIDs)
		}
	})

	t.Run("wraps object storage delete failure as UNAVAILABLE without deleting DB row", func(t *testing.T) {
		objs := &fakeSnapshotObjects{delErr: errors.New("s3 503")}
		dbDeleted := false
		q := sqlc.New(mockExecQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: LockSnapshotInstance "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "ins_1"
						*dest[1].(*string) = tenantID
						*dest[5].(*string) = string(domain.StatePurged)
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
					return &stringSliceRows{items: []string{"pck_1"}}, nil
				case strings.Contains(query, "-- name: ClaimOrphanSnapshotPacks "):
					return &snapshotPackSliceRows{items: []sqlc.SnapshotPack{
						{ID: "pck_1", TenantID: tenantID, ProjectID: "prj_1", InstanceID: "ins_1", ObjectKey: packKey, Deleting: true},
					}}, nil
				default:
					t.Fatalf("unexpected Query: %s", query)
					return emptyRows{}, nil
				}
			},
			exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
				if strings.Contains(query, "-- name: DeleteSnapshotPack ") {
					dbDeleted = true
				}
				return pgconn.CommandTag{}, nil
			},
		})
		svc := NewSnapshotService(bothScopeMockStore{q: q}, nil, objs)
		err := svc.CollectInstancePacks(context.Background(), tenantID, "ins_1")
		if errs.From(err).Code != errs.CodeUnavailable {
			t.Fatalf("CollectInstancePacks() err = %v, want UNAVAILABLE", err)
		}
		if dbDeleted {
			t.Fatal("DeleteSnapshotPack must not run after S3 delete failure")
		}
	})
}
