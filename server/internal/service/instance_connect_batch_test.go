package service

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errConnectBatchQueued = errors.New("test: sqlc query queued into connect batch")

type connectCapturedQuery struct {
	sql  string
	args []any
}

type connectCaptureDBTX struct {
	queries []connectCapturedQuery
}

func (c *connectCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, connectCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errConnectBatchQueued
}

func (c *connectCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, connectCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errConnectBatchQueued
}

func (c *connectCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, connectCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return connectCaptureRow{}
}

type connectCaptureRow struct{}

func (connectCaptureRow) Scan(_ ...any) error { return errConnectBatchQueued }

type connectReplayDBTX struct {
	db       *connectBatchFakeDB
	readOnly bool
	captured []connectCapturedQuery
	used     int
}

func (r *connectReplayDBTX) next() (connectCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return connectCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *connectReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.next()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.exec(ctx, r.readOnly, q.sql, q.args...)
}

func (r *connectReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.next()
	if err != nil {
		return nil, err
	}
	return r.db.query(ctx, r.readOnly, q.sql, q.args...)
}

func (r *connectReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.next()
	if err != nil {
		return instanceErrorRow{err: err}
	}
	return r.db.queryRow(ctx, r.readOnly, q.sql, q.args...)
}

type connectCountingDBTX struct {
	db       *connectBatchFakeDB
	readOnly bool
	onCall   func()
}

func (c *connectCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.exec(ctx, c.readOnly, sql, args...)
}

func (c *connectCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.query(ctx, c.readOnly, sql, args...)
}

func (c *connectCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.queryRow(ctx, c.readOnly, sql, args...)
}

type connectFakeBatchResults struct {
	ctx      context.Context
	db       *connectBatchFakeDB
	readOnly bool
	queries  []*pgx.QueuedQuery
	idx      int
}

func (r *connectFakeBatchResults) next() (*pgx.QueuedQuery, error) {
	if r.idx >= len(r.queries) {
		return nil, fmt.Errorf("batch results exhausted at %d", r.idx)
	}
	qq := r.queries[r.idx]
	r.idx++
	return qq, nil
}

func (r *connectFakeBatchResults) Exec() (pgconn.CommandTag, error) {
	qq, err := r.next()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.exec(r.ctx, r.readOnly, qq.SQL, qq.Arguments...)
}

func (r *connectFakeBatchResults) Query() (pgx.Rows, error) {
	qq, err := r.next()
	if err != nil {
		return nil, err
	}
	return r.db.query(r.ctx, r.readOnly, qq.SQL, qq.Arguments...)
}

func (r *connectFakeBatchResults) QueryRow() pgx.Row {
	qq, err := r.next()
	if err != nil {
		return instanceErrorRow{err: err}
	}
	return r.db.queryRow(r.ctx, r.readOnly, qq.SQL, qq.Arguments...)
}

func (r *connectFakeBatchResults) Close() error { return nil }

type connectFakeTx struct {
	pgx.Tx
	store    *connectBatchBaseStore
	readOnly bool
}

func (tx *connectFakeTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.store.addRTT(1)
	return tx.store.db.exec(ctx, tx.readOnly, sql, args...)
}

func (tx *connectFakeTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	tx.store.addRTT(1)
	return tx.store.db.query(ctx, tx.readOnly, sql, args...)
}

func (tx *connectFakeTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx.store.addRTT(1)
	return tx.store.db.queryRow(ctx, tx.readOnly, sql, args...)
}

func (tx *connectFakeTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	tx.store.sendBatchCalls.Add(1)
	if !tx.store.skipHistory {
		tx.store.mu.Lock()
		tx.store.sendBatchSizes = append(tx.store.sendBatchSizes, b.Len())
		tx.store.mu.Unlock()
	}
	tx.store.addRTT(1)
	return &connectFakeBatchResults{
		ctx:      ctx,
		db:       tx.store.db,
		readOnly: tx.readOnly,
		queries:  b.QueuedQueries,
	}
}

type connectBatchFakeDB struct {
	mu sync.Mutex

	inst                  sqlc.AgentInstance
	recheckInst           *sqlc.AgentInstance
	instErr               error
	recheckInstErr        error
	lockInst              *sqlc.AgentInstance
	onGetInstanceForShare func()
	onGetMembership       func()
	accessRow             sqlc.GetInstanceAccessRowRow
	accessRowErr          error
	projectRole           string
	projectRoleErr        error
	sessionUser           sqlc.User
	sessionExpiresAt      time.Time
	sessionUserErr        error
	platformPolicy        []byte
	platformErr           error
	tenantPolicy          []byte
	tenantErr             error
	runtimes              map[string]sqlc.RuntimeVersion
	runtimeErr            error
	latestOp              *sqlc.Operation
	latestOpErr           error
	grant                 *sqlc.BreakGlassGrant
	grantErr              error
	membershipRole        string
	membershipStat        string
	membershipErr         error
	deleteTicketErr       error
	createTicketErr       error
	auditErr              error
	skipHistory           bool

	queries             atomic.Int64
	getInstanceCalls    atomic.Int64
	getForShareCalls    atomic.Int64
	getGrantCalls       atomic.Int64
	getFeaturesCalls    atomic.Int64
	lockInstanceCalls   atomic.Int64
	deleteTicketCalls   atomic.Int64
	createTicketCalls   atomic.Int64
	auditCalls          atomic.Int64
	lastCreatedTicketID string
	lastAuditAction     string
	lastAuditResourceID string
	lastAuditParamsJSON []byte
	executedSQLs        []string
}

func defaultConnectFakeDB() *connectBatchFakeDB {
	allowJSON := []byte("{}")
	return &connectBatchFakeDB{
		inst: sqlc.AgentInstance{
			ID:               "ins_1",
			TenantID:         "tnt_1",
			ProjectID:        "prj_1",
			OwnerID:          "usr_owner",
			State:            string(domain.StateRunning),
			RuntimeVersionID: "rtv_1",
			RuntimeRunOpID:   pgtype.Text{String: "op_run_1", Valid: true},
			PolicyGeneration: 1,
		},
		accessRow: sqlc.GetInstanceAccessRowRow{
			ID:                  "ins_1",
			TenantID:            "tnt_1",
			ProjectID:           "prj_1",
			OwnerID:             "usr_owner",
			State:               string(domain.StateRunning),
			EnvironmentIDStatus: domain.EnvironmentIDApplied,
			RuntimeVersionID:    "rtv_1",
			TenantStatus:        "active",
			ProjectStatus:       "active",
			MembershipStatus:    "active",
			OwnerInProject:      true,
		},
		projectRole: authz.ProjectMember,
		sessionUser: sqlc.User{
			ID:     "usr_owner",
			Status: "active",
		},
		platformPolicy: allowJSON,
		tenantPolicy:   allowJSON,
		runtimes: map[string]sqlc.RuntimeVersion{
			"rtv_1": {
				ID:               "rtv_1",
				Version:          "v1.0.0",
				MinClientVersion: "1.0.0",
				Features:         []string{domain.RuntimeFeatureTrustedIssuer},
			},
			"rtv_2": {
				ID:               "rtv_2",
				Version:          "v2.0.0",
				MinClientVersion: "2.0.0",
				Features:         []string{domain.RuntimeFeatureTrustedIssuer},
			},
		},
		membershipRole: authz.Member,
		membershipStat: "active",
	}
}

func (db *connectBatchFakeDB) recordSQL(query string) {
	db.queries.Add(1)
	if !db.skipHistory {
		db.mu.Lock()
		db.executedSQLs = append(db.executedSQLs, query)
		db.mu.Unlock()
	}
}

