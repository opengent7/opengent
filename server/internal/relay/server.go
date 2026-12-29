package relay

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/tunnel/stream"
	relayv1 "github.com/opengent7/opengent/server/proto/gen/relay/v1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const (
	connectorHelloTimeout  = 10 * time.Second
	sessionQueueDepth      = 256
	renewCheckInterval     = time.Hour
	rejectLogInterval      = time.Minute
	meterFlushThreshold    = 1 << 20
	coarseClockDefaultTick = 500 * time.Millisecond
	coarseClockMinTick     = 10 * time.Millisecond
	maxIdleCloseWorkers    = 32
)

type Limits struct {
	HelloTimeout      time.Duration
	MaxHelloBytes     int
	PerIPRate         float64
	PerIPBurst        int
	PerIPConcurrent   int
	MaxConcurrent     int
	OpenTimeout       time.Duration
	IdleTimeout       time.Duration
	DefaultMaxStreams int
}

type Config struct {
	ServerName string
	Certs      *CertStore
	AllowCIDRs []netip.Prefix
	Limits     Limits
	Logger     *slog.Logger
	Clock      clock.Clock
	Version    string
}

type Server struct {
	relayv1.UnimplementedRelayServiceServer
	cfg     Config
	adm     *admission
	metrics *metrics

	mu       sync.Mutex
	sessions map[*session]struct{}
	pending  map[string]*pendingOpen
	renewing *session
	rejects  map[string]int

	coarseNow atomic.Int64

	idleMu      sync.Mutex
	idleConns   map[*idleEntry]struct{}
	sweeperRun  bool
	runActive   bool
	sweeperStop chan struct{}

	closeMu      sync.Mutex
	closeQueue   []func()
	closeWorkers int
}

type aborter interface {
	Abort() error
}

func forceCloseConn(c net.Conn) {
	if c == nil {
		return
	}
	if a, ok := c.(aborter); ok {
		_ = a.Abort()
		return
	}
	_ = c.Close()
}

type idleEntry struct {
	conn   *meteredConn
	idle   time.Duration
	onIdle func()
}

type session struct {
	id         string
	replica    string
	maxStreams int
	active     int
	draining   bool
	send       chan *relayv1.RelayMessage
	done       chan struct{}
}

type pendingOpen struct {
	sess  *session
	ready chan openResult
}

type openResult struct {
	conn    *stream.Conn
	release func()
	err     error
}

func NewServer(cfg Config) *Server {
	if cfg.Clock == nil {
		cfg.Clock = clock.Real{}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	s := &Server{
		cfg:       cfg,
		adm:       newAdmission(cfg.AllowCIDRs, cfg.Limits.PerIPRate, cfg.Limits.PerIPBurst, cfg.Limits.PerIPConcurrent, cfg.Limits.MaxConcurrent),
		sessions:  map[*session]struct{}{},
		pending:   map[string]*pendingOpen{},
		rejects:   map[string]int{},
		idleConns: map[*idleEntry]struct{}{},
	}
	s.coarseNow.Store(time.Now().UnixNano())
	s.metrics = newMetrics(func() float64 { return cfg.Certs.Leaf().NotAfter.Sub(cfg.Clock.Now()).Seconds() })
	return s
}

func (s *Server) GRPCServerOptions() []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.Creds(credentials.NewTLS(ConnectorTLSConfig(s.cfg.Certs, s.cfg.Certs.ca))),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 20 * time.Second, PermitWithoutStream: true}),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: time.Minute, Timeout: 20 * time.Second}),
		grpc.InitialWindowSize(1 << 20),
		grpc.InitialConnWindowSize(16 << 20),
	}
}

func (s *Server) Register(gs *grpc.Server) { relayv1.RegisterRelayServiceServer(gs, s) }

func (s *Server) Healthy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions) > 0
}

