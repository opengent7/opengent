package gateway

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testSelfSignedCert(t *testing.T, cn string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

type genTestStreams struct {
	addr     string
	gen      atomic.Value
	dialCnt  atomic.Int32
	blockCh  chan struct{}
	enterCh  chan struct{}
	blockRun atomic.Bool
}

func (s *genTestStreams) StreamGeneration(string) string {
	v, _ := s.gen.Load().(string)
	return v
}

func (s *genTestStreams) OpenStream(ctx context.Context, _, _ string, _ uint32) (net.Conn, error) {
	s.dialCnt.Add(1)
	if s.blockRun.CompareAndSwap(true, false) {
		close(s.enterCh)
		select {
		case <-s.blockCh:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return (&net.Dialer{}).DialContext(ctx, "tcp", s.addr)
}

func TestInstanceProxyTLS13ResumptionAndGenerationIsolation(t *testing.T) {
	serverCert := testSelfSignedCert(t, "runtime-server")
	clientCert1 := testSelfSignedCert(t, "platform-client-1")
	clientCert2 := testSelfSignedCert(t, "platform-client-2")

	var (
		hsMu    sync.Mutex
		resumed []bool
	)
	tlsSrvCfg := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCert},
		ClientAuth:   tls.RequireAnyClientCert,
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", tlsSrvCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hsMu.Lock()
			resumed = append(resumed, r.TLS != nil && r.TLS.DidResume)
			hsMu.Unlock()
			w.Header().Set("Connection", "close")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	streams := &genTestStreams{addr: ln.Addr().String()}
	streams.gen.Store("gen-1")

	var activeCert atomic.Pointer[tls.Certificate]
	activeCert.Store(&clientCert1)

	proxy := NewInstanceProxy(InstanceOptions{
		Logger:               slog.New(slog.NewTextHandler(io.Discard, nil)),
		EnvDomain:            ".env.example",
		Streams:              streams,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return activeCert.Load(), nil },
	}).(*instanceProxy)

	route := Route{InstanceID: "ins_01m905xemfyzgvfw5b4q8gkjhz", NodeID: "nod_1"}
	doReq := func() {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "https://ins_01m905xemfyzgvfw5b4q8gkjhz/ping", nil)
		req = req.WithContext(context.WithValue(req.Context(), routeKey{}, route))
		resp, err := proxy.roundTrip(req)
		if err != nil {
			t.Fatalf("roundTrip: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}

	doReq()
	doReq()
	hsMu.Lock()
	if len(resumed) != 2 || resumed[0] || !resumed[1] {
		hsMu.Unlock()
		t.Fatalf("expected [false, true] for same-gen resumption, got %v", resumed)
	}
	hsMu.Unlock()

	streams.gen.Store("gen-2")
	doReq()
	doReq()
	hsMu.Lock()
	if len(resumed) != 4 || resumed[2] || !resumed[3] {
		hsMu.Unlock()
		t.Fatalf("expected [false, true] after tunnel generation bump, got %v", resumed[2:])
	}
	hsMu.Unlock()

	activeCert.Store(&clientCert2)
	doReq()
	hsMu.Lock()
	if len(resumed) != 5 || resumed[4] {
		hsMu.Unlock()
		t.Fatalf("expected DidResume=false after client cert rotation, got %v", resumed)
	}
	hsMu.Unlock()

	proxy.InvalidateInstance(route.InstanceID)

	t.Run("mid_handshake_client_cert_rotation_aborts_stale_dial", func(t *testing.T) {
		blockedStreams := &genTestStreams{
			addr:    ln.Addr().String(),
			blockCh: make(chan struct{}),
			enterCh: make(chan struct{}),
		}
		blockedStreams.gen.Store("gen-cert-rot")
		blockedStreams.blockRun.Store(true)

		var rotCert atomic.Pointer[tls.Certificate]
		rotCert.Store(&clientCert1)
		rotProxy := NewInstanceProxy(InstanceOptions{
			Logger:               slog.New(slog.NewTextHandler(io.Discard, nil)),
			EnvDomain:            ".env.example",
			Streams:              blockedStreams,
			GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return rotCert.Load(), nil },
		}).(*instanceProxy)

		pool := rotProxy.poolFor(route)
		errCh := make(chan error, 1)
		go func() {
			ctx := context.WithValue(context.Background(), routeKey{}, route)
			conn, dialErr := rotProxy.dialWithPool(ctx, pool, "tcp", route.InstanceID)
			if conn != nil {
				_ = conn.Close()
			}
			errCh <- dialErr
		}()

		<-blockedStreams.enterCh
		rotCert.Store(&clientCert2)
		close(blockedStreams.blockCh)

		if dialErr := <-errCh; !errors.Is(dialErr, errTransportGenerationInvalidated) {
			t.Fatalf("expected errTransportGenerationInvalidated on mid-flight cert rotation, got %v", dialErr)
		}
	})
	doReq()
	hsMu.Lock()
	if len(resumed) != 6 || resumed[5] {
		hsMu.Unlock()
		t.Fatalf("expected DidResume=false after InvalidateInstance, got %v", resumed)
	}
	hsMu.Unlock()

	streams.blockCh = make(chan struct{})
	streams.enterCh = make(chan struct{})
	streams.blockRun.Store(true)
	errCh := make(chan error, 1)
	go func() {
		req := httptest.NewRequest(http.MethodGet, "https://ins_01m905xemfyzgvfw5b4q8gkjhz/slow", nil)
		req = req.WithContext(context.WithValue(req.Context(), routeKey{}, route))
		_, rerr := proxy.roundTrip(req)
		errCh <- rerr
	}()
	<-streams.enterCh
	proxy.InvalidateInstance(route.InstanceID)
	close(streams.blockCh)
	if rerr := <-errCh; !errors.Is(rerr, errTransportGenerationInvalidated) {
		t.Fatalf("expected errTransportGenerationInvalidated for invalidated in-flight dial, got %v", rerr)
	}

	streams.gen.Store("gen-3")
	streams.blockCh = make(chan struct{})
	streams.enterCh = make(chan struct{})
	streams.blockRun.Store(true)
	errCh2 := make(chan error, 1)
	go func() {
		req := httptest.NewRequest(http.MethodGet, "https://ins_01m905xemfyzgvfw5b4q8gkjhz/mid-gen", nil)
		req = req.WithContext(context.WithValue(req.Context(), routeKey{}, route))
		_, rerr := proxy.roundTrip(req)
		errCh2 <- rerr
	}()
	<-streams.enterCh
	streams.gen.Store("gen-4")
	close(streams.blockCh)
	if rerr := <-errCh2; !errors.Is(rerr, errTransportGenerationInvalidated) {
		t.Fatalf("expected errTransportGenerationInvalidated when tunnel gen changes mid-dial, got %v", rerr)
	}
}

func TestInstanceProxyKeepAliveReuseAndPeerIsolation(t *testing.T) {
	serverCert := testSelfSignedCert(t, "runtime-server")
	clientCert := testSelfSignedCert(t, "platform-client")

	var (
		hsMu    sync.Mutex
		resumed []bool
	)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCert},
		ClientAuth:   tls.RequireAnyClientCert,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hsMu.Lock()
			resumed = append(resumed, r.TLS != nil && r.TLS.DidResume)
			hsMu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	streams := &genTestStreams{addr: ln.Addr().String()}
	streams.gen.Store("gen-keepalive")

	proxy := NewInstanceProxy(InstanceOptions{
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		EnvDomain:  ".env.example",
		Streams:    streams,
		ClientCert: clientCert,
	}).(*instanceProxy)

	route := Route{InstanceID: "ins_01m905xemfyzgvfw5b4q8gkjhz", NodeID: "nod_1"}
	doReq := func() {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "https://ins_01m905xemfyzgvfw5b4q8gkjhz/ka", nil)
		req = req.WithContext(context.WithValue(req.Context(), routeKey{}, route))
		resp, err := proxy.roundTrip(req)
		if err != nil {
			t.Fatalf("roundTrip: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}

	doReq()
	doReq()
	if got := streams.dialCnt.Load(); got != 1 {
		t.Fatalf("expected HTTP/1.1 keep-alive to reuse single dial on same generation, got %d dials", got)
	}

	streams.gen.Store("")
	beforePeer := streams.dialCnt.Load()
	hsMu.Lock()
	resumed = nil
	hsMu.Unlock()
	doReq()
	doReq()
	if got := streams.dialCnt.Load() - beforePeer; got != 2 {
		t.Fatalf("expected peer route (empty gen) to disable keep-alive reuse, got %d dials", got)
	}
	hsMu.Lock()
	if len(resumed) != 2 || resumed[0] || resumed[1] {
		hsMu.Unlock()
		t.Fatalf("expected peer route to disable TLS resumption, got %v", resumed)
	}
	hsMu.Unlock()
}

func TestInstanceTransportPoolsBoundToRun(t *testing.T) {
	proxy := NewInstanceProxy(InstanceOptions{}).(*instanceProxy)
	route := Route{InstanceID: "ins_a", Run: RunGeneration{RuntimeID: "runtime_a"}}
	old := proxy.poolFor(route)
	current := route
	current.Run.PolicyGeneration++
	fresh := proxy.poolFor(current)
	if old == fresh || old.serverName == fresh.serverName || proxy.verifyPoolGeneration(old, current) {
		t.Fatal("two runtime generations shared a connection pool")
	}
	if proxy.poolFor(route) != old || proxy.poolFor(current) != fresh || fresh.invalidated.Load() {
		t.Fatal("a late request with the prior generation evicted the current connection pool")
	}
	proxy.InvalidateInstance(route.InstanceID)
	if !old.invalidated.Load() || !fresh.invalidated.Load() {
		t.Fatal("instance invalidation missed one of the runtime generations")
	}
}
