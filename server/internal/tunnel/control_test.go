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

// TestControlSendEnforcesDurableStopAckOnLiveSession 覆盖 v32 P1-2：
// 当 StopInstance 携带 require_durable_stop_ack=true 且目标在线节点会话未声明 durable_stop_ack=true 时，
// Gateway / Hub 必须在写入流之前明确拒绝并返回 ErrExplicitRejection + ErrDurableStopAckRequired（FailedPrecondition），
// 绝不把 Stop 投递给降级旧节点；而普通 Stop（require_durable_stop_ack=false）与声明 durable_stop_ack=true 的节点会话均可正常投递。
func TestControlSendEnforcesDurableStopAckOnLiveSession(t *testing.T) {
	p := startPlatform(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 1) 连入未声明 DurableStopAck 的旧版节点会话。
	legacyInfo := &tunnelv1.NodeInfo{Hostname: "legacy-node", AgentVersion: "0.1.0-old", DurableStopAck: false}
	e, err := Enroll(ctx, p.enrollAddr, "localhost", p.fp, "good-token", legacyInfo)
	if err != nil {
		t.Fatalf("enroll legacy node: %v", err)
	}
	received := make(chan *tunnelv1.ControlMessage, 8)
	legacyAgent := NewAgent(AgentConfig{
		Address: p.hubAddr, ServerName: "localhost", CA: e.CA, Certs: NewMemoryCertStore(e.Cert),
		Node:      func() *tunnelv1.NodeInfo { return legacyInfo },
		Heartbeat: func() *tunnelv1.Heartbeat { return &tunnelv1.Heartbeat{} },
		Handler:   handlerFunc(func(_ context.Context, m *tunnelv1.ControlMessage) { received <- m }),
		Backoff:   Backoff{Initial: 20 * time.Millisecond, Max: 100 * time.Millisecond},
		Logger:    quiet,
	})
	actx, acancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { _ = legacyAgent.Run(actx); close(done) }()
	t.Cleanup(func() { acancel(); <-done })
	deadline := time.Now().Add(5 * time.Second)
	for !p.hub.Connected(e.NodeID) {
		if time.Now().After(deadline) {
			t.Fatal("legacy node did not connect to hub")
		}
		time.Sleep(10 * time.Millisecond)
	}

	ctrlAddr := p.serveControl()
	cert, err := p.ca.IssuePlatformClient("control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewControlClient(ctrlAddr, "localhost", cert, p.ca)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()

	// 自动重启 Stop（require_durable_stop_ack=true）必须被 Gateway 明确拒绝且 0 条消息到达节点。
	errReq := client.Send(ctx, e.NodeID, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
			OperationId: "op_auto.1", InstanceId: "ins_1", RequireDurableStopAck: true,
		}},
	})
	if !errors.Is(errReq, ErrExplicitRejection) || !errors.Is(errReq, ErrDurableStopAckRequired) {
		t.Fatalf("Send(require_durable_stop_ack=true) to legacy session = %v, want ErrExplicitRejection + ErrDurableStopAckRequired", errReq)
	}
	select {
	case m := <-received:
		t.Fatalf("downgraded legacy session must NOT receive rejected Stop, got %+v", m)
	case <-time.After(80 * time.Millisecond):
	}

	// 普通用户 Stop（require_durable_stop_ack=false）照常放行。
	if err := client.Send(ctx, e.NodeID, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
			OperationId: "op_user.1", InstanceId: "ins_1", RequireDurableStopAck: false,
		}},
	}); err != nil {
		t.Fatalf("ordinary user Stop to legacy session failed: %v", err)
	}
	select {
	case m := <-received:
		if m.GetStop().GetOperationId() != "op_user.1" {
			t.Fatalf("unexpected message delivered: %+v", m)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ordinary user Stop was not delivered to legacy session")
	}

	// 2) 节点升级并以 DurableStopAck=true 重连同一 NodeID：此时 require_durable_stop_ack=true 必须成功投递。
	acancel()
	<-done
	upgradedInfo := &tunnelv1.NodeInfo{Hostname: "upgraded-node", AgentVersion: "0.2.0", DurableStopAck: true}
	upgradedAgent := NewAgent(AgentConfig{
		Address: p.hubAddr, ServerName: "localhost", CA: e.CA, Certs: NewMemoryCertStore(e.Cert),
		Node:      func() *tunnelv1.NodeInfo { return upgradedInfo },
		Heartbeat: func() *tunnelv1.Heartbeat { return &tunnelv1.Heartbeat{} },
		Handler:   handlerFunc(func(_ context.Context, m *tunnelv1.ControlMessage) { received <- m }),
		Backoff:   Backoff{Initial: 20 * time.Millisecond, Max: 100 * time.Millisecond},
		Logger:    quiet,
	})
	uCtx, uCancel := context.WithCancel(ctx)
	uDone := make(chan struct{})
	go func() { _ = upgradedAgent.Run(uCtx); close(uDone) }()
	t.Cleanup(func() { uCancel(); <-uDone })
	deadline = time.Now().Add(5 * time.Second)
	for {
		err = client.Send(ctx, e.NodeID, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
				OperationId: "op_auto.2", InstanceId: "ins_1", RequireDurableStopAck: true,
			}},
		})
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Send(require_durable_stop_ack=true) to upgraded session failed: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	select {
	case m := <-received:
		if m.GetStop().GetOperationId() != "op_auto.2" {
			t.Fatalf("unexpected message delivered to upgraded session: %+v", m)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("auto Stop was not delivered to upgraded session")
	}

	// 3) v33 P1-1: 模拟未实现 SendControlV2 的 N-1 旧版 Gateway：
	//    - 携带 require_durable_stop_ack=true 的 Stop 走 SendControlV2 -> 旧 Gateway 返回 Unimplemented ->
	//      ControlClient 必须映射为 ErrExplicitRejection + ErrDurableStopAckRequired，且旧 Gateway 收到 0 条 Stop；
	//    - 普通 Stop（require_durable_stop_ack=false）走 SendControl 仍正常投递。
	legacyGWCert, err := p.ca.IssueServer([]string{"localhost"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	legacyGWLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	legacyGWSrv := grpc.NewServer(ServerOptions(ServerTLSConfig(legacyGWCert, p.ca))...)
	legacyHandler := &legacyV1OnlyControlServer{}
	tunnelv1.RegisterNodeControlServiceServer(legacyGWSrv, legacyHandler)
	go func() { _ = legacyGWSrv.Serve(legacyGWLis) }()
	t.Cleanup(legacyGWSrv.Stop)

	legacyGWClient, err := NewControlClient(legacyGWLis.Addr().String(), "localhost", cert, p.ca)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = legacyGWClient.Close() }()

	errLegacyGW := legacyGWClient.Send(ctx, e.NodeID, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
			OperationId: "op_auto_v2.1", InstanceId: "ins_1", RequireDurableStopAck: true,
		}},
	})
	if !errors.Is(errLegacyGW, ErrExplicitRejection) || !errors.Is(errLegacyGW, ErrDurableStopAckRequired) {
		t.Fatalf("Send(require_durable_stop_ack=true) to N-1 Gateway = %v, want ErrExplicitRejection + ErrDurableStopAckRequired", errLegacyGW)
	}
	if legacyHandler.v1Calls != 0 {
		t.Fatalf("N-1 Gateway must receive 0 v1 SendControl calls for require_durable_stop_ack=true, got %d", legacyHandler.v1Calls)
	}
	if err := legacyGWClient.Send(ctx, e.NodeID, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
			OperationId: "op_user_v1.1", InstanceId: "ins_1", RequireDurableStopAck: false,
		}},
	}); err != nil {
		t.Fatalf("ordinary user Stop to N-1 Gateway failed: %v", err)
	}
	if legacyHandler.v1Calls != 1 {
		t.Fatalf("ordinary user Stop must still use v1 SendControl on N-1 Gateway, got v1Calls=%d", legacyHandler.v1Calls)
	}
}

type legacyV1OnlyControlServer struct {
	tunnelv1.UnimplementedNodeControlServiceServer
	v1Calls int
}

func (s *legacyV1OnlyControlServer) SendControl(_ context.Context, _ *tunnelv1.SendControlRequest) (*tunnelv1.SendControlResponse, error) {
	s.v1Calls++
	return &tunnelv1.SendControlResponse{}, nil
}

type handlerFunc func(context.Context, *tunnelv1.ControlMessage)

func (f handlerFunc) HandleControl(ctx context.Context, m *tunnelv1.ControlMessage) { f(ctx, m) }
