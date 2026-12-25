package gatewayapp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"google.golang.org/grpc"

	"github.com/opengent7/opengent/server/internal/app/apphttp"
	"github.com/opengent7/opengent/server/internal/app/apppki"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/cache"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/eval"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/modelgateway/catalog"
	"github.com/opengent7/opengent/server/internal/modelgateway/magpieplugin"
	"github.com/opengent7/opengent/server/internal/modelgateway/pii"
	"github.com/opengent7/opengent/server/internal/modelgateway/replay"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/pubsub"
	"github.com/opengent7/opengent/server/internal/ratelimit"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/telemetry"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

func RunGateway(ctx context.Context, cfg *config.Gateway, logger *slog.Logger) error {
	if cfg.Tunnel.HubListenAddr == "" {
		return errors.New("nothing to serve: tunnel.hub_listen_addr is not set")
	}
	db, err := store.Open(ctx, cfg.Database.URL, cfg.Database.MaxConns, cfg.Database.AppRole)
	if err != nil {
		return err
	}
	defer db.Close()
	ca, err := apppki.LoadCAFiles(cfg.Tunnel, false, logger)
	if err != nil {
		return err
	}
	clk := clock.Real{}
	queue, err := lifecycle.NewInsertOnlyQueue(db.Pool(), logger.With("component", "river"))
	if err != nil {
		return err
	}
	tr, err := i18n.New()
	if err != nil {
		return err
	}
	owners, err := cache.New(cache.Config{Driver: cfg.Cache.Driver, RedisURL: cfg.Cache.RedisURL})
	if err != nil {
		return err
	}
	defer func() { _ = owners.Close() }()
	limiters := ratelimit.NewFactoryFromCache(owners, "", clk, logger.With("component", "ratelimit"))
	self := cfg.Tunnel.ControlAdvertiseAddr
	instances := service.NewInstanceTunnelService(db, clk, service.InstallInfo{}, logger.With("component", "instance-tunnel")).WithAudit(audit.NewRecorder(clk))
	instances.SetEgressSync(queue.EnqueueEgressSyncNow)
	instances.SetOperationWake(queue.WakeOperation)
	tunnelEgress := egress.NewTunnelEgress(egress.TunnelEgressConfig{
		SendBlocks: instances.RecordEgressBlocks, Logger: logger.With("component", "tunnel-egress"),
		BlockPrivate: true,
	})
	go tunnelEgress.Run(ctx)
	hub := tunnel.NewHub(tunnel.HubConfig{
		Logger: logger, Handler: service.NewNodeService(db, audit.NewRecorder(clk), clk, queue, tr, logger),
		Instances: instances, Egress: tunnelEgress,
		CA: ca, CertTTL: cfg.Tunnel.NodeCertTTL, Owners: owners, Self: self,
	})
	nodes, closePeers, err := gatewayRouter(hub, ca, cfg.Tunnel.ServerName, self, logger)
	if err != nil {
		return err
	}
	defer closePeers()
	relayLn := newRelayListeners(cfg)
	stop, errc, err := ServeHub(hub, ca, cfg.Tunnel.ServerName, cfg.Tunnel.HubListenAddr, logger, extra(relayLn.hub)...)
	if err != nil {
		return err
	}
	defer stop()
	var controlErr <-chan error
	if cfg.Tunnel.ControlListenAddr != "" {
		stopControl, errc, err := ServeNodeControl(nodes, ca, cfg.Tunnel.ServerName, cfg.Tunnel.ControlListenAddr, logger)
		if err != nil {
			return err
		}
		defer stopControl()
		controlErr = errc
	}
	var credErr <-chan error
	var modelProxy *gateway.CredentialProxy
	if cfg.Tunnel.CredentialListenAddr != "" {
		masterKey, err := secret.ParseMasterKey(cfg.Secrets.MasterKey)
		if err != nil {
			return err
		}
		box, err := secret.New(masterKey)
		if err != nil {
			return err
		}
		box.SetLegacyAADWrite(cfg.Secrets.LegacyAADWrite)
		if !box.Configured() {
			return errors.New("the credential proxy requires secrets.master_key")
		}
		bus := pubsub.NewPostgres(db.Pool(), logger.With("component", "pubsub"))
		defer bus.Close()
		service.SetModelGatewayCachePublisher(bus)
		proxy, err := newCredentialProxyWithDeps(cfg, db, ca, box, instances, clk, limiters, bus, logger.With("component", "credential-proxy"))
		if err != nil {
			return err
		}
		stopTelemetry := attachGatewayTelemetryAndAlerts(cfg, db, box, queue, proxy, logger)
		defer stopTelemetry()
		defer func() {
			drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := proxy.Close(drainCtx); err != nil {
				logger.Warn("credential proxy shutdown incomplete", "error", err)
			}
		}()
		stopCred, errc, err := serveCredentialProxy(proxy, cfg, ca, logger.With("component", "credential-proxy"), extra(relayLn.credential)...)
		if err != nil {
			return err
		}
		defer stopCred()
		credErr = errc
		modelProxy = proxy
		if addr := cfg.ModelGateway.MetricsListenAddr; addr != "" && proxy.ModelGateway != nil {
			stopMetrics, err := serveModelGatewayMetrics(proxy.ModelGateway.Metrics, addr, logger.With("component", "model-gateway-metrics"))
			if err != nil {
				return err
			}
			defer stopMetrics()
		}
	}
	if cfg.Relay.Enabled() {
		stopRelay, err := startRelayConnector(ctx, cfg, ca, db, relayLn, logger)
		if err != nil {
			return err
		}
		defer stopRelay()
	}
	var httpErr <-chan error
	if cfg.HTTP.Addr != "" {
		h, err := GatewayHandler(cfg, GatewayDeps{DB: db, Hub: nodes, CA: ca, ModelProxy: modelProxy, Queue: queue, Translator: tr, RateLimiters: limiters}, logger)
		if err != nil {
			return err
		}
		stopHTTP, errc, err := serveHTTP(h, cfg.HTTP.Addr, cfg.HTTP.ShutdownTimeout, logger)
		if err != nil {
			return err
		}
		defer stopHTTP()
		httpErr = errc
	}
	select {
	case err := <-errc:
		return fmt.Errorf("tunnel hub: %w", err)
	case err := <-controlErr:
		return fmt.Errorf("node control: %w", err)
	case err := <-httpErr:
		return fmt.Errorf("gateway http: %w", err)
	case err := <-credErr:
		return fmt.Errorf("credential proxy: %w", err)
	case <-ctx.Done():
	}
	logger.Info("shutting down")
	return nil
}

