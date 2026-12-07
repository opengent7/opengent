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

func ActivityInUse(a runtimeagent.Activity, err error) bool {
	return err != nil || !a.Known || a.ActiveRuns > 0 || a.PendingApprovalSince != nil || a.TerminalProcesses > 0 || a.IDEConnections > 0
}
