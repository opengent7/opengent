// Package newapitest 是 New API v1.0.0-rc.44（633b4c5b190d）推理 API 的 httptest 假后端（阶段 2 第 2 步的外部 fixture），
// 供 connector 单元测试、Gateway 测试与集成测试共用；真实冒烟也用它充当 New API 渠道的上游。它按固定版本的源码模拟
// connector 用到的接口面，不含真实凭据：
//
//   - 推理：POST /v1/chat/completions、/v1/responses、/v1/messages（流式 SSE 与非流式 JSON），GET /v1/models
//     （router/relay-router.go；/v1/responses 由 router/task-plugin-protocol-router.go 注册，没有插件接管时回落到 Relay）。
//   - 推理鉴权（middleware/auth.go 的 TokenAuth）：/v1/messages 与 /v1/models 上 x-api-key 会覆盖 Authorization；
//     取 Authorization 去掉 Bearer 与 `sk-` 前缀，再按 `-` 截取第一段（其余段是管理员令牌指定渠道用的）。令牌不存在或不可用
//     时 401 `{"error":{"code":"","message":"Invalid token (request id: …)","type":"new_api_error"}}`——这类中间件错误在所有
//     路径上都是 OpenAI 错误格式（middleware/utils.go 的 abortWithOpenAiMessage）。
//   - 分发（middleware/distributor.go、service/channel_select.go）：没有渠道提供该模型时 503 `model_not_found`
//     （OpenAI 错误格式，不是 404）。
//   - Relay 阶段的错误（controller/relay.go）：/v1/messages 上是 Claude 格式 `{"type":"error","error":{"type","message"}}`
//     （错误码不出现），其余路径是 OpenAI 格式 `{"error":{"message","type","param","code"}}`；渠道上游的错误按上游状态码透传，
//     额度不足为 403 `insufficient_user_quota`。
//   - /api/*（管理面，PAT 或控制台会话 + New-Api-User）：只接受 Options.ManagementKey；用来断言 connector 从不调用它。
//   - 错误与流内失败用 Fail 按模型注入（Failure 构造函数），或首字节后中断 / 停住。
//
// 答复正文带 SECRET_ 标记，用来断言正文只到达客户端，不进入日志、事件与错误。
package newapitest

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
	// Status 与 Body 是错误回复（首字节之前）；Status 为 0 时不回错误。ClaudeBody 非空时用于 /v1/messages
	// （New API 在 Relay 阶段按客户端协议渲染错误）。
	Status     int
	Body       string
	ClaudeBody string
	RetryAfter string
	// CutAfterFirstEvent 表示回 200、写出第一个 SSE 事件后失败：New API 在已写出的流后面直接追加错误 JSON（gin 的 c.JSON，
	// 没有 SSE 帧）后结束。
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

const requestIDSuffix = " (request id: 20261022000000000000000FAKE)"

// InvalidToken 是令牌不存在、已禁用、已过期或额度用尽时 TokenAuth 的回复。
func InvalidToken() Failure {
	return Failure{Status: http.StatusUnauthorized, Body: `{"error":{"code":"","message":"Invalid token` + requestIDSuffix + `","type":"new_api_error"}}`}
}

// TokenModelForbidden 是令牌开启了模型限制且不含该模型时分发器的 403（OpenAI 格式）。
func TokenModelForbidden() Failure {
	return Failure{
		Status: http.StatusForbidden,
		Body:   `{"error":{"code":"","message":"This token has no access to model SECRET_MODEL` + requestIDSuffix + `","type":"new_api_error"}}`,
	}
}

// NoAvailableChannel 是分组下没有可用渠道时分发器的 503 model_not_found（OpenAI 格式，所有路径相同）。
func NoAvailableChannel() Failure {
	return Failure{
		Status: http.StatusServiceUnavailable,
		Body: `{"error":{"code":"model_not_found","message":"No available channel for model SECRET_MODEL under group default (distributor)` +
			requestIDSuffix + `","type":"new_api_error"}}`,
	}
}

// InsufficientQuota 是用户额度不足时计费会话的 403（service/billing_session.go）。
func InsufficientQuota() Failure {
	return Failure{
		Status: http.StatusForbidden,
		Body: `{"error":{"message":"Insufficient user quota, remaining quota: SECRET_QUOTA` + requestIDSuffix + `","type":"new_api_error",` +
			`"param":"","code":"insufficient_user_quota"}}`,
		ClaudeBody: `{"error":{"type":"new_api_error","message":"Insufficient user quota, remaining quota: SECRET_QUOTA` + requestIDSuffix + `"},"type":"error"}`,
	}
}

// UpstreamRateLimited 是渠道上游 429 透传（上游错误对象的 type 保留，消息里是上游原文）。New API 不转发上游的
// Retry-After；retryAfter 为空时不带。
func UpstreamRateLimited(retryAfter string) Failure {
	return Failure{
		Status: http.StatusTooManyRequests, RetryAfter: retryAfter,
		Body: `{"error":{"message":"SECRET_UPSTREAM_ERROR rate limited` + requestIDSuffix + `","type":"rate_limit_error","param":"",` +
			`"code":"rate_limit_exceeded"}}`,
		ClaudeBody: `{"type":"error","error":{"type":"rate_limit_error","message":"SECRET_UPSTREAM_ERROR rate limited` + requestIDSuffix + `"}}`,
	}
}