func (db *connectBatchFakeDB) exec(ctx context.Context, readOnly bool, query string, args ...any) (pgconn.CommandTag, error) {
	if err := ctx.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	if readOnly {
		return pgconn.CommandTag{}, errors.New("SQLSTATE 25006: cannot execute write in read-only transaction")
	}
	db.recordSQL(query)
	switch {
	case strings.Contains(query, "-- name: DeleteExpiredGatewayTickets "):
		db.deleteTicketCalls.Add(1)
		if db.deleteTicketErr != nil {
			return pgconn.CommandTag{}, db.deleteTicketErr
		}
		return pgconn.NewCommandTag("DELETE 0"), nil
	case strings.Contains(query, "-- name: CreateGatewayTicket "):
		db.createTicketCalls.Add(1)
		if db.createTicketErr != nil {
			return pgconn.CommandTag{}, db.createTicketErr
		}
		if !db.skipHistory && len(args) > 0 {
			db.mu.Lock()
			db.lastCreatedTicketID, _ = args[0].(string)
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case strings.Contains(query, "-- name: InsertAuditLog "):
		db.auditCalls.Add(1)
		if db.auditErr != nil {
			return pgconn.CommandTag{}, db.auditErr
		}
		if !db.skipHistory && len(args) >= 11 {
			db.mu.Lock()
			db.lastAuditAction, _ = args[7].(string)
			db.lastAuditResourceID, _ = args[9].(string)
			if raw, ok := args[10].([]byte); ok {
				db.lastAuditParamsJSON = append([]byte(nil), raw...)
			}
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected exec: %s", query)
	}
}

func (db *connectBatchFakeDB) query(ctx context.Context, _ bool, query string, _ ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.recordSQL(query)
	return nil, fmt.Errorf("unexpected query: %s", query)
}

func (db *connectBatchFakeDB) queryRow(ctx context.Context, readOnly bool, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return instanceErrorRow{err: err}
	}
	if readOnly && (strings.Contains(query, "FOR SHARE") || strings.Contains(query, "FOR UPDATE")) {
		return instanceErrorRow{err: errors.New("SQLSTATE 25006: cannot execute SELECT FOR SHARE/UPDATE in a read-only transaction")}
	}
	db.recordSQL(query)
	switch {
	case strings.Contains(query, "-- name: GetInstance "):
		db.getInstanceCalls.Add(1)
		if db.instErr != nil {
			return instanceErrorRow{err: db.instErr}
		}
		return sandboxRenewInstanceRow{inst: db.inst}
	case strings.Contains(query, "-- name: GetInstanceForShare "):
		db.getForShareCalls.Add(1)
		if db.onGetInstanceForShare != nil {
			db.onGetInstanceForShare()
		}
		if db.recheckInstErr != nil {
			return instanceErrorRow{err: db.recheckInstErr}
		}
		if db.recheckInst != nil {
			return sandboxRenewInstanceRow{inst: *db.recheckInst}
		}
		if db.instErr != nil {
			return instanceErrorRow{err: db.instErr}
		}
		return sandboxRenewInstanceRow{inst: db.inst}
	case strings.Contains(query, "-- name: LockInstance "):
		db.lockInstanceCalls.Add(1)
		if db.lockInst != nil {
			return sandboxRenewInstanceRow{inst: *db.lockInst}
		}
		return sandboxRenewInstanceRow{inst: db.inst}
	case strings.Contains(query, "-- name: GetInstanceAccessRow "):
		if db.accessRowErr != nil {
			return instanceErrorRow{err: db.accessRowErr}
		}
		r := db.accessRow
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = r.ID
			*dest[1].(*string) = r.TenantID
			*dest[2].(*string) = r.ProjectID
			*dest[3].(*string) = r.OwnerID
			*dest[4].(*string) = r.State
			*dest[5].(*pgtype.Text) = r.NodeID
			*dest[6].(*string) = r.EnvironmentIDStatus
			*dest[7].(*string) = r.RuntimeVersionID
			*dest[8].(*pgtype.Text) = r.SandboxRuntimeVersionID
			*dest[9].(*pgtype.Text) = r.RuntimeRunOpID
			*dest[10].(*bool) = r.PolicyRemotePending
			*dest[11].(*int64) = r.PolicyGeneration
			*dest[12].(*int64) = r.RuntimeVersionMutationSeq
			*dest[13].(*string) = r.TenantStatus
			*dest[14].(*string) = r.ProjectStatus
			*dest[15].(*string) = r.MembershipStatus
			*dest[16].(*bool) = r.OwnerInProject
			return nil
		}}
	case strings.Contains(query, "-- name: GetProjectMemberRole "):
		if db.projectRoleErr != nil {
			return instanceErrorRow{err: db.projectRoleErr}
		}
		if db.projectRole == "" {
			return instanceErrorRow{err: pgx.ErrNoRows}
		}
		role := db.projectRole
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = role
			return nil
		}}
	case strings.Contains(query, "-- name: GetActiveSessionUser "):
		if db.sessionUserErr != nil {
			return instanceErrorRow{err: db.sessionUserErr}
		}
		if !db.sessionExpiresAt.IsZero() && len(args) >= 3 {
			if nowArg, ok := args[2].(pgtype.Timestamptz); ok && nowArg.Valid && !db.sessionExpiresAt.After(nowArg.Time) {
				return instanceErrorRow{err: pgx.ErrNoRows}
			}
		}
		u := db.sessionUser
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = u.ID
			*dest[1].(*string) = u.Email
			*dest[2].(*string) = u.Name
			*dest[3].(*pgtype.Text) = u.PasswordHash
			*dest[4].(*string) = u.Status
			*dest[5].(*bool) = u.IsSuperAdmin
			*dest[6].(*bool) = u.MustChangePassword
			return nil
		}}
	case strings.Contains(query, "-- name: GetPlatformT3Policy "):
		if db.platformErr != nil {
			return instanceErrorRow{err: db.platformErr}
		}
		raw := db.platformPolicy
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = raw
			return nil
		}}
	case strings.Contains(query, "-- name: GetTenantT3Policy "):
		if db.tenantErr != nil {
			return instanceErrorRow{err: db.tenantErr}
		}
		raw := db.tenantPolicy
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = raw
			return nil
		}}
	case strings.Contains(query, "-- name: GetRuntimeVersionByID "):
		if db.runtimeErr != nil {
			return instanceErrorRow{err: db.runtimeErr}
		}
		rtID, _ := args[0].(string)
		rv, ok := db.runtimes[rtID]
		if !ok {
			return instanceErrorRow{err: pgx.ErrNoRows}
		}
		return runtimeVersionTestRow{rv: rv}
	case strings.Contains(query, "-- name: GetRuntimeVersionFeatures "):
		db.getFeaturesCalls.Add(1)
		rtID, _ := args[0].(string)
		rv, ok := db.runtimes[rtID]
		if !ok {
			return instanceErrorRow{err: pgx.ErrNoRows}
		}
		feats := rv.Features
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*[]string) = feats
			return nil
		}}
	case strings.Contains(query, "-- name: GetLatestOperation "):
		if db.latestOpErr != nil {
			return instanceErrorRow{err: db.latestOpErr}
		}
		if db.latestOp == nil {
			return instanceErrorRow{err: pgx.ErrNoRows}
		}
		op := *db.latestOp
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = op.ID
			*dest[1].(*string) = op.TenantID
			*dest[2].(*string) = op.ProjectID
			*dest[3].(*string) = op.InstanceID
			*dest[4].(*string) = op.Type
			*dest[5].(*string) = op.Status
			*dest[14].(*string) = op.ErrorCode
			*dest[15].(*string) = op.ErrorMessage
			return nil
		}}
	case strings.Contains(query, "-- name: GetActiveBreakGlassGrant "):
		db.getGrantCalls.Add(1)
		if db.grantErr != nil {
			return instanceErrorRow{err: db.grantErr}
		}
		if db.grant == nil {
			return instanceErrorRow{err: pgx.ErrNoRows}
		}
		g := *db.grant
		if len(args) >= 4 {
			if nowArg, ok := args[3].(pgtype.Timestamptz); ok && nowArg.Valid && (!g.ExpiresAt.Valid || !g.ExpiresAt.Time.After(nowArg.Time)) {
				return instanceErrorRow{err: pgx.ErrNoRows}
			}
		}
		return grantRow(g.ID, g.TenantID, g.ProjectID, g.InstanceID, g.OwnerID, g.RequesterID, g.Status, g.Kind, g.ExpiresAt.Time)
	case strings.Contains(query, "-- name: GetMembership "):
		if db.onGetMembership != nil {
			db.onGetMembership()
		}
		if db.membershipErr != nil {
			return instanceErrorRow{err: db.membershipErr}
		}
		role, stat := db.membershipRole, db.membershipStat
		uid, _ := args[1].(string)
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = "tnt_1"
			*dest[1].(*string) = uid
			*dest[2].(*string) = role
			*dest[3].(*string) = stat
			return nil
		}}
	default:
		return instanceErrorRow{err: fmt.Errorf("unexpected queryRow: %s", query)}
	}
}

func (db *connectBatchFakeDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return db.exec(ctx, false, sql, args...)
}

func (db *connectBatchFakeDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return db.query(ctx, false, sql, args...)
}

func (db *connectBatchFakeDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return db.queryRow(ctx, false, sql, args...)
}

type connectBatchBaseStore struct {
	db          *connectBatchFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu               sync.Mutex
	withScopeScopes  []store.Scope
	withScopeTxScope []store.Scope
	readBatchScopes  []store.Scope
	readBatchSteps   []int
	sendBatchSizes   []int

	withScopeCalls   atomic.Int64
	withScopeTxCalls atomic.Int64
	readBatchCalls   atomic.Int64
	sendBatchCalls   atomic.Int64
	txCommits        atomic.Int64
	txRollbacks      atomic.Int64
	rtts             atomic.Int64
}

func (s *connectBatchBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *connectBatchBaseStore) Queries() *sqlc.Queries {
	return sqlc.New(&connectCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }})
}

func (s *connectBatchBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

// WithScope models real Store.WithScope: 1 RTT for batched BEGIN+set_config, 1 RTT per query, 1 RTT for COMMIT (2 tx-overhead RTTs).
func (s *connectBatchBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1) // BEGIN + set_config
	err := fn(sqlc.New(&connectCountingDBTX{db: s.db, readOnly: scope.ReadOnly, onCall: func() { s.addRTT(1) }}))
	if err != nil {
		s.txRollbacks.Add(1)
		return err
	}
	s.addRTT(1) // COMMIT
	s.txCommits.Add(1)
	return nil
}

type connectBatchStore struct {
	connectBatchBaseStore
}

// WithScopeTx models real Store.WithScopeTx: BeginTx (1 RTT) + set_config (1 RTT) + fn(q, tx) + Commit (1 RTT) = 3 tx-overhead RTTs.
func (s *connectBatchStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeTxCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeTxScope = append(s.withScopeTxScope, scope)
		s.mu.Unlock()
	}
	s.addRTT(1) // BeginTx
	s.addRTT(1) // set_config
	tx := &connectFakeTx{store: &s.connectBatchBaseStore, readOnly: scope.ReadOnly}
	if err := fn(sqlc.New(tx), tx); err != nil {
		s.txRollbacks.Add(1)
		return err
	}
	s.addRTT(1) // Commit
	s.txCommits.Add(1)
	return nil
}

// WithScopeReadBatch models real Store.WithScopeReadBatch: 1 total RTT for BEGIN + set_config + steps + COMMIT.
func (s *connectBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	capDB := &connectCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errConnectBatchQueued) {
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
	s.readBatchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.readBatchScopes = append(s.readBatchScopes, scope)
		s.readBatchSteps = append(s.readBatchSteps, len(steps))
		s.mu.Unlock()
	}
	s.addRTT(1)

	repDB := &connectReplayDBTX{db: s.db, readOnly: true, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		usedBefore := repDB.used
		if err := step(repQ); err != nil {
			s.txRollbacks.Add(1)
			return err
		}
		if consumed := repDB.used - usedBefore; consumed != capturedCounts[i] {
			return fmt.Errorf("store.WithScopeReadBatch: step %d consumed %d queries on replay, want %d", i, consumed, capturedCounts[i])
		}
	}
	s.txCommits.Add(1)
	return nil
}

type connectFallbackStore struct {
	connectBatchBaseStore
}

func (s *connectFallbackStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeTxCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeTxScope = append(s.withScopeTxScope, scope)
		s.mu.Unlock()
	}
	s.addRTT(1) // BEGIN + set_config
	err := fn(sqlc.New(&connectCountingDBTX{db: s.db, readOnly: scope.ReadOnly, onCall: func() { s.addRTT(1) }}), nil)
	if err != nil {
		s.txRollbacks.Add(1)
		return err
	}
	s.addRTT(1) // COMMIT
	s.txCommits.Add(1)
	return nil
}

type connectStoreMode struct {
	name    string
	batched bool
	make    func(db *connectBatchFakeDB) (Store, *connectBatchBaseStore)
}

func connectStoreModes() []connectStoreMode {
	return []connectStoreMode{
		{
			name:    "Batched",
			batched: true,
			make: func(db *connectBatchFakeDB) (Store, *connectBatchBaseStore) {
				st := &connectBatchStore{connectBatchBaseStore: connectBatchBaseStore{db: db}}
				return st, &st.connectBatchBaseStore
			},
		},
		{
			name:    "Fallback",
			batched: false,
			make: func(db *connectBatchFakeDB) (Store, *connectBatchBaseStore) {
				st := &connectFallbackStore{connectBatchBaseStore: connectBatchBaseStore{db: db}}
				return st, &st.connectBatchBaseStore
			},
		},
	}
}

type recordingAbortPairing struct {
	issueCalls int
	abortedIDs []string
	onIssue    func(ctx context.Context, inst sqlc.AgentInstance)
}

func (r *recordingAbortPairing) IssuePairing(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.Pairing, error) {
	r.issueCalls++
	if r.onIssue != nil {
		r.onIssue(ctx, inst)
	}
	return runtimeagent.Pairing{
		ID:         "pair_123",
		Credential: "cred_abc",
		Scopes:     []string{"env:read", "env:write"},
		ExpiresAt:  "2026-12-26T12:05:00Z",
	}, nil
}

