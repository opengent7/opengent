package lifecycle

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/envid"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/node"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// 含包安装耗时，River worker 超时须覆盖此预算。
const runtimeConfigureTimeout = 8 * time.Minute

const (
	phaseSchedule               = "schedule"
	phaseEnsure                 = "ensure"
	phaseAwaitEnsure            = "await_ensure"
	phaseConfigure              = "configure"
	phaseAwaitReady             = "await_ready"
	phaseDrainBeforeStop        = "drain_before_stop"
	phaseRevokeBeforeStop       = "revoke_sessions_before_stop"
	phaseRevokeBeforeConfigure  = "revoke_sessions_before_configure"
	phaseStop                   = "stop"
	phaseAwaitStop              = "await_stop"
	phaseStopWithPendingRevoke  = "stop_with_pending_session_revoke"
	phaseAwaitStopPendingRevoke = "await_stop_with_pending_session_revoke"
	phaseDelete                 = "delete"
	phaseAwaitDelete            = "await_delete"
)

const (
	ReasonNoCapacity                = "NO_CAPACITY"
	ReasonCancelled                 = "CANCELLED"
	ReasonNodeUnavailable           = "NODE_UNAVAILABLE"
	ReasonNodeFailed                = "NODE_OPERATION_FAILED"
	ReasonNodeTimeout               = "NODE_TIMEOUT"
	ReasonRuntimeNotReady           = "RUNTIME_NOT_READY"
	ReasonSessionRevokeFailed       = "SESSION_REVOKE_FAILED"
	ReasonNodeRemoved               = "NODE_REMOVED"
	ReasonInstanceNotFound          = "INSTANCE_NOT_FOUND"
	ReasonHostFirewallUnhealthy     = "HOST_FIREWALL_UNHEALTHY"
	ReasonInstanceClassDeleted      = "INSTANCE_CLASS_DELETED"
	ReasonPoolGrantRevoked          = "POOL_GRANT_REVOKED"
	ReasonRegistrySecretForbidden   = provider.CodeRegistrySecretForbidden
	ReasonImagePrepareFailed        = provider.CodeImagePrepareFailed
	ReasonCapabilityRestartDeferred = "CAPABILITY_RESTART_DEFERRED"
)

var (
	errInstanceClassDeleted = errors.New("instance class deleted")
	errPoolGrantRevoked     = errors.New("pool target grant revoked")
)

var errNoCustomImageSandbox = fmt.Errorf("%w: no sandbox target can run this custom image", domain.ErrNoCapacity)

var ErrIdentityUnconfigured = errors.New("instance identity bootstrap is not configured")

var timeNow = func() time.Time { return time.Now().UTC() }

type Store interface {
	WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error
	WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error
}

type ConfigSource func(ctx context.Context, inst sqlc.AgentInstance, opts ConfigOptions) (runtimeagent.ConfigRequest, error)

type ConfigOptions struct {
	Substitute bool
	// false 时禁止直接向实例注入模型 Key。
	UserIsolation bool
	ModelGateway  bool
	// 旧版 Runtime 不支持时跳过代理型 MCP，绝不回退明文凭据。
	MCPGateway    bool
	ManagedPolicy bool
	Undrain       bool
	DrainRunID    string
}

type CapabilitySource func(ctx context.Context, inst sqlc.AgentInstance, opts ConfigOptions) (*runtimeagent.Capabilities, error)

type ModelSource func(ctx context.Context, inst sqlc.AgentInstance, opts ConfigOptions) (models runtimeagent.ModelsRequest, ok bool, err error)

type Options struct {
	Logger              *slog.Logger
	Store               Store
	Audit               *audit.Recorder
	Nodes               tunnel.NodeControl
	ProviderFor         func(context.Context, sqlc.AgentInstance) Provider
	SandboxLimits       func(t sandbox.Target, checked *provider.ResourceLimits) provider.ResourceLimits
	SandboxCapabilities func(t sandbox.Target) provider.Capabilities
	SandboxShape        func(t sandbox.Target, res provider.Resources) (string, bool)
	TunnelBootstrap     func(ctx context.Context, inst sqlc.AgentInstance, tunnel bool) (map[string]string, error)
	PlatformCert        tls.Certificate
	PlatformCAPEM       string
	Config              ConfigSource
	Snapshots           SnapshotStorage

	EnsureTimeout     time.Duration
	ReadyTimeout      time.Duration
	ScheduleTimeout   time.Duration
	StopTimeout       time.Duration
	StopGrace         time.Duration
	MaxAttempts       int
	PollInterval      time.Duration
	IdleCheckInterval time.Duration
	// 回滚排空模式：仅消费 v2 与自动能力重启队列，不注册周期清扫也不消费 default。
	DrainV2Only bool
}

type ReclaimSweeper interface {
	SweepReclaim(ctx context.Context, now time.Time) error
}

type RuntimeRolloutSweeper interface {
	Sweep(ctx context.Context, now time.Time) error
}

type SnapshotScheduler interface {
	SweepSnapshots(ctx context.Context, now time.Time) error
}

type TenantPurger interface {
	SweepDeletions(ctx context.Context, now time.Time) error
}

type BreakGlassSweeper interface {
	Sweep(ctx context.Context, now time.Time) error
}

type SandboxSessionSweeper interface {
	SweepSessions(ctx context.Context, now time.Time) error
}

func (c *Controller) SetSandboxSessionSweeper(s SandboxSessionSweeper) { c.sandboxSessions = s }

type IdleSweeper interface {
	SweepIdle(ctx context.Context, now time.Time) error
}

type Controller struct {
	o                   Options
	nodeProvider        Provider
	queue               *Queue
	configMu            sync.Mutex
	configByOp          map[string]*configEntry
	pauseMu             sync.Mutex
	pausedOps           map[string]struct{}
	idle                IdleSweeper
	sandboxSessions     SandboxSessionSweeper
	reclaim             ReclaimSweeper
	breakGlass          BreakGlassSweeper
	tenantPurger        TenantPurger
	runtimeVerification RuntimeVerificationSweeper
	snapshotSched       SnapshotScheduler
	runtimeRollout      RuntimeRolloutSweeper
	egress              EgressSyncer
	nodeSettings        NodeSettingsSyncer
	usage               UsageRoller
	modelSync           ModelSyncSweeper
	providerTests       ModelProviderTestSweeper
	backendCosts        BackendCostSweeper
	modelGatewayOps     ModelGatewayOperator
	alertDeliverer      AlertDeliverer
	imageGC             ImageGCSweeper
	imageBuild          ImageBuildSweeper
	agentArtifacts      AgentArtifactSweeper
	agentArtifactGC     AgentArtifactCollector
	agentPackages       func(context.Context, sqlc.AgentInstance) ([]provider.AgentPackage, provider.AgentPackageOptions)
	registryAuth        func(context.Context, sqlc.AgentInstance) (*provider.RegistryAuth, error)
	caps                CapabilitySource
	models              ModelSource
	notifier            *notify.Notifier
	hibernateGrace      func(context.Context, sqlc.AgentInstance) (time.Duration, error)
}

type ModelSyncSweeper interface {
	SweepModelSync(ctx context.Context, now time.Time) error
}

type ModelGatewayOperator interface {
	AdvanceModelGatewayOperation(ctx context.Context, tenantID, operationID string) error
}

type AlertDeliverer interface {
	DeliverAlertJob(ctx context.Context, tenantID, channelID, deliveryID, eventType, severity, title, summary, metadataJSON string, occurredAt time.Time, attempt int) error
}

func (c *Controller) SetAlertDeliverer(d AlertDeliverer) { c.alertDeliverer = d }

func (c *Controller) SetModelGatewayOperator(o ModelGatewayOperator) { c.modelGatewayOps = o }

func (c *Controller) SetModelSyncSweeper(s ModelSyncSweeper) { c.modelSync = s }

type ModelProviderTestSweeper interface {
	SweepModelProviderTests(ctx context.Context, now time.Time) error
}

func (c *Controller) SetModelProviderTestSweeper(s ModelProviderTestSweeper) { c.providerTests = s }

type ImageGCSweeper interface {
	SweepImageGC(ctx context.Context, now time.Time) error
}

type ImageBuildSweeper interface {
	SweepImageBuilds(ctx context.Context, now time.Time) error
}

type AgentArtifactSweeper interface {
	SweepAgentArtifacts(ctx context.Context) error
}

func (c *Controller) SetAgentPackageSource(fn func(context.Context, sqlc.AgentInstance) ([]provider.AgentPackage, provider.AgentPackageOptions)) {
	c.agentPackages = fn
}

func (c *Controller) SetAgentArtifactSweeper(s AgentArtifactSweeper) { c.agentArtifacts = s }

type AgentArtifactCollector interface {
	CollectAgentArtifactObjects(ctx context.Context) (int, error)
}

func (c *Controller) SetAgentArtifactCollector(g AgentArtifactCollector) { c.agentArtifactGC = g }

func (c *Controller) SetImageBuildSweeper(s ImageBuildSweeper) { c.imageBuild = s }

func (c *Controller) SetImageGCSweeper(s ImageGCSweeper) { c.imageGC = s }

func (c *Controller) SetRegistryAuth(fn func(context.Context, sqlc.AgentInstance) (*provider.RegistryAuth, error)) {
	c.registryAuth = fn
}

type UsageRoller interface {
	RollupUsage(ctx context.Context, now time.Time) error
}

type EgressSyncer interface {
	SyncEgress(ctx context.Context, now time.Time) error
	NotifyEgressExpiry(ctx context.Context, tenantID, ruleID string, expiresAt time.Time) error
}

type NodeEgressSyncer interface {
	SyncNodeEgressNow(ctx context.Context, nodeID string, now time.Time) error
}

type TunnelInstanceEgressSyncer interface {
	SyncTunnelInstanceEgressNow(ctx context.Context, tenantID, projectID, instanceID string, now time.Time) error
}

func (c *Controller) SetSnapshotStorage(s SnapshotStorage) { c.o.Snapshots = s }

type EgressRetrySyncer interface {
	SyncEgressRetry(ctx context.Context, now time.Time) (time.Duration, error)
}

func (c *Controller) SetEgressSyncer(s EgressSyncer) { c.egress = s }

type NodeSettingsSyncer interface {
	SyncNodeSettings(ctx context.Context, now time.Time) error
}

func (c *Controller) SetNodeSettingsSyncer(s NodeSettingsSyncer) { c.nodeSettings = s }

type configEntry struct {
	opts  ConfigOptions
	ready chan struct{}
	cfg   runtimeagent.ConfigRequest
	err   error
	timer *time.Timer
}

func NewController(o Options) *Controller {
	if o.EnsureTimeout <= 0 {
		o.EnsureTimeout = 15 * time.Minute
	}
	if o.ReadyTimeout <= 0 {
		o.ReadyTimeout = 5 * time.Minute
	}
	if o.StopTimeout <= 0 {
		o.StopTimeout = 3 * time.Minute
	}
	if o.ScheduleTimeout <= 0 {
		o.ScheduleTimeout = 10 * time.Minute
	}
	if o.StopGrace <= 0 {
		o.StopGrace = 60 * time.Second
	}
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = 3
	}
	if o.IdleCheckInterval <= 0 {
		o.IdleCheckInterval = time.Minute
	}
	if o.PollInterval <= 0 {
		o.PollInterval = time.Second
	}
	if o.Config == nil {
		o.Config = func(context.Context, sqlc.AgentInstance, ConfigOptions) (runtimeagent.ConfigRequest, error) {
			return runtimeagent.ConfigRequest{Env: map[string]string{}}, nil
		}
	}
	return &Controller{o: o, configByOp: make(map[string]*configEntry), nodeProvider: node.New(o.Nodes)}
}

// 配置快照仅驻留进程内存（严禁落盘），重试时复用以避免重复解密 Key 与重复记审计。
func (c *Controller) configFor(ctx context.Context, opID string, inst sqlc.AgentInstance, opts ConfigOptions) (runtimeagent.ConfigRequest, error) {
	c.configMu.Lock()
	if c.configByOp == nil {
		c.configByOp = make(map[string]*configEntry)
	}
	if entry, ok := c.configByOp[opID]; ok && entry.opts != opts {
		delete(c.configByOp, opID)
		if entry.timer != nil {
			entry.timer.Stop()
		}
	}
	if entry, ok := c.configByOp[opID]; ok {
		c.configMu.Unlock()
		select {
		case <-entry.ready:
			return entry.cfg, entry.err
		case <-ctx.Done():
			return runtimeagent.ConfigRequest{}, ctx.Err()
		}
	}
	entry := &configEntry{ready: make(chan struct{}), opts: opts}
	c.configByOp[opID] = entry
	c.configMu.Unlock()

	cfg, err := c.o.Config(ctx, inst, opts)
	if err == nil {
		cfg.RunOpID = opID
		cfg.Files = append(cfg.Files, runtimeagent.EnvironmentIDFile(envid.ForInstance(inst.ID)))
		if label := strings.TrimSpace(inst.Name); label != "" && !strings.ContainsRune(label, 0) {
			cfg.Env = maps.Clone(cfg.Env)
			if cfg.Env == nil {
				cfg.Env = map[string]string{}
			}
			cfg.Env[runtimeagent.EnvEnvironmentLabel] = label
		}
	}
	c.configMu.Lock()
	entry.cfg, entry.err = cfg, err
	close(entry.ready)
	if c.configByOp[opID] == entry {
		if err != nil {
			delete(c.configByOp, opID)
		} else {
			entry.timer = time.AfterFunc(c.o.ReadyTimeout, func() {
				c.configMu.Lock()
				if c.configByOp[opID] == entry {
					delete(c.configByOp, opID)
				}
				c.configMu.Unlock()
			})
		}
	}
	c.configMu.Unlock()
	return cfg, err
}

func (c *Controller) logStartupPaused(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, msg string) {
	c.pauseMu.Lock()
	if c.pausedOps == nil {
		c.pausedOps = make(map[string]struct{})
	}
	_, seen := c.pausedOps[op.ID]
	c.pausedOps[op.ID] = struct{}{}
	c.pauseMu.Unlock()
	level := slog.LevelWarn
	if seen {
		level = slog.LevelDebug
	}
	c.o.Logger.Log(ctx, level, msg, "operation_id", op.ID, "instance_id", inst.ID, "node_id", inst.NodeID.String)
}

func (c *Controller) forgetStartupPause(opID string) bool {
	c.pauseMu.Lock()
	defer c.pauseMu.Unlock()
	_, ok := c.pausedOps[opID]
	delete(c.pausedOps, opID)
	return ok
}

func (c *Controller) clearConfig(opID string) {
	c.configMu.Lock()
	if entry, ok := c.configByOp[opID]; ok {
		delete(c.configByOp, opID)
		if entry.timer != nil {
			entry.timer.Stop()
		}
	}
	c.configMu.Unlock()
}

type next struct {
	done bool
	wait time.Duration
}

var (
	proceed  = next{}
	finished = next{done: true}
)

const (
	fastStartupPollInterval = 250 * time.Millisecond
	fastStartupPollWindow   = 30 * time.Second
)

func (c *Controller) startupPollInterval(op sqlc.Operation) time.Duration {
	if !op.PhaseStartedAt.Valid || timeNow().Sub(op.PhaseStartedAt.Time) < fastStartupPollWindow {
		return min(c.o.PollInterval, fastStartupPollInterval)
	}
	return c.o.PollInterval
}

func waitFor(d time.Duration) next { return next{wait: d} }

func (c *Controller) Advance(ctx context.Context, tenantID, operationID string) error {
	for range 20 {
		n, err := c.step(ctx, tenantID, operationID)
		if err != nil {
			return err
		}
		if n.done {
			return nil
		}
		if n.wait > 0 {
			return river.JobSnooze(n.wait)
		}
	}
	return river.JobSnooze(c.o.PollInterval)
}

func (c *Controller) tx(ctx context.Context, tenantID string, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, fn)
}

func (c *Controller) handoffOperationToV2(ctx context.Context, job *river.Job[OperationArgs]) error {
	tenantID, operationID := job.Args.TenantID, job.Args.OperationID
	if c.queue == nil {
		return c.Advance(ctx, tenantID, operationID)
	}
	return c.tx(ctx, tenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		op, err := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: tenantID, ID: operationID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil && op.Status != OpStatusSucceeded && op.Status != OpStatusFailed {
			if op.WorkerVersion < 2 {
				if _, err := q.ClaimOperationV2(ctx, sqlc.ClaimOperationV2Params{TenantID: tenantID, ID: operationID}); err != nil {
					return err
				}
			}
			if err := c.queue.EnqueueOperation(ctx, tx, tenantID, operationID); err != nil {
				return err
			}
		}
		if err := c.queue.CompleteOperationJobTx(ctx, tx, job); err != nil {
			return fmt.Errorf("complete handed-off default job %d: %w", job.ID, err)
		}
		return nil
	})
}

func (c *Controller) step(ctx context.Context, tenantID, operationID string) (next, error) {
	var (
		op   sqlc.Operation
		inst sqlc.AgentInstance
		gone bool
	)
	err := c.tx(ctx, tenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		var err error
		if op, err = q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: tenantID, ID: operationID}); err != nil {
			return err
		}
		if op.WorkerVersion == 1 && op.Status != OpStatusSucceeded && op.Status != OpStatusFailed {
			if op, err = q.ClaimOperationV2(ctx, sqlc.ClaimOperationV2Params{TenantID: tenantID, ID: operationID}); err != nil {
				return err
			}
		}
		inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantID, ID: op.InstanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			gone = true
			return nil
		}
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		c.clearConfig(operationID)
		c.forgetStartupPause(operationID)
		c.o.Logger.WarnContext(ctx, "operation not found", "operation_id", operationID)
		return finished, nil
	}
	if err != nil {
		return next{}, fmt.Errorf("load operation %s: %w", operationID, err)
	}
	if op.Status == OpStatusSucceeded || op.Status == OpStatusFailed {
		c.clearConfig(op.ID)
		c.forgetStartupPause(op.ID)
		return finished, nil
	}
	if gone {
		return c.finishOp(ctx, op, OpStatusFailed, ReasonInstanceNotFound, "the instance no longer exists")
	}
	if op.CancelRequestedAt.Valid {
		if handled, n, err := c.cancelWaiting(ctx, op, inst); handled || err != nil {
			return n, err
		}
	}
	if redirected, n, err := c.redirectStartupForDesiredState(ctx, op, inst); redirected || err != nil {
		return n, err
	}
	if paused, n, err := c.pauseForUnhealthyFirewall(ctx, op, inst); paused || err != nil {
		return n, err
	}
	if op.Phase != phaseConfigure {
		c.clearConfig(op.ID)
	}
	switch op.Phase {
	case "":
		return c.begin(ctx, op, inst)
	case phaseSchedule:
		return c.schedule(ctx, op, inst)
	case phaseEnsure:
		return c.sendEnsure(ctx, op, inst)
	case phaseAwaitEnsure:
		return c.awaitNode(ctx, op, inst, c.o.EnsureTimeout, phaseEnsure, c.ensured)
	case phaseConfigure:
		return c.configure(ctx, op, inst)
	case phaseAwaitReady:
		return c.awaitReady(ctx, op, inst)
	case phaseDrainBeforeStop:
		return c.drainBeforeStop(ctx, op, inst)
	case phaseRevokeBeforeStop:
		return c.revokePendingSessions(ctx, op, inst, phaseStop)
	case phaseRevokeBeforeConfigure:
		return c.revokePendingSessions(ctx, op, inst, phaseConfigure)
	case phaseStop:
		return c.sendStop(ctx, op, inst)
	case phaseAwaitStop:
		return c.awaitNode(ctx, op, inst, c.stopTimeout(op), phaseStop, c.stopped)
	case phaseStopWithPendingRevoke:
		return c.sendStopCommand(ctx, op, inst, phaseStopWithPendingRevoke, phaseAwaitStopPendingRevoke)
	case phaseAwaitStopPendingRevoke:
		return c.awaitNode(ctx, op, inst, c.stopTimeout(op), phaseStopWithPendingRevoke, c.stopped)
	case phaseDelete:
		return c.sendDelete(ctx, op, inst)
	case phaseAwaitDelete:
		return c.awaitNode(ctx, op, inst, c.o.StopTimeout, phaseDelete, c.purged)
	case phaseDrainBeforeSnapshot:
		return c.drainBeforeSnapshot(ctx, op, inst)
	case phaseSnapshotEnsure:
		return c.sendEnsureTo(ctx, op, inst, phaseSnapshotEnsure, phaseAwaitSnapshotEnsure)
	case phaseAwaitSnapshotEnsure:
		return c.awaitNode(ctx, op, inst, c.o.EnsureTimeout, phaseSnapshotEnsure, c.snapshotEnsured)
	case phaseSnapshotUpload:
		return c.startSnapshotUpload(ctx, op, inst)
	case phaseAwaitSnapshot:
		return c.awaitSnapshot(ctx, op, inst)
	case phaseSnapshotResume:
		return c.resumeAfterSnapshot(ctx, op, inst)
	case phaseRebuildDelete, phaseRebuildKeepDelete:
		return c.sendRebuildDelete(ctx, op, inst)
	case phaseAwaitRebuildDelete:
		return c.awaitNode(ctx, op, inst, c.o.StopTimeout, phaseRebuildDelete, c.rebuildDeleted)
	case phaseAwaitRebuildKeepDelete:
		return c.awaitRebuildKeepDelete(ctx, op, inst)
	case phaseRestore:
		return c.startRestore(ctx, op, inst)
	case phaseAwaitRestore:
		return c.awaitRestore(ctx, op, inst)
	case phaseReclaimDelete:
		return c.sendReclaimDelete(ctx, op, inst)
	case phaseAwaitReclaimDelete:
		return c.awaitNode(ctx, op, inst, c.o.StopTimeout, phaseReclaimDelete, c.reclaimDeleted)
	}
	return c.fail(ctx, op, inst, "INTERNAL", "unknown operation phase "+op.Phase)
}

