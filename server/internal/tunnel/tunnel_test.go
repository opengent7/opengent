package tunnel

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// recorder 是记录节点事件的 NodeHandler。
type recorder struct {
	mu        sync.Mutex
	reject    map[string]bool
	connects  map[string]int
	connected chan string
	gone      chan string
	messages  chan *tunnelv1.AgentMessage
}

func newRecorder() *recorder {
	return &recorder{
		reject: map[string]bool{}, connects: map[string]int{},
		connected: make(chan string, 16), gone: make(chan string, 16), messages: make(chan *tunnelv1.AgentMessage, 64),
	}
}

func (r *recorder) NodeConnected(_ context.Context, nodeID, _ string, _ *tunnelv1.Hello) (time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reject[nodeID] {
		return time.Time{}, errors.New("rejected")
	}
	r.connects[nodeID]++
	r.connected <- nodeID
	return time.Now(), nil
}

func (r *recorder) NodeMessage(_ context.Context, _ string, msg *tunnelv1.AgentMessage) error {
	r.messages <- msg
	return nil
}

func (r *recorder) NodeDisconnected(_ context.Context, nodeID string, _ time.Time) { r.gone <- nodeID }

func (r *recorder) count(nodeID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.connects[nodeID]
}

// redeemer 是一次性令牌的内存实现。
type redeemer struct {
	mu     sync.Mutex
	tokens map[string]string
}

func (f *redeemer) Redeem(_ context.Context, token string, _ *tunnelv1.NodeInfo) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	target, ok := f.tokens[token]
	if !ok {
		return "", "", ErrInvalidToken
	}
	delete(f.tokens, token)
	return ids.New(ids.Node), target, nil
}

// platform 是测试用的 Tunnel Hub 与注册服务。
type platform struct {
	t          *testing.T
	ca         *pki.CA
	fp         string
	rec        *recorder
	hub        *Hub
	redeemer   *redeemer
	instances  *instanceRecorder
	hubAddr    string
	enrollAddr string
	hubSrv     *grpc.Server
}

func startPlatform(t *testing.T) *platform {
	t.Helper()
	ca, _, _, err := pki.GenerateCA("Test CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	p := &platform{
		t: t, ca: ca, fp: CertificateFingerprint(ca.Certificate()), rec: newRecorder(),
		redeemer:  &redeemer{tokens: map[string]string{"good-token": "tgt_1"}},
		instances: newInstanceRecorder(),
	}
	p.hub = NewHub(HubConfig{Logger: quiet, Handler: p.rec, Instances: p.instances, CA: ca, HeartbeatInterval: time.Second})

	enrollCert, err := ca.IssueServer([]string{"localhost"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	enrollSrv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{enrollCert}})))
	tunnelv1.RegisterEnrollmentServiceServer(enrollSrv, &EnrollmentServer{
		CA: ca, Redeemer: p.redeemer, Instances: p.instances, CertTTL: 30 * 24 * time.Hour, Logger: quiet,
	})
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p.enrollAddr = lis.Addr().String()
	go func() { _ = enrollSrv.Serve(lis) }()
	t.Cleanup(enrollSrv.Stop)

	p.serveHub("127.0.0.1:0")
	t.Cleanup(func() { p.hubSrv.Stop() })
	return p
}

// serveHub 在 addr 上启动 Hub 的 gRPC 服务器（用于首次启动与模拟重启）。
func (p *platform) serveHub(addr string) {
	p.t.Helper()
	cert, err := p.ca.IssueServer([]string{"localhost"}, time.Hour)
	if err != nil {
		p.t.Fatal(err)
	}
	var lis net.Listener
	for range 50 { // 重启时端口可能短暂处于 TIME_WAIT
		if lis, err = net.Listen("tcp", addr); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		p.t.Fatal(err)
	}
	p.hubAddr = lis.Addr().String()
	p.hubSrv = grpc.NewServer(ServerOptions(ServerTLSConfig(cert, p.ca))...)
	p.hub.Register(p.hubSrv)
	go func() { _ = p.hubSrv.Serve(lis) }()
}

func (p *platform) enroll(token string) (*Enrollment, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return Enroll(ctx, p.enrollAddr, "localhost", p.fp, token, &tunnelv1.NodeInfo{Hostname: "node-1", AgentVersion: "test"})
}

// controls 收集节点收到的控制消息。
type controls chan *tunnelv1.ControlMessage

