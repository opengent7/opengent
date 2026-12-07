// Package app 负责各组件的依赖组装与启动（手动注入，不使用 DI 框架）。
package app

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/modelgateway/catalog"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/tunnel"
	"github.com/opengent7/opengent/server/internal/version"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/auth/idp"
	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/gateway"
	apphttp "github.com/opengent7/opengent/server/internal/http"
	"github.com/opengent7/opengent/server/internal/http/handler"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/instancetunnel"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/node"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2b"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/opensandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel"
	"github.com/opengent7/opengent/server/internal/pubsub"
	"github.com/opengent7/opengent/server/internal/ratelimit"
	"github.com/opengent7/opengent/server/internal/registry"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// RunServer 启动控制面，阻塞直到 ctx 取消后完成优雅关闭。
func RunServer(ctx context.Context, cfg *config.Server, logger *slog.Logger) error {
	ctx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	// 应用角色由迁移创建，必须先迁移再打开切换到该角色的连接池。
	if cfg.Database.MigrateOnStart {
		if err := store.Migrate(ctx, cfg.Database.URL, logger); err != nil {
			return err
		}
	}
	db, err := store.Open(ctx, cfg.Database.URL, cfg.Database.MaxConns, cfg.Database.AppRole)
	if err != nil {
		return err
	}
	defer func() {
		cancelRun()
		db.Close()
	}()

	built, err := BuildServer(ctx, cfg, db, auth.DefaultArgon2Params, logger)
	if err != nil {
		return err
	}
	defer built.Bus.Close()
	// 注册服务退出（例如监听被关闭）时进程随之退出，由进程管理器重启，避免 HTTP 健康而节点无法接入。
	var enrollErr <-chan error
	if cfg.Tunnel.EnrollListenAddr != "" {
		stop, errc, err := serveEnrollment(cfg, built, logger)
		if err != nil {
			return err
		}
		defer stop()
		enrollErr = errc
	}
	if err := built.Lifecycle.Runner.Start(ctx); err != nil {
		return fmt.Errorf("start lifecycle workers: %w", err)
	}
	go pruneEvents(ctx, built.DB, logger)
	go built.K8sAPI.Run(ctx)
	go built.SandboxRenewer.Run(ctx)
	go reapplyEgressOnStartup(ctx, built.Targets, logger)
	srv := &http.Server{
		Addr:              cfg.HTTP.Addr,
		Handler:           built.Handler,
		ReadHeaderTimeout: cfg.HTTP.ReadTimeout,
	}
	errCh := make(chan error, 1)
	go func() {
		logger.InfoContext(ctx, "http server listening", "addr", cfg.HTTP.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	return waitServerShutdown(ctx, srv, cfg.HTTP.ShutdownTimeout, built.Lifecycle.Runner.Stop, errCh, enrollErr, logger)
}

// waitServerShutdown drains HTTP and lifecycle workers before RunServer cancels their context.
func waitServerShutdown(ctx context.Context, srv *http.Server, timeout time.Duration,
	stopWorkers func(context.Context) error, httpErr, enrollErr <-chan error, logger *slog.Logger,
) error {
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		if err := stopWorkers(stopCtx); err != nil {
			logger.Warn("stop lifecycle workers", "error", err)
		}
	}()
	var runErr error
	select {
	case err := <-httpErr:
		if err != nil {
			runErr = fmt.Errorf("http server: %w", err)
		}
	case err := <-enrollErr:
		runErr = fmt.Errorf("node enrollment: %w", err)
	case <-ctx.Done():
	}
	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	return errors.Join(runErr, shutdownHTTP(shutdownCtx, srv))
}

// egressReapplyDelay 是控制面启动后到自动重新下发出站规则的等待（让节点、隧道与驱动先就绪）。
const egressReapplyDelay = time.Minute

// reapplyEgressOnStartup 在平台设置 egress_reapply_on_startup 打开时（默认关闭，确认事项 106），启动后对 tunnel 方式沙箱目标
// 上的已有沙箱重新下发一次出站规则。
func reapplyEgressOnStartup(ctx context.Context, targets *service.TargetService, logger *slog.Logger) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(egressReapplyDelay):
	}
	if err := targets.ReapplyEgressOnStartup(ctx); err != nil && ctx.Err() == nil {
		logger.WarnContext(ctx, "reapply sandbox egress rules on startup", "error", err)
	}
}

// Server 是组装好的控制面组件。
type Server struct {
	// TenantDomains manages DNS proofs; tests can replace its resolver.
	TenantDomains *service.TenantDomainService
	Handler       http.Handler
	// Nodes 处理节点注册与隧道事件（注册服务与 Tunnel Hub 使用）。
	Nodes *service.NodeService
	// InstanceTunnels 兑换实例引导令牌、校验实例主动隧道（注册服务与 Tunnel Hub 使用）。
	InstanceTunnels *service.InstanceTunnelService
	// CA 是平台内部 CA；为 nil 表示未启用节点接入。
	CA *pki.CA
	// Lifecycle 是实例生命周期控制器。
	Lifecycle *Lifecycle
	// Egress 维护出站规则并同步各类目标的出站策略（含 egress=platform 的原生策略，M7-6；测试中直接驱动同步）。
	Egress *service.EgressService
	// Targets 管理执行目标（测试中注入沙箱平台驱动）。
	Targets *service.TargetService
	// K8sAPI 驱动模式 B 的集群（调和与集群内组件，M2 B2）；RunServer 中运行。
	K8sAPI *service.K8sAPIRunner
	// SandboxRenewer 为单次运行有时长上限的沙箱平台续期（M2 U7）；RunServer 中运行。
	SandboxRenewer *service.SandboxRenewer
	// SandboxSessions 是单次运行上限前的计划内重启（M7-5，由生命周期队列每分钟执行；测试中直接驱动）。
	SandboxSessions *service.SandboxSessionService
	// Bus 是事件广播（PostgreSQL LISTEN/NOTIFY）；RunServer 退出时关闭。
	Bus *pubsub.Postgres
	// DB 用于后台维护任务（事件清理）。
	DB *store.Store
	// Reclaim 是长期未用回收的检查（由生命周期队列周期执行；测试中可直接调用）。
	Reclaim *service.ReclaimService
	// BreakGlass 是受控访问（M5 B1），集成测试直接驱动到期回收。
	BreakGlass *service.BreakGlassService
	// TenantDeletion 是租户删除（M5 T1），集成测试直接驱动清除。
	TenantDeletion *service.TenantDeletionService
	// SnapshotSchedule 是定时快照（M5 P1），集成测试直接驱动检查。
	SnapshotSchedule *service.SnapshotScheduleService
	// ModelSync 是模型目录的定期同步（M6 L），集成测试直接驱动检查。
	ModelSync *service.ModelGatewayService
	// ModelProviders 是模型供应商（第 233 项的定期自动测试由生命周期队列执行，集成测试直接驱动）。
	ModelProviders *service.ModelProviderService
	// RuntimeRollouts is the periodic Runtime release reconciler (also driven directly in tests).
	RuntimeRollouts      *service.RuntimeRolloutService
	RuntimeVerifications *service.RuntimeVerificationService
	// Registry 是平台仓库的控制面侧（构建产物回收、标签，自定义镜像 CI2 / CI4）。
	Registry *service.RegistryService
}

// eventPruneInterval 是清理过期事件的间隔。
const eventPruneInterval = 10 * time.Minute