func (s *Server) Run(ctx context.Context) {
	s.idleMu.Lock()
	s.runActive = true
	s.ensureSweeperLocked()
	s.idleMu.Unlock()
	defer func() {
		s.idleMu.Lock()
		s.runActive = false
		s.maybeStopSweeperLocked()
		s.idleMu.Unlock()
	}()

	renew := time.NewTicker(renewCheckInterval)
	defer renew.Stop()
	minute := time.NewTicker(rejectLogInterval)
	defer minute.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-renew.C:
			s.maybeRenew()
		case <-minute.C:
			s.adm.sweep(s.cfg.Clock.Now())
			s.flushRejects(ctx)
		}
	}
}

func (s *Server) sweepInterval() time.Duration {
	tick := coarseClockDefaultTick
	if idle := s.cfg.Limits.IdleTimeout; idle > 0 && idle/4 < tick {
		tick = max(idle/4, coarseClockMinTick)
	}
	return tick
}

func (s *Server) ensureSweeperLocked() {
	if s.sweeperRun {
		return
	}
	s.coarseNow.Store(time.Now().UnixNano())
	stop := make(chan struct{})
	s.sweeperStop = stop
	s.sweeperRun = true
	tick := s.sweepInterval()
	go s.runSweeper(tick, stop)
}

func (s *Server) maybeStopSweeperLocked() {
	if !s.sweeperRun || s.runActive || len(s.idleConns) > 0 {
		return
	}
	close(s.sweeperStop)
	s.sweeperStop = nil
	s.sweeperRun = false
}

func (s *Server) runSweeper(tick time.Duration, stop <-chan struct{}) {
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case now := <-ticker.C:
			s.sweepOnce(now.UnixNano(), tick)
		}
	}
}

func (s *Server) sweepOnce(nowNanos int64, tick time.Duration) {
	s.coarseNow.Store(nowNanos)
	var expired []func()
	s.idleMu.Lock()
	for e := range s.idleConns {
		e.conn.flush()
		if e.idle > 0 && nowNanos-e.conn.last.Load() >= int64(e.idle)+int64(tick) {
			delete(s.idleConns, e)
			expired = append(expired, e.onIdle)
		}
	}
	s.maybeStopSweeperLocked()
	s.idleMu.Unlock()
	s.enqueueIdleCloses(expired)
}

func (s *Server) enqueueIdleCloses(fns []func()) {
	if len(fns) == 0 {
		return
	}
	s.closeMu.Lock()
	s.closeQueue = append(s.closeQueue, fns...)
	need := min(len(s.closeQueue), maxIdleCloseWorkers-s.closeWorkers)
	s.closeWorkers += need
	s.closeMu.Unlock()
	for range need {
		go s.runIdleCloseWorker()
	}
}

func (s *Server) runIdleCloseWorker() {
	for {
		s.closeMu.Lock()
		if len(s.closeQueue) == 0 {
			s.closeWorkers--
			s.closeMu.Unlock()
			return
		}
		fn := s.closeQueue[0]
		s.closeQueue[0] = nil
		s.closeQueue = s.closeQueue[1:]
		if len(s.closeQueue) == 0 && cap(s.closeQueue) > maxIdleCloseWorkers*2 {
			s.closeQueue = nil
		}
		s.closeMu.Unlock()
		fn()
	}
}

func (s *Server) registerConn(m *meteredConn, idle time.Duration, onIdle func()) *idleEntry {
	e := &idleEntry{conn: m, idle: idle, onIdle: onIdle}
	s.idleMu.Lock()
	s.ensureSweeperLocked()
	s.idleConns[e] = struct{}{}
	s.idleMu.Unlock()
	return e
}

func (s *Server) unregisterConn(e *idleEntry) {
	if e == nil {
		return
	}
	s.idleMu.Lock()
	delete(s.idleConns, e)
	s.maybeStopSweeperLocked()
	s.idleMu.Unlock()
}

func connectorPeer(ctx context.Context) error {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return status.Error(codes.Unauthenticated, "no peer")
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.VerifiedChains) == 0 || len(info.State.VerifiedChains[0]) == 0 {
		return status.Error(codes.Unauthenticated, "client certificate required")
	}
	if err := verifyConnector(info.State.VerifiedChains[0][0]); err != nil {
		return status.Error(codes.PermissionDenied, err.Error())
	}
	return nil
}

