package tunnel

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/opengent7/opengent/server/internal/pki"
	tunnelstream "github.com/opengent7/opengent/server/internal/tunnel/stream"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

var ErrNodeOffline = errors.New("node is not connected")

var ErrNotPermitted = errors.New("not permitted on an instance tunnel")

// NodeHandler 返回后立即终止会话并拒绝后续重连。
var ErrNodeRemoved = errors.New("node has been removed")

var ErrDurableStopAckRequired = errors.New("node session does not advertise durable_stop_ack")

type sessionConnectedAtKey struct{}

// 绑定会话连接时间，供 NodeInfo 校验连接代次。
func WithSessionConnectedAt(ctx context.Context, connectedAt time.Time) context.Context {
	if connectedAt.IsZero() {
		return ctx
	}
	return context.WithValue(ctx, sessionConnectedAtKey{}, connectedAt)
}

func SessionConnectedAt(ctx context.Context) (time.Time, bool) {
	t, ok := ctx.Value(sessionConnectedAtKey{}).(time.Time)
	return t, ok && !t.IsZero()
}

const (
	helloTimeout      = 10 * time.Second
	sendQueueDepth    = 64
	disconnectTimeout = 5 * time.Second
)

type NodeHandler interface {
	// 返回错误则拒绝连接；connectedAt 在会话结束时原样回传 NodeDisconnected 识别重连。
	NodeConnected(ctx context.Context, nodeID string, serial string, hello *tunnelv1.Hello) (connectedAt time.Time, err error)
	// 仅返回 ErrNodeRemoved 时结束会话，其他错误（如 DB 暂不可用）只记录不断流。
	NodeMessage(ctx context.Context, nodeID string, msg *tunnelv1.AgentMessage) error
	NodeDisconnected(ctx context.Context, nodeID string, connectedAt time.Time)
}

// 实例以单实例虚拟节点（会话键为实例 ID）连入；Hub 保证仅投递本实例事件。
type InstanceHandler interface {
	InstanceConnected(ctx context.Context, instanceID, serial string) error
	InstanceMessage(ctx context.Context, instanceID string, msg *tunnelv1.AgentMessage) error
	InstanceDisconnected(ctx context.Context, instanceID string)
	// 签发前校验 oldSerial 仍为当前证书并以 newSerial 原子取代。
	InstanceCertificateRenewed(ctx context.Context, instanceID, oldSerial, newSerial string) error
}

type InstanceEgress interface {
	// Hub 拦截发往实例的 EgressPolicy 交由本方法，不转发给实例。
	SetPolicy(instanceID string, p *tunnelv1.EgressPolicy) error
	Forget(instanceID string)
	Serve(ctx context.Context, instanceID, mode string, port uint16, conn net.Conn)
}

type HubConfig struct {
	Logger            *slog.Logger
	Handler           NodeHandler
	Instances         InstanceHandler
	Egress            InstanceEgress
	CA                *pki.CA
	CertTTL           time.Duration
	HeartbeatInterval time.Duration
	Owners            OwnerStore
	Self              string
	OwnerTTL          time.Duration
}

type OwnerStore interface {
	Get(ctx context.Context, key string) (string, bool, error)
	Set(ctx context.Context, key, value string, ttl time.Duration) error
	CompareAndExpire(ctx context.Context, key, value string, ttl time.Duration) (bool, error)
	CompareAndDelete(ctx context.Context, key, value string) (bool, error)
}

func ownerKey(nodeID string) string { return "opengent:tunnel:owner:" + nodeID }

const (
	ownerOpTimeout       = 3 * time.Second
	hubMinRenewInterval  = time.Minute
	hubMaxRenewTrackSize = 4096
)

type Hub struct {
	tunnelv1.UnimplementedTunnelServiceServer
	cfg HubConfig

	mu       sync.Mutex
	sessions map[string]*session
	pending  map[string]*pendingStream

	renewMu   sync.Mutex
	lastRenew map[string]time.Time
}

type queuedControl struct {
	msg  *tunnelv1.ControlMessage
	done chan error
}

