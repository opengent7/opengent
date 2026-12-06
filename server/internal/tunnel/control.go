package tunnel

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/opengent7/opengent/server/internal/pki"
	tunnelstream "github.com/opengent7/opengent/server/internal/tunnel/stream"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// NodeControl 是控制面向节点下发指令、访问实例端口所需的能力。同进程时由 Hub 直接满足，
// 跨进程时由 ControlClient 经 Gateway 的 NodeControlService 满足（D-021）。
type NodeControl interface {
	// Send 下发控制消息；节点离线时返回 ErrNodeOffline。
	Send(ctx context.Context, nodeID string, msg *tunnelv1.ControlMessage) error
	// OpenStream 打开到实例端口的数据流；ctx 只约束建立过程，连接由调用方 Close。
	OpenStream(ctx context.Context, nodeID, instanceID string, port uint32) (net.Conn, error)
}

var _ NodeControl = (*Hub)(nil)

// dialOpenTimeout 是 Gateway 为控制面打开数据流的等待上限。
const dialOpenTimeout = 15 * time.Second

// ControlServer 在 Gateway 中实现 NodeControlService：只接受平台组件证书，把请求交给 Nodes（本进程的 Hub，或多副本时
// 的 Router：节点不在本副本时转发到持有它的副本；其他副本转发来的请求只在本地处理）。
type ControlServer struct {
	tunnelv1.UnimplementedNodeControlServiceServer
	Nodes  NodeControl
	Logger *slog.Logger
}

// Register 把 ControlServer 注册到 gRPC 服务器（服务器须要求并校验客户端证书，见 ServerTLSConfig）。
func (s *ControlServer) Register(gs *grpc.Server) { tunnelv1.RegisterNodeControlServiceServer(gs, s) }

// ErrExplicitRejection 表示 Gateway / Hub 在向节点投递控制消息之前明确拒绝了该请求（例如确认无在线会话或权限不足），
// 未向目标节点发送该消息。gRPC 连接中断导致的通用 codes.Unavailable 绝不携带该哨兵（D-126）。
var ErrExplicitRejection = errors.New("control message explicitly rejected before delivery")

const nodeOfflineTrailer = "x-opengent-node-offline"

// SendControlV2 与 SendControl 语义一致，但用于携带版本化前置条件（如 StopInstance.require_durable_stop_ack）的请求：
// 未实现该 RPC 的 N-1 旧版 Gateway 会返回 gRPC Unimplemented，阻止将受保护自动重启 Stop 透传到旧节点（D-126）。
func (s *ControlServer) SendControlV2(ctx context.Context, req *tunnelv1.SendControlRequest) (*tunnelv1.SendControlResponse, error) {
	return s.SendControl(ctx, req)
}

// SendControl 转发控制消息。
func (s *ControlServer) SendControl(ctx context.Context, req *tunnelv1.SendControlRequest) (*tunnelv1.SendControlResponse, error) {
	if err := platformPeer(ctx); err != nil {
		return nil, err
	}
	if req.GetNodeId() == "" || req.GetMessage() == nil {
		return nil, status.Error(codes.InvalidArgument, "node_id and message are required")
	}
	if req.GetMessage().GetOpenStream() != nil || req.GetMessage().GetHelloAck() != nil {
		return nil, status.Error(codes.InvalidArgument, "use Dial to open streams")
	}
	if err := s.Nodes.Send(markForwarded(ctx), req.GetNodeId(), req.GetMessage()); err != nil {
		if errors.Is(err, ErrNodeOffline) {
			if errors.Is(err, ErrExplicitRejection) {
				_ = grpc.SetTrailer(ctx, metadata.Pairs(nodeOfflineTrailer, "1"))
			}
			return nil, status.Error(codes.Unavailable, ErrNodeOffline.Error())
		}
		if errors.Is(err, ErrDurableStopAckRequired) {
			return nil, status.Error(codes.FailedPrecondition, ErrDurableStopAckRequired.Error())
		}
		if errors.Is(err, ErrNotPermitted) {
			return nil, status.Error(codes.PermissionDenied, err.Error())
		}
		return nil, status.FromContextError(err).Err()
	}
	return &tunnelv1.SendControlResponse{}, nil
}

