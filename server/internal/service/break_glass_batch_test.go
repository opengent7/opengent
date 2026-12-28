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
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errBreakGlassBatchQueued = errors.New("test: sqlc query queued into break-glass read batch")

type breakGlassCapturedQuery struct {
	sql  string
	args []any
}

type breakGlassCaptureDBTX struct {
	queries []breakGlassCapturedQuery
}

func (c *breakGlassCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, breakGlassCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errBreakGlassBatchQueued
}

func (c *breakGlassCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, breakGlassCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errBreakGlassBatchQueued
}

func (c *breakGlassCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, breakGlassCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return breakGlassCaptureRow{}
}

type breakGlassCaptureRow struct{}

func (breakGlassCaptureRow) Scan(_ ...any) error { return errBreakGlassBatchQueued }

type breakGlassReplayDBTX struct {
	db       *breakGlassFakeDB
	captured []breakGlassCapturedQuery
	used     int
}

func (r *breakGlassReplayDBTX) nextCaptured() (breakGlassCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return breakGlassCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *breakGlassReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *breakGlassReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *breakGlassReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return breakGlassScanRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type breakGlassCountingDBTX struct {
	db     *breakGlassFakeDB
	onCall func()
}

func (c *breakGlassCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *breakGlassCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *breakGlassCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type breakGlassScanRow struct {
	val any
	err error
}

func (r breakGlassScanRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return scanStructFields(r.val, dest...)
}

type breakGlassFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	expiredGrants         []sqlc.BreakGlassGrant
	expireErr             error
	disqualifiedPages     map[string][]sqlc.ListDisqualifiedActiveBreakGlassGrantsRow
	disqualifiedFn        func(call int64, afterID string, maxRows int32) ([]sqlc.ListDisqualifiedActiveBreakGlassGrantsRow, error)
	disqualifiedErr       error
	sessionsToRevoke      []sqlc.BreakGlassGrant
	sessionsToRevokeFn    func(call int64) ([]sqlc.BreakGlassGrant, error)
	sessionsToRevokeErr   error
	instancesAnyState     map[[2]string]sqlc.AgentInstance
	instancesAnyStateErr  error
	grantsForUpdate       map[[2]string]sqlc.BreakGlassGrant
	grantsForUpdateErr    map[string]error
	revokedGrants         []string
	revokeGrantErr        error
	runtimeVersions       map[string]sqlc.RuntimeVersion
	usersByID             map[string]sqlc.User
	membershipsByKey      map[[2]string]sqlc.Membership
	projectMemberRolesMap map[[3]string]string

	projectRoles     []sqlc.ListMyProjectRolesRow
	projectRolesErr  error
	listGrants       []sqlc.BreakGlassGrant
	listGrantsFn     func(params sqlc.ListBreakGlassGrantsParams) ([]sqlc.BreakGlassGrant, error)
	listGrantsErr    error
	grantByKey       map[[2]string]sqlc.BreakGlassGrant
	getGrantErr      error
	instanceNames    map[[2]string]string
	instanceNamesErr error
	projectNames     map[[2]string]string
	projectNamesErr  error
	listUsersErr     error

	events                 []string
	listGrantsCallsParams  []sqlc.ListBreakGlassGrantsParams
	disqualifiedAfterIDs   []string
	markSessionsRevokedIDs []string
	backoffGrantIDs        []string
	enrichInstArgs         [][]string
	enrichProjArgs         [][]string
	enrichUserArgs         [][]string

	queries                atomic.Int64
	expireCalls            atomic.Int64
	disqualifiedCalls      atomic.Int64
	sessionsToRevokeCalls  atomic.Int64
	instancesAnyStateCalls atomic.Int64
	listRolesCalls         atomic.Int64
	listGrantsCalls        atomic.Int64
	getGrantCalls          atomic.Int64
	enrichInstCalls        atomic.Int64
	enrichProjCalls        atomic.Int64
	enrichUserCalls        atomic.Int64
}

func (d *breakGlassFakeDB) recordEvent(ev string) {
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	d.events = append(d.events, ev)
	d.mu.Unlock()
}

func (d *breakGlassFakeDB) eventSnapshot() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.events...)
}

func (d *breakGlassFakeDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "-- name: InsertAuditLog :exec"):
		d.recordEvent("insert_audit")
		return pgconn.NewCommandTag("INSERT 0 1"), nil

	case strings.Contains(sql, "-- name: MarkBreakGlassSessionsRevokedWithLegacyResweep :exec"):
		id, _ := args[2].(string)
		d.mu.Lock()
		if !d.skipHistory {
			d.markSessionsRevokedIDs = append(d.markSessionsRevokedIDs, id)
			d.events = append(d.events, "mark_sessions_revoked:"+id)
		}
		d.mu.Unlock()
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case strings.Contains(sql, "-- name: AdvanceBreakGlassRevokeBackoff :exec"):
		id, _ := args[3].(string)
		d.mu.Lock()
		if !d.skipHistory {
			d.backoffGrantIDs = append(d.backoffGrantIDs, id)
			d.events = append(d.events, "advance_backoff:"+id)
		}
		d.mu.Unlock()
		return pgconn.NewCommandTag("UPDATE 1"), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
	}
}

