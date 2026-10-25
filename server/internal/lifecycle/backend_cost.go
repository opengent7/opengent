package lifecycle

import (
	"context"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

// BackendCostSweeper 同步到期外部连接的后端实际费用（第 202 项，由 service 层实现）：只在部署配置
// model_gateway.backend_cost_sync_interval 大于 0、且租户安全策略开启了 record_backend_cost 时读取后端，否则什么也不做。
type BackendCostSweeper interface {
	SweepBackendCosts(ctx context.Context, now time.Time) error
}

// SetBackendCostSweeper 设置后端费用的周期同步（应用组装时注入）。
func (c *Controller) SetBackendCostSweeper(s BackendCostSweeper) { c.backendCosts = s }

// BackendCostSweepInterval 是检查到期后端费用同步的间隔；每个连接的同步间隔由配置 model_gateway.backend_cost_sync_interval 决定
// （按上次同步时间判断到期）。
const BackendCostSweepInterval = 10 * time.Minute

// BackendCostSweepArgs 是后端费用周期同步的周期任务（由 River 的选主节点放入）。
type BackendCostSweepArgs struct{}

// Kind 实现 river.JobArgs。
func (BackendCostSweepArgs) Kind() string { return "backend_cost_sweep" }

// InsertOpts 实现 river.JobArgsWithInsertOpts：不重试，下一个周期会再次检查。
func (BackendCostSweepArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

type backendCostSweepWorker struct {
	river.WorkerDefaults[BackendCostSweepArgs]
	c *Controller
}

func (w *backendCostSweepWorker) Work(ctx context.Context, _ *river.Job[BackendCostSweepArgs]) error {
	if w.c.backendCosts == nil {
		return nil
	}
	return w.c.backendCosts.SweepBackendCosts(ctx, timeNow())
}

// Timeout 覆盖一批（最多 20 个连接，每个经 Gateway 读取最多 30 秒）。
func (w *backendCostSweepWorker) Timeout(*river.Job[BackendCostSweepArgs]) time.Duration {
	return 15 * time.Minute
}
