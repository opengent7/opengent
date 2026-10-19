package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// SnapshotScheduled 是定时快照的类型（与 snapshots.type 的 CHECK 约束一致）。
const SnapshotScheduled = "scheduled"

const scheduledSnapshotBatch = 200

// SnapshotScheduleService 按生命周期策略定期为实例创建定时快照，并按保留份数删除旧的定时快照（需求文档 §5.3.7，M5 P1）。
type SnapshotScheduleService struct {
	store     Store
	queue     *lifecycle.Queue
	snapshots *SnapshotService
	audit     *audit.Recorder
	logger    *slog.Logger
}

// NewSnapshotScheduleService 创建 SnapshotScheduleService。snapshots 为 nil（平台没有对象存储）时什么也不做。
func NewSnapshotScheduleService(s Store, q *lifecycle.Queue, snapshots *SnapshotService, rec *audit.Recorder, logger *slog.Logger) *SnapshotScheduleService {
	return &SnapshotScheduleService{store: s, queue: q, snapshots: snapshots, audit: rec, logger: logger}
}

// SweepSnapshots 检查一次：对每个候选实例按生效策略回收多余的定时快照，到期时开始定时快照。单个实例的失败只记录日志。
func (s *SnapshotScheduleService) SweepSnapshots(ctx context.Context, now time.Time) error {
	if s.snapshots == nil {
		return nil
	}
	arg := sqlc.ListScheduledSnapshotCandidatesParams{
		CreatedBefore: ts(now.Add(-domain.MinSnapshotIntervalHours * time.Hour)), MaxRows: scheduledSnapshotBatch,
	}
	for {
		var candidates []sqlc.AgentInstance
		err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			var err error
			candidates, err = q.ListScheduledSnapshotCandidates(ctx, arg)
			return err
		})
		if err != nil {
			return fmt.Errorf("list scheduled snapshot candidates: %w", err)
		}
		for _, inst := range candidates {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := s.check(ctx, inst, now); err != nil {
				s.logger.WarnContext(ctx, "scheduled snapshot check failed", "instance_id", inst.ID, "tenant_id", inst.TenantID, "error", err)
			}
		}
		if len(candidates) < scheduledSnapshotBatch {
			return nil
		}
		arg.AfterID = text(candidates[len(candidates)-1].ID)
	}
}

func (s *SnapshotScheduleService) check(ctx context.Context, inst sqlc.AgentInstance, now time.Time) error {
	scope := store.Scope{TenantID: inst.TenantID}
	// 先回收多余的定时快照（删除需要实例上没有进行中的操作），再判断是否开始新的快照。
	var excess []sqlc.Snapshot
	enabled := false
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		cur, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		policy, err := instanceLifecycle(ctx, q, cur)
		if err != nil {
			return err
		}
		// 只在开启定时快照时按份数回收；关闭后已有的定时快照保留，由成员或管理员手动删除。
		if enabled = policy.SnapshotIntervalHours > 0; !enabled {
			return nil
		}
		excess, err = q.ListExcessScheduledSnapshots(ctx, sqlc.ListExcessScheduledSnapshotsParams{
			TenantID: cur.TenantID, InstanceID: cur.ID, Keep: int32(policy.SnapshotRetain), //nolint:gosec // 1–30
		})
		return err
	}); err != nil || !enabled {
		return err
	}
	for _, snap := range excess {
		if err := s.snapshots.RemoveSystem(ctx, snap.TenantID, snap.ID, "scheduled snapshot retention"); err != nil {
			s.logger.WarnContext(ctx, "delete expired scheduled snapshot", "snapshot_id", snap.ID, "instance_id", snap.InstanceID, "error", err)
		}
	}
	return s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		policy, err := instanceLifecycle(ctx, q, cur)
		if err != nil {
			return err
		}
		return s.maybeStart(ctx, q, tx, cur, policy, now)
	})
}

func (s *SnapshotScheduleService) maybeStart(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, inst sqlc.AgentInstance,
	policy domain.Lifecycle, now time.Time,
) error {
	if policy.SnapshotIntervalHours <= 0 ||
		domain.CheckAction(domain.InstanceState(inst.State), domain.ActionSnapshot, true) != nil ||
		inst.State == string(domain.StateFailed) {
		return nil
	}
	last, err := q.GetLatestSnapshotCompletedAt(ctx, sqlc.GetLatestSnapshotCompletedAtParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if err != nil {
		return err
	}
	in := domain.ScheduledSnapshotInput{
		IntervalHours: policy.SnapshotIntervalHours, Running: inst.State == string(domain.StateRunning), Created: inst.CreatedAt.Time,
	}
	if last.Valid {
		t := last.Time
		in.LastSnapshot = &t
	}
	if inst.LastActiveAt.Valid {
		t := inst.LastActiveAt.Time
		in.LastActive = &t
	}
	if !domain.ScheduledSnapshotDue(in, now) {
		return nil
	}
	placed, err := instancePlaced(ctx, q, inst)
	if err != nil || !placed {
		return err
	}
	project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: inst.TenantID, ID: inst.ProjectID})
	if err != nil {
		return err
	}
	if err := checkSnapshotQuota(ctx, q, project, inst.OwnerID); err != nil {
		s.logger.InfoContext(ctx, "scheduled snapshot skipped", "instance_id", inst.ID, "reason", err.Error())
		return nil
	}
	resume := inst.State
	op, inst, err := lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpSnapshot, domain.StateSnapshotting, lifecycle.Actor{System: true}, "")
	if errors.Is(err, domain.ErrOperationInProgress) {
		return nil
	}
	if err != nil {
		return err
	}
	snap, err := newSnapshot(ctx, q, inst, SnapshotScheduled, op.ID, "")
	if err != nil {
		return err
	}
	if _, err := q.SetOperationSnapshotParams(ctx, sqlc.SetOperationSnapshotParamsParams{
		TenantID: op.TenantID, ID: op.ID, SnapshotID: text(snap.ID), ResumeState: resume,
	}); err != nil {
		return err
	}
	s.logger.InfoContext(ctx, "scheduled snapshot started", "instance_id", inst.ID, "operation_id", op.ID, "snapshot_id", snap.ID)
	return s.audit.Record(ctx, q, audit.Entry{
		TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system",
		Action: "scheduledSnapshot", ResourceType: "instance", ResourceID: inst.ID,
		Params: map[string]any{
			"operation_id": op.ID, "snapshot_id": snap.ID, "from_state": resume, "interval_hours": policy.SnapshotIntervalHours,
		},
	})
}
