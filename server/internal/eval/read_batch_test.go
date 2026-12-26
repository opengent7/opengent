package eval

import (
	"context"
	"encoding/base64"
	"encoding/json"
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

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errEvalReadBatchQueued = errors.New("test: sqlc query queued into eval read batch")

type evalCapturedQuery struct {
	sql  string
	args []any
}

type evalCaptureDBTX struct {
	queries []evalCapturedQuery
}

func (c *evalCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, evalCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errEvalReadBatchQueued
}

func (c *evalCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, evalCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errEvalReadBatchQueued
}

func (c *evalCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, evalCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return evalCaptureRow{}
}

type evalCaptureRow struct{}

func (evalCaptureRow) Scan(_ ...any) error { return errEvalReadBatchQueued }

type evalReplayDBTX struct {
	db       *evalReadFakeDB
	captured []evalCapturedQuery
	used     int
}

func (r *evalReplayDBTX) nextCaptured() (evalCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return evalCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *evalReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *evalReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *evalReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return evalStructRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type evalCountingDBTX struct {
	db     *evalReadFakeDB
	onCall func()
}

func (c *evalCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *evalCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *evalCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

func scanEvalStructFields(val any, dest ...any) error {
	rv := reflect.ValueOf(val)
	if rv.Kind() == reflect.Pointer {
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return fmt.Errorf("scanEvalStructFields: expected struct, got %T", val)
	}
	if rv.NumField() != len(dest) {
		return fmt.Errorf("scanEvalStructFields(%T): got %d dests, want %d", val, len(dest), rv.NumField())
	}
	for i := range len(dest) {
		dv := reflect.ValueOf(dest[i])
		if dv.Kind() != reflect.Pointer || dv.IsNil() {
			return fmt.Errorf("scanEvalStructFields(%T): dest[%d] is not a non-nil pointer", val, i)
		}
		dv.Elem().Set(rv.Field(i))
	}
	return nil
}

type evalStructRow struct {
	val any
	err error
}

func (r evalStructRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return scanEvalStructFields(r.val, dest...)
}

type evalStructRows[T any] struct {
	rows    []T
	idx     int
	scanErr error
	rowsErr error
}

func (*evalStructRows[T]) Close()                                       {}
func (r *evalStructRows[T]) Err() error                                 { return r.rowsErr }
func (*evalStructRows[T]) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*evalStructRows[T]) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*evalStructRows[T]) RawValues() [][]byte                          { return nil }
func (*evalStructRows[T]) Conn() *pgx.Conn                              { return nil }
func (*evalStructRows[T]) TypeMap() *pgtype.Map                         { return nil }
func (*evalStructRows[T]) Values() ([]any, error)                       { return nil, nil }
func (r *evalStructRows[T]) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *evalStructRows[T]) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	return scanEvalStructFields(r.rows[r.idx-1], dest...)
}

type evalInstanceKey struct {
	tenantID   string
	instanceID string
}

type evalReadFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	suites    map[string]sqlc.EvalSuite
	runs      map[string]sqlc.EvalRun
	trials    []sqlc.EvalTrial
	instances map[evalInstanceKey]sqlc.AgentInstance
	fixtures  []sqlc.EvalRecordedFixture
	pending   []sqlc.ListPendingAsyncEvalTrialsRow

	getSuiteErr            error
	listSuitesErr          error
	getRunErr              error
	listRunsErr            error
	listTrialsJoinErr      error
	listTrialsJoinScanErr  error
	listTrialsJoinRowsErr  error
	getTrialJoinErr        error
	listFixturesErr        error
	listPendingErr         error
	getInstanceAnyStateErr error

	queries             atomic.Int64
	instanceLookupCalls atomic.Int64
	sqlNames            []string
	lastListProjectID   string
	lastStaleBefore     pgtype.Timestamptz
}

func (db *evalReadFakeDB) recordSQL(query string) {
	if db.skipHistory {
		return
	}
	name := query
	if nl := strings.IndexByte(query, '\n'); nl >= 0 {
		name = query[:nl]
	}
	db.mu.Lock()
	db.sqlNames = append(db.sqlNames, name)
	db.mu.Unlock()
}

func (db *evalReadFakeDB) lookupInstanceState(tenantID string, instanceID pgtype.Text) string {
	if !instanceID.Valid || instanceID.String == "" {
		return ""
	}
	inst, ok := db.instances[evalInstanceKey{tenantID: tenantID, instanceID: instanceID.String}]
	if !ok {
		return ""
	}
	return inst.State
}

func toListTrialWithInstanceStateRow(tr sqlc.EvalTrial, instanceState string) sqlc.ListEvalTrialsWithInstanceStateByRunRow {
	return sqlc.ListEvalTrialsWithInstanceStateByRunRow{
		ID:                 tr.ID,
		TenantID:           tr.TenantID,
		RunID:              tr.RunID,
		SuiteID:            tr.SuiteID,
		RunKind:            tr.RunKind,
		ArmKey:             tr.ArmKey,
		TargetID:           tr.TargetID,
		RouteGroupID:       tr.RouteGroupID,
		AgentVersion:       tr.AgentVersion,
		InstanceID:         tr.InstanceID,
		EvalApprovalID:     tr.EvalApprovalID,
		EvalApprovalDigest: tr.EvalApprovalDigest,
		MaxConcurrency:     tr.MaxConcurrency,
		Status:             tr.Status,
		BlockReason:        tr.BlockReason,
		GraderResults:      tr.GraderResults,
		LedgerSummary:      tr.LedgerSummary,
		StartedAt:          tr.StartedAt,
		FinishedAt:         tr.FinishedAt,
		CreatedAt:          tr.CreatedAt,
		UpdatedAt:          tr.UpdatedAt,
		RequestedModel:     tr.RequestedModel,
		SeedStatus:         tr.SeedStatus,
		SeedDigestObserved: tr.SeedDigestObserved,
		TaskSpec:           tr.TaskSpec,
		DriveState:         tr.DriveState,
		DriveAttempts:      tr.DriveAttempts,
		DriveLastError:     tr.DriveLastError,
		InstanceState:      instanceState,
	}
}

func toGetTrialWithInstanceStateRow(tr sqlc.EvalTrial, instanceState string) sqlc.GetEvalTrialWithInstanceStateRow {
	return sqlc.GetEvalTrialWithInstanceStateRow{
		ID:                 tr.ID,
		TenantID:           tr.TenantID,
		RunID:              tr.RunID,
		SuiteID:            tr.SuiteID,
		RunKind:            tr.RunKind,
		ArmKey:             tr.ArmKey,
		TargetID:           tr.TargetID,
		RouteGroupID:       tr.RouteGroupID,
		AgentVersion:       tr.AgentVersion,
		InstanceID:         tr.InstanceID,
		EvalApprovalID:     tr.EvalApprovalID,
		EvalApprovalDigest: tr.EvalApprovalDigest,
		MaxConcurrency:     tr.MaxConcurrency,
		Status:             tr.Status,
		BlockReason:        tr.BlockReason,
		GraderResults:      tr.GraderResults,
		LedgerSummary:      tr.LedgerSummary,
		StartedAt:          tr.StartedAt,
		FinishedAt:         tr.FinishedAt,
		CreatedAt:          tr.CreatedAt,
		UpdatedAt:          tr.UpdatedAt,
		RequestedModel:     tr.RequestedModel,
		SeedStatus:         tr.SeedStatus,
		SeedDigestObserved: tr.SeedDigestObserved,
		TaskSpec:           tr.TaskSpec,
		DriveState:         tr.DriveState,
		DriveAttempts:      tr.DriveAttempts,
		DriveLastError:     tr.DriveLastError,
		InstanceState:      instanceState,
	}
}

func (db *evalReadFakeDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	db.queries.Add(1)
	db.recordSQL(query)
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", query)
}

