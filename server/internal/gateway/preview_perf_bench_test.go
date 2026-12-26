package gateway

import (
	"crypto/tls"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

func startPreviewTLSBackend(tb testing.TB, nextProtos []string, h http.Handler) (string, tls.Certificate) {
	tb.Helper()
	serverCert := benchSelfSignedCert(tb, "preview-runtime-server")
	clientCert := benchSelfSignedCert(tb, "preview-platform-client")
	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	tlsLn := tls.NewListener(rawLn, &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCert},
		ClientAuth:   tls.RequireAnyClientCert,
		NextProtos:   nextProtos,
	})
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: h}
	go func() { _ = srv.Serve(handshakeListener{Listener: tlsLn}) }()
	tb.Cleanup(func() {
		_ = srv.Close()
		_ = tlsLn.Close()
	})
	return rawLn.Addr().String(), clientCert
}

func BenchmarkPreviewProxyWarmRequests(b *testing.B) {
	backend := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	previewAddr, clientCert := startPreviewTLSBackend(b, []string{runtimeagent.PreviewALPN}, backend)
	instID := ids.New(ids.Instance)

	streams := &benchCountingStreams{addr: previewAddr}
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
	})

	reqURL := "https://5173-" + instID + ".preview.example/api/ping"
	warmReq := httptest.NewRequest(http.MethodGet, reqURL, nil)
	warmReq.Header.Set(AuthorizationHeader, "Bearer tok")
	warmRec := httptest.NewRecorder()
	p.ServeHTTP(warmRec, warmReq)
	if warmRec.Code != http.StatusOK {
		b.Fatalf("warmup status = %d, want 200", warmRec.Code)
	}

	dialsBefore := streams.dials.Load()
	reauthBefore := authz.reauthCnt.Load()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		req := httptest.NewRequest(http.MethodGet, reqURL, nil)
		req.Header.Set(AuthorizationHeader, "Bearer tok")
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status = %d, want 200", rec.Code)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(streams.dials.Load()-dialsBefore)/float64(b.N), "dials/op")
	b.ReportMetric(float64(authz.reauthCnt.Load()-reauthBefore)/float64(b.N), "reauths/op")
}
