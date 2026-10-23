package relay

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/tunnel/stream"
	relayv1 "github.com/opengent7/opengent/server/proto/gen/relay/v1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// secretMarker 出现在沙箱与平台之间的应用数据中；中继看到的字节里不能出现它。
const secretMarker = "ogi_SECRET-bootstrap-token-and-prompt"

// tap 记录一条连接两个方向上的原始字节。
type tap struct {
	mu        sync.Mutex
	read, wrt bytes.Buffer
}

func (t *tap) snapshot() ([]byte, []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return bytes.Clone(t.read.Bytes()), bytes.Clone(t.wrt.Bytes())
}

type tappedConn struct {
	net.Conn
	t *tap
}

func (c *tappedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.t.mu.Lock()
	c.t.read.Write(p[:n])
	c.t.mu.Unlock()
	return n, err
}

func (c *tappedConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.t.mu.Lock()
	c.t.wrt.Write(p[:n])
	c.t.mu.Unlock()
	return n, err
}

// tapListener 记录经它接受的每条连接的原始字节。
type tapListener struct {
	net.Listener
	mu   sync.Mutex
	taps []*tap
}

func (l *tapListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	t := &tap{}
	l.mu.Lock()
	l.taps = append(l.taps, t)
	l.mu.Unlock()
	return &tappedConn{Conn: c, t: t}, nil
}

func (l *tapListener) all() []*tap {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]*tap(nil), l.taps...)
}

type harness struct {
	t      *testing.T
	ca     *pki.CA
	relay  *Server
	certs  *CertStore
	conn   string // 连接器端口
	ports  map[relayv1.Service]string
	taps   map[relayv1.Service]*tapListener // 中继面向沙箱的一侧
	ups    map[relayv1.Service]*upstream    // 平台侧假服务
	ctx    context.Context
	cancel context.CancelFunc
}

// upstream 是平台侧假服务：以平台 CA 签发、带 server_name 的证书终止 TLS，回显带服务名前缀的数据；
// 记录 TLS 之下的原始字节（与中继看到的比对）与解密后的明文。
type upstream struct {
	addr      string
	raw       *tapListener
	mu        sync.Mutex
	plaintext bytes.Buffer
	accepted  int
}

func (u *upstream) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.accepted
}

type harnessOpts struct {
	limits  Limits
	certTTL time.Duration
	allow   []netip.Prefix
}

func defaultLimits() Limits {
	return Limits{
		HelloTimeout: 2 * time.Second, MaxHelloBytes: 16 * 1024, PerIPRate: 1000, PerIPBurst: 1000,
		PerIPConcurrent: 100, MaxConcurrent: 1000, OpenTimeout: 2 * time.Second, DefaultMaxStreams: 100,
	}
}