// pruneEvents 定期删除超过保留期的实例事件、用量（含模型请求账本）与出站拦截记录，直到 ctx 结束。多副本同时执行也无害（删除是幂等的）。
func pruneEvents(ctx context.Context, db *store.Store, logger *slog.Logger) {
	llmUsage := service.NewLLMUsageService(db, logger)
	ticker := time.NewTicker(eventPruneInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := service.PruneRequestState(ctx, db, clock.Real{}.Now()); err != nil {
				logger.WarnContext(ctx, "prune request state", "error", err)
			}
			if n, err := service.PruneEvents(ctx, db, clock.Real{}.Now()); err != nil {
				logger.WarnContext(ctx, "prune instance events", "error", err)
			} else if n > 0 {
				logger.DebugContext(ctx, "pruned instance events", "count", n)
			}
			if n, err := service.PruneUsage(ctx, db, clock.Real{}.Now()); err != nil {
				logger.WarnContext(ctx, "prune usage", "error", err)
			} else if n > 0 {
				logger.DebugContext(ctx, "pruned usage", "count", n)
			}
			if n, err := llmUsage.PruneUsage(ctx, clock.Real{}.Now()); err != nil {
				logger.WarnContext(ctx, "prune model usage", "error", err)
			} else if n > 0 {
				logger.DebugContext(ctx, "pruned model usage", "count", n)
			}
			if n, err := service.PruneEgressBlocks(ctx, db, clock.Real{}.Now()); err != nil {
				logger.WarnContext(ctx, "prune egress blocks", "error", err)
			} else if n > 0 {
				logger.DebugContext(ctx, "pruned egress blocks", "count", n)
			}
			if n, err := service.PruneMCPProxyRequests(ctx, db, clock.Real{}.Now()); err != nil {
				logger.WarnContext(ctx, "prune mcp proxy requests", "error", err)
			} else if n > 0 {
				logger.DebugContext(ctx, "pruned mcp proxy requests", "count", n)
			}
		}
	}
}

// NewServerHandler 组装控制面并返回 HTTP 处理链。
func NewServerHandler(ctx context.Context, cfg *config.Server, db *store.Store,
	argon auth.Argon2Params, logger *slog.Logger,
) (http.Handler, error) {
	s, err := BuildServer(ctx, cfg, db, argon, logger)
	if err != nil {
		return nil, err
	}
	return s.Handler, nil
}