// UpstreamRequestFailed 是 New API 连不上渠道上游时的 500（do_request_failed）。
func UpstreamRequestFailed() Failure {
	return Failure{
		Status: http.StatusInternalServerError,
		Body: `{"error":{"message":"upstream error: do request failed` + requestIDSuffix + `","type":"new_api_error","param":"",` +
			`"code":"do_request_failed"}}`,
		ClaudeBody: `{"error":{"type":"new_api_error","message":"upstream error: do request failed` + requestIDSuffix + `"},"type":"error"}`,
	}
}

// Request 是假后端收到的一个请求（只有测试需要断言的元数据）。
type Request struct {
	Method, Path, Query string
	// Authorization、XAPIKey 是收到的认证头原值。
	Authorization, XAPIKey string
	NewAPIUser             string
	RequestID, AttemptID   string
	UserAgent              string
	Model                  string
	Stream                 bool
	// Body 是收到的正文（只用于断言 connector 没有改写正文之外的内容）。
	Body []byte
}

// Options 配置假后端。
type Options struct {
	// Tokens 是可用的推理令牌（与 New API 一样不含 `sk-` 前缀；请求里带不带前缀都接受）。
	Tokens []string
	// ManagementKey 是管理面的 PAT（为空时 /api/* 一律 401）。
	ManagementKey string
	// Models 是有渠道提供的模型；为空时接受任何模型。
	Models []string
	// Addr 是监听地址；为空时监听回环的随机端口（冒烟测试用它让容器里的真实 New API 把它当作渠道上游）。
	Addr string
}

// Server 是假 New API。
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
		XAPIKey: r.Header.Get("X-Api-Key"), NewAPIUser: r.Header.Get("New-Api-User"),
		RequestID: r.Header.Get("X-OpenGent-Request-Id"), AttemptID: r.Header.Get("X-OpenGent-Attempt-Id"),
		UserAgent: r.Header.Get("User-Agent"), Model: meta.Model, Stream: meta.Stream, Body: raw,
	})
	s.mu.Unlock()
	w.Header().Set("X-New-Api-Version", "v1.0.0-rc.44")
	w.Header().Set("X-Oneapi-Request-Id", "20261022000000000000000FAKE")

	path := r.URL.Path
	switch {
	case strings.HasPrefix(path, "/api/"):
		s.management(w, r)
		return
	case !strings.HasPrefix(path, "/v1/"):
		http.NotFound(w, r)
		return
	}
	if !s.authenticate(r) {
		writeJSON(w, http.StatusUnauthorized, InvalidToken().Body)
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

// authenticate follows TokenAuth: on /v1/messages and /v1/models x-api-key replaces Authorization; the key is
// Authorization without "Bearer " and "sk-", up to the first "-".
func (s *Server) authenticate(r *http.Request) bool {
	key := r.Header.Get("Authorization")
	if strings.Contains(r.URL.Path, "/v1/messages") || strings.Contains(r.URL.Path, "/v1/models") {
		if k := r.Header.Get("X-Api-Key"); k != "" {
			key = "Bearer " + k
		}
	}
	if strings.HasPrefix(key, "Bearer ") || strings.HasPrefix(key, "bearer ") {
		key = strings.TrimSpace(key[7:])
	}
	key = strings.TrimPrefix(key, "sk-")
	key, _, _ = strings.Cut(key, "-")
	if key == "" {
		return false
	}
	for _, t := range s.opt.Tokens {
		if strings.TrimPrefix(t, "sk-") == key {
			return true
		}
	}
	return false
}

func (s *Server) management(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if s.opt.ManagementKey == "" || key != s.opt.ManagementKey || r.Header.Get("New-Api-User") == "" {
		writeJSON(w, http.StatusUnauthorized, `{"success":false,"message":"unauthorized"}`)
		return
	}
	writeJSON(w, http.StatusOK, `{"success":true,"message":"","data":[]}`)
}

func (s *Server) models(w http.ResponseWriter) {
	type model struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int64  `json:"created"`
		OwnedBy string `json:"owned_by"`
	}
	out := struct {
		Data    []model `json:"data"`
		Object  string  `json:"object"`
		Success bool    `json:"success"`
	}{Data: []model{}, Object: "list", Success: true}
	for _, m := range s.opt.Models {
		out.Data = append(out.Data, model{ID: m, Object: "model", Created: 1626777600, OwnedBy: "custom"})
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
		writeJSON(w, http.StatusServiceUnavailable, NoAvailableChannel().Body)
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
		body := f.Body
		if path == "/v1/messages" && f.ClaudeBody != "" {
			body = f.ClaudeBody
		}
		writeJSON(w, f.Status, body)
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
			body := UpstreamRequestFailed().Body
			if name == "messages" {
				body = UpstreamRequestFailed().ClaudeBody
			}
			_, _ = io.WriteString(w, strings.Replace(body, "upstream error", "SECRET_UPSTREAM_ERROR", 1))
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

// whole is the non-streaming reply of each protocol.
var whole = map[string]string{
	"chat": `{"id":"chatcmpl-NAPIFAKE","object":"chat.completion","created":1761000000,"model":"{{MODEL}}","choices":[{"index":0,` +
		`"message":{"role":"assistant","content":"SECRET_ANSWER_TEXT"},"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":11,"completion_tokens":3,"total_tokens":14}}`,
	"responses": `{"id":"resp_NAPIFAKE","object":"response","model":"{{MODEL}}","status":"completed","output":[{"id":"msg_NAPIFAKE",` +
		`"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"SECRET_ANSWER_TEXT"}]}],` +
		`"usage":{"input_tokens":12,"output_tokens":4,"total_tokens":16}}`,
	"messages": `{"id":"msg_NAPIFAKE","type":"message","role":"assistant","model":"{{MODEL}}","content":[{"type":"text",` +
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
