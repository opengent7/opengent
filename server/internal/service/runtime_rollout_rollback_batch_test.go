package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type rollbackBatchOpKey struct {
	tenantID string
	opID     string
}

type rollbackBatchQueryCall struct {
	tenantID string
	ids      []string
}

type fakeRollbackFinalizeStore struct {
	db          *fakeRollbackFinalizeDB
	scopes      []store.Scope
	scopeCalled int
}

func (s *fakeRollbackFinalizeStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fakeRollbackFinalizeStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.scopeCalled++
	s.scopes = append(s.scopes, scope)
	return fn(sqlc.New(s.db))
}

func (s *fakeRollbackFinalizeStore) WithScopeTx(_ context.Context, _ store.Scope, _ func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return errors.New("unexpected WithScopeTx")
}

func (s *fakeRollbackFinalizeStore) Queries() *sqlc.Queries {
	return sqlc.New(s.db)
}

type fakeRollbackFinalizeDB struct {
	rollout      *sqlc.RuntimeRollout
	rows         []sqlc.RuntimeRolloutInstance
	opStatuses   map[rollbackBatchOpKey]string
	dbLatency    time.Duration
	lockErr      error
	listRowsErr  error
	batchErr     func(callIdx int, tenantID string, ids []string) error
	batchRowsErr error
	updateErr    error

	queryOrder       []string
	batchCalls       []rollbackBatchQueryCall
	getOpCalls       atomic.Int64
	batchQueryCount  atomic.Int64
	totalQueryCount  atomic.Int64
	colsScanned      atomic.Int64
	updatedStatus    string
	updatedSummary   RuntimeRolloutRollbackSummary
	updateCallCount  int
	auditCallCount   int
	auditAction      string
	auditResourceID  string
	recordQueryOrder bool
}