// 在途 Ensure 须等待结算后再转 Stop，确保单调命令序号不乱序。
func (c *Controller) redirectStartupForDesiredState(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (bool, next, error) {
	if inst.DesiredState != "stopped" && inst.DesiredState != "hibernated" {
		return false, next{}, nil
	}
	// 重建/恢复在数据写入前不可停机，否则新卷为空却停在 Stopped。
	if (op.Type == OpRebuild || op.Type == OpRestore) && (op.Phase == phaseEnsure || op.Phase == phaseAwaitEnsure) {
		return false, next{}, nil
	}
	switch op.Phase {
	case phaseSchedule:
		if op.Type != OpStart && op.Type != OpWake {
			return false, next{}, nil
		}
		n, err := c.stopped(ctx, op, inst)
		return true, n, err
	case phaseEnsure, phaseRevokeBeforeConfigure, phaseConfigure, phaseAwaitReady:
	case phaseAwaitEnsure:
		if op.NodeResult == "" {
			return false, next{}, nil
		}
	default:
		return false, next{}, nil
	}
	c.clearConfig(op.ID)
	c.forgetStartupPause(op.ID)
	n, err := c.setPhase(ctx, op, phaseStop, 0)
	return true, n, err
}

// 防火墙异常时挂起启动，若容器可能已被节点停止则退回 Ensure 以免配置未受保护容器；
// Stop/Delete 永不调用此守卫。
func (c *Controller) pauseForUnhealthyFirewall(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (bool, next, error) {
	switch op.Phase {
	case phaseEnsure, phaseAwaitEnsure, phaseRevokeBeforeConfigure, phaseConfigure, phaseAwaitReady:
	default:
		return false, next{}, nil
	}
	if !inst.TargetID.Valid || !inst.NodeID.Valid {
		return false, next{}, nil
	}

	var healthy bool
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		node, err := q.GetInstanceNode(ctx, sqlc.GetInstanceNodeParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		if err != nil {
			return err
		}
		healthy = node.FirewallHealthy
		return nil
	})
	if err != nil {
		return true, next{}, fmt.Errorf("check firewall health of node %s: %w", inst.NodeID.String, err)
	}
	if healthy {
		if c.forgetStartupPause(op.ID) {
			c.o.Logger.InfoContext(ctx, "instance startup resumed after host firewall recovered",
				"operation_id", op.ID, "instance_id", inst.ID, "node_id", inst.NodeID.String)
		}
		return false, next{}, nil
	}
	if op.Phase == phaseAwaitEnsure && op.NodeResult == "" {
		// 在途指令不可重置序号，否则迟到回报会被误认为新指令结果。
		return true, waitFor(c.o.PollInterval), nil
	}
	if op.Phase == phaseAwaitEnsure && op.NodeResult == "error" &&
		nodeErrorCode(op.NodeError) != ReasonHostFirewallUnhealthy {
		// Provider 失败照常消耗重试预算，交由 awaitNode 结算后于下次 Ensure 再按防火墙暂停。
		return false, next{}, nil
	}

	if op.Phase != phaseEnsure {
		phaseAttempts := int32(0)
		if op.Phase == phaseAwaitEnsure {
			phaseAttempts = op.PhaseAttempts
			if phaseAttempts > 0 {
				// 防火墙安全拒收不消耗 Provider 重试预算。
				phaseAttempts--
			}
		}
		if _, err := c.setPhase(ctx, op, phaseEnsure, phaseAttempts); err != nil {
			return true, next{}, err
		}
		c.clearConfig(op.ID)
	}
	c.logStartupPaused(ctx, op, inst, "instance startup paused for unhealthy host firewall")
	return true, waitFor(c.o.PollInterval), nil
}

func (c *Controller) begin(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	hasNode := c.placed(ctx, inst)
	switch op.Type {
	case OpCreate:
		return c.setPhase(ctx, op, phaseSchedule, 0)
	case OpRetry:
		if !hasNode {
			var placed bool
			if err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
				var err error
				placed, err = q.InstanceHasPlacementHistory(ctx, sqlc.InstanceHasPlacementHistoryParams{
					TenantID: inst.TenantID, InstanceID: inst.ID,
				})
				return err
			}); err != nil {
				return next{}, fmt.Errorf("check placement history of %s: %w", inst.ID, err)
			}
			if placed {
				return c.fail(ctx, op, inst, ReasonNodeRemoved, "the node holding this instance has been removed")
			}
		}
		return c.setPhase(ctx, op, phaseSchedule, 0)
	case OpStart, OpWake:
		if !hasNode {
			return c.fail(ctx, op, inst, ReasonNodeRemoved, "the node holding this instance has been removed")
		}
		return c.setPhase(ctx, op, phaseSchedule, 0)
	case OpRestart:
		if !hasNode {
			return c.fail(ctx, op, inst, ReasonNodeRemoved, "the node holding this instance has been removed")
		}
		return c.setPhase(ctx, op, phaseDrainBeforeStop, 0)
	case OpStop, OpDelete, OpHibernate:
		if !hasNode {
			return c.stopped(ctx, op, inst)
		}
		return c.setPhase(ctx, op, phaseDrainBeforeStop, 0)
	case OpPurge:
		if !hasNode {
			return c.purged(ctx, op, inst)
		}
		return c.setPhase(ctx, op, phaseDelete, 0)
	case OpSnapshot:
		if !hasNode {
			return c.snapshotFailed(ctx, op, inst, "the node holding this instance has been removed")
		}
		return c.beginSnapshotCapture(ctx, op)
	case OpReclaim:
		return c.beginReclaim(ctx, op, inst)
	case OpRestore:
		return c.rebuildDeleted(ctx, op, inst)
	case OpRebuild:
		if op.SnapshotID.Valid && hasNode && op.ResumeState != string(domain.StateUnavailable) {
			return c.beginSnapshotCapture(ctx, op)
		}
		return c.setPhase(ctx, op, phaseRebuildDelete, 0)
	}
	return c.fail(ctx, op, inst, "INTERNAL", "unknown operation type "+op.Type)
}

func (c *Controller) setPhase(ctx context.Context, op sqlc.Operation, phase string, phaseAttempts int32) (next, error) {
	err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		_, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{
			TenantID: op.TenantID, ID: op.ID, Phase: phase, PhaseAttempts: phaseAttempts,
		})
		return err
	})
	if err != nil {
		return next{}, fmt.Errorf("set phase %s of %s: %w", phase, op.ID, err)
	}
	return proceed, nil
}

func pickOwnThenPool(candsByArch [][]domain.NodeCandidate, pool map[string]bool, cpu, memory int64) (domain.NodeCandidate, int, error) {
	for idx, cands := range candsByArch {
		var own []domain.NodeCandidate
		for _, c := range cands {
			if !pool[c.NodeID] {
				own = append(own, c)
			}
		}
		if chosen, err := domain.PickNode(own, cpu, memory, ""); err == nil {
			return chosen, idx, nil
		}
	}
	for idx, cands := range candsByArch {
		var shared []domain.NodeCandidate
		for _, c := range cands {
			if pool[c.NodeID] {
				shared = append(shared, c)
			}
		}
		if len(shared) == 0 {
			continue
		}
		if chosen, err := domain.PickNode(shared, cpu, memory, ""); err == nil {
			return chosen, idx, nil
		}
	}
	return domain.NodeCandidate{}, -1, domain.ErrNoCapacity
}

func (c *Controller) schedule(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if op.Type != OpStart && op.Type != OpWake && !inst.NodeID.Valid &&
		(inst.PendingRuntimeVersionID.Valid || len(inst.PendingImage) > 0 || (inst.CustomImageID.Valid && inst.TargetID.Valid)) {
		if err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
			cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if op.Type == OpRetry && cur.TargetID.Valid && !cur.NodeID.Valid {
				if cur.SandboxImage.Valid || cur.ActualState != "" {
					return nil
				}
				placed, perr := q.InstanceHasPlacementHistory(ctx, sqlc.InstanceHasPlacementHistoryParams{
					TenantID: cur.TenantID, InstanceID: cur.ID,
				})
				if perr != nil || placed {
					return perr
				}
			}
			cur, err = ResolveTargetImage(ctx, q, cur)
			if err != nil {
				return err
			}
			inst = cur
			return nil
		}); err != nil {
			return next{}, fmt.Errorf("resolve target image of %s: %w", inst.ID, err)
		}
	}
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := q.LockTenantInstances(ctx, inst.TenantID); err != nil {
			return err
		}
		if curInst, gerr := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: inst.TenantID, ID: inst.ID}); gerr == nil {
			inst = curInst
		} else if !errors.Is(gerr, pgx.ErrNoRows) {
			return gerr
		}
		effInst, imageArch, err := EffectiveEnsureInstance(ctx, q, inst)
		if err != nil {
			return err
		}
		if inst.TargetID.Valid && (op.Type == OpStart || op.Type == OpWake || (op.Type == OpRetry && inst.NodeID.Valid)) {
			revoked, err := q.InstancePoolGrantRevoked(ctx, sqlc.InstancePoolGrantRevokedParams{
				TenantID: inst.TenantID, InstanceID: inst.ID,
			})
			if err != nil {
				return err
			}
			if revoked {
				return errPoolGrantRevoked
			}
		}
		placedSandbox := false
		if !inst.NodeID.Valid && inst.TargetID.Valid {
			switch op.Type {
			case OpStart, OpWake:
				placedSandbox = true
			case OpRetry:
				if inst.SandboxImage.Valid || inst.ActualState != "" {
					placedSandbox = true
				} else {
					var perr error
					placedSandbox, perr = q.InstanceHasPlacementHistory(ctx, sqlc.InstanceHasPlacementHistoryParams{
						TenantID: inst.TenantID, InstanceID: inst.ID,
					})
					if perr != nil {
						return perr
					}
				}
			}
		}
		class, err := q.GetInstanceClassByKey(ctx, sqlc.GetInstanceClassByKeyParams{
			TenantID: inst.TenantID, Key: inst.InstanceClass,
		})
		// 规格删除后已放置实例沿用原资源与目标继续启动，未放置实例无目标依据直接失败。
		classDeleted := errors.Is(err, pgx.ErrNoRows)
		if classDeleted && !inst.NodeID.Valid && !placedSandbox {
			return errInstanceClassDeleted
		}
		if err != nil && !classDeleted {
			return err
		}
		targets, err := q.ListVisibleTargets(ctx, sqlc.ListVisibleTargetsParams{
			TenantID: inst.TenantID, ProjectIds: []string{inst.ProjectID}, TargetID: inst.TargetID,
		})
		if err != nil {
			return err
		}
		runtimes := map[string]string{}
		var targetIDs, poolIDs, sandboxIDs []string
		for _, t := range targets {
			if !classDeleted && !inst.NodeID.Valid && !placedSandbox && !domain.TargetTypeAllowed(class.AllowedTargetTypes, t.Type) {
				continue
			}
			if effInst.CustomImageID.Valid && t.Type != "sandbox" && !domain.TargetSupportsCustomImage(t.Type) {
				continue
			}
			level := domain.StrongerSandbox(inst.SandboxLevel, t.MinSandboxLevel)
			if t.TenantID == ids.PoolTenant {
				// 平台资源池由多租户共享，至少要求 gVisor（接入已校验，此处兜底）。
				runtimes[t.ID] = domain.SandboxRuntimeFor(domain.PoolSandboxLevel(level))
				poolIDs = append(poolIDs, t.ID)
				continue
			}
			runtimes[t.ID] = domain.SandboxRuntimeFor(level)
			if t.Type == "sandbox" {
				if runtimes[t.ID] == "" {
					sandboxIDs = append(sandboxIDs, t.ID)
				}
				continue
			}
			targetIDs = append(targetIDs, t.ID)
		}
		nodes, err := q.ListSchedulableNodes(ctx, sqlc.ListSchedulableNodesParams{
			RunningStates: domain.RunningStates(), TenantID: inst.TenantID, TargetIds: targetIDs,
		})
		if err != nil {
			return err
		}
		var poolNodes []sqlc.ListSchedulablePoolNodesRow
		if len(poolIDs) > 0 {
			// 资源池节点的容量跨租户共享：按目标加锁后再汇总已分配资源。
			if err := q.LockPoolTargets(ctx, poolIDs); err != nil {
				return err
			}
			if poolNodes, err = q.ListSchedulablePoolNodes(ctx, sqlc.ListSchedulablePoolNodesParams{
				RunningStates: domain.RunningStates(), TenantID: inst.TenantID, TargetIds: poolIDs,
			}); err != nil {
				return err
			}
		}
		pool := map[string]bool{}
		for _, n := range poolNodes {
			pool[n.ID] = true
			nodes = append(nodes, sqlc.ListSchedulableNodesRow(n))
		}
		now := timeNow()
		candsForArch := func(arch string) []domain.NodeCandidate {
			out := make([]domain.NodeCandidate, 0, len(nodes))
			for _, n := range nodes {
				var capacity, external nodeResources
				_ = json.Unmarshal(n.Capacity, &capacity)
				_ = json.Unmarshal(n.External, &external)
				members, archOK := clusterScheduleFilter(n.Arch, n.Cluster, arch)
				cand := domain.NodeCandidate{
					NodeID: n.ID, TargetID: n.TargetID, Cordoned: n.Cordoned, Draining: n.Draining,
					Ready:       domain.NodeStatus(timePtr(n.LastHeartbeatAt), now) == domain.NodeReady,
					CapacityCPU: capacity.CPUMillis, CapacityMemory: capacity.MemoryBytes,
					// 正在 schedule 等待容量的实例已由查询排除，勿重复扣减自身。
					AllocatedCPU: n.AllocatedCpuMillis + external.CPUMillis, AllocatedMemory: n.AllocatedMemoryBytes + external.MemoryBytes,
					SandboxRuntimes: n.SandboxRuntimes, Members: members,
				}
				if op.Type == OpRetry && inst.NodeID.Valid && inst.NodeID.String == n.ID {
					// K8s 重试时未退出旧 Pod 仍计入成员节点 requested，已放置实例仅核对集群总量。
					cand.Members = nil
				}
				if rt := runtimes[n.TargetID]; rt != "" && !slices.Contains(n.SandboxRuntimes, rt) {
					cand.Ready = false
				}
				if !archOK {
					cand.Ready = false
				}
				out = append(out, cand)
			}
			return out
		}
		cands := candsForArch(imageArch)
		// 按 agent_instances → operations 锁序复核未取消，与 CancelOperation 严格串行。
		var lockedInst sqlc.AgentInstance
		lockForSchedule := func() error {
			var err error
			if lockedInst, err = q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
				return err
			}
			curOp, err := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: op.TenantID, ID: op.ID})
			if err != nil {
				return err
			}
			op = curOp
			if curOp.CancelRequestedAt.Valid {
				return errCancelRequested
			}
			return nil
		}
		// 已放置实例回原节点/沙箱启动，封锁（cordon）仅阻止新放置不阻止原节点启动。
		if op.Type == OpStart || op.Type == OpWake {
			if inst.NodeID.Valid {
				if inst.TargetID.Valid && !slices.Contains(poolIDs, inst.TargetID.String) {
					if err := q.LockPoolTargets(ctx, []string{inst.TargetID.String}); err != nil {
						return err
					}
				}
				placed, err := q.GetPlacedNodeCapacity(ctx, sqlc.GetPlacedNodeCapacityParams{
					RunningStates: domain.RunningStates(), TenantID: inst.TenantID, InstanceID: inst.ID,
				})
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				if err == nil && domain.NodeStatus(timePtr(placed.LastHeartbeatAt), now) == domain.NodeReady {
					var capacity, external nodeResources
					_ = json.Unmarshal(placed.Capacity, &capacity)
					_ = json.Unmarshal(placed.External, &external)
					members, archOK := clusterScheduleFilter(placed.Arch, placed.Cluster, imageArch)
					if !archOK {
						return domain.ErrNoCapacity
					}
					cand := domain.NodeCandidate{
						NodeID: placed.ID, TargetID: placed.TargetID, Ready: true,
						CapacityCPU: capacity.CPUMillis, CapacityMemory: capacity.MemoryBytes,
						AllocatedCPU:    placed.AllocatedCpuMillis + external.CPUMillis,
						AllocatedMemory: placed.AllocatedMemoryBytes + external.MemoryBytes,
						Members:         members,
					}
					if !cand.Fits(inst.CpuMillis, inst.MemoryBytes) {
						return domain.ErrNoCapacity
					}
				}
			} else if inst.TargetID.Valid {
				rows, err := q.ListSchedulableSandboxTargets(ctx, sqlc.ListSchedulableSandboxTargetsParams{
					ExcludeInstanceID: inst.ID, RunningStates: domain.RunningStates(), TenantID: inst.TenantID,
					TargetIds: []string{inst.TargetID.String},
				})
				if err != nil {
					return err
				}
				if len(rows) > 0 && rows[0].MaxConcurrency > 0 && rows[0].Running >= int64(rows[0].MaxConcurrency) {
					return domain.ErrNoCapacity
				}
			}
			if err := lockForSchedule(); err != nil {
				return err
			}
			// 停机/休眠期间实例已从节点出站策略移除，启动/唤醒时必须立即触发同步，避免身份注册等待 30s 周期任务。
			if c.egress != nil && c.queue != nil {
				if err := c.queue.EnqueueEgressSync(ctx, tx); err != nil {
					return err
				}
			}
			_, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: phaseEnsure})
			return err
		}
		var chosen domain.NodeCandidate
		var chosenBuild domain.ImageBuildCandidate
		switch {
		case inst.NodeID.Valid:
			for _, cand := range cands {
				if cand.NodeID == inst.NodeID.String {
					if picked, perr := domain.PickNode([]domain.NodeCandidate{cand}, inst.CpuMillis, inst.MemoryBytes, ""); perr == nil {
						chosen = picked
					}
				}
			}
			if chosen.NodeID == "" {
				return domain.ErrNoCapacity
			}
		case placedSandbox:
			if chosen.TargetID, err = c.pickSandbox(ctx, q, effInst, []string{inst.TargetID.String}, imageArch); err != nil {
				return err
			}
		default:
			candsByArch := [][]domain.NodeCandidate{cands}
			var archBuilds []domain.ImageBuildCandidate
			if effInst.CustomImageID.Valid {
				archBuilds = append(archBuilds, domain.ImageBuildCandidate{})
				for _, altPlatform := range []string{domain.PlatformAMD64, domain.PlatformARM64} {
					altArch := domain.PlatformArch(altPlatform)
					if altArch == imageArch {
						continue
					}
					altBuild, ok, berr := ResolveInstanceArchBuild(ctx, q, effInst, []string{altPlatform})
					if berr != nil {
						return berr
					}
					if !ok {
						continue
					}
					candsByArch = append(candsByArch, candsForArch(altArch))
					archBuilds = append(archBuilds, altBuild)
				}
			}
			var archIdx int
			if chosen, archIdx, err = pickOwnThenPool(candsByArch, pool, inst.CpuMillis, inst.MemoryBytes); err != nil {
				if !errors.Is(err, domain.ErrNoCapacity) || len(sandboxIDs) == 0 {
					return err
				}
				sandboxArch := imageArch
				var sandboxBuild domain.ImageBuildCandidate
				if effInst.CustomImageID.Valid && imageArch != sandbox.ImageArch {
					altBuild, ok, berr := ResolveInstanceArchBuild(ctx, q, effInst, []string{domain.PlatformForArch(sandbox.ImageArch)})
					if berr != nil {
						return berr
					}
					if ok {
						sandboxArch, sandboxBuild = sandbox.ImageArch, altBuild
					}
				}
				if chosen.TargetID, err = c.pickSandbox(ctx, q, effInst, sandboxIDs, sandboxArch); err != nil {
					return err
				}
				chosenBuild = sandboxBuild
			} else if archIdx > 0 && archIdx < len(archBuilds) {
				chosenBuild = archBuilds[archIdx]
			}
		}
		if err := lockForSchedule(); err != nil {
			return err
		}
		if chosenBuild.BuildID != "" && lockedInst.CustomImageID.Valid && lockedInst.CustomImageID.String == inst.CustomImageID.String {
			if _, err := q.SetInstanceImageBuild(ctx, sqlc.SetInstanceImageBuildParams{
				TenantID: inst.TenantID, ID: inst.ID, Image: chosenBuild.ImageRef, CustomImageBuildID: text(chosenBuild.BuildID),
			}); err != nil {
				return err
			}
		}
		if err := q.SetInstancePlacement(ctx, sqlc.SetInstancePlacementParams{
			TenantID: inst.TenantID, ID: inst.ID, TargetID: text(chosen.TargetID), NodeID: pgtype.Text{String: chosen.NodeID, Valid: chosen.NodeID != ""},
			SandboxRuntime: runtimes[chosen.TargetID],
		}); err != nil {
			return err
		}
		if op.Type != OpRebuild {
			if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
				TenantID: inst.TenantID, ID: inst.ID, State: string(domain.StateProvisioning),
			}); err != nil {
				return err
			}
		}
		// 放置后立即触发出站同步，确保容器启动前规则已就位。
		if c.egress != nil && c.queue != nil {
			if err := c.queue.EnqueueEgressSync(ctx, tx); err != nil {
				return err
			}
		}
		_, err = q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: phaseEnsure})
		return err
	})
	if errors.Is(err, errCancelRequested) {
		return c.cancelled(ctx, op, inst)
	}
	if errors.Is(err, errNoCustomImageSandbox) {
		return c.waitForCapacity(ctx, op, inst,
			"no available node has enough free capacity for this instance, and no available sandbox target can run its custom image (the driver does not support custom images or the image architecture differs)")
	}
	var limitsErr *domain.SandboxLimitsError
	if errors.As(err, &limitsErr) {
		return c.waitForCapacity(ctx, op, inst, "no available node has enough free capacity for this instance, and "+limitsErr.Error())
	}
	if errors.Is(err, domain.ErrNoCapacity) {
		return c.waitForCapacity(ctx, op, inst, "no available node has enough free capacity for this instance")
	}
	if errors.Is(err, errInstanceClassDeleted) {
		return c.fail(ctx, op, inst, ReasonInstanceClassDeleted,
			"the instance class "+inst.InstanceClass+" was deleted before this instance was placed on a node")
	}
	if errors.Is(err, errPoolGrantRevoked) {
		return c.fail(ctx, op, inst, ReasonPoolGrantRevoked,
			"the platform pool target holding this instance is no longer granted to this tenant; rebuild the instance to move it")
	}
	if err != nil {
		return next{}, fmt.Errorf("schedule %s: %w", inst.ID, err)
	}
	return proceed, nil
}

