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

// 新版单调序号操作队列；N-1 副本只消费 default，确保交接后不回落旧版 worker。
const QueueOperationV2 = "instance_operation_v2"

// 隔离自动能力重启队列，防滚动升级期间旧版 worker 跳过停机前复核。
const QueueCapabilityAutoRestart = "instance_capability_restart_v1"

// 高频周期队列（30s 出站同步），仅承载毫秒~秒级策略同步，避免被慢镜像变体合成或 GC 阻塞（满足 60s 生效 SLA）。
const QueuePeriodicFast = "periodic_fast_v1"

// 独立自定义镜像构建与 D-143 变体合成调度队列，避免长达数分钟的镜像变体合成阻塞出站规则同步。
const QueueImageBuild = "image_build_v1"

// 独立外部平台原生出站策略同步队列：远端 20s API 调用期间不持有数据库连接，提供足够并发槽位避免默认 10-worker 部署退化为单槽串行。
const QueuePlatformEgress = "platform_egress_v1"

const platformEgressWorkers = 32

// 独立 AgentEval 异步试炼驱动队列：沙箱内种子检出、多轮 Coding Agent 与 verify 执行期间不持有数据库连接，
// 隔离默认周期清扫与生命周期操作队列，避免慢试炼阻塞租约回收或出站同步。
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

// ByQueue 隔离旧版 default 在途任务防阻塞交接；仅对在途状态去重，避免已终结作业阻塞孤儿操作重新入队；等待用 JobSnooze 不消耗重试。
func (OperationArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
		Queue:       QueueOperationV2,
		MaxAttempts: 10,
		UniqueOpts:  river.UniqueOpts{ByArgs: true, ByQueue: true, ByState: liveOperationJobStates},
	}
}

// DeleteAfter 参与去重，使撤销删除后再次删除能生成新任务。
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

