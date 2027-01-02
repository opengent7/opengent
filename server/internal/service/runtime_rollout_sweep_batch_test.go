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

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

type rolloutSweepRow struct {
	val         any
	err         error
	rowsScanned *atomic.Int64
	colsDecoded *atomic.Int64
}

func (r rolloutSweepRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if r.rowsScanned != nil {
		r.rowsScanned.Add(1)
	}
	if r.colsDecoded != nil {
		r.colsDecoded.Add(int64(len(dest)))
	}
	return scanStructFields(r.val, dest...)
}

type countingStructRows[T any] struct {
	inner       structRows[T]
	rowsScanned *atomic.Int64
	colsDecoded *atomic.Int64
}

func (r *countingStructRows[T]) Close()     { r.inner.Close() }
func (r *countingStructRows[T]) Err() error { return r.inner.Err() }

func (r *countingStructRows[T]) CommandTag() pgconn.CommandTag                { return r.inner.CommandTag() }
func (r *countingStructRows[T]) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *countingStructRows[T]) RawValues() [][]byte                          { return nil }
func (r *countingStructRows[T]) Conn() *pgx.Conn                              { return nil }
func (r *countingStructRows[T]) TypeMap() *pgtype.Map                         { return nil }
func (r *countingStructRows[T]) Next() bool                                   { return r.inner.Next() }
func (r *countingStructRows[T]) Values() ([]any, error)                       { return nil, nil }
func (r *countingStructRows[T]) Scan(dest ...any) error {
	if r.rowsScanned != nil {
		r.rowsScanned.Add(1)
	}
	if r.colsDecoded != nil {
		r.colsDecoded.Add(int64(len(dest)))
	}
	return r.inner.Scan(dest...)
}

type runtimeRolloutSweepFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	discoveryOverride *sqlc.GetRuntimeRolloutSweepDiscoveryRow
	discoveryErr      error
	blockedRows       []sqlc.AgentInstance
	blockedErr        error
	cancelledRows     []sqlc.RuntimeRolloutInstance
	cancelledErr      error
	failedBuildsRows  []sqlc.ListUnnotifiedFailedAutoBuildsRow
	failedBuildsFn    func(call int64) ([]sqlc.ListUnnotifiedFailedAutoBuildsRow, error)
	whenIdleRows      []sqlc.AgentInstance
	whenIdleErr       error
	rollingBackRows   []sqlc.RuntimeRollout
	rollingBackErr    error
	openRollout       *sqlc.RuntimeRollout
	openRolloutErr    error
	clearFailedRows   []sqlc.ClearFailedRolloutChangesRow
	clearFailedErr    error
	lockedRollouts    map[string]sqlc.RuntimeRollout
	forwardRowsByID   map[string][]sqlc.RuntimeRolloutInstance
	rollbackRowsByID  map[string][]sqlc.RuntimeRolloutInstance
	lockedInstances   map[string]sqlc.AgentInstance

	queries             atomic.Int64
	rowsScanned         atomic.Int64
	colsDecoded         atomic.Int64
	discoveryCalls      atomic.Int64
	blockedCalls        atomic.Int64
	cancelledCalls      atomic.Int64
	failedBuildsCalls   atomic.Int64
	whenIdleCalls       atomic.Int64
	rollingBackCalls    atomic.Int64
	openRolloutCalls    atomic.Int64
	clearFailedCalls    atomic.Int64
	lockInstanceCalls   atomic.Int64
	lockRolloutCalls    atomic.Int64
	listForwardCalls    atomic.Int64
	listRollbackInstN   atomic.Int64
	markBuildNotified   atomic.Int64
	updateStateSeqCalls atomic.Int64
	auditInsertCalls    atomic.Int64

	queryOrder        []string
	blockedArgs       [][]any
	cancelledArgs     [][]any
	whenIdleArgs      [][]any
	clearFailedArgs   [][]any
	lockedRolloutIDs  []string
	lockedInstanceIDs []string
	notifiedBuildIDs  []string
	auditActions      []string
}

func (d *runtimeRolloutSweepFakeDB) resetCounters() {
	d.queries.Store(0)
	d.rowsScanned.Store(0)
	d.colsDecoded.Store(0)
	d.discoveryCalls.Store(0)
	d.blockedCalls.Store(0)
	d.cancelledCalls.Store(0)
	d.failedBuildsCalls.Store(0)
	d.whenIdleCalls.Store(0)
	d.rollingBackCalls.Store(0)
	d.openRolloutCalls.Store(0)
	d.clearFailedCalls.Store(0)
	d.mu.Lock()
	d.queryOrder = d.queryOrder[:0]
	d.blockedArgs = d.blockedArgs[:0]
	d.cancelledArgs = d.cancelledArgs[:0]
	d.whenIdleArgs = d.whenIdleArgs[:0]
	d.clearFailedArgs = d.clearFailedArgs[:0]
	d.mu.Unlock()
}

func (d *runtimeRolloutSweepFakeDB) discoveryRow() sqlc.GetRuntimeRolloutSweepDiscoveryRow {
	if d.discoveryOverride != nil {
		return *d.discoveryOverride
	}
	return sqlc.GetRuntimeRolloutSweepDiscoveryRow{
		HasBlocked:          len(d.blockedRows) > 0,
		HasCancelled:        len(d.cancelledRows) > 0,
		HasFailedAutoBuilds: len(d.failedBuildsRows) > 0,
		HasWhenIdleImages:   len(d.whenIdleRows) > 0,
		HasRollingBack:      len(d.rollingBackRows) > 0,
		HasOpenRollout:      d.openRollout != nil,
	}
}

func (d *runtimeRolloutSweepFakeDB) record(name string) {
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	d.queryOrder = append(d.queryOrder, name)
	d.mu.Unlock()
}

func (d *runtimeRolloutSweepFakeDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	switch {
	case strings.HasPrefix(sql, "-- name: MarkImageBuildFailureNotified "):
		d.markBuildNotified.Add(1)
		d.record("MarkImageBuildFailureNotified")
		if len(args) >= 2 {
			d.mu.Lock()
			d.notifiedBuildIDs = append(d.notifiedBuildIDs, fmt.Sprint(args[1]))
			d.mu.Unlock()
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case strings.HasPrefix(sql, "-- name: UpdateRuntimeRolloutInstanceStateAndSeq "):
		d.updateStateSeqCalls.Add(1)
		d.record("UpdateRuntimeRolloutInstanceStateAndSeq")
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case strings.HasPrefix(sql, "-- name: InsertAuditLog "):
		d.auditInsertCalls.Add(1)
		d.record("InsertAuditLog")
		if len(args) >= 8 {
			d.mu.Lock()
			d.auditActions = append(d.auditActions, fmt.Sprint(args[7]))
			d.mu.Unlock()
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
	}
}

func (d *runtimeRolloutSweepFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	switch {
	case strings.HasPrefix(sql, "-- name: ListBlockedRuntimeInstances "):
		d.blockedCalls.Add(1)
		d.record("ListBlockedRuntimeInstances")

		if !d.skipHistory {
			d.mu.Lock()
			d.blockedArgs = append(d.blockedArgs, append([]any(nil), args...))
			d.mu.Unlock()
		}

		if d.blockedErr != nil {
			return nil, d.blockedErr
		}
		return &countingStructRows[sqlc.AgentInstance]{
			inner:       structRows[sqlc.AgentInstance]{rows: d.blockedRows, idx: -1},
			rowsScanned: &d.rowsScanned,
			colsDecoded: &d.colsDecoded,
		}, nil

	case strings.HasPrefix(sql, "-- name: ListCancelledRolloutChanges "):
		d.cancelledCalls.Add(1)
		d.record("ListCancelledRolloutChanges")

		if !d.skipHistory {
			d.mu.Lock()
			d.cancelledArgs = append(d.cancelledArgs, append([]any(nil), args...))
			d.mu.Unlock()
		}

		if d.cancelledErr != nil {
			return nil, d.cancelledErr
		}
		return &countingStructRows[sqlc.RuntimeRolloutInstance]{
			inner:       structRows[sqlc.RuntimeRolloutInstance]{rows: d.cancelledRows, idx: -1},
			rowsScanned: &d.rowsScanned,
			colsDecoded: &d.colsDecoded,
		}, nil

	case strings.HasPrefix(sql, "-- name: ListUnnotifiedFailedAutoBuilds "):
		call := d.failedBuildsCalls.Add(1)
		d.record("ListUnnotifiedFailedAutoBuilds")
		if d.failedBuildsFn != nil {
			rows, err := d.failedBuildsFn(call)
			if err != nil {
				return nil, err
			}
			return &countingStructRows[sqlc.ListUnnotifiedFailedAutoBuildsRow]{
				inner:       structRows[sqlc.ListUnnotifiedFailedAutoBuildsRow]{rows: rows, idx: -1},
				rowsScanned: &d.rowsScanned,
				colsDecoded: &d.colsDecoded,
			}, nil
		}
		return &countingStructRows[sqlc.ListUnnotifiedFailedAutoBuildsRow]{
			inner:       structRows[sqlc.ListUnnotifiedFailedAutoBuildsRow]{rows: d.failedBuildsRows, idx: -1},
			rowsScanned: &d.rowsScanned,
			colsDecoded: &d.colsDecoded,
		}, nil

	case strings.HasPrefix(sql, "-- name: MarkImageBuildFailuresNotifiedBatch "):
		d.markBuildNotified.Add(1)
		d.record("MarkImageBuildFailuresNotifiedBatch")
		var claimed []string
		if len(args) >= 3 {
			idsArg, _ := args[2].([]string)
			claimed = append(claimed, idsArg...)
			d.mu.Lock()
			d.notifiedBuildIDs = append(d.notifiedBuildIDs, idsArg...)
			d.mu.Unlock()
		}
		return &stringRows{rows: claimed, idx: -1}, nil

	case strings.HasPrefix(sql, "-- name: ListWhenIdleImageInstances "):
		d.whenIdleCalls.Add(1)
		d.record("ListWhenIdleImageInstances")

		if !d.skipHistory {
			d.mu.Lock()
			d.whenIdleArgs = append(d.whenIdleArgs, append([]any(nil), args...))
			d.mu.Unlock()
		}

		if d.whenIdleErr != nil {
			return nil, d.whenIdleErr
		}
		return &countingStructRows[sqlc.AgentInstance]{
			inner:       structRows[sqlc.AgentInstance]{rows: d.whenIdleRows, idx: -1},
			rowsScanned: &d.rowsScanned,
			colsDecoded: &d.colsDecoded,
		}, nil

	case strings.HasPrefix(sql, "-- name: ListRollingBackRuntimeRollouts "):
		d.rollingBackCalls.Add(1)
		d.record("ListRollingBackRuntimeRollouts")
		if d.rollingBackErr != nil {
			return nil, d.rollingBackErr
		}
		return &countingStructRows[sqlc.RuntimeRollout]{
			inner:       structRows[sqlc.RuntimeRollout]{rows: d.rollingBackRows, idx: -1},
			rowsScanned: &d.rowsScanned,
			colsDecoded: &d.colsDecoded,
		}, nil

	case strings.HasPrefix(sql, "-- name: ListRuntimeRolloutInstancesForRollout "):
		d.listRollbackInstN.Add(1)
		d.record("ListRuntimeRolloutInstancesForRollout")
		rolloutID := fmt.Sprint(args[1])
		return &countingStructRows[sqlc.RuntimeRolloutInstance]{
			inner:       structRows[sqlc.RuntimeRolloutInstance]{rows: d.rollbackRowsByID[rolloutID], idx: -1},
			rowsScanned: &d.rowsScanned,
			colsDecoded: &d.colsDecoded,
		}, nil

	case strings.HasPrefix(sql, "-- name: ClearFailedRolloutChanges "):
		d.clearFailedCalls.Add(1)
		d.record("ClearFailedRolloutChanges")

		d.mu.Lock()
		d.clearFailedArgs = append(d.clearFailedArgs, append([]any(nil), args...))
		d.mu.Unlock()

		if d.clearFailedErr != nil {
			return nil, d.clearFailedErr
		}
		return &countingStructRows[sqlc.ClearFailedRolloutChangesRow]{
			inner:       structRows[sqlc.ClearFailedRolloutChangesRow]{rows: d.clearFailedRows, idx: -1},
			rowsScanned: &d.rowsScanned,
			colsDecoded: &d.colsDecoded,
		}, nil

	case strings.HasPrefix(sql, "-- name: ListForwardRolloutChanges "):
		d.listForwardCalls.Add(1)
		d.record("ListForwardRolloutChanges")
		rolloutID := fmt.Sprint(args[1])
		return &countingStructRows[sqlc.RuntimeRolloutInstance]{
			inner:       structRows[sqlc.RuntimeRolloutInstance]{rows: d.forwardRowsByID[rolloutID], idx: -1},
			rowsScanned: &d.rowsScanned,
			colsDecoded: &d.colsDecoded,
		}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (d *runtimeRolloutSweepFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	d.queries.Add(1)
	switch {
	case strings.HasPrefix(sql, "-- name: GetRuntimeRolloutSweepDiscovery "):
		d.discoveryCalls.Add(1)
		d.record("GetRuntimeRolloutSweepDiscovery")
		if d.discoveryErr != nil {
			return rolloutSweepRow{err: d.discoveryErr}
		}
		return rolloutSweepRow{
			val:         d.discoveryRow(),
			rowsScanned: &d.rowsScanned,
			colsDecoded: &d.colsDecoded,
		}

	case strings.HasPrefix(sql, "-- name: GetOpenRuntimeRollout "):
		d.openRolloutCalls.Add(1)
		d.record("GetOpenRuntimeRollout")
		if d.openRolloutErr != nil {
			return rolloutSweepRow{err: d.openRolloutErr}
		}
		if d.openRollout == nil {
			return rolloutSweepRow{err: pgx.ErrNoRows}
		}
		return rolloutSweepRow{
			val:         *d.openRollout,
			rowsScanned: &d.rowsScanned,
			colsDecoded: &d.colsDecoded,
		}

	case strings.HasPrefix(sql, "-- name: LockInstance "):
		d.lockInstanceCalls.Add(1)
		d.record("LockInstance")
		id := fmt.Sprint(args[1])

		d.mu.Lock()
		d.lockedInstanceIDs = append(d.lockedInstanceIDs, id)
		d.mu.Unlock()

		if inst, ok := d.lockedInstances[id]; ok {
			return rolloutSweepRow{val: inst}
		}
		return rolloutSweepRow{err: pgx.ErrNoRows}

	case strings.HasPrefix(sql, "-- name: LockRuntimeRollout "):
		d.lockRolloutCalls.Add(1)
		d.record("LockRuntimeRollout")
		id := fmt.Sprint(args[0])

		d.mu.Lock()
		d.lockedRolloutIDs = append(d.lockedRolloutIDs, id)
		d.mu.Unlock()

		if r, ok := d.lockedRollouts[id]; ok {
			return rolloutSweepRow{val: r}
		}
		return rolloutSweepRow{err: pgx.ErrNoRows}

	default:
		return rolloutSweepRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

type runtimeRolloutSweepBaseStore struct {
	db *runtimeRolloutSweepFakeDB

	mu              sync.Mutex
	withScopeScopes []store.Scope
	withTxScopes    []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int

	withScopeCalls atomic.Int64
	withTxCalls    atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
}

func (s *runtimeRolloutSweepBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
}

func (s *runtimeRolloutSweepBaseStore) totalTxs() int64 {
	return s.batchCalls.Load() + s.withScopeCalls.Load() + s.withTxCalls.Load()
}

func (s *runtimeRolloutSweepBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *runtimeRolloutSweepBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *runtimeRolloutSweepBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)

	s.mu.Lock()
	s.withScopeScopes = append(s.withScopeScopes, scope)
	s.mu.Unlock()

	s.addRTT(1)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *runtimeRolloutSweepBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withTxCalls.Add(1)

	s.mu.Lock()
	s.withTxScopes = append(s.withTxScopes, scope)
	s.mu.Unlock()

	s.addRTT(1)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.addRTT(1) }}), nil)
	s.addRTT(1)
	return err
}

type runtimeRolloutSweepFallbackStore struct {
	runtimeRolloutSweepBaseStore
}

type runtimeRolloutSweepBatchStore struct {
	runtimeRolloutSweepBaseStore
	directBatchErr func(scope store.Scope) error
}

func (s *runtimeRolloutSweepBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	return storetest.RunReadBatch(s.db, func(_ []storetest.CapturedQuery) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("begin tx: %w", err)
		}
		s.batchCalls.Add(1)

		if !s.db.skipHistory {
			s.mu.Lock()
			s.batchScopes = append(s.batchScopes, scope)
			s.batchStepCounts = append(s.batchStepCounts, len(steps))
			s.mu.Unlock()
		}

		s.addRTT(1)
		if s.directBatchErr != nil {
			if err := s.directBatchErr(scope); err != nil {
				return err
			}
		}
		return nil
	}, steps...)
}

type rolloutSweepStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *runtimeRolloutSweepFakeDB) (Store, *runtimeRolloutSweepBaseStore)
}

func rolloutSweepStoreModes() []rolloutSweepStoreMode {
	return []rolloutSweepStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *runtimeRolloutSweepFakeDB) (Store, *runtimeRolloutSweepBaseStore) {
				st := &runtimeRolloutSweepBatchStore{runtimeRolloutSweepBaseStore: runtimeRolloutSweepBaseStore{db: db}}
				return st, &st.runtimeRolloutSweepBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			make: func(db *runtimeRolloutSweepFakeDB) (Store, *runtimeRolloutSweepBaseStore) {
				st := &runtimeRolloutSweepFallbackStore{runtimeRolloutSweepBaseStore: runtimeRolloutSweepBaseStore{db: db}}
				return st, &st.runtimeRolloutSweepBaseStore
			},
		},
	}
}

func newTestRolloutSweepService(st Store) *RuntimeRolloutService {
	return &RuntimeRolloutService{
		store: st,
		audit: audit.NewRecorder(clock.Real{}),
	}
}

func legacyPrefetchSweepDiscovery(ctx context.Context, st Store) (runtimeRolloutSweepPrefetch, bool) {
	var p runtimeRolloutSweepPrefetch
	err := withScopeReadBatch(ctx, st, store.Scope{Platform: true, ReadOnly: true},
		func(q *sqlc.Queries) error {
			rows, err := q.ListBlockedRuntimeInstances(ctx, sqlc.ListBlockedRuntimeInstancesParams{AfterID: "", MaxRows: runtimeRolloutBatch})
			if err != nil {
				return err
			}
			p.hasBlocked = len(rows) > 0
			return nil
		},
		func(q *sqlc.Queries) error {
			rows, err := q.ListCancelledRolloutChanges(ctx, sqlc.ListCancelledRolloutChangesParams{MaxRows: runtimeRolloutBatch})
			if err != nil {
				return err
			}
			p.hasCancelled = len(rows) > 0
			return nil
		},
		func(q *sqlc.Queries) error {
			rows, err := q.ListUnnotifiedFailedAutoBuilds(ctx)
			if err != nil {
				return err
			}
			p.hasFailedAutoBuilds = len(rows) > 0
			return nil
		},
		func(q *sqlc.Queries) error {
			rows, err := q.ListWhenIdleImageInstances(ctx, sqlc.ListWhenIdleImageInstancesParams{AfterID: "", MaxRows: runtimeRolloutBatch})
			if err != nil {
				return err
			}
			p.hasWhenIdleImages = len(rows) > 0
			return nil
		},
		func(q *sqlc.Queries) error {
			rows, err := q.ListRollingBackRuntimeRollouts(ctx)
			if err != nil {
				return err
			}
			p.hasRollingBack = len(rows) > 0
			return nil
		},
		func(q *sqlc.Queries) error {
			_, err := q.GetOpenRuntimeRollout(ctx)
			if errors.Is(err, pgx.ErrNoRows) {
				p.hasOpenRollout = false
				return nil
			}
			if err != nil {
				return err
			}
			p.hasOpenRollout = true
			return nil
		},
	)
	if err != nil {
		return runtimeRolloutSweepPrefetch{}, false
	}
	return p, true
}

