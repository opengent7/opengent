package relay

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/tunnel"
	"github.com/opengent7/opengent/server/internal/tunnel/stream"
	relayv1 "github.com/opengent7/opengent/server/proto/gen/relay/v1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// realKey 是模型供应商的真实 Key：只在 Gateway 代换端点的内存中出现，中继看到的字节里不能有它。
const realKey = "sk-real-SECRET-provider-key"

// syncLog 是并发安全的日志缓冲。
type syncLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncLog) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncLog) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// instances 是测试用的实例引导令牌与实例事件处理（Hub 与注册服务共用）。
type instances struct {
	mu        sync.Mutex
	tokens    map[string]string
	serials   map[string]string
	connected chan string
}

func (r *instances) RedeemInstance(_ context.Context, token string, sign func(string) (*x509.Certificate, error)) (string, string, *x509.Certificate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id, ok := r.tokens[token]
	if !ok {
		return "", "", nil, tunnel.ErrInvalidToken
	}
	delete(r.tokens, token)
	cert, err := sign(id)
	if err != nil {
		return "", "", nil, err
	}
	r.serials[id] = cert.SerialNumber.Text(16)
	return id, "tgt_1", cert, nil
}

func (r *instances) InstanceConnected(_ context.Context, id, serial string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.serials[id] != serial {
		return errors.New("not the current certificate")
	}
	r.connected <- id
	return nil
}

func (r *instances) InstanceMessage(context.Context, string, *tunnelv1.AgentMessage) error {
	return nil
}
func (r *instances) InstanceDisconnected(context.Context, string) {}
func (r *instances) InstanceCertificateRenewed(context.Context, string, string, string) error {
	return nil
}

// noNodes 拒绝所有节点（本测试只有实例）。
type noNodes struct{}

func (noNodes) Redeem(context.Context, string, *tunnelv1.NodeInfo) (string, string, error) {
	return "", "", tunnel.ErrInvalidToken
}

func (noNodes) NodeConnected(context.Context, string, string, *tunnelv1.Hello) (time.Time, error) {
	return time.Time{}, errors.New("no nodes")
}
func (noNodes) NodeMessage(context.Context, string, *tunnelv1.AgentMessage) error { return nil }
func (noNodes) NodeDisconnected(context.Context, string, time.Time)               {}

// resolver 把每个实例的模型请求代换到测试上游。
type resolver struct{ up gateway.Upstream }

func (r resolver) ResolveCredential(context.Context, string, string, string) (gateway.Upstream, error) {
	return r.up, nil
}

func (r resolver) ResolveCaller(context.Context, string, string) (gateway.Upstream, error) {
	return gateway.Upstream{TenantID: r.up.TenantID, ProjectID: r.up.ProjectID, UserID: r.up.UserID}, nil
}

type noRenew struct{}

func (noRenew) InstanceCertificateRenewed(context.Context, string, string, string) error { return nil }

// platform 是 Gateway 与控制面的真实服务：Hub（gRPC，mTLS）与代换端点（HTTPS，mTLS）只监听进程内 listener，注册服务
// 监听 TCP（相当于控制面的 8443）。
type platform struct {
	hub        *tunnel.Hub
	hubLn      *Listener
	credLn     *Listener
	enrollAddr string
	inst       *instances
	upstream   chan string // 上游收到的 Authorization
}

