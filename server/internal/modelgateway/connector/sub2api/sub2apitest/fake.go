// Package sub2apitest 是 Sub2API 0.2.16 推理 API 的 httptest 假后端，供 connector 单元测试、Gateway 测试与集成测试共用。
// 它按固定版本（01842576b3d5）的源码模拟 connector 用到的接口面，不含真实凭据：
//
//   - 推理：POST /v1/messages、/v1/chat/completions、/v1/responses（流式 SSE 与非流式 JSON），GET /v1/models
//     （`{"object":"list","data":[…]}`）；未登记的模型 404（group 模型白名单 / 没有账户支持该模型）。
//   - 推理鉴权（server/middleware/api_key_auth.go）：依次取 Authorization: Bearer、x-api-key、x-goog-api-key；
//     ?key= / ?api_key= 400 `api_key_in_query_deprecated`；都没有 401 `API_KEY_REQUIRED`，不认识 401
//     `INVALID_API_KEY`。鉴权中间件的错误体是顶层 `{"code","message"}`。
//   - /api/v1/admin/* 只接受 Admin API Key（x-api-key，server/middleware/admin_auth.go；不匹配或没有配置 401 `INVALID_ADMIN_KEY`）或
//     admin JWT（Authorization: Bearer，这里一律 401 `UNAUTHORIZED`）；之后经 AdminComplianceGuard：Options.ComplianceRequired 时
//     423 `ADMIN_COMPLIANCE_ACK_REQUIRED`。dedicated 级别用到的三个只读端点按源码回复（`{"code":0,"message":"success","data":…}`）：
//     GET /api/v1/admin/accounts（group、lite、page / page_size 分页）、GET /api/v1/admin/groups/:id（不存在 404）、
//     GET /api/v1/admin/usage（group_id、request_id、start_date / end_date、page_size，最近的在前）；notes、credentials、
//     credentials_status、extra、error_message、temp_unschedulable_reason、proxy、ip_address、user_agent、上游请求 ID、利润控制等带
//     SECRET_ 标记。公开设置另有 api_base_url（Options.APIBaseURL）。
//   - 推理 Key 可读的管理端点（handler/gateway_handler.go 的 Usage、gateway_key_billing.go 的 KeyBillingInfo）：GET /v1/usage
//     按 Options.UsageMode 回 quota_limited / 订阅 / 钱包余额三种形状，带 usage{today,total}、daily_usage（按 days）与
//     model_stats（每项带 account_cost）；GET /v1/sub2api/billing 回 sub2api.key_billing（schema_version 1）。planName 带
//     SECRET_ 标记（分组名，connector 必须丢弃）。GET /api/v1/settings/public 无需认证，回 data.version（Options.Version）。
//   - 错误与流内失败用 Fail 按模型注入：Failure 的构造函数给出 Sub2API 各类错误的状态码、type / code 与错误体格式
//     （/v1/messages 为 Anthropic 格式，/v1/chat/completions 为 `{"error":{"type","message"}}`，/v1/responses 为
//     `{"error":{"code","message"}}`）；流式的失败包括等待并发槽位时先回 200 + ping 再以流内错误结束、首字节后中断与停住。
//
// 答复正文带 SECRET_ 标记，用来断言正文只到达客户端，不进入日志、事件与错误。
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

// Failure 是注入到某个模型上的失败。
type Failure struct {
	// Status 是首字节之前的错误回复的状态码；为 0 时不回错误。
	Status int
	// Code 不为空时错误体是鉴权 / 计费中间件的顶层 `{"code","message"}`；否则按路径的协议格式以 Type 作为错误类型。
	Code       string
	Type       string
	RetryAfter string
	// PingThenError 表示流式请求先回 200 与 ping（等待并发槽位），之后以流内错误事件（Type）结束。
	PingThenError bool
	// CutAfterFirstEvent 表示写出第一个 SSE 事件后上游失败：Sub2API 写一个流内错误事件后结束。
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
	// Path 不为空时失败只作用于这个推理路径（如 "/v1/messages"），其他路径照常回答。
	Path string
}

// KeyDisabled 是推理 Key 被停用时的 401（api_key_auth.go）。
func KeyDisabled() Failure {
	return Failure{Status: http.StatusUnauthorized, Code: "API_KEY_DISABLED"}
}