func newHarness(t *testing.T, opts harnessOpts) *harness {
	t.Helper()
	if opts.limits.HelloTimeout == 0 {
		opts.limits = defaultLimits()
	}
	if opts.certTTL == 0 {
		opts.certTTL = 90 * 24 * time.Hour
	}
	ca, caPEM, _, err := pki.GenerateCA("OpenGent Test CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	caFile := filepath.Join(dir, "platform-ca.pem")
	writeFile(t, caFile, caPEM)
	// 中继侧：init 生成私钥与 CSR，控制面签发证书。
	key, keyPEM, err := pki.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := pki.NewCSR(key, "relay")
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.SignRelay(csr, "hk-1", opts.certTTL)
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile := filepath.Join(dir, "relay.pem"), filepath.Join(dir, "relay-key.pem")
	writeFile(t, keyFile, keyPEM)
	writeFile(t, certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}))

	loadedCA, err := LoadPlatformCA(caFile, strings.ToUpper(certFingerprint(ca.Certificate())))
	if err != nil {
		t.Fatal(err)
	}
	certs, err := LoadCertStore(certFile, keyFile, loadedCA, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &harness{
		t: t, ca: ca, certs: certs, ctx: ctx, cancel: cancel,
		ports: map[relayv1.Service]string{}, taps: map[relayv1.Service]*tapListener{}, ups: map[relayv1.Service]*upstream{},
	}
	h.relay = NewServer(Config{
		ServerName: testServerName, Certs: certs, Limits: opts.limits, AllowCIDRs: opts.allow,
		Logger: slog.New(slog.DiscardHandler), Version: "test",
	})
	var wg sync.WaitGroup
	for _, svc := range publicServices {
		ln := listen(t)
		tl := &tapListener{Listener: ln}
		h.ports[svc], h.taps[svc] = ln.Addr().String(), tl
		wg.Go(func() { _ = h.relay.Serve(ctx, svc, tl) })
		h.ups[svc] = h.startUpstream(svc)
	}
	cln := listen(t)
	h.conn = cln.Addr().String()
	gs := grpc.NewServer(h.relay.GRPCServerOptions()...)
	h.relay.Register(gs)
	wg.Go(func() { _ = gs.Serve(cln) })
	t.Cleanup(func() {
		cancel()
		gs.Stop()
		wg.Wait()
	})
	return h
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

func (h *harness) startUpstream(svc relayv1.Service) *upstream {
	t := h.t
	serverCert, err := h.ca.IssueServer([]string{testServerName}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{serverCert}, NextProtos: []string{"h2", "http/1.1"}}
	if svc != relayv1.Service_SERVICE_ENROLL {
		// Hub 与代换端点要求实例证书（mTLS 照样端到端）。
		cfg.ClientAuth, cfg.ClientCAs = tls.RequireAndVerifyClientCert, h.ca.Pool()
	}
	ln := listen(t)
	u := &upstream{addr: ln.Addr().String(), raw: &tapListener{Listener: ln}}
	go func() {
		for {
			c, err := u.raw.Accept()
			if err != nil {
				return
			}
			u.mu.Lock()
			u.accepted++
			u.mu.Unlock()
			go func() {
				defer func() { _ = c.Close() }()
				tc := tls.Server(c, cfg)
				if tc.HandshakeContext(h.ctx) != nil {
					return
				}
				buf := make([]byte, 64*1024)
				for {
					n, err := tc.Read(buf)
					if n > 0 {
						u.mu.Lock()
						u.plaintext.Write(buf[:n])
						u.mu.Unlock()
						if _, werr := fmt.Fprintf(tc, "%s:%s", serviceLabel(svc), buf[:n]); werr != nil {
							return
						}
					}
					if err != nil {
						return
					}
				}
			}()
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return u
}

// connector 是平台侧假连接器（PR2 的 Gateway 连接器的最小替身）：以 relay-connector 证书连接中继，固定中继名称与
// SPKI，收到 Open 后回连 OpenData 并接到对应的假上游。
type connector struct {
	h       *harness
	conn    *grpc.ClientConn
	client  relayv1.RelayServiceClient
	ctrl    grpc.BidiStreamingClient[relayv1.ConnectorMessage, relayv1.RelayMessage]
	hello   *relayv1.RelayHello
	mu      sync.Mutex
	opens   []*relayv1.Open
	ignore  bool   // 收到 Open 后不回连（模拟 open_timeout）
	reject  string // 非空时以 error 帧拒绝
	renewed chan *x509.Certificate
}

func (h *harness) connectorTLS(cert tls.Certificate) *tls.Config {
	pin := pki.SPKIFingerprint(h.certs.Leaf())
	var certs []tls.Certificate
	if len(cert.Certificate) > 0 {
		certs = []tls.Certificate{cert}
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: certs,
		// 中继证书没有 DNS SAN：链、名称与 SPKI 在 VerifyConnection 中校验（PR2 连接器的做法）。
		InsecureSkipVerify: true, //nolint:gosec // 见 VerifyConnection
		VerifyConnection: func(cs tls.ConnectionState) error {
			leaf := cs.PeerCertificates[0]
			if _, err := leaf.Verify(x509.VerifyOptions{Roots: h.ca.Pool(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
				return err
			}
			if name, err := pki.RelayNameFromCertificate(leaf); err != nil || name != "hk-1" {
				return errors.New("relay name mismatch")
			}
			if pki.SPKIFingerprint(leaf) != pin {
				return errors.New("relay SPKI mismatch")
			}
			return nil
		},
	}
}

func (h *harness) dialConnector(cert tls.Certificate) (*grpc.ClientConn, relayv1.RelayServiceClient) {
	h.t.Helper()
	cc, err := grpc.NewClient(h.conn, grpc.WithTransportCredentials(credentials.NewTLS(h.connectorTLS(cert))))
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = cc.Close() })
	return cc, relayv1.NewRelayServiceClient(cc)
}

func (h *harness) connectorCert() tls.Certificate {
	c, err := h.ca.IssuePlatformClient(pki.RelayConnectorName, time.Hour)
	if err != nil {
		h.t.Fatal(err)
	}
	return c
}

func (h *harness) startConnector(replica string, configure func(*connector)) *connector {
	h.t.Helper()
	cc, client := h.dialConnector(h.connectorCert())
	c := &connector{h: h, conn: cc, client: client, renewed: make(chan *x509.Certificate, 1)}
	if configure != nil {
		configure(c)
	}
	ctrl, err := client.Connect(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := ctrl.Send(&relayv1.ConnectorMessage{Payload: &relayv1.ConnectorMessage_Hello{Hello: &relayv1.ConnectorHello{MaxStreams: 10, Replica: replica}}}); err != nil {
		h.t.Fatal(err)
	}
	first, err := ctrl.Recv()
	if err != nil {
		h.t.Fatal(err)
	}
	c.ctrl, c.hello = ctrl, first.GetHello()
	if c.hello.GetRelayName() != "hk-1" {
		h.t.Fatalf("relay hello: %v", first)
	}
	go c.loop()
	waitFor(h.t, func() bool { return h.relay.sessionCount() >= 1 })
	return c
}

func (c *connector) loop() {
	for {
		m, err := c.ctrl.Recv()
		if err != nil {
			return
		}
		switch p := m.GetPayload().(type) {
		case *relayv1.RelayMessage_Open:
			c.mu.Lock()
			c.opens = append(c.opens, p.Open)
			ignore, reject := c.ignore, c.reject
			c.mu.Unlock()
			if !ignore {
				go c.serve(p.Open, reject)
			}
		case *relayv1.RelayMessage_RenewRequest:
			cert, err := c.h.ca.SignRelay(p.RenewRequest.GetCsrDer(), "hk-1", 90*24*time.Hour)
			resp := &relayv1.RenewResponse{}
			if err != nil {
				resp.Error = err.Error()
			} else {
				resp.CertificateDer = cert.Raw
			}
			_ = c.ctrl.Send(&relayv1.ConnectorMessage{Payload: &relayv1.ConnectorMessage_RenewResponse{RenewResponse: resp}})
			if cert != nil {
				c.renewed <- cert
			}
		}
	}
}

func (c *connector) serve(open *relayv1.Open, reject string) {
	ctx, cancel := context.WithCancel(c.h.ctx)
	ds, err := c.client.OpenData(ctx)
	if err != nil {
		cancel()
		return
	}
	first := &tunnelv1.DataFrame{StreamId: open.GetStreamId(), Error: reject}
	up, dialErr := net.Dial("tcp", c.h.ups[open.GetService()].addr)
	if dialErr != nil && first.Error == "" {
		first.Error = "dial upstream failed"
	}
	if err := ds.Send(first); err != nil || first.Error != "" {
		_ = ds.CloseSend()
		cancel()
		if up != nil {
			_ = up.Close()
		}
		return
	}
	stream.Pipe(stream.NewConn(open.GetStreamId(), ds, cancel, func() { _ = ds.CloseSend() }), up)
}

func (c *connector) openCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.opens)
}

func (s *Server) sessionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// sandboxTLS 是沙箱侧 TLS：与实例一样按平台 CA 与 server_name 校验服务端证书（中继若终止 TLS，这里必然失败）。
func (h *harness) sandboxTLS(serverName string, svc relayv1.Service) *tls.Config {
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: h.ca.Pool(), ServerName: serverName, NextProtos: []string{"h2"}}
	if svc == relayv1.Service_SERVICE_CREDENTIAL {
		cfg.NextProtos = []string{"http/1.1"}
	}
	if svc != relayv1.Service_SERVICE_ENROLL {
		key, _, err := pki.NewKey()
		if err != nil {
			h.t.Fatal(err)
		}
		csr, err := pki.NewCSR(key, "x")
		if err != nil {
			h.t.Fatal(err)
		}
		id := ids.New(ids.Instance)
		leaf, err := h.ca.SignInstance(csr, id, time.Hour)
		if err != nil {
			h.t.Fatal(err)
		}
		cfg.Certificates = []tls.Certificate{{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf}}
	}
	return cfg
}

func (h *harness) dialSandbox(svc relayv1.Service, serverName string) (*tls.Conn, error) {
	raw, err := net.DialTimeout("tcp", h.ports[svc], time.Second)
	if err != nil {
		return nil, err
	}
	tc := tls.Client(raw, h.sandboxTLS(serverName, svc))
	_ = tc.SetDeadline(time.Now().Add(5 * time.Second))
	if err := tc.Handshake(); err != nil {
		_ = raw.Close()
		return nil, err
	}
	_ = tc.SetDeadline(time.Time{})
	return tc, nil
}

func (h *harness) result(svc relayv1.Service, result string) float64 {
	return testutil.ToFloat64(h.relay.metrics.conns.WithLabelValues(serviceLabel(svc), result))
}

func (h *harness) waitResult(svc relayv1.Service, result string, n float64) {
	h.t.Helper()
	waitFor(h.t, func() bool { return h.result(svc, result) >= n })
}

// waitIdle 等该服务没有正在转发的连接。active 在 forward 开始时加一、在 stream.Pipe 两个方向都退出后才减一，
// 所以归零即表示连接已完全关闭、字节指标已定型。
func (h *harness) waitIdle(svc relayv1.Service) {
	h.t.Helper()
	waitFor(h.t, func() bool {
		return testutil.ToFloat64(h.relay.metrics.active.WithLabelValues(serviceLabel(svc))) == 0
	})
}

// expectClosed 断言中继关闭了连接（读到 EOF 或连接错误，且没有收到任何字节）。
func expectClosed(t *testing.T, c net.Conn) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	b, err := io.ReadAll(c)
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatal("relay must close the connection")
	}
	if len(b) != 0 {
		t.Fatalf("relay must not send anything on a rejected connection, got %d bytes", len(b))
	}
}