func (db *evalReadFakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.queries.Add(1)
	db.recordSQL(query)
	switch {
	case strings.Contains(query, "-- name: ListEvalSuites :many"):
		if db.listSuitesErr != nil {
			return nil, db.listSuitesErr
		}
		tenantID, _ := args[0].(string)
		projectID, _ := args[1].(string)
		if !db.skipHistory {
			db.mu.Lock()
			db.lastListProjectID = projectID
			db.mu.Unlock()
		}
		out := make([]sqlc.EvalSuite, 0, len(db.suites))
		for _, s := range db.suites {
			if s.TenantID != tenantID {
				continue
			}
			if projectID != "" && s.ProjectID != projectID {
				continue
			}
			out = append(out, s)
		}
		return &evalStructRows[sqlc.EvalSuite]{rows: out}, nil

	case strings.Contains(query, "-- name: ListEvalRunsBySuite :many"):
		if db.listRunsErr != nil {
			return nil, db.listRunsErr
		}
		tenantID, _ := args[0].(string)
		suiteID, _ := args[1].(string)
		out := make([]sqlc.EvalRun, 0, len(db.runs))
		for _, r := range db.runs {
			if r.TenantID == tenantID && r.SuiteID == suiteID {
				out = append(out, r)
			}
		}
		return &evalStructRows[sqlc.EvalRun]{rows: out}, nil

	case strings.Contains(query, "-- name: ListEvalTrialsWithInstanceStateByRun :many"):
		if db.listTrialsJoinErr != nil {
			return nil, db.listTrialsJoinErr
		}
		tenantID, _ := args[0].(string)
		runID, _ := args[1].(string)
		out := make([]sqlc.ListEvalTrialsWithInstanceStateByRunRow, 0, len(db.trials))
		for _, tr := range db.trials {
			if tr.TenantID == tenantID && tr.RunID == runID {
				out = append(out, toListTrialWithInstanceStateRow(tr, db.lookupInstanceState(tr.TenantID, tr.InstanceID)))
			}
		}
		return &evalStructRows[sqlc.ListEvalTrialsWithInstanceStateByRunRow]{
			rows:    out,
			scanErr: db.listTrialsJoinScanErr,
			rowsErr: db.listTrialsJoinRowsErr,
		}, nil

	case strings.Contains(query, "-- name: ListEvalTrialsByRun :many"):
		tenantID, _ := args[0].(string)
		runID, _ := args[1].(string)
		out := make([]sqlc.EvalTrial, 0, len(db.trials))
		for _, tr := range db.trials {
			if tr.TenantID == tenantID && tr.RunID == runID {
				out = append(out, tr)
			}
		}
		return &evalStructRows[sqlc.EvalTrial]{rows: out}, nil

	case strings.Contains(query, "-- name: ListEvalRecordedFixturesBySuite :many"):
		if db.listFixturesErr != nil {
			return nil, db.listFixturesErr
		}
		tenantID, _ := args[0].(string)
		suiteID, _ := args[1].(string)
		out := make([]sqlc.EvalRecordedFixture, 0, len(db.fixtures))
		for _, f := range db.fixtures {
			if f.TenantID == tenantID && f.SuiteID == suiteID {
				out = append(out, f)
			}
		}
		return &evalStructRows[sqlc.EvalRecordedFixture]{rows: out}, nil

	case strings.Contains(query, "-- name: ListPendingAsyncEvalTrials :many"):
		if db.listPendingErr != nil {
			return nil, db.listPendingErr
		}
		if len(args) > 0 {
			if ts, ok := args[0].(pgtype.Timestamptz); ok && !db.skipHistory {
				db.mu.Lock()
				db.lastStaleBefore = ts
				db.mu.Unlock()
			}
		}
		return &evalStructRows[sqlc.ListPendingAsyncEvalTrialsRow]{rows: db.pending}, nil
	}
	return nil, fmt.Errorf("unexpected Query: %s", query)
}

func (db *evalReadFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return evalStructRow{err: err}
	}
	db.queries.Add(1)
	db.recordSQL(query)
	switch {
	case strings.Contains(query, "-- name: GetEvalSuite :one"):
		if db.getSuiteErr != nil {
			return evalStructRow{err: db.getSuiteErr}
		}
		tenantID, _ := args[0].(string)
		suiteID, _ := args[1].(string)
		s, ok := db.suites[suiteID]
		if !ok || s.TenantID != tenantID {
			return evalStructRow{err: pgx.ErrNoRows}
		}
		return evalStructRow{val: s}

	case strings.Contains(query, "-- name: GetEvalRun :one"):
		if db.getRunErr != nil {
			return evalStructRow{err: db.getRunErr}
		}
		tenantID, _ := args[0].(string)
		runID, _ := args[1].(string)
		r, ok := db.runs[runID]
		if !ok || r.TenantID != tenantID {
			return evalStructRow{err: pgx.ErrNoRows}
		}
		return evalStructRow{val: r}

	case strings.Contains(query, "-- name: GetEvalTrialWithInstanceState :one"):
		if db.getTrialJoinErr != nil {
			return evalStructRow{err: db.getTrialJoinErr}
		}
		tenantID, _ := args[0].(string)
		trialID, _ := args[1].(string)
		for _, tr := range db.trials {
			if tr.TenantID == tenantID && tr.ID == trialID {
				return evalStructRow{val: toGetTrialWithInstanceStateRow(tr, db.lookupInstanceState(tr.TenantID, tr.InstanceID))}
			}
		}
		return evalStructRow{err: pgx.ErrNoRows}

	case strings.Contains(query, "-- name: GetEvalTrial :one"):
		tenantID, _ := args[0].(string)
		trialID, _ := args[1].(string)
		for _, tr := range db.trials {
			if tr.TenantID == tenantID && tr.ID == trialID {
				return evalStructRow{val: tr}
			}
		}
		return evalStructRow{err: pgx.ErrNoRows}

	case strings.Contains(query, "-- name: GetInstanceAnyState :one"):
		db.instanceLookupCalls.Add(1)
		if db.getInstanceAnyStateErr != nil {
			return evalStructRow{err: db.getInstanceAnyStateErr}
		}
		tenantID, _ := args[0].(string)
		instanceID, _ := args[1].(string)
		inst, ok := db.instances[evalInstanceKey{tenantID: tenantID, instanceID: instanceID}]
		if !ok {
			return evalStructRow{err: pgx.ErrNoRows}
		}
		return evalStructRow{val: inst}
	}
	return evalStructRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
}

type evalReadBaseStore struct {
	db          *evalReadFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int
	inBatch         atomic.Bool

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
}

func (s *evalReadBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *evalReadBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(*sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&evalCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

func (s *evalReadBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return fn(q, nil)
	})
}

type evalReadFallbackStore struct {
	evalReadBaseStore
}

type evalReadBatchStore struct {
	evalReadBaseStore
}

func (s *evalReadBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.inBatch.Store(true)
	defer s.inBatch.Store(false)

	capDB := &evalCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errEvalReadBatchQueued) {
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

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}
	s.addRTT(1)

	repDB := &evalReplayDBTX{db: s.db, captured: capDB.queries}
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

type evalStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *evalReadFakeDB) (Store, *evalReadBaseStore)
}

func evalStoreModes() []evalStoreMode {
	return []evalStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *evalReadFakeDB) (Store, *evalReadBaseStore) {
				st := &evalReadBatchStore{evalReadBaseStore: evalReadBaseStore{db: db}}
				return st, &st.evalReadBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			make: func(db *evalReadFakeDB) (Store, *evalReadBaseStore) {
				st := &evalReadFallbackStore{evalReadBaseStore: evalReadBaseStore{db: db}}
				return st, &st.evalReadBaseStore
			},
		},
	}
}

