package service

import (
	"context"
	"encoding/json"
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

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errEgressPlatformBatchQueued = errors.New("test: sqlc query queued into egress platform read batch")

type egressPlatformRBCapturedQuery struct {
	sql  string
	args []any
}

type egressPlatformRBCaptureDBTX struct {
	queries []egressPlatformRBCapturedQuery
}

func (c *egressPlatformRBCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, egressPlatformRBCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errEgressPlatformBatchQueued
}

func (c *egressPlatformRBCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, egressPlatformRBCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errEgressPlatformBatchQueued
}

func (c *egressPlatformRBCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, egressPlatformRBCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return egressPlatformRBCaptureRow{}
}

type egressPlatformRBCaptureRow struct{}

func (egressPlatformRBCaptureRow) Scan(_ ...any) error { return errEgressPlatformBatchQueued }

type egressPlatformRBReplayDBTX struct {
	db       *egressPlatformRBFakeDB
	captured []egressPlatformRBCapturedQuery
	used     int
}

func (r *egressPlatformRBReplayDBTX) nextCaptured(sql string, args []any) (egressPlatformRBCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return egressPlatformRBCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	if q.sql != sql {
		return egressPlatformRBCapturedQuery{}, fmt.Errorf("replay SQL mismatch: got %q, captured %q", sql, q.sql)
	}
	if !reflect.DeepEqual(q.args, args) {
		return egressPlatformRBCapturedQuery{}, fmt.Errorf("replay args mismatch: got %#v, captured %#v", args, q.args)
	}
	return q, nil
}

func (r *egressPlatformRBReplayDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *egressPlatformRBReplayDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *egressPlatformRBReplayDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return egressPlatformRBRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type egressPlatformRBCountingDBTX struct {
	db     *egressPlatformRBFakeDB
	onCall func()
}

func (c *egressPlatformRBCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *egressPlatformRBCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *egressPlatformRBCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type egressPlatformRBRow struct {
	val any
	err error
}

func (r egressPlatformRBRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return scanStructFields(r.val, dest...)
}

type egressPlatformRBClock struct {
	mu    sync.Mutex
	t     time.Time
	calls atomic.Int64
}

func (c *egressPlatformRBClock) Now() time.Time {
	c.calls.Add(1)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *egressPlatformRBClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type egressPlatformRBDriver struct {
	mu      sync.Mutex
	applied []provider.NativeEgress
	onApply func(inst provider.Instance, pol provider.NativeEgress) error
}

func (d *egressPlatformRBDriver) EgressSpecOf(driver string) (provider.EgressSpec, bool) {
	if driver != "opensandbox" {
		return provider.EgressSpec{}, false
	}
	return provider.EgressSpec{Domains: true, PrivateDenied: true}, true
}

func (d *egressPlatformRBDriver) ApplyEgress(_ context.Context, inst provider.Instance, pol provider.NativeEgress) error {
	d.mu.Lock()
	d.applied = append(d.applied, pol)
	fn := d.onApply
	d.mu.Unlock()
	if fn != nil {
		return fn(inst, pol)
	}
	return nil
}

func (d *egressPlatformRBDriver) appliedSnapshot() []provider.NativeEgress {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]provider.NativeEgress(nil), d.applied...)
}

type egressPlatformRBFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	listRows []sqlc.ListPlatformEgressInstancesRow
	listErr  error

	instanceRow      *sqlc.GetPlatformEgressInstanceRow
	instanceErr      error
	instanceForceRow *sqlc.GetPlatformEgressInstanceForceRow
	instanceForceErr error

	targetCfg    *sqlc.TargetSandboxConfig
	targetCfgErr error

	egressState    *sqlc.InstancePlatformEgress
	egressStateErr error
	keepStateOnDel bool

	rules []sqlc.EgressRule

	leaseOwner   string
	leaseUntil   time.Time
	leaseVersion int64

	queries                  atomic.Int64
	listTargetsCalls         atomic.Int64
	getInstanceCalls         atomic.Int64
	getInstanceForceCalls    atomic.Int64
	getTargetCfgCalls        atomic.Int64
	getEgressStateCalls      atomic.Int64
	acquireLeaseCalls        atomic.Int64
	markInFlightCalls        atomic.Int64
	deleteFencedCalls        atomic.Int64
	recordAppliedFencedCalls atomic.Int64
	releaseLeaseCalls        atomic.Int64

	recordedCalls []string
}

func (d *egressPlatformRBFakeDB) recordCall(name string) {
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	d.recordedCalls = append(d.recordedCalls, name)
	d.mu.Unlock()
}

func (d *egressPlatformRBFakeDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	switch {
	case strings.Contains(query, "-- name: ClearInstanceEgressWarning"):
		d.recordCall("ClearInstanceEgressWarning")
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case strings.Contains(query, "-- name: DeleteInstancePlatformEgressFenced"):
		d.deleteFencedCalls.Add(1)
		d.recordCall("DeleteInstancePlatformEgressFenced")
		owner := args[2].(pgtype.Text).String
		ver := args[3].(int64)
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.leaseOwner != owner || d.leaseVersion != ver {
			return pgconn.NewCommandTag("DELETE 0"), nil
		}
		if !d.keepStateOnDel {
			d.egressState = nil
		}
		return pgconn.NewCommandTag("DELETE 1"), nil

	case strings.Contains(query, "-- name: RecordInstancePlatformEgressAppliedFenced"):
		d.recordAppliedFencedCalls.Add(1)
		d.recordCall("RecordInstancePlatformEgressAppliedFenced")
		owner := args[6].(pgtype.Text).String
		ver := args[7].(int64)
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.leaseOwner != owner || d.leaseVersion != ver {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		}
		if d.egressState == nil {
			d.egressState = &sqlc.InstancePlatformEgress{}
		}
		d.egressState.AppliedPolicy = append([]byte(nil), args[1].([]byte)...)
		d.egressState.AppliedDigest = args[2].(string)
		d.egressState.PendingDigest = ""
		d.egressState.PendingSince = pgtype.Timestamptz{}
		d.leaseVersion++
		d.egressState.LeaseVersion = d.leaseVersion
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case strings.Contains(query, "-- name: ReleaseInstancePlatformEgressLease"):
		d.releaseLeaseCalls.Add(1)
		d.recordCall("ReleaseInstancePlatformEgressLease")
		owner := args[2].(pgtype.Text).String
		d.mu.Lock()
		if d.leaseOwner == owner {
			d.leaseOwner = ""
			d.leaseUntil = time.Time{}
		}
		d.mu.Unlock()
		return pgconn.NewCommandTag("UPDATE 1"), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", query)
	}
}

func (d *egressPlatformRBFakeDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	switch {
	case strings.Contains(query, "-- name: ListPlatformEgressInstances :many"):
		d.listTargetsCalls.Add(1)
		d.recordCall("ListPlatformEgressInstances")
		d.mu.Lock()
		err := d.listErr
		rows := append([]sqlc.ListPlatformEgressInstancesRow(nil), d.listRows...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.ListPlatformEgressInstancesRow]{rows: rows, idx: -1}, nil

	case strings.Contains(query, "ListEgressRules"):
		d.recordCall("ListEgressRules")
		d.mu.Lock()
		rules := append([]sqlc.EgressRule(nil), d.rules...)
		d.mu.Unlock()
		return &structRows[sqlc.EgressRule]{rows: rules, idx: -1}, nil

	case strings.Contains(query, "ListEgressPresetSettings"),
		strings.Contains(query, "ListModelProviderEndpoints"),
		strings.Contains(query, "ListAgentDefinitions"),
		strings.Contains(query, "ListTenantAgents"),
		strings.Contains(query, "ListTenantProviders"),
		strings.Contains(query, "ListEgressPackageRuntimes"),
		strings.Contains(query, "ListEgressPackageTargets"),
		strings.Contains(query, "ListAllAgentVersions"),
		strings.Contains(query, "ListRuntimeCLIOverrides"):
		return &stringTupleRows{idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", query)
	}
}

func (d *egressPlatformRBFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	d.queries.Add(1)
	if strings.Contains(query, "GetAgentPackageSettings") || strings.Contains(query, "GetTenantAgentPackagePolicy") {
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = []byte("{}")
			return nil
		}}
	}
	switch {
	case strings.Contains(query, "-- name: GetPlatformEgressInstance :one"):
		d.getInstanceCalls.Add(1)
		d.recordCall(fmt.Sprintf("GetPlatformEgressInstance(%v,%v)", args[0], args[1]))
		d.mu.Lock()
		err := d.instanceErr
		row := d.instanceRow
		d.mu.Unlock()
		if err != nil {
			return egressPlatformRBRow{err: err}
		}
		if row == nil {
			return egressPlatformRBRow{err: pgx.ErrNoRows}
		}
		return egressPlatformRBRow{val: *row}

	case strings.Contains(query, "-- name: GetPlatformEgressInstanceForce :one"):
		d.getInstanceForceCalls.Add(1)
		d.recordCall(fmt.Sprintf("GetPlatformEgressInstanceForce(%v,%v)", args[0], args[1]))
		d.mu.Lock()
		err := d.instanceForceErr
		row := d.instanceForceRow
		d.mu.Unlock()
		if err != nil {
			return egressPlatformRBRow{err: err}
		}
		if row == nil {
			return egressPlatformRBRow{err: pgx.ErrNoRows}
		}
		return egressPlatformRBRow{val: *row}

	case strings.Contains(query, "-- name: GetTargetSandboxConfig :one"):
		d.getTargetCfgCalls.Add(1)
		d.recordCall(fmt.Sprintf("GetTargetSandboxConfig(%v,%v)", args[0], args[1]))
		d.mu.Lock()
		err := d.targetCfgErr
		cfg := d.targetCfg
		d.mu.Unlock()
		if err != nil {
			return egressPlatformRBRow{err: err}
		}
		if cfg == nil {
			return egressPlatformRBRow{err: pgx.ErrNoRows}
		}
		return egressPlatformRBRow{val: *cfg}

	case strings.Contains(query, "-- name: GetInstancePlatformEgress :one"):
		d.getEgressStateCalls.Add(1)
		d.recordCall(fmt.Sprintf("GetInstancePlatformEgress(%v,%v)", args[0], args[1]))
		d.mu.Lock()
		err := d.egressStateErr
		st := d.egressState
		d.mu.Unlock()
		if err != nil {
			return egressPlatformRBRow{err: err}
		}
		if st == nil {
			return egressPlatformRBRow{err: pgx.ErrNoRows}
		}
		return egressPlatformRBRow{val: *st}

	case strings.Contains(query, "-- name: AcquireInstancePlatformEgressLease :one"):
		d.acquireLeaseCalls.Add(1)
		d.recordCall("AcquireInstancePlatformEgressLease")
		owner := args[4].(pgtype.Text).String
		until := args[5].(pgtype.Timestamptz).Time
		now := args[6].(pgtype.Timestamptz).Time
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.leaseUntil.IsZero() || !d.leaseUntil.After(now) || d.leaseOwner == owner {
			d.leaseOwner = owner
			d.leaseUntil = until
			d.leaseVersion++
		} else {
			return egressPlatformRBRow{err: pgx.ErrNoRows}
		}
		ver := d.leaseVersion
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*int64) = ver
			return nil
		}}

	case strings.Contains(query, "-- name: MarkInstancePlatformEgressInFlight :one"):
		d.markInFlightCalls.Add(1)
		d.recordCall("MarkInstancePlatformEgressInFlight")
		digest := args[0].(string)
		now := args[1].(pgtype.Timestamptz)
		until := args[2].(pgtype.Timestamptz).Time
		owner := args[5].(pgtype.Text).String
		ver := args[6].(int64)
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.leaseOwner != owner || d.leaseVersion != ver || !d.leaseUntil.After(now.Time) {
			return egressPlatformRBRow{err: pgx.ErrNoRows}
		}
		if d.egressState == nil {
			d.egressState = &sqlc.InstancePlatformEgress{}
		}
		if d.egressState.PendingDigest == "" {
			d.egressState.PendingSince = now
		}
		d.egressState.PendingDigest = digest
		d.leaseUntil = until
		d.leaseVersion++
		newVer := d.leaseVersion
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*int64) = newVer
			return nil
		}}

	default:
		return egressPlatformRBRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
	}
}

