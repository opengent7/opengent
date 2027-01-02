package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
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
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

type modelSweepersRow struct {
	val any
	err error
}

func (r modelSweepersRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return scanStructFields(r.val, dest...)
}

type modelSweepersListCall struct {
	dueBefore pgtype.Timestamptz
	pageLimit int32
}

type modelSweepersFakeDB struct {
	mu sync.Mutex

	dueSyncRows []sqlc.ListDueModelSyncProvidersRow
	listSyncErr error
	gwProviders map[string]sqlc.ModelGatewayProvider
	catalogRows map[string][]sqlc.ListModelCatalogEntriesForSyncRow

	dueTestRows   []sqlc.ListDueModelProviderTestsRow
	listTestErr   error
	tenants       map[string]sqlc.Tenant
	recordTestErr error
	onRecordTest  func(ctx context.Context, tenantID, providerID string) error

	syncListCalls     []modelSweepersListCall
	testListCalls     []modelSweepersListCall
	syncedProviders   []string
	recordedTestPairs []string

	queries       atomic.Int64
	listSyncCalls atomic.Int64
	listTestCalls atomic.Int64
	auditInserts  atomic.Int64
}

func (d *modelSweepersFakeDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: LockTenantModelRouteAutoGroups :exec"):
		return pgconn.NewCommandTag("SELECT 0"), nil

	case strings.Contains(sql, "name: InsertAuditLog :exec"):
		d.auditInserts.Add(1)
		return pgconn.NewCommandTag("INSERT 0 1"), nil

	case strings.Contains(sql, "name: RecordModelProviderTest :execrows"):
		if len(args) != 7 {
			return pgconn.CommandTag{}, fmt.Errorf("RecordModelProviderTest args len=%d, want 7", len(args))
		}
		tenantID, _ := args[5].(string)
		providerID, _ := args[6].(string)
		d.mu.Lock()
		hook := d.onRecordTest
		err := d.recordTestErr

		d.recordedTestPairs = append(d.recordedTestPairs, tenantID+"/"+providerID)

		d.mu.Unlock()
		if hook != nil {
			if hookErr := hook(ctx, tenantID, providerID); hookErr != nil {
				return pgconn.CommandTag{}, hookErr
			}
		}
		if err != nil {
			return pgconn.CommandTag{}, err
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
	}
}

