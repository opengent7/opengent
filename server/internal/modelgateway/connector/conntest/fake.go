package conntest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

type Request struct {
	Method, Path, Query    string
	Authorization, XAPIKey string
	NewAPIUser             string
	RequestID, AttemptID   string
	UserAgent              string
	Model                  string
	Stream                 bool
	Body                   []byte
}

type StreamFailure struct {
	Status               int
	Body                 string
	RetryAfter           string
	PingBeforeError      string
	StreamError          string
	CutAfterFirstEvent   bool
	DropAfterFirstEvent  bool
	EndWithoutTerminal   bool
	StallAfterFirstEvent bool
	StallBeforeHeaders   bool
}

type Server[F any] struct {
	*httptest.Server
	mu       sync.Mutex
	fail     map[string]F
	mfail    map[string]int
	requests []Request
}

func NewServer[F any](t testing.TB, addr string, h http.Handler) Server[F] {
	t.Helper()
	return Server[F]{
		Server: Start(t, addr, h),
		fail:   map[string]F{},
		mfail:  map[string]int{},
	}
}

func NewUnboundServer[F any](h http.Handler) Server[F] {
	return Server[F]{
		Server: httptest.NewServer(h),
		fail:   map[string]F{},
		mfail:  map[string]int{},
	}
}

func Start(t testing.TB, addr string, h http.Handler) *httptest.Server {
	t.Helper()
	s := httptest.NewUnstartedServer(h)
	if addr != "" {
		lis, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatalf("listen %s: %v", addr, err)
		}
		_ = s.Listener.Close()
		s.Listener = lis
	}
	s.Start()
	t.Cleanup(s.Close)
	return s
}

func (s *Server[F]) Fail(model string, f F) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail[model] = f
}

func (s *Server[F]) FailManagement(path string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if status == 0 {
		delete(s.mfail, path)
		return
	}
	s.mfail[path] = status
}

func (s *Server[F]) ManagementFail(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mfail[path]
}

func (s *Server[F]) Failure(model string) (F, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f, ok := s.fail[model]; ok {
		return f, true
	}
	f, ok := s.fail["*"]
	return f, ok
}

func (s *Server[F]) Recover() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.fail)
	clear(s.mfail)
}

func (s *Server[F]) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

func (s *Server[F]) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = nil
}

func (s *Server[F]) FilterRequests(keep func(Request) bool) []Request {
	var out []Request
	for _, r := range s.Requests() {
		if keep(r) {
			out = append(out, r)
		}
	}
	return out
}

func (s *Server[F]) Record(r *http.Request) (Request, int) {
	raw, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(raw))
	var meta struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.Unmarshal(raw, &meta)
	if meta.Model == "" {
		if m, act, ok := wire.ParseGeminiAction(r.URL.Path); ok {
			meta.Model = m
			meta.Stream = act == "streamGenerateContent"
		}
	}
	req := Request{
		Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery,
		Authorization: r.Header.Get("Authorization"), XAPIKey: r.Header.Get("X-Api-Key"),
		NewAPIUser: r.Header.Get("New-Api-User"),
		RequestID:  r.Header.Get("X-OpenGent-Request-Id"), AttemptID: r.Header.Get("X-OpenGent-Attempt-Id"),
		UserAgent: r.Header.Get("User-Agent"), Model: meta.Model, Stream: meta.Stream, Body: raw,
	}
	s.mu.Lock()
	s.requests = append(s.requests, req)
	n := len(s.requests)
	s.mu.Unlock()
	return req, n
}

func BearerToken(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	if parts := strings.SplitN(auth, " ", 2); len(parts) == 2 && strings.EqualFold(parts[0], "bearer") {
		return strings.TrimSpace(parts[1])
	}
	return ""
}

func WriteJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func WriteJSONValue(w http.ResponseWriter, status int, v any) {
	b, _ := json.Marshal(v)
	WriteJSON(w, status, string(b))
}

func PageBounds(page, size, total int) (int, int) {
	from := min((max(page, 1)-1)*size, total)
	return from, min(from+size, total)
}

