package service

import (
	"context"
	"encoding/json"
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

	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errRuntimeRolloutNotifyBatchQueued = errors.New("test: sqlc query queued into runtime rollout notify read batch")

type rolloutNotifyCapturedQuery struct {
	sql  string
	args []any
}

type rolloutNotifyCaptureDBTX struct {
	queries []rolloutNotifyCapturedQuery
}

func (c *rolloutNotifyCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, rolloutNotifyCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errRuntimeRolloutNotifyBatchQueued
}

func (c *rolloutNotifyCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, rolloutNotifyCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errRuntimeRolloutNotifyBatchQueued
}

func (c *rolloutNotifyCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, rolloutNotifyCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return rolloutNotifyCaptureRow{}
}

type rolloutNotifyCaptureRow struct{}

func (rolloutNotifyCaptureRow) Scan(_ ...any) error { return errRuntimeRolloutNotifyBatchQueued }

type rolloutNotifyRow struct {
	val any
	err error
}

func (r rolloutNotifyRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return scanStructFields(r.val, dest...)
}

type rolloutNotifySliceRows[T any] struct {
	rows    []T
	idx     int
	scanErr error
	rowsErr error
}

func (*rolloutNotifySliceRows[T]) Close()                                       {}
func (r *rolloutNotifySliceRows[T]) Err() error                                 { return r.rowsErr }
func (*rolloutNotifySliceRows[T]) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*rolloutNotifySliceRows[T]) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*rolloutNotifySliceRows[T]) RawValues() [][]byte                          { return nil }
func (*rolloutNotifySliceRows[T]) Conn() *pgx.Conn                              { return nil }
func (*rolloutNotifySliceRows[T]) TypeMap() *pgtype.Map                         { return nil }
func (*rolloutNotifySliceRows[T]) Values() ([]any, error)                       { return nil, nil }

func (r *rolloutNotifySliceRows[T]) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *rolloutNotifySliceRows[T]) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	return scanStructFields(r.rows[r.idx-1], dest...)
}

type rolloutNotifyReplayDBTX struct {
	db       *rolloutNotifyFakeDB
	captured []rolloutNotifyCapturedQuery
	used     int
}

func (r *rolloutNotifyReplayDBTX) nextCaptured(sql string, args []any) (rolloutNotifyCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return rolloutNotifyCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	if q.sql != sql {
		return rolloutNotifyCapturedQuery{}, fmt.Errorf("replay SQL mismatch: got %q, captured %q", sql, q.sql)
	}
	if !reflect.DeepEqual(q.args, args) {
		return rolloutNotifyCapturedQuery{}, fmt.Errorf("replay args mismatch: got %#v, captured %#v", args, q.args)
	}
	return q, nil
}

