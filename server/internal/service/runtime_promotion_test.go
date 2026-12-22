package service

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestEvaluateRuntimePromotionMatrix(t *testing.T) {
	activeRollout := &sqlc.RuntimeRollout{ID: "rlo_active", RuntimeVersionID: "rtv_2", Status: "active"}
	pausedRollout := &sqlc.RuntimeRollout{ID: "rlo_paused", RuntimeVersionID: "rtv_2", Status: "paused"}
	rbRollout := sqlc.RuntimeRollout{ID: "rlo_rb", RuntimeVersionID: "rtv_2", Status: "cancelled", RollbackStatus: "rolling_back"}
	rev5 := int64(5)
	rev6 := int64(6)

	cases := []struct {
		name     string
		op       runtimePromotionOp
		state    runtimePromotionState
		wantCode errs.Code
	}{
		{
			name:  "set_default allowed when idle",
			op:    promotionOpSetDefault,
			state: runtimePromotionState{TargetRuntimeID: "rtv_2", CurrentDefaultRev: 5, ExpectedDefaultRev: &rev5},
		},
		{
			name:     "set_default blocked by N-1 default_runtime_revision drift",
			op:       promotionOpSetDefault,
			state:    runtimePromotionState{TargetRuntimeID: "rtv_2", CurrentDefaultRev: 6, ExpectedDefaultRev: &rev5},
			wantCode: errs.CodeConflict,
		},
		{
			name:     "set_default blocked during active rollout",
			op:       promotionOpSetDefault,
			state:    runtimePromotionState{OpenRollout: activeRollout, TargetRuntimeID: "rtv_3"},
			wantCode: errs.CodeConflict,
		},
		{
			name:  "set_default allowed during paused rollout",
			op:    promotionOpSetDefault,
			state: runtimePromotionState{OpenRollout: pausedRollout, TargetRuntimeID: "rtv_1"},
		},
		{
			name:     "set_default blocked during rolling_back rollout",
			op:       promotionOpSetDefault,
			state:    runtimePromotionState{RollingBack: []sqlc.RuntimeRollout{rbRollout}, TargetRuntimeID: "rtv_1"},
			wantCode: errs.CodeConflict,
		},
		{
			name:  "auto_promote allowed when idle",
			op:    promotionOpAutoPromote,
			state: runtimePromotionState{TargetRuntimeID: "rtv_3"},
		},
		{
			name:     "auto_promote blocked during active rollout",
			op:       promotionOpAutoPromote,
			state:    runtimePromotionState{OpenRollout: activeRollout, TargetRuntimeID: "rtv_3"},
			wantCode: errs.CodeConflict,
		},
		{
			name:     "auto_promote blocked during paused rollout",
			op:       promotionOpAutoPromote,
			state:    runtimePromotionState{OpenRollout: pausedRollout, TargetRuntimeID: "rtv_3"},
			wantCode: errs.CodeConflict,
		},
		{
			name:     "auto_promote blocked during rolling_back rollout",
			op:       promotionOpAutoPromote,
			state:    runtimePromotionState{RollingBack: []sqlc.RuntimeRollout{rbRollout}, TargetRuntimeID: "rtv_3"},
			wantCode: errs.CodeConflict,
		},
		{
			name:  "start_rollout allowed when idle",
			op:    promotionOpStartRollout,
			state: runtimePromotionState{TargetRuntimeID: "rtv_3", CurrentDefaultRev: 6, ExpectedDefaultRev: &rev6},
		},
		{
			name:     "start_rollout blocked during active rollout",
			op:       promotionOpStartRollout,
			state:    runtimePromotionState{OpenRollout: activeRollout, TargetRuntimeID: "rtv_3"},
			wantCode: errs.CodeConflict,
		},
		{
			name:     "start_rollout blocked during paused rollout",
			op:       promotionOpStartRollout,
			state:    runtimePromotionState{OpenRollout: pausedRollout, TargetRuntimeID: "rtv_3"},
			wantCode: errs.CodeConflict,
		},
		{
			name:     "start_rollout blocked during rolling_back rollout",
			op:       promotionOpStartRollout,
			state:    runtimePromotionState{RollingBack: []sqlc.RuntimeRollout{rbRollout}, TargetRuntimeID: "rtv_3"},
			wantCode: errs.CodeConflict,
		},
		{
			name:  "resume_rollout allowed when default unchanged",
			op:    promotionOpResumeRollout,
			state: runtimePromotionState{OpenRollout: pausedRollout, TargetRolloutID: "rlo_paused", TargetRuntimeID: "rtv_2", CurrentDefaultID: "rtv_2"},
		},
		{
			name:     "resume_rollout blocked when default changed while paused",
			op:       promotionOpResumeRollout,
			state:    runtimePromotionState{OpenRollout: pausedRollout, TargetRolloutID: "rlo_paused", TargetRuntimeID: "rtv_2", CurrentDefaultID: "rtv_1"},
			wantCode: errs.CodeConflict,
		},
		{
			name:     "resume_rollout blocked when another rollout is rolling_back",
			op:       promotionOpResumeRollout,
			state:    runtimePromotionState{RollingBack: []sqlc.RuntimeRollout{rbRollout}, TargetRolloutID: "rlo_paused", TargetRuntimeID: "rtv_2", CurrentDefaultID: "rtv_2"},
			wantCode: errs.CodeConflict,
		},
		{
			name:  "rollback allowed for self when open",
			op:    promotionOpRollback,
			state: runtimePromotionState{OpenRollout: activeRollout, TargetRolloutID: "rlo_active"},
		},
		{
			name:     "rollback blocked when another rollout is open",
			op:       promotionOpRollback,
			state:    runtimePromotionState{OpenRollout: activeRollout, TargetRolloutID: "rlo_other"},
			wantCode: errs.CodeConflict,
		},
		{
			name:     "rollback blocked when another rollout is rolling_back",
			op:       promotionOpRollback,
			state:    runtimePromotionState{RollingBack: []sqlc.RuntimeRollout{rbRollout}, TargetRolloutID: "rlo_other"},
			wantCode: errs.CodeConflict,
		},
		{
			name:     "rollback blocked by N-1 revision drift",
			op:       promotionOpRollback,
			state:    runtimePromotionState{TargetRolloutID: "rlo_done", CurrentDefaultRev: 7, ExpectedDefaultRev: &rev5},
			wantCode: errs.CodeConflict,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := evaluateRuntimePromotion(tc.op, tc.state)
			if tc.wantCode == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Equal(t, tc.wantCode, errs.From(err).Code)
		})
	}
}

