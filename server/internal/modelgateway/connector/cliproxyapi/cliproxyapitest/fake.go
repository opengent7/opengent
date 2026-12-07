package cliproxyapitest

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

//go:embed testdata/*.sse
var fixtures embed.FS

type Failure struct {
	Status               int
	Body                 string
	RetryAfter           string
	CutAfterFirstEvent   bool
	DropAfterFirstEvent  bool
	EndWithoutTerminal   bool
	StallAfterFirstEvent bool
	StallBeforeHeaders   bool
}

func InvalidKey() Failure {
	return Failure{Status: http.StatusUnauthorized, Body: `{"error":"Invalid API key"}`}
}

func RateLimited(retryAfter string) Failure {
	return Failure{
		Status: http.StatusTooManyRequests, RetryAfter: retryAfter,
		Body: `{"type":"error","error":{"type":"rate_limit_error","message":"SECRET_UPSTREAM_ERROR quota of SECRET_ACCOUNT"}}`,
	}
}

func UpstreamAuthRequired() Failure {
	return Failure{
		Status: http.StatusUnauthorized,
		Body: `{"error":{"message":"SECRET_UPSTREAM_ERROR refresh token of SECRET_ACCOUNT revoked","type":"authentication_error",` +
			`"code":"upstream_authentication_required","retryable":false}}`,
	}
}

func NoAuthAvailable() Failure {
	return Failure{
		Status: http.StatusInternalServerError,
		Body: `{"error":{"message":"auth_not_found: no auth available (providers=claude, model=SECRET_MODEL; last upstream error: SECRET_UPSTREAM_ERROR)",` +
			`"type":"server_error","code":"internal_server_error"}}`,
	}
}

type Request struct {
	Method, Path, Query    string
	Authorization, XAPIKey string
	RequestID, AttemptID   string
	UserAgent              string
	Model                  string
	Stream                 bool
	Body                   []byte
}

type Options struct {
	InferenceKeys            []string
	ManagementKey            string
	ManagementKeyHash        string
	RemoteManagementDisabled bool
	Credentials              []Credential
	Version                  string
	Models                   []string
	Addr                     string
	ReloadDelay              time.Duration
}

type Credential struct {
	ID, Name, Provider, Label, Status string
	Disabled, Unavailable             bool
	AccountType, Account              string
	Success, Failed                   int64
	QuotaSignals                      map[string]string
	ModelQuotas                       map[string]map[string]string
	NextRetry                         time.Time
	LastRefresh                       time.Time
}

const (
	MaxManagementFailures = 5
	BanDuration           = 30 * time.Minute
)

type Server struct {
	*httptest.Server
	opt            Options
	mu             sync.Mutex
	fail           map[string]Failure
	requests       []Request
	failures       int
	bannedUntil    time.Time
	bans           int
	keys, active   []string
	rev            int
	activeAt       time.Time
	pending        []string
	conflictWrites int
	failWrite      int
}

func (s *Server) ConflictWrites(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conflictWrites = n
}

func (s *Server) FailConfigWrite(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failWrite = status
}

func (s *Server) APIKeys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.keys...)
}

func (s *Server) SetAPIKeys(keys []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys, s.active, s.pending = append([]string(nil), keys...), append([]string(nil), keys...), nil
	s.rev++
}

func (s *Server) activeKeys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending != nil && !time.Now().Before(s.activeAt) {
		s.active, s.pending = s.pending, nil
	}
	return s.active
}

func (s *Server) etagLocked() string {
	sum := sha256.Sum256([]byte(strings.Join(s.keys, "\n") + "#" + strconv.Itoa(s.rev)))
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func (s *Server) apiKeys(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Method == http.MethodGet {
		w.Header().Set("ETag", s.etagLocked())
		b, _ := json.Marshal(s.keys)
		writeJSON(w, http.StatusOK, string(b))
		return
	}
	if s.conflictWrites > 0 {
		s.conflictWrites--
		s.rev++
	}
	if st := s.failWrite; st != 0 {
		s.failWrite = 0
		writeJSON(w, st, `{"error":"write_failed","message":"SECRET_WRITE_ERROR"}`)
		return
	}
	if v := r.Header.Values("If-Match"); len(v) > 0 && strings.TrimSpace(strings.Join(v, ",")) != s.etagLocked() {
		w.Header().Set("ETag", s.etagLocked())
		writeJSON(w, http.StatusPreconditionFailed, `{"error":"precondition_failed"}`)
		return
	}
	var keys []string
	if err := json.NewDecoder(r.Body).Decode(&keys); err != nil {
		writeJSON(w, http.StatusBadRequest, `{"error":"invalid_body"}`)
		return
	}
	s.keys, s.pending, s.activeAt = keys, append([]string(nil), keys...), time.Now().Add(s.opt.ReloadDelay)
	if s.pending == nil {
		s.pending = []string{}
	}
	s.rev++
	w.Header().Set("ETag", s.etagLocked())
	writeJSON(w, http.StatusOK, `{"status":"ok","config-version":8}`)
}

func (s *Server) Bans() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bans
}

func (s *Server) ManagementRequests() []Request {
	var out []Request
	for _, r := range s.Requests() {
		if strings.HasPrefix(r.Path, "/v8/management") || strings.HasPrefix(r.Path, "/v0/management") {
			out = append(out, r)
		}
	}
	return out
}

func New(t testing.TB, opt Options) *Server {
	t.Helper()
	s := &Server{opt: opt, fail: map[string]Failure{}}
	s.keys, s.active = append([]string(nil), opt.InferenceKeys...), append([]string(nil), opt.InferenceKeys...)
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

func (s *Server) Fail(model string, f Failure) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail[model] = f
}