func (r *recordingAbortPairing) AbortBreakGlassPairing(_ context.Context, _ sqlc.AgentInstance, pairingID string) error {
	r.abortedIDs = append(r.abortedIDs, pairingID)
	return nil
}

func ownerConnectCtx(userID, sessionID, role string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID, SessionID: sessionID})
	return tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: role})
}

func TestInstanceConnect_BatchAndFallbackParity(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, withVersion := range []bool{false, true} {
		name := "NoClientVersion"
		if withVersion {
			name = "WithClientVersion"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var results []*ConnectResult
			for _, mode := range connectStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := defaultConnectFakeDB()
					st, base := mode.make(db)
					pairing := &recordingAbortPairing{}
					svc := NewInstanceService(st, audit.NewRecorder(fixedClock(now)), fixedClock(now), nil, ConnectOptions{
						Pairing:   pairing,
						EnvScheme: "https",
						EnvDomain: "env.example",
					})
					ctx := ownerConnectCtx("usr_owner", "ses_1", authz.Member)
					if withVersion {
						ctx = WithClientVersion(ctx, "1.5.0")
					}
					got, err := svc.Connect(ctx, "ins_1", false)
					if err != nil {
						t.Fatalf("Connect() err = %v", err)
					}
					if got.EnvironmentURL != "https://ins_1.env.example" || got.Credential != "cred_abc" || got.ExpiresAt != "2026-12-26T12:05:00Z" {
						t.Fatalf("unexpected ConnectResult: %+v", got)
					}
					if pairing.issueCalls != 1 || len(pairing.abortedIDs) != 0 {
						t.Fatalf("pairing calls=%d aborted=%v, want 1/[]", pairing.issueCalls, pairing.abortedIDs)
					}
					if db.getInstanceCalls.Load() != 1 || db.getForShareCalls.Load() != 1 {
						t.Fatalf("GetInstance=%d GetInstanceForShare=%d, want 1/1 (Tx 1 read-only + Tx 2 FOR SHARE)",
							db.getInstanceCalls.Load(), db.getForShareCalls.Load())
					}
					if db.auditCalls.Load() != 1 || db.lastAuditAction != "connectInstance" || db.lastAuditResourceID != "ins_1" {
						t.Fatalf("audit calls=%d action=%q res=%q", db.auditCalls.Load(), db.lastAuditAction, db.lastAuditResourceID)
					}
					if mode.batched {
						wantReadBatches := int64(1)
						if withVersion {
							wantReadBatches = 2
						}
						if base.readBatchCalls.Load() != wantReadBatches || base.withScopeTxCalls.Load() != 1 || base.sendBatchCalls.Load() != 1 {
							t.Fatalf("readBatch=%d withScopeTx=%d sendBatch=%d, want %d/1/1",
								base.readBatchCalls.Load(), base.withScopeTxCalls.Load(), base.sendBatchCalls.Load(), wantReadBatches)
						}
						for _, sc := range base.readBatchScopes {
							if !sc.ReadOnly || !sc.RepeatableRead || sc.TenantID != "tnt_1" || sc.UserID != "usr_owner" {
								t.Fatalf("unexpected Tx 1 readBatch scope: %+v", sc)
							}
						}
						if len(base.withScopeTxScope) != 1 || base.withScopeTxScope[0].ReadOnly {
							t.Fatalf("Tx 2 must be writable WithScopeTx, got %+v", base.withScopeTxScope)
						}
						wantRTTs := int64(7) // Tx 1 (1) + Tx 2 (3 tx + 1 FOR SHARE + 1 post-lock read batch + 1 audit)
						if withVersion {
							wantRTTs = 8 // +1 follow-up readBatch in Tx 1; Tx 2 pipelines GetRuntimeVersionByID in post-lock batch
						}
						if base.rtts.Load() != wantRTTs {
							t.Fatalf("batched RTTs = %d, want %d", base.rtts.Load(), wantRTTs)
						}
					}
					results = append(results, got)
				})
			}
			if len(results) == 2 && *results[0] != *results[1] {
				t.Fatalf("batch vs fallback ConnectResult mismatch: %+v vs %+v", results[0], results[1])
			}
		})
	}
}

func TestInstanceConnect_TrustedIssuerPreloadedFeatures(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	signer, err := auth.NewAssertionSigner(priv.Seed(), "https://opengent.example", fixedClock(now))
	if err != nil {
		t.Fatalf("NewAssertionSigner: %v", err)
	}

	t.Run("reuses_preloaded_features_when_client_version_loaded_runtime", func(t *testing.T) {
		db := defaultConnectFakeDB()
		st := &connectBatchStore{connectBatchBaseStore: connectBatchBaseStore{db: db}}
		inner := &fakeRuntimePairing{}
		ti := NewTrustedIssuer(st, signer, inner)
		svc := NewInstanceService(st, audit.NewRecorder(fixedClock(now)), fixedClock(now), nil, ConnectOptions{
			Pairing:   ti,
			EnvScheme: "https",
			EnvDomain: "env.example",
		})
		ctx := WithClientVersion(ownerConnectCtx("usr_owner", "ses_1", authz.Member), "1.5.0")
		res, err := svc.Connect(ctx, "ins_1", false)
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		if res.Credential == "" || inner.issueCalls != 0 {
			t.Fatalf("expected TrustedIssuer signed assertion without inner fallback, inner=%d", inner.issueCalls)
		}
		if db.getFeaturesCalls.Load() != 0 {
			t.Fatalf("expected 0 GetRuntimeVersionFeatures queries when runtime was preloaded in Tx 1, got %d", db.getFeaturesCalls.Load())
		}
	})

	t.Run("falls_back_to_GetRuntimeVersionFeatures_when_no_client_version", func(t *testing.T) {
		db := defaultConnectFakeDB()
		st := &connectBatchStore{connectBatchBaseStore: connectBatchBaseStore{db: db}}
		inner := &fakeRuntimePairing{}
		ti := NewTrustedIssuer(st, signer, inner)
		svc := NewInstanceService(st, audit.NewRecorder(fixedClock(now)), fixedClock(now), nil, ConnectOptions{
			Pairing:   ti,
			EnvScheme: "https",
			EnvDomain: "env.example",
		})
		ctx := ownerConnectCtx("usr_owner", "ses_1", authz.Member)
		res, err := svc.Connect(ctx, "ins_1", false)
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		if res.Credential == "" || inner.issueCalls != 0 {
			t.Fatalf("expected TrustedIssuer signed assertion, inner=%d", inner.issueCalls)
		}
		if db.getFeaturesCalls.Load() != 1 {
			t.Fatalf("expected 1 GetRuntimeVersionFeatures fallback query, got %d", db.getFeaturesCalls.Load())
		}
	})

	t.Run("ignores_preloaded_features_when_runtime_id_mismatches", func(t *testing.T) {
		db := defaultConnectFakeDB()
		db.runtimes["rtv_old"] = sqlc.RuntimeVersion{ID: "rtv_old", Features: nil}
		st := &connectBatchStore{connectBatchBaseStore: connectBatchBaseStore{db: db}}
		inner := &fakeRuntimePairing{}
		ti := NewTrustedIssuer(st, signer, inner)
		ctx := withPreloadedRuntimeFeatures(context.Background(), "rtv_1", []string{domain.RuntimeFeatureTrustedIssuer})
		pair, err := ti.IssuePairing(ctx, sqlc.AgentInstance{ID: "ins_1", OwnerID: "usr_owner", RuntimeVersionID: "rtv_old"})
		if err != nil {
			t.Fatalf("IssuePairing: %v", err)
		}
		if pair.ID != "inner_pair" || inner.issueCalls != 1 || db.getFeaturesCalls.Load() != 1 {
			t.Fatalf("expected mismatch to fall back to DB & inner, pair=%+v inner=%d featCalls=%d", pair, inner.issueCalls, db.getFeaturesCalls.Load())
		}
	})
}