func (r *rolloutNotifyReplayDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *rolloutNotifyReplayDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *rolloutNotifyReplayDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return rolloutNotifyRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type rolloutNotifyCountingDBTX struct {
	db     *rolloutNotifyFakeDB
	onCall func()
}

func (c *rolloutNotifyCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *rolloutNotifyCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *rolloutNotifyCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type blockedListCall struct {
	TenantID string
	AfterID  string
	MaxRows  int32
}

type recordedNotification struct {
	UserID   string
	TenantID string
	Type     string
	Data     string
}

type rolloutNotifyFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	// sweepBlocked fixtures
	blockedCandidates    []sqlc.AgentInstance
	blockedErrOnPage     map[int]error
	blockedScanErrOnPage map[int]error
	blockedRowsErrOnPage map[int]error
	onBlockedPage        func(page int, call blockedListCall)
	onLockInstance       func(tenantID, instanceID string) error

	// notifyFailedAutoBuilds fixtures
	failedBuilds        []sqlc.ListUnnotifiedFailedAutoBuildsRow
	failedBuildsErr     error
	failedBuildsScanErr error
	failedBuildsRowsErr error
	alreadyNotified     map[string]bool // key: tenantID+"/"+buildID -> MarkImageBuildFailureNotified returns 0 rows
	tenantAdmins        map[string][]sqlc.ListTenantAdminContactsRow

	// recorded history
	blockedListCalls []blockedListCall
	lockedIDs        []string
	markedBuilds     []string
	adminLookupCalls []string
	notifications    []recordedNotification

	queries             atomic.Int64
	blockedListCallsN   atomic.Int64
	lockCallsN          atomic.Int64
	failedBuildsCallsN  atomic.Int64
	markNotifiedCallsN  atomic.Int64
	adminLookupCallsN   atomic.Int64
	notificationsCallsN atomic.Int64
}

func (db *rolloutNotifyFakeDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if err := ctx.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	db.queries.Add(1)
	switch {
	case strings.Contains(query, "-- name: MarkImageBuildFailureNotified :execrows"):
		if len(args) != 2 {
			return pgconn.CommandTag{}, fmt.Errorf("MarkImageBuildFailureNotified args len = %d, want 2", len(args))
		}
		tenantID := args[0].(string)
		buildID := args[1].(string)
		key := tenantID + "/" + buildID
		db.markNotifiedCallsN.Add(1)
		db.mu.Lock()
		if !db.skipHistory {
			db.markedBuilds = append(db.markedBuilds, key)
		}
		already := db.alreadyNotified[key]
		db.mu.Unlock()
		if already {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case strings.Contains(query, "-- name: CreateNotification :exec"):
		if len(args) != 8 {
			return pgconn.CommandTag{}, fmt.Errorf("CreateNotification args len = %d, want 8", len(args))
		}
		userID := args[1].(string)
		tenantText := args[2].(pgtype.Text)
		notifType := args[3].(string)
		dataBytes := args[6].([]byte)
		db.notificationsCallsN.Add(1)
		if !db.skipHistory {
			db.mu.Lock()
			db.notifications = append(db.notifications, recordedNotification{
				UserID:   userID,
				TenantID: tenantText.String,
				Type:     notifType,
				Data:     string(dataBytes),
			})
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec in runtime rollout notify test: %s", query)
	}
}

func (db *rolloutNotifyFakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.queries.Add(1)
	switch {
	case strings.Contains(query, "-- name: ListBlockedRuntimeInstances :many"):
		if len(args) != 3 {
			return nil, fmt.Errorf("ListBlockedRuntimeInstances args len = %d, want 3", len(args))
		}
		call := blockedListCall{
			TenantID: args[0].(string),
			AfterID:  args[1].(string),
			MaxRows:  args[2].(int32),
		}
		page := int(db.blockedListCallsN.Add(1))
		if !db.skipHistory {
			db.mu.Lock()
			db.blockedListCalls = append(db.blockedListCalls, call)
			db.mu.Unlock()
		}
		if db.onBlockedPage != nil {
			db.onBlockedPage(page, call)
		}
		if err := db.blockedErrOnPage[page]; err != nil {
			return nil, err
		}

		var matched []sqlc.AgentInstance
		if call.MaxRows > 0 {
			limit := int(call.MaxRows)
			for _, inst := range db.blockedCandidates {
				if inst.ID <= call.AfterID {
					continue
				}
				matched = append(matched, inst)
				if len(matched) >= limit {
					break
				}
			}
		}
		return &rolloutNotifySliceRows[sqlc.AgentInstance]{
			rows:    matched,
			scanErr: db.blockedScanErrOnPage[page],
			rowsErr: db.blockedRowsErrOnPage[page],
		}, nil

	case strings.Contains(query, "-- name: ListUnnotifiedFailedAutoBuilds :many"):
		if len(args) != 0 {
			return nil, fmt.Errorf("ListUnnotifiedFailedAutoBuilds args len = %d, want 0", len(args))
		}
		db.failedBuildsCallsN.Add(1)
		if db.failedBuildsErr != nil {
			return nil, db.failedBuildsErr
		}
		rows := append([]sqlc.ListUnnotifiedFailedAutoBuildsRow(nil), db.failedBuilds...)
		return &rolloutNotifySliceRows[sqlc.ListUnnotifiedFailedAutoBuildsRow]{
			rows:    rows,
			scanErr: db.failedBuildsScanErr,
			rowsErr: db.failedBuildsRowsErr,
		}, nil

	case strings.Contains(query, "-- name: ListTenantAdminContacts :many"):
		if len(args) != 1 {
			return nil, fmt.Errorf("ListTenantAdminContacts args len = %d, want 1", len(args))
		}
		tenantID := args[0].(string)
		db.adminLookupCallsN.Add(1)
		db.mu.Lock()
		if !db.skipHistory {
			db.adminLookupCalls = append(db.adminLookupCalls, tenantID)
		}
		admins := append([]sqlc.ListTenantAdminContactsRow(nil), db.tenantAdmins[tenantID]...)
		db.mu.Unlock()
		return &rolloutNotifySliceRows[sqlc.ListTenantAdminContactsRow]{rows: admins}, nil

	default:
		return nil, fmt.Errorf("unexpected Query in runtime rollout notify test: %s", query)
	}
}

func (db *rolloutNotifyFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return rolloutNotifyRow{err: err}
	}
	db.queries.Add(1)
	if !strings.Contains(query, "-- name: LockInstance :one") {
		return rolloutNotifyRow{err: fmt.Errorf("unexpected QueryRow in runtime rollout notify test: %s", query)}
	}
	if len(args) != 2 {
		return rolloutNotifyRow{err: fmt.Errorf("LockInstance args len = %d, want 2", len(args))}
	}
	tenantID := args[0].(string)
	instID := args[1].(string)
	db.lockCallsN.Add(1)
	if !db.skipHistory {
		db.mu.Lock()
		db.lockedIDs = append(db.lockedIDs, tenantID+"/"+instID)
		db.mu.Unlock()
	}
	if db.onLockInstance != nil {
		if err := db.onLockInstance(tenantID, instID); err != nil {
			return rolloutNotifyRow{err: err}
		}
	}
	// Returning pgx.ErrNoRows lets upgradeBlocked exit cleanly after acquiring the per-tenant tx.
	return rolloutNotifyRow{err: pgx.ErrNoRows}
}

func (db *rolloutNotifyFakeDB) blockedListCallsSnapshot() []blockedListCall {
	db.mu.Lock()
	defer db.mu.Unlock()
	return append([]blockedListCall(nil), db.blockedListCalls...)
}

func (db *rolloutNotifyFakeDB) lockedSnapshot() []string {
	db.mu.Lock()
	defer db.mu.Unlock()
	out := append([]string(nil), db.lockedIDs...)
	slices.Sort(out)
	return out
}

func (db *rolloutNotifyFakeDB) markedBuildsSnapshot() []string {
	db.mu.Lock()
	defer db.mu.Unlock()
	return append([]string(nil), db.markedBuilds...)
}

func (db *rolloutNotifyFakeDB) adminLookupsSnapshot() []string {
	db.mu.Lock()
	defer db.mu.Unlock()
	return append([]string(nil), db.adminLookupCalls...)
}

func (db *rolloutNotifyFakeDB) notificationsSnapshot() []recordedNotification {
	db.mu.Lock()
	defer db.mu.Unlock()
	return append([]recordedNotification(nil), db.notifications...)
}

type rolloutNotifyBaseStore struct {
	db             *rolloutNotifyFakeDB
	rttDelay       time.Duration
	skipHistory    bool
	onAfterCapture func(call int)

	mu                sync.Mutex
	withScopeScopes   []store.Scope
	withScopeTxScopes []store.Scope
	batchScopes       []store.Scope
	batchStepCounts   []int
	batchCapturedSQL  [][]string

	withScopeCalls          atomic.Int64
	withScopeTxCalls        atomic.Int64
	batchCalls              atomic.Int64
	readRTTs                atomic.Int64
	capturePasses           atomic.Int64
	captureReturnedSentinel atomic.Int64
	replayPasses            atomic.Int64
}

func (s *rolloutNotifyBaseStore) addReadRTT(n int64) {
	s.readRTTs.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *rolloutNotifyBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *rolloutNotifyBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *rolloutNotifyBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	isPlatformRead := scope.Platform && scope.ReadOnly
	if isPlatformRead {
		s.addReadRTT(1)
	}
	err := fn(sqlc.New(&rolloutNotifyCountingDBTX{
		db: s.db,
		onCall: func() {
			if isPlatformRead {
				s.addReadRTT(1)
			}
		},
	}))
	if err != nil {
		return err
	}
	if isPlatformRead {
		s.addReadRTT(1)
	}
	return nil
}

func (s *rolloutNotifyBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeTxCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeTxScopes = append(s.withScopeTxScopes, scope)
		s.mu.Unlock()
	}
	return fn(sqlc.New(s.db), nil)
}

type rolloutNotifyFallbackStore struct {
	rolloutNotifyBaseStore
}

type rolloutNotifyBatchStore struct {
	rolloutNotifyBaseStore
}

func (s *rolloutNotifyBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	capDB := &rolloutNotifyCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		s.capturePasses.Add(1)
		err := step(capQ)
		if err != nil {
			if !errors.Is(err, errRuntimeRolloutNotifyBatchQueued) {
				return err
			}
			if err == errRuntimeRolloutNotifyBatchQueued {
				s.captureReturnedSentinel.Add(1)
			}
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
	call := int(s.batchCalls.Add(1))
	if s.onAfterCapture != nil {
		s.onAfterCapture(call)
	}
	if !s.skipHistory {
		capturedSQL := make([]string, len(capDB.queries))
		for i, q := range capDB.queries {
			capturedSQL[i] = q.sql
		}
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.batchCapturedSQL = append(s.batchCapturedSQL, capturedSQL)
		s.mu.Unlock()
	}
	s.addReadRTT(1)

	repDB := &rolloutNotifyReplayDBTX{db: s.db, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		usedBefore := repDB.used
		s.replayPasses.Add(1)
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

type rolloutNotifyStoreMode struct {
	name        string
	usesBatch   bool
	rttsPerPage int64
	make        func(db *rolloutNotifyFakeDB) (Store, *rolloutNotifyBaseStore)
}

func rolloutNotifyStoreModes() []rolloutNotifyStoreMode {
	return []rolloutNotifyStoreMode{
		{
			name:        "WithScopeReadBatch",
			usesBatch:   true,
			rttsPerPage: 1,
			make: func(db *rolloutNotifyFakeDB) (Store, *rolloutNotifyBaseStore) {
				st := &rolloutNotifyBatchStore{rolloutNotifyBaseStore: rolloutNotifyBaseStore{db: db}}
				return st, &st.rolloutNotifyBaseStore
			},
		},
		{
			name:        "FallbackWithScope",
			usesBatch:   false,
			rttsPerPage: 3,
			make: func(db *rolloutNotifyFakeDB) (Store, *rolloutNotifyBaseStore) {
				st := &rolloutNotifyFallbackStore{rolloutNotifyBaseStore: rolloutNotifyBaseStore{db: db}}
				return st, &st.rolloutNotifyBaseStore
			},
		},
	}
}

func newRolloutNotifyTestService(st Store, notifier *notify.Notifier) *RuntimeRolloutService {
	return NewRuntimeRolloutService(st, nil, notifier, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func makeBlockedCandidates(n int) []sqlc.AgentInstance {
	rows := make([]sqlc.AgentInstance, n)
	for i := range n {
		rows[i] = sqlc.AgentInstance{
			ID:               fmt.Sprintf("ins_%04d", i+1),
			TenantID:         fmt.Sprintf("tnt_%02d", (i%4)+1),
			State:            "running",
			RuntimeVersionID: "rtv_blocked",
		}
	}
	return rows
}

func expectedBlockedLockedIDs(candidates []sqlc.AgentInstance) []string {
	out := make([]string, len(candidates))
	for i, c := range candidates {
		out[i] = c.TenantID + "/" + c.ID
	}
	slices.Sort(out)
	return out
}

func assertPlatformReadBatchCalls(t *testing.T, base *rolloutNotifyBaseStore, mode rolloutNotifyStoreMode, wantPages int, wantSQLMarker string, checkRTTs bool) {
	t.Helper()
	wantScope := store.Scope{Platform: true, ReadOnly: true}
	if mode.usesBatch {
		if got := base.batchCalls.Load(); got != int64(wantPages) {
			t.Fatalf("batchCalls = %d, want %d", got, wantPages)
		}
		if len(base.batchScopes) != wantPages {
			t.Fatalf("len(batchScopes) = %d, want %d", len(base.batchScopes), wantPages)
		}
		for i, sc := range base.batchScopes {
			if sc != wantScope {
				t.Fatalf("batchScopes[%d] = %+v, want %+v", i, sc, wantScope)
			}
		}
		if len(base.batchStepCounts) != wantPages {
			t.Fatalf("len(batchStepCounts) = %d, want %d", len(base.batchStepCounts), wantPages)
		}
		for i, n := range base.batchStepCounts {
			if n != 1 {
				t.Fatalf("batchStepCounts[%d] = %d, want 1", i, n)
			}
		}
		if len(base.batchCapturedSQL) != wantPages {
			t.Fatalf("len(batchCapturedSQL) = %d, want %d", len(base.batchCapturedSQL), wantPages)
		}
		for i, sqls := range base.batchCapturedSQL {
			if len(sqls) != 1 || !strings.Contains(sqls[0], wantSQLMarker) {
				t.Fatalf("batchCapturedSQL[%d] = %v, want single query containing %q", i, sqls, wantSQLMarker)
			}
		}
	} else {
		if got := base.batchCalls.Load(); got != 0 {
			t.Fatalf("batchCalls = %d, want 0", got)
		}
		if len(base.withScopeScopes) < wantPages {
			t.Fatalf("len(withScopeScopes) = %d, want >= %d", len(base.withScopeScopes), wantPages)
		}
		for i := range wantPages {
			if base.withScopeScopes[i] != wantScope {
				t.Fatalf("withScopeScopes[%d] = %+v, want %+v", i, base.withScopeScopes[i], wantScope)
			}
		}
	}
	if checkRTTs {
		wantRTTs := int64(wantPages) * mode.rttsPerPage
		if got := base.readRTTs.Load(); got != wantRTTs {
			t.Fatalf("readRTTs = %d, want %d (%d pages * %d RTTs/page)", got, wantRTTs, wantPages, mode.rttsPerPage)
		}
	}
}

func TestSweepBlockedReadBatch_Pagination(t *testing.T) {
	t.Parallel()

	t.Run("EmptyResult", testSweepBlockedEmptyResult)
	t.Run("SinglePage", testSweepBlockedSinglePage)
	t.Run("MultiPageCursorPagination", testSweepBlockedMultiPageCursorPagination)
}

func TestSweepBlockedReadBatch_ErrorsAndSafety(t *testing.T) {
	t.Parallel()

	t.Run("DBErrors", testSweepBlockedDBErrors)
	t.Run("ContextCancellation", testSweepBlockedContextCancellation)
	t.Run("CaptureReplaySafety", testSweepBlockedCaptureReplaySafety)
}

func testSweepBlockedEmptyResult(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)

	type outcome struct {
		listCalls []blockedListCall
		lockedIDs []string
		txCalls   int64
	}
	results := make(map[string]outcome, 2)

	for _, mode := range rolloutNotifyStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := &rolloutNotifyFakeDB{}
			st, base := mode.make(db)
			svc := newRolloutNotifyTestService(st, nil)

			if err := svc.sweepBlocked(context.Background(), now); err != nil {
				t.Fatalf("sweepBlocked: %v", err)
			}

			assertPlatformReadBatchCalls(t, base, mode, 1, "-- name: ListBlockedRuntimeInstances :many", true)
			if mode.usesBatch && base.withScopeCalls.Load() != 0 {
				t.Fatalf("withScopeCalls = %d, want 0", base.withScopeCalls.Load())
			}
			if !mode.usesBatch && base.withScopeCalls.Load() != 1 {
				t.Fatalf("withScopeCalls = %d, want 1", base.withScopeCalls.Load())
			}
			wantCalls := []blockedListCall{{TenantID: "", AfterID: "", MaxRows: runtimeRolloutBatch}}
			if got := db.blockedListCallsSnapshot(); !reflect.DeepEqual(got, wantCalls) {
				t.Fatalf("blockedListCalls = %+v, want %+v", got, wantCalls)
			}
			if got := base.withScopeTxCalls.Load(); got != 0 {
				t.Fatalf("withScopeTxCalls = %d, want 0", got)
			}
			if got := db.lockCallsN.Load(); got != 0 {
				t.Fatalf("LockInstance calls = %d, want 0", got)
			}

			results[mode.name] = outcome{
				listCalls: db.blockedListCallsSnapshot(),
				lockedIDs: db.lockedSnapshot(),
				txCalls:   base.withScopeTxCalls.Load(),
			}
		})
	}

	if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
		t.Fatalf("batch vs fallback parity mismatch:\nbatch:    %+v\nfallback: %+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
	}
}

func testSweepBlockedSinglePage(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	candidates := makeBlockedCandidates(3)
	wantLocked := expectedBlockedLockedIDs(candidates)

	type outcome struct {
		listCalls []blockedListCall
		lockedIDs []string
		txCalls   int64
	}
	results := make(map[string]outcome, 2)

	for _, mode := range rolloutNotifyStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := &rolloutNotifyFakeDB{blockedCandidates: candidates}
			st, base := mode.make(db)
			svc := newRolloutNotifyTestService(st, nil)

			if err := svc.sweepBlocked(context.Background(), now); err != nil {
				t.Fatalf("sweepBlocked: %v", err)
			}

			assertPlatformReadBatchCalls(t, base, mode, 1, "-- name: ListBlockedRuntimeInstances :many", true)
			if mode.usesBatch && base.withScopeCalls.Load() != 0 {
				t.Fatalf("withScopeCalls = %d, want 0", base.withScopeCalls.Load())
			}
			if got := base.withScopeTxCalls.Load(); got != int64(len(candidates)) {
				t.Fatalf("withScopeTxCalls = %d, want %d", got, len(candidates))
			}
			if got := db.lockedSnapshot(); !slices.Equal(got, wantLocked) {
				t.Fatalf("lockedIDs = %v, want %v", got, wantLocked)
			}

			results[mode.name] = outcome{
				listCalls: db.blockedListCallsSnapshot(),
				lockedIDs: db.lockedSnapshot(),
				txCalls:   base.withScopeTxCalls.Load(),
			}
		})
	}

	if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
		t.Fatalf("batch vs fallback parity mismatch:\nbatch:    %+v\nfallback: %+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
	}
}

