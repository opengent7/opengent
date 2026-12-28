package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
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
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errSnapSchedBatchQueued = errors.New("snapshot schedule test: query queued into batch")

type snapSchedCapturedQuery struct {
	sql  string
	args []any
}

type snapSchedCaptureDBTX struct {
	queries []snapSchedCapturedQuery
}

func (c *snapSchedCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, snapSchedCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errSnapSchedBatchQueued
}

func (c *snapSchedCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, snapSchedCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errSnapSchedBatchQueued
}

func (c *snapSchedCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, snapSchedCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return snapSchedCaptureRow{}
}

type snapSchedCaptureRow struct{}

func (snapSchedCaptureRow) Scan(_ ...any) error { return errSnapSchedBatchQueued }

type snapSchedReplayDBTX struct {
	db       *snapSchedFakeDB
	captured []snapSchedCapturedQuery
	used     int
}

func (r *snapSchedReplayDBTX) next() (snapSchedCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return snapSchedCapturedQuery{}, fmt.Errorf("snapshot schedule replay: consumed past %d captured queries", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *snapSchedReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.next()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *snapSchedReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.next()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *snapSchedReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.next()
	if err != nil {
		return errRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type snapSchedFakeDB struct {
	mu                    sync.Mutex
	instances             map[string]sqlc.AgentInstance
	classesByTenant       map[string][]sqlc.InstanceClass
	policiesByTenant      map[string][]sqlc.LifecyclePolicy
	schedSnapIDsByInst    map[string][]string
	latestSnapByInst      map[string]pgtype.Timestamptz
	latestSnapErrByInst   map[string]error
	getInstanceErr        error
	listPolicyLayersErr   error
	listSchedSnapIDsErr   error
	onQuery               func(query string)
	queries               atomic.Int64
	getInstanceCalls      atomic.Int64
	lockInstanceCalls     atomic.Int64
	listLayersByInstCalls atomic.Int64
	listSchedSnapIDsCalls atomic.Int64
	listExcessCalls       atomic.Int64
	latestSnapCalls       atomic.Int64
	getClassByKeyCalls    atomic.Int64
	listPolicyLayersCalls atomic.Int64
}

func (db *snapSchedFakeDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	db.queries.Add(1)
	if db.onQuery != nil {
		db.onQuery(query)
	}
	return pgconn.NewCommandTag("OK"), nil
}

func (db *snapSchedFakeDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	db.queries.Add(1)
	if db.onQuery != nil {
		db.onQuery(query)
	}
	switch {
	case strings.Contains(query, "ListInstanceClasses"):
		tid := args[0].(string)
		db.mu.Lock()
		rows := append([]sqlc.InstanceClass(nil), db.classesByTenant[tid]...)
		db.mu.Unlock()
		return &structRows[sqlc.InstanceClass]{rows: rows, idx: -1}, nil

	case strings.Contains(query, "ListLifecyclePolicies"):
		tid := args[0].(string)
		db.mu.Lock()
		rows := append([]sqlc.LifecyclePolicy(nil), db.policiesByTenant[tid]...)
		db.mu.Unlock()
		return &structRows[sqlc.LifecyclePolicy]{rows: rows, idx: -1}, nil

	case strings.Contains(query, "ListInstanceLifecyclePolicyLayersByInstanceID"):
		db.listLayersByInstCalls.Add(1)
		if db.listPolicyLayersErr != nil {
			return nil, db.listPolicyLayersErr
		}
		tid, instID := args[0].(string), args[1].(string)
		db.mu.Lock()
		inst, ok := db.instances[instID]
		classes := append([]sqlc.InstanceClass(nil), db.classesByTenant[tid]...)
		policies := append([]sqlc.LifecyclePolicy(nil), db.policiesByTenant[tid]...)
		db.mu.Unlock()
		if !ok || inst.TenantID != tid {
			return &structRows[sqlc.LifecyclePolicy]{idx: -1}, nil
		}
		classID := ""
		for _, cls := range classes {
			if cls.Key == inst.InstanceClass {
				classID = cls.ID
				break
			}
		}
		var matched []sqlc.LifecyclePolicy
		for _, p := range policies {
			switch domain.PolicyLevel(p.Level) {
			case domain.PolicyTenant:
				if p.ScopeID == tid {
					matched = append(matched, p)
				}
			case domain.PolicyProject:
				if p.ScopeID == inst.ProjectID {
					matched = append(matched, p)
				}
			case domain.PolicyTarget:
				if inst.TargetID.Valid && p.ScopeID == inst.TargetID.String {
					matched = append(matched, p)
				}
			case domain.PolicyInstanceClass:
				if classID != "" && p.ScopeID == classID {
					matched = append(matched, p)
				}
			case domain.PolicyInstance:
				if p.ScopeID == inst.ID {
					matched = append(matched, p)
				}
			}
		}
		return &structRows[sqlc.LifecyclePolicy]{rows: matched, idx: -1}, nil

	case strings.Contains(query, "ListLifecyclePolicyLayers"):
		db.listPolicyLayersCalls.Add(1)
		tid := args[0].(string)
		pid, targetID, classID, instID := args[1].(string), args[2].(string), args[3].(string), args[4].(string)
		db.mu.Lock()
		policies := append([]sqlc.LifecyclePolicy(nil), db.policiesByTenant[tid]...)
		db.mu.Unlock()
		var matched []sqlc.LifecyclePolicy
		for _, p := range policies {
			switch domain.PolicyLevel(p.Level) {
			case domain.PolicyTenant:
				if p.ScopeID == tid {
					matched = append(matched, p)
				}
			case domain.PolicyProject:
				if p.ScopeID == pid {
					matched = append(matched, p)
				}
			case domain.PolicyTarget:
				if p.ScopeID == targetID {
					matched = append(matched, p)
				}
			case domain.PolicyInstanceClass:
				if p.ScopeID == classID {
					matched = append(matched, p)
				}
			case domain.PolicyInstance:
				if p.ScopeID == instID {
					matched = append(matched, p)
				}
			}
		}
		return &structRows[sqlc.LifecyclePolicy]{rows: matched, idx: -1}, nil

	case strings.Contains(query, "ListAvailableScheduledSnapshotIDs"):
		db.listSchedSnapIDsCalls.Add(1)
		if db.listSchedSnapIDsErr != nil {
			return nil, db.listSchedSnapIDsErr
		}
		instID := args[1].(string)
		db.mu.Lock()
		ids := append([]string(nil), db.schedSnapIDsByInst[instID]...)
		db.mu.Unlock()
		return &stringRows{rows: ids, idx: -1}, nil

	case strings.Contains(query, "ListExcessScheduledSnapshots"):
		db.listExcessCalls.Add(1)
		tid, instID, keep := args[0].(string), args[1].(string), int(args[2].(int32))
		db.mu.Lock()
		ids := append([]string(nil), db.schedSnapIDsByInst[instID]...)
		db.mu.Unlock()
		var excess []sqlc.Snapshot
		if keep < len(ids) {
			for _, id := range ids[keep:] {
				excess = append(excess, sqlc.Snapshot{ID: id, TenantID: tid, InstanceID: instID})
			}
		}
		return &structRows[sqlc.Snapshot]{rows: excess, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", query)
	}
}

func (db *snapSchedFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	db.queries.Add(1)
	if db.onQuery != nil {
		db.onQuery(query)
	}
	switch {
	case strings.Contains(query, "-- name: GetInstance "):
		db.getInstanceCalls.Add(1)
		if db.getInstanceErr != nil {
			return errRow{err: db.getInstanceErr}
		}
		tid, id := args[0].(string), args[1].(string)
		db.mu.Lock()
		inst, ok := db.instances[id]
		db.mu.Unlock()
		if !ok || inst.TenantID != tid {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(inst, dest...) }}

	case strings.Contains(query, "-- name: LockInstance "):
		db.lockInstanceCalls.Add(1)
		tid, id := args[0].(string), args[1].(string)
		db.mu.Lock()
		inst, ok := db.instances[id]
		db.mu.Unlock()
		if !ok || inst.TenantID != tid {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(inst, dest...) }}

	case strings.Contains(query, "GetInstanceClassByKey"):
		db.getClassByKeyCalls.Add(1)
		tid, key := args[0].(string), args[1].(string)
		db.mu.Lock()
		classes := append([]sqlc.InstanceClass(nil), db.classesByTenant[tid]...)
		db.mu.Unlock()
		for _, cls := range classes {
			if cls.Key == key {
				return funcRow{scan: func(dest ...any) error { return scanStructFields(cls, dest...) }}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(query, "GetLatestSnapshotCompletedAt"):
		db.latestSnapCalls.Add(1)
		instID := args[1].(string)
		db.mu.Lock()
		err := db.latestSnapErrByInst[instID]
		ts := db.latestSnapByInst[instID]
		db.mu.Unlock()
		if err != nil {
			return errRow{err: err}
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*pgtype.Timestamptz) = ts
			return nil
		}}

	case strings.Contains(query, "GetTargetType"):
		return errRow{err: pgx.ErrNoRows}

	default:
		return errRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
	}
}

type snapSchedCountingDBTX struct {
	db     *snapSchedFakeDB
	addRTT func(int64)
}

func (c *snapSchedCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.addRTT(1)
	return c.db.Exec(ctx, sql, args...)
}

func (c *snapSchedCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.addRTT(1)
	return c.db.Query(ctx, sql, args...)
}

func (c *snapSchedCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.addRTT(1)
	return c.db.QueryRow(ctx, sql, args...)
}

type snapSchedBaseStore struct {
	Store
	db             *snapSchedFakeDB
	rttDelay       time.Duration
	skipHistory    bool
	rtts           atomic.Int64
	batchCalls     atomic.Int64
	withScopeCalls atomic.Int64
	rwTxCalls      atomic.Int64
	txCalls        atomic.Int64

	mu              sync.Mutex
	batchScopes     []store.Scope
	batchStepCounts []int
	withScopeScopes []store.Scope
	txScopes        []store.Scope
}

func (s *snapSchedBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 && n > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *snapSchedBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !scope.ReadOnly {
		s.rwTxCalls.Add(1)
	}
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&snapSchedCountingDBTX{db: s.db, addRTT: s.addRTT}))
	s.addRTT(1)
	return err
}