func TestInstanceConnect_ErrorPrecedenceMatrix(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	type tcSpec struct {
		name         string
		wake         bool
		ctx          func() context.Context
		mutateDB     func(db *connectBatchFakeDB)
		wantCode     errs.Code
		wantSubstr   string
		wantLockCall int64
	}

	cases := []tcSpec{
		{
			name: "missing_instance_beats_session_and_policy_errors",
			ctx:  func() context.Context { return ownerConnectCtx("usr_owner", "ses_1", authz.Member) },
			mutateDB: func(db *connectBatchFakeDB) {
				db.instErr = pgx.ErrNoRows
				db.accessRowErr = errors.New("access row boom")
				db.sessionUserErr = pgx.ErrNoRows
				db.platformErr = errors.New("platform boom")
			},
			wantCode: errs.CodeNotFound,
		},
		{
			name: "non_owner_tenant_admin_permission_denied_beats_access_and_session",
			ctx:  func() context.Context { return ownerConnectCtx("usr_admin", "", authz.TenantAdmin) },
			mutateDB: func(db *connectBatchFakeDB) {
				db.accessRowErr = pgx.ErrNoRows
				db.sessionUserErr = errors.New("session boom")
			},
			wantCode:   errs.CodePermissionDenied,
			wantSubstr: "only the owner",
		},
		{
			name: "non_owner_project_admin_returns_permission_denied",
			ctx:  func() context.Context { return ownerConnectCtx("usr_padmin", "ses_1", authz.Member) },
			mutateDB: func(db *connectBatchFakeDB) {
				db.projectRole = authz.ProjectAdmin
			},
			wantCode:   errs.CodePermissionDenied,
			wantSubstr: "only the owner",
		},
		{
			name: "non_owner_project_member_returns_not_found",
			ctx:  func() context.Context { return ownerConnectCtx("usr_other", "ses_1", authz.Member) },
			mutateDB: func(db *connectBatchFakeDB) {
				db.projectRole = authz.ProjectMember
			},
			wantCode: errs.CodeNotFound,
		},
		{
			name: "owner_member_removed_from_project_returns_not_found_before_suspended_tenant",
			ctx:  func() context.Context { return ownerConnectCtx("usr_owner", "ses_1", authz.Member) },
			mutateDB: func(db *connectBatchFakeDB) {
				db.accessRow.OwnerInProject = false
				db.accessRow.TenantStatus = "suspended"
			},
			wantCode: errs.CodeNotFound,
		},
		{
			name: "owner_tenant_admin_removed_from_project_returns_revoked_permission_denied",
			ctx:  func() context.Context { return ownerConnectCtx("usr_owner", "ses_1", authz.TenantAdmin) },
			mutateDB: func(db *connectBatchFakeDB) {
				db.accessRow.OwnerInProject = false
			},
			wantCode:   errs.CodePermissionDenied,
			wantSubstr: "revoked",
		},
		{
			name: "tenant_suspended_beats_expired_session",
			ctx:  func() context.Context { return ownerConnectCtx("usr_owner", "ses_1", authz.Member) },
			mutateDB: func(db *connectBatchFakeDB) {
				db.accessRow.TenantStatus = "suspended"
				db.sessionUserErr = pgx.ErrNoRows
			},
			wantCode: errs.CodeTenantSuspended,
		},
		{
			name: "archived_project_beats_expired_session",
			ctx:  func() context.Context { return ownerConnectCtx("usr_owner", "ses_1", authz.Member) },
			mutateDB: func(db *connectBatchFakeDB) {
				db.accessRow.ProjectStatus = "archived"
				db.sessionUserErr = pgx.ErrNoRows
			},
			wantCode:   errs.CodePermissionDenied,
			wantSubstr: "archived",
		},
		{
			name: "revoked_membership_beats_expired_session",
			ctx:  func() context.Context { return ownerConnectCtx("usr_owner", "ses_1", authz.Member) },
			mutateDB: func(db *connectBatchFakeDB) {
				db.accessRow.MembershipStatus = "suspended"
				db.sessionUserErr = pgx.ErrNoRows
			},
			wantCode:   errs.CodePermissionDenied,
			wantSubstr: "revoked",
		},
		{
			name: "expired_login_session_beats_t3_policy_error",
			ctx:  func() context.Context { return ownerConnectCtx("usr_owner", "ses_1", authz.Member) },
			mutateDB: func(db *connectBatchFakeDB) {
				db.sessionUserErr = pgx.ErrNoRows
				db.platformErr = errors.New("policy db error")
			},
			wantCode: errs.CodeUnauthenticated,
		},
		{
			name:     "missing_session_id_returns_unauthenticated",
			ctx:      func() context.Context { return ownerConnectCtx("usr_owner", "", authz.Member) },
			wantCode: errs.CodeUnauthenticated,
		},
		{
			name: "remote_policy_pending_beats_policy_db_error",
			ctx:  func() context.Context { return ownerConnectCtx("usr_owner", "ses_1", authz.Member) },
			mutateDB: func(db *connectBatchFakeDB) {
				db.inst.PolicyRemotePending = true
				db.platformErr = errors.New("policy db error")
			},
			wantCode: errs.CodeT3PolicyBlocked,
		},
		{
			name: "client_version_below_minimum_rejected",
			ctx: func() context.Context {
				return WithClientVersion(ownerConnectCtx("usr_owner", "ses_1", authz.Member), "0.9.0")
			},
			wantCode: errs.CodeClientUpgradeRequired,
		},
		{
			name: "hibernated_wake_false_returns_unavailable",
			wake: false,
			ctx:  func() context.Context { return ownerConnectCtx("usr_owner", "ses_1", authz.Member) },
			mutateDB: func(db *connectBatchFakeDB) {
				db.inst.State = string(domain.StateHibernated)
			},
			wantCode:   errs.CodeInstanceUnavailable,
			wantSubstr: "hibernated",
		},
		{
			name: "hibernated_wake_true_invokes_wake_for_access",
			wake: true,
			ctx:  func() context.Context { return ownerConnectCtx("usr_owner", "ses_1", authz.Member) },
			mutateDB: func(db *connectBatchFakeDB) {
				db.inst.State = string(domain.StateHibernated)
				waking := db.inst
				waking.State = string(domain.StateWaking)
				db.lockInst = &waking
			},
			wantCode:     errs.CodeInstanceWaking,
			wantLockCall: 1,
		},
		{
			name: "failed_with_wake_failure_and_client_version_pipelines_followup",
			ctx: func() context.Context {
				return WithClientVersion(ownerConnectCtx("usr_owner", "ses_1", authz.Member), "1.5.0")
			},
			mutateDB: func(db *connectBatchFakeDB) {
				db.inst.State = string(domain.StateFailed)
				db.latestOp = &sqlc.Operation{
					ID:           "op_wake_1",
					TenantID:     "tnt_1",
					InstanceID:   "ins_1",
					Type:         lifecycle.OpWake,
					Status:       lifecycle.OpStatusFailed,
					ErrorCode:    "NO_CAPACITY",
					ErrorMessage: "cluster full",
				}
			},
			wantCode: errs.CodeInstanceWakeFailed,
		},
		{
			name: "stopped_instance_returns_stopped",
			ctx:  func() context.Context { return ownerConnectCtx("usr_owner", "ses_1", authz.Member) },
			mutateDB: func(db *connectBatchFakeDB) {
				db.inst.State = string(domain.StateStopped)
			},
			wantCode: errs.CodeInstanceStopped,
		},
		{
			name: "waking_instance_returns_waking",
			ctx:  func() context.Context { return ownerConnectCtx("usr_owner", "ses_1", authz.Member) },
			mutateDB: func(db *connectBatchFakeDB) {
				db.inst.State = string(domain.StateWaking)
			},
			wantCode: errs.CodeInstanceWaking,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var codes []errs.Code
			for _, mode := range connectStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := defaultConnectFakeDB()
					if tc.mutateDB != nil {
						tc.mutateDB(db)
					}
					st, _ := mode.make(db)
					pairing := &recordingAbortPairing{}
					svc := NewInstanceService(st, audit.NewRecorder(fixedClock(now)), fixedClock(now), nil, ConnectOptions{
						Pairing:   pairing,
						EnvScheme: "https",
						EnvDomain: "env.example",
					})
					res, err := svc.Connect(tc.ctx(), "ins_1", tc.wake)
					if err == nil {
						t.Fatalf("expected error %s, got res=%+v", tc.wantCode, res)
					}
					gotCode := errs.From(err).Code
					if gotCode != tc.wantCode {
						t.Fatalf("code = %q (err=%v), want %q", gotCode, err, tc.wantCode)
					}
					if tc.wantSubstr != "" && !strings.Contains(err.Error(), tc.wantSubstr) {
						t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantSubstr)
					}
					if pairing.issueCalls != 0 {
						t.Fatalf("IssuePairing must not be called on Tx 1 failure, got %d", pairing.issueCalls)
					}
					if db.lockInstanceCalls.Load() != tc.wantLockCall {
						t.Fatalf("LockInstance calls = %d, want %d", db.lockInstanceCalls.Load(), tc.wantLockCall)
					}
					codes = append(codes, gotCode)
				})
			}
			if len(codes) == 2 && codes[0] != codes[1] {
				t.Fatalf("batch vs fallback error code mismatch: %v vs %v", codes[0], codes[1])
			}
		})
	}
}

func TestInstanceConnect_Tx2RecheckAndAbortBreakGlassPairing(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name        string
		clientVer   string
		mutateOnTx2 func(db *connectBatchFakeDB)
		wantCode    errs.Code
		wantAudits  int64
	}{
		{
			name: "sameInstanceRun_mismatch_aborts_pairing_and_skips_audit",
			mutateOnTx2: func(db *connectBatchFakeDB) {
				changed := db.inst
				changed.PolicyGeneration++
				db.recheckInst = &changed
			},
			wantCode:   errs.CodeInstanceUnavailable,
			wantAudits: 0,
		},
		{
			name: "state_changed_to_hibernated_aborts_pairing",
			mutateOnTx2: func(db *connectBatchFakeDB) {
				changed := db.inst
				changed.State = string(domain.StateHibernated)
				db.recheckInst = &changed
			},
			wantCode:   errs.CodeInstanceUnavailable,
			wantAudits: 0,
		},
		{
			name:      "runtime_upgraded_above_client_version_in_tx2_aborts_pairing",
			clientVer: "1.5.0",
			mutateOnTx2: func(db *connectBatchFakeDB) {
				changed := db.inst
				changed.RuntimeVersionID = "rtv_2" // requires min 2.0.0
				db.recheckInst = &changed
			},
			wantCode:   errs.CodeClientUpgradeRequired,
			wantAudits: 0,
		},
		{
			name: "audit_failure_rolls_back_tx2_and_aborts_pairing",
			mutateOnTx2: func(db *connectBatchFakeDB) {
				db.auditErr = errors.New("audit insert failed")
			},
			wantCode:   errs.CodeInternal,
			wantAudits: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, mode := range connectStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := defaultConnectFakeDB()
					st, base := mode.make(db)
					pairing := &recordingAbortPairing{
						onIssue: func(context.Context, sqlc.AgentInstance) {
							tc.mutateOnTx2(db)
						},
					}
					svc := NewInstanceService(st, audit.NewRecorder(fixedClock(now)), fixedClock(now), nil, ConnectOptions{
						Pairing:   pairing,
						EnvScheme: "https",
						EnvDomain: "env.example",
					})
					ctx := ownerConnectCtx("usr_owner", "ses_1", authz.Member)
					if tc.clientVer != "" {
						ctx = WithClientVersion(ctx, tc.clientVer)
					}
					_, err := svc.Connect(ctx, "ins_1", false)
					if err == nil {
						t.Fatal("expected Tx 2 recheck error")
					}
					if got := errs.From(err).Code; got != tc.wantCode {
						t.Fatalf("code = %q (err=%v), want %q", got, err, tc.wantCode)
					}
					if len(pairing.abortedIDs) != 1 || pairing.abortedIDs[0] != "pair_123" {
						t.Fatalf("AbortBreakGlassPairing = %v, want [pair_123]", pairing.abortedIDs)
					}
					if db.auditCalls.Load() != tc.wantAudits {
						t.Fatalf("auditCalls = %d, want %d", db.auditCalls.Load(), tc.wantAudits)
					}
					if base.txRollbacks.Load() != 1 {
						t.Fatalf("expected Tx 2 rollback, rollbacks=%d", base.txRollbacks.Load())
					}
				})
			}
		})
	}
}

