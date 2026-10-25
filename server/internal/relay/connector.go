package relay

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/tunnel/stream"
	relayv1 "github.com/opengent7/opengent/server/proto/gen/relay/v1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// 连接器的默认值（plan-e2b-public-relay.md 第四、五节）。
const (
	defaultConnectionsPerPeer = 2
	defaultConnectorStreams   = 2048
	defaultClientCertTTL      = 24 * time.Hour
	// DefaultRelayCertTTL 是中继证书的有效期（首次签发与续期相同）。
	DefaultRelayCertTTL   = 90 * 24 * time.Hour
	defaultDrainGrace     = 5 * time.Second
	defaultNoSessionAlert = 5 * time.Minute
	// relayHelloTimeout 是连接器发出 ConnectorHello 后等待 RelayHello 的上限。
	relayHelloTimeout = 10 * time.Second
	// enrollDialTimeout 是连接控制面注册服务的上限，必须小于中继的 open_timeout（默认 10 秒）。
	enrollDialTimeout = 5 * time.Second
	// renewalExpiryAlert 是续期等待批准时记 Error 日志的剩余有效期（与运维告警阈值一致）。
	renewalExpiryAlert = 14 * 24 * time.Hour
	// minRenewInterval 是同一中继两次签发之间的最短间隔：被攻破的中继不能无限请求签发。
	minRenewInterval = 10 * time.Minute
	// maxClientAddrLen 限制中继声明的沙箱地址（不可信）进入日志的长度。
	maxClientAddrLen = 64
)

// 连接器处理 Open 的结果（opengent_gateway_relay_open_total 的 result 标签）。
const (
	openForwarded           = "forwarded"
	openMaxStreams          = "max_streams"
	openUnknownService      = "unknown_service"
	openUpstreamUnavailable = "upstream_unavailable"
	openStreamFailed        = "stream_failed"
)

// Peer 是连接器要连接的一个中继：名称与 SPKI 指纹都必须与中继证书一致（D-080）。
type Peer struct {
	Name string
	// Addr 是中继连接器端口（host:port）。
	Addr string
	// SPKISHA256 是中继证书公钥的 SHA-256（opengent-server relay sign 输出），续期时不变。
	SPKISHA256 string
}

// CertificateIssued 描述一次中继证书签发（写审计用，不含私钥或证书内容）。
type CertificateIssued struct {
	Name       string
	SPKISHA256 string
	Serial     string
	NotAfter   time.Time
}

// RenewalRequest 描述中继的一次续期请求（交给 AuthorizeRenewal，不含 CSR 内容）。
type RenewalRequest struct {
	Name       string
	SPKISHA256 string
	// CurrentNotAfter 是中继当前证书的到期时间（握手时取得；未知时为零值）。
	CurrentNotAfter time.Time
}

// ErrRenewalAwaitingApproval 表示续期需要超级管理员批准、尚未批准（中继设置 cert_renewal=manual）。中继继续使用当前证书，
// 每小时重新请求。
var ErrRenewalAwaitingApproval = errors.New("relay certificate renewal awaits approval by a super administrator")

// 续期结果（指标 opengent_gateway_relay_renewals_total 的 result 标签）。
const (
	renewalIssued   = "issued"
	renewalRefused  = "refused"
	renewalAwaiting = "awaiting_approval"
)