// InsufficientBalance 是用户余额不足时的 403（api_key_auth.go）。
func InsufficientBalance() Failure {
	return Failure{Status: http.StatusForbidden, Code: "INSUFFICIENT_BALANCE"}
}

// KeyQuotaExhausted 是推理 Key 额度用完时的 429（abortWithAPIKeyQuotaError）。
func KeyQuotaExhausted() Failure {
	return Failure{Status: http.StatusTooManyRequests, Code: "API_KEY_QUOTA_EXHAUSTED"}
}

// WindowRateLimited 是订阅窗口 / RPM 超限时的 429（billingErrorDetails，带 Retry-After）。
func WindowRateLimited(retryAfter string) Failure {
	return Failure{Status: http.StatusTooManyRequests, Type: "rate_limit_exceeded", RetryAfter: retryAfter}
}

// NoAvailableAccounts 是 group 里没有可调度账户时的 503（gateway_handler.go）。
func NoAvailableAccounts() Failure {
	return Failure{Status: http.StatusServiceUnavailable, Type: "api_error"}
}

// UpstreamRateLimited 是 Sub2API 的上游账户全部被限流时的 429（mapUpstreamError）。
func UpstreamRateLimited(retryAfter string) Failure {
	return Failure{Status: http.StatusTooManyRequests, Type: "rate_limit_error", RetryAfter: retryAfter}
}

// MessagesDispatchDisabled 是 openai 平台分组未打开 allow_messages_dispatch 时 /v1/messages 的 403 permission_error
// （2026-10-25 真实上游验收）；Chat 与 Responses 照常回答。
func MessagesDispatchDisabled() Failure {
	return Failure{Status: http.StatusForbidden, Type: "permission_error", Path: "/v1/messages"}
}

// UpstreamFailed 是 Sub2API 的上游 401 / 403 / 5xx 切换耗尽后的 502（mapUpstreamError）。
func UpstreamFailed() Failure {
	return Failure{Status: http.StatusBadGateway, Type: "upstream_error"}
}

// SlotWaitThenNoAccounts 是流式请求等待并发槽位（已回 200 与 ping）后没有可用账户。
func SlotWaitThenNoAccounts() Failure {
	return Failure{PingThenError: true, Type: "api_error"}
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
	// InferenceKeys 是有效的推理 API Key。
	InferenceKeys []string
	// AdminKey 是 Admin API Key（为空时管理接口一律 401）。
	AdminKey string
	// Models 是推理 Key 所属 group 可用的模型；为空时接受任何模型。
	Models []string
	// Addr 是监听地址；为空时监听回环的随机端口（冒烟测试用它让容器里的真实 Sub2API 把它当作上游）。
	Addr string
	// UsageMode 选择 GET /v1/usage 的回复：UsageQuotaLimited（默认）、UsageSubscription、UsageBalance。
	UsageMode string
	// Version 是公开设置报告的版本；为空时为 0.2.16。
	Version string
	// SimpleMode 模拟简单模式：GET /v1/sub2api/billing 404。
	SimpleMode bool
	// ComplianceRequired 模拟管理员尚未接受合规承诺：/api/v1/admin/* 一律 423。
	ComplianceRequired bool
	// Groups、Accounts 与 UsageLogs 是管理员端点的数据；APIBaseURL 是公开设置的 api_base_url。
	Groups     []AdminGroup
	Accounts   []AdminAccount
	UsageLogs  []AdminUsage
	APIBaseURL string
}

// AdminGroup 是一个分组（dto.AdminGroup 的白名单之外字段由假后端填入 SECRET_ 标记）。
type AdminGroup struct {
	ID             int64
	Name, Platform string
	RateMultiplier float64
	Models         []string
}

// AdminAccount 是一个上游账户（dto.AccountListItem）。
type AdminAccount struct {
	ID                   int64
	Name, Platform, Type string
	Status               string
	Schedulable          bool
	RateLimitResetAt     *time.Time
	GroupIDs             []int64
}

// AdminUsage 是一条用量记录（dto.AdminUsageLog）。RequestID 是 X-Client-Request-ID（假后端按源码加上 `client:` 前缀）。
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

// GET /v1/usage 的三种回复。
const (
	// UsageQuotaLimited 选择设有 Key 额度或速率限制的用量回复。
	UsageQuotaLimited = "quota_limited"
	// UsageSubscription 选择订阅额度模式的用量回复。
	UsageSubscription = "subscription"
	// UsageBalance 选择钱包余额模式的用量回复。
	UsageBalance = "balance"
)

