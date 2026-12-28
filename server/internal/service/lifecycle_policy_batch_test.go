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

var errLifecycleBatchQueued = errors.New("test: sqlc query queued into lifecycle read batch")

type lifecycleCapturedQuery struct {
	sql  string
	args []any
}

type lifecycleCaptureDBTX struct {
	queries []lifecycleCapturedQuery
}

func (c *lifecycleCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, lifecycleCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errLifecycleBatchQueued
}

func (c *lifecycleCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, lifecycleCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errLifecycleBatchQueued
}

func (c *lifecycleCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, lifecycleCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return lifecycleCaptureRow{}
}

type lifecycleCaptureRow struct{}

func (lifecycleCaptureRow) Scan(_ ...any) error { return errLifecycleBatchQueued }

type lifecycleReplayDBTX struct {
	db       *lifecycleBatchFakeDB
	captured []lifecycleCapturedQuery
	used     int
}

func (r *lifecycleReplayDBTX) nextCaptured() (lifecycleCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return lifecycleCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *lifecycleReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *lifecycleReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *lifecycleReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return errRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type lifecycleCountingDBTX struct {
	db     *lifecycleBatchFakeDB
	onCall func()
}

func (c *lifecycleCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *lifecycleCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *lifecycleCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type lifecycleStructRow[T any] struct {
	val T
}

func (r lifecycleStructRow[T]) Scan(dest ...any) error {
	return scanStructFields(r.val, dest...)
}

type lifecycleStringRow struct {
	val string
}

func (r lifecycleStringRow) Scan(dest ...any) error {
	if len(dest) != 1 {
		return fmt.Errorf("string row: got %d scan dests, want 1", len(dest))
	}
	*dest[0].(*string) = r.val
	return nil
}

type lifecycleBatchFakeDB struct {
	mu sync.Mutex

	classesByTenant  map[string][]sqlc.InstanceClass
	policiesByTenant map[string][]sqlc.LifecyclePolicy
	projectsByTenant map[string][]sqlc.Project
	targetsByTenant  map[string][]sqlc.ExecutionTarget
	visibleTargets   map[string][]sqlc.ExecutionTarget // key: tenantID + ":" + projectID
	instancesByTen   map[string][]sqlc.AgentInstance
	projectRoles     map[string]string // key: tenantID + ":" + projectID + ":" + userID

	listClassesErr        error
	listPoliciesErr       error
	listLayersErr         error
	getPolicyErr          error
	getTargetErr          error
	listVisibleTargetsErr error
	getClassErr           error
	getClassByKeyErr      error
	getProjectErr         error
	getProjectRoleErr     error
	getProjectRoleErrAt   map[int64]error // 1-indexed GetProjectMemberRole call -> injected error (including pgx.ErrNoRows)
	getInstanceErr        error

	onListClasses  func(tenantID string)
	onListPolicies func(tenantID string, level pgtype.Text)

	queries                 atomic.Int64
	listClassesCalls        atomic.Int64
	listPoliciesCalls       atomic.Int64
	listLayersCalls         atomic.Int64
	getPolicyCalls          atomic.Int64
	getTargetCalls          atomic.Int64
	listVisibleTargetsCalls atomic.Int64
	getClassCalls           atomic.Int64
	getClassByKeyCalls      atomic.Int64
	getProjectCalls         atomic.Int64
	getProjectRoleCalls     atomic.Int64
	getInstanceCalls        atomic.Int64
}

func (d *lifecycleBatchFakeDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
}

func (d *lifecycleBatchFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: ListInstanceClasses :many"):
		d.listClassesCalls.Add(1)
		if len(args) != 1 {
			return nil, fmt.Errorf("ListInstanceClasses args len=%d, want 1", len(args))
		}
		tenantID, _ := args[0].(string)
		d.mu.Lock()
		hook := d.onListClasses
		err := d.listClassesErr
		rows := append([]sqlc.InstanceClass(nil), d.classesByTenant[tenantID]...)
		d.mu.Unlock()
		if hook != nil {
			hook(tenantID)
		}
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.InstanceClass]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "name: ListLifecyclePolicies :many"):
		d.listPoliciesCalls.Add(1)
		if len(args) != 2 {
			return nil, fmt.Errorf("ListLifecyclePolicies args len=%d, want 2", len(args))
		}
		tenantID, _ := args[0].(string)
		level, _ := args[1].(pgtype.Text)
		d.mu.Lock()
		hook := d.onListPolicies
		err := d.listPoliciesErr
		rows := append([]sqlc.LifecyclePolicy(nil), d.policiesByTenant[tenantID]...)
		d.mu.Unlock()
		if hook != nil {
			hook(tenantID, level)
		}
		if err != nil {
			return nil, err
		}
		if level.Valid {
			filtered := make([]sqlc.LifecyclePolicy, 0, len(rows))
			for _, r := range rows {
				if r.Level == level.String {
					filtered = append(filtered, r)
				}
			}
			rows = filtered
		}
		return &structRows[sqlc.LifecyclePolicy]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "name: ListLifecyclePolicyLayers :many"):
		d.listLayersCalls.Add(1)
		if len(args) != 5 {
			return nil, fmt.Errorf("ListLifecyclePolicyLayers args len=%d, want 5", len(args))
		}
		tenantID, _ := args[0].(string)
		projectID, _ := args[1].(string)
		targetID, _ := args[2].(string)
		classID, _ := args[3].(string)
		instanceID, _ := args[4].(string)
		d.mu.Lock()
		err := d.listLayersErr
		all := append([]sqlc.LifecyclePolicy(nil), d.policiesByTenant[tenantID]...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		var rows []sqlc.LifecyclePolicy
		for _, r := range all {
			switch domain.PolicyLevel(r.Level) {
			case domain.PolicyTenant:
				if r.ScopeID == tenantID {
					rows = append(rows, r)
				}
			case domain.PolicyProject:
				if r.ScopeID == projectID {
					rows = append(rows, r)
				}
			case domain.PolicyTarget:
				if r.ScopeID == targetID {
					rows = append(rows, r)
				}
			case domain.PolicyInstanceClass:
				if r.ScopeID == classID {
					rows = append(rows, r)
				}
			case domain.PolicyInstance:
				if r.ScopeID == instanceID {
					rows = append(rows, r)
				}
			}
		}
		return &structRows[sqlc.LifecyclePolicy]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "name: ListVisibleTargets :many"):
		d.listVisibleTargetsCalls.Add(1)
		if len(args) != 4 {
			return nil, fmt.Errorf("ListVisibleTargets args len=%d, want 4", len(args))
		}
		targetID, _ := args[0].(pgtype.Text)
		tenantID, _ := args[1].(string)
		projectIDs, _ := args[2].([]string)
		d.mu.Lock()
		err := d.listVisibleTargetsErr
		var matched []sqlc.ExecutionTarget
		seen := map[string]bool{}
		for _, pid := range projectIDs {
			for _, tgt := range d.visibleTargets[tenantID+":"+pid] {
				if targetID.Valid && tgt.ID != targetID.String {
					continue
				}
				if !seen[tgt.ID] {
					seen[tgt.ID] = true
					matched = append(matched, tgt)
				}
			}
		}
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.ExecutionTarget]{rows: matched, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (d *lifecycleBatchFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: GetLifecyclePolicy :one"):
		d.getPolicyCalls.Add(1)
		if len(args) != 3 {
			return errRow{err: fmt.Errorf("GetLifecyclePolicy args len=%d, want 3", len(args))}
		}
		tenantID, _ := args[0].(string)
		level, _ := args[1].(string)
		scopeID, _ := args[2].(string)
		d.mu.Lock()
		err := d.getPolicyErr
		rows := d.policiesByTenant[tenantID]
		var found *sqlc.LifecyclePolicy
		for i := range rows {
			if rows[i].Level == level && rows[i].ScopeID == scopeID {
				r := rows[i]
				found = &r
				break
			}
		}
		d.mu.Unlock()
		if err != nil {
			return errRow{err: err}
		}
		if found == nil {
			return errRow{err: pgx.ErrNoRows}
		}
		return lifecycleStructRow[sqlc.LifecyclePolicy]{val: *found}

	case strings.Contains(sql, "name: GetTarget :one"):
		d.getTargetCalls.Add(1)
		if len(args) != 2 {
			return errRow{err: fmt.Errorf("GetTarget args len=%d, want 2", len(args))}
		}
		tenantID, _ := args[0].(string)
		id, _ := args[1].(string)
		d.mu.Lock()
		err := d.getTargetErr
		var found *sqlc.ExecutionTarget
		for i := range d.targetsByTenant[tenantID] {
			if d.targetsByTenant[tenantID][i].ID == id {
				t := d.targetsByTenant[tenantID][i]
				found = &t
				break
			}
		}
		d.mu.Unlock()
		if err != nil {
			return errRow{err: err}
		}
		if found == nil {
			return errRow{err: pgx.ErrNoRows}
		}
		return lifecycleStructRow[sqlc.ExecutionTarget]{val: *found}

	case strings.Contains(sql, "name: GetInstanceClass :one"):
		d.getClassCalls.Add(1)
		if len(args) != 2 {
			return errRow{err: fmt.Errorf("GetInstanceClass args len=%d, want 2", len(args))}
		}
		tenantID, _ := args[0].(string)
		id, _ := args[1].(string)
		d.mu.Lock()
		err := d.getClassErr
		var found *sqlc.InstanceClass
		for i := range d.classesByTenant[tenantID] {
			if d.classesByTenant[tenantID][i].ID == id {
				c := d.classesByTenant[tenantID][i]
				found = &c
				break
			}
		}
		d.mu.Unlock()
		if err != nil {
			return errRow{err: err}
		}
		if found == nil {
			return errRow{err: pgx.ErrNoRows}
		}
		return lifecycleStructRow[sqlc.InstanceClass]{val: *found}

	case strings.Contains(sql, "name: GetInstanceClassByKey :one"):
		d.getClassByKeyCalls.Add(1)
		if len(args) != 2 {
			return errRow{err: fmt.Errorf("GetInstanceClassByKey args len=%d, want 2", len(args))}
		}
		tenantID, _ := args[0].(string)
		key, _ := args[1].(string)
		d.mu.Lock()
		err := d.getClassByKeyErr
		var found *sqlc.InstanceClass
		for i := range d.classesByTenant[tenantID] {
			if d.classesByTenant[tenantID][i].Key == key {
				c := d.classesByTenant[tenantID][i]
				found = &c
				break
			}
		}
		d.mu.Unlock()
		if err != nil {
			return errRow{err: err}
		}
		if found == nil {
			return errRow{err: pgx.ErrNoRows}
		}
		return lifecycleStructRow[sqlc.InstanceClass]{val: *found}

	case strings.Contains(sql, "name: GetProject :one"):
		d.getProjectCalls.Add(1)
		if len(args) != 2 {
			return errRow{err: fmt.Errorf("GetProject args len=%d, want 2", len(args))}
		}
		tenantID, _ := args[0].(string)
		id, _ := args[1].(string)
		d.mu.Lock()
		err := d.getProjectErr
		var found *sqlc.Project
		for i := range d.projectsByTenant[tenantID] {
			if d.projectsByTenant[tenantID][i].ID == id {
				p := d.projectsByTenant[tenantID][i]
				found = &p
				break
			}
		}
		d.mu.Unlock()
		if err != nil {
			return errRow{err: err}
		}
		if found == nil {
			return errRow{err: pgx.ErrNoRows}
		}
		return lifecycleStructRow[sqlc.Project]{val: *found}

	case strings.Contains(sql, "name: GetProjectMemberRole :one"):
		call := d.getProjectRoleCalls.Add(1)
		if len(args) != 3 {
			return errRow{err: fmt.Errorf("GetProjectMemberRole args len=%d, want 3", len(args))}
		}
		tenantID, _ := args[0].(string)
		projectID, _ := args[1].(string)
		userID, _ := args[2].(string)
		d.mu.Lock()
		err := d.getProjectRoleErr
		if callErr, ok := d.getProjectRoleErrAt[call]; ok {
			err = callErr
		}
		role, ok := d.projectRoles[tenantID+":"+projectID+":"+userID]
		d.mu.Unlock()
		if err != nil {
			return errRow{err: err}
		}
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return lifecycleStringRow{val: role}

	case strings.Contains(sql, "name: GetInstance :one"):
		d.getInstanceCalls.Add(1)
		if len(args) != 2 {
			return errRow{err: fmt.Errorf("GetInstance args len=%d, want 2", len(args))}
		}
		tenantID, _ := args[0].(string)
		id, _ := args[1].(string)
		d.mu.Lock()
		err := d.getInstanceErr
		var found *sqlc.AgentInstance
		for i := range d.instancesByTen[tenantID] {
			if d.instancesByTen[tenantID][i].ID == id {
				inst := d.instancesByTen[tenantID][i]
				found = &inst
				break
			}
		}
		d.mu.Unlock()
		if err != nil {
			return errRow{err: err}
		}
		if found == nil {
			return errRow{err: pgx.ErrNoRows}
		}
		return lifecycleStructRow[sqlc.AgentInstance]{val: *found}

	default:
		return errRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

type lifecycleBatchBaseStore struct {
	db          *lifecycleBatchFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int
	observedCtxs    []context.Context

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
}

func (s *lifecycleBatchBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *lifecycleBatchBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *lifecycleBatchBaseStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.addRTT(1)
	err := fn(sqlc.New(&lifecycleCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *lifecycleBatchBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.observedCtxs = append(s.observedCtxs, ctx)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&lifecycleCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *lifecycleBatchBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return fn(q, nil)
	})
}

type lifecycleBatchFallbackStore struct {
	lifecycleBatchBaseStore
}

type lifecycleBatchStore struct {
	lifecycleBatchBaseStore
	directBatchErr func(scope store.Scope) error
}

func (s *lifecycleBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.observedCtxs = append(s.observedCtxs, ctx)
		s.mu.Unlock()
	}
	if s.directBatchErr != nil {
		if err := s.directBatchErr(scope); err != nil {
			s.addRTT(1)
			return err
		}
	}

	capDB := &lifecycleCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errLifecycleBatchQueued) {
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

	repDB := &lifecycleReplayDBTX{db: s.db, captured: capDB.queries}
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

type lifecycleStoreMode struct {
	name  string
	batch bool
	make  func(db *lifecycleBatchFakeDB) (Store, *lifecycleBatchBaseStore)
}

func lifecycleStoreModes() []lifecycleStoreMode {
	return []lifecycleStoreMode{
		{
			name:  "WithScopeReadBatch",
			batch: true,
			make: func(db *lifecycleBatchFakeDB) (Store, *lifecycleBatchBaseStore) {
				st := &lifecycleBatchStore{lifecycleBatchBaseStore: lifecycleBatchBaseStore{db: db}}
				return st, &st.lifecycleBatchBaseStore
			},
		},
		{
			name:  "FallbackWithScope",
			batch: false,
			make: func(db *lifecycleBatchFakeDB) (Store, *lifecycleBatchBaseStore) {
				st := &lifecycleBatchFallbackStore{lifecycleBatchBaseStore: lifecycleBatchBaseStore{db: db}}
				return st, &st.lifecycleBatchBaseStore
			},
		},
	}
}

func makeLifecycleBatchFixture(t testing.TB) *lifecycleBatchFakeDB {
	t.Helper()
	return &lifecycleBatchFakeDB{
		classesByTenant: map[string][]sqlc.InstanceClass{
			"tnt_1": {
				{ID: "cls_std", TenantID: "tnt_1", Key: "standard"},
				{ID: "cls_gpu", TenantID: "tnt_1", Key: "gpu"},
			},
			"tnt_2": {
				{ID: "cls_t2_std", TenantID: "tnt_2", Key: "standard"},
			},
		},
		policiesByTenant: map[string][]sqlc.LifecyclePolicy{
			"tnt_1": {
				{
					ID: "lp_t1", TenantID: "tnt_1", Level: string(domain.PolicyTenant), ScopeID: "tnt_1",
					Settings: mustLifecycleJSON(t, domain.LifecycleSettings{
						IdleTimeoutMinutes:    int64Ptr(90),
						ReclaimAfterDays:      int64Ptr(21),
						SnapshotIntervalHours: int64Ptr(12),
						SnapshotRetain:        int64Ptr(5),
					}),
				},
				{
					ID: "lp_p1", TenantID: "tnt_1", Level: string(domain.PolicyProject), ScopeID: "prj_alpha", Bounded: true,
					Settings: mustLifecycleJSON(t, domain.LifecycleSettings{
						IdleTimeoutMinutes: int64Ptr(45),
					}),
				},
				{
					ID: "lp_tgt1", TenantID: "tnt_1", Level: string(domain.PolicyTarget), ScopeID: "tgt_1",
					Settings: mustLifecycleJSON(t, domain.LifecycleSettings{
						SnapshotIntervalHours: int64Ptr(6),
					}),
				},
				{
					ID: "lp_cls_gpu", TenantID: "tnt_1", Level: string(domain.PolicyInstanceClass), ScopeID: "cls_gpu",
					Settings: mustLifecycleJSON(t, domain.LifecycleSettings{
						ReclaimAfterDays: int64Ptr(7),
					}),
				},
				{
					ID: "lp_inst_1", TenantID: "tnt_1", Level: string(domain.PolicyInstance), ScopeID: "ins_override",
					Settings: mustLifecycleJSON(t, domain.LifecycleSettings{
						IdleTimeoutMinutes: int64Ptr(30),
					}),
				},
			},
			"tnt_2": {
				{
					ID: "lp_t2", TenantID: "tnt_2", Level: string(domain.PolicyTenant), ScopeID: "tnt_2",
					Settings: mustLifecycleJSON(t, domain.LifecycleSettings{
						IdleTimeoutMinutes:    int64Ptr(240),
						SnapshotIntervalHours: int64Ptr(0),
					}),
				},
			},
		},
	}
}

func TestSweepLifecycleCacheBatchLoadAndCacheHit(t *testing.T) {
	for _, mode := range lifecycleStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := makeLifecycleBatchFixture(t)
			var seenLevels []pgtype.Text
			db.onListPolicies = func(_ string, level pgtype.Text) {
				seenLevels = append(seenLevels, level)
			}
			st, base := mode.make(db)
			cache := newSweepLifecycleCache(st)

			insts := []sqlc.AgentInstance{
				{ID: "ins_default", TenantID: "tnt_1", ProjectID: "prj_other", InstanceClass: "standard"},
				{ID: "ins_project", TenantID: "tnt_1", ProjectID: "prj_alpha", InstanceClass: "standard"},
				{ID: "ins_class", TenantID: "tnt_1", ProjectID: "prj_other", InstanceClass: "gpu"},
				{ID: "ins_target_class", TenantID: "tnt_1", ProjectID: "prj_alpha", TargetID: pgtype.Text{String: "tgt_1", Valid: true}, InstanceClass: "gpu"},
				{ID: "ins_override", TenantID: "tnt_1", ProjectID: "prj_alpha", TargetID: pgtype.Text{String: "tgt_1", Valid: true}, InstanceClass: "gpu"},
			}

			refDB := makeLifecycleBatchFixture(t)
			refResolver, err := loadTenantLifecycleResolver(t.Context(), sqlc.New(refDB), "tnt_1")
			if err != nil {
				t.Fatalf("loadTenantLifecycleResolver: %v", err)
			}

			for i, inst := range insts {
				got, err := cache.forInstance(t.Context(), inst)
				if err != nil {
					t.Fatalf("forInstance[%d](%s): %v", i, inst.ID, err)
				}
				want, err := refResolver.forInstance(inst)
				if err != nil {
					t.Fatalf("refResolver.forInstance[%d](%s): %v", i, inst.ID, err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("instance %s lifecycle mismatch:\n got=%+v\nwant=%+v", inst.ID, got, want)
				}
			}

			gotDefault, _ := cache.forInstance(t.Context(), insts[0])
			if gotDefault.IdleTimeoutMinutes != 90 || gotDefault.ReclaimAfterDays != 21 || gotDefault.SnapshotIntervalHours != 12 {
				t.Fatalf("unexpected tenant default policy: %+v", gotDefault)
			}
			gotProject, _ := cache.forInstance(t.Context(), insts[1])
			if gotProject.IdleTimeoutMinutes != 45 || gotProject.ReclaimAfterDays != 21 {
				t.Fatalf("unexpected project override policy: %+v", gotProject)
			}
			gotClass, _ := cache.forInstance(t.Context(), insts[2])
			if gotClass.IdleTimeoutMinutes != 90 || gotClass.ReclaimAfterDays != 7 {
				t.Fatalf("unexpected class override policy: %+v", gotClass)
			}
			gotOverride, _ := cache.forInstance(t.Context(), insts[4])
			if gotOverride.IdleTimeoutMinutes != 30 || gotOverride.SnapshotIntervalHours != 6 || gotOverride.ReclaimAfterDays != 7 {
				t.Fatalf("unexpected full-stack override policy: %+v", gotOverride)
			}

			entry := cache.tenantEntry("tnt_1")
			if err := cache.ensureLoaded(t.Context(), "tnt_1", entry); err != nil {
				t.Fatalf("second ensureLoaded: %v", err)
			}
			if !entry.loaded || entry.resolver == nil {
				t.Fatalf("expected loaded=true and non-nil resolver")
			}

			if got := db.listClassesCalls.Load(); got != 1 {
				t.Fatalf("listClassesCalls=%d, want 1", got)
			}
			if got := db.listPoliciesCalls.Load(); got != 1 {
				t.Fatalf("listPoliciesCalls=%d, want 1", got)
			}
			if got := db.queries.Load(); got != 2 {
				t.Fatalf("total queries=%d, want 2", got)
			}
			if len(seenLevels) != 1 || seenLevels[0].Valid {
				t.Fatalf("expected single ListLifecyclePolicies call with NULL level, got %+v", seenLevels)
			}

			wantScope := store.Scope{TenantID: "tnt_1", ReadOnly: true}
			if mode.batch {
				if got := base.batchCalls.Load(); got != 1 {
					t.Fatalf("batchCalls=%d, want 1", got)
				}
				if got := base.withScopeCalls.Load(); got != 0 {
					t.Fatalf("withScopeCalls=%d, want 0", got)
				}
				if got := base.rtts.Load(); got != 1 {
					t.Fatalf("rtts=%d, want 1", got)
				}
				if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
					t.Fatalf("batchScopes=%+v, want [%+v]", base.batchScopes, wantScope)
				}
				if len(base.batchStepCounts) != 1 || base.batchStepCounts[0] != 2 {
					t.Fatalf("batchStepCounts=%+v, want [2]", base.batchStepCounts)
				}
			} else {
				if got := base.batchCalls.Load(); got != 0 {
					t.Fatalf("batchCalls=%d, want 0", got)
				}
				if got := base.withScopeCalls.Load(); got != 1 {
					t.Fatalf("withScopeCalls=%d, want 1", got)
				}
				if got := base.rtts.Load(); got != 4 {
					t.Fatalf("rtts=%d, want 4", got)
				}
				if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
					t.Fatalf("withScopeScopes=%+v, want [%+v]", base.withScopeScopes, wantScope)
				}
			}

			gotT2, err := cache.forInstance(t.Context(), sqlc.AgentInstance{
				ID: "ins_t2", TenantID: "tnt_2", ProjectID: "prj_alpha", InstanceClass: "standard",
			})
			if err != nil {
				t.Fatalf("forInstance(tnt_2): %v", err)
			}
			if gotT2.IdleTimeoutMinutes != 240 || gotT2.SnapshotIntervalHours != 0 {
				t.Fatalf("unexpected tnt_2 policy: %+v", gotT2)
			}
		})
	}
}

