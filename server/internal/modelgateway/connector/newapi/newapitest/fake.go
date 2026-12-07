package newapitest

import (
	"bytes"
	"cmp"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

//go:embed testdata/*.sse
var fixtures embed.FS

type Failure struct {
	Status               int
	Body                 string
	ClaudeBody           string
	RetryAfter           string
	CutAfterFirstEvent   bool
	DropAfterFirstEvent  bool
	EndWithoutTerminal   bool
	StallAfterFirstEvent bool
	StallBeforeHeaders   bool
}

const requestIDSuffix = " (request id: 20261022000000000000000FAKE)"

func InvalidToken() Failure {
	return Failure{Status: http.StatusUnauthorized, Body: `{"error":{"code":"","message":"Invalid token` + requestIDSuffix + `","type":"new_api_error"}}`}
}

func TokenModelForbidden() Failure {
	return Failure{
		Status: http.StatusForbidden,
		Body:   `{"error":{"code":"","message":"This token has no access to model SECRET_MODEL` + requestIDSuffix + `","type":"new_api_error"}}`,
	}
}

func NoAvailableChannel() Failure {
	return Failure{
		Status: http.StatusServiceUnavailable,
		Body: `{"error":{"code":"model_not_found","message":"No available channel for model SECRET_MODEL under group default (distributor)` +
			requestIDSuffix + `","type":"new_api_error"}}`,
	}
}

func InsufficientQuota() Failure {
	return Failure{
		Status: http.StatusForbidden,
		Body: `{"error":{"message":"Insufficient user quota, remaining quota: SECRET_QUOTA` + requestIDSuffix + `","type":"new_api_error",` +
			`"param":"","code":"insufficient_user_quota"}}`,
		ClaudeBody: `{"error":{"type":"new_api_error","message":"Insufficient user quota, remaining quota: SECRET_QUOTA` + requestIDSuffix + `"},"type":"error"}`,
	}
}

func UpstreamRateLimited(retryAfter string) Failure {
	return Failure{
		Status: http.StatusTooManyRequests, RetryAfter: retryAfter,
		Body: `{"error":{"message":"SECRET_UPSTREAM_ERROR rate limited` + requestIDSuffix + `","type":"rate_limit_error","param":"",` +
			`"code":"rate_limit_exceeded"}}`,
		ClaudeBody: `{"type":"error","error":{"type":"rate_limit_error","message":"SECRET_UPSTREAM_ERROR rate limited` + requestIDSuffix + `"}}`,
	}
}

func UpstreamRequestFailed() Failure {
	return Failure{
		Status: http.StatusInternalServerError,
		Body: `{"error":{"message":"upstream error: do request failed` + requestIDSuffix + `","type":"new_api_error","param":"",` +
			`"code":"do_request_failed"}}`,
		ClaudeBody: `{"error":{"type":"new_api_error","message":"upstream error: do request failed` + requestIDSuffix + `"},"type":"error"}`,
	}
}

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

type Options struct {
	Tokens          []string
	ManagementKey   string
	Models          []string
	Addr            string
	TokenUsage      map[string]TokenUsage
	DisabledTokens  []string
	Version         string
	Users           map[int]User
	PATs            map[string]PAT
	Logs            []LogEntry
	QuotaData       []QuotaRow
	Groups          map[string]GroupRatio
	GroupModels     []string
	Pricing         []PricedModel
	PricingDisabled bool
	Channels        []Channel
	AllGroups       []string
	EnabledModels   []string
	ServerAddress   string
	TokenRecords    []TokenRecord
	MaxUserTokens   int
	QuotaPerUnit    string
}

type Channel struct {
	ID     int
	Type   int
	Status int
	Name   string
	Group  string
}

var adminRoutes = map[string]string{
	"GET " + ChannelsPath:      "channel:read",
	"GET " + EnabledModelsPath: "channel:read",
	"GET " + AllGroupsPath:     "group:read",
	"GET " + DataAllPath:       "log:read",
	"GET " + LogAllPath:        "log:read",
}

const (
	ChannelsPath      = "/api/channel/"
	EnabledModelsPath = "/api/channel/models_enabled"
	AllGroupsPath     = "/api/group/"
	DataAllPath       = "/api/data/"
	LogAllPath        = "/api/log/"
	StatusPath        = "/api/status"
)

type LogEntry struct {
	UserID                                                  int
	RequestID                                               string
	CreatedAt                                               int64
	Type                                                    int
	Model, Group, TokenName                                 string
	TokenID, PromptTokens, CompletionTokens, Quota, UseTime int64
	Stream                                                  bool
}

type QuotaRow struct {
	UserID                  int
	Model                   string
	CreatedAt               int64
	Count, Quota, TokenUsed int64
}

type GroupRatio struct {
	Ratio float64
	Auto  bool
}

type PricedModel struct {
	Model                                   string
	QuotaType                               int
	ModelRatio, CompletionRatio, ModelPrice float64
	CacheRatio                              *float64
	Groups                                  []string
}

type User struct {
	Username                       string
	DisplayName                    string
	Email                          string
	AffCode                        string
	Role                           int
	Group                          string
	Quota, UsedQuota, RequestCount int64
	Disabled                       bool
}

type PAT struct {
	UserID  int
	Scopes  []string
	Expired bool
}

var patRoutes = map[string]string{
	"GET " + SelfPath:       "profile:read",
	"GET " + DataSelfPath:   "usage:read",
	"GET " + LogSelfPath:    "usage:read",
	"GET " + GroupsPath:     "profile:read",
	"GET " + UserModelsPath: "profile:read",
	"GET " + PricingPath:    "",
}

const (
	DataSelfPath   = "/api/data/self"
	LogSelfPath    = "/api/log/self"
	GroupsPath     = "/api/user/self/groups"
	UserModelsPath = "/api/user/models"
	PricingPath    = "/api/pricing"
)

const SelfPath = "/api/user/self"

type TokenUsage struct {
	Remain, Used int64
	Unlimited    bool
	ExpiresAt    int64
}

const TokenUsagePath = "/api/usage/token/" //nolint:gosec // G101: an endpoint path, not a credential

type Server struct {
	*httptest.Server
	opt         Options
	mu          sync.Mutex
	fail        map[string]Failure
	mfail       map[string]int
	requests    []Request
	records     []TokenRecord
	nextTokenID int
	tokenFail   map[string]int
	version     string
}

func (s *Server) SetVersion(v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.version = v
}

func New(t testing.TB, opt Options) *Server {
	t.Helper()
	s := &Server{opt: opt, fail: map[string]Failure{}, mfail: map[string]int{}, tokenFail: map[string]int{}}
	s.records = slices.Clone(opt.TokenRecords)
	for _, t := range s.records {
		s.nextTokenID = max(s.nextTokenID, t.ID)
	}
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

func (s *Server) FailManagement(path string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mfail[path] = status
}

func (s *Server) Recover() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.fail)
	clear(s.mfail)
}