// 推理 Key 可读的管理端点与公开设置。
const (
	// UsagePath 是模拟推理 Key 读取自身额度与用量的端点。
	UsagePath = "/v1/usage"
	// BillingPath 是模拟推理 Key 读取计费倍率的端点。
	BillingPath = "/v1/sub2api/billing"
	// PublicSettingsPath 是模拟无需认证的版本与对外地址读取的端点。
	PublicSettingsPath = "/api/v1/settings/public"
)

// Server 是假 Sub2API。
type Server struct {
	*httptest.Server
	opt      Options
	mu       sync.Mutex
	fail     map[string]Failure
	mfail    map[string]int
	requests []Request
}

// New 启动假后端；测试结束时关闭。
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

// Fail 让请求 model 的推理调用按 f 失败；model 为 "*" 时对所有模型生效。
func (s *Server) Fail(model string, f Failure) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail[model] = f
}

// FailManagement 让管理端点 path（UsagePath、BillingPath 或 PublicSettingsPath）以 status 失败（错误体带 SECRET_ 标记）。
func (s *Server) FailManagement(path string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mfail[path] = status
}

// Recover 清除所有注入的失败。
func (s *Server) Recover() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.fail)
	clear(s.mfail)
}

// ManagementRequests 返回收到的非推理请求（推理的三个 POST 与 GET /v1/models 之外的全部），供测试断言 connector 只调用它允许
// 列表中的端点。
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

// ClientRequestIDHeader 是 Sub2API 在每个回复上报告请求 ID 的响应头（middleware/client_request_id.go）。
const ClientRequestIDHeader = "X-Client-Request-ID"

// ClientRequestID 是假后端第 n 个请求（从 1 开始）的请求 ID。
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
	// middleware.ClientRequestID: every reply carries its client request ID (a UUID in Sub2API)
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

// authenticate follows middleware.APIKeyAuth: query keys are rejected, then the first of Authorization
// (Bearer), x-api-key, x-goog-api-key must be a known key.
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

// adminAccounts follows AccountHandler.List with lite=true: the group filter, pagination, every list item field.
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

// adminGroup follows GroupHandler.GetByID (dto.GroupFromServiceAdmin); a missing group is 404.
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

// adminUsage follows UsageHandler.List: group_id / request_id / date filters, newest first, every AdminUsageLog field.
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
		// handler/gateway_helper.go: the slot wait commits 200 and pings; the failure can only be an in-stream frame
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

// publicSettings follows SettingHandler.GetPublicSettings (response.Success): only the fields a client may read
// without logging in; OpenGent reads data.version.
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

// usageFigures is one usage block of GET /v1/usage (cost: standard, actual_cost: after multipliers).
func usageFigures(requests int64, cost, actual float64) map[string]any {
	return map[string]any{
		"requests": requests, "input_tokens": requests * 100, "output_tokens": requests * 10, "cache_creation_tokens": requests * 5,
		"cache_read_tokens": requests * 50, "total_tokens": requests * 165, "cost": cost, "actual_cost": actual,
	}
}

// usage follows GatewayHandler.Usage: the mode's quota fields plus usage, daily_usage (days, ending today in the
// timezone) and model_stats.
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

// billing follows KeyBillingInfo (schema_version 1); simple mode 404.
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

// codeBody is the auth / billing middleware's error body (middleware.AbortWithError).
func codeBody(code string) string {
	b, _ := json.Marshal(map[string]string{"code": code, "message": "SECRET_UPSTREAM_ERROR " + code})
	return string(b)
}

// errorBody is the handler's error body in the protocol of the path: Anthropic for /v1/messages
// (GatewayHandler.errorResponse), {"error":{"type","message"}} for Chat Completions, {"error":{"code","message"}}
// for Responses. The message names the account pool and the model, as Sub2API's do.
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

// ping is the heartbeat Sub2API writes while a streaming request waits for an account slot.
var ping = map[string]string{
	"messages":  "data: {\"type\": \"ping\"}\n\n",
	"chat":      ": ping\n\n",
	"responses": ": ping\n\n",
}

// streamError is the terminal frame Sub2API writes once a stream has started (handleStreamingAwareError;
// writeResponsesFailedSSE for Responses).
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

// whole is the non-streaming reply of each protocol.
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