func (s *Server) Connect(cs grpc.BidiStreamingServer[relayv1.ConnectorMessage, relayv1.RelayMessage]) error {
	ctx := cs.Context()
	if err := connectorPeer(ctx); err != nil {
		return err
	}
	hello, err := recvConnectorHello(cs)
	if err != nil {
		return err
	}
	sess := &session{
		id: newStreamID(), replica: replicaLabel(hello.GetReplica()), maxStreams: int(hello.GetMaxStreams()),
		send: make(chan *relayv1.RelayMessage, sessionQueueDepth), done: make(chan struct{}),
	}
	if sess.maxStreams <= 0 {
		sess.maxStreams = s.cfg.Limits.DefaultMaxStreams
	}
	leaf := s.cfg.Certs.Leaf()
	if err := cs.Send(&relayv1.RelayMessage{Payload: &relayv1.RelayMessage_Hello{Hello: &relayv1.RelayHello{
		RelayName: s.cfg.Certs.Name(), CertificateExpiresAt: timestamppb.New(leaf.NotAfter), Version: s.cfg.Version,
	}}}); err != nil {
		return err
	}
	s.mu.Lock()
	s.sessions[sess] = struct{}{}
	s.mu.Unlock()
	s.metrics.sessions.WithLabelValues(sess.replica).Inc()
	log := s.cfg.Logger.With("session_id", sess.id, "replica", sess.replica)
	log.InfoContext(ctx, "connector session connected", "max_streams", sess.maxStreams)
	defer func() {
		s.mu.Lock()
		delete(s.sessions, sess)
		if s.renewing == sess {
			s.renewing = nil
		}
		s.mu.Unlock()
		close(sess.done)
		s.metrics.sessions.WithLabelValues(sess.replica).Dec()
		log.InfoContext(ctx, "connector session disconnected")
	}()
	s.maybeRenew()

	errc := make(chan error, 2)
	go func() {
		for {
			select {
			case m := <-sess.send:
				if err := cs.Send(m); err != nil {
					errc <- err
					return
				}
			case <-ctx.Done():
				errc <- ctx.Err()
				return
			}
		}
	}()
	go func() {
		for {
			m, err := cs.Recv()
			if err != nil {
				errc <- err
				return
			}
			switch p := m.GetPayload().(type) {
			case *relayv1.ConnectorMessage_Drain:
				s.mu.Lock()
				sess.draining = true
				s.mu.Unlock()
				log.InfoContext(ctx, "connector session draining")
			case *relayv1.ConnectorMessage_RenewResponse:
				s.handleRenewResponse(ctx, sess, p.RenewResponse)
			default:
				log.WarnContext(ctx, "unexpected connector message")
			}
		}
	}()
	err = <-errc
	if status.Code(err) == codes.Canceled || errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func recvConnectorHello(cs grpc.BidiStreamingServer[relayv1.ConnectorMessage, relayv1.RelayMessage]) (*relayv1.ConnectorHello, error) {
	type result struct {
		m   *relayv1.ConnectorMessage
		err error
	}
	ch := make(chan result, 1)
	go func() {
		m, err := cs.Recv()
		ch <- result{m, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, r.err
		}
		if r.m.GetHello() == nil {
			return nil, status.Error(codes.InvalidArgument, "first message must be ConnectorHello")
		}
		return r.m.GetHello(), nil
	case <-time.After(connectorHelloTimeout):
		return nil, status.Error(codes.DeadlineExceeded, "connector hello timeout")
	}
}

func replicaLabel(s string) string {
	if s == "" || len(s) > 63 {
		return "unknown"
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '.' && r != '_' {
			return "unknown"
		}
	}
	return s
}

func (s *Server) OpenData(ds grpc.BidiStreamingServer[tunnelv1.DataFrame, tunnelv1.DataFrame]) error {
	if err := connectorPeer(ds.Context()); err != nil {
		return err
	}
	first, err := ds.Recv()
	if err != nil {
		return err
	}
	s.mu.Lock()
	p, ok := s.pending[first.GetStreamId()]
	if ok {
		delete(s.pending, first.GetStreamId())
	}
	s.mu.Unlock()
	if !ok {
		return status.Error(codes.NotFound, "unknown stream")
	}
	if e := first.GetError(); e != "" {
		p.ready <- openResult{err: fmt.Errorf("connector rejected the stream: %s", e)}
		return nil
	}
	done := make(chan struct{})
	p.ready <- openResult{conn: stream.NewConn(first.GetStreamId(), ds, func() { close(done) }, nil)}
	select {
	case <-done:
	case <-ds.Context().Done():
	}
	return nil
}

func (s *Server) Serve(ctx context.Context, svc relayv1.Service, ln net.Listener) error {
	if serviceLabel(svc) == "unknown" {
		return fmt.Errorf("unknown service %v", svc)
	}
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	var wg sync.WaitGroup
	defer wg.Wait()
	var tempDelay time.Duration
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			tempDelay = min(max(2*tempDelay, 5*time.Millisecond), time.Second)
			s.cfg.Logger.WarnContext(ctx, "accept failed", "service", serviceLabel(svc), "error", err, "retry_in", tempDelay)
			select {
			case <-time.After(tempDelay):
				continue
			case <-ctx.Done():
				return nil
			}
		}
		tempDelay = 0
		wg.Go(func() { s.handle(ctx, svc, c) })
	}
}