// BuildServer 组装控制面的服务与 HTTP 处理链，并在需要时创建首个超级管理员。
// 集成测试复用它以覆盖与生产一致的组装方式；argon 参数单独传入，便于测试降低开销。
func BuildServer(ctx context.Context, cfg *config.Server, db *store.Store,
	argon auth.Argon2Params, logger *slog.Logger,
) (*Server, error) {
	clk := clock.Real{}
	seed, err := cfg.Auth.SigningKeySeed()
	if err != nil {
		return nil, err
	}
	if seed == nil {
		if !cfg.IsDevelopment() {
			return nil, errors.New("auth.signing_key is required outside development mode")
		}
		logger.WarnContext(ctx, "auth.signing_key is not set; using an ephemeral key, tokens will not survive restarts")
		if seed, err = auth.GenerateSeed(); err != nil {
			return nil, err
		}
	}
	signer, err := auth.NewTokenSigner(seed, cfg.Auth.AccessTokenTTL, clk)
	if err != nil {
		return nil, err
	}
	hasher, err := auth.NewHasher(argon)
	if err != nil {
		return nil, err
	}
	rec := audit.NewRecorder(clk)
	authSvc := service.NewAuthService(db, hasher, signer,
		ratelimit.NewMemory(cfg.Auth.LoginRateLimit, cfg.Auth.LoginRateWindow, clk),
		rec, clk, service.AuthConfig{
			RefreshTokenTTL:    cfg.Auth.RefreshTokenTTL,
			LockoutThreshold:   cfg.Auth.LockoutThreshold,
			LockoutDuration:    cfg.Auth.LockoutDuration,
			RefreshReuseGrace:  cfg.Auth.RefreshReuseGrace,
			NativeRedirectURIs: cfg.Auth.NativeRedirectURIs,
		})

	if err := bootstrapSuperAdmin(ctx, cfg, authSvc, logger); err != nil {
		return nil, err
	}

	tr, err := i18n.New()
	if err != nil {
		return nil, err
	}
	var mailer notify.Mailer
	if cfg.Mail.SMTPAddr != "" {
		if mailer, err = notify.NewSMTPMailer(notify.SMTPConfig{
			Addr: cfg.Mail.SMTPAddr, From: cfg.Mail.From, Username: cfg.Mail.Username, Password: cfg.Mail.Password,
			RequireTLS: cfg.Mail.RequireTLS, Timeout: cfg.Mail.Timeout,
		}); err != nil {
			return nil, err
		}
	} else {
		logger.WarnContext(ctx, "mail.smtp_addr is not set; emails will not be sent")
	}
	notifier := notify.New(mailer, tr, cfg.HTTP.PublicURL)
	masterKey, err := secret.ParseMasterKey(cfg.Secrets.MasterKey)
	if err != nil {
		return nil, err
	}
	box, err := secret.New(masterKey)
	if err != nil {
		return nil, err
	}
	var idempotencyFingerprintKey []byte
	if box.Configured() {
		if idempotencyFingerprintKey, err = box.DeriveKey(apphttp.IdempotencyFingerprintLabel); err != nil {
			return nil, fmt.Errorf("derive idempotency fingerprint key: %w", err)
		}
	} else {
		logger.WarnContext(ctx, "secrets.master_key is not set; storing secrets (e.g. tenant SSO client secrets) is disabled")
	}
	ca, err := loadCA(cfg, logger)
	if err != nil {
		return nil, err
	}
	install := service.InstallInfo{
		Development: cfg.IsDevelopment(),
		PublicURL:   cfg.HTTP.PublicURL, EnrollAddr: cfg.Tunnel.EnrollPublicAddr, HubAddr: cfg.Tunnel.HubPublicAddr,
		ServerName: cfg.Tunnel.ServerName, RegistrationTTL: cfg.Tunnel.RegistrationTokenTTL,
		OperatorChart: cfg.Tunnel.OperatorChart, OperatorChartVersion: version.ChartVersion(version.Version),
		CredentialAddr: cfg.Tunnel.CredentialPublicAddr,
		// 公网中继公布给沙箱的地址（D-080）：沙箱目标选择 platform_entry=relay 时使用。
		Relay: service.PlatformAddrs{
			Enroll: cfg.Tunnel.RelayEntry.EnrollAddr, Hub: cfg.Tunnel.RelayEntry.HubAddr, Credential: cfg.Tunnel.RelayEntry.CredentialAddr,
		},
	}
	if ca != nil {
		install.CAFingerprint = tunnel.CertificateFingerprint(ca.Certificate())
	}
	// 对象存储（D-047）：快照密文等。未配置时快照接口仍可用（不会有带对象的快照）。
	var (
		snapshotObjects service.SnapshotObjects
		snapshotStorage *service.SnapshotStorage
		// artifactObjects 存放 Agent 制品（PRD §9.3）；未配置对象存储时为 nil，拉取与上传返回 UNAVAILABLE。
		artifactObjects service.ArtifactObjects
		// artifactGC 回收不再被引用的制品对象（第 251 项），与 artifactObjects 同时配置。
		artifactGC service.ArtifactObjectCollector
	)
	if o := cfg.ObjectStore; o.Enabled() {
		objects, err := objectstore.New(objectstore.Config{
			Endpoint: o.Endpoint, Secure: o.Secure, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey,
			SecretKey: o.SecretKey, AddressingStyle: o.AddressingStyle, CAFile: o.CAFile, PresignTTL: o.PresignTTL,
		})
		if err != nil {
			return nil, fmt.Errorf("object storage: %w", err)
		}
		snapshotObjects = objects
		artifactObjects = objects
		artifactGC = objects
		if box.Configured() {
			snapshotStorage = service.NewSnapshotStorage(objects, box)
		} else {
			logger.WarnContext(ctx, "secrets.master_key is not set; instance snapshots and rebuilds are disabled")
		}
	}
	providers := service.NewModelProviderService(db, rec, box).WithModelGateway(cfg.ModelGateway.Enabled)
	var credClient *gateway.ConnectionTestClient
	// 供应商与远程 MCP 连通性测试（`:test`）经 Gateway 代换监听的内部端点执行，与模型网关开关无关。
	if cfg.Tunnel.CredentialAddr != "" && ca != nil {
		cert, err := ca.IssuePlatformClient(gateway.ControlPlaneComponent, 90*24*time.Hour)
		if err != nil {
			return nil, err
		}
		credClient = gateway.NewConnectionTestClient(cfg.Tunnel.CredentialAddr, cfg.Tunnel.ServerName, cert, ca)
		providers.WithTester(credClient)
	}
	// G4 之前供应商自己保存的 API Key 迁移为租户级密钥（幂等；之后的版本删除旧列）。
	if n, err := providers.MigrateLegacyKeys(ctx); err != nil {
		return nil, err
	} else if n > 0 {
		logger.InfoContext(ctx, "migrated model provider keys to secrets", "count", n)
	}
	caps := service.NewCapabilityService(db, rec, box, &capability.Fetcher{}, logger.With("component", "capabilities"))
	if credClient != nil {
		caps.SetMCPTester(credClient)
	}
	// 受信签发方（M5 R9）：Runtime 声明 trusted_issuer 时，:connect 由控制面签发连接断言。
	assertions, err := auth.NewAssertionSigner(seed, cfg.HTTP.PublicURL, clk)
	if err != nil {
		return nil, err
	}
	trustedEnv := service.NewTrustedIssuer(db, assertions, nil)
	// MCP 端点（M6 M，D-073）：租户策略开启且 Runtime 支持时注入 T3CODE_MCP_ENDPOINT；所有者经 :mcp-connection 拿断言。
	mcpEndpoints := service.NewMCPEndpointService(db, assertions, rec)
	// 经审核的 ACP Agent（M6 A2，D-074）：租户启用且 Runtime 声明 acp:<key> 时随配置下发，实例内安装固定的制品。
	acpAgents := service.NewACPDelivery(db, cfg.Agents.NPMRegistry, logger.With("component", "acp-agents"))
	// Agent 制品（PRD §9.7，plan-execution-runtime.md 6.1）：生命周期组装后设置（需要目标类型缓存）；为 nil 时不下发。
	var agentPackages *service.AgentPackageDelivery
	// 实例启动时下发的配置：模型供应商与绑定的密钥，加上启用的 ACP Agent（A2）、Skill、MCP 与插件（S2），以及受信签发方。
	instanceConfig := func(ctx context.Context, inst sqlc.AgentInstance, opts lifecycle.ConfigOptions) (runtimeagent.ConfigRequest, error) {
		cfg, err := providers.InstanceConfig(ctx, inst, opts)
		if err != nil {
			return cfg, err
		}
		trusted, err := trustedEnv.Env(ctx, inst)
		if err != nil {
			return cfg, err
		}
		mcpEnv, err := mcpEndpoints.Env(ctx, inst)
		if err != nil {
			return cfg, err
		}
		if len(trusted)+len(mcpEnv) > 0 {
			if cfg.Env == nil {
				cfg.Env = map[string]string{}
			}
			maps.Copy(cfg.Env, trusted)
			maps.Copy(cfg.Env, mcpEnv)
		}
		cfg.ACPAgents, err = acpAgents.InstanceAgentsForConfig(ctx, inst, cfg)
		if err != nil {
			return cfg, err
		}
		if agentPackages != nil {
			cfg.AgentPackages, cfg.AgentPackageSkips = agentPackages.ConfigPackages(ctx, inst)
		}
		cfg.Capabilities, err = caps.InstancePayloadWithOptions(ctx, inst, opts.MCPGateway)
		return cfg, err
	}
	// 实例主动隧道（M2 U3）：为 access=instance-tunnel 的目标签发引导令牌，注册服务兑换令牌签发实例证书。
	instanceTunnels := service.NewInstanceTunnelService(db, clk, install, logger.With("component", "instance-tunnel"))
	modelGateway, gwClient, err := buildModelGateway(cfg, db, ca, rec, box, logger)
	if err != nil {
		return nil, err
	}
	// 模型网关插件目录（plan-model-gateway-plugins.md §6.2）：manifest 与兼容性记录按构建期摘要校验，不一致时拒绝启动（fail closed）。
	// model_gateway.plugin_digest_mismatch=disable_plugin（D-084 第 92 项）时摘要不一致的插件留在目录中、标为 digest_mismatch，
	// 对所有租户停用，并记 Error 日志。
	pluginCatalog, err := catalog.LoadWithPolicy(cfg.ModelGateway.PluginDigestMismatch)
	if err != nil {
		return nil, fmt.Errorf("model gateway plugin catalog: %w", err)
	}
	logPluginIntegrityFailures(logger, pluginCatalog)
	pluginIntegrityFailures := catalog.IntegrityFailures(pluginCatalog)
	modelGateway.WithPluginIntegrityFailures(pluginIntegrityFailures).WithPluginCatalog(pluginCatalog).
		WithBundledBackends(cfg.ModelGateway.BundledSub2APIURLs)
	lc, err := buildLifecycle(cfg, db, ca, rec, instanceConfig, instanceTunnels.BootstrapEnv, logger)
	if err != nil {
		return nil, err
	}
	// 模型目录定期同步（River 周期任务，部署未开启模型网关时什么也不做）。
	modelGateway.WithModelSync(notifier, clk, cfg.ModelGateway.ModelSyncInterval, logger.With("component", "model-sync"))
	lc.Controller.SetModelSyncSweeper(modelGateway)
	lc.Controller.SetModelProviderTestSweeper(providers.WithAutoTest(cfg.ModelProviders.AutoTestInterval, logger.With("component", "model-provider-test")))
	modelGateway.WithBackendCostSync(cfg.ModelGateway.BackendCostSyncInterval)
	lc.Controller.SetBackendCostSweeper(modelGateway)
	// 托管轮换推理 Key（PR E.7）：操作与 River 任务在同一事务中写入，任务经 Gateway 执行轮换。
	modelGateway.WithOperationQueue(lc.Queue)
	lc.Controller.SetModelGatewayOperator(modelGateway)
	// 平台内置镜像仓库（自定义镜像 CI2）：实例拉取凭据、token 接口；构建产物回收只在构建服务开启时运行。
	registrySvc, err := buildRegistry(cfg, db, box, rec, clk, logger.With("component", "registry"))
	if err != nil {
		return nil, err
	}
	if registrySvc.Enabled() {
		lc.Controller.SetRegistryAuth(registrySvc.PullAuthForInstance)
		if cfg.ImageBuild.Enabled {
			lc.Controller.SetImageGCSweeper(registrySvc)
		}
	}
	// 构建服务（CI3）需要平台仓库：产物推送到仓库，没有仓库时视为未开启（:build 返回 503）。
	buildOn := cfg.ImageBuild.Enabled && registrySvc.Enabled()
	if cfg.ImageBuild.Enabled && !buildOn {
		logger.WarnContext(ctx, "image_build.enabled requires the platform registry (registry.enabled); the build service is off")
	}
	customImages := service.NewCustomImageService(db, rec, buildOn)
	nodes := service.NewNodeService(db, rec, clk, lc.Queue, tr, logger)
	targets := service.NewTargetService(db, rec, clk, install, lc.Queue)
	targets.SetK8sCredentials(box)
	targets.SetNotifier(notifier, logger.With("component", "targets"))
	// K8s 凭据告警 custom_image_pull_secret 只影响自定义镜像：构建服务关闭时不通知（告警仍写审计、仍在接口中返回，第 86 项）。
	targets.SetCustomImagesEnabled(buildOn)
	// 构建服务由关闭变为开启时，按平台设置对已存在的 K8s 凭据告警补发一次通知（第 88 项，默认不补发）。
	if n, err := targets.RecordImageBuildService(ctx, buildOn); err != nil {
		logger.WarnContext(ctx, "record image build service state", "error", err)
	} else if n > 0 {
		logger.InfoContext(ctx, "notified existing kubernetes credential warnings after enabling the image build service", "targets", n)
	}
	// 沙箱平台驱动只在通过 Provider 一致性测试后注册（需求文档 §8.8.3 第 8 点；M2 U6 起）。
	lc.Sandboxes.Lookup = targets.SandboxTarget
	lc.NodeProvider.Client = func(ctx context.Context, tenantID, targetID string) (client.Client, error) {
		if !lc.TargetTypes.kubernetes(ctx, tenantID, targetID) {
			return nil, nil
		}
		return targets.K8sAPIClient(ctx, tenantID, targetID)
	}
	// 沙箱平台驱动只在通过 Provider 一致性测试后注册（需求文档 §8.8.3 第 8 点）。实例只能访问
	// Gateway 的注册服务、Tunnel Hub 与凭据代换端点。
	var allow []string
	for _, a := range []string{install.EnrollAddr, install.HubAddr, cfg.Tunnel.CredentialPublicAddr} {
		if a != "" {
			allow = append(allow, a)
		}
	}
	// 平台 API 与 E2B 沙箱地址由租户管理员配置：连接时拒绝云元数据、链路本地等红线地址（含 DNS 重绑定与重定向，AGENTS.md §3.6）；
	// 私有与回环地址照常允许（自托管平台）。
	sandboxHTTP := &http.Client{Transport: egress.GuardTransport(nil, nil)}
	osb := &opensandbox.Driver{Allow: allow, HTTP: sandboxHTTP}
	// E2B 协议（M2 U7，E2B Embed 上通过一致性测试）：模板构建状态记录到目标上。
	// SessionCap：E2B 云（hosting=saas）目标的连续运行上限（默认 24 小时 = Pro，0 表示不限），上限前由控制器计划内重启
	// （M7-5）。自托管目标默认不限，目标的 session_cap 选项覆盖两者（用户待确认第 136 项）。
	e2bd := &e2b.Driver{Allow: allow, HTTP: sandboxHTTP, Templates: targets, PlatformEgress: cfg.Sandbox.E2BPlatformEgress, SessionCap: cfg.Sandbox.E2BSessionCap}
	// Daytona Cloud（M7-3）：snapshot 准备状态记录到目标上；只允许 SaaS，套餐开放 SaaS 沙箱后才能接入。真实账号上的一致性
	// 测试待运行（plan-m7-sandbox-drivers.md "M7-3 实施记录"）。
	dtn := &daytona.Driver{Allow: allow, HTTP: sandboxHTTP, Templates: targets}
	// Vercel Sandbox（M7-4）：Runtime 镜像用目标的 Token 同步到租户的 VCR，同步状态记录到目标上；只允许 SaaS。平台地址只按
	// 域名（SNI）放行，SNI 为 tunnel.server_name。真实账号上的一致性测试待运行（plan-m7-sandbox-drivers.md "M7-4 实施记录"）。
	vcl := &vercel.Driver{Allow: allow, HTTP: sandboxHTTP, ServerName: install.ServerName, Templates: targets, PlatformEgress: cfg.Sandbox.VercelPlatformEgress}
	// 生命周期（Router）与目标管理（凭据校验、能力）使用同一份注册表；新增驱动只在这里登记一次（arch-provider.md"新增沙箱驱动"）。
	drivers := map[string]sandbox.Driver{
		domain.SandboxDriverOpenSandbox: osb, domain.SandboxDriverE2B: e2bd, domain.SandboxDriverDaytona: dtn,
		domain.SandboxDriverVercel: vcl,
	}
	targetDrivers := make(map[string]service.SandboxDriver, len(drivers))
	for name, d := range drivers {
		lc.Sandboxes.Drivers[name] = d
		targetDrivers[name] = d
	}
	targets.SetSandboxDrivers(targetDrivers)
	// 续期：E2B 与 Vercel 的单次运行有时长上限（续期到会话上限为止；上限前的计划内重启见 SandboxSessionService，M7-5）。
	renewer := service.NewSandboxRenewer(db, []string{domain.SandboxDriverE2B, domain.SandboxDriverVercel}, lc.Sandboxes.Renew, logger.With("component", "sandbox-renew"))
	images := service.K8sComponentImages{Operator: cfg.Tunnel.K8sOperatorImage, Egress: cfg.Tunnel.K8sEgressImage}
	if images.Operator == "" {
		images.Operator = "registry.cn-hangzhou.aliyuncs.com/opengent/operator:" + version.Version
	}
	if images.Egress == "" {
		images.Egress = "registry.cn-hangzhou.aliyuncs.com/opengent/egress:" + version.Version
	}
	k8sAPI := service.NewK8sAPIRunner(targets, images, cfg.Lifecycle.ScheduleTimeout, logger.With("component", "k8s-api"))
	pairing := service.NewTrustedIssuer(db, assertions, lc.Controller)
	instances := service.NewInstanceService(db, rec, clk, lc.Queue, service.ConnectOptions{
		Pairing: pairing, EnvDomain: cfg.HTTP.EnvDomain, EnvScheme: cfg.HTTP.EnvScheme, EnvPort: cfg.HTTP.EnvPort,
		PreviewDomain: cfg.HTTP.PreviewDomain, IDE: lc.Controller, Sessions: lc.Controller, Logs: lc.Controller,
		SandboxRenew: func(ctx context.Context, inst provider.Instance) error {
			if lc.TargetTypes.typeOf(ctx, inst.TenantID, inst.TargetID) != "sandbox" {
				return nil
			}
			return lc.Sandboxes.Renew(ctx, inst)
		},
	})
	// 指定沙箱目标创建 / 换自定义镜像时按驱动的能力判断（M7-8）。
	instances.SetSandboxCapabilities(targets.SandboxCapabilities)
	instances.SetSandboxWakeKind(targets.SandboxWakeKind)
	registrySvc.SetSandboxTemplateCleaner(targets.SweepSandboxTemplates)
	mcpEndpoints.SetInstances(instances)
	if snapshotStorage != nil {
		// 快照与重建（M2 S4）：实例经出站代理直接访问对象存储，平台为所有实例隐式放行它的地址。
		lc.Controller.SetSnapshotStorage(snapshotStorage)
		instances.EnableSnapshots()
	}
	tenants := service.NewTenantService(db, rec, hasher, lc.Queue)
	tenants.SetNotifier(notifier, logger.With("component", "tenants"))
	breakGlass := service.NewBreakGlassService(db, rec, clk, notifier, instances, pairing, logger.With("component", "break-glass"))
	bus := pubsub.NewPostgres(db.Pool(), logger)
	policies := service.NewLifecyclePolicyService(db, rec, clk)
	tenantDomains := service.NewTenantDomainService(db, rec, clk)
	snapshots := service.NewSnapshotService(db, rec, snapshotObjects)
	runtimeRollouts := service.NewRuntimeRolloutService(db, lc.Queue, notifier, rec, logger.With("component", "runtime-rollout"))
	lc.Controller.SetRuntimeRolloutSweeper(runtimeRollouts)
	// when_idle 的发布计划与镜像修订在重启前读取实例内活跃度（第 329 项）。
	runtimeRollouts.SetActivity(lc.Controller)
	// Runtime 版本发布后为自动重建的自定义镜像排队构建（CI5；构建服务关闭时什么也不做）。
	catalog := service.NewCatalogService(db, rec, clk)
	// 平台开关为 package 时按版本挂载制品（Docker 与 SSH 节点；K8s 与沙箱目标使用镜像中的 CLI）。
	agentPackages = service.NewAgentPackageDelivery(db, artifactObjects, func(ctx context.Context, inst sqlc.AgentInstance) string {
		if !inst.TargetID.Valid {
			return ""
		}
		return lc.TargetTypes.typeOf(ctx, inst.TenantID, inst.TargetID.String)
	}, logger.With("component", "agent-packages"))
	instances.SetAgentPackageDelivery(agentPackages)
	// 制品下载地址的有效期（第 263 项，0 沿用 objectstore.presign_ttl）。
	agentPackages.SetPresignTTL(cfg.Agents.ArtifactPresignTTL)
	lc.Controller.SetAgentPackageSource(agentPackages.EnsurePackages)
	if artifactObjects != nil {
		// Agent 制品（PRD §9.3，plan-execution-runtime.md 6.1）：控制面进程内从 npm 源组装，River 周期任务兜底。
		catalog.SetArtifactStorage(artifactObjects, lc.Queue.EnqueueAgentArtifactSweepNow)
		lc.Controller.SetAgentArtifactSweeper(service.NewAgentArtifactFetcher(db, rec, clk, artifactObjects,
			&agentartifact.NPMBuilder{
				Registry: acpAgents.Registry(),
				// 部署配置 agents.npm_tarball_hosts（第 264 项）：为空时不限制 tarball 主机。
				TarballHosts: cfg.Agents.NPMTarballHosts,
				// 制品下载地址来自 npm 元数据（dist.tarball）：连接时拒绝云元数据、链路本地等红线地址（AGENTS.md §3.6）。
				HTTP: &http.Client{Transport: egress.GuardTransport(&http.Transport{Proxy: http.ProxyFromEnvironment, TLSHandshakeTimeout: 30 * time.Second}, nil)},
			}, logger.With("component", "agent-artifacts")))
		// 回收不再被任何制品记录引用的对象（第 251 项；平台开关 gc_unreferenced_objects 关闭时任务什么也不做）。
		lc.Controller.SetAgentArtifactCollector(service.NewAgentArtifactGC(db, rec, clk, artifactGC, logger.With("component", "agent-artifact-gc")))
	}
	catalog.SetRuntimePublishedHook(func(ctx context.Context, rv sqlc.RuntimeVersion) {
		n, err := runtimeRollouts.QueueRuntimeRebuilds(context.WithoutCancel(ctx), rv)
		if err != nil {
			logger.ErrorContext(ctx, "queue custom image rebuilds for the published runtime", "runtime_version_id", rv.ID, "error", err)
			return
		}
		if n > 0 {
			logger.InfoContext(ctx, "queued custom image rebuilds for the published runtime", "runtime_version_id", rv.ID, "builds", n)
		}
	})
	runtimeVerifications := service.NewRuntimeVerificationService(db, rec, instances, lc.Controller)
	lc.Controller.SetRuntimeVerificationSweeper(runtimeVerifications)
	sso := service.NewSSOService(db, rec, box, authSvc,
		ratelimit.NewMemory(cfg.Auth.LoginRateLimit, cfg.Auth.LoginRateWindow, clk), clk, cfg.HTTP.PublicURL, logger, notifier, cfg.Mode == config.ModeDevelopment)
	sso.SetIDPEndpoints(idpEndpoints(cfg.IDP))
	quotas := service.NewQuotaService(db, rec)
	quotas.SetClock(clk)
	// 连接、账户、目录与路由组的变更经能力同步任务把模型列表推送给运行中的实例（不重启 T3）。
	routeGroups := service.NewModelRouteGroupService(db, rec, clk).
		WithPluginIntegrityFailures(pluginIntegrityFailures)
	if gwClient != nil {
		routeGroups.WithHealthClient(gwClient)
	}
	routeGroups.SetInstanceSyncer(lc.Queue)
	modelGateway.SetInstanceSyncer(lc.Queue)
	api := &handler.API{
		DB: db, Auth: authSvc, Me: service.NewMeService(db, rec), Clock: clk,
		Tenants: tenants, Projects: service.NewProjectService(db, rec, lc.Queue),
		Members: service.NewMemberService(db, rec, hasher, clk, notifier, lc.Queue,
			ratelimit.NewMemory(cfg.Auth.LoginRateLimit, cfg.Auth.LoginRateWindow, clk), logger.With("component", "members")),
		ServiceAccounts: service.NewSAService(db, rec, clk),
		BreakGlass:      breakGlass,
		MCP:             mcpEndpoints,
		Signups: service.NewSignupService(db, hasher, rec, clk, notifier,
			ratelimit.NewMemory(cfg.Signup.RateLimit, time.Hour, clk), authSvc, cfg.Signup, logger.With("component", "signup")),
		TenantDomains:   tenantDomains,
		Catalog:         catalog,
		RuntimeRollouts: runtimeRollouts, RuntimeVerifications: runtimeVerifications,
		Notifications: service.NewNotificationService(db, rec, clk),
		SSO:           sso,
		PublicURL:     cfg.HTTP.PublicURL,
		Translator:    tr,
		Targets:       targets,
		Instances:     instances,
		SystemStatus:  service.NewSystemStatusService(db, lc.Runner, targets, service.SystemStatusConfig{ModelGatewayEnabled: cfg.ModelGateway.Enabled, ModelGatewayDegraded: len(pluginIntegrityFailures) > 0}),

		ModelProviders:    providers,
		ModelGateway:      modelGateway,
		ModelRouteGroups:  routeGroups,
		Secrets:           service.NewSecretService(db, rec, box),
		Snapshots:         snapshots,
		Capabilities:      caps,
		CustomImages:      customImages,
		Registry:          registrySvc,
		InstanceClasses:   service.NewInstanceClassService(db, rec),
		Quotas:            quotas,
		AuditLogs:         service.NewAuditLogService(db, rec),
		BrandAssets:       service.NewBrandAssetService(db),
		Events:            service.NewEventService(db, bus, logger),
		LifecyclePolicies: policies,

		ModelGatewayPlugins:  service.NewModelGatewayPluginService(db, rec, pluginCatalog),
		ModelGatewayPolicies: service.NewModelGatewayPolicyService(db, rec, clk),
		ModelVirtualKeys:     service.NewModelVirtualKeyService(db, rec, clk, cfg.ModelGateway.Enabled, cfg.ModelGateway.PublicURL),
		Platform: service.NewPlatformService(db, rec, service.DeploymentInfo{
			PublicURL: cfg.HTTP.PublicURL, EnvDomain: cfg.HTTP.EnvDomain, RelayAvailable: install.RelayAvailable(),
			SandboxDrivers: slices.Sorted(maps.Keys(lc.Sandboxes.Drivers)),
		}).SetComponentStatus(service.PlatformComponentConfig{
			DB:                   db,
			Queue:                lc.Runner,
			TunnelConfigured:     ca != nil && install.HubAddr != "",
			ModelGatewayEnabled:  cfg.ModelGateway.Enabled,
			ModelGatewayDegraded: len(pluginIntegrityFailures) > 0,
			ObjectStoreEnabled:   cfg.ObjectStore.Enabled(),
			RegistryEnabled:      registrySvc.Enabled(),
			ImageBuildEnabled:    buildOn,
		}),
	}
	h, err := apphttp.NewHandler(logger, api, apphttp.Options{
		Authenticator: authSvc, Tenants: tenants, Audit: service.NewAuditService(db, rec), Translator: tr,
		Idempotency:               service.NewHTTPIdempotencyService(db, box, clk, rec),
		IdempotencyFingerprintKey: idempotencyFingerprintKey,
		TrustedProxies:            cfg.HTTP.TrustedProxies,
		MaxBodyBytes:              cfg.HTTP.MaxBodyBytes,
		ServiceAccountLimiter:     ratelimit.NewMemory(cfg.Auth.ServiceAccountRateLimit, time.Minute, clk),
	})
	if err != nil {
		return nil, err
	}
	egressSvc := service.NewEgressService(db, rec, clk, lc.Queue, lc.Controller, notifier, logger.With("component", "egress"))
	api.Egress, api.EgressRequests, api.EgressBlocks = egressSvc, egressSvc, egressSvc
	// 平台为所有实例隐式放行的地址：实例注册服务（兑换实例证书，M2 V1）、模型凭据代换端点（V2）与对象存储（快照直传，S4）。
	platformRules := append(domain.PlatformEndpointEgressRules(cfg.Tunnel.EnrollPublicAddr),
		domain.PlatformEndpointEgressRules(cfg.Tunnel.CredentialPublicAddr)...)
	if snapshotStorage != nil {
		platformRules = append(platformRules, domain.ObjectStoreEgressRules(cfg.ObjectStore.Endpoint, cfg.ObjectStore.Secure, cfg.ObjectStore.Bucket)...)
	}
	egressSvc.SetPlatformRules(platformRules)
	egressSvc.SetCredentialSubstitution(cfg.Tunnel.CredentialPublicAddr != "")
	egressSvc.SetAgentPackageRegistry(acpAgents.Registry())
	// egress=platform（M7-6）：沙箱目标的原生出站策略随 Ensure 下发、由出站同步任务更新与收紧。
	egressSvc.SetPlatformEgress(lc.Sandboxes, install.PlatformEntry)
	lc.Sandboxes.Egress, lc.Sandboxes.EgressApplied = egressSvc.PlatformEgressFor, egressSvc.RecordPlatformEgress
	targets.SetEgressTranslator(egressSvc)
	lc.Controller.SetEgressSyncer(egressSvc)
	// 节点设置（镜像回收阈值，第 78 项）与出站策略同一个周期任务下发。
	lc.Controller.SetNodeSettingsSyncer(service.NewNodeSettingsSyncer(db, lc.Controller, logger.With("component", "node-settings")))
	if buildOn {
		builds := service.NewImageBuildService(db, rec, clk, service.ImageBuildConfig{
			RequireSandbox: cfg.ImageBuild.RequireSandboxedBuilders, AllowTenantBuilders: cfg.ImageBuild.AllowTenantBuilders,
			ScanDBRepositories:     config.Repositories(cfg.ImageBuild.TrivyDBRepository),
			ScanJavaDBRepositories: config.Repositories(cfg.ImageBuild.TrivyJavaDBRepository),
		}, lc.Nodes, registrySvc, egressSvc, logger.With("component", "image-build"))
		customImages.SetBuilds(builds, lc.Queue.EnqueueImageBuildSweepNow)
		runtimeRollouts.SetImageBuilds(true, lc.Queue.EnqueueImageBuildSweepNow)
		// :upgrade 等待镜像构建（租户镜像策略 upgrade_when_image_not_ready = wait，第 76 项）需要构建服务。
		instances.SetImageBuilds(true, lc.Queue.EnqueueImageBuildSweepNow)
		lc.Controller.SetImageBuildSweeper(builds)
	}
	lc.Controller.SetNotifier(notifier)
	lc.Controller.SetCapabilitySource(func(ctx context.Context, inst sqlc.AgentInstance, opts lifecycle.ConfigOptions) (*runtimeagent.Capabilities, error) {
		return caps.InstancePayloadWithOptions(ctx, inst, opts.MCPGateway)
	})
	lc.Controller.SetModelSource(providers.InstanceGatewayModels)
	caps.SetSyncer(lc.Queue)
	tenants.SetCapabilitySyncer(lc.Queue)
	caps.SetEgress(egressSvc)
	usage := service.NewUsageService(db, logger.With("component", "usage"))
	usage.SetAudit(rec)
	// 资源用量与模型请求账本共用同一个 River 周期任务（M6 L 阶段 0）；模型账本的汇总先把陈旧的 dispatching 尝试标为
	// unknown（M6 L 阶段 1，启动时执行一次，之后每 10 分钟）。
	llmUsage := service.NewLLMUsageServiceWithUnknownAfter(db, logger.With("component", "llm-usage"), cfg.ModelGateway.AttemptUnknownAfter)
	llmUsage.SetAudit(rec)
	lc.Controller.SetUsageRoller(usageRollers{usage, llmUsage})
	api.Usage = usage
	api.LLMUsage = llmUsage
	lc.Controller.SetHibernateGraceSource(policies.HibernateGrace)
	idle := service.NewIdleService(db, lc.Queue, lc.Controller, rec, logger.With("component", "idle"))
	idle.SetScheduledWaker(instances) // M6 J：T3 定时任务到期前唤醒休眠的实例
	lc.Controller.SetIdleSweeper(idle)
	// 单次运行上限前的计划内重启（M7-5）：E2B 与 Vercel 的会话有硬上限（驱动实现 sandbox.SessionLimiter）。
	sessionPolicy := domain.SessionRestartPolicy{
		IdleWindow: cfg.Sandbox.SessionRestartWindow, ForceMargin: cfg.Sandbox.SessionForceMargin,
		IdleQuiet: cfg.Sandbox.SessionIdleQuiet, Jitter: cfg.Sandbox.SessionRestartJitter,
	}
	// e2b 目标的 session_cap 必须长于重启窗口（与部署配置 sandbox.e2b_session_cap 的校验相同）。
	targets.SetSessionRestartWindow(sessionPolicy.IdleWindow)
	sandboxSessions := service.NewSandboxSessionService(db, lc.Queue, lc.Sandboxes, lc.Controller, rec, notifier,
		service.SandboxSessionOptions{Policy: sessionPolicy, MaxRestarts: cfg.Sandbox.SessionMaxRestarts}, logger.With("component", "sandbox-session"))
	lc.Controller.SetSandboxSessionSweeper(sandboxSessions)
	instances.SetSessionRestartPolicy(sandboxSessions.Policy())
	reclaim := service.NewReclaimService(db, lc.Queue, notifier, rec, logger.With("component", "reclaim"))
	if snapshotStorage != nil {
		reclaim.EnableSnapshots(snapshots)
	}
	lc.Controller.SetReclaimSweeper(reclaim)
	lc.Controller.SetBreakGlassSweeper(breakGlass)
	tenantDeletion := service.NewTenantDeletionService(db, rec, clk, lc.Queue, instances, snapshots, snapshotObjects, notifier, 0,
		logger.With("component", "tenant-deletion"))
	api.TenantDeletion = tenantDeletion
	api.TenantExport = service.NewTenantExportService(db, rec, clk)
	lc.Controller.SetTenantPurger(tenantDeletion)
	var scheduledSnapshots *service.SnapshotService
	if snapshotStorage != nil {
		scheduledSnapshots = snapshots
	}
	snapshotSchedule := service.NewSnapshotScheduleService(db, lc.Queue, scheduledSnapshots, rec, logger.With("component", "snapshot-schedule"))
	lc.Controller.SetSnapshotScheduler(snapshotSchedule)
	return &Server{Registry: registrySvc, TenantDomains: tenantDomains, RuntimeRollouts: runtimeRollouts, RuntimeVerifications: runtimeVerifications, Reclaim: reclaim, BreakGlass: breakGlass, TenantDeletion: tenantDeletion, SnapshotSchedule: snapshotSchedule, ModelSync: modelGateway, ModelProviders: providers, Handler: h, Nodes: nodes, InstanceTunnels: instanceTunnels, Targets: targets, Egress: egressSvc, CA: ca, Lifecycle: lc, Bus: bus, DB: db, K8sAPI: k8sAPI, SandboxRenewer: renewer, SandboxSessions: sandboxSessions}, nil
}

