package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"

	"github.com/opengent7/opengent/server/internal/notify"
)

const QueueOperationV2 = "instance_operation_v2"

const QueueCapabilityAutoRestart = "instance_capability_restart_v1"

const QueuePeriodicFast = "periodic_fast_v1"

const QueueImageBuild = "image_build_v1"

const QueuePlatformEgress = "platform_egress_v1"

const platformEgressWorkers = 32

const QueueEvalTrial = "eval_trial_v1"

const evalTrialWorkers = 8

type CapabilityAutoRestartOpArgs struct {
	TenantID    string `json:"tenant_id"`
	OperationID string `json:"operation_id"`
}

func (CapabilityAutoRestartOpArgs) Kind() string { return "instance_capability_restart" }

func (CapabilityAutoRestartOpArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
		Queue:       QueueCapabilityAutoRestart,
		MaxAttempts: 10,
		UniqueOpts:  river.UniqueOpts{ByArgs: true, ByQueue: true},
	}
}

type OperationArgs struct {
	TenantID    string `json:"tenant_id"`
	OperationID string `json:"operation_id"`
}

func (OperationArgs) Kind() string { return "instance_operation" }

var liveOperationJobStates = []rivertype.JobState{
	rivertype.JobStateAvailable,
	rivertype.JobStatePending,
	rivertype.JobStateRetryable,
	rivertype.JobStateRunning,
	rivertype.JobStateScheduled,
}

func (OperationArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
		Queue:       QueueOperationV2,
		MaxAttempts: 10,
		UniqueOpts:  river.UniqueOpts{ByArgs: true, ByQueue: true, ByState: liveOperationJobStates},
	}
}

type PurgeArgs struct {
	TenantID    string    `json:"tenant_id"`
	InstanceID  string    `json:"instance_id"`
	DeleteAfter time.Time `json:"delete_after"`
}

func (PurgeArgs) Kind() string { return "instance_purge" }

func (PurgeArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 25, UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

type IdleSweepArgs struct{}

func (IdleSweepArgs) Kind() string { return "instance_idle_sweep" }

func (IdleSweepArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

const ReclaimCheckInterval = 10 * time.Minute

type ReclaimSweepArgs struct{}

func (ReclaimSweepArgs) Kind() string { return "instance_reclaim_sweep" }

func (ReclaimSweepArgs) InsertOpts() river.InsertOpts { return IdleSweepArgs{}.InsertOpts() }

const SnapshotScheduleInterval = 10 * time.Minute

type SnapshotScheduleArgs struct{}

func (SnapshotScheduleArgs) Kind() string { return "snapshot_schedule_sweep" }

func (SnapshotScheduleArgs) InsertOpts() river.InsertOpts { return IdleSweepArgs{}.InsertOpts() }

const TenantPurgeInterval = 10 * time.Minute

type TenantPurgeArgs struct{}

func (TenantPurgeArgs) Kind() string { return "tenant_purge_sweep" }

func (TenantPurgeArgs) InsertOpts() river.InsertOpts { return IdleSweepArgs{}.InsertOpts() }

const BreakGlassCheckInterval = time.Minute

type BreakGlassSweepArgs struct{}

func (BreakGlassSweepArgs) Kind() string { return "break_glass_sweep" }

func (BreakGlassSweepArgs) InsertOpts() river.InsertOpts { return IdleSweepArgs{}.InsertOpts() }

const EphemeralLeaseSweepInterval = time.Minute

type EphemeralLeaseSweepArgs struct{}

func (EphemeralLeaseSweepArgs) Kind() string { return "ephemeral_lease_sweep" }

func (EphemeralLeaseSweepArgs) InsertOpts() river.InsertOpts {
	return IdleSweepArgs{}.InsertOpts()
}

const EvalTrialDriveSweepInterval = time.Minute

type EvalTrialDriveArgs struct {
	TenantID string `json:"tenant_id"`
	TrialID  string `json:"trial_id"`
}

func (EvalTrialDriveArgs) Kind() string { return "eval_trial_drive" }

func (EvalTrialDriveArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
		Queue:       QueueEvalTrial,
		MaxAttempts: 5,
		UniqueOpts: river.UniqueOpts{
			ByArgs:  true,
			ByQueue: true,
			ByState: liveOperationJobStates,
		},
	}
}

type EvalTrialDriveSweepArgs struct{}

func (EvalTrialDriveSweepArgs) Kind() string { return "eval_trial_drive_sweep" }

func (EvalTrialDriveSweepArgs) InsertOpts() river.InsertOpts {
	return IdleSweepArgs{}.InsertOpts()
}

func (q *Queue) EnqueueEvalTrialDriveTx(ctx context.Context, tx pgx.Tx, tenantID, trialID string) error {
	return q.insertTx(ctx, tx, EvalTrialDriveArgs{TenantID: tenantID, TrialID: trialID}, nil, "enqueue eval trial drive "+trialID)
}

func (q *Queue) EnqueueEvalTrialDrive(ctx context.Context, tenantID, trialID string) error {
	return q.insert(ctx, EvalTrialDriveArgs{TenantID: tenantID, TrialID: trialID}, nil, "enqueue eval trial drive "+trialID)
}

const UsageRollupInterval = 10 * time.Minute

type UsageRollupArgs struct{}

func (UsageRollupArgs) Kind() string { return "usage_rollup" }

func (UsageRollupArgs) InsertOpts() river.InsertOpts { return IdleSweepArgs{}.InsertOpts() }

const ModelSyncSweepInterval = 10 * time.Minute

const ModelProviderTestSweepInterval = 10 * time.Minute

type ModelProviderTestSweepArgs struct{}

func (ModelProviderTestSweepArgs) Kind() string { return "model_provider_test_sweep" }

func (ModelProviderTestSweepArgs) InsertOpts() river.InsertOpts { return IdleSweepArgs{}.InsertOpts() }

type ModelSyncSweepArgs struct{}

func (ModelSyncSweepArgs) Kind() string { return "model_sync_sweep" }

func (ModelSyncSweepArgs) InsertOpts() river.InsertOpts { return IdleSweepArgs{}.InsertOpts() }

const (
	SubscriptionSigninSweepInterval       = 5 * time.Second
	SubscriptionTokenRefreshSweepInterval = time.Minute
	SubscriptionQuotaSweepInterval        = time.Minute
)

type SubscriptionSigninSweepArgs struct{}

func (SubscriptionSigninSweepArgs) Kind() string { return "subscription_signin_sweep" }

func (SubscriptionSigninSweepArgs) InsertOpts() river.InsertOpts {
	opts := IdleSweepArgs{}.InsertOpts()
	opts.Queue = QueuePeriodicFast
	return opts
}

type SubscriptionTokenRefreshSweepArgs struct{}

func (SubscriptionTokenRefreshSweepArgs) Kind() string { return "subscription_token_refresh_sweep" }

func (SubscriptionTokenRefreshSweepArgs) InsertOpts() river.InsertOpts {
	return IdleSweepArgs{}.InsertOpts()
}

type SubscriptionQuotaSweepArgs struct{}

func (SubscriptionQuotaSweepArgs) Kind() string { return "subscription_quota_sweep" }

func (SubscriptionQuotaSweepArgs) InsertOpts() river.InsertOpts { return IdleSweepArgs{}.InsertOpts() }

const ImageGCInterval = time.Hour

type ImageGCArgs struct{}

func (ImageGCArgs) Kind() string { return "image_gc" }

func (ImageGCArgs) InsertOpts() river.InsertOpts { return IdleSweepArgs{}.InsertOpts() }

const ImageBuildSweepInterval = 15 * time.Second

type ImageBuildSweepArgs struct{}

func (ImageBuildSweepArgs) Kind() string { return "image_build_sweep" }

// external: River v0.49 requires UniqueOpts to include running state, which would drop image build triggers enqueued mid-sweep.
func (ImageBuildSweepArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueueImageBuild, MaxAttempts: 1}
}

func (q *Queue) EnqueueImageBuildSweepNow(ctx context.Context) error {
	return q.insert(ctx, ImageBuildSweepArgs{}, nil, "enqueue image build sweep")
}

const AgentArtifactSweepInterval = time.Minute

type AgentArtifactSweepArgs struct{}

