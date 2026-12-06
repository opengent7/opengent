package lifecycle

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 操作类型，与 operations.type 一致。
const (
	// OpCreate 创建实例并首次调度到可用目标。
	OpCreate = "create"
	// OpStart 启动已停止且保留数据的实例。
	OpStart = "start"
	// OpStop 停止实例并保留数据卷。
	OpStop = "stop"
	// OpDelete 把实例转入删除宽限期，期间仍保留数据。
	OpDelete = "delete"
	// OpPurge 在宽限期结束后删除实例及其数据。
	OpPurge = "purge"
	// OpUndelete 在删除宽限期内撤销删除。
	OpUndelete = "undelete"
	// OpRetry 重新执行失败实例的调度和启动。
	OpRetry = "retry"
	// OpHibernate 停止容器、保留卷，结束于 Hibernated（需求文档 §5.3.2）。
	OpHibernate = "hibernate"
	// OpWake 在原节点重新启动休眠的实例（§5.3.3）。
	OpWake = "wake"
	// OpRestart 先停止再启动，期间保持 Restarting。
	OpRestart = "restart"
	// OpKeepAwake 记录"保持唤醒"设置（同步完成，不改变状态）。
	OpKeepAwake = "keep_awake"
	// OpSnapshot 创建手动快照，期间保持 Snapshotting，完成后回到快照前的状态（§5.3.7）。
	OpSnapshot = "snapshot"
	// OpRebuild 先快照，再销毁计算资源与卷、重新创建并恢复，期间保持 Rebuilding（§5.3.7）。
	OpRebuild = "rebuild"
	// OpReclaim 是长期未用回收（§5.3.4）：按需快照，再删除计算资源与卷，实例归档（不快照时清除）；快照失败时回到原状态。
	OpReclaim = "reclaim"
	// OpRestore 恢复归档的实例（§5.3.4）：重新调度、创建并从回收快照恢复，期间为 Provisioning。与重建共用后半段流程。
	OpRestore = "restore"
)

// 操作状态，与 operations.status 一致。
const (
	// OpStatusPending 表示操作已入队，尚未开始执行。
	OpStatusPending = "pending"
	// OpStatusRunning 表示操作正在推进，尚未达到终态。
	OpStatusRunning = "running"
	// OpStatusSucceeded 表示操作已成功完成。
	OpStatusSucceeded = "succeeded"
	// OpStatusFailed 表示操作已结束且未能完成请求。
	OpStatusFailed = "failed"
)

// Actor 是发起操作的主体：用户，或平台自身（停用租户、宽限期到期等）。
type Actor struct {
	UserID string
	System bool
}

func (a Actor) params() (string, pgtype.Text) {
	if a.System {
		return "system", pgtype.Text{}
	}
	return "user", pgtype.Text{String: a.UserID, Valid: true}
}

// Begin 在调用方的事务中开始一个异步操作：把实例转入 to 状态、写入 operations 记录并放入队列。
// 同一实例已有进行中的操作时返回 domain.ErrOperationInProgress。
func Begin(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, queue *Queue, inst sqlc.AgentInstance, opType string,
	to domain.InstanceState, actor Actor, idempotencyKey string,
) (sqlc.Operation, sqlc.AgentInstance, error) {
	return beginWithEnqueue(ctx, q, tx, inst, opType, to, actor, idempotencyKey, func(tenantID, opID string) error {
		return queue.EnqueueOperation(ctx, tx, tenantID, opID)
	})
}

// BeginCapabilityAutoRestart 在调用方的事务中开始一个携带条件排空持有者的自动能力重启操作，
// 并将其投入专用队列 QueueCapabilityAutoRestart，避免滚动升级期间被旧版 worker 领取并跳过停机前复核（D-126）。
func BeginCapabilityAutoRestart(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, queue *Queue, inst sqlc.AgentInstance,
	actor Actor,
) (sqlc.Operation, sqlc.AgentInstance, error) {
	return beginWithEnqueue(ctx, q, tx, inst, OpRestart, domain.StateRestarting, actor, "", func(tenantID, opID string) error {
		return queue.EnqueueCapabilityAutoRestartOperation(ctx, tx, tenantID, opID)
	})
}