func evalAdminCtx(tenantID, userID string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID})
	return tenant.With(ctx, tenant.Scope{
		TenantID: tenantID,
		Slug:     "acme",
		Status:   "active",
		Role:     authz.TenantAdmin,
	})
}

func assertEvalScope(t *testing.T, base *evalReadBaseStore, mode evalStoreMode, wantScope store.Scope, wantSteps int) {
	t.Helper()
	if mode.usesBatch {
		if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
			t.Fatalf("batchCalls=%d withScopeCalls=%d, want 1/0", base.batchCalls.Load(), base.withScopeCalls.Load())
		}
		if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
			t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantScope)
		}
		if len(base.batchStepCounts) != 1 || base.batchStepCounts[0] != wantSteps {
			t.Fatalf("batchStepCounts = %v, want [%d]", base.batchStepCounts, wantSteps)
		}
		return
	}
	if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 {
		t.Fatalf("withScopeCalls=%d batchCalls=%d, want 1/0", base.withScopeCalls.Load(), base.batchCalls.Load())
	}
	if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
		t.Fatalf("withScopeScopes = %+v, want [%+v]", base.withScopeScopes, wantScope)
	}
}

func makeEvalTS(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t.UTC(), Valid: true}
}

func makeFixtureSuiteRow(tenantID, suiteID, projectID string, now time.Time) sqlc.EvalSuite {
	return sqlc.EvalSuite{
		ID:             suiteID,
		TenantID:       tenantID,
		ProjectID:      projectID,
		Name:           "Suite " + suiteID,
		Description:    "AgentEval suite",
		SeedKind:       SeedKindGitRef,
		SeedRef:        "refs/heads/main",
		SeedDigest:     "sha256:seed123",
		VerifyRecipe:   []byte(`{"command":["go","test","./..."]}`),
		CaptureEnabled: true,
		CaptureEpoch:   3,
		CreatedBy:      "usr_creator",
		CreatedAt:      makeEvalTS(now.Add(-2 * time.Hour)),
		UpdatedAt:      makeEvalTS(now.Add(-time.Hour)),
	}
}

func makeFixtureRunRow(tenantID, suiteID, runID string, now time.Time) sqlc.EvalRun {
	return sqlc.EvalRun{
		ID:          runID,
		TenantID:    tenantID,
		SuiteID:     suiteID,
		RunKind:     RunKindAgentEval,
		VerdictMode: VerdictModeAdvisory,
		Status:      RunStatusRunning,
		Arms:        []byte(`[{"arm_key":"baseline","route_group_id":"mrg_1","requested_model":"gpt-5"}]`),
		Summary:     []byte(`{"verdict_mode":"advisory","shadow_traffic_denied":true,"fleet_scaling_status":"disabled","arms":[]}`),
		CreatedBy:   "usr_creator",
		StartedAt:   makeEvalTS(now.Add(-30 * time.Minute)),
		CreatedAt:   makeEvalTS(now.Add(-30 * time.Minute)),
		UpdatedAt:   makeEvalTS(now.Add(-5 * time.Minute)),
	}
}

func makeFixtureTrialRow(tenantID, suiteID, runID, trialID string, instID pgtype.Text, now time.Time) sqlc.EvalTrial {
	return sqlc.EvalTrial{
		ID:                 trialID,
		TenantID:           tenantID,
		RunID:              runID,
		SuiteID:            suiteID,
		RunKind:            RunKindAgentEval,
		ArmKey:             "baseline",
		TargetID:           "tgt_1",
		RouteGroupID:       "mrg_1",
		AgentVersion:       "v1",
		InstanceID:         instID,
		EvalApprovalID:     pgtype.Text{String: "pea_1", Valid: true},
		EvalApprovalDigest: "sha256:appr1",
		MaxConcurrency:     4,
		Status:             TrialStatusRunning,
		BlockReason:        "",
		GraderResults:      []byte(`{"passed":true}`),
		LedgerSummary:      []byte(`{"request_count":3,"attempt_count":4,"failover_count":1,"total_cost_amount":"0.12"}`),
		StartedAt:          makeEvalTS(now.Add(-20 * time.Minute)),
		CreatedAt:          makeEvalTS(now.Add(-20 * time.Minute)),
		UpdatedAt:          makeEvalTS(now.Add(-1 * time.Minute)),
		RequestedModel:     "gpt-5",
		SeedStatus:         SeedStatusReady,
		SeedDigestObserved: "sha256:seed123",
		TaskSpec:           []byte(`{"agent_driver":"codex"}`),
		DriveState:         DriveStateRunning,
		DriveAttempts:      2,
		DriveLastError:     "",
	}
}

func makeRunWith50EdgeTrials(tenantID, suiteID, runID string, now time.Time) (*evalReadFakeDB, RunDetail) {
	runRow := makeFixtureRunRow(tenantID, suiteID, runID, now)
	instances := map[evalInstanceKey]sqlc.AgentInstance{
		{tenantID: tenantID, instanceID: "ins_running"}:      {ID: "ins_running", TenantID: tenantID, State: "running"},
		{tenantID: tenantID, instanceID: "ins_soft_deleted"}: {ID: "ins_soft_deleted", TenantID: tenantID, State: "deleted"},
		{tenantID: "tnt_other", instanceID: "ins_xtenant"}:   {ID: "ins_xtenant", TenantID: "tnt_other", State: "running"},
	}

	trials := make([]sqlc.EvalTrial, 0, 50)
	wantTrials := make([]Trial, 0, 50)

	edgeCases := []struct {
		id        string
		instID    pgtype.Text
		wantState string
	}{
		{id: "evt_00_null", instID: pgtype.Text{Valid: false}, wantState: ""},
		{id: "evt_01_empty", instID: pgtype.Text{String: "", Valid: true}, wantState: ""},
		{id: "evt_02_running", instID: pgtype.Text{String: "ins_running", Valid: true}, wantState: "running"},
		{id: "evt_03_soft_deleted", instID: pgtype.Text{String: "ins_soft_deleted", Valid: true}, wantState: "deleted"},
		{id: "evt_04_purged_absent", instID: pgtype.Text{String: "ins_purged_missing", Valid: true}, wantState: ""},
		{id: "evt_05_cross_tenant", instID: pgtype.Text{String: "ins_xtenant", Valid: true}, wantState: ""},
	}
	for _, ec := range edgeCases {
		tr := makeFixtureTrialRow(tenantID, suiteID, runID, ec.id, ec.instID, now)
		trials = append(trials, tr)
		mapped := mapTrialRow(tr)
		mapped.InstanceState = ec.wantState
		wantTrials = append(wantTrials, mapped)
	}

	states := []string{"running", "starting", "stopped", "failed"}
	for i := len(edgeCases); i < 50; i++ {
		instID := fmt.Sprintf("ins_%02d", i)
		st := states[i%len(states)]
		instances[evalInstanceKey{tenantID: tenantID, instanceID: instID}] = sqlc.AgentInstance{
			ID:       instID,
			TenantID: tenantID,
			State:    st,
		}
		tr := makeFixtureTrialRow(tenantID, suiteID, runID, fmt.Sprintf("evt_%02d", i), pgtype.Text{String: instID, Valid: true}, now)
		trials = append(trials, tr)
		mapped := mapTrialRow(tr)
		mapped.InstanceState = st
		wantTrials = append(wantTrials, mapped)
	}

	db := &evalReadFakeDB{
		runs:      map[string]sqlc.EvalRun{runID: runRow},
		trials:    trials,
		instances: instances,
	}
	want := RunDetail{
		Run:    mapRunRow(runRow),
		Trials: wantTrials,
	}
	return db, want
}

