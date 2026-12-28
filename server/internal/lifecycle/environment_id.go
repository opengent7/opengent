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

const (
	EnvironmentBackfillInterval = 5 * time.Minute
	environmentProbeAttempts    = 8
	environmentProbeTimeout     = 30 * time.Second
)

type EnvironmentProbeArgs struct {
	TenantID   string `json:"tenant_id"`
	InstanceID string `json:"instance_id"`
	RunID      string `json:"run_id"`
}

func (EnvironmentProbeArgs) Kind() string { return "instance_environment_probe" }

func (EnvironmentProbeArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: environmentProbeAttempts, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable,
		rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

type EnvironmentBackfillArgs struct{}

func (EnvironmentBackfillArgs) Kind() string { return "instance_environment_backfill" }

func (EnvironmentBackfillArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByPeriod: EnvironmentBackfillInterval}}
}

func (q *Queue) EnqueueEnvironmentProbe(ctx context.Context, tx pgx.Tx, tenantID, instanceID, runID string) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.InsertTx(ctx, tx, EnvironmentProbeArgs{TenantID: tenantID, InstanceID: instanceID, RunID: runID}, nil); err != nil {
		return fmt.Errorf("enqueue environment probe of %s: %w", instanceID, err)
	}
	return nil
}

func (q *Queue) EnqueueEnvironmentProbes(ctx context.Context, tx pgx.Tx, probes []EnvironmentProbeArgs) error {
	if len(probes) == 0 {
		return nil
	}
	params := make([]river.InsertManyParams, len(probes))
	for i, probe := range probes {
		params[i] = river.InsertManyParams{Args: probe}
	}
	label := fmt.Sprintf("enqueue %d environment probes (%s..%s)", len(probes), probes[0].InstanceID, probes[len(probes)-1].InstanceID)
	if len(probes) == 1 {
		label = fmt.Sprintf("enqueue environment probe of %s", probes[0].InstanceID)
	}
	return q.insertManyTx(ctx, tx, params, label)
}

func (c *Controller) startEnvironmentRun(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, tenantID, instanceID, runID string) (sqlc.AgentInstance, error) {
	cur, err := q.EnterInstanceRunning(ctx, sqlc.EnterInstanceRunningParams{
		TenantID: tenantID, ID: instanceID, RunID: text(runID),
	})
	if err != nil {
		return sqlc.AgentInstance{}, err
	}
	return cur, c.queue.EnqueueEnvironmentProbe(ctx, tx, tenantID, instanceID, runID)
}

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
	client := &runtimeagent.Client{Cert: c.o.PlatformCert, GetClientCertificate: c.o.GetPlatformClientCert, Dial: func(ctx context.Context) (net.Conn, error) {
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

func RecordEnvironmentObservation(ctx context.Context, s Store, tenantID, instanceID, runID, observed string) (status string, written bool, err error) {
	status = domain.EnvironmentIDObserved(envid.ForInstance(instanceID), observed)
	err = s.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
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

const environmentBackfillBatch = 500

func (c *Controller) backfillEnvironment(ctx context.Context) error {
	var afterTenant, afterID string
	for {
		var (
			n          int
			nextTenant string
			nextID     string
		)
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
			if len(rows) == 0 {
				return nil
			}
			probes := make([]EnvironmentProbeArgs, len(rows))
			for i, r := range rows {
				probes[i] = EnvironmentProbeArgs{TenantID: r.TenantID, InstanceID: r.ID, RunID: r.RunID}
			}
			if err := c.queue.EnqueueEnvironmentProbes(ctx, tx, probes); err != nil {
				return err
			}
			last := rows[len(rows)-1]
			nextTenant, nextID = last.TenantID, last.ID
			n = len(rows)
			return nil
		})
		if err != nil || n < environmentBackfillBatch {
			return err
		}
		afterTenant, afterID = nextTenant, nextID
	}
}

type environmentProbeWorker struct {
	river.WorkerDefaults[EnvironmentProbeArgs]
	c *Controller
}

func (w *environmentProbeWorker) Work(ctx context.Context, job *river.Job[EnvironmentProbeArgs]) error {
	return w.c.probeEnvironment(ctx, job.Args)
}

func (*environmentProbeWorker) NextRetry(job *river.Job[EnvironmentProbeArgs]) time.Time {
	d := 5 * time.Second << min(max(job.Attempt-1, 0), 5)
	return timeNow().Add(min(d, 2*time.Minute))
}

func (*environmentProbeWorker) Timeout(*river.Job[EnvironmentProbeArgs]) time.Duration {
	return environmentProbeTimeout + time.Minute
}

type environmentBackfillWorker struct {
	river.WorkerDefaults[EnvironmentBackfillArgs]
	c *Controller
}

func (w *environmentBackfillWorker) Work(ctx context.Context, _ *river.Job[EnvironmentBackfillArgs]) error {
	return w.c.backfillEnvironment(ctx)
}

func (*environmentBackfillWorker) Timeout(*river.Job[EnvironmentBackfillArgs]) time.Duration {
	return 10 * time.Minute
}
