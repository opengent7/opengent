package tunnel

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func BenchmarkTunnelShortStreams(b *testing.B) {
	const (
		totalStreams = 1200
		workers      = 32
		payloadSize  = 4 << 10
		stallCutoff  = 250 * time.Millisecond
	)

	for _, rtt := range []time.Duration{0, 20 * time.Millisecond} {
		name := fmt.Sprintf("rtt=%dms_%dstreams_%dw_4KiB", rtt.Milliseconds(), totalStreams, workers)
		b.Run(name, func(b *testing.B) {
			ca, _, _, err := pki.GenerateCA("Bench CA", clock.Real{})
			if err != nil {
				b.Fatal(err)
			}
			rec := newRecorder()
			red := &redeemer{tokens: map[string]string{"bench-token": "tgt_1"}}
			hub := NewHub(HubConfig{Logger: quiet, Handler: rec, CA: ca, HeartbeatInterval: 10 * time.Second})

			enrollCert, err := ca.IssueServer([]string{"localhost"}, time.Hour)
			if err != nil {
				b.Fatal(err)
			}
			enrollSrv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
				MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{enrollCert},
			})))
			tunnelv1.RegisterEnrollmentServiceServer(enrollSrv, &EnrollmentServer{
				CA: ca, Redeemer: red, CertTTL: time.Hour, Logger: quiet,
			})
			enrollLn, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				b.Fatal(err)
			}
			go func() { _ = enrollSrv.Serve(enrollLn) }()
			b.Cleanup(enrollSrv.Stop)

			hubCert, err := ca.IssueServer([]string{"localhost"}, time.Hour)
			if err != nil {
				b.Fatal(err)
			}
			hubLn, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				b.Fatal(err)
			}
			hubSrv := grpc.NewServer(ServerOptions(ServerTLSConfig(hubCert, ca))...)
			hub.Register(hubSrv)
			go func() { _ = hubSrv.Serve(hubLn) }()
			b.Cleanup(hubSrv.Stop)

			targetAddr := hubLn.Addr().String()
			if rtt > 0 {
				targetAddr = startWANDelayProxy(b, targetAddr, rtt/2)
			}

			e, err := Enroll(context.Background(), enrollLn.Addr().String(), "localhost",
				CertificateFingerprint(ca.Certificate()), "bench-token", &tunnelv1.NodeInfo{Hostname: "bench-node"})
			if err != nil {
				b.Fatal(err)
			}

			payload := bytes.Repeat([]byte("a"), payloadSize)
			srcLn, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = srcLn.Close() })
			go func() {
				for {
					c, err := srcLn.Accept()
					if err != nil {
						return
					}
					go func(conn net.Conn) {
						defer func() { _ = conn.Close() }()
						_, _ = conn.Write(payload)
					}(c)
				}
			}()

			agent := NewAgent(AgentConfig{
				Address:           targetAddr,
				ServerName:        "localhost",
				CA:                e.CA,
				Certs:             NewMemoryCertStore(e.Cert),
				Node:              func() *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{Hostname: "bench-node"} },
				heartbeatInterval: 10 * time.Second,
				Handler:           make(controls, 16),
				Dial: func(ctx context.Context, _ string, _ uint32) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "tcp", srcLn.Addr().String())
				},
				Logger: quiet,
			})
			actx, acancel := context.WithCancel(context.Background())
			adone := make(chan struct{})
			go func() { _ = agent.Run(actx); close(adone) }()
			b.Cleanup(func() { acancel(); <-adone })

			select {
			case <-rec.connected:
			case <-time.After(10 * time.Second):
				b.Fatal("agent did not connect")
			}

			runtime.GC()
			baseGoroutines := runtime.NumGoroutine()

			var (
				totalElapsed time.Duration
				maxLatNanos  atomic.Int64
				stalledCount atomic.Int64
				maxGDelta    int
			)

			b.ResetTimer()
			for range b.N {
				start := time.Now()
				var idx atomic.Int64
				var wg sync.WaitGroup
				errCh := make(chan error, workers)
				for range workers {
					wg.Add(1)
					go func() {
						defer wg.Done()
						buf := make([]byte, payloadSize)
						for {
							if idx.Add(1) > totalStreams {
								return
							}
							t0 := time.Now()
							conn, err := hub.OpenStream(context.Background(), e.NodeID, "ins_1", 8080)
							if err != nil {
								errCh <- err
								return
							}
							n, rerr := io.ReadFull(conn, buf)
							if rerr != nil {
								_ = conn.Close()
								errCh <- fmt.Errorf("read %d bytes: %w", n, rerr)
								return
							}
							var tail [1]byte
							if _, eofErr := conn.Read(tail[:]); eofErr != io.EOF {
								_ = conn.Close()
								errCh <- fmt.Errorf("expected EOF after payload, got %v", eofErr)
								return
							}
							_ = conn.Close()
							lat := time.Since(t0)
							for {
								prev := maxLatNanos.Load()
								if int64(lat) <= prev || maxLatNanos.CompareAndSwap(prev, int64(lat)) {
									break
								}
							}
							if lat > stallCutoff {
								stalledCount.Add(1)
							}
						}
					}()
				}
				wg.Wait()
				close(errCh)
				for err := range errCh {
					b.Fatal(err)
				}
				totalElapsed += time.Since(start)
				if d := runtime.NumGoroutine() - baseGoroutines; d > maxGDelta {
					maxGDelta = d
				}
			}
			b.StopTimer()

			streamsPerSec := float64(totalStreams*b.N) / totalElapsed.Seconds()
			b.ReportMetric(streamsPerSec, "streams/s")
			b.ReportMetric(float64(maxLatNanos.Load())/float64(time.Millisecond), "max_lat_ms")
			b.ReportMetric(float64(stalledCount.Load())/float64(b.N), "stalled/iter")
			b.ReportMetric(float64(maxGDelta), "goroutine_delta")
		})
	}
}