func TestTenantGetRun_50TrialsEdgeStatesAndParity(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_eval_run"
		userID   = "usr_eval_admin"
		suiteID  = "evs_1"
		runID    = "evr_50"
	)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	var results []RunDetail
	for _, mode := range evalStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db, want := makeRunWith50EdgeTrials(tenantID, suiteID, runID, now)
			st, base := mode.make(db)
			svc := NewService(Options{Store: st})

			got, err := svc.TenantGetRun(evalAdminCtx(tenantID, userID), runID)
			if err != nil {
				t.Fatalf("TenantGetRun: %v", err)
			}

			assertEvalScope(t, base, mode, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}, 2)
			wantRTTs := int64(4)
			if mode.usesBatch {
				wantRTTs = 1
			}
			if base.rtts.Load() != wantRTTs {
				t.Fatalf("rtts = %d, want %d", base.rtts.Load(), wantRTTs)
			}
			if db.queries.Load() != 2 {
				t.Fatalf("queries = %d, want 2 (GetEvalRun + ListEvalTrialsWithInstanceStateByRun)", db.queries.Load())
			}
			if db.instanceLookupCalls.Load() != 0 {
				t.Fatalf("GetInstanceAnyState calls = %d, want 0 (N+1 eliminated)", db.instanceLookupCalls.Load())
			}
			if len(got.Trials) != 50 {
				t.Fatalf("len(trials) = %d, want 50", len(got.Trials))
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("TenantGetRun mismatch:\ngot  = %+v\nwant = %+v", got, want)
			}

			// Explicitly verify each edge state.
			if got.Trials[0].InstanceID != "" || got.Trials[0].InstanceState != "" {
				t.Fatalf("NULL instance_id trial = %+v", got.Trials[0])
			}
			if got.Trials[1].InstanceID != "" || got.Trials[1].InstanceState != "" {
				t.Fatalf("empty instance_id trial = %+v", got.Trials[1])
			}
			if got.Trials[2].InstanceState != "running" {
				t.Fatalf("running trial state = %q, want running", got.Trials[2].InstanceState)
			}
			if got.Trials[3].InstanceState != "deleted" {
				t.Fatalf("soft-deleted trial state = %q, want deleted", got.Trials[3].InstanceState)
			}
			if got.Trials[4].InstanceState != "" {
				t.Fatalf("purged/missing trial state = %q, want empty", got.Trials[4].InstanceState)
			}
			if got.Trials[5].InstanceState != "" {
				t.Fatalf("cross-tenant trial state = %q, want empty", got.Trials[5].InstanceState)
			}

			results = append(results, got)
		})
	}
	if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("batch vs fallback RunDetail parity mismatch")
	}
}

func TestTenantGetRun_MissingRunPrecedenceAndJoinErrors(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_eval_run_err"
		userID   = "usr_eval_admin"
		suiteID  = "evs_1"
		runID    = "evr_missing"
	)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	t.Run("missing_run_takes_precedence_over_step2_error", func(t *testing.T) {
		step2Err := errors.New("step 2 trials query failed")
		var errMsgs []string
		for _, mode := range evalStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &evalReadFakeDB{
					runs:              map[string]sqlc.EvalRun{},
					listTrialsJoinErr: step2Err,
				}
				st, base := mode.make(db)
				svc := NewService(Options{Store: st})

				_, err := svc.TenantGetRun(evalAdminCtx(tenantID, userID), runID)
				if err == nil {
					t.Fatal("expected error for missing run")
				}
				if errs.From(err).Code != errs.CodeNotFound {
					t.Fatalf("code = %s, want NOT_FOUND (err=%v)", errs.From(err).Code, err)
				}
				if !strings.Contains(err.Error(), "eval run") {
					t.Fatalf("err = %q, want eval run not found", err.Error())
				}
				if errors.Is(err, step2Err) {
					t.Fatalf("Step 2 error leaked ahead of missing run NotFound: %v", err)
				}
				if errors.Is(err, errEvalReadBatchQueued) {
					t.Fatalf("batch capture sentinel leaked: %v", err)
				}
				assertEvalScope(t, base, mode, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}, 2)
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("batch vs fallback error mismatch: %q vs %q", errMsgs[0], errMsgs[1])
		}
	})

	t.Run("joined_query_error_fails_closed", func(t *testing.T) {
		queryBoom := errors.New("joined query failed")
		scanBoom := errors.New("joined scan failed")
		rowsBoom := errors.New("joined rows failed")

		for _, tc := range []struct {
			name    string
			setup   func(*evalReadFakeDB)
			wantErr error
		}{
			{
				name:    "query_err",
				setup:   func(db *evalReadFakeDB) { db.listTrialsJoinErr = queryBoom },
				wantErr: queryBoom,
			},
			{
				name:    "scan_err",
				setup:   func(db *evalReadFakeDB) { db.listTrialsJoinScanErr = scanBoom },
				wantErr: scanBoom,
			},
			{
				name:    "rows_err",
				setup:   func(db *evalReadFakeDB) { db.listTrialsJoinRowsErr = rowsBoom },
				wantErr: rowsBoom,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var errMsgs []string
				for _, mode := range evalStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := &evalReadFakeDB{
							runs: map[string]sqlc.EvalRun{
								"evr_1": makeFixtureRunRow(tenantID, suiteID, "evr_1", now),
							},
							trials: []sqlc.EvalTrial{
								makeFixtureTrialRow(tenantID, suiteID, "evr_1", "evt_1", pgtype.Text{String: "ins_1", Valid: true}, now),
							},
						}
						tc.setup(db)
						st, base := mode.make(db)
						svc := NewService(Options{Store: st})

						_, err := svc.TenantGetRun(evalAdminCtx(tenantID, userID), "evr_1")
						if !errors.Is(err, tc.wantErr) {
							t.Fatalf("TenantGetRun err = %v, want %v", err, tc.wantErr)
						}
						if errors.Is(err, errEvalReadBatchQueued) {
							t.Fatalf("batch capture sentinel leaked: %v", err)
						}
						assertEvalScope(t, base, mode, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}, 2)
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

func TestTenantGetTrial_BatchAndFallbackParity(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_eval_trial"
		userID   = "usr_eval_admin"
		suiteID  = "evs_1"
		runID    = "evr_1"
	)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	t.Run("all_instance_edge_states", func(t *testing.T) {
		edgeCases := []struct {
			name      string
			trialID   string
			instID    pgtype.Text
			wantState string
		}{
			{name: "null", trialID: "evt_null", instID: pgtype.Text{Valid: false}, wantState: ""},
			{name: "empty", trialID: "evt_empty", instID: pgtype.Text{String: "", Valid: true}, wantState: ""},
			{name: "running", trialID: "evt_run", instID: pgtype.Text{String: "ins_run", Valid: true}, wantState: "running"},
			{name: "soft_deleted", trialID: "evt_del", instID: pgtype.Text{String: "ins_del", Valid: true}, wantState: "deleted"},
			{name: "purged_absent", trialID: "evt_purged", instID: pgtype.Text{String: "ins_gone", Valid: true}, wantState: ""},
			{name: "cross_tenant", trialID: "evt_xt", instID: pgtype.Text{String: "ins_xt", Valid: true}, wantState: ""},
		}

		for _, ec := range edgeCases {
			t.Run(ec.name, func(t *testing.T) {
				tr := makeFixtureTrialRow(tenantID, suiteID, runID, ec.trialID, ec.instID, now)
				want := mapTrialRow(tr)
				want.InstanceState = ec.wantState

				var results []Trial
				for _, mode := range evalStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := &evalReadFakeDB{
							trials: []sqlc.EvalTrial{tr},
							instances: map[evalInstanceKey]sqlc.AgentInstance{
								{tenantID: tenantID, instanceID: "ins_run"}:   {ID: "ins_run", TenantID: tenantID, State: "running"},
								{tenantID: tenantID, instanceID: "ins_del"}:   {ID: "ins_del", TenantID: tenantID, State: "deleted"},
								{tenantID: "tnt_other", instanceID: "ins_xt"}: {ID: "ins_xt", TenantID: "tnt_other", State: "running"},
							},
						}
						st, base := mode.make(db)
						svc := NewService(Options{Store: st})

						got, err := svc.TenantGetTrial(evalAdminCtx(tenantID, userID), ec.trialID)
						if err != nil {
							t.Fatalf("TenantGetTrial: %v", err)
						}
						assertEvalScope(t, base, mode, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}, 1)
						wantRTTs := int64(3)
						if mode.usesBatch {
							wantRTTs = 1
						}
						if base.rtts.Load() != wantRTTs {
							t.Fatalf("rtts = %d, want %d", base.rtts.Load(), wantRTTs)
						}
						if db.queries.Load() != 1 || db.instanceLookupCalls.Load() != 0 {
							t.Fatalf("queries=%d instanceLookups=%d, want 1/0", db.queries.Load(), db.instanceLookupCalls.Load())
						}
						if !reflect.DeepEqual(got, want) {
							t.Fatalf("trial = %+v, want %+v", got, want)
						}
						results = append(results, got)
					})
				}
				if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
					t.Fatalf("batch vs fallback Trial mismatch: %+v vs %+v", results[0], results[1])
				}
			})
		}
	})

	t.Run("missing_trial_not_found", func(t *testing.T) {
		var errMsgs []string
		for _, mode := range evalStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &evalReadFakeDB{}
				st, base := mode.make(db)
				svc := NewService(Options{Store: st})

				_, err := svc.TenantGetTrial(evalAdminCtx(tenantID, userID), "evt_missing")
				if err == nil || errs.From(err).Code != errs.CodeNotFound || !strings.Contains(err.Error(), "eval trial") {
					t.Fatalf("expected NOT_FOUND eval trial, got %v", err)
				}
				assertEvalScope(t, base, mode, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}, 1)
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("batch vs fallback error mismatch: %q vs %q", errMsgs[0], errMsgs[1])
		}
	})

	t.Run("db_error_propagated", func(t *testing.T) {
		boom := errors.New("trial db unavailable")
		var errMsgs []string
		for _, mode := range evalStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &evalReadFakeDB{getTrialJoinErr: boom}
				st, base := mode.make(db)
				svc := NewService(Options{Store: st})

				_, err := svc.TenantGetTrial(evalAdminCtx(tenantID, userID), "evt_1")
				if !errors.Is(err, boom) {
					t.Fatalf("err = %v, want %v", err, boom)
				}
				if errors.Is(err, errEvalReadBatchQueued) {
					t.Fatalf("batch capture sentinel leaked: %v", err)
				}
				assertEvalScope(t, base, mode, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}, 1)
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("batch vs fallback error mismatch: %q vs %q", errMsgs[0], errMsgs[1])
		}
	})
}

