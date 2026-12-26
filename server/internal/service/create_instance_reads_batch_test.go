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

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errCreateInstanceBatchQueued = errors.New("test: sqlc query queued into create-instance read batch")

type createInstanceCapturedQuery struct {
	sql  string
	args []any
}

type createInstanceCaptureDBTX struct {
	queries []createInstanceCapturedQuery
}

func (c *createInstanceCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, createInstanceCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errCreateInstanceBatchQueued
}

func (c *createInstanceCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, createInstanceCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errCreateInstanceBatchQueued
}

func (c *createInstanceCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, createInstanceCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return createInstanceCaptureRow{}
}

type createInstanceCaptureRow struct{}

func (createInstanceCaptureRow) Scan(_ ...any) error { return errCreateInstanceBatchQueued }

type createInstanceReplayDBTX struct {
	db       *createInstanceBatchFakeDB
	captured []createInstanceCapturedQuery
	used     int
}

func (r *createInstanceReplayDBTX) nextCaptured() (createInstanceCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return createInstanceCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *createInstanceReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *createInstanceReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *createInstanceReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return createInstanceErrorRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type createInstanceCountingDBTX struct {
	db     *createInstanceBatchFakeDB
	onCall func()
}

func (c *createInstanceCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *createInstanceCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *createInstanceCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type createInstanceErrorRow struct{ err error }

func (r createInstanceErrorRow) Scan(_ ...any) error { return r.err }

type createInstanceStructRow[T any] struct{ val T }

func (r createInstanceStructRow[T]) Scan(dest ...any) error {
	return scanStructFields(r.val, dest...)
}

type createInstanceScalarRow[T any] struct{ val T }

func (r createInstanceScalarRow[T]) Scan(dest ...any) error {
	if len(dest) != 1 {
		return fmt.Errorf("scalar row: got %d dests, want 1", len(dest))
	}
	*dest[0].(*T) = r.val
	return nil
}

type createInstanceRoleKey struct {
	tenantID  string
	projectID string
	userID    string
}

type createInstanceBatchFakeDB struct {
	mu sync.Mutex

	projects  map[string]sqlc.Project
	roles     map[createInstanceRoleKey]string
	images    []sqlc.CustomImage
	summaries []sqlc.CustomImageRevisionSummariesRow
	defaults  map[string]sqlc.ListTenantImageDefaultsRow
	classes   []sqlc.InstanceClass

	getProjectErr        error
	getMemberRoleErr     error
	listRolesErr         error
	listImagesErr        error
	getImageErr          error
	listDefaultsErr      error
	revisionSummariesErr error
	countClassesErr      error
	listClassesErr       error
	listProjClassesErr   error
	seedClassErr         error

	readOnlyListProjClassesErr error

	skipHistory bool
	inReadOnly  bool
	queries     atomic.Int64
	ops         []string
	seedCalls   atomic.Int64
}

func (d *createInstanceBatchFakeDB) recordOp(name string) {
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	d.ops = append(d.ops, name)
	d.mu.Unlock()
}

func (d *createInstanceBatchFakeDB) snapshotClasses() []sqlc.InstanceClass {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]sqlc.InstanceClass(nil), d.classes...)
}

func (d *createInstanceBatchFakeDB) restoreClasses(snap []sqlc.InstanceClass) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.classes = append([]sqlc.InstanceClass(nil), snap...)
}

func (d *createInstanceBatchFakeDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "-- name: SeedInstanceClass :exec"):
		d.recordOp("SeedInstanceClass")
		d.seedCalls.Add(1)
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.seedClassErr != nil {
			return pgconn.CommandTag{}, d.seedClassErr
		}
		if len(args) != 9 {
			return pgconn.CommandTag{}, fmt.Errorf("SeedInstanceClass args=%d, want 9", len(args))
		}
		cls := sqlc.InstanceClass{
			ID:                 args[0].(string),
			TenantID:           args[1].(string),
			Key:                args[2].(string),
			Name:               args[3].(string),
			CpuMillis:          args[4].(int64),
			MemoryBytes:        args[5].(int64),
			DiskBytes:          args[6].(int64),
			SandboxLevel:       "standard",
			AllowedTargetTypes: append([]string(nil), args[7].([]string)...),
			IsDefault:          args[8].(bool),
		}
		for _, existing := range d.classes {
			if existing.TenantID == cls.TenantID && existing.Key == cls.Key {
				return pgconn.NewCommandTag("INSERT 0 0"), nil
			}
		}
		d.classes = append(d.classes, cls)
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
	}
}