type egressPlatformRBBaseStore struct {
	db               *egressPlatformRBFakeDB
	rttDelay         time.Duration
	skipHistory      bool
	onWithScopeEnter func()

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
	readPhaseRTTs  atomic.Int64
}

func (s *egressPlatformRBBaseStore) addRTT(n int64, readPhase bool) {
	s.rtts.Add(n)
	if readPhase {
		s.readPhaseRTTs.Add(n)
	}
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *egressPlatformRBBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *egressPlatformRBBaseStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.addRTT(1, false)
	err := fn(sqlc.New(&egressPlatformRBCountingDBTX{db: s.db, onCall: func() { s.addRTT(1, false) }}))
	s.addRTT(1, false)
	return err
}

func (s *egressPlatformRBBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	readPhase := scope.ReadOnly
	s.addRTT(1, readPhase)
	if s.onWithScopeEnter != nil {
		s.onWithScopeEnter()
	}
	err := fn(sqlc.New(&egressPlatformRBCountingDBTX{db: s.db, onCall: func() { s.addRTT(1, readPhase) }}))
	s.addRTT(1, readPhase)
	return err
}

func (s *egressPlatformRBBaseStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.addRTT(1, false)
	err := fn(sqlc.New(&egressPlatformRBCountingDBTX{db: s.db, onCall: func() { s.addRTT(1, false) }}), nil)
	s.addRTT(1, false)
	return err
}

type egressPlatformRBFallbackStore struct {
	egressPlatformRBBaseStore
}

type egressPlatformRBBatchStore struct {
	egressPlatformRBBaseStore
}

