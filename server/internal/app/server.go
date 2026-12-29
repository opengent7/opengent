package app

import (
	"context"
	"crypto/tls"
	"encoding/json"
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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/opengent7/opengent/server/internal/modelgateway/catalog"
	"github.com/opengent7/opengent/server/internal/modelgateway/replay"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/tunnel"
	"github.com/opengent7/opengent/server/internal/version"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	appshutdown "github.com/opengent7/opengent/server/internal/app/apphttp"
	"github.com/opengent7/opengent/server/internal/app/apppki"
	"github.com/opengent7/opengent/server/internal/app/gatewayapp"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/auth/idp"
	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/capability/magpiemarket"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/eval"
	"github.com/opengent7/opengent/server/internal/gateway"
	apphttp "github.com/opengent7/opengent/server/internal/http"
	"github.com/opengent7/opengent/server/internal/http/handler"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/instancetunnel"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/node"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/cloudvm"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/computesdk"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/cubesandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2b"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/gpucontainer"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/nativesandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/opensandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/space"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel"
	"github.com/opengent7/opengent/server/internal/pubsub"
	"github.com/opengent7/opengent/server/internal/ratelimit"
	"github.com/opengent7/opengent/server/internal/registry"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func RunServer(ctx context.Context, cfg *config.Server, logger *slog.Logger) error {
	ctx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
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
	if cfg.Mode == config.ModeProduction && cfg.HTTP.EnvDomain != "" && config.EnvDomainSharesSite(cfg.HTTP.PublicURL, cfg.HTTP.EnvDomain) {
		logger.WarnContext(ctx, "http.env_domain shares a registrable site with http.public_url; self-hosted fallback only — configure a distinct registrable domain and http.require_distinct_env_domain=true for SaaS (PRD §7.7)",
			"public_url", cfg.HTTP.PublicURL, "env_domain", cfg.HTTP.EnvDomain)
	}
	if cfg.Mode == config.ModeProduction && !cfg.Targets.BlockPrivateTargets {
		logger.WarnContext(ctx, "targets.block_private_targets is false in production mode; self-hosted private-network compatibility only — enable targets.block_private_targets=true (and targets.allowed_private_targets if needed) for multi-tenant SaaS (SSRF-04/05)")
	}
	defer built.Bus.Close()
	defer func() { _ = built.Close() }()
	var enrollErr <-chan error
	if cfg.Tunnel.EnrollListenAddr != "" {
		stop, errc, err := serveEnrollment(cfg, built, logger)
		if err != nil {
			return err
		}
		defer stop()
		enrollErr = errc
	}
	if addr := cfg.Lifecycle.MetricsListenAddr; addr != "" && built.Lifecycle.StartupMetrics != nil {
		stopMetrics, err := serveLifecycleMetrics(built.Lifecycle.StartupMetrics, addr, logger.With("component", "lifecycle-metrics"))
		if err != nil {
			return err
		}
		defer stopMetrics()
	}
	if err := built.Lifecycle.Runner.Start(ctx); err != nil {
		return fmt.Errorf("start lifecycle workers: %w", err)
	}
	go pruneEvents(ctx, built.DB, logger)
	go built.K8sAPI.Run(ctx)
	go built.SandboxRenewer.Run(ctx)
	if built.SandboxHealth != nil {
		go built.SandboxHealth.Run(ctx)
	}
	go reapplyEgressOnStartup(ctx, built.DB, built.Targets, logger)
	if built.retryRuntimeBootstrap != nil {
		go built.retryRuntimeBootstrap(ctx)
	}
	srv := &http.Server{
		Addr:              cfg.HTTP.Addr,
		Handler:           built.Handler,
		ReadHeaderTimeout: cfg.HTTP.ReadTimeout,
		IdleTimeout:       120 * time.Second,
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
	return errors.Join(runErr, appshutdown.ShutdownHTTP(shutdownCtx, srv))
}

const egressReapplyDelay = time.Minute

func reapplyEgressOnStartup(ctx context.Context, db *store.Store, targets *service.TargetService, logger *slog.Logger) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(egressReapplyDelay):
	}
	_, err := db.TryWithAdvisoryLock(ctx, "opengent.bg.reapply_egress_startup", func() error {
		return targets.ReapplyEgressOnStartup(ctx)
	})
	if err != nil && ctx.Err() == nil {
		logger.WarnContext(ctx, "reapply sandbox egress rules on startup", "error", err)
	}
}

type Server struct {
	TenantDomains         *service.TenantDomainService
	Handler               http.Handler
	Nodes                 *service.NodeService
	InstanceTunnels       *service.InstanceTunnelService
	CA                    *pki.CA
	Lifecycle             *Lifecycle
	Egress                *service.EgressService
	Targets               *service.TargetService
	K8sAPI                *service.K8sAPIRunner
	SandboxRenewer        *service.SandboxRenewer
	SandboxHealth         *service.SandboxTargetHealthSweeper
	SandboxSessions       *service.SandboxSessionService
	Bus                   *pubsub.Postgres
	DB                    *store.Store
	Reclaim               *service.ReclaimService
	BreakGlass            *service.BreakGlassService
	EphemeralSweeper      *service.EphemeralLeaseSweeper
	TenantDeletion        *service.TenantDeletionService
	SnapshotSchedule      *service.SnapshotScheduleService
	ModelSync             *service.ModelGatewayService
	ModelProviders        *service.ModelProviderService
	RuntimeRollouts       *service.RuntimeRolloutService
	RuntimeVerifications  *service.RuntimeVerificationService
	Evals                 *eval.Service
	Registry              *service.RegistryService
	retryRuntimeBootstrap func(context.Context)
	closeLimiters         func() error
}

func (s *Server) Close() error {
	if s == nil || s.closeLimiters == nil {
		return nil
	}
	return s.closeLimiters()
}

const eventPruneInterval = 10 * time.Minute

func pruneEvents(ctx context.Context, db *store.Store, logger *slog.Logger) {
	llmUsage := service.NewLLMUsageService(db, logger)
	ticker := time.NewTicker(eventPruneInterval)
	defer ticker.Stop()
	tasks := []struct {
		name string
		run  func() (int64, error)
	}{
		{"request state", func() (int64, error) { return 0, service.PruneRequestState(ctx, db, clock.Real{}.Now()) }},
		{"instance events", func() (int64, error) { return service.PruneEvents(ctx, db, clock.Real{}.Now()) }},
		{"usage", func() (int64, error) { return service.PruneUsage(ctx, db, clock.Real{}.Now()) }},
		{"model usage", func() (int64, error) { return llmUsage.PruneUsage(ctx, clock.Real{}.Now()) }},
		{"expired eval trial payloads", func() (int64, error) { return eval.PruneExpiredPayloads(ctx, db, clock.Real{}.Now()) }},
		{"egress blocks", func() (int64, error) { return service.PruneEgressBlocks(ctx, db, clock.Real{}.Now()) }},
		{"mcp proxy requests", func() (int64, error) { return service.PruneMCPProxyRequests(ctx, db, clock.Real{}.Now()) }},
		{"expired mcp oauth states", func() (int64, error) { return 0, service.PruneExpiredMCPOAuthStates(ctx, db) }},
		{"alert deliveries", func() (int64, error) { return service.PruneAlertDeliveries(ctx, db, clock.Real{}.Now()) }},
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, lockErr := db.TryWithAdvisoryLock(ctx, "opengent.bg.prune_events", func() error {
				for _, task := range tasks {
					if n, err := task.run(); err != nil {
						logger.WarnContext(ctx, "prune "+task.name, "error", err)
					} else if n > 0 {
						logger.DebugContext(ctx, "pruned "+task.name, "count", n)
					}
				}
				return nil
			})
			if lockErr != nil && ctx.Err() == nil {
				logger.WarnContext(ctx, "acquire prune events advisory lock", "error", lockErr)
			}
		}
	}
}

func NewServerHandler(ctx context.Context, cfg *config.Server, db *store.Store,
	argon auth.Argon2Params, logger *slog.Logger,
) (http.Handler, error) {
	s, err := BuildServer(ctx, cfg, db, argon, logger)
	if err != nil {
		return nil, err
	}
	return s.Handler, nil
}

var controllerLoggerOnce sync.Once