func (d *createInstanceBatchFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "-- name: ListProjectRolesOfUser :many"):
		d.recordOp("ListProjectRolesOfUser")
		d.mu.Lock()
		err := d.listRolesErr
		tenantID, userID := args[0].(string), args[1].(string)
		var out []sqlc.ListProjectRolesOfUserRow
		for k, role := range d.roles {
			if k.tenantID == tenantID && k.userID == userID {
				out = append(out, sqlc.ListProjectRolesOfUserRow{ProjectID: k.projectID, Role: role})
			}
		}
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.ListProjectRolesOfUserRow]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListCustomImages :many"):
		d.recordOp("ListCustomImages")
		d.mu.Lock()
		err := d.listImagesErr
		tenantID := args[0].(string)
		var out []sqlc.CustomImage
		for _, img := range d.images {
			if img.TenantID == tenantID {
				out = append(out, img)
			}
		}
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.CustomImage]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "-- name: CustomImageRevisionSummaries :many"):
		d.recordOp("CustomImageRevisionSummaries")
		d.mu.Lock()
		err := d.revisionSummariesErr
		out := append([]sqlc.CustomImageRevisionSummariesRow(nil), d.summaries...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.CustomImageRevisionSummariesRow]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListInstanceClasses :many"):
		d.recordOp("ListInstanceClasses")
		d.mu.Lock()
		err := d.listClassesErr
		tenantID := args[0].(string)
		var out []sqlc.InstanceClass
		for _, cls := range d.classes {
			if cls.TenantID == tenantID {
				out = append(out, cls)
			}
		}
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.InstanceClass]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListInstanceClassesForProject :many"):
		d.recordOp("ListInstanceClassesForProject")
		d.mu.Lock()
		err := d.listProjClassesErr
		if err == nil && d.inReadOnly {
			err = d.readOnlyListProjClassesErr
		}
		tenantID, projectID := args[0].(string), args[1].(string)
		var out []sqlc.InstanceClass
		for _, cls := range d.classes {
			if cls.TenantID != tenantID {
				continue
			}
			if len(cls.AllowedProjectIds) == 0 || slices.Contains(cls.AllowedProjectIds, projectID) {
				out = append(out, cls)
			}
		}
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.InstanceClass]{rows: out, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (d *createInstanceBatchFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "-- name: GetProject :one"):
		d.recordOp("GetProject")
		d.mu.Lock()
		err := d.getProjectErr
		tenantID, projectID := args[0].(string), args[1].(string)
		proj, ok := d.projects[projectID]
		d.mu.Unlock()
		if err != nil {
			return createInstanceErrorRow{err: err}
		}
		if !ok || proj.TenantID != tenantID {
			return createInstanceErrorRow{err: pgx.ErrNoRows}
		}
		return createInstanceStructRow[sqlc.Project]{val: proj}

	case strings.Contains(sql, "-- name: GetProjectMemberRole :one"):
		d.recordOp("GetProjectMemberRole")
		d.mu.Lock()
		err := d.getMemberRoleErr
		key := createInstanceRoleKey{tenantID: args[0].(string), projectID: args[1].(string), userID: args[2].(string)}
		role, ok := d.roles[key]
		d.mu.Unlock()
		if err != nil {
			return createInstanceErrorRow{err: err}
		}
		if !ok {
			return createInstanceErrorRow{err: pgx.ErrNoRows}
		}
		return createInstanceScalarRow[string]{val: role}

	case strings.Contains(sql, "-- name: ListTenantImageDefaults :one"):
		d.recordOp("ListTenantImageDefaults")
		d.mu.Lock()
		err := d.listDefaultsErr
		projectID := args[1].(string)
		def, ok := d.defaults[projectID]
		d.mu.Unlock()
		if err != nil {
			return createInstanceErrorRow{err: err}
		}
		if !ok {
			return createInstanceErrorRow{err: pgx.ErrNoRows}
		}
		return createInstanceStructRow[sqlc.ListTenantImageDefaultsRow]{val: def}

	case strings.Contains(sql, "-- name: GetCustomImage :one"):
		d.recordOp("GetCustomImage")
		d.mu.Lock()
		err := d.getImageErr
		tenantID, imageID := args[0].(string), args[1].(string)
		var found *sqlc.CustomImage
		for i := range d.images {
			if d.images[i].TenantID == tenantID && d.images[i].ID == imageID {
				img := d.images[i]
				found = &img
				break
			}
		}
		d.mu.Unlock()
		if err != nil {
			return createInstanceErrorRow{err: err}
		}
		if found == nil {
			return createInstanceErrorRow{err: pgx.ErrNoRows}
		}
		return createInstanceStructRow[sqlc.CustomImage]{val: *found}

	case strings.Contains(sql, "-- name: CountInstanceClasses :one"):
		d.recordOp("CountInstanceClasses")
		d.mu.Lock()
		err := d.countClassesErr
		tenantID := args[0].(string)
		var count int64
		for _, cls := range d.classes {
			if cls.TenantID == tenantID {
				count++
			}
		}
		d.mu.Unlock()
		if err != nil {
			return createInstanceErrorRow{err: err}
		}
		return createInstanceScalarRow[int64]{val: count}

	default:
		return createInstanceErrorRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

type createInstanceBatchBaseStore struct {
	db          *createInstanceBatchFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int

	withScopeCalls     atomic.Int64
	writeTxCalls       atomic.Int64
	committedWriteTxs  atomic.Int64
	rolledBackWriteTxs atomic.Int64
	batchCalls         atomic.Int64
	rtts               atomic.Int64
}

func (s *createInstanceBatchBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *createInstanceBatchBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *createInstanceBatchBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *createInstanceBatchBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	var snap []sqlc.InstanceClass
	if !scope.ReadOnly {
		s.writeTxCalls.Add(1)
		snap = s.db.snapshotClasses()
	}
	s.db.mu.Lock()
	prevRO := s.db.inReadOnly
	s.db.inReadOnly = scope.ReadOnly
	s.db.mu.Unlock()
	defer func() {
		s.db.mu.Lock()
		s.db.inReadOnly = prevRO
		s.db.mu.Unlock()
	}()

	s.addRTT(1)
	err := fn(sqlc.New(&createInstanceCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	if !scope.ReadOnly {
		if err != nil {
			s.db.restoreClasses(snap)
			s.rolledBackWriteTxs.Add(1)
		} else {
			s.committedWriteTxs.Add(1)
		}
	}
	return err
}

func (s *createInstanceBatchBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error { return fn(q, nil) })
}

type createInstanceBatchFallbackStore struct {
	createInstanceBatchBaseStore
}

type createInstanceBatchStore struct {
	createInstanceBatchBaseStore
}

func (s *createInstanceBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}

	capDB := &createInstanceCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errCreateInstanceBatchQueued) {
			return err
		}
		delta := len(capDB.queries) - before
		if delta > 1 {
			return fmt.Errorf("store.WithScopeReadBatch: step %d queued %d queries (max 1)", i, delta)
		}
		capturedCounts[i] = delta
		totalQueued += delta
	}
	if totalQueued == 0 {
		return nil
	}

	s.addRTT(1)

	s.db.mu.Lock()
	prevRO := s.db.inReadOnly
	s.db.inReadOnly = true
	s.db.mu.Unlock()
	defer func() {
		s.db.mu.Lock()
		s.db.inReadOnly = prevRO
		s.db.mu.Unlock()
	}()

	repDB := &createInstanceReplayDBTX{db: s.db, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		usedBefore := repDB.used
		if err := step(repQ); err != nil {
			return err
		}
		if consumed := repDB.used - usedBefore; consumed != capturedCounts[i] {
			return fmt.Errorf("store.WithScopeReadBatch: step %d consumed %d queries on replay, want %d", i, consumed, capturedCounts[i])
		}
	}
	return nil
}

type createInstanceStoreMode struct {
	name  string
	batch bool
	make  func(db *createInstanceBatchFakeDB) (Store, *createInstanceBatchBaseStore)
}

func createInstanceStoreModes() []createInstanceStoreMode {
	return []createInstanceStoreMode{
		{
			name:  "WithScopeReadBatch",
			batch: true,
			make: func(db *createInstanceBatchFakeDB) (Store, *createInstanceBatchBaseStore) {
				st := &createInstanceBatchStore{createInstanceBatchBaseStore: createInstanceBatchBaseStore{db: db}}
				return st, &st.createInstanceBatchBaseStore
			},
		},
		{
			name:  "FallbackWithScope",
			batch: false,
			make: func(db *createInstanceBatchFakeDB) (Store, *createInstanceBatchBaseStore) {
				st := &createInstanceBatchFallbackStore{createInstanceBatchBaseStore: createInstanceBatchBaseStore{db: db}}
				return st, &st.createInstanceBatchBaseStore
			},
		},
	}
}

