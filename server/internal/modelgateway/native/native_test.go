package native

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	secretMarker = "SECRET_"
	fakeKey      = "sk-FAKE-not-a-real-key-SECRET_KEY"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "testdata", name)) //nolint:gosec // 测试夹具，文件名来自用例常量
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const responsesSSE = "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_FAKE\",\"model\":\"gpt-5-served\",\"instructions\":\"SECRET_INSTRUCTIONS\"}}\n\n" +
	"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"SECRET_ANSWER_TEXT\"}\n\n" +
	"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_FAKE\",\"model\":\"gpt-5-served\",\"status\":\"completed\",\"usage\":{\"input_tokens\":50,\"output_tokens\":7,\"input_tokens_details\":{\"cached_tokens\":10}}}}\n\n"

// seen is what the fake upstream was asked.
type seen struct {
	mu      sync.Mutex
	path    string
	query   string
	header  http.Header
	body    map[string]any
	rawBody []byte
}

func (s *seen) get() (string, http.Header, map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.path, s.header, s.body
}

// fakeUpstream answers every request with status, contentType and reply, recording what it was asked.
func fakeUpstream(t *testing.T, status int, contentType, reply string, extra http.Header) (*httptest.Server, *seen) {
	t.Helper()
	s := &seen{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.path, s.query, s.header, s.rawBody = r.URL.Path, r.URL.RawQuery, r.Header.Clone(), b
		s.body = nil
		_ = json.Unmarshal(b, &s.body)
		s.mu.Unlock()
		for k, v := range extra {
			w.Header()[k] = v
		}
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv, s
}

func upstream(t *testing.T, srv *httptest.Server, proto wire.Protocol, header string) modelgateway.Upstream {
	t.Helper()
	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return modelgateway.Upstream{BaseURL: base, Protocol: proto, Model: "routed-model", Credential: modelgateway.Credential{Header: header, Value: fakeKey}}
}

// newPlugin returns a plugin logging every level to logs.
func newPlugin(logs *bytes.Buffer) *Plugin {
	return New(Options{Logger: slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
}

// clientHeader is what an instance's agent sends: its placeholder credential, a cookie, a client fingerprint.
func clientHeader() http.Header {
	h := http.Header{}
	h.Set("Authorization", "Bearer SECRET_PLACEHOLDER")
	h.Set("x-api-key", "SECRET_PLACEHOLDER")
	h.Set("Cookie", "SECRET_COOKIE=1")
	h.Set("User-Agent", "SECRET_CLIENT/1.0")
	h.Set("anthropic-version", "2023-06-01")
	h.Add("anthropic-beta", "prompt-caching-2024-07-31")
	return h
}

func call(ctx context.Context, t *testing.T, p *Plugin, req modelgateway.CallRequest, w http.ResponseWriter) (modelgateway.CallResult, error) {
	t.Helper()
	meta, err := meter.ReadRequestMeta(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	req.Meta = meta
	return p.Call(ctx, req, w)
}

// assertNoLeak 断言结果、错误与日志里没有正文标记与凭据。
func assertNoLeak(t *testing.T, logs string, values ...any) {
	t.Helper()
	dumps := []string{logs}
	for _, v := range values {
		j, _ := json.Marshal(v)
		dumps = append(dumps, fmt.Sprintf("%#v", v), fmt.Sprintf("%+v", v), fmt.Sprint(v), string(j))
		if err, ok := v.(error); ok && err != nil {
			dumps = append(dumps, err.Error())
		}
	}
	for _, d := range dumps {
		if strings.Contains(d, secretMarker) || strings.Contains(d, fakeKey) {
			t.Fatalf("leak: %s", d)
		}
	}
}

func TestPassthroughSameProtocol(t *testing.T) {
	cases := []struct {
		proto       wire.Protocol
		path        string
		body        string
		stream      bool
		contentType string
		reply       string
		want        meter.Usage
	}{
		{
			wire.Anthropic, "v1/messages", `{"model":"client-model","stream":true,"max_tokens":10,"system":"SECRET_SYSTEM","messages":[{"role":"user","content":"SECRET_PROMPT"}]}`, true,
			"text/event-stream", fixture(t, "anthropic_messages.sse"),
			meter.Usage{Input: 1203, Output: 87, CacheRead: 4096, CacheWrite: 512, CacheWrite1h: 256, Served: "claude-sonnet-4-5-20250929", ResponseID: "msg_01FAKEFIXTURE", Stop: "tool_use"},
		},
		{
			wire.Anthropic, "v1/messages", `{"model":"client-model","max_tokens":10,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`, false,
			"application/json", `{"id":"msg_J","type":"message","model":"claude-x","content":[{"type":"text","text":"SECRET_ANSWER"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":4}}`,
			meter.Usage{Input: 3, Output: 4, Served: "claude-x", ResponseID: "msg_J", Stop: "end_turn"},
		},
		{
			wire.Chat, "v1/chat/completions", `{"model":"client-model","stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`, true,
			"text/event-stream", fixture(t, "openai_chat_completions.sse"),
			meter.Usage{Input: 1024, Output: 64, CacheRead: 1024, Reasoning: 32, Served: "gpt-5-2025-08-07", ResponseID: "chatcmpl-FAKEFIXTURE", Stop: "tool_calls"},
		},
		{
			wire.Chat, "/v1/chat/completions", `{"model":"client-model","messages":[{"role":"user","content":"SECRET_PROMPT"}]}`, false,
			"application/json", `{"id":"chatcmpl-J","model":"gpt-x","choices":[{"index":0,"message":{"role":"assistant","content":"SECRET_ANSWER"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":2}}`,
			meter.Usage{Input: 9, Output: 2, Served: "gpt-x", ResponseID: "chatcmpl-J", Stop: "stop"},
		},
		{
			wire.Responses, "v1/responses", `{"model":"client-model","stream":true,"input":"SECRET_PROMPT"}`, true,
			"text/event-stream", responsesSSE,
			meter.Usage{Input: 40, Output: 7, CacheRead: 10, Served: "gpt-5-served", ResponseID: "resp_FAKE"},
		},
		{
			wire.Responses, "v1/responses", `{"model":"client-model","input":"SECRET_PROMPT"}`, false,
			"application/json", `{"id":"resp_J","model":"gpt-y","output":[{"type":"message","content":[{"type":"output_text","text":"SECRET_ANSWER"}]}],"usage":{"input_tokens":5,"output_tokens":6}}`,
			meter.Usage{Input: 5, Output: 6, Served: "gpt-y", ResponseID: "resp_J"},
		},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%s/stream=%v", tc.proto, tc.stream), func(t *testing.T) {
			srv, asked := fakeUpstream(t, 200, tc.contentType, tc.reply, nil)
			var logs bytes.Buffer
			p := newPlugin(&logs)
			rec := httptest.NewRecorder()
			res, err := call(context.Background(), t, p, modelgateway.CallRequest{
				Upstream: upstream(t, srv, tc.proto, ""), Path: tc.path, Query: "api-version=1", Header: clientHeader(), Body: []byte(tc.body),
			}, rec)
			if err != nil {
				t.Fatal(err)
			}
			if rec.Body.String() != tc.reply {
				t.Fatalf("the reply was not passed through byte for byte:\n%s", rec.Body.String())
			}
			if !res.Wrote || res.StatusCode != 200 || !res.Complete || res.StreamFailed || res.Usage != tc.want {
				t.Fatalf("result %+v, want usage %+v", res, tc.want)
			}
			path, h, body := asked.get()
			if path != "/v1/"+strings.TrimPrefix(strings.TrimPrefix(tc.path, "/"), "v1/") || asked.query != "api-version=1" {
				t.Fatalf("asked %s?%s", path, asked.query)
			}
			if body["model"] != "routed-model" {
				t.Fatalf("model not rewritten: %v", body["model"])
			}
			if tc.proto == wire.Chat && tc.stream {
				if so, _ := body["stream_options"].(map[string]any); so["include_usage"] != true {
					t.Fatalf("stream_options %v", body["stream_options"])
				}
			}
			if !strings.Contains(string(asked.rawBody), "SECRET_PROMPT") {
				t.Fatal("the rest of the body must go on as it came")
			}
			// one credential header, the real one; nothing of the client's identity
			switch tc.proto {
			case wire.Anthropic:
				if h.Get("x-api-key") != fakeKey || h.Get("Authorization") != "" || h.Get("anthropic-version") != "2023-06-01" ||
					h.Get("anthropic-beta") != "prompt-caching-2024-07-31" {
					t.Fatalf("anthropic headers %v", h)
				}
			default:
				if h.Get("Authorization") != "Bearer "+fakeKey || h.Get("x-api-key") != "" || h.Get("anthropic-version") != "" {
					t.Fatalf("openai headers %v", h)
				}
			}
			for _, k := range []string{"Cookie", "anthropic-beta"} {
				if tc.proto != wire.Anthropic && h.Get(k) != "" {
					t.Fatalf("client header %s went on", k)
				}
			}
			if h.Get("Cookie") != "" || strings.Contains(h.Get("User-Agent"), secretMarker) {
				t.Fatalf("client identity went on: %v", h)
			}
			assertNoLeak(t, logs.String(), res, err)
		})
	}
}

func TestAuthHeaderChoice(t *testing.T) {
	for _, tc := range []struct {
		proto            wire.Protocol
		host, choice     string
		header, value    string
		absent           []string
		wantErr          modelgateway.ErrorClass
		emptyCredentials bool
	}{
		{proto: wire.Anthropic, host: "relay.example.com", header: "x-api-key", value: fakeKey, absent: []string{"Authorization"}},
		{proto: wire.Anthropic, host: "relay.example.com", choice: "Authorization", header: "Authorization", value: "Bearer " + fakeKey, absent: []string{"x-api-key"}},
		{proto: wire.Anthropic, host: "relay.example.com", choice: "bearer", header: "Authorization", value: "Bearer " + fakeKey, absent: []string{"x-api-key"}},
		{proto: wire.Anthropic, host: "api.anthropic.com", choice: "authorization", header: "x-api-key", value: fakeKey, absent: []string{"Authorization"}},
		{proto: wire.Chat, host: "api.openai.com", header: "Authorization", value: "Bearer " + fakeKey, absent: []string{"x-api-key"}},
		{proto: wire.Chat, host: "x.openai.azure.com", choice: "api-key", header: "api-key", value: fakeKey, absent: []string{"Authorization"}},
		// Matching Magpie AuthHeaders: x-api-key / both overrides apply to Anthropic only; Chat & Responses keep Bearer.
		{proto: wire.Responses, host: "relay.example.com", choice: "X-API-Key", header: "Authorization", value: "Bearer " + fakeKey, absent: []string{"x-api-key"}},
		{proto: wire.Chat, host: "relay.example.com", choice: "both", header: "Authorization", value: "Bearer " + fakeKey, absent: []string{"x-api-key"}},
		{proto: wire.Chat, host: "relay.example.com", choice: "x-goog-api-key", wantErr: modelgateway.ErrorUnsupported},
		{proto: wire.Chat, host: "relay.example.com", emptyCredentials: true, wantErr: modelgateway.ErrorAuth},
	} {
		up := modelgateway.Upstream{BaseURL: &url.URL{Scheme: "https", Host: tc.host}, Protocol: tc.proto, Credential: modelgateway.Credential{Header: tc.choice, Value: fakeKey}}
		if tc.emptyCredentials {
			up.Credential.Value = ""
		}
		h := http.Header{}
		err := setAuth(h, up)
		if tc.wantErr != "" {
			if modelgateway.Classify(err) != tc.wantErr || len(h) != 0 {
				t.Fatalf("%+v: %v %v", tc, err, h)
			}
			continue
		}
		if err != nil || h.Get(tc.header) != tc.value || len(h) != 1 {
			t.Fatalf("%s %s %q: %v %v", tc.proto, tc.host, tc.choice, h, err)
		}
		for _, k := range tc.absent {
			if h.Get(k) != "" {
				t.Fatalf("%s sent beside %s", k, tc.header)
			}
		}
	}
}

// TestTranslatedCalls: the three P1b directions, streamed and not, with a tool call, against a fake upstream
// of the other protocol.
func TestTranslatedCalls(t *testing.T) {
	anthropicReply := fixture(t, "anthropic_messages.sse")
	chatReply := fixture(t, "openai_chat_completions.sse")
	cases := []struct {
		client, up wire.Protocol
		body       string
		reply      string
		upPath     string
		want       meter.Usage
		says       []string
	}{
		{
			wire.Chat, wire.Anthropic,
			`{"model":"client-model","messages":[{"role":"user","content":"SECRET_PROMPT"}],"tools":[{"type":"function","function":{"name":"read","parameters":{"type":"object"}}}]}`,
			anthropicReply, "/v1/messages",
			meter.Usage{Input: 1203, Output: 87, CacheRead: 4096, CacheWrite: 512, CacheWrite1h: 256, Served: "claude-sonnet-4-5-20250929", ResponseID: "msg_01FAKEFIXTURE", Stop: "tool_use"},
			[]string{"SECRET_ANSWER_TEXT", "tool_calls"},
		},
		{
			wire.Anthropic, wire.Chat,
			`{"model":"client-model","max_tokens":100,"messages":[{"role":"user","content":"SECRET_PROMPT"}],"tools":[{"name":"read","input_schema":{"type":"object"}}]}`,
			chatReply, "/v1/chat/completions",
			meter.Usage{Input: 1024, Output: 64, CacheRead: 1024, Reasoning: 32, Served: "gpt-5-2025-08-07", ResponseID: "chatcmpl-FAKEFIXTURE", Stop: "tool_calls"},
			[]string{"SECRET_ANSWER_TEXT", "tool_use"},
		},
		{
			wire.Responses, wire.Chat,
			`{"model":"client-model","input":"SECRET_PROMPT","tools":[{"type":"function","name":"read","parameters":{"type":"object"}}]}`,
			chatReply, "/v1/chat/completions",
			meter.Usage{Input: 1024, Output: 64, CacheRead: 1024, Reasoning: 32, Served: "gpt-5-2025-08-07", ResponseID: "chatcmpl-FAKEFIXTURE", Stop: "tool_calls"},
			[]string{"SECRET_ANSWER_TEXT", "function_call"},
		},
	}
	for _, tc := range cases {
		for _, stream := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s<-%s/stream=%v", tc.client, tc.up, stream), func(t *testing.T) {
				srv, asked := fakeUpstream(t, 200, "text/event-stream", tc.reply, nil)
				body := tc.body
				if stream {
					body = strings.Replace(body, `{"model":"client-model",`, `{"model":"client-model","stream":true,`, 1)
				}
				var logs bytes.Buffer
				rec := httptest.NewRecorder()
				res, err := call(context.Background(), t, newPlugin(&logs), modelgateway.CallRequest{
					Upstream: upstream(t, srv, tc.up, ""), Protocol: tc.client, Path: translate.Path(tc.client),
					Header: clientHeader(), Body: []byte(body),
				}, rec)
				if err != nil {
					t.Fatalf("%v; client got %s", err, rec.Body.String())
				}
				if !res.Wrote || res.StatusCode != 200 || !res.Complete || res.Usage != tc.want {
					t.Fatalf("result %+v", res)
				}
				path, h, upBody := asked.get()
				if path != tc.upPath || upBody["stream"] != true || upBody["model"] != "routed-model" {
					t.Fatalf("asked %s %v", path, upBody)
				}
				if h.Get("anthropic-beta") != "" || h.Get("Cookie") != "" {
					t.Fatalf("client headers went on: %v", h)
				}
				ct := rec.Header().Get("Content-Type")
				if stream != strings.HasPrefix(ct, "text/event-stream") || !stream && !json.Valid(rec.Body.Bytes()) {
					t.Fatalf("content type %q: %s", ct, rec.Body.String())
				}
				for _, s := range tc.says {
					if !strings.Contains(rec.Body.String(), s) {
						t.Fatalf("client reply lacks %s: %s", s, rec.Body.String())
					}
				}
				assertNoLeak(t, logs.String(), res, err)
			})
		}
	}
}