const scheduleRetryInterval = 5 * time.Second

func (c *Controller) waitForCapacity(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, msg string) (next, error) {
	if timeNow().Sub(op.PhaseStartedAt.Time) >= c.o.ScheduleTimeout {
		return c.fail(ctx, op, inst, ReasonNoCapacity, fmt.Sprintf("%s (waited %s)", msg, c.o.ScheduleTimeout))
	}
	if op.WaitingReason != ReasonNoCapacity {
		c.o.Logger.InfoContext(ctx, "instance waiting for capacity", "instance_id", inst.ID, "operation_id", op.ID,
			"type", op.Type, "timeout", c.o.ScheduleTimeout.String())
	}
	if err := c.setWaiting(ctx, op, ReasonNoCapacity, msg); err != nil {
		return next{}, err
	}
	return waitFor(min(scheduleRetryInterval, max(c.o.ScheduleTimeout/4, c.o.PollInterval))), nil
}

func (c *Controller) setWaiting(ctx context.Context, op sqlc.Operation, reason, msg string) error {
	if op.WaitingReason == reason && op.WaitingMessage == msg {
		return nil
	}
	if r := []rune(msg); len(r) > 500 {
		msg = string(r[:500])
	}
	if err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		return q.SetOperationWaiting(ctx, sqlc.SetOperationWaitingParams{
			TenantID: op.TenantID, ID: op.ID, WaitingReason: reason, WaitingMessage: msg,
		})
	}); err != nil {
		return fmt.Errorf("record waiting reason of %s: %w", op.ID, err)
	}
	return nil
}

func (c *Controller) pickSandbox(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, targetIDs []string, imageArch string) (string, error) {
	rows, err := q.ListSchedulableSandboxTargets(ctx, sqlc.ListSchedulableSandboxTargetsParams{
		ExcludeInstanceID: inst.ID, RunningStates: domain.RunningStates(), TenantID: inst.TenantID, TargetIds: targetIDs,
	})
	if err != nil {
		return "", err
	}
	cands := make([]domain.SandboxCandidate, 0, len(rows))
	for _, r := range rows {
		opts := map[string]string{}
		_ = json.Unmarshal(r.Options, &opts)
		st := sandbox.Target{
			ID: r.TargetID, TenantID: inst.TenantID, Driver: r.Driver, Hosting: r.Hosting, Options: opts,
			Settings: sandbox.SettingsFrom(domain.ParseSandboxTargetSettings(r.Settings)),
		}
		if inst.CustomImageID.Valid {
			if c.o.SandboxCapabilities == nil || !c.o.SandboxCapabilities(st).CustomImage {
				continue
			}
			if imageArch != "" && imageArch != sandbox.ImageArch {
				continue
			}
		}
		cand := domain.SandboxCandidate{TargetID: r.TargetID, Healthy: r.Healthy, MaxConcurrency: int64(r.MaxConcurrency), Running: r.Running}
		if c.o.SandboxLimits != nil {
			var check provider.SandboxCheck
			_ = json.Unmarshal(r.CheckResult, &check)
			l := c.o.SandboxLimits(st, check.Limits)
			cand.Limits = domain.SandboxLimits{MaxCPUMillis: l.MaxCPUMillis, MaxMemoryBytes: l.MaxMemoryBytes, MaxDiskBytes: l.MaxDiskBytes}
		}
		if c.o.SandboxShape != nil {
			res := provider.Resources{CPUMillis: inst.CpuMillis, MemoryBytes: inst.MemoryBytes, DiskBytes: inst.DiskBytes}
			if reason, mismatch := c.o.SandboxShape(st, res); mismatch {
				cand.ShapeMismatch = reason
			}
		}
		cands = append(cands, cand)
	}
	if len(cands) == 0 && len(rows) > 0 && inst.CustomImageID.Valid {
		return "", errNoCustomImageSandbox
	}
	return domain.PickSandboxTarget(cands, domain.SandboxSpec{CPUMillis: inst.CpuMillis, MemoryBytes: inst.MemoryBytes, DiskBytes: inst.DiskBytes})
}

// 编入尝试序号，NodeService 仅接受当前发送的结果。
func nodeOpID(op sqlc.Operation, attempt int32) string { return fmt.Sprintf("%s.%d", op.ID, attempt) }

func (c *Controller) send(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, sendPhase, awaitPhase string,
	dispatch func(ctx context.Context, p Provider, attemptID string, fenceSeq uint64) error,
) (next, error) {
	trackAutoStop := op.Type == OpRestart && op.ActorType == "system" &&
		(sendPhase == phaseStop || sendPhase == phaseStopWithPendingRevoke)
	var (
		updated  sqlc.Operation
		fenceSeq uint64
	)
	if err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		// BeginOperationCommand 触发器会更新 agent_instances，须先锁实例行防 AB/BA 死锁。
		if _, lerr := q.LockInstance(ctx, sqlc.LockInstanceParams{
			TenantID: op.TenantID, ID: inst.ID,
		}); lerr != nil && !errors.Is(lerr, pgx.ErrNoRows) {
			return lerr
		}
		var err error
		updated, err = q.BeginOperationCommand(ctx, sqlc.BeginOperationCommandParams{
			TenantID: op.TenantID, ID: op.ID, Phase: awaitPhase,
		})
		if err != nil {
			return err
		}
		if seq, serr := q.GetInstanceNodeFenceSeq(ctx, sqlc.GetInstanceNodeFenceSeqParams{
			TenantID: op.TenantID, ID: inst.ID,
		}); serr != nil && !errors.Is(serr, pgx.ErrNoRows) {
			return serr
		} else if serr == nil && seq > 0 {
			fenceSeq = uint64(seq)
		}
		if trackAutoStop {
			return q.SetCapabilityDrainHolderUnackedStopAttempt(ctx, sqlc.SetCapabilityDrainHolderUnackedStopAttemptParams{
				UnackedStopAttempt: updated.Attempts,
				TenantID:           op.TenantID,
				RestartOpID:        op.ID,
			})
		}
		return nil
	}); err != nil {
		return next{}, fmt.Errorf("begin command %s of %s: %w", awaitPhase, op.ID, err)
	}
	if updated.ID == "" {
		updated = op
		updated.Attempts = op.Attempts + 1
		updated.PhaseAttempts = op.PhaseAttempts + 1
	}
	sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := dispatch(sctx, c.providerFor(ctx, inst), nodeOpID(updated, updated.Attempts), fenceSeq); err != nil {
		c.o.Logger.WarnContext(ctx, "send instance command", "operation_id", op.ID, "instance_id", inst.ID,
			"node_id", inst.NodeID.String, "error", err)
		if trackAutoStop {
			if errors.Is(err, provider.ErrStopNotDispatched) || errors.Is(err, provider.ErrStaleStop) {
				// 投递前明确拒收（无副作用），仅精确清除当前 attempt 的未决标记。
				if cerr := c.clearUnackedAutoStopAttempt(ctx, op.TenantID, op.ID, updated.Attempts); cerr != nil {
					return next{}, cerr
				}
				if errors.Is(err, tunnel.ErrDurableStopAckRequired) {
					var (
						holderRow sqlc.CapabilityDrainHolder
						hasHolder bool
					)
					if herr := c.o.Store.WithScope(ctx, store.Scope{TenantID: op.TenantID}, func(q *sqlc.Queries) error {
						row, qerr := q.GetCapabilityDrainHolderByRestartOp(ctx, sqlc.GetCapabilityDrainHolderByRestartOpParams{
							TenantID: op.TenantID, RestartOpID: op.ID,
						})
						if errors.Is(qerr, pgx.ErrNoRows) {
							return nil
						}
						if qerr != nil {
							return qerr
						}
						holderRow = row
						hasHolder = true
						return nil
					}); herr == nil && hasHolder && holderRow.UnackedStopAttempt == 0 {
						outcome, n, derr := c.deferAutoCapabilityRestart(ctx, updated, inst, holderRow, false,
							"deferred automatic capability restart because the live node session does not advertise durable_stop_ack")
						if derr != nil || outcome == autoRestartVerifyDeferred {
							return n, derr
						}
					}
				}
				return c.retryOrFail(ctx, updated, inst, sendPhase, ReasonNodeUnavailable, "the node is not connected")
			}
			// 不确定同步错误保留 await_stop 与 unacked_stop_attempt，防丢弃迟到回报或提前开门闸。
			return waitFor(c.o.PollInterval), nil
		}
		return c.retryOrFail(ctx, updated, inst, sendPhase, ReasonNodeUnavailable, "the node is not connected")
	}
	if awaitPhase == phaseAwaitEnsure || awaitPhase == phaseAwaitSnapshotEnsure {
		return waitFor(min(c.o.PollInterval, fastStartupPollInterval)), nil
	}
	return waitFor(c.o.PollInterval), nil
}

func (c *Controller) clearUnackedAutoStopAttempt(ctx context.Context, tenantID, opID string, attempt int32) error {
	return c.tx(ctx, tenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		return q.ClearCapabilityDrainHolderUnackedStopAttempt(ctx, sqlc.ClearCapabilityDrainHolderUnackedStopAttemptParams{
			TenantID:    tenantID,
			RestartOpID: opID,
			Attempt:     attempt,
		})
	})
}

func (c *Controller) sendEnsure(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	return c.sendEnsureTo(ctx, op, inst, phaseEnsure, phaseAwaitEnsure)
}

func (c *Controller) sendEnsureTo(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, sendPhase, awaitPhase string) (next, error) {
	allowCreateData := op.Type == OpCreate && sendPhase != phaseSnapshotEnsure
	if !allowCreateData && (op.Type == OpRetry || op.Type == OpStart) && sendPhase != phaseSnapshotEnsure && !inst.SandboxImage.Valid && inst.ActualState == "" {
		// 仅从未下发且无快照/沙箱的新实例（含 OpCreate 未派发 Ensure 即停机后首次 :start）允许 AllowCreateData，防丢数据后建空沙箱冒充原实例。
		var ensured bool
		if err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
			var err error
			ensured, err = q.InstanceHasEnsureHistory(ctx, sqlc.InstanceHasEnsureHistoryParams{
				TenantID: inst.TenantID, InstanceID: inst.ID, ExcludeOperationID: op.ID,
			})
			return err
		}); err != nil {
			return next{}, fmt.Errorf("check ensure history of %s: %w", inst.ID, err)
		}
		allowCreateData = !ensured
	}
	if sendPhase != phaseSnapshotEnsure && ((op.Type == OpRebuild && inst.State == string(domain.StateRebuilding)) ||
		(op.Type == OpRestore && inst.State == string(domain.StateProvisioning))) {
		if err := c.protectRecovery(ctx, op, inst); err != nil {
			if errors.Is(err, domain.ErrInvalidState) {
				return c.fail(ctx, op, inst, ReasonRestoreFailed, err.Error())
			}
			return next{}, fmt.Errorf("protect source before creating recovery volumes: %w", err)
		}
		allowCreateData = true
	}
	// 仅正常启动应用待生效版本，快照临时启动不换版本。
	if sendPhase == phaseEnsure && (inst.PendingRuntimeVersionID.Valid || len(inst.PendingImage) > 0) {
		var res PendingResult
		if err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
			cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
			if err != nil {
				return err
			}
			if cur, res, err = ApplyPending(ctx, q, cur); err != nil {
				return err
			}
			inst = cur
			return nil
		}); err != nil {
			return next{}, fmt.Errorf("apply pending runtime of %s: %w", inst.ID, err)
		}
		if res.Waiting {
			c.o.Logger.InfoContext(ctx, "custom image not ready for the pending change; keeping the current image", "instance_id", inst.ID,
				"runtime_version_id", inst.RuntimeVersionID, "pending_runtime_version_id", inst.PendingRuntimeVersionID.String)
		} else {
			c.o.Logger.InfoContext(ctx, "instance runtime upgraded", "instance_id", inst.ID, "runtime_version_id", inst.RuntimeVersionID,
				"custom_image_id", inst.CustomImageID.String, "custom_image_build_id", inst.CustomImageBuildID.String)
		}
	}
	arch, err := c.imageArch(ctx, inst)
	if err != nil {
		return next{}, err
	}
	// 须在 BeginOperationCommand 前准备凭据，失败时不递增 attempts 以保留首次建卷资格。
	p := c.providerFor(ctx, inst)
	prepCtx, prepCancel := context.WithTimeout(ctx, 10*time.Second)
	env, registryAuth, agentPackages, packageOpts, prepErr := c.prepareEnsure(prepCtx, p, inst)
	prepCancel()
	if prepErr != nil {
		c.o.Logger.WarnContext(ctx, "prepare instance startup", "operation_id", op.ID, "instance_id", inst.ID,
			"node_id", inst.NodeID.String, "error", prepErr)
		op.PhaseAttempts++
		return c.retryOrFail(ctx, op, inst, sendPhase, ReasonNodeUnavailable, "the node is not connected")
	}
	if inst.NodeID.Valid {
		if ns, ok := c.egress.(NodeEgressSyncer); ok {
			ectx, ecancel := context.WithTimeout(ctx, 3*time.Second)
			if serr := ns.SyncNodeEgressNow(ectx, inst.NodeID.String, timeNow()); serr != nil {
				c.o.Logger.DebugContext(ctx, "pre-ensure node egress sync skipped; background sync remains queued",
					"instance_id", inst.ID, "node_id", inst.NodeID.String, "error", serr)
			}
			ecancel()
		}
	}
	return c.send(ctx, op, inst, sendPhase, awaitPhase, func(ctx context.Context, p Provider, attemptID string, fenceSeq uint64) error {
		return p.Ensure(ctx, provider.EnsureRequest{
			AttemptID: attemptID, Instance: instanceRef(inst), Image: inst.Image, RegistryAuth: registryAuth, Arch: arch,
			AgentPackages: agentPackages, AgentPackageOptions: packageOpts,
			Resources:       provider.Resources{CPUMillis: inst.CpuMillis, MemoryBytes: inst.MemoryBytes, DiskBytes: inst.DiskBytes},
			SandboxRuntime:  inst.SandboxRuntime,
			Env:             env,
			AllowCreateData: allowCreateData,
			DataGeneration:  inst.DataGeneration,
			FenceSeq:        fenceSeq,
		})
	})
}

func (c *Controller) prepareEnsure(ctx context.Context, p Provider, inst sqlc.AgentInstance) (
	map[string]string, *provider.RegistryAuth, []provider.AgentPackage, provider.AgentPackageOptions, error,
) {
	env := map[string]string{"OPENGENT_PLATFORM_CA": c.o.PlatformCAPEM, "OPENGENT_INSTANCE_ID": inst.ID}
	tunneled := p.Capabilities().Access == provider.AccessInstanceTunnel
	switch {
	case c.o.TunnelBootstrap != nil:
		boot, err := c.o.TunnelBootstrap(ctx, inst, tunneled)
		if errors.Is(err, ErrIdentityUnconfigured) && !tunneled {
			break
		}
		if err != nil {
			return nil, nil, nil, provider.AgentPackageOptions{}, err
		}
		maps.Copy(env, boot)
	case tunneled:
		return nil, nil, nil, provider.AgentPackageOptions{}, errors.New("instance tunnels are not configured on this control plane")
	}
	var registryAuth *provider.RegistryAuth
	if c.registryAuth != nil {
		a, err := c.registryAuth(ctx, inst)
		if err != nil {
			return nil, nil, nil, provider.AgentPackageOptions{}, fmt.Errorf("registry credentials for %s: %w", inst.ID, err)
		}
		registryAuth = a
	}
	var (
		agentPackages []provider.AgentPackage
		packageOpts   provider.AgentPackageOptions
	)
	if c.agentPackages != nil {
		agentPackages, packageOpts = c.agentPackages(ctx, inst)
	}
	return env, registryAuth, agentPackages, packageOpts, nil
}

func (c *Controller) imageArch(ctx context.Context, inst sqlc.AgentInstance) (string, error) {
	if !inst.CustomImageBuildID.Valid {
		return "", nil
	}
	var platform string
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		p, err := q.GetImageBuildPlatform(ctx, sqlc.GetImageBuildPlatformParams{TenantID: inst.TenantID, ID: inst.CustomImageBuildID.String})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		platform = p
		return err
	})
	if err != nil {
		return "", fmt.Errorf("load image build platform of %s: %w", inst.ID, err)
	}
	return domain.PlatformArch(platform), nil
}

func runtimeKnownInactive(actualState string) bool {
	switch actualState {
	case "stopped", "missing", "paused":
		return true
	default:
		return false
	}
}

func (c *Controller) sendStop(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if !c.placed(ctx, inst) {
		return c.stopped(ctx, op, inst)
	}
	// 撤回未配置的调度超时 Pod 或已知未运行实例时保留吊销标记待下次启动清理，直接停机释放资源。
	if inst.SessionRevokeVersion > 0 && effectiveWithdrawReason(op, inst) == "" {
		if runtimeKnownInactive(inst.ActualState) {
			return c.sendStopCommand(ctx, op, inst, phaseStopWithPendingRevoke, phaseAwaitStopPendingRevoke)
		}
		return c.setPhase(ctx, op, phaseRevokeBeforeStop, 0)
	}
	return c.sendStopCommand(ctx, op, inst, phaseStop, phaseAwaitStop)
}

func (c *Controller) sendStopCommand(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, sendPhase, awaitPhase string) (next, error) {
	requireDurableStopAck := false
	if op.Type == OpRestart && op.ActorType == "system" {
		outcome, n, err := c.verifyAutoCapabilityRestartBeforeStop(ctx, op, inst, sendPhase)
		if err != nil || outcome == autoRestartVerifyDeferred || outcome == autoRestartVerifyRetry {
			return n, err
		}
		requireDurableStopAck = outcome == autoRestartVerifyReady
	}
	grace := c.o.StopGrace
	if op.StopGraceSeconds.Valid {
		grace = time.Duration(op.StopGraceSeconds.Int32) * time.Second
	} else if op.Type == OpHibernate && c.hibernateGrace != nil {
		var err error
		grace, err = c.hibernateGrace(ctx, inst)
		if err != nil {
			return next{}, fmt.Errorf("load hibernate grace: %w", err)
		}
	}
	var seconds pgtype.Int4
	if err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		var err error
		seconds, err = q.PinOperationStopGrace(ctx, sqlc.PinOperationStopGraceParams{
			TenantID: op.TenantID, ID: op.ID, GraceSeconds: int32(grace / time.Second), //nolint:gosec // 配置与策略均有上限
		})
		return err
	}); err != nil {
		return next{}, fmt.Errorf("pin stop grace: %w", err)
	}
	var expectedRunID string
	if op.Type == OpRestart {
		runID, runSupported, runOK, runErr := c.providerCurrentRunID(ctx, inst)
		if runErr != nil {
			c.o.Logger.WarnContext(ctx, "read current sandbox run id before stop failed; refusing unfenced stop",
				"instance_id", inst.ID, "operation_id", op.ID, "run_supported", runSupported, "error", runErr)
			return c.handleUnavailableRunIDBeforeStop(ctx, op, inst, sendPhase, runErr.Error())
		}
		if runSupported {
			if !runOK {
				if stopped, known, inspErr := c.providerConfirmStopped(ctx, inst); inspErr == nil && known && stopped {
					c.o.Logger.InfoContext(ctx, "sandbox already stopped when reading current run id before stop",
						"instance_id", inst.ID, "operation_id", op.ID)
					return c.stopped(ctx, op, inst)
				}
				c.o.Logger.WarnContext(ctx, "current sandbox run id unavailable before stop; refusing unfenced stop",
					"instance_id", inst.ID, "operation_id", op.ID)
				return c.handleUnavailableRunIDBeforeStop(ctx, op, inst, sendPhase, "sandbox run identity is temporarily unavailable")
			}
			expectedRunID = runID
		} else {
			expectedRunID = expectedNodeRunOpID(op, inst)
		}
	} else {
		// 普通停机跳过云沙箱 CurrentRunID，节点目标直接以 last_ensure_op_id 做围栏。
		expectedRunID = expectedNodeRunOpID(op, inst)
	}
	if requireDurableStopAck && inst.NodeID.Valid && expectedRunID == "" {
		c.o.Logger.WarnContext(ctx, "node last_ensure_op_id unavailable before protected stop; refusing unfenced stop",
			"instance_id", inst.ID, "operation_id", op.ID, "node_id", inst.NodeID.String)
		return c.handleUnavailableRunIDBeforeStop(ctx, op, inst, sendPhase,
			"node container run generation is unknown; deferring automatic capability restart")
	}
	stopBudget := stopDispatchBudget(c.stopTimeout(op))
	return c.send(ctx, op, inst, sendPhase, awaitPhase, func(ctx context.Context, p Provider, attemptID string, fenceSeq uint64) error {
		return p.Stop(ctx, provider.StopRequest{
			AttemptID:             attemptID,
			Instance:              instanceRef(inst),
			Grace:                 time.Duration(seconds.Int32) * time.Second,
			AllowAbsent:           op.Type != OpRestart,
			ExpectedRunID:         expectedRunID,
			Timeout:               stopBudget,
			RequireDurableStopAck: requireDurableStopAck,
			FenceSeq:              fenceSeq,
		})
	})
}

