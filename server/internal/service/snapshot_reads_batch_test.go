package service

import (
	"cmp"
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
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type snapshotReadsRows struct {
	rows    []sqlc.Snapshot
	idx     int
	rowsErr error
}

func (*snapshotReadsRows) Close()                                       {}
func (r *snapshotReadsRows) Err() error                                 { return r.rowsErr }
func (*snapshotReadsRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*snapshotReadsRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*snapshotReadsRows) RawValues() [][]byte                          { return nil }
func (*snapshotReadsRows) Conn() *pgx.Conn                              { return nil }
func (*snapshotReadsRows) TypeMap() *pgtype.Map                         { return nil }
func (*snapshotReadsRows) Values() ([]any, error)                       { return nil, nil }

func (r *snapshotReadsRows) Next() bool {
	r.idx++
	return r.idx < len(r.rows)
}

func (r *snapshotReadsRows) Scan(dest ...any) error {
	return scanStructFields(r.rows[r.idx], dest...)
}

type snapshotReadsFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	instances    map[string]sqlc.AgentInstance
	projectRoles map[string]string
	snapshots    []sqlc.Snapshot

	getInstanceErr       error
	getRoleErr           error
	listSnapshotsErr     error
	listSnapshotsRowsErr error
	getSnapshotErr       error

	queryOrder []string
	roleParams []sqlc.GetProjectMemberRoleParams
	listParams []sqlc.ListInstanceSnapshotsPageParams
	getParams  []sqlc.GetSnapshotParams

	queries            atomic.Int64
	getInstanceCalls   atomic.Int64
	getRoleCalls       atomic.Int64
	listSnapshotsCalls atomic.Int64
	getSnapshotCalls   atomic.Int64
}

func (d *snapshotReadsFakeDB) record(name string) {
	d.queries.Add(1)
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	d.queryOrder = append(d.queryOrder, name)
	d.mu.Unlock()
}

func (d *snapshotReadsFakeDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec in snapshotReadsFakeDB: %s", query)
}

func (d *snapshotReadsFakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.Contains(query, "-- name: ListInstanceSnapshotsPage :many") {
		d.record("ListInstanceSnapshotsPage")
		d.listSnapshotsCalls.Add(1)
		if len(args) != 5 {
			return nil, fmt.Errorf("ListInstanceSnapshotsPage: got %d args, want 5", len(args))
		}
		param := sqlc.ListInstanceSnapshotsPageParams{
			TenantID:        args[0].(string),
			InstanceID:      args[1].(string),
			BeforeCreatedAt: args[2].(pgtype.Timestamptz),
			BeforeID:        args[3].(pgtype.Text),
			PageLimit:       args[4].(int32),
		}
		if !d.skipHistory {
			d.mu.Lock()
			d.listParams = append(d.listParams, param)
			d.mu.Unlock()
		}
		if d.listSnapshotsErr != nil {
			return nil, d.listSnapshotsErr
		}
		out := make([]sqlc.Snapshot, 0, len(d.snapshots))
		for _, snap := range d.snapshots {
			if snap.TenantID != param.TenantID || snap.InstanceID != param.InstanceID {
				continue
			}
			if param.BeforeCreatedAt.Valid {
				if snap.CreatedAt.Time.After(param.BeforeCreatedAt.Time) {
					continue
				}
				if snap.CreatedAt.Time.Equal(param.BeforeCreatedAt.Time) && snap.ID >= param.BeforeID.String {
					continue
				}
			}
			out = append(out, snap)
		}
		slices.SortFunc(out, func(a, b sqlc.Snapshot) int {
			if !a.CreatedAt.Time.Equal(b.CreatedAt.Time) {
				if a.CreatedAt.Time.After(b.CreatedAt.Time) {
					return -1
				}
				return 1
			}
			return cmp.Compare(b.ID, a.ID)
		})
		if limit := int(param.PageLimit); limit >= 0 && len(out) > limit {
			out = out[:limit]
		}
		return &snapshotReadsRows{rows: out, idx: -1, rowsErr: d.listSnapshotsRowsErr}, nil
	}
	d.queries.Add(1)
	return nil, fmt.Errorf("unexpected Query in snapshotReadsFakeDB: %s", query)
}

func (d *snapshotReadsFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return errRow{err: err}
	}
	switch {
	case strings.Contains(query, "-- name: GetInstanceAnyState :one"):
		d.record("GetInstanceAnyState")
		d.getInstanceCalls.Add(1)
		if len(args) != 2 {
			return errRow{err: fmt.Errorf("GetInstanceAnyState: got %d args, want 2", len(args))}
		}
		if d.getInstanceErr != nil {
			return errRow{err: d.getInstanceErr}
		}
		tenantID, instanceID := args[0].(string), args[1].(string)
		if inst, ok := d.instances[tenantID+":"+instanceID]; ok {
			return funcRow{scan: func(dest ...any) error { return scanStructFields(inst, dest...) }}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(query, "-- name: GetProjectMemberRole :one"):
		d.record("GetProjectMemberRole")
		d.getRoleCalls.Add(1)
		if len(args) != 3 {
			return errRow{err: fmt.Errorf("GetProjectMemberRole: got %d args, want 3", len(args))}
		}
		param := sqlc.GetProjectMemberRoleParams{
			TenantID:  args[0].(string),
			ProjectID: args[1].(string),
			UserID:    args[2].(string),
		}
		if !d.skipHistory {
			d.mu.Lock()
			d.roleParams = append(d.roleParams, param)
			d.mu.Unlock()
		}
		if d.getRoleErr != nil {
			return errRow{err: d.getRoleErr}
		}
		if role, ok := d.projectRoles[param.TenantID+":"+param.ProjectID+":"+param.UserID]; ok {
			return funcRow{scan: func(dest ...any) error {
				*dest[0].(*string) = role
				return nil
			}}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(query, "-- name: GetSnapshot :one"):
		d.record("GetSnapshot")
		d.getSnapshotCalls.Add(1)
		if len(args) != 3 {
			return errRow{err: fmt.Errorf("GetSnapshot: got %d args, want 3", len(args))}
		}
		param := sqlc.GetSnapshotParams{
			TenantID:   args[0].(string),
			InstanceID: args[1].(string),
			ID:         args[2].(string),
		}
		if !d.skipHistory {
			d.mu.Lock()
			d.getParams = append(d.getParams, param)
			d.mu.Unlock()
		}
		if d.getSnapshotErr != nil {
			return errRow{err: d.getSnapshotErr}
		}
		for _, snap := range d.snapshots {
			if snap.TenantID == param.TenantID && snap.InstanceID == param.InstanceID && snap.ID == param.ID {
				found := snap
				return funcRow{scan: func(dest ...any) error { return scanStructFields(found, dest...) }}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	default:
		d.queries.Add(1)
		return errRow{err: fmt.Errorf("unexpected QueryRow in snapshotReadsFakeDB: %s", query)}
	}
}

type snapshotReadsBaseStore struct {
	db          *snapshotReadsFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu               sync.Mutex
	withScopeScopes  []store.Scope
	batchScopes      []store.Scope
	batchStepCounts  []int
	batchQueryCounts []int

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	readOnlyTxs    atomic.Int64
	readWriteTxs   atomic.Int64
	readRTTs       atomic.Int64
	writeRTTs      atomic.Int64
}

func (s *snapshotReadsBaseStore) totalRTTs() int64 {
	return s.readRTTs.Load() + s.writeRTTs.Load()
}

func (s *snapshotReadsBaseStore) addRTT(scope store.Scope, n int64) {
	if scope.ReadOnly {
		s.readRTTs.Add(n)
	} else {
		s.writeRTTs.Add(n)
	}
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *snapshotReadsBaseStore) recordTxMode(scope store.Scope) {
	if scope.ReadOnly {
		s.readOnlyTxs.Add(1)
		return
	}
	s.readWriteTxs.Add(1)
}

func (s *snapshotReadsBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *snapshotReadsBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *snapshotReadsBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	s.recordTxMode(scope)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(scope, 1)
	err := fn(sqlc.New(&storetest.CountingDBTX{
		DB:     s.db,
		OnCall: func() { s.addRTT(scope, 1) },
	}))
	s.addRTT(scope, 1)
	return err
}

func (s *snapshotReadsBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error { return fn(q, nil) })
}

type snapshotReadsFallbackStore struct {
	snapshotReadsBaseStore
}

type snapshotReadsBatchStore struct {
	snapshotReadsBaseStore
}

func (s *snapshotReadsBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	return storetest.RunReadBatch(s.db, func(captured []storetest.CapturedQuery) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("begin tx: %w", err)
		}
		s.batchCalls.Add(1)
		s.recordTxMode(scope)
		if !s.skipHistory {
			s.mu.Lock()
			s.batchScopes = append(s.batchScopes, scope)
			s.batchStepCounts = append(s.batchStepCounts, len(steps))
			s.batchQueryCounts = append(s.batchQueryCounts, len(captured))
			s.mu.Unlock()
		}
		s.addRTT(scope, 1)
		return nil
	}, steps...)
}

type snapshotReadsStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *snapshotReadsFakeDB) (Store, *snapshotReadsBaseStore)
}

func snapshotReadsStoreModes() []snapshotReadsStoreMode {
	return []snapshotReadsStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *snapshotReadsFakeDB) (Store, *snapshotReadsBaseStore) {
				st := &snapshotReadsBatchStore{snapshotReadsBaseStore: snapshotReadsBaseStore{db: db}}
				return st, &st.snapshotReadsBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			make: func(db *snapshotReadsFakeDB) (Store, *snapshotReadsBaseStore) {
				st := &snapshotReadsFallbackStore{snapshotReadsBaseStore: snapshotReadsBaseStore{db: db}}
				return st, &st.snapshotReadsBaseStore
			},
		},
	}
}

func snapshotReadsCtx(tenantID, userID, role string, superAdmin bool) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       userID,
		IsSuperAdmin: superAdmin,
	})
	return tenant.With(ctx, tenant.Scope{
		TenantID:   tenantID,
		Role:       role,
		Status:     domain.TenantActive,
		SuperAdmin: superAdmin,
	})
}

func sampleSnapshotReadsDB() *snapshotReadsFakeDB {
	baseTime := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	completed := baseTime.Add(5 * time.Minute)
	expires := baseTime.Add(24 * time.Hour)
	return &snapshotReadsFakeDB{
		instances: map[string]sqlc.AgentInstance{
			"tnt_1:ins_1": {
				ID:        "ins_1",
				TenantID:  "tnt_1",
				ProjectID: "prj_1",
				OwnerID:   "usr_owner",
				State:     string(domain.StateRunning),
			},
			"tnt_1:ins_archived": {
				ID:        "ins_archived",
				TenantID:  "tnt_1",
				ProjectID: "prj_1",
				OwnerID:   "usr_owner",
				State:     string(domain.StateArchived),
			},
			"tnt_1:ins_auditor_owned": {
				ID:        "ins_auditor_owned",
				TenantID:  "tnt_1",
				ProjectID: "prj_1",
				OwnerID:   "usr_auditor_owner",
				State:     string(domain.StateStopped),
			},
			"tnt_2:ins_other_tenant": {
				ID:        "ins_other_tenant",
				TenantID:  "tnt_2",
				ProjectID: "prj_other",
				OwnerID:   "usr_owner",
				State:     string(domain.StateRunning),
			},
		},
		projectRoles: map[string]string{
			"tnt_1:prj_1:usr_proj_admin":         authz.ProjectAdmin,
			"tnt_1:prj_1:usr_owner":              authz.ProjectMember,
			"tnt_1:prj_1:usr_other_member":       authz.ProjectMember,
			"tnt_1:prj_1:usr_auditor_proj_admin": authz.ProjectAdmin,
			"tnt_1:prj_1:usr_auditor_owner":      authz.ProjectMember,
			"tnt_1:prj_1:usr_auditor_member":     authz.ProjectMember,
			"tnt_1:prj_1:usr_empty_role_admin":   authz.ProjectAdmin,
		},
		snapshots: []sqlc.Snapshot{
			{
				ID:               "snp_5",
				TenantID:         "tnt_1",
				ProjectID:        "prj_1",
				InstanceID:       "ins_1",
				OwnerID:          "usr_owner",
				Type:             "manual",
				Status:           SnapshotAvailable,
				SizeBytes:        5096,
				FormatVersion:    2,
				ReferencedBytes:  2048,
				RuntimeVersionID: pgtype.Text{String: "rtv_2", Valid: true},
				OperationID:      pgtype.Text{String: "iop_5", Valid: true},
				CreatedBy:        pgtype.Text{String: "usr_owner", Valid: true},
				CreatedAt:        pgtype.Timestamptz{Time: baseTime.Add(3 * time.Hour), Valid: true},
				CompletedAt:      pgtype.Timestamptz{Time: completed.Add(3 * time.Hour), Valid: true},
				ExpiresAt:        pgtype.Timestamptz{Time: expires.Add(3 * time.Hour), Valid: true},
			},
			{
				ID:               "snp_4",
				TenantID:         "tnt_1",
				ProjectID:        "prj_1",
				InstanceID:       "ins_1",
				OwnerID:          "usr_owner",
				Type:             "scheduled",
				Status:           SnapshotAvailable,
				SizeBytes:        4096,
				FormatVersion:    2,
				ReferencedBytes:  1024,
				RuntimeVersionID: pgtype.Text{String: "rtv_1", Valid: true},
				OperationID:      pgtype.Text{String: "iop_4", Valid: true},
				CreatedBy:        pgtype.Text{String: "usr_owner", Valid: true},
				CreatedAt:        pgtype.Timestamptz{Time: baseTime.Add(2 * time.Hour), Valid: true},
				CompletedAt:      pgtype.Timestamptz{Time: completed.Add(2 * time.Hour), Valid: true},
			},
			{
				ID:         "snp_3",
				TenantID:   "tnt_1",
				ProjectID:  "prj_1",
				InstanceID: "ins_1",
				OwnerID:    "usr_owner",
				Type:       "manual",
				Status:     SnapshotAvailable,
				SizeBytes:  3072,
				CreatedAt:  pgtype.Timestamptz{Time: baseTime.Add(2 * time.Hour), Valid: true},
			},
			{
				ID:         "snp_2",
				TenantID:   "tnt_1",
				ProjectID:  "prj_1",
				InstanceID: "ins_1",
				OwnerID:    "usr_owner",
				Type:       "manual",
				Status:     SnapshotFailed,
				Error:      "disk full",
				SizeBytes:  2048,
				CreatedAt:  pgtype.Timestamptz{Time: baseTime.Add(1 * time.Hour), Valid: true},
			},
			{
				ID:         "snp_1",
				TenantID:   "tnt_1",
				ProjectID:  "prj_1",
				InstanceID: "ins_1",
				OwnerID:    "usr_owner",
				Type:       "manual",
				Status:     SnapshotAvailable,
				SizeBytes:  1024,
				CreatedAt:  pgtype.Timestamptz{Time: baseTime, Valid: true},
			},
			{
				ID:         "snp_archived_1",
				TenantID:   "tnt_1",
				ProjectID:  "prj_1",
				InstanceID: "ins_archived",
				OwnerID:    "usr_owner",
				Type:       "archive",
				Status:     SnapshotAvailable,
				SizeBytes:  8192,
				CreatedAt:  pgtype.Timestamptz{Time: baseTime.Add(4 * time.Hour), Valid: true},
			},
			{
				ID:         "snp_auditor_1",
				TenantID:   "tnt_1",
				ProjectID:  "prj_1",
				InstanceID: "ins_auditor_owned",
				OwnerID:    "usr_auditor_owner",
				Type:       "manual",
				Status:     SnapshotAvailable,
				SizeBytes:  512,
				CreatedAt:  pgtype.Timestamptz{Time: baseTime.Add(30 * time.Minute), Valid: true},
			},
			{
				ID:         "snp_other_tenant",
				TenantID:   "tnt_2",
				ProjectID:  "prj_other",
				InstanceID: "ins_other_tenant",
				OwnerID:    "usr_owner",
				Type:       "manual",
				Status:     SnapshotAvailable,
				SizeBytes:  999,
				CreatedAt:  pgtype.Timestamptz{Time: baseTime, Valid: true},
			},
		},
	}
}

func runLegacySnapshotList(ctx context.Context, st Store, instanceID string, pageSize int, pageToken string) (*SnapshotPage, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	beforeAt, beforeID, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	var page SnapshotPage
	err = st.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		inst, err := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: sc.TenantID, ID: instanceID})
		if err != nil {
			return notFoundOr(err, "instance")
		}
		if _, err := instanceAccess(ctx, q, inst, p); err != nil {
			return err
		}
		rows, err := q.ListInstanceSnapshotsPage(ctx, sqlc.ListInstanceSnapshotsPageParams{
			TenantID: sc.TenantID, InstanceID: instanceID, BeforeCreatedAt: beforeAt, BeforeID: beforeID, PageLimit: pageLimit(size),
		})
		if err != nil {
			return err
		}
		page = buildPage(rows, size, func(r sqlc.Snapshot) (time.Time, string) { return r.CreatedAt.Time, r.ID }, newSnapshotView)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list snapshots of %s: %w", instanceID, err)
	}
	return &page, nil
}