func createInstanceCtx(tenantID, userID, role string, superAdmin bool) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID, IsSuperAdmin: superAdmin})
	return tenant.With(ctx, tenant.Scope{TenantID: tenantID, Role: role, SuperAdmin: superAdmin})
}

func newCreateInstanceFixtureDB() *createInstanceBatchFakeDB {
	now := pgtype.Timestamptz{Time: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Valid: true}
	return &createInstanceBatchFakeDB{
		projects: map[string]sqlc.Project{
			"prj_a": {ID: "prj_a", TenantID: "tnt_1", Name: "Alpha", Slug: "alpha", Status: "active"},
			"prj_b": {ID: "prj_b", TenantID: "tnt_1", Name: "Beta", Slug: "beta", Status: "active"},
			"prj_c": {ID: "prj_c", TenantID: "tnt_1", Name: "Gamma", Slug: "gamma", Status: "active"},
		},
		roles: map[createInstanceRoleKey]string{
			{tenantID: "tnt_1", projectID: "prj_a", userID: "usr_mem"}: authz.ProjectAdmin,
			{tenantID: "tnt_1", projectID: "prj_b", userID: "usr_mem"}: authz.ProjectMember,
			{tenantID: "tnt_1", projectID: "prj_b", userID: "usr_bad"}: "viewer",
		},
		images: []sqlc.CustomImage{
			{
				ID: "img_tenant_active", TenantID: "tnt_1", Key: "base-py", Name: "Base Python",
				Status: domain.CustomImageActive, PublishedRevision: pgtype.Int4{Int32: 2, Valid: true},
				Verification: []byte(`{"project_id":"prj_a","owner_id":"usr_mem"}`),
				CreatedAt:    now, UpdatedAt: now,
			},
			{
				ID: "img_tenant_draft", TenantID: "tnt_1", Key: "draft-go", Name: "Draft Go",
				Status: domain.CustomImageActive, PublishedRevision: pgtype.Int4{},
				CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "img_prj_a_deprecated", TenantID: "tnt_1", ProjectID: pgtype.Text{String: "prj_a", Valid: true},
				Key: "old-a", Name: "Old Alpha", Status: "deprecated",
				PublishedRevision: pgtype.Int4{Int32: 1, Valid: true},
				CreatedAt:         now, UpdatedAt: now,
			},
			{
				ID: "img_prj_b_active", TenantID: "tnt_1", ProjectID: pgtype.Text{String: "prj_b", Valid: true},
				Key: "beta-node", Name: "Beta Node", Status: domain.CustomImageActive,
				PublishedRevision: pgtype.Int4{Int32: 3, Valid: true},
				CreatedAt:         now, UpdatedAt: now,
			},
			{
				ID: "img_prj_c_hidden_corrupt", TenantID: "tnt_1", ProjectID: pgtype.Text{String: "prj_c", Valid: true},
				Key: "gamma-secret", Name: "Gamma Secret", Status: domain.CustomImageActive,
				PublishedRevision: pgtype.Int4{Int32: 1, Valid: true},
				Verification:      []byte(`{not-valid-json`),
				CreatedAt:         now, UpdatedAt: now,
			},
		},
		summaries: []sqlc.CustomImageRevisionSummariesRow{
			{CustomImageID: "img_tenant_active", LatestRevision: 3, PendingRevisions: 1},
			{CustomImageID: "img_tenant_draft", LatestRevision: 1, PendingRevisions: 1},
			{CustomImageID: "img_prj_a_deprecated", LatestRevision: 2, PendingRevisions: 0},
			{CustomImageID: "img_prj_b_active", LatestRevision: 3, PendingRevisions: 0},
			{CustomImageID: "img_prj_c_hidden_corrupt", LatestRevision: 1, PendingRevisions: 0},
		},
		defaults: map[string]sqlc.ListTenantImageDefaultsRow{
			"prj_a": {
				TenantDefault:       pgtype.Text{String: "img_tenant_active", Valid: true},
				ProjectDefault:      pgtype.Text{String: "img_prj_a_deprecated", Valid: true},
				MemberImageChoice:   false,
				StandardImageChoice: false,
			},
			"prj_b": {
				TenantDefault:       pgtype.Text{String: "img_tenant_active", Valid: true},
				ProjectDefault:      pgtype.Text{String: "img_prj_b_active", Valid: true},
				MemberImageChoice:   true,
				StandardImageChoice: false,
			},
			"prj_c": {
				TenantDefault:       pgtype.Text{String: "img_deleted_row", Valid: true},
				ProjectDefault:      pgtype.Text{},
				MemberImageChoice:   true,
				StandardImageChoice: true,
			},
		},
		classes: []sqlc.InstanceClass{
			{
				ID: "cls_std", TenantID: "tnt_1", Key: "standard", Name: "Standard",
				CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30,
				SandboxLevel: "standard", AllowedTargetTypes: []string{"docker"}, IsDefault: true,
			},
			{
				ID: "cls_gpu_a", TenantID: "tnt_1", Key: "gpu-a", Name: "GPU Alpha",
				CpuMillis: 4000, MemoryBytes: 16 << 30, DiskBytes: 50 << 30,
				SandboxLevel: "standard", AllowedTargetTypes: []string{"docker"},
				AllowedProjectIds: []string{"prj_a"},
			},
		},
	}
}

