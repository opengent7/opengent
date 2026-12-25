package tunnel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"runtime"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestTunnelWANMultiStreamIntegrity(t *testing.T) {
	const (
		wanRTT       = 50 * time.Millisecond
		numStreams   = 8
		bytesPerStrm = 256 << 10
	)
	ca, _, _, err := pki.GenerateCA("WAN Test CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	rec := newRecorder()
	red := &redeemer{tokens: map[string]string{"wan-token": "tgt_wan"}}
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

	wanAddr := startWANDelayProxy(t, hubLn.Addr().String(), wanRTT/2)

	e, err := Enroll(context.Background(), enrollLn.Addr().String(), "localhost",
		CertificateFingerprint(ca.Certificate()), "wan-token", &tunnelv1.NodeInfo{Hostname: "wan-node"})
	if err != nil {
		t.Fatal(err)
	}

	payload := make([]byte, bytesPerStrm)
	for i := range payload {
		payload[i] = byte((i*31 + 7) & 0xff)
	}
	wantHash := sha256.Sum256(payload)

	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = echoLn.Close() })
	go func() {
		for {
			c, err := echoLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()

	agent := NewAgent(AgentConfig{
		Address:           wanAddr,
		ServerName:        "localhost",
		CA:                e.CA,
		Certs:             NewMemoryCertStore(e.Cert),
		Node:              func() *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{Hostname: "wan-node"} },
		heartbeatInterval: 10 * time.Second,
		Handler:           make(controls, 16),
		Dial: func(ctx context.Context, _ string, _ uint32) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", echoLn.Addr().String())
		},
		Logger: quiet,
	})
	actx, acancel := context.WithCancel(context.Background())
	adone := make(chan struct{})
	go func() { _ = agent.Run(actx); close(adone) }()
	t.Cleanup(func() { acancel(); <-adone })

	waitFor(t, rec.connected, "agent connected over WAN proxy")

	ctlCert, err := ca.IssueServer([]string{"localhost"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ctlLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctlSrv := grpc.NewServer(ServerOptions(ServerTLSConfig(ctlCert, ca))...)
	(&ControlServer{Nodes: hub, Logger: quiet}).Register(ctlSrv)
	go func() { _ = ctlSrv.Serve(ctlLn) }()
	t.Cleanup(ctlSrv.Stop)

	clientCert, err := ca.IssuePlatformClient("control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ctlClient, err := NewControlClient(ctlLn.Addr().String(), "localhost", clientCert, ca)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ctlClient.Close() })

	var wg sync.WaitGroup
	errCh := make(chan error, numStreams)
	for i := range numStreams {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			var (
				conn net.Conn
				err  error
			)
			if idx%2 == 0 {
				conn, err = hub.OpenStream(ctx, e.NodeID, "ins_wan", 8080)
			} else {
				conn, err = ctlClient.OpenStream(ctx, e.NodeID, "ins_wan", 8080)
			}
			if err != nil {
				errCh <- fmt.Errorf("stream %d open: %w", idx, err)
				return
			}
			defer func() { _ = conn.Close() }()

			writeDone := make(chan error, 1)
			go func() {
				_, werr := conn.Write(payload)
				writeDone <- werr
			}()
			got := make([]byte, bytesPerStrm)
			if _, rerr := io.ReadFull(conn, got); rerr != nil {
				errCh <- fmt.Errorf("stream %d read: %w", idx, rerr)
				return
			}
			if werr := <-writeDone; werr != nil {
				errCh <- fmt.Errorf("stream %d write: %w", idx, werr)
				return
			}
			if h := sha256.Sum256(got); !bytes.Equal(h[:], wantHash[:]) {
				errCh <- fmt.Errorf("stream %d payload checksum mismatch", idx)
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestWANDelayProxyFullQueueMidStreamCloseNoHangOrLeak(t *testing.T) {
	t.Run("pump exits cleanly when consumer errors while queue is full", func(t *testing.T) {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
		baseGoroutines := runtime.NumGoroutine()

		srcClient, srcProxy := net.Pipe()
		dstProxy, dstServer := net.Pipe()
		defer func() {
			_ = srcClient.Close()
			_ = dstServer.Close()
		}()

		pumpDone := make(chan struct{})
		go func() {
			defer close(pumpDone)
			pumpDelayed(context.Background(), dstProxy, srcProxy, 40*time.Millisecond, 1)
		}()

		// Packet 1 is dequeued by the slow consumer; packet 2 fills queueSize=1;
		// packet 3 blocks the producer on ch <- ...
		payload := []byte("0123456789abcdef")
		for i := range 3 {
			if err := srcClient.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := srcClient.Write(payload); err != nil {
				t.Fatalf("setup write %d: %v", i, err)
			}
		}

		// A 4th write blocks because the producer is stuck sending packet 3 into full ch.
		if err := srcClient.SetWriteDeadline(time.Time{}); err != nil {
			t.Fatal(err)
		}
		writeErrCh := make(chan error, 1)
		go func() {
			_, err := srcClient.Write(payload)
			writeErrCh <- err
		}()

		// Mid-stream close on dst forces consumer's dst.Write to fail while ch is full.
		_ = dstServer.Close()

		select {
		case <-pumpDone:
		case <-time.After(2 * time.Second):
			t.Fatal("pumpDelayed deadlocked when consumer exited with full queue")
		}
		select {
		case err := <-writeErrCh:
			if err == nil {
				t.Fatal("expected blocked writer to fail after mid-stream close")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("blocked writer did not unblock after mid-stream close")
		}

		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			runtime.GC()
			if runtime.NumGoroutine() <= baseGoroutines+2 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("goroutine leak after pump exit: got %d, baseline %d", runtime.NumGoroutine(), baseGoroutines)
	})

	t.Run("tcp proxy small queue slow consumer mid-stream close", func(t *testing.T) {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
		baseGoroutines := runtime.NumGoroutine()

		targetLn, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = targetLn.Close() }()

		targetAccepted := make(chan *net.TCPConn, 1)
		go func() {
			c, err := targetLn.Accept()
			if err != nil {
				return
			}
			targetAccepted <- c.(*net.TCPConn)
		}()

		proxyAddr, stopProxy := startWANDelayProxyWithQueue(t, targetLn.Addr().String(), 40*time.Millisecond, 2)
		client, err := net.DialTimeout("tcp", proxyAddr, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = client.Close() }()

		var targetConn *net.TCPConn
		select {
		case targetConn = <-targetAccepted:
		case <-time.After(2 * time.Second):
			t.Fatal("target did not accept proxy connection")
		}

		// Continuously stream chunks to guarantee the small 2-slot queue fills while
		// the slow consumer is sleeping on the initial delay.
		writerDone := make(chan struct{})
		go func() {
			defer close(writerDone)
			chunk := make([]byte, 32<<10)
			for {
				_ = client.SetWriteDeadline(time.Now().Add(2 * time.Second))
				if _, werr := client.Write(chunk); werr != nil {
					return
				}
			}
		}()

		time.Sleep(15 * time.Millisecond)
		// Send TCP RST mid-stream so dst.Write fails promptly while queue is full.
		_ = targetConn.SetLinger(0)
		_ = targetConn.Close()

		select {
		case <-writerDone:
		case <-time.After(2 * time.Second):
			t.Fatal("client writer hung after mid-stream target close")
		}

		stopDone := make(chan struct{})
		go func() {
			defer close(stopDone)
			stopProxy()
		}()
		select {
		case <-stopDone:
		case <-time.After(2 * time.Second):
			t.Fatal("WAN delay proxy cleanup hung after mid-stream close")
		}

		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			runtime.GC()
			if runtime.NumGoroutine() <= baseGoroutines+3 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("goroutine leak after proxy shutdown: got %d, baseline %d", runtime.NumGoroutine(), baseGoroutines)
	})
}