func (d *breakGlassFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "-- name: ExpireBreakGlassGrants :many"):
		d.expireCalls.Add(1)
		d.recordEvent("expire_grants")
		d.mu.Lock()
		err := d.expireErr
		rows := append([]sqlc.BreakGlassGrant(nil), d.expiredGrants...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.BreakGlassGrant]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListDisqualifiedActiveBreakGlassGrants :many"):
		call := d.disqualifiedCalls.Add(1)
		afterID, _ := args[1].(string)
		maxRows, _ := args[2].(int32)
		d.mu.Lock()
		if !d.skipHistory {
			d.disqualifiedAfterIDs = append(d.disqualifiedAfterIDs, afterID)
			d.events = append(d.events, "list_disqualified:"+afterID)
		}
		fn := d.disqualifiedFn
		err := d.disqualifiedErr
		var page []sqlc.ListDisqualifiedActiveBreakGlassGrantsRow
		if d.disqualifiedPages != nil {
			page = append([]sqlc.ListDisqualifiedActiveBreakGlassGrantsRow(nil), d.disqualifiedPages[afterID]...)
		}
		d.mu.Unlock()
		if fn != nil {
			rows, ferr := fn(call, afterID, maxRows)
			if ferr != nil {
				return nil, ferr
			}
			return &structRows[sqlc.ListDisqualifiedActiveBreakGlassGrantsRow]{rows: rows, idx: -1}, nil
		}
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.ListDisqualifiedActiveBreakGlassGrantsRow]{rows: page, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListBreakGlassSessionsToRevoke :many"):
		call := d.sessionsToRevokeCalls.Add(1)
		d.recordEvent("list_sessions_to_revoke")
		d.mu.Lock()
		fn := d.sessionsToRevokeFn
		err := d.sessionsToRevokeErr
		rows := append([]sqlc.BreakGlassGrant(nil), d.sessionsToRevoke...)
		d.mu.Unlock()
		if fn != nil {
			res, ferr := fn(call)
			if ferr != nil {
				return nil, ferr
			}
			return &structRows[sqlc.BreakGlassGrant]{rows: res, idx: -1}, nil
		}
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.BreakGlassGrant]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListInstancesAnyStateByTenantAndIDs :many"):
		d.instancesAnyStateCalls.Add(1)
		d.recordEvent("list_instances_any_state")
		tenantIDs, _ := args[0].([]string)
		instIDs, _ := args[1].([]string)
		d.mu.Lock()
		err := d.instancesAnyStateErr
		out := make([]sqlc.AgentInstance, 0, len(tenantIDs))
		for i := range tenantIDs {
			if i >= len(instIDs) {
				break
			}
			if inst, ok := d.instancesAnyState[[2]string{tenantIDs[i], instIDs[i]}]; ok {
				out = append(out, inst)
			}
		}
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.AgentInstance]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListMyProjectRoles :many"):
		d.listRolesCalls.Add(1)
		d.recordEvent("list_my_project_roles")
		d.mu.Lock()
		err := d.projectRolesErr
		rows := append([]sqlc.ListMyProjectRolesRow(nil), d.projectRoles...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.ListMyProjectRolesRow]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListBreakGlassGrants :many"):
		d.listGrantsCalls.Add(1)
		d.recordEvent("list_break_glass_grants")
		var managedCopy []string
		if rawManaged, ok := args[3].([]string); ok && rawManaged != nil {
			managedCopy = append([]string{}, rawManaged...)
		}
		params := sqlc.ListBreakGlassGrantsParams{
			TenantID:          args[0].(string),
			All:               args[1].(bool),
			UserID:            args[2].(string),
			ManagedProjectIds: managedCopy,
			InstanceID:        args[4].(pgtype.Text),
			Status:            args[5].(pgtype.Text),
			Kind:              args[6].(pgtype.Text),
			BeforeCreatedAt:   args[7].(pgtype.Timestamptz),
			BeforeID:          args[8].(pgtype.Text),
			PageLimit:         args[9].(int32),
		}
		d.mu.Lock()
		if !d.skipHistory {
			d.listGrantsCallsParams = append(d.listGrantsCallsParams, params)
		}
		fn := d.listGrantsFn
		err := d.listGrantsErr
		rows := append([]sqlc.BreakGlassGrant(nil), d.listGrants...)
		d.mu.Unlock()
		if fn != nil {
			res, ferr := fn(params)
			if ferr != nil {
				return nil, ferr
			}
			return &structRows[sqlc.BreakGlassGrant]{rows: res, idx: -1}, nil
		}
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.BreakGlassGrant]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListInstanceNamesByIDs :many"):
		d.enrichInstCalls.Add(1)
		tenantID, _ := args[0].(string)
		idsArg, _ := args[1].([]string)
		d.mu.Lock()
		if !d.skipHistory {
			d.enrichInstArgs = append(d.enrichInstArgs, append([]string(nil), idsArg...))
			d.events = append(d.events, "enrich_instances")
		}
		err := d.instanceNamesErr
		rows := make([]sqlc.ListInstanceNamesByIDsRow, 0, len(idsArg))
		for _, id := range idsArg {
			if name, ok := d.instanceNames[[2]string{tenantID, id}]; ok {
				rows = append(rows, sqlc.ListInstanceNamesByIDsRow{ID: id, Name: name})
			}
		}
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.ListInstanceNamesByIDsRow]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListProjectNamesByIDs :many"):
		d.enrichProjCalls.Add(1)
		tenantID, _ := args[0].(string)
		idsArg, _ := args[1].([]string)
		d.mu.Lock()
		if !d.skipHistory {
			d.enrichProjArgs = append(d.enrichProjArgs, append([]string(nil), idsArg...))
			d.events = append(d.events, "enrich_projects")
		}
		err := d.projectNamesErr
		rows := make([]sqlc.ListProjectNamesByIDsRow, 0, len(idsArg))
		for _, id := range idsArg {
			if name, ok := d.projectNames[[2]string{tenantID, id}]; ok {
				rows = append(rows, sqlc.ListProjectNamesByIDsRow{ID: id, Name: name})
			}
		}
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.ListProjectNamesByIDsRow]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListUsersByIDs :many"):
		d.enrichUserCalls.Add(1)
		idsArg, _ := args[0].([]string)
		d.mu.Lock()
		if !d.skipHistory {
			d.enrichUserArgs = append(d.enrichUserArgs, append([]string(nil), idsArg...))
			d.events = append(d.events, "enrich_users")
		}
		err := d.listUsersErr
		rows := make([]sqlc.User, 0, len(idsArg))
		for _, id := range idsArg {
			if u, ok := d.usersByID[id]; ok {
				rows = append(rows, u)
			}
		}
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.User]{rows: rows, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (d *breakGlassFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "-- name: GetBreakGlassGrant :one"):
		d.getGrantCalls.Add(1)
		d.recordEvent("get_break_glass_grant")
		tenantID, _ := args[0].(string)
		grantID, _ := args[1].(string)
		d.mu.Lock()
		err := d.getGrantErr
		g, ok := d.grantByKey[[2]string{tenantID, grantID}]
		d.mu.Unlock()
		if err != nil {
			return breakGlassScanRow{err: err}
		}
		if !ok {
			return breakGlassScanRow{err: pgx.ErrNoRows}
		}
		return breakGlassScanRow{val: g}

	case strings.Contains(sql, "-- name: GetBreakGlassGrantForUpdate :one"):
		tenantID, _ := args[0].(string)
		grantID, _ := args[1].(string)
		d.recordEvent("lock_grant:" + grantID)
		d.mu.Lock()
		if ferr := d.grantsForUpdateErr[grantID]; ferr != nil {
			d.mu.Unlock()
			return breakGlassScanRow{err: ferr}
		}
		g, ok := d.grantsForUpdate[[2]string{tenantID, grantID}]
		d.mu.Unlock()
		if !ok {
			return breakGlassScanRow{err: pgx.ErrNoRows}
		}
		return breakGlassScanRow{val: g}

	case strings.Contains(sql, "-- name: GetInstanceAnyState :one"):
		tenantID, _ := args[0].(string)
		instID, _ := args[1].(string)
		d.mu.Lock()
		inst, ok := d.instancesAnyState[[2]string{tenantID, instID}]
		d.mu.Unlock()
		if !ok {
			return breakGlassScanRow{err: pgx.ErrNoRows}
		}
		return breakGlassScanRow{val: inst}

	case strings.Contains(sql, "-- name: GetUser :one"):
		userID, _ := args[0].(string)
		d.mu.Lock()
		u, ok := d.usersByID[userID]
		d.mu.Unlock()
		if !ok {
			return breakGlassScanRow{err: pgx.ErrNoRows}
		}
		return breakGlassScanRow{val: u}

	case strings.Contains(sql, "-- name: GetMembership :one"):
		tenantID, _ := args[0].(string)
		userID, _ := args[1].(string)
		d.mu.Lock()
		m, ok := d.membershipsByKey[[2]string{tenantID, userID}]
		d.mu.Unlock()
		if !ok {
			return breakGlassScanRow{err: pgx.ErrNoRows}
		}
		return breakGlassScanRow{val: m}

	case strings.Contains(sql, "-- name: GetProjectMemberRole :one"):
		tenantID, _ := args[0].(string)
		projectID, _ := args[1].(string)
		userID, _ := args[2].(string)
		d.mu.Lock()
		role, ok := d.projectMemberRolesMap[[3]string{tenantID, projectID, userID}]
		d.mu.Unlock()
		if !ok {
			return breakGlassScanRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = role
			return nil
		}}

	case strings.Contains(sql, "-- name: RevokeBreakGlassGrant :one"):
		tenantID, _ := args[2].(string)
		grantID, _ := args[3].(string)
		d.mu.Lock()
		if d.revokeGrantErr != nil {
			err := d.revokeGrantErr
			d.mu.Unlock()
			return breakGlassScanRow{err: err}
		}
		g := d.grantsForUpdate[[2]string{tenantID, grantID}]
		g.Status = domain.BreakGlassRevoked
		d.grantsForUpdate[[2]string{tenantID, grantID}] = g
		if !d.skipHistory {
			d.revokedGrants = append(d.revokedGrants, grantID)
			d.events = append(d.events, "revoke_grant:"+grantID)
		}
		d.mu.Unlock()
		return breakGlassScanRow{val: g}

	case strings.Contains(sql, "-- name: GetRuntimeVersionByID :one"):
		rtID, _ := args[0].(string)
		d.mu.Lock()
		rv, ok := d.runtimeVersions[rtID]
		d.mu.Unlock()
		if !ok {
			return breakGlassScanRow{err: pgx.ErrNoRows}
		}
		return breakGlassScanRow{val: rv}

	default:
		return breakGlassScanRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

type breakGlassBaseStore struct {
	db          *breakGlassFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
}

func (s *breakGlassBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *breakGlassBaseStore) totalTxs() int64 {
	return s.withScopeCalls.Load() + s.batchCalls.Load()
}

func (s *breakGlassBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *breakGlassBaseStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.addRTT(1)
	err := fn(sqlc.New(&breakGlassCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *breakGlassBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&breakGlassCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *breakGlassBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return fn(q, nil)
	})
}

type breakGlassFallbackStore struct {
	breakGlassBaseStore
}

type breakGlassBatchStore struct {
	breakGlassBaseStore
	directBatchErr func(scope store.Scope, call int64) error
}

func (s *breakGlassBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	call := s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}
	if s.directBatchErr != nil {
		if err := s.directBatchErr(scope, call); err != nil {
			s.addRTT(1)
			return err
		}
	}

	capDB := &breakGlassCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errBreakGlassBatchQueued) {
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

	repDB := &breakGlassReplayDBTX{db: s.db, captured: capDB.queries}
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

type breakGlassStoreMode struct {
	name  string
	batch bool
	make  func(db *breakGlassFakeDB) (Store, *breakGlassBaseStore)
}

func breakGlassStoreModes() []breakGlassStoreMode {
	return []breakGlassStoreMode{
		{
			name:  "WithScopeReadBatch",
			batch: true,
			make: func(db *breakGlassFakeDB) (Store, *breakGlassBaseStore) {
				st := &breakGlassBatchStore{breakGlassBaseStore: breakGlassBaseStore{db: db}}
				return st, &st.breakGlassBaseStore
			},
		},
		{
			name:  "FallbackWithScope",
			batch: false,
			make: func(db *breakGlassFakeDB) (Store, *breakGlassBaseStore) {
				st := &breakGlassFallbackStore{breakGlassBaseStore: breakGlassBaseStore{db: db}}
				return st, &st.breakGlassBaseStore
			},
		},
	}
}

type recordingBreakGlassRuntime struct {
	mu      sync.Mutex
	revoked []string
	err     error
}

func (r *recordingBreakGlassRuntime) IssueBreakGlassPairing(context.Context, sqlc.AgentInstance, []string, string) (runtimeagent.Pairing, error) {
	return runtimeagent.Pairing{}, nil
}

func (r *recordingBreakGlassRuntime) RevokeBreakGlassSessions(_ context.Context, inst sqlc.AgentInstance, label string) error {
	r.mu.Lock()
	r.revoked = append(r.revoked, inst.TenantID+"/"+inst.ID+"/"+label)
	err := r.err
	r.mu.Unlock()
	return err
}

func (r *recordingBreakGlassRuntime) AbortBreakGlassPairing(context.Context, sqlc.AgentInstance, string) error {
	return nil
}

func (r *recordingBreakGlassRuntime) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := append([]string(nil), r.revoked...)
	slices.Sort(out)
	return out
}

