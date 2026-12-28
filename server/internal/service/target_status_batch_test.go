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
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type targetBatchStubDriver struct{}

func (targetBatchStubDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{Egress: provider.EgressTunnel}
}

func (targetBatchStubDriver) Check(context.Context, sandbox.Target) provider.SandboxCheck {
	return provider.SandboxCheck{}
}

type targetBatchClock struct{ now time.Time }

func (c targetBatchClock) Now() time.Time { return c.now }

type targetBatchKey struct {
	tenantID string
	targetID string
}

type targetBatchScalarRows[T any] struct {
	rows []T
	idx  int
}

func (*targetBatchScalarRows[T]) Close()                                       {}
func (*targetBatchScalarRows[T]) Err() error                                   { return nil }
func (*targetBatchScalarRows[T]) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*targetBatchScalarRows[T]) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*targetBatchScalarRows[T]) RawValues() [][]byte                          { return nil }
func (*targetBatchScalarRows[T]) Conn() *pgx.Conn                              { return nil }
func (*targetBatchScalarRows[T]) TypeMap() *pgtype.Map                         { return nil }
func (r *targetBatchScalarRows[T]) Next() bool                                 { r.idx++; return r.idx < len(r.rows) }
func (r *targetBatchScalarRows[T]) Values() ([]any, error)                     { return nil, nil }
func (r *targetBatchScalarRows[T]) Scan(dest ...any) error {
	if len(dest) != 1 {
		return fmt.Errorf("scalar scan dest len %d != 1", len(dest))
	}
	dv := reflect.ValueOf(dest[0])
	if dv.Kind() != reflect.Pointer {
		return errors.New("scalar scan dest is not pointer")
	}
	dv.Elem().Set(reflect.ValueOf(r.rows[r.idx]))
	return nil
}

type targetBatchFakeDB struct {
	mu sync.Mutex

	targetsByTenant     map[string][]sqlc.ExecutionTarget
	grantedPoolByTenant map[string][]sqlc.ExecutionTarget
	visibleByUser       map[string][]sqlc.ExecutionTarget
	nodesByTarget       map[targetBatchKey][]sqlc.TargetNode
	k8sByTarget         map[targetBatchKey]sqlc.TargetK8sCredential
	sandboxByTarget     map[targetBatchKey]sqlc.TargetSandboxConfig
	assignmentsByTarget map[targetBatchKey][]string
	templatesByTarget   map[targetBatchKey][]sqlc.SandboxTemplate
	runningByTarget     map[targetBatchKey]int64
	otherEntryByTarget  map[targetBatchKey]int64
	pendingByTarget     map[targetBatchKey]int64
	projectRolesByUser  map[string][]sqlc.ListProjectRolesOfUserRow
	securityPolicy      map[string][]byte
	inAnyProject        map[string]bool
	relaySettingsRaw    []byte
	tenantAllowsRelay   map[string]bool
	tenantRelayMissing  map[string]bool
	driverSettingsRaw   []byte

	skipHistory           bool
	queries               atomic.Int64
	queryNames            []string
	otherEntryCheckedWith []string
}

func newTargetBatchFakeDB() *targetBatchFakeDB {
	return &targetBatchFakeDB{
		targetsByTenant:     map[string][]sqlc.ExecutionTarget{},
		grantedPoolByTenant: map[string][]sqlc.ExecutionTarget{},
		visibleByUser:       map[string][]sqlc.ExecutionTarget{},
		nodesByTarget:       map[targetBatchKey][]sqlc.TargetNode{},
		k8sByTarget:         map[targetBatchKey]sqlc.TargetK8sCredential{},
		sandboxByTarget:     map[targetBatchKey]sqlc.TargetSandboxConfig{},
		assignmentsByTarget: map[targetBatchKey][]string{},
		templatesByTarget:   map[targetBatchKey][]sqlc.SandboxTemplate{},
		runningByTarget:     map[targetBatchKey]int64{},
		otherEntryByTarget:  map[targetBatchKey]int64{},
		pendingByTarget:     map[targetBatchKey]int64{},
		projectRolesByUser:  map[string][]sqlc.ListProjectRolesOfUserRow{},
		securityPolicy:      map[string][]byte{},
		inAnyProject:        map[string]bool{},
		relaySettingsRaw:    []byte(`{"platform_entry_chooser":"by_plan"}`),
		tenantAllowsRelay:   map[string]bool{},
		tenantRelayMissing:  map[string]bool{},
		driverSettingsRaw:   []byte(`{"offered_drivers":["e2b","opensandbox"]}`),
	}
}

func targetBatchQueryName(sql string) string {
	const prefix = "-- name: "
	idx := strings.Index(sql, prefix)
	if idx < 0 {
		return sql
	}
	rest := sql[idx+len(prefix):]
	if sp := strings.IndexAny(rest, " \t\n"); sp >= 0 {
		return rest[:sp]
	}
	return rest
}

func (db *targetBatchFakeDB) recordQuery(name string) {
	db.queries.Add(1)
	if !db.skipHistory {
		db.mu.Lock()
		db.queryNames = append(db.queryNames, name)
		db.mu.Unlock()
	}
}

func (db *targetBatchFakeDB) countQuery(name string) int {
	db.mu.Lock()
	defer db.mu.Unlock()
	n := 0
	for _, q := range db.queryNames {
		if q == name {
			n++
		}
	}
	return n
}

func (db *targetBatchFakeDB) resetCounters() {
	db.queries.Store(0)
	db.mu.Lock()
	db.queryNames = nil
	db.otherEntryCheckedWith = nil
	db.mu.Unlock()
}

func (db *targetBatchFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("OK"), nil
}

