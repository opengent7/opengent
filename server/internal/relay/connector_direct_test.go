package relay

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/tunnel"
	"github.com/opengent7/opengent/server/internal/tunnel/stream"
	relayv1 "github.com/opengent7/opengent/server/proto/gen/relay/v1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type dropRelayServer struct {
	relayv1.UnimplementedRelayServiceServer
	opens chan *relayv1.RelayMessage

	mu      sync.Mutex
	cancels []context.CancelFunc
}

func (s *dropRelayServer) Connect(cs grpc.BidiStreamingServer[relayv1.ConnectorMessage, relayv1.RelayMessage]) error {
	if _, err := cs.Recv(); err != nil {
		return err
	}
	if err := cs.Send(&relayv1.RelayMessage{Payload: &relayv1.RelayMessage_Hello{Hello: &relayv1.RelayHello{RelayName: "hk-1"}}}); err != nil {
		return err
	}
	for {
		select {
		case m := <-s.opens:
			if err := cs.Send(m); err != nil {
				return err
			}
		case <-cs.Context().Done():
			return nil
		}
	}
}

func (s *dropRelayServer) OpenData(ds grpc.BidiStreamingServer[tunnelv1.DataFrame, tunnelv1.DataFrame]) error {
	first, err := ds.Recv()
	if err != nil {
		return err
	}
	id := first.GetStreamId()
	if err := ds.Send(&tunnelv1.DataFrame{StreamId: id, Data: []byte("hello")}); err != nil {
		return err
	}
	if strings.HasPrefix(id, "drop-") {
		return errors.New("peer connection dropped")
	}
	ctx, cancel := context.WithCancel(ds.Context())
	s.mu.Lock()
	s.cancels = append(s.cancels, cancel)
	s.mu.Unlock()
	<-ctx.Done()
	return nil
}

