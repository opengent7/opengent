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

// EnvironmentRolloutResult 是发布命令的结果。
type EnvironmentRolloutResult struct {
	Before, After string
	// Changed 为 false 表示闸门已是目标值（幂等的 noop）。
	Changed bool
	// Affected 是重置为待确认的实例数（只有 complete 且 changed 时非零）。
	Affected int64
}

// SetEnvironmentIDRollout 执行 opengent-server rollout environment-id complete|pending（plan-client-instance-environment
// §6.2）：在 LockPlatformSettings 行锁下切换发布闸门，可重试、幂等。complete 在同一事务里把所有实例行重置为 confirming 并更换
// 运行标识，混跑期间写下的确认结果因此作废。两种结果都写审计；source 是执行来源（运维身份 / 主机）。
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
