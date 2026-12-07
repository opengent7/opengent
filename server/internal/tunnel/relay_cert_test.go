package tunnel

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"

	"github.com/opengent7/opengent/server/internal/pki"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func relayCert(t *testing.T, ca *pki.CA) tls.Certificate {
	t.Helper()
	key, _, err := pki.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := pki.NewCSR(key, "localhost")
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.SignRelay(csr, "hk-1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{leaf.Raw, ca.Certificate().Raw}, PrivateKey: key, Leaf: leaf}
}

func TestHubRejectsRelayCertificate(t *testing.T) {
	p := startPlatform(t)
	cert := relayCert(t, p.ca)
	pool := x509.NewCertPool()
	pool.AddCert(p.ca.Certificate())
	cc, err := grpc.NewClient(p.hubAddr, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: pool, ServerName: "localhost", Certificates: []tls.Certificate{cert},
	})))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cc.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := tunnelv1.NewTunnelServiceClient(cc).Connect(ctx)
	if err == nil {
		_ = stream.Send(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Hello{Hello: &tunnelv1.Hello{}}})
		_, err = stream.Recv()
	}
	if err == nil {
		t.Fatal("hub must reject a relay certificate")
	}

	pctx := peer.NewContext(context.Background(), &peer.Peer{AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{
		VerifiedChains: [][]*x509.Certificate{{cert.Leaf, p.ca.Certificate()}},
	}}})
	if _, _, _, err := peerIdentity(pctx); err == nil {
		t.Fatal("peerIdentity must not accept a relay certificate")
	}
	if err := platformPeer(pctx); err == nil {
		t.Fatal("NodeControlService must not accept a relay certificate")
	}
}

func TestPinnedTLSConfigRejectsRelayCertificate(t *testing.T) {
	p := startPlatform(t)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{relayCert(t, p.ca)}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _ = c.(*tls.Conn).Handshake(); _ = c.Close() }()
		}
	}()
	for _, name := range []string{"localhost", "tunnel.example.com", "hk-1"} {
		raw, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		if err := tls.Client(raw, PinnedTLSConfig(name, p.fp)).Handshake(); err == nil {
			t.Fatalf("pinned TLS for %q must reject the relay certificate", name)
		}
		_ = raw.Close()
	}
}
