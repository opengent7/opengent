package native

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestJoinEndpointVersionedVsLegacy(t *testing.T) {
	cases := []struct {
		name    string
		base    string
		style   string
		proto   wire.Protocol
		path    string
		wantURL string
	}{
		{"versioned_v1_chat", "https://api.openai.com/v1", domain.GatewayPathStyleVersioned, wire.Chat, "v1/chat/completions", "https://api.openai.com/v1/chat/completions"},
		{"versioned_paas_v4_chat", "https://open.bigmodel.cn/api/paas/v4", domain.GatewayPathStyleVersioned, wire.Chat, "v1/chat/completions", "https://open.bigmodel.cn/api/paas/v4/chat/completions"},
		{"versioned_ark_v3_chat", "https://ark.cn-beijing.volces.com/api/v3", domain.GatewayPathStyleVersioned, wire.Chat, "v1/chat/completions", "https://ark.cn-beijing.volces.com/api/v3/chat/completions"},
		{"versioned_gemini_openai", "https://generativelanguage.googleapis.com/v1beta/openai", domain.GatewayPathStyleVersioned, wire.Chat, "v1/chat/completions", "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions"},
		{"versioned_bare_chat", "https://relay.example.com", domain.GatewayPathStyleVersioned, wire.Chat, "v1/chat/completions", "https://relay.example.com/v1/chat/completions"},
		{"versioned_v1_responses", "https://relay.example.com/v1", domain.GatewayPathStyleVersioned, wire.Responses, "v1/responses", "https://relay.example.com/v1/responses"},
		{"versioned_anthropic_root", "https://tokenrhythm.studio", domain.GatewayPathStyleVersioned, wire.Anthropic, "v1/messages", "https://tokenrhythm.studio/v1/messages"},
		{"versioned_anthropic_v1", "https://tokenrhythm.studio/v1", domain.GatewayPathStyleVersioned, wire.Anthropic, "v1/messages", "https://tokenrhythm.studio/v1/messages"},
		{"legacy_v1_dedup", "https://relay.example.com/v1", "", wire.Chat, "v1/chat/completions", "https://relay.example.com/v1/chat/completions"},
		{"legacy_root", "https://api.anthropic.com", "", wire.Anthropic, "v1/messages", "https://api.anthropic.com/v1/messages"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u, err := url.Parse(tc.base)
			if err != nil {
				t.Fatal(err)
			}
			got, ok := joinEndpoint(u, tc.proto, tc.style, tc.path, "")
			if !ok {
				t.Fatalf("joinEndpoint returned ok=false")
			}
			if got.String() != tc.wantURL {
				t.Fatalf("got %q, want %q", got.String(), tc.wantURL)
			}
		})
	}
}

func TestAuthHeaderBothVsDefault(t *testing.T) {
	u, _ := url.Parse("https://relay.example.com")
	official, _ := url.Parse("https://api.anthropic.com")

	// Empty header preserves existing single-header behavior for Anthropic.
	h := http.Header{}
	_ = setAuth(h, modelgateway.Upstream{BaseURL: u, Protocol: wire.Anthropic, Credential: modelgateway.Credential{Value: "sk-test"}})
	if h.Get("x-api-key") != "sk-test" || h.Get("Authorization") != "" {
		t.Fatalf("default anthropic headers = %v", h)
	}

	// Explicit "both" sends both x-api-key and Bearer on non-official relays.
	h2 := http.Header{}
	_ = setAuth(h2, modelgateway.Upstream{BaseURL: u, Protocol: wire.Anthropic, Credential: modelgateway.Credential{Value: "sk-test", Header: HeaderBoth}})
	if h2.Get("x-api-key") != "sk-test" || h2.Get("Authorization") != "Bearer sk-test" {
		t.Fatalf("both relay headers = %v", h2)
	}

	// Official api.anthropic.com never gets dual auth even if both is requested.
	h3 := http.Header{}
	_ = setAuth(h3, modelgateway.Upstream{BaseURL: official, Protocol: wire.Anthropic, Credential: modelgateway.Credential{Value: "sk-test", Header: HeaderBoth}})
	if h3.Get("x-api-key") != "sk-test" || h3.Get("Authorization") != "" {
		t.Fatalf("official anthropic headers = %v", h3)
	}

	// Magpie parity (P1-1): auth_header=x-api-key applies to Anthropic only; Chat & Responses keep Bearer.
	for _, proto := range []wire.Protocol{wire.Chat, wire.Responses} {
		hNonAnth := http.Header{}
		if err := setAuth(hNonAnth, modelgateway.Upstream{BaseURL: u, Protocol: proto, Credential: modelgateway.Credential{Value: "sk-test", Header: HeaderXAPIKey}}); err != nil {
			t.Fatalf("%s setAuth error: %v", proto, err)
		}
		if hNonAnth.Get("Authorization") != "Bearer sk-test" || hNonAnth.Get("x-api-key") != "" {
			t.Fatalf("%s with x-api-key choice should send Bearer only, got %v", proto, hNonAnth)
		}
	}
}