func BuildServer(ctx context.Context, cfg *config.Server, db *store.Store,
	argon auth.Argon2Params, logger *slog.Logger, extensions ...sandbox.Registration,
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
	limiters, err := ratelimit.NewFactory(ratelimit.Config{
		Driver: cfg.Cache.Driver, RedisURL: cfg.Cache.RedisURL,
	}, clk, logger.With("component", "ratelimit"))
	if err != nil {
		return nil, err
	}
	builtOK := false
	defer func() {
		if !builtOK {
			_ = limiters.Close()
		}
	}()
	rec := audit.NewRecorder(clk)
	lockThreshold := cfg.Auth.LockoutThreshold
	if lockThreshold <= 0 {
		lockThreshold = 5
	}
	lockDuration := cfg.Auth.LockoutDuration
	if lockDuration <= 0 {
		lockDuration = 15 * time.Minute
	}
	loginEmailLimit := cfg.Auth.LoginEmailRateLimit
	if loginEmailLimit <= 0 {
		loginEmailLimit = max(lockThreshold*4, 20)
	}
	authSvc := service.NewAuthService(db, hasher, signer,
		limiters.New("auth:ip", cfg.Auth.LoginRateLimit, cfg.Auth.LoginRateWindow),
		rec, clk, service.AuthConfig{
			RefreshTokenTTL:     cfg.Auth.RefreshTokenTTL,
			LockoutThreshold:    cfg.Auth.LockoutThreshold,
			LockoutDuration:     cfg.Auth.LockoutDuration,
			LoginEmailRateLimit: loginEmailLimit,
			RefreshReuseGrace:   cfg.Auth.RefreshReuseGrace,
			NativeRedirectURIs:  cfg.Auth.NativeRedirectURIs,
		})
	authSvc.SetLoginFailureLimiters(
		limiters.New("auth:pair", lockThreshold, lockDuration),
		limiters.New("auth:email", loginEmailLimit, lockDuration),
	)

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
	box.SetLegacyAADWrite(cfg.Secrets.LegacyAADWrite)
	var idempotencyFingerprintKey []byte
	if box.Configured() {
		if idempotencyFingerprintKey, err = box.DeriveKey(apphttp.IdempotencyFingerprintLabel); err != nil {
			return nil, fmt.Errorf("derive idempotency fingerprint key: %w", err)
		}
	} else {
		logger.WarnContext(ctx, "secrets.master_key is not set; storing secrets (e.g. tenant SSO client secrets) is disabled")
	}
	ca, err := apppki.LoadCA(cfg, logger)
	if err != nil {
		return nil, err
	}
	install := service.InstallInfo{
		Development: cfg.IsDevelopment(),
		PublicURL:   cfg.HTTP.PublicURL, EnrollAddr: cfg.Tunnel.EnrollPublicAddr, HubAddr: cfg.Tunnel.HubPublicAddr,
		ServerName: cfg.Tunnel.ServerName, RegistrationTTL: cfg.Tunnel.RegistrationTokenTTL,
		OperatorChart: cfg.Tunnel.OperatorChart, OperatorChartVersion: version.ChartVersion(version.Version),
		CredentialAddr: cfg.Tunnel.CredentialPublicAddr,
		Relay: service.PlatformAddrs{
			Enroll: cfg.Tunnel.RelayEntry.EnrollAddr, Hub: cfg.Tunnel.RelayEntry.HubAddr, Credential: cfg.Tunnel.RelayEntry.CredentialAddr,
		},
	}
	if ca != nil {
		install.CAFingerprint = tunnel.CertificateFingerprint(ca.Certificate())
	}
	var (
		snapshotObjects service.SnapshotObjects
		snapshotStorage *service.SnapshotStorage
		artifactObjects service.ArtifactObjects
		artifactGC      service.ArtifactObjectCollector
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
	providers := service.NewModelProviderService(db, rec, box).
		WithModelGateway(cfg.ModelGateway.Enabled).
		WithCredentialProxy(cfg.Tunnel.CredentialPublicAddr != "")
	secretsSvc := service.NewSecretService(db, rec, box)
	var credClient *gateway.ConnectionTestClient
	if cfg.Tunnel.CredentialAddr != "" && ca != nil {
		dynCert, err := pki.NewDynamicPlatformClientCert(ca, gateway.ControlPlaneComponent, 90*24*time.Hour)
		if err != nil {
			return nil, err
		}
		credClient = gateway.NewDynamicConnectionTestClient(cfg.Tunnel.CredentialAddr, cfg.Tunnel.ServerName, dynCert, ca)
		providers.WithTester(credClient)
	}
	if n, err := providers.MigrateLegacyKeys(ctx); err != nil {
		return nil, err
	} else if n > 0 {
		logger.InfoContext(ctx, "migrated model provider keys to secrets", "count", n)
	}
	caps := service.NewCapabilityService(db, rec, box, &capability.Fetcher{}, logger.With("component", "capabilities"))
	caps.SetSkillProbeLimiter(service.NewPGCapabilityProbeLimiter(db, clk, "skill_git", service.SkillProbeRateLimitPerMinute))
	caps.SetMCPTestLimiter(service.NewPGCapabilityProbeLimiter(db, clk, "mcp_test", service.MCPTestRateLimitPerMinute))
	caps.SetOAuthCallbackLimiter(limiters.New("mcp-oauth:callback", cfg.Auth.LoginRateLimit, cfg.Auth.LoginRateWindow))
	if cfg.Capabilities.OnlineMarketplace {
		caps.SetOnlineMarketplace(magpiemarket.NewOnlineClient(capability.NewPublicHTTPClient(8 * time.Second)))
	}
	if credClient != nil {
		caps.SetMCPTester(credClient)
	}
	assertions, err := auth.NewAssertionSigner(seed, cfg.HTTP.PublicURL, clk)
	if err != nil {
		return nil, err
	}
	trustedEnv := service.NewTrustedIssuer(db, assertions, nil)
	mcpEndpoints := service.NewMCPEndpointService(db, assertions, rec)
	acpAgents := service.NewACPDelivery(db, cfg.Agents.NPMRegistry, logger.With("component", "acp-agents"))
	acpAgents.SetAudit(rec)
	cliOverrides := service.NewCLIOverrideDelivery(db, cfg.Agents.NPMRegistry, logger.With("component", "cli-overrides"))
	cliOverrides.SetAudit(rec)
	t3Policies := service.NewT3PolicyService(db, rec)
	var agentPackages *service.AgentPackageDelivery
	instanceConfig := func(ctx context.Context, inst sqlc.AgentInstance, opts lifecycle.ConfigOptions) (runtimeagent.ConfigRequest, error) {
		cfg, err := providers.InstanceConfig(ctx, inst, opts)
		if err != nil {
			return cfg, err
		}
		policyJSON, err := t3Policies.EffectivePolicyJSON(ctx, inst.TenantID)
		if err != nil {
			return cfg, err
		}
		cfg.TenantT3Policy = policyJSON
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
			cfg.AgentPackages, cfg.AgentPackageSkips, err = agentPackages.ConfigPackagesForImage(ctx, inst, cfg.ImageCLIVersions)
			if err != nil {
				return cfg, err
			}
		}
		if err := cliOverrides.ApplyInstanceOverridesForConfig(ctx, inst, &cfg); err != nil {
			return cfg, err
		}
		cfg.Capabilities, err = caps.InstancePayloadWithReadiness(ctx, inst, opts.MCPGateway, domain.SecretDeliveryReadiness{
			UserIsolation:        opts.UserIsolation,
			RuntimeIdentityReady: opts.RuntimeIdentityReady,
			SecretInjectionReady: opts.SecretInjectionReady,
			T3EphemeralReady:     opts.T3EphemeralReady,
		})
		return cfg, err
	}
	instanceTunnels := service.NewInstanceTunnelService(db, clk, install, logger.With("component", "instance-tunnel")).WithAudit(rec)
	modelGateway, gwClient, err := buildModelGateway(cfg, db, credClient, rec, box, logger)
	if err != nil {
		return nil, err
	}
	pluginCatalog, err := catalog.LoadWithPolicy(cfg.ModelGateway.PluginDigestMismatch)
	if err != nil {
		return nil, fmt.Errorf("model gateway plugin catalog: %w", err)
	}
	gatewayapp.LogPluginIntegrityFailures(logger, pluginCatalog)
	pluginIntegrityFailures := catalog.IntegrityFailures(pluginCatalog)
	modelGateway.WithPluginIntegrityFailures(pluginIntegrityFailures).WithPluginCatalog(pluginCatalog).
		WithBundledBackends(cfg.ModelGateway.BundledSub2APIURLs)
	lc, err := buildLifecycle(cfg, db, ca, rec, instanceConfig, instanceTunnels.BootstrapEnv, logger)
	if err != nil {
		return nil, err
	}
	instanceTunnels.SetOperationWake(lc.Queue.WakeOperation)
	modelGateway.WithModelSync(notifier, clk, cfg.ModelGateway.ModelSyncInterval, logger.With("component", "model-sync"))
	t3Policies.SetPolicyRuntime(lc.Controller.RuntimeStatus, cfg.ModelGateway.Enabled)
	lc.Controller.SetReadyPolicyReconciler(t3Policies.ReconcileReadyPolicy)
	lc.Controller.SetModelSyncSweeper(modelGateway)
	lc.Controller.SetSubscriptionSweeper(modelGateway)
	lc.Controller.SetModelProviderTestSweeper(providers.WithAutoTest(cfg.ModelProviders.AutoTestInterval, logger.With("component", "model-provider-test")))
	modelGateway.WithBackendCostSync(cfg.ModelGateway.BackendCostSyncInterval)
	lc.Controller.SetBackendCostSweeper(modelGateway)
	modelGateway.WithOperationQueue(lc.Queue)
	lc.Controller.SetModelGatewayOperator(modelGateway)
	registrySvc, regSigner, err := buildRegistry(cfg, db, box, rec, clk, limiters, logger.With("component", "registry"))
	if err != nil {
		return nil, err
	}
	if registrySvc.Enabled() {
		lc.Controller.SetRegistryAuth(registrySvc.PullAuthForInstance)
		if cfg.ImageBuild.Enabled {
			lc.Controller.SetImageGCSweeper(registrySvc)
		}
	}
	buildOn := cfg.ImageBuild.Enabled && registrySvc.Enabled()
	if cfg.ImageBuild.Enabled && !buildOn {
		logger.WarnContext(ctx, "image_build.enabled requires the platform registry (registry.enabled); the build service is off")
	}
	customImages := service.NewCustomImageService(db, rec, buildOn)
	nodes := service.NewNodeService(db, rec, clk, lc.Queue, tr, logger)
	allowedPrivateTargetCIDRs, allowedPrivateTargetHosts, err := egress.ParsePrivateAllowlist(cfg.Targets.AllowedPrivateTargets)
	if err != nil {
		return nil, fmt.Errorf("parse targets.allowed_private_targets: %w", err)
	}
	targets := service.NewTargetService(db, rec, clk, install, lc.Queue)
	targets.SetBlockLoopback(cfg.Mode == config.ModeProduction)
	targets.SetPrivateTargetGuard(cfg.Targets.BlockPrivateTargets, allowedPrivateTargetCIDRs, allowedPrivateTargetHosts)
	targets.SetProbeBudget(service.NewPGTargetProbeBudget(db, clk))
	targets.SetK8sCredentials(box)
	targets.SetNotifier(notifier, logger.With("component", "targets"))
	targets.SetCustomImagesEnabled(buildOn)
	if n, err := targets.RecordImageBuildService(ctx, buildOn); err != nil {
		logger.WarnContext(ctx, "record image build service state", "error", err)
	} else if n > 0 {
		logger.InfoContext(ctx, "notified existing kubernetes credential warnings after enabling the image build service", "targets", n)
	}
	lc.Sandboxes.Lookup = targets.SandboxTarget
	lc.NodeProvider.Client = func(ctx context.Context, tenantID, targetID string) (client.Client, error) {
		switch lc.TargetTypes.typeOf(ctx, tenantID, targetID) {
		case "kubernetes":
			return targets.K8sAPIClient(ctx, tenantID, targetID)
		case "":
			return nil, errors.New("target type unavailable")
		default:
			return nil, nil
		}
	}
	lc.Controller.SetK8sModeBVerifier(func(ctx context.Context, inst sqlc.AgentInstance) (bool, bool, error) {
		if !inst.TargetID.Valid || inst.TargetID.String == "" {
			return false, false, nil
		}
		var target sqlc.ExecutionTarget
		if err := db.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
			var qerr error
			target, qerr = q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: inst.TenantID, ID: inst.TargetID.String})
			if errors.Is(qerr, pgx.ErrNoRows) {
				target, qerr = q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: ids.PoolTenant, ID: inst.TargetID.String})
			}
			return qerr
		}); err != nil {
			return false, false, err
		}
		if target.Type != "kubernetes" || target.AccessMode != service.AccessModeAPI {
			return false, false, nil
		}
		k8sClient, err := targets.K8sAPIClient(ctx, inst.TenantID, inst.TargetID.String)
		if err != nil {
			return true, false, err
		}
		if k8sClient == nil {
			return true, false, errors.New("kubernetes API client is unavailable for Mode B deletion verification")
		}
		absent, err := k8s.VerifyInstanceAbsent(ctx, k8sClient, inst.TenantID, inst.ProjectID, inst.ID)
		return true, absent, err
	})
	var allow []string
	for _, a := range []string{install.EnrollAddr, install.HubAddr, cfg.Tunnel.CredentialPublicAddr} {
		if a != "" {
			allow = append(allow, a)
		}
	}
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	sandboxSelfHostedHTTP := &http.Client{
		Transport: egress.GuardTransportWithOptions(nil, nil, egress.GuardOptions{
			BlockLoopback:       cfg.Mode == config.ModeProduction,
			BlockDNSLoopback:    true,
			BlockPrivate:        cfg.Targets.BlockPrivateTargets,
			AllowedPrivateCIDRs: allowedPrivateTargetCIDRs,
			AllowedPrivateHosts: allowedPrivateTargetHosts,
		}),
		CheckRedirect: noRedirect,
	}
	sandboxPublicHTTP := &http.Client{Transport: egress.GuardPublicTransport(nil, nil), CheckRedirect: noRedirect}
	isProduction := cfg.Mode == config.ModeProduction
	osb := &opensandbox.Driver{
		Allow: allow, HTTP: sandboxSelfHostedHTTP,
		WithDispatch: func(ctx context.Context, target sandbox.Target, instance provider.Instance, attemptID string, fenceSeq uint64, action func(context.Context) error) error {
			if action == nil {
				return opensandbox.ErrDispatchRejected
			}
			if err := verifyOpenSandboxDispatch(ctx, db, isProduction, target, instance, attemptID, fenceSeq); err != nil {
				return fmt.Errorf("%w: %w", opensandbox.ErrDispatchRejected, err)
			}
			return action(ctx)
		},
	}
	e2bd := &e2b.Driver{Allow: allow, HTTP: sandboxSelfHostedHTTP, SaaSHTTP: sandboxPublicHTTP, Templates: targets, PlatformEgress: cfg.Sandbox.E2BPlatformEgress, SessionCap: cfg.Sandbox.E2BSessionCap}
	cube := &cubesandbox.Driver{Allow: allow, HTTP: sandboxSelfHostedHTTP, Templates: targets}
	spc := &space.Driver{Allow: allow, HTTP: sandboxSelfHostedHTTP, Templates: targets}
	dtn := &daytona.Driver{Allow: allow, HTTP: sandboxPublicHTTP, Templates: targets}
	vcl := &vercel.Driver{Allow: allow, HTTP: sandboxPublicHTTP, ServerName: install.ServerName, Templates: targets, Proofs: targets, PlatformEgress: cfg.Sandbox.VercelPlatformEgress}
	drivers := map[string]sandbox.Driver{
		domain.SandboxDriverOpenSandbox: osb, domain.SandboxDriverE2B: e2bd,
		domain.SandboxDriverCubeSandbox: cube, domain.SandboxDriverSpace: spc,
		domain.SandboxDriverDaytona: dtn, domain.SandboxDriverVercel: vcl,
	}
	registrations := make([]sandbox.Registration, 0, len(drivers))
	for _, desc := range domain.AllSandboxDriverDescriptors() {
		d, ok := drivers[desc.Driver]
		if !ok {
			return nil, fmt.Errorf("sandbox registry has no implementation for trusted driver %q", desc.Driver)
		}
		registrations = append(registrations, sandbox.Registration{Descriptor: desc, Driver: d})
	}
	if len(extensions) == 0 {
		quarantineLookup := func(ctx context.Context) ([]string, error) {
			qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			var list []string
			err := db.WithScope(qctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
				ps, qerr := q.GetMultiCloudRolloutSettings(qctx)
				if errors.Is(qerr, pgx.ErrNoRows) {
					return nil
				}
				if qerr != nil {
					return qerr
				}
				if len(ps.QuarantinedDrivers) > 0 {
					return json.Unmarshal(ps.QuarantinedDrivers, &list)
				}
				return nil
			})
			return list, err
		}
		signerSeed := seed
		if box.Configured() {
			derivedSeed, derr := box.DeriveKey("cloudvm-tokendrop-ssh-client/v1")
			if derr != nil {
				return nil, fmt.Errorf("derive cloudvm tokendrop ssh signer seed: %w", derr)
			}
			signerSeed = derivedSeed
		}
		cloudVMSigner, err := cloudvm.DeriveTokenDropClientSigner(signerSeed)
		if box.Configured() {
			clear(signerSeed)
		}
		if err != nil {
			return nil, fmt.Errorf("derive cloudvm tokendrop ssh signer: %w", err)
		}
		cloudVMHostKeys := NewPGCloudVMHostKeyStore(db)
		extensions = append(extensions, computesdk.Registration(sandboxPublicHTTP, isProduction, quarantineLookup))
		extensions = append(extensions, nativesandbox.RegistrationsWithPolicy(sandboxPublicHTTP, sandboxSelfHostedHTTP, isProduction, quarantineLookup)...)
		extensions = append(extensions, cloudvm.RegistrationsWithOptions(sandboxPublicHTTP, cloudvm.Options{
			Production:            isProduction,
			Quarantine:            quarantineLookup,
			HostKeys:              cloudVMHostKeys,
			TokenDropClientSigner: cloudVMSigner,
			Allow:                 allow,
		})...)
		extensions = append(extensions, gpucontainer.RegistrationsWithOptions(sandboxPublicHTTP, gpucontainer.Options{
			Production: isProduction,
			Quarantine: quarantineLookup,
			Allow:      allow,
		})...)
	}
	driverRegistry, err := sandbox.NewRegistry(append(registrations, extensions...))
	if err != nil {
		return nil, fmt.Errorf("build sandbox registry: %w", err)
	}
	if err := lc.Sandboxes.SetRegistry(driverRegistry); err != nil {
		return nil, fmt.Errorf("configure sandbox router registry: %w", err)
	}
	if err := targets.SetSandboxRegistry(driverRegistry); err != nil {
		return nil, fmt.Errorf("configure target sandbox registry: %w", err)
	}
	targets.SetProductionMode(isProduction)
	lc.Controller.SetProductionMode(isProduction)
	lc.Controller.SetMigrationDriver(lifecycle.NewDefaultMigrationDriver(
		lc.Controller,
		lc.Sandboxes,
		lifecycle.NewTunnelMigrationNodeControl(lc.Controller),
	))
	var renewableDrivers []string
	for _, name := range driverRegistry.Keys() {
		registration, _ := driverRegistry.Lookup(name)
		if _, ok := registration.Driver.(sandbox.Renewer); ok {
			renewableDrivers = append(renewableDrivers, name)
		}
	}
	slices.Sort(renewableDrivers)
	renewer := service.NewSandboxRenewer(db, renewableDrivers, lc.Sandboxes.Renew, logger.With("component", "sandbox-renew"))
	sandboxHealth := service.NewSandboxTargetHealthSweeper(db, targets, logger.With("component", "sandbox-health"))
	images := service.K8sComponentImages{Operator: cfg.Tunnel.K8sOperatorImage, Egress: cfg.Tunnel.K8sEgressImage}
	if images.Operator == "" {
		images.Operator = "registry.cn-hangzhou.aliyuncs.com/opengent/operator:" + version.Version
	}
	if images.Egress == "" {
		images.Egress = "registry.cn-hangzhou.aliyuncs.com/opengent/egress:" + version.Version
	}
	k8sLogger := logger.With("component", "k8s-api")
	controllerLoggerOnce.Do(func() {
		ctrllog.SetLogger(logr.FromSlogHandler(k8sLogger.Handler()))
	})
	k8sAPI := service.NewK8sAPIRunner(targets, images, cfg.Lifecycle.ScheduleTimeout, k8sLogger)
	pairing := service.NewTrustedIssuer(db, assertions, lc.Controller)
	instances := service.NewInstanceService(db, rec, clk, lc.Queue, service.ConnectOptions{
		RuntimeStatus: lc.Controller.RuntimeStatus,
		Pairing:       pairing, EnvDomain: cfg.HTTP.EnvDomain, EnvScheme: cfg.HTTP.EnvScheme, EnvPort: cfg.HTTP.EnvPort,
		PreviewDomain: cfg.HTTP.PreviewDomain, IDE: lc.Controller, Sessions: lc.Controller, Logs: lc.Controller,
		SandboxRenew: func(ctx context.Context, inst provider.Instance) error {
			if lc.TargetTypes.typeOf(ctx, inst.TenantID, inst.TargetID) != "sandbox" {
				return nil
			}
			return lc.Sandboxes.Renew(ctx, inst)
		},
		TunnelProbe: lc.Controller.ProbeControlPort,
	})
	instances.SetSandboxCapabilities(targets.SandboxCapabilities)
	instances.SetSandboxCapabilitiesBatch(targets.SandboxCapabilitiesByTargets)
	instances.SetSandboxWakeKind(targets.SandboxWakeKind)
	instances.SetSandboxWakeKindBatch(targets.SandboxWakeKindsByTargets)
	lc.Controller.SetSandboxWakeKind(targets.SandboxWakeKind)
	registrySvc.SetSandboxTemplateCleaner(targets.SweepSandboxTemplates)
	mcpEndpoints.SetInstances(instances)
	if snapshotStorage != nil {
		lc.Controller.SetSnapshotStorage(snapshotStorage)
		instances.EnableSnapshots()
	}
	tenants := service.NewTenantService(db, rec, hasher, lc.Queue)
	tenants.SetNotifier(notifier, logger.With("component", "tenants"))
	breakGlass := service.NewBreakGlassService(db, rec, clk, notifier, instances, pairing, logger.With("component", "break-glass"))
	bus := pubsub.NewPostgres(db.Pool(), logger)
	service.SetModelGatewayCachePublisher(bus)
	policies := service.NewLifecyclePolicyService(db, rec, clk)
	tenantDomains := service.NewTenantDomainService(db, rec, clk)
	snapshots := service.NewSnapshotService(db, rec, snapshotObjects)
	runtimeRollouts := service.NewRuntimeRolloutService(db, lc.Queue, notifier, rec, logger.With("component", "runtime-rollout"))
	lc.Controller.SetRuntimeRolloutSweeper(runtimeRollouts)
	runtimeRollouts.SetActivity(lc.Controller)
	runtimeRollouts.SetIdleDrainer(lc.Controller)
	catalog := service.NewCatalogService(db, rec, clk)
	agentPackages = service.NewAgentPackageDelivery(db, artifactObjects, func(ctx context.Context, inst sqlc.AgentInstance) string {
		if !inst.TargetID.Valid {
			return ""
		}
		return lc.TargetTypes.typeOf(ctx, inst.TenantID, inst.TargetID.String)
	}, logger.With("component", "agent-packages"))
	instances.SetAgentPackageDelivery(agentPackages)
	t3Policies.SetAgentPackageDelivery(agentPackages)
	agentPackages.SetAudit(rec)
	agentPackages.SetPresignTTL(cfg.Agents.ArtifactPresignTTL)
	lc.Controller.SetAgentPackageSource(agentPackages.EnsurePackages)
	agentTransport := egress.GuardTransport(&http.Transport{Proxy: http.ProxyFromEnvironment, TLSHandshakeTimeout: 30 * time.Second}, nil)
	npmBuilder := &agentartifact.NPMBuilder{
		Registry:     acpAgents.Registry(),
		TarballHosts: cfg.Agents.NPMTarballHosts,
		HTTP:         &http.Client{Transport: agentTransport},
	}
	antigravityDiscoverer := &agentartifact.AntigravityManifestDiscoverer{
		ManifestBase: cfg.Agents.AntigravityManifestBase,
		HTTP:         &http.Client{Timeout: 30 * time.Second, Transport: agentTransport},
	}
	agentVersionSync := service.NewAgentVersionSyncer(db, rec, clk, npmBuilder, logger.With("component", "agent-version-sync"))
	agentVersionSync.SetManifestDiscoverer(antigravityDiscoverer)
	catalog.SetUpstreamSyncer(agentVersionSync)
	lc.Controller.SetAgentVersionSyncSweeper(agentVersionSync)
	if artifactObjects != nil {
		catalog.SetArtifactStorage(artifactObjects, lc.Queue.EnqueueAgentArtifactSweepNow)
		lc.Controller.SetAgentArtifactSweeper(service.NewAgentArtifactFetcher(db, rec, clk, artifactObjects,
			npmBuilder, logger.With("component", "agent-artifacts")))
		lc.Controller.SetAgentArtifactCollector(service.NewAgentArtifactGC(db, rec, clk, artifactGC, logger.With("component", "agent-artifact-gc")))
	}
	onRuntimeDefault := func(ctx context.Context, rv sqlc.RuntimeVersion) {
		if cfg.Lifecycle.PrewarmSandboxTemplates {
			targets.PrepareDefaultRuntimeTemplates(ctx, rv)
		}
	}
	onRuntimePublished := func(ctx context.Context, rv sqlc.RuntimeVersion) {
		if rv.IsDefault {
			onRuntimeDefault(ctx, rv)
		}
		n, err := runtimeRollouts.QueueRuntimeRebuilds(context.WithoutCancel(ctx), rv)
		if err != nil {
			logger.ErrorContext(ctx, "queue custom image rebuilds for the published runtime", "runtime_version_id", rv.ID, "error", err)
			return
		}
		if n > 0 {
			logger.InfoContext(ctx, "queued custom image rebuilds for the published runtime", "runtime_version_id", rv.ID, "builds", n)
		}
	}
	catalog.SetRuntimeInspector(func(ctx context.Context, imageRef string) (domain.RuntimeManifest, error) {
		return registry.FetchRuntimeManifest(ctx, imageRef, registry.InspectOptions{
			InsecureRegistries:   cfg.Runtime.InsecureRegistries,
			PrivateRegistries:    cfg.Runtime.PrivateRegistries,
			PlatformRegistryHost: cfg.Registry.Host,
			PlatformRegistryURL:  cfg.Registry.URL,
			PlatformSigner:       regSigner,
		})
	})
	catalog.SetRuntimePublishedHook(onRuntimePublished)
	catalog.SetRuntimeDefaultHook(onRuntimeDefault)
	runtimeVerifications := service.NewRuntimeVerificationService(db, rec, instances, lc.Controller)
	runtimeVerifications.SetGateBRunner(&service.ScriptedGateBRunner{
		Driver:         service.NewRuntimeAgentGateBDriver(lc.Controller),
		Sessions:       replay.NewPGSessionStore(db),
		FixtureForCLIs: replay.DefaultGateBFixtureForCLIs,
		Environment:    cfg.Mode,
		CountBodies:    service.NewPGGateBBodyCounter(db),
	})
	runtimeVerifications.SetRuntimePublishedHook(onRuntimePublished)
	catalog.SetRuntimeAutoVerifier(runtimeVerifications.StartIfConfigured)
	lc.Controller.SetRuntimeVerificationSweeper(runtimeVerifications)
	retryBootstrap, err := bootstrapRuntime(ctx, cfg.Runtime, catalog, logger.With("component", "runtime-bootstrap"))
	if err != nil {
		return nil, err
	}
	sso := service.NewSSOService(db, rec, box, authSvc,
		limiters.New("sso", cfg.Auth.LoginRateLimit, cfg.Auth.LoginRateWindow), clk, cfg.HTTP.PublicURL, logger, notifier, cfg.Mode == config.ModeDevelopment)
	sso.SetIDPEndpoints(idpEndpoints(cfg.IDP))
	sso.SetFlowV2(cfg.Auth.SSOFlowV2)
	quotas := service.NewQuotaService(db, rec)
	quotas.SetClock(clk)
	routeGroups := service.NewModelRouteGroupService(db, rec, clk).
		WithPluginIntegrityFailures(pluginIntegrityFailures)
	if gwClient != nil {
		routeGroups.WithHealthClient(gwClient).WithPIITestClient(gwClient)
	}
	routeGroups.SetInstanceSyncer(lc.Queue)
	modelGateway.SetInstanceSyncer(lc.Queue)
	providers.SetInstanceSyncer(lc.Queue)
	catalog.SetInstanceSyncer(lc.Queue)
	secretsSvc.SetInstanceSyncer(lc.Queue)
	modelGateway.SetAutoGroupReconciler(routeGroups)
	tenants.SetAutoGroupReconciler(routeGroups)
	alerts := service.NewAlertService(db, rec, box, mailer, lc.Queue, logger.With("component", "alerts"))
	lc.Controller.SetAlertDeliverer(alerts)
	modelGateway.SetAlertEmitter(alerts)
	otlpExporters := service.NewOTLPExporterService(db, rec, box, logger.With("component", "otlp"))
	providerPolicies := service.NewProviderPolicyService(db, rec, cfg.ModelGateway.Enabled, cfg.ModelGateway.PublicURL)
	providerPolicies.SetInstanceSyncer(lc.Queue)
	t3Policies.SetInstanceSyncer(lc.Queue)
	providerPolicies.SetEgressQueue(lc.Queue)
	providerPolicies.SetNotifier(notifier)
	providerPolicies.SetClock(clk)
	providerPolicies.SetLogger(logger.With("component", "provider-policy"))
	var providerPluginRuntime service.MagpiePluginRuntimeClient
	if gwClient != nil {
		providerPluginRuntime = gwClient
	}
	providerPlugins := service.NewModelGatewayProviderPluginService(db, rec, box, modelGateway, providerPluginRuntime, cfg.ModelGateway.PluginCatalogURL)
	evals := eval.NewService(eval.Options{
		Store:       db,
		Audit:       rec,
		Box:         box,
		Targets:     evalTargetLookup{db: db},
		Quotas:      evalQuotaChecker{db: db},
		Verifier:    evalVerifyExecutor{db: db, controller: lc.Controller},
		Provisioner: evalTrialProvisioner{instances: instances},
		DriveQueue:  lc.Queue,
		Now:         clk.Now,
	})
	lc.Controller.SetEvalTrialDriver(evals)
	members := service.NewMemberService(db, rec, hasher, clk, notifier, lc.Queue,
		limiters.New("members", cfg.Auth.LoginRateLimit, cfg.Auth.LoginRateWindow), logger.With("component", "members"))
	members.SetFailureLimiter(limiters.New("members:fail", cfg.Auth.LoginRateLimit, cfg.Auth.LoginRateWindow))
	signups := service.NewSignupService(db, hasher, rec, clk, notifier,
		limiters.New("signup", cfg.Signup.RateLimit, time.Hour), authSvc, cfg.Signup, logger.With("component", "signup"))
	signups.SetVerifyLimiter(limiters.New("signup:verify", cfg.Auth.LoginRateLimit, cfg.Auth.LoginRateWindow))
	multiCloud := service.NewMultiCloudService(db, rec)
	multiCloud.SetProductionMode(isProduction)
	multiCloud.SetMigrationEnqueuer(lc.Queue.EnqueueTargetMigration)
	api := &handler.API{
		InstanceClientVersionHeader: cfg.HTTP.InstanceClientVersionHeader,
		DB:                          db, Auth: authSvc, Me: service.NewMeService(db, rec).SetPortPreviewsEnabled(cfg.HTTP.PreviewDomain != ""), Clock: clk,
		Tenants: tenants, Projects: service.NewProjectService(db, rec, lc.Queue, snapshots),
		Members:          members,
		ServiceAccounts:  service.NewSAService(db, rec, clk),
		BreakGlass:       breakGlass,
		MCP:              mcpEndpoints,
		Signups:          signups,
		TenantDomains:    tenantDomains,
		Catalog:          catalog,
		ProviderPolicies: providerPolicies,
		T3Policies:       t3Policies,
		RuntimeRollouts:  runtimeRollouts, RuntimeVerifications: runtimeVerifications,
		Notifications: service.NewNotificationService(db, rec, clk),
		SSO:           sso,
		PublicURL:     cfg.HTTP.PublicURL,
		Translator:    tr,
		Targets:       targets,
		MultiCloud:    multiCloud,
		Instances:     instances,
		SystemStatus:  service.NewSystemStatusService(db, lc.Runner, targets, service.SystemStatusConfig{ModelGatewayEnabled: cfg.ModelGateway.Enabled, ModelGatewayDegraded: len(pluginIntegrityFailures) > 0}),

		ModelProviders:    providers,
		ModelGateway:      modelGateway,
		ModelRouteGroups:  routeGroups,
		Secrets:           secretsSvc,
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
		ProviderPlugins:      providerPlugins,
		ModelGatewayPolicies: service.NewModelGatewayPolicyService(db, rec, clk),
		ModelVirtualKeys:     service.NewModelVirtualKeyService(db, rec, clk, cfg.ModelGateway.Enabled, cfg.ModelGateway.PublicURL),
		Evals:                evals,
		Alerts:               alerts,
		OTLPExporters:        otlpExporters,
		Platform: service.NewPlatformService(db, rec, service.DeploymentInfo{
			PublicURL: cfg.HTTP.PublicURL, EnvDomain: cfg.HTTP.EnvDomain, RelayAvailable: install.RelayAvailable(),
			SandboxDrivers: driverRegistry.Keys(),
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
		ServiceAccountLimiter:     limiters.New("service-account", cfg.Auth.ServiceAccountRateLimit, time.Minute),
	})
	if err != nil {
		return nil, err
	}
	egressSvc := service.NewEgressService(db, rec, clk, lc.Queue, lc.Controller, notifier, logger.With("component", "egress"))
	api.Egress, api.EgressRequests, api.EgressBlocks = egressSvc, egressSvc, egressSvc
	platformRules := append(domain.PlatformEndpointEgressRules(cfg.Tunnel.EnrollPublicAddr),
		domain.PlatformEndpointEgressRules(cfg.Tunnel.CredentialPublicAddr)...)
	if snapshotStorage != nil {
		platformRules = append(platformRules, domain.ObjectStoreEgressRules(cfg.ObjectStore.Endpoint, cfg.ObjectStore.Secure, cfg.ObjectStore.Bucket)...)
	}
	egressSvc.SetPlatformRules(platformRules)
	egressSvc.SetCredentialSubstitution(cfg.Tunnel.CredentialPublicAddr != "")
	egressSvc.SetAgentPackageRegistry(acpAgents.Registry())
	egressSvc.SetPlatformEgress(lc.Sandboxes, install.PlatformEntry)
	lc.Sandboxes.Egress, lc.Sandboxes.EgressApplied = egressSvc.PlatformEgressFor, egressSvc.RecordPlatformEgress
	targets.SetEgressTranslator(egressSvc)
	lc.Controller.SetEgressSyncer(egressSvc)
	lc.Controller.SetNodeSettingsSyncer(service.NewNodeSettingsSyncer(db, lc.Controller, logger.With("component", "node-settings")))
	if buildOn {
		builds := service.NewImageBuildService(db, rec, clk, service.ImageBuildConfig{
			RequireSandbox: cfg.ImageBuild.RequireSandboxedBuilders, AllowTenantBuilders: cfg.ImageBuild.AllowTenantBuilders,
			ScanDBRepositories:     config.Repositories(cfg.ImageBuild.TrivyDBRepository),
			ScanJavaDBRepositories: config.Repositories(cfg.ImageBuild.TrivyJavaDBRepository),
		}, lc.Nodes, registrySvc, egressSvc, logger.With("component", "image-build"))
		if variantRepo := registrySvc.PlatformVariantRepository(); variantRepo != "" && regSigner != nil {
			inspectOpts := registry.InspectOptions{
				InsecureRegistries:   cfg.Runtime.InsecureRegistries,
				PrivateRegistries:    cfg.Runtime.PrivateRegistries,
				PlatformRegistryHost: cfg.Registry.Host,
				PlatformRegistryURL:  cfg.Registry.URL,
				PlatformSigner:       regSigner,
			}
			builds.SetRuntimeVariantResolver(service.NewRuntimeVariantResolver(db, func(ctx context.Context, fullImageRef, platform string, selectedCLIs []string) (registry.SynthesizedVariant, error) {
				return registry.SynthesizeRuntimeVariant(ctx, fullImageRef, platform, selectedCLIs, registry.SynthesizeOptions{
					InspectOptions:   inspectOpts,
					TargetRepository: variantRepo,
				})
			}, logger.With("component", "runtime-variants")))
		}
		customImages.SetBuilds(builds, lc.Queue.EnqueueImageBuildSweepNow)
		runtimeRollouts.SetImageBuilds(true, lc.Queue.EnqueueImageBuildSweepNow)
		instances.SetImageBuilds(true, lc.Queue.EnqueueImageBuildSweepNow)
		lc.Controller.SetImageBuildSweeper(builds)
	}
	lc.Controller.SetNotifier(notifier)
	lc.Controller.SetCapabilitySource(func(ctx context.Context, inst sqlc.AgentInstance, opts lifecycle.ConfigOptions) (*runtimeagent.Capabilities, error) {
		return caps.InstancePayloadWithReadiness(ctx, inst, opts.MCPGateway, domain.SecretDeliveryReadiness{
			UserIsolation:        opts.UserIsolation,
			RuntimeIdentityReady: opts.RuntimeIdentityReady,
			SecretInjectionReady: opts.SecretInjectionReady,
			T3EphemeralReady:     opts.T3EphemeralReady,
		})
	})
	lc.Controller.SetModelSource(gatewayModelSource(providers.InstanceGatewayModels, acpAgents.InstanceAgentsForConfig))
	caps.SetSyncer(lc.Queue)
	tenants.SetCapabilitySyncer(lc.Queue)
	caps.SetEgress(egressSvc)
	usage := service.NewUsageService(db, logger.With("component", "usage"))
	usage.SetAudit(rec)
	llmUsage := service.NewLLMUsageServiceWithUnknownAfter(db, logger.With("component", "llm-usage"), cfg.ModelGateway.AttemptUnknownAfter)
	llmUsage.SetAudit(rec)
	lc.Controller.SetUsageRoller(usageRollers{usage, llmUsage})
	api.Usage = usage
	api.LLMUsage = llmUsage
	lc.Controller.SetHibernateGraceSource(policies.HibernateGrace)
	lc.Controller.SetLifecyclePolicySource(policies.LifecyclePolicy)
	idle := service.NewIdleService(db, lc.Queue, lc.Controller, rec, logger.With("component", "idle"))
	idle.SetIdleDrainer(lc.Controller)
	idle.SetScheduledWaker(instances)
	lc.Controller.SetIdleSweeper(idle)
	sessionPolicy := domain.SessionRestartPolicy{
		IdleWindow: cfg.Sandbox.SessionRestartWindow, ForceMargin: cfg.Sandbox.SessionForceMargin,
		IdleQuiet: cfg.Sandbox.SessionIdleQuiet, Jitter: cfg.Sandbox.SessionRestartJitter,
	}
	targets.SetSessionRestartWindow(sessionPolicy.IdleWindow)
	sandboxSessions := service.NewSandboxSessionService(db, lc.Queue, lc.Sandboxes, lc.Controller, rec, notifier,
		service.SandboxSessionOptions{Policy: sessionPolicy, MaxRestarts: cfg.Sandbox.SessionMaxRestarts}, logger.With("component", "sandbox-session"))
	sandboxSessions.SetIdleDrainer(lc.Controller)
	lc.Controller.SetSandboxSessionSweeper(sandboxSessions)
	instances.SetSessionRestartPolicy(sandboxSessions.Policy())
	reclaim := service.NewReclaimService(db, lc.Queue, notifier, rec, logger.With("component", "reclaim"))
	if snapshotStorage != nil {
		reclaim.EnableSnapshots(snapshots)
	}
	lc.Controller.SetReclaimSweeper(reclaim)
	lc.Controller.SetBreakGlassSweeper(breakGlass)
	ephemeralSweeper := service.NewEphemeralLeaseSweeper(
		db,
		rec,
		func(ctx context.Context, inst sqlc.AgentInstance) service.EphemeralCleanupProvider {
			return lc.Controller.EphemeralCleanupProvider(ctx, inst)
		},
		logger.With("component", "ephemeral-sweeper"),
	)
	ephemeralSweeper.SetQueue(lc.Queue)
	lc.Controller.SetEphemeralPurgeFinalizer(ephemeralSweeper.FinalizePurgedLeaseInTx)
	lc.Controller.SetEphemeralLeaseSweeper(ephemeralSweeper)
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
	snapshotSchedule.SetActivity(lc.Controller)
	snapshotSchedule.SetIdleDrainer(lc.Controller)
	lc.Controller.SetSnapshotScheduler(snapshotSchedule)
	builtOK = true
	return &Server{Registry: registrySvc, TenantDomains: tenantDomains, RuntimeRollouts: runtimeRollouts, RuntimeVerifications: runtimeVerifications, Evals: evals, Reclaim: reclaim, BreakGlass: breakGlass, EphemeralSweeper: ephemeralSweeper, TenantDeletion: tenantDeletion, SnapshotSchedule: snapshotSchedule, ModelSync: modelGateway, ModelProviders: providers, Handler: h, Nodes: nodes, InstanceTunnels: instanceTunnels, Targets: targets, Egress: egressSvc, CA: ca, Lifecycle: lc, Bus: bus, DB: db, K8sAPI: k8sAPI, SandboxRenewer: renewer, SandboxHealth: sandboxHealth, SandboxSessions: sandboxSessions, retryRuntimeBootstrap: retryBootstrap, closeLimiters: limiters.Close}, nil
}