func (s *Server) ManagementRequests() []Request {
	var out []Request
	for _, r := range s.Requests() {
		if strings.HasPrefix(r.Path, "/api/") {
			out = append(out, r)
		}
	}
	return out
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

const RequestIDHeader = "X-Oneapi-Request-Id"

func RequestID(n int) string { return fmt.Sprintf("20261025000000%012dFAKE", n) }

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
		XAPIKey: r.Header.Get("X-Api-Key"), NewAPIUser: r.Header.Get("New-Api-User"),
		RequestID: r.Header.Get("X-OpenGent-Request-Id"), AttemptID: r.Header.Get("X-OpenGent-Attempt-Id"),
		UserAgent: r.Header.Get("User-Agent"), Model: meta.Model, Stream: meta.Stream, Body: raw,
	})
	n := len(s.requests)
	version := cmp.Or(s.version, s.opt.Version)
	s.mu.Unlock()
	if version == "" {
		version = "v1.0.0-rc.44"
	}
	w.Header().Set("X-New-Api-Version", version)
	w.Header().Set(RequestIDHeader, RequestID(n))

	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == TokenUsagePath:
		s.tokenUsage(w, r)
		return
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
	token, ok := s.token(key)
	return ok && !slices.ContainsFunc(s.opt.DisabledTokens, func(t string) bool { return strings.TrimPrefix(t, "sk-") == token })
}

