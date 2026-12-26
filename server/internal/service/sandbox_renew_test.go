package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errSandboxRenewBatchQueued = errors.New("test: sqlc query queued into sandbox renew read batch")

type sandboxRenewCapturedQuery struct {
	sql  string
	args []any
}

type sandboxRenewCaptureDBTX struct {
	queries []sandboxRenewCapturedQuery
}

func (c *sandboxRenewCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, sandboxRenewCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errSandboxRenewBatchQueued
}

func (c *sandboxRenewCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, sandboxRenewCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errSandboxRenewBatchQueued
}

func (c *sandboxRenewCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, sandboxRenewCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return sandboxRenewCaptureRow{}
}

type sandboxRenewCaptureRow struct{}

func (sandboxRenewCaptureRow) Scan(_ ...any) error { return errSandboxRenewBatchQueued }

type sandboxRenewReplayDBTX struct {
	db       *sandboxRenewFakeDB
	captured []sandboxRenewCapturedQuery
	used     int
}

func (r *sandboxRenewReplayDBTX) nextCaptured() (sandboxRenewCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return sandboxRenewCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *sandboxRenewReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *sandboxRenewReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *sandboxRenewReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return sandboxRenewRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type sandboxRenewCountingDBTX struct {
	db     *sandboxRenewFakeDB
	onCall func()
}

func (c *sandboxRenewCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *sandboxRenewCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *sandboxRenewCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type sandboxRenewRow struct {
	val any
	err error
}

func (r sandboxRenewRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return scanStructFields(r.val, dest...)
}

type sandboxRenewInstanceKey struct {
	tenantID string
	id       string
}

type sandboxRenewStateUpdate struct {
	tenantID      string
	id            string
	state         string
	statusReason  string
	statusMessage string
}

type sandboxRenewDesiredUpdate struct {
	tenantID     string
	id           string
	desiredState string
}

type sandboxRenewFakeDB struct {
	mu sync.Mutex

	listRows      []sqlc.ListRenewableSandboxInstancesRow
	listErr       error
	instances     map[sandboxRenewInstanceKey]sqlc.AgentInstance
	lockInstances map[sandboxRenewInstanceKey]sqlc.AgentInstance
	rawPurgedRows map[sandboxRenewInstanceKey]bool
	getErrs       map[sandboxRenewInstanceKey]error
	lockErrs      map[sandboxRenewInstanceKey]error
	activeOps     map[sandboxRenewInstanceKey]sqlc.Operation
	updateErr     error
	desiredErr    error

	onList func(states, drivers []string)
	onGet  func(ctx context.Context, tenantID, instanceID string)

	skipHistory bool

	queries             atomic.Int64
	listCalls           atomic.Int64
	getCalls            atomic.Int64
	lockCalls           atomic.Int64
	activeOpCalls       atomic.Int64
	updateStateCalls    atomic.Int64
	setDesiredCalls     atomic.Int64
	stateUpdates        []sandboxRenewStateUpdate
	desiredStateUpdates []sandboxRenewDesiredUpdate
}

func (d *sandboxRenewFakeDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	if strings.Contains(sql, "name: SetInstanceDesiredState :exec") {
		d.setDesiredCalls.Add(1)
		if d.desiredErr != nil {
			return pgconn.CommandTag{}, d.desiredErr
		}
		if len(args) != 3 {
			return pgconn.CommandTag{}, fmt.Errorf("SetInstanceDesiredState args len=%d, want 3", len(args))
		}
		if !d.skipHistory {
			d.mu.Lock()
			d.desiredStateUpdates = append(d.desiredStateUpdates, sandboxRenewDesiredUpdate{
				desiredState: fmt.Sprint(args[0]),
				tenantID:     fmt.Sprint(args[1]),
				id:           fmt.Sprint(args[2]),
			})
			d.mu.Unlock()
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
}

func (d *sandboxRenewFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	if strings.Contains(sql, "name: ListRenewableSandboxInstances :many") {
		d.listCalls.Add(1)
		if d.onList != nil && len(args) == 2 {
			states, _ := args[0].([]string)
			drivers, _ := args[1].([]string)
			d.onList(states, drivers)
		}
		if d.listErr != nil {
			return nil, d.listErr
		}
		d.mu.Lock()
		rows := append([]sqlc.ListRenewableSandboxInstancesRow(nil), d.listRows...)
		d.mu.Unlock()
		return &structRows[sqlc.ListRenewableSandboxInstancesRow]{rows: rows, idx: -1}, nil
	}
	return nil, fmt.Errorf("unexpected Query: %s", sql)
}

func (d *sandboxRenewFakeDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: GetInstance :one"):
		d.getCalls.Add(1)
		if len(args) != 2 {
			return sandboxRenewRow{err: fmt.Errorf("GetInstance args len=%d, want 2", len(args))}
		}
		key := sandboxRenewInstanceKey{tenantID: fmt.Sprint(args[0]), id: fmt.Sprint(args[1])}
		if d.onGet != nil {
			d.onGet(ctx, key.tenantID, key.id)
		}
		d.mu.Lock()
		err := d.getErrs[key]
		inst, ok := d.instances[key]
		rawPurged := d.rawPurgedRows[key]
		d.mu.Unlock()
		if err != nil {
			return sandboxRenewRow{err: err}
		}
		if !ok || (inst.State == string(domain.StatePurged) && !rawPurged) {
			return sandboxRenewRow{err: pgx.ErrNoRows}
		}
		return sandboxRenewRow{val: inst}

	case strings.Contains(sql, "name: LockInstance :one"):
		d.lockCalls.Add(1)
		if len(args) != 2 {
			return sandboxRenewRow{err: fmt.Errorf("LockInstance args len=%d, want 2", len(args))}
		}
		key := sandboxRenewInstanceKey{tenantID: fmt.Sprint(args[0]), id: fmt.Sprint(args[1])}
		d.mu.Lock()
		err := d.lockErrs[key]
		inst, ok := d.lockInstances[key]
		if !ok {
			inst, ok = d.instances[key]
		}
		d.mu.Unlock()
		if err != nil {
			return sandboxRenewRow{err: err}
		}
		if !ok || inst.State == string(domain.StatePurged) {
			return sandboxRenewRow{err: pgx.ErrNoRows}
		}
		return sandboxRenewRow{val: inst}

	case strings.Contains(sql, "name: GetActiveOperation :one"):
		d.activeOpCalls.Add(1)
		if len(args) != 2 {
			return sandboxRenewRow{err: fmt.Errorf("GetActiveOperation args len=%d, want 2", len(args))}
		}
		key := sandboxRenewInstanceKey{tenantID: fmt.Sprint(args[0]), id: fmt.Sprint(args[1])}
		d.mu.Lock()
		op, ok := d.activeOps[key]
		d.mu.Unlock()
		if !ok {
			return sandboxRenewRow{err: pgx.ErrNoRows}
		}
		return sandboxRenewRow{val: op}

	case strings.Contains(sql, "name: UpdateInstanceState :one"):
		d.updateStateCalls.Add(1)
		if d.updateErr != nil {
			return sandboxRenewRow{err: d.updateErr}
		}
		if len(args) != 5 {
			return sandboxRenewRow{err: fmt.Errorf("UpdateInstanceState args len=%d, want 5", len(args))}
		}
		upd := sandboxRenewStateUpdate{
			state:         fmt.Sprint(args[0]),
			statusReason:  fmt.Sprint(args[1]),
			statusMessage: fmt.Sprint(args[2]),
			tenantID:      fmt.Sprint(args[3]),
			id:            fmt.Sprint(args[4]),
		}
		key := sandboxRenewInstanceKey{tenantID: upd.tenantID, id: upd.id}
		d.mu.Lock()
		inst := d.instances[key]
		inst.State = upd.state
		inst.StatusReason = upd.statusReason
		inst.StatusMessage = upd.statusMessage
		if !d.skipHistory {
			d.stateUpdates = append(d.stateUpdates, upd)
		}
		d.mu.Unlock()
		return sandboxRenewRow{val: inst}

	default:
		return sandboxRenewRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

type sandboxRenewBaseStore struct {
	db          *sandboxRenewFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	withScopeScopes []store.Scope
	withTxScopes    []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int
	observedCtxs    []context.Context

	withScopeCalls atomic.Int64
	withTxCalls    atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
}

func (s *sandboxRenewBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *sandboxRenewBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *sandboxRenewBaseStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.addRTT(1)
	err := fn(sqlc.New(&sandboxRenewCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *sandboxRenewBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.observedCtxs = append(s.observedCtxs, ctx)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&sandboxRenewCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *sandboxRenewBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withTxCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withTxScopes = append(s.withTxScopes, scope)
		s.observedCtxs = append(s.observedCtxs, ctx)
		s.mu.Unlock()
	}
	s.addRTT(2)
	err := fn(sqlc.New(&sandboxRenewCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}), nil)
	s.addRTT(1)
	return err
}

type sandboxRenewFallbackStore struct {
	sandboxRenewBaseStore
}

type sandboxRenewBatchStore struct {
	sandboxRenewBaseStore
	directBatchErr func(scope store.Scope) error
}

func (s *sandboxRenewBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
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

	capDB := &sandboxRenewCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errSandboxRenewBatchQueued) {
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

	repDB := &sandboxRenewReplayDBTX{db: s.db, captured: capDB.queries}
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

type capturedLogRecord struct {
	level slog.Level
	msg   string
	attrs map[string]string
}

type capturingLogHandler struct {
	mu      sync.Mutex
	records []capturedLogRecord
}

func (h *capturingLogHandler) Enabled(_ context.Context, _ slog.Level) bool { return true }

func (h *capturingLogHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := make(map[string]string)
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.String()
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, capturedLogRecord{
		level: r.Level,
		msg:   r.Message,
		attrs: attrs,
	})
	h.mu.Unlock()
	return nil
}

func (h *capturingLogHandler) WithAttrs(_ []slog.Attr) slog.Handler { return h }
func (h *capturingLogHandler) WithGroup(_ string) slog.Handler      { return h }

func (h *capturingLogHandler) snapshot() []capturedLogRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]capturedLogRecord, len(h.records))
	copy(out, h.records)
	return out
}

func (h *capturingLogHandler) countLevel(level slog.Level) int {
	n := 0
	for _, r := range h.snapshot() {
		if r.level == level {
			n++
		}
	}
	return n
}

type sandboxRenewStoreMode struct {
	name  string
	batch bool
	make  func(db *sandboxRenewFakeDB) (Store, *sandboxRenewBaseStore)
}

func sandboxRenewStoreModes() []sandboxRenewStoreMode {
	return []sandboxRenewStoreMode{
		{
			name:  "WithScopeReadBatch",
			batch: true,
			make: func(db *sandboxRenewFakeDB) (Store, *sandboxRenewBaseStore) {
				st := &sandboxRenewBatchStore{sandboxRenewBaseStore: sandboxRenewBaseStore{db: db}}
				return st, &st.sandboxRenewBaseStore
			},
		},
		{
			name:  "FallbackWithScope",
			batch: false,
			make: func(db *sandboxRenewFakeDB) (Store, *sandboxRenewBaseStore) {
				st := &sandboxRenewFallbackStore{sandboxRenewBaseStore: sandboxRenewBaseStore{db: db}}
				return st, &st.sandboxRenewBaseStore
			},
		},
	}
}

func makeRunningSandboxFixture(n int) ([]sqlc.ListRenewableSandboxInstancesRow, map[sandboxRenewInstanceKey]sqlc.AgentInstance) {
	rows := make([]sqlc.ListRenewableSandboxInstancesRow, n)
	instances := make(map[sandboxRenewInstanceKey]sqlc.AgentInstance, n)
	baseTime := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	for i := range n {
		id := fmt.Sprintf("ins_%03d", i)
		tid := fmt.Sprintf("tnt_%02d", i%5)
		targetID := fmt.Sprintf("tgt_%02d", i%3)
		rows[i] = sqlc.ListRenewableSandboxInstancesRow{
			ID:       id,
			TenantID: tid,
			TargetID: targetID,
		}
		instances[sandboxRenewInstanceKey{tenantID: tid, id: id}] = sqlc.AgentInstance{
			ID:             id,
			TenantID:       tid,
			ProjectID:      fmt.Sprintf("prj_fresh_%03d", i),
			TargetID:       pgtype.Text{String: targetID, Valid: true},
			State:          string(domain.StateRunning),
			DataClass:      fmt.Sprintf("dc_%d", i%2),
			Revision:       int64(10 + i),
			LastEnsureOpID: pgtype.Text{String: fmt.Sprintf("op_ens_%03d", i), Valid: true},
			RuntimeRunOpID: pgtype.Text{String: fmt.Sprintf("op_run_%03d", i), Valid: true},
			StateChangedAt: pgtype.Timestamptz{Time: baseTime.Add(time.Duration(i) * time.Second), Valid: true},
		}
	}
	return rows, instances
}

func TestSandboxRenewer_EmptyList(t *testing.T) {
	t.Parallel()

	for _, mode := range sandboxRenewStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			var gotStates, gotDrivers []string
			db := &sandboxRenewFakeDB{
				onList: func(states, drivers []string) {
					gotStates = append([]string(nil), states...)
					gotDrivers = append([]string(nil), drivers...)
				},
			}
			st, base := mode.make(db)
			logs := &capturingLogHandler{}
			var renewCalls atomic.Int64
			renewer := NewSandboxRenewer(st, []string{"e2b", "opensandbox"}, func(context.Context, provider.Instance) error {
				renewCalls.Add(1)
				return nil
			}, slog.New(logs))

			if err := renewer.RenewOnce(context.Background()); err != nil {
				t.Fatalf("RenewOnce: %v", err)
			}
			if renewCalls.Load() != 0 {
				t.Fatalf("renewCalls = %d, want 0", renewCalls.Load())
			}
			if db.listCalls.Load() != 1 || db.getCalls.Load() != 0 {
				t.Fatalf("listCalls=%d getCalls=%d, want 1/0", db.listCalls.Load(), db.getCalls.Load())
			}
			if len(gotStates) != 1 || gotStates[0] != string(domain.StateRunning) {
				t.Fatalf("list states = %v, want [%s]", gotStates, domain.StateRunning)
			}
			if len(gotDrivers) != 2 || gotDrivers[0] != "e2b" || gotDrivers[1] != "opensandbox" {
				t.Fatalf("list drivers = %v, want [e2b opensandbox]", gotDrivers)
			}
			if mode.batch {
				if base.batchCalls.Load() != 1 || base.rtts.Load() != 1 || base.withScopeCalls.Load() != 0 {
					t.Fatalf("batchCalls=%d rtts=%d withScopeCalls=%d, want 1/1/0", base.batchCalls.Load(), base.rtts.Load(), base.withScopeCalls.Load())
				}
				if len(base.batchScopes) != 1 || !base.batchScopes[0].Platform || !base.batchScopes[0].ReadOnly || base.batchScopes[0].TenantID != "" {
					t.Fatalf("batchScopes = %+v, want [Platform=true ReadOnly=true]", base.batchScopes)
				}
			} else {
				if base.withScopeCalls.Load() != 1 || base.rtts.Load() != 3 || base.batchCalls.Load() != 0 {
					t.Fatalf("withScopeCalls=%d rtts=%d batchCalls=%d, want 1/3/0", base.withScopeCalls.Load(), base.rtts.Load(), base.batchCalls.Load())
				}
				if len(base.withScopeScopes) != 1 || !base.withScopeScopes[0].Platform || !base.withScopeScopes[0].ReadOnly {
					t.Fatalf("withScopeScopes = %+v, want [Platform=true ReadOnly=true]", base.withScopeScopes)
				}
			}
			if len(logs.snapshot()) != 0 {
				t.Fatalf("unexpected logs: %+v", logs.snapshot())
			}
		})
	}
}