func gatewayModelSource(source lifecycle.ModelSource, resolve func(context.Context, sqlc.AgentInstance, runtimeagent.ConfigRequest) ([]adapter.ACPAgent, error)) lifecycle.ModelSource {
	return func(ctx context.Context, inst sqlc.AgentInstance, opts lifecycle.ConfigOptions) (runtimeagent.ModelsRequest, bool, error) {
		models, ok, err := source(ctx, inst, opts)
		if err != nil || !ok || !opts.ProviderHotReload {
			return models, ok, err
		}
		agents, aerr := resolve(ctx, inst, runtimeagent.ConfigRequest{
			ModelGatewayOnly: true,
			ModelProviders:   models.ModelProviders,
		})
		if aerr != nil {
			return runtimeagent.ModelsRequest{}, false, fmt.Errorf("resolve ACP agents for model sync: %w", aerr)
		}
		models.ACPAgentsSet = true
		models.ACPAgents = agents
		return models, true, nil
	}
}

func parseOpenSandboxMigrationAttempt(suffix string) (action string, fence uint64, ok bool) {
	act, fenceText, hasDot := strings.Cut(suffix, ".")
	if !hasDot || act == "" || fenceText == "" || strings.Contains(fenceText, ".") {
		return "", 0, false
	}
	switch act {
	case "cand", "act", "freeze", "park", "cleanup", "restore":
	default:
		return "", 0, false
	}
	parsed, err := strconv.ParseInt(fenceText, 10, 64)
	if err != nil || parsed <= 0 || strconv.FormatInt(parsed, 10) != fenceText {
		return "", 0, false
	}
	return act, uint64(parsed), true
}