func gatewayRouter(hub *tunnel.Hub, ca *pki.CA, serverName, self string, logger *slog.Logger) (tunnel.NodeControl, func(), error) {
	if self == "" || ca == nil {
		return hub, func() {}, nil
	}
	dynCert, err := pki.NewDynamicPlatformClientCert(ca, "gateway", 90*24*time.Hour)
	if err != nil {
		return nil, nil, err
	}
	peers := &tunnel.PeerClients{ServerName: serverName, DynamicCert: dynCert, CA: ca}
	return &tunnel.Router{Hub: hub, Peers: peers.Get, Self: self, Logger: logger}, peers.Close, nil
}

func ServeHub(hub *tunnel.Hub, ca *pki.CA, serverName, addr string, logger *slog.Logger, extra ...net.Listener) (func(), <-chan error, error) {
	if ca == nil {
		return nil, nil, errors.New("tunnel hub requires the platform CA (tunnel.ca_cert_file / tunnel.ca_key_file)")
	}
	dynCert, err := pki.NewDynamicServerCert(ca, []string{serverName}, 90*24*time.Hour)
	if err != nil {
		return nil, nil, err
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen %s: %w", addr, err)
	}
	gs := grpc.NewServer(tunnel.ServerOptions(tunnel.DynamicServerTLSConfig(dynCert, ca))...)
	hub.Register(gs)
	stop, errc := ServeGRPC(gs, lis, "tunnel hub", logger)
	for _, l := range extra {
		go func() { _ = gs.Serve(l) }()
	}
	return stop, errc, nil
}

func ServeNodeControl(nodes tunnel.NodeControl, ca *pki.CA, serverName, addr string, logger *slog.Logger) (func(), <-chan error, error) {
	if ca == nil {
		return nil, nil, errors.New("node control requires the platform CA (tunnel.ca_cert_file / tunnel.ca_key_file)")
	}
	dynCert, err := pki.NewDynamicServerCert(ca, []string{serverName}, 90*24*time.Hour)
	if err != nil {
		return nil, nil, err
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen %s: %w", addr, err)
	}
	gs := grpc.NewServer(tunnel.ServerOptions(tunnel.DynamicServerTLSConfig(dynCert, ca))...)
	(&tunnel.ControlServer{Nodes: nodes, Logger: logger}).Register(gs)
	stop, errc := ServeGRPC(gs, lis, "node control", logger)
	return stop, errc, nil
}

type GatewayDeps struct {
	DB                           *store.Store
	Hub                          gateway.StreamOpener
	CA                           *pki.CA
	WebSocketReauthorizeInterval time.Duration
	ModelProxy                   *gateway.CredentialProxy
	Queue                        *lifecycle.Queue
	Translator                   *i18n.Translator
	RateLimiters                 *ratelimit.Factory
}

