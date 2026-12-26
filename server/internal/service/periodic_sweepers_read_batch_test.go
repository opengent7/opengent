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

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errPeriodicSweeperBatchQueued = errors.New("test: sqlc query queued into periodic sweeper read batch")

type periodicSweeperCapturedQuery struct {
	sql  string
	args []any
}

type periodicSweeperCaptureDBTX struct {
	queries []periodicSweeperCapturedQuery
}

func (c *periodicSweeperCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, periodicSweeperCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errPeriodicSweeperBatchQueued
}

func (c *periodicSweeperCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, periodicSweeperCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errPeriodicSweeperBatchQueued
}

func (c *periodicSweeperCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, periodicSweeperCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return periodicSweeperCaptureRow{}
}

type periodicSweeperCaptureRow struct{}

func (periodicSweeperCaptureRow) Scan(_ ...any) error { return errPeriodicSweeperBatchQueued }

type periodicSweeperReplayDBTX struct {
	db       *periodicSweeperFakeDB
	captured []periodicSweeperCapturedQuery
	used     int
}

func (r *periodicSweeperReplayDBTX) nextCaptured() (periodicSweeperCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return periodicSweeperCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *periodicSweeperReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *periodicSweeperReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *periodicSweeperReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return periodicSweeperErrRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type periodicSweeperCountingDBTX struct {
	db     *periodicSweeperFakeDB
	onCall func()
}

func (c *periodicSweeperCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *periodicSweeperCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *periodicSweeperCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type periodicSweeperStructRow struct {
	val any
	err error
}

func (r periodicSweeperStructRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return scanStructFields(r.val, dest...)
}

type periodicSweeperErrRow struct{ err error }

func (r periodicSweeperErrRow) Scan(_ ...any) error { return r.err }

type periodicSweeperBytesRow struct {
	raw []byte
	err error
}

func (r periodicSweeperBytesRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return fmt.Errorf("bytes row scan dest len=%d, want 1", len(dest))
	}
	p, ok := dest[0].(*[]byte)
	if !ok {
		return fmt.Errorf("bytes row scan dest[0] is %T, want *[]byte", dest[0])
	}
	*p = append([]byte(nil), r.raw...)
	return nil
}

type periodicSweeperStringRows struct {
	rows []string
	idx  int
}

func (*periodicSweeperStringRows) Close()                                       {}
func (*periodicSweeperStringRows) Err() error                                   { return nil }
func (*periodicSweeperStringRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*periodicSweeperStringRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*periodicSweeperStringRows) RawValues() [][]byte                          { return nil }
func (*periodicSweeperStringRows) Conn() *pgx.Conn                              { return nil }
func (*periodicSweeperStringRows) TypeMap() *pgtype.Map                         { return nil }
func (r *periodicSweeperStringRows) Next() bool                                 { r.idx++; return r.idx < len(r.rows) }
func (r *periodicSweeperStringRows) Values() ([]any, error)                     { return nil, nil }
func (r *periodicSweeperStringRows) Scan(dest ...any) error {
	*dest[0].(*string) = r.rows[r.idx]
	return nil
}

type periodicSweeperPageArg struct {
	afterID  string
	hasAfter bool
	maxRows  int32
	cutoff   time.Time
}

type periodicSweeperSubCall struct {
	tenantID   string
	providerID string
	accountID  string
}

type periodicSweeperFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	// K8sAPIRunner.Sync
	k8sTargets    []sqlc.ListK8sAPITargetsRow
	k8sListErr    error
	k8sCheckErr   error
	k8sCheckCalls atomic.Int64

	// RuntimeVerificationService.SweepVerifications
	verifications    []sqlc.RuntimeVerification
	verificationErr  func(call int64, afterID string) error
	lockVerifErrByID map[string]error
	onLockVerif      func(id string)
	verifPages       []periodicSweeperPageArg
	lockedVerifIDs   []string

	// ModelGatewayService subscription sweepers
	dueTokenRefreshes []sqlc.ListDueSubscriptionTokenRefreshesRow
	tokenListErr      error
	dueQuotaRefreshes []sqlc.ListDueSubscriptionQuotaRefreshesRow
	quotaListErr      error
	tokenListParams   []sqlc.ListDueSubscriptionTokenRefreshesParams
	quotaListParams   []sqlc.ListDueSubscriptionQuotaRefreshesParams
	tokenLockCalls    []periodicSweeperSubCall
	quotaCredCalls    []periodicSweeperSubCall

	// ReclaimService.SweepReclaim & expireArchives
	expiredArchives      []sqlc.AgentInstance
	expiredArchivesErr   error
	reclaimCandidates    []sqlc.AgentInstance
	reclaimListErr       func(call int64, afterID string) error
	expiredArchiveNow    []time.Time
	reclaimPages         []periodicSweeperPageArg
	lockedSnapshotInstID []string

	// TenantDeletionService.SweepDeletions
	tenantsToPurge    []sqlc.Tenant
	tenantsListErr    error
	tenantsPurgeNow   []time.Time
	unpurgedErrByTen  map[string]error
	unpurgedCalledTen []string
	deletedTenantIDs  []string
	auditTenantIDs    []string

	events []string

	queries          atomic.Int64
	k8sListCalls     atomic.Int64
	verifListCalls   atomic.Int64
	tokenListCalls   atomic.Int64
	quotaListCalls   atomic.Int64
	archiveListCalls atomic.Int64
	reclaimListCalls atomic.Int64
	tenantListCalls  atomic.Int64
}

func (d *periodicSweeperFakeDB) recordEvent(ev string) {
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	d.events = append(d.events, ev)
	d.mu.Unlock()
}

func (d *periodicSweeperFakeDB) eventSnapshot() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.events...)
}

func (d *periodicSweeperFakeDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: LockSubscriptionAccountRefresh :exec"):
		if len(args) != 2 {
			return pgconn.CommandTag{}, fmt.Errorf("LockSubscriptionAccountRefresh args len=%d, want 2", len(args))
		}
		tid, _ := args[0].(string)
		aid, _ := args[1].(string)
		if !d.skipHistory {
			d.mu.Lock()
			d.tokenLockCalls = append(d.tokenLockCalls, periodicSweeperSubCall{tenantID: tid, accountID: aid})
			d.events = append(d.events, "lock_token_refresh:"+tid+":"+aid)
			d.mu.Unlock()
		}
		// Return controlled non-secret error so refresh stops cleanly after proving dispatch parity.
		return pgconn.CommandTag{}, pgx.ErrNoRows

	case strings.Contains(sql, "name: InsertAuditLog"):
		if !d.skipHistory && len(args) >= 10 {
			if tid, ok := args[1].(pgtype.Text); ok && tid.Valid {
				d.mu.Lock()
				d.auditTenantIDs = append(d.auditTenantIDs, tid.String)
				d.events = append(d.events, "audit:"+tid.String)
				d.mu.Unlock()
			}
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil

	case strings.Contains(sql, "name: DeleteTenant :execrows"):
		if len(args) != 1 {
			return pgconn.CommandTag{}, fmt.Errorf("DeleteTenant args len=%d, want 1", len(args))
		}
		tid, _ := args[0].(string)
		if !d.skipHistory {
			d.mu.Lock()
			d.deletedTenantIDs = append(d.deletedTenantIDs, tid)
			d.events = append(d.events, "delete_tenant:"+tid)
			d.mu.Unlock()
		}
		return pgconn.NewCommandTag("DELETE 1"), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
	}
}

