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

// runtimeConfigureTimeout 包含包安装时间；River worker 必须给配置调用留出完整预算。
const runtimeConfigureTimeout = 8 * time.Minute

// 操作的执行阶段，与 operations.phase 一致。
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

// 操作失败时写入实例 status_reason 与 operations.error_code 的原因码。
const (
	// ReasonNoCapacity 表示可见目标没有满足实例规格的容量（等待 ScheduleTimeout 后仍没有）。
	ReasonNoCapacity = "NO_CAPACITY"
	// ReasonCancelled 表示用户取消了正在等待容量的操作（D-115）。
	ReasonCancelled = "CANCELLED"
	// ReasonNodeUnavailable 表示下发指令时目标不可达且重试次数已用完。
	ReasonNodeUnavailable = "NODE_UNAVAILABLE"
	// ReasonNodeFailed 表示目标执行实例指令失败且重试次数已用完。
	ReasonNodeFailed = "NODE_OPERATION_FAILED"
	// ReasonNodeTimeout 表示等待目标回报结果超时且重试次数已用完。
	ReasonNodeTimeout = "NODE_TIMEOUT"
	// ReasonRuntimeNotReady 表示实例配置或 Runtime 就绪检查未能完成。
	ReasonRuntimeNotReady = "RUNTIME_NOT_READY"
	// ReasonSessionRevokeFailed 表示实例会话未能吊销，不能继续启动。
	ReasonSessionRevokeFailed = "SESSION_REVOKE_FAILED"
	// ReasonNodeRemoved 表示保存实例数据的原节点已移除，不能直接启动。
	ReasonNodeRemoved = "NODE_REMOVED"
	// ReasonInstanceNotFound 表示操作对应的实例已不存在。
	ReasonInstanceNotFound = "INSTANCE_NOT_FOUND"
	// ReasonHostFirewallUnhealthy 表示节点防火墙不可用，实例启动需要暂停。
	ReasonHostFirewallUnhealthy = "HOST_FIREWALL_UNHEALTHY"
	// ReasonInstanceClassDeleted 表示实例尚未放置时其规格已被删除。
	ReasonInstanceClassDeleted = "INSTANCE_CLASS_DELETED"
	// ReasonPoolGrantRevoked 表示实例所在的平台资源池机器已撤销对当前租户的分配，不能再次在该机器上启动或唤醒（M6 R）。
	ReasonPoolGrantRevoked = "POOL_GRANT_REVOKED"
	// ReasonRegistrySecretForbidden：K8s 集群内组件不能写入实例命名空间的 og-registry 拉取 Secret（见 provider.CodeRegistrySecretForbidden）。
	ReasonRegistrySecretForbidden = provider.CodeRegistrySecretForbidden
	// ReasonImagePrepareFailed：沙箱平台为实例镜像准备镜像副本 / snapshot / 模板失败（见 provider.CodeImagePrepareFailed）。
	ReasonImagePrepareFailed = provider.CodeImagePrepareFailed
	// ReasonCapabilityRestartDeferred 表示自动能力重启在停机前检测到活跃回合、租约失效或排空未收敛而延期（D-126）。
	ReasonCapabilityRestartDeferred = "CAPABILITY_RESTART_DEFERRED"
)

var (
	errInstanceClassDeleted = errors.New("instance class deleted")
	errPoolGrantRevoked     = errors.New("pool target grant revoked")
)

// errNoCustomImageSandbox 表示自有机器没有容量，而可用的沙箱目标都不能运行实例的自定义镜像（驱动不支持或架构不同，M7-8）。
var errNoCustomImageSandbox = fmt.Errorf("%w: no sandbox target can run this custom image", domain.ErrNoCapacity)

// ErrIdentityUnconfigured 表示平台没有配置实例注册所需的地址与 CA，无法签发实例证书的引导令牌。
var ErrIdentityUnconfigured = errors.New("instance identity bootstrap is not configured")

// timeNow 是控制器的当前时间。阶段起始时间由数据库写入，控制器与数据库在同一时钟体系下比较。
var timeNow = func() time.Time { return time.Now().UTC() }

// Store 是控制器使用的存储。
type Store interface {
	WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error
	WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error
}

// ConfigSource 返回实例启动时下发给 Runtime Agent 的配置（模型供应商等，任务 B6）。
type ConfigSource func(ctx context.Context, inst sqlc.AgentInstance, opts ConfigOptions) (runtimeagent.ConfigRequest, error)

// ConfigOptions 是构建实例配置的选项。
type ConfigOptions struct {
	// Substitute 表示实例的 Runtime Agent 已能代换模型凭据（D-057）：模型供应商不带 Key 下发，由实例经 Gateway 代换。
	Substitute bool
	// UserIsolation 是实例所在目标的用户隔离能力（Capabilities.UserIsolation）；为 false 时不能直接注入 Key。
	UserIsolation bool
	// ModelGateway 表示 Runtime Agent 能把模型网关条目（`/m/{protocol}`）指向回环端点（M6 L）；只在 Substitute 时为 true。
	// 旧版 Runtime 不报告，此时不下发网关条目。
	ModelGateway bool
	// MCPGateway 表示 Runtime Agent 能把 Gateway 代理型远程 MCP（`/mcp/{mcp_id}`）指向回环端点（D-126）；只在 Substitute 时为 true。
	// 旧版 Runtime 不报告，此时控制面跳过 Gateway 代理型 MCP 并发出升级提示，既不回退明文也不下发空 URL 条目。
	MCPGateway bool
	// Undrain 表示 Runtime Agent 支持 DELETE /v1/drain（解除排空门闸），控制面据此在能力变更自动重启前执行条件排空（D-126）。
	Undrain bool
	// DrainRunID 是 Runtime 报告的当前 T3 排空围栏标识（op_* 或旧控制面启动时由 og-init 生成的 boot:*，D-126）。
	DrainRunID string
}

// CapabilitySource 返回实例启用的 Skill、MCP 与插件（S2 / D-126，由 service 层实现），按 opts.MCPGateway 裁剪旧版 Runtime 不支持的代理条目。
type CapabilitySource func(ctx context.Context, inst sqlc.AgentInstance, opts ConfigOptions) (*runtimeagent.Capabilities, error)

// ModelSource 返回运行中实例应有的模型网关条目（路由组变更的热更新，由 service 层实现）；ok 为 false 表示实例的模型不来自
// 模型网关（模型供应商或没有模型），运行中不推送。
type ModelSource func(ctx context.Context, inst sqlc.AgentInstance, opts ConfigOptions) (models runtimeagent.ModelsRequest, ok bool, err error)

// Options 是控制器配置。
type Options struct {
	Logger *slog.Logger
	Store  Store
	Audit  *audit.Recorder
	// Nodes 向节点下发指令、打开到实例端口的数据流（经 Gateway 的 NodeControlService，D-021）。未设置 ProviderFor 时，
	// 控制器用它构造节点型 Provider；出站策略等节点级消息仍经它下发。
	Nodes tunnel.NodeControl
	// ProviderFor 选择实例所在目标的 Provider（§8.1）；为空时所有实例使用 Nodes 包装的节点型实现。
	ProviderFor func(context.Context, sqlc.AgentInstance) Provider
	// SandboxLimits 返回沙箱目标上单个实例的资源上限（M7-1：驱动声明与校验读到的账号上限，sandbox.Router.LimitsFor）；
	// 为空时不按上限过滤。t 不含 API Key。
	SandboxLimits func(t sandbox.Target, checked *provider.ResourceLimits) provider.ResourceLimits
	// SandboxCapabilities 返回沙箱目标的能力（M7-8：sandbox.Router.CapabilitiesOf）：使用自定义镜像的实例只调度到
	// CustomImage 为 true 的沙箱目标。为空时自定义镜像不调度到沙箱目标。t 不含 API Key。
	SandboxCapabilities func(t sandbox.Target) provider.Capabilities
	// SandboxShape 报告规格是否不符合沙箱目标要求的资源配比（第 129 项：sandbox.Router.ShapeMismatch，目标设置
	// resource_shape=reject 时）；不符合的目标不调度，原因写进 NO_CAPACITY 的消息。为空时不按配比过滤。t 不含 API Key。
	SandboxShape func(t sandbox.Target, res provider.Resources) (string, bool)
	// TunnelBootstrap 签发实例证书的引导环境变量（一次性令牌与注册服务地址，§8.8.3；M2 V1）；tunnel 为 true 时
	// （access=instance-tunnel）还包含 Tunnel Hub 地址与建立实例主动隧道的标记。每次下发 Ensure 签发一个新令牌；为空时
	// 没有节点的目标无法启动，节点型目标没有实例证书。平台未配置注册地址时返回 ErrIdentityUnconfigured。
	TunnelBootstrap func(ctx context.Context, inst sqlc.AgentInstance, tunnel bool) (map[string]string, error)
	// PlatformCert 是访问实例 Runtime Agent 控制端口的平台组件证书；PlatformCAPEM 注入实例，
	// Runtime Agent 只接受该 CA 签发的平台证书。
	PlatformCert  tls.Certificate
	PlatformCAPEM string
	Config        ConfigSource
	// Snapshots 签发快照的预签名地址并封装数据密钥（M2 S4）；为空时快照与重建失败。
	Snapshots SnapshotStorage

	// EnsureTimeout 是等待节点创建并启动容器（含拉取镜像）的上限，默认 15 分钟。
	EnsureTimeout time.Duration
	// ReadyTimeout 是容器启动后等待 Runtime 就绪的上限，默认 5 分钟。
	ReadyTimeout time.Duration
	// ScheduleTimeout 是放置实例时等待容量的上限，默认 10 分钟：没有节点放得下时保持等待，期间其他实例停止、休眠或机器
	// 接入后即可放置；超过后以 NO_CAPACITY 失败。
	ScheduleTimeout time.Duration
	// StopTimeout 是等待节点停止或删除容器的上限，默认 3 分钟。
	StopTimeout time.Duration
	// StopGrace 是优雅停止的等待时间 graceful_timeout，默认 60 秒（需求文档 §5.3.2）。
	StopGrace time.Duration
	// MaxAttempts 是同一阶段向节点重发指令的次数上限，默认 3。
	MaxAttempts int
	// PollInterval 是等待节点结果与就绪状态的轮询间隔，默认 1 秒。
	PollInterval time.Duration
	// IdleCheckInterval 是空闲休眠检查的间隔，默认 1 分钟（需求文档 §5.3.1）。
	IdleCheckInterval time.Duration
	// DrainV2Only 开启回滚排空模式：仅启动 QueueOperationV2 worker，不注册周期清扫也不消费 default 队列。
	DrainV2Only bool
}