func TestRelayPassthroughEndToEnd(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.startConnector("gw-0", nil)

	for _, svc := range publicServices {
		t.Run(serviceLabel(svc), func(t *testing.T) {
			tc, err := h.dialSandbox(svc, testServerName)
			if err != nil {
				t.Fatalf("TLS handshake through the relay must succeed with the platform's own certificate: %v", err)
			}
			// 校验通过的证书来自平台上游（带 server_name），不是中继证书。
			if leaf := tc.ConnectionState().PeerCertificates[0]; len(leaf.DNSNames) == 0 || leaf.DNSNames[0] != testServerName {
				t.Fatalf("peer certificate must be the platform's: %v", leaf.DNSNames)
			}
			payload := secretMarker + "-" + serviceLabel(svc)
			if _, err := io.WriteString(tc, payload); err != nil {
				t.Fatal(err)
			}
			want := serviceLabel(svc) + ":" + payload
			got := make([]byte, len(want))
			_ = tc.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, err := io.ReadFull(tc, got); err != nil || string(got) != want {
				t.Fatalf("echo through %s: %q %v", serviceLabel(svc), got, err)
			}
			_ = tc.Close()

			// 按端口路由：只有对应服务的上游收到连接。
			if h.ups[svc].count() != 1 {
				t.Fatalf("upstream %s connections: %d", serviceLabel(svc), h.ups[svc].count())
			}
			h.waitResult(svc, resultForwarded, 1)
			// Close 会异步发出 close_notify（TLS 1.3 下 24 字节），中继随后才读到并转发。等中继的转发结束
			// （两个复制方向都已退出，字节指标不再变化），之后的比对才是最终值，不会与 close_notify 赛跑。
			h.waitIdle(svc)
		})
	}

	// 中继两侧的字节完全一致（TLS 记录原样转发），且中继看到的字节中没有明文。
	for _, svc := range publicServices {
		relaySide := h.taps[svc].all()
		upSide := h.ups[svc].raw.all()
		if len(relaySide) != 1 || len(upSide) != 1 {
			t.Fatalf("%s: taps %d / %d", serviceLabel(svc), len(relaySide), len(upSide))
		}
		waitFor(t, func() bool {
			fromSandbox, toSandbox := relaySide[0].snapshot()
			upRead, upWritten := upSide[0].snapshot()
			return bytes.Equal(fromSandbox, upRead) && bytes.Equal(toSandbox, upWritten)
		})
		fromSandbox, toSandbox := relaySide[0].snapshot()
		for _, b := range [][]byte{fromSandbox, toSandbox} {
			if bytes.Contains(b, []byte(secretMarker)) || bytes.Contains(b, []byte("ogi_")) {
				t.Fatalf("%s: relay saw plaintext", serviceLabel(svc))
			}
		}
		h.ups[svc].mu.Lock()
		sawPlain := strings.Contains(h.ups[svc].plaintext.String(), secretMarker)
		h.ups[svc].mu.Unlock()
		if !sawPlain {
			t.Fatalf("%s: the platform upstream must see the plaintext", serviceLabel(svc))
		}
		if up := testutil.ToFloat64(h.relay.metrics.bytes.WithLabelValues(serviceLabel(svc), "upstream")); up != float64(len(fromSandbox)) {
			t.Fatalf("%s: upstream bytes metric %v, want %d", serviceLabel(svc), up, len(fromSandbox))
		}
		if down := testutil.ToFloat64(h.relay.metrics.bytes.WithLabelValues(serviceLabel(svc), "downstream")); down != float64(len(toSandbox)) {
			t.Fatalf("%s: downstream bytes metric %v, want %d", serviceLabel(svc), down, len(toSandbox))
		}
	}

	// 指标与健康检查。
	rec := httpGet(t, h.relay.HTTPHandler(), "/healthz")
	if rec != http.StatusOK {
		t.Fatalf("healthz with a connector session: %d", rec)
	}
	if v := testutil.ToFloat64(h.relay.metrics.sessions.WithLabelValues("gw-0")); v != 1 {
		t.Fatalf("connector_sessions: %v", v)
	}
	if v := testutil.ToFloat64(h.relay.metrics.certExpiry); v < 80*24*3600 {
		t.Fatalf("cert_expiry_seconds: %v", v)
	}
}

