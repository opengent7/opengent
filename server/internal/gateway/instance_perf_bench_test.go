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
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

func benchSelfSignedCert(b testing.TB, cn string) tls.Certificate {
	b.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		b.Fatal(err)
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
		b.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

type benchCountingStreams struct {
	addr      string
	gen       atomic.Value
	genCalls  atomic.Int64
	dials     atomic.Int64
	rtt       time.Duration
	dialDelay time.Duration
	dialFail  atomic.Bool
	onDial    func()
}

func (s *benchCountingStreams) StreamGeneration(string) string {
	s.genCalls.Add(1)
	if s.rtt > 0 {
		time.Sleep(s.rtt)
	}
	v, _ := s.gen.Load().(string)
	return v
}

func (s *benchCountingStreams) OpenStream(ctx context.Context, _, _ string, _ uint32) (net.Conn, error) {
	s.dials.Add(1)
	if s.onDial != nil {
		s.onDial()
	}
	if s.dialDelay > 0 {
		select {
		case <-time.After(s.dialDelay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if s.dialFail.Load() {
		return nil, errors.New("tunnel dropped")
	}
	return (&net.Dialer{}).DialContext(ctx, "tcp", s.addr)
}

type benchCountingAuthorizer struct {
	mu           sync.Mutex
	route        Route
	authErr      error
	reauthErr    error
	onReauth     func()
	rtt          time.Duration
	authTokenCnt atomic.Int64
	reauthCnt    atomic.Int64
}

func (a *benchCountingAuthorizer) AuthorizeToken(_ context.Context, _, instanceID string, _ bool) (Route, error) {
	a.authTokenCnt.Add(1)
	if a.rtt > 0 {
		time.Sleep(a.rtt)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.authErr != nil {
		return Route{}, a.authErr
	}
	r := a.route
	r.InstanceID = instanceID
	return r, nil
}

func (a *benchCountingAuthorizer) AuthorizeTicket(_ context.Context, _, instanceID string, _ bool) (Route, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.authErr != nil {
		return Route{}, a.authErr
	}
	r := a.route
	r.InstanceID = instanceID
	return r, nil
}

func (a *benchCountingAuthorizer) AuthorizePreviewTicket(_ context.Context, _, instanceID string, _ int, _ bool) (Route, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.authErr != nil {
		return Route{}, a.authErr
	}
	r := a.route
	r.InstanceID = instanceID
	return r, nil
}

func (a *benchCountingAuthorizer) AuthorizeSession(_ context.Context, _, _, instanceID string, _ bool) (Route, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.authErr != nil {
		return Route{}, a.authErr
	}
	r := a.route
	r.InstanceID = instanceID
	return r, nil
}

func (a *benchCountingAuthorizer) ReauthorizeSession(_ context.Context, _, _, instanceID string) (Route, error) {
	a.reauthCnt.Add(1)
	if a.rtt > 0 {
		time.Sleep(a.rtt)
	}
	a.mu.Lock()
	onReauth := a.onReauth
	reauthErr := a.reauthErr
	r := a.route
	a.mu.Unlock()
	if onReauth != nil {
		onReauth()
	}
	if reauthErr != nil {
		return Route{}, reauthErr
	}
	r.InstanceID = instanceID
	return r, nil
}

func BenchmarkInstanceProxyPoolFor(b *testing.B) {
	cert := benchSelfSignedCert(b, "platform-client")
	for _, poolCount := range []int{10, 500, 2000, 5000, 10000} {
		for _, parallel := range []bool{false, true} {
			mode := "Serial"
			if parallel {
				mode = "Parallel"
			}
			b.Run(fmt.Sprintf("pools=%d/%s", poolCount, mode), func(b *testing.B) {
				streams := &benchCountingStreams{}
				streams.gen.Store("local:1")
				p := NewInstanceProxy(InstanceOptions{
					Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
					EnvDomain: ".env.example",
					Streams:   streams,
					GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
						c := cert
						return &c, nil
					},
				}).(*instanceProxy)

				routes := make([]Route, poolCount)
				for i := range poolCount {
					routes[i] = Route{
						InstanceID: fmt.Sprintf("ins_%026d", i),
						NodeID:     fmt.Sprintf("nod_%d", i),
						Run:        RunGeneration{RuntimeID: "rt_1", PolicyGeneration: 1},
					}
					testInstancePoolFor(p, routes[i])
				}

				b.ResetTimer()
				if parallel {
					var idx atomic.Int64
					b.RunParallel(func(pb *testing.PB) {
						for pb.Next() {
							i := int(idx.Add(1)-1) % len(routes)
							_ = testInstancePoolFor(p, routes[i])
						}
					})
				} else {
					for i := 0; i < b.N; i++ {
						_ = testInstancePoolFor(p, routes[i%poolCount])
					}
				}
			})
		}
	}
}

func BenchmarkInstanceProxyServeHTTP(b *testing.B) {
	serverCert := benchSelfSignedCert(b, "runtime-server")
	clientCert := benchSelfSignedCert(b, "platform-client")
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCert},
		ClientAuth:   tls.RequireAnyClientCert,
	})
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	instID := ids.New(ids.Instance)
	for _, tc := range []struct {
		name         string
		cold         bool
		authRTT      time.Duration
		streamGenRTT time.Duration
	}{
		{"Warm_0msRTT", false, 0, 0},
		{"Warm_1msRTT", false, time.Millisecond, time.Millisecond},
		{"Warm_1msDB_InMemStreamGen", false, time.Millisecond, 0},
		{"Cold_1msRTT", true, time.Millisecond, time.Millisecond},
		{"Cold_1msDB_InMemStreamGen", true, time.Millisecond, 0},
		{"Warm_5msRTT", false, 5 * time.Millisecond, 5 * time.Millisecond},
		{"Warm_5msDB_InMemStreamGen", false, 5 * time.Millisecond, 0},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var certCalls atomic.Int64
			streams := &benchCountingStreams{addr: ln.Addr().String(), rtt: tc.streamGenRTT}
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
				rtt: tc.authRTT,
			}
			p := NewInstanceProxy(InstanceOptions{
				Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
				EnvDomain:  ".env.example",
				Authorizer: authz,
				Streams:    streams,
				GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
					certCalls.Add(1)
					c := clientCert
					return &c, nil
				},
			}).(*instanceProxy)

			doReq := func() {
				req := httptest.NewRequest(http.MethodGet, "https://"+instID+".env.example/ping", nil)
				req.Header.Set(AuthorizationHeader, "Bearer tok")
				rec := httptest.NewRecorder()
				p.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					b.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
				}
			}

			if !tc.cold {
				doReq()
			}
			authz.authTokenCnt.Store(0)
			authz.reauthCnt.Store(0)
			streams.genCalls.Store(0)
			certCalls.Store(0)

			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if tc.cold {
					p.InvalidateInstance(instID)
				}
				doReq()
			}
			b.StopTimer()
			n := float64(b.N)
			b.ReportMetric(float64(authz.authTokenCnt.Load())/n, "auth/op")
			b.ReportMetric(float64(authz.reauthCnt.Load())/n, "reauth/op")
			b.ReportMetric(float64(streams.genCalls.Load())/n, "streamgen/op")
			b.ReportMetric(float64(certCalls.Load())/n, "cert/op")
		})
	}
}

func BenchmarkCredentialWatchParallel(b *testing.B) {
	for _, activeStreams := range []int{100, 1000} {
		b.Run(fmt.Sprintf("active=%d", activeStreams), func(b *testing.B) {
			p := &CredentialProxy{Resolver: &fakeResolver{}}
			defer func() { _ = p.Close(context.Background()) }()
			expires := time.Now().Add(time.Hour)
			identities := make([]credentialIdentity, activeStreams)
			releases := make([]context.CancelFunc, activeStreams)
			for i := range activeStreams {
				identities[i] = credentialIdentity{
					instanceID: fmt.Sprintf("ins_%026d", i),
					serial:     fmt.Sprintf("ser_%d", i),
				}
				_, releases[i] = p.watchCredential(context.Background(), identities[i], expires)
			}
			defer func() {
				for _, rel := range releases {
					rel()
				}
			}()

			b.ResetTimer()
			var idx atomic.Int64
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					id := identities[int(idx.Add(1)-1)%len(identities)]
					_, rel := p.watchCredential(context.Background(), id, expires)
					rel()
				}
			})
		})
	}
}

