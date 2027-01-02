package runtimeagent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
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

func startSelfSignedRuntimeTLSServer(t *testing.T, cert *tls.Certificate, handler http.Handler) (string, *atomic.Int64, func()) {
	t.Helper()
	var handshakes atomic.Int64
	var connsMu sync.Mutex
	conns := make(map[net.Conn]struct{})
	rawLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tlsLis := tls.NewListener(rawLis, &tls.Config{
		MinVersion: tls.VersionTLS13,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			handshakes.Add(1)
			return cert, nil
		},
	})
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ConnState: func(c net.Conn, s http.ConnState) {
			connsMu.Lock()
			switch s {
			case http.StateNew:
				conns[c] = struct{}{}
			case http.StateClosed, http.StateHijacked:
				delete(conns, c)
			}
			connsMu.Unlock()
		},
	}
	go func() { _ = srv.Serve(tlsLis) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = tlsLis.Close()
	})
	dropAll := func() {
		connsMu.Lock()
		list := make([]net.Conn, 0, len(conns))
		for c := range conns {
			list = append(list, c)
		}
		connsMu.Unlock()
		for _, c := range list {
			_ = c.Close()
		}
	}
	return rawLis.Addr().String(), &handshakes, dropAll
}

func TestClientReuseConnectionsDrainsBodiesAcrossPaths(t *testing.T) {
	cert := runtimeTestCert(t, clock.Real{})
	var envStatus atomic.Int32
	envStatus.Store(http.StatusOK)
	var statusCode atomic.Int32
	statusCode.Store(http.StatusOK)

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/status", func(w http.ResponseWriter, _ *http.Request) {
		if code := int(statusCode.Load()); code != http.StatusOK {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(strings.Repeat("x", 1024)))
			return
		}
		writeJSON(w, http.StatusOK, StatusResponse{Ready: true})
	})
	mux.HandleFunc("/v1/snapshot", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"accepted":true,"note":"unread-when-out-nil"}`))
	})
	mux.HandleFunc("/v1/drain", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/v1/config", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/v1/pairing", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"pairing failed with body that must be drained"}`))
	})
	mux.HandleFunc(EnvironmentDescriptorPath, func(w http.ResponseWriter, _ *http.Request) {
		if code := int(envStatus.Load()); code != http.StatusOK {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"error":"descriptor unavailable"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"environmentId":"env_123"}`))
	})

	addr, handshakes, _ := startSelfSignedRuntimeTLSServer(t, cert, mux)
	var dials atomic.Int64
	client := &Client{
		ReuseConnections: true,
		Dial: func(ctx context.Context) (net.Conn, error) {
			dials.Add(1)
			var d net.Dialer
			return d.DialContext(ctx, "tcp", addr)
		},
	}
	t.Cleanup(client.Close)

	ctx := context.Background()
	if _, err := client.Status(ctx); err != nil {
		t.Fatalf("Status 200: %v", err)
	}
	if err := client.StartSnapshot(ctx, SnapshotRequest{}); err != nil {
		t.Fatalf("StartSnapshot 202 with body: %v", err)
	}
	if err := client.Undrain(ctx); err != nil {
		t.Fatalf("Undrain 204: %v", err)
	}
	if _, err := client.PutConfigWithResult(ctx, ConfigRequest{}); err != nil {
		t.Fatalf("PutConfig 204: %v", err)
	}
	if _, err := client.IssuePairing(ctx); err == nil {
		t.Fatal("expected IssuePairing 400 error")
	}
	statusCode.Store(http.StatusInternalServerError)
	if _, err := client.Status(ctx); err == nil {
		t.Fatal("expected Status 500 error")
	}
	statusCode.Store(http.StatusOK)
	if _, err := client.Status(ctx); err != nil {
		t.Fatalf("Status after 500 >512B body: %v", err)
	}
	envStatus.Store(http.StatusServiceUnavailable)
	if _, err := client.EnvironmentID(ctx); err == nil {
		t.Fatal("expected EnvironmentID 503 error")
	}
	envStatus.Store(http.StatusOK)
	if envID, err := client.EnvironmentID(ctx); err != nil || envID != "env_123" {
		t.Fatalf("EnvironmentID = (%q, %v), want (env_123, nil)", envID, err)
	}

	if got := dials.Load(); got != 1 {
		t.Fatalf("dials = %d, want 1 (all response bodies must be drained for keep-alive reuse)", got)
	}
	if got := handshakes.Load(); got != 1 {
		t.Fatalf("tls handshakes = %d, want 1", got)
	}
}

func TestClientReuseConnectionsPinsSPKIAndRecoversDroppedSocket(t *testing.T) {
	clk := clocktest.New(time.Now().Add(-21 * 24 * time.Hour))
	serverCert, err := pki.NewRuntimeServerCert(clk)
	if err != nil {
		t.Fatal(err)
	}
	cert1, err := serverCert.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(21 * 24 * time.Hour)
	renewedCert1, err := serverCert.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	cert2 := runtimeTestCert(t, clock.Real{})

	okMux := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, StatusResponse{Ready: true})
	})
	addr1, _, drop1 := startSelfSignedRuntimeTLSServer(t, cert1, okMux)
	addrRenewed, _, _ := startSelfSignedRuntimeTLSServer(t, renewedCert1, okMux)
	addr2, _, _ := startSelfSignedRuntimeTLSServer(t, cert2, okMux)

	var mu sync.Mutex
	targetAddr := addr1
	var dials atomic.Int64
	client := &Client{
		ReuseConnections: true,
		Dial: func(ctx context.Context) (net.Conn, error) {
			dials.Add(1)
			mu.Lock()
			addr := targetAddr
			mu.Unlock()
			var d net.Dialer
			return d.DialContext(ctx, "tcp", addr)
		},
	}
	t.Cleanup(client.Close)

	ctx := context.Background()
	if _, err := client.Status(ctx); err != nil {
		t.Fatalf("initial Status: %v", err)
	}
	if _, err := client.Status(ctx); err != nil {
		t.Fatalf("keep-alive Status: %v", err)
	}
	if dials.Load() != 1 {
		t.Fatalf("dials = %d, want 1", dials.Load())
	}

	drop1()
	if _, err := client.Status(ctx); err != nil {
		t.Fatalf("Status recovery after dropped keep-alive socket: %v", err)
	}
	if dials.Load() != 2 {
		t.Fatalf("dials after recovery = %d, want 2", dials.Load())
	}

	client.CloseIdleConnections()
	mu.Lock()
	targetAddr = addrRenewed
	mu.Unlock()
	if _, err := client.Status(ctx); err != nil {
		t.Fatalf("Status against renewed cert with same SPKI: %v", err)
	}

	client.CloseIdleConnections()
	mu.Lock()
	targetAddr = addr2
	mu.Unlock()
	for i := range 2 {
		_, err := client.Status(ctx)
		if err == nil || !strings.Contains(err.Error(), "runtime server key changed") {
			t.Fatalf("attempt %d against swapped SPKI: got %v, want runtime server key changed", i, err)
		}
	}

	mu.Lock()
	targetAddr = addr1
	mu.Unlock()
	if _, err := client.Status(ctx); err != nil {
		t.Fatalf("Status after returning to pinned SPKI: %v", err)
	}
}

func TestClientCloseWhileInFlightReleasesSocketWithoutAbortingRPC(t *testing.T) {
	var nilClient *Client
	nilClient.CloseIdleConnections()
	nilClient.Close()

	cert := runtimeTestCert(t, clock.Real{})
	inHandler := make(chan struct{}, 1)
	releaseHandler := make(chan struct{})
	var activeConns atomic.Int64

	rawLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tlsLis := tls.NewListener(rawLis, &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{*cert},
	})
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			select {
			case inHandler <- struct{}{}:
			default:
			}
			<-releaseHandler
			writeJSON(w, http.StatusOK, StatusResponse{Ready: true})
		}),
		ReadHeaderTimeout: 10 * time.Second,
		ConnState: func(_ net.Conn, s http.ConnState) {
			switch s {
			case http.StateNew:
				activeConns.Add(1)
			case http.StateClosed, http.StateHijacked:
				activeConns.Add(-1)
			}
		},
	}
	go func() { _ = srv.Serve(tlsLis) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = tlsLis.Close()
	})

	client := &Client{
		ReuseConnections: true,
		Dial: func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", rawLis.Addr().String())
		},
	}

	errCh := make(chan error, 1)
	go func() {
		_, err := client.Status(context.Background())
		errCh <- err
	}()
	select {
	case <-inHandler:
	case <-time.After(2 * time.Second):
		t.Fatal("RPC did not enter handler")
	}

	client.Close()
	close(releaseHandler)

	if err := <-errCh; err != nil {
		t.Fatalf("in-flight RPC failed after Close: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for activeConns.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("closed client leaked %d idle connection(s)", activeConns.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}

	var wg sync.WaitGroup
	var fastErr atomic.Int64
	fastSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.Copy(io.Discard, strings.NewReader(""))
		writeJSON(w, http.StatusOK, StatusResponse{Ready: true})
	}))
	defer fastSrv.Close()
	raceClient := &Client{
		ReuseConnections: true,
		Cert:             fastSrv.TLS.Certificates[0],
		Dial: func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", fastSrv.Listener.Addr().String())
		},
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				if _, err := raceClient.Status(context.Background()); err != nil {
					fastErr.Add(1)
				}
				raceClient.CloseIdleConnections()
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 10 {
			raceClient.Close()
		}
	}()
	wg.Wait()
	if got := fastErr.Load(); got != 0 {
		t.Fatalf("concurrent Status/Close errors = %d, want 0", got)
	}
}

func TestClientBoundedDrainDoesNotHangOnStalledChunkedResponses(t *testing.T) {
	cert := runtimeTestCert(t, clock.Real{})

	t.Run("StartSnapshot_out_nil_stalled_chunked", func(t *testing.T) {
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })

		var dials atomic.Int64
		mux := http.NewServeMux()
		mux.HandleFunc("/v1/snapshot", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte("partial-chunk"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case <-release:
			case <-r.Context().Done():
			}
		})
		mux.HandleFunc("/v1/status", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, StatusResponse{Ready: true})
		})
		addr, _, _ := startSelfSignedRuntimeTLSServer(t, cert, mux)

		client := &Client{
			ReuseConnections: true,
			drainTimeout:     80 * time.Millisecond,
			Dial: func(ctx context.Context) (net.Conn, error) {
				dials.Add(1)
				var d net.Dialer
				return d.DialContext(ctx, "tcp", addr)
			},
		}
		t.Cleanup(client.Close)

		start := time.Now()
		if err := client.StartSnapshot(context.Background(), SnapshotRequest{}); err != nil {
			t.Fatalf("StartSnapshot on stalled chunked server: %v", err)
		}
		if elapsed := time.Since(start); elapsed > 600*time.Millisecond {
			t.Fatalf("StartSnapshot hung during optional body drain: took %v", elapsed)
		}
		if _, err := client.Status(context.Background()); err != nil {
			t.Fatalf("Status after stalled drain recovery: %v", err)
		}
		if got := dials.Load(); got != 2 {
			t.Fatalf("dials = %d, want 2 (stalled connection must not be reused)", got)
		}
	})

	t.Run("EnvironmentID_error_stalled_chunked", func(t *testing.T) {
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })

		mux := http.NewServeMux()
		mux.HandleFunc(EnvironmentDescriptorPath, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("stalled-error-body"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case <-release:
			case <-r.Context().Done():
			}
		})
		addr, _, _ := startSelfSignedRuntimeTLSServer(t, cert, mux)

		client := &Client{
			ReuseConnections: true,
			drainTimeout:     80 * time.Millisecond,
			Dial: func(ctx context.Context) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "tcp", addr)
			},
		}
		t.Cleanup(client.Close)

		start := time.Now()
		_, err := client.EnvironmentID(context.Background())
		elapsed := time.Since(start)
		var derr *DescriptorError
		if !errors.As(err, &derr) || derr.Category != "status" || derr.Status != http.StatusServiceUnavailable {
			t.Fatalf("EnvironmentID err = %v, want status 503 DescriptorError", err)
		}
		if elapsed > 600*time.Millisecond {
			t.Fatalf("EnvironmentID hung during error body drain: took %v", elapsed)
		}
	})

	t.Run("NoReuseConnections_and_ConnectionClose_skip_drain_immediately", func(t *testing.T) {
		for _, tc := range []struct {
			name             string
			reuseConnections bool
			closeHeader      bool
		}{
			{name: "reuse_disabled", reuseConnections: false, closeHeader: false},
			{name: "response_connection_close", reuseConnections: true, closeHeader: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				release := make(chan struct{})
				t.Cleanup(func() { close(release) })

				mux := http.NewServeMux()
				mux.HandleFunc("/v1/snapshot", func(w http.ResponseWriter, r *http.Request) {
					if tc.closeHeader {
						w.Header().Set("Connection", "close")
					}
					w.WriteHeader(http.StatusAccepted)
					_, _ = w.Write([]byte("partial-chunk"))
					if f, ok := w.(http.Flusher); ok {
						f.Flush()
					}
					select {
					case <-release:
					case <-r.Context().Done():
					}
				})
				addr, _, _ := startSelfSignedRuntimeTLSServer(t, cert, mux)

				client := &Client{
					ReuseConnections: tc.reuseConnections,
					drainTimeout:     2 * time.Second,
					Dial: func(ctx context.Context) (net.Conn, error) {
						var d net.Dialer
						return d.DialContext(ctx, "tcp", addr)
					},
				}
				t.Cleanup(client.Close)

				start := time.Now()
				if err := client.StartSnapshot(context.Background(), SnapshotRequest{}); err != nil {
					t.Fatalf("StartSnapshot: %v", err)
				}
				if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
					t.Fatalf("expected immediate return without draining, took %v", elapsed)
				}
			})
		}
	})
}