func httpGet(t *testing.T, h http.Handler, path string) int {
	t.Helper()
	srv := &http.Server{Handler: h, ReadHeaderTimeout: time.Second}
	ln := listen(t)
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+ln.Addr().String()+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestRelayRejectsBadHellos(t *testing.T) {
	h := newHarness(t, harnessOpts{limits: func() Limits { l := defaultLimits(); l.HelloTimeout = 300 * time.Millisecond; return l }()})
	c := h.startConnector("gw-0", nil)
	hub := relayv1.Service_SERVICE_HUB

	// SNI 不符：握手失败，没有占用连接器的流。
	if _, err := h.dialSandbox(hub, "evil.example.com"); err == nil {
		t.Fatal("SNI mismatch must be rejected")
	}
	h.waitResult(hub, resultSNIMismatch, 1)

	// Hub 端口缺 h2。
	raw, err := net.Dial("tcp", h.ports[hub])
	if err != nil {
		t.Fatal(err)
	}
	cfg := h.sandboxTLS(testServerName, hub)
	cfg.NextProtos = []string{"http/1.1"}
	if err := tls.Client(raw, cfg).Handshake(); err == nil {
		t.Fatal("hub without h2 must be rejected")
	}
	h.waitResult(hub, resultBadHello, 1)

	// 非 TLS。
	plain, err := net.Dial("tcp", h.ports[relayv1.Service_SERVICE_ENROLL])
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(plain, "GET / HTTP/1.1\r\nHost: "+testServerName+"\r\n\r\n")
	expectClosed(t, plain)
	h.waitResult(relayv1.Service_SERVICE_ENROLL, resultBadHello, 1)

	// 只连不发：hello_timeout 后关闭。
	idle, err := net.Dial("tcp", h.ports[relayv1.Service_SERVICE_CREDENTIAL])
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	expectClosed(t, idle)
	if time.Since(start) > 2*time.Second {
		t.Fatal("hello_timeout must close silent connections")
	}
	h.waitResult(relayv1.Service_SERVICE_CREDENTIAL, resultBadHello, 1)

	if c.openCount() != 0 {
		t.Fatalf("rejected connections must not reach the connector: %d opens", c.openCount())
	}
	for _, svc := range publicServices {
		if h.ups[svc].count() != 0 {
			t.Fatalf("rejected connections must not reach the platform")
		}
	}
}

func TestRelayConnectorAuthentication(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	other, _, _, err := pki.GenerateCA("Other CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	gateway, _ := h.ca.IssuePlatformClient("gateway", time.Hour)
	foreign, _ := other.IssuePlatformClient(pki.RelayConnectorName, time.Hour)
	instKey, _, _ := pki.NewKey()
	instCSR, _ := pki.NewCSR(instKey, "x")
	instLeaf, _ := h.ca.SignInstance(instCSR, ids.New(ids.Instance), time.Hour)
	instance := tls.Certificate{Certificate: [][]byte{instLeaf.Raw}, PrivateKey: instKey, Leaf: instLeaf}
	relayCert, _ := h.certs.GetCertificate(nil)

	for name, cert := range map[string]tls.Certificate{
		"other_platform_component": gateway,
		"foreign_ca":               foreign,
		"instance":                 instance,
		"relay_cert_as_client":     *relayCert,
		"no_certificate":           {},
	} {
		t.Run(name, func(t *testing.T) {
			_, client := h.dialConnector(cert)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cs, err := client.Connect(ctx)
			if err == nil {
				err = cs.Send(&relayv1.ConnectorMessage{Payload: &relayv1.ConnectorMessage_Hello{Hello: &relayv1.ConnectorHello{}}})
				if err == nil {
					_, err = cs.Recv()
				}
			}
			if err == nil {
				t.Fatal("connector authentication must fail")
			}
			ds, err := client.OpenData(ctx)
			if err == nil {
				_ = ds.Send(&tunnelv1.DataFrame{StreamId: "x"})
				_, err = ds.Recv()
			}
			if err == nil {
				t.Fatal("OpenData must fail without a connector certificate")
			}
		})
	}
	if h.relay.sessionCount() != 0 {
		t.Fatal("no session may be registered")
	}
	if code := httpGet(t, h.relay.HTTPHandler(), "/healthz"); code != http.StatusServiceUnavailable {
		t.Fatalf("healthz without a connector: %d", code)
	}

	// 连接器侧固定 SPKI：同一 CA 签发、同名但换了私钥的中继证书被连接器拒绝（PR2 行为的替身校验）。
	key, _, _ := pki.NewKey()
	csr, _ := pki.NewCSR(key, "relay")
	impostor, _ := h.ca.SignRelay(csr, "hk-1", time.Hour)
	cs := tls.ConnectionState{PeerCertificates: []*x509.Certificate{impostor}}
	if err := h.connectorTLS(h.connectorCert()).VerifyConnection(cs); err == nil {
		t.Fatal("a relay certificate with another key must fail the SPKI pin")
	}
}

func TestRelayUnknownStreamAndNoConnector(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	// 没有连接器会话：立即关闭，不排队。
	raw, err := net.Dial("tcp", h.ports[relayv1.Service_SERVICE_ENROLL])
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = tls.Client(raw, h.sandboxTLS(testServerName, relayv1.Service_SERVICE_ENROLL)).Handshake() }()
	h.waitResult(relayv1.Service_SERVICE_ENROLL, resultNoConnector, 1)
	_ = raw.Close()

	// 连接器不能领取不存在的流。
	_, client := h.dialConnector(h.connectorCert())
	ds, err := client.OpenData(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = ds.Send(&tunnelv1.DataFrame{StreamId: "deadbeef"})
	if _, err := ds.Recv(); err == nil || !strings.Contains(err.Error(), "unknown stream") {
		t.Fatalf("unknown stream: %v", err)
	}
}

func TestRelayOpenTimeoutAndConnectorRejection(t *testing.T) {
	l := defaultLimits()
	l.OpenTimeout = 300 * time.Millisecond
	h := newHarness(t, harnessOpts{limits: l})
	c := h.startConnector("gw-0", func(c *connector) { c.ignore = true })
	if _, err := h.dialSandbox(relayv1.Service_SERVICE_HUB, testServerName); err == nil {
		t.Fatal("handshake must fail when the connector never answers")
	}
	h.waitResult(relayv1.Service_SERVICE_HUB, resultOpenTimeout, 1)
	waitFor(t, func() bool { return c.openCount() == 1 && h.relay.activeStreams() == 0 })

	c.mu.Lock()
	c.ignore, c.reject = false, "upstream unavailable"
	c.mu.Unlock()
	if _, err := h.dialSandbox(relayv1.Service_SERVICE_HUB, testServerName); err == nil {
		t.Fatal("handshake must fail when the connector rejects the stream")
	}
	h.waitResult(relayv1.Service_SERVICE_HUB, resultRejectedByConnector, 1)
	waitFor(t, func() bool { return h.relay.activeStreams() == 0 })
}

func (s *Server) activeStreams() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for sess := range s.sessions {
		n += sess.active
	}
	return n
}

func TestRelaySessionSelectionAndDrain(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	a := h.startConnector("gw-a", nil)
	b := h.startConnector("gw-b", nil)
	waitFor(t, func() bool { return h.relay.sessionCount() == 2 })

	// 两条长连接分别落到两条会话上（活跃流最少优先）。
	var conns []net.Conn
	for range 2 {
		tc, err := h.dialSandbox(relayv1.Service_SERVICE_HUB, testServerName)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, tc)
	}
	if a.openCount() != 1 || b.openCount() != 1 {
		t.Fatalf("least-loaded selection: a=%d b=%d", a.openCount(), b.openCount())
	}

	// a 排空后，新连接只给 b；已有连接不受影响。
	if err := a.ctrl.Send(&relayv1.ConnectorMessage{Payload: &relayv1.ConnectorMessage_Drain{Drain: &relayv1.Drain{}}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		h.relay.mu.Lock()
		defer h.relay.mu.Unlock()
		for s := range h.relay.sessions {
			if s.replica == "gw-a" {
				return s.draining
			}
		}
		return false
	})
	for range 2 {
		tc, err := h.dialSandbox(relayv1.Service_SERVICE_HUB, testServerName)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, tc)
	}
	if a.openCount() != 1 || b.openCount() != 3 {
		t.Fatalf("after drain: a=%d b=%d", a.openCount(), b.openCount())
	}
	if _, err := io.WriteString(conns[0], "still alive"); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len("hub:still alive"))
	_ = conns[0].SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(conns[0], buf); err != nil {
		t.Fatalf("existing connection on a draining session must keep working: %v", err)
	}
	for _, c := range conns {
		_ = c.Close()
	}
	waitFor(t, func() bool { return h.relay.activeStreams() == 0 })

	// 达到 max_streams 的会话不再分配。
	h.relay.mu.Lock()
	for s := range h.relay.sessions {
		s.active = s.maxStreams
	}
	h.relay.mu.Unlock()
	raw, err := net.Dial("tcp", h.ports[relayv1.Service_SERVICE_HUB])
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = tls.Client(raw, h.sandboxTLS(testServerName, relayv1.Service_SERVICE_HUB)).Handshake() }()
	h.waitResult(relayv1.Service_SERVICE_HUB, resultNoConnector, 1)
	_ = raw.Close()
	h.relay.mu.Lock()
	for s := range h.relay.sessions {
		s.active = 0
	}
	h.relay.mu.Unlock()
}

