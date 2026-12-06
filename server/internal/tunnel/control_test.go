package tunnel

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/url"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type closingNodeControl struct {
	NodeControl
	conn net.Conn
}

func (n closingNodeControl) OpenStream(context.Context, string, string, uint32) (net.Conn, error) {
	return n.conn, nil
}

type waitingDialStream struct {
	grpc.ServerStream
	ctx      context.Context
	first    bool
	recvDone chan struct{}
}

func (s *waitingDialStream) Context() context.Context     { return s.ctx }
func (*waitingDialStream) Send(*tunnelv1.DataFrame) error { return nil }
func (s *waitingDialStream) Recv() (*tunnelv1.DialFrame, error) {
	if !s.first {
		s.first = true
		return &tunnelv1.DialFrame{Payload: &tunnelv1.DialFrame_Target{Target: &tunnelv1.DialTarget{
			NodeId: "nod_test", InstanceId: "ins_test", Port: 7443,
		}}}, nil
	}
	defer close(s.recvDone)
	<-s.ctx.Done()
	return nil, s.ctx.Err()
}

func TestControlDialReturnsAfterUpstreamCloses(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = peer.NewContext(ctx, &peer.Peer{AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{
		VerifiedChains: [][]*x509.Certificate{{{URIs: []*url.URL{{Scheme: "opengent", Host: "platform", Path: "/server"}}}}},
	}}})
	upstream, remote := net.Pipe()
	defer func() { _ = upstream.Close() }()
	_ = remote.Close()
	s := &waitingDialStream{ctx: ctx, recvDone: make(chan struct{})}
	server := &ControlServer{Nodes: closingNodeControl{conn: upstream}, Logger: quiet}
	done := make(chan error, 1)
	go func() { done <- server.Dial(s) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Dial waited for gRPC Recv even though its handler must return to cancel Recv")
	}
	// 与 gRPC 一致：处理函数返回后取消服务端流，两个复制方向都必须退出。
	cancel()
	select {
	case <-s.recvDone:
	case <-time.After(time.Second):
		t.Fatal("Dial receiver did not exit after RPC cancellation")
	}
}

// serveControl 启动 NodeControlService（与 Gateway 中相同：要求平台 CA 签发的客户端证书）。
func (p *platform) serveControl() string {
	p.t.Helper()
	cert, err := p.ca.IssueServer([]string{"localhost"}, time.Hour)
	if err != nil {
		p.t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		p.t.Fatal(err)
	}
	gs := grpc.NewServer(ServerOptions(ServerTLSConfig(cert, p.ca))...)
	(&ControlServer{Nodes: p.hub, Logger: quiet}).Register(gs)
	go func() { _ = gs.Serve(lis) }()
	p.t.Cleanup(gs.Stop)
	return lis.Addr().String()
}

func echoListener(t *testing.T) string {
	t.Helper()
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = echo.Close() })
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(c, c); _ = c.Close() }()
		}
	}()
	return echo.Addr().String()
}

func TestControlClientThroughGateway(t *testing.T) {
	p := startPlatform(t)
	e, err := p.enroll("good-token")
	if err != nil {
		t.Fatal(err)
	}
	echo := echoListener(t)
	dial := func(ctx context.Context, instanceID string, port uint32) (net.Conn, error) {
		if instanceID != "ins_echo" || port != 7444 {
			return nil, errors.New("no such instance")
		}
		var d net.Dialer
		return d.DialContext(ctx, "tcp", echo)
	}
	_, ctl, _ := p.startAgent(e, dial, nil)
	waitFor(t, p.rec.connected, "connect")
	addr := p.serveControl()

	cert, err := p.ca.IssuePlatformClient("control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewControlClient(addr, "localhost", cert, p.ca)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// 控制消息经 Gateway 到达节点。
	if err := client.Send(ctx, e.NodeID, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{
		Stop: &tunnelv1.StopInstance{OperationId: "op_1", InstanceId: "ins_echo"},
	}}); err != nil {
		t.Fatal(err)
	}
	if got := waitFor(t, ctl, "stop"); got.GetStop().GetOperationId() != "op_1" {
		t.Fatalf("unexpected control message %v", got)
	}
	// 节点不在线。
	if err := client.Send(ctx, "nod_missing", &tunnelv1.ControlMessage{}); !errors.Is(err, ErrNodeOffline) {
		t.Fatalf("offline node: %v", err)
	}

	// 数据流：1 MiB 往返。
	conn, err := client.OpenStream(ctx, e.NodeID, "ins_echo", 7444)
	if err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 1<<20)
	_, _ = rand.Read(payload)
	go func() { _, _ = conn.Write(payload) }()
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("echoed payload differs")
	}
	_ = conn.Close()

	if _, err := client.OpenStream(ctx, e.NodeID, "ins_missing", 7444); err == nil {
		t.Fatal("dial failure on the node must fail OpenStream")
	}
	if _, err := client.OpenStream(ctx, "nod_missing", "ins_echo", 7444); !errors.Is(err, ErrNodeOffline) {
		t.Fatalf("offline node: %v", err)
	}
}

