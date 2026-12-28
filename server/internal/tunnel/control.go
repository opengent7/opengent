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

type NodeControl interface {
	Send(ctx context.Context, nodeID string, msg *tunnelv1.ControlMessage) error
	OpenStream(ctx context.Context, nodeID, instanceID string, port uint32) (net.Conn, error)
}

var _ NodeControl = (*Hub)(nil)

const dialOpenTimeout = 15 * time.Second

type ControlServer struct {
	tunnelv1.UnimplementedNodeControlServiceServer
	Nodes  NodeControl
	Logger *slog.Logger
}

func (s *ControlServer) Register(gs *grpc.Server) { tunnelv1.RegisterNodeControlServiceServer(gs, s) }

var (
	ErrExplicitRejection = errors.New("control message explicitly rejected before delivery")
	ErrRouteUnavailable  = errors.New("cannot resolve tunnel route")
)

const (
	nodeOfflineTrailer      = "x-opengent-node-offline"
	routeUnavailableTrailer = "x-opengent-route-unavailable"
)

func IsOfflineBeforeSend(err error) bool {
	return errors.Is(err, ErrExplicitRejection) && errors.Is(err, ErrNodeOffline) &&
		!errors.Is(err, ErrRouteUnavailable) && !errors.Is(err, errInstanceSessionStale)
}

func routeUnavailable(cause error) error {
	return fmt.Errorf("%w: %w: %w: %w", ErrExplicitRejection, ErrNodeOffline, ErrRouteUnavailable, cause)
}

func (s *ControlServer) SendControlV2(ctx context.Context, req *tunnelv1.SendControlRequest) (*tunnelv1.SendControlResponse, error) {
	return s.sendControl(ctx, req, false)
}

func (s *ControlServer) SendControl(ctx context.Context, req *tunnelv1.SendControlRequest) (*tunnelv1.SendControlResponse, error) {
	return s.sendControl(ctx, req, false)
}

func (s *ControlServer) SendControlV3(ctx context.Context, req *tunnelv1.SendControlRequest) (*tunnelv1.SendControlResponse, error) {
	return s.sendControl(ctx, req, true)
}

func (s *ControlServer) sendControl(ctx context.Context, req *tunnelv1.SendControlRequest, protected bool) (*tunnelv1.SendControlResponse, error) {
	if err := platformPeer(ctx); err != nil {
		return nil, err
	}
	if req.GetNodeId() == "" || req.GetMessage() == nil {
		return nil, status.Error(codes.InvalidArgument, "node_id and message are required")
	}
	if req.GetMessage().GetOpenStream() != nil || req.GetMessage().GetHelloAck() != nil {
		return nil, status.Error(codes.InvalidArgument, "use Dial to open streams")
	}
	if ensure := req.GetMessage().GetEnsure(); protectedEnsure(ensure) && !protected {
		return nil, status.Error(codes.FailedPrecondition, ErrDataProtectionRequired.Error())
	}
	if err := s.Nodes.Send(markForwarded(ctx), req.GetNodeId(), req.GetMessage()); err != nil {
		if errors.Is(err, ErrNodeOffline) {
			if errors.Is(err, ErrExplicitRejection) {
				route := "1"
				if IsOfflineBeforeSend(err) {
					route = "0"
				}
				_ = grpc.SetTrailer(ctx, metadata.Pairs(nodeOfflineTrailer, "1", routeUnavailableTrailer, route))
			}
			return nil, status.Error(codes.Unavailable, ErrNodeOffline.Error())
		}
		if errors.Is(err, ErrDurableStopAckRequired) {
			return nil, status.Error(codes.FailedPrecondition, ErrDurableStopAckRequired.Error())
		}
		if errors.Is(err, ErrDataProtectionRequired) {
			return nil, status.Error(codes.FailedPrecondition, ErrDataProtectionRequired.Error())
		}
		if errors.Is(err, ErrNotPermitted) {
			return nil, status.Error(codes.PermissionDenied, err.Error())
		}
		return nil, status.FromContextError(err).Err()
	}
	return &tunnelv1.SendControlResponse{}, nil
}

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
	var conn net.Conn
	if target.GetMigrationPurpose() != tunnelv1.MigrationStreamPurpose_MIGRATION_STREAM_PURPOSE_UNSPECIFIED {
		opener, ok := s.Nodes.(MigrationStreamOpener)
		if !ok {
			cancel()
			return stream.Send(&tunnelv1.DataFrame{StreamId: newStreamID(), Error: "migration streams unsupported", ErrorCode: dialErrCodeDialFailed})
		}
		conn, err = opener.OpenMigrationStream(octx, target.GetNodeId(), target.GetInstanceId(), target.GetPort(), MigrationStreamTarget{
			Purpose:           target.GetMigrationPurpose(),
			MigrationID:       target.GetMigrationId(),
			MigrationFenceSeq: target.GetMigrationFenceSeq(),
			LeaseRole:         target.GetMigrationLeaseRole(),
			LeaseID:           target.GetLeaseId(),
			PlacementID:       target.GetPlacementId(),
		})
	} else {
		conn, err = s.Nodes.OpenStream(octx, target.GetNodeId(), target.GetInstanceId(), target.GetPort())
	}
	cancel()
	id := newStreamID()
	if err != nil {
		s.Logger.WarnContext(stream.Context(), "dial for control plane", "node_id", target.GetNodeId(),
			"instance_id", target.GetInstanceId(), "port", target.GetPort(), "error", err)
		msg, errCode := classifyDialErrorCode(err)
		return stream.Send(&tunnelv1.DataFrame{StreamId: id, Error: msg, ErrorCode: errCode})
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
	select {
	case <-served:
	case <-done:
	case <-stream.Context().Done():
	}
	return nil
}