func TestRelayLimits(t *testing.T) {
	l := defaultLimits()
	l.PerIPConcurrent = 1
	l.IdleTimeout = 400 * time.Millisecond
	h := newHarness(t, harnessOpts{limits: l})
	h.startConnector("gw-0", nil)

	first, err := h.dialSandbox(relayv1.Service_SERVICE_HUB, testServerName)
	if err != nil {
		t.Fatal(err)
	}
	// 同一来源的第二条并发连接被拒绝。
	second, err := net.Dial("tcp", h.ports[relayv1.Service_SERVICE_CREDENTIAL])
	if err != nil {
		t.Fatal(err)
	}
	expectClosed(t, second)
	h.waitResult(relayv1.Service_SERVICE_CREDENTIAL, resultRateLimited, 1)

	// 空闲超时关闭已转发的连接，名额随之释放。
	_ = first.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := first.Read(make([]byte, 1)); err == nil {
		t.Fatal("idle connection must be closed")
	}
	waitFor(t, func() bool {
		return testutil.ToFloat64(h.relay.metrics.active.WithLabelValues("hub")) == 0
	})
	third, err := h.dialSandbox(relayv1.Service_SERVICE_ENROLL, testServerName)
	if err != nil {
		t.Fatalf("after the idle close the source may connect again: %v", err)
	}
	_ = third.Close()
}

