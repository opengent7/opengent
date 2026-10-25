package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// ActivityReader 查询实例内的活跃度（*lifecycle.Controller 满足）。
type ActivityReader interface {
	// Activity 返回实例内的活跃信号；读取失败时调用方按仍在使用处理。
	Activity(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.Activity, error)
}

// idleBatch 是候选分页大小；每轮继续读取后续页，避免不休眠的实例占满第一页。
const idleBatch = 500

// IdleService 检查空闲的运行中实例并发起休眠（需求文档 §5.3.1、§5.3.2；M1b L3）。
type IdleService struct {
	store    Store
	queue    *lifecycle.Queue
	activity ActivityReader
	audit    *audit.Recorder
	logger   *slog.Logger
	waker    ScheduledWaker
}

// NewIdleService 创建 IdleService。
func NewIdleService(s Store, q *lifecycle.Queue, a ActivityReader, rec *audit.Recorder, logger *slog.Logger) *IdleService {
	return &IdleService{store: s, queue: q, activity: a, audit: rec, logger: logger}
}

// idleSince 返回实例开始空闲的时刻：最近一次访问、转为运行、保持唤醒截止中最晚者。
func idleSince(inst sqlc.AgentInstance) time.Time {
	t := inst.StateChangedAt.Time
	for _, v := range []pgtype.Timestamptz{inst.LastActiveAt, inst.KeepAwakeUntil} {
		if v.Valid && v.Time.After(t) {
			t = v.Time
		}
	}
	return t.UTC()
}

// HibernateAt 返回按生效策略预计的休眠时间；不自动休眠或实例不在运行时返回 nil。实例内的活跃会推迟休眠。
func HibernateAt(inst sqlc.AgentInstance, policy domain.Lifecycle) *time.Time {
	if inst.State != string(domain.StateRunning) || policy.IdleTimeoutMinutes == domain.NeverHibernate {
		return nil
	}
	at := idleSince(inst).Add(time.Duration(policy.IdleTimeoutMinutes) * time.Minute)
	return &at
}

// 定时任务（M6 J）：下次运行在 scheduledRunHold 之内时不休眠；休眠的实例在运行前 scheduledWakeLead 唤醒。
const (
	scheduledRunHold  = 15 * time.Minute
	scheduledWakeLead = 3 * time.Minute
)

// ScheduledWaker 在定时任务到期前唤醒休眠的实例（*InstanceService 满足）。
type ScheduledWaker interface {
	// WakeForSchedule 唤醒到期任务所属实例，并清除本次已处理的计划唤醒时间。
	WakeForSchedule(ctx context.Context, tenantID, instanceID string) error
}

// SetScheduledWaker 设置定时任务唤醒（应用组装时注入）。
func (s *IdleService) SetScheduledWaker(w ScheduledWaker) { s.waker = w }

// busy 按活跃度与策略判断实例是否仍在使用：读取失败或状态未知按活跃处理（D-030）。
func busy(a runtimeagent.Activity, err error, policy domain.Lifecycle, now time.Time) (bool, string) {
	switch {
	case err != nil || !a.Known:
		return true, "activity_unknown"
	case a.ActiveRuns > 0:
		return true, "active_run"
	case a.TerminalProcesses > 0:
		return true, "terminal_process"
	case a.IDEConnections > 0:
		// 浏览器中打开的 IDE（M6 C17）经端口预览访问，Gateway 不为预览前移访问时间；与打开的 T3 标签页一样视为在使用。
		return true, "ide_connection"
	case a.PendingApprovalSince != nil && policy.PendingApprovalHoldMinutes > 0 &&
		now.Sub(*a.PendingApprovalSince) < time.Duration(policy.PendingApprovalHoldMinutes)*time.Minute:
		return true, "pending_approval"
	case a.NextScheduledRunAt != nil && a.NextScheduledRunAt.Sub(now) < scheduledRunHold:
		return true, "scheduled_task_soon"
	}
	return false, ""
}

