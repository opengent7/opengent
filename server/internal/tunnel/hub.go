// Package tunnel 实现节点隧道（需求文档 §7.5）：Tunnel Hub（平台侧）与 Agent（Node Agent / Operator 侧）。
//
// 协议见 server/proto/tunnel/v1/tunnel.proto。控制消息走 Connect 双向流；每条到实例端口的数据流
// 是独立的 OpenData 流，由 HTTP/2 在同一条 mTLS 连接上多路复用。节点身份只来自客户端证书。
package tunnel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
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

// ErrNodeOffline 表示节点当前没有连到本 Hub。
var ErrNodeOffline = errors.New("node is not connected")

// ErrNotPermitted 表示实例主动隧道请求了不属于本实例的操作（打开其他实例的数据流、下发生命周期指令等）。
var ErrNotPermitted = errors.New("not permitted on an instance tunnel")

// ErrNodeRemoved 表示节点已被移除。NodeHandler 返回它时 Hub 立即结束该节点的会话，节点之后的重连也会被拒绝。
var ErrNodeRemoved = errors.New("node has been removed")

// ErrDurableStopAckRequired 表示目标节点在线会话未声明支持 durable_stop_ack，Gateway 在投递前拒绝转发自动重启 Stop（D-126）。
var ErrDurableStopAckRequired = errors.New("node session does not advertise durable_stop_ack")

type sessionConnectedAtKey struct{}

// WithSessionConnectedAt 将当前节点隧道会话的连接时间戳绑定到上下文，供 NodeService 在处理 NodeInfo 时校验连接代次（D-126）。
func WithSessionConnectedAt(ctx context.Context, connectedAt time.Time) context.Context {
	if connectedAt.IsZero() {
		return ctx
	}
	return context.WithValue(ctx, sessionConnectedAtKey{}, connectedAt)
}

// SessionConnectedAt 读取上下文中绑定的当前节点隧道会话连接时间。
func SessionConnectedAt(ctx context.Context) (time.Time, bool) {
	t, ok := ctx.Value(sessionConnectedAtKey{}).(time.Time)
	return t, ok && !t.IsZero()
}

const (
	helloTimeout      = 10 * time.Second
	sendQueueDepth    = 64
	disconnectTimeout = 5 * time.Second
)

// NodeHandler 接收节点事件（控制面实现：更新节点状态、实例状态、操作结果等）。
type NodeHandler interface {
	// NodeConnected 在收到 Hello 后调用；返回错误则拒绝该连接（例如节点已被删除或证书已吊销）。connectedAt 是本次连接
	// 记录的连接时间，会话结束时原样传给 NodeDisconnected。
	NodeConnected(ctx context.Context, nodeID string, serial string, hello *tunnelv1.Hello) (connectedAt time.Time, err error)
	// NodeMessage 处理 Hello 之后的消息（心跳、实例状态、操作结果、对账）。返回 ErrNodeRemoved 时结束会话；
	// 其他错误只记录，不中断隧道（例如数据库短暂不可用）。
	NodeMessage(ctx context.Context, nodeID string, msg *tunnelv1.AgentMessage) error
	// NodeDisconnected 在控制通道结束时调用；connectedAt 是该会话的 NodeConnected 返回值，用来识别节点是否已经以新会话重连。
	NodeDisconnected(ctx context.Context, nodeID string, connectedAt time.Time)
}

// InstanceHandler 接收实例主动隧道的事件（需求文档 §8.8.3；M2 U3）。实例以"单实例虚拟节点"连入，会话键是实例 ID；
// Hub 已保证只有本实例的状态、心跳与拦截记录会送到这里。
type InstanceHandler interface {
	// InstanceConnected 校验实例仍存在且证书是最近一次签发的（返回错误则拒绝连接）。
	InstanceConnected(ctx context.Context, instanceID, serial string) error
	// InstanceMessage 处理心跳与状态；返回 ErrNodeRemoved 时结束会话（例如实例已删除）。
	InstanceMessage(ctx context.Context, instanceID string, msg *tunnelv1.AgentMessage) error
	// InstanceDisconnected 在实例控制通道结束时更新离线状态。
	InstanceDisconnected(ctx context.Context, instanceID string)
	// InstanceCertificateRenewed 在续期证书签发前调用：oldSerial 必须仍是实例的当前证书，成功后以 newSerial 取代。
	InstanceCertificateRenewed(ctx context.Context, instanceID, oldSerial, newSerial string) error
}

