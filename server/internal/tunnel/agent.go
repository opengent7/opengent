package tunnel

import (
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	"github.com/opengent7/opengent/server/internal/pki"
	tunnelstream "github.com/opengent7/opengent/server/internal/tunnel/stream"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

var ErrNotConnected = errors.New("tunnel is not connected")

var (
	clientKeepalive = keepalive.ClientParameters{Time: 30 * time.Second, Timeout: 10 * time.Second, PermitWithoutStream: true}
	serverKeepalive = keepalive.EnforcementPolicy{MinTime: 20 * time.Second, PermitWithoutStream: true}
)

const (
	reconcileSendTimeout        = 10 * time.Second
	reconnectFreshGuard         = 2 * time.Second
	resumeWatchPollInterval     = 2 * time.Second
	resumeClockJumpThreshold    = 5 * time.Second
	tunnelInitialWindowSize     = 1 << 20
	tunnelInitialConnWindowSize = 16 << 20

	maxConcurrentDataOpens     = 128
	maxPerInstanceDataOpens    = 32
	maxConcurrentControlOpens  = 32
	maxPerInstanceControlOpens = 8
	rejectWorkerCount          = 16
	rejectQueueDepth           = 512
	controlRejectQueueDepth    = 512
	controlStreamPort          = uint32(7444)
)

type openRejectReason uint8

const (
	openAdmitted openRejectReason = iota
	openRejectedGlobalLimit
	openRejectedInstanceLimit
)

type openLimiter struct {
	globalLimit      int
	perInstanceLimit int

	mu          sync.Mutex
	total       int
	perInstance map[string]int
}

func newOpenLimiter(globalLimit, perInstanceLimit int) *openLimiter {
	if perInstanceLimit <= 0 || perInstanceLimit > globalLimit {
		perInstanceLimit = globalLimit
	}
	return &openLimiter{
		globalLimit:      globalLimit,
		perInstanceLimit: perInstanceLimit,
		perInstance:      make(map[string]int),
	}
}

func (l *openLimiter) tryAcquire(instanceID string) (func(), openRejectReason) {
	l.mu.Lock()
	if l.globalLimit <= 0 {
		l.mu.Unlock()
		return nil, openRejectedGlobalLimit
	}
	if l.perInstance[instanceID] >= l.perInstanceLimit {
		l.mu.Unlock()
		return nil, openRejectedInstanceLimit
	}
	if l.total >= l.globalLimit {
		l.mu.Unlock()
		return nil, openRejectedGlobalLimit
	}
	l.total++
	l.perInstance[instanceID]++
	l.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			l.total--
			if n := l.perInstance[instanceID] - 1; n <= 0 {
				delete(l.perInstance, instanceID)
			} else {
				l.perInstance[instanceID] = n
			}
			l.mu.Unlock()
		})
	}, openAdmitted
}

var errReconnectRequested = errors.New("tunnel reconnect requested")

func ServerOptions(tlsCfg *tls.Config) []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.Creds(credentials.NewTLS(tlsCfg)),
		grpc.MaxConcurrentStreams(1024),
		grpc.KeepaliveEnforcementPolicy(serverKeepalive),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: time.Minute, Timeout: 20 * time.Second}),
		grpc.InitialWindowSize(tunnelInitialWindowSize),
		grpc.InitialConnWindowSize(tunnelInitialConnWindowSize),
	}
}

type ControlHandler interface {
	HandleControl(ctx context.Context, msg *tunnelv1.ControlMessage)
}

type Dialer func(ctx context.Context, instanceID string, port uint32) (net.Conn, error)

type CertStore interface {
	Certificate() (*tls.Certificate, error)
	Replace(cert tls.Certificate) error
}

type MemoryCertStore struct {
	mu   sync.Mutex
	cert tls.Certificate
}

func NewMemoryCertStore(cert tls.Certificate) *MemoryCertStore { return &MemoryCertStore{cert: cert} }

func (m *MemoryCertStore) Certificate() (*tls.Certificate, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.cert
	return &c, nil
}

func (m *MemoryCertStore) Replace(cert tls.Certificate) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cert = cert
	return nil
}

const DefaultNodeRefresh = time.Minute