func (c *Controller) stopTimeout(op sqlc.Operation) time.Duration {
	grace := c.o.StopGrace
	if op.StopGraceSeconds.Valid {
		grace = time.Duration(op.StopGraceSeconds.Int32) * time.Second
	}
	return max(c.o.StopTimeout, grace+time.Minute)
}

func (c *Controller) SetHibernateGraceSource(source func(context.Context, sqlc.AgentInstance) (time.Duration, error)) {
	c.hibernateGrace = source
}

func (c *Controller) sendDelete(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	return c.send(ctx, op, inst, phaseDelete, phaseAwaitDelete, func(ctx context.Context, p Provider, attemptID string, fenceSeq uint64) error {
		return p.Delete(ctx, provider.DeleteRequest{AttemptID: attemptID, Instance: instanceRef(inst), FenceSeq: fenceSeq})
	})
}

func (c *Controller) awaitNode(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, timeout time.Duration,
	retryPhase string, onOK func(context.Context, sqlc.Operation, sqlc.AgentInstance) (next, error),
) (next, error) {
	switch op.NodeResult {
	case "ok":
		return onOK(ctx, op, inst)
	case "error":
		if retryPhase == phaseEnsure && nodeErrorCode(op.NodeError) == ReasonHostFirewallUnhealthy {
			phaseAttempts := op.PhaseAttempts
			if phaseAttempts > 0 {
				phaseAttempts--
			}
			if _, err := c.setPhase(ctx, op, phaseEnsure, phaseAttempts); err != nil {
				return next{}, err
			}
			c.logStartupPaused(ctx, op, inst, "node rejected instance startup because host firewall is unhealthy")
			return waitFor(max(2*c.o.PollInterval, time.Second)), nil
		}
		if (retryPhase == phaseEnsure || retryPhase == phaseSnapshotEnsure) && nodeErrorCode(op.NodeError) == provider.CodeRegistrySecretForbidden {
			return c.fail(ctx, op, inst, ReasonRegistrySecretForbidden, op.NodeError)
		}
		if nodeErrorCode(op.NodeError) == provider.CodeImagePrepareFailed {
			return c.retryOrFail(ctx, op, inst, retryPhase, ReasonImagePrepareFailed, op.NodeError)
		}
		// 无撤回确认证明时转入持久停止撤回，绝不重发 Ensure。
		if retryPhase == phaseEnsure || retryPhase == phaseSnapshotEnsure {
			if clean, ok := provider.UnschedulableWithdrawn(op.NodeError); ok {
				return c.fail(ctx, op, inst, ReasonNoCapacity, clean)
			}
			if code := nodeErrorCode(op.NodeError); code == provider.CodeUnschedulable || code == provider.CodeUnschedulableWithdrawFailed {
				return c.withdrawUnschedulable(ctx, op, retryPhase, op.NodeError)
			}
		}
		if retryPhase == phaseStop || retryPhase == phaseStopWithPendingRevoke {
			code := nodeErrorCode(op.NodeError)
			isDefinitiveRejection := code == provider.CodeStopNotDispatched || code == provider.CodeStaleStop || code == "ATTEMPT_SUPERSEDED"
			if op.Type == OpRestart && op.ActorType == "system" && isDefinitiveRejection {
				// 仅清除当前 attempt 标记，绝不抹去更早尝试的未决状态。
				if cerr := c.clearUnackedAutoStopAttempt(ctx, op.TenantID, op.ID, op.Attempts); cerr != nil {
					return next{}, cerr
				}
			} else if !isDefinitiveRejection && (inst.ActualState == "stopped" || inst.ActualState == "missing") &&
				stopAttemptDetailMatchesOp(inst.ActualDetail, op) {
				c.o.Logger.WarnContext(ctx, "ambiguous stop error reconciled via node stopped_attempt tag",
					"instance_id", inst.ID, "operation_id", op.ID, "op_type", op.Type, "node_error", op.NodeError, "actual_detail", inst.ActualDetail)
				return c.stopped(ctx, op, inst)
			} else if op.Type == OpRestart && op.ActorType == "system" && !isDefinitiveRejection {
				if stopped, known, inspErr := c.providerConfirmStopped(ctx, inst); inspErr == nil && known && stopped {
					c.o.Logger.WarnContext(ctx, "ambiguous stop error reconciled via provider inspection: instance confirmed stopped",
						"instance_id", inst.ID, "operation_id", op.ID, "node_error", op.NodeError)
					return c.stopped(ctx, op, inst)
				}
			}
		}
		return c.retryOrFail(ctx, op, inst, retryPhase, ReasonNodeFailed, op.NodeError)
	}
	if retryPhase == phaseEnsure || retryPhase == phaseSnapshotEnsure {
		expectedAttempt := nodeOpID(op, op.Attempts)
		// OperationResult 丢失时按节点对账标签收尾或转持久撤回；
		// 旧版无标签状态保留 WaitingUnschedulable，绝不清空等待依据。
		if attemptID, ok := provider.UnschedulableAttemptWithdrawn(inst.ActualDetail); ok && attemptID == expectedAttempt {
			why := op.WaitingMessage
			if why == "" {
				why = "the instance pod was not scheduled in time"
			}
			return c.fail(ctx, op, inst, ReasonNoCapacity, why)
		}
		if attemptID, why, ok := provider.UnschedulableAttemptWithdrawing(inst.ActualDetail); ok && attemptID == expectedAttempt {
			if why == "" {
				why = op.WaitingMessage
			}
			if why == "" {
				why = "the instance pod was not scheduled in time"
			}
			return c.withdrawUnschedulable(ctx, op, retryPhase, why)
		}
		if attemptID, why, ok := provider.UnschedulableAttemptFailed(inst.ActualDetail); ok && attemptID == expectedAttempt {
			if why == "" {
				why = "the instance pod was not scheduled in time"
			}
			return c.withdrawUnschedulable(ctx, op, retryPhase, why)
		}
		reason, msg := "", ""
		if why, ok := provider.WaitingForScheduling(inst.ActualDetail); ok {
			reason, msg = WaitingUnschedulable, why
		} else if why, ok := provider.LegacyUnschedulableFailed(inst.ActualDetail); ok && op.WaitingReason == WaitingUnschedulable {
			reason, msg = WaitingUnschedulable, why
		} else if op.WaitingReason == WaitingUnschedulable && strings.HasPrefix(inst.ActualDetail, "Stopped") {
			reason, msg = WaitingUnschedulable, op.WaitingMessage
		}
		if reason != "" || op.WaitingReason == WaitingUnschedulable {
			if err := c.setWaiting(ctx, op, reason, msg); err != nil {
				return next{}, err
			}
			op.WaitingReason, op.WaitingMessage = reason, msg
		}
	}
	if (retryPhase == phaseStop || retryPhase == phaseStopWithPendingRevoke) && (inst.ActualState == "stopped" || inst.ActualState == "missing") {
		if attemptID, ok := provider.StopAttemptConfirmed(inst.ActualDetail); ok && stopAttemptMatchesOp(attemptID, op) {
			c.o.Logger.InfoContext(ctx, "stop attempt confirmed via node reconcile tag",
				"instance_id", inst.ID, "operation_id", op.ID, "attempt_id", attemptID)
			return c.stopped(ctx, op, inst)
		}
	}
	if timeNow().Sub(op.PhaseStartedAt.Time) > timeout {
		if retryPhase == phaseEnsure || retryPhase == phaseSnapshotEnsure {
			if why, ok := provider.WaitingForScheduling(inst.ActualDetail); ok || op.WaitingReason == WaitingUnschedulable {
				detail := why
				if detail == "" {
					detail = op.WaitingMessage
				}
				if detail == "" {
					detail = "the instance pod was not scheduled in time"
				}
				return c.withdrawUnschedulable(ctx, op, retryPhase, detail)
			}
		}
		if op.Type == OpRestart && op.ActorType == "system" &&
			(retryPhase == phaseStop || retryPhase == phaseStopWithPendingRevoke) && inst.DesiredState == "running" {
			var (
				holderRow sqlc.CapabilityDrainHolder
				hasHolder bool
			)
			if err := c.o.Store.WithScope(ctx, store.Scope{TenantID: op.TenantID}, func(q *sqlc.Queries) error {
				row, qerr := q.GetCapabilityDrainHolderByRestartOp(ctx, sqlc.GetCapabilityDrainHolderByRestartOpParams{
					TenantID:    op.TenantID,
					RestartOpID: op.ID,
				})
				if errors.Is(qerr, pgx.ErrNoRows) {
					return nil
				}
				if qerr != nil {
					return qerr
				}
				holderRow = row
				hasHolder = true
				return nil
			}); err != nil {
				return next{}, fmt.Errorf("load capability drain holder on stop timeout %s: %w", op.ID, err)
			}
			if hasHolder && holderRow.UnackedStopAttempt > 0 {
				// 未决异步 Stop 超时：只读确认已停即收敛；非代次隔离执行端绝不叠加第二笔 Stop/Ensure；
				// 代次隔离且空闲时分配新 AttemptID 补发（保留原 unacked_stop_attempt），其余留 await_stop 不开门闸。
				stopped, known, inspErr := c.providerConfirmStopped(ctx, inst)
				if inspErr == nil && known && stopped {
					c.o.Logger.WarnContext(ctx, "unacknowledged stop reconciled via provider inspection: instance confirmed stopped",
						"instance_id", inst.ID, "operation_id", op.ID, "attempts", op.Attempts)
					return c.stopped(ctx, op, inst)
				}
				if !c.providerStopGenerationFenced(ctx, inst) {
					c.o.Logger.WarnContext(ctx, "keeping unacknowledged stop pending on non-generation-fenced provider: refusing stacked second stop",
						"instance_id", inst.ID, "operation_id", op.ID, "attempts", op.Attempts,
						"provider_stopped", stopped, "provider_known", known, "inspect_error", inspErr)
					return waitFor(c.o.PollInterval), nil
				}
				dctx, dcancel := context.WithTimeout(ctx, drainCallTimeout)
				dres, derr := c.agent(inst).DrainFor(dctx, holderRow.Holder, holderRow.RunOpID)
				dcancel()
				if derr == nil && dres.RuntimeRunning && dres.Settled {
					act, actErr := c.Activity(ctx, inst)
					if !ActivityInUse(act, actErr) {
						grace := c.o.StopGrace
						if op.StopGraceSeconds.Valid {
							grace = time.Duration(op.StopGraceSeconds.Int32) * time.Second
						}
						var expectedRunID string
						runID, runSupported, runOK, runErr := c.providerCurrentRunID(ctx, inst)
						if runErr != nil || (runSupported && !runOK) {
							c.o.Logger.WarnContext(ctx, "skipping timeout stop redispatch: current sandbox run id unavailable",
								"instance_id", inst.ID, "operation_id", op.ID, "run_supported", runSupported, "run_ok", runOK, "error", runErr)
							return waitFor(c.o.PollInterval), nil
						}
						if runSupported {
							expectedRunID = runID
						} else {
							expectedRunID = expectedNodeRunOpID(op, inst)
							if inst.NodeID.Valid && expectedRunID == "" {
								c.o.Logger.WarnContext(ctx, "skipping timeout stop redispatch: node last_ensure_op_id unavailable",
									"instance_id", inst.ID, "operation_id", op.ID, "node_id", inst.NodeID.String)
								return waitFor(c.o.PollInterval), nil
							}
						}
						var (
							newAttempt int32
							fenceSeq   uint64
							advanced   bool
						)
						if terr := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
							// 按 agent_instances → operations 锁序加锁，避免与 CancelOperation/Act 死锁。
							if _, lerr := q.LockInstance(ctx, sqlc.LockInstanceParams{
								TenantID: op.TenantID, ID: inst.ID,
							}); lerr != nil && !errors.Is(lerr, pgx.ErrNoRows) {
								return lerr
							}
							n, err := q.AdvanceOperationAwaitAttempt(ctx, sqlc.AdvanceOperationAwaitAttemptParams{
								TenantID: op.TenantID, ID: op.ID, Phase: op.Phase, Attempts: op.Attempts,
							})
							if errors.Is(err, pgx.ErrNoRows) {
								return nil
							}
							if err != nil {
								return err
							}
							if seq, serr := q.GetInstanceNodeFenceSeq(ctx, sqlc.GetInstanceNodeFenceSeqParams{
								TenantID: op.TenantID, ID: inst.ID,
							}); serr != nil && !errors.Is(serr, pgx.ErrNoRows) {
								return serr
							} else if serr == nil && seq > 0 {
								fenceSeq = uint64(seq)
							}
							newAttempt = n
							advanced = true
							return nil
						}); terr != nil {
							return next{}, fmt.Errorf("advance await stop attempt for %s: %w", op.ID, terr)
						}
						if !advanced {
							// 探测期间状态已变化，不补发重复 Stop。
							return proceed, nil
						}
						attemptID := nodeOpID(op, newAttempt)
						stopBudget := stopDispatchBudget(c.stopTimeout(op))
						sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
						rerr := c.providerFor(ctx, inst).Stop(sctx, provider.StopRequest{
							AttemptID:             attemptID,
							Instance:              instanceRef(inst),
							Grace:                 grace,
							ExpectedRunID:         expectedRunID,
							Timeout:               stopBudget,
							RequireDurableStopAck: true,
							FenceSeq:              fenceSeq,
						})
						scancel()
						if rerr != nil {
							c.o.Logger.WarnContext(ctx, "redispatch unacknowledged stop attempt failed; keeping await phase",
								"instance_id", inst.ID, "operation_id", op.ID, "attempt_id", attemptID, "error", rerr)
						} else {
							c.o.Logger.InfoContext(ctx, "redispatched unacknowledged stop attempt on verified idle runtime",
								"instance_id", inst.ID, "operation_id", op.ID, "attempt_id", attemptID)
						}
						return waitFor(c.o.PollInterval), nil
					}
				}
				c.o.Logger.WarnContext(ctx, "keeping unacknowledged auto-restart stop pending in await phase until reconciled",
					"instance_id", inst.ID, "operation_id", op.ID, "attempts", op.Attempts,
					"provider_stopped", stopped, "provider_known", known, "inspect_error", inspErr, "drain_error", derr)
				return waitFor(c.o.PollInterval), nil
			}
		}
		return c.retryOrFail(ctx, op, inst, retryPhase, ReasonNodeTimeout, "the node did not report a result in time")
	}
	if retryPhase == phaseEnsure || retryPhase == phaseSnapshotEnsure {
		return waitFor(c.startupPollInterval(op)), nil
	}
	return waitFor(c.o.PollInterval), nil
}

func nodeErrorCode(detail string) string {
	code, _, _ := strings.Cut(detail, ":")
	return strings.TrimSpace(code)
}

func stopAttemptDetailMatchesOp(detail string, op sqlc.Operation) bool {
	attemptID, ok := provider.StopAttemptConfirmed(detail)
	return ok && stopAttemptMatchesOp(attemptID, op)
}

func stopAttemptMatchesOp(attemptID string, op sqlc.Operation) bool {
	opID, attemptStr, ok := strings.Cut(attemptID, ".")
	if !ok || opID != op.ID {
		return false
	}
	n, err := strconv.ParseInt(attemptStr, 10, 32)
	if err != nil || n <= 0 {
		return false
	}
	if op.EnsureDispatched {
		// 本操作已派发过 Ensure（如 Stop .1 → Ensure .2 → Stop .3），禁止匹配 Ensure 之前的旧 Stop 标签。
		return int32(n) == op.Attempts
	}
	return int32(n) <= op.Attempts
}

func expectedNodeRunOpID(op sqlc.Operation, inst sqlc.AgentInstance) string {
	// 仅节点/K8s 目标按 op_* 校验容器代次；云沙箱使用平台原生 RunID，不可传 op_*。
	if !inst.NodeID.Valid {
		return ""
	}
	if op.EnsureDispatched {
		return op.ID
	}
	// 仅绑定实际派发过 Ensure 的 last_ensure_op_id，不读快照重配也会推进的 runtime_run_op_id。
	if inst.LastEnsureOpID.Valid && inst.LastEnsureOpID.String != "" {
		return inst.LastEnsureOpID.String
	}
	return ""
}

// 已有未决 Stop 时继续等待不释放门闸；未派发过则耗尽重试后安全延期并释放门闸。
func (c *Controller) handleUnavailableRunIDBeforeStop(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, sendPhase, reason string) (next, error) {
	if op.Type == OpRestart && op.ActorType == "system" {
		unacked, err := c.hasUnackedAutoStop(ctx, op, inst)
		if err != nil {
			return next{}, err
		}
		if unacked {
			return waitFor(c.o.PollInterval), nil
		}
		op.PhaseAttempts++
		if int(op.PhaseAttempts) >= c.o.MaxAttempts {
			var (
				holderRow sqlc.CapabilityDrainHolder
				hasHolder bool
			)
			if err := c.o.Store.WithScope(ctx, store.Scope{TenantID: op.TenantID}, func(q *sqlc.Queries) error {
				row, qerr := q.GetCapabilityDrainHolderByRestartOp(ctx, sqlc.GetCapabilityDrainHolderByRestartOpParams{
					TenantID: op.TenantID, RestartOpID: op.ID,
				})
				if errors.Is(qerr, pgx.ErrNoRows) {
					return nil
				}
				if qerr != nil {
					return qerr
				}
				holderRow = row
				hasHolder = true
				return nil
			}); err != nil {
				return next{}, fmt.Errorf("load capability drain holder before deferring %s: %w", op.ID, err)
			}
			if hasHolder && holderRow.UnackedStopAttempt == 0 {
				outcome, n, derr := c.deferAutoCapabilityRestart(ctx, op, inst, holderRow, false,
					"deferred automatic capability restart because sandbox run identity could not be read before stop: "+reason)
				if derr != nil || outcome == autoRestartVerifyDeferred {
					return n, derr
				}
				return c.setPhase(ctx, op, sendPhase, 0)
			}
		}
		return c.retryOrFail(ctx, op, inst, sendPhase, ReasonNodeUnavailable, reason)
	}
	op.PhaseAttempts++
	return c.retryOrFail(ctx, op, inst, sendPhase, ReasonNodeUnavailable, reason)
}

// 严格短于 stopTimeout，确保迟到 /pause 在超时恢复或 Ensure 前被取消。
func stopDispatchBudget(stopTimeout time.Duration) time.Duration {
	if stopTimeout <= 0 {
		return 0
	}
	margin := min(10*time.Second, stopTimeout/4)
	if margin <= 0 {
		margin = stopTimeout / 2
	}
	return max(stopTimeout-margin, time.Millisecond)
}

// purge、撤回中停止及有未决 Stop 的自动能力重启永不放弃。
func (c *Controller) retryOrFail(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, retryPhase, code, msg string) (next, error) {
	mustConfirmStop := (retryPhase == phaseStop || retryPhase == phaseStopWithPendingRevoke) && effectiveWithdrawReason(op, inst) != ""
	if !mustConfirmStop && (retryPhase == phaseStop || retryPhase == phaseStopWithPendingRevoke) {
		unacked, err := c.hasUnackedAutoStop(ctx, op, inst)
		if err != nil {
			return next{}, err
		}
		mustConfirmStop = unacked
	}
	if int(op.PhaseAttempts) >= c.o.MaxAttempts && op.Type != OpPurge && !mustConfirmStop {
		return c.fail(ctx, op, inst, code, msg)
	}
	if _, err := c.setPhase(ctx, op, retryPhase, op.PhaseAttempts); err != nil {
		return next{}, err
	}
	backoff := min(time.Duration(1<<min(op.PhaseAttempts, 6))*time.Second, time.Minute)
	return waitFor(backoff), nil
}