// ConnectorConfig 是 Gateway 内中继连接器的配置。
type ConnectorConfig struct {
	Peers []Peer
	// ConnectionsPerPeer 是每个中继的连接（会话）数，默认 2。
	ConnectionsPerPeer int
	// MaxStreams 是每条会话同时承载的数据流上限（ConnectorHello.max_streams），默认 2048；超出时拒绝 Open。
	MaxStreams int
	// Replica 是本 Gateway 副本的名称（只用于中继的日志与指标标签）。
	Replica string
	// CA 是平台 CA：就地签发连接器自己的 relay-connector 证书（只在内存中）、校验中继证书、为中继续期。
	CA *pki.CA
	// ClientCertTTL 是连接器证书的有效期，默认 24 小时；剩余不到三分之一时下次连接换新证书。
	ClientCertTTL time.Duration
	// RelayCertTTL 是续期签发的中继证书有效期，默认 90 天。
	RelayCertTTL time.Duration
	// Hub / Credential 是 Tunnel Hub 与凭据代换端点的进程内 listener；为 nil 时拒绝该服务的 Open。
	Hub        *Listener
	Credential *Listener
	// EnrollUpstream 是控制面注册服务的地址（host:port），注册流量原样透传；为空时拒绝注册的 Open。
	EnrollUpstream string
	// AuthorizeRenewal 在校验 CSR 之后、签发之前调用（确认事项 49）：返回 ErrRenewalAwaitingApproval 时登记待批准、不签发；
	// 返回其他错误时同样不签发。为 nil 时直接签发（auto）。
	AuthorizeRenewal func(ctx context.Context, r RenewalRequest) error
	// OnRenewed 在续期签发之后、把证书交给中继之前调用（写审计）；返回错误时不交付证书。
	OnRenewed func(ctx context.Context, c CertificateIssued) error
	// Registerer 注册连接器指标；为空时使用私有的 Registry。
	Registerer prometheus.Registerer
	Logger     *slog.Logger
	Clock      clock.Clock
	// Backoff 是会话断开后的重连退避，默认 1 秒起、上限 30 秒。
	Backoff stream.Backoff
	// DrainGrace 是退出时发送 Drain 并等待已有数据流结束的总上限，默认 5 秒。
	DrainGrace time.Duration
	// NoSessionAlert 是连续没有任何会话多久后记一条 Error 日志，默认 5 分钟。
	NoSessionAlert time.Duration
}

// Connector 是 Gateway 内的中继连接器：向外连接每个中继，按中继的 Open 把沙箱连接接到本进程的 Hub、代换端点，或透传到
// 控制面注册服务。中继只能请求三种服务的枚举，上游地址只在这里配置。
type Connector struct {
	cfg     ConnectorConfig
	metrics *connectorMetrics

	certMu     sync.Mutex
	clientCert *tls.Certificate

	mu          sync.Mutex
	sessions    map[*connectorSession]struct{}
	lastRenew   map[string]time.Time
	lastSession time.Time
	streams     atomic.Int64
}

type connectorSession struct {
	peer   Peer
	client relayv1.RelayServiceClient
	leaf   func() *x509.Certificate
	active atomic.Int64

	sendMu sync.Mutex
	ctrl   grpc.BidiStreamingClient[relayv1.ConnectorMessage, relayv1.RelayMessage]
}

func (s *connectorSession) send(m *relayv1.ConnectorMessage) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	return s.ctrl.Send(m)
}