type session struct {
	nodeID         string
	instance       bool
	durableStopAck atomic.Bool
	send           chan queuedControl
	done           chan struct{}
	cancel         context.CancelFunc
}

type pendingStream struct {
	nodeID string
	ready  chan openResult
	done   chan struct{} // 建立请求结束后关闭；已交付的连接不受影响。
}

type openResult struct {
	conn net.Conn
	err  error
}

func NewHub(cfg HubConfig) *Hub {
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = 15 * time.Second
	}
	if cfg.CertTTL <= 0 {
		cfg.CertTTL = 30 * 24 * time.Hour
	}
	if cfg.OwnerTTL <= 0 {
		cfg.OwnerTTL = 45 * time.Second
	}
	return &Hub{
		cfg:       cfg,
		sessions:  map[string]*session{},
		pending:   map[string]*pendingStream{},
		lastRenew: map[string]time.Time{},
	}
}

// 须在开始服务前调用。
func (h *Hub) SetEgress(e InstanceEgress) { h.cfg.Egress = e }

func (h *Hub) Register(s *grpc.Server) { tunnelv1.RegisterTunnelServiceServer(s, h) }

func (h *Hub) Connected(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.sessions[nodeID]
	return ok
}

func (h *Hub) Send(ctx context.Context, nodeID string, msg *tunnelv1.ControlMessage) error {
	h.mu.Lock()
	s, ok := h.sessions[nodeID]
	h.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %w", ErrExplicitRejection, ErrNodeOffline)
	}
	return h.sendToSession(ctx, nodeID, s, msg)
}

func (h *Hub) sendToSession(ctx context.Context, nodeID string, s *session, msg *tunnelv1.ControlMessage) error {
	if s.instance && !instanceControl(msg) {
		return fmt.Errorf("%w: %w: %T", ErrExplicitRejection, ErrNotPermitted, msg.GetPayload())
	}
	requireSyncAck := false
	if stop := msg.GetStop(); stop != nil && stop.GetRequireDurableStopAck() {
		if !s.durableStopAck.Load() {
			return fmt.Errorf("%w: %w", ErrExplicitRejection, ErrDurableStopAckRequired)
		}
		requireSyncAck = true
	}
	if s.instance && msg.GetEgressPolicy() != nil && h.cfg.Egress != nil {
		// 规则在 Gateway 侧执行，实例不应看到策略内容。
		return h.cfg.Egress.SetPolicy(nodeID, msg.GetEgressPolicy())
	}
	// select 多分支就绪会随机选择：须先检查 done，防向已结束会话的未满队列写入并返回 nil。
	select {
	case <-s.done:
		return fmt.Errorf("%w: %w", ErrExplicitRejection, ErrNodeOffline)
	default:
	}
	q := queuedControl{msg: msg}
	if requireSyncAck {
		q.done = make(chan error, 1)
	}
	select {
	case s.send <- q:
	case <-s.done:
		return fmt.Errorf("%w: %w", ErrExplicitRejection, ErrNodeOffline)
	case <-ctx.Done():
		return ctx.Err()
	}
	if !requireSyncAck {
		return nil
	}
	// 受保护 Stop 须同步等写流协程在最终写入点复核 durable_stop_ack 并完成 Send，防入队后降级静默丢弃。
	select {
	case err := <-q.done:
		return err
	case <-s.done:
		select {
		case err := <-q.done:
			return err
		default:
			return fmt.Errorf("%w: %w", ErrExplicitRejection, ErrNodeOffline)
		}
	case <-ctx.Done():
		return ctx.Err()
	}
}

// 实例主动隧道仅承载数据流与出站策略，生命周期由沙箱平台 API 执行。
func instanceControl(msg *tunnelv1.ControlMessage) bool {
	return msg.GetOpenStream() != nil || msg.GetEgressPolicy() != nil
}