func TestSweepLifecycleCacheErrorHandlingAndRetry(t *testing.T) {
	errClassesBoom := errors.New("classes db boom")
	errPoliciesBoom := errors.New("policies db boom")

	for _, mode := range lifecycleStoreModes() {
		t.Run(mode.name+"/ListInstanceClassesError", func(t *testing.T) {
			db := makeLifecycleBatchFixture(t)
			db.listClassesErr = errClassesBoom
			st, base := mode.make(db)
			cache := newSweepLifecycleCache(st)

			entry := cache.tenantEntry("tnt_1")
			err := cache.ensureLoaded(t.Context(), "tnt_1", entry)
			if err == nil {
				t.Fatal("expected error from ListInstanceClasses, got nil")
			}
			if !errors.Is(err, errClassesBoom) {
				t.Fatalf("expected error wrapping %v, got %v", errClassesBoom, err)
			}
			if !strings.HasPrefix(err.Error(), "list instance classes: ") {
				t.Fatalf("unexpected error wrap prefix: %q", err.Error())
			}
			if entry.loaded || entry.resolver != nil {
				t.Fatalf("loaded must remain false and resolver nil on error, got loaded=%v resolver=%v", entry.loaded, entry.resolver)
			}

			db.mu.Lock()
			db.listClassesErr = nil
			db.mu.Unlock()

			pol, err := cache.forInstance(t.Context(), sqlc.AgentInstance{
				ID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_alpha", InstanceClass: "gpu",
			})
			if err != nil {
				t.Fatalf("retry forInstance: %v", err)
			}
			if pol.IdleTimeoutMinutes != 45 || pol.ReclaimAfterDays != 7 {
				t.Fatalf("unexpected policy after retry: %+v", pol)
			}
			if !entry.loaded || entry.resolver == nil {
				t.Fatalf("expected loaded=true and non-nil resolver after retry")
			}
			if mode.batch {
				if got := base.batchCalls.Load(); got != 2 {
					t.Fatalf("batchCalls=%d, want 2 (1 failed + 1 retry)", got)
				}
			} else {
				if got := base.withScopeCalls.Load(); got != 2 {
					t.Fatalf("withScopeCalls=%d, want 2 (1 failed + 1 retry)", got)
				}
			}
		})

		t.Run(mode.name+"/ListLifecyclePoliciesError", func(t *testing.T) {
			db := makeLifecycleBatchFixture(t)
			db.listPoliciesErr = errPoliciesBoom
			st, base := mode.make(db)
			cache := newSweepLifecycleCache(st)

			entry := cache.tenantEntry("tnt_1")
			err := cache.ensureLoaded(t.Context(), "tnt_1", entry)
			if err == nil {
				t.Fatal("expected error from ListLifecyclePolicies, got nil")
			}
			if !errors.Is(err, errPoliciesBoom) {
				t.Fatalf("expected error wrapping %v, got %v", errPoliciesBoom, err)
			}
			if !strings.HasPrefix(err.Error(), "load lifecycle policies: ") {
				t.Fatalf("unexpected error wrap prefix: %q", err.Error())
			}
			if entry.loaded || entry.resolver != nil {
				t.Fatalf("loaded must remain false and resolver nil on error, got loaded=%v resolver=%v", entry.loaded, entry.resolver)
			}

			db.mu.Lock()
			db.listPoliciesErr = nil
			db.mu.Unlock()

			pol, err := cache.forInstance(t.Context(), sqlc.AgentInstance{
				ID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_alpha", InstanceClass: "gpu",
			})
			if err != nil {
				t.Fatalf("retry forInstance: %v", err)
			}
			if pol.IdleTimeoutMinutes != 45 || pol.ReclaimAfterDays != 7 {
				t.Fatalf("unexpected policy after retry: %+v", pol)
			}
			if !entry.loaded || entry.resolver == nil {
				t.Fatalf("expected loaded=true and non-nil resolver after retry")
			}
			if mode.batch {
				if got := base.batchCalls.Load(); got != 2 {
					t.Fatalf("batchCalls=%d, want 2 (1 failed + 1 retry)", got)
				}
			} else {
				if got := base.withScopeCalls.Load(); got != 2 {
					t.Fatalf("withScopeCalls=%d, want 2 (1 failed + 1 retry)", got)
				}
			}
		})

		t.Run(mode.name+"/BothErrorsPreserveClassesPriority", func(t *testing.T) {
			db := makeLifecycleBatchFixture(t)
			db.listClassesErr = errClassesBoom
			db.listPoliciesErr = errPoliciesBoom
			st, _ := mode.make(db)
			cache := newSweepLifecycleCache(st)

			entry := cache.tenantEntry("tnt_1")
			err := cache.ensureLoaded(t.Context(), "tnt_1", entry)
			if !errors.Is(err, errClassesBoom) {
				t.Fatalf("expected ListInstanceClasses error priority (%v), got %v", errClassesBoom, err)
			}
			if !strings.HasPrefix(err.Error(), "list instance classes: ") {
				t.Fatalf("unexpected error wrap prefix: %q", err.Error())
			}
			if entry.loaded || entry.resolver != nil {
				t.Fatalf("loaded must remain false on error")
			}
		})
	}

	t.Run("WithScopeReadBatch/DirectBatchErrorDoesNotMarkLoaded", func(t *testing.T) {
		errBegin := errors.New("begin tx: connection refused")
		db := makeLifecycleBatchFixture(t)
		var fail atomic.Bool
		fail.Store(true)
		st := &lifecycleBatchStore{
			lifecycleBatchBaseStore: lifecycleBatchBaseStore{db: db},
			directBatchErr: func(store.Scope) error {
				if fail.Load() {
					return errBegin
				}
				return nil
			},
		}
		cache := newSweepLifecycleCache(st)
		entry := cache.tenantEntry("tnt_1")
		if err := cache.ensureLoaded(t.Context(), "tnt_1", entry); !errors.Is(err, errBegin) {
			t.Fatalf("expected direct batch error %v, got %v", errBegin, err)
		}
		if entry.loaded || entry.resolver != nil {
			t.Fatalf("loaded must remain false after batch begin error")
		}
		fail.Store(false)
		if err := cache.ensureLoaded(t.Context(), "tnt_1", entry); err != nil {
			t.Fatalf("retry after direct batch error: %v", err)
		}
		if !entry.loaded || entry.resolver == nil {
			t.Fatalf("expected loaded=true after retry")
		}
	})
}