// NewConnector 创建连接器。
func NewConnector(cfg ConnectorConfig) (*Connector, error) {
	if cfg.CA == nil {
		return nil, errors.New("relay connector requires the platform CA")
	}
	for _, p := range cfg.Peers {
		if !pki.ValidRelayName(p.Name) || p.Addr == "" || len(normalizeFingerprint(p.SPKISHA256)) != 64 {
			return nil, fmt.Errorf("invalid relay peer %q", p.Name)
		}
	}
	if cfg.ConnectionsPerPeer <= 0 {
		cfg.ConnectionsPerPeer = defaultConnectionsPerPeer
	}
	if cfg.MaxStreams <= 0 {
		cfg.MaxStreams = defaultConnectorStreams
	}
	if cfg.ClientCertTTL <= 0 {
		cfg.ClientCertTTL = defaultClientCertTTL
	}
	if cfg.RelayCertTTL <= 0 {
		cfg.RelayCertTTL = DefaultRelayCertTTL
	}
	if cfg.DrainGrace <= 0 {
		cfg.DrainGrace = defaultDrainGrace
	}
	if cfg.NoSessionAlert <= 0 {
		cfg.NoSessionAlert = defaultNoSessionAlert
	}
	if cfg.Backoff.Initial <= 0 {
		cfg.Backoff = stream.DefaultBackoff()
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.Real{}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.Registerer == nil {
		cfg.Registerer = prometheus.NewRegistry()
	}
	if cfg.Replica = replicaLabel(cfg.Replica); cfg.Replica == "unknown" {
		cfg.Replica = ""
	}
	m, err := newConnectorMetrics(cfg.Registerer, cfg.Peers)
	if err != nil {
		return nil, err
	}
	return &Connector{
		cfg: cfg, metrics: m, sessions: map[*connectorSession]struct{}{}, lastRenew: map[string]time.Time{},
		lastSession: cfg.Clock.Now(),
	}, nil
}

// Run 维持到每个中继的会话直到 ctx 结束；结束时先在所有会话上发 Drain，等已有数据流结束（最多 DrainGrace）再断开。
func (c *Connector) Run(ctx context.Context) {
	// 会话与数据流在 ctx 结束后还要保持到排空结束，所以用独立的 context。
	streamCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	var wg sync.WaitGroup
	for _, p := range c.cfg.Peers {
		for i := range c.cfg.ConnectionsPerPeer {
			wg.Go(func() { c.maintain(ctx, streamCtx, p, i) })
		}
	}
	wg.Go(func() { c.watchSessions(ctx) })
	c.cfg.Logger.InfoContext(ctx, "relay connector started", "peers", len(c.cfg.Peers),
		"connections_per_peer", c.cfg.ConnectionsPerPeer, "max_streams", c.cfg.MaxStreams)
	<-ctx.Done()
	// 排空上限也必须覆盖 Drain 的发送：流控或发送锁阻塞时，取消会话才能解除等待。
	drainTimer := time.AfterFunc(c.cfg.DrainGrace, cancel)
	c.drain(streamCtx)
	drainTimer.Stop()
	cancel()
	wg.Wait()
	c.cfg.Logger.Info("relay connector stopped")
}

// drain 在所有会话上发 Drain（中继不再分配新连接），然后等已有数据流结束，最多 DrainGrace。
func (c *Connector) drain(ctx context.Context) {
	c.mu.Lock()
	sessions := make([]*connectorSession, 0, len(c.sessions))
	for s := range c.sessions {
		sessions = append(sessions, s)
	}
	c.mu.Unlock()
	for _, s := range sessions {
		_ = s.send(&relayv1.ConnectorMessage{Payload: &relayv1.ConnectorMessage_Drain{Drain: &relayv1.Drain{}}})
	}
	deadline := time.NewTimer(c.cfg.DrainGrace)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for c.streams.Load() > 0 {
		select {
		case <-deadline.C:
			return
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// maintain 维持到一个中继的一条会话：断开后按退避重连，直到 ctx 结束。
func (c *Connector) maintain(ctx, streamCtx context.Context, p Peer, idx int) {
	b := c.cfg.Backoff
	log := c.cfg.Logger.With("relay", p.Name, "relay_addr", p.Addr, "connection", idx)
	for ctx.Err() == nil {
		established, err := c.session(ctx, streamCtx, p, log)
		if ctx.Err() != nil {
			return
		}
		if established {
			b.Reset()
			log.WarnContext(ctx, "relay session ended", "error", err)
		} else {
			// 中继证书的名称、指纹或链不符时，错误中写明原因（TLS 握手阶段由 verifyRelay 返回）。
			log.WarnContext(ctx, "relay connection failed", "error", err)
		}
		select {
		case <-time.After(b.Next()):
		case <-ctx.Done():
			return
		}
	}
}

// session 建立一条会话并处理控制流，直到会话结束；established 表示收到过 RelayHello。
func (c *Connector) session(ctx, streamCtx context.Context, p Peer, log *slog.Logger) (bool, error) {
	var leaf atomic.Pointer[x509.Certificate]
	cc, err := grpc.NewClient(p.Addr,
		grpc.WithTransportCredentials(credentials.NewTLS(c.tlsConfig(p, &leaf))),
		// 与节点隧道一致：30 秒探测、10 秒超时（tunnel/agent.go）。
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 30 * time.Second, Timeout: 10 * time.Second, PermitWithoutStream: true}),
		// 调大窗口（流 1 MiB、连接 16 MiB），减轻 T3 交互与快照传输之间的队头阻塞。
		grpc.WithInitialWindowSize(1<<20), grpc.WithInitialConnWindowSize(16<<20),
	)
	if err != nil {
		return false, err
	}
	defer func() { _ = cc.Close() }()
	sctx, cancel := context.WithCancel(streamCtx)
	defer cancel()
	// ctx 结束（Gateway 退出）时不立即断开：Run 先排空，再取消 streamCtx。
	s := &connectorSession{peer: p, client: relayv1.NewRelayServiceClient(cc), leaf: leaf.Load}
	ctrl, err := s.client.Connect(sctx)
	if err != nil {
		return false, err
	}
	s.ctrl = ctrl
	if err := s.send(&relayv1.ConnectorMessage{Payload: &relayv1.ConnectorMessage_Hello{Hello: &relayv1.ConnectorHello{
		MaxStreams: uint32(c.cfg.MaxStreams), //nolint:gosec // 配置校验保证在 uint32 范围内
		Replica:    c.cfg.Replica,
	}}}); err != nil {
		return false, err
	}
	helloTimer := time.AfterFunc(relayHelloTimeout, cancel)
	first, err := ctrl.Recv()
	helloTimer.Stop()
	if err != nil {
		return false, err
	}
	hello := first.GetHello()
	if hello == nil || hello.GetRelayName() != p.Name {
		return false, fmt.Errorf("unexpected relay hello %q", hello.GetRelayName())
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	c.addSession(s)
	defer c.removeSession(s)
	log.InfoContext(ctx, "relay session connected", "relay_version", hello.GetVersion(),
		"relay_certificate_expires_at", hello.GetCertificateExpiresAt().AsTime())
	for {
		m, err := ctrl.Recv()
		if err != nil {
			return true, err
		}
		switch msg := m.GetPayload().(type) {
		case *relayv1.RelayMessage_Open:
			c.handleOpen(sctx, s, msg.Open, log)
		case *relayv1.RelayMessage_RenewRequest:
			go func() {
				resp := c.renew(sctx, s, msg.RenewRequest.GetCsrDer(), log)
				if err := s.send(&relayv1.ConnectorMessage{Payload: &relayv1.ConnectorMessage_RenewResponse{RenewResponse: resp}}); err != nil {
					log.WarnContext(sctx, "send relay renewal response", "error", err)
				}
			}()
		default:
			log.WarnContext(sctx, "unexpected relay message")
		}
	}
}

func (c *Connector) addSession(s *connectorSession) {
	c.mu.Lock()
	c.sessions[s] = struct{}{}
	c.lastSession = c.cfg.Clock.Now()
	c.mu.Unlock()
	c.metrics.sessions.WithLabelValues(s.peer.Name).Inc()
	if leaf := s.leaf(); leaf != nil {
		c.metrics.certExpiry.WithLabelValues(s.peer.Name).Set(leaf.NotAfter.Sub(c.cfg.Clock.Now()).Seconds())
	}
}

func (c *Connector) removeSession(s *connectorSession) {
	c.mu.Lock()
	delete(c.sessions, s)
	c.lastSession = c.cfg.Clock.Now()
	c.mu.Unlock()
	c.metrics.sessions.WithLabelValues(s.peer.Name).Dec()
}

// Sessions 返回当前的会话数（全部中继）。
func (c *Connector) Sessions() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.sessions)
}

// watchSessions 在连续 NoSessionAlert 没有任何会话时记一条 Error 日志（需要人工处理：中继宕机、平台出口故障或指纹不符）。
func (c *Connector) watchSessions(ctx context.Context) {
	interval := min(30*time.Second, c.cfg.NoSessionAlert/5)
	t := time.NewTicker(interval)
	defer t.Stop()
	alerted := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		c.mu.Lock()
		n, since := len(c.sessions), c.cfg.Clock.Now().Sub(c.lastSession)
		c.mu.Unlock()
		switch {
		case n > 0:
			alerted = false
		case since >= c.cfg.NoSessionAlert && !alerted:
			alerted = true
			c.cfg.Logger.ErrorContext(ctx, "relay connector has no session to any relay", "since", since.Round(time.Second))
		}
	}
}