func testSweepBlockedMultiPageCursorPagination(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)

	cases := []struct {
		name           string
		total          int
		wantPages      int
		wantAfterIDSeq []string
	}{
		{
			name:           "ExactFullPage_TrailingEmptyPage",
			total:          runtimeRolloutBatch,
			wantPages:      2,
			wantAfterIDSeq: []string{"", fmt.Sprintf("ins_%04d", runtimeRolloutBatch)},
		},
		{
			name:           "TwoFullPages_TrailingPartialPage",
			total:          2*runtimeRolloutBatch + 7,
			wantPages:      3,
			wantAfterIDSeq: []string{"", fmt.Sprintf("ins_%04d", runtimeRolloutBatch), fmt.Sprintf("ins_%04d", 2*runtimeRolloutBatch)},
		},
		{
			name:           "TwoFullPages_TrailingEmptyPage",
			total:          2 * runtimeRolloutBatch,
			wantPages:      3,
			wantAfterIDSeq: []string{"", fmt.Sprintf("ins_%04d", runtimeRolloutBatch), fmt.Sprintf("ins_%04d", 2*runtimeRolloutBatch)},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			candidates := makeBlockedCandidates(tc.total)
			wantLocked := expectedBlockedLockedIDs(candidates)
			wantListCalls := make([]blockedListCall, len(tc.wantAfterIDSeq))
			for i, after := range tc.wantAfterIDSeq {
				wantListCalls[i] = blockedListCall{TenantID: "", AfterID: after, MaxRows: runtimeRolloutBatch}
			}

			type outcome struct {
				listCalls []blockedListCall
				lockedIDs []string
				txCalls   int64
			}
			results := make(map[string]outcome, 2)

			for _, mode := range rolloutNotifyStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &rolloutNotifyFakeDB{blockedCandidates: candidates}
					st, base := mode.make(db)
					svc := newRolloutNotifyTestService(st, nil)

					if err := svc.sweepBlocked(context.Background(), now); err != nil {
						t.Fatalf("sweepBlocked: %v", err)
					}

					assertPlatformReadBatchCalls(t, base, mode, tc.wantPages, "-- name: ListBlockedRuntimeInstances :many", true)
					if mode.usesBatch && base.withScopeCalls.Load() != 0 {
						t.Fatalf("withScopeCalls = %d, want 0", base.withScopeCalls.Load())
					}
					if !mode.usesBatch && base.withScopeCalls.Load() != int64(tc.wantPages) {
						t.Fatalf("withScopeCalls = %d, want %d", base.withScopeCalls.Load(), tc.wantPages)
					}
					if got := db.blockedListCallsSnapshot(); !reflect.DeepEqual(got, wantListCalls) {
						t.Fatalf("blockedListCalls = %+v, want %+v", got, wantListCalls)
					}
					if got := base.withScopeTxCalls.Load(); got != int64(tc.total) {
						t.Fatalf("withScopeTxCalls = %d, want %d", got, tc.total)
					}
					if got := db.lockedSnapshot(); !slices.Equal(got, wantLocked) {
						t.Fatalf("lockedIDs len = %d, want %d", len(got), len(wantLocked))
					}

					results[mode.name] = outcome{
						listCalls: db.blockedListCallsSnapshot(),
						lockedIDs: db.lockedSnapshot(),
						txCalls:   base.withScopeTxCalls.Load(),
					}
				})
			}

			if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
				t.Fatalf("batch vs fallback parity mismatch:\nbatch:    %+v\nfallback: %+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		})
	}
}