func TestSweepLifecycleCacheConcurrentEnsureLoadedSingleBatch(t *testing.T) {
	const workers = 32

	for _, mode := range lifecycleStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := makeLifecycleBatchFixture(t)
			db.onListClasses = func(string) {
				time.Sleep(10 * time.Millisecond)
			}
			st, base := mode.make(db)
			cache := newSweepLifecycleCache(st)

			inst := sqlc.AgentInstance{
				ID: "ins_override", TenantID: "tnt_1", ProjectID: "prj_alpha",
				TargetID: pgtype.Text{String: "tgt_1", Valid: true}, InstanceClass: "gpu",
			}

			start := make(chan struct{})
			var wg sync.WaitGroup
			errs := make([]error, workers)
			results := make([]domain.Lifecycle, workers)

			for i := range workers {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					<-start
					pol, err := cache.forInstance(t.Context(), inst)
					errs[idx] = err
					results[idx] = pol
				}(i)
			}
			close(start)
			wg.Wait()

			for i := range workers {
				if errs[i] != nil {
					t.Fatalf("worker %d error: %v", i, errs[i])
				}
				if results[i].IdleTimeoutMinutes != 30 || results[i].SnapshotIntervalHours != 6 || results[i].ReclaimAfterDays != 7 {
					t.Fatalf("worker %d unexpected policy: %+v", i, results[i])
				}
			}

			if got := db.listClassesCalls.Load(); got != 1 {
				t.Fatalf("listClassesCalls=%d, want 1", got)
			}
			if got := db.listPoliciesCalls.Load(); got != 1 {
				t.Fatalf("listPoliciesCalls=%d, want 1", got)
			}
			if got := db.queries.Load(); got != 2 {
				t.Fatalf("queries=%d, want 2", got)
			}
			if mode.batch {
				if got := base.batchCalls.Load(); got != 1 {
					t.Fatalf("batchCalls=%d, want 1", got)
				}
				if got := base.withScopeCalls.Load(); got != 0 {
					t.Fatalf("withScopeCalls=%d, want 0", got)
				}
			} else {
				if got := base.withScopeCalls.Load(); got != 1 {
					t.Fatalf("withScopeCalls=%d, want 1", got)
				}
				if got := base.batchCalls.Load(); got != 0 {
					t.Fatalf("batchCalls=%d, want 0", got)
				}
			}
		})
	}
}

func BenchmarkSweepLifecycleCache(b *testing.B) {
	fixture := makeLifecycleBatchFixture(b)

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			b.Run("Before_WithScope_4RTTs", func(b *testing.B) {
				db := &lifecycleBatchFakeDB{
					classesByTenant:  fixture.classesByTenant,
					policiesByTenant: fixture.policiesByTenant,
				}
				st := &lifecycleBatchFallbackStore{
					lifecycleBatchBaseStore: lifecycleBatchBaseStore{
						db:          db,
						rttDelay:    rtt.delay,
						skipHistory: true,
					},
				}
				ctx := context.Background()

				b.ResetTimer()
				for range b.N {
					cache := newSweepLifecycleCache(st)
					entry := cache.tenantEntry("tnt_1")
					if err := cache.ensureLoaded(ctx, "tnt_1", entry); err != nil {
						b.Fatalf("ensureLoaded: %v", err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
				b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
				b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
				if rtt.delay > 0 {
					b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				}
			})

			b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
				db := &lifecycleBatchFakeDB{
					classesByTenant:  fixture.classesByTenant,
					policiesByTenant: fixture.policiesByTenant,
				}
				st := &lifecycleBatchStore{
					lifecycleBatchBaseStore: lifecycleBatchBaseStore{
						db:          db,
						rttDelay:    rtt.delay,
						skipHistory: true,
					},
				}
				ctx := context.Background()

				b.ResetTimer()
				for range b.N {
					cache := newSweepLifecycleCache(st)
					entry := cache.tenantEntry("tnt_1")
					if err := cache.ensureLoaded(ctx, "tnt_1", entry); err != nil {
						b.Fatalf("ensureLoaded: %v", err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
				b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
				b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
				if rtt.delay > 0 {
					b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				}
			})
		})
	}
}

func lifecyclePolicyCtx(tenantID, userID, tenantRole string, superAdmin bool) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       userID,
		IsSuperAdmin: superAdmin,
	})
	return tenant.With(ctx, tenant.Scope{
		TenantID:   tenantID,
		Slug:       "acme",
		Status:     "active",
		Role:       tenantRole,
		SuperAdmin: superAdmin,
	})
}