func (db *targetBatchFakeDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	name := targetBatchQueryName(sql)
	db.recordQuery(name)

	switch name {
	case "ListTargets":
		tid := args[0].(string)
		return &structRows[sqlc.ExecutionTarget]{rows: slices.Clone(db.targetsByTenant[tid]), idx: -1}, nil

	case "ListGrantedPoolTargets":
		tid := args[0].(string)
		if tid == ids.PoolTenant {
			return &structRows[sqlc.ExecutionTarget]{rows: nil, idx: -1}, nil
		}
		return &structRows[sqlc.ExecutionTarget]{rows: slices.Clone(db.grantedPoolByTenant[tid]), idx: -1}, nil

	case "ListVisibleTargets":
		targetID, _ := args[0].(pgtype.Text)
		tid := args[1].(string)
		userID, _ := args[3].(pgtype.Text)
		var out []sqlc.ExecutionTarget
		for _, t := range db.visibleByUser[tid+":"+userID.String] {
			if targetID.Valid && t.ID != targetID.String {
				continue
			}
			out = append(out, t)
		}
		return &structRows[sqlc.ExecutionTarget]{rows: out, idx: -1}, nil

	case "ListTargetNodes":
		tid, targetID := args[0].(string), args[1].(string)
		return &structRows[sqlc.TargetNode]{rows: slices.Clone(db.nodesByTarget[targetBatchKey{tid, targetID}]), idx: -1}, nil

	case "ListTargetNodesByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.TargetNode
		for _, id := range targetIDs {
			out = append(out, db.nodesByTarget[targetBatchKey{tid, id}]...)
		}
		return &structRows[sqlc.TargetNode]{rows: out, idx: -1}, nil

	case "ListTargetK8sCredentialsByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.TargetK8sCredential
		for _, id := range targetIDs {
			if c, ok := db.k8sByTarget[targetBatchKey{tid, id}]; ok {
				out = append(out, c)
			}
		}
		return &structRows[sqlc.TargetK8sCredential]{rows: out, idx: -1}, nil

	case "ListTargetSandboxConfigsByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.TargetSandboxConfig
		for _, id := range targetIDs {
			if c, ok := db.sandboxByTarget[targetBatchKey{tid, id}]; ok {
				out = append(out, c)
			}
		}
		return &structRows[sqlc.TargetSandboxConfig]{rows: out, idx: -1}, nil

	case "ListTargetSandboxReadinessByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.ListTargetSandboxReadinessByTargetsRow
		for _, id := range targetIDs {
			if c, ok := db.sandboxByTarget[targetBatchKey{tid, id}]; ok {
				out = append(out, sqlc.ListTargetSandboxReadinessByTargetsRow{
					TargetID:      c.TargetID,
					Driver:        c.Driver,
					Healthy:       c.Healthy,
					HasCredential: len(c.CredentialEnc) > 0 || c.KeyLast4 != "",
				})
			}
		}
		return &structRows[sqlc.ListTargetSandboxReadinessByTargetsRow]{rows: out, idx: -1}, nil

	case "ListTargetAssignments":
		tid, targetID := args[0].(string), args[1].(string)
		return &targetBatchScalarRows[string]{rows: slices.Clone(db.assignmentsByTarget[targetBatchKey{tid, targetID}]), idx: -1}, nil

	case "ListTargetAssignmentsByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.ListTargetAssignmentsByTargetsRow
		for _, id := range targetIDs {
			for _, pid := range db.assignmentsByTarget[targetBatchKey{tid, id}] {
				out = append(out, sqlc.ListTargetAssignmentsByTargetsRow{TargetID: id, ProjectID: pid})
			}
		}
		return &structRows[sqlc.ListTargetAssignmentsByTargetsRow]{rows: out, idx: -1}, nil

	case "ListSandboxTemplates":
		tid, targetID := args[0].(string), args[1].(string)
		return &structRows[sqlc.SandboxTemplate]{rows: slices.Clone(db.templatesByTarget[targetBatchKey{tid, targetID}]), idx: -1}, nil

	case "ListSandboxTemplatesByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.SandboxTemplate
		for _, id := range targetIDs {
			out = append(out, db.templatesByTarget[targetBatchKey{tid, id}]...)
		}
		return &structRows[sqlc.SandboxTemplate]{rows: out, idx: -1}, nil

	case "CountTargetInstancesByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.CountTargetInstancesByTargetsRow
		for _, id := range targetIDs {
			if n, ok := db.runningByTarget[targetBatchKey{tid, id}]; ok {
				out = append(out, sqlc.CountTargetInstancesByTargetsRow{TargetID: id, Total: n})
			}
		}
		return &structRows[sqlc.CountTargetInstancesByTargetsRow]{rows: out, idx: -1}, nil

	case "CountTargetInstancesOnOtherEntryByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.CountTargetInstancesOnOtherEntryByTargetsRow
		for _, id := range targetIDs {
			if n, ok := db.otherEntryByTarget[targetBatchKey{tid, id}]; ok {
				out = append(out, sqlc.CountTargetInstancesOnOtherEntryByTargetsRow{TargetID: id, Total: n})
			}
		}
		return &structRows[sqlc.CountTargetInstancesOnOtherEntryByTargetsRow]{rows: out, idx: -1}, nil

	case "CountTargetPlatformEgressPendingByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.CountTargetPlatformEgressPendingByTargetsRow
		for _, id := range targetIDs {
			if n, ok := db.pendingByTarget[targetBatchKey{tid, id}]; ok {
				out = append(out, sqlc.CountTargetPlatformEgressPendingByTargetsRow{TargetID: id, Total: n})
			}
		}
		return &structRows[sqlc.CountTargetPlatformEgressPendingByTargetsRow]{rows: out, idx: -1}, nil

	case "ListProjectRolesOfUser":
		tid, userID := args[0].(string), args[1].(string)
		return &structRows[sqlc.ListProjectRolesOfUserRow]{rows: slices.Clone(db.projectRolesByUser[tid+":"+userID]), idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query %q", name)
	}
}

func (db *targetBatchFakeDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return errRow{err: err}
	}
	name := targetBatchQueryName(sql)
	db.recordQuery(name)

	switch name {
	case "GetTarget":
		tid, targetID := args[0].(string), args[1].(string)
		for _, t := range db.targetsByTenant[tid] {
			if t.ID == targetID {
				row := t
				return funcRow{scan: func(dest ...any) error { return scanStructFields(row, dest...) }}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	case "GetTargetK8sCredential":
		tid, targetID := args[0].(string), args[1].(string)
		c, ok := db.k8sByTarget[targetBatchKey{tid, targetID}]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(c, dest...) }}

	case "GetTargetSandboxConfig":
		tid, targetID := args[0].(string), args[1].(string)
		c, ok := db.sandboxByTarget[targetBatchKey{tid, targetID}]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(c, dest...) }}

	case "CountTargetInstances":
		tid, targetID := args[0].(string), args[1].(pgtype.Text).String
		n := db.runningByTarget[targetBatchKey{tid, targetID}]
		return funcRow{scan: func(dest ...any) error { *dest[0].(*int64) = n; return nil }}

	case "CountTargetInstancesOnOtherEntry":
		tid, targetID := args[0].(string), args[1].(pgtype.Text).String
		entry := args[2].(string)
		if !db.skipHistory {
			db.mu.Lock()
			db.otherEntryCheckedWith = append(db.otherEntryCheckedWith, entry)
			db.mu.Unlock()
		}
		n := db.otherEntryByTarget[targetBatchKey{tid, targetID}]
		return funcRow{scan: func(dest ...any) error { *dest[0].(*int64) = n; return nil }}

	case "CountTargetPlatformEgressPending":
		tid, targetID := args[0].(string), args[1].(string)
		n := db.pendingByTarget[targetBatchKey{tid, targetID}]
		return funcRow{scan: func(dest ...any) error { *dest[0].(*int64) = n; return nil }}

	case "GetRelaySettings":
		raw := db.relaySettingsRaw
		return funcRow{scan: func(dest ...any) error { *dest[0].(*[]byte) = raw; return nil }}

	case "TenantAllowsRelay":
		tid := args[0].(string)
		if db.tenantRelayMissing[tid] {
			return errRow{err: pgx.ErrNoRows}
		}
		ok := db.tenantAllowsRelay[tid]
		return funcRow{scan: func(dest ...any) error { *dest[0].(*bool) = ok; return nil }}

	case "GetSandboxDriverSettings":
		raw := db.driverSettingsRaw
		return funcRow{scan: func(dest ...any) error { *dest[0].(*[]byte) = raw; return nil }}

	case "GetTenantSecurityPolicy":
		tid := args[0].(string)
		raw := db.securityPolicy[tid]
		if len(raw) == 0 {
			raw = []byte(`{}`)
		}
		return funcRow{scan: func(dest ...any) error { *dest[0].(*[]byte) = raw; return nil }}

	case "UserInAnyProject":
		tid, userID := args[0].(string), args[1].(string)
		ok := db.inAnyProject[tid+":"+userID]
		return funcRow{scan: func(dest ...any) error { *dest[0].(*bool) = ok; return nil }}

	default:
		return errRow{err: fmt.Errorf("unexpected QueryRow %q", name)}
	}
}

var errTargetBatchQueued = errors.New("test: sqlc query queued into target read batch")

type targetCapturedQuery struct {
	sql  string
	args []any
}

type targetCaptureDBTX struct {
	queries []targetCapturedQuery
}

func (c *targetCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, targetCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errTargetBatchQueued
}

func (c *targetCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, targetCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errTargetBatchQueued
}

func (c *targetCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, targetCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return targetCaptureRow{}
}

type targetCaptureRow struct{}

func (targetCaptureRow) Scan(_ ...any) error { return errTargetBatchQueued }

type targetReplayDBTX struct {
	db       *targetBatchFakeDB
	captured []targetCapturedQuery
	used     int
}