// buildModelGateway 组装模型网关管理服务。部署开启模型网关、配置了 tunnel.credential_addr 与平台 CA 时，连接测试（`:test`）
// 以控制面的平台组件证书经 Gateway 代换监听的内部端点执行；否则返回 UNAVAILABLE。
func buildModelGateway(cfg *config.Server, db *store.Store, ca *pki.CA, rec *audit.Recorder, box *secret.Box, logger *slog.Logger) (*service.ModelGatewayService, *gateway.ConnectionTestClient, error) {
	s := service.NewModelGatewayService(db, rec, box).WithProbeLimiter(service.NewPGProbeLimiter(db, clock.Real{}))
	if !cfg.ModelGateway.Enabled {
		return s, nil, nil
	}
	if cfg.Tunnel.CredentialAddr != "" && ca != nil {
		cert, err := ca.IssuePlatformClient(gateway.ControlPlaneComponent, 90*24*time.Hour)
		if err != nil {
			return nil, nil, err
		}
		client := gateway.NewConnectionTestClient(cfg.Tunnel.CredentialAddr, cfg.Tunnel.ServerName, cert, ca)
		// 管理读取（plan §6.1.1）、连接测试与路由组实时健康面板经同一个 Gateway 内部监听
		return s.WithConnectionTester(client).WithManagementReader(client), client, nil
	}
	logger.Warn("model gateway connection tests are unavailable: tunnel.credential_addr or the platform CA is not configured")
	return s, nil, nil
}