// tlsConfig 返回连接中继的 TLS 配置：TLS 1.3；客户端证书是就地签发的 relay-connector 证书；中继证书必须由平台 CA 签发、
// 名称等于配置、SPKI 等于固定的指纹。中继证书没有 DNS SAN，所以不做主机名校验，三项在 VerifyConnection 中完成。
func (c *Connector) tlsConfig(p Peer, leaf *atomic.Pointer[x509.Certificate]) *tls.Config {
	pin := normalizeFingerprint(p.SPKISHA256)
	return &tls.Config{
		MinVersion:           tls.VersionTLS13,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return c.clientCertificate() },
		InsecureSkipVerify:   true, //nolint:gosec // 链、名称与 SPKI 在 VerifyConnection 中校验
		VerifyConnection: func(cs tls.ConnectionState) error {
			cert, err := verifyRelay(cs, c.cfg.CA, p.Name, pin, c.cfg.Clock.Now())
			if err != nil {
				return fmt.Errorf("relay %s: %w", p.Name, err)
			}
			leaf.Store(cert)
			return nil
		},
	}
}

// verifyRelay 校验中继的服务端证书：平台 CA 签发且可用于 ServerAuth、URI SAN 是 opengent://relay/<name>、SPKI 等于 pin。
func verifyRelay(cs tls.ConnectionState, ca *pki.CA, name, pin string, now time.Time) (*x509.Certificate, error) {
	if len(cs.PeerCertificates) == 0 {
		return nil, errors.New("no relay certificate")
	}
	leaf := cs.PeerCertificates[0]
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots: ca.Pool(), CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err != nil {
		return nil, fmt.Errorf("certificate is not issued by the platform CA: %w", err)
	}
	got, err := pki.RelayNameFromCertificate(leaf)
	if err != nil {
		return nil, err
	}
	if got != name {
		return nil, fmt.Errorf("relay name mismatch: certificate names %q", got)
	}
	if fp := pki.SPKIFingerprint(leaf); fp != pin {
		return nil, fmt.Errorf("SPKI fingerprint mismatch: relay presents %s, configured %s", fp, pin)
	}
	return leaf, nil
}