func makePopulatedSweepDiscoveryFakeDB() *runtimeRolloutSweepFakeDB {
	blocked := make([]sqlc.AgentInstance, runtimeRolloutBatch)
	for i := range blocked {
		blocked[i] = sqlc.AgentInstance{ID: fmt.Sprintf("ins_blk_%03d", i), TenantID: "tnt_1", State: "running"}
	}
	cancelled := make([]sqlc.RuntimeRolloutInstance, runtimeRolloutBatch)
	for i := range cancelled {
		cancelled[i] = sqlc.RuntimeRolloutInstance{
			TenantID: "tnt_1", RolloutID: "rro_cancel_1", InstanceID: fmt.Sprintf("ins_can_%03d", i), Status: "pending",
		}
	}
	failedBuilds := make([]sqlc.ListUnnotifiedFailedAutoBuildsRow, 100)
	for i := range failedBuilds {
		failedBuilds[i] = sqlc.ListUnnotifiedFailedAutoBuildsRow{
			ID: fmt.Sprintf("cib_fail_%03d", i), TenantID: "tnt_1", CustomImageID: "cim_1", RuntimeVersionID: "rtv_2",
		}
	}
	whenIdle := make([]sqlc.AgentInstance, runtimeRolloutBatch)
	for i := range whenIdle {
		whenIdle[i] = sqlc.AgentInstance{ID: fmt.Sprintf("ins_idle_%03d", i), TenantID: "tnt_1", State: "running"}
	}
	rollingBack := make([]sqlc.RuntimeRollout, 5)
	for i := range rollingBack {
		rollingBack[i] = sqlc.RuntimeRollout{ID: fmt.Sprintf("rro_rb_%02d", i), RollbackStatus: "rolling_back"}
	}
	open := sqlc.RuntimeRollout{ID: "rro_open_1", RuntimeVersionID: "rtv_2", Status: "active"}
	return &runtimeRolloutSweepFakeDB{
		blockedRows:      blocked,
		cancelledRows:    cancelled,
		failedBuildsRows: failedBuilds,
		whenIdleRows:     whenIdle,
		rollingBackRows:  rollingBack,
		openRollout:      &open,
	}
}

func TestRuntimeRolloutSweepBatchIdle(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, mode := range rolloutSweepStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			db := &runtimeRolloutSweepFakeDB{}
			st, base := mode.make(db)
			svc := newTestRolloutSweepService(st)

			if err := svc.Sweep(t.Context(), now); err != nil {
				t.Fatalf("Sweep idle: %v", err)
			}

			wantOrder := []string{
				"GetRuntimeRolloutSweepDiscovery",
				"ClearFailedRolloutChanges",
			}
			if !reflect.DeepEqual(db.queryOrder, wantOrder) {
				t.Fatalf("queryOrder = %v, want %v", db.queryOrder, wantOrder)
			}
			if got := db.queries.Load(); got != 2 {
				t.Fatalf("queries = %d, want 2 (1 EXISTS discovery + Phase 7)", got)
			}
			if got := db.discoveryCalls.Load(); got != 1 {
				t.Fatalf("GetRuntimeRolloutSweepDiscovery calls = %d, want 1", got)
			}
			if got := db.rowsScanned.Load(); got != 1 {
				t.Fatalf("rowsScanned = %d, want 1 (single 6-bool discovery row)", got)
			}
			if got := db.colsDecoded.Load(); got != 6 {
				t.Fatalf("colsDecoded = %d, want 6", got)
			}
			if db.blockedCalls.Load() != 0 || db.cancelledCalls.Load() != 0 || db.failedBuildsCalls.Load() != 0 ||
				db.whenIdleCalls.Load() != 0 || db.rollingBackCalls.Load() != 0 || db.openRolloutCalls.Load() != 0 {
				t.Fatalf("idle sweep must not issue discarded list queries: blocked=%d cancelled=%d builds=%d whenIdle=%d rollingBack=%d open=%d",
					db.blockedCalls.Load(), db.cancelledCalls.Load(), db.failedBuildsCalls.Load(),
					db.whenIdleCalls.Load(), db.rollingBackCalls.Load(), db.openRolloutCalls.Load())
			}
			if want := [][]any{{"", int32(runtimeRolloutBatch)}}; !reflect.DeepEqual(db.clearFailedArgs, want) {
				t.Fatalf("clearFailedArgs = %#v, want %#v", db.clearFailedArgs, want)
			}

			if got := base.totalTxs(); got != 2 {
				t.Fatalf("txs = %d, want 2", got)
			}
			if mode.usesBatch {
				if got := base.batchCalls.Load(); got != 1 {
					t.Fatalf("batchCalls = %d, want 1", got)
				}
				if got := base.withScopeCalls.Load(); got != 1 {
					t.Fatalf("withScopeCalls = %d, want 1", got)
				}
				if got := base.rtts.Load(); got != 4 {
					t.Fatalf("rtts = %d, want 4 (1-RTT single-query discovery + 3-RTT Phase 7)", got)
				}
				if want := []store.Scope{{Platform: true, ReadOnly: true}}; !reflect.DeepEqual(base.batchScopes, want) {
					t.Fatalf("batchScopes = %+v, want %+v", base.batchScopes, want)
				}
				if want := []int{1}; !reflect.DeepEqual(base.batchStepCounts, want) {
					t.Fatalf("batchStepCounts = %v, want %v", base.batchStepCounts, want)
				}
				if want := []store.Scope{{Platform: true}}; !reflect.DeepEqual(base.withScopeScopes, want) {
					t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, want)
				}
			} else {
				if got := base.batchCalls.Load(); got != 0 {
					t.Fatalf("batchCalls = %d, want 0", got)
				}
				if got := base.withScopeCalls.Load(); got != 2 {
					t.Fatalf("withScopeCalls = %d, want 2", got)
				}
				if got := base.rtts.Load(); got != 6 {
					t.Fatalf("rtts = %d, want 6 (3-RTT single-query discovery tx + 3-RTT Phase 7)", got)
				}
				wantScopes := []store.Scope{
					{Platform: true, ReadOnly: true},
					{Platform: true},
				}
				if !reflect.DeepEqual(base.withScopeScopes, wantScopes) {
					t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, wantScopes)
				}
			}
		})
	}
}