// 调用方负责关闭连接；实例主动隧道仅限打开本实例的流。
func (h *Hub) OpenStream(ctx context.Context, nodeID, instanceID string, port uint32) (net.Conn, error) {
	h.mu.Lock()
	s, ok := h.sessions[nodeID]
	h.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("%w: %w", ErrExplicitRejection, ErrNodeOffline)
	}
	if s.instance && instanceID != nodeID {
		return nil, fmt.Errorf("%w: instance tunnel %s cannot open a stream to %s", ErrNotPermitted, nodeID, instanceID)
	}
	id := newStreamID()
	p := &pendingStream{nodeID: nodeID, ready: make(chan openResult), done: make(chan struct{})}
	h.mu.Lock()
	h.pending[id] = p
	h.mu.Unlock()
	defer func() {
		close(p.done)
		h.mu.Lock()
		delete(h.pending, id)
		h.mu.Unlock()
	}()
	err := h.sendToSession(ctx, nodeID, s, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_OpenStream{
		OpenStream: &tunnelv1.OpenStream{StreamId: id, InstanceId: instanceID, Port: port},
	}})
	if err != nil {
		return nil, err
	}
	select {
	case r := <-p.ready:
		return r.conn, r.err
	case <-s.done:
		select {
		case r := <-p.ready:
			return r.conn, r.err
		default:
			return nil, fmt.Errorf("open stream to %s/%s: %w", nodeID, instanceID, ErrNodeOffline)
		}
	case <-ctx.Done():
		return nil, fmt.Errorf("open stream to %s/%s: %w", nodeID, instanceID, ctx.Err())
	}
}