func (c controls) HandleControl(_ context.Context, msg *tunnelv1.ControlMessage) { c <- msg }

func (p *platform) startAgent(e *Enrollment, dial Dialer, mutate func(*AgentConfig)) (*Agent, controls, *MemoryCertStore) {
	p.t.Helper()
	ctl := make(controls, 16)
	store := NewMemoryCertStore(e.Cert)
	cfg := AgentConfig{
		Address: p.hubAddr, ServerName: "localhost", CA: e.CA, Certs: store,
		Node:    func() *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{Hostname: "node-1"} },
		Handler: ctl, Dial: dial, Logger: quiet,
		Backoff: Backoff{Initial: 50 * time.Millisecond, Max: 300 * time.Millisecond},
		Reconcile: func(context.Context) *tunnelv1.ReconcileReport {
			return &tunnelv1.ReconcileReport{Instances: []*tunnelv1.InstanceStatus{{InstanceId: "ins_1", State: "running"}}}
		},
	}
	if mutate != nil {
		mutate(&cfg)
	}
	a := NewAgent(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = a.Run(ctx); close(done) }()
	p.t.Cleanup(func() { cancel(); <-done })
	return a, ctl, store
}

func waitFor[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
	var zero T
	return zero
}

func TestEnrollment(t *testing.T) {
	p := startPlatform(t)
	if _, err := p.enroll("bad-token"); status.Code(errors.Unwrap(err)) != codes.PermissionDenied {
		t.Fatalf("bad token: %v", err)
	}
	// 指纹不符：拒绝与注册服务通信，令牌不被消耗。
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// 改动第一个十六进制字符，保证与真实指纹不同（原先固定替换为 "00"，真实指纹以 00 开头时会误判）。
	wrong := map[byte]string{'0': "1"}[p.fp[0]]
	if wrong == "" {
		wrong = "0"
	}
	if _, err := Enroll(ctx, p.enrollAddr, "localhost", wrong+p.fp[1:], "good-token", &tunnelv1.NodeInfo{}); err == nil {
		t.Fatal("wrong CA fingerprint must fail")
	}
	e, err := p.enroll("good-token")
	if err != nil {
		t.Fatal(err)
	}
	if id, err := pki.NodeIDFromCertificate(e.Cert.Leaf); err != nil || id != e.NodeID || e.TargetID != "tgt_1" {
		t.Fatalf("enrollment: %+v %v", e, err)
	}
	if _, err := p.enroll("good-token"); err == nil {
		t.Fatal("registration token must be single-use")
	}
}