// InstanceEgress 在 Gateway 上执行实例主动隧道的出站（D-061；*egress.TunnelEgress 满足该接口）。
type InstanceEgress interface {
	// SetPolicy 保存控制面为实例生成的出站策略（Hub 截下发给实例会话的 EgressPolicy，不转发给实例）。
	SetPolicy(instanceID string, p *tunnelv1.EgressPolicy) error
	// Forget 在实例的会话结束时清除其策略。
	Forget(instanceID string)
	// Serve 处理实例发起的一条出站连接，直到连接结束。
	Serve(ctx context.Context, instanceID, mode string, port uint16, conn net.Conn)
}

// HubConfig 是 Hub 的配置。
type HubConfig struct {
	Logger  *slog.Logger
	Handler NodeHandler
	// Instances 处理实例主动隧道；为空时拒绝实例证书。
	Instances InstanceHandler
	// Egress 执行实例主动隧道的出站；为空时拒绝实例的出站流（出站策略照旧转发）。
	Egress InstanceEgress
	// CA 用于 RenewCertificate 签发新证书。
	CA      *pki.CA
	CertTTL time.Duration
	// HeartbeatInterval 通过 HelloAck 下发给节点，默认 15 秒（需求文档 §8.7）。
	HeartbeatInterval time.Duration
	// Owners 非空时记录隧道归属：节点连上本 Hub 后写入"节点 → Self"，会话期间定期续期，结束时只删除自己写入的
	// 记录（需求文档 §7.5；M2 H2）。其他 Gateway 副本据此把发给该节点的请求转发到本副本（见 Router）。
	Owners OwnerStore
	// Self 是本副本 NodeControlService 的地址（tunnel.control_advertise_addr）。
	Self string
	// OwnerTTL 是归属记录的有效期，默认 45 秒，每三分之一有效期续期一次；副本异常退出后最多这么久转发失败，
	// 节点重连到其他副本时立即覆盖。
	OwnerTTL time.Duration
}

// OwnerStore 是隧道归属表的存储（*cache.Redis 与 *cache.Memory 满足该接口）。
type OwnerStore interface {
	// Get 查询当前归属；不存在时返回 false。
	Get(ctx context.Context, key string) (string, bool, error)
	// Set 覆盖归属并设置有效期，使节点重连后可切换到新副本。
	Set(ctx context.Context, key, value string, ttl time.Duration) error
	// CompareAndExpire 仅在归属未变时续期，避免旧会话覆盖新会话。
	CompareAndExpire(ctx context.Context, key, value string, ttl time.Duration) (bool, error)
	// CompareAndDelete 仅删除仍属于指定副本的记录。
	CompareAndDelete(ctx context.Context, key, value string) (bool, error)
}

// ownerKey 是节点在归属表中的键。
func ownerKey(nodeID string) string { return "opengent:tunnel:owner:" + nodeID }

// ownerOpTimeout 限制一次归属表读写的时间。
const ownerOpTimeout = 3 * time.Second

// Hub 是 Tunnel Hub：维护节点的控制通道，并按需打开到实例端口的数据流。
type Hub struct {
	tunnelv1.UnimplementedTunnelServiceServer
	cfg HubConfig

	mu       sync.Mutex
	sessions map[string]*session
	pending  map[string]*pendingStream
}

type queuedControl struct {
	msg  *tunnelv1.ControlMessage
	done chan error
}

type session struct {
	nodeID string
	// instance 为真表示实例主动隧道：nodeID 是实例 ID，只能打开本实例的数据流、接收数据流与出站策略消息。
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

// NewHub 创建 Hub。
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
	return &Hub{cfg: cfg, sessions: map[string]*session{}, pending: map[string]*pendingStream{}}
}

// SetEgress 设置实例主动隧道的出站执行（在开始服务之前调用；等同于 HubConfig.Egress）。
func (h *Hub) SetEgress(e InstanceEgress) { h.cfg.Egress = e }

// Register 把 Hub 注册到 gRPC 服务器。服务器必须配置为要求并校验客户端证书（见 ServerTLSConfig）。
func (h *Hub) Register(s *grpc.Server) { tunnelv1.RegisterTunnelServiceServer(s, h) }

