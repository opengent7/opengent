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

func startWANDelayProxy(tb testing.TB, targetAddr string, oneWayDelay time.Duration) string {
	tb.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	var wg sync.WaitGroup
	tb.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
	})
	pump := func(dst, src net.Conn) {
		ch := make(chan delayedPacket, 4096)
		done := make(chan struct{})
		go func() {
			defer close(done)
			for pkt := range ch {
				if wait := time.Until(pkt.release); wait > 0 {
					time.Sleep(wait)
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
				ch <- delayedPacket{data: cp, release: time.Now().Add(oneWayDelay)}
			}
			if rerr != nil {
				break
			}
		}
		close(ch)
		<-done
		_ = dst.Close()
	}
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
				up, err := net.DialTimeout("tcp", targetAddr, 5*time.Second)
				if err != nil {
					_ = client.Close()
					return
				}
				var pwg sync.WaitGroup
				pwg.Add(2)
				go func() { defer pwg.Done(); pump(up, client) }()
				go func() { defer pwg.Done(); pump(client, up) }()
				pwg.Wait()
			}(c)
		}
	}()
	return ln.Addr().String()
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
