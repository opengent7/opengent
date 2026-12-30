package relay

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/tunnel/stream"
	relayv1 "github.com/opengent7/opengent/server/proto/gen/relay/v1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type stallAfterHelloStream struct {
	ctx    context.Context
	stall  bool
	sent   atomic.Int32
	peerCh chan *tunnelv1.DataFrame
}

func (s *stallAfterHelloStream) Send(f *tunnelv1.DataFrame) error {
	if s.sent.Add(1) > 1 && s.stall {
		<-s.ctx.Done()
		return s.ctx.Err()
	}
	if !s.stall && f.GetFin() && s.peerCh != nil {
		select {
		case s.peerCh <- &tunnelv1.DataFrame{StreamId: f.GetStreamId(), Fin: true}:
		default:
		}
	}
	return nil
}

func (s *stallAfterHelloStream) Recv() (*tunnelv1.DataFrame, error) {
	if s.peerCh != nil {
		select {
		case f := <-s.peerCh:
			return f, nil
		case <-s.ctx.Done():
			return nil, s.ctx.Err()
		}
	}
	<-s.ctx.Done()
	return nil, s.ctx.Err()
}

func (s *stallAfterHelloStream) Context() context.Context { return s.ctx }

func waitRelayCloseWorkersIdle(s *Server) {
	for {
		s.closeMu.Lock()
		w := s.closeWorkers
		q := len(s.closeQueue)
		s.closeMu.Unlock()
		if w == 0 && q == 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func BenchmarkRelayIdleSweepHOL(b *testing.B) {
	const stalledCount = 128

	ca, _, _, err := pki.GenerateCA("Relay HOL Bench CA", clock.Real{})
	if err != nil {
		b.Fatal(err)
	}
	certs := initBenchCertStore(b, ca, "hk-1")

	for _, tc := range []struct {
		name  string
		stall bool
	}{
		{"normal_128_healthy_then_healthyB", false},
		{"bad_128_stalled_idle_blocks_healthyB", true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var totalHealthyBNs int64
			var totalEndToEndNs int64
			for range b.N {
				b.StopTimer()
				limits := defaultLimits()
				limits.IdleTimeout = 10 * time.Second
				srv := NewServer(Config{
					ServerName: testServerName,
					Certs:      certs,
					Limits:     limits,
					Logger:     slog.New(slog.DiscardHandler),
					Version:    "bench",
				})

				ctx, cancel := context.WithCancel(context.Background())
				var fwdWg sync.WaitGroup
				peers := make([]net.Conn, 0, stalledCount+1)
				abortedA := make([]chan struct{}, stalledCount)
				cancelsA := make([]context.CancelFunc, stalledCount)

				for i := range stalledCount {
					cPeer, cSrv := net.Pipe()
					peers = append(peers, cPeer)
					sctx, scancel := context.WithCancel(ctx)
					ab := make(chan struct{})
					abortedA[i] = ab
					cancelsA[i] = scancel
					fs := &stallAfterHelloStream{ctx: sctx, stall: tc.stall}
					if !tc.stall {
						fs.peerCh = make(chan *tunnelv1.DataFrame, 1)
					}
					data := stream.NewConn(fmt.Sprintf("a-%d", i), fs, func() {
						close(ab)
						scancel()
					}, nil)
					fwdWg.Add(1)
					go func(c net.Conn, d *stream.Conn) {
						defer fwdWg.Done()
						srv.forwardWithBuf(ctx, "hub", "127.0.0.1:1234", c, openResult{conn: d, release: func() {}}, []byte{0x16}, nil)
					}(cSrv, data)
				}

				bPeer, bSrv := net.Pipe()
				peers = append(peers, bPeer)
				bCtx, bCancel := context.WithCancel(ctx)
				abortedB := make(chan struct{})
				dataB := stream.NewConn("healthy-b", &stallAfterHelloStream{ctx: bCtx, stall: false, peerCh: make(chan *tunnelv1.DataFrame, 1)}, func() {
					close(abortedB)
					bCancel()
				}, nil)
				fwdWg.Add(1)
				go func() {
					defer fwdWg.Done()
					srv.forwardWithBuf(ctx, "hub", "127.0.0.1:1234", bSrv, openResult{conn: dataB, release: func() {}}, []byte{0x16}, nil)
				}()

				for {
					srv.idleMu.Lock()
					n := len(srv.idleConns)
					srv.idleMu.Unlock()
					if n == stalledCount+1 {
						break
					}
					time.Sleep(time.Millisecond)
				}

				baseNow := time.Now().UnixNano()
				t1 := baseNow + int64(20*time.Second)
				t2 := t1 + int64(20*time.Second)
				srv.idleMu.Lock()
				for e := range srv.idleConns {
					if e.conn.Conn == bSrv {
						e.conn.last.Store(t1)
					} else {
						e.conn.last.Store(baseNow)
					}
				}
				srv.idleMu.Unlock()
				b.StartTimer()

				startAll := time.Now()
				srv.sweepOnce(t1, coarseClockDefaultTick)
				startB := time.Now()
				srv.sweepOnce(t2, coarseClockDefaultTick)
				<-abortedB
				doneAt := time.Now()
				totalHealthyBNs += doneAt.Sub(startB).Nanoseconds()
				totalEndToEndNs += doneAt.Sub(startAll).Nanoseconds()

				b.StopTimer()
				waitRelayCloseWorkersIdle(srv)
				cancel()
				for _, c := range peers {
					_ = c.Close()
				}
				fwdWg.Wait()
				for i := range stalledCount {
					cancelsA[i]()
					<-abortedA[i]
				}
				bCancel()
			}
			b.ReportMetric(float64(totalHealthyBNs)/float64(b.N), "healthyB_close_ns/op")
			b.ReportMetric(float64(totalEndToEndNs)/float64(b.N), "e2e_A_to_B_ns/op")
		})
	}
}

type countingBenchRelayServer struct {
	benchRelayServer
	openDataActive atomic.Int64
	openDataExited atomic.Int64
}

func (s *countingBenchRelayServer) OpenData(ds grpc.BidiStreamingServer[tunnelv1.DataFrame, tunnelv1.DataFrame]) error {
	s.openDataActive.Add(1)
	defer func() {
		s.openDataActive.Add(-1)
		s.openDataExited.Add(1)
	}()
	return s.benchRelayServer.OpenData(ds)
}

func BenchmarkCredentialStreamCloseLeak(b *testing.B) {
	ca, _, _, err := pki.GenerateCA("Cred Leak Bench CA", clock.Real{})
	if err != nil {
		b.Fatal(err)
	}
	certs := initBenchCertStore(b, ca, "hk-1")

	srv := &countingBenchRelayServer{
		benchRelayServer: benchRelayServer{
			opens:   make(chan *relayv1.RelayMessage, 512),
			payload: []byte("ok"),
		},
	}
	gs := grpc.NewServer(
		grpc.Creds(credentials.NewTLS(ConnectorTLSConfig(certs, ca.Certificate()))),
		grpc.MaxConcurrentStreams(1024),
		grpc.InitialWindowSize(1<<20),
		grpc.InitialConnWindowSize(16<<20),
	)
	relayv1.RegisterRelayServiceServer(gs, srv)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	go func() { _ = gs.Serve(ln) }()
	b.Cleanup(gs.Stop)

	credLn := NewListener("credential")
	b.Cleanup(func() { _ = credLn.Close() })

	peer := Peer{Name: "hk-1", Addr: ln.Addr().String(), SPKISHA256: pki.SPKIFingerprint(certs.Leaf())}
	c, err := NewConnector(ConnectorConfig{
		Peers:              []Peer{peer},
		ConnectionsPerPeer: 1,
		MaxStreams:         1024,
		CA:                 ca,
		Credential:         credLn,
		DrainGrace:         100 * time.Millisecond,
	})
	if err != nil {
		b.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	b.Cleanup(func() { cancel(); <-done })

	deadline := time.Now().Add(5 * time.Second)
	for c.Sessions() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if c.Sessions() < 1 {
		b.Fatal("connector did not connect")
	}

	srv.opens <- &relayv1.RelayMessage{
		Payload: &relayv1.RelayMessage_Open{
			Open: &relayv1.Open{StreamId: "warmup", Service: relayv1.Service_SERVICE_CREDENTIAL, ClientAddr: "198.51.100.1:1000"},
		},
	}
	warmConn, err := credLn.Accept()
	if err != nil {
		b.Fatal(err)
	}
	_, _ = io.ReadAll(warmConn)
	_ = warmConn.Close()
	time.Sleep(2200 * time.Millisecond)

	for _, tc := range []struct {
		name  string
		count int
	}{
		{"normal_200_closed_streams", 200},
		{"bad_400_closed_streams", 400},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var (
				totalLeakedG           int64
				totalActiveConnStreams int64
				totalActiveOpenData    int64
				totalOpenDataExited    int64
				iterSeq                int
			)

			for range b.N {
				b.StopTimer()
				runtime.GC()
				time.Sleep(50 * time.Millisecond)
				baseG := runtime.NumGoroutine()
				exitedBefore := srv.openDataExited.Load()
				b.StartTimer()

				var readBuf [64]byte
				for i := range tc.count {
					iterSeq++
					srv.opens <- &relayv1.RelayMessage{
						Payload: &relayv1.RelayMessage_Open{
							Open: &relayv1.Open{
								StreamId:   "cred-" + strconv.Itoa(iterSeq) + "-" + strconv.Itoa(i),
								Service:    relayv1.Service_SERVICE_CREDENTIAL,
								ClientAddr: "198.51.100.7:4242",
							},
						},
					}
					conn, err := credLn.Accept()
					if err != nil {
						b.Fatal(err)
					}
					for {
						_, rerr := conn.Read(readBuf[:])
						if rerr != nil {
							break
						}
					}
					_ = conn.Close()
				}

				b.StopTimer()
				time.Sleep(50 * time.Millisecond)
				runtime.GC()
				totalLeakedG += max(int64(runtime.NumGoroutine()-baseG), 0)
				totalActiveConnStreams += c.streams.Load()
				totalActiveOpenData += srv.openDataActive.Load()
				totalOpenDataExited += srv.openDataExited.Load() - exitedBefore

				waitDeadline := time.Now().Add(3 * time.Second)
				for runtime.NumGoroutine() > baseG+8 && time.Now().Before(waitDeadline) {
					time.Sleep(50 * time.Millisecond)
				}
			}

			b.ReportMetric(float64(totalLeakedG)/float64(b.N), "leaked_goroutines")
			b.ReportMetric(float64(totalActiveConnStreams)/float64(b.N), "active_connector_streams")
			b.ReportMetric(float64(totalActiveOpenData)/float64(b.N), "active_server_opendata")
			b.ReportMetric(float64(totalOpenDataExited)/float64(b.N), "opendata_exited")
		})
	}
}
