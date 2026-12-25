//go:build integration

package test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type renewalFixture struct {
	*lifecyclePlatform
	id      string
	issuer  *service.InstanceTunnelService
	install service.InstallInfo
	old     tls.Certificate
}

func setupTunnelRenewal(t *testing.T) renewalFixture {
	t.Helper()
	lp := startLifecyclePlatform(t)
	w := lp.w
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	ca := lp.built.CA
	rv := useDefaultRuntime(t, lp.c, w.super, fakeDigestImage())
	owner := mustUserID(t, lp.c, w.memberA)
	id := ids.New(ids.Instance)
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: id, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: owner, Name: "renewal", InstanceClass: "standard-2c4g",
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	install := service.InstallInfo{
		EnrollAddr: lp.enrollAddr, HubAddr: lp.hubAddr, ServerName: "localhost", CAFingerprint: tunnel.CertificateFingerprint(ca.Certificate()),
	}
	issuer := service.NewInstanceTunnelService(db, clock.Real{}, install, discard)
	env, err := issuer.BootstrapEnv(ctx, sqlc.AgentInstance{ID: id, TenantID: w.tenantA}, true)
	if err != nil {
		t.Fatal(err)
	}
	key, csr, err := pki.NewKeyAndCSR(id)
	if err != nil {
		t.Fatal(err)
	}
	_, _, old, err := issuer.RedeemInstance(ctx, env[service.EnvTunnelToken], func(id string) (*x509.Certificate, error) {
		return ca.SignInstance(csr, id, 2*time.Minute)
	})
	if err != nil {
		t.Fatal(err)
	}
	return renewalFixture{lp, id, issuer, install, tls.Certificate{Certificate: [][]byte{old.Raw}, PrivateKey: key, Leaf: old}}
}

func (f renewalFixture) dial(t *testing.T, addr string) tunnelv1.TunnelServiceClient {
	t.Helper()
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: f.built.CA.Pool(), ServerName: "localhost", Certificates: []tls.Certificate{f.old},
	})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return tunnelv1.NewTunnelServiceClient(conn)
}

func (f renewalFixture) audit(t *testing.T, action string, want int) {
	t.Helper()
	if got := auditCount(t, action, f.id, "success"); got != want {
		t.Fatalf("%s events = %d, want %d", action, got, want)
	}
	if want > 0 {
		got := latestAudit(t, action, f.id, "success")
		if got.actorID != "instance-tunnel" || got.resourceType != "instance" || got.params != "{}" {
			t.Fatalf("%s audit must include only instance metadata", action)
		}
	}
}