func (d *periodicSweeperFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: ListK8sAPITargets :many"):
		d.k8sListCalls.Add(1)
		d.recordEvent("list_k8s_api_targets")
		d.mu.Lock()
		err := d.k8sListErr
		rows := append([]sqlc.ListK8sAPITargetsRow(nil), d.k8sTargets...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.ListK8sAPITargetsRow]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "name: ListUnfinishedRuntimeVerifications :many"):
		call := d.verifListCalls.Add(1)
		if len(args) != 2 {
			return nil, fmt.Errorf("ListUnfinishedRuntimeVerifications args len=%d, want 2", len(args))
		}
		afterID, _ := args[0].(string)
		maxRows, _ := args[1].(int32)
		d.mu.Lock()
		if !d.skipHistory {
			d.verifPages = append(d.verifPages, periodicSweeperPageArg{
				afterID:  afterID,
				hasAfter: afterID != "",
				maxRows:  maxRows,
			})
			d.events = append(d.events, fmt.Sprintf("list_verifications:after=%s:max=%d", afterID, maxRows))
		}
		errFn := d.verificationErr
		all := d.verifications
		d.mu.Unlock()
		if errFn != nil {
			if err := errFn(call, afterID); err != nil {
				return nil, err
			}
		}
		return &structRows[sqlc.RuntimeVerification]{rows: sliceVerificationsAfter(all, afterID, int(maxRows)), idx: -1}, nil

	case strings.Contains(sql, "name: ListDueSubscriptionTokenRefreshes :many"):
		d.tokenListCalls.Add(1)
		if len(args) != 2 {
			return nil, fmt.Errorf("ListDueSubscriptionTokenRefreshes args len=%d, want 2", len(args))
		}
		refreshBefore, _ := args[0].(pgtype.Timestamptz)
		pageLimit, _ := args[1].(int32)
		d.mu.Lock()
		if !d.skipHistory {
			d.tokenListParams = append(d.tokenListParams, sqlc.ListDueSubscriptionTokenRefreshesParams{
				RefreshBefore: refreshBefore,
				PageLimit:     pageLimit,
			})
			d.events = append(d.events, "list_due_token_refreshes")
		}
		err := d.tokenListErr
		rows := append([]sqlc.ListDueSubscriptionTokenRefreshesRow(nil), d.dueTokenRefreshes...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.ListDueSubscriptionTokenRefreshesRow]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "name: ListDueSubscriptionQuotaRefreshes :many"):
		d.quotaListCalls.Add(1)
		if len(args) != 2 {
			return nil, fmt.Errorf("ListDueSubscriptionQuotaRefreshes args len=%d, want 2", len(args))
		}
		observedBefore, _ := args[0].(pgtype.Timestamptz)
		pageLimit, _ := args[1].(int32)
		d.mu.Lock()
		if !d.skipHistory {
			d.quotaListParams = append(d.quotaListParams, sqlc.ListDueSubscriptionQuotaRefreshesParams{
				ObservedBefore: observedBefore,
				PageLimit:      pageLimit,
			})
			d.events = append(d.events, "list_due_quota_refreshes")
		}
		err := d.quotaListErr
		rows := append([]sqlc.ListDueSubscriptionQuotaRefreshesRow(nil), d.dueQuotaRefreshes...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.ListDueSubscriptionQuotaRefreshesRow]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "name: ListExpiredArchives :many"):
		d.archiveListCalls.Add(1)
		if len(args) != 1 {
			return nil, fmt.Errorf("ListExpiredArchives args len=%d, want 1", len(args))
		}
		nowTS, _ := args[0].(pgtype.Timestamptz)
		d.mu.Lock()
		if !d.skipHistory {
			d.expiredArchiveNow = append(d.expiredArchiveNow, nowTS.Time.UTC())
			d.events = append(d.events, "list_expired_archives")
		}
		err := d.expiredArchivesErr
		rows := append([]sqlc.AgentInstance(nil), d.expiredArchives...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.AgentInstance]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "name: ListReclaimCandidates :many"):
		call := d.reclaimListCalls.Add(1)
		if len(args) != 3 {
			return nil, fmt.Errorf("ListReclaimCandidates args len=%d, want 3", len(args))
		}
		cutoff, _ := args[0].(pgtype.Timestamptz)
		afterText, _ := args[1].(pgtype.Text)
		maxRows, _ := args[2].(int32)
		afterID := ""
		if afterText.Valid {
			afterID = afterText.String
		}
		d.mu.Lock()
		if !d.skipHistory {
			d.reclaimPages = append(d.reclaimPages, periodicSweeperPageArg{
				afterID:  afterID,
				hasAfter: afterText.Valid,
				maxRows:  maxRows,
				cutoff:   cutoff.Time.UTC(),
			})
			d.events = append(d.events, fmt.Sprintf("list_reclaim_candidates:after=%s:max=%d", afterID, maxRows))
		}
		errFn := d.reclaimListErr
		all := d.reclaimCandidates
		d.mu.Unlock()
		if errFn != nil {
			if err := errFn(call, afterID); err != nil {
				return nil, err
			}
		}
		return &structRows[sqlc.AgentInstance]{rows: sliceCandidatesAfter(all, afterID, int(maxRows)), idx: -1}, nil

	case strings.Contains(sql, "name: ListInstanceClasses :many"):
		d.recordEvent("list_instance_classes")
		return &structRows[sqlc.InstanceClass]{idx: -1}, nil

	case strings.Contains(sql, "name: ListLifecyclePolicies :many"):
		d.recordEvent("list_lifecycle_policies")
		return &structRows[sqlc.LifecyclePolicy]{idx: -1}, nil

	case strings.Contains(sql, "name: ListTenantsToPurge :many"):
		d.tenantListCalls.Add(1)
		if len(args) != 1 {
			return nil, fmt.Errorf("ListTenantsToPurge args len=%d, want 1", len(args))
		}
		nowTS, _ := args[0].(pgtype.Timestamptz)
		d.mu.Lock()
		if !d.skipHistory {
			d.tenantsPurgeNow = append(d.tenantsPurgeNow, nowTS.Time.UTC())
			d.events = append(d.events, "list_tenants_to_purge")
		}
		err := d.tenantsListErr
		rows := append([]sqlc.Tenant(nil), d.tenantsToPurge...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.Tenant]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "name: ListUnpurgedTenantInstances :many"):
		if len(args) != 1 {
			return nil, fmt.Errorf("ListUnpurgedTenantInstances args len=%d, want 1", len(args))
		}
		tid, _ := args[0].(string)
		d.mu.Lock()
		if !d.skipHistory {
			d.unpurgedCalledTen = append(d.unpurgedCalledTen, tid)
			d.events = append(d.events, "list_unpurged:"+tid)
		}
		err := d.unpurgedErrByTen[tid]
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.AgentInstance]{idx: -1}, nil

	case strings.Contains(sql, "name: ListTenantSnapshotIDs :many"):
		if len(args) != 1 {
			return nil, fmt.Errorf("ListTenantSnapshotIDs args len=%d, want 1", len(args))
		}
		tid, _ := args[0].(string)
		d.recordEvent("list_tenant_snapshots:" + tid)
		return &periodicSweeperStringRows{idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (d *periodicSweeperFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: RecordTargetK8sCredentialCheck :one"):
		d.k8sCheckCalls.Add(1)
		d.recordEvent("record_k8s_check")
		if d.k8sCheckErr != nil {
			return periodicSweeperErrRow{err: d.k8sCheckErr}
		}
		return periodicSweeperStructRow{val: sqlc.RecordTargetK8sCredentialCheckRow{WasHealthy: true}}

	case strings.Contains(sql, "name: LockRuntimeVerification :one"):
		if len(args) != 1 {
			return periodicSweeperErrRow{err: fmt.Errorf("LockRuntimeVerification args len=%d, want 1", len(args))}
		}
		id, _ := args[0].(string)
		d.mu.Lock()
		if !d.skipHistory {
			d.lockedVerifIDs = append(d.lockedVerifIDs, id)
			d.events = append(d.events, "lock_verification:"+id)
		}
		err := d.lockVerifErrByID[id]
		cb := d.onLockVerif
		d.mu.Unlock()
		if cb != nil {
			cb(id)
		}
		if err != nil {
			return periodicSweeperErrRow{err: err}
		}
		return periodicSweeperErrRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: GetModelGatewaySettings :one"):
		return periodicSweeperBytesRow{raw: []byte(`{"allow_subscription_providers":true}`)}

	case strings.Contains(sql, "name: GetTenantSecurityPolicy :one"):
		return periodicSweeperBytesRow{raw: []byte(`{"model_gateway_subscription_providers":true}`)}

	case strings.Contains(sql, "name: GetModelGatewayAccountCredential :one"):
		if len(args) != 3 {
			return periodicSweeperErrRow{err: fmt.Errorf("GetModelGatewayAccountCredential args len=%d, want 3", len(args))}
		}
		tid, _ := args[0].(string)
		pid, _ := args[1].(string)
		aid, _ := args[2].(string)
		if !d.skipHistory {
			d.mu.Lock()
			d.quotaCredCalls = append(d.quotaCredCalls, periodicSweeperSubCall{tenantID: tid, providerID: pid, accountID: aid})
			d.events = append(d.events, "quota_cred:"+tid+":"+pid+":"+aid)
			d.mu.Unlock()
		}
		// Return pgx.ErrNoRows so refreshAccountUsageInternal stops cleanly without touching any token material.
		return periodicSweeperErrRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: LockSnapshotInstance :one"):
		if len(args) != 2 {
			return periodicSweeperErrRow{err: fmt.Errorf("LockSnapshotInstance args len=%d, want 2", len(args))}
		}
		instID, _ := args[1].(string)
		if !d.skipHistory {
			d.mu.Lock()
			d.lockedSnapshotInstID = append(d.lockedSnapshotInstID, instID)
			d.events = append(d.events, "lock_snapshot_instance:"+instID)
			d.mu.Unlock()
		}
		return periodicSweeperErrRow{err: pgx.ErrNoRows}

	default:
		return periodicSweeperErrRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

func sliceVerificationsAfter(all []sqlc.RuntimeVerification, afterID string, limit int) []sqlc.RuntimeVerification {
	start := 0
	if afterID != "" {
		start = len(all)
		for i, v := range all {
			if v.ID > afterID {
				start = i
				break
			}
		}
	}
	if start >= len(all) {
		return nil
	}
	end := min(start+limit, len(all))
	return append([]sqlc.RuntimeVerification(nil), all[start:end]...)
}

type periodicSweeperBaseStore struct {
	db          *periodicSweeperFakeDB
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

func (s *periodicSweeperBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *periodicSweeperBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *periodicSweeperBaseStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.addRTT(1)
	err := fn(sqlc.New(&periodicSweeperCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *periodicSweeperBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&periodicSweeperCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *periodicSweeperBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return fn(q, nil)
	})
}

type periodicSweeperFallbackStore struct {
	periodicSweeperBaseStore
}

type periodicSweeperBatchStore struct {
	periodicSweeperBaseStore
	directBatchErr func(scope store.Scope, call int64) error
}

func (s *periodicSweeperBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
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

	capDB := &periodicSweeperCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errPeriodicSweeperBatchQueued) {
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

	repDB := &periodicSweeperReplayDBTX{db: s.db, captured: capDB.queries}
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

type periodicSweeperStoreMode struct {
	name  string
	batch bool
	make  func(db *periodicSweeperFakeDB) (Store, *periodicSweeperBaseStore)
}

func periodicSweeperStoreModes() []periodicSweeperStoreMode {
	return []periodicSweeperStoreMode{
		{
			name:  "WithScopeReadBatch",
			batch: true,
			make: func(db *periodicSweeperFakeDB) (Store, *periodicSweeperBaseStore) {
				st := &periodicSweeperBatchStore{periodicSweeperBaseStore: periodicSweeperBaseStore{db: db}}
				return st, &st.periodicSweeperBaseStore
			},
		},
		{
			name:  "FallbackWithScope",
			batch: false,
			make: func(db *periodicSweeperFakeDB) (Store, *periodicSweeperBaseStore) {
				st := &periodicSweeperFallbackStore{periodicSweeperBaseStore: periodicSweeperBaseStore{db: db}}
				return st, &st.periodicSweeperBaseStore
			},
		},
	}
}

type periodicSweeperFixedClock struct{ now time.Time }

func (c periodicSweeperFixedClock) Now() time.Time { return c.now }

type periodicSweeperStubSubTransport struct{}

func (periodicSweeperStubSubTransport) StartSubscriptionDevice(context.Context, gateway.SubscriptionStartDeviceRequest) (gateway.SubscriptionStartDeviceResponse, error) {
	return gateway.SubscriptionStartDeviceResponse{}, nil
}

func (periodicSweeperStubSubTransport) PollSubscriptionDevice(context.Context, gateway.SubscriptionPollDeviceRequest) (gateway.SubscriptionPollDeviceResponse, error) {
	return gateway.SubscriptionPollDeviceResponse{}, nil
}

func (periodicSweeperStubSubTransport) ExchangeSubscriptionCode(context.Context, gateway.SubscriptionExchangeCodeRequest) (gateway.SubscriptionExchangeCodeResponse, error) {
	return gateway.SubscriptionExchangeCodeResponse{}, nil
}

func (periodicSweeperStubSubTransport) RefreshSubscriptionToken(context.Context, gateway.SubscriptionRefreshTokenRequest) (gateway.SubscriptionRefreshTokenResponse, error) {
	return gateway.SubscriptionRefreshTokenResponse{}, nil
}

func (periodicSweeperStubSubTransport) FetchSubscriptionUsage(context.Context, gateway.SubscriptionFetchUsageRequest) (gateway.SubscriptionFetchUsageResponse, error) {
	return gateway.SubscriptionFetchUsageResponse{}, nil
}

func (periodicSweeperStubSubTransport) RevokeSubscriptionToken(context.Context, gateway.SubscriptionRevokeTokenRequest) (gateway.SubscriptionRevokeTokenResponse, error) {
	return gateway.SubscriptionRevokeTokenResponse{}, nil
}

func (periodicSweeperStubSubTransport) EvictSubscriptionSession(context.Context, gateway.SubscriptionEvictSessionRequest) error {
	return nil
}

func newPeriodicSweeperDiscardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newTestPeriodicK8sRunner(tb testing.TB, st Store, box *secret.Box, now time.Time, checker K8sChecker) *K8sAPIRunner {
	tb.Helper()
	targets := &TargetService{
		store:    st,
		box:      box,
		k8sCheck: checker,
		clock:    periodicSweeperFixedClock{now: now},
		install: InstallInfo{
			EnrollAddr:    "enroll.example.com:443",
			HubAddr:       "hub.example.com:443",
			ServerName:    "opengent.example.com",
			CAFingerprint: "sha256:test",
		},
	}
	r := NewK8sAPIRunner(targets, K8sComponentImages{
		Operator: "ghcr.io/opengent/operator:v1",
		Egress:   "ghcr.io/opengent/egress:v1",
	}, 2*time.Minute, newPeriodicSweeperDiscardLogger())
	r.now = func() time.Time { return now }
	r.reconcile = func(ctx context.Context, _ *k8s.Parsed, _ *slog.Logger) error {
		<-ctx.Done()
		return ctx.Err()
	}
	r.tunnelRegisteredFn = func(_ context.Context, _ sqlc.ListK8sAPITargetsRow, _ *k8s.Parsed) (bool, error) {
		return true, nil
	}
	r.deployFn = func(_ context.Context, _ sqlc.ListK8sAPITargetsRow, _ *k8s.Parsed) (bool, error) {
		return true, nil
	}
	return r
}

func makePeriodicSealedK8sTarget(tb testing.TB, box *secret.Box, tenantID, targetID string, checkedAt time.Time, healthy bool) sqlc.ListK8sAPITargetsRow {
	tb.Helper()
	// Synthetic non-secret fixture payload; never log or format raw credential contents in diagnostics.
	raw, err := json.Marshal(K8sCredentialInput{
		Kind:      "token",
		APIServer: "https://k8s-" + targetID + ".example.com:6443",
		CAPEM:     "-----BEGIN CERTIFICATE-----\nMIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8A\n-----END CERTIFICATE-----\n",
		Token:     "synthetic-k8s-fixture-" + targetID,
	})
	if err != nil {
		tb.Fatal("marshal synthetic k8s target fixture failed")
	}
	enc, err := box.Seal(raw, k8sCredentialPurpose(tenantID, targetID))
	if err != nil {
		tb.Fatal("seal synthetic k8s target fixture failed")
	}
	return sqlc.ListK8sAPITargetsRow{
		ID:            targetID,
		TenantID:      tenantID,
		Name:          "cluster-" + targetID,
		CredentialEnc: enc,
		CheckedAt:     pgtype.Timestamptz{Time: checkedAt, Valid: true},
		Healthy:       healthy,
	}
}

func newTestPeriodicModelGatewayService(st Store, now time.Time, transport SubscriptionTransport) *ModelGatewayService {
	svc := NewModelGatewayService(st, nil, nil)
	svc.clock = periodicSweeperFixedClock{now: now}
	svc.logger = newPeriodicSweeperDiscardLogger()
	svc.subscriptions = transport
	return svc
}

func newTestPeriodicReclaimService(st Store) *ReclaimService {
	return NewReclaimService(st, nil, nil, nil, newPeriodicSweeperDiscardLogger())
}

func newTestPeriodicTenantDeletionService(st Store, now time.Time) *TenantDeletionService {
	return NewTenantDeletionService(
		st,
		audit.NewRecorder(periodicSweeperFixedClock{now: now}),
		periodicSweeperFixedClock{now: now},
		nil,
		nil,
		nil,
		nil,
		nil,
		DefaultTenantDeletionGrace,
		newPeriodicSweeperDiscardLogger(),
	)
}

func TestPeriodicSweepersReadBatchIdleTicks(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 14, 0, 0, 0, time.UTC)
	box, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatalf("secret.New: %v", err)
	}

	type idleSummary struct {
		events []string
	}

	type sweeperCase struct {
		name           string
		wantBatches    int64
		wantBatchRTTs  int64
		wantFallRTTs   int64
		wantEvents     []string
		run            func(t *testing.T, st Store, db *periodicSweeperFakeDB)
		verifyDBParams func(t *testing.T, db *periodicSweeperFakeDB)
	}

	cases := []sweeperCase{
		{
			name:          "K8sAPIRunnerSync",
			wantBatches:   1,
			wantBatchRTTs: 1,
			wantFallRTTs:  3,
			wantEvents:    []string{"list_k8s_api_targets"},
			run: func(t *testing.T, st Store, _ *periodicSweeperFakeDB) {
				r := newTestPeriodicK8sRunner(t, st, box, now, nil)
				defer r.stopAll()
				if err := r.Sync(t.Context()); err != nil {
					t.Fatalf("K8sAPIRunner.Sync idle: %v", err)
				}
			},
			verifyDBParams: func(t *testing.T, db *periodicSweeperFakeDB) {
				if got := db.k8sListCalls.Load(); got != 1 {
					t.Fatalf("ListK8sAPITargets calls = %d, want 1", got)
				}
			},
		},
		{
			name:          "RuntimeVerificationSweep",
			wantBatches:   1,
			wantBatchRTTs: 1,
			wantFallRTTs:  3,
			wantEvents:    []string{"list_verifications:after=:max=100"},
			run: func(t *testing.T, st Store, _ *periodicSweeperFakeDB) {
				svc := NewRuntimeVerificationService(st, nil, nil, nil)
				if err := svc.SweepVerifications(t.Context(), now); err != nil {
					t.Fatalf("SweepVerifications idle: %v", err)
				}
			},
			verifyDBParams: func(t *testing.T, db *periodicSweeperFakeDB) {
				want := []periodicSweeperPageArg{{afterID: "", hasAfter: false, maxRows: 100}}
				if !reflect.DeepEqual(db.verifPages, want) {
					t.Fatalf("verifPages = %+v, want %+v", db.verifPages, want)
				}
			},
		},
		{
			name:          "SubscriptionTokenAndQuotaSweeps",
			wantBatches:   2,
			wantBatchRTTs: 2,
			wantFallRTTs:  6,
			wantEvents:    []string{"list_due_token_refreshes", "list_due_quota_refreshes"},
			run: func(t *testing.T, st Store, _ *periodicSweeperFakeDB) {
				svc := newTestPeriodicModelGatewayService(st, now, periodicSweeperStubSubTransport{})
				if err := svc.SweepSubscriptionTokenRefreshes(t.Context()); err != nil {
					t.Fatalf("SweepSubscriptionTokenRefreshes idle: %v", err)
				}
				if err := svc.SweepSubscriptionQuotaRefreshes(t.Context()); err != nil {
					t.Fatalf("SweepSubscriptionQuotaRefreshes idle: %v", err)
				}
			},
			verifyDBParams: func(t *testing.T, db *periodicSweeperFakeDB) {
				if len(db.tokenListParams) != 1 || !db.tokenListParams[0].RefreshBefore.Time.UTC().Equal(now.Add(10*time.Minute)) || db.tokenListParams[0].PageLimit != 50 {
					t.Fatalf("tokenListParams = %+v, want RefreshBefore=%v PageLimit=50", db.tokenListParams, now.Add(10*time.Minute))
				}
				if len(db.quotaListParams) != 1 || !db.quotaListParams[0].ObservedBefore.Time.UTC().Equal(now.Add(-time.Minute)) || db.quotaListParams[0].PageLimit != 50 {
					t.Fatalf("quotaListParams = %+v, want ObservedBefore=%v PageLimit=50", db.quotaListParams, now.Add(-time.Minute))
				}
			},
		},
		{
			name:          "ReclaimSweep",
			wantBatches:   2,
			wantBatchRTTs: 2,
			wantFallRTTs:  6,
			wantEvents:    []string{"list_expired_archives", "list_reclaim_candidates:after=:max=500"},
			run: func(t *testing.T, st Store, _ *periodicSweeperFakeDB) {
				svc := newTestPeriodicReclaimService(st)
				if err := svc.SweepReclaim(t.Context(), now); err != nil {
					t.Fatalf("SweepReclaim idle: %v", err)
				}
			},
			verifyDBParams: func(t *testing.T, db *periodicSweeperFakeDB) {
				if len(db.expiredArchiveNow) != 1 || !db.expiredArchiveNow[0].Equal(now) {
					t.Fatalf("expiredArchiveNow = %v, want [%v]", db.expiredArchiveNow, now)
				}
				wantPages := []periodicSweeperPageArg{{
					afterID:  "",
					hasAfter: false,
					maxRows:  reclaimBatch,
					cutoff:   now.Add(-minReclaimRecent),
				}}
				if !reflect.DeepEqual(db.reclaimPages, wantPages) {
					t.Fatalf("reclaimPages = %+v, want %+v", db.reclaimPages, wantPages)
				}
			},
		},
		{
			name:          "TenantDeletionSweep",
			wantBatches:   1,
			wantBatchRTTs: 1,
			wantFallRTTs:  3,
			wantEvents:    []string{"list_tenants_to_purge"},
			run: func(t *testing.T, st Store, _ *periodicSweeperFakeDB) {
				svc := newTestPeriodicTenantDeletionService(st, now)
				if err := svc.SweepDeletions(t.Context(), now); err != nil {
					t.Fatalf("SweepDeletions idle: %v", err)
				}
			},
			verifyDBParams: func(t *testing.T, db *periodicSweeperFakeDB) {
				if len(db.tenantsPurgeNow) != 1 || !db.tenantsPurgeNow[0].Equal(now) {
					t.Fatalf("tenantsPurgeNow = %v, want [%v]", db.tenantsPurgeNow, now)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var results []idleSummary
			for _, mode := range periodicSweeperStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &periodicSweeperFakeDB{}
					st, base := mode.make(db)

					tc.run(t, st, db)
					tc.verifyDBParams(t, db)

					gotEvents := db.eventSnapshot()
					if !reflect.DeepEqual(gotEvents, tc.wantEvents) {
						t.Fatalf("events = %v, want %v", gotEvents, tc.wantEvents)
					}

					wantScopes := make([]store.Scope, tc.wantBatches)
					wantSteps := make([]int, tc.wantBatches)
					for i := range wantScopes {
						wantScopes[i] = store.Scope{Platform: true, ReadOnly: true}
						wantSteps[i] = 1
					}

					if mode.batch {
						if got := base.batchCalls.Load(); got != tc.wantBatches {
							t.Fatalf("batchCalls = %d, want %d", got, tc.wantBatches)
						}
						if got := base.withScopeCalls.Load(); got != 0 {
							t.Fatalf("withScopeCalls = %d, want 0", got)
						}
						if got := base.rtts.Load(); got != tc.wantBatchRTTs {
							t.Fatalf("simulated RTTs = %d, want %d", got, tc.wantBatchRTTs)
						}
						if !reflect.DeepEqual(base.batchScopes, wantScopes) {
							t.Fatalf("batchScopes = %+v, want %+v", base.batchScopes, wantScopes)
						}
						if !reflect.DeepEqual(base.batchStepCounts, wantSteps) {
							t.Fatalf("batchStepCounts = %v, want %v", base.batchStepCounts, wantSteps)
						}
					} else {
						if got := base.withScopeCalls.Load(); got != tc.wantBatches {
							t.Fatalf("withScopeCalls = %d, want %d", got, tc.wantBatches)
						}
						if got := base.batchCalls.Load(); got != 0 {
							t.Fatalf("batchCalls = %d, want 0", got)
						}
						if got := base.rtts.Load(); got != tc.wantFallRTTs {
							t.Fatalf("simulated RTTs = %d, want %d", got, tc.wantFallRTTs)
						}
						if !reflect.DeepEqual(base.withScopeScopes, wantScopes) {
							t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, wantScopes)
						}
					}

					results = append(results, idleSummary{events: gotEvents})
				})
			}

			if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
				t.Fatalf("WithScopeReadBatch vs FallbackWithScope parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
			}
		})
	}
}

