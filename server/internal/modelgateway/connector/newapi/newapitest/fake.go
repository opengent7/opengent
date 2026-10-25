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
//   - GET /api/usage/token/（router/api-router.go 的 usageRoute：TokenAuthReadOnly + controller/token.go 的 GetTokenUsage）：推理
//     令牌读自己的额度。中间件按 TokenAuth 的方式截取令牌（去掉 Bearer 与 `sk-`，按 `-` 截取第一段），不存在或被停用 401
//     `{"success":false,"message"}`；controller 再按 `Bearer <key>` 只去掉 `sk-` 查令牌（不按 `-` 截取），带渠道后缀的令牌在这里
//     查不到，回 200 `{"success":false,"message"}`。回复中的令牌名称与模型限制带 SECRET_ 标记（connector 必须丢弃）。
//   - self 级别（PR E.3 / E.4）：GET /api/user/self、/api/data/self、/api/log/self、/api/user/self/groups、/api/user/models 与
//     /api/pricing 按 middleware/auth.go 的 PAT 规则鉴权（Authorization: Bearer nap_…，无效 / 过期 PAT 与停用用户 401，缺少路由的 scope
//     403 ACCESS_TOKEN_SCOPE_DENIED，scope 取自 middleware/access_token_routes.go），按 PAT 所属用户过滤；回复带上 handler 的全部字段
//     （邮箱、日志 content / other / ip、分组描述、模型描述等带 SECRET_ 标记，connector 必须丢弃）。
//   - 其余 /api/*（管理面，PAT 或控制台会话 + New-Api-User）：只接受 Options.ManagementKey；用来断言 connector 从不调用它们。
//   - 每个回复都带 X-New-Api-Version（Options.Version，默认 v1.0.0-rc.44）。
//   - 错误与流内失败用 Fail 按模型注入（Failure 构造函数），或首字节后中断 / 停住。
//
// 答复正文带 SECRET_ 标记，用来断言正文只到达客户端，不进入日志、事件与错误。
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
	// TokenUsage 是 GET /api/usage/token/ 按令牌（与 Tokens 相同的写法）报告的额度；没有登记的令牌报告无限额度、未使用。
	TokenUsage map[string]TokenUsage
	// DisabledTokens 是被停用的令牌：推理与额度读取都 401（TokenAuthReadOnly 只拒绝停用的令牌）。
	DisabledTokens []string
	// Version 是 X-New-Api-Version 报告的版本；为空时为 v1.0.0-rc.44。
	Version string
	// Users 是后端用户（按 ID），PATs 是个人访问令牌（nap_…，按令牌原值）：self 级别的端点只接受 PATs 中的令牌。
	Users map[int]User
	PATs  map[string]PAT
	// Logs 是日志表（GET /api/log/self 按 PAT 所属用户过滤），QuotaData 是按小时的聚合（GET /api/data/self）。
	Logs      []LogEntry
	QuotaData []QuotaRow
	// Groups 是普通用户可用的分组与倍率（GET /api/user/self/groups），GroupModels 是这些分组中启用的模型（GET /api/user/models）。
	Groups      map[string]GroupRatio
	GroupModels []string
	// Pricing 是 GET /api/pricing 的模型；PricingDisabled 时定价模块关闭（非 root 403）。
	Pricing         []PricedModel
	PricingDisabled bool
	// dedicated 级别（管理员 PAT，AdminAuth + scope）：Channels 是渠道（GET /api/channel/），AllGroups 是全部分组名（GET /api/group/），
	// EnabledModels 是启用渠道中的模型（GET /api/channel/models_enabled）；GET /api/data/ 与 GET /api/log/ 读全部用户的 QuotaData 与
	// Logs。ServerAddress 是 GET /api/status（无需认证）的 server_address，为空时为默认的 http://localhost:3000。
	Channels      []Channel
	AllGroups     []string
	EnabledModels []string
	ServerAddress string
	// TokenRecords 是带归属与名称的推理令牌（托管轮换的令牌端点，tokens.go）；它们与 Tokens 一样可用于推理。MaxUserTokens 是每个用户的
	// 令牌数上限（0 不限）。
	TokenRecords  []TokenRecord
	MaxUserTokens int
	// QuotaPerUnit 是 GET /api/status 报告的 quota_per_unit（每美元的额度点数）；为空时为 New API 的默认 500000，"omit" 时不报告。
	QuotaPerUnit string
}