func runLegacySnapshotGet(ctx context.Context, st Store, instanceID, snapshotID string) (SnapshotView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return SnapshotView{}, err
	}
	var row sqlc.Snapshot
	err = st.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		inst, err := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: sc.TenantID, ID: instanceID})
		if err != nil {
			return notFoundOr(err, "instance")
		}
		if _, err := instanceAccess(ctx, q, inst, p); err != nil {
			return err
		}
		row, err = q.GetSnapshot(ctx, sqlc.GetSnapshotParams{TenantID: sc.TenantID, InstanceID: instanceID, ID: snapshotID})
		return notFoundOr(err, "snapshot")
	})
	if err != nil {
		return SnapshotView{}, fmt.Errorf("get snapshot %s: %w", snapshotID, err)
	}
	return newSnapshotView(row), nil
}

func assertSnapshotReadsBatchMeta(
	t *testing.T,
	mode snapshotReadsStoreMode,
	base *snapshotReadsBaseStore,
	wantStages int,
	wantTenantID, wantUserID string,
) {
	t.Helper()
	if base.readWriteTxs.Load() != 0 || base.writeRTTs.Load() != 0 {
		t.Fatalf("expected 0 RW txs/RTTs, got rw_tx=%d rw_rtts=%d", base.readWriteTxs.Load(), base.writeRTTs.Load())
	}
	if mode.usesBatch {
		if base.withScopeCalls.Load() != 0 {
			t.Fatalf("expected 0 WithScope calls in batch mode, got %d", base.withScopeCalls.Load())
		}
		if base.batchCalls.Load() != int64(wantStages) {
			t.Fatalf("batchCalls = %d, want %d", base.batchCalls.Load(), wantStages)
		}
		if base.readRTTs.Load() != int64(wantStages) {
			t.Fatalf("readRTTs = %d, want %d", base.readRTTs.Load(), wantStages)
		}
		if len(base.batchQueryCounts) != wantStages || len(base.batchStepCounts) != wantStages || len(base.batchScopes) != wantStages {
			t.Fatalf("batch tracking length mismatch: queries=%v steps=%v scopes=%v want=%d",
				base.batchQueryCounts, base.batchStepCounts, base.batchScopes, wantStages)
		}
		for i := range wantStages {
			if base.batchQueryCounts[i] != 1 {
				t.Fatalf("stage %d captured query count = %d, want 1", i+1, base.batchQueryCounts[i])
			}
			if base.batchStepCounts[i] != 1 {
				t.Fatalf("stage %d step count = %d, want 1", i+1, base.batchStepCounts[i])
			}
			sc := base.batchScopes[i]
			if !sc.ReadOnly || sc.Platform || sc.RepeatableRead || sc.TenantID != wantTenantID || sc.UserID != wantUserID {
				t.Fatalf("stage %d scope = %+v, want {TenantID:%q UserID:%q ReadOnly:true Platform:false RepeatableRead:false}",
					i+1, sc, wantTenantID, wantUserID)
			}
		}
		return
	}

	if base.batchCalls.Load() != 0 {
		t.Fatalf("expected 0 batch calls in fallback mode, got %d", base.batchCalls.Load())
	}
	if base.withScopeCalls.Load() != int64(wantStages) {
		t.Fatalf("withScopeCalls = %d, want %d", base.withScopeCalls.Load(), wantStages)
	}
	if len(base.withScopeScopes) != wantStages {
		t.Fatalf("withScopeScopes len = %d, want %d", len(base.withScopeScopes), wantStages)
	}
	for i := range wantStages {
		sc := base.withScopeScopes[i]
		if !sc.ReadOnly || sc.Platform || sc.RepeatableRead || sc.TenantID != wantTenantID || sc.UserID != wantUserID {
			t.Fatalf("fallback stage %d scope = %+v, want {TenantID:%q UserID:%q ReadOnly:true Platform:false RepeatableRead:false}",
				i+1, sc, wantTenantID, wantUserID)
		}
	}
}