func GatewayHandler(cfg *config.Gateway, deps GatewayDeps, logger *slog.Logger) (http.Handler, error) {
	cp, err := url.Parse(cfg.HTTP.ControlPlaneURL)
	if err != nil {
		return nil, fmt.Errorf("http.control_plane_url: %w", err)
	}
	var desktop gateway.DesktopObjects
	if o := cfg.ObjectStore; o.Enabled() {
		objects, err := objectstore.New(objectstore.Config{
			Endpoint: o.Endpoint, Secure: o.Secure, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey,
			SecretKey: o.SecretKey, AddressingStyle: o.AddressingStyle, CAFile: o.CAFile, PresignTTL: o.PresignTTL,
		})
		if err != nil {
			return nil, fmt.Errorf("object storage: %w", err)
		}
		desktop = objects
	}
	opts := gateway.Options{
		Logger: logger, ControlPlane: cp, DesktopObjects: desktop, InstallDir: cfg.HTTP.InstallDir, WebRoot: cfg.HTTP.WebRoot, AdminRoot: cfg.HTTP.AdminRoot,
		EnvDomain: cfg.HTTP.EnvDomain, EnvScheme: cfg.HTTP.PublicScheme, EnvPort: cfg.HTTP.EnvPort,
		AllowedOrigins: cfg.HTTP.AllowedOrigins, DownloadsDir: cfg.HTTP.DownloadsDir,
	}
	for _, p := range cfg.HTTP.TrustedProxies {
		n, err := config.ParseIPOrCIDR(p)
		if err != nil {
			return nil, fmt.Errorf("http.trusted_proxies: %w", err)
		}
		opts.TrustedProxies = append(opts.TrustedProxies, n)
	}
	if cfg.ModelGateway.PublicURL != "" && deps.ModelProxy != nil && deps.DB != nil {
		u, err := url.Parse(cfg.ModelGateway.PublicURL)
		if err != nil {
			return nil, fmt.Errorf("model_gateway.public_url: %w", err)
		}
		opts.ModelKeyHost = u.Hostname()
		if opts.ModelKeys, err = newModelKeyEntryWithLimiters(cfg.ModelGateway, deps.ModelProxy, deps.DB, clock.Real{}, deps.RateLimiters, logger.With("component", "model-key-entry")); err != nil {
			return nil, err
		}
	}
	if cfg.HTTP.RegistryURL != "" {
		if opts.Registry, err = url.Parse(cfg.HTTP.RegistryURL); err != nil {
			return nil, fmt.Errorf("http.registry_url: %w", err)
		}
	}
	if cfg.HTTP.EnvDomain != "" {
		if cfg.Mode == config.ModeProduction {
			for _, origin := range cfg.HTTP.AllowedOrigins {
				if config.EnvDomainSharesSite(origin, cfg.HTTP.EnvDomain) {
					logger.Warn("http.env_domain shares a registrable site with http.allowed_origins; self-hosted fallback only — configure a distinct registrable domain and http.require_distinct_env_domain=true for SaaS (PRD §7.7)",
						"origin", origin, "env_domain", cfg.HTTP.EnvDomain)
					break
				}
			}
		}
		if opts.Instances, opts.Previews, err = instanceProxy(cfg, deps, logger); err != nil {
			return nil, err
		}
		opts.PreviewDomain = cfg.HTTP.PreviewDomain
	}
	if cfg.Mode == config.ModeProduction && cfg.ModelGateway.Enabled && !cfg.ModelGateway.BlockPrivateUpstreams {
		logger.Warn("model_gateway.block_private_upstreams is false in production mode; self-hosted private-network compatibility only — enable model_gateway.block_private_upstreams=true (and model_gateway.allowed_private_upstreams if needed) for multi-tenant SaaS",
			"require_distinct_env_domain", cfg.HTTP.RequireDistinctEnvDomain)
	}
	return gateway.NewHandler(opts)
}