func makeLifecyclePolicyServiceFixture(t testing.TB) *lifecycleBatchFakeDB {
	t.Helper()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	base := makeLifecycleBatchFixture(t)
	base.policiesByTenant["tnt_1"] = []sqlc.LifecyclePolicy{
		{
			ID: "lp_t1", TenantID: "tnt_1", Level: string(domain.PolicyTenant), ScopeID: "tnt_1",
			UpdatedBy: "usr_admin", UpdatedAt: ts(now),
			Settings: mustLifecycleJSON(t, domain.LifecycleSettings{
				IdleTimeoutMinutes:    int64Ptr(90),
				MemberAdjustable:      boolPtr(true),
				HibernateGraceSeconds: int64Ptr(120),
				ReclaimAfterDays:      int64Ptr(21),
				SnapshotIntervalHours: int64Ptr(12),
				SnapshotRetain:        int64Ptr(5),
			}),
		},
		{
			ID: "lp_p1", TenantID: "tnt_1", Level: string(domain.PolicyProject), ScopeID: "prj_alpha",
			Bounded: true, UpdatedBy: "usr_padmin", UpdatedAt: ts(now),
			Settings: mustLifecycleJSON(t, domain.LifecycleSettings{
				IdleTimeoutMinutes: int64Ptr(45),
			}),
		},
		{
			ID: "lp_tgt1", TenantID: "tnt_1", Level: string(domain.PolicyTarget), ScopeID: "tgt_1",
			UpdatedBy: "usr_admin", UpdatedAt: ts(now),
			Settings: mustLifecycleJSON(t, domain.LifecycleSettings{
				SnapshotIntervalHours: int64Ptr(6),
			}),
		},
		{
			ID: "lp_cls_gpu", TenantID: "tnt_1", Level: string(domain.PolicyInstanceClass), ScopeID: "cls_gpu",
			UpdatedBy: "usr_admin", UpdatedAt: ts(now),
			Settings: mustLifecycleJSON(t, domain.LifecycleSettings{
				IdleTimeoutMinutes:    int64Ptr(40),
				HibernateGraceSeconds: int64Ptr(45),
				ReclaimAfterDays:      int64Ptr(7),
			}),
		},
		{
			ID: "lp_inst_override", TenantID: "tnt_1", Level: string(domain.PolicyInstance), ScopeID: "ins_override",
			UpdatedBy: "usr_owner", UpdatedAt: ts(now),
			Settings: mustLifecycleJSON(t, domain.LifecycleSettings{
				IdleTimeoutMinutes: int64Ptr(30),
			}),
		},
		// Empty scope_id row must be ignored by parseLifecycleLayers (matching original lifecycleLayers).
		{
			ID: "lp_empty_scope", TenantID: "tnt_1", Level: string(domain.PolicyInstance), ScopeID: "",
			Settings: []byte(`{invalid-json`),
		},
	}
	base.projectsByTenant = map[string][]sqlc.Project{
		"tnt_1": {
			{ID: "prj_alpha", TenantID: "tnt_1", Name: "Alpha", Status: domain.ProjectActive},
			{ID: "prj_empty", TenantID: "tnt_1", Name: "Empty", Status: domain.ProjectActive},
		},
	}
	base.targetsByTenant = map[string][]sqlc.ExecutionTarget{
		"tnt_1": {
			{ID: "tgt_1", TenantID: "tnt_1", Name: "Target 1"},
			{ID: "tgt_nopol", TenantID: "tnt_1", Name: "Target No Policy"},
			{ID: "tgt_hidden", TenantID: "tnt_1", Name: "Hidden Target"},
		},
	}
	base.visibleTargets = map[string][]sqlc.ExecutionTarget{
		"tnt_1:prj_alpha": {
			{ID: "tgt_1", TenantID: "tnt_1", Name: "Target 1"},
		},
	}
	base.instancesByTen = map[string][]sqlc.AgentInstance{
		"tnt_1": {
			{
				ID: "ins_override", TenantID: "tnt_1", ProjectID: "prj_alpha", OwnerID: "usr_owner",
				State: string(domain.StateRunning), TargetID: text("tgt_1"), InstanceClass: "gpu",
				LastActiveAt: ts(now), CreatedAt: ts(now),
			},
			{
				ID: "ins_no_override", TenantID: "tnt_1", ProjectID: "prj_alpha", OwnerID: "usr_owner",
				State: string(domain.StateRunning), TargetID: text("tgt_1"), InstanceClass: "gpu",
				LastActiveAt: ts(now), CreatedAt: ts(now),
			},
			{
				ID: "ins_missing_class", TenantID: "tnt_1", ProjectID: "prj_alpha", OwnerID: "usr_owner",
				State: string(domain.StateRunning), TargetID: text("tgt_1"), InstanceClass: "deleted_cls",
				LastActiveAt: ts(now), CreatedAt: ts(now),
			},
			{
				ID: "ins_empty_class", TenantID: "tnt_1", ProjectID: "prj_alpha", OwnerID: "usr_owner",
				State: string(domain.StateRunning), TargetID: text("tgt_1"), InstanceClass: "",
				LastActiveAt: ts(now), CreatedAt: ts(now),
			},
		},
	}
	base.projectRoles = map[string]string{
		"tnt_1:prj_alpha:usr_owner":  authz.ProjectMember,
		"tnt_1:prj_alpha:usr_padmin": authz.ProjectAdmin,
		"tnt_1:prj_empty:usr_owner":  authz.ProjectMember,
	}
	return base
}

func cloneLifecycleFixture(src *lifecycleBatchFakeDB) *lifecycleBatchFakeDB {
	cp := &lifecycleBatchFakeDB{
		classesByTenant:  make(map[string][]sqlc.InstanceClass, len(src.classesByTenant)),
		policiesByTenant: make(map[string][]sqlc.LifecyclePolicy, len(src.policiesByTenant)),
		projectsByTenant: make(map[string][]sqlc.Project, len(src.projectsByTenant)),
		targetsByTenant:  make(map[string][]sqlc.ExecutionTarget, len(src.targetsByTenant)),
		visibleTargets:   make(map[string][]sqlc.ExecutionTarget, len(src.visibleTargets)),
		instancesByTen:   make(map[string][]sqlc.AgentInstance, len(src.instancesByTen)),
		projectRoles:     make(map[string]string, len(src.projectRoles)),
	}
	for k, v := range src.classesByTenant {
		cp.classesByTenant[k] = slices.Clone(v)
	}
	for k, v := range src.policiesByTenant {
		cp.policiesByTenant[k] = slices.Clone(v)
	}
	for k, v := range src.projectsByTenant {
		cp.projectsByTenant[k] = slices.Clone(v)
	}
	for k, v := range src.targetsByTenant {
		cp.targetsByTenant[k] = slices.Clone(v)
	}
	for k, v := range src.visibleTargets {
		cp.visibleTargets[k] = slices.Clone(v)
	}
	for k, v := range src.instancesByTen {
		cp.instancesByTen[k] = slices.Clone(v)
	}
	for k, v := range src.projectRoles {
		cp.projectRoles[k] = v
	}
	return cp
}

// Legacy pre-change sequential implementations kept strictly symmetric for parity & benchmark baselines.