func TestTenantListRuns_BatchAndFallbackParity(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_eval_runs"
		userID   = "usr_eval_admin"
		suiteID  = "evs_1"
	)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	t.Run("happy_path", func(t *testing.T) {
		suiteRow := makeFixtureSuiteRow(tenantID, suiteID, "prj_1", now)
		runRow := makeFixtureRunRow(tenantID, suiteID, "evr_1", now)
		want := []Run{mapRunRow(runRow)}

		var results [][]Run
		for _, mode := range evalStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &evalReadFakeDB{
					suites: map[string]sqlc.EvalSuite{suiteID: suiteRow},
					runs:   map[string]sqlc.EvalRun{"evr_1": runRow},
				}
				st, base := mode.make(db)
				svc := NewService(Options{Store: st})

				got, err := svc.TenantListRuns(evalAdminCtx(tenantID, userID), suiteID)
				if err != nil {
					t.Fatalf("TenantListRuns: %v", err)
				}
				assertEvalScope(t, base, mode, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}, 2)
				wantRTTs := int64(4)
				if mode.usesBatch {
					wantRTTs = 1
				}
				if base.rtts.Load() != wantRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), wantRTTs)
				}
				if db.queries.Load() != 2 {
					t.Fatalf("queries = %d, want 2", db.queries.Load())
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("runs = %+v, want %+v", got, want)
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback runs mismatch")
		}
	})

	t.Run("missing_suite_takes_precedence_over_step2_error", func(t *testing.T) {
		step2Err := errors.New("list runs step 2 boom")
		var errMsgs []string
		for _, mode := range evalStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &evalReadFakeDB{
					suites:      map[string]sqlc.EvalSuite{},
					listRunsErr: step2Err,
				}
				st, base := mode.make(db)
				svc := NewService(Options{Store: st})

				_, err := svc.TenantListRuns(evalAdminCtx(tenantID, userID), "evs_missing")
				if err == nil || errs.From(err).Code != errs.CodeNotFound || !strings.Contains(err.Error(), "eval suite") {
					t.Fatalf("expected NOT_FOUND eval suite, got %v", err)
				}
				if errors.Is(err, step2Err) {
					t.Fatalf("Step 2 error leaked ahead of missing suite: %v", err)
				}
				assertEvalScope(t, base, mode, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}, 2)
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("batch vs fallback error mismatch: %q vs %q", errMsgs[0], errMsgs[1])
		}
	})
}

func TestTenantListRecordedFixtures_BatchAndFallbackParity(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_eval_fix"
		userID   = "usr_eval_admin"
		suiteID  = "evs_1"
	)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	t.Run("happy_path_and_zero_encrypted_fixture_exposure", func(t *testing.T) {
		secretCiphertext := []byte("SUPER_SECRET_CIPHERTEXT_DO_NOT_EXPOSE")
		suiteRow := makeFixtureSuiteRow(tenantID, suiteID, "prj_1", now)
		fixRow := sqlc.EvalRecordedFixture{
			ID:                 "erf_1",
			TenantID:           tenantID,
			SuiteID:            suiteID,
			SourceTrialID:      "evt_1",
			SourceKind:         FixtureSourceEvalTrial,
			Name:               "Clean Fixture",
			SecretScanStatus:   SecretScanClean,
			SecretScanFindings: []byte(`[]`),
			ApprovedBy:         "usr_approver",
			ApprovedAt:         makeEvalTS(now.Add(-10 * time.Minute)),
			FixtureDigest:      "sha256:fixture123",
			EncryptedFixture:   secretCiphertext,
			CreatedBy:          userID,
			CreatedAt:          makeEvalTS(now.Add(-15 * time.Minute)),
			UpdatedAt:          makeEvalTS(now.Add(-10 * time.Minute)),
		}
		want := []RecordedFixture{mapRecordedFixtureRow(fixRow)}

		var results [][]RecordedFixture
		for _, mode := range evalStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &evalReadFakeDB{
					suites:   map[string]sqlc.EvalSuite{suiteID: suiteRow},
					fixtures: []sqlc.EvalRecordedFixture{fixRow},
				}
				st, base := mode.make(db)
				svc := NewService(Options{Store: st})

				got, err := svc.TenantListRecordedFixtures(evalAdminCtx(tenantID, userID), suiteID)
				if err != nil {
					t.Fatalf("TenantListRecordedFixtures: %v", err)
				}
				assertEvalScope(t, base, mode, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}, 2)
				wantRTTs := int64(4)
				if mode.usesBatch {
					wantRTTs = 1
				}
				if base.rtts.Load() != wantRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), wantRTTs)
				}
				if db.queries.Load() != 2 {
					t.Fatalf("queries = %d, want 2", db.queries.Load())
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("fixtures = %+v, want %+v", got, want)
				}

				encoded, merr := json.Marshal(got)
				if merr != nil {
					t.Fatalf("marshal fixtures: %v", merr)
				}
				jsonStr := string(encoded)
				if strings.Contains(jsonStr, "encrypted_fixture") ||
					strings.Contains(jsonStr, string(secretCiphertext)) ||
					strings.Contains(jsonStr, base64.StdEncoding.EncodeToString(secretCiphertext)) {
					t.Fatalf("encrypted_fixture leaked in serialized response: %s", jsonStr)
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback fixtures mismatch")
		}
	})

	t.Run("missing_suite_takes_precedence_over_step2_error", func(t *testing.T) {
		step2Err := errors.New("list fixtures step 2 boom")
		var errMsgs []string
		for _, mode := range evalStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &evalReadFakeDB{
					suites:          map[string]sqlc.EvalSuite{},
					listFixturesErr: step2Err,
				}
				st, base := mode.make(db)
				svc := NewService(Options{Store: st})

				_, err := svc.TenantListRecordedFixtures(evalAdminCtx(tenantID, userID), "evs_missing")
				if err == nil || errs.From(err).Code != errs.CodeNotFound || !strings.Contains(err.Error(), "eval suite") {
					t.Fatalf("expected NOT_FOUND eval suite, got %v", err)
				}
				if errors.Is(err, step2Err) {
					t.Fatalf("Step 2 error leaked ahead of missing suite: %v", err)
				}
				assertEvalScope(t, base, mode, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}, 2)
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("batch vs fallback error mismatch: %q vs %q", errMsgs[0], errMsgs[1])
		}
	})
}

