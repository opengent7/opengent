package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

type previewResumptionBackend struct {
	addr     string
	mu       sync.Mutex
	resumed  []bool
	snis     []string
	closeHdr atomic.Bool
}

func startPreviewResumptionBackend(t *testing.T, serverCert tls.Certificate) *previewResumptionBackend {
	t.Helper()
	b := &previewResumptionBackend{}
	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tlsLn := tls.NewListener(rawLn, &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCert},
		ClientAuth:   tls.RequireAnyClientCert,
		NextProtos:   []string{runtimeagent.PreviewALPN},
	})
	recLn := &recordingHandshakeListener{Listener: tlsLn, onHandshake: func(cs tls.ConnectionState) {
		b.mu.Lock()
		b.resumed = append(b.resumed, cs.DidResume)
		b.snis = append(b.snis, cs.ServerName)
		b.mu.Unlock()
	}}
	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if b.closeHdr.Load() {
				w.Header().Set("Connection", "close")
			}
			w.Header().Set("X-Preview-Host", r.Host)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}),
	}
	go func() { _ = srv.Serve(recLn) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = tlsLn.Close()
	})
	b.addr = rawLn.Addr().String()
	return b
}

type recordingHandshakeListener struct {
	net.Listener
	onHandshake func(tls.ConnectionState)
}

func (l *recordingHandshakeListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if tc, ok := c.(*tls.Conn); ok {
			if err := tc.Handshake(); err != nil {
				_ = c.Close()
				continue
			}
			if l.onHandshake != nil {
				l.onHandshake(tc.ConnectionState())
			}
		}
		return plainConn{Conn: c}, nil
	}
}