func (r *targetReplayDBTX) next() (targetCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return targetCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *targetReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.next()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *targetReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.next()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *targetReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.next()
	if err != nil {
		return errRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type targetCountingDBTX struct {
	db     *targetBatchFakeDB
	onCall func()
}

func (c *targetCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *targetCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *targetCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type targetFakeTx struct {
	pgx.Tx
	store *targetBatchBaseStore
}

func (t *targetFakeTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	t.store.addRTT(1)
	return t.store.db.Exec(ctx, sql, args...)
}

func (t *targetFakeTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	t.store.addRTT(1)
	return t.store.db.Query(ctx, sql, args...)
}

func (t *targetFakeTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	t.store.addRTT(1)
	return t.store.db.QueryRow(ctx, sql, args...)
}

func (t *targetFakeTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	t.store.addRTT(1)
	t.store.txBatches.Add(1)
	return &targetFakeBatchResults{
		ctx:     ctx,
		db:      t.store.db,
		queries: b.QueuedQueries,
	}
}

type targetFakeBatchResults struct {
	pgx.BatchResults
	ctx     context.Context
	db      *targetBatchFakeDB
	queries []*pgx.QueuedQuery
	idx     int
}

func (r *targetFakeBatchResults) next() (*pgx.QueuedQuery, error) {
	if r.idx >= len(r.queries) {
		return nil, fmt.Errorf("batch results exhausted (%d)", len(r.queries))
	}
	q := r.queries[r.idx]
	r.idx++
	return q, nil
}

func (r *targetFakeBatchResults) Exec() (pgconn.CommandTag, error) {
	q, err := r.next()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(r.ctx, q.SQL, q.Arguments...)
}

func (r *targetFakeBatchResults) Query() (pgx.Rows, error) {
	q, err := r.next()
	if err != nil {
		return nil, err
	}
	return r.db.Query(r.ctx, q.SQL, q.Arguments...)
}

func (r *targetFakeBatchResults) QueryRow() pgx.Row {
	q, err := r.next()
	if err != nil {
		return errRow{err: err}
	}
	return r.db.QueryRow(r.ctx, q.SQL, q.Arguments...)
}

func (r *targetFakeBatchResults) Close() error { return nil }

type targetBatchBaseStore struct {
	db             *targetBatchFakeDB
	rttDelay       time.Duration
	skipHistory    bool
	txPassNil      bool
	mu             sync.Mutex
	withScopes     []store.Scope
	withTxScopes   []store.Scope
	readBatchScope []store.Scope

	txs         atomic.Int64
	rtts        atomic.Int64
	readBatches atomic.Int64
	txBatches   atomic.Int64
}

func (s *targetBatchBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *targetBatchBaseStore) resetCounters() {
	s.db.resetCounters()
	s.txs.Store(0)
	s.rtts.Store(0)
	s.readBatches.Store(0)
	s.txBatches.Store(0)
	s.mu.Lock()
	s.withScopes = nil
	s.withTxScopes = nil
	s.readBatchScope = nil
	s.mu.Unlock()
}

func (s *targetBatchBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *targetBatchBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *targetBatchBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.txs.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopes = append(s.withScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&targetCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

func (s *targetBatchBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.txs.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withTxScopes = append(s.withTxScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(2)
	var err error
	if s.txPassNil {
		err = fn(sqlc.New(&targetCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}), nil)
	} else {
		tx := &targetFakeTx{store: s}
		err = fn(sqlc.New(tx), tx)
	}
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

type targetBatchFallbackStore struct {
	targetBatchBaseStore
}

type targetBatchStore struct {
	targetBatchBaseStore
}

func (s *targetBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	capDB := &targetCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errTargetBatchQueued) {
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
	s.txs.Add(1)
	s.readBatches.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.readBatchScope = append(s.readBatchScope, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)

	repDB := &targetReplayDBTX{db: s.db, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		usedBefore := repDB.used
		if err := step(repQ); err != nil {
			return err
		}
		if consumed := repDB.used - usedBefore; consumed != capturedCounts[i] {
			return fmt.Errorf("store.WithScopeReadBatch: step %d consumed %d queries, want %d", i, consumed, capturedCounts[i])
		}
	}
	return nil
}

func targetBatchCtx(userID string, superAdmin bool, tenantID, role string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID, IsSuperAdmin: superAdmin})
	return tenant.With(ctx, tenant.Scope{TenantID: tenantID, Slug: "acme", Status: "active", Role: role, SuperAdmin: superAdmin})
}

func makeTargetBatchService(st Store, now time.Time) *TargetService {
	svc := NewTargetService(st, nil, targetBatchClock{now: now}, InstallInfo{
		Relay: PlatformAddrs{Enroll: "relay.example.com:443"},
	}, nil)
	svc.SetSandboxDrivers(map[string]SandboxDriver{
		"e2b":         targetBatchStubDriver{},
		"opensandbox": targetBatchStubDriver{},
	})
	return svc
}

func makeTestExecutionTarget(tenantID, id, name, typ, accessMode, visibility string, labels []byte, created time.Time) sqlc.ExecutionTarget {
	if labels == nil {
		labels = []byte(`{"env":"prod"}`)
	}
	return sqlc.ExecutionTarget{
		ID:              id,
		TenantID:        tenantID,
		Name:            name,
		Type:            typ,
		Visibility:      visibility,
		MinSandboxLevel: "standard",
		Labels:          labels,
		Config:          []byte(`{}`),
		CreatedAt:       pgtype.Timestamptz{Time: created, Valid: true},
		UpdatedAt:       pgtype.Timestamptz{Time: created, Valid: true},
		AccessMode:      accessMode,
		Role:            "instances",
	}
}

func makeTestNode(tenantID, targetID, nodeID, hostname, fwStatus string, hb time.Time, cordoned bool) sqlc.TargetNode {
	return sqlc.TargetNode{
		ID:              nodeID,
		TenantID:        tenantID,
		TargetID:        targetID,
		Hostname:        hostname,
		AgentVersion:    "1.0.0",
		Os:              "linux",
		Arch:            "amd64",
		FirewallHealthy: fwStatus == "healthy",
		FirewallStatus:  fwStatus,
		Cordoned:        cordoned,
		LastHeartbeatAt: pgtype.Timestamptz{Time: hb, Valid: !hb.IsZero()},
		CreatedAt:       pgtype.Timestamptz{Time: hb.Add(-time.Hour), Valid: !hb.IsZero()},
	}
}

func makeTestSandboxConfig(tenantID, targetID, driver, entry string, credEnc []byte, last4 string, healthy bool) sqlc.TargetSandboxConfig {
	return sqlc.TargetSandboxConfig{
		TargetID:               targetID,
		TenantID:               tenantID,
		Driver:                 driver,
		Hosting:                "saas",
		Endpoint:               "https://api.e2b.dev",
		Region:                 "us-east-1",
		DataProcessor:          "E2B",
		MaxConcurrency:         20,
		CredentialEnc:          credEnc,
		KeyLast4:               last4,
		CheckResult:            []byte(`{}`),
		Healthy:                healthy,
		PlatformEntry:          entry,
		PlatformEntryMigration: domain.PlatformEntryKeepUntilRebuild,
		EgressMode:             domain.SandboxEgressModeTunnel,
		Options:                []byte(`{}`),
		Settings:               []byte(`{}`),
		ExtraOptions:           []byte(`{}`),
		ConfigurationRevision:  3,
	}
}

func TestTargetListNodesReadBatchAndVisibility(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	freshHB := now.Add(-15 * time.Second)
	staleHB := now.Add(-10 * time.Minute)

	setupDB := func() *targetBatchFakeDB {
		db := newTargetBatchFakeDB()
		ownTgt := makeTestExecutionTarget("tnt_acme", "tgt_own", "own-docker", "docker", AccessModeAgent, "tenant", []byte(`{invalid-json`), now)
		poolTgt := makeTestExecutionTarget(ids.PoolTenant, "tgt_pool", "pool-docker", "docker", AccessModeAgent, "tenant", []byte(`{"tier":"pool"}`), now)
		db.targetsByTenant["tnt_acme"] = []sqlc.ExecutionTarget{ownTgt}
		db.targetsByTenant[ids.PoolTenant] = []sqlc.ExecutionTarget{poolTgt}
		db.grantedPoolByTenant["tnt_acme"] = []sqlc.ExecutionTarget{poolTgt}
		db.visibleByUser["tnt_acme:usr_mem"] = []sqlc.ExecutionTarget{ownTgt, poolTgt}
		db.nodesByTarget[targetBatchKey{"tnt_acme", "tgt_own"}] = []sqlc.TargetNode{
			makeTestNode("tnt_acme", "tgt_own", "nod_1", "host-1", "healthy", freshHB, false),
			makeTestNode("tnt_acme", "tgt_own", "nod_2", "host-2", "unhealthy", staleHB, false),
		}
		db.nodesByTarget[targetBatchKey{ids.PoolTenant, "tgt_pool"}] = []sqlc.TargetNode{
			makeTestNode(ids.PoolTenant, "tgt_pool", "nod_pool_1", "pool-host-1", "healthy", freshHB, false),
		}
		db.inAnyProject["tnt_acme:usr_mem"] = true
		db.inAnyProject["tnt_acme:usr_hidden"] = false
		return db
	}

	forbiddenQueries := []string{
		"ListTargetAssignments",
		"ListProjectRolesOfUser",
		"GetTargetSandboxConfig",
		"GetTargetK8sCredential",
		"CountTargetInstances",
		"ListSandboxTemplates",
		"CountTargetInstancesOnOtherEntry",
		"CountTargetPlatformEgressPending",
		"GetRelaySettings",
		"TenantAllowsRelay",
		"GetSandboxDriverSettings",
	}

	for _, mode := range []string{"batched", "fallback"} {
		t.Run(mode, func(t *testing.T) {
			db := setupDB()
			var (
				st   Store
				base *targetBatchBaseStore
			)
			if mode == "batched" {
				bs := &targetBatchStore{targetBatchBaseStore: targetBatchBaseStore{db: db}}
				st, base = bs, &bs.targetBatchBaseStore
			} else {
				fs := &targetBatchFallbackStore{targetBatchBaseStore: targetBatchBaseStore{db: db, txPassNil: true}}
				st, base = fs, &fs.targetBatchBaseStore
			}
			svc := makeTargetBatchService(st, now)
			adminCtx := targetBatchCtx("usr_admin", false, "tnt_acme", authz.TenantAdmin)
			poolAdminCtx := targetBatchCtx("usr_root", true, ids.PoolTenant, "")
			memberCtx := targetBatchCtx("usr_mem", false, "tnt_acme", authz.Member)

			t.Run("admin own target 1 RTT skips labels and sandbox", func(t *testing.T) {
				base.resetCounters()
				nodes, err := svc.ListNodes(adminCtx, "tgt_own")
				if err != nil {
					t.Fatalf("ListNodes(own): %v", err)
				}
				if len(nodes) != 2 || nodes[0].ID != "nod_1" || nodes[0].Status != domain.NodeReady || nodes[1].Status != domain.NodeNotReady {
					t.Fatalf("unexpected nodes: %+v", nodes)
				}
				if mode == "batched" {
					if got := base.rtts.Load(); got != 1 {
						t.Fatalf("admin own ListNodes rtts = %d, want 1", got)
					}
					if len(base.readBatchScope) != 1 || !base.readBatchScope[0].ReadOnly || base.readBatchScope[0].TenantID != "tnt_acme" {
						t.Fatalf("unexpected readBatchScope: %+v", base.readBatchScope)
					}
				} else if len(base.withScopes) != 1 || !base.withScopes[0].ReadOnly {
					t.Fatalf("fallback scope must be ReadOnly: %+v", base.withScopes)
				}
				for _, q := range forbiddenQueries {
					if c := db.countQuery(q); c != 0 {
						t.Fatalf("ListNodes executed forbidden query %s (%d times)", q, c)
					}
				}
			})

			t.Run("pool tenant admin sees own pool nodes unredacted in 1 RTT", func(t *testing.T) {
				base.resetCounters()
				nodes, err := svc.ListNodes(poolAdminCtx, "tgt_pool")
				if err != nil {
					t.Fatalf("ListNodes(pool tenant): %v", err)
				}
				if len(nodes) != 1 || nodes[0].ID != "nod_pool_1" {
					t.Fatalf("expected pool nodes for pool tenant, got %+v", nodes)
				}
				if mode == "batched" && base.rtts.Load() != 1 {
					t.Fatalf("pool tenant admin ListNodes rtts = %d, want 1", base.rtts.Load())
				}
				if db.countQuery("ListGrantedPoolTargets") != 0 {
					t.Fatalf("pool tenant should skip ListGrantedPoolTargets")
				}
			})

			t.Run("admin granted pool target hides nodes for non-pool tenant", func(t *testing.T) {
				base.resetCounters()
				nodes, err := svc.ListNodes(adminCtx, "tgt_pool")
				if err != nil {
					t.Fatalf("ListNodes(granted pool): %v", err)
				}
				if nodes == nil || len(nodes) != 0 {
					t.Fatalf("granted pool target must return empty non-nil nodes, got %#v", nodes)
				}
				if mode == "batched" && base.rtts.Load() != 1 {
					t.Fatalf("admin granted pool ListNodes rtts = %d, want 1", base.rtts.Load())
				}
			})

			t.Run("admin missing target returns NotFound", func(t *testing.T) {
				base.resetCounters()
				_, err := svc.ListNodes(adminCtx, "tgt_missing")
				if errs.From(err).Code != errs.CodeNotFound {
					t.Fatalf("err = %v, want NOT_FOUND", err)
				}
				if mode == "batched" && base.rtts.Load() != 1 {
					t.Fatalf("admin missing ListNodes rtts = %d, want 1", base.rtts.Load())
				}
			})

			t.Run("member visible own target 2 RTTs", func(t *testing.T) {
				base.resetCounters()
				nodes, err := svc.ListNodes(memberCtx, "tgt_own")
				if err != nil {
					t.Fatalf("member ListNodes(own): %v", err)
				}
				if len(nodes) != 2 || nodes[0].ID != "nod_1" {
					t.Fatalf("unexpected member nodes: %+v", nodes)
				}
				if mode == "batched" && base.rtts.Load() != 2 {
					t.Fatalf("member visible ListNodes rtts = %d, want 2", base.rtts.Load())
				}
				for _, q := range forbiddenQueries {
					if c := db.countQuery(q); c != 0 {
						t.Fatalf("member ListNodes executed forbidden query %s (%d times)", q, c)
					}
				}
			})

			t.Run("member granted pool target hides nodes in 1 RTT with 0 ListTargetNodes queries", func(t *testing.T) {
				base.resetCounters()
				nodes, err := svc.ListNodes(memberCtx, "tgt_pool")
				if err != nil {
					t.Fatalf("member ListNodes(pool): %v", err)
				}
				if nodes == nil || len(nodes) != 0 {
					t.Fatalf("member granted pool target must return empty non-nil nodes, got %#v", nodes)
				}
				if db.countQuery("ListTargetNodes") != 0 {
					t.Fatalf("member granted pool target must not query ListTargetNodes")
				}
				if mode == "batched" && base.rtts.Load() != 1 {
					t.Fatalf("member granted pool ListNodes rtts = %d, want 1", base.rtts.Load())
				}
			})

			t.Run("member hidden by security policy gets uniform NotFound with 0 node queries", func(t *testing.T) {
				db.securityPolicy["tnt_acme"] = []byte(`{"targets_require_project_membership":true}`)
				defer func() { db.securityPolicy["tnt_acme"] = []byte(`{}`) }()
				db.visibleByUser["tnt_acme:usr_hidden"] = db.targetsByTenant["tnt_acme"]

				base.resetCounters()
				hiddenCtx := targetBatchCtx("usr_hidden", false, "tnt_acme", authz.Member)
				_, err := svc.ListNodes(hiddenCtx, "tgt_own")
				if errs.From(err).Code != errs.CodeNotFound {
					t.Fatalf("hidden member err = %v, want NOT_FOUND", err)
				}
				if db.countQuery("ListTargetNodes") != 0 {
					t.Fatalf("hidden member must execute 0 ListTargetNodes queries (got %d)", db.countQuery("ListTargetNodes"))
				}
				if mode == "batched" && base.rtts.Load() != 1 {
					t.Fatalf("hidden member ListNodes rtts = %d, want 1", base.rtts.Load())
				}
			})

			t.Run("member unassigned target gets uniform NotFound with 0 node queries", func(t *testing.T) {
				base.resetCounters()
				otherCtx := targetBatchCtx("usr_unassigned", false, "tnt_acme", authz.Member)
				_, err := svc.ListNodes(otherCtx, "tgt_own")
				if errs.From(err).Code != errs.CodeNotFound {
					t.Fatalf("unassigned member err = %v, want NOT_FOUND", err)
				}
				if db.countQuery("ListTargetNodes") != 0 {
					t.Fatalf("unassigned member must execute 0 ListTargetNodes queries (got %d)", db.countQuery("ListTargetNodes"))
				}
				if mode == "batched" && base.rtts.Load() != 1 {
					t.Fatalf("unassigned member ListNodes rtts = %d, want 1", base.rtts.Load())
				}
			})
		})
	}
}

func TestListStatusTargetsAndSystemStatusParity(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	freshHB := now.Add(-20 * time.Second)
	adminCtx := targetBatchCtx("usr_admin", false, "tnt_acme", authz.TenantAdmin)

	t.Run("zero targets returns in 1 RTT", func(t *testing.T) {
		db := newTargetBatchFakeDB()
		bs := &targetBatchStore{targetBatchBaseStore: targetBatchBaseStore{db: db}}
		tgtSvc := makeTargetBatchService(bs, now)
		sysSvc := NewSystemStatusService(stubDBPinger{}, stubQueueChecker{status: ComponentStatusOK}, tgtSvc, SystemStatusConfig{
			ModelGatewayEnabled: true,
		})

		got, err := sysSvc.Get(adminCtx, now)
		if err != nil {
			t.Fatalf("SystemStatusService.Get(empty): %v", err)
		}
		if bs.rtts.Load() != 1 {
			t.Fatalf("empty ListStatusTargets rtts = %d, want 1", bs.rtts.Load())
		}
		if db.countQuery("ListTargetNodesByTargets") != 0 || db.countQuery("ListTargetSandboxReadinessByTargets") != 0 {
			t.Fatalf("empty tenant must skip Stage 2 queries, got %v", db.queryNames)
		}
		if got.Status != ComponentStatusOK {
			t.Fatalf("overall = %q, want ok", got.Status)
		}
		byKey := map[string]SystemStatusItemView{}
		for _, it := range got.Items {
			byKey[it.Key] = it
		}
		if byKey["targets"].Status != ComponentStatusDisabled || *byKey["targets"].TotalCount != 0 || *byKey["targets"].ReadyCount != 0 {
			t.Fatalf("targets item = %+v", byKey["targets"])
		}
		if byKey["egress"].Status != ComponentStatusDisabled {
			t.Fatalf("egress item = %+v", byKey["egress"])
		}
	})

	t.Run("mixed node pool api sandbox exact parity with TargetService.List in 2 RTTs", func(t *testing.T) {
		db := newTargetBatchFakeDB()
		ownDocker := makeTestExecutionTarget("tnt_acme", "tgt_docker", "docker-1", "docker", AccessModeAgent, "projects", nil, now)
		apiOK := makeTestExecutionTarget("tnt_acme", "tgt_api_ok", "k8s-ok", "kubernetes", AccessModeAPI, "tenant", nil, now)
		apiBad := makeTestExecutionTarget("tnt_acme", "tgt_api_bad", "k8s-bad", "kubernetes", AccessModeAPI, "tenant", nil, now)
		sbxReady := makeTestExecutionTarget("tnt_acme", "tgt_sbx_ready", "sbx-ready", "sandbox", AccessModeAgent, "tenant", nil, now)
		sbxPending := makeTestExecutionTarget("tnt_acme", "tgt_sbx_pending", "sbx-pending", "sandbox", AccessModeAgent, "tenant", nil, now)
		sbxUnhealthy := makeTestExecutionTarget("tnt_acme", "tgt_sbx_bad", "sbx-bad", "sandbox", AccessModeAgent, "tenant", nil, now)
		sbxMissing := makeTestExecutionTarget("tnt_acme", "tgt_sbx_missing", "sbx-missing", "sandbox", AccessModeAgent, "tenant", nil, now)
		sbxUnreg := makeTestExecutionTarget("tnt_acme", "tgt_sbx_unreg", "sbx-unreg", "sandbox", AccessModeAgent, "tenant", nil, now)
		poolReady := makeTestExecutionTarget(ids.PoolTenant, "tgt_pool_ready", "pool-ready", "docker", AccessModeAgent, "tenant", nil, now)

		db.targetsByTenant["tnt_acme"] = []sqlc.ExecutionTarget{
			ownDocker, apiOK, apiBad, sbxReady, sbxPending, sbxUnhealthy, sbxMissing, sbxUnreg,
		}
		db.grantedPoolByTenant["tnt_acme"] = []sqlc.ExecutionTarget{poolReady}
		db.nodesByTarget[targetBatchKey{"tnt_acme", "tgt_docker"}] = []sqlc.TargetNode{
			makeTestNode("tnt_acme", "tgt_docker", "nod_d1", "d1", "healthy", freshHB, false),
		}
		db.nodesByTarget[targetBatchKey{"tnt_acme", "tgt_api_ok"}] = []sqlc.TargetNode{
			makeTestNode("tnt_acme", "tgt_api_ok", "nod_k1", "k1", "healthy", freshHB, false),
		}
		db.nodesByTarget[targetBatchKey{"tnt_acme", "tgt_api_bad"}] = []sqlc.TargetNode{
			makeTestNode("tnt_acme", "tgt_api_bad", "nod_k2", "k2", "healthy", freshHB, false),
		}
		db.nodesByTarget[targetBatchKey{ids.PoolTenant, "tgt_pool_ready"}] = []sqlc.TargetNode{
			makeTestNode(ids.PoolTenant, "tgt_pool_ready", "nod_p1", "p1", "unhealthy", freshHB, false),
		}
		db.k8sByTarget[targetBatchKey{"tnt_acme", "tgt_api_ok"}] = sqlc.TargetK8sCredential{
			TenantID: "tnt_acme", TargetID: "tgt_api_ok", Healthy: true,
		}
		db.k8sByTarget[targetBatchKey{"tnt_acme", "tgt_api_bad"}] = sqlc.TargetK8sCredential{
			TenantID: "tnt_acme", TargetID: "tgt_api_bad", Healthy: false,
		}
		db.sandboxByTarget[targetBatchKey{"tnt_acme", "tgt_sbx_ready"}] = makeTestSandboxConfig(
			"tnt_acme", "tgt_sbx_ready", "e2b", domain.PlatformEntryDirect, []byte("sealed-secret"), "", true,
		)
		db.sandboxByTarget[targetBatchKey{"tnt_acme", "tgt_sbx_pending"}] = makeTestSandboxConfig(
			"tnt_acme", "tgt_sbx_pending", "e2b", domain.PlatformEntryDirect, nil, "", true,
		)
		db.sandboxByTarget[targetBatchKey{"tnt_acme", "tgt_sbx_bad"}] = makeTestSandboxConfig(
			"tnt_acme", "tgt_sbx_bad", "e2b", domain.PlatformEntryDirect, []byte("sealed"), "1234", false,
		)
		db.sandboxByTarget[targetBatchKey{"tnt_acme", "tgt_sbx_unreg"}] = makeTestSandboxConfig(
			"tnt_acme", "tgt_sbx_unreg", "unknown_driver", domain.PlatformEntryDirect, []byte("sealed"), "5678", true,
		)
		db.assignmentsByTarget[targetBatchKey{"tnt_acme", "tgt_docker"}] = []string{"prj_1"}
		db.tenantAllowsRelay["tnt_acme"] = true

		for _, mode := range []string{"batched", "fallback"} {
			t.Run(mode, func(t *testing.T) {
				var (
					st   Store
					base *targetBatchBaseStore
				)
				if mode == "batched" {
					bs := &targetBatchStore{targetBatchBaseStore: targetBatchBaseStore{db: db}}
					st, base = bs, &bs.targetBatchBaseStore
				} else {
					fs := &targetBatchFallbackStore{targetBatchBaseStore: targetBatchBaseStore{db: db, txPassNil: true}}
					st, base = fs, &fs.targetBatchBaseStore
				}
				tgtSvc := makeTargetBatchService(st, now)

				listOnly := struct{ TargetStatusLister }{TargetStatusLister: listOnlyWrapper{tgtSvc}}
				sysBaseline := NewSystemStatusService(stubDBPinger{}, stubQueueChecker{status: ComponentStatusOK}, listOnly, SystemStatusConfig{
					ModelGatewayEnabled: true,
				})
				wantStatus, err := sysBaseline.Get(adminCtx, now)
				if err != nil {
					t.Fatalf("baseline SystemStatusService.Get: %v", err)
				}

				base.resetCounters()
				sysFast := NewSystemStatusService(stubDBPinger{}, stubQueueChecker{status: ComponentStatusOK}, tgtSvc, SystemStatusConfig{
					ModelGatewayEnabled: true,
				})
				gotStatus, err := sysFast.Get(adminCtx, now)
				if err != nil {
					t.Fatalf("fast SystemStatusService.Get: %v", err)
				}
				if !reflect.DeepEqual(gotStatus, wantStatus) {
					t.Fatalf("SystemStatus mismatch:\n got: %+v\nwant: %+v", gotStatus, wantStatus)
				}

				byKey := map[string]SystemStatusItemView{}
				for _, it := range gotStatus.Items {
					byKey[it.Key] = it
				}
				if *byKey["targets"].ReadyCount != 4 || *byKey["targets"].TotalCount != 9 || byKey["targets"].Status != ComponentStatusDegraded {
					t.Fatalf("targets item = %+v, want 4/9 degraded", byKey["targets"])
				}
				if byKey["egress"].Status != ComponentStatusOK {
					t.Fatalf("egress = %q, want ok (pool target unhealthy node must be excluded)", byKey["egress"].Status)
				}

				if mode == "batched" && base.rtts.Load() != 2 {
					t.Fatalf("mixed ListStatusTargets rtts = %d, want 2", base.rtts.Load())
				}
				if db.countQuery("ListTargetSandboxReadinessByTargets") != 1 {
					t.Fatalf("expected 1 ListTargetSandboxReadinessByTargets query, got %d", db.countQuery("ListTargetSandboxReadinessByTargets"))
				}
				for _, unused := range []string{
					"ListTargetSandboxConfigsByTargets",
					"ListSandboxTemplatesByTargets",
					"CountTargetInstancesByTargets",
					"CountTargetInstancesOnOtherEntryByTargets",
					"CountTargetPlatformEgressPendingByTargets",
					"ListTargetAssignmentsByTargets",
					"GetSandboxDriverSettings",
					"GetRelaySettings",
					"TenantAllowsRelay",
				} {
					if c := db.countQuery(unused); c != 0 {
						t.Fatalf("ListStatusTargets executed unused query %s (%d times)", unused, c)
					}
				}

				views, err := tgtSvc.ListStatusTargets(adminCtx)
				if err != nil {
					t.Fatalf("ListStatusTargets: %v", err)
				}
				last := views[len(views)-1]
				if last.ID != "tgt_pool_ready" || !last.Pool || last.Status != domain.TargetReady || len(last.Nodes) != 0 || len(last.Labels) != 0 {
					t.Fatalf("pool target view not properly computed-then-redacted: %+v", last)
				}
			})
		}
	})

	t.Run("ListStatusTargets rejects non-admin member", func(t *testing.T) {
		db := newTargetBatchFakeDB()
		bs := &targetBatchStore{targetBatchBaseStore: targetBatchBaseStore{db: db}}
		tgtSvc := makeTargetBatchService(bs, now)
		memberCtx := targetBatchCtx("usr_mem", false, "tnt_acme", authz.Member)
		if _, err := tgtSvc.ListStatusTargets(memberCtx); errs.From(err).Code != errs.CodePermissionDenied {
			t.Fatalf("member ListStatusTargets err = %v, want PERMISSION_DENIED", err)
		}
		if bs.rtts.Load() != 0 {
			t.Fatalf("denied call should execute 0 RTTs, got %d", bs.rtts.Load())
		}
	})
}

type listOnlyWrapper struct {
	svc *TargetService
}

func (w listOnlyWrapper) List(ctx context.Context, projectID string) ([]*TargetView, error) {
	return w.svc.List(ctx, projectID)
}

func TestTargetListAdminUnfilteredReadBatch(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	freshHB := now.Add(-10 * time.Second)
	adminCtx := targetBatchCtx("usr_admin", false, "tnt_acme", authz.TenantAdmin)
	superCtx := targetBatchCtx("usr_root", true, "tnt_acme", "")

	db := newTargetBatchFakeDB()
	own1 := makeTestExecutionTarget("tnt_acme", "tgt_a", "alpha", "docker", AccessModeAgent, "tenant", nil, now)
	own2 := makeTestExecutionTarget("tnt_acme", "tgt_b", "beta-sbx", "sandbox", AccessModeAgent, "projects", nil, now.Add(time.Second))
	pool1 := makeTestExecutionTarget(ids.PoolTenant, "tgt_pool_1", "pool-1", "docker", AccessModeAgent, "tenant", nil, now)
	db.targetsByTenant["tnt_acme"] = []sqlc.ExecutionTarget{own1, own2}
	db.grantedPoolByTenant["tnt_acme"] = []sqlc.ExecutionTarget{pool1}
	db.nodesByTarget[targetBatchKey{"tnt_acme", "tgt_a"}] = []sqlc.TargetNode{makeTestNode("tnt_acme", "tgt_a", "n1", "h1", "healthy", freshHB, false)}
	db.nodesByTarget[targetBatchKey{ids.PoolTenant, "tgt_pool_1"}] = []sqlc.TargetNode{makeTestNode(ids.PoolTenant, "tgt_pool_1", "np1", "hp1", "healthy", freshHB, false)}
	db.sandboxByTarget[targetBatchKey{"tnt_acme", "tgt_b"}] = makeTestSandboxConfig("tnt_acme", "tgt_b", "e2b", domain.PlatformEntryRelay, []byte("enc"), "9999", true)
	db.assignmentsByTarget[targetBatchKey{"tnt_acme", "tgt_b"}] = []string{"prj_1"}
	db.runningByTarget[targetBatchKey{"tnt_acme", "tgt_b"}] = 3
	db.otherEntryByTarget[targetBatchKey{"tnt_acme", "tgt_b"}] = 1
	db.pendingByTarget[targetBatchKey{"tnt_acme", "tgt_b"}] = 2
	db.tenantRelayMissing["tnt_acme"] = true

	bs := &targetBatchStore{targetBatchBaseStore: targetBatchBaseStore{db: db}}
	fs := &targetBatchFallbackStore{targetBatchBaseStore: targetBatchBaseStore{db: db, txPassNil: true}}
	svcBatched := makeTargetBatchService(bs, now)
	svcFallback := makeTargetBatchService(fs, now)

	gotBatched, err := svcBatched.List(adminCtx, "")
	if err != nil {
		t.Fatalf("batched List: %v", err)
	}
	if bs.rtts.Load() != 3 {
		t.Fatalf("batched List (sandbox ByPlan non-super) rtts = %d, want 3", bs.rtts.Load())
	}
	if len(bs.readBatchScope) != 3 {
		t.Fatalf("expected 3 read batches, got %d", len(bs.readBatchScope))
	}
	for i, sc := range bs.readBatchScope {
		if !sc.ReadOnly || sc.TenantID != "tnt_acme" {
			t.Fatalf("batch %d scope = %+v, want ReadOnly tenant tnt_acme", i, sc)
		}
	}
	if db.countQuery("TenantAllowsRelay") != 1 {
		t.Fatalf("expected 1 TenantAllowsRelay query, got %d", db.countQuery("TenantAllowsRelay"))
	}
	if gotIDs := []string{gotBatched[0].ID, gotBatched[1].ID, gotBatched[2].ID}; !slices.Equal(gotIDs, []string{"tgt_a", "tgt_b", "tgt_pool_1"}) {
		t.Fatalf("concatenation order = %v, want [tgt_a tgt_b tgt_pool_1]", gotIDs)
	}
	if gotBatched[1].Sandbox == nil || gotBatched[1].Sandbox.RelaySelectable {
		t.Fatalf("missing TenantAllowsRelay row must yield RelaySelectable=false, got %+v", gotBatched[1].Sandbox)
	}

	gotFallback, err := svcFallback.List(adminCtx, "")
	if err != nil {
		t.Fatalf("fallback List: %v", err)
	}
	if !reflect.DeepEqual(gotBatched, gotFallback) {
		t.Fatalf("batched vs fallback List mismatch:\nbatched: %+v\nfallback: %+v", gotBatched, gotFallback)
	}

	bs.resetCounters()
	gotSuper, err := svcBatched.List(superCtx, "")
	if err != nil {
		t.Fatalf("super List: %v", err)
	}
	if bs.rtts.Load() != 2 {
		t.Fatalf("batched List (super admin) rtts = %d, want 2", bs.rtts.Load())
	}
	if db.countQuery("TenantAllowsRelay") != 0 {
		t.Fatalf("super admin must skip TenantAllowsRelay, got %d", db.countQuery("TenantAllowsRelay"))
	}
	if !gotSuper[1].Sandbox.RelaySelectable {
		t.Fatalf("super admin should have RelaySelectable=true")
	}

	emptyDB := newTargetBatchFakeDB()
	bsEmpty := &targetBatchStore{targetBatchBaseStore: targetBatchBaseStore{db: emptyDB}}
	emptySvc := makeTargetBatchService(bsEmpty, now)
	emptyOut, err := emptySvc.List(adminCtx, "")
	if err != nil {
		t.Fatalf("empty List: %v", err)
	}
	if len(emptyOut) != 0 || bsEmpty.rtts.Load() != 1 {
		t.Fatalf("empty List len=%d rtts=%d, want 0 and 1", len(emptyOut), bsEmpty.rtts.Load())
	}
}

func TestTargetGetSandboxBatchInvariantsAndParity(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	adminCtx := targetBatchCtx("usr_admin", false, "tnt_acme", authz.TenantAdmin)
	superCtx := targetBatchCtx("usr_root", true, "tnt_acme", "")
	memberCtx := targetBatchCtx("usr_mem", false, "tnt_acme", authz.Member)

	t.Run("invalid labels rejected before any sub-queries", func(t *testing.T) {
		db := newTargetBatchFakeDB()
		badTgt := makeTestExecutionTarget("tnt_acme", "tgt_bad_lbl", "bad", "sandbox", AccessModeAgent, "projects", []byte(`{not-json`), now)
		db.targetsByTenant["tnt_acme"] = []sqlc.ExecutionTarget{badTgt}
		bs := &targetBatchStore{targetBatchBaseStore: targetBatchBaseStore{db: db}}
		svc := makeTargetBatchService(bs, now)

		_, err := svc.Get(adminCtx, "tgt_bad_lbl")
		if err == nil || !strings.Contains(err.Error(), "decode labels") {
			t.Fatalf("err = %v, want decode labels error", err)
		}
		if db.countQuery("GetTarget") != 1 {
			t.Fatalf("expected only GetTarget query, got %v", db.queryNames)
		}
		if len(db.queryNames) != 1 {
			t.Fatalf("invalid labels must abort before any DB sub-queries, got %v", db.queryNames)
		}
	})

	t.Run("missing sandbox config returns early NotReady with 0 sandbox sub-queries", func(t *testing.T) {
		db := newTargetBatchFakeDB()
		sbxTgt := makeTestExecutionTarget("tnt_acme", "tgt_sbx_nocfg", "sbx-nocfg", "sandbox", AccessModeAgent, "projects", nil, now)
		db.targetsByTenant["tnt_acme"] = []sqlc.ExecutionTarget{sbxTgt}
		db.assignmentsByTarget[targetBatchKey{"tnt_acme", "tgt_sbx_nocfg"}] = []string{"prj_1", "prj_2"}

		for _, mode := range []string{"batched", "fallback"} {
			t.Run(mode, func(t *testing.T) {
				db.resetCounters()
				var st Store
				var base *targetBatchBaseStore
				if mode == "batched" {
					bs := &targetBatchStore{targetBatchBaseStore: targetBatchBaseStore{db: db}}
					st, base = bs, &bs.targetBatchBaseStore
				} else {
					fs := &targetBatchFallbackStore{targetBatchBaseStore: targetBatchBaseStore{db: db, txPassNil: true}}
					st, base = fs, &fs.targetBatchBaseStore
				}
				svc := makeTargetBatchService(st, now)
				got, err := svc.Get(adminCtx, "tgt_sbx_nocfg")
				if err != nil {
					t.Fatalf("Get(missing sandbox cfg): %v", err)
				}
				if got.Status != domain.TargetNotReady || got.Sandbox != nil {
					t.Fatalf("status=%q sandbox=%+v, want not_ready and nil", got.Status, got.Sandbox)
				}
				if !slices.Equal(got.ProjectIDs, []string{"prj_1", "prj_2"}) {
					t.Fatalf("ProjectIDs = %v, want [prj_1 prj_2]", got.ProjectIDs)
				}
				if len(base.withTxScopes) != 1 || !base.withTxScopes[0].ReadOnly {
					t.Fatalf("Get must use ReadOnly WithScopeTx, got %+v", base.withTxScopes)
				}
				for _, forbidden := range []string{
					"CountTargetInstances",
					"ListSandboxTemplates",
					"CountTargetInstancesOnOtherEntry",
					"CountTargetPlatformEgressPending",
					"GetRelaySettings",
					"TenantAllowsRelay",
					"GetSandboxDriverSettings",
				} {
					if c := db.countQuery(forbidden); c != 0 {
						t.Fatalf("missing sandbox config must not execute %s (got %d)", forbidden, c)
					}
				}
			})
		}
	})

	t.Run("present sandbox config batches view and fillSandbox with ByPlan conditional relay", func(t *testing.T) {
		db := newTargetBatchFakeDB()
		sbxTgt := makeTestExecutionTarget("tnt_acme", "tgt_sbx", "sbx-1", "sandbox", AccessModeAgent, "projects", nil, now)
		db.targetsByTenant["tnt_acme"] = []sqlc.ExecutionTarget{sbxTgt}
		db.visibleByUser["tnt_acme:usr_mem"] = []sqlc.ExecutionTarget{sbxTgt}
		db.sandboxByTarget[targetBatchKey{"tnt_acme", "tgt_sbx"}] = makeTestSandboxConfig(
			"tnt_acme", "tgt_sbx", "e2b", domain.PlatformEntryRelay, []byte("enc-key"), "4242", true,
		)
		db.assignmentsByTarget[targetBatchKey{"tnt_acme", "tgt_sbx"}] = []string{"prj_a", "prj_b"}
		db.projectRolesByUser["tnt_acme:usr_mem"] = []sqlc.ListProjectRolesOfUserRow{{ProjectID: "prj_b", Role: "member"}}
		db.templatesByTarget[targetBatchKey{"tnt_acme", "tgt_sbx"}] = []sqlc.SandboxTemplate{
			{TargetID: "tgt_sbx", TenantID: "tnt_acme", Name: "default", Image: "img:1", CpuCount: 2, MemoryMb: 2048, Status: "ready", UpdatedAt: pgtype.Timestamptz{Time: now, Valid: true}},
		}
		db.runningByTarget[targetBatchKey{"tnt_acme", "tgt_sbx"}] = 4
		db.otherEntryByTarget[targetBatchKey{"tnt_acme", "tgt_sbx"}] = 2
		db.pendingByTarget[targetBatchKey{"tnt_acme", "tgt_sbx"}] = 1

		db.tenantRelayMissing["tnt_acme"] = true
		bs := &targetBatchStore{targetBatchBaseStore: targetBatchBaseStore{db: db}}
		fs := &targetBatchFallbackStore{targetBatchBaseStore: targetBatchBaseStore{db: db, txPassNil: true}}
		svcBatched := makeTargetBatchService(bs, now)
		svcFallback := makeTargetBatchService(fs, now)

		gotBatched, err := svcBatched.Get(adminCtx, "tgt_sbx")
		if err != nil {
			t.Fatalf("batched Get(sandbox): %v", err)
		}
		if gotBatched.Status != domain.TargetReady || gotBatched.Sandbox == nil {
			t.Fatalf("unexpected sandbox view: %+v", gotBatched)
		}
		if gotBatched.Sandbox.RelaySelectable {
			t.Fatalf("missing TenantAllowsRelay row must yield RelaySelectable=false")
		}
		if gotBatched.Sandbox.RunningInstances != 4 || gotBatched.Sandbox.InstancesOnOtherEntry != 2 || gotBatched.Sandbox.EgressPending != 1 || len(gotBatched.Sandbox.Templates) != 1 {
			t.Fatalf("unexpected sandbox metrics: %+v", gotBatched.Sandbox)
		}
		if !slices.Equal(db.otherEntryCheckedWith, []string{domain.PlatformEntryRelay}) {
			t.Fatalf("CountTargetInstancesOnOtherEntry checked with %v, want [%s]", db.otherEntryCheckedWith, domain.PlatformEntryRelay)
		}
		if bs.txBatches.Load() != 2 {
			t.Fatalf("txBatches = %d, want 2", bs.txBatches.Load())
		}
		if bs.rtts.Load() != 7 {
			t.Fatalf("batched Get(sandbox ByPlan non-super) rtts = %d, want 7", bs.rtts.Load())
		}
		if db.countQuery("TenantAllowsRelay") != 1 {
			t.Fatalf("expected 1 TenantAllowsRelay query, got %d", db.countQuery("TenantAllowsRelay"))
		}

		gotFallback, err := svcFallback.Get(adminCtx, "tgt_sbx")
		if err != nil {
			t.Fatalf("fallback Get(sandbox): %v", err)
		}
		if !reflect.DeepEqual(gotBatched, gotFallback) {
			t.Fatalf("batched vs fallback Get mismatch:\nbatched: %+v\nfallback: %+v", gotBatched, gotFallback)
		}

		db.tenantRelayMissing["tnt_acme"] = false
		db.tenantAllowsRelay["tnt_acme"] = true
		bs.resetCounters()
		gotAllowed, err := svcBatched.Get(adminCtx, "tgt_sbx")
		if err != nil {
			t.Fatalf("Get(allowed relay): %v", err)
		}
		if !gotAllowed.Sandbox.RelaySelectable {
			t.Fatalf("expected RelaySelectable=true when plan allows relay")
		}

		bs.resetCounters()
		gotSuper, err := svcBatched.Get(superCtx, "tgt_sbx")
		if err != nil {
			t.Fatalf("Get(super): %v", err)
		}
		if db.countQuery("TenantAllowsRelay") != 0 {
			t.Fatalf("super admin must skip TenantAllowsRelay, got %d", db.countQuery("TenantAllowsRelay"))
		}
		if bs.rtts.Load() != 6 {
			t.Fatalf("batched Get(sandbox super) rtts = %d, want 6", bs.rtts.Load())
		}
		if !gotSuper.Sandbox.RelaySelectable || !gotSuper.Sandbox.PlatformEntryEditable {
			t.Fatalf("super admin should have editable+selectable relay, got %+v", gotSuper.Sandbox)
		}

		bs.resetCounters()
		gotMember, err := svcBatched.Get(memberCtx, "tgt_sbx")
		if err != nil {
			t.Fatalf("Get(member): %v", err)
		}
		if !slices.Equal(gotMember.ProjectIDs, []string{"prj_b"}) {
			t.Fatalf("member ProjectIDs = %v, want [prj_b]", gotMember.ProjectIDs)
		}
		if db.countQuery("ListProjectRolesOfUser") != 1 {
			t.Fatalf("expected 1 ListProjectRolesOfUser query, got %d", db.countQuery("ListProjectRolesOfUser"))
		}
	})

	t.Run("pool target in non-pool tenant redacts nodes and labels after computing status", func(t *testing.T) {
		db := newTargetBatchFakeDB()
		poolTgt := makeTestExecutionTarget(ids.PoolTenant, "tgt_pool", "pool-1", "docker", AccessModeAgent, "tenant", []byte(`{"tier":"shared"}`), now)
		db.grantedPoolByTenant["tnt_acme"] = []sqlc.ExecutionTarget{poolTgt}
		db.nodesByTarget[targetBatchKey{ids.PoolTenant, "tgt_pool"}] = []sqlc.TargetNode{
			makeTestNode(ids.PoolTenant, "tgt_pool", "nod_p1", "p1", "healthy", now.Add(-10*time.Second), false),
		}
		bs := &targetBatchStore{targetBatchBaseStore: targetBatchBaseStore{db: db}}
		svc := makeTargetBatchService(bs, now)

		got, err := svc.Get(adminCtx, "tgt_pool")
		if err != nil {
			t.Fatalf("Get(pool): %v", err)
		}
		if !got.Pool || got.Status != domain.TargetReady || len(got.Nodes) != 0 || len(got.Labels) != 0 {
			t.Fatalf("pool target view = %+v, want Pool=true Status=ready empty Nodes/Labels", got)
		}
		if db.countQuery("ListTargetNodes") != 1 || db.countQuery("ListTargetAssignments") != 0 || db.countQuery("GetTargetSandboxConfig") != 0 {
			t.Fatalf("unexpected queries for pool target Get: %v", db.queryNames)
		}
	})

	t.Run("member hidden by security policy gets uniform NotFound on Get", func(t *testing.T) {
		db := newTargetBatchFakeDB()
		ownTgt := makeTestExecutionTarget("tnt_acme", "tgt_own", "own", "docker", AccessModeAgent, "tenant", nil, now)
		db.targetsByTenant["tnt_acme"] = []sqlc.ExecutionTarget{ownTgt}
		db.visibleByUser["tnt_acme:usr_hidden"] = []sqlc.ExecutionTarget{ownTgt}
		db.securityPolicy["tnt_acme"] = []byte(`{"targets_require_project_membership":true}`)
		db.inAnyProject["tnt_acme:usr_hidden"] = false

		bs := &targetBatchStore{targetBatchBaseStore: targetBatchBaseStore{db: db}}
		svc := makeTargetBatchService(bs, now)
		hiddenCtx := targetBatchCtx("usr_hidden", false, "tnt_acme", authz.Member)

		_, err := svc.Get(hiddenCtx, "tgt_own")
		if errs.From(err).Code != errs.CodeNotFound {
			t.Fatalf("hidden member Get err = %v, want NOT_FOUND", err)
		}
		if db.countQuery("ListTargetNodes") != 0 {
			t.Fatalf("hidden member Get must not query ListTargetNodes")
		}
	})
}

func legacySequentialGetSandbox(ctx context.Context, svc *TargetService, st Store, targetID string) (*TargetView, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	var out *TargetView
	err = st.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		t, err := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: sc.TenantID, ID: targetID})
		if err != nil {
			return notFoundOr(err, "target")
		}
		v, err := newTargetView(t)
		if err != nil {
			return err
		}
		v.Pool = t.TenantID == ids.PoolTenant
		nodes, err := q.ListTargetNodes(ctx, sqlc.ListTargetNodesParams{TenantID: t.TenantID, TargetID: t.ID})
		if err != nil {
			return err
		}
		svc.fillNodes(v, nodes)
		if t.Type == "sandbox" {
			cfg, err := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: t.TenantID, TargetID: t.ID})
			if errors.Is(err, pgx.ErrNoRows) {
				v.Status = domain.TargetNotReady
			} else if err != nil {
				return err
			} else {
				running, err := q.CountTargetInstances(ctx, sqlc.CountTargetInstancesParams{TenantID: t.TenantID, TargetID: text(t.ID), States: domain.RunningStates()})
				if err != nil {
					return err
				}
				templates, err := q.ListSandboxTemplates(ctx, sqlc.ListSandboxTemplatesParams{TenantID: t.TenantID, TargetID: t.ID})
				if err != nil {
					return err
				}
				other, err := q.CountTargetInstancesOnOtherEntry(ctx, sqlc.CountTargetInstancesOnOtherEntryParams{TenantID: t.TenantID, TargetID: text(t.ID), PlatformEntry: cfg.PlatformEntry})
				if err != nil {
					return err
				}
				pending, err := q.CountTargetPlatformEgressPending(ctx, sqlc.CountTargetPlatformEgressPendingParams{TenantID: t.TenantID, TargetID: t.ID})
				if err != nil {
					return err
				}
				editable, selectable, err := svc.entryChoices(ctx, q, t.TenantID)
				if err != nil {
					return err
				}
				offering, err := sandboxDriverSettings(ctx, q)
				if err != nil {
					return err
				}
				svc.applySandboxView(v, cfg, running, templates, other, pending, editable, selectable, offering)
			}
		}
		if t.Visibility == "projects" {
			if v.ProjectIDs, err = q.ListTargetAssignments(ctx, sqlc.ListTargetAssignmentsParams{TenantID: t.TenantID, TargetID: t.ID}); err != nil {
				return err
			}
		}
		own, err := ownProjectFilter(ctx, q, sc.TenantID, p)
		if err != nil {
			return err
		}
		own(v)
		out = v
		return nil
	})
	return out, err
}