func (s *egressPlatformRBBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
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

	capDB := &egressPlatformRBCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errEgressPlatformBatchQueued) {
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

	s.addRTT(1, true)

	repDB := &egressPlatformRBReplayDBTX{db: s.db, captured: capDB.queries}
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

type egressPlatformRBStoreMode struct {
	name  string
	batch bool
	make  func(db *egressPlatformRBFakeDB) (Store, *egressPlatformRBBaseStore)
}

func egressPlatformRBStoreModes() []egressPlatformRBStoreMode {
	return []egressPlatformRBStoreMode{
		{
			name:  "WithScopeReadBatch",
			batch: true,
			make: func(db *egressPlatformRBFakeDB) (Store, *egressPlatformRBBaseStore) {
				st := &egressPlatformRBBatchStore{egressPlatformRBBaseStore: egressPlatformRBBaseStore{db: db}}
				return st, &st.egressPlatformRBBaseStore
			},
		},
		{
			name:  "FallbackWithScope",
			batch: false,
			make: func(db *egressPlatformRBFakeDB) (Store, *egressPlatformRBBaseStore) {
				st := &egressPlatformRBFallbackStore{egressPlatformRBBaseStore: egressPlatformRBBaseStore{db: db}}
				return st, &st.egressPlatformRBBaseStore
			},
		},
	}
}

func newTestPlatformEgressService(st Store, clk *egressPlatformRBClock, drv PlatformEgressDriver) *EgressService {
	svc := NewEgressService(st, nil, clk, nil, nil, nil, discardLogger())
	if drv != nil {
		svc.SetPlatformEgress(drv, func(_ string) (PlatformAddrs, error) {
			return PlatformAddrs{Enroll: "https://api.opengent.example"}, nil
		})
	}
	return svc
}

func TestEgressPlatformReadBatch_ListPlatformEgressTargets(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	dbBoom := errors.New("db list platform egress instances failed")

	t.Run("NilDriver", func(t *testing.T) {
		results := make(map[string]int64, 2)
		for _, mode := range egressPlatformRBStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &egressPlatformRBFakeDB{}
				st, base := mode.make(db)
				svc := newTestPlatformEgressService(st, &egressPlatformRBClock{t: now}, nil)

				got, err := svc.ListPlatformEgressTargets(t.Context())
				if err != nil {
					t.Fatalf("ListPlatformEgressTargets nil driver: %v", err)
				}
				if got != nil {
					t.Fatalf("got = %+v, want nil", got)
				}
				totalCalls := base.batchCalls.Load() + base.withScopeCalls.Load() + db.queries.Load()
				if totalCalls != 0 {
					t.Fatalf("expected 0 store/db calls when driver is nil, got %d", totalCalls)
				}
				results[mode.name] = totalCalls
			})
		}
		if len(results) == 2 && results["WithScopeReadBatch"] != results["FallbackWithScope"] {
			t.Fatalf("parity mismatch: %+v", results)
		}
	})

	t.Run("Empty", func(t *testing.T) {
		results := make(map[string][]lifecycle.PlatformEgressTarget, 2)
		for _, mode := range egressPlatformRBStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &egressPlatformRBFakeDB{}
				st, base := mode.make(db)
				svc := newTestPlatformEgressService(st, &egressPlatformRBClock{t: now}, &egressPlatformRBDriver{})

				got, err := svc.ListPlatformEgressTargets(t.Context())
				if err != nil {
					t.Fatalf("ListPlatformEgressTargets empty: %v", err)
				}
				if len(got) != 0 {
					t.Fatalf("got len = %d, want 0", len(got))
				}
				wantScope := []store.Scope{{Platform: true, ReadOnly: true}}
				if mode.batch {
					if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
						t.Fatalf("batchCalls=%d withScopeCalls=%d, want 1/0", base.batchCalls.Load(), base.withScopeCalls.Load())
					}
					if base.rtts.Load() != 1 {
						t.Fatalf("simulated RTTs = %d, want 1", base.rtts.Load())
					}
					if !reflect.DeepEqual(base.batchScopes, wantScope) || !reflect.DeepEqual(base.batchStepCounts, []int{1}) {
						t.Fatalf("batchScopes=%+v steps=%v", base.batchScopes, base.batchStepCounts)
					}
				} else {
					if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 {
						t.Fatalf("withScopeCalls=%d batchCalls=%d, want 1/0", base.withScopeCalls.Load(), base.batchCalls.Load())
					}
					if base.rtts.Load() != 3 {
						t.Fatalf("simulated RTTs = %d, want 3", base.rtts.Load())
					}
					if !reflect.DeepEqual(base.withScopeScopes, wantScope) {
						t.Fatalf("withScopeScopes=%+v, want %+v", base.withScopeScopes, wantScope)
					}
				}
				results[mode.name] = got
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})

	t.Run("Rows", func(t *testing.T) {
		rows := []sqlc.ListPlatformEgressInstancesRow{
			{ID: "ins_1", TenantID: "tnt_a", ProjectID: "prj_1", TargetID: "tgt_1", EgressMode: domain.SandboxEgressModePlatform},
			{ID: "ins_2", TenantID: "tnt_b", ProjectID: "prj_2", TargetID: "tgt_2", EgressMode: domain.SandboxEgressModeTunnel},
		}
		want := []lifecycle.PlatformEgressTarget{
			{TenantID: "tnt_a", InstanceID: "ins_1"},
			{TenantID: "tnt_b", InstanceID: "ins_2"},
		}
		results := make(map[string][]lifecycle.PlatformEgressTarget, 2)
		for _, mode := range egressPlatformRBStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &egressPlatformRBFakeDB{listRows: rows}
				st, base := mode.make(db)
				svc := newTestPlatformEgressService(st, &egressPlatformRBClock{t: now}, &egressPlatformRBDriver{})

				got, err := svc.ListPlatformEgressTargets(t.Context())
				if err != nil {
					t.Fatalf("ListPlatformEgressTargets rows: %v", err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("got = %+v, want %+v", got, want)
				}
				if mode.batch && base.rtts.Load() != 1 {
					t.Fatalf("batch RTTs = %d, want 1", base.rtts.Load())
				}
				if !mode.batch && base.rtts.Load() != 3 {
					t.Fatalf("fallback RTTs = %d, want 3", base.rtts.Load())
				}
				results[mode.name] = got
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})

	t.Run("DBError", func(t *testing.T) {
		type outcome struct {
			errMsg string
			isBoom bool
		}
		results := make(map[string]outcome, 2)
		for _, mode := range egressPlatformRBStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &egressPlatformRBFakeDB{listErr: dbBoom}
				st, _ := mode.make(db)
				svc := newTestPlatformEgressService(st, &egressPlatformRBClock{t: now}, &egressPlatformRBDriver{})

				got, err := svc.ListPlatformEgressTargets(t.Context())
				if got != nil {
					t.Fatalf("got = %+v, want nil on error", got)
				}
				if !errors.Is(err, dbBoom) {
					t.Fatalf("err = %v, want errors.Is(%v)", err, dbBoom)
				}
				if !strings.HasPrefix(err.Error(), "list platform egress instances: ") {
					t.Fatalf("err = %q, want prefix %q", err.Error(), "list platform egress instances: ")
				}
				results[mode.name] = outcome{errMsg: err.Error(), isBoom: errors.Is(err, dbBoom)}
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})
}

func TestEgressPlatformReadBatch_SyncPlatformEgressInitialScan(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	dbBoom := errors.New("db scan platform egress instances failed")

	t.Run("EmptyTick", func(t *testing.T) {
		type outcome struct {
			retry bool
			calls int64
		}
		results := make(map[string]outcome, 2)
		for _, mode := range egressPlatformRBStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &egressPlatformRBFakeDB{}
				st, base := mode.make(db)
				svc := newTestPlatformEgressService(st, &egressPlatformRBClock{t: now}, &egressPlatformRBDriver{})

				retry, err := svc.syncPlatformEgress(t.Context(), now)
				if err != nil {
					t.Fatalf("syncPlatformEgress empty: %v", err)
				}
				if retry {
					t.Fatalf("retry = true, want false")
				}
				if db.listTargetsCalls.Load() != 1 {
					t.Fatalf("ListPlatformEgressInstances calls = %d, want 1", db.listTargetsCalls.Load())
				}
				if db.acquireLeaseCalls.Load() != 0 {
					t.Fatalf("acquireLeaseCalls = %d, want 0", db.acquireLeaseCalls.Load())
				}
				wantScope := []store.Scope{{Platform: true, ReadOnly: true}}
				if mode.batch {
					if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
						t.Fatalf("batchCalls=%d withScopeCalls=%d, want 1/0", base.batchCalls.Load(), base.withScopeCalls.Load())
					}
					if base.rtts.Load() != 1 {
						t.Fatalf("simulated RTTs = %d, want 1", base.rtts.Load())
					}
					if !reflect.DeepEqual(base.batchScopes, wantScope) || !reflect.DeepEqual(base.batchStepCounts, []int{1}) {
						t.Fatalf("batchScopes=%+v steps=%v", base.batchScopes, base.batchStepCounts)
					}
				} else {
					if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 {
						t.Fatalf("withScopeCalls=%d batchCalls=%d, want 1/0", base.withScopeCalls.Load(), base.batchCalls.Load())
					}
					if base.rtts.Load() != 3 {
						t.Fatalf("simulated RTTs = %d, want 3", base.rtts.Load())
					}
					if !reflect.DeepEqual(base.withScopeScopes, wantScope) {
						t.Fatalf("withScopeScopes=%+v, want %+v", base.withScopeScopes, wantScope)
					}
				}
				results[mode.name] = outcome{retry: retry, calls: db.listTargetsCalls.Load()}
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})

	t.Run("DBError", func(t *testing.T) {
		type outcome struct {
			retry  bool
			errMsg string
			isBoom bool
		}
		results := make(map[string]outcome, 2)
		for _, mode := range egressPlatformRBStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &egressPlatformRBFakeDB{listErr: dbBoom}
				st, _ := mode.make(db)
				svc := newTestPlatformEgressService(st, &egressPlatformRBClock{t: now}, &egressPlatformRBDriver{})

				retry, err := svc.syncPlatformEgress(t.Context(), now)
				if retry {
					t.Fatalf("retry = true, want false")
				}
				if !errors.Is(err, dbBoom) {
					t.Fatalf("err = %v, want errors.Is(%v)", err, dbBoom)
				}
				if !strings.HasPrefix(err.Error(), "list platform egress instances: ") {
					t.Fatalf("err = %q, want prefix %q", err.Error(), "list platform egress instances: ")
				}
				if db.acquireLeaseCalls.Load() != 0 {
					t.Fatalf("acquireLeaseCalls = %d, want 0", db.acquireLeaseCalls.Load())
				}
				results[mode.name] = outcome{retry: retry, errMsg: err.Error(), isBoom: errors.Is(err, dbBoom)}
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})
}