func TestInstanceProxyPerRequestCallCountsAndNoMonitorGoroutine(t *testing.T) {
	serverCert := benchSelfSignedCert(t, "runtime-server")
	clientCert := benchSelfSignedCert(t, "platform-client")
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCert},
		ClientAuth:   tls.RequireAnyClientCert,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	slowReauthed := make(chan struct{}, 4)
	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/slow" {
				select {
				case <-slowReauthed:
				case <-r.Context().Done():
					return
				case <-time.After(2 * time.Second):
				}
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	instID := ids.New(ids.Instance)
	var certCalls atomic.Int64
	streams := &benchCountingStreams{addr: ln.Addr().String()}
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
	p := NewInstanceProxy(InstanceOptions{
		Logger:                       slog.New(slog.NewTextHandler(io.Discard, nil)),
		EnvDomain:                    ".env.example",
		Authorizer:                   authz,
		Streams:                      streams,
		WebSocketReauthorizeInterval: 100 * time.Millisecond,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			certCalls.Add(1)
			c := clientCert
			return &c, nil
		},
	}).(*instanceProxy)

	doReq := func(path string) int {
		req := httptest.NewRequest(http.MethodGet, "https://"+instID+".env.example"+path, nil)
		req.Header.Set(AuthorizationHeader, "Bearer tok")
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		return rec.Code
	}

	if code := doReq("/ping"); code != http.StatusOK {
		t.Fatalf("cold GET status = %d", code)
	}
	if got := authz.authTokenCnt.Load(); got != 1 {
		t.Fatalf("cold AuthorizeToken = %d, want 1", got)
	}
	if got := authz.reauthCnt.Load(); got != 1 {
		t.Fatalf("cold dial ReauthorizeSession = %d, want 1", got)
	}
	if got := streams.genCalls.Load(); got != 4 {
		t.Fatalf("cold StreamGeneration = %d, want 4", got)
	}
	if got := certCalls.Load(); got != 3 {
		t.Fatalf("cold GetClientCert = %d, want 3", got)
	}

	authz.authTokenCnt.Store(0)
	authz.reauthCnt.Store(0)
	streams.genCalls.Store(0)
	certCalls.Store(0)
	beforeShortG := runtime.NumGoroutine()
	if code := doReq("/ping"); code != http.StatusOK {
		t.Fatalf("warm GET status = %d", code)
	}
	if got := authz.authTokenCnt.Load(); got != 1 {
		t.Fatalf("warm AuthorizeToken = %d, want 1", got)
	}
	if got := authz.reauthCnt.Load(); got != 0 {
		t.Fatalf("warm ReauthorizeSession = %d, want 0", got)
	}
	if got := streams.genCalls.Load(); got != 1 {
		t.Fatalf("warm StreamGeneration = %d, want 1", got)
	}
	if got := certCalls.Load(); got != 1 {
		t.Fatalf("warm GetClientCert = %d, want 1", got)
	}
	for range 50 {
		if code := doReq("/ping"); code != http.StatusOK {
			t.Fatalf("burst warm GET status = %d", code)
		}
	}
	if got := authz.reauthCnt.Load(); got != 0 {
		t.Fatalf("short HTTP requests triggered periodic reauth: got %d, want 0", got)
	}
	if afterShortG := runtime.NumGoroutine(); afterShortG > beforeShortG+4 {
		t.Fatalf("short HTTP requests spawned monitor goroutines: before=%d after=%d", beforeShortG, afterShortG)
	}

	authz.mu.Lock()
	authz.onReauth = func() {
		select {
		case slowReauthed <- struct{}{}:
		default:
		}
	}
	authz.mu.Unlock()
	authz.reauthCnt.Store(0)
	if code := doReq("/slow"); code != http.StatusOK {
		t.Fatalf("slow plain GET status = %d", code)
	}
	if got := authz.reauthCnt.Load(); got < 1 {
		t.Fatalf("slow plain HTTP GET missed periodic reauthorization: reauth calls=%d, want >= 1", got)
	}

	p.InvalidateInstance(instID)
	streams.dialDelay = 2 * time.Second
	authz.mu.Lock()
	authz.onReauth = nil
	authz.reauthErr = errs.New(errs.CodeUnauthenticated, "session revoked during dial")
	authz.mu.Unlock()
	authz.reauthCnt.Store(0)
	if code := doReq("/ping"); code != http.StatusUnauthorized {
		t.Fatalf("revoked during slow dial status = %d, want 401", code)
	}
	if got := authz.reauthCnt.Load(); got != 1 {
		t.Fatalf("slow dial ReauthorizeSession = %d, want 1", got)
	}
}

func TestInstanceProxyRevokesNonSSEChunkedStreamAndDelayedHeaders(t *testing.T) {
	serverCert := benchSelfSignedCert(t, "runtime-server")
	clientCert := benchSelfSignedCert(t, "platform-client")
	chunkStarted := make(chan struct{}, 2)
	chunkCanceled := make(chan struct{}, 2)
	delayedStarted := make(chan struct{}, 2)
	delayedCanceled := make(chan struct{}, 2)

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
			switch r.URL.Path {
			case "/chunked":
				w.Header().Set("Content-Type", "application/x-ndjson")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "{\"seq\":1}\n")
				w.(http.Flusher).Flush()
				chunkStarted <- struct{}{}
				<-r.Context().Done()
				chunkCanceled <- struct{}{}
			case "/delayed-headers":
				delayedStarted <- struct{}{}
				<-r.Context().Done()
				delayedCanceled <- struct{}{}
			default:
				w.WriteHeader(http.StatusOK)
			}
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	instID := ids.New(ids.Instance)
	streams := &benchCountingStreams{addr: ln.Addr().String()}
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
	p := NewInstanceProxy(InstanceOptions{
		Logger:                       slog.New(slog.NewTextHandler(io.Discard, nil)),
		EnvDomain:                    ".env.example",
		Authorizer:                   authz,
		Streams:                      streams,
		WebSocketReauthorizeInterval: 15 * time.Millisecond,
		ClientCert:                   clientCert,
	})

	t.Run("non_sse_chunked_stream_revocation", func(t *testing.T) {
		authz.mu.Lock()
		authz.reauthErr = nil
		authz.mu.Unlock()
		done := make(chan struct{})
		go func() {
			defer close(done)
			req := httptest.NewRequest(http.MethodGet, "https://"+instID+".env.example/chunked", nil)
			req.Header.Set(AuthorizationHeader, "Bearer tok")
			p.ServeHTTP(httptest.NewRecorder(), req)
		}()
		select {
		case <-chunkStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("chunked stream never reached upstream")
		}
		authz.mu.Lock()
		authz.reauthErr = errs.New(errs.CodeUnauthenticated, "revoked mid-chunk")
		authz.mu.Unlock()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("non-SSE chunked stream was not canceled after revocation")
		}
		select {
		case <-chunkCanceled:
		case <-time.After(2 * time.Second):
			t.Fatal("upstream chunked handler context was not canceled")
		}
	})

	t.Run("non_sse_chunked_stream_generation_change", func(t *testing.T) {
		authz.mu.Lock()
		authz.reauthErr = nil
		authz.mu.Unlock()
		done := make(chan struct{})
		go func() {
			defer close(done)
			req := httptest.NewRequest(http.MethodGet, "https://"+instID+".env.example/chunked", nil)
			req.Header.Set(AuthorizationHeader, "Bearer tok")
			p.ServeHTTP(httptest.NewRecorder(), req)
		}()
		select {
		case <-chunkStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("chunked stream never reached upstream")
		}
		authz.mu.Lock()
		authz.route.Run.PolicyGeneration++
		authz.mu.Unlock()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("non-SSE chunked stream was not canceled after generation change")
		}
		select {
		case <-chunkCanceled:
		case <-time.After(2 * time.Second):
			t.Fatal("upstream chunked handler context was not canceled on generation change")
		}
	})

	t.Run("delayed_upstream_response_headers_revocation", func(t *testing.T) {
		authz.mu.Lock()
		authz.reauthErr = nil
		authz.mu.Unlock()
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			req := httptest.NewRequest(http.MethodGet, "https://"+instID+".env.example/delayed-headers", nil)
			req.Header.Set(AuthorizationHeader, "Bearer tok")
			p.ServeHTTP(rec, req)
		}()
		select {
		case <-delayedStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("delayed-header request never reached upstream")
		}
		authz.mu.Lock()
		authz.reauthErr = errs.New(errs.CodeUnauthenticated, "revoked while awaiting headers")
		authz.mu.Unlock()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("delayed-header request was not canceled after revocation")
		}
		select {
		case <-delayedCanceled:
		case <-time.After(2 * time.Second):
			t.Fatal("upstream delayed-header handler context was not canceled")
		}
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("delayed-header revoked status = %d, want 401", rec.Code)
		}
	})
}