func TestCreateInstanceReadsBatch_ListProjectImages(t *testing.T) {
	for _, mode := range createInstanceStoreModes() {
		t.Run(mode.name+"/MemberAndRawDefaultResolution", func(t *testing.T) {
			db := newCreateInstanceFixtureDB()
			st, base := mode.make(db)
			svc := NewCustomImageService(st, nil, true)

			ctx := createInstanceCtx("tnt_1", "usr_mem", authz.Member, false)
			got, err := svc.ListProjectImages(ctx, "prj_a")
			if err != nil {
				t.Fatalf("ListProjectImages(prj_a): %v", err)
			}
			if len(got.Items) != 1 || got.Items[0].ID != "img_tenant_active" {
				t.Fatalf("Items = %+v, want [img_tenant_active]", got.Items)
			}
			if got.ProjectDefault != "img_prj_a_deprecated" || got.TenantDefault != "img_tenant_active" {
				t.Fatalf("defaults mismatch: project=%q tenant=%q", got.ProjectDefault, got.TenantDefault)
			}
			if got.EffectiveDefault != "img_tenant_active" || got.EffectiveSource != domain.ImageSourceTenant {
				t.Fatalf("effective = (%q, %q), want (img_tenant_active, %q)", got.EffectiveDefault, got.EffectiveSource, domain.ImageSourceTenant)
			}
			if !got.CanChoose || !got.CanChooseStandard {
				t.Fatalf("project_admin should have CanChoose=true CanChooseStandard=true, got %+v", got)
			}

			byID := map[string]sqlc.CustomImage{}
			for _, img := range db.images {
				byID[img.ID] = img
			}
			opt := optionalImageFromMap(byID, pgtype.Text{String: "img_prj_a_deprecated", Valid: true}, "prj_a")
			if opt == nil || opt.ID != "img_prj_a_deprecated" || opt.Active {
				t.Fatalf("optionalImageFromMap(deprecated) = %+v, want non-nil inactive option", opt)
			}
			if opt.Unselectable() != domain.ImageIsDeprecated {
				t.Fatalf("Unselectable = %q, want %q", opt.Unselectable(), domain.ImageIsDeprecated)
			}

			wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_mem", ReadOnly: true, RepeatableRead: true}
			wantOps := []string{"GetProject", "GetProjectMemberRole", "ListCustomImages", "ListTenantImageDefaults"}
			if !reflect.DeepEqual(db.ops, wantOps) {
				t.Fatalf("ops = %v, want %v (must NOT call GetCustomImage or ListProjectRolesOfUser)", db.ops, wantOps)
			}
			if mode.batch {
				if base.rtts.Load() != 1 || base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
					t.Fatalf("batch metrics: rtts=%d batch=%d withScope=%d, want 1/1/0",
						base.rtts.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
				}
				if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
					t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantScope)
				}
			} else {
				if base.withScopeCalls.Load() != 1 || len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
					t.Fatalf("withScopeScopes = %+v, want [%+v]", base.withScopeScopes, wantScope)
				}
			}
		})

		t.Run(mode.name+"/AdminHandlesMissingAndEmptyDefaultsIn1RTT", func(t *testing.T) {
			db := newCreateInstanceFixtureDB()
			st, base := mode.make(db)
			svc := NewCustomImageService(st, nil, true)

			ctx := createInstanceCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
			got, err := svc.ListProjectImages(ctx, "prj_c")
			if err != nil {
				t.Fatalf("ListProjectImages(prj_c): %v", err)
			}
			if got.ProjectDefault != "" || got.TenantDefault != "img_deleted_row" {
				t.Fatalf("defaults = (%q, %q), want (\"\", \"img_deleted_row\")", got.ProjectDefault, got.TenantDefault)
			}
			if got.EffectiveDefault != "" || got.EffectiveSource != domain.ImageSourceStandard {
				t.Fatalf("effective = (%q, %q), want (\"\", %q)", got.EffectiveDefault, got.EffectiveSource, domain.ImageSourceStandard)
			}
			if !got.CanChoose || !got.CanChooseStandard {
				t.Fatalf("tenant_admin must have CanChoose=true CanChooseStandard=true, got %+v", got)
			}
			wantOps := []string{"GetProject", "GetProjectMemberRole", "ListCustomImages", "ListTenantImageDefaults"}
			if !reflect.DeepEqual(db.ops, wantOps) {
				t.Fatalf("admin ops = %v, want %v", db.ops, wantOps)
			}
			if mode.batch && base.rtts.Load() != 1 {
				t.Fatalf("rtts = %d, want 1", base.rtts.Load())
			}
		})

		t.Run(mode.name+"/AdminRoleDBErrorTakesPrecedenceOverDownstreamErrors", func(t *testing.T) {
			db := newCreateInstanceFixtureDB()
			roleBoom := errors.New("admin role db boom")
			db.getMemberRoleErr = roleBoom
			db.listImagesErr = errors.New("images db boom")
			db.listDefaultsErr = errors.New("defaults db boom")
			st, _ := mode.make(db)
			svc := NewCustomImageService(st, nil, true)

			ctx := createInstanceCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
			_, err := svc.ListProjectImages(ctx, "prj_a")
			if !errors.Is(err, roleBoom) {
				t.Fatalf("admin ListProjectImages err = %v, want %v", err, roleBoom)
			}
		})

		t.Run(mode.name+"/MemberChoiceFlags", func(t *testing.T) {
			db := newCreateInstanceFixtureDB()
			st, _ := mode.make(db)
			svc := NewCustomImageService(st, nil, true)

			ctx := createInstanceCtx("tnt_1", "usr_mem", authz.Member, false)
			got, err := svc.ListProjectImages(ctx, "prj_b")
			if err != nil {
				t.Fatalf("ListProjectImages(prj_b): %v", err)
			}
			if got.EffectiveDefault != "img_prj_b_active" || got.EffectiveSource != domain.ImageSourceProject {
				t.Fatalf("effective = (%q, %q), want (img_prj_b_active, %q)", got.EffectiveDefault, got.EffectiveSource, domain.ImageSourceProject)
			}
			if !got.CanChoose || got.CanChooseStandard {
				t.Fatalf("member choice flags = (CanChoose=%v, CanChooseStandard=%v), want (true, false)", got.CanChoose, got.CanChooseStandard)
			}
		})

		t.Run(mode.name+"/ErrorPrecedence_NotFoundBeatsRoleAndListErrors", func(t *testing.T) {
			db := newCreateInstanceFixtureDB()
			db.getMemberRoleErr = errors.New("role db boom")
			db.listImagesErr = errors.New("images db boom")
			st, _ := mode.make(db)
			svc := NewCustomImageService(st, nil, true)

			ctx := createInstanceCtx("tnt_1", "usr_mem", authz.Member, false)
			got, err := svc.ListProjectImages(ctx, "prj_missing")
			if err == nil {
				t.Fatal("expected NotFound error, got nil")
			}
			if errs.From(err).Code != errs.CodeNotFound {
				t.Fatalf("err code = %s (%v), want %s", errs.From(err).Code, err, errs.CodeNotFound)
			}
			if len(got.Items) != 0 || got.EffectiveDefault != "" {
				t.Fatalf("must not leak data on error, got %+v", got)
			}
		})

		t.Run(mode.name+"/ErrorPrecedence_RoleErrorBeatsCanProjectAndListErrors", func(t *testing.T) {
			db := newCreateInstanceFixtureDB()
			roleBoom := errors.New("role query timeout")
			db.getMemberRoleErr = roleBoom
			db.listImagesErr = errors.New("images db boom")
			st, _ := mode.make(db)
			svc := NewCustomImageService(st, nil, true)

			ctx := createInstanceCtx("tnt_1", "usr_mem", authz.Member, false)
			_, err := svc.ListProjectImages(ctx, "prj_a")
			if !errors.Is(err, roleBoom) {
				t.Fatalf("err = %v, want %v", err, roleBoom)
			}
		})

		t.Run(mode.name+"/UnauthorizedAndUnknownRole", func(t *testing.T) {
			db := newCreateInstanceFixtureDB()
			db.listImagesErr = errors.New("images db boom")
			st, _ := mode.make(db)
			svc := NewCustomImageService(st, nil, true)

			ctx := createInstanceCtx("tnt_1", "usr_mem", authz.Member, false)
			got, err := svc.ListProjectImages(ctx, "prj_c")
			if errs.From(err).Code != errs.CodeNotFound {
				t.Fatalf("non-member err = %v (code %s), want NotFound", err, errs.From(err).Code)
			}
			if len(got.Items) != 0 {
				t.Fatalf("non-member leaked items: %+v", got.Items)
			}

			ctxBad := createInstanceCtx("tnt_1", "usr_bad", authz.Member, false)
			got, err = svc.ListProjectImages(ctxBad, "prj_b")
			if errs.From(err).Code != errs.CodePermissionDenied {
				t.Fatalf("unknown role err = %v (code %s), want PermissionDenied", err, errs.From(err).Code)
			}
			if len(got.Items) != 0 {
				t.Fatalf("unknown role leaked items: %+v", got.Items)
			}
		})
	}
}

