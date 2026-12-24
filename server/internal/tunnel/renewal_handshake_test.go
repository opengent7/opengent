package tunnel

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type gatedRenewal struct {
	*instanceRecorder
	release chan struct{}
}

func (r *gatedRenewal) InstanceCertificateRenewed(ctx context.Context, id, previous, next string) error {
	select {
	case <-r.release:
		return r.instanceRecorder.InstanceCertificateRenewed(ctx, id, previous, next)
	case <-ctx.Done():
		return ctx.Err()
	}
}

type gatedCertStore struct {
	*MemoryCertStore
	ready   chan struct{}
	release chan struct{}
}

func (s *gatedCertStore) Replace(cert tls.Certificate) error {
	close(s.ready)
	<-s.release
	return s.MemoryCertStore.Replace(cert)
}

func TestInstanceRenewalRebuildsTLSAndClosesOldStreams(t *testing.T) {
	p := startPlatform(t)
	id := ids.New(ids.Instance)
	e := p.enrollInstance(t, id)
	key, csr, err := pki.NewKeyAndCSR(id)
	if err != nil {
		t.Fatal(err)
	}
	short, err := p.ca.SignInstance(csr, id, 2*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	p.instances.mu.Lock()
	p.instances.serials[id] = short.SerialNumber.Text(16)
	p.instances.mu.Unlock()
	e.Cert = tls.Certificate{Certificate: [][]byte{short.Raw}, PrivateKey: key, Leaf: short}
	store := &gatedCertStore{MemoryCertStore: NewMemoryCertStore(e.Cert), ready: make(chan struct{}), release: make(chan struct{})}
	renewal := &gatedRenewal{instanceRecorder: p.instances, release: make(chan struct{})}
	p.hub.cfg.Instances = renewal
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(store.release) }) }
	fe := &fakeEgress{policies: map[string]string{}, forgot: make(chan string, 16)}
	p.hub.SetEgress(fe)
	connected := make(chan struct{}, 16)
	echo := echoListener(t)
	a, _, _ := p.startAgent(e, func(ctx context.Context, _ string, _ uint32) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", echo)
	}, func(c *AgentConfig) {
		c.Certs = store
		c.Reconcile = nil
		c.OnConnected = func() { connected <- struct{}{} }
	})
	t.Cleanup(release)
	waitFor(t, connected, "first connection")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	old, err := a.OpenEgress(ctx, "connect")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = old.Close() }()
	prefix := make([]byte, len(id)+len(" connect 0\n"))
	if _, err := io.ReadFull(old, prefix); err != nil {
		t.Fatal(err)
	}
	close(renewal.release)
	waitFor(t, store.ready, "renewal response")
	if err := p.hub.Send(ctx, id, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_EgressPolicy{EgressPolicy: &tunnelv1.EgressPolicy{Version: "stale"}}}); err == nil {
		t.Error("draining session accepted a new policy")
	}
	stale, err := a.OpenEgress(ctx, "connect")
	if err != nil {
		t.Fatal(err)
	}
	_, err = stale.Read(make([]byte, 1))
	_ = stale.Close()
	if status.Code(err) != codes.PermissionDenied {
		t.Errorf("new egress on a replaced identity must be rejected: %v", err)
	}
	release()
	waitFor(t, connected, "connection using renewed TLS identity")
	if _, err := old.Read(make([]byte, 1)); err == nil {
		t.Fatal("old authenticated egress stream survived certificate rotation")
	}
	p.hub.mu.Lock()
	s := p.hub.sessions[id]
	p.hub.mu.Unlock()
	s.cancel()
	waitFor(t, connected, "control reconnect after renewal")
	conn, err := p.hub.OpenStream(ctx, id, id, 7443)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "ping"); err != nil {
		t.Fatal(err)
	}
	var reply [4]byte
	if _, err := io.ReadFull(conn, reply[:]); err != nil || string(reply[:]) != "ping" {
		t.Fatalf("forward after renewal: %q %v", reply, err)
	}
}

func TestRenewLoopCancellationWhileWaiting(t *testing.T) {
	p := startPlatform(t)
	e := p.enrollInstance(t, ids.New(ids.Instance))
	a := NewAgent(AgentConfig{Certs: NewMemoryCertStore(e.Cert), Logger: quiet})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() { done <- a.renewLoop(ctx, nil) }()
	cancel()
	if waitFor(t, done, "renewal waiter exit") {
		t.Fatal("canceled renewal must not request a new connection")
	}
}

var _ CertStore = (*gatedCertStore)(nil)
