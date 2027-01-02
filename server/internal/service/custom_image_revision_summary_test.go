package service

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

type customImageSummaryKey struct {
	tenantID string
	imageID  string
}

type customImageSummaryFakeDB struct {
	mu sync.Mutex

	images         map[string]sqlc.CustomImage
	imageOrder     []string
	revisionsByKey map[customImageSummaryKey][]sqlc.CustomImageRevision
	revisionsAll   []sqlc.CustomImageRevision
	builds         map[string]sqlc.CustomImageBuild
	roles          map[createInstanceRoleKey]string

	getSummaryErr error
	skipRecording bool

	ops                 []string
	summaryArgs         []sqlc.GetCustomImageRevisionSummaryParams
	tenantSummaryArgs   []string
	revsScanned         atomic.Int64
	summaryRowsReturned atomic.Int64
}

func newCustomImageSummaryFakeDB() *customImageSummaryFakeDB {
	return &customImageSummaryFakeDB{
		images:         make(map[string]sqlc.CustomImage),
		revisionsByKey: make(map[customImageSummaryKey][]sqlc.CustomImageRevision),
		builds:         make(map[string]sqlc.CustomImageBuild),
		roles:          make(map[createInstanceRoleKey]string),
	}
}

func (d *customImageSummaryFakeDB) addImage(img sqlc.CustomImage) {
	d.images[img.ID] = img
	d.imageOrder = append(d.imageOrder, img.ID)
}

func (d *customImageSummaryFakeDB) addRevision(rev sqlc.CustomImageRevision) {
	k := customImageSummaryKey{tenantID: rev.TenantID, imageID: rev.CustomImageID}
	d.revisionsByKey[k] = append(d.revisionsByKey[k], rev)
	d.revisionsAll = append(d.revisionsAll, rev)
}

func (d *customImageSummaryFakeDB) resetCounters() {
	d.mu.Lock()
	d.ops = nil
	d.summaryArgs = nil
	d.tenantSummaryArgs = nil
	d.mu.Unlock()
	d.revsScanned.Store(0)
	d.summaryRowsReturned.Store(0)
}

func (d *customImageSummaryFakeDB) recordOp(name string) {
	if d.skipRecording {
		return
	}
	d.mu.Lock()
	d.ops = append(d.ops, name)
	d.mu.Unlock()
}

func (d *customImageSummaryFakeDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(sql, "-- name: LockCustomImageForPublish :exec"):
		d.recordOp("LockCustomImageForPublish")
		return pgconn.NewCommandTag("SELECT 1"), nil
	case strings.Contains(sql, "-- name: LockImagePublishInstances :exec"):
		d.recordOp("LockImagePublishInstances")
		return pgconn.NewCommandTag("SELECT 1"), nil
	case strings.Contains(sql, "-- name: MarkImageInstancesForRevision :execrows"):
		d.recordOp("MarkImageInstancesForRevision")
		return pgconn.NewCommandTag("UPDATE 0"), nil
	case strings.Contains(sql, "-- name: LockImageRevisionRuntimes :exec"):
		d.recordOp("LockImageRevisionRuntimes")
		return pgconn.NewCommandTag("SELECT 1"), nil
	case strings.Contains(sql, "-- name: LockImageRevisionBuilds :exec"):
		d.recordOp("LockImageRevisionBuilds")
		return pgconn.NewCommandTag("SELECT 1"), nil
	case strings.Contains(sql, "-- name: InsertAuditLog :exec"):
		d.recordOp("InsertAuditLog")
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
	}
}

