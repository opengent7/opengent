package tunnel

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/url"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	tunnelstream "github.com/opengent7/opengent/server/internal/tunnel/stream"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type pendingDataStream struct {
	grpc.ServerStream
	ctx   context.Context
	first *tunnelv1.DataFrame
}

func (s *pendingDataStream) Context() context.Context           { return s.ctx }
func (s *pendingDataStream) Recv() (*tunnelv1.DataFrame, error) { return s.first, nil }
func (*pendingDataStream) Send(*tunnelv1.DataFrame) error       { return nil }

func TestOpenDataAbandonedRequest(t *testing.T) {
	for _, failed := range []bool{false, true} {
		name := "connection"
		if failed {
			name = "dial error"
		}
		t.Run(name, func(t *testing.T) {
			nodeID := ids.New(ids.Node)
			cert := &x509.Certificate{
				Subject: pkix.Name{CommonName: nodeID}, SerialNumber: big.NewInt(1),
				URIs: []*url.URL{pki.NodeURI(nodeID)},
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ctx = peer.NewContext(ctx, &peer.Peer{AuthInfo: credentials.TLSInfo{
				State: tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cert}}},
			}})
			s := &session{nodeID: nodeID, certSerial: "1"}
			p := &pendingStream{nodeID: nodeID, session: s, ready: make(chan openResult), done: make(chan struct{})}
			close(p.done)
			h := NewHub(HubConfig{})
			h.sessions[nodeID] = s
			shard := h.pendingShardFor("abandoned")
			shard.m["abandoned"] = p
			first := &tunnelv1.DataFrame{StreamId: "abandoned"}
			if failed {
				first.Error = "dial failed"
			}
			finished := make(chan error, 1)
			go func() { finished <- h.OpenData(&pendingDataStream{ctx: ctx, first: first}) }()
			select {
			case err := <-finished:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("OpenData retained a stream whose opening request had ended")
			}
		})
	}
}