func TestEnrollmentCustomDialerReceivesConfiguredHostname(t *testing.T) {
	p := startPlatform(t)
	_, port, err := net.SplitHostPort(p.enrollAddr)
	if err != nil {
		t.Fatal(err)
	}
	target := net.JoinHostPort("localhost", port)
	seen := make(chan string, 1)
	dialer := func(ctx context.Context, addr string) (net.Conn, error) {
		select {
		case seen <- addr:
		default:
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp", p.enrollAddr)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := Enroll(ctx, target, "localhost", p.fp, "good-token", &tunnelv1.NodeInfo{Hostname: "node-1"}, grpc.WithContextDialer(dialer)); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-seen:
		if got != target {
			t.Fatalf("custom dialer received %q, want %q", got, target)
		}
	case <-time.After(time.Second):
		t.Fatal("custom dialer was not called")
	}
}

func TestEnrollmentRejectsInvalidCSRSignatureBeforeRedeemingToken(t *testing.T) {
	p := startPlatform(t)
	_, csr, err := pki.NewKeyAndCSR("node-1")
	if err != nil {
		t.Fatal(err)
	}
	// DER 仍可解析，但最后的签名字节已损坏。
	csr[len(csr)-1] ^= 1
	s := &EnrollmentServer{CA: p.ca, Redeemer: p.redeemer, CertTTL: time.Hour, Logger: quiet}
	_, err = s.Register(context.Background(), &tunnelv1.RegisterRequest{
		Token: "good-token", CsrDer: csr, Node: &tunnelv1.NodeInfo{Hostname: "node-1"},
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("invalid CSR signature: %v", err)
	}
	if _, err := p.enroll("good-token"); err != nil {
		t.Fatalf("invalid CSR must not consume the registration token: %v", err)
	}
}

func TestControlChannel(t *testing.T) {
	p := startPlatform(t)
	e, err := p.enroll("good-token")
	if err != nil {
		t.Fatal(err)
	}
	a, ctl, _ := p.startAgent(e, nil, nil)
	if got := waitFor(t, p.rec.connected, "connect"); got != e.NodeID {
		t.Fatalf("connected node %q, want %q", got, e.NodeID)
	}
	// NodeConnected 在登记会话之前调用（以便拒绝节点），因此稍等会话登记完成。
	for i := 0; !p.hub.Connected(e.NodeID); i++ {
		if i > 100 {
			t.Fatal("hub must report the node as connected")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 连接及每个周期都先发送包含防火墙健康状态的心跳，再发送全量对账。
	if m := waitFor(t, p.rec.messages, "initial heartbeat"); m.GetHeartbeat() == nil {
		t.Fatalf("first node message must be a heartbeat, got %T", m.GetPayload())
	}
	for {
		m := waitFor(t, p.rec.messages, "reconcile and heartbeat")
		if r := m.GetReconcile(); r != nil && len(r.GetInstances()) > 0 {
			if r.GetInstances()[0].GetInstanceId() != "ins_1" {
				t.Fatalf("initial reconcile: %v", r)
			}
			break
		}
	}
	periodicDeadline := time.After(3 * time.Second)
	sawPeriodicHeartbeat := false
	for {
		select {
		case m := <-p.rec.messages:
			sawPeriodicHeartbeat = sawPeriodicHeartbeat || m.GetHeartbeat() != nil
			if m.GetReconcile() != nil {
				if !sawPeriodicHeartbeat {
					t.Fatal("periodic reconcile arrived before its heartbeat")
				}
				if p.rec.count(e.NodeID) != 1 {
					t.Fatal("periodic reconcile must not reconnect the tunnel")
				}
				goto periodicReconcileReceived
			}
		case <-periodicDeadline:
			t.Fatal("timed out waiting for periodic reconcile")
		}
	}

periodicReconcileReceived:

	// 平台 → 节点。
	ctx := context.Background()
	if err := p.hub.Send(ctx, e.NodeID, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{
		Ensure: &tunnelv1.EnsureInstance{OperationId: "op_1", InstanceId: "ins_1", Image: "runtime:test"},
	}}); err != nil {
		t.Fatal(err)
	}
	if m := waitFor(t, ctl, "ensure"); m.GetEnsure().GetOperationId() != "op_1" {
		t.Fatalf("control message: %v", m)
	}
	// 节点 → 平台。
	if err := a.Send(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Result{
		Result: &tunnelv1.OperationResult{OperationId: "op_1", Ok: true},
	}}); err != nil {
		t.Fatal(err)
	}
	for {
		if m := waitFor(t, p.rec.messages, "operation result"); m.GetResult().GetOperationId() == "op_1" {
			break
		}
	}
	if err := p.hub.Send(ctx, ids.New(ids.Node), &tunnelv1.ControlMessage{}); !errors.Is(err, ErrNodeOffline) {
		t.Fatalf("unknown node: %v", err)
	}
}

func TestReconcileFailureReleasesOrderingGuard(t *testing.T) {
	var guard sync.Mutex
	a := NewAgent(AgentConfig{
		ReconcileGuard: &guard,
		Reconcile: func(ctx context.Context) *tunnelv1.ReconcileReport {
			<-ctx.Done()
			return nil
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	a.sendReconcile(ctx)
	locked := make(chan struct{})
	go func() {
		guard.Lock()
		close(locked)
		guard.Unlock()
	}()
	select {
	case <-locked:
	case <-time.After(time.Second):
		t.Fatal("reconcile guard remained locked after snapshot failure")
	}
}

func TestOpenStream(t *testing.T) {
	p := startPlatform(t)
	e, _ := p.enroll("good-token")

	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = echo.Close() }()
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(c, c); _ = c.Close() }()
		}
	}()
	dial := func(ctx context.Context, instanceID string, port uint32) (net.Conn, error) {
		if instanceID != "ins_echo" || port != 3773 {
			return nil, errors.New("no such instance")
		}
		var d net.Dialer
		return d.DialContext(ctx, "tcp", echo.Addr().String())
	}
	p.startAgent(e, dial, nil)
	waitFor(t, p.rec.connected, "connect")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := p.hub.OpenStream(ctx, e.NodeID, "ins_echo", 3773)
	if err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 1<<20) // 1 MiB，跨越多个数据帧
	_, _ = rand.Read(payload)
	go func() { _, _ = conn.Write(payload) }()
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("echoed payload differs")
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	// 多条数据流并发。
	var wg sync.WaitGroup
	for i := range byte(8) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := p.hub.OpenStream(ctx, e.NodeID, "ins_echo", 3773)
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = c.Close() }()
			msg := []byte{i, 'x', 'y'}
			_, _ = c.Write(msg)
			buf := make([]byte, 3)
			if _, err := io.ReadFull(c, buf); err != nil || !bytes.Equal(buf, msg) {
				t.Errorf("stream %d: %v %v", i, buf, err)
			}
		}()
	}
	wg.Wait()

	if _, err := p.hub.OpenStream(ctx, e.NodeID, "ins_missing", 3773); err == nil {
		t.Fatal("dial failure on the node must fail OpenStream")
	}
}