func breakGlassTestCtx(tenantID, userID, role string) context.Context {
	return tenant.With(
		auth.WithIdentity(context.Background(), auth.Identity{UserID: userID, SessionID: "ses_1"}),
		tenant.Scope{TenantID: tenantID, Status: domain.TenantActive, Role: role},
	)
}

func makeTestBreakGlassGrant(id, tenantID, projectID, instanceID, ownerID, requesterID, status string, createdAt time.Time) sqlc.BreakGlassGrant {
	return sqlc.BreakGlassGrant{
		ID:                id,
		TenantID:          tenantID,
		ProjectID:         projectID,
		InstanceID:        instanceID,
		OwnerID:           ownerID,
		RequesterID:       requesterID,
		Reason:            "incident debug",
		DurationMinutes:   30,
		IncludeFilesystem: false,
		ApprovalMode:      domain.BreakGlassNotify,
		Status:            status,
		ActivatedAt:       ts(createdAt),
		ExpiresAt:         ts(createdAt.Add(30 * time.Minute)),
		CreatedAt:         ts(createdAt),
		UpdatedAt:         ts(createdAt),
		Kind:              domain.GrantKindBreakGlass,
	}
}

func newTestBreakGlassService(st Store, now time.Time, rt BreakGlassRuntime) *BreakGlassService {
	clk := fixedClock(now)
	return NewBreakGlassService(st, audit.NewRecorder(clk), clk, nil, nil, rt, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestBreakGlassSweep_Idle(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, mode := range breakGlassStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			db := &breakGlassFakeDB{}
			st, base := mode.make(db)
			svc := newTestBreakGlassService(st, now, nil)

			if err := svc.Sweep(t.Context(), now); err != nil {
				t.Fatalf("Sweep idle: %v", err)
			}
			if got := db.expireCalls.Load(); got != 1 {
				t.Fatalf("ExpireBreakGlassGrants calls = %d, want 1", got)
			}
			if got := db.disqualifiedCalls.Load(); got != 1 {
				t.Fatalf("ListDisqualifiedActiveBreakGlassGrants calls = %d, want 1", got)
			}
			if got := db.sessionsToRevokeCalls.Load(); got != 1 {
				t.Fatalf("ListBreakGlassSessionsToRevoke calls = %d, want 1", got)
			}
			if got := db.instancesAnyStateCalls.Load(); got != 0 {
				t.Fatalf("ListInstancesAnyStateByTenantAndIDs calls = %d, want 0", got)
			}
			if got := db.queries.Load(); got != 3 {
				t.Fatalf("queries = %d, want 3", got)
			}
			if got := base.totalTxs(); got != 2 {
				t.Fatalf("txs = %d, want 2", got)
			}
			if mode.batch {
				if got := base.rtts.Load(); got != 4 {
					t.Fatalf("batch idle RTTs = %d, want 4 (3 write tx + 1 read batch)", got)
				}
				if got := base.withScopeCalls.Load(); got != 1 {
					t.Fatalf("withScopeCalls = %d, want 1", got)
				}
				if got := base.batchCalls.Load(); got != 1 {
					t.Fatalf("batchCalls = %d, want 1", got)
				}
				wantBatchScopes := []store.Scope{{Platform: true, ReadOnly: true}}
				if !reflect.DeepEqual(base.batchScopes, wantBatchScopes) {
					t.Fatalf("batchScopes = %+v, want %+v", base.batchScopes, wantBatchScopes)
				}
				if !reflect.DeepEqual(base.batchStepCounts, []int{2}) {
					t.Fatalf("batchStepCounts = %v, want [2]", base.batchStepCounts)
				}
			} else {
				if got := base.rtts.Load(); got != 7 {
					t.Fatalf("fallback idle RTTs = %d, want 7 (3 write tx + 4 read tx)", got)
				}
				wantScopes := []store.Scope{{Platform: true}, {Platform: true, ReadOnly: true}}
				if !reflect.DeepEqual(base.withScopeScopes, wantScopes) {
					t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, wantScopes)
				}
			}
		})
	}
}

func TestBreakGlassSweep_IdleDisqualifiedReusesPrefetchedSessionsAndTenantMapping(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	grantT1 := makeTestBreakGlassGrant("bkg_01m905xemfyzgvfw5b4q8gkjh1", "tnt_1", "prj_1", "ins_shared", "usr_o1", "usr_r1", domain.BreakGlassExpired, now.Add(-time.Hour))
	grantT2 := makeTestBreakGlassGrant("bkg_01m905xemfyzgvfw5b4q8gkjh2", "tnt_2", "prj_2", "ins_shared", "usr_o2", "usr_r2", domain.BreakGlassExpired, now.Add(-time.Hour))
	grantMissing := makeTestBreakGlassGrant("bkg_01m905xemfyzgvfw5b4q8gkjh3", "tnt_3", "prj_3", "ins_gone", "usr_o3", "usr_r3", domain.BreakGlassRevoked, now.Add(-time.Hour))

	for _, mode := range breakGlassStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			db := &breakGlassFakeDB{
				sessionsToRevoke: []sqlc.BreakGlassGrant{grantT1, grantT2, grantMissing},
				instancesAnyState: map[[2]string]sqlc.AgentInstance{
					{"tnt_1", "ins_shared"}: {ID: "ins_shared", TenantID: "tnt_1", State: string(domain.StateRunning), RuntimeVersionID: "rtv_v2"},
					{"tnt_2", "ins_shared"}: {ID: "ins_shared", TenantID: "tnt_2", State: string(domain.StateRunning), RuntimeVersionID: "rtv_v2"},
				},
				runtimeVersions: map[string]sqlc.RuntimeVersion{
					"rtv_v2": {ID: "rtv_v2", ControlledAccessV2: true, ControlledAccessV2Known: true},
				},
			}
			rt := &recordingBreakGlassRuntime{}
			st, base := mode.make(db)
			svc := newTestBreakGlassService(st, now, rt)

			if err := svc.Sweep(t.Context(), now); err != nil {
				t.Fatalf("Sweep: %v", err)
			}
			if got := db.sessionsToRevokeCalls.Load(); got != 1 {
				t.Fatalf("ListBreakGlassSessionsToRevoke calls = %d, want 1 (reused prefetch)", got)
			}
			if got := db.instancesAnyStateCalls.Load(); got != 1 {
				t.Fatalf("ListInstancesAnyStateByTenantAndIDs calls = %d, want 1", got)
			}
			if mode.batch && base.batchCalls.Load() != 2 {
				t.Fatalf("batchCalls = %d, want 2 (prefetch + instances map)", base.batchCalls.Load())
			}
			wantRevoked := []string{
				"tnt_1/ins_shared/" + BreakGlassLabel(grantT1.ID),
				"tnt_2/ins_shared/" + BreakGlassLabel(grantT2.ID),
			}
			if got := rt.snapshot(); !reflect.DeepEqual(got, wantRevoked) {
				t.Fatalf("runtime revocations = %v, want %v", got, wantRevoked)
			}
			db.mu.Lock()
			marked := append([]string(nil), db.markSessionsRevokedIDs...)
			db.mu.Unlock()
			slices.Sort(marked)
			wantMarked := []string{grantT1.ID, grantT2.ID, grantMissing.ID}
			slices.Sort(wantMarked)
			if !reflect.DeepEqual(marked, wantMarked) {
				t.Fatalf("marked sessions revoked = %v, want %v", marked, wantMarked)
			}
		})
	}
}