func TestRuntimeRolloutSweepPrefetchDiscoveryBooleanParityAndRowBudget(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		make func() *runtimeRolloutSweepFakeDB
		want runtimeRolloutSweepPrefetch
	}{
		{
			name: "empty",
			make: func() *runtimeRolloutSweepFakeDB { return &runtimeRolloutSweepFakeDB{} },
			want: runtimeRolloutSweepPrefetch{},
		},
		{
			name: "blocked-only",
			make: func() *runtimeRolloutSweepFakeDB {
				return &runtimeRolloutSweepFakeDB{
					blockedRows: []sqlc.AgentInstance{{ID: "ins_1", TenantID: "tnt_1", State: "running"}},
				}
			},
			want: runtimeRolloutSweepPrefetch{hasBlocked: true},
		},
		{
			name: "cancelled-only",
			make: func() *runtimeRolloutSweepFakeDB {
				return &runtimeRolloutSweepFakeDB{
					cancelledRows: []sqlc.RuntimeRolloutInstance{{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1"}},
				}
			},
			want: runtimeRolloutSweepPrefetch{hasCancelled: true},
		},
		{
			name: "failed-auto-builds-only",
			make: func() *runtimeRolloutSweepFakeDB {
				return &runtimeRolloutSweepFakeDB{
					failedBuildsRows: []sqlc.ListUnnotifiedFailedAutoBuildsRow{{ID: "cib_1", TenantID: "tnt_1"}},
				}
			},
			want: runtimeRolloutSweepPrefetch{hasFailedAutoBuilds: true},
		},
		{
			name: "when-idle-images-only",
			make: func() *runtimeRolloutSweepFakeDB {
				return &runtimeRolloutSweepFakeDB{
					whenIdleRows: []sqlc.AgentInstance{{ID: "ins_2", TenantID: "tnt_1", State: "running"}},
				}
			},
			want: runtimeRolloutSweepPrefetch{hasWhenIdleImages: true},
		},
		{
			name: "rolling-back-only",
			make: func() *runtimeRolloutSweepFakeDB {
				return &runtimeRolloutSweepFakeDB{
					rollingBackRows: []sqlc.RuntimeRollout{{ID: "rro_rb_1", RollbackStatus: "rolling_back"}},
				}
			},
			want: runtimeRolloutSweepPrefetch{hasRollingBack: true},
		},
		{
			name: "open-rollout-only",
			make: func() *runtimeRolloutSweepFakeDB {
				open := sqlc.RuntimeRollout{ID: "rro_open_1", Status: "active"}
				return &runtimeRolloutSweepFakeDB{openRollout: &open}
			},
			want: runtimeRolloutSweepPrefetch{hasOpenRollout: true},
		},
		{
			name: "all-populated-full-batches",
			make: makePopulatedSweepDiscoveryFakeDB,
			want: runtimeRolloutSweepPrefetch{
				hasBlocked:          true,
				hasCancelled:        true,
				hasFailedAutoBuilds: true,
				hasWhenIdleImages:   true,
				hasRollingBack:      true,
				hasOpenRollout:      true,
			},
		},
	}

	for _, mode := range rolloutSweepStoreModes() {
		for _, tc := range cases {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				legacyDB := tc.make()
				legacyStore, _ := mode.make(legacyDB)
				legacyPrefetch, legacyOK := legacyPrefetchSweepDiscovery(t.Context(), legacyStore)
				if !legacyOK {
					t.Fatal("legacyPrefetchSweepDiscovery failed")
				}

				db := tc.make()
				st, _ := mode.make(db)
				svc := newTestRolloutSweepService(st)
				got, ok := svc.prefetchSweepDiscovery(t.Context())
				if !ok {
					t.Fatal("prefetchSweepDiscovery returned ok=false")
				}
				if got != tc.want {
					t.Fatalf("prefetchSweepDiscovery = %+v, want %+v", got, tc.want)
				}
				if got != legacyPrefetch {
					t.Fatalf("prefetchSweepDiscovery = %+v diverged from legacy = %+v", got, legacyPrefetch)
				}
				if legacyDB.queries.Load() != 6 {
					t.Fatalf("legacy discovery queries = %d, want 6", legacyDB.queries.Load())
				}
				if db.queries.Load() != 1 {
					t.Fatalf("new discovery queries = %d, want 1", db.queries.Load())
				}
				if db.rowsScanned.Load() != 1 || db.colsDecoded.Load() != 6 {
					t.Fatalf("new discovery materialized rows=%d cols=%d, want rows=1 cols=6",
						db.rowsScanned.Load(), db.colsDecoded.Load())
				}
				if tc.name == "all-populated-full-batches" {
					wantLegacyRows := int64(2*runtimeRolloutBatch + runtimeRolloutBatch + 100 + 5 + 1)
					if legacyDB.rowsScanned.Load() != wantLegacyRows {
						t.Fatalf("legacy populated rowsScanned = %d, want %d", legacyDB.rowsScanned.Load(), wantLegacyRows)
					}
					agentCols := int64(reflect.TypeOf(sqlc.AgentInstance{}).NumField())
					rolloutInstCols := int64(reflect.TypeOf(sqlc.RuntimeRolloutInstance{}).NumField())
					buildCols := int64(reflect.TypeOf(sqlc.ListUnnotifiedFailedAutoBuildsRow{}).NumField())
					rolloutCols := int64(reflect.TypeOf(sqlc.RuntimeRollout{}).NumField())
					wantLegacyCols := int64(2*runtimeRolloutBatch)*agentCols +
						int64(runtimeRolloutBatch)*rolloutInstCols +
						100*buildCols +
						6*rolloutCols
					if legacyDB.colsDecoded.Load() != wantLegacyCols {
						t.Fatalf("legacy populated colsDecoded = %d, want %d", legacyDB.colsDecoded.Load(), wantLegacyCols)
					}
				}
			})
		}
	}
}