func TestRelayAllowCIDRs(t *testing.T) {
	h := newHarness(t, harnessOpts{allow: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}})
	h.startConnector("gw-0", nil)
	c, err := net.Dial("tcp", h.ports[relayv1.Service_SERVICE_ENROLL])
	if err != nil {
		t.Fatal(err)
	}
	expectClosed(t, c)
	h.waitResult(relayv1.Service_SERVICE_ENROLL, resultCIDRDenied, 1)
}

func TestRelayCertificateRenewal(t *testing.T) {
	// 签发时 NotBefore 回拨 5 分钟：有效期 2 分钟的证书剩余不到总有效期（7 分钟）的三分之一，新会话建立时即续期。
	h := newHarness(t, harnessOpts{certTTL: 2 * time.Minute})
	before := h.certs.Leaf()
	if !h.certs.NeedsRenewal(time.Now()) {
		t.Fatal("fixture certificate must be due for renewal")
	}
	c := h.startConnector("gw-0", nil)
	var renewed *x509.Certificate
	select {
	case renewed = <-c.renewed:
	case <-time.After(5 * time.Second):
		t.Fatal("relay must request renewal on a new session")
	}
	waitFor(t, func() bool { return h.certs.Leaf().SerialNumber.Cmp(renewed.SerialNumber) == 0 })
	after := h.certs.Leaf()
	if pki.SPKIFingerprint(after) != pki.SPKIFingerprint(before) || !after.NotAfter.After(before.NotAfter) {
		t.Fatal("renewal must keep the key and extend validity")
	}
	data, err := os.ReadFile(h.certs.certFile)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := pem.Decode(data)
	if b == nil || !bytes.Equal(b.Bytes, renewed.Raw) {
		t.Fatal("renewed certificate must be saved to cert_file")
	}

	// 拒绝换了私钥或换了名称的证书。
	key, _, _ := pki.NewKey()
	csr, _ := pki.NewCSR(key, "x")
	otherKey, _ := h.ca.SignRelay(csr, "hk-1", 100*24*time.Hour)
	if err := h.certs.Install(otherKey.Raw, time.Now()); err == nil {
		t.Fatal("a certificate for another key must be rejected")
	}
	csrSame, _ := h.certs.CSR()
	otherName, _ := h.ca.SignRelay(csrSame, "hk-2", 100*24*time.Hour)
	if err := h.certs.Install(otherName.Raw, time.Now()); err == nil {
		t.Fatal("a certificate for another relay name must be rejected")
	}
}

func TestLoadPlatformCARejectsWrongFingerprint(t *testing.T) {
	_, caPEM, _, err := pki.GenerateCA("x", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "ca.pem")
	writeFile(t, f, caPEM)
	if _, err := LoadPlatformCA(f, strings.Repeat("ab", 32)); err == nil {
		t.Fatal("fingerprint mismatch must be rejected")
	}
}