// TestUpstreamErrors: a failed upstream reply is classified by its status and, in memory, the error type its
// body names; nothing is written to the client, and the body goes nowhere (result, error, logs, WriteError).
func TestUpstreamErrors(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body       string
		retryAfter string
		want       modelgateway.ErrorClass
		wantAfter  time.Duration
		clientCode int
	}{
		{400, `{"type":"error","error":{"type":"invalid_request_error","message":"SECRET_ERROR prompt is too long"}}`, "", modelgateway.ErrorBadRequest, 0, 400},
		{400, `{"error":{"type":"authentication_error","message":"SECRET_ERROR"}}`, "", modelgateway.ErrorAuth, 0, 502},
		{401, `{"error":{"message":"SECRET_ERROR invalid key","type":"invalid_request_error"}}`, "", modelgateway.ErrorAuth, 0, 502},
		{403, `SECRET_PLAIN_TEXT_ERROR`, "", modelgateway.ErrorAuth, 0, 502},
		{404, `{"error":{"type":"not_found_error","message":"SECRET_MODEL not found"}}`, "", modelgateway.ErrorBadRequest, 0, 404},
		{429, `{"error":{"type":"rate_limit_error","message":"SECRET_ERROR"}}`, "7", modelgateway.ErrorRateLimited, 7 * time.Second, 429},
		{402, `{"error":{"code":"insufficient_quota","message":"SECRET_ERROR"}}`, "", modelgateway.ErrorRateLimited, 0, 402},
		{500, `{"error":{"message":"SECRET_ERROR"}}`, "", modelgateway.ErrorUpstreamHTTP, 0, 500},
		{529, `{"type":"error","error":{"type":"overloaded_error","message":"SECRET_ERROR"}}`, "", modelgateway.ErrorUpstreamHTTP, 0, 529},
	} {
		for _, client := range []wire.Protocol{wire.Anthropic, wire.Chat} {
			t.Run(fmt.Sprintf("%d/%s/%s", tc.status, tc.want, client), func(t *testing.T) {
				extra := http.Header{}
				if tc.retryAfter != "" {
					extra.Set("Retry-After", tc.retryAfter)
				}
				srv, _ := fakeUpstream(t, tc.status, "application/json", tc.body, extra)
				var logs bytes.Buffer
				rec := httptest.NewRecorder()
				res, err := call(context.Background(), t, newPlugin(&logs), modelgateway.CallRequest{
					Upstream: upstream(t, srv, wire.Anthropic, ""), Protocol: client, Path: translate.Path(client),
					Body: []byte(`{"model":"m","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`),
				}, rec)
				var e *modelgateway.Error
				if !errors.As(err, &e) || e.Class != tc.want || e.StatusCode != tc.status || e.RetryAfter != tc.wantAfter {
					t.Fatalf("error %#v", err)
				}
				if res.Wrote || rec.Body.Len() != 0 || res.StatusCode != tc.status {
					t.Fatalf("wrote %v %q (status %d)", res.Wrote, rec.Body.String(), res.StatusCode)
				}
				out := httptest.NewRecorder()
				WriteError(out, client, err)
				if out.Code != tc.clientCode || strings.Contains(out.Body.String(), secretMarker) || !json.Valid(out.Body.Bytes()) {
					t.Fatalf("client told %d %s", out.Code, out.Body.String())
				}
				if tc.wantAfter > 0 && out.Header().Get("Retry-After") != "7" {
					t.Fatalf("retry-after %q", out.Header().Get("Retry-After"))
				}
				assertNoLeak(t, logs.String(), res, err)
			})
		}
	}
}