func TestRuntimeRolloutSweepPhaseSkipDispatchPerFlag(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name            string
		discovery       sqlc.GetRuntimeRolloutSweepDiscoveryRow
		wantBlocked     int64
		wantCancelled   int64
		wantFailedBuild int64
		wantWhenIdle    int64
		wantRollingBack int64
		wantOpen        int64
	}{
		{
			name:            "phase1-blocked-triggers-1-to-6",
			discovery:       sqlc.GetRuntimeRolloutSweepDiscoveryRow{HasBlocked: true},
			wantBlocked:     1,
			wantCancelled:   1,
			wantFailedBuild: 1,
			wantWhenIdle:    1,
			wantRollingBack: 1,
			wantOpen:        1,
		},
		{
			name:            "phase2-cancelled-skips-1",
			discovery:       sqlc.GetRuntimeRolloutSweepDiscoveryRow{HasCancelled: true},
			wantBlocked:     0,
			wantCancelled:   1,
			wantFailedBuild: 1,
			wantWhenIdle:    1,
			wantRollingBack: 1,
			wantOpen:        1,
		},
		{
			name:            "phase3-failed-builds-skips-1-to-2",
			discovery:       sqlc.GetRuntimeRolloutSweepDiscoveryRow{HasFailedAutoBuilds: true},
			wantBlocked:     0,
			wantCancelled:   0,
			wantFailedBuild: 1,
			wantWhenIdle:    1,
			wantRollingBack: 1,
			wantOpen:        1,
		},
		{
			name:            "phase4-when-idle-skips-1-to-3",
			discovery:       sqlc.GetRuntimeRolloutSweepDiscoveryRow{HasWhenIdleImages: true},
			wantBlocked:     0,
			wantCancelled:   0,
			wantFailedBuild: 0,
			wantWhenIdle:    1,
			wantRollingBack: 1,
			wantOpen:        1,
		},
		{
			name:            "phase5-rolling-back-skips-1-to-4",
			discovery:       sqlc.GetRuntimeRolloutSweepDiscoveryRow{HasRollingBack: true},
			wantBlocked:     0,
			wantCancelled:   0,
			wantFailedBuild: 0,
			wantWhenIdle:    0,
			wantRollingBack: 1,
			wantOpen:        1,
		},
		{
			name:            "phase6-open-rollout-skips-1-to-5",
			discovery:       sqlc.GetRuntimeRolloutSweepDiscoveryRow{HasOpenRollout: true},
			wantBlocked:     0,
			wantCancelled:   0,
			wantFailedBuild: 0,
			wantWhenIdle:    0,
			wantRollingBack: 0,
			wantOpen:        1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			d := tc.discovery
			db := &runtimeRolloutSweepFakeDB{discoveryOverride: &d}
			st := &runtimeRolloutSweepBatchStore{runtimeRolloutSweepBaseStore: runtimeRolloutSweepBaseStore{db: db}}
			svc := newTestRolloutSweepService(st)

			if err := svc.Sweep(t.Context(), now); err != nil {
				t.Fatalf("Sweep: %v", err)
			}
			if got := db.discoveryCalls.Load(); got != 1 {
				t.Fatalf("discoveryCalls = %d, want 1", got)
			}
			if got := db.blockedCalls.Load(); got != tc.wantBlocked {
				t.Fatalf("blockedCalls = %d, want %d", got, tc.wantBlocked)
			}
			if got := db.cancelledCalls.Load(); got != tc.wantCancelled {
				t.Fatalf("cancelledCalls = %d, want %d", got, tc.wantCancelled)
			}
			if got := db.failedBuildsCalls.Load(); got != tc.wantFailedBuild {
				t.Fatalf("failedBuildsCalls = %d, want %d", got, tc.wantFailedBuild)
			}
			if got := db.whenIdleCalls.Load(); got != tc.wantWhenIdle {
				t.Fatalf("whenIdleCalls = %d, want %d", got, tc.wantWhenIdle)
			}
			if got := db.rollingBackCalls.Load(); got != tc.wantRollingBack {
				t.Fatalf("rollingBackCalls = %d, want %d", got, tc.wantRollingBack)
			}
			if got := db.openRolloutCalls.Load(); got != tc.wantOpen {
				t.Fatalf("openRolloutCalls = %d, want %d", got, tc.wantOpen)
			}
			if got := db.clearFailedCalls.Load(); got != 1 {
				t.Fatalf("clearFailedCalls = %d, want 1", got)
			}
		})
	}
}

func TestRuntimeRolloutSweepBatchIdleStillRunsPhase7Cleanup(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, mode := range rolloutSweepStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			db := &runtimeRolloutSweepFakeDB{
				clearFailedRows: []sqlc.ClearFailedRolloutChangesRow{
					{
						TenantID:                  "tnt_1",
						ID:                        "ins_stale_1",
						RolloutID:                 "rro_1",
						PendingRuntimeVersionID:   pgtype.Text{String: "rtv_2", Valid: true},
						Status:                    "failed",
						RuntimeVersionMutationSeq: 9,
					},
				},
			}
			st, base := mode.make(db)
			svc := newTestRolloutSweepService(st)

			if err := svc.Sweep(t.Context(), now); err != nil {
				t.Fatalf("Sweep: %v", err)
			}
			if got := base.totalTxs(); got != 2 {
				t.Fatalf("txs = %d, want 2", got)
			}
			if got := db.discoveryCalls.Load(); got != 1 {
				t.Fatalf("discoveryCalls = %d, want 1", got)
			}
			if got := db.updateStateSeqCalls.Load(); got != 1 {
				t.Fatalf("UpdateRuntimeRolloutInstanceStateAndSeq calls = %d, want 1", got)
			}
			if got := db.auditInsertCalls.Load(); got != 1 {
				t.Fatalf("InsertAuditLog calls = %d, want 1", got)
			}
			if want := []string{"clearStaleRuntimeRolloutInstance"}; !reflect.DeepEqual(db.auditActions, want) {
				t.Fatalf("auditActions = %v, want %v", db.auditActions, want)
			}
		})
	}
}

