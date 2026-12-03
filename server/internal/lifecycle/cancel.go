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

// 操作转入停止阶段撤回启动的原因（operations.withdraw_reason）。
const (
	WithdrawCancel                = "cancel"
	WithdrawUnschedulable         = "unschedulable"
	WithdrawUnschedulableSnapshot = "unschedulable_snapshot"
)

// cancelMessage 是取消后写入操作与实例的说明。
const cancelMessage = "the operation was cancelled while waiting for capacity"

// errCancelRequested 表示放置事务提交前发现操作已收到取消请求。
var errCancelRequested = errors.New("operation cancel requested")

// Cancellable 报告操作现在能否取消（D-115）：只有正在等待容量的创建、重试、启动与唤醒可以取消；取消后实例回到操作前的
// 状态（创建、重试为 Failed，启动为 Stopped，唤醒为 Hibernated，若期望状态已为 stopped 则直接收敛到 Stopped）。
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

// effectiveWithdrawReason 返回操作的撤回原因；兼容滚动升级期间旧版本副本写入（withdraw_reason 为空、但已请求取消且并非策略停止）的在途撤回操作。
func effectiveWithdrawReason(op sqlc.Operation, inst sqlc.AgentInstance) string {
	if op.WithdrawReason != "" {
		return op.WithdrawReason
	}
	switch op.Type {
	case OpCreate, OpRetry, OpStart, OpWake:
		if op.CancelRequestedAt.Valid && inst.DesiredState == "running" {
			return WithdrawCancel
		}
	}
	return ""
}

// cancelWaiting 在单个事务内按固定锁序（先 agent_instances、后 operations）加锁并重读阶段、节点结果与实际调度状态，
// 消除 step 只读快照与撤回写入之间的竞态：
//   - 尚未向执行目标下发指令时直接以 CANCELLED 结束；
//   - 已下发且仍在等待调度（无节点回报且 ActualDetail 仍在调度等待）时转入停止阶段撤回（单调递增 attempts，重置 phase_attempts）；
//   - 若加锁后发现节点已回报结果或 Pod 已离开调度等待，则放弃取消并让控制器按最新状态继续推进。
func (c *Controller) cancelWaiting(ctx context.Context, op sqlc.Operation, _ sqlc.AgentInstance) (bool, next, error) {
	switch op.Type {
	case OpCreate, OpRetry, OpStart, OpWake:
	default:
		return false, next{}, nil
	}
	var (
		handled    bool
		res        next
		finalState domain.InstanceState
		withdrew   bool
	)
	err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		curInst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: op.TenantID, ID: op.InstanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		curOp, err := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: op.TenantID, ID: op.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if curOp.Status == OpStatusSucceeded || curOp.Status == OpStatusFailed || !curOp.CancelRequestedAt.Valid {
			return nil
		}
		switch curOp.Phase {
		case "", phaseSchedule:
		case phaseEnsure:
			if curOp.Attempts > 0 {
				if _, err := q.WithdrawOperation(ctx, sqlc.WithdrawOperationParams{
					TenantID: curOp.TenantID, ID: curOp.ID, WithdrawReason: WithdrawCancel, WithdrawMessage: "",
				}); err != nil {
					return err
				}
				handled, res, withdrew = true, proceed, true
				return nil
			}
		case phaseAwaitEnsure:
			if curOp.NodeResult != "" {
				if curOp.NodeResult != op.NodeResult {
					handled, res = true, proceed
				}
				return nil
			}
			if _, waiting := provider.WaitingForScheduling(curInst.ActualDetail); !waiting {
				return nil
			}
			if _, err := q.WithdrawOperation(ctx, sqlc.WithdrawOperationParams{
				TenantID: curOp.TenantID, ID: curOp.ID, WithdrawReason: WithdrawCancel, WithdrawMessage: "",
			}); err != nil {
				return err
			}
			handled, res, withdrew = true, proceed, true
			return nil
		default:
			return nil
		}
		var finishErr error
		finalState, finishErr = finishCancelledTx(ctx, q, curOp, curInst)
		if finishErr != nil {
			return finishErr
		}
		handled, res = true, finished
		return nil
	})
	if err != nil {
		return false, next{}, fmt.Errorf("cancel waiting operation %s: %w", op.ID, err)
	}
	if handled {
		c.clearConfig(op.ID)
		c.forgetStartupPause(op.ID)
		if !withdrew && res.done {
			c.o.Logger.InfoContext(ctx, "operation cancelled while waiting for capacity",
				"operation_id", op.ID, "instance_id", op.InstanceID, "type", op.Type, "state", finalState)
		}
	}
	return handled, res, nil
}