func TestQuotaExhaustedClassification(t *testing.T) {
	cases := []struct {
		name      string
		code      int
		body      string
		wantQuota bool
	}{
		{"http_402", 402, `{"error":{"message":"payment required"}}`, true},
		{"insufficient_quota_429", 429, `{"error":{"code":"insufficient_quota","message":"You exceeded your current quota"}}`, true},
		{"balance_zh_403", 403, `{"error":{"message":"当前账户余额不足，请充值"}}`, true},
		{"rate_limit_429_not_quota", 429, `{"error":{"type":"rate_limit_error","message":"Too many requests per minute"}}`, false},
		{"server_500_not_quota", 500, `{"error":{"message":"internal error"}}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := classifyBodyError(tc.code, []byte(tc.body), "", nil)
			if e.QuotaExhausted != tc.wantQuota {
				t.Fatalf("QuotaExhausted = %v, want %v (err=%+v)", e.QuotaExhausted, tc.wantQuota, e)
			}
		})
	}
}

func TestFirstTokenTimeoutHoldsPreambleAndFailsOver(t *testing.T) {
	// Server sends SSE headers + preamble event immediately, then stalls before any content delta.
	stallSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude-sonnet\"}}\n\n")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer stallSrv.Close()

	u, _ := url.Parse(stallSrv.URL)
	pl := New(Options{Client: stallSrv.Client()})
	rec := httptest.NewRecorder()
	body := []byte(`{"model":"claude-sonnet","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	res, err := pl.Call(context.Background(), modelgateway.CallRequest{
		Upstream: modelgateway.Upstream{
			BaseURL: u, PathStyle: domain.GatewayPathStyleVersioned, Protocol: wire.Anthropic,
			Model: "claude-sonnet", Credential: modelgateway.Credential{Value: "sk-1"},
		},
		Protocol: wire.Anthropic, Method: http.MethodPost, Path: "v1/messages",
		Body: body, Meta: meter.RequestMeta{Model: "claude-sonnet", Stream: true},
		FirstTokenTimeout: 120 * time.Millisecond,
	}, rec)
	if err == nil || !modelgateway.IsSlowStart(err) {
		t.Fatalf("expected SlowStart error, got res=%+v err=%v", res, err)
	}
	if res.Wrote || rec.Body.Len() != 0 {
		t.Fatalf("expected preamble to be held back on slow start, wrote=%v body=%q", res.Wrote, rec.Body.String())
	}

	// Now verify normal stream flushes preamble + content and records FirstContentAt.
	fastSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_2\",\"model\":\"claude-sonnet\"}}\n\n")
		_, _ = fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n")
		_, _ = fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer fastSrv.Close()

	uFast, _ := url.Parse(fastSrv.URL)
	plFast := New(Options{Client: fastSrv.Client()})
	recFast := httptest.NewRecorder()
	resFast, errFast := plFast.Call(context.Background(), modelgateway.CallRequest{
		Upstream: modelgateway.Upstream{
			BaseURL: uFast, PathStyle: domain.GatewayPathStyleVersioned, Protocol: wire.Anthropic,
			Model: "claude-sonnet", Credential: modelgateway.Credential{Value: "sk-1"},
		},
		Protocol: wire.Anthropic, Method: http.MethodPost, Path: "v1/messages",
		Body: body, Meta: meter.RequestMeta{Model: "claude-sonnet", Stream: true},
		FirstTokenTimeout: 2 * time.Second,
	}, recFast)
	if errFast != nil {
		t.Fatalf("fast stream failed: %v", errFast)
	}
	if !resFast.Wrote || resFast.FirstContentAt.IsZero() {
		t.Fatalf("expected Wrote=true and FirstContentAt set, got %+v", resFast)
	}
	if !strings.Contains(recFast.Body.String(), "message_start") || !strings.Contains(recFast.Body.String(), "hello") {
		t.Fatalf("expected full flushed SSE body, got %q", recFast.Body.String())
	}
}

