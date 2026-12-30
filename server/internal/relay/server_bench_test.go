package relay

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/tunnel/stream"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type noopBenchConn struct{}

func (noopBenchConn) Read(p []byte) (int, error)       { return len(p), nil }
func (noopBenchConn) Write(p []byte) (int, error)      { return len(p), nil }
func (noopBenchConn) Close() error                     { return nil }
func (noopBenchConn) LocalAddr() net.Addr              { return dummyAddr{} }
func (noopBenchConn) RemoteAddr() net.Addr             { return dummyAddr{} }
func (noopBenchConn) SetDeadline(time.Time) error      { return nil }
func (noopBenchConn) SetReadDeadline(time.Time) error  { return nil }
func (noopBenchConn) SetWriteDeadline(time.Time) error { return nil }

func BenchmarkMeteredConnContention(b *testing.B) {
	for _, workers := range []int{1, 16, 64, 256} {
		b.Run(fmt.Sprintf("workers=%d", workers), func(b *testing.B) {
			up := prometheus.NewCounter(prometheus.CounterOpts{Name: "bench_up"})
			down := prometheus.NewCounter(prometheus.CounterOpts{Name: "bench_down"})
			var coarseNow atomic.Int64
			coarseNow.Store(time.Now().UnixNano())

			b.ReportAllocs()
			b.ResetTimer()
			if workers == 1 {
				m := &meteredConn{Conn: noopBenchConn{}, up: up, down: down, coarseNow: &coarseNow}
				buf := make([]byte, 4096)
				for range b.N {
					_, _ = m.Read(buf)
					_, _ = m.Write(buf)
				}
				m.flush()
				return
			}
			var wg sync.WaitGroup
			base := b.N / workers
			rem := b.N % workers
			for w := range workers {
				iters := base
				if w < rem {
					iters++
				}
				if iters == 0 {
					continue
				}
				wg.Add(1)
				go func(n int) {
					defer wg.Done()
					m := &meteredConn{Conn: noopBenchConn{}, up: up, down: down, coarseNow: &coarseNow}
					buf := make([]byte, 4096)
					for range n {
						_, _ = m.Read(buf)
						_, _ = m.Write(buf)
					}
					m.flush()
				}(iters)
			}
			wg.Wait()
		})
	}
}

type idleBenchFrameStream struct {
	ctx context.Context
}

func (s *idleBenchFrameStream) Send(*tunnelv1.DataFrame) error { return nil }
func (s *idleBenchFrameStream) Recv() (*tunnelv1.DataFrame, error) {
	<-s.ctx.Done()
	return nil, s.ctx.Err()
}
func (s *idleBenchFrameStream) Context() context.Context { return s.ctx }

func BenchmarkRelayIdleConns500(b *testing.B) {
	const numConns = 500
	ca, _, _, err := pki.GenerateCA("Bench CA", clock.Real{})
	if err != nil {
		b.Fatal(err)
	}
	certs := initBenchCertStore(b, ca, "hk-1")
	limits := defaultLimits()
	limits.IdleTimeout = 30 * time.Second
	srv := NewServer(Config{
		ServerName: testServerName,
		Certs:      certs,
		Limits:     limits,
		Logger:     slog.New(slog.DiscardHandler),
		Version:    "bench",
	})

	runtime.GC()
	time.Sleep(20 * time.Millisecond)
	baseGoroutines := runtime.NumGoroutine()

	var maxDelta int
	b.ResetTimer()
	for range b.N {
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		peers := make([]net.Conn, 0, numConns)
		for i := range numConns {
			client, server := net.Pipe()
			peers = append(peers, client)
			sctx, scancel := context.WithCancel(ctx)
			data := stream.NewConn(fmt.Sprintf("idle-%d", i), &idleBenchFrameStream{ctx: sctx}, scancel, nil)
			wg.Add(1)
			go func(c net.Conn, d *stream.Conn) {
				defer wg.Done()
				srv.forwardWithBuf(ctx, "hub", "127.0.0.1:1234", c, openResult{conn: d, release: func() {}}, []byte{0x16}, nil)
			}(server, data)
		}
		time.Sleep(50 * time.Millisecond)
		if d := runtime.NumGoroutine() - baseGoroutines; d > maxDelta {
			maxDelta = d
		}
		cancel()
		for _, c := range peers {
			_ = c.Close()
		}
		wg.Wait()
	}
	b.StopTimer()
	b.ReportMetric(float64(maxDelta), "goroutine_delta")
	b.ReportMetric(float64(maxDelta)/float64(numConns), "goroutines/conn")
}