func TestPreviewProxyPoolKeepAliveRevocationCertRotationAndIsolation(t *testing.T) {
	serverCert := benchSelfSignedCert(t, "preview-runtime")
	clientCert1 := benchSelfSignedCert(t, "preview-client-1")
	clientCert2 := benchSelfSignedCert(t, "preview-client-2")

	backend := startPreviewResumptionBackend(t, serverCert)
	instA := ids.New(ids.Instance)
	instB := ids.New(ids.Instance)

	var activeCert atomic.Pointer[tls.Certificate]
	activeCert.Store(&clientCert1)

	streams := &benchCountingStreams{addr: backend.addr}
	streams.gen.Store("local:1")

	authz := &benchCountingAuthorizer{
		route: Route{
			InstanceID: instA,
			TenantID:   "tnt_1",
			NodeID:     "nod_1",
			UserID:     "usr_1",
			SessionID:  "ses_1",
			AccessKind: "owner",
			Run:        RunGeneration{RuntimeID: "rt_1", PolicyGeneration: 1},
		},
	}

	p := NewPreviewProxy(PreviewOptions{
		Logger:                       slog.New(slog.NewTextHandler(io.Discard, nil)),
		PreviewDomain:                ".preview.example",
		Authorizer:                   authz,
		Streams:                      streams,
		WebSocketReauthorizeInterval: 15 * time.Millisecond,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			c := *activeCert.Load()
			return &c, nil
		},
	}).(*previewProxy)

	doReq := func(inst string, port int, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("https://%d-%s.preview.example%s", port, inst, path), nil)
		req.Header.Set(AuthorizationHeader, "Bearer tok")
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		return rec
	}

	for range 3 {
		rec := doReq(instA, 5173, "/ok")
		if rec.Code != http.StatusOK || rec.Header().Get("X-Preview-Host") != "localhost:5173" {
			t.Fatalf("unexpected response: code=%d host=%q", rec.Code, rec.Header().Get("X-Preview-Host"))
		}
	}
	if got := streams.dials.Load(); got != 1 {
		t.Fatalf("expected 1 dial with keep-alive reuse, got %d", got)
	}

	if rec := doReq(instA, 3000, "/ok"); rec.Code != http.StatusOK || rec.Header().Get("X-Preview-Host") != "localhost:3000" {
		t.Fatalf("port 3000 failed: code=%d host=%q", rec.Code, rec.Header().Get("X-Preview-Host"))
	}
	if got := streams.dials.Load(); got != 2 {
		t.Fatalf("expected separate dial for port 3000, got %d", got)
	}
	if rec := doReq(instA, 5173, "/still-warm"); rec.Code != http.StatusOK {
		t.Fatalf("port 5173 warm reuse failed: %d", rec.Code)
	}
	if got := streams.dials.Load(); got != 2 {
		t.Fatalf("port 5173 should have reused keep-alive pool, got dials=%d", got)
	}

	if rec := doReq(instB, 5173, "/ok"); rec.Code != http.StatusOK {
		t.Fatalf("instB request failed: %d", rec.Code)
	}
	if got := streams.dials.Load(); got != 3 {
		t.Fatalf("expected separate dial for instB, got %d", got)
	}

	backend.closeHdr.Store(true)
	if rec := doReq(instA, 5173, "/close1"); rec.Code != http.StatusOK {
		t.Fatalf("close1 failed: %d", rec.Code)
	}
	if rec := doReq(instA, 5173, "/close2"); rec.Code != http.StatusOK {
		t.Fatalf("close2 failed: %d", rec.Code)
	}
	backend.mu.Lock()
	lastResumed := backend.resumed[len(backend.resumed)-1]
	lastSNI := backend.snis[len(backend.snis)-1]
	backend.mu.Unlock()
	if !lastResumed {
		t.Fatalf("expected TLS 1.3 session resumption on same preview generation")
	}
	if lastSNI != runtimeagent.PreviewServerName(5173) {
		t.Fatalf("unexpected preview SNI %q, want %q", lastSNI, runtimeagent.PreviewServerName(5173))
	}
	backend.closeHdr.Store(false)

	dialsBeforeRot := streams.dials.Load()
	activeCert.Store(&clientCert2)
	if rec := doReq(instA, 5173, "/post-rot"); rec.Code != http.StatusOK {
		t.Fatalf("post-rot failed: %d", rec.Code)
	}
	if streams.dials.Load() != dialsBeforeRot+1 {
		t.Fatalf("cert rotation must dial new connection")
	}
	backend.mu.Lock()
	if backend.resumed[len(backend.resumed)-1] {
		backend.mu.Unlock()
		t.Fatalf("cert rotation must not resume stale TLS session")
	}
	backend.mu.Unlock()

	dialsBeforeGen := streams.dials.Load()
	streams.gen.Store("local:2")
	if rec := doReq(instA, 5173, "/post-gen"); rec.Code != http.StatusOK {
		t.Fatalf("post-gen failed: %d", rec.Code)
	}
	if streams.dials.Load() != dialsBeforeGen+1 {
		t.Fatalf("tunnel generation bump must dial new connection")
	}

	dialsBeforeRun := streams.dials.Load()
	authz.mu.Lock()
	authz.route.Run.PolicyGeneration++
	authz.mu.Unlock()
	if rec := doReq(instA, 5173, "/post-run"); rec.Code != http.StatusOK {
		t.Fatalf("post-run failed: %d", rec.Code)
	}
	if streams.dials.Load() != dialsBeforeRun+1 {
		t.Fatalf("RunGeneration bump must dial new connection")
	}

	p.poolMu.RLock()
	instAPoolsBefore := 0
	if s := p.poolsByInst[instA]; s != nil {
		instAPoolsBefore = len(s.pools)
	}
	instBPoolsBefore := 0
	if s := p.poolsByInst[instB]; s != nil {
		instBPoolsBefore = len(s.pools)
	}
	p.poolMu.RUnlock()
	if instAPoolsBefore == 0 || instBPoolsBefore == 0 {
		t.Fatalf("expected active pools for both instances, got A=%d B=%d", instAPoolsBefore, instBPoolsBefore)
	}
	dialsBeforeRevoke := streams.dials.Load()
	authz.mu.Lock()
	authz.authErr = errs.New(errs.CodeUnauthenticated, "session revoked")
	authz.mu.Unlock()
	if rec := doReq(instA, 5173, "/revoked"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked request status = %d, want 401", rec.Code)
	}
	if streams.dials.Load() != dialsBeforeRevoke {
		t.Fatalf("revoked request must not dial upstream")
	}
	p.poolMu.RLock()
	instAPoolsAfter := 0
	if s := p.poolsByInst[instA]; s != nil {
		instAPoolsAfter = len(s.pools)
	}
	instBPoolsAfter := 0
	if s := p.poolsByInst[instB]; s != nil {
		instBPoolsAfter = len(s.pools)
	}
	p.poolMu.RUnlock()
	if instAPoolsAfter != 0 {
		t.Fatalf("revocation must evict instA pools immediately, left %d", instAPoolsAfter)
	}
	if instBPoolsAfter != instBPoolsBefore {
		t.Fatalf("instA revocation must not evict instB pools: before=%d after=%d", instBPoolsBefore, instBPoolsAfter)
	}

	authz.mu.Lock()
	authz.authErr = nil
	authz.mu.Unlock()
	streams.dialFail.Store(true)
	if rec := doReq(instA, 5173, "/dropped"); rec.Code != errs.New(errs.CodeInstanceUnavailable, "").Status() {
		t.Fatalf("dropped tunnel status = %d, want %d", rec.Code, errs.New(errs.CodeInstanceUnavailable, "").Status())
	}
	streams.dialFail.Store(false)

	streams.gen.Store("")
	dialsBeforePeer := streams.dials.Load()
	if rec := doReq(instA, 5173, "/peer1"); rec.Code != http.StatusOK {
		t.Fatalf("peer1 failed: %d", rec.Code)
	}
	if rec := doReq(instA, 5173, "/peer2"); rec.Code != http.StatusOK {
		t.Fatalf("peer2 failed: %d", rec.Code)
	}
	if streams.dials.Load()-dialsBeforePeer != 2 {
		t.Fatalf("empty tunnel gen must disable keep-alive reuse, got %d dials", streams.dials.Load()-dialsBeforePeer)
	}
	backend.mu.Lock()
	if backend.resumed[len(backend.resumed)-1] {
		backend.mu.Unlock()
		t.Fatalf("empty tunnel gen must disable TLS resumption")
	}
	backend.mu.Unlock()
}