func (c *Controller) hasUnackedAutoStop(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (bool, error) {
	if op.Type != OpRestart || op.ActorType != "system" || inst.DesiredState != "running" || c.o.Store == nil {
		return false, nil
	}
	var unacked bool
	err := c.o.Store.WithScope(ctx, store.Scope{TenantID: op.TenantID}, func(q *sqlc.Queries) error {
		row, qerr := q.GetCapabilityDrainHolderByRestartOp(ctx, sqlc.GetCapabilityDrainHolderByRestartOpParams{
			TenantID:    op.TenantID,
			RestartOpID: op.ID,
		})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return nil
		}
		if qerr != nil {
			return qerr
		}
		unacked = row.UnackedStopAttempt > 0
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("check unacked auto stop for %s: %w", op.ID, err)
	}
	return unacked, nil
}

func (c *Controller) ensured(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if err := c.claimSandboxImage(ctx, inst); err != nil {
		return next{}, err
	}
	if op.Type == OpRebuild && inst.State == string(domain.StateRebuilding) {
		return c.setPhase(ctx, op, phaseRestore, 0)
	}
	if op.Type == OpRestore && inst.State == string(domain.StateProvisioning) {
		return c.setPhase(ctx, op, phaseRestore, 0)
	}
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		if inst.State == string(domain.StateProvisioning) {
			if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
				TenantID: inst.TenantID, ID: inst.ID, State: string(domain.StateStarting),
			}); err != nil {
				return err
			}
		}
		nextPhase := phaseConfigure
		if inst.SessionRevokeVersion > 0 {
			nextPhase = phaseRevokeBeforeConfigure
		}
		_, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: nextPhase})
		return err
	})
	if err != nil {
		return next{}, fmt.Errorf("instance %s started: %w", inst.ID, err)
	}
	return proceed, nil
}

func (c *Controller) claimSandboxImage(ctx context.Context, inst sqlc.AgentInstance) error {
	if !inst.TargetID.Valid || inst.NodeID.Valid {
		return nil
	}
	if err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		return q.ClaimInstanceSandboxImage(ctx, sqlc.ClaimInstanceSandboxImageParams{TenantID: inst.TenantID, ID: inst.ID})
	}); err != nil {
		return fmt.Errorf("record sandbox image of %s: %w", inst.ID, err)
	}
	return nil
}

func (c *Controller) agent(inst sqlc.AgentInstance) *runtimeagent.Client {
	return &runtimeagent.Client{Cert: c.o.PlatformCert, Dial: func(ctx context.Context) (net.Conn, error) {
		return c.providerFor(ctx, inst).Dial(ctx, instanceRef(inst), runtimeagent.ControlPort)
	}}
}

const drainCallTimeout = runtimeagent.DrainTimeout + 15*time.Second

type autoRestartVerifyOutcome uint8

const (
	autoRestartVerifyNone autoRestartVerifyOutcome = iota
	autoRestartVerifyReady
	autoRestartVerifyDeferred
	autoRestartVerifyRetry
)

func (c *Controller) drainBeforeStop(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if op.Type == OpRestart && op.ActorType == "system" {
		outcome, n, err := c.verifyAutoCapabilityRestartBeforeStop(ctx, op, inst, phaseDrainBeforeStop)
		if err != nil || outcome == autoRestartVerifyDeferred || outcome == autoRestartVerifyRetry {
			return n, err
		}
		if outcome == autoRestartVerifyReady {
			// 保留 drain holder 至 stopped() 确认停机，供 phaseStop 崩溃恢复复核。
			return c.setPhase(ctx, op, phaseStop, 0)
		}
	}
	c.drainRuntime(ctx, op, inst)
	return c.setPhase(ctx, op, phaseStop, 0)
}

func (c *Controller) verifyAutoCapabilityRestartBeforeStop(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, retryPhase string) (autoRestartVerifyOutcome, next, error) {
	var (
		holderRow sqlc.CapabilityDrainHolder
		hasHolder bool
	)
	if err := c.o.Store.WithScope(ctx, store.Scope{TenantID: op.TenantID}, func(q *sqlc.Queries) error {
		row, qerr := q.GetCapabilityDrainHolderByRestartOp(ctx, sqlc.GetCapabilityDrainHolderByRestartOpParams{
			TenantID:    op.TenantID,
			RestartOpID: op.ID,
		})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return nil
		}
		if qerr != nil {
			return qerr
		}
		holderRow = row
		hasHolder = true
		return nil
	}); err != nil {
		return autoRestartVerifyDeferred, next{}, fmt.Errorf("load capability drain holder for %s: %w", op.ID, err)
	}
	if !hasHolder {
		return autoRestartVerifyNone, next{}, nil
	}
	// 仅 DesiredState!=running 跳过活体复核；绝不凭过期 ActualState 直接 Stop 活跃 T3。
	if inst.DesiredState != "running" {
		return autoRestartVerifyNone, next{}, nil
	}
	if holderRow.UnackedStopAttempt > 0 {
		// 未决 Stop 回到 phaseStop 时仅凭 stopped_attempt、只读确认或活体空闲推进，绝不回写 running 或开门闸。
		if inst.ActualState == "stopped" || inst.ActualState == "missing" {
			if attemptID, ok := provider.StopAttemptConfirmed(inst.ActualDetail); ok && stopAttemptMatchesOp(attemptID, op) {
				c.o.Logger.InfoContext(ctx, "stop attempt confirmed via node reconcile tag in phaseStop",
					"instance_id", inst.ID, "operation_id", op.ID, "attempt_id", attemptID)
				n, serr := c.stopped(ctx, op, inst)
				return autoRestartVerifyRetry, n, serr
			}
		}
		stopped, known, inspErr := c.providerConfirmStopped(ctx, inst)
		if inspErr == nil && known && stopped {
			c.o.Logger.WarnContext(ctx, "unacknowledged stop reconciled in phaseStop via provider inspection: converging to stopped()",
				"instance_id", inst.ID, "operation_id", op.ID, "unacked_attempt", holderRow.UnackedStopAttempt)
			n, serr := c.stopped(ctx, op, inst)
			return autoRestartVerifyRetry, n, serr
		}
		if !c.providerStopGenerationFenced(ctx, inst) {
			c.o.Logger.WarnContext(ctx, "keeping auto capability restart pending on non-generation-fenced provider: refusing stacked second stop",
				"instance_id", inst.ID, "operation_id", op.ID, "unacked_attempt", holderRow.UnackedStopAttempt,
				"provider_stopped", stopped, "provider_known", known, "inspect_error", inspErr)
			return autoRestartVerifyRetry, waitFor(c.o.PollInterval), nil
		}
		dctx, dcancel := context.WithTimeout(ctx, drainCallTimeout)
		dres, derr := c.agent(inst).DrainFor(dctx, holderRow.Holder, holderRow.RunOpID)
		dcancel()
		if derr == nil && dres.RuntimeRunning && dres.Settled {
			act, actErr := c.Activity(ctx, inst)
			if !ActivityInUse(act, actErr) {
				c.o.Logger.InfoContext(ctx, "runtime drained on retry after ambiguous stop error",
					"instance_id", inst.ID, "operation_id", op.ID, "unacked_attempt", holderRow.UnackedStopAttempt)
				return autoRestartVerifyReady, next{}, nil
			}
		}
		c.o.Logger.WarnContext(ctx, "keeping auto capability restart pending: unacknowledged stop attempt has not reconciled",
			"instance_id", inst.ID, "operation_id", op.ID, "unacked_attempt", holderRow.UnackedStopAttempt,
			"provider_stopped", stopped, "provider_known", known, "inspect_error", inspErr, "drain_error", derr)
		return autoRestartVerifyRetry, waitFor(c.o.PollInterval), nil
	}

	// 首次 Stop 前复核代次围栏能力，防御排队后节点降级为 durable_stop_ack=false。
	if !c.providerStopGenerationFenced(ctx, inst) {
		c.o.Logger.InfoContext(ctx, "defer capability auto-restart before first stop: target does not advertise generation-fenced stop",
			"instance_id", inst.ID, "operation_id", op.ID, "node_id", inst.NodeID.String)
		return c.deferAutoCapabilityRestart(ctx, op, inst, holderRow, false,
			"deferred automatic capability restart because the target no longer supports generation-fenced stop")
	}

	dctx, cancel := context.WithTimeout(ctx, drainCallTimeout)
	res, derr := c.agent(inst).DrainFor(dctx, holderRow.Holder, holderRow.RunOpID)
	cancel()
	var (
		act    runtimeagent.Activity
		actErr error
	)
	staleRunOp := errors.Is(derr, runtimeagent.ErrStaleRunOp)
	var statusErr *runtimeagent.StatusError
	drainHTTPStatus := errors.As(derr, &statusErr)
	if derr == nil && res.RuntimeRunning {
		readyToStop := res.Settled
		if readyToStop {
			act, actErr = c.Activity(ctx, inst)
			readyToStop = !ActivityInUse(act, actErr)
		}
		if readyToStop {
			c.o.Logger.InfoContext(ctx, "runtime drained", "instance_id", inst.ID, "operation_id", op.ID,
				"runtime_running", res.RuntimeRunning)
			return autoRestartVerifyReady, next{}, nil
		}
	} else if !staleRunOp && op.Attempts > 0 && derr != nil && !drainHTTPStatus {
		// 排空不可达时先查活体 Activity，确认不可达且仅经 StopStateInspector 确认已停才重发 Stop。
		act, actErr = c.Activity(ctx, inst)
		var actStatusErr *runtimeagent.StatusError
		runtimeReachable := actErr == nil || errors.As(actErr, &actStatusErr)
		if !runtimeReachable {
			stopped, known, inspErr := c.providerConfirmStopped(ctx, inst)
			if inspErr == nil && known && stopped {
				c.o.Logger.WarnContext(ctx, "proceeding with idempotent stop retry: provider confirmed instance stopped after prior stop attempt",
					"instance_id", inst.ID, "operation_id", op.ID, "attempts", op.Attempts, "drain_error", derr)
				return autoRestartVerifyReady, next{}, nil
			}
			c.o.Logger.WarnContext(ctx, "retrying pre-stop probe: runtime unreachable and provider stop state unconfirmed after prior stop attempt",
				"instance_id", inst.ID, "operation_id", op.ID, "attempts", op.Attempts, "phase_attempts", op.PhaseAttempts,
				"drain_error", derr, "provider_stopped", stopped, "provider_known", known, "inspect_error", inspErr)
			op.PhaseAttempts++
			n, rerr := c.retryOrFail(ctx, op, inst, retryPhase, ReasonNodeUnavailable,
				"could not confirm whether the instance stopped before retrying automatic capability restart")
			return autoRestartVerifyRetry, n, rerr
		}
	}

	if derr != nil || !res.RuntimeRunning || !res.Settled {
		c.o.Logger.WarnContext(ctx, "defer capability auto-restart before stop: runtime drain check failed",
			"instance_id", inst.ID, "operation_id", op.ID, "error", derr,
			"runtime_running", res.RuntimeRunning, "settled", res.Settled,
			"running_effects", res.RunningEffects, "effects_due", res.EffectsDue)
	} else {
		c.o.Logger.InfoContext(ctx, "defer capability auto-restart before stop: runtime became active before stop",
			"instance_id", inst.ID, "operation_id", op.ID,
			"activity_error", actErr, "active_runs", act.ActiveRuns, "pending_approval", act.PendingApprovalSince != nil)
	}

	return c.deferAutoCapabilityRestart(ctx, op, inst, holderRow, staleRunOp,
		"deferred automatic capability restart because the runtime became active or could not be confirmed drained before stop")
}

func (c *Controller) deferAutoCapabilityRestart(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, holderRow sqlc.CapabilityDrainHolder, staleRunOp bool, errMsg string) (autoRestartVerifyOutcome, next, error) {
	wantStop := false
	alreadyFinished := false
	hasUnackedStop := false
	if err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		wantStop = false
		alreadyFinished = false
		hasUnackedStop = false
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: op.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			if err := q.DeleteCapabilityDrainHolder(ctx, sqlc.DeleteCapabilityDrainHolderParams{
				TenantID: op.TenantID, Holder: holderRow.Holder,
			}); err != nil {
				return err
			}
			_, err = q.FinishOperation(ctx, sqlc.FinishOperationParams{
				TenantID: op.TenantID, ID: op.ID, Status: OpStatusFailed, ErrorCode: ReasonInstanceNotFound, ErrorMessage: "the instance no longer exists",
			})
			alreadyFinished = true
			return err
		}
		if err != nil {
			return err
		}
		curOp, err := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: op.TenantID, ID: op.ID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && (curOp.Status == OpStatusSucceeded || curOp.Status == OpStatusFailed)) {
			alreadyFinished = true
			return nil
		}
		if err != nil {
			return err
		}
		if curHolder, herr := q.GetCapabilityDrainHolderByRestartOp(ctx, sqlc.GetCapabilityDrainHolderByRestartOpParams{
			TenantID: op.TenantID, RestartOpID: op.ID,
		}); herr == nil && curHolder.UnackedStopAttempt > 0 {
			hasUnackedStop = true
			return nil
		} else if herr != nil && !errors.Is(herr, pgx.ErrNoRows) {
			return herr
		}
		if cur.DesiredState != "running" {
			wantStop = true
			return nil
		}
		if cur.State == string(domain.StateRestarting) {
			if cur, err = q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
				TenantID: cur.TenantID, ID: cur.ID, State: string(domain.StateRunning),
			}); err != nil {
				return err
			}
		}
		if _, err := q.FinishOperation(ctx, sqlc.FinishOperationParams{
			TenantID: op.TenantID, ID: op.ID, Status: OpStatusFailed,
			ErrorCode:    ReasonCapabilityRestartDeferred,
			ErrorMessage: errMsg,
		}); err != nil {
			return err
		}
		if err := q.ClearInstanceCapabilityPlatformRestarted(ctx, sqlc.ClearInstanceCapabilityPlatformRestartedParams{
			TenantID: cur.TenantID, ID: cur.ID,
		}); err != nil {
			return err
		}
		if _, err := q.MarkInstanceCapabilityRestartRequired(ctx, sqlc.MarkInstanceCapabilityRestartRequiredParams{
			TenantID: cur.TenantID, ID: cur.ID,
		}); err != nil {
			return err
		}
		if err := EmitInstanceWarning(ctx, q, cur, map[string]any{
			"code":    WarningCapabilityRestartRequired,
			"message": CapabilityRestartRequiredMessage,
		}); err != nil {
			return err
		}
		if err := c.notifyInstanceOwner(ctx, q, cur, "capability_restart_required", "instance.capability_restart_required",
			map[string]any{"Instance": cur.Name}, map[string]any{"instance_id": cur.ID}); err != nil {
			return err
		}
		if staleRunOp {
			return q.DeleteCapabilityDrainHolder(ctx, sqlc.DeleteCapabilityDrainHolderParams{
				TenantID: cur.TenantID, Holder: holderRow.Holder,
			})
		}
		return q.DeferCapabilityRestartDrainHolder(ctx, sqlc.DeferCapabilityRestartDrainHolderParams{
			TenantID: cur.TenantID, Holder: holderRow.Holder,
		})
	}); err != nil {
		return autoRestartVerifyDeferred, next{}, fmt.Errorf("defer auto capability restart %s: %w", op.ID, err)
	}
	if hasUnackedStop {
		return autoRestartVerifyRetry, waitFor(c.o.PollInterval), nil
	}
	if wantStop {
		return autoRestartVerifyNone, next{}, nil
	}
	c.clearConfig(op.ID)
	c.forgetStartupPause(op.ID)
	if !alreadyFinished && !staleRunOp {
		_ = c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, holderRow.RunOpID, holderRow.Holder, "")
	}
	return autoRestartVerifyDeferred, finished, nil
}

func (c *Controller) drainRuntime(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) {
	if runtimeKnownInactive(inst.ActualState) {
		c.o.Logger.InfoContext(ctx, "skip drain: the runtime is not running", "instance_id", inst.ID, "operation_id", op.ID,
			"actual_state", inst.ActualState)
		return
	}
	dctx, cancel := context.WithTimeout(ctx, drainCallTimeout)
	res, err := c.agent(inst).Drain(dctx)
	cancel()
	switch {
	case err != nil:
		c.o.Logger.WarnContext(ctx, "drain runtime before stop", "instance_id", inst.ID, "operation_id", op.ID, "error", err)
	case !res.Settled:
		c.o.Logger.WarnContext(ctx, "runtime did not settle before stop", "instance_id", inst.ID, "operation_id", op.ID,
			"running_effects", res.RunningEffects, "effects_due", res.EffectsDue)
	default:
		c.o.Logger.InfoContext(ctx, "runtime drained", "instance_id", inst.ID, "operation_id", op.ID,
			"runtime_running", res.RuntimeRunning)
	}
}

// 停机前不可达可保留标记继续停机；启动时必须在配置 T3 前清理成功，防旧会话被复用。
func (c *Controller) revokePendingSessions(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, nextPhase string) (next, error) {
	rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	revoked, err := c.agent(inst).RevokeSessions(rctx)
	cancel()
	if err == nil {
		cleared := false
		if err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
			n, err := q.ClearInstanceSessionRevokePending(ctx, sqlc.ClearInstanceSessionRevokePendingParams{
				TenantID: inst.TenantID, ID: inst.ID, SessionRevokeVersion: inst.SessionRevokeVersion,
			})
			if err != nil {
				return err
			}
			if n == 0 {
				return nil
			}
			cleared = true
			_, err = q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{
				TenantID: op.TenantID, ID: op.ID, Phase: nextPhase,
			})
			return err
		}); err != nil {
			return next{}, fmt.Errorf("complete session revocation for %s: %w", inst.ID, err)
		}
		if !cleared {
			// 远端调用期间版本已推进，保留新版并重跑。
			return proceed, nil
		}
		c.o.Logger.InfoContext(ctx, "runtime sessions revoked", "instance_id", inst.ID, "count", revoked)
		return proceed, nil
	}

	if nextPhase == phaseConfigure {
		if timeNow().Sub(op.PhaseStartedAt.Time) > c.o.ReadyTimeout {
			return c.fail(ctx, op, inst, ReasonSessionRevokeFailed, "the runtime sessions could not be revoked before startup")
		}
		c.o.Logger.DebugContext(ctx, "runtime agent not reachable for session revocation", "instance_id", inst.ID, "error", err)
		return waitFor(c.startupPollInterval(op)), nil
	}

	if errors.Is(err, tunnel.ErrNodeOffline) || runtimeKnownInactive(inst.ActualState) {
		c.o.Logger.InfoContext(ctx, "skip pre-stop session revocation retry: runtime tunnel offline; pending marker retained for next startup",
			"instance_id", inst.ID, "actual_state", inst.ActualState, "error", err)
		return c.setPhase(ctx, op, phaseStopWithPendingRevoke, 0)
	}
	attempt := op.PhaseAttempts + 1
	c.o.Logger.WarnContext(ctx, "revoke runtime sessions before stop", "instance_id", inst.ID, "attempt", attempt, "error", err)
	if int(attempt) >= c.o.MaxAttempts {
		c.o.Logger.ErrorContext(ctx, "runtime sessions remain pending revocation after stop", "instance_id", inst.ID)
		return c.setPhase(ctx, op, phaseStopWithPendingRevoke, 0)
	}
	if _, setErr := c.setPhase(ctx, op, phaseRevokeBeforeStop, attempt); setErr != nil {
		return next{}, setErr
	}
	return waitFor(min(time.Duration(1<<min(attempt, 6))*time.Second, time.Minute)), nil
}

