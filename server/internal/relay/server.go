// Package relay 实现公网中继 opengent-relay（D-080；方案见 docs/design/plan-e2b-public-relay.md）。
//
// 中继在公网主机上监听三个服务端口（注册、Tunnel Hub、凭据代换）与一个连接器端口。沙箱连到服务端口后，中继只读取
// ClientHello 做过滤（SNI、TLS 1.3、ALPN），从不终止 TLS；随后在连接器会话上下发 Open，连接器（Gateway 内，PR2）
// 回连一条 OpenData 流，中继把已读字节原样回放并双向复制。中继自己从不主动向外连接，也不持有平台的任何密钥。
package relay

import (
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
	// connectorHelloTimeout 是连接器建立控制流后发送 ConnectorHello 的上限。
	connectorHelloTimeout = 10 * time.Second
	// sessionQueueDepth 是每条会话待发送控制消息的队列长度。
	sessionQueueDepth = 256
	// renewCheckInterval 是检查中继证书是否需要续期的周期（每条新会话建立时也检查一次）。
	renewCheckInterval = time.Hour
	// rejectLogInterval 是拒绝原因聚合日志的周期。
	rejectLogInterval = time.Minute
)

// Limits 是中继的限额与超时（见 config.RelayLimits）。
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

// Config 是中继服务端的配置。
type Config struct {
	// ServerName 是期望的 SNI（平台的 tunnel.server_name）。
	ServerName string
	Certs      *CertStore
	AllowCIDRs []netip.Prefix
	Limits     Limits
	Logger     *slog.Logger
	Clock      clock.Clock
	Version    string
}

// Server 是中继：RelayService（给连接器）与三个服务端口上的转发。
type Server struct {
	relayv1.UnimplementedRelayServiceServer
	cfg     Config
	adm     *admission
	metrics *metrics

	mu       sync.Mutex
	sessions map[*session]struct{}
	pending  map[string]*pendingOpen
	// renewing 是正在等待 RenewResponse 的会话；同一时刻只有一个续期请求。
	renewing *session
	rejects  map[string]int
}

type session struct {
	id         string
	replica    string
	maxStreams int
	active     int  // 受 Server.mu 保护
	draining   bool // 受 Server.mu 保护
	send       chan *relayv1.RelayMessage
	done       chan struct{}
}

type pendingOpen struct {
	sess  *session
	ready chan openResult // 容量 1：OpenData 领取后发送结果不会阻塞
}

type openResult struct {
	conn *stream.Conn
	// release 在转发结束时把会话的活跃流计数减一（底层数据流由 conn.Close 有界结束）。
	release func()
	err     error
}

// NewServer 创建中继服务端。
func NewServer(cfg Config) *Server {
	if cfg.Clock == nil {
		cfg.Clock = clock.Real{}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	s := &Server{
		cfg:      cfg,
		adm:      newAdmission(cfg.AllowCIDRs, cfg.Limits.PerIPRate, cfg.Limits.PerIPBurst, cfg.Limits.PerIPConcurrent, cfg.Limits.MaxConcurrent),
		sessions: map[*session]struct{}{},
		pending:  map[string]*pendingOpen{},
		rejects:  map[string]int{},
	}
	s.metrics = newMetrics(func() float64 { return cfg.Certs.Leaf().NotAfter.Sub(cfg.Clock.Now()).Seconds() })
	return s
}

// GRPCServerOptions 返回连接器端口 gRPC 服务器的选项：mTLS（只接受连接器证书）与 keepalive（与节点隧道一致）。
func (s *Server) GRPCServerOptions() []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.Creds(credentials.NewTLS(ConnectorTLSConfig(s.cfg.Certs, s.cfg.Certs.ca))),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 20 * time.Second, PermitWithoutStream: true}),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: time.Minute, Timeout: 20 * time.Second}),
		// 与连接器的客户端窗口一致（流 1 MiB、连接 16 MiB），减轻 T3 交互与快照传输之间的队头阻塞。
		grpc.InitialWindowSize(1 << 20),
		grpc.InitialConnWindowSize(16 << 20),
	}
}

// Register 在 gRPC 服务器上注册 RelayService。
func (s *Server) Register(gs *grpc.Server) { relayv1.RegisterRelayServiceServer(gs, s) }

// Healthy 在至少有一条连接器会话时返回真（/healthz）。
func (s *Server) Healthy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions) > 0
}

// Run 执行周期任务（证书续期检查、来源表清理、拒绝原因聚合日志），直到 ctx 结束。
func (s *Server) Run(ctx context.Context) {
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

// --- 连接器侧：RelayService ---

// connectorPeer 再次确认对端是连接器（TLS 握手已校验，这里防止配置被改动后漏检）。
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

// Connect 是连接器的控制流：先收 ConnectorHello，回 RelayHello，之后下发 Open / RenewRequest，接收 Drain / RenewResponse。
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

// replicaLabel 把连接器声明的副本名限制为短的安全字符串（只用于日志与指标标签）。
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

// OpenData 接收连接器为 Open 回连的数据流。第一帧的 stream_id 必须是尚未领取的 Open；带 error 表示连接器拒绝。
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
	// 中止 = 让处理函数返回：gRPC 随即结束服务端流，阻塞中的 Send / Recv 立即出错。
	done := make(chan struct{})
	p.ready <- openResult{conn: stream.NewConn(first.GetStreamId(), ds, func() { close(done) }, nil)}
	// 服务端流在处理函数返回时结束，因此保持到转发结束或连接器断开。
	select {
	case <-done:
	case <-ds.Context().Done():
	}
	return nil
}