func startPlatformServices(t *testing.T, h *harness) *platform {
	t.Helper()
	p := &platform{
		hubLn: NewListener("hub"), credLn: NewListener("credential"), upstream: make(chan string, 4),
		inst: &instances{tokens: map[string]string{}, serials: map[string]string{}, connected: make(chan string, 4)},
	}
	quiet := slog.New(slog.DiscardHandler)
	serverCert := func() tls.Certificate {
		c, err := h.ca.IssueServer([]string{testServerName}, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	// Tunnel Hub：与 app.ServeHub 相同的 TLS 与 gRPC 选项。
	p.hub = tunnel.NewHub(tunnel.HubConfig{Logger: quiet, Handler: noNodes{}, Instances: p.inst, CA: h.ca, HeartbeatInterval: time.Second})
	hubSrv := grpc.NewServer(tunnel.ServerOptions(tunnel.ServerTLSConfig(serverCert(), h.ca))...)
	p.hub.Register(hubSrv)
	go func() { _ = hubSrv.Serve(p.hubLn) }()
	t.Cleanup(hubSrv.Stop)

	// 控制面注册服务。
	enrollSrv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{serverCert()}})))
	tunnelv1.RegisterEnrollmentServiceServer(enrollSrv, &tunnel.EnrollmentServer{
		CA: h.ca, Redeemer: noNodes{}, Instances: p.inst, CertTTL: time.Hour, Logger: quiet,
	})
	ln := listen(t)
	p.enrollAddr = ln.Addr().String()
	go func() { _ = enrollSrv.Serve(ln) }()
	t.Cleanup(enrollSrv.Stop)

	// 模型供应商（SSE）与凭据代换端点：与 app.ServeCredentials 相同的 mTLS。
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.upstream <- r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range 3 {
			_, _ = io.WriteString(w, "data: chunk-"+string(rune('0'+i))+" "+strings.ToUpper(string(body[:4]))+"\n\n")
			w.(http.Flusher).Flush()
		}
	}))
	t.Cleanup(up.Close)
	base, _ := url.Parse(up.URL + "/v1")
	proxy := &gateway.CredentialProxy{
		Resolver: resolver{up: gateway.Upstream{TenantID: "tnt_x", ProjectID: "prj_x", UserID: "usr_x", ProviderID: "mdp_1", BaseURL: base, Bearer: true, Key: realKey}},
		Renewer:  noRenew{}, CA: h.ca, CertTTL: time.Hour, Transport: up.Client().Transport, Logger: quiet,
	}
	credSrv := &http.Server{
		Handler: proxy, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second,
		TLSConfig: &tls.Config{
			MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{serverCert()},
			ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: h.ca.Pool(),
		},
		ErrorLog: slog.NewLogLogger(quiet.Handler(), slog.LevelDebug),
	}
	go func() { _ = credSrv.ServeTLS(p.credLn, "", "") }()
	t.Cleanup(func() { _ = credSrv.Close() })
	return p
}

type connectorOpts struct {
	peer       *Peer
	conns      int
	maxStreams int
	logs       io.Writer
	onRenewed  func(context.Context, CertificateIssued) error
	reg        *prometheus.Registry
}

func (h *harness) peer() Peer {
	return Peer{Name: "hk-1", Addr: h.conn, SPKISHA256: pki.SPKIFingerprint(h.certs.Leaf())}
}

// runConnector 运行真实的 Gateway 连接器，测试结束时停止（排空）并等待退出。
func runConnector(t *testing.T, h *harness, p *platform, o connectorOpts) *Connector {
	t.Helper()
	peer := h.peer()
	if o.peer != nil {
		peer = *o.peer
	}
	if o.logs == nil {
		o.logs = io.Discard
	}
	cfg := ConnectorConfig{
		Peers: []Peer{peer}, ConnectionsPerPeer: o.conns, MaxStreams: o.maxStreams, Replica: "gw-0", CA: h.ca,
		Backoff:   stream.Backoff{Initial: 50 * time.Millisecond, Max: 200 * time.Millisecond},
		Logger:    slog.New(slog.NewTextHandler(o.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		OnRenewed: o.onRenewed, DrainGrace: 200 * time.Millisecond,
	}
	if o.reg != nil {
		cfg.Registerer = o.reg
	}
	if p != nil {
		cfg.Hub, cfg.Credential, cfg.EnrollUpstream = p.hubLn, p.credLn, p.enrollAddr
	}
	c, err := NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("connector did not stop")
		}
	})
	return c
}

type ctlSink struct{}