func legacySequentialList(ctx context.Context, s *LifecyclePolicyService, level string) ([]LifecyclePolicyView, error) {
	var out []LifecyclePolicyView
	err := s.scoped(ctx, func(q *sqlc.Queries, sc policyScope) error {
		if err := authz.CanTenant(sc.p, authz.LifecyclePolicyManage); err != nil {
			return err
		}
		rows, err := q.ListLifecyclePolicies(ctx, sqlc.ListLifecyclePoliciesParams{TenantID: sc.tenantID, Level: optText(level)})
		if err != nil {
			return err
		}
		for _, r := range rows {
			st, err := domain.ParseLifecycleSettings(r.Settings)
			if err != nil {
				return err
			}
			out = append(out, newLifecyclePolicyView(r, st))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list lifecycle policies: %w", err)
	}
	return out, nil
}

func legacySequentialGet(ctx context.Context, s *LifecyclePolicyService, level domain.PolicyLevel, scopeID string) (*LifecyclePolicyView, error) {
	var out *LifecyclePolicyView
	err := s.scoped(ctx, func(q *sqlc.Queries, sc policyScope) error {
		if _, err := s.access(ctx, q, sc, level, scopeID); err != nil {
			return err
		}
		r, err := q.GetLifecyclePolicy(ctx, sqlc.GetLifecyclePolicyParams{TenantID: sc.tenantID, Level: string(level), ScopeID: scopeID})
		if errors.Is(err, pgx.ErrNoRows) {
			out = &LifecyclePolicyView{Level: string(level), ScopeID: scopeID}
			return nil
		}
		if err != nil {
			return err
		}
		st, err := domain.ParseLifecycleSettings(r.Settings)
		if err != nil {
			return err
		}
		v := newLifecyclePolicyView(r, st)
		out = &v
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("get lifecycle policy: %w", err)
	}
	return out, nil
}

func legacySequentialEffective(ctx context.Context, s *LifecyclePolicyService, instanceID, projectID, targetID, classKey string) (*EffectiveLifecycle, error) {
	var out *EffectiveLifecycle
	err := s.scoped(ctx, func(q *sqlc.Queries, sc policyScope) error {
		var (
			ref  PolicyRef
			inst *sqlc.AgentInstance
		)
		switch {
		case instanceID != "":
			i, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.tenantID, ID: instanceID})
			if err != nil {
				return notFoundOr(err, "instance")
			}
			if _, err := instanceAccess(ctx, q, i, sc.p); err != nil {
				return err
			}
			if ref, err = instancePolicyRef(ctx, q, i); err != nil {
				return err
			}
			inst = &i
		case projectID != "":
			if err := projectVisible(ctx, q, sc.tenantID, projectID, sc.p); err != nil {
				return err
			}
			if targetID != "" {
				targets, err := q.ListVisibleTargets(ctx, sqlc.ListVisibleTargetsParams{
					TenantID: sc.tenantID, ProjectIds: []string{projectID}, TargetID: text(targetID),
				})
				if err != nil {
					return err
				}
				if len(targets) == 0 {
					return errs.NotFound("target")
				}
			}
			ref = PolicyRef{ProjectID: projectID, TargetID: targetID}
			if classKey != "" {
				c, err := q.GetInstanceClassByKey(ctx, sqlc.GetInstanceClassByKeyParams{TenantID: sc.tenantID, Key: classKey})
				if err != nil {
					return notFoundOr(err, "instance_class")
				}
				ref.ClassID = c.ID
			}
		default:
			return invalidArgument("project_id", errors.New("instance_id or project_id is required"))
		}
		layers, err := lifecycleLayers(ctx, q, sc.tenantID, ref, "")
		if err != nil {
			return err
		}
		upperLayers, err := lifecycleLayers(ctx, q, sc.tenantID, ref, domain.PolicyInstance)
		if err != nil {
			return err
		}
		upper := domain.MergeLifecycle(upperLayers)
		out = &EffectiveLifecycle{
			Values: domain.MergeLifecycle(layers), MemberAdjustable: upper.MemberAdjustable, MemberMaxMinutes: upper.IdleTimeoutMinutes,
		}
		if inst != nil {
			out.HibernateAt = HibernateAt(*inst, out.Values)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("effective lifecycle policy: %w", err)
	}
	return out, nil
}

func legacySequentialLifecyclePolicy(ctx context.Context, s *LifecyclePolicyService, inst sqlc.AgentInstance) (domain.Lifecycle, error) {
	var policy domain.Lifecycle
	err := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		var err error
		policy, err = instanceLifecycle(ctx, q, inst)
		return err
	})
	return policy, err
}

func TestLifecyclePolicyListBatchParity(t *testing.T) {
	adminCtx := lifecyclePolicyCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
	memberCtx := lifecyclePolicyCtx("tnt_1", "usr_owner", authz.Member, false)

	t.Run("FilteredAndAll", func(t *testing.T) {
		for _, level := range []string{"", string(domain.PolicyProject), string(domain.PolicyTarget)} {
			t.Run("level_"+level, func(t *testing.T) {
				var results [][]LifecyclePolicyView
				for _, mode := range lifecycleStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := makeLifecyclePolicyServiceFixture(t)
						// Remove the intentionally malformed empty-scope row for List (List parses all rows).
						db.policiesByTenant["tnt_1"] = db.policiesByTenant["tnt_1"][:5]
						st, base := mode.make(db)
						svc := NewLifecyclePolicyService(st, nil, nil)

						got, err := svc.List(adminCtx, level)
						if err != nil {
							t.Fatalf("List(%q): %v", level, err)
						}

						refDB := makeLifecyclePolicyServiceFixture(t)
						refDB.policiesByTenant["tnt_1"] = refDB.policiesByTenant["tnt_1"][:5]
						refSt := &lifecycleBatchFallbackStore{lifecycleBatchBaseStore: lifecycleBatchBaseStore{db: refDB}}
						want, err := legacySequentialList(adminCtx, NewLifecyclePolicyService(refSt, nil, nil), level)
						if err != nil {
							t.Fatalf("legacySequentialList(%q): %v", level, err)
						}
						if !reflect.DeepEqual(got, want) {
							t.Fatalf("List(%q) mismatch vs legacy:\n got=%+v\nwant=%+v", level, got, want)
						}

						wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true}
						if mode.batch {
							if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 || base.rtts.Load() != 1 {
								t.Fatalf("batch=%d withScope=%d rtts=%d, want 1/0/1",
									base.batchCalls.Load(), base.withScopeCalls.Load(), base.rtts.Load())
							}
							if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
								t.Fatalf("batchScopes=%+v, want [%+v]", base.batchScopes, wantScope)
							}
						} else {
							if base.withScopeCalls.Load() != 1 || base.rtts.Load() != 3 {
								t.Fatalf("withScope=%d rtts=%d, want 1/3", base.withScopeCalls.Load(), base.rtts.Load())
							}
							if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
								t.Fatalf("withScopeScopes=%+v, want [%+v]", base.withScopeScopes, wantScope)
							}
						}
						results = append(results, got)
					})
				}
				if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
					t.Fatalf("batch vs fallback mismatch:\n batch=%+v\nfallback=%+v", results[0], results[1])
				}
			})
		}
	})

	t.Run("EmptyReturnsNilSlice", func(t *testing.T) {
		var results [][]LifecyclePolicyView
		for _, mode := range lifecycleStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeLifecyclePolicyServiceFixture(t)
				db.policiesByTenant["tnt_1"] = nil
				st, _ := mode.make(db)
				got, err := NewLifecyclePolicyService(st, nil, nil).List(adminCtx, "")
				if err != nil {
					t.Fatalf("List empty: %v", err)
				}
				if got != nil {
					t.Fatalf("expected nil slice for empty policies, got %#v", got)
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback empty mismatch: %#v vs %#v", results[0], results[1])
		}
	})

	t.Run("UnauthorizedSkipsDB", func(t *testing.T) {
		var errMsgs []string
		for _, mode := range lifecycleStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeLifecyclePolicyServiceFixture(t)
				st, base := mode.make(db)
				_, err := NewLifecyclePolicyService(st, nil, nil).List(memberCtx, "")
				if errs.From(err).Code != errs.CodePermissionDenied {
					t.Fatalf("expected PermissionDenied, got %v", err)
				}
				if db.queries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
					t.Fatalf("expected 0 DB calls on pre-DB auth failure, got queries=%d batch=%d withScope=%d",
						db.queries.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
				}
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("error mismatch: %q vs %q", errMsgs[0], errMsgs[1])
		}
	})

	t.Run("DBErrorPropagates", func(t *testing.T) {
		errBoom := errors.New("list policies db boom")
		var errMsgs []string
		for _, mode := range lifecycleStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeLifecyclePolicyServiceFixture(t)
				db.listPoliciesErr = errBoom
				st, _ := mode.make(db)
				_, err := NewLifecyclePolicyService(st, nil, nil).List(adminCtx, "")
				if !errors.Is(err, errBoom) {
					t.Fatalf("expected %v, got %v", errBoom, err)
				}
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("error mismatch: %q vs %q", errMsgs[0], errMsgs[1])
		}
	})
}