func TestCreateInstanceReadsBatch_CustomImageListAndGet(t *testing.T) {
	for _, mode := range createInstanceStoreModes() {
		t.Run(mode.name+"/List_NonAdminMultiProjectVisibilityAndSkipsHiddenVerification", func(t *testing.T) {
			db := newCreateInstanceFixtureDB()
			st, base := mode.make(db)
			svc := NewCustomImageService(st, nil, true)

			ctx := createInstanceCtx("tnt_1", "usr_mem", authz.Member, false)
			items, err := svc.List(ctx, "")
			if err != nil {
				t.Fatalf("List(\"\"): %v", err)
			}
			ids := make([]string, len(items))
			for i, it := range items {
				ids[i] = it.ID
			}
			wantIDs := []string{"img_tenant_active", "img_tenant_draft", "img_prj_a_deprecated", "img_prj_b_active"}
			if !reflect.DeepEqual(ids, wantIDs) {
				t.Fatalf("List(\"\") IDs = %v, want %v", ids, wantIDs)
			}
			if items[0].LatestRevision != 3 || items[0].PendingRevisions != 1 || items[0].Verify.ProjectID != "prj_a" {
				t.Fatalf("summary/verify mismatch on items[0]: %+v", items[0])
			}

			wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_mem", ReadOnly: true, RepeatableRead: true}
			wantOps := []string{"ListProjectRolesOfUser", "ListCustomImages", "CustomImageRevisionSummaries"}
			if !reflect.DeepEqual(db.ops, wantOps) {
				t.Fatalf("ops = %v, want %v", db.ops, wantOps)
			}
			if mode.batch {
				if base.rtts.Load() != 1 || len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
					t.Fatalf("batch rtts=%d scopes=%+v, want 1 / [%+v]", base.rtts.Load(), base.batchScopes, wantScope)
				}
			}
		})

		t.Run(mode.name+"/List_ProjectFilterPreservesProjectVisibleAndAvailableTo", func(t *testing.T) {
			db := newCreateInstanceFixtureDB()
			st, base := mode.make(db)
			svc := NewCustomImageService(st, nil, true)

			ctx := createInstanceCtx("tnt_1", "usr_mem", authz.Member, false)
			items, err := svc.List(ctx, "prj_b")
			if err != nil {
				t.Fatalf("List(prj_b): %v", err)
			}
			ids := make([]string, len(items))
			for i, it := range items {
				ids[i] = it.ID
			}
			wantIDs := []string{"img_tenant_active", "img_tenant_draft", "img_prj_b_active"}
			if !reflect.DeepEqual(ids, wantIDs) {
				t.Fatalf("List(prj_b) IDs = %v, want %v", ids, wantIDs)
			}
			wantOps := []string{"ListProjectRolesOfUser", "GetProject", "GetProjectMemberRole", "ListCustomImages", "CustomImageRevisionSummaries"}
			if !reflect.DeepEqual(db.ops, wantOps) {
				t.Fatalf("ops = %v, want %v", db.ops, wantOps)
			}
			if mode.batch && base.rtts.Load() != 1 {
				t.Fatalf("rtts = %d, want 1", base.rtts.Load())
			}
		})

		t.Run(mode.name+"/List_AuthFailureBeatsSummaryAndVerificationErrors", func(t *testing.T) {
			db := newCreateInstanceFixtureDB()
			db.revisionSummariesErr = errors.New("summaries db boom")
			st, _ := mode.make(db)
			svc := NewCustomImageService(st, nil, true)

			ctx := createInstanceCtx("tnt_1", "usr_mem", authz.Member, false)
			if _, err := svc.List(ctx, "prj_c"); errs.From(err).Code != errs.CodeNotFound {
				t.Fatalf("unauthorized List(prj_c) err = %v (code %s), want NotFound", err, errs.From(err).Code)
			}

			ctxBad := createInstanceCtx("tnt_1", "usr_bad", authz.Member, false)
			if _, err := svc.List(ctxBad, "prj_b"); errs.From(err).Code != errs.CodePermissionDenied {
				t.Fatalf("bad-role List(prj_b) err = %v (code %s), want PermissionDenied", err, errs.From(err).Code)
			}
		})

		t.Run(mode.name+"/List_AdminProjectRoleDBErrorTakesPrecedenceOverDownstreamErrors", func(t *testing.T) {
			db := newCreateInstanceFixtureDB()
			roleBoom := errors.New("admin project role db boom")
			db.getMemberRoleErr = roleBoom
			db.listImagesErr = errors.New("images db boom")
			db.revisionSummariesErr = errors.New("summaries db boom")
			st, _ := mode.make(db)
			svc := NewCustomImageService(st, nil, true)

			ctx := createInstanceCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
			if _, err := svc.List(ctx, "prj_a"); !errors.Is(err, roleBoom) {
				t.Fatalf("admin List(prj_a) err = %v, want %v", err, roleBoom)
			}
		})

		t.Run(mode.name+"/List_AdminSkipsRoleQueries", func(t *testing.T) {
			db := newCreateInstanceFixtureDB()
			db.images[4].Verification = nil
			st, base := mode.make(db)
			svc := NewCustomImageService(st, nil, true)

			ctx := createInstanceCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
			items, err := svc.List(ctx, "")
			if err != nil {
				t.Fatalf("admin List(\"\"): %v", err)
			}
			if len(items) != 5 {
				t.Fatalf("admin saw %d images, want 5", len(items))
			}
			wantOps := []string{"ListCustomImages", "CustomImageRevisionSummaries"}
			if !reflect.DeepEqual(db.ops, wantOps) {
				t.Fatalf("admin ops = %v, want %v", db.ops, wantOps)
			}
			if mode.batch && base.rtts.Load() != 1 {
				t.Fatalf("rtts = %d, want 1", base.rtts.Load())
			}
		})

		t.Run(mode.name+"/Get_VisibleAndHiddenPrecedence", func(t *testing.T) {
			db := newCreateInstanceFixtureDB()
			st, base := mode.make(db)
			svc := NewCustomImageService(st, nil, true)

			ctx := createInstanceCtx("tnt_1", "usr_mem", authz.Member, false)
			got, err := svc.Get(ctx, "img_tenant_draft")
			if err != nil {
				t.Fatalf("Get(img_tenant_draft): %v", err)
			}
			if got.ID != "img_tenant_draft" || got.LatestRevision != 1 || got.PendingRevisions != 1 {
				t.Fatalf("unexpected Get result: %+v", got)
			}
			wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_mem", ReadOnly: true, RepeatableRead: true}
			wantOps := []string{"ListProjectRolesOfUser", "GetCustomImage", "CustomImageRevisionSummaries"}
			if !reflect.DeepEqual(db.ops, wantOps) {
				t.Fatalf("Get ops = %v, want %v", db.ops, wantOps)
			}
			if mode.batch {
				if base.rtts.Load() != 1 || len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
					t.Fatalf("batch rtts=%d scopes=%+v, want 1 / [%+v]", base.rtts.Load(), base.batchScopes, wantScope)
				}
			}

			dbHidden := newCreateInstanceFixtureDB()
			dbHidden.revisionSummariesErr = errors.New("summaries db boom")
			stHidden, _ := mode.make(dbHidden)
			svcHidden := NewCustomImageService(stHidden, nil, true)
			if _, err := svcHidden.Get(ctx, "img_prj_c_hidden_corrupt"); errs.From(err).Code != errs.CodeNotFound {
				t.Fatalf("hidden Get err = %v (code %s), want NotFound", err, errs.From(err).Code)
			}

			dbAdmin := newCreateInstanceFixtureDB()
			stAdmin, baseAdmin := mode.make(dbAdmin)
			svcAdmin := NewCustomImageService(stAdmin, nil, true)
			ctxAdmin := createInstanceCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
			gotAdmin, err := svcAdmin.Get(ctxAdmin, "img_tenant_active")
			if err != nil {
				t.Fatalf("admin Get: %v", err)
			}
			if gotAdmin.ID != "img_tenant_active" || gotAdmin.LatestRevision != 3 {
				t.Fatalf("unexpected admin Get: %+v", gotAdmin)
			}
			wantAdminOps := []string{"GetCustomImage", "CustomImageRevisionSummaries"}
			if !reflect.DeepEqual(dbAdmin.ops, wantAdminOps) {
				t.Fatalf("admin Get ops = %v, want %v", dbAdmin.ops, wantAdminOps)
			}
			if mode.batch && baseAdmin.rtts.Load() != 1 {
				t.Fatalf("admin Get rtts = %d, want 1", baseAdmin.rtts.Load())
			}
		})
	}
}

