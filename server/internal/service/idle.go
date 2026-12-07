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

type ActivityReader interface {
	Activity(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.Activity, error)
}

// 须续读后续页，防不休眠实例占满第一页导致饿死。
const idleBatch = 500

type IdleService struct {
	store    Store
	queue    *lifecycle.Queue
	activity ActivityReader
	audit    *audit.Recorder
	logger   *slog.Logger
	waker    ScheduledWaker
}

func NewIdleService(s Store, q *lifecycle.Queue, a ActivityReader, rec *audit.Recorder, logger *slog.Logger) *IdleService {
	return &IdleService{store: s, queue: q, activity: a, audit: rec, logger: logger}
}

func idleSince(inst sqlc.AgentInstance) time.Time {
	t := inst.StateChangedAt.Time
	for _, v := range []pgtype.Timestamptz{inst.LastActiveAt, inst.KeepAwakeUntil} {
		if v.Valid && v.Time.After(t) {
			t = v.Time
		}
	}
	return t.UTC()
}

func HibernateAt(inst sqlc.AgentInstance, policy domain.Lifecycle) *time.Time {
	if inst.State != string(domain.StateRunning) || policy.IdleTimeoutMinutes == domain.NeverHibernate {
		return nil
	}
	at := idleSince(inst).Add(time.Duration(policy.IdleTimeoutMinutes) * time.Minute)
	return &at
}

const (
	scheduledRunHold  = 15 * time.Minute
	scheduledWakeLead = 3 * time.Minute
)

type ScheduledWaker interface {
	WakeForSchedule(ctx context.Context, tenantID, instanceID string) error
}

func (s *IdleService) SetScheduledWaker(w ScheduledWaker) { s.waker = w }

// 读取失败或状态未知按活跃处理，避免误休眠。
func busy(a runtimeagent.Activity, err error, policy domain.Lifecycle, now time.Time) (bool, string) {
	switch {
	case err != nil || !a.Known:
		return true, "activity_unknown"
	case a.ActiveRuns > 0:
		return true, "active_run"
	case a.TerminalProcesses > 0:
		return true, "terminal_process"
	case a.IDEConnections > 0:
		// IDE 经端口预览访问且 Gateway 不为预览更新访问时间，需按活跃连接保活。
		return true, "ide_connection"
	case a.PendingApprovalSince != nil && policy.PendingApprovalHoldMinutes > 0 &&
		now.Sub(*a.PendingApprovalSince) < time.Duration(policy.PendingApprovalHoldMinutes)*time.Minute:
		return true, "pending_approval"
	case a.NextScheduledRunAt != nil && a.NextScheduledRunAt.Sub(now) < scheduledRunHold:
		return true, "scheduled_task_soon"
	}
	return false, ""
}

func (s *IdleService) SweepIdle(ctx context.Context, now time.Time) error {
	arg := sqlc.ListIdleCandidatesParams{
		Cutoff: ts(now.Add(-domain.MinIdleTimeoutMinutes * time.Minute)), MaxRows: idleBatch,
	}
	for {
		var candidates []sqlc.AgentInstance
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