func TestLifecyclePolicyGetAllLevelsBatchParity(t *testing.T) {
	adminCtx := lifecyclePolicyCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
	ownerCtx := lifecyclePolicyCtx("tnt_1", "usr_owner", authz.Member, false)
	otherCtx := lifecyclePolicyCtx("tnt_1", "usr_other", authz.Member, false)

	cases := []struct {
		name           string
		ctx            context.Context
		level          domain.PolicyLevel
		scopeID        string
		mutateDB       func(db *lifecycleBatchFakeDB)
		wantBatchCalls int64
		wantBatchRTTs  int64
		wantQueries    int64
		wantRoleCalls  int64
		wantEmpty      bool
	}{
		{
			name: "Tenant_Found", ctx: adminCtx, level: domain.PolicyTenant, scopeID: "tnt_1",
			wantBatchCalls: 1, wantBatchRTTs: 1, wantQueries: 1,
		},
		{
			name: "Tenant_EmptyView", ctx: lifecyclePolicyCtx("tnt_empty", "usr_admin", authz.TenantAdmin, false),
			level: domain.PolicyTenant, scopeID: "tnt_empty",
			wantBatchCalls: 1, wantBatchRTTs: 1, wantQueries: 1, wantEmpty: true,
		},
		{
			name: "Target_Found", ctx: adminCtx, level: domain.PolicyTarget, scopeID: "tgt_1",
			wantBatchCalls: 1, wantBatchRTTs: 1, wantQueries: 2,
		},
		{
			name: "Target_EmptyView", ctx: adminCtx, level: domain.PolicyTarget, scopeID: "tgt_nopol",
			wantBatchCalls: 1, wantBatchRTTs: 1, wantQueries: 2, wantEmpty: true,
		},
		{
			name: "InstanceClass_Found", ctx: adminCtx, level: domain.PolicyInstanceClass, scopeID: "cls_gpu",
			wantBatchCalls: 1, wantBatchRTTs: 1, wantQueries: 2,
		},
		{
			name: "InstanceClass_EmptyView", ctx: adminCtx, level: domain.PolicyInstanceClass, scopeID: "cls_std",
			wantBatchCalls: 1, wantBatchRTTs: 1, wantQueries: 2, wantEmpty: true,
		},
		{
			name: "Project_Member_Found", ctx: ownerCtx, level: domain.PolicyProject, scopeID: "prj_alpha",
			wantBatchCalls: 1, wantBatchRTTs: 1, wantQueries: 4, wantRoleCalls: 2,
		},
		{
			name: "Project_Admin_EmptyView", ctx: adminCtx, level: domain.PolicyProject, scopeID: "prj_empty",
			wantBatchCalls: 1, wantBatchRTTs: 1, wantQueries: 4, wantRoleCalls: 2, wantEmpty: true,
		},
		{
			name: "Project_Member_SecondRoleErrNoRowsContinues", ctx: ownerCtx, level: domain.PolicyProject, scopeID: "prj_alpha",
			mutateDB:       func(db *lifecycleBatchFakeDB) { db.getProjectRoleErrAt = map[int64]error{2: pgx.ErrNoRows} },
			wantBatchCalls: 1, wantBatchRTTs: 1, wantQueries: 4, wantRoleCalls: 2,
		},
		{
			name: "Project_Admin_SecondRoleErrNoRowsContinues", ctx: adminCtx, level: domain.PolicyProject, scopeID: "prj_alpha",
			mutateDB:       func(db *lifecycleBatchFakeDB) { db.getProjectRoleErrAt = map[int64]error{2: pgx.ErrNoRows} },
			wantBatchCalls: 1, wantBatchRTTs: 1, wantQueries: 4, wantRoleCalls: 2,
		},
		{
			name: "Instance_Owner_Found", ctx: ownerCtx, level: domain.PolicyInstance, scopeID: "ins_override",
			wantBatchCalls: 2, wantBatchRTTs: 2, wantQueries: 4, wantRoleCalls: 1,
		},
		{
			name: "Instance_Owner_EmptyView", ctx: ownerCtx, level: domain.PolicyInstance, scopeID: "ins_no_override",
			wantBatchCalls: 2, wantBatchRTTs: 2, wantQueries: 4, wantRoleCalls: 1, wantEmpty: true,
		},
		{
			name: "Instance_MissingClassAllowed", ctx: ownerCtx, level: domain.PolicyInstance, scopeID: "ins_missing_class",
			wantBatchCalls: 2, wantBatchRTTs: 2, wantQueries: 4, wantRoleCalls: 1, wantEmpty: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var results []*LifecyclePolicyView
			for _, mode := range lifecycleStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := makeLifecyclePolicyServiceFixture(t)
					if tc.mutateDB != nil {
						tc.mutateDB(db)
					}
					st, base := mode.make(db)
					svc := NewLifecyclePolicyService(st, nil, nil)

					got, err := svc.Get(tc.ctx, tc.level, tc.scopeID)
					if err != nil {
						t.Fatalf("Get(%s, %s): %v", tc.level, tc.scopeID, err)
					}

					refDB := makeLifecyclePolicyServiceFixture(t)
					if tc.mutateDB != nil {
						tc.mutateDB(refDB)
					}
					refSt := &lifecycleBatchFallbackStore{lifecycleBatchBaseStore: lifecycleBatchBaseStore{db: refDB}}
					want, err := legacySequentialGet(tc.ctx, NewLifecyclePolicyService(refSt, nil, nil), tc.level, tc.scopeID)
					if err != nil {
						t.Fatalf("legacySequentialGet(%s, %s): %v", tc.level, tc.scopeID, err)
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("Get(%s, %s) mismatch vs legacy:\n got=%+v\nwant=%+v", tc.level, tc.scopeID, got, want)
					}
					if tc.wantEmpty && (got.ID != "" || got.Level != string(tc.level) || got.ScopeID != tc.scopeID) {
						t.Fatalf("expected empty view with level+scopeID, got %+v", got)
					}
					if db.queries.Load() != tc.wantQueries {
						t.Fatalf("queries=%d, want %d", db.queries.Load(), tc.wantQueries)
					}
					if db.getProjectRoleCalls.Load() != tc.wantRoleCalls {
						t.Fatalf("getProjectRoleCalls=%d, want %d", db.getProjectRoleCalls.Load(), tc.wantRoleCalls)
					}
					if mode.batch {
						if base.batchCalls.Load() != tc.wantBatchCalls || base.rtts.Load() != tc.wantBatchRTTs || base.withScopeCalls.Load() != 0 {
							t.Fatalf("batch=%d rtts=%d withScope=%d, want %d/%d/0",
								base.batchCalls.Load(), base.rtts.Load(), base.withScopeCalls.Load(), tc.wantBatchCalls, tc.wantBatchRTTs)
						}
						for _, sc := range base.batchScopes {
							if !sc.ReadOnly {
								t.Fatalf("expected ReadOnly=true scope, got %+v", sc)
							}
						}
					}
					results = append(results, got)
				})
			}
			if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
				t.Fatalf("batch vs fallback mismatch:\n batch=%+v\nfallback=%+v", results[0], results[1])
			}
		})
	}

	errBoomRole := errors.New("project role db boom")
	errBoomRole2 := errors.New("second project role db boom")
	errBoomClass := errors.New("instance class db boom")
	errBoomPolicy := errors.New("policy db boom")

	errCases := []struct {
		name     string
		ctx      context.Context
		level    domain.PolicyLevel
		scopeID  string
		mutateDB func(db *lifecycleBatchFakeDB)
		wantCode errs.Code
		wantErr  error
		wantZero bool
	}{
		{
			name: "Tenant_ScopeMismatchPrecedesManageAuth", ctx: otherCtx,
			level: domain.PolicyTenant, scopeID: "tnt_other",
			wantCode: errs.CodeNotFound, wantZero: true,
		},
		{
			name: "Tenant_NonAdminDenied", ctx: otherCtx,
			level: domain.PolicyTenant, scopeID: "tnt_1",
			wantCode: errs.CodePermissionDenied, wantZero: true,
		},
		{
			name: "Target_NonAdminDenied", ctx: ownerCtx,
			level: domain.PolicyTarget, scopeID: "tgt_1",
			wantCode: errs.CodePermissionDenied, wantZero: true,
		},
		{
			name: "Target_MissingEntityPrecedesPolicyError", ctx: adminCtx,
			level: domain.PolicyTarget, scopeID: "tgt_missing",
			mutateDB: func(db *lifecycleBatchFakeDB) { db.getPolicyErr = errBoomPolicy },
			wantCode: errs.CodeNotFound,
		},
		{
			name: "InstanceClass_MissingEntity", ctx: adminCtx,
			level: domain.PolicyInstanceClass, scopeID: "cls_missing",
			wantCode: errs.CodeNotFound,
		},
		{
			name: "Project_MissingProject", ctx: adminCtx,
			level: domain.PolicyProject, scopeID: "prj_missing",
			wantCode: errs.CodeNotFound,
		},
		{
			name: "Project_NonMemberNotFound", ctx: otherCtx,
			level: domain.PolicyProject, scopeID: "prj_alpha",
			wantCode: errs.CodeNotFound,
		},
		{
			name: "Project_AdminRoleDBErrorPropagates", ctx: adminCtx,
			level: domain.PolicyProject, scopeID: "prj_alpha",
			mutateDB: func(db *lifecycleBatchFakeDB) { db.getProjectRoleErr = errBoomRole },
			wantErr:  errBoomRole,
		},
		{
			name: "Project_Member_SecondRoleDBError", ctx: ownerCtx,
			level: domain.PolicyProject, scopeID: "prj_alpha",
			mutateDB: func(db *lifecycleBatchFakeDB) { db.getProjectRoleErrAt = map[int64]error{2: errBoomRole2} },
			wantErr:  errBoomRole2,
		},
		{
			name: "Project_Admin_SecondRoleDBError", ctx: adminCtx,
			level: domain.PolicyProject, scopeID: "prj_alpha",
			mutateDB: func(db *lifecycleBatchFakeDB) { db.getProjectRoleErrAt = map[int64]error{2: errBoomRole2} },
			wantErr:  errBoomRole2,
		},
		{
			name: "Project_Member_SecondRoleDBErrorWinsOverPolicyError", ctx: ownerCtx,
			level: domain.PolicyProject, scopeID: "prj_alpha",
			mutateDB: func(db *lifecycleBatchFakeDB) {
				db.getProjectRoleErrAt = map[int64]error{2: errBoomRole2}
				db.getPolicyErr = errBoomPolicy
			},
			wantErr: errBoomRole2,
		},
		{
			name: "Project_Admin_SecondRoleDBErrorWinsOverPolicyError", ctx: adminCtx,
			level: domain.PolicyProject, scopeID: "prj_alpha",
			mutateDB: func(db *lifecycleBatchFakeDB) {
				db.getProjectRoleErrAt = map[int64]error{2: errBoomRole2}
				db.getPolicyErr = errBoomPolicy
			},
			wantErr: errBoomRole2,
		},
		{
			name: "Instance_MissingSkipsStage2", ctx: adminCtx,
			level: domain.PolicyInstance, scopeID: "ins_missing",
			wantCode: errs.CodeNotFound,
		},
		{
			name: "Instance_NonOwnerNotFound", ctx: otherCtx,
			level: domain.PolicyInstance, scopeID: "ins_override",
			wantCode: errs.CodeNotFound,
		},
		{
			name: "Instance_AdminRoleDBErrorPropagates", ctx: adminCtx,
			level: domain.PolicyInstance, scopeID: "ins_override",
			mutateDB: func(db *lifecycleBatchFakeDB) { db.getProjectRoleErr = errBoomRole },
			wantErr:  errBoomRole,
		},
		{
			name: "Instance_ClassLookupDBErrorPropagates", ctx: ownerCtx,
			level: domain.PolicyInstance, scopeID: "ins_override",
			mutateDB: func(db *lifecycleBatchFakeDB) { db.getClassByKeyErr = errBoomClass },
			wantErr:  errBoomClass,
		},
		{
			name: "UnknownLevel_InvalidArgument", ctx: adminCtx,
			level: domain.PolicyLevel("bogus"), scopeID: "x",
			wantCode: errs.CodeInvalidArgument, wantZero: true,
		},
	}

	for _, tc := range errCases {
		t.Run("Error/"+tc.name, func(t *testing.T) {
			var errMsgs []string
			for _, mode := range lifecycleStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := makeLifecyclePolicyServiceFixture(t)
					if tc.mutateDB != nil {
						tc.mutateDB(db)
					}
					st, base := mode.make(db)
					_, err := NewLifecyclePolicyService(st, nil, nil).Get(tc.ctx, tc.level, tc.scopeID)
					if err == nil {
						t.Fatalf("expected error, got nil")
					}
					if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
						t.Fatalf("code=%q, want %q (err=%v)", errs.From(err).Code, tc.wantCode, err)
					}
					if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
						t.Fatalf("expected error wrapping %v, got %v", tc.wantErr, err)
					}
					if tc.wantZero && (db.queries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0) {
						t.Fatalf("expected 0 DB calls, got queries=%d batch=%d withScope=%d",
							db.queries.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
					}
					if tc.name == "Instance_MissingSkipsStage2" && mode.batch && base.batchCalls.Load() != 1 {
						t.Fatalf("missing instance should stop after Stage 1 (1 batch call), got %d", base.batchCalls.Load())
					}

					refDB := makeLifecyclePolicyServiceFixture(t)
					if tc.mutateDB != nil {
						tc.mutateDB(refDB)
					}
					refSt := &lifecycleBatchFallbackStore{lifecycleBatchBaseStore: lifecycleBatchBaseStore{db: refDB}}
					_, wantErr := legacySequentialGet(tc.ctx, NewLifecyclePolicyService(refSt, nil, nil), tc.level, tc.scopeID)
					if wantErr == nil || err.Error() != wantErr.Error() {
						t.Fatalf("error mismatch vs legacy:\n got=%v\nwant=%v", err, wantErr)
					}
					errMsgs = append(errMsgs, err.Error())
				})
			}
			if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
				t.Fatalf("batch vs fallback error mismatch: %q vs %q", errMsgs[0], errMsgs[1])
			}
		})
	}
}