func instanceProxy(cfg *config.Gateway, deps GatewayDeps, logger *slog.Logger) (http.Handler, http.Handler, error) {
	if deps.CA == nil || deps.DB == nil || deps.Hub == nil {
		return nil, nil, errors.New("instance proxy requires the database, the tunnel hub and the platform CA")
	}
	seed, err := (config.Auth{SigningKey: cfg.Auth.SigningKey}).SigningKeySeed()
	if err != nil {
		return nil, nil, err
	}
	if seed == nil {
		return nil, nil, errors.New("auth.signing_key is required for the instance proxy")
	}
	clk := clock.Real{}
	verifier, err := auth.NewTokenSigner(seed, time.Minute, clk)
	if err != nil {
		return nil, nil, err
	}
	dynCert, err := pki.NewDynamicPlatformClientCert(deps.CA, "gateway", 90*24*time.Hour)
	if err != nil {
		return nil, nil, err
	}
	initialCert, err := dynCert.Certificate()
	if err != nil {
		return nil, nil, err
	}
	tr := deps.Translator
	if tr == nil {
		tr, err = i18n.New()
		if err != nil {
			return nil, nil, err
		}
	}
	queue := deps.Queue
	if queue == nil {
		queue, err = lifecycle.NewInsertOnlyQueue(deps.DB.Pool(), logger.With("component", "river"))
		if err != nil {
			return nil, nil, err
		}
	}
	waker := service.NewInstanceService(deps.DB, audit.NewRecorder(clk), clk, queue, service.ConnectOptions{})
	access := service.NewInstanceAccessService(deps.DB, verifier, clk, waker)
	instances := gateway.NewInstanceProxy(gateway.InstanceOptions{
		Logger: logger, EnvDomain: cfg.HTTP.EnvDomain, Authorizer: accessAuthorizer{access}, Streams: deps.Hub,
		MCP:        mcpAuthorizer{access: access, policy: service.NewMCPEndpointService(deps.DB, nil, nil)},
		ClientCert: *initialCert, GetClientCertificate: dynCert.GetClientCertificate, AllowedOrigins: cfg.HTTP.AllowedOrigins, PublicScheme: cfg.HTTP.PublicScheme, Translator: tr,
		CookieKey: gateway.DeriveCookieKey(seed), Activity: access,
		WebSocketReauthorizeInterval: deps.WebSocketReauthorizeInterval,
	})
	var previews http.Handler
	if cfg.HTTP.PreviewDomain != "" {
		previews = gateway.NewPreviewProxy(gateway.PreviewOptions{
			Logger: logger, PreviewDomain: cfg.HTTP.PreviewDomain, Authorizer: accessAuthorizer{access}, Streams: deps.Hub,
			ClientCert: *initialCert, GetClientCertificate: dynCert.GetClientCertificate, CookieKey: gateway.DerivePreviewCookieKey(seed), PublicScheme: cfg.HTTP.PublicScheme, Translator: tr,
			WebSocketReauthorizeInterval: deps.WebSocketReauthorizeInterval,
		})
	}
	return instances, previews, nil
}

type accessAuthorizer struct {
	s *service.InstanceAccessService
}

func toRoute(r service.InstanceRoute, err error) (gateway.Route, error) {
	if err != nil {
		return r, err
	}
	return r, nil
}

func (a accessAuthorizer) AuthorizeToken(ctx context.Context, token, instanceID string, wake bool) (gateway.Route, error) {
	return toRoute(a.s.AuthorizeToken(ctx, token, instanceID, wake))
}

func (a accessAuthorizer) AuthorizeTicket(ctx context.Context, ticket, instanceID string, wake bool) (gateway.Route, error) {
	return toRoute(a.s.AuthorizeTicket(ctx, ticket, instanceID, wake))
}

func (a accessAuthorizer) AuthorizePreviewTicket(ctx context.Context, ticket, instanceID string, port int, wake bool) (gateway.Route, error) {
	return toRoute(a.s.AuthorizePreviewTicket(ctx, ticket, instanceID, port, wake))
}

func (a accessAuthorizer) AuthorizeSession(ctx context.Context, userID, sessionID, instanceID string, wake bool) (gateway.Route, error) {
	return toRoute(a.s.AuthorizeSession(ctx, userID, sessionID, instanceID, wake))
}

func (a accessAuthorizer) ReauthorizeSession(ctx context.Context, userID, sessionID, instanceID string) (gateway.Route, error) {
	return toRoute(a.s.ReauthorizeSession(ctx, userID, sessionID, instanceID))
}

type mcpAuthorizer struct {
	access *service.InstanceAccessService
	policy *service.MCPEndpointService
}

func (a mcpAuthorizer) AuthorizeAPIToken(ctx context.Context, token, instanceID string) (gateway.Route, error) {
	return toRoute(a.access.AuthorizeAPIToken(ctx, token, instanceID))
}

func (a mcpAuthorizer) TenantAllowsMCP(ctx context.Context, tenantID string) (bool, error) {
	return a.policy.TenantAllowsMCP(ctx, tenantID)
}

func serveHTTP(h http.Handler, addr string, timeout time.Duration, logger *slog.Logger) (func(), <-chan error, error) {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen %s: %w", addr, err)
	}
	// external: Go http.Server WriteTimeout kills long-lived WebSocket and SSE streams, so leave it unset.
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second}
	errc := make(chan error, 1)
	go func() {
		logger.Info("gateway http listening", "addr", lis.Addr().String())
		if err := srv.Serve(lis); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		if err := apphttp.ShutdownHTTP(ctx, srv); err != nil {
			logger.Warn("gateway http shutdown incomplete", "error", err)
		}
	}, errc, nil
}