func TestPreviewProxyConcurrentRevocationCertRotationAndTunnelBumpRace(t *testing.T) {
	serverCert := benchSelfSignedCert(t, "preview-race-server")
	clientCert1 := benchSelfSignedCert(t, "preview-race-client-1")
	clientCert2 := benchSelfSignedCert(t, "preview-race-client-2")
	backend := startPreviewResumptionBackend(t, serverCert)
	instID := ids.New(ids.Instance)

	var activeCert atomic.Pointer[tls.Certificate]
	activeCert.Store(&clientCert1)
	streams := &benchCountingStreams{addr: backend.addr}
	streams.gen.Store("local:1")
	authz := &benchCountingAuthorizer{
		route: Route{
			InstanceID: instID,
			TenantID:   "tnt_1",
			NodeID:     "nod_1",
			UserID:     "usr_1",
			SessionID:  "ses_1",
			AccessKind: "owner",
			Run:        RunGeneration{RuntimeID: "rt_1", PolicyGeneration: 1},
		},
	}
	p := NewPreviewProxy(PreviewOptions{
		Logger:                       slog.New(slog.NewTextHandler(io.Discard, nil)),
		PreviewDomain:                ".preview.example",
		Authorizer:                   authz,
		Streams:                      streams,
		WebSocketReauthorizeInterval: 10 * time.Millisecond,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			c := *activeCert.Load()
			return &c, nil
		},
	}).(*previewProxy)

	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()

	var wg sync.WaitGroup
	for g := range 6 {
		port := 5173 + (g % 2)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("https://%d-%s.preview.example/r", port, instID), nil)
				req.Header.Set(AuthorizationHeader, "Bearer tok")
				rec := httptest.NewRecorder()
				p.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK && rec.Code != http.StatusUnauthorized && rec.Code != http.StatusConflict && rec.Code != http.StatusServiceUnavailable {
					t.Errorf("unexpected status %d", rec.Code)
					return
				}
			}
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ctx.Err() == nil; i++ {
			switch i % 5 {
			case 0:
				streams.gen.Store(fmt.Sprintf("local:%d", i+2))
			case 1:
				if i%2 == 0 {
					activeCert.Store(&clientCert2)
				} else {
					activeCert.Store(&clientCert1)
				}
			case 2:
				p.InvalidateInstance(instID)
			case 3:
				authz.mu.Lock()
				authz.authErr = errs.New(errs.CodeUnauthenticated, "revoked")
				authz.mu.Unlock()
				time.Sleep(2 * time.Millisecond)
				authz.mu.Lock()
				authz.authErr = nil
				authz.mu.Unlock()
			case 4:
				streams.dialFail.Store(true)
				time.Sleep(2 * time.Millisecond)
				streams.dialFail.Store(false)
			}
			time.Sleep(3 * time.Millisecond)
		}
	}()
	wg.Wait()

	blocked := &genTestStreams{
		addr:    backend.addr,
		blockCh: make(chan struct{}),
		enterCh: make(chan struct{}),
	}
	blocked.gen.Store("gen-mid")
	blocked.blockRun.Store(true)
	var midCert atomic.Pointer[tls.Certificate]
	midCert.Store(&clientCert1)
	midProxy := NewPreviewProxy(PreviewOptions{
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		PreviewDomain: ".preview.example",
		Streams:       blocked,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			c := *midCert.Load()
			return &c, nil
		},
	}).(*previewProxy)
	pr := previewRoute{Route: Route{InstanceID: instID, NodeID: "nod_1"}, port: 5173}
	pool := testPreviewPoolFor(midProxy, pr)
	errCh := make(chan error, 1)
	go func() {
		conn, dialErr := midProxy.dialWithPool(context.WithValue(context.Background(), previewRouteKey{}, pr), pool, "tcp", "")
		if conn != nil {
			_ = conn.Close()
		}
		errCh <- dialErr
	}()
	<-blocked.enterCh
	midCert.Store(&clientCert2)
	close(blocked.blockCh)
	if dialErr := <-errCh; !errors.Is(dialErr, errTransportGenerationInvalidated) {
		t.Fatalf("expected errTransportGenerationInvalidated on mid-dial cert rotation, got %v", dialErr)
	}
}