func TestSnapshotServiceReadsBatch_AuthzMatrix(t *testing.T) {
	cases := []struct {
		name               string
		tenantID           string
		userID             string
		tenantRole         string
		superAdmin         bool
		instanceID         string
		snapshotID         string
		wantListErrCode    errs.Code
		wantListErrContain string
		wantGetErrCode     errs.Code
		wantGetErrContain  string
		wantListStages     int
		wantGetStages      int
		wantListQueries    []string
		wantGetQueries     []string
		wantListLen        int
	}{
		{
			name:            "super_admin_empty_tenant_role_precedence",
			tenantID:        "tnt_1",
			userID:          "usr_super",
			tenantRole:      "",
			superAdmin:      true,
			instanceID:      "ins_1",
			snapshotID:      "snp_5",
			wantListStages:  2,
			wantGetStages:   2,
			wantListQueries: []string{"GetInstanceAnyState", "ListInstanceSnapshotsPage"},
			wantGetQueries:  []string{"GetInstanceAnyState", "GetSnapshot"},
			wantListLen:     5,
		},
		{
			name:            "super_admin_member_role_precedence",
			tenantID:        "tnt_1",
			userID:          "usr_super_mem",
			tenantRole:      authz.Member,
			superAdmin:      true,
			instanceID:      "ins_1",
			snapshotID:      "snp_5",
			wantListStages:  2,
			wantGetStages:   2,
			wantListQueries: []string{"GetInstanceAnyState", "ListInstanceSnapshotsPage"},
			wantGetQueries:  []string{"GetInstanceAnyState", "GetSnapshot"},
			wantListLen:     5,
		},
		{
			name:            "tenant_admin_skips_role_query",
			tenantID:        "tnt_1",
			userID:          "usr_tadmin",
			tenantRole:      authz.TenantAdmin,
			superAdmin:      false,
			instanceID:      "ins_1",
			snapshotID:      "snp_5",
			wantListStages:  2,
			wantGetStages:   2,
			wantListQueries: []string{"GetInstanceAnyState", "ListInstanceSnapshotsPage"},
			wantGetQueries:  []string{"GetInstanceAnyState", "GetSnapshot"},
			wantListLen:     5,
		},
		{
			name:            "project_admin_allowed_in_3_stages",
			tenantID:        "tnt_1",
			userID:          "usr_proj_admin",
			tenantRole:      authz.Member,
			superAdmin:      false,
			instanceID:      "ins_1",
			snapshotID:      "snp_5",
			wantListStages:  3,
			wantGetStages:   3,
			wantListQueries: []string{"GetInstanceAnyState", "GetProjectMemberRole", "ListInstanceSnapshotsPage"},
			wantGetQueries:  []string{"GetInstanceAnyState", "GetProjectMemberRole", "GetSnapshot"},
			wantListLen:     5,
		},
		{
			name:            "project_member_owner_allowed_in_3_stages",
			tenantID:        "tnt_1",
			userID:          "usr_owner",
			tenantRole:      authz.Member,
			superAdmin:      false,
			instanceID:      "ins_1",
			snapshotID:      "snp_5",
			wantListStages:  3,
			wantGetStages:   3,
			wantListQueries: []string{"GetInstanceAnyState", "GetProjectMemberRole", "ListInstanceSnapshotsPage"},
			wantGetQueries:  []string{"GetInstanceAnyState", "GetProjectMemberRole", "GetSnapshot"},
			wantListLen:     5,
		},
		{
			name:               "project_member_non_owner_denied_zero_snapshot_queries",
			tenantID:           "tnt_1",
			userID:             "usr_other_member",
			tenantRole:         authz.Member,
			superAdmin:         false,
			instanceID:         "ins_1",
			snapshotID:         "snp_5",
			wantListErrCode:    errs.CodeNotFound,
			wantListErrContain: "instance not found",
			wantGetErrCode:     errs.CodeNotFound,
			wantGetErrContain:  "instance not found",
			wantListStages:     2,
			wantGetStages:      2,
			wantListQueries:    []string{"GetInstanceAnyState", "GetProjectMemberRole"},
			wantGetQueries:     []string{"GetInstanceAnyState", "GetProjectMemberRole"},
		},
		{
			name:               "non_member_denied_zero_snapshot_queries",
			tenantID:           "tnt_1",
			userID:             "usr_outsider",
			tenantRole:         authz.Member,
			superAdmin:         false,
			instanceID:         "ins_1",
			snapshotID:         "snp_5",
			wantListErrCode:    errs.CodeNotFound,
			wantListErrContain: "instance not found",
			wantGetErrCode:     errs.CodeNotFound,
			wantGetErrContain:  "instance not found",
			wantListStages:     2,
			wantGetStages:      2,
			wantListQueries:    []string{"GetInstanceAnyState", "GetProjectMemberRole"},
			wantGetQueries:     []string{"GetInstanceAnyState", "GetProjectMemberRole"},
		},
		{
			name:            "auditor_project_admin_allowed",
			tenantID:        "tnt_1",
			userID:          "usr_auditor_proj_admin",
			tenantRole:      authz.Auditor,
			superAdmin:      false,
			instanceID:      "ins_1",
			snapshotID:      "snp_5",
			wantListStages:  3,
			wantGetStages:   3,
			wantListQueries: []string{"GetInstanceAnyState", "GetProjectMemberRole", "ListInstanceSnapshotsPage"},
			wantGetQueries:  []string{"GetInstanceAnyState", "GetProjectMemberRole", "GetSnapshot"},
			wantListLen:     5,
		},
		{
			name:            "auditor_project_member_owner_allowed",
			tenantID:        "tnt_1",
			userID:          "usr_auditor_owner",
			tenantRole:      authz.Auditor,
			superAdmin:      false,
			instanceID:      "ins_auditor_owned",
			snapshotID:      "snp_auditor_1",
			wantListStages:  3,
			wantGetStages:   3,
			wantListQueries: []string{"GetInstanceAnyState", "GetProjectMemberRole", "ListInstanceSnapshotsPage"},
			wantGetQueries:  []string{"GetInstanceAnyState", "GetProjectMemberRole", "GetSnapshot"},
			wantListLen:     1,
		},
		{
			name:               "auditor_project_member_non_owner_denied",
			tenantID:           "tnt_1",
			userID:             "usr_auditor_member",
			tenantRole:         authz.Auditor,
			superAdmin:         false,
			instanceID:         "ins_1",
			snapshotID:         "snp_5",
			wantListErrCode:    errs.CodeNotFound,
			wantListErrContain: "instance not found",
			wantGetErrCode:     errs.CodeNotFound,
			wantGetErrContain:  "instance not found",
			wantListStages:     2,
			wantGetStages:      2,
			wantListQueries:    []string{"GetInstanceAnyState", "GetProjectMemberRole"},
			wantGetQueries:     []string{"GetInstanceAnyState", "GetProjectMemberRole"},
		},
		{
			name:               "auditor_non_member_denied",
			tenantID:           "tnt_1",
			userID:             "usr_auditor_outsider",
			tenantRole:         authz.Auditor,
			superAdmin:         false,
			instanceID:         "ins_1",
			snapshotID:         "snp_5",
			wantListErrCode:    errs.CodeNotFound,
			wantListErrContain: "instance not found",
			wantGetErrCode:     errs.CodeNotFound,
			wantGetErrContain:  "instance not found",
			wantListStages:     2,
			wantGetStages:      2,
			wantListQueries:    []string{"GetInstanceAnyState", "GetProjectMemberRole"},
			wantGetQueries:     []string{"GetInstanceAnyState", "GetProjectMemberRole"},
		},
		{
			name:               "empty_tenant_role_non_superadmin_skips_role_and_snapshot",
			tenantID:           "tnt_1",
			userID:             "usr_empty_role_admin",
			tenantRole:         "",
			superAdmin:         false,
			instanceID:         "ins_1",
			snapshotID:         "snp_5",
			wantListErrCode:    errs.CodeNotFound,
			wantListErrContain: "instance not found",
			wantGetErrCode:     errs.CodeNotFound,
			wantGetErrContain:  "instance not found",
			wantListStages:     1,
			wantGetStages:      1,
			wantListQueries:    []string{"GetInstanceAnyState"},
			wantGetQueries:     []string{"GetInstanceAnyState"},
		},
		{
			name:               "missing_instance_admin_short_circuits_stage1",
			tenantID:           "tnt_1",
			userID:             "usr_tadmin",
			tenantRole:         authz.TenantAdmin,
			superAdmin:         false,
			instanceID:         "ins_missing",
			snapshotID:         "snp_5",
			wantListErrCode:    errs.CodeNotFound,
			wantListErrContain: "instance not found",
			wantGetErrCode:     errs.CodeNotFound,
			wantGetErrContain:  "instance not found",
			wantListStages:     1,
			wantGetStages:      1,
			wantListQueries:    []string{"GetInstanceAnyState"},
			wantGetQueries:     []string{"GetInstanceAnyState"},
		},
		{
			name:               "missing_instance_member_short_circuits_stage1",
			tenantID:           "tnt_1",
			userID:             "usr_owner",
			tenantRole:         authz.Member,
			superAdmin:         false,
			instanceID:         "ins_missing",
			snapshotID:         "snp_missing",
			wantListErrCode:    errs.CodeNotFound,
			wantListErrContain: "instance not found",
			wantGetErrCode:     errs.CodeNotFound,
			wantGetErrContain:  "instance not found",
			wantListStages:     1,
			wantGetStages:      1,
			wantListQueries:    []string{"GetInstanceAnyState"},
			wantGetQueries:     []string{"GetInstanceAnyState"},
		},
		{
			name:               "cross_tenant_instance_super_admin_denied_stage1",
			tenantID:           "tnt_1",
			userID:             "usr_super",
			tenantRole:         "",
			superAdmin:         true,
			instanceID:         "ins_other_tenant",
			snapshotID:         "snp_other_tenant",
			wantListErrCode:    errs.CodeNotFound,
			wantListErrContain: "instance not found",
			wantGetErrCode:     errs.CodeNotFound,
			wantGetErrContain:  "instance not found",
			wantListStages:     1,
			wantGetStages:      1,
			wantListQueries:    []string{"GetInstanceAnyState"},
			wantGetQueries:     []string{"GetInstanceAnyState"},
		},
		{
			name:               "cross_tenant_instance_member_denied_stage1",
			tenantID:           "tnt_1",
			userID:             "usr_owner",
			tenantRole:         authz.Member,
			superAdmin:         false,
			instanceID:         "ins_other_tenant",
			snapshotID:         "snp_other_tenant",
			wantListErrCode:    errs.CodeNotFound,
			wantListErrContain: "instance not found",
			wantGetErrCode:     errs.CodeNotFound,
			wantGetErrContain:  "instance not found",
			wantListStages:     1,
			wantGetStages:      1,
			wantListQueries:    []string{"GetInstanceAnyState"},
			wantGetQueries:     []string{"GetInstanceAnyState"},
		},
		{
			name:              "missing_snapshot_admin_returns_snapshot_not_found",
			tenantID:          "tnt_1",
			userID:            "usr_tadmin",
			tenantRole:        authz.TenantAdmin,
			superAdmin:        false,
			instanceID:        "ins_1",
			snapshotID:        "snp_missing",
			wantGetErrCode:    errs.CodeNotFound,
			wantGetErrContain: "snapshot not found",
			wantListStages:    2,
			wantGetStages:     2,
			wantListQueries:   []string{"GetInstanceAnyState", "ListInstanceSnapshotsPage"},
			wantGetQueries:    []string{"GetInstanceAnyState", "GetSnapshot"},
			wantListLen:       5,
		},
		{
			name:              "missing_snapshot_member_returns_snapshot_not_found",
			tenantID:          "tnt_1",
			userID:            "usr_owner",
			tenantRole:        authz.Member,
			superAdmin:        false,
			instanceID:        "ins_1",
			snapshotID:        "snp_missing",
			wantGetErrCode:    errs.CodeNotFound,
			wantGetErrContain: "snapshot not found",
			wantListStages:    3,
			wantGetStages:     3,
			wantListQueries:   []string{"GetInstanceAnyState", "GetProjectMemberRole", "ListInstanceSnapshotsPage"},
			wantGetQueries:    []string{"GetInstanceAnyState", "GetProjectMemberRole", "GetSnapshot"},
			wantListLen:       5,
		},
		{
			name:              "snapshot_from_different_instance_returns_snapshot_not_found",
			tenantID:          "tnt_1",
			userID:            "usr_tadmin",
			tenantRole:        authz.TenantAdmin,
			superAdmin:        false,
			instanceID:        "ins_1",
			snapshotID:        "snp_archived_1",
			wantGetErrCode:    errs.CodeNotFound,
			wantGetErrContain: "snapshot not found",
			wantListStages:    2,
			wantGetStages:     2,
			wantListQueries:   []string{"GetInstanceAnyState", "ListInstanceSnapshotsPage"},
			wantGetQueries:    []string{"GetInstanceAnyState", "GetSnapshot"},
			wantListLen:       5,
		},
		{
			name:            "archived_instance_allowed_via_get_instance_any_state",
			tenantID:        "tnt_1",
			userID:          "usr_owner",
			tenantRole:      authz.Member,
			superAdmin:      false,
			instanceID:      "ins_archived",
			snapshotID:      "snp_archived_1",
			wantListStages:  3,
			wantGetStages:   3,
			wantListQueries: []string{"GetInstanceAnyState", "GetProjectMemberRole", "ListInstanceSnapshotsPage"},
			wantGetQueries:  []string{"GetInstanceAnyState", "GetProjectMemberRole", "GetSnapshot"},
			wantListLen:     1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := snapshotReadsCtx(tc.tenantID, tc.userID, tc.tenantRole, tc.superAdmin)

			legacyListDB := sampleSnapshotReadsDB()
			legacyListStore := &snapshotReadsFallbackStore{snapshotReadsBaseStore: snapshotReadsBaseStore{db: legacyListDB}}
			legacyListPage, legacyListErr := runLegacySnapshotList(ctx, legacyListStore, tc.instanceID, 50, "")

			legacyGetDB := sampleSnapshotReadsDB()
			legacyGetStore := &snapshotReadsFallbackStore{snapshotReadsBaseStore: snapshotReadsBaseStore{db: legacyGetDB}}
			legacyGetView, legacyGetErr := runLegacySnapshotGet(ctx, legacyGetStore, tc.instanceID, tc.snapshotID)

			for _, mode := range snapshotReadsStoreModes() {
				t.Run("List/"+mode.name, func(t *testing.T) {
					db := sampleSnapshotReadsDB()
					st, base := mode.make(db)
					svc := NewSnapshotService(st, nil, nil)

					page, err := svc.List(ctx, tc.instanceID, 50, "")
					if tc.wantListErrCode != "" {
						if err == nil {
							t.Fatalf("expected error %q, got page=%+v", tc.wantListErrCode, page)
						}
						if errs.From(err).Code != tc.wantListErrCode {
							t.Fatalf("err code = %q (%v), want %q", errs.From(err).Code, err, tc.wantListErrCode)
						}
						if tc.wantListErrContain != "" && !strings.Contains(err.Error(), tc.wantListErrContain) {
							t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantListErrContain)
						}
						if legacyListErr == nil || err.Error() != legacyListErr.Error() {
							t.Fatalf("legacy parity mismatch: got=%v legacy=%v", err, legacyListErr)
						}
					} else {
						if err != nil {
							t.Fatalf("unexpected error: %v", err)
						}
						if legacyListErr != nil {
							t.Fatalf("legacy failed unexpectedly: %v", legacyListErr)
						}
						if len(page.Items) != tc.wantListLen {
							t.Fatalf("len(page.Items) = %d, want %d", len(page.Items), tc.wantListLen)
						}
						if !reflect.DeepEqual(page, legacyListPage) {
							t.Fatalf("List output mismatch:\n got=%#v\nwant=%#v", page, legacyListPage)
						}
					}
					if !slices.Equal(db.queryOrder, tc.wantListQueries) {
						t.Fatalf("queryOrder = %v, want %v", db.queryOrder, tc.wantListQueries)
					}
					if tc.wantListErrCode == "" {
						if len(db.listParams) != 1 || db.listParams[0].TenantID != tc.tenantID || db.listParams[0].InstanceID != tc.instanceID {
							t.Fatalf("listParams = %+v", db.listParams)
						}
					}
					if slices.Contains(tc.wantListQueries, "GetProjectMemberRole") {
						if len(db.roleParams) != 1 || db.roleParams[0].TenantID != tc.tenantID || db.roleParams[0].UserID != tc.userID || db.roleParams[0].ProjectID != "prj_1" {
							t.Fatalf("roleParams = %+v", db.roleParams)
						}
					}
					assertSnapshotReadsBatchMeta(t, mode, base, tc.wantListStages, tc.tenantID, tc.userID)
				})

				t.Run("Get/"+mode.name, func(t *testing.T) {
					db := sampleSnapshotReadsDB()
					st, base := mode.make(db)
					svc := NewSnapshotService(st, nil, nil)

					view, err := svc.Get(ctx, tc.instanceID, tc.snapshotID)
					if tc.wantGetErrCode != "" {
						if err == nil {
							t.Fatalf("expected error %q, got view=%+v", tc.wantGetErrCode, view)
						}
						if errs.From(err).Code != tc.wantGetErrCode {
							t.Fatalf("err code = %q (%v), want %q", errs.From(err).Code, err, tc.wantGetErrCode)
						}
						if tc.wantGetErrContain != "" && !strings.Contains(err.Error(), tc.wantGetErrContain) {
							t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantGetErrContain)
						}
						if legacyGetErr == nil || err.Error() != legacyGetErr.Error() {
							t.Fatalf("legacy parity mismatch: got=%v legacy=%v", err, legacyGetErr)
						}
					} else {
						if err != nil {
							t.Fatalf("unexpected error: %v", err)
						}
						if legacyGetErr != nil {
							t.Fatalf("legacy failed unexpectedly: %v", legacyGetErr)
						}
						if !reflect.DeepEqual(view, legacyGetView) {
							t.Fatalf("Get output mismatch:\n got=%#v\nwant=%#v", view, legacyGetView)
						}
					}
					if !slices.Equal(db.queryOrder, tc.wantGetQueries) {
						t.Fatalf("queryOrder = %v, want %v", db.queryOrder, tc.wantGetQueries)
					}
					if slices.Contains(tc.wantGetQueries, "GetSnapshot") {
						if len(db.getParams) != 1 || db.getParams[0].TenantID != tc.tenantID || db.getParams[0].InstanceID != tc.instanceID || db.getParams[0].ID != tc.snapshotID {
							t.Fatalf("getParams = %+v", db.getParams)
						}
					}
					if slices.Contains(tc.wantGetQueries, "GetProjectMemberRole") {
						if len(db.roleParams) != 1 || db.roleParams[0].TenantID != tc.tenantID || db.roleParams[0].UserID != tc.userID || db.roleParams[0].ProjectID != "prj_1" {
							t.Fatalf("roleParams = %+v", db.roleParams)
						}
					}
					assertSnapshotReadsBatchMeta(t, mode, base, tc.wantGetStages, tc.tenantID, tc.userID)
				})
			}
		})
	}
}

