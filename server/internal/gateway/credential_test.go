package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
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
	mu           sync.Mutex
	upstream     Upstream
	deny         bool
	denyProvider string
	calls        []string
}

func (f *fakeResolver) ResolveCredential(_ context.Context, instanceID, serial, providerID string) (Upstream, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, instanceID+"|"+serial+"|"+providerID)
	if f.deny {
		// 与 service 实现一致：拒绝时仍带归属（没有 Key 与地址）。
		return Upstream{
			TenantID: f.upstream.TenantID, ProjectID: f.upstream.ProjectID, UserID: f.upstream.UserID,
			TargetScope: f.upstream.TargetScope, ProviderID: f.denyProvider,
		}, ErrCredentialDenied
	}
	return f.upstream, nil
}

// ResolveCaller 与 service 实现一致：只有归属，没有供应商、地址与 Key。
func (f *fakeResolver) ResolveCaller(_ context.Context, instanceID, serial string) (Upstream, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, instanceID+"|"+serial+"|")
	meta := Upstream{TenantID: f.upstream.TenantID, ProjectID: f.upstream.ProjectID, UserID: f.upstream.UserID, TargetScope: f.upstream.TargetScope}
	if f.deny {
		return meta, ErrCredentialDenied
	}
	return meta, nil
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
		ca: ca,
		resolver: &fakeResolver{upstream: Upstream{
			TenantID: "tnt_x", ProjectID: "prj_x", UserID: "usr_x", TargetScope: "platform", ProviderID: "mdp_1",
			BaseURL: base, Bearer: bearer, Key: testKey,
		}},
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
	// 公网中继证书（D-080）没有 ClientAuth：握手失败。
	rkey, _, _ := pki.NewKey()
	rcsr, _ := pki.NewCSR(rkey, "relay")
	relayLeaf, err := e.ca.SignRelay(rcsr, "hk-1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := e.clientWith(tls.Certificate{Certificate: [][]byte{relayLeaf.Raw}, PrivateKey: rkey, Leaf: relayLeaf}).Get(e.srv.URL + "/p/mdp_1/x"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("a relay certificate was accepted by the credential endpoint")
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

type fakeUsageSink struct {
	events chan ModelRequestEvent
	err    error
}

func (f *fakeUsageSink) RecordModelRequest(ctx context.Context, e ModelRequestEvent) error {
	if ctx.Err() != nil {
		return ctx.Err() // 记账的 ctx 必须脱离请求取消
	}
	f.events <- e
	return f.err
}

// TestCredentialProxyRecordsModelRequests 覆盖模型请求账本（M6 L 阶段 0）：每个请求在响应结束后记一条只有元数据的事件，
// 被拒绝的请求也记；事件中没有正文与请求头的值；写入失败不影响响应。
func TestCredentialProxyRecordsModelRequests(t *testing.T) {
	const prompt, answer, headerValue = "secret prompt", "secret answer", "custom-header-value"
	type want struct {
		code                 int32
		status, errorClass   string
		provider, path       string
		bytesIn, minBytesOut int64
		aborted              bool
		// protocol 是推断的客户端协议；firstByte 表示写出了上游响应（事件带首字节耗时）。
		protocol  string
		firstByte bool
	}
	cases := []struct {
		name     string
		upstream func(w http.ResponseWriter, r *http.Request)
		closed   bool // 上游不可达
		deny     bool
		denyProv string
		abort    bool // 客户端读到第一块后断开
		sinkErr  error
		path     string
		want     want
	}{
		{
			name:     "success",
			upstream: func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, answer) },
			path:     "/p/mdp_1/v1/messages",
			want:     want{code: 200, status: "succeeded", errorClass: "none", provider: "mdp_1", path: "messages", bytesIn: int64(len(prompt)), minBytesOut: int64(len(answer)), protocol: "anthropic", firstByte: true},
		},
		{
			name:     "upstream 5xx",
			upstream: func(w http.ResponseWriter, _ *http.Request) { http.Error(w, answer, http.StatusServiceUnavailable) },
			path:     "/p/mdp_1/chat/completions",
			want:     want{code: 503, status: "failed", errorClass: "upstream_http", provider: "mdp_1", path: "chat_completions", bytesIn: int64(len(prompt)), minBytesOut: 1, protocol: "chat", firstByte: true},
		},
		{
			name:   "upstream unreachable",
			closed: true,
			path:   "/p/mdp_1/responses",
			want:   want{code: 502, status: "failed", errorClass: "upstream_unreachable", provider: "mdp_1", path: "responses", protocol: "responses"},
		},
		{
			name:  "client abort",
			abort: true,
			path:  "/p/mdp_1/v1/messages",
			want:  want{code: 200, status: "aborted", errorClass: "client_aborted", provider: "mdp_1", path: "messages", bytesIn: int64(len(prompt)), minBytesOut: 1, aborted: true, protocol: "anthropic", firstByte: true},
		},
		{
			name: "denied without provider",
			deny: true,
			path: "/p/mdp_unknown/v1/messages",
			want: want{code: 403, status: "denied", errorClass: "denied", path: "messages", protocol: "anthropic"},
		},
		{
			name:     "denied for project",
			deny:     true,
			denyProv: "mdp_1",
			path:     "/p/mdp_1/models",
			want:     want{code: 403, status: "denied", errorClass: "denied", provider: "mdp_1", path: "models"},
		},
		{
			name:     "sink error keeps the response",
			upstream: func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, answer) },
			sinkErr:  errors.New("database unavailable"),
			path:     "/p/mdp_1/v1/messages",
			want:     want{code: 200, status: "succeeded", errorClass: "none", provider: "mdp_1", path: "messages", bytesIn: int64(len(prompt)), minBytesOut: int64(len(answer)), protocol: "anthropic", firstByte: true},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// 流式中断用例保持上游流不返回，直到网关写完账本事件：若上游在收到 TLS close_notify 后立即正常返回，
			// httptest.NewTLSServer 会在客户端连接关闭前写出 0\r\n\r\n 结束块，使 ReverseProxy 误判为完整响应。
			hold := make(chan struct{})
			var closeHold sync.Once
			releaseUpstream := func() { closeHold.Do(func() { close(hold) }) }
			handler := tc.upstream
			if tc.abort {
				handler = func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: first\n\n")
					w.(http.Flusher).Flush()
					<-hold
				}
			} else if handler == nil {
				handler = func(http.ResponseWriter, *http.Request) { t.Error("upstream must not be called") }
			}
			upstream := httptest.NewTLSServer(http.HandlerFunc(handler))
			t.Cleanup(upstream.Close)
			e := newCredEnv(t, upstream, true)
			t.Cleanup(releaseUpstream)
			if tc.closed {
				upstream.Close()
			}
			e.resolver.deny, e.resolver.denyProvider = tc.deny, tc.denyProv
			sink := &fakeUsageSink{events: make(chan ModelRequestEvent, 1), err: tc.sinkErr}
			e.proxy.Usage = sink
			e.proxy.Clock = clock.Real{}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, e.srv.URL+tc.path, strings.NewReader(prompt))
			req.Header.Set("Authorization", "Bearer og-ph-placeholder")
			req.Header.Set("X-Custom", headerValue)
			resp, err := e.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			if int32(resp.StatusCode) != tc.want.code { //nolint:gosec // HTTP 状态码
				t.Fatalf("status %d, want %d", resp.StatusCode, tc.want.code)
			}
			if tc.abort {
				line, _ := bufio.NewReader(resp.Body).ReadString('\n')
				if line != "data: first\n" {
					t.Fatalf("first chunk %q", line)
				}
				cancel()
			} else if b, _ := io.ReadAll(resp.Body); tc.want.code == 200 && string(b) != answer {
				t.Fatalf("response body %q", b)
			}
			_ = resp.Body.Close()

			var ev ModelRequestEvent
			select {
			case ev = <-sink.events:
			case <-time.After(5 * time.Second):
				t.Fatal("no model request event")
			}
			releaseUpstream()
			w := tc.want
			if ev.StatusCode != w.code || ev.Status != w.status || ev.ErrorClass != w.errorClass || ev.ProviderID != w.provider ||
				ev.ProtocolPath != w.path || ev.Method != http.MethodPost || ev.ClientAborted != w.aborted ||
				ev.BytesIn != w.bytesIn || ev.BytesOut < w.minBytesOut || ev.LatencyMS < 0 {
				t.Fatalf("event %+v, want %+v", ev, w)
			}
			if ev.ClientProtocol != w.protocol || ev.HasFirstByte != w.firstByte || ev.FirstByteMS < 0 || ev.FirstByteMS > ev.LatencyMS ||
				(!ev.HasFirstByte && ev.FirstByteMS != 0) {
				t.Fatalf("event protocol / first byte %q %v %d (latency %d), want %q %v", ev.ClientProtocol, ev.HasFirstByte,
					ev.FirstByteMS, ev.LatencyMS, w.protocol, w.firstByte)
			}
			if ev.TenantID != "tnt_x" || ev.ProjectID != "prj_x" || ev.UserID != "usr_x" || ev.InstanceID != e.instance ||
				ev.TargetScope != "platform" || !strings.HasPrefix(ev.RequestID, "lrq_") || ev.OccurredAt.IsZero() {
				t.Fatalf("event attribution %+v", ev)
			}
			dump := fmt.Sprintf("%#v", ev)
			for _, leaked := range []string{prompt, answer, headerValue, "og-ph-", testKey, "Bearer", tc.path} {
				if strings.Contains(dump, leaked) {
					t.Fatalf("event leaks %q: %s", leaked, dump)
				}
			}
			if tc.sinkErr != nil {
				eventually(t, func() bool { return strings.Contains(e.logs.String(), "record model request") })
				if strings.Contains(e.logs.String(), prompt) || strings.Contains(e.logs.String(), testKey) {
					t.Fatalf("logs leak content:\n%s", e.logs.String())
				}
			}
		})
	}
}

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	for range 100 {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition not met")
}