func TestReconnectAfterHubRestart(t *testing.T) {
	p := startPlatform(t)
	e, _ := p.enroll("good-token")
	p.startAgent(e, nil, nil)
	waitFor(t, p.rec.connected, "first connect")

	// 模拟 Hub 重启：停止服务器，节点检测到断开；在同一地址重新启动后节点自动重连。
	addr := p.hubAddr
	p.hubSrv.Stop()
	waitFor(t, p.rec.gone, "disconnect")
	time.Sleep(200 * time.Millisecond) // 停机期间节点会重试失败若干次
	start := time.Now()
	p.serveHub(addr)
	waitFor(t, p.rec.connected, "reconnect")
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("reconnect took %v", d)
	}
	if n := p.rec.count(e.NodeID); n != 2 {
		t.Fatalf("expected 2 connections, got %d", n)
	}
}

func TestRejectsUntrustedNodes(t *testing.T) {
	p := startPlatform(t)

	// 由其他 CA 签发的证书无法建立连接。
	other := startPlatform(t)
	foreign, _ := other.enroll("good-token")
	foreign.CA = p.ca.Certificate()
	p.startAgent(foreign, nil, nil)

	// 平台拒绝的节点（例如已删除）：连接被拒绝，节点按退避重试但始终不上线。
	e, _ := p.enroll("good-token")
	p.rec.mu.Lock()
	p.rec.reject[e.NodeID] = true
	p.rec.mu.Unlock()
	p.startAgent(e, nil, nil)

	select {
	case id := <-p.rec.connected:
		t.Fatalf("untrusted node %s must not connect", id)
	case <-time.After(time.Second):
	}
	if p.hub.Connected(e.NodeID) || p.hub.Connected(foreign.NodeID) {
		t.Fatal("rejected nodes must not be registered")
	}
}

