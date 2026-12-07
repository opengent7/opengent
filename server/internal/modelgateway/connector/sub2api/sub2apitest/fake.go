package sub2apitest

import (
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
	"time"
)

//go:embed testdata/*.sse
var fixtures embed.FS

type Failure struct {
	Status               int
	Code                 string
	Type                 string
	RetryAfter           string
	PingThenError        bool
	CutAfterFirstEvent   bool
	DropAfterFirstEvent  bool
	EndWithoutTerminal   bool
	StallAfterFirstEvent bool
	StallBeforeHeaders   bool
	Path                 string
}

func KeyDisabled() Failure {
	return Failure{Status: http.StatusUnauthorized, Code: "API_KEY_DISABLED"}
}

func InsufficientBalance() Failure {
	return Failure{Status: http.StatusForbidden, Code: "INSUFFICIENT_BALANCE"}
}

func KeyQuotaExhausted() Failure {
	return Failure{Status: http.StatusTooManyRequests, Code: "API_KEY_QUOTA_EXHAUSTED"}
}

func WindowRateLimited(retryAfter string) Failure {
	return Failure{Status: http.StatusTooManyRequests, Type: "rate_limit_exceeded", RetryAfter: retryAfter}
}

func NoAvailableAccounts() Failure {
	return Failure{Status: http.StatusServiceUnavailable, Type: "api_error"}
}

func UpstreamRateLimited(retryAfter string) Failure {
	return Failure{Status: http.StatusTooManyRequests, Type: "rate_limit_error", RetryAfter: retryAfter}
}

func MessagesDispatchDisabled() Failure {
	return Failure{Status: http.StatusForbidden, Type: "permission_error", Path: "/v1/messages"}
}

func UpstreamFailed() Failure {
	return Failure{Status: http.StatusBadGateway, Type: "upstream_error"}
}

func SlotWaitThenNoAccounts() Failure {
	return Failure{PingThenError: true, Type: "api_error"}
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
	InferenceKeys      []string
	AdminKey           string
	Models             []string
	Addr               string
	UsageMode          string
	Version            string
	SimpleMode         bool
	ComplianceRequired bool
	Groups             []AdminGroup
	Accounts           []AdminAccount
	UsageLogs          []AdminUsage
	APIBaseURL         string
}

type AdminGroup struct {
	ID             int64
	Name, Platform string
	RateMultiplier float64
	Models         []string
}

type AdminAccount struct {
	ID                   int64
	Name, Platform, Type string
	Status               string
	Schedulable          bool
	RateLimitResetAt     *time.Time
	GroupIDs             []int64
}

type AdminUsage struct {
	RequestID                    string
	CreatedAt                    time.Time
	GroupID, APIKeyID, AccountID int64
	Model                        string
	InputTokens, OutputTokens    int64
	CacheRead, CacheCreation     int64
	TotalCost, ActualCost        float64
	DurationMS                   int64
	Stream                       bool
}

const (
	UsageQuotaLimited = "quota_limited"
	UsageSubscription = "subscription"
	UsageBalance      = "balance"
)

const (
	UsagePath          = "/v1/usage"
	BillingPath        = "/v1/sub2api/billing"
	PublicSettingsPath = "/api/v1/settings/public"
)

type Server struct {
	*httptest.Server
	opt      Options
	mu       sync.Mutex
	fail     map[string]Failure
	mfail    map[string]int
	requests []Request
}

