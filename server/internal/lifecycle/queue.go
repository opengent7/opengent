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
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"
)

// QueueOperationV2 是启用单调命令序号与持久化撤回语义的新版实例操作队列：
// 上一版本副本只消费默认队列，因此新版创建或接手交接后的操作只由新版 worker 推进，不会回落到旧版 worker。
const QueueOperationV2 = "instance_operation_v2"

// QueueCapabilityAutoRestart 是需要停机前复核排空门闸与活跃回合的自动能力重启专用队列（D-126）：
// 仅支持条件排空与停机前复核的 worker 消费，滚动升级混部期间旧版（仅消费 default / instance_operation_v2）副本绝不会领取。
const QueueCapabilityAutoRestart = "instance_capability_restart_v1"

// CapabilityAutoRestartOpArgs 是推进一个携带条件排空持有者的自动能力重启操作的任务（D-126）。
type CapabilityAutoRestartOpArgs struct {
	TenantID    string `json:"tenant_id"`
	OperationID string `json:"operation_id"`
}

// Kind 实现 river.JobArgs。
func (CapabilityAutoRestartOpArgs) Kind() string { return "instance_capability_restart" }

// InsertOpts 将自动能力重启放入专用队列，与旧版操作队列完全隔离。
func (CapabilityAutoRestartOpArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
		Queue:       QueueCapabilityAutoRestart,
		MaxAttempts: 10,
		UniqueOpts:  river.UniqueOpts{ByArgs: true, ByQueue: true},
	}
}

// OperationArgs 是推进一个操作的任务。
type OperationArgs struct {
	TenantID    string `json:"tenant_id"`
	OperationID string `json:"operation_id"`
}

// Kind 实现 river.JobArgs。
func (OperationArgs) Kind() string { return "instance_operation" }

// InsertOpts 让同一操作在新版队列中只有一个任务（ByQueue 与旧版默认队列中的在途任务互不阻塞交接）。
// 等待节点与就绪通过 JobSnooze 实现，不消耗重试次数；重试只用于数据库等意外错误。
func (OperationArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
		Queue:       QueueOperationV2,
		MaxAttempts: 10,
		UniqueOpts:  river.UniqueOpts{ByArgs: true, ByQueue: true},
	}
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

// IdleSweepArgs 是空闲休眠检查的周期任务（由 River 的选主节点按 IdleCheckInterval 放入）。
type IdleSweepArgs struct{}

// Kind 实现 river.JobArgs。
func (IdleSweepArgs) Kind() string { return "instance_idle_sweep" }

