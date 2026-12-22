package service

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestRollbackSnapshotRestoredVerifiesAllFourImageFields(t *testing.T) {
	baseTracked := sqlc.RuntimeRolloutInstance{
		PreviousRuntimeVersionID:   pgtype.Text{String: "rtv_old", Valid: true},
		PreviousImage:              "reg.test/custom:rev1@sha256:aaa",
		PreviousCustomImageID:      pgtype.Text{String: "img_1", Valid: true},
		PreviousCustomImageBuildID: pgtype.Text{String: "bld_1", Valid: true},
	}
	baseInst := sqlc.AgentInstance{
		RuntimeVersionID:   "rtv_old",
		Image:              "reg.test/custom:rev1@sha256:aaa",
		CustomImageID:      pgtype.Text{String: "img_1", Valid: true},
		CustomImageBuildID: pgtype.Text{String: "bld_1", Valid: true},
	}

	cases := []struct {
		name   string
		mutate func(*sqlc.AgentInstance)
		want   bool
	}{
		{name: "exact 4-field match with no pending state", mutate: func(*sqlc.AgentInstance) {}, want: true},
		{name: "wrong runtime version", mutate: func(i *sqlc.AgentInstance) { i.RuntimeVersionID = "rtv_new" }, want: false},
		{name: "wrong image ref", mutate: func(i *sqlc.AgentInstance) { i.Image = "reg.test/custom:rev2@sha256:bbb" }, want: false},
		{name: "missing custom image id", mutate: func(i *sqlc.AgentInstance) { i.CustomImageID = pgtype.Text{} }, want: false},
		{name: "replaced pinned custom build id", mutate: func(i *sqlc.AgentInstance) { i.CustomImageBuildID = pgtype.Text{String: "bld_2", Valid: true} }, want: false},
		{name: "still has pending runtime version", mutate: func(i *sqlc.AgentInstance) { i.PendingRuntimeVersionID = pgtype.Text{String: "rtv_old", Valid: true} }, want: false},
		{name: "still has pending image", mutate: func(i *sqlc.AgentInstance) { i.PendingImage = []byte(`{"custom_image_id":"img_1"}`) }, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inst := baseInst
			tc.mutate(&inst)
			if got := rollbackSnapshotRestored(baseTracked, inst); got != tc.want {
				t.Fatalf("rollbackSnapshotRestored = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestForwardRolloutAndApplyPendingMigrationCompatibilityMatrix(t *testing.T) {
	recorded := []domain.T3RecordedMigration{{ID: 1}, {ID: 2}, {ID: 3}}
	if res := domain.EvaluateT3MigrationCompatibility(recorded, []int{1, 2}, "", nil, false, "rtv_target"); res.Compatible || len(res.Unknown) != 1 || res.Unknown[0] != 3 {
		t.Fatalf("omitted migration 3 must fail compatibility: %+v", res)
	}
	if res := domain.EvaluateT3MigrationCompatibility(recorded, nil, "", nil, false, "rtv_target"); res.Compatible {
		t.Fatalf("unknown target migrations must fail closed when instance has recorded migrations: %+v", res)
	}
	if res := domain.EvaluateT3MigrationCompatibility(recorded, []int{1, 2, 3, 4}, "", nil, false, "rtv_target"); !res.Compatible {
		t.Fatalf("superset target migrations must succeed: %+v", res)
	}
	if res := domain.EvaluateT3MigrationCompatibility(nil, []int{1, 2}, "rtv_unverified", []int{1, 2, 3}, true, "rtv_target"); res.Compatible {
		t.Fatalf("unverified newer runtime with extra migration must fail closed: %+v", res)
	}
}

type rolloutStructRow struct {
	vals []any
	err  error
}

func (r rolloutStructRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.vals) {
		return errors.New("column count mismatch")
	}
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(r.vals[i]))
	}
	return nil
}

func rolloutStructValues(v any) []any {
	rv := reflect.ValueOf(v)
	out := make([]any, rv.NumField())
	for i := range rv.NumField() {
		out[i] = rv.Field(i).Interface()
	}
	return out
}

type fakeRollbackReconcileDB struct {
	activeOp         *sqlc.Operation
	latestOp         *sqlc.Operation
	byID             map[string]sqlc.Operation
	updatedState     string
	updatedOpID      string
	updatedReason    string
	updateRollbackCt int
}

func (f *fakeRollbackReconcileDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "UPDATE runtime_rollout_instances") {
		f.updateRollbackCt++
		for _, a := range args {
			switch v := a.(type) {
			case string:
				if v == domain.RuntimeRolloutRollbackStateRollingBack ||
					v == domain.RuntimeRolloutRollbackStateRolledBack ||
					v == domain.RuntimeRolloutRollbackStateFailed ||
					v == domain.RuntimeRolloutRollbackStateSkippedNotApplied ||
					v == domain.RuntimeRolloutRollbackStateSkippedOverridden {
					f.updatedState = v
				} else if v != "tnt_1" && v != "rro_1" && v != "ins_1" {
					f.updatedReason = v
				}
			case pgtype.Text:
				if v.Valid {
					f.updatedOpID = v.String
				}
			}
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return pgconn.CommandTag{}, errors.New("unexpected Exec: " + sql)
}

func (f *fakeRollbackReconcileDB) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query")
}

func (f *fakeRollbackReconcileDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "FROM operations") && strings.Contains(sql, "status IN ('pending', 'running')"):
		if f.activeOp == nil {
			return rolloutStructRow{err: pgx.ErrNoRows}
		}
		return rolloutStructRow{vals: rolloutStructValues(*f.activeOp)}
	case strings.Contains(sql, "FROM operations") && strings.Contains(sql, "ORDER BY created_at DESC"):
		if f.latestOp == nil {
			return rolloutStructRow{err: pgx.ErrNoRows}
		}
		return rolloutStructRow{vals: rolloutStructValues(*f.latestOp)}
	case strings.Contains(sql, "FROM operations") && strings.Contains(sql, "WHERE tenant_id = $1 AND id = $2"):
		id, _ := args[1].(string)
		op, ok := f.byID[id]
		if !ok {
			return rolloutStructRow{err: pgx.ErrNoRows}
		}
		return rolloutStructRow{vals: rolloutStructValues(op)}
	default:
		return rolloutStructRow{err: errors.New("unexpected QueryRow: " + sql)}
	}
}