func (AgentArtifactSweepArgs) Kind() string { return "agent_artifact_sweep" }

func (AgentArtifactSweepArgs) InsertOpts() river.InsertOpts { return ImageGCArgs{}.InsertOpts() }

func (q *Queue) EnqueueAgentArtifactSweepNow(ctx context.Context) error {
	return q.insert(ctx, AgentArtifactSweepArgs{}, nil, "enqueue agent artifact sweep")
}

const AgentArtifactGCInterval = 6 * time.Hour

type AgentArtifactGCArgs struct{}

func (AgentArtifactGCArgs) Kind() string { return "agent_artifact_gc" }

func (AgentArtifactGCArgs) InsertOpts() river.InsertOpts { return ImageGCArgs{}.InsertOpts() }

const AgentVersionSyncInterval = 6 * time.Hour

type AgentVersionSyncArgs struct{}

func (AgentVersionSyncArgs) Kind() string { return "agent_version_sync" }

func (AgentVersionSyncArgs) InsertOpts() river.InsertOpts { return ImageGCArgs{}.InsertOpts() }

const CapabilitySyncInterval = 15 * time.Minute

type CapabilitySyncArgs struct {
	TenantID   string `json:"tenant_id"`
	InstanceID string `json:"instance_id,omitempty"`
}

func (CapabilitySyncArgs) Kind() string { return "capability_sync" }

func (CapabilitySyncArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 3} }

func periodicCapabilitySyncJob() (river.JobArgs, *river.InsertOpts) {
	return CapabilitySyncArgs{}, &river.InsertOpts{UniqueOpts: river.UniqueOpts{ByArgs: true, ByQueue: true, ByState: liveOperationJobStates}}
}

const insertManyChunkSize = 500

func (q *Queue) EnqueueCapabilitySync(ctx context.Context, tx pgx.Tx, tenantID, instanceID string) error {
	return q.insertTx(ctx, tx, CapabilitySyncArgs{TenantID: tenantID, InstanceID: instanceID}, nil, "enqueue capability sync")
}

func (q *Queue) EnqueueCapabilitySyncManyTx(ctx context.Context, tx pgx.Tx, items []CapabilitySyncArgs) error {
	if len(items) == 0 {
		return nil
	}
	params := make([]river.InsertManyParams, len(items))
	for i, item := range items {
		params[i] = river.InsertManyParams{Args: item}
	}
	return q.insertManyTx(ctx, tx, params, "enqueue capability sync")
}

type CapabilityDrainReleaseArgs struct {
	TenantID    string `json:"tenant_id"`
	InstanceID  string `json:"instance_id"`
	RunOpID     string `json:"run_op_id"`
	Holder      string `json:"holder"`
	RestartOpID string `json:"restart_op_id,omitempty"`
}

func (CapabilityDrainReleaseArgs) Kind() string { return "capability_drain_release" }

func (CapabilityDrainReleaseArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
		Queue:       QueueCapabilityAutoRestart,
		MaxAttempts: 25,
		UniqueOpts: river.UniqueOpts{
			ByArgs:  true,
			ByQueue: true,
			ByState: liveOperationJobStates,
		},
	}
}

func (q *Queue) EnqueueCapabilityDrainRelease(ctx context.Context, args CapabilityDrainReleaseArgs) error {
	return q.insert(ctx, args, nil, "enqueue capability drain release")
}

func (q *Queue) EnqueueCapabilityDrainReleaseTx(ctx context.Context, tx pgx.Tx, args CapabilityDrainReleaseArgs) error {
	return q.insertTx(ctx, tx, args, nil, "enqueue capability drain release")
}

func (q *Queue) EnqueueCapabilityDrainReleaseManyTx(ctx context.Context, tx pgx.Tx, items []CapabilityDrainReleaseArgs) error {
	if len(items) == 0 {
		return nil
	}
	params := make([]river.InsertManyParams, len(items))
	for i, item := range items {
		params[i] = river.InsertManyParams{Args: item}
	}
	return q.insertManyTx(ctx, tx, params, "enqueue capability drain release")
}

type EgressSyncArgs struct{}

func (EgressSyncArgs) Kind() string { return "egress_sync" }

func (EgressSyncArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueuePeriodicFast, MaxAttempts: 3}
}

type PlatformEgressSyncArgs struct{}

func (PlatformEgressSyncArgs) Kind() string { return "platform_egress_sync" }

// external: River v0.49 requires UniqueOpts to include running state, which would drop policy revocations enqueued mid-run.
// 改由 platformEgressSyncWorker 在独立 QueuePlatformEgress 队列消费前合并等待队列，并按实例扇出 PlatformInstanceEgressSyncArgs 并发执行。
func (PlatformEgressSyncArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueuePlatformEgress, MaxAttempts: 3}
}

type PlatformInstanceEgressSyncArgs struct {
	TenantID   string `json:"tenant_id"`
	InstanceID string `json:"instance_id"`
}

func (PlatformInstanceEgressSyncArgs) Kind() string { return "platform_instance_egress_sync" }

func (PlatformInstanceEgressSyncArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueuePlatformEgress, MaxAttempts: 5}
}

func (q *Queue) EnqueuePlatformEgressSyncNow(ctx context.Context) error {
	return q.insert(ctx, PlatformEgressSyncArgs{}, nil, "enqueue platform egress sync")
}

const EgressSyncInterval = 30 * time.Second

func (q *Queue) EnqueueEgressSync(ctx context.Context, tx pgx.Tx) error {
	return q.insertTx(ctx, tx, EgressSyncArgs{}, nil, "enqueue egress sync")
}

func (q *Queue) EnqueueEgressSyncNow(ctx context.Context) error {
	return q.insert(ctx, EgressSyncArgs{}, nil, "enqueue egress sync")
}