// ReclaimSweeper 对长期未用的实例发提醒并发起回收（M4 R1，由 service 层实现策略判定）。
type ReclaimSweeper interface {
	SweepReclaim(ctx context.Context, now time.Time) error
}

// RuntimeRolloutSweeper reconciles Runtime releases and blocked versions.
type RuntimeRolloutSweeper interface {
	Sweep(ctx context.Context, now time.Time) error
}

// SnapshotScheduler 按生命周期策略创建定时快照并回收多余的定时快照（M5 P1）。
type SnapshotScheduler interface {
	SweepSnapshots(ctx context.Context, now time.Time) error
}

// TenantPurger 清除删除宽限期已到的租户（M5 T1）。
type TenantPurger interface {
	SweepDeletions(ctx context.Context, now time.Time) error
}

// BreakGlassSweeper 结束到期的受控访问授权并吊销实例内的会话（M5 B1）。
type BreakGlassSweeper interface {
	Sweep(ctx context.Context, now time.Time) error
}

// SandboxSessionSweeper 在沙箱平台的单次运行上限前计划内重启运行中的实例（M7-5，由 service 层实现）。
type SandboxSessionSweeper interface {
	SweepSessions(ctx context.Context, now time.Time) error
}

// SetSandboxSessionSweeper 设置会话上限前的计划内重启。
func (c *Controller) SetSandboxSessionSweeper(s SandboxSessionSweeper) { c.sandboxSessions = s }

// IdleSweeper 检查空闲的运行中实例并发起休眠。
type IdleSweeper interface {
	SweepIdle(ctx context.Context, now time.Time) error
}

// Controller 推进实例操作。
type Controller struct {
	o Options
	// nodeProvider 是 Options.Nodes 包装的节点型 Provider（未设置 ProviderFor 时所有实例使用它）。
	nodeProvider Provider
	queue        *Queue
	configMu     sync.Mutex
	configByOp   map[string]*configEntry
	// pausedOps 记录本进程已为哪些操作记过"因防火墙暂停"的 Warn 日志：暂停期间每个轮询周期都会经过
	// 暂停检查，只在进入和恢复时各记一次，避免刷屏又不让操作无声地卡住。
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
	imageGC             ImageGCSweeper
	imageBuild          ImageBuildSweeper
	agentArtifacts      AgentArtifactSweeper
	agentArtifactGC     AgentArtifactCollector
	// agentPackages 返回下发给节点的 Agent 制品（PRD §9.7）；为 nil 或返回空时实例使用镜像中的 CLI。
	agentPackages  func(context.Context, sqlc.AgentInstance) ([]provider.AgentPackage, provider.AgentPackageOptions)
	registryAuth   func(context.Context, sqlc.AgentInstance) (*provider.RegistryAuth, error)
	caps           CapabilitySource
	models         ModelSource
	notifier       *notify.Notifier
	hibernateGrace func(context.Context, sqlc.AgentInstance) (time.Duration, error)
}

// ModelSyncSweeper 同步到期的模型网关连接的上游模型列表。
type ModelSyncSweeper interface {
	SweepModelSync(ctx context.Context, now time.Time) error
}

// ModelGatewayOperator 推进模型网关外部连接的异步操作；返回错误时任务重试。
type ModelGatewayOperator interface {
	AdvanceModelGatewayOperation(ctx context.Context, tenantID, operationID string) error
}

// SetModelGatewayOperator 设置模型网关异步操作的执行方。
func (c *Controller) SetModelGatewayOperator(o ModelGatewayOperator) { c.modelGatewayOps = o }

// SetModelSyncSweeper 设置模型目录定期同步。
func (c *Controller) SetModelSyncSweeper(s ModelSyncSweeper) { c.modelSync = s }

// ModelProviderTestSweeper 自动测试开启了 model_provider_auto_test 的租户的模型供应商。
type ModelProviderTestSweeper interface {
	SweepModelProviderTests(ctx context.Context, now time.Time) error
}

// SetModelProviderTestSweeper 设置模型供应商的定期自动测试。
func (c *Controller) SetModelProviderTestSweeper(s ModelProviderTestSweeper) { c.providerTests = s }

// ImageGCSweeper 回收不再被引用的自定义镜像构建产物。
type ImageGCSweeper interface {
	SweepImageGC(ctx context.Context, now time.Time) error
}

// ImageBuildSweeper 派发与清扫自定义镜像构建。
type ImageBuildSweeper interface {
	SweepImageBuilds(ctx context.Context, now time.Time) error
}

// AgentArtifactSweeper 拉取等待中的 Agent 制品（PRD §9.3）。
type AgentArtifactSweeper interface {
	SweepAgentArtifacts(ctx context.Context) error
}

// SetAgentPackageSource 设置下发给节点的 Agent 制品来源（PRD §9.7）：每次下发 Ensure 前调用，
// 返回空时实例使用镜像中的 CLI；来源自己处理错误（只记日志），不阻止启动。
func (c *Controller) SetAgentPackageSource(fn func(context.Context, sqlc.AgentInstance) ([]provider.AgentPackage, provider.AgentPackageOptions)) {
	c.agentPackages = fn
}

// SetAgentArtifactSweeper 设置制品拉取（只在配置了对象存储时注入）。
func (c *Controller) SetAgentArtifactSweeper(s AgentArtifactSweeper) { c.agentArtifacts = s }

// AgentArtifactCollector 回收对象存储中不再被引用的制品对象。
type AgentArtifactCollector interface {
	CollectAgentArtifactObjects(ctx context.Context) (int, error)
}

// SetAgentArtifactCollector 设置制品对象回收（只在配置了对象存储时注入；平台开关关闭时回收器什么也不做）。
func (c *Controller) SetAgentArtifactCollector(g AgentArtifactCollector) { c.agentArtifactGC = g }

// SetImageBuildSweeper 设置构建派发与清扫（只在构建服务开启时注入）。
func (c *Controller) SetImageBuildSweeper(s ImageBuildSweeper) { c.imageBuild = s }

// SetImageGCSweeper 设置构建产物回收（只在 image_build.enabled 且平台仓库启用时注入）。
func (c *Controller) SetImageGCSweeper(s ImageGCSweeper) { c.imageGC = s }

// SetRegistryAuth 设置实例镜像的拉取凭据来源：每次下发 Ensure 前调用，镜像不在平台仓库时返回 nil。
func (c *Controller) SetRegistryAuth(fn func(context.Context, sqlc.AgentInstance) (*provider.RegistryAuth, error)) {
	c.registryAuth = fn
}

// UsageRoller 把原始用量事件按小时汇总。
type UsageRoller interface {
	RollupUsage(ctx context.Context, now time.Time) error
}

// EgressSyncer 把出站策略下发到节点。
type EgressSyncer interface {
	SyncEgress(ctx context.Context, now time.Time) error
	// NotifyEgressExpiry 提醒临时规则即将到期（规则已删除或到期时间已变时什么也不做）。
	NotifyEgressExpiry(ctx context.Context, tenantID, ruleID string, expiresAt time.Time) error
}

// SetSnapshotStorage 设置快照的对象存储与密钥封装。
func (c *Controller) SetSnapshotStorage(s SnapshotStorage) { c.o.Snapshots = s }

// EgressRetrySyncer 由需要尽快重试的出站同步实现（egress=platform 的收紧在 60 秒内生效）：返回非 0 时出站同步任务
// 在这么久之后再次执行（River snooze），期间规则变更放入的同步任务与它合并。
type EgressRetrySyncer interface {
	SyncEgressRetry(ctx context.Context, now time.Time) (time.Duration, error)
}

// SetEgressSyncer 设置出站策略下发。
func (c *Controller) SetEgressSyncer(s EgressSyncer) { c.egress = s }

// NodeSettingsSyncer 把平台的节点设置（镜像回收阈值）下发到在线节点，与出站策略同一个周期任务执行。
type NodeSettingsSyncer interface {
	SyncNodeSettings(ctx context.Context, now time.Time) error
}

// SetNodeSettingsSyncer 设置节点设置的下发。
func (c *Controller) SetNodeSettingsSyncer(s NodeSettingsSyncer) { c.nodeSettings = s }