func TestBreakGlassSweep_NonEmptyDisqualifiedAlwaysRequeriesSessionsFresh(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	const (
		grant1ID = "bkg_01m905xemfyzgvfw5b4q8gkjh1"
		grant2ID = "bkg_01m905xemfyzgvfw5b4q8gkjh2"
		staleID  = "bkg_01m905xemfyzgvfw5b4q8gkjh9"
	)

	makeDisqualifiedFixture := func(failSecondGrant bool, freshSessionErr error) *breakGlassFakeDB {
		g1 := makeTestBreakGlassGrant(grant1ID, "tnt_1", "prj_1", "ins_1", "usr_owner", "usr_req1", domain.BreakGlassActive, now.Add(-5*time.Minute))
		g2 := makeTestBreakGlassGrant(grant2ID, "tnt_1", "prj_1", "ins_2", "usr_owner", "usr_req2", domain.BreakGlassActive, now.Add(-5*time.Minute))
		stale := makeTestBreakGlassGrant(staleID, "tnt_1", "prj_1", "ins_stale", "usr_owner", "usr_stale", domain.BreakGlassExpired, now.Add(-time.Hour))

		db := &breakGlassFakeDB{
			disqualifiedPages: map[string][]sqlc.ListDisqualifiedActiveBreakGlassGrantsRow{
				"": {
					{TenantID: "tnt_1", ID: grant1ID},
					{TenantID: "tnt_1", ID: grant2ID},
				},
			},
			grantsForUpdate: map[[2]string]sqlc.BreakGlassGrant{
				{"tnt_1", grant1ID}: g1,
				{"tnt_1", grant2ID}: g2,
			},
			grantsForUpdateErr: map[string]error{},
			instancesAnyState: map[[2]string]sqlc.AgentInstance{
				{"tnt_1", "ins_1"}:     {ID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", OwnerID: "usr_owner", State: string(domain.StateRunning), RuntimeVersionID: "rtv_v2"},
				{"tnt_1", "ins_2"}:     {ID: "ins_2", TenantID: "tnt_1", ProjectID: "prj_1", OwnerID: "usr_owner", State: string(domain.StateRunning), RuntimeVersionID: "rtv_v2"},
				{"tnt_1", "ins_stale"}: {ID: "ins_stale", TenantID: "tnt_1", ProjectID: "prj_1", OwnerID: "usr_owner", State: string(domain.StateRunning), RuntimeVersionID: "rtv_v2"},
			},
			usersByID: map[string]sqlc.User{
				"usr_req1": {ID: "usr_req1", Status: "disabled", Kind: "human"},
				"usr_req2": {ID: "usr_req2", Status: "disabled", Kind: "human"},
			},
			runtimeVersions: map[string]sqlc.RuntimeVersion{
				"rtv_v2": {ID: "rtv_v2", ControlledAccessV2: true, ControlledAccessV2Known: true},
			},
		}
		if failSecondGrant {
			db.grantsForUpdateErr[grant2ID] = errors.New("lock timeout on second grant")
		}
		db.sessionsToRevokeFn = func(call int64) ([]sqlc.BreakGlassGrant, error) {
			if call == 1 {
				return []sqlc.BreakGlassGrant{stale}, nil
			}
			if freshSessionErr != nil {
				return nil, freshSessionErr
			}
			db.mu.Lock()
			defer db.mu.Unlock()
			out := make([]sqlc.BreakGlassGrant, 0, len(db.revokedGrants))
			for _, id := range db.revokedGrants {
				out = append(out, db.grantsForUpdate[[2]string{"tnt_1", id}])
			}
			return out, nil
		}
		return db
	}

	t.Run("SecondGrantFailsStillRequeriesFreshSessionsAndRevokesFirst", func(t *testing.T) {
		t.Parallel()
		for _, mode := range breakGlassStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				db := makeDisqualifiedFixture(true, nil)
				rt := &recordingBreakGlassRuntime{}
				st, _ := mode.make(db)
				svc := newTestBreakGlassService(st, now, rt)

				err := svc.Sweep(t.Context(), now)
				if err == nil || !strings.Contains(err.Error(), "lock timeout on second grant") {
					t.Fatalf("Sweep err = %v, want qualification error for second grant", err)
				}
				if got := db.sessionsToRevokeCalls.Load(); got != 2 {
					t.Fatalf("ListBreakGlassSessionsToRevoke calls = %d, want 2 (prefetch discarded + fresh re-query)", got)
				}
				events := db.eventSnapshot()
				revoke1Idx := slices.Index(events, "revoke_grant:"+grant1ID)
				lock2Idx := slices.Index(events, "lock_grant:"+grant2ID)
				lastSessIdx := -1
				for i, ev := range events {
					if ev == "list_sessions_to_revoke" {
						lastSessIdx = i
					}
				}
				if revoke1Idx < 0 || lock2Idx < 0 || lastSessIdx <= lock2Idx {
					t.Fatalf("expected fresh list_sessions_to_revoke after all qualification checks; events=%v", events)
				}
				wantRevoked := []string{"tnt_1/ins_1/" + BreakGlassLabel(grant1ID)}
				if got := rt.snapshot(); !reflect.DeepEqual(got, wantRevoked) {
					t.Fatalf("runtime revocations = %v, want %v", got, wantRevoked)
				}
			})
		}
	})

	t.Run("FreshSessionErrorTakesPrecedenceOverQualificationError", func(t *testing.T) {
		t.Parallel()
		sessionBoom := errors.New("fresh session query failed")
		for _, mode := range breakGlassStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				db := makeDisqualifiedFixture(true, sessionBoom)
				st, _ := mode.make(db)
				svc := newTestBreakGlassService(st, now, &recordingBreakGlassRuntime{})

				err := svc.Sweep(t.Context(), now)
				if !errors.Is(err, sessionBoom) {
					t.Fatalf("Sweep err = %v, want session error precedence (%v)", err, sessionBoom)
				}
				if !strings.Contains(err.Error(), "list break-glass sessions to revoke:") {
					t.Fatalf("Sweep err = %q, want session prefix", err.Error())
				}
				if got := db.sessionsToRevokeCalls.Load(); got != 2 {
					t.Fatalf("ListBreakGlassSessionsToRevoke calls = %d, want 2", got)
				}
			})
		}
	})

	t.Run("MultiPageQualificationsReusesPage1AndFetchesPage2", func(t *testing.T) {
		t.Parallel()
		page1 := make([]sqlc.ListDisqualifiedActiveBreakGlassGrantsRow, breakGlassQualificationBatchSize)
		for i := range page1 {
			page1[i] = sqlc.ListDisqualifiedActiveBreakGlassGrantsRow{
				TenantID: "tnt_1",
				ID:       fmt.Sprintf("bkg_page1_%03d", i),
			}
		}
		lastPage1ID := page1[len(page1)-1].ID
		page2 := []sqlc.ListDisqualifiedActiveBreakGlassGrantsRow{
			{TenantID: "tnt_1", ID: "bkg_page2_000"},
		}
		for _, mode := range breakGlassStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				db := &breakGlassFakeDB{
					disqualifiedPages: map[string][]sqlc.ListDisqualifiedActiveBreakGlassGrantsRow{
						"":          page1,
						lastPage1ID: page2,
					},
				}
				st, _ := mode.make(db)
				svc := newTestBreakGlassService(st, now, nil)

				if err := svc.Sweep(t.Context(), now); err != nil {
					t.Fatalf("Sweep multi-page: %v", err)
				}
				wantAfterIDs := []string{"", lastPage1ID}
				if !reflect.DeepEqual(db.disqualifiedAfterIDs, wantAfterIDs) {
					t.Fatalf("disqualified afterIDs = %v, want %v (page 1 reused, page 2 fetched)", db.disqualifiedAfterIDs, wantAfterIDs)
				}
				if got := db.sessionsToRevokeCalls.Load(); got != 2 {
					t.Fatalf("ListBreakGlassSessionsToRevoke calls = %d, want 2", got)
				}
			})
		}
	})
}

func TestBreakGlassSweep_CombinedBatchFailureFallsBackIndependently(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	qualBoom := errors.New("disqualified scan failed")
	sessBoom := errors.New("sessions scan failed")
	pendingGrant := makeTestBreakGlassGrant("bkg_01m905xemfyzgvfw5b4q8gkjh4", "tnt_1", "prj_1", "ins_1", "usr_o", "usr_r", domain.BreakGlassExpired, now.Add(-time.Hour))

	t.Run("QualificationFails_SessionScanStillRunsAndRevokes", func(t *testing.T) {
		t.Parallel()
		for _, mode := range breakGlassStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				db := &breakGlassFakeDB{
					disqualifiedErr:  qualBoom,
					sessionsToRevoke: []sqlc.BreakGlassGrant{pendingGrant},
					instancesAnyState: map[[2]string]sqlc.AgentInstance{
						{"tnt_1", "ins_1"}: {ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateRunning), RuntimeVersionID: "rtv_v2"},
					},
					runtimeVersions: map[string]sqlc.RuntimeVersion{
						"rtv_v2": {ID: "rtv_v2", ControlledAccessV2: true, ControlledAccessV2Known: true},
					},
				}
				rt := &recordingBreakGlassRuntime{}
				st, _ := mode.make(db)
				svc := newTestBreakGlassService(st, now, rt)

				err := svc.Sweep(t.Context(), now)
				if !errors.Is(err, qualBoom) {
					t.Fatalf("Sweep err = %v, want %v", err, qualBoom)
				}
				wantRevoked := []string{"tnt_1/ins_1/" + BreakGlassLabel(pendingGrant.ID)}
				if got := rt.snapshot(); !reflect.DeepEqual(got, wantRevoked) {
					t.Fatalf("runtime revocations = %v, want %v", got, wantRevoked)
				}
			})
		}
	})

	t.Run("BothFail_SessionErrorTakesPrecedenceOverQualificationError", func(t *testing.T) {
		t.Parallel()
		for _, mode := range breakGlassStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				db := &breakGlassFakeDB{
					disqualifiedErr:     qualBoom,
					sessionsToRevokeErr: sessBoom,
				}
				st, _ := mode.make(db)
				svc := newTestBreakGlassService(st, now, nil)

				err := svc.Sweep(t.Context(), now)
				if !errors.Is(err, sessBoom) {
					t.Fatalf("Sweep err = %v, want session error precedence (%v)", err, sessBoom)
				}
				if !strings.Contains(err.Error(), "list break-glass sessions to revoke:") {
					t.Fatalf("Sweep err = %q, want session error prefix", err.Error())
				}
			})
		}
	})

	t.Run("SessionsFail_QualificationStillRunsAndRevokes", func(t *testing.T) {
		t.Parallel()
		const disqID = "bkg_01m905xemfyzgvfw5b4q8gkjh7"
		disqGrant := makeTestBreakGlassGrant(disqID, "tnt_1", "prj_1", "ins_1", "usr_owner", "usr_req", domain.BreakGlassActive, now.Add(-5*time.Minute))
		for _, mode := range breakGlassStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				db := &breakGlassFakeDB{
					disqualifiedPages: map[string][]sqlc.ListDisqualifiedActiveBreakGlassGrantsRow{
						"": {{TenantID: "tnt_1", ID: disqID}},
					},
					grantsForUpdate: map[[2]string]sqlc.BreakGlassGrant{
						{"tnt_1", disqID}: disqGrant,
					},
					instancesAnyState: map[[2]string]sqlc.AgentInstance{
						{"tnt_1", "ins_1"}: {ID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", OwnerID: "usr_owner", State: string(domain.StateRunning)},
					},
					usersByID: map[string]sqlc.User{
						"usr_req": {ID: "usr_req", Status: "disabled", Kind: "human"},
					},
					sessionsToRevokeErr: sessBoom,
				}
				st, _ := mode.make(db)
				svc := newTestBreakGlassService(st, now, nil)

				err := svc.Sweep(t.Context(), now)
				if !errors.Is(err, sessBoom) {
					t.Fatalf("Sweep err = %v, want %v", err, sessBoom)
				}
				db.mu.Lock()
				revoked := append([]string(nil), db.revokedGrants...)
				db.mu.Unlock()
				if !reflect.DeepEqual(revoked, []string{disqID}) {
					t.Fatalf("expected fallback qualification scan to still revoke %s, got %v", disqID, revoked)
				}
			})
		}
	})

	t.Run("DirectBatchTransportError_FallsBackToIndependentScansAndSucceeds", func(t *testing.T) {
		t.Parallel()
		db := &breakGlassFakeDB{
			sessionsToRevoke: []sqlc.BreakGlassGrant{pendingGrant},
			instancesAnyState: map[[2]string]sqlc.AgentInstance{
				{"tnt_1", "ins_1"}: {ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateRunning), RuntimeVersionID: "rtv_v2"},
			},
			runtimeVersions: map[string]sqlc.RuntimeVersion{
				"rtv_v2": {ID: "rtv_v2", ControlledAccessV2: true, ControlledAccessV2Known: true},
			},
		}
		rt := &recordingBreakGlassRuntime{}
		st := &breakGlassBatchStore{
			breakGlassBaseStore: breakGlassBaseStore{db: db},
			directBatchErr: func(_ store.Scope, _ int64) error {
				return pgx.ErrTxCommitRollback
			},
		}
		svc := newTestBreakGlassService(st, now, rt)

		if err := svc.Sweep(t.Context(), now); err != nil {
			t.Fatalf("Sweep fallback after batch error: %v", err)
		}
		wantRevoked := []string{"tnt_1/ins_1/" + BreakGlassLabel(pendingGrant.ID)}
		if got := rt.snapshot(); !reflect.DeepEqual(got, wantRevoked) {
			t.Fatalf("runtime revocations = %v, want %v", got, wantRevoked)
		}
	})
}