func TestCreateInstanceReadsBatch_InstanceClassList(t *testing.T) {
	for _, mode := range createInstanceStoreModes() {
		t.Run(mode.name+"/SeededTenant_ProjectMember_1RTT_ZeroWriteTxs", func(t *testing.T) {
			db := newCreateInstanceFixtureDB()
			st, base := mode.make(db)
			svc := NewInstanceClassService(st, nil)

			ctx := createInstanceCtx("tnt_1", "usr_mem", authz.Member, false)
			got, err := svc.List(ctx, "prj_b")
			if err != nil {
				t.Fatalf("List(prj_b): %v", err)
			}
			if len(got) != 1 || got[0].Key != "standard" {
				t.Fatalf("got = %+v, want [standard]", got)
			}
			if base.writeTxCalls.Load() != 0 || db.seedCalls.Load() != 0 {
				t.Fatalf("seeded tenant must have 0 write txs and 0 seed calls, got writeTx=%d seed=%d",
					base.writeTxCalls.Load(), db.seedCalls.Load())
			}
			wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_mem", ReadOnly: true, RepeatableRead: true}
			wantOps := []string{"CountInstanceClasses", "GetProject", "GetProjectMemberRole", "ListInstanceClassesForProject"}
			if !reflect.DeepEqual(db.ops, wantOps) {
				t.Fatalf("ops = %v, want %v", db.ops, wantOps)
			}
			if mode.batch {
				if base.rtts.Load() != 1 || base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
					t.Fatalf("batch metrics: rtts=%d batch=%d withScope=%d, want 1/1/0",
						base.rtts.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
				}
				if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
					t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantScope)
				}
			}
		})

		t.Run(mode.name+"/SeededTenant_AdminAllAndProjectIn1RTT", func(t *testing.T) {
			db := newCreateInstanceFixtureDB()
			st, base := mode.make(db)
			svc := NewInstanceClassService(st, nil)

			ctx := createInstanceCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
			all, err := svc.List(ctx, "")
			if err != nil {
				t.Fatalf("admin List(\"\"): %v", err)
			}
			if len(all) != 2 {
				t.Fatalf("admin List(\"\") len = %d, want 2", len(all))
			}
			wantAllOps := []string{"CountInstanceClasses", "ListInstanceClasses"}
			if !reflect.DeepEqual(db.ops, wantAllOps) {
				t.Fatalf("admin all ops = %v, want %v", db.ops, wantAllOps)
			}

			db.ops = nil
			projA, err := svc.List(ctx, "prj_a")
			if err != nil {
				t.Fatalf("admin List(prj_a): %v", err)
			}
			if len(projA) != 2 {
				t.Fatalf("admin List(prj_a) len = %d, want 2", len(projA))
			}
			wantProjOps := []string{"CountInstanceClasses", "GetProject", "GetProjectMemberRole", "ListInstanceClassesForProject"}
			if !reflect.DeepEqual(db.ops, wantProjOps) {
				t.Fatalf("admin project ops = %v, want %v", db.ops, wantProjOps)
			}
			if base.writeTxCalls.Load() != 0 {
				t.Fatalf("writeTxCalls = %d, want 0", base.writeTxCalls.Load())
			}
		})

		t.Run(mode.name+"/SeededTenant_AdminRoleDBErrorTakesPrecedenceOverDownstreamErrors", func(t *testing.T) {
			db := newCreateInstanceFixtureDB()
			roleBoom := errors.New("admin class role db boom")
			db.getMemberRoleErr = roleBoom
			db.listProjClassesErr = errors.New("list project classes db boom")
			st, base := mode.make(db)
			svc := NewInstanceClassService(st, nil)

			ctx := createInstanceCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
			if _, err := svc.List(ctx, "prj_a"); !errors.Is(err, roleBoom) {
				t.Fatalf("admin List(prj_a) err = %v, want %v", err, roleBoom)
			}
			if base.writeTxCalls.Load() != 0 {
				t.Fatalf("writeTxCalls = %d, want 0", base.writeTxCalls.Load())
			}
		})

		t.Run(mode.name+"/UnseededTenant_ValidProject_FallsBackToSingleAtomicWriteTx", func(t *testing.T) {
			db := newCreateInstanceFixtureDB()
			db.classes = nil
			db.readOnlyListProjClassesErr = errors.New("stale fast-batch read error")
			st, base := mode.make(db)
			svc := NewInstanceClassService(st, nil)

			ctx := createInstanceCtx("tnt_1", "usr_mem", authz.Member, false)
			got, err := svc.List(ctx, "prj_a")
			if err != nil {
				t.Fatalf("unseeded List(prj_a): %v", err)
			}
			wantDefaultCount := len(domain.DefaultInstanceClasses())
			if len(got) != wantDefaultCount {
				t.Fatalf("seeded classes len = %d, want %d", len(got), wantDefaultCount)
			}
			if base.writeTxCalls.Load() != 1 || base.committedWriteTxs.Load() != 1 || base.rolledBackWriteTxs.Load() != 0 {
				t.Fatalf("write tx metrics: total=%d committed=%d rolledBack=%d, want 1/1/0",
					base.writeTxCalls.Load(), base.committedWriteTxs.Load(), base.rolledBackWriteTxs.Load())
			}
			if len(db.classes) != wantDefaultCount {
				t.Fatalf("committed db.classes len = %d, want %d", len(db.classes), wantDefaultCount)
			}
			wantWriteScope := store.Scope{TenantID: "tnt_1", UserID: "usr_mem"}
			lastScope := base.withScopeScopes[len(base.withScopeScopes)-1]
			if lastScope != wantWriteScope {
				t.Fatalf("fallback write scope = %+v, want %+v", lastScope, wantWriteScope)
			}
		})

		t.Run(mode.name+"/UnseededTenant_InvalidOrUnauthorizedProject_RollsBackSeedCleanly", func(t *testing.T) {
			for _, tc := range []struct {
				name      string
				userID    string
				projectID string
				wantCode  errs.Code
			}{
				{name: "MissingProject", userID: "usr_mem", projectID: "prj_missing", wantCode: errs.CodeNotFound},
				{name: "UnauthorizedProject", userID: "usr_mem", projectID: "prj_c", wantCode: errs.CodeNotFound},
				{name: "UnknownRole", userID: "usr_bad", projectID: "prj_b", wantCode: errs.CodePermissionDenied},
			} {
				t.Run(tc.name, func(t *testing.T) {
					db := newCreateInstanceFixtureDB()
					db.classes = nil
					st, base := mode.make(db)
					svc := NewInstanceClassService(st, nil)

					ctx := createInstanceCtx("tnt_1", tc.userID, authz.Member, false)
					_, err := svc.List(ctx, tc.projectID)
					if err == nil {
						t.Fatalf("expected %s error, got nil", tc.wantCode)
					}
					if errs.From(err).Code != tc.wantCode {
						t.Fatalf("err = %v (code %s), want %s", err, errs.From(err).Code, tc.wantCode)
					}
					if base.writeTxCalls.Load() != 1 || base.committedWriteTxs.Load() != 0 || base.rolledBackWriteTxs.Load() != 1 {
						t.Fatalf("write tx rollback metrics: total=%d committed=%d rolledBack=%d, want 1/0/1",
							base.writeTxCalls.Load(), base.committedWriteTxs.Load(), base.rolledBackWriteTxs.Load())
					}
					if len(db.classes) != 0 {
						t.Fatalf("seed MUST roll back cleanly on project check failure, found %d committed classes", len(db.classes))
					}
				})
			}
		})

		t.Run(mode.name+"/CountErrorDoesNotTriggerWriteFallback", func(t *testing.T) {
			db := newCreateInstanceFixtureDB()
			db.classes = nil
			countBoom := errors.New("count query failed")
			db.countClassesErr = countBoom
			st, base := mode.make(db)
			svc := NewInstanceClassService(st, nil)

			ctx := createInstanceCtx("tnt_1", "usr_mem", authz.Member, false)
			_, err := svc.List(ctx, "prj_a")
			if !errors.Is(err, countBoom) {
				t.Fatalf("err = %v, want %v", err, countBoom)
			}
			if base.writeTxCalls.Load() != 0 {
				t.Fatalf("writeTxCalls = %d, want 0 when CountInstanceClasses fails", base.writeTxCalls.Load())
			}
		})

		t.Run(mode.name+"/MemberWithoutProjectIDReturnsInvalidArgument", func(t *testing.T) {
			db := newCreateInstanceFixtureDB()
			st, base := mode.make(db)
			svc := NewInstanceClassService(st, nil)

			ctx := createInstanceCtx("tnt_1", "usr_mem", authz.Member, false)
			_, err := svc.List(ctx, "")
			if errs.From(err).Code != errs.CodeInvalidArgument {
				t.Fatalf("err = %v (code %s), want InvalidArgument", err, errs.From(err).Code)
			}
			if base.writeTxCalls.Load() != 0 || base.batchCalls.Load() != 0 {
				t.Fatalf("expected 0 DB calls, got writeTx=%d batch=%d", base.writeTxCalls.Load(), base.batchCalls.Load())
			}
		})
	}
}

