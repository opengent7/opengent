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

// ErrNotConnected 表示 Agent 当前没有控制通道。
var ErrNotConnected = errors.New("tunnel is not connected")

// keepalive 参数：连接静默 30 秒后探测，10 秒无响应即判定断开，比等待 TCP 超时快得多。
var (
	clientKeepalive = keepalive.ClientParameters{Time: 30 * time.Second, Timeout: 10 * time.Second, PermitWithoutStream: true}
	serverKeepalive = keepalive.EnforcementPolicy{MinTime: 20 * time.Second, PermitWithoutStream: true}
)

const reconcileSendTimeout = 10 * time.Second

// ServerOptions 返回 Tunnel Hub gRPC 服务器的选项（mTLS 与 keepalive 策略）。
func ServerOptions(tlsCfg *tls.Config) []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.Creds(credentials.NewTLS(tlsCfg)),
		grpc.KeepaliveEnforcementPolicy(serverKeepalive),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: time.Minute, Timeout: 20 * time.Second}),
	}
}

// ControlHandler 处理 Hub 下发的控制消息（OpenStream 由 Agent 自行处理，不经过这里）。
// 消息按到达顺序逐条调用；耗时操作（拉镜像等）应由实现方异步执行，再通过 Agent.Send 回报结果。
type ControlHandler interface {
	HandleControl(ctx context.Context, msg *tunnelv1.ControlMessage)
}

// Dialer 打开到实例端口的连接（Node Agent 中连接实例内 Runtime Agent 的转发端口）。
type Dialer func(ctx context.Context, instanceID string, port uint32) (net.Conn, error)

// CertStore 保存节点当前的客户端证书；证书轮换后由实现方持久化。
type CertStore interface {
	// Certificate 返回后续 TLS 握手使用的当前客户端证书。
	Certificate() (*tls.Certificate, error)
	// Replace 保存续期证书，成功后新会话必须使用该身份。
	Replace(cert tls.Certificate) error
}

// MemoryCertStore 是只在内存中保存证书的 CertStore。
type MemoryCertStore struct {
	mu   sync.Mutex
	cert tls.Certificate
}

// NewMemoryCertStore 创建 MemoryCertStore。
func NewMemoryCertStore(cert tls.Certificate) *MemoryCertStore { return &MemoryCertStore{cert: cert} }

// Certificate 返回当前证书。
func (m *MemoryCertStore) Certificate() (*tls.Certificate, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.cert
	return &c, nil
}

// Replace 替换当前证书。
func (m *MemoryCertStore) Replace(cert tls.Certificate) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cert = cert
	return nil
}

// DefaultNodeRefresh 是 Node Agent 与 Operator 重新读取节点能力的周期（ops-k8s-target：新建 RuntimeClass 后 1 分钟内上报）。
const DefaultNodeRefresh = time.Minute

// AgentConfig 是 Agent 的配置。
type AgentConfig struct {
	// Address 是 Tunnel Hub 的 host:port，ServerName 用于校验其证书。
	Address    string
	ServerName string
	// CA 是平台内部 CA（注册时下发），用于校验 Hub 证书。
	CA    *x509.Certificate
	Certs CertStore
	// Node 返回 Hello 中上报的节点信息，每次连接时调用。
	Node func() *tunnelv1.NodeInfo
	// NodeRefresh 大于 0 时，连接期间按该周期重新调用 Node，内容与上一次上报的不同时发送 NodeInfo 消息（沙箱运行时、
	// RuntimeClass 等能力在节点运行中变化后，控制面不必等到重连才知道）。0 表示只在连接时上报。
	NodeRefresh time.Duration
	// Reconcile 返回启动、重连及每个心跳周期上报的全量实例状态；为 nil 时不上报。
	Reconcile func(ctx context.Context) *tunnelv1.ReconcileReport
	// ReconcileGuard 在取得快照到写入控制流期间持有。Node Agent 用它与操作结果/状态的发送互斥，
	// 防止操作后的新状态先发送、随后又被更早取得的快照覆盖。
	ReconcileGuard sync.Locker
	// Heartbeat 返回心跳内容；为 nil 时发送空心跳。
	Heartbeat func() *tunnelv1.Heartbeat
	Handler   ControlHandler
	Dial      Dialer
	Backoff   Backoff
	Logger    *slog.Logger
	// OnConnected 在每次收到 HelloAck 后调用（可选，用于测试与指标）。
	OnConnected func()
}

// Agent 维护到 Tunnel Hub 的连接：断线后按指数退避重连。
type Agent struct {
	cfg AgentConfig

	mu      sync.Mutex
	current *agentSession
	client  tunnelv1.TunnelServiceClient
}

// agentSession 是一次控制通道。done 在会话结束时关闭，使排队中或等待写入结果的 Send 立即返回 ErrNotConnected。
type agentSession struct {
	send chan outbound
	done chan struct{}
}

// outbound 是待发送的消息；result 收到写入流的结果，Send 据此确认消息已交给连接，而不是只进了内存队列。
type outbound struct {
	msg    *tunnelv1.AgentMessage
	result chan error
}

// NewAgent 创建 Agent。
func NewAgent(cfg AgentConfig) *Agent {
	if cfg.Backoff.Initial <= 0 {
		cfg.Backoff = DefaultBackoff()
	}
	return &Agent{cfg: cfg}
}