func TestAPIAndRegistryProxyPooledBufferIntegrityParallel(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ch := byte('A')
		if len(r.URL.Path) > 0 {
			ch = r.URL.Path[len(r.URL.Path)-1]
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bytes.Repeat([]byte{ch}, 96<<10))
	}))
	defer upstream.Close()
	target, _ := url.Parse(upstream.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for name, rp := range map[string]*http.Handler{
		"apiProxy":      ptrHandler(apiProxy(target, nil, logger)),
		"registryProxy": ptrHandler(registryProxy(target, nil, logger)),
	} {
		t.Run(name, func(t *testing.T) {
			var wg sync.WaitGroup
			for i := range 16 {
				ch := byte('A' + i)
				want := bytes.Repeat([]byte{ch}, 96<<10)
				wg.Add(1)
				go func() {
					defer wg.Done()
					for range 10 {
						req := httptest.NewRequest(http.MethodGet, "https://app.example/item/"+string(ch), nil)
						rec := httptest.NewRecorder()
						(*rp).ServeHTTP(rec, req)
						if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), want) {
							t.Errorf("buffer corruption for %c: code=%d len=%d", ch, rec.Code, rec.Body.Len())
							return
						}
					}
				}()
			}
			wg.Wait()
		})
	}
}

func ptrHandler(h http.Handler) *http.Handler { return &h }