type configEntry struct {
	opts  ConfigOptions
	ready chan struct{}
	cfg   runtimeagent.ConfigRequest
	err   error
	timer *time.Timer
}

// NewController 创建控制器；队列在 NewQueue 中关联。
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

// configFor returns one configuration snapshot for the configure phase. The
// snapshot stays in memory only so retries do not decrypt keys or repeat the
// useModelProviderKeys audit entry.
func (c *Controller) configFor(ctx context.Context, opID string, inst sqlc.AgentInstance, opts ConfigOptions) (runtimeagent.ConfigRequest, error) {
	c.configMu.Lock()
	if c.configByOp == nil {
		c.configByOp = make(map[string]*configEntry)
	}
	if entry, ok := c.configByOp[opID]; ok && entry.opts != opts {
		// 代换状态变了（例如 Runtime Agent 刚拿到实例证书）：按新的选项重新构建。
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
		// 绑定本次启动 / 重启操作 ID，供 Runtime 在 /v1/drain 原子校验启动轮次（D-126）。
		cfg.RunOpID = opID
		// 平台分配的环境 ID 随每次配置下发，og-init 在（重新）启动 T3 前写入（plan-client-instance-environment §6.2）。
		cfg.Files = append(cfg.Files, runtimeagent.EnvironmentIDFile(envid.ForInstance(inst.ID)))
	}
	c.configMu.Lock()
	entry.cfg, entry.err = cfg, err
	close(entry.ready)
	if c.configByOp[opID] == entry {
		if err != nil {
			delete(c.configByOp, opID)
		} else {
			// shortcut: this process-local snapshot is rebuilt after restart; never persist keys.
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

// forgetStartupPause 清除暂停记录，返回此前是否处于暂停。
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

// next 是一步执行后的去向：结束、等待一段时间后再推进，或立即进入下一步。
type next struct {
	done bool
	wait time.Duration
}

var (
	proceed  = next{}
	finished = next{done: true}
)

func waitFor(d time.Duration) next { return next{wait: d} }

// Advance 推进一个操作，直到操作结束或需要等待（返回 river.JobSnooze）。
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

// redirectStartupForDesiredState gives policy and tenant stop requests priority
// over a queued startup. An Ensure already in flight waits for its result before
// transitioning to Stop (which allocates the next monotonic command attempt via
// BeginOperationCommand), so an in-flight Ensure is settled before stopping.
func (c *Controller) redirectStartupForDesiredState(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (bool, next, error) {
	if inst.DesiredState != "stopped" && inst.DesiredState != "hibernated" {
		return false, next{}, nil
	}
	// 重建在恢复数据之前不能停下：新卷是空的，此时结束会让实例以空数据停在 Stopped。恢复完成后（configure 起）照常转停止。
	if (op.Type == OpRebuild || op.Type == OpRestore) && (op.Phase == phaseEnsure || op.Phase == phaseAwaitEnsure) {
		return false, next{}, nil
	}
	switch op.Phase {
	case phaseSchedule:
		// 启动、唤醒在检查原节点容量（可能正在等待容量）时还没有下发任何指令，直接按期望状态结束。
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

// pauseForUnhealthyFirewall keeps startup operations pending while the node cannot
// enforce the routed-instance firewall. If the container may already have been
// stopped by the Node Agent, recovery restarts from Ensure so configuration is
// only sent to a freshly protected container. Stop and delete phases never call
// this helper and remain available during a firewall incident.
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
		// The command is still in flight. Keep its attempt identity until the
		// guard reports success or failure; resetting now could accept that late
		// result as the response to a different command.
		return true, waitFor(c.o.PollInterval), nil
	}
	if op.Phase == phaseAwaitEnsure && op.NodeResult == "error" &&
		nodeErrorCode(op.NodeError) != ReasonHostFirewallUnhealthy {
		// Provider failures keep their normal retry budget even if a firewall
		// incident is reported at the same time. awaitNode records the failure;
		// the next Ensure phase will then pause on firewall health.
		return false, next{}, nil
	}

	if op.Phase != phaseEnsure {
		phaseAttempts := int32(0)
		if op.Phase == phaseAwaitEnsure {
			phaseAttempts = op.PhaseAttempts
			if phaseAttempts > 0 {
				// The Node Agent may have rejected this Ensure because of the same
				// incident. A safety rejection does not consume the provider budget.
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

// begin 按操作类型选择第一个阶段。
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
		// 节点型目标检查原节点剩余容量，沙箱目标检查所在目标并发上限（D-115：无容量时均等待后重试或超时失败）。
		return c.setPhase(ctx, op, phaseSchedule, 0)
	case OpRestart:
		if !hasNode {
			return c.fail(ctx, op, inst, ReasonNodeRemoved, "the node holding this instance has been removed")
		}
		// 先排空，停止阶段再检查待吊销的会话（sendStop）。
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
		// 归档时已删除计算资源与卷：直接按指定目标重新调度。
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

// pickOwnThenPool 先在各候选构建架构上依次检查租户自有的机器，自有机器都没有容量时再依次检查平台资源池（M6 R）。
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

// schedule 选择节点（需求文档 §6.8.7：项目可用的机器；容量按占用计算资源的实例之和计算）。
// 同一租户的调度串行进行，避免并发创建超出节点容量。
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
		// 规格删除后已有实例保留创建时的资源。已放置的实例只会回到原节点或原沙箱目标，放置时已校验过目标类型，
		// 可以继续启动或重试；未放置的实例没有可依据的目标类型，只能明确失败。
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
			// 使用自定义镜像的实例只调度到能以平台凭据拉取租户镜像的目标（Capabilities.CustomImage，CI2）；沙箱目标按驱动的
			// 能力与架构在 pickSandbox 中过滤（M7-8）。
			if effInst.CustomImageID.Valid && t.Type != "sandbox" && !domain.TargetSupportsCustomImage(t.Type) {
				continue
			}
			level := domain.StrongerSandbox(inst.SandboxLevel, t.MinSandboxLevel)
			if t.TenantID == ids.PoolTenant {
				// 平台资源池由多个租户共享，至少 gVisor（M6 R）；接入时已校验，这里再兜底一次。
				runtimes[t.ID] = domain.SandboxRuntimeFor(domain.PoolSandboxLevel(level))
				poolIDs = append(poolIDs, t.ID)
				continue
			}
			runtimes[t.ID] = domain.SandboxRuntimeFor(level)
			if t.Type == "sandbox" {
				// 沙箱平台的隔离由平台提供（provider-managed）；要求 gVisor 及以上的规格暂不调度过去（§8.8.3 第 7 点）。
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
					// 不由 OpenGent 管理的负载（NodeInfo.external）同样占用节点资源。
					// 正在 schedule 阶段等待容量的实例已由查询排除，不再手工扣减自身，避免并发等待的实例互相阻塞。
					AllocatedCPU: n.AllocatedCpuMillis + external.CPUMillis, AllocatedMemory: n.AllocatedMemoryBytes + external.MemoryBytes,
					SandboxRuntimes: n.SandboxRuntimes, Members: members,
				}
				if op.Type == OpRetry && inst.NodeID.Valid && inst.NodeID.String == n.ID {
					// K8s 重试时上一次失败但尚未退出的实例 Pod 仍计入其所在成员节点的 requested，集群报告不含按实例的绑定归属；
					// 已放置实例的重试只检查集群总量，单节点能否容纳交给集群调度器与 schedule_timeout 判断。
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
		// 提交放置或推进阶段前在固定锁序（先 agent_instances、后 operations）下确认操作尚未收到取消请求，与 CancelOperation 严格串行。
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
		// 启动与唤醒回到原节点或原沙箱目标：节点型目标检查原节点的剩余容量，沙箱目标检查并发限额；节点离线、凭据不健康或运行时不满足时照常下发，
		// 由目标回报结果；封锁只阻止新的放置，不阻止原节点上的实例启动。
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
			_, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: phaseEnsure})
			return err
		}
		// 已放置实例只能回到原节点或原沙箱目标；本地持久卷与已建沙箱不会随重试迁移。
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
				// 自有机器与资源池都没有容量时使用沙箱平台（§8.8.1：自有基础设施是默认形态，沙箱平台应对弹性峰值）。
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
		// 重建期间保持 Rebuilding，恢复数据后才转 Starting。
		if op.Type != OpRebuild {
			if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
				TenantID: inst.TenantID, ID: inst.ID, State: string(domain.StateProvisioning),
			}); err != nil {
				return err
			}
		}
		// 实例放到节点后立即下发出站策略（不等周期任务），容器启动时 Node Agent 即可写入它的规则。
		if c.egress != nil {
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
		// 自有机器没有容量，可用的沙箱目标又都容不下这个规格（M7-1）或规格不符合它们要求的资源配比（第 129 项）：原因码不变，
		// 消息写明超出的上限或配比。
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

// scheduleRetryInterval 是等待容量时重新尝试放置的最长间隔。
const scheduleRetryInterval = 5 * time.Second

// waitForCapacity 在没有容量时保持操作等待（D-115）：期间其他实例停止、休眠或机器接入后，下一次尝试即可放置；从进入调度
// 阶段起超过 ScheduleTimeout 后以 NO_CAPACITY 失败。等待原因写在操作上，客户端据此显示并允许取消。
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

// setWaiting 记录（reason 为空时清除）操作等待容量的原因。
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

// pickSandbox 在沙箱目标中选择凭据健康、未达并发限额的一个（M2 U5）。实例自身与仍在 schedule 阶段等待容量的操作已由查询排除。
// 使用自定义镜像的实例只考虑能运行自定义镜像、且架构与构建相同的目标（M7-8，imageArch 为构建的架构，标准镜像为空）。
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

// nodeOpID 把发送次数编入下发给节点的 operation_id，NodeService 只接受当前这一次发送的结果。
func nodeOpID(op sqlc.Operation, attempt int32) string { return fmt.Sprintf("%s.%d", op.ID, attempt) }

// send 进入等待阶段并经 Provider 下发这一次尝试；下发失败时按重试规则处理。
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
		// 遵循全库统一锁序（agent_instances -> operations）：og_operations_sync_last_ensure_op_trg 会在
		// BeginOperationCommand 更新 operations 时同步更新 agent_instances，先锁实例行可杜绝与 CancelOperation/Act 的 AB/BA 死锁（D-126）。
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
				// 明确证明 Stop 在投递到节点或沙箱平台前被拒绝（或因运行轮次已更换在变更前被围栏拦下），无在途副作用：
				// 仅按当前 updated.Attempts 精确清除标记并允许退回 phaseStop 安全延期/重试（D-126）。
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
			// 同步错误不确定（例如 Gateway 已转发 Stop 给节点但 RPC 回执超时）：保留 await_stop 阶段与 unacked_stop_attempt，
			// 绝不离开 await 阶段（以免迟到回报被丢弃）也绝不提前重开排空门闸（D-126）。
			return waitFor(c.o.PollInterval), nil
		}
		return c.retryOrFail(ctx, updated, inst, sendPhase, ReasonNodeUnavailable, "the node is not connected")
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

// sendEnsureTo 下发 Ensure；快照前启动已停止的实例时使用独立的阶段（之后不下发配置，T3 不启动）。
func (c *Controller) sendEnsureTo(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, sendPhase, awaitPhase string) (next, error) {
	allowCreateData := op.Type == OpCreate && sendPhase != phaseSnapshotEnsure
	if !allowCreateData && op.Type == OpRetry && sendPhase != phaseSnapshotEnsure && !inst.SandboxImage.Valid && inst.ActualState == "" {
		// 创建阶段在放置等待期间超时或被取消后，首次重试仍是从未下发过计算资源的新实例，允许首次建卷；
		// 任何此前已下发过指令或已有快照 / 沙箱记录的实例保持 false，避免数据丢失后创建空沙箱冒充原实例。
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
	// 待生效的 Runtime 版本（:upgrade，M5 V1）与镜像变更（自定义镜像 CI5）在正常启动前写入实例；Provider 发现镜像变化
	// 后重建，持久卷不变。自定义镜像在目标版本上还没有可用构建时保留当前版本与镜像（待生效标记不清除）。
	// 快照前的临时启动不换版本。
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
	// 在登记命令序号（BeginOperationCommand）前完成引导凭据与仓库拉取凭据准备：若准备步骤失败，Provider 从未收到 Ensure，
	// 不递增 attempts，修复配置后 :retry 仍保留首次建卷资格（AllowCreateData=true）。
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
	// 每次启动都为实例签发引导令牌换取实例证书（M2 V1）：没有节点的目标用它建立实例主动隧道（必需），节点型目标用它
	// 访问模型凭据代换端点（D-057；平台未配置注册地址时跳过，实例照常启动）。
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

// imageArch 返回实例自定义镜像构建的架构（amd64、arm64）：自定义镜像按单一架构构建，K8s 目标据此设置 Pod 的
// kubernetes.io/arch 选择器（CI5 与方案的差别第 7 项）。标准镜像（多架构）返回空串。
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

func (c *Controller) sendStop(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if !c.placed(ctx, inst) {
		return c.stopped(ctx, op, inst)
	}
	// 授权撤销可能发生在另一个生命周期操作期间；停止容器前再检查一次持久标记。
	// 取消调度等待或等待调度超时而撤回的 Pod 从未进入配置阶段，保留持久标记待下次启动清理，直接停止释放资源。
	if inst.SessionRevokeVersion > 0 && effectiveWithdrawReason(op, inst) == "" {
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
		// 普通停止/休眠无需调用云沙箱管理 API 读取 CurrentRunID（避免无谓消耗最多 10 秒超时）；
		// 节点型目标直接从本地实例行读取最近 Ensure 操作 ID 用于跨操作围栏（D-126）。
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

// stopTimeout 覆盖下发的完整宽限时间，并为节点回报预留一分钟。
func (c *Controller) stopTimeout(op sqlc.Operation) time.Duration {
	grace := c.o.StopGrace
	if op.StopGraceSeconds.Valid {
		grace = time.Duration(op.StopGraceSeconds.Int32) * time.Second
	}
	return max(c.o.StopTimeout, grace+time.Minute)
}

// SetHibernateGraceSource 设置休眠策略读取函数（组装时注入）。
func (c *Controller) SetHibernateGraceSource(source func(context.Context, sqlc.AgentInstance) (time.Duration, error)) {
	c.hibernateGrace = source
}

func (c *Controller) sendDelete(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	return c.send(ctx, op, inst, phaseDelete, phaseAwaitDelete, func(ctx context.Context, p Provider, attemptID string, fenceSeq uint64) error {
		return p.Delete(ctx, provider.DeleteRequest{AttemptID: attemptID, Instance: instanceRef(inst), FenceSeq: fenceSeq})
	})
}

// awaitNode 等待节点回报本次指令的结果。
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
		// 集群内组件没有写入 og-registry 拉取 Secret 的权限（RBAC 清单未更新）：重试不会成功，直接以明确的原因失败，
		// 消息中带有修复方法（重新执行 RBAC 清单）。只发生在使用自定义镜像的实例上。
		if (retryPhase == phaseEnsure || retryPhase == phaseSnapshotEnsure) && nodeErrorCode(op.NodeError) == provider.CodeRegistrySecretForbidden {
			return c.fail(ctx, op, inst, ReasonRegistrySecretForbidden, op.NodeError)
		}
		// 沙箱平台准备镜像失败（M7-8：VCR 同步、镜像仓库登记、snapshot / 模板构建）：可能是暂时的，按次数重试，用完后以
		// 明确的原因失败。
		if nodeErrorCode(op.NodeError) == provider.CodeImagePrepareFailed {
			return c.retryOrFail(ctx, op, inst, retryPhase, ReasonImagePrepareFailed, op.NodeError)
		}
		// 执行目标等待调度超时（D-115）：新版组件已确认撤回完成时附带 DetailUnschedulableWithdrawn，直接以容量不足结束；
		// 撤回失败（CodeUnschedulableWithdrawFailed）或旧版组件（无已撤回证明，含长诊断截断）一律持久转入停止阶段，
		// 持续重试幂等 Stop 并确认资源已停止或消失后再以容量不足结束，绝不重发 Ensure。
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
				// 仅按当前 op.Attempts 精确清除未决标记：STOP_NOT_DISPATCHED、STALE_STOP 与 ATTEMPT_SUPERSEDED 均在变更前被拒绝；
				// 若更早一次尝试已处于未决态（unacked_stop_attempt < op.Attempts），绝不因本次被拒绝而抹去更早尝试的不确定性（D-126）。
				if cerr := c.clearUnackedAutoStopAttempt(ctx, op.TenantID, op.ID, op.Attempts); cerr != nil {
					return next{}, cerr
				}
			} else if !isDefinitiveRejection && (inst.ActualState == "stopped" || inst.ActualState == "missing") &&
				stopAttemptDetailMatchesOp(inst.ActualDetail, op) {
				// 任意停止阶段（含用户 Stop / Hibernate / Restart 与系统自动重启）在先回报含糊错误（如 TIMEOUT）后，
				// 若节点通过停机终态对账明确确认该尝试已停机，均应直接收敛至 stopped()，绝不在最后一次重试耗尽时误将已停机实例标为 failed（D-126）。
				c.o.Logger.WarnContext(ctx, "ambiguous stop error reconciled via node stopped_attempt tag",
					"instance_id", inst.ID, "operation_id", op.ID, "op_type", op.Type, "node_error", op.NodeError, "actual_detail", inst.ActualDetail)
				return c.stopped(ctx, op, inst)
			} else if op.Type == OpRestart && op.ActorType == "system" && !isDefinitiveRejection {
				if stopped, known, inspErr := c.providerConfirmStopped(ctx, inst); inspErr == nil && known && stopped {
					// 异步 Stop 虽因状态轮询失败等原因回报不确定 error（例如 E2B 接受 /pause 后查状态报错），
					// 但只读探测已明确确认原沙箱进入暂停/停止终态：直接收敛至 stopped() → phaseEnsure（D-126）。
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
		// 最终 OperationResult 因断线丢失时：
		//   - 若对账已报告本次尝试的撤回停止已完成（Stopped: [withdrawn_attempt=<op>.<n>]），直接按容量不足收尾，不再重发 Ensure；
		//   - 若对账报告正在撤回本次尝试（[withdrawing_attempt=<op>.<n>]）或仍处带尝试编号的 Failed unschedulable，立即转入持久停止撤回；
		//   - 旧版组件上报的无标签 Failed: unschedulable 或 Stopped 保留已记录的 WaitingUnschedulable，绝不清空等待依据。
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
				// 已持久化但尚未收到终态回报的异步 Stop（含“持久化后、派发前崩溃”及“派发后回执超时”两种场景）：
				// 1) 若当前 Provider 经只读接口明确确认原沙箱已进入暂停/停止终态，直接收敛至 stopped() → phaseEnsure；
				// 2) 若底层执行端在服务端不按运行代次隔离 Stop（例如 E2B、Daytona、OpenSandbox 均按复用 sandboxID 暂停/停止），
				//    在首笔已派发 Stop 尚未到达终态前绝不叠加第二笔 Stop 与 Ensure，持续留在 await_stop 通过只读探测等待首笔变更收敛（D-126）；
				// 3) 若执行端按运行代次隔离 Stop（Vercel sessionID、已升级 Node Agent / Operator）且活体 Runtime 确认空闲，
				//    通过 AdvanceOperationAwaitAttempt 原子分配全新 AttemptID 补发 Stop 并刷新计时（unacked_stop_attempt 保持首次编号不变）；
				// 4) 其余情况（忙碌、HTTP 错误或不可达且未确认停机）留在 await_stop 等待迟到回报对账，绝不提前回写 running 或重开排空门闸。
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
							// 遵循统一锁序（agent_instances -> operations），避免与 CancelOperation/Act 形成 AB/BA 死锁（D-126）。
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
							// 探测期间已并发抵达 node_result 或阶段/序号已推进：绝不补发重复 Stop，立即重新读取最新状态推进（D-126）。
							return proceed, nil
						}
						// 分配全新的 AttemptID（op.<newAttempt>）补发 Stop，而 holder.unacked_stop_attempt 保持原首次尝试编号不变：
						// 即使本次补发后续返回 STOP_NOT_DISPATCHED，也绝不会清除更早一次未决 Stop 的标记（D-126）。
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
		// 本次操作已派发过 Ensure（例如重启中途期望状态改为 stopped 形成 Stop .1 → Ensure .2 → Stop .3）：
		// 绝不接受 Ensure 之前旧 Stop 留下的标签，严格要求精确匹配当前 op.Attempts（D-126）。
		return int32(n) == op.Attempts
	}
	return int32(n) <= op.Attempts
}

func expectedNodeRunOpID(op sqlc.Operation, inst sqlc.AgentInstance) string {
	// 仅节点/K8s 目标的隧道 Stop 按 op_* 校验容器代次；云沙箱（!inst.NodeID.Valid）使用平台原生 RunID（如 E2B startedAt / Vercel sessionID），
	// 绝不可把 op_* 传给云沙箱驱动（D-126）。
	if !inst.NodeID.Valid {
		return ""
	}
	if op.EnsureDispatched {
		return op.ID
	}
	// 仅绑定实际派发过容器/CR Ensure 的操作 ID（last_ensure_op_id），不读取快照内重配 T3 也会推进的 runtime_run_op_id（D-126）。
	if inst.LastEnsureOpID.Valid && inst.LastEnsureOpID.String != "" {
		return inst.LastEnsureOpID.String
	}
	return ""
}

// handleUnavailableRunIDBeforeStop 处理派发重启 Stop 前无法读取沙箱运行标识的情况（D-126）：
//   - 若存在未决 Stop（unacked_stop_attempt > 0），保持 pending 继续对账绝不提前释放门闸；
//   - 若确认尚未派发过任何 Stop（unacked_stop_attempt == 0），按 MaxAttempts 有界退避并在耗尽后安全延期并释放排空门闸，
//     避免健康 T3 因云端管理 API 故障而永久停留在排空态。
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

// stopDispatchBudget 为异步 Stop 分配严格短于 stopTimeout(op) 的上下文预算，
// 确保旧 Stop 的外部 HTTP 请求在控制面超时恢复或进入 Ensure 之前已被取消，防止迟到 /pause 停掉新运行（D-126）。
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

// retryOrFail 在本阶段尝试次数未用完时退避后重新发送，否则使操作失败。
// 清除（purge）、正在撤回已下发启动的停止阶段，以及仍存在未决 Stop（unacked_stop_attempt > 0）的自动能力重启不会因重试耗尽而放弃：
// 保持重启态与排空门闸绑定直至节点/平台确认停止结果，绝不提前转 failed 并重开排空门闸（D-126）。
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

// ensured 在容器已启动后进入配置阶段。
func (c *Controller) ensured(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if err := c.claimSandboxImage(ctx, inst); err != nil {
		return next{}, err
	}
	// 重建：在新卷上恢复数据后才下发配置。已转 Starting 表示恢复已完成（例如防火墙事件让启动回到 ensure）。
	if op.Type == OpRebuild && inst.State == string(domain.StateRebuilding) {
		return c.setPhase(ctx, op, phaseRestore, 0)
	}
	// 恢复归档：仍为 Provisioning 表示数据尚未恢复（恢复完成时转 Starting）。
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

// claimSandboxImage 记录沙箱目标上实例当前沙箱运行的镜像与 Runtime 版本（第 145 项）：只在沙箱还没有记录时写入（沙箱只在
// 创建时确定镜像，之后的启动只恢复它），实例接口据此判断 :upgrade 的变更是否待重建后生效。不是沙箱目标时不写入。
func (c *Controller) claimSandboxImage(ctx context.Context, inst sqlc.AgentInstance) error {
	if !inst.TargetID.Valid || inst.NodeID.Valid {
		return nil // 没有放置或节点型目标（沙箱目标没有节点）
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

// drainCallTimeout 覆盖 Runtime Agent 等待 T3 排空的上限，并为隧道往返留出余量。
const drainCallTimeout = runtimeagent.DrainTimeout + 15*time.Second

type autoRestartVerifyOutcome uint8

const (
	autoRestartVerifyNone autoRestartVerifyOutcome = iota
	autoRestartVerifyReady
	autoRestartVerifyDeferred
	autoRestartVerifyRetry
)

// drainBeforeStop 在停止容器前让 T3 排空（需求文档 §5.3.2 第 2 步，M3 R6）：拒绝新的 run，等待在途副作用提交。
// 普通停止/休眠/手动重启尽力而为（Runtime Agent 不可达、排空失败或超时只记录 Warn，随后照常停止）；
// 平台为清理能力凭据自动发起的 OpRestart 则在停机前（以及每次 sendStopCommand 恢复/重试下发 Stop 前）保留持有者记录，
// 重新以原 holder 与 run_op_id 确认 T3 排空门闸有效且无活跃回合，发现新回合或未收敛时原子回退 running、保留重启标记并释放门闸（D-126）。
func (c *Controller) drainBeforeStop(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if op.Type == OpRestart && op.ActorType == "system" {
		outcome, n, err := c.verifyAutoCapabilityRestartBeforeStop(ctx, op, inst, phaseDrainBeforeStop)
		if err != nil || outcome == autoRestartVerifyDeferred || outcome == autoRestartVerifyRetry {
			return n, err
		}
		if outcome == autoRestartVerifyReady {
			// 保留 capability_drain_holders 记录直至节点确认旧容器已停止（stopped()），确保在 phaseStop 崩溃恢复或重试时仍能复核活跃度。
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
	// 仅在租户/管理员已将期望状态改为非 running 时放行无条件停止；绝不因过期的 inst.ActualState=stopped/missing 跳过活体复核，
	// 防止节点心跳滞后时直接下发 Stop 中断已恢复并正在执行活跃回合的 T3（D-126）。
	if inst.DesiredState != "running" {
		return autoRestartVerifyNone, next{}, nil
	}
	if holderRow.UnackedStopAttempt > 0 {
		// 存在结果尚不确定的已派发 Stop（例如异步回报了不确定 error 后回到 phaseStop）：
		// 1) 节点对账已带本次 Stop 尝试确认标签（Stopped: [stopped_attempt=<op>.<n>]）-> 直接收敛至 stopped()；
		// 2) Provider 明确确认原沙箱已停 -> 重发幂等 Stop 收敛；
		// 3) 活体 Runtime 确认仍在运行、已排空且空闲 -> 安全重试 Stop；
		// 4) 其余情况（忙碌、HTTP 502、不可达且未确认停机）绝不下发 Stop，也绝不提前回写 running 或重开排空门闸（D-126）。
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

	// 首次派发 Stop 前再次核验目标仍具备服务端代次隔离/持久确认能力（防御排队后节点滚动降级为 durable_stop_ack=false 或无代次围栏的沙箱，D-126）。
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
		// 先前至少派发过一次 Stop（op.Attempts > 0）且排空遭遇非 HTTP 传输层不可达：
		// 1) 先探测活体 Activity：若 Runtime Agent 实际可达（返回活动或 HTTP 响应），容器仍在运行，走下方安全延期而非下发 Stop；
		// 2) 若 Runtime 确实不可达，仅在当前 Provider 通过 StopStateInspector 明确确认实例已暂停/停止/不存在时，
		//    走丢失确认恢复路径重发幂等 Stop 以收敛至 stopped() → phaseEnsure；
		// 3) 其余状态未知或 Provider 报告仍运行的情况，保持 restarting 并退避重试探测，绝不盲目下发 Stop 也不误写 running（D-126）。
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

// drainRuntime 尽力排空 T3（见 drainBeforeStop），结果只记录日志。
func (c *Controller) drainRuntime(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) {
	// 节点已报告容器停止或不存在（例如对意外退出的实例做恢复重启）时没有可排空的 T3，不等待隧道超时。
	if inst.ActualState == "stopped" || inst.ActualState == "missing" {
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

// revokePendingSessions 消费授权撤销留下的实例级标记。停止前暂时不可达时保留标记并继续停止；
// 启动时则必须在 T3 配置与就绪前成功清理，避免持久卷中的旧会话在权限恢复后被复用。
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
			// 远端调用期间又发生了授权变化；保留较新的版本并再次执行，不能用旧结果覆盖它。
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
		return waitFor(2 * c.o.PollInterval), nil
	}

	attempt := op.PhaseAttempts + 1
	c.o.Logger.WarnContext(ctx, "revoke runtime sessions before stop", "instance_id", inst.ID, "attempt", attempt, "error", err)
	if int(attempt) >= c.o.MaxAttempts {
		// 权限已由控制面拒绝；继续释放计算资源，并让持久标记在下次启动前强制清理旧会话。
		c.o.Logger.ErrorContext(ctx, "runtime sessions remain pending revocation after stop", "instance_id", inst.ID)
		return c.setPhase(ctx, op, phaseStopWithPendingRevoke, 0)
	}
	if _, setErr := c.setPhase(ctx, op, phaseRevokeBeforeStop, attempt); setErr != nil {
		return next{}, setErr
	}
	return waitFor(min(time.Duration(1<<min(attempt, 6))*time.Second, time.Minute)), nil
}

// configure 向 Runtime Agent 下发配置并启动 T3 Runtime。容器刚启动时 Runtime Agent 可能尚未监听，失败后重试，
// 直到超过就绪时限。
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
		return waitFor(2 * c.o.PollInterval), nil
	}
	cfg, err := c.configFor(ctx, op.ID, inst, opts)
	if err != nil {
		return c.fail(ctx, op, inst, ReasonRuntimeNotReady, "could not build the instance configuration")
	}
	// 配置中带有 Skill 与插件包，Runtime Agent 安装插件会调用 Agent 的命令行，给足时间。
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
		return waitFor(2 * c.o.PollInterval), nil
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

// configOptions 询问 Runtime Agent 能否代换模型凭据（D-057）：ready 时不下发 Key；pending（实例证书尚未兑换完成）时稍后
// 重试；平台未配置代换端点或旧版 Runtime 没有这项能力时直接注入。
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
		return ConfigOptions{Substitute: true, UserIsolation: isolation, ModelGateway: st.ModelGateway, MCPGateway: st.MCPGateway, Undrain: st.Undrain, DrainRunID: st.DrainRunID}, true, nil
	case runtimeagent.CredentialProxyPending:
		return ConfigOptions{}, false, nil
	}
	return ConfigOptions{UserIsolation: isolation, Undrain: st.Undrain, DrainRunID: st.DrainRunID}, true, nil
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
	return waitFor(c.o.PollInterval), nil
}

// running 完成创建 / 启动类操作。期间收到停止要求（停用租户等）时紧接着开始停止。
func (c *Controller) running(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	wakeKind := ""
	if op.Type == OpWake && inst.TargetID.Valid {
		wakeKind = c.wakeKindFor(ctx, inst)
	}
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
			return err
		}
		// 原子写入 running 状态与本次运行的环境 ID 待确认标记并放入采集任务，避免先发出携带上一次运行确认结果的中间事件（§6.2）。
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
		// 启动类操作已按新的配置启动 T3：需要重启的模型变更与能力凭据变更均已生效（第 219 项、D-126）。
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

// clearRebuildWarningOnSuccess 在重建成功时清除实例上保存的重建保护结果（t3code#57）。发起重建时已经清除过，这里兜底。
func clearRebuildWarningOnSuccess(ctx context.Context, q *sqlc.Queries, op sqlc.Operation, inst sqlc.AgentInstance, status string) error {
	if op.Type != OpRebuild || status != OpStatusSucceeded {
		return nil
	}
	return q.ClearInstanceRebuildWarning(ctx, sqlc.ClearInstanceRebuildWarningParams{TenantID: inst.TenantID, ID: inst.ID})
}

// stopped 完成停止类操作：停止后为 Stopped，休眠后为 Hibernated；删除（释放计算资源）后保持 DeletePending，
// 等待宽限期到期；重启在停止后继续启动阶段。休眠期间收到停止要求（停用租户等）时紧接着开始停止。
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
				// 节点已确认旧容器停止：在进入 phaseEnsure 拉起新容器前原子删除绑定该重启操作的排空持有者（D-126）。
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

// purged 完成清除：容器与卷已删除。
func (c *Controller) purged(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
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

// fail 使操作失败，并按操作类型更新实例：创建、启动、停止失败时实例转 Failed 并记录原因；
// 删除时释放计算资源失败，实例保持 DeletePending，到期清除时再次删除。
func (c *Controller) fail(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, code, msg string) (next, error) {
	// 手动快照在打包上传期间失败时回到快照前的状态，而不是让实例转 Failed。
	if (op.Type == OpSnapshot || op.Type == OpReclaim) && snapshotCapturePhase(op.Phase) {
		return c.snapshotFailed(ctx, op, inst, code+": "+msg)
	}
	// 重建前快照未完成：当前数据尚未保全，按 D-079 决定失败、拒绝或从已有快照恢复到新卷。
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

// failWith 使操作失败、实例转 Failed；extra 在同一事务中执行（例如发出实例警告）。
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
				// 停止尚未确认时（例如 Stop 重试耗尽或探测超时），原 T3 可能仍在运行并处于排空状态：
				// 绝不删除 holder，而是将其转为待释放并在同一事务中入队补偿释放任务，直至确认释放、停止或启动轮次变化（D-126）。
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

// Purge 在删除宽限期到期后开始清除实例（需求文档 §5.3.5）。撤销删除或期限被推后时什么也不做；
// 释放计算资源的操作仍在进行时稍后再试。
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
		if inst.State != string(domain.StateDeletePending) || (inst.DeleteAfter.Valid && inst.DeleteAfter.Time.After(timeNow())) {
			return nil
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

// Activity 查询实例内的活跃度（Runtime Agent 的 GET /v1/activity，D-030）。
func (c *Controller) Activity(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.Activity, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return c.agent(inst).Activity(ctx)
}

// SendControl 向节点发送控制消息（出站策略等，经 Gateway 的 NodeControlService）。
func (c *Controller) SendControl(ctx context.Context, nodeID string, msg *tunnelv1.ControlMessage) error {
	return c.o.Nodes.Send(ctx, nodeID, msg)
}

// SetCapabilitySource 设置 Skill、MCP 与插件的来源（应用组装时注入）。
func (c *Controller) SetCapabilitySource(s CapabilitySource) { c.caps = s }

// SetModelSource 设置运行中推送的模型网关条目来源（应用组装时注入；为 nil 时模型变更只在启动类操作生效）。
func (c *Controller) SetModelSource(s ModelSource) { c.models = s }

// SetNotifier 设置控制器发送站内通知（如能力重启提醒与旧版 Runtime 升级提示）使用的通知器。
func (c *Controller) SetNotifier(n *notify.Notifier) { c.notifier = n }

// syncCapabilities 推送运行中实例的能力配置；收集失败并返回，使 River 重试。
func (c *Controller) syncCapabilities(ctx context.Context, tenantID, instanceID string) error {
	if c.caps == nil {
		return nil
	}
	if instanceID == "" {
		// 每个实例独立获得完整超时与重试预算，慢实例不会阻塞同租户的后排实例；
		// 同时扫出待释放或滞留的条件排空持有者（含已停止或已重启实例的孤立记录），不依赖能力推送是否成功（D-126）。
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
	// 先调度本实例已登记待释放或滞留的条件排空持有者：即使后续 GET /v1/status、能力构建或 PUT /v1/capabilities
	// 持续失败（如 503），释放任务仍可通过独立 River 通道释放原 holder，绝不因能力推送出错而遗留排空门闸（D-126）。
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
			// 晚到的旧序号热同步已被 og-init 忽略：不得据此覆写或清空已应用的重启状态（D-126）。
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

// applyCapabilitySyncResult 在单个实例行锁事务内原子校验启动轮次与同步版本（caps.Revision），单调推进
// capability_sync_revision 与 mcp_gateway_unsupported_servers，并据此决定重启标记与自动清理重启（D-126）：
//   - 若实例已重启进入新的启动轮次（environment_id_run_op_id 变化）或收到乱序旧同步版本（revision <= capability_sync_revision），
//     直接忽略，绝不覆写告警集合、不清空有效重启标记、不触发多余重启；
//   - 空集合同样单调推进 capability_sync_revision，防止迟到的非空旧响应回写并重复发通知；
//   - 需要重启且实例当前空闲、未固定（且未触发 24 小时平台重启频率上限）时自动发起 OpRestart，否则标记 capability_restart_required_at 并发出告警与所有者通知。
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
		// 绑定当前实际 T3 排空围栏标识（新控制面启动为 op_*，旧控制面启动为 og-init 生成的 boot:*，均不受 erun_* 重置影响）
		// 与本次同步的唯一排空持有者标识，并在发出 POST /v1/drain 前预写到 capability_drain_holders（D-126）。
		holder = "cap:" + drainRunID + ":" + ids.New(ids.Operation)
		// 网络调用不在数据库行锁事务内进行；先采样活跃度，空闲时条件排空关闭新回合入口并复核最终活跃度。
		// 只要排空失败、未收敛或复核为忙碌/未知，立即仅释放本任务持有的排空门闸并保留重启标记，绝不中断已开始的回合（D-030 / D-126）。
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
		// 若实例在热同步在途期间已重启进入新的 T3 启动轮次，旧轮次的响应必须直接丢弃（跳过 environment_id_rollout 的 erun_* 重置）。
		if !sameCapabilityRunRound(cur, inst) {
			return nil
		}
		// 乱序旧同步版本必须整体拒绝：既不回写告警集合，也不操作重启标记或发起重启。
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
					// 超时清扫任务已在实例行锁下抢占或释放了该 holder，排空门闸可能已重新开放；
					// 绝不沿用先前的空闲采样结果提交 OpRestart，保留重启标记与通知并安全延期（D-126）。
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
					// 投入专用队列 QueueCapabilityAutoRestart，防止滚动升级期间旧版 worker 领取并跳过停机前活跃度复核（D-126）。
					op, _, opErr = BeginCapabilityAutoRestart(ctx, q, tx, c.queue, cur, Actor{System: true})
				} else {
					op, _, opErr = Begin(ctx, q, tx, c.queue, cur, OpRestart, domain.StateRestarting, Actor{System: true}, "")
				}
				if opErr == nil {
					if holder != "" {
						// 与 OpRestart 在同一实例行锁事务内原子将排空持有者移交给本次重启操作（供 drainBeforeStop / sendStopCommand 停机前复核），
						// 与释放任务的 ClaimCapabilityDrainHolderForRelease 严格互斥；回滚则保留原记录供释放（D-126）。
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
			// 事务未创建重启操作（如并发进入 restarting、版本过期、被固定、已有进行中操作，或预写 holder 在先清扫后迟到 DrainFor 中失去所有权）：
			// 一律按原 holder 与启动轮次执行幂等释放，并通过 UPSERT 确保释放失败时仍有持久重试记录（D-126）。
			if rerr := c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, drainRunID, holder, ""); err == nil && rerr != nil {
				err = rerr
			}
		} else {
			// 事务回调内已创建重启操作但 Commit 返回错误：在新事务中先获取与原事务相同的实例行锁，
			// 等待仍在提交中的原事务完成后再查询操作 ID；确认回滚才释放门闸，否则保留 holder 并交由可重试任务继续对账（D-126）。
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

// staleCapabilityDrainHolderAge 是未标记 release_requested_at 的预写持有者被视为进程异常滞留前的保护窗口，
// 远大于单次条件排空超时，避免误释放仍在正常推进的并发任务持有者。
const staleCapabilityDrainHolderAge = drainCallTimeout + 2*time.Minute

// conditionalDrainForCapabilityRestart 在发起能力变更自动重启前执行持有者隔离的条件排空：
// 先快速采样活跃度；空闲时先预写 capability_drain_holders，再调用 POST /v1/drain?holder=... 关闭新回合入口并等待副作用收敛，
// 随后复核最终活跃度。任何环节发现忙碌、状态未知、排空失败或未收敛时，立即标记待释放并尝试释放本任务 holder（失败时保留预写记录并入队重试，D-126）。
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
		// Runtime 原子校验启动轮次未通过（实例已重启进入新轮次或尚未以新轮次配置）：
		// Runtime 未修改排空门闸，直接清除预写记录即可，绝不干扰新实例接收回合（D-126）。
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

// checkRestartOperationPersisted 在新事务中先获取与原重启事务相同的实例行锁（LockInstance），
// 保证与仍在执行 COMMIT（含延迟触发器）的原事务互斥串行后再查询操作 ID（D-126）。
// 行锁等待超时或数据库不可达时返回 known=false，绝不把在途 COMMIT 误判为已回滚。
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

// isConfirmedPostgresRollback 仅对 PostgreSQL 明确证明服务端已中止事务的 SQLSTATE 返回 true，
// 排除 40003（statement_completion_unknown）及连接/管理中断类错误（D-126）。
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

// scheduleCapabilityDrainHoldersForDrain 在 DrainV2Only 回滚排空模式下扫描 capability_drain_holders：
// 1) 已标记待释放、滞留到期或对应重启操作已结束的记录立即补调度至 QueueCapabilityAutoRestart；
// 2) 尚未到期的预写记录不提前干扰，返回距最早到期时刻与轮询上限的较小值供回滚循环准时唤醒调度；
// 3) 表中无任何记录时不插入任何 River 任务（D-126）。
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

// reconcilePendingCapabilityDrainHolders 清扫本实例预写表中待释放或滞留的条件排空持有者（D-126）：
// 在能力构建与 PUT /v1/capabilities 之前执行，即便先前 503 与补偿队列入队同时失败、且后续能力推送仍持续失败，
// 只要队列恢复即可复用原 holder 与 run_op_id 通过独立补偿任务完成释放。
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

// reconcileCapabilityDrainRelease 持久重试释放指定启动轮次的条件排空持有者（或先通过实例行锁对账未知的重启提交结果），
// 与重启事务在实例行锁下严格竞争同一条 capability_drain_holders 记录：只有先声明释放所有权的一方才会解除门闸，
// 已被活跃自动能力重启认领的持有者保留给 drainBeforeStop 停机前复核，直至释放确认、重启完成或实例离开原启动轮次（D-126）。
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
						// 活跃自动能力重启已原子认领该 holder：保留记录供 drainBeforeStop 停机前复核，绝不提前释放或删除。
						return nil
					}
					// commit-unknown 场景中重启操作已确认持久化：保留 Runtime 排空门闸并清理冗余释放记录。
					return q.DeleteCapabilityDrainHolder(qctx, sqlc.DeleteCapabilityDrainHolderParams{TenantID: args.TenantID, Holder: args.Holder})
				case OpStatusSucceeded:
					// 重启操作已成功完成（旧容器已重启）：直接删除残留记录，绝不触碰新 T3。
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
			// 仍存在结果未决的已派发 Stop：在实例离开原启动轮次或确认停机之前，绝不解除排空门闸或释放该持有者（D-126）。
			return nil
		}
		// 在实例行锁下原子声明释放所有权并写入本次释放唯一 release_token：
		// 一旦提交，迟到的 applyCapabilitySyncResult 无法认领该 holder，且本轮迟到的 204 也绝不会误删后续新一轮补偿写入的记录。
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

// directSecretMCPEnvKeys 返回能力快照中通过直连模式向实例下发的所有密钥请求头元数据键（排序去重，永不返回 nil，不含任何密钥明文）。
// 每条键包含 MCP ID、平台生成的环境变量名（OG_MCP_*）与密钥版本引用（secret_id@updated_at），因此无论切换为 Gateway、
// 移除同一 MCP 的部分密钥请求头、更换/轮换密钥或重命名 MCP，旧版 Runtime（不会上报 restart_required）均可被精确识别；
// 而从未下发过直连密钥头的干净旧版实例（tracked=true 且集合为空）绝不会因跳过 Gateway MCP 而误触发重启（D-126）。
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

// runtimeRunOpID 返回与当前正在运行的 T3 进程绑定的启动操作 ID（op_*，D-126）：
//   - 优先读取 agent_instances.runtime_run_op_id（由迁移回填、configure 写入并由数据库触发器在新旧控制面推进
//     environment_id_run_op_id 为任意 op_* 时同步更新，且在 SetEnvironmentIDRollout("complete") 写入 erun_* 时保持不变）；
//   - 若实例曾未跟踪直连 MCP 交付（delivered_direct_mcp_run_op_id 为空或不匹配），只要 runtime_run_op_id（或当前 op_*）
//     明确指向正在运行的 T3 启动操作，空闲后仍可安全通过 Runtime 的 run_op_id 校验完成一次性清理重启；
//   - 若实例完全缺少可验证的 op_* 启动轮次（例如迁移前已处于 erun_* 且未再启动），返回空串以保留对未知轮次的保护。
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

// effectiveDrainRunID 返回发往 Runtime /v1/drain 的围栏标识（D-126）：
// 若旧版控制面在混部期间启动了新版 Runtime（未下发 run_op_id），og-init 会为该次 T3 启动生成唯一的 boot:* 标识并通过
// GET /v1/status 透出，此时优先使用该 boot:* 围栏使旧控制面启动的实例空闲后也能完成一次性凭据清理重启；
// 其余场景使用绑定实际启动操作的 runtimeRunOpID（op_*）。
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
	// 两侧均缺少可信 T3 启动 ID（runtime_run_op_id 为空）时：
	// 若 environment_id_run_op_id 不同（例如旧 erun_* 快照 vs 重启后新行或 NULL），一律丢弃；
	if cur.EnvironmentIDRunOpID.Valid != snap.EnvironmentIDRunOpID.Valid ||
		cur.EnvironmentIDRunOpID.String != snap.EnvironmentIDRunOpID.String {
		return false
	}
	if cur.EnvironmentIDRunOpID.Valid && cur.EnvironmentIDRunOpID.String != "" {
		return true
	}
	// 两侧均早于 environment_id 迁移（runtime_run_op_id 与 environment_id_run_op_id 均为空）：
	// 仅在实例未发生状态变更（state_changed_at 不变）时确认属于同一存活轮次，
	// 既保留重启警告与手动恢复信号，也拒绝任何跨重启的过期响应（D-126）。
	return cur.StateChangedAt.Time.Equal(snap.StateChangedAt.Time)
}

// directMCPDeliveryTracked 报告实例当前的交付快照是否精确绑定到当前 T3 启动轮次（D-126）。
// 升级前已运行（NULL）或回滚期间被旧版控制面重新启动的实例均返回 false；environment_id_rollout 重置为 erun_* 不影响已跟踪状态。
func directMCPDeliveryTracked(inst sqlc.AgentInstance) bool {
	runOp := runtimeRunOpID(inst)
	return runOp != "" &&
		inst.DeliveredDirectMcpRunOpID.Valid &&
		inst.DeliveredDirectMcpRunOpID.String == runOp
}

// hasStaleDirectMCP 判定运行中实例是否可能残留旧直连 MCP 凭据：
// - tracked == false 表示本次启动的交付历史未知（升级前已运行或回滚期间由旧控制面重启），对不会上报移除凭据的旧版 Runtime（legacyRuntime）需要一次性清理重启；
// - tracked == true 时对比本次启动记录的密钥请求头元数据键集合，只要任意已下发键在当前快照中消失即判定为残留。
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

// emitMCPGatewayUnsupportedTx 在调用方事务中原子发出 mcp_gateway_unsupported 实例警告与所有者站内通知；
// 任一写入失败均返回错误，确保与 mcp_gateway_unsupported_servers 列更新同生共死，不留下误判的“已报告”状态（D-126）。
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

// pushModelsWithOptions 把模型网关的模型列表推送到运行中的实例（与能力同步同一任务，路由组、连接、目录、账户与租户策略的变更都会
// 放入该任务，另有 15 分钟的周期对账）。Runtime Agent 只在模型列表变化、进程环境不变时更新 T3 设置，T3 把新列表推送给
// 已连接的客户端；协议增减等需要重启的变更返回 restart_required，在下一次启动类操作生效。旧版 Runtime Agent 不支持时跳过。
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
		"restart_required", res.RestartRequired, "models_trimmed", res.ModelsTrimmed)
	return c.handleModelRestart(ctx, inst, res.RestartRequired)
}

// handleModelRestart 按租户策略 model_gateway_restart_changes 处理需要重启才能生效的模型变更（第 219、220、239 项）：on_next_start
// （默认）只记日志、不写库；warn 第一次标记实例时给所有者发实例警告 model_restart_required；idle_restart 标记后在实例空闲时重启
// （RestartIfIdle，审计 restartInstanceForModelChange）——不空闲时等下一次推送（周期对账 15 分钟或下一次模型变更）再检查。
// Runtime Agent 不再报告需要重启时清空标记。平台为模型变更重启同一实例至多每 domain.ModelPlatformRestartInterval（24 小时）一次
// （第 327 项）：间隔内重启后仍报告需要重启时改为按 warn 提醒一次并写审计（原因 restart_limit）。idle_restart 还要求实例内没有活动（进行中的回合、待处理的权限确认、终端前台进程、
// 打开的 IDE；读取失败或未知按活跃处理，与空闲休眠相同，D-030）：成员关闭浏览器后回合仍在运行时 last_active_at 不前移。
func (c *Controller) handleModelRestart(ctx context.Context, inst sqlc.AgentInstance, restartRequired bool) error {
	if !restartRequired {
		if !inst.ModelRestartRequiredAt.Valid {
			return nil
		}
		return c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
			return q.ClearInstanceModelRestartRequired(ctx, sqlc.ClearInstanceModelRestartRequiredParams{TenantID: inst.TenantID, ID: inst.ID})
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
				// 重启上限（第 327 项）：间隔内已由平台重启过仍报告需要重启，改为按 warn 提醒一次（每个标记一次），并写审计说明原因。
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

// SetUsageRoller 设置用量小时汇总（应用组装时注入）。
func (c *Controller) SetUsageRoller(r UsageRoller) { c.usage = r }

// SetIdleSweeper 设置空闲休眠检查（应用组装时注入，避免 lifecycle 依赖 service）。
func (c *Controller) SetIdleSweeper(s IdleSweeper) { c.idle = s }

// SetSnapshotScheduler 设置定时快照（应用组装时注入）。
func (c *Controller) SetSnapshotScheduler(s SnapshotScheduler) { c.snapshotSched = s }

func (c *Controller) sweepSnapshots(ctx context.Context) error {
	if c.snapshotSched == nil {
		return nil
	}
	return c.snapshotSched.SweepSnapshots(ctx, timeNow())
}

// SetTenantPurger 设置租户清除（应用组装时注入）。
func (c *Controller) SetTenantPurger(p TenantPurger) { c.tenantPurger = p }

func (c *Controller) sweepTenantDeletions(ctx context.Context) error {
	if c.tenantPurger == nil {
		return nil
	}
	return c.tenantPurger.SweepDeletions(ctx, timeNow())
}

// SetBreakGlassSweeper 设置受控访问到期回收（应用组装时注入）。
func (c *Controller) SetBreakGlassSweeper(s BreakGlassSweeper) { c.breakGlass = s }

func (c *Controller) sweepBreakGlass(ctx context.Context) error {
	if c.breakGlass == nil {
		return nil
	}
	return c.breakGlass.Sweep(ctx, timeNow())
}

// SetReclaimSweeper 设置长期未用回收检查（应用组装时注入）。
func (c *Controller) SetReclaimSweeper(s ReclaimSweeper) { c.reclaim = s }

// sweepReclaim 执行一次回收检查；没有注入检查器时什么也不做。
func (c *Controller) sweepReclaim(ctx context.Context) error {
	if c.reclaim == nil {
		return nil
	}
	return c.reclaim.SweepReclaim(ctx, timeNow())
}

// sweepIdle 执行一次空闲休眠检查；没有注入检查器时什么也不做。
func (c *Controller) sweepIdle(ctx context.Context) error {
	if c.idle == nil {
		return nil
	}
	return c.idle.SweepIdle(ctx, timeNow())
}

// IssuePairing 经实例内 Runtime Agent 签发一次性配对凭据（:connect，需求文档 §7.3）。凭据不写日志。
func (c *Controller) IssuePairing(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.Pairing, error) {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return runtimeagent.Pairing{}, errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return c.agent(inst).IssuePairing(ctx)
}

// ErrIDEOptionsUnsupported 表示租户的 IDE 设置不是默认值，而实例的 Runtime Agent 不支持这些设置（旧版不报告 ide_options）：
// 不启动 code-server，以免以更宽的默认设置运行。
var ErrIDEOptionsUnsupported = errors.New("the instance runtime does not support the tenant's IDE settings")

// StartIDE 经 Runtime Agent 让实例内的 og-init 启动 code-server（M6 C17），返回它的回环端口。og-init 最多等待 30 秒端口就绪。
// opts 是租户安全策略中的 IDE 设置；不是默认值时先确认 Runtime Agent 支持（GET /v1/status 的 ide_options）。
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

// IssueBreakGlassPairing 经 Runtime Agent 签发受控访问的只读配对凭据（需求文档 §7.3，M5 B1）。返回的范围超出请求时
// （实例上的 Runtime Agent 过旧，忽略了范围）或没有声明范围时报错，不把无法确认只读权限的凭据交给调用方。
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

// RevokeBreakGlassSessions 吊销实例内带该标签的受控访问会话（到期或吊销后，尽力而为）。
func (c *Controller) RevokeBreakGlassSessions(ctx context.Context, inst sqlc.AgentInstance, label string) error {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return nil // 没有运行位置的实例上没有会话
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := c.agent(inst).RevokeLabeledSessions(ctx, label)
	return err
}

// RevokeRuntimeSessions 吊销运行中实例内的全部 T3 会话（`:revoke-sessions`），返回吊销数量。
func (c *Controller) RevokeRuntimeSessions(ctx context.Context, inst sqlc.AgentInstance) (int, error) {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return 0, errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return c.agent(inst).RevokeSessions(ctx)
}

// RuntimeLogs 经 Runtime Agent 读取运行中实例的系统日志缓冲（`GET /instances/{id}/logs`），对所有执行目标相同。
func (c *Controller) RuntimeLogs(ctx context.Context, inst sqlc.AgentInstance, tail int) (runtimeagent.LogTail, error) {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return runtimeagent.LogTail{}, errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return c.agent(inst).Logs(ctx, tail)
}

// SetRuntimeRolloutSweeper injects Runtime release reconciliation.
func (c *Controller) SetRuntimeRolloutSweeper(s RuntimeRolloutSweeper) { c.runtimeRollout = s }

func (c *Controller) sweepRuntimeRollouts(ctx context.Context) error {
	if c.runtimeRollout == nil {
		return nil
	}
	return c.runtimeRollout.Sweep(ctx, timeNow())
}

// SelfCheck runs the instance checks through the Runtime Agent's platform-only endpoint.
func (c *Controller) SelfCheck(ctx context.Context, inst sqlc.AgentInstance) ([]runtimeagent.Check, error) {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return nil, errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	return c.agent(inst).SelfCheck(ctx)
}

// RuntimeVerificationSweeper advances platform-run Runtime verification.
type RuntimeVerificationSweeper interface {
	SweepVerifications(context.Context, time.Time) error
}

// SetRuntimeVerificationSweeper injects the verifier at application assembly time.
func (c *Controller) SetRuntimeVerificationSweeper(s RuntimeVerificationSweeper) {
	c.runtimeVerification = s
}
