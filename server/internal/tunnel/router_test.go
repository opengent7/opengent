package tunnel

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/opengent7/opengent/server/internal/cache"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type replica struct {
	hub     *Hub
	router  *Router
	hubAddr string
	ctlAddr string
	hubSrv  *grpc.Server
}

func (p *platform) startReplica(owners OwnerStore) *replica {
	p.t.Helper()
	listen := func() net.Listener {
		lis, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			p.t.Fatal(err)
		}
		return lis
	}
	hubLis, ctlLis := listen(), listen()
	r := &replica{hubAddr: hubLis.Addr().String(), ctlAddr: ctlLis.Addr().String()}
	r.hub = NewHub(HubConfig{
		Logger: quiet, Handler: p.rec, CA: p.ca, HeartbeatInterval: time.Second,
		Owners: owners, Self: r.ctlAddr, OwnerTTL: 150 * time.Millisecond,
	})
	cert, err := p.ca.IssueServer([]string{"localhost"}, time.Hour)
	if err != nil {
		p.t.Fatal(err)
	}
	client, err := p.ca.IssuePlatformClient("gateway", time.Hour)
	if err != nil {
		p.t.Fatal(err)
	}
	peers := &PeerClients{ServerName: "localhost", Cert: client, CA: p.ca}
	p.t.Cleanup(peers.Close)
	r.router = &Router{Hub: r.hub, Peers: peers.Get, Self: r.ctlAddr, Logger: quiet}
	r.hubSrv = grpc.NewServer(ServerOptions(ServerTLSConfig(cert, p.ca))...)
	r.hub.Register(r.hubSrv)
	ctlSrv := grpc.NewServer(ServerOptions(ServerTLSConfig(cert, p.ca))...)
	(&ControlServer{Nodes: r.router, Logger: quiet}).Register(ctlSrv)
	go func() { _ = r.hubSrv.Serve(hubLis) }()
	go func() { _ = ctlSrv.Serve(ctlLis) }()
	p.t.Cleanup(r.hubSrv.Stop)
	p.t.Cleanup(ctlSrv.Stop)
	return r
}

func (p *platform) runAgent(e *Enrollment, hubAddr string, dial Dialer) (controls, func()) {
	p.t.Helper()
	ctl := make(controls, 16)
	a := NewAgent(AgentConfig{
		Address: hubAddr, ServerName: "localhost", CA: e.CA, Certs: NewMemoryCertStore(e.Cert),
		Node:    func() *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{Hostname: "node-1"} },
		Handler: ctl, Dial: dial, Logger: quiet,
		Backoff: Backoff{Initial: 50 * time.Millisecond, Max: 300 * time.Millisecond},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = a.Run(ctx); close(done) }()
	stop := func() { cancel(); <-done }
	p.t.Cleanup(stop)
	return ctl, stop
}