func (d *modelSweepersFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: ListDueModelSyncProviders :many"):
		d.listSyncCalls.Add(1)
		if len(args) != 2 {
			return nil, fmt.Errorf("ListDueModelSyncProviders args len=%d, want 2", len(args))
		}
		dueBefore, _ := args[0].(pgtype.Timestamptz)
		pageLimit, _ := args[1].(int32)
		d.mu.Lock()

		d.syncListCalls = append(d.syncListCalls, modelSweepersListCall{dueBefore: dueBefore, pageLimit: pageLimit})

		err := d.listSyncErr
		rows := append([]sqlc.ListDueModelSyncProvidersRow(nil), d.dueSyncRows...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.ListDueModelSyncProvidersRow]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "name: ListDueModelProviderTests :many"):
		d.listTestCalls.Add(1)
		if len(args) != 2 {
			return nil, fmt.Errorf("ListDueModelProviderTests args len=%d, want 2", len(args))
		}
		dueBefore, _ := args[0].(pgtype.Timestamptz)
		pageLimit, _ := args[1].(int32)
		d.mu.Lock()

		d.testListCalls = append(d.testListCalls, modelSweepersListCall{dueBefore: dueBefore, pageLimit: pageLimit})

		err := d.listTestErr
		rows := append([]sqlc.ListDueModelProviderTestsRow(nil), d.dueTestRows...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.ListDueModelProviderTestsRow]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "name: ListModelCatalogEntriesForSync :many"):
		if len(args) != 2 {
			return nil, fmt.Errorf("ListModelCatalogEntriesForSync args len=%d, want 2", len(args))
		}
		key := fmt.Sprintf("%v/%v", args[0], args[1])
		d.mu.Lock()
		rows := append([]sqlc.ListModelCatalogEntriesForSyncRow(nil), d.catalogRows[key]...)
		d.mu.Unlock()
		return &structRows[sqlc.ListModelCatalogEntriesForSyncRow]{rows: rows, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (d *modelSweepersFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: GetModelGatewayProviderForUpdate :one"):
		if len(args) != 2 {
			return modelSweepersRow{err: fmt.Errorf("GetModelGatewayProviderForUpdate args len=%d, want 2", len(args))}
		}
		key := fmt.Sprintf("%v/%v", args[0], args[1])
		d.mu.Lock()
		p, ok := d.gwProviders[key]
		d.mu.Unlock()
		if !ok {
			return modelSweepersRow{err: pgx.ErrNoRows}
		}
		return modelSweepersRow{val: p}

	case strings.Contains(sql, "name: RecordModelGatewayProviderSync :one"):
		if len(args) != 6 {
			return modelSweepersRow{err: fmt.Errorf("RecordModelGatewayProviderSync args len=%d, want 6", len(args))}
		}
		syncedAt, _ := args[0].(pgtype.Timestamptz)
		result, _ := args[1].(string)
		modelsRaw, _ := args[2].([]byte)
		truncated, _ := args[3].(bool)
		tenantID, _ := args[4].(string)
		id, _ := args[5].(string)
		key := tenantID + "/" + id
		d.mu.Lock()
		p := d.gwProviders[key]
		p.ID = id
		p.TenantID = tenantID
		p.LastSyncedAt = syncedAt
		p.LastSyncResult = result
		if modelsRaw != nil {
			p.LastSyncModels = append([]byte(nil), modelsRaw...)
			p.LastSyncModelsAt = syncedAt
			p.LastSyncTruncated = truncated
		}
		d.gwProviders[key] = p

		d.syncedProviders = append(d.syncedProviders, key)

		d.mu.Unlock()
		return modelSweepersRow{val: p}

	case strings.Contains(sql, "name: GetTenant :one"):
		if len(args) != 1 {
			return modelSweepersRow{err: fmt.Errorf("GetTenant args len=%d, want 1", len(args))}
		}
		tenantID, _ := args[0].(string)
		d.mu.Lock()
		tnt, ok := d.tenants[tenantID]
		d.mu.Unlock()
		if !ok {
			return modelSweepersRow{err: pgx.ErrNoRows}
		}
		return modelSweepersRow{val: tnt}

	default:
		return modelSweepersRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

type modelSweepersBaseStore struct {
	db *modelSweepersFakeDB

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

func (s *modelSweepersBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
}

func (s *modelSweepersBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *modelSweepersBaseStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.addRTT(1)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *modelSweepersBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)

	s.mu.Lock()
	s.withScopeScopes = append(s.withScopeScopes, scope)
	s.mu.Unlock()

	s.addRTT(1)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *modelSweepersBaseStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withTxCalls.Add(1)

	s.mu.Lock()
	s.withTxScopes = append(s.withTxScopes, scope)
	s.mu.Unlock()

	s.addRTT(1)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.addRTT(1) }}), nil)
	s.addRTT(1)
	return err
}

type modelSweepersFallbackStore struct {
	modelSweepersBaseStore
}

type modelSweepersBatchStore struct {
	modelSweepersBaseStore
}

func (s *modelSweepersBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.batchCalls.Add(1)

	s.mu.Lock()
	s.batchScopes = append(s.batchScopes, scope)
	s.batchStepCounts = append(s.batchStepCounts, len(steps))
	s.mu.Unlock()

	return storetest.RunReadBatch(s.db, func(_ []storetest.CapturedQuery) error {
		s.addRTT(1)
		return nil
	}, steps...)
}

type modelSweepersStoreMode struct {
	name  string
	batch bool
	make  func(db *modelSweepersFakeDB) (Store, *modelSweepersBaseStore)
}

func modelSweepersStoreModes() []modelSweepersStoreMode {
	return []modelSweepersStoreMode{
		{
			name:  "WithScopeReadBatch",
			batch: true,
			make: func(db *modelSweepersFakeDB) (Store, *modelSweepersBaseStore) {
				st := &modelSweepersBatchStore{modelSweepersBaseStore: modelSweepersBaseStore{db: db}}
				return st, &st.modelSweepersBaseStore
			},
		},
		{
			name:  "FallbackWithScope",
			batch: false,
			make: func(db *modelSweepersFakeDB) (Store, *modelSweepersBaseStore) {
				st := &modelSweepersFallbackStore{modelSweepersBaseStore: modelSweepersBaseStore{db: db}}
				return st, &st.modelSweepersBaseStore
			},
		},
	}
}

