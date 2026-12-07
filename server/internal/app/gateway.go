package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"google.golang.org/grpc"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/cache"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/modelgateway/catalog"
	"github.com/opengent7/opengent/server/internal/modelgateway/pii"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/ratelimit"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// RunGateway 启动平台入口、实例代理与 Tunnel Hub，并按配置启用凭据代换和公网中继连接器。
// 节点经 mTLS 接入，控制面经 NodeControlService 发送指令；任一主监听失败或 ctx 取消时关闭服务。
func RunGateway(ctx context.Context, cfg *config.Gateway, logger *slog.Logger) error {
	if cfg.Tunnel.HubListenAddr == "" {
		return errors.New("nothing to serve: tunnel.hub_listen_addr is not set")
	}
	// 数据库由控制面迁移；Gateway 只以应用角色连接。
	db, err := store.Open(ctx, cfg.Database.URL, cfg.Database.MaxConns, cfg.Database.AppRole)
	if err != nil {
		return err
	}
	defer db.Close()
	ca, err := loadCAFiles(cfg.Tunnel, false, logger)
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
	// 隧道归属表（M2 H2）：多副本时用 Redis，记录每个节点的隧道连在哪个副本上，其他副本据此转发。
	owners, err := cache.New(cache.Config{Driver: cfg.Cache.Driver, RedisURL: cfg.Cache.RedisURL})
	if err != nil {
		return err
	}
	defer func() { _ = owners.Close() }()
	self := cfg.Tunnel.ControlAdvertiseAddr
	instances := service.NewInstanceTunnelService(db, clk, service.InstallInfo{}, logger.With("component", "instance-tunnel"))
	instances.SetEgressSync(queue.EnqueueEgressSyncNow)
	// 实例主动隧道的出站在持有会话的本副本上执行（D-061）。
	tunnelEgress := egress.NewTunnelEgress(egress.TunnelEgressConfig{
		SendBlocks: instances.RecordEgressBlocks, Logger: logger.With("component", "tunnel-egress"),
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
	// 公网中继（D-080）：经中继进来的沙箱连接由连接器交给这两个进程内 listener，Hub 与代换端点照常终止 TLS。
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
		proxy, err := NewCredentialProxy(cfg, db, ca, clk, logger.With("component", "credential-proxy"))
		if err != nil {
			return err
		}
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
		// 先于 Hub 与代换端点停止（defer 后进先出）：退出时先排空中继会话，再关闭本地服务。
		stopRelay, err := startRelayConnector(ctx, cfg, ca, db, relayLn, logger)
		if err != nil {
			return err
		}
		defer stopRelay()
	}
	var httpErr <-chan error
	if cfg.HTTP.Addr != "" {
		h, err := GatewayHandler(cfg, GatewayDeps{DB: db, Hub: nodes, CA: ca, ModelProxy: modelProxy}, logger)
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

// gatewayRouter 返回本副本访问节点的入口：没有设置 tunnel.control_advertise_addr（单副本）时就是 Hub；多副本时是
// Router，节点不在本副本时以平台组件证书转发到持有其隧道的副本。
func gatewayRouter(hub *tunnel.Hub, ca *pki.CA, serverName, self string, logger *slog.Logger) (tunnel.NodeControl, func(), error) {
	if self == "" || ca == nil {
		return hub, func() {}, nil
	}
	cert, err := ca.IssuePlatformClient("gateway", 90*24*time.Hour)
	if err != nil {
		return nil, nil, err
	}
	peers := &tunnel.PeerClients{ServerName: serverName, Cert: cert, CA: ca}
	return &tunnel.Router{Hub: hub, Peers: peers.Get, Self: self, Logger: logger}, peers.Close, nil
}

// ServeHub 在 addr 上启动 Tunnel Hub（服务端证书由平台 CA 签发，要求节点客户端证书），
// 返回停止函数与错误通道（Hub 非正常退出时收到错误）。extra 是同一 gRPC 服务器的附加 listener（中继连接器的进程内
// listener，D-080），停止时一并关闭。
func ServeHub(hub *tunnel.Hub, ca *pki.CA, serverName, addr string, logger *slog.Logger, extra ...net.Listener) (func(), <-chan error, error) {
	if ca == nil {
		return nil, nil, errors.New("tunnel hub requires the platform CA (tunnel.ca_cert_file / tunnel.ca_key_file)")
	}
	cert, err := ca.IssueServer([]string{serverName}, 90*24*time.Hour)
	if err != nil {
		return nil, nil, err
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen %s: %w", addr, err)
	}
	gs := grpc.NewServer(tunnel.ServerOptions(tunnel.ServerTLSConfig(cert, ca))...)
	hub.Register(gs)
	stop, errc := serveGRPC(gs, lis, "tunnel hub", logger)
	for _, l := range extra {
		go func() { _ = gs.Serve(l) }()
	}
	return stop, errc, nil
}

// ServeNodeControl 在 addr 上启动 NodeControlService：控制面经它向本 Gateway 上的节点下发指令、打开到实例端口的
// 数据流（D-021）。要求 mTLS，只接受平台组件证书。
func ServeNodeControl(nodes tunnel.NodeControl, ca *pki.CA, serverName, addr string, logger *slog.Logger) (func(), <-chan error, error) {
	if ca == nil {
		return nil, nil, errors.New("node control requires the platform CA (tunnel.ca_cert_file / tunnel.ca_key_file)")
	}
	cert, err := ca.IssueServer([]string{serverName}, 90*24*time.Hour)
	if err != nil {
		return nil, nil, err
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen %s: %w", addr, err)
	}
	gs := grpc.NewServer(tunnel.ServerOptions(tunnel.ServerTLSConfig(cert, ca))...)
	(&tunnel.ControlServer{Nodes: nodes, Logger: logger}).Register(gs)
	stop, errc := serveGRPC(gs, lis, "node control", logger)
	return stop, errc, nil
}

// GatewayDeps 是 Gateway HTTP 入口依赖的组件。
type GatewayDeps struct {
	DB                           *store.Store
	Hub                          gateway.StreamOpener
	CA                           *pki.CA
	WebSocketReauthorizeInterval time.Duration
	// ModelProxy 是代换监听上的模型网关（与实例的 `/m/` 共用路由状态）；model_gateway.public_url 非空时实例外推理入口
	// 经它路由与记账。
	ModelProxy *gateway.CredentialProxy
}

// GatewayHandler 组装 Gateway 的 HTTP 入口：平台域名（C1）与实例域名（C2、C3）。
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
	if cfg.ModelGateway.PublicURL != "" && deps.ModelProxy != nil && deps.DB != nil {
		u, err := url.Parse(cfg.ModelGateway.PublicURL)
		if err != nil {
			return nil, fmt.Errorf("model_gateway.public_url: %w", err)
		}
		opts.ModelKeyHost = u.Hostname()
		if opts.ModelKeys, err = NewModelKeyEntry(cfg.ModelGateway, deps.ModelProxy, deps.DB, clock.Real{}, logger.With("component", "model-key-entry")); err != nil {
			return nil, err
		}
	}
	if cfg.HTTP.RegistryURL != "" {
		if opts.Registry, err = url.Parse(cfg.HTTP.RegistryURL); err != nil {
			return nil, fmt.Errorf("http.registry_url: %w", err)
		}
	}
	if cfg.HTTP.EnvDomain != "" {
		if opts.Instances, opts.Previews, err = instanceProxy(cfg, deps, logger); err != nil {
			return nil, err
		}
		opts.PreviewDomain = cfg.HTTP.PreviewDomain
	}
	return gateway.NewHandler(opts)
}

// instanceProxy 组装实例代理：平台层鉴权（只有所有者能进入实例）+ 经隧道转发到 Runtime Agent 的转发端口。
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
	cert, err := deps.CA.IssuePlatformClient("gateway", 90*24*time.Hour)
	if err != nil {
		return nil, nil, err
	}
	tr, err := i18n.New()
	if err != nil {
		return nil, nil, err
	}
	// 访问唤醒（L4）：在事务中放入唤醒操作，由控制面的 worker 执行。
	queue, err := lifecycle.NewInsertOnlyQueue(deps.DB.Pool(), logger.With("component", "river"))
	if err != nil {
		return nil, nil, err
	}
	waker := service.NewInstanceService(deps.DB, audit.NewRecorder(clk), clk, queue, service.ConnectOptions{})
	access := service.NewInstanceAccessService(deps.DB, verifier, clk, waker)
	instances := gateway.NewInstanceProxy(gateway.InstanceOptions{
		Logger: logger, EnvDomain: cfg.HTTP.EnvDomain, Authorizer: accessAuthorizer{access}, Streams: deps.Hub,
		MCP:        mcpAuthorizer{access: access, policy: service.NewMCPEndpointService(deps.DB, nil, nil)},
		ClientCert: cert, AllowedOrigins: cfg.HTTP.AllowedOrigins, PublicScheme: cfg.HTTP.PublicScheme, Translator: tr,
		CookieKey: gateway.DeriveCookieKey(seed), Activity: access,
		WebSocketReauthorizeInterval: deps.WebSocketReauthorizeInterval,
	})
	var previews http.Handler
	if cfg.HTTP.PreviewDomain != "" {
		previews = gateway.NewPreviewProxy(gateway.PreviewOptions{
			Logger: logger, PreviewDomain: cfg.HTTP.PreviewDomain, Authorizer: accessAuthorizer{access}, Streams: deps.Hub,
			ClientCert: cert, CookieKey: gateway.DerivePreviewCookieKey(seed), PublicScheme: cfg.HTTP.PublicScheme, Translator: tr,
			WebSocketReauthorizeInterval: deps.WebSocketReauthorizeInterval,
		})
	}
	return instances, previews, nil
}

// accessAuthorizer 把 InstanceAccessService 适配为 gateway.Authorizer。
type accessAuthorizer struct {
	s *service.InstanceAccessService
}

func toRoute(r service.InstanceRoute, err error) (gateway.Route, error) {
	if err != nil {
		return gateway.Route{}, err
	}
	return gateway.Route{InstanceID: r.InstanceID, TenantID: r.TenantID, NodeID: r.NodeID, UserID: r.UserID, SessionID: r.SessionID, Grant: r.Grant}, nil
}

// AuthorizeToken 校验访问令牌并把已授权实例转换为 Gateway 路由。
func (a accessAuthorizer) AuthorizeToken(ctx context.Context, token, instanceID string) (gateway.Route, error) {
	return toRoute(a.s.AuthorizeToken(ctx, token, instanceID))
}

// AuthorizeTicket 兑换一次性票据并返回 Gateway 使用的实例路由。
func (a accessAuthorizer) AuthorizeTicket(ctx context.Context, ticket, instanceID string) (gateway.Route, error) {
	return toRoute(a.s.AuthorizeTicket(ctx, ticket, instanceID))
}

// AuthorizeSession 校验现有登录会话对指定实例的访问权。
func (a accessAuthorizer) AuthorizeSession(ctx context.Context, userID, sessionID, instanceID string) (gateway.Route, error) {
	return toRoute(a.s.AuthorizeSession(ctx, userID, sessionID, instanceID))
}

// ReauthorizeSession 在长连接存续期间重新校验会话与实例授权。
func (a accessAuthorizer) ReauthorizeSession(ctx context.Context, userID, sessionID, instanceID string) (gateway.Route, error) {
	return toRoute(a.s.ReauthorizeSession(ctx, userID, sessionID, instanceID))
}

// mcpAuthorizer 把个人 API Token 授权与租户的 MCP 端点策略适配为 gateway.MCPAuthorizer（M6 M）。
type mcpAuthorizer struct {
	access *service.InstanceAccessService
	policy *service.MCPEndpointService
}

// AuthorizeAPIToken 校验个人 API Token 对 MCP 实例的访问权。
func (a mcpAuthorizer) AuthorizeAPIToken(ctx context.Context, token, instanceID string) (gateway.Route, error) {
	return toRoute(a.access.AuthorizeAPIToken(ctx, token, instanceID))
}

// TenantAllowsMCP 查询租户当前的 MCP 端点开关，供 Gateway 拒绝已禁用的访问。
func (a mcpAuthorizer) TenantAllowsMCP(ctx context.Context, tenantID string) (bool, error) {
	return a.policy.TenantAllowsMCP(ctx, tenantID)
}

// serveHTTP 在 addr 上运行 h，返回停止函数（优雅关闭，受 timeout 约束）与错误通道。
// 不设置写超时：WebSocket 与事件流是长连接，HTTP 请求的超时由反向代理与上游控制。
func serveHTTP(h http.Handler, addr string, timeout time.Duration, logger *slog.Logger) (func(), <-chan error, error) {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen %s: %w", addr, err)
	}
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
		if err := shutdownHTTP(ctx, srv); err != nil {
			logger.Warn("gateway http shutdown incomplete", "error", err)
		}
	}, errc, nil
}

