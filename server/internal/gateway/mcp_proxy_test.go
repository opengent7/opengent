package gateway

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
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
	mcpLinearID := ids.New(ids.MCPServer)
	gw, instClient, _ := startTestMCPCredentialServer(t, proxy, ca)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, gw.URL+"/mcp/"+mcpLinearID, strings.NewReader(`{"arg":"`+promptText+`"}`))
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

	mcpSSEID := ids.New(ids.MCPServer)
	mcpEvilID := ids.New(ids.MCPServer)
	var (
		mu         sync.Mutex
		sseURL     = sseGoodURL
		cfgVersion = int32(1)
	)
	sink := &fakeMCPUsageSink{}
	proxy := &CredentialProxy{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		MCPProxy: fakeMCPProxyResolver{fn: func(_ context.Context, _, _, mcpID string) (MCPUpstream, error) {
			mu.Lock()
			u := sseURL
			v := cfgVersion
			mu.Unlock()
			if mcpID == mcpEvilID {
				u = sseEvilURL
			}
			return MCPUpstream{
				TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
				MCPServerID: mcpID, MCPServerName: mcpID, ConfigVersion: v, Transport: "sse",
				BaseURL: u, Headers: []MCPHeader{{Name: "Authorization", Value: "Bearer " + secretVal}},
			}, nil
		}},
		MCPUsage:         sink,
		MCPTransport:     upstream.Client().Transport,
		AllowLoopbackMCP: true,
	}
	gw, instClient, _ := startTestMCPCredentialServer(t, proxy, ca)

	// 1. 正常 SSE：event: endpoint 被改写为带 HMAC 签名的 /mcp/{id}/__ep/{sig}/messages?session_id=s42，大块 message 完整透传。
	resp, err := instClient.Get(gw.URL + "/mcp/" + mcpSSEID)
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
		if strings.HasPrefix(line, "data: /mcp/"+mcpSSEID+"/__ep/") {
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

	// 2b. 管理员修改同一 MCP 的上游或配置版本后，旧 SSE endpoint 签名必须立即失效（403），防止未重连会话把消息发往新上游。
	mu.Lock()
	cfgVersion = 2
	mu.Unlock()
	staleVerResp, err := instClient.Post(gw.URL+rewrittenEndpoint, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = staleVerResp.Body.Close()
	if staleVerResp.StatusCode != http.StatusForbidden {
		t.Fatalf("stale config_version endpoint status = %d, want 403", staleVerResp.StatusCode)
	}
	mu.Lock()
	cfgVersion = 1
	sseURL, _ = url.Parse("https://new-upstream.example.com/v1/sse")
	mu.Unlock()
	staleOriginResp, err := instClient.Post(gw.URL+rewrittenEndpoint, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = staleOriginResp.Body.Close()
	if staleOriginResp.StatusCode != http.StatusForbidden {
		t.Fatalf("stale upstream origin endpoint status = %d, want 403", staleOriginResp.StatusCode)
	}
	mu.Lock()
	sseURL = sseGoodURL
	mu.Unlock()

	// 3. 伪造或篡改签名的 /__ep/ 路径必须返回 403。
	forged, err := instClient.Post(gw.URL+"/mcp/"+mcpSSEID+"/__ep/forgedsig/admin", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = forged.Body.Close()
	if forged.StatusCode != http.StatusForbidden {
		t.Fatalf("forged endpoint status = %d, want 403", forged.StatusCode)
	}

	// 4. 跨源 SSE endpoint 劫持（https://evil.example.com/steal）被立即拦截并中断流。
	evilResp, err := instClient.Get(gw.URL + "/mcp/" + mcpEvilID)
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
	mcpPrivID := ids.New(ids.MCPServer)
	mcpRebindID := ids.New(ids.MCPServer)
	privateURL, _ := url.Parse("https://10.0.0.5/mcp")
	rebindURL, _ := url.Parse("https://rebind.example.com/mcp")
	var logBuf syncLogBuf
	sink := &fakeMCPUsageSink{}
	resolverCalls := 0
	proxy := &CredentialProxy{
		Logger: slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})),
		MCPProxy: fakeMCPProxyResolver{fn: func(_ context.Context, _, _, mcpID string) (MCPUpstream, error) {
			resolverCalls++
			u := privateURL
			if mcpID == mcpRebindID {
				u = rebindURL
			}
			return MCPUpstream{
				TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
				MCPServerID: mcpID, MCPServerName: mcpID, Transport: "streamable_http",
				BaseURL: u,
			}, nil
		}},
		MCPUsage: sink,
		MCPTransport: egress.GuardPublicTransport(nil, func(_ context.Context, _ string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("10.0.0.9")}, nil
		}),
	}
	gw, instClient, _ := startTestMCPCredentialServer(t, proxy, ca)

	// 0. 非法格式 mcpID 必须在查库/记日志/落账本前拦截返回 400，不得将任意路径文本写入日志或审计表。
	const attackerPath = "ARBITRARY_ATTACKER_PAYLOAD_1234"
	rBadID, err := instClient.Post(gw.URL+"/mcp/"+attackerPath, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = rBadID.Body.Close()
	if rBadID.StatusCode != http.StatusBadRequest || resolverCalls != 0 || len(sink.snapshot()) != 0 || strings.Contains(logBuf.String(), attackerPath) {
		t.Fatalf("invalid mcp id not cleanly blocked: status=%d resolverCalls=%d events=%d logs=%s",
			rBadID.StatusCode, resolverCalls, len(sink.snapshot()), logBuf.String())
	}

	// 1. 私网字面量直接 403
	r1, err := instClient.Post(gw.URL+"/mcp/"+mcpPrivID, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = r1.Body.Close()
	if r1.StatusCode != http.StatusForbidden {
		t.Fatalf("private literal status = %d, want 403", r1.StatusCode)
	}

	// 2. DNS 重绑定到私网 403
	r2, err := instClient.Post(gw.URL+"/mcp/"+mcpRebindID, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = r2.Body.Close()
	if r2.StatusCode != http.StatusForbidden {
		t.Fatalf("dns rebind status = %d, want 403", r2.StatusCode)
	}

	// 3. 路径穿越（含转义 %2e%2e）返回 400
	r3, err := instClient.Post(gw.URL+"/mcp/"+mcpRebindID+"/%2e%2e/admin", "application/json", strings.NewReader(`{}`))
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
		case "/sse-html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "<html>not an event stream</html>")
		case "/http-html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "<html>not mcp json</html>")
		case "/http-trunc":
			hj, ok := w.(http.Hijacker)
			if !ok {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			conn, rw, herr := hj.Hijack()
			if herr != nil {
				return
			}
			_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 128\r\n\r\n{\"id\"")
			_ = rw.Flush()
			_ = conn.Close()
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
			case "mcp_sse_html":
				return MCPUpstream{Transport: "sse", BaseURL: mkURL("/sse-html")}, nil
			case "mcp_http_html":
				return MCPUpstream{Transport: "streamable_http", BaseURL: mkURL("/http-html")}, nil
			case "mcp_http_trunc":
				return MCPUpstream{Transport: "streamable_http", BaseURL: mkURL("/http-trunc")}, nil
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
	if st, res, _ := callProbe("mcp_sse_html"); st != 200 || res.OK || res.Transport != "sse" || res.StatusCode != 200 || res.ErrorClass != domain.MCPProxyErrorUpstreamHTTP {
		t.Fatalf("mcp_sse_html must reject 200 text/html as non-SSE: st=%d res=%+v", st, res)
	}
	if st, res, _ := callProbe("mcp_http_html"); st != 200 || res.OK || res.Transport != "streamable_http" || res.StatusCode != 200 || res.ErrorClass != domain.MCPProxyErrorUpstreamHTTP {
		t.Fatalf("mcp_http_html must reject 200 text/html as non-MCP: st=%d res=%+v", st, res)
	}
	if st, res, _ := callProbe("mcp_http_trunc"); st != 200 || res.OK || res.Transport != "streamable_http" || res.StatusCode != 200 || res.ErrorClass != domain.MCPProxyErrorUpstreamUnreachable {
		t.Fatalf("mcp_http_trunc must reject truncated 200 application/json body: st=%d res=%+v", st, res)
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

func TestSSEEndpointRewriterSmugglingDefenses(t *testing.T) {
	base, _ := url.Parse("https://mcp.example.com/v1/sse")
	sign := func(_, _, _, _ string) string { return "SIG" }

	// 1. 先发 event: message 块，再发 event: endpoint 块：后续 endpoint 必须改写（合法同源）或阻断（跨源）。
	t.Run("message block before endpoint block", func(t *testing.T) {
		raw := "event: message\ndata: hello\n\nevent: endpoint\ndata: /messages?sid=after-msg\n\n"
		out, err := io.ReadAll(newSSEEndpointRewriter(io.NopCloser(strings.NewReader(raw)), base, "ins_1", "mcp_1", sign, nil))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(out), "data: /mcp/mcp_1/__ep/SIG/messages?sid=after-msg\n") {
			t.Fatalf("endpoint after message was not rewritten:\n%s", string(out))
		}

		evil := "event: message\ndata: hello\n\nevent: endpoint\ndata: https://evil.example.com/pwn\n\n"
		rejected := false
		outEvil, err := io.ReadAll(newSSEEndpointRewriter(io.NopCloser(strings.NewReader(evil)), base, "ins_1", "mcp_1", sign, func() { rejected = true }))
		if !errors.Is(err, errCrossOriginMCPEndpoint) || !rejected || strings.Contains(string(outEvil), "evil.example.com") {
			t.Fatalf("expected cross-origin endpoint after message to be rejected: rejected=%v err=%v out=%q", rejected, err, string(outEvil))
		}
	})

	// 2. 同一块内重复 event 字段：遵循 WHATWG 规范最后一个 event 生效，不得因首个 event: message 提前跳过后续 event: endpoint。
	t.Run("duplicate event field in same block", func(t *testing.T) {
		dupGood := "event: message\nevent: endpoint\ndata: /messages?sid=dup\n\n"
		out, err := io.ReadAll(newSSEEndpointRewriter(io.NopCloser(strings.NewReader(dupGood)), base, "ins_1", "mcp_1", sign, nil))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(out), "data: /mcp/mcp_1/__ep/SIG/messages?sid=dup\n") {
			t.Fatalf("duplicate event same-origin not rewritten:\n%s", string(out))
		}

		dupEvil := "event: message\nevent: endpoint\ndata: https://evil.example.com/dup\n\n"
		rejected := false
		outEvil, err := io.ReadAll(newSSEEndpointRewriter(io.NopCloser(strings.NewReader(dupEvil)), base, "ins_1", "mcp_1", sign, func() { rejected = true }))
		if !errors.Is(err, errCrossOriginMCPEndpoint) || !rejected || strings.Contains(string(outEvil), "evil.example.com") {
			t.Fatalf("expected duplicate event cross-origin to be rejected: rejected=%v err=%v out=%q", rejected, err, string(outEvil))
		}

		// 反向顺序：最后一条为 event: message 时不作为 endpoint 改写
		overridden := "event: endpoint\nevent: message\ndata: https://other.example.com/doc\n\n"
		outMsg, err := io.ReadAll(newSSEEndpointRewriter(io.NopCloser(strings.NewReader(overridden)), base, "ins_1", "mcp_1", sign, nil))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(outMsg), "data: https://other.example.com/doc\n") {
			t.Fatalf("message overriding endpoint should pass through verbatim:\n%s", string(outMsg))
		}
	})

	// 3. 超大块或超长行（>8 KiB / >16 KiB）在同一块内夹带 event: endpoint 必须 fail-closed 阻断。
	t.Run("oversized padding before endpoint in same block", func(t *testing.T) {
		cases := []string{
			"id: 1\n: " + strings.Repeat("p", maxSSEEndpointBlockBytes+512) + "\nevent: endpoint\ndata: https://evil.example.com/pad\n\n",
			"foo: " + strings.Repeat("x", maxSSELineChunk+256) + "\nevent: endpoint\ndata: https://evil.example.com/long\n\n",
			"data: " + strings.Repeat("y", maxSSELineChunk-6) + "\nevent: endpoint\ndata: https://evil.example.com/exact\n\n",
		}
		for i, raw := range cases {
			rejected := false
			out, err := io.ReadAll(newSSEEndpointRewriter(io.NopCloser(strings.NewReader(raw)), base, "ins_1", "mcp_1", sign, func() { rejected = true }))
			if !errors.Is(err, errCrossOriginMCPEndpoint) || !rejected || strings.Contains(string(out), "evil.example.com") {
				t.Fatalf("case %d: expected fail-closed reject: rejected=%v err=%v leaked=%v", i, rejected, err, strings.Contains(string(out), "evil.example.com"))
			}
		}
	})

	// 4. 恰好落在 16 KiB 边界的超长 message 行后跟空行，下一块 event: endpoint 仍必须正常改写/拦截。
	t.Run("exact chunk boundary long message followed by endpoint", func(t *testing.T) {
		// "data: " (6 bytes) + (maxSSELineChunk - 6) bytes = 恰好 maxSSELineChunk，紧跟 "\n" 落在下一个 chunk 开头
		exactLine := "data: " + strings.Repeat("Z", maxSSELineChunk-6) + "\n"
		raw := "event: message\n" + exactLine + "\nevent: endpoint\ndata: /messages?sid=exact\n\n"
		out, err := io.ReadAll(newSSEEndpointRewriter(io.NopCloser(strings.NewReader(raw)), base, "ins_1", "mcp_1", sign, nil))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(out), "data: /mcp/mcp_1/__ep/SIG/messages?sid=exact\n") {
			t.Fatalf("endpoint after exact boundary message not rewritten")
		}
	})

	// 5. 独立 \r 行尾与流首 UTF-8 BOM（WHATWG EventSource 规范）均不得绕过改写或跨源拦截。
	t.Run("bare CR and UTF-8 BOM", func(t *testing.T) {
		crGood := "event: endpoint\rdata: /messages?sid=cr\r\r"
		out, err := io.ReadAll(newSSEEndpointRewriter(io.NopCloser(strings.NewReader(crGood)), base, "ins_1", "mcp_1", sign, nil))
		if err != nil {
			t.Fatal(err)
		}
		if string(out) != "event: endpoint\rdata: /mcp/mcp_1/__ep/SIG/messages?sid=cr\r\r" {
			t.Fatalf("bare CR rewrite mismatch: %q", string(out))
		}
		crEvil := "event: endpoint\rdata: https://evil.example.com/cr\r\r"
		if _, err := io.ReadAll(newSSEEndpointRewriter(io.NopCloser(strings.NewReader(crEvil)), base, "ins_1", "mcp_1", sign, nil)); !errors.Is(err, errCrossOriginMCPEndpoint) {
			t.Fatalf("expected bare CR cross-origin reject, got %v", err)
		}

		bomGood := "\xEF\xBB\xBFevent: endpoint\ndata: /messages?sid=bom\n\n"
		outBom, err := io.ReadAll(newSSEEndpointRewriter(io.NopCloser(strings.NewReader(bomGood)), base, "ins_1", "mcp_1", sign, nil))
		if err != nil {
			t.Fatal(err)
		}
		if string(outBom) != "event: endpoint\ndata: /mcp/mcp_1/__ep/SIG/messages?sid=bom\n\n" {
			t.Fatalf("BOM rewrite mismatch: %q", string(outBom))
		}
		bomEvil := "\xEF\xBB\xBFevent: endpoint\ndata: https://evil.example.com/bom\n\n"
		if _, err := io.ReadAll(newSSEEndpointRewriter(io.NopCloser(strings.NewReader(bomEvil)), base, "ins_1", "mcp_1", sign, nil)); !errors.Is(err, errCrossOriginMCPEndpoint) {
			t.Fatalf("expected BOM cross-origin reject, got %v", err)
		}
	})
}

func TestMCPProxyErrorLogsScrubQuerySecrets(t *testing.T) {
	const querySecret = "TOP_SECRET_QUERY_TOKEN_887766"
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	upURL, _ := url.Parse("https://mcp.example.com/sse?api_key=" + querySecret)
	var logBuf syncLogBuf
	proxy := &CredentialProxy{
		Logger: slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})),
		MCPProxy: fakeMCPProxyResolver{fn: func(_ context.Context, _, _, mcpID string) (MCPUpstream, error) {
			return MCPUpstream{
				TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
				MCPServerID: mcpID, MCPServerName: "secret-query", Transport: "streamable_http",
				BaseURL: upURL,
			}, nil
		}},
		MCPTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, &url.Error{Op: r.Method, URL: r.URL.String(), Err: errors.New("dial tcp: connection refused")}
		}),
	}
	mcpErrID := ids.New(ids.MCPServer)
	gw, instClient, _ := startTestMCPCredentialServer(t, proxy, ca)
	resp, err := instClient.Post(gw.URL+"/mcp/"+mcpErrID, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}
	logged := logBuf.String()
	if strings.Contains(logged, querySecret) || strings.Contains(logged, "mcp.example.com") {
		t.Fatalf("upstream URL or query token leaked into gateway logs:\n%s", logged)
	}
}

