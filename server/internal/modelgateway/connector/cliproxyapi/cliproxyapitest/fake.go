// Package cliproxyapitest 是 CLIProxyAPI v8.0.36 推理 API 的 httptest 假后端（阶段 2 第一组外部 fixture），供 connector
// 单元测试、Gateway 测试与集成测试共用。它按固定版本的源码模拟 connector 用到的接口面，不含真实凭据：
//
//   - 推理：POST /v1/chat/completions、/v1/responses、/v1/messages（流式 SSE 与非流式 JSON），GET /v1/models；
//     未登记的模型 404 `invalid_request_error / model_not_found`（sdk/api/handlers/handlers.go）。
//   - 推理鉴权（internal/access/config_access/provider.go）：依次取 Authorization（Bearer）、X-Goog-Api-Key、
//     X-Api-Key、?key=、?auth_token=；都没有 401 `{"error":"Missing API key"}`，不在 access.api-keys 中 401
//     `{"error":"Invalid API key"}`。
//   - GET /healthz 不鉴权；/v8/management/* 与 /v0/management/* 只接受管理 Key（Authorization: Bearer 或
//     X-Management-Key），推理 Key 401。
//   - 错误与流内失败用 Fail 按模型注入：状态码与 CLIProxyAPI 的错误体（Failure 构造函数），或首字节后中断 / 停住。
//
// 答复正文带 SECRET_ 标记，用来断言正文只到达客户端，不进入日志、事件与错误。
package cliproxyapitest

import (
	"embed"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

//go:embed testdata/*.sse
var fixtures embed.FS

// Failure 是注入到某个模型上的失败。
type Failure struct {
	// Status 与 Body 是错误回复（首字节之前）；Status 为 0 时不回错误。
	Status     int
	Body       string
	RetryAfter string
	// CutAfterFirstEvent 表示回 200、写出第一个 SSE 事件后上游中断：CLIProxyAPI 在流尾写一个错误事件后正常结束
	// （code_handlers.go 的 WriteTerminalError / CloseError）。
	CutAfterFirstEvent bool
	// DropAfterFirstEvent 表示写出第一个 SSE 事件后连接直接断开（分块传输没有结束块）。
	DropAfterFirstEvent bool
	// EndWithoutTerminal 表示上游在回答中途结束：写出终止事件（message_stop、response.completed、Chat 的 [DONE]）之前的
	// 全部事件后正常结束——不追加错误、不断开连接（New API connector 真实冒烟中上游流中途断开时的形态）。
	EndWithoutTerminal bool
	// StallAfterFirstEvent 表示写出第一个 SSE 事件后停住，直到客户端断开（取消测试）。
	StallAfterFirstEvent bool
	// StallBeforeHeaders 表示不回任何字节，直到客户端断开（期限测试）。
	StallBeforeHeaders bool
}

// InvalidKey 是推理 Key 不在 access.api-keys 中时的回复（AuthMiddleware）。
func InvalidKey() Failure {
	return Failure{Status: http.StatusUnauthorized, Body: `{"error":"Invalid API key"}`}
}

// RateLimited 是后端账户被限流时的 429（Anthropic 错误体，带 Retry-After）。
func RateLimited(retryAfter string) Failure {
	return Failure{
		Status: http.StatusTooManyRequests, RetryAfter: retryAfter,
		Body: `{"type":"error","error":{"type":"rate_limit_error","message":"SECRET_UPSTREAM_ERROR quota of SECRET_ACCOUNT"}}`,
	}
}

// UpstreamAuthRequired 是后端内部账户需要重新授权时的 401（BuildErrorResponseBodyWithError 的 terminal auth 分支）。
func UpstreamAuthRequired() Failure {
	return Failure{
		Status: http.StatusUnauthorized,
		Body: `{"error":{"message":"SECRET_UPSTREAM_ERROR refresh token of SECRET_ACCOUNT revoked","type":"authentication_error",` +
			`"code":"upstream_authentication_required","retryable":false}}`,
	}
}

// NoAuthAvailable 是后端没有可用账户时的 500（auth_not_found，消息带供应商与模型）。
func NoAuthAvailable() Failure {
	return Failure{
		Status: http.StatusInternalServerError,
		Body: `{"error":{"message":"auth_not_found: no auth available (providers=claude, model=SECRET_MODEL; last upstream error: SECRET_UPSTREAM_ERROR)",` +
			`"type":"server_error","code":"internal_server_error"}}`,
	}
}

// Request 是假后端收到的一个请求（只有测试需要断言的元数据）。
type Request struct {
	Method, Path, Query string
	// Authorization、XAPIKey 是收到的认证头原值。
	Authorization, XAPIKey string
	RequestID, AttemptID   string
	UserAgent              string
	Model                  string
	Stream                 bool
	// Body 是收到的正文（只用于断言 connector 没有改写正文之外的内容）。
	Body []byte
}

// Options 配置假后端。
type Options struct {
	// InferenceKeys 是 access.api-keys。
	InferenceKeys []string
	// ManagementKey 是 management.secret-key（为空时管理接口 404，与 CLIProxyAPI 一致）。
	ManagementKey string
	// Models 是登记的模型（别名）；为空时接受任何模型。
	Models []string
	// Addr 是监听地址；为空时监听回环的随机端口（冒烟测试用它让容器里的真实 CLIProxyAPI 把它当作上游）。
	Addr string
}

// Server 是假 CLIProxyAPI。
type Server struct {
	*httptest.Server
	opt      Options
	mu       sync.Mutex
	fail     map[string]Failure
	requests []Request
}

// New 启动假后端；测试结束时关闭。
func New(t testing.TB, opt Options) *Server {
	t.Helper()
	s := &Server{opt: opt, fail: map[string]Failure{}}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	if opt.Addr != "" {
		lis, err := net.Listen("tcp", opt.Addr)
		if err != nil {
			t.Fatalf("listen %s: %v", opt.Addr, err)
		}
		_ = s.Listener.Close()
		s.Listener = lis
	}
	s.Start()
	t.Cleanup(s.Close)
	return s
}

// Fail 让请求 model 的推理调用按 f 失败；model 为 "*" 时对所有模型生效。
func (s *Server) Fail(model string, f Failure) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail[model] = f
}