func TestSnapshotServiceReadsBatch_ErrorPrecedenceAndDispatchIsolation(t *testing.T) {
	stage1Boom := errors.New("stage1 get instance boom")
	stage2Boom := errors.New("stage2 get role boom")
	stage3Boom := errors.New("stage3 snapshot query boom")
	stage3RowsBoom := errors.New("stage3 snapshot rows boom")

	t.Run("stage1_err_prevents_stage2_and_stage3_dispatch", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			userID string
			ctx    context.Context
		}{
			{name: "admin", userID: "usr_tadmin", ctx: snapshotReadsCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false)},
			{name: "member", userID: "usr_owner", ctx: snapshotReadsCtx("tnt_1", "usr_owner", authz.Member, false)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				for _, mode := range snapshotReadsStoreModes() {
					t.Run("List/"+mode.name, func(t *testing.T) {
						db := sampleSnapshotReadsDB()
						db.getInstanceErr = stage1Boom
						db.getRoleErr = stage2Boom
						db.listSnapshotsErr = stage3Boom
						st, base := mode.make(db)
						svc := NewSnapshotService(st, nil, nil)

						_, err := svc.List(tc.ctx, "ins_1", 20, "")
						if !errors.Is(err, stage1Boom) {
							t.Fatalf("err = %v, want %v", err, stage1Boom)
						}
						if db.getInstanceCalls.Load() != 1 || db.getRoleCalls.Load() != 0 || db.listSnapshotsCalls.Load() != 0 {
							t.Fatalf("calls = inst:%d role:%d list:%d, want 1/0/0",
								db.getInstanceCalls.Load(), db.getRoleCalls.Load(), db.listSnapshotsCalls.Load())
						}
						assertSnapshotReadsBatchMeta(t, mode, base, 1, "tnt_1", tc.userID)
					})

					t.Run("Get/"+mode.name, func(t *testing.T) {
						db := sampleSnapshotReadsDB()
						db.getInstanceErr = stage1Boom
						db.getRoleErr = stage2Boom
						db.getSnapshotErr = stage3Boom
						st, base := mode.make(db)
						svc := NewSnapshotService(st, nil, nil)

						_, err := svc.Get(tc.ctx, "ins_1", "snp_5")
						if !errors.Is(err, stage1Boom) {
							t.Fatalf("err = %v, want %v", err, stage1Boom)
						}
						if db.getInstanceCalls.Load() != 1 || db.getRoleCalls.Load() != 0 || db.getSnapshotCalls.Load() != 0 {
							t.Fatalf("calls = inst:%d role:%d get:%d, want 1/0/0",
								db.getInstanceCalls.Load(), db.getRoleCalls.Load(), db.getSnapshotCalls.Load())
						}
						assertSnapshotReadsBatchMeta(t, mode, base, 1, "tnt_1", tc.userID)
					})
				}
			})
		}
	})

	t.Run("stage1_missing_instance_beats_stage2_and_stage3_errors", func(t *testing.T) {
		ctx := snapshotReadsCtx("tnt_1", "usr_owner", authz.Member, false)
		for _, mode := range snapshotReadsStoreModes() {
			t.Run("Get/"+mode.name, func(t *testing.T) {
				db := sampleSnapshotReadsDB()
				db.getRoleErr = stage2Boom
				db.getSnapshotErr = stage3Boom
				st, base := mode.make(db)
				svc := NewSnapshotService(st, nil, nil)

				_, err := svc.Get(ctx, "ins_missing", "snp_missing")
				if errs.From(err).Code != errs.CodeNotFound || !strings.Contains(err.Error(), "instance not found") {
					t.Fatalf("err = %v, want instance NOT_FOUND", err)
				}
				if db.getInstanceCalls.Load() != 1 || db.getRoleCalls.Load() != 0 || db.getSnapshotCalls.Load() != 0 {
					t.Fatalf("calls = inst:%d role:%d get:%d, want 1/0/0",
						db.getInstanceCalls.Load(), db.getRoleCalls.Load(), db.getSnapshotCalls.Load())
				}
				assertSnapshotReadsBatchMeta(t, mode, base, 1, "tnt_1", "usr_owner")
			})
		}
	})

	t.Run("stage2_role_db_error_prevents_stage3_dispatch", func(t *testing.T) {
		ctx := snapshotReadsCtx("tnt_1", "usr_owner", authz.Member, false)
		for _, mode := range snapshotReadsStoreModes() {
			t.Run("List/"+mode.name, func(t *testing.T) {
				db := sampleSnapshotReadsDB()
				db.getRoleErr = stage2Boom
				db.listSnapshotsErr = stage3Boom
				st, base := mode.make(db)
				svc := NewSnapshotService(st, nil, nil)

				_, err := svc.List(ctx, "ins_1", 20, "")
				if !errors.Is(err, stage2Boom) {
					t.Fatalf("err = %v, want %v", err, stage2Boom)
				}
				if db.getInstanceCalls.Load() != 1 || db.getRoleCalls.Load() != 1 || db.listSnapshotsCalls.Load() != 0 {
					t.Fatalf("calls = inst:%d role:%d list:%d, want 1/1/0",
						db.getInstanceCalls.Load(), db.getRoleCalls.Load(), db.listSnapshotsCalls.Load())
				}
				assertSnapshotReadsBatchMeta(t, mode, base, 2, "tnt_1", "usr_owner")
			})

			t.Run("Get/"+mode.name, func(t *testing.T) {
				db := sampleSnapshotReadsDB()
				db.getRoleErr = stage2Boom
				db.getSnapshotErr = stage3Boom
				st, base := mode.make(db)
				svc := NewSnapshotService(st, nil, nil)

				_, err := svc.Get(ctx, "ins_1", "snp_5")
				if !errors.Is(err, stage2Boom) {
					t.Fatalf("err = %v, want %v", err, stage2Boom)
				}
				if db.getInstanceCalls.Load() != 1 || db.getRoleCalls.Load() != 1 || db.getSnapshotCalls.Load() != 0 {
					t.Fatalf("calls = inst:%d role:%d get:%d, want 1/1/0",
						db.getInstanceCalls.Load(), db.getRoleCalls.Load(), db.getSnapshotCalls.Load())
				}
				assertSnapshotReadsBatchMeta(t, mode, base, 2, "tnt_1", "usr_owner")
			})
		}
	})

	t.Run("stage2_denied_never_probes_snapshot_or_triggers_stage3_error", func(t *testing.T) {
		ctx := snapshotReadsCtx("tnt_1", "usr_other_member", authz.Member, false)
		for _, mode := range snapshotReadsStoreModes() {
			t.Run("Get/"+mode.name, func(t *testing.T) {
				db := sampleSnapshotReadsDB()
				db.getSnapshotErr = stage3Boom
				st, base := mode.make(db)
				svc := NewSnapshotService(st, nil, nil)

				_, err := svc.Get(ctx, "ins_1", "snp_does_not_exist")
				if errs.From(err).Code != errs.CodeNotFound || !strings.Contains(err.Error(), "instance not found") {
					t.Fatalf("err = %v, want instance NOT_FOUND", err)
				}
				if strings.Contains(err.Error(), "snapshot not found") {
					t.Fatalf("unauthorized caller must not learn snapshot existence: %v", err)
				}
				if db.getInstanceCalls.Load() != 1 || db.getRoleCalls.Load() != 1 || db.getSnapshotCalls.Load() != 0 {
					t.Fatalf("calls = inst:%d role:%d get:%d, want 1/1/0",
						db.getInstanceCalls.Load(), db.getRoleCalls.Load(), db.getSnapshotCalls.Load())
				}
				assertSnapshotReadsBatchMeta(t, mode, base, 2, "tnt_1", "usr_other_member")
			})
		}
	})

	t.Run("empty_tenant_role_never_dispatches_stage2_or_stage3_errors", func(t *testing.T) {
		ctx := snapshotReadsCtx("tnt_1", "usr_empty_role_admin", "", false)
		for _, mode := range snapshotReadsStoreModes() {
			t.Run("List/"+mode.name, func(t *testing.T) {
				db := sampleSnapshotReadsDB()
				db.getRoleErr = stage2Boom
				db.listSnapshotsErr = stage3Boom
				st, base := mode.make(db)
				svc := NewSnapshotService(st, nil, nil)

				_, err := svc.List(ctx, "ins_1", 20, "")
				if errs.From(err).Code != errs.CodeNotFound || !strings.Contains(err.Error(), "instance not found") {
					t.Fatalf("err = %v, want instance NOT_FOUND", err)
				}
				if db.getInstanceCalls.Load() != 1 || db.getRoleCalls.Load() != 0 || db.listSnapshotsCalls.Load() != 0 {
					t.Fatalf("calls = inst:%d role:%d list:%d, want 1/0/0",
						db.getInstanceCalls.Load(), db.getRoleCalls.Load(), db.listSnapshotsCalls.Load())
				}
				assertSnapshotReadsBatchMeta(t, mode, base, 1, "tnt_1", "usr_empty_role_admin")
			})
		}
	})

	t.Run("stage3_errors_propagate_wrapped", func(t *testing.T) {
		ctx := snapshotReadsCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false)
		for _, mode := range snapshotReadsStoreModes() {
			t.Run("ListQueryErr/"+mode.name, func(t *testing.T) {
				db := sampleSnapshotReadsDB()
				db.listSnapshotsErr = stage3Boom
				st, base := mode.make(db)
				svc := NewSnapshotService(st, nil, nil)

				_, err := svc.List(ctx, "ins_1", 20, "")
				if !errors.Is(err, stage3Boom) || !strings.Contains(err.Error(), "list snapshots of ins_1:") {
					t.Fatalf("err = %v, want wrapped %v", err, stage3Boom)
				}
				assertSnapshotReadsBatchMeta(t, mode, base, 2, "tnt_1", "usr_tadmin")
			})

			t.Run("ListRowsErr/"+mode.name, func(t *testing.T) {
				db := sampleSnapshotReadsDB()
				db.listSnapshotsRowsErr = stage3RowsBoom
				st, base := mode.make(db)
				svc := NewSnapshotService(st, nil, nil)

				_, err := svc.List(ctx, "ins_1", 20, "")
				if !errors.Is(err, stage3RowsBoom) || !strings.Contains(err.Error(), "list snapshots of ins_1:") {
					t.Fatalf("err = %v, want wrapped %v", err, stage3RowsBoom)
				}
				assertSnapshotReadsBatchMeta(t, mode, base, 2, "tnt_1", "usr_tadmin")
			})

			t.Run("GetQueryErr/"+mode.name, func(t *testing.T) {
				db := sampleSnapshotReadsDB()
				db.getSnapshotErr = stage3Boom
				st, base := mode.make(db)
				svc := NewSnapshotService(st, nil, nil)

				_, err := svc.Get(ctx, "ins_1", "snp_5")
				if !errors.Is(err, stage3Boom) || !strings.Contains(err.Error(), "get snapshot snp_5:") {
					t.Fatalf("err = %v, want wrapped %v", err, stage3Boom)
				}
				assertSnapshotReadsBatchMeta(t, mode, base, 2, "tnt_1", "usr_tadmin")
			})
		}
	})

	t.Run("canceled_context_aborts_with_zero_queries", func(t *testing.T) {
		for _, mode := range snapshotReadsStoreModes() {
			t.Run("List/"+mode.name, func(t *testing.T) {
				db := sampleSnapshotReadsDB()
				st, base := mode.make(db)
				svc := NewSnapshotService(st, nil, nil)
				ctx, cancel := context.WithCancel(snapshotReadsCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false))
				cancel()

				_, err := svc.List(ctx, "ins_1", 20, "")
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("err = %v, want context.Canceled", err)
				}
				if db.queries.Load() != 0 || base.totalRTTs() != 0 {
					t.Fatalf("expected 0 queries and 0 RTTs, got queries=%d rtts=%d", db.queries.Load(), base.totalRTTs())
				}
			})

			t.Run("Get/"+mode.name, func(t *testing.T) {
				db := sampleSnapshotReadsDB()
				st, base := mode.make(db)
				svc := NewSnapshotService(st, nil, nil)
				ctx, cancel := context.WithCancel(snapshotReadsCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false))
				cancel()

				_, err := svc.Get(ctx, "ins_1", "snp_5")
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("err = %v, want context.Canceled", err)
				}
				if db.queries.Load() != 0 || base.totalRTTs() != 0 {
					t.Fatalf("expected 0 queries and 0 RTTs, got queries=%d rtts=%d", db.queries.Load(), base.totalRTTs())
				}
			})
		}
	})
}