func TestEgressPlatformReadBatch_SyncPlatformEgressInstance(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	dbBoom := errors.New("db get platform egress instance failed")
	minimal := domain.MinimalPlatformEgress([]string{"https://api.opengent.example"}, provider.EgressSpec{Domains: true, PrivateDenied: true})
	minimalRaw, err := json.Marshal(minimal)
	if err != nil {
		t.Fatalf("marshal minimal: %v", err)
	}

	t.Run("ForceFalse_UsesGetPlatformEgressInstance", func(t *testing.T) {
		type outcome struct {
			retry         time.Duration
			getCalls      int64
			getForceCalls int64
			deleteCalls   int64
		}
		results := make(map[string]outcome, 2)
		for _, mode := range egressPlatformRBStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &egressPlatformRBFakeDB{
					instanceRow: &sqlc.GetPlatformEgressInstanceRow{
						ID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_1", EgressMode: domain.SandboxEgressModeTunnel,
					},
					targetCfg: &sqlc.TargetSandboxConfig{TenantID: "tnt_1", TargetID: "tgt_1", Driver: "opensandbox"},
					egressState: &sqlc.InstancePlatformEgress{
						InstanceID: "ins_1", TenantID: "tnt_1", AppliedPolicy: minimalRaw, AppliedDigest: minimal.Digest(),
					},
				}
				st, base := mode.make(db)
				svc := newTestPlatformEgressService(st, &egressPlatformRBClock{t: now}, &egressPlatformRBDriver{})

				retry, err := svc.SyncPlatformEgressInstance(t.Context(), "tnt_1", "ins_1", now, false)
				if err != nil {
					t.Fatalf("SyncPlatformEgressInstance force=false: %v", err)
				}
				if retry != 0 {
					t.Fatalf("retry = %v, want 0", retry)
				}
				if db.getInstanceCalls.Load() != 1 || db.getInstanceForceCalls.Load() != 0 {
					t.Fatalf("get=%d getForce=%d, want 1/0", db.getInstanceCalls.Load(), db.getInstanceForceCalls.Load())
				}
				wantScope := store.Scope{TenantID: "tnt_1", ReadOnly: true}
				if mode.batch {
					if base.batchCalls.Load() < 1 || base.batchScopes[0] != wantScope || base.batchStepCounts[0] != 1 {
						t.Fatalf("first batch scope/steps = %+v / %v, want %+v / 1", base.batchScopes, base.batchStepCounts, wantScope)
					}
				} else {
					if base.withScopeCalls.Load() < 1 || base.withScopeScopes[0] != wantScope {
						t.Fatalf("first withScope = %+v, want %+v", base.withScopeScopes, wantScope)
					}
				}
				results[mode.name] = outcome{
					retry:         retry,
					getCalls:      db.getInstanceCalls.Load(),
					getForceCalls: db.getInstanceForceCalls.Load(),
					deleteCalls:   db.deleteFencedCalls.Load(),
				}
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})

	t.Run("ForceTrue_UsesGetPlatformEgressInstanceForce", func(t *testing.T) {
		type outcome struct {
			retry         time.Duration
			getCalls      int64
			getForceCalls int64
			appliedCount  int
		}
		results := make(map[string]outcome, 2)
		for _, mode := range egressPlatformRBStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &egressPlatformRBFakeDB{
					instanceForceRow: &sqlc.GetPlatformEgressInstanceForceRow{
						ID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_1", EgressMode: domain.SandboxEgressModeTunnel,
					},
					targetCfg: &sqlc.TargetSandboxConfig{TenantID: "tnt_1", TargetID: "tgt_1", Driver: "opensandbox"},
					egressState: &sqlc.InstancePlatformEgress{
						InstanceID: "ins_1", TenantID: "tnt_1", AppliedPolicy: minimalRaw, AppliedDigest: minimal.Digest(),
					},
				}
				st, base := mode.make(db)
				drv := &egressPlatformRBDriver{}
				svc := newTestPlatformEgressService(st, &egressPlatformRBClock{t: now}, drv)

				retry, err := svc.SyncPlatformEgressInstance(t.Context(), "tnt_1", "ins_1", now, true)
				if err != nil {
					t.Fatalf("SyncPlatformEgressInstance force=true: %v", err)
				}
				if retry != 0 {
					t.Fatalf("retry = %v, want 0", retry)
				}
				if db.getInstanceCalls.Load() != 0 || db.getInstanceForceCalls.Load() != 1 {
					t.Fatalf("get=%d getForce=%d, want 0/1", db.getInstanceCalls.Load(), db.getInstanceForceCalls.Load())
				}
				if len(drv.appliedSnapshot()) != 1 || !drv.appliedSnapshot()[0].Minimal {
					t.Fatalf("applied = %+v, want 1 minimal policy", drv.appliedSnapshot())
				}
				wantScope := store.Scope{TenantID: "tnt_1", ReadOnly: true}
				if mode.batch {
					if base.batchCalls.Load() < 1 || base.batchScopes[0] != wantScope || base.batchStepCounts[0] != 1 {
						t.Fatalf("first batch scope/steps = %+v / %v, want %+v / 1", base.batchScopes, base.batchStepCounts, wantScope)
					}
				} else {
					if base.withScopeCalls.Load() < 1 || base.withScopeScopes[0] != wantScope {
						t.Fatalf("first withScope = %+v, want %+v", base.withScopeScopes, wantScope)
					}
				}
				results[mode.name] = outcome{
					retry:         retry,
					getCalls:      db.getInstanceCalls.Load(),
					getForceCalls: db.getInstanceForceCalls.Load(),
					appliedCount:  len(drv.appliedSnapshot()),
				}
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})

	for _, force := range []bool{false, true} {
		label := "ForceFalse"
		if force {
			label = "ForceTrue"
		}
		t.Run("ErrNoRows_"+label, func(t *testing.T) {
			type outcome struct {
				retry         time.Duration
				getCalls      int64
				getForceCalls int64
				leaseCalls    int64
			}
			results := make(map[string]outcome, 2)
			for _, mode := range egressPlatformRBStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &egressPlatformRBFakeDB{}
					st, base := mode.make(db)
					svc := newTestPlatformEgressService(st, &egressPlatformRBClock{t: now}, &egressPlatformRBDriver{})

					retry, err := svc.SyncPlatformEgressInstance(t.Context(), "tnt_1", "ins_missing", now, force)
					if err != nil {
						t.Fatalf("SyncPlatformEgressInstance ErrNoRows: %v", err)
					}
					if retry != 0 {
						t.Fatalf("retry = %v, want 0", retry)
					}
					if db.acquireLeaseCalls.Load() != 0 {
						t.Fatalf("acquireLeaseCalls = %d, want 0", db.acquireLeaseCalls.Load())
					}
					wantScope := []store.Scope{{TenantID: "tnt_1", ReadOnly: true}}
					if mode.batch {
						if base.rtts.Load() != 1 || !reflect.DeepEqual(base.batchScopes, wantScope) {
							t.Fatalf("batch rtts=%d scopes=%+v", base.rtts.Load(), base.batchScopes)
						}
					} else {
						if base.rtts.Load() != 3 || !reflect.DeepEqual(base.withScopeScopes, wantScope) {
							t.Fatalf("fallback rtts=%d scopes=%+v", base.rtts.Load(), base.withScopeScopes)
						}
					}
					results[mode.name] = outcome{
						retry:         retry,
						getCalls:      db.getInstanceCalls.Load(),
						getForceCalls: db.getInstanceForceCalls.Load(),
						leaseCalls:    db.acquireLeaseCalls.Load(),
					}
				})
			}
			if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
				t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		})

		t.Run("DBError_"+label, func(t *testing.T) {
			type outcome struct {
				errMsg     string
				isBoom     bool
				leaseCalls int64
			}
			results := make(map[string]outcome, 2)
			for _, mode := range egressPlatformRBStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &egressPlatformRBFakeDB{
						instanceErr:      dbBoom,
						instanceForceErr: dbBoom,
					}
					st, _ := mode.make(db)
					svc := newTestPlatformEgressService(st, &egressPlatformRBClock{t: now}, &egressPlatformRBDriver{})

					retry, err := svc.SyncPlatformEgressInstance(t.Context(), "tnt_1", "ins_1", now, force)
					if retry != 0 {
						t.Fatalf("retry = %v, want 0", retry)
					}
					if !errors.Is(err, dbBoom) {
						t.Fatalf("err = %v, want errors.Is(%v)", err, dbBoom)
					}
					if !strings.HasPrefix(err.Error(), "load platform egress instance ins_1: ") {
						t.Fatalf("err = %q, want prefix %q", err.Error(), "load platform egress instance ins_1: ")
					}
					if db.acquireLeaseCalls.Load() != 0 {
						t.Fatalf("acquireLeaseCalls = %d, want 0", db.acquireLeaseCalls.Load())
					}
					results[mode.name] = outcome{
						errMsg:     err.Error(),
						isBoom:     errors.Is(err, dbBoom),
						leaseCalls: db.acquireLeaseCalls.Load(),
					}
				})
			}
			if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
				t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		})
	}
}