const credentialRateLimit = 600

func ServeCredentials(cfg *config.Gateway, db *store.Store, ca *pki.CA, clk clock.Clock, logger *slog.Logger, extra ...net.Listener) (func(), <-chan error, error) {
	var bus *pubsub.Postgres
	var pubBus pubsub.Bus
	if db != nil && db.Pool() != nil {
		pubsubLogger := logger
		if pubsubLogger == nil {
			pubsubLogger = slog.New(slog.DiscardHandler)
		} else {
			pubsubLogger = pubsubLogger.With("component", "pubsub")
		}
		bus = pubsub.NewPostgres(db.Pool(), pubsubLogger)
		pubBus = bus
	}
	proxy, err := NewCredentialProxyWithPubSub(cfg, db, ca, clk, pubBus, logger)
	if err != nil {
		if bus != nil {
			bus.Close()
		}
		return nil, nil, err
	}
	stopCred, errc, err := serveCredentialProxy(proxy, cfg, ca, logger, extra...)
	if err != nil {
		drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = proxy.Close(drainCtx)
		if bus != nil {
			bus.Close()
		}
		return nil, nil, err
	}
	return func() {
		stopCred()
		drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := proxy.Close(drainCtx); err != nil && logger != nil {
			logger.Warn("credential proxy shutdown incomplete", "error", err)
		}
		if bus != nil {
			bus.Close()
		}
	}, errc, nil
}

func NewModelKeyEntry(mg config.ModelGateway, proxy *gateway.CredentialProxy, db *store.Store, clk clock.Clock, logger *slog.Logger) (http.Handler, error) {
	return newModelKeyEntryWithLimiters(mg, proxy, db, clk, nil, logger)
}

func newModelKeyEntryWithLimiters(mg config.ModelGateway, proxy *gateway.CredentialProxy, db *store.Store, clk clock.Clock, limiters *ratelimit.Factory, logger *slog.Logger) (http.Handler, error) {
	if proxy == nil || proxy.ModelGateway == nil {
		return http.NotFoundHandler(), nil
	}
	newLimiter := func(ns string, limit int, period time.Duration) ratelimit.Limiter {
		if limiters != nil {
			return limiters.New(ns, limit, period)
		}
		return ratelimit.NewMemory(limit, period, clk)
	}
	keyProxy := proxy.Clone()
	keyProxy.Limiter = newLimiter("gw:model-key", credentialRateLimit, time.Minute)
	keyProxy.Logger = logger
	keys := service.NewModelVirtualKeyAuthService(db, clk, logger).WithAudit(audit.NewRecorder(clk))
	entry := &gateway.ModelKeyEntry{Proxy: keyProxy, Keys: keys}
	if mg.PublicIPRateLimit > 0 {
		entry.IPLimiter = newLimiter("gw:model-key:ip", mg.PublicIPRateLimit, time.Minute)
	}
	if mg.PublicAuthFailureLimit > 0 {
		entry.Failures = newLimiter("gw:model-key:fail", mg.PublicAuthFailureLimit, time.Minute)
	}
	for _, p := range mg.TrustedProxies {
		n, err := config.ParseIPOrCIDR(p)
		if err != nil {
			return nil, fmt.Errorf("model_gateway.trusted_proxies: %w", err)
		}
		entry.TrustedProxies = append(entry.TrustedProxies, n)
	}
	return entry, nil
}

func NewCredentialProxy(cfg *config.Gateway, db *store.Store, ca *pki.CA, clk clock.Clock, logger *slog.Logger) (*gateway.CredentialProxy, error) {
	return NewCredentialProxyWithPubSub(cfg, db, ca, clk, nil, logger)
}

func NewCredentialProxyWithPubSub(cfg *config.Gateway, db *store.Store, ca *pki.CA, clk clock.Clock, bus pubsub.Bus, logger *slog.Logger) (*gateway.CredentialProxy, error) {
	if ca == nil {
		return nil, errors.New("the credential proxy requires the platform CA (tunnel.ca_cert_file / tunnel.ca_key_file)")
	}
	masterKey, err := secret.ParseMasterKey(cfg.Secrets.MasterKey)
	if err != nil {
		return nil, err
	}
	box, err := secret.New(masterKey)
	if err != nil {
		return nil, err
	}
	box.SetLegacyAADWrite(cfg.Secrets.LegacyAADWrite)
	if !box.Configured() {
		return nil, errors.New("the credential proxy requires secrets.master_key")
	}
	renewer := service.NewInstanceTunnelService(db, clk, service.InstallInfo{}, logger).WithAudit(audit.NewRecorder(clk))
	return newCredentialProxyWithDeps(cfg, db, ca, box, renewer, clk, nil, bus, logger)
}