// InsertOpts 实现 river.JobArgsWithInsertOpts：不重试，下一个周期会再次检查。
func (IdleSweepArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

// ReclaimCheckInterval 是长期未用回收检查的间隔（回收以天计，提醒按天发出）。
const ReclaimCheckInterval = 10 * time.Minute

// ReclaimSweepArgs 是长期未用回收检查的周期任务（M4 R1，由 River 的选主节点放入）。
type ReclaimSweepArgs struct{}

// Kind 实现 river.JobArgs。
func (ReclaimSweepArgs) Kind() string { return "instance_reclaim_sweep" }

// InsertOpts 实现 river.JobArgsWithInsertOpts：不重试，下一个周期会再次检查。
func (ReclaimSweepArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

// SnapshotScheduleInterval 是定时快照检查的间隔（间隔以小时计，最短 6 小时）。
const SnapshotScheduleInterval = 10 * time.Minute

// SnapshotScheduleArgs 是定时快照检查的周期任务（M5 P1，由 River 的选主节点放入）。
type SnapshotScheduleArgs struct{}

// Kind 实现 river.JobArgs。
func (SnapshotScheduleArgs) Kind() string { return "snapshot_schedule_sweep" }

// InsertOpts 实现 river.JobArgsWithInsertOpts：不重试，下一个周期会再次检查。
func (SnapshotScheduleArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

// TenantPurgeInterval 是租户清除检查的间隔（宽限期以天计）。
const TenantPurgeInterval = 10 * time.Minute

// TenantPurgeArgs 是租户清除的周期任务（M5 T1，由 River 的选主节点放入）。
type TenantPurgeArgs struct{}

// Kind 实现 river.JobArgs。
func (TenantPurgeArgs) Kind() string { return "tenant_purge_sweep" }

// InsertOpts 实现 river.JobArgsWithInsertOpts：不重试，下一个周期会再次检查。
func (TenantPurgeArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

// BreakGlassCheckInterval 是受控访问到期检查的间隔：Gateway 按授权的到期时间实时拒绝，这里只负责改状态、通知与吊销会话。
const BreakGlassCheckInterval = time.Minute

// BreakGlassSweepArgs 是受控访问到期检查的周期任务（M5 B1，由 River 的选主节点放入）。
type BreakGlassSweepArgs struct{}

// Kind 实现 river.JobArgs。
func (BreakGlassSweepArgs) Kind() string { return "break_glass_sweep" }

// InsertOpts 实现 river.JobArgsWithInsertOpts：不重试，下一个周期会再次检查。
func (BreakGlassSweepArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

// UsageRollupInterval 是用量小时汇总的执行间隔（每次汇总所有已结束的小时并重算最近两小时）。
const UsageRollupInterval = 10 * time.Minute

// UsageRollupArgs 是用量小时汇总的周期任务（M1b G7，由 River 的选主节点放入）。
type UsageRollupArgs struct{}

// Kind 实现 river.JobArgs。
func (UsageRollupArgs) Kind() string { return "usage_rollup" }

// InsertOpts 实现 river.JobArgsWithInsertOpts：不重试，下一个周期会补算。
func (UsageRollupArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

// ModelSyncSweepInterval 是检查到期模型同步的间隔；每个连接的同步间隔由配置 model_gateway.model_sync_interval 决定
// （按上次尝试时间判断到期，重启不会提前或漏掉同步）。
const ModelSyncSweepInterval = 10 * time.Minute

// ModelProviderTestSweepInterval 是检查到期的模型供应商自动测试的间隔；每个供应商的测试间隔由配置
// model_providers.auto_test_interval 决定（第 233 项）。
const ModelProviderTestSweepInterval = 10 * time.Minute

// ModelProviderTestSweepArgs 是模型供应商定期自动测试的周期任务（第 233 项，由 River 的选主节点放入）。
type ModelProviderTestSweepArgs struct{}

// Kind 实现 river.JobArgs。
func (ModelProviderTestSweepArgs) Kind() string { return "model_provider_test_sweep" }

// InsertOpts 实现 river.JobArgsWithInsertOpts：不重试，下一个周期会再次检查。
func (ModelProviderTestSweepArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

// ModelSyncSweepArgs 是模型目录定期同步的周期任务（M6 L，由 River 的选主节点放入）。
type ModelSyncSweepArgs struct{}

// Kind 实现 river.JobArgs。
func (ModelSyncSweepArgs) Kind() string { return "model_sync_sweep" }

// InsertOpts 实现 river.JobArgsWithInsertOpts：不重试，下一个周期会再次检查。
func (ModelSyncSweepArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

// ImageGCInterval 是自定义镜像构建产物回收的检查间隔（plan-custom-images 5.3）。
const ImageGCInterval = time.Hour

// ImageGCArgs 是构建产物回收的周期任务（自定义镜像 CI2；未注入回收器时什么也不做）。
type ImageGCArgs struct{}

// Kind 实现 river.JobArgs。
func (ImageGCArgs) Kind() string { return "image_gc" }

// InsertOpts 实现 river.JobArgsWithInsertOpts：不重试，下一个周期会再次检查。
func (ImageGCArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

// ImageBuildSweepInterval 是自定义镜像构建的派发与清扫间隔（CI3）；新构建排队后另有立即执行的任务。
const ImageBuildSweepInterval = 15 * time.Second

// ImageBuildSweepArgs 派发排队中的构建，结束超时、取消与失联的构建，删除过期日志（未注入时什么也不做）。
type ImageBuildSweepArgs struct{}

// Kind 实现 river.JobArgs。
func (ImageBuildSweepArgs) Kind() string { return "image_build_sweep" }

// InsertOpts 实现 river.JobArgsWithInsertOpts：不重试、不重叠，下一个周期会再次检查。
func (ImageBuildSweepArgs) InsertOpts() river.InsertOpts { return ImageGCArgs{}.InsertOpts() }

// EnqueueImageBuildSweepNow 立即放入一次构建派发（新构建排队后调用；已有等待中的任务时去重）。
func (q *Queue) EnqueueImageBuildSweepNow(ctx context.Context) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.Insert(ctx, ImageBuildSweepArgs{}, nil); err != nil {
		return fmt.Errorf("enqueue image build sweep: %w", err)
	}
	return nil
}

// AgentArtifactSweepInterval 是 Agent 制品拉取的兜底检查间隔（PRD §9.3）；"拉取制品"后另有立即执行的任务。
const AgentArtifactSweepInterval = time.Minute

// AgentArtifactSweepArgs 依次拉取等待中的 Agent 制品（未注入拉取器时什么也不做）。
type AgentArtifactSweepArgs struct{}

// Kind 实现 river.JobArgs。
func (AgentArtifactSweepArgs) Kind() string { return "agent_artifact_sweep" }

// InsertOpts 实现 river.JobArgsWithInsertOpts：不重试、不重叠（运行中的任务会继续领取新的等待项）。
func (AgentArtifactSweepArgs) InsertOpts() river.InsertOpts { return ImageGCArgs{}.InsertOpts() }

// EnqueueAgentArtifactSweepNow 立即放入一次制品拉取（已有等待或运行中的任务时去重）。
func (q *Queue) EnqueueAgentArtifactSweepNow(ctx context.Context) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.Insert(ctx, AgentArtifactSweepArgs{}, nil); err != nil {
		return fmt.Errorf("enqueue agent artifact sweep: %w", err)
	}
	return nil
}

// AgentArtifactGCInterval 是回收对象存储中不再被引用的制品对象的间隔（待确认第 251 项；平台开关关闭时任务什么也不做）。
const AgentArtifactGCInterval = 6 * time.Hour

// AgentArtifactGCArgs 回收不再被任何制品记录引用的制品对象（未注入回收器时什么也不做）。
type AgentArtifactGCArgs struct{}

// Kind 实现 river.JobArgs。
func (AgentArtifactGCArgs) Kind() string { return "agent_artifact_gc" }

// InsertOpts 实现 river.JobArgsWithInsertOpts：不重试、不重叠，下一个周期会再次检查。
func (AgentArtifactGCArgs) InsertOpts() river.InsertOpts { return ImageGCArgs{}.InsertOpts() }

// CapabilitySyncInterval 是短暂故障耗尽重试后的全量对账间隔。
const CapabilitySyncInterval = 15 * time.Minute

// CapabilitySyncArgs 把能力变更推送到运行实例。InstanceID 为空时分发实例任务；TenantID 也为空时做平台周期对账。
// 推送是幂等的，不去重：执行期间发生的变更由后放入的任务覆盖。
type CapabilitySyncArgs struct {
	TenantID   string `json:"tenant_id"`
	InstanceID string `json:"instance_id,omitempty"`
}

// Kind 实现 river.JobArgs。
func (CapabilitySyncArgs) Kind() string { return "capability_sync" }

// InsertOpts 实现 river.JobArgsWithInsertOpts。
func (CapabilitySyncArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 3} }

func periodicCapabilitySyncJob() (river.JobArgs, *river.InsertOpts) {
	// ByQueue 同时隔离旧版默认状态生成的键，避免已完成的旧任务继续阻塞周期对账。
	return CapabilitySyncArgs{}, &river.InsertOpts{UniqueOpts: river.UniqueOpts{ByArgs: true, ByQueue: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable,
		rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}}
}

// EnqueueCapabilitySync 在业务事务中放入一次推送；离线实例在下次启动时得到完整配置。
func (q *Queue) EnqueueCapabilitySync(ctx context.Context, tx pgx.Tx, tenantID, instanceID string) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.InsertTx(ctx, tx, CapabilitySyncArgs{TenantID: tenantID, InstanceID: instanceID}, nil); err != nil {
		return fmt.Errorf("enqueue capability sync: %w", err)
	}
	return nil
}

// CapabilityDrainReleaseArgs 在能力变更自动重启的条件排空释放失败或提交结果未知时，
// 持久保留原启动轮次、排空持有者与待核对重启操作 ID，由 River 退避重试直到 Runtime 确认释放、
// 原重启操作确认提交，或实例退出运行态/进入新启动轮次（D-126）。
type CapabilityDrainReleaseArgs struct {
	TenantID    string `json:"tenant_id"`
	InstanceID  string `json:"instance_id"`
	RunOpID     string `json:"run_op_id"`
	Holder      string `json:"holder"`
	RestartOpID string `json:"restart_op_id,omitempty"`
}

// Kind 实现 river.JobArgs。
func (CapabilityDrainReleaseArgs) Kind() string { return "capability_drain_release" }

// InsertOpts 实现 river.JobArgsWithInsertOpts：投入专用队列 QueueCapabilityAutoRestart，
// 既保证滚动升级期间旧版（f9d5b303）worker 不会误领，也保证 DrainV2Only 回滚排空模式可消费待释放补偿任务（D-126）。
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

// EnqueueCapabilityDrainRelease 放入一次可重试的条件排空持有者释放 / 提交对账任务（D-126）。
func (q *Queue) EnqueueCapabilityDrainRelease(ctx context.Context, args CapabilityDrainReleaseArgs) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.Insert(ctx, args, nil); err != nil {
		return fmt.Errorf("enqueue capability drain release: %w", err)
	}
	return nil
}

// EnqueueCapabilityDrainReleaseTx 在现有事务内放入条件排空持有者释放 / 提交对账任务（D-126）。
func (q *Queue) EnqueueCapabilityDrainReleaseTx(ctx context.Context, tx pgx.Tx, args CapabilityDrainReleaseArgs) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.InsertTx(ctx, tx, args, nil); err != nil {
		return fmt.Errorf("enqueue capability drain release: %w", err)
	}
	return nil
}

// EgressSyncArgs 是把出站策略下发到节点的任务（规则变化时立即放入；另每 30 秒周期执行，覆盖规则到期与补发）。
type EgressSyncArgs struct{}

// Kind 实现 river.JobArgs。
func (EgressSyncArgs) Kind() string { return "egress_sync" }

// InsertOpts 实现 river.JobArgsWithInsertOpts。任务不设唯一性：River 的唯一性必须覆盖 running 状态，执行中（含 Work
// 返回后、异步完成器写回 completed 之前）放入的任务会被当作重复丢弃，而执行中的任务可能已读过变更提交前的状态，
// 变更就要等下一个周期（最长 30 秒）才下发，新实例在这段时间里没有出站策略。改为每次变更都放入任务，执行时串行并合并
// （egressSyncWorker）。
func (EgressSyncArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 3}
}

// EgressSyncInterval 是出站策略的周期下发间隔（需求文档 §8.6.7：规则变更 60 秒内生效）。
const EgressSyncInterval = 30 * time.Second

// EnqueueEgressSync 在事务 tx 中放入一次出站策略下发。
func (q *Queue) EnqueueEgressSync(ctx context.Context, tx pgx.Tx) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.InsertTx(ctx, tx, EgressSyncArgs{}, nil); err != nil {
		return fmt.Errorf("enqueue egress sync: %w", err)
	}
	return nil
}

// EnqueueEgressSyncNow 放入一次出站策略下发（不在事务中；实例隧道连上时使用，D-061）。
func (q *Queue) EnqueueEgressSyncNow(ctx context.Context) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.Insert(ctx, EgressSyncArgs{}, nil); err != nil {
		return fmt.Errorf("enqueue egress sync: %w", err)
	}
	return nil
}