func TestConnectorDirectConnDroppedPeerAndNoLeak(t *testing.T) {
	t.Cleanup(stream.SetDrainGraceForTest(25 * time.Millisecond))
	ca, _, _, err := pki.GenerateCA("Drop Test CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	certs := initBenchCertStore(t, ca, "hk-1")
	srv := &dropRelayServer{opens: make(chan *relayv1.RelayMessage, 64)}
	gs := grpc.NewServer(
		grpc.Creds(credentials.NewTLS(ConnectorTLSConfig(certs, ca.Certificate()))),
		grpc.InitialWindowSize(1<<20),
		grpc.InitialConnWindowSize(16<<20),
	)
	relayv1.RegisterRelayServiceServer(gs, srv)
	ln := listen(t)
	go func() { _ = gs.Serve(ln) }()
	t.Cleanup(gs.Stop)

	hubLn := NewListener("hub")
	credLn := NewListener("credential")
	t.Cleanup(func() {
		_ = hubLn.Close()
		_ = credLn.Close()
	})
	reg := prometheus.NewRegistry()
	peer := Peer{Name: "hk-1", Addr: ln.Addr().String(), SPKISHA256: pki.SPKIFingerprint(certs.Leaf())}
	c, err := NewConnector(ConnectorConfig{
		Peers:              []Peer{peer},
		ConnectionsPerPeer: 1,
		MaxStreams:         32,
		CA:                 ca,
		Hub:                hubLn,
		Credential:         credLn,
		Registerer:         reg,
		DrainGrace:         100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	waitFor(t, func() bool { return c.Sessions() == 1 })

	c.mu.Lock()
	var sess *connectorSession
	for s := range c.sessions {
		sess = s
	}
	c.mu.Unlock()

	runtime.GC()
	time.Sleep(30 * time.Millisecond)
	baseGoroutines := runtime.NumGoroutine()

	const waves = 16
	for _, tc := range []struct {
		name string
		svc  relayv1.Service
		ln   *Listener
	}{
		{"hub", relayv1.Service_SERVICE_HUB, hubLn},
		{"credential", relayv1.Service_SERVICE_CREDENTIAL, credLn},
	} {
		for i := range waves {
			prefix := "drop-"
			if i%2 == 1 {
				prefix = "hold-"
			}
			srv.opens <- &relayv1.RelayMessage{
				Payload: &relayv1.RelayMessage_Open{
					Open: &relayv1.Open{
						StreamId:   prefix + tc.name + "-" + strconv.Itoa(i),
						Service:    tc.svc,
						ClientAddr: "198.51.100.7:4242",
					},
				},
			}
			conn, err := tc.ln.Accept()
			if err != nil {
				t.Fatalf("%s accept %d: %v", tc.name, i, err)
			}
			buf := make([]byte, 5)
			if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "hello" {
				t.Fatalf("%s read %d: %q %v", tc.name, i, buf, err)
			}
			if prefix == "drop-" {
				if _, err := conn.Read(buf); err == nil {
					t.Fatalf("%s dropped stream %d expected read error", tc.name, i)
				}
			}
			_ = conn.Close()
		}
	}

	waitFor(t, func() bool {
		return sess.active.Load() == 0 &&
			c.streams.Load() == 0 &&
			testutil.ToFloat64(c.metrics.streams.WithLabelValues("hub")) == 0 &&
			testutil.ToFloat64(c.metrics.streams.WithLabelValues("credential")) == 0
	})

	waitFor(t, func() bool {
		runtime.GC()
		return runtime.NumGoroutine() <= baseGoroutines+6
	})
}

func TestConnectorCredentialHTTP11KeepAliveMultipleRequests(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	p := startPlatformServices(t, h)
	c := runConnector(t, h, p, connectorOpts{conns: 1})
	waitFor(t, func() bool { return h.relay.sessionCount() == 1 && c.Sessions() == 1 })

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	instanceID := ids.New(ids.Instance)
	p.inst.mu.Lock()
	p.inst.tokens["ogi_ka-token"] = instanceID
	p.inst.mu.Unlock()
	e, err := tunnel.Enroll(ctx, h.ports[relayv1.Service_SERVICE_ENROLL], testServerName,
		tunnel.CertificateFingerprint(h.ca.Certificate()), "ogi_ka-token", &tunnelv1.NodeInfo{Hostname: "ka-box"})
	if err != nil {
		t.Fatal(err)
	}

	tr := &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion:   tls.VersionTLS13,
			RootCAs:      h.ca.Pool(),
			ServerName:   testServerName,
			Certificates: []tls.Certificate{e.Cert},
		},
		MaxIdleConnsPerHost: 1,
		MaxConnsPerHost:     1,
		ForceAttemptHTTP2:   false,
	}
	client := &http.Client{Transport: tr}
	defer client.CloseIdleConnections()

	for i := range 4 {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost,
			"https://"+h.ports[relayv1.Service_SERVICE_CREDENTIAL]+"/p/mdp_1/chat/completions",
			strings.NewReader("ogi_ keepalive-req-"+strconv.Itoa(i)))
		req.Header.Set("Authorization", "Bearer og-ph-placeholder")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("keep-alive request %d failed: %v", i, err)
		}
		body, rerr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if rerr != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "chunk-2 OGI_") {
			t.Fatalf("keep-alive request %d: status=%d err=%v body=%q", i, resp.StatusCode, rerr, string(body))
		}
		if got := <-p.upstream; got != "Bearer "+realKey {
			t.Fatalf("upstream auth %d = %q", i, got)
		}
	}
}

type fakeFrameStream struct {
	ctx  context.Context
	recv chan *tunnelv1.DataFrame
}

func (f *fakeFrameStream) Send(*tunnelv1.DataFrame) error { return nil }
func (f *fakeFrameStream) Recv() (*tunnelv1.DataFrame, error) {
	select {
	case fr := <-f.recv:
		return fr, nil
	case <-f.ctx.Done():
		return nil, f.ctx.Err()
	}
}
func (f *fakeFrameStream) Context() context.Context { return f.ctx }

func TestReadDeadlineStreamConnNonDestructiveDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fs := &fakeFrameStream{ctx: ctx, recv: make(chan *tunnelv1.DataFrame, 4)}
	base := stream.NewConn("rd-1", fs, cancel, nil)
	rc := newReadDeadlineStreamConn(ctx, base, fs)
	defer func() { _ = rc.Close() }()

	readErr := make(chan error, 1)
	go func() {
		var b [1]byte
		_, err := rc.Read(b[:])
		readErr <- err
	}()
	time.Sleep(15 * time.Millisecond)
	_ = rc.SetReadDeadline(time.Unix(1, 0))
	select {
	case err := <-readErr:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("expected os.ErrDeadlineExceeded, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("SetReadDeadline(aLongTimeAgo) did not unblock Read")
	}

	_ = rc.SetReadDeadline(time.Time{})
	fs.recv <- &tunnelv1.DataFrame{StreamId: "rd-1", Data: []byte("still-alive"), Fin: true}
	got, err := io.ReadAll(rc)
	if err != nil || string(got) != "still-alive" {
		t.Fatalf("read after cleared deadline: got=%q err=%v", got, err)
	}
}
