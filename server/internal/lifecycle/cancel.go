package lifecycle

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	WaitingNoCapacity    = ReasonNoCapacity
	WaitingUnschedulable = provider.CodeUnschedulable
)

const (
	WithdrawCancel                = "cancel"
	WithdrawUnschedulable         = "unschedulable"
	WithdrawUnschedulableSnapshot = "unschedulable_snapshot"
)

const cancelMessage = "the operation was cancelled while waiting for capacity"

var errCancelRequested = errors.New("operation cancel requested")

func Cancellable(op sqlc.Operation) bool {
	if op.Status != OpStatusPending && op.Status != OpStatusRunning {
		return false
	}
	if op.MigrationCancellable && !op.CancelRequestedAt.Valid {
		return true
	}
	switch op.Type {
	case OpCreate:
		if op.CreateFallbackCancellable && !op.CancelRequestedAt.Valid {
			return true
		}
		return op.WaitingReason != ""
	case OpRetry, OpStart, OpWake:
		return op.WaitingReason != ""
	}
	return false
}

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

func (c *Controller) cancelWaiting(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (bool, next, error) {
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
	err := c.scope(ctx, op.TenantID, func(q *sqlc.Queries) error {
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
		if !withdrew {
			c.clearCommittedOpAudits(op.ID)
		}
		c.forgetStartupPause(op.ID)
		if !withdrew && res.done {
			c.observePhaseCompleted(ctx, op, inst, "cancelled")
			c.observeStartupCompleted(ctx, op, inst, "cancelled")
			if c.o.Logger != nil {
				c.o.Logger.InfoContext(ctx, "operation cancelled while waiting for capacity",
					"operation_id", op.ID, "instance_id", op.InstanceID, "type", op.Type, "state", finalState)
			}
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
	err := c.scope(ctx, op.TenantID, func(q *sqlc.Queries) error {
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
		if isVirtualKeyInvalidatingInstanceState(to) {
			if err := q.NotifyModelGatewayCache(ctx, cur.TenantID); err != nil {
				return "", fmt.Errorf("notify model gateway cache: %w", err)
			}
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

func (c *Controller) cancelled(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	c.clearConfig(op.ID)
	c.clearCommittedOpAudits(op.ID)
	c.forgetStartupPause(op.ID)
	var finalState domain.InstanceState
	err := c.scope(ctx, inst.TenantID, func(q *sqlc.Queries) error {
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
			if finishErr != nil {
				return finishErr
			}
			if op.Phase == phaseAwaitStop || op.Phase == phaseAwaitStopPendingRevoke {
				attemptID := ""
				if op.Attempts > 0 {
					attemptID = nodeOpID(op, op.Attempts)
				}
				billingState, reservedCompute := resolveStoppedBillingState(ctx, q, cur.TenantID, cur.TargetID.String, cur.NodeID.Valid)
				return c.recordOpCloudLifecycleAction(
					ctx, q, op, cur, audit.CloudActionStop, audit.OutcomeSucceeded,
					billingState, audit.BoolPtr(reservedCompute), optionalDiskBytesPtr(cur.DiskBytes),
					attemptID, 0, "", "",
				)
			}
			return nil
		}
	})
	if err != nil {
		return next{}, fmt.Errorf("cancel operation %s: %w", op.ID, err)
	}
	c.observePhaseCompleted(ctx, op, inst, "cancelled")
	c.observeStartupCompleted(ctx, op, inst, "cancelled")
	if c.o.Logger != nil {
		c.o.Logger.InfoContext(ctx, "operation cancelled while waiting for capacity",
			"operation_id", op.ID, "instance_id", inst.ID, "type", op.Type, "state", finalState)
	}
	return finished, nil
}
