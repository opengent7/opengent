package lifecycle

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// RestartIfIdle 在 q 的事务中对空闲的运行中实例开始一次平台重启（系统操作 restart），返回开始的操作；实例不空闲或不能重启时返回
// nil。空闲的判断是 when_idle 发布计划、修订发布的 when_idle（第 78 项）与模型变更的 idle_restart（第 219 项）共用的：实例为
// running、没有固定、最近 domain.ScheduledSnapshotIdle（30 分钟）内没有活动，且没有进行中的操作。调用方已锁住实例行并负责审计。
func RestartIfIdle(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, queue *Queue, inst sqlc.AgentInstance, now time.Time) (*sqlc.Operation, error) {
	if inst.State != string(domain.StateRunning) || inst.Pinned ||
		(inst.LastActiveAt.Valid && !inst.LastActiveAt.Time.Before(now.Add(-domain.ScheduledSnapshotIdle))) {
		return nil, nil
	}
	if _, err := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: inst.TenantID, InstanceID: inst.ID}); !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	op, _, err := Begin(ctx, q, tx, queue, inst, OpRestart, domain.StateRestarting, Actor{System: true}, "")
	if err != nil {
		return nil, err
	}
	return &op, nil
}