func TestEgressPlatformReadBatch_PlatformEgressFor(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	spec := provider.EgressSpec{Domains: true, PrivateDenied: true}
	addrs := []string{"https://api.opengent.example"}
	inst := provider.Instance{ID: "ins_1", TenantID: "tnt_inst", ProjectID: "prj_1", TargetID: "tgt_1"}
	// Deliberately use a distinct target TenantID (pool target) to prove Scope uses inst.TenantID.
	nonPlatformTarget := sandbox.Target{ID: "tgt_1", TenantID: "tnt_pool", EgressMode: domain.SandboxEgressModeTunnel}
	platformTarget := sandbox.Target{ID: "tgt_1", TenantID: "tnt_pool", EgressMode: domain.SandboxEgressModePlatform}
	dbBoom := errors.New("db get instance platform egress failed")

	t.Run("NonPlatform_ErrNoRows", func(t *testing.T) {
		type outcome struct {
			pol        *provider.NativeEgress
			clockCalls int64
		}
		results := make(map[string]outcome, 2)
		for _, mode := range egressPlatformRBStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &egressPlatformRBFakeDB{}
				st, base := mode.make(db)
				clk := &egressPlatformRBClock{t: now}
				svc := newTestPlatformEgressService(st, clk, &egressPlatformRBDriver{})

				pol, err := svc.PlatformEgressFor(t.Context(), inst, nonPlatformTarget, spec, addrs)
				if err != nil {
					t.Fatalf("PlatformEgressFor ErrNoRows: %v", err)
				}
				if pol != nil {
					t.Fatalf("pol = %+v, want nil", pol)
				}
				if clk.calls.Load() != 0 {
					t.Fatalf("clock.Now() calls = %d, want 0 in non-platform branch", clk.calls.Load())
				}
				wantScope := []store.Scope{{TenantID: inst.TenantID, ReadOnly: true}}
				if mode.batch {
					if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 || base.rtts.Load() != 1 {
						t.Fatalf("batchCalls=%d withScopeCalls=%d rtts=%d, want 1/0/1", base.batchCalls.Load(), base.withScopeCalls.Load(), base.rtts.Load())
					}
					if !reflect.DeepEqual(base.batchScopes, wantScope) || !reflect.DeepEqual(base.batchStepCounts, []int{1}) {
						t.Fatalf("batchScopes=%+v steps=%v", base.batchScopes, base.batchStepCounts)
					}
				} else {
					if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 || base.rtts.Load() != 3 {
						t.Fatalf("withScopeCalls=%d batchCalls=%d rtts=%d, want 1/0/3", base.withScopeCalls.Load(), base.batchCalls.Load(), base.rtts.Load())
					}
					if !reflect.DeepEqual(base.withScopeScopes, wantScope) {
						t.Fatalf("withScopeScopes=%+v, want %+v", base.withScopeScopes, wantScope)
					}
				}
				results[mode.name] = outcome{pol: pol, clockCalls: clk.calls.Load()}
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})

	t.Run("NonPlatform_FoundState", func(t *testing.T) {
		wantPol := domain.MinimalPlatformEgress(addrs, spec)
		type outcome struct {
			pol        *provider.NativeEgress
			clockCalls int64
		}
		results := make(map[string]outcome, 2)
		for _, mode := range egressPlatformRBStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &egressPlatformRBFakeDB{
					egressState: &sqlc.InstancePlatformEgress{InstanceID: inst.ID, TenantID: inst.TenantID},
				}
				st, base := mode.make(db)
				clk := &egressPlatformRBClock{t: now}
				svc := newTestPlatformEgressService(st, clk, &egressPlatformRBDriver{})

				pol, err := svc.PlatformEgressFor(t.Context(), inst, nonPlatformTarget, spec, addrs)
				if err != nil {
					t.Fatalf("PlatformEgressFor found: %v", err)
				}
				if pol == nil || !reflect.DeepEqual(*pol, wantPol) {
					t.Fatalf("pol = %+v, want %+v", pol, wantPol)
				}
				if clk.calls.Load() != 0 {
					t.Fatalf("clock.Now() calls = %d, want 0 in non-platform branch", clk.calls.Load())
				}
				if mode.batch && base.rtts.Load() != 1 {
					t.Fatalf("batch rtts = %d, want 1", base.rtts.Load())
				}
				if !mode.batch && base.rtts.Load() != 3 {
					t.Fatalf("fallback rtts = %d, want 3", base.rtts.Load())
				}
				results[mode.name] = outcome{pol: pol, clockCalls: clk.calls.Load()}
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})

	t.Run("NonPlatform_DBError", func(t *testing.T) {
		type outcome struct {
			errMsg     string
			isBoom     bool
			clockCalls int64
		}
		results := make(map[string]outcome, 2)
		for _, mode := range egressPlatformRBStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &egressPlatformRBFakeDB{egressStateErr: dbBoom}
				st, _ := mode.make(db)
				clk := &egressPlatformRBClock{t: now}
				svc := newTestPlatformEgressService(st, clk, &egressPlatformRBDriver{})

				pol, err := svc.PlatformEgressFor(t.Context(), inst, nonPlatformTarget, spec, addrs)
				if pol != nil {
					t.Fatalf("pol = %+v, want nil on error", pol)
				}
				if !errors.Is(err, dbBoom) {
					t.Fatalf("err = %v, want errors.Is(%v)", err, dbBoom)
				}
				if !strings.HasPrefix(err.Error(), "platform egress policy for ins_1: ") {
					t.Fatalf("err = %q, want prefix %q", err.Error(), "platform egress policy for ins_1: ")
				}
				if clk.calls.Load() != 0 {
					t.Fatalf("clock.Now() calls = %d, want 0", clk.calls.Load())
				}
				results[mode.name] = outcome{errMsg: err.Error(), isBoom: errors.Is(err, dbBoom), clockCalls: clk.calls.Load()}
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})

	t.Run("PlatformBranch_UntouchedSingleClockCall", func(t *testing.T) {
		type outcome struct {
			pol        *provider.NativeEgress
			clockCalls int64
			batchCalls int64
		}
		results := make(map[string]outcome, 2)
		for _, mode := range egressPlatformRBStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &egressPlatformRBFakeDB{
					rules: []sqlc.EgressRule{{
						ID: "egr_1", TenantID: inst.TenantID, Domain: "allowed.example.com", Action: "allow", Source: "manual",
					}},
				}
				st, base := mode.make(db)
				clk := &egressPlatformRBClock{t: now}
				svc := newTestPlatformEgressService(st, clk, &egressPlatformRBDriver{})

				pol, err := svc.PlatformEgressFor(t.Context(), inst, platformTarget, spec, addrs)
				if err != nil {
					t.Fatalf("PlatformEgressFor platform: %v", err)
				}
				if pol == nil || pol.Minimal || !slices.Contains(pol.AllowDomains, "allowed.example.com") {
					t.Fatalf("pol = %+v, want non-minimal policy allowing allowed.example.com", pol)
				}
				if clk.calls.Load() != 1 {
					t.Fatalf("clock.Now() calls = %d, want 1", clk.calls.Load())
				}
				if base.batchCalls.Load() != 0 {
					t.Fatalf("batchCalls = %d, want 0 (platform branch untouched)", base.batchCalls.Load())
				}
				if base.withScopeCalls.Load() != 1 {
					t.Fatalf("withScopeCalls = %d, want 1", base.withScopeCalls.Load())
				}
				wantScope := []store.Scope{{TenantID: inst.TenantID}}
				if !reflect.DeepEqual(base.withScopeScopes, wantScope) {
					t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, wantScope)
				}
				results[mode.name] = outcome{pol: pol, clockCalls: clk.calls.Load(), batchCalls: base.batchCalls.Load()}
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})

	t.Run("PlatformBranch_RuleExpiresDuringWithScopeEntry", func(t *testing.T) {
		type outcome struct {
			pol        *provider.NativeEgress
			clockCalls int64
			batchCalls int64
		}
		results := make(map[string]outcome, 2)
		for _, mode := range egressPlatformRBStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &egressPlatformRBFakeDB{
					rules: []sqlc.EgressRule{
						{
							ID:        "egr_expiring",
							TenantID:  inst.TenantID,
							Domain:    "expiring.example.com",
							Action:    "allow",
							Source:    "manual",
							ExpiresAt: pgtype.Timestamptz{Time: now.Add(5 * time.Second), Valid: true},
						},
						{
							ID:       "egr_permanent",
							TenantID: inst.TenantID,
							Domain:   "permanent.example.com",
							Action:   "allow",
							Source:   "manual",
						},
					},
				}
				st, base := mode.make(db)
				clk := &egressPlatformRBClock{t: now}
				// Advance the clock during WithScope entry (simulating pool wait) past the rule's expiry.
				base.onWithScopeEnter = func() {
					clk.advance(10 * time.Second)
				}
				svc := newTestPlatformEgressService(st, clk, &egressPlatformRBDriver{})

				pol, err := svc.PlatformEgressFor(t.Context(), inst, platformTarget, spec, addrs)
				if err != nil {
					t.Fatalf("PlatformEgressFor platform expiry: %v", err)
				}
				if pol == nil || pol.Minimal {
					t.Fatalf("pol = %+v, want non-minimal policy", pol)
				}
				if slices.Contains(pol.AllowDomains, "expiring.example.com") {
					t.Fatalf("expired allow rule was unexpectedly included: AllowDomains=%v", pol.AllowDomains)
				}
				if !slices.Contains(pol.AllowDomains, "permanent.example.com") {
					t.Fatalf("permanent allow rule missing: AllowDomains=%v", pol.AllowDomains)
				}
				if clk.calls.Load() != 1 {
					t.Fatalf("clock.Now() calls = %d, want 1", clk.calls.Load())
				}
				if base.batchCalls.Load() != 0 {
					t.Fatalf("batchCalls = %d, want 0", base.batchCalls.Load())
				}
				results[mode.name] = outcome{pol: pol, clockCalls: clk.calls.Load(), batchCalls: base.batchCalls.Load()}
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})
}