type modelSyncStubTester struct {
	mu    sync.Mutex
	calls []string
	fn    func(ctx context.Context, tenantID, id string) (gateway.ModelDiscoveryResult, error)
}

func (t *modelSyncStubTester) TestModelConnection(context.Context, string, string) (gateway.ConnectionTestResult, error) {
	return gateway.ConnectionTestResult{}, nil
}

func (t *modelSyncStubTester) ListUpstreamModels(ctx context.Context, tenantID, id string) (gateway.ModelDiscoveryResult, error) {
	t.mu.Lock()
	t.calls = append(t.calls, tenantID+"/"+id)
	fn := t.fn
	t.mu.Unlock()
	if fn != nil {
		return fn(ctx, tenantID, id)
	}
	return gateway.ModelDiscoveryResult{
		Models: []modelgateway.UpstreamModel{{ID: "gpt-5"}},
	}, nil
}

func (t *modelSyncStubTester) TestModelAccount(context.Context, string, string, string) (gateway.ConnectionTestResult, error) {
	return gateway.ConnectionTestResult{}, nil
}

func (t *modelSyncStubTester) callsSnapshot() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.calls...)
}

type modelProviderStubTester struct {
	mu    sync.Mutex
	calls []string
	fn    func(ctx context.Context, tenantID, id string) (gateway.ConnectionTestResult, error)
}

func (t *modelProviderStubTester) TestModelProvider(ctx context.Context, tenantID, id string) (gateway.ConnectionTestResult, error) {
	t.mu.Lock()
	t.calls = append(t.calls, tenantID+"/"+id)
	fn := t.fn
	t.mu.Unlock()
	if fn != nil {
		return fn(ctx, tenantID, id)
	}
	return gateway.ConnectionTestResult{OK: true, LatencyMS: 12}, nil
}

func (t *modelProviderStubTester) callsSnapshot() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.calls...)
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestModelSweepersReadBatch_SweepModelSyncIdle(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	interval := 4 * time.Hour
	wantDueBefore := now.Add(-interval).UTC()

	type outcome struct {
		listCalls  []modelSweepersListCall
		testerCall int
		txCalls    int64
	}
	var (
		mu      sync.Mutex
		results = make(map[string]outcome, 2)
	)

	for _, mode := range modelSweepersStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := &modelSweepersFakeDB{}
			st, base := mode.make(db)
			tester := &modelSyncStubTester{}
			svc := NewModelGatewayService(st, audit.NewRecorder(clocktest.New(now)), nil).
				WithConnectionTester(tester).
				WithModelSync(nil, clocktest.New(now), interval, discardLogger())

			err := svc.SweepModelSync(t.Context(), now)
			if err != nil {
				t.Fatalf("SweepModelSync idle: %v", err)
			}

			if got := db.listSyncCalls.Load(); got != 1 {
				t.Fatalf("ListDueModelSyncProviders calls = %d, want 1", got)
			}
			if len(db.syncListCalls) != 1 {
				t.Fatalf("syncListCalls len = %d, want 1", len(db.syncListCalls))
			}
			if !db.syncListCalls[0].dueBefore.Valid || !db.syncListCalls[0].dueBefore.Time.Equal(wantDueBefore) {
				t.Fatalf("dueBefore = %+v, want %v", db.syncListCalls[0].dueBefore, wantDueBefore)
			}
			if db.syncListCalls[0].pageLimit != modelSyncBatch {
				t.Fatalf("pageLimit = %d, want %d", db.syncListCalls[0].pageLimit, modelSyncBatch)
			}
			if got := len(tester.callsSnapshot()); got != 0 {
				t.Fatalf("tester calls = %d, want 0", got)
			}
			if got := base.withTxCalls.Load(); got != 0 {
				t.Fatalf("WithScopeTx calls = %d, want 0", got)
			}

			wantScope := []store.Scope{{Platform: true, ReadOnly: true}}
			if mode.batch {
				if got := base.batchCalls.Load(); got != 1 {
					t.Fatalf("batchCalls = %d, want 1", got)
				}
				if got := base.withScopeCalls.Load(); got != 0 {
					t.Fatalf("withScopeCalls = %d, want 0", got)
				}
				if got := base.rtts.Load(); got != 1 {
					t.Fatalf("simulated RTTs = %d, want 1", got)
				}
				if !reflect.DeepEqual(base.batchScopes, wantScope) {
					t.Fatalf("batchScopes = %+v, want %+v", base.batchScopes, wantScope)
				}
				if !reflect.DeepEqual(base.batchStepCounts, []int{1}) {
					t.Fatalf("batchStepCounts = %v, want [1]", base.batchStepCounts)
				}
			} else {
				if got := base.withScopeCalls.Load(); got != 1 {
					t.Fatalf("withScopeCalls = %d, want 1", got)
				}
				if got := base.batchCalls.Load(); got != 0 {
					t.Fatalf("batchCalls = %d, want 0", got)
				}
				if got := base.rtts.Load(); got != 3 {
					t.Fatalf("simulated RTTs = %d, want 3", got)
				}
				if !reflect.DeepEqual(base.withScopeScopes, wantScope) {
					t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, wantScope)
				}
			}

			mu.Lock()
			results[mode.name] = outcome{
				listCalls:  append([]modelSweepersListCall(nil), db.syncListCalls...),
				testerCall: len(tester.callsSnapshot()),
				txCalls:    base.withTxCalls.Load(),
			}
			mu.Unlock()
		})
	}

	if len(results) == 2 {
		if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	}
}