func legacyListProjectImages(ctx context.Context, st Store, projectID string) (ProjectImages, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return ProjectImages{}, err
	}
	var out ProjectImages
	err = st.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		a, err := newImageAccess(ctx, q, sc.TenantID, p)
		if err != nil {
			return err
		}
		project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: a.tenantID, ID: projectID})
		if err != nil {
			return notFoundOr(err, "project")
		}
		if err := authz.CanProject(a.p, a.roles[project.ID], authz.ProjectRead); err != nil {
			return err
		}
		rows, err := q.ListCustomImages(ctx, a.tenantID)
		if err != nil {
			return err
		}
		out.Items = []ProjectImageView{}
		for _, r := range rows {
			if imageOption(r, project.ID).Unselectable() == "" {
				out.Items = append(out.Items, newProjectImageView(r))
			}
		}
		defaults, err := q.ListTenantImageDefaults(ctx, sqlc.ListTenantImageDefaultsParams{TenantID: a.tenantID, ProjectID: project.ID})
		if err != nil {
			return err
		}
		out.ProjectDefault, out.TenantDefault, out.MemberImageChoice = defaults.ProjectDefault.String, defaults.TenantDefault.String, defaults.MemberImageChoice
		req := domain.ImageRequest{}
		if req.ProjectDefault, err = optionalImage(ctx, q, a.tenantID, defaults.ProjectDefault, project.ID); err != nil {
			return err
		}
		if req.TenantDefault, err = optionalImage(ctx, q, a.tenantID, defaults.TenantDefault, project.ID); err != nil {
			return err
		}
		sel, err := domain.SelectInstanceImage(req)
		if err != nil {
			return err
		}
		out.EffectiveDefault, out.EffectiveSource = sel.ImageID, sel.Source
		out.CanChoose = authz.CanChooseCustomImage(a.p, a.roles[project.ID], defaults.MemberImageChoice) == nil
		out.StandardImageChoice = defaults.StandardImageChoice
		out.CanChooseStandard = authz.CanChooseStandardImage(a.p, a.roles[project.ID], defaults.MemberImageChoice, defaults.StandardImageChoice) == nil
		return nil
	})
	return out, err
}