func New(t testing.TB, opt Options) *Server {
	t.Helper()
	s := &Server{opt: opt, fail: map[string]Failure{}, mfail: map[string]int{}}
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
		inference := r.Method == http.MethodPost && (r.Path == "/v1/messages" || r.Path == "/v1/chat/completions" || r.Path == "/v1/responses")
		if !inference && (r.Method != http.MethodGet || r.Path != "/v1/models") {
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

const ClientRequestIDHeader = "X-Client-Request-ID"

func ClientRequestID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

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
	n := len(s.requests)
	s.mu.Unlock()
	w.Header().Set(ClientRequestIDHeader, ClientRequestID(n))

	path := r.URL.Path
	switch {
	case path == "/health":
		writeJSON(w, http.StatusOK, `{"status":"ok"}`)
		return
	case r.Method == http.MethodGet && path == PublicSettingsPath:
		s.publicSettings(w)
		return
	case strings.HasPrefix(path, "/api/v1/admin"):
		s.admin(w, r)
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
	case r.Method == http.MethodGet && path == UsagePath:
		s.usage(w, r)
	case r.Method == http.MethodGet && path == BillingPath:
		s.billing(w)
	case r.Method == http.MethodPost && (path == "/v1/chat/completions" || path == "/v1/responses" || path == "/v1/messages"):
		s.infer(w, r, path, meta.Model, meta.Stream)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) authenticate(r *http.Request) (int, string) {
	q := r.URL.Query()
	if q.Get("key") != "" || q.Get("api_key") != "" {
		return http.StatusBadRequest, codeBody("api_key_in_query_deprecated")
	}
	key := ""
	if parts := strings.SplitN(r.Header.Get("Authorization"), " ", 2); len(parts) == 2 && strings.EqualFold(parts[0], "bearer") {
		key = strings.TrimSpace(parts[1])
	}
	if key == "" {
		key = r.Header.Get("X-Api-Key")
	}
	if key == "" {
		key = r.Header.Get("X-Goog-Api-Key")
	}
	if key == "" {
		return http.StatusUnauthorized, codeBody("API_KEY_REQUIRED")
	}
	if !slices.Contains(s.opt.InferenceKeys, key) {
		return http.StatusUnauthorized, codeBody("INVALID_API_KEY")
	}
	return 0, ""
}

func (s *Server) admin(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("X-Api-Key")
	switch {
	case key == "":
		writeJSON(w, http.StatusUnauthorized, codeBody("UNAUTHORIZED"))
		return
	case s.opt.AdminKey == "" || key != s.opt.AdminKey:
		writeJSON(w, http.StatusUnauthorized, codeBody("INVALID_ADMIN_KEY"))
		return
	case s.opt.ComplianceRequired:
		writeJSON(w, http.StatusLocked, `{"code":"ADMIN_COMPLIANCE_ACK_REQUIRED","message":"administrator compliance acknowledgement is required"}`)
		return
	}
	if s.managementFailure(w, r.URL.Path) {
		return
	}
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/api/v1/admin/accounts":
		s.adminAccounts(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/admin/groups/") && !strings.Contains(strings.TrimPrefix(path, "/api/v1/admin/groups/"), "/"):
		s.adminGroup(w, strings.TrimPrefix(path, "/api/v1/admin/groups/"))
	case r.Method == http.MethodGet && path == "/api/v1/admin/usage":
		s.adminUsage(w, r)
	default:
		writeJSON(w, http.StatusOK, `{"code":0,"message":"success","data":{"SECRET_ADMIN_API_KEY":"admin-SECRET"}}`)
	}
}

func adminData(w http.ResponseWriter, data any) {
	b, _ := json.Marshal(map[string]any{"code": 0, "message": "success", "data": data})
	writeJSON(w, http.StatusOK, string(b))
}

func paginated(r *http.Request, total int) (int, int, int) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	size, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	page = max(page, 1)
	if size <= 0 || size > 1000 {
		size = 20
	}
	from := min((page-1)*size, total)
	return page, size, from
}

func (s *Server) adminAccounts(w http.ResponseWriter, r *http.Request) {
	group, _ := strconv.ParseInt(r.URL.Query().Get("group"), 10, 64)
	var match []AdminAccount
	for _, a := range s.opt.Accounts {
		if group == 0 || slices.Contains(a.GroupIDs, group) {
			match = append(match, a)
		}
	}
	page, size, from := paginated(r, len(match))
	to := min(from+size, len(match))
	items := []map[string]any{}
	for _, a := range match[from:to] {
		items = append(items, map[string]any{
			"id": a.ID, "name": a.Name, "notes": "SECRET_NOTES", "platform": a.Platform, "type": a.Type,
			"credentials": map[string]any{"base_url": "https://SECRET_BASE_URL"}, "credentials_status": map[string]bool{"has_SECRET_TOKEN": true},
			"extra": map[string]any{"email": "SECRET_EXTRA_EMAIL"}, "proxy_id": nil, "concurrency": 3, "priority": 1, "rate_multiplier": 1,
			"status": a.Status, "error_message": "SECRET_ERROR_MESSAGE upstream said no", "last_used_at": nil, "expires_at": nil,
			"auto_pause_on_expired": false, "created_at": time.Now().UTC(), "updated_at": time.Now().UTC(), "schedulable": a.Schedulable,
			"rate_limited_at": nil, "rate_limit_reset_at": a.RateLimitResetAt, "overload_until": nil, "temp_unschedulable_until": nil,
			"temp_unschedulable_reason": "SECRET_TEMP_REASON", "session_window_start": nil, "session_window_end": nil,
			"session_window_status": "", "parent_email": "SECRET_PARENT_EMAIL", "group_ids": a.GroupIDs, "current_concurrency": 0,
		})
	}
	adminData(w, map[string]any{"items": items, "total": len(match), "page": page, "page_size": size, "pages": 1})
}

func (s *Server) adminGroup(w http.ResponseWriter, raw string) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, `{"code":400,"message":"Invalid group ID"}`)
		return
	}
	for _, g := range s.opt.Groups {
		if g.ID != id {
			continue
		}
		adminData(w, map[string]any{
			"id": g.ID, "name": g.Name, "description": "SECRET_GROUP_DESCRIPTION", "platform": g.Platform, "rate_multiplier": g.RateMultiplier,
			"is_exclusive": true, "status": "active", "subscription_type": "standard", "profit_control_enabled": true,
			"profit_min_margin": 0.31337, "model_pricing": []map[string]any{{"model": "SECRET_PRICING_MODEL"}},
			"model_routing": map[string]any{"SECRET_ROUTE": []int{1}}, "model_allowlist": map[string]any{"enabled": len(g.Models) > 0, "models": g.Models},
			"i18n": map[string]any{"zh": map[string]string{"description": "SECRET_I18N"}}, "account_count": 2,
		})
		return
	}
	writeJSON(w, http.StatusNotFound, `{"code":"GROUP_NOT_FOUND","message":"group not found"}`)
}