func TestPreviewProxyRevokesNonSSEChunkedStreamAndDelayedHeaders(t *testing.T) {
	chunkStarted := make(chan struct{}, 2)
	chunkCanceled := make(chan struct{}, 2)
	delayedStarted := make(chan struct{}, 2)
	delayedCanceled := make(chan struct{}, 2)

	prevAddr, clientCert := startTLSBackend(t, []string{runtimeagent.PreviewALPN}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/chunked":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "chunk-1\n")
			w.(http.Flusher).Flush()
			chunkStarted <- struct{}{}
			<-r.Context().Done()
			chunkCanceled <- struct{}{}
		case "/delayed-headers":
			delayedStarted <- struct{}{}
			<-r.Context().Done()
			delayedCanceled <- struct{}{}
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))

	instID := ids.New(ids.Instance)
	streams := &benchCountingStreams{addr: prevAddr}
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
		WebSocketReauthorizeInterval: 15 * time.Millisecond,
		ClientCert:                   clientCert,
	})
	previewURL := func(path string) string {
		return "https://3000-" + instID + ".preview.example" + path
	}

	t.Run("non_sse_chunked_stream_revocation", func(t *testing.T) {
		authz.mu.Lock()
		authz.reauthErr = nil
		authz.mu.Unlock()
		done := make(chan struct{})
		go func() {
			defer close(done)
			req := httptest.NewRequest(http.MethodGet, previewURL("/chunked"), nil)
			req.Header.Set(AuthorizationHeader, "Bearer tok")
			p.ServeHTTP(httptest.NewRecorder(), req)
		}()
		select {
		case <-chunkStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("preview chunked stream never reached upstream")
		}
		authz.mu.Lock()
		authz.reauthErr = errs.New(errs.CodeUnauthenticated, "revoked mid-preview-chunk")
		authz.mu.Unlock()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("preview non-SSE chunked stream was not canceled after revocation")
		}
		select {
		case <-chunkCanceled:
		case <-time.After(2 * time.Second):
			t.Fatal("preview upstream chunked handler context was not canceled")
		}
	})

	t.Run("delayed_upstream_response_headers_revocation", func(t *testing.T) {
		authz.mu.Lock()
		authz.reauthErr = nil
		authz.mu.Unlock()
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			req := httptest.NewRequest(http.MethodGet, previewURL("/delayed-headers"), nil)
			req.Header.Set(AuthorizationHeader, "Bearer tok")
			p.ServeHTTP(rec, req)
		}()
		select {
		case <-delayedStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("preview delayed-header request never reached upstream")
		}
		authz.mu.Lock()
		authz.reauthErr = errs.New(errs.CodeUnauthenticated, "revoked while awaiting preview headers")
		authz.mu.Unlock()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("preview delayed-header request was not canceled after revocation")
		}
		select {
		case <-delayedCanceled:
		case <-time.After(2 * time.Second):
			t.Fatal("preview upstream delayed-header handler context was not canceled")
		}
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("preview delayed-header revoked status = %d, want 401", rec.Code)
		}
	})
}

func TestInstanceAndPreviewFastDialRechecksAuthAndGenerationBeforeForwarding(t *testing.T) {
	var upstreamHits atomic.Int64
	backend := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("should-not-forward"))
	})
	instAddr, clientCert := startTLSBackend(t, []string{"http/1.1"}, backend)
	previewAddr, _ := startTLSBackend(t, []string{runtimeagent.PreviewALPN}, backend)
	instID := ids.New(ids.Instance)

	for _, tc := range []struct {
		name   string
		mutate func(authz *benchCountingAuthorizer)
	}{
		{
			name: "authorization_revoked_during_fast_handshake",
			mutate: func(authz *benchCountingAuthorizer) {
				authz.mu.Lock()
				authz.reauthErr = errs.New(errs.CodeUnauthenticated, "revoked mid-fast-dial")
				authz.mu.Unlock()
			},
		},
		{
			name: "runtime_generation_changed_during_fast_handshake",
			mutate: func(authz *benchCountingAuthorizer) {
				authz.mu.Lock()
				authz.route.Run.PolicyGeneration++
				authz.mu.Unlock()
			},
		},
	} {
		t.Run("InstanceProxy/"+tc.name, func(t *testing.T) {
			upstreamHits.Store(0)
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
			streams := &benchCountingStreams{
				addr:   instAddr,
				onDial: func() { tc.mutate(authz) },
			}
			streams.gen.Store("local:1")
			p := NewInstanceProxy(InstanceOptions{
				Logger:                       slog.New(slog.NewTextHandler(io.Discard, nil)),
				EnvDomain:                    ".env.example",
				Authorizer:                   authz,
				Streams:                      streams,
				WebSocketReauthorizeInterval: 30 * time.Second,
				ClientCert:                   clientCert,
			})

			start := time.Now()
			req := httptest.NewRequest(http.MethodGet, "https://"+instID+".env.example/secret", nil)
			req.Header.Set(AuthorizationHeader, "Bearer tok")
			rec := httptest.NewRecorder()
			p.ServeHTTP(rec, req)
			if elapsed := time.Since(start); elapsed >= time.Second {
				t.Fatalf("expected fast sub-second dial, took %v", elapsed)
			}
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("InstanceProxy fast-dial status = %d, want 401", rec.Code)
			}
			if got := upstreamHits.Load(); got != 0 {
				t.Fatalf("InstanceProxy forwarded %d HTTP requests after mid-handshake change, want 0", got)
			}
		})

		t.Run("PreviewProxy/"+tc.name, func(t *testing.T) {
			upstreamHits.Store(0)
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
			streams := &benchCountingStreams{
				addr:   previewAddr,
				onDial: func() { tc.mutate(authz) },
			}
			streams.gen.Store("local:1")
			p := NewPreviewProxy(PreviewOptions{
				Logger:                       slog.New(slog.NewTextHandler(io.Discard, nil)),
				PreviewDomain:                ".preview.example",
				Authorizer:                   authz,
				Streams:                      streams,
				WebSocketReauthorizeInterval: 30 * time.Second,
				ClientCert:                   clientCert,
			})

			start := time.Now()
			req := httptest.NewRequest(http.MethodGet, "https://3000-"+instID+".preview.example/secret", nil)
			req.Header.Set(AuthorizationHeader, "Bearer tok")
			rec := httptest.NewRecorder()
			p.ServeHTTP(rec, req)
			if elapsed := time.Since(start); elapsed >= time.Second {
				t.Fatalf("expected fast sub-second dial, took %v", elapsed)
			}
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("PreviewProxy fast-dial status = %d, want 401", rec.Code)
			}
			if got := upstreamHits.Load(); got != 0 {
				t.Fatalf("PreviewProxy forwarded %d HTTP requests after mid-handshake change, want 0", got)
			}
		})
	}
}

func TestInstanceProxyRevocationCertRotationRunBumpDroppedTunnelAndSSE(t *testing.T) {
	serverCert := benchSelfSignedCert(t, "runtime-server")
	clientCert1 := benchSelfSignedCert(t, "platform-client-1")
	clientCert2 := benchSelfSignedCert(t, "platform-client-2")

	var (
		hsMu    sync.Mutex
		resumed []bool
	)
	sseStarted := make(chan struct{}, 2)
	sseCanceled := make(chan struct{}, 2)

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
			if r.URL.Path == "/sse" {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, ": ping\n\n")
				w.(http.Flusher).Flush()
				sseStarted <- struct{}{}
				<-r.Context().Done()
				sseCanceled <- struct{}{}
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	instID := ids.New(ids.Instance)
	var activeCert atomic.Pointer[tls.Certificate]
	activeCert.Store(&clientCert1)
	streams := &benchCountingStreams{addr: ln.Addr().String()}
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
	p := NewInstanceProxy(InstanceOptions{
		Logger:                       slog.New(slog.NewTextHandler(io.Discard, nil)),
		EnvDomain:                    ".env.example",
		Authorizer:                   authz,
		Streams:                      streams,
		WebSocketReauthorizeInterval: 10 * time.Millisecond,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			c := *activeCert.Load()
			return &c, nil
		},
	}).(*instanceProxy)

	for i := range 1000 {
		testInstancePoolFor(p, Route{
			InstanceID: fmt.Sprintf("ins_%026d", i),
			NodeID:     fmt.Sprintf("nod_%d", i),
			Run:        RunGeneration{RuntimeID: "rt_1", PolicyGeneration: 1},
		})
	}

	doReq := func(path string, headers map[string]string) int {
		req := httptest.NewRequest(http.MethodGet, "https://"+instID+".env.example"+path, nil)
		req.Header.Set(AuthorizationHeader, "Bearer tok")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		return rec.Code
	}

	for range 2 {
		if doReq("/ping", nil) != http.StatusOK {
			t.Fatal("baseline requests failed")
		}
	}
	if streams.dials.Load() != 1 {
		t.Fatalf("expected 1 dial with keep-alive, got %d", streams.dials.Load())
	}

	activeCert.Store(&clientCert2)
	if doReq("/ping", nil) != http.StatusOK {
		t.Fatal("post-rotation request failed")
	}
	if streams.dials.Load() != 2 {
		t.Fatalf("cert rotation reused stale keep-alive pool: dials=%d", streams.dials.Load())
	}
	hsMu.Lock()
	if resumed[len(resumed)-1] {
		hsMu.Unlock()
		t.Fatal("cert rotation resumed stale TLS session")
	}
	hsMu.Unlock()

	authz.mu.Lock()
	authz.route.Run.PolicyGeneration++
	authz.mu.Unlock()
	if doReq("/ping", nil) != http.StatusOK {
		t.Fatal("post-run-bump request failed")
	}
	if streams.dials.Load() != 3 {
		t.Fatalf("RunGeneration bump reused stale pool: dials=%d", streams.dials.Load())
	}

	streams.gen.Store("local:2")
	if doReq("/ping", nil) != http.StatusOK {
		t.Fatal("post-tunnel-gen-bump request failed")
	}
	if streams.dials.Load() != 4 {
		t.Fatalf("TunnelGeneration bump reused stale pool: dials=%d", streams.dials.Load())
	}

	p.InvalidateInstance(instID)
	p.poolMu.RLock()
	remaining := len(p.pools)
	targetLeft := len(p.poolsByInst[instID])
	p.poolMu.RUnlock()
	if targetLeft != 0 || remaining != 1000 {
		t.Fatalf("InvalidateInstance left targetLeft=%d remaining=%d, want 0 and 1000", targetLeft, remaining)
	}

	oldTime := time.Now().Add(-2 * instancePoolIdleEvictAfter).UnixNano()
	p.poolMu.RLock()
	for _, pool := range p.pools {
		pool.lastUsedNano.Store(oldTime)
	}
	p.poolMu.RUnlock()
	p.lastSweepNano.Store(time.Now().Add(-2 * instancePoolSweepInterval).UnixNano())
	p.maybeSweepIdlePools(time.Now().UnixNano())
	p.poolMu.RLock()
	afterSweep := len(p.pools)
	afterSweepByInst := len(p.poolsByInst)
	p.poolMu.RUnlock()
	if afterSweep != 0 || afterSweepByInst != 0 {
		t.Fatalf("idle sweep left pools=%d byInst=%d, want 0", afterSweep, afterSweepByInst)
	}

	streams.dialFail.Store(true)
	if code := doReq("/ping", nil); code != errs.New(errs.CodeInstanceUnavailable, "").Status() {
		t.Fatalf("dropped tunnel status = %d, want %d", code, errs.New(errs.CodeInstanceUnavailable, "").Status())
	}
	streams.dialFail.Store(false)

	dialsBefore := streams.dials.Load()
	authz.mu.Lock()
	authz.authErr = errs.New(errs.CodeUnauthenticated, "revoked")
	authz.mu.Unlock()
	if code := doReq("/ping", nil); code != http.StatusUnauthorized {
		t.Fatalf("revoked session status = %d, want 401", code)
	}
	if streams.dials.Load() != dialsBefore {
		t.Fatal("revoked session dialed upstream")
	}
	authz.mu.Lock()
	authz.authErr = nil
	authz.mu.Unlock()

	beforeG := runtime.NumGoroutine()
	sseDone := make(chan struct{})
	go func() {
		defer close(sseDone)
		_ = doReq("/sse", map[string]string{"Accept": "text/event-stream"})
	}()
	select {
	case <-sseStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("SSE stream never reached backend")
	}
	authz.mu.Lock()
	authz.reauthErr = errs.New(errs.CodeUnauthenticated, "revoked during SSE")
	authz.mu.Unlock()
	select {
	case <-sseDone:
	case <-time.After(2 * time.Second):
		t.Fatal("SSE stream was not canceled after revocation")
	}
	select {
	case <-sseCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("backend SSE request context was not canceled")
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= beforeG+4 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if afterG := runtime.NumGoroutine(); afterG > beforeG+4 {
		t.Fatalf("goroutine leak after SSE revocation: before=%d after=%d", beforeG, afterG)
	}
}

