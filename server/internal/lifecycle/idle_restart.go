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

// 调用方须先在事务外经 ActivityInUse 确认空闲，并在事务内持有实例行锁。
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

func IdleCandidate(inst sqlc.AgentInstance, now time.Time) bool {
	if inst.State != string(domain.StateRunning) || inst.Pinned {
		return false
	}
	if inst.KeepAwakeUntil.Valid && inst.KeepAwakeUntil.Time.After(now) {
		return false
	}
	cutoff := now.Add(-domain.ScheduledSnapshotIdle)
	if inst.StateChangedAt.Valid && !inst.StateChangedAt.Time.Before(cutoff) {
		return false
	}
	return !inst.LastActiveAt.Valid || inst.LastActiveAt.Time.Before(cutoff)
}

const ScheduledRunHold = 15 * time.Minute

func ActivityInUse(a runtimeagent.Activity, err error) bool {
	if err != nil {
		return true
	}
	if busy, _ := a.BusyWorkReason(); busy {
		return true
	}
	return a.PendingApprovalSince != nil || a.LatestPendingApprovalAt != nil
}

// IdleHibernateBusy 判断实例是否因在途任务、待审批宽限或即将执行的定时任务而不应空闲休眠。
// 读取失败或状态未知按活跃处理，避免误休眠。
func IdleHibernateBusy(a runtimeagent.Activity, err error, policy domain.Lifecycle, now time.Time) (bool, string) {
	if err != nil {
		return true, "activity_unknown"
	}
	if busy, reason := a.BusyWorkReason(); busy {
		return true, reason
	}
	if approvalAt := latestPendingApproval(a); approvalAt != nil && policy.PendingApprovalHoldMinutes > 0 &&
		now.Sub(*approvalAt) < time.Duration(policy.PendingApprovalHoldMinutes)*time.Minute {
		return true, "pending_approval"
	}
	if a.NextScheduledRunAt != nil {
		delta := a.NextScheduledRunAt.Sub(now)
		if delta >= -ScheduledRunHold && delta < ScheduledRunHold {
			return true, "scheduled_task_soon"
		}
	}
	return false, ""
}

func latestPendingApproval(a runtimeagent.Activity) *time.Time {
	switch {
	case a.LatestPendingApprovalAt != nil && a.PendingApprovalSince != nil:
		if a.LatestPendingApprovalAt.After(*a.PendingApprovalSince) {
			return a.LatestPendingApprovalAt
		}
		return a.PendingApprovalSince
	case a.LatestPendingApprovalAt != nil:
		return a.LatestPendingApprovalAt
	default:
		return a.PendingApprovalSince
	}
}
