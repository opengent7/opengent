package tunnel

import (
	"context"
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
	reconcileSendTimeout     = 10 * time.Second
	reconnectFreshGuard      = 2 * time.Second
	resumeWatchPollInterval  = 2 * time.Second
	resumeClockJumpThreshold = 5 * time.Second
)

var errReconnectRequested = errors.New("tunnel reconnect requested")

func ServerOptions(tlsCfg *tls.Config) []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.Creds(credentials.NewTLS(tlsCfg)),
		grpc.MaxConcurrentStreams(1024),
		grpc.KeepaliveEnforcementPolicy(serverKeepalive),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: time.Minute, Timeout: 20 * time.Second}),
	}
}

// 按到达顺序串行调用（不含 OpenStream）；耗时操作须异步执行并经 Agent.Send 回报。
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
	Address     string
	ServerName  string
	CA          *x509.Certificate
	Certs       CertStore
	Node        func() *tunnelv1.NodeInfo
	NodeRefresh time.Duration
	Reconcile   func(ctx context.Context) *tunnelv1.ReconcileReport
	// 保护取快照到写控制流期间与操作结果上报互斥，防旧快照覆盖操作后的新状态。
	ReconcileGuard sync.Locker
	Heartbeat      func() *tunnelv1.Heartbeat
	// 测试专用：覆盖 HelloAck 整秒级心跳间隔与 OpenData 拒绝钩子，生产保持零值。
	heartbeatInterval time.Duration
	rejectOpenDataFn  func(ctx context.Context) error
	Handler           ControlHandler
	Dial              Dialer
	Backoff           Backoff
	Logger            *slog.Logger
	OnConnected       func()
	// 仅实例主动隧道开启：检测 VM 暂停恢复导致的挂钟前跳以主动重连，节点与 Operator 不启用防 NTP 校时断流。
	DetectClockJump bool
}

type Agent struct {
	cfg AgentConfig

	mu          sync.Mutex
	current     *agentSession
	client      tunnelv1.TunnelServiceClient
	connectedAt time.Time
	lastKickAt  time.Time
	kick        chan struct{}
}

// 会话结束关闭 done，使排队或等待结果的 Send 立即返回 ErrNotConnected。
type agentSession struct {
	send chan outbound
	done chan struct{}
}

// result 回传流写入结果，确保 Send 确认消息已交付连接而非仅入内存队列。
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

// Reconnect 主动打断重连退避等待或断开僵死会话以立即重连；2s 内新建的健康会话（按挂钟判定，使暂停超过 2s 后恢复的连接不会被误判为新建）与高频重复请求会被防抖忽略。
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

// 每次会话使用独立 TLS 连接，关闭时一并终止以旧证书认证的数据流。
func (a *Agent) connect(ctx context.Context, tlsCfg *tls.Config) (bool, error) {
	conn, err := grpc.NewClient(a.cfg.Address,
		grpc.WithTransportCredentials(credentials.NewTLS(tlsCfg)),
		grpc.WithKeepaliveParams(clientKeepalive))
	if err != nil {
		return false, fmt.Errorf("create tunnel client: %w", err)
	}
	defer func() { _ = conn.Close() }()
	client := tunnelv1.NewTunnelServiceClient(conn)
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
	// 防火墙健康状态须先于全量对账到达控制面，避免重连时按旧健康状态排队恢复。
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
			cancel() // The next control session must perform a new TLS handshake.
		}
	}()
	defer func() {
		cancel()
		<-renewDone // Never let an old session replace the next session's identity.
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
	const (
		maxConcurrentDataOpens    = 128
		maxConcurrentControlOpens = 32
		rejectWorkerCount         = 16
		rejectQueueDepth          = 512
		controlRejectQueueDepth   = 512
		controlStreamPort         = uint32(7444)
	)
	openSem := make(chan struct{}, maxConcurrentDataOpens)
	controlOpenSem := make(chan struct{}, maxConcurrentControlOpens)
	var (
		controlRejectCh chan *tunnelv1.OpenStream
		rejectCh        chan *tunnelv1.OpenStream
	)
	if supportsControlReject {
		// 新版控制面支持控制流快速拒绝帧：直接经既有控制流回报，不新建 OpenData 流、不受数据流控拥塞排队拖慢。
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
		// 兼容 N-1 控制面：退回受限 OpenData 错误帧。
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
				sem := openSem
				limit := maxConcurrentDataOpens
				if open.GetPort() == controlStreamPort {
					sem = controlOpenSem
					limit = maxConcurrentControlOpens
				}
				select {
				case sem <- struct{}{}:
					var releaseOnce sync.Once
					release := func() { releaseOnce.Do(func() { <-sem }) }
					go func(req *tunnelv1.OpenStream, rel func()) {
						defer rel()
						a.openData(ctx, sess, client, req, rel, supportsControlReject)
					}(open, release)
				default:
					a.cfg.Logger.WarnContext(ctx, "rejecting open stream request: open handshake concurrency limit reached",
						"stream_id", open.GetStreamId(), "port", open.GetPort(), "limit", limit)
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
				default: // 上一次枚举未完成时合并周期，避免积压。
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

// 周期全量对账，确保隧道不断时异常退出的容器也能走同一恢复路径。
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

// 数据流使用独立可取消 ctx，关闭或超时时取消以解除阻塞在流控上的发送。
// onHandshakeDone 在拨号及首帧交付完成后立即释放建连信号量，避免长连接（WS/预览）永久占满开流槽位；
// 同时通过可撤销计时器限制 OpenData 与首帧发送上限，防止 gRPC 流控拥塞时长期占用握手槽位。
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
		// 等待 Hub 读完错误帧并正常关闭流，避免立即 cancel() 发送 RST_STREAM 冲掉错误帧导致对端挂死至超时。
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

// 返回 true 表示证书已保存，调用方须以新身份重连。
func (a *Agent) renewLoop(ctx context.Context, client tunnelv1.TunnelServiceClient) bool {
	for {
		cur, err := a.cfg.Certs.Certificate()
		if err != nil || cur.Leaf == nil {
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
		timer.Reset(time.Minute)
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
	if err != nil || cur.Leaf == nil {
		return false
	}
	lifetime := cur.Leaf.NotAfter.Sub(cur.Leaf.NotBefore)
	if time.Until(cur.Leaf.NotAfter) > lifetime/3 {
		return false
	}
	key, csr, err := pki.NewKeyAndCSR(cur.Leaf.Subject.CommonName)
	if err != nil {
		return false
	}
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := client.RenewCertificate(rctx, &tunnelv1.RenewCertificateRequest{CsrDer: csr})
	if err != nil {
		a.cfg.Logger.WarnContext(ctx, "renew node certificate", "error", err)
		return false
	}
	leaf, err := x509.ParseCertificate(resp.GetCertificateDer())
	if err != nil {
		return false
	}
	if err := a.cfg.Certs.Replace(tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf}); err != nil {
		a.cfg.Logger.ErrorContext(ctx, "store renewed certificate", "error", err)
		return false
	}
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
