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
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/opengent7/opengent/server/internal/cache"
	tunnelstream "github.com/opengent7/opengent/server/internal/tunnel/stream"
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
	t.Cleanup(tunnelstream.SetDrainGraceForTest(50 * time.Millisecond))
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
	cancel()
	select {
	case <-s.recvDone:
	case <-time.After(time.Second):
		t.Fatal("Dial receiver did not exit after RPC cancellation")
	}
}

func (p *platform) serveControl() string {
	return p.serveControlServer(&ControlServer{Nodes: p.hub, Logger: quiet})
}

func (p *platform) serveControlServer(server tunnelv1.NodeControlServiceServer) string {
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
	tunnelv1.RegisterNodeControlServiceServer(gs, server)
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

	if err := client.Send(ctx, e.NodeID, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{
		Stop: &tunnelv1.StopInstance{OperationId: "op_1", InstanceId: "ins_echo"},
	}}); err != nil {
		t.Fatal(err)
	}
	if got := waitFor(t, ctl, "stop"); got.GetStop().GetOperationId() != "op_1" {
		t.Fatalf("unexpected control message %v", got)
	}
	if err := client.Send(ctx, "nod_missing", &tunnelv1.ControlMessage{}); !errors.Is(err, ErrNodeOffline) {
		t.Fatalf("offline node: %v", err)
	}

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
	client, err := NewControlClient(addr, "localhost", e.Cert, p.ca)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = client.Send(ctx, e.NodeID, &tunnelv1.ControlMessage{})
	if status.Code(err) != codes.PermissionDenied || !errors.Is(err, ErrExplicitRejection) ||
		!errors.Is(err, ErrNotPermitted) || IsOfflineBeforeSend(err) {
		t.Fatalf("node certificate must be rejected, got %v", err)
	}
	if _, err := client.OpenStream(ctx, e.NodeID, "ins_echo", 7444); err == nil {
		t.Fatal("node certificate must not open streams")
	}
	noCert, err := NewControlClient(addr, "localhost", tls.Certificate{}, p.ca)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = noCert.Close() }()
	if err := noCert.Send(ctx, e.NodeID, &tunnelv1.ControlMessage{}); err == nil {
		t.Fatal("a client without a certificate must be rejected")
	}
}

func TestControlRouteFailurePreservesLegacyRejection(t *testing.T) {
	p := startPlatform(t)
	cert, err := p.ca.IssuePlatformClient("control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	failure := errors.New("internal route failure")
	for _, tc := range []struct {
		name    string
		owners  OwnerStore
		peerErr bool
		route   string
	}{
		{"offline", cache.NewMemory(), false, "0"},
		{"owner store failure", unavailableOwnerStore{Memory: cache.NewMemory(), err: failure}, false, "1"},
		{"peer creation failure", cache.NewMemory(), true, "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := p.startReplica(tc.owners)
			if tc.peerErr {
				if err := tc.owners.Set(ctx, ownerKey("ins_test"), "remote", time.Minute); err != nil {
					t.Fatal(err)
				}
				r.router.Peers = func(string) (NodeControl, error) { return nil, failure }
			}
			client, err := NewControlClient(r.ctlAddr, "localhost", cert, p.ca)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			req := &tunnelv1.SendControlRequest{NodeId: "ins_test", Message: &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_EgressPolicy{EgressPolicy: &tunnelv1.EgressPolicy{}},
			}}
			var trailer metadata.MD
			_, err = client.client.SendControl(ctx, req, grpc.Trailer(&trailer))
			if status.Code(err) != codes.Unavailable || !slices.Contains(trailer.Get("x-opengent-node-offline"), "1") {
				t.Errorf("N-1 client lost the pre-delivery rejection: %v", err)
			}
			if status.Convert(err).Message() != ErrNodeOffline.Error() {
				t.Error("the wire status exposed an internal routing error")
			}
			if got := trailer.Get("x-opengent-route-unavailable"); !slices.Equal(got, []string{tc.route}) {
				t.Errorf("route trailer = %q, want %q", got, tc.route)
			}
			allowCreate := false
			for _, msg := range []*tunnelv1.ControlMessage{
				req.Message,
				{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{RequireDurableStopAck: true}}},
				{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{AllowCreateData: &allowCreate}}},
			} {
				err = client.Send(ctx, req.NodeId, msg)
				if !errors.Is(err, ErrExplicitRejection) || !errors.Is(err, ErrNodeOffline) ||
					errors.Is(err, ErrRouteUnavailable) != (tc.route == "1") || IsOfflineBeforeSend(err) != (tc.route == "0") {
					t.Fatalf("current client classified %T rejection incorrectly: %v", msg.GetPayload(), err)
				}
			}
		})
	}
}