func TestProbeProtocolSiblingSuggestionAndHTMLRejection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/chat/completions":
			http.NotFound(w, r)
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      "chatcmpl-1",
				"choices": []map[string]any{{"index": 0, "message": map[string]string{"role": "assistant", "content": "hi"}}},
			})
		case "/v1/messages":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html><body>SECRET_INTERNAL_BANNER</body></html>"))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
			_, _ = w.Write([]byte(`{"error":{"message":"SECRET_ERR_DETAIL"}}`))
		}
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	pl := New(Options{Client: srv.Client()})

	// Bare URL succeeds directly via /v1/chat/completions; Anthropic /v1 gets 404 on /v1/messages when
	// only custom path or root works, and HTML 200 is rejected.
	chatRes := pl.ProbeProtocol(context.Background(), modelgateway.Upstream{
		BaseURL: u, PathStyle: domain.GatewayPathStyleVersioned, Protocol: wire.Chat,
		Credential: modelgateway.Credential{Value: "sk-1"},
	}, "gpt-4o-mini")
	if !chatRes.OK || chatRes.SuggestedBaseURL == "" {
		t.Fatalf("expected chat probe to succeed, got %+v", chatRes)
	}

	// HTML 200 on Anthropic must be rejected and never echo HTML content.
	anthRes := pl.ProbeProtocol(context.Background(), modelgateway.Upstream{
		BaseURL: u, PathStyle: domain.GatewayPathStyleVersioned, Protocol: wire.Anthropic,
		Credential: modelgateway.Credential{Value: "sk-1"},
	}, "claude-3-5-haiku-latest")
	if anthRes.OK || anthRes.LatencyMS != 0 || strings.Contains(anthRes.ErrorClass, "SECRET") {
		t.Fatalf("expected HTML 200 rejection without latency/body echo, got %+v", anthRes)
	}

	// 405 on Responses must fail cleanly without latency or body echo.
	respRes := pl.ProbeProtocol(context.Background(), modelgateway.Upstream{
		BaseURL: u, PathStyle: domain.GatewayPathStyleVersioned, Protocol: wire.Responses,
		Credential: modelgateway.Credential{Value: "sk-1"},
	}, "gpt-4o-mini")
	if respRes.OK || respRes.StatusCode != http.StatusMethodNotAllowed || respRes.LatencyMS != 0 || errors.Is(nil, nil) && strings.Contains(respRes.ErrorClass, "SECRET") {
		t.Fatalf("expected sanitized 405 failure, got %+v", respRes)
	}
}

func TestLooksLikeProtocolReplyRejectsBareIDAndAcceptsValidShapes(t *testing.T) {
	if looksLikeProtocolReply(wire.Chat, []byte(`{"id":"not-a-chat-reply"}`)) {
		t.Fatal("chat must reject bare id without choices/object")
	}
	if looksLikeProtocolReply(wire.Responses, []byte(`{"id":"r1","status":"ok"}`)) {
		t.Fatal("responses must reject bare id/status without output/object")
	}
	if looksLikeProtocolReply(wire.Anthropic, []byte(`{"id":"m1","type":"error","error":{"message":"bad"}}`)) {
		t.Fatal("anthropic must reject error envelope")
	}
	if !looksLikeProtocolReply(wire.Chat, []byte(`{"id":"c1","choices":[]}`)) {
		t.Fatal("chat must accept choices array")
	}
	if !looksLikeProtocolReply(wire.Responses, []byte(`{"id":"r1","object":"response","output":[]}`)) {
		t.Fatal("responses must accept output array / object=response")
	}
	if !looksLikeProtocolReply(wire.Anthropic, []byte(`{"id":"m1","type":"message","role":"assistant","content":[]}`)) {
		t.Fatal("anthropic must accept type=message")
	}
}