// Dial 打开到实例端口的数据流并在两端之间转发。
func (s *ControlServer) Dial(stream grpc.BidiStreamingServer[tunnelv1.DialFrame, tunnelv1.DataFrame]) error {
	if err := platformPeer(stream.Context()); err != nil {
		return err
	}
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	target := first.GetTarget()
	if target == nil || target.GetNodeId() == "" || target.GetInstanceId() == "" || target.GetPort() == 0 {
		return status.Error(codes.InvalidArgument, "first frame must carry the dial target")
	}
	octx, cancel := context.WithTimeout(markForwarded(stream.Context()), dialOpenTimeout)
	conn, err := s.Nodes.OpenStream(octx, target.GetNodeId(), target.GetInstanceId(), target.GetPort())
	cancel()
	id := newStreamID()
	if err != nil {
		s.Logger.WarnContext(stream.Context(), "dial for control plane", "node_id", target.GetNodeId(),
			"instance_id", target.GetInstanceId(), "port", target.GetPort(), "error", err)
		msg := "dial failed"
		if errors.Is(err, ErrNodeOffline) {
			msg = ErrNodeOffline.Error()
		}
		return stream.Send(&tunnelv1.DataFrame{StreamId: id, Error: msg})
	}
	if err := stream.Send(&tunnelv1.DataFrame{StreamId: id}); err != nil {
		_ = conn.Close()
		return err
	}
	done := make(chan struct{})
	data := tunnelstream.NewConn(id, dialServerStream{stream}, func() { close(done) }, nil)
	served := make(chan struct{})
	go func() {
		defer close(served)
		defer data.StopTimers()
		tunnelstream.Pipe(data, conn)
	}()
	// 服务端流只有在处理函数返回后才会取消。不能在这里等待 Pipe 收回
	// 阻塞于 Recv 的复制方向，否则它与处理函数互相等待。
	select {
	case <-served:
	case <-done:
	case <-stream.Context().Done():
	}
	return nil
}

// dialServerStream 把 Dial 的服务端流适配为 frameStream。
type dialServerStream struct {
	grpc.BidiStreamingServer[tunnelv1.DialFrame, tunnelv1.DataFrame]
}

// Recv 仅接受建连目标之后的数据帧，拒绝在数据流中重新指定目标。
func (d dialServerStream) Recv() (*tunnelv1.DataFrame, error) {
	m, err := d.BidiStreamingServer.Recv()
	if err != nil {
		return nil, err
	}
	if m.GetFrame() == nil {
		return nil, status.Error(codes.InvalidArgument, "expected a data frame")
	}
	return m.GetFrame(), nil
}

// platformPeer 要求对端是平台组件证书（节点证书即使由同一 CA 签发也被拒绝）。
func platformPeer(ctx context.Context) error {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return status.Error(codes.Unauthenticated, "no peer")
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.VerifiedChains) == 0 || len(info.State.VerifiedChains[0]) == 0 {
		return status.Error(codes.Unauthenticated, "client certificate required")
	}
	if _, err := pki.PlatformNameFromCertificate(info.State.VerifiedChains[0][0]); err != nil {
		return status.Error(codes.PermissionDenied, "platform component certificate required")
	}
	return nil
}

// ControlClient 是控制面访问 Gateway NodeControlService 的客户端，满足 NodeControl。
type ControlClient struct {
	conn   *grpc.ClientConn
	client tunnelv1.NodeControlServiceClient
}

// NewControlClient 创建客户端（连接按需建立）。cert 是控制面的平台组件证书，ca 用于校验 Gateway 的服务端证书。
func NewControlClient(address, serverName string, cert tls.Certificate, ca *pki.CA) (*ControlClient, error) {
	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS13, ServerName: serverName, RootCAs: ca.Pool(),
		Certificates: []tls.Certificate{cert},
	}
	conn, err := grpc.NewClient(address,
		grpc.WithTransportCredentials(credentials.NewTLS(tlsCfg)),
		grpc.WithKeepaliveParams(clientKeepalive))
	if err != nil {
		return nil, fmt.Errorf("create node control client: %w", err)
	}
	return &ControlClient{conn: conn, client: tunnelv1.NewNodeControlServiceClient(conn)}, nil
}