func TestPeriodicSweepersReadBatchK8sAPICandidatesAndErrors(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 14, 15, 0, 0, time.UTC)
	box, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatalf("secret.New: %v", err)
	}

	t.Run("CandidatesOpenAndRecheckOutsideBatch", func(t *testing.T) {
		t.Parallel()

		freshRow := makePeriodicSealedK8sTarget(t, box, "tnt_a", "tgt_fresh", now.Add(-30*time.Second), true)
		staleRow := makePeriodicSealedK8sTarget(t, box, "tnt_b", "tgt_stale", now.Add(-10*time.Minute), true)

		type summary struct {
			deployedIDs []string
			rechecked   int64
			k8sChecks   int64
			firstEvent  string
		}
		var results []summary

		for _, mode := range periodicSweeperStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &periodicSweeperFakeDB{
					k8sTargets: []sqlc.ListK8sAPITargetsRow{freshRow, staleRow},
				}
				st, base := mode.make(db)

				var rechecked atomic.Int64
				checker := func(_ context.Context, _ *k8s.Parsed, checkNow time.Time) k8s.CheckResult {
					rechecked.Add(1)
					db.recordEvent("k8s_health_check")
					return k8s.CheckResult{Reachable: true, CheckedAt: checkNow}
				}
				r := newTestPeriodicK8sRunner(t, st, box, now, checker)
				defer r.stopAll()

				var (
					deployMu    sync.Mutex
					deployedIDs []string
				)
				r.deployFn = func(_ context.Context, row sqlc.ListK8sAPITargetsRow, _ *k8s.Parsed) (bool, error) {
					deployMu.Lock()
					deployedIDs = append(deployedIDs, row.ID)
					deployMu.Unlock()
					db.recordEvent("deploy:" + row.ID)
					return true, nil
				}

				if err := r.Sync(t.Context()); err != nil {
					t.Fatalf("K8sAPIRunner.Sync failed: %v", err)
				}

				slices.Sort(deployedIDs)
				wantDeployed := []string{"tgt_fresh", "tgt_stale"}
				if !reflect.DeepEqual(deployedIDs, wantDeployed) {
					t.Fatalf("deployed target IDs = %v, want %v", deployedIDs, wantDeployed)
				}
				if got := rechecked.Load(); got != 1 {
					t.Fatalf("recheck count = %d, want 1", got)
				}
				if got := db.k8sCheckCalls.Load(); got != 1 {
					t.Fatalf("RecordTargetK8sCredentialCheck calls = %d, want 1", got)
				}

				events := db.eventSnapshot()
				if len(events) == 0 || events[0] != "list_k8s_api_targets" {
					t.Fatalf("expected list_k8s_api_targets first, got events=%v", events)
				}

				if mode.batch {
					if base.batchCalls.Load() != 1 {
						t.Fatalf("batchCalls = %d, want 1", base.batchCalls.Load())
					}
					if !reflect.DeepEqual(base.batchScopes, []store.Scope{{Platform: true, ReadOnly: true}}) {
						t.Fatalf("batchScopes = %+v", base.batchScopes)
					}
					// RecheckK8sCredential writes via writable Platform WithScope outside the batch.
					if !reflect.DeepEqual(base.withScopeScopes, []store.Scope{{Platform: true}}) {
						t.Fatalf("withScopeScopes = %+v, want [{Platform:true}]", base.withScopeScopes)
					}
				} else {
					wantScopes := []store.Scope{
						{Platform: true, ReadOnly: true},
						{Platform: true},
					}
					if !reflect.DeepEqual(base.withScopeScopes, wantScopes) {
						t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, wantScopes)
					}
				}

				results = append(results, summary{
					deployedIDs: deployedIDs,
					rechecked:   rechecked.Load(),
					k8sChecks:   db.k8sCheckCalls.Load(),
					firstEvent:  events[0],
				})
			})
		}

		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("K8sAPIRunner.Sync parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("ListErrorPropagation", func(t *testing.T) {
		t.Parallel()

		listBoom := errors.New("k8s targets query failed")
		var errMsgs []string

		for _, mode := range periodicSweeperStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &periodicSweeperFakeDB{k8sListErr: listBoom}
				st, _ := mode.make(db)
				r := newTestPeriodicK8sRunner(t, st, box, now, nil)
				defer r.stopAll()

				err := r.Sync(t.Context())
				if !errors.Is(err, listBoom) {
					t.Fatalf("Sync err = %v, want errors.Is(%v)", err, listBoom)
				}
				if !strings.Contains(err.Error(), "list kubernetes api targets:") {
					t.Fatalf("Sync err = %q, want wrap prefix", err.Error())
				}
				if errors.Is(err, errPeriodicSweeperBatchQueued) {
					t.Fatalf("Sync leaked capture sentinel")
				}
				errMsgs = append(errMsgs, err.Error())
			})
		}

		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("error message mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
		}
	})

	t.Run("DirectBatchErrorPropagation", func(t *testing.T) {
		t.Parallel()

		directErr := errors.New("begin tx failed")
		db := &periodicSweeperFakeDB{}
		st := &periodicSweeperBatchStore{
			periodicSweeperBaseStore: periodicSweeperBaseStore{db: db},
			directBatchErr: func(store.Scope, int64) error {
				return directErr
			},
		}
		r := newTestPeriodicK8sRunner(t, st, box, now, nil)
		defer r.stopAll()

		err := r.Sync(t.Context())
		if !errors.Is(err, directErr) || !strings.Contains(err.Error(), "list kubernetes api targets:") {
			t.Fatalf("Sync direct batch err = %v, want wrapped %v", err, directErr)
		}
		if db.queries.Load() != 0 {
			t.Fatalf("queries = %d, want 0", db.queries.Load())
		}
	})
}