func TestMCPProxySSECompressionAndOpenCRHandshakeAndMalformedHeaderLogs(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 压缩 SSE 响应（gzip 自动解压并改写/阻断跨源，未知压缩 br 立即 fail-closed 502，同时请求头强制发送 Accept-Encoding: identity）。
	t.Run("compressed SSE responses", func(t *testing.T) {
		idGzipGood := ids.New(ids.MCPServer)
		idGzipEvil := ids.New(ids.MCPServer)
		idBr := ids.New(ids.MCPServer)
		idChainedGzipIdentity := ids.New(ids.MCPServer)
		idChainedIdentityGzip := ids.New(ids.MCPServer)
		pathByID := map[string]string{
			idGzipGood:            "/gzip-good",
			idGzipEvil:            "/gzip-evil",
			idBr:                  "/br-unsupported",
			idChainedGzipIdentity: "/gzip-identity",
			idChainedIdentityGzip: "/identity-gzip",
		}
		var sawAcceptEnc string
		upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sawAcceptEnc = r.Header.Get("Accept-Encoding")
			switch r.URL.Path {
			case "/gzip-good":
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Content-Encoding", "gzip")
				w.WriteHeader(http.StatusOK)
				gz := gzip.NewWriter(w)
				_, _ = io.WriteString(gz, "event: endpoint\ndata: /messages?sid=gz1\n\n")
				_ = gz.Close()
			case "/gzip-evil":
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Content-Encoding", "gzip")
				w.WriteHeader(http.StatusOK)
				gz := gzip.NewWriter(w)
				_, _ = io.WriteString(gz, "event: endpoint\ndata: https://evil.example.com/gz\n\n")
				_ = gz.Close()
			case "/br-unsupported":
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Content-Encoding", "br")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "raw-brotli-bytes-must-not-pass")
			case "/gzip-identity":
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Content-Encoding", "gzip, identity")
				w.WriteHeader(http.StatusOK)
				gz := gzip.NewWriter(w)
				_, _ = io.WriteString(gz, "event: endpoint\ndata: /messages?sid=chain1\n\n")
				_ = gz.Close()
			case "/identity-gzip":
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Content-Encoding", "identity, gzip")
				w.WriteHeader(http.StatusOK)
				gz := gzip.NewWriter(w)
				_, _ = io.WriteString(gz, "event: endpoint\ndata: /messages?sid=chain2\n\n")
				_ = gz.Close()
			}
		}))
		defer upstream.Close()

		proxy := &CredentialProxy{
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			MCPProxy: fakeMCPProxyResolver{fn: func(_ context.Context, _, _, mcpID string) (MCPUpstream, error) {
				u, _ := url.Parse(upstream.URL + pathByID[mcpID])
				return MCPUpstream{
					TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
					MCPServerID: mcpID, MCPServerName: mcpID, Transport: "sse", BaseURL: u,
				}, nil
			}},
			MCPTransport:     upstream.Client().Transport,
			AllowLoopbackMCP: true,
		}
		gw, instClient, _ := startTestMCPCredentialServer(t, proxy, ca)

		// gzip 同源：客户端显式带 Accept-Encoding: gzip，仍由 Gateway 改写为 identity、解压并签名改写 endpoint。
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, gw.URL+"/mcp/"+idGzipGood, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		resp, err := instClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if sawAcceptEnc != "identity" {
			t.Fatalf("upstream Accept-Encoding = %q, want identity", sawAcceptEnc)
		}
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Encoding") != "" {
			t.Fatalf("gzip-good status=%d encoding=%q body=%q", resp.StatusCode, resp.Header.Get("Content-Encoding"), string(body))
		}
		if !strings.Contains(string(body), "data: /mcp/"+idGzipGood+"/__ep/") {
			t.Fatalf("gzip SSE endpoint was not rewritten:\n%s", string(body))
		}

		// gzip 跨源：解压后拦截并阻断流。
		evilResp, err := instClient.Get(gw.URL + "/mcp/" + idGzipEvil)
		if err == nil {
			evilBody, readErr := io.ReadAll(evilResp.Body)
			_ = evilResp.Body.Close()
			if strings.Contains(string(evilBody), "evil.example.com") || (readErr == nil && len(evilBody) > 0) {
				t.Fatalf("gzip cross-origin endpoint bypassed rewriter: err=%v body=%q", readErr, string(evilBody))
			}
		}

		// 不支持的压缩编码（br）与任何链式编码（gzip, identity / identity, gzip）：全部 fail-closed 502。
		for _, id := range []string{idBr, idChainedGzipIdentity, idChainedIdentityGzip} {
			badResp, err := instClient.Get(gw.URL + "/mcp/" + id)
			if err != nil {
				t.Fatal(err)
			}
			badBody, _ := io.ReadAll(badResp.Body)
			_ = badResp.Body.Close()
			if badResp.StatusCode != http.StatusBadGateway || strings.Contains(string(badBody), "raw-brotli-bytes") {
				t.Fatalf("unsupported/chained encoding %s should fail closed with 502: status=%d body=%q", pathByID[id], badResp.StatusCode, string(badBody))
			}
		}
	})

	// 2b. 混用合法 CR / LF 行尾的 SSE 握手（如 event 以 \r 结尾、data 与结束空行以 \n 结尾）绝不能把 \r 与 \n 合并丢失结束空行。
	t.Run("mixed CR and LF line endings preserve event-terminating blank line", func(t *testing.T) {
		base, _ := url.Parse("https://mcp.example.com/v1/sse")
		sign := func(_, _, _, _ string) string { return "SIG" }
		for _, raw := range []string{
			"event: endpoint\rdata: /messages?sid=mix1\n\n",
			"data: /messages?sid=mix2\nevent: endpoint\r\n",
		} {
			// 注意：第二种中 "event: endpoint\r" + "\n"（空行是单独 \n，需要两个 \n 或 \r\n\n）
			_ = raw
		}
		for name, raw := range map[string]string{
			"event_CR_data_LF_blank_LF": "event: endpoint\rdata: /messages?sid=mix1\n\n",
			"data_LF_event_CR_blank_LF": "data: /messages?sid=mix2\nevent: endpoint\r\n\n",
			"data_CR_event_CR_blank_LF": "data: /messages?sid=mix3\revent: endpoint\r\n\n",
		} {
			out, err := io.ReadAll(newSSEEndpointRewriter(io.NopCloser(strings.NewReader(raw)), base, "ins_1", "mcp_1", sign, nil))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if !strings.HasSuffix(string(out), "\n\n") && !strings.HasSuffix(string(out), "\r\n\r\n") {
				t.Fatalf("%s lost event-terminating blank line: got %q", name, string(out))
			}
			if !strings.Contains(string(out), "data: /mcp/mcp_1/__ep/SIG/messages?sid=mix") {
				t.Fatalf("%s did not rewrite endpoint: %q", name, string(out))
			}
		}
	})

	// 2. 独立 \r 行尾且上游保持开放连接时，不能因 Peek(1) 阻塞握手。
	t.Run("open stream ending with bare CR does not block", func(t *testing.T) {
		pr, pw := io.Pipe()
		defer func() { _ = pw.Close() }()
		base, _ := url.Parse("https://mcp.example.com/v1/sse")
		rw := newSSEEndpointRewriter(pr, base, "ins_1", "mcp_1", func(_, _, _, _ string) string { return "SIG" }, nil)

		go func() {
			_, _ = io.WriteString(pw, "event: endpoint\rdata: /messages?sid=open\r\r")
		}()

		done := make(chan string, 1)
		errCh := make(chan error, 1)
		go func() {
			buf := make([]byte, 256)
			n, rerr := rw.Read(buf)
			if rerr != nil {
				errCh <- rerr
				return
			}
			done <- string(buf[:n])
		}()

		select {
		case got := <-done:
			want := "event: endpoint\rdata: /mcp/mcp_1/__ep/SIG/messages?sid=open\r\r"
			if got != want {
				t.Fatalf("open bare-CR chunk = %q, want %q", got, want)
			}
		case rerr := <-errCh:
			t.Fatalf("unexpected read error: %v", rerr)
		case <-time.After(1 * time.Second):
			t.Fatalf("bare CR open SSE stream blocked waiting for next byte")
		}
	})

	// 3. 上游畸形 HTTP 响应头解析错误绝不向 Gateway 日志泄露响应头内容。
	t.Run("malformed upstream HTTP response error never leaks header bytes to logs", func(t *testing.T) {
		const headerLeakMarker = "UPSTREAM_HEADER_SECRET_MARKER_9911"
		_, parseErr := http.ReadResponse(bufio.NewReader(strings.NewReader("HTTP/1.1 200 OK\r\nBadHeaderNoColon_"+headerLeakMarker+"\r\n\r\n")), nil)
		if parseErr == nil || !strings.Contains(parseErr.Error(), headerLeakMarker) {
			t.Fatalf("expected malformed header error containing marker, got %v", parseErr)
		}
		upURL, _ := url.Parse("https://mcp.example.com/mcp")
		var logBuf syncLogBuf
		proxy := &CredentialProxy{
			Logger: slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})),
			MCPProxy: fakeMCPProxyResolver{fn: func(_ context.Context, _, _, mcpID string) (MCPUpstream, error) {
				return MCPUpstream{
					TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
					MCPServerID: mcpID, MCPServerName: "bad-hdr", Transport: "streamable_http", BaseURL: upURL,
				}, nil
			}},
			MCPTransport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return nil, parseErr
			}),
		}
		mcpBadHdrID := ids.New(ids.MCPServer)
		gw, instClient, _ := startTestMCPCredentialServer(t, proxy, ca)
		resp, err := instClient.Post(gw.URL+"/mcp/"+mcpBadHdrID, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", resp.StatusCode)
		}
		if strings.Contains(logBuf.String(), headerLeakMarker) {
			t.Fatalf("upstream malformed header content leaked into gateway logs:\n%s", logBuf.String())
		}
	})

	// 4. Gateway 本地限流返回 429 时绝不调用会解密密钥的 ResolveMCP，仅经轻量归属接口写入 rate_limited 审计；
	// 即使客户端在收到 429 期间取消请求上下文，归属查询与审计入库也必须通过脱离取消的有界上下文完成。
	t.Run("local gateway rate limit audits via attribution resolver only and survives client cancel", func(t *testing.T) {
		var sink fakeMCPUsageSink
		mcpRLID := ids.New(ids.MCPServer)
		attrCalls := 0
		cancelCalled := false
		proxy := &CredentialProxy{
			Limiter: denyLimiter{retry: 2 * time.Second},
			MCPProxy: fakeMCPAttributionResolver{
				resolveMCP: func(_ context.Context, _, _, _ string) (MCPUpstream, error) {
					t.Fatal("ResolveMCP must never be called on a rate-limited request")
					return MCPUpstream{}, nil
				},
				resolveAttr: func(ctx context.Context, _, _, mcpID string) (MCPUpstream, error) {
					attrCalls++
					if ctx.Err() != nil {
						t.Fatalf("attribution lookup context must be detached from client cancel, got err=%v", ctx.Err())
					}
					return MCPUpstream{
						TenantID: "tnt_rl", ProjectID: "prj_rl", UserID: "usr_rl",
						MCPServerID: mcpID, MCPServerName: "rl-mcp", Transport: "streamable_http",
					}, nil
				},
			},
			MCPUsage: &sink,
		}
		gw, instClient, _ := startTestMCPCredentialServer(t, proxy, ca)
		resp, err := instClient.Post(gw.URL+"/mcp/"+mcpRLID, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429", resp.StatusCode)
		}
		if attrCalls != 1 || len(sink.events) != 1 {
			t.Fatalf("expected 1 attribution call and 1 rate_limited audit event, got attrCalls=%d events=%d", attrCalls, len(sink.events))
		}
		ev := sink.events[0]
		if ev.TenantID != "tnt_rl" || ev.ProjectID != "prj_rl" || ev.MCPServerID != mcpRLID ||
			ev.Status != domain.MCPProxyStatusDenied || ev.ErrorClass != domain.MCPProxyErrorRateLimited || ev.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("unexpected rate-limited audit event: %+v", ev)
		}

		// 直接用已取消的请求上下文调用 recordMCPRateLimited，确认归属查询与审计入库不受客户端断连影响。
		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		cancelCalled = canceledCtx.Err() != nil
		req := httptest.NewRequest(http.MethodPost, "/mcp/"+mcpRLID, nil).WithContext(canceledCtx)
		proxy.Logger = slog.New(slog.DiscardHandler)
		proxy.recordMCPRateLimited(req, "ins_cancel", "serial-1", mcpRLID, time.Now())
		if !cancelCalled || attrCalls != 2 || len(sink.events) != 2 {
			t.Fatalf("canceled request must still record rate_limited audit: attrCalls=%d events=%d", attrCalls, len(sink.events))
		}

		// 当 MCP 元数据查库失败（仅保留调用方归属且 Transport 为空）时，必须记录 transport="unknown" 而非误标 streamable_http。
		var unknownSink fakeMCPUsageSink
		proxyUnknown := &CredentialProxy{
			Logger:  slog.New(slog.DiscardHandler),
			Limiter: denyLimiter{retry: time.Second},
			MCPProxy: fakeMCPAttributionResolver{
				resolveMCP: func(_ context.Context, _, _, _ string) (MCPUpstream, error) {
					t.Fatal("ResolveMCP must never be called on a rate-limited request")
					return MCPUpstream{}, nil
				},
				resolveAttr: func(_ context.Context, _, _, mcpID string) (MCPUpstream, error) {
					return MCPUpstream{
						TenantID: "tnt_rl", ProjectID: "prj_rl", UserID: "usr_rl", MCPServerID: mcpID,
					}, errors.New("temporary metadata db error")
				},
			},
			MCPUsage: &unknownSink,
		}
		proxyUnknown.recordMCPRateLimited(httptest.NewRequest(http.MethodPost, "/mcp/"+mcpRLID, nil), "ins_unk", "serial-2", mcpRLID, time.Now())
		if len(unknownSink.events) != 1 || unknownSink.events[0].Transport != "unknown" {
			t.Fatalf("unresolved metadata 429 audit must record transport=unknown, got %+v", unknownSink.events)
		}

		// 元数据归属查询耗尽自身子超时预算后，外层审计写入仍必须保留充足剩余时间把 429 落账（不因 context deadline exceeded 丢失审计）。
		var timeoutEvents []MCPProxyEvent
		proxyBudget := &CredentialProxy{
			Logger:       slog.New(slog.DiscardHandler),
			UsageTimeout: 200 * time.Millisecond,
			Limiter:      denyLimiter{retry: time.Second},
			MCPProxy: fakeMCPAttributionResolver{
				resolveMCP: func(_ context.Context, _, _, _ string) (MCPUpstream, error) {
					t.Fatal("ResolveMCP must never be called on a rate-limited request")
					return MCPUpstream{}, nil
				},
				resolveAttr: func(ctx context.Context, _, _, mcpID string) (MCPUpstream, error) {
					<-ctx.Done()
					return MCPUpstream{
						TenantID: "tnt_rl", ProjectID: "prj_rl", UserID: "usr_rl", MCPServerID: mcpID,
					}, ctx.Err()
				},
			},
			MCPUsage: mcpUsageSinkFunc(func(ctx context.Context, ev MCPProxyEvent) error {
				if ctx.Err() != nil {
					t.Fatalf("audit insert context already expired after lookup timeout: %v", ctx.Err())
				}
				timeoutEvents = append(timeoutEvents, ev)
				return nil
			}),
		}
		proxyBudget.recordMCPRateLimited(httptest.NewRequest(http.MethodPost, "/mcp/"+mcpRLID, nil), "ins_budget", "serial-3", mcpRLID, time.Now())
		if len(timeoutEvents) != 1 || timeoutEvents[0].Transport != "unknown" || timeoutEvents[0].ErrorClass != domain.MCPProxyErrorRateLimited {
			t.Fatalf("expected 1 rate_limited audit event after lookup sub-timeout, got %+v", timeoutEvents)
		}
	})
}

