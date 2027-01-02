package service

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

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

func lockSnapshotInstanceRow(id, tenantID, projectID, ownerID string, state domain.InstanceState, archiveSnapID string) pgx.Row {
	return funcRow{scan: func(dest ...any) error {
		*dest[0].(*string) = id
		*dest[1].(*string) = tenantID
		*dest[2].(*string) = projectID
		*dest[3].(*string) = ownerID
		*dest[5].(*string) = string(state)
		if archiveSnapID != "" {
			*dest[37].(*pgtype.Text) = pgtype.Text{String: archiveSnapID, Valid: true}
		}
		return nil
	}}
}

func snapshotRow(id, tenantID, projectID, instanceID, ownerID, status, objectKey string) pgx.Row {
	return funcRow{scan: func(dest ...any) error {
		*dest[0].(*string) = id
		*dest[1].(*string) = tenantID
		*dest[2].(*string) = projectID
		*dest[3].(*string) = instanceID
		*dest[4].(*string) = ownerID
		*dest[5].(*string) = SnapshotReclaim
		*dest[6].(*string) = status
		*dest[7].(*string) = objectKey
		*dest[19].(*int32) = 1
		return nil
	}}
}

func TestArchiveSnapshotDeleteProtection(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tenantID := ids.New(ids.Tenant)
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_owner"})
	ctx = tenant.With(ctx, tenant.Scope{TenantID: tenantID, Role: authz.Member})

	newService := func(t *testing.T, instState domain.InstanceState, archiveSnapID, targetSnapID string) (*SnapshotService, *fakeSnapshotObjects, *bool) {
		t.Helper()
		objKey := "tenants/" + tenantID + "/snapshots/ins_1/" + targetSnapID
		objs := &fakeSnapshotObjects{
			listed: []objectstore.ObjectInfo{{Key: objKey}},
		}
		deletedRow := false
		q := sqlc.New(mockExecQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: LockSnapshotInstance "):
					return lockSnapshotInstanceRow("ins_1", tenantID, "prj_1", "usr_owner", instState, archiveSnapID)
				case strings.Contains(query, "-- name: GetProjectMemberRole "):
					return funcRow{scan: func(dest ...any) error { *dest[0].(*string) = authz.ProjectMember; return nil }}
				case strings.Contains(query, "-- name: GetSnapshotByID "),
					strings.Contains(query, "-- name: LockSnapshot "):
					return snapshotRow(targetSnapID, tenantID, "prj_1", "ins_1", "usr_owner", SnapshotAvailable, objKey)
				case strings.Contains(query, "-- name: SetSnapshotStatus "):
					return snapshotRow(targetSnapID, tenantID, "prj_1", "ins_1", "usr_owner", SnapshotDeleting, objKey)
				case strings.Contains(query, "-- name: SnapshotRecoveryReferenced "),
					strings.Contains(query, "-- name: SnapshotRestoreGrantReferenced "),
					strings.Contains(query, "-- name: SnapshotOperationInProgress "),
					strings.Contains(query, "-- name: HasActiveCopyProofPin "):
					return funcRow{scan: func(dest ...any) error { *dest[0].(*bool) = false; return nil }}
				default:
					t.Fatalf("unexpected QueryRow: %s", query)
					return nil
				}
			},
			exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
				switch {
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
		return NewSnapshotService(bothScopeMockStore{q: q}, audit.NewRecorder(fixedClock(now)), objs), objs, &deletedRow
	}

	t.Run("Delete blocks deleting archive_snapshot_id while instance is archived", func(t *testing.T) {
		svc, objs, deletedRow := newService(t, domain.StateArchived, "snp_archive", "snp_archive")
		err := svc.Delete(ctx, "ins_1", "snp_archive")
		e := errs.From(err)
		if e.Code != errs.CodeInvalidState || e.Details["snapshot_id"] != "snp_archive" {
			t.Fatalf("Delete() err = %v (code=%q details=%v), want INVALID_STATE snapshot_id=snp_archive", err, e.Code, e.Details)
		}
		if *deletedRow || len(objs.deleted) != 0 {
			t.Fatalf("unexpected delete side effects: deletedRow=%v objs=%v", *deletedRow, objs.deleted)
		}
	})

	t.Run("RemoveSystem blocks deleting archive_snapshot_id while instance is archived", func(t *testing.T) {
		svc, objs, deletedRow := newService(t, domain.StateArchived, "snp_archive", "snp_archive")
		err := svc.RemoveSystem(ctx, tenantID, "snp_archive", "test")
		e := errs.From(err)
		if e.Code != errs.CodeInvalidState || e.Details["snapshot_id"] != "snp_archive" {
			t.Fatalf("RemoveSystem() err = %v (code=%q details=%v), want INVALID_STATE snapshot_id=snp_archive", err, e.Code, e.Details)
		}
		if *deletedRow || len(objs.deleted) != 0 {
			t.Fatalf("unexpected delete side effects: deletedRow=%v objs=%v", *deletedRow, objs.deleted)
		}
	})

	t.Run("Delete allows deleting a non-archive snapshot while instance is archived", func(t *testing.T) {
		svc, objs, deletedRow := newService(t, domain.StateArchived, "snp_archive", "snp_manual_old")
		if err := svc.Delete(ctx, "ins_1", "snp_manual_old"); err != nil {
			t.Fatalf("Delete(other snapshot) err = %v", err)
		}
		if !*deletedRow || len(objs.deleted) != 1 {
			t.Fatalf("expected snapshot delete to succeed: deletedRow=%v objs=%v", *deletedRow, objs.deleted)
		}
	})

	t.Run("Delete succeeds for archive_snapshot_id once instance is purged", func(t *testing.T) {
		svc, objs, deletedRow := newService(t, domain.StatePurged, "snp_archive", "snp_archive")
		if err := svc.Delete(ctx, "ins_1", "snp_archive"); err != nil {
			t.Fatalf("Delete(purged archive snapshot) err = %v", err)
		}
		if !*deletedRow || len(objs.deleted) != 1 {
			t.Fatalf("expected snapshot delete to succeed: deletedRow=%v objs=%v", *deletedRow, objs.deleted)
		}
	})

	t.Run("RemoveSystem succeeds for archive_snapshot_id once instance is purged (no SweepReclaim or ProjectDelete deadlock)", func(t *testing.T) {
		svc, objs, deletedRow := newService(t, domain.StatePurged, "snp_archive", "snp_archive")
		if err := svc.RemoveSystem(ctx, tenantID, "snp_archive", "archive_expired"); err != nil {
			t.Fatalf("RemoveSystem(purged archive snapshot) err = %v", err)
		}
		if !*deletedRow || len(objs.deleted) != 1 {
			t.Fatalf("expected snapshot delete to succeed: deletedRow=%v objs=%v", *deletedRow, objs.deleted)
		}
	})
}