func verifyOpenSandboxDispatch(ctx context.Context, db *store.Store, isProduction bool, target sandbox.Target, instance provider.Instance, attemptID string, fenceSeq uint64) error {
	if target.TenantID == "" || target.ID == "" || instance.ID == "" || instance.TenantID != target.TenantID ||
		instance.ProjectID == "" || instance.TargetID != target.ID || fenceSeq == 0 || target.Driver != domain.SandboxDriverOpenSandbox {
		return errors.New("opensandbox dispatch is missing trusted identity or fencing data")
	}
	opID, attemptSuffix, ok := strings.Cut(attemptID, ".")
	if !ok || opID == "" || attemptSuffix == "" {
		return errors.New("opensandbox dispatch attempt is invalid")
	}
	return db.WithScope(ctx, store.Scope{TenantID: target.TenantID}, func(q *sqlc.Queries) error {
		ps, err := q.LockPlatformSettingsForShare(ctx)
		if err != nil {
			return err
		}
		current, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: target.TenantID, ID: instance.ID})
		if err != nil {
			return err
		}
		if current.ProjectID != instance.ProjectID {
			return errors.New("opensandbox instance project mismatch")
		}
		cfg, err := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: target.TenantID, TargetID: target.ID})
		if err != nil {
			return err
		}
		if cfg.Driver != target.Driver || cfg.ConfigurationRevision != target.ConfigurationRevision ||
			(target.CredentialVersionID != "" && cfg.CurrentCredentialVersionID.String != target.CredentialVersionID) {
			return errors.New("opensandbox configuration changed before dispatch")
		}
		op, err := q.GetLatestOperation(ctx, sqlc.GetLatestOperationParams{TenantID: target.TenantID, InstanceID: instance.ID})
		if err != nil {
			return err
		}
		if current.ActiveMigrationID.Valid && current.ActiveMigrationID.String != "" && op.Phase == "migration" {
			if op.ID != opID || op.Status != lifecycle.OpStatusRunning || op.WithdrawReason != "" || op.NodeResult != "" {
				return errors.New("opensandbox migration dispatch operation is no longer current")
			}
			action, parsedFence, validAttempt := parseOpenSandboxMigrationAttempt(attemptSuffix)
			if !validAttempt || parsedFence != fenceSeq {
				return errors.New("opensandbox migration dispatch attempt suffix or fence is invalid")
			}
			mig, merr := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{
				TenantID: target.TenantID,
				ID:       current.ActiveMigrationID.String,
			})
			if merr != nil {
				return merr
			}
			if mig.CompletedAt.Valid || mig.OperationID != opID {
				return errors.New("opensandbox migration is no longer active")
			}
			var (
				allowedPhases    []string
				expectedTargetID string
				expectedRole     string
				expectedGen      int32
				allowCancel      bool
				checkAdmission   bool
			)
			switch action {
			case "cand":
				allowedPhases = []string{string(domain.MigrationPhaseProvisionCandidate)}
				expectedTargetID = mig.DestinationTargetID
				expectedRole = "migration_candidate"
				expectedGen = mig.DestinationGeneration
				checkAdmission = true
			case "act":
				allowedPhases = []string{string(domain.MigrationPhaseActivatingDestination)}
				expectedTargetID = mig.DestinationTargetID
				expectedRole = "active"
				expectedGen = mig.DestinationGeneration
				checkAdmission = true
			case "freeze":
				allowedPhases = []string{string(domain.MigrationPhasePending), string(domain.MigrationPhaseFreezeAndCapture)}
				expectedTargetID = mig.SourceTargetID
				expectedRole = "active"
				expectedGen = mig.SourceGeneration
			case "park":
				allowedPhases = []string{string(domain.MigrationPhaseParkingDestination)}
				expectedTargetID = mig.DestinationTargetID
				expectedRole = "active"
				expectedGen = mig.DestinationGeneration
			case "cleanup":
				allowedPhases = []string{string(domain.MigrationPhaseRollbackSource)}
				expectedTargetID = mig.DestinationTargetID
				expectedRole = "migration_candidate"
				expectedGen = mig.DestinationGeneration
				allowCancel = true
			case "restore":
				allowedPhases = []string{string(domain.MigrationPhaseRollbackSource)}
				expectedTargetID = mig.SourceTargetID
				expectedRole = "active"
				expectedGen = mig.SourceGeneration
				allowCancel = true
				checkAdmission = true
			default:
				return errors.New("opensandbox migration dispatch action is not allowed")
			}
			if !slices.Contains(allowedPhases, mig.Phase) {
				return fmt.Errorf("opensandbox migration phase %q does not allow action %q", mig.Phase, action)
			}
			if target.ID != expectedTargetID {
				return errors.New("opensandbox migration target does not match action target")
			}
			if !allowCancel && op.CancelRequestedAt.Valid {
				return errors.New("opensandbox migration dispatch cancelled")
			}
			if checkAdmission {
				var quarantined []string
				if len(ps.QuarantinedDrivers) > 0 {
					if err := json.Unmarshal(ps.QuarantinedDrivers, &quarantined); err != nil {
						return fmt.Errorf("decode quarantined_drivers: %w", err)
					}
				}
				if err := domain.CheckTargetDriverAdmission(target.Driver, isProduction, quarantined, !isProduction); err != nil {
					return err
				}
			}
			plms, perr := q.LockSandboxPlacementsForInstance(ctx, sqlc.LockSandboxPlacementsForInstanceParams{
				TenantID:   target.TenantID,
				InstanceID: instance.ID,
			})
			if perr != nil {
				return perr
			}
			for _, p := range plms {
				if !p.FinishedAt.Valid && p.TargetID == expectedTargetID && p.Role == expectedRole &&
					p.DataGeneration == expectedGen && p.FenceSeq > 0 && uint64(p.FenceSeq) == fenceSeq {
					return nil
				}
			}
			return errors.New("opensandbox migration placement or fence is stale")
		}
		attempt, err := strconv.ParseInt(attemptSuffix, 10, 32)
		if err != nil || attempt <= 0 || strconv.FormatInt(attempt, 10) != attemptSuffix {
			return errors.New("opensandbox dispatch attempt is invalid")
		}
		if !current.TargetID.Valid || current.TargetID.String != target.ID || current.Revision <= 0 || uint64(current.Revision) != fenceSeq {
			return errors.New("opensandbox placement or dispatch fence is stale")
		}
		if op.ID != opID || op.Status != lifecycle.OpStatusRunning || !strings.HasPrefix(op.Phase, "await_") || int64(op.Attempts) != attempt || op.CancelRequestedAt.Valid || op.WithdrawReason != "" || op.NodeResult != "" {
			return errors.New("opensandbox dispatch operation is no longer current")
		}
		return nil
	})
}