func TestRuntimeRolloutSweepBatchPrefetchErrorOnPhase4Fallback(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	whenIdleBoom := errors.New("when-idle db boom")

	for _, mode := range rolloutSweepStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			db := &runtimeRolloutSweepFakeDB{
				discoveryErr: errors.New("discovery db boom"),
				blockedRows: []sqlc.AgentInstance{
					{ID: "ins_blocked_1", TenantID: "tnt_1", State: "running"},
				},
				whenIdleErr: whenIdleBoom,
			}
			st, base := mode.make(db)
			svc := newTestRolloutSweepService(st)

			err := svc.Sweep(t.Context(), now)
			if !errors.Is(err, whenIdleBoom) {
				t.Fatalf("Sweep err = %v, want errors.Is(%v)", err, whenIdleBoom)
			}
			if !strings.Contains(err.Error(), "list when-idle image instances:") {
				t.Fatalf("Sweep err = %q, want original Phase 4 error wrapping", err.Error())
			}

			if got := db.discoveryCalls.Load(); got != 1 {
				t.Fatalf("GetRuntimeRolloutSweepDiscovery calls = %d, want 1", got)
			}
			if got := db.blockedCalls.Load(); got != 1 {
				t.Fatalf("ListBlockedRuntimeInstances calls = %d, want 1 (fallback Phase 1 only)", got)
			}
			if got := db.lockInstanceCalls.Load(); got != 1 {
				t.Fatalf("LockInstance calls = %d, want 1 (Phase 1 processed blocked instance)", got)
			}
			if want := []string{"ins_blocked_1"}; !reflect.DeepEqual(db.lockedInstanceIDs, want) {
				t.Fatalf("lockedInstanceIDs = %v, want %v", db.lockedInstanceIDs, want)
			}
			if got := db.cancelledCalls.Load(); got != 1 {
				t.Fatalf("ListCancelledRolloutChanges calls = %d, want 1 (fallback Phase 2 only)", got)
			}
			if got := db.failedBuildsCalls.Load(); got != 1 {
				t.Fatalf("ListUnnotifiedFailedAutoBuilds calls = %d, want 1 (fallback Phase 3 only)", got)
			}
			if got := db.whenIdleCalls.Load(); got != 1 {
				t.Fatalf("ListWhenIdleImageInstances calls = %d, want 1 (fallback Phase 4 only)", got)
			}
			if got := db.rollingBackCalls.Load(); got != 0 {
				t.Fatalf("ListRollingBackRuntimeRollouts calls = %d, want 0 (aborted on step 4)", got)
			}
			if got := db.openRolloutCalls.Load(); got != 0 {
				t.Fatalf("GetOpenRuntimeRollout calls = %d, want 0 (aborted on step 4)", got)
			}
			if got := db.clearFailedCalls.Load(); got != 0 {
				t.Fatalf("ClearFailedRolloutChanges calls = %d, want 0 (Phase 7 must not be reached)", got)
			}
			if wantTxScopes := []store.Scope{{TenantID: "tnt_1"}}; !reflect.DeepEqual(base.withTxScopes, wantTxScopes) {
				t.Fatalf("withTxScopes = %+v, want %+v", base.withTxScopes, wantTxScopes)
			}
		})
	}
}

func TestRuntimeRolloutSweepBatchOpenRolloutDBErrorNotSwallowed(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	openBoom := errors.New("open rollout query failed")

	for _, mode := range rolloutSweepStoreModes() {
		t.Run(mode.name+"/discovery-error-fallback", func(t *testing.T) {
			t.Parallel()

			db := &runtimeRolloutSweepFakeDB{
				discoveryErr:   openBoom,
				openRolloutErr: openBoom,
			}
			st, _ := mode.make(db)
			svc := newTestRolloutSweepService(st)

			err := svc.Sweep(t.Context(), now)
			if !errors.Is(err, openBoom) {
				t.Fatalf("Sweep err = %v, want errors.Is(%v)", err, openBoom)
			}
			if got := db.discoveryCalls.Load(); got != 1 {
				t.Fatalf("GetRuntimeRolloutSweepDiscovery calls = %d, want 1", got)
			}
			if got := db.openRolloutCalls.Load(); got != 1 {
				t.Fatalf("GetOpenRuntimeRollout calls = %d, want 1 (fallback Phase 6)", got)
			}
			if got := db.clearFailedCalls.Load(); got != 0 {
				t.Fatalf("ClearFailedRolloutChanges calls = %d, want 0 (Phase 7 must not run on Phase 6 error)", got)
			}
		})

		t.Run(mode.name+"/discovery-flagged-phase6-error", func(t *testing.T) {
			t.Parallel()

			override := sqlc.GetRuntimeRolloutSweepDiscoveryRow{HasOpenRollout: true}
			db := &runtimeRolloutSweepFakeDB{
				discoveryOverride: &override,
				openRolloutErr:    openBoom,
			}
			st, _ := mode.make(db)
			svc := newTestRolloutSweepService(st)

			err := svc.Sweep(t.Context(), now)
			if !errors.Is(err, openBoom) {
				t.Fatalf("Sweep err = %v, want errors.Is(%v)", err, openBoom)
			}
			if got := db.blockedCalls.Load(); got != 0 {
				t.Fatalf("blockedCalls = %d, want 0", got)
			}
			if got := db.openRolloutCalls.Load(); got != 1 {
				t.Fatalf("GetOpenRuntimeRollout calls = %d, want 1", got)
			}
			if got := db.clearFailedCalls.Load(); got != 0 {
				t.Fatalf("ClearFailedRolloutChanges calls = %d, want 0", got)
			}
		})
	}
}

func TestRuntimeRolloutSweepBatchTransientPrefetchErrorFallbackSucceeds(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	db := &runtimeRolloutSweepFakeDB{}
	var failedPrefetch atomic.Bool
	st := &runtimeRolloutSweepBatchStore{
		runtimeRolloutSweepBaseStore: runtimeRolloutSweepBaseStore{db: db},
		directBatchErr: func(store.Scope) error {
			if failedPrefetch.CompareAndSwap(false, true) {
				return errors.New("transient read-batch error")
			}
			return nil
		},
	}
	svc := newTestRolloutSweepService(st)

	if err := svc.Sweep(t.Context(), now); err != nil {
		t.Fatalf("Sweep with transient batch error: %v", err)
	}
	if got := st.batchCalls.Load(); got != 4 {
		t.Fatalf("batchCalls = %d, want 4 (1 failed prefetch + 3 read-batch fallback phases)", got)
	}
	if got := st.withScopeCalls.Load(); got != 4 {
		t.Fatalf("withScopeCalls = %d, want 4 (remaining sequential fallback phases)", got)
	}
	if got := db.clearFailedCalls.Load(); got != 1 {
		t.Fatalf("ClearFailedRolloutChanges calls = %d, want 1", got)
	}
}