func ProtocolName(path string) string {
	switch path {
	case "/v1/chat/completions":
		return "chat"
	case "/v1/responses":
		return "responses"
	case "/v1/messages":
		return "messages"
	default:
		if _, _, ok := wire.ParseGeminiAction(path); ok {
			return "gemini"
		}
		return ""
	}
}

func WholeResponse(name, idSuffix, model string, baseInput int) string {
	switch name {
	case "chat":
		return fmt.Sprintf(
			`{"id":"chatcmpl-%s","object":"chat.completion","created":1761000000,"model":%q,"choices":[{"index":0,`+
				`"message":{"role":"assistant","content":"SECRET_ANSWER_TEXT"},"finish_reason":"stop"}],`+
				`"usage":{"prompt_tokens":%d,"completion_tokens":3,"total_tokens":%d}}`,
			idSuffix, model, baseInput, baseInput+3,
		)
	case "responses":
		return fmt.Sprintf(
			`{"id":"resp_%s","object":"response","model":%q,"status":"completed","output":[{"id":"msg_%s",`+
				`"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"SECRET_ANSWER_TEXT"}]}],`+
				`"usage":{"input_tokens":%d,"output_tokens":4,"total_tokens":%d}}`,
			idSuffix, model, idSuffix, baseInput+1, baseInput+5,
		)
	case "messages":
		return fmt.Sprintf(
			`{"id":"msg_%s","type":"message","role":"assistant","model":%q,"content":[{"type":"text",`+
				`"text":"SECRET_ANSWER_TEXT"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":%d,"output_tokens":5}}`,
			idSuffix, model, baseInput+2,
		)
	case "gemini":
		return fmt.Sprintf(
			`{"responseId":"resp_%s","modelVersion":%q,"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"SECRET_ANSWER_TEXT"}]},"finishReason":"STOP"}],`+
				`"usageMetadata":{"promptTokenCount":%d,"candidatesTokenCount":6,"totalTokenCount":%d}}`,
			idSuffix, model, baseInput+3, baseInput+9,
		)
	default:
		return `{}`
	}
}

func TerminalSSE(ev string) bool {
	return strings.Contains(ev, "event: message_stop") || strings.Contains(ev, "event: response.completed") ||
		strings.Contains(ev, "data: [DONE]") || strings.Contains(ev, `"finishReason":"STOP"`)
}

func ServeInference(w http.ResponseWriter, r *http.Request, fixtures fs.FS, name, idSuffix, model string, baseInput int, stream, failing bool, f StreamFailure) {
	if failing && f.StallBeforeHeaders {
		<-r.Context().Done()
		return
	}
	if failing && f.Status != 0 {
		if f.RetryAfter != "" {
			w.Header().Set("Retry-After", f.RetryAfter)
		}
		WriteJSON(w, f.Status, f.Body)
		return
	}
	if !stream {
		WriteJSON(w, http.StatusOK, WholeResponse(name, idSuffix, model, baseInput))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	flush := func() {
		if flusher != nil {
			flusher.Flush()
		}
	}
	if failing && f.PingBeforeError != "" {
		_, _ = io.WriteString(w, f.PingBeforeError)
		flush()
		_, _ = io.WriteString(w, f.StreamError)
		return
	}
	raw, _ := fs.ReadFile(fixtures, "testdata/"+name+".sse")
	events := strings.SplitAfter(strings.ReplaceAll(string(raw), "{{MODEL}}", model), "\n\n")
	for i, ev := range events {
		if ev == "" {
			continue
		}
		if failing && f.EndWithoutTerminal && TerminalSSE(ev) {
			return
		}
		_, _ = io.WriteString(w, ev)
		flush()
		if i > 0 || !failing {
			continue
		}
		switch {
		case f.StallAfterFirstEvent:
			<-r.Context().Done()
			return
		case f.CutAfterFirstEvent:
			_, _ = io.WriteString(w, f.StreamError)
			return
		case f.DropAfterFirstEvent:
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
				}
			}
			return
		}
	}
}