func (s *snapSchedBaseStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.txCalls.Add(1)
	if !scope.ReadOnly {
		s.rwTxCalls.Add(1)
	}
	if !s.skipHistory {
		s.mu.Lock()
		s.txScopes = append(s.txScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(2)
	err := fn(sqlc.New(&snapSchedCountingDBTX{db: s.db, addRTT: s.addRTT}), nil)
	s.addRTT(1)
	return err
}

type snapSchedFallbackStore struct {
	snapSchedBaseStore
}

type snapSchedBatchStore struct {
	snapSchedBaseStore
}

func (s *snapSchedBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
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

	capDB := &snapSchedCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errSnapSchedBatchQueued) {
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

	repDB := &snapSchedReplayDBTX{db: s.db, captured: capDB.queries}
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
	if repDB.used != totalQueued {
		return fmt.Errorf("store.WithScopeReadBatch: consumed %d queries on replay, want %d", repDB.used, totalQueued)
	}
	return nil
}

type snapRemoveRecorderStore struct {
	Store
	mu      sync.Mutex
	deleted []string
}

func (r *snapRemoveRecorderStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return fn(sqlc.New(r), nil)
}

func (r *snapRemoveRecorderStore) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (r *snapRemoveRecorderStore) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected query on snapRemoveRecorderStore")
}

func (r *snapRemoveRecorderStore) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	if strings.Contains(query, "GetSnapshotByID") {
		snapID := args[1].(string)
		r.mu.Lock()
		r.deleted = append(r.deleted, snapID)
		r.mu.Unlock()
		return errRow{err: pgx.ErrNoRows}
	}
	return errRow{err: fmt.Errorf("unexpected QueryRow on snapRemoveRecorderStore: %s", query)}
}

func (r *snapRemoveRecorderStore) snapshotDeleted() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.deleted...)
}