func (h *Hub) Connect(stream grpc.BidiStreamingServer[tunnelv1.AgentMessage, tunnelv1.ControlMessage]) error {
	nodeID, serial, instance, err := peerIdentity(stream.Context())
	if err != nil {
		return err
	}
	log := h.cfg.Logger.With("node_id", nodeID)
	ev, err := h.events(instance)
	if err != nil {
		return err
	}

	hello, err := recvHello(stream)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	connectedAt, err := ev.connected(ctx, nodeID, serial, hello)
	if err != nil {
		log.WarnContext(ctx, "node rejected", "error", err)
		return status.Error(codes.PermissionDenied, "node is not allowed to connect")
	}

	s := &session{nodeID: nodeID, instance: instance, send: make(chan queuedControl, sendQueueDepth), done: make(chan struct{}), cancel: cancel}
	s.durableStopAck.Store(hello.GetNode().GetDurableStopAck())
	h.mu.Lock()
	if old, ok := h.sessions[nodeID]; ok {
		// 同节点重连时旧连接可能尚未察觉断开，以新连接为准。
		old.cancel()
	}
	h.sessions[nodeID] = s
	h.mu.Unlock()
	log.InfoContext(ctx, "node connected", "hostname", hello.GetNode().GetHostname(), "agent_version", hello.GetNode().GetAgentVersion())
	ownerDone := h.claim(ctx, nodeID, log)
	var (
		msgMu     sync.Mutex
		msgClosed bool
		msgWg     sync.WaitGroup
	)
	defer func() {
		close(s.done)
		// 写流循环退出后排空未触碰 Send 的同步请求并回报离线拒绝，防调用方永久阻塞。
		for {
			select {
			case pending := <-s.send:
				if pending.done != nil {
					pending.done <- fmt.Errorf("%w: %w", ErrExplicitRejection, ErrNodeOffline)
				}
			default:
				goto drained
			}
		}
	drained:
		h.mu.Lock()
		replaced := h.sessions[nodeID] != s
		if !replaced {
			delete(h.sessions, nodeID)
		}
		h.mu.Unlock()
		cancel() // defer LIFO：须先取消归属续期并删记录，不能等外层 cancel
		<-ownerDone
		// 与 recv 协程共享 msgMu 关闭准入，确保所有已准入的 ev.message 完成后再回调 disconnected，且绝不会与 Wait 竞态 Add。
		msgMu.Lock()
		msgClosed = true
		msgMu.Unlock()
		msgWg.Wait()
		if instance && h.cfg.Egress != nil && !h.Connected(nodeID) {
			h.cfg.Egress.Forget(nodeID)
		}
		if replaced {
			// 新会话已登记，此时记断开会把在线节点误标为离线。
			log.Info("node session replaced")
			return
		}
		disconnectCtx, disconnectCancel := context.WithTimeout(context.WithoutCancel(stream.Context()), disconnectTimeout)
		ev.disconnected(disconnectCtx, nodeID, connectedAt)
		disconnectCancel()
		log.Info("node disconnected")
	}()

	if err := stream.Send(&tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_HelloAck{HelloAck: &tunnelv1.HelloAck{
		NodeId: nodeID, HeartbeatIntervalSeconds: int32(min(h.cfg.HeartbeatInterval/time.Second, 3600)), //nolint:gosec // 已限制在 1 小时以内
		SupportsControlReject: true,
	}}}); err != nil {
		return err
	}

	msgCtx := WithSessionConnectedAt(ctx, connectedAt)
	recvErr := make(chan error, 1)
	go func() {
		for {
			msg, err := stream.Recv()
			if err != nil {
				recvErr <- err
				return
			}
			if instance {
				if err := checkInstanceMessage(nodeID, msg); err != nil {
					log.WarnContext(ctx, "closing instance tunnel that sent another instance's event", "error", err)
					recvErr <- status.Error(codes.PermissionDenied, err.Error())
					return
				}
			}
			if ni := msg.GetNodeInfo(); ni != nil {
				s.durableStopAck.Store(ni.GetDurableStopAck())
			}
			if rej := msg.GetOpenStreamRejected(); rej != nil {
				h.failPendingStream(nodeID, rej.GetStreamId(), rej.GetError())
				continue
			}
			msgMu.Lock()
			if msgClosed || ctx.Err() != nil {
				msgMu.Unlock()
				recvErr <- cmp.Or(ctx.Err(), io.EOF)
				return
			}
			msgWg.Add(1)
			msgMu.Unlock()
			err = ev.message(msgCtx, nodeID, msg)
			msgWg.Done()
			if errors.Is(err, ErrNodeRemoved) {
				recvErr <- status.Error(codes.PermissionDenied, "node has been removed")
				return
			} else if err != nil {
				log.WarnContext(ctx, "handle node message", "error", err)
			}
		}
	}()
	for {
		select {
		case q := <-s.send:
			if stop := q.msg.GetStop(); stop != nil && stop.GetRequireDurableStopAck() && !s.durableStopAck.Load() {
				log.WarnContext(ctx, "rejecting stop command requiring durable_stop_ack before stream write on downgraded session",
					"operation_id", stop.GetOperationId(), "instance_id", stop.GetInstanceId())
				if q.done != nil {
					q.done <- fmt.Errorf("%w: %w", ErrExplicitRejection, ErrDurableStopAckRequired)
				}
				continue
			}
			err := stream.Send(q.msg)
			if q.done != nil {
				q.done <- err
			}
			if err != nil {
				return err
			}
		case err := <-recvErr:
			if status.Code(err) == codes.PermissionDenied {
				log.InfoContext(ctx, "closing session of a removed node")
			}
			return ignoreClosed(err)
		case <-ctx.Done():
			return status.Error(codes.Aborted, "session replaced or closed")
		}
	}
}

type sessionEvents struct {
	connected    func(ctx context.Context, id, serial string, hello *tunnelv1.Hello) (time.Time, error)
	message      func(ctx context.Context, id string, msg *tunnelv1.AgentMessage) error
	disconnected func(ctx context.Context, id string, connectedAt time.Time)
}

func (h *Hub) events(instance bool) (sessionEvents, error) {
	if !instance {
		return sessionEvents{connected: h.cfg.Handler.NodeConnected, message: h.cfg.Handler.NodeMessage, disconnected: h.cfg.Handler.NodeDisconnected}, nil
	}
	if h.cfg.Instances == nil {
		return sessionEvents{}, status.Error(codes.PermissionDenied, "instance tunnels are not enabled")
	}
	in := h.cfg.Instances
	return sessionEvents{
		connected: func(ctx context.Context, id, serial string, _ *tunnelv1.Hello) (time.Time, error) {
			return time.Time{}, in.InstanceConnected(ctx, id, serial)
		},
		message:      in.InstanceMessage,
		disconnected: func(ctx context.Context, id string, _ time.Time) { in.InstanceDisconnected(ctx, id) },
	}, nil
}

