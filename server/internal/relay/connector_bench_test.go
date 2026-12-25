package relay

import (
	"context"
	"encoding/pem"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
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

type benchRelayServer struct {
	relayv1.UnimplementedRelayServiceServer
	opens   chan *relayv1.RelayMessage
	payload []byte
}

func (s *benchRelayServer) Connect(cs grpc.BidiStreamingServer[relayv1.ConnectorMessage, relayv1.RelayMessage]) error {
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

func (s *benchRelayServer) OpenData(ds grpc.BidiStreamingServer[tunnelv1.DataFrame, tunnelv1.DataFrame]) error {
	first, err := ds.Recv()
	if err != nil {
		return err
	}
	id := first.GetStreamId()
	data := s.payload
	for len(data) > 0 {
		n := min(len(data), stream.MaxChunk)
		if err := ds.Send(&tunnelv1.DataFrame{StreamId: id, Data: data[:n]}); err != nil {
			return err
		}
		data = data[n:]
	}
	if err := ds.Send(&tunnelv1.DataFrame{StreamId: id, Fin: true}); err != nil {
		return err
	}
	for {
		f, err := ds.Recv()
		if err != nil || f.GetFin() {
			return nil
		}
	}
}

func initBenchCertStore(tb testing.TB, ca *pki.CA, name string) *CertStore {
	tb.Helper()
	dir := tb.TempDir()
	key, keyPEM, err := pki.NewKey()
	if err != nil {
		tb.Fatal(err)
	}
	csr, err := pki.NewCSR(key, "relay")
	if err != nil {
		tb.Fatal(err)
	}
	cert, err := ca.SignRelay(csr, name, 24*time.Hour)
	if err != nil {
		tb.Fatal(err)
	}
	certFile := filepath.Join(dir, "relay.pem")
	keyFile := filepath.Join(dir, "relay-key.pem")
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}), 0o600); err != nil {
		tb.Fatal(err)
	}
	cs, err := LoadCertStore(certFile, keyFile, ca.Certificate(), time.Now())
	if err != nil {
		tb.Fatal(err)
	}
	return cs
}

func BenchmarkConnectorServeOpen_1MiB(b *testing.B) {
	b.Cleanup(stream.SetDrainGraceForTest(20 * time.Millisecond))
	ca, _, _, err := pki.GenerateCA("Bench CA", clock.Real{})
	if err != nil {
		b.Fatal(err)
	}
	certs := initBenchCertStore(b, ca, "hk-1")

	const payloadSize = 1 << 20
	payload := make([]byte, payloadSize)
	for i := range payload {
		payload[i] = byte(i)
	}
	srv := &benchRelayServer{
		opens:   make(chan *relayv1.RelayMessage, 16),
		payload: payload,
	}
	gs := grpc.NewServer(
		grpc.Creds(credentials.NewTLS(ConnectorTLSConfig(certs, ca.Certificate()))),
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

	hubLn := NewListener("hub")
	credLn := NewListener("credential")
	b.Cleanup(func() {
		_ = hubLn.Close()
		_ = credLn.Close()
	})

	peer := Peer{Name: "hk-1", Addr: ln.Addr().String(), SPKISHA256: pki.SPKIFingerprint(certs.Leaf())}
	c, err := NewConnector(ConnectorConfig{
		Peers:              []Peer{peer},
		ConnectionsPerPeer: 1,
		MaxStreams:         256,
		CA:                 ca,
		Hub:                hubLn,
		Credential:         credLn,
		DrainGrace:         50 * time.Millisecond,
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

	for _, tc := range []struct {
		name string
		svc  relayv1.Service
		ln   *Listener
	}{
		{"hub", relayv1.Service_SERVICE_HUB, hubLn},
		{"credential", relayv1.Service_SERVICE_CREDENTIAL, credLn},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(payloadSize)
			b.ReportAllocs()
			readBuf := make([]byte, 32<<10)
			b.ResetTimer()
			for i := range b.N {
				srv.opens <- &relayv1.RelayMessage{
					Payload: &relayv1.RelayMessage_Open{
						Open: &relayv1.Open{
							StreamId:   tc.name + "-" + strconv.Itoa(i),
							Service:    tc.svc,
							ClientAddr: "198.51.100.7:4242",
						},
					},
				}
				conn, err := tc.ln.Accept()
				if err != nil {
					b.Fatal(err)
				}
				var total int64
				for {
					n, rerr := conn.Read(readBuf)
					total += int64(n)
					if rerr == io.EOF {
						break
					}
					if rerr != nil {
						b.Fatal(rerr)
					}
				}
				_ = conn.Close()
				if total != payloadSize {
					b.Fatalf("got %d bytes, want %d", total, payloadSize)
				}
			}
		})
	}
}