type snapSchedTestActivity struct {
	act   runtimeagent.Activity
	err   error
	calls atomic.Int64
}

func (a *snapSchedTestActivity) Activity(_ context.Context, _ sqlc.AgentInstance) (runtimeagent.Activity, error) {
	a.calls.Add(1)
	return a.act, a.err
}

type snapSchedTestDrainer struct {
	res          lifecycle.IdleDrainResult
	err          error
	acquireCalls atomic.Int64
	releaseCalls atomic.Int64
}

func (d *snapSchedTestDrainer) AcquireIdleDrain(_ context.Context, _ sqlc.AgentInstance) (lifecycle.IdleDrainResult, error) {
	d.acquireCalls.Add(1)
	return d.res, d.err
}

func (d *snapSchedTestDrainer) AcquireIdleRestartDrain(_ context.Context, _ sqlc.AgentInstance, _ string) (lifecycle.IdleDrainResult, error) {
	d.acquireCalls.Add(1)
	return d.res, d.err
}

func (d *snapSchedTestDrainer) ReleaseIdleDrain(_ context.Context, _ sqlc.AgentInstance, _, _, _ string, _ error) error {
	d.releaseCalls.Add(1)
	return nil
}

type snapSchedStoreMode struct {
	name  string
	batch bool
	make  func(db *snapSchedFakeDB) (Store, *snapSchedBaseStore)
}

func snapSchedStoreModes() []snapSchedStoreMode {
	return []snapSchedStoreMode{
		{
			name:  "WithScopeReadBatch",
			batch: true,
			make: func(db *snapSchedFakeDB) (Store, *snapSchedBaseStore) {
				st := &snapSchedBatchStore{snapSchedBaseStore: snapSchedBaseStore{db: db}}
				return st, &st.snapSchedBaseStore
			},
		},
		{
			name:  "FallbackWithScope",
			batch: false,
			make: func(db *snapSchedFakeDB) (Store, *snapSchedBaseStore) {
				st := &snapSchedFallbackStore{snapSchedBaseStore: snapSchedBaseStore{db: db}}
				return st, &st.snapSchedBaseStore
			},
		},
	}
}

func newTestSnapshotScheduleFixture(now time.Time, state domain.InstanceState, lastSnap *time.Time, lastActive *time.Time) (*snapSchedFakeDB, sqlc.AgentInstance) {
	inst := sqlc.AgentInstance{
		ID:            "ins_sched_1",
		TenantID:      "tnt_sched",
		ProjectID:     "prj_sched",
		TargetID:      pgtype.Text{String: "tgt_sched", Valid: true},
		InstanceClass: "standard",
		DataClass:     domain.DataClassDurable,
		State:         string(state),
		CreatedAt:     pgtype.Timestamptz{Time: now.Add(-72 * time.Hour), Valid: true},
	}
	if lastActive != nil {
		inst.LastActiveAt = pgtype.Timestamptz{Time: *lastActive, Valid: true}
	}
	var latest pgtype.Timestamptz
	if lastSnap != nil {
		latest = pgtype.Timestamptz{Time: *lastSnap, Valid: true}
	}
	db := &snapSchedFakeDB{
		instances: map[string]sqlc.AgentInstance{inst.ID: inst},
		classesByTenant: map[string][]sqlc.InstanceClass{
			inst.TenantID: {{ID: "cls_std", TenantID: inst.TenantID, Key: "standard"}},
		},
		policiesByTenant: map[string][]sqlc.LifecyclePolicy{
			inst.TenantID: {{
				ID:       "lp_tenant",
				TenantID: inst.TenantID,
				Level:    string(domain.PolicyTenant),
				ScopeID:  inst.TenantID,
				Settings: domain.LifecycleSettings{
					SnapshotIntervalHours: int64Ptr(24),
					SnapshotRetain:        int64Ptr(5),
				}.JSON(),
			}},
		},
		schedSnapIDsByInst: map[string][]string{
			inst.ID: {"snp_0", "snp_1"},
		},
		latestSnapByInst: map[string]pgtype.Timestamptz{
			inst.ID: latest,
		},
		latestSnapErrByInst: map[string]error{},
	}
	return db, inst
}

func TestSnapshotScheduleNonDueRunningEarlyExit(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	recentSnap := now.Add(-6 * time.Hour)
	recentActive := now.Add(-2 * time.Hour)

	for _, mode := range snapSchedStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db, inst := newTestSnapshotScheduleFixture(now, domain.StateRunning, &recentSnap, &recentActive)
			st, base := mode.make(db)
			rem := &snapRemoveRecorderStore{}
			act := &snapSchedTestActivity{act: runtimeagent.Activity{Known: true}}
			drainer := &snapSchedTestDrainer{res: lifecycle.IdleDrainResult{Drained: true, Holder: "h_1", RunOpID: "op_1"}}
			svc := NewSnapshotScheduleService(st, nil, &SnapshotService{store: rem}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
			svc.SetActivity(act)
			svc.SetIdleDrainer(drainer)

			if err := svc.check(t.Context(), inst, now); err != nil {
				t.Fatalf("check: %v", err)
			}
			if base.txCalls.Load() != 0 || base.rwTxCalls.Load() != 0 || db.lockInstanceCalls.Load() != 0 {
				t.Fatalf("non-due running instance must skip Tx 2 and LockInstance: tx=%d rw=%d lock=%d",
					base.txCalls.Load(), base.rwTxCalls.Load(), db.lockInstanceCalls.Load())
			}
			if act.calls.Load() != 0 || drainer.acquireCalls.Load() != 0 {
				t.Fatalf("non-due running instance must skip activity/drainer: act=%d drain=%d",
					act.calls.Load(), drainer.acquireCalls.Load())
			}
			if got := rem.snapshotDeleted(); len(got) != 0 {
				t.Fatalf("expected 0 deletes, got %v", got)
			}
			if db.listExcessCalls.Load() != 0 {
				t.Fatalf("expected 0 legacy ListExcessScheduledSnapshots calls, got %d", db.listExcessCalls.Load())
			}
			if mode.batch {
				if base.batchCalls.Load() != 1 || base.rtts.Load() != 1 {
					t.Fatalf("expected 1 batch call and 1 RTT, got batch=%d rtt=%d", base.batchCalls.Load(), base.rtts.Load())
				}
				if got := base.batchScopes[0]; got != (store.Scope{TenantID: inst.TenantID, ReadOnly: true, RepeatableRead: true}) {
					t.Fatalf("unexpected batch scope: %+v", got)
				}
				if got := base.batchStepCounts[0]; got != 4 {
					t.Fatalf("expected 4 independent steps in read batch, got %d", got)
				}
			} else {
				if base.withScopeCalls.Load() != 1 {
					t.Fatalf("expected 1 fallback WithScope call, got %d", base.withScopeCalls.Load())
				}
				if got := base.withScopeScopes[0]; got != (store.Scope{TenantID: inst.TenantID, ReadOnly: true, RepeatableRead: true}) {
					t.Fatalf("unexpected fallback scope: %+v", got)
				}
			}
		})
	}
}