func (c *Controller) configure(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	// 标记可能在 ensure 与 configure 之间由授权事务写入，配置 T3 前必须再次检查。
	if inst.SessionRevokeVersion > 0 {
		return c.setPhase(ctx, op, phaseRevokeBeforeConfigure, 0)
	}
	opts, ready, err := c.configOptions(ctx, inst)
	if err != nil || !ready {
		if timeNow().Sub(op.PhaseStartedAt.Time) > c.o.ReadyTimeout {
			msg := "the runtime agent did not answer in time"
			if err == nil {
				msg = "model credential substitution did not become ready in time"
			}
			return c.fail(ctx, op, inst, ReasonRuntimeNotReady, msg)
		}
		c.o.Logger.DebugContext(ctx, "runtime agent not ready for configuration", "instance_id", inst.ID, "error", err)
		return waitFor(c.startupPollInterval(op)), nil
	}
	if !inst.NodeID.Valid && inst.TunnelCertSerial != "" {
		if ts, ok := c.egress.(TunnelInstanceEgressSyncer); ok {
			ectx, ecancel := context.WithTimeout(ctx, 3*time.Second)
			if serr := ts.SyncTunnelInstanceEgressNow(ectx, inst.TenantID, inst.ProjectID, inst.ID, timeNow()); serr != nil {
				c.o.Logger.DebugContext(ctx, "pre-configure tunnel egress sync skipped; background sync remains queued",
					"instance_id", inst.ID, "error", serr)
			}
			ecancel()
		}
	}
	cfg, err := c.configFor(ctx, op.ID, inst, opts)
	if err != nil {
		return c.fail(ctx, op, inst, ReasonRuntimeNotReady, "could not build the instance configuration")
	}
	cfg.AllowWarm = op.Type == OpWake &&
		!inst.ModelRestartRequiredAt.Valid &&
		!inst.CapabilityRestartRequiredAt.Valid &&
		c.wakeKindFor(ctx, inst) == string(domain.SandboxWakeWarm)
	cctx, cancel := context.WithTimeout(ctx, runtimeConfigureTimeout)
	defer cancel()
	res, err := c.agent(inst).PutConfigWithResult(cctx, cfg)
	if auditErr := c.auditRemovedCapabilities(ctx, inst, res.Removed); auditErr != nil {
		return next{}, errors.Join(err, auditErr)
	}
	if err != nil {
		if errors.Is(err, runtimeagent.ErrStaleConfiguration) {
			c.clearConfig(op.ID)
			return waitFor(c.o.PollInterval), nil
		}
		if timeNow().Sub(op.PhaseStartedAt.Time) > c.o.ReadyTimeout {
			return c.fail(ctx, op, inst, ReasonRuntimeNotReady, "the runtime agent did not accept the configuration in time")
		}
		c.o.Logger.DebugContext(ctx, "runtime agent not reachable yet", "instance_id", inst.ID, "error", err)
		return waitFor(c.startupPollInterval(op)), nil
	}
	c.reportACPAgents(ctx, inst, res.ACPAgents)
	c.reportAgentPackages(ctx, inst, cfg.AgentPackageSkips, res.AgentPackages)
	deliveredDirect := directSecretMCPEnvKeys(cfg.Capabilities)
	skippedGateway := []string{}
	var capsRev int64
	if cfg.Capabilities != nil {
		skippedGateway = sortedUniqueStrings(cfg.Capabilities.SkippedGatewayMCPs)
		capsRev = cfg.Capabilities.Revision
	}
	if err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := q.SetInstanceDeliveredDirectMCPEnvKeys(ctx, sqlc.SetInstanceDeliveredDirectMCPEnvKeysParams{
			TenantID:                     cur.TenantID,
			ID:                           cur.ID,
			RunOpID:                      pgtype.Text{String: op.ID, Valid: op.ID != ""},
			DeliveredDirectMcpEnvKeys:    deliveredDirect,
			McpGatewayUnsupportedServers: skippedGateway,
			Revision:                     capsRev,
		}); err != nil {
			return err
		}
		if capsRev > cur.CapabilitySyncRevision && len(skippedGateway) > 0 && !slices.Equal(skippedGateway, cur.McpGatewayUnsupportedServers) {
			return c.emitMCPGatewayUnsupportedTx(ctx, q, cur, skippedGateway)
		}
		return nil
	}); err != nil {
		return next{}, fmt.Errorf("record delivered direct MCP state for %s: %w", inst.ID, err)
	}
	next, err := c.setPhase(ctx, op, phaseAwaitReady, 0)
	if err == nil {
		c.clearConfig(op.ID)
	}
	return next, err
}

func (c *Controller) configOptions(ctx context.Context, inst sqlc.AgentInstance) (ConfigOptions, bool, error) {
	sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	st, err := c.agent(inst).Status(sctx)
	if err != nil {
		return ConfigOptions{}, false, err
	}
	isolation := c.capabilitiesFor(ctx, inst).UserIsolation
	switch st.CredentialProxy {
	case runtimeagent.CredentialProxyReady:
		return ConfigOptions{Substitute: true, UserIsolation: isolation, ModelGateway: st.ModelGateway, MCPGateway: st.MCPGateway, ManagedPolicy: st.ManagedPolicy, Undrain: st.Undrain, DrainRunID: st.DrainRunID}, true, nil
	case runtimeagent.CredentialProxyPending:
		return ConfigOptions{}, false, nil
	}
	return ConfigOptions{UserIsolation: isolation, ManagedPolicy: st.ManagedPolicy, Undrain: st.Undrain, DrainRunID: st.DrainRunID}, true, nil
}

func (c *Controller) awaitReady(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	st, err := c.agent(inst).Status(sctx)
	if err == nil && st.Ready {
		return c.running(ctx, op, inst)
	}
	if timeNow().Sub(op.PhaseStartedAt.Time) > c.o.ReadyTimeout {
		return c.fail(ctx, op, inst, ReasonRuntimeNotReady, "the runtime did not become ready in time")
	}
	return waitFor(c.startupPollInterval(op)), nil
}

func (c *Controller) running(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	wakeKind := ""
	if op.Type == OpWake && inst.TargetID.Valid {
		wakeKind = c.wakeKindFor(ctx, inst)
	}
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
			return err
		}
		// 同事务写 running 与 confirming 标记，避免发出携带旧环境 ID 的中间事件。
		cur, err := c.startEnvironmentRun(ctx, q, tx, inst.TenantID, inst.ID, op.ID)
		if err != nil {
			return err
		}
		status, code, msg, err := snapshotOutcome(ctx, q, op)
		if err != nil {
			return err
		}
		if _, err := q.FinishOperation(ctx, sqlc.FinishOperationParams{
			TenantID: op.TenantID, ID: op.ID, Status: status, ErrorCode: code, ErrorMessage: msg,
		}); err != nil {
			return err
		}
		if err := clearRebuildWarningOnSuccess(ctx, q, op, inst, status); err != nil {
			return err
		}
		if wakeKind != "" && status == OpStatusSucceeded {
			if err := q.RecordWakeSample(ctx, sqlc.RecordWakeSampleParams{
				TenantID: op.TenantID, ID: op.ID, TargetID: inst.TargetID.String, WakeKind: wakeKind,
			}); err != nil {
				return err
			}
		}
		if err := q.ClearInstanceModelRestartRequired(ctx, sqlc.ClearInstanceModelRestartRequiredParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
			return err
		}
		if err := q.ClearInstanceCapabilityRestartRequired(ctx, sqlc.ClearInstanceCapabilityRestartRequiredParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
			return err
		}
		if op.Type == OpRestart && op.ActorType == "system" {
			if err := q.DeleteCapabilityDrainHoldersByRestartOp(ctx, sqlc.DeleteCapabilityDrainHoldersByRestartOpParams{
				TenantID: op.TenantID, RestartOpID: op.ID,
			}); err != nil {
				return err
			}
		}
		switch cur.DesiredState {
		case "stopped":
			_, _, err = Begin(ctx, q, tx, c.queue, cur, OpStop, domain.StateStopping, Actor{System: true}, "")
		case "hibernated":
			_, _, err = Begin(ctx, q, tx, c.queue, cur, OpHibernate, domain.StateHibernating, Actor{System: true}, "")
		}
		return err
	})
	if err != nil {
		return next{}, fmt.Errorf("instance %s running: %w", inst.ID, err)
	}
	c.o.Logger.InfoContext(ctx, "instance running", "instance_id", inst.ID, "operation_id", op.ID)
	return finished, nil
}

func clearRebuildWarningOnSuccess(ctx context.Context, q *sqlc.Queries, op sqlc.Operation, inst sqlc.AgentInstance, status string) error {
	if op.Type != OpRebuild || status != OpStatusSucceeded {
		return nil
	}
	return q.ClearInstanceRebuildWarning(ctx, sqlc.ClearInstanceRebuildWarningParams{TenantID: inst.TenantID, ID: inst.ID})
}

func (c *Controller) stopped(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	switch effectiveWithdrawReason(op, inst) {
	case WithdrawCancel:
		return c.cancelled(ctx, op, inst)
	case WithdrawUnschedulable:
		msg := op.WithdrawMessage
		if msg == "" {
			msg = provider.CodeUnschedulable
		}
		return c.failWith(ctx, op, inst, ReasonNoCapacity, msg, nil)
	case WithdrawUnschedulableSnapshot:
		msg := op.WithdrawMessage
		if msg == "" {
			msg = provider.CodeUnschedulable
		}
		op.Phase = phaseAwaitSnapshotEnsure
		return c.fail(ctx, op, inst, ReasonNoCapacity, msg)
	}
	if op.Type == OpRestart && inst.DesiredState == "running" {
		if op.ActorType == "system" {
			err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
				if err := q.DeleteCapabilityDrainHoldersByRestartOp(ctx, sqlc.DeleteCapabilityDrainHoldersByRestartOpParams{
					TenantID: op.TenantID, RestartOpID: op.ID,
				}); err != nil {
					return err
				}
				_, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{
					TenantID: op.TenantID, ID: op.ID, Phase: phaseEnsure, PhaseAttempts: 0,
				})
				return err
			})
			if err != nil {
				return next{}, fmt.Errorf("set phase %s of %s: %w", phaseEnsure, op.ID, err)
			}
			return proceed, nil
		}
		return c.setPhase(ctx, op, phaseEnsure, 0)
	}
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		var to domain.InstanceState
		switch op.Type {
		case OpStop:
			to = domain.StateStopped
		case OpHibernate:
			to = domain.StateHibernated
		case OpSnapshot, OpReclaim:
			to = snapshotResumeState(op, inst)
		case OpCreate, OpRetry, OpStart, OpWake, OpRestart, OpRebuild, OpRestore:
			switch inst.DesiredState {
			case "stopped":
				to = domain.StateStopped
			case "hibernated":
				to = domain.StateHibernated
			}
		}
		var cur sqlc.AgentInstance
		if to != "" {
			var err error
			if cur, err = q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
				TenantID: inst.TenantID, ID: inst.ID, State: string(to),
			}); err != nil {
				return err
			}
		}
		status, code, msg, err := snapshotOutcome(ctx, q, op)
		if err != nil {
			return err
		}
		if _, err := q.FinishOperation(ctx, sqlc.FinishOperationParams{
			TenantID: op.TenantID, ID: op.ID, Status: status, ErrorCode: code, ErrorMessage: msg,
		}); err != nil {
			return err
		}
		if err := clearRebuildWarningOnSuccess(ctx, q, op, inst, status); err != nil {
			return err
		}
		if op.Type == OpRestart && op.ActorType == "system" {
			if err := q.DeleteCapabilityDrainHoldersByRestartOp(ctx, sqlc.DeleteCapabilityDrainHoldersByRestartOpParams{
				TenantID: op.TenantID, RestartOpID: op.ID,
			}); err != nil {
				return err
			}
		}
		if op.Type == OpHibernate && cur.DesiredState == "stopped" {
			_, _, err := BeginStop(ctx, q, tx, c.queue, cur, Actor{System: true}, "")
			return err
		}
		return nil
	})
	if err != nil {
		return next{}, fmt.Errorf("instance %s stopped: %w", inst.ID, err)
	}
	c.o.Logger.InfoContext(ctx, "instance compute released", "instance_id", inst.ID, "operation_id", op.ID, "type", op.Type)
	return finished, nil
}

func (c *Controller) purged(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		if err := q.DeleteCapabilityDrainHoldersByInstance(ctx, sqlc.DeleteCapabilityDrainHoldersByInstanceParams{
			TenantID: inst.TenantID, InstanceID: inst.ID,
		}); err != nil {
			return err
		}
		if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
			TenantID: inst.TenantID, ID: inst.ID, State: string(domain.StatePurged),
		}); err != nil {
			return err
		}
		_, err := q.FinishOperation(ctx, sqlc.FinishOperationParams{TenantID: op.TenantID, ID: op.ID, Status: OpStatusSucceeded})
		return err
	})
	if err != nil {
		return next{}, fmt.Errorf("instance %s purged: %w", inst.ID, err)
	}
	c.o.Logger.InfoContext(ctx, "instance purged", "instance_id", inst.ID, "operation_id", op.ID)
	return finished, nil
}

func (c *Controller) fail(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, code, msg string) (next, error) {
	if (op.Type == OpSnapshot || op.Type == OpReclaim) && snapshotCapturePhase(op.Phase) {
		return c.snapshotFailed(ctx, op, inst, code+": "+msg)
	}
	if op.Type == OpRebuild && snapshotCapturePhase(op.Phase) {
		return c.rebuildCaptureFailed(ctx, op, inst, code, msg)
	}
	return c.failWith(ctx, op, inst, code, msg, nil)
}

func autoRestartPassedStop(phase string) bool {
	switch phase {
	case phaseEnsure, phaseAwaitEnsure, phaseRevokeBeforeConfigure, phaseConfigure, phaseAwaitReady:
		return true
	default:
		return false
	}
}

func (c *Controller) failWith(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, code, msg string,
	extra func(q *sqlc.Queries) error,
) (next, error) {
	c.clearConfig(op.ID)
	c.forgetStartupPause(op.ID)
	var deferredHolders []sqlc.DeferCapabilityRestartDrainHoldersByRestartOpRow
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		deferredHolders = nil
		cur, instErr := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if instErr != nil && !errors.Is(instErr, pgx.ErrNoRows) {
			return instErr
		}
		if op.SnapshotID.Valid {
			if err := q.FailSnapshot(ctx, sqlc.FailSnapshotParams{TenantID: op.TenantID, ID: op.SnapshotID.String, Error: msg}); err != nil {
				return err
			}
		}
		if instErr == nil && domain.CanTransition(domain.InstanceState(cur.State), domain.StateFailed) {
			if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
				TenantID: inst.TenantID, ID: inst.ID, State: string(domain.StateFailed), StatusReason: code, StatusMessage: msg,
			}); err != nil {
				return err
			}
		}
		if _, err := q.FinishOperation(ctx, sqlc.FinishOperationParams{
			TenantID: op.TenantID, ID: op.ID, Status: OpStatusFailed, ErrorCode: code, ErrorMessage: msg,
		}); err != nil {
			return err
		}
		if op.Type == OpRestart && op.ActorType == "system" {
			if errors.Is(instErr, pgx.ErrNoRows) || autoRestartPassedStop(op.Phase) {
				if err := q.DeleteCapabilityDrainHoldersByRestartOp(ctx, sqlc.DeleteCapabilityDrainHoldersByRestartOpParams{
					TenantID: op.TenantID, RestartOpID: op.ID,
				}); err != nil {
					return err
				}
			} else {
				// 停止未确认时原 T3 可能仍在排空：不删 holder，转待释放并同事务入队补偿。
				rows, err := q.DeferCapabilityRestartDrainHoldersByRestartOp(ctx, sqlc.DeferCapabilityRestartDrainHoldersByRestartOpParams{
					TenantID: op.TenantID, RestartOpID: op.ID,
				})
				if err != nil {
					return err
				}
				deferredHolders = rows
				if c.queue != nil {
					for _, h := range rows {
						if err := c.queue.EnqueueCapabilityDrainReleaseTx(ctx, tx, CapabilityDrainReleaseArgs{
							TenantID:   op.TenantID,
							InstanceID: inst.ID,
							RunOpID:    h.RunOpID,
							Holder:     h.Holder,
						}); err != nil {
							return err
						}
					}
				}
			}
		}
		if extra != nil {
			return extra(q)
		}
		return nil
	})
	if err != nil {
		return next{}, fmt.Errorf("fail operation %s: %w", op.ID, err)
	}
	for _, h := range deferredHolders {
		if rerr := c.reconcileCapabilityDrainRelease(context.WithoutCancel(ctx), CapabilityDrainReleaseArgs{
			TenantID:   op.TenantID,
			InstanceID: inst.ID,
			RunOpID:    h.RunOpID,
			Holder:     h.Holder,
		}); rerr != nil {
			c.o.Logger.WarnContext(ctx, "immediate release of capability drain holder after failed auto-restart",
				"instance_id", inst.ID, "operation_id", op.ID, "error", rerr)
		}
	}
	c.o.Logger.WarnContext(ctx, "instance operation failed", "instance_id", inst.ID, "operation_id", op.ID,
		"type", op.Type, "reason", code, "message", msg)
	return finished, nil
}

func (c *Controller) finishOp(ctx context.Context, op sqlc.Operation, status, code, msg string) (next, error) {
	c.clearConfig(op.ID)
	c.forgetStartupPause(op.ID)
	err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		if op.Type == OpRestart && op.ActorType == "system" {
			if err := q.DeleteCapabilityDrainHoldersByRestartOp(ctx, sqlc.DeleteCapabilityDrainHoldersByRestartOpParams{
				TenantID: op.TenantID, RestartOpID: op.ID,
			}); err != nil {
				return err
			}
		}
		_, err := q.FinishOperation(ctx, sqlc.FinishOperationParams{
			TenantID: op.TenantID, ID: op.ID, Status: status, ErrorCode: code, ErrorMessage: msg,
		})
		return err
	})
	if err != nil {
		return next{}, fmt.Errorf("finish operation %s: %w", op.ID, err)
	}
	return finished, nil
}

func (c *Controller) Purge(ctx context.Context, tenantID, instanceID string) error {
	busy := false
	err := c.tx(ctx, tenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: instanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if inst.State != string(domain.StateDeletePending) && inst.State != string(domain.StateDeleting) {
			return nil
		}
		if inst.State == string(domain.StateDeletePending) && inst.DeleteAfter.Valid && inst.DeleteAfter.Time.After(timeNow()) {
			return nil
		}
		if inst.State == string(domain.StateDeleting) {
			if _, aerr := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: tenantID, InstanceID: instanceID}); aerr == nil {
				busy = true
				return nil
			} else if !errors.Is(aerr, pgx.ErrNoRows) {
				return aerr
			}
		}
		op, _, err := Begin(ctx, q, tx, c.queue, inst, OpPurge, domain.StateDeleting, Actor{System: true}, "")
		if errors.Is(err, domain.ErrOperationInProgress) {
			busy = true
			return nil
		}
		if err != nil {
			return err
		}
		return c.o.Audit.Record(ctx, q, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "purgeInstance",
			ResourceType: "instance", ResourceID: instanceID, Params: map[string]any{"operation_id": op.ID},
		})
	})
	if err != nil {
		return fmt.Errorf("purge %s: %w", instanceID, err)
	}
	if busy {
		return river.JobSnooze(10 * time.Second)
	}
	return nil
}

func text(s string) pgtype.Text { return pgtype.Text{String: s, Valid: s != ""} }

func timePtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	return &t.Time
}

func (c *Controller) Activity(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.Activity, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return c.agent(inst).Activity(ctx)
}

func (c *Controller) SendControl(ctx context.Context, nodeID string, msg *tunnelv1.ControlMessage) error {
	return c.o.Nodes.Send(ctx, nodeID, msg)
}

func (c *Controller) SetCapabilitySource(s CapabilitySource) { c.caps = s }

func (c *Controller) SetModelSource(s ModelSource) { c.models = s }

func (c *Controller) SetNotifier(n *notify.Notifier) { c.notifier = n }

func (c *Controller) syncCapabilities(ctx context.Context, tenantID, instanceID string) error {
	if c.caps == nil {
		return nil
	}
	if instanceID == "" {
		return c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: tenantID, Platform: tenantID == ""}, func(q *sqlc.Queries, tx pgx.Tx) error {
			rows, err := q.ListCapabilitySyncInstances(ctx, pgtype.Text{String: tenantID, Valid: tenantID != ""})
			if err != nil {
				return fmt.Errorf("list instances to reconcile: %w", err)
			}
			for _, inst := range rows {
				if err := c.queue.EnqueueCapabilitySync(ctx, tx, inst.TenantID, inst.ID); err != nil {
					return err
				}
			}
			if c.queue != nil {
				holders, err := q.ListPendingCapabilityDrainHoldersScope(ctx, sqlc.ListPendingCapabilityDrainHoldersScopeParams{
					TenantID:    pgtype.Text{String: tenantID, Valid: tenantID != ""},
					StaleBefore: pgtype.Timestamptz{Time: timeNow().Add(-staleCapabilityDrainHolderAge), Valid: true},
				})
				if err != nil {
					return fmt.Errorf("list pending drain holders to reconcile: %w", err)
				}
				for _, h := range holders {
					if err := c.queue.EnqueueCapabilityDrainReleaseTx(ctx, tx, CapabilityDrainReleaseArgs{
						TenantID:    h.TenantID,
						InstanceID:  h.InstanceID,
						RunOpID:     h.RunOpID,
						Holder:      h.Holder,
						RestartOpID: h.RestartOpID,
					}); err != nil {
						return err
					}
				}
			}
			return nil
		})
	}
	var failures []error
	// 先于能力推送清扫滞留 holder，防推送持续失败遗留关闭门闸。
	if relErr := c.reconcilePendingCapabilityDrainHolders(ctx, tenantID, instanceID); relErr != nil {
		failures = append(failures, fmt.Errorf("reconcile drain holders for %s: %w", instanceID, relErr))
	}
	var rows []sqlc.AgentInstance
	err := c.o.Store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var err error
		rows, err = q.ListRunningInstancesForSync(ctx, sqlc.ListRunningInstancesForSyncParams{
			TenantID: tenantID, ID: pgtype.Text{String: instanceID, Valid: instanceID != ""},
		})
		return err
	})
	if err != nil {
		return errors.Join(append(failures, fmt.Errorf("list instances to sync: %w", err))...)
	}
	for _, inst := range rows {
		if ctx.Err() != nil {
			return errors.Join(append(failures, ctx.Err())...)
		}
		if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
			continue
		}
		opts, ready, err := c.configOptions(ctx, inst)
		if err != nil {
			failures = append(failures, fmt.Errorf("runtime status for %s: %w", inst.ID, err))
			continue
		}
		if !ready {
			continue
		}
		caps, err := c.caps(ctx, inst, opts)
		if err != nil {
			failures = append(failures, fmt.Errorf("build capabilities for %s: %w", inst.ID, err))
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, runtimeConfigureTimeout)
		res, err := c.agent(inst).PutCapabilities(cctx, *caps)
		cancel()
		if errors.Is(err, runtimeagent.ErrStaleCapabilities) {
			c.o.Logger.InfoContext(ctx, "skipped stale capability sync", "instance_id", inst.ID, "revision", caps.Revision)
			continue
		}
		if auditErr := c.auditRemovedCapabilities(ctx, inst, res.Removed); auditErr != nil {
			failures = append(failures, auditErr)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("push capabilities to %s: %w", inst.ID, err))
			continue
		}
		skippedGateway := sortedUniqueStrings(caps.SkippedGatewayMCPs)
		curDirectKeys := directSecretMCPEnvKeys(caps)
		restarted, applied, err := c.applyCapabilitySyncResult(ctx, inst, caps.Revision, skippedGateway, curDirectKeys, opts, res.RestartRequired)
		if err != nil {
			failures = append(failures, fmt.Errorf("apply capability sync state for %s: %w", inst.ID, err))
		}
		c.o.Logger.InfoContext(ctx, "capabilities pushed", "instance_id", inst.ID, "revision", caps.Revision,
			"applied", applied, "restarted", restarted, "skipped_gateway_mcps", len(skippedGateway), "warnings", len(res.Warnings))
		if restarted {
			continue
		}
		if err := c.pushModelsWithOptions(ctx, inst, opts); err != nil {
			failures = append(failures, fmt.Errorf("push models to %s: %w", inst.ID, err))
		}
	}
	return errors.Join(failures...)
}