type batchTestResolver struct {
	fakeResolver
	mu              sync.Mutex
	batchCalls      int
	singleCalls     int
	inFlight        int
	peakConcurrency int
	delay           time.Duration
	batchErr        error
	ignoreTimeout   bool
	revoked         map[credentialIdentity]bool
}

func (r *batchTestResolver) ResolveCaller(_ context.Context, instanceID, serial string) (Upstream, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.singleCalls++
	if r.revoked[credentialIdentity{instanceID, serial}] {
		return Upstream{}, ErrCredentialDenied
	}
	return Upstream{}, nil
}

func (r *batchTestResolver) ResolveCallers(ctx context.Context, callers []CredentialCaller) (map[CredentialCaller]bool, error) {
	r.mu.Lock()
	r.batchCalls++
	r.inFlight++
	if r.inFlight > r.peakConcurrency {
		r.peakConcurrency = r.inFlight
	}
	delay := r.delay
	batchErr := r.batchErr
	ignoreTimeout := r.ignoreTimeout
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		r.inFlight--
		r.mu.Unlock()
	}()

	if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			if !ignoreTimeout {
				return nil, ctx.Err()
			}
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if batchErr != nil {
		return nil, batchErr
	}
	out := make(map[CredentialCaller]bool, len(callers))
	for _, c := range callers {
		out[c] = !r.revoked[credentialIdentity{c.InstanceID, c.CertSerial}]
	}
	return out, nil
}

func TestCredentialRevocationScale1000StreamsBatched(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const n = 1000
		revokedTarget := credentialIdentity{instanceID: "ins_00000000000000000000000042", serial: "ser_42"}
		resolver := &batchTestResolver{revoked: map[credentialIdentity]bool{}}
		p := &CredentialProxy{Resolver: resolver}
		expires := time.Now().Add(time.Hour)

		ctxs := make([]context.Context, n)
		releases := make([]context.CancelFunc, n)
		for i := range n {
			id := credentialIdentity{
				instanceID: fmt.Sprintf("ins_%026d", i),
				serial:     fmt.Sprintf("ser_%d", i),
			}
			ctxs[i], releases[i] = p.watchCredential(t.Context(), id, expires)
		}
		synctest.Wait()

		time.Sleep(credentialRecheckInterval)
		synctest.Wait()
		resolver.mu.Lock()
		if resolver.batchCalls != 4 || resolver.singleCalls != 0 {
			resolver.mu.Unlock()
			t.Fatalf("round 1: batchCalls=%d singleCalls=%d, want 4 and 0", resolver.batchCalls, resolver.singleCalls)
		}
		resolver.revoked[revokedTarget] = true
		resolver.mu.Unlock()

		time.Sleep(credentialRecheckInterval)
		synctest.Wait()
		if ctxs[42].Err() != context.Canceled {
			t.Fatalf("revoked stream #42 err = %v, want context.Canceled", ctxs[42].Err())
		}
		for i := range n {
			if i == 42 {
				continue
			}
			if ctxs[i].Err() != nil {
				t.Fatalf("unrevoked stream #%d was canceled: %v", i, ctxs[i].Err())
			}
		}

		for i := range n {
			releases[i]()
		}
		synctest.Wait()
		p.watchMu.Lock()
		remaining := len(p.watches)
		loopRunning := p.revocationStop != nil
		p.watchMu.Unlock()
		if remaining != 0 || loopRunning {
			t.Fatalf("after releasing all streams: remaining=%d loopRunning=%v", remaining, loopRunning)
		}
	})
}

func TestCredentialRevocationParallelBatchesWithinFreshnessBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const n = 1000
		revokedA := credentialIdentity{instanceID: "ins_00000000000000000000000042", serial: "ser_42"}
		revokedB := credentialIdentity{instanceID: "ins_00000000000000000000000999", serial: "ser_999"}
		resolver := &batchTestResolver{
			delay: 400 * time.Millisecond,
			revoked: map[credentialIdentity]bool{
				revokedA: true,
				revokedB: true,
			},
		}
		p := &CredentialProxy{Resolver: resolver}
		expires := time.Now().Add(time.Hour)

		ctxs := make([]context.Context, n)
		releases := make([]context.CancelFunc, n)
		for i := range n {
			id := credentialIdentity{
				instanceID: fmt.Sprintf("ins_%026d", i),
				serial:     fmt.Sprintf("ser_%d", i),
			}
			ctxs[i], releases[i] = p.watchCredential(t.Context(), id, expires)
		}
		defer func() {
			for _, rel := range releases {
				rel()
			}
		}()
		synctest.Wait()

		time.Sleep(credentialRecheckInterval)
		synctest.Wait()
		time.Sleep(400 * time.Millisecond)
		synctest.Wait()

		resolver.mu.Lock()
		batchCalls := resolver.batchCalls
		peak := resolver.peakConcurrency
		resolver.mu.Unlock()
		if batchCalls != 4 {
			t.Fatalf("batchCalls = %d, want 4", batchCalls)
		}
		if peak != 4 {
			t.Fatalf("peakConcurrency = %d, want 4 (parallel batch dispatch)", peak)
		}
		if ctxs[42].Err() != context.Canceled || ctxs[999].Err() != context.Canceled {
			t.Fatalf("revoked identities were not canceled within 400ms: #42=%v #999=%v", ctxs[42].Err(), ctxs[999].Err())
		}
		for i := range n {
			if i == 42 || i == 999 {
				continue
			}
			if ctxs[i].Err() != nil {
				t.Fatalf("unrevoked identity #%d canceled unexpectedly: %v", i, ctxs[i].Err())
			}
		}
	})
}