func testSweepBlockedDBErrors(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	page1QueryErr := errors.New("blocked page 1 query failed")
	page1ScanErr := errors.New("blocked page 1 scan failed")
	page1RowsErr := errors.New("blocked page 1 rows iteration failed")
	page2QueryErr := errors.New("blocked page 2 query failed")
	page2RowsErr := errors.New("blocked page 2 rows iteration failed")

	twoPageCandidates := makeBlockedCandidates(runtimeRolloutBatch + 5)
	page1ExpectedLocked := expectedBlockedLockedIDs(twoPageCandidates[:runtimeRolloutBatch])

	cases := []struct {
		name           string
		makeDB         func() *rolloutNotifyFakeDB
		wantErr        error
		wantPages      int
		wantTxCalls    int64
		wantLocked     []string
		wantAfterIDSeq []string
	}{
		{
			name: "Page1_QueryError",
			makeDB: func() *rolloutNotifyFakeDB {
				return &rolloutNotifyFakeDB{
					blockedCandidates: makeBlockedCandidates(3),
					blockedErrOnPage:  map[int]error{1: page1QueryErr},
				}
			},
			wantErr:        page1QueryErr,
			wantPages:      1,
			wantTxCalls:    0,
			wantLocked:     nil,
			wantAfterIDSeq: []string{""},
		},
		{
			name: "Page1_ScanError",
			makeDB: func() *rolloutNotifyFakeDB {
				return &rolloutNotifyFakeDB{
					blockedCandidates:    makeBlockedCandidates(3),
					blockedScanErrOnPage: map[int]error{1: page1ScanErr},
				}
			},
			wantErr:        page1ScanErr,
			wantPages:      1,
			wantTxCalls:    0,
			wantLocked:     nil,
			wantAfterIDSeq: []string{""},
		},
		{
			name: "Page1_RowsError",
			makeDB: func() *rolloutNotifyFakeDB {
				return &rolloutNotifyFakeDB{
					blockedCandidates:    makeBlockedCandidates(3),
					blockedRowsErrOnPage: map[int]error{1: page1RowsErr},
				}
			},
			wantErr:        page1RowsErr,
			wantPages:      1,
			wantTxCalls:    0,
			wantLocked:     nil,
			wantAfterIDSeq: []string{""},
		},
		{
			name: "Page2_QueryError",
			makeDB: func() *rolloutNotifyFakeDB {
				return &rolloutNotifyFakeDB{
					blockedCandidates: twoPageCandidates,
					blockedErrOnPage:  map[int]error{2: page2QueryErr},
				}
			},
			wantErr:        page2QueryErr,
			wantPages:      2,
			wantTxCalls:    runtimeRolloutBatch,
			wantLocked:     page1ExpectedLocked,
			wantAfterIDSeq: []string{"", fmt.Sprintf("ins_%04d", runtimeRolloutBatch)},
		},
		{
			name: "Page2_RowsError",
			makeDB: func() *rolloutNotifyFakeDB {
				return &rolloutNotifyFakeDB{
					blockedCandidates:    twoPageCandidates,
					blockedRowsErrOnPage: map[int]error{2: page2RowsErr},
				}
			},
			wantErr:        page2RowsErr,
			wantPages:      2,
			wantTxCalls:    runtimeRolloutBatch,
			wantLocked:     page1ExpectedLocked,
			wantAfterIDSeq: []string{"", fmt.Sprintf("ins_%04d", runtimeRolloutBatch)},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wantListCalls := make([]blockedListCall, len(tc.wantAfterIDSeq))
			for i, after := range tc.wantAfterIDSeq {
				wantListCalls[i] = blockedListCall{TenantID: "", AfterID: after, MaxRows: runtimeRolloutBatch}
			}

			type outcome struct {
				errMsg    string
				listCalls []blockedListCall
				lockedIDs []string
				txCalls   int64
			}
			results := make(map[string]outcome, 2)

			for _, mode := range rolloutNotifyStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := tc.makeDB()
					st, base := mode.make(db)
					svc := newRolloutNotifyTestService(st, nil)

					err := svc.sweepBlocked(context.Background(), now)
					if err == nil {
						t.Fatal("expected error, got nil")
					}
					if !errors.Is(err, tc.wantErr) {
						t.Fatalf("expected errors.Is(err, %v), got %v", tc.wantErr, err)
					}
					if errors.Is(err, errRuntimeRolloutNotifyBatchQueued) {
						t.Fatalf("internal batch-queued sentinel leaked: %v", err)
					}
					if !strings.HasPrefix(err.Error(), "list blocked runtime instances: ") {
						t.Fatalf("err = %q, want prefix %q", err.Error(), "list blocked runtime instances: ")
					}

					assertPlatformReadBatchCalls(t, base, mode, tc.wantPages, "-- name: ListBlockedRuntimeInstances :many", false)
					if got := db.blockedListCallsSnapshot(); !reflect.DeepEqual(got, wantListCalls) {
						t.Fatalf("blockedListCalls = %+v, want %+v", got, wantListCalls)
					}
					if got := base.withScopeTxCalls.Load(); got != tc.wantTxCalls {
						t.Fatalf("withScopeTxCalls = %d, want %d", got, tc.wantTxCalls)
					}
					if got := db.lockedSnapshot(); !slices.Equal(got, tc.wantLocked) {
						t.Fatalf("lockedIDs mismatch: got len=%d, want len=%d", len(got), len(tc.wantLocked))
					}

					results[mode.name] = outcome{
						errMsg:    err.Error(),
						listCalls: db.blockedListCallsSnapshot(),
						lockedIDs: db.lockedSnapshot(),
						txCalls:   base.withScopeTxCalls.Load(),
					}
				})
			}

			if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
				t.Fatalf("batch vs fallback error parity mismatch:\nbatch:    %+v\nfallback: %+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		})
	}
}