func buildModelGateway(cfg *config.Server, db *store.Store, credClient *gateway.ConnectionTestClient, rec *audit.Recorder, box *secret.Box, logger *slog.Logger) (*service.ModelGatewayService, *gateway.ConnectionTestClient, error) {
	s := service.NewModelGatewayService(db, rec, box).WithProbeLimiter(service.NewPGProbeLimiter(db, clock.Real{}))
	if !cfg.ModelGateway.Enabled {
		return s, nil, nil
	}
	if credClient != nil {
		return s.WithConnectionTester(credClient).WithManagementReader(credClient), credClient, nil
	}
	logger.Warn("model gateway connection tests are unavailable: tunnel.credential_addr or the platform CA is not configured")
	return s, nil, nil
}

type Lifecycle struct {
	Controller     *lifecycle.Controller
	Queue          *lifecycle.Queue
	Runner         *lifecycle.Runner
	Nodes          tunnel.NodeControl
	Sandboxes      *sandbox.Router
	NodeProvider   *k8s.APIBootstrap
	TargetTypes    *targetTypes
	StartupMetrics *lifecycle.StartupMetrics
}

func buildLifecycle(cfg *config.Server, db *store.Store, ca *pki.CA, rec *audit.Recorder, config lifecycle.ConfigSource,
	tunnelBootstrap func(context.Context, sqlc.AgentInstance, bool) (map[string]string, error), logger *slog.Logger,
) (*Lifecycle, error) {
	var startupMetrics *lifecycle.StartupMetrics
	if cfg.Lifecycle.MetricsListenAddr != "" {
		startupMetrics = lifecycle.NewStartupMetrics()
	}
	opts := lifecycle.Options{
		Logger: logger.With("component", "lifecycle"), Store: db, Audit: rec, Nodes: offlineNodes{}, Config: config,
		TunnelBootstrap: tunnelBootstrap, Metrics: startupMetrics,
		EnsureTimeout: cfg.Lifecycle.EnsureTimeout, ReadyTimeout: cfg.Lifecycle.ReadyTimeout, StopGrace: cfg.Lifecycle.StopGrace,
		ScheduleTimeout: cfg.Lifecycle.ScheduleTimeout, IdleCheckInterval: cfg.Lifecycle.IdleCheckInterval,
		PollInterval: cfg.Lifecycle.PollInterval, FetchPollInterval: cfg.Lifecycle.FetchPollInterval,
	}
	if ca != nil {
		dynCert, err := pki.NewDynamicPlatformClientCert(ca, "control-plane", 90*24*time.Hour)
		if err != nil {
			return nil, err
		}
		initialCert, err := dynCert.Certificate()
		if err != nil {
			return nil, err
		}
		opts.PlatformCert = *initialCert
		opts.GetPlatformClientCert = dynCert.GetClientCertificate
		opts.PlatformCAPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Certificate().Raw}))
		if cfg.Tunnel.ControlAddr != "" {
			client, err := tunnel.NewDynamicControlClient(cfg.Tunnel.ControlAddr, cfg.Tunnel.ServerName, dynCert, ca)
			if err != nil {
				return nil, err
			}
			opts.Nodes = client
		}
	}
	if opts.Nodes == (offlineNodes{}) {
		logger.Warn("tunnel.control_addr or the platform CA is not configured; instance operations cannot reach nodes")
	}
	var c *lifecycle.Controller
	router := &sandbox.Router{
		Drivers: map[string]sandbox.Driver{}, Dialer: instancetunnel.Dialer{Nodes: opts.Nodes},
		Report: func(ctx context.Context, attemptID string, err error) error {
			return c.RecordProviderResult(ctx, attemptID, err)
		},
		VerifyStopAttempt: func(ctx context.Context, inst provider.Instance, attemptID string) (bool, error) {
			return c.IsStopAttemptActive(ctx, inst.TenantID, attemptID)
		},
		Logger:  logger.With("component", "sandbox"),
		Timeout: cfg.Lifecycle.EnsureTimeout,
	}
	nodes := &k8s.APIBootstrap{NodeProvider: node.New(opts.Nodes)}
	types := &targetTypes{db: db, types: map[string]string{}}
	opts.ProviderFor = func(ctx context.Context, inst sqlc.AgentInstance) lifecycle.Provider {
		if inst.NodeID.Valid || !inst.TargetID.Valid || !types.sandbox(ctx, inst.TenantID, inst.TargetID.String) {
			return nodes
		}
		return router
	}
	opts.TargetTypeFor = func(ctx context.Context, inst sqlc.AgentInstance) string {
		if !inst.TargetID.Valid {
			return ""
		}
		return types.typeOf(ctx, inst.TenantID, inst.TargetID.String)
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
	return &Lifecycle{Controller: c, Queue: q, Runner: runner, Nodes: opts.Nodes, Sandboxes: router, NodeProvider: nodes, TargetTypes: types, StartupMetrics: startupMetrics}, nil
}