func legacyListCustomImages(ctx context.Context, st Store, projectID string) ([]CustomImageView, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	var out []CustomImageView
	err = st.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		a, err := newImageAccess(ctx, q, sc.TenantID, p)
		if err != nil {
			return err
		}
		if projectID != "" {
			if err := projectVisible(ctx, q, a.tenantID, projectID, a.p); err != nil {
				return err
			}
		}
		rows, err := q.ListCustomImages(ctx, a.tenantID)
		if err != nil {
			return err
		}
		var keep []sqlc.CustomImage
		for _, r := range rows {
			if a.visible(r) && (projectID == "" || availableTo(r, projectID)) {
				keep = append(keep, r)
			}
		}
		out, err = imageViews(ctx, q, a.tenantID, keep)
		return err
	})
	return out, err
}

func legacyListInstanceClasses(ctx context.Context, st Store, projectID string) ([]InstanceClassView, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	var rows []sqlc.InstanceClass
	err = st.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		if err := seedInstanceClasses(ctx, q, sc.TenantID); err != nil {
			return err
		}
		if projectID == "" {
			if authz.CanTenant(p, authz.InstanceClassManage) != nil {
				return invalidArgument("project_id", errors.New("project_id is required"))
			}
			rows, err = q.ListInstanceClasses(ctx, sc.TenantID)
			return err
		}
		if err := projectVisible(ctx, q, sc.TenantID, projectID, p); err != nil {
			return err
		}
		rows, err = q.ListInstanceClassesForProject(ctx, sqlc.ListInstanceClassesForProjectParams{TenantID: sc.TenantID, ProjectID: projectID})
		return err
	})
	if err != nil {
		return nil, err
	}
	return newInstanceClassViews(rows), nil
}

func BenchmarkCreateInstanceReadsBatch(b *testing.B) {
	const rttDelay = time.Millisecond
	ctx := createInstanceCtx("tnt_1", "usr_mem", authz.Member, false)

	reportMetrics := func(b *testing.B, db *createInstanceBatchFakeDB, base *createInstanceBatchBaseStore) {
		b.Helper()
		b.ReportMetric(float64(base.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		txs := base.batchCalls.Load() + base.withScopeCalls.Load()
		b.ReportMetric(float64(txs)/float64(b.N), "txs/op")
	}

	b.Run("ListProjectImages/Before_8RTTs", func(b *testing.B) {
		db := newCreateInstanceFixtureDB()
		db.skipHistory = true
		st := &createInstanceBatchFallbackStore{
			createInstanceBatchBaseStore: createInstanceBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		b.ResetTimer()
		for range b.N {
			if _, err := legacyListProjectImages(ctx, st, "prj_b"); err != nil {
				b.Fatalf("legacyListProjectImages: %v", err)
			}
		}
		b.StopTimer()
		reportMetrics(b, db, &st.createInstanceBatchBaseStore)
	})

	b.Run("ListProjectImages/After_1RTT", func(b *testing.B) {
		db := newCreateInstanceFixtureDB()
		db.skipHistory = true
		st := &createInstanceBatchStore{
			createInstanceBatchBaseStore: createInstanceBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewCustomImageService(st, nil, true)
		b.ResetTimer()
		for range b.N {
			if _, err := svc.ListProjectImages(ctx, "prj_b"); err != nil {
				b.Fatalf("ListProjectImages: %v", err)
			}
		}
		b.StopTimer()
		reportMetrics(b, db, &st.createInstanceBatchBaseStore)
	})

	b.Run("CustomImageServiceList/Before_7RTTs", func(b *testing.B) {
		db := newCreateInstanceFixtureDB()
		db.skipHistory = true
		st := &createInstanceBatchFallbackStore{
			createInstanceBatchBaseStore: createInstanceBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		b.ResetTimer()
		for range b.N {
			if _, err := legacyListCustomImages(ctx, st, "prj_b"); err != nil {
				b.Fatalf("legacyListCustomImages: %v", err)
			}
		}
		b.StopTimer()
		reportMetrics(b, db, &st.createInstanceBatchBaseStore)
	})

	b.Run("CustomImageServiceList/After_1RTT", func(b *testing.B) {
		db := newCreateInstanceFixtureDB()
		db.skipHistory = true
		st := &createInstanceBatchStore{
			createInstanceBatchBaseStore: createInstanceBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewCustomImageService(st, nil, true)
		b.ResetTimer()
		for range b.N {
			if _, err := svc.List(ctx, "prj_b"); err != nil {
				b.Fatalf("CustomImageService.List: %v", err)
			}
		}
		b.StopTimer()
		reportMetrics(b, db, &st.createInstanceBatchBaseStore)
	})

	b.Run("InstanceClassServiceList/Before_6RTTs", func(b *testing.B) {
		db := newCreateInstanceFixtureDB()
		db.skipHistory = true
		st := &createInstanceBatchFallbackStore{
			createInstanceBatchBaseStore: createInstanceBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		b.ResetTimer()
		for range b.N {
			if _, err := legacyListInstanceClasses(ctx, st, "prj_b"); err != nil {
				b.Fatalf("legacyListInstanceClasses: %v", err)
			}
		}
		b.StopTimer()
		reportMetrics(b, db, &st.createInstanceBatchBaseStore)
	})

	b.Run("InstanceClassServiceList/After_1RTT", func(b *testing.B) {
		db := newCreateInstanceFixtureDB()
		db.skipHistory = true
		st := &createInstanceBatchStore{
			createInstanceBatchBaseStore: createInstanceBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewInstanceClassService(st, nil)
		b.ResetTimer()
		for range b.N {
			if _, err := svc.List(ctx, "prj_b"); err != nil {
				b.Fatalf("InstanceClassService.List: %v", err)
			}
		}
		b.StopTimer()
		reportMetrics(b, db, &st.createInstanceBatchBaseStore)
	})
}