// 实例行锁内校验轮次与 revision 单调性，空集合亦推进 revision 防旧响应回写。
func (c *Controller) applyCapabilitySyncResult(
	ctx context.Context,
	inst sqlc.AgentInstance,
	revision int64,
	skippedGateway, curDirectKeys []string,
	opts ConfigOptions,
	runtimeRestartRequired bool,
) (restarted, applied bool, err error) {
	preTracked := directMCPDeliveryTracked(inst)
	preNeedRestart := runtimeRestartRequired || hasStaleDirectMCP(preTracked, inst.DeliveredDirectMcpEnvKeys, curDirectKeys, !opts.MCPGateway)
	if revision == 0 && !preNeedRestart && !inst.CapabilityRestartRequiredAt.Valid && len(skippedGateway) == 0 && len(inst.McpGatewayUnsupportedServers) == 0 {
		return false, true, nil
	}
	drainRunID := effectiveDrainRunID(inst, opts)
	stopFenced := c.providerStopGenerationFenced(ctx, inst)
	allowAutoRestart := c.queue != nil && !inst.Pinned && opts.Undrain && stopFenced &&
		drainRunID != "" &&
		domain.ModelPlatformRestartAllowed(timePtr(inst.CapabilityPlatformRestartedAt), timeNow())
	inUse := true
	drained := false
	holder := ""
	var drainReleaseErr error
	if preNeedRestart && allowAutoRestart {
		holder = "cap:" + drainRunID + ":" + ids.New(ids.Operation)
		inUse, drained, drainReleaseErr = c.conditionalDrainForCapabilityRestart(ctx, inst, drainRunID, holder)
	}
	var pendingOpID string
	var txApplied bool
	err = c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		pendingOpID = ""
		txApplied = false
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if cur.State != string(domain.StateRunning) {
			return nil
		}
		if !sameCapabilityRunRound(cur, inst) {
			return nil
		}
		if revision > 0 {
			if revision <= cur.CapabilitySyncRevision {
				return nil
			}
			prevSkipped := cur.McpGatewayUnsupportedServers
			updated, err := q.AdvanceInstanceCapabilitySync(ctx, sqlc.AdvanceInstanceCapabilitySyncParams{
				TenantID:                     cur.TenantID,
				ID:                           cur.ID,
				McpGatewayUnsupportedServers: skippedGateway,
				Revision:                     revision,
			})
			if err != nil {
				return err
			}
			if updated == 0 {
				return nil
			}
			if len(skippedGateway) > 0 && !slices.Equal(skippedGateway, prevSkipped) {
				if err := c.emitMCPGatewayUnsupportedTx(ctx, q, cur, skippedGateway); err != nil {
					return err
				}
			}
		}
		txApplied = true

		tracked := directMCPDeliveryTracked(cur)
		needRestart := runtimeRestartRequired || hasStaleDirectMCP(tracked, cur.DeliveredDirectMcpEnvKeys, curDirectKeys, !opts.MCPGateway)
		if !needRestart {
			if !cur.CapabilityRestartRequiredAt.Valid {
				return nil
			}
			return q.ClearInstanceCapabilityRestartRequired(ctx, sqlc.ClearInstanceCapabilityRestartRequiredParams{TenantID: cur.TenantID, ID: cur.ID})
		}
		marked, err := q.MarkInstanceCapabilityRestartRequired(ctx, sqlc.MarkInstanceCapabilityRestartRequiredParams{TenantID: cur.TenantID, ID: cur.ID})
		if err != nil {
			return err
		}
		if c.queue != nil && allowAutoRestart && !inUse && !cur.Pinned && domain.ModelPlatformRestartAllowed(timePtr(cur.CapabilityPlatformRestartedAt), timeNow()) {
			canClaimHolder := holder == ""
			if holder != "" {
				var checkErr error
				canClaimHolder, checkErr = q.HasUnclaimedCapabilityDrainHolder(ctx, sqlc.HasUnclaimedCapabilityDrainHolderParams{
					TenantID: cur.TenantID,
					Holder:   holder,
				})
				if checkErr != nil {
					return checkErr
				}
				if !canClaimHolder {
					c.o.Logger.InfoContext(ctx, "defer capability auto-restart: drain holder was already claimed for release",
						"instance_id", cur.ID, "tenant_id", cur.TenantID)
				}
			}
			if canClaimHolder {
				var (
					op    sqlc.Operation
					opErr error
				)
				if holder != "" {
					op, _, opErr = BeginCapabilityAutoRestart(ctx, q, tx, c.queue, cur, Actor{System: true})
				} else {
					op, _, opErr = Begin(ctx, q, tx, c.queue, cur, OpRestart, domain.StateRestarting, Actor{System: true}, "")
				}
				if opErr == nil {
					if holder != "" {
						// 与 OpRestart 同事务移交 holder，与释放任务互斥。
						claimed, err := q.ClaimCapabilityDrainHolderForRestart(ctx, sqlc.ClaimCapabilityDrainHolderForRestartParams{
							TenantID:    cur.TenantID,
							Holder:      holder,
							RestartOpID: op.ID,
						})
						if err != nil {
							return err
						}
						if claimed != 1 {
							return fmt.Errorf("claim capability drain holder %s for restart %s: lost ownership", holder, op.ID)
						}
					}
					if err := q.RecordInstanceCapabilityPlatformRestart(ctx, sqlc.RecordInstanceCapabilityPlatformRestartParams{TenantID: cur.TenantID, ID: cur.ID}); err != nil {
						return err
					}
					if c.o.Audit != nil {
						if err := c.o.Audit.Record(ctx, q, audit.Entry{
							TenantID: cur.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle",
							Action: "restartInstanceForCapabilityChange", ResourceType: "instance", ResourceID: cur.ID,
							Params: map[string]any{"operation_id": op.ID, "reason": "capability_restart_required"},
						}); err != nil {
							return err
						}
					}
					c.o.Logger.InfoContext(ctx, "auto-restarting idle instance to apply capability credential changes",
						"instance_id", cur.ID, "tenant_id", cur.TenantID, "operation_id", op.ID)
					pendingOpID = op.ID
					return nil
				}
				if !errors.Is(opErr, domain.ErrOperationInProgress) && !errors.Is(opErr, domain.ErrInvalidState) {
					return opErr
				}
			}
		}
		if marked == 0 {
			return nil
		}
		if err := EmitInstanceWarning(ctx, q, cur, map[string]any{
			"code":    WarningCapabilityRestartRequired,
			"message": CapabilityRestartRequiredMessage,
		}); err != nil {
			return err
		}
		return c.notifyInstanceOwner(ctx, q, cur, "capability_restart_required", "instance.capability_restart_required",
			map[string]any{"Instance": cur.Name}, map[string]any{"instance_id": cur.ID})
	})
	if err == nil {
		applied = txApplied
		restarted = pendingOpID != ""
	}
	if drained && !restarted {
		if pendingOpID == "" {
			if rerr := c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, drainRunID, holder, ""); err == nil && rerr != nil {
				err = rerr
			}
		} else {
			// Commit 结果不确定时先锁实例行等原事务落盘再查操作，确认回滚才释放门闸。
			persisted, known := c.checkRestartOperationPersisted(context.WithoutCancel(ctx), inst.TenantID, inst.ID, pendingOpID)
			if persisted {
				applied = true
				restarted = true
				err = nil
			} else if known || isConfirmedPostgresRollback(err) {
				_ = c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, drainRunID, holder, "")
			} else {
				c.o.Logger.WarnContext(ctx, "capability auto-restart commit outcome unknown; scheduling durable holder reconciliation",
					"instance_id", inst.ID, "operation_id", pendingOpID, "error", err)
				_ = c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, drainRunID, holder, pendingOpID)
			}
		}
	}
	if err == nil && drainReleaseErr != nil {
		err = drainReleaseErr
	}
	return restarted, applied, err
}

// 远大于 drainCallTimeout，防清扫误释放仍在推进中的预写 holder。
const staleCapabilityDrainHolderAge = drainCallTimeout + 2*time.Minute

// 先预写 holder 再关闸复核活跃度，异常或忙碌立即释放本 holder。
func (c *Controller) conditionalDrainForCapabilityRestart(ctx context.Context, inst sqlc.AgentInstance, runOpID, holder string) (inUse, drained bool, releaseErr error) {
	if a, aerr := c.Activity(ctx, inst); ActivityInUse(a, aerr) {
		return true, false, nil
	}
	if runOpID == "" {
		return true, false, nil
	}
	if err := c.persistCapabilityDrainHolder(ctx, inst, runOpID, holder); err != nil {
		c.o.Logger.WarnContext(ctx, "defer capability auto-restart: persist drain holder failed", "instance_id", inst.ID, "error", err)
		return true, false, nil
	}
	dctx, cancel := context.WithTimeout(ctx, drainCallTimeout)
	res, derr := c.agent(inst).DrainFor(dctx, holder, runOpID)
	cancel()
	if errors.Is(derr, runtimeagent.ErrStaleRunOp) {
		c.o.Logger.InfoContext(ctx, "defer capability auto-restart: runtime run_op_id changed before drain",
			"instance_id", inst.ID, "run_op_id", runOpID)
		if delErr := c.deleteCapabilityDrainHolder(context.WithoutCancel(ctx), inst.TenantID, holder); delErr != nil {
			return true, false, c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, runOpID, holder, "")
		}
		return true, false, nil
	}
	if derr != nil || !res.RuntimeRunning || !res.Settled {
		c.o.Logger.WarnContext(ctx, "defer capability auto-restart: conditional drain did not settle",
			"instance_id", inst.ID, "error", derr, "runtime_running", res.RuntimeRunning, "settled", res.Settled, "running_effects", res.RunningEffects, "effects_due", res.EffectsDue)
		return true, false, c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, runOpID, holder, "")
	}
	if a, aerr := c.Activity(ctx, inst); ActivityInUse(a, aerr) {
		c.o.Logger.InfoContext(ctx, "defer capability auto-restart: runtime became active before drain gate closed",
			"instance_id", inst.ID, "activity_error", aerr, "active_runs", a.ActiveRuns, "pending_approval", a.PendingApprovalSince != nil)
		return true, false, c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, runOpID, holder, "")
	}
	return false, true, nil
}

func (c *Controller) persistCapabilityDrainHolder(ctx context.Context, inst sqlc.AgentInstance, runOpID, holder string) error {
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return c.tx(pctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		return q.InsertCapabilityDrainHolder(pctx, sqlc.InsertCapabilityDrainHolderParams{
			Holder:     holder,
			TenantID:   inst.TenantID,
			InstanceID: inst.ID,
			RunOpID:    runOpID,
		})
	})
}

func (c *Controller) markCapabilityDrainHolderReleasing(ctx context.Context, inst sqlc.AgentInstance, runOpID, holder, restartOpID, releaseToken string) (bool, error) {
	mctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var n int64
	err := c.tx(mctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		var qerr error
		n, qerr = q.MarkCapabilityDrainHolderReleasing(mctx, sqlc.MarkCapabilityDrainHolderReleasingParams{
			Holder:       holder,
			TenantID:     inst.TenantID,
			InstanceID:   inst.ID,
			RunOpID:      runOpID,
			RestartOpID:  restartOpID,
			ReleaseToken: releaseToken,
		})
		return qerr
	})
	return n > 0, err
}

func (c *Controller) deleteCapabilityDrainHolder(ctx context.Context, tenantID, holder string) error {
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := c.tx(dctx, tenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		return q.DeleteCapabilityDrainHolder(dctx, sqlc.DeleteCapabilityDrainHolderParams{
			TenantID: tenantID,
			Holder:   holder,
		})
	}); err != nil {
		c.o.Logger.WarnContext(ctx, "delete capability drain holder record", "tenant_id", tenantID, "error", err)
		return err
	}
	return nil
}

func (c *Controller) deleteCapabilityDrainHolderIfToken(ctx context.Context, tenantID, holder, releaseToken string) error {
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := c.tx(dctx, tenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		return q.DeleteCapabilityDrainHolderIfToken(dctx, sqlc.DeleteCapabilityDrainHolderIfTokenParams{
			TenantID:     tenantID,
			Holder:       holder,
			ReleaseToken: releaseToken,
		})
	}); err != nil {
		c.o.Logger.WarnContext(ctx, "delete capability drain holder record by release token", "tenant_id", tenantID, "error", err)
		return err
	}
	return nil
}

// 持 LockInstance 串行等待在途 COMMIT 后再查操作；锁超时或库异常返回 known=false，防误判已回滚。
func (c *Controller) checkRestartOperationPersisted(ctx context.Context, tenantID, instanceID, opID string) (persisted, known bool) {
	qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := c.o.Store.WithScopeTx(qctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.LockInstance(qctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: instanceID}); err != nil {
			return err
		}
		_, err := q.GetOperation(qctx, sqlc.GetOperationParams{TenantID: tenantID, ID: opID})
		return err
	})
	if err == nil {
		return true, true
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return false, true
	}
	return false, false
}

// 仅明确中止的 SQLSTATE 返回 true，排除 40003（结果未知）与断连。
func isConfirmedPostgresRollback(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	code := pgErr.Code
	return strings.HasPrefix(code, "22") ||
		strings.HasPrefix(code, "23") ||
		code == "40001" ||
		code == "40002" ||
		code == "40P01" ||
		code == "P0001"
}

func (c *Controller) releaseOrScheduleDrainHolder(ctx context.Context, inst sqlc.AgentInstance, runOpID, holder, restartOpID string) error {
	if holder == "" {
		return nil
	}
	releaseToken := ids.New(ids.Operation)
	marked, markErr := c.markCapabilityDrainHolderReleasing(ctx, inst, runOpID, holder, restartOpID, releaseToken)
	if markErr != nil {
		c.o.Logger.WarnContext(ctx, "mark capability drain holder releasing", "instance_id", inst.ID, "error", markErr)
	}
	if restartOpID == "" {
		if err := c.undrainRuntime(ctx, inst, runOpID, holder); err == nil {
			if marked {
				_ = c.deleteCapabilityDrainHolderIfToken(ctx, inst.TenantID, holder, releaseToken)
			}
			return nil
		}
	}
	if c.queue == nil {
		return errors.New("capability drain release queue unavailable")
	}
	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := c.queue.EnqueueCapabilityDrainRelease(qctx, CapabilityDrainReleaseArgs{
		TenantID:    inst.TenantID,
		InstanceID:  inst.ID,
		RunOpID:     runOpID,
		Holder:      holder,
		RestartOpID: restartOpID,
	}); err != nil {
		c.o.Logger.WarnContext(ctx, "schedule capability drain holder release",
			"instance_id", inst.ID, "operation_id", restartOpID, "error", err)
		return err
	}
	return nil
}

func (c *Controller) scheduleCapabilityDrainHoldersForDrain(ctx context.Context) time.Duration {
	nextWait := drainV2HolderSweepInterval
	if nextWait <= 0 {
		nextWait = 2 * time.Second
	}
	if c == nil || c.o.Store == nil || c.queue == nil {
		return nextWait
	}
	lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var holders []sqlc.ListAllCapabilityDrainHoldersScopeRow
	if err := c.o.Store.WithScope(lctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		holders, err = q.ListAllCapabilityDrainHoldersScope(lctx)
		return err
	}); err != nil {
		c.o.Logger.WarnContext(ctx, "scan capability drain holders during rollback drain", "error", err)
		return nextWait
	}
	now := timeNow()
	for _, h := range holders {
		due := h.ReleaseRequestedAt.Valid || (h.RestartOpID != "" && !h.RestartOpActive)
		if !due && h.RestartOpID == "" {
			expiry := h.CreatedAt.Time.Add(staleCapabilityDrainHolderAge)
			if !expiry.After(now) {
				due = true
			} else if rem := expiry.Sub(now); rem < nextWait {
				nextWait = rem
			}
		}
		if !due {
			continue
		}
		qctx, qcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		if err := c.queue.EnqueueCapabilityDrainRelease(qctx, CapabilityDrainReleaseArgs{
			TenantID:    h.TenantID,
			InstanceID:  h.InstanceID,
			RunOpID:     h.RunOpID,
			Holder:      h.Holder,
			RestartOpID: h.RestartOpID,
		}); err != nil {
			c.o.Logger.WarnContext(ctx, "enqueue capability drain holder during rollback drain", "instance_id", h.InstanceID, "error", err)
		}
		qcancel()
	}
	return max(nextWait, 50*time.Millisecond)
}

func (c *Controller) reconcilePendingCapabilityDrainHolders(ctx context.Context, tenantID, instanceID string) error {
	if c.queue == nil {
		return nil
	}
	var rows []sqlc.CapabilityDrainHolder
	lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err := c.o.Store.WithScope(lctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var qerr error
		rows, qerr = q.ListPendingCapabilityDrainHolders(lctx, sqlc.ListPendingCapabilityDrainHoldersParams{
			TenantID:    tenantID,
			InstanceID:  instanceID,
			StaleBefore: pgtype.Timestamptz{Time: timeNow().Add(-staleCapabilityDrainHolderAge), Valid: true},
		})
		return qerr
	})
	cancel()
	if err != nil {
		return err
	}
	var errs []error
	for _, h := range rows {
		args := CapabilityDrainReleaseArgs{
			TenantID:    h.TenantID,
			InstanceID:  h.InstanceID,
			RunOpID:     h.RunOpID,
			Holder:      h.Holder,
			RestartOpID: h.RestartOpID,
		}
		qctx, qcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		qerr := c.queue.EnqueueCapabilityDrainRelease(qctx, args)
		qcancel()
		if qerr != nil {
			errs = append(errs, qerr)
		}
	}
	return errors.Join(errs...)
}