func TestCredentialRevocationBacklogAndTimeoutFailClosed(t *testing.T) {
	t.Run("slow_batches_exceeding_1s_fail_closed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const n = 1000
			resolver := &batchTestResolver{
				delay:         1500 * time.Millisecond,
				ignoreTimeout: true,
				revoked:       map[credentialIdentity]bool{},
			}
			p := &CredentialProxy{Resolver: resolver}
			expires := time.Now().Add(time.Hour)
			ctxs := make([]context.Context, n)
			releases := make([]context.CancelFunc, n)
			for i := range n {
				id := credentialIdentity{
					instanceID: fmt.Sprintf("ins_%026d", i),
					serial:     fmt.Sprintf("ser_%d", i),
				}
				ctxs[i], releases[i] = p.watchCredential(t.Context(), id, expires)
			}
			defer func() {
				for _, rel := range releases {
					rel()
				}
			}()
			synctest.Wait()

			time.Sleep(2 * credentialRecheckInterval)
			synctest.Wait()

			for i := range n {
				if ctxs[i].Err() != context.Canceled {
					t.Fatalf("timed-out identity #%d was not revoked fail-closed: err=%v", i, ctxs[i].Err())
				}
			}
		})
	})

	t.Run("backlog_waves_share_tick_deadline_and_fail_closed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const n = 18 * credentialRecheckBatchSize
			resolver := &batchTestResolver{
				delay:   700 * time.Millisecond,
				revoked: map[credentialIdentity]bool{},
			}
			p := &CredentialProxy{Resolver: resolver}
			expires := time.Now().Add(time.Hour)
			ctxs := make([]context.Context, n)
			releases := make([]context.CancelFunc, n)
			for i := range n {
				id := credentialIdentity{
					instanceID: fmt.Sprintf("ins_%026d", i),
					serial:     fmt.Sprintf("ser_%d", i),
				}
				ctxs[i], releases[i] = p.watchCredential(t.Context(), id, expires)
			}
			defer func() {
				for _, rel := range releases {
					rel()
				}
			}()
			synctest.Wait()

			time.Sleep(2 * credentialRecheckInterval)
			synctest.Wait()

			resolver.mu.Lock()
			peak := resolver.peakConcurrency
			calls := resolver.batchCalls
			resolver.mu.Unlock()
			if peak != credentialRecheckMaxConcurrency {
				t.Fatalf("peakConcurrency = %d, want %d", peak, credentialRecheckMaxConcurrency)
			}
			if calls < 18 {
				t.Fatalf("batchCalls = %d, want >= 18", calls)
			}

			var alive, canceled int
			for _, ctx := range ctxs {
				if ctx.Err() == nil {
					alive++
				} else if ctx.Err() == context.Canceled {
					canceled++
				}
			}
			wantAlive := 16 * credentialRecheckBatchSize
			wantCanceled := 2 * credentialRecheckBatchSize
			if alive != wantAlive || canceled != wantCanceled {
				t.Fatalf("backlog result: alive=%d (want %d), canceled=%d (want %d)", alive, wantAlive, canceled, wantCanceled)
			}
		})
	})

	t.Run("batch_error_fails_closed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const n = 512
			resolver := &batchTestResolver{
				batchErr: errors.New("database unavailable"),
				revoked:  map[credentialIdentity]bool{},
			}
			p := &CredentialProxy{Resolver: resolver}
			expires := time.Now().Add(time.Hour)
			ctxs := make([]context.Context, n)
			releases := make([]context.CancelFunc, n)
			for i := range n {
				id := credentialIdentity{
					instanceID: fmt.Sprintf("ins_%026d", i),
					serial:     fmt.Sprintf("ser_%d", i),
				}
				ctxs[i], releases[i] = p.watchCredential(t.Context(), id, expires)
			}
			defer func() {
				for _, rel := range releases {
					rel()
				}
			}()
			synctest.Wait()

			time.Sleep(credentialRecheckInterval)
			synctest.Wait()
			for i := range n {
				if ctxs[i].Err() != context.Canceled {
					t.Fatalf("errored batch identity #%d was not revoked fail-closed: err=%v", i, ctxs[i].Err())
				}
			}
		})
	})
}

type blockingBatchTestResolver struct {
	fakeResolver
	mu              sync.Mutex
	batchCalls      int
	singleCalls     int
	inFlight        int
	peakConcurrency int
	blockBatch      <-chan struct{}
	batchDelay      time.Duration
}

func (r *blockingBatchTestResolver) ResolveCaller(_ context.Context, _, _ string) (Upstream, error) {
	r.mu.Lock()
	r.singleCalls++
	r.inFlight++
	if r.inFlight > r.peakConcurrency {
		r.peakConcurrency = r.inFlight
	}
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		r.inFlight--
		r.mu.Unlock()
	}()

	return Upstream{}, nil
}

func (r *blockingBatchTestResolver) ResolveCallers(ctx context.Context, callers []CredentialCaller) (map[CredentialCaller]bool, error) {
	r.mu.Lock()
	r.batchCalls++
	r.inFlight++
	if r.inFlight > r.peakConcurrency {
		r.peakConcurrency = r.inFlight
	}
	blockCh := r.blockBatch
	delay := r.batchDelay
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		r.inFlight--
		r.mu.Unlock()
	}()

	if blockCh != nil {
		<-blockCh
	} else if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	out := make(map[CredentialCaller]bool, len(callers))
	for _, c := range callers {
		out[c] = true
	}
	return out, nil
}

type singleOnlyTestResolver struct {
	fakeResolver
	mu              sync.Mutex
	singleCalls     int
	inFlight        int
	peakConcurrency int
	delay           time.Duration
	block           <-chan struct{}
}

func (r *singleOnlyTestResolver) ResolveCaller(ctx context.Context, _, _ string) (Upstream, error) {
	r.mu.Lock()
	r.singleCalls++
	r.inFlight++
	if r.inFlight > r.peakConcurrency {
		r.peakConcurrency = r.inFlight
	}
	blockCh := r.block
	delay := r.delay
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		r.inFlight--
		r.mu.Unlock()
	}()

	if blockCh != nil {
		<-blockCh
	} else if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return Upstream{}, ctx.Err()
		}
	}
	return Upstream{}, nil
}