// cancelOnWrite is a client that goes away once the first bytes of the reply reach it.
type cancelOnWrite struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (c *cancelOnWrite) Write(b []byte) (int, error) {
	n, err := c.ResponseRecorder.Write(b)
	c.cancel()
	return n, err
}

// TestClientCancelAbortsUpstream: the client going away ends the upstream's request at once (passthrough and
// translated), with the usage seen so far.
func TestClientCancelAbortsUpstream(t *testing.T) {
	for _, tc := range []struct {
		name   string
		client wire.Protocol
	}{{"passthrough", wire.Anthropic}, {"translated", wire.Chat}} {
		t.Run(tc.name, func(t *testing.T) {
			aborted := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_c\",\"model\":\"m\",\"usage\":{\"input_tokens\":11}}}\n\n"+
					"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"SECRET_PART\"}}\n\n")
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
					close(aborted)
				case <-time.After(10 * time.Second):
				}
			}))
			defer srv.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			w := &cancelOnWrite{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}
			var logs bytes.Buffer
			started := time.Now()
			res, err := call(ctx, t, newPlugin(&logs), modelgateway.CallRequest{
				Upstream: upstream(t, srv, wire.Anthropic, ""), Protocol: tc.client, Path: translate.Path(tc.client),
				Body: []byte(`{"model":"m","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`),
			}, w)
			if modelgateway.Classify(err) != modelgateway.ErrorClientAborted || time.Since(started) > 5*time.Second {
				t.Fatalf("%v after %s", err, time.Since(started))
			}
			select {
			case <-aborted:
			case <-time.After(5 * time.Second):
				t.Fatal("the upstream's request was not ended")
			}
			if !res.Wrote || res.Complete || res.Usage.Input != 11 || res.Usage.ResponseID != "msg_c" {
				t.Fatalf("result %+v", res)
			}
			assertNoLeak(t, logs.String(), res, err)
		})
	}
}