func (f *fakeRollbackFinalizeDB) sleepDB(ctx context.Context) error {
	if f.dbLatency <= 0 {
		return nil
	}
	t := time.NewTimer(f.dbLatency)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (f *fakeRollbackFinalizeDB) recordOp(name string) {
	if f.recordQueryOrder {
		f.queryOrder = append(f.queryOrder, name)
	}
}

func (f *fakeRollbackFinalizeDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := f.sleepDB(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	f.totalQueryCount.Add(1)
	if strings.HasPrefix(sql, "-- name: InsertAuditLog ") {
		f.recordOp("InsertAuditLog")
		f.auditCallCount++
		if len(args) >= 10 {
			if action, ok := args[7].(string); ok {
				f.auditAction = action
			}
			if resID, ok := args[9].(pgtype.Text); ok && resID.Valid {
				f.auditResourceID = resID.String
			} else if resID, ok := args[9].(string); ok {
				f.auditResourceID = resID
			}
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	return pgconn.CommandTag{}, errors.New("unexpected Exec: " + sql)
}

func (f *fakeRollbackFinalizeDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := f.sleepDB(ctx); err != nil {
		return nil, err
	}
	f.totalQueryCount.Add(1)
	switch {
	case strings.HasPrefix(sql, "-- name: ListRuntimeRolloutInstancesForRollout "):
		f.recordOp("ListRuntimeRolloutInstancesForRollout")
		if f.listRowsErr != nil {
			return nil, f.listRowsErr
		}
		return &rolloutInstanceRows{rows: f.rows, idx: -1}, nil

	case strings.HasPrefix(sql, "-- name: ListOperationStatusesByIDs "):
		f.recordOp("ListOperationStatusesByIDs")
		callIdx := int(f.batchQueryCount.Add(1)) - 1
		tenantID := args[0].(string)
		ids := slices.Clone(args[1].([]string))
		f.batchCalls = append(f.batchCalls, rollbackBatchQueryCall{tenantID: tenantID, ids: ids})
		if f.batchErr != nil {
			if err := f.batchErr(callIdx, tenantID, ids); err != nil {
				return nil, err
			}
		}
		out := make([]sqlc.ListOperationStatusesByIDsRow, 0, len(ids))
		for _, id := range ids {
			if st, ok := f.opStatuses[rollbackBatchOpKey{tenantID: tenantID, opID: id}]; ok {
				out = append(out, sqlc.ListOperationStatusesByIDsRow{ID: id, Status: st})
			}
		}
		f.colsScanned.Add(int64(len(out) * 2))
		return &opStatusRows{rows: out, idx: -1, err: f.batchRowsErr}, nil

	default:
		return nil, errors.New("unexpected Query: " + sql)
	}
}

func (f *fakeRollbackFinalizeDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := f.sleepDB(ctx); err != nil {
		return rolloutStructRow{err: err}
	}
	f.totalQueryCount.Add(1)
	switch {
	case strings.HasPrefix(sql, "-- name: LockRuntimeRollout "):
		f.recordOp("LockRuntimeRollout")
		if !strings.Contains(sql, "FOR UPDATE") {
			return rolloutStructRow{err: errors.New("LockRuntimeRollout missing FOR UPDATE")}
		}
		if f.lockErr != nil {
			return rolloutStructRow{err: f.lockErr}
		}
		if f.rollout == nil {
			return rolloutStructRow{err: pgx.ErrNoRows}
		}
		return rolloutStructRow{vals: rolloutStructValues(*f.rollout)}

	case strings.HasPrefix(sql, "-- name: GetOperation "):
		f.recordOp("GetOperation")
		f.getOpCalls.Add(1)
		tenantID := args[0].(string)
		opID := args[1].(string)
		st, ok := f.opStatuses[rollbackBatchOpKey{tenantID: tenantID, opID: opID}]
		if !ok {
			return rolloutStructRow{err: pgx.ErrNoRows}
		}
		op := sqlc.Operation{ID: opID, TenantID: tenantID, Status: st}
		vals := rolloutStructValues(op)
		f.colsScanned.Add(int64(len(vals)))
		return rolloutStructRow{vals: vals}

	case strings.HasPrefix(sql, "-- name: UpdateRuntimeRolloutRollbackProgress "):
		f.recordOp("UpdateRuntimeRolloutRollbackProgress")
		if f.updateErr != nil {
			return rolloutStructRow{err: f.updateErr}
		}
		f.updateCallCount++
		f.updatedStatus = args[0].(string)
		if raw, ok := args[1].([]byte); ok && len(raw) > 0 {
			if err := json.Unmarshal(raw, &f.updatedSummary); err != nil {
				return rolloutStructRow{err: err}
			}
		}
		updated := *f.rollout
		updated.RollbackStatus = f.updatedStatus
		return rolloutStructRow{vals: rolloutStructValues(updated)}

	default:
		return rolloutStructRow{err: errors.New("unexpected QueryRow: " + sql)}
	}
}

type rolloutInstanceRows struct {
	rows []sqlc.RuntimeRolloutInstance
	idx  int
}

func (*rolloutInstanceRows) Close()                                       {}
func (*rolloutInstanceRows) Err() error                                   { return nil }
func (*rolloutInstanceRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*rolloutInstanceRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*rolloutInstanceRows) RawValues() [][]byte                          { return nil }
func (*rolloutInstanceRows) Conn() *pgx.Conn                              { return nil }
func (*rolloutInstanceRows) TypeMap() *pgtype.Map                         { return nil }
func (r *rolloutInstanceRows) Next() bool                                 { r.idx++; return r.idx < len(r.rows) }
func (r *rolloutInstanceRows) Values() ([]any, error)                     { return nil, nil }
func (r *rolloutInstanceRows) Scan(dest ...any) error {
	return rolloutStructRow{vals: rolloutStructValues(r.rows[r.idx])}.Scan(dest...)
}

type opStatusRows struct {
	rows []sqlc.ListOperationStatusesByIDsRow
	idx  int
	err  error
}

func (*opStatusRows) Close()                                       {}
func (r *opStatusRows) Err() error                                 { return r.err }
func (*opStatusRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*opStatusRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*opStatusRows) RawValues() [][]byte                          { return nil }
func (*opStatusRows) Conn() *pgx.Conn                              { return nil }
func (*opStatusRows) TypeMap() *pgtype.Map                         { return nil }
func (r *opStatusRows) Next() bool                                 { r.idx++; return r.idx < len(r.rows) }
func (r *opStatusRows) Values() ([]any, error)                     { return nil, nil }
func (r *opStatusRows) Scan(dest ...any) error {
	row := r.rows[r.idx]
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.Status
	return nil
}

func newTestRollbackService(db *fakeRollbackFinalizeDB) (*RuntimeRolloutService, *fakeRollbackFinalizeStore) {
	st := &fakeRollbackFinalizeStore{db: db}
	svc := &RuntimeRolloutService{
		store: st,
		audit: audit.NewRecorder(clock.Real{}),
	}
	return svc, st
}

func baseRollingBackRollout() *sqlc.RuntimeRollout {
	return &sqlc.RuntimeRollout{
		ID:               "rro_1",
		RuntimeVersionID: "rtv_2",
		Status:           "cancelled",
		RollbackStatus:   domain.RuntimeRolloutRollbackRollingBack,
	}
}

func TestFinalizeRollbackProgressZeroInstances(t *testing.T) {
	db := &fakeRollbackFinalizeDB{
		rollout:          baseRollingBackRollout(),
		recordQueryOrder: true,
	}
	svc, st := newTestRollbackService(db)

	if err := svc.finalizeRollbackProgress(t.Context(), "rro_1"); err != nil {
		t.Fatalf("finalizeRollbackProgress failed: %v", err)
	}
	if len(st.scopes) != 1 || !st.scopes[0].Platform {
		t.Fatalf("expected Platform scope, got %+v", st.scopes)
	}
	if db.batchQueryCount.Load() != 0 || db.getOpCalls.Load() != 0 {
		t.Fatalf("expected 0 op status queries, got batch=%d getOp=%d", db.batchQueryCount.Load(), db.getOpCalls.Load())
	}
	if db.updatedStatus != domain.RuntimeRolloutRollbackRolledBack {
		t.Fatalf("updatedStatus = %q, want %q", db.updatedStatus, domain.RuntimeRolloutRollbackRolledBack)
	}
	if db.auditCallCount != 1 || db.auditAction != "completeRuntimeRolloutRollback" {
		t.Fatalf("expected completeRuntimeRolloutRollback audit, got count=%d action=%q", db.auditCallCount, db.auditAction)
	}
	wantOrder := []string{
		"LockRuntimeRollout",
		"ListRuntimeRolloutInstancesForRollout",
		"UpdateRuntimeRolloutRollbackProgress",
		"InsertAuditLog",
	}
	if !slices.Equal(db.queryOrder, wantOrder) {
		t.Fatalf("queryOrder = %v, want %v", db.queryOrder, wantOrder)
	}
}

func TestFinalizeRollbackProgressSingleTenant100Instances(t *testing.T) {
	buildFixture := func(activeIdx int) *fakeRollbackFinalizeDB {
		rows := make([]sqlc.RuntimeRolloutInstance, 100)
		ops := make(map[rollbackBatchOpKey]string, 100)
		for i := range 100 {
			opID := fmt.Sprintf("op_%03d", i)
			rows[i] = sqlc.RuntimeRolloutInstance{
				TenantID:      "tnt_1",
				RolloutID:     "rro_1",
				InstanceID:    fmt.Sprintf("ins_%03d", i),
				Status:        "upgrading",
				OperationID:   text(opID),
				RollbackState: domain.RuntimeRolloutRollbackStateSkippedNotApplied,
			}
			status := lifecycle.OpStatusSucceeded
			if i == activeIdx {
				status = lifecycle.OpStatusRunning
			}
			ops[rollbackBatchOpKey{tenantID: "tnt_1", opID: opID}] = status
		}
		return &fakeRollbackFinalizeDB{
			rollout:          baseRollingBackRollout(),
			rows:             rows,
			opStatuses:       ops,
			recordQueryOrder: true,
		}
	}

	t.Run("one_active_keeps_rolling_back_in_single_batch_query", func(t *testing.T) {
		db := buildFixture(77)
		svc, _ := newTestRollbackService(db)
		if err := svc.finalizeRollbackProgress(t.Context(), "rro_1"); err != nil {
			t.Fatalf("finalizeRollbackProgress failed: %v", err)
		}
		if db.batchQueryCount.Load() != 1 {
			t.Fatalf("batchQueryCount = %d, want 1", db.batchQueryCount.Load())
		}
		if db.getOpCalls.Load() != 0 {
			t.Fatalf("getOpCalls = %d, want 0", db.getOpCalls.Load())
		}
		if len(db.batchCalls) != 1 || db.batchCalls[0].tenantID != "tnt_1" || len(db.batchCalls[0].ids) != 100 {
			t.Fatalf("unexpected batchCalls: %+v", db.batchCalls)
		}
		if db.updatedStatus != domain.RuntimeRolloutRollbackRollingBack {
			t.Fatalf("updatedStatus = %q, want %q", db.updatedStatus, domain.RuntimeRolloutRollbackRollingBack)
		}
		if db.auditCallCount != 0 {
			t.Fatalf("auditCallCount = %d, want 0", db.auditCallCount)
		}
		wantOrder := []string{
			"LockRuntimeRollout",
			"ListRuntimeRolloutInstancesForRollout",
			"ListOperationStatusesByIDs",
			"UpdateRuntimeRolloutRollbackProgress",
		}
		if !slices.Equal(db.queryOrder, wantOrder) {
			t.Fatalf("queryOrder = %v, want %v", db.queryOrder, wantOrder)
		}
	})

	t.Run("all_terminal_completes_rollback_in_single_batch_query", func(t *testing.T) {
		db := buildFixture(-1)
		svc, _ := newTestRollbackService(db)
		if err := svc.finalizeRollbackProgress(t.Context(), "rro_1"); err != nil {
			t.Fatalf("finalizeRollbackProgress failed: %v", err)
		}
		if db.batchQueryCount.Load() != 1 || db.getOpCalls.Load() != 0 {
			t.Fatalf("queries batch=%d getOp=%d, want 1 and 0", db.batchQueryCount.Load(), db.getOpCalls.Load())
		}
		if db.updatedStatus != domain.RuntimeRolloutRollbackRolledBack {
			t.Fatalf("updatedStatus = %q, want %q", db.updatedStatus, domain.RuntimeRolloutRollbackRolledBack)
		}
		if db.updatedSummary.SkippedNotApplied != 100 {
			t.Fatalf("updatedSummary = %+v, want SkippedNotApplied=100", db.updatedSummary)
		}
		if db.auditCallCount != 1 {
			t.Fatalf("auditCallCount = %d, want 1", db.auditCallCount)
		}
	})
}

func TestFinalizeRollbackProgressMultiTenantIsolation(t *testing.T) {
	t.Run("same_op_id_across_tenants_never_collides", func(t *testing.T) {
		db := &fakeRollbackFinalizeDB{
			rollout: baseRollingBackRollout(),
			rows: []sqlc.RuntimeRolloutInstance{
				{TenantID: "tnt_a", RolloutID: "rro_1", InstanceID: "ins_1", Status: "upgrading", OperationID: text("op_shared"), RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
				{TenantID: "tnt_b", RolloutID: "rro_1", InstanceID: "ins_2", Status: "upgrading", OperationID: text("op_shared"), RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
				{TenantID: "tnt_c", RolloutID: "rro_1", InstanceID: "ins_3", Status: "upgrading", OperationID: text("op_shared"), RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
			},
			opStatuses: map[rollbackBatchOpKey]string{
				{tenantID: "tnt_a", opID: "op_shared"}: lifecycle.OpStatusSucceeded,
				{tenantID: "tnt_b", opID: "op_shared"}: lifecycle.OpStatusRunning,
			},
		}
		active, err := countActiveRollbackOps(t.Context(), sqlc.New(db), db.rows)
		if err != nil {
			t.Fatalf("countActiveRollbackOps failed: %v", err)
		}
		if active != 1 {
			t.Fatalf("active = %d, want 1 (only tnt_b)", active)
		}
		if len(db.batchCalls) != 3 {
			t.Fatalf("batchCalls len = %d, want 3 (one per tenant)", len(db.batchCalls))
		}
		if db.batchCalls[0].tenantID != "tnt_a" || db.batchCalls[1].tenantID != "tnt_b" || db.batchCalls[2].tenantID != "tnt_c" {
			t.Fatalf("unexpected deterministic tenant order: %+v", db.batchCalls)
		}
	})

	t.Run("other_tenant_running_op_cannot_block_missing_op_in_row_tenant", func(t *testing.T) {
		db := &fakeRollbackFinalizeDB{
			rollout: baseRollingBackRollout(),
			rows: []sqlc.RuntimeRolloutInstance{
				{TenantID: "tnt_a", RolloutID: "rro_1", InstanceID: "ins_1", Status: "upgrading", OperationID: text("op_other_tenant"), RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
			},
			opStatuses: map[rollbackBatchOpKey]string{
				{tenantID: "tnt_b", opID: "op_other_tenant"}: lifecycle.OpStatusRunning,
			},
		}
		svc, _ := newTestRollbackService(db)
		if err := svc.finalizeRollbackProgress(t.Context(), "rro_1"); err != nil {
			t.Fatalf("finalizeRollbackProgress failed: %v", err)
		}
		if db.updatedStatus != domain.RuntimeRolloutRollbackRolledBack {
			t.Fatalf("updatedStatus = %q, want %q (cross-tenant op must not match)", db.updatedStatus, domain.RuntimeRolloutRollbackRolledBack)
		}
	})
}

func TestCountActiveRollbackOpsDuplicateIDsNotUndercounted(t *testing.T) {
	db := &fakeRollbackFinalizeDB{
		opStatuses: map[rollbackBatchOpKey]string{
			{tenantID: "tnt_1", opID: "op_dup"}:  lifecycle.OpStatusRunning,
			{tenantID: "tnt_1", opID: "op_done"}: lifecycle.OpStatusSucceeded,
		},
	}
	rows := []sqlc.RuntimeRolloutInstance{
		{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1", Status: "upgrading", OperationID: text("op_dup"), RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
		{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_2", Status: "upgrading", OperationID: text("op_dup"), RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
		{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_3", Status: "upgrading", OperationID: text("op_done"), RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
		{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_4", Status: "upgrading", OperationID: text("op_dup"), RollbackState: domain.RuntimeRolloutRollbackStateFailed, RollbackReason: "operation_timeout_manual_recovery"},
	}

	active, err := countActiveRollbackOps(t.Context(), sqlc.New(db), rows)
	if err != nil {
		t.Fatalf("countActiveRollbackOps failed: %v", err)
	}
	if active != 2 {
		t.Fatalf("active = %d, want 2 (two non-excluded rows share running op_dup)", active)
	}
	if len(db.batchCalls) != 1 {
		t.Fatalf("batchCalls len = %d, want 1", len(db.batchCalls))
	}
	if !slices.Equal(db.batchCalls[0].ids, []string{"op_dup", "op_done"}) {
		t.Fatalf("sent ids = %v, want deduplicated [op_dup op_done]", db.batchCalls[0].ids)
	}
}

func TestFinalizeRollbackProgressStatusAndExclusionMatrix(t *testing.T) {
	cases := []struct {
		name           string
		row            sqlc.RuntimeRolloutInstance
		opStatus       string
		opExists       bool
		wantQueries    int64
		wantActive     int64
		wantNextStatus string
	}{
		{
			name:           "pending_op_is_active",
			row:            sqlc.RuntimeRolloutInstance{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1", Status: "upgrading", OperationID: text("op_1"), RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
			opStatus:       lifecycle.OpStatusPending,
			opExists:       true,
			wantQueries:    1,
			wantActive:     1,
			wantNextStatus: domain.RuntimeRolloutRollbackRollingBack,
		},
		{
			name:           "running_op_is_active",
			row:            sqlc.RuntimeRolloutInstance{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1", Status: "upgrading", OperationID: text("op_1"), RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
			opStatus:       lifecycle.OpStatusRunning,
			opExists:       true,
			wantQueries:    1,
			wantActive:     1,
			wantNextStatus: domain.RuntimeRolloutRollbackRollingBack,
		},
		{
			name:           "succeeded_op_is_inactive",
			row:            sqlc.RuntimeRolloutInstance{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1", Status: "upgrading", OperationID: text("op_1"), RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
			opStatus:       lifecycle.OpStatusSucceeded,
			opExists:       true,
			wantQueries:    1,
			wantActive:     0,
			wantNextStatus: domain.RuntimeRolloutRollbackRolledBack,
		},
		{
			name:           "failed_op_is_inactive",
			row:            sqlc.RuntimeRolloutInstance{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1", Status: "upgrading", OperationID: text("op_1"), RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
			opStatus:       lifecycle.OpStatusFailed,
			opExists:       true,
			wantQueries:    1,
			wantActive:     0,
			wantNextStatus: domain.RuntimeRolloutRollbackRolledBack,
		},
		{
			name:           "missing_op_skipped_like_err_no_rows",
			row:            sqlc.RuntimeRolloutInstance{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1", Status: "upgrading", OperationID: text("op_missing"), RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
			opExists:       false,
			wantQueries:    1,
			wantActive:     0,
			wantNextStatus: domain.RuntimeRolloutRollbackRolledBack,
		},
		{
			name:           "operation_timeout_manual_recovery_excluded_without_query",
			row:            sqlc.RuntimeRolloutInstance{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1", Status: "upgrading", OperationID: text("op_1"), RollbackState: domain.RuntimeRolloutRollbackStateFailed, RollbackReason: "operation_timeout_manual_recovery"},
			opStatus:       lifecycle.OpStatusRunning,
			opExists:       true,
			wantQueries:    0,
			wantActive:     0,
			wantNextStatus: domain.RuntimeRolloutRollbackRolledBack,
		},
		{
			name:           "failed_with_other_reason_not_excluded",
			row:            sqlc.RuntimeRolloutInstance{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1", Status: "upgrading", OperationID: text("op_1"), RollbackState: domain.RuntimeRolloutRollbackStateFailed, RollbackReason: "rollback_operation_failed"},
			opStatus:       lifecycle.OpStatusRunning,
			opExists:       true,
			wantQueries:    1,
			wantActive:     1,
			wantNextStatus: domain.RuntimeRolloutRollbackRollingBack,
		},
		{
			name:           "timeout_reason_with_non_failed_state_not_excluded",
			row:            sqlc.RuntimeRolloutInstance{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1", Status: "upgrading", OperationID: text("op_1"), RollbackState: domain.RuntimeRolloutRollbackStateRolledBack, RollbackReason: "operation_timeout_manual_recovery"},
			opStatus:       lifecycle.OpStatusRunning,
			opExists:       true,
			wantQueries:    1,
			wantActive:     1,
			wantNextStatus: domain.RuntimeRolloutRollbackRollingBack,
		},
		{
			name:           "non_upgrading_status_skipped_without_query",
			row:            sqlc.RuntimeRolloutInstance{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1", Status: "applied", OperationID: text("op_1"), RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
			opStatus:       lifecycle.OpStatusRunning,
			opExists:       true,
			wantQueries:    0,
			wantActive:     0,
			wantNextStatus: domain.RuntimeRolloutRollbackRolledBack,
		},
		{
			name:           "null_operation_id_skipped_without_query",
			row:            sqlc.RuntimeRolloutInstance{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1", Status: "upgrading", OperationID: pgtype.Text{}, RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
			wantQueries:    0,
			wantActive:     0,
			wantNextStatus: domain.RuntimeRolloutRollbackRolledBack,
		},
		{
			name:           "empty_valid_operation_id_active_blocks_completion",
			row:            sqlc.RuntimeRolloutInstance{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1", Status: "upgrading", OperationID: pgtype.Text{String: "", Valid: true}, RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
			opStatus:       lifecycle.OpStatusRunning,
			opExists:       true,
			wantQueries:    1,
			wantActive:     1,
			wantNextStatus: domain.RuntimeRolloutRollbackRollingBack,
		},
		{
			name:           "empty_valid_operation_id_missing_skipped",
			row:            sqlc.RuntimeRolloutInstance{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1", Status: "upgrading", OperationID: pgtype.Text{String: "", Valid: true}, RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
			opExists:       false,
			wantQueries:    1,
			wantActive:     0,
			wantNextStatus: domain.RuntimeRolloutRollbackRolledBack,
		},
		{
			name:           "whitespace_only_operation_id_active_blocks_completion",
			row:            sqlc.RuntimeRolloutInstance{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1", Status: "upgrading", OperationID: pgtype.Text{String: "   ", Valid: true}, RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
			opStatus:       lifecycle.OpStatusRunning,
			opExists:       true,
			wantQueries:    1,
			wantActive:     1,
			wantNextStatus: domain.RuntimeRolloutRollbackRollingBack,
		},
		{
			name:           "whitespace_only_operation_id_missing_skipped",
			row:            sqlc.RuntimeRolloutInstance{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1", Status: "upgrading", OperationID: pgtype.Text{String: "   ", Valid: true}, RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
			opExists:       false,
			wantQueries:    1,
			wantActive:     0,
			wantNextStatus: domain.RuntimeRolloutRollbackRolledBack,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ops := map[rollbackBatchOpKey]string{}
			if tc.opExists {
				ops[rollbackBatchOpKey{tenantID: tc.row.TenantID, opID: tc.row.OperationID.String}] = tc.opStatus
			}
			db := &fakeRollbackFinalizeDB{
				rollout:    baseRollingBackRollout(),
				rows:       []sqlc.RuntimeRolloutInstance{tc.row},
				opStatuses: ops,
			}
			active, err := countActiveRollbackOps(t.Context(), sqlc.New(db), db.rows)
			if err != nil {
				t.Fatalf("countActiveRollbackOps failed: %v", err)
			}
			if active != tc.wantActive {
				t.Fatalf("active = %d, want %d", active, tc.wantActive)
			}
			if db.batchQueryCount.Load() != tc.wantQueries {
				t.Fatalf("batchQueryCount = %d, want %d", db.batchQueryCount.Load(), tc.wantQueries)
			}

			db2 := &fakeRollbackFinalizeDB{
				rollout:    baseRollingBackRollout(),
				rows:       []sqlc.RuntimeRolloutInstance{tc.row},
				opStatuses: ops,
			}
			svc, _ := newTestRollbackService(db2)
			if err := svc.finalizeRollbackProgress(t.Context(), "rro_1"); err != nil {
				t.Fatalf("finalizeRollbackProgress failed: %v", err)
			}
			if db2.updatedStatus != tc.wantNextStatus {
				t.Fatalf("updatedStatus = %q, want %q", db2.updatedStatus, tc.wantNextStatus)
			}
			if db2.getOpCalls.Load() != 0 {
				t.Fatalf("getOpCalls = %d, want 0", db2.getOpCalls.Load())
			}
		})
	}
}

func TestCountActiveRollbackOpsChunksLargeTenants(t *testing.T) {
	const total = 600
	rows := make([]sqlc.RuntimeRolloutInstance, total)
	ops := make(map[rollbackBatchOpKey]string, total)
	for i := range total {
		opID := fmt.Sprintf("op_%04d", i)
		rows[i] = sqlc.RuntimeRolloutInstance{
			TenantID:      "tnt_big",
			RolloutID:     "rro_1",
			InstanceID:    fmt.Sprintf("ins_%04d", i),
			Status:        "upgrading",
			OperationID:   text(opID),
			RollbackState: domain.RuntimeRolloutRollbackStateRolledBack,
		}
		status := lifecycle.OpStatusSucceeded
		if i == 0 || i == 256 || i == 599 {
			status = lifecycle.OpStatusPending
		}
		ops[rollbackBatchOpKey{tenantID: "tnt_big", opID: opID}] = status
	}

	db := &fakeRollbackFinalizeDB{opStatuses: ops}
	active, err := countActiveRollbackOps(t.Context(), sqlc.New(db), rows)
	if err != nil {
		t.Fatalf("countActiveRollbackOps failed: %v", err)
	}
	if active != 3 {
		t.Fatalf("active = %d, want 3", active)
	}
	if len(db.batchCalls) != 3 {
		t.Fatalf("batchCalls len = %d, want 3", len(db.batchCalls))
	}
	wantSizes := []int{256, 256, 88}
	gotSizes := []int{len(db.batchCalls[0].ids), len(db.batchCalls[1].ids), len(db.batchCalls[2].ids)}
	if !slices.Equal(gotSizes, wantSizes) {
		t.Fatalf("chunk sizes = %v, want %v", gotSizes, wantSizes)
	}
}

func TestFinalizeRollbackProgressEarlyExitsAndErrorPropagation(t *testing.T) {
	t.Run("missing_rollout_is_noop", func(t *testing.T) {
		db := &fakeRollbackFinalizeDB{rollout: nil}
		svc, _ := newTestRollbackService(db)
		if err := svc.finalizeRollbackProgress(t.Context(), "rro_missing"); err != nil {
			t.Fatalf("expected nil, got %v", err)
		}
		if db.updateCallCount != 0 || db.batchQueryCount.Load() != 0 {
			t.Fatalf("expected no further queries, got update=%d batch=%d", db.updateCallCount, db.batchQueryCount.Load())
		}
	})

	t.Run("already_rolled_back_is_noop", func(t *testing.T) {
		r := baseRollingBackRollout()
		r.RollbackStatus = domain.RuntimeRolloutRollbackRolledBack
		db := &fakeRollbackFinalizeDB{rollout: r}
		svc, _ := newTestRollbackService(db)
		if err := svc.finalizeRollbackProgress(t.Context(), r.ID); err != nil {
			t.Fatalf("expected nil, got %v", err)
		}
		if db.updateCallCount != 0 || db.batchQueryCount.Load() != 0 {
			t.Fatalf("expected no further queries, got update=%d batch=%d", db.updateCallCount, db.batchQueryCount.Load())
		}
	})

	t.Run("lock_error_propagates", func(t *testing.T) {
		boom := errors.New("lock timeout")
		db := &fakeRollbackFinalizeDB{rollout: baseRollingBackRollout(), lockErr: boom}
		svc, _ := newTestRollbackService(db)
		if err := svc.finalizeRollbackProgress(t.Context(), "rro_1"); !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
	})

	t.Run("list_rows_error_propagates", func(t *testing.T) {
		boom := errors.New("list rows failed")
		db := &fakeRollbackFinalizeDB{rollout: baseRollingBackRollout(), listRowsErr: boom}
		svc, _ := newTestRollbackService(db)
		if err := svc.finalizeRollbackProgress(t.Context(), "rro_1"); !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
	})

	t.Run("batch_query_error_propagates_and_aborts_update", func(t *testing.T) {
		boom := errors.New("connection reset")
		db := &fakeRollbackFinalizeDB{
			rollout: baseRollingBackRollout(),
			rows: []sqlc.RuntimeRolloutInstance{
				{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1", Status: "upgrading", OperationID: text("op_1"), RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
				{TenantID: "tnt_2", RolloutID: "rro_1", InstanceID: "ins_2", Status: "upgrading", OperationID: text("op_2"), RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
			},
			opStatuses: map[rollbackBatchOpKey]string{
				{tenantID: "tnt_1", opID: "op_1"}: lifecycle.OpStatusSucceeded,
			},
			batchErr: func(callIdx int, tenantID string, _ []string) error {
				if callIdx == 1 && tenantID == "tnt_2" {
					return boom
				}
				return nil
			},
		}
		svc, _ := newTestRollbackService(db)
		if err := svc.finalizeRollbackProgress(t.Context(), "rro_1"); !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if db.updateCallCount != 0 || db.auditCallCount != 0 {
			t.Fatalf("expected abort before update/audit, got update=%d audit=%d", db.updateCallCount, db.auditCallCount)
		}
	})

	t.Run("batch_rows_iter_error_propagates", func(t *testing.T) {
		boom := errors.New("stream interrupted")
		db := &fakeRollbackFinalizeDB{
			rollout: baseRollingBackRollout(),
			rows: []sqlc.RuntimeRolloutInstance{
				{TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1", Status: "upgrading", OperationID: text("op_1"), RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
			},
			opStatuses:   map[rollbackBatchOpKey]string{{tenantID: "tnt_1", opID: "op_1"}: lifecycle.OpStatusSucceeded},
			batchRowsErr: boom,
		}
		svc, _ := newTestRollbackService(db)
		if err := svc.finalizeRollbackProgress(t.Context(), "rro_1"); !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if db.updateCallCount != 0 {
			t.Fatalf("expected abort before update, got update=%d", db.updateCallCount)
		}
	})

	t.Run("update_error_propagates_without_audit", func(t *testing.T) {
		boom := errors.New("update failed")
		db := &fakeRollbackFinalizeDB{
			rollout:   baseRollingBackRollout(),
			updateErr: boom,
		}
		svc, _ := newTestRollbackService(db)
		if err := svc.finalizeRollbackProgress(t.Context(), "rro_1"); !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if db.auditCallCount != 0 {
			t.Fatalf("auditCallCount = %d, want 0", db.auditCallCount)
		}
	})
}

func (s *RuntimeRolloutService) legacyFinalizeRollbackProgress(ctx context.Context, rolloutID string) error {
	return s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		r, err := q.LockRuntimeRollout(ctx, rolloutID)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && r.RollbackStatus != domain.RuntimeRolloutRollbackRollingBack) {
			return nil
		}
		if err != nil {
			return err
		}
		rows, err := q.ListRuntimeRolloutInstancesForRollout(ctx, sqlc.ListRuntimeRolloutInstancesForRolloutParams{RolloutID: r.ID})
		if err != nil {
			return err
		}
		var activeRolloutOps int64
		for _, row := range rows {
			if row.Status != "upgrading" || !row.OperationID.Valid {
				continue
			}
			if row.RollbackState == domain.RuntimeRolloutRollbackStateFailed && row.RollbackReason == "operation_timeout_manual_recovery" {
				continue
			}
			op, oerr := q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: row.TenantID, ID: row.OperationID.String})
			if errors.Is(oerr, pgx.ErrNoRows) {
				continue
			}
			if oerr != nil {
				return oerr
			}
			if op.Status == lifecycle.OpStatusPending || op.Status == lifecycle.OpStatusRunning {
				activeRolloutOps++
			}
		}
		summary := summarizeRollback(rows)
		summaryRaw, err := json.Marshal(summary)
		if err != nil {
			return err
		}
		done := rollbackFinished(summary, activeRolloutOps)
		nextStatus := domain.RuntimeRolloutRollbackRollingBack
		if done {
			nextStatus = domain.RuntimeRolloutRollbackRolledBack
		}
		if _, err := q.UpdateRuntimeRolloutRollbackProgress(ctx, sqlc.UpdateRuntimeRolloutRollbackProgressParams{
			ID:              r.ID,
			RollbackStatus:  nextStatus,
			RollbackSummary: summaryRaw,
		}); err != nil {
			return err
		}
		if !done {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			ActorType: audit.ActorSystem, ActorID: "system",
			Action: "completeRuntimeRolloutRollback", ResourceType: "runtime_rollout", ResourceID: r.ID,
			Params: map[string]any{"runtime_version_id": r.RuntimeVersionID, "summary": summary},
		})
	})
}

func BenchmarkFinalizeRollbackProgress100UpgradingInstances(b *testing.B) {
	rows := make([]sqlc.RuntimeRolloutInstance, 100)
	ops := make(map[rollbackBatchOpKey]string, 100)
	for i := range 100 {
		opID := fmt.Sprintf("op_%03d", i)
		rows[i] = sqlc.RuntimeRolloutInstance{
			TenantID:      "tnt_1",
			RolloutID:     "rro_1",
			InstanceID:    fmt.Sprintf("ins_%03d", i),
			Status:        "upgrading",
			OperationID:   text(opID),
			RollbackState: domain.RuntimeRolloutRollbackStateSkippedNotApplied,
		}
		status := lifecycle.OpStatusSucceeded
		if i == 99 {
			status = lifecycle.OpStatusRunning
		}
		ops[rollbackBatchOpKey{tenantID: "tnt_1", opID: opID}] = status
	}

	runBench := func(b *testing.B, latency time.Duration, legacy bool) {
		db := &fakeRollbackFinalizeDB{
			rollout:    baseRollingBackRollout(),
			rows:       rows,
			opStatuses: ops,
			dbLatency:  latency,
		}
		svc, _ := newTestRollbackService(db)
		ctx := b.Context()
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			db.batchCalls = db.batchCalls[:0]
			var err error
			if legacy {
				err = svc.legacyFinalizeRollbackProgress(ctx, "rro_1")
			} else {
				err = svc.finalizeRollbackProgress(ctx, "rro_1")
			}
			if err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		n := float64(b.N)
		opQueries := float64(db.batchQueryCount.Load()+db.getOpCalls.Load()) / n
		totalQueries := float64(db.totalQueryCount.Load()) / n
		colsScanned := float64(db.colsScanned.Load()) / n
		b.ReportMetric(opQueries, "op_queries/op")
		b.ReportMetric(totalQueries, "sql_queries/op")
		b.ReportMetric(colsScanned, "op_cols_scanned/op")
	}

	b.Run("in_memory/before_n_plus_1_get_operation", func(b *testing.B) {
		runBench(b, 0, true)
	})
	b.Run("in_memory/after_batch_list_operation_statuses", func(b *testing.B) {
		runBench(b, 0, false)
	})
	b.Run("rtt_200us/before_n_plus_1_get_operation", func(b *testing.B) {
		runBench(b, 200*time.Microsecond, true)
	})
	b.Run("rtt_200us/after_batch_list_operation_statuses", func(b *testing.B) {
		runBench(b, 200*time.Microsecond, false)
	})
}