func (d *customImageSummaryFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "-- name: ListProjectRolesOfUser :many"):
		d.recordOp("ListProjectRolesOfUser")
		d.mu.Lock()
		tenantID, userID := args[0].(string), args[1].(string)
		var out []sqlc.ListProjectRolesOfUserRow
		for k, role := range d.roles {
			if k.tenantID == tenantID && k.userID == userID {
				out = append(out, sqlc.ListProjectRolesOfUserRow{ProjectID: k.projectID, Role: role})
			}
		}
		d.mu.Unlock()
		return &structRows[sqlc.ListProjectRolesOfUserRow]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListCustomImages :many"):
		d.recordOp("ListCustomImages")
		d.mu.Lock()
		tenantID := args[0].(string)
		var out []sqlc.CustomImage
		for _, id := range d.imageOrder {
			img := d.images[id]
			if img.TenantID == tenantID {
				out = append(out, img)
			}
		}
		d.mu.Unlock()
		return &structRows[sqlc.CustomImage]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "-- name: CustomImageRevisionSummaries :many"):
		d.recordOp("CustomImageRevisionSummaries")
		tenantID := args[0].(string)
		d.mu.Lock()
		if !d.skipRecording {
			d.tenantSummaryArgs = append(d.tenantSummaryArgs, tenantID)
		}
		grouped := make(map[string]sqlc.CustomImageRevisionSummariesRow)
		var order []string
		var scanned int64
		for _, rev := range d.revisionsAll {
			if rev.TenantID != tenantID {
				continue
			}
			scanned++
			row, exists := grouped[rev.CustomImageID]
			if !exists {
				row.CustomImageID = rev.CustomImageID
				order = append(order, rev.CustomImageID)
			}
			if rev.Revision > row.LatestRevision {
				row.LatestRevision = rev.Revision
			}
			if rev.ApprovalStatus == domain.ApprovalPending {
				row.PendingRevisions++
			}
			grouped[rev.CustomImageID] = row
		}
		out := make([]sqlc.CustomImageRevisionSummariesRow, 0, len(order))
		for _, id := range order {
			out = append(out, grouped[id])
		}
		d.mu.Unlock()
		d.revsScanned.Add(scanned)
		d.summaryRowsReturned.Add(int64(len(out)))
		return &structRows[sqlc.CustomImageRevisionSummariesRow]{rows: out, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (d *customImageSummaryFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "-- name: GetCustomImage :one"):
		d.recordOp("GetCustomImage")
		d.mu.Lock()
		tenantID, imageID := args[0].(string), args[1].(string)
		img, ok := d.images[imageID]
		d.mu.Unlock()
		if !ok || img.TenantID != tenantID {
			return createInstanceErrorRow{err: pgx.ErrNoRows}
		}
		return createInstanceStructRow[sqlc.CustomImage]{val: img}

	case strings.Contains(sql, "-- name: GetCustomImageForUpdate :one"):
		d.recordOp("GetCustomImageForUpdate")
		d.mu.Lock()
		tenantID, imageID := args[0].(string), args[1].(string)
		img, ok := d.images[imageID]
		d.mu.Unlock()
		if !ok || img.TenantID != tenantID {
			return createInstanceErrorRow{err: pgx.ErrNoRows}
		}
		return createInstanceStructRow[sqlc.CustomImage]{val: img}

	case strings.Contains(sql, "-- name: GetCustomImageRevisionSummary :one"):
		d.recordOp("GetCustomImageRevisionSummary")
		tenantID, imageID := args[0].(string), args[1].(string)
		d.mu.Lock()
		err := d.getSummaryErr
		if !d.skipRecording {
			d.summaryArgs = append(d.summaryArgs, sqlc.GetCustomImageRevisionSummaryParams{
				TenantID:      tenantID,
				CustomImageID: imageID,
			})
		}
		revs := d.revisionsByKey[customImageSummaryKey{tenantID: tenantID, imageID: imageID}]
		var row sqlc.GetCustomImageRevisionSummaryRow
		var scanned int64
		for _, rev := range revs {
			scanned++
			if rev.Revision > row.LatestRevision {
				row.LatestRevision = rev.Revision
			}
			if rev.ApprovalStatus == domain.ApprovalPending {
				row.PendingRevisions++
			}
		}
		d.mu.Unlock()
		d.revsScanned.Add(scanned)
		d.summaryRowsReturned.Add(1)
		if err != nil {
			return createInstanceErrorRow{err: err}
		}
		return createInstanceStructRow[sqlc.GetCustomImageRevisionSummaryRow]{val: row}

	case strings.Contains(sql, "-- name: UpdateCustomImage :one"):
		d.recordOp("UpdateCustomImage")
		d.mu.Lock()
		name := args[0].(pgtype.Text)
		tenantID, imageID := args[5].(string), args[6].(string)
		img, ok := d.images[imageID]
		if ok && img.TenantID == tenantID {
			if name.Valid {
				img.Name = name.String
			}
			d.images[imageID] = img
		}
		d.mu.Unlock()
		if !ok || img.TenantID != tenantID {
			return createInstanceErrorRow{err: pgx.ErrNoRows}
		}
		return createInstanceStructRow[sqlc.CustomImage]{val: img}

	case strings.Contains(sql, "-- name: DeprecateCustomImage :one"):
		d.recordOp("DeprecateCustomImage")
		d.mu.Lock()
		tenantID, imageID := args[0].(string), args[1].(string)
		img, ok := d.images[imageID]
		if ok && img.TenantID == tenantID && img.Status == domain.CustomImageActive {
			img.Status = "deprecated"
			d.images[imageID] = img
		} else {
			ok = false
		}
		d.mu.Unlock()
		if !ok {
			return createInstanceErrorRow{err: pgx.ErrNoRows}
		}
		return createInstanceStructRow[sqlc.CustomImage]{val: img}

	case strings.Contains(sql, "-- name: PublishCustomImage :one"):
		d.recordOp("PublishCustomImage")
		d.mu.Lock()
		rev := args[0].(pgtype.Int4)
		tenantID, imageID := args[1].(string), args[2].(string)
		img, ok := d.images[imageID]
		if ok && img.TenantID == tenantID {
			img.PublishedRevision = rev
			img.Status = domain.CustomImageActive
			d.images[imageID] = img
		}
		d.mu.Unlock()
		if !ok || img.TenantID != tenantID {
			return createInstanceErrorRow{err: pgx.ErrNoRows}
		}
		return createInstanceStructRow[sqlc.CustomImage]{val: img}

	case strings.Contains(sql, "-- name: GetCustomImageRevision :one"):
		d.recordOp("GetCustomImageRevision")
		d.mu.Lock()
		tenantID, imageID, revNum := args[0].(string), args[1].(string), args[2].(int32)
		var found *sqlc.CustomImageRevision
		for _, r := range d.revisionsByKey[customImageSummaryKey{tenantID: tenantID, imageID: imageID}] {
			if r.Revision == revNum {
				cp := r
				found = &cp
				break
			}
		}
		d.mu.Unlock()
		if found == nil {
			return createInstanceErrorRow{err: pgx.ErrNoRows}
		}
		return createInstanceStructRow[sqlc.CustomImageRevision]{val: *found}

	case strings.Contains(sql, "-- name: GetPublishableBuild :one"):
		d.recordOp("GetPublishableBuild")
		d.mu.Lock()
		tenantID, imageID, revNum := args[0].(string), args[1].(string), args[2].(int32)
		var found *sqlc.CustomImageBuild
		for _, b := range d.builds {
			if b.TenantID == tenantID && b.CustomImageID == imageID && b.Revision == revNum {
				cp := b
				found = &cp
				break
			}
		}
		d.mu.Unlock()
		if found == nil {
			return createInstanceErrorRow{err: pgx.ErrNoRows}
		}
		return createInstanceStructRow[sqlc.CustomImageBuild]{val: *found}

	default:
		return createInstanceErrorRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

type customImageSummaryStore struct {
	db *customImageSummaryFakeDB
}

func (s *customImageSummaryStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *customImageSummaryStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *customImageSummaryStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *customImageSummaryStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

type customImageSummaryBatchStore struct {
	customImageSummaryStore
}

func (s *customImageSummaryBatchStore) WithScopeReadBatch(_ context.Context, _ store.Scope, steps ...func(q *sqlc.Queries) error) error {
	return storetest.RunReadBatch(s.db, nil, steps...)
}

func seedCustomImageSummaryFixture(now time.Time) *customImageSummaryFakeDB {
	ts := pgtype.Timestamptz{Time: now, Valid: true}
	db := newCustomImageSummaryFakeDB()

	db.addImage(sqlc.CustomImage{
		ID: "img_zero", TenantID: "tnt_1", Key: "zero-revs", Name: "Zero Revs",
		Status: domain.CustomImageActive, Verification: []byte(`{"project_id":"prj_1","owner_id":"usr_1"}`),
		CreatedAt: ts, UpdatedAt: ts,
	})
	db.addImage(sqlc.CustomImage{
		ID: "img_pending_only", TenantID: "tnt_1", Key: "pending-only", Name: "Pending Only",
		Status: domain.CustomImageActive, CreatedAt: ts, UpdatedAt: ts,
	})
	db.addImage(sqlc.CustomImage{
		ID: "img_multi", TenantID: "tnt_1", Key: "multi-revs", Name: "Multi Revs",
		Status: domain.CustomImageActive, PublishedRevision: pgtype.Int4{Int32: 1, Valid: true},
		Verification: []byte(`{"project_id":"prj_1","owner_id":"usr_1","instance_class":"standard"}`),
		CreatedAt:    ts, UpdatedAt: ts,
	})
	db.addImage(sqlc.CustomImage{
		ID: "img_no_pending", TenantID: "tnt_1", Key: "no-pending", Name: "No Pending",
		Status: domain.CustomImageActive, PublishedRevision: pgtype.Int4{Int32: 1, Valid: true},
		CreatedAt: ts, UpdatedAt: ts,
	})
	db.addImage(sqlc.CustomImage{
		ID: "img_bad_verify", TenantID: "tnt_1", Key: "bad-verify", Name: "Bad Verify",
		Status: domain.CustomImageActive, Verification: []byte(`{invalid-json`),
		CreatedAt: ts, UpdatedAt: ts,
	})

	db.addRevision(sqlc.CustomImageRevision{
		TenantID: "tnt_1", CustomImageID: "img_pending_only", Revision: 1, ApprovalStatus: domain.ApprovalPending,
	})
	for _, r := range []struct {
		num    int32
		status string
	}{
		{1, domain.ApprovalApproved},
		{2, domain.ApprovalRejected},
		{3, domain.ApprovalPending},
		{4, domain.ApprovalNotRequired},
		{5, domain.ApprovalPending},
	} {
		db.addRevision(sqlc.CustomImageRevision{
			TenantID: "tnt_1", CustomImageID: "img_multi", Revision: r.num, ApprovalStatus: r.status,
		})
	}
	db.addRevision(sqlc.CustomImageRevision{
		TenantID: "tnt_1", CustomImageID: "img_no_pending", Revision: 1, ApprovalStatus: domain.ApprovalApproved,
	})
	db.addRevision(sqlc.CustomImageRevision{
		TenantID: "tnt_1", CustomImageID: "img_no_pending", Revision: 2, ApprovalStatus: domain.ApprovalRejected,
	})
	db.addRevision(sqlc.CustomImageRevision{
		TenantID: "tnt_1", CustomImageID: "img_bad_verify", Revision: 1, ApprovalStatus: domain.ApprovalApproved,
	})

	db.addRevision(sqlc.CustomImageRevision{
		TenantID: "tnt_2", CustomImageID: "img_zero", Revision: 9, ApprovalStatus: domain.ApprovalPending,
	})
	db.addRevision(sqlc.CustomImageRevision{
		TenantID: "tnt_2", CustomImageID: "img_multi", Revision: 99, ApprovalStatus: domain.ApprovalPending,
	})

	db.builds["bld_multi_1"] = sqlc.CustomImageBuild{
		ID: "bld_multi_1", TenantID: "tnt_1", CustomImageID: "img_multi", Revision: 1,
		ImageRef: "r.test/custom@sha256:" + strings.Repeat("a", 64),
	}

	return db
}

func TestCustomImageSingleRevisionSummary_GetImageViewMutationsAndList(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

	wantCounts := map[string][2]int32{
		"img_zero":         {0, 0},
		"img_pending_only": {1, 1},
		"img_multi":        {5, 2},
		"img_no_pending":   {2, 0},
	}

	for _, mode := range []struct {
		name string
		make func(db *customImageSummaryFakeDB) Store
	}{
		{name: "WithScopeReadBatch", make: func(db *customImageSummaryFakeDB) Store {
			return &customImageSummaryBatchStore{customImageSummaryStore{db: db}}
		}},
		{name: "FallbackWithScope", make: func(db *customImageSummaryFakeDB) Store { return &customImageSummaryStore{db: db} }},
	} {
		t.Run(mode.name+"/Get_MatchesListAndNeverScansTenantWide", func(t *testing.T) {
			db := seedCustomImageSummaryFixture(now)
			delete(db.images, "img_bad_verify")
			db.imageOrder = slices.DeleteFunc(db.imageOrder, func(id string) bool { return id == "img_bad_verify" })
			st := mode.make(db)
			svc := NewCustomImageService(st, audit.NewRecorder(clocktest.New(now)), true)
			ctx := createInstanceCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

			listed, err := svc.List(ctx, "")
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			if !slices.Contains(db.ops, "CustomImageRevisionSummaries") {
				t.Fatalf("List ops = %v, want CustomImageRevisionSummaries", db.ops)
			}
			if slices.Contains(db.ops, "GetCustomImageRevisionSummary") {
				t.Fatalf("List ops = %v, must not call GetCustomImageRevisionSummary", db.ops)
			}

			listByID := make(map[string]CustomImageView, len(listed))
			for _, v := range listed {
				listByID[v.ID] = v
			}

			for _, id := range []string{"img_zero", "img_pending_only", "img_multi", "img_no_pending"} {
				db.resetCounters()
				got, err := svc.Get(ctx, id)
				if err != nil {
					t.Fatalf("Get(%s): %v", id, err)
				}
				want := wantCounts[id]
				if got.LatestRevision != want[0] || got.PendingRevisions != want[1] {
					t.Fatalf("Get(%s) summary = (%d, %d), want (%d, %d)", id, got.LatestRevision, got.PendingRevisions, want[0], want[1])
				}
				if !reflect.DeepEqual(got, listByID[id]) {
					t.Fatalf("Get(%s) diverged from List:\nget =%+v\nlist=%+v", id, got, listByID[id])
				}
				if slices.Contains(db.ops, "CustomImageRevisionSummaries") {
					t.Fatalf("Get(%s) ops = %v, must not call tenant-wide CustomImageRevisionSummaries", id, db.ops)
				}
				if !slices.Contains(db.ops, "GetCustomImageRevisionSummary") {
					t.Fatalf("Get(%s) ops = %v, want GetCustomImageRevisionSummary", id, db.ops)
				}
				wantArgs := []sqlc.GetCustomImageRevisionSummaryParams{{TenantID: "tnt_1", CustomImageID: id}}
				if !reflect.DeepEqual(db.summaryArgs, wantArgs) {
					t.Fatalf("Get(%s) summaryArgs = %+v, want %+v", id, db.summaryArgs, wantArgs)
				}
			}
		})

		t.Run(mode.name+"/Get_InvalidVerificationAndSummaryErrorPropagation", func(t *testing.T) {
			db := seedCustomImageSummaryFixture(now)
			st := mode.make(db)
			svc := NewCustomImageService(st, audit.NewRecorder(clocktest.New(now)), true)
			ctx := createInstanceCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

			if _, err := svc.Get(ctx, "img_bad_verify"); err == nil || !strings.Contains(err.Error(), "decode verification of img_bad_verify") {
				t.Fatalf("Get(img_bad_verify) err = %v, want verification decode error", err)
			}

			dbErr := errors.New("single summary boom")
			db.getSummaryErr = dbErr
			if _, err := svc.Get(ctx, "img_multi"); !errors.Is(err, dbErr) {
				t.Fatalf("Get(img_multi) err = %v, want %v", err, dbErr)
			}
		})
	}

	t.Run("ImageView_Direct_ZeroMultiErrorAndInvalidVerification", func(t *testing.T) {
		db := seedCustomImageSummaryFixture(now)
		q := sqlc.New(db)
		ctx := context.Background()

		for _, id := range []string{"img_zero", "img_pending_only", "img_multi", "img_no_pending"} {
			db.resetCounters()
			got, err := imageView(ctx, q, db.images[id])
			if err != nil {
				t.Fatalf("imageView(%s): %v", id, err)
			}
			want := wantCounts[id]
			if got.LatestRevision != want[0] || got.PendingRevisions != want[1] {
				t.Fatalf("imageView(%s) summary = (%d, %d), want (%d, %d)", id, got.LatestRevision, got.PendingRevisions, want[0], want[1])
			}
			wantOps := []string{"GetCustomImageRevisionSummary"}
			if !reflect.DeepEqual(db.ops, wantOps) {
				t.Fatalf("imageView(%s) ops = %v, want %v", id, db.ops, wantOps)
			}
			wantArgs := []sqlc.GetCustomImageRevisionSummaryParams{{TenantID: "tnt_1", CustomImageID: id}}
			if !reflect.DeepEqual(db.summaryArgs, wantArgs) {
				t.Fatalf("imageView(%s) summaryArgs = %+v, want %+v", id, db.summaryArgs, wantArgs)
			}
		}
		if got, err := imageView(ctx, q, db.images["img_zero"]); err != nil || got.Verify.ProjectID != "prj_1" || got.Verify.OwnerID != "usr_1" {
			t.Fatalf("imageView(img_zero) verify = %+v, err = %v", got.Verify, err)
		}
		if _, err := imageView(ctx, q, db.images["img_bad_verify"]); err == nil || !strings.Contains(err.Error(), "decode verification of img_bad_verify") {
			t.Fatalf("imageView(img_bad_verify) err = %v, want decode verification error", err)
		}
		summaryBoom := errors.New("summary db error")
		db.getSummaryErr = summaryBoom
		if _, err := imageView(ctx, q, db.images["img_multi"]); !errors.Is(err, summaryBoom) {
			t.Fatalf("imageView error = %v, want %v", err, summaryBoom)
		}
	})

	t.Run("Mutations_UpdatePublishDeprecate_UseScopedSummary", func(t *testing.T) {
		db := seedCustomImageSummaryFixture(now)
		st := &customImageSummaryStore{db: db}
		svc := NewCustomImageService(st, audit.NewRecorder(clocktest.New(now)), true)
		ctx := createInstanceCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

		newName := "Multi Revs Renamed"
		db.resetCounters()
		updated, err := svc.Update(ctx, "img_multi", UpdateCustomImageInput{Name: &newName})
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
		if updated.Name != newName || updated.LatestRevision != 5 || updated.PendingRevisions != 2 {
			t.Fatalf("Update result = %+v", updated)
		}
		if slices.Contains(db.ops, "CustomImageRevisionSummaries") || !slices.Contains(db.ops, "GetCustomImageRevisionSummary") {
			t.Fatalf("Update ops = %v, want GetCustomImageRevisionSummary only", db.ops)
		}
		if !reflect.DeepEqual(db.summaryArgs, []sqlc.GetCustomImageRevisionSummaryParams{{TenantID: "tnt_1", CustomImageID: "img_multi"}}) {
			t.Fatalf("Update summaryArgs = %+v", db.summaryArgs)
		}

		db.resetCounters()
		published, err := svc.Publish(ctx, "img_multi", 1, domain.RevisionRolloutOnNextStart)
		if err != nil {
			t.Fatalf("Publish: %v", err)
		}
		if published.PublishedRevision == nil || *published.PublishedRevision != 1 || published.LatestRevision != 5 || published.PendingRevisions != 2 {
			t.Fatalf("Publish result = %+v", published)
		}
		if slices.Contains(db.ops, "CustomImageRevisionSummaries") || !slices.Contains(db.ops, "GetCustomImageRevisionSummary") {
			t.Fatalf("Publish ops = %v, want GetCustomImageRevisionSummary only", db.ops)
		}
		if !reflect.DeepEqual(db.summaryArgs, []sqlc.GetCustomImageRevisionSummaryParams{{TenantID: "tnt_1", CustomImageID: "img_multi"}}) {
			t.Fatalf("Publish summaryArgs = %+v", db.summaryArgs)
		}

		db.resetCounters()
		deprecated, err := svc.Deprecate(ctx, "img_multi")
		if err != nil {
			t.Fatalf("Deprecate: %v", err)
		}
		if deprecated.Status != "deprecated" || deprecated.LatestRevision != 5 || deprecated.PendingRevisions != 2 {
			t.Fatalf("Deprecate result = %+v", deprecated)
		}
		if slices.Contains(db.ops, "CustomImageRevisionSummaries") || !slices.Contains(db.ops, "GetCustomImageRevisionSummary") {
			t.Fatalf("Deprecate ops = %v, want GetCustomImageRevisionSummary only", db.ops)
		}
		if !reflect.DeepEqual(db.summaryArgs, []sqlc.GetCustomImageRevisionSummaryParams{{TenantID: "tnt_1", CustomImageID: "img_multi"}}) {
			t.Fatalf("Deprecate summaryArgs = %+v", db.summaryArgs)
		}
	})
}

func seedLargeCustomImageTenant(now time.Time, imageCount int, revsPerImage int32) (*customImageSummaryFakeDB, sqlc.CustomImage) {
	ts := pgtype.Timestamptz{Time: now, Valid: true}
	db := newCustomImageSummaryFakeDB()
	statuses := []string{
		domain.ApprovalApproved,
		domain.ApprovalRejected,
		domain.ApprovalPending,
		domain.ApprovalNotRequired,
		domain.ApprovalPending,
	}
	var target sqlc.CustomImage
	for i := range imageCount {
		id := fmt.Sprintf("img_%03d", i)
		img := sqlc.CustomImage{
			ID: id, TenantID: "tnt_1", Key: fmt.Sprintf("img-%03d", i), Name: fmt.Sprintf("Image %03d", i),
			Status: domain.CustomImageActive, PublishedRevision: pgtype.Int4{Int32: 1, Valid: true},
			CreatedAt: ts, UpdatedAt: ts,
		}
		db.addImage(img)
		if i == imageCount/2 {
			target = img
		}
		for revNum := int32(1); revNum <= revsPerImage; revNum++ {
			db.addRevision(sqlc.CustomImageRevision{
				TenantID:       "tnt_1",
				CustomImageID:  id,
				Revision:       revNum,
				ApprovalStatus: statuses[int(revNum-1)%len(statuses)],
			})
		}
	}
	return db, target
}

func TestCustomImageSingleRevisionSummary_WorkBound200x5(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	db, target := seedLargeCustomImageTenant(now, 200, 5)
	q := sqlc.New(db)
	ctx := createInstanceCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	db.resetCounters()
	sums, err := q.CustomImageRevisionSummaries(ctx, target.TenantID)
	if err != nil {
		t.Fatalf("CustomImageRevisionSummaries: %v", err)
	}
	beforeViews, err := buildImageViews([]sqlc.CustomImage{target}, sums)
	if err != nil {
		t.Fatalf("buildImageViews: %v", err)
	}
	beforeRevs := db.revsScanned.Load()
	beforeRows := db.summaryRowsReturned.Load()
	if beforeRevs != 1000 || beforeRows != 200 {
		t.Fatalf("before tenant-wide scan = (%d revs, %d rows), want (1000, 200)", beforeRevs, beforeRows)
	}

	db.resetCounters()
	afterImageView, err := imageView(ctx, q, target)
	if err != nil {
		t.Fatalf("imageView: %v", err)
	}
	if db.revsScanned.Load() != 5 || db.summaryRowsReturned.Load() != 1 {
		t.Fatalf("after imageView scan = (%d revs, %d rows), want (5, 1)", db.revsScanned.Load(), db.summaryRowsReturned.Load())
	}
	if !reflect.DeepEqual(afterImageView, beforeViews[0]) {
		t.Fatalf("imageView parity mismatch:\nafter =%+v\nbefore=%+v", afterImageView, beforeViews[0])
	}

	db.resetCounters()
	svc := NewCustomImageService(&customImageSummaryBatchStore{customImageSummaryStore{db: db}}, nil, true)
	afterGet, err := svc.Get(ctx, target.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if db.revsScanned.Load() != 5 || db.summaryRowsReturned.Load() != 1 {
		t.Fatalf("after Get scan = (%d revs, %d rows), want (5, 1)", db.revsScanned.Load(), db.summaryRowsReturned.Load())
	}
	if !reflect.DeepEqual(afterGet, beforeViews[0]) {
		t.Fatalf("Get parity mismatch:\nafter =%+v\nbefore=%+v", afterGet, beforeViews[0])
	}
}

func BenchmarkCustomImageSingleRevisionSummary(b *testing.B) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	db, target := seedLargeCustomImageTenant(now, 200, 5)
	db.skipRecording = true
	q := sqlc.New(db)
	ctx := createInstanceCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	precomputedSums, err := q.CustomImageRevisionSummaries(ctx, target.TenantID)
	if err != nil {
		b.Fatal(err)
	}
	precomputedSum, err := q.GetCustomImageRevisionSummary(ctx, sqlc.GetCustomImageRevisionSummaryParams{
		TenantID:      target.TenantID,
		CustomImageID: target.ID,
	})
	if err != nil {
		b.Fatal(err)
	}

	b.Run("Before_ViewBuild_200SummaryMap", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			views, err := buildImageViews([]sqlc.CustomImage{target}, precomputedSums)
			if err != nil || views[0].LatestRevision != 5 || views[0].PendingRevisions != 2 {
				b.Fatalf("unexpected view: %+v, err=%v", views, err)
			}
		}
	})

	b.Run("After_ViewBuild_SingleSummary", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			v, err := buildImageView(target, precomputedSum.LatestRevision, precomputedSum.PendingRevisions)
			if err != nil || v.LatestRevision != 5 || v.PendingRevisions != 2 {
				b.Fatalf("unexpected view: %+v, err=%v", v, err)
			}
		}
	})

	b.Run("Before_ImageView_TenantWideMap_200x5", func(b *testing.B) {
		db.resetCounters()
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sums, err := q.CustomImageRevisionSummaries(ctx, target.TenantID)
			if err != nil {
				b.Fatal(err)
			}
			views, err := buildImageViews([]sqlc.CustomImage{target}, sums)
			if err != nil || views[0].LatestRevision != 5 || views[0].PendingRevisions != 2 {
				b.Fatalf("unexpected view: %+v, err=%v", views, err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(db.revsScanned.Load())/float64(b.N), "revs_scanned/op")
		b.ReportMetric(float64(db.summaryRowsReturned.Load())/float64(b.N), "summary_rows/op")
	})

	b.Run("After_ImageView_SingleSummary_200x5", func(b *testing.B) {
		db.resetCounters()
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			v, err := imageView(ctx, q, target)
			if err != nil || v.LatestRevision != 5 || v.PendingRevisions != 2 {
				b.Fatalf("unexpected view: %+v, err=%v", v, err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(db.revsScanned.Load())/float64(b.N), "revs_scanned/op")
		b.ReportMetric(float64(db.summaryRowsReturned.Load())/float64(b.N), "summary_rows/op")
	})

	b.Run("Before_Get_TenantWideMap_200x5", func(b *testing.B) {
		st := &customImageSummaryBatchStore{customImageSummaryStore{db: db}}
		db.resetCounters()
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			var (
				img  sqlc.CustomImage
				sums []sqlc.CustomImageRevisionSummariesRow
			)
			err := withScopeReadBatch(ctx, st, store.Scope{TenantID: target.TenantID, UserID: "usr_admin", ReadOnly: true, RepeatableRead: true},
				func(q *sqlc.Queries) error {
					r, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: target.TenantID, ID: target.ID})
					if err != nil {
						return err
					}
					img = r
					return nil
				},
				func(q *sqlc.Queries) error {
					r, err := q.CustomImageRevisionSummaries(ctx, target.TenantID)
					if err != nil {
						return err
					}
					sums = r
					return nil
				},
			)
			if err != nil {
				b.Fatal(err)
			}
			views, err := buildImageViews([]sqlc.CustomImage{img}, sums)
			if err != nil || views[0].LatestRevision != 5 || views[0].PendingRevisions != 2 {
				b.Fatalf("unexpected view: %+v, err=%v", views, err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(db.revsScanned.Load())/float64(b.N), "revs_scanned/op")
		b.ReportMetric(float64(db.summaryRowsReturned.Load())/float64(b.N), "summary_rows/op")
	})

	b.Run("After_Get_SingleSummary_200x5", func(b *testing.B) {
		svc := NewCustomImageService(&customImageSummaryBatchStore{customImageSummaryStore{db: db}}, nil, true)
		db.resetCounters()
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			v, err := svc.Get(ctx, target.ID)
			if err != nil || v.LatestRevision != 5 || v.PendingRevisions != 2 {
				b.Fatalf("unexpected view: %+v, err=%v", v, err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(db.revsScanned.Load())/float64(b.N), "revs_scanned/op")
		b.ReportMetric(float64(db.summaryRowsReturned.Load())/float64(b.N), "summary_rows/op")
	})
}