// Lifecycle 是实例生命周期控制器及其任务队列。
type Lifecycle struct {
	Controller *lifecycle.Controller
	Queue      *lifecycle.Queue
	// Runner 执行队列中的任务；由 RunServer（或测试）启动。
	Runner *lifecycle.Runner
	// Nodes 是控制面访问节点的通道（经 Gateway 的 NodeControlService，D-021）。
	Nodes tunnel.NodeControl
	// Sandboxes 是沙箱平台目标的 API 型 Provider（M2 U5）；驱动通过一致性测试后注册到 Drivers。
	Sandboxes *sandbox.Router
	// NodeProvider 是节点型目标的 Provider（模式 B 的 K8s 集群由控制面写入引导 Secret，Client 在目标服务组装后设置）。
	NodeProvider *k8s.APIBootstrap
	// TargetTypes 缓存目标类型。
	TargetTypes *targetTypes
}

// buildLifecycle 组装生命周期控制器。控制面以平台组件证书访问 Gateway 的 NodeControlService 与实例内的
// Runtime Agent；未配置 tunnel.control_addr 或平台 CA 时，实例操作会因节点不可达而失败。
func buildLifecycle(cfg *config.Server, db *store.Store, ca *pki.CA, rec *audit.Recorder, config lifecycle.ConfigSource,
	tunnelBootstrap func(context.Context, sqlc.AgentInstance, bool) (map[string]string, error), logger *slog.Logger,
) (*Lifecycle, error) {
	opts := lifecycle.Options{
		Logger: logger.With("component", "lifecycle"), Store: db, Audit: rec, Nodes: offlineNodes{}, Config: config,
		TunnelBootstrap: tunnelBootstrap,
		EnsureTimeout:   cfg.Lifecycle.EnsureTimeout, ReadyTimeout: cfg.Lifecycle.ReadyTimeout, StopGrace: cfg.Lifecycle.StopGrace,
		ScheduleTimeout: cfg.Lifecycle.ScheduleTimeout, IdleCheckInterval: cfg.Lifecycle.IdleCheckInterval,
	}
	if ca != nil {
		cert, err := ca.IssuePlatformClient("control-plane", 90*24*time.Hour)
		if err != nil {
			return nil, err
		}
		opts.PlatformCert = cert
		opts.PlatformCAPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Certificate().Raw}))
		if cfg.Tunnel.ControlAddr != "" {
			client, err := tunnel.NewControlClient(cfg.Tunnel.ControlAddr, cfg.Tunnel.ServerName, cert, ca)
			if err != nil {
				return nil, err
			}
			opts.Nodes = client
		}
	}
	if opts.Nodes == (offlineNodes{}) {
		logger.Warn("tunnel.control_addr or the platform CA is not configured; instance operations cannot reach nodes")
	}
	// 沙箱平台目标（没有节点）经 API 型 Provider；Lookup 在目标服务组装后设置，Report 写回控制器。
	var c *lifecycle.Controller
	router := &sandbox.Router{
		Drivers: map[string]sandbox.Driver{}, Dialer: instancetunnel.Dialer{Nodes: opts.Nodes},
		Report: func(ctx context.Context, attemptID string, err error) error {
			return c.RecordProviderResult(ctx, attemptID, err)
		},
		VerifyStopAttempt: func(ctx context.Context, inst provider.Instance, attemptID string) (bool, error) {
			return c.IsStopAttemptActive(ctx, inst.TenantID, attemptID)
		},
		Logger: logger.With("component", "sandbox"),
		// 与控制器等待启动的上限一致：首次在 E2B 目标上启动某个 Runtime 版本时要先构建模板（接入时已预先构建默认版本）。
		Timeout: cfg.Lifecycle.EnsureTimeout,
	}
	// 节点型目标：模式 B（API 直连）的 K8s 集群由控制面先写入引导 Secret，再下发不带引导变量的 Ensure（待确认第 199 项）；
	// Client 在目标服务组装后设置，其他目标原样转发。
	nodes := &k8s.APIBootstrap{NodeProvider: node.New(opts.Nodes)}
	types := &targetTypes{db: db, types: map[string]string{}}
	opts.ProviderFor = func(ctx context.Context, inst sqlc.AgentInstance) lifecycle.Provider {
		if inst.NodeID.Valid || !inst.TargetID.Valid || !types.sandbox(ctx, inst.TenantID, inst.TargetID.String) {
			return nodes
		}
		return router
	}
	opts.SandboxLimits = router.LimitsFor
	opts.SandboxCapabilities = router.CapabilitiesOf
	opts.SandboxShape = router.ShapeMismatch
	opts.DrainV2Only = cfg.Lifecycle.DrainV2Only
	c = lifecycle.NewController(opts)
	workers := cfg.Lifecycle.Workers
	if workers <= 0 {
		workers = 10
	}
	q, runner, err := lifecycle.NewQueue(db.Pool(), c, workers, logger.With("component", "river"))
	if err != nil {
		return nil, err
	}
	return &Lifecycle{Controller: c, Queue: q, Runner: runner, Nodes: opts.Nodes, Sandboxes: router, NodeProvider: nodes, TargetTypes: types}, nil
}

