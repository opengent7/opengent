package lifecycle

import (
	"context"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

type BackendCostSweeper interface {
	SweepBackendCosts(ctx context.Context, now time.Time) error
}

func (c *Controller) SetBackendCostSweeper(s BackendCostSweeper) { c.backendCosts = s }

const BackendCostSweepInterval = 10 * time.Minute

type BackendCostSweepArgs struct{}

func (BackendCostSweepArgs) Kind() string { return "backend_cost_sweep" }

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

func (w *backendCostSweepWorker) Timeout(*river.Job[BackendCostSweepArgs]) time.Duration {
	return 15 * time.Minute
}