func TestSnapshotScheduleNonDueStoppedAndHibernatedEarlyExit(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	lastSnap := now.Add(-30 * time.Hour)
	olderActive := now.Add(-40 * time.Hour)

	for _, state := range []domain.InstanceState{domain.StateStopped, domain.StateHibernated} {
		for _, mode := range snapSchedStoreModes() {
			t.Run(string(state)+"/"+mode.name, func(t *testing.T) {
				db, inst := newTestSnapshotScheduleFixture(now, state, &lastSnap, &olderActive)
				st, base := mode.make(db)
				rem := &snapRemoveRecorderStore{}
				svc := NewSnapshotScheduleService(st, nil, &SnapshotService{store: rem}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))

				if err := svc.check(t.Context(), inst, now); err != nil {
					t.Fatalf("check: %v", err)
				}
				if base.txCalls.Load() != 0 || base.rwTxCalls.Load() != 0 || db.lockInstanceCalls.Load() != 0 {
					t.Fatalf("non-due %s instance must skip Tx 2 and LockInstance: tx=%d rw=%d lock=%d",
						state, base.txCalls.Load(), base.rwTxCalls.Load(), db.lockInstanceCalls.Load())
				}
				if got := rem.snapshotDeleted(); len(got) != 0 {
					t.Fatalf("expected 0 deletes, got %v", got)
				}
				if mode.batch && (base.batchCalls.Load() != 1 || base.rtts.Load() != 1) {
					t.Fatalf("expected 1 batch call and 1 RTT, got batch=%d rtt=%d", base.batchCalls.Load(), base.rtts.Load())
				}
			})
		}
	}
}

func TestSnapshotScheduleRetentionBoundsAndOrdering(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	recentSnap := now.Add(-2 * time.Hour)

	cases := []struct {
		name        string
		retain      int64
		schedIDs    []string
		wantDeleted []string
	}{
		{
			name:        "empty snapshots no panic",
			retain:      5,
			schedIDs:    nil,
			wantDeleted: nil,
		},
		{
			name:        "fewer snapshots than retain no panic",
			retain:      5,
			schedIDs:    []string{"snp_newest", "snp_second"},
			wantDeleted: nil,
		},
		{
			name:        "equal to retain deletes zero",
			retain:      3,
			schedIDs:    []string{"snp_0", "snp_1", "snp_2"},
			wantDeleted: nil,
		},
		{
			name:        "exceeds retain deletes exact oldest tail",
			retain:      2,
			schedIDs:    []string{"snp_newest_0", "snp_newest_1", "snp_excess_2", "snp_excess_3", "snp_excess_4"},
			wantDeleted: []string{"snp_excess_2", "snp_excess_3", "snp_excess_4"},
		},
	}

	for _, tc := range cases {
		for _, mode := range snapSchedStoreModes() {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				db, inst := newTestSnapshotScheduleFixture(now, domain.StateStopped, &recentSnap, nil)
				db.policiesByTenant[inst.TenantID][0].Settings = domain.LifecycleSettings{
					SnapshotIntervalHours: int64Ptr(24),
					SnapshotRetain:        int64Ptr(tc.retain),
				}.JSON()
				db.schedSnapIDsByInst[inst.ID] = tc.schedIDs

				st, base := mode.make(db)
				rem := &snapRemoveRecorderStore{}
				svc := NewSnapshotScheduleService(st, nil, &SnapshotService{store: rem}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))

				if err := svc.check(t.Context(), inst, now); err != nil {
					t.Fatalf("check: %v", err)
				}
				if got := rem.snapshotDeleted(); !slices.Equal(got, tc.wantDeleted) {
					t.Fatalf("deleted snapshots = %v, want %v", got, tc.wantDeleted)
				}
				if base.txCalls.Load() != 0 || db.lockInstanceCalls.Load() != 0 {
					t.Fatalf("non-due retention prune must not enter Tx 2: tx=%d lock=%d", base.txCalls.Load(), db.lockInstanceCalls.Load())
				}
			})
		}
	}
}