func (s *Server) tokenUsage(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	failStatus := s.mfail[TokenUsagePath]
	s.mu.Unlock()
	if failStatus != 0 {
		writeJSON(w, failStatus, `{"success":false,"message":"SECRET_MANAGEMENT_ERROR"}`)
		return
	}
	auth := r.Header.Get("Authorization")
	if auth == "" {
		writeJSON(w, http.StatusUnauthorized, `{"success":false,"message":"未提供令牌"}`)
		return
	}
	key := auth
	if strings.HasPrefix(key, "Bearer ") || strings.HasPrefix(key, "bearer ") {
		key = strings.TrimSpace(key[7:])
	}
	key = strings.TrimPrefix(key, "sk-")
	key, _, _ = strings.Cut(key, "-")
	token, ok := s.token(key)
	if !ok || slices.ContainsFunc(s.opt.DisabledTokens, func(t string) bool { return strings.TrimPrefix(t, "sk-") == token }) {
		writeJSON(w, http.StatusUnauthorized, `{"success":false,"message":"无效的令牌"}`)
		return
	}
	parts := strings.Split(auth, " ")
	if len(parts) != 2 || strings.ToLower(parts[0]) != "bearer" || strings.TrimPrefix(parts[1], "sk-") != token {
		writeJSON(w, http.StatusOK, `{"success":false,"message":"获取令牌信息失败"}`)
		return
	}
	u := s.opt.TokenUsage[token]
	if _, set := s.opt.TokenUsage[token]; !set {
		u = TokenUsage{Unlimited: true}
	}
	b, _ := json.Marshal(map[string]any{
		"code": true, "message": "ok",
		"data": map[string]any{
			"object": "token_usage", "name": cmp.Or(s.recordName(token), "SECRET_TOKEN_NAME"), "total_granted": u.Remain + u.Used, "total_used": u.Used,
			"total_available": u.Remain, "unlimited_quota": u.Unlimited,
			"model_limits": map[string]bool{"SECRET_MODEL_LIMIT": true}, "model_limits_enabled": false, "expires_at": u.ExpiresAt,
		},
	})
	writeJSON(w, http.StatusOK, string(b))
}

func (s *Server) token(key string) (string, bool) {
	if key == "" {
		return "", false
	}
	if s.recordByKey(key) >= 0 {
		return key, true
	}
	for _, t := range s.opt.Tokens {
		if t = strings.TrimPrefix(t, "sk-"); t == key {
			return t, true
		}
	}
	return "", false
}

func (s *Server) patUser(w http.ResponseWriter, r *http.Request) (int, User, bool) {
	return s.patUserScope(w, r, patRoutes[r.Method+" "+r.URL.Path])
}