func beginWithEnqueue(ctx context.Context, q *sqlc.Queries, _ pgx.Tx, inst sqlc.AgentInstance, opType string,
	to domain.InstanceState, actor Actor, idempotencyKey string, enqueue func(tenantID, opID string) error,
) (sqlc.Operation, sqlc.AgentInstance, error) {
	// 恢复失败不代表可丢弃恢复来源；启动、快照、自动回收和清除都可能把部分恢复卷当成完整数据。
	// 停止/软删除仍可释放计算资源，来源引用保持到数据恢复成功。
	if opType != OpRebuild && opType != OpRestore && opType != OpStop && opType != OpDelete && opType != OpUndelete {
		_, err := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		if err == nil {
			return sqlc.Operation{}, inst, fmt.Errorf("complete the unfinished recovery with rebuild before %s: %w", opType, domain.ErrInvalidState)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return sqlc.Operation{}, inst, err
		}
	}
	from := domain.InstanceState(inst.State)
	if from != to && !domain.CanTransition(from, to) {
		return sqlc.Operation{}, inst, fmt.Errorf("%s → %s: %w", from, to, domain.ErrInvalidState)
	}
	op, err := insertOperation(ctx, q, inst, opType, OpStatusPending, actor, idempotencyKey)
	if err != nil {
		return op, inst, err
	}
	// 新的重建取代上一次被拒绝的重建的结果（t3code#57）：所有发起重建的入口（成员、自动重建、发布计划）都经过这里。
	// 不依赖调用方的 inst 是否最新：没有警告时这条更新不改动任何行。
	if opType == OpRebuild {
		if err := q.ClearInstanceRebuildWarning(ctx, sqlc.ClearInstanceRebuildWarningParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
			return op, inst, err
		}
		inst.RebuildWarning = nil
	}
	if from != to {
		if inst, err = q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
			TenantID: inst.TenantID, ID: inst.ID, State: string(to),
		}); err != nil {
			return op, inst, err
		}
	}
	if err := enqueue(op.TenantID, op.ID); err != nil {
		return op, inst, err
	}
	return op, inst, nil
}

// BeginStop 停止实例：休眠的实例已经释放了计算资源，直接转为 Stopped（同步完成，状态图 hibernated → stopped）；
// 其他实例开始异步停止。
func BeginStop(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, queue *Queue, inst sqlc.AgentInstance, actor Actor,
	idempotencyKey string,
) (sqlc.Operation, sqlc.AgentInstance, error) {
	if inst.State == string(domain.StateHibernated) {
		return Complete(ctx, q, inst, OpStop, domain.StateStopped, actor, idempotencyKey)
	}
	return Begin(ctx, q, tx, queue, inst, OpStop, domain.StateStopping, actor, idempotencyKey)
}

// Complete 记录一个同步完成的操作（例如撤销删除）：实例转入 to 状态，操作直接为 succeeded。
func Complete(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, opType string, to domain.InstanceState,
	actor Actor, idempotencyKey string,
) (sqlc.Operation, sqlc.AgentInstance, error) {
	if !domain.CanTransition(domain.InstanceState(inst.State), to) {
		return sqlc.Operation{}, inst, fmt.Errorf("%s → %s: %w", inst.State, to, domain.ErrInvalidState)
	}
	op, err := insertOperation(ctx, q, inst, opType, OpStatusSucceeded, actor, idempotencyKey)
	if err != nil {
		return op, inst, err
	}
	inst, err = q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{TenantID: inst.TenantID, ID: inst.ID, State: string(to)})
	return op, inst, err
}