func TestSandboxRenewer_RunningSandboxes(t *testing.T) {
	t.Parallel()

	const count = 20
	for _, mode := range sandboxRenewStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			rows, instances := makeRunningSandboxFixture(count)
			var missingDeadline atomic.Int64
			db := &sandboxRenewFakeDB{
				listRows:  rows,
				instances: instances,
				onGet: func(ctx context.Context, _, _ string) {
					dl, ok := ctx.Deadline()
					if !ok || time.Until(dl) <= 30*time.Second || time.Until(dl) > time.Minute+time.Second {
						missingDeadline.Add(1)
					}
				},
			}
			st, base := mode.make(db)
			logs := &capturingLogHandler{}

			var mu sync.Mutex
			renewed := make(map[string]provider.Instance, count)
			renewer := NewSandboxRenewer(st, []string{"opensandbox"}, func(ctx context.Context, inst provider.Instance) error {
				if dl, ok := ctx.Deadline(); !ok || time.Until(dl) <= 30*time.Second || time.Until(dl) > time.Minute+time.Second {
					missingDeadline.Add(1)
				}
				mu.Lock()
				renewed[inst.ID] = inst
				mu.Unlock()
				return nil
			}, slog.New(logs))

			if err := renewer.RenewOnce(context.Background()); err != nil {
				t.Fatalf("RenewOnce: %v", err)
			}
			if missingDeadline.Load() != 0 {
				t.Fatalf("expected 1-minute timeout on every GetInstance and renew call, misses=%d", missingDeadline.Load())
			}
			if len(renewed) != count {
				t.Fatalf("renewed count = %d, want %d", len(renewed), count)
			}
			for _, row := range rows {
				wantInst := instances[sandboxRenewInstanceKey{tenantID: row.TenantID, id: row.ID}]
				got, ok := renewed[row.ID]
				if !ok {
					t.Fatalf("missing renewal for %s", row.ID)
				}
				if got.TenantID != row.TenantID || got.TargetID != row.TargetID ||
					got.ProjectID != wantInst.ProjectID || got.DataClass != wantInst.DataClass {
					t.Fatalf("renewed[%s] = %+v, want tenant=%s target=%s project=%s dataClass=%s",
						row.ID, got, row.TenantID, row.TargetID, wantInst.ProjectID, wantInst.DataClass)
				}
			}

			if db.listCalls.Load() != 1 || db.getCalls.Load() != count || base.withTxCalls.Load() != 0 {
				t.Fatalf("listCalls=%d getCalls=%d withTxCalls=%d, want 1/%d/0",
					db.listCalls.Load(), db.getCalls.Load(), base.withTxCalls.Load(), count)
			}
			if mode.batch {
				if base.batchCalls.Load() != 1+count || base.rtts.Load() != 1+count || base.withScopeCalls.Load() != 0 {
					t.Fatalf("batchCalls=%d rtts=%d withScopeCalls=%d, want %d/%d/0",
						base.batchCalls.Load(), base.rtts.Load(), base.withScopeCalls.Load(), 1+count, 1+count)
				}
				platformScopes := 0
				tenantScopes := 0
				for _, sc := range base.batchScopes {
					if !sc.ReadOnly {
						t.Fatalf("expected ReadOnly=true on all batch scopes, got %+v", sc)
					}
					if sc.Platform {
						platformScopes++
					} else if sc.TenantID != "" {
						tenantScopes++
					}
				}
				if platformScopes != 1 || tenantScopes != count {
					t.Fatalf("batch scopes platform=%d tenant=%d, want 1/%d", platformScopes, tenantScopes, count)
				}
			} else {
				if base.withScopeCalls.Load() != 1+count || base.rtts.Load() != 3+3*count || base.batchCalls.Load() != 0 {
					t.Fatalf("withScopeCalls=%d rtts=%d batchCalls=%d, want %d/%d/0",
						base.withScopeCalls.Load(), base.rtts.Load(), base.batchCalls.Load(), 1+count, 3+3*count)
				}
			}
			if len(logs.snapshot()) != 0 {
				t.Fatalf("unexpected logs: %+v", logs.snapshot())
			}
		})
	}
}