func (s *Server) patUserScope(w http.ResponseWriter, r *http.Request, scope string) (int, User, bool) {
	raw := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	pat, found := s.opt.PATs[raw]
	user, exists := s.opt.Users[pat.UserID]
	switch {
	case !strings.HasPrefix(raw, "nap_") || !found || !exists:
		writeJSON(w, http.StatusUnauthorized, `{"success":false,"code":"AUTH_UNAUTHORIZED","message":"Unauthorized, invalid access token"}`)
		return 0, User{}, false
	case pat.Expired:
		writeJSON(w, http.StatusUnauthorized, `{"success":false,"code":"ACCESS_TOKEN_EXPIRED","message":"Unauthorized, the access token has expired"}`)
		return 0, User{}, false
	case user.Disabled:
		writeJSON(w, http.StatusUnauthorized, `{"success":false,"code":"AUTH_USER_DISABLED","message":"User has been banned"}`)
		return 0, User{}, false
	}
	if scope != "" && !slices.Contains(pat.Scopes, scope) {
		writeJSON(w, http.StatusForbidden, `{"success":false,"code":"ACCESS_TOKEN_SCOPE_DENIED","message":"The access token lacks the required permission: `+scope+`"}`)
		return 0, User{}, false
	}
	return pat.UserID, user, true
}

func (s *Server) self(w http.ResponseWriter, id int, u User) {
	b, _ := json.Marshal(map[string]any{
		"success": true, "message": "",
		"data": map[string]any{
			"id": id, "username": u.Username, "display_name": u.DisplayName, "has_password": true, "role": u.Role, "status": 1,
			"email": u.Email, "github_id": "SECRET_GITHUB_ID", "discord_id": "", "oidc_id": "", "wechat_id": "", "telegram_id": "",
			"group": u.Group, "quota": u.Quota, "used_quota": u.UsedQuota, "request_count": u.RequestCount, "aff_code": u.AffCode,
			"aff_count": 0, "aff_quota": 0, "aff_history_quota": 0, "inviter_id": 0, "linux_do_id": "", "setting": `{"SECRET_SETTING":1}`,
			"stripe_customer": "SECRET_STRIPE", "sidebar_modules": "", "permissions": map[string]any{"sidebar_settings": true},
		},
	})
	writeJSON(w, http.StatusOK, string(b))
}

