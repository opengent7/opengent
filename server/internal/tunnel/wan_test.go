package tunnel

import (
	"bytes"
	"context"
	"crypto/sha256"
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