// targetTypes 缓存目标类型（创建后不变）：ProviderFor 据此把没有节点的沙箱目标交给 API 型 Provider。
type targetTypes struct {
	db    *store.Store
	mu    sync.Mutex
	types map[string]string
}

func (t *targetTypes) sandbox(ctx context.Context, tenantID, targetID string) bool {
	return t.typeOf(ctx, tenantID, targetID) == "sandbox"
}

func (t *targetTypes) kubernetes(ctx context.Context, tenantID, targetID string) bool {
	return t.typeOf(ctx, tenantID, targetID) == "kubernetes"
}

// typeOf 返回目标类型（目标类型创建后不变，缓存在进程内）；读取失败时返回空串。
func (t *targetTypes) typeOf(ctx context.Context, tenantID, targetID string) string {
	t.mu.Lock()
	typ, ok := t.types[targetID]
	t.mu.Unlock()
	if !ok {
		err := t.db.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
			var err error
			typ, err = q.GetTargetType(ctx, sqlc.GetTargetTypeParams{TenantID: tenantID, ID: targetID})
			return err
		})
		if err != nil {
			return ""
		}
		t.mu.Lock()
		t.types[targetID] = typ
		t.mu.Unlock()
	}
	return typ
}

// offlineNodes 在没有配置节点通道时使用：所有节点都不可达。
type offlineNodes struct{}