func TestUnreachableAndUnsupported(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	up := upstream(t, srv, wire.Chat, "")
	srv.Close()
	var logs bytes.Buffer
	p := newPlugin(&logs)
	rec := httptest.NewRecorder()
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"SECRET_PROMPT"}]}`)
	_, err := call(context.Background(), t, p, modelgateway.CallRequest{Upstream: up, Path: "v1/chat/completions", Body: body}, rec)
	if modelgateway.Classify(err) != modelgateway.ErrorUpstreamUnreachable || strings.Contains(err.Error(), up.BaseURL.Host) {
		t.Fatalf("%v", err)
	}
	for _, req := range []modelgateway.CallRequest{
		{Upstream: up, Protocol: wire.Anthropic, Path: "v1/messages/count_tokens", Body: body}, // only inference is translated
		{Upstream: up, Protocol: wire.Anthropic, Method: http.MethodGet, Path: "v1/messages", Body: body},
		{Upstream: modelgateway.Upstream{Protocol: "gemini", BaseURL: up.BaseURL}, Path: "v1/x", Body: body},
	} {
		if _, err := call(context.Background(), t, p, req, rec); !errors.Is(err, modelgateway.ErrUnsupported) {
			t.Fatalf("%+v: %v", req.Path, err)
		}
	}
	if _, err := call(context.Background(), t, p, modelgateway.CallRequest{Upstream: up, Path: "v1/../admin", Body: body}, rec); modelgateway.Classify(err) != modelgateway.ErrorBadRequest {
		t.Fatalf("dot segments: %v", err)
	}
	if _, err := call(context.Background(), t, p, modelgateway.CallRequest{
		Upstream: up, Protocol: wire.Anthropic, Path: "v1/messages", Body: []byte(`{"model":"m","messages":"SECRET_NOT_A_LIST"}`),
	}, rec); modelgateway.Classify(err) != modelgateway.ErrorBadRequest {
		t.Fatalf("bad body: %v", err)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("wrote %s", rec.Body.String())
	}
	assertNoLeak(t, logs.String(), err)
}

func TestTranslatedUpstreamIgnoredStream(t *testing.T) {
	srv, _ := fakeUpstream(t, 200, "application/json", `{"id":"x","content":[{"type":"text","text":"SECRET_ANSWER"}]}`, nil)
	rec := httptest.NewRecorder()
	res, err := call(context.Background(), t, newPlugin(&bytes.Buffer{}), modelgateway.CallRequest{
		Upstream: upstream(t, srv, wire.Anthropic, ""), Protocol: wire.Chat, Path: "v1/chat/completions",
		Body: []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`),
	}, rec)
	if modelgateway.Classify(err) != modelgateway.ErrorUpstreamStream || res.Wrote || rec.Body.Len() != 0 {
		t.Fatalf("%+v %v %s", res, err, rec.Body.String())
	}
}