// clientCertificate 返回连接器证书；剩余有效期不到三分之一时重新签发（只在内存中，不落盘）。
func (c *Connector) clientCertificate() (*tls.Certificate, error) {
	c.certMu.Lock()
	defer c.certMu.Unlock()
	now := c.cfg.Clock.Now()
	if cur := c.clientCert; cur != nil && cur.Leaf != nil && cur.Leaf.NotAfter.Sub(now) > c.cfg.ClientCertTTL/3 {
		return cur, nil
	}
	cert, err := c.cfg.CA.IssuePlatformClient(pki.RelayConnectorName, c.cfg.ClientCertTTL)
	if err != nil {
		return nil, err
	}
	if cert.Leaf == nil && len(cert.Certificate) > 0 {
		if cert.Leaf, err = x509.ParseCertificate(cert.Certificate[0]); err != nil {
			return nil, err
		}
	}
	c.clientCert = &cert
	return c.clientCert, nil
}

// handleOpen 处理一个 Open：超出 max_streams 时拒绝，否则在新 goroutine 中回连 OpenData 并接到上游。
func (c *Connector) handleOpen(ctx context.Context, s *connectorSession, open *relayv1.Open, log *slog.Logger) {
	switch svc := open.GetService(); {
	case svc != relayv1.Service_SERVICE_ENROLL && svc != relayv1.Service_SERVICE_HUB && svc != relayv1.Service_SERVICE_CREDENTIAL:
		// 中继只能请求三种服务的枚举；其他值一律拒绝，不形成任意地址的转发。
		go c.refuse(ctx, s, open, openUnknownService, "unknown service")
		return
	case !c.serves(svc):
		go c.refuse(ctx, s, open, openUpstreamUnavailable, "service not available")
		return
	}
	if s.active.Add(1) > int64(c.cfg.MaxStreams) {
		s.active.Add(-1)
		go c.refuse(ctx, s, open, openMaxStreams, "max_streams exceeded")
		return
	}
	go func() {
		defer s.active.Add(-1)
		c.serveOpen(ctx, s, open, log)
	}()
}

