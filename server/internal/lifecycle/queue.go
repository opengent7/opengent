// Package lifecycle 是实例生命周期控制器（需求文档 §5.2、§6.4；M1a 任务 B5）。
//
// API 在事务中写入实例状态与 operations 记录，并在同一事务中把操作放入 River 队列；控制器（River worker）
// 按阶段推进操作：调度 → 经隧道下发 EnsureInstance → 下发配置并等待 Runtime 就绪，或停止、删除。
// 每个阶段幂等，节点的执行结果由 NodeService 写入 operations，控制器轮询推进（D-021）。
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

// OperationArgs 是推进一个操作的任务。
type OperationArgs struct {
	TenantID    string `json:"tenant_id"`
	OperationID string `json:"operation_id"`
}

// Kind 实现 river.JobArgs。
func (OperationArgs) Kind() string { return "instance_operation" }

// InsertOpts 让同一操作在队列中只有一个任务。等待节点与就绪通过 JobSnooze 实现，不消耗重试次数；
// 重试只用于数据库等意外错误。
func (OperationArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 10, UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

// PurgeArgs 是删除宽限期到期后清除实例的任务（需求文档 §5.3.5）。DeleteAfter 参与去重，
// 撤销删除后再次删除会得到新的任务；到期时实例已不在 DeletePending 或期限被推后的任务直接结束。
type PurgeArgs struct {
	TenantID    string    `json:"tenant_id"`
	InstanceID  string    `json:"instance_id"`
	DeleteAfter time.Time `json:"delete_after"`
}

// Kind 实现 river.JobArgs。
func (PurgeArgs) Kind() string { return "instance_purge" }

// InsertOpts 实现 river.JobArgsWithInsertOpts。
func (PurgeArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 25, UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

// Queue 在业务事务中写入任务。控制面进程中由 Start 创建的 River 客户端提供；没有启动 worker 时任务留在表中，
// 下次启动后执行。
type Queue struct {
	client *river.Client[pgx.Tx]
}

// ErrQueueNotStarted 表示队列尚未初始化。
var ErrQueueNotStarted = errors.New("lifecycle queue is not started")

// EnqueueOperation 在事务 tx 中放入推进操作的任务。
func (q *Queue) EnqueueOperation(ctx context.Context, tx pgx.Tx, tenantID, operationID string) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.InsertTx(ctx, tx, OperationArgs{TenantID: tenantID, OperationID: operationID}, nil); err != nil {
		return fmt.Errorf("enqueue operation %s: %w", operationID, err)
	}
	return nil
}

// SchedulePurge 在事务 tx 中安排宽限期到期后的清除。
func (q *Queue) SchedulePurge(ctx context.Context, tx pgx.Tx, tenantID, instanceID string, at time.Time) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	args := PurgeArgs{TenantID: tenantID, InstanceID: instanceID, DeleteAfter: at.UTC()}
	if _, err := q.client.InsertTx(ctx, tx, args, &river.InsertOpts{ScheduledAt: at}); err != nil {
		return fmt.Errorf("schedule purge of %s: %w", instanceID, err)
	}
	return nil
}

// Runner 是运行中的 River 客户端。
type Runner struct {
	client *river.Client[pgx.Tx]
}

// Stop 等待进行中的任务结束后停止（受 ctx 约束）。
func (r *Runner) Stop(ctx context.Context) error { return r.client.Stop(ctx) }

// NewQueue 创建队列并注册控制器的 worker。workers 为 0 时只用于写入任务，不要调用 Runner.Start。
func NewQueue(pool *pgxpool.Pool, c *Controller, workers int, logger *slog.Logger) (*Queue, *Runner, error) {
	ws := river.NewWorkers()
	river.AddWorker(ws, &operationWorker{c: c})
	river.AddWorker(ws, &purgeWorker{c: c})
	cfg := &river.Config{
		Logger:  logger,
		Workers: ws,
	}
	if workers > 0 {
		cfg.Queues = map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: workers}}
	}
	client, err := river.NewClient(riverpgxv5.New(pool), cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("create river client: %w", err)
	}
	q := &Queue{client: client}
	c.queue = q
	return q, &Runner{client: client}, nil
}

// Start 开始执行任务。
func (r *Runner) Start(ctx context.Context) error { return r.client.Start(ctx) }

type operationWorker struct {
	river.WorkerDefaults[OperationArgs]
	c *Controller
}

func (w *operationWorker) Work(ctx context.Context, job *river.Job[OperationArgs]) error {
	return w.c.Advance(ctx, job.Args.TenantID, job.Args.OperationID)
}

func (w *operationWorker) Timeout(*river.Job[OperationArgs]) time.Duration { return 2 * time.Minute }

type purgeWorker struct {
	river.WorkerDefaults[PurgeArgs]
	c *Controller
}

func (w *purgeWorker) Work(ctx context.Context, job *river.Job[PurgeArgs]) error {
	return w.c.Purge(ctx, job.Args.TenantID, job.Args.InstanceID)
}
