package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
)

const testKey = "sk-real-secret-key-123456"

type fakeResolver struct {
	mu       sync.Mutex
	upstream Upstream
	deny     bool
	calls    []string
}

func (f *fakeResolver) ResolveCredential(_ context.Context, instanceID, serial, providerID string) (Upstream, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, instanceID+"|"+serial+"|"+providerID)
	if f.deny {
		return Upstream{}, ErrCredentialDenied
	}
	return f.upstream, nil
}

type fakeRenewer struct {
	old, new string
	err      error
}

func (f *fakeRenewer) InstanceCertificateRenewed(_ context.Context, _, oldSerial, newSerial string) error {
	f.old, f.new = oldSerial, newSerial
	return f.err
}

type limitAfter struct{ n, max int }

func (l *limitAfter) Allow(string) (bool, time.Duration) {
	l.n++
	return l.n <= l.max, time.Second
}

type credEnv struct {
	ca       *pki.CA
	proxy    *CredentialProxy
	resolver *fakeResolver
	renewer  *fakeRenewer
	srv      *httptest.Server
	logs     *syncBuf
	instance string
	client   *http.Client
	cert     tls.Certificate
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// instanceCert 签发一张实例证书。
func instanceCert(t *testing.T, ca *pki.CA, instanceID string) tls.Certificate {
	t.Helper()
	key, csr, err := pki.NewKeyAndCSR(instanceID)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.SignInstance(csr, instanceID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf}
}

func newCredEnv(t *testing.T, upstream *httptest.Server, bearer bool) *credEnv {
	t.Helper()
	ca, _, _, err := pki.GenerateCA("Test CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	base, _ := url.Parse(upstream.URL + "/v1")
	e := &credEnv{
		ca:       ca,
		resolver: &fakeResolver{upstream: Upstream{TenantID: "tnt_x", BaseURL: base, Bearer: bearer, Key: testKey}},
		renewer:  &fakeRenewer{},
		logs:     &syncBuf{},
		instance: ids.New(ids.Instance),
	}
	e.proxy = &CredentialProxy{
		Resolver: e.resolver, Renewer: e.renewer, CA: ca, CertTTL: time.Hour,
		Transport: upstream.Client().Transport, Logger: slog.New(slog.NewTextHandler(e.logs, nil)),
	}
	serverCert, err := ca.IssueServer([]string{"credentials.test"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	e.srv = httptest.NewUnstartedServer(e.proxy)
	e.srv.TLS = &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{serverCert},
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.Pool(),
	}
	e.srv.StartTLS()
	t.Cleanup(e.srv.Close)
	e.cert = instanceCert(t, ca, e.instance)
	e.client = e.clientWith(e.cert)
	return e
}

func (e *credEnv) clientWith(cert tls.Certificate) *http.Client {
	pool := x509.NewCertPool()
	pool.AddCert(e.ca.Certificate())
	return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: pool, ServerName: "credentials.test", Certificates: []tls.Certificate{cert},
	}}}
}

func TestCredentialProxyRewritesAuthentication(t *testing.T) {
	type seen struct {
		path, query, auth, apiKey, xff, body string
	}
	got := make(chan seen, 1)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- seen{r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), r.Header.Get("X-Api-Key"), r.Header.Get("X-Forwarded-For"), string(b)}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()
	for _, bearer := range []bool{true, false} {
		e := newCredEnv(t, upstream, bearer)
		req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/p/mdp_1/chat/completions?stream=true", strings.NewReader(`{"prompt":"secret prompt"}`))
		req.Header.Set("Authorization", "Bearer og-ph-placeholder")
		req.Header.Set("X-Api-Key", "og-ph-placeholder")
		req.Header.Set("X-Forwarded-For", "10.0.0.1")
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d", resp.StatusCode)
		}
		s := <-got
		if s.path != "/v1/chat/completions" || s.query != "stream=true" || s.xff != "" || s.body != `{"prompt":"secret prompt"}` {
			t.Fatalf("upstream saw %+v", s)
		}
		if bearer && (s.auth != "Bearer "+testKey || s.apiKey != "") {
			t.Fatalf("bearer upstream saw auth=%q x-api-key=%q", s.auth, s.apiKey)
		}
		if !bearer && (s.apiKey != testKey || s.auth != "") {
			t.Fatalf("anthropic upstream saw auth=%q x-api-key=%q", s.auth, s.apiKey)
		}
		if call := e.resolver.calls[0]; call != e.instance+"|"+e.cert.Leaf.SerialNumber.Text(16)+"|mdp_1" {
			t.Fatalf("resolver called with %q", call)
		}
		// 日志在响应写完之后记录，稍等片刻。
		var logs string
		for range 50 {
			if logs = e.logs.String(); strings.Contains(logs, "model request") {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if strings.Contains(logs, testKey) || strings.Contains(logs, "secret prompt") || strings.Contains(logs, "og-ph-") {
			t.Fatalf("logs leak credentials or content:\n%s", logs)
		}
		if !strings.Contains(logs, "model request") || !strings.Contains(logs, "bytes_out=11") {
			t.Fatalf("logs must record the request without content:\n%s", logs)
		}
	}
}