func TestBreakGlassSweep_Tx1ErrorReturnsImmediately(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	expireBoom := errors.New("expire grants failed")

	for _, mode := range breakGlassStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			db := &breakGlassFakeDB{expireErr: expireBoom}
			st, base := mode.make(db)
			svc := newTestBreakGlassService(st, now, nil)

			err := svc.Sweep(t.Context(), now)
			if !errors.Is(err, expireBoom) {
				t.Fatalf("Sweep err = %v, want %v", err, expireBoom)
			}
			if !strings.Contains(err.Error(), "expire break-glass grants:") {
				t.Fatalf("Sweep err = %q, want expire prefix", err.Error())
			}
			if db.disqualifiedCalls.Load() != 0 || db.sessionsToRevokeCalls.Load() != 0 {
				t.Fatalf("expected 0 downstream calls after Tx1 error, got disqualified=%d sessions=%d",
					db.disqualifiedCalls.Load(), db.sessionsToRevokeCalls.Load())
			}
			if base.batchCalls.Load() != 0 {
				t.Fatalf("batchCalls = %d, want 0 after Tx1 error", base.batchCalls.Load())
			}
		})
	}
}

func TestBreakGlassList_AdminAndNonAdmin(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	g1 := makeTestBreakGlassGrant("bkg_01m905xemfyzgvfw5b4q8gkjh1", "tnt_1", "prj_1", "ins_1", "usr_owner", "usr_req", domain.BreakGlassActive, now)
	g2 := makeTestBreakGlassGrant("bkg_01m905xemfyzgvfw5b4q8gkjh2", "tnt_1", "prj_2", "ins_2", "usr_owner", "usr_req", domain.BreakGlassPending, now.Add(-time.Minute))

	makeDB := func(grants []sqlc.BreakGlassGrant, roles []sqlc.ListMyProjectRolesRow) *breakGlassFakeDB {
		return &breakGlassFakeDB{
			projectRoles: roles,
			listGrants:   grants,
			instanceNames: map[[2]string]string{
				{"tnt_1", "ins_1"}: "alpha-box",
				{"tnt_1", "ins_2"}: "beta-box",
			},
			projectNames: map[[2]string]string{
				{"tnt_1", "prj_1"}: "Project Alpha",
				{"tnt_1", "prj_2"}: "Project Beta",
			},
			usersByID: map[string]sqlc.User{
				"usr_req": {ID: "usr_req", Name: "Alice Req", Email: "alice@example.com"},
			},
		}
	}

	t.Run("AdminNonEmpty", func(t *testing.T) {
		t.Parallel()
		ctx := breakGlassTestCtx("tnt_1", "usr_admin", authz.TenantAdmin)
		var pages []*BreakGlassPage
		for _, mode := range breakGlassStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeDB([]sqlc.BreakGlassGrant{g1, g2}, nil)
				st, base := mode.make(db)
				svc := newTestBreakGlassService(st, now, nil)

				page, err := svc.List(ctx, BreakGlassFilter{}, 20, "")
				if err != nil {
					t.Fatalf("List: %v", err)
				}
				pages = append(pages, page)
				if db.listRolesCalls.Load() != 0 {
					t.Fatalf("admin List should not query ListMyProjectRoles, got %d", db.listRolesCalls.Load())
				}
				if len(page.Items) != 2 {
					t.Fatalf("len(Items) = %d, want 2", len(page.Items))
				}
				if page.Items[0].InstanceName != "alpha-box" || page.Items[0].ProjectName != "Project Alpha" ||
					page.Items[0].RequesterName != "Alice Req" || page.Items[0].RequesterEmail != "alice@example.com" {
					t.Fatalf("unexpected enriched item[0]: %+v", page.Items[0])
				}
				if len(db.listGrantsCallsParams) != 1 || !db.listGrantsCallsParams[0].All || db.listGrantsCallsParams[0].ManagedProjectIds != nil {
					t.Fatalf("admin ListBreakGlassGrants params = %+v", db.listGrantsCallsParams)
				}
				if mode.batch {
					if base.rtts.Load() != 2 || base.batchCalls.Load() != 2 || base.withScopeCalls.Load() != 0 {
						t.Fatalf("admin List batch metrics: rtts=%d batch=%d withScope=%d, want 2/2/0",
							base.rtts.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
					}
					if !reflect.DeepEqual(base.batchStepCounts, []int{1, 3}) {
						t.Fatalf("batchStepCounts = %v, want [1 3]", base.batchStepCounts)
					}
				}
			})
		}
		if len(pages) == 2 && !reflect.DeepEqual(pages[0], pages[1]) {
			t.Fatalf("admin List batch vs fallback mismatch: %+v vs %+v", pages[0], pages[1])
		}
	})

	t.Run("AdminEmptySkipsEnrichment", func(t *testing.T) {
		t.Parallel()
		ctx := breakGlassTestCtx("tnt_1", "usr_admin", authz.TenantAdmin)
		for _, mode := range breakGlassStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				db := makeDB(nil, nil)
				st, base := mode.make(db)
				svc := newTestBreakGlassService(st, now, nil)

				page, err := svc.List(ctx, BreakGlassFilter{}, 20, "")
				if err != nil {
					t.Fatalf("List empty: %v", err)
				}
				if len(page.Items) != 0 {
					t.Fatalf("len(Items) = %d, want 0", len(page.Items))
				}
				if db.enrichInstCalls.Load() != 0 || db.enrichProjCalls.Load() != 0 || db.enrichUserCalls.Load() != 0 {
					t.Fatalf("empty page must skip enrichment, got inst=%d proj=%d user=%d",
						db.enrichInstCalls.Load(), db.enrichProjCalls.Load(), db.enrichUserCalls.Load())
				}
				if mode.batch && (base.rtts.Load() != 1 || base.batchCalls.Load() != 1) {
					t.Fatalf("admin empty List batch metrics: rtts=%d batch=%d, want 1/1", base.rtts.Load(), base.batchCalls.Load())
				}
			})
		}
	})

	t.Run("NonAdminComputesManagedProjectsBeforeListGrants", func(t *testing.T) {
		t.Parallel()
		ctx := breakGlassTestCtx("tnt_1", "usr_member", authz.Member)
		roles := []sqlc.ListMyProjectRolesRow{
			{ProjectID: "prj_1", Role: authz.ProjectAdmin},
			{ProjectID: "prj_member_only", Role: authz.Member},
			{ProjectID: "prj_2", Role: authz.ProjectAdmin},
		}
		for _, mode := range breakGlassStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				db := makeDB([]sqlc.BreakGlassGrant{g1}, roles)
				st, base := mode.make(db)
				svc := newTestBreakGlassService(st, now, nil)

				page, err := svc.List(ctx, BreakGlassFilter{}, 20, "")
				if err != nil {
					t.Fatalf("non-admin List: %v", err)
				}
				if len(page.Items) != 1 || page.Items[0].InstanceName != "alpha-box" {
					t.Fatalf("unexpected non-admin page: %+v", page)
				}
				if len(db.listGrantsCallsParams) != 1 {
					t.Fatalf("ListBreakGlassGrants calls = %d, want 1", len(db.listGrantsCallsParams))
				}
				gotParams := db.listGrantsCallsParams[0]
				if gotParams.All {
					t.Fatal("non-admin ListBreakGlassGrants must have All=false")
				}
				wantManaged := []string{"prj_1", "prj_2"}
				if !reflect.DeepEqual(gotParams.ManagedProjectIds, wantManaged) {
					t.Fatalf("ManagedProjectIds = %v, want %v (must capture computed roles, never unassigned slice)",
						gotParams.ManagedProjectIds, wantManaged)
				}
				if mode.batch {
					if base.rtts.Load() != 3 || base.batchCalls.Load() != 3 {
						t.Fatalf("non-admin List batch metrics: rtts=%d batch=%d, want 3/3", base.rtts.Load(), base.batchCalls.Load())
					}
					if !reflect.DeepEqual(base.batchStepCounts, []int{1, 1, 3}) {
						t.Fatalf("batchStepCounts = %v, want [1 1 3]", base.batchStepCounts)
					}
				}
			})
		}
	})

	t.Run("NonAdminNoManagedProjectsPassesNonNilEmptySliceAndSkipsEnrichWhenEmpty", func(t *testing.T) {
		t.Parallel()
		ctx := breakGlassTestCtx("tnt_1", "usr_member", authz.Member)
		for _, mode := range breakGlassStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				db := makeDB(nil, []sqlc.ListMyProjectRolesRow{{ProjectID: "prj_1", Role: authz.Member}})
				st, base := mode.make(db)
				svc := newTestBreakGlassService(st, now, nil)

				page, err := svc.List(ctx, BreakGlassFilter{}, 20, "")
				if err != nil {
					t.Fatalf("non-admin empty List: %v", err)
				}
				if len(page.Items) != 0 {
					t.Fatalf("len(Items) = %d, want 0", len(page.Items))
				}
				if len(db.listGrantsCallsParams) != 1 || db.listGrantsCallsParams[0].ManagedProjectIds == nil || len(db.listGrantsCallsParams[0].ManagedProjectIds) != 0 {
					t.Fatalf("ManagedProjectIds = %#v, want non-nil empty []string{}", db.listGrantsCallsParams[0].ManagedProjectIds)
				}
				if mode.batch && (base.rtts.Load() != 2 || base.batchCalls.Load() != 2) {
					t.Fatalf("non-admin empty List batch metrics: rtts=%d batch=%d, want 2/2", base.rtts.Load(), base.batchCalls.Load())
				}
			})
		}
	})

	t.Run("PaginationAndFilterParity", func(t *testing.T) {
		t.Parallel()
		ctx := breakGlassTestCtx("tnt_1", "usr_admin", authz.TenantAdmin)
		g3 := makeTestBreakGlassGrant("bkg_01m905xemfyzgvfw5b4q8gkjh3", "tnt_1", "prj_1", "ins_1", "usr_owner", "usr_req", domain.BreakGlassActive, now.Add(-2*time.Minute))
		allGrants := []sqlc.BreakGlassGrant{g1, g2, g3}

		var page1Results, page2Results []*BreakGlassPage
		for _, mode := range breakGlassStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeDB(nil, nil)
				db.listGrantsFn = func(p sqlc.ListBreakGlassGrantsParams) ([]sqlc.BreakGlassGrant, error) {
					var out []sqlc.BreakGlassGrant
					for _, g := range allGrants {
						if p.Kind.Valid && g.Kind != p.Kind.String {
							continue
						}
						if p.Status.Valid && g.Status != p.Status.String {
							continue
						}
						if p.BeforeCreatedAt.Valid {
							if g.CreatedAt.Time.After(p.BeforeCreatedAt.Time) ||
								(g.CreatedAt.Time.Equal(p.BeforeCreatedAt.Time) && g.ID >= p.BeforeID.String) {
								continue
							}
						}
						out = append(out, g)
						if len(out) >= int(p.PageLimit) {
							break
						}
					}
					return out, nil
				}
				st, _ := mode.make(db)
				svc := newTestBreakGlassService(st, now, nil)

				p1, err := svc.List(ctx, BreakGlassFilter{Kind: domain.GrantKindBreakGlass}, 2, "")
				if err != nil {
					t.Fatalf("List page 1: %v", err)
				}
				if len(p1.Items) != 2 || p1.NextPageToken == "" {
					t.Fatalf("page 1 = %+v, want 2 items + NextPageToken", p1)
				}
				p2, err := svc.List(ctx, BreakGlassFilter{Kind: domain.GrantKindBreakGlass}, 2, p1.NextPageToken)
				if err != nil {
					t.Fatalf("List page 2: %v", err)
				}
				if len(p2.Items) != 1 || p2.NextPageToken != "" || p2.Items[0].ID != g3.ID {
					t.Fatalf("page 2 = %+v, want 1 item (%s) with empty NextPageToken", p2, g3.ID)
				}
				page1Results = append(page1Results, p1)
				page2Results = append(page2Results, p2)
			})
		}
		if len(page1Results) == 2 && (!reflect.DeepEqual(page1Results[0], page1Results[1]) || !reflect.DeepEqual(page2Results[0], page2Results[1])) {
			t.Fatalf("pagination parity mismatch between batch and fallback")
		}
	})
}

