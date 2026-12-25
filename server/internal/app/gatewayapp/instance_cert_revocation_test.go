package gatewayapp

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

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelstream "github.com/opengent7/opengent/server/internal/tunnel/stream"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type serialTrackingInstanceValidator struct {
	mu      sync.Mutex
	serials map[string]string
	ready   chan string
}

func (v *serialTrackingInstanceValidator) InstanceConnected(_ context.Context, id, serial string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.serials[id] != serial {
		return errors.New("serial mismatch")
	}
	return nil
}

func (v *serialTrackingInstanceValidator) InstanceMessage(context.Context, string, *tunnelv1.AgentMessage) error {
	return nil
}

func (v *serialTrackingInstanceValidator) InstanceDisconnected(context.Context, string) {}

func (v *serialTrackingInstanceValidator) InstanceCertificateRenewed(_ context.Context, id, oldSerial, newSerial string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.serials[id] != oldSerial {
		return errors.New("serial mismatch")
	}
	v.serials[id] = newSerial
	return nil
}

func (v *serialTrackingInstanceValidator) ValidateInstanceTunnel(_ context.Context, id, serial string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.serials[id] != serial {
		return errors.New("instance certificate serial was replaced")
	}
	return nil
}

func (v *serialTrackingInstanceValidator) ClaimInstanceTunnel(ctx context.Context, id, serial string, publish func() error) error {
	if err := v.ValidateInstanceTunnel(ctx, id, serial); err != nil {
		return err
	}
	return publish()
}

func (v *serialTrackingInstanceValidator) InstanceReady(_ context.Context, id string) {
	select {
	case v.ready <- id:
	default:
	}
}

type staticGatewayAuthorizer struct {
	route gateway.Route
}

func (a staticGatewayAuthorizer) AuthorizeToken(context.Context, string, string, bool) (gateway.Route, error) {
	return a.route, nil
}

func (a staticGatewayAuthorizer) AuthorizeTicket(context.Context, string, string, bool) (gateway.Route, error) {
	return a.route, nil
}

func (a staticGatewayAuthorizer) AuthorizePreviewTicket(context.Context, string, string, int, bool) (gateway.Route, error) {
	return a.route, nil
}

func (a staticGatewayAuthorizer) AuthorizeSession(context.Context, string, string, string, bool) (gateway.Route, error) {
	return a.route, nil
}

func (a staticGatewayAuthorizer) ReauthorizeSession(context.Context, string, string, string) (gateway.Route, error) {
	return a.route, nil
}

func testGatewayAppSelfSignedCert(t *testing.T, cn string) tls.Certificate {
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

func TestInstanceProxyIdleKeepAliveCannotReuseRevokedInstanceCertSerial(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("Test CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	hubTLS, err := ca.IssueServer([]string{"localhost"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	instID := ids.New(ids.Instance)
	instKey, _, err := pki.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	instCSR, err := pki.NewCSR(instKey, instID)
	if err != nil {
		t.Fatal(err)
	}
	instLeaf, err := ca.SignInstance(instCSR, instID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	instCert := tls.Certificate{Certificate: [][]byte{instLeaf.Raw}, PrivateKey: instKey}

	validator := &serialTrackingInstanceValidator{
		serials: map[string]string{instID: instLeaf.SerialNumber.Text(16)},
		ready:   make(chan string, 4),
	}
	hub := tunnel.NewHub(tunnel.HubConfig{
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Instances: validator,
		CA:        ca,
	})
	grpcLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = grpcLn.Close() }()
	gs := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{hubTLS},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    ca.Pool(),
	})))
	hub.Register(gs)
	go func() { _ = gs.Serve(grpcLn) }()
	defer gs.Stop()

	var upstreamHits atomic.Int64
	runtimeServerCert := testGatewayAppSelfSignedCert(t, "runtime-server")
	runtimeClientCert := testGatewayAppSelfSignedCert(t, "platform-client")
	upstreamLn, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{runtimeServerCert},
		ClientAuth:   tls.RequireAnyClientCert,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = upstreamLn.Close() }()
	upstreamSrv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			upstreamHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}),
	}
	go func() { _ = upstreamSrv.Serve(upstreamLn) }()
	defer func() { _ = upstreamSrv.Close() }()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	grpcConn, err := grpc.NewClient(grpcLn.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
		MinVersion:   tls.VersionTLS13,
		ServerName:   "localhost",
		Certificates: []tls.Certificate{instCert},
		RootCAs:      ca.Pool(),
	})))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = grpcConn.Close() }()
	client := tunnelv1.NewTunnelServiceClient(grpcConn)
	ctl, err := client.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := ctl.Send(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Hello{Hello: &tunnelv1.Hello{}}}); err != nil {
		t.Fatal(err)
	}
	if ack, err := ctl.Recv(); err != nil || ack.GetHelloAck().GetNodeId() != instID {
		t.Fatalf("tunnel connect ack: %v", err)
	}
	select {
	case <-validator.ready:
	case <-time.After(2 * time.Second):
		t.Fatal("instance tunnel never became ready")
	}

	go func() {
		for {
			msg, err := ctl.Recv()
			if err != nil {
				return
			}
			open := msg.GetOpenStream()
			if open == nil {
				continue
			}
			go func(streamID string) {
				raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", upstreamLn.Addr().String())
				if err != nil {
					return
				}
				data, err := client.OpenData(ctx)
				if err != nil {
					_ = raw.Close()
					return
				}
				if err := data.Send(&tunnelv1.DataFrame{StreamId: streamID}); err != nil {
					_ = raw.Close()
					return
				}
				done := make(chan struct{})
				tconn := tunnelstream.NewConn(streamID, data, func() { close(done) }, nil)
				defer func() {
					_ = tconn.Close()
					_ = raw.Close()
				}()
				go func() { _, _ = io.Copy(tconn, raw); _ = tconn.Close() }()
				_, _ = io.Copy(raw, tconn)
				<-done
			}(open.GetStreamId())
		}
	}()

	proxy := gateway.NewInstanceProxy(gateway.InstanceOptions{
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		EnvDomain: ".env.example",
		Authorizer: staticGatewayAuthorizer{route: gateway.Route{
			InstanceID: instID,
			TenantID:   "tnt_1",
			UserID:     "usr_1",
			SessionID:  "ses_1",
			AccessKind: "owner",
			Run:        gateway.RunGeneration{RuntimeID: "rt_1", PolicyGeneration: 1},
		}},
		Streams:    hub,
		ClientCert: runtimeClientCert,
	})

	doReq := func() int {
		req := httptest.NewRequest(http.MethodGet, "https://"+instID+".env.example/ping", nil)
		req.Header.Set(gateway.AuthorizationHeader, "Bearer tok")
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)
		return rec.Code
	}

	if code := doReq(); code != http.StatusOK {
		t.Fatalf("initial request status = %d, want 200", code)
	}
	if code := doReq(); code != http.StatusOK {
		t.Fatalf("keep-alive request status = %d, want 200", code)
	}
	if got := upstreamHits.Load(); got != 2 {
		t.Fatalf("upstreamHits before serial replacement = %d, want 2", got)
	}

	validator.mu.Lock()
	validator.serials[instID] = "newly-redeemed-cert-serial"
	validator.mu.Unlock()

	if code := doReq(); code == http.StatusOK {
		t.Fatalf("request after persisted serial replacement unexpectedly succeeded (200) via stale keep-alive pool")
	}
	if got := upstreamHits.Load(); got != 2 {
		t.Fatalf("revoked keep-alive pool forwarded request to upstream: hits=%d, want 2", got)
	}
}