func TestEgressPlatformReadBatch_SyncPlatformInstanceNonPlatform(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	spec := provider.EgressSpec{Domains: true, PrivateDenied: true}
	addrs := []string{"https://api.opengent.example"}
	minimal := domain.MinimalPlatformEgress(addrs, spec)
	minimalRaw, err := json.Marshal(minimal)
	if err != nil {
		t.Fatalf("marshal minimal: %v", err)
	}
	stalePol := provider.NativeEgress{Platform: []string{"api.opengent.example"}, AllowDomains: []string{"wide.example.com"}}
	staleRaw, err := json.Marshal(stalePol)
	if err != nil {
		t.Fatalf("marshal stale: %v", err)
	}

	nonPlatformRow := sqlc.ListPlatformEgressInstancesRow{
		ID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_1", EgressMode: domain.SandboxEgressModeTunnel,
	}

	t.Run("BothQueriesSucceed_1RTT_ConvergedDeletesState", func(t *testing.T) {
		type outcome struct {
			again        bool
			appliedCount int
			deleteCalls  int64
			stateNil     bool
		}
		results := make(map[string]outcome, 2)
		for _, mode := range egressPlatformRBStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &egressPlatformRBFakeDB{
					targetCfg: &sqlc.TargetSandboxConfig{TenantID: "tnt_1", TargetID: "tgt_1", Driver: "opensandbox"},
					egressState: &sqlc.InstancePlatformEgress{
						InstanceID: "ins_1", TenantID: "tnt_1", AppliedPolicy: minimalRaw, AppliedDigest: minimal.Digest(),
					},
				}
				st, base := mode.make(db)
				drv := &egressPlatformRBDriver{}
				svc := newTestPlatformEgressService(st, &egressPlatformRBClock{t: now}, drv)

				again, err := svc.syncPlatformInstance(t.Context(), nonPlatformRow, now, false)
				if err != nil {
					t.Fatalf("syncPlatformInstance converged: %v", err)
				}
				if again {
					t.Fatalf("again = true, want false")
				}
				if len(drv.appliedSnapshot()) != 0 {
					t.Fatalf("ApplyEgress calls = %d, want 0 for already-converged minimal state", len(drv.appliedSnapshot()))
				}
				if db.deleteFencedCalls.Load() != 1 {
					t.Fatalf("deleteFencedCalls = %d, want 1", db.deleteFencedCalls.Load())
				}
				wantReadScope := store.Scope{TenantID: "tnt_1", ReadOnly: true}
				if mode.batch {
					if base.batchCalls.Load() != 1 || !reflect.DeepEqual(base.batchScopes, []store.Scope{wantReadScope}) || !reflect.DeepEqual(base.batchStepCounts, []int{2}) {
						t.Fatalf("batchCalls=%d scopes=%+v steps=%v", base.batchCalls.Load(), base.batchScopes, base.batchStepCounts)
					}
					if base.readPhaseRTTs.Load() != 1 {
						t.Fatalf("batch readPhaseRTTs = %d, want 1", base.readPhaseRTTs.Load())
					}
				} else {
					if base.readPhaseRTTs.Load() != 4 {
						t.Fatalf("fallback readPhaseRTTs = %d, want 4", base.readPhaseRTTs.Load())
					}
				}
				results[mode.name] = outcome{
					again:        again,
					appliedCount: len(drv.appliedSnapshot()),
					deleteCalls:  db.deleteFencedCalls.Load(),
					stateNil:     db.egressState == nil,
				}
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})

	t.Run("BothQueriesSucceed_1RTT_StalePolicyAppliesMinimal", func(t *testing.T) {
		type outcome struct {
			again        bool
			applied      []provider.NativeEgress
			deleteCalls  int64
			inFlightCall int64
		}
		results := make(map[string]outcome, 2)
		for _, mode := range egressPlatformRBStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &egressPlatformRBFakeDB{
					targetCfg: &sqlc.TargetSandboxConfig{TenantID: "tnt_1", TargetID: "tgt_1", Driver: "opensandbox"},
					egressState: &sqlc.InstancePlatformEgress{
						InstanceID: "ins_1", TenantID: "tnt_1", AppliedPolicy: staleRaw, AppliedDigest: stalePol.Digest(),
					},
				}
				st, base := mode.make(db)
				drv := &egressPlatformRBDriver{}
				svc := newTestPlatformEgressService(st, &egressPlatformRBClock{t: now}, drv)

				again, err := svc.syncPlatformInstance(t.Context(), nonPlatformRow, now, false)
				if err != nil {
					t.Fatalf("syncPlatformInstance stale: %v", err)
				}
				if again {
					t.Fatalf("again = true, want false")
				}
				if len(drv.appliedSnapshot()) != 1 || !drv.appliedSnapshot()[0].Minimal {
					t.Fatalf("applied = %+v, want 1 minimal policy", drv.appliedSnapshot())
				}
				if db.markInFlightCalls.Load() != 1 || db.deleteFencedCalls.Load() != 1 {
					t.Fatalf("markInFlight=%d deleteFenced=%d, want 1/1", db.markInFlightCalls.Load(), db.deleteFencedCalls.Load())
				}
				if mode.batch && base.readPhaseRTTs.Load() != 1 {
					t.Fatalf("batch readPhaseRTTs = %d, want 1", base.readPhaseRTTs.Load())
				}
				if !mode.batch && base.readPhaseRTTs.Load() != 4 {
					t.Fatalf("fallback readPhaseRTTs = %d, want 4", base.readPhaseRTTs.Load())
				}
				results[mode.name] = outcome{
					again:        again,
					applied:      drv.appliedSnapshot(),
					deleteCalls:  db.deleteFencedCalls.Load(),
					inFlightCall: db.markInFlightCalls.Load(),
				}
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})

	t.Run("Step1TargetConfigError_TakesPrecedenceOverStep2", func(t *testing.T) {
		cfgBoom := errors.New("db get target sandbox config failed")
		egressBoom := errors.New("db get instance platform egress failed")
		type outcome struct {
			again        bool
			errMsg       string
			isCfgBoom    bool
			isEgressBoom bool
			appliedCount int
			inFlightCall int64
		}
		results := make(map[string]outcome, 2)
		for _, mode := range egressPlatformRBStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &egressPlatformRBFakeDB{
					targetCfgErr:   cfgBoom,
					egressStateErr: egressBoom,
				}
				st, _ := mode.make(db)
				drv := &egressPlatformRBDriver{}
				svc := newTestPlatformEgressService(st, &egressPlatformRBClock{t: now}, drv)

				again, err := svc.syncPlatformInstance(t.Context(), nonPlatformRow, now, false)
				if again {
					t.Fatalf("again = true, want false")
				}
				if !errors.Is(err, cfgBoom) {
					t.Fatalf("err = %v, want errors.Is(%v)", err, cfgBoom)
				}
				if errors.Is(err, egressBoom) {
					t.Fatalf("step 2 error leaked over step 1 error: %v", err)
				}
				if len(drv.appliedSnapshot()) != 0 || db.markInFlightCalls.Load() != 0 {
					t.Fatalf("expected zero apply/inFlight calls on config error: applied=%d inFlight=%d", len(drv.appliedSnapshot()), db.markInFlightCalls.Load())
				}
				results[mode.name] = outcome{
					again:        again,
					errMsg:       err.Error(),
					isCfgBoom:    errors.Is(err, cfgBoom),
					isEgressBoom: errors.Is(err, egressBoom),
					appliedCount: len(drv.appliedSnapshot()),
					inFlightCall: db.markInFlightCalls.Load(),
				}
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})

	t.Run("Step2ErrNoRows_ReturnsErrNoRowsWithoutApplying", func(t *testing.T) {
		type outcome struct {
			again        bool
			exactNoRows  bool
			appliedCount int
			inFlightCall int64
			deleteCalls  int64
		}
		results := make(map[string]outcome, 2)
		for _, mode := range egressPlatformRBStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &egressPlatformRBFakeDB{
					targetCfg:      &sqlc.TargetSandboxConfig{TenantID: "tnt_1", TargetID: "tgt_1", Driver: "opensandbox"},
					egressStateErr: pgx.ErrNoRows,
				}
				st, base := mode.make(db)
				drv := &egressPlatformRBDriver{}
				svc := newTestPlatformEgressService(st, &egressPlatformRBClock{t: now}, drv)

				again, err := svc.syncPlatformInstance(t.Context(), nonPlatformRow, now, false)
				if again {
					t.Fatalf("again = true, want false")
				}
				if err != pgx.ErrNoRows {
					t.Fatalf("err = %v, want exact pgx.ErrNoRows sentinel", err)
				}
				if len(drv.appliedSnapshot()) != 0 {
					t.Fatalf("ApplyEgress was called %d times on ErrNoRows, want 0", len(drv.appliedSnapshot()))
				}
				if db.markInFlightCalls.Load() != 0 || db.deleteFencedCalls.Load() != 0 {
					t.Fatalf("expected zero mutations on ErrNoRows: inFlight=%d delete=%d", db.markInFlightCalls.Load(), db.deleteFencedCalls.Load())
				}
				if mode.batch && base.readPhaseRTTs.Load() != 1 {
					t.Fatalf("batch readPhaseRTTs = %d, want 1", base.readPhaseRTTs.Load())
				}
				if !mode.batch && base.readPhaseRTTs.Load() != 4 {
					t.Fatalf("fallback readPhaseRTTs = %d, want 4", base.readPhaseRTTs.Load())
				}
				results[mode.name] = outcome{
					again:        again,
					exactNoRows:  err == pgx.ErrNoRows,
					appliedCount: len(drv.appliedSnapshot()),
					inFlightCall: db.markInFlightCalls.Load(),
					deleteCalls:  db.deleteFencedCalls.Load(),
				}
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})

	t.Run("Step2DBError_Propagates", func(t *testing.T) {
		egressBoom := errors.New("db egress state query failed")
		type outcome struct {
			again        bool
			errMsg       string
			isBoom       bool
			appliedCount int
		}
		results := make(map[string]outcome, 2)
		for _, mode := range egressPlatformRBStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &egressPlatformRBFakeDB{
					targetCfg:      &sqlc.TargetSandboxConfig{TenantID: "tnt_1", TargetID: "tgt_1", Driver: "opensandbox"},
					egressStateErr: egressBoom,
				}
				st, _ := mode.make(db)
				drv := &egressPlatformRBDriver{}
				svc := newTestPlatformEgressService(st, &egressPlatformRBClock{t: now}, drv)

				again, err := svc.syncPlatformInstance(t.Context(), nonPlatformRow, now, false)
				if again {
					t.Fatalf("again = true, want false")
				}
				if !errors.Is(err, egressBoom) {
					t.Fatalf("err = %v, want errors.Is(%v)", err, egressBoom)
				}
				if len(drv.appliedSnapshot()) != 0 {
					t.Fatalf("ApplyEgress calls = %d, want 0", len(drv.appliedSnapshot()))
				}
				results[mode.name] = outcome{
					again:        again,
					errMsg:       err.Error(),
					isBoom:       errors.Is(err, egressBoom),
					appliedCount: len(drv.appliedSnapshot()),
				}
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})

	t.Run("PlatformBranch_Untouched", func(t *testing.T) {
		platformRow := sqlc.ListPlatformEgressInstancesRow{
			ID: "ins_p", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_1", EgressMode: domain.SandboxEgressModePlatform,
		}
		type outcome struct {
			again      bool
			applied    []provider.NativeEgress
			batchCalls int64
		}
		results := make(map[string]outcome, 2)
		for _, mode := range egressPlatformRBStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &egressPlatformRBFakeDB{
					targetCfg: &sqlc.TargetSandboxConfig{TenantID: "tnt_1", TargetID: "tgt_1", Driver: "opensandbox"},
					rules: []sqlc.EgressRule{{
						ID: "egr_1", TenantID: "tnt_1", Domain: "allowed.example.com", Action: "allow", Source: "manual",
					}},
				}
				st, base := mode.make(db)
				drv := &egressPlatformRBDriver{}
				svc := newTestPlatformEgressService(st, &egressPlatformRBClock{t: now}, drv)

				again, err := svc.syncPlatformInstance(t.Context(), platformRow, now, false)
				if err != nil {
					t.Fatalf("syncPlatformInstance platform: %v", err)
				}
				if again {
					t.Fatalf("again = true, want false")
				}
				if base.batchCalls.Load() != 0 {
					t.Fatalf("batchCalls = %d, want 0 (platform branch untouched)", base.batchCalls.Load())
				}
				applied := drv.appliedSnapshot()
				if len(applied) != 1 || applied[0].Minimal || !slices.Contains(applied[0].AllowDomains, "allowed.example.com") {
					t.Fatalf("applied = %+v, want 1 non-minimal policy with allowed.example.com", applied)
				}
				results[mode.name] = outcome{again: again, applied: applied, batchCalls: base.batchCalls.Load()}
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})
}