// --- 沙箱侧：三个服务端口 ---

// Serve 在 ln 上接受沙箱连接并转发到 svc，直到 ctx 结束或 ln 关闭。返回前关闭 ln，并等待本端口的连接全部结束。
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
			// 文件描述符耗尽等暂时性错误：短暂等待后继续，与 net/http 的做法一致。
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

// handle 处理一条沙箱连接：来源检查 → ClientHello 检查 → 选会话下发 Open → 等待 OpenData → 回放已读字节并双向复制。
// 任一步失败都直接关闭连接，不重试、不排队（实例侧本来就有重连退避）。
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
	hello, raw, err := readClientHello(c, s.cfg.Limits.MaxHelloBytes)
	if err == nil {
		err = hello.check(s.cfg.ServerName, svc != relayv1.Service_SERVICE_CREDENTIAL)
	}
	if err != nil {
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
		s.reject(ctx, label, client, reason, res.err)
		return
	}
	s.metrics.openTime.Observe(time.Since(start).Seconds())
	s.metrics.conns.WithLabelValues(label, resultForwarded).Inc()
	s.forward(ctx, label, client, c, res, raw)
}

// open 选一条会话下发 Open，并等待连接器回连。返回拒绝原因（空表示成功）。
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
		// OpenData 已领取，结果马上就到，不能丢下已建立的数据流。
		return s.claimed(<-p.ready, p, &ok)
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

// forget 删除尚未被领取的 Open；返回 false 表示 OpenData 已经领取。
func (s *Server) forget(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.pending[id]; ok {
		delete(s.pending, id)
		return true
	}
	return false
}

// pickLocked 在没有排空、未满的会话中选活跃流最少的一条（调用方持有 s.mu）。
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

// forward 先把检查阶段读到的字节原样写给上游，再双向复制，直到任一方向结束、空闲超时或中继退出。
func (s *Server) forward(ctx context.Context, label, client string, c net.Conn, r openResult, raw []byte) {
	data := r.conn
	defer r.release()
	active := s.metrics.active.WithLabelValues(label)
	active.Inc()
	defer active.Dec()
	m := &meteredConn{
		Conn: c, up: s.metrics.bytes.WithLabelValues(label, "upstream"), down: s.metrics.bytes.WithLabelValues(label, "downstream"),
	}
	m.touch()
	closeBoth := func() { _ = c.Close(); _ = data.Close() }
	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()
	if idle := s.cfg.Limits.IdleTimeout; idle > 0 {
		finished := make(chan struct{})
		defer close(finished)
		go m.watchIdle(idle, finished, closeBoth)
	}
	start := time.Now()
	if _, err := data.Write(raw); err != nil {
		closeBoth()
		return
	}
	m.up.Add(float64(len(raw)))
	stream.Pipe(m, data)
	s.cfg.Logger.DebugContext(ctx, "relay connection closed", "service", label, "client_addr", client,
		"bytes_up", m.nUp.Load()+int64(len(raw)), "bytes_down", m.nDown.Load(), "duration", time.Since(start))
}

// reject 记录拒绝：指标、逐连接 Debug 日志，并累计到每分钟一条的 Warn 汇总。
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

// --- 证书续期 ---

// maybeRenew 在证书剩余有效期不到三分之一、且没有进行中的续期时，选一条会话发送 RenewRequest。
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

// --- 辅助 ---

// meteredConn 统计沙箱连接的字节数（Read 是沙箱 → 平台，Write 是平台 → 沙箱），并记录最近一次活动时间。
type meteredConn struct {
	net.Conn
	up, down   interface{ Add(float64) }
	nUp, nDown atomic.Int64
	last       atomic.Int64
}

func (m *meteredConn) touch() { m.last.Store(time.Now().UnixNano()) }

// Read 将沙箱上行字节计入指标，并刷新双向空闲计时。
func (m *meteredConn) Read(p []byte) (int, error) {
	n, err := m.Conn.Read(p)
	if n > 0 {
		m.nUp.Add(int64(n))
		m.up.Add(float64(n))
		m.touch()
	}
	return n, err
}

// Write 仅统计实际写入沙箱的下行字节。
func (m *meteredConn) Write(p []byte) (int, error) {
	n, err := m.Conn.Write(p)
	if n > 0 {
		m.nDown.Add(int64(n))
		m.down.Add(float64(n))
		m.touch()
	}
	return n, err
}

// watchIdle 在两个方向都超过 idle 没有数据时调用 onIdle；finished 关闭时退出。
func (m *meteredConn) watchIdle(idle time.Duration, finished <-chan struct{}, onIdle func()) {
	t := time.NewTimer(idle)
	defer t.Stop()
	for {
		select {
		case <-finished:
			return
		case <-t.C:
			since := time.Since(time.Unix(0, m.last.Load()))
			if since >= idle {
				onIdle()
				return
			}
			t.Reset(idle - since)
		}
	}
}

func newStreamID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