func (s *Server) handle(ctx context.Context, svc relayv1.Service, c net.Conn) {
	defer func() { _ = c.Close() }()
	label := serviceLabel(svc)
	client := c.RemoteAddr().String()
	release, reason := s.adm.admit(remoteIP(c), s.cfg.Clock.Now())
	if reason != "" {
		s.reject(ctx, label, client, reason, nil)
		return
	}
	defer release()

	_ = c.SetReadDeadline(time.Now().Add(s.cfg.Limits.HelloTimeout))
	hello, rawBuf, err := readClientHelloPooled(c, s.cfg.Limits.MaxHelloBytes)
	if err == nil {
		err = hello.check(s.cfg.ServerName, svc != relayv1.Service_SERVICE_CREDENTIAL)
	}
	if err != nil {
		rawBuf.release()
		reason := resultBadHello
		if errors.Is(err, errSNIMismatch) {
			reason = resultSNIMismatch
		}
		s.reject(ctx, label, client, reason, err)
		return
	}
	_ = c.SetReadDeadline(time.Time{})

	start := time.Now()
	res, reason := s.open(ctx, svc, client)
	if reason != "" {
		rawBuf.release()
		s.reject(ctx, label, client, reason, res.err)
		return
	}
	s.metrics.openTime.Observe(time.Since(start).Seconds())
	s.metrics.conns.WithLabelValues(label, resultForwarded).Inc()
	s.forwardWithBuf(ctx, label, client, c, res, rawBuf.bytes(), rawBuf)
}

func (s *Server) open(ctx context.Context, svc relayv1.Service, client string) (openResult, string) {
	id := newStreamID()
	p := &pendingOpen{ready: make(chan openResult, 1)}
	s.mu.Lock()
	p.sess = s.pickLocked()
	if p.sess == nil {
		s.mu.Unlock()
		return openResult{}, resultNoConnector
	}
	p.sess.active++
	s.pending[id] = p
	s.mu.Unlock()

	ok := false
	defer func() {
		if !ok {
			s.mu.Lock()
			p.sess.active--
			s.mu.Unlock()
		}
	}()
	msg := &relayv1.RelayMessage{Payload: &relayv1.RelayMessage_Open{Open: &relayv1.Open{StreamId: id, Service: svc, ClientAddr: client}}}
	timer := time.NewTimer(s.cfg.Limits.OpenTimeout)
	defer timer.Stop()
	select {
	case p.sess.send <- msg:
	case <-p.sess.done:
		s.forget(id)
		return openResult{}, resultNoConnector
	case <-timer.C:
		s.forget(id)
		return openResult{}, resultOpenTimeout
	case <-ctx.Done():
		s.forget(id)
		return openResult{}, resultNoConnector
	}
	select {
	case r := <-p.ready:
		return s.claimed(r, p, &ok)
	case <-p.sess.done:
	case <-timer.C:
	case <-ctx.Done():
	}
	if !s.forget(id) {
		r := <-p.ready
		if ctx.Err() != nil {
			if r.conn != nil {
				forceCloseConn(r.conn)
			}
			return openResult{}, resultNoConnector
		}
		return s.claimed(r, p, &ok)
	}
	select {
	case <-p.sess.done:
		return openResult{}, resultNoConnector
	default:
	}
	if ctx.Err() != nil {
		return openResult{}, resultNoConnector
	}
	return openResult{}, resultOpenTimeout
}