func (s *Server) adminUsage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	group, _ := strconv.ParseInt(q.Get("group_id"), 10, 64)
	var start, end time.Time
	if v, err := time.Parse(time.DateOnly, q.Get("start_date")); err == nil {
		start = v
	}
	if v, err := time.Parse(time.DateOnly, q.Get("end_date")); err == nil {
		end = v.AddDate(0, 0, 1)
	}
	var match []AdminUsage
	for _, u := range s.opt.UsageLogs {
		if (group != 0 && u.GroupID != group) || (q.Get("request_id") != "" && "client:"+u.RequestID != q.Get("request_id")) ||
			(!start.IsZero() && u.CreatedAt.Before(start)) || (!end.IsZero() && !u.CreatedAt.Before(end)) {
			continue
		}
		match = append(match, u)
	}
	slices.SortStableFunc(match, func(a, b AdminUsage) int { return b.CreatedAt.Compare(a.CreatedAt) })
	page, size, from := paginated(r, len(match))
	to := min(from+size, len(match))
	items := []map[string]any{}
	for _, u := range match[from:to] {
		gid := u.GroupID
		items = append(items, map[string]any{
			"id": 1, "user_id": 99, "api_key_id": u.APIKeyID, "account_id": u.AccountID, "request_id": "client:" + u.RequestID,
			"model": u.Model, "group_id": &gid, "input_tokens": u.InputTokens, "output_tokens": u.OutputTokens,
			"cache_creation_tokens": u.CacheCreation, "cache_read_tokens": u.CacheRead, "input_cost": 0.1, "total_cost": u.TotalCost,
			"actual_cost": u.ActualCost, "rate_multiplier": 1.5, "stream": u.Stream, "duration_ms": u.DurationMS,
			"user_agent": "SECRET_USER_AGENT", "ip_address": "SECRET_IP", "session_id": "SECRET_SESSION",
			"upstream_request_id": "SECRET_UPSTREAM_REQUEST", "account": map[string]any{"id": u.AccountID, "name": "SECRET_ACCOUNT_NAME"},
			"created_at": u.CreatedAt,
		})
	}
	adminData(w, map[string]any{"items": items, "total": len(match), "page": page, "page_size": size, "pages": 1})
}