func waitOwner(t *testing.T, owners OwnerStore, nodeID, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, ok, _ := owners.Get(context.Background(), ownerKey(nodeID))
		if (want == "" && !ok) || (ok && got == want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("owner of %s = %q (present %v), want %q", nodeID, got, ok, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRouterReachesNodesOnAnotherReplica(t *testing.T) {
	p := startPlatform(t)
	owners := cache.NewMemory()
	a, b := p.startReplica(owners), p.startReplica(owners)
	e, err := p.enroll("good-token")
	if err != nil {
		t.Fatal(err)
	}
	echo := echoListener(t)
	dial := func(ctx context.Context, _ string, _ uint32) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", echo)
	}
	ctl, stopAgent := p.runAgent(e, a.hubAddr, dial)
	waitFor(t, p.rec.connected, "connect to replica A")
	waitOwner(t, owners, e.NodeID, a.ctlAddr)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	stop := &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{OperationId: "op_b", InstanceId: "ins_1"}}}

	t.Run("a request arriving at the other replica is forwarded to the owner", func(t *testing.T) {
		if err := b.router.Send(ctx, e.NodeID, stop); err != nil {
			t.Fatal(err)
		}
		if got := waitFor(t, ctl, "forwarded control"); got.GetStop().GetOperationId() != "op_b" {
			t.Fatalf("got %v", got)
		}
		conn, err := b.router.OpenStream(ctx, e.NodeID, "ins_1", 7443)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		if _, err := conn.Write([]byte("ping")); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 4)
		if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "ping" {
			t.Fatalf("echo through the owner replica: %q %v", buf, err)
		}
	})

	t.Run("forwarded requests are never forwarded again", func(t *testing.T) {
		fwd := metadata.NewIncomingContext(ctx, metadata.Pairs(forwardedKey, "1"))
		if err := b.router.Send(markForwarded(fwd), e.NodeID, stop); !errors.Is(err, ErrNodeOffline) {
			t.Fatalf("forwarded request handled remotely: %v", err)
		}
		if err := b.router.Send(ctx, "nod_unknown", stop); !errors.Is(err, ErrNodeOffline) {
			t.Fatalf("unknown node: %v", err)
		}
	})

	t.Run("the record follows the node to another replica", func(t *testing.T) {
		stopAgent()
		waitFor(t, p.rec.gone, "disconnect from A")
		waitOwner(t, owners, e.NodeID, "")
		ctl2, _ := p.runAgent(e, b.hubAddr, dial)
		waitFor(t, p.rec.connected, "connect to replica B")
		waitOwner(t, owners, e.NodeID, b.ctlAddr)
		if err := a.router.Send(ctx, e.NodeID, stop); err != nil {
			t.Fatal(err)
		}
		if got := waitFor(t, ctl2, "control via A"); got.GetStop().GetOperationId() != "op_b" {
			t.Fatalf("got %v", got)
		}
	})

	t.Run("a stale replica does not erase the new owner's record", func(t *testing.T) {
		if ok, _ := owners.CompareAndDelete(ctx, ownerKey(e.NodeID), a.ctlAddr); ok {
			t.Fatal("A's value must not delete B's record")
		}
		waitOwner(t, owners, e.NodeID, b.ctlAddr)
	})
}

func TestOwnerRecordIsRenewedAndRestored(t *testing.T) {
	p := startPlatform(t)
	owners := cache.NewMemory()
	a := p.startReplica(owners)
	e, err := p.enroll("good-token")
	if err != nil {
		t.Fatal(err)
	}
	p.runAgent(e, a.hubAddr, nil)
	waitFor(t, p.rec.connected, "connect")
	waitOwner(t, owners, e.NodeID, a.ctlAddr)
	time.Sleep(220 * time.Millisecond)
	waitOwner(t, owners, e.NodeID, a.ctlAddr)
	if ok, _ := owners.CompareAndDelete(context.Background(), ownerKey(e.NodeID), a.ctlAddr); !ok {
		t.Fatal("delete record")
	}
	waitOwner(t, owners, e.NodeID, a.ctlAddr)
}