func (s *Server) claimed(r openResult, p *pendingOpen, ok *bool) (openResult, string) {
	if r.err != nil {
		return r, resultRejectedByConnector
	}
	*ok = true
	var once sync.Once
	r.release = func() {
		once.Do(func() {
			s.mu.Lock()
			p.sess.active--
			s.mu.Unlock()
		})
	}
	return r, ""
}

func (s *Server) forget(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.pending[id]; ok {
		delete(s.pending, id)
		return true
	}
	return false
}

func (s *Server) pickLocked() *session {
	var best *session
	for sess := range s.sessions {
		if sess.draining || sess.active >= sess.maxStreams {
			continue
		}
		if best == nil || sess.active < best.active || (sess.active == best.active && sess.id < best.id) {
			best = sess
		}
	}
	return best
}

func (s *Server) forward(ctx context.Context, label, client string, c net.Conn, r openResult, raw []byte) {
	s.forwardWithBuf(ctx, label, client, c, r, raw, nil)
}

func (s *Server) forwardWithBuf(ctx context.Context, label, client string, c net.Conn, r openResult, raw []byte, rawBuf *helloBuf) {
	data := r.conn
	defer r.release()
	active := s.metrics.active.WithLabelValues(label)
	active.Inc()
	defer active.Dec()
	m := &meteredConn{
		Conn:      c,
		up:        s.metrics.bytes.WithLabelValues(label, "upstream"),
		down:      s.metrics.bytes.WithLabelValues(label, "downstream"),
		coarseNow: &s.coarseNow,
	}
	defer m.flush()
	start := time.Now()
	m.last.Store(start.UnixNano())
	closeBoth := func() { forceCloseConn(c); forceCloseConn(data) }
	if ctx.Err() != nil {
		rawBuf.release()
		closeBoth()
		return
	}
	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()
	entry := s.registerConn(m, s.cfg.Limits.IdleTimeout, closeBoth)
	defer func() { s.unregisterConn(entry) }()
	if ctx.Err() != nil {
		rawBuf.release()
		closeBoth()
		return
	}
	wire := raw
	if rawBuf != nil {
		wire = bytes.Clone(raw)
		rawBuf.release()
	}
	n, err := data.Write(wire)
	if n > 0 {
		m.addUp(int64(n))
	}
	if err != nil {
		closeBoth()
		return
	}
	stream.Pipe(m, data)
	s.unregisterConn(entry)
	entry = nil
	m.flush()
	s.cfg.Logger.DebugContext(ctx, "relay connection closed", "service", label, "client_addr", client,
		"bytes_up", m.totalUp(), "bytes_down", m.totalDown(), "duration", time.Since(start))
}

func (s *Server) reject(ctx context.Context, label, client, reason string, err error) {
	s.metrics.conns.WithLabelValues(label, reason).Inc()
	s.cfg.Logger.DebugContext(ctx, "relay connection rejected", "service", label, "client_addr", client, "reason", reason, "error", err)
	s.mu.Lock()
	s.rejects[label+"/"+reason]++
	s.mu.Unlock()
}

func (s *Server) flushRejects(ctx context.Context) {
	s.mu.Lock()
	if len(s.rejects) == 0 {
		s.mu.Unlock()
		return
	}
	counts := s.rejects
	s.rejects = map[string]int{}
	s.mu.Unlock()
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, counts[k]))
	}
	s.cfg.Logger.WarnContext(ctx, "relay connections rejected in the last minute", "counts", strings.Join(parts, ","))
}