func (c *Controller) reconcileCapabilityDrainRelease(ctx context.Context, args CapabilityDrainReleaseArgs) error {
	var (
		inst          sqlc.AgentInstance
		shouldRelease bool
		runOpID       = args.RunOpID
		releaseToken  = ids.New(ids.Operation)
	)
	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := c.o.Store.WithScopeTx(qctx, store.Scope{TenantID: args.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		shouldRelease = false
		cur, err := q.LockInstance(qctx, sqlc.LockInstanceParams{TenantID: args.TenantID, ID: args.InstanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return q.DeleteCapabilityDrainHolder(qctx, sqlc.DeleteCapabilityDrainHolderParams{TenantID: args.TenantID, Holder: args.Holder})
		}
		if err != nil {
			return err
		}
		h, err := q.GetCapabilityDrainHolderForUpdate(qctx, sqlc.GetCapabilityDrainHolderForUpdateParams{
			TenantID: args.TenantID,
			Holder:   args.Holder,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if h.RunOpID != "" {
			runOpID = h.RunOpID
		}
		checkOpID := h.RestartOpID
		if checkOpID == "" {
			checkOpID = args.RestartOpID
		}
		if checkOpID != "" {
			op, opErr := q.GetOperation(qctx, sqlc.GetOperationParams{TenantID: args.TenantID, ID: checkOpID})
			if opErr == nil {
				switch op.Status {
				case OpStatusPending, OpStatusRunning:
					if !h.ReleaseRequestedAt.Valid && h.RestartOpID == checkOpID {
						// 活跃重启已认领：保留 holder 供停机前复核，不释放也不删除。
						return nil
					}
					// commit-unknown 且重启已持久化：保留门闸，仅删冗余释放记录。
					return q.DeleteCapabilityDrainHolder(qctx, sqlc.DeleteCapabilityDrainHolderParams{TenantID: args.TenantID, Holder: args.Holder})
				case OpStatusSucceeded:
					return q.DeleteCapabilityDrainHolder(qctx, sqlc.DeleteCapabilityDrainHolderParams{TenantID: args.TenantID, Holder: args.Holder})
				}
			} else if !errors.Is(opErr, pgx.ErrNoRows) {
				return opErr
			}
		}
		state := domain.InstanceState(cur.State)
		if (state != domain.StateRunning && state != domain.StateRestarting && state != domain.StateFailed) ||
			(!strings.HasPrefix(runOpID, oginit.BootRunPrefix) && runtimeRunOpID(cur) != runOpID) {
			return q.DeleteCapabilityDrainHolder(qctx, sqlc.DeleteCapabilityDrainHolderParams{TenantID: args.TenantID, Holder: args.Holder})
		}
		if h.UnackedStopAttempt > 0 {
			// 存在未决 Stop：离开原启动轮次或确认停机前绝不解除门闸。
			return nil
		}
		// 行锁下原子写入唯一 release_token：阻断迟到重启认领，并防本轮迟到 204 误删后续补偿记录。
		claimed, err := q.ClaimCapabilityDrainHolderForRelease(qctx, sqlc.ClaimCapabilityDrainHolderForReleaseParams{
			ReleaseToken: releaseToken,
			TenantID:     args.TenantID,
			Holder:       args.Holder,
		})
		if err != nil {
			return err
		}
		if claimed == 0 {
			return nil
		}
		inst = cur
		shouldRelease = true
		return nil
	})
	if err != nil {
		return err
	}
	if !shouldRelease {
		return nil
	}
	if err := c.undrainRuntime(ctx, inst, runOpID, args.Holder); err != nil {
		if domain.InstanceState(inst.State) == domain.StateFailed {
			var se *runtimeagent.StatusError
			if !errors.As(err, &se) {
				if stopped, known, inspErr := c.providerConfirmStopped(ctx, inst); inspErr == nil && known && stopped {
					_ = c.deleteCapabilityDrainHolderIfToken(context.WithoutCancel(ctx), args.TenantID, args.Holder, releaseToken)
					return nil
				}
			}
		}
		return err
	}
	_ = c.deleteCapabilityDrainHolderIfToken(context.WithoutCancel(ctx), args.TenantID, args.Holder, releaseToken)
	return nil
}

func (c *Controller) undrainRuntime(ctx context.Context, inst sqlc.AgentInstance, runOpID, holder string) error {
	uctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := c.agent(inst).UndrainFor(uctx, holder, runOpID); err != nil {
		c.o.Logger.WarnContext(ctx, "undrain runtime after deferred capability restart", "instance_id", inst.ID, "error", err)
		return err
	}
	c.o.Logger.InfoContext(ctx, "runtime undrained after deferred capability restart", "instance_id", inst.ID)
	return nil
}

// 返回排序去重的直连密钥头元数据键（非 nil、无明文），供旧版 Runtime 识别凭据移除/轮换。
func directSecretMCPEnvKeys(caps *runtimeagent.Capabilities) []string {
	out := []string{}
	if caps == nil {
		return out
	}
	for _, m := range caps.MCP {
		if m.Kind != "remote" || m.GatewayProxy || m.ID == "" {
			continue
		}
		for _, h := range m.Headers {
			if !h.Secret {
				continue
			}
			key := m.ID + ":" + runtimeagent.MCPHeaderEnvKey(m.Name, h.Name)
			if h.SecretRef != "" {
				key += ":" + h.SecretRef
			}
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func sortedUniqueStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}

// 优先读 runtime_run_op_id（不受 erun_* 重置影响）；缺失可验证 op_* 时返回空串。
func runtimeRunOpID(inst sqlc.AgentInstance) string {
	if inst.RuntimeRunOpID.Valid && inst.RuntimeRunOpID.String != "" {
		return inst.RuntimeRunOpID.String
	}
	if inst.EnvironmentIDRunOpID.Valid && strings.HasPrefix(inst.EnvironmentIDRunOpID.String, string(ids.Operation)+"_") {
		return inst.EnvironmentIDRunOpID.String
	}
	if inst.DeliveredDirectMcpRunOpID.Valid && strings.HasPrefix(inst.DeliveredDirectMcpRunOpID.String, string(ids.Operation)+"_") {
		return inst.DeliveredDirectMcpRunOpID.String
	}
	return ""
}

// 混部期旧控制面启动的新版 Runtime 优先用 boot:* 围栏，其余用 op_*。
func effectiveDrainRunID(inst sqlc.AgentInstance, opts ConfigOptions) string {
	if strings.HasPrefix(opts.DrainRunID, oginit.BootRunPrefix) {
		return opts.DrainRunID
	}
	return runtimeRunOpID(inst)
}

func sameCapabilityRunRound(cur, snap sqlc.AgentInstance) bool {
	rc, rs := runtimeRunOpID(cur), runtimeRunOpID(snap)
	if rc != "" || rs != "" {
		return rc == rs
	}
	if cur.EnvironmentIDRunOpID.Valid != snap.EnvironmentIDRunOpID.Valid ||
		cur.EnvironmentIDRunOpID.String != snap.EnvironmentIDRunOpID.String {
		return false
	}
	if cur.EnvironmentIDRunOpID.Valid && cur.EnvironmentIDRunOpID.String != "" {
		return true
	}
	// 早于 environment_id 迁移的存量行仅在 state_changed_at 不变时视作同一轮次，拒绝跨重启旧响应。
	return cur.StateChangedAt.Time.Equal(snap.StateChangedAt.Time)
}

func directMCPDeliveryTracked(inst sqlc.AgentInstance) bool {
	runOp := runtimeRunOpID(inst)
	return runOp != "" &&
		inst.DeliveredDirectMcpRunOpID.Valid &&
		inst.DeliveredDirectMcpRunOpID.String == runOp
}

// 旧版 Runtime 若交付历史未知（tracked=false）须一次性清理重启；否则仅在已下发密钥键消失时判定残留。
func hasStaleDirectMCP(tracked bool, delivered, current []string, legacyRuntime bool) bool {
	if !tracked {
		return legacyRuntime
	}
	for _, key := range delivered {
		if !slices.Contains(current, key) {
			return true
		}
	}
	return false
}

func (c *Controller) emitMCPGatewayUnsupportedTx(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, skipped []string) error {
	c.o.Logger.WarnContext(ctx, "runtime does not advertise mcp_gateway capability; gateway-proxied MCP servers skipped",
		"instance_id", inst.ID, "tenant_id", inst.TenantID, "mcp_servers", skipped)
	if err := EmitInstanceWarning(ctx, q, inst, map[string]any{
		"code":        WarningMCPGatewayUnsupported,
		"mcp_servers": skipped,
		"message":     MCPGatewayUnsupportedMessage,
	}); err != nil {
		return err
	}
	return c.notifyInstanceOwner(ctx, q, inst, "mcp_gateway_unsupported", "instance.mcp_gateway_unsupported",
		map[string]any{"Instance": inst.Name, "Servers": strings.Join(skipped, ", ")},
		map[string]any{"instance_id": inst.ID, "mcp_servers": skipped})
}

func (c *Controller) notifyInstanceOwner(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, key, notifType string, tplData, payload map[string]any) error {
	if c.notifier == nil {
		return nil
	}
	owner, err := q.GetUser(ctx, inst.OwnerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load instance owner for notification: %w", err)
	}
	title, body, err := c.notifier.Render(key, i18n.Resolve(owner.Locale.String), tplData)
	if err != nil {
		return fmt.Errorf("render instance owner notification %s: %w", key, err)
	}
	raw, _ := json.Marshal(payload)
	if err := q.CreateNotification(ctx, sqlc.CreateNotificationParams{
		ID: ids.New(ids.Notification), UserID: owner.ID,
		TenantID: pgtype.Text{String: inst.TenantID, Valid: true},
		Type:     notifType, Title: title, Body: body, Data: raw, CreatedAt: pgtype.Timestamptz{Time: timeNow().UTC(), Valid: true},
	}); err != nil {
		return fmt.Errorf("create instance owner notification %s: %w", notifType, err)
	}
	return nil
}

func (c *Controller) pushModelsWithOptions(ctx context.Context, inst sqlc.AgentInstance, opts ConfigOptions) error {
	if c.models == nil || !opts.ModelGateway {
		return nil
	}
	models, ok, err := c.models(ctx, inst, opts)
	if err != nil || !ok {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, runtimeConfigureTimeout)
	defer cancel()
	res, err := c.agent(inst).PutModels(cctx, models)
	if errors.Is(err, runtimeagent.ErrModelsNotSupported) {
		return nil
	}
	if err != nil {
		return err
	}
	c.o.Logger.InfoContext(ctx, "models pushed", "instance_id", inst.ID, "protocols", len(models.ModelProviders),
		"restart_required", res.RestartRequired, "security_restart_required", res.SecurityRestartRequired, "models_trimmed", res.ModelsTrimmed)
	return c.handleModelRestart(ctx, inst, res.RestartRequired, res.SecurityRestartRequired)
}

func (c *Controller) handleModelRestart(ctx context.Context, inst sqlc.AgentInstance, restartRequired, securityRestartRequired bool) error {
	if !restartRequired && !securityRestartRequired {
		if !inst.ModelRestartRequiredAt.Valid {
			return nil
		}
		return c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
			return q.ClearInstanceModelRestartRequired(ctx, sqlc.ClearInstanceModelRestartRequiredParams{TenantID: inst.TenantID, ID: inst.ID})
		})
	}
	if securityRestartRequired {
		// 平台或租户收紧 D-129 个人登录白名单属于安全收紧：忽略 on_next_start/warn/空闲门控，立即强制重启实例以刷新进程环境与 ManagedPolicy（D-131 B1）。
		return c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
			cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if cur.State != string(domain.StateRunning) {
				return nil
			}
			if _, err := q.MarkInstanceModelRestartRequired(ctx, sqlc.MarkInstanceModelRestartRequiredParams{TenantID: cur.TenantID, ID: cur.ID}); err != nil {
				return err
			}
			if _, err := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: cur.TenantID, InstanceID: cur.ID}); !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			op, _, err := Begin(ctx, q, tx, c.queue, cur, OpRestart, domain.StateRestarting, Actor{System: true}, "")
			if err != nil {
				return err
			}
			if err := q.RecordInstanceModelPlatformRestart(ctx, sqlc.RecordInstanceModelPlatformRestartParams{TenantID: cur.TenantID, ID: cur.ID}); err != nil {
				return err
			}
			return c.o.Audit.Record(ctx, q, audit.Entry{
				TenantID: cur.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "restartInstanceForSecurityPolicy",
				ResourceType: "instance", ResourceID: cur.ID, Params: map[string]any{"operation_id": op.ID, "reason": "personal_login_policy_tightened"},
			})
		})
	}
	var mode string
	if err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		raw, err := q.GetTenantSecurityPolicy(ctx, inst.TenantID)
		if err != nil {
			return fmt.Errorf("tenant security policy: %w", err)
		}
		policy, err := domain.ParseSecurityPolicy(raw)
		if err != nil {
			return err
		}
		mode = policy.RestartChanges()
		return nil
	}); err != nil || mode == domain.ModelRestartOnNextStart {
		return err
	}
	inUse := false
	if mode == domain.ModelRestartIdleRestart && domain.ModelPlatformRestartAllowed(timePtr(inst.ModelPlatformRestartedAt), timeNow()) {
		// 网络调用，不在持有行锁的事务中进行
		a, err := c.Activity(ctx, inst)
		inUse = ActivityInUse(a, err)
	}
	return c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if cur.State != string(domain.StateRunning) {
			return nil
		}
		marked, err := q.MarkInstanceModelRestartRequired(ctx, sqlc.MarkInstanceModelRestartRequiredParams{TenantID: cur.TenantID, ID: cur.ID})
		if err != nil {
			return err
		}
		switch mode {
		case domain.ModelRestartWarn:
			if marked == 0 {
				return nil
			}
			return EmitInstanceWarning(ctx, q, cur, map[string]any{"code": WarningModelRestartRequired, "message": ModelRestartRequiredMessage})
		case domain.ModelRestartIdleRestart:
			if last := timePtr(cur.ModelPlatformRestartedAt); !domain.ModelPlatformRestartAllowed(last, timeNow()) {
				if marked == 0 {
					return nil
				}
				c.o.Logger.WarnContext(ctx, "model change still requires a restart after a platform restart; warning the owner instead",
					"instance_id", cur.ID, "tenant_id", cur.TenantID, "last_platform_restart", last.UTC())
				if err := c.o.Audit.Record(ctx, q, audit.Entry{
					TenantID: cur.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "restartInstanceForModelChange",
					ResourceType: "instance", ResourceID: cur.ID, Result: audit.ResultFailure,
					Params: map[string]any{"reason": "restart_limit", "last_platform_restart_at": last.UTC(), "fallback": domain.ModelRestartWarn},
				}); err != nil {
					return err
				}
				return EmitInstanceWarning(ctx, q, cur, map[string]any{
					"code": WarningModelRestartRequired, "message": ModelRestartRequiredMessage, "reason": "restart_limit",
				})
			}
			if inUse {
				return nil
			}
			op, err := RestartIfIdle(ctx, q, tx, c.queue, cur, timeNow())
			if err != nil || op == nil {
				return err
			}
			if err := q.RecordInstanceModelPlatformRestart(ctx, sqlc.RecordInstanceModelPlatformRestartParams{TenantID: cur.TenantID, ID: cur.ID}); err != nil {
				return err
			}
			return c.o.Audit.Record(ctx, q, audit.Entry{
				TenantID: cur.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "restartInstanceForModelChange",
				ResourceType: "instance", ResourceID: cur.ID, Params: map[string]any{"operation_id": op.ID},
			})
		}
		return nil
	})
}

func (c *Controller) auditRemovedCapabilities(ctx context.Context, inst sqlc.AgentInstance, removed []string) error {
	if len(removed) == 0 {
		return nil
	}
	err := c.o.Store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		return c.o.Audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle",
			Action: "removeUnmanagedCapabilities", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"removed": removed, "count": len(removed)},
		})
	})
	if err != nil {
		return fmt.Errorf("audit removed capabilities for %s: %w", inst.ID, err)
	}
	return nil
}

func (c *Controller) SetUsageRoller(r UsageRoller) { c.usage = r }

func (c *Controller) SetIdleSweeper(s IdleSweeper) { c.idle = s }

func (c *Controller) SetSnapshotScheduler(s SnapshotScheduler) { c.snapshotSched = s }

func (c *Controller) sweepSnapshots(ctx context.Context) error {
	if c.snapshotSched == nil {
		return nil
	}
	return c.snapshotSched.SweepSnapshots(ctx, timeNow())
}

func (c *Controller) SetTenantPurger(p TenantPurger) { c.tenantPurger = p }

func (c *Controller) sweepTenantDeletions(ctx context.Context) error {
	if c.tenantPurger == nil {
		return nil
	}
	return c.tenantPurger.SweepDeletions(ctx, timeNow())
}

func (c *Controller) SetBreakGlassSweeper(s BreakGlassSweeper) { c.breakGlass = s }

func (c *Controller) sweepBreakGlass(ctx context.Context) error {
	if c.breakGlass == nil {
		return nil
	}
	return c.breakGlass.Sweep(ctx, timeNow())
}

func (c *Controller) SetReclaimSweeper(s ReclaimSweeper) { c.reclaim = s }

func (c *Controller) sweepReclaim(ctx context.Context) error {
	if c.reclaim == nil {
		return nil
	}
	return c.reclaim.SweepReclaim(ctx, timeNow())
}

func (c *Controller) sweepIdle(ctx context.Context) error {
	var idleErr error
	if c.idle != nil {
		idleErr = c.idle.SweepIdle(ctx, timeNow())
	}
	if err := c.sweepStuckDeleting(ctx, timeNow()); err != nil {
		c.o.Logger.WarnContext(ctx, "sweep stuck deleting instances", "error", err)
		if idleErr == nil {
			idleErr = err
		}
	}
	return idleErr
}

const (
	stuckDeletingBatch          = 100
	stuckDeletingAlertThreshold = 5
)

func stuckDeletingBackoff(failedCount int64) time.Duration {
	if failedCount <= 0 {
		return 30 * time.Second
	}
	shift := min(failedCount-1, 6)
	return min(time.Minute<<shift, time.Hour)
}

func (c *Controller) sweepStuckDeleting(ctx context.Context, now time.Time) error {
	if c.o.Store == nil || c.queue == nil {
		return nil
	}
	var candidates []sqlc.AgentInstance
	if err := c.o.Store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		candidates, err = q.ListStuckDeletingInstances(ctx, stuckDeletingBatch)
		return err
	}); err != nil {
		return fmt.Errorf("list stuck deleting instances: %w", err)
	}
	for _, cand := range candidates {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := c.tx(ctx, cand.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
			inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: cand.TenantID, ID: cand.ID})
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && inst.State != string(domain.StateDeleting)) {
				return nil
			}
			if err != nil {
				return err
			}
			if _, err := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: inst.TenantID, InstanceID: inst.ID}); err == nil {
				return nil
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			failState, err := q.GetInstancePurgeFailureState(ctx, sqlc.GetInstancePurgeFailureStateParams{
				TenantID: inst.TenantID, InstanceID: inst.ID,
			})
			if err != nil {
				return err
			}
			backoff := stuckDeletingBackoff(failState.FailedCount)
			ref := inst.StateChangedAt
			if failState.LastFinishedAt.Valid {
				ref = failState.LastFinishedAt
			}
			if ref.Valid && now.Before(ref.Time.Add(backoff)) {
				return nil
			}
			op, _, err := Begin(ctx, q, tx, c.queue, inst, OpPurge, domain.StateDeleting, Actor{System: true}, "")
			if errors.Is(err, domain.ErrInvalidState) || errors.Is(err, domain.ErrOperationInProgress) {
				return nil
			}
			if err != nil {
				return err
			}
			if failState.FailedCount >= stuckDeletingAlertThreshold {
				c.o.Logger.ErrorContext(ctx, "retrying stuck deleting instance after repeated purge failures",
					"tenant_id", inst.TenantID, "instance_id", inst.ID, "operation_id", op.ID, "failed_count", failState.FailedCount)
			} else {
				c.o.Logger.InfoContext(ctx, "retrying stuck deleting instance",
					"tenant_id", inst.TenantID, "instance_id", inst.ID, "operation_id", op.ID, "failed_count", failState.FailedCount)
			}
			if c.o.Audit != nil {
				return c.o.Audit.Record(ctx, q, audit.Entry{
					TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "purgeInstance",
					ResourceType: "instance", ResourceID: inst.ID,
					Params: map[string]any{"operation_id": op.ID, "retry": failState.FailedCount + 1},
				})
			}
			return nil
		})
		if err != nil {
			c.o.Logger.WarnContext(ctx, "retry stuck deleting instance failed",
				"tenant_id", cand.TenantID, "instance_id", cand.ID, "error", err)
		}
	}
	return nil
}

// 一次性配对凭据严禁写日志。
func (c *Controller) IssuePairing(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.Pairing, error) {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return runtimeagent.Pairing{}, errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return c.agent(inst).IssuePairing(ctx)
}

// 旧版 Runtime 不支持租户非默认 IDE 策略时 fail-closed 拒绝，不以更宽默认值启动。
var ErrIDEOptionsUnsupported = errors.New("the instance runtime does not support the tenant's IDE settings")

func (c *Controller) StartIDE(ctx context.Context, inst sqlc.AgentInstance, opts runtimeagent.IDEOptions) (runtimeagent.IDEStatus, error) {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return runtimeagent.IDEStatus{}, errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if !opts.Defaults() {
		st, err := c.agent(inst).Status(ctx)
		if err != nil {
			return runtimeagent.IDEStatus{}, err
		}
		if !st.IDEOptions {
			return runtimeagent.IDEStatus{}, ErrIDEOptionsUnsupported
		}
	}
	return c.agent(inst).StartIDE(ctx, opts)
}

// 旧版 Runtime 未声明或越权返回范围时 fail-closed 拒绝交付。
func (c *Controller) IssueBreakGlassPairing(ctx context.Context, inst sqlc.AgentInstance, scopes []string, label string) (runtimeagent.Pairing, error) {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return runtimeagent.Pairing{}, errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	p, err := c.agent(inst).IssueBreakGlassPairing(ctx, scopes, label)
	if err != nil {
		return runtimeagent.Pairing{}, err
	}
	if len(p.Scopes) == 0 {
		return runtimeagent.Pairing{}, errors.New("the runtime did not report pairing scopes; upgrade the instance runtime")
	}
	for _, s := range p.Scopes {
		if !slices.Contains(scopes, s) {
			return runtimeagent.Pairing{}, fmt.Errorf("the runtime issued scope %q beyond the read-only request; upgrade the instance runtime", s)
		}
	}
	return p, nil
}

func (c *Controller) RevokeBreakGlassSessions(ctx context.Context, inst sqlc.AgentInstance, label string) error {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := c.agent(inst).RevokeLabeledSessions(ctx, label)
	return err
}

func (c *Controller) RevokeRuntimeSessions(ctx context.Context, inst sqlc.AgentInstance) (int, error) {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return 0, errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return c.agent(inst).RevokeSessions(ctx)
}

func (c *Controller) RuntimeLogs(ctx context.Context, inst sqlc.AgentInstance, tail int) (runtimeagent.LogTail, error) {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return runtimeagent.LogTail{}, errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return c.agent(inst).Logs(ctx, tail)
}

func (c *Controller) SetRuntimeRolloutSweeper(s RuntimeRolloutSweeper) { c.runtimeRollout = s }

func (c *Controller) sweepRuntimeRollouts(ctx context.Context) error {
	if c.runtimeRollout == nil {
		return nil
	}
	return c.runtimeRollout.Sweep(ctx, timeNow())
}

func (c *Controller) SelfCheck(ctx context.Context, inst sqlc.AgentInstance) ([]runtimeagent.Check, error) {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return nil, errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	return c.agent(inst).SelfCheck(ctx)
}

type RuntimeVerificationSweeper interface {
	SweepVerifications(context.Context, time.Time) error
}

func (c *Controller) SetRuntimeVerificationSweeper(s RuntimeVerificationSweeper) {
	c.runtimeVerification = s
}