// serves 表示本 Gateway 是否提供该服务（代换端点、注册透传都是可选的）。
func (c *Connector) serves(svc relayv1.Service) bool {
	switch svc {
	case relayv1.Service_SERVICE_HUB:
		return c.cfg.Hub != nil
	case relayv1.Service_SERVICE_CREDENTIAL:
		return c.cfg.Credential != nil
	case relayv1.Service_SERVICE_ENROLL:
		return c.cfg.EnrollUpstream != ""
	}
	return false
}

// refuse 回连一条只带 error 的 OpenData，中继随即关闭沙箱连接。
func (c *Connector) refuse(ctx context.Context, s *connectorSession, open *relayv1.Open, result, reason string) {
	c.metrics.opens.WithLabelValues(serviceLabel(open.GetService()), result).Inc()
	octx, cancel := context.WithTimeout(ctx, relayHelloTimeout)
	defer cancel()
	ds, err := s.client.OpenData(octx)
	if err != nil {
		return
	}
	_ = ds.Send(&tunnelv1.DataFrame{StreamId: open.GetStreamId(), Error: reason})
	_ = ds.CloseSend()
	_, _ = ds.Recv() // 等中继结束这条流
}

// serveOpen 连接上游、回连 OpenData，然后双向复制直到任一方向结束。
func (c *Connector) serveOpen(ctx context.Context, s *connectorSession, open *relayv1.Open, log *slog.Logger) {
	svc := open.GetService()
	label := serviceLabel(svc)
	var (
		target   *Listener
		upstream net.Conn
	)
	switch svc {
	case relayv1.Service_SERVICE_HUB:
		target = c.cfg.Hub
	case relayv1.Service_SERVICE_CREDENTIAL:
		target = c.cfg.Credential
	case relayv1.Service_SERVICE_ENROLL:
		dctx, cancel := context.WithTimeout(ctx, enrollDialTimeout)
		var d net.Dialer
		conn, err := d.DialContext(dctx, "tcp", c.cfg.EnrollUpstream)
		cancel()
		if err != nil {
			log.WarnContext(ctx, "relay: dial enroll upstream failed", "error", err)
			c.refuse(ctx, s, open, openUpstreamUnavailable, "upstream unavailable")
			return
		}
		upstream = conn
	}
	if target == nil && upstream == nil { // handleOpen 已检查，这里只是防御
		c.refuse(ctx, s, open, openUpstreamUnavailable, "service not available")
		return
	}
	closeUp := func() {
		if upstream != nil {
			_ = upstream.Close()
		}
	}
	sctx, cancel := context.WithCancel(ctx)
	ds, err := s.client.OpenData(sctx)
	if err != nil {
		cancel()
		closeUp()
		c.metrics.opens.WithLabelValues(label, openStreamFailed).Inc()
		return
	}
	if err := ds.Send(&tunnelv1.DataFrame{StreamId: open.GetStreamId()}); err != nil {
		cancel()
		closeUp()
		c.metrics.opens.WithLabelValues(label, openStreamFailed).Inc()
		return
	}
	conn := stream.NewConn(open.GetStreamId(), ds, cancel, func() { _ = ds.CloseSend() })
	if target != nil {
		// 交给本进程的 TLS 服务：net.Pipe 支持服务端反复设置的读写超时（数据流适配器的超时是终结性的）。
		a, b := net.Pipe()
		remote := relayAddr("relay/" + s.peer.Name + "/" + clientAddrLabel(open.GetClientAddr()))
		if err := target.deliver(sctx, &relayedConn{Conn: b, remote: remote}); err != nil {
			_ = a.Close()
			_ = b.Close()
			_ = conn.Close()
			c.metrics.opens.WithLabelValues(label, openUpstreamUnavailable).Inc()
			return
		}
		upstream = a
	}
	c.metrics.opens.WithLabelValues(label, openForwarded).Inc()
	gauge := c.metrics.streams.WithLabelValues(label)
	gauge.Inc()
	c.streams.Add(1)
	defer func() {
		gauge.Dec()
		c.streams.Add(-1)
	}()
	start := time.Now()
	stream.Pipe(conn, upstream)
	log.DebugContext(ctx, "relay stream closed", "service", label, "relay_client_addr", clientAddrLabel(open.GetClientAddr()),
		"duration", time.Since(start))
}