func testSweepBlockedContextCancellation(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)

	t.Run("PreCanceled", func(t *testing.T) {
		t.Parallel()
		type outcome struct {
			errMsg  string
			queries int64
			txCalls int64
		}
		results := make(map[string]outcome, 2)

		for _, mode := range rolloutNotifyStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &rolloutNotifyFakeDB{blockedCandidates: makeBlockedCandidates(3)}
				st, base := mode.make(db)
				svc := newRolloutNotifyTestService(st, nil)

				ctx, cancel := context.WithCancel(context.Background())
				cancel()

				err := svc.sweepBlocked(ctx, now)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected context.Canceled, got %v", err)
				}
				if !strings.HasPrefix(err.Error(), "list blocked runtime instances: ") {
					t.Fatalf("err = %q, want prefix %q", err.Error(), "list blocked runtime instances: ")
				}
				if got := db.queries.Load(); got != 0 {
					t.Fatalf("queries = %d, want 0 on pre-canceled context", got)
				}
				if got := base.batchCalls.Load() + base.withScopeCalls.Load(); got != 0 {
					t.Fatalf("store read calls = %d, want 0 on pre-canceled context", got)
				}
				if got := base.withScopeTxCalls.Load(); got != 0 {
					t.Fatalf("withScopeTxCalls = %d, want 0", got)
				}

				results[mode.name] = outcome{
					errMsg:  err.Error(),
					queries: db.queries.Load(),
					txCalls: base.withScopeTxCalls.Load(),
				}
			})
		}

		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("batch vs fallback parity mismatch: %+v", results)
		}
	})

	t.Run("CanceledBeforeUpgradeLoop", func(t *testing.T) {
		t.Parallel()
		type outcome struct {
			errMsg  string
			txCalls int64
		}
		results := make(map[string]outcome, 2)

		for _, mode := range rolloutNotifyStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()

				db := &rolloutNotifyFakeDB{
					blockedCandidates: makeBlockedCandidates(2),
					onBlockedPage: func(page int, _ blockedListCall) {
						if page == 1 {
							cancel()
						}
					},
				}
				st, base := mode.make(db)
				svc := newRolloutNotifyTestService(st, nil)

				err := svc.sweepBlocked(ctx, now)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected context.Canceled, got %v", err)
				}
				if got := base.withScopeTxCalls.Load(); got != 0 {
					t.Fatalf("withScopeTxCalls = %d, want 0 after cancellation", got)
				}

				results[mode.name] = outcome{
					errMsg:  err.Error(),
					txCalls: base.withScopeTxCalls.Load(),
				}
			})
		}

		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("batch vs fallback parity mismatch: %+v", results)
		}
	})

	t.Run("CanceledBeforePage2Read", func(t *testing.T) {
		t.Parallel()
		type outcome struct {
			errMsg    string
			listCalls int64
			txCalls   int64
		}
		results := make(map[string]outcome, 2)

		for _, mode := range rolloutNotifyStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()

				var lockedCount atomic.Int64
				db := &rolloutNotifyFakeDB{
					blockedCandidates: makeBlockedCandidates(runtimeRolloutBatch + 5),
					onLockInstance: func(_, _ string) error {
						if lockedCount.Add(1) == runtimeRolloutBatch {
							cancel()
						}
						return nil
					},
				}
				st, base := mode.make(db)
				svc := newRolloutNotifyTestService(st, nil)

				err := svc.sweepBlocked(ctx, now)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected context.Canceled, got %v", err)
				}
				if !strings.HasPrefix(err.Error(), "list blocked runtime instances: ") {
					t.Fatalf("err = %q, want prefix %q", err.Error(), "list blocked runtime instances: ")
				}
				if got := db.blockedListCallsN.Load(); got != 1 {
					t.Fatalf("ListBlockedRuntimeInstances calls = %d, want 1 (page 2 blocked by ctx cancel)", got)
				}
				if got := base.withScopeTxCalls.Load(); got != runtimeRolloutBatch {
					t.Fatalf("withScopeTxCalls = %d, want %d", got, runtimeRolloutBatch)
				}

				results[mode.name] = outcome{
					errMsg:    err.Error(),
					listCalls: db.blockedListCallsN.Load(),
					txCalls:   base.withScopeTxCalls.Load(),
				}
			})
		}

		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("batch vs fallback parity mismatch: %+v", results)
		}
	})
}

func testSweepBlockedCaptureReplaySafety(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)

	t.Run("CaptureSentinelThenReplayRows", func(t *testing.T) {
		t.Parallel()
		candidates := makeBlockedCandidates(runtimeRolloutBatch)
		db := &rolloutNotifyFakeDB{blockedCandidates: candidates}

		var txCallsAtCapture []int64
		var lockCallsAtCapture []int64
		var st *rolloutNotifyBatchStore
		st = &rolloutNotifyBatchStore{
			rolloutNotifyBaseStore: rolloutNotifyBaseStore{
				db: db,
				onAfterCapture: func(_ int) {
					txCallsAtCapture = append(txCallsAtCapture, st.withScopeTxCalls.Load())
					lockCallsAtCapture = append(lockCallsAtCapture, db.lockCallsN.Load())
				},
			},
		}
		svc := newRolloutNotifyTestService(st, nil)

		if err := svc.sweepBlocked(context.Background(), now); err != nil {
			t.Fatalf("sweepBlocked: %v", err)
		}

		// 2 pages: page 1 (200 rows) + page 2 (trailing empty page).
		if got := st.capturePasses.Load(); got != 2 {
			t.Fatalf("capturePasses = %d, want 2", got)
		}
		if got := st.captureReturnedSentinel.Load(); got != 2 {
			t.Fatalf("captureReturnedSentinel = %d, want 2 (capture sentinel must propagate untouched)", got)
		}
		if got := st.replayPasses.Load(); got != 2 {
			t.Fatalf("replayPasses = %d, want 2", got)
		}
		if !slices.Equal(txCallsAtCapture, []int64{0, runtimeRolloutBatch}) {
			t.Fatalf("txCallsAtCapture = %v, want [0 %d]", txCallsAtCapture, runtimeRolloutBatch)
		}
		if !slices.Equal(lockCallsAtCapture, []int64{0, runtimeRolloutBatch}) {
			t.Fatalf("lockCallsAtCapture = %v, want [0 %d]", lockCallsAtCapture, runtimeRolloutBatch)
		}
		if got := db.lockedSnapshot(); !slices.Equal(got, expectedBlockedLockedIDs(candidates)) {
			t.Fatalf("lockedIDs mismatch after replay: got len=%d, want %d", len(got), len(candidates))
		}
	})

	t.Run("CaptureSentinelThenReplayErrorLeavesRowsEmpty", func(t *testing.T) {
		t.Parallel()
		replayErr := errors.New("replay failure on list blocked runtime instances")
		db := &rolloutNotifyFakeDB{
			blockedCandidates: makeBlockedCandidates(4),
			blockedErrOnPage:  map[int]error{1: replayErr},
		}
		st := &rolloutNotifyBatchStore{rolloutNotifyBaseStore: rolloutNotifyBaseStore{db: db}}
		svc := newRolloutNotifyTestService(st, nil)

		err := svc.sweepBlocked(context.Background(), now)
		if !errors.Is(err, replayErr) {
			t.Fatalf("expected errors.Is(err, %v), got %v", replayErr, err)
		}
		if errors.Is(err, errRuntimeRolloutNotifyBatchQueued) {
			t.Fatalf("capture sentinel leaked: %v", err)
		}
		if got := st.capturePasses.Load(); got != 1 {
			t.Fatalf("capturePasses = %d, want 1", got)
		}
		if got := st.captureReturnedSentinel.Load(); got != 1 {
			t.Fatalf("captureReturnedSentinel = %d, want 1", got)
		}
		if got := st.replayPasses.Load(); got != 1 {
			t.Fatalf("replayPasses = %d, want 1", got)
		}
		if got := st.withScopeTxCalls.Load(); got != 0 {
			t.Fatalf("withScopeTxCalls = %d, want 0 (outer rows must remain unmutated on capture/replay error)", got)
		}
	})
}

func TestNotifyFailedAutoBuildsReadBatch_EmptyAndErrors(t *testing.T) {
	t.Parallel()

	t.Run("EmptyResult", testNotifyFailedAutoBuildsEmptyResult)
	t.Run("DBErrors", testNotifyFailedAutoBuildsDBErrors)
	t.Run("CaptureReplaySafety", testNotifyFailedAutoBuildsCaptureReplaySafety)
}

func TestNotifyFailedAutoBuildsReadBatch_NonEmptyPerTenantWriteTx(t *testing.T) {
	testNotifyFailedAutoBuildsNonEmptyPerTenantWriteTx(t)
}