func TestCredentialProxyRejects(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	defer upstream.Close()
	e := newCredEnv(t, upstream, true)
	status := func(c *http.Client, path string) int {
		t.Helper()
		resp, err := c.Get(e.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	// 路径越出供应商地址、缺少供应商。
	if s := status(e.client, "/p/mdp_1/../../etc"); s != http.StatusBadRequest && s != http.StatusNotFound {
		t.Fatalf("traversal: %d", s)
	}
	if s := status(e.client, "/other"); s != http.StatusNotFound {
		t.Fatalf("unknown path: %d", s)
	}
	// 节点证书（同一 CA）不是实例证书。
	key, csr, _ := pki.NewKeyAndCSR("node")
	nodeLeaf, err := e.ca.SignNode(csr, ids.New(ids.Node), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if s := status(e.clientWith(tls.Certificate{Certificate: [][]byte{nodeLeaf.Raw}, PrivateKey: key, Leaf: nodeLeaf}), "/p/mdp_1/x"); s != http.StatusForbidden {
		t.Fatalf("node certificate: %d", s)
	}
	// 没有客户端证书：握手失败。
	pool := x509.NewCertPool()
	pool.AddCert(e.ca.Certificate())
	anon := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool, ServerName: "credentials.test"}}}
	if resp, err := anon.Get(e.srv.URL + "/p/mdp_1/x"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("a request without a client certificate was accepted")
	}
	// 解析方拒绝（实例停止、供应商解绑等）。
	e.resolver.deny = true
	if s := status(e.client, "/p/mdp_1/x"); s != http.StatusForbidden {
		t.Fatalf("denied: %d", s)
	}
	// 按实例限流。
	e.resolver.deny = false
	e.proxy.Limiter = &limitAfter{max: 1}
	if s := status(e.client, "/p/mdp_1/x"); s != http.StatusTeapot {
		t.Fatalf("first request: %d", s)
	}
	if s := status(e.client, "/p/mdp_1/x"); s != http.StatusTooManyRequests {
		t.Fatalf("rate limited: %d", s)
	}
}

func TestCredentialProxyStreamsWithoutBuffering(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-release // 第二块只有在客户端收到第一块后才发送
		_, _ = io.WriteString(w, "data: second\n\n")
	}))
	defer upstream.Close()
	e := newCredEnv(t, upstream, true)
	resp, err := e.client.Get(e.srv.URL + "/p/mdp_1/messages")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	br := bufio.NewReader(resp.Body)
	done := make(chan string, 1)
	go func() {
		line, _ := br.ReadString('\n')
		done <- line
	}()
	select {
	case line := <-done:
		if line != "data: first\n" {
			t.Fatalf("first chunk %q", line)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("the first event was buffered")
	}
	close(release)
	rest, _ := io.ReadAll(br)
	if !strings.Contains(string(rest), "data: second") {
		t.Fatalf("rest %q", rest)
	}
}

func TestCredentialProxyUpgradesWebSocket(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "websocket" || r.Header.Get("Authorization") != "Bearer "+testKey {
			http.Error(w, "bad upgrade", http.StatusBadRequest)
			return
		}
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		_ = rw.Flush()
		line, _ := rw.ReadString('\n')
		_, _ = rw.WriteString("echo:" + line)
		_ = rw.Flush()
	}))
	defer upstream.Close()
	e := newCredEnv(t, upstream, true)
	conn, err := tls.Dial("tcp", e.srv.Listener.Addr().String(), e.client.Transport.(*http.Transport).TLSClientConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(conn, "GET /p/mdp_1/responses HTTP/1.1\r\nHost: credentials.test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nAuthorization: Bearer og-ph-x\r\n\r\n")
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v %v", resp, err)
	}
	_, _ = io.WriteString(conn, "hello\n")
	line, _ := br.ReadString('\n')
	if line != "echo:hello\n" {
		t.Fatalf("websocket frame %q", line)
	}
}

func TestCredentialProxyRenewsInstanceCertificates(t *testing.T) {
	upstream := httptest.NewTLSServer(http.NotFoundHandler())
	defer upstream.Close()
	e := newCredEnv(t, upstream, true)
	_, csr, _ := pki.NewKeyAndCSR(e.instance)
	resp, err := e.client.Post(e.srv.URL+"/v1/certificate", "application/pkcs10", bytes.NewReader(csr))
	if err != nil {
		t.Fatal(err)
	}
	der, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	leaf, err := x509.ParseCertificate(der)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("renewal: %d %v", resp.StatusCode, err)
	}
	if id, _ := pki.InstanceIDFromCertificate(leaf); id != e.instance || e.renewer.old != e.cert.Leaf.SerialNumber.Text(16) || e.renewer.new != leaf.SerialNumber.Text(16) {
		t.Fatalf("renewed certificate for %s, renewer old=%s new=%s", id, e.renewer.old, e.renewer.new)
	}
	e.renewer.err = errors.New("replaced")
	resp, err = e.client.Post(e.srv.URL+"/v1/certificate", "application/pkcs10", bytes.NewReader(csr))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("renewal of a replaced certificate: %d", resp.StatusCode)
	}
}