func TestModelSweepersReadBatch_SweepModelSyncNonEmptyCandidates(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	candidates := []sqlc.ListDueModelSyncProvidersRow{
		{TenantID: "tnt_a", ID: "mgw_1"},
		{TenantID: "tnt_b", ID: "mgw_2"},
	}

	type outcome struct {
		testerCalls     []string
		syncedProviders []string
		txScopes        []store.Scope
		auditInserts    int64
	}
	results := make(map[string]outcome, 2)

	for _, mode := range modelSweepersStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := &modelSweepersFakeDB{
				dueSyncRows: candidates,
				gwProviders: map[string]sqlc.ModelGatewayProvider{
					"tnt_a/mgw_1": {ID: "mgw_1", TenantID: "tnt_a", Name: "Alpha", ModelSync: "on", FetchModels: true},
					"tnt_b/mgw_2": {ID: "mgw_2", TenantID: "tnt_b", Name: "Beta", ModelSync: "on", FetchModels: true},
				},
				catalogRows: map[string][]sqlc.ListModelCatalogEntriesForSyncRow{
					"tnt_a/mgw_1": {{ID: "mce_1", BackendModel: "gpt-5", ModelSlug: "gpt-5", Enabled: true}},
					"tnt_b/mgw_2": {{ID: "mce_2", BackendModel: "gpt-5", ModelSlug: "gpt-5", Enabled: true}},
				},
			}
			st, base := mode.make(db)
			tester := &modelSyncStubTester{}
			svc := NewModelGatewayService(st, audit.NewRecorder(clocktest.New(now)), nil).
				WithConnectionTester(tester).
				WithModelSync(nil, clocktest.New(now), DefaultModelSyncInterval, discardLogger())

			if err := svc.SweepModelSync(t.Context(), now); err != nil {
				t.Fatalf("SweepModelSync non-empty: %v", err)
			}

			wantPairs := []string{"tnt_a/mgw_1", "tnt_b/mgw_2"}
			gotTesterCalls := tester.callsSnapshot()
			slices.Sort(gotTesterCalls)
			if !reflect.DeepEqual(gotTesterCalls, wantPairs) {
				t.Fatalf("tester calls = %v, want %v", gotTesterCalls, wantPairs)
			}
			db.mu.Lock()
			gotSynced := append([]string(nil), db.syncedProviders...)
			db.mu.Unlock()
			slices.Sort(gotSynced)
			if !reflect.DeepEqual(gotSynced, wantPairs) {
				t.Fatalf("syncedProviders = %v, want %v", gotSynced, wantPairs)
			}
			wantTxScopes := []store.Scope{{TenantID: "tnt_a"}, {TenantID: "tnt_b"}}
			base.mu.Lock()
			gotTxScopes := append([]store.Scope(nil), base.withTxScopes...)
			base.mu.Unlock()
			slices.SortFunc(gotTxScopes, func(a, b store.Scope) int {
				return strings.Compare(a.TenantID, b.TenantID)
			})
			if !reflect.DeepEqual(gotTxScopes, wantTxScopes) {
				t.Fatalf("withTxScopes = %+v, want %+v", gotTxScopes, wantTxScopes)
			}
			if got := db.auditInserts.Load(); got != 2 {
				t.Fatalf("auditInserts = %d, want 2", got)
			}

			wantReadScope := []store.Scope{{Platform: true, ReadOnly: true}}
			if mode.batch {
				if base.batchCalls.Load() != 1 || !reflect.DeepEqual(base.batchScopes, wantReadScope) {
					t.Fatalf("batchCalls=%d batchScopes=%+v", base.batchCalls.Load(), base.batchScopes)
				}
				if base.withScopeCalls.Load() != 0 {
					t.Fatalf("withScopeCalls = %d, want 0", base.withScopeCalls.Load())
				}
			} else {
				if base.withScopeCalls.Load() != 1 || !reflect.DeepEqual(base.withScopeScopes, wantReadScope) {
					t.Fatalf("withScopeCalls=%d withScopeScopes=%+v", base.withScopeCalls.Load(), base.withScopeScopes)
				}
			}

			results[mode.name] = outcome{
				testerCalls:     gotTesterCalls,
				syncedProviders: gotSynced,
				txScopes:        gotTxScopes,
				auditInserts:    db.auditInserts.Load(),
			}
		})
	}

	if len(results) == 2 {
		if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	}
}