type targetTypes struct {
	db    *store.Store
	mu    sync.Mutex
	types map[string]string
}

func (t *targetTypes) sandbox(ctx context.Context, tenantID, targetID string) bool {
	return t.typeOf(ctx, tenantID, targetID) == "sandbox"
}

func (t *targetTypes) typeOf(ctx context.Context, tenantID, targetID string) string {
	key := tenantID + "\x00" + targetID
	t.mu.Lock()
	typ, ok := t.types[key]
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
		t.types[key] = typ
		t.mu.Unlock()
	}
	return typ
}

type offlineNodes struct{}

func (offlineNodes) Send(context.Context, string, *tunnelv1.ControlMessage) error {
	return tunnel.ErrNodeOffline
}

func (offlineNodes) OpenStream(context.Context, string, string, uint32) (net.Conn, error) {
	return nil, tunnel.ErrNodeOffline
}

func serveEnrollment(cfg *config.Server, built *Server, logger *slog.Logger) (func(), <-chan error, error) {
	if built.CA == nil {
		return nil, nil, errors.New("node enrollment requires the platform CA (tunnel.ca_cert_file / tunnel.ca_key_file)")
	}
	dynCert, err := pki.NewDynamicServerCert(built.CA, []string{cfg.Tunnel.ServerName}, 90*24*time.Hour)
	if err != nil {
		return nil, nil, err
	}
	lis, err := net.Listen("tcp", cfg.Tunnel.EnrollListenAddr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen %s: %w", cfg.Tunnel.EnrollListenAddr, err)
	}
	gs := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS13, GetCertificate: dynCert.GetCertificate})))
	tunnelv1.RegisterEnrollmentServiceServer(gs, &tunnel.EnrollmentServer{
		CA: built.CA, Redeemer: built.Nodes, Instances: built.InstanceTunnels, CertTTL: cfg.Tunnel.NodeCertTTL, Logger: logger,
	})
	stop, errc := gatewayapp.ServeGRPC(gs, lis, "node enrollment", logger)
	return stop, errc, nil
}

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