// Recover 清除所有注入的失败。
func (s *Server) Recover() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.fail)
}

// Requests 返回收到的请求（按到达顺序）。
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// Reset 清空已记录的请求。
func (s *Server) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = nil
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var meta struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.Unmarshal(raw, &meta)
	s.mu.Lock()
	s.requests = append(s.requests, Request{
		Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Authorization: r.Header.Get("Authorization"),
		XAPIKey: r.Header.Get("X-Api-Key"), RequestID: r.Header.Get("X-OpenGent-Request-Id"),
		AttemptID: r.Header.Get("X-OpenGent-Attempt-Id"), UserAgent: r.Header.Get("User-Agent"),
		Model: meta.Model, Stream: meta.Stream, Body: raw,
	})
	s.mu.Unlock()

	path := r.URL.Path
	switch {
	case path == "/healthz":
		writeJSON(w, http.StatusOK, `{"status":"ok"}`)
		return
	case strings.HasPrefix(path, "/v8/management") || strings.HasPrefix(path, "/v0/management"):
		s.management(w, r)
		return
	case !strings.HasPrefix(path, "/v1/"):
		http.NotFound(w, r)
		return
	}
	if code, body := s.authenticate(r); code != 0 {
		writeJSON(w, code, body)
		return
	}
	switch {
	case r.Method == http.MethodGet && path == "/v1/models":
		s.models(w)
	case r.Method == http.MethodPost && (path == "/v1/chat/completions" || path == "/v1/responses" || path == "/v1/messages"):
		s.infer(w, r, path, meta.Model, meta.Stream)
	default:
		http.NotFound(w, r)
	}
}

// authenticate follows config_access.provider.Authenticate: the first non-empty of Authorization (Bearer),
// X-Goog-Api-Key, X-Api-Key, ?key=, ?auth_token= must be one of access.api-keys.
func (s *Server) authenticate(r *http.Request) (int, string) {
	auth := r.Header.Get("Authorization")
	if parts := strings.SplitN(auth, " ", 2); len(parts) == 2 && strings.EqualFold(parts[0], "bearer") {
		auth = strings.TrimSpace(parts[1])
	}
	q := r.URL.Query()
	cands := []string{auth, r.Header.Get("X-Goog-Api-Key"), r.Header.Get("X-Api-Key"), q.Get("key"), q.Get("auth_token")}
	sent := false
	for _, c := range cands {
		if c == "" {
			continue
		}
		sent = true
		for _, k := range s.opt.InferenceKeys {
			if c == k {
				return 0, ""
			}
		}
	}
	if !sent {
		return http.StatusUnauthorized, `{"error":"Missing API key"}`
	}
	return http.StatusUnauthorized, `{"error":"Invalid API key"}`
}

func (s *Server) management(w http.ResponseWriter, r *http.Request) {
	if s.opt.ManagementKey == "" {
		http.NotFound(w, r)
		return
	}
	key := r.Header.Get("X-Management-Key")
	if key == "" {
		key = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	}
	if key != s.opt.ManagementKey {
		writeJSON(w, http.StatusUnauthorized, `{"error":"invalid management key"}`)
		return
	}
	writeJSON(w, http.StatusOK, `{"files":[]}`)
}