func TestPreviewProxyWarmConnectionRecheckRejectsAndInvalidatesPool(t *testing.T) {
	serverCert := benchSelfSignedCert(t, "preview-warm-server")
	clientCert := benchSelfSignedCert(t, "preview-warm-client")

	var backendHits atomic.Int64
	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tlsLn := tls.NewListener(rawLn, &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCert},
		ClientAuth:   tls.RequireAnyClientCert,
		NextProtos:   []string{runtimeagent.PreviewALPN},
	})
	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			backendHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}),
	}
	go func() { _ = srv.Serve(&recordingHandshakeListener{Listener: tlsLn}) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = tlsLn.Close()
	})

	instID := ids.New(ids.Instance)
	streams := &benchCountingStreams{addr: rawLn.Addr().String()}
	streams.gen.Store("local:1")
	authz := &benchCountingAuthorizer{
		route: Route{
			InstanceID: instID,
			TenantID:   "tnt_1",
			NodeID:     "nod_1",
			UserID:     "usr_1",
			SessionID:  "ses_1",
			AccessKind: "owner",
			Run:        RunGeneration{RuntimeID: "rt_1", PolicyGeneration: 1},
		},
	}
	p := NewPreviewProxy(PreviewOptions{
		Logger:                       slog.New(slog.NewTextHandler(io.Discard, nil)),
		PreviewDomain:                ".preview.example",
		Authorizer:                   authz,
		Streams:                      streams,
		ClientCert:                   clientCert,
		WebSocketReauthorizeInterval: 30 * time.Second,
	}).(*previewProxy)

	doReq := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "https://5173-"+instID+".preview.example/secret", nil)
		req.Header.Set(AuthorizationHeader, "Bearer tok")
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		return rec
	}

	if rec := doReq(); rec.Code != http.StatusOK {
		t.Fatalf("warmup failed: %d", rec.Code)
	}
	if rec := doReq(); rec.Code != http.StatusOK {
		t.Fatalf("second warm request failed: %d", rec.Code)
	}
	if streams.dials.Load() != 1 || backendHits.Load() != 2 {
		t.Fatalf("expected 1 dial and 2 backend hits before revocation, got dials=%d hits=%d", streams.dials.Load(), backendHits.Load())
	}

	authz.mu.Lock()
	authz.reauthErr = errs.New(errs.CodeUnauthenticated, "session revoked before warm forward")
	authz.mu.Unlock()

	hitsBefore := backendHits.Load()
	rec := doReq()
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("warm revoked request status = %d, want 401", rec.Code)
	}
	if backendHits.Load() != hitsBefore {
		t.Fatalf("warm revoked request reached backend: before=%d after=%d", hitsBefore, backendHits.Load())
	}
	p.poolMu.RLock()
	leftPools := len(p.pools)
	leftInst := p.poolsByInst[instID]
	p.poolMu.RUnlock()
	if leftPools != 0 || leftInst != nil {
		t.Fatalf("warm recheck rejection must immediately evict pool, got pools=%d inst=%v", leftPools, leftInst)
	}
}