func TestSnapshotScheduleMidSweepPolicyEdits(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	recentSnap := now.Add(-2 * time.Hour)

	for _, mode := range snapSchedStoreModes() {
		t.Run("mid-sweep retain increase/"+mode.name, func(t *testing.T) {
			db, inst := newTestSnapshotScheduleFixture(now, domain.StateStopped, &recentSnap, nil)
			db.policiesByTenant[inst.TenantID][0].Settings = domain.LifecycleSettings{
				SnapshotIntervalHours: int64Ptr(24),
				SnapshotRetain:        int64Ptr(1),
			}.JSON()
			db.schedSnapIDsByInst[inst.ID] = []string{"snp_0", "snp_1", "snp_2", "snp_3"}

			st, base := mode.make(db)
			cache := newSweepLifecycleCache(st)
			cached, err := cache.forInstance(t.Context(), inst)
			if err != nil || cached.SnapshotRetain != 1 {
				t.Fatalf("prime cache: policy=%+v err=%v", cached, err)
			}
			db.mu.Lock()
			db.policiesByTenant[inst.TenantID][0].Settings = domain.LifecycleSettings{
				SnapshotIntervalHours: int64Ptr(24),
				SnapshotRetain:        int64Ptr(5),
			}.JSON()
			db.mu.Unlock()

			rem := &snapRemoveRecorderStore{}
			svc := NewSnapshotScheduleService(st, nil, &SnapshotService{store: rem}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
			if err := svc.checkWithCache(t.Context(), inst, now, cache); err != nil {
				t.Fatalf("checkWithCache: %v", err)
			}
			if got := rem.snapshotDeleted(); len(got) != 0 {
				t.Fatalf("expected 0 deletes after live SnapshotRetain raise, got %v", got)
			}
			if base.txCalls.Load() != 0 || db.lockInstanceCalls.Load() != 0 {
				t.Fatalf("expected 0 Tx 2 calls, got tx=%d lock=%d", base.txCalls.Load(), db.lockInstanceCalls.Load())
			}
		})

		t.Run("mid-sweep schedule disable/"+mode.name, func(t *testing.T) {
			db, inst := newTestSnapshotScheduleFixture(now, domain.StateStopped, &recentSnap, nil)
			db.policiesByTenant[inst.TenantID][0].Settings = domain.LifecycleSettings{
				SnapshotIntervalHours: int64Ptr(24),
				SnapshotRetain:        int64Ptr(1),
			}.JSON()
			db.schedSnapIDsByInst[inst.ID] = []string{"snp_0", "snp_1", "snp_2"}

			st, base := mode.make(db)
			cache := newSweepLifecycleCache(st)
			cached, err := cache.forInstance(t.Context(), inst)
			if err != nil || cached.SnapshotIntervalHours != 24 {
				t.Fatalf("prime cache: policy=%+v err=%v", cached, err)
			}
			db.mu.Lock()
			db.policiesByTenant[inst.TenantID][0].Settings = domain.LifecycleSettings{
				SnapshotIntervalHours: int64Ptr(0),
				SnapshotRetain:        int64Ptr(1),
			}.JSON()
			db.mu.Unlock()

			rem := &snapRemoveRecorderStore{}
			svc := NewSnapshotScheduleService(st, nil, &SnapshotService{store: rem}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
			if err := svc.checkWithCache(t.Context(), inst, now, cache); err != nil {
				t.Fatalf("checkWithCache: %v", err)
			}
			if got := rem.snapshotDeleted(); len(got) != 0 {
				t.Fatalf("expected 0 deletes after live schedule disable, got %v", got)
			}
			if base.txCalls.Load() != 0 || db.lockInstanceCalls.Load() != 0 {
				t.Fatalf("expected 0 Tx 2 calls, got tx=%d lock=%d", base.txCalls.Load(), db.lockInstanceCalls.Load())
			}
		})
	}
}

func TestSnapshotScheduleAbsentInstanceClassMergesOtherLayers(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	recentSnap := now.Add(-2 * time.Hour)

	for _, mode := range snapSchedStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db, inst := newTestSnapshotScheduleFixture(now, domain.StateStopped, &recentSnap, nil)
			inst.InstanceClass = "removed-class-key"
			db.instances[inst.ID] = inst
			db.classesByTenant[inst.TenantID] = nil
			db.policiesByTenant[inst.TenantID] = []sqlc.LifecyclePolicy{
				{
					ID: "lp_t", TenantID: inst.TenantID, Level: string(domain.PolicyTenant), ScopeID: inst.TenantID,
					Settings: domain.LifecycleSettings{SnapshotIntervalHours: int64Ptr(24), SnapshotRetain: int64Ptr(5)}.JSON(),
				},
				{
					ID: "lp_p", TenantID: inst.TenantID, Level: string(domain.PolicyProject), ScopeID: inst.ProjectID,
					Settings: domain.LifecycleSettings{SnapshotRetain: int64Ptr(3)}.JSON(),
				},
				{
					ID: "lp_tgt", TenantID: inst.TenantID, Level: string(domain.PolicyTarget), ScopeID: inst.TargetID.String,
					Settings: domain.LifecycleSettings{SnapshotRetain: int64Ptr(2)}.JSON(),
				},
				{
					ID: "lp_cls_other", TenantID: inst.TenantID, Level: string(domain.PolicyInstanceClass), ScopeID: "cls_other",
					Settings: domain.LifecycleSettings{SnapshotRetain: int64Ptr(1)}.JSON(),
				},
			}
			db.schedSnapIDsByInst[inst.ID] = []string{"snp_0", "snp_1", "snp_2", "snp_3"}

			st, base := mode.make(db)
			rem := &snapRemoveRecorderStore{}
			svc := NewSnapshotScheduleService(st, nil, &SnapshotService{store: rem}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
			if err := svc.check(t.Context(), inst, now); err != nil {
				t.Fatalf("check: %v", err)
			}
			wantDeleted := []string{"snp_2", "snp_3"}
			if got := rem.snapshotDeleted(); !slices.Equal(got, wantDeleted) {
				t.Fatalf("deleted = %v, want %v", got, wantDeleted)
			}
			if base.txCalls.Load() != 0 || db.lockInstanceCalls.Load() != 0 {
				t.Fatalf("expected 0 Tx 2 calls, got tx=%d lock=%d", base.txCalls.Load(), db.lockInstanceCalls.Load())
			}
		})
	}
}

func TestSnapshotScheduleMissingInstanceExitsCleanly(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, mode := range snapSchedStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db, inst := newTestSnapshotScheduleFixture(now, domain.StateRunning, nil, nil)
			delete(db.instances, inst.ID)
			db.schedSnapIDsByInst[inst.ID] = []string{"snp_0", "snp_1", "snp_2", "snp_3", "snp_4", "snp_5"}

			st, base := mode.make(db)
			rem := &snapRemoveRecorderStore{}
			svc := NewSnapshotScheduleService(st, nil, &SnapshotService{store: rem}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
			if err := svc.check(t.Context(), inst, now); err != nil {
				t.Fatalf("check missing instance: %v", err)
			}
			if got := rem.snapshotDeleted(); len(got) != 0 {
				t.Fatalf("missing instance must delete 0 snapshots, got %v", got)
			}
			if base.txCalls.Load() != 0 || db.lockInstanceCalls.Load() != 0 {
				t.Fatalf("missing instance must not enter Tx 2: tx=%d lock=%d", base.txCalls.Load(), db.lockInstanceCalls.Load())
			}
			if mode.batch && base.batchCalls.Load() != 1 {
				t.Fatalf("expected 1 batch call, got %d", base.batchCalls.Load())
			}
		})
	}
}