// Close 关闭到 Gateway 的连接。
func (c *ControlClient) Close() error { return c.conn.Close() }

// Send 经 Gateway 向节点发送控制消息；节点不在线时返回 ErrNodeOffline。
// 仅当 Gateway 通过 mTLS 响应 trailer 明确声明节点离线，或明确返回 PermissionDenied / FailedPrecondition / Unimplemented（SendControlV2）时
// 才附带 ErrExplicitRejection；传输层断开/Gateway 中途关闭导致的普通 codes.Unavailable 绝不标记为已确认未投递（D-126）。
func (c *ControlClient) Send(ctx context.Context, nodeID string, msg *tunnelv1.ControlMessage) error {
	var trailer metadata.MD
	req := &tunnelv1.SendControlRequest{NodeId: nodeID, Message: msg}
	var err error
	requireV2 := msg.GetStop() != nil && msg.GetStop().GetRequireDurableStopAck()
	if requireV2 {
		_, err = c.client.SendControlV2(ctx, req, grpc.Trailer(&trailer))
	} else {
		_, err = c.client.SendControl(ctx, req, grpc.Trailer(&trailer))
	}
	if status.Code(err) == codes.Unavailable {
		if slices.Contains(trailer.Get(nodeOfflineTrailer), "1") {
			return fmt.Errorf("%w: %w: %w", ErrExplicitRejection, ErrNodeOffline, err)
		}
		return fmt.Errorf("%w: %w", ErrNodeOffline, err)
	}
	if status.Code(err) == codes.FailedPrecondition || (requireV2 && status.Code(err) == codes.Unimplemented) {
		return fmt.Errorf("%w: %w: %w", ErrExplicitRejection, ErrDurableStopAckRequired, err)
	}
	if status.Code(err) == codes.PermissionDenied {
		return fmt.Errorf("%w: %w: %w", ErrExplicitRejection, ErrNotPermitted, err)
	}
	return err
}

// OpenStream 经 Gateway 打开到实例端口的数据流。
func (c *ControlClient) OpenStream(ctx context.Context, nodeID, instanceID string, port uint32) (net.Conn, error) {
	// 数据流的生命周期独立于 ctx（ctx 只约束建立过程），由连接的 Close 或超时结束。
	sctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stream, err := c.client.Dial(sctx)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("dial %s/%s: %w", nodeID, instanceID, err)
	}
	type result struct {
		f   *tunnelv1.DataFrame
		err error
	}
	ch := make(chan result, 1)
	go func() {
		if err := stream.Send(&tunnelv1.DialFrame{Payload: &tunnelv1.DialFrame_Target{Target: &tunnelv1.DialTarget{
			NodeId: nodeID, InstanceId: instanceID, Port: port,
		}}}); err != nil {
			ch <- result{err: err}
			return
		}
		f, err := stream.Recv()
		ch <- result{f, err}
	}()
	var r result
	select {
	case r = <-ch:
	case <-ctx.Done():
		cancel()
		return nil, fmt.Errorf("dial %s/%s: %w", nodeID, instanceID, ctx.Err())
	}
	switch {
	case r.err != nil:
		cancel()
		return nil, fmt.Errorf("dial %s/%s: %w", nodeID, instanceID, r.err)
	case r.f.GetError() == ErrNodeOffline.Error():
		cancel()
		return nil, ErrNodeOffline
	case r.f.GetError() != "":
		cancel()
		return nil, fmt.Errorf("dial %s/%s: %s", nodeID, instanceID, r.f.GetError())
	}
	return tunnelstream.NewConn(r.f.GetStreamId(), dialClientStream{stream}, cancel, func() { _ = stream.CloseSend() }), nil
}

// dialClientStream 把 Dial 的客户端流适配为 frameStream。
type dialClientStream struct {
	grpc.BidiStreamingClient[tunnelv1.DialFrame, tunnelv1.DataFrame]
}

// Send 为通用数据帧添加 NodeControl Dial 所需的协议封装。
func (d dialClientStream) Send(f *tunnelv1.DataFrame) error {
	return d.BidiStreamingClient.Send(&tunnelv1.DialFrame{Payload: &tunnelv1.DialFrame_Frame{Frame: f}})
}