// 仅允许实例主动隧道上报本实例的心跳、状态与出站拦截（证书仅限本实例）。
func checkInstanceMessage(instanceID string, msg *tunnelv1.AgentMessage) error {
	switch m := msg.GetPayload().(type) {
	case *tunnelv1.AgentMessage_Heartbeat:
		return nil
	case *tunnelv1.AgentMessage_Status:
		if m.Status.GetInstanceId() == instanceID {
			return nil
		}
		return fmt.Errorf("%w: status of %s", ErrNotPermitted, m.Status.GetInstanceId())
	case *tunnelv1.AgentMessage_EgressBlocks:
		for _, b := range m.EgressBlocks.GetBlocks() {
			if b.GetInstanceId() != instanceID {
				return fmt.Errorf("%w: egress block of %s", ErrNotPermitted, b.GetInstanceId())
			}
		}
		return nil
	case *tunnelv1.AgentMessage_OpenStreamRejected:
		// failPendingStream 会按 p.nodeID == nodeID 校验归属，实例只能拒绝自己的挂起流。
		return nil
	case *tunnelv1.AgentMessage_Reconcile:
		for _, st := range m.Reconcile.GetInstances() {
			if st.GetInstanceId() != instanceID {
				return fmt.Errorf("%w: reconcile entry of %s", ErrNotPermitted, st.GetInstanceId())
			}
		}
		return nil
	}
	return fmt.Errorf("%w: %T", ErrNotPermitted, msg.GetPayload())
}

// 维护并续期归属记录，ctx 结束后删除并关闭返回通道；归属表不可用仅记日志不影响本地节点。
func (h *Hub) claim(ctx context.Context, nodeID string, log *slog.Logger) <-chan struct{} {
	done := make(chan struct{})
	if h.cfg.Owners == nil || h.cfg.Self == "" {
		close(done)
		return done
	}
	key, ttl := ownerKey(nodeID), h.cfg.OwnerTTL
	set := func() {
		octx, cancel := context.WithTimeout(ctx, ownerOpTimeout)
		defer cancel()
		if err := h.cfg.Owners.Set(octx, key, h.cfg.Self, ttl); err != nil {
			log.WarnContext(ctx, "record tunnel owner", "error", err)
		}
	}
	set()
	go func() {
		defer close(done)
		t := time.NewTicker(ttl / 3)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				if h.Connected(nodeID) {
					return // 同节点本副本新会话已取代本会话，值相同不可删
				}
				dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ownerOpTimeout)
				if _, err := h.cfg.Owners.CompareAndDelete(dctx, key, h.cfg.Self); err != nil {
					log.Warn("release tunnel owner", "error", err)
				}
				cancel()
				return
			case <-t.C:
				octx, cancel := context.WithTimeout(ctx, ownerOpTimeout)
				ok, err := h.cfg.Owners.CompareAndExpire(octx, key, h.cfg.Self, ttl)
				switch {
				case err != nil:
					log.WarnContext(ctx, "renew tunnel owner", "error", err)
				case !ok:
					// 记录过期（如归属表重启）则重写；若已被他副本新会话覆盖则不抢回。
					if _, found, gerr := h.cfg.Owners.Get(octx, key); gerr == nil && !found {
						set()
					}
				}
				cancel()
			}
		}
	}()
	return done
}

func (h *Hub) Owner(ctx context.Context, nodeID string) (string, bool, error) {
	if h.cfg.Owners == nil {
		return "", false, nil
	}
	octx, cancel := context.WithTimeout(ctx, ownerOpTimeout)
	defer cancel()
	return h.cfg.Owners.Get(octx, ownerKey(nodeID))
}

func (h *Hub) failPendingStream(nodeID, streamID, errText string) {
	if streamID == "" {
		return
	}
	h.mu.Lock()
	p, ok := h.pending[streamID]
	if ok && p.nodeID == nodeID {
		delete(h.pending, streamID)
	}
	h.mu.Unlock()
	if !ok || p.nodeID != nodeID {
		return
	}
	if errText == "" {
		errText = "agent rejected open stream"
	}
	select {
	case p.ready <- openResult{err: fmt.Errorf("node %s could not open stream: %s", nodeID, errText)}:
	case <-p.done:
	}
}