type EgressExpiryArgs struct {
	TenantID  string    `json:"tenant_id"`
	RuleID    string    `json:"rule_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (EgressExpiryArgs) Kind() string { return "egress_rule_expiry_notice" }

func (EgressExpiryArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 5, UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

func (q *Queue) ScheduleEgressExpiryNotice(ctx context.Context, tx pgx.Tx, tenantID, ruleID string, expiresAt, now time.Time) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if expiresAt.Sub(now) < time.Hour {
		return nil
	}
	at := expiresAt.Add(-24 * time.Hour)
	if at.Before(now) {
		at = now
	}
	args := EgressExpiryArgs{TenantID: tenantID, RuleID: ruleID, ExpiresAt: expiresAt.UTC()}
	return q.insertTx(ctx, tx, args, &river.InsertOpts{ScheduledAt: at}, "schedule expiry notice of "+ruleID)
}

type ModelGatewayOperationArgs struct {
	TenantID    string `json:"tenant_id"`
	OperationID string `json:"operation_id"`
}

func (ModelGatewayOperationArgs) Kind() string { return "model_gateway_operation" }

func (ModelGatewayOperationArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 10, UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

func (q *Queue) EnqueueModelGatewayOperation(ctx context.Context, tx pgx.Tx, tenantID, operationID string) error {
	return q.insertTx(ctx, tx, ModelGatewayOperationArgs{TenantID: tenantID, OperationID: operationID}, nil, "enqueue model gateway operation "+operationID)
}

const (
	operationQueueFetchCooldown      = 25 * time.Millisecond
	operationQueueFetchPollInterval  = 200 * time.Millisecond
	backgroundQueueFetchPollInterval = 2 * time.Second
)

type Queue struct {
	client *river.Client[pgx.Tx]
	pool   *pgxpool.Pool
	logger *slog.Logger
}

func (q *Queue) WakeOperation(ctx context.Context, operationID string) {
	if q == nil || q.pool == nil || operationID == "" {
		return
	}
	wctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	const wakeSQL = `
WITH woken AS (
	UPDATE river_job
	SET state = 'available',
	    scheduled_at = NOW()
	WHERE kind = ANY($1)
	  AND state IN ('available', 'scheduled')
	  AND scheduled_at > NOW()
	  AND args @> jsonb_build_object('operation_id', $2::text)
	RETURNING queue
)
SELECT count(pg_notify('river_insert', json_build_object('queue', queue)::text))
FROM (SELECT DISTINCT queue FROM woken) q`
	var notified int
	if err := q.pool.QueryRow(wctx, wakeSQL, []string{OperationArgs{}.Kind(), CapabilityAutoRestartOpArgs{}.Kind()}, operationID).Scan(&notified); err != nil {
		if q.logger != nil {
			q.logger.DebugContext(wctx, "wake lifecycle operation job", "operation_id", operationID, "error", err)
		}
	}
}

var ErrQueueNotStarted = errors.New("lifecycle queue is not started")

func (q *Queue) insert(ctx context.Context, args river.JobArgs, opts *river.InsertOpts, label string) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.Insert(ctx, args, opts); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	return nil
}

func (q *Queue) insertTx(ctx context.Context, tx pgx.Tx, args river.JobArgs, opts *river.InsertOpts, label string) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.InsertTx(ctx, tx, args, opts); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	return nil
}

func (q *Queue) insertMany(ctx context.Context, params []river.InsertManyParams, label string) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if len(params) == 0 {
		return nil
	}
	for start := 0; start < len(params); start += insertManyChunkSize {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
		end := min(start+insertManyChunkSize, len(params))
		if _, err := q.client.InsertMany(ctx, params[start:end]); err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
	}
	return nil
}

func (q *Queue) insertManyTx(ctx context.Context, tx pgx.Tx, params []river.InsertManyParams, label string) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if len(params) == 0 {
		return nil
	}
	for start := 0; start < len(params); start += insertManyChunkSize {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
		end := min(start+insertManyChunkSize, len(params))
		if _, err := q.client.InsertManyTx(ctx, tx, params[start:end]); err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
	}
	return nil
}

func (q *Queue) EnqueueOperation(ctx context.Context, tx pgx.Tx, tenantID, operationID string) error {
	return q.insertTx(ctx, tx, OperationArgs{TenantID: tenantID, OperationID: operationID}, nil, "enqueue operation "+operationID)
}

type OperationJobState struct {
	Live            bool
	DeadCount       int64
	LastFinalizedAt time.Time
}

func (q *Queue) OperationJobState(ctx context.Context, tx pgx.Tx, tenantID, operationID string) (OperationJobState, error) {
	if q == nil || (tx == nil && q.pool == nil) {
		return OperationJobState{}, ErrQueueNotStarted
	}
	const querySQL = `
SELECT
	COALESCE(bool_or(state IN ('available', 'pending', 'retryable', 'running', 'scheduled')), false) AS live,
	count(*) FILTER (WHERE state IN ('discarded', 'cancelled', 'completed'))::bigint AS dead_count,
	max(finalized_at) FILTER (WHERE state IN ('discarded', 'cancelled', 'completed')) AS last_finalized_at
FROM river_job
WHERE kind = $1
  AND args @> jsonb_build_object('tenant_id', $2::text, 'operation_id', $3::text)`
	var (
		st            OperationJobState
		lastFinalized pgtype.Timestamptz
		row           pgx.Row
	)
	if tx != nil {
		row = tx.QueryRow(ctx, querySQL, OperationArgs{}.Kind(), tenantID, operationID)
	} else {
		row = q.pool.QueryRow(ctx, querySQL, OperationArgs{}.Kind(), tenantID, operationID)
	}
	if err := row.Scan(&st.Live, &st.DeadCount, &lastFinalized); err != nil {
		return OperationJobState{}, fmt.Errorf("query river job state for operation %s: %w", operationID, err)
	}
	if lastFinalized.Valid {
		st.LastFinalizedAt = lastFinalized.Time
	}
	return st, nil
}

func (q *Queue) ReenqueueOperation(ctx context.Context, tx pgx.Tx, tenantID, operationID string) (bool, error) {
	if q == nil || q.client == nil {
		return false, ErrQueueNotStarted
	}
	const clearCompletedUniqueSQL = `
UPDATE river_job
SET unique_states = NULL
WHERE kind = $1
  AND queue = $2
  AND args @> jsonb_build_object('tenant_id', $3::text, 'operation_id', $4::text)
  AND state = 'completed'
  AND unique_states IS NOT NULL`
	if _, err := tx.Exec(ctx, clearCompletedUniqueSQL, OperationArgs{}.Kind(), QueueOperationV2, tenantID, operationID); err != nil {
		return false, fmt.Errorf("clear completed unique mask for operation %s: %w", operationID, err)
	}
	opts := OperationArgs{}.InsertOpts()
	opts.UniqueOpts.ByState = liveOperationJobStates
	res, err := q.client.InsertTx(ctx, tx, OperationArgs{TenantID: tenantID, OperationID: operationID}, &opts)
	if err != nil {
		return false, fmt.Errorf("reenqueue operation %s: %w", operationID, err)
	}
	return !res.UniqueSkippedAsDuplicate, nil
}

func (q *Queue) EnqueueCapabilityAutoRestartOperation(ctx context.Context, tx pgx.Tx, tenantID, operationID string) error {
	return q.insertTx(ctx, tx, CapabilityAutoRestartOpArgs{TenantID: tenantID, OperationID: operationID}, nil, "enqueue capability auto-restart operation "+operationID)
}

func (q *Queue) SchedulePurge(ctx context.Context, tx pgx.Tx, tenantID, instanceID string, at time.Time) error {
	args := PurgeArgs{TenantID: tenantID, InstanceID: instanceID, DeleteAfter: at.UTC()}
	return q.insertTx(ctx, tx, args, &river.InsertOpts{ScheduledAt: at}, "schedule purge of "+instanceID)
}

// external: River producer refreshes river_queue.updated_at every 10m by default, so allow 2.5x before reporting degraded.
const QueueHeartbeatStaleThreshold = 25 * time.Minute

var drainV2HolderSweepInterval = 2 * time.Second

type Runner struct {
	client     *river.Client[pgx.Tx]
	controller *Controller
	hasWorkers bool
	started    atomic.Bool

	drainMu     sync.Mutex
	drainCancel context.CancelFunc
	drainDone   chan struct{}
}

func (r *Runner) Stop(ctx context.Context) error {
	r.started.Store(false)
	r.drainMu.Lock()
	cancel := r.drainCancel
	done := r.drainDone
	r.drainCancel = nil
	r.drainDone = nil
	r.drainMu.Unlock()
	if cancel != nil {
		cancel()
		if done != nil {
			select {
			case <-done:
			case <-ctx.Done():
			}
		}
	}
	return r.client.Stop(ctx)
}

func (r *Runner) QueueStatus(ctx context.Context, now time.Time) string {
	if r == nil || r.client == nil {
		return "unknown"
	}
	qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	q, err := r.client.QueueGet(qctx, river.QueueDefault)
	return evalQueueStatus(q, err, r.hasWorkers && r.started.Load(), now)
}

func evalQueueStatus(q *rivertype.Queue, err error, activeLocalWorker bool, now time.Time) string {
	if errors.Is(err, rivertype.ErrNotFound) {
		if activeLocalWorker {
			return "ok"
		}
		return "unknown"
	}
	if err != nil || q == nil || q.PausedAt != nil {
		return "degraded"
	}
	if !q.UpdatedAt.IsZero() && now.Sub(q.UpdatedAt) > QueueHeartbeatStaleThreshold {
		if !activeLocalWorker {
			return "unknown"
		}
		return "degraded"
	}
	return "ok"
}

func lifecycleQueueConfigs(workers int, opts Options) map[string]river.QueueConfig {
	if workers <= 0 {
		return nil
	}
	fetchCooldown := operationQueueFetchCooldown
	opFetchPoll := operationQueueFetchPollInterval
	bgFetchPoll := backgroundQueueFetchPollInterval
	defaultQueueCfg := river.QueueConfig{}
	if opts.FetchPollInterval > 0 {
		opFetchPoll = opts.FetchPollInterval
		bgFetchPoll = opts.FetchPollInterval
		fetchCooldown = min(operationQueueFetchCooldown, opts.FetchPollInterval)
		defaultQueueCfg.FetchCooldown = fetchCooldown
		defaultQueueCfg.FetchPollInterval = opts.FetchPollInterval
	}
	if opts.DrainV2Only {
		v2Workers, capWorkers := splitDrainV2Workers(workers)
		return map[string]river.QueueConfig{
			QueueOperationV2:           {MaxWorkers: v2Workers, FetchCooldown: fetchCooldown, FetchPollInterval: opFetchPoll},
			QueueCapabilityAutoRestart: {MaxWorkers: capWorkers, FetchCooldown: fetchCooldown, FetchPollInterval: opFetchPoll},
		}
	}
	defaultWorkers, fastWorkers, imageBuildWorkers, v2Workers, capWorkers := splitLifecycleWorkers(workers)
	defaultQueueCfg.MaxWorkers = defaultWorkers
	return map[string]river.QueueConfig{
		river.QueueDefault:         defaultQueueCfg,
		QueuePeriodicFast:          {MaxWorkers: fastWorkers, FetchCooldown: fetchCooldown, FetchPollInterval: bgFetchPoll},
		QueueImageBuild:            {MaxWorkers: imageBuildWorkers, FetchCooldown: fetchCooldown, FetchPollInterval: bgFetchPoll},
		QueuePlatformEgress:        {MaxWorkers: platformEgressWorkers, FetchCooldown: fetchCooldown, FetchPollInterval: bgFetchPoll},
		QueueEvalTrial:             {MaxWorkers: evalTrialWorkers, FetchCooldown: fetchCooldown, FetchPollInterval: bgFetchPoll},
		QueueTargetMigrationV1:     {MaxWorkers: targetMigrationWorkers, FetchCooldown: fetchCooldown, FetchPollInterval: bgFetchPoll},
		QueueOperationV2:           {MaxWorkers: v2Workers, FetchCooldown: fetchCooldown, FetchPollInterval: opFetchPoll},
		QueueCapabilityAutoRestart: {MaxWorkers: capWorkers, FetchCooldown: fetchCooldown, FetchPollInterval: opFetchPoll},
	}
}

func newRiverConfig(pool *pgxpool.Pool, c *Controller, workers int, logger *slog.Logger) *river.Config {
	ws := river.NewWorkers()
	river.AddWorker(ws, &operationWorker{c: c})
	river.AddWorker(ws, &capabilityAutoRestartOpWorker{c: c})
	river.AddWorker(ws, &purgeWorker{c: c})
	river.AddWorker(ws, &idleSweepWorker{c: c})
	river.AddWorker(ws, &reclaimSweepWorker{c: c})
	river.AddWorker(ws, &breakGlassSweepWorker{c: c})
	river.AddWorker(ws, &ephemeralLeaseSweepWorker{c: c})
	river.AddWorker(ws, &evalTrialDriveWorker{c: c})
	river.AddWorker(ws, &evalTrialDriveSweepWorker{c: c})
	river.AddWorker(ws, &targetMigrationWorker{c: c})
	river.AddWorker(ws, &targetMigrationSweepWorker{c: c})
	river.AddWorker(ws, &failedSnapshotCleanupSweepWorker{c: c})
	river.AddWorker(ws, &tenantPurgeWorker{c: c})
	river.AddWorker(ws, &snapshotScheduleWorker{c: c})
	river.AddWorker(ws, &runtimeRolloutWorker{c: c})
	river.AddWorker(ws, &runtimeVerificationWorker{c: c})
	river.AddWorker(ws, &egressSyncWorker{c: c, pool: pool})
	river.AddWorker(ws, &platformEgressSyncWorker{c: c, pool: pool})
	river.AddWorker(ws, &platformInstanceEgressSyncWorker{c: c})
	river.AddWorker(ws, &egressExpiryWorker{c: c})
	river.AddWorker(ws, &usageRollupWorker{c: c})
	river.AddWorker(ws, &capabilitySyncWorker{c: c})
	river.AddWorker(ws, &capabilityDrainReleaseWorker{c: c})
	river.AddWorker(ws, &modelSyncSweepWorker{c: c})
	river.AddWorker(ws, &subscriptionSigninSweepWorker{c: c})
	river.AddWorker(ws, &subscriptionTokenRefreshSweepWorker{c: c})
	river.AddWorker(ws, &subscriptionQuotaSweepWorker{c: c})
	river.AddWorker(ws, &modelProviderTestSweepWorker{c: c})
	river.AddWorker(ws, &modelGatewayOperationWorker{c: c})
	river.AddWorker(ws, &imageGCWorker{c: c})
	river.AddWorker(ws, &imageBuildSweepWorker{c: c})
	river.AddWorker(ws, &sandboxSessionWorker{c: c})
	river.AddWorker(ws, &agentArtifactSweepWorker{c: c})
	river.AddWorker(ws, &backendCostSweepWorker{c: c})
	river.AddWorker(ws, &agentArtifactGCWorker{c: c})
	river.AddWorker(ws, &agentVersionSyncWorker{c: c})
	river.AddWorker(ws, &environmentProbeWorker{c: c})
	river.AddWorker(ws, &environmentBackfillWorker{c: c})
	river.AddWorker(ws, &alertDeliverWorker{c: c})
	cfg := &river.Config{
		Logger:  logger,
		Workers: ws,
	}
	if workers > 0 {
		cfg.Queues = lifecycleQueueConfigs(workers, c.o)
		if !c.o.DrainV2Only {
			cfg.PeriodicJobs = []*river.PeriodicJob{river.NewPeriodicJob(
				river.PeriodicInterval(c.o.IdleCheckInterval),
				func() (river.JobArgs, *river.InsertOpts) { return IdleSweepArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(ReclaimCheckInterval),
				func() (river.JobArgs, *river.InsertOpts) { return ReclaimSweepArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(time.Minute),
				func() (river.JobArgs, *river.InsertOpts) { return RuntimeVerificationSweepArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(RuntimeRolloutInterval),
				func() (river.JobArgs, *river.InsertOpts) { return RuntimeRolloutSweepArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(SnapshotScheduleInterval),
				func() (river.JobArgs, *river.InsertOpts) { return SnapshotScheduleArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(TenantPurgeInterval),
				func() (river.JobArgs, *river.InsertOpts) { return TenantPurgeArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(BreakGlassCheckInterval),
				func() (river.JobArgs, *river.InsertOpts) { return BreakGlassSweepArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(EphemeralLeaseSweepInterval),
				func() (river.JobArgs, *river.InsertOpts) { return EphemeralLeaseSweepArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(EvalTrialDriveSweepInterval),
				func() (river.JobArgs, *river.InsertOpts) { return EvalTrialDriveSweepArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(TargetMigrationSweepInterval),
				func() (river.JobArgs, *river.InsertOpts) { return TargetMigrationSweepArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(FailedSnapshotCleanupSweepInterval),
				func() (river.JobArgs, *river.InsertOpts) { return FailedSnapshotCleanupSweepArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(EgressSyncInterval),
				func() (river.JobArgs, *river.InsertOpts) { return EgressSyncArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(EgressSyncInterval),
				func() (river.JobArgs, *river.InsertOpts) { return PlatformEgressSyncArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(CapabilitySyncInterval),
				periodicCapabilitySyncJob,
				&river.PeriodicJobOpts{RunOnStart: true},
			), river.NewPeriodicJob(
				river.PeriodicInterval(UsageRollupInterval),
				func() (river.JobArgs, *river.InsertOpts) { return UsageRollupArgs{}, nil },
				&river.PeriodicJobOpts{RunOnStart: true},
			), river.NewPeriodicJob(
				river.PeriodicInterval(ModelSyncSweepInterval),
				func() (river.JobArgs, *river.InsertOpts) { return ModelSyncSweepArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(SubscriptionSigninSweepInterval),
				func() (river.JobArgs, *river.InsertOpts) { return SubscriptionSigninSweepArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(SubscriptionTokenRefreshSweepInterval),
				func() (river.JobArgs, *river.InsertOpts) { return SubscriptionTokenRefreshSweepArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(SubscriptionQuotaSweepInterval),
				func() (river.JobArgs, *river.InsertOpts) { return SubscriptionQuotaSweepArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(ModelProviderTestSweepInterval),
				func() (river.JobArgs, *river.InsertOpts) { return ModelProviderTestSweepArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(ImageGCInterval),
				func() (river.JobArgs, *river.InsertOpts) { return ImageGCArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(ImageBuildSweepInterval),
				func() (river.JobArgs, *river.InsertOpts) { return ImageBuildSweepArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(SandboxSessionInterval),
				func() (river.JobArgs, *river.InsertOpts) { return SandboxSessionSweepArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(AgentArtifactSweepInterval),
				func() (river.JobArgs, *river.InsertOpts) { return AgentArtifactSweepArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(BackendCostSweepInterval),
				func() (river.JobArgs, *river.InsertOpts) { return BackendCostSweepArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(AgentArtifactGCInterval),
				func() (river.JobArgs, *river.InsertOpts) { return AgentArtifactGCArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(AgentVersionSyncInterval),
				func() (river.JobArgs, *river.InsertOpts) { return AgentVersionSyncArgs{}, nil },
				nil,
			), river.NewPeriodicJob(
				river.PeriodicInterval(EnvironmentBackfillInterval),
				func() (river.JobArgs, *river.InsertOpts) { return EnvironmentBackfillArgs{}, nil },
				&river.PeriodicJobOpts{RunOnStart: true},
			)}
		}
	}
	return cfg
}

func NewQueue(pool *pgxpool.Pool, c *Controller, workers int, logger *slog.Logger) (*Queue, *Runner, error) {
	cfg := newRiverConfig(pool, c, workers, logger)
	client, err := river.NewClient(riverpgxv5.New(pool), cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("create river client: %w", err)
	}
	q := &Queue{client: client, pool: pool, logger: logger}
	c.queue = q
	return q, &Runner{client: client, controller: c, hasWorkers: workers > 0}, nil
}

func (r *Runner) Start(ctx context.Context) error {
	if err := r.client.Start(ctx); err != nil {
		return err
	}
	r.started.Store(true)
	if r.controller != nil && r.controller.o.DrainV2Only {
		r.startDrainHolderLoop(ctx)
	}
	return nil
}

func (r *Runner) startDrainHolderLoop(startCtx context.Context) {
	r.drainMu.Lock()
	if r.drainCancel != nil {
		r.drainMu.Unlock()
		return
	}
	loopCtx, cancel := context.WithCancel(context.WithoutCancel(startCtx))
	done := make(chan struct{})
	r.drainCancel = cancel
	r.drainDone = done
	r.drainMu.Unlock()

	wait := r.controller.scheduleCapabilityDrainHoldersForDrain(startCtx)
	go func() {
		defer close(done)
		timer := time.NewTimer(wait)
		defer timer.Stop()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-timer.C:
				nextWait := r.controller.scheduleCapabilityDrainHoldersForDrain(loopCtx)
				timer.Reset(nextWait)
			}
		}
	}()
}

type operationWorker struct {
	river.WorkerDefaults[OperationArgs]
	c *Controller
}

func splitLifecycleWorkers(workers int) (defaultWorkers, fastWorkers, imageBuildWorkers, v2Workers, capRestartWorkers int) {
	if workers <= 4 {
		return 1, 1, 1, 1, 1
	}
	fastWorkers = max(1, workers/8)
	imageBuildWorkers = 1
	capRestartWorkers = max(1, workers/8)
	defaultWorkers = max(1, workers/4-fastWorkers)
	v2Workers = max(1, workers-defaultWorkers-fastWorkers-imageBuildWorkers-capRestartWorkers)
	return defaultWorkers, fastWorkers, imageBuildWorkers, v2Workers, capRestartWorkers
}

func splitDrainV2Workers(workers int) (v2Workers, capRestartWorkers int) {
	if workers <= 1 {
		return 1, 1
	}
	capRestartWorkers = max(1, workers/4)
	return max(1, workers-capRestartWorkers), capRestartWorkers
}

func (q *Queue) CompleteOperationJobTx(ctx context.Context, tx pgx.Tx, job *river.Job[OperationArgs]) error {
	if _, err := river.ClientFromContextSafely[pgx.Tx](ctx); err == nil {
		_, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job)
		return err
	}
	params := riverdriver.JobSetStateCompleted(job.ID, time.Now().UTC(), nil)
	rows, err := q.client.Pilot().JobSetStateIfRunningMany(ctx, q.client.Driver().UnwrapExecutor(tx), &riverdriver.JobSetStateIfRunningManyParams{
		ID:              []int64{params.ID},
		Attempt:         []*int{params.Attempt},
		ErrData:         [][]byte{params.ErrData},
		FinalizedAt:     []*time.Time{params.FinalizedAt},
		MetadataDoMerge: []bool{false},
		MetadataUpdates: [][]byte{nil},
		ScheduledAt:     []*time.Time{params.ScheduledAt},
		State:           []rivertype.JobState{params.State},
	})
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return rivertype.ErrNotFound
	}
	return nil
}

func (w *operationWorker) Work(ctx context.Context, job *river.Job[OperationArgs]) error {
	if job.Queue != QueueOperationV2 {
		return w.c.handoffOperationToV2(ctx, job)
	}
	return w.c.Advance(ctx, job.Args.TenantID, job.Args.OperationID)
}

func (w *operationWorker) Timeout(*river.Job[OperationArgs]) time.Duration {
	return runtimeConfigureTimeout + 2*time.Minute
}

type capabilityAutoRestartOpWorker struct {
	river.WorkerDefaults[CapabilityAutoRestartOpArgs]
	c *Controller
}

func (w *capabilityAutoRestartOpWorker) Work(ctx context.Context, job *river.Job[CapabilityAutoRestartOpArgs]) error {
	return w.c.Advance(ctx, job.Args.TenantID, job.Args.OperationID)
}

func (w *capabilityAutoRestartOpWorker) Timeout(*river.Job[CapabilityAutoRestartOpArgs]) time.Duration {
	return runtimeConfigureTimeout + 2*time.Minute
}

type purgeWorker struct {
	river.WorkerDefaults[PurgeArgs]
	c *Controller
}

func (w *purgeWorker) Work(ctx context.Context, job *river.Job[PurgeArgs]) error {
	return w.c.Purge(ctx, job.Args.TenantID, job.Args.InstanceID)
}

type idleSweepWorker struct {
	river.WorkerDefaults[IdleSweepArgs]
	c *Controller
}

func (w *idleSweepWorker) Work(ctx context.Context, _ *river.Job[IdleSweepArgs]) error {
	return w.c.sweepIdle(ctx)
}

func (w *idleSweepWorker) Timeout(*river.Job[IdleSweepArgs]) time.Duration { return 5 * time.Minute }

type reclaimSweepWorker struct {
	river.WorkerDefaults[ReclaimSweepArgs]
	c *Controller
}

func (w *reclaimSweepWorker) Work(ctx context.Context, _ *river.Job[ReclaimSweepArgs]) error {
	return w.c.sweepReclaim(ctx)
}

func (w *reclaimSweepWorker) Timeout(*river.Job[ReclaimSweepArgs]) time.Duration {
	return 10 * time.Minute
}

type snapshotScheduleWorker struct {
	river.WorkerDefaults[SnapshotScheduleArgs]
	c *Controller
}

func (w *snapshotScheduleWorker) Work(ctx context.Context, _ *river.Job[SnapshotScheduleArgs]) error {
	return w.c.sweepSnapshots(ctx)
}

func (w *snapshotScheduleWorker) Timeout(*river.Job[SnapshotScheduleArgs]) time.Duration {
	return 10 * time.Minute
}

type tenantPurgeWorker struct {
	river.WorkerDefaults[TenantPurgeArgs]
	c *Controller
}

func (w *tenantPurgeWorker) Work(ctx context.Context, _ *river.Job[TenantPurgeArgs]) error {
	return w.c.sweepTenantDeletions(ctx)
}

func (w *tenantPurgeWorker) Timeout(*river.Job[TenantPurgeArgs]) time.Duration {
	return 10 * time.Minute
}

type breakGlassSweepWorker struct {
	river.WorkerDefaults[BreakGlassSweepArgs]
	c *Controller
}

func (w *breakGlassSweepWorker) Work(ctx context.Context, _ *river.Job[BreakGlassSweepArgs]) error {
	return w.c.sweepBreakGlass(ctx)
}

func (w *breakGlassSweepWorker) Timeout(*river.Job[BreakGlassSweepArgs]) time.Duration {
	return 5 * time.Minute
}

type ephemeralLeaseSweepWorker struct {
	river.WorkerDefaults[EphemeralLeaseSweepArgs]
	c *Controller
}

func (w *ephemeralLeaseSweepWorker) Work(ctx context.Context, _ *river.Job[EphemeralLeaseSweepArgs]) error {
	return w.c.sweepEphemeralLeases(ctx)
}

func (w *ephemeralLeaseSweepWorker) Timeout(*river.Job[EphemeralLeaseSweepArgs]) time.Duration {
	return 5 * time.Minute
}

type evalTrialDriveWorker struct {
	river.WorkerDefaults[EvalTrialDriveArgs]
	c *Controller
}

func (w *evalTrialDriveWorker) Work(ctx context.Context, job *river.Job[EvalTrialDriveArgs]) error {
	if w.c.evalTrialDriver == nil {
		return nil
	}
	retryAfter, err := w.c.evalTrialDriver.StepAsyncDrive(ctx, job.Args.TenantID, job.Args.TrialID)
	if err == nil && retryAfter > 0 {
		return river.JobSnooze(retryAfter)
	}
	return err
}

func (*evalTrialDriveWorker) Timeout(*river.Job[EvalTrialDriveArgs]) time.Duration {
	return 20 * time.Minute
}

type evalTrialDriveSweepWorker struct {
	river.WorkerDefaults[EvalTrialDriveSweepArgs]
	c *Controller
}

func (w *evalTrialDriveSweepWorker) Work(ctx context.Context, _ *river.Job[EvalTrialDriveSweepArgs]) error {
	if w.c.evalTrialDriver == nil {
		return nil
	}
	return w.c.evalTrialDriver.SweepPendingAsyncDrives(ctx, timeNow())
}

func (*evalTrialDriveSweepWorker) Timeout(*river.Job[EvalTrialDriveSweepArgs]) time.Duration {
	return 5 * time.Minute
}

type capabilitySyncWorker struct {
	river.WorkerDefaults[CapabilitySyncArgs]
	c *Controller
}

func (w *capabilitySyncWorker) Work(ctx context.Context, job *river.Job[CapabilitySyncArgs]) error {
	return w.c.syncCapabilities(ctx, job.Args.TenantID, job.Args.InstanceID)
}

func (w *capabilitySyncWorker) Timeout(*river.Job[CapabilitySyncArgs]) time.Duration {
	return 15 * time.Minute
}

type capabilityDrainReleaseWorker struct {
	river.WorkerDefaults[CapabilityDrainReleaseArgs]
	c *Controller
}

func (w *capabilityDrainReleaseWorker) Work(ctx context.Context, job *river.Job[CapabilityDrainReleaseArgs]) error {
	return w.c.reconcileCapabilityDrainRelease(ctx, job.Args)
}

func (w *capabilityDrainReleaseWorker) NextRetry(job *river.Job[CapabilityDrainReleaseArgs]) time.Time {
	shift := min(max(job.Attempt-1, 0), 6)
	delay := min(500*time.Millisecond<<shift, 30*time.Second)
	return timeNow().Add(delay)
}

func (w *capabilityDrainReleaseWorker) Timeout(*river.Job[CapabilityDrainReleaseArgs]) time.Duration {
	return time.Minute
}

type usageRollupWorker struct {
	river.WorkerDefaults[UsageRollupArgs]
	c *Controller
}

func (w *usageRollupWorker) Work(ctx context.Context, _ *river.Job[UsageRollupArgs]) error {
	if w.c.usage == nil {
		return nil
	}
	return w.c.usage.RollupUsage(ctx, timeNow())
}

func (w *usageRollupWorker) Timeout(*river.Job[UsageRollupArgs]) time.Duration {
	return 10 * time.Minute
}

type modelGatewayOperationWorker struct {
	river.WorkerDefaults[ModelGatewayOperationArgs]
	c *Controller
}

func (w *modelGatewayOperationWorker) Work(ctx context.Context, job *river.Job[ModelGatewayOperationArgs]) error {
	if w.c.modelGatewayOps == nil {
		return nil
	}
	return w.c.modelGatewayOps.AdvanceModelGatewayOperation(ctx, job.Args.TenantID, job.Args.OperationID)
}

func (w *modelGatewayOperationWorker) Timeout(*river.Job[ModelGatewayOperationArgs]) time.Duration {
	return 4 * time.Minute
}

type modelProviderTestSweepWorker struct {
	river.WorkerDefaults[ModelProviderTestSweepArgs]
	c *Controller
}

func (w *modelProviderTestSweepWorker) Work(ctx context.Context, _ *river.Job[ModelProviderTestSweepArgs]) error {
	if w.c.providerTests == nil {
		return nil
	}
	return w.c.providerTests.SweepModelProviderTests(ctx, timeNow())
}

func (w *modelProviderTestSweepWorker) Timeout(*river.Job[ModelProviderTestSweepArgs]) time.Duration {
	return 15 * time.Minute
}

type modelSyncSweepWorker struct {
	river.WorkerDefaults[ModelSyncSweepArgs]
	c *Controller
}

func (w *modelSyncSweepWorker) Work(ctx context.Context, _ *river.Job[ModelSyncSweepArgs]) error {
	if w.c.modelSync == nil {
		return nil
	}
	return w.c.modelSync.SweepModelSync(ctx, timeNow())
}

func (w *modelSyncSweepWorker) Timeout(*river.Job[ModelSyncSweepArgs]) time.Duration {
	return 15 * time.Minute
}

type subscriptionSigninSweepWorker struct {
	river.WorkerDefaults[SubscriptionSigninSweepArgs]
	c *Controller
}

func (w *subscriptionSigninSweepWorker) Work(ctx context.Context, _ *river.Job[SubscriptionSigninSweepArgs]) error {
	if w.c.subscriptionSweeper == nil {
		return nil
	}
	return w.c.subscriptionSweeper.SweepSubscriptionSignins(ctx)
}

func (w *subscriptionSigninSweepWorker) Timeout(*river.Job[SubscriptionSigninSweepArgs]) time.Duration {
	return time.Minute
}

type subscriptionTokenRefreshSweepWorker struct {
	river.WorkerDefaults[SubscriptionTokenRefreshSweepArgs]
	c *Controller
}

func (w *subscriptionTokenRefreshSweepWorker) Work(ctx context.Context, _ *river.Job[SubscriptionTokenRefreshSweepArgs]) error {
	if w.c.subscriptionSweeper == nil {
		return nil
	}
	return w.c.subscriptionSweeper.SweepSubscriptionTokenRefreshes(ctx)
}

func (w *subscriptionTokenRefreshSweepWorker) Timeout(*river.Job[SubscriptionTokenRefreshSweepArgs]) time.Duration {
	return 5 * time.Minute
}

type subscriptionQuotaSweepWorker struct {
	river.WorkerDefaults[SubscriptionQuotaSweepArgs]
	c *Controller
}

func (w *subscriptionQuotaSweepWorker) Work(ctx context.Context, _ *river.Job[SubscriptionQuotaSweepArgs]) error {
	if w.c.subscriptionSweeper == nil {
		return nil
	}
	return w.c.subscriptionSweeper.SweepSubscriptionQuotaRefreshes(ctx)
}

func (w *subscriptionQuotaSweepWorker) Timeout(*river.Job[SubscriptionQuotaSweepArgs]) time.Duration {
	return 5 * time.Minute
}

type imageGCWorker struct {
	river.WorkerDefaults[ImageGCArgs]
	c *Controller
}

func (w *imageGCWorker) Work(ctx context.Context, _ *river.Job[ImageGCArgs]) error {
	if w.c.imageGC == nil {
		return nil
	}
	return w.c.imageGC.SweepImageGC(ctx, timeNow())
}

func (w *imageGCWorker) Timeout(*river.Job[ImageGCArgs]) time.Duration { return 30 * time.Minute }

type agentArtifactSweepWorker struct {
	river.WorkerDefaults[AgentArtifactSweepArgs]
	c *Controller
}

func (w *agentArtifactSweepWorker) Work(ctx context.Context, _ *river.Job[AgentArtifactSweepArgs]) error {
	if w.c.agentArtifacts == nil {
		return nil
	}
	return w.c.agentArtifacts.SweepAgentArtifacts(ctx)
}

func (w *agentArtifactSweepWorker) Timeout(*river.Job[AgentArtifactSweepArgs]) time.Duration {
	return time.Hour
}

type agentVersionSyncWorker struct {
	river.WorkerDefaults[AgentVersionSyncArgs]
	c *Controller
}

func (w *agentVersionSyncWorker) Work(ctx context.Context, _ *river.Job[AgentVersionSyncArgs]) error {
	if w.c.agentVersionSync == nil {
		return nil
	}
	return w.c.agentVersionSync.SweepAgentVersions(ctx)
}

func (w *agentVersionSyncWorker) Timeout(*river.Job[AgentVersionSyncArgs]) time.Duration {
	return 15 * time.Minute
}

const imageBuildSweepLockWait = 200 * time.Millisecond

type imageBuildSweepWorker struct {
	river.WorkerDefaults[ImageBuildSweepArgs]
	c *Controller
}

func (w *imageBuildSweepWorker) Work(ctx context.Context, job *river.Job[ImageBuildSweepArgs]) error {
	if w.c.imageBuild == nil {
		return nil
	}
	coalesce := func(cctx context.Context) error {
		if w.c.queue != nil && w.c.queue.client != nil {
			if _, err := w.c.queue.client.JobDeleteMany(cctx, river.NewJobDeleteManyParams().
				Kinds(job.Kind).States(rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStateRetryable).
				First(egressSyncCoalesceLimit)); err != nil {
				return fmt.Errorf("coalesce queued image build sweeps: %w", err)
			}
		}
		return nil
	}
	if ts, ok := w.c.imageBuild.(ImageBuildTrySweeper); ok {
		acquired, err := ts.TrySweepImageBuilds(ctx, timeNow(), coalesce)
		if err != nil {
			return err
		}
		if !acquired {
			return river.JobSnooze(imageBuildSweepLockWait)
		}
		return nil
	}
	if err := coalesce(ctx); err != nil {
		return err
	}
	return w.c.imageBuild.SweepImageBuilds(ctx, timeNow())
}

func (w *imageBuildSweepWorker) Timeout(*river.Job[ImageBuildSweepArgs]) time.Duration {
	return 10 * time.Minute
}

func NewInsertOnlyQueue(pool *pgxpool.Pool, logger *slog.Logger) (*Queue, error) {
	q, _, err := NewQueue(pool, NewController(Options{Logger: logger}), 0, logger)
	return q, err
}

const egressSyncLockID = `hashtextextended('opengent.egress_sync', 0)`

const egressPlatformSyncLockID = `hashtextextended('opengent.egress_platform_sync', 0)`

const egressSyncLockWait = time.Second

type egressSyncWorker struct {
	river.WorkerDefaults[EgressSyncArgs]
	c    *Controller
	pool *pgxpool.Pool
}

func (w *egressSyncWorker) Work(ctx context.Context, job *river.Job[EgressSyncArgs]) error {
	conn, err := w.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire a connection for the egress sync lock: %w", err)
	}
	defer conn.Release()
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+egressSyncLockID+`)`).Scan(&locked); err != nil {
		return fmt.Errorf("take the egress sync lock: %w", err)
	}
	if !locked {
		return river.JobSnooze(egressSyncLockWait)
	}
	unlocked := false
	unlock := func() {
		if unlocked {
			return
		}
		unlocked = true
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(uctx, `SELECT pg_advisory_unlock(`+egressSyncLockID+`)`); err != nil {
			_ = conn.Conn().Close(uctx)
		}
	}
	defer unlock()
	if w.c.queue != nil && w.c.queue.client != nil {
		if _, err := w.c.queue.client.JobDeleteMany(ctx, river.NewJobDeleteManyParams().
			Kinds(job.Kind).States(rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStateRetryable).
			First(egressSyncCoalesceLimit)); err != nil {
			return fmt.Errorf("coalesce queued egress syncs: %w", err)
		}
	}
	return w.sync(ctx, unlock)
}

const egressSyncCoalesceLimit = 1000

func (w *egressSyncWorker) sync(ctx context.Context, releaseFastLock func()) error {
	if w.c.nodeSettings != nil {
		if err := w.c.nodeSettings.SyncNodeSettings(ctx, timeNow()); err != nil && ctx.Err() == nil {
			w.c.o.Logger.WarnContext(ctx, "sync node settings", "error", err)
		}
	}
	if w.c.egress == nil {
		return nil
	}
	if _, ok := w.c.egress.(PlatformEgressSyncer); ok {
		err := w.c.egress.SyncEgress(ctx, timeNow())
		releaseFastLock()
		if w.c.queue != nil {
			if qerr := w.c.queue.EnqueuePlatformEgressSyncNow(ctx); qerr != nil && ctx.Err() == nil && w.c.o.Logger != nil {
				w.c.o.Logger.WarnContext(ctx, "enqueue platform egress sync", "error", qerr)
			}
		}
		return err
	}
	if rs, ok := w.c.egress.(EgressRetrySyncer); ok {
		retry, err := rs.SyncEgressRetry(ctx, timeNow())
		if err == nil && retry > 0 {
			return river.JobSnooze(retry)
		}
		return err
	}
	return w.c.egress.SyncEgress(ctx, timeNow())
}

func (w *egressSyncWorker) Timeout(*river.Job[EgressSyncArgs]) time.Duration { return 2 * time.Minute }

type platformEgressSyncWorker struct {
	river.WorkerDefaults[PlatformEgressSyncArgs]
	c    *Controller
	pool *pgxpool.Pool
}

func (w *platformEgressSyncWorker) Work(ctx context.Context, job *river.Job[PlatformEgressSyncArgs]) error {
	if w.c.egress == nil {
		return nil
	}
	if pis, ok := w.c.egress.(PlatformInstanceEgressSyncer); ok && w.c.queue != nil && w.c.queue.client != nil {
		if _, err := w.c.queue.client.JobDeleteMany(ctx, river.NewJobDeleteManyParams().
			Kinds(job.Kind).States(rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStateRetryable).
			First(egressSyncCoalesceLimit)); err != nil {
			return fmt.Errorf("coalesce queued platform egress syncs: %w", err)
		}
		targets, err := pis.ListPlatformEgressTargets(ctx)
		if err != nil {
			return err
		}
		if len(targets) == 0 {
			return nil
		}
		if w.pool == nil {
			seen := make(map[PlatformEgressTarget]struct{}, len(targets))
			params := make([]river.InsertManyParams, 0, len(targets))
			for _, t := range targets {
				if _, exists := seen[t]; exists {
					continue
				}
				seen[t] = struct{}{}
				params = append(params, river.InsertManyParams{
					Args: PlatformInstanceEgressSyncArgs(t),
				})
			}
			if len(params) == 0 {
				return nil
			}
			return w.c.queue.insertMany(ctx, params, "fan out platform instance egress syncs")
		}
		tx, err := w.pool.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin platform egress fan-out tx: %w", err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+egressPlatformSyncLockID+`)`); err != nil {
			return fmt.Errorf("take the platform egress sync lock: %w", err)
		}
		queued := map[PlatformEgressTarget]struct{}{}
		rows, err := tx.Query(ctx, `
