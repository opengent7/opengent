package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/envid"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 环境 ID 采用确认（plan-client-instance-environment §6.2）：实例每次进入 running 时，就绪事务把状态置回 confirming、
// 记下本次运行标识（就绪操作的 ID），并放入绑定该标识的采集任务。任务经 Provider.Dial 到 Runtime Agent 转发端口读取 T3
// 描述符，在实例锁内核对仍是同一次运行后写回 applied / outdated；传输失败保持 confirming，由 River 按有界退避重试。
// 发布闸门为 pending 时任务照常读取，但写回丢弃，补采扫描暂停。

const (
	// EnvironmentBackfillInterval 是补采扫描的间隔：重新领取仍为 running + confirming 的实例（worker 退出或整轮重试失败、
	// 发布命令重置后的已运行实例）。
	EnvironmentBackfillInterval = 5 * time.Minute
	// environmentProbeAttempts 是一轮采集的尝试次数；用尽后由补采扫描重新领取。
	environmentProbeAttempts = 8
	// environmentProbeTimeout 是一次描述符读取（含隧道建立）的上限。
	environmentProbeTimeout = 30 * time.Second
)

// EnvironmentProbeArgs 读取一次运行的 T3 描述符并写回环境 ID 状态。
type EnvironmentProbeArgs struct {
	TenantID   string `json:"tenant_id"`
	InstanceID string `json:"instance_id"`
	RunID      string `json:"run_id"`
}

// Kind 实现 river.JobArgs。
func (EnvironmentProbeArgs) Kind() string { return "instance_environment_probe" }

// InsertOpts 实现 river.JobArgsWithInsertOpts：同一次运行只保留一个未完成的任务，补采扫描不会重复放入。
func (EnvironmentProbeArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: environmentProbeAttempts, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable,
		rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

// EnvironmentBackfillArgs 是周期补采扫描。
type EnvironmentBackfillArgs struct{}

// Kind 实现 river.JobArgs。
func (EnvironmentBackfillArgs) Kind() string { return "instance_environment_backfill" }

// InsertOpts 实现 river.JobArgsWithInsertOpts。
func (EnvironmentBackfillArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByPeriod: EnvironmentBackfillInterval}}
}

// EnqueueEnvironmentProbe 在事务 tx 中放入一次采集。
func (q *Queue) EnqueueEnvironmentProbe(ctx context.Context, tx pgx.Tx, tenantID, instanceID, runID string) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.InsertTx(ctx, tx, EnvironmentProbeArgs{TenantID: tenantID, InstanceID: instanceID, RunID: runID}, nil); err != nil {
		return fmt.Errorf("enqueue environment probe of %s: %w", instanceID, err)
	}
	return nil
}

// startEnvironmentRun 在就绪事务中原子更新实例为 running、重置环境 ID 确认标记并放入采集任务。
func (c *Controller) startEnvironmentRun(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, tenantID, instanceID, runID string) (sqlc.AgentInstance, error) {
	cur, err := q.EnterInstanceRunning(ctx, sqlc.EnterInstanceRunningParams{
		TenantID: tenantID, ID: instanceID, RunID: text(runID),
	})
	if err != nil {
		return sqlc.AgentInstance{}, err
	}
	return cur, c.queue.EnqueueEnvironmentProbe(ctx, tx, tenantID, instanceID, runID)
}

// probeEnvironment 读取描述符并写回。实例已不在本次运行时直接结束；读取失败返回错误交给 River 重试。
func (c *Controller) probeEnvironment(ctx context.Context, args EnvironmentProbeArgs) error {
	var inst sqlc.AgentInstance
	err := c.o.Store.WithScope(ctx, store.Scope{TenantID: args.TenantID}, func(q *sqlc.Queries) error {
		var err error
		inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: args.TenantID, ID: args.InstanceID})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load instance %s: %w", args.InstanceID, err)
	}
	if inst.State != string(domain.StateRunning) || inst.EnvironmentIDRunOpID.String != args.RunID ||
		inst.EnvironmentIDStatus != domain.EnvironmentIDConfirming {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, environmentProbeTimeout)
	defer cancel()
	client := &runtimeagent.Client{Cert: c.o.PlatformCert, Dial: func(ctx context.Context) (net.Conn, error) {
		return c.providerFor(ctx, inst).Dial(ctx, instanceRef(inst), runtimeagent.ForwardPort)
	}}
	observed, err := client.EnvironmentID(pctx)
	if err != nil {
		return fmt.Errorf("read environment descriptor of %s: %w", inst.ID, err)
	}
	status, written, err := RecordEnvironmentObservation(ctx, c.o.Store, args.TenantID, args.InstanceID, args.RunID, observed)
	if err != nil {
		return err
	}
	if written {
		c.o.Logger.InfoContext(ctx, "instance environment id confirmed", "instance_id", inst.ID, "tenant_id", inst.TenantID,
			"run_id", args.RunID, "environment_id_status", status)
	} else {
		c.o.Logger.DebugContext(ctx, "instance environment id observation dropped", "instance_id", inst.ID, "run_id", args.RunID)
	}
	return nil
}