type prefixListerSnapshotObjects struct {
	objects         []objectstore.ObjectInfo
	listCalls       int
	listPrefixCalls int
	lastKeyPrefix   string
	deleted         []string
}

func (p *prefixListerSnapshotObjects) PresignPutFor(context.Context, objectstore.Scope, string, time.Duration) (*url.URL, error) {
	return &url.URL{}, nil
}

func (p *prefixListerSnapshotObjects) PresignGetFor(context.Context, objectstore.Scope, string, time.Duration) (*url.URL, error) {
	return &url.URL{}, nil
}

func (p *prefixListerSnapshotObjects) List(_ context.Context, _ objectstore.Scope, prefix string) ([]objectstore.ObjectInfo, error) {
	p.listCalls++
	dirPrefix := strings.TrimSuffix(prefix, "/") + "/"
	var out []objectstore.ObjectInfo
	for _, o := range p.objects {
		if strings.HasPrefix(o.Key, dirPrefix) {
			out = append(out, o)
		}
	}
	return out, nil
}

func (p *prefixListerSnapshotObjects) ListKeyPrefix(_ context.Context, _ objectstore.Scope, keyPrefix string) ([]objectstore.ObjectInfo, error) {
	p.listPrefixCalls++
	p.lastKeyPrefix = keyPrefix
	var out []objectstore.ObjectInfo
	for _, o := range p.objects {
		if strings.HasPrefix(o.Key, keyPrefix) {
			out = append(out, o)
		}
	}
	return out, nil
}

func (p *prefixListerSnapshotObjects) Delete(_ context.Context, _ objectstore.Scope, key string) error {
	p.deleted = append(p.deleted, key)
	return nil
}