// Send 明确报告节点未接通，避免未配置隧道时误认为指令已送达。
func (offlineNodes) Send(context.Context, string, *tunnelv1.ControlMessage) error {
	return tunnel.ErrNodeOffline
}

// OpenStream 在没有节点通道时拒绝打开实例连接。
func (offlineNodes) OpenStream(context.Context, string, string, uint32) (net.Conn, error) {
	return nil, tunnel.ErrNodeOffline
}

// serveEnrollment 启动节点注册服务（gRPC over TLS，服务端证书由平台 CA 签发），返回停止函数。
func serveEnrollment(cfg *config.Server, built *Server, logger *slog.Logger) (func(), <-chan error, error) {
	if built.CA == nil {
		return nil, nil, errors.New("node enrollment requires the platform CA (tunnel.ca_cert_file / tunnel.ca_key_file)")
	}
	cert, err := built.CA.IssueServer([]string{cfg.Tunnel.ServerName}, 90*24*time.Hour)
	if err != nil {
		return nil, nil, err
	}
	lis, err := net.Listen("tcp", cfg.Tunnel.EnrollListenAddr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen %s: %w", cfg.Tunnel.EnrollListenAddr, err)
	}
	gs := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}})))
	tunnelv1.RegisterEnrollmentServiceServer(gs, &tunnel.EnrollmentServer{
		CA: built.CA, Redeemer: built.Nodes, Instances: built.InstanceTunnels, CertTTL: cfg.Tunnel.NodeCertTTL, Logger: logger,
	})
	stop, errc := serveGRPC(gs, lis, "node enrollment", logger)
	return stop, errc, nil
}