func TestTenantListSuitesAndGetSuite_BatchAndFallbackParity(t *testing.T) {
	t.Parallel()

	const (
		tenantID  = "tnt_eval_suites"
		userID    = "usr_eval_admin"
		suiteID   = "evs_1"
		projectID = "prj_1"
	)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	suiteRow := makeFixtureSuiteRow(tenantID, suiteID, projectID, now)

	t.Run("TenantListSuites", func(t *testing.T) {
		want := []Suite{mapSuiteRow(suiteRow)}
		var results [][]Suite
		for _, mode := range evalStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &evalReadFakeDB{
					suites: map[string]sqlc.EvalSuite{suiteID: suiteRow},
				}
				st, base := mode.make(db)
				svc := NewService(Options{Store: st})

				got, err := svc.TenantListSuites(evalAdminCtx(tenantID, userID), "  "+projectID+"  ")
				if err != nil {
					t.Fatalf("TenantListSuites: %v", err)
				}
				assertEvalScope(t, base, mode, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}, 1)
				wantRTTs := int64(3)
				if mode.usesBatch {
					wantRTTs = 1
				}
				if base.rtts.Load() != wantRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), wantRTTs)
				}
				if db.lastListProjectID != projectID {
					t.Fatalf("trimmed project_id = %q, want %q", db.lastListProjectID, projectID)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("suites = %+v, want %+v", got, want)
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback suites mismatch")
		}
	})

	t.Run("TenantGetSuite", func(t *testing.T) {
		want := mapSuiteRow(suiteRow)
		var results []Suite
		for _, mode := range evalStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &evalReadFakeDB{
					suites: map[string]sqlc.EvalSuite{suiteID: suiteRow},
				}
				st, base := mode.make(db)
				svc := NewService(Options{Store: st})

				got, err := svc.TenantGetSuite(evalAdminCtx(tenantID, userID), suiteID)
				if err != nil {
					t.Fatalf("TenantGetSuite: %v", err)
				}
				assertEvalScope(t, base, mode, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}, 1)
				wantRTTs := int64(3)
				if mode.usesBatch {
					wantRTTs = 1
				}
				if base.rtts.Load() != wantRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), wantRTTs)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("suite = %+v, want %+v", got, want)
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback suite mismatch")
		}
	})

	t.Run("TenantGetSuite_missing", func(t *testing.T) {
		var errMsgs []string
		for _, mode := range evalStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &evalReadFakeDB{suites: map[string]sqlc.EvalSuite{}}
				st, base := mode.make(db)
				svc := NewService(Options{Store: st})

				_, err := svc.TenantGetSuite(evalAdminCtx(tenantID, userID), "evs_missing")
				if err == nil || errs.From(err).Code != errs.CodeNotFound || !strings.Contains(err.Error(), "eval suite") {
					t.Fatalf("expected NOT_FOUND eval suite, got %v", err)
				}
				assertEvalScope(t, base, mode, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}, 1)
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("batch vs fallback error mismatch: %q vs %q", errMsgs[0], errMsgs[1])
		}
	})
}

func TestTenantEvalReads_AuthzBeforeDB(t *testing.T) {
	t.Parallel()

	memberCtx := tenant.With(
		auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_member"}),
		tenant.Scope{TenantID: "tnt_1", Slug: "acme", Status: "active", Role: authz.Member},
	)
	ctxs := []struct {
		name string
		ctx  context.Context
	}{
		{name: "missing_scope", ctx: context.Background()},
		{name: "member_forbidden", ctx: memberCtx},
	}

	endpoints := []struct {
		name string
		call func(*Service, context.Context) error
	}{
		{name: "TenantListSuites", call: func(s *Service, ctx context.Context) error { _, err := s.TenantListSuites(ctx, ""); return err }},
		{name: "TenantGetSuite", call: func(s *Service, ctx context.Context) error { _, err := s.TenantGetSuite(ctx, "evs_1"); return err }},
		{name: "TenantListRuns", call: func(s *Service, ctx context.Context) error { _, err := s.TenantListRuns(ctx, "evs_1"); return err }},
		{name: "TenantGetRun", call: func(s *Service, ctx context.Context) error { _, err := s.TenantGetRun(ctx, "evr_1"); return err }},
		{name: "TenantGetTrial", call: func(s *Service, ctx context.Context) error { _, err := s.TenantGetTrial(ctx, "evt_1"); return err }},
		{name: "TenantListRecordedFixtures", call: func(s *Service, ctx context.Context) error {
			_, err := s.TenantListRecordedFixtures(ctx, "evs_1")
			return err
		}},
	}

	for _, mode := range evalStoreModes() {
		for _, ep := range endpoints {
			for _, tc := range ctxs {
				t.Run(mode.name+"/"+ep.name+"/"+tc.name, func(t *testing.T) {
					db := &evalReadFakeDB{}
					st, base := mode.make(db)
					svc := NewService(Options{Store: st})

					if err := ep.call(svc, tc.ctx); err == nil {
						t.Fatalf("%s(%s) unexpectedly succeeded", ep.name, tc.name)
					}
					if db.queries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 || base.rtts.Load() != 0 {
						t.Fatalf("expected 0 DB calls on authz failure, got queries=%d batch=%d withScope=%d rtts=%d",
							db.queries.Load(), base.batchCalls.Load(), base.withScopeCalls.Load(), base.rtts.Load())
					}
				})
			}
		}
	}
}

type fakeDriveQueue struct {
	mu       sync.Mutex
	enqueued []string
	errByID  map[string]error
	onCall   func(tenantID, trialID string)
}

func (q *fakeDriveQueue) EnqueueEvalTrialDriveTx(context.Context, pgx.Tx, string, string) error {
	return nil
}

func (q *fakeDriveQueue) EnqueueEvalTrialDrive(_ context.Context, tenantID, trialID string) error {
	if q.onCall != nil {
		q.onCall(tenantID, trialID)
	}
	q.mu.Lock()
	q.enqueued = append(q.enqueued, tenantID+":"+trialID)
	err := q.errByID[trialID]
	q.mu.Unlock()
	return err
}