func TestPreviewProxyPoolCapacityCapsPortChurnAndFailedDialCleanup(t *testing.T) {
	clientCert := benchSelfSignedCert(t, "preview-cap-client")
	streams := &benchCountingStreams{addr: "127.0.0.1:1"}
	streams.gen.Store("local:1")

	p := NewPreviewProxy(PreviewOptions{
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		PreviewDomain: ".preview.example",
		Streams:       streams,
		ClientCert:    clientCert,
	}).(*previewProxy)

	instA := ids.New(ids.Instance)
	for port := 3000; port < 3500; port++ {
		testPreviewPoolFor(p, previewRoute{
			Route: Route{InstanceID: instA, NodeID: "nod_1", Run: RunGeneration{RuntimeID: "rt_1"}},
			port:  port,
		})
	}
	p.poolMu.RLock()
	instACount := len(p.poolsByInst[instA].pools)
	totalAfterChurn := len(p.pools)
	instPortCount := len(p.poolsByInstPort)
	lruLen := p.globalLRU.Len()
	p.poolMu.RUnlock()
	if instACount > previewPoolMaxPerInstance {
		t.Fatalf("per-instance pool count %d exceeded cap %d", instACount, previewPoolMaxPerInstance)
	}
	if totalAfterChurn != instACount || instPortCount != instACount || lruLen != instACount {
		t.Fatalf("pool index mismatch: total=%d inst=%d instPort=%d lru=%d", totalAfterChurn, instACount, instPortCount, lruLen)
	}

	p.maxPerInst = 8
	p.maxGlobal = 20
	p.InvalidateInstance(instA)
	for i := range 10 {
		inst := fmt.Sprintf("ins_%026d", i)
		for port := 4000; port < 4005; port++ {
			testPreviewPoolFor(p, previewRoute{
				Route: Route{InstanceID: inst, NodeID: "nod_1", Run: RunGeneration{RuntimeID: "rt_1"}},
				port:  port,
			})
		}
	}
	p.poolMu.RLock()
	globalCount := len(p.pools)
	globalLRU := p.globalLRU.Len()
	globalInstPorts := len(p.poolsByInstPort)
	p.poolMu.RUnlock()
	if globalCount != 20 || globalLRU != 20 || globalInstPorts != 20 {
		t.Fatalf("global cap violated: pools=%d lru=%d instPort=%d want 20", globalCount, globalLRU, globalInstPorts)
	}

	streams.dialFail.Store(true)
	failProxy := NewPreviewProxy(PreviewOptions{
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		PreviewDomain: ".preview.example",
		Streams:       streams,
		ClientCert:    clientCert,
	}).(*previewProxy)
	for port := 5000; port < 5020; port++ {
		pr := previewRoute{
			Route: Route{InstanceID: instA, NodeID: "nod_1", Run: RunGeneration{RuntimeID: "rt_1"}, TunnelGeneration: "local:1", hasTunnelGen: true},
			port:  port,
		}
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("https://%s:%d/probe", instA, port), nil)
		req = req.WithContext(context.WithValue(req.Context(), previewRouteKey{}, pr))
		if _, err := failProxy.roundTrip(req); err == nil {
			t.Fatalf("expected dial failure for port %d", port)
		}
	}
	failProxy.poolMu.RLock()
	zombies := len(failProxy.pools)
	zombieInst := len(failProxy.poolsByInst)
	zombiePorts := len(failProxy.poolsByInstPort)
	failProxy.poolMu.RUnlock()
	if zombies != 0 || zombieInst != 0 || zombiePorts != 0 {
		t.Fatalf("failed initial dials left zombie pools: pools=%d byInst=%d byInstPort=%d", zombies, zombieInst, zombiePorts)
	}
}

func TestPreviewProxyStaleEvictDoesNotDeleteFreshPool(t *testing.T) {
	clientCert := benchSelfSignedCert(t, "preview-stale-client")
	streams := &benchCountingStreams{addr: "127.0.0.1:1"}
	streams.gen.Store("local:1")
	p := NewPreviewProxy(PreviewOptions{
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		PreviewDomain: ".preview.example",
		Streams:       streams,
		ClientCert:    clientCert,
	}).(*previewProxy)

	pr := previewRoute{
		Route: Route{InstanceID: ids.New(ids.Instance), NodeID: "nod_1", Run: RunGeneration{RuntimeID: "rt_1"}},
		port:  5173,
	}
	oldPool := testPreviewPoolFor(p, pr)
	p.evictPool(oldPool)

	newPool := testPreviewPoolFor(p, pr)
	if newPool == oldPool {
		t.Fatal("expected distinct newPool after evicting oldPool")
	}
	p.evictPool(oldPool)

	p.poolMu.RLock()
	gotByKey := p.pools[newPool.key]
	gotByInstPort := p.poolsByInstPort[newPool.key.instPortKey()]
	var gotByInst *previewTransportPool
	if set := p.poolsByInst[pr.InstanceID]; set != nil {
		gotByInst = set.pools[newPool.key]
	}
	lruLen := p.globalLRU.Len()
	p.poolMu.RUnlock()

	if gotByKey != newPool || gotByInstPort != newPool || gotByInst != newPool || lruLen != 1 || newPool.invalidated.Load() {
		t.Fatalf("stale evictPool(oldPool) corrupted newPool: byKey=%v byInstPort=%v byInst=%v lruLen=%d inv=%v",
			gotByKey == newPool, gotByInstPort == newPool, gotByInst == newPool, lruLen, newPool.invalidated.Load())
	}
}