func (ReclaimSweepArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

const SnapshotScheduleInterval = 10 * time.Minute

type SnapshotScheduleArgs struct{}

func (SnapshotScheduleArgs) Kind() string { return "snapshot_schedule_sweep" }

func (SnapshotScheduleArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

const TenantPurgeInterval = 10 * time.Minute

type TenantPurgeArgs struct{}

func (TenantPurgeArgs) Kind() string { return "tenant_purge_sweep" }

func (TenantPurgeArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

const BreakGlassCheckInterval = time.Minute

type BreakGlassSweepArgs struct{}

func (BreakGlassSweepArgs) Kind() string { return "break_glass_sweep" }

func (BreakGlassSweepArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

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

// 仅对在途状态去重，等待沙箱就绪用 JobSnooze 不消耗重试次数。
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
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.InsertTx(ctx, tx, EvalTrialDriveArgs{TenantID: tenantID, TrialID: trialID}, nil); err != nil {
		return fmt.Errorf("enqueue eval trial drive %s: %w", trialID, err)
	}
	return nil
}

func (q *Queue) EnqueueEvalTrialDrive(ctx context.Context, tenantID, trialID string) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.Insert(ctx, EvalTrialDriveArgs{TenantID: tenantID, TrialID: trialID}, nil); err != nil {
		return fmt.Errorf("enqueue eval trial drive %s: %w", trialID, err)
	}
	return nil
}

const UsageRollupInterval = 10 * time.Minute

type UsageRollupArgs struct{}

func (UsageRollupArgs) Kind() string { return "usage_rollup" }

func (UsageRollupArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

const ModelSyncSweepInterval = 10 * time.Minute

const ModelProviderTestSweepInterval = 10 * time.Minute

type ModelProviderTestSweepArgs struct{}

func (ModelProviderTestSweepArgs) Kind() string { return "model_provider_test_sweep" }

func (ModelProviderTestSweepArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

type ModelSyncSweepArgs struct{}

func (ModelSyncSweepArgs) Kind() string { return "model_sync_sweep" }

func (ModelSyncSweepArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

const (
	SubscriptionSigninSweepInterval       = 5 * time.Second
	SubscriptionTokenRefreshSweepInterval = time.Minute
	SubscriptionQuotaSweepInterval        = time.Minute
)

type SubscriptionSigninSweepArgs struct{}

func (SubscriptionSigninSweepArgs) Kind() string { return "subscription_signin_sweep" }

func (SubscriptionSigninSweepArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueuePeriodicFast, MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

type SubscriptionTokenRefreshSweepArgs struct{}

func (SubscriptionTokenRefreshSweepArgs) Kind() string { return "subscription_token_refresh_sweep" }

func (SubscriptionTokenRefreshSweepArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

type SubscriptionQuotaSweepArgs struct{}

func (SubscriptionQuotaSweepArgs) Kind() string { return "subscription_quota_sweep" }

func (SubscriptionQuotaSweepArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

const ImageGCInterval = time.Hour

type ImageGCArgs struct{}

func (ImageGCArgs) Kind() string { return "image_gc" }

func (ImageGCArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

const ImageBuildSweepInterval = 15 * time.Second

type ImageBuildSweepArgs struct{}

func (ImageBuildSweepArgs) Kind() string { return "image_build_sweep" }

func (ImageBuildSweepArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
		Queue:       QueueImageBuild,
		MaxAttempts: 1,
		UniqueOpts: river.UniqueOpts{
			ByArgs: true,
			ByState: []rivertype.JobState{
				rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
			},
		},
	}
}

func (q *Queue) EnqueueImageBuildSweepNow(ctx context.Context) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.Insert(ctx, ImageBuildSweepArgs{}, nil); err != nil {
		return fmt.Errorf("enqueue image build sweep: %w", err)
	}
	return nil
}

const AgentArtifactSweepInterval = time.Minute

type AgentArtifactSweepArgs struct{}

func (AgentArtifactSweepArgs) Kind() string { return "agent_artifact_sweep" }

func (AgentArtifactSweepArgs) InsertOpts() river.InsertOpts { return ImageGCArgs{}.InsertOpts() }

func (q *Queue) EnqueueAgentArtifactSweepNow(ctx context.Context) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.Insert(ctx, AgentArtifactSweepArgs{}, nil); err != nil {
		return fmt.Errorf("enqueue agent artifact sweep: %w", err)
	}
	return nil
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

// 幂等推送不去重，确保执行期间的新变更不被丢弃。
type CapabilitySyncArgs struct {
	TenantID   string `json:"tenant_id"`
	InstanceID string `json:"instance_id,omitempty"`
}

func (CapabilitySyncArgs) Kind() string { return "capability_sync" }

func (CapabilitySyncArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 3} }

func periodicCapabilitySyncJob() (river.JobArgs, *river.InsertOpts) {
	// ByQueue 同时隔离旧版默认状态生成的键，避免已完成的旧任务继续阻塞周期对账。
	return CapabilitySyncArgs{}, &river.InsertOpts{UniqueOpts: river.UniqueOpts{ByArgs: true, ByQueue: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable,
		rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

func (q *Queue) EnqueueCapabilitySync(ctx context.Context, tx pgx.Tx, tenantID, instanceID string) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.InsertTx(ctx, tx, CapabilitySyncArgs{TenantID: tenantID, InstanceID: instanceID}, nil); err != nil {
		return fmt.Errorf("enqueue capability sync: %w", err)
	}
	return nil
}

type CapabilityDrainReleaseArgs struct {
	TenantID    string `json:"tenant_id"`
	InstanceID  string `json:"instance_id"`
	RunOpID     string `json:"run_op_id"`
	Holder      string `json:"holder"`
	RestartOpID string `json:"restart_op_id,omitempty"`
}

func (CapabilityDrainReleaseArgs) Kind() string { return "capability_drain_release" }

// 投入专用队列防旧版误领，且保证 DrainV2Only 回滚模式仍可消费补偿任务。
func (CapabilityDrainReleaseArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
		Queue:       QueueCapabilityAutoRestart,
		MaxAttempts: 25,
		UniqueOpts: river.UniqueOpts{
			ByArgs:  true,
			ByQueue: true,
			ByState: []rivertype.JobState{
				rivertype.JobStateAvailable, rivertype.JobStatePending,
				rivertype.JobStateRetryable, rivertype.JobStateRunning, rivertype.JobStateScheduled,
			},
		},
	}
}

func (q *Queue) EnqueueCapabilityDrainRelease(ctx context.Context, args CapabilityDrainReleaseArgs) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.Insert(ctx, args, nil); err != nil {
		return fmt.Errorf("enqueue capability drain release: %w", err)
	}
	return nil
}

func (q *Queue) EnqueueCapabilityDrainReleaseTx(ctx context.Context, tx pgx.Tx, args CapabilityDrainReleaseArgs) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.InsertTx(ctx, tx, args, nil); err != nil {
		return fmt.Errorf("enqueue capability drain release: %w", err)
	}
	return nil
}

type EgressSyncArgs struct{}

func (EgressSyncArgs) Kind() string { return "egress_sync" }

// 故意不设 UniqueOpts：River 唯一性覆盖 running 态会丢弃执行期间新提交的变更，
// 改由 egressSyncWorker 持锁串行并在消费前合并等待队列。
func (EgressSyncArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueuePeriodicFast, MaxAttempts: 3}
}

type PlatformEgressSyncArgs struct{}

func (PlatformEgressSyncArgs) Kind() string { return "platform_egress_sync" }

// 故意不设 UniqueOpts：River v0.49 要求 UniqueOpts 必须包含 running 态，会丢弃执行期间新提交的策略撤销；
// 改由 platformEgressSyncWorker 在独立 QueuePlatformEgress 队列消费前合并等待队列，并按实例扇出 PlatformInstanceEgressSyncArgs 并发执行。
func (PlatformEgressSyncArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueuePlatformEgress, MaxAttempts: 3}
}

type PlatformInstanceEgressSyncArgs struct {
	TenantID   string `json:"tenant_id"`
	InstanceID string `json:"instance_id"`
}

func (PlatformInstanceEgressSyncArgs) Kind() string { return "platform_instance_egress_sync" }

// 按实例独立在 QueuePlatformEgress 并发执行（远端调用期间不持有数据库连接），不设 UniqueOpts 避免丢弃在途撤销。
func (PlatformInstanceEgressSyncArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueuePlatformEgress, MaxAttempts: 5}
}

func (q *Queue) EnqueuePlatformEgressSyncNow(ctx context.Context) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.Insert(ctx, PlatformEgressSyncArgs{}, nil); err != nil {
		return fmt.Errorf("enqueue platform egress sync: %w", err)
	}
	return nil
}

const EgressSyncInterval = 30 * time.Second

func (q *Queue) EnqueueEgressSync(ctx context.Context, tx pgx.Tx) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.InsertTx(ctx, tx, EgressSyncArgs{}, nil); err != nil {
		return fmt.Errorf("enqueue egress sync: %w", err)
	}
	return nil
}

