package service

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type EnvironmentRolloutResult struct {
	Before, After string
	Changed       bool
	Affected      int64
}

// 切到 complete 时在行锁事务内重置所有实例为 confirming 并更新水位，作废混跑期确认结果。
func SetEnvironmentIDRollout(ctx context.Context, db *store.Store, rec *audit.Recorder, target, source string) (EnvironmentRolloutResult, error) {
	if target != domain.EnvironmentIDRolloutComplete && target != domain.EnvironmentIDRolloutPending {
		return EnvironmentRolloutResult{}, fmt.Errorf("unknown rollout state %q", target)
	}
	var out EnvironmentRolloutResult
	err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if err := q.LockPlatformSettings(ctx); err != nil {
			return err
		}
		before, err := q.GetEnvironmentIDRollout(ctx)
		if err != nil {
			return err
		}
		out = EnvironmentRolloutResult{Before: before, After: target, Changed: before != target}
		if out.Changed {
			if err := q.SuppressEnvironmentEvents(ctx); err != nil {
				return err
			}
			if target == domain.EnvironmentIDRolloutComplete {
				runID := ids.New(ids.EnvironmentRun)
				if out.Affected, err = q.ResetInstanceEnvironmentRuns(ctx, pgtype.Text{String: runID, Valid: true}); err != nil {
					return err
				}
			} else {
				if err := q.TouchInstanceEnvironmentRollout(ctx); err != nil {
					return err
				}
			}
			if err := q.SetEnvironmentIDRollout(ctx, target); err != nil {
				return err
			}
			if err := q.NotifyEnvironmentRolloutChanged(ctx); err != nil {
				return err
			}
		}
		result := "changed"
		if !out.Changed {
			result = "noop"
		}
		return rec.Record(ctx, q, audit.Entry{
			ActorType: audit.ActorSystem, ActorID: source, Action: "setEnvironmentIdRollout",
			ResourceType: "platform_settings", ResourceID: "default",
			Params: map[string]any{"before": before, "after": target, "outcome": result, "affected_instances": out.Affected, "source": source},
		})
	})
	if err != nil {
		return EnvironmentRolloutResult{}, fmt.Errorf("set environment id rollout to %s: %w", target, err)
	}
	return out, nil
}