type usageRollers []lifecycle.UsageRoller

func (rs usageRollers) RollupUsage(ctx context.Context, now time.Time) error {
	var errs []error
	for _, r := range rs {
		if err := r.RollupUsage(ctx, now); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

var bootstrapRuntimeRetryDelays = []time.Duration{
	15 * time.Second,
	30 * time.Second,
	time.Minute,
	2 * time.Minute,
	5 * time.Minute,
	10 * time.Minute,
}

func isPermanentBootstrapError(err error) bool {
	if err == nil {
		return false
	}
	switch errs.From(err).Code {
	case errs.CodeInvalidArgument, errs.CodeAddressNotAllowed, errs.CodeConflict:
		return true
	default:
		return false
	}
}

func bootstrapRuntime(ctx context.Context, cfg config.RuntimeConfig, catalog *service.CatalogService, logger *slog.Logger) (func(context.Context), error) {
	if strings.TrimSpace(cfg.BootstrapImageRef) == "" {
		return nil, nil
	}
	input := service.BootstrapRuntimeInput{
		Image:        cfg.BootstrapImageRef,
		ManifestFile: cfg.BootstrapManifestFile,
	}
	bootCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	res, err := catalog.BootstrapRuntime(bootCtx, input)
	cancel()
	if err != nil {
		if strings.TrimSpace(cfg.BootstrapManifestFile) != "" {
			return nil, fmt.Errorf("bootstrap runtime %s: %w", cfg.BootstrapImageRef, err)
		}
		if isPermanentBootstrapError(err) {
			logger.ErrorContext(ctx, "bootstrap runtime registration failed permanently; continuing startup without retry", "image", cfg.BootstrapImageRef, "error", err)
			return nil, nil
		}
		logger.WarnContext(ctx, "bootstrap runtime registration failed on startup; scheduling background retries", "image", cfg.BootstrapImageRef, "error", err)
		return func(runCtx context.Context) {
			retryBootstrapRuntime(runCtx, bootstrapRuntimeRetryDelays, cfg.BootstrapImageRef, func(attemptCtx context.Context) (service.RegisterRuntimeResult, error) {
				callCtx, callCancel := context.WithTimeout(attemptCtx, 30*time.Second)
				defer callCancel()
				return catalog.BootstrapRuntime(callCtx, input)
			}, logger)
		}, nil
	}
	logger.InfoContext(ctx, "bootstrapped runtime version",
		"runtime_version_id", res.Runtime.ID,
		"version", res.Runtime.Version,
		"created", res.Created,
		"verification_id", res.VerificationID,
	)
	return nil, nil
}

func retryBootstrapRuntime(
	ctx context.Context,
	delays []time.Duration,
	imageRef string,
	attempt func(context.Context) (service.RegisterRuntimeResult, error),
	logger *slog.Logger,
) {
	for i, delay := range delays {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		res, err := attempt(ctx)
		if err == nil {
			logger.InfoContext(ctx, "bootstrapped runtime version after retry",
				"attempt", i+1,
				"runtime_version_id", res.Runtime.ID,
				"version", res.Runtime.Version,
				"created", res.Created,
				"verification_id", res.VerificationID,
			)
			return
		}
		if ctx.Err() != nil {
			return
		}
		if isPermanentBootstrapError(err) {
			logger.ErrorContext(ctx, "bootstrap runtime retry failed permanently; stopping retries", "attempt", i+1, "image", imageRef, "error", err)
			return
		}
		logger.WarnContext(ctx, "bootstrap runtime retry failed", "attempt", i+1, "image", imageRef, "error", err)
	}
	logger.ErrorContext(ctx, "bootstrap runtime registration exhausted retries", "image", imageRef)
}

func buildRegistry(cfg *config.Server, db *store.Store, box *secret.Box, rec *audit.Recorder, clk clock.Clock,
	limiters *ratelimit.Factory, logger *slog.Logger,
) (*service.RegistryService, *registry.Signer, error) {
	r := cfg.Registry
	rc := service.RegistryConfig{
		Enabled: r.Enabled, Host: r.Host, Namespace: r.Namespace, PullTokenTTL: r.PullTokenTTL, RobotTokenTTL: r.RobotTokenTTL,
		RobotTTL: r.RobotTTL, RobotRotateBefore: r.RobotRotateBefore,
	}
	attachLimiters := func(svc *service.RegistryService) *service.RegistryService {
		ipLimit := r.TokenRateLimit
		if ipLimit <= 0 {
			ipLimit = 300
		}
		failLimit := r.TokenAuthFailureLimit
		if failLimit <= 0 {
			failLimit = 20
		}
		if limiters != nil {
			svc.SetLimiters(
				limiters.New("registry:ip", ipLimit, time.Minute),
				limiters.New("registry:fail", failLimit, time.Minute),
			)
		}
		return svc
	}
	if !r.Enabled {
		return attachLimiters(service.NewRegistryService(db, box, rec, clk, rc, nil, nil, logger)), nil, nil
	}
	keyPEM, certPEM, err := registry.LoadKeyPair(r.TokenKeyFile, r.TokenCertFile, r.TokenKeyGenerate, clk.Now())
	if err != nil {
		return nil, nil, err
	}
	signer, err := registry.NewSigner(keyPEM, certPEM, r.Issuer, r.Service, clk)
	if err != nil {
		return nil, nil, err
	}
	var client *registry.Client
	if r.URL != "" {
		u, err := url.Parse(r.URL)
		if err != nil {
			return nil, nil, fmt.Errorf("registry.url: %w", err)
		}
		client = registry.NewClient(u, nil)
	}
	return attachLimiters(service.NewRegistryService(db, box, rec, clk, rc, signer, client, logger)), signer, nil
}

func serveLifecycleMetrics(m *lifecycle.StartupMetrics, addr string, logger *slog.Logger) (func(), error) {
	reg := prometheus.NewRegistry()
	if err := m.Register(reg); err != nil {
		return nil, fmt.Errorf("register lifecycle startup metrics: %w", err)
	}
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return appshutdown.ServeMetrics(reg, addr, "lifecycle metrics", logger)
}

type pgCloudVMHostKeyStore struct {
	db       *store.Store
	mu       sync.Mutex
	volatile map[string]cloudvm.HostKeyBinding
}

func NewPGCloudVMHostKeyStore(db *store.Store) cloudvm.HostKeyStore {
	return &pgCloudVMHostKeyStore{
		db:       db,
		volatile: map[string]cloudvm.HostKeyBinding{},
	}
}

func (s *pgCloudVMHostKeyStore) cacheKey(t sandbox.Target, inst provider.Instance) string {
	return t.TenantID + "\x00" + t.ID + "\x00" + inst.ID
}

func (s *pgCloudVMHostKeyStore) LookupHostKeyBinding(ctx context.Context, t sandbox.Target, inst provider.Instance) (cloudvm.HostKeyBinding, bool, error) {
	if s == nil || s.db == nil {
		return cloudvm.HostKeyBinding{}, false, errors.New("cloudvm host key store database is not configured")
	}
	var (
		binding cloudvm.HostKeyBinding
		found   bool
	)
	err := s.db.WithScopeTx(ctx, store.Scope{TenantID: t.TenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			SELECT id, provider_handle, expected_ssh_host_pubkey
			FROM sandbox_instance_placements
			WHERE tenant_id = $1 AND instance_id = $2 AND target_id = $3 AND finished_at IS NULL
			  AND role IN ('active', 'migration_candidate', 'provisioning')
			ORDER BY CASE role WHEN 'active' THEN 0 WHEN 'migration_candidate' THEN 1 WHEN 'provisioning' THEN 2 ELSE 3 END,
			         updated_at DESC, id DESC
			LIMIT 1`,
			t.TenantID, inst.ID, t.ID,
		).Scan(&binding.PlacementID, &binding.ProviderHandle, &binding.HostPubKey)
		if err == nil {
			found = true
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		err = tx.QueryRow(ctx, `
			SELECT id, provider_handle, expected_ssh_host_pubkey
			FROM sandbox_creation_intents
			WHERE tenant_id = $1 AND instance_id = $2 AND target_id = $3 AND finished_at IS NULL
			  AND state IN ('reserved', 'dispatched')
			ORDER BY attempt_seq DESC, updated_at DESC, id DESC
			LIMIT 1`,
			t.TenantID, inst.ID, t.ID,
		).Scan(&binding.PlacementID, &binding.ProviderHandle, &binding.HostPubKey)
		if err == nil {
			found = true
			return nil
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil || !found {
		return cloudvm.HostKeyBinding{}, false, err
	}
	s.mu.Lock()
	if cached, ok := s.volatile[s.cacheKey(t, inst)]; ok && cached.PlacementID == binding.PlacementID {
		binding.SSHAddr = cached.SSHAddr
		binding.RunID = cached.RunID
		binding.Repair = cached.Repair
		if binding.ProviderHandle == "" {
			binding.ProviderHandle = cached.ProviderHandle
		}
	}
	s.mu.Unlock()
	return binding, true, nil
}

func (s *pgCloudVMHostKeyStore) SaveHostKeyBinding(ctx context.Context, t sandbox.Target, inst provider.Instance, binding cloudvm.HostKeyBinding) error {
	if s == nil || s.db == nil {
		return errors.New("cloudvm host key store database is not configured")
	}
	placementID := strings.TrimSpace(binding.PlacementID)
	if placementID == "" {
		return fmt.Errorf("%w: placement_id is required to persist cloudvm host key binding", cloudvm.ErrHostKeyBindingMissing)
	}
	err := s.db.WithScopeTx(ctx, store.Scope{TenantID: t.TenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		tag, uerr := tx.Exec(ctx, `
			UPDATE sandbox_instance_placements
			SET expected_ssh_host_pubkey = CASE WHEN $5 <> '' THEN $5 ELSE expected_ssh_host_pubkey END,
			    provider_handle = CASE WHEN $6 <> '' THEN $6 ELSE provider_handle END,
			    create_outcome_state = CASE
			        WHEN $6 <> '' AND create_outcome_state IN ('not_dispatched', 'dispatched_unknown') THEN 'created_verified'
			        WHEN $5 <> '' AND create_outcome_state = 'not_dispatched' THEN 'dispatched_unknown'
			        ELSE create_outcome_state
			    END,
			    create_dispatched_at = CASE
			        WHEN $5 <> '' AND create_dispatched_at IS NULL THEN now()
			        ELSE create_dispatched_at
			    END,
			    updated_at = now()
			WHERE tenant_id = $1 AND id = $2 AND instance_id = $3 AND target_id = $4
			  AND finished_at IS NULL
			  AND role IN ('active', 'migration_candidate', 'provisioning')
			  AND ($5 = '' OR expected_ssh_host_pubkey = '' OR expected_ssh_host_pubkey = $5)
			  AND ($6 = '' OR provider_handle = '' OR provider_handle = $6)`,
			t.TenantID, placementID, inst.ID, t.ID, binding.HostPubKey, binding.ProviderHandle,
		)
		if uerr != nil {
			return uerr
		}
		rows := tag.RowsAffected()
		if rows == 0 {
			tag, uerr = tx.Exec(ctx, `
				UPDATE sandbox_creation_intents
				SET expected_ssh_host_pubkey = CASE WHEN $5 <> '' THEN $5 ELSE expected_ssh_host_pubkey END,
				    provider_handle = CASE WHEN $6 <> '' THEN $6 ELSE provider_handle END,
				    state = CASE
				        WHEN $5 <> '' AND state = 'reserved' THEN 'dispatched'
				        ELSE state
				    END,
				    create_outcome_state = CASE
				        WHEN $6 <> '' AND create_outcome_state IN ('not_dispatched', 'dispatched_unknown') THEN 'created_verified'
				        WHEN $5 <> '' AND create_outcome_state = 'not_dispatched' THEN 'dispatched_unknown'
				        ELSE create_outcome_state
				    END,
				    create_dispatched_at = CASE
				        WHEN $5 <> '' AND create_dispatched_at IS NULL THEN now()
				        ELSE create_dispatched_at
				    END,
				    updated_at = now()
				WHERE tenant_id = $1 AND id = $2 AND instance_id = $3 AND target_id = $4
				  AND finished_at IS NULL
				  AND state IN ('reserved', 'dispatched')
				  AND ($5 = '' OR expected_ssh_host_pubkey = '' OR expected_ssh_host_pubkey = $5)
				  AND ($6 = '' OR provider_handle = '' OR provider_handle = $6)`,
				t.TenantID, placementID, inst.ID, t.ID, binding.HostPubKey, binding.ProviderHandle,
			)
			if uerr != nil {
				return uerr
			}
			rows = tag.RowsAffected()
		}
		if rows == 0 {
			return fmt.Errorf("%w: exact placement or intent %q not found or mismatched for instance %s on target %s",
				cloudvm.ErrHostKeyBindingMismatch, placementID, inst.ID, t.ID)
		}
		return nil
	})
	if err != nil {
		return err
	}
	binding.PlacementID = placementID
	s.mu.Lock()
	s.volatile[s.cacheKey(t, inst)] = binding
	s.mu.Unlock()
	return nil
}

func (s *pgCloudVMHostKeyStore) DeleteHostKeyBinding(_ context.Context, t sandbox.Target, inst provider.Instance) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	delete(s.volatile, s.cacheKey(t, inst))
	s.mu.Unlock()
	return nil
}