func TestSandboxRenewer_RowMissingAndStateTransitions(t *testing.T) {
	t.Parallel()

	for _, mode := range sandboxRenewStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			rows := []sqlc.ListRenewableSandboxInstancesRow{
				{ID: "ins_missing", TenantID: "tnt_1", TargetID: "tgt_1"},
				{ID: "ins_stopped", TenantID: "tnt_1", TargetID: "tgt_1"},
				{ID: "ins_hibernated", TenantID: "tnt_2", TargetID: "tgt_1"},
				{ID: "ins_purged_sql", TenantID: "tnt_2", TargetID: "tgt_1"},
				{ID: "ins_purged_state", TenantID: "tnt_3", TargetID: "tgt_1"},
				{ID: "ins_still_running", TenantID: "tnt_3", TargetID: "tgt_2"},
			}
			instances := map[sandboxRenewInstanceKey]sqlc.AgentInstance{
				{tenantID: "tnt_1", id: "ins_stopped"}: {
					ID: "ins_stopped", TenantID: "tnt_1", ProjectID: "prj_1", State: string(domain.StateStopped),
				},
				{tenantID: "tnt_2", id: "ins_hibernated"}: {
					ID: "ins_hibernated", TenantID: "tnt_2", ProjectID: "prj_2", State: string(domain.StateHibernated),
				},
				{tenantID: "tnt_2", id: "ins_purged_sql"}: {
					ID: "ins_purged_sql", TenantID: "tnt_2", ProjectID: "prj_2", State: string(domain.StatePurged),
				},
				{tenantID: "tnt_3", id: "ins_purged_state"}: {
					ID: "ins_purged_state", TenantID: "tnt_3", ProjectID: "prj_3", State: string(domain.StatePurged),
				},
				{tenantID: "tnt_3", id: "ins_still_running"}: {
					ID: "ins_still_running", TenantID: "tnt_3", ProjectID: "prj_3", DataClass: "restricted", State: string(domain.StateRunning),
				},
			}
			db := &sandboxRenewFakeDB{
				listRows:  rows,
				instances: instances,
				rawPurgedRows: map[sandboxRenewInstanceKey]bool{
					{tenantID: "tnt_3", id: "ins_purged_state"}: true,
				},
			}
			st, _ := mode.make(db)
			logs := &capturingLogHandler{}

			var mu sync.Mutex
			var renewed []provider.Instance
			renewer := NewSandboxRenewer(st, []string{"opensandbox"}, func(_ context.Context, inst provider.Instance) error {
				mu.Lock()
				renewed = append(renewed, inst)
				mu.Unlock()
				return nil
			}, slog.New(logs))

			if err := renewer.RenewOnce(context.Background()); err != nil {
				t.Fatalf("RenewOnce: %v", err)
			}
			if len(renewed) != 1 || renewed[0].ID != "ins_still_running" || renewed[0].ProjectID != "prj_3" || renewed[0].DataClass != "restricted" {
				t.Fatalf("renewed = %+v, want only ins_still_running", renewed)
			}
			if logs.countLevel(slog.LevelWarn) != 0 {
				t.Fatalf("expected 0 warn logs for missing/non-running rows, got %+v", logs.snapshot())
			}
		})
	}

	t.Run("DirectErrNoRowsFromReadBatch", func(t *testing.T) {
		t.Parallel()
		db := &sandboxRenewFakeDB{
			listRows: []sqlc.ListRenewableSandboxInstancesRow{
				{ID: "ins_direct_missing", TenantID: "tnt_missing", TargetID: "tgt_1"},
			},
		}
		st := &sandboxRenewBatchStore{
			sandboxRenewBaseStore: sandboxRenewBaseStore{db: db},
			directBatchErr: func(scope store.Scope) error {
				if scope.TenantID == "tnt_missing" {
					return pgx.ErrNoRows
				}
				return nil
			},
		}
		logs := &capturingLogHandler{}
		var renewCalls atomic.Int64
		renewer := NewSandboxRenewer(st, []string{"opensandbox"}, func(context.Context, provider.Instance) error {
			renewCalls.Add(1)
			return nil
		}, slog.New(logs))

		if err := renewer.RenewOnce(context.Background()); err != nil {
			t.Fatalf("RenewOnce: %v", err)
		}
		if renewCalls.Load() != 0 {
			t.Fatalf("renewCalls = %d, want 0", renewCalls.Load())
		}
		if logs.countLevel(slog.LevelWarn) != 0 {
			t.Fatalf("expected 0 warn logs when WithScopeReadBatch returns pgx.ErrNoRows, got %+v", logs.snapshot())
		}
	})
}