func TestModelSweepersReadBatch_SweepModelSyncNilTesterAndDBError(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	dbBoom := errors.New("db list due model sync failed")

	t.Run("NilTester", func(t *testing.T) {
		results := make(map[string]int64, 2)
		for _, mode := range modelSweepersStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &modelSweepersFakeDB{}
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, audit.NewRecorder(clocktest.New(now)), nil)

				if err := svc.SweepModelSync(t.Context(), now); err != nil {
					t.Fatalf("SweepModelSync nil tester: %v", err)
				}
				totalCalls := base.batchCalls.Load() + base.withScopeCalls.Load() + base.withTxCalls.Load() + db.queries.Load()
				if totalCalls != 0 {
					t.Fatalf("expected 0 store/db calls when tester is nil, got %d", totalCalls)
				}
				results[mode.name] = totalCalls
			})
		}
		if len(results) == 2 && results["WithScopeReadBatch"] != results["FallbackWithScope"] {
			t.Fatalf("parity mismatch: %+v", results)
		}
	})

	t.Run("DBErrorPropagation", func(t *testing.T) {
		type outcome struct {
			errMsg      string
			matchesBoom bool
			testerCalls int
			txCalls     int64
		}
		results := make(map[string]outcome, 2)
		for _, mode := range modelSweepersStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &modelSweepersFakeDB{listSyncErr: dbBoom}
				st, base := mode.make(db)
				tester := &modelSyncStubTester{}
				svc := NewModelGatewayService(st, audit.NewRecorder(clocktest.New(now)), nil).
					WithConnectionTester(tester).
					WithModelSync(nil, clocktest.New(now), 0, discardLogger())

				err := svc.SweepModelSync(t.Context(), now)
				if !errors.Is(err, dbBoom) {
					t.Fatalf("err = %v, want errors.Is(%v)", err, dbBoom)
				}
				if !strings.HasPrefix(err.Error(), "list due model sync: ") {
					t.Fatalf("err = %q, want prefix %q", err.Error(), "list due model sync: ")
				}
				if len(db.syncListCalls) != 1 || !db.syncListCalls[0].dueBefore.Time.Equal(now.Add(-DefaultModelSyncInterval).UTC()) {
					t.Fatalf("default interval dueBefore mismatch: %+v", db.syncListCalls)
				}
				if len(tester.callsSnapshot()) != 0 || base.withTxCalls.Load() != 0 {
					t.Fatalf("expected zero downstream calls on list error: tester=%d tx=%d", len(tester.callsSnapshot()), base.withTxCalls.Load())
				}

				results[mode.name] = outcome{
					errMsg:      err.Error(),
					matchesBoom: errors.Is(err, dbBoom),
					testerCalls: len(tester.callsSnapshot()),
					txCalls:     base.withTxCalls.Load(),
				}
			})
		}
		if len(results) == 2 {
			if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
				t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		}
	})
}