SELECT DISTINCT coalesce(args->>'tenant_id', ''), coalesce(args->>'instance_id', '')
FROM river_job
WHERE queue = $1
  AND kind = $2
  AND state IN ('available', 'pending', 'scheduled', 'retryable')`,
			QueuePlatformEgress, PlatformInstanceEgressSyncArgs{}.Kind(),
		)
		if err != nil {
			return fmt.Errorf("list queued platform instance egress syncs: %w", err)
		}
		for rows.Next() {
			var t PlatformEgressTarget
			if err := rows.Scan(&t.TenantID, &t.InstanceID); err != nil {
				rows.Close()
				return fmt.Errorf("scan queued platform instance egress sync: %w", err)
			}
			queued[t] = struct{}{}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("iterate queued platform instance egress syncs: %w", err)
		}
		rows.Close()
		params := make([]river.InsertManyParams, 0, len(targets))
		for _, t := range targets {
			if _, exists := queued[t]; exists {
				continue
			}
			queued[t] = struct{}{}
			params = append(params, river.InsertManyParams{
				Args: PlatformInstanceEgressSyncArgs(t),
			})
		}
		if len(params) > 0 {
			if err := w.c.queue.insertManyTx(ctx, tx, params, "fan out platform instance egress syncs"); err != nil {
				return err
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit platform egress fan-out tx: %w", err)
		}
		return nil
	}
	if w.c.queue != nil && w.c.queue.client != nil {
		if _, err := w.c.queue.client.JobDeleteMany(ctx, river.NewJobDeleteManyParams().
			Kinds(job.Kind).States(rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStateRetryable).
			First(egressSyncCoalesceLimit)); err != nil {
			return fmt.Errorf("coalesce queued platform egress syncs: %w", err)
		}
	}
	ps, ok := w.c.egress.(PlatformEgressSyncer)
	if !ok {
		return nil
	}
	if w.pool != nil {
		conn, err := w.pool.Acquire(ctx)
		if err != nil {
			return fmt.Errorf("acquire a connection for the platform egress sync lock: %w", err)
		}
		defer conn.Release()
		var locked bool
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+egressPlatformSyncLockID+`)`).Scan(&locked); err != nil {
			return fmt.Errorf("take the platform egress sync lock: %w", err)
		}
		if !locked {
			return river.JobSnooze(egressSyncLockWait)
		}
		defer func() {
			uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if _, err := conn.Exec(uctx, `SELECT pg_advisory_unlock(`+egressPlatformSyncLockID+`)`); err != nil {
				_ = conn.Conn().Close(uctx)
			}
		}()
	}
	retry, err := ps.SyncPlatformEgress(ctx, timeNow())
	if err == nil && retry > 0 {
		return river.JobSnooze(retry)
	}
	return err
}

func (w *platformEgressSyncWorker) Timeout(*river.Job[PlatformEgressSyncArgs]) time.Duration {
	return 5 * time.Minute
}

type platformInstanceEgressSyncWorker struct {
	river.WorkerDefaults[PlatformInstanceEgressSyncArgs]
	c *Controller
}

func (w *platformInstanceEgressSyncWorker) Work(ctx context.Context, job *river.Job[PlatformInstanceEgressSyncArgs]) error {
	pis, ok := w.c.egress.(PlatformInstanceEgressSyncer)
	if !ok {
		return nil
	}
	retry, err := pis.SyncPlatformEgressInstance(ctx, job.Args.TenantID, job.Args.InstanceID, timeNow(), job.Attempt > 1)
	if err == nil && retry > 0 {
		return river.JobSnooze(retry)
	}
	return err
}

func (w *platformInstanceEgressSyncWorker) Timeout(*river.Job[PlatformInstanceEgressSyncArgs]) time.Duration {
	return 2 * time.Minute
}

type egressExpiryWorker struct {
	river.WorkerDefaults[EgressExpiryArgs]
	c *Controller
}

func (w *egressExpiryWorker) Work(ctx context.Context, job *river.Job[EgressExpiryArgs]) error {
	if w.c.egress == nil {
		return nil
	}
	return w.c.egress.NotifyEgressExpiry(ctx, job.Args.TenantID, job.Args.RuleID, job.Args.ExpiresAt)
}

const SandboxSessionInterval = time.Minute

type SandboxSessionSweepArgs struct{}

func (SandboxSessionSweepArgs) Kind() string { return "sandbox_session_sweep" }

func (SandboxSessionSweepArgs) InsertOpts() river.InsertOpts { return IdleSweepArgs{}.InsertOpts() }

type sandboxSessionWorker struct {
	river.WorkerDefaults[SandboxSessionSweepArgs]
	c *Controller
}

func (w *sandboxSessionWorker) Work(ctx context.Context, _ *river.Job[SandboxSessionSweepArgs]) error {
	if w.c.sandboxSessions == nil {
		return nil
	}
	return w.c.sandboxSessions.SweepSessions(ctx, timeNow())
}

func (w *sandboxSessionWorker) Timeout(*river.Job[SandboxSessionSweepArgs]) time.Duration {
	return 5 * time.Minute
}

const RuntimeRolloutInterval = 5 * time.Minute

type RuntimeRolloutSweepArgs struct{}

func (RuntimeRolloutSweepArgs) Kind() string { return "runtime_rollout_sweep" }

func (RuntimeRolloutSweepArgs) InsertOpts() river.InsertOpts { return IdleSweepArgs{}.InsertOpts() }

type runtimeRolloutWorker struct {
	river.WorkerDefaults[RuntimeRolloutSweepArgs]
	c *Controller
}

func (w *runtimeRolloutWorker) Work(ctx context.Context, _ *river.Job[RuntimeRolloutSweepArgs]) error {
	return w.c.sweepRuntimeRollouts(ctx)
}

func (w *runtimeRolloutWorker) Timeout(*river.Job[RuntimeRolloutSweepArgs]) time.Duration {
	return 5 * time.Minute
}

type RuntimeVerificationSweepArgs struct{}

func (RuntimeVerificationSweepArgs) Kind() string { return "runtime_verification_sweep" }

func (RuntimeVerificationSweepArgs) InsertOpts() river.InsertOpts {
	return IdleSweepArgs{}.InsertOpts()
}

type runtimeVerificationWorker struct {
	river.WorkerDefaults[RuntimeVerificationSweepArgs]
	c *Controller
}

func (w *runtimeVerificationWorker) Work(ctx context.Context, _ *river.Job[RuntimeVerificationSweepArgs]) error {
	if w.c.runtimeVerification == nil {
		return nil
	}
	return w.c.runtimeVerification.SweepVerifications(ctx, timeNow())
}

func (*runtimeVerificationWorker) Timeout(*river.Job[RuntimeVerificationSweepArgs]) time.Duration {
	return 5 * time.Minute
}

type agentArtifactGCWorker struct {
	river.WorkerDefaults[AgentArtifactGCArgs]
	c *Controller
}

func (w *agentArtifactGCWorker) Work(ctx context.Context, _ *river.Job[AgentArtifactGCArgs]) error {
	if w.c.agentArtifactGC == nil {
		return nil
	}
	_, err := w.c.agentArtifactGC.CollectAgentArtifactObjects(ctx)
	return err
}

func (w *agentArtifactGCWorker) Timeout(*river.Job[AgentArtifactGCArgs]) time.Duration {
	return 30 * time.Minute
}

type AlertDeliverArgs struct {
	TenantID     string    `json:"tenant_id"`
	ChannelID    string    `json:"channel_id"`
	DeliveryID   string    `json:"delivery_id"`
	EventType    string    `json:"event_type"`
	Severity     string    `json:"severity"`
	Title        string    `json:"title"`
	Summary      string    `json:"summary"`
	MetadataJSON string    `json:"metadata_json,omitempty"`
	OccurredAt   time.Time `json:"occurred_at,omitempty"`
}

func (AlertDeliverArgs) Kind() string { return "alert_deliver" }

func (AlertDeliverArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 5}
}

func (q *Queue) EnqueueAlertDelivery(ctx context.Context, tenantID, channelID, deliveryID, eventType, severity, title, summary, metadataJSON string, occurredAt time.Time) error {
	return q.insert(ctx, AlertDeliverArgs{
		TenantID:     tenantID,
		ChannelID:    channelID,
		DeliveryID:   deliveryID,
		EventType:    eventType,
		Severity:     severity,
		Title:        title,
		Summary:      summary,
		MetadataJSON: metadataJSON,
		OccurredAt:   occurredAt.UTC(),
	}, nil, "enqueue alert delivery "+deliveryID)
}

type alertDeliverWorker struct {
	river.WorkerDefaults[AlertDeliverArgs]
	c *Controller
}

func (w *alertDeliverWorker) Work(ctx context.Context, job *river.Job[AlertDeliverArgs]) error {
	if w.c.alertDeliverer == nil {
		return errors.New("alert deliverer not configured")
	}
	a := job.Args
	err := w.c.alertDeliverer.DeliverAlertJob(ctx, a.TenantID, a.ChannelID, a.DeliveryID, a.EventType, a.Severity, a.Title, a.Summary, a.MetadataJSON, a.OccurredAt, job.Attempt)
	if errors.Is(err, notify.ErrAlertPermanent) {
		return river.JobCancel(err)
	}
	return err
}

func (*alertDeliverWorker) Timeout(*river.Job[AlertDeliverArgs]) time.Duration {
	return 30 * time.Second
}