func testNotifyFailedAutoBuildsEmptyResult(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)

	type outcome struct {
		listCalls       int64
		markCalls       int64
		adminCalls      int64
		notifCalls      int64
		tenantWriteTxes int
	}
	results := make(map[string]outcome, 2)

	for _, mode := range rolloutNotifyStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := &rolloutNotifyFakeDB{}
			st, base := mode.make(db)
			notifier := notify.New(nil, i18n.MustNew(), "https://console.example.com")
			svc := newRolloutNotifyTestService(st, notifier)

			if err := svc.notifyFailedAutoBuilds(context.Background(), now); err != nil {
				t.Fatalf("notifyFailedAutoBuilds: %v", err)
			}

			assertPlatformReadBatchCalls(t, base, mode, 1, "-- name: ListUnnotifiedFailedAutoBuilds :many", true)
			if mode.usesBatch && base.withScopeCalls.Load() != 0 {
				t.Fatalf("withScopeCalls = %d, want 0 (zero tenant write txs on empty result)", base.withScopeCalls.Load())
			}
			if !mode.usesBatch && base.withScopeCalls.Load() != 1 {
				t.Fatalf("withScopeCalls = %d, want 1 (only platform fallback read)", base.withScopeCalls.Load())
			}
			if got := db.failedBuildsCallsN.Load(); got != 1 {
				t.Fatalf("ListUnnotifiedFailedAutoBuilds calls = %d, want 1", got)
			}
			if got := db.markNotifiedCallsN.Load(); got != 0 {
				t.Fatalf("MarkImageBuildFailureNotified calls = %d, want 0", got)
			}
			if got := db.adminLookupCallsN.Load(); got != 0 {
				t.Fatalf("ListTenantAdminContacts calls = %d, want 0", got)
			}
			if got := db.notificationsCallsN.Load(); got != 0 {
				t.Fatalf("CreateNotification calls = %d, want 0", got)
			}

			tenantWriteTxes := 0
			for _, sc := range base.withScopeScopes {
				if !sc.Platform {
					tenantWriteTxes++
				}
			}
			if tenantWriteTxes != 0 {
				t.Fatalf("tenantWriteTxes = %d, want 0", tenantWriteTxes)
			}

			results[mode.name] = outcome{
				listCalls:       db.failedBuildsCallsN.Load(),
				markCalls:       db.markNotifiedCallsN.Load(),
				adminCalls:      db.adminLookupCallsN.Load(),
				notifCalls:      db.notificationsCallsN.Load(),
				tenantWriteTxes: tenantWriteTxes,
			}
		})
	}

	if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
		t.Fatalf("batch vs fallback parity mismatch:\nbatch:    %+v\nfallback: %+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
	}
}

func testNotifyFailedAutoBuildsDBErrors(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	queryErr := errors.New("list failed auto builds query failed")
	scanErr := errors.New("list failed auto builds scan failed")
	rowsErr := errors.New("list failed auto builds rows failed")

	sampleBuilds := []sqlc.ListUnnotifiedFailedAutoBuildsRow{
		{
			ID: "bld_1", TenantID: "tnt_a", CustomImageID: "img_1", Revision: 2,
			RuntimeVersionID: "rtv_2", Platform: "linux/amd64", Status: "failed",
			ErrorCode: "BUILD_FAILED", ImageName: "Base", RuntimeVersion: "2.0.0",
		},
	}

	cases := []struct {
		name    string
		makeDB  func() *rolloutNotifyFakeDB
		wantErr error
	}{
		{
			name: "QueryError",
			makeDB: func() *rolloutNotifyFakeDB {
				return &rolloutNotifyFakeDB{failedBuilds: sampleBuilds, failedBuildsErr: queryErr}
			},
			wantErr: queryErr,
		},
		{
			name: "ScanError",
			makeDB: func() *rolloutNotifyFakeDB {
				return &rolloutNotifyFakeDB{failedBuilds: sampleBuilds, failedBuildsScanErr: scanErr}
			},
			wantErr: scanErr,
		},
		{
			name: "RowsError",
			makeDB: func() *rolloutNotifyFakeDB {
				return &rolloutNotifyFakeDB{failedBuilds: sampleBuilds, failedBuildsRowsErr: rowsErr}
			},
			wantErr: rowsErr,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			type outcome struct {
				errMsg    string
				markCalls int64
				txScopes  []store.Scope
			}
			results := make(map[string]outcome, 2)

			for _, mode := range rolloutNotifyStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := tc.makeDB()
					st, base := mode.make(db)
					notifier := notify.New(nil, i18n.MustNew(), "https://console.example.com")
					svc := newRolloutNotifyTestService(st, notifier)

					err := svc.notifyFailedAutoBuilds(context.Background(), now)
					if err == nil {
						t.Fatal("expected error, got nil")
					}
					if !errors.Is(err, tc.wantErr) {
						t.Fatalf("expected errors.Is(err, %v), got %v", tc.wantErr, err)
					}
					if errors.Is(err, errRuntimeRolloutNotifyBatchQueued) {
						t.Fatalf("internal batch-queued sentinel leaked: %v", err)
					}
					if !strings.HasPrefix(err.Error(), "list failed automatic image builds: ") {
						t.Fatalf("err = %q, want prefix %q", err.Error(), "list failed automatic image builds: ")
					}

					assertPlatformReadBatchCalls(t, base, mode, 1, "-- name: ListUnnotifiedFailedAutoBuilds :many", false)
					if got := db.markNotifiedCallsN.Load(); got != 0 {
						t.Fatalf("MarkImageBuildFailureNotified calls = %d, want 0", got)
					}

					var tenantScopes []store.Scope
					for _, sc := range base.withScopeScopes {
						if !sc.Platform {
							tenantScopes = append(tenantScopes, sc)
						}
					}
					if len(tenantScopes) != 0 {
						t.Fatalf("tenantScopes = %+v, want empty on platform read error", tenantScopes)
					}

					results[mode.name] = outcome{
						errMsg:    err.Error(),
						markCalls: db.markNotifiedCallsN.Load(),
						txScopes:  tenantScopes,
					}
				})
			}

			if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
				t.Fatalf("batch vs fallback error parity mismatch:\nbatch:    %+v\nfallback: %+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		})
	}
}

func testNotifyFailedAutoBuildsCaptureReplaySafety(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	builds := []sqlc.ListUnnotifiedFailedAutoBuildsRow{
		{
			ID: "bld_1", TenantID: "tnt_a", CustomImageID: "img_1", Revision: 1,
			RuntimeVersionID: "rtv_2", Platform: "linux/amd64", Status: "failed",
			ErrorCode: "BUILD_FAILED", ImageName: "Base", RuntimeVersion: "2.0.0",
		},
	}

	t.Run("CaptureSentinelThenReplayRows", func(t *testing.T) {
		t.Parallel()
		db := &rolloutNotifyFakeDB{
			failedBuilds: builds,
			tenantAdmins: map[string][]sqlc.ListTenantAdminContactsRow{
				"tnt_a": {{ID: "usr_a1", Email: "a1@example.com", Locale: text("en")}},
			},
		}

		var withScopeCallsAtCapture int64
		var markCallsAtCapture int64
		var st *rolloutNotifyBatchStore
		st = &rolloutNotifyBatchStore{
			rolloutNotifyBaseStore: rolloutNotifyBaseStore{
				db: db,
				onAfterCapture: func(_ int) {
					withScopeCallsAtCapture = st.withScopeCalls.Load()
					markCallsAtCapture = db.markNotifiedCallsN.Load()
				},
			},
		}
		notifier := notify.New(nil, i18n.MustNew(), "https://console.example.com")
		svc := newRolloutNotifyTestService(st, notifier)

		if err := svc.notifyFailedAutoBuilds(context.Background(), now); err != nil {
			t.Fatalf("notifyFailedAutoBuilds: %v", err)
		}

		if got := st.capturePasses.Load(); got != 1 {
			t.Fatalf("capturePasses = %d, want 1", got)
		}
		if got := st.captureReturnedSentinel.Load(); got != 1 {
			t.Fatalf("captureReturnedSentinel = %d, want 1 (capture sentinel must propagate untouched)", got)
		}
		if got := st.replayPasses.Load(); got != 1 {
			t.Fatalf("replayPasses = %d, want 1", got)
		}
		if withScopeCallsAtCapture != 0 || markCallsAtCapture != 0 {
			t.Fatalf("capture side effects observed: withScope=%d mark=%d, want 0/0", withScopeCallsAtCapture, markCallsAtCapture)
		}
		if got := db.markedBuildsSnapshot(); !slices.Equal(got, []string{"tnt_a/bld_1"}) {
			t.Fatalf("markedBuilds = %v, want [tnt_a/bld_1]", got)
		}
		if got := len(db.notificationsSnapshot()); got != 1 {
			t.Fatalf("notifications len = %d, want 1", got)
		}
	})

	t.Run("CaptureSentinelThenReplayErrorLeavesRowsEmpty", func(t *testing.T) {
		t.Parallel()
		replayErr := errors.New("replay failure on list unnotified failed auto builds")
		db := &rolloutNotifyFakeDB{
			failedBuilds:    builds,
			failedBuildsErr: replayErr,
		}
		st := &rolloutNotifyBatchStore{rolloutNotifyBaseStore: rolloutNotifyBaseStore{db: db}}
		notifier := notify.New(nil, i18n.MustNew(), "https://console.example.com")
		svc := newRolloutNotifyTestService(st, notifier)

		err := svc.notifyFailedAutoBuilds(context.Background(), now)
		if !errors.Is(err, replayErr) {
			t.Fatalf("expected errors.Is(err, %v), got %v", replayErr, err)
		}
		if errors.Is(err, errRuntimeRolloutNotifyBatchQueued) {
			t.Fatalf("capture sentinel leaked: %v", err)
		}
		if got := st.capturePasses.Load(); got != 1 {
			t.Fatalf("capturePasses = %d, want 1", got)
		}
		if got := st.captureReturnedSentinel.Load(); got != 1 {
			t.Fatalf("captureReturnedSentinel = %d, want 1", got)
		}
		if got := st.replayPasses.Load(); got != 1 {
			t.Fatalf("replayPasses = %d, want 1", got)
		}
		if got := st.withScopeCalls.Load(); got != 0 {
			t.Fatalf("withScopeCalls = %d, want 0 (outer rows must stay empty on capture/replay error)", got)
		}
		if got := db.markNotifiedCallsN.Load(); got != 0 {
			t.Fatalf("MarkImageBuildFailureNotified calls = %d, want 0", got)
		}
	})
}