func TestModelSweepersReadBatch_SweepModelProviderTestsIdle(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	interval := 3 * time.Hour
	wantDueBefore := now.Add(-interval).UTC()

	type outcome struct {
		listCalls  []modelSweepersListCall
		testerCall int
		writeCalls int
	}
	results := make(map[string]outcome, 2)

	for _, mode := range modelSweepersStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := &modelSweepersFakeDB{}
			st, base := mode.make(db)
			tester := &modelProviderStubTester{}
			svc := NewModelProviderService(st, nil, nil).
				WithTester(tester).
				WithAutoTest(interval, discardLogger())

			if err := svc.SweepModelProviderTests(t.Context(), now); err != nil {
				t.Fatalf("SweepModelProviderTests idle: %v", err)
			}

			if got := db.listTestCalls.Load(); got != 1 {
				t.Fatalf("ListDueModelProviderTests calls = %d, want 1", got)
			}
			if len(db.testListCalls) != 1 {
				t.Fatalf("testListCalls len = %d, want 1", len(db.testListCalls))
			}
			if !db.testListCalls[0].dueBefore.Valid || !db.testListCalls[0].dueBefore.Time.Equal(wantDueBefore) {
				t.Fatalf("dueBefore = %+v, want %v", db.testListCalls[0].dueBefore, wantDueBefore)
			}
			if db.testListCalls[0].pageLimit != modelProviderTestBatch {
				t.Fatalf("pageLimit = %d, want %d", db.testListCalls[0].pageLimit, modelProviderTestBatch)
			}
			if got := len(tester.callsSnapshot()); got != 0 {
				t.Fatalf("tester calls = %d, want 0", got)
			}
			if got := len(db.recordedTestPairs); got != 0 {
				t.Fatalf("recordedTestPairs = %v, want empty", db.recordedTestPairs)
			}

			wantScope := []store.Scope{{Platform: true, ReadOnly: true}}
			if mode.batch {
				if got := base.batchCalls.Load(); got != 1 {
					t.Fatalf("batchCalls = %d, want 1", got)
				}
				if got := base.withScopeCalls.Load(); got != 0 {
					t.Fatalf("withScopeCalls = %d, want 0", got)
				}
				if got := base.rtts.Load(); got != 1 {
					t.Fatalf("simulated RTTs = %d, want 1", got)
				}
				if !reflect.DeepEqual(base.batchScopes, wantScope) {
					t.Fatalf("batchScopes = %+v, want %+v", base.batchScopes, wantScope)
				}
				if !reflect.DeepEqual(base.batchStepCounts, []int{1}) {
					t.Fatalf("batchStepCounts = %v, want [1]", base.batchStepCounts)
				}
			} else {
				if got := base.withScopeCalls.Load(); got != 1 {
					t.Fatalf("withScopeCalls = %d, want 1", got)
				}
				if got := base.batchCalls.Load(); got != 0 {
					t.Fatalf("batchCalls = %d, want 0", got)
				}
				if got := base.rtts.Load(); got != 3 {
					t.Fatalf("simulated RTTs = %d, want 3", got)
				}
				if !reflect.DeepEqual(base.withScopeScopes, wantScope) {
					t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, wantScope)
				}
			}

			results[mode.name] = outcome{
				listCalls:  append([]modelSweepersListCall(nil), db.testListCalls...),
				testerCall: len(tester.callsSnapshot()),
				writeCalls: len(db.recordedTestPairs),
			}
		})
	}

	if len(results) == 2 {
		if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	}
}