func (ctlSink) HandleControl(context.Context, *tunnelv1.ControlMessage) {}

func TestConnectorDrainCancelsBlockedControlSend(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	c, err := NewConnector(ConnectorConfig{
		CA: h.ca, Peers: []Peer{h.peer()}, ConnectionsPerPeer: 1,
		DrainGrace: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("connector did not stop")
		}
	})
	waitFor(t, func() bool { return c.Sessions() == 1 })
	c.mu.Lock()
	var sess *connectorSession
	for s := range c.sessions {
		sess = s
	}
	c.mu.Unlock()
	// 模拟另一条控制消息持有发送锁并阻塞在流控上，Drain 也会排队。
	sess.sendMu.Lock()
	defer sess.sendMu.Unlock()
	cancel()
	select {
	case <-sess.ctrl.Context().Done():
	case <-time.After(time.Second):
		t.Fatal("drain deadline did not cancel the blocked control stream")
	}
}

// TestConnectorEndToEnd：真实中继 + 真实连接器 + 真实 Hub / 注册服务 / 代换端点。沙箱经中继三个端口完成注册、建立
// 实例隧道（平台经 Hub 打开到实例端口的数据流）与一次 SSE 模型请求；中继两侧都只有 TLS 记录。
func TestConnectorEndToEnd(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	p := startPlatformServices(t, h)
	reg := prometheus.NewRegistry()
	c := runConnector(t, h, p, connectorOpts{conns: 2, reg: reg})
	waitFor(t, func() bool { return h.relay.sessionCount() == 2 && c.Sessions() == 2 })
	if got := testutil.ToFloat64(c.metrics.sessions.WithLabelValues("hk-1")); got != 2 {
		t.Fatalf("sessions gauge = %v", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// 1. 注册：令牌经中继到控制面注册服务，实例按 CA 指纹与 server_name 校验平台（中继无法终止这条 TLS）。
	instanceID := ids.New(ids.Instance)
	token := secretMarker
	p.inst.mu.Lock()
	p.inst.tokens[token] = instanceID
	p.inst.mu.Unlock()
	e, err := tunnel.Enroll(ctx, h.ports[relayv1.Service_SERVICE_ENROLL], testServerName,
		tunnel.CertificateFingerprint(h.ca.Certificate()), token, &tunnelv1.NodeInfo{Hostname: "sandbox"})
	if err != nil {
		t.Fatal(err)
	}
	if e.NodeID != instanceID {
		t.Fatalf("enrolled as %s", e.NodeID)
	}

	// 2. 实例主动隧道经中继连到 Hub；平台打开到实例端口的数据流。
	echo := listen(t)
	go func() {
		for {
			conn, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(conn, conn); _ = conn.Close() }()
		}
	}()
	agent := tunnel.NewAgent(tunnel.AgentConfig{
		Address: h.ports[relayv1.Service_SERVICE_HUB], ServerName: testServerName, CA: e.CA, Certs: tunnel.NewMemoryCertStore(e.Cert),
		Node: func() *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{Hostname: "sandbox"} }, Handler: ctlSink{},
		Dial: func(ctx context.Context, _ string, _ uint32) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", echo.Addr().String())
		},
		Backoff: tunnel.Backoff{Initial: 50 * time.Millisecond, Max: 200 * time.Millisecond},
		Logger:  slog.New(slog.DiscardHandler),
	})
	actx, acancel := context.WithCancel(ctx)
	adone := make(chan struct{})
	go func() { _ = agent.Run(actx); close(adone) }()
	defer func() { acancel(); <-adone }()
	select {
	case id := <-p.inst.connected:
		if id != instanceID {
			t.Fatalf("hub saw %s", id)
		}
	case <-ctx.Done():
		t.Fatal("instance tunnel did not connect through the relay")
	}
	var conn net.Conn
	waitFor(t, func() bool {
		conn, err = p.hub.OpenStream(ctx, instanceID, instanceID, 7443)
		return err == nil
	})
	if _, err := conn.Write([]byte(secretMarker)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len(secretMarker))
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != secretMarker {
		t.Fatalf("echo through the relayed hub: %q %v", buf, err)
	}
	_ = conn.Close()

	// 3. 模型请求：实例证书 mTLS 经中继到代换端点，真实 Key 只在代换端点内存中替换，SSE 逐条到达。
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: h.ca.Pool(), ServerName: testServerName, Certificates: []tls.Certificate{e.Cert},
	}}}
	defer client.CloseIdleConnections()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+h.ports[relayv1.Service_SERVICE_CREDENTIAL]+"/p/mdp_1/chat/completions",
		strings.NewReader("ogi_ "+secretMarker))
	req.Header.Set("Authorization", "Bearer og-ph-placeholder")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("credential proxy: %d %v", resp.StatusCode, resp.Header)
	}
	sc := bufio.NewScanner(resp.Body)
	var events []string
	for sc.Scan() {
		if line := sc.Text(); strings.HasPrefix(line, "data: ") {
			events = append(events, line)
		}
	}
	_ = resp.Body.Close()
	if len(events) != 3 || events[2] != "data: chunk-2 OGI_" {
		t.Fatalf("SSE events: %q", events)
	}
	if got := <-p.upstream; got != "Bearer "+realKey {
		t.Fatalf("upstream saw %q", got)
	}

	// 中继两侧（沙箱侧的原始字节）都没有令牌、正文与真实 Key。
	for svc, tl := range h.taps {
		for _, tp := range tl.all() {
			r, w := tp.snapshot()
			for _, b := range [][]byte{r, w} {
				if bytes.Contains(b, []byte(secretMarker)) || bytes.Contains(b, []byte(realKey)) {
					t.Fatalf("plaintext visible on the relay's %s port", serviceLabel(svc))
				}
			}
		}
	}
	for _, svc := range publicServices {
		if got := testutil.ToFloat64(c.metrics.opens.WithLabelValues(serviceLabel(svc), openForwarded)); got < 1 {
			t.Fatalf("%s forwarded = %v", serviceLabel(svc), got)
		}
		if got := h.result(svc, resultForwarded); got < 1 {
			t.Fatalf("relay %s forwarded = %v", serviceLabel(svc), got)
		}
	}
	// 中继的假上游从未被使用：上游只由连接器决定。
	for svc, u := range h.ups {
		if u.count() != 0 {
			t.Fatalf("relay reached %s fixture upstream directly", serviceLabel(svc))
		}
	}
}