func TestSandboxRenewer_DBErrors(t *testing.T) {
	t.Parallel()

	for _, mode := range sandboxRenewStoreModes() {
		t.Run(mode.name+"/PlatformListError", func(t *testing.T) {
			t.Parallel()
			boom := errors.New("platform list connection reset")
			db := &sandboxRenewFakeDB{listErr: boom}
			st, _ := mode.make(db)
			logs := &capturingLogHandler{}
			var renewCalls atomic.Int64
			renewer := NewSandboxRenewer(st, []string{"opensandbox"}, func(context.Context, provider.Instance) error {
				renewCalls.Add(1)
				return nil
			}, slog.New(logs))

			err := renewer.RenewOnce(context.Background())
			if !errors.Is(err, boom) {
				t.Fatalf("RenewOnce err = %v, want %v", err, boom)
			}
			if db.getCalls.Load() != 0 || renewCalls.Load() != 0 {
				t.Fatalf("getCalls=%d renewCalls=%d, want 0/0", db.getCalls.Load(), renewCalls.Load())
			}
		})

		t.Run(mode.name+"/TenantGetInstanceErrorContinuesOtherRows", func(t *testing.T) {
			t.Parallel()
			boom := errors.New("tenant get instance timeout")
			db := &sandboxRenewFakeDB{
				listRows: []sqlc.ListRenewableSandboxInstancesRow{
					{ID: "ins_err", TenantID: "tnt_1", TargetID: "tgt_1"},
					{ID: "ins_ok", TenantID: "tnt_2", TargetID: "tgt_1"},
				},
				instances: map[sandboxRenewInstanceKey]sqlc.AgentInstance{
					{tenantID: "tnt_2", id: "ins_ok"}: {
						ID: "ins_ok", TenantID: "tnt_2", ProjectID: "prj_ok", State: string(domain.StateRunning),
					},
				},
				getErrs: map[sandboxRenewInstanceKey]error{
					{tenantID: "tnt_1", id: "ins_err"}: boom,
				},
			}
			st, _ := mode.make(db)
			logs := &capturingLogHandler{}
			var mu sync.Mutex
			var renewed []string
			renewer := NewSandboxRenewer(st, []string{"opensandbox"}, func(_ context.Context, inst provider.Instance) error {
				mu.Lock()
				renewed = append(renewed, inst.ID)
				mu.Unlock()
				return nil
			}, slog.New(logs))

			if err := renewer.RenewOnce(context.Background()); err != nil {
				t.Fatalf("RenewOnce: %v", err)
			}
			if len(renewed) != 1 || renewed[0] != "ins_ok" {
				t.Fatalf("renewed = %v, want [ins_ok]", renewed)
			}
			recs := logs.snapshot()
			if len(recs) != 1 || recs[0].level != slog.LevelWarn ||
				recs[0].msg != "load sandbox instance before renew" ||
				recs[0].attrs["instance_id"] != "ins_err" ||
				recs[0].attrs["tenant_id"] != "tnt_1" ||
				!strings.Contains(recs[0].attrs["error"], boom.Error()) {
				t.Fatalf("unexpected warn log records: %+v", recs)
			}
		})
	}
}