func TestDeleteUnregisteredPacksUsesScopedPrefixAndSkipsDBWhenEmpty(t *testing.T) {
	tenantID := ids.New(ids.Tenant)
	sc, err := objectstore.TenantScope(tenantID)
	if err != nil {
		t.Fatal(err)
	}
	packsDir, err := sc.Key("instances", "ins_1", "packs")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("zero_matching_packs_skips_postgres_lookup", func(t *testing.T) {
		objs := &prefixListerSnapshotObjects{
			objects: []objectstore.ObjectInfo{
				{Key: packsDir + "/snp_healthy-00001"},
				{Key: packsDir + "/snp_healthy-00002"},
			},
		}
		dbQueries := 0
		q := sqlc.New(mockExecQueryDB{
			query: func(query string, _ ...any) (pgx.Rows, error) {
				dbQueries++
				t.Fatalf("must not query Postgres when scoped ListKeyPrefix returns 0 objects: %s", query)
				return emptyRows{}, nil
			},
		})
		svc := NewSnapshotService(bothScopeMockStore{q: q}, nil, objs)
		snap := sqlc.Snapshot{ID: "snp_del", TenantID: tenantID, InstanceID: "ins_1"}
		if err := svc.deleteUnregisteredPacks(context.Background(), sc, store.Scope{TenantID: tenantID}, snap); err != nil {
			t.Fatalf("deleteUnregisteredPacks: %v", err)
		}
		if objs.listCalls != 0 || objs.listPrefixCalls != 1 {
			t.Fatalf("listCalls=%d listPrefixCalls=%d, want 0/1", objs.listCalls, objs.listPrefixCalls)
		}
		if objs.lastKeyPrefix != packsDir+"/snp_del-" {
			t.Fatalf("lastKeyPrefix = %q, want %q", objs.lastKeyPrefix, packsDir+"/snp_del-")
		}
		if dbQueries != 0 || len(objs.deleted) != 0 {
			t.Fatalf("dbQueries=%d deleted=%v, want 0/[]", dbQueries, objs.deleted)
		}
	})

	t.Run("matching_packs_queries_db_and_deletes_only_unregistered", func(t *testing.T) {
		objs := &prefixListerSnapshotObjects{
			objects: []objectstore.ObjectInfo{
				{Key: packsDir + "/snp_del-00001"},
				{Key: packsDir + "/snp_del-00002"},
				{Key: packsDir + "/snp_other-00001"},
			},
		}
		dbQueries := 0
		q := sqlc.New(mockExecQueryDB{
			query: func(query string, _ ...any) (pgx.Rows, error) {
				if strings.Contains(query, "-- name: ListInstanceSnapshotPacks ") {
					dbQueries++
					return &snapshotPackSliceRows{items: []sqlc.SnapshotPack{{
						ID:         "snp_del-00001",
						TenantID:   tenantID,
						InstanceID: "ins_1",
						ObjectKey:  packsDir + "/snp_del-00001",
						SizeBytes:  100,
					}}}, nil
				}
				t.Fatalf("unexpected Query: %s", query)
				return emptyRows{}, nil
			},
		})
		svc := NewSnapshotService(bothScopeMockStore{q: q}, nil, objs)
		snap := sqlc.Snapshot{ID: "snp_del", TenantID: tenantID, InstanceID: "ins_1"}
		if err := svc.deleteUnregisteredPacks(context.Background(), sc, store.Scope{TenantID: tenantID}, snap); err != nil {
			t.Fatalf("deleteUnregisteredPacks: %v", err)
		}
		if dbQueries != 1 {
			t.Fatalf("dbQueries = %d, want 1", dbQueries)
		}
		if len(objs.deleted) != 1 || objs.deleted[0] != packsDir+"/snp_del-00002" {
			t.Fatalf("deleted = %v, want [%s/snp_del-00002]", objs.deleted, packsDir)
		}
	})

	t.Run("snapshot_storage_adapter_forwards_ListKeyPrefix", func(t *testing.T) {
		objs := &prefixListerSnapshotObjects{
			objects: []objectstore.ObjectInfo{
				{Key: packsDir + "/snp_a-00001.pack"},
				{Key: packsDir + "/snp_b-00001.pack"},
			},
		}
		st := NewSnapshotStorage(objs, nil)
		got, err := st.ListKeyPrefix(context.Background(), tenantID, packsDir+"/snp_a-")
		if err != nil {
			t.Fatalf("SnapshotStorage.ListKeyPrefix: %v", err)
		}
		if objs.listCalls != 0 || objs.listPrefixCalls != 1 {
			t.Fatalf("listCalls=%d listPrefixCalls=%d, want 0/1", objs.listCalls, objs.listPrefixCalls)
		}
		if len(got) != 1 || got[0] != packsDir+"/snp_a-00001.pack" {
			t.Fatalf("got = %v, want [%s/snp_a-00001.pack]", got, packsDir)
		}
	})
}