// Send 经当前控制通道发送消息，并等待消息写入连接。未连接，或会话在写入前结束时返回 ErrNotConnected
// （消息未送达，调用方可重试或等待重连后的全量对账）；不会因会话结束而永久阻塞。
func (a *Agent) Send(ctx context.Context, msg *tunnelv1.AgentMessage) error {
	a.mu.Lock()
	s := a.current
	a.mu.Unlock()
	if s == nil {
		return ErrNotConnected
	}
	return sendOn(ctx, s, msg)
}

// sendOn 把消息交给指定的会话并等待写入结果。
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

// OpenEgress 经当前连接打开一条出站流（实例主动隧道，D-061）：mode 为 connect 或 transparent:<端口>。返回的连接
// 在 ctx 结束或 Close 时中止；控制通道未连接时返回 ErrNotConnected。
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

// Run 连接 Hub 并保持连接，直到 ctx 取消。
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
		if connected {
			bo.Reset()
		}
		wait := bo.Next()
		log.WarnContext(ctx, "tunnel disconnected, retrying", "error", err, "retry_in", wait)
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return nil
		}
	}
}

// connect gives each control session its own TLS connection. Closing it also
// terminates data streams that were authenticated with the previous certificate.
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

// session 运行一次控制通道，返回是否曾成功建立（收到 HelloAck）。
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
	if interval <= 0 {
		interval = 15 * time.Second
	}

	sess := &agentSession{send: make(chan outbound, sendQueueDepth), done: make(chan struct{})}
	a.mu.Lock()
	a.current = sess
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
	if a.cfg.NodeRefresh > 0 {
		go a.refreshNodeInfo(ctx, sess, node)
	}
	sendHeartbeat := func() error {
		hb := &tunnelv1.Heartbeat{}
		if a.cfg.Heartbeat != nil {
			hb = a.cfg.Heartbeat()
		}
		return stream.Send(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{Heartbeat: hb}})
	}
	// 防火墙健康状态必须先于全量实例状态到达控制面，避免重连时按旧健康状态排队恢复。
	if err := sendHeartbeat(); err != nil {
		return true, err
	}
	var reconcileNow chan struct{}
	if a.cfg.Reconcile != nil {
		reconcileNow = make(chan struct{}, 1)
		go a.reconcileLoop(ctx, reconcileNow)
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
	}()

	controlCh := make(chan *tunnelv1.ControlMessage, sendQueueDepth)
	go func() {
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
	recvErr := make(chan error, 1)
	go func() {
		for {
			msg, err := stream.Recv()
			if err != nil {
				recvErr <- err
				return
			}
			if open := msg.GetOpenStream(); open != nil {
				go a.openData(ctx, client, open)
				continue
			}
			select {
			case controlCh <- msg:
			case <-ctx.Done():
				return
			}
		}
	}()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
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
		case err := <-recvErr:
			return true, err
		case <-ctx.Done():
			return true, ctx.Err()
		}
	}
}

// reconcileLoop 在连接建立时及每个心跳周期上报全量实例状态。容器在隧道保持连接期间异常退出时，
// 控制面也能沿用重连时的同一对账与恢复路径，而不必等待 Node Agent 重启。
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

// openData 打开到实例端口的连接，并以 OpenData 流回连 Hub。数据流使用可取消的 context，
// 连接关闭或超时时取消它来中止流（解除阻塞在流控上的发送）。
func (a *Agent) openData(ctx context.Context, client tunnelv1.TunnelServiceClient, open *tunnelv1.OpenStream) {
	log := a.cfg.Logger.With("stream_id", open.GetStreamId(), "instance_id", open.GetInstanceId())
	dialCtx, cancelDial := context.WithTimeout(ctx, 10*time.Second)
	target, dialErr := a.cfg.Dial(dialCtx, open.GetInstanceId(), open.GetPort())
	cancelDial()
	sctx, cancel := context.WithCancel(ctx)
	stream, err := client.OpenData(sctx)
	if err != nil {
		cancel()
		log.WarnContext(ctx, "open data stream", "error", err)
		if target != nil {
			_ = target.Close()
		}
		return
	}
	first := &tunnelv1.DataFrame{StreamId: open.GetStreamId()}
	if dialErr != nil {
		first.Error = "dial instance failed"
		log.WarnContext(ctx, "dial instance", "port", open.GetPort(), "error", dialErr)
	}
	if err := stream.Send(first); err != nil || dialErr != nil {
		_ = stream.CloseSend()
		cancel()
		if target != nil {
			_ = target.Close()
		}
		return
	}
	tunnelstream.Pipe(tunnelstream.NewConn(open.GetStreamId(), stream, cancel, func() { _ = stream.CloseSend() }), target)
}

// renewLoop waits until renewal is due and retries transient failures while the
// session is alive. True means the caller must reconnect with the saved identity.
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

// renewIfNeeded stores a renewed certificate before asking the caller to reconnect.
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

// refreshNodeInfo 在会话期间按 NodeRefresh 周期重新读取节点信息，与上一次上报的不同时发送一次 NodeInfo；
// 发送失败时下一个周期重试。会话结束（ctx 取消）时退出。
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