func testNotifyFailedAutoBuildsNonEmptyPerTenantWriteTx(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	builds := []sqlc.ListUnnotifiedFailedAutoBuildsRow{
		{
			ID: "bld_a1", TenantID: "tnt_a", CustomImageID: "img_a1", Revision: 2,
			RuntimeVersionID: "rtv_2", Platform: "linux/amd64", Status: "failed",
			ErrorCode: "DOCKER_BUILD_ERROR", ImageName: "DevImage", RuntimeVersion: "2.1.0",
		},
		{
			ID: "bld_b1", TenantID: "tnt_b", CustomImageID: "img_b1", Revision: 1,
			RuntimeVersionID: "rtv_2", Platform: "linux/amd64", Status: "rejected",
			ErrorCode: "POLICY_REJECTED", ImageName: "RestrictedImg", RuntimeVersion: "2.1.0",
		},
		{
			ID: "bld_a2", TenantID: "tnt_a", CustomImageID: "img_a2", Revision: 3,
			RuntimeVersionID: "rtv_2", Platform: "linux/arm64", Status: "failed",
			ErrorCode: "PUSH_FAILED", ImageName: "GPUImage", RuntimeVersion: "2.1.0",
		},
		{
			ID: "bld_c1", TenantID: "tnt_c", CustomImageID: "img_c1", Revision: 4,
			RuntimeVersionID: "rtv_2", Platform: "linux/amd64", Status: "failed",
			ErrorCode: "TIMEOUT", ImageName: "SlowImg", RuntimeVersion: "2.1.0",
		},
		{
			ID: "bld_c2", TenantID: "tnt_c", CustomImageID: "img_c2", Revision: 5,
			RuntimeVersionID: "rtv_2", Platform: "linux/amd64", Status: "failed",
			ErrorCode: "OOM", ImageName: "LargeImg", RuntimeVersion: "2.1.0",
		},
	}

	t.Run("WithNotifier_WritableTenantTxAndLazyAdminLookup", func(t *testing.T) {
		t.Parallel()
		type outcome struct {
			tenantScopes  []store.Scope
			markedBuilds  []string
			adminLookups  []string
			notifications []recordedNotification
		}
		results := make(map[string]outcome, 2)

		for _, mode := range rolloutNotifyStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &rolloutNotifyFakeDB{
					failedBuilds: builds,
					// bld_b1 (only build for tnt_b) and bld_c1 (first build for tnt_c) return 0 affected rows.
					alreadyNotified: map[string]bool{
						"tnt_b/bld_b1": true,
						"tnt_c/bld_c1": true,
					},
					tenantAdmins: map[string][]sqlc.ListTenantAdminContactsRow{
						"tnt_a": {
							{ID: "usr_a1", Email: "a1@example.com", Locale: text("en")},
							{ID: "usr_a2", Email: "a2@example.com", Locale: text("zh")},
						},
						"tnt_b": {
							{ID: "usr_b1", Email: "b1@example.com", Locale: text("en")},
						},
						"tnt_c": {
							{ID: "usr_c1", Email: "c1@example.com", Locale: text("en")},
						},
					},
				}
				st, base := mode.make(db)
				notifier := notify.New(nil, i18n.MustNew(), "https://console.example.com")
				svc := newRolloutNotifyTestService(st, notifier)

				if err := svc.notifyFailedAutoBuilds(context.Background(), now); err != nil {
					t.Fatalf("notifyFailedAutoBuilds: %v", err)
				}

				// Platform read used WithScopeReadBatch (1 RTT) or FallbackWithScope (3 RTTs).
				assertPlatformReadBatchCalls(t, base, mode, 1, "-- name: ListUnnotifiedFailedAutoBuilds :many", true)

				// Extract subsequent per-tenant write scopes and verify every one is writable (ReadOnly: false).
				var tenantWriteScopes []store.Scope
				if mode.usesBatch {
					// In batch mode, ALL WithScope calls must be the per-tenant write txs.
					tenantWriteScopes = append([]store.Scope(nil), base.withScopeScopes...)
				} else {
					// In fallback mode, index 0 is the platform read and 1..N are the per-tenant write txs.
					tenantWriteScopes = append([]store.Scope(nil), base.withScopeScopes[1:]...)
				}

				wantTenantScopes := []store.Scope{
					{TenantID: "tnt_a", ReadOnly: false},
					{TenantID: "tnt_b", ReadOnly: false},
					{TenantID: "tnt_c", ReadOnly: false},
				}
				if !reflect.DeepEqual(tenantWriteScopes, wantTenantScopes) {
					t.Fatalf("tenantWriteScopes = %+v, want %+v", tenantWriteScopes, wantTenantScopes)
				}
				for i, sc := range tenantWriteScopes {
					if sc.ReadOnly || sc.Platform {
						t.Fatalf("tenantWriteScopes[%d] = %+v must be writable tenant scope (Platform=false, ReadOnly=false)", i, sc)
					}
				}

				// Exact MarkImageBuildFailureNotified order grouped by first-seen tenant order.
				wantMarked := []string{"tnt_a/bld_a1", "tnt_a/bld_a2", "tnt_b/bld_b1", "tnt_c/bld_c1", "tnt_c/bld_c2"}
				if got := db.markedBuildsSnapshot(); !slices.Equal(got, wantMarked) {
					t.Fatalf("markedBuilds = %v, want %v", got, wantMarked)
				}

				// Lazy admin lookup: tnt_a loaded once for 2 builds, tnt_b skipped (0 rows affected), tnt_c loaded once on bld_c2.
				wantAdminLookups := []string{"tnt_a", "tnt_c"}
				if got := db.adminLookupsSnapshot(); !slices.Equal(got, wantAdminLookups) {
					t.Fatalf("adminLookups = %v, want %v", got, wantAdminLookups)
				}

				// 2 builds * 2 admins for tnt_a + 0 for tnt_b + 1 build * 1 admin for tnt_c = 5 notifications.
				gotNotifs := db.notificationsSnapshot()
				type expectedNotifPayload struct {
					userID           string
					tenantID         string
					buildID          string
					customImageID    string
					runtimeVersionID string
					errorCode        string
				}
				wantNotifs := []expectedNotifPayload{
					{userID: "usr_a1", tenantID: "tnt_a", buildID: "bld_a1", customImageID: "img_a1", runtimeVersionID: "rtv_2", errorCode: "DOCKER_BUILD_ERROR"},
					{userID: "usr_a2", tenantID: "tnt_a", buildID: "bld_a1", customImageID: "img_a1", runtimeVersionID: "rtv_2", errorCode: "DOCKER_BUILD_ERROR"},
					{userID: "usr_a1", tenantID: "tnt_a", buildID: "bld_a2", customImageID: "img_a2", runtimeVersionID: "rtv_2", errorCode: "PUSH_FAILED"},
					{userID: "usr_a2", tenantID: "tnt_a", buildID: "bld_a2", customImageID: "img_a2", runtimeVersionID: "rtv_2", errorCode: "PUSH_FAILED"},
					{userID: "usr_c1", tenantID: "tnt_c", buildID: "bld_c2", customImageID: "img_c2", runtimeVersionID: "rtv_2", errorCode: "OOM"},
				}
				if len(gotNotifs) != len(wantNotifs) {
					t.Fatalf("notifications len = %d, want %d: %+v", len(gotNotifs), len(wantNotifs), gotNotifs)
				}
				for i, n := range gotNotifs {
					want := wantNotifs[i]
					if n.Type != "custom_image.build_failed" {
						t.Fatalf("notifications[%d].Type = %q, want custom_image.build_failed", i, n.Type)
					}
					if n.UserID != want.userID || n.TenantID != want.tenantID {
						t.Fatalf("notifications[%d] user/tenant = (%q, %q), want (%q, %q)", i, n.UserID, n.TenantID, want.userID, want.tenantID)
					}
					var payload map[string]any
					if err := json.Unmarshal([]byte(n.Data), &payload); err != nil {
						t.Fatalf("invalid notification JSON data %q: %v", n.Data, err)
					}
					wantFields := map[string]string{
						"build_id":           want.buildID,
						"custom_image_id":    want.customImageID,
						"runtime_version_id": want.runtimeVersionID,
						"error_code":         want.errorCode,
					}
					for k, wantVal := range wantFields {
						v, ok := payload[k].(string)
						if !ok || v == "" || v != wantVal {
							t.Fatalf("notifications[%d].Data[%q] = %#v, want non-empty string %q", i, k, payload[k], wantVal)
						}
					}
				}

				results[mode.name] = outcome{
					tenantScopes:  tenantWriteScopes,
					markedBuilds:  db.markedBuildsSnapshot(),
					adminLookups:  db.adminLookupsSnapshot(),
					notifications: gotNotifs,
				}
			})
		}

		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("batch vs fallback parity mismatch:\nbatch:    %+v\nfallback: %+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})

	t.Run("NilNotifier_StillMarksNotifiedInWritableTenantTx", func(t *testing.T) {
		t.Parallel()
		type outcome struct {
			tenantScopes []store.Scope
			markedBuilds []string
			adminLookups []string
			notifCount   int
		}
		results := make(map[string]outcome, 2)

		for _, mode := range rolloutNotifyStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &rolloutNotifyFakeDB{failedBuilds: builds[:2]}
				st, base := mode.make(db)
				svc := newRolloutNotifyTestService(st, nil)

				if err := svc.notifyFailedAutoBuilds(context.Background(), now); err != nil {
					t.Fatalf("notifyFailedAutoBuilds: %v", err)
				}

				assertPlatformReadBatchCalls(t, base, mode, 1, "-- name: ListUnnotifiedFailedAutoBuilds :many", true)
				var tenantWriteScopes []store.Scope
				if mode.usesBatch {
					tenantWriteScopes = append([]store.Scope(nil), base.withScopeScopes...)
				} else {
					tenantWriteScopes = append([]store.Scope(nil), base.withScopeScopes[1:]...)
				}
				wantTenantScopes := []store.Scope{
					{TenantID: "tnt_a", ReadOnly: false},
					{TenantID: "tnt_b", ReadOnly: false},
				}
				if !reflect.DeepEqual(tenantWriteScopes, wantTenantScopes) {
					t.Fatalf("tenantWriteScopes = %+v, want %+v", tenantWriteScopes, wantTenantScopes)
				}
				if got := db.markedBuildsSnapshot(); !slices.Equal(got, []string{"tnt_a/bld_a1", "tnt_b/bld_b1"}) {
					t.Fatalf("markedBuilds = %v", got)
				}
				if got := db.adminLookupsSnapshot(); len(got) != 0 {
					t.Fatalf("adminLookups = %v, want empty when notifier is nil", got)
				}
				if got := db.notificationsSnapshot(); len(got) != 0 {
					t.Fatalf("notifications = %+v, want empty when notifier is nil", got)
				}

				results[mode.name] = outcome{
					tenantScopes: tenantWriteScopes,
					markedBuilds: db.markedBuildsSnapshot(),
					adminLookups: db.adminLookupsSnapshot(),
					notifCount:   len(db.notificationsSnapshot()),
				}
			})
		}

		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("batch vs fallback parity mismatch:\nbatch:    %+v\nfallback: %+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})
}