// SweepIdle 检查一次：对超过生效存活时间的运行中实例查询实例内活跃度，仍在使用的记为活跃，否则发起休眠。
// 单个实例的失败只记录日志，不影响其他实例。
func (s *IdleService) SweepIdle(ctx context.Context, now time.Time) error {
	arg := sqlc.ListIdleCandidatesParams{
		Cutoff: ts(now.Add(-domain.MinIdleTimeoutMinutes * time.Minute)), MaxRows: idleBatch,
	}
	for {
		var candidates []sqlc.AgentInstance
		// 候选跨租户读取；判定与写入仍在各租户作用域内。
		err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			var err error
			candidates, err = q.ListIdleCandidates(ctx, arg)
			return err
		})
		if err != nil {
			return fmt.Errorf("list idle candidates: %w", err)
		}
		for _, inst := range candidates {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := s.check(ctx, inst, now); err != nil {
				s.logger.WarnContext(ctx, "idle check failed", "instance_id", inst.ID, "tenant_id", inst.TenantID, "error", err)
			}
		}
		if len(candidates) < idleBatch {
			return s.wakeScheduled(ctx, now)
		}
		last := candidates[len(candidates)-1]
		arg.AfterStateChangedAt, arg.AfterID = last.StateChangedAt, last.ID
	}
}

func (s *IdleService) check(ctx context.Context, inst sqlc.AgentInstance, now time.Time) error {
	scope := store.Scope{TenantID: inst.TenantID}
	var policy domain.Lifecycle
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		var err error
		policy, err = instanceLifecycle(ctx, q, inst)
		return err
	}); err != nil {
		return err
	}
	at := HibernateAt(inst, policy)
	if at == nil || now.Before(*at) {
		return nil
	}
	// 查询实例内活跃度时不持有行锁（网络调用）。
	a, aerr := s.activity.Activity(ctx, inst)
	if isBusy, reason := busy(a, aerr, policy, now); isBusy {
		s.logger.DebugContext(ctx, "instance idle by access but still active", "instance_id", inst.ID, "reason", reason)
		return s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			return q.TouchInstanceActivity(ctx, sqlc.TouchInstanceActivityParams{TenantID: inst.TenantID, ID: inst.ID, At: ts(now)})
		})
	}
	return s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		// 期间有新的访问或状态变化：本次不休眠。
		if cur.State != string(domain.StateRunning) || idleSince(cur).After(idleSince(inst)) {
			return nil
		}
		op, _, err := lifecycle.Begin(ctx, q, tx, s.queue, cur, lifecycle.OpHibernate, domain.StateHibernating, lifecycle.Actor{System: true}, "")
		if errors.Is(err, domain.ErrOperationInProgress) {
			return nil
		}
		if err != nil {
			return err
		}
		s.logger.InfoContext(ctx, "hibernating idle instance", "instance_id", inst.ID, "idle_since", idleSince(cur), "operation_id", op.ID)
		if err := q.SetInstanceNextScheduledRun(ctx, sqlc.SetInstanceNextScheduledRunParams{
			TenantID: inst.TenantID, ID: inst.ID, At: optTimePtr(a.NextScheduledRunAt),
		}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system",
			Action: "hibernateInstance", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"reason": "idle", "operation_id": op.ID, "idle_timeout_minutes": policy.IdleTimeoutMinutes},
		})
	})
}

// wakeScheduled 唤醒定时任务即将到期的休眠实例；单个实例的失败（例如配额不足）只记录日志。
func (s *IdleService) wakeScheduled(ctx context.Context, now time.Time) error {
	if s.waker == nil {
		return nil
	}
	var due []sqlc.ListScheduledWakesRow
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		due, err = q.ListScheduledWakes(ctx, ts(now.Add(scheduledWakeLead)))
		return err
	}); err != nil {
		return fmt.Errorf("list scheduled wakes: %w", err)
	}
	for _, d := range due {
		if err := s.waker.WakeForSchedule(ctx, d.TenantID, d.ID); err != nil {
			s.logger.WarnContext(ctx, "scheduled wake failed", "instance_id", d.ID, "tenant_id", d.TenantID, "error", err)
			continue
		}
		s.logger.InfoContext(ctx, "woke instance for a scheduled task", "instance_id", d.ID, "tenant_id", d.TenantID)
	}
	return nil
}

func optTimePtr(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return ts(*t)
}