func TestControlClientLegacyOfflineTrailer(t *testing.T) {
	p := startPlatform(t)
	cert, err := p.ca.IssuePlatformClient("control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	owners := cache.NewMemory()
	replica := p.startReplica(owners)
	forwarder, err := NewControlClient(replica.ctlAddr, "localhost", cert, p.ca)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = forwarder.Close() })
	for _, tc := range []struct {
		name     string
		trailer  metadata.MD
		rejected bool
	}{
		{"N-1 rejection", metadata.Pairs(nodeOfflineTrailer, "1"), true},
		{"route rejection", metadata.Pairs(nodeOfflineTrailer, "route"), true},
		{"missing rejection", metadata.Pairs(routeUnavailableTrailer, "0"), false},
		{"contradictory route", metadata.Pairs(nodeOfflineTrailer, "1", routeUnavailableTrailer, "0", routeUnavailableTrailer, "1"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := p.serveControlServer(&legacyV1OnlyControlServer{unavailable: tc.trailer})
			client, err := NewControlClient(addr, "localhost", cert, p.ca)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if err := owners.Set(ctx, ownerKey("ins_test"), addr, time.Minute); err != nil {
				t.Fatal(err)
			}
			for _, c := range []*ControlClient{client, forwarder} {
				err := c.Send(ctx, "ins_test", &tunnelv1.ControlMessage{})
				if !errors.Is(err, ErrNodeOffline) || errors.Is(err, ErrExplicitRejection) != tc.rejected ||
					errors.Is(err, ErrRouteUnavailable) != tc.rejected || IsOfflineBeforeSend(err) {
					t.Fatalf("uncertain route misclassified (forwarded=%t): %v", c == forwarder, err)
				}
			}
		})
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

func TestControlClientSendExplicitRejectionVsTransportDrop(t *testing.T) {
	p := startPlatform(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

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
	if !errors.Is(errOffline, ErrNodeOffline) || !errors.Is(errOffline, ErrExplicitRejection) || !IsOfflineBeforeSend(errOffline) {
		t.Fatalf("explicit gateway offline rejection must wrap both ErrNodeOffline and ErrExplicitRejection, got %v", errOffline)
	}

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
	if errors.Is(errDrop, ErrExplicitRejection) || errors.Is(errDrop, ErrRouteUnavailable) || IsOfflineBeforeSend(errDrop) {
		t.Fatalf("transport drop after delivery MUST NOT be classified as ErrExplicitRejection: %v", errDrop)
	}
}

func TestControlSendEnforcesDurableStopAckOnLiveSession(t *testing.T) {
	p := startPlatform(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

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
	allowCreate := false
	protectedEnsure := &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: "op_data_guard.1", InstanceId: "ins_1", AllowCreateData: &allowCreate,
	}}}
	if err := client.Send(ctx, e.NodeID, protectedEnsure); !errors.Is(err, ErrDataProtectionRequired) {
		t.Fatalf("protected Ensure to a legacy node session = %v, want ErrDataProtectionRequired", err)
	}
	select {
	case m := <-received:
		t.Fatalf("legacy node session must not receive protected Ensure, got %+v", m)
	case <-time.After(80 * time.Millisecond):
	}

	acancel()
	<-done
	upgradedInfo := &tunnelv1.NodeInfo{
		Hostname: "upgraded-node", AgentVersion: "0.2.0", DurableStopAck: true,
		DataProtection: true, InPlaceIdentityRepair: true,
	}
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
	protectedEnsure = &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: "op_data_guard.2", InstanceId: "ins_1", AllowCreateData: &allowCreate,
	}}}
	if err := client.Send(ctx, e.NodeID, protectedEnsure); err != nil {
		t.Fatalf("protected Ensure over SendControlV3 to a capable session: %v", err)
	}
	select {
	case m := <-received:
		if m.GetEnsure().GetOperationId() != "op_data_guard.2" {
			t.Fatalf("unexpected protected Ensure: %+v", m)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("protected Ensure was not delivered over SendControlV3")
	}

	legacyHandler := &legacyV1OnlyControlServer{}
	legacyGWClient, err := NewControlClient(p.serveControlServer(legacyHandler), "localhost", cert, p.ca)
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

	if err := legacyGWClient.Send(ctx, e.NodeID, protectedEnsure); !errors.Is(err, ErrDataProtectionRequired) {
		t.Fatalf("protected Ensure to N-1 Gateway = %v, want strict ErrDataProtectionRequired", err)
	}
	if legacyHandler.v1Calls != 1 {
		t.Fatalf("N-1 Gateway must receive 0 v1 calls for protected Ensure, got v1Calls=%d", legacyHandler.v1Calls)
	}
}

type legacyV1OnlyControlServer struct {
	tunnelv1.UnimplementedNodeControlServiceServer
	v1Calls     int
	unavailable metadata.MD
}

func (s *legacyV1OnlyControlServer) SendControl(ctx context.Context, _ *tunnelv1.SendControlRequest) (*tunnelv1.SendControlResponse, error) {
	s.v1Calls++
	if s.unavailable != nil {
		_ = grpc.SetTrailer(ctx, s.unavailable)
		return nil, status.Error(codes.Unavailable, ErrNodeOffline.Error())
	}
	return &tunnelv1.SendControlResponse{}, nil
}

type handlerFunc func(context.Context, *tunnelv1.ControlMessage)

func (f handlerFunc) HandleControl(ctx context.Context, m *tunnelv1.ControlMessage) { f(ctx, m) }