func TestPeriodicSweepersReadBatchRuntimeVerificationsMultiPageAndErrors(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 14, 30, 0, 0, time.UTC)

	t.Run("MultiPagePaginationAndErrorJoin", func(t *testing.T) {
		t.Parallel()

		verifs := make([]sqlc.RuntimeVerification, 105)
		for i := range verifs {
			verifs[i] = sqlc.RuntimeVerification{
				ID:     fmt.Sprintf("rv_%03d", i),
				Status: "pending",
			}
		}
		advBoom1 := errors.New("lock rv_003 failed")
		advBoom2 := errors.New("lock rv_102 failed")

		type summary struct {
			pages   []periodicSweeperPageArg
			locked  int
			firstID string
			lastID  string
			errMsg  string
			hasErr1 bool
			hasErr2 bool
		}
		var results []summary

		for _, mode := range periodicSweeperStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &periodicSweeperFakeDB{
					verifications: verifs,
					lockVerifErrByID: map[string]error{
						"rv_003": advBoom1,
						"rv_102": advBoom2,
					},
				}
				st, base := mode.make(db)
				svc := NewRuntimeVerificationService(st, nil, nil, nil)

				err := svc.SweepVerifications(t.Context(), now)
				if !errors.Is(err, advBoom1) || !errors.Is(err, advBoom2) {
					t.Fatalf("SweepVerifications err = %v, want both joined errors", err)
				}
				if errors.Is(err, errPeriodicSweeperBatchQueued) {
					t.Fatalf("SweepVerifications leaked capture sentinel")
				}

				wantPages := []periodicSweeperPageArg{
					{afterID: "", hasAfter: false, maxRows: 100},
					{afterID: "rv_099", hasAfter: true, maxRows: 100},
				}
				if !reflect.DeepEqual(db.verifPages, wantPages) {
					t.Fatalf("verifPages = %+v, want %+v", db.verifPages, wantPages)
				}
				if len(db.lockedVerifIDs) != 105 || db.lockedVerifIDs[0] != "rv_000" || db.lockedVerifIDs[104] != "rv_104" {
					t.Fatalf("lockedVerifIDs len=%d first/last mismatch", len(db.lockedVerifIDs))
				}

				wantReadScopes := []store.Scope{
					{Platform: true, ReadOnly: true},
					{Platform: true, ReadOnly: true},
				}
				if mode.batch {
					if base.batchCalls.Load() != 2 {
						t.Fatalf("batchCalls = %d, want 2", base.batchCalls.Load())
					}
					if !reflect.DeepEqual(base.batchScopes, wantReadScopes) {
						t.Fatalf("batchScopes = %+v, want %+v", base.batchScopes, wantReadScopes)
					}
					if !reflect.DeepEqual(base.batchStepCounts, []int{1, 1}) {
						t.Fatalf("batchStepCounts = %v, want [1 1]", base.batchStepCounts)
					}
					// 105 advance() calls use WithScopeTx outside the read batch.
					if base.withScopeCalls.Load() != 105 {
						t.Fatalf("withScopeCalls = %d, want 105", base.withScopeCalls.Load())
					}
				} else {
					// 2 list calls + 105 advance() calls.
					if base.withScopeCalls.Load() != 107 {
						t.Fatalf("withScopeCalls = %d, want 107", base.withScopeCalls.Load())
					}
				}

				results = append(results, summary{
					pages:   db.verifPages,
					locked:  len(db.lockedVerifIDs),
					firstID: db.lockedVerifIDs[0],
					lastID:  db.lockedVerifIDs[len(db.lockedVerifIDs)-1],
					errMsg:  err.Error(),
					hasErr1: errors.Is(err, advBoom1),
					hasErr2: errors.Is(err, advBoom2),
				})
			})
		}

		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("SweepVerifications multi-page parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("CancelStopsMidPageAndListErrorPropagates", func(t *testing.T) {
		t.Parallel()

		verifs := []sqlc.RuntimeVerification{
			{ID: "rv_001", Status: "pending"},
			{ID: "rv_002", Status: "pending"},
		}
		var cancelLockedCounts []int
		for _, mode := range periodicSweeperStoreModes() {
			t.Run(mode.name+"/Cancel", func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				db := &periodicSweeperFakeDB{
					verifications: verifs,
					onLockVerif: func(id string) {
						if id == "rv_001" {
							cancel()
						}
					},
				}
				st, _ := mode.make(db)
				svc := NewRuntimeVerificationService(st, nil, nil, nil)

				err := svc.SweepVerifications(ctx, now)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("SweepVerifications cancel err = %v, want context.Canceled", err)
				}
				if len(db.lockedVerifIDs) != 1 || db.lockedVerifIDs[0] != "rv_001" {
					t.Fatalf("lockedVerifIDs = %v, want [rv_001]", db.lockedVerifIDs)
				}
				cancelLockedCounts = append(cancelLockedCounts, len(db.lockedVerifIDs))
			})
		}
		if len(cancelLockedCounts) == 2 && cancelLockedCounts[0] != cancelLockedCounts[1] {
			t.Fatalf("cancel locked counts mismatch: %v", cancelLockedCounts)
		}

		page2Boom := errors.New("page 2 verification list failed")
		verifs100 := make([]sqlc.RuntimeVerification, 100)
		for i := range verifs100 {
			verifs100[i] = sqlc.RuntimeVerification{ID: fmt.Sprintf("rv_%03d", i), Status: "pending"}
		}
		var listErrMsgs []string
		for _, mode := range periodicSweeperStoreModes() {
			t.Run(mode.name+"/Page2ListError", func(t *testing.T) {
				db := &periodicSweeperFakeDB{
					verifications: verifs100,
					verificationErr: func(call int64, _ string) error {
						if call == 2 {
							return page2Boom
						}
						return nil
					},
				}
				st, _ := mode.make(db)
				svc := NewRuntimeVerificationService(st, nil, nil, nil)

				err := svc.SweepVerifications(t.Context(), now)
				if !errors.Is(err, page2Boom) {
					t.Fatalf("SweepVerifications page2 err = %v, want %v", err, page2Boom)
				}
				if errors.Is(err, errPeriodicSweeperBatchQueued) {
					t.Fatalf("SweepVerifications leaked capture sentinel")
				}
				listErrMsgs = append(listErrMsgs, err.Error())
			})
		}
		if len(listErrMsgs) == 2 && listErrMsgs[0] != listErrMsgs[1] {
			t.Fatalf("page2 error message mismatch: %v", listErrMsgs)
		}
	})
}