func TestPeerClientsDoNotEvictActiveStream(t *testing.T) {
	p := startPlatform(t)
	owners := cache.NewMemory()
	a := p.startReplica(owners)
	e, err := p.enroll("good-token")
	if err != nil {
		t.Fatal(err)
	}
	echo := echoListener(t)
	dial := func(ctx context.Context, _ string, _ uint32) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", echo)
	}
	p.runAgent(e, a.hubAddr, dial)
	waitFor(t, p.rec.connected, "connect to replica A")
	waitOwner(t, owners, e.NodeID, a.ctlAddr)

	clientCert, err := p.ca.IssuePlatformClient("gateway", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	peers := &PeerClients{ServerName: "localhost", Cert: clientCert, CA: p.ca, IdleTTL: 40 * time.Millisecond}
	t.Cleanup(peers.Close)

	peerA, err := peers.Get(a.ctlAddr)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, err := peerA.OpenStream(ctx, e.NodeID, "ins_1", 7443)
	if err != nil {
		t.Fatal(err)
	}

	// Wait past IdleTTL and trigger eviction sweep via a different peer address.
	time.Sleep(80 * time.Millisecond)
	if _, err := peers.Get("127.0.0.1:1"); err != nil {
		t.Fatal(err)
	}

	// Active stream must remain alive and continue echoing data!
	if _, err := conn.Write([]byte("live")); err != nil {
		t.Fatalf("write after idle sweep failed (client prematurely evicted): %v", err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "live" {
		t.Fatalf("read after idle sweep = %q, %v; want live", buf, err)
	}
	peers.mu.Lock()
	_, stillPresent := peers.clients[a.ctlAddr]
	peers.mu.Unlock()
	if !stillPresent {
		t.Fatal("peer client with active stream was evicted from cache")
	}

	// Once stream closes and IdleTTL elapses, next sweep must evict the idle client.
	_ = conn.Close()
	time.Sleep(80 * time.Millisecond)
	if _, err := peers.Get("127.0.0.1:1"); err != nil {
		t.Fatal(err)
	}
	peers.mu.Lock()
	_, afterClosePresent := peers.clients[a.ctlAddr]
	peers.mu.Unlock()
	if afterClosePresent {
		t.Fatal("idle peer client with zero active streams should have been evicted")
	}
}

func TestPeerClientsCloseGuardsDoubleCloseAndPostCloseLease(t *testing.T) {
	p := startPlatform(t)
	owners := cache.NewMemory()
	a := p.startReplica(owners)
	e, err := p.enroll("good-token")
	if err != nil {
		t.Fatal(err)
	}
	echo := echoListener(t)
	dial := func(ctx context.Context, _ string, _ uint32) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", echo)
	}
	p.runAgent(e, a.hubAddr, dial)
	waitFor(t, p.rec.connected, "connect to replica A")
	waitOwner(t, owners, e.NodeID, a.ctlAddr)

	clientCert, err := p.ca.IssuePlatformClient("gateway", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	peers := &PeerClients{ServerName: "localhost", Cert: clientCert, CA: p.ca, IdleTTL: time.Minute}

	peerA, err := peers.Get(a.ctlAddr)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, err := peerA.OpenStream(ctx, e.NodeID, "ins_1", 7443)
	if err != nil {
		t.Fatal(err)
	}

	// Capture the entry before Close so we can assert single-close bookkeeping after stream release.
	peers.mu.Lock()
	entry := peers.clients[a.ctlAddr]
	peers.mu.Unlock()
	if entry == nil {
		t.Fatal("expected cached entry for replica A")
	}

	peers.Close()
	peers.mu.Lock()
	if !peers.closed || !entry.closed || !entry.evicted {
		peers.mu.Unlock()
		t.Fatalf("after Close: peers.closed=%v entry.closed=%v entry.evicted=%v", peers.closed, entry.closed, entry.evicted)
	}
	peers.mu.Unlock()

	// Closing the active stream after PeerClients.Close must decrement refs to 0 without double-closing.
	_ = conn.Close()
	peers.mu.Lock()
	if entry.refs != 0 {
		peers.mu.Unlock()
		t.Fatalf("entry.refs = %d, want 0", entry.refs)
	}
	peers.mu.Unlock()

	// Retained lease and fresh Get must reject calls after Close without recreating any client.
	if err := peerA.Send(ctx, e.NodeID, &tunnelv1.ControlMessage{}); !errors.Is(err, errPeerClientsClosed) {
		t.Fatalf("retained lease Send after Close = %v, want %v", err, errPeerClientsClosed)
	}
	if _, err := peerA.OpenStream(ctx, e.NodeID, "ins_1", 7443); !errors.Is(err, errPeerClientsClosed) {
		t.Fatalf("retained lease OpenStream after Close = %v, want %v", err, errPeerClientsClosed)
	}
	if _, err := peers.Get(a.ctlAddr); !errors.Is(err, errPeerClientsClosed) {
		t.Fatalf("Get after Close = %v, want %v", err, errPeerClientsClosed)
	}
	peers.mu.Lock()
	nClients := len(peers.clients)
	peers.mu.Unlock()
	if nClients != 0 {
		t.Fatalf("PeerClients recreated %d clients after Close", nClients)
	}
}