// clientAddrLabel 把中继声明的沙箱地址（不可信）限制为短的可打印字符串，只用于日志。
func clientAddrLabel(s string) string {
	if len(s) > maxClientAddrLen {
		s = s[:maxClientAddrLen]
	}
	for _, r := range s {
		if r < 0x21 || r > 0x7e {
			return "invalid"
		}
	}
	if s == "" {
		return "unknown"
	}
	return s
}

// renew 处理中继的续期请求：CSR 的公钥必须是固定的那把（SPKI 不变），名称取配置而不是 CSR；当前证书剩余有效期
// 不到一半、且距上次签发超过 minRenewInterval 时才签发。签发写审计，失败时不交付证书。
func (c *Connector) renew(ctx context.Context, s *connectorSession, csrDER []byte, log *slog.Logger) *relayv1.RenewResponse {
	refuse := func(reason string) *relayv1.RenewResponse {
		log.WarnContext(ctx, "relay certificate renewal refused", "reason", reason)
		c.metrics.renewals.WithLabelValues(s.peer.Name, renewalRefused).Inc()
		return &relayv1.RenewResponse{Error: reason}
	}
	now := c.cfg.Clock.Now()
	leaf := s.leaf()
	if leaf != nil {
		c.metrics.certExpiry.WithLabelValues(s.peer.Name).Set(leaf.NotAfter.Sub(now).Seconds())
	}
	if leaf != nil && leaf.NotAfter.Sub(now) > leaf.NotAfter.Sub(leaf.NotBefore)/2 {
		return refuse("renewal is not due yet")
	}
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil || csr.CheckSignature() != nil {
		return refuse("invalid CSR")
	}
	fp, err := pki.PublicKeySPKIFingerprint(csr.PublicKey)
	if err != nil || fp != normalizeFingerprint(s.peer.SPKISHA256) {
		return refuse("CSR public key does not match the pinned relay key")
	}
	if c.cfg.AuthorizeRenewal != nil {
		req := RenewalRequest{Name: s.peer.Name, SPKISHA256: fp}
		if leaf != nil {
			req.CurrentNotAfter = leaf.NotAfter
		}
		if err := c.cfg.AuthorizeRenewal(ctx, req); err != nil {
			if !errors.Is(err, ErrRenewalAwaitingApproval) {
				log.ErrorContext(ctx, "authorize relay certificate renewal", "error", err)
				return refuse("renewal could not be authorized")
			}
			c.metrics.renewals.WithLabelValues(s.peer.Name, renewalAwaiting).Inc()
			// 批准前中继继续使用当前证书；临近到期时提高日志级别，提醒超级管理员在 Admin Web 中批准。
			if leaf != nil && leaf.NotAfter.Sub(now) < renewalExpiryAlert {
				log.ErrorContext(ctx, "relay certificate expires soon and its renewal awaits approval", "expires_at", leaf.NotAfter)
			} else {
				log.WarnContext(ctx, "relay certificate renewal awaits approval")
			}
			return &relayv1.RenewResponse{Error: ErrRenewalAwaitingApproval.Error()}
		}
	}
	c.mu.Lock()
	if last, ok := c.lastRenew[s.peer.Name]; ok && now.Sub(last) < minRenewInterval {
		c.mu.Unlock()
		return refuse("renewal requested too often")
	}
	c.lastRenew[s.peer.Name] = now
	c.mu.Unlock()
	cert, err := c.cfg.CA.SignRelay(csrDER, s.peer.Name, c.cfg.RelayCertTTL)
	if err != nil {
		return refuse("sign relay certificate failed")
	}
	issued := CertificateIssued{Name: s.peer.Name, SPKISHA256: fp, Serial: cert.SerialNumber.Text(16), NotAfter: cert.NotAfter}
	if c.cfg.OnRenewed != nil {
		if err := c.cfg.OnRenewed(ctx, issued); err != nil {
			log.ErrorContext(ctx, "record relay certificate renewal", "error", err)
			c.mu.Lock()
			delete(c.lastRenew, s.peer.Name)
			c.mu.Unlock()
			return &relayv1.RenewResponse{Error: "renewal could not be recorded"}
		}
	}
	log.InfoContext(ctx, "relay certificate renewed", "serial", issued.Serial, "expires_at", issued.NotAfter)
	c.metrics.renewals.WithLabelValues(s.peer.Name, renewalIssued).Inc()
	return &relayv1.RenewResponse{CertificateDer: cert.Raw}
}