func TestDeferredRollbackBindsInFlightWakeAndFailsWhenEnsureFails(t *testing.T) {
	svc := &RuntimeRolloutService{}
	baseTR := sqlc.RuntimeRolloutInstance{
		TenantID:                   "tnt_1",
		RolloutID:                  "rro_1",
		InstanceID:                 "ins_1",
		RollbackState:              domain.RuntimeRolloutRollbackStateRollingBack,
		RollbackReason:             "scheduled_on_next_start",
		PreviousRuntimeVersionID:   pgtype.Text{String: "rtv_old", Valid: true},
		PreviousImage:              "reg.test/runtime:v1",
		PreviousCustomImageID:      pgtype.Text{String: "img_1", Valid: true},
		PreviousCustomImageBuildID: pgtype.Text{String: "bld_1", Valid: true},
	}
	appliedInst := sqlc.AgentInstance{
		ID:                 "ins_1",
		TenantID:           "tnt_1",
		State:              string(domain.StateHibernated),
		RuntimeVersionID:   "rtv_old",
		Image:              "reg.test/runtime:v1",
		CustomImageID:      pgtype.Text{String: "img_1", Valid: true},
		CustomImageBuildID: pgtype.Text{String: "bld_1", Valid: true},
	}

	t.Run("ApplyPending committed but wake Ensure still running binds operation and does NOT report rolled_back", func(t *testing.T) {
		db := &fakeRollbackReconcileDB{
			activeOp: &sqlc.Operation{ID: "op_wake_1", TenantID: "tnt_1", InstanceID: "ins_1", Type: lifecycle.OpWake, Status: lifecycle.OpStatusRunning},
		}
		if err := svc.reconcileRollingBackInstance(context.Background(), sqlc.New(db), baseTR, true, appliedInst); err != nil {
			t.Fatalf("reconcileRollingBackInstance: %v", err)
		}
		if db.updatedState != domain.RuntimeRolloutRollbackStateRollingBack || db.updatedOpID != "op_wake_1" {
			t.Fatalf("got state=%q op=%q, want rolling_back bound to op_wake_1", db.updatedState, db.updatedOpID)
		}
	})

	t.Run("bound wake operation failing after ApplyPending transitions rollback to failed", func(t *testing.T) {
		boundTR := baseTR
		boundTR.RollbackOperationID = pgtype.Text{String: "op_wake_1", Valid: true}
		db := &fakeRollbackReconcileDB{
			byID: map[string]sqlc.Operation{
				"op_wake_1": {
					ID:           "op_wake_1",
					TenantID:     "tnt_1",
					InstanceID:   "ins_1",
					Type:         lifecycle.OpWake,
					Status:       lifecycle.OpStatusFailed,
					ErrorMessage: "image pull failed",
				},
			},
		}
		if err := svc.reconcileRollingBackInstance(context.Background(), sqlc.New(db), boundTR, true, appliedInst); err != nil {
			t.Fatalf("reconcileRollingBackInstance: %v", err)
		}
		if db.updatedState != domain.RuntimeRolloutRollbackStateFailed {
			t.Fatalf("got state=%q, want failed", db.updatedState)
		}
	})

	t.Run("unbound deferred rollback detects latest failed wake after ApplyPending and marks failed", func(t *testing.T) {
		db := &fakeRollbackReconcileDB{
			latestOp: &sqlc.Operation{
				ID:           "op_wake_2",
				TenantID:     "tnt_1",
				InstanceID:   "ins_1",
				Type:         lifecycle.OpWake,
				Status:       lifecycle.OpStatusFailed,
				ErrorMessage: "ensure failed",
			},
		}
		if err := svc.reconcileRollingBackInstance(context.Background(), sqlc.New(db), baseTR, true, appliedInst); err != nil {
			t.Fatalf("reconcileRollingBackInstance: %v", err)
		}
		if db.updatedState != domain.RuntimeRolloutRollbackStateFailed || db.updatedOpID != "op_wake_2" {
			t.Fatalf("got state=%q op=%q, want failed bound to op_wake_2", db.updatedState, db.updatedOpID)
		}
	})

	t.Run("unbound wake succeeded with matching claimed SandboxImage transitions rollback to rolled_back", func(t *testing.T) {
		runningInst := appliedInst
		runningInst.State = string(domain.StateRunning)
		runningInst.SandboxImage = pgtype.Text{String: "reg.test/runtime:v1", Valid: true}
		runningInst.SandboxRuntimeVersionID = pgtype.Text{String: "rtv_old", Valid: true}
		db := &fakeRollbackReconcileDB{
			latestOp: &sqlc.Operation{
				ID:         "op_wake_3",
				TenantID:   "tnt_1",
				InstanceID: "ins_1",
				Type:       lifecycle.OpWake,
				Status:     lifecycle.OpStatusSucceeded,
			},
		}
		if err := svc.reconcileRollingBackInstance(context.Background(), sqlc.New(db), baseTR, true, runningInst); err != nil {
			t.Fatalf("reconcileRollingBackInstance: %v", err)
		}
		if db.updatedState != domain.RuntimeRolloutRollbackStateRolledBack {
			t.Fatalf("got state=%q, want rolled_back", db.updatedState)
		}
	})

	t.Run("unbound deferred rollback stays rolling_back when SandboxImage is still stale", func(t *testing.T) {
		staleInst := appliedInst
		staleInst.State = string(domain.StateRunning)
		staleInst.SandboxImage = pgtype.Text{String: "reg.test/runtime:v2_old_paused", Valid: true}
		staleInst.SandboxRuntimeVersionID = pgtype.Text{String: "rtv_new", Valid: true}
		db := &fakeRollbackReconcileDB{
			latestOp: &sqlc.Operation{
				ID:         "op_wake_4",
				TenantID:   "tnt_1",
				InstanceID: "ins_1",
				Type:       lifecycle.OpWake,
				Status:     lifecycle.OpStatusSucceeded,
			},
		}
		if err := svc.reconcileRollingBackInstance(context.Background(), sqlc.New(db), baseTR, true, staleInst); err != nil {
			t.Fatalf("reconcileRollingBackInstance: %v", err)
		}
		if db.updateRollbackCt != 0 {
			t.Fatalf("stale SandboxImage must remain rolling_back without updating row, got state=%q", db.updatedState)
		}
	})

	t.Run("bound wake succeeded with matching SandboxImage transitions rollback to rolled_back", func(t *testing.T) {
		boundTR := baseTR
		boundTR.RollbackOperationID = pgtype.Text{String: "op_wake_5", Valid: true}
		runningInst := appliedInst
		runningInst.State = string(domain.StateRunning)
		runningInst.SandboxImage = pgtype.Text{String: "reg.test/runtime:v1", Valid: true}
		runningInst.SandboxRuntimeVersionID = pgtype.Text{String: "rtv_old", Valid: true}
		db := &fakeRollbackReconcileDB{
			byID: map[string]sqlc.Operation{
				"op_wake_5": {
					ID:         "op_wake_5",
					TenantID:   "tnt_1",
					InstanceID: "ins_1",
					Type:       lifecycle.OpWake,
					Status:     lifecycle.OpStatusSucceeded,
				},
			},
		}
		if err := svc.reconcileRollingBackInstance(context.Background(), sqlc.New(db), boundTR, true, runningInst); err != nil {
			t.Fatalf("reconcileRollingBackInstance: %v", err)
		}
		if db.updatedState != domain.RuntimeRolloutRollbackStateRolledBack {
			t.Fatalf("got state=%q, want rolled_back", db.updatedState)
		}
	})

	t.Run("bound wake succeeded with stale SandboxImage transitions rollback to failed", func(t *testing.T) {
		boundTR := baseTR
		boundTR.RollbackOperationID = pgtype.Text{String: "op_wake_6", Valid: true}
		staleInst := appliedInst
		staleInst.State = string(domain.StateRunning)
		staleInst.SandboxImage = pgtype.Text{String: "reg.test/runtime:v2_old_paused", Valid: true}
		staleInst.SandboxRuntimeVersionID = pgtype.Text{String: "rtv_new", Valid: true}
		db := &fakeRollbackReconcileDB{
			byID: map[string]sqlc.Operation{
				"op_wake_6": {
					ID:         "op_wake_6",
					TenantID:   "tnt_1",
					InstanceID: "ins_1",
					Type:       lifecycle.OpWake,
					Status:     lifecycle.OpStatusSucceeded,
				},
			},
		}
		if err := svc.reconcileRollingBackInstance(context.Background(), sqlc.New(db), boundTR, true, staleInst); err != nil {
			t.Fatalf("reconcileRollingBackInstance: %v", err)
		}
		if db.updatedState != domain.RuntimeRolloutRollbackStateFailed || db.updatedReason != "rollback_image_not_restored" {
			t.Fatalf("got state=%q reason=%q, want failed/rollback_image_not_restored", db.updatedState, db.updatedReason)
		}
	})
}