func legacyAdminListTargets(ctx context.Context, svc *TargetService, st Store) ([]*TargetView, error) {
	sc, _, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	sc.ReadOnly = true
	var out []*TargetView
	err = st.WithScopeTx(ctx, sc, func(q *sqlc.Queries, tx pgx.Tx) error {
		targets, err := q.ListTargets(ctx, sc.TenantID)
		if err != nil {
			return err
		}
		pool, err := q.ListGrantedPoolTargets(ctx, sc.TenantID)
		if err != nil {
			return err
		}
		targets = append(targets, pool...)
		if len(targets) == 0 {
			out = []*TargetView{}
			return nil
		}
		var (
			ownIDs, apiIDs, sbxIDs, assignIDs, poolIDs []string
			offering                                   domain.SandboxDriverSettings
		)
		for _, t := range targets {
			if t.TenantID == ids.PoolTenant {
				poolIDs = append(poolIDs, t.ID)
				continue
			}
			ownIDs = append(ownIDs, t.ID)
			if t.AccessMode == AccessModeAPI {
				apiIDs = append(apiIDs, t.ID)
			}
			if t.Type == "sandbox" {
				sbxIDs = append(sbxIDs, t.ID)
			}
			if t.Visibility == "projects" {
				assignIDs = append(assignIDs, t.ID)
			}
		}
		nodesByTarget := map[targetBatchKey][]sqlc.TargetNode{}
		k8sByTarget := map[targetBatchKey]sqlc.TargetK8sCredential{}
		assignByTarget := map[targetBatchKey][]string{}
		sbxByTarget := map[targetBatchKey]sqlc.TargetSandboxConfig{}
		tplByTarget := map[targetBatchKey][]sqlc.SandboxTemplate{}
		runByTarget := map[targetBatchKey]int64{}
		otherByTarget := map[targetBatchKey]int64{}
		pendByTarget := map[targetBatchKey]int64{}

		steps := []func(*sqlc.Queries) error{
			func(bq *sqlc.Queries) error {
				rows, err := bq.ListTargetNodesByTargets(ctx, sqlc.ListTargetNodesByTargetsParams{TenantID: sc.TenantID, TargetIds: ownIDs})
				if err != nil {
					return err
				}
				for _, n := range rows {
					nodesByTarget[targetBatchKey{sc.TenantID, n.TargetID}] = append(nodesByTarget[targetBatchKey{sc.TenantID, n.TargetID}], n)
				}
				return nil
			},
		}
		if len(poolIDs) > 0 {
			steps = append(steps, func(bq *sqlc.Queries) error {
				rows, err := bq.ListTargetNodesByTargets(ctx, sqlc.ListTargetNodesByTargetsParams{TenantID: ids.PoolTenant, TargetIds: poolIDs})
				if err != nil {
					return err
				}
				for _, n := range rows {
					nodesByTarget[targetBatchKey{ids.PoolTenant, n.TargetID}] = append(nodesByTarget[targetBatchKey{ids.PoolTenant, n.TargetID}], n)
				}
				return nil
			})
		}
		if len(apiIDs) > 0 {
			steps = append(steps, func(bq *sqlc.Queries) error {
				rows, err := bq.ListTargetK8sCredentialsByTargets(ctx, sqlc.ListTargetK8sCredentialsByTargetsParams{TenantID: sc.TenantID, TargetIds: apiIDs})
				if err != nil {
					return err
				}
				for _, c := range rows {
					k8sByTarget[targetBatchKey{sc.TenantID, c.TargetID}] = c
				}
				return nil
			})
		}
		if len(assignIDs) > 0 {
			steps = append(steps, func(bq *sqlc.Queries) error {
				rows, err := bq.ListTargetAssignmentsByTargets(ctx, sqlc.ListTargetAssignmentsByTargetsParams{TenantID: sc.TenantID, TargetIds: assignIDs})
				if err != nil {
					return err
				}
				for _, r := range rows {
					assignByTarget[targetBatchKey{sc.TenantID, r.TargetID}] = append(assignByTarget[targetBatchKey{sc.TenantID, r.TargetID}], r.ProjectID)
				}
				return nil
			})
		}
		if len(sbxIDs) > 0 {
			steps = append(steps,
				func(bq *sqlc.Queries) (err error) {
					offering, err = sandboxDriverSettings(ctx, bq)
					return err
				},
				func(bq *sqlc.Queries) error {
					rows, err := bq.ListTargetSandboxConfigsByTargets(ctx, sqlc.ListTargetSandboxConfigsByTargetsParams{TenantID: sc.TenantID, TargetIds: sbxIDs})
					if err != nil {
						return err
					}
					for _, c := range rows {
						sbxByTarget[targetBatchKey{sc.TenantID, c.TargetID}] = c
					}
					return nil
				},
				func(bq *sqlc.Queries) error {
					rows, err := bq.CountTargetInstancesByTargets(ctx, sqlc.CountTargetInstancesByTargetsParams{TenantID: sc.TenantID, TargetIds: sbxIDs, States: domain.RunningStates()})
					if err != nil {
						return err
					}
					for _, r := range rows {
						runByTarget[targetBatchKey{sc.TenantID, r.TargetID}] = r.Total
					}
					return nil
				},
				func(bq *sqlc.Queries) error {
					rows, err := bq.ListSandboxTemplatesByTargets(ctx, sqlc.ListSandboxTemplatesByTargetsParams{TenantID: sc.TenantID, TargetIds: sbxIDs})
					if err != nil {
						return err
					}
					for _, tpl := range rows {
						tplByTarget[targetBatchKey{sc.TenantID, tpl.TargetID}] = append(tplByTarget[targetBatchKey{sc.TenantID, tpl.TargetID}], tpl)
					}
					return nil
				},
				func(bq *sqlc.Queries) error {
					rows, err := bq.CountTargetInstancesOnOtherEntryByTargets(ctx, sqlc.CountTargetInstancesOnOtherEntryByTargetsParams{TenantID: sc.TenantID, TargetIds: sbxIDs})
					if err != nil {
						return err
					}
					for _, r := range rows {
						otherByTarget[targetBatchKey{sc.TenantID, r.TargetID}] = r.Total
					}
					return nil
				},
				func(bq *sqlc.Queries) error {
					rows, err := bq.CountTargetPlatformEgressPendingByTargets(ctx, sqlc.CountTargetPlatformEgressPendingByTargetsParams{TenantID: sc.TenantID, TargetIds: sbxIDs})
					if err != nil {
						return err
					}
					for _, r := range rows {
						pendByTarget[targetBatchKey{sc.TenantID, r.TargetID}] = r.Total
					}
					return nil
				},
			)
		}
		if err := store.Batch(ctx, tx, q, steps...); err != nil {
			return err
		}
		var editable, selectable bool
		if len(sbxIDs) > 0 {
			editable, selectable, err = svc.entryChoices(ctx, q, sc.TenantID)
			if err != nil {
				return err
			}
		}
		views := make([]*TargetView, 0, len(targets))
		for _, t := range targets {
			v, err := newTargetView(t)
			if err != nil {
				return err
			}
			v.Pool = t.TenantID == ids.PoolTenant
			k := targetBatchKey{t.TenantID, t.ID}
			svc.fillNodes(v, nodesByTarget[k])
			if v.Pool {
				v.Nodes = []NodeInfo{}
				v.Labels = map[string]string{}
				views = append(views, v)
				continue
			}
			if t.AccessMode == AccessModeAPI {
				c, ok := k8sByTarget[k]
				v.Status = domain.APITargetStatus(v.Status, ok && c.Healthy)
			}
			if t.Type == "sandbox" {
				if cfg, ok := sbxByTarget[k]; !ok {
					v.Status = domain.TargetNotReady
				} else {
					svc.applySandboxView(v, cfg, runByTarget[k], tplByTarget[k], otherByTarget[k], pendByTarget[k], editable, selectable, offering)
				}
			}
			if t.Visibility == "projects" {
				v.ProjectIDs = assignByTarget[k]
			}
			views = append(views, v)
		}
		out = views
		return nil
	})
	return out, err
}