// Connected 返回节点是否连在本 Hub 上。
func (h *Hub) Connected(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.sessions[nodeID]
	return ok
}

// Send 向节点发送控制消息。节点不在线时返回 ErrNodeOffline。
func (h *Hub) Send(ctx context.Context, nodeID string, msg *tunnelv1.ControlMessage) error {
	h.mu.Lock()
	s, ok := h.sessions[nodeID]
	h.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %w", ErrExplicitRejection, ErrNodeOffline)
	}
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
		// 规则在 Gateway 上执行，实例不需要也不应看到规则（D-061）。
		return h.cfg.Egress.SetPolicy(nodeID, msg.GetEgressPolicy())
	}
	// select 在多个分支同时就绪时随机选择：会话已结束而发送队列仍有空位时，不先检查 done 就可能把消息写进无人读取的队列并返回 nil。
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
	// 受保护的自动重启 Stop 必须等待写流协程在最终写入边界完成 durable_stop_ack 复核与 stream.Send，
	// 防止入队后在流写入前会话能力降级导致静默丢弃却向上游回报 nil（D-126）。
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

// instanceControl 是可以下发给实例主动隧道的控制消息：生命周期由沙箱平台 API 完成，隧道只承载数据流与出站策略。
func instanceControl(msg *tunnelv1.ControlMessage) bool {
	return msg.GetOpenStream() != nil || msg.GetEgressPolicy() != nil
}

// OpenStream 请求节点打开到实例端口的数据流，返回可读写的连接。调用方负责 Close。实例主动隧道只能打开本实例的流。
func (h *Hub) OpenStream(ctx context.Context, nodeID, instanceID string, port uint32) (net.Conn, error) {
	h.mu.Lock()
	s, ok := h.sessions[nodeID]
	h.mu.Unlock()
	if ok && s.instance && instanceID != nodeID {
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
	err := h.Send(ctx, nodeID, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_OpenStream{
		OpenStream: &tunnelv1.OpenStream{StreamId: id, InstanceId: instanceID, Port: port},
	}})
	if err != nil {
		return nil, err
	}
	select {
	case r := <-p.ready:
		return r.conn, r.err
	case <-ctx.Done():
		return nil, fmt.Errorf("open stream to %s/%s: %w", nodeID, instanceID, ctx.Err())
	}
}

// Connect 实现控制通道。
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
		// 同一节点重连时旧连接可能尚未被检测到断开：以新连接为准。
		old.cancel()
	}
	h.sessions[nodeID] = s
	h.mu.Unlock()
	log.InfoContext(ctx, "node connected", "hostname", hello.GetNode().GetHostname(), "agent_version", hello.GetNode().GetAgentVersion())
	ownerDone := h.claim(ctx, nodeID, log)
	defer func() {
		close(s.done)
		// 写流循环已退出：排空队列中尚未触碰 stream.Send 的同步请求并明确回报离线拒绝，避免阻塞调用方。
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
		cancel() // 结束归属续期并删除本会话写入的记录（defer 按后进先出执行，这里不能等外层的 cancel）
		<-ownerDone
		if instance && h.cfg.Egress != nil && !h.Connected(nodeID) {
			h.cfg.Egress.Forget(nodeID)
		}
		if replaced {
			// 新会话已记录连接；此时记录断开会把仍在线的节点标为离线。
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
			if err := ev.message(msgCtx, nodeID, msg); errors.Is(err, ErrNodeRemoved) {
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
			// 被同一节点的新连接取代，或服务器关闭。
			return status.Error(codes.Aborted, "session replaced or closed")
		}
	}
}

// sessionEvents 是一种连接（节点或实例主动隧道）的事件处理。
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

// checkInstanceMessage 只允许实例主动隧道发送本实例的心跳、状态与出站拦截记录（证书只对本实例有效）。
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

// claim 写入并续期本会话的归属记录，ctx 结束（会话结束）后删除自己写入的记录；返回的通道在删除完成后关闭。
// 归属表不可用时只记录日志：连在本副本上的节点不受影响，只是其他副本暂时无法转发。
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
					return // 同一节点在本副本上的新会话已取代本会话，记录的值相同，不能删除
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
					// 记录已过期（例如归属表重启）或被节点在其他副本上的新会话覆盖。仍在本副本上时重新写入；被覆盖时
					// 本会话很快会被节点关闭，不抢回。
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