func (s *Server) models(w http.ResponseWriter) {
	type model struct {
		ID          string `json:"id"`
		Type        string `json:"type"`
		DisplayName string `json:"display_name"`
	}
	out := struct {
		Object string  `json:"object"`
		Data   []model `json:"data"`
	}{Object: "list", Data: []model{}}
	for _, m := range s.opt.Models {
		out.Data = append(out.Data, model{ID: m, Type: "model", DisplayName: m})
	}
	b, _ := json.Marshal(out)
	writeJSON(w, http.StatusOK, string(b))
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
	name := map[string]string{"/v1/chat/completions": "chat", "/v1/responses": "responses", "/v1/messages": "messages"}[path]
	if len(s.opt.Models) > 0 && !slices.Contains(s.opt.Models, model) {
		writeJSON(w, http.StatusNotFound, errorBody(name, "model_not_found"))
		return
	}
	f, failing := s.failure(model)
	if failing && f.Path != "" && f.Path != path {
		f, failing = Failure{}, false
	}
	if failing && f.StallBeforeHeaders {
		<-r.Context().Done()
		return
	}
	if failing && f.Status != 0 {
		if f.RetryAfter != "" {
			w.Header().Set("Retry-After", f.RetryAfter)
		}
		body := errorBody(name, f.Type)
		if f.Code != "" {
			body = codeBody(f.Code)
		}
		writeJSON(w, f.Status, body)
		return
	}
	if !stream {
		writeJSON(w, http.StatusOK, strings.ReplaceAll(whole[name], "{{MODEL}}", model))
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
	if failing && f.PingThenError {
		_, _ = io.WriteString(w, ping[name])
		flush()
		_, _ = io.WriteString(w, streamError(name, f.Type))
		return
	}
	raw, _ := fixtures.ReadFile("testdata/" + name + ".sse")
	events := strings.SplitAfter(strings.ReplaceAll(string(raw), "{{MODEL}}", model), "\n\n")
	for i, ev := range events {
		if ev == "" {
			continue
		}
		if failing && f.EndWithoutTerminal && terminal(ev) {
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
			_, _ = io.WriteString(w, streamError(name, "api_error"))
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

func (s *Server) managementFailure(w http.ResponseWriter, path string) bool {
	s.mu.Lock()
	status := s.mfail[path]
	s.mu.Unlock()
	if status == 0 {
		return false
	}
	writeJSON(w, status, codeBody("SECRET_MANAGEMENT_ERROR"))
	return true
}

func (s *Server) publicSettings(w http.ResponseWriter) {
	if s.managementFailure(w, PublicSettingsPath) {
		return
	}
	version := s.opt.Version
	if version == "" {
		version = "0.2.16"
	}
	b, _ := json.Marshal(map[string]any{"code": 0, "message": "success", "data": map[string]any{
		"site_name": "SECRET_SITE_NAME", "version": version, "server_timezone": "Asia/Shanghai", "api_base_url": s.opt.APIBaseURL,
	}})
	writeJSON(w, http.StatusOK, string(b))
}

func usageFigures(requests int64, cost, actual float64) map[string]any {
	return map[string]any{
		"requests": requests, "input_tokens": requests * 100, "output_tokens": requests * 10, "cache_creation_tokens": requests * 5,
		"cache_read_tokens": requests * 50, "total_tokens": requests * 165, "cost": cost, "actual_cost": actual,
	}
}

func (s *Server) usage(w http.ResponseWriter, r *http.Request) {
	if s.managementFailure(w, UsagePath) {
		return
	}
	q := r.URL.Query()
	days := 30
	if v := q.Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 || n > 90 {
			writeJSON(w, http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"Invalid days, allowed range is 1-90"}}`)
			return
		}
		days = n
	}
	today := time.Now().UTC()
	daily := make([]map[string]any, 0, days)
	for i := days - 1; i >= 0; i-- {
		d := usageFigures(int64(i+1), 0.25*float64(i+1), 0.125*float64(i+1))
		d["date"] = today.AddDate(0, 0, -i).Format(time.DateOnly)
		d["cache_write_tokens"] = d["cache_creation_tokens"]
		delete(d, "cache_creation_tokens")
		daily = append(daily, d)
	}
	model := usageFigures(7, 1.75, 0.875)
	model["model"], model["account_cost"] = "claude-sonnet-5", 0.5
	resp := map[string]any{
		"usage": map[string]any{
			"today": usageFigures(3, 0.75, 0.375), "total": usageFigures(42, 10.5, 5.25),
			"average_duration_ms": 1234.5, "rpm": 2, "tpm": 300,
		},
		"daily_usage": daily, "model_stats": []any{model},
	}
	reset := today.Add(3 * time.Hour).Truncate(time.Second)
	switch s.opt.UsageMode {
	case UsageSubscription:
		resp["mode"], resp["isValid"], resp["planName"], resp["unit"], resp["remaining"] = "unrestricted", true, "SECRET_PLAN_NAME", "USD", 7.5
		resp["subscription"] = map[string]any{
			"daily_usage_usd": 2.5, "weekly_usage_usd": 12.5, "monthly_usage_usd": 40, "daily_limit_usd": 10, "weekly_limit_usd": nil,
			"monthly_limit_usd": 100, "weekly_window_start": today.Format(time.RFC3339), "expires_at": today.AddDate(0, 1, 0).Format(time.RFC3339),
		}
	case UsageBalance:
		resp["mode"], resp["isValid"], resp["planName"], resp["remaining"], resp["unit"], resp["balance"] = "unrestricted", true, "钱包余额", 88.25, "USD", 88.25
	default:
		resp["mode"], resp["isValid"], resp["status"] = "quota_limited", true, "active"
		resp["quota"] = map[string]any{"limit": 50, "used": 12.5, "remaining": 37.5, "unit": "USD"}
		resp["remaining"], resp["unit"] = 37.5, "USD"
		resp["rate_limits"] = []any{map[string]any{
			"window": "5h", "limit": 5, "used": 1.25, "remaining": 3.75, "window_start": today.Format(time.RFC3339), "reset_at": reset.Format(time.RFC3339),
		}}
		resp["expires_at"], resp["days_until_expiry"] = today.AddDate(0, 0, 9).Truncate(time.Second).Format(time.RFC3339), 9
	}
	b, _ := json.Marshal(resp)
	writeJSON(w, http.StatusOK, string(b))
}

func (s *Server) billing(w http.ResponseWriter) {
	if s.managementFailure(w, BillingPath) {
		return
	}
	if s.opt.SimpleMode {
		writeJSON(w, http.StatusNotFound, `{"type":"error","error":{"type":"not_found_error","message":"Billing information is not supported in simple mode"}}`)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	b, _ := json.Marshal(map[string]any{
		"object": "sub2api.key_billing", "schema_version": 1, "billing_scope": "token", "group_rate_multiplier": 1.5,
		"user_rate_multiplier": 1.2, "resolved_rate_multiplier": 1.2, "peak_rate_enabled": true, "peak_start": "09:00",
		"peak_end": "18:00", "peak_rate_multiplier": 2, "applied_peak_multiplier": 1, "effective_rate_multiplier": 1.2,
		"timezone": "Asia/Shanghai", "observed_at": time.Now().UTC().Format(time.RFC3339),
	})
	writeJSON(w, http.StatusOK, string(b))
}

func codeBody(code string) string {
	b, _ := json.Marshal(map[string]string{"code": code, "message": "SECRET_UPSTREAM_ERROR " + code})
	return string(b)
}

func errorBody(name, errType string) string {
	msg := "SECRET_UPSTREAM_ERROR No available accounts in SECRET_GROUP for SECRET_MODEL"
	var v any
	switch name {
	case "messages":
		if errType == "model_not_found" {
			errType = "not_found_error"
		}
		v = map[string]any{"type": "error", "error": map[string]string{"type": errType, "message": msg}}
	case "responses":
		v = map[string]any{"error": map[string]string{"code": errType, "message": msg}}
	default:
		e := map[string]string{"type": errType, "message": msg}
		if errType == "model_not_found" {
			e["type"], e["code"] = "invalid_request_error", "model_not_found"
		}
		v = map[string]any{"error": e}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

var ping = map[string]string{
	"messages":  "data: {\"type\": \"ping\"}\n\n",
	"chat":      ": ping\n\n",
	"responses": ": ping\n\n",
}

func streamError(name, errType string) string {
	msg := "SECRET_UPSTREAM_ERROR stream failed for SECRET_ACCOUNT"
	var b []byte
	if name == "responses" {
		b, _ = json.Marshal(map[string]any{"type": "response.failed", "response": map[string]any{
			"id": "resp_S2AFAILED", "object": "response", "status": "failed", "output": []any{},
			"error": map[string]string{"code": "server_error", "message": msg},
		}})
		return "event: response.failed\ndata: " + string(b) + "\n\n"
	}
	b, _ = json.Marshal(map[string]any{"type": "error", "error": map[string]string{"type": errType, "message": msg}})
	return "data: " + string(b) + "\n\n"
}

var whole = map[string]string{
	"chat": `{"id":"chatcmpl-S2AFAKE","object":"chat.completion","created":1761000000,"model":"{{MODEL}}","choices":[{"index":0,` +
		`"message":{"role":"assistant","content":"SECRET_ANSWER_TEXT"},"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":17,"completion_tokens":3,"total_tokens":20}}`,
	"responses": `{"id":"resp_S2AFAKE","object":"response","model":"{{MODEL}}","status":"completed","output":[{"id":"msg_S2AFAKE",` +
		`"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"SECRET_ANSWER_TEXT"}]}],` +
		`"usage":{"input_tokens":18,"output_tokens":4,"total_tokens":22}}`,
	"messages": `{"id":"msg_S2AFAKE","type":"message","role":"assistant","model":"{{MODEL}}","content":[{"type":"text",` +
		`"text":"SECRET_ANSWER_TEXT"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":19,"output_tokens":5}}`,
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