func (h *Hub) OpenData(stream grpc.BidiStreamingServer[tunnelv1.DataFrame, tunnelv1.DataFrame]) error {
	nodeID, _, _, err := peerIdentity(stream.Context())
	if err != nil {
		return err
	}
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	h.mu.Lock()
	p, ok := h.pending[first.GetStreamId()]
	if ok && p.nodeID == nodeID {
		delete(h.pending, first.GetStreamId())
	}
	h.mu.Unlock()
	// 防止节点冒领其他节点的数据流。
	if !ok || p.nodeID != nodeID {
		return status.Error(codes.NotFound, "unknown stream")
	}
	if e := first.GetError(); e != "" {
		select {
		case p.ready <- openResult{err: fmt.Errorf("node %s could not open stream: %s", nodeID, e)}:
		case <-p.done:
		}
		return nil
	}
	// 让处理函数返回以结束 gRPC 服务端流，解除阻塞中的 Send/Recv。
	done := make(chan struct{})
	conn := tunnelstream.NewConn(first.GetStreamId(), stream, func() { close(done) }, nil)
	// 同步交付，避免请求取消后把连接遗留在无人接收的队列里。
	select {
	case p.ready <- openResult{conn: conn}:
	case <-p.done:
		return nil
	}
	select {
	case <-done:
	case <-stream.Context().Done():
	}
	return nil
}

const egressMetadata = "og-egress"

// 仅接受实例证书且要求该实例控制通道连在本 Hub（策略随会话保存在本副本）。
func (h *Hub) Egress(stream grpc.BidiStreamingServer[tunnelv1.DataFrame, tunnelv1.DataFrame]) error {
	id, _, instance, err := peerIdentity(stream.Context())
	if err != nil {
		return err
	}
	if !instance || h.cfg.Egress == nil {
		return status.Error(codes.PermissionDenied, "egress streams are only for instance tunnels")
	}
	h.mu.Lock()
	s, ok := h.sessions[id]
	h.mu.Unlock()
	if !ok || !s.instance {
		return status.Error(codes.FailedPrecondition, "the instance tunnel is not connected to this hub")
	}
	mode, port, err := parseEgressMode(metadataValue(stream.Context(), egressMetadata))
	if err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	conn := tunnelstream.NewConn("egress", stream, cancel, nil)
	served := make(chan struct{})
	go func() {
		defer close(served)
		defer conn.StopTimers()
		h.cfg.Egress.Serve(ctx, id, mode, port, conn)
	}()
	// gRPC 服务端流的 Send/Recv 仅在 RPC 处理函数返回后才取消，在此等待 Serve 会死锁；
	// 取消时直接返回释放流，并由 cancel 关掉 Proxy 上游连接使转发协程退出。
	select {
	case <-served:
	case <-s.done:
	case <-ctx.Done():
	}
	return nil
}

func parseEgressMode(v string) (string, uint16, error) {
	if v == "connect" {
		return v, 0, nil
	}
	if p, ok := strings.CutPrefix(v, "transparent:"); ok {
		n, err := strconv.ParseUint(p, 10, 16)
		if err == nil && n > 0 {
			return "transparent", uint16(n), nil
		}
	}
	return "", 0, fmt.Errorf("invalid egress mode %q", v)
}

func metadataValue(ctx context.Context, key string) string {
	md, _ := metadata.FromIncomingContext(ctx)
	if v := md.Get(key); len(v) > 0 {
		return v[0]
	}
	return ""
}

