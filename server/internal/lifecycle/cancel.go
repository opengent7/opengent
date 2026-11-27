package lifecycle

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 操作等待容量的原因（operations.waiting_reason，D-115）。
const (
	// WaitingNoCapacity 表示控制面没有找到放得下实例的节点，正在等待。
	WaitingNoCapacity = ReasonNoCapacity
	// WaitingUnschedulable 表示执行目标已创建实例，但它在等待调度（K8s Pod 尚未被调度）。
	WaitingUnschedulable = provider.CodeUnschedulable
)

// cancelMessage 是取消后写入操作与实例的说明。
const cancelMessage = "the operation was cancelled while waiting for capacity"

// Cancellable 报告操作现在能否取消（D-115）：只有正在等待容量的创建、重试、启动与唤醒可以取消；取消后实例回到操作前的
// 状态（创建、重试为 Failed，启动为 Stopped，唤醒为 Hibernated）。
func Cancellable(op sqlc.Operation) bool {
	if op.Status != OpStatusPending && op.Status != OpStatusRunning {
		return false
	}
	switch op.Type {
	case OpCreate, OpRetry, OpStart, OpWake:
		return op.WaitingReason != ""
	}
	return false
}

// cancelWaiting 执行已请求的取消。还没有向执行目标下发启动时直接结束；已下发（Pod 正在等待调度）时先撤回这次启动：保留
// 发送次数进入停止阶段，迟到的启动结果因次数不同不会被当作停止的结果，停止完成后在 stopped 中结束。已越过启动阶段的操作
// 不再取消，照常完成。
func (c *Controller) cancelWaiting(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (bool, next, error) {
	switch op.Type {
	case OpCreate, OpRetry, OpStart, OpWake:
	default:
		return false, next{}, nil
	}
	switch op.Phase {
	case "", phaseSchedule:
	case phaseEnsure:
		if op.Attempts > 0 {
			return c.withdrawForCancel(ctx, op)
		}
	case phaseAwaitEnsure:
		return c.withdrawForCancel(ctx, op)
	default:
		return false, next{}, nil
	}
	n, err := c.cancelled(ctx, op, inst)
	return true, n, err
}

func (c *Controller) withdrawForCancel(ctx context.Context, op sqlc.Operation) (bool, next, error) {
	c.clearConfig(op.ID)
	c.forgetStartupPause(op.ID)
	n, err := c.setPhase(ctx, op, phaseStop, op.Attempts)
	return true, n, err
}

// cancelled 以 CANCELLED 结束操作，实例回到操作前的状态。
func (c *Controller) cancelled(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	c.clearConfig(op.ID)
	c.forgetStartupPause(op.ID)
	to, reason, msg, desired := domain.StateFailed, ReasonCancelled, cancelMessage, ""
	switch op.Type {
	case OpStart:
		to, reason, msg, desired = domain.StateStopped, "", "", "stopped"
	case OpWake:
		to, reason, msg, desired = domain.StateHibernated, "", "", "hibernated"
	}
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		_, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return err
		default:
			if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
				TenantID: inst.TenantID, ID: inst.ID, State: string(to), StatusReason: reason, StatusMessage: msg,
			}); err != nil {
				return err
			}
			if desired != "" {
				if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{
					TenantID: inst.TenantID, ID: inst.ID, DesiredState: desired,
				}); err != nil {
					return err
				}
			}
		}
		_, err = q.FinishOperation(ctx, sqlc.FinishOperationParams{
			TenantID: op.TenantID, ID: op.ID, Status: OpStatusFailed, ErrorCode: ReasonCancelled, ErrorMessage: cancelMessage,
		})
		return err
	})
	if err != nil {
		return next{}, fmt.Errorf("cancel operation %s: %w", op.ID, err)
	}
	c.o.Logger.InfoContext(ctx, "instance operation cancelled", "instance_id", inst.ID, "operation_id", op.ID,
		"type", op.Type, "state", to)
	return finished, nil
}