func TestSandboxRenewer_ErrSandboxPausedAndFence(t *testing.T) {
	t.Parallel()

	stateChanged := time.Date(2026, 12, 26, 12, 30, 0, 0, time.UTC)
	const pausedTargetID = "tgt_paused"
	baseInst := func() sqlc.AgentInstance {
		return sqlc.AgentInstance{
			ID:             "ins_paused",
			TenantID:       "tnt_paused",
			ProjectID:      "prj_paused",
			TargetID:       pgtype.Text{String: pausedTargetID, Valid: true},
			DataClass:      "confidential",
			State:          string(domain.StateRunning),
			Revision:       7,
			LastEnsureOpID: pgtype.Text{String: "op_ens_7", Valid: true},
			RuntimeRunOpID: pgtype.Text{String: "op_run_7", Valid: true},
			StateChangedAt: pgtype.Timestamptz{Time: stateChanged, Valid: true},
		}
	}

	for _, mode := range sandboxRenewStoreModes() {
		t.Run(mode.name+"/PausedFenceMatchesHibernatesViaWriteTx", func(t *testing.T) {
			t.Parallel()
			inst := baseInst()
			key := sandboxRenewInstanceKey{tenantID: inst.TenantID, id: inst.ID}
			db := &sandboxRenewFakeDB{
				listRows: []sqlc.ListRenewableSandboxInstancesRow{
					{ID: inst.ID, TenantID: inst.TenantID, TargetID: pausedTargetID},
				},
				instances: map[sandboxRenewInstanceKey]sqlc.AgentInstance{key: inst},
			}
			st, base := mode.make(db)
			logs := &capturingLogHandler{}

			renewer := NewSandboxRenewer(st, []string{"opensandbox"}, func(_ context.Context, p provider.Instance) error {
				if p.ProjectID != inst.ProjectID || p.DataClass != inst.DataClass {
					return fmt.Errorf("unexpected provider instance: %+v", p)
				}
				return fmt.Errorf("provider returned paused: %w", sandbox.ErrSandboxPaused)
			}, slog.New(logs))

			if err := renewer.RenewOnce(context.Background()); err != nil {
				t.Fatalf("RenewOnce: %v", err)
			}
			if base.withTxCalls.Load() != 1 {
				t.Fatalf("withTxCalls = %d, want 1 (markSandboxHibernatedFenced write tx)", base.withTxCalls.Load())
			}
			if len(base.withTxScopes) != 1 || base.withTxScopes[0].TenantID != inst.TenantID || base.withTxScopes[0].ReadOnly {
				t.Fatalf("withTxScopes = %+v, want [TenantID=%s ReadOnly=false]", base.withTxScopes, inst.TenantID)
			}
			if db.lockCalls.Load() != 1 || db.activeOpCalls.Load() != 1 || db.updateStateCalls.Load() != 1 || db.setDesiredCalls.Load() != 1 {
				t.Fatalf("lock=%d activeOp=%d updateState=%d setDesired=%d, want 1/1/1/1",
					db.lockCalls.Load(), db.activeOpCalls.Load(), db.updateStateCalls.Load(), db.setDesiredCalls.Load())
			}
			if len(db.stateUpdates) != 1 ||
				db.stateUpdates[0].state != string(domain.StateHibernated) ||
				db.stateUpdates[0].statusReason != "sandbox_paused" ||
				db.stateUpdates[0].statusMessage != "sandbox was paused by the platform" {
				t.Fatalf("stateUpdates = %+v, want hibernated/sandbox_paused", db.stateUpdates)
			}
			if len(db.desiredStateUpdates) != 1 || db.desiredStateUpdates[0].desiredState != string(domain.StateHibernated) {
				t.Fatalf("desiredStateUpdates = %+v, want hibernated", db.desiredStateUpdates)
			}
			recs := logs.snapshot()
			if len(recs) != 1 || recs[0].level != slog.LevelInfo ||
				recs[0].msg != "sandbox paused externally; synced instance to hibernated" ||
				recs[0].attrs["instance_id"] != inst.ID ||
				recs[0].attrs["tenant_id"] != inst.TenantID ||
				recs[0].attrs["target_id"] != pausedTargetID {
				t.Fatalf("unexpected log records: %+v", recs)
			}
		})

		t.Run(mode.name+"/PausedFenceMismatchSkipsHibernate", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name   string
				mutate func(*sqlc.AgentInstance)
			}{
				{"revision", func(i *sqlc.AgentInstance) { i.Revision = 8 }},
				{"last_ensure_op_id", func(i *sqlc.AgentInstance) { i.LastEnsureOpID = pgtype.Text{String: "op_ens_8", Valid: true} }},
				{"runtime_run_op_id", func(i *sqlc.AgentInstance) { i.RuntimeRunOpID = pgtype.Text{String: "op_run_8", Valid: true} }},
				{
					"state_changed_at",
					func(i *sqlc.AgentInstance) {
						i.StateChangedAt = pgtype.Timestamptz{Time: stateChanged.Add(time.Second), Valid: true}
					},
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					inst := baseInst()
					mutated := baseInst()
					tc.mutate(&mutated)
					key := sandboxRenewInstanceKey{tenantID: inst.TenantID, id: inst.ID}
					db := &sandboxRenewFakeDB{
						listRows: []sqlc.ListRenewableSandboxInstancesRow{
							{ID: inst.ID, TenantID: inst.TenantID, TargetID: pausedTargetID},
						},
						instances:     map[sandboxRenewInstanceKey]sqlc.AgentInstance{key: inst},
						lockInstances: map[sandboxRenewInstanceKey]sqlc.AgentInstance{key: mutated},
					}
					st, base := mode.make(db)
					logs := &capturingLogHandler{}

					renewer := NewSandboxRenewer(st, []string{"opensandbox"}, func(context.Context, provider.Instance) error {
						return sandbox.ErrSandboxPaused
					}, slog.New(logs))

					if err := renewer.RenewOnce(context.Background()); err != nil {
						t.Fatalf("RenewOnce: %v", err)
					}
					if base.withTxCalls.Load() != 1 || db.lockCalls.Load() != 1 {
						t.Fatalf("withTxCalls=%d lockCalls=%d, want 1/1", base.withTxCalls.Load(), db.lockCalls.Load())
					}
					if db.updateStateCalls.Load() != 0 || db.setDesiredCalls.Load() != 0 {
						t.Fatalf("expected fence mismatch (%s) to block hibernation, update=%d desired=%d",
							tc.name, db.updateStateCalls.Load(), db.setDesiredCalls.Load())
					}
					if len(logs.snapshot()) != 0 {
						t.Fatalf("expected 0 logs on fence mismatch (%s), got %+v", tc.name, logs.snapshot())
					}
				})
			}
		})

		t.Run(mode.name+"/PausedHibernateErrorLogsWarning", func(t *testing.T) {
			t.Parallel()
			inst := baseInst()
			key := sandboxRenewInstanceKey{tenantID: inst.TenantID, id: inst.ID}
			boom := errors.New("lock timeout")
			db := &sandboxRenewFakeDB{
				listRows: []sqlc.ListRenewableSandboxInstancesRow{
					{ID: inst.ID, TenantID: inst.TenantID, TargetID: pausedTargetID},
				},
				instances: map[sandboxRenewInstanceKey]sqlc.AgentInstance{key: inst},
				lockErrs:  map[sandboxRenewInstanceKey]error{key: boom},
			}
			st, _ := mode.make(db)
			logs := &capturingLogHandler{}

			renewer := NewSandboxRenewer(st, []string{"opensandbox"}, func(context.Context, provider.Instance) error {
				return sandbox.ErrSandboxPaused
			}, slog.New(logs))

			if err := renewer.RenewOnce(context.Background()); err != nil {
				t.Fatalf("RenewOnce: %v", err)
			}
			recs := logs.snapshot()
			if len(recs) != 1 || recs[0].level != slog.LevelWarn ||
				recs[0].msg != "sync paused sandbox to hibernated" ||
				recs[0].attrs["instance_id"] != inst.ID ||
				recs[0].attrs["tenant_id"] != inst.TenantID ||
				recs[0].attrs["target_id"] != pausedTargetID ||
				!strings.Contains(recs[0].attrs["error"], boom.Error()) {
				t.Fatalf("unexpected warn log records: %+v", recs)
			}
		})

		t.Run(mode.name+"/GenericRenewErrorLogsWarning", func(t *testing.T) {
			t.Parallel()
			inst := baseInst()
			key := sandboxRenewInstanceKey{tenantID: inst.TenantID, id: inst.ID}
			boom := errors.New("upstream 503")
			db := &sandboxRenewFakeDB{
				listRows: []sqlc.ListRenewableSandboxInstancesRow{
					{ID: inst.ID, TenantID: inst.TenantID, TargetID: pausedTargetID},
				},
				instances: map[sandboxRenewInstanceKey]sqlc.AgentInstance{key: inst},
			}
			st, base := mode.make(db)
			logs := &capturingLogHandler{}

			renewer := NewSandboxRenewer(st, []string{"opensandbox"}, func(context.Context, provider.Instance) error {
				return boom
			}, slog.New(logs))

			if err := renewer.RenewOnce(context.Background()); err != nil {
				t.Fatalf("RenewOnce: %v", err)
			}
			if base.withTxCalls.Load() != 0 {
				t.Fatalf("withTxCalls = %d, want 0 for non-paused renew error", base.withTxCalls.Load())
			}
			recs := logs.snapshot()
			if len(recs) != 1 || recs[0].level != slog.LevelWarn ||
				recs[0].msg != "renew sandbox" ||
				recs[0].attrs["instance_id"] != inst.ID ||
				recs[0].attrs["tenant_id"] != inst.TenantID ||
				recs[0].attrs["target_id"] != pausedTargetID ||
				!strings.Contains(recs[0].attrs["error"], boom.Error()) {
				t.Fatalf("unexpected warn log records: %+v", recs)
			}
		})
	}
}