// EgressExpiryArgs 是临时出站规则到期前 1 天的提醒（需求文档 §8.6.7）。ExpiresAt 参与去重：规则被重建后得到新任务。
type EgressExpiryArgs struct {
	TenantID  string    `json:"tenant_id"`
	RuleID    string    `json:"rule_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Kind 实现 river.JobArgs。
func (EgressExpiryArgs) Kind() string { return "egress_rule_expiry_notice" }

// InsertOpts 实现 river.JobArgsWithInsertOpts。
func (EgressExpiryArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 5, UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

// ScheduleEgressExpiryNotice 在事务 tx 中安排规则到期前 1 天的提醒；距到期不足 1 小时的规则不提醒。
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

// ModelGatewayOperationArgs 是推进模型网关外部连接的一个异步操作（托管轮换推理 Key，PR E.7）的任务。
type ModelGatewayOperationArgs struct {
	TenantID    string `json:"tenant_id"`
	OperationID string `json:"operation_id"`
}

// Kind 实现 river.JobArgs。
func (ModelGatewayOperationArgs) Kind() string { return "model_gateway_operation" }

// InsertOpts 实现 river.JobArgsWithInsertOpts：同一操作只有一个任务；重试只用于数据库等意外错误（重试时发现操作停在执行中即按
// 中断结束，不会再次轮换）。10 次尝试的退避合计约 4 小时，足以跨过数据库切换等短时故障；仍被丢弃时，下一次轮换请求重新放入任务。
func (ModelGatewayOperationArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 10, UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

// EnqueueModelGatewayOperation 在事务 tx 中放入推进模型网关操作的任务。
func (q *Queue) EnqueueModelGatewayOperation(ctx context.Context, tx pgx.Tx, tenantID, operationID string) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.InsertTx(ctx, tx, ModelGatewayOperationArgs{TenantID: tenantID, OperationID: operationID}, nil); err != nil {
		return fmt.Errorf("enqueue model gateway operation %s: %w", operationID, err)
	}
	return nil
}

// Queue 在业务事务中写入任务。控制面进程中由 NewQueue 创建的 River 客户端提供；没有启动 worker 时任务留在表中，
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

// EnqueueCapabilityAutoRestartOperation 在事务 tx 中放入推进自动能力重启操作的任务（仅投入 QueueCapabilityAutoRestart，
// 确保滚动升级期间仅消费 default / instance_operation_v2 的旧版 worker 不会领取并跳过停机前活跃度复核，D-126）。
func (q *Queue) EnqueueCapabilityAutoRestartOperation(ctx context.Context, tx pgx.Tx, tenantID, operationID string) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if _, err := q.client.InsertTx(ctx, tx, CapabilityAutoRestartOpArgs{TenantID: tenantID, OperationID: operationID}, nil); err != nil {
		return fmt.Errorf("enqueue capability auto-restart operation %s: %w", operationID, err)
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

// QueueHeartbeatStaleThreshold 是判定 River 队列心跳陈旧的阈值：River v0.49 的 producer 默认每 10 分钟刷新一次
// river_queue.updated_at（queueReportIntervalDefault = 10m），取 2.5 倍（25 分钟）避免正常周期内误判为 degraded。
const QueueHeartbeatStaleThreshold = 25 * time.Minute

// drainV2HolderSweepInterval 是 DrainV2Only 回滚排空模式下复扫 capability_drain_holders 的轮询上限（D-126）：
// 表为空时不插入任何 River 任务；存在尚未到期的预写记录时会按最早到期时刻提前唤醒，并在到期后立即调度释放。
var drainV2HolderSweepInterval = 2 * time.Second

// Runner 是运行中的 River 客户端。
type Runner struct {
	client     *river.Client[pgx.Tx]
	controller *Controller
	hasWorkers bool
	started    atomic.Bool

	drainMu     sync.Mutex
	drainCancel context.CancelFunc
	drainDone   chan struct{}
}

// Stop 等待进行中的任务结束后停止（受 ctx 约束）。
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

// QueueStatus 返回默认任务队列的状态（ok / degraded / unknown），供系统状态接口汇总。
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

// NewQueue 创建队列并注册控制器的 worker。workers 为 0 时只用于写入任务，不要调用 Runner.Start。
func NewQueue(pool *pgxpool.Pool, c *Controller, workers int, logger *slog.Logger) (*Queue, *Runner, error) {
	ws := river.NewWorkers()
	river.AddWorker(ws, &operationWorker{c: c})
	river.AddWorker(ws, &capabilityAutoRestartOpWorker{c: c})
	river.AddWorker(ws, &purgeWorker{c: c})
	river.AddWorker(ws, &idleSweepWorker{c: c})
	river.AddWorker(ws, &reclaimSweepWorker{c: c})
	river.AddWorker(ws, &breakGlassSweepWorker{c: c})
	river.AddWorker(ws, &tenantPurgeWorker{c: c})
	river.AddWorker(ws, &snapshotScheduleWorker{c: c})
	river.AddWorker(ws, &runtimeRolloutWorker{c: c})
	river.AddWorker(ws, &runtimeVerificationWorker{c: c})
	river.AddWorker(ws, &egressSyncWorker{c: c, pool: pool})
	river.AddWorker(ws, &egressExpiryWorker{c: c})
	river.AddWorker(ws, &usageRollupWorker{c: c})
	river.AddWorker(ws, &capabilitySyncWorker{c: c})
	river.AddWorker(ws, &capabilityDrainReleaseWorker{c: c})
	river.AddWorker(ws, &modelSyncSweepWorker{c: c})
	river.AddWorker(ws, &modelProviderTestSweepWorker{c: c})
	river.AddWorker(ws, &modelGatewayOperationWorker{c: c})
	river.AddWorker(ws, &imageGCWorker{c: c})
	river.AddWorker(ws, &imageBuildSweepWorker{c: c})
	river.AddWorker(ws, &sandboxSessionWorker{c: c})
	river.AddWorker(ws, &agentArtifactSweepWorker{c: c})
	river.AddWorker(ws, &backendCostSweepWorker{c: c})
	river.AddWorker(ws, &agentArtifactGCWorker{c: c})
	river.AddWorker(ws, &environmentProbeWorker{c: c})
	river.AddWorker(ws, &environmentBackfillWorker{c: c})
	cfg := &river.Config{
		Logger:  logger,
		Workers: ws,
	}
	if workers > 0 {
		if c.o.DrainV2Only {
			v2Workers, capWorkers := splitDrainV2Workers(workers)
			cfg.Queues = map[string]river.QueueConfig{
				QueueOperationV2:           {MaxWorkers: v2Workers},
				QueueCapabilityAutoRestart: {MaxWorkers: capWorkers},
			}
		} else {
			defaultWorkers, v2Workers, capWorkers := splitLifecycleWorkers(workers)
			cfg.Queues = map[string]river.QueueConfig{
				river.QueueDefault:         {MaxWorkers: defaultWorkers},
				QueueOperationV2:           {MaxWorkers: v2Workers},
				QueueCapabilityAutoRestart: {MaxWorkers: capWorkers},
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
				river.PeriodicInterval(EgressSyncInterval),
				func() (river.JobArgs, *river.InsertOpts) { return EgressSyncArgs{}, nil },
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
	q := &Queue{client: client}
	c.queue = q
	return q, &Runner{client: client, controller: c, hasWorkers: workers > 0}, nil
}

// Start 开始执行任务；在 DrainV2Only 回滚排空模式下启动只处理 capability_drain_holders 的轻量化清扫循环，
// 启动时立即扫描一次并在后续预写记录到期时准时补调度至 QueueCapabilityAutoRestart（表为空时不插入任何任务，D-126）。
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

// splitLifecycleWorkers 在默认队列、instance_operation_v2 与自动能力重启专用队列之间分配总并发上限：
// workers >= 3 时三队列之和严格等于配置值 workers（不突破数据库连接预算）；workers <= 2 时各保底 1 个槽位以维持三队列存活。
func splitLifecycleWorkers(workers int) (defaultWorkers, v2Workers, capRestartWorkers int) {
	if workers <= 2 {
		return 1, 1, 1
	}
	defaultWorkers = max(1, workers/4)
	capRestartWorkers = max(1, workers/8)
	return defaultWorkers, max(1, workers-defaultWorkers-capRestartWorkers), capRestartWorkers
}

func splitDrainV2Workers(workers int) (v2Workers, capRestartWorkers int) {
	if workers <= 1 {
		return 1, 1
	}
	capRestartWorkers = max(1, workers/4)
	return max(1, workers-capRestartWorkers), capRestartWorkers
}

// CompleteOperationJobTx 在同一业务事务内将已交接的默认队列任务标记为 completed：
// River Worker 执行上下文就绪时调用官方 river.JobCompleteTx，直接调用 Work（未经过 Runner 注入 client context）时通过同一 Pilot 原子写入。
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

// Work 推进一个实例操作；从旧版默认队列领取到在途任务时，在同一事务内完成协议认领、插入 QueueOperationV2 任务并将原默认队列任务标为 completed。
func (w *operationWorker) Work(ctx context.Context, job *river.Job[OperationArgs]) error {
	if job.Queue != QueueOperationV2 {
		return w.c.handoffOperationToV2(ctx, job)
	}
	return w.c.Advance(ctx, job.Args.TenantID, job.Args.OperationID)
}

// Timeout 为 Runtime 配置调用及状态记录预留完整执行时间。
func (w *operationWorker) Timeout(*river.Job[OperationArgs]) time.Duration {
	return runtimeConfigureTimeout + 2*time.Minute
}

type capabilityAutoRestartOpWorker struct {
	river.WorkerDefaults[CapabilityAutoRestartOpArgs]
	c *Controller
}

// Work 推进自动能力重启操作（仅由支持停机前复核排空门闸与活跃回合的新版 worker 执行，D-126）。
func (w *capabilityAutoRestartOpWorker) Work(ctx context.Context, job *river.Job[CapabilityAutoRestartOpArgs]) error {
	return w.c.Advance(ctx, job.Args.TenantID, job.Args.OperationID)
}

// Timeout 为自动能力重启的停机前复核与启动配置预留完整执行时间。
func (w *capabilityAutoRestartOpWorker) Timeout(*river.Job[CapabilityAutoRestartOpArgs]) time.Duration {
	return runtimeConfigureTimeout + 2*time.Minute
}

type purgeWorker struct {
	river.WorkerDefaults[PurgeArgs]
	c *Controller
}

// Work 在删除宽限期后推进实例清除。
func (w *purgeWorker) Work(ctx context.Context, job *river.Job[PurgeArgs]) error {
	return w.c.Purge(ctx, job.Args.TenantID, job.Args.InstanceID)
}

type idleSweepWorker struct {
	river.WorkerDefaults[IdleSweepArgs]
	c *Controller
}

// Work 检查空闲实例并按策略发起休眠。
func (w *idleSweepWorker) Work(ctx context.Context, _ *river.Job[IdleSweepArgs]) error {
	return w.c.sweepIdle(ctx)
}

// Timeout 限制一轮空闲检查，避免占用 worker 超过五分钟。
func (w *idleSweepWorker) Timeout(*river.Job[IdleSweepArgs]) time.Duration { return 5 * time.Minute }

type reclaimSweepWorker struct {
	river.WorkerDefaults[ReclaimSweepArgs]
	c *Controller
}

// Work 检查长期未用实例并按策略发起回收。
func (w *reclaimSweepWorker) Work(ctx context.Context, _ *river.Job[ReclaimSweepArgs]) error {
	return w.c.sweepReclaim(ctx)
}

// Timeout 限制一轮回收检查，剩余实例由后续周期继续处理。
func (w *reclaimSweepWorker) Timeout(*river.Job[ReclaimSweepArgs]) time.Duration {
	return 10 * time.Minute
}

type snapshotScheduleWorker struct {
	river.WorkerDefaults[SnapshotScheduleArgs]
	c *Controller
}

// Work 创建到期快照并回收超出保留策略的快照。
func (w *snapshotScheduleWorker) Work(ctx context.Context, _ *river.Job[SnapshotScheduleArgs]) error {
	return w.c.sweepSnapshots(ctx)
}

// Timeout 限制一轮快照调度与保留策略检查。
func (w *snapshotScheduleWorker) Timeout(*river.Job[SnapshotScheduleArgs]) time.Duration {
	return 10 * time.Minute
}

type tenantPurgeWorker struct {
	river.WorkerDefaults[TenantPurgeArgs]
	c *Controller
}

// Work 清除删除宽限期已结束的租户。
func (w *tenantPurgeWorker) Work(ctx context.Context, _ *river.Job[TenantPurgeArgs]) error {
	return w.c.sweepTenantDeletions(ctx)
}

// Timeout 限制一轮租户清除任务的执行时间。
func (w *tenantPurgeWorker) Timeout(*river.Job[TenantPurgeArgs]) time.Duration {
	return 10 * time.Minute
}

type breakGlassSweepWorker struct {
	river.WorkerDefaults[BreakGlassSweepArgs]
	c *Controller
}

// Work 处理到期授权并吊销对应的受控访问会话。
func (w *breakGlassSweepWorker) Work(ctx context.Context, _ *river.Job[BreakGlassSweepArgs]) error {
	return w.c.sweepBreakGlass(ctx)
}

// Timeout 限制一轮授权过期检查与会话吊销。
func (w *breakGlassSweepWorker) Timeout(*river.Job[BreakGlassSweepArgs]) time.Duration {
	return 5 * time.Minute
}

type capabilitySyncWorker struct {
	river.WorkerDefaults[CapabilitySyncArgs]
	c *Controller
}

// Work 为指定实例推送能力配置，失败交给 River 重试。
func (w *capabilitySyncWorker) Work(ctx context.Context, job *river.Job[CapabilitySyncArgs]) error {
	return w.c.syncCapabilities(ctx, job.Args.TenantID, job.Args.InstanceID)
}

// Timeout 为能力安装与模型同步预留完整调用时间。
func (w *capabilitySyncWorker) Timeout(*river.Job[CapabilitySyncArgs]) time.Duration {
	return 15 * time.Minute
}

type capabilityDrainReleaseWorker struct {
	river.WorkerDefaults[CapabilityDrainReleaseArgs]
	c *Controller
}

// Work 对账未知的重启事务提交结果或重试释放失败的条件排空持有者（D-126）。
func (w *capabilityDrainReleaseWorker) Work(ctx context.Context, job *river.Job[CapabilityDrainReleaseArgs]) error {
	return w.c.reconcileCapabilityDrainRelease(ctx, job.Args)
}

// NextRetry 使用温和的指数退避（500ms 起、上限 30s），快速恢复短暂 503 或行锁等待。
func (w *capabilityDrainReleaseWorker) NextRetry(job *river.Job[CapabilityDrainReleaseArgs]) time.Time {
	shift := min(max(job.Attempt-1, 0), 6)
	delay := min(500*time.Millisecond<<shift, 30*time.Second)
	return timeNow().Add(delay)
}

// Timeout 限制单次条件排空释放 / 对账的执行时间。
func (w *capabilityDrainReleaseWorker) Timeout(*river.Job[CapabilityDrainReleaseArgs]) time.Duration {
	return time.Minute
}

type usageRollupWorker struct {
	river.WorkerDefaults[UsageRollupArgs]
	c *Controller
}

// Work 汇总截至当前时间的用量；未配置汇总器时跳过。
func (w *usageRollupWorker) Work(ctx context.Context, _ *river.Job[UsageRollupArgs]) error {
	if w.c.usage == nil {
		return nil
	}
	return w.c.usage.RollupUsage(ctx, timeNow())
}

// Timeout 限制一轮用量汇总的执行时间。
func (w *usageRollupWorker) Timeout(*river.Job[UsageRollupArgs]) time.Duration {
	return 10 * time.Minute
}

type modelGatewayOperationWorker struct {
	river.WorkerDefaults[ModelGatewayOperationArgs]
	c *Controller
}

// Work 推进模型网关异步操作；未配置执行方时跳过。
func (w *modelGatewayOperationWorker) Work(ctx context.Context, job *river.Job[ModelGatewayOperationArgs]) error {
	if w.c.modelGatewayOps == nil {
		return nil
	}
	return w.c.modelGatewayOps.AdvanceModelGatewayOperation(ctx, job.Args.TenantID, job.Args.OperationID)
}

// Timeout 比 Gateway 上一次轮换的上限（2 分钟）多留出调用与记录的时间。
func (w *modelGatewayOperationWorker) Timeout(*river.Job[ModelGatewayOperationArgs]) time.Duration {
	return 4 * time.Minute
}

type modelProviderTestSweepWorker struct {
	river.WorkerDefaults[ModelProviderTestSweepArgs]
	c *Controller
}

// Work 测试已启用自动测试的模型供应商。
func (w *modelProviderTestSweepWorker) Work(ctx context.Context, _ *river.Job[ModelProviderTestSweepArgs]) error {
	if w.c.providerTests == nil {
		return nil
	}
	return w.c.providerTests.SweepModelProviderTests(ctx, timeNow())
}

// Timeout 覆盖一批供应商的测试（每次至多 10 秒）。
func (w *modelProviderTestSweepWorker) Timeout(*river.Job[ModelProviderTestSweepArgs]) time.Duration {
	return 15 * time.Minute
}

type modelSyncSweepWorker struct {
	river.WorkerDefaults[ModelSyncSweepArgs]
	c *Controller
}

// Work 同步需要刷新的上游模型目录。
func (w *modelSyncSweepWorker) Work(ctx context.Context, _ *river.Job[ModelSyncSweepArgs]) error {
	if w.c.modelSync == nil {
		return nil
	}
	return w.c.modelSync.SweepModelSync(ctx, timeNow())
}

// Timeout 覆盖一批（最多 50 个连接，每个经 Gateway 读取最多 10 秒）。
func (w *modelSyncSweepWorker) Timeout(*river.Job[ModelSyncSweepArgs]) time.Duration {
	return 15 * time.Minute
}

type imageGCWorker struct {
	river.WorkerDefaults[ImageGCArgs]
	c *Controller
}

// Work 清理不再被引用的自定义镜像构建产物。
func (w *imageGCWorker) Work(ctx context.Context, _ *river.Job[ImageGCArgs]) error {
	if w.c.imageGC == nil {
		return nil
	}
	return w.c.imageGC.SweepImageGC(ctx, timeNow())
}

// Timeout 覆盖一批（最多 100 个构建，每个删除 manifest 最多 30 秒）。
func (w *imageGCWorker) Timeout(*river.Job[ImageGCArgs]) time.Duration { return 30 * time.Minute }

type agentArtifactSweepWorker struct {
	river.WorkerDefaults[AgentArtifactSweepArgs]
	c *Controller
}

// Work 拉取待处理的 Agent 制品。
func (w *agentArtifactSweepWorker) Work(ctx context.Context, _ *river.Job[AgentArtifactSweepArgs]) error {
	if w.c.agentArtifacts == nil {
		return nil
	}
	return w.c.agentArtifacts.SweepAgentArtifacts(ctx)
}

// Timeout 覆盖一轮拉取（单个制品 25 分钟，一轮最多 50 分钟）。
func (w *agentArtifactSweepWorker) Timeout(*river.Job[AgentArtifactSweepArgs]) time.Duration {
	return time.Hour
}

type imageBuildSweepWorker struct {
	river.WorkerDefaults[ImageBuildSweepArgs]
	c *Controller
}

// Work 派发待处理构建并清扫构建状态。
func (w *imageBuildSweepWorker) Work(ctx context.Context, _ *river.Job[ImageBuildSweepArgs]) error {
	if w.c.imageBuild == nil {
		return nil
	}
	return w.c.imageBuild.SweepImageBuilds(ctx, timeNow())
}

// Timeout 覆盖一批派发（每个构建下发指令最多 15 秒）与日志清扫。
func (w *imageBuildSweepWorker) Timeout(*river.Job[ImageBuildSweepArgs]) time.Duration {
	return 10 * time.Minute
}

// NewInsertOnlyQueue 创建只写入任务、不执行任务的队列：供不运行控制器的进程（Gateway 访问唤醒）在事务中放入操作，
// 由控制面的 worker 执行。
func NewInsertOnlyQueue(pool *pgxpool.Pool, logger *slog.Logger) (*Queue, error) {
	q, _, err := NewQueue(pool, NewController(Options{Logger: logger}), 0, logger)
	return q, err
}

// egressSyncLockID 是串行化出站同步的 advisory lock（会话级，跨副本只有一个同步在执行；连接断开时随会话释放）。
const egressSyncLockID = `hashtextextended('opengent.egress_sync', 0)`

// egressSyncLockWait 是另一个出站同步正在执行时本任务的等待间隔（River snooze，不消耗重试次数）。
const egressSyncLockWait = time.Second

type egressSyncWorker struct {
	river.WorkerDefaults[EgressSyncArgs]
	c    *Controller
	pool *pgxpool.Pool
}

// Work 在 advisory lock 下执行一次出站同步。拿到锁后先删除其余等待中的出站同步任务再读取状态：删除时可见的任务，
// 其放入事务（连同变更）已经提交，本次读取一定包含这些变更；之后提交的变更各自留有任务。并发执行会让较旧的策略后发、
// 覆盖较新的版本摘要，因此必须串行。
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
	defer func() {
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(uctx, `SELECT pg_advisory_unlock(`+egressSyncLockID+`)`); err != nil {
			// 解锁失败时关闭连接（不放回连接池），锁随会话释放。
			_ = conn.Conn().Close(uctx)
		}
	}()
	if w.c.queue != nil && w.c.queue.client != nil {
		if _, err := w.c.queue.client.JobDeleteMany(ctx, river.NewJobDeleteManyParams().
			Kinds(job.Kind).States(rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStateRetryable).
			First(egressSyncCoalesceLimit)); err != nil {
			return fmt.Errorf("coalesce queued egress syncs: %w", err)
		}
	}
	return w.sync(ctx)
}

// egressSyncCoalesceLimit 是一次合并删除的等待任务上限；超出的任务照常执行（各自再合并）。
const egressSyncCoalesceLimit = 1000

func (w *egressSyncWorker) sync(ctx context.Context) error {
	if w.c.nodeSettings != nil {
		// 节点设置与出站策略相互独立：下发失败只记日志，不影响出站策略（下一轮重试）。
		if err := w.c.nodeSettings.SyncNodeSettings(ctx, timeNow()); err != nil && ctx.Err() == nil {
			w.c.o.Logger.WarnContext(ctx, "sync node settings", "error", err)
		}
	}
	if w.c.egress == nil {
		return nil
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

// Timeout 限制同步持有全局 advisory lock 的时间。
func (w *egressSyncWorker) Timeout(*river.Job[EgressSyncArgs]) time.Duration { return 2 * time.Minute }

type egressExpiryWorker struct {
	river.WorkerDefaults[EgressExpiryArgs]
	c *Controller
}

// Work 提醒仍然有效的临时出站规则即将到期。
func (w *egressExpiryWorker) Work(ctx context.Context, job *river.Job[EgressExpiryArgs]) error {
	if w.c.egress == nil {
		return nil
	}
	return w.c.egress.NotifyEgressExpiry(ctx, job.Args.TenantID, job.Args.RuleID, job.Args.ExpiresAt)
}

// SandboxSessionInterval 是沙箱会话上限检查的间隔（M7-5）：强制重启在上限前 5 分钟（默认），检查必须明显更频繁。
const SandboxSessionInterval = time.Minute

// SandboxSessionSweepArgs 是沙箱单次运行上限前计划内重启的周期任务（M7-5，由 River 的选主节点放入）。
type SandboxSessionSweepArgs struct{}

// Kind 实现 river.JobArgs。
func (SandboxSessionSweepArgs) Kind() string { return "sandbox_session_sweep" }

// InsertOpts 实现 river.JobArgsWithInsertOpts：不重试、不重叠，下一个周期会再次检查。
func (SandboxSessionSweepArgs) InsertOpts() river.InsertOpts { return IdleSweepArgs{}.InsertOpts() }

type sandboxSessionWorker struct {
	river.WorkerDefaults[SandboxSessionSweepArgs]
	c *Controller
}

// Work 在沙箱运行时限前按策略计划重启。
func (w *sandboxSessionWorker) Work(ctx context.Context, _ *river.Job[SandboxSessionSweepArgs]) error {
	if w.c.sandboxSessions == nil {
		return nil
	}
	return w.c.sandboxSessions.SweepSessions(ctx, timeNow())
}

// Timeout 覆盖一轮的会话上限读取（每个最多 30 秒，8 个并发）、活跃度查询与重启发起。
func (w *sandboxSessionWorker) Timeout(*river.Job[SandboxSessionSweepArgs]) time.Duration {
	return 5 * time.Minute
}

// RuntimeRolloutInterval is the release and blocked-version reconciliation interval.
const RuntimeRolloutInterval = 5 * time.Minute

// RuntimeRolloutSweepArgs reconciles rollouts and blocked versions every five minutes.
type RuntimeRolloutSweepArgs struct{}

// Kind implements river.JobArgs.
func (RuntimeRolloutSweepArgs) Kind() string { return "runtime_rollout_sweep" }

// InsertOpts prevents overlapping periodic work; the next sweep retries failures.
func (RuntimeRolloutSweepArgs) InsertOpts() river.InsertOpts { return IdleSweepArgs{}.InsertOpts() }

type runtimeRolloutWorker struct {
	river.WorkerDefaults[RuntimeRolloutSweepArgs]
	c *Controller
}

// Work 推进 Runtime 发布计划与拉黑版本的替换。
func (w *runtimeRolloutWorker) Work(ctx context.Context, _ *river.Job[RuntimeRolloutSweepArgs]) error {
	return w.c.sweepRuntimeRollouts(ctx)
}

// Timeout 限制一轮版本发布调和的执行时间。
func (w *runtimeRolloutWorker) Timeout(*river.Job[RuntimeRolloutSweepArgs]) time.Duration {
	return 5 * time.Minute
}

// RuntimeVerificationSweepArgs advances verification instances once per minute.
type RuntimeVerificationSweepArgs struct{}

// Kind implements river.JobArgs.
func (RuntimeVerificationSweepArgs) Kind() string { return "runtime_verification_sweep" }

// InsertOpts prevents overlapping sweeps across platform replicas.
func (RuntimeVerificationSweepArgs) InsertOpts() river.InsertOpts {
	return IdleSweepArgs{}.InsertOpts()
}

type runtimeVerificationWorker struct {
	river.WorkerDefaults[RuntimeVerificationSweepArgs]
	c *Controller
}

// Work 推进待验证 Runtime 的验证实例。
func (w *runtimeVerificationWorker) Work(ctx context.Context, _ *river.Job[RuntimeVerificationSweepArgs]) error {
	if w.c.runtimeVerification == nil {
		return nil
	}
	return w.c.runtimeVerification.SweepVerifications(ctx, timeNow())
}

// Timeout 限制一轮 Runtime 验证状态检查的执行时间。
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

// Timeout 覆盖一轮回收（逐个对象在事务中判断并删除）。
func (w *agentArtifactGCWorker) Timeout(*river.Job[AgentArtifactGCArgs]) time.Duration {
	return 30 * time.Minute
}