func TestIssueGatewayTicket_BatchAndFallbackParity(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	exp := now.Add(time.Hour)

	cases := []struct {
		name       string
		callerID   string
		role       string
		clientVer  string
		mutateDB   func(db *connectBatchFakeDB)
		wantAccess string
		wantRTTs   int64
	}{
		{
			name:       "owner_no_client_version",
			callerID:   "usr_owner",
			role:       authz.Member,
			wantAccess: "owner",
			wantRTTs:   6, // 3 tx overhead + 1 FOR SHARE + 1 post-lock read batch + 1 write batch
		},
		{
			name:       "owner_with_client_version",
			callerID:   "usr_owner",
			role:       authz.Member,
			clientVer:  "1.5.0",
			wantAccess: "owner",
			wantRTTs:   6, // GetRuntimeVersionByID pipelined in post-lock read batch
		},
		{
			name:     "share_project_member_allowed",
			callerID: "usr_share",
			role:     authz.Member,
			mutateDB: func(db *connectBatchFakeDB) {
				db.grant = &sqlc.BreakGlassGrant{
					ID:          accessTestGrantID,
					TenantID:    "tnt_1",
					ProjectID:   "prj_1",
					InstanceID:  "ins_1",
					OwnerID:     "usr_owner",
					RequesterID: "usr_share",
					Status:      domain.BreakGlassActive,
					Kind:        domain.GrantKindShare,
					ExpiresAt:   pgtype.Timestamptz{Time: exp, Valid: true},
				}
				db.projectRole = authz.ProjectMember
			},
			wantAccess: "share",
			wantRTTs:   9, // 3 tx + 1 FOR SHARE + 1 access batch + GetMembership + GetProjectMemberRole + 1 policy batch + 1 write batch
		},
		{
			name:     "out_of_project_break_glass_tenant_admin_allowed",
			callerID: "usr_admin",
			role:     authz.TenantAdmin,
			mutateDB: func(db *connectBatchFakeDB) {
				db.grant = &sqlc.BreakGlassGrant{
					ID:          accessTestGrantID,
					TenantID:    "tnt_1",
					ProjectID:   "prj_1",
					InstanceID:  "ins_1",
					OwnerID:     "usr_owner",
					RequesterID: "usr_admin",
					Status:      domain.BreakGlassActive,
					Kind:        domain.GrantKindBreakGlass,
					ExpiresAt:   pgtype.Timestamptz{Time: exp, Valid: true},
				}
				db.membershipRole = authz.TenantAdmin
				db.projectRole = ""
			},
			wantAccess: "break_glass",
			wantRTTs:   8, // 3 tx + 1 FOR SHARE + 1 access batch + GetMembership + 1 policy batch + 1 write batch
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, mode := range connectStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := defaultConnectFakeDB()
					if tc.mutateDB != nil {
						tc.mutateDB(db)
					}
					st, base := mode.make(db)
					svc := &InstanceService{
						store: st,
						clock: fixedClock(now),
						audit: audit.NewRecorder(fixedClock(now)),
					}
					ctx := ownerConnectCtx(tc.callerID, "ses_1", tc.role)
					if tc.clientVer != "" {
						ctx = WithClientVersion(ctx, tc.clientVer)
					}
					ctx, tracker := audit.WithTracker(ctx)

					got, err := svc.IssueGatewayTicket(ctx, "ins_1")
					if err != nil {
						t.Fatalf("IssueGatewayTicket() err = %v", err)
					}
					if !strings.HasPrefix(got.Ticket, GatewayTicketPrefix) {
						t.Fatalf("unexpected ticket prefix: %q", got.Ticket)
					}
					if !got.ExpiresAt.Equal(now.Add(GatewayTicketTTL)) {
						t.Fatalf("ExpiresAt = %v, want %v", got.ExpiresAt, now.Add(GatewayTicketTTL))
					}
					if db.deleteTicketCalls.Load() != 1 || db.createTicketCalls.Load() != 1 || db.auditCalls.Load() != 1 {
						t.Fatalf("write calls del=%d create=%d audit=%d, want 1/1/1",
							db.deleteTicketCalls.Load(), db.createTicketCalls.Load(), db.auditCalls.Load())
					}
					if ok, _ := tracker.Recorded(); !ok {
						t.Fatal("expected audit tracker success=true")
					}
					var params map[string]any
					if err := json.Unmarshal(db.lastAuditParamsJSON, &params); err != nil {
						t.Fatalf("unmarshal audit params: %v", err)
					}
					if params["ticket_id"] != db.lastCreatedTicketID || db.lastCreatedTicketID == "" {
						t.Fatalf("audit ticket_id=%v != created ticket_id=%q", params["ticket_id"], db.lastCreatedTicketID)
					}
					if params["access"] != tc.wantAccess {
						t.Fatalf("audit access=%v, want %q", params["access"], tc.wantAccess)
					}
					if tc.wantAccess == "owner" && db.getGrantCalls.Load() != 0 {
						t.Fatalf("owner path must not query GetActiveBreakGlassGrant, got %d calls", db.getGrantCalls.Load())
					}
					if base.txCommits.Load() != 1 || base.txRollbacks.Load() != 0 {
						t.Fatalf("commits=%d rollbacks=%d, want 1/0", base.txCommits.Load(), base.txRollbacks.Load())
					}
					if mode.batched {
						wantSendBatches := int64(2) // owner: 1 post-lock read batch + 1 write batch
						if tc.wantAccess != "owner" {
							wantSendBatches = 3 // non-owner: 1 access batch + 1 policy batch + 1 write batch
						}
						if base.sendBatchCalls.Load() != wantSendBatches {
							t.Fatalf("sendBatchCalls = %d, want %d", base.sendBatchCalls.Load(), wantSendBatches)
						}
						if len(base.sendBatchSizes) != int(wantSendBatches) || base.sendBatchSizes[len(base.sendBatchSizes)-1] != 3 {
							t.Fatalf("sendBatchSizes = %v, want trailing write batch of 3 (delete+create+audit)", base.sendBatchSizes)
						}
						if base.rtts.Load() != tc.wantRTTs {
							t.Fatalf("batched RTTs = %d, want %d", base.rtts.Load(), tc.wantRTTs)
						}
					}
				})
			}
		})
	}
}

func TestIssueGatewayTicket_ErrorPrecedenceAndRollback(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name        string
		callerID    string
		role        string
		clientVer   string
		mutateDB    func(db *connectBatchFakeDB)
		wantCode    errs.Code
		wantSubstr  string
		wantWrites  int64
		wantAuditOK bool
	}{
		{
			name:     "missing_instance_beats_session_and_policy",
			callerID: "usr_owner",
			role:     authz.Member,
			mutateDB: func(db *connectBatchFakeDB) {
				db.instErr = pgx.ErrNoRows
				db.sessionUserErr = errors.New("session boom")
			},
			wantCode: errs.CodeNotFound,
		},
		{
			name:     "tenant_suspended_beats_expired_session",
			callerID: "usr_owner",
			role:     authz.Member,
			mutateDB: func(db *connectBatchFakeDB) {
				db.accessRow.TenantStatus = "suspended"
				db.sessionUserErr = pgx.ErrNoRows
			},
			wantCode: errs.CodeTenantSuspended,
		},
		{
			name:     "archived_project_beats_expired_session",
			callerID: "usr_owner",
			role:     authz.Member,
			mutateDB: func(db *connectBatchFakeDB) {
				db.accessRow.ProjectStatus = "archived"
				db.sessionUserErr = pgx.ErrNoRows
			},
			wantCode:   errs.CodePermissionDenied,
			wantSubstr: "archived",
		},
		{
			name:     "owner_membership_revoked",
			callerID: "usr_owner",
			role:     authz.Member,
			mutateDB: func(db *connectBatchFakeDB) {
				db.accessRow.MembershipStatus = "suspended"
			},
			wantCode:   errs.CodePermissionDenied,
			wantSubstr: "revoked",
		},
		{
			name:     "non_owner_no_grant_beats_expired_session",
			callerID: "usr_other",
			role:     authz.Member,
			mutateDB: func(db *connectBatchFakeDB) {
				db.grant = nil
				db.sessionUserErr = pgx.ErrNoRows
			},
			wantCode: errs.CodeNotFound,
		},
		{
			name:     "non_owner_grant_query_error_propagates",
			callerID: "usr_admin",
			role:     authz.TenantAdmin,
			mutateDB: func(db *connectBatchFakeDB) {
				db.grantErr = errors.New("grant db timeout")
			},
			wantCode:   errs.CodeInternal,
			wantSubstr: "grant db timeout",
		},
		{
			name:     "expired_login_session_beats_policy_error",
			callerID: "usr_owner",
			role:     authz.Member,
			mutateDB: func(db *connectBatchFakeDB) {
				db.sessionUserErr = pgx.ErrNoRows
				db.platformErr = errors.New("policy boom")
			},
			wantCode: errs.CodeUnauthenticated,
		},
		{
			name:      "client_version_below_minimum_rejected",
			callerID:  "usr_owner",
			role:      authz.Member,
			clientVer: "0.5.0",
			wantCode:  errs.CodeClientUpgradeRequired,
		},
		{
			name:     "incomplete_binding_empty_runtime_id_rejected_before_write_batch",
			callerID: "usr_owner",
			role:     authz.Member,
			mutateDB: func(db *connectBatchFakeDB) {
				db.inst.RuntimeVersionID = ""
				db.inst.SandboxRuntimeVersionID = pgtype.Text{}
			},
			wantCode:   errs.CodeInternal,
			wantSubstr: "incomplete gateway ticket binding",
			wantWrites: 0,
		},
		{
			name:     "create_ticket_failure_rolls_back_and_does_not_mark_audit",
			callerID: "usr_owner",
			role:     authz.Member,
			mutateDB: func(db *connectBatchFakeDB) {
				db.createTicketErr = errors.New("unique violation")
			},
			wantCode:   errs.CodeInternal,
			wantSubstr: "unique violation",
			wantWrites: 1,
		},
		{
			name:     "audit_failure_rolls_back_write_batch",
			callerID: "usr_owner",
			role:     authz.Member,
			mutateDB: func(db *connectBatchFakeDB) {
				db.auditErr = errors.New("audit disk full")
			},
			wantCode:   errs.CodeInternal,
			wantSubstr: "audit disk full",
			wantWrites: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var codes []errs.Code
			for _, mode := range connectStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := defaultConnectFakeDB()
					if tc.mutateDB != nil {
						tc.mutateDB(db)
					}
					st, base := mode.make(db)
					svc := &InstanceService{
						store: st,
						clock: fixedClock(now),
						audit: audit.NewRecorder(fixedClock(now)),
					}
					ctx := ownerConnectCtx(tc.callerID, "ses_1", tc.role)
					if tc.clientVer != "" {
						ctx = WithClientVersion(ctx, tc.clientVer)
					}
					ctx, tracker := audit.WithTracker(ctx)

					_, err := svc.IssueGatewayTicket(ctx, "ins_1")
					if err == nil {
						t.Fatalf("expected error %s", tc.wantCode)
					}
					gotCode := errs.From(err).Code
					if gotCode != tc.wantCode {
						t.Fatalf("code = %q (err=%v), want %q", gotCode, err, tc.wantCode)
					}
					if tc.wantSubstr != "" && !strings.Contains(err.Error(), tc.wantSubstr) {
						t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantSubstr)
					}
					if db.createTicketCalls.Load() != tc.wantWrites {
						t.Fatalf("createTicketCalls = %d, want %d", db.createTicketCalls.Load(), tc.wantWrites)
					}
					if base.txCommits.Load() != 0 || base.txRollbacks.Load() != 1 {
						t.Fatalf("commits=%d rollbacks=%d, want 0/1", base.txCommits.Load(), base.txRollbacks.Load())
					}
					if ok, _ := tracker.Recorded(); ok != tc.wantAuditOK {
						t.Fatalf("audit tracker recorded = %v, want %v", ok, tc.wantAuditOK)
					}
					codes = append(codes, gotCode)
				})
			}
			if len(codes) == 2 && codes[0] != codes[1] {
				t.Fatalf("batch vs fallback error code mismatch: %v vs %v", codes[0], codes[1])
			}
		})
	}
}

type advancingClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *advancingClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *advancingClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func TestInstanceConnect_Tx2PostLockSessionExpiration(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, mode := range connectStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			clk := &advancingClock{now: start}
			db := defaultConnectFakeDB()
			db.sessionExpiresAt = start.Add(5 * time.Second)
			db.onGetInstanceForShare = func() {
				// Simulate waiting on FOR SHARE row lock until session expires.
				clk.Advance(10 * time.Second)
			}
			st, base := mode.make(db)
			pairing := &recordingAbortPairing{}
			svc := NewInstanceService(st, audit.NewRecorder(clk), clk, nil, ConnectOptions{
				Pairing:   pairing,
				EnvScheme: "https",
				EnvDomain: "env.example",
			})

			ctx := ownerConnectCtx("usr_owner", "ses_1", authz.Member)
			_, err := svc.Connect(ctx, "ins_1", false)
			if err == nil {
				t.Fatal("expected Tx 2 to reject session that expired during FOR SHARE lock wait")
			}
			if got := errs.From(err).Code; got != errs.CodeUnauthenticated {
				t.Fatalf("code = %q (err=%v), want CodeUnauthenticated", got, err)
			}
			if pairing.issueCalls != 1 || len(pairing.abortedIDs) != 1 || pairing.abortedIDs[0] != "pair_123" {
				t.Fatalf("pairing issue=%d aborted=%v, want 1/[pair_123]", pairing.issueCalls, pairing.abortedIDs)
			}
			if db.auditCalls.Load() != 0 || base.txRollbacks.Load() != 1 {
				t.Fatalf("auditCalls=%d rollbacks=%d, want 0/1", db.auditCalls.Load(), base.txRollbacks.Load())
			}
		})
	}
}

func TestIssueGatewayTicket_PostLockExpirationSemantics(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	t.Run("session_expires_during_for_share_lock_wait", func(t *testing.T) {
		t.Parallel()
		for _, mode := range connectStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				clk := &advancingClock{now: start}
				db := defaultConnectFakeDB()
				db.sessionExpiresAt = start.Add(5 * time.Second)
				db.onGetInstanceForShare = func() {
					clk.Advance(10 * time.Second)
				}
				st, base := mode.make(db)
				svc := &InstanceService{store: st, clock: clk, audit: audit.NewRecorder(clk)}
				ctx := ownerConnectCtx("usr_owner", "ses_1", authz.Member)

				_, err := svc.IssueGatewayTicket(ctx, "ins_1")
				if err == nil {
					t.Fatal("expected IssueGatewayTicket to reject session expired during FOR SHARE wait")
				}
				if got := errs.From(err).Code; got != errs.CodeUnauthenticated {
					t.Fatalf("code = %q (err=%v), want CodeUnauthenticated", got, err)
				}
				if db.createTicketCalls.Load() != 0 || db.auditCalls.Load() != 0 || base.txRollbacks.Load() != 1 {
					t.Fatalf("writes=%d audits=%d rollbacks=%d, want 0/0/1",
						db.createTicketCalls.Load(), db.auditCalls.Load(), base.txRollbacks.Load())
				}
			})
		}
	})

	t.Run("break_glass_grant_expires_during_for_share_lock_wait", func(t *testing.T) {
		t.Parallel()
		for _, mode := range connectStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				clk := &advancingClock{now: start}
				db := defaultConnectFakeDB()
				db.grant = &sqlc.BreakGlassGrant{
					ID:          accessTestGrantID,
					TenantID:    "tnt_1",
					ProjectID:   "prj_1",
					InstanceID:  "ins_1",
					OwnerID:     "usr_owner",
					RequesterID: "usr_admin",
					Status:      domain.BreakGlassActive,
					Kind:        domain.GrantKindBreakGlass,
					ExpiresAt:   pgtype.Timestamptz{Time: start.Add(5 * time.Second), Valid: true},
				}
				db.membershipRole = authz.TenantAdmin
				db.onGetInstanceForShare = func() {
					clk.Advance(10 * time.Second)
				}
				st, base := mode.make(db)
				svc := &InstanceService{store: st, clock: clk, audit: audit.NewRecorder(clk)}
				ctx := ownerConnectCtx("usr_admin", "ses_1", authz.TenantAdmin)

				_, err := svc.IssueGatewayTicket(ctx, "ins_1")
				if err == nil {
					t.Fatal("expected IssueGatewayTicket to reject grant expired during FOR SHARE wait")
				}
				if got := errs.From(err).Code; got != errs.CodeNotFound {
					t.Fatalf("code = %q (err=%v), want CodeNotFound", got, err)
				}
				if db.createTicketCalls.Load() != 0 || db.auditCalls.Load() != 0 || base.txRollbacks.Load() != 1 {
					t.Fatalf("writes=%d audits=%d rollbacks=%d, want 0/0/1",
						db.createTicketCalls.Load(), db.auditCalls.Load(), base.txRollbacks.Load())
				}
			})
		}
	})

	t.Run("non_owner_session_expires_during_access_check", func(t *testing.T) {
		t.Parallel()
		for _, mode := range connectStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				clk := &advancingClock{now: start}
				db := defaultConnectFakeDB()
				db.sessionExpiresAt = start.Add(5 * time.Second)
				db.grant = &sqlc.BreakGlassGrant{
					ID:          accessTestGrantID,
					TenantID:    "tnt_1",
					ProjectID:   "prj_1",
					InstanceID:  "ins_1",
					OwnerID:     "usr_owner",
					RequesterID: "usr_admin",
					Status:      domain.BreakGlassActive,
					Kind:        domain.GrantKindBreakGlass,
					ExpiresAt:   pgtype.Timestamptz{Time: start.Add(time.Hour), Valid: true},
				}
				db.membershipRole = authz.TenantAdmin
				db.onGetMembership = func() {
					clk.Advance(10 * time.Second)
				}
				st, base := mode.make(db)
				svc := &InstanceService{store: st, clock: clk, audit: audit.NewRecorder(clk)}
				ctx := ownerConnectCtx("usr_admin", "ses_1", authz.TenantAdmin)

				_, err := svc.IssueGatewayTicket(ctx, "ins_1")
				if err == nil {
					t.Fatal("expected IssueGatewayTicket to reject non-owner session expired during access check")
				}
				if got := errs.From(err).Code; got != errs.CodeUnauthenticated {
					t.Fatalf("code = %q (err=%v), want CodeUnauthenticated", got, err)
				}
				if db.createTicketCalls.Load() != 0 || db.auditCalls.Load() != 0 || base.txRollbacks.Load() != 1 {
					t.Fatalf("writes=%d audits=%d rollbacks=%d, want 0/0/1",
						db.createTicketCalls.Load(), db.auditCalls.Load(), base.txRollbacks.Load())
				}
			})
		}
	})
}

func TestIssueGatewayTicket_OwnerSkipsBreakGlassGrantQueryEvenOnGrantTableError(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, withVersion := range []bool{false, true} {
		name := "NoClientVersion"
		if withVersion {
			name = "WithClientVersion"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, mode := range connectStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					t.Parallel()
					db := defaultConnectFakeDB()
					db.grantErr = errors.New("break_glass_grants table unavailable")
					st, base := mode.make(db)
					svc := &InstanceService{store: st, clock: fixedClock(now), audit: audit.NewRecorder(fixedClock(now))}
					ctx := ownerConnectCtx("usr_owner", "ses_1", authz.Member)
					if withVersion {
						ctx = WithClientVersion(ctx, "1.5.0")
					}
					got, err := svc.IssueGatewayTicket(ctx, "ins_1")
					if err != nil {
						t.Fatalf("owner IssueGatewayTicket failed despite skipping grants: %v", err)
					}
					if !strings.HasPrefix(got.Ticket, GatewayTicketPrefix) {
						t.Fatalf("unexpected ticket: %q", got.Ticket)
					}
					if db.getGrantCalls.Load() != 0 {
						t.Fatalf("owner path queried GetActiveBreakGlassGrant %d times, want 0", db.getGrantCalls.Load())
					}
					if base.txCommits.Load() != 1 || base.txRollbacks.Load() != 0 {
						t.Fatalf("commits=%d rollbacks=%d, want 1/0", base.txCommits.Load(), base.txRollbacks.Load())
					}
				})
			}
		})
	}
}