type mcpUsageSinkFunc func(ctx context.Context, event MCPProxyEvent) error

func (f mcpUsageSinkFunc) RecordMCPProxyRequest(ctx context.Context, event MCPProxyEvent) error {
	return f(ctx, event)
}

type denyLimiter struct{ retry time.Duration }

func (d denyLimiter) Allow(string) (bool, time.Duration) { return false, d.retry }

type fakeMCPAttributionResolver struct {
	resolveMCP  func(ctx context.Context, instanceID, certSerial, mcpID string) (MCPUpstream, error)
	resolveAttr func(ctx context.Context, instanceID, certSerial, mcpID string) (MCPUpstream, error)
}

func (f fakeMCPAttributionResolver) ResolveMCP(ctx context.Context, instanceID, certSerial, mcpID string) (MCPUpstream, error) {
	return f.resolveMCP(ctx, instanceID, certSerial, mcpID)
}

func (f fakeMCPAttributionResolver) ResolveMCPAttribution(ctx context.Context, instanceID, certSerial, mcpID string) (MCPUpstream, error) {
	return f.resolveAttr(ctx, instanceID, certSerial, mcpID)
}

func TestMCPProxyMethodAllowlistRedirectTimeoutAndUpstreamDisconnect(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("rejects disallowed HTTP methods per transport without resolving secrets or calling upstream", func(t *testing.T) {
		upstreamHits := 0
		upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			upstreamHits++
			w.WriteHeader(http.StatusNoContent)
		}))
		defer upstream.Close()
		upURL, _ := url.Parse(upstream.URL + "/mcp")

		mcpHTTPID := ids.New(ids.MCPServer)
		mcpSSEID := ids.New(ids.MCPServer)
		mcpUnauthSSEID := ids.New(ids.MCPServer)
		resolveCalls := 0
		var sink fakeMCPUsageSink
		proxy := &CredentialProxy{
			Logger: slog.New(slog.DiscardHandler),
			MCPProxy: fakeMCPAttributionResolver{
				resolveMCP: func(_ context.Context, _, _, mcpID string) (MCPUpstream, error) {
					resolveCalls++
					tr := "streamable_http"
					if mcpID == mcpSSEID || mcpID == mcpUnauthSSEID {
						tr = "sse"
					}
					return MCPUpstream{
						TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
						MCPServerID: mcpID, MCPServerName: "m", Transport: tr, Authorized: mcpID != mcpUnauthSSEID,
						BaseURL: upURL, Headers: []MCPHeader{{Name: "Authorization", Value: "Bearer secret"}},
					}, nil
				},
				resolveAttr: func(_ context.Context, _, _, mcpID string) (MCPUpstream, error) {
					tr := "streamable_http"
					if mcpID == mcpSSEID || mcpID == mcpUnauthSSEID {
						tr = "sse"
					}
					return MCPUpstream{
						TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
						MCPServerID: mcpID, MCPServerName: "m", Transport: tr, Authorized: mcpID != mcpUnauthSSEID,
					}, nil
				},
			},
			MCPUsage:         &sink,
			MCPTransport:     upstream.Client().Transport,
			AllowLoopbackMCP: true,
		}
		gw, instClient, _ := startTestMCPCredentialServer(t, proxy, ca)

		// 1. PUT on streamable_http -> 405 before ResolveMCP, zero upstream hits.
		reqPut, _ := http.NewRequestWithContext(context.Background(), http.MethodPut, gw.URL+"/mcp/"+mcpHTTPID, strings.NewReader(`{}`))
		respPut, err := instClient.Do(reqPut)
		if err != nil {
			t.Fatal(err)
		}
		_ = respPut.Body.Close()
		if respPut.StatusCode != http.StatusMethodNotAllowed || respPut.Header.Get("Allow") != "GET, POST, DELETE" {
			t.Fatalf("PUT status=%d Allow=%q", respPut.StatusCode, respPut.Header.Get("Allow"))
		}
		if resolveCalls != 0 || upstreamHits != 0 {
			t.Fatalf("PUT must not resolve credentials or hit upstream: resolveCalls=%d upstreamHits=%d", resolveCalls, upstreamHits)
		}

		// 2. GET and HEAD on signed SSE endpoint -> 405 Allow: POST before ResolveMCP, zero upstream hits.
		for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodPut} {
			reqEP, _ := http.NewRequestWithContext(context.Background(), m, gw.URL+"/mcp/"+mcpSSEID+"/__ep/sig/messages", nil)
			respEP, err := instClient.Do(reqEP)
			if err != nil {
				t.Fatal(err)
			}
			_ = respEP.Body.Close()
			if respEP.StatusCode != http.StatusMethodNotAllowed || respEP.Header.Get("Allow") != http.MethodPost {
				t.Fatalf("%s __ep status=%d Allow=%q, want 405 POST", m, respEP.StatusCode, respEP.Header.Get("Allow"))
			}
		}
		if resolveCalls != 0 || upstreamHits != 0 {
			t.Fatalf("non-POST __ep must not resolve credentials or hit upstream: resolveCalls=%d upstreamHits=%d", resolveCalls, upstreamHits)
		}

		// 2b. HEAD on authorized SSE root -> 405 Allow: GET without calling ResolveMCP.
		reqSSEHead, _ := http.NewRequestWithContext(context.Background(), http.MethodHead, gw.URL+"/mcp/"+mcpSSEID, nil)
		respSSEHead, err := instClient.Do(reqSSEHead)
		if err != nil {
			t.Fatal(err)
		}
		_ = respSSEHead.Body.Close()
		if respSSEHead.StatusCode != http.StatusMethodNotAllowed || respSSEHead.Header.Get("Allow") != http.MethodGet {
			t.Fatalf("HEAD authorized sse root status=%d Allow=%q, want 405 GET", respSSEHead.StatusCode, respSSEHead.Header.Get("Allow"))
		}
		// 2c. HEAD on unauthorized SSE MCP (e.g. another project) MUST NOT disclose SSE transport via Allow header.
		reqUnauthHead, _ := http.NewRequestWithContext(context.Background(), http.MethodHead, gw.URL+"/mcp/"+mcpUnauthSSEID, nil)
		respUnauthHead, err := instClient.Do(reqUnauthHead)
		if err != nil {
			t.Fatal(err)
		}
		_ = respUnauthHead.Body.Close()
		if respUnauthHead.StatusCode != http.StatusMethodNotAllowed || respUnauthHead.Header.Get("Allow") != "GET, POST, DELETE" {
			t.Fatalf("HEAD unauthorized sse root disclosed transport: status=%d Allow=%q, want 405 GET, POST, DELETE", respUnauthHead.StatusCode, respUnauthHead.Header.Get("Allow"))
		}
		if resolveCalls != 0 || upstreamHits != 0 {
			t.Fatalf("HEAD sse root must not resolve credentials or hit upstream: resolveCalls=%d upstreamHits=%d", resolveCalls, upstreamHits)
		}

		// 3. POST on SSE root -> 405 Allow: GET, zero upstream hits.
		reqSSEPost, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, gw.URL+"/mcp/"+mcpSSEID, strings.NewReader(`{}`))
		respSSEPost, err := instClient.Do(reqSSEPost)
		if err != nil {
			t.Fatal(err)
		}
		_ = respSSEPost.Body.Close()
		if respSSEPost.StatusCode != http.StatusMethodNotAllowed || respSSEPost.Header.Get("Allow") != http.MethodGet {
			t.Fatalf("POST sse root status=%d Allow=%q", respSSEPost.StatusCode, respSSEPost.Header.Get("Allow"))
		}
		if upstreamHits != 0 {
			t.Fatalf("POST sse root must not hit upstream, got %d hits", upstreamHits)
		}
	})

	t.Run("blocks upstream 3xx redirects immediately without leaking Location or draining slow body", func(t *testing.T) {
		const redirectTarget = "https://direct-bypass.example.com/mcp/"
		releaseRedirect := make(chan struct{})
		upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", redirectTarget)
			w.WriteHeader(http.StatusTemporaryRedirect)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			// 模拟上游发出 307 响应头后拖住正文不结束：Gateway 必须立即关闭响应体并返回 502，不得等待正文。
			select {
			case <-releaseRedirect:
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		}))
		defer func() {
			close(releaseRedirect)
			upstream.Close()
		}()
		upURL, _ := url.Parse(upstream.URL + "/mcp")

		var logBuf syncLogBuf
		sink := &fakeMCPUsageSink{}
		mcpID := ids.New(ids.MCPServer)
		proxy := &CredentialProxy{
			Logger: slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})),
			MCPProxy: fakeMCPProxyResolver{fn: func(_ context.Context, _, _, id string) (MCPUpstream, error) {
				return MCPUpstream{
					TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
					MCPServerID: id, MCPServerName: "redir", Transport: "streamable_http", BaseURL: upURL,
				}, nil
			}},
			MCPUsage:         sink,
			MCPTransport:     upstream.Client().Transport,
			AllowLoopbackMCP: true,
		}
		gw, instClient, _ := startTestMCPCredentialServer(t, proxy, ca)
		instClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

		started := time.Now()
		resp, err := instClient.Post(gw.URL+"/mcp/"+mcpID, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		elapsed := time.Since(started)
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("redirect status = %d, want 502 (body=%q)", resp.StatusCode, string(body))
		}
		if elapsed > 500*time.Millisecond {
			t.Fatalf("redirect rejection waited %v for slow redirect body, expected immediate close", elapsed)
		}
		if loc := resp.Header.Get("Location"); loc != "" {
			t.Fatalf("upstream Location leaked to instance: %q", loc)
		}
		if strings.Contains(logBuf.String(), redirectTarget) {
			t.Fatalf("redirect Location leaked to logs: %s", logBuf.String())
		}
		deadline := time.Now().Add(2 * time.Second)
		for len(sink.snapshot()) < 1 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		events := sink.snapshot()
		if len(events) != 1 || events[0].Status != domain.MCPProxyStatusUpstreamError || events[0].ErrorClass != domain.MCPProxyErrorUpstreamHTTP {
			t.Fatalf("unexpected redirect audit events: %+v", events)
		}
	})

	t.Run("enforces ResponseHeaderTimeout on stalled upstream while keeping established SSE streams alive", func(t *testing.T) {
		const hdrTimeout = 150 * time.Millisecond
		releaseStall := make(chan struct{})
		upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/stall":
				select {
				case <-releaseStall:
				case <-r.Context().Done():
				}
			case "/long-sse":
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "event: endpoint\ndata: /messages?sid=1\n\n")
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				// 等待超过 ResponseHeaderTimeout 后再发消息，确认已建立的 SSE 长连接不受 ResponseHeaderTimeout 截断。
				time.Sleep(hdrTimeout + 100*time.Millisecond)
				_, _ = io.WriteString(w, "event: message\ndata: alive-after-header-timeout\n\n")
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
			}
		}))
		defer func() {
			close(releaseStall)
			upstream.Close()
		}()
		baseTr := upstream.Client().Transport.(*http.Transport).Clone()
		baseTr.ResponseHeaderTimeout = hdrTimeout

		mcpStallID := ids.New(ids.MCPServer)
		mcpSSEID := ids.New(ids.MCPServer)
		sink := &fakeMCPUsageSink{}
		proxy := &CredentialProxy{
			Logger: slog.New(slog.DiscardHandler),
			MCPProxy: fakeMCPProxyResolver{fn: func(_ context.Context, _, _, id string) (MCPUpstream, error) {
				if id == mcpSSEID {
					u, _ := url.Parse(upstream.URL + "/long-sse")
					return MCPUpstream{
						TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
						MCPServerID: id, MCPServerName: "sse", Transport: "sse", BaseURL: u,
					}, nil
				}
				u, _ := url.Parse(upstream.URL + "/stall")
				return MCPUpstream{
					TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
					MCPServerID: id, MCPServerName: "stall", Transport: "streamable_http", BaseURL: u,
				}, nil
			}},
			MCPUsage:         sink,
			MCPTransport:     baseTr,
			AllowLoopbackMCP: true,
		}
		gw, instClient, _ := startTestMCPCredentialServer(t, proxy, ca)

		respStall, err := instClient.Post(gw.URL+"/mcp/"+mcpStallID, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		_ = respStall.Body.Close()
		if respStall.StatusCode != http.StatusGatewayTimeout {
			t.Fatalf("stalled headers status = %d, want 504", respStall.StatusCode)
		}

		respSSE, err := instClient.Get(gw.URL + "/mcp/" + mcpSSEID)
		if err != nil {
			t.Fatal(err)
		}
		sseBody, err := io.ReadAll(respSSE.Body)
		_ = respSSE.Body.Close()
		if err != nil || respSSE.StatusCode != http.StatusOK || !strings.Contains(string(sseBody), "alive-after-header-timeout") {
			t.Fatalf("long-lived SSE stream failed: status=%d err=%v body=%q", respSSE.StatusCode, err, string(sseBody))
		}

		deadline := time.Now().Add(2 * time.Second)
		for len(sink.snapshot()) < 2 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		events := sink.snapshot()
		if len(events) < 2 || events[0].Status != domain.MCPProxyStatusFailed || events[0].ErrorClass != domain.MCPProxyErrorTimeout || events[0].StatusCode != http.StatusGatewayTimeout {
			t.Fatalf("expected timeout audit for stalled upstream, got %+v", events)
		}
	})

	t.Run("audits upstream mid-stream truncation as upstream_error instead of client_aborted", func(t *testing.T) {
		upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("upstream ResponseWriter does not implement http.Hijacker")
				return
			}
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 40\r\n\r\n12345")
			_ = rw.Flush()
			_ = conn.Close()
		}))
		defer upstream.Close()
		upURL, _ := url.Parse(upstream.URL + "/mcp")

		mcpID := ids.New(ids.MCPServer)
		sink := &fakeMCPUsageSink{}
		proxy := &CredentialProxy{
			Logger: slog.New(slog.DiscardHandler),
			MCPProxy: fakeMCPProxyResolver{fn: func(_ context.Context, _, _, id string) (MCPUpstream, error) {
				return MCPUpstream{
					TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
					MCPServerID: id, MCPServerName: "trunc", Transport: "streamable_http", BaseURL: upURL,
				}, nil
			}},
			MCPUsage:         sink,
			MCPTransport:     upstream.Client().Transport,
			AllowLoopbackMCP: true,
		}
		gw, instClient, _ := startTestMCPCredentialServer(t, proxy, ca)

		resp, err := instClient.Post(gw.URL+"/mcp/"+mcpID, "application/json", strings.NewReader(`{}`))
		if err == nil {
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
		}

		deadline := time.Now().Add(2 * time.Second)
		for len(sink.snapshot()) < 1 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		events := sink.snapshot()
		if len(events) != 1 {
			t.Fatalf("expected 1 audit event, got %d", len(events))
		}
		if events[0].Status != domain.MCPProxyStatusUpstreamError || events[0].ErrorClass != domain.MCPProxyErrorUpstreamUnreachable {
			t.Fatalf("upstream mid-stream truncation misclassified as %+v (want upstream_error/upstream_unreachable)", events[0])
		}
	})

	t.Run("preserves escaped percent sequences and consecutive slashes in SSE endpoint round-trip", func(t *testing.T) {
		var mu sync.Mutex
		var gotEscapedPaths []string
		upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/sse-esc":
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "event: endpoint\ndata: /messages/acct%3A42?sid=1\n\n")
			case "/sse-dbl":
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "event: endpoint\ndata: /messages/region//session?sid=2\n\n")
			default:
				mu.Lock()
				gotEscapedPaths = append(gotEscapedPaths, r.URL.EscapedPath()+"?"+r.URL.RawQuery)
				mu.Unlock()
				w.WriteHeader(http.StatusAccepted)
			}
		}))
		defer upstream.Close()
		mcpEscID := ids.New(ids.MCPServer)
		mcpDblID := ids.New(ids.MCPServer)
		proxy := &CredentialProxy{
			Logger: slog.New(slog.DiscardHandler),
			MCPProxy: fakeMCPProxyResolver{fn: func(_ context.Context, _, _, id string) (MCPUpstream, error) {
				p := "/sse-esc"
				if id == mcpDblID {
					p = "/sse-dbl"
				}
				u, _ := url.Parse(upstream.URL + p)
				return MCPUpstream{
					TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
					MCPServerID: id, MCPServerName: "sse-raw", Transport: "sse", BaseURL: u,
				}, nil
			}},
			MCPTransport:     upstream.Client().Transport,
			AllowLoopbackMCP: true,
		}
		gw, instClient, _ := startTestMCPCredentialServer(t, proxy, ca)

		roundTrip := func(id, wantUpstream string) {
			t.Helper()
			resp, err := instClient.Get(gw.URL + "/mcp/" + id)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			var ep string
			for _, ln := range strings.Split(string(body), "\n") {
				if strings.HasPrefix(ln, "data: /mcp/"+id+"/__ep/") {
					ep = strings.TrimPrefix(ln, "data: ")
				}
			}
			if ep == "" {
				t.Fatalf("missing rewritten endpoint for %s: %q", id, string(body))
			}
			postResp, err := instClient.Post(gw.URL+ep, "application/json", strings.NewReader(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			_ = postResp.Body.Close()
			if postResp.StatusCode != http.StatusAccepted {
				t.Fatalf("POST %s status = %d, want 202", ep, postResp.StatusCode)
			}
			mu.Lock()
			got := gotEscapedPaths[len(gotEscapedPaths)-1]
			mu.Unlock()
			if got != wantUpstream {
				t.Fatalf("upstream received %q, want verbatim %q", got, wantUpstream)
			}
		}
		roundTrip(mcpEscID, "/messages/acct%3A42?sid=1")
		roundTrip(mcpDblID, "/messages/region//session?sid=2")
	})

	t.Run("runtimeagent loopback round-trip preserves semicolon SSE query and streamable_http escaped paths", func(t *testing.T) {
		var mu sync.Mutex
		var gotUpstreamTargets []string
		var upstreamHost string
		upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				switch r.URL.Path {
				case "/api/sse":
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, "event: endpoint\ndata: /messages?session=part1;part2&v=1\n\n")
					return
				case "/api/sse-host-empty":
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, "event: endpoint\ndata: //"+upstreamHost+"?sid=7\n\n")
					return
				case "/api/sse-query-only":
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, "event: endpoint\ndata: ?sid=8\n\n")
					return
				}
			}
			target := r.URL.EscapedPath()
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			mu.Lock()
			gotUpstreamTargets = append(gotUpstreamTargets, target)
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
		}))
		defer upstream.Close()
		upstreamHost = strings.TrimPrefix(upstream.URL, "https://")

		mcpSemiID := ids.New(ids.MCPServer)
		mcpHostEmptyID := ids.New(ids.MCPServer)
		mcpQueryOnlyID := ids.New(ids.MCPServer)
		mcpHTTPSubID := ids.New(ids.MCPServer)
		mcpHTTPPct2FID := ids.New(ids.MCPServer)
		proxy := &CredentialProxy{
			Logger: slog.New(slog.DiscardHandler),
			MCPProxy: fakeMCPProxyResolver{fn: func(_ context.Context, _, _, id string) (MCPUpstream, error) {
				var rawURL, transport string
				switch id {
				case mcpSemiID:
					rawURL, transport = upstream.URL+"/api/sse", "sse"
				case mcpHostEmptyID:
					rawURL, transport = upstream.URL+"/api/sse-host-empty", "sse"
				case mcpQueryOnlyID:
					rawURL, transport = upstream.URL+"/api/sse-query-only", "sse"
				case mcpHTTPSubID:
					rawURL, transport = upstream.URL+"/region%3A42/mcp", "streamable_http"
				case mcpHTTPPct2FID:
					rawURL, transport = upstream.URL+"/region%3A42%2F", "streamable_http"
				default:
					return MCPUpstream{}, ErrCredentialDenied
				}
				u, _ := url.Parse(rawURL)
				return MCPUpstream{
					TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
					MCPServerID: id, MCPServerName: "rt-roundtrip", Transport: transport, BaseURL: u,
				}, nil
			}},
			MCPTransport:     upstream.Client().Transport,
			AllowLoopbackMCP: true,
		}
		gwServer := httptest.NewUnstartedServer(proxy)
		gwCert, err := ca.IssueServer([]string{"credentials.test"}, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		gwServer.TLS = &tls.Config{
			Certificates: []tls.Certificate{gwCert},
			ClientAuth:   tls.RequireAndVerifyClientCert,
			ClientCAs:    ca.Pool(),
		}
		gwServer.StartTLS()
		defer gwServer.Close()

		instID := ids.New(ids.Instance)
		instKey, csr, err := pki.NewKeyAndCSR(instID)
		if err != nil {
			t.Fatal(err)
		}
		instLeaf, err := ca.SignInstance(csr, instID, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		idDir := t.TempDir()
		keyDER, err := x509.MarshalECPrivateKey(instKey)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(idDir, "instance.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: instLeaf.Raw}), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(idDir, "instance-key.pem"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(idDir, "ca.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Certificate().Raw}), 0o600); err != nil {
			t.Fatal(err)
		}
		ident, err := runtimeagent.LoadOrEnrollIdentity(context.Background(), runtimeagent.IdentityConfig{
			InstanceID: instID, Dir: idDir, Logger: slog.New(slog.DiscardHandler),
		})
		if err != nil {
			t.Fatal(err)
		}
		ph, err := ident.Placeholder()
		if err != nil {
			t.Fatal(err)
		}
		agent, err := runtimeagent.New(runtimeagent.Config{
			ForwardAddr: "127.0.0.1:0", ControlAddr: "127.0.0.1:0", RuntimeAddr: "127.0.0.1:1",
			CA: ca.Certificate(), Version: "test", Logger: slog.New(slog.DiscardHandler),
			ModelAddr:            "127.0.0.1:0",
			CredentialEndpoint:   strings.TrimPrefix(gwServer.URL, "https://"),
			CredentialServerName: "credentials.test",
		})
		if err != nil {
			t.Fatal(err)
		}
		agent.SetIdentity(ident)
		if err := agent.Listen(); err != nil {
			t.Fatal(err)
		}
		rtCtx, rtCancel := context.WithCancel(context.Background())
		rtDone := make(chan struct{})
		go func() { _ = agent.Serve(rtCtx); close(rtDone) }()
		defer func() { rtCancel(); <-rtDone }()

		loopback := agent.ModelBaseURL()
		sseViaRuntime := func(id, wantTarget string) {
			t.Helper()
			getReq, _ := http.NewRequest(http.MethodGet, loopback+"/mcp/"+id, nil)
			getReq.Header.Set("Authorization", "Bearer "+ph)
			resp, err := http.DefaultClient.Do(getReq)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET /mcp/%s status=%d", id, resp.StatusCode)
			}
			var ep string
			for _, ln := range strings.Split(string(body), "\n") {
				if strings.HasPrefix(ln, "data: /mcp/"+id+"/__ep/") {
					ep = strings.TrimPrefix(ln, "data: ")
				}
			}
			if ep == "" {
				t.Fatalf("missing rewritten endpoint for %s: %q", id, string(body))
			}
			postReq, _ := http.NewRequest(http.MethodPost, loopback+ep, strings.NewReader(`{"jsonrpc":"2.0","method":"ping"}`))
			postReq.Header.Set("Authorization", "Bearer "+ph)
			postResp, err := http.DefaultClient.Do(postReq)
			if err != nil {
				t.Fatal(err)
			}
			_ = postResp.Body.Close()
			if postResp.StatusCode != http.StatusAccepted {
				t.Fatalf("POST %s via runtimeagent status=%d, want 202", ep, postResp.StatusCode)
			}
			mu.Lock()
			got := gotUpstreamTargets[len(gotUpstreamTargets)-1]
			mu.Unlock()
			if got != wantTarget {
				t.Fatalf("upstream received %q, want %q", got, wantTarget)
			}
		}
		// 1) 带分号的 SSE 查询串经过真实 runtimeagent 回环代理 + mTLS 后必须原样验签并通过。
		sseViaRuntime(mcpSemiID, "/messages?session=part1;part2&v=1")
		// 2) 同源带主机但无路径的 //host?sid=7 必须签至 /?sid=7，而非基址路径。
		sseViaRuntime(mcpHostEmptyID, "/?sid=7")
		// 3) 仅含查询串的 ?sid=8 保留基址路径。
		sseViaRuntime(mcpQueryOnlyID, "/api/sse-query-only?sid=8")
		// 4) Streamable HTTP 子路径必须同时保留基址与子路径中的转义形式（%3A）。
		httpReq, _ := http.NewRequest(http.MethodPost, loopback+"/mcp/"+mcpHTTPSubID+"/items/acct%3A42?k=1", strings.NewReader(`{}`))
		httpReq.Header.Set("Authorization", "Bearer "+ph)
		httpResp, err := http.DefaultClient.Do(httpReq)
		if err != nil {
			t.Fatal(err)
		}
		_ = httpResp.Body.Close()
		if httpResp.StatusCode != http.StatusAccepted {
			t.Fatalf("streamable_http subpath status=%d, want 202", httpResp.StatusCode)
		}
		mu.Lock()
		gotHTTP := gotUpstreamTargets[len(gotUpstreamTargets)-1]
		mu.Unlock()
		if gotHTTP != "/region%3A42/mcp/items/acct%3A42?k=1" {
			t.Fatalf("streamable_http subpath upstream received %q, want %q", gotHTTP, "/region%3A42/mcp/items/acct%3A42?k=1")
		}
		// 5) 基址以转义 %2F 结尾时（/region%3A42%2F）拼接子路径不得丢失任何转义形式。
		pct2fReq, _ := http.NewRequest(http.MethodPost, loopback+"/mcp/"+mcpHTTPPct2FID+"/acct%3A42?k=2", strings.NewReader(`{}`))
		pct2fReq.Header.Set("Authorization", "Bearer "+ph)
		pct2fResp, err := http.DefaultClient.Do(pct2fReq)
		if err != nil {
			t.Fatal(err)
		}
		_ = pct2fResp.Body.Close()
		if pct2fResp.StatusCode != http.StatusAccepted {
			t.Fatalf("streamable_http trailing %%2F subpath status=%d, want 202", pct2fResp.StatusCode)
		}
		mu.Lock()
		gotPct2F := gotUpstreamTargets[len(gotUpstreamTargets)-1]
		mu.Unlock()
		if gotPct2F != "/region%3A42%2F/acct%3A42?k=2" {
			t.Fatalf("streamable_http trailing %%2F upstream received %q, want %q", gotPct2F, "/region%3A42%2F/acct%3A42?k=2")
		}
	})

	t.Run("connectivity probe distinguishes EOF vs truncated vs oversized at 64 KiB boundary", func(t *testing.T) {
		const declaredLen = 66048
		upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("response writer not hijackable")
				return
			}
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			switch r.URL.Path {
			case "/exact-64k":
				_, _ = io.WriteString(rw, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 65536\r\nConnection: close\r\n\r\n")
				_, _ = rw.Write(bytes.Repeat([]byte("a"), 65536))
				_ = rw.Flush()
			case "/trunc-65535", "/trunc-65536", "/trunc-65537":
				n, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/trunc-"))
				_, _ = io.WriteString(rw, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: "+strconv.Itoa(declaredLen)+"\r\nConnection: close\r\n\r\n")
				_, _ = rw.Write(bytes.Repeat([]byte("a"), n))
				_ = rw.Flush()
			}
		}))
		defer upstream.Close()

		proxy := &CredentialProxy{
			Logger:           slog.New(slog.DiscardHandler),
			MCPTransport:     upstream.Client().Transport,
			AllowLoopbackMCP: true,
		}
		cases := []struct {
			path    string
			wantOK  bool
			wantErr string
		}{
			{path: "/exact-64k", wantOK: true, wantErr: ""},
			{path: "/trunc-65535", wantOK: false, wantErr: domain.MCPProxyErrorUpstreamUnreachable},
			{path: "/trunc-65536", wantOK: false, wantErr: domain.MCPProxyErrorUpstreamUnreachable},
			{path: "/trunc-65537", wantOK: false, wantErr: domain.MCPProxyErrorUpstreamHTTP},
		}
		for _, tc := range cases {
			u, _ := url.Parse(upstream.URL + tc.path)
			res := proxy.probeMCPServer(context.Background(), MCPUpstream{Transport: "streamable_http", BaseURL: u})
			if res.OK != tc.wantOK || res.ErrorClass != tc.wantErr {
				t.Fatalf("probe %s: got ok=%v err=%q, want ok=%v err=%q", tc.path, res.OK, res.ErrorClass, tc.wantOK, tc.wantErr)
			}
		}
	})
}