func TestNewSessionReplacesOld(t *testing.T) {
	p := startPlatform(t)
	e, _ := p.enroll("good-token")
	cert := e.Cert
	client := func() tunnelv1.TunnelServiceClient {
		pool := p.ca.Pool()
		conn, err := grpc.NewClient(p.hubAddr, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
			MinVersion: tls.VersionTLS13, RootCAs: pool, ServerName: "localhost", Certificates: []tls.Certificate{cert},
		})))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return tunnelv1.NewTunnelServiceClient(conn)
	}
	connect := func() grpc.BidiStreamingClient[tunnelv1.AgentMessage, tunnelv1.ControlMessage] {
		s, err := client().Connect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		_ = s.Send(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Hello{Hello: &tunnelv1.Hello{}}})
		if m, err := s.Recv(); err != nil || m.GetHelloAck() == nil {
			t.Fatalf("hello ack: %v %v", m, err)
		}
		return s
	}
	first := connect()
	waitFor(t, p.rec.connected, "first")
	connect()
	waitFor(t, p.rec.connected, "second")
	if _, err := first.Recv(); status.Code(err) != codes.Aborted {
		t.Fatalf("old session must be aborted, got %v", err)
	}
	if !p.hub.Connected(e.NodeID) {
		t.Fatal("the new session must stay registered")
	}
	// 被取代的会话结束时不能记录断开：新会话已记录连接，节点仍在线。
	select {
	case id := <-p.rec.gone:
		t.Fatalf("replaced session reported %s as disconnected", id)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestCertificateRenewal(t *testing.T) {
	p := startPlatform(t)
	e, _ := p.enroll("good-token")
	// 换成剩余有效期不足三分之一的证书，连接后应自动轮换为 30 天证书。
	key, csr, _ := pki.NewKeyAndCSR("node-1")
	short, err := p.ca.SignNode(csr, e.NodeID, 2*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	e.Cert = tls.Certificate{Certificate: [][]byte{short.Raw}, PrivateKey: key, Leaf: short}
	_, _, store := p.startAgent(e, nil, nil)
	waitFor(t, p.rec.connected, "connect")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c, _ := store.Certificate()
		if time.Until(c.Leaf.NotAfter) > 29*24*time.Hour {
			if id, err := pki.NodeIDFromCertificate(c.Leaf); err != nil || id != e.NodeID {
				t.Fatalf("renewed certificate identity: %q %v", id, err)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("certificate was not renewed")
}

// TestSendAfterDisconnectFailsFast 断线后 Send 立即返回 ErrNotConnected，不阻塞到调用方超时，也不静默丢弃。
func TestSendAfterDisconnectFailsFast(t *testing.T) {
	p := startPlatform(t)
	e, _ := p.enroll("good-token")
	a, _, _ := p.startAgent(e, nil, func(c *AgentConfig) {
		// 拉长重连间隔，保证断线期间确实处于未连接状态。
		c.Backoff = Backoff{Initial: 5 * time.Second, Max: 5 * time.Second}
	})
	waitFor(t, p.rec.connected, "connect")
	ctx := context.Background()
	// Hub 侧先登记连接，Agent 收到 HelloAck 后才建立会话：等到发送成功再继续。
	sent := false
	for range 100 {
		if err := a.Send(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{Heartbeat: &tunnelv1.Heartbeat{}}}); err == nil {
			sent = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !sent {
		t.Fatal("send never succeeded while connected")
	}
	p.hubSrv.Stop()
	waitFor(t, p.rec.gone, "disconnect")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		sctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		start := time.Now()
		err := a.Send(sctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{Heartbeat: &tunnelv1.Heartbeat{}}})
		cancel()
		if errors.Is(err, ErrNotConnected) {
			if time.Since(start) > time.Second {
				t.Fatalf("Send took %v to report the disconnect", time.Since(start))
			}
			return
		}
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		// 客户端可能尚未察觉断开：消息写进了即将关闭的连接，稍后再试。
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("Send never reported ErrNotConnected after the hub went away")
}

// TestNodeInfoRefresh：能力（沙箱运行时、集群 RuntimeClass 等）在连接期间变化时，Agent 不重连，按周期发送一次 NodeInfo；
// 没有变化时不发送。
func TestNodeInfoRefresh(t *testing.T) {
	p := startPlatform(t)
	e, err := p.enroll("good-token")
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu       sync.Mutex
		runtimes = []string{"runc", "kata"}
	)
	_, _, _ = p.startAgent(e, nil, func(c *AgentConfig) {
		c.NodeRefresh = 50 * time.Millisecond
		c.Node = func() *tunnelv1.NodeInfo {
			mu.Lock()
			defer mu.Unlock()
			return &tunnelv1.NodeInfo{Hostname: "node-1", SandboxRuntimes: slices.Clone(runtimes)}
		}
	})
	waitFor(t, p.rec.connected, "connect")
	quiet := time.After(400 * time.Millisecond)
	for done := false; !done; {
		select {
		case m := <-p.rec.messages:
			if m.GetNodeInfo() != nil {
				t.Fatalf("unchanged capabilities must not be re-reported: %v", m.GetNodeInfo())
			}
		case <-quiet:
			done = true
		}
	}
	mu.Lock()
	runtimes = []string{"runc", "runsc"}
	mu.Unlock()
	for {
		m := waitFor(t, p.rec.messages, "node info update")
		if n := m.GetNodeInfo(); n != nil {
			if !slices.Equal(n.GetSandboxRuntimes(), []string{"runc", "runsc"}) {
				t.Fatalf("updated runtimes: %v", n.GetSandboxRuntimes())
			}
			break
		}
	}
	if p.rec.count(e.NodeID) != 1 {
		t.Fatal("a capability update must not reconnect the tunnel")
	}
	quiet = time.After(400 * time.Millisecond)
	for done := false; !done; {
		select {
		case m := <-p.rec.messages:
			if m.GetNodeInfo() != nil {
				t.Fatal("the same update must be sent once")
			}
		case <-quiet:
			done = true
		}
	}
}