// Owner 返回持有节点隧道的副本地址（Self 或其他副本）；没有记录时 ok 为 false。
func (h *Hub) Owner(ctx context.Context, nodeID string) (string, bool, error) {
	if h.cfg.Owners == nil {
		return "", false, nil
	}
	octx, cancel := context.WithTimeout(ctx, ownerOpTimeout)
	defer cancel()
	return h.cfg.Owners.Get(octx, ownerKey(nodeID))
}

// OpenData 接收节点为 OpenStream 回连的数据流。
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
	// 只接受本节点被请求打开的数据流，防止节点冒领其他节点的流。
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
	// 中止 = 让处理函数返回：gRPC 随即结束服务端流，阻塞中的 Send / Recv 立即出错。
	done := make(chan struct{})
	conn := tunnelstream.NewConn(first.GetStreamId(), stream, func() { close(done) }, nil)
	// 交付必须与调用方接收同步：请求取消时，不能把连接留在无人接收的队列里。
	select {
	case p.ready <- openResult{conn: conn}:
	case <-p.done:
		return nil
	}
	// 服务端流在处理函数返回时结束，因此保持到调用方关闭连接或节点断开。
	select {
	case <-done:
	case <-stream.Context().Done():
	}
	return nil
}

// egressMetadata 是 Egress 流给出出站方式的元数据键。
const egressMetadata = "og-egress"

// Egress 接收实例主动隧道上实例发起的出站连接（D-061）：只接受实例证书，且该实例的控制通道连在本 Hub 上
// （策略随会话保存在本副本）。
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
	// A server stream's Send/Recv are canceled only after its RPC handler
	// returns. Canceling our child context alone cannot interrupt them, and
	// waiting for Serve here on cancellation would deadlock. Returning releases
	// those calls; cancel also closes Proxy's upstream connection so both copy
	// directions and the serving goroutine can finish.
	select {
	case <-served:
	case <-s.done:
	case <-ctx.Done():
	}
	return nil
}

// parseEgressMode 解析 connect 或 transparent:<端口>。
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

// RenewCertificate 用当前证书换取新证书；新证书身份与当前证书相同。
func (h *Hub) RenewCertificate(ctx context.Context, req *tunnelv1.RenewCertificateRequest) (*tunnelv1.RenewCertificateResponse, error) {
	nodeID, serial, instance, err := peerIdentity(ctx)
	if err != nil {
		return nil, err
	}
	if h.cfg.CA == nil {
		return nil, status.Error(codes.Unimplemented, "certificate renewal is not configured")
	}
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
		// 实例只接受最近一次签发的证书：先登记新序列号，失败（实例已删除或旧证书已被取代）时不交出新证书。
		if err := h.cfg.Instances.InstanceCertificateRenewed(ctx, nodeID, serial, cert.SerialNumber.Text(16)); err != nil {
			h.cfg.Logger.WarnContext(ctx, "instance certificate renewal rejected", "instance_id", nodeID, "error", err)
			return nil, status.Error(codes.PermissionDenied, "certificate renewal rejected")
		}
	}
	h.cfg.Logger.InfoContext(ctx, "node certificate renewed", "node_id", nodeID, "expires_at", cert.NotAfter)
	return &tunnelv1.RenewCertificateResponse{CertificateDer: cert.Raw, ExpiresAt: timestamppb.New(cert.NotAfter)}, nil
}

// peerIdentity 从已校验的客户端证书中取出节点 ID（实例主动隧道为实例 ID）与证书序列号。
func peerIdentity(ctx context.Context) (id, serial string, instance bool, err error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return "", "", false, status.Error(codes.Unauthenticated, "no peer")
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.VerifiedChains) == 0 || len(info.State.VerifiedChains[0]) == 0 {
		return "", "", false, status.Error(codes.Unauthenticated, "client certificate required")
	}
	leaf := info.State.VerifiedChains[0][0]
	serial = leaf.SerialNumber.Text(16)
	if id, err := pki.NodeIDFromCertificate(leaf); err == nil {
		return id, serial, false, nil
	}
	if id, err := pki.InstanceIDFromCertificate(leaf); err == nil {
		return id, serial, true, nil
	}
	return "", "", false, status.Error(codes.Unauthenticated, "not a node or instance certificate")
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