func TestRuntimeRolloutSweepBatchPhase2MutatedRequeriesLaterPhases(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, mode := range rolloutSweepStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			db := &runtimeRolloutSweepFakeDB{
				cancelledRows: []sqlc.RuntimeRolloutInstance{
					{TenantID: "tnt_c1", RolloutID: "rro_c1", InstanceID: "ins_c1", Status: "pending"},
				},
				lockedRollouts: map[string]sqlc.RuntimeRollout{
					"rro_c1": {ID: "rro_c1", Status: "completed"},
				},
				failedBuildsFn: func(_ int64) ([]sqlc.ListUnnotifiedFailedAutoBuildsRow, error) {
					return []sqlc.ListUnnotifiedFailedAutoBuildsRow{
						{ID: "bld_live_1", TenantID: "tnt_b1", CustomImageID: "img_1", RuntimeVersionID: "rtv_2"},
					}, nil
				},
			}
			st, _ := mode.make(db)
			svc := newTestRolloutSweepService(st)

			if err := svc.Sweep(t.Context(), now); err != nil {
				t.Fatalf("Sweep: %v", err)
			}

			if got := db.discoveryCalls.Load(); got != 1 {
				t.Fatalf("GetRuntimeRolloutSweepDiscovery calls = %d, want 1", got)
			}
			if got := db.blockedCalls.Load(); got != 0 {
				t.Fatalf("ListBlockedRuntimeInstances calls = %d, want 0 (Phase 1 skipped via EXISTS discovery)", got)
			}
			if got := db.cancelledCalls.Load(); got != 1 {
				t.Fatalf("ListCancelledRolloutChanges calls = %d, want 1 (live Phase 2 only)", got)
			}
			if want := []string{"rro_c1"}; !reflect.DeepEqual(db.lockedRolloutIDs, want) {
				t.Fatalf("lockedRolloutIDs = %v, want %v", db.lockedRolloutIDs, want)
			}
			if got := db.failedBuildsCalls.Load(); got != 1 {
				t.Fatalf("ListUnnotifiedFailedAutoBuilds calls = %d, want 1 (live query after mutated=true)", got)
			}
			if want := []string{"bld_live_1"}; !reflect.DeepEqual(db.notifiedBuildIDs, want) {
				t.Fatalf("notifiedBuildIDs = %v, want %v (Phase 3 must process live rows)", db.notifiedBuildIDs, want)
			}
			if got := db.whenIdleCalls.Load(); got != 1 {
				t.Fatalf("ListWhenIdleImageInstances calls = %d, want 1 (live query after mutated=true)", got)
			}
			if got := db.rollingBackCalls.Load(); got != 1 {
				t.Fatalf("ListRollingBackRuntimeRollouts calls = %d, want 1 (live query after mutated=true)", got)
			}
			if got := db.openRolloutCalls.Load(); got != 1 {
				t.Fatalf("GetOpenRuntimeRollout calls = %d, want 1 (live query after mutated=true)", got)
			}
			if got := db.clearFailedCalls.Load(); got != 1 {
				t.Fatalf("ClearFailedRolloutChanges calls = %d, want 1", got)
			}
		})
	}
}

func TestRuntimeRolloutSweepBatchOpenRolloutOnlySkipsPhases1To5(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, mode := range rolloutSweepStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			open := sqlc.RuntimeRollout{
				ID:               "rro_open_1",
				RuntimeVersionID: "rtv_2",
				Status:           "paused",
			}
			db := &runtimeRolloutSweepFakeDB{
				openRollout:    &open,
				lockedRollouts: map[string]sqlc.RuntimeRollout{"rro_open_1": open},
			}
			st, _ := mode.make(db)
			svc := newTestRolloutSweepService(st)

			if err := svc.Sweep(t.Context(), now); err != nil {
				t.Fatalf("Sweep: %v", err)
			}

			if got := db.discoveryCalls.Load(); got != 1 {
				t.Fatalf("GetRuntimeRolloutSweepDiscovery calls = %d, want 1", got)
			}
			if got := db.blockedCalls.Load(); got != 0 {
				t.Fatalf("ListBlockedRuntimeInstances calls = %d, want 0", got)
			}
			if got := db.cancelledCalls.Load(); got != 0 {
				t.Fatalf("ListCancelledRolloutChanges calls = %d, want 0", got)
			}
			if got := db.failedBuildsCalls.Load(); got != 0 {
				t.Fatalf("ListUnnotifiedFailedAutoBuilds calls = %d, want 0", got)
			}
			if got := db.whenIdleCalls.Load(); got != 0 {
				t.Fatalf("ListWhenIdleImageInstances calls = %d, want 0", got)
			}
			if got := db.rollingBackCalls.Load(); got != 0 {
				t.Fatalf("ListRollingBackRuntimeRollouts calls = %d, want 0", got)
			}
			if got := db.openRolloutCalls.Load(); got != 1 {
				t.Fatalf("GetOpenRuntimeRollout calls = %d, want 1 (live Phase 6 only)", got)
			}
			if want := []string{"rro_open_1"}; !reflect.DeepEqual(db.lockedRolloutIDs, want) {
				t.Fatalf("lockedRolloutIDs = %v, want %v", db.lockedRolloutIDs, want)
			}
			if got := db.listForwardCalls.Load(); got != 1 {
				t.Fatalf("ListForwardRolloutChanges calls = %d, want 1", got)
			}
			if got := db.clearFailedCalls.Load(); got != 1 {
				t.Fatalf("ClearFailedRolloutChanges calls = %d, want 1", got)
			}
		})
	}
}

func BenchmarkRuntimeRolloutPrefetchSweepDiscovery(b *testing.B) {
	ctx := b.Context()

	run := func(b *testing.B, db *runtimeRolloutSweepFakeDB, fn func(context.Context, Store) (runtimeRolloutSweepPrefetch, bool)) {
		b.Helper()
		db.skipHistory = true
		st := &runtimeRolloutSweepBatchStore{runtimeRolloutSweepBaseStore: runtimeRolloutSweepBaseStore{db: db}}
		db.resetCounters()
		b.ReportAllocs()
		b.ResetTimer()
		var n int64
		for b.Loop() {
			n++
			if _, ok := fn(ctx, st); !ok {
				b.Fatal("prefetchSweepDiscovery returned ok=false")
			}
		}
		b.StopTimer()
		if n > 0 {
			b.ReportMetric(float64(db.queries.Load())/float64(n), "queries/op")
			b.ReportMetric(float64(db.rowsScanned.Load())/float64(n), "rows_scanned/op")
			b.ReportMetric(float64(db.colsDecoded.Load())/float64(n), "cols_decoded/op")
		}
	}

	b.Run("Idle/before-6-list-queries", func(b *testing.B) {
		run(b, &runtimeRolloutSweepFakeDB{}, legacyPrefetchSweepDiscovery)
	})
	b.Run("Idle/after-1-exists-probe", func(b *testing.B) {
		run(b, &runtimeRolloutSweepFakeDB{}, func(ctx context.Context, st Store) (runtimeRolloutSweepPrefetch, bool) {
			return newTestRolloutSweepService(st).prefetchSweepDiscovery(ctx)
		})
	})
	b.Run("Populated-706-wide-rows/before-6-list-queries", func(b *testing.B) {
		run(b, makePopulatedSweepDiscoveryFakeDB(), legacyPrefetchSweepDiscovery)
	})
	b.Run("Populated-706-wide-rows/after-1-exists-probe", func(b *testing.B) {
		run(b, makePopulatedSweepDiscoveryFakeDB(), func(ctx context.Context, st Store) (runtimeRolloutSweepPrefetch, bool) {
			return newTestRolloutSweepService(st).prefetchSweepDiscovery(ctx)
		})
	})
}
