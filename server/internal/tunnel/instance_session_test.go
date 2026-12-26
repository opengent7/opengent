package tunnel

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/opengent7/opengent/server/internal/cache"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func connectTunnel(ctx context.Context, t *testing.T, addr string, e *Enrollment) (tunnelv1.TunnelServiceClient, tunnelv1.TunnelService_ConnectClient) {
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(e.CA)
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS13, ServerName: "localhost", Certificates: []tls.Certificate{e.Cert},
		RootCAs: roots,
	})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client := tunnelv1.NewTunnelServiceClient(conn)
	ctl, err := client.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := ctl.Send(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Hello{Hello: &tunnelv1.Hello{}}}); err != nil {
		t.Fatal(err)
	}
	if ack, err := ctl.Recv(); err != nil || ack.GetHelloAck().GetNodeId() != e.NodeID {
		t.Fatalf("connect: %v", err)
	}
	return client, ctl
}

func requestData(ctx context.Context, t *testing.T, nodes NodeControl, id string, control tunnelv1.TunnelService_ConnectClient) (string, <-chan openResult) {
	t.Helper()
	result := make(chan openResult, 1)
	go func() {
		conn, err := nodes.OpenStream(ctx, id, id, 7443)
		result <- openResult{conn: conn, err: err}
	}()
	msg, err := control.Recv()
	if err != nil || msg.GetOpenStream().GetStreamId() == "" {
		t.Fatalf("missing open request: %v", err)
	}
	return msg.GetOpenStream().GetStreamId(), result
}