// TestConnectorReconnects：中继的连接器端口重启后，连接器按退避自动重连。
func TestConnectorReconnects(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	ln := listen(t)
	addr := ln.Addr().String()
	serve := func(l net.Listener) *grpc.Server {
		gs := grpc.NewServer(h.relay.GRPCServerOptions()...)
		h.relay.Register(gs)
		go func() { _ = gs.Serve(l) }()
		return gs
	}
	gs := serve(ln)
	peer := h.peer()
	peer.Addr = addr
	c := runConnector(t, h, nil, connectorOpts{peer: &peer, conns: 1})
	waitFor(t, func() bool { return c.Sessions() == 1 })

	gs.Stop()
	waitFor(t, func() bool { return c.Sessions() == 0 })
	// 端口可能短暂处于 TIME_WAIT。
	var err error
	for range 50 {
		if ln, err = net.Listen("tcp", addr); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	gs = serve(ln)
	defer gs.Stop()
	waitFor(t, func() bool {
		return c.Sessions() == 1 && testutil.ToFloat64(c.metrics.sessions.WithLabelValues("hk-1")) == 1
	})
}

// TestConnectorRefusesWrongRelay：指纹或名称与配置不符的中继在 TLS 握手阶段被拒绝，日志写明原因。
func TestConnectorRefusesWrongRelay(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	right := h.peer()
	flip := map[byte]string{'0': "1"}[right.SPKISHA256[0]]
	if flip == "" {
		flip = "0"
	}
	for name, tc := range map[string]struct {
		peer Peer
		want string
	}{
		"fingerprint": {Peer{Name: "hk-1", Addr: h.conn, SPKISHA256: flip + right.SPKISHA256[1:]}, "SPKI fingerprint mismatch"},
		"name":        {Peer{Name: "hk-2", Addr: h.conn, SPKISHA256: right.SPKISHA256}, "relay name mismatch"},
	} {
		t.Run(name, func(t *testing.T) {
			logs := &syncLog{}
			c := runConnector(t, h, nil, connectorOpts{peer: &tc.peer, conns: 1, logs: logs})
			waitFor(t, func() bool { return strings.Contains(logs.String(), tc.want) })
			if c.Sessions() != 0 || h.relay.sessionCount() != 0 {
				t.Fatal("a mismatching relay must not get a session")
			}
		})
	}
}

// TestConnectorRenewsRelayCertificate：中继证书到期前，连接器用同一把私钥为它续期并写审计；指纹不变。
func TestConnectorRenewsRelayCertificate(t *testing.T) {
	h := newHarness(t, harnessOpts{certTTL: 2 * time.Minute})
	before := h.certs.Leaf()
	issued := make(chan CertificateIssued, 1)
	c := runConnector(t, h, nil, connectorOpts{conns: 1, onRenewed: func(_ context.Context, ci CertificateIssued) error {
		issued <- ci
		return nil
	}})
	var rec CertificateIssued
	select {
	case rec = <-issued:
	case <-time.After(5 * time.Second):
		t.Fatal("renewal was not issued")
	}
	waitFor(t, func() bool { return h.certs.Leaf().SerialNumber.Text(16) == rec.Serial })
	after := h.certs.Leaf()
	if rec.Name != "hk-1" || rec.SPKISHA256 != pki.SPKIFingerprint(before) || pki.SPKIFingerprint(after) != rec.SPKISHA256 ||
		!after.NotAfter.After(before.NotAfter.Add(24*time.Hour)) {
		t.Fatalf("renewal: %+v, new expiry %v", rec, after.NotAfter)
	}

	// 续期的拒绝条件：换了私钥、证书还不需要续期、过于频繁、审计失败。
	log := slog.New(slog.DiscardHandler)
	due := func() *x509.Certificate { return before }
	otherKey, _, _ := pki.NewKey()
	otherCSR, _ := pki.NewCSR(otherKey, "x")
	sameCSR, _ := h.certs.CSR()
	sess := &connectorSession{peer: h.peer(), leaf: due}
	if r := c.renew(context.Background(), sess, otherCSR, log); r.GetError() == "" {
		t.Fatal("a CSR for another key must be refused")
	}
	if r := c.renew(context.Background(), &connectorSession{peer: h.peer(), leaf: func() *x509.Certificate { return after }}, sameCSR, log); r.GetError() == "" {
		t.Fatal("renewal of a fresh certificate must be refused")
	}
	if r := c.renew(context.Background(), sess, sameCSR, log); r.GetError() == "" {
		t.Fatal("a second renewal within the minimum interval must be refused")
	}
	failing, err := NewConnector(ConnectorConfig{CA: h.ca, Peers: []Peer{h.peer()}, OnRenewed: func(context.Context, CertificateIssued) error {
		return errors.New("db down")
	}})
	if err != nil {
		t.Fatal(err)
	}
	if r := failing.renew(context.Background(), sess, sameCSR, log); r.GetError() == "" || len(r.GetCertificateDer()) != 0 {
		t.Fatal("a renewal that cannot be audited must not be delivered")
	}
}

// TestConnectorRenewalAwaitsApproval 覆盖确认事项 49 的人工确认模式：AuthorizeRenewal 返回 ErrRenewalAwaitingApproval 时不签发、
// 不写审计，中继继续使用当前证书（错误信息说明等待批准），指标记 awaiting_approval；批准后同一请求签发；授权本身失败时也不签发。
func TestConnectorRenewalAwaitsApproval(t *testing.T) {
	h := newHarness(t, harnessOpts{certTTL: 2 * time.Minute})
	leaf := h.certs.Leaf()
	csr, err := h.certs.CSR()
	if err != nil {
		t.Fatal(err)
	}
	var (
		approved bool
		requests []RenewalRequest
		issued   int
	)
	c, err := NewConnector(ConnectorConfig{
		CA: h.ca, Peers: []Peer{h.peer()},
		AuthorizeRenewal: func(_ context.Context, r RenewalRequest) error {
			requests = append(requests, r)
			if !approved {
				return ErrRenewalAwaitingApproval
			}
			return nil
		},
		OnRenewed: func(context.Context, CertificateIssued) error { issued++; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	sess := &connectorSession{peer: h.peer(), leaf: func() *x509.Certificate { return leaf }}
	r := c.renew(context.Background(), sess, csr, log)
	if r.GetError() != ErrRenewalAwaitingApproval.Error() || len(r.GetCertificateDer()) != 0 || issued != 0 {
		t.Fatalf("pending approval must not issue: %v, issued %d", r, issued)
	}
	if len(requests) != 1 || requests[0].Name != "hk-1" || requests[0].SPKISHA256 != pki.SPKIFingerprint(leaf) ||
		!requests[0].CurrentNotAfter.Equal(leaf.NotAfter) {
		t.Fatalf("renewal request passed to the authorizer: %+v", requests)
	}
	if got := testutil.ToFloat64(c.metrics.renewals.WithLabelValues("hk-1", renewalAwaiting)); got != 1 {
		t.Fatalf("awaiting_approval metric: %v", got)
	}
	// 等待批准不占用续期频率限制：批准后立即签发。
	approved = true
	r = c.renew(context.Background(), sess, csr, log)
	if r.GetError() != "" || len(r.GetCertificateDer()) == 0 || issued != 1 {
		t.Fatalf("approved renewal: %v, issued %d", r.GetError(), issued)
	}
	if got := testutil.ToFloat64(c.metrics.renewals.WithLabelValues("hk-1", renewalIssued)); got != 1 {
		t.Fatalf("issued metric: %v", got)
	}
	if got := testutil.ToFloat64(c.metrics.certExpiry.WithLabelValues("hk-1")); got <= 0 {
		t.Fatalf("certificate expiry gauge: %v", got)
	}

	failing, err := NewConnector(ConnectorConfig{CA: h.ca, Peers: []Peer{h.peer()}, AuthorizeRenewal: func(context.Context, RenewalRequest) error {
		return errors.New("db down")
	}})
	if err != nil {
		t.Fatal(err)
	}
	if r := failing.renew(context.Background(), sess, csr, log); r.GetError() == "" || len(r.GetCertificateDer()) != 0 {
		t.Fatal("a renewal that cannot be authorized must not be issued")
	}
}

// fakeRelay 是只用于测试连接器边界情况的中继：控制流由测试直接驱动，记录 OpenData 的第一帧与 Drain。
type fakeRelay struct {
	relayv1.UnimplementedRelayServiceServer
	opens  chan *relayv1.RelayMessage
	frames chan *tunnelv1.DataFrame
	drains chan struct{}
}

func (f *fakeRelay) Connect(cs grpc.BidiStreamingServer[relayv1.ConnectorMessage, relayv1.RelayMessage]) error {
	if _, err := cs.Recv(); err != nil {
		return err
	}
	if err := cs.Send(&relayv1.RelayMessage{Payload: &relayv1.RelayMessage_Hello{Hello: &relayv1.RelayHello{RelayName: "hk-1"}}}); err != nil {
		return err
	}
	go func() {
		for {
			m, err := cs.Recv()
			if err != nil {
				return
			}
			if m.GetDrain() != nil {
				f.drains <- struct{}{}
			}
		}
	}()
	for {
		select {
		case m := <-f.opens:
			if err := cs.Send(m); err != nil {
				return err
			}
		case <-cs.Context().Done():
			return nil
		}
	}
}

func (f *fakeRelay) OpenData(ds grpc.BidiStreamingServer[tunnelv1.DataFrame, tunnelv1.DataFrame]) error {
	first, err := ds.Recv()
	if err != nil {
		return err
	}
	f.frames <- first
	if first.GetError() == "" {
		<-ds.Context().Done()
	}
	return nil
}

func open(id string, svc relayv1.Service) *relayv1.RelayMessage {
	return &relayv1.RelayMessage{Payload: &relayv1.RelayMessage_Open{Open: &relayv1.Open{StreamId: id, Service: svc, ClientAddr: "198.51.100.7:4242"}}}
}

// TestConnectorRefusesUnknownServicesAndExcessStreams：中继请求枚举以外的服务、或超出 max_streams 时，连接器回连只带
// error 的数据流；退出时发 Drain。
func TestConnectorRefusesUnknownServicesAndExcessStreams(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	f := &fakeRelay{opens: make(chan *relayv1.RelayMessage, 4), frames: make(chan *tunnelv1.DataFrame, 4), drains: make(chan struct{}, 4)}
	gs := grpc.NewServer(grpc.Creds(credentials.NewTLS(ConnectorTLSConfig(h.certs, h.ca.Certificate()))))
	relayv1.RegisterRelayServiceServer(gs, f)
	ln := listen(t)
	go func() { _ = gs.Serve(ln) }()
	defer gs.Stop()
	peer := h.peer()
	peer.Addr = ln.Addr().String()
	// Hub listener 没有人 Accept：第一条流停在交付阶段，占用唯一的配额。
	hubLn := NewListener("hub")
	ctx, cancel := context.WithCancel(context.Background())
	c, err := NewConnector(ConnectorConfig{
		Peers: []Peer{peer}, ConnectionsPerPeer: 1, MaxStreams: 1, CA: h.ca, Hub: hubLn, DrainGrace: 100 * time.Millisecond,
		Backoff: stream.Backoff{Initial: 50 * time.Millisecond, Max: 200 * time.Millisecond},
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	waitFor(t, func() bool { return c.Sessions() == 1 })

	next := func() *tunnelv1.DataFrame {
		select {
		case fr := <-f.frames:
			return fr
		case <-time.After(5 * time.Second):
			t.Fatal("no OpenData from the connector")
		}
		return nil
	}
	f.opens <- open("s-unknown", relayv1.Service(99))
	if fr := next(); fr.GetStreamId() != "s-unknown" || fr.GetError() != "unknown service" {
		t.Fatalf("unknown service: %v", fr)
	}
	f.opens <- open("s-cred", relayv1.Service_SERVICE_CREDENTIAL)
	if fr := next(); fr.GetStreamId() != "s-cred" || fr.GetError() == "" {
		t.Fatalf("service without a listener: %v", fr)
	}
	f.opens <- open("s-1", relayv1.Service_SERVICE_HUB)
	if fr := next(); fr.GetStreamId() != "s-1" || fr.GetError() != "" {
		t.Fatalf("first hub stream: %v", fr)
	}
	f.opens <- open("s-2", relayv1.Service_SERVICE_HUB)
	if fr := next(); fr.GetStreamId() != "s-2" || fr.GetError() != "max_streams exceeded" {
		t.Fatalf("stream over max_streams: %v", fr)
	}
	if got := testutil.ToFloat64(c.metrics.opens.WithLabelValues("hub", openMaxStreams)); got != 1 {
		t.Fatalf("max_streams metric = %v", got)
	}
	cancel()
	select {
	case <-f.drains:
	case <-time.After(5 * time.Second):
		t.Fatal("connector must drain its sessions on shutdown")
	}
}
