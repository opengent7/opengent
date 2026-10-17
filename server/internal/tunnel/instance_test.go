package tunnel

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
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

// instanceRecorder 是测试用的实例引导令牌与实例事件处理：令牌映射到实例，只接受最近签发的证书。
type instanceRecorder struct {
	mu        sync.Mutex
	tokens    map[string]string // 令牌 → 实例 ID
	serials   map[string]string // 实例 ID → 当前证书序列号
	messages  []*tunnelv1.AgentMessage
	connected chan string
	gone      chan string
}

func newInstanceRecorder() *instanceRecorder {
	return &instanceRecorder{
		tokens: map[string]string{}, serials: map[string]string{},
		connected: make(chan string, 16), gone: make(chan string, 16),
	}
}

func (r *instanceRecorder) RedeemInstance(_ context.Context, token string, sign func(string) (*x509.Certificate, error)) (string, string, *x509.Certificate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id, ok := r.tokens[token]
	if !ok {
		return "", "", nil, ErrInvalidToken
	}
	delete(r.tokens, token)
	cert, err := sign(id)
	if err != nil {
		return "", "", nil, err
	}
	r.serials[id] = cert.SerialNumber.Text(16)
	return id, "tgt_1", cert, nil
}

func (r *instanceRecorder) InstanceConnected(_ context.Context, id, serial string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.serials[id] != serial {
		return errors.New("not the current certificate")
	}
	r.connected <- id
	return nil
}

func (r *instanceRecorder) InstanceMessage(_ context.Context, _ string, msg *tunnelv1.AgentMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.messages = append(r.messages, msg)
	return nil
}

func (r *instanceRecorder) InstanceDisconnected(_ context.Context, id string) { r.gone <- id }

func (r *instanceRecorder) InstanceCertificateRenewed(_ context.Context, id, oldSerial, newSerial string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.serials[id] != oldSerial {
		return errors.New("certificate was replaced")
	}
	r.serials[id] = newSerial
	return nil
}

func (r *instanceRecorder) received() []*tunnelv1.AgentMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*tunnelv1.AgentMessage(nil), r.messages...)
}

func (p *platform) enrollInstance(t *testing.T, instanceID string) *Enrollment {
	t.Helper()
	token := InstanceTokenPrefix + ids.New(ids.Instance)
	p.instances.mu.Lock()
	p.instances.tokens[token] = instanceID
	p.instances.mu.Unlock()
	e, err := p.enroll(token)
	if err != nil {
		t.Fatal(err)
	}
	if e.NodeID != instanceID {
		t.Fatalf("enrolled as %s, want %s", e.NodeID, instanceID)
	}
	// 引导令牌只能使用一次。
	if _, err := p.enroll(token); status.Code(errors.Unwrap(err)) != codes.PermissionDenied && status.Code(err) != codes.PermissionDenied {
		t.Fatalf("reused bootstrap token: %v", err)
	}
	return e
}