func TestFirstTokenGateFragmentedSSEAndPreambleOnlyEOF(t *testing.T) {
	// 1. Content delta split across two HTTP flushes must NOT be discarded by mid-stream drain.
	splitSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m_split\",\"model\":\"claude-sonnet\"}}\n\n")
		_, _ = fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_de")
		if fl != nil {
			fl.Flush()
		}
		time.Sleep(20 * time.Millisecond)
		_, _ = fmt.Fprint(w, "lta\",\"text\":\"FRAGMENT_OK\"}}\n\n")
		_, _ = fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		if fl != nil {
			fl.Flush()
		}
	}))
	defer splitSrv.Close()

	uSplit, _ := url.Parse(splitSrv.URL)
	pl := New(Options{Client: splitSrv.Client()})
	rec := httptest.NewRecorder()
	body := []byte(`{"model":"claude-sonnet","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	res, err := pl.Call(context.Background(), modelgateway.CallRequest{
		Upstream: modelgateway.Upstream{
			BaseURL: uSplit, PathStyle: domain.GatewayPathStyleVersioned, Protocol: wire.Anthropic,
			Model: "claude-sonnet", Credential: modelgateway.Credential{Value: "sk-1"},
		},
		Protocol: wire.Anthropic, Method: http.MethodPost, Path: "v1/messages",
		Body: body, Meta: meter.RequestMeta{Model: "claude-sonnet", Stream: true},
		FirstTokenTimeout: 2 * time.Second,
	}, rec)
	if err != nil {
		t.Fatalf("fragmented SSE stream failed: %v", err)
	}
	if !res.Wrote || res.FirstContentAt.IsZero() || !strings.Contains(rec.Body.String(), "FRAGMENT_OK") {
		t.Fatalf("expected fragmented content flushed intact, res=%+v body=%q", res, rec.Body.String())
	}

	// 2. Preamble-only EOF (message_start then clean EOF with no content and no message_stop) must fail over before committing bytes.
	eofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m_eof\",\"model\":\"claude-sonnet\"}}\n\n")
	}))
	defer eofSrv.Close()

	uEOF, _ := url.Parse(eofSrv.URL)
	plEOF := New(Options{Client: eofSrv.Client()})
	recEOF := httptest.NewRecorder()
	resEOF, errEOF := plEOF.Call(context.Background(), modelgateway.CallRequest{
		Upstream: modelgateway.Upstream{
			BaseURL: uEOF, PathStyle: domain.GatewayPathStyleVersioned, Protocol: wire.Anthropic,
			Model: "claude-sonnet", Credential: modelgateway.Credential{Value: "sk-1"},
		},
		Protocol: wire.Anthropic, Method: http.MethodPost, Path: "v1/messages",
		Body: body, Meta: meter.RequestMeta{Model: "claude-sonnet", Stream: true},
		FirstTokenTimeout: 2 * time.Second,
	}, recEOF)
	if errEOF == nil || resEOF.Wrote || recEOF.Body.Len() != 0 {
		t.Fatalf("preamble-only EOF must fail before writing bytes, res=%+v err=%v body=%q", resEOF, errEOF, recEOF.Body.String())
	}
	if !modelgateway.Classify(errEOF).Retryable() {
		t.Fatalf("preamble-only EOF error must be retryable for failover, got class=%q err=%v", modelgateway.Classify(errEOF), errEOF)
	}

	// 3. End-to-end route.Dispatch failover: preamble-only EOF on candidate #1 fails over cleanly to healthy candidate #2.
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w,
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m_ok\",\"model\":\"claude-sonnet\"}}\n\n"+
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"BACKUP_OK\"}}\n\n"+
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		)
	}))
	defer okSrv.Close()
	uOK, _ := url.Parse(okSrv.URL)

	st := route.NewRegistry(route.Options{}).Tenant("tnt_eof_failover")
	recFailover := httptest.NewRecorder()
	cands := []route.Candidate{
		{Member: 0, ProviderID: "p_eof", AccountID: "a1", BackendModel: "claude-sonnet", Protocol: wire.Anthropic, Priority: 0},
		{Member: 1, ProviderID: "p_ok", AccountID: "a2", BackendModel: "claude-sonnet", Protocol: wire.Anthropic, Priority: 1},
	}
	out := st.DispatchWithOptions(context.Background(), cands, route.DispatchOptions{
		Budget: 2, FirstTokenTimeout: 2 * time.Second,
	}, func(ctx context.Context, c route.Candidate, ft time.Duration) (bool, error) {
		target := uEOF
		if c.ProviderID == "p_ok" {
			target = uOK
		}
		res, err := plEOF.Call(ctx, modelgateway.CallRequest{
			Upstream: modelgateway.Upstream{
				BaseURL: target, PathStyle: domain.GatewayPathStyleVersioned, Protocol: wire.Anthropic,
				Model: c.BackendModel, Credential: modelgateway.Credential{Value: "sk-1"},
			},
			Protocol: wire.Anthropic, Method: http.MethodPost, Path: "v1/messages",
			Body: body, Meta: meter.RequestMeta{Model: c.BackendModel, Stream: true},
			FirstTokenTimeout: ft,
		}, recFailover)
		return res.Wrote, err
	})
	if out.Err != nil || out.Tried != 2 || !out.Wrote || !strings.Contains(recFailover.Body.String(), "BACKUP_OK") {
		t.Fatalf("expected clean failover to backup candidate, out=%+v body=%q", out, recFailover.Body.String())
	}

	// 4. Probe reply shape: Responses API with "error": null succeeds; local 3xx redirect (not followed) fails with 302.
	var probeSrv *httptest.Server
	probeSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok/v1/responses":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"resp_1","object":"response","error":null,"output":[]}`))
		case "/redir/v1/responses":
			w.Header().Set("Location", probeSrv.URL+"/ok/v1/responses")
			w.WriteHeader(http.StatusFound)
			_, _ = w.Write([]byte(`{"id":"resp_1","object":"response","output":[]}`))
		}
	}))
	defer probeSrv.Close()
	noRedirClient := probeSrv.Client()
	noRedirClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	plProbe := New(Options{Client: noRedirClient})
	uNullErr, _ := url.Parse(probeSrv.URL + "/ok/v1")
	if pr := plProbe.ProbeProtocol(context.Background(), modelgateway.Upstream{
		BaseURL: uNullErr, PathStyle: domain.GatewayPathStyleVersioned, Protocol: wire.Responses,
		Credential: modelgateway.Credential{Value: "sk-1"},
	}, "gpt-5"); !pr.OK {
		t.Fatalf("Responses reply with error:null must pass protocol probe, got %+v", pr)
	}
	uRedir, _ := url.Parse(probeSrv.URL + "/redir/v1")
	if pr := plProbe.ProbeProtocol(context.Background(), modelgateway.Upstream{
		BaseURL: uRedir, PathStyle: domain.GatewayPathStyleVersioned, Protocol: wire.Responses,
		Credential: modelgateway.Credential{Value: "sk-1"},
	}, "gpt-5"); pr.OK || pr.StatusCode != http.StatusFound {
		t.Fatalf("3xx status must NOT pass protocol probe and must report 302, got %+v", pr)
	}
}