type AgentConfig struct {
	Address           string
	ServerName        string
	CA                *x509.Certificate
	Certs             CertStore
	Node              func() *tunnelv1.NodeInfo
	NodeRefresh       time.Duration
	Reconcile         func(ctx context.Context) *tunnelv1.ReconcileReport
	ReconcileGuard    sync.Locker
	Heartbeat         func() *tunnelv1.Heartbeat
	heartbeatInterval time.Duration
	rejectOpenDataFn  func(ctx context.Context) error
	Handler           ControlHandler
	Dial              Dialer
	Backoff           Backoff
	Logger            *slog.Logger
	OnConnected       func()
	DetectClockJump   bool
}

type Agent struct {
	cfg            AgentConfig
	pendingRenewal *pendingRenewal

	mu          sync.Mutex
	current     *agentSession
	client      tunnelv1.TunnelServiceClient
	connectedAt time.Time
	lastKickAt  time.Time
	kick        chan struct{}
}

type pendingRenewal struct {
	previous *x509.Certificate
	key      *ecdsa.PrivateKey
	csr      []byte
	until    time.Time
}

type agentSession struct {
	send chan outbound
	done chan struct{}
}

type outbound struct {
	msg    *tunnelv1.AgentMessage
	result chan error
}

func NewAgent(cfg AgentConfig) *Agent {
	if cfg.Backoff.Initial <= 0 {
		cfg.Backoff = DefaultBackoff()
	}
	return &Agent{cfg: cfg, kick: make(chan struct{}, 1)}
}

func (a *Agent) kickCh() chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.kick == nil {
		a.kick = make(chan struct{}, 1)
	}
	return a.kick
}

func (a *Agent) Reconnect() bool {
	a.mu.Lock()
	now := time.Now().Round(0)
	freshConn := a.current != nil && !a.connectedAt.IsZero() && !now.Before(a.connectedAt) && now.Sub(a.connectedAt) < reconnectFreshGuard
	recentKick := !a.lastKickAt.IsZero() && !now.Before(a.lastKickAt) && now.Sub(a.lastKickAt) < reconnectFreshGuard
	if freshConn || recentKick {
		a.mu.Unlock()
		return false
	}
	a.lastKickAt = now
	if a.kick == nil {
		a.kick = make(chan struct{}, 1)
	}
	ch := a.kick
	a.mu.Unlock()
	select {
	case ch <- struct{}{}:
	default:
	}
	return true
}

func (a *Agent) Send(ctx context.Context, msg *tunnelv1.AgentMessage) error {
	a.mu.Lock()
	s := a.current
	a.mu.Unlock()
	if s == nil {
		return ErrNotConnected
	}
	return sendOn(ctx, s, msg)
}

func sendOn(ctx context.Context, s *agentSession, msg *tunnelv1.AgentMessage) error {
	o := outbound{msg: msg, result: make(chan error, 1)}
	select {
	case s.send <- o:
	case <-s.done:
		return ErrNotConnected
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-o.result:
		if err != nil {
			return fmt.Errorf("%w: %w", ErrNotConnected, err)
		}
		return nil
	case <-s.done:
		return ErrNotConnected
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *Agent) OpenEgress(ctx context.Context, mode string) (net.Conn, error) {
	a.mu.Lock()
	client, connected := a.client, a.current != nil
	a.mu.Unlock()
	if client == nil || !connected {
		return nil, ErrNotConnected
	}
	sctx, cancel := context.WithCancel(metadata.AppendToOutgoingContext(ctx, egressMetadata, mode))
	stream, err := client.Egress(sctx)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("open egress stream: %w", err)
	}
	return tunnelstream.NewConn(newStreamID(), stream, cancel, func() { _ = stream.CloseSend() }), nil
}

func (a *Agent) Run(ctx context.Context) error {
	pool := x509.NewCertPool()
	pool.AddCert(a.cfg.CA)
	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS13,
		RootCAs:    pool,
		ServerName: a.cfg.ServerName,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			return a.cfg.Certs.Certificate()
		},
	}
	log := a.cfg.Logger.With("hub", a.cfg.Address)
	bo := a.cfg.Backoff
	for {
		connected, err := a.connect(ctx, tlsCfg)
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, errReconnectRequested) {
			bo.Reset()
			continue
		}
		if connected {
			bo.Reset()
		}
		wait := bo.Next()
		log.WarnContext(ctx, "tunnel disconnected, retrying", "error", err, "retry_in", wait)
		select {
		case <-time.After(wait):
		case <-a.kickCh():
			bo.Reset()
			log.InfoContext(ctx, "tunnel reconnect requested during backoff; retrying immediately")
		case <-ctx.Done():
			return nil
		}
	}
}