func TestInstanceTunnelIsLimitedToItsInstance(t *testing.T) {
	p := startPlatform(t)
	self, other := ids.New(ids.Instance), ids.New(ids.Instance)
	e := p.enrollInstance(t, self)
	echo := echoListener(t)
	dial := func(ctx context.Context, _ string, _ uint32) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", echo)
	}
	_, ctl, _ := p.startAgent(e, dial, func(c *AgentConfig) {
		c.Reconcile = func(context.Context) *tunnelv1.ReconcileReport {
			return &tunnelv1.ReconcileReport{Instances: []*tunnelv1.InstanceStatus{{InstanceId: self, State: "running"}}}
		}
	})
	if got := waitFor(t, p.instances.connected, "instance connect"); got != self {
		t.Fatalf("connected as %s", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	t.Run("streams to its own instance only", func(t *testing.T) {
		conn, err := p.hub.OpenStream(ctx, self, self, 7443)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = conn.Write([]byte("hi"))
		buf := make([]byte, 2)
		if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "hi" {
			t.Fatalf("echo: %q %v", buf, err)
		}
		_ = conn.Close()
		if _, err := p.hub.OpenStream(ctx, self, other, 7443); !errors.Is(err, ErrNotPermitted) {
			t.Fatalf("stream to another instance: %v", err)
		}
	})

	t.Run("only data streams and egress policy are sent to it", func(t *testing.T) {
		err := p.hub.Send(ctx, self, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{InstanceId: other}}})
		if !errors.Is(err, ErrNotPermitted) {
			t.Fatalf("lifecycle command to an instance tunnel: %v", err)
		}
		if err := p.hub.Send(ctx, self, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_EgressPolicy{EgressPolicy: &tunnelv1.EgressPolicy{Version: "v1"}}}); err != nil {
			t.Fatal(err)
		}
		if got := waitFor(t, ctl, "egress policy"); got.GetEgressPolicy().GetVersion() != "v1" {
			t.Fatalf("got %v", got)
		}
	})

	t.Run("its own reconcile report is delivered", func(t *testing.T) {
		deadline := time.Now().Add(5 * time.Second)
		for {
			for _, m := range p.instances.received() {
				if r := m.GetReconcile(); r != nil && r.GetInstances()[0].GetInstanceId() == self {
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatal("reconcile report of the instance was not delivered")
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
}

func TestInstanceTunnelSendingAnotherInstancesEventIsClosed(t *testing.T) {
	p := startPlatform(t)
	self, other := ids.New(ids.Instance), ids.New(ids.Instance)
	e := p.enrollInstance(t, self)
	a, _, _ := p.startAgent(e, nil, func(c *AgentConfig) { c.Reconcile = nil })
	waitFor(t, p.instances.connected, "instance connect")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	forged := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: &tunnelv1.InstanceStatus{InstanceId: other, State: "running"}}}
	for a.Send(ctx, forged) != nil { // 会话在收到 HelloAck 后才可发送
		if ctx.Err() != nil {
			t.Fatal("could not send")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := waitFor(t, p.instances.gone, "session closed"); got != self {
		t.Fatalf("closed %s", got)
	}
	for _, m := range p.instances.received() {
		if m.GetStatus().GetInstanceId() == other {
			t.Fatal("the forged status reached the control plane")
		}
	}
}

func TestInstanceCertificateRenewal(t *testing.T) {
	p := startPlatform(t)
	self := ids.New(ids.Instance)
	e := p.enrollInstance(t, self)
	// 换成剩余有效期不足三分之一的实例证书（并登记为当前证书），连接后应自动轮换，新证书仍只对本实例有效。
	key, csr, _ := pki.NewKeyAndCSR(self)
	short, err := p.ca.SignInstance(csr, self, 2*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	p.instances.mu.Lock()
	p.instances.serials[self] = short.SerialNumber.Text(16)
	p.instances.mu.Unlock()
	e.Cert = tls.Certificate{Certificate: [][]byte{short.Raw}, PrivateKey: key, Leaf: short}
	_, _, store := p.startAgent(e, nil, func(c *AgentConfig) { c.Reconcile = nil })
	waitFor(t, p.instances.connected, "instance connect")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c, _ := store.Certificate()
		if time.Until(c.Leaf.NotAfter) > 29*24*time.Hour {
			if id, err := pki.InstanceIDFromCertificate(c.Leaf); err != nil || id != self {
				t.Fatalf("renewed certificate identity: %q %v", id, err)
			}
			p.instances.mu.Lock()
			current := p.instances.serials[self]
			p.instances.mu.Unlock()
			if current != c.Leaf.SerialNumber.Text(16) {
				t.Fatal("the renewed serial was not recorded")
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("certificate was not renewed")
}

func TestInstanceTunnelsDisabled(t *testing.T) {
	p := startPlatform(t)
	self := ids.New(ids.Instance)
	e := p.enrollInstance(t, self)
	p.hub.cfg.Instances = nil
	p.startAgent(e, nil, func(c *AgentConfig) { c.Reconcile = nil })
	select {
	case id := <-p.instances.connected:
		t.Fatalf("instance %s connected although instance tunnels are disabled", id)
	case <-time.After(time.Second):
	}
}