func TestBreakGlassGet_AdminNonAdminPrecedenceAndVisibility(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	grant := makeTestBreakGlassGrant("bkg_01m905xemfyzgvfw5b4q8gkjh1", "tnt_1", "prj_1", "ins_1", "usr_owner", "usr_req", domain.BreakGlassActive, now)

	makeDB := func() *breakGlassFakeDB {
		return &breakGlassFakeDB{
			grantByKey: map[[2]string]sqlc.BreakGlassGrant{
				{"tnt_1", grant.ID}: grant,
			},
			instanceNames: map[[2]string]string{{"tnt_1", "ins_1"}: "alpha-box"},
			projectNames:  map[[2]string]string{{"tnt_1", "prj_1"}: "Project Alpha"},
			usersByID:     map[string]sqlc.User{"usr_req": {ID: "usr_req", Name: "Alice Req", Email: "alice@example.com"}},
		}
	}

	t.Run("Admin_2RTTs_SkipsProjectRoles", func(t *testing.T) {
		t.Parallel()
		ctx := breakGlassTestCtx("tnt_1", "usr_admin", authz.TenantAdmin)
		var views []BreakGlassGrantView
		for _, mode := range breakGlassStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeDB()
				st, base := mode.make(db)
				svc := newTestBreakGlassService(st, now, nil)

				got, err := svc.Get(ctx, grant.ID)
				if err != nil {
					t.Fatalf("admin Get: %v", err)
				}
				views = append(views, got)
				if db.listRolesCalls.Load() != 0 {
					t.Fatalf("admin Get should not query ListMyProjectRoles, got %d", db.listRolesCalls.Load())
				}
				if got.InstanceName != "alpha-box" || got.ProjectName != "Project Alpha" || got.RequesterName != "Alice Req" {
					t.Fatalf("unexpected enriched view: %+v", got)
				}
				if mode.batch {
					if base.rtts.Load() != 2 || base.batchCalls.Load() != 2 {
						t.Fatalf("admin Get batch metrics: rtts=%d batch=%d, want 2/2", base.rtts.Load(), base.batchCalls.Load())
					}
					if !reflect.DeepEqual(base.batchStepCounts, []int{1, 3}) {
						t.Fatalf("batchStepCounts = %v, want [1 3]", base.batchStepCounts)
					}
				}
			})
		}
		if len(views) == 2 && !reflect.DeepEqual(views[0], views[1]) {
			t.Fatalf("admin Get batch vs fallback mismatch: %+v vs %+v", views[0], views[1])
		}
	})

	t.Run("NonAdminVisible_2RTTs", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name   string
			userID string
			roles  []sqlc.ListMyProjectRolesRow
		}{
			{name: "Requester", userID: "usr_req"},
			{name: "Owner", userID: "usr_owner"},
			{name: "ProjectAdmin", userID: "usr_padmin", roles: []sqlc.ListMyProjectRolesRow{{ProjectID: "prj_1", Role: authz.ProjectAdmin}}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := breakGlassTestCtx("tnt_1", tc.userID, authz.Member)
				for _, mode := range breakGlassStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						t.Parallel()
						db := makeDB()
						db.projectRoles = tc.roles
						st, base := mode.make(db)
						svc := newTestBreakGlassService(st, now, nil)

						got, err := svc.Get(ctx, grant.ID)
						if err != nil {
							t.Fatalf("non-admin Get (%s): %v", tc.name, err)
						}
						if got.InstanceName != "alpha-box" || got.ProjectName != "Project Alpha" || got.RequesterEmail != "alice@example.com" {
							t.Fatalf("unexpected enriched view: %+v", got)
						}
						if mode.batch {
							if base.rtts.Load() != 2 || base.batchCalls.Load() != 2 {
								t.Fatalf("non-admin Get batch metrics: rtts=%d batch=%d, want 2/2", base.rtts.Load(), base.batchCalls.Load())
							}
							if !reflect.DeepEqual(base.batchStepCounts, []int{2, 3}) {
								t.Fatalf("batchStepCounts = %v, want [2 3]", base.batchStepCounts)
							}
						}
					})
				}
			})
		}
	})

	t.Run("MissingGrantNotFoundTakesPrecedenceOverRoleError", func(t *testing.T) {
		t.Parallel()
		ctx := breakGlassTestCtx("tnt_1", "usr_member", authz.Member)
		rolesBoom := errors.New("project roles query exploded")

		for _, mode := range breakGlassStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				db := makeDB()
				db.grantByKey = nil
				db.projectRolesErr = rolesBoom
				st, _ := mode.make(db)
				svc := newTestBreakGlassService(st, now, nil)

				_, err := svc.Get(ctx, "bkg_missing")
				if err == nil {
					t.Fatal("expected NotFound error, got nil")
				}
				if errs.From(err).Code != errs.CodeNotFound {
					t.Fatalf("err = %v (code %s), want CodeNotFound (must take precedence over role DB error)", err, errs.From(err).Code)
				}
				if errors.Is(err, rolesBoom) {
					t.Fatalf("role DB error leaked ahead of missing grant NotFound: %v", err)
				}
				if db.enrichInstCalls.Load() != 0 || db.enrichProjCalls.Load() != 0 || db.enrichUserCalls.Load() != 0 {
					t.Fatal("missing grant must trigger 0 enrichment queries")
				}
			})
		}
	})

	t.Run("ExistingGrantRoleErrorPropagatesWithoutEnrichment", func(t *testing.T) {
		t.Parallel()
		ctx := breakGlassTestCtx("tnt_1", "usr_member", authz.Member)
		rolesBoom := errors.New("project roles db timeout")

		for _, mode := range breakGlassStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				db := makeDB()
				db.projectRolesErr = rolesBoom
				st, _ := mode.make(db)
				svc := newTestBreakGlassService(st, now, nil)

				_, err := svc.Get(ctx, grant.ID)
				if !errors.Is(err, rolesBoom) {
					t.Fatalf("err = %v, want %v", err, rolesBoom)
				}
				if db.enrichInstCalls.Load() != 0 || db.enrichProjCalls.Load() != 0 || db.enrichUserCalls.Load() != 0 {
					t.Fatal("role error must trigger 0 enrichment queries")
				}
			})
		}
	})

	t.Run("HiddenGrantReturnsNotFoundWithZeroEnrichment", func(t *testing.T) {
		t.Parallel()
		ctx := breakGlassTestCtx("tnt_1", "usr_outsider", authz.Member)
		for _, mode := range breakGlassStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				db := makeDB()
				db.projectRoles = []sqlc.ListMyProjectRolesRow{
					{ProjectID: "prj_1", Role: authz.Member},
					{ProjectID: "prj_other", Role: authz.ProjectAdmin},
				}
				st, base := mode.make(db)
				svc := newTestBreakGlassService(st, now, nil)

				_, err := svc.Get(ctx, grant.ID)
				if err == nil || errs.From(err).Code != errs.CodeNotFound {
					t.Fatalf("hidden grant err = %v, want CodeNotFound", err)
				}
				if db.enrichInstCalls.Load() != 0 || db.enrichProjCalls.Load() != 0 || db.enrichUserCalls.Load() != 0 {
					t.Fatalf("hidden grant must trigger 0 enrichment queries, got inst=%d proj=%d user=%d",
						db.enrichInstCalls.Load(), db.enrichProjCalls.Load(), db.enrichUserCalls.Load())
				}
				if mode.batch && (base.rtts.Load() != 1 || base.batchCalls.Load() != 1) {
					t.Fatalf("hidden grant batch metrics: rtts=%d batch=%d, want 1/1", base.rtts.Load(), base.batchCalls.Load())
				}
			})
		}
	})
}

