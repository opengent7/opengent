package lifecycle

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// RestartIfIdle 在 q 的事务中对空闲的运行中实例开始一次平台重启（系统操作 restart），返回开始的操作；实例不空闲或不能重启时返回
// nil。空闲的判断是 when_idle 发布计划、修订发布的 when_idle（第 78 项）与模型变更的 idle_restart（第 219 项）共用的：实例为
// running、没有固定、最近 domain.ScheduledSnapshotIdle（30 分钟）内没有活动，且没有进行中的操作。调用方已锁住实例行并负责审计。
//
// 三条路径都要先在事务外读取实例内活跃度（ActivityInUse，第 329 项），仍在使用时不调用本函数。
func RestartIfIdle(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, queue *Queue, inst sqlc.AgentInstance, now time.Time) (*sqlc.Operation, error) {
	if !IdleCandidate(inst, now) {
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

// IdleCandidate 报告实例按数据库中的记录是否可能被平台空闲重启：running、没有固定、最近 domain.ScheduledSnapshotIdle 内没有访问。
// 调用方据此决定是否读取实例内活跃度（网络调用）。
func IdleCandidate(inst sqlc.AgentInstance, now time.Time) bool {
	return inst.State == string(domain.StateRunning) && !inst.Pinned &&
		(!inst.LastActiveAt.Valid || inst.LastActiveAt.Time.Before(now.Add(-domain.ScheduledSnapshotIdle)))
}

// ActivityInUse 报告实例内的活跃度是否表示仍在使用（平台重启前检查）：读取失败或未知按活跃处理（D-030）；进行中的回合、待处理的权限
// 确认、终端前台进程与打开的 IDE 都算在使用。
func ActivityInUse(a runtimeagent.Activity, err error) bool {
	return err != nil || !a.Known || a.ActiveRuns > 0 || a.PendingApprovalSince != nil || a.TerminalProcesses > 0 || a.IDEConnections > 0
}