func (q *Queue) EnqueueEgressSyncNow(ctx context.Context) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.Insert(ctx, EgressSyncArgs{}, nil); err != nil {
		return fmt.Errorf("enqueue egress sync: %w", err)
	}
	return nil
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
	if _, err := q.client.InsertTx(ctx, tx, args, &river.InsertOpts{ScheduledAt: at}); err != nil {
		return fmt.Errorf("schedule expiry notice of %s: %w", ruleID, err)
	}
	return nil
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
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.InsertTx(ctx, tx, ModelGatewayOperationArgs{TenantID: tenantID, OperationID: operationID}, nil); err != nil {
		return fmt.Errorf("enqueue model gateway operation %s: %w", operationID, err)
	}
	return nil
}

// 操作队列轮询参数：缩短 JobSnooze 唤醒延迟，配合 WakeOperation 在节点/隧道事件到达时即时推进。
const (
	operationQueueFetchCooldown     = 25 * time.Millisecond
	operationQueueFetchPollInterval = 200 * time.Millisecond
)

type Queue struct {
	client *river.Client[pgx.Tx]
	pool   *pgxpool.Pool
	logger *slog.Logger
}

// WakeOperation 原子将正在等待（available/scheduled 且 scheduled_at 未到）的生命周期任务置为立即可执行并通知 River。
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