func answerData(ctx context.Context, t *testing.T, c tunnelv1.TunnelServiceClient, streamID string) tunnelv1.TunnelService_OpenDataClient {
	t.Helper()
	data, err := c.OpenData(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := data.Send(&tunnelv1.DataFrame{StreamId: streamID}); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestInstanceSessionFencesSameCertificateTransport(t *testing.T) {
	p := startPlatform(t)
	e := p.enrollInstance(t, ids.New(ids.Instance))
	p.hub.SetEgress(&fakeEgress{policies: map[string]string{}, forgot: make(chan string, 8)})
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	old, _ := connectTunnel(ctx, t, p.hubAddr, e)
	current, ctl := connectTunnel(ctx, t, p.hubAddr, e)
	streamID, result := requestData(ctx, t, p.hub, e.NodeID, ctl)
	stale := answerData(ctx, t, old, streamID)
	if _, err := stale.Recv(); status.Code(err) != codes.NotFound {
		t.Fatalf("replaced transport answered pending stream: %v", err)
	}
	egress, err := old.Egress(metadata.AppendToOutgoingContext(ctx, egressMetadata, "connect"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := egress.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("replaced transport opened egress: %v", err)
	}
	answerData(ctx, t, current, streamID)
	got := waitFor(t, result, "current transport answer")
	if got.err != nil {
		t.Fatal(got.err)
	}
	_ = got.conn.Close()
}

func TestInstanceSessionMovesToAnotherHub(t *testing.T) {
	p := startPlatform(t)
	owners := cache.NewMemory()
	a, b := p.startReplica(owners), p.startReplica(owners)
	e := p.enrollInstance(t, ids.New(ids.Instance))
	id := e.NodeID
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c, old := connectTunnel(ctx, t, a.hubAddr, e)
	streamID, live := requestData(ctx, t, a.hub, id, old)
	stream := answerData(ctx, t, c, streamID)
	conn := waitFor(t, live, "live stream")
	if conn.err != nil {
		t.Fatal(conn.err)
	}
	defer func() { _ = conn.conn.Close() }()
	_, pending := requestData(ctx, t, a.hub, id, old)
	if a.router.StreamGeneration(id) == "" {
		t.Fatal("missing local stream generation")
	}
	next, current := connectTunnel(ctx, t, b.hubAddr, e)
	if a.router.StreamGeneration(id) != "" || b.router.StreamGeneration(id) == "" {
		t.Fatal("pooled streams retained the wrong owner generation")
	}
	streamID, forwarded := requestData(ctx, t, a.router, id, current)
	answerData(ctx, t, next, streamID)
	got := waitFor(t, forwarded, "forwarded stream")
	if got.err != nil {
		t.Fatal(got.err)
	}
	defer func() { _ = got.conn.Close() }()
	if _, err := old.Recv(); status.Code(err) != codes.Aborted {
		t.Fatalf("previous control connection remained active: %v", err)
	}
	if got := waitFor(t, pending, "pending stream canceled"); !errors.Is(got.err, ErrNodeOffline) {
		t.Fatalf("pending stream: %v", got.err)
	}
	if fin, err := stream.Recv(); err == nil && !fin.GetFin() {
		t.Fatal("old data stream remained active after ownership changed")
	}
	waitOwner(t, owners, id, b.ctlAddr)
	if !b.hub.Connected(id) || a.hub.Connected(id) {
		t.Fatal("replacement must be the only active session")
	}
}

type failingOwners struct {
	*cache.Memory
	failed atomic.Bool
}

func (o *failingOwners) CompareAndExpire(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	if o.failed.Load() {
		return false, errors.New("owner store unavailable")
	}
	return o.Memory.CompareAndExpire(ctx, key, value, ttl)
}

func TestInstanceSessionClosesOnOwnerStoreFailure(t *testing.T) {
	p := startPlatform(t)
	owners := &failingOwners{Memory: cache.NewMemory()}
	r := p.startReplica(owners)
	e := p.enrollInstance(t, ids.New(ids.Instance))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	_, ctl := connectTunnel(ctx, t, r.hubAddr, e)
	owners.failed.Store(true)
	if _, err := ctl.Recv(); status.Code(err) != codes.Aborted {
		t.Fatalf("owner store unavailable: %v", err)
	}
	if _, err := r.hub.OpenStream(ctx, e.NodeID, e.NodeID, 7443); !errors.Is(err, ErrNodeOffline) {
		t.Fatalf("stream after owner loss: %v", err)
	}
}

type failingSessionValidator struct {
	*instanceRecorder
	failed atomic.Bool
}

func (r *failingSessionValidator) ValidateInstanceTunnel(_ context.Context, id, serial string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failed.Load() || r.serials[id] != serial {
		return errors.New("instance lookup failed")
	}
	return nil
}

func (r *failingSessionValidator) ClaimInstanceTunnel(ctx context.Context, id, serial string, publish func() error) error {
	if err := r.ValidateInstanceTunnel(ctx, id, serial); err != nil {
		return err
	}
	return publish()
}

type pausedSessionValidator struct {
	*failingSessionValidator
	checking chan struct{}
	resume   chan struct{}
}

func (v *pausedSessionValidator) ValidateInstanceTunnel(ctx context.Context, id, serial string) error {
	select {
	case v.checking <- struct{}{}:
	default:
	}
	select {
	case <-v.resume:
		return v.failingSessionValidator.ValidateInstanceTunnel(ctx, id, serial)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestInstanceSessionTakeoverDuringReadyCheck(t *testing.T) {
	p := startPlatform(t)
	owners := cache.NewMemory()
	a, b := p.startReplica(owners), p.startReplica(owners)
	validator := &pausedSessionValidator{
		failingSessionValidator: &failingSessionValidator{instanceRecorder: p.instances},
		checking:                make(chan struct{}, 1),
		resume:                  make(chan struct{}),
	}
	a.hub.cfg.Instances = validator
	egress := &fakeEgress{policies: map[string]string{}, forgot: make(chan string, 1)}
	b.hub.SetEgress(egress)
	id := ids.New(ids.Instance)
	e := p.enrollInstance(t, id)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, old := connectTunnel(ctx, t, a.hubAddr, e)
	waitFor(t, validator.checking, "first replica checking readiness")
	connectTunnel(ctx, t, b.hubAddr, e)
	waitFor(t, p.instances.connected, "second replica ready")
	close(validator.resume)
	if _, err := old.Recv(); status.Code(err) != codes.Aborted {
		t.Fatalf("superseded connection: %v", err)
	}
	select {
	case <-p.instances.connected:
		t.Fatal("the superseded session reported readiness")
	default:
	}
	if err := a.router.Send(ctx, id, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_EgressPolicy{
		EgressPolicy: &tunnelv1.EgressPolicy{Version: "current"},
	}}); err != nil {
		t.Fatal(err)
	}
	egress.mu.Lock()
	defer egress.mu.Unlock()
	if egress.policies[id] != "current" {
		t.Fatal("the new owner did not receive the policy after the old session exited")
	}
}

func TestInstanceSessionClosesOnIdentityLookupFailure(t *testing.T) {
	p := startPlatform(t)
	e := p.enrollInstance(t, ids.New(ids.Instance))
	validator := &failingSessionValidator{instanceRecorder: p.instances}
	p.hub.cfg.Instances = validator
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, ctl := connectTunnel(ctx, t, p.hubAddr, e)
	_, pending := requestData(ctx, t, p.hub, e.NodeID, ctl)
	validator.failed.Store(true)
	if _, err := p.hub.OpenStream(ctx, e.NodeID, e.NodeID, 7443); !errors.Is(err, ErrNodeOffline) {
		t.Fatalf("unverified stream was admitted: %v", err)
	}
	if got := waitFor(t, pending, "pending stream canceled"); !errors.Is(got.err, ErrNodeOffline) {
		t.Fatalf("pending stream survived failed revalidation: %v", got.err)
	}
	if _, err := ctl.Recv(); status.Code(err) != codes.Aborted {
		t.Fatalf("unverified control session was retained: %v", err)
	}
}

type blockingSessionValidator struct {
	*failingSessionValidator
	checking chan struct{}
	release  chan struct{}
	block    atomic.Bool
}

func (v *blockingSessionValidator) ValidateInstanceTunnel(ctx context.Context, id, serial string) error {
	if v.block.Load() {
		select {
		case v.checking <- struct{}{}:
		default:
		}
		select {
		case <-v.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return v.failingSessionValidator.ValidateInstanceTunnel(ctx, id, serial)
}

type blockingOwners struct {
	*cache.Memory
	checking chan struct{}
	release  chan struct{}
	block    atomic.Bool
}

func (o *blockingOwners) Get(ctx context.Context, key string) (string, bool, error) {
	if o.block.Load() {
		select {
		case o.checking <- struct{}{}:
		default:
		}
		select {
		case <-o.release:
		case <-ctx.Done():
			return "", false, ctx.Err()
		}
	}
	return o.Memory.Get(ctx, key)
}

func TestCheckInstanceSessionReturnsCallerContextError(t *testing.T) {
	msg := &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_EgressPolicy{
		EgressPolicy: &tunnelv1.EgressPolicy{Version: "ok"},
	}}

	t.Run("validator", func(t *testing.T) {
		p := startPlatform(t)
		r := p.startReplica(cache.NewMemory())
		validator := &blockingSessionValidator{
			failingSessionValidator: &failingSessionValidator{instanceRecorder: p.instances},
			checking:                make(chan struct{}, 1),
			release:                 make(chan struct{}),
		}
		defer close(validator.release)
		r.hub.cfg.Instances = validator
		id := ids.New(ids.Instance)
		e := p.enrollInstance(t, id)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		_, _ = connectTunnel(ctx, t, r.hubAddr, e)

		validator.block.Store(true)
		reqCtx, reqCancel := context.WithCancel(ctx)
		errCh := make(chan error, 1)
		go func() { errCh <- r.hub.Send(reqCtx, id, msg) }()
		waitFor(t, validator.checking, "validator check during Send")
		reqCancel()
		err := <-errCh
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrNodeOffline) {
			t.Fatalf("Send with canceled ctx returned %v, want context.Canceled without ErrNodeOffline", err)
		}
		if !r.hub.Connected(id) {
			t.Fatal("session was canceled after caller ctx cancellation")
		}
	})

	t.Run("owner_check", func(t *testing.T) {
		p := startPlatform(t)
		owners := &blockingOwners{
			Memory:   cache.NewMemory(),
			checking: make(chan struct{}, 1),
			release:  make(chan struct{}),
		}
		defer close(owners.release)
		r := p.startReplica(owners)
		id := ids.New(ids.Instance)
		e := p.enrollInstance(t, id)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		_, _ = connectTunnel(ctx, t, r.hubAddr, e)

		owners.block.Store(true)
		reqCtx, reqCancel := context.WithCancel(ctx)
		errCh := make(chan error, 1)
		go func() { errCh <- r.hub.Send(reqCtx, id, msg) }()
		waitFor(t, owners.checking, "owner check during Send")
		reqCancel()
		err := <-errCh
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrNodeOffline) {
			t.Fatalf("Send with canceled ctx during owner check returned %v, want context.Canceled without ErrNodeOffline", err)
		}
		if !r.hub.Connected(id) {
			t.Fatal("session was canceled after caller ctx cancellation during owner check")
		}
	})
}

type countingSessionValidator struct {
	*instanceRecorder
	validateCalls atomic.Int64
	rtt           time.Duration
}

func (v *countingSessionValidator) ValidateInstanceTunnel(_ context.Context, id, serial string) error {
	v.validateCalls.Add(1)
	if v.rtt > 0 {
		time.Sleep(v.rtt)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.serials[id] != serial {
		return errors.New("serial mismatch")
	}
	return nil
}

func (v *countingSessionValidator) ClaimInstanceTunnel(ctx context.Context, id, serial string, publish func() error) error {
	if err := v.ValidateInstanceTunnel(ctx, id, serial); err != nil {
		return err
	}
	return publish()
}

func TestHubStreamGenerationValidatesPersistedSerialAndDetectsInvalidation(t *testing.T) {
	p := startPlatform(t)
	validator := &countingSessionValidator{instanceRecorder: p.instances}
	p.hub.cfg.Instances = validator
	id := ids.New(ids.Instance)
	e := p.enrollInstance(t, id)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, ctl := connectTunnel(ctx, t, p.hubAddr, e)
	waitFor(t, p.instances.connected, "instance ready")

	before := validator.validateCalls.Load()
	firstGen := p.hub.StreamGeneration(id)
	if firstGen == "" {
		t.Fatal("StreamGeneration returned empty for valid session")
	}
	if delta := validator.validateCalls.Load() - before; delta != 1 {
		t.Fatalf("StreamGeneration hit ValidateInstanceTunnel %d times, want 1", delta)
	}

	p.hub.mu.RLock()
	s := p.hub.sessions[id]
	p.hub.mu.RUnlock()
	nextSerial := "deadbeef"
	if !s.setReplacement(nextSerial) {
		t.Fatal("setReplacement returned false unexpectedly")
	}
	if gen := p.hub.StreamGeneration(id); gen != "" {
		t.Fatalf("StreamGeneration with replacement pending = %q, want empty", gen)
	}
	s.serialMu.Lock()
	s.replacement.Store(nil)
	s.serialMu.Unlock()
	if gen := p.hub.StreamGeneration(id); gen != firstGen {
		t.Fatalf("StreamGeneration after clearing replacement = %q, want %q", gen, firstGen)
	}

	validator.mu.Lock()
	validator.serials[id] = "replaced-serial"
	validator.mu.Unlock()
	if gen := p.hub.StreamGeneration(id); gen != "" {
		t.Fatalf("StreamGeneration after persisted serial replacement = %q, want empty", gen)
	}
	select {
	case <-s.done:
	case <-time.After(time.Second):
		t.Fatal("session with replaced serial was not immediately canceled")
	}
	if _, err := ctl.Recv(); status.Code(err) != codes.Aborted {
		t.Fatalf("control stream after serial replacement: %v, want Aborted", err)
	}

	expiredCanceled := make(chan struct{})
	expiredValidator := &countingSessionValidator{instanceRecorder: newInstanceRecorder()}
	expiredHub := NewHub(HubConfig{Instances: expiredValidator})
	expiredID := ids.New(ids.Instance)
	expiredValidator.serials[expiredID] = "expired"
	expiredHub.sessions[expiredID] = &session{
		nodeID:        expiredID,
		certSerial:    "expired",
		certExpiresAt: time.Now().Add(-time.Second),
		gen:           "9",
		instance:      true,
		done:          make(chan struct{}),
		cancel:        func() { close(expiredCanceled) },
	}
	if gen := expiredHub.StreamGeneration(expiredID); gen != "" {
		t.Fatalf("StreamGeneration with expired cert = %q, want empty", gen)
	}
	if got := expiredValidator.validateCalls.Load(); got != 0 {
		t.Fatalf("expired cert called ValidateInstanceTunnel %d times, want 0", got)
	}
	select {
	case <-expiredCanceled:
	case <-time.After(time.Second):
		t.Fatal("expired session was not canceled")
	}
}

func BenchmarkHubStreamGeneration(b *testing.B) {
	validator := &countingSessionValidator{
		instanceRecorder: newInstanceRecorder(),
	}
	instID := ids.New(ids.Instance)
	nodeID := ids.New(ids.Node)
	validator.serials[instID] = "abc123"
	h := NewHub(HubConfig{Instances: validator})
	h.sessions[instID] = &session{
		nodeID:        instID,
		certSerial:    "abc123",
		certExpiresAt: time.Now().Add(time.Hour),
		gen:           "1",
		instance:      true,
		done:          make(chan struct{}),
		cancel:        func() {},
	}
	h.sessions[nodeID] = &session{
		nodeID:   nodeID,
		gen:      "2",
		instance: false,
		done:     make(chan struct{}),
		cancel:   func() {},
	}

	b.Run("NodeSession/Serial", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if h.StreamGeneration(nodeID) != "2" {
				b.Fatal("unexpected empty gen")
			}
		}
	})
	b.Run("NodeSession/Parallel", func(b *testing.B) {
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if h.StreamGeneration(nodeID) != "2" {
					b.Fatal("unexpected empty gen")
				}
			}
		})
	})
	b.Run("InstanceSession/Serial", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if h.StreamGeneration(instID) != "1" {
				b.Fatal("unexpected empty gen")
			}
		}
	})
	b.Run("InstanceSession/Parallel", func(b *testing.B) {
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if h.StreamGeneration(instID) != "1" {
					b.Fatal("unexpected empty gen")
				}
			}
		})
	})
}