func TestSandboxRenewer_ContextCancellationStopsDispatch(t *testing.T) {
	t.Parallel()

	const totalRows = 40
	for _, mode := range sandboxRenewStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			rows, instances := makeRunningSandboxFixture(totalRows)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			release := make(chan struct{})
			var started atomic.Int64
			var once sync.Once

			db := &sandboxRenewFakeDB{
				listRows:  rows,
				instances: instances,
			}
			st, _ := mode.make(db)
			renewer := NewSandboxRenewer(st, []string{"opensandbox"}, func(_ context.Context, _ provider.Instance) error {
				if started.Add(1) == sandboxRenewConcurrency {
					once.Do(func() {
						cancel()
						close(release)
					})
				}
				<-release
				return nil
			}, slog.New(slog.NewTextHandler(io.Discard, nil)))

			if err := renewer.RenewOnce(ctx); err != nil {
				t.Fatalf("RenewOnce: %v", err)
			}
			if got := db.getCalls.Load(); got >= totalRows {
				t.Fatalf("expected context cancellation to stop dispatching remaining rows, got getCalls=%d (totalRows=%d)", got, totalRows)
			}
			if got := started.Load(); got < sandboxRenewConcurrency || got > sandboxRenewConcurrency+1 {
				t.Fatalf("started renew calls = %d, want %d..%d", got, sandboxRenewConcurrency, sandboxRenewConcurrency+1)
			}
		})
	}
}