func (h *Hub) RenewCertificate(ctx context.Context, req *tunnelv1.RenewCertificateRequest) (*tunnelv1.RenewCertificateResponse, error) {
	nodeID, serial, instance, leaf, err := peerIdentityWithLeaf(ctx)
	if err != nil {
		return nil, err
	}
	if h.cfg.CA == nil {
		return nil, status.Error(codes.Unimplemented, "certificate renewal is not configured")
	}
	now := time.Now()
	minInterval := hubMinRenewInterval
	if leaf != nil {
		lifetime := leaf.NotAfter.Sub(leaf.NotBefore)
		if lifetime > 0 {
			if leaf.NotAfter.Sub(now) > lifetime/2 {
				return nil, status.Error(codes.FailedPrecondition, "certificate renewal is not due yet")
			}
			if scaled := lifetime / 4; scaled < minInterval {
				minInterval = scaled
			}
		}
	}
	h.renewMu.Lock()
	if h.lastRenew == nil {
		h.lastRenew = map[string]time.Time{}
	}
	if last, ok := h.lastRenew[nodeID]; ok && minInterval > 0 && now.Sub(last) < minInterval {
		h.renewMu.Unlock()
		return nil, status.Error(codes.ResourceExhausted, "certificate renewal requested too frequently")
	}
	if len(h.lastRenew) >= hubMaxRenewTrackSize {
		for k, ts := range h.lastRenew {
			if now.Sub(ts) >= hubMinRenewInterval {
				delete(h.lastRenew, k)
			}
		}
	}
	h.lastRenew[nodeID] = now
	h.renewMu.Unlock()

	sign := h.cfg.CA.SignNode
	if instance {
		if h.cfg.Instances == nil {
			return nil, status.Error(codes.PermissionDenied, "instance tunnels are not enabled")
		}
		sign = h.cfg.CA.SignInstance
	}
	cert, err := sign(req.GetCsrDer(), nodeID, h.cfg.CertTTL)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid CSR")
	}
	if instance {
		// 先登记新序列号再交出证书，失败（实例已删或旧证书已被取代）时不签发。
		if err := h.cfg.Instances.InstanceCertificateRenewed(ctx, nodeID, serial, cert.SerialNumber.Text(16)); err != nil {
			h.cfg.Logger.WarnContext(ctx, "instance certificate renewal rejected", "instance_id", nodeID, "error", err)
			return nil, status.Error(codes.PermissionDenied, "certificate renewal rejected")
		}
	}
	h.cfg.Logger.InfoContext(ctx, "node certificate renewed", "node_id", nodeID, "expires_at", cert.NotAfter)
	return &tunnelv1.RenewCertificateResponse{CertificateDer: cert.Raw, ExpiresAt: timestamppb.New(cert.NotAfter)}, nil
}

func peerIdentity(ctx context.Context) (id, serial string, instance bool, err error) {
	id, serial, instance, _, err = peerIdentityWithLeaf(ctx)
	return id, serial, instance, err
}

func peerIdentityWithLeaf(ctx context.Context) (id, serial string, instance bool, leaf *x509.Certificate, err error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return "", "", false, nil, status.Error(codes.Unauthenticated, "no peer")
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.VerifiedChains) == 0 || len(info.State.VerifiedChains[0]) == 0 {
		return "", "", false, nil, status.Error(codes.Unauthenticated, "client certificate required")
	}
	leaf = info.State.VerifiedChains[0][0]
	serial = leaf.SerialNumber.Text(16)
	if id, err := pki.NodeIDFromCertificate(leaf); err == nil {
		return id, serial, false, leaf, nil
	}
	if id, err := pki.InstanceIDFromCertificate(leaf); err == nil {
		return id, serial, true, leaf, nil
	}
	return "", "", false, nil, status.Error(codes.Unauthenticated, "not a node or instance certificate")
}

func recvHello(stream grpc.BidiStreamingServer[tunnelv1.AgentMessage, tunnelv1.ControlMessage]) (*tunnelv1.Hello, error) {
	type result struct {
		msg *tunnelv1.AgentMessage
		err error
	}
	ch := make(chan result, 1)
	go func() {
		m, err := stream.Recv()
		ch <- result{m, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, r.err
		}
		if r.msg.GetHello() == nil {
			return nil, status.Error(codes.InvalidArgument, "first message must be Hello")
		}
		return r.msg.GetHello(), nil
	case <-time.After(helloTimeout):
		return nil, status.Error(codes.DeadlineExceeded, "hello timeout")
	}
}

func ignoreClosed(err error) error {
	if status.Code(err) == codes.Canceled {
		return nil
	}
	return err
}

func newStreamID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