type dialServerStream struct {
	grpc.BidiStreamingServer[tunnelv1.DialFrame, tunnelv1.DataFrame]
}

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

type ControlClient struct {
	conn   *grpc.ClientConn
	client tunnelv1.NodeControlServiceClient
}

func NewControlClient(address, serverName string, cert tls.Certificate, ca *pki.CA) (*ControlClient, error) {
	return newControlClientWithTLS(address, &tls.Config{
		MinVersion: tls.VersionTLS13, ServerName: serverName, RootCAs: ca.Pool(),
		Certificates: []tls.Certificate{cert},
	})
}

func NewDynamicControlClient(address, serverName string, cert *pki.DynamicCertificate, ca *pki.CA) (*ControlClient, error) {
	return newControlClientWithTLS(address, &tls.Config{
		MinVersion: tls.VersionTLS13, ServerName: serverName, RootCAs: ca.Pool(),
		GetClientCertificate: cert.GetClientCertificate,
	})
}

func newControlClientWithTLS(address string, tlsCfg *tls.Config) (*ControlClient, error) {
	conn, err := grpc.NewClient(address,
		grpc.WithTransportCredentials(credentials.NewTLS(tlsCfg)),
		grpc.WithKeepaliveParams(clientKeepalive),
		grpc.WithInitialWindowSize(tunnelInitialWindowSize),
		grpc.WithInitialConnWindowSize(tunnelInitialConnWindowSize))
	if err != nil {
		return nil, fmt.Errorf("create node control client: %w", err)
	}
	return &ControlClient{conn: conn, client: tunnelv1.NewNodeControlServiceClient(conn)}, nil
}

func (c *ControlClient) Close() error { return c.conn.Close() }

