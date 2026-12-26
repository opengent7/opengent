package service

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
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

type lifecycleBatchFakeDB struct {
	mu sync.Mutex

	classesByTenant  map[string][]sqlc.InstanceClass
	policiesByTenant map[string][]sqlc.LifecyclePolicy

	listClassesErr  error
	listPoliciesErr error

	onListClasses  func(tenantID string)
	onListPolicies func(tenantID string, level pgtype.Text)

	queries           atomic.Int64
	listClassesCalls  atomic.Int64
	listPoliciesCalls atomic.Int64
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

	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (d *lifecycleBatchFakeDB) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	d.queries.Add(1)
	return errRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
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