// Channel 是一个渠道（model.Channel）。名称之外的敏感字段（base_url、other、remark、channel_info 的停用原因等）在回复中带 SECRET_ 标记。
type Channel struct {
	ID     int
	Type   int
	Status int
	Name   string
	Group  string
}

// adminRoutes 是 dedicated 级别端点需要的 PAT scope（middleware/access_token_routes.go 与 router/channel-router.go 的权限），
// 这些路由另需管理员角色（AdminAuth：role < 10 为 403 AUTH_INSUFFICIENT_PRIVILEGE）。
var adminRoutes = map[string]string{
	"GET " + ChannelsPath:      "channel:read",
	"GET " + EnabledModelsPath: "channel:read",
	"GET " + AllGroupsPath:     "group:read",
	"GET " + DataAllPath:       "log:read",
	"GET " + LogAllPath:        "log:read",
}

// dedicated 级别的端点与无需认证的状态端点。
const (
	// ChannelsPath 是模拟管理员渠道分页读取的端点。
	ChannelsPath = "/api/channel/"
	// EnabledModelsPath 是模拟启用渠道模型列表的端点。
	EnabledModelsPath = "/api/channel/models_enabled"
	// AllGroupsPath 是模拟管理员读取全部分组名的端点。
	AllGroupsPath = "/api/group/"
	// DataAllPath 是模拟管理员读取全部用户用量聚合的端点。
	DataAllPath = "/api/data/"
	// LogAllPath 是模拟管理员读取全部用户消费日志的端点。
	LogAllPath = "/api/log/"
	// StatusPath 是模拟无需认证的后端状态读取的端点。
	StatusPath = "/api/status"
)

// LogEntry 是日志表的一行（model.Log）。Type 2 为消费日志。
type LogEntry struct {
	UserID                                                  int
	RequestID                                               string
	CreatedAt                                               int64
	Type                                                    int
	Model, Group, TokenName                                 string
	TokenID, PromptTokens, CompletionTokens, Quota, UseTime int64
	Stream                                                  bool
}

// QuotaRow 是 quota_data 的一行（按小时、按模型）。
type QuotaRow struct {
	UserID                  int
	Model                   string
	CreatedAt               int64
	Count, Quota, TokenUsed int64
}

// GroupRatio 是一个分组对用户的倍率；Auto 为自动分组（ratio 为 "auto"）。
type GroupRatio struct {
	Ratio float64
	Auto  bool
}

// PricedModel 是定价页的一个模型（model.Pricing）。QuotaType 0 按 Token 倍率，1 按次价格。
type PricedModel struct {
	Model                                   string
	QuotaType                               int
	ModelRatio, CompletionRatio, ModelPrice float64
	CacheRatio                              *float64
	Groups                                  []string
}

// User 是后端用户。Email、AffCode、DisplayName 带 SECRET_ 标记时用来断言 connector 丢弃它们。
type User struct {
	Username    string
	DisplayName string
	Email       string
	AffCode     string
	// Role 是 common.Role*：1 普通用户、10 管理员、100 root。
	Role  int
	Group string
	// Quota 是钱包余额（额度点数），UsedQuota 是已用额度。
	Quota, UsedQuota, RequestCount int64
	// Disabled 的用户的 PAT 一律 401（AUTH_USER_DISABLED）。
	Disabled bool
}

// PAT 是一个个人访问令牌：所属用户与 scope（如 profile:read、usage:read）。
type PAT struct {
	UserID  int
	Scopes  []string
	Expired bool
}

// patRoutes 是 self 级别端点需要的 PAT scope（middleware/access_token_routes.go；空串为任何有效 PAT，accessTokenAnyRule）。
var patRoutes = map[string]string{
	"GET " + SelfPath:       "profile:read",
	"GET " + DataSelfPath:   "usage:read",
	"GET " + LogSelfPath:    "usage:read",
	"GET " + GroupsPath:     "profile:read",
	"GET " + UserModelsPath: "profile:read",
	"GET " + PricingPath:    "",
}

// self 级别的其他端点。
const (
	// DataSelfPath 是模拟 PAT 所属用户用量聚合的端点。
	DataSelfPath = "/api/data/self"
	// LogSelfPath 是模拟 PAT 所属用户消费日志的端点。
	LogSelfPath = "/api/log/self"
	// GroupsPath 是模拟 PAT 所属用户可用分组及倍率的端点。
	GroupsPath = "/api/user/self/groups"
	// UserModelsPath 是模拟 PAT 所属用户可用模型的端点。
	UserModelsPath = "/api/user/models"
	// PricingPath 是模拟按用户分组过滤模型定价的端点。
	PricingPath = "/api/pricing"
)