func (c *Controller) withdrawUnschedulable(ctx context.Context, op sqlc.Operation, retryPhase, detail string) (next, error) {
	c.clearConfig(op.ID)
	c.forgetStartupPause(op.ID)
	reason := WithdrawUnschedulable
	if retryPhase == phaseSnapshotEnsure {
		reason = WithdrawUnschedulableSnapshot
	}
	err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		_, err := q.WithdrawOperation(ctx, sqlc.WithdrawOperationParams{
			TenantID: op.TenantID, ID: op.ID, WithdrawReason: reason, WithdrawMessage: detail,
		})
		return err
	})
	if err != nil {
		return next{}, fmt.Errorf("withdraw unschedulable operation %s: %w", op.ID, err)
	}
	return proceed, nil
}

func finishCancelledTx(ctx context.Context, q *sqlc.Queries, op sqlc.Operation, cur sqlc.AgentInstance) (domain.InstanceState, error) {
	to, reason, msg, desired := cancelTargetState(op.Type, cur.DesiredState)
	if domain.CanTransitionOnCancel(domain.InstanceState(cur.State), to) {
		if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
			TenantID: cur.TenantID, ID: cur.ID, State: string(to), StatusReason: reason, StatusMessage: msg,
		}); err != nil {
			return "", err
		}
		if desired != "" && cur.DesiredState != desired {
			if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{
				TenantID: cur.TenantID, ID: cur.ID, DesiredState: desired,
			}); err != nil {
				return "", err
			}
		}
	}
	if _, err := q.FinishOperation(ctx, sqlc.FinishOperationParams{
		TenantID: op.TenantID, ID: op.ID, Status: OpStatusFailed, ErrorCode: ReasonCancelled, ErrorMessage: cancelMessage,
	}); err != nil {
		return "", err
	}
	return to, nil
}

func cancelTargetState(opType, curDesired string) (to domain.InstanceState, reason, msg, desired string) {
	to, reason, msg = domain.StateFailed, ReasonCancelled, cancelMessage
	switch opType {
	case OpStart:
		return domain.StateStopped, "", "", "stopped"
	case OpWake:
		if curDesired == "stopped" {
			return domain.StateStopped, "", "", "stopped"
		}
		return domain.StateHibernated, "", "", "hibernated"
	}
	return to, reason, msg, ""
}

// cancelled 以 CANCELLED 结束操作，实例回到操作前的状态；若唤醒等待期间收到策略停止要求（desired_state=stopped），
// 计算资源已释放，直接收敛到 Stopped 并保留 desired_state=stopped。
func (c *Controller) cancelled(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	c.clearConfig(op.ID)
	c.forgetStartupPause(op.ID)
	var finalState domain.InstanceState
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			finalState, _, _, _ = cancelTargetState(op.Type, inst.DesiredState)
			_, err = q.FinishOperation(ctx, sqlc.FinishOperationParams{
				TenantID: op.TenantID, ID: op.ID, Status: OpStatusFailed, ErrorCode: ReasonCancelled, ErrorMessage: cancelMessage,
			})
			return err
		case err != nil:
			return err
		default:
			var finishErr error
			finalState, finishErr = finishCancelledTx(ctx, q, op, cur)
			return finishErr
		}
	})
	if err != nil {
		return next{}, fmt.Errorf("cancel operation %s: %w", op.ID, err)
	}
	c.o.Logger.InfoContext(ctx, "operation cancelled while waiting for capacity",
		"operation_id", op.ID, "instance_id", inst.ID, "type", op.Type, "state", finalState)
	return finished, nil
}