func newCredentialProxyWithDeps(cfg *config.Gateway, db *store.Store, ca *pki.CA, box *secret.Box, renewer *service.InstanceTunnelService, clk clock.Clock, limiters *ratelimit.Factory, bus pubsub.Bus, logger *slog.Logger) (*gateway.CredentialProxy, error) {
	if ca == nil {
		return nil, errors.New("the credential proxy requires the platform CA (tunnel.ca_cert_file / tunnel.ca_key_file)")
	}
	creds := service.NewCredentialService(db, box)
	creds.SetClock(clk)
	creds.SetAuditRecorder(audit.NewRecorder(clk))
	cacheLogger := logger
	if cacheLogger != nil {
		cacheLogger = cacheLogger.With("component", "model-gateway-cache")
	}
	creds.AttachPubSub(bus, cacheLogger)
	llmUsage := service.NewLLMUsageService(db, logger.With("component", "llm-usage"))
	mcpSSEKey, err := box.DeriveKey(gateway.MCPSSESecretLabel())
	if err != nil {
		return nil, fmt.Errorf("derive mcp sse endpoint key: %w", err)
	}
	allowedPrivateCIDRs, allowedPrivateHosts, err := egress.ParsePrivateAllowlist(cfg.ModelGateway.AllowedPrivateUpstreams)
	if err != nil {
		return nil, fmt.Errorf("parse model gateway private allowlist: %w", err)
	}
	for _, bundled := range cfg.ModelGateway.BundledSub2APIURLs {
		c, h, berr := egress.ParsePrivateAllowlist([]string{bundled})
		if berr != nil {
			continue
		}
		allowedPrivateCIDRs = append(allowedPrivateCIDRs, c...)
		allowedPrivateHosts = append(allowedPrivateHosts, h...)
	}
	blockPrivateUpstreams := cfg.ModelGateway.BlockPrivateUpstreams
	upstreamGuardOpts := egress.GuardOptions{
		BlockLoopback:       cfg.Mode == config.ModeProduction,
		BlockDNSLoopback:    true,
		BlockPrivate:        blockPrivateUpstreams,
		AllowedPrivateCIDRs: allowedPrivateCIDRs,
		AllowedPrivateHosts: allowedPrivateHosts,
	}
	var credLimiter gateway.RateLimiter
	if limiters != nil {
		credLimiter = limiters.New("gw:credential", credentialRateLimit, time.Minute)
	} else {
		credLimiter = ratelimit.NewMemory(credentialRateLimit, time.Minute, clk)
	}
	proxy := &gateway.CredentialProxy{
		Resolver: creds,
		Renewer:  renewer,
		CA:       ca, CertTTL: cfg.Tunnel.NodeCertTTL,
		Limiter:        credLimiter,
		Transport:      egress.GuardTransportWithOptions(nil, nil, upstreamGuardOpts),
		Logger:         logger,
		Usage:          llmUsage,
		Clock:          clk,
		Providers:      creds,
		MCPProxy:       creds,
		MCPUsage:       creds,
		MCPProber:      creds,
		MCPTransport:   egress.GuardPublicTransport(nil, nil),
		SSEEndpointKey: mcpSSEKey,
	}
	if cfg.ModelGateway.Enabled {
		mg := cfg.ModelGateway
		magpieMgr := magpieplugin.NewManager(magpieplugin.Options{
			RuntimePath: mg.PluginRuntime,
			StorageDir:  mg.PluginStorageDir,
			SandboxMode: mg.PluginSandboxMode,
			Production:  cfg.Mode == config.ModeProduction,
			Logger:      logger.With("component", "magpie-provider-plugins"),
		})
		plugins, err := catalog.New(catalog.Options{
			Clock: clk, Logger: logger, DigestMismatch: mg.PluginDigestMismatch,
			ManagementLockoutCooldown: mg.ManagementLockoutCooldownDuration(),
			Client:                    egress.NewGuardedClientWithOptions(nil, nil, upstreamGuardOpts),
			MagpieHost:                magpieMgr,
			ReplaySessions:            replay.NewPGSessionStore(db),
			ReplayFixtures:            replay.DefaultGateBFixtures(),
		})
		if err != nil {
			_ = magpieMgr.Close()
			return nil, fmt.Errorf("model gateway plugin catalog: %w", err)
		}
		entries, err := catalog.LoadWithPolicy(mg.PluginDigestMismatch)
		if err != nil {
			_ = magpieMgr.Close()
			return nil, fmt.Errorf("model gateway plugin catalog: %w", err)
		}
		failed := catalog.IntegrityFailures(entries)
		LogPluginIntegrityFailures(logger, entries)
		creds.SetPluginIntegrityFailures(failed)
		metrics := gateway.NewModelGatewayMetrics(clk)
		metrics.PluginDigestMismatch(failed)
		sessionHMACKey, err := box.DeriveKey(gateway.LLMSessionHMACSecretLabel())
		if err != nil {
			_ = magpieMgr.Close()
			return nil, fmt.Errorf("derive llm session hmac key: %w", err)
		}
		transientProbeOpts := egress.GuardOptions{
			BlockLoopback:       true,
			BlockDNSLoopback:    true,
			BlockPrivate:        blockPrivateUpstreams,
			Direct:              true,
			AllowedPrivateCIDRs: allowedPrivateCIDRs,
			AllowedPrivateHosts: allowedPrivateHosts,
		}
		savedProbeOpts := egress.GuardOptions{
			BlockDNSLoopback:    true,
			BlockPrivate:        blockPrivateUpstreams,
			Direct:              true,
			AllowedPrivateCIDRs: allowedPrivateCIDRs,
			AllowedPrivateHosts: allowedPrivateHosts,
		}
		evalSvc := eval.NewService(eval.Options{
			Store:      db,
			Box:        box,
			Invariants: metrics.Invariants(),
			Now:        clk.Now,
		})
		evalPayloadQueue := gateway.NewAsyncEvalPayloadQueue(gateway.AsyncEvalPayloadQueueOptions{
			Sink:    gatewayEvalPayloadSink{svc: evalSvc},
			Metrics: metrics,
			Logger:  logger.With("component", "eval-payload-queue"),
		})
		proxy.ModelGateway = &gateway.ModelGateway{
			Limits:            wire.Limits{Body: mg.MaxRequestBytes, ReadTimeout: mg.RequestReadTimeout},
			Routes:            creds,
			Plugins:           plugins,
			Registry:          route.NewRegistry(route.Options{Clock: clk, StickyTTL: mg.AffinityTTL}),
			SessionHMACKey:    sessionHMACKey,
			PIIRegistry:       pii.NewRegistry(0),
			Budget:            gateway.NewBudgetGuard(creds, clk),
			MagpiePlugins:     magpieMgr,
			CredentialUpdater: creds,
			SubscriptionOps:   creds,
			MaxAttempts:       mg.MaxAttempts,
			AccountLimits:     route.Limits{MaxConcurrency: mg.AccountMaxConcurrency, MaxRPM: mg.AccountMaxRPM},
			Attempts:          llmUsage,
			Connections:       creds, TestTimeout: gateway.DefaultConnectionTestTimeout,
			Management: creds, ManagementTimeout: gateway.DefaultManagementTimeout,
			KeyRotations:  creds,
			Metrics:       metrics,
			Continuations: creds, ContinuationTTL: mg.ContinuationTTL,
			RevisionFencer:         creds,
			EphemeralLeases:        service.NewDBEphemeralLeaseResolver(db),
			EvalPayloads:           evalPayloadQueue,
			ProbeClient:            egress.NewGuardedClientWithOptions(nil, nil, transientProbeOpts),
			SavedNativeProbeClient: egress.NewGuardedClientWithOptions(nil, nil, savedProbeOpts),
		}
		logger.Info("model gateway enabled on the credential proxy")
	}
	return proxy, nil
}

