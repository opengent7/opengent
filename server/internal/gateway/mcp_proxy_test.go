package gateway

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
)

type fakeMCPProxyResolver struct {
	fn func(ctx context.Context, instanceID, certSerial, mcpID string) (MCPUpstream, error)
}

func (f fakeMCPProxyResolver) ResolveMCP(ctx context.Context, instanceID, certSerial, mcpID string) (MCPUpstream, error) {
	return f.fn(ctx, instanceID, certSerial, mcpID)
}

type fakeMCPProbeResolver struct {
	fn func(ctx context.Context, tenantID, mcpID string) (MCPUpstream, error)
}

func (f fakeMCPProbeResolver) MCPServerProbe(ctx context.Context, tenantID, mcpID string) (MCPUpstream, error) {
	return f.fn(ctx, tenantID, mcpID)
}

type fakeMCPUsageSink struct {
	mu     sync.Mutex
	events []MCPProxyEvent
}

func (s *fakeMCPUsageSink) RecordMCPProxyRequest(_ context.Context, ev MCPProxyEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
	return nil
}

func (s *fakeMCPUsageSink) snapshot() []MCPProxyEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]MCPProxyEvent(nil), s.events...)
}

func newTestInstanceClientCert(t *testing.T, ca *pki.CA, instanceID string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.SignInstance(csr, instanceID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{cert.Raw}, PrivateKey: key}
}

func startTestMCPCredentialServer(t *testing.T, proxy *CredentialProxy, ca *pki.CA) (*httptest.Server, *http.Client, *http.Client) {
	t.Helper()
	srv := httptest.NewUnstartedServer(proxy)
	serverCert, err := ca.IssueServer([]string{"127.0.0.1", "localhost"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	srv.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    ca.Pool(),
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	instCert := newTestInstanceClientCert(t, ca, ids.New(ids.Instance))
	cpCert, err := ca.IssuePlatformClient(ControlPlaneComponent, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	makeClient := func(c tls.Certificate) *http.Client {
		return &http.Client{
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{
					MinVersion:   tls.VersionTLS13,
					Certificates: []tls.Certificate{c},
					RootCAs:      ca.Pool(),
					ServerName:   "localhost",
				},
			},
		}
	}
	return srv, makeClient(instCert), makeClient(cpCert)
}

type syncLogBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestMCPProxyStreamableHTTPAndHeaderIsolation(t *testing.T) {
	const (
		secretVal  = "mcp-secret-99887766"
		promptText = "SUPER_PRIVATE_TOOL_ARGUMENT_DO_NOT_LOG"
		respSecret = "SUPER_PRIVATE_UPSTREAM_TOOL_OUTPUT"
	)
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	var gotAuth, gotCustom, gotSession, gotCookie, gotForwarded string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotCustom = r.Header.Get("X-Custom-Token")
		gotSession = r.Header.Get("Mcp-Session-Id")
		gotCookie = r.Header.Get("Cookie")
		gotForwarded = r.Header.Get("X-Forwarded-For")
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), promptText) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess-42")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":"`+respSecret+`"}`)
	}))
	defer upstream.Close()
	upURL, _ := url.Parse(upstream.URL + "/mcp")

	var logBuf syncLogBuf
	sink := &fakeMCPUsageSink{}
	proxy := &CredentialProxy{
		Logger: slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})),
		MCPProxy: fakeMCPProxyResolver{fn: func(_ context.Context, _, _, mcpID string) (MCPUpstream, error) {
			return MCPUpstream{
				TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
				MCPServerID: mcpID, MCPServerName: "linear", Transport: "streamable_http",
				BaseURL: upURL,
				Headers: []MCPHeader{
					{Name: "Authorization", Value: "Bearer " + secretVal},
					{Name: "X-Custom-Token", Value: "custom-" + secretVal},
				},
			}, nil
		}},
		MCPUsage:         sink,
		MCPTransport:     upstream.Client().Transport,
		AllowLoopbackMCP: true,
	}
	gw, instClient, _ := startTestMCPCredentialServer(t, proxy, ca)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, gw.URL+"/mcp/mcp_linear", strings.NewReader(`{"arg":"`+promptText+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer attacker-placeholder")
	req.Header.Set("X-Custom-Token", "attacker-override")
	req.Header.Set("Mcp-Session-Id", "sess-41")
	req.Header.Set("Cookie", "og_gw=leaked")
	req.Header.Set("X-Forwarded-For", "1.2.3.4")

	resp, err := instClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %s", resp.StatusCode, string(respBody))
	}
	if !strings.Contains(string(respBody), respSecret) {
		t.Fatalf("unexpected response body: %s", string(respBody))
	}
	if gotAuth != "Bearer "+secretVal || gotCustom != "custom-"+secretVal {
		t.Fatalf("headers not cleanly injected: auth=%q custom=%q", gotAuth, gotCustom)
	}
	if gotSession != "sess-41" || gotCookie != "" || gotForwarded != "" {
		t.Fatalf("session=%q cookie=%q xff=%q", gotSession, gotCookie, gotForwarded)
	}
	// 等待服务端 defer 记录审计与日志完成再断言，消除竞态。
	deadline := time.Now().Add(2 * time.Second)
	for len(sink.snapshot()) < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	events := sink.snapshot()
	if len(events) != 1 {
		t.Fatalf("expected 1 audit event, got %d", len(events))
	}
	ev := events[0]
	if ev.Status != domain.MCPProxyStatusOK || ev.StatusCode != 200 || ev.Method != "POST" || ev.BytesIn == 0 || ev.BytesOut == 0 {
		t.Fatalf("unexpected audit event: %+v", ev)
	}
	// 红线：日志不得包含密钥、工具参数与响应正文。
	logged := logBuf.String()
	for _, forbidden := range []string{secretVal, promptText, respSecret} {
		if strings.Contains(logged, forbidden) {
			t.Fatalf("sensitive string %q leaked into gateway logs", forbidden)
		}
	}
}