func TestSnapshotScheduleLatestSnapshotErrNoRowsTreatedAsZero(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, mode := range snapSchedStoreModes() {
		t.Run("not-due when recently created/"+mode.name, func(t *testing.T) {
			db, inst := newTestSnapshotScheduleFixture(now, domain.StateStopped, nil, nil)
			inst.CreatedAt = pgtype.Timestamptz{Time: now.Add(-10 * time.Hour), Valid: true}
			db.instances[inst.ID] = inst
			db.latestSnapErrByInst[inst.ID] = pgx.ErrNoRows

			st, base := mode.make(db)
			svc := NewSnapshotScheduleService(st, nil, &SnapshotService{store: &snapRemoveRecorderStore{}}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
			if err := svc.check(t.Context(), inst, now); err != nil {
				t.Fatalf("check: %v", err)
			}
			if base.txCalls.Load() != 0 || db.lockInstanceCalls.Load() != 0 {
				t.Fatalf("recently-created instance with ErrNoRows latest snapshot must exit early: tx=%d lock=%d",
					base.txCalls.Load(), db.lockInstanceCalls.Load())
			}
		})

		t.Run("due when older than interval/"+mode.name, func(t *testing.T) {
			db, inst := newTestSnapshotScheduleFixture(now, domain.StateStopped, nil, nil)
			inst.CreatedAt = pgtype.Timestamptz{Time: now.Add(-48 * time.Hour), Valid: true}
			db.instances[inst.ID] = inst
			db.latestSnapErrByInst[inst.ID] = pgx.ErrNoRows

			st, base := mode.make(db)
			svc := NewSnapshotScheduleService(st, nil, &SnapshotService{store: &snapRemoveRecorderStore{}}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
			err := svc.check(t.Context(), inst, now)
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("expected maybeStart to propagate ErrNoRows after entering Tx 2, got %v", err)
			}
			if base.txCalls.Load() != 1 || db.lockInstanceCalls.Load() != 1 {
				t.Fatalf("due instance must enter Tx 2: tx=%d lock=%d", base.txCalls.Load(), db.lockInstanceCalls.Load())
			}
		})
	}
}

func TestSnapshotScheduleDueInstanceEntersFullActivityDrainAndLockPath(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	oldSnap := now.Add(-36 * time.Hour)
	idleActive := now.Add(-2 * time.Hour)

	for _, mode := range snapSchedStoreModes() {
		t.Run("due running idle acquires drain and enters Tx 2/"+mode.name, func(t *testing.T) {
			db, inst := newTestSnapshotScheduleFixture(now, domain.StateRunning, &oldSnap, &idleActive)
			st, base := mode.make(db)
			act := &snapSchedTestActivity{act: runtimeagent.Activity{Known: true}}
			drainer := &snapSchedTestDrainer{res: lifecycle.IdleDrainResult{
				Drained:  true,
				Holder:   "holder_1",
				RunOpID:  "op_run_1",
				Activity: runtimeagent.Activity{Known: true},
			}}
			inst.RuntimeRunOpID = pgtype.Text{String: "op_run_1", Valid: true}
			db.instances[inst.ID] = inst

			svc := NewSnapshotScheduleService(st, nil, &SnapshotService{store: &snapRemoveRecorderStore{}}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
			svc.SetActivity(act)
			svc.SetIdleDrainer(drainer)

			if err := svc.check(t.Context(), inst, now); err != nil {
				t.Fatalf("check: %v", err)
			}
			if act.calls.Load() != 1 {
				t.Fatalf("expected 1 Activity call, got %d", act.calls.Load())
			}
			if drainer.acquireCalls.Load() != 1 || drainer.releaseCalls.Load() != 1 {
				t.Fatalf("expected acquire=1 release=1, got acquire=%d release=%d", drainer.acquireCalls.Load(), drainer.releaseCalls.Load())
			}
			if base.txCalls.Load() != 1 || db.lockInstanceCalls.Load() != 1 {
				t.Fatalf("due running instance must enter Tx 2 and LockInstance: tx=%d lock=%d", base.txCalls.Load(), db.lockInstanceCalls.Load())
			}
			if got := base.txScopes[0]; got != (store.Scope{TenantID: inst.TenantID}) {
				t.Fatalf("Tx 2 scope must be RW tenant scope, got %+v", got)
			}
			if db.getClassByKeyCalls.Load() != 1 || db.listPolicyLayersCalls.Load() != 1 {
				t.Fatalf("Tx 2 must re-check live policy via instanceLifecycle: class=%d layers=%d",
					db.getClassByKeyCalls.Load(), db.listPolicyLayersCalls.Load())
			}
			if db.latestSnapCalls.Load() != 2 {
				t.Fatalf("expected 2 GetLatestSnapshotCompletedAt calls (batch + Tx 2 maybeStart), got %d", db.latestSnapCalls.Load())
			}
		})

		t.Run("due running active defers before drain and Tx 2/"+mode.name, func(t *testing.T) {
			db, inst := newTestSnapshotScheduleFixture(now, domain.StateRunning, &oldSnap, &idleActive)
			st, base := mode.make(db)
			act := &snapSchedTestActivity{act: runtimeagent.Activity{Known: true, ActiveRuns: 1}}
			drainer := &snapSchedTestDrainer{res: lifecycle.IdleDrainResult{Drained: true}}
			svc := NewSnapshotScheduleService(st, nil, &SnapshotService{store: &snapRemoveRecorderStore{}}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
			svc.SetActivity(act)
			svc.SetIdleDrainer(drainer)

			if err := svc.check(t.Context(), inst, now); err != nil {
				t.Fatalf("check: %v", err)
			}
			if act.calls.Load() != 1 {
				t.Fatalf("expected 1 Activity call, got %d", act.calls.Load())
			}
			if drainer.acquireCalls.Load() != 0 || base.txCalls.Load() != 0 || db.lockInstanceCalls.Load() != 0 {
				t.Fatalf("active running instance must defer before drain/Tx 2: drain=%d tx=%d lock=%d",
					drainer.acquireCalls.Load(), base.txCalls.Load(), db.lockInstanceCalls.Load())
			}
		})

		t.Run("due stopped enters Tx 2 without activity or drain/"+mode.name, func(t *testing.T) {
			db, inst := newTestSnapshotScheduleFixture(now, domain.StateStopped, &oldSnap, &idleActive)
			st, base := mode.make(db)
			act := &snapSchedTestActivity{act: runtimeagent.Activity{Known: true}}
			drainer := &snapSchedTestDrainer{res: lifecycle.IdleDrainResult{Drained: true}}
			svc := NewSnapshotScheduleService(st, nil, &SnapshotService{store: &snapRemoveRecorderStore{}}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
			svc.SetActivity(act)
			svc.SetIdleDrainer(drainer)

			if err := svc.check(t.Context(), inst, now); err != nil {
				t.Fatalf("check: %v", err)
			}
			if act.calls.Load() != 0 || drainer.acquireCalls.Load() != 0 {
				t.Fatalf("stopped instance must skip activity/drainer: act=%d drain=%d", act.calls.Load(), drainer.acquireCalls.Load())
			}
			if base.txCalls.Load() != 1 || db.lockInstanceCalls.Load() != 1 {
				t.Fatalf("due stopped instance must enter Tx 2 and LockInstance: tx=%d lock=%d", base.txCalls.Load(), db.lockInstanceCalls.Load())
			}
		})
	}
}

func TestSnapshotScheduleErrorsPropagateWithoutDeletesOrTx2(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, mode := range snapSchedStoreModes() {
		t.Run("invalid lifecycle JSON/"+mode.name, func(t *testing.T) {
			db, inst := newTestSnapshotScheduleFixture(now, domain.StateStopped, nil, nil)
			db.policiesByTenant[inst.TenantID][0].Settings = []byte("{not-json")
			db.schedSnapIDsByInst[inst.ID] = []string{"snp_0", "snp_1", "snp_2"}
			st, base := mode.make(db)
			rem := &snapRemoveRecorderStore{}
			svc := NewSnapshotScheduleService(st, nil, &SnapshotService{store: rem}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))

			err := svc.check(t.Context(), inst, now)
			if err == nil || !strings.Contains(err.Error(), "policy lp_tenant:") {
				t.Fatalf("expected policy parse error, got %v", err)
			}
			if len(rem.snapshotDeleted()) != 0 || base.txCalls.Load() != 0 || db.lockInstanceCalls.Load() != 0 {
				t.Fatalf("invalid policy must not delete or enter Tx 2")
			}
		})

		t.Run("query error in batch/"+mode.name, func(t *testing.T) {
			db, inst := newTestSnapshotScheduleFixture(now, domain.StateStopped, nil, nil)
			wantErr := errors.New("db transient failure")
			db.listSchedSnapIDsErr = wantErr
			st, base := mode.make(db)
			rem := &snapRemoveRecorderStore{}
			svc := NewSnapshotScheduleService(st, nil, &SnapshotService{store: rem}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))

			err := svc.check(t.Context(), inst, now)
			if !errors.Is(err, wantErr) {
				t.Fatalf("expected %v, got %v", wantErr, err)
			}
			if len(rem.snapshotDeleted()) != 0 || base.txCalls.Load() != 0 || db.lockInstanceCalls.Load() != 0 {
				t.Fatalf("batch error must not delete or enter Tx 2")
			}
		})
	}
}

func TestSnapshotScheduleMergeLifecyclePolicyRowsParity(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	db, inst := newTestSnapshotScheduleFixture(now, domain.StateRunning, nil, nil)
	db.policiesByTenant[inst.TenantID] = []sqlc.LifecyclePolicy{
		{
			ID: "lp_t", TenantID: inst.TenantID, Level: string(domain.PolicyTenant), ScopeID: inst.TenantID,
			Settings: domain.LifecycleSettings{
				IdleTimeoutMinutes:    int64Ptr(120),
				SnapshotIntervalHours: int64Ptr(24),
				SnapshotRetain:        int64Ptr(10),
			}.JSON(),
		},
		{
			ID: "lp_p", TenantID: inst.TenantID, Level: string(domain.PolicyProject), ScopeID: inst.ProjectID, Bounded: true,
			Settings: domain.LifecycleSettings{
				IdleTimeoutMinutes: int64Ptr(60),
				SnapshotRetain:     int64Ptr(3),
			}.JSON(),
		},
		{
			ID: "lp_tgt", TenantID: inst.TenantID, Level: string(domain.PolicyTarget), ScopeID: inst.TargetID.String,
			Settings: domain.LifecycleSettings{SnapshotIntervalHours: int64Ptr(12), SnapshotRetain: int64Ptr(4)}.JSON(),
		},
		{
			ID: "lp_cls", TenantID: inst.TenantID, Level: string(domain.PolicyInstanceClass), ScopeID: "cls_std",
			Settings: domain.LifecycleSettings{SnapshotRetain: int64Ptr(6)}.JSON(),
		},
		{
			ID: "lp_inst", TenantID: inst.TenantID, Level: string(domain.PolicyInstance), ScopeID: inst.ID,
			Settings: domain.LifecycleSettings{IdleTimeoutMinutes: int64Ptr(30)}.JSON(),
		},
		{
			ID: "lp_empty_scope", TenantID: inst.TenantID, Level: string(domain.PolicyTarget), ScopeID: "",
			Settings: domain.LifecycleSettings{SnapshotRetain: int64Ptr(1)}.JSON(),
		},
	}

	q := sqlc.New(db)
	want, err := instanceLifecycle(t.Context(), q, inst)
	if err != nil {
		t.Fatalf("instanceLifecycle: %v", err)
	}
	rows, err := q.ListInstanceLifecyclePolicyLayersByInstanceID(t.Context(), sqlc.ListInstanceLifecyclePolicyLayersByInstanceIDParams{
		TenantID: inst.TenantID, InstanceID: inst.ID,
	})
	if err != nil {
		t.Fatalf("ListInstanceLifecyclePolicyLayersByInstanceID: %v", err)
	}
	got, err := mergeLifecyclePolicyRows(rows)
	if err != nil {
		t.Fatalf("mergeLifecyclePolicyRows: %v", err)
	}
	if got.IdleTimeoutMinutes != want.IdleTimeoutMinutes ||
		got.SnapshotIntervalHours != want.SnapshotIntervalHours ||
		got.SnapshotRetain != want.SnapshotRetain ||
		got.ReclaimAfterDays != want.ReclaimAfterDays {
		t.Fatalf("policy parity mismatch: got=%+v want=%+v", got, want)
	}
}

func runLegacyCheckNonDue(ctx context.Context, svc *SnapshotScheduleService, inst sqlc.AgentInstance, now time.Time) error {
	scope := store.Scope{TenantID: inst.TenantID}
	var (
		curInst   sqlc.AgentInstance
		curPolicy domain.Lifecycle
		lastSnap  pgtype.Timestamptz
		found     bool
		enabled   bool
	)
	if err := svc.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		cur, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		policy, err := instanceLifecycle(ctx, q, cur)
		if err != nil {
			return err
		}
		found = true
		curInst = cur
		curPolicy = policy
		if enabled = policy.SnapshotIntervalHours > 0; !enabled {
			return nil
		}
		if _, err := q.ListExcessScheduledSnapshots(ctx, sqlc.ListExcessScheduledSnapshotsParams{
			TenantID: cur.TenantID, InstanceID: cur.ID, Keep: int32(policy.SnapshotRetain), //nolint:gosec // 1–30
		}); err != nil {
			return err
		}
		lastSnap, err = q.GetLatestSnapshotCompletedAt(ctx, sqlc.GetLatestSnapshotCompletedAtParams{
			TenantID: cur.TenantID, InstanceID: cur.ID,
		})
		return err
	}); err != nil || !found || !enabled {
		return err
	}

	checkedRunningIdle := curInst.State == string(domain.StateRunning) && snapshotScheduleDue(curInst, curPolicy, lastSnap, now)

	return svc.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if cur.State == string(domain.StateRunning) && (svc.activity != nil || svc.drainer != nil) && !checkedRunningIdle {
			return nil
		}
		policy, err := instanceLifecycle(ctx, q, cur)
		if err != nil {
			return err
		}
		_, err = svc.maybeStart(ctx, q, tx, cur, policy, now)
		return err
	})
}