func (c *ControlClient) Send(ctx context.Context, nodeID string, msg *tunnelv1.ControlMessage) error {
	var trailer metadata.MD
	req := &tunnelv1.SendControlRequest{NodeId: nodeID, Message: msg}
	var err error
	requireV2 := msg.GetStop() != nil && msg.GetStop().GetRequireDurableStopAck()
	requireV3 := protectedEnsure(msg.GetEnsure())
	switch {
	case requireV3:
		_, err = c.client.SendControlV3(ctx, req, grpc.Trailer(&trailer))
	case requireV2:
		_, err = c.client.SendControlV2(ctx, req, grpc.Trailer(&trailer))
	default:
		_, err = c.client.SendControl(ctx, req, grpc.Trailer(&trailer))
	}
	if status.Code(err) == codes.Unavailable {
		offline := trailer.Get(nodeOfflineTrailer)
		if slices.Contains(offline, "route") {
			return routeUnavailable(err)
		}
		if !slices.Contains(offline, "1") {
			return fmt.Errorf("%w: %w", ErrNodeOffline, err)
		}
		if !slices.Equal(trailer.Get(routeUnavailableTrailer), []string{"0"}) {
			return routeUnavailable(err)
		}
		return fmt.Errorf("%w: %w: %w", ErrExplicitRejection, ErrNodeOffline, err)
	}
	if status.Code(err) == codes.FailedPrecondition || ((requireV2 || requireV3) && status.Code(err) == codes.Unimplemented) {
		if requireV3 {
			return fmt.Errorf("%w: %w: SendControlV3 is unavailable", ErrExplicitRejection, ErrDataProtectionRequired)
		}
		return fmt.Errorf("%w: %w: %w", ErrExplicitRejection, ErrDurableStopAckRequired, err)
	}
	if status.Code(err) == codes.PermissionDenied {
		return fmt.Errorf("%w: %w: %w", ErrExplicitRejection, ErrNotPermitted, err)
	}
	return err
}

func (c *ControlClient) OpenStream(ctx context.Context, nodeID, instanceID string, port uint32) (net.Conn, error) {
	return c.openDialTarget(ctx, &tunnelv1.DialTarget{
		NodeId: nodeID, InstanceId: instanceID, Port: port,
	})
}

func (c *ControlClient) OpenMigrationStream(ctx context.Context, nodeID, instanceID string, port uint32, target MigrationStreamTarget) (net.Conn, error) {
	if err := target.Validate(port); err != nil {
		return nil, err
	}
	return c.openDialTarget(ctx, &tunnelv1.DialTarget{
		NodeId:             nodeID,
		InstanceId:         instanceID,
		Port:               port,
		MigrationPurpose:   target.Purpose,
		MigrationId:        target.MigrationID,
		MigrationFenceSeq:  target.MigrationFenceSeq,
		MigrationLeaseRole: target.LeaseRole,
		LeaseId:            target.LeaseID,
		PlacementId:        target.PlacementID,
	})
}

func (c *ControlClient) openDialTarget(ctx context.Context, dt *tunnelv1.DialTarget) (net.Conn, error) {
	sctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stream, err := c.client.Dial(sctx)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("dial %s/%s: %w", dt.GetNodeId(), dt.GetInstanceId(), err)
	}
	type result struct {
		f   *tunnelv1.DataFrame
		err error
	}
	ch := make(chan result, 1)
	go func() {
		if err := stream.Send(&tunnelv1.DialFrame{Payload: &tunnelv1.DialFrame_Target{Target: dt}}); err != nil {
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
		return nil, fmt.Errorf("dial %s/%s: %w", dt.GetNodeId(), dt.GetInstanceId(), ctx.Err())
	}
	switch {
	case r.err != nil:
		cancel()
		return nil, fmt.Errorf("dial %s/%s: %w", dt.GetNodeId(), dt.GetInstanceId(), r.err)
	case r.f.GetError() != "":
		cancel()
		return nil, decodeDialFrameError(dt.GetNodeId(), dt.GetInstanceId(), r.f)
	}
	return tunnelstream.NewConn(r.f.GetStreamId(), dialClientStream{stream}, cancel, func() { _ = stream.CloseSend() }), nil
}

type dialClientStream struct {
	grpc.BidiStreamingClient[tunnelv1.DialFrame, tunnelv1.DataFrame]
}

func (d dialClientStream) Send(f *tunnelv1.DataFrame) error {
	return d.BidiStreamingClient.Send(&tunnelv1.DialFrame{Payload: &tunnelv1.DialFrame_Frame{Frame: f}})
}
