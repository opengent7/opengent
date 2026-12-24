package service

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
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
		{name: "partial sandbox claim", mutate: func(i *sqlc.AgentInstance) { i.SandboxRuntimeVersionID = text("rtv_old") }},
		{name: "stale sandbox digest", mutate: func(i *sqlc.AgentInstance) { i.SandboxImage = text("old"); i.SandboxRuntimeVersionID = text("rtv_old") }},
		{name: "replaced generation", mutate: func(i *sqlc.AgentInstance) { i.RuntimeVersionMutationSeq++ }},
		{name: "different rollout", mutate: func(i *sqlc.AgentInstance) { i.LastRuntimeRolloutID = "rro_2" }},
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
	auditCount       int
	auditParams      map[string]string
}

func (f *fakeRollbackReconcileDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.HasPrefix(sql, "-- name: InsertAuditLog ") && slices.Contains(args, any("reconcileRuntimeRolloutInstance")) {
		f.auditCount++
		for _, arg := range args {
			if digest, ok := arg.([]byte); ok {
				if err := json.Unmarshal(digest, &f.auditParams); err != nil {
					return pgconn.CommandTag{}, err
				}
			}
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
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
	case strings.Contains(sql, "GetAppliedRolloutOperation"), strings.Contains(sql, "GetRolloutRecoveryOperation"), strings.Contains(sql, "GetLegacyRolloutOperationBeforeSnapshot"):
		return rolloutStructRow{err: pgx.ErrNoRows}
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

func TestRolloutEnsureOperationEvidence(t *testing.T) {
	registered := pgtype.Timestamptz{Time: time.Unix(1000, 0), Valid: true}
	tr := sqlc.RuntimeRolloutInstance{
		TenantID: "tenant", InstanceID: "instance", RolloutID: "plan", AppliedMutationSeq: 3, CreatedAt: registered,
	}
	current := sqlc.Operation{
		TenantID: tr.TenantID, InstanceID: tr.InstanceID, Type: lifecycle.OpStart, CreatedAt: registered,
		AppliedRolloutID: text(tr.RolloutID), AppliedRolloutSeq: pgtype.Int8{Int64: tr.AppliedMutationSeq, Valid: true},
	}
	for _, tc := range []struct {
		name   string
		change func(*sqlc.Operation)
		want   bool
	}{
		{"bound", func(*sqlc.Operation) {}, true},
		{"legacy", func(op *sqlc.Operation) { op.AppliedRolloutID, op.AppliedRolloutSeq = pgtype.Text{}, pgtype.Int8{} }, true},
		{"other tenant", func(op *sqlc.Operation) { op.TenantID = "other" }, false},
		{"other instance", func(op *sqlc.Operation) { op.InstanceID = "other" }, false},
		{"before registration", func(op *sqlc.Operation) { op.CreatedAt.Time = op.CreatedAt.Time.Add(-time.Second) }, false},
		{"other plan", func(op *sqlc.Operation) { op.AppliedRolloutID = text("other") }, false},
		{"other generation", func(op *sqlc.Operation) { op.AppliedRolloutSeq.Int64++ }, false},
		{"missing plan", func(op *sqlc.Operation) { op.AppliedRolloutID = pgtype.Text{} }, false},
		{"missing generation", func(op *sqlc.Operation) { op.AppliedRolloutSeq = pgtype.Int8{} }, false},
		{"snapshot", func(op *sqlc.Operation) { op.Type = lifecycle.OpSnapshot }, false},
		{"stop", func(op *sqlc.Operation) { op.Type = lifecycle.OpStop }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := current
			tc.change(&op)
			if got := rolloutEnsureOperation(op, tr); got != tc.want {
				t.Fatalf("accepted = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestDeferredRollbackBindsInFlightWakeAndFailsWhenEnsureFails(t *testing.T) {
	svc := &RuntimeRolloutService{audit: audit.NewRecorder(clock.Real{})}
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
		ID:                   "ins_1",
		TenantID:             "tnt_1",
		State:                string(domain.StateHibernated),
		RuntimeVersionID:     "rtv_old",
		Image:                "reg.test/runtime:v1",
		LastRuntimeRolloutID: "rro_1",
		CustomImageID:        pgtype.Text{String: "img_1", Valid: true},
		CustomImageBuildID:   pgtype.Text{String: "bld_1", Valid: true},
	}

	t.Run("ApplyPending committed but wake Ensure still running binds operation and does NOT report rolled_back", func(t *testing.T) {
		db := &fakeRollbackReconcileDB{
			activeOp: &sqlc.Operation{ID: "op_wake_1", TenantID: "tnt_1", InstanceID: "ins_1", Type: lifecycle.OpWake, Status: lifecycle.OpStatusRunning},
		}
		if err := svc.reconcileRollingBackInstance(context.Background(), sqlc.New(db), baseTR, true, appliedInst, false); err != nil {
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
		if err := svc.reconcileRollingBackInstance(context.Background(), sqlc.New(db), boundTR, true, appliedInst, false); err != nil {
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
		if err := svc.reconcileRollingBackInstance(context.Background(), sqlc.New(db), baseTR, true, appliedInst, false); err != nil {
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
		if err := svc.reconcileRollingBackInstance(context.Background(), sqlc.New(db), baseTR, true, runningInst, false); err != nil {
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
		if err := svc.reconcileRollingBackInstance(context.Background(), sqlc.New(db), baseTR, true, staleInst, false); err != nil {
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
		if err := svc.reconcileRollingBackInstance(context.Background(), sqlc.New(db), boundTR, true, runningInst, false); err != nil {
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
		if err := svc.reconcileRollingBackInstance(context.Background(), sqlc.New(db), boundTR, true, staleInst, false); err != nil {
			t.Fatalf("reconcileRollingBackInstance: %v", err)
		}
		if db.updatedState != domain.RuntimeRolloutRollbackStateFailed || db.updatedReason != "rollback_image_not_restored" {
			t.Fatalf("got state=%q reason=%q, want failed/rollback_image_not_restored", db.updatedState, db.updatedReason)
		}
	})
}

func TestRollbackDeadlineCannotSynthesizeSuccess(t *testing.T) {
	tr := sqlc.RuntimeRolloutInstance{
		TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1", RollbackReason: "scheduled_on_next_start",
		PreviousRuntimeVersionID: text("rtv_old"), PreviousImage: "image_old", AppliedMutationSeq: 5,
	}
	inst := sqlc.AgentInstance{
		TenantID: tr.TenantID, ID: tr.InstanceID, State: string(domain.StateRunning),
		RuntimeVersionID: "rtv_old", Image: tr.PreviousImage, LastRuntimeRolloutID: tr.RolloutID,
		SandboxRuntimeVersionID: tr.PreviousRuntimeVersionID, SandboxImage: text(tr.PreviousImage), RuntimeVersionMutationSeq: 5,
	}
	for _, tc := range []struct {
		name, status, want            string
		bound, stale, crossGeneration bool
	}{
		{name: "missing operation", want: "failed"},
		{name: "unbound failed wake", status: lifecycle.OpStatusFailed, want: "failed"},
		{name: "unbound stale sandbox", status: lifecycle.OpStatusSucceeded, stale: true, want: "failed"},
		{name: "unbound current wake", status: lifecycle.OpStatusSucceeded, want: "rolled_back"},
		{name: "in flight wake", status: lifecycle.OpStatusRunning, bound: true, want: "failed"},
		{name: "failed wake", status: lifecycle.OpStatusFailed, bound: true, want: "failed"},
		{name: "stale operation", status: lifecycle.OpStatusSucceeded, bound: true, crossGeneration: true, want: "failed"},
		{name: "current wake", status: lifecycle.OpStatusSucceeded, bound: true, want: "rolled_back"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row, current := tr, inst
			db := &fakeRollbackReconcileDB{}
			op := sqlc.Operation{ID: "op_1", InstanceID: current.ID, TenantID: current.TenantID, Type: lifecycle.OpWake, Status: tc.status}
			if tc.bound {
				row.RollbackOperationID = text(op.ID)
				current.LastEnsureOpID = text(op.ID)
				db.byID = map[string]sqlc.Operation{op.ID: op}
			} else if tc.status != "" {
				db.latestOp = &op
			}
			if tc.stale {
				current.SandboxImage = text("newer_image")
			}
			if tc.crossGeneration {
				current.LastEnsureOpID = text("op_2")
			}
			svc := &RuntimeRolloutService{audit: audit.NewRecorder(clock.Real{})}
			if err := svc.reconcileRollingBackInstance(t.Context(), sqlc.New(db), row, true, current, true); err != nil {
				t.Fatal(err)
			}
			if db.updatedState != tc.want || (tc.bound && db.updatedOpID != op.ID) {
				t.Fatalf("state=%s op=%s reason=%s", db.updatedState, db.updatedOpID, db.updatedReason)
			}
			if db.auditCount != 1 || db.updateRollbackCt != 1 {
				t.Fatalf("updates=%d audits=%d, want one of each", db.updateRollbackCt, db.auditCount)
			}
		})
	}
}

func TestRollbackAuditEvidence(t *testing.T) {
	svc := &RuntimeRolloutService{audit: audit.NewRecorder(clock.Real{})}
	for _, tc := range []struct {
		name                          string
		active, latest                *sqlc.Operation
		pending                       bool
		wantOp, wantReason, wantBound string
	}{
		{name: "missing operation", wantReason: "rollback_operation_missing"},
		{name: "pending next start", pending: true, wantReason: "rollback_wait_timeout_manual_recovery"},
		{name: "member stop", active: &sqlc.Operation{ID: "op_stop", Type: lifecycle.OpStop, Status: lifecycle.OpStatusRunning}, wantOp: "op_stop", wantReason: "rollback_wait_timeout_manual_recovery"},
		{name: "past stop", latest: &sqlc.Operation{ID: "op_old_stop", Type: lifecycle.OpStop, Status: lifecycle.OpStatusSucceeded}, wantReason: "rollback_wait_timeout_manual_recovery"},
		{name: "failed wake", latest: &sqlc.Operation{ID: "op_wake", Type: lifecycle.OpWake, Status: lifecycle.OpStatusFailed, ErrorCode: "unexpected diagnostic"}, wantOp: "op_wake", wantBound: "op_wake", wantReason: "rollback_operation_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := sqlc.RuntimeRolloutInstance{
				TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1", OperationID: text("op_old"),
				RollbackState: domain.RuntimeRolloutRollbackStateRollingBack, RollbackReason: "scheduled_on_next_start", PreviousRuntimeVersionID: text("rtv_old"),
			}
			inst := sqlc.AgentInstance{ID: tr.InstanceID, TenantID: tr.TenantID, State: string(domain.StateHibernated), LastRuntimeRolloutID: tr.RolloutID}
			if tc.pending {
				inst.PendingRuntimeVersionID = tr.PreviousRuntimeVersionID
			}
			for _, op := range []*sqlc.Operation{tc.active, tc.latest} {
				if op != nil {
					op.TenantID, op.InstanceID = tr.TenantID, tr.InstanceID
				}
			}
			db := &fakeRollbackReconcileDB{activeOp: tc.active, latestOp: tc.latest}
			if err := svc.reconcileRollingBackInstance(t.Context(), sqlc.New(db), tr, true, inst, true); err != nil {
				t.Fatal(err)
			}
			if db.auditCount != 1 || db.auditParams["operation_id"] != tc.wantOp || db.auditParams["reason"] != tc.wantReason {
				t.Fatalf("wrong rollback evidence: %v", db.auditParams)
			}
			if db.updatedOpID != tc.wantBound {
				t.Fatalf("bound rollback operation %q, want %q", db.updatedOpID, tc.wantBound)
			}
		})
	}
}

func TestRollbackAuditReason(t *testing.T) {
	for _, tc := range []struct{ from, reason, want string }{
		{"", "", "rollback_requested"},
		{"pending", "", "rollback_progress"},
		{"pending", "sandbox_rebuild_required", "sandbox_rebuild_required"},
		{"pending", "unknown_t3_migrations:[1 2]", "unknown_t3_migrations"},
		{"rolling_back", "unexpected diagnostic", "rollback_operation_failed"},
		{"rolling_back", "active_operation:unexpected diagnostic", "rollback_operation_failed"},
	} {
		if got := rollbackAuditReason(tc.from, tc.reason); got != tc.want {
			t.Errorf("rollback audit reason %q, want %q", got, tc.want)
		}
	}
}

func TestDeferredRollbackPreparationEvidence(t *testing.T) {
	svc := &RuntimeRolloutService{audit: audit.NewRecorder(clock.Real{})}
	now := time.Now().UTC()
	old := ts(now.Add(-2 * time.Hour))
	tr := sqlc.RuntimeRolloutInstance{
		TenantID: "tnt_1", InstanceID: "ins_1", RolloutID: "rro_1", CreatedAt: old, UpdatedAt: ts(now.Add(-time.Hour)),
		RollbackState: domain.RuntimeRolloutRollbackStateRollingBack, RollbackReason: "scheduled_on_next_start",
	}
	inst := sqlc.AgentInstance{
		TenantID: tr.TenantID, ID: tr.InstanceID, State: string(domain.StateFailed), StateChangedAt: ts(now),
		StatusReason: lifecycle.ReasonNodeUnavailable, LastEnsureOpID: text("op_old"), LastRuntimeRolloutID: tr.RolloutID,
	}
	prior := sqlc.Operation{ID: "op_old", TenantID: tr.TenantID, InstanceID: tr.InstanceID, Type: lifecycle.OpStart, Status: lifecycle.OpStatusSucceeded, CreatedAt: old}
	for _, tc := range []struct {
		name   string
		change func(*sqlc.Operation)
		match  bool
	}{
		{"retry", func(o *sqlc.Operation) { o.Type = lifecycle.OpRetry }, true},
		{"wake", func(o *sqlc.Operation) { o.Type = lifecycle.OpWake }, true},
		{"past retry", func(o *sqlc.Operation) { o.CreatedAt = old }, false},
		{"stop", func(o *sqlc.Operation) { o.Type = lifecycle.OpStop }, false},
		{"other instance", func(o *sqlc.Operation) { o.InstanceID = "ins_2" }, false},
		{"other tenant", func(o *sqlc.Operation) { o.TenantID = "tnt_2" }, false},
		{"previous failure", func(o *sqlc.Operation) { o.FinishedAt = ts(now.Add(-time.Second)) }, false},
		{"unknown finish", func(o *sqlc.Operation) { o.FinishedAt = pgtype.Timestamptz{} }, false},
		{"different reason", func(o *sqlc.Operation) { o.ErrorCode = "OTHER" }, false},
		{"success", func(o *sqlc.Operation) { o.Status = lifecycle.OpStatusSucceeded }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := sqlc.Operation{
				ID: "op_new", TenantID: tr.TenantID, InstanceID: tr.InstanceID, Type: lifecycle.OpRetry,
				Status: lifecycle.OpStatusFailed, CreatedAt: ts(now.Add(-time.Minute)), FinishedAt: ts(now), ErrorCode: inst.StatusReason,
			}
			tc.change(&op)
			db := &fakeRollbackReconcileDB{latestOp: &op, byID: map[string]sqlc.Operation{prior.ID: prior}}
			if err := svc.reconcileRollingBackInstance(t.Context(), sqlc.New(db), tr, true, inst, false); err != nil {
				t.Fatal(err)
			}
			if !tc.match {
				if db.updateRollbackCt != 0 || db.auditCount != 0 {
					t.Fatalf("unrelated operation advanced rollback: %v", db.auditParams)
				}
				return
			}
			if db.updatedState != domain.RuntimeRolloutRollbackStateFailed || db.updatedOpID != op.ID || db.auditCount != 1 || db.auditParams["operation_id"] != op.ID {
				t.Fatalf("wrong failure attribution: state=%q operation=%q audit=%v", db.updatedState, db.updatedOpID, db.auditParams)
			}
		})
	}
}

func TestRollbackWithoutExecutionEvidence(t *testing.T) {
	svc := &RuntimeRolloutService{audit: audit.NewRecorder(clock.Real{})}
	for _, from := range []string{"", "pending", "waiting_active_op", "rolling_back"} {
		tr := sqlc.RuntimeRolloutInstance{TenantID: "tnt_1", InstanceID: "ins_1", RolloutID: "rro_1", OperationID: text("op_old"), RollbackState: from}
		db := &fakeRollbackReconcileDB{}
		if err := svc.updateRollbackProgress(t.Context(), sqlc.New(db), &tr, domain.RuntimeRolloutRollbackStateFailed, "sandbox_rebuild_required", pgtype.Text{}); err != nil {
			t.Fatal(err)
		}
		if _, found := db.auditParams["operation_id"]; found || db.auditCount != 1 {
			t.Fatalf("unexpected operation from %q: %v", from, db.auditParams)
		}
	}
}
