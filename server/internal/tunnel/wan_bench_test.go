package tunnel

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type delayedPacket struct {
	data    []byte
	release time.Time
}

func pumpDelayed(ctx context.Context, dst, src net.Conn, oneWayDelay time.Duration, queueSize int) {
	ch := make(chan delayedPacket, queueSize)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for pkt := range ch {
			if wait := time.Until(pkt.release); wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return
				}
			}
			if _, werr := dst.Write(pkt.data); werr != nil {
				_ = src.Close()
				return
			}
		}
	}()
	buf := make([]byte, 32<<10)
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			cp := make([]byte, n)
			copy(cp, buf[:n])
			select {
			case ch <- delayedPacket{data: cp, release: time.Now().Add(oneWayDelay)}:
			case <-done:
				rerr = io.ErrClosedPipe
			case <-ctx.Done():
				rerr = ctx.Err()
			}
		}
		if rerr != nil {
			break
		}
	}
	close(ch)
	<-done
	_ = dst.Close()
}

func startWANDelayProxy(tb testing.TB, targetAddr string, oneWayDelay time.Duration) string {
	tb.Helper()
	addr, _ := startWANDelayProxyWithQueue(tb, targetAddr, oneWayDelay, 4096)
	return addr
}

func startWANDelayProxyWithQueue(tb testing.TB, targetAddr string, oneWayDelay time.Duration, queueSize int) (string, func()) {
	tb.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	proxyCtx, proxyCancel := context.WithCancel(context.Background())
	var (
		wg          sync.WaitGroup
		stopOnce    sync.Once
		connMu      sync.Mutex
		activeConns = make(map[net.Conn]struct{})
	)
	trackConn := func(c net.Conn) bool {
		connMu.Lock()
		defer connMu.Unlock()
		if proxyCtx.Err() != nil {
			return false
		}
		activeConns[c] = struct{}{}
		return true
	}
	untrackConn := func(c net.Conn) {
		connMu.Lock()
		delete(activeConns, c)
		connMu.Unlock()
	}
	stop := func() {
		stopOnce.Do(func() {
			proxyCancel()
			_ = ln.Close()
			connMu.Lock()
			for c := range activeConns {
				_ = c.Close()
			}
			connMu.Unlock()
		})
		wg.Wait()
	}
	tb.Cleanup(stop)

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func(client net.Conn) {
				defer wg.Done()
				if !trackConn(client) {
					_ = client.Close()
					return
				}
				defer func() {
					untrackConn(client)
					_ = client.Close()
				}()

				up, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(proxyCtx, "tcp", targetAddr)
				if err != nil {
					return
				}
				if !trackConn(up) {
					_ = up.Close()
					return
				}
				defer func() {
					untrackConn(up)
					_ = up.Close()
				}()

				var pwg sync.WaitGroup
				pwg.Add(2)
				go func() { defer pwg.Done(); pumpDelayed(proxyCtx, up, client, oneWayDelay, queueSize) }()
				go func() { defer pwg.Done(); pumpDelayed(proxyCtx, client, up, oneWayDelay, queueSize) }()
				pwg.Wait()
			}(c)
		}
	}()
	return ln.Addr().String(), stop
}

func BenchmarkTunnelWANThroughput(b *testing.B) {
	for _, rtt := range []time.Duration{50 * time.Millisecond, 100 * time.Millisecond} {
		b.Run(fmt.Sprintf("rtt=%dms_8streams_512KiB", rtt.Milliseconds()), func(b *testing.B) {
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

			wanAddr := startWANDelayProxy(b, hubLn.Addr().String(), rtt/2)

			e, err := Enroll(context.Background(), enrollLn.Addr().String(), "localhost",
				CertificateFingerprint(ca.Certificate()), "bench-token", &tunnelv1.NodeInfo{Hostname: "bench-node"})
			if err != nil {
				b.Fatal(err)
			}

			const (
				numStreams   = 8
				bytesPerStrm = 512 << 10
			)
			payload := make([]byte, bytesPerStrm)
			for i := range payload {
				payload[i] = byte(i)
			}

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
				Address:           wanAddr,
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
				b.Fatal("agent did not connect over WAN proxy")
			}

			b.SetBytes(numStreams * bytesPerStrm)
			b.ResetTimer()
			for range b.N {
				var wg sync.WaitGroup
				errCh := make(chan error, numStreams)
				for range numStreams {
					wg.Add(1)
					go func() {
						defer wg.Done()
						conn, err := hub.OpenStream(context.Background(), e.NodeID, "ins_1", 8080)
						if err != nil {
							errCh <- err
							return
						}
						defer func() { _ = conn.Close() }()
						n, err := io.Copy(io.Discard, conn)
						if err != nil {
							errCh <- err
							return
						}
						if n != bytesPerStrm {
							errCh <- fmt.Errorf("short read: got %d, want %d", n, bytesPerStrm)
						}
					}()
				}
				wg.Wait()
				close(errCh)
				for err := range errCh {
					b.Fatal(err)
				}
			}
		})
	}
}