// grpcStopGrace 是停止 gRPC 服务时等待进行中的调用结束的上限。节点的 Connect 等长连接流不会因 GracefulStop 的 GOAWAY 结束，
// 超过上限后强制关闭连接。
const grpcStopGrace = 5 * time.Second

// serveGRPC 在 lis 上运行 gs，返回停止函数与错误通道：Serve 非正常退出（监听失败或被关闭）时通道收到错误，
// 调用方据此让进程退出；正常停止（调用停止函数）不报告错误。
func serveGRPC(gs *grpc.Server, lis net.Listener, name string, logger *slog.Logger) (func(), <-chan error) {
	errc := make(chan error, 1)
	var stopped atomic.Bool
	go func() {
		logger.Info(name+" listening", "addr", lis.Addr().String())
		err := gs.Serve(lis)
		if stopped.Load() {
			return
		}
		if err == nil {
			err = errors.New("server stopped unexpectedly")
		}
		errc <- err
	}()
	return func() {
		stopped.Store(true)
		done := make(chan struct{})
		go func() { gs.GracefulStop(); close(done) }()
		select {
		case <-done:
		case <-time.After(grpcStopGrace):
			gs.Stop()
			<-done
		}
	}, errc
}

// bootstrapSuperAdmin 在首次启动时创建超级管理员。生成的初始密码只交付一次：写入配置的 0600 文件，
// 或仅在 development 模式下输出到日志；production 模式下密码不进入日志（需求文档 §14）。
func bootstrapSuperAdmin(ctx context.Context, cfg *config.Server, authSvc *service.AuthService, logger *slog.Logger) error {
	b := cfg.Bootstrap
	in := service.BootstrapInput{Email: b.AdminEmail, Name: b.AdminName, Password: b.AdminPassword}
	written := false
	switch {
	case b.InitialPasswordFile != "":
		in.DeliverPassword = func(password string) error {
			if err := writeSecretFile(b.InitialPasswordFile, password+"\n"); err != nil {
				return err
			}
			written = true
			return nil
		}
	case b.AdminPassword == "" && !cfg.IsDevelopment():
		return errors.New("bootstrap.admin_password or bootstrap.initial_password_file is required outside development mode")
	}
	res, err := authSvc.EnsureSuperAdmin(ctx, in)
	if err != nil {
		if written {
			// 事务未提交，文件中的密码不对应任何账号；删除后下次启动可重新生成。
			_ = os.Remove(b.InitialPasswordFile)
		}
		return err
	}
	if !res.Created {
		return nil
	}
	attrs := []any{"user_id", res.UserID, "email", b.AdminEmail}
	switch {
	case written:
		attrs = append(attrs, "initial_password_file", b.InitialPasswordFile)
	case res.GeneratedPassword != "":
		attrs = append(attrs, "initial_password", res.GeneratedPassword)
	}
	logger.WarnContext(ctx, "super admin created; the initial password must be changed at first login", attrs...)
	return nil
}

// writeSecretFile 以 0600 权限新建文件并写入内容；文件已存在时报错，不覆盖可能尚未被读取的旧密码。
func writeSecretFile(path, content string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: 路径来自运维配置而非用户输入
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(path)
	}
	if _, err := f.WriteString(content); err != nil {
		cleanup()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("sync %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("close %s: %w", path, err)
	}
	return nil
}

// idpEndpoints 用配置覆盖国内身份提供方的默认地址。
func idpEndpoints(c config.IDP) idp.Endpoints {
	ep := idp.DefaultEndpoints()
	for _, o := range []struct {
		dst *string
		v   string
	}{
		{&ep.FeishuAccounts, c.FeishuAccountsURL},
		{&ep.FeishuOpen, c.FeishuOpenURL},
		{&ep.DingTalkLogin, c.DingTalkLoginURL},
		{&ep.DingTalkAPI, c.DingTalkAPIURL},
		{&ep.WeComLogin, c.WeComLoginURL},
		{&ep.WeComAPI, c.WeComAPIURL},
		{&ep.WeComOpen, c.WeComOpenURL},
	} {
		if v := strings.TrimRight(strings.TrimSpace(o.v), "/"); v != "" {
			*o.dst = v
		}
	}
	return ep
}

// usageRollers 让同一个 River 用量汇总任务依次汇总多个账本；一个失败不影响其他账本，错误合并返回（任务重试）。
type usageRollers []lifecycle.UsageRoller

// RollupUsage 执行全部账本的汇总，并合并失败供队列重试。
func (rs usageRollers) RollupUsage(ctx context.Context, now time.Time) error {
	var errs []error
	for _, r := range rs {
		if err := r.RollupUsage(ctx, now); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// buildRegistry 组装平台仓库服务：未启用时返回关闭状态的服务（token 接口 503，实例不带仓库凭据）。签名私钥与证书
// 从文件读取，单机部署可在首次启动时生成（registry.token_key_generate）。
func buildRegistry(cfg *config.Server, db *store.Store, box *secret.Box, rec *audit.Recorder, clk clock.Clock,
	logger *slog.Logger,
) (*service.RegistryService, error) {
	r := cfg.Registry
	rc := service.RegistryConfig{
		Enabled: r.Enabled, Host: r.Host, Namespace: r.Namespace, PullTokenTTL: r.PullTokenTTL, RobotTokenTTL: r.RobotTokenTTL,
		RobotTTL: r.RobotTTL, RobotRotateBefore: r.RobotRotateBefore,
	}
	if !r.Enabled {
		return service.NewRegistryService(db, box, rec, clk, rc, nil, nil, logger), nil
	}
	keyPEM, certPEM, err := registry.LoadKeyPair(r.TokenKeyFile, r.TokenCertFile, r.TokenKeyGenerate, clk.Now())
	if err != nil {
		return nil, err
	}
	signer, err := registry.NewSigner(keyPEM, certPEM, r.Issuer, r.Service, clk)
	if err != nil {
		return nil, err
	}
	var client *registry.Client
	if r.URL != "" {
		u, err := url.Parse(r.URL)
		if err != nil {
			return nil, fmt.Errorf("registry.url: %w", err)
		}
		client = registry.NewClient(u, nil)
	}
	return service.NewRegistryService(db, box, rec, clk, rc, signer, client, logger), nil
}