func TestCredentialRevocationProxyWideConcurrencyCap(t *testing.T) {
	t.Run("stuck_batch_wave_caps_overlapping_batch_and_single_ticks_and_fails_closed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			releaseWave1 := make(chan struct{})
			unblockWave1 := sync.OnceFunc(func() { close(releaseWave1) })
			defer unblockWave1()
			resolver := &blockingBatchTestResolver{blockBatch: releaseWave1}
			p := &CredentialProxy{Resolver: resolver}
			expires := time.Now().Add(time.Hour)

			const wave1Count = credentialRecheckMaxConcurrency * credentialRecheckBatchSize
			wave1Ctxs := make([]context.Context, wave1Count)
			wave1Releases := make([]context.CancelFunc, wave1Count)
			for i := range wave1Count {
				id := credentialIdentity{
					instanceID: fmt.Sprintf("ins_w1_%023d", i),
					serial:     fmt.Sprintf("ser_w1_%d", i),
				}
				wave1Ctxs[i], wave1Releases[i] = p.watchCredential(t.Context(), id, expires)
			}
			defer func() {
				for _, rel := range wave1Releases {
					rel()
				}
			}()
			synctest.Wait()

			time.Sleep(credentialRecheckInterval)
			synctest.Wait()
			resolver.mu.Lock()
			if resolver.inFlight != credentialRecheckMaxConcurrency ||
				resolver.peakConcurrency != credentialRecheckMaxConcurrency ||
				resolver.batchCalls != credentialRecheckMaxConcurrency {
				resolver.mu.Unlock()
				t.Fatalf("after tick 1: inFlight=%d peak=%d batchCalls=%d, want all %d",
					resolver.inFlight, resolver.peakConcurrency, resolver.batchCalls, credentialRecheckMaxConcurrency)
			}
			resolver.mu.Unlock()

			const wave2Count = 2 * credentialRecheckBatchSize
			wave2Ctxs := make([]context.Context, wave2Count)
			wave2Releases := make([]context.CancelFunc, wave2Count)
			for i := range wave2Count {
				id := credentialIdentity{
					instanceID: fmt.Sprintf("ins_w2_%023d", i),
					serial:     fmt.Sprintf("ser_w2_%d", i),
				}
				wave2Ctxs[i], wave2Releases[i] = p.watchCredential(t.Context(), id, expires)
			}
			defer func() {
				for _, rel := range wave2Releases {
					rel()
				}
			}()
			synctest.Wait()

			time.Sleep(credentialRecheckInterval)
			synctest.Wait()
			resolver.mu.Lock()
			if resolver.peakConcurrency != credentialRecheckMaxConcurrency || resolver.batchCalls != credentialRecheckMaxConcurrency {
				resolver.mu.Unlock()
				t.Fatalf("during tick 2 saturation: peak=%d batchCalls=%d, want %d",
					resolver.peakConcurrency, resolver.batchCalls, credentialRecheckMaxConcurrency)
			}
			resolver.mu.Unlock()
			for i, ctx := range wave2Ctxs {
				if ctx.Err() != nil {
					t.Fatalf("wave 2 watch #%d canceled before deadline: %v", i, ctx.Err())
				}
			}

			time.Sleep(credentialRecheckInterval)
			synctest.Wait()
			for i, ctx := range wave2Ctxs {
				if ctx.Err() != context.Canceled {
					t.Fatalf("wave 2 watch #%d not revoked fail-closed on deadline: err=%v", i, ctx.Err())
				}
			}
			resolver.mu.Lock()
			if resolver.peakConcurrency != credentialRecheckMaxConcurrency || resolver.batchCalls != credentialRecheckMaxConcurrency {
				resolver.mu.Unlock()
				t.Fatalf("after tick 2 deadline: peak=%d batchCalls=%d, want %d",
					resolver.peakConcurrency, resolver.batchCalls, credentialRecheckMaxConcurrency)
			}
			resolver.mu.Unlock()

			singleCtx, singleRelease := p.watchCredential(t.Context(), credentialIdentity{
				instanceID: "ins_single_0000000000000000001",
				serial:     "ser_single_1",
			}, expires)
			defer singleRelease()
			synctest.Wait()

			time.Sleep(credentialRecheckInterval)
			synctest.Wait()
			resolver.mu.Lock()
			if resolver.peakConcurrency != credentialRecheckMaxConcurrency || resolver.singleCalls != 0 {
				resolver.mu.Unlock()
				t.Fatalf("during single-caller saturation: peak=%d singleCalls=%d, want %d and 0",
					resolver.peakConcurrency, resolver.singleCalls, credentialRecheckMaxConcurrency)
			}
			resolver.mu.Unlock()
			if singleCtx.Err() != nil {
				t.Fatalf("single watch canceled before deadline: %v", singleCtx.Err())
			}

			time.Sleep(credentialRecheckInterval)
			synctest.Wait()
			if singleCtx.Err() != context.Canceled {
				t.Fatalf("single watch not revoked fail-closed on deadline: err=%v", singleCtx.Err())
			}
			resolver.mu.Lock()
			if resolver.peakConcurrency != credentialRecheckMaxConcurrency || resolver.singleCalls != 0 {
				resolver.mu.Unlock()
				t.Fatalf("after single-caller deadline: peak=%d singleCalls=%d, want %d and 0",
					resolver.peakConcurrency, resolver.singleCalls, credentialRecheckMaxConcurrency)
			}
			resolver.mu.Unlock()

			unblockWave1()
			synctest.Wait()
			for i, ctx := range wave1Ctxs {
				if ctx.Err() != context.Canceled {
					t.Fatalf("wave 1 watch #%d not revoked fail-closed after unblock: err=%v", i, ctx.Err())
				}
			}
			resolver.mu.Lock()
			inFlight := resolver.inFlight
			peak := resolver.peakConcurrency
			resolver.mu.Unlock()
			p.watchMu.Lock()
			remaining := len(p.watches)
			loopRunning := p.revocationStop != nil
			p.watchMu.Unlock()
			if inFlight != 0 || peak != credentialRecheckMaxConcurrency || remaining != 0 || loopRunning || len(p.recheckSemaphore()) != 0 {
				t.Fatalf("after cleanup: inFlight=%d peak=%d remaining=%d loopRunning=%v semLen=%d",
					inFlight, peak, remaining, loopRunning, len(p.recheckSemaphore()))
			}
		})
	})

	t.Run("waiting_batch_proceeds_when_slots_open_before_deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			releaseWave1 := make(chan struct{})
			unblockWave1 := sync.OnceFunc(func() { close(releaseWave1) })
			defer unblockWave1()
			resolver := &blockingBatchTestResolver{blockBatch: releaseWave1}
			p := &CredentialProxy{Resolver: resolver}
			expires := time.Now().Add(time.Hour)

			const wave1Count = credentialRecheckMaxConcurrency * credentialRecheckBatchSize
			wave1Ctxs := make([]context.Context, wave1Count)
			wave1Releases := make([]context.CancelFunc, wave1Count)
			for i := range wave1Count {
				id := credentialIdentity{
					instanceID: fmt.Sprintf("ins_ho1_%022d", i),
					serial:     fmt.Sprintf("ser_ho1_%d", i),
				}
				wave1Ctxs[i], wave1Releases[i] = p.watchCredential(t.Context(), id, expires)
			}
			defer func() {
				for _, rel := range wave1Releases {
					rel()
				}
			}()
			synctest.Wait()

			time.Sleep(credentialRecheckInterval)
			synctest.Wait()

			const wave2Count = 2 * credentialRecheckBatchSize
			wave2Ctxs := make([]context.Context, wave2Count)
			wave2Releases := make([]context.CancelFunc, wave2Count)
			for i := range wave2Count {
				id := credentialIdentity{
					instanceID: fmt.Sprintf("ins_ho2_%022d", i),
					serial:     fmt.Sprintf("ser_ho2_%d", i),
				}
				wave2Ctxs[i], wave2Releases[i] = p.watchCredential(t.Context(), id, expires)
			}
			defer func() {
				for _, rel := range wave2Releases {
					rel()
				}
			}()
			resolver.mu.Lock()
			resolver.blockBatch = nil
			resolver.batchDelay = 100 * time.Millisecond
			resolver.mu.Unlock()
			synctest.Wait()

			time.Sleep(credentialRecheckInterval)
			synctest.Wait()
			time.Sleep(400 * time.Millisecond)
			synctest.Wait()

			unblockWave1()
			synctest.Wait()
			time.Sleep(100 * time.Millisecond)
			synctest.Wait()

			resolver.mu.Lock()
			peak := resolver.peakConcurrency
			batchCalls := resolver.batchCalls
			inFlight := resolver.inFlight
			resolver.mu.Unlock()
			if peak != credentialRecheckMaxConcurrency {
				t.Fatalf("peakConcurrency = %d, want %d", peak, credentialRecheckMaxConcurrency)
			}
			if batchCalls != credentialRecheckMaxConcurrency+2 {
				t.Fatalf("batchCalls = %d, want %d", batchCalls, credentialRecheckMaxConcurrency+2)
			}
			if inFlight != 0 || len(p.recheckSemaphore()) != 0 {
				t.Fatalf("after handoff: inFlight=%d semLen=%d, want 0", inFlight, len(p.recheckSemaphore()))
			}
			for i, ctx := range wave1Ctxs {
				if ctx.Err() != context.Canceled {
					t.Fatalf("overdue wave 1 watch #%d not revoked: err=%v", i, ctx.Err())
				}
			}
			for i, ctx := range wave2Ctxs {
				if ctx.Err() != nil {
					t.Fatalf("wave 2 watch #%d canceled despite slot freeing before deadline: err=%v", i, ctx.Err())
				}
			}
		})
	})

	t.Run("single_caller_overlapping_waves_and_tick_boundary", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const n = credentialRecheckMaxConcurrency + 2
			resolver := &singleOnlyTestResolver{delay: 700 * time.Millisecond}
			p := &CredentialProxy{Resolver: resolver}
			expires := time.Now().Add(time.Hour)

			ctxs := make([]context.Context, n)
			releases := make([]context.CancelFunc, n)
			for i := range n {
				id := credentialIdentity{
					instanceID: fmt.Sprintf("ins_s1_%023d", i),
					serial:     fmt.Sprintf("ser_s1_%d", i),
				}
				ctxs[i], releases[i] = p.watchCredential(t.Context(), id, expires)
			}
			defer func() {
				for _, rel := range releases {
					rel()
				}
			}()
			synctest.Wait()

			time.Sleep(2 * credentialRecheckInterval)
			synctest.Wait()

			resolver.mu.Lock()
			peak := resolver.peakConcurrency
			calls := resolver.singleCalls
			resolver.mu.Unlock()
			if peak != credentialRecheckMaxConcurrency {
				t.Fatalf("single-caller peakConcurrency = %d, want %d", peak, credentialRecheckMaxConcurrency)
			}
			if calls < n {
				t.Fatalf("singleCalls = %d, want >= %d", calls, n)
			}

			var alive, canceled int
			for _, ctx := range ctxs {
				if ctx.Err() == nil {
					alive++
				} else if ctx.Err() == context.Canceled {
					canceled++
				}
			}
			if alive != credentialRecheckMaxConcurrency || canceled != 2 {
				t.Fatalf("single-caller backlog result: alive=%d (want %d), canceled=%d (want 2)",
					alive, credentialRecheckMaxConcurrency, canceled)
			}
		})
	})

	t.Run("single_caller_stuck_wave_caps_concurrency_and_fails_closed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			releaseWave1 := make(chan struct{})
			unblockWave1 := sync.OnceFunc(func() { close(releaseWave1) })
			defer unblockWave1()
			resolver := &singleOnlyTestResolver{block: releaseWave1}
			p := &CredentialProxy{Resolver: resolver}
			expires := time.Now().Add(time.Hour)

			wave1Ctxs := make([]context.Context, credentialRecheckMaxConcurrency)
			wave1Releases := make([]context.CancelFunc, credentialRecheckMaxConcurrency)
			for i := range credentialRecheckMaxConcurrency {
				id := credentialIdentity{
					instanceID: fmt.Sprintf("ins_ss1_%022d", i),
					serial:     fmt.Sprintf("ser_ss1_%d", i),
				}
				wave1Ctxs[i], wave1Releases[i] = p.watchCredential(t.Context(), id, expires)
			}
			defer func() {
				for _, rel := range wave1Releases {
					rel()
				}
			}()
			synctest.Wait()

			time.Sleep(credentialRecheckInterval)
			synctest.Wait()
			resolver.mu.Lock()
			if resolver.inFlight != credentialRecheckMaxConcurrency || resolver.peakConcurrency != credentialRecheckMaxConcurrency {
				resolver.mu.Unlock()
				t.Fatalf("after tick 1: inFlight=%d peak=%d, want %d",
					resolver.inFlight, resolver.peakConcurrency, credentialRecheckMaxConcurrency)
			}
			resolver.mu.Unlock()

			wave2Ctxs := make([]context.Context, 4)
			wave2Releases := make([]context.CancelFunc, 4)
			for i := range wave2Ctxs {
				id := credentialIdentity{
					instanceID: fmt.Sprintf("ins_ss2_%022d", i),
					serial:     fmt.Sprintf("ser_ss2_%d", i),
				}
				wave2Ctxs[i], wave2Releases[i] = p.watchCredential(t.Context(), id, expires)
			}
			defer func() {
				for _, rel := range wave2Releases {
					rel()
				}
			}()
			discParent, discCancel := context.WithCancel(t.Context())
			discCtx, discRelease := p.watchCredential(discParent, credentialIdentity{
				instanceID: "ins_disc_000000000000000000001",
				serial:     "ser_disc_1",
			}, expires)
			defer discRelease()
			synctest.Wait()

			time.Sleep(credentialRecheckInterval)
			synctest.Wait()
			resolver.mu.Lock()
			if resolver.singleCalls != credentialRecheckMaxConcurrency || resolver.peakConcurrency != credentialRecheckMaxConcurrency {
				resolver.mu.Unlock()
				t.Fatalf("during tick 2 saturation: singleCalls=%d peak=%d, want %d",
					resolver.singleCalls, resolver.peakConcurrency, credentialRecheckMaxConcurrency)
			}
			resolver.mu.Unlock()

			discCancel()
			synctest.Wait()
			if discCtx.Err() != context.Canceled {
				t.Fatalf("disconnected watch err = %v, want context.Canceled", discCtx.Err())
			}

			time.Sleep(credentialRecheckInterval)
			synctest.Wait()
			for i, ctx := range wave2Ctxs {
				if ctx.Err() != context.Canceled {
					t.Fatalf("wave 2 single watch #%d not revoked fail-closed: err=%v", i, ctx.Err())
				}
			}
			resolver.mu.Lock()
			if resolver.singleCalls != credentialRecheckMaxConcurrency || resolver.peakConcurrency != credentialRecheckMaxConcurrency {
				resolver.mu.Unlock()
				t.Fatalf("after tick 2 deadline: singleCalls=%d peak=%d, want %d",
					resolver.singleCalls, resolver.peakConcurrency, credentialRecheckMaxConcurrency)
			}
			resolver.mu.Unlock()

			unblockWave1()
			synctest.Wait()
			for i, ctx := range wave1Ctxs {
				if ctx.Err() != context.Canceled {
					t.Fatalf("wave 1 single watch #%d not revoked after unblock: err=%v", i, ctx.Err())
				}
			}
			p.watchMu.Lock()
			remaining := len(p.watches)
			loopRunning := p.revocationStop != nil
			p.watchMu.Unlock()
			if remaining != 0 || loopRunning || len(p.recheckSemaphore()) != 0 {
				t.Fatalf("after cleanup: remaining=%d loopRunning=%v semLen=%d",
					remaining, loopRunning, len(p.recheckSemaphore()))
			}
		})
	})

	t.Run("close_unblocks_waiting_workers_and_clone_uses_independent_cap", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			releaseWave1 := make(chan struct{})
			unblockWave1 := sync.OnceFunc(func() { close(releaseWave1) })
			defer unblockWave1()
			resolver := &blockingBatchTestResolver{blockBatch: releaseWave1}
			p := &CredentialProxy{Resolver: resolver}
			expires := time.Now().Add(time.Hour)

			const wave1Count = credentialRecheckMaxConcurrency * credentialRecheckBatchSize
			wave1Ctxs := make([]context.Context, wave1Count)
			wave1Releases := make([]context.CancelFunc, wave1Count)
			for i := range wave1Count {
				id := credentialIdentity{
					instanceID: fmt.Sprintf("ins_cl1_%022d", i),
					serial:     fmt.Sprintf("ser_cl1_%d", i),
				}
				wave1Ctxs[i], wave1Releases[i] = p.watchCredential(t.Context(), id, expires)
			}
			defer func() {
				for _, rel := range wave1Releases {
					rel()
				}
			}()
			synctest.Wait()

			time.Sleep(credentialRecheckInterval)
			synctest.Wait()

			cloneResolver := &batchTestResolver{revoked: map[credentialIdentity]bool{}}
			clone := p.Clone()
			clone.Resolver = cloneResolver
			cloneCtxA, cloneRelA := clone.watchCredential(t.Context(), credentialIdentity{"ins_clone_a", "ser_a"}, expires)
			cloneCtxB, cloneRelB := clone.watchCredential(t.Context(), credentialIdentity{"ins_clone_b", "ser_b"}, expires)
			defer cloneRelA()
			defer cloneRelB()

			const wave2Count = 2 * credentialRecheckBatchSize
			wave2IDs := make([]credentialIdentity, wave2Count)
			wave2Ctxs := make([]context.Context, wave2Count)
			wave2Releases := make([]context.CancelFunc, wave2Count)
			for i := range wave2Count {
				wave2IDs[i] = credentialIdentity{
					instanceID: fmt.Sprintf("ins_cl2_%022d", i),
					serial:     fmt.Sprintf("ser_cl2_%d", i),
				}
				wave2Ctxs[i], wave2Releases[i] = p.watchCredential(t.Context(), wave2IDs[i], expires)
			}
			defer func() {
				for _, rel := range wave2Releases {
					rel()
				}
			}()
			wave2Watches := make([]*credentialWatch, wave2Count)
			p.watchMu.RLock()
			for i, id := range wave2IDs {
				wave2Watches[i] = p.watches[id]
			}
			p.watchMu.RUnlock()
			synctest.Wait()

			time.Sleep(credentialRecheckInterval)
			synctest.Wait()
			cloneResolver.mu.Lock()
			cloneCalls := cloneResolver.batchCalls
			cloneResolver.mu.Unlock()
			if cloneCalls != 1 || cloneCtxA.Err() != nil || cloneCtxB.Err() != nil {
				t.Fatalf("clone was blocked by parent semaphore: cloneCalls=%d errA=%v errB=%v",
					cloneCalls, cloneCtxA.Err(), cloneCtxB.Err())
			}
			for i, watch := range wave2Watches {
				if !watch.inFlight.Load() {
					t.Fatalf("wave 2 watch #%d was not dispatched before Close", i)
				}
			}

			if err := p.Close(t.Context()); err != nil {
				t.Fatalf("Close failed: %v", err)
			}
			synctest.Wait()
			for i, ctx := range wave1Ctxs {
				if ctx.Err() != context.Canceled {
					t.Fatalf("wave 1 watch #%d not canceled by Close: %v", i, ctx.Err())
				}
			}
			for i, ctx := range wave2Ctxs {
				if ctx.Err() != context.Canceled {
					t.Fatalf("wave 2 watch #%d not canceled by Close: %v", i, ctx.Err())
				}
				if wave2Watches[i].inFlight.Load() {
					t.Fatalf("wave 2 waiting worker #%d did not exit on Close before wave 1 unblocked", i)
				}
			}
			if len(p.recheckSemaphore()) != credentialRecheckMaxConcurrency {
				t.Fatalf("semLen after Close before unblock = %d, want %d", len(p.recheckSemaphore()), credentialRecheckMaxConcurrency)
			}

			unblockWave1()
			cloneRelA()
			cloneRelB()
			synctest.Wait()

			resolver.mu.Lock()
			inFlight := resolver.inFlight
			peak := resolver.peakConcurrency
			batchCalls := resolver.batchCalls
			resolver.mu.Unlock()
			if inFlight != 0 || peak != credentialRecheckMaxConcurrency || batchCalls != credentialRecheckMaxConcurrency || len(p.recheckSemaphore()) != 0 {
				t.Fatalf("after Close cleanup: inFlight=%d peak=%d batchCalls=%d semLen=%d",
					inFlight, peak, batchCalls, len(p.recheckSemaphore()))
			}
		})
	})

	t.Run("same_tick_unclaimed_batch_backlog_fails_closed_at_deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			releaseWave1 := make(chan struct{})
			unblockWave1 := sync.OnceFunc(func() { close(releaseWave1) })
			defer unblockWave1()
			resolver := &blockingBatchTestResolver{blockBatch: releaseWave1}
			p := &CredentialProxy{Resolver: resolver}
			expires := time.Now().Add(time.Hour)

			const total = (credentialRecheckMaxConcurrency + 1) * credentialRecheckBatchSize
			ids := make([]credentialIdentity, total)
			ctxs := make([]context.Context, total)
			releases := make([]context.CancelFunc, total)
			for i := range total {
				ids[i] = credentialIdentity{
					instanceID: fmt.Sprintf("ins_ub_%023d", i),
					serial:     fmt.Sprintf("ser_ub_%d", i),
				}
				ctxs[i], releases[i] = p.watchCredential(t.Context(), ids[i], expires)
			}
			defer func() {
				for _, rel := range releases {
					rel()
				}
			}()
			watches := make([]*credentialWatch, total)
			p.watchMu.RLock()
			for i, id := range ids {
				watches[i] = p.watches[id]
			}
			p.watchMu.RUnlock()
			synctest.Wait()

			time.Sleep(credentialRecheckInterval)
			synctest.Wait()
			resolver.mu.Lock()
			if resolver.inFlight != credentialRecheckMaxConcurrency ||
				resolver.peakConcurrency != credentialRecheckMaxConcurrency ||
				resolver.batchCalls != credentialRecheckMaxConcurrency {
				resolver.mu.Unlock()
				t.Fatalf("after tick 1: inFlight=%d peak=%d batchCalls=%d, want %d",
					resolver.inFlight, resolver.peakConcurrency, resolver.batchCalls, credentialRecheckMaxConcurrency)
			}
			resolver.mu.Unlock()
			if len(p.recheckSemaphore()) != credentialRecheckMaxConcurrency {
				t.Fatalf("semLen after tick 1 = %d, want %d", len(p.recheckSemaphore()), credentialRecheckMaxConcurrency)
			}
			for i, ctx := range ctxs {
				if ctx.Err() != nil {
					t.Fatalf("watch #%d canceled before deadline: %v", i, ctx.Err())
				}
			}

			time.Sleep(credentialRecheckInterval)
			synctest.Wait()
			var alive, canceled int
			p.watchMu.RLock()
			for i, ctx := range ctxs {
				switch ctx.Err() {
				case nil:
					alive++
				case context.Canceled:
					canceled++
					if watches[i].inFlight.Load() {
						p.watchMu.RUnlock()
						t.Fatalf("swept unclaimed watch #%d retained inFlight=true", i)
					}
					if p.watches[ids[i]] != nil {
						p.watchMu.RUnlock()
						t.Fatalf("swept unclaimed watch #%d remained in p.watches", i)
					}
				default:
					p.watchMu.RUnlock()
					t.Fatalf("watch #%d unexpected err: %v", i, ctx.Err())
				}
			}
			p.watchMu.RUnlock()
			wantAlive := credentialRecheckMaxConcurrency * credentialRecheckBatchSize
			wantCanceled := credentialRecheckBatchSize
			if alive != wantAlive || canceled != wantCanceled {
				t.Fatalf("at deadline before unblock: alive=%d (want %d), canceled=%d (want %d)",
					alive, wantAlive, canceled, wantCanceled)
			}
			resolver.mu.Lock()
			if resolver.inFlight != credentialRecheckMaxConcurrency ||
				resolver.peakConcurrency != credentialRecheckMaxConcurrency ||
				resolver.batchCalls != credentialRecheckMaxConcurrency ||
				resolver.singleCalls != 0 {
				resolver.mu.Unlock()
				t.Fatalf("at deadline before unblock: inFlight=%d peak=%d batchCalls=%d singleCalls=%d",
					resolver.inFlight, resolver.peakConcurrency, resolver.batchCalls, resolver.singleCalls)
			}
			resolver.mu.Unlock()
			if len(p.recheckSemaphore()) != credentialRecheckMaxConcurrency {
				t.Fatalf("semLen before unblock = %d, want %d", len(p.recheckSemaphore()), credentialRecheckMaxConcurrency)
			}

			time.Sleep(credentialRecheckInterval)
			synctest.Wait()
			resolver.mu.Lock()
			if resolver.batchCalls != credentialRecheckMaxConcurrency || resolver.peakConcurrency != credentialRecheckMaxConcurrency {
				resolver.mu.Unlock()
				t.Fatalf("after additional tick before unblock: batchCalls=%d peak=%d, want %d",
					resolver.batchCalls, resolver.peakConcurrency, credentialRecheckMaxConcurrency)
			}
			resolver.mu.Unlock()

			unblockWave1()
			synctest.Wait()
			for i, ctx := range ctxs {
				if ctx.Err() != context.Canceled {
					t.Fatalf("watch #%d not canceled after unblock: %v", i, ctx.Err())
				}
				if watches[i].inFlight.Load() {
					t.Fatalf("watch #%d retained inFlight=true after unblock", i)
				}
			}
			resolver.mu.Lock()
			inFlight := resolver.inFlight
			peak := resolver.peakConcurrency
			batchCalls := resolver.batchCalls
			singleCalls := resolver.singleCalls
			resolver.mu.Unlock()
			p.watchMu.Lock()
			remaining := len(p.watches)
			loopRunning := p.revocationStop != nil
			p.watchMu.Unlock()
			if inFlight != 0 || peak != credentialRecheckMaxConcurrency || batchCalls != credentialRecheckMaxConcurrency ||
				singleCalls != 0 || remaining != 0 || loopRunning || len(p.recheckSemaphore()) != 0 {
				t.Fatalf("after unblock cleanup: inFlight=%d peak=%d batchCalls=%d singleCalls=%d remaining=%d loopRunning=%v semLen=%d",
					inFlight, peak, batchCalls, singleCalls, remaining, loopRunning, len(p.recheckSemaphore()))
			}
		})
	})

	t.Run("same_tick_unclaimed_single_caller_backlog_fails_closed_at_deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			releaseWave1 := make(chan struct{})
			unblockWave1 := sync.OnceFunc(func() { close(releaseWave1) })
			defer unblockWave1()
			resolver := &singleOnlyTestResolver{block: releaseWave1}
			p := &CredentialProxy{Resolver: resolver}
			expires := time.Now().Add(time.Hour)

			const total = credentialRecheckMaxConcurrency + 1
			ids := make([]credentialIdentity, total)
			ctxs := make([]context.Context, total)
			releases := make([]context.CancelFunc, total)
			for i := range total {
				ids[i] = credentialIdentity{
					instanceID: fmt.Sprintf("ins_us_%023d", i),
					serial:     fmt.Sprintf("ser_us_%d", i),
				}
				ctxs[i], releases[i] = p.watchCredential(t.Context(), ids[i], expires)
			}
			defer func() {
				for _, rel := range releases {
					rel()
				}
			}()
			watches := make([]*credentialWatch, total)
			p.watchMu.RLock()
			for i, id := range ids {
				watches[i] = p.watches[id]
			}
			p.watchMu.RUnlock()
			synctest.Wait()

			time.Sleep(credentialRecheckInterval)
			synctest.Wait()
			resolver.mu.Lock()
			if resolver.inFlight != credentialRecheckMaxConcurrency ||
				resolver.peakConcurrency != credentialRecheckMaxConcurrency ||
				resolver.singleCalls != credentialRecheckMaxConcurrency {
				resolver.mu.Unlock()
				t.Fatalf("after tick 1: inFlight=%d peak=%d singleCalls=%d, want %d",
					resolver.inFlight, resolver.peakConcurrency, resolver.singleCalls, credentialRecheckMaxConcurrency)
			}
			resolver.mu.Unlock()
			if len(p.recheckSemaphore()) != credentialRecheckMaxConcurrency {
				t.Fatalf("semLen after tick 1 = %d, want %d", len(p.recheckSemaphore()), credentialRecheckMaxConcurrency)
			}

			time.Sleep(credentialRecheckInterval)
			synctest.Wait()
			var alive, canceled int
			p.watchMu.RLock()
			for i, ctx := range ctxs {
				switch ctx.Err() {
				case nil:
					alive++
				case context.Canceled:
					canceled++
					if watches[i].inFlight.Load() {
						p.watchMu.RUnlock()
						t.Fatalf("swept unclaimed single watch #%d retained inFlight=true", i)
					}
					if p.watches[ids[i]] != nil {
						p.watchMu.RUnlock()
						t.Fatalf("swept unclaimed single watch #%d remained in p.watches", i)
					}
				default:
					p.watchMu.RUnlock()
					t.Fatalf("single watch #%d unexpected err: %v", i, ctx.Err())
				}
			}
			p.watchMu.RUnlock()
			if alive != credentialRecheckMaxConcurrency || canceled != 1 {
				t.Fatalf("at deadline before unblock: alive=%d (want %d), canceled=%d (want 1)",
					alive, credentialRecheckMaxConcurrency, canceled)
			}
			resolver.mu.Lock()
			if resolver.inFlight != credentialRecheckMaxConcurrency ||
				resolver.peakConcurrency != credentialRecheckMaxConcurrency ||
				resolver.singleCalls != credentialRecheckMaxConcurrency {
				resolver.mu.Unlock()
				t.Fatalf("at deadline before unblock: inFlight=%d peak=%d singleCalls=%d, want %d",
					resolver.inFlight, resolver.peakConcurrency, resolver.singleCalls, credentialRecheckMaxConcurrency)
			}
			resolver.mu.Unlock()
			if len(p.recheckSemaphore()) != credentialRecheckMaxConcurrency {
				t.Fatalf("semLen before unblock = %d, want %d", len(p.recheckSemaphore()), credentialRecheckMaxConcurrency)
			}

			time.Sleep(credentialRecheckInterval)
			synctest.Wait()
			resolver.mu.Lock()
			if resolver.singleCalls != credentialRecheckMaxConcurrency || resolver.peakConcurrency != credentialRecheckMaxConcurrency {
				resolver.mu.Unlock()
				t.Fatalf("after additional tick before unblock: singleCalls=%d peak=%d, want %d",
					resolver.singleCalls, resolver.peakConcurrency, credentialRecheckMaxConcurrency)
			}
			resolver.mu.Unlock()

			unblockWave1()
			synctest.Wait()
			for i, ctx := range ctxs {
				if ctx.Err() != context.Canceled {
					t.Fatalf("single watch #%d not canceled after unblock: %v", i, ctx.Err())
				}
				if watches[i].inFlight.Load() {
					t.Fatalf("single watch #%d retained inFlight=true after unblock", i)
				}
			}
			resolver.mu.Lock()
			inFlight := resolver.inFlight
			peak := resolver.peakConcurrency
			singleCalls := resolver.singleCalls
			resolver.mu.Unlock()
			p.watchMu.Lock()
			remaining := len(p.watches)
			loopRunning := p.revocationStop != nil
			p.watchMu.Unlock()
			if inFlight != 0 || peak != credentialRecheckMaxConcurrency || singleCalls != credentialRecheckMaxConcurrency ||
				remaining != 0 || loopRunning || len(p.recheckSemaphore()) != 0 {
				t.Fatalf("after unblock cleanup: inFlight=%d peak=%d singleCalls=%d remaining=%d loopRunning=%v semLen=%d",
					inFlight, peak, singleCalls, remaining, loopRunning, len(p.recheckSemaphore()))
			}
		})
	})
}