func (s *Server) models(w http.ResponseWriter) {
	type model struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		OwnedBy string `json:"owned_by"`
	}
	out := struct {
		Object string  `json:"object"`
		Data   []model `json:"data"`
	}{Object: "list", Data: []model{}}
	for _, m := range s.opt.Models {
		out.Data = append(out.Data, model{ID: m, Object: "model", OwnedBy: "cliproxyapi"})
	}
	b, _ := json.Marshal(out)
	writeJSON(w, http.StatusOK, string(b))
}

func (s *Server) known(model string) bool {
	if len(s.opt.Models) == 0 {
		return true
	}
	for _, m := range s.opt.Models {
		if m == model {
			return true
		}
	}
	return false
}

func (s *Server) failure(model string) (Failure, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f, ok := s.fail[model]; ok {
		return f, true
	}
	f, ok := s.fail["*"]
	return f, ok
}

func (s *Server) infer(w http.ResponseWriter, r *http.Request, path, model string, stream bool) {
	if !s.known(model) {
		writeJSON(w, http.StatusNotFound, `{"error":{"message":"unknown provider for model SECRET_MODEL","type":"invalid_request_error","code":"model_not_found"}}`)
		return
	}
	f, failing := s.failure(model)
	if failing && f.StallBeforeHeaders {
		<-r.Context().Done()
		return
	}
	if failing && f.Status != 0 {
		if f.RetryAfter != "" {
			w.Header().Set("Retry-After", f.RetryAfter)
		}
		writeJSON(w, f.Status, f.Body)
		return
	}
	name := map[string]string{"/v1/chat/completions": "chat", "/v1/responses": "responses", "/v1/messages": "messages"}[path]
	if !stream {
		writeJSON(w, http.StatusOK, strings.ReplaceAll(whole[name], "{{MODEL}}", model))
		return
	}
	raw, _ := fixtures.ReadFile("testdata/" + name + ".sse")
	events := strings.SplitAfter(strings.ReplaceAll(string(raw), "{{MODEL}}", model), "\n\n")
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	for i, ev := range events {
		if ev == "" {
			continue
		}
		if failing && f.EndWithoutTerminal && terminal(ev) {
			return
		}
		_, _ = io.WriteString(w, ev)
		if flusher != nil {
			flusher.Flush()
		}
		if i == 0 && failing && f.StallAfterFirstEvent {
			<-r.Context().Done()
			return
		}
		if i == 0 && failing && f.CutAfterFirstEvent {
			_, _ = io.WriteString(w, streamError[name])
			return
		}
		if i == 0 && failing && f.DropAfterFirstEvent {
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
				}
			}
			return
		}
	}
}

// streamError is the terminal error event CLIProxyAPI writes when its upstream's stream fails after the first byte.
var streamError = map[string]string{
	"messages":  "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"SECRET_UPSTREAM_ERROR upstream stream closed before message_stop\"}}\n\n",
	"chat":      "data: {\"error\":{\"message\":\"SECRET_UPSTREAM_ERROR stream closed\",\"type\":\"server_error\",\"code\":\"internal_server_error\"}}\n\n",
	"responses": "event: error\ndata: {\"type\":\"error\",\"code\":\"server_error\",\"message\":\"SECRET_UPSTREAM_ERROR stream closed\",\"sequence_number\":1}\n\n",
}

// whole is the non-streaming reply of each protocol.
var whole = map[string]string{
	"chat": `{"id":"chatcmpl-CPAFAKE","object":"chat.completion","created":1761000000,"model":"{{MODEL}}","choices":[{"index":0,` +
		`"message":{"role":"assistant","content":"SECRET_ANSWER_TEXT"},"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":11,"completion_tokens":3,"total_tokens":14}}`,
	"responses": `{"id":"resp_CPAFAKE","object":"response","model":"{{MODEL}}","status":"completed","output":[{"id":"msg_CPAFAKE",` +
		`"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"SECRET_ANSWER_TEXT"}]}],` +
		`"usage":{"input_tokens":12,"output_tokens":4,"total_tokens":16}}`,
	"messages": `{"id":"msg_CPAFAKE","type":"message","role":"assistant","model":"{{MODEL}}","content":[{"type":"text",` +
		`"text":"SECRET_ANSWER_TEXT"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":13,"output_tokens":5}}`,
}

// terminal reports whether ev is the event that ends a fixture stream (EndWithoutTerminal leaves it out).
func terminal(ev string) bool {
	return strings.Contains(ev, "event: message_stop") || strings.Contains(ev, "event: response.completed") ||
		strings.Contains(ev, "data: [DONE]")
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}