func TestLockAndCheckRuntimePromotionQueriesLockFirst(t *testing.T) {
	var queries []string
	q := sqlc.New(mockQueryDB{
		queryRow: func(query string, _ ...any) pgx.Row {
			queries = append(queries, query)
			switch {
			case strings.Contains(query, "-- name: LockPlatformDefaultRuntimeRevision "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*int64) = 12
					return nil
				}}
			default:
				return instanceErrorRow{err: pgx.ErrNoRows}
			}
		},
		query: func(query string, _ ...any) (pgx.Rows, error) {
			queries = append(queries, query)
			return emptyRows{}, nil
		},
	})

	rev := int64(12)
	gotRev, curDef, err := lockAndCheckRuntimePromotion(context.Background(), q, promotionOpSetDefault, "", "rtv_2", &rev)
	require.NoError(t, err)
	assert.Equal(t, int64(12), gotRev)
	assert.Empty(t, curDef)
	require.NotEmpty(t, queries)
	assert.Contains(t, queries[0], "-- name: LockPlatformDefaultRuntimeRevision ")

	stale := int64(11)
	_, _, err = lockAndCheckRuntimePromotion(context.Background(), q, promotionOpSetDefault, "", "rtv_2", &stale)
	require.Error(t, err)
	assert.Equal(t, errs.CodeConflict, errs.From(err).Code)
}