func TestLifecyclePolicyEffectiveInstanceBatchParity(t *testing.T) {
	ownerCtx := lifecyclePolicyCtx("tnt_1", "usr_owner", authz.Member, false)
	adminCtx := lifecyclePolicyCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	t.Run("WithInstanceLayer", func(t *testing.T) {
		var results []*EffectiveLifecycle
		for _, mode := range lifecycleStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeLifecyclePolicyServiceFixture(t)
				st, base := mode.make(db)
				svc := NewLifecyclePolicyService(st, nil, nil)

				got, err := svc.Effective(ownerCtx, "ins_override", "", "", "")
				if err != nil {
					t.Fatalf("Effective(ins_override): %v", err)
				}

				refDB := makeLifecyclePolicyServiceFixture(t)
				refSt := &lifecycleBatchFallbackStore{lifecycleBatchBaseStore: lifecycleBatchBaseStore{db: refDB}}
				want, err := legacySequentialEffective(ownerCtx, NewLifecyclePolicyService(refSt, nil, nil), "ins_override", "", "", "")
				if err != nil {
					t.Fatalf("legacySequentialEffective: %v", err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("Effective(ins_override) mismatch vs legacy:\n got=%+v\nwant=%+v", got, want)
				}
				// Full includes instance override (30); upper stops before instance (class=40).
				if got.Values.IdleTimeoutMinutes != 30 || got.MemberMaxMinutes != 40 || !got.MemberAdjustable || got.HibernateAt == nil {
					t.Fatalf("unexpected effective values: %+v", got)
				}
				if db.listLayersCalls.Load() != 1 {
					t.Fatalf("ListLifecyclePolicyLayers calls=%d, want 1 (duplicate eliminated)", db.listLayersCalls.Load())
				}
				if db.queries.Load() != 4 {
					t.Fatalf("queries=%d, want 4", db.queries.Load())
				}
				if mode.batch {
					if base.batchCalls.Load() != 3 || base.rtts.Load() != 3 || base.withScopeCalls.Load() != 0 {
						t.Fatalf("batch=%d rtts=%d withScope=%d, want 3/3/0",
							base.batchCalls.Load(), base.rtts.Load(), base.withScopeCalls.Load())
					}
					if !reflect.DeepEqual(base.batchStepCounts, []int{1, 2, 1}) {
						t.Fatalf("batchStepCounts=%v, want [1 2 1]", base.batchStepCounts)
					}
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch:\n batch=%+v\nfallback=%+v", results[0], results[1])
		}
	})

	t.Run("WithoutInstanceLayer_UpperDoesNotDropLastLayer", func(t *testing.T) {
		var results []*EffectiveLifecycle
		for _, mode := range lifecycleStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeLifecyclePolicyServiceFixture(t)
				// Class layer sets IdleTimeoutMinutes=35 and MemberAdjustable=false; NO PolicyInstance row for ins_no_override!
				db.policiesByTenant["tnt_1"][3].Settings = mustLifecycleJSON(t, domain.LifecycleSettings{
					IdleTimeoutMinutes: int64Ptr(35),
					MemberAdjustable:   boolPtr(false),
					ReclaimAfterDays:   int64Ptr(7),
				})
				st, base := mode.make(db)
				svc := NewLifecyclePolicyService(st, nil, nil)

				got, err := svc.Effective(ownerCtx, "ins_no_override", "", "", "")
				if err != nil {
					t.Fatalf("Effective(ins_no_override): %v", err)
				}

				refDB := makeLifecyclePolicyServiceFixture(t)
				refDB.policiesByTenant["tnt_1"][3].Settings = db.policiesByTenant["tnt_1"][3].Settings
				refSt := &lifecycleBatchFallbackStore{lifecycleBatchBaseStore: lifecycleBatchBaseStore{db: refDB}}
				want, err := legacySequentialEffective(ownerCtx, NewLifecyclePolicyService(refSt, nil, nil), "ins_no_override", "", "", "")
				if err != nil {
					t.Fatalf("legacySequentialEffective: %v", err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("Effective(ins_no_override) mismatch vs legacy:\n got=%+v\nwant=%+v", got, want)
				}
				// If upper naively sliced off the last layer (class), MemberMaxMinutes would be 45 & MemberAdjustable true!
				if got.Values.IdleTimeoutMinutes != 35 || got.MemberMaxMinutes != 35 || got.MemberAdjustable {
					t.Fatalf("upper layer must include class layer when instance layer is absent, got %+v", got)
				}
				if db.listLayersCalls.Load() != 1 {
					t.Fatalf("ListLifecyclePolicyLayers calls=%d, want 1", db.listLayersCalls.Load())
				}
				if mode.batch && (base.batchCalls.Load() != 3 || base.rtts.Load() != 3) {
					t.Fatalf("batch=%d rtts=%d, want 3/3", base.batchCalls.Load(), base.rtts.Load())
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch:\n batch=%+v\nfallback=%+v", results[0], results[1])
		}
	})

	t.Run("MissingClassAllowed", func(t *testing.T) {
		var results []*EffectiveLifecycle
		for _, mode := range lifecycleStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeLifecyclePolicyServiceFixture(t)
				st, base := mode.make(db)
				got, err := NewLifecyclePolicyService(st, nil, nil).Effective(ownerCtx, "ins_missing_class", "", "", "")
				if err != nil {
					t.Fatalf("Effective(ins_missing_class): %v", err)
				}
				refDB := makeLifecyclePolicyServiceFixture(t)
				refSt := &lifecycleBatchFallbackStore{lifecycleBatchBaseStore: lifecycleBatchBaseStore{db: refDB}}
				want, err := legacySequentialEffective(ownerCtx, NewLifecyclePolicyService(refSt, nil, nil), "ins_missing_class", "", "", "")
				if err != nil {
					t.Fatalf("legacySequentialEffective: %v", err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("mismatch vs legacy:\n got=%+v\nwant=%+v", got, want)
				}
				// Skips class layer (40), retains project layer (45).
				if got.Values.IdleTimeoutMinutes != 45 || got.MemberMaxMinutes != 45 {
					t.Fatalf("unexpected effective policy with missing class: %+v", got)
				}
				if mode.batch && base.rtts.Load() != 3 {
					t.Fatalf("rtts=%d, want 3", base.rtts.Load())
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch:\n batch=%+v\nfallback=%+v", results[0], results[1])
		}
	})

	t.Run("EmptyInstanceClassSkipsClassLookup", func(t *testing.T) {
		var results []*EffectiveLifecycle
		for _, mode := range lifecycleStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeLifecyclePolicyServiceFixture(t)
				st, base := mode.make(db)
				got, err := NewLifecyclePolicyService(st, nil, nil).Effective(ownerCtx, "ins_empty_class", "", "", "")
				if err != nil {
					t.Fatalf("Effective(ins_empty_class): %v", err)
				}
				if db.getClassByKeyCalls.Load() != 0 {
					t.Fatalf("expected 0 GetInstanceClassByKey calls for empty class, got %d", db.getClassByKeyCalls.Load())
				}
				if mode.batch && !reflect.DeepEqual(base.batchStepCounts, []int{1, 1, 1}) {
					t.Fatalf("batchStepCounts=%v, want [1 1 1]", base.batchStepCounts)
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch:\n batch=%+v\nfallback=%+v", results[0], results[1])
		}
	})

	t.Run("AdminRoleDBErrorPrecedence", func(t *testing.T) {
		errRole := errors.New("role query failed")
		var errMsgs []string
		for _, mode := range lifecycleStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeLifecyclePolicyServiceFixture(t)
				db.getProjectRoleErr = errRole
				db.getClassByKeyErr = errors.New("class query should lose precedence")
				st, base := mode.make(db)
				_, err := NewLifecyclePolicyService(st, nil, nil).Effective(adminCtx, "ins_override", "", "", "")
				if !errors.Is(err, errRole) {
					t.Fatalf("expected admin GetProjectMemberRole DB error %v, got %v", errRole, err)
				}
				if db.listLayersCalls.Load() != 0 {
					t.Fatalf("Stage 3 ListLifecyclePolicyLayers must not run after Stage 2 failure, got %d", db.listLayersCalls.Load())
				}
				if mode.batch && base.batchCalls.Load() != 2 {
					t.Fatalf("batchCalls=%d, want 2", base.batchCalls.Load())
				}
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("batch vs fallback error mismatch: %q vs %q", errMsgs[0], errMsgs[1])
		}
	})

	t.Run("InvalidInstanceLayerJSONAndMissingArgs", func(t *testing.T) {
		var errMsgs []string
		for _, mode := range lifecycleStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeLifecyclePolicyServiceFixture(t)
				db.policiesByTenant["tnt_1"][4].Settings = []byte(`{bad`)
				st, _ := mode.make(db)
				_, err := NewLifecyclePolicyService(st, nil, nil).Effective(ownerCtx, "ins_override", "", "", "")
				if err == nil || !strings.Contains(err.Error(), "policy lp_inst_override:") {
					t.Fatalf("expected parse error for lp_inst_override, got %v", err)
				}
				errMsgs = append(errMsgs, err.Error())

				db2 := makeLifecyclePolicyServiceFixture(t)
				st2, base2 := mode.make(db2)
				_, argErr := NewLifecyclePolicyService(st2, nil, nil).Effective(ownerCtx, "", "", "", "")
				if errs.From(argErr).Code != errs.CodeInvalidArgument || db2.queries.Load() != 0 || base2.batchCalls.Load() != 0 {
					t.Fatalf("expected pre-DB InvalidArgument with 0 queries, got err=%v queries=%d", argErr, db2.queries.Load())
				}
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("batch vs fallback error mismatch: %q vs %q", errMsgs[0], errMsgs[1])
		}
	})
}

func TestLifecyclePolicyEffectiveProjectBatchParity(t *testing.T) {
	ownerCtx := lifecyclePolicyCtx("tnt_1", "usr_owner", authz.Member, false)
	adminCtx := lifecyclePolicyCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
	otherCtx := lifecyclePolicyCtx("tnt_1", "usr_other", authz.Member, false)

	t.Run("WithTargetAndClass", func(t *testing.T) {
		var results []*EffectiveLifecycle
		for _, mode := range lifecycleStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeLifecyclePolicyServiceFixture(t)
				st, base := mode.make(db)
				svc := NewLifecyclePolicyService(st, nil, nil)

				got, err := svc.Effective(ownerCtx, "", "prj_alpha", "tgt_1", "gpu")
				if err != nil {
					t.Fatalf("Effective(project): %v", err)
				}

				refDB := makeLifecyclePolicyServiceFixture(t)
				refSt := &lifecycleBatchFallbackStore{lifecycleBatchBaseStore: lifecycleBatchBaseStore{db: refDB}}
				want, err := legacySequentialEffective(ownerCtx, NewLifecyclePolicyService(refSt, nil, nil), "", "prj_alpha", "tgt_1", "gpu")
				if err != nil {
					t.Fatalf("legacySequentialEffective: %v", err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("Effective(project) mismatch vs legacy:\n got=%+v\nwant=%+v", got, want)
				}
				if got.Values.IdleTimeoutMinutes != 40 || got.MemberMaxMinutes != 40 || got.Values.SnapshotIntervalHours != 6 || got.HibernateAt != nil {
					t.Fatalf("unexpected project effective policy: %+v", got)
				}
				if db.listVisibleTargetsCalls.Load() != 1 || db.getTargetCalls.Load() != 0 {
					t.Fatalf("must use ListVisibleTargets (not GetTarget): visible=%d getTarget=%d",
						db.listVisibleTargetsCalls.Load(), db.getTargetCalls.Load())
				}
				if db.listLayersCalls.Load() != 1 {
					t.Fatalf("ListLifecyclePolicyLayers calls=%d, want 1", db.listLayersCalls.Load())
				}
				if db.queries.Load() != 5 {
					t.Fatalf("queries=%d, want 5", db.queries.Load())
				}
				if mode.batch {
					if base.batchCalls.Load() != 2 || base.rtts.Load() != 2 || base.withScopeCalls.Load() != 0 {
						t.Fatalf("batch=%d rtts=%d withScope=%d, want 2/2/0",
							base.batchCalls.Load(), base.rtts.Load(), base.withScopeCalls.Load())
					}
					if !reflect.DeepEqual(base.batchStepCounts, []int{4, 1}) {
						t.Fatalf("batchStepCounts=%v, want [4 1]", base.batchStepCounts)
					}
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch:\n batch=%+v\nfallback=%+v", results[0], results[1])
		}
	})

	t.Run("ProjectErrors", func(t *testing.T) {
		errRole := errors.New("project role db boom")
		errCases := []struct {
			name      string
			ctx       context.Context
			projectID string
			targetID  string
			classKey  string
			mutateDB  func(db *lifecycleBatchFakeDB)
			wantCode  errs.Code
			wantErr   error
		}{
			{
				name: "HiddenTargetNotFound", ctx: ownerCtx,
				projectID: "prj_alpha", targetID: "tgt_hidden", classKey: "gpu",
				wantCode: errs.CodeNotFound,
			},
			{
				name: "MissingClassNotFound", ctx: ownerCtx,
				projectID: "prj_alpha", targetID: "tgt_1", classKey: "no_such_class",
				wantCode: errs.CodeNotFound,
			},
			{
				name: "MissingProjectNotFound", ctx: adminCtx,
				projectID: "prj_missing", targetID: "tgt_1", classKey: "gpu",
				wantCode: errs.CodeNotFound,
			},
			{
				name: "NonMemberNotFound", ctx: otherCtx,
				projectID: "prj_alpha", targetID: "tgt_1", classKey: "gpu",
				wantCode: errs.CodeNotFound,
			},
			{
				name: "AdminRoleDBErrorPropagates", ctx: adminCtx,
				projectID: "prj_alpha", targetID: "tgt_1", classKey: "gpu",
				mutateDB: func(db *lifecycleBatchFakeDB) { db.getProjectRoleErr = errRole },
				wantErr:  errRole,
			},
		}
		for _, tc := range errCases {
			t.Run(tc.name, func(t *testing.T) {
				var errMsgs []string
				for _, mode := range lifecycleStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := makeLifecyclePolicyServiceFixture(t)
						if tc.mutateDB != nil {
							tc.mutateDB(db)
						}
						st, base := mode.make(db)
						_, err := NewLifecyclePolicyService(st, nil, nil).Effective(tc.ctx, "", tc.projectID, tc.targetID, tc.classKey)
						if err == nil {
							t.Fatalf("expected error, got nil")
						}
						if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
							t.Fatalf("code=%q, want %q (err=%v)", errs.From(err).Code, tc.wantCode, err)
						}
						if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
							t.Fatalf("expected %v, got %v", tc.wantErr, err)
						}
						if db.listLayersCalls.Load() != 0 {
							t.Fatalf("Stage 2 must not run on Stage 1 error, got listLayersCalls=%d", db.listLayersCalls.Load())
						}
						if mode.batch && base.batchCalls.Load() != 1 {
							t.Fatalf("batchCalls=%d, want 1", base.batchCalls.Load())
						}
						errMsgs = append(errMsgs, err.Error())
					})
				}
				if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
					t.Fatalf("batch vs fallback error mismatch: %q vs %q", errMsgs[0], errMsgs[1])
				}
			})
		}
	})
}

