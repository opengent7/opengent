package lifecycle

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/envid"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/node"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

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
	ReasonIdleHibernateDeferred     = "IDLE_HIBERNATE_DEFERRED"
	ReasonIdleRestartDeferred       = "IDLE_RESTART_DEFERRED"
	ReasonIdleSnapshotDeferred      = "IDLE_SNAPSHOT_DEFERRED"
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

type scopeReadBatcher interface {
	WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error
}

func withScopeReadBatch(ctx context.Context, st Store, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	scope.ReadOnly = true
	if b, ok := st.(scopeReadBatcher); ok && b != nil {
		return b.WithScopeReadBatch(ctx, scope, steps...)
	}
	return st.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		for _, step := range steps {
			if err := step(q); err != nil {
				return err
			}
		}
		return nil
	})
}

type ConfigSource func(ctx context.Context, inst sqlc.AgentInstance, opts ConfigOptions) (runtimeagent.ConfigRequest, error)

type ConfigOptions struct {
	ModelSyncStatus      *runtimeagent.StatusResponse
	ImageManifest        *domain.RuntimeManifest
	BootEpoch            string
	Substitute           bool
	UserIsolation        bool
	RuntimeIdentityReady bool
	SecretInjectionReady bool
	T3EphemeralReady     bool
	ConfigApplied        bool
	ModelGateway         bool
	MCPGateway           bool
	ManagedPolicy        bool
	ProviderHotReload    bool
	Undrain              bool
	DrainRunID           string
}

func (opts ConfigOptions) sameConfig(other ConfigOptions) bool {
	image, prior := opts.ImageManifest.ImageCLIInventory(), other.ImageManifest.ImageCLIInventory()
	opts.ImageManifest, other.ImageManifest = nil, nil
	return opts == other && (image == nil) == (prior == nil) && maps.Equal(image, prior)
}

type CapabilitySource func(ctx context.Context, inst sqlc.AgentInstance, opts ConfigOptions) (*runtimeagent.Capabilities, error)

type ReadyPolicyReconciler func(context.Context, *sqlc.Queries, sqlc.AgentInstance, runtimeagent.StatusResponse) (sqlc.AgentInstance, error)

type ModelSource func(ctx context.Context, inst sqlc.AgentInstance, opts ConfigOptions) (models runtimeagent.ModelsRequest, ok bool, err error)