// TestEarlySSEReadFailureFailsOver verifies that an abrupt TCP reset during peekSSEFirstEvent
// (both short first lines and >4 KiB lines, even with FirstTokenTimeout=0, before any byte is
// written to the client) returns a retryable error and fails over cleanly in both passthrough
// and cross-protocol translation paths.
func TestEarlySSEReadFailureFailsOver(t *testing.T) {
	abruptShort := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			return
		}
		// Write valid SSE headers and a malformed/truncated chunk, then close immediately.
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n20\r\ndata: {\"type\":\"incomplete")
		_ = buf.Flush()
		_ = conn.Close()
	}))
	defer abruptShort.Close()

	abruptLong := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			return
		}
		// First line > 4 KiB (exceeds bufio.Reader 4096 buffer -> bufio.ErrBufferFull) and < 64 KiB,
		// then abrupt TCP reset mid-line before '\n'.
		payload := "data: {\"padding\":\"" + strings.Repeat("a", 5000)
		_, _ = fmt.Fprintf(buf, "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n%s", len(payload)+500, payload)
		_ = buf.Flush()
		_ = conn.Close()
	}))
	defer abruptLong.Close()

	cleanEOFIncompleteLong := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		// 5,016-byte incomplete JSON data line followed by '\n' and clean HTTP EOF.
		_, _ = fmt.Fprint(w, "data: {\"padding\":\""+strings.Repeat("a", 4997)+"\n")
	}))
	defer cleanEOFIncompleteLong.Close()

	cleanEOFIncompleteShort := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		// 27-byte incomplete JSON data line with no '\n' and clean HTTP EOF.
		_, _ = fmt.Fprint(w, `data: {"type":"incomplete`)
	}))
	defer cleanEOFIncompleteShort.Close()

	cleanEOFEventOnly := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		// Named SSE event line with zero data before clean HTTP EOF.
		_, _ = fmt.Fprint(w, "event: message_start\n")
	}))
	defer cleanEOFEventOnly.Close()

	cleanEOFTruncatedEvent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		// Truncated event name with no '\n' and zero data before clean HTTP EOF.
		_, _ = fmt.Fprint(w, "event: message_sta")
	}))
	defer cleanEOFTruncatedEvent.Close()

	cleanEOFEmptyData := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		// Blank-line terminated event whose data: field is empty, followed by clean EOF.
		_, _ = fmt.Fprint(w, "event: message_start\ndata:\n\n")
	}))
	defer cleanEOFEmptyData.Close()

	cleanEOFNamedErrorEmptyData := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		// Explicitly named SSE error event whose data: payload is empty.
		_, _ = fmt.Fprint(w, "event: error\ndata:\n\n")
	}))
	defer cleanEOFNamedErrorEmptyData.Close()

	cleanEOFPartialComment := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		// Unterminated comment line followed immediately by clean EOF.
		_, _ = fmt.Fprint(w, ": keepal")
	}))
	defer cleanEOFPartialComment.Close()

	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m2\",\"model\":\"claude-4\",\"usage\":{\"input_tokens\":1}}}\n\n")
		_, _ = fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"RECOVERED\"}}\n\n")
		_, _ = fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		if fl != nil {
			fl.Flush()
		}
	}))
	defer backup.Close()

	uShort, _ := url.Parse(abruptShort.URL)
	uLong, _ := url.Parse(abruptLong.URL)
	uEOFLong, _ := url.Parse(cleanEOFIncompleteLong.URL)
	uEOFShort, _ := url.Parse(cleanEOFIncompleteShort.URL)
	uEOFEventOnly, _ := url.Parse(cleanEOFEventOnly.URL)
	uEOFTruncEvent, _ := url.Parse(cleanEOFTruncatedEvent.URL)
	uEOFEmptyData, _ := url.Parse(cleanEOFEmptyData.URL)
	uEOFNamedErrEmpty, _ := url.Parse(cleanEOFNamedErrorEmptyData.URL)
	uEOFPartialComment, _ := url.Parse(cleanEOFPartialComment.URL)
	uGood, _ := url.Parse(backup.URL)
	pl := New(Options{Client: backup.Client()})

	for _, tc := range []struct {
		name        string
		badURL      *url.URL
		ftTimeout   time.Duration
		clientProto wire.Protocol
		path        string
		body        []byte
	}{
		{
			name:        "passthrough_short",
			badURL:      uShort,
			ftTimeout:   2 * time.Second,
			clientProto: wire.Anthropic,
			path:        "v1/messages",
			body:        []byte(`{"model":"claude-4","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		},
		{
			name:        "translated_short",
			badURL:      uShort,
			ftTimeout:   2 * time.Second,
			clientProto: wire.Chat,
			path:        "v1/chat/completions",
			body:        []byte(`{"model":"claude-4","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		},
		{
			name:        "passthrough_long_line_no_ft_timeout",
			badURL:      uLong,
			ftTimeout:   0,
			clientProto: wire.Anthropic,
			path:        "v1/messages",
			body:        []byte(`{"model":"claude-4","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		},
		{
			name:        "translated_long_line_no_ft_timeout",
			badURL:      uLong,
			ftTimeout:   0,
			clientProto: wire.Chat,
			path:        "v1/chat/completions",
			body:        []byte(`{"model":"claude-4","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		},
		{
			name:        "passthrough_clean_eof_incomplete_long_no_ft_timeout",
			badURL:      uEOFLong,
			ftTimeout:   0,
			clientProto: wire.Anthropic,
			path:        "v1/messages",
			body:        []byte(`{"model":"claude-4","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		},
		{
			name:        "passthrough_clean_eof_incomplete_short_no_ft_timeout",
			badURL:      uEOFShort,
			ftTimeout:   0,
			clientProto: wire.Anthropic,
			path:        "v1/messages",
			body:        []byte(`{"model":"claude-4","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		},
		{
			name:        "passthrough_clean_eof_event_only_no_ft_timeout",
			badURL:      uEOFEventOnly,
			ftTimeout:   0,
			clientProto: wire.Anthropic,
			path:        "v1/messages",
			body:        []byte(`{"model":"claude-4","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		},
		{
			name:        "passthrough_clean_eof_truncated_event_no_ft_timeout",
			badURL:      uEOFTruncEvent,
			ftTimeout:   0,
			clientProto: wire.Anthropic,
			path:        "v1/messages",
			body:        []byte(`{"model":"claude-4","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		},
		{
			name:        "passthrough_clean_eof_empty_data_field_no_ft_timeout",
			badURL:      uEOFEmptyData,
			ftTimeout:   0,
			clientProto: wire.Anthropic,
			path:        "v1/messages",
			body:        []byte(`{"model":"claude-4","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		},
		{
			name:        "passthrough_named_error_empty_data_no_ft_timeout",
			badURL:      uEOFNamedErrEmpty,
			ftTimeout:   0,
			clientProto: wire.Anthropic,
			path:        "v1/messages",
			body:        []byte(`{"model":"claude-4","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		},
		{
			name:        "passthrough_clean_eof_partial_comment_no_ft_timeout",
			badURL:      uEOFPartialComment,
			ftTimeout:   0,
			clientProto: wire.Anthropic,
			path:        "v1/messages",
			body:        []byte(`{"model":"claude-4","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := route.NewRegistry(route.Options{}).Tenant("tnt_early_sse_" + tc.name)
			cands := []route.Candidate{
				{Member: 0, ProviderID: "p_bad", AccountID: "a1", BackendModel: "claude-4"},
				{Member: 1, ProviderID: "p_good", AccountID: "a2", BackendModel: "claude-4"},
			}
			rec := httptest.NewRecorder()
			out := st.DispatchWithOptions(context.Background(), cands, route.DispatchOptions{
				Budget: 2, FirstTokenTimeout: tc.ftTimeout,
			}, func(ctx context.Context, c route.Candidate, ft time.Duration) (bool, error) {
				target := tc.badURL
				if c.ProviderID == "p_good" {
					target = uGood
				}
				res, err := pl.Call(ctx, modelgateway.CallRequest{
					Upstream: modelgateway.Upstream{
						BaseURL: target, PathStyle: domain.GatewayPathStyleVersioned, Protocol: wire.Anthropic,
						Model: c.BackendModel, Credential: modelgateway.Credential{Value: "sk-1"},
					},
					Protocol: tc.clientProto, Method: http.MethodPost, Path: tc.path,
					Body: tc.body, Meta: meter.RequestMeta{Model: c.BackendModel, Stream: true},
					FirstTokenTimeout: ft,
				}, rec)
				return res.Wrote, err
			})
			if out.Err != nil || out.Tried != 2 || !out.Wrote || !strings.Contains(rec.Body.String(), "RECOVERED") {
				t.Fatalf("%s: expected failover to backup candidate, out=%+v body=%q", tc.name, out, rec.Body.String())
			}
		})
	}
}

type chunkedReader struct {
	data  []byte
	chunk int
}

func (r *chunkedReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := min(len(p), r.chunk, len(r.data))
	copy(p[:n], r.data[:n])
	r.data = r.data[n:]
	return n, nil
}

func TestPeekSSEEdgeCases(t *testing.T) {
	// 1. CR-delimited SSE responses (WHATWG SSE §9.2.6) MUST forward intact, complete cleanly,
	// and preserve exact usage metering both without and with FirstTokenTimeout.
	crBody := strings.ReplaceAll(responsesSSE, "\n", "\r")
	crSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, crBody)
	}))
	defer crSrv.Close()
	crURL, _ := url.Parse(crSrv.URL)
	pl := New(Options{Client: crSrv.Client()})
	for _, ft := range []time.Duration{0, time.Second} {
		crRec := httptest.NewRecorder()
		crRes, crErr := pl.Call(context.Background(), modelgateway.CallRequest{
			Upstream: modelgateway.Upstream{
				BaseURL: crURL, PathStyle: domain.GatewayPathStyleVersioned, Protocol: wire.Responses,
				Model: "gpt-5", Credential: modelgateway.Credential{Value: "sk-1"},
			},
			Protocol: wire.Responses, Method: http.MethodPost, Path: "v1/responses",
			Body:              []byte(`{"model":"gpt-5","stream":true,"input":"hi"}`),
			Meta:              meter.RequestMeta{Model: "gpt-5", Stream: true},
			FirstTokenTimeout: ft,
		}, crRec)
		if crErr != nil || !crRes.Wrote || !crRes.Complete || crRec.Body.String() != crBody || crRes.Usage.Input != 40 || crRes.Usage.Output != 7 {
			t.Fatalf("CR-delimited SSE (ft=%v) must complete with full usage (40/7) and %d bytes: res=%+v err=%v got=%d bytes",
				ft, len(crBody), crRes, crErr, crRec.Body.Len())
		}
	}

	// 1b. Cross-protocol translation (Chat client -> Responses CR-delimited SSE upstream), both
	// streaming and non-streaming, MUST succeed with full usage (40/7) and translated content.
	for _, stream := range []bool{true, false} {
		trRec := httptest.NewRecorder()
		body := fmt.Sprintf(`{"model":"gpt-5","stream":%t,"messages":[{"role":"user","content":"hi"}]}`, stream)
		trRes, trErr := pl.Call(context.Background(), modelgateway.CallRequest{
			Upstream: modelgateway.Upstream{
				BaseURL: crURL, PathStyle: domain.GatewayPathStyleVersioned, Protocol: wire.Responses,
				Model: "gpt-5", Credential: modelgateway.Credential{Value: "sk-1"},
			},
			Protocol: wire.Chat, Method: http.MethodPost, Path: "v1/chat/completions",
			Body:              []byte(body),
			Meta:              meter.RequestMeta{Model: "gpt-5", Stream: stream},
			FirstTokenTimeout: time.Second,
		}, trRec)
		if trErr != nil || !trRes.Wrote || !trRes.Complete || trRes.Usage.Input != 40 || trRes.Usage.Output != 7 || trRec.Body.Len() == 0 {
			t.Fatalf("cross-protocol CR-delimited SSE (stream=%t) failed: res=%+v err=%v body=%q", stream, trRes, trErr, trRec.Body.String())
		}
	}

	// 1c. Flushed CR-delimited error event ("event: error\rdata:\r\r") with connection held open
	// MUST return upstream_http immediately (SlowStart=false) instead of waiting for FirstTokenTimeout.
	crHeldErrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: error\rdata:\r\r")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	}))
	defer crHeldErrSrv.Close()
	crHeldURL, _ := url.Parse(crHeldErrSrv.URL)
	crHeldPl := New(Options{Client: crHeldErrSrv.Client()})
	crHeldRec := httptest.NewRecorder()
	crHeldRes, crHeldErr := crHeldPl.Call(context.Background(), modelgateway.CallRequest{
		Upstream: modelgateway.Upstream{
			BaseURL: crHeldURL, PathStyle: domain.GatewayPathStyleVersioned, Protocol: wire.Anthropic,
			Model: "claude-4", Credential: modelgateway.Credential{Value: "sk-1"},
		},
		Protocol: wire.Anthropic, Method: http.MethodPost, Path: "v1/messages",
		Body:              []byte(`{"model":"claude-4","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		Meta:              meter.RequestMeta{Model: "claude-4", Stream: true},
		FirstTokenTimeout: 150 * time.Millisecond,
	}, crHeldRec)
	var crHeldMGErr *modelgateway.Error
	if crHeldRes.Wrote || !errors.As(crHeldErr, &crHeldMGErr) || crHeldMGErr.Class != modelgateway.ErrorUpstreamHTTP || crHeldMGErr.SlowStart {
		t.Fatalf("flushed CR error event must return upstream_http immediately without SlowStart: res=%+v err=%v", crHeldRes, crHeldErr)
	}

	// 2. Complete upstream rate_limit_error SSE event with truncated gzip trailer MUST preserve
	// rate_limited classification and Retry-After delay instead of degrading to upstream_unreachable.
	var gzBuf bytes.Buffer
	gzw := gzip.NewWriter(&gzBuf)
	_, _ = gzw.Write([]byte("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"slow down\"}}\n\n"))
	_ = gzw.Close()
	truncatedGzip := gzBuf.Bytes()[:gzBuf.Len()-4]
	gzSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(truncatedGzip)
	}))
	defer gzSrv.Close()
	gzURL, _ := url.Parse(gzSrv.URL)
	gzPl := New(Options{Client: gzSrv.Client()})
	gzRec := httptest.NewRecorder()
	gzRes, gzErr := gzPl.Call(context.Background(), modelgateway.CallRequest{
		Upstream: modelgateway.Upstream{
			BaseURL: gzURL, PathStyle: domain.GatewayPathStyleVersioned, Protocol: wire.Anthropic,
			Model: "claude-4", Credential: modelgateway.Credential{Value: "sk-1"},
		},
		Protocol: wire.Anthropic, Method: http.MethodPost, Path: "v1/messages",
		Body: []byte(`{"model":"claude-4","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		Meta: meter.RequestMeta{Model: "claude-4", Stream: true},
	}, gzRec)
	var mgErr *modelgateway.Error
	if gzRes.Wrote || !errors.As(gzErr, &mgErr) || mgErr.Class != modelgateway.ErrorRateLimited || mgErr.RetryAfter != 120*time.Second {
		t.Fatalf("truncated gzip after complete rate_limit_error must preserve rate_limited + 120s Retry-After: res=%+v err=%v", gzRes, gzErr)
	}

	// 3. Fragmented 32 KiB first Chat SSE event delivered in 128-byte reads MUST run in linear
	// time/memory (no quadratic prefix rescan or repeated data copies).
	bigEvent := []byte("data: {\"id\":\"chatcmpl-big\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"" + strings.Repeat("x", 32*1024) + "\"}}]}\n\n")
	resBench := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			buf, errPay, empty, rerr := peekSSEFirstEvent(&chunkedReader{data: bigEvent, chunk: 128})
			if rerr != nil || errPay != nil || empty || !bytes.Equal(buf, bigEvent) {
				b.Fatalf("unexpected fragmented peek result: len=%d errPay=%v empty=%v err=%v", len(buf), errPay, empty, rerr)
			}
		}
	})
	allocBytes := resBench.AllocedBytesPerOp()
	t.Logf("fragmented 32 KiB SSE peek allocated %d bytes/op (%d allocs/op)", allocBytes, resBench.AllocsPerOp())
	if allocBytes > 512*1024 {
		t.Fatalf("fragmented 32 KiB SSE event allocated %d bytes/op (want <= 512 KiB linear)", allocBytes)
	}
}