func (a *Agent) connect(ctx context.Context, tlsCfg *tls.Config) (bool, error) {
	conn, err := grpc.NewClient(a.cfg.Address,
		grpc.WithTransportCredentials(credentials.NewTLS(tlsCfg)),
		grpc.WithKeepaliveParams(clientKeepalive),
		grpc.WithInitialWindowSize(tunnelInitialWindowSize),
		grpc.WithInitialConnWindowSize(tunnelInitialConnWindowSize))
	if err != nil {
		return false, fmt.Errorf("create tunnel client: %w", err)
	}
	defer func() { _ = conn.Close() }()
	client := tunnelv1.NewTunnelServiceClient(conn)
	if a.pendingRenewal != nil && a.renewIfNeeded(ctx, client) {
		return false, errReconnectRequested
	}
	a.mu.Lock()
	a.client = client
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.client = nil
		a.mu.Unlock()
	}()
	return a.session(ctx, client)
}

func (a *Agent) session(ctx context.Context, client tunnelv1.TunnelServiceClient) (bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := client.Connect(ctx)
	if err != nil {
		return false, err
	}
	node := a.cfg.Node()
	if err := stream.Send(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Hello{
		Hello: &tunnelv1.Hello{Node: node},
	}}); err != nil {
		return false, err
	}
	first, err := stream.Recv()
	if err != nil {
		return false, err
	}
	ack := first.GetHelloAck()
	if ack == nil {
		return false, errors.New("expected HelloAck")
	}
	interval := time.Duration(ack.GetHeartbeatIntervalSeconds()) * time.Second
	if a.cfg.heartbeatInterval > 0 {
		interval = a.cfg.heartbeatInterval
	}
	if interval <= 0 {
		interval = 15 * time.Second
	}
	supportsControlReject := ack.GetSupportsControlReject()

	sess := &agentSession{send: make(chan outbound, sendQueueDepth), done: make(chan struct{})}
	a.mu.Lock()
	a.current = sess
	a.connectedAt = time.Now().Round(0)
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		if a.current == sess {
			a.current = nil
		}
		a.mu.Unlock()
		close(sess.done)
	}()
	a.cfg.Logger.InfoContext(ctx, "tunnel connected", "node_id", ack.GetNodeId())
	if a.cfg.OnConnected != nil {
		a.cfg.OnConnected()
	}
	var bgWg sync.WaitGroup
	if a.cfg.NodeRefresh > 0 {
		bgWg.Add(1)
		go func() {
			defer bgWg.Done()
			a.refreshNodeInfo(ctx, sess, node)
		}()
	}
	sendHeartbeat := func() error {
		hb := &tunnelv1.Heartbeat{}
		if a.cfg.Heartbeat != nil {
			hb = a.cfg.Heartbeat()
		}
		return stream.Send(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{Heartbeat: hb}})
	}
	if err := sendHeartbeat(); err != nil {
		cancel()
		bgWg.Wait()
		return true, err
	}
	var reconcileNow chan struct{}
	if a.cfg.Reconcile != nil {
		reconcileNow = make(chan struct{}, 1)
		bgWg.Add(1)
		go func() {
			defer bgWg.Done()
			a.reconcileLoop(ctx, reconcileNow)
		}()
	}
	renewDone := make(chan struct{})
	go func() {
		defer close(renewDone)
		if a.renewLoop(ctx, client) {
			cancel()
		}
	}()
	defer func() {
		cancel()
		<-renewDone
		bgWg.Wait()
	}()

	controlCh := make(chan *tunnelv1.ControlMessage, sendQueueDepth)
	bgWg.Add(1)
	go func() {
		defer bgWg.Done()
		for {
			select {
			case msg := <-controlCh:
				if a.cfg.Handler != nil {
					a.cfg.Handler.HandleControl(ctx, msg)
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	openLim := newOpenLimiter(maxConcurrentDataOpens, maxPerInstanceDataOpens)
	controlOpenLim := newOpenLimiter(maxConcurrentControlOpens, maxPerInstanceControlOpens)
	var (
		controlRejectCh chan *tunnelv1.OpenStream
		rejectCh        chan *tunnelv1.OpenStream
	)
	if supportsControlReject {
		controlRejectCh = make(chan *tunnelv1.OpenStream, controlRejectQueueDepth)
		bgWg.Add(1)
		go func() {
			defer bgWg.Done()
			for {
				select {
				case req := <-controlRejectCh:
					a.sendOpenStreamRejected(ctx, sess, req.GetStreamId(), "agent open stream busy")
				case <-ctx.Done():
					return
				}
			}
		}()
	} else {
		rejectCh = make(chan *tunnelv1.OpenStream, rejectQueueDepth)
		for range rejectWorkerCount {
			bgWg.Add(1)
			go func() {
				defer bgWg.Done()
				for {
					select {
					case req := <-rejectCh:
						_ = a.rejectDataOpen(ctx, client, req, "agent open stream busy")
					case <-ctx.Done():
						return
					}
				}
			}()
		}
	}
	recvErr := make(chan error, 1)
	go func() {
		for {
			msg, err := stream.Recv()
			if err != nil {
				recvErr <- err
				return
			}
			if open := msg.GetOpenStream(); open != nil {
				if ctx.Err() != nil {
					return
				}
				lim := openLim
				if open.GetPort() == controlStreamPort {
					lim = controlOpenLim
				}
				release, rejectReason := lim.tryAcquire(open.GetInstanceId())
				if rejectReason == openAdmitted {
					go func(req *tunnelv1.OpenStream, rel func()) {
						defer rel()
						a.openData(ctx, sess, client, req, rel, supportsControlReject)
					}(open, release)
				} else {
					scope := "global"
					limit := lim.globalLimit
					if rejectReason == openRejectedInstanceLimit {
						scope = "instance"
						limit = lim.perInstanceLimit
					}
					a.cfg.Logger.WarnContext(ctx, "rejecting open stream request: open handshake concurrency limit reached",
						"stream_id", open.GetStreamId(), "instance_id", open.GetInstanceId(), "port", open.GetPort(), "scope", scope, "limit", limit)
					if supportsControlReject {
						select {
						case controlRejectCh <- open:
						case <-ctx.Done():
							return
						default:
							a.sendOpenStreamRejected(ctx, sess, open.GetStreamId(), "agent open stream busy")
						}
					} else {
						select {
						case rejectCh <- open:
						case <-ctx.Done():
							return
						default:
						}
					}
				}
				continue
			}
			select {
			case controlCh <- msg:
			case <-ctx.Done():
				return
			}
		}
	}()

	kick := a.kickCh()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var resumeCh <-chan time.Time
	lastMono := time.Now()
	lastWall := lastMono.UnixNano()
	if a.cfg.DetectClockJump && a.cfg.heartbeatInterval == 0 {
		resumeTicker := time.NewTicker(resumeWatchPollInterval)
		defer resumeTicker.Stop()
		resumeCh = resumeTicker.C
	}
	for {
		select {
		case o := <-sess.send:
			err := stream.Send(o.msg)
			o.result <- err
			if err != nil {
				return true, err
			}
		case <-ticker.C:
			if err := sendHeartbeat(); err != nil {
				return true, err
			}
			if reconcileNow != nil {
				select {
				case reconcileNow <- struct{}{}:
				default:
				}
			}
		case <-resumeCh:
			now := time.Now()
			monoDelta := now.Sub(lastMono)
			wallDelta := time.Duration(now.UnixNano() - lastWall)
			lastMono, lastWall = now, now.UnixNano()
			if wallDelta > monoDelta+resumeClockJumpThreshold {
				if a.Reconnect() {
					a.cfg.Logger.InfoContext(ctx, "detected VM pause/resume clock jump; reconnecting tunnel immediately",
						"mono_delta", monoDelta, "wall_delta", wallDelta)
					return true, errReconnectRequested
				}
			}
		case <-kick:
			nowWall := time.Now().Round(0)
			a.mu.Lock()
			fresh := !a.connectedAt.IsZero() && !nowWall.Before(a.connectedAt) && nowWall.Sub(a.connectedAt) < reconnectFreshGuard
			a.mu.Unlock()
			if !fresh {
				a.cfg.Logger.InfoContext(ctx, "tunnel reconnect requested; replacing active session")
				return true, errReconnectRequested
			}
		case err := <-recvErr:
			return true, err
		case <-ctx.Done():
			return true, ctx.Err()
		}
	}
}

func (a *Agent) reconcileLoop(ctx context.Context, reconcileNow <-chan struct{}) {
	for {
		a.sendReconcile(ctx)
		select {
		case <-reconcileNow:
		case <-ctx.Done():
			return
		}
	}
}

func (a *Agent) sendReconcile(ctx context.Context) {
	if a.cfg.ReconcileGuard != nil {
		a.cfg.ReconcileGuard.Lock()
		defer a.cfg.ReconcileGuard.Unlock()
	}
	if r := a.cfg.Reconcile(ctx); r != nil {
		sendCtx, cancel := context.WithTimeout(ctx, reconcileSendTimeout)
		err := a.Send(sendCtx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{Reconcile: r}})
		cancel()
		if err != nil && ctx.Err() == nil {
			a.cfg.Logger.DebugContext(ctx, "send reconcile report", "error", err)
		}
	}
}

const (
	openHandshakeTimeout  = 15 * time.Second
	rejectDataOpenTimeout = 500 * time.Millisecond
	controlRejectTimeout  = 500 * time.Millisecond
)

func (a *Agent) openData(ctx context.Context, sess *agentSession, client tunnelv1.TunnelServiceClient, open *tunnelv1.OpenStream, onHandshakeDone func(), supportsControlReject bool) {
	log := a.cfg.Logger.With("stream_id", open.GetStreamId(), "instance_id", open.GetInstanceId())
	dialCtx, cancelDial := context.WithTimeout(ctx, 10*time.Second)
	target, dialErr := a.cfg.Dial(dialCtx, open.GetInstanceId(), open.GetPort())
	cancelDial()
	sctx, cancel := context.WithCancel(ctx)
	handshakeTimer := time.AfterFunc(openHandshakeTimeout, cancel)
	stream, err := client.OpenData(sctx)
	if err != nil {
		handshakeTimer.Stop()
		cancel()
		log.WarnContext(ctx, "open data stream", "error", err)
		if target != nil {
			_ = target.Close()
		}
		if supportsControlReject {
			a.sendOpenStreamRejected(ctx, sess, open.GetStreamId(), "agent open data stream failed")
		}
		return
	}
	first := &tunnelv1.DataFrame{StreamId: open.GetStreamId()}
	if dialErr != nil {
		first.Error = "dial instance failed"
		log.WarnContext(ctx, "dial instance", "port", open.GetPort(), "error", dialErr)
	}
	if err := stream.Send(first); err != nil {
		handshakeTimer.Stop()
		_ = stream.CloseSend()
		cancel()
		if target != nil {
			_ = target.Close()
		}
		if supportsControlReject {
			a.sendOpenStreamRejected(ctx, sess, open.GetStreamId(), "agent open data stream failed")
		}
		return
	}
	handshakeTimer.Stop()
	if onHandshakeDone != nil {
		onHandshakeDone()
	}
	if dialErr != nil {
		_ = stream.CloseSend()
		stop := time.AfterFunc(2*time.Second, cancel)
		_, _ = stream.Recv()
		stop.Stop()
		cancel()
		return
	}
	tunnelstream.Pipe(tunnelstream.NewConn(open.GetStreamId(), stream, cancel, func() { _ = stream.CloseSend() }), target)
}

func (a *Agent) rejectDataOpen(ctx context.Context, client tunnelv1.TunnelServiceClient, open *tunnelv1.OpenStream, reason string) bool {
	sctx, cancel := context.WithTimeout(ctx, rejectDataOpenTimeout)
	defer cancel()
	if a.cfg.rejectOpenDataFn != nil {
		if err := a.cfg.rejectOpenDataFn(sctx); err != nil {
			return false
		}
	}
	stream, err := client.OpenData(sctx)
	if err != nil {
		return false
	}
	if err := stream.Send(&tunnelv1.DataFrame{StreamId: open.GetStreamId(), Error: reason}); err != nil {
		_ = stream.CloseSend()
		return false
	}
	_ = stream.CloseSend()
	stop := time.AfterFunc(time.Second, cancel)
	_, _ = stream.Recv()
	stop.Stop()
	return true
}

func (a *Agent) sendOpenStreamRejected(ctx context.Context, sess *agentSession, streamID, reason string) {
	if sess == nil || streamID == "" {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, controlRejectTimeout)
	defer cancel()
	_ = sendOn(sctx, sess, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_OpenStreamRejected{
		OpenStreamRejected: &tunnelv1.OpenStreamRejected{StreamId: streamID, Error: reason},
	}})
}

func (a *Agent) renewLoop(ctx context.Context, client tunnelv1.TunnelServiceClient) bool {
	for {
		cur, err := a.cfg.Certs.Certificate()
		if err != nil || cur == nil || cur.Leaf == nil {
			return false
		}
		life := cur.Leaf.NotAfter.Sub(cur.Leaf.NotBefore)
		wait := max(time.Until(cur.Leaf.NotAfter.Add(-life/3)), 0)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		if a.renewIfNeeded(ctx, client) {
			return true
		}
		retry := time.Minute
		if a.pendingRenewal != nil {
			retry = 4 * time.Second
		}
		timer.Reset(retry)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
}

func (a *Agent) renewIfNeeded(ctx context.Context, client tunnelv1.TunnelServiceClient) bool {
	cur, err := a.cfg.Certs.Certificate()
	if err != nil || cur == nil || cur.Leaf == nil {
		return false
	}
	if p := a.pendingRenewal; p != nil && (!cur.Leaf.Equal(p.previous) || !time.Now().Before(p.until)) {
		a.pendingRenewal = nil
		return false
	}
	lifetime := cur.Leaf.NotAfter.Sub(cur.Leaf.NotBefore)
	if remaining := time.Until(cur.Leaf.NotAfter); remaining <= 0 || remaining > lifetime/3 {
		return false
	}
	id, instanceErr := pki.InstanceIDFromCertificate(cur.Leaf)
	p := a.pendingRenewal
	if p == nil {
		key, csr, err := pki.NewKeyAndCSR(cur.Leaf.Subject.CommonName)
		if err != nil {
			return false
		}
		p = &pendingRenewal{previous: cur.Leaf, key: key, csr: csr, until: time.Now().Add(InstanceRenewalRecoveryWindow)}
		if instanceErr == nil {
			if cur.Leaf.NotAfter.Before(p.until) {
				p.until = cur.Leaf.NotAfter
			}
			a.pendingRenewal = p
		}
	}
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := client.RenewCertificate(rctx, &tunnelv1.RenewCertificateRequest{CsrDer: p.csr})
	if err != nil {
		a.cfg.Logger.WarnContext(ctx, "certificate renewal failed")
		return false
	}
	leaf, err := x509.ParseCertificate(resp.GetCertificateDer())
	now := time.Now()
	if err != nil || !p.key.PublicKey.Equal(leaf.PublicKey) ||
		a.cfg.CA == nil || leaf.SerialNumber.Cmp(cur.Leaf.SerialNumber) == 0 ||
		now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) ||
		leaf.CheckSignatureFrom(a.cfg.CA) != nil {
		return false
	}
	if instanceErr == nil {
		issuedID, err := pki.InstanceIDFromCertificate(leaf)
		if err != nil || issuedID != id {
			return false
		}
	}
	current, err := a.cfg.Certs.Certificate()
	if err != nil || current == nil || current.Leaf == nil || !current.Leaf.Equal(p.previous) {
		a.pendingRenewal = nil
		return false
	}
	if err := a.cfg.Certs.Replace(tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: p.key, Leaf: leaf}); err != nil {
		a.cfg.Logger.ErrorContext(ctx, "store renewed certificate failed")
		return false
	}
	a.pendingRenewal = nil
	a.cfg.Logger.InfoContext(ctx, "node certificate renewed", "expires_at", leaf.NotAfter)
	return true
}

func (a *Agent) refreshNodeInfo(ctx context.Context, sess *agentSession, last *tunnelv1.NodeInfo) {
	t := time.NewTicker(a.cfg.NodeRefresh)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		info := a.cfg.Node()
		if info == nil || proto.Equal(info, last) {
			continue
		}
		sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := sendOn(sendCtx, sess, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_NodeInfo{NodeInfo: info}})
		cancel()
		if err != nil {
			a.cfg.Logger.DebugContext(ctx, "report changed node info", "error", err)
			continue
		}
		a.cfg.Logger.InfoContext(ctx, "reported changed node info", "sandbox_runtimes", info.GetSandboxRuntimes())
		last = info
	}
}