func TestTranslatedOversizedSSEEvent(t *testing.T) {
	reply := "data: {\"type\":\"ping\",\"padding\":\"SECRET_EVENT_CONTENT\",\n" +
		strings.Repeat("data: "+strings.Repeat(" ", 1<<20)+"\n", 32) +
		"data: \"value\":0}\n\n"
	srv, _ := fakeUpstream(t, http.StatusOK, "text/event-stream", reply, nil)
	for _, stream := range []bool{true, false} {
		t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
			var logs bytes.Buffer
			rec := httptest.NewRecorder()
			res, err := call(t.Context(), t, newPlugin(&logs), modelgateway.CallRequest{
				Upstream: upstream(t, srv, wire.Anthropic, ""), Protocol: wire.Chat, Path: "v1/chat/completions",
				Body: fmt.Appendf(nil, `{"model":"m","stream":%t,"messages":[{"role":"user","content":"hi"}]}`, stream),
			}, rec)
			if modelgateway.Classify(err) != modelgateway.ErrorUpstreamStream || res.Wrote != stream || res.Complete {
				t.Fatalf("oversized event: result=%+v err=%v", res, err)
			}
			if stream {
				if res.StatusCode != http.StatusOK || !strings.Contains(rec.Body.String(), "error") {
					t.Fatal("streaming failure must emit an error event")
				}
			} else if res.StatusCode != http.StatusBadGateway || rec.Body.Len() != 0 {
				t.Fatal("non-streaming failure must not render a reply")
			}
			assertNoLeak(t, logs.String(), res, err, rec.Body.String())
		})
	}
}