type gatewayEvalPayloadSink struct {
	svc *eval.Service
}

func (s gatewayEvalPayloadSink) RecordEvalTrialPayload(ctx context.Context, ev gateway.EvalTrialPayloadEvent) (bool, error) {
	if s.svc == nil {
		return false, nil
	}
	return s.svc.RecordEvalTrialPayload(ctx, eval.RecordEvalPayloadInput{
		TenantID:   ev.TenantID,
		SuiteID:    ev.SuiteID,
		RunID:      ev.RunID,
		TrialID:    ev.TrialID,
		RequestID:  ev.RequestID,
		CallerKind: ev.CallerKind,
		Snapshot: eval.CaptureEpochSnapshot{
			PlatformBodyCaptureEpoch:   ev.PlatformBodyCaptureEpoch,
			TenantEvalBodyCaptureEpoch: ev.TenantEvalBodyCaptureEpoch,
			SuiteCaptureEpoch:          ev.SuiteCaptureEpoch,
			MaxBytes:                   ev.MaxBytes,
			RetentionDays:              ev.RetentionDays,
		},
		RequestBody:  ev.RequestBody,
		ResponseBody: ev.ResponseBody,
		OccurredAt:   ev.OccurredAt,
	})
}

func attachGatewayTelemetryAndAlerts(
	cfg *config.Gateway,
	db *store.Store,
	box *secret.Box,
	queue *lifecycle.Queue,
	proxy *gateway.CredentialProxy,
	logger *slog.Logger,
) func() {
	llmUsage, ok := proxy.Usage.(*service.LLMUsageService)
	if !ok || llmUsage == nil || box == nil || !box.Configured() {
		return func() {}
	}
	if queue != nil {
		alertSvc := service.NewAlertService(db, nil, box, nil, queue, logger.With("component", "alerts"))
		if proxy.ModelGateway != nil {
			proxy.ModelGateway.Alerts = alertSvc
		}
	}
	var platformTarget *telemetry.Target
	if cfg.Telemetry.OTLP.Enabled {
		platformTarget = &telemetry.Target{
			Endpoint:      cfg.Telemetry.OTLP.Endpoint,
			ServiceName:   cfg.Telemetry.OTLP.ServiceName,
			Headers:       cfg.Telemetry.OTLP.Headers,
			ExportTraces:  cfg.Telemetry.OTLP.ExportTraces,
			ExportMetrics: cfg.Telemetry.OTLP.ExportMetrics,
			IncludeBodies: false,
			PublicOnly:    false,
		}
	}
	otlpLoader := service.NewOTLPExporterService(db, nil, box, logger.With("component", "otlp"))
	otlpExp := telemetry.NewExporter(telemetry.ExporterOptions{
		PlatformTarget: platformTarget,
		TenantLoader:   otlpLoader,
		BatchSize:      cfg.Telemetry.OTLP.BatchSize,
		FlushInterval:  cfg.Telemetry.OTLP.FlushInterval,
		Logger:         logger.With("component", "otlp"),
	})
	otlpLoader.SetInvalidateHook(otlpExp.InvalidateTenant)
	llmUsage.SetOTLPExporter(otlpExp)
	return func() {
		drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = otlpExp.Close(drainCtx)
	}
}