// Note 记录一个同步完成、不改变实例状态的操作（例如对运行中的实例设置保持唤醒）。
func Note(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, opType string, actor Actor, idempotencyKey string) (sqlc.Operation, error) {
	return insertOperation(ctx, q, inst, opType, OpStatusSucceeded, actor, idempotencyKey)
}

func insertOperation(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, opType, status string, actor Actor,
	idempotencyKey string,
) (sqlc.Operation, error) {
	actorType, requestedBy := actor.params()
	arg := sqlc.CreateOperationParams{
		ID: ids.New(ids.Operation), TenantID: inst.TenantID, ProjectID: inst.ProjectID, InstanceID: inst.ID,
		Type: opType, Status: status, ActorType: actorType, RequestedBy: requestedBy,
	}
	if idempotencyKey != "" {
		arg.IdempotencyKey = pgtype.Text{String: idempotencyKey, Valid: true}
	}
	// 唤醒在创建时记录所在目标（6.13 W2）：完成时只为本版本创建的唤醒记录样本，旧版本创建的唤醒不作为样本。
	if opType == OpWake && inst.TargetID.Valid {
		arg.TargetID = inst.TargetID
	}
	if status == OpStatusSucceeded {
		now := pgtype.Timestamptz{Time: timeNow(), Valid: true}
		arg.StartedAt, arg.FinishedAt = now, now
	}
	// CreateOperation 在已有进行中的操作时不插入（ON CONFLICT DO NOTHING），事务保持可用。
	op, err := q.CreateOperation(ctx, arg)
	if errors.Is(err, pgx.ErrNoRows) {
		return op, domain.ErrOperationInProgress
	}
	return op, err
}

// StopFilter 选择需要停止的实例；空字段表示不按该条件过滤。
type StopFilter struct {
	TenantID  string
	ProjectID string
	OwnerID   string
}

// RequestStop 在调用方的事务中停止匹配的实例（停用租户、归档项目、移出成员、停用账号，需求文档 §5.3.5、§6.8.2）：
// 期望状态置为 stopped；运行中或休眠的实例立即开始停止，过渡中的实例在当前操作完成后由控制器补做停止。
// 返回开始停止的实例数。
func RequestStop(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, queue *Queue, f StopFilter, actor Actor) (int, error) {
	arg := sqlc.ListInstancesToStopParams{TenantID: f.TenantID}
	if f.ProjectID != "" {
		arg.ProjectID = pgtype.Text{String: f.ProjectID, Valid: true}
	}
	if f.OwnerID != "" {
		arg.OwnerID = pgtype.Text{String: f.OwnerID, Valid: true}
	}
	if err := q.MarkInstanceSessionsForRevocation(ctx, sqlc.MarkInstanceSessionsForRevocationParams{
		TenantID: f.TenantID, ProjectID: arg.ProjectID, OwnerID: arg.OwnerID,
	}); err != nil {
		return 0, err
	}
	insts, err := q.ListInstancesToStop(ctx, arg)
	if err != nil {
		return 0, err
	}
	started := 0
	for _, inst := range insts {
		if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{
			TenantID: inst.TenantID, ID: inst.ID, DesiredState: "stopped",
		}); err != nil {
			return started, err
		}
		if domain.CheckAction(domain.InstanceState(inst.State), domain.ActionStop, true) != nil {
			continue
		}
		if _, _, err := BeginStop(ctx, q, tx, queue, inst, actor, ""); err != nil {
			if errors.Is(err, domain.ErrOperationInProgress) {
				continue
			}
			return started, err
		}
		started++
	}
	return started, nil
}

// RequestStop 是 RequestStop 函数的方法形式，供业务服务以接口依赖队列。
func (q *Queue) RequestStop(ctx context.Context, qs *sqlc.Queries, tx pgx.Tx, f StopFilter, actor Actor) (int, error) {
	return RequestStop(ctx, qs, tx, q, f, actor)
}