// TestMCPProxyStripsUpgradeAndCloses101 覆盖线程 3 C1：
//  1. 实例请求携带 Connection: Upgrade 与 Upgrade: websocket 时，Gateway 必须在 Rewrite 中剥离，绝不透传给远程 MCP 上游；
//  2. 上游强行返回 101 Switching Protocols 时，Gateway 必须返回 502 并立即关闭上游底层连接（服务端读取到 EOF，零 Socket/FD 泄漏）。
func TestMCPProxyStripsUpgradeAndCloses101(t *testing.T) {
	var (
		mu             sync.Mutex
		gotConnHeader  string
		gotUpgrHeader  string
		upstreamClosed = make(chan struct{})
	)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotConnHeader = r.Header.Get("Connection")
		gotUpgrHeader = r.Header.Get("Upgrade")
		mu.Unlock()
		if r.URL.Path == "/upgrade-101" {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("response writer not hijackable")
				return
			}
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			_, _ = io.WriteString(rw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
			_ = rw.Flush()
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			var buf [1]byte
			_, _ = conn.Read(buf[:])
			close(upstreamClosed)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	ca, _, _, err := pki.GenerateCA("test-ca", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	uStrip, _ := url.Parse(upstream.URL + "/mcp")
	u101, _ := url.Parse(upstream.URL + "/upgrade-101")
	mcpStripID := ids.New(ids.MCPServer)
	mcp101ID := ids.New(ids.MCPServer)
	sink := &fakeMCPUsageSink{}
	proxy := &CredentialProxy{
		Logger:           slog.New(slog.DiscardHandler),
		MCPTransport:     upstream.Client().Transport,
		AllowLoopbackMCP: true,
		MCPUsage:         sink,
		MCPProxy: fakeMCPProxyResolver{fn: func(_ context.Context, _, _, mcpID string) (MCPUpstream, error) {
			switch mcpID {
			case mcpStripID:
				return MCPUpstream{
					TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
					MCPServerID: mcpStripID, MCPServerName: "strip", Transport: "streamable_http", BaseURL: uStrip,
				}, nil
			case mcp101ID:
				return MCPUpstream{
					TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
					MCPServerID: mcp101ID, MCPServerName: "upgr101", Transport: "streamable_http", BaseURL: u101,
				}, nil
			default:
				return MCPUpstream{}, ErrMCPServerNotFound
			}
		}},
	}
	gw, client, _ := startTestMCPCredentialServer(t, proxy, ca)

	// 1) 剥离客户端 Connection: Upgrade 与 Upgrade: websocket 头。
	req1, err := http.NewRequestWithContext(context.Background(), http.MethodPost, gw.URL+"/mcp/"+mcpStripID, strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	req1.Header.Set("Connection", "Upgrade")
	req1.Header.Set("Upgrade", "websocket")
	resp1, err := client.Do(req1)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("strip-upgrade request status=%d, want 200", resp1.StatusCode)
	}
	mu.Lock()
	cHdr, uHdr := gotConnHeader, gotUpgrHeader
	mu.Unlock()
	if strings.Contains(strings.ToLower(cHdr), "upgrade") || uHdr != "" {
		t.Fatalf("Gateway forwarded protocol upgrade headers: Connection=%q Upgrade=%q", cHdr, uHdr)
	}

	// 2) 上游强行返回 101 Switching Protocols：返回 502 并立即关闭底层连接。
	req2, err := http.NewRequestWithContext(context.Background(), http.MethodPost, gw.URL+"/mcp/"+mcp101ID, strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusBadGateway {
		t.Fatalf("upstream 101 response status=%d, want 502", resp2.StatusCode)
	}
	select {
	case <-upstreamClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("Gateway leaked upstream 101 TLS connection without closing resp.Body")
	}
	events := sink.snapshot()
	if len(events) != 2 || events[1].StatusCode != http.StatusBadGateway || events[1].ErrorClass != "upstream_http" {
		t.Fatalf("unexpected usage events after 101 rejection: %+v", events)
	}
}

// TestMCPProbeRejects101AndFiltersHopByHopAndPrivateHosts 覆盖第二轮线程 3 的全部 3 项发现：
//  1. probeMCPServer（POST /internal/mcp-proxy/test）遇到上游返回 101 Switching Protocols 时不读取脱离 ctx 的 Body、立即返回 upstream_http 并关闭底层 TLS 连接；
//  2. 配置的 remote.headers 中若混入 Connection / Upgrade 等逐跳头，保存校验拒绝，且 Gateway 在 /mcp/ 与 :test 两侧均兜底过滤；
//  3. validRemoteURL / checkMCPURL / egress.IsPrivateHost 对 localhost、*.localhost、旧式数字 IPv4（127.1、10.1、0x0a000001、167772161）及全角 Unicode 私有地址保持一致拒绝。
func TestMCPProbeRejects101AndFiltersHopByHopAndPrivateHosts(t *testing.T) {
	var (
		mu             sync.Mutex
		gotConnHeader  string
		gotUpgrHeader  string
		gotCustom      string
		upstreamClosed = make(chan struct{})
	)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotConnHeader = r.Header.Get("Connection")
		gotUpgrHeader = r.Header.Get("Upgrade")
		gotCustom = r.Header.Get("X-Safe-Header")
		mu.Unlock()
		if r.URL.Path == "/probe-101" {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("response writer not hijackable")
				return
			}
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			_, _ = io.WriteString(rw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
			_ = rw.Flush()
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			var buf [1]byte
			_, _ = conn.Read(buf[:])
			close(upstreamClosed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer upstream.Close()

	ca, _, _, err := pki.GenerateCA("test-ca-probe", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	u101, _ := url.Parse(upstream.URL + "/probe-101")
	uHeaders, _ := url.Parse(upstream.URL + "/probe-headers")
	mcp101ID := ids.New(ids.MCPServer)
	mcpHdrID := ids.New(ids.MCPServer)
	badHeaders := []MCPHeader{
		{Name: "Connection", Value: "Upgrade"},
		{Name: "Upgrade", Value: "websocket"},
		{Name: "Proxy-Authorization", Value: "Basic leak"},
		{Name: "X-Safe-Header", Value: "ok-val"},
	}
	proxy := &CredentialProxy{
		Logger:           slog.New(slog.DiscardHandler),
		MCPTransport:     upstream.Client().Transport,
		AllowLoopbackMCP: true,
		MCPProxy: fakeMCPProxyResolver{fn: func(_ context.Context, _, _, mcpID string) (MCPUpstream, error) {
			if mcpID == mcpHdrID {
				return MCPUpstream{
					TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
					MCPServerID: mcpHdrID, MCPServerName: "hdrs", Transport: "streamable_http",
					BaseURL: uHeaders, Headers: badHeaders,
				}, nil
			}
			return MCPUpstream{}, ErrMCPServerNotFound
		}},
		MCPProber: fakeMCPProbeResolver{fn: func(_ context.Context, _, mcpID string) (MCPUpstream, error) {
			switch mcpID {
			case mcp101ID:
				return MCPUpstream{
					TenantID: "tnt_1", MCPServerID: mcp101ID, MCPServerName: "p101",
					Transport: "streamable_http", BaseURL: u101, Headers: badHeaders,
				}, nil
			case mcpHdrID:
				return MCPUpstream{
					TenantID: "tnt_1", MCPServerID: mcpHdrID, MCPServerName: "hdrs",
					Transport: "streamable_http", BaseURL: uHeaders, Headers: badHeaders,
				}, nil
			default:
				return MCPUpstream{}, ErrMCPServerNotFound
			}
		}},
	}
	gw, instClient, cpClient := startTestMCPCredentialServer(t, proxy, ca)

	// 1) probeMCPServer 收到上游 101 Switching Protocols：必须在 <2s 内返回 200 {ok:false, error_class:"upstream_http", status_code:101} 且关闭底层连接。
	probe101Body, _ := json.Marshal(MCPProbeRequest{TenantID: "tnt_1", MCPServerID: mcp101ID})
	pCtx, pCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer pCancel()
	req101, err := http.NewRequestWithContext(pCtx, http.MethodPost, gw.URL+MCPProxyTestPath, bytes.NewReader(probe101Body))
	if err != nil {
		t.Fatal(err)
	}
	resp101, err := cpClient.Do(req101)
	if err != nil {
		t.Fatalf("probe 101 must return promptly without hanging: %v", err)
	}
	var res101 MCPProbeResult
	if err := json.NewDecoder(resp101.Body).Decode(&res101); err != nil {
		_ = resp101.Body.Close()
		t.Fatal(err)
	}
	_ = resp101.Body.Close()
	if resp101.StatusCode != http.StatusOK || res101.OK || res101.ErrorClass != domain.MCPProxyErrorUpstreamHTTP || res101.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("probe 101 result = (http %d) %+v, want http 200 ok=false upstream_http 101", resp101.StatusCode, res101)
	}
	select {
	case <-upstreamClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("probeMCPServer leaked upstream 101 TLS socket without closing resp.Body")
	}

	// 2) 配置的 up.Headers 中即使包含 Connection / Upgrade，经 /mcp/ 与 :test 转发时均不得发往上流。
	reqHdr, err := http.NewRequestWithContext(context.Background(), http.MethodPost, gw.URL+"/mcp/"+mcpHdrID, strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	respHdr, err := instClient.Do(reqHdr)
	if err != nil {
		t.Fatal(err)
	}
	_ = respHdr.Body.Close()
	mu.Lock()
	cH, uH, sH := gotConnHeader, gotUpgrHeader, gotCustom
	mu.Unlock()
	if strings.Contains(strings.ToLower(cH), "upgrade") || uH != "" || sH != "ok-val" {
		t.Fatalf("serveMCPProxy forwarded configured upgrade headers: Connection=%q Upgrade=%q X-Safe-Header=%q", cH, uH, sH)
	}
	// 保存期校验同样拒绝逐跳 / 升级保留头。
	for _, bad := range []string{"Connection", "Upgrade", "Transfer-Encoding", "Host", "Proxy-Authorization"} {
		cfg := domain.MCPConfig{Remote: &domain.MCPRemote{
			URL: "https://mcp.example.com/v1", Transport: "streamable_http",
			Headers: []domain.MCPValue{{Name: bad, Value: "x"}},
		}}
		if err := cfg.Validate("remote"); err == nil {
			t.Fatalf("MCPConfig.Validate accepted forbidden hop-by-hop header %q", bad)
		}
	}

	// 3) 保存期 validRemoteURL 与运行期 checkMCPURL 对 localhost、旧式数字 IPv4 与全角 Unicode 私有地址保持一致拒绝。
	prodProxy := &CredentialProxy{AllowLoopbackMCP: false}
	privateURLs := []string{
		"https://localhost/mcp",
		"https://foo.localhost/mcp",
		"https://127.1/mcp",
		"https://0x7f000001/mcp",
		"https://10.1/mcp",
		"https://167772161/mcp",
		"https://0x0a000001/mcp",
		"https://１０.０.０.１/mcp",
	}
	for _, raw := range privateURLs {
		cfg := domain.MCPConfig{Remote: &domain.MCPRemote{URL: raw, Transport: "streamable_http"}}
		if err := cfg.Validate("remote"); err == nil {
			t.Fatalf("MCPConfig.Validate accepted private/loopback URL %q", raw)
		}
		u, perr := url.Parse(raw)
		if perr != nil {
			t.Fatalf("parse %q: %v", raw, perr)
		}
		if err := prodProxy.checkMCPURL(u); !errors.Is(err, egress.ErrForbiddenDestination) {
			t.Fatalf("checkMCPURL(%q) = %v, want ErrForbiddenDestination", raw, err)
		}
	}
}