func (s *Server) maybeRenew() {
	if !s.cfg.Certs.NeedsRenewal(s.cfg.Clock.Now()) {
		return
	}
	csr, err := s.cfg.Certs.CSR()
	if err != nil {
		s.cfg.Logger.Error("create renewal CSR", "error", err)
		return
	}
	s.mu.Lock()
	if s.renewing != nil {
		s.mu.Unlock()
		return
	}
	var sess *session
	for c := range s.sessions {
		if !c.draining && (sess == nil || c.id < sess.id) {
			sess = c
		}
	}
	if sess == nil {
		s.mu.Unlock()
		return
	}
	s.renewing = sess
	s.mu.Unlock()
	select {
	case sess.send <- &relayv1.RelayMessage{Payload: &relayv1.RelayMessage_RenewRequest{RenewRequest: &relayv1.RenewRequest{CsrDer: csr}}}:
		s.cfg.Logger.Info("relay certificate renewal requested", "session_id", sess.id, "expires_at", s.cfg.Certs.Leaf().NotAfter)
	default:
		s.mu.Lock()
		if s.renewing == sess {
			s.renewing = nil
		}
		s.mu.Unlock()
	}
}

func (s *Server) handleRenewResponse(ctx context.Context, sess *session, r *relayv1.RenewResponse) {
	s.mu.Lock()
	expected := s.renewing == sess
	if expected {
		s.renewing = nil
	}
	s.mu.Unlock()
	log := s.cfg.Logger.With("session_id", sess.id)
	if !expected {
		log.WarnContext(ctx, "unexpected renewal response ignored")
		return
	}
	if e := r.GetError(); e != "" {
		log.ErrorContext(ctx, "relay certificate renewal refused by the platform", "error", e)
		return
	}
	if err := s.cfg.Certs.Install(r.GetCertificateDer(), s.cfg.Clock.Now()); err != nil {
		log.ErrorContext(ctx, "install renewed relay certificate", "error", err)
		return
	}
	log.InfoContext(ctx, "relay certificate renewed", "expires_at", s.cfg.Certs.Leaf().NotAfter)
}

type meteredConn struct {
	net.Conn
	up, down    interface{ Add(float64) }
	coarseNow   *atomic.Int64
	flushedUp   atomic.Int64
	pendingUp   atomic.Int64
	flushedDown atomic.Int64
	pendingDown atomic.Int64
	last        atomic.Int64
}

func (m *meteredConn) touch() {
	var now int64
	if m.coarseNow != nil {
		now = m.coarseNow.Load()
	}
	if now == 0 {
		now = time.Now().UnixNano()
	}
	if m.last.Load() != now {
		m.last.Store(now)
	}
}

func (m *meteredConn) addUp(n int64) {
	if m.pendingUp.Add(n) >= meterFlushThreshold {
		m.flushUp()
	}
}

func (m *meteredConn) addDown(n int64) {
	if m.pendingDown.Add(n) >= meterFlushThreshold {
		m.flushDown()
	}
}

func (m *meteredConn) flushUp() {
	if d := m.pendingUp.Swap(0); d > 0 {
		m.flushedUp.Add(d)
		if m.up != nil {
			m.up.Add(float64(d))
		}
	}
}

func (m *meteredConn) flushDown() {
	if d := m.pendingDown.Swap(0); d > 0 {
		m.flushedDown.Add(d)
		if m.down != nil {
			m.down.Add(float64(d))
		}
	}
}

func (m *meteredConn) flush() {
	m.flushUp()
	m.flushDown()
}

func (m *meteredConn) totalUp() int64 {
	return m.flushedUp.Load() + m.pendingUp.Load()
}

func (m *meteredConn) totalDown() int64 {
	return m.flushedDown.Load() + m.pendingDown.Load()
}

func (m *meteredConn) Read(p []byte) (int, error) {
	n, err := m.Conn.Read(p)
	if n > 0 {
		m.addUp(int64(n))
		m.touch()
	}
	return n, err
}

func (m *meteredConn) Write(p []byte) (int, error) {
	n, err := m.Conn.Write(p)
	if n > 0 {
		m.addDown(int64(n))
		m.touch()
	}
	return n, err
}

func newStreamID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