func TestBreakGlassEnrichViews_PartialIDsAndBestEffortFallback(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	readScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true}

	t.Run("PartialIDsSkipEmptyQueriesAndDeduplicate", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name          string
			views         []BreakGlassGrantView
			wantInstCalls int64
			wantProjCalls int64
			wantUserCalls int64
			wantBatch     int64
		}{
			{
				name:  "AllEmptyIDs_ZeroDBTrips",
				views: []BreakGlassGrantView{{ID: "bkg_1"}},
			},
			{
				name: "InstanceAndRequesterOnly_SkipsProjects",
				views: []BreakGlassGrantView{
					{ID: "bkg_1", InstanceID: "ins_1", RequesterID: "usr_req"},
					{ID: "bkg_2", InstanceID: "ins_1", RequesterID: "usr_req"},
				},
				wantInstCalls: 1,
				wantProjCalls: 0,
				wantUserCalls: 1,
				wantBatch:     1,
			},
			{
				name:          "ProjectOnly_SkipsInstancesAndUsers",
				views:         []BreakGlassGrantView{{ID: "bkg_1", ProjectID: "prj_1"}},
				wantInstCalls: 0,
				wantProjCalls: 1,
				wantUserCalls: 0,
				wantBatch:     1,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for _, mode := range breakGlassStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						t.Parallel()
						db := &breakGlassFakeDB{
							instanceNames: map[[2]string]string{{"tnt_1", "ins_1"}: "box-1"},
							projectNames:  map[[2]string]string{{"tnt_1", "prj_1"}: "Proj 1"},
							usersByID:     map[string]sqlc.User{"usr_req": {ID: "usr_req", Name: "Alice", Email: "alice@example.com"}},
						}
						st, base := mode.make(db)
						svc := newTestBreakGlassService(st, now, nil)
						views := append([]BreakGlassGrantView(nil), tc.views...)

						svc.enrichViews(t.Context(), readScope, views)

						if db.enrichInstCalls.Load() != tc.wantInstCalls ||
							db.enrichProjCalls.Load() != tc.wantProjCalls ||
							db.enrichUserCalls.Load() != tc.wantUserCalls {
							t.Fatalf("enrich calls inst=%d proj=%d user=%d, want %d/%d/%d",
								db.enrichInstCalls.Load(), db.enrichProjCalls.Load(), db.enrichUserCalls.Load(),
								tc.wantInstCalls, tc.wantProjCalls, tc.wantUserCalls)
						}
						if mode.batch && base.batchCalls.Load() != tc.wantBatch {
							t.Fatalf("batchCalls = %d, want %d", base.batchCalls.Load(), tc.wantBatch)
						}
						if tc.wantInstCalls > 0 {
							if !reflect.DeepEqual(db.enrichInstArgs, [][]string{{"ins_1"}}) {
								t.Fatalf("deduped instIDs = %v, want [[ins_1]]", db.enrichInstArgs)
							}
							if views[0].InstanceName != "box-1" || views[1].InstanceName != "box-1" {
								t.Fatalf("expected instance name enriched on all views: %+v", views)
							}
						}
					})
				}
			})
		}
	})

	t.Run("SingleQueryFailureFallsBackToIndependentBestEffort", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("lookup failed")
		cases := []struct {
			name          string
			failInst      bool
			failProj      bool
			failUser      bool
			wantInstName  string
			wantProjName  string
			wantUserName  string
			wantUserEmail string
		}{
			{
				name:          "InstanceLookupFails_PreservesProjectAndUser",
				failInst:      true,
				wantProjName:  "Proj 1",
				wantUserName:  "Alice",
				wantUserEmail: "alice@example.com",
			},
			{
				name:          "ProjectLookupFails_PreservesInstanceAndUser",
				failProj:      true,
				wantInstName:  "box-1",
				wantUserName:  "Alice",
				wantUserEmail: "alice@example.com",
			},
			{
				name:         "UserLookupFails_PreservesInstanceAndProject",
				failUser:     true,
				wantInstName: "box-1",
				wantProjName: "Proj 1",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for _, mode := range breakGlassStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						t.Parallel()
						db := &breakGlassFakeDB{
							instanceNames: map[[2]string]string{{"tnt_1", "ins_1"}: "box-1"},
							projectNames:  map[[2]string]string{{"tnt_1", "prj_1"}: "Proj 1"},
							usersByID:     map[string]sqlc.User{"usr_req": {ID: "usr_req", Name: "Alice", Email: "alice@example.com"}},
						}
						if tc.failInst {
							db.instanceNamesErr = boom
						}
						if tc.failProj {
							db.projectNamesErr = boom
						}
						if tc.failUser {
							db.listUsersErr = boom
						}
						st, base := mode.make(db)
						svc := newTestBreakGlassService(st, now, nil)
						views := []BreakGlassGrantView{{
							ID:          "bkg_1",
							InstanceID:  "ins_1",
							ProjectID:   "prj_1",
							RequesterID: "usr_req",
						}}

						svc.enrichViews(t.Context(), readScope, views)

						got := views[0]
						if got.InstanceName != tc.wantInstName ||
							got.ProjectName != tc.wantProjName ||
							got.RequesterName != tc.wantUserName ||
							got.RequesterEmail != tc.wantUserEmail {
							t.Fatalf("partial enrichment mismatch: got=%+v want=(inst=%q proj=%q user=%q/%q)",
								got, tc.wantInstName, tc.wantProjName, tc.wantUserName, tc.wantUserEmail)
						}
						if mode.batch && base.withScopeCalls.Load() != 3 {
							t.Fatalf("expected 3 isolated fallback WithScope txs, got %d", base.withScopeCalls.Load())
						}
					})
				}
			})
		}
	})
	t.Run("BatchCommitRollback_FallsBackToIndependentBestEffort", func(t *testing.T) {
		t.Parallel()
		db := &breakGlassFakeDB{
			instanceNames: map[[2]string]string{{"tnt_1", "ins_1"}: "box-1"},
			projectNames:  map[[2]string]string{{"tnt_1", "prj_1"}: "Proj 1"},
			usersByID:     map[string]sqlc.User{"usr_req": {ID: "usr_req", Name: "Alice", Email: "alice@example.com"}},
		}
		st := &breakGlassBatchStore{
			breakGlassBaseStore: breakGlassBaseStore{db: db},
			directBatchErr: func(_ store.Scope, _ int64) error {
				return pgx.ErrTxCommitRollback
			},
		}
		svc := newTestBreakGlassService(st, now, nil)
		views := []BreakGlassGrantView{{
			ID:          "bkg_1",
			InstanceID:  "ins_1",
			ProjectID:   "prj_1",
			RequesterID: "usr_req",
		}}

		svc.enrichViews(t.Context(), readScope, views)

		got := views[0]
		if got.InstanceName != "box-1" || got.ProjectName != "Proj 1" || got.RequesterName != "Alice" || got.RequesterEmail != "alice@example.com" {
			t.Fatalf("unexpected fallback enrichment after batch rollback: %+v", got)
		}
		if st.withScopeCalls.Load() != 3 {
			t.Fatalf("expected 3 isolated fallback WithScope txs, got %d", st.withScopeCalls.Load())
		}
	})
}