func (q *Queue) EnqueueOperation(ctx context.Context, tx pgx.Tx, tenantID, operationID string) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.InsertTx(ctx, tx, OperationArgs{TenantID: tenantID, OperationID: operationID}, nil); err != nil {
		return fmt.Errorf("enqueue operation %s: %w", operationID, err)
	}
	return nil
}

// OperationJobState 描述某个生命周期操作在 River 队列中的任务存活与终态历史。
type OperationJobState struct {
	Live            bool
	DeadCount       int64
	LastFinalizedAt time.Time
}

// OperationJobState 查询指定操作是否仍有未终结（available/pending/retryable/running/scheduled）的 River 任务。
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

// ReenqueueOperation 为仍处于活跃状态但 River 任务已 discarded/cancelled/completed 的操作重新入队，
// 先清除升级前遗留 completed V2 任务上的默认 unique_states 掩码，再仅对在途状态去重，防阻塞且防并发重复入队。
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
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.InsertTx(ctx, tx, CapabilityAutoRestartOpArgs{TenantID: tenantID, OperationID: operationID}, nil); err != nil {
		return fmt.Errorf("enqueue capability auto-restart operation %s: %w", operationID, err)
	}
	return nil
}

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

// River producer 默认 10m 刷一次 river_queue.updated_at，取 2.5 倍防误判 degraded。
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