func TestStreamErrorEventFlagsFailure(t *testing.T) {
	reply := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_e\",\"model\":\"m\",\"usage\":{\"input_tokens\":3}}}\n\n" +
		"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"SECRET_ERROR_TEXT\"}}\n\n"
	for _, client := range []wire.Protocol{wire.Anthropic, wire.Chat} {
		srv, _ := fakeUpstream(t, 200, "text/event-stream", reply, nil)
		var logs bytes.Buffer
		rec := httptest.NewRecorder()
		res, err := call(context.Background(), t, newPlugin(&logs), modelgateway.CallRequest{
			Upstream: upstream(t, srv, wire.Anthropic, ""), Protocol: client, Path: translate.Path(client),
			Body: []byte(`{"model":"m","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		}, rec)
		if modelgateway.Classify(err) != modelgateway.ErrorUpstreamStream || !res.StreamFailed || !res.Wrote || res.Usage.Input != 3 {
			t.Fatalf("%s: %+v %v", client, res, err)
		}
		if client != wire.Anthropic && strings.Contains(rec.Body.String(), secretMarker) {
			t.Fatalf("translated error passed on: %s", rec.Body.String())
		}
		assertNoLeak(t, logs.String(), res, err)
	}
}

func TestValidateConnectionAndHealth(t *testing.T) {
	for _, tc := range []struct {
		status int
		valid  modelgateway.ErrorClass
		health modelgateway.HealthStatus
	}{
		{200, "", modelgateway.HealthOK},
		{401, modelgateway.ErrorAuth, modelgateway.HealthDegraded},
		{429, modelgateway.ErrorRateLimited, modelgateway.HealthDegraded},
		{503, modelgateway.ErrorUpstreamHTTP, modelgateway.HealthUnavailable},
	} {
		srv, asked := fakeUpstream(t, tc.status, "application/json", `{"data":[],"error":{"message":"SECRET_ERROR"}}`, nil)
		p := New(Options{})
		up := upstream(t, srv, wire.Anthropic, "")
		err := p.ValidateConnection(context.Background(), up)
		if modelgateway.Classify(err) != tc.valid {
			t.Fatalf("%d: %v", tc.status, err)
		}
		path, h, _ := asked.get()
		if path != "/v1/models" || h.Get("x-api-key") != fakeKey {
			t.Fatalf("probe %s %v", path, h)
		}
		got, err := p.Health(context.Background(), up)
		if err != nil || got.Status != tc.health || got.CheckedAt.IsZero() {
			t.Fatalf("%d: %+v %v", tc.status, got, err)
		}
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	up := upstream(t, srv, wire.Chat, "")
	srv.Close()
	if got, err := New(Options{}).Health(context.Background(), up); err != nil || got.Status != modelgateway.HealthUnavailable {
		t.Fatalf("unreachable: %+v %v", got, err)
	}
}

func TestManifest(t *testing.T) {
	m := New(Options{}).Manifest()
	if m.PluginKey != PluginKey || m.Kind != modelgateway.KindNative || m.ConnectionMode != modelgateway.ConnectionBundled ||
		m.ContractVersion != modelgateway.ContractVersion || len(m.SupportedProtocols) != 3 {
		t.Fatalf("%+v", m)
	}
}

func TestCompatBody(t *testing.T) {
	for _, tc := range []struct {
		proto  wire.Protocol
		body   string
		model  string
		stream bool
		want   string
	}{
		{wire.Anthropic, `{"model":"a","max_tokens":1.0,"x":"<&>"}`, "b", true, `{"max_tokens":1.0,"model":"b","x":"<&>"}`},
		{wire.Chat, `{"model":"a","stream":true}`, "", true, `{"model":"a","stream":true,"stream_options":{"include_usage":true}}`},
		{wire.Chat, `{"model":"a","stream":true,"stream_options":{"include_usage":true}}`, "", true, `{"model":"a","stream":true,"stream_options":{"include_usage":true}}`},
		{wire.Chat, `{"model":"a"}`, "", false, `{"model":"a"}`},
		{wire.Chat, `not json`, "b", true, `not json`},
	} {
		if got := string(compatBody(tc.proto, []byte(tc.body), tc.model, tc.stream)); got != tc.want {
			t.Errorf("%s %s -> %s, want %s", tc.proto, tc.body, got, tc.want)
		}
	}
}

func TestJoinUnderBaseWithV1(t *testing.T) {
	cases := []struct{ base, rest, query, want string }{
		{"https://llm.example.com", "v1/responses", "", "https://llm.example.com/v1/responses"},
		{"https://llm.example.com/", "/v1/messages", "", "https://llm.example.com/v1/messages"},
		// a base configured like a model provider (with /v1) is not doubled
		{"https://llm.example.com/v1", "v1/responses", "", "https://llm.example.com/v1/responses"},
		{"https://llm.example.com/proxy/v1/", "v1/chat/completions", "a=1", "https://llm.example.com/proxy/v1/chat/completions?a=1"},
		{"https://llm.example.com/v1", "v2/x", "", "https://llm.example.com/v1/v2/x"},
		{"https://llm.example.com/apiv1", "v1/messages", "", "https://llm.example.com/apiv1/v1/messages"},
	}
	for _, tc := range cases {
		base, err := url.Parse(tc.base)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := joinUnder(base, tc.rest, tc.query)
		if !ok || got.String() != tc.want {
			t.Errorf("joinUnder(%q, %q) = %v, %v; want %q", tc.base, tc.rest, got, ok, tc.want)
		}
	}
	if _, ok := joinUnder(&url.URL{Scheme: "https", Host: "h", Path: "/v1"}, "v1/../x", ""); ok {
		t.Error("dot segments must be refused")
	}
}

// cutBefore is reply up to (not including) the first line that starts with marker: a stream that ends there
// cleanly, its connection closed as at a normal end.
func cutBefore(t *testing.T, reply, marker string) string {
	t.Helper()
	i := strings.Index(reply, "\n"+marker)
	if i < 0 {
		t.Fatalf("no %q in reply", marker)
	}
	return reply[:i+1]
}

// TestStreamTerminalEvent: whether an upstream stream that ended cleanly was whole is judged by the upstream's
// protocol, on the passthrough and the translated path alike. Anthropic without message_stop and Responses
// without a response.completed / incomplete / failed were cut mid-answer: upstream_stream (written, so the Host
// does not switch), the tokens read kept as partial (Complete false). An error event is a failure as before.
// Chat has only [DONE] to tell (a known limit): a stream without it is a success that did not end whole. No
// content reaches the result, the error or the logs.
func TestStreamTerminalEvent(t *testing.T) {
	anthropicReply := fixture(t, "anthropic_messages.sse")
	chatReply := fixture(t, "openai_chat_completions.sse")
	responsesErr := cutBefore(t, responsesSSE, "event: response.completed") +
		"event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_FAKE\",\"error\":{\"message\":\"SECRET_ERROR_TEXT\"}}}\n\n"
	anthropicErr := cutBefore(t, anthropicReply, "event: message_delta") +
		"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"SECRET_ERROR_TEXT\"}}\n\n"
	chatErr := cutBefore(t, chatReply, `data: {"id":"chatcmpl-FAKEFIXTURE","object":"chat.completion.chunk","created":1761000000,"model":"gpt-5-2025-08-07","choices":[{"index":0,"delta":{},"finish_reas`) +
		"data: {\"error\":{\"message\":\"SECRET_ERROR_TEXT\",\"type\":\"server_error\"}}\n\n"
	type want struct {
		class    modelgateway.ErrorClass
		complete bool
		failed   bool
	}
	ok := want{complete: true}
	cut := want{class: modelgateway.ErrorUpstreamStream}
	failed := want{class: modelgateway.ErrorUpstreamStream, failed: true}
	cases := []struct {
		name  string
		up    wire.Protocol
		reply string
		// same is the outcome on the passthrough, other on the translated path (to otherClient)
		same, other want
		// input is the input tokens the reply reported before it ended (kept, partial or not)
		input int
	}{
		{"anthropic whole", wire.Anthropic, anthropicReply, ok, ok, 1203},
		{"anthropic without message_stop", wire.Anthropic, cutBefore(t, anthropicReply, "event: message_stop"), cut, cut, 1203},
		{"anthropic cut mid-answer", wire.Anthropic, cutBefore(t, anthropicReply, "event: message_delta"), cut, cut, 1203},
		{"anthropic error event", wire.Anthropic, anthropicErr, failed, failed, 1203},
		{"responses whole", wire.Responses, responsesSSE, ok, ok, 40},
		{"responses without terminal", wire.Responses, cutBefore(t, responsesSSE, "event: response.completed"), cut, cut, 0},
		{"responses failed", wire.Responses, responsesErr, failed, failed, 0},
		{"chat whole", wire.Chat, chatReply, ok, ok, 1024},
		// Chat: no [DONE] is no sign of a cut; translated, the finish_reason ended the reply
		{"chat without [DONE]", wire.Chat, cutBefore(t, chatReply, "data: [DONE]"), want{}, want{}, 1024},
		{"chat error", wire.Chat, chatErr, failed, failed, 0},
	}
	otherClient := map[wire.Protocol]wire.Protocol{wire.Anthropic: wire.Chat, wire.Responses: wire.Anthropic, wire.Chat: wire.Responses}
	for _, tc := range cases {
		for _, client := range []wire.Protocol{tc.up, otherClient[tc.up]} {
			t.Run(fmt.Sprintf("%s/%s", tc.name, client), func(t *testing.T) {
				w := tc.same
				if client != tc.up {
					w = tc.other
				}
				srv, _ := fakeUpstream(t, 200, "text/event-stream", tc.reply, nil)
				var logs bytes.Buffer
				rec := httptest.NewRecorder()
				res, err := call(context.Background(), t, newPlugin(&logs), modelgateway.CallRequest{
					Upstream: upstream(t, srv, tc.up, ""), Protocol: client, Path: translate.Path(client),
					Body: []byte(streamBody(client)),
				}, rec)
				// an error event's Complete is not asserted: StreamFailed already makes the ledger's usage partial
				if modelgateway.Classify(err) != w.class || !w.failed && res.Complete != w.complete || res.StreamFailed != w.failed ||
					!res.Wrote || res.Usage.Input != tc.input {
					t.Fatalf("%+v %v, want %+v", res, err, w)
				}
				if w.class != "" && client != tc.up && strings.Contains(rec.Body.String(), secretMarker+"ERROR") {
					t.Fatalf("translated error passed on: %s", rec.Body.String())
				}
				assertNoLeak(t, logs.String(), res, err)
			})
		}
	}
}

// TestCollectTerminalEvent: a non-streaming client served from a stream (translated) gets nothing when the
// upstream's stream ended without its terminal event; nothing written, so the Host may still switch.
func TestCollectTerminalEvent(t *testing.T) {
	anthropicReply := fixture(t, "anthropic_messages.sse")
	for _, tc := range []struct {
		up     wire.Protocol
		client wire.Protocol
		reply  string
	}{
		{wire.Anthropic, wire.Chat, cutBefore(t, anthropicReply, "event: message_stop")},
		{wire.Responses, wire.Chat, cutBefore(t, responsesSSE, "event: response.completed")},
	} {
		srv, _ := fakeUpstream(t, 200, "text/event-stream", tc.reply, nil)
		var logs bytes.Buffer
		rec := httptest.NewRecorder()
		res, err := call(context.Background(), t, newPlugin(&logs), modelgateway.CallRequest{
			Upstream: upstream(t, srv, tc.up, ""), Protocol: tc.client, Path: translate.Path(tc.client),
			Body: []byte(`{"model":"m","messages":[{"role":"user","content":"SECRET_PROMPT"}]}`),
		}, rec)
		if modelgateway.Classify(err) != modelgateway.ErrorUpstreamStream || res.Wrote || res.Complete || rec.Body.Len() != 0 {
			t.Fatalf("%s<-%s: %+v %v %s", tc.client, tc.up, res, err, rec.Body.String())
		}
		assertNoLeak(t, logs.String(), res, err)
	}
}

// streamBody is a streaming request of the client's protocol.
func streamBody(client wire.Protocol) string {
	switch client {
	case wire.Responses:
		return `{"model":"m","stream":true,"input":"SECRET_PROMPT"}`
	case wire.Anthropic:
		return `{"model":"m","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`
	}
	return `{"model":"m","stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`
}

// TestTraceHeader：声明了 TraceHeader 时优先采集该响应头；未声明或缺失时按 D-076 / D-122 回退采集标准
// request-id / x-request-id；未声明的自定义头不采集；不合法的值（含空格、过长）丢弃。成功、错误回复与跨协议转换都采集。
func TestTraceHeader(t *testing.T) {
	const customHeader = "X-Oneapi-Request-Id"
	body := []byte(`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`)
	for _, tc := range []struct {
		name, respHeader, value, want string
		status                        int
		client                        wire.Protocol
		declared                      bool
	}{
		{"success custom", customHeader, "20261025abcDEF123", "20261025abcDEF123", http.StatusOK, wire.Anthropic, true},
		{"error reply custom", customHeader, "req-err-1", "req-err-1", http.StatusTooManyRequests, wire.Anthropic, true},
		{"translated custom", customHeader, "req-tr-1", "req-tr-1", http.StatusOK, wire.Chat, true},
		{"undeclared custom ignored", customHeader, "20261025abcDEF123", "", http.StatusOK, wire.Anthropic, false},
		{"native request-id", "request-id", "req_01AnthropicTrace", "req_01AnthropicTrace", http.StatusOK, wire.Anthropic, false},
		{"native x-request-id", "x-request-id", "req_01OpenAITrace", "req_01OpenAITrace", http.StatusOK, wire.Chat, false},
		{"native x-request-id error", "x-request-id", "req_err_trace_9", "req_err_trace_9", http.StatusTooManyRequests, wire.Anthropic, false},
		{"with a space", customHeader, "req 1", "", http.StatusOK, wire.Anthropic, true},
		{"too long", customHeader, strings.Repeat("a", modelgateway.MaxTraceIDLength+1), "", http.StatusOK, wire.Anthropic, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ct, reply := "application/json", `{"error":{"type":"rate_limit_error","message":"SECRET_ERROR"}}`
			if tc.status == http.StatusOK {
				ct, reply = "text/event-stream", fixture(t, "anthropic_messages.sse")
			}
			srv, _ := fakeUpstream(t, tc.status, ct, reply, http.Header{tc.respHeader: {tc.value}})
			opt := Options{}
			if tc.declared {
				opt.TraceHeader = customHeader
			}
			b := body
			if tc.client == wire.Chat {
				b = []byte(`{"model":"m","stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`)
			} else if tc.status == http.StatusOK {
				b = []byte(`{"model":"m","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`)
			}
			res, _ := call(context.Background(), t, New(opt), modelgateway.CallRequest{
				Upstream: upstream(t, srv, wire.Anthropic, ""), Protocol: tc.client, Path: translate.Path(tc.client), Body: b,
			}, httptest.NewRecorder())
			if res.BackendTraceID != tc.want {
				t.Fatalf("trace %q, want %q", res.BackendTraceID, tc.want)
			}
		})
	}
}