func BenchmarkTargetAndSystemStatusBatch(b *testing.B) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	freshHB := now.Add(-15 * time.Second)
	adminCtx := targetBatchCtx("usr_admin", false, "tnt_acme", authz.TenantAdmin)
	const simRTT = time.Millisecond

	buildFixture := func() (*targetBatchFakeDB, *targetBatchStore, *TargetService) {
		db := newTargetBatchFakeDB()
		db.skipHistory = true
		ownDocker := makeTestExecutionTarget("tnt_acme", "tgt_docker", "docker-1", "docker", AccessModeAgent, "projects", nil, now)
		ownAPI := makeTestExecutionTarget("tnt_acme", "tgt_api", "k8s-1", "kubernetes", AccessModeAPI, "tenant", nil, now)
		ownSbx := makeTestExecutionTarget("tnt_acme", "tgt_sbx", "sbx-1", "sandbox", AccessModeAgent, "projects", nil, now)
		poolTgt := makeTestExecutionTarget(ids.PoolTenant, "tgt_pool", "pool-1", "docker", AccessModeAgent, "tenant", nil, now)

		db.targetsByTenant["tnt_acme"] = []sqlc.ExecutionTarget{ownDocker, ownAPI, ownSbx}
		db.grantedPoolByTenant["tnt_acme"] = []sqlc.ExecutionTarget{poolTgt}
		db.nodesByTarget[targetBatchKey{"tnt_acme", "tgt_docker"}] = []sqlc.TargetNode{
			makeTestNode("tnt_acme", "tgt_docker", "nod_1", "host-1", "healthy", freshHB, false),
		}
		db.nodesByTarget[targetBatchKey{"tnt_acme", "tgt_api"}] = []sqlc.TargetNode{
			makeTestNode("tnt_acme", "tgt_api", "nod_2", "host-2", "healthy", freshHB, false),
		}
		db.nodesByTarget[targetBatchKey{ids.PoolTenant, "tgt_pool"}] = []sqlc.TargetNode{
			makeTestNode(ids.PoolTenant, "tgt_pool", "nod_p1", "pool-1", "healthy", freshHB, false),
		}
		db.k8sByTarget[targetBatchKey{"tnt_acme", "tgt_api"}] = sqlc.TargetK8sCredential{TenantID: "tnt_acme", TargetID: "tgt_api", Healthy: true}
		db.sandboxByTarget[targetBatchKey{"tnt_acme", "tgt_sbx"}] = makeTestSandboxConfig(
			"tnt_acme", "tgt_sbx", "e2b", domain.PlatformEntryRelay, []byte("enc"), "4242", true,
		)
		db.assignmentsByTarget[targetBatchKey{"tnt_acme", "tgt_docker"}] = []string{"prj_1"}
		db.assignmentsByTarget[targetBatchKey{"tnt_acme", "tgt_sbx"}] = []string{"prj_1"}
		db.templatesByTarget[targetBatchKey{"tnt_acme", "tgt_sbx"}] = []sqlc.SandboxTemplate{
			{TargetID: "tgt_sbx", TenantID: "tnt_acme", Name: "default", Image: "img:1", Status: "ready", UpdatedAt: pgtype.Timestamptz{Time: now, Valid: true}},
		}
		db.tenantAllowsRelay["tnt_acme"] = true

		bs := &targetBatchStore{targetBatchBaseStore: targetBatchBaseStore{
			db:          db,
			rttDelay:    simRTT,
			skipHistory: true,
		}}
		svc := makeTargetBatchService(bs, now)
		return db, bs, svc
	}

	report := func(b *testing.B, bs *targetBatchStore, db *targetBatchFakeDB) {
		n := float64(b.N)
		b.ReportMetric(float64(bs.rtts.Load())/n, "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/n, "queries/op")
		b.ReportMetric(float64(bs.txs.Load())/n, "txs/op")
	}

	b.Run("ListNodes_Before", func(b *testing.B) {
		db, bs, svc := buildFixture()
		b.ResetTimer()
		for b.Loop() {
			v, err := legacySequentialGetSandbox(adminCtx, svc, bs, "tgt_sbx")
			if err != nil || v == nil {
				b.Fatalf("legacy ListNodes: %v", err)
			}
		}
		b.StopTimer()
		report(b, bs, db)
	})

	b.Run("ListNodes_After", func(b *testing.B) {
		db, bs, svc := buildFixture()
		b.ResetTimer()
		for b.Loop() {
			nodes, err := svc.ListNodes(adminCtx, "tgt_sbx")
			if err != nil || nodes == nil {
				b.Fatalf("ListNodes: %v", err)
			}
		}
		b.StopTimer()
		report(b, bs, db)
	})

	b.Run("SystemStatus_Get_Before", func(b *testing.B) {
		db, bs, svc := buildFixture()
		legacyLister := legacyListOnlyLister{svc: svc, st: bs}
		sysSvc := NewSystemStatusService(stubDBPinger{}, stubQueueChecker{status: ComponentStatusOK}, legacyLister, SystemStatusConfig{
			ModelGatewayEnabled: true,
		})
		b.ResetTimer()
		for b.Loop() {
			got, err := sysSvc.Get(adminCtx, now)
			if err != nil || got == nil {
				b.Fatalf("legacy SystemStatus.Get: %v", err)
			}
		}
		b.StopTimer()
		report(b, bs, db)
	})

	b.Run("SystemStatus_Get_After", func(b *testing.B) {
		db, bs, svc := buildFixture()
		sysSvc := NewSystemStatusService(stubDBPinger{}, stubQueueChecker{status: ComponentStatusOK}, svc, SystemStatusConfig{
			ModelGatewayEnabled: true,
		})
		b.ResetTimer()
		for b.Loop() {
			got, err := sysSvc.Get(adminCtx, now)
			if err != nil || got == nil {
				b.Fatalf("SystemStatus.Get: %v", err)
			}
		}
		b.StopTimer()
		report(b, bs, db)
	})

	b.Run("TargetGet_Sandbox_Before", func(b *testing.B) {
		db, bs, svc := buildFixture()
		b.ResetTimer()
		for b.Loop() {
			got, err := legacySequentialGetSandbox(adminCtx, svc, bs, "tgt_sbx")
			if err != nil || got == nil {
				b.Fatalf("legacy Get(sandbox): %v", err)
			}
		}
		b.StopTimer()
		report(b, bs, db)
	})

	b.Run("TargetGet_Sandbox_After", func(b *testing.B) {
		db, bs, svc := buildFixture()
		b.ResetTimer()
		for b.Loop() {
			got, err := svc.Get(adminCtx, "tgt_sbx")
			if err != nil || got == nil {
				b.Fatalf("Get(sandbox): %v", err)
			}
		}
		b.StopTimer()
		report(b, bs, db)
	})

	b.Run("TargetList_Admin_Before", func(b *testing.B) {
		db, bs, svc := buildFixture()
		b.ResetTimer()
		for b.Loop() {
			got, err := legacyAdminListTargets(adminCtx, svc, bs)
			if err != nil || len(got) != 4 {
				b.Fatalf("legacy List(admin): err=%v len=%d", err, len(got))
			}
		}
		b.StopTimer()
		report(b, bs, db)
	})

	b.Run("TargetList_Admin_After", func(b *testing.B) {
		db, bs, svc := buildFixture()
		b.ResetTimer()
		for b.Loop() {
			got, err := svc.List(adminCtx, "")
			if err != nil || len(got) != 4 {
				b.Fatalf("List(admin): err=%v len=%d", err, len(got))
			}
		}
		b.StopTimer()
		report(b, bs, db)
	})
}

type legacyListOnlyLister struct {
	svc *TargetService
	st  Store
}

func (l legacyListOnlyLister) List(ctx context.Context, _ string) ([]*TargetView, error) {
	return legacyAdminListTargets(ctx, l.svc, l.st)
}