func TestSweepPendingAsyncDrives_BatchAndFallbackParity(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	wantStaleBefore := now.UTC().Add(-staleRunningAsyncDriveThreshold)

	t.Run("nil_queue_zero_db_calls", func(t *testing.T) {
		for _, mode := range evalStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &evalReadFakeDB{
					pending: []sqlc.ListPendingAsyncEvalTrialsRow{{TenantID: "tnt_1", ID: "evt_1"}},
				}
				st, base := mode.make(db)
				svc := NewService(Options{Store: st, DriveQueue: nil})

				if err := svc.SweepPendingAsyncDrives(context.Background(), now); err != nil {
					t.Fatalf("SweepPendingAsyncDrives(nil queue): %v", err)
				}
				if db.queries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 || base.rtts.Load() != 0 {
					t.Fatalf("expected 0 DB calls/RTTs, got queries=%d batch=%d withScope=%d rtts=%d",
						db.queries.Load(), base.batchCalls.Load(), base.withScopeCalls.Load(), base.rtts.Load())
				}
			})
		}
	})

	t.Run("idle_tick_1_rtt_platform_readonly", func(t *testing.T) {
		for _, mode := range evalStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &evalReadFakeDB{pending: nil}
				st, base := mode.make(db)
				queue := &fakeDriveQueue{}
				svc := NewService(Options{Store: st, DriveQueue: queue})

				if err := svc.SweepPendingAsyncDrives(context.Background(), now); err != nil {
					t.Fatalf("SweepPendingAsyncDrives idle: %v", err)
				}
				assertEvalScope(t, base, mode, store.Scope{Platform: true, ReadOnly: true}, 1)
				wantRTTs := int64(3)
				if mode.usesBatch {
					wantRTTs = 1
				}
				if base.rtts.Load() != wantRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), wantRTTs)
				}
				if !db.lastStaleBefore.Valid || !db.lastStaleBefore.Time.Equal(wantStaleBefore) {
					t.Fatalf("staleBefore = %+v, want %v", db.lastStaleBefore, wantStaleBefore)
				}
				if len(queue.enqueued) != 0 {
					t.Fatalf("enqueued = %v, want empty", queue.enqueued)
				}
			})
		}
	})

	t.Run("multi_item_enqueue_outside_batch_returns_first_error", func(t *testing.T) {
		errFirst := errors.New("enqueue first boom")
		errSecond := errors.New("enqueue second boom")
		pending := []sqlc.ListPendingAsyncEvalTrialsRow{
			{TenantID: "tnt_a", ID: "evt_1"},
			{TenantID: "tnt_b", ID: "evt_2"},
			{TenantID: "tnt_c", ID: "evt_3"},
			{TenantID: "tnt_d", ID: "evt_4"},
		}
		wantOrder := []string{"tnt_a:evt_1", "tnt_b:evt_2", "tnt_c:evt_3", "tnt_d:evt_4"}

		var results [][]string
		var errMsgs []string
		for _, mode := range evalStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &evalReadFakeDB{pending: pending}
				st, base := mode.make(db)
				queue := &fakeDriveQueue{
					errByID: map[string]error{
						"evt_2": errFirst,
						"evt_4": errSecond,
					},
					onCall: func(_, _ string) {
						if base.inBatch.Load() {
							t.Errorf("EnqueueEvalTrialDrive invoked inside read-batch callback")
						}
					},
				}
				svc := NewService(Options{Store: st, DriveQueue: queue})

				err := svc.SweepPendingAsyncDrives(context.Background(), now)
				if !errors.Is(err, errFirst) {
					t.Fatalf("err = %v, want first error %v", err, errFirst)
				}
				assertEvalScope(t, base, mode, store.Scope{Platform: true, ReadOnly: true}, 1)
				if !reflect.DeepEqual(queue.enqueued, wantOrder) {
					t.Fatalf("enqueued = %v, want %v (must process all items sequentially)", queue.enqueued, wantOrder)
				}
				results = append(results, append([]string(nil), queue.enqueued...))
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback enqueue order mismatch: %v vs %v", results[0], results[1])
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("batch vs fallback error mismatch: %q vs %q", errMsgs[0], errMsgs[1])
		}
	})

	t.Run("db_error_propagated", func(t *testing.T) {
		boom := errors.New("pending query failed")
		var errMsgs []string
		for _, mode := range evalStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &evalReadFakeDB{listPendingErr: boom}
				st, base := mode.make(db)
				queue := &fakeDriveQueue{}
				svc := NewService(Options{Store: st, DriveQueue: queue})

				err := svc.SweepPendingAsyncDrives(context.Background(), now)
				if !errors.Is(err, boom) {
					t.Fatalf("err = %v, want %v", err, boom)
				}
				if errors.Is(err, errEvalReadBatchQueued) {
					t.Fatalf("batch capture sentinel leaked: %v", err)
				}
				if len(queue.enqueued) != 0 {
					t.Fatalf("expected 0 enqueues on query error, got %v", queue.enqueued)
				}
				assertEvalScope(t, base, mode, store.Scope{Platform: true, ReadOnly: true}, 1)
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("batch vs fallback error mismatch: %q vs %q", errMsgs[0], errMsgs[1])
		}
	})
}

// legacyTenantGetRun reproduces the exact pre-change N+1 WithScope implementation
// for symmetric Before vs After benchmarking.
func legacyTenantGetRun(ctx context.Context, st Store, runID string) (RunDetail, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return RunDetail{}, err
	}
	var out RunDetail
	err = st.WithScope(ctx, store.Scope{TenantID: tid, UserID: uid}, func(q *sqlc.Queries) error {
		row, qerr := q.GetEvalRun(ctx, sqlc.GetEvalRunParams{TenantID: tid, ID: runID})
		if qerr != nil {
			if errors.Is(qerr, pgx.ErrNoRows) {
				return errs.NotFound("eval run")
			}
			return qerr
		}
		trows, qerr := q.ListEvalTrialsByRun(ctx, sqlc.ListEvalTrialsByRunParams{TenantID: tid, RunID: runID})
		if qerr != nil {
			return qerr
		}
		out.Run = mapRunRow(row)
		out.Trials = make([]Trial, 0, len(trows))
		for _, tr := range trows {
			m := mapTrialRow(tr)
			if m.InstanceID != "" {
				if stVal, serr := loadTrialInstanceState(ctx, q, tid, m.InstanceID); serr == nil {
					m.InstanceState = stVal
				}
			}
			out.Trials = append(out.Trials, m)
		}
		return nil
	})
	if err != nil {
		return RunDetail{}, fmt.Errorf("get eval run %s: %w", runID, err)
	}
	return out, nil
}

// legacyTenantGetTrial reproduces the exact pre-change 2-query WithScope implementation
// for symmetric Before vs After benchmarking.
func legacyTenantGetTrial(ctx context.Context, st Store, trialID string) (Trial, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return Trial{}, err
	}
	var out Trial
	err = st.WithScope(ctx, store.Scope{TenantID: tid, UserID: uid}, func(q *sqlc.Queries) error {
		row, qerr := q.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: tid, ID: trialID})
		if qerr != nil {
			if errors.Is(qerr, pgx.ErrNoRows) {
				return errs.NotFound("eval trial")
			}
			return qerr
		}
		out = mapTrialRow(row)
		if out.InstanceID != "" {
			stVal, serr := loadTrialInstanceState(ctx, q, tid, out.InstanceID)
			if serr != nil {
				return serr
			}
			out.InstanceState = stVal
		}
		return nil
	})
	if err != nil {
		return Trial{}, fmt.Errorf("get eval trial %s: %w", trialID, err)
	}
	return out, nil
}