func TestInstanceTunnelRenewalLostReply(t *testing.T) {
	f := setupTunnelRenewal(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	id := f.id
	first := f.dial(t, f.hubAddr)
	second := f.dial(t, startNodePlatform(t, f.built).hubAddr)
	nextKey, nextCSR, err := pki.NewKeyAndCSR(id)
	if err != nil {
		t.Fatal(err)
	}
	req := &tunnelv1.RenewCertificateRequest{CsrDer: nextCSR}
	issued, err := first.RenewCertificate(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(issued.CertificateDer)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(issued.CertificateDer, f.old.Leaf.Raw) || !nextKey.PublicKey.Equal(cert.PublicKey) {
		t.Fatal("renewal must issue the proposed key")
	}
	for i, hub := range []tunnelv1.TunnelServiceClient{first, second} {
		recovered, err := hub.RenewCertificate(ctx, req)
		if err != nil || !proto.Equal(issued, recovered) {
			t.Errorf("hub %d failed to recover the original renewal: %v", i, err)
		}
	}
	resigned, err := pki.NewCSR(nextKey, id)
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := second.RenewCertificate(ctx, &tunnelv1.RenewCertificateRequest{CsrDer: resigned})
	if err != nil || !proto.Equal(issued, recovered) {
		t.Fatalf("re-signed CSR for the same key: %v", err)
	}
	_, otherCSR, err := pki.NewKeyAndCSR(id)
	if err != nil {
		t.Fatal(err)
	}
	bad := bytes.Clone(nextCSR)
	bad[len(bad)-1] ^= 1
	for _, tc := range []struct {
		name string
		csr  []byte
		code codes.Code
	}{
		{"different key", otherCSR, codes.PermissionDenied},
		{"bad signature", bad, codes.InvalidArgument},
		{"empty request", nil, codes.InvalidArgument},
	} {
		if got, err := first.RenewCertificate(ctx, &tunnelv1.RenewCertificateRequest{CsrDer: tc.csr}); got != nil || status.Code(err) != tc.code {
			t.Errorf("%s: expected %s, got %v", tc.name, tc.code, err)
		}
	}
	oldSerial := f.old.Leaf.SerialNumber.Text(16)
	if err := f.issuer.InstanceConnected(ctx, id, oldSerial); err == nil {
		t.Error("replay enabled business access on the previous identity")
	}
	if err := f.issuer.InstanceCertificateRenewed(ctx, id, oldSerial, "11"); err == nil {
		t.Error("serial-only rotation with the previous identity succeeded")
	}
	if err := f.issuer.InstanceConnected(ctx, id, cert.SerialNumber.Text(16)); err != nil {
		t.Fatal(err)
	}
	f.audit(t, "issueInstanceTunnelToken", 1)
	f.audit(t, "redeemInstanceTunnelToken", 1)
	f.audit(t, "renewInstanceTunnelCertificate", 1)
	f.audit(t, "recoverInstanceTunnelCertificate", 3)
	for _, scope := range []store.Scope{{}, {TenantID: f.w.tenantA}, {TenantID: f.w.tenantB}} {
		if err := db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			var visible bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM instance_tunnel_renewals WHERE instance_id=$1)`, id).Scan(&visible); err != nil {
				return err
			}
			if visible {
				return errors.New("renewal receipt visible outside platform scope")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE instance_tunnel_renewals SET recover_until=clock_timestamp()
			WHERE instance_id=$1 AND tenant_id=$2 AND recover_until <= clock_timestamp() + interval '90 seconds'`, id, f.w.tenantA)
		if err == nil && tag.RowsAffected() != 1 {
			return errors.New("expected one bounded renewal receipt")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := second.RenewCertificate(ctx, req); got != nil || status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expired recovery: %v", err)
	}
	f.audit(t, "recoverInstanceTunnelCertificate", 3)
}

func TestInstanceTunnelRenewalConcurrentHubs(t *testing.T) {
	f := setupTunnelRenewal(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	clients := []tunnelv1.TunnelServiceClient{f.dial(t, f.hubAddr), f.dial(t, startNodePlatform(t, f.built).hubAddr)}
	_, csr, err := pki.NewKeyAndCSR(f.id)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		response *tunnelv1.RenewCertificateResponse
		err      error
	}
	const n = 8
	results := make(chan result, n)
	start := make(chan struct{})
	for i := range n {
		go func() {
			<-start
			r, err := clients[i%2].RenewCertificate(ctx, &tunnelv1.RenewCertificateRequest{CsrDer: csr})
			results <- result{r, err}
		}()
	}
	close(start)
	var first *tunnelv1.RenewCertificateResponse
	for range n {
		got := <-results
		if got.err != nil {
			t.Fatal(got.err)
		}
		if first != nil && !proto.Equal(first, got.response) {
			t.Fatal("concurrent retries produced different certificates")
		}
		first = got.response
	}
	f.audit(t, "renewInstanceTunnelCertificate", 1)
	f.audit(t, "recoverInstanceTunnelCertificate", n-1)

	inst := sqlc.AgentInstance{ID: f.id, TenantID: f.w.tenantA}
	env, err := f.issuer.BootstrapEnv(ctx, inst, true)
	if err != nil {
		t.Fatal(err)
	}
	_, _, replacement, err := f.issuer.RedeemInstance(ctx, env[service.EnvTunnelToken], func(id string) (*x509.Certificate, error) {
		return f.built.CA.SignInstance(csr, id, time.Hour)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, client := range clients {
		if got, err := client.RenewCertificate(ctx, &tunnelv1.RenewCertificateRequest{CsrDer: csr}); got != nil || status.Code(err) != codes.PermissionDenied {
			t.Errorf("re-enrollment must invalidate the receipt: %v", err)
		}
	}
	if err := f.issuer.ValidateInstanceTunnel(ctx, f.id, replacement.SerialNumber.Text(16)); err != nil {
		t.Fatal(err)
	}
}

func TestInstanceTunnelRenewalRejectsInvalidatedIdentity(t *testing.T) {
	f := setupTunnelRenewal(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	client := f.dial(t, f.hubAddr)
	_, csr, err := pki.NewKeyAndCSR(f.id)
	if err != nil {
		t.Fatal(err)
	}
	req := &tunnelv1.RenewCertificateRequest{CsrDer: csr}
	issued, err := client.RenewCertificate(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(issued.CertificateDer)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.issuer.ClaimInstanceTunnel(ctx, f.id, f.old.Leaf.SerialNumber.Text(16), func() error {
		t.Error("late claim published a superseded route")
		return nil
	}); err == nil {
		t.Fatal("late claim accepted a replaced serial")
	}
	parsed, err := x509.ParseCertificateRequest(csr)
	if err != nil {
		t.Fatal(err)
	}
	expired := service.NewInstanceTunnelService(db, clocktest.New(f.old.Leaf.NotAfter), f.install, discard)
	if got, err := expired.RenewInstanceCertificate(ctx, f.old.Leaf, parsed, func() (*x509.Certificate, error) {
		t.Error("expired peer reached the signer")
		return nil, errors.New("expired")
	}); err == nil || got != nil {
		t.Fatal("expired peer recovered a certificate")
	}
	for _, state := range []string{"delete_pending", "deleting", "purged"} {
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "UPDATE agent_instances SET state=$2 WHERE id=$1", f.id, state)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if got, err := client.RenewCertificate(ctx, req); got != nil || status.Code(err) != codes.PermissionDenied {
			t.Errorf("receipt survived %s: %v", state, err)
		}
		if err := f.issuer.InstanceCertificateRenewed(ctx, f.id, leaf.SerialNumber.Text(16), "22"); err == nil {
			t.Errorf("serial changed while %s", state)
		}
	}
	f.audit(t, "renewInstanceTunnelCertificate", 1)
	f.audit(t, "recoverInstanceTunnelCertificate", 0)
}

var errAuditUnavailable = errors.New("audit unavailable")

type auditFailureTx struct {
	pgx.Tx
	resourceID string
	action     string
	onReject   func(pgx.Tx)
}

func (tx auditFailureTx) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if strings.HasPrefix(query, "-- name: InsertAuditLog ") && (tx.resourceID == "" || slices.Contains(args, any(tx.resourceID))) &&
		(tx.action == "" || slices.Contains(args, any(tx.action))) {
		if tx.onReject != nil {
			tx.onReject(tx.Tx)
		}
		return pgconn.CommandTag{}, errAuditUnavailable
	}
	return tx.Tx.Exec(ctx, query, args...)
}

type auditFailureStore struct {
	*store.Store
	resourceID string
	action     string
	onReject   func(pgx.Tx)
}

func (s auditFailureStore) WithScopeTx(ctx context.Context, sc store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return s.Store.WithScopeTx(ctx, sc, func(_ *sqlc.Queries, tx pgx.Tx) error {
		wrapped := auditFailureTx{Tx: tx, resourceID: s.resourceID, action: s.action, onReject: s.onReject}
		return fn(sqlc.New(wrapped), wrapped)
	})
}

func (s auditFailureStore) WithScope(ctx context.Context, sc store.Scope, fn func(*sqlc.Queries) error) error {
	return s.WithScopeTx(ctx, sc, func(q *sqlc.Queries, _ pgx.Tx) error { return fn(q) })
}

func TestInstanceTunnelAuditRollback(t *testing.T) {
	f := setupTunnelRenewal(t)
	ctx := t.Context()
	failing := service.NewInstanceTunnelService(auditFailureStore{Store: db}, clock.Real{}, f.install, discard)
	inst := sqlc.AgentInstance{ID: f.id, TenantID: f.w.tenantA}
	if env, err := failing.BootstrapEnv(ctx, inst, true); env != nil || !errors.Is(err, errAuditUnavailable) {
		t.Fatal("failed bootstrap audit must withhold the token")
	}
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM instance_tunnel_tokens WHERE instance_id=$1 AND used_at IS NULL", f.id).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			return errors.New("bootstrap token survived failed audit")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	env, err := f.issuer.BootstrapEnv(ctx, inst, true)
	if err != nil {
		t.Fatal(err)
	}
	_, csr, err := pki.NewKeyAndCSR(f.id)
	if err != nil {
		t.Fatal(err)
	}
	sign := func(id string) (*x509.Certificate, error) { return f.built.CA.SignInstance(csr, id, time.Hour) }
	if _, _, cert, err := failing.RedeemInstance(ctx, env[service.EnvTunnelToken], sign); cert != nil || !errors.Is(err, errAuditUnavailable) {
		t.Fatal("failed redemption audit must withhold the certificate")
	}
	parsed, err := x509.ParseCertificateRequest(csr)
	if err != nil {
		t.Fatal(err)
	}
	renew := func() (*x509.Certificate, error) { return sign(f.id) }
	if cert, err := failing.RenewInstanceCertificate(ctx, f.old.Leaf, parsed, renew); cert != nil || !errors.Is(err, errAuditUnavailable) {
		t.Fatal("failed renewal audit must roll back the serial change")
	}
	if err := f.issuer.ValidateInstanceTunnel(ctx, f.id, f.old.Leaf.SerialNumber.Text(16)); err != nil {
		t.Fatal(err)
	}
	issued, err := f.issuer.RenewInstanceCertificate(ctx, f.old.Leaf, parsed, renew)
	if err != nil {
		t.Fatal(err)
	}
	if cert, err := failing.RenewInstanceCertificate(ctx, f.old.Leaf, parsed, renew); cert != nil || !errors.Is(err, errAuditUnavailable) {
		t.Fatal("failed recovery audit must withhold the receipt")
	}
	if cert, err := f.issuer.RenewInstanceCertificate(ctx, f.old.Leaf, parsed, renew); err != nil || !cert.Equal(issued) {
		t.Fatalf("receipt missing after failed recovery: %v", err)
	}
	if _, _, _, err := f.issuer.RedeemInstance(ctx, env[service.EnvTunnelToken], sign); err != nil {
		t.Fatal("failed redemption audit consumed the token")
	}
	f.audit(t, "issueInstanceTunnelToken", 2)
	f.audit(t, "redeemInstanceTunnelToken", 2)
	f.audit(t, "renewInstanceTunnelCertificate", 1)
	f.audit(t, "recoverInstanceTunnelCertificate", 1)
}

func TestInstanceTunnelAgentRecoversAfterLostReplyAndDisconnect(t *testing.T) {
	f := setupTunnelRenewal(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	ca := f.built.CA
	cert, err := ca.IssueServer(testServerNames(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	lost := make(chan struct{})
	opts := tunnel.ServerOptions(tunnel.ServerTLSConfig(cert, ca))
	opts = append(opts, grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		resp, err := handler(ctx, req)
		if err == nil && calls.Add(1) == 1 {
			close(lost)
			return nil, status.Error(codes.Unavailable, "reply lost")
		}
		return resp, err
	}))
	gs := grpc.NewServer(opts...)
	first := tunnel.NewHub(tunnel.HubConfig{Logger: discard, Instances: f.issuer, CA: ca})
	first.Register(gs)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	certs := tunnel.NewMemoryCertStore(f.old)
	connected := make(chan struct{}, 8)
	agent := tunnel.NewAgent(tunnel.AgentConfig{
		Address: lis.Addr().String(), ServerName: "localhost", CA: ca.Certificate(), Certs: certs, Logger: discard,
		Node:        func() *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{Hostname: f.id} },
		Backoff:     tunnel.Backoff{Initial: 30 * time.Millisecond, Max: 100 * time.Millisecond},
		OnConnected: func() { connected <- struct{}{} },
	})
	done := make(chan struct{})
	go func() { defer close(done); _ = agent.Run(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-lost:
	case <-ctx.Done():
		t.Fatal("first renewal did not commit")
	}
	gs.Stop()
	<-connected
	second := &nodePlatform{t: t, built: f.built, hub: tunnel.NewHub(tunnel.HubConfig{Logger: discard, Instances: f.built.InstanceTunnels, CA: ca})}
	second.serveHub(lis.Addr().String())
	t.Cleanup(second.hubSrv.Stop)
	select {
	case <-connected:
	case <-ctx.Done():
		t.Fatal("agent never recovered the lost renewal before reconnecting")
	}
	current, err := certs.Certificate()
	if err != nil || current.Leaf.Equal(f.old.Leaf) || !second.hub.Connected(f.id) {
		t.Fatal("agent did not establish a fresh mTLS connection")
	}
	if err := f.issuer.ValidateInstanceTunnel(ctx, f.id, current.Leaf.SerialNumber.Text(16)); err != nil {
		t.Fatal(err)
	}
	f.audit(t, "renewInstanceTunnelCertificate", 1)
	f.audit(t, "recoverInstanceTunnelCertificate", 1)
}