func BenchmarkSandboxRenew(b *testing.B) {
	const numSandboxes = 50
	rows, instances := makeRunningSandboxFixture(numSandboxes)
	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	noopRenew := func(context.Context, provider.Instance) error { return nil }

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			b.Run("Before_WithScope_3Plus3NRTTs", func(b *testing.B) {
				db := &sandboxRenewFakeDB{
					listRows:    rows,
					instances:   instances,
					skipHistory: true,
				}
				st := &sandboxRenewFallbackStore{
					sandboxRenewBaseStore: sandboxRenewBaseStore{
						db:          db,
						rttDelay:    rtt.delay,
						skipHistory: true,
					},
				}
				renewer := NewSandboxRenewer(st, []string{"opensandbox"}, noopRenew, discardLogger)
				ctx := context.Background()

				b.ResetTimer()
				for range b.N {
					if err := renewer.RenewOnce(ctx); err != nil {
						b.Fatalf("RenewOnce: %v", err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
				b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			})

			b.Run("After_WithScopeReadBatch_1PlusNRTTs", func(b *testing.B) {
				db := &sandboxRenewFakeDB{
					listRows:    rows,
					instances:   instances,
					skipHistory: true,
				}
				st := &sandboxRenewBatchStore{
					sandboxRenewBaseStore: sandboxRenewBaseStore{
						db:          db,
						rttDelay:    rtt.delay,
						skipHistory: true,
					},
				}
				renewer := NewSandboxRenewer(st, []string{"opensandbox"}, noopRenew, discardLogger)
				ctx := context.Background()

				b.ResetTimer()
				for range b.N {
					if err := renewer.RenewOnce(ctx); err != nil {
						b.Fatalf("RenewOnce: %v", err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
				b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			})
		})
	}
}