// connectorMetrics 是 Gateway 侧的中继指标（plan-e2b-public-relay.md 第七节）。
type connectorMetrics struct {
	sessions *prometheus.GaugeVec
	streams  *prometheus.GaugeVec
	opens    *prometheus.CounterVec
	// renewals 是中继证书续期请求的结果；certExpiry 是连接器看到的中继证书剩余有效期（握手与续期时更新）。
	renewals   *prometheus.CounterVec
	certExpiry *prometheus.GaugeVec
}

func newConnectorMetrics(reg prometheus.Registerer, peers []Peer) (*connectorMetrics, error) {
	m := &connectorMetrics{
		sessions: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "opengent_gateway_relay_sessions", Help: "Connected relay sessions of this Gateway replica by relay.",
		}, []string{"peer"}),
		streams: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "opengent_gateway_relay_streams", Help: "Relayed streams being forwarded by service.",
		}, []string{"service"}),
		opens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "opengent_gateway_relay_open_total", Help: "Open requests from relays by service and result.",
		}, []string{"service", "result"}),
		renewals: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "opengent_gateway_relay_renewals_total", Help: "Relay certificate renewal requests by relay and result (issued, refused, awaiting_approval).",
		}, []string{"peer", "result"}),
		certExpiry: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "opengent_gateway_relay_cert_expiry_seconds", Help: "Remaining validity of each relay's certificate as seen by this Gateway replica.",
		}, []string{"peer"}),
	}
	for _, col := range []prometheus.Collector{m.sessions, m.streams, m.opens, m.renewals, m.certExpiry} {
		if err := reg.Register(col); err != nil {
			return nil, fmt.Errorf("register relay connector metrics: %w", err)
		}
	}
	for _, p := range peers {
		m.sessions.WithLabelValues(p.Name)
		for _, r := range []string{renewalIssued, renewalRefused, renewalAwaiting} {
			m.renewals.WithLabelValues(p.Name, r)
		}
	}
	for _, svc := range publicServices {
		m.streams.WithLabelValues(serviceLabel(svc))
		for _, r := range []string{openForwarded, openMaxStreams, openUpstreamUnavailable, openStreamFailed} {
			m.opens.WithLabelValues(serviceLabel(svc), r)
		}
	}
	return m, nil
}