func BenchmarkSweepBlocked(b *testing.B) {
	const simulatedRTT = 5 * time.Millisecond
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	ctx := context.Background()

	scenarios := []struct {
		name       string
		candidates []sqlc.AgentInstance
		wantPages  int64
	}{
		{
			name:       "EmptyPage_1Page",
			candidates: nil,
			wantPages:  1,
		},
		{
			name:       "MultiPage_3Pages",
			candidates: makeBlockedCandidates(2 * runtimeRolloutBatch),
			wantPages:  3,
		},
	}

	rttLabel := func(n int64) string {
		if n == 1 {
			return "1RTT"
		}
		return fmt.Sprintf("%dRTTs", n)
	}

	for _, sc := range scenarios {
		b.Run(sc.name, func(b *testing.B) {
			modes := []struct {
				name  string
				batch bool
			}{
				{
					name:  fmt.Sprintf("5msRTT/Before_FallbackWithScope_%s", rttLabel(sc.wantPages*3)),
					batch: false,
				},
				{
					name:  fmt.Sprintf("5msRTT/After_WithScopeReadBatch_%s", rttLabel(sc.wantPages)),
					batch: true,
				},
			}

			for _, tc := range modes {
				b.Run(tc.name, func(b *testing.B) {
					db := &rolloutNotifyFakeDB{
						skipHistory:       true,
						blockedCandidates: sc.candidates,
					}
					var (
						st   Store
						base *rolloutNotifyBaseStore
					)
					if tc.batch {
						bs := &rolloutNotifyBatchStore{
							rolloutNotifyBaseStore: rolloutNotifyBaseStore{
								db:          db,
								rttDelay:    simulatedRTT,
								skipHistory: true,
							},
						}
						st, base = bs, &bs.rolloutNotifyBaseStore
					} else {
						fs := &rolloutNotifyFallbackStore{
							rolloutNotifyBaseStore: rolloutNotifyBaseStore{
								db:          db,
								rttDelay:    simulatedRTT,
								skipHistory: true,
							},
						}
						st, base = fs, &fs.rolloutNotifyBaseStore
					}
					svc := newRolloutNotifyTestService(st, nil)

					b.ResetTimer()
					for range b.N {
						if err := svc.sweepBlocked(ctx, now); err != nil {
							b.Fatalf("sweepBlocked: %v", err)
						}
					}
					b.StopTimer()
					b.ReportMetric(float64(base.readRTTs.Load())/float64(b.N), "read_rtts/op")
					b.ReportMetric(float64(db.blockedListCallsN.Load())/float64(b.N), "pages/op")
					b.ReportMetric(float64(base.batchCalls.Load())/float64(b.N), "batch_calls/op")
					b.ReportMetric(float64(base.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
				})
			}
		})
	}
}

func BenchmarkNotifyFailedAutoBuilds(b *testing.B) {
	const simulatedRTT = 5 * time.Millisecond
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	ctx := context.Background()

	modes := []struct {
		name  string
		batch bool
	}{
		{name: "EmptyIdleTick/5msRTT/Before_FallbackWithScope_3RTTs", batch: false},
		{name: "EmptyIdleTick/5msRTT/After_WithScopeReadBatch_1RTT", batch: true},
	}

	for _, tc := range modes {
		b.Run(tc.name, func(b *testing.B) {
			db := &rolloutNotifyFakeDB{skipHistory: true}
			var (
				st   Store
				base *rolloutNotifyBaseStore
			)
			if tc.batch {
				bs := &rolloutNotifyBatchStore{
					rolloutNotifyBaseStore: rolloutNotifyBaseStore{
						db:          db,
						rttDelay:    simulatedRTT,
						skipHistory: true,
					},
				}
				st, base = bs, &bs.rolloutNotifyBaseStore
			} else {
				fs := &rolloutNotifyFallbackStore{
					rolloutNotifyBaseStore: rolloutNotifyBaseStore{
						db:          db,
						rttDelay:    simulatedRTT,
						skipHistory: true,
					},
				}
				st, base = fs, &fs.rolloutNotifyBaseStore
			}
			svc := newRolloutNotifyTestService(st, nil)

			b.ResetTimer()
			for range b.N {
				if err := svc.notifyFailedAutoBuilds(ctx, now); err != nil {
					b.Fatalf("notifyFailedAutoBuilds: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(base.readRTTs.Load())/float64(b.N), "read_rtts/op")
			b.ReportMetric(float64(db.failedBuildsCallsN.Load())/float64(b.N), "reads/op")
			b.ReportMetric(float64(base.batchCalls.Load())/float64(b.N), "batch_calls/op")
			b.ReportMetric(float64(base.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
		})
	}
}