func TestSnapshotServiceReadsBatch_PreDBValidationAndPagination(t *testing.T) {
	t.Run("missing_context_scope_returns_before_db", func(t *testing.T) {
		for _, mode := range snapshotReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := sampleSnapshotReadsDB()
				db.getInstanceErr = errors.New("must not reach DB")
				st, base := mode.make(db)
				svc := NewSnapshotService(st, nil, nil)

				if _, err := svc.List(context.Background(), "ins_1", 20, ""); err == nil {
					t.Fatal("expected error for missing tenant scope in List")
				}
				if _, err := svc.Get(context.Background(), "ins_1", "snp_5"); err == nil {
					t.Fatal("expected error for missing tenant scope in Get")
				}
				if db.queries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 || base.totalRTTs() != 0 {
					t.Fatalf("expected 0 DB/store calls, got queries=%d batch=%d withScope=%d rtts=%d",
						db.queries.Load(), base.batchCalls.Load(), base.withScopeCalls.Load(), base.totalRTTs())
				}
			})
		}
	})

	t.Run("invalid_page_token_rejected_before_db", func(t *testing.T) {
		badTokens := []struct {
			name  string
			token string
		}{
			{name: "invalid_base64", token: "%%%not-base64%%%"},
			{name: "invalid_timestamp", token: pagination.Encode(pagination.Cursor{CreatedAt: "not-a-time", ID: "snp_1"})},
		}
		ctx := snapshotReadsCtx("tnt_1", "usr_outsider", authz.Member, false)
		for _, bt := range badTokens {
			t.Run(bt.name, func(t *testing.T) {
				for _, mode := range snapshotReadsStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := sampleSnapshotReadsDB()
						db.getInstanceErr = errors.New("must not reach DB")
						st, base := mode.make(db)
						svc := NewSnapshotService(st, nil, nil)

						_, err := svc.List(ctx, "ins_missing", 10, bt.token)
						if err == nil || errs.From(err).Code != errs.CodeInvalidArgument {
							t.Fatalf("err = %v, want INVALID_ARGUMENT", err)
						}
						if db.queries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 || base.totalRTTs() != 0 {
							t.Fatalf("expected 0 DB/store calls on invalid page_token, got queries=%d batch=%d withScope=%d rtts=%d",
								db.queries.Load(), base.batchCalls.Load(), base.withScopeCalls.Load(), base.totalRTTs())
						}
					})
				}
			})
		}
	})

	t.Run("multi_page_cursor_traversal_matches_legacy", func(t *testing.T) {
		ctx := snapshotReadsCtx("tnt_1", "usr_owner", authz.Member, false)
		for _, mode := range snapshotReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := sampleSnapshotReadsDB()
				st, _ := mode.make(db)
				svc := NewSnapshotService(st, nil, nil)

				legacyDB := sampleSnapshotReadsDB()
				legacyStore := &snapshotReadsFallbackStore{snapshotReadsBaseStore: snapshotReadsBaseStore{db: legacyDB}}

				var collected []string
				var legacyCollected []string
				token := ""
				legacyToken := ""
				for pageNum := range 5 {
					p, err := svc.List(ctx, "ins_1", 2, token)
					if err != nil {
						t.Fatalf("page %d List err: %v", pageNum, err)
					}
					lp, lerr := runLegacySnapshotList(ctx, legacyStore, "ins_1", 2, legacyToken)
					if lerr != nil {
						t.Fatalf("page %d legacy List err: %v", pageNum, lerr)
					}
					if !reflect.DeepEqual(p, lp) {
						t.Fatalf("page %d mismatch:\n got=%#v\nwant=%#v", pageNum, p, lp)
					}
					for _, item := range p.Items {
						collected = append(collected, item.ID)
					}
					for _, item := range lp.Items {
						legacyCollected = append(legacyCollected, item.ID)
					}
					token = p.NextPageToken
					legacyToken = lp.NextPageToken
					if token == "" {
						break
					}
				}
				wantOrder := []string{"snp_5", "snp_4", "snp_3", "snp_2", "snp_1"}
				if !slices.Equal(collected, wantOrder) || !slices.Equal(legacyCollected, wantOrder) {
					t.Fatalf("collected=%v legacy=%v want=%v", collected, legacyCollected, wantOrder)
				}
				if token != "" {
					t.Fatalf("expected exhausted pagination token, got %q", token)
				}
			})
		}
	})
}