// SelfPath 是 PAT 所属用户的资料端点。
const SelfPath = "/api/user/self"

// TokenUsage 是一个令牌的额度（额度点数）：Granted = Remain + Used，Unlimited 时 New API 仍报告两个数。
type TokenUsage struct {
	Remain, Used int64
	Unlimited    bool
	// ExpiresAt 是 Unix 秒；0 为永不过期（New API 把 -1 报告为 0）。
	ExpiresAt int64
}

// TokenUsagePath 是推理令牌读取自身额度的端点。
const TokenUsagePath = "/api/usage/token/" //nolint:gosec // G101: an endpoint path, not a credential

// Server 是假 New API。
type Server struct {
	*httptest.Server
	opt      Options
	mu       sync.Mutex
	fail     map[string]Failure
	mfail    map[string]int
	requests []Request
	// records are the owned tokens (tokens.go); tokenFail injects one failure per token route.
	records     []TokenRecord
	nextTokenID int
	tokenFail   map[string]int
	// version overrides Options.Version (SetVersion).
	version string
}

// SetVersion 改变 X-New-Api-Version 报告的版本（模拟后端升级，测试版本门）；为空时恢复 Options.Version。
func (s *Server) SetVersion(v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.version = v
}

// New 启动假后端；测试结束时关闭。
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

// Fail 让请求 model 的推理调用按 f 失败；model 为 "*" 时对所有模型生效。
func (s *Server) Fail(model string, f Failure) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail[model] = f
}

// FailManagement 让管理端点 path（如 TokenUsagePath）以 status 失败（错误体带 SECRET_ 标记）。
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

// ManagementRequests 返回收到的 /api/* 请求（管理面），供测试断言 connector 只调用它允许列表中的端点。
func (s *Server) ManagementRequests() []Request {
	var out []Request
	for _, r := range s.Requests() {
		if strings.HasPrefix(r.Path, "/api/") {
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

// RequestIDHeader 是 New API 在每个回复上报告请求 ID 的响应头（middleware/request-id.go，与日志表的 request_id 相同）。
const RequestIDHeader = "X-Oneapi-Request-Id"

// RequestID 是假后端第 n 个请求（从 1 开始）的请求 ID（New API 的形态：时间戳与随机串）。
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
	token, ok := s.token(key)
	return ok && !slices.ContainsFunc(s.opt.DisabledTokens, func(t string) bool { return strings.TrimPrefix(t, "sk-") == token })
}

// tokenUsage follows TokenAuthReadOnly + GetTokenUsage.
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
	// the controller looks the token up again from "Bearer <key>" with only "sk-" removed (no "-" cut)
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

// token is the registered token (without "sk-") matching key: one of Options.Tokens or an owned record.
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

// patUser follows UserAuth for a PAT (Authorization: Bearer nap_…, no New-Api-User needed): an unknown or
// expired token or a disabled user is 401, a token without the route's scope 403 (ACCESS_TOKEN_SCOPE_DENIED).
// ok is false when the reply has been written.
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

// self follows GetSelf (buildSelfUserData): the whole dashboard DTO, sensitive fields included.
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

// writeData writes `{"success":true,"message":"","data":…}` (common.ApiSuccess).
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

// dataSelf follows GetUserQuotaDates (GetQuotaDataByUserId): the user's rows in [start, end] grouped by model
// and hour, with the username.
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

// logSelf follows GetUserLogs: the user's logs filtered by type, time range, request_id and token_name, newest
// first, paginated (page_size at most 100), with display IDs and every column a log row has (content, other, ip,
// username… carry SECRET_ markers).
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

// groups follows GetUserGroups: usable groups with the user's ratio (a number, or "auto") and a description.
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

// pricing follows GetPricing (HeaderNavModuleAuth("pricing")): with the module off a non-root caller gets 403;
// otherwise the models with their ratios or prices, vendors, group ratios and usable groups.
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

// status follows GetStatus: public, the configured server address among many other settings.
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

// channels follows GetAllChannels: paginated (p, page_size), the key omitted (Omit("key") + clearChannelInfo), every
// other column present (base_url, other, remark… carry SECRET_ markers).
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