func TestOpenStreamFailsFastWhenSessionCloses(t *testing.T) {
	nodeID := ids.New(ids.Instance)
	h := NewHub(HubConfig{})
	s := &session{
		nodeID:   nodeID,
		instance: true,
		send:     make(chan queuedControl, sendQueueDepth),
		done:     make(chan struct{}),
		cancel:   func() {},
	}
	h.sessions[nodeID] = s

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		_, err := h.OpenStream(ctx, nodeID, nodeID, 3774)
		errCh <- err
	}()

	select {
	case <-s.send:
	case <-time.After(time.Second):
		t.Fatal("OpenStream did not enqueue control message")
	}

	close(s.done)

	select {
	case err := <-errCh:
		if !errors.Is(err, ErrNodeOffline) {
			t.Fatalf("OpenStream error = %v, want ErrNodeOffline", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("OpenStream hung after session closed instead of failing fast")
	}
}

func TestAgentReconnectBreaksBackoffAndRespectsFreshGuard(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("test-ca", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.IssueServer([]string{"localhost"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	agent := NewAgent(AgentConfig{
		Address:    "127.0.0.1:1",
		ServerName: "localhost",
		CA:         ca.Certificate(),
		Certs:      NewMemoryCertStore(cert),
		Backoff:    Backoff{Initial: 10 * time.Second, Max: 30 * time.Second},
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()

	time.Sleep(100 * time.Millisecond)
	if !agent.Reconnect() {
		t.Fatal("expected first Reconnect during backoff to be accepted")
	}
	if agent.Reconnect() {
		t.Fatal("expected duplicate Reconnect within 2s rate-limit window to be debounced")
	}

	agent.mu.Lock()
	agent.current = &agentSession{send: make(chan outbound, 1), done: make(chan struct{})}
	agent.connectedAt = time.Now().Round(0)
	agent.lastKickAt = time.Time{}
	agent.mu.Unlock()
	if agent.Reconnect() {
		t.Fatal("expected Reconnect on a <2s fresh session to be ignored")
	}

	agent.mu.Lock()
	agent.connectedAt = time.Now().Round(0).Add(-3 * time.Second)
	agent.lastKickAt = time.Time{}
	agent.mu.Unlock()
	if !agent.Reconnect() {
		t.Fatal("expected Reconnect on a >2s old session to be accepted")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Agent.Run did not exit on cancel")
	}
}

func TestStreamFastCloseWANZeroTruncationAndHalfClose(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("WAN Test CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	rec := newRecorder()
	red := &redeemer{tokens: map[string]string{"wan-token": "tgt_1"}}
	hub := NewHub(HubConfig{Logger: quiet, Handler: rec, CA: ca, HeartbeatInterval: 10 * time.Second})

	enrollCert, err := ca.IssueServer([]string{"localhost"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	enrollSrv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{enrollCert},
	})))
	tunnelv1.RegisterEnrollmentServiceServer(enrollSrv, &EnrollmentServer{
		CA: ca, Redeemer: red, CertTTL: time.Hour, Logger: quiet,
	})
	enrollLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = enrollSrv.Serve(enrollLn) }()
	t.Cleanup(enrollSrv.Stop)

	hubCert, err := ca.IssueServer([]string{"localhost"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	hubLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hubSrv := grpc.NewServer(ServerOptions(ServerTLSConfig(hubCert, ca))...)
	hub.Register(hubSrv)
	go func() { _ = hubSrv.Serve(hubLn) }()
	t.Cleanup(hubSrv.Stop)

	wanAddr := startWANDelayProxy(t, hubLn.Addr().String(), 10*time.Millisecond)

	e, err := Enroll(context.Background(), enrollLn.Addr().String(), "localhost",
		CertificateFingerprint(ca.Certificate()), "wan-token", &tunnelv1.NodeInfo{Hostname: "wan-node"})
	if err != nil {
		t.Fatal(err)
	}

	const payloadSize = 64 << 10
	wantPayload := bytes.Repeat([]byte("0123456789abcdef"), payloadSize/16)

	var (
		receivedMu sync.Mutex
		received   = map[uint32][]byte{}
		reqDone    = make(chan uint32, 16)
	)
	agent := NewAgent(AgentConfig{
		Address:           wanAddr,
		ServerName:        "localhost",
		CA:                e.CA,
		Certs:             NewMemoryCertStore(e.Cert),
		Node:              func() *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{Hostname: "wan-node"} },
		heartbeatInterval: 10 * time.Second,
		Handler:           make(controls, 16),
		Dial: func(_ context.Context, _ string, port uint32) (net.Conn, error) {
			a, b := net.Pipe()
			go func() {
				defer func() { _ = b.Close() }()
				switch port {
				case 8081:
					_, _ = b.Write(wantPayload)
				case 8082:
					got, _ := io.ReadAll(b)
					receivedMu.Lock()
					received[port] = got
					receivedMu.Unlock()
					reqDone <- port
				case 8083:
					for range 5 {
						time.Sleep(100 * time.Millisecond)
						if _, err := b.Write([]byte("slow-half-close;")); err != nil {
							return
						}
					}
				}
			}()
			return a, nil
		},
		Logger: quiet,
	})
	actx, acancel := context.WithCancel(context.Background())
	adone := make(chan struct{})
	go func() { _ = agent.Run(actx); close(adone) }()
	t.Cleanup(func() { acancel(); <-adone })

	select {
	case <-rec.connected:
	case <-time.After(10 * time.Second):
		t.Fatal("agent did not connect over WAN")
	}

	t.Run("agent_closes_first_zero_truncation", func(t *testing.T) {
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				conn, err := hub.OpenStream(context.Background(), e.NodeID, "ins_1", 8081)
				if err != nil {
					t.Errorf("OpenStream: %v", err)
					return
				}
				got, err := io.ReadAll(conn)
				_ = conn.Close()
				if err != nil {
					t.Errorf("ReadAll: %v", err)
					return
				}
				if !bytes.Equal(got, wantPayload) {
					t.Errorf("got %d bytes, want %d", len(got), len(wantPayload))
				}
			}()
		}
		wg.Wait()
	})

	t.Run("hub_closes_first_zero_truncation", func(t *testing.T) {
		conn, err := hub.OpenStream(context.Background(), e.NodeID, "ins_1", 8082)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write(wantPayload); err != nil {
			t.Fatal(err)
		}
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
		select {
		case <-reqDone:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for target to receive full payload")
		}
		receivedMu.Lock()
		got := received[8082]
		receivedMu.Unlock()
		if !bytes.Equal(got, wantPayload) {
			t.Fatalf("target received %d bytes, want %d", len(got), len(wantPayload))
		}
	})

	t.Run("half_close_500ms_peer_writes_not_aborted_early", func(t *testing.T) {
		pool := ca.Pool()
		gc, err := grpc.NewClient(wanAddr, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
			MinVersion: tls.VersionTLS13, RootCAs: pool, ServerName: "localhost", Certificates: []tls.Certificate{e.Cert},
		})))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = gc.Close() })
		tc := tunnelv1.NewTunnelServiceClient(gc)

		openPair := func(t *testing.T) (net.Conn, net.Conn) {
			t.Helper()
			sctx, scancel := context.WithCancel(context.Background())
			t.Cleanup(scancel)
			ds, err := tc.OpenData(sctx)
			if err != nil {
				t.Fatal(err)
			}
			hub.mu.RLock()
			sess := hub.sessions[e.NodeID]
			hub.mu.RUnlock()
			streamID := newStreamID()
			p := &pendingStream{nodeID: e.NodeID, session: sess, ready: make(chan openResult, 1), done: make(chan struct{})}
			shard := hub.pendingShardFor(streamID)
			shard.mu.Lock()
			shard.m[streamID] = p
			shard.mu.Unlock()
			if err := ds.Send(&tunnelv1.DataFrame{StreamId: streamID}); err != nil {
				t.Fatal(err)
			}
			res := <-p.ready
			if res.err != nil {
				t.Fatal(res.err)
			}
			clientConn := tunnelstream.NewConn(streamID, ds, scancel, func() { _ = ds.CloseSend() })
			return res.conn, clientConn
		}

		for _, serverClosesFirst := range []bool{true, false} {
			name := "client_closes_first"
			if serverClosesFirst {
				name = "server_closes_first"
			}
			t.Run(name, func(t *testing.T) {
				hubConn, clientConn := openPair(t)
				closer, writer := clientConn, hubConn
				if serverClosesFirst {
					closer, writer = hubConn, clientConn
				}
				start := time.Now()
				if err := closer.Close(); err != nil {
					t.Fatal(err)
				}
				writeErr := make(chan error, 1)
				go func() {
					for range 5 {
						time.Sleep(100 * time.Millisecond)
						if _, err := writer.Write([]byte("slow-half-close;")); err != nil {
							writeErr <- err
							return
						}
					}
					writeErr <- writer.Close()
				}()
				got, err := io.ReadAll(closer)
				if err != nil {
					t.Fatalf("ReadAll on half-closed stream: %v", err)
				}
				if err := <-writeErr; err != nil {
					t.Fatalf("writer error: %v", err)
				}
				want := bytes.Repeat([]byte("slow-half-close;"), 5)
				if !bytes.Equal(got, want) {
					t.Fatalf("got %q, want %q", got, want)
				}
				if elapsed := time.Since(start); elapsed < 450*time.Millisecond || elapsed > 1800*time.Millisecond {
					t.Fatalf("half-close elapsed = %v, expected in [450ms, 1800ms]", elapsed)
				}
			})
		}
	})
}