func TestModelSweepersReadBatch_SweepModelProviderTestsNonEmptyCandidates(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name       string
		candidates []sqlc.ListDueModelProviderTestsRow
	}{
		{
			name: "SingleCandidate",
			candidates: []sqlc.ListDueModelProviderTestsRow{
				{TenantID: "tnt_a", ID: "mpv_1"},
			},
		},
		{
			name: "MultipleCandidatesConcurrent",
			candidates: []sqlc.ListDueModelProviderTestsRow{
				{TenantID: "tnt_a", ID: "mpv_1"},
				{TenantID: "tnt_b", ID: "mpv_2"},
				{TenantID: "tnt_c", ID: "mpv_3"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			type outcome struct {
				testerCalls   []string
				recordedPairs []string
				tenantScopes  []store.Scope
			}
			results := make(map[string]outcome, 2)

			for _, mode := range modelSweepersStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					tenants := make(map[string]sqlc.Tenant, len(tc.candidates))
					wantPairs := make([]string, 0, len(tc.candidates))
					for _, c := range tc.candidates {
						tenants[c.TenantID] = sqlc.Tenant{ID: c.TenantID, ModelProviderAutoTest: true}
						wantPairs = append(wantPairs, c.TenantID+"/"+c.ID)
					}
					db := &modelSweepersFakeDB{
						dueTestRows: tc.candidates,
						tenants:     tenants,
					}
					st, base := mode.make(db)
					tester := &modelProviderStubTester{
						fn: func(_ context.Context, _, _ string) (gateway.ConnectionTestResult, error) {
							return gateway.ConnectionTestResult{OK: true, LatencyMS: 18, CheckedAt: now}, nil
						},
					}
					svc := NewModelProviderService(st, nil, nil).
						WithTester(tester).
						WithAutoTest(time.Hour, discardLogger())

					if err := svc.SweepModelProviderTests(t.Context(), now); err != nil {
						t.Fatalf("SweepModelProviderTests: %v", err)
					}

					gotCalls := tester.callsSnapshot()
					slices.Sort(gotCalls)
					slices.Sort(wantPairs)
					if !reflect.DeepEqual(gotCalls, wantPairs) {
						t.Fatalf("tester calls = %v, want %v", gotCalls, wantPairs)
					}

					db.mu.Lock()
					gotRecorded := append([]string(nil), db.recordedTestPairs...)
					db.mu.Unlock()
					slices.Sort(gotRecorded)
					if !reflect.DeepEqual(gotRecorded, wantPairs) {
						t.Fatalf("recordedTestPairs = %v, want %v", gotRecorded, wantPairs)
					}

					wantReadScope := store.Scope{Platform: true, ReadOnly: true}
					var tenantWriteScopes []store.Scope
					if mode.batch {
						if base.batchCalls.Load() != 1 || !reflect.DeepEqual(base.batchScopes, []store.Scope{wantReadScope}) {
							t.Fatalf("batchCalls=%d batchScopes=%+v", base.batchCalls.Load(), base.batchScopes)
						}
						tenantWriteScopes = append([]store.Scope(nil), base.withScopeScopes...)
					} else {
						if len(base.withScopeScopes) != 1+len(tc.candidates) || base.withScopeScopes[0] != wantReadScope {
							t.Fatalf("withScopeScopes = %+v", base.withScopeScopes)
						}
						tenantWriteScopes = append([]store.Scope(nil), base.withScopeScopes[1:]...)
					}
					slices.SortFunc(tenantWriteScopes, func(a, b store.Scope) int {
						return strings.Compare(a.TenantID, b.TenantID)
					})
					if len(tenantWriteScopes) != len(tc.candidates) {
						t.Fatalf("tenantWriteScopes len = %d, want %d", len(tenantWriteScopes), len(tc.candidates))
					}

					results[mode.name] = outcome{
						testerCalls:   gotCalls,
						recordedPairs: gotRecorded,
						tenantScopes:  tenantWriteScopes,
					}
				})
			}

			if len(results) == 2 {
				if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
					t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
				}
			}
		})
	}
}