func newBenchEgressPlatformStore(db *egressPlatformRBFakeDB, batch bool, simulatedRTT time.Duration) (Store, *egressPlatformRBBaseStore) {
	if batch {
		bs := &egressPlatformRBBatchStore{
			egressPlatformRBBaseStore: egressPlatformRBBaseStore{
				db:          db,
				rttDelay:    simulatedRTT,
				skipHistory: true,
			},
		}
		return bs, &bs.egressPlatformRBBaseStore
	}
	fs := &egressPlatformRBFallbackStore{
		egressPlatformRBBaseStore: egressPlatformRBBaseStore{
			db:          db,
			rttDelay:    simulatedRTT,
			skipHistory: true,
		},
	}
	return fs, &fs.egressPlatformRBBaseStore
}

func BenchmarkEgressPlatformListTargets(b *testing.B) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	const simulatedRTT = 5 * time.Millisecond

	cases := []struct {
		name  string
		batch bool
	}{
		{name: "5msRTT/Before_WithScope_3RTTs", batch: false},
		{name: "5msRTT/After_WithScopeReadBatch_1RTT", batch: true},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			db := &egressPlatformRBFakeDB{skipHistory: true}
			st, base := newBenchEgressPlatformStore(db, tc.batch, simulatedRTT)
			svc := newTestPlatformEgressService(st, &egressPlatformRBClock{t: now}, &egressPlatformRBDriver{})
			ctx := context.Background()

			b.ResetTimer()
			for range b.N {
				if _, err := svc.ListPlatformEgressTargets(ctx); err != nil {
					b.Fatalf("ListPlatformEgressTargets: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(base.rtts.Load())/float64(b.N), "simulated_rtts/op")
			b.ReportMetric(float64(base.readPhaseRTTs.Load())/float64(b.N), "read_phase_rtts/op")
			b.ReportMetric(float64(base.batchCalls.Load())/float64(b.N), "batch_calls/op")
			b.ReportMetric(float64(base.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
		})
	}
}

func BenchmarkEgressPlatformSyncInstanceLookup(b *testing.B) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	const simulatedRTT = 5 * time.Millisecond

	cases := []struct {
		name  string
		batch bool
	}{
		{name: "5msRTT/Before_WithScope_3RTTs", batch: false},
		{name: "5msRTT/After_WithScopeReadBatch_1RTT", batch: true},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			db := &egressPlatformRBFakeDB{skipHistory: true}
			st, base := newBenchEgressPlatformStore(db, tc.batch, simulatedRTT)
			svc := newTestPlatformEgressService(st, &egressPlatformRBClock{t: now}, &egressPlatformRBDriver{})
			ctx := context.Background()

			b.ResetTimer()
			for range b.N {
				if _, err := svc.SyncPlatformEgressInstance(ctx, "tnt_1", "ins_1", now, false); err != nil {
					b.Fatalf("SyncPlatformEgressInstance: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(base.rtts.Load())/float64(b.N), "simulated_rtts/op")
			b.ReportMetric(float64(base.readPhaseRTTs.Load())/float64(b.N), "read_phase_rtts/op")
			b.ReportMetric(float64(base.batchCalls.Load())/float64(b.N), "batch_calls/op")
			b.ReportMetric(float64(base.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
		})
	}
}

func BenchmarkEgressPlatformForNonPlatform(b *testing.B) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	const simulatedRTT = 5 * time.Millisecond
	spec := provider.EgressSpec{Domains: true, PrivateDenied: true}
	addrs := []string{"https://api.opengent.example"}
	inst := provider.Instance{ID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_1"}
	target := sandbox.Target{ID: "tgt_1", TenantID: "tnt_1", EgressMode: domain.SandboxEgressModeTunnel}

	cases := []struct {
		name  string
		batch bool
	}{
		{name: "5msRTT/Before_WithScope_3RTTs", batch: false},
		{name: "5msRTT/After_WithScopeReadBatch_1RTT", batch: true},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			db := &egressPlatformRBFakeDB{
				skipHistory: true,
				egressState: &sqlc.InstancePlatformEgress{InstanceID: inst.ID, TenantID: inst.TenantID},
			}
			st, base := newBenchEgressPlatformStore(db, tc.batch, simulatedRTT)
			svc := newTestPlatformEgressService(st, &egressPlatformRBClock{t: now}, &egressPlatformRBDriver{})
			ctx := context.Background()

			b.ResetTimer()
			for range b.N {
				if _, err := svc.PlatformEgressFor(ctx, inst, target, spec, addrs); err != nil {
					b.Fatalf("PlatformEgressFor: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(base.rtts.Load())/float64(b.N), "simulated_rtts/op")
			b.ReportMetric(float64(base.readPhaseRTTs.Load())/float64(b.N), "read_phase_rtts/op")
			b.ReportMetric(float64(base.batchCalls.Load())/float64(b.N), "batch_calls/op")
			b.ReportMetric(float64(base.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
		})
	}
}

func BenchmarkEgressPlatformSyncInstanceNonPlatform(b *testing.B) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	const simulatedRTT = 5 * time.Millisecond
	spec := provider.EgressSpec{Domains: true, PrivateDenied: true}
	addrs := []string{"https://api.opengent.example"}
	minimal := domain.MinimalPlatformEgress(addrs, spec)
	minimalRaw, err := json.Marshal(minimal)
	if err != nil {
		b.Fatalf("marshal minimal: %v", err)
	}
	row := sqlc.ListPlatformEgressInstancesRow{
		ID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_1", EgressMode: domain.SandboxEgressModeTunnel,
	}

	cases := []struct {
		name  string
		batch bool
	}{
		{name: "5msRTT/Before_WithScope_4ReadRTTs", batch: false},
		{name: "5msRTT/After_WithScopeReadBatch_1ReadRTT", batch: true},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			db := &egressPlatformRBFakeDB{
				skipHistory:    true,
				keepStateOnDel: true,
				targetCfg:      &sqlc.TargetSandboxConfig{TenantID: "tnt_1", TargetID: "tgt_1", Driver: "opensandbox"},
				egressState: &sqlc.InstancePlatformEgress{
					InstanceID: "ins_1", TenantID: "tnt_1", AppliedPolicy: minimalRaw, AppliedDigest: minimal.Digest(),
				},
			}
			st, base := newBenchEgressPlatformStore(db, tc.batch, simulatedRTT)
			svc := newTestPlatformEgressService(st, &egressPlatformRBClock{t: now}, &egressPlatformRBDriver{})
			ctx := context.Background()

			b.ResetTimer()
			for range b.N {
				if _, err := svc.syncPlatformInstance(ctx, row, now, false); err != nil {
					b.Fatalf("syncPlatformInstance: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(base.rtts.Load())/float64(b.N), "simulated_rtts/op")
			b.ReportMetric(float64(base.readPhaseRTTs.Load())/float64(b.N), "read_phase_rtts/op")
			b.ReportMetric(float64(base.batchCalls.Load())/float64(b.N), "batch_calls/op")
			b.ReportMetric(float64(base.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
		})
	}
}