func (s *Server) Recover() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.fail)
}

func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

func (s *Server) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = nil
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(raw))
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
		for _, k := range s.activeKeys() {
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
	if s.opt.ManagementKey == "" && s.opt.ManagementKeyHash == "" {
		http.NotFound(w, r)
		return
	}
	version := s.opt.Version
	if version == "" {
		version = "v8.0.36"
	}
	w.Header().Set("X-CPA-VERSION", version)
	if status, msg := s.authenticateManagement(r); status != 0 {
		b, _ := json.Marshal(map[string]string{"error": msg})
		writeJSON(w, status, string(b))
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/v8/management/credentials" {
		s.credentials(w, r)
		return
	}
	if (r.Method == http.MethodGet || r.Method == http.MethodPut) && r.URL.Path == "/v8/management/config/access/api-keys" {
		s.apiKeys(w, r)
		return
	}
	writeJSON(w, http.StatusOK, `{"SECRET_CONFIG":"api-keys: [SECRET_CLIENT_KEY]"}`)
}

func (s *Server) authenticateManagement(r *http.Request) (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if !s.bannedUntil.IsZero() {
		if now.Before(s.bannedUntil) {
			return http.StatusForbidden, "IP banned due to too many failed attempts. Try again in 30m0s"
		}
		s.bannedUntil, s.failures = time.Time{}, 0
	}
	if s.opt.RemoteManagementDisabled {
		return http.StatusForbidden, "remote management disabled"
	}
	provided := ""
	if parts := strings.SplitN(r.Header.Get("Authorization"), " ", 2); len(parts) == 2 && strings.EqualFold(parts[0], "bearer") {
		provided = parts[1]
	} else if ah := r.Header.Get("Authorization"); ah != "" {
		provided = ah
	}
	if provided == "" {
		provided = r.Header.Get("X-Management-Key")
	}
	fail := func(msg string) (int, string) {
		s.failures++
		if s.failures >= MaxManagementFailures {
			s.bannedUntil, s.failures = now.Add(BanDuration), 0
			s.bans++
		}
		return http.StatusUnauthorized, msg
	}
	switch {
	case provided == "":
		return fail("missing management key")
	case s.opt.ManagementKey != "" && provided == s.opt.ManagementKey:
	case s.opt.ManagementKeyHash != "" && bcrypt.CompareHashAndPassword([]byte(s.opt.ManagementKeyHash), []byte(provided)) == nil:
	default:
		return fail("invalid management key")
	}
	s.failures = 0
	return 0, ""
}

func (s *Server) credentials(w http.ResponseWriter, r *http.Request) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	size, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	paged := page > 0 || size > 0
	page, size = max(page, 1), max(size, 0)
	if size == 0 {
		size = 50
	}
	all := s.opt.Credentials
	from, to := 0, len(all)
	if paged {
		from = min((page-1)*size, len(all))
		to = min(from+size, len(all))
	}
	files := []map[string]any{}
	for i, c := range all[from:to] {
		e := map[string]any{
			"id": c.ID, "auth_index": from + i, "name": c.Name, "type": c.Provider, "provider": c.Provider, "label": c.Label,
			"status": c.Status, "status_message": "SECRET_STATUS_MESSAGE refresh token revoked", "disabled": c.Disabled,
			"unavailable": c.Unavailable, "runtime_only": false, "source": "file", "size": 1024, "success": c.Success, "failed": c.Failed,
			"recent_requests": []any{}, "path": "/root/.cli-proxy-api/SECRET_PATH-" + c.Name, "project_id": "SECRET_PROJECT",
			"note": "SECRET_NOTE", "priority": 1, "email": "SECRET_EMAIL@example.com",
			"id_token": map[string]any{"chatgpt_account_id": "SECRET_CLAIM_ACCOUNT", "plan_type": "SECRET_CLAIM_PLAN"},
			"quota":    map[string]any{"observed_at": time.Now().UTC(), "signals": c.QuotaSignals},
		}
		if c.AccountType != "" {
			e["account_type"], e["account"] = c.AccountType, c.Account
		}
		if len(c.ModelQuotas) > 0 {
			mq := map[string]any{}
			for m, sig := range c.ModelQuotas {
				mq[m] = map[string]any{"observed_at": time.Now().UTC(), "signals": sig}
			}
			e["model_quotas"] = mq
		}
		if !c.NextRetry.IsZero() {
			e["next_retry_after"] = c.NextRetry
		}
		if !c.LastRefresh.IsZero() {
			e["last_refresh"] = c.LastRefresh
		}
		files = append(files, e)
	}
	out := map[string]any{"observed_at": time.Now().UTC(), "files": files}
	if paged {
		out["total"], out["page"], out["page_size"], out["has_more"] = len(all), page, size, to < len(all)
	}
	b, _ := json.Marshal(out)
	writeJSON(w, http.StatusOK, string(b))
}

func HashKey(t testing.TB, key string) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(key), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return string(h)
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

var streamError = map[string]string{
	"messages":  "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"SECRET_UPSTREAM_ERROR upstream stream closed before message_stop\"}}\n\n",
	"chat":      "data: {\"error\":{\"message\":\"SECRET_UPSTREAM_ERROR stream closed\",\"type\":\"server_error\",\"code\":\"internal_server_error\"}}\n\n",
	"responses": "event: error\ndata: {\"type\":\"error\",\"code\":\"server_error\",\"message\":\"SECRET_UPSTREAM_ERROR stream closed\",\"sequence_number\":1}\n\n",
}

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

func terminal(ev string) bool {
	return strings.Contains(ev, "event: message_stop") || strings.Contains(ev, "event: response.completed") ||
		strings.Contains(ev, "data: [DONE]")
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}