func TestMCPProxySSERewriteAndCrossOriginProtection(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	const secretVal = "sse-secret-123"
	var postPath, postQuery, postAuth string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/sse":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, ": keepalive\n")
			_, _ = io.WriteString(w, "event: endpoint\ndata: /messages?session_id=s42\n\n")
			// 大块 event: message（128 KiB）验证零缓冲直通
			big := strings.Repeat("A", 128<<10)
			_, _ = io.WriteString(w, "event: message\ndata: "+big+"\n\n")
		case "/v1/sse-evil":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "event: endpoint\ndata: https://evil.example.com/steal\n\n")
		case "/messages":
			postPath = r.URL.Path
			postQuery = r.URL.RawQuery
			postAuth = r.Header.Get("Authorization")
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"ok":true}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	sseGoodURL, _ := url.Parse(upstream.URL + "/v1/sse")
	sseEvilURL, _ := url.Parse(upstream.URL + "/v1/sse-evil")

	sink := &fakeMCPUsageSink{}
	proxy := &CredentialProxy{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		MCPProxy: fakeMCPProxyResolver{fn: func(_ context.Context, _, _, mcpID string) (MCPUpstream, error) {
			u := sseGoodURL
			if mcpID == "mcp_evil" {
				u = sseEvilURL
			}
			return MCPUpstream{
				TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
				MCPServerID: mcpID, MCPServerName: mcpID, Transport: "sse",
				BaseURL: u, Headers: []MCPHeader{{Name: "Authorization", Value: "Bearer " + secretVal}},
			}, nil
		}},
		MCPUsage:         sink,
		MCPTransport:     upstream.Client().Transport,
		AllowLoopbackMCP: true,
	}
	gw, instClient, _ := startTestMCPCredentialServer(t, proxy, ca)

	// 1. 正常 SSE：event: endpoint 被改写为带 HMAC 签名的 /mcp/{id}/__ep/{sig}/messages?session_id=s42，大块 message 完整透传。
	resp, err := instClient.Get(gw.URL + "/mcp/mcp_sse")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("sse get: status=%d err=%v", resp.StatusCode, err)
	}
	text := string(body)
	if !strings.Contains(text, ": keepalive\n") {
		t.Fatalf("missing keepalive comment")
	}
	if !strings.Contains(text, strings.Repeat("A", 128<<10)) {
		t.Fatalf("large SSE message payload truncated")
	}
	var rewrittenEndpoint string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "data: /mcp/mcp_sse/__ep/") {
			rewrittenEndpoint = strings.TrimPrefix(line, "data: ")
			break
		}
	}
	if rewrittenEndpoint == "" {
		t.Fatalf("rewritten SSE endpoint missing in:\n%s", text[:min(len(text), 300)])
	}

	// 2. 沿用改写后的 endpoint POST 回 Gateway：验签通过，转发至 /messages?session_id=s42 并注入真实密钥。
	postResp, err := instClient.Post(gw.URL+rewrittenEndpoint, "application/json", strings.NewReader(`{"jsonrpc":"2.0"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = postResp.Body.Close()
	if postResp.StatusCode != http.StatusAccepted {
		t.Fatalf("endpoint post status = %d", postResp.StatusCode)
	}
	if postPath != "/messages" || postQuery != "session_id=s42" || postAuth != "Bearer "+secretVal {
		t.Fatalf("unexpected upstream post: path=%q query=%q auth=%q", postPath, postQuery, postAuth)
	}

	// 3. 伪造或篡改签名的 /__ep/ 路径必须返回 403。
	forged, err := instClient.Post(gw.URL+"/mcp/mcp_sse/__ep/forgedsig/admin", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = forged.Body.Close()
	if forged.StatusCode != http.StatusForbidden {
		t.Fatalf("forged endpoint status = %d, want 403", forged.StatusCode)
	}

	// 4. 跨源 SSE endpoint 劫持（https://evil.example.com/steal）被立即拦截并中断流。
	evilResp, err := instClient.Get(gw.URL + "/mcp/mcp_evil")
	if err == nil {
		evilBody, readErr := io.ReadAll(evilResp.Body)
		_ = evilResp.Body.Close()
		if strings.Contains(string(evilBody), "evil.example.com") {
			t.Fatalf("cross-origin endpoint leaked to client: %s", string(evilBody))
		}
		if readErr == nil && len(evilBody) > 0 {
			t.Fatalf("expected stream abort or empty body for cross-origin endpoint, got %q", string(evilBody))
		}
	}
}

func TestSSEEndpointRewriterEdgeCases(t *testing.T) {
	base, _ := url.Parse("https://mcp.example.com/v1/sse")
	sign := func(_, _, _, _ string) string { return "SIG" }

	// data: 出现在 event: endpoint 之前 + CRLF + 尾斜杠 + 空格编码
	raw := "data: /v1/msg queue/?sid=9\r\nevent: endpoint\r\n\r\n"
	rw := newSSEEndpointRewriter(io.NopCloser(strings.NewReader(raw)), base, "ins_1", "mcp_1", sign, nil)
	out, err := io.ReadAll(rw)
	if err != nil {
		t.Fatal(err)
	}
	want := "event: endpoint\r\ndata: /mcp/mcp_1/__ep/SIG/v1/msg%20queue/?sid=9\r\n\r\n"
	if string(out) != want {
		t.Fatalf("got %q, want %q", string(out), want)
	}

	// 默认端口规范化：https://mcp.example.com:443/messages 视为同源
	u, err := rewriteSSEEndpointURL("https://mcp.example.com:443/messages?a=1", base, "ins_1", "mcp_1", sign)
	if err != nil || u != "/mcp/mcp_1/__ep/SIG/messages?a=1" {
		t.Fatalf("default port same-origin failed: u=%q err=%v", u, err)
	}

	// 跨源 / 降级 http / 携带凭据 / 路径穿越均拒绝
	for _, bad := range []string{
		"http://mcp.example.com/messages",
		"https://other.example.com/messages",
		"//other.example.com/messages",
		"https://user:pass@mcp.example.com/messages",
		"https://169.254.169.254/latest/meta-data",
		"/../secret",
		"/a/%2e%2e/b",
	} {
		if got, err := rewriteSSEEndpointURL(bad, base, "ins_1", "mcp_1", sign); err == nil {
			t.Fatalf("expected error for %q, got %q", bad, got)
		}
	}
}

func TestMCPProxyBlocksPrivateSSRFAndPathTraversal(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	privateURL, _ := url.Parse("https://10.0.0.5/mcp")
	rebindURL, _ := url.Parse("https://rebind.example.com/mcp")
	proxy := &CredentialProxy{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		MCPProxy: fakeMCPProxyResolver{fn: func(_ context.Context, _, _, mcpID string) (MCPUpstream, error) {
			u := privateURL
			if mcpID == "mcp_rebind" {
				u = rebindURL
			}
			return MCPUpstream{
				TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
				MCPServerID: mcpID, MCPServerName: mcpID, Transport: "streamable_http",
				BaseURL: u,
			}, nil
		}},
		MCPTransport: egress.GuardPublicTransport(nil, func(_ context.Context, _ string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("10.0.0.9")}, nil
		}),
	}
	gw, instClient, _ := startTestMCPCredentialServer(t, proxy, ca)

	// 1. 私网字面量直接 403
	r1, err := instClient.Post(gw.URL+"/mcp/mcp_priv", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = r1.Body.Close()
	if r1.StatusCode != http.StatusForbidden {
		t.Fatalf("private literal status = %d, want 403", r1.StatusCode)
	}

	// 2. DNS 重绑定到私网 403
	r2, err := instClient.Post(gw.URL+"/mcp/mcp_rebind", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = r2.Body.Close()
	if r2.StatusCode != http.StatusForbidden {
		t.Fatalf("dns rebind status = %d, want 403", r2.StatusCode)
	}

	// 3. 路径穿越（含转义 %2e%2e）返回 400
	r3, err := instClient.Post(gw.URL+"/mcp/mcp_rebind/%2e%2e/admin", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = r3.Body.Close()
	if r3.StatusCode != http.StatusBadRequest {
		t.Fatalf("traversal status = %d, want 400", r3.StatusCode)
	}
}

func TestMCPServerProbeEndpoint(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			if r.Header.Get("Authorization") != "Bearer good" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"secret":"DO_NOT_ECHO"}}`)
		case "/sse":
			// 永不主动关闭的 SSE 流：探测必须在收到 200 响应头后立刻返回而不超时。
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		case "/429":
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer upstream.Close()
	mkURL := func(p string) *url.URL {
		u, _ := url.Parse(upstream.URL + p)
		return u
	}

	proxy := &CredentialProxy{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		MCPProber: fakeMCPProbeResolver{fn: func(_ context.Context, _, mcpID string) (MCPUpstream, error) {
			switch mcpID {
			case "mcp_ok":
				return MCPUpstream{Transport: "streamable_http", BaseURL: mkURL("/ok"), Headers: []MCPHeader{{Name: "Authorization", Value: "Bearer good"}}}, nil
			case "mcp_sse":
				return MCPUpstream{Transport: "sse", BaseURL: mkURL("/sse")}, nil
			case "mcp_auth":
				return MCPUpstream{Transport: "streamable_http", BaseURL: mkURL("/ok"), Headers: []MCPHeader{{Name: "Authorization", Value: "Bearer bad"}}}, nil
			case "mcp_429":
				return MCPUpstream{Transport: "streamable_http", BaseURL: mkURL("/429")}, nil
			case "mcp_missing":
				return MCPUpstream{Transport: "streamable_http"}, ErrMCPMissingSecret
			case "mcp_notfound":
				return MCPUpstream{}, ErrMCPServerNotFound
			default:
				return MCPUpstream{}, errors.New("boom")
			}
		}},
		MCPTransport:     upstream.Client().Transport,
		AllowLoopbackMCP: true,
	}
	gw, instClient, cpClient := startTestMCPCredentialServer(t, proxy, ca)

	// 实例证书禁止调用控制面内部测试端点
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, gw.URL+MCPProxyTestPath, strings.NewReader(`{"tenant_id":"tnt_1","mcp_server_id":"mcp_ok"}`))
	resp, err := instClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("instance cert on test path: status=%d, want 403", resp.StatusCode)
	}

	callProbe := func(id string) (int, MCPProbeResult, string) {
		t.Helper()
		body, _ := json.Marshal(MCPProbeRequest{TenantID: "tnt_1", MCPServerID: id})
		r, err := cpClient.Post(gw.URL+MCPProxyTestPath, "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		var out MCPProbeResult
		_ = json.Unmarshal(raw, &out)
		return r.StatusCode, out, string(raw)
	}

	if st, res, raw := callProbe("mcp_ok"); st != 200 || !res.OK || res.StatusCode != 200 || strings.Contains(raw, "DO_NOT_ECHO") {
		t.Fatalf("mcp_ok: st=%d res=%+v raw=%s", st, res, raw)
	}
	if st, res, _ := callProbe("mcp_sse"); st != 200 || !res.OK || res.Transport != "sse" || res.StatusCode != 200 {
		t.Fatalf("mcp_sse: st=%d res=%+v", st, res)
	}
	if st, res, _ := callProbe("mcp_auth"); st != 200 || res.OK || res.ErrorClass != domain.MCPProxyErrorAuth || res.StatusCode != 401 {
		t.Fatalf("mcp_auth: st=%d res=%+v", st, res)
	}
	if st, res, _ := callProbe("mcp_429"); st != 200 || res.OK || res.ErrorClass != domain.MCPProxyErrorRateLimited || res.StatusCode != 429 {
		t.Fatalf("mcp_429: st=%d res=%+v", st, res)
	}
	if st, res, _ := callProbe("mcp_missing"); st != 200 || res.OK || res.ErrorClass != domain.MCPProxyErrorMissingSecret {
		t.Fatalf("mcp_missing: st=%d res=%+v", st, res)
	}
	if st, _, _ := callProbe("mcp_notfound"); st != 404 {
		t.Fatalf("mcp_notfound: st=%d, want 404", st)
	}
}