type Options struct {
	Logger                *slog.Logger
	Store                 Store
	Audit                 *audit.Recorder
	Nodes                 tunnel.NodeControl
	ProviderFor           func(context.Context, sqlc.AgentInstance) Provider
	TargetTypeFor         func(context.Context, sqlc.AgentInstance) string
	K8sModeBVerifier      func(context.Context, sqlc.AgentInstance) (isModeB bool, absent bool, err error)
	SandboxLimits         func(t sandbox.Target, checked *provider.ResourceLimits) provider.ResourceLimits
	SandboxCapabilities   func(t sandbox.Target) provider.Capabilities
	SandboxShape          func(t sandbox.Target, res provider.Resources) (string, bool)
	TunnelBootstrap       func(ctx context.Context, inst sqlc.AgentInstance, tunnel bool) (map[string]string, error)
	PlatformCert          tls.Certificate
	GetPlatformClientCert func(*tls.CertificateRequestInfo) (*tls.Certificate, error)
	PlatformCAPEM         string
	Config                ConfigSource
	Snapshots             SnapshotStorage
	Metrics               *StartupMetrics

	EnsureTimeout     time.Duration
	ReadyTimeout      time.Duration
	ScheduleTimeout   time.Duration
	StopTimeout       time.Duration
	StopGrace         time.Duration
	MaxAttempts       int
	PollInterval      time.Duration
	FetchPollInterval time.Duration
	PollJitter        func(time.Duration) time.Duration
	IdleCheckInterval time.Duration
	DrainV2Only       bool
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

type EphemeralLeaseSweeper interface {
	Sweep(ctx context.Context, now time.Time) error
}

type SandboxSessionSweeper interface {
	SweepSessions(ctx context.Context, now time.Time) error
}

func (c *Controller) SetSandboxSessionSweeper(s SandboxSessionSweeper) { c.sandboxSessions = s }

func (c *Controller) SetProductionMode(production bool) { c.productionMode = production }

type IdleSweeper interface {
	SweepIdle(ctx context.Context, now time.Time) error
}

type Controller struct {
	o                        Options
	nodeProvider             Provider
	queue                    *Queue
	configMu                 sync.Mutex
	configByOp               map[string]*configEntry
	pauseMu                  sync.Mutex
	pausedOps                map[string]time.Time
	idle                     IdleSweeper
	sandboxSessions          SandboxSessionSweeper
	reclaim                  ReclaimSweeper
	breakGlass               BreakGlassSweeper
	ephemeralLeases          EphemeralLeaseSweeper
	evalTrialDriver          EvalTrialDriver
	migrationDriver          MigrationDriver
	productionMode           bool
	tenantPurger             TenantPurger
	runtimeVerification      RuntimeVerificationSweeper
	snapshotSched            SnapshotScheduler
	runtimeRollout           RuntimeRolloutSweeper
	egress                   EgressSyncer
	nodeSettings             NodeSettingsSyncer
	usage                    UsageRoller
	modelSync                ModelSyncSweeper
	subscriptionSweeper      SubscriptionSweeper
	providerTests            ModelProviderTestSweeper
	backendCosts             BackendCostSweeper
	modelGatewayOps          ModelGatewayOperator
	alertDeliverer           AlertDeliverer
	imageGC                  ImageGCSweeper
	imageBuild               ImageBuildSweeper
	agentArtifacts           AgentArtifactSweeper
	agentArtifactGC          AgentArtifactCollector
	agentVersionSync         AgentVersionSyncSweeper
	agentPackages            func(context.Context, sqlc.AgentInstance) ([]provider.AgentPackage, provider.AgentPackageOptions)
	registryAuth             func(context.Context, sqlc.AgentInstance) (*provider.RegistryAuth, error)
	caps                     CapabilitySource
	readyPolicy              ReadyPolicyReconciler
	models                   ModelSource
	notifier                 *notify.Notifier
	hibernateGrace           func(context.Context, sqlc.AgentInstance) (time.Duration, error)
	lifecyclePolicy          func(context.Context, sqlc.AgentInstance) (domain.Lifecycle, error)
	sandboxWakeKind          func(ctx context.Context, q *sqlc.Queries, tenantID, targetID string) (string, error)
	stuckCursorMu            sync.Mutex
	stuckAfterStateChangedAt pgtype.Timestamptz
	stuckAfterID             pgtype.Text
	scrubAuditMu             sync.Mutex
	pendingScrubAudit        map[string]pendingScrubAuditEvent
	committedOpAudits        map[string]committedOpAudit
	ephemeralPurgeFinalizer  func(ctx context.Context, q *sqlc.Queries, lease sqlc.EphemeralInstanceLease) error
	agentClients             agentClientPool
}

func (c *Controller) Close() {
	if c == nil {
		return
	}
	c.agentClients.closeAll()
}

type committedOpAudit struct {
	removed  map[string]struct{}
	scrubbed map[string]struct{}
	at       time.Time
}

func (c *Controller) SetSandboxWakeKind(fn func(ctx context.Context, q *sqlc.Queries, tenantID, targetID string) (string, error)) {
	c.sandboxWakeKind = fn
}

func (c *Controller) SetK8sModeBVerifier(fn func(ctx context.Context, inst sqlc.AgentInstance) (isModeB bool, absent bool, err error)) {
	c.o.K8sModeBVerifier = fn
}

func (c *Controller) SetEphemeralPurgeFinalizer(fn func(ctx context.Context, q *sqlc.Queries, lease sqlc.EphemeralInstanceLease) error) {
	c.ephemeralPurgeFinalizer = fn
}

type pendingScrubAuditEvent struct {
	eventID  string
	files    []string
	inFlight bool
	done     chan struct{}
}

type ModelSyncSweeper interface {
	SweepModelSync(ctx context.Context, now time.Time) error
}

type SubscriptionSweeper interface {
	SweepSubscriptionSignins(ctx context.Context) error
	SweepSubscriptionTokenRefreshes(ctx context.Context) error
	SweepSubscriptionQuotaRefreshes(ctx context.Context) error
}

func (c *Controller) SetSubscriptionSweeper(s SubscriptionSweeper) { c.subscriptionSweeper = s }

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

type ImageBuildTrySweeper interface {
	TrySweepImageBuilds(ctx context.Context, now time.Time, onLocked func(context.Context) error) (bool, error)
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

type AgentVersionSyncSweeper interface {
	SweepAgentVersions(ctx context.Context) error
}

func (c *Controller) SetAgentVersionSyncSweeper(s AgentVersionSyncSweeper) { c.agentVersionSync = s }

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

type PlatformEgressSyncer interface {
	SyncPlatformEgress(ctx context.Context, now time.Time) (time.Duration, error)
}

type PlatformEgressTarget struct {
	TenantID   string
	InstanceID string
}

type PlatformInstanceEgressSyncer interface {
	ListPlatformEgressTargets(ctx context.Context) ([]PlatformEgressTarget, error)
	SyncPlatformEgressInstance(ctx context.Context, tenantID, instanceID string, now time.Time, force bool) (time.Duration, error)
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

func (c *Controller) configFor(ctx context.Context, opID string, inst sqlc.AgentInstance, opts ConfigOptions) (runtimeagent.ConfigRequest, error) {
	cacheOpts := opts
	cacheOpts.DrainRunID = ""
	c.configMu.Lock()
	if c.configByOp == nil {
		c.configByOp = make(map[string]*configEntry)
	}
	if entry, ok := c.configByOp[opID]; ok && !entry.opts.sameConfig(cacheOpts) {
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
	entry := &configEntry{ready: make(chan struct{}), opts: cacheOpts}
	c.configByOp[opID] = entry
	c.configMu.Unlock()

	cfg, err := c.o.Config(ctx, inst, cacheOpts)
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

const pausedOpsTTL = 30 * time.Minute

func (c *Controller) logStartupPaused(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, msg string) {
	now := timeNow()
	c.pauseMu.Lock()
	if c.pausedOps == nil {
		c.pausedOps = make(map[string]time.Time)
	}
	if len(c.pausedOps) > 64 {
		for id, ts := range c.pausedOps {
			if now.Sub(ts) >= pausedOpsTTL {
				delete(c.pausedOps, id)
			}
		}
	}
	prev, ok := c.pausedOps[op.ID]
	seen := ok && now.Sub(prev) < pausedOpsTTL
	c.pausedOps[op.ID] = now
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

func (c *Controller) clearCommittedOpAudits(opID string) {
	c.scrubAuditMu.Lock()
	delete(c.committedOpAudits, opID)
	c.scrubAuditMu.Unlock()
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
	tailStartupPollCap      = 5 * time.Second
	minJitterPollInterval   = 50 * time.Millisecond
)

func (c *Controller) startupPollBase(op sqlc.Operation) time.Duration {
	if !op.PhaseStartedAt.Valid {
		return min(c.o.PollInterval, fastStartupPollInterval)
	}
	age := timeNow().Sub(op.PhaseStartedAt.Time)
	if age < fastStartupPollWindow {
		return min(c.o.PollInterval, fastStartupPollInterval)
	}
	tailAge := age - fastStartupPollWindow
	steps := min(int(tailAge/fastStartupPollWindow), 3)
	capInterval := max(c.o.PollInterval, tailStartupPollCap)
	base := c.o.PollInterval << steps
	if base <= 0 || base > capInterval {
		base = capInterval
	}
	return base
}

func (c *Controller) startupPollInterval(op sqlc.Operation) time.Duration {
	base := c.startupPollBase(op)
	if c.o.PollJitter != nil {
		return c.o.PollJitter(base)
	}
	if c.o.PollInterval < minJitterPollInterval {
		return base
	}
	return jitterDuration(base)
}

func jitterDuration(base time.Duration) time.Duration {
	if base <= 0 {
		return base
	}
	spread := base / 4
	if spread <= 0 {
		return base
	}
	return (base - spread) + rand.N(2*spread+1) //nolint:gosec // poll jitter does not require cryptographic randomness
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

func (c *Controller) scope(ctx context.Context, tenantID string, fn func(q *sqlc.Queries) error) error {
	return c.o.Store.WithScope(ctx, store.Scope{TenantID: tenantID}, fn)
}

func (c *Controller) scopeReadOnly(ctx context.Context, tenantID string, fn func(q *sqlc.Queries) error) error {
	return c.o.Store.WithScope(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, fn)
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

func (c *Controller) loadStep(ctx context.Context, tenantID, operationID string) (sqlc.Operation, sqlc.AgentInstance, bool, error) {
	var (
		op   sqlc.Operation
		inst sqlc.AgentInstance
		gone bool
	)
	err := withScopeReadBatch(ctx, c.o.Store, store.Scope{TenantID: tenantID, ReadOnly: true, RepeatableRead: true},
		func(q *sqlc.Queries) error {
			var err error
			op, err = q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: tenantID, ID: operationID})
			return err
		},
		func(q *sqlc.Queries) error {
			var err error
			inst, err = q.GetInstanceByOperation(ctx, sqlc.GetInstanceByOperationParams{TenantID: tenantID, OperationID: operationID})
			if errors.Is(err, pgx.ErrNoRows) {
				gone = true
				return nil
			}
			return err
		},
	)
	if err != nil {
		return sqlc.Operation{}, sqlc.AgentInstance{}, false, err
	}
	if op.WorkerVersion == 1 && op.Status != OpStatusSucceeded && op.Status != OpStatusFailed {
		err = c.o.Store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
			var claimErr error
			if op, claimErr = q.ClaimOperationV2(ctx, sqlc.ClaimOperationV2Params{TenantID: tenantID, ID: operationID}); claimErr != nil {
				return claimErr
			}
			if op.Status == OpStatusSucceeded || op.Status == OpStatusFailed {
				return nil
			}
			var instErr error
			inst, instErr = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: op.TenantID, ID: op.InstanceID})
			if errors.Is(instErr, pgx.ErrNoRows) {
				gone = true
				return nil
			}
			if instErr != nil {
				return instErr
			}
			gone = false
			return nil
		})
		if err != nil {
			return sqlc.Operation{}, sqlc.AgentInstance{}, false, err
		}
	}
	return op, inst, gone, nil
}

func (c *Controller) step(ctx context.Context, tenantID, operationID string) (next, error) {
	op, inst, gone, err := c.loadStep(ctx, tenantID, operationID)
	if errors.Is(err, pgx.ErrNoRows) {
		c.clearConfig(operationID)
		c.clearCommittedOpAudits(operationID)
		c.forgetStartupPause(operationID)
		c.o.Logger.WarnContext(ctx, "operation not found", "operation_id", operationID)
		return finished, nil
	}
	if err != nil {
		return next{}, fmt.Errorf("load operation %s: %w", operationID, err)
	}
	if op.Status == OpStatusSucceeded || op.Status == OpStatusFailed {
		c.clearConfig(op.ID)
		c.clearCommittedOpAudits(op.ID)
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
		return c.setPhaseFor(ctx, op, inst, phaseConfigure, 0)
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

func (c *Controller) redirectStartupForDesiredState(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (bool, next, error) {
	if inst.DesiredState != "stopped" && inst.DesiredState != "hibernated" {
		return false, next{}, nil
	}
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
	n, err := c.setPhaseFor(ctx, op, inst, phaseStop, 0)
	return true, n, err
}

func (c *Controller) pauseForUnhealthyFirewall(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (bool, next, error) {
	switch op.Phase {
	case phaseEnsure, phaseAwaitEnsure, phaseRevokeBeforeConfigure, phaseConfigure, phaseAwaitReady:
	default:
		return false, next{}, nil
	}
	if !inst.TargetID.Valid || !inst.NodeID.Valid {
		return false, next{}, nil
	}

	var targetNode sqlc.TargetNode
	err := withScopeReadBatch(ctx, c.o.Store, store.Scope{TenantID: inst.TenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		targetNode, err = q.GetInstanceNode(ctx, sqlc.GetInstanceNodeParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		return err
	})
	if err != nil {
		return true, next{}, fmt.Errorf("check firewall health of node %s: %w", inst.NodeID.String, err)
	}
	if targetNode.FirewallHealthy {
		if c.forgetStartupPause(op.ID) {
			c.o.Logger.InfoContext(ctx, "instance startup resumed after host firewall recovered",
				"operation_id", op.ID, "instance_id", inst.ID, "node_id", inst.NodeID.String)
		}
		return false, next{}, nil
	}
	if op.Phase == phaseAwaitEnsure && op.NodeResult == "" {
		return true, waitFor(c.o.PollInterval), nil
	}
	if op.Phase == phaseAwaitEnsure && op.NodeResult == "error" &&
		nodeErrorCode(op.NodeError) != ReasonHostFirewallUnhealthy {
		return false, next{}, nil
	}

	if op.Phase != phaseEnsure {
		phaseAttempts := int32(0)
		if op.Phase == phaseAwaitEnsure {
			phaseAttempts = op.PhaseAttempts
			if phaseAttempts > 0 {
				phaseAttempts--
			}
		}
		if _, err := c.setPhaseFor(ctx, op, inst, phaseEnsure, phaseAttempts); err != nil {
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
		return c.setPhaseFor(ctx, op, inst, phaseSchedule, 0)
	case OpRetry:
		if !hasNode {
			var placed bool
			if err := c.scopeReadOnly(ctx, inst.TenantID, func(q *sqlc.Queries) error {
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
		return c.setPhaseFor(ctx, op, inst, phaseSchedule, 0)
	case OpStart, OpWake:
		if !hasNode {
			return c.fail(ctx, op, inst, ReasonNodeRemoved, "the node holding this instance has been removed")
		}
		if IsSystemInPlaceIdentityRepair(op) {
			return c.setPhaseFor(ctx, op, inst, phaseEnsure, 0)
		}
		return c.setPhaseFor(ctx, op, inst, phaseSchedule, 0)
	case OpRestart:
		if !hasNode {
			return c.fail(ctx, op, inst, ReasonNodeRemoved, "the node holding this instance has been removed")
		}
		return c.setPhaseFor(ctx, op, inst, phaseDrainBeforeStop, 0)
	case OpStop, OpDelete, OpHibernate:
		if !hasNode {
			return c.stopped(ctx, op, inst)
		}
		return c.setPhaseFor(ctx, op, inst, phaseDrainBeforeStop, 0)
	case OpPurge:
		if !hasNode {
			return c.purged(ctx, op, inst)
		}
		return c.setPhaseFor(ctx, op, inst, phaseDelete, 0)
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
		return c.setPhaseFor(ctx, op, inst, phaseRebuildDelete, 0)
	}
	return c.fail(ctx, op, inst, "INTERNAL", "unknown operation type "+op.Type)
}

func (c *Controller) setPhase(ctx context.Context, op sqlc.Operation, phase string, phaseAttempts int32) (next, error) {
	return c.setPhaseFor(ctx, op, sqlc.AgentInstance{}, phase, phaseAttempts)
}

func (c *Controller) setPhaseFor(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, phase string, phaseAttempts int32) (next, error) {
	err := c.scope(ctx, op.TenantID, func(q *sqlc.Queries) error {
		_, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{
			TenantID: op.TenantID, ID: op.ID, Phase: phase, PhaseAttempts: phaseAttempts,
		})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return finished, nil
	}
	if err != nil {
		return next{}, fmt.Errorf("set phase %s of %s: %w", phase, op.ID, err)
	}
	c.observePhaseCompleted(ctx, op, inst, phase)
	return proceed, nil
}

func (c *Controller) observePhaseCompleted(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, nextPhase string) {
	if op.Phase == "" || !op.PhaseStartedAt.Valid {
		return
	}
	elapsed := max(timeNow().Sub(op.PhaseStartedAt.Time), 0)
	if c.o.Metrics != nil {
		c.o.Metrics.ObservePhase(op.Phase, op.Type, c.metricsTargetType(ctx, inst), c.metricsWakeKind(ctx, op, inst), elapsed)
	}
	if c.o.Logger != nil {
		instanceID := op.InstanceID
		if instanceID == "" {
			instanceID = inst.ID
		}
		c.o.Logger.InfoContext(ctx, "lifecycle phase completed",
			"operation_id", op.ID,
			"instance_id", instanceID,
			"op_type", op.Type,
			"phase", op.Phase,
			"next_phase", nextPhase,
			"elapsed_ms", elapsed.Milliseconds(),
		)
	}
}

func (c *Controller) observeStartupCompleted(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, outcome string) {
	if c.o.Metrics == nil || !isStartupOp(op.Type) || !op.CreatedAt.Valid {
		return
	}
	elapsed := max(timeNow().Sub(op.CreatedAt.Time), 0)
	c.o.Metrics.ObserveStartup(op.Type, c.metricsTargetType(ctx, inst), c.metricsWakeKind(ctx, op, inst), outcome, elapsed)
}

func (c *Controller) metricsTargetType(ctx context.Context, inst sqlc.AgentInstance) string {
	if c.o.TargetTypeFor != nil && inst.TargetID.Valid {
		if tt := c.o.TargetTypeFor(ctx, inst); tt != "" {
			return tt
		}
	}
	if inst.NodeID.Valid {
		return "node"
	}
	if inst.TargetID.Valid {
		if p := c.providerFor(ctx, inst); p != nil && !p.Capabilities().Nodes {
			return "sandbox"
		}
	}
	return labelUnknown
}

func (c *Controller) metricsWakeKind(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) string {
	if op.Type != OpWake {
		return labelNone
	}
	if op.WakeKind.Valid && op.WakeKind.String != "" {
		return op.WakeKind.String
	}
	if inst.NodeID.Valid {
		return domain.SandboxWakeCold
	}
	if inst.ID != "" && inst.TargetID.Valid {
		if c.o.TargetTypeFor != nil {
			if tt := c.o.TargetTypeFor(ctx, inst); tt != "" && tt != "sandbox" {
				return domain.SandboxWakeCold
			}
		}
		if wk := c.sandboxWakeKindNoDecrypt(ctx, inst); wk != "" {
			return wk
		}
		if p := c.providerFor(ctx, inst); p != nil {
			if _, needsLookup := p.(TargetCapabilities); !needsLookup {
				if wk := domain.WakeKind(p.Capabilities()); wk != "" {
					return wk
				}
			}
		}
	}
	return labelUnknown
}

func (c *Controller) sandboxWakeKindNoDecrypt(ctx context.Context, inst sqlc.AgentInstance) string {
	if c.sandboxWakeKind == nil || c.o.Store == nil || !inst.TargetID.Valid || inst.TenantID == "" {
		return ""
	}
	var wk string
	err := c.o.Store.WithScope(ctx, store.Scope{TenantID: inst.TenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		var qerr error
		wk, qerr = c.sandboxWakeKind(ctx, q, inst.TenantID, inst.TargetID.String)
		return qerr
	})
	if err != nil {
		return ""
	}
	return wk
}