func makeBench50BoundTrialsDB(tenantID, suiteID, runID string, now time.Time) *evalReadFakeDB {
	runRow := makeFixtureRunRow(tenantID, suiteID, runID, now)
	instances := make(map[evalInstanceKey]sqlc.AgentInstance, 50)
	trials := make([]sqlc.EvalTrial, 0, 50)
	for i := range 50 {
		instID := fmt.Sprintf("ins_bench_%02d", i)
		instances[evalInstanceKey{tenantID: tenantID, instanceID: instID}] = sqlc.AgentInstance{
			ID:       instID,
			TenantID: tenantID,
			State:    "running",
		}
		trials = append(trials, makeFixtureTrialRow(
			tenantID,
			suiteID,
			runID,
			fmt.Sprintf("evt_bench_%02d", i),
			pgtype.Text{String: instID, Valid: true},
			now,
		))
	}
	return &evalReadFakeDB{
		skipHistory: true,
		runs:        map[string]sqlc.EvalRun{runID: runRow},
		trials:      trials,
		instances:   instances,
	}
}

func BenchmarkEvalTenantGetRun_50Trials(b *testing.B) {
	const (
		tenantID = "tnt_bench"
		userID   = "usr_bench"
		suiteID  = "evs_bench"
		runID    = "evr_bench"
		rttDelay = 5 * time.Millisecond
	)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ctx := evalAdminCtx(tenantID, userID)

	b.Run("Before_NPlus1_54RTTs", func(b *testing.B) {
		db := makeBench50BoundTrialsDB(tenantID, suiteID, runID, now)
		st := &evalReadFallbackStore{
			evalReadBaseStore: evalReadBaseStore{
				db:          db,
				rttDelay:    rttDelay,
				skipHistory: true,
			},
		}
		b.ResetTimer()
		for range b.N {
			detail, err := legacyTenantGetRun(ctx, st, runID)
			if err != nil || len(detail.Trials) != 50 {
				b.Fatalf("legacyTenantGetRun failed: len=%d err=%v", len(detail.Trials), err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
	})

	b.Run("After_JoinReadBatch_1RTT", func(b *testing.B) {
		db := makeBench50BoundTrialsDB(tenantID, suiteID, runID, now)
		st := &evalReadBatchStore{
			evalReadBaseStore: evalReadBaseStore{
				db:          db,
				rttDelay:    rttDelay,
				skipHistory: true,
			},
		}
		svc := NewService(Options{Store: st})
		b.ResetTimer()
		for range b.N {
			detail, err := svc.TenantGetRun(ctx, runID)
			if err != nil || len(detail.Trials) != 50 {
				b.Fatalf("TenantGetRun failed: len=%d err=%v", len(detail.Trials), err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
	})
}

func BenchmarkEvalTenantGetTrial(b *testing.B) {
	const (
		tenantID = "tnt_bench"
		userID   = "usr_bench"
		suiteID  = "evs_bench"
		runID    = "evr_bench"
		trialID  = "evt_bench_00"
		rttDelay = 5 * time.Millisecond
	)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ctx := evalAdminCtx(tenantID, userID)

	makeDB := func() *evalReadFakeDB {
		return &evalReadFakeDB{
			skipHistory: true,
			trials: []sqlc.EvalTrial{
				makeFixtureTrialRow(tenantID, suiteID, runID, trialID, pgtype.Text{String: "ins_bench_00", Valid: true}, now),
			},
			instances: map[evalInstanceKey]sqlc.AgentInstance{
				{tenantID: tenantID, instanceID: "ins_bench_00"}: {ID: "ins_bench_00", TenantID: tenantID, State: "running"},
			},
		}
	}

	b.Run("Before_TwoQueries_4RTTs", func(b *testing.B) {
		db := makeDB()
		st := &evalReadFallbackStore{
			evalReadBaseStore: evalReadBaseStore{
				db:          db,
				rttDelay:    rttDelay,
				skipHistory: true,
			},
		}
		b.ResetTimer()
		for range b.N {
			tr, err := legacyTenantGetTrial(ctx, st, trialID)
			if err != nil || tr.InstanceState != "running" {
				b.Fatalf("legacyTenantGetTrial failed: state=%q err=%v", tr.InstanceState, err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
	})

	b.Run("After_JoinReadBatch_1RTT", func(b *testing.B) {
		db := makeDB()
		st := &evalReadBatchStore{
			evalReadBaseStore: evalReadBaseStore{
				db:          db,
				rttDelay:    rttDelay,
				skipHistory: true,
			},
		}
		svc := NewService(Options{Store: st})
		b.ResetTimer()
		for range b.N {
			tr, err := svc.TenantGetTrial(ctx, trialID)
			if err != nil || tr.InstanceState != "running" {
				b.Fatalf("TenantGetTrial failed: state=%q err=%v", tr.InstanceState, err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
	})
}

func BenchmarkEvalTenantListRuns(b *testing.B) {
	const (
		tenantID = "tnt_bench"
		userID   = "usr_bench"
		suiteID  = "evs_bench"
		rttDelay = 5 * time.Millisecond
	)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ctx := evalAdminCtx(tenantID, userID)

	makeDB := func() *evalReadFakeDB {
		runs := make(map[string]sqlc.EvalRun, 10)
		for i := range 10 {
			id := fmt.Sprintf("evr_bench_%02d", i)
			runs[id] = makeFixtureRunRow(tenantID, suiteID, id, now)
		}
		return &evalReadFakeDB{
			skipHistory: true,
			suites:      map[string]sqlc.EvalSuite{suiteID: makeFixtureSuiteRow(tenantID, suiteID, "prj_1", now)},
			runs:        runs,
		}
	}

	b.Run("Before_WithScope_4RTTs", func(b *testing.B) {
		db := makeDB()
		st := &evalReadFallbackStore{
			evalReadBaseStore: evalReadBaseStore{
				db:          db,
				rttDelay:    rttDelay,
				skipHistory: true,
			},
		}
		svc := NewService(Options{Store: st})
		b.ResetTimer()
		for range b.N {
			runs, err := svc.TenantListRuns(ctx, suiteID)
			if err != nil || len(runs) != 10 {
				b.Fatalf("TenantListRuns failed: len=%d err=%v", len(runs), err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
	})

	b.Run("After_ReadBatch_1RTT", func(b *testing.B) {
		db := makeDB()
		st := &evalReadBatchStore{
			evalReadBaseStore: evalReadBaseStore{
				db:          db,
				rttDelay:    rttDelay,
				skipHistory: true,
			},
		}
		svc := NewService(Options{Store: st})
		b.ResetTimer()
		for range b.N {
			runs, err := svc.TenantListRuns(ctx, suiteID)
			if err != nil || len(runs) != 10 {
				b.Fatalf("TenantListRuns failed: len=%d err=%v", len(runs), err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
	})
}

func BenchmarkEvalSweepPendingAsyncDrives(b *testing.B) {
	const rttDelay = 5 * time.Millisecond
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	b.Run("Before_WithScope_3RTTs", func(b *testing.B) {
		db := &evalReadFakeDB{skipHistory: true}
		st := &evalReadFallbackStore{
			evalReadBaseStore: evalReadBaseStore{
				db:          db,
				rttDelay:    rttDelay,
				skipHistory: true,
			},
		}
		svc := NewService(Options{Store: st, DriveQueue: &fakeDriveQueue{}})
		b.ResetTimer()
		for range b.N {
			if err := svc.SweepPendingAsyncDrives(context.Background(), now); err != nil {
				b.Fatalf("SweepPendingAsyncDrives failed: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
	})

	b.Run("After_ReadBatch_1RTT", func(b *testing.B) {
		db := &evalReadFakeDB{skipHistory: true}
		st := &evalReadBatchStore{
			evalReadBaseStore: evalReadBaseStore{
				db:          db,
				rttDelay:    rttDelay,
				skipHistory: true,
			},
		}
		svc := NewService(Options{Store: st, DriveQueue: &fakeDriveQueue{}})
		b.ResetTimer()
		for range b.N {
			if err := svc.SweepPendingAsyncDrives(context.Background(), now); err != nil {
				b.Fatalf("SweepPendingAsyncDrives failed: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
	})
}