func TestPeriodicSweepersReadBatchSubscriptionsCandidatesAndErrors(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)

	t.Run("CandidatesFilterAndDispatchParity", func(t *testing.T) {
		t.Parallel()

		type summary struct {
			tokenLocks []periodicSweeperSubCall
			quotaCreds []periodicSweeperSubCall
		}
		var results []summary

		for _, mode := range periodicSweeperStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &periodicSweeperFakeDB{
					dueTokenRefreshes: []sqlc.ListDueSubscriptionTokenRefreshesRow{
						{TenantID: "tnt_1", ProviderID: "mgp_1", ID: "mga_chatgpt", UpstreamProvider: domain.UpstreamChatGPT},
						{TenantID: "tnt_2", ProviderID: "mgp_2", ID: "mga_copilot", UpstreamProvider: domain.UpstreamCopilot},
					},
					dueQuotaRefreshes: []sqlc.ListDueSubscriptionQuotaRefreshesRow{
						{TenantID: "tnt_1", ProviderID: "mgp_1", ID: "mga_chatgpt", UpstreamProvider: domain.UpstreamChatGPT},
						{TenantID: "tnt_2", ProviderID: "mgp_2", ID: "mga_copilot", UpstreamProvider: domain.UpstreamCopilot},
					},
				}
				st, base := mode.make(db)
				svc := newTestPeriodicModelGatewayService(st, now, periodicSweeperStubSubTransport{})

				if err := svc.SweepSubscriptionTokenRefreshes(t.Context()); err != nil {
					t.Fatalf("SweepSubscriptionTokenRefreshes failed: %v", err)
				}
				if err := svc.SweepSubscriptionQuotaRefreshes(t.Context()); err != nil {
					t.Fatalf("SweepSubscriptionQuotaRefreshes failed: %v", err)
				}

				// Token refresh must only dispatch ChatGPT accounts (skip Copilot).
				wantTokenLocks := []periodicSweeperSubCall{
					{tenantID: "tnt_1", accountID: "mga_chatgpt"},
				}
				if !reflect.DeepEqual(db.tokenLockCalls, wantTokenLocks) {
					t.Fatalf("token refresh calls = %+v, want %+v", db.tokenLockCalls, wantTokenLocks)
				}

				// Quota refresh dispatches both ChatGPT and Copilot accounts.
				wantQuotaCreds := []periodicSweeperSubCall{
					{tenantID: "tnt_1", providerID: "mgp_1", accountID: "mga_chatgpt"},
					{tenantID: "tnt_2", providerID: "mgp_2", accountID: "mga_copilot"},
				}
				if !reflect.DeepEqual(db.quotaCredCalls, wantQuotaCreds) {
					t.Fatalf("quota refresh calls = %+v, want %+v", db.quotaCredCalls, wantQuotaCreds)
				}

				if mode.batch {
					wantBatchScopes := []store.Scope{
						{Platform: true, ReadOnly: true},
						{Platform: true, ReadOnly: true},
					}
					if !reflect.DeepEqual(base.batchScopes, wantBatchScopes) {
						t.Fatalf("batchScopes = %+v, want %+v", base.batchScopes, wantBatchScopes)
					}
					// Per-account refresh calls remain tenant-scoped WithScope / WithScopeTx outside the batch.
					wantTenantScopes := []store.Scope{
						{TenantID: "tnt_1"},
						{TenantID: "tnt_1"},
						{TenantID: "tnt_2"},
					}
					if !reflect.DeepEqual(base.withScopeScopes, wantTenantScopes) {
						t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, wantTenantScopes)
					}
				} else {
					wantScopes := []store.Scope{
						{Platform: true, ReadOnly: true},
						{TenantID: "tnt_1"},
						{Platform: true, ReadOnly: true},
						{TenantID: "tnt_1"},
						{TenantID: "tnt_2"},
					}
					if !reflect.DeepEqual(base.withScopeScopes, wantScopes) {
						t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, wantScopes)
					}
				}

				results = append(results, summary{
					tokenLocks: db.tokenLockCalls,
					quotaCreds: db.quotaCredCalls,
				})
			})
		}

		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("subscription sweepers parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("ListErrorPropagation", func(t *testing.T) {
		t.Parallel()

		tokenBoom := errors.New("token list query failed")
		quotaBoom := errors.New("quota list query failed")
		type errPair struct{ tokenErr, quotaErr string }
		var results []errPair

		for _, mode := range periodicSweeperStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &periodicSweeperFakeDB{
					tokenListErr: tokenBoom,
					quotaListErr: quotaBoom,
				}
				st, _ := mode.make(db)
				svc := newTestPeriodicModelGatewayService(st, now, periodicSweeperStubSubTransport{})

				terr := svc.SweepSubscriptionTokenRefreshes(t.Context())
				if !errors.Is(terr, tokenBoom) || errors.Is(terr, errPeriodicSweeperBatchQueued) {
					t.Fatalf("SweepSubscriptionTokenRefreshes err = %v, want %v", terr, tokenBoom)
				}
				qerr := svc.SweepSubscriptionQuotaRefreshes(t.Context())
				if !errors.Is(qerr, quotaBoom) || errors.Is(qerr, errPeriodicSweeperBatchQueued) {
					t.Fatalf("SweepSubscriptionQuotaRefreshes err = %v, want %v", qerr, quotaBoom)
				}
				if len(db.tokenLockCalls) != 0 || len(db.quotaCredCalls) != 0 {
					t.Fatalf("expected 0 downstream refresh calls on list error")
				}
				results = append(results, errPair{tokenErr: terr.Error(), quotaErr: qerr.Error()})
			})
		}

		if len(results) == 2 && results[0] != results[1] {
			t.Fatalf("subscription list error parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})
}

func TestPeriodicSweepersReadBatchReclaimMultiPageArchiveOrderAndErrors(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 16, 0, 0, 0, time.UTC)

	t.Run("ArchiveExpiresBeforeCandidatesAndMultiPagePagination", func(t *testing.T) {
		t.Parallel()

		archived := sqlc.AgentInstance{
			ID:        "ins_arch_1",
			TenantID:  "tnt_arch",
			State:     string(domain.StateArchived),
			CreatedAt: ts(now.Add(-60 * 24 * time.Hour)),
		}
		candidates := make([]sqlc.AgentInstance, reclaimBatch+5)
		for i := range candidates {
			candidates[i] = sqlc.AgentInstance{
				ID:           fmt.Sprintf("ins_%04d", i),
				TenantID:     "tnt_1",
				ProjectID:    "prj_1",
				State:        string(domain.StateHibernated),
				LastActiveAt: ts(now.Add(-2 * 24 * time.Hour)),
				CreatedAt:    ts(now.Add(-3 * 24 * time.Hour)),
			}
		}

		type summary struct {
			reclaimPages []periodicSweeperPageArg
			lockedArch   []string
			archBeforeP1 bool
		}
		var results []summary

		for _, mode := range periodicSweeperStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &periodicSweeperFakeDB{
					expiredArchives:   []sqlc.AgentInstance{archived},
					reclaimCandidates: candidates,
				}
				st, base := mode.make(db)
				svc := newTestPeriodicReclaimService(st)

				if err := svc.SweepReclaim(t.Context(), now); err != nil {
					t.Fatalf("SweepReclaim failed: %v", err)
				}

				wantPages := []periodicSweeperPageArg{
					{afterID: "", hasAfter: false, maxRows: reclaimBatch, cutoff: now.Add(-minReclaimRecent)},
					{afterID: fmt.Sprintf("ins_%04d", reclaimBatch-1), hasAfter: true, maxRows: reclaimBatch, cutoff: now.Add(-minReclaimRecent)},
				}
				if !reflect.DeepEqual(db.reclaimPages, wantPages) {
					t.Fatalf("reclaimPages = %+v, want %+v", db.reclaimPages, wantPages)
				}
				if !reflect.DeepEqual(db.lockedSnapshotInstID, []string{"ins_arch_1"}) {
					t.Fatalf("lockedSnapshotInstID = %v, want [ins_arch_1]", db.lockedSnapshotInstID)
				}

				// Verify archive expiration completed BEFORE ListReclaimCandidates ran.
				events := db.eventSnapshot()
				idxArchList := slices.Index(events, "list_expired_archives")
				idxArchPurge := slices.Index(events, "lock_snapshot_instance:ins_arch_1")
				idxCandP1 := slices.Index(events, fmt.Sprintf("list_reclaim_candidates:after=:max=%d", reclaimBatch))
				idxCandP2 := slices.Index(events, fmt.Sprintf("list_reclaim_candidates:after=%s:max=%d", fmt.Sprintf("ins_%04d", reclaimBatch-1), reclaimBatch))
				if idxArchList < 0 || idxArchPurge < 0 || idxCandP1 < 0 || idxCandP2 < 0 {
					t.Fatalf("missing expected events in %v", events)
				}
				if idxArchList >= idxArchPurge || idxArchPurge >= idxCandP1 || idxCandP1 >= idxCandP2 {
					t.Fatalf("archive expiration must finish before reclaim candidate listing; indices archList=%d archPurge=%d p1=%d p2=%d",
						idxArchList, idxArchPurge, idxCandP1, idxCandP2)
				}

				if mode.batch {
					// 3 platform 1-step batches (expireArchives + 2 reclaim pages) + 1 tenant 2-step batch (sweepLifecycleCache).
					var platformBatches int
					for i, sc := range base.batchScopes {
						if sc.Platform {
							platformBatches++
							if !sc.ReadOnly {
								t.Fatalf("platform batch scope %d missing ReadOnly: %+v", i, sc)
							}
							if base.batchStepCounts[i] != 1 {
								t.Fatalf("platform batch %d step count = %d, want 1", i, base.batchStepCounts[i])
							}
						}
					}
					if platformBatches != 3 {
						t.Fatalf("platform batch count = %d, want 3 (expireArchives + 2 candidate pages)", platformBatches)
					}
					// Only purgeArchive uses WithScopeTx directly.
					if !reflect.DeepEqual(base.withScopeScopes, []store.Scope{{TenantID: "tnt_arch"}}) {
						t.Fatalf("withScopeScopes = %+v, want [{TenantID:tnt_arch}]", base.withScopeScopes)
					}
				}

				results = append(results, summary{
					reclaimPages: db.reclaimPages,
					lockedArch:   db.lockedSnapshotInstID,
					archBeforeP1: idxArchPurge < idxCandP1,
				})
			})
		}

		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("SweepReclaim multi-page parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("ExpireArchivesErrorStillRunsReclaimCandidates", func(t *testing.T) {
		t.Parallel()

		archBoom := errors.New("expired archives query failed")
		type summary struct {
			errIsNil     bool
			archiveCalls int64
			reclaimCalls int64
			events       []string
		}
		var results []summary

		for _, mode := range periodicSweeperStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &periodicSweeperFakeDB{
					expiredArchivesErr: archBoom,
				}
				st, base := mode.make(db)
				svc := newTestPeriodicReclaimService(st)

				err := svc.SweepReclaim(t.Context(), now)
				if err != nil {
					t.Fatalf("SweepReclaim err = %v, want nil (expireArchives error must be logged and isolated)", err)
				}
				if db.archiveListCalls.Load() != 1 || db.reclaimListCalls.Load() != 1 {
					t.Fatalf("archiveListCalls=%d reclaimListCalls=%d, want 1/1",
						db.archiveListCalls.Load(), db.reclaimListCalls.Load())
				}
				wantEvents := []string{
					"list_expired_archives",
					fmt.Sprintf("list_reclaim_candidates:after=:max=%d", reclaimBatch),
				}
				if got := db.eventSnapshot(); !reflect.DeepEqual(got, wantEvents) {
					t.Fatalf("events = %v, want %v", got, wantEvents)
				}
				if mode.batch {
					if base.batchCalls.Load() != 2 || base.rtts.Load() != 2 {
						t.Fatalf("batchCalls=%d rtts=%d, want 2/2", base.batchCalls.Load(), base.rtts.Load())
					}
				} else {
					if base.withScopeCalls.Load() != 2 || base.rtts.Load() != 6 {
						t.Fatalf("withScopeCalls=%d rtts=%d, want 2/6", base.withScopeCalls.Load(), base.rtts.Load())
					}
				}

				results = append(results, summary{
					errIsNil:     err == nil,
					archiveCalls: db.archiveListCalls.Load(),
					reclaimCalls: db.reclaimListCalls.Load(),
					events:       db.eventSnapshot(),
				})
			})
		}

		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("SweepReclaim archive-error isolation parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("ListReclaimCandidatesErrorPropagates", func(t *testing.T) {
		t.Parallel()

		reclaimBoom := errors.New("reclaim candidates query failed")
		var errMsgs []string

		for _, mode := range periodicSweeperStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &periodicSweeperFakeDB{
					reclaimListErr: func(int64, string) error { return reclaimBoom },
				}
				st, _ := mode.make(db)
				svc := newTestPeriodicReclaimService(st)

				err := svc.SweepReclaim(t.Context(), now)
				if !errors.Is(err, reclaimBoom) {
					t.Fatalf("SweepReclaim err = %v, want errors.Is(%v)", err, reclaimBoom)
				}
				if !strings.Contains(err.Error(), "list reclaim candidates:") {
					t.Fatalf("SweepReclaim err = %q, want wrap prefix", err.Error())
				}
				if errors.Is(err, errPeriodicSweeperBatchQueued) {
					t.Fatalf("SweepReclaim leaked capture sentinel")
				}
				errMsgs = append(errMsgs, err.Error())
			})
		}

		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("reclaim error message mismatch: %v", errMsgs)
		}
	})
}