// credentialRateLimit 是每个实例每分钟的模型请求上限（防止实例内进程滥用代换端点，PRD §13.1）。
const credentialRateLimit = 600

// ServeCredentials 启动模型凭据代换端点（D-057，M2 V2）：HTTPS + mTLS，只接受平台 CA 签发的客户端证书，处理方再要求是
// 实例证书。extra 是附加 listener（中继连接器的进程内 listener，D-080），停止时一并关闭。
func ServeCredentials(cfg *config.Gateway, db *store.Store, ca *pki.CA, clk clock.Clock, logger *slog.Logger, extra ...net.Listener) (func(), <-chan error, error) {
	proxy, err := NewCredentialProxy(cfg, db, ca, clk, logger)
	if err != nil {
		return nil, nil, err
	}
	return serveCredentialProxy(proxy, cfg, ca, logger, extra...)
}

// NewModelKeyEntry 组装实例外推理入口（虚拟 Key，P1）：以 proxy 的模型网关路由与记账，虚拟 Key 由 service 层两段鉴权。
// 鉴权之前按客户端 IP 限流（model_gateway.public_ip_rate_limit）并限制每个 IP 的鉴权失败次数（public_auth_failure_limit）。
func NewModelKeyEntry(mg config.ModelGateway, proxy *gateway.CredentialProxy, db *store.Store, clk clock.Clock, logger *slog.Logger) (http.Handler, error) {
	if proxy == nil || proxy.ModelGateway == nil {
		return http.NotFoundHandler(), nil
	}
	keyProxy := *proxy
	// 按 Key 限流（与实例的限流分开计数，同样每分钟 600 次）。
	keyProxy.Limiter = ratelimit.NewMemory(credentialRateLimit, time.Minute, clk)
	keyProxy.Logger = logger
	// 平台设置 audit_virtual_key_requests 开启时，每个认证成功的推理请求写一条审计（D-084 第 152 项）。
	keys := service.NewModelVirtualKeyAuthService(db, clk, logger).WithAudit(audit.NewRecorder(clk))
	entry := &gateway.ModelKeyEntry{Proxy: &keyProxy, Keys: keys}
	if mg.PublicIPRateLimit > 0 {
		entry.IPLimiter = ratelimit.NewMemory(mg.PublicIPRateLimit, time.Minute, clk)
	}
	if mg.PublicAuthFailureLimit > 0 {
		entry.Failures = ratelimit.NewMemory(mg.PublicAuthFailureLimit, time.Minute, clk)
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

// NewCredentialProxy 组装代换端点与（开启时）模型网关。
func NewCredentialProxy(cfg *config.Gateway, db *store.Store, ca *pki.CA, clk clock.Clock, logger *slog.Logger) (*gateway.CredentialProxy, error) {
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
	if !box.Configured() {
		return nil, errors.New("the credential proxy requires secrets.master_key")
	}
	creds := service.NewCredentialService(db, box)
	llmUsage := service.NewLLMUsageService(db, logger.With("component", "llm-usage"))
	mcpSSEKey, err := box.DeriveKey(gateway.MCPSSESecretLabel())
	if err != nil {
		return nil, fmt.Errorf("derive mcp sse endpoint key: %w", err)
	}
	proxy := &gateway.CredentialProxy{
		Resolver: creds,
		Renewer:  service.NewInstanceTunnelService(db, clk, service.InstallInfo{}, logger),
		CA:       ca, CertTTL: cfg.Tunnel.NodeCertTTL,
		Limiter: ratelimit.NewMemory(credentialRateLimit, time.Minute, clk),
		// 红线（AGENTS.md §3.6）：连接时检查解析出的地址，云元数据、链路本地等地址（含 DNS 重绑定与重定向）一律不连接。
		Transport: egress.GuardTransport(nil, nil),
		Logger:    logger,
		// 模型请求账本（M6 L 阶段 0）：每个请求结束后写一条元数据事件。
		Usage: llmUsage,
		Clock: clk,
		// 控制面发起的模型供应商连通性测试（`POST /model-providers/{id}:test`），Key 只在本进程内存中使用。
		Providers: creds,
		// 远程 MCP Gateway 代理与连通性测试（D-126）：仅公网直连（禁私网、回环、云元数据与环境代理），零密钥入沙箱。
		MCPProxy:       creds,
		MCPUsage:       creds,
		MCPProber:      creds,
		MCPTransport:   egress.GuardPublicTransport(nil, nil),
		SSEEndpointKey: mcpSSEKey,
	}
	if cfg.ModelGateway.Enabled {
		// 模型网关插件（M6 L，D-077）：打开 `/m/{protocol}/…`；关闭时这条路径 404。
		// 路由状态（冷却、轮转、并发、每分钟请求数、会话粘连）按租户隔离，只在本进程内存中。上游请求不经实例出站代理：
		// 地址只能是租户管理员配置的连接地址（保存时拒绝回环、链路本地与云元数据地址，连接时再按解析出的地址拒绝红线地址），
		// 不跟随重定向。
		mg := cfg.ModelGateway
		// 插件目录（自有内核与三个外部 connector，外部后端由服务运维方独立部署，connector 只调用其推理 API）：manifest 按构建期
		// 摘要校验，不一致时拒绝启动（plan-model-gateway-plugins.md §6.2，fail closed）。
		// model_gateway.plugin_digest_mismatch=disable_plugin（D-084 第 92 项）时摘要不一致的插件不注册，路由按插件不可用跳过它
		// 的成员（digest_mismatch），并记 Error 日志与指标；默认 fail 仍拒绝启动。
		plugins, err := catalog.New(catalog.Options{
			Clock: clk, Logger: logger, DigestMismatch: mg.PluginDigestMismatch,
			// 外部后端管理请求连续被拒后的暂停：默认直到重启，cooldown 时 30 分钟后自动解除（第 172 项）。
			ManagementLockoutCooldown: mg.ManagementLockoutCooldownDuration(),
			// 上游与外部后端：连接时拒绝云元数据与链路本地地址，并阻断主机名 DNS 解析到回环的 SSRF，不跟随重定向
			// （字面量回环仅对运维或测试显式写入的同机后端放行；公共 API 保存层拒绝字面量回环，瞬态探测使用独立禁回环直连客户端）。
			Client: egress.NewDNSNoLoopbackGuardedClient(nil),
		})
		if err != nil {
			return nil, fmt.Errorf("model gateway plugin catalog: %w", err)
		}
		entries, err := catalog.LoadWithPolicy(mg.PluginDigestMismatch)
		if err != nil {
			return nil, fmt.Errorf("model gateway plugin catalog: %w", err)
		}
		failed := catalog.IntegrityFailures(entries)
		logPluginIntegrityFailures(logger, entries)
		creds.SetPluginIntegrityFailures(failed)
		metrics := gateway.NewModelGatewayMetrics(clk)
		metrics.PluginDigestMismatch(failed)
		proxy.ModelGateway = &gateway.ModelGateway{
			Limits: wire.Limits{Body: mg.MaxRequestBytes, ReadTimeout: mg.RequestReadTimeout},
			Routes: creds,
			// 自有内核与外部 connector（阶段 2：CLIProxyAPI、New API）；外部后端由服务运维方独立部署，connector 只调用其推理 API。
			Plugins:       plugins,
			Registry:      route.NewRegistry(route.Options{Clock: clk, StickyTTL: mg.AffinityTTL}),
			PIIRegistry:   pii.NewRegistry(0),
			MaxAttempts:   mg.MaxAttempts,
			AccountLimits: route.Limits{MaxConcurrency: mg.AccountMaxConcurrency, MaxRPM: mg.AccountMaxRPM},
			// 调用前持久的尝试记录（llm_attempts）：写不进去就不调用上游（503）；控制面的用量汇总周期任务把崩溃留下的
			// dispatching 标为 unknown。
			Attempts: llmUsage,
			// 控制面的连接测试（`/internal/model-gateway/test`，只接受控制面证书）：与 `/m/` 相同的连接与凭据查询。
			Connections: creds, TestTimeout: gateway.DefaultConnectionTestTimeout,
			// 控制面的管理读取（`/internal/model-gateway/manage`，plan §6.1.1）：self / dedicated 级别的管理凭据只经这里解密，
			// `/m/` 的 Routes 不包含该方法。
			Management: creds, ManagementTimeout: gateway.DefaultManagementTimeout,
			// 托管轮换推理 Key（op tokens.rotate，PR E.7）：托管对象与推理密钥的读写（新 Key 只以 Secret Box 密文写入）。
			KeyRotations: creds,
			// 允许列表之外被拒的端点：计数（model_gateway.metrics_listen_addr 导出）并节流记日志。
			Metrics: metrics,
			// 有状态 continuation（Responses 的 previous_response_id，plan §5.2）：绑定保存在数据库中（多副本共用，只存响应 ID 的哈希），
			// 继续请求只发往绑定的连接与发布版本；过期的绑定由控制面的用量清理任务删除。
			Continuations: creds, ContinuationTTL: mg.ContinuationTTL,
			// 路由组冷却重置的版本护栏（D-125）：Gateway 施加内存清理瞬间加 FOR SHARE 校验当前已发布版本。
			RevisionFencer: creds,
		}
		logger.Info("model gateway enabled on the credential proxy")
	}
	return proxy, nil
}

// logPluginIntegrityFailures 为每个摘要不一致而停用的插件写一条 Error 日志（需要人工处理：构建没有重新生成摘要）。
func logPluginIntegrityFailures(logger *slog.Logger, entries []catalog.Entry) {
	for _, e := range entries {
		if !e.Verified() {
			logger.Error("model gateway plugin disabled: manifest digest mismatch; run make gen and rebuild",
				"plugin_key", e.Manifest.PluginKey, "digest", e.Manifest.SHA256, "built_digest", e.BuiltDigest,
				"policy", catalog.MismatchDisablePlugin)
		}
	}
}

// serveModelGatewayMetrics 在 addr 上以独立的 Registry 提供模型网关的 /metrics（model_gateway.metrics_listen_addr，只在内部
// 网络开放）。返回停止函数。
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
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		logger.Info("model gateway metrics listening", "addr", lis.Addr().String())
		if err := srv.Serve(lis); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Warn("model gateway metrics listener stopped", "error", err)
		}
	}()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := shutdownHTTP(ctx, srv); err != nil {
			logger.Warn("http shutdown incomplete", "error", err)
		}
	}, nil
}

// serveCredentialProxy 在 tunnel.credential_listen_addr 上以 mTLS 提供 proxy。
func serveCredentialProxy(proxy *gateway.CredentialProxy, cfg *config.Gateway, ca *pki.CA, logger *slog.Logger, extra ...net.Listener) (func(), <-chan error, error) {
	cert, err := ca.IssueServer([]string{cfg.Tunnel.ServerName}, 90*24*time.Hour)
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
			MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert},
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
		if err := shutdownHTTP(ctx, srv); err != nil {
			logger.Warn("http shutdown incomplete", "error", err)
		}
	}, errc, nil
}

// shutdownHTTP 在优雅关闭失败时强制关闭连接，避免活动请求在组件退出后继续持有资源。
func shutdownHTTP(ctx context.Context, srv *http.Server) error {
	if err := srv.Shutdown(ctx); err != nil {
		return errors.Join(err, srv.Close())
	}
	return nil
}
