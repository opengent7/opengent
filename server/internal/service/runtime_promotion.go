package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type runtimePromotionOp string

const (
	promotionOpSetDefault    runtimePromotionOp = "set_default"
	promotionOpAutoPromote   runtimePromotionOp = "auto_promote"
	promotionOpStartRollout  runtimePromotionOp = "start_rollout"
	promotionOpResumeRollout runtimePromotionOp = "resume_rollout"
	promotionOpRollback      runtimePromotionOp = "rollback"
)

type runtimePromotionState struct {
	OpenRollout        *sqlc.RuntimeRollout
	RollingBack        []sqlc.RuntimeRollout
	TargetRolloutID    string
	TargetRuntimeID    string
	CurrentDefaultID   string
	CurrentDefaultRev  int64
	ExpectedDefaultRev *int64
}

func evaluateRuntimePromotion(op runtimePromotionOp, st runtimePromotionState) error {
	if st.ExpectedDefaultRev != nil && *st.ExpectedDefaultRev != st.CurrentDefaultRev {
		return errs.New(errs.CodeConflict, "default runtime changed concurrently; retry the operation").WithDetails(map[string]any{
			"expected_revision": *st.ExpectedDefaultRev,
			"current_revision":  st.CurrentDefaultRev,
		})
	}
	switch op {
	case promotionOpSetDefault:
		if len(st.RollingBack) > 0 {
			return errs.New(errs.CodeConflict, "cannot change default runtime while a runtime rollout is rolling back").WithDetails(map[string]any{
				"rollout_id": st.RollingBack[0].ID,
			})
		}
		if st.OpenRollout != nil && st.OpenRollout.Status == "active" {
			return errs.New(errs.CodeConflict, "cannot change default runtime while a runtime rollout is active").WithDetails(map[string]any{
				"rollout_id": st.OpenRollout.ID,
				"status":     st.OpenRollout.Status,
			})
		}
	case promotionOpAutoPromote:
		if len(st.RollingBack) > 0 {
			return errs.New(errs.CodeConflict, "cannot auto-promote default runtime while a runtime rollout is rolling back").WithDetails(map[string]any{
				"rollout_id": st.RollingBack[0].ID,
			})
		}
		if st.OpenRollout != nil {
			return errs.New(errs.CodeConflict, "cannot auto-promote default runtime while a runtime rollout is open").WithDetails(map[string]any{
				"rollout_id": st.OpenRollout.ID,
				"status":     st.OpenRollout.Status,
			})
		}
	case promotionOpStartRollout:
		if len(st.RollingBack) > 0 {
			return errs.New(errs.CodeConflict, "another runtime rollout is currently rolling back").WithDetails(map[string]any{
				"rollout_id": st.RollingBack[0].ID,
			})
		}
		if st.OpenRollout != nil {
			return errs.New(errs.CodeConflict, "another runtime rollout is active or paused").WithDetails(map[string]any{
				"rollout_id": st.OpenRollout.ID,
				"status":     st.OpenRollout.Status,
			})
		}
	case promotionOpResumeRollout:
		if len(st.RollingBack) > 0 {
			return errs.New(errs.CodeConflict, "cannot resume runtime rollout while another rollout is rolling back").WithDetails(map[string]any{
				"rollout_id": st.RollingBack[0].ID,
			})
		}
		if st.TargetRuntimeID != "" && st.CurrentDefaultID != "" && st.CurrentDefaultID != st.TargetRuntimeID {
			return errs.New(errs.CodeConflict, "default runtime changed while the rollout was paused").WithDetails(map[string]any{
				"current_default_runtime_id": st.CurrentDefaultID,
				"rollout_runtime_version_id": st.TargetRuntimeID,
			})
		}
	case promotionOpRollback:
		for _, rb := range st.RollingBack {
			if rb.ID != st.TargetRolloutID {
				return errs.New(errs.CodeConflict, "another runtime rollout is currently rolling back").WithDetails(map[string]any{
					"rollout_id": rb.ID,
				})
			}
		}
		if st.OpenRollout != nil && st.OpenRollout.ID != st.TargetRolloutID {
			return errs.New(errs.CodeConflict, "another runtime rollout is active or paused").WithDetails(map[string]any{
				"rollout_id": st.OpenRollout.ID,
				"status":     st.OpenRollout.Status,
			})
		}
	}
	return nil
}

func lockAndCheckRuntimePromotion(
	ctx context.Context,
	q *sqlc.Queries,
	op runtimePromotionOp,
	targetRolloutID, targetRuntimeID string,
	expectedDefaultRev *int64,
) (int64, string, error) {
	rev, err := q.LockPlatformDefaultRuntimeRevision(ctx)
	if err != nil {
		return 0, "", fmt.Errorf("lock default runtime revision: %w", err)
	}
	var openPtr *sqlc.RuntimeRollout
	if open, oerr := q.GetOpenRuntimeRollout(ctx); oerr == nil {
		openPtr = &open
	} else if !errors.Is(oerr, pgx.ErrNoRows) {
		return 0, "", fmt.Errorf("check open runtime rollout: %w", oerr)
	}
	rollingBack, err := q.ListRollingBackRuntimeRollouts(ctx)
	if err != nil {
		return 0, "", fmt.Errorf("list rolling back runtime rollouts: %w", err)
	}
	curDefaultID := ""
	if curDef, derr := q.GetDefaultRuntimeVersion(ctx); derr == nil {
		curDefaultID = curDef.ID
	} else if !errors.Is(derr, pgx.ErrNoRows) {
		return 0, "", fmt.Errorf("load current default runtime: %w", derr)
	}
	err = evaluateRuntimePromotion(op, runtimePromotionState{
		OpenRollout:        openPtr,
		RollingBack:        rollingBack,
		TargetRolloutID:    targetRolloutID,
		TargetRuntimeID:    targetRuntimeID,
		CurrentDefaultID:   curDefaultID,
		CurrentDefaultRev:  rev,
		ExpectedDefaultRev: expectedDefaultRev,
	})
	return rev, curDefaultID, err
}

func setDefaultRuntimeCoordinated(
	ctx context.Context,
	q *sqlc.Queries,
	rv sqlc.RuntimeVersion,
	override RuntimeVerificationOverride,
	op runtimePromotionOp,
	expectedDefaultRev *int64,
) (sqlc.RuntimeVersion, error) {
	if _, _, err := lockAndCheckRuntimePromotion(ctx, q, op, "", rv.ID, expectedDefaultRev); err != nil {
		return rv, err
	}
	return setDefaultRuntime(ctx, q, rv, override)
}

func persistRuntimeT3Metadata(
	ctx context.Context,
	q *sqlc.Queries,
	rv sqlc.RuntimeVersion,
	settingsDigest string,
	migrations []int,
	controlledAccessV2 bool,
) (sqlc.RuntimeVersion, error) {
	if settingsDigest == "" && len(migrations) == 0 && !controlledAccessV2 {
		return rv, nil
	}
	var migRaw []byte
	if len(migrations) > 0 {
		var err error
		migRaw, err = json.Marshal(migrations)
		if err != nil {
			return rv, err
		}
	}
	out, err := q.SetRuntimeVersionT3Metadata(ctx, sqlc.SetRuntimeVersionT3MetadataParams{
		ID:                     rv.ID,
		SettingsDefaultsDigest: settingsDigest,
		T3V2Migrations:         migRaw,
		ControlledAccessV2:     controlledAccessV2,
	})
	if err != nil {
		return rv, fmt.Errorf("set runtime %s t3 metadata: %w", rv.ID, err)
	}
	return out, nil
}