func TestPeriodicSweepersReadBatchTenantDeletionCandidatesAndErrors(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 17, 0, 0, 0, time.UTC)

	t.Run("ContinuesAfterSingleTenantFailure", func(t *testing.T) {
		t.Parallel()

		type summary struct {
			unpurged []string
			deleted  []string
			audited  []string
		}
		var results []summary

		for _, mode := range periodicSweeperStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &periodicSweeperFakeDB{
					tenantsToPurge: []sqlc.Tenant{
						{ID: "tnt_fail", Slug: "fail-co", Name: "Fail Co", Status: domain.TenantDeleting},
						{ID: "tnt_ok", Slug: "ok-co", Name: "OK Co", Status: domain.TenantDeleting},
					},
					unpurgedErrByTen: map[string]error{
						"tnt_fail": errors.New("tenant purge check failed"),
					},
				}
				st, base := mode.make(db)
				svc := newTestPeriodicTenantDeletionService(st, now)

				if err := svc.SweepDeletions(t.Context(), now); err != nil {
					t.Fatalf("SweepDeletions err = %v, want nil (continue on single failure)", err)
				}

				if !reflect.DeepEqual(db.unpurgedCalledTen, []string{"tnt_fail", "tnt_ok"}) {
					t.Fatalf("unpurgedCalledTen = %v, want [tnt_fail tnt_ok]", db.unpurgedCalledTen)
				}
				if !reflect.DeepEqual(db.deletedTenantIDs, []string{"tnt_ok"}) {
					t.Fatalf("deletedTenantIDs = %v, want [tnt_ok]", db.deletedTenantIDs)
				}
				if !reflect.DeepEqual(db.auditTenantIDs, []string{"tnt_ok"}) {
					t.Fatalf("auditTenantIDs = %v, want [tnt_ok]", db.auditTenantIDs)
				}

				if mode.batch {
					if base.batchCalls.Load() != 1 {
						t.Fatalf("batchCalls = %d, want 1", base.batchCalls.Load())
					}
					if !reflect.DeepEqual(base.batchScopes, []store.Scope{{Platform: true, ReadOnly: true}}) {
						t.Fatalf("batchScopes = %+v", base.batchScopes)
					}
				} else {
					if len(base.withScopeScopes) == 0 || base.withScopeScopes[0] != (store.Scope{Platform: true, ReadOnly: true}) {
						t.Fatalf("first withScopeScope = %+v, want Platform+ReadOnly", base.withScopeScopes)
					}
				}

				results = append(results, summary{
					unpurged: db.unpurgedCalledTen,
					deleted:  db.deletedTenantIDs,
					audited:  db.auditTenantIDs,
				})
			})
		}

		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("SweepDeletions parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("ListErrorPropagation", func(t *testing.T) {
		t.Parallel()

		listBoom := errors.New("list tenants to purge failed")
		var errMsgs []string

		for _, mode := range periodicSweeperStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &periodicSweeperFakeDB{tenantsListErr: listBoom}
				st, _ := mode.make(db)
				svc := newTestPeriodicTenantDeletionService(st, now)

				err := svc.SweepDeletions(t.Context(), now)
				if !errors.Is(err, listBoom) {
					t.Fatalf("SweepDeletions err = %v, want errors.Is(%v)", err, listBoom)
				}
				if !strings.Contains(err.Error(), "list tenants to purge:") {
					t.Fatalf("SweepDeletions err = %q, want wrap prefix", err.Error())
				}
				if errors.Is(err, errPeriodicSweeperBatchQueued) {
					t.Fatalf("SweepDeletions leaked capture sentinel")
				}
				if len(db.unpurgedCalledTen) != 0 || len(db.deletedTenantIDs) != 0 {
					t.Fatalf("expected 0 per-tenant purge calls on list error")
				}
				errMsgs = append(errMsgs, err.Error())
			})
		}

		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("SweepDeletions error message mismatch: %v", errMsgs)
		}
	})
}