func (s *Server) management(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	failStatus := s.mfail[r.URL.Path]
	s.mu.Unlock()
	if failStatus != 0 {
		writeJSON(w, failStatus, `{"success":false,"message":"SECRET_MANAGEMENT_ERROR"}`)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == StatusPath {
		s.status(w)
		return
	}
	if op, id := tokenOp(r); op != "" {
		user, _, ok := s.patUserScope(w, r, tokenRoutes[op])
		if !ok {
			return
		}
		s.tokens(w, r, op, id, user)
		return
	}
	if scope, admin := adminRoutes[r.Method+" "+r.URL.Path]; admin {
		_, u, ok := s.patUserScope(w, r, scope)
		if !ok {
			return
		}
		if u.Role < 10 {
			writeJSON(w, http.StatusForbidden, `{"success":false,"code":"AUTH_INSUFFICIENT_PRIVILEGE","message":"Unauthorized, insufficient privileges"}`)
			return
		}
		switch r.URL.Path {
		case ChannelsPath:
			s.channels(w, r)
		case EnabledModelsPath:
			writeData(w, s.opt.EnabledModels)
		case AllGroupsPath:
			writeData(w, s.opt.AllGroups)
		case DataAllPath:
			s.dataSelf(w, r, 0, User{})
		case LogAllPath:
			s.logSelf(w, r, 0, User{})
		}
		return
	}
	if _, self := patRoutes[r.Method+" "+r.URL.Path]; self {
		id, u, ok := s.patUser(w, r)
		if !ok {
			return
		}
		switch r.URL.Path {
		case SelfPath:
			s.self(w, id, u)
		case DataSelfPath:
			s.dataSelf(w, r, id, u)
		case LogSelfPath:
			s.logSelf(w, r, id, u)
		case GroupsPath:
			s.groups(w)
		case UserModelsPath:
			writeData(w, s.opt.GroupModels)
		case PricingPath:
			s.pricing(w, u)
		}
		return
	}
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

func terminal(ev string) bool {
	return strings.Contains(ev, "event: message_stop") || strings.Contains(ev, "event: response.completed") ||
		strings.Contains(ev, "data: [DONE]")
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func writeData(w http.ResponseWriter, data any) {
	if data == nil {
		data = []any{}
	}
	b, _ := json.Marshal(map[string]any{"success": true, "message": "", "data": data})
	writeJSON(w, http.StatusOK, string(b))
}

func queryInt(r *http.Request, k string) int64 {
	v, _ := strconv.ParseInt(r.URL.Query().Get(k), 10, 64)
	return v
}

func (s *Server) dataSelf(w http.ResponseWriter, r *http.Request, id int, u User) {
	start, end := queryInt(r, "start_timestamp"), queryInt(r, "end_timestamp")
	out := []map[string]any{}
	for _, q := range s.opt.QuotaData {
		if (id != 0 && q.UserID != id) || q.CreatedAt < start || q.CreatedAt > end {
			continue
		}
		name := u.Username
		if id == 0 {
			name = s.opt.Users[q.UserID].Username + "SECRET_USERNAME"
		}
		out = append(out, map[string]any{
			"id": 0, "user_id": q.UserID, "username": name, "model_name": q.Model, "created_at": q.CreatedAt,
			"use_group": "", "token_id": 0, "channel_id": 0, "node_name": "", "token_used": q.TokenUsed, "count": q.Count, "quota": q.Quota,
		})
	}
	writeData(w, out)
}

func (s *Server) logSelf(w http.ResponseWriter, r *http.Request, id int, u User) {
	q := r.URL.Query()
	typ, start, end := queryInt(r, "type"), queryInt(r, "start_timestamp"), queryInt(r, "end_timestamp")
	page, size := max(queryInt(r, "p"), 1), queryInt(r, "page_size")
	if size <= 0 {
		size = 10
	}
	size = min(size, 100)
	var match []LogEntry
	for _, l := range s.opt.Logs {
		if (id != 0 && l.UserID != id) || (typ != 0 && int64(l.Type) != typ) || (start != 0 && l.CreatedAt < start) || (end != 0 && l.CreatedAt > end) ||
			(q.Get("request_id") != "" && l.RequestID != q.Get("request_id")) || (q.Get("token_name") != "" && l.TokenName != q.Get("token_name")) {
			continue
		}
		match = append(match, l)
	}
	slices.SortStableFunc(match, func(a, b LogEntry) int { return int(b.CreatedAt - a.CreatedAt) })
	from := min(int((page-1)*size), len(match))
	to := min(from+int(size), len(match))
	items := []map[string]any{}
	for i, l := range match[from:to] {
		items = append(items, map[string]any{
			"id": from + i + 1, "user_id": l.UserID, "created_at": l.CreatedAt, "type": l.Type,
			"content": "SECRET_LOG_CONTENT model ratio 2.5", "username": u.Username + "SECRET_USERNAME", "token_name": l.TokenName,
			"model_name": l.Model, "quota": l.Quota, "prompt_tokens": l.PromptTokens, "completion_tokens": l.CompletionTokens,
			"use_time": l.UseTime, "is_stream": l.Stream, "channel": 3, "channel_name": "", "token_id": l.TokenID, "group": l.Group,
			"ip": "SECRET_IP", "request_id": l.RequestID, "upstream_request_id": "SECRET_UPSTREAM_REQUEST_ID",
			"other": `{"SECRET_OTHER":"admin_info"}`,
		})
	}
	writeData(w, map[string]any{"page": page, "page_size": size, "total": len(match), "items": items})
}

func (s *Server) groups(w http.ResponseWriter) {
	out := map[string]any{}
	for name, g := range s.opt.Groups {
		var ratio any = g.Ratio
		if g.Auto {
			ratio = "auto"
		}
		out[name] = map[string]any{"ratio": ratio, "desc": "SECRET_GROUP_DESC " + name}
	}
	writeData(w, out)
}

func (s *Server) pricing(w http.ResponseWriter, u User) {
	if s.opt.PricingDisabled && u.Role < 100 {
		writeJSON(w, http.StatusForbidden, `{"success":false,"message":"pricing is disabled"}`)
		return
	}
	data := []map[string]any{}
	ratios := map[string]float64{}
	usable := map[string]string{}
	for name, g := range s.opt.Groups {
		if !g.Auto {
			ratios[name] = g.Ratio
		}
		usable[name] = "SECRET_USABLE_GROUP_DESC"
	}
	for _, m := range s.opt.Pricing {
		e := map[string]any{
			"model_name": m.Model, "description": "SECRET_MODEL_DESCRIPTION", "icon": "SECRET_ICON", "tags": "SECRET_TAGS", "vendor_id": 1,
			"quota_type": m.QuotaType, "model_ratio": m.ModelRatio, "model_price": m.ModelPrice, "owner_by": "SECRET_OWNER",
			"completion_ratio": m.CompletionRatio, "enable_groups": m.Groups, "supported_endpoint_types": []string{"openai"},
			"billing_expr": "SECRET_BILLING_EXPR",
		}
		if m.CacheRatio != nil {
			e["cache_ratio"] = *m.CacheRatio
		}
		data = append(data, e)
	}
	b, _ := json.Marshal(map[string]any{
		"success": true, "data": data, "vendors": []map[string]any{{"id": 1, "name": "SECRET_VENDOR"}}, "group_ratio": ratios,
		"usable_group": usable, "supported_endpoint": map[string]any{}, "auto_groups": []string{}, "pricing_version": "a42d372ccf0b5dd13ecf71203521f9d2",
	})
	writeJSON(w, http.StatusOK, string(b))
}

func (s *Server) status(w http.ResponseWriter) {
	addr := s.opt.ServerAddress
	if addr == "" {
		addr = "http://localhost:3000"
	}
	data := map[string]any{
		"version": "v1.0.0-rc.44", "system_name": "New API", "server_address": addr, "github_client_id": "SECRET_GITHUB_CLIENT",
		"footer_html": "SECRET_FOOTER", "quota_per_unit": json.Number(cmp.Or(s.opt.QuotaPerUnit, "500000")),
	}
	if s.opt.QuotaPerUnit == "omit" {
		delete(data, "quota_per_unit")
	}
	writeData(w, data)
}

func (s *Server) channels(w http.ResponseWriter, r *http.Request) {
	page, size := max(queryInt(r, "p"), 1), queryInt(r, "page_size")
	if size <= 0 {
		size = 20
	}
	from := min(int((page-1)*size), len(s.opt.Channels))
	to := min(from+int(size), len(s.opt.Channels))
	items := []map[string]any{}
	for _, c := range s.opt.Channels[from:to] {
		items = append(items, map[string]any{
			"id": c.ID, "type": c.Type, "key": "", "openai_organization": "SECRET_ORG", "test_model": "SECRET_TEST_MODEL", "status": c.Status,
			"name": c.Name, "weight": 0, "created_time": 1761000000, "test_time": 0, "response_time": 120, "base_url": "https://SECRET_BASE_URL",
			"other": "SECRET_OTHER", "balance": 12.5, "balance_updated_time": 0, "models": "gpt-5,SECRET_MODEL_LIST", "group": c.Group,
			"used_quota": 100, "model_mapping": `{"SECRET_MAPPING":"x"}`, "priority": 0, "auto_ban": 1, "other_info": "SECRET_OTHER_INFO",
			"tag": "SECRET_TAG", "remark": "SECRET_REMARK", "header_override": `{"Authorization":"SECRET_HEADER"}`,
			"channel_info": map[string]any{"is_multi_key": false, "multi_key_disabled_reason": map[string]string{"0": "SECRET_DISABLED_REASON"}},
			"settings":     `{"SECRET_SETTINGS":1}`,
		})
	}
	writeData(w, map[string]any{"items": items, "total": len(s.opt.Channels), "page": page, "page_size": size, "type_counts": map[string]int{}})
}