func NewQueue(pool *pgxpool.Pool, c *Controller, workers int, logger *slog.Logger) (*Queue, *Runner, error) {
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
		if c.o.DrainV2Only {
			v2Workers, capWorkers := splitDrainV2Workers(workers)
			cfg.Queues = map[string]river.QueueConfig{
				QueueOperationV2:           {MaxWorkers: v2Workers, FetchCooldown: operationQueueFetchCooldown, FetchPollInterval: operationQueueFetchPollInterval},
				QueueCapabilityAutoRestart: {MaxWorkers: capWorkers, FetchCooldown: operationQueueFetchCooldown, FetchPollInterval: operationQueueFetchPollInterval},
			}
		} else {
			defaultWorkers, fastWorkers, imageBuildWorkers, v2Workers, capWorkers := splitLifecycleWorkers(workers)
			cfg.Queues = map[string]river.QueueConfig{
				river.QueueDefault:         {MaxWorkers: defaultWorkers},
				QueuePeriodicFast:          {MaxWorkers: fastWorkers, FetchCooldown: operationQueueFetchCooldown, FetchPollInterval: operationQueueFetchPollInterval},
				QueueImageBuild:            {MaxWorkers: imageBuildWorkers, FetchCooldown: operationQueueFetchCooldown, FetchPollInterval: operationQueueFetchPollInterval},
				QueuePlatformEgress:        {MaxWorkers: platformEgressWorkers, FetchCooldown: operationQueueFetchCooldown, FetchPollInterval: operationQueueFetchPollInterval},
				QueueEvalTrial:             {MaxWorkers: evalTrialWorkers, FetchCooldown: operationQueueFetchCooldown, FetchPollInterval: operationQueueFetchPollInterval},
				QueueOperationV2:           {MaxWorkers: v2Workers, FetchCooldown: operationQueueFetchCooldown, FetchPollInterval: operationQueueFetchPollInterval},
				QueueCapabilityAutoRestart: {MaxWorkers: capWorkers, FetchCooldown: operationQueueFetchCooldown, FetchPollInterval: operationQueueFetchPollInterval},
			}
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

// workers >= 5 时五队列之和严格等于 workers，不突破数据库连接预算，且为出站同步与镜像变体合成各自保留独立槽位。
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

// 同业务事务完成已交接的旧队列任务，防交接后立即崩溃被救援回 N-1。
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

type imageBuildSweepWorker struct {
	river.WorkerDefaults[ImageBuildSweepArgs]
	c *Controller
}

func (w *imageBuildSweepWorker) Work(ctx context.Context, _ *river.Job[ImageBuildSweepArgs]) error {
	if w.c.imageBuild == nil {
		return nil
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

// 持会话级 advisory lock 串行防旧策略覆盖新摘要：拿锁后先删其余待执行任务再同步本地节点与主动隧道，
// 完成后立即释放 egress_sync 锁，再以独立锁执行耗时较长的外部平台原生出站同步，避免阻塞实例启动前的即时同步。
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
			// 解锁失败时关闭连接（不放回连接池），锁随会话释放。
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
	return w.sync(ctx, conn, unlock)
}

const egressSyncCoalesceLimit = 1000

func (w *egressSyncWorker) sync(ctx context.Context, _ *pgxpool.Conn, releaseFastLock func()) error {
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
		// 立即释放快速队列槽位，把耗时较长的外部平台原生出站同步交由默认队列异步执行。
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
	// 合并此前积压的待执行扇出触发；之后新提交的变更可新入队并在本轮扇出后独立执行。
	if w.c.queue != nil && w.c.queue.client != nil {
		if _, err := w.c.queue.client.JobDeleteMany(ctx, river.NewJobDeleteManyParams().
			Kinds(job.Kind).States(rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStateRetryable).
			First(egressSyncCoalesceLimit)); err != nil {
			return fmt.Errorf("coalesce queued platform egress syncs: %w", err)
		}
	}
	// 优先按实例扇出独立任务（无全局锁，避免慢实例拖延其它实例的 60s 收紧窗口）。
	if pis, ok := w.c.egress.(PlatformInstanceEgressSyncer); ok && w.c.queue != nil && w.c.queue.client != nil {
		targets, err := pis.ListPlatformEgressTargets(ctx)
		if err != nil {
			return err
		}
		if len(targets) == 0 {
			return nil
		}
		params := make([]river.InsertManyParams, 0, len(targets))
		for _, t := range targets {
			params = append(params, river.InsertManyParams{
				Args: PlatformInstanceEgressSyncArgs(t),
			})
		}
		if _, err := w.c.queue.client.InsertMany(ctx, params); err != nil {
			return fmt.Errorf("fan out platform instance egress syncs: %w", err)
		}
		return nil
	}
	ps, ok := w.c.egress.(PlatformEgressSyncer)
	if !ok {
		return nil
	}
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
	// 远端 20s API 调用期间不持有数据库连接；River 失败重试（job.Attempt > 1）启用 force 模式，
	// 绕过 tunnel 状态行存在性过滤与摘要相同跳过条件，防止首次失效 UPSERT 遇短暂 DB 故障后重试直接成功退出。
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

// SandboxSessionInterval 须明显短于默认上限前 5 分钟的强制重启窗口。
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
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	_, err := q.client.Insert(ctx, AlertDeliverArgs{
		TenantID:     tenantID,
		ChannelID:    channelID,
		DeliveryID:   deliveryID,
		EventType:    eventType,
		Severity:     severity,
		Title:        title,
		Summary:      summary,
		MetadataJSON: metadataJSON,
		OccurredAt:   occurredAt.UTC(),
	}, nil)
	if err != nil {
		return fmt.Errorf("enqueue alert delivery %s: %w", deliveryID, err)
	}
	return nil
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