func BenchmarkPeriodicSweepers(b *testing.B) {
	now := time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC)
	box, err := secret.New(make([]byte, 32))
	if err != nil {
		b.Fatalf("secret.New: %v", err)
	}
	const rttDelay = 5 * time.Millisecond

	type benchRunner struct {
		name        string
		beforeLabel string
		afterLabel  string
		run         func(ctx context.Context, st Store) error
	}

	makeRunners := func(st Store) []benchRunner {
		k8sRunner := newTestPeriodicK8sRunner(b, st, box, now, nil)
		b.Cleanup(k8sRunner.stopAll)
		verifSvc := NewRuntimeVerificationService(st, nil, nil, nil)
		mgSvc := newTestPeriodicModelGatewayService(st, now, periodicSweeperStubSubTransport{})
		reclaimSvc := newTestPeriodicReclaimService(st)
		delSvc := newTestPeriodicTenantDeletionService(st, now)

		return []benchRunner{
			{
				name:        "K8sAPIRunnerSync",
				beforeLabel: "Before_WithScope_3RTTs",
				afterLabel:  "After_WithScopeReadBatch_1RTT",
				run: func(ctx context.Context, _ Store) error {
					return k8sRunner.Sync(ctx)
				},
			},
			{
				name:        "SweepVerifications",
				beforeLabel: "Before_WithScope_3RTTs",
				afterLabel:  "After_WithScopeReadBatch_1RTT",
				run: func(ctx context.Context, _ Store) error {
					return verifSvc.SweepVerifications(ctx, now)
				},
			},
			{
				name:        "SweepSubscriptions",
				beforeLabel: "Before_WithScope_6RTTs",
				afterLabel:  "After_WithScopeReadBatch_2RTTs",
				run: func(ctx context.Context, _ Store) error {
					if err := mgSvc.SweepSubscriptionTokenRefreshes(ctx); err != nil {
						return err
					}
					return mgSvc.SweepSubscriptionQuotaRefreshes(ctx)
				},
			},
			{
				name:        "SweepReclaim",
				beforeLabel: "Before_WithScope_6RTTs",
				afterLabel:  "After_WithScopeReadBatch_2RTTs",
				run: func(ctx context.Context, _ Store) error {
					return reclaimSvc.SweepReclaim(ctx, now)
				},
			},
			{
				name:        "SweepDeletions",
				beforeLabel: "Before_WithScope_3RTTs",
				afterLabel:  "After_WithScopeReadBatch_1RTT",
				run: func(ctx context.Context, _ Store) error {
					return delSvc.SweepDeletions(ctx, now)
				},
			},
			{
				name:        "All5Combined",
				beforeLabel: "Before_WithScope_21RTTs",
				afterLabel:  "After_WithScopeReadBatch_7RTTs",
				run: func(ctx context.Context, _ Store) error {
					if err := k8sRunner.Sync(ctx); err != nil {
						return err
					}
					if err := verifSvc.SweepVerifications(ctx, now); err != nil {
						return err
					}
					if err := mgSvc.SweepSubscriptionTokenRefreshes(ctx); err != nil {
						return err
					}
					if err := mgSvc.SweepSubscriptionQuotaRefreshes(ctx); err != nil {
						return err
					}
					if err := reclaimSvc.SweepReclaim(ctx, now); err != nil {
						return err
					}
					return delSvc.SweepDeletions(ctx, now)
				},
			},
		}
	}

	scenarioNames := []struct {
		idx         int
		name        string
		beforeLabel string
		afterLabel  string
	}{
		{0, "K8sAPIRunnerSync", "Before_WithScope_3RTTs", "After_WithScopeReadBatch_1RTT"},
		{1, "SweepVerifications", "Before_WithScope_3RTTs", "After_WithScopeReadBatch_1RTT"},
		{2, "SweepSubscriptions", "Before_WithScope_6RTTs", "After_WithScopeReadBatch_2RTTs"},
		{3, "SweepReclaim", "Before_WithScope_6RTTs", "After_WithScopeReadBatch_2RTTs"},
		{4, "SweepDeletions", "Before_WithScope_3RTTs", "After_WithScopeReadBatch_1RTT"},
		{5, "All5Combined", "Before_WithScope_21RTTs", "After_WithScopeReadBatch_7RTTs"},
	}

	b.Run("5msRTT", func(b *testing.B) {
		for _, sc := range scenarioNames {
			b.Run(sc.name, func(b *testing.B) {
				b.Run(sc.beforeLabel, func(b *testing.B) {
					db := &periodicSweeperFakeDB{skipHistory: true}
					st := &periodicSweeperFallbackStore{
						periodicSweeperBaseStore: periodicSweeperBaseStore{
							db:          db,
							rttDelay:    rttDelay,
							skipHistory: true,
						},
					}
					runner := makeRunners(st)[sc.idx]
					ctx := context.Background()

					b.ResetTimer()
					for range b.N {
						if err := runner.run(ctx, st); err != nil {
							b.Fatalf("%s: %v", sc.name, err)
						}
					}
					b.StopTimer()
					b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
					b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
					b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
					b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
				})

				b.Run(sc.afterLabel, func(b *testing.B) {
					db := &periodicSweeperFakeDB{skipHistory: true}
					st := &periodicSweeperBatchStore{
						periodicSweeperBaseStore: periodicSweeperBaseStore{
							db:          db,
							rttDelay:    rttDelay,
							skipHistory: true,
						},
					}
					runner := makeRunners(st)[sc.idx]
					ctx := context.Background()

					b.ResetTimer()
					for range b.N {
						if err := runner.run(ctx, st); err != nil {
							b.Fatalf("%s: %v", sc.name, err)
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
	})
}