func TestLifecyclePolicyDirectAndHibernateGraceBatchParity(t *testing.T) {
	cases := []struct {
		name           string
		inst           sqlc.AgentInstance
		wantBatchCalls int64
		wantBatchRTTs  int64
		wantClassCalls int64
		wantGrace      time.Duration
	}{
		{
			name: "WithClass",
			inst: sqlc.AgentInstance{
				ID: "ins_override", TenantID: "tnt_1", ProjectID: "prj_alpha",
				TargetID: text("tgt_1"), InstanceClass: "gpu",
			},
			wantBatchCalls: 2, wantBatchRTTs: 2, wantClassCalls: 1, wantGrace: 45 * time.Second,
		},
		{
			name: "WithoutClass_SingleRTT",
			inst: sqlc.AgentInstance{
				ID: "ins_override", TenantID: "tnt_1", ProjectID: "prj_alpha",
				TargetID: text("tgt_1"), InstanceClass: "",
			},
			wantBatchCalls: 1, wantBatchRTTs: 1, wantClassCalls: 0, wantGrace: 120 * time.Second,
		},
		{
			name: "MissingClassAllowed",
			inst: sqlc.AgentInstance{
				ID: "ins_override", TenantID: "tnt_1", ProjectID: "prj_alpha",
				TargetID: text("tgt_1"), InstanceClass: "missing_cls",
			},
			wantBatchCalls: 2, wantBatchRTTs: 2, wantClassCalls: 1, wantGrace: 120 * time.Second,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var results []domain.Lifecycle
			for _, mode := range lifecycleStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := makeLifecyclePolicyServiceFixture(t)
					st, base := mode.make(db)
					svc := NewLifecyclePolicyService(st, nil, nil)

					got, err := svc.LifecyclePolicy(t.Context(), tc.inst)
					if err != nil {
						t.Fatalf("LifecyclePolicy: %v", err)
					}

					refDB := makeLifecyclePolicyServiceFixture(t)
					refSt := &lifecycleBatchFallbackStore{lifecycleBatchBaseStore: lifecycleBatchBaseStore{db: refDB}}
					want, err := legacySequentialLifecyclePolicy(t.Context(), NewLifecyclePolicyService(refSt, nil, nil), tc.inst)
					if err != nil {
						t.Fatalf("legacySequentialLifecyclePolicy: %v", err)
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("LifecyclePolicy mismatch vs legacy:\n got=%+v\nwant=%+v", got, want)
					}
					if db.getInstanceCalls.Load() != 0 {
						t.Fatalf("LifecyclePolicy must keep caller-provided inst verbatim, got GetInstance calls=%d", db.getInstanceCalls.Load())
					}
					if db.getClassByKeyCalls.Load() != tc.wantClassCalls {
						t.Fatalf("getClassByKeyCalls=%d, want %d", db.getClassByKeyCalls.Load(), tc.wantClassCalls)
					}
					if db.listLayersCalls.Load() != 1 {
						t.Fatalf("listLayersCalls=%d, want 1", db.listLayersCalls.Load())
					}
					wantScope := store.Scope{TenantID: tc.inst.TenantID, ReadOnly: true}
					if mode.batch {
						if base.batchCalls.Load() != tc.wantBatchCalls || base.rtts.Load() != tc.wantBatchRTTs || base.withScopeCalls.Load() != 0 {
							t.Fatalf("batch=%d rtts=%d withScope=%d, want %d/%d/0",
								base.batchCalls.Load(), base.rtts.Load(), base.withScopeCalls.Load(), tc.wantBatchCalls, tc.wantBatchRTTs)
						}
						for _, sc := range base.batchScopes {
							if sc != wantScope {
								t.Fatalf("batchScope=%+v, want %+v", sc, wantScope)
							}
						}
					}

					grace, err := svc.HibernateGrace(t.Context(), tc.inst)
					if err != nil {
						t.Fatalf("HibernateGrace: %v", err)
					}
					if grace != tc.wantGrace {
						t.Fatalf("HibernateGrace=%v, want %v", grace, tc.wantGrace)
					}
					results = append(results, got)
				})
			}
			if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
				t.Fatalf("batch vs fallback mismatch:\n batch=%+v\nfallback=%+v", results[0], results[1])
			}
		})
	}

	t.Run("ClassDBErrorStopsBeforeStage2", func(t *testing.T) {
		errClass := errors.New("class lookup boom")
		var errMsgs []string
		for _, mode := range lifecycleStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeLifecyclePolicyServiceFixture(t)
				db.getClassByKeyErr = errClass
				st, base := mode.make(db)
				inst := sqlc.AgentInstance{ID: "ins_override", TenantID: "tnt_1", ProjectID: "prj_alpha", InstanceClass: "gpu"}
				_, err := NewLifecyclePolicyService(st, nil, nil).LifecyclePolicy(t.Context(), inst)
				if !errors.Is(err, errClass) {
					t.Fatalf("expected %v, got %v", errClass, err)
				}
				if db.listLayersCalls.Load() != 0 {
					t.Fatalf("Stage 2 must not run on Stage 1 error, got %d", db.listLayersCalls.Load())
				}
				if mode.batch && base.batchCalls.Load() != 1 {
					t.Fatalf("batchCalls=%d, want 1", base.batchCalls.Load())
				}
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("batch vs fallback error mismatch: %q vs %q", errMsgs[0], errMsgs[1])
		}
	})
}

func TestLifecyclePolicyWriteScopeNotReadOnly(t *testing.T) {
	db := makeLifecyclePolicyServiceFixture(t)
	st := &lifecycleBatchStore{lifecycleBatchBaseStore: lifecycleBatchBaseStore{db: db}}
	svc := NewLifecyclePolicyService(st, nil, nil)
	ctx := lifecyclePolicyCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	if err := svc.scoped(ctx, func(_ *sqlc.Queries, _ policyScope) error { return nil }); err != nil {
		t.Fatalf("scoped: %v", err)
	}
	if len(st.withScopeScopes) != 1 || st.withScopeScopes[0].ReadOnly {
		t.Fatalf("s.scoped must remain ReadOnly:false for writes, got %+v", st.withScopeScopes)
	}
}

func BenchmarkLifecyclePolicy(b *testing.B) {
	const rttDelay = 5 * time.Millisecond
	baseFixture := makeLifecyclePolicyServiceFixture(b)
	// Strip intentionally invalid empty-scope row so List benchmark parses all rows identically.
	listFixture := cloneLifecycleFixture(baseFixture)
	listFixture.policiesByTenant["tnt_1"] = listFixture.policiesByTenant["tnt_1"][:5]

	adminCtx := lifecyclePolicyCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
	ownerCtx := lifecyclePolicyCtx("tnt_1", "usr_owner", authz.Member, false)
	instWithClass := baseFixture.instancesByTen["tnt_1"][0]

	runBench := func(
		b *testing.B,
		name string,
		fixture *lifecycleBatchFakeDB,
		beforeName string,
		beforeFn func(svc *LifecyclePolicyService) error,
		afterName string,
		afterFn func(svc *LifecyclePolicyService) error,
	) {
		b.Run(name, func(b *testing.B) {
			b.Run(beforeName, func(b *testing.B) {
				db := cloneLifecycleFixture(fixture)
				st := &lifecycleBatchFallbackStore{
					lifecycleBatchBaseStore: lifecycleBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
				}
				svc := NewLifecyclePolicyService(st, nil, nil)
				b.ResetTimer()
				for range b.N {
					if err := beforeFn(svc); err != nil {
						b.Fatalf("%s: %v", beforeName, err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
				b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
				b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
			})

			b.Run(afterName, func(b *testing.B) {
				db := cloneLifecycleFixture(fixture)
				st := &lifecycleBatchStore{
					lifecycleBatchBaseStore: lifecycleBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
				}
				svc := NewLifecyclePolicyService(st, nil, nil)
				b.ResetTimer()
				for range b.N {
					if err := afterFn(svc); err != nil {
						b.Fatalf("%s: %v", afterName, err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
				b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
				b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
			})
		})
	}

	runBench(b, "Effective_InstanceID_5msRTT", baseFixture,
		"Before_WithScope_7RTTs_5Queries",
		func(svc *LifecyclePolicyService) error {
			_, err := legacySequentialEffective(ownerCtx, svc, "ins_override", "", "", "")
			return err
		},
		"After_WithScopeReadBatch_3RTTs_4Queries",
		func(svc *LifecyclePolicyService) error {
			_, err := svc.Effective(ownerCtx, "ins_override", "", "", "")
			return err
		},
	)

	runBench(b, "Effective_ProjectID_5msRTT", baseFixture,
		"Before_WithScope_8RTTs_6Queries",
		func(svc *LifecyclePolicyService) error {
			_, err := legacySequentialEffective(ownerCtx, svc, "", "prj_alpha", "tgt_1", "gpu")
			return err
		},
		"After_WithScopeReadBatch_2RTTs_5Queries",
		func(svc *LifecyclePolicyService) error {
			_, err := svc.Effective(ownerCtx, "", "prj_alpha", "tgt_1", "gpu")
			return err
		},
	)

	runBench(b, "Get_Project_5msRTT", baseFixture,
		"Before_WithScope_6RTTs_4Queries",
		func(svc *LifecyclePolicyService) error {
			_, err := legacySequentialGet(ownerCtx, svc, domain.PolicyProject, "prj_alpha")
			return err
		},
		"After_WithScopeReadBatch_1RTT_4Queries",
		func(svc *LifecyclePolicyService) error {
			_, err := svc.Get(ownerCtx, domain.PolicyProject, "prj_alpha")
			return err
		},
	)

	runBench(b, "List_5msRTT", listFixture,
		"Before_WithScope_3RTTs_1Query",
		func(svc *LifecyclePolicyService) error {
			_, err := legacySequentialList(adminCtx, svc, "")
			return err
		},
		"After_WithScopeReadBatch_1RTT_1Query",
		func(svc *LifecyclePolicyService) error {
			_, err := svc.List(adminCtx, "")
			return err
		},
	)

	runBench(b, "LifecyclePolicy_5msRTT", baseFixture,
		"Before_WithScope_4RTTs_2Queries",
		func(svc *LifecyclePolicyService) error {
			_, err := legacySequentialLifecyclePolicy(context.Background(), svc, instWithClass)
			return err
		},
		"After_WithScopeReadBatch_2RTTs_2Queries",
		func(svc *LifecyclePolicyService) error {
			_, err := svc.LifecyclePolicy(context.Background(), instWithClass)
			return err
		},
	)
}
