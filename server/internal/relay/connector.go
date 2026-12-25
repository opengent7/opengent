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

const (
	defaultConnectionsPerPeer = 2
	defaultConnectorStreams   = 2048
	defaultClientCertTTL      = 24 * time.Hour
	DefaultRelayCertTTL       = 90 * 24 * time.Hour
	defaultDrainGrace         = 5 * time.Second
	defaultNoSessionAlert     = 5 * time.Minute
	relayHelloTimeout         = 10 * time.Second
	enrollDialTimeout         = 5 * time.Second
	renewalExpiryAlert        = 14 * 24 * time.Hour
	minRenewInterval          = 10 * time.Minute
	maxClientAddrLen          = 64
)

const (
	openForwarded           = "forwarded"
	openMaxStreams          = "max_streams"
	openUnknownService      = "unknown_service"
	openUpstreamUnavailable = "upstream_unavailable"
	openStreamFailed        = "stream_failed"
)

type Peer struct {
	Name       string
	Addr       string
	SPKISHA256 string
}

type CertificateIssued struct {
	Name       string
	SPKISHA256 string
	Serial     string
	NotAfter   time.Time
}

type RenewalRequest struct {
	Name            string
	SPKISHA256      string
	CurrentNotAfter time.Time
}

var ErrRenewalAwaitingApproval = errors.New("relay certificate renewal awaits approval by a super administrator")

const (
	renewalIssued   = "issued"
	renewalRefused  = "refused"
	renewalAwaiting = "awaiting_approval"
)

type ConnectorConfig struct {
	Peers              []Peer
	ConnectionsPerPeer int
	MaxStreams         int
	Replica            string
	CA                 *pki.CA
	ClientCertTTL      time.Duration
	RelayCertTTL       time.Duration
	Hub                *Listener
	Credential         *Listener
	EnrollUpstream     string
	AuthorizeRenewal   func(ctx context.Context, r RenewalRequest) error
	OnRenewed          func(ctx context.Context, c CertificateIssued) error
	Registerer         prometheus.Registerer
	Logger             *slog.Logger
	Clock              clock.Clock
	Backoff            stream.Backoff
	DrainGrace         time.Duration
	NoSessionAlert     time.Duration
}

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

func (c *Connector) Run(ctx context.Context) {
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
	drainTimer := time.AfterFunc(c.cfg.DrainGrace, cancel)
	c.drain(streamCtx)
	drainTimer.Stop()
	cancel()
	wg.Wait()
	c.cfg.Logger.Info("relay connector stopped")
}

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
			log.WarnContext(ctx, "relay connection failed", "error", err)
		}
		select {
		case <-time.After(b.Next()):
		case <-ctx.Done():
			return
		}
	}
}

func (c *Connector) session(ctx, streamCtx context.Context, p Peer, log *slog.Logger) (bool, error) {
	var leaf atomic.Pointer[x509.Certificate]
	cc, err := grpc.NewClient(p.Addr,
		grpc.WithTransportCredentials(credentials.NewTLS(c.tlsConfig(p, &leaf))),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 30 * time.Second, Timeout: 10 * time.Second, PermitWithoutStream: true}),
		grpc.WithInitialWindowSize(1<<20), grpc.WithInitialConnWindowSize(16<<20),
	)
	if err != nil {
		return false, err
	}
	defer func() { _ = cc.Close() }()
	sctx, cancel := context.WithCancel(streamCtx)
	defer cancel()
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
	renewSem := make(chan struct{}, 1)
	for {
		m, err := ctrl.Recv()
		if err != nil {
			return true, err
		}
		switch msg := m.GetPayload().(type) {
		case *relayv1.RelayMessage_Open:
			c.handleOpen(sctx, s, msg.Open, log)
		case *relayv1.RelayMessage_RenewRequest:
			csr := msg.RenewRequest.GetCsrDer()
			select {
			case renewSem <- struct{}{}:
				go func() {
					defer func() { <-renewSem }()
					resp := c.renew(sctx, s, csr, log)
					if err := s.send(&relayv1.ConnectorMessage{Payload: &relayv1.ConnectorMessage_RenewResponse{RenewResponse: resp}}); err != nil {
						log.WarnContext(sctx, "send relay renewal response", "error", err)
					}
				}()
			default:
				c.metrics.renewals.WithLabelValues(s.peer.Name, renewalRefused).Inc()
				log.WarnContext(sctx, "relay certificate renewal rejected: concurrent renewal already in progress")
				if err := s.send(&relayv1.ConnectorMessage{Payload: &relayv1.ConnectorMessage_RenewResponse{
					RenewResponse: &relayv1.RenewResponse{Error: "renewal already in progress"},
				}}); err != nil {
					log.WarnContext(sctx, "send relay renewal rejection", "error", err)
				}
			}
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

func (c *Connector) Sessions() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.sessions)
}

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

func (c *Connector) handleOpen(ctx context.Context, s *connectorSession, open *relayv1.Open, log *slog.Logger) {
	switch svc := open.GetService(); {
	case svc != relayv1.Service_SERVICE_ENROLL && svc != relayv1.Service_SERVICE_HUB && svc != relayv1.Service_SERVICE_CREDENTIAL:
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
	go c.serveOpen(ctx, s, open, log)
}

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
	_, _ = ds.Recv()
}

func (c *Connector) serveOpen(ctx context.Context, s *connectorSession, open *relayv1.Open, log *slog.Logger) {
	transferred := false
	defer func() {
		if !transferred {
			s.active.Add(-1)
		}
	}()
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
	if target == nil && upstream == nil {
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
	clientLabel := clientAddrLabel(open.GetClientAddr())
	if target != nil {
		var delivered net.Conn = conn
		if svc == relayv1.Service_SERVICE_CREDENTIAL {
			delivered = newReadDeadlineStreamConn(sctx, conn, ds)
		}
		rc := &relayedConn{
			Conn:   delivered,
			remote: relayAddr("relay/" + s.peer.Name + "/" + clientLabel),
		}
		if err := target.deliver(sctx, rc); err != nil {
			_ = rc.Close()
			c.metrics.opens.WithLabelValues(label, openUpstreamUnavailable).Inc()
			return
		}
		c.metrics.opens.WithLabelValues(label, openForwarded).Inc()
		gauge := c.metrics.streams.WithLabelValues(label)
		start := time.Now()
		transferred = rc.activate(sctx, func() {
			gauge.Inc()
			c.streams.Add(1)
		}, func() {
			gauge.Dec()
			c.streams.Add(-1)
			s.active.Add(-1)
			log.DebugContext(ctx, "relay stream closed", "service", label, "relay_client_addr", clientLabel,
				"duration", time.Since(start))
		})
		if !transferred {
			log.DebugContext(ctx, "relay stream closed", "service", label, "relay_client_addr", clientLabel,
				"duration", time.Since(start))
		}
		return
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
	log.DebugContext(ctx, "relay stream closed", "service", label, "relay_client_addr", clientLabel,
		"duration", time.Since(start))
}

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
	c.mu.Lock()
	if last, ok := c.lastRenew[s.peer.Name]; ok && now.Sub(last) < minRenewInterval {
		c.mu.Unlock()
		return refuse("renewal requested too often")
	}
	c.mu.Unlock()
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

type connectorMetrics struct {
	sessions   *prometheus.GaugeVec
	streams    *prometheus.GaugeVec
	opens      *prometheus.CounterVec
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