// RecordEnvironmentObservation 在实例锁内写回描述符的比较结果。发布闸门为 pending、实例已不在运行或运行标识已变时丢弃，
// written 为 false。
func RecordEnvironmentObservation(ctx context.Context, s Store, tenantID, instanceID, runID, observed string) (status string, written bool, err error) {
	status = domain.EnvironmentIDObserved(envid.ForInstance(instanceID), observed)
	err = s.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		// 共享锁持有到提交：并发的发布命令在写回提交后才能切换闸门，切换后的写回读到新值（锁顺序与发布命令一致）。
		rollout, err := q.ShareEnvironmentIDRollout(ctx)
		if err != nil {
			return err
		}
		if rollout != domain.EnvironmentIDRolloutComplete {
			return nil
		}
		if _, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: instanceID}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		n, err := q.WriteInstanceEnvironmentStatus(ctx, sqlc.WriteInstanceEnvironmentStatusParams{
			TenantID: tenantID, ID: instanceID, Status: status, RunID: text(runID),
		})
		written = n > 0
		return err
	})
	if err != nil {
		return "", false, fmt.Errorf("record environment id of %s: %w", instanceID, err)
	}
	return status, written, nil
}

// environmentBackfillBatch 是补采每个事务放入的任务数。
const environmentBackfillBatch = 500

// backfillEnvironment 为仍待确认的运行实例重新放入采集任务，按批提交；闸门为 pending 时暂停。
func (c *Controller) backfillEnvironment(ctx context.Context) error {
	var afterTenant, afterID string
	for {
		var n int
		err := c.o.Store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			rollout, err := q.GetEnvironmentIDRollout(ctx)
			if err != nil {
				return err
			}
			if rollout != domain.EnvironmentIDRolloutComplete {
				return nil
			}
			rows, err := q.ListEnvironmentConfirmingInstances(ctx, sqlc.ListEnvironmentConfirmingInstancesParams{
				AfterTenantID: afterTenant, AfterID: afterID, PageLimit: environmentBackfillBatch,
			})
			if err != nil {
				return fmt.Errorf("list instances to confirm environment id: %w", err)
			}
			for _, r := range rows {
				if err := c.queue.EnqueueEnvironmentProbe(ctx, tx, r.TenantID, r.ID, r.RunID); err != nil {
					return err
				}
				afterTenant, afterID = r.TenantID, r.ID
			}
			n = len(rows)
			return nil
		})
		if err != nil || n < environmentBackfillBatch {
			return err
		}
	}
}

type environmentProbeWorker struct {
	river.WorkerDefaults[EnvironmentProbeArgs]
	c *Controller
}

// Work 读取描述符并写回。
func (w *environmentProbeWorker) Work(ctx context.Context, job *river.Job[EnvironmentProbeArgs]) error {
	return w.c.probeEnvironment(ctx, job.Args)
}

// NextRetry 是有界退避：5s、10s、20s……最长 2 分钟（T3 刚启动时描述符可能短暂不可用）。
func (*environmentProbeWorker) NextRetry(job *river.Job[EnvironmentProbeArgs]) time.Time {
	d := 5 * time.Second << min(max(job.Attempt-1, 0), 5)
	return timeNow().Add(min(d, 2*time.Minute))
}

// Timeout 覆盖一次读取与写回。
func (*environmentProbeWorker) Timeout(*river.Job[EnvironmentProbeArgs]) time.Duration {
	return environmentProbeTimeout + time.Minute
}

type environmentBackfillWorker struct {
	river.WorkerDefaults[EnvironmentBackfillArgs]
	c *Controller
}

// Work 执行一轮补采扫描。
func (w *environmentBackfillWorker) Work(ctx context.Context, _ *river.Job[EnvironmentBackfillArgs]) error {
	return w.c.backfillEnvironment(ctx)
}

// Timeout 为大量实例的分批扫描预留时间（默认 1 分钟不够）。
func (*environmentBackfillWorker) Timeout(*river.Job[EnvironmentBackfillArgs]) time.Duration {
	return 10 * time.Minute
}
