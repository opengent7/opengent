package runtimeagent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pki"
)

func runtimeTestCert(t *testing.T, clk clock.Clock) *tls.Certificate {
	t.Helper()
	server, err := pki.NewRuntimeServerCert(clk)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := server.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func TestRuntimeRejectsInvalidServerCertificates(t *testing.T) {
	leaf := runtimeTestCert(t, clock.Real{}).Leaf
	expired := runtimeTestCert(t, clocktest.New(time.Now().Add(-31*24*time.Hour))).Leaf
	future := runtimeTestCert(t, clocktest.New(time.Now().Add(time.Hour))).Leaf
	clientOnly, invalidSignature := *leaf, *leaf
	clientOnly.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	invalidSignature.Signature = nil
	var peer runtimePeer
	verify := pki.PinnedClientTLSConfig("", peer.trustAnchor).VerifyConnection
	for name, chain := range map[string][]*x509.Certificate{
		"expired":           {expired},
		"not yet valid":     {future},
		"empty":             nil,
		"extra":             {leaf, leaf},
		"client only":       {&clientOnly},
		"invalid signature": {&invalidSignature},
	} {
		if err := verify(tls.ConnectionState{PeerCertificates: chain}); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	if err := verify(tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}}); err != nil || peer.first.Load() != nil {
		t.Fatalf("verification must leave the key unbound until the handshake completes: %v", err)
	}
}

func TestClientRejectsExpiredLegacyRuntime(t *testing.T) {
	clk := clocktest.New(time.Now().Add(-31 * 24 * time.Hour))
	fixed := runtimeTestCert(t, clk)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("request reached legacy runtime with an expired certificate")
	}))
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{*fixed}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	client := &Client{Dial: func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}}
	_, err := client.Status(t.Context())
	var invalid x509.CertificateInvalidError
	if !errors.As(err, &invalid) || invalid.Reason != x509.Expired {
		t.Fatalf("expected expiry rejection on first connection, got %v", err)
	}
}

func TestClientPinsRuntimeKeyAcrossControlRequests(t *testing.T) {
	clk := clocktest.New(time.Now().Add(-21 * 24 * time.Hour))
	server, err := pki.NewRuntimeServerCert(clk)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := server.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(21 * 24 * time.Hour)
	renewed, err := server.GetCertificate(nil)
	if err != nil || renewed.Leaf.SerialNumber.Cmp(cert.Leaf.SerialNumber) == 0 || !renewed.Leaf.NotAfter.After(cert.Leaf.NotAfter) {
		t.Fatalf("runtime certificate failed to renew: %v", err)
	}
	serve := func(cert *tls.Certificate) string {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{*cert}}
		srv.StartTLS()
		t.Cleanup(srv.Close)
		return srv.Listener.Addr().String()
	}
	first, second := serve(cert), serve(runtimeTestCert(t, clock.Real{}))
	rotated := serve(renewed)
	addr := first
	client := &Client{Dial: func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}}
	for _, tc := range []struct {
		addr   string
		wantOK bool
	}{{first, true}, {first, true}, {rotated, true}, {second, false}, {first, true}} {
		addr = tc.addr
		if _, err := client.PutConfigWithResult(t.Context(), ConfigRequest{}); (err == nil) != tc.wantOK {
			t.Fatalf("unexpected result for control connection, want success=%v, err=%v", tc.wantOK, err)
		}
	}
}

func TestClientUsesCallerContext(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(started)
		<-release
	}))
	defer server.Close()
	defer close(release)

	client := &Client{
		Dial: func(ctx context.Context) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
		},
		Cert: server.TLS.Certificates[0],
	}
	if timeout := client.http().Timeout; timeout != 0 {
		t.Fatalf("client must rely on the caller context, got an internal timeout of %s", timeout)
	}
	if tr, ok := client.http().Transport.(*http.Transport); !ok || tr.ResponseHeaderTimeout != 0 {
		t.Fatalf("client transport must not set global ResponseHeaderTimeout, got %v", tr.ResponseHeaderTimeout)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := client.PutCapabilities(ctx, Capabilities{})
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("request did not reach the server in time")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("PutCapabilities must stop when the caller cancels, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("PutCapabilities did not stop when the caller canceled")
	}
}

func TestPutConfigMapsStaleConflict(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "stale runtime configuration"})
	}))
	defer server.Close()
	client := &Client{
		Dial: func(ctx context.Context) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
		},
		Cert: server.TLS.Certificates[0],
	}
	_, err := client.PutConfigWithResult(context.Background(), ConfigRequest{})
	if !errors.Is(err, ErrStaleConfiguration) {
		t.Fatalf("stale config conflict must be recognizable, got %v", err)
	}
}

func TestPutConfigWithResultAccepts200TimingsAndLegacy204(t *testing.T) {
	ms := func(v int64) *int64 { return &v }
	t.Run("200 with timings", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, SyncResult{
				Timings: &ConfigureTimings{ACPInstallMS: ms(12), ScrubMS: ms(0), TotalMS: ms(25)},
			})
		}))
		defer server.Close()
		client := &Client{
			Dial: func(ctx context.Context) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
			},
			Cert: server.TLS.Certificates[0],
		}
		res, err := client.PutConfigWithResult(context.Background(), ConfigRequest{})
		if err != nil {
			t.Fatalf("PutConfigWithResult: %v", err)
		}
		if res.Timings == nil || res.Timings.ACPInstallMS == nil || *res.Timings.ACPInstallMS != 12 ||
			res.Timings.ScrubMS == nil || *res.Timings.ScrubMS != 0 ||
			res.Timings.TotalMS == nil || *res.Timings.TotalMS != 25 ||
			res.Timings.CLIOverrideMS != nil {
			t.Fatalf("unexpected timings: %+v", res.Timings)
		}
	})
	t.Run("legacy 204", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		defer server.Close()
		client := &Client{
			Dial: func(ctx context.Context) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
			},
			Cert: server.TLS.Certificates[0],
		}
		res, err := client.PutConfigWithResult(context.Background(), ConfigRequest{})
		if err != nil {
			t.Fatalf("PutConfigWithResult legacy 204: %v", err)
		}
		if res.Timings != nil {
			t.Fatalf("expected nil timings for 204, got %+v", res.Timings)
		}
	})
}