func TestCombinedErrorPrecedenceMatrix_BatchAndFallbackParity(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	exp := now.Add(time.Hour)
	remoteDisabledJSON := []byte(`{"allowed_clients":["desktop"]}`)

	sessBoom := errors.New("session sql error")
	platBoom := errors.New("platform policy sql error")
	tenBoom := errors.New("tenant policy sql error")
	rtBoom := errors.New("runtime version sql error")

	withValidBreakGlass := func(db *connectBatchFakeDB) {
		db.grant = &sqlc.BreakGlassGrant{
			ID:          accessTestGrantID,
			TenantID:    "tnt_1",
			ProjectID:   "prj_1",
			InstanceID:  "ins_1",
			OwnerID:     "usr_owner",
			RequesterID: "usr_admin",
			Status:      domain.BreakGlassActive,
			Kind:        domain.GrantKindBreakGlass,
			ExpiresAt:   pgtype.Timestamptz{Time: exp, Valid: true},
		}
		db.membershipRole = authz.TenantAdmin
	}

	withValidShare := func(db *connectBatchFakeDB) {
		db.grant = &sqlc.BreakGlassGrant{
			ID:          accessTestGrantID,
			TenantID:    "tnt_1",
			ProjectID:   "prj_1",
			InstanceID:  "ins_1",
			OwnerID:     "usr_owner",
			RequesterID: "usr_share",
			Status:      domain.BreakGlassActive,
			Kind:        domain.GrantKindShare,
			ExpiresAt:   pgtype.Timestamptz{Time: exp, Valid: true},
		}
		db.projectRole = authz.ProjectMember
	}

	t.Run("IssueGatewayTicket", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name      string
			callerID  string
			role      string
			mutateDB  func(db *connectBatchFakeDB)
			wantCode  errs.Code
			wantErrIs error
			notErrIs  error
		}{
			{
				name:     "owner_accessDenied_plus_sessErr",
				callerID: "usr_owner",
				role:     authz.Member,
				mutateDB: func(db *connectBatchFakeDB) {
					db.accessRow.TenantStatus = "suspended"
					db.sessionUserErr = sessBoom
				},
				wantCode: errs.CodeTenantSuspended,
				notErrIs: sessBoom,
			},
			{
				name:     "owner_accessDenied_plus_runtimeErr",
				callerID: "usr_owner",
				role:     authz.Member,
				mutateDB: func(db *connectBatchFakeDB) {
					db.accessRow.ProjectStatus = "archived"
					db.runtimeErr = rtBoom
				},
				wantCode: errs.CodePermissionDenied,
				notErrIs: rtBoom,
			},
			{
				name:     "owner_sessNoRows_plus_platErr",
				callerID: "usr_owner",
				role:     authz.Member,
				mutateDB: func(db *connectBatchFakeDB) {
					db.sessionUserErr = pgx.ErrNoRows
					db.platformErr = platBoom
				},
				wantCode: errs.CodeUnauthenticated,
				notErrIs: platBoom,
			},
			{
				name:     "owner_sessNoRows_plus_runtimeErr",
				callerID: "usr_owner",
				role:     authz.Member,
				mutateDB: func(db *connectBatchFakeDB) {
					db.sessionUserErr = pgx.ErrNoRows
					db.runtimeErr = rtBoom
				},
				wantCode: errs.CodeUnauthenticated,
				notErrIs: rtBoom,
			},
			{
				name:     "owner_remotePolicyDisabled_plus_runtimeErr",
				callerID: "usr_owner",
				role:     authz.Member,
				mutateDB: func(db *connectBatchFakeDB) {
					db.platformPolicy = remoteDisabledJSON
					db.runtimeErr = rtBoom
				},
				wantCode: errs.CodeT3PolicyBlocked,
				notErrIs: rtBoom,
			},
			{
				name:     "owner_platErr_plus_runtimeErr",
				callerID: "usr_owner",
				role:     authz.Member,
				mutateDB: func(db *connectBatchFakeDB) {
					db.platformErr = platBoom
					db.runtimeErr = rtBoom
				},
				wantCode:  errs.CodeInternal,
				wantErrIs: platBoom,
				notErrIs:  rtBoom,
			},
			{
				name:     "non_owner_breakGlass_accessDenied_plus_sessErr",
				callerID: "usr_admin",
				role:     authz.TenantAdmin,
				mutateDB: func(db *connectBatchFakeDB) {
					withValidBreakGlass(db)
					db.accessRow.TenantStatus = "suspended"
					db.sessionUserErr = sessBoom
				},
				wantCode: errs.CodeTenantSuspended,
				notErrIs: sessBoom,
			},
			{
				name:     "non_owner_share_granteeRemoved_plus_runtimeErr",
				callerID: "usr_share",
				role:     authz.Member,
				mutateDB: func(db *connectBatchFakeDB) {
					withValidShare(db)
					db.projectRole = ""
					db.runtimeErr = rtBoom
				},
				wantCode: errs.CodeNotFound,
				notErrIs: rtBoom,
			},
			{
				name:     "non_owner_breakGlass_sessNoRows_plus_platErr",
				callerID: "usr_admin",
				role:     authz.TenantAdmin,
				mutateDB: func(db *connectBatchFakeDB) {
					withValidBreakGlass(db)
					db.sessionUserErr = pgx.ErrNoRows
					db.platformErr = platBoom
				},
				wantCode: errs.CodeUnauthenticated,
				notErrIs: platBoom,
			},
			{
				name:     "non_owner_breakGlass_sessNoRows_plus_runtimeErr",
				callerID: "usr_admin",
				role:     authz.TenantAdmin,
				mutateDB: func(db *connectBatchFakeDB) {
					withValidBreakGlass(db)
					db.sessionUserErr = pgx.ErrNoRows
					db.runtimeErr = rtBoom
				},
				wantCode: errs.CodeUnauthenticated,
				notErrIs: rtBoom,
			},
			{
				name:     "non_owner_breakGlass_remotePolicyDisabled_plus_runtimeErr",
				callerID: "usr_admin",
				role:     authz.TenantAdmin,
				mutateDB: func(db *connectBatchFakeDB) {
					withValidBreakGlass(db)
					db.platformPolicy = remoteDisabledJSON
					db.runtimeErr = rtBoom
				},
				wantCode: errs.CodeT3PolicyBlocked,
				notErrIs: rtBoom,
			},
			{
				name:     "non_owner_breakGlass_platErr_plus_runtimeErr",
				callerID: "usr_admin",
				role:     authz.TenantAdmin,
				mutateDB: func(db *connectBatchFakeDB) {
					withValidBreakGlass(db)
					db.platformErr = platBoom
					db.runtimeErr = rtBoom
				},
				wantCode:  errs.CodeInternal,
				wantErrIs: platBoom,
				notErrIs:  rtBoom,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var codes []errs.Code
				for _, mode := range connectStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := defaultConnectFakeDB()
						tc.mutateDB(db)
						st, base := mode.make(db)
						svc := &InstanceService{store: st, clock: fixedClock(now), audit: audit.NewRecorder(fixedClock(now))}
						ctx := WithClientVersion(ownerConnectCtx(tc.callerID, "ses_1", tc.role), "1.5.0")

						_, err := svc.IssueGatewayTicket(ctx, "ins_1")
						if err == nil {
							t.Fatalf("expected error %s, got nil", tc.wantCode)
						}
						gotCode := errs.From(err).Code
						if gotCode != tc.wantCode {
							t.Fatalf("code = %q (err=%v), want %q", gotCode, err, tc.wantCode)
						}
						if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
							t.Fatalf("expected errors.Is(err, %v), got %v", tc.wantErrIs, err)
						}
						if tc.notErrIs != nil && errors.Is(err, tc.notErrIs) {
							t.Fatalf("lower-precedence error %v leaked in %v", tc.notErrIs, err)
						}
						if db.createTicketCalls.Load() != 0 || base.txRollbacks.Load() != 1 {
							t.Fatalf("writes=%d rollbacks=%d, want 0/1", db.createTicketCalls.Load(), base.txRollbacks.Load())
						}
						codes = append(codes, gotCode)
					})
				}
				if len(codes) == 2 && codes[0] != codes[1] {
					t.Fatalf("batch vs fallback mismatch: %v vs %v", codes[0], codes[1])
				}
			})
		}
	})

	t.Run("ConnectTx2", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name        string
			mutateOnTx2 func(db *connectBatchFakeDB)
			wantCode    errs.Code
			wantErrIs   error
			notErrIs    error
		}{
			{
				name: "accessDenied_plus_sessErr",
				mutateOnTx2: func(db *connectBatchFakeDB) {
					db.accessRow.TenantStatus = "suspended"
					db.sessionUserErr = sessBoom
				},
				wantCode: errs.CodeTenantSuspended,
				notErrIs: sessBoom,
			},
			{
				name: "accessDenied_plus_runtimeErr",
				mutateOnTx2: func(db *connectBatchFakeDB) {
					db.accessRow.ProjectStatus = "archived"
					db.runtimeErr = rtBoom
				},
				wantCode: errs.CodePermissionDenied,
				notErrIs: rtBoom,
			},
			{
				name: "sessNoRows_plus_platErr",
				mutateOnTx2: func(db *connectBatchFakeDB) {
					db.sessionUserErr = pgx.ErrNoRows
					db.platformErr = platBoom
				},
				wantCode: errs.CodeUnauthenticated,
				notErrIs: platBoom,
			},
			{
				name: "sessNoRows_plus_runtimeErr",
				mutateOnTx2: func(db *connectBatchFakeDB) {
					db.sessionUserErr = pgx.ErrNoRows
					db.runtimeErr = rtBoom
				},
				wantCode: errs.CodeUnauthenticated,
				notErrIs: rtBoom,
			},
			{
				name: "remotePolicyDisabled_plus_runtimeErr",
				mutateOnTx2: func(db *connectBatchFakeDB) {
					db.platformPolicy = remoteDisabledJSON
					db.runtimeErr = rtBoom
				},
				wantCode: errs.CodeT3PolicyBlocked,
				notErrIs: rtBoom,
			},
			{
				name: "platErr_plus_runtimeErr",
				mutateOnTx2: func(db *connectBatchFakeDB) {
					db.platformErr = platBoom
					db.runtimeErr = rtBoom
				},
				wantCode:  errs.CodeInternal,
				wantErrIs: platBoom,
				notErrIs:  rtBoom,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var codes []errs.Code
				for _, mode := range connectStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := defaultConnectFakeDB()
						st, base := mode.make(db)
						pairing := &recordingAbortPairing{
							onIssue: func(context.Context, sqlc.AgentInstance) {
								tc.mutateOnTx2(db)
							},
						}
						svc := NewInstanceService(st, audit.NewRecorder(fixedClock(now)), fixedClock(now), nil, ConnectOptions{
							Pairing:   pairing,
							EnvScheme: "https",
							EnvDomain: "env.example",
						})
						ctx := WithClientVersion(ownerConnectCtx("usr_owner", "ses_1", authz.Member), "1.5.0")

						_, err := svc.Connect(ctx, "ins_1", false)
						if err == nil {
							t.Fatalf("expected error %s, got nil", tc.wantCode)
						}
						gotCode := errs.From(err).Code
						if gotCode != tc.wantCode {
							t.Fatalf("code = %q (err=%v), want %q", gotCode, err, tc.wantCode)
						}
						if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
							t.Fatalf("expected errors.Is(err, %v), got %v", tc.wantErrIs, err)
						}
						if tc.notErrIs != nil && errors.Is(err, tc.notErrIs) {
							t.Fatalf("lower-precedence error %v leaked in %v", tc.notErrIs, err)
						}
						if len(pairing.abortedIDs) != 1 || pairing.abortedIDs[0] != "pair_123" {
							t.Fatalf("AbortBreakGlassPairing = %v, want [pair_123]", pairing.abortedIDs)
						}
						if db.auditCalls.Load() != 0 || base.txRollbacks.Load() != 1 {
							t.Fatalf("audits=%d rollbacks=%d, want 0/1", db.auditCalls.Load(), base.txRollbacks.Load())
						}
						codes = append(codes, gotCode)
					})
				}
				if len(codes) == 2 && codes[0] != codes[1] {
					t.Fatalf("batch vs fallback mismatch: %v vs %v", codes[0], codes[1])
				}
			})
		}
	})

	t.Run("ConnectTx1", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name      string
			mutateDB  func(db *connectBatchFakeDB)
			wantCode  errs.Code
			wantErrIs error
			notErrIs  error
		}{
			{
				name: "accessDenied_plus_sessErr",
				mutateDB: func(db *connectBatchFakeDB) {
					db.accessRow.TenantStatus = "suspended"
					db.sessionUserErr = sessBoom
				},
				wantCode: errs.CodeTenantSuspended,
				notErrIs: sessBoom,
			},
			{
				name: "sessNoRows_plus_platErr",
				mutateDB: func(db *connectBatchFakeDB) {
					db.sessionUserErr = pgx.ErrNoRows
					db.platformErr = platBoom
				},
				wantCode: errs.CodeUnauthenticated,
				notErrIs: platBoom,
			},
			{
				name: "remotePolicyDisabled_plus_runtimeErr",
				mutateDB: func(db *connectBatchFakeDB) {
					db.platformPolicy = remoteDisabledJSON
					db.runtimeErr = rtBoom
				},
				wantCode: errs.CodeT3PolicyBlocked,
				notErrIs: rtBoom,
			},
			{
				name: "platErr_plus_tenErr",
				mutateDB: func(db *connectBatchFakeDB) {
					db.platformErr = platBoom
					db.tenantErr = tenBoom
				},
				wantCode:  errs.CodeInternal,
				wantErrIs: platBoom,
				notErrIs:  tenBoom,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var codes []errs.Code
				for _, mode := range connectStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := defaultConnectFakeDB()
						tc.mutateDB(db)
						st, _ := mode.make(db)
						pairing := &recordingAbortPairing{}
						svc := NewInstanceService(st, audit.NewRecorder(fixedClock(now)), fixedClock(now), nil, ConnectOptions{
							Pairing:   pairing,
							EnvScheme: "https",
							EnvDomain: "env.example",
						})
						ctx := WithClientVersion(ownerConnectCtx("usr_owner", "ses_1", authz.Member), "1.5.0")

						_, err := svc.Connect(ctx, "ins_1", false)
						if err == nil {
							t.Fatalf("expected error %s, got nil", tc.wantCode)
						}
						gotCode := errs.From(err).Code
						if gotCode != tc.wantCode {
							t.Fatalf("code = %q (err=%v), want %q", gotCode, err, tc.wantCode)
						}
						if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
							t.Fatalf("expected errors.Is(err, %v), got %v", tc.wantErrIs, err)
						}
						if tc.notErrIs != nil && errors.Is(err, tc.notErrIs) {
							t.Fatalf("lower-precedence error %v leaked in %v", tc.notErrIs, err)
						}
						if pairing.issueCalls != 0 {
							t.Fatalf("IssuePairing must not be called on Tx 1 error, got %d", pairing.issueCalls)
						}
						codes = append(codes, gotCode)
					})
				}
				if len(codes) == 2 && codes[0] != codes[1] {
					t.Fatalf("batch vs fallback mismatch: %v vs %v", codes[0], codes[1])
				}
			})
		}
	})
}