func TestControlServiceRejectsNodeCertificates(t *testing.T) {
	p := startPlatform(t)
	e, err := p.enroll("good-token")
	if err != nil {
		t.Fatal(err)
	}
	addr := p.serveControl()
	// 节点证书由同一 CA 签发，但不是平台组件证书。
	client, err := NewControlClient(addr, "localhost", e.Cert, p.ca)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = client.Send(ctx, e.NodeID, &tunnelv1.ControlMessage{})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("node certificate must be rejected, got %v", err)
	}
	if _, err := client.OpenStream(ctx, e.NodeID, "ins_echo", 7444); err == nil {
		t.Fatal("node certificate must not open streams")
	}
	// 没有客户端证书时 TLS 握手失败。
	noCert, err := NewControlClient(addr, "localhost", tls.Certificate{}, p.ca)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = noCert.Close() }()
	if err := noCert.Send(ctx, e.NodeID, &tunnelv1.ControlMessage{}); err == nil {
		t.Fatal("a client without a certificate must be rejected")
	}
}

type dropAfterSendNodes struct {
	delivered chan struct{}
	drop      func()
}

func (d *dropAfterSendNodes) Send(_ context.Context, _ string, _ *tunnelv1.ControlMessage) error {
	close(d.delivered)
	d.drop()
	return nil
}

func (*dropAfterSendNodes) OpenStream(context.Context, string, string, uint32) (net.Conn, error) {
	return nil, errors.New("unused")
}

// TestControlClientSendExplicitRejectionVsTransportDrop 验证 ControlClient.Send 严格区分：
//  1. Gateway 经 mTLS trailer 明确拒绝（节点离线）：同时满足 ErrNodeOffline 与 ErrExplicitRejection；
//  2. Gateway 已将消息投递给节点、在返回 RPC 回执前连接断开（普通 gRPC Unavailable）：仍满足 ErrNodeOffline，但绝不携带 ErrExplicitRejection（D-126）。
func TestControlClientSendExplicitRejectionVsTransportDrop(t *testing.T) {
	p := startPlatform(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 1) 明确离线拒绝（Gateway 通过 mTLS trailer 确认未投递）。
	addrOffline := p.serveControl()
	cert, err := p.ca.IssuePlatformClient("control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	offlineClient, err := NewControlClient(addrOffline, "localhost", cert, p.ca)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = offlineClient.Close() }()
	errOffline := offlineClient.Send(ctx, "nod_missing", &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{OperationId: "op_1.1", InstanceId: "ins_1"}},
	})
	if !errors.Is(errOffline, ErrNodeOffline) || !errors.Is(errOffline, ErrExplicitRejection) {
		t.Fatalf("explicit gateway offline rejection must wrap both ErrNodeOffline and ErrExplicitRejection, got %v", errOffline)
	}

	// 2) 投递完成后 Gateway 在发送回执前直接强制断开连接 -> 绝不可标记为 ErrExplicitRejection。
	srvCert, err := p.ca.IssueServer([]string{"localhost"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer(ServerOptions(ServerTLSConfig(srvCert, p.ca))...)
	delivered := make(chan struct{})
	(&ControlServer{
		Nodes: &dropAfterSendNodes{
			delivered: delivered,
			drop:      gs.Stop,
		},
		Logger: quiet,
	}).Register(gs)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)

	dropClient, err := NewControlClient(lis.Addr().String(), "localhost", cert, p.ca)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dropClient.Close() }()
	errDrop := dropClient.Send(ctx, "nod_delivered", &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{OperationId: "op_1.1", InstanceId: "ins_1"}},
	})
	select {
	case <-delivered:
	case <-time.After(3 * time.Second):
		t.Fatal("expected server to deliver Stop before dropping connection")
	}
	if errDrop == nil {
		t.Fatal("expected transport error when gateway drops connection before reply")
	}
	if errors.Is(errDrop, ErrExplicitRejection) {
		t.Fatalf("transport drop after delivery MUST NOT be classified as ErrExplicitRejection: %v", errDrop)
	}
}
