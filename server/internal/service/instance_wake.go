package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// WakeForAccess 在所有者访问休眠的实例时唤醒它（需求文档 §5.3.3、§7.4；M1b L4）。调用方已完成访问授权。
// 在行锁内判断状态，因此并发的访问只发起一次唤醒；已在唤醒或启动中时什么也不做。唤醒被拒绝（配额不足、项目已归档、节点正在排空）
// 时返回 INSTANCE_WAKE_FAILED。成功或已在唤醒中时返回 INSTANCE_WAKING，调用方原样返回给客户端。
func (s *InstanceService) WakeForAccess(ctx context.Context, tenantID, instanceID, userID string) error {
	var state string
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: instanceID})
		if err != nil {
			return err
		}
		state = inst.State
		if inst.State != string(domain.StateHibernated) {
			return nil
		}
		op, cur, err := s.beginRunning(ctx, q, tx, inst, lifecycle.OpWake, domain.StateWaking, lifecycle.Actor{UserID: userID}, "")
		if err != nil {
			return err
		}
		state = cur.State
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorUser, ActorID: userID,
			Action: "wakeInstance", ResourceType: "instance", ResourceID: instanceID,
			Params: map[string]any{"reason": "access", "operation_id": op.ID},
		})
	})
	if errors.Is(err, domain.ErrOperationInProgress) {
		err = nil
	}
	if err != nil {
		if code := wakeRejection(err); code != "" {
			return errs.Wrap(errs.CodeInstanceWakeFailed, "the instance could not be woken up", err).
				WithDetails(map[string]any{"instance_id": instanceID, "state": state, "reason": code})
		}
		return fmt.Errorf("wake %s: %w", instanceID, err)
	}
	return errs.New(errs.CodeInstanceWaking, "the instance is waking up").
		WithDetails(map[string]any{"instance_id": instanceID, "state": state})
}

// wakeRejection 返回唤醒被业务规则拒绝的原因码（配额、项目状态）；其他错误返回空字符串。
func wakeRejection(err error) string {
	var e *errs.Error
	if errors.As(err, &e) {
		switch e.Code {
		case errs.CodeQuotaExceeded, errs.CodeInvalidState:
			return string(e.Code)
		}
	}
	var qe *domain.QuotaExceededError
	if errors.As(err, &qe) {
		return string(errs.CodeQuotaExceeded)
	}
	return ""
}

// wakeFailure 返回实例因唤醒失败而进入 failed 的错误（INSTANCE_WAKE_FAILED 与失败原因）；不是唤醒失败时返回 nil。
func wakeFailure(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) error {
	if inst.State != string(domain.StateFailed) {
		return nil
	}
	op, err := q.GetLatestOperation(ctx, sqlc.GetLatestOperationParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load latest operation of %s: %w", inst.ID, err)
	}
	if op.Type != lifecycle.OpWake || op.Status != lifecycle.OpStatusFailed {
		return nil
	}
	return errs.New(errs.CodeInstanceWakeFailed, "the instance could not be woken up").WithDetails(map[string]any{
		"instance_id": inst.ID, "state": inst.State, "reason": op.ErrorCode, "message": op.ErrorMessage,
	})
}

// WakeForSchedule 由平台在实例内 T3 定时任务到期前唤醒休眠的实例（M6 J）：系统操作，写审计；清除记下的运行时间，
// 避免重复唤醒。实例已不在休眠时只清除记录。
func (s *InstanceService) WakeForSchedule(ctx context.Context, tenantID, instanceID string) error {
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: instanceID})
		if err != nil {
			return err
		}
		if err := q.SetInstanceNextScheduledRun(ctx, sqlc.SetInstanceNextScheduledRunParams{TenantID: tenantID, ID: instanceID}); err != nil {
			return err
		}
		if inst.State != string(domain.StateHibernated) {
			return nil
		}
		op, _, err := s.beginRunning(ctx, q, tx, inst, lifecycle.OpWake, domain.StateWaking, lifecycle.Actor{System: true}, "")
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorSystem, ActorID: "system",
			Action: "wakeInstance", ResourceType: "instance", ResourceID: instanceID,
			Params: map[string]any{"reason": "scheduled_task", "operation_id": op.ID, "next_run_at": inst.NextScheduledRunAt.Time},
		})
	})
	if errors.Is(err, domain.ErrOperationInProgress) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("scheduled wake %s: %w", instanceID, err)
	}
	return nil
}