func TestPreviewProxyLRUEvictionOrderPerInstanceAndGlobal(t *testing.T) {
	clientCert := benchSelfSignedCert(t, "preview-lru-client")
	streams := &benchCountingStreams{addr: "127.0.0.1:1"}
	streams.gen.Store("local:1")

	t.Run("per_instance_lru_evicts_cold_b_and_keeps_hot_a_and_c", func(t *testing.T) {
		p := NewPreviewProxy(PreviewOptions{
			Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
			PreviewDomain: ".preview.example",
			Streams:       streams,
			ClientCert:    clientCert,
		}).(*previewProxy)
		p.maxPerInst = 2
		p.maxGlobal = 10

		inst := ids.New(ids.Instance)
		mk := func(port int) previewRoute {
			return previewRoute{
				Route: Route{InstanceID: inst, NodeID: "nod_1", Run: RunGeneration{RuntimeID: "rt_1"}},
				port:  port,
			}
		}
		poolA := testPreviewPoolFor(p, mk(3001))
		poolB := testPreviewPoolFor(p, mk(3002))
		if hitA := testPreviewPoolFor(p, mk(3001)); hitA != poolA {
			t.Fatal("expected cache hit on port 3001")
		}
		poolC := testPreviewPoolFor(p, mk(3003))

		p.poolMu.RLock()
		hasA := p.pools[poolA.key] == poolA
		hasB := p.pools[poolB.key] == poolB
		hasC := p.pools[poolC.key] == poolC
		p.poolMu.RUnlock()
		if !hasA || hasB || !hasC || !poolB.invalidated.Load() {
			t.Fatalf("per-instance LRU wrong victim: hasA=%v hasB=%v hasC=%v invB=%v", hasA, hasB, hasC, poolB.invalidated.Load())
		}
	})

	t.Run("global_lru_evicts_cold_b_and_keeps_hot_a_and_c", func(t *testing.T) {
		p := NewPreviewProxy(PreviewOptions{
			Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
			PreviewDomain: ".preview.example",
			Streams:       streams,
			ClientCert:    clientCert,
		}).(*previewProxy)
		p.maxPerInst = 10
		p.maxGlobal = 2

		mk := func(inst string) previewRoute {
			return previewRoute{
				Route: Route{InstanceID: inst, NodeID: "nod_1", Run: RunGeneration{RuntimeID: "rt_1"}},
				port:  5173,
			}
		}
		instA, instB, instC := ids.New(ids.Instance), ids.New(ids.Instance), ids.New(ids.Instance)
		poolA := testPreviewPoolFor(p, mk(instA))
		poolB := testPreviewPoolFor(p, mk(instB))
		if hitA := testPreviewPoolFor(p, mk(instA)); hitA != poolA {
			t.Fatal("expected cache hit on instA")
		}
		poolC := testPreviewPoolFor(p, mk(instC))

		p.poolMu.RLock()
		hasA := p.pools[poolA.key] == poolA
		hasB := p.pools[poolB.key] == poolB
		hasC := p.pools[poolC.key] == poolC
		p.poolMu.RUnlock()
		if !hasA || hasB || !hasC || !poolB.invalidated.Load() {
			t.Fatalf("global LRU wrong victim: hasA=%v hasB=%v hasC=%v invB=%v", hasA, hasB, hasC, poolB.invalidated.Load())
		}
	})
}

func testPreviewPoolFor(p *previewProxy, route previewRoute) *previewTransportPool {
	gp, ok := p.o.Streams.(StreamGenerationProvider)
	var gen string
	if ok {
		gen = gp.StreamGeneration(route.tunnelKey())
	}
	return p.poolForWithGen(route, gen, ok)
}