func TestSnapshotServiceReadsBatch_RTTComparison(t *testing.T) {
	scenarios := []struct {
		name          string
		op            string
		ctx           context.Context
		instanceID    string
		snapshotID    string
		wantErr       bool
		beforeRWRTTs  int64
		afterRORTTs   int64
		beforeQueries int64
		afterQueries  int64
	}{
		{
			name:          "list_super_admin",
			op:            "list",
			ctx:           snapshotReadsCtx("tnt_1", "usr_super", "", true),
			instanceID:    "ins_1",
			beforeRWRTTs:  5,
			afterRORTTs:   2,
			beforeQueries: 3,
			afterQueries:  2,
		},
		{
			name:          "list_tenant_admin",
			op:            "list",
			ctx:           snapshotReadsCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false),
			instanceID:    "ins_1",
			beforeRWRTTs:  5,
			afterRORTTs:   2,
			beforeQueries: 3,
			afterQueries:  2,
		},
		{
			name:          "list_member_owner",
			op:            "list",
			ctx:           snapshotReadsCtx("tnt_1", "usr_owner", authz.Member, false),
			instanceID:    "ins_1",
			beforeRWRTTs:  5,
			afterRORTTs:   3,
			beforeQueries: 3,
			afterQueries:  3,
		},
		{
			name:          "get_super_admin",
			op:            "get",
			ctx:           snapshotReadsCtx("tnt_1", "usr_super", "", true),
			instanceID:    "ins_1",
			snapshotID:    "snp_5",
			beforeRWRTTs:  5,
			afterRORTTs:   2,
			beforeQueries: 3,
			afterQueries:  2,
		},
		{
			name:          "get_tenant_admin",
			op:            "get",
			ctx:           snapshotReadsCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false),
			instanceID:    "ins_1",
			snapshotID:    "snp_5",
			beforeRWRTTs:  5,
			afterRORTTs:   2,
			beforeQueries: 3,
			afterQueries:  2,
		},
		{
			name:          "get_member_owner",
			op:            "get",
			ctx:           snapshotReadsCtx("tnt_1", "usr_owner", authz.Member, false),
			instanceID:    "ins_1",
			snapshotID:    "snp_5",
			beforeRWRTTs:  5,
			afterRORTTs:   3,
			beforeQueries: 3,
			afterQueries:  3,
		},
		{
			name:          "get_missing_instance",
			op:            "get",
			ctx:           snapshotReadsCtx("tnt_1", "usr_owner", authz.Member, false),
			instanceID:    "ins_missing",
			snapshotID:    "snp_5",
			wantErr:       true,
			beforeRWRTTs:  3,
			afterRORTTs:   1,
			beforeQueries: 1,
			afterQueries:  1,
		},
		{
			name:          "get_member_denied",
			op:            "get",
			ctx:           snapshotReadsCtx("tnt_1", "usr_other_member", authz.Member, false),
			instanceID:    "ins_1",
			snapshotID:    "snp_5",
			wantErr:       true,
			beforeRWRTTs:  4,
			afterRORTTs:   2,
			beforeQueries: 2,
			afterQueries:  2,
		},
		{
			name:          "get_empty_role_denied",
			op:            "get",
			ctx:           snapshotReadsCtx("tnt_1", "usr_empty_role_admin", "", false),
			instanceID:    "ins_1",
			snapshotID:    "snp_5",
			wantErr:       true,
			beforeRWRTTs:  4,
			afterRORTTs:   1,
			beforeQueries: 2,
			afterQueries:  1,
		},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			beforeDB := sampleSnapshotReadsDB()
			beforeStore := &snapshotReadsFallbackStore{snapshotReadsBaseStore: snapshotReadsBaseStore{db: beforeDB}}
			afterDB := sampleSnapshotReadsDB()
			afterStore := &snapshotReadsBatchStore{snapshotReadsBaseStore: snapshotReadsBaseStore{db: afterDB}}
			afterSvc := NewSnapshotService(afterStore, nil, nil)

			var beforeErr, afterErr error
			if sc.op == "list" {
				var beforePage, afterPage *SnapshotPage
				beforePage, beforeErr = runLegacySnapshotList(sc.ctx, beforeStore, sc.instanceID, 50, "")
				afterPage, afterErr = afterSvc.List(sc.ctx, sc.instanceID, 50, "")
				if !sc.wantErr && !reflect.DeepEqual(afterPage, beforePage) {
					t.Fatalf("list output mismatch:\n got=%#v\nwant=%#v", afterPage, beforePage)
				}
			} else {
				var beforeView, afterView SnapshotView
				beforeView, beforeErr = runLegacySnapshotGet(sc.ctx, beforeStore, sc.instanceID, sc.snapshotID)
				afterView, afterErr = afterSvc.Get(sc.ctx, sc.instanceID, sc.snapshotID)
				if !sc.wantErr && !reflect.DeepEqual(afterView, beforeView) {
					t.Fatalf("get output mismatch:\n got=%#v\nwant=%#v", afterView, beforeView)
				}
			}
			if (beforeErr != nil) != sc.wantErr || (afterErr != nil) != sc.wantErr {
				t.Fatalf("errs = before:%v after:%v wantErr:%v", beforeErr, afterErr, sc.wantErr)
			}
			if sc.wantErr && beforeErr.Error() != afterErr.Error() {
				t.Fatalf("err mismatch: before=%q after=%q", beforeErr.Error(), afterErr.Error())
			}

			if beforeStore.writeRTTs.Load() != sc.beforeRWRTTs || beforeStore.readRTTs.Load() != 0 {
				t.Fatalf("before RTTs = rw:%d ro:%d, want rw:%d ro:0",
					beforeStore.writeRTTs.Load(), beforeStore.readRTTs.Load(), sc.beforeRWRTTs)
			}
			if afterStore.readRTTs.Load() != sc.afterRORTTs || afterStore.writeRTTs.Load() != 0 {
				t.Fatalf("after RTTs = ro:%d rw:%d, want ro:%d rw:0",
					afterStore.readRTTs.Load(), afterStore.writeRTTs.Load(), sc.afterRORTTs)
			}
			if beforeDB.queries.Load() != sc.beforeQueries || afterDB.queries.Load() != sc.afterQueries {
				t.Fatalf("queries = before:%d after:%d, want before:%d after:%d",
					beforeDB.queries.Load(), afterDB.queries.Load(), sc.beforeQueries, sc.afterQueries)
			}
		})
	}
}