func TestHubShardedPendingRejectsMismatchedPeerAndCleansUpOnCancel(t *testing.T) {
	h := NewHub(HubConfig{Logger: quiet})
	nodeA := ids.New(ids.Node)
	nodeB := ids.New(ids.Node)
	sessA := &session{
		nodeID:     nodeA,
		certSerial: "a1",
		send:       make(chan queuedControl, 4),
		done:       make(chan struct{}),
		cancel:     func() {},
	}
	h.sessions[nodeA] = sessA

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := h.OpenStream(ctx, nodeA, "ins_1", 3774)
		errCh <- err
	}()
	q := <-sessA.send
	streamID := q.msg.GetOpenStream().GetStreamId()

	otherCert := &x509.Certificate{
		Subject: pkix.Name{CommonName: nodeB}, SerialNumber: big.NewInt(2),
		URIs: []*url.URL{pki.NodeURI(nodeB)},
	}
	wrongPeerCtx := peer.NewContext(context.Background(), &peer.Peer{AuthInfo: credentials.TLSInfo{
		State: tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{otherCert}}},
	}})
	if err := h.OpenData(&pendingDataStream{ctx: wrongPeerCtx, first: &tunnelv1.DataFrame{StreamId: streamID}}); err == nil {
		t.Fatal("OpenData with mismatched node cert must be rejected")
	}

	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("OpenStream cancel err = %v, want context.Canceled", err)
	}

	shard := h.pendingShardFor(streamID)
	shard.mu.Lock()
	_, remaining := shard.m[streamID]
	shard.mu.Unlock()
	if remaining {
		t.Fatal("canceled OpenStream leaked pending entry in shard")
	}
}