// baselineSequentialConnect mirrors the pre-optimization InstanceService.Connect (two WithScope txs with sequential queries).
func baselineSequentialConnect(ctx context.Context, s *InstanceService, instanceID string) (*ConnectResult, error) {
	if err := requireHumanSession(ctx); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	var inst sqlc.AgentInstance
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if inst, err = ownedInstance(ctx, q, sc.TenantID, instanceID, p); err != nil {
			return err
		}
		if err := checkLoginSession(ctx, q, s.clock.Now()); err != nil {
			return err
		}
		if err := checkClientVersionForInstance(ctx, q, inst); err != nil {
			return err
		}
		return connectStateErr(inst)
	})
	if err != nil {
		return nil, err
	}
	pairing, err := s.conn.Pairing.IssuePairing(ctx, inst)
	if err != nil {
		return nil, err
	}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		current, err := ownedInstance(ctx, q, sc.TenantID, instanceID, p)
		if err != nil {
			return err
		}
		if err := checkLoginSession(ctx, q, s.clock.Now()); err != nil {
			return err
		}
		if err := checkClientVersionForInstance(ctx, q, current); err != nil {
			return err
		}
		if !sameInstanceRun(inst, current) || current.State != string(domain.StateRunning) {
			return errs.New(errs.CodeInstanceUnavailable, "instance changed during pairing")
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "connectInstance", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"pairing_id": pairing.ID, "scopes": len(pairing.Scopes)},
		})
	})
	if err != nil {
		return nil, err
	}
	return &ConnectResult{Credential: pairing.Credential}, nil
}

// baselineSequentialIssueGatewayTicket mirrors the pre-optimization InstanceService.IssueGatewayTicket (one WithScope tx with sequential reads+writes).
func baselineSequentialIssueGatewayTicket(ctx context.Context, s *InstanceService, instanceID string) (*GatewayTicket, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	id, ok := auth.FromContext(ctx)
	if !ok || id.SessionID == "" {
		return nil, errs.New(errs.CodeUnauthenticated, "a login session is required")
	}
	token, hash, err := auth.NewOpaqueToken(GatewayTicketPrefix)
	if err != nil {
		return nil, err
	}
	out := &GatewayTicket{Ticket: token, ExpiresAt: s.clock.Now().Add(GatewayTicketTTL)}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		inst, err := q.GetInstanceForShare(ctx, sqlc.GetInstanceForShareParams{TenantID: sc.TenantID, ID: instanceID})
		if err != nil {
			return notFoundOr(err, "instance")
		}
		row, dec, err := loadAccessDecision(ctx, q, sc.TenantID, instanceID, p.UserID, s.clock.Now(), true)
		if err != nil {
			return err
		}
		if err := decisionError(dec); err != nil {
			return err
		}
		if err := checkLoginSession(ctx, q, s.clock.Now()); err != nil {
			return err
		}
		if err := checkClientVersionForInstance(ctx, q, inst); err != nil {
			return err
		}
		if err := q.DeleteExpiredGatewayTickets(ctx, sqlc.DeleteExpiredGatewayTicketsParams{
			TenantID: sc.TenantID, Before: ts(s.clock.Now().Add(-time.Hour)),
		}); err != nil {
			return err
		}
		out.ExpiresAt = s.clock.Now().Add(GatewayTicketTTL)
		ticketID, err := persistGatewayTicket(ctx, q, hash, out.ExpiresAt, gatewayTicketBinding{
			TenantID: sc.TenantID, InstanceID: row.ID, UserID: p.UserID, SessionID: id.SessionID,
			Purpose: GatewayTicketPurposeInstance, AccessKind: dec.Kind, GrantID: accessGrantID(dec.Grant),
			Scopes: accessScopesForDecision(dec), Version: clientVersionEvidenceFromContext(ctx), Run: instanceRunGeneration(inst),
		})
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createGatewayTicket", ResourceType: "instance", ResourceID: row.ID,
			Params: map[string]any{"ticket_id": ticketID, "access": string(dec.Kind)},
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func BenchmarkInstanceConnect(b *testing.B) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		b.Fatalf("GenerateKey: %v", err)
	}
	signer, err := auth.NewAssertionSigner(priv.Seed(), "https://opengent.example", clock.Real{})
	if err != nil {
		b.Fatalf("NewAssertionSigner: %v", err)
	}
	ctxNoVer := ownerConnectCtx("usr_owner", "ses_1", authz.Member)
	ctxWithVer := WithClientVersion(ctxNoVer, "1.5.0")

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			for _, ver := range []struct {
				name string
				ctx  context.Context
			}{
				{name: "NoClientVersion", ctx: ctxNoVer},
				{name: "WithClientVersion_TrustedIssuer", ctx: ctxWithVer},
			} {
				b.Run(ver.name, func(b *testing.B) {
					b.Run("Before_Sequential_WithScope", func(b *testing.B) {
						db := defaultConnectFakeDB()
						db.skipHistory = true
						st := &connectFallbackStore{connectBatchBaseStore: connectBatchBaseStore{
							db: db, rttDelay: rtt.delay, skipHistory: true,
						}}
						var pairing PairingIssuer = staticPairingIssuer{}
						if ver.name == "WithClientVersion_TrustedIssuer" {
							pairing = NewTrustedIssuer(st, signer, &fakeRuntimePairing{})
						}
						svc := NewInstanceService(st, audit.NewRecorder(fixedClock(now)), fixedClock(now), nil, ConnectOptions{
							Pairing: pairing, EnvScheme: "https", EnvDomain: "env.example",
						})
						b.ResetTimer()
						for range b.N {
							if _, err := baselineSequentialConnect(ver.ctx, svc, "ins_1"); err != nil {
								b.Fatalf("baseline Connect: %v", err)
							}
						}
						b.StopTimer()
						b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
						b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
					})

					b.Run("After_Batched", func(b *testing.B) {
						db := defaultConnectFakeDB()
						db.skipHistory = true
						st := &connectBatchStore{connectBatchBaseStore: connectBatchBaseStore{
							db: db, rttDelay: rtt.delay, skipHistory: true,
						}}
						var pairing PairingIssuer = staticPairingIssuer{}
						if ver.name == "WithClientVersion_TrustedIssuer" {
							pairing = NewTrustedIssuer(st, signer, &fakeRuntimePairing{})
						}
						svc := NewInstanceService(st, audit.NewRecorder(fixedClock(now)), fixedClock(now), nil, ConnectOptions{
							Pairing: pairing, EnvScheme: "https", EnvDomain: "env.example",
						})
						b.ResetTimer()
						for range b.N {
							if _, err := svc.Connect(ver.ctx, "ins_1", false); err != nil {
								b.Fatalf("batched Connect: %v", err)
							}
						}
						b.StopTimer()
						b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
						b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
						b.ReportMetric(float64(st.readBatchCalls.Load())/float64(b.N), "read_batches/op")
						b.ReportMetric(float64(st.sendBatchCalls.Load())/float64(b.N), "tx_batches/op")
					})
				})
			}
		})
	}
}

func BenchmarkIssueGatewayTicket(b *testing.B) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ctxNoVer := ownerConnectCtx("usr_owner", "ses_1", authz.Member)
	ctxWithVer := WithClientVersion(ctxNoVer, "1.5.0")

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			for _, ver := range []struct {
				name string
				ctx  context.Context
			}{
				{name: "NoClientVersion", ctx: ctxNoVer},
				{name: "WithClientVersion", ctx: ctxWithVer},
			} {
				b.Run(ver.name, func(b *testing.B) {
					b.Run("Before_Sequential_WithScope", func(b *testing.B) {
						db := defaultConnectFakeDB()
						db.skipHistory = true
						st := &connectFallbackStore{connectBatchBaseStore: connectBatchBaseStore{
							db: db, rttDelay: rtt.delay, skipHistory: true,
						}}
						svc := &InstanceService{store: st, clock: fixedClock(now), audit: audit.NewRecorder(fixedClock(now))}
						b.ResetTimer()
						for range b.N {
							if _, err := baselineSequentialIssueGatewayTicket(ver.ctx, svc, "ins_1"); err != nil {
								b.Fatalf("baseline IssueGatewayTicket: %v", err)
							}
						}
						b.StopTimer()
						b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
						b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
					})

					b.Run("After_Batched", func(b *testing.B) {
						db := defaultConnectFakeDB()
						db.skipHistory = true
						st := &connectBatchStore{connectBatchBaseStore: connectBatchBaseStore{
							db: db, rttDelay: rtt.delay, skipHistory: true,
						}}
						svc := &InstanceService{store: st, clock: fixedClock(now), audit: audit.NewRecorder(fixedClock(now))}
						b.ResetTimer()
						for range b.N {
							if _, err := svc.IssueGatewayTicket(ver.ctx, "ins_1"); err != nil {
								b.Fatalf("batched IssueGatewayTicket: %v", err)
							}
						}
						b.StopTimer()
						b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
						b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
						b.ReportMetric(float64(st.sendBatchCalls.Load())/float64(b.N), "tx_batches/op")
					})
				})
			}
		})
	}
}