func BenchmarkSnapshotServiceReadsBatch(b *testing.B) {
	scenarios := []struct {
		name      string
		op        string
		ctx       context.Context
		beforeTag string
		afterTag  string
	}{
		{
			name:      "ListAdmin",
			op:        "list",
			ctx:       snapshotReadsCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false),
			beforeTag: "Before_RW_WithScope_5RTTs_3Q",
			afterTag:  "After_RO_WithScopeReadBatch_2RTTs_2Q",
		},
		{
			name:      "ListMemberOwner",
			op:        "list",
			ctx:       snapshotReadsCtx("tnt_1", "usr_owner", authz.Member, false),
			beforeTag: "Before_RW_WithScope_5RTTs_3Q",
			afterTag:  "After_RO_WithScopeReadBatch_3RTTs_3Q",
		},
		{
			name:      "GetAdmin",
			op:        "get",
			ctx:       snapshotReadsCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false),
			beforeTag: "Before_RW_WithScope_5RTTs_3Q",
			afterTag:  "After_RO_WithScopeReadBatch_2RTTs_2Q",
		},
		{
			name:      "GetMemberOwner",
			op:        "get",
			ctx:       snapshotReadsCtx("tnt_1", "usr_owner", authz.Member, false),
			beforeTag: "Before_RW_WithScope_5RTTs_3Q",
			afterTag:  "After_RO_WithScopeReadBatch_3RTTs_3Q",
		},
	}

	for _, sc := range scenarios {
		b.Run(sc.name, func(b *testing.B) {
			for _, rtt := range []struct {
				name  string
				delay time.Duration
			}{
				{name: "0msRTT", delay: 0},
				{name: "1msRTT", delay: time.Millisecond},
			} {
				b.Run(rtt.name, func(b *testing.B) {
					b.Run(sc.beforeTag, func(b *testing.B) {
						db := sampleSnapshotReadsDB()
						db.skipHistory = true
						st := &snapshotReadsFallbackStore{
							snapshotReadsBaseStore: snapshotReadsBaseStore{
								db:          db,
								rttDelay:    rtt.delay,
								skipHistory: true,
							},
						}
						b.ResetTimer()
						for b.Loop() {
							var err error
							if sc.op == "list" {
								_, err = runLegacySnapshotList(sc.ctx, st, "ins_1", 50, "")
							} else {
								_, err = runLegacySnapshotGet(sc.ctx, st, "ins_1", "snp_5")
							}
							if err != nil {
								b.Fatal(err)
							}
						}
						b.StopTimer()
						b.ReportMetric(float64(st.totalRTTs())/float64(b.N), "rtts/op")
						b.ReportMetric(float64(st.writeRTTs.Load())/float64(b.N), "rw_rtts/op")
						b.ReportMetric(float64(st.readRTTs.Load())/float64(b.N), "ro_rtts/op")
						b.ReportMetric(float64(st.readWriteTxs.Load())/float64(b.N), "rw_tx/op")
						b.ReportMetric(float64(st.readOnlyTxs.Load())/float64(b.N), "ro_tx/op")
						b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
					})

					b.Run(sc.afterTag, func(b *testing.B) {
						db := sampleSnapshotReadsDB()
						db.skipHistory = true
						st := &snapshotReadsBatchStore{
							snapshotReadsBaseStore: snapshotReadsBaseStore{
								db:          db,
								rttDelay:    rtt.delay,
								skipHistory: true,
							},
						}
						svc := NewSnapshotService(st, nil, nil)
						b.ResetTimer()
						for b.Loop() {
							var err error
							if sc.op == "list" {
								_, err = svc.List(sc.ctx, "ins_1", 50, "")
							} else {
								_, err = svc.Get(sc.ctx, "ins_1", "snp_5")
							}
							if err != nil {
								b.Fatal(err)
							}
						}
						b.StopTimer()
						b.ReportMetric(float64(st.totalRTTs())/float64(b.N), "rtts/op")
						b.ReportMetric(float64(st.writeRTTs.Load())/float64(b.N), "rw_rtts/op")
						b.ReportMetric(float64(st.readRTTs.Load())/float64(b.N), "ro_rtts/op")
						b.ReportMetric(float64(st.readWriteTxs.Load())/float64(b.N), "rw_tx/op")
						b.ReportMetric(float64(st.readOnlyTxs.Load())/float64(b.N), "ro_tx/op")
						b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
					})
				})
			}
		})
	}
}