func legacyBreakGlassSweepIdle(ctx context.Context, s *BreakGlassService, now time.Time) error {
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		_, err := q.ExpireBreakGlassGrants(ctx, ts(now))
		return err
	}); err != nil {
		return err
	}
	if err := s.sweepActiveQualifications(ctx, now); err != nil {
		return err
	}
	return s.store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		_, err := q.ListBreakGlassSessionsToRevoke(ctx)
		return err
	})
}

func legacyBreakGlassListAdmin(ctx context.Context, s *BreakGlassService, f BreakGlassFilter, pageSize int, pageToken string) (*BreakGlassPage, error) {
	at, id, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	var page BreakGlassPage
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		v, err := s.visibility(ctx, q, sc.TenantID, p)
		if err != nil {
			return err
		}
		rows, err := q.ListBreakGlassGrants(ctx, sqlc.ListBreakGlassGrantsParams{
			TenantID: sc.TenantID, All: v.all, UserID: p.UserID, ManagedProjectIds: v.managed,
			InstanceID: optText(f.InstanceID), Status: optText(f.Status), Kind: optText(f.Kind), BeforeCreatedAt: at, BeforeID: id,
			PageLimit: pageLimit(size),
		})
		if err != nil {
			return err
		}
		page = buildPage(rows, size, func(g sqlc.BreakGlassGrant) (time.Time, string) { return g.CreatedAt.Time, g.ID }, newBreakGlassGrantView)
		enrichBreakGlassViews(ctx, q, sc.TenantID, page.Items)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &page, nil
}

func legacyBreakGlassGet(ctx context.Context, s *BreakGlassService, grantID string) (BreakGlassGrantView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return BreakGlassGrantView{}, err
	}
	var view BreakGlassGrantView
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		out, err := s.load(ctx, q, sc.TenantID, grantID, p, false)
		if err != nil {
			return err
		}
		view = enrichBreakGlassView(ctx, q, sc.TenantID, newBreakGlassGrantView(out))
		return nil
	})
	if err != nil {
		return BreakGlassGrantView{}, err
	}
	return view, nil
}

func BenchmarkBreakGlassBatch(b *testing.B) {
	const rttDelay = time.Millisecond
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	adminCtx := breakGlassTestCtx("tnt_1", "usr_admin", authz.TenantAdmin)

	g1 := makeTestBreakGlassGrant("bkg_01m905xemfyzgvfw5b4q8gkjh1", "tnt_1", "prj_1", "ins_1", "usr_owner", "usr_req", domain.BreakGlassActive, now)
	g2 := makeTestBreakGlassGrant("bkg_01m905xemfyzgvfw5b4q8gkjh2", "tnt_1", "prj_2", "ins_2", "usr_owner", "usr_req", domain.BreakGlassPending, now.Add(-time.Minute))

	makeReadDB := func() *breakGlassFakeDB {
		return &breakGlassFakeDB{
			skipHistory: true,
			listGrants:  []sqlc.BreakGlassGrant{g1, g2},
			grantByKey:  map[[2]string]sqlc.BreakGlassGrant{{"tnt_1", g1.ID}: g1},
			instanceNames: map[[2]string]string{
				{"tnt_1", "ins_1"}: "alpha-box",
				{"tnt_1", "ins_2"}: "beta-box",
			},
			projectNames: map[[2]string]string{
				{"tnt_1", "prj_1"}: "Project Alpha",
				{"tnt_1", "prj_2"}: "Project Beta",
			},
			usersByID: map[string]sqlc.User{
				"usr_req": {ID: "usr_req", Name: "Alice Req", Email: "alice@example.com"},
			},
		}
	}

	report := func(b *testing.B, base *breakGlassBaseStore, db *breakGlassFakeDB) {
		b.Helper()
		b.ReportMetric(float64(base.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(base.totalTxs())/float64(b.N), "txs/op")
	}

	b.Run("SweepIdle_1msRTT", func(b *testing.B) {
		b.Run("Before_3Txs_9RTTs", func(b *testing.B) {
			db := &breakGlassFakeDB{skipHistory: true}
			st := &breakGlassFallbackStore{breakGlassBaseStore: breakGlassBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := newTestBreakGlassService(st, now, nil)
			ctx := context.Background()

			b.ResetTimer()
			for range b.N {
				if err := legacyBreakGlassSweepIdle(ctx, svc, now); err != nil {
					b.Fatalf("legacy Sweep: %v", err)
				}
			}
			b.StopTimer()
			report(b, &st.breakGlassBaseStore, db)
		})

		b.Run("After_2Txs_4RTTs", func(b *testing.B) {
			db := &breakGlassFakeDB{skipHistory: true}
			st := &breakGlassBatchStore{breakGlassBaseStore: breakGlassBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := newTestBreakGlassService(st, now, nil)
			ctx := context.Background()

			b.ResetTimer()
			for range b.N {
				if err := svc.Sweep(ctx, now); err != nil {
					b.Fatalf("Sweep: %v", err)
				}
			}
			b.StopTimer()
			report(b, &st.breakGlassBaseStore, db)
		})
	})

	b.Run("AdminList_1msRTT", func(b *testing.B) {
		b.Run("Before_1Tx_6RTTs", func(b *testing.B) {
			db := makeReadDB()
			st := &breakGlassFallbackStore{breakGlassBaseStore: breakGlassBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := newTestBreakGlassService(st, now, nil)

			b.ResetTimer()
			for range b.N {
				if _, err := legacyBreakGlassListAdmin(adminCtx, svc, BreakGlassFilter{}, 20, ""); err != nil {
					b.Fatalf("legacy List: %v", err)
				}
			}
			b.StopTimer()
			report(b, &st.breakGlassBaseStore, db)
		})

		b.Run("After_2Txs_2RTTs", func(b *testing.B) {
			db := makeReadDB()
			st := &breakGlassBatchStore{breakGlassBaseStore: breakGlassBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := newTestBreakGlassService(st, now, nil)

			b.ResetTimer()
			for range b.N {
				if _, err := svc.List(adminCtx, BreakGlassFilter{}, 20, ""); err != nil {
					b.Fatalf("List: %v", err)
				}
			}
			b.StopTimer()
			report(b, &st.breakGlassBaseStore, db)
		})
	})

	b.Run("AdminGet_1msRTT", func(b *testing.B) {
		b.Run("Before_1Tx_6RTTs", func(b *testing.B) {
			db := makeReadDB()
			st := &breakGlassFallbackStore{breakGlassBaseStore: breakGlassBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := newTestBreakGlassService(st, now, nil)

			b.ResetTimer()
			for range b.N {
				if _, err := legacyBreakGlassGet(adminCtx, svc, g1.ID); err != nil {
					b.Fatalf("legacy Get: %v", err)
				}
			}
			b.StopTimer()
			report(b, &st.breakGlassBaseStore, db)
		})

		b.Run("After_2Txs_2RTTs", func(b *testing.B) {
			db := makeReadDB()
			st := &breakGlassBatchStore{breakGlassBaseStore: breakGlassBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := newTestBreakGlassService(st, now, nil)

			b.ResetTimer()
			for range b.N {
				if _, err := svc.Get(adminCtx, g1.ID); err != nil {
					b.Fatalf("Get: %v", err)
				}
			}
			b.StopTimer()
			report(b, &st.breakGlassBaseStore, db)
		})
	})
}