func BenchmarkSnapshotScheduleCheckNonDue(b *testing.B) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	recentSnap := now.Add(-6 * time.Hour)
	recentActive := now.Add(-2 * time.Hour)
	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))

	scenarios := []struct {
		name         string
		state        domain.InstanceState
		withActivity bool
	}{
		{name: "Running_NonDue", state: domain.StateRunning, withActivity: true},
		{name: "Stopped_NonDue", state: domain.StateStopped, withActivity: false},
	}

	rtts := []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	}

	for _, rtt := range rtts {
		b.Run(rtt.name, func(b *testing.B) {
			for _, sc := range scenarios {
				b.Run(sc.name, func(b *testing.B) {
					b.Run("Before_Legacy_2RWTx", func(b *testing.B) {
						db, inst := newTestSnapshotScheduleFixture(now, sc.state, &recentSnap, &recentActive)
						st := &snapSchedFallbackStore{
							snapSchedBaseStore: snapSchedBaseStore{
								db:          db,
								rttDelay:    rtt.delay,
								skipHistory: true,
							},
						}
						svc := NewSnapshotScheduleService(st, nil, &SnapshotService{store: &snapRemoveRecorderStore{}}, audit.NewRecorder(clock.Real{}), discardLogger)
						if sc.withActivity {
							svc.SetActivity(&snapSchedTestActivity{act: runtimeagent.Activity{Known: true}})
						}
						ctx := context.Background()

						b.ResetTimer()
						for range b.N {
							if err := runLegacyCheckNonDue(ctx, svc, inst, now); err != nil {
								b.Fatalf("runLegacyCheckNonDue: %v", err)
							}
						}
						b.StopTimer()
						b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
						b.ReportMetric(float64(st.rwTxCalls.Load())/float64(b.N), "rw_txs/op")
						b.ReportMetric(float64(db.lockInstanceCalls.Load())/float64(b.N), "locks/op")
						b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
						if rtt.delay > 0 {
							b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
						}
					})

					b.Run("After_BatchEarlyExit_1RTT", func(b *testing.B) {
						db, inst := newTestSnapshotScheduleFixture(now, sc.state, &recentSnap, &recentActive)
						st := &snapSchedBatchStore{
							snapSchedBaseStore: snapSchedBaseStore{
								db:          db,
								rttDelay:    rtt.delay,
								skipHistory: true,
							},
						}
						svc := NewSnapshotScheduleService(st, nil, &SnapshotService{store: &snapRemoveRecorderStore{}}, audit.NewRecorder(clock.Real{}), discardLogger)
						if sc.withActivity {
							svc.SetActivity(&snapSchedTestActivity{act: runtimeagent.Activity{Known: true}})
						}
						ctx := context.Background()

						b.ResetTimer()
						for range b.N {
							if err := svc.check(ctx, inst, now); err != nil {
								b.Fatalf("check: %v", err)
							}
						}
						b.StopTimer()
						b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
						b.ReportMetric(float64(st.rwTxCalls.Load())/float64(b.N), "rw_txs/op")
						b.ReportMetric(float64(db.lockInstanceCalls.Load())/float64(b.N), "locks/op")
						b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
						if rtt.delay > 0 {
							b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
						}
					})
				})
			}
		})
	}
}