func TestModelSweepersReadBatch_SweepModelProviderTestsCancelNilAndDBError(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	dbBoom := errors.New("db list due model provider tests failed")

	t.Run("NilTester", func(t *testing.T) {
		results := make(map[string]int64, 2)
		for _, mode := range modelSweepersStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &modelSweepersFakeDB{}
				st, base := mode.make(db)
				svc := NewModelProviderService(st, nil, nil)

				if err := svc.SweepModelProviderTests(t.Context(), now); err != nil {
					t.Fatalf("SweepModelProviderTests nil tester: %v", err)
				}
				totalCalls := base.batchCalls.Load() + base.withScopeCalls.Load() + db.queries.Load()
				if totalCalls != 0 {
					t.Fatalf("expected 0 store/db calls when tester is nil, got %d", totalCalls)
				}
				results[mode.name] = totalCalls
			})
		}
		if len(results) == 2 && results["WithScopeReadBatch"] != results["FallbackWithScope"] {
			t.Fatalf("parity mismatch: %+v", results)
		}
	})

	t.Run("ContextCancellation", func(t *testing.T) {
		type outcome struct {
			isCanceled    bool
			recordedCount int
		}
		results := make(map[string]outcome, 2)

		for _, mode := range modelSweepersStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()

				db := &modelSweepersFakeDB{
					dueTestRows: []sqlc.ListDueModelProviderTestsRow{
						{TenantID: "tnt_a", ID: "mpv_1"},
						{TenantID: "tnt_b", ID: "mpv_2"},
					},
					tenants: map[string]sqlc.Tenant{
						"tnt_a": {ID: "tnt_a", ModelProviderAutoTest: true},
						"tnt_b": {ID: "tnt_b", ModelProviderAutoTest: true},
					},
				}
				st, _ := mode.make(db)
				tester := &modelProviderStubTester{
					fn: func(_ context.Context, _, _ string) (gateway.ConnectionTestResult, error) {
						cancel()
						return gateway.ConnectionTestResult{}, context.Canceled
					},
				}
				svc := NewModelProviderService(st, nil, nil).
					WithTester(tester).
					WithAutoTest(time.Hour, discardLogger())

				err := svc.SweepModelProviderTests(ctx, now)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("err = %v, want context.Canceled", err)
				}
				db.mu.Lock()
				recordedCount := len(db.recordedTestPairs)
				db.mu.Unlock()
				if recordedCount != 0 {
					t.Fatalf("recordedCount = %d, want 0 after cancellation", recordedCount)
				}

				results[mode.name] = outcome{
					isCanceled:    errors.Is(err, context.Canceled),
					recordedCount: recordedCount,
				}
			})
		}

		if len(results) == 2 {
			if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
				t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		}
	})

	t.Run("DBErrorPropagation", func(t *testing.T) {
		type outcome struct {
			errMsg      string
			matchesBoom bool
			testerCalls int
			writeCalls  int
		}
		results := make(map[string]outcome, 2)

		for _, mode := range modelSweepersStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &modelSweepersFakeDB{listTestErr: dbBoom}
				st, _ := mode.make(db)
				tester := &modelProviderStubTester{}
				svc := NewModelProviderService(st, nil, nil).
					WithTester(tester).
					WithAutoTest(0, discardLogger())

				err := svc.SweepModelProviderTests(t.Context(), now)
				if !errors.Is(err, dbBoom) {
					t.Fatalf("err = %v, want errors.Is(%v)", err, dbBoom)
				}
				if !strings.HasPrefix(err.Error(), "list due model provider tests: ") {
					t.Fatalf("err = %q, want prefix %q", err.Error(), "list due model provider tests: ")
				}
				if len(db.testListCalls) != 1 || !db.testListCalls[0].dueBefore.Time.Equal(now.Add(-DefaultModelProviderTestInterval).UTC()) {
					t.Fatalf("default interval dueBefore mismatch: %+v", db.testListCalls)
				}
				if len(tester.callsSnapshot()) != 0 || len(db.recordedTestPairs) != 0 {
					t.Fatalf("expected zero downstream calls on list error: tester=%d writes=%d", len(tester.callsSnapshot()), len(db.recordedTestPairs))
				}

				results[mode.name] = outcome{
					errMsg:      err.Error(),
					matchesBoom: errors.Is(err, dbBoom),
					testerCalls: len(tester.callsSnapshot()),
					writeCalls:  len(db.recordedTestPairs),
				}
			})
		}

		if len(results) == 2 {
			if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
				t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		}
	})
}