func LogPluginIntegrityFailures(logger *slog.Logger, entries []catalog.Entry) {
	for _, e := range entries {
		if !e.Verified() {
			logger.Error("model gateway plugin disabled: manifest digest mismatch; run make gen and rebuild",
				"plugin_key", e.Manifest.PluginKey, "digest", e.Manifest.SHA256, "built_digest", e.BuiltDigest,
				"policy", catalog.MismatchDisablePlugin)
		}
	}
}

func serveModelGatewayMetrics(m *gateway.ModelGatewayMetrics, addr string, logger *slog.Logger) (func(), error) {
	reg := prometheus.NewRegistry()
	if err := m.Register(reg); err != nil {
		return nil, fmt.Errorf("register model gateway metrics: %w", err)
	}
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", addr, err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}
	go func() {
		logger.Info("model gateway metrics listening", "addr", lis.Addr().String())
		if err := srv.Serve(lis); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Warn("model gateway metrics listener stopped", "error", err)
		}
	}()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := apphttp.ShutdownHTTP(ctx, srv); err != nil {
			logger.Warn("http shutdown incomplete", "error", err)
		}
	}, nil
}

func serveCredentialProxy(proxy *gateway.CredentialProxy, cfg *config.Gateway, ca *pki.CA, logger *slog.Logger, extra ...net.Listener) (func(), <-chan error, error) {
	dynCert, err := pki.NewDynamicServerCert(ca, []string{cfg.Tunnel.ServerName}, 90*24*time.Hour)
	if err != nil {
		return nil, nil, err
	}
	lis, err := net.Listen("tcp", cfg.Tunnel.CredentialListenAddr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen %s: %w", cfg.Tunnel.CredentialListenAddr, err)
	}
	srv := &http.Server{
		Handler: proxy, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second,
		TLSConfig: &tls.Config{
			MinVersion: tls.VersionTLS13, GetCertificate: dynCert.GetCertificate,
			ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.Pool(),
		},
		ErrorLog: slog.NewLogLogger(logger.Handler(), slog.LevelDebug),
	}
	errc := make(chan error, 1)
	go func() {
		logger.Info("credential proxy listening", "addr", lis.Addr().String())
		if err := srv.ServeTLS(lis, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()
	for _, l := range extra {
		go func() { _ = srv.ServeTLS(l, "", "") }()
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := apphttp.ShutdownHTTP(ctx, srv); err != nil {
			logger.Warn("http shutdown incomplete", "error", err)
		}
	}, errc, nil
}

var GRPCStopGrace = 5 * time.Second

func ServeGRPC(gs *grpc.Server, lis net.Listener, name string, logger *slog.Logger) (func(), <-chan error) {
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
		case <-time.After(GRPCStopGrace):
			gs.Stop()
			<-done
		}
	}, errc
}
