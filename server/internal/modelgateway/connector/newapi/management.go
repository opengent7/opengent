package newapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
)

// 管理通道（plan §6.1.1、§6.4）。依据 v1.0.0-rc.44（633b4c5b190d）的源码：
//
//   - GET /api/usage/token/（router/api-router.go 的 usageRoute，中间件 TokenAuthReadOnly，controller/token.go 的
//     GetTokenUsage）：推理令牌（Authorization: Bearer，去掉 sk- 后按 - 截取第一段）读自己的额度；只有被明确停用的令牌 401，
//     过期 / 用尽的令牌照样可读。回复 `{"code":true,"message":"ok","data":{"object":"token_usage","name","total_granted",
//     "total_used","total_available","unlimited_quota","model_limits","model_limits_enabled","expires_at"}}`；令牌不存在 401
//     `{"success":false,"message"}`，读取失败为 200 `{"success":false,"message"}`。金额是额度点数（受 QuotaPerUnit 与倍率
//     影响），`expires_at` 是 Unix 秒（0 为永不过期）。只取额度数字、是否无限与过期时间；令牌名称与模型限制（模型名）丢弃。
//   - 每个回复都带 X-New-Api-Version（main.go 全局的 middleware.Version），版本门从这里读取，不另调 /api/status。
//   - GET /api/user/self（self 级别的级别探测，router/api-router.go 的 selfRoute：UserAuth + controller/user.go 的 GetSelf，PAT 需要
//     profile:read）：管理 PAT 以 Authorization: Bearer nap_… 发出（PAT 不需要 New-Api-User 头，middleware/auth.go 的
//     classifyDashboardCredential），回复 `{"success":true,"data":{"id","username","display_name","role","status","email",
//     "group","quota","used_quota","request_count","aff_code",…}}`。探测只取 id、username 与 role（role ≥ 10 为管理员 / root，
//     common.RoleAdminUser）；其余字段（邮箱、第三方账号 ID、邀请码、设置等）丢弃。PAT 无效 / 过期 / 用户停用 401，缺少 scope 403
//     `ACCESS_TOKEN_SCOPE_DENIED`。

//
// self 级别的读取（PR E.4，管理 PAT 只有个人 scope：profile、usage、api_key、wallet；handler 都按 PAT 所属用户过滤）：
//
//   - quota.read 的钱包部分：GET /api/user/self（profile:read）的 quota（余额）与 used_quota（已用），额度点数。
//   - usage.read：GET /api/data/self（usage:read，controller/usedata.go 的 GetUserQuotaDates）——按小时、按模型的聚合
//     `{model_name, created_at, count, quota, token_used, username, user_id}`，只有 Token 总数；username 丢弃。时间范围受后端
//     log_setting.max_range_days（默认 365 天）限制。
//   - usage.reconcile：GET /api/log/self（usage:read，controller/log.go 的 GetUserLogs，按用户 ID 过滤）——`p` / `page_size`（最多 100）、
//     `type=2`（消费日志）、`start_timestamp` / `end_timestamp`、`request_id`、`token_name`；回复 `{page, page_size, total, items}`。
//     只保留 request_id、created_at、model_name、group、token_id、prompt_tokens、completion_tokens、quota、use_time、is_stream；content、
//     other、ip、username、token_name、channel、upstream_request_id 丢弃。日志的 id 对普通用户是本页的序号（assignDisplayLogIds），
//     不稳定，也丢弃；request_id 与响应头 X-Oneapi-Request-Id 相同，即 llm_attempts.backend_trace_id。
//   - routes.read：GET /api/user/self/groups（profile:read，controller/group.go 的 GetUserGroups）——`{分组: {ratio, desc}}`，ratio 为
//     数字或 "auto"，desc（自由文本）丢弃；GET /api/user/models（profile:read，controller/user.go 的 GetUserModels）——用户可用分组中
//     启用的模型名。方案中的 /api/models 是按渠道类型的全局模型表（DashboardListModels），与用户无关，不使用。
//   - pricing.read：GET /api/pricing（任何有效 PAT，accessTokenAnyRule；按 PAT 所属用户的分组过滤）——模型的 model_name、quota_type
//     （0 按 Token 倍率、1 按次价格）、model_ratio、completion_ratio、model_price、cache_ratio、create_cache_ratio、enable_groups，
//     与 group_ratio；描述、图标、标签、供应商、计费表达式与插件变体丢弃。定价模块关闭时非 root 为 403，归为 unsupported。

// ManagementEndpoints 是 New API 管理客户端的允许列表：推理令牌的额度读取，与 self 级别的级别探测、钱包额度、用量与日志、分组与模型、
// 价格。
var ManagementEndpoints = []connector.Endpoint{
	{Method: http.MethodGet, Path: "/api/usage/token/"},
	{Method: http.MethodGet, Path: SelfPath},
	{Method: http.MethodGet, Path: DataSelfPath},
	{Method: http.MethodGet, Path: LogSelfPath},
	{Method: http.MethodGet, Path: GroupsPath},
	{Method: http.MethodGet, Path: UserModelsPath},
	{Method: http.MethodGet, Path: PricingPath},
	{Method: http.MethodGet, Path: StatusPath},
	{Method: http.MethodGet, Path: ChannelsPath},
	{Method: http.MethodGet, Path: EnabledModelsPath},
	{Method: http.MethodGet, Path: AllGroupsPath},
	{Method: http.MethodGet, Path: DataAllPath},
	{Method: http.MethodGet, Path: LogAllPath},
	// 托管轮换推理令牌（tokens.issue，PR E.7，tokens.go）与级别探测的 api_key:reveal 确认（令牌 ID 0）。
	{Method: http.MethodGet, Path: TokenSearchPath},
	{Method: http.MethodPost, Path: TokenCreatePath},
	{Method: http.MethodPost, Path: TokenKeyPath},
	{Method: http.MethodDelete, Path: TokenDeletePath},
}

// dedicated 级别（PR E.5，管理员 PAT：role ≥ 10，scope profile:read 用于级别探测，channel:read、group:read、log:read 用于读取；这些是
// 全局权限，只在连接满足专属后端的隔离条件时由 Host 交给读取）。依据 v1.0.0-rc.44：
//
//   - 级别探测：GET /api/user/self 的角色必须是管理员 / root（否则结果为 not_privileged）；另读无需认证的 GET /api/status 的
//     server_address（管理员设置的对外地址，默认 http://localhost:3000）作为后端身份。
//   - accounts.read：GET /api/channel/（channel:read，router/channel-router.go，controller/channel.go 的 GetAllChannels，分页 p /
//     page_size，回复 `{success, data:{items, total, page, page_size, type_counts}}`；Key 已被 Omit("key") 与 clearChannelInfo 去掉）。
//     只保留摘要后的 ID、脱敏名称、渠道类型（已知类型的名称，否则 type_<n>）、状态（1 启用、2 手动停用、3 自动停用）与分组；
//     base_url、other、other_info、models、model_mapping、settings、header / param override、remark、tag、余额、test_model、
//     openai_organization 与 channel_info（含停用原因）丢弃。POST /api/channel/:id/key（root + 安全验证）永远不可达。
//   - routes.read：GET /api/group/（group:read，全部分组名，没有倍率）与 GET /api/channel/models_enabled（channel:read，启用渠道中的
//     模型名）。
//   - usage.read / usage.reconcile：GET /api/data/（log:read，全部用户按小时、按模型的聚合，username 丢弃）与 GET /api/log/（log:read，
//     全部用户的日志，与 self 的投影相同：username、ip、content、other、channel、token_name 等丢弃）。专属后端只服务本租户，全部用户即
//     本租户的用量。
//   - pricing.read 与 self 相同（/api/pricing，管理员 PAT 看到管理员可用分组的定价）。

// dedicated 级别的端点。
const (
	// StatusPath 是无需认证的后端身份与额度单位查询端点。
	StatusPath = "/api/status"
	// ChannelsPath 是管理员分页读取渠道摘要的端点。
	ChannelsPath = "/api/channel/"
	// EnabledModelsPath 是管理员读取启用渠道模型的端点。
	EnabledModelsPath = "/api/channel/models_enabled"
	// AllGroupsPath 是管理员读取全部分组名的端点。
	AllGroupsPath = "/api/group/"
	// DataAllPath 是管理员读取全部用户用量聚合的端点。
	DataAllPath = "/api/data/"
	// LogAllPath 是管理员读取全部用户消费日志的端点。
	LogAllPath = "/api/log/"
)

// self 级别的端点。
const (
	// SelfPath 是 PAT 所属用户的资料端点（级别探测与钱包额度）。
	SelfPath = "/api/user/self"
	// DataSelfPath 是 PAT 所属用户的用量聚合端点。
	DataSelfPath = "/api/data/self"
	// LogSelfPath 是 PAT 所属用户的消费日志端点。
	LogSelfPath = "/api/log/self"
	// GroupsPath 是 PAT 所属用户可用分组及倍率的端点。
	GroupsPath = "/api/user/self/groups"
	// UserModelsPath 是 PAT 所属用户可用模型的端点。
	UserModelsPath = "/api/user/models"
	// PricingPath 是按 PAT 所属用户分组过滤的模型定价端点。
	PricingPath = "/api/pricing"
)

// roleAdminUser 是 New API 管理员的角色值（common.RoleAdminUser；root 为 100）：达到它的用户的 PAT 是全局凭据。
const roleAdminUser = 10

// maxUsernameLen 是 New API 用户名的长度上限（model.User 的 Username 为 max=20，这里放宽）。
const maxUsernameLen = 64

// probeScope reads the identity behind the management PAT (GET /api/user/self): the user ID, name and whether
// the user is an administrator; nothing else from the reply leaves the connector. It also confirms whether the PAT
// has api_key:reveal (probeReveal, the tokens.issue grant, product decision 159).
func probeScope(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.ScopeIdentity, error) {
	res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{Method: http.MethodGet, Path: SelfPath, Header: connector.BearerHeader(t.Credential)})
	if err != nil {
		return modelgateway.ScopeIdentity{}, err
	}
	var body struct {
		Success bool `json:"success"`
		Data    *struct {
			ID       int64  `json:"id"`
			Username string `json:"username"`
			Role     *int   `json:"role"`
		} `json:"data"`
	}
	if json.Unmarshal(res.Body, &body) != nil || !body.Success || body.Data == nil || body.Data.ID <= 0 || body.Data.Role == nil {
		return modelgateway.ScopeIdentity{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}
	id := modelgateway.ScopeIdentity{
		ID: strconv.FormatInt(body.Data.ID, 10), Name: modelgateway.CleanLabel(body.Data.Username, maxUsernameLen),
		Privileged: *body.Data.Role >= roleAdminUser,
	}
	if t.Tier == modelgateway.TierDedicated {
		id.BackendAddress = serverAddress(ctx, c, t.BaseURL)
	}
	reveal, err := probeReveal(ctx, c, t)
	if err != nil {
		return modelgateway.ScopeIdentity{}, err
	}
	if reveal {
		id.Grants = []string{modelgateway.GrantTokenIssue}
	}
	return id, nil
}

// serverAddress reads the address the backend's administrator configured as its public address (GET /api/status,
// no credential); an unset or unreadable one is empty.
func serverAddress(ctx context.Context, c *connector.ManagementClient, base *url.URL) string {
	res, err := c.Do(ctx, base, connector.ManagementRequest{Method: http.MethodGet, Path: StatusPath})
	if err != nil {
		return ""
	}
	var body struct {
		Data struct {
			ServerAddress string `json:"server_address"`
		} `json:"data"`
	}
	if json.Unmarshal(res.Body, &body) != nil {
		return ""
	}
	return modelgateway.CleanLabel(body.Data.ServerAddress, 256)
}

// quotaPerUnit reads the backend's QuotaPerUnit (quota points per US dollar, common.QuotaPerUnit) from GET /api/status
// (no credential); an unreadable, non-numeric or non-positive value is empty.
func quotaPerUnit(ctx context.Context, c *connector.ManagementClient, base *url.URL) string {
	res, err := c.Do(ctx, base, connector.ManagementRequest{Method: http.MethodGet, Path: StatusPath})
	if err != nil {
		return ""
	}
	var body struct {
		Data struct {
			QuotaPerUnit json.Number `json:"quota_per_unit"`
		} `json:"data"`
	}
	dec := json.NewDecoder(bytes.NewReader(res.Body))
	dec.UseNumber()
	if dec.Decode(&body) != nil {
		return ""
	}
	v := modelgateway.Decimal(body.Data.QuotaPerUnit.String())
	if f, err := strconv.ParseFloat(v, 64); err != nil || f <= 0 {
		return ""
	}
	return v
}

// VersionHeader 是 New API 在每个回复上报告版本的响应头。
const VersionHeader = "X-New-Api-Version"

// readQuota reads the inference token's own quota (GET /api/usage/token/).
func readQuota(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendQuota, error) {
	res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{
		Method: http.MethodGet, Path: "/api/usage/token/", Header: connector.BearerHeader(t.Credential),
	})
	if err != nil {
		return modelgateway.BackendQuota{}, err
	}
	var body struct {
		Success *bool `json:"success"`
		Data    *struct {
			Object         string      `json:"object"`
			TotalGranted   json.Number `json:"total_granted"`
			TotalUsed      json.Number `json:"total_used"`
			TotalAvailable json.Number `json:"total_available"`
			UnlimitedQuota bool        `json:"unlimited_quota"`
			ExpiresAt      int64       `json:"expires_at"`
		} `json:"data"`
	}
	dec := json.NewDecoder(bytes.NewReader(res.Body))
	dec.UseNumber()
	// a 200 with success:false is a failed read (GetTokenUsage's ApiErrorI18n); anything but token_usage is not this API
	if err := dec.Decode(&body); err != nil || body.Data == nil || body.Data.Object != "token_usage" ||
		(body.Success != nil && !*body.Success) {
		return modelgateway.BackendQuota{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}
	d := body.Data
	q := modelgateway.BackendQuota{
		ReportMeta: c.Meta(res.Header.Get(VersionHeader)),
		Scope:      modelgateway.QuotaScopeToken, Unit: modelgateway.UnitQuotaPoints, Unlimited: d.UnlimitedQuota,
		Used: modelgateway.Decimal(d.TotalUsed.String()),
	}
	if !d.UnlimitedQuota {
		q.Limit = modelgateway.Decimal(d.TotalGranted.String())
		q.Remaining = modelgateway.Decimal(d.TotalAvailable.String())
	}
	if d.ExpiresAt > 0 {
		at := time.Unix(d.ExpiresAt, 0).UTC()
		q.ExpiresAt = &at
	}
	return q, nil
}

// selfGet makes one self-tier read with the management PAT and returns the reply's data (success:false is
// upstream_http) and the version header.
func selfGet(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, path string, q url.Values) (*json.Decoder, string, error) {
	res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{Method: http.MethodGet, Path: path, Query: q, Header: connector.BearerHeader(t.Credential)})
	if err != nil {
		return nil, "", err
	}
	var env struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	if json.Unmarshal(res.Body, &env) != nil || !env.Success || len(env.Data) == 0 {
		return nil, "", modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}
	dec := json.NewDecoder(bytes.NewReader(env.Data))
	dec.UseNumber()
	return dec, res.Header.Get(VersionHeader), nil
}

// bad maps a decoding failure of a backend reply to upstream_http.
func bad(err error) error {
	if err != nil {
		return modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, 0, nil)
	}
	return nil
}

// readUserQuota reads the PAT's user's wallet (GET /api/user/self): the balance and what has been used, in
// quota points.
func readUserQuota(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendQuota, error) {
	dec, version, err := selfGet(ctx, c, t, SelfPath, nil)
	if err != nil {
		return modelgateway.BackendQuota{}, err
	}
	var u struct {
		Quota     *json.Number `json:"quota"`
		UsedQuota json.Number  `json:"used_quota"`
	}
	if err := bad(dec.Decode(&u)); err != nil || u.Quota == nil {
		return modelgateway.BackendQuota{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, 0, nil)
	}
	return modelgateway.BackendQuota{
		ReportMeta: c.Meta(version), Scope: modelgateway.QuotaScopeBalance, Unit: modelgateway.UnitQuotaPoints,
		Remaining: modelgateway.Decimal(u.Quota.String()), Used: modelgateway.Decimal(u.UsedQuota.String()),
	}, nil
}

// dayRange is the Unix seconds of [from 00:00, to 23:59:59] (UTC).
func dayRange(r modelgateway.UsageRange) (int64, int64) {
	from := time.Date(r.From.Year(), r.From.Month(), r.From.Day(), 0, 0, 0, 0, time.UTC)
	to := time.Date(r.To.Year(), r.To.Month(), r.To.Day(), 0, 0, 0, 0, time.UTC).Add(24*time.Hour - time.Second)
	return from.Unix(), to.Unix()
}

// figures accumulates one aggregate row: requests, total tokens and the quota spent (the actual deduction).
type figures struct {
	requests, tokens, quota int64
}

func (f *figures) add(count, tokens, quota int64) {
	f.requests += count
	f.tokens += tokens
	f.quota += quota
}

func (f figures) usage() modelgateway.UsageFigures {
	return modelgateway.UsageFigures{
		Requests: f.requests, TotalTokens: f.tokens,
		Costs: []modelgateway.BackendCost{{Basis: modelgateway.CostBasisActual, Amount: strconv.FormatInt(f.quota, 10)}},
	}
}

// readSelfUsage reads the PAT's user's usage over the range: the hourly per-model aggregates (GET /api/data/self)
// folded into a range total, UTC days and models, and the most recent consumption log entries (GET /api/log/self,
// filtered by request_id / token_name when given).
func readSelfUsage(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, r modelgateway.UsageRange) (modelgateway.BackendUsage, error) {
	start, end := dayRange(r)
	span := url.Values{"start_timestamp": {strconv.FormatInt(start, 10)}, "end_timestamp": {strconv.FormatInt(end, 10)}}
	dataPath, logPath := DataSelfPath, LogSelfPath
	if t.Tier == modelgateway.TierDedicated {
		// the administrator's PAT on a dedicated backend: every user's aggregates and logs (log:read)
		dataPath, logPath = DataAllPath, LogAllPath
	}
	dec, version, err := selfGet(ctx, c, t, dataPath, span)
	if err != nil {
		return modelgateway.BackendUsage{}, err
	}
	var rows []struct {
		ModelName string `json:"model_name"`
		CreatedAt int64  `json:"created_at"`
		Count     int64  `json:"count"`
		Quota     int64  `json:"quota"`
		TokenUsed int64  `json:"token_used"`
	}
	if err := bad(dec.Decode(&rows)); err != nil {
		return modelgateway.BackendUsage{}, err
	}
	var total figures
	days, models := map[string]*figures{}, map[string]*figures{}
	for _, row := range rows {
		if row.CreatedAt < start || row.CreatedAt > end {
			continue
		}
		total.add(row.Count, row.TokenUsed, row.Quota)
		day := time.Unix(row.CreatedAt, 0).UTC().Format(time.DateOnly)
		if days[day] == nil {
			days[day] = &figures{}
		}
		days[day].add(row.Count, row.TokenUsed, row.Quota)
		if name := modelgateway.CleanLabel(row.ModelName, 256); name != "" {
			if models[name] == nil {
				models[name] = &figures{}
			}
			models[name].add(row.Count, row.TokenUsed, row.Quota)
		}
	}
	out := modelgateway.BackendUsage{
		ReportMeta: c.Meta(version), Unit: modelgateway.UnitQuotaPoints,
		From: r.From.UTC().Format(time.DateOnly), To: r.To.UTC().Format(time.DateOnly), TotalTokensOnly: true,
		Totals: []modelgateway.UsageTotal{{Period: modelgateway.UsagePeriodRange, UsageFigures: total.usage()}},
		Daily:  []modelgateway.UsageDay{}, Models: []modelgateway.UsageModel{},
	}
	for _, d := range slices.Sorted(maps.Keys(days)) {
		out.Daily = append(out.Daily, modelgateway.UsageDay{Date: d, UsageFigures: days[d].usage()})
	}
	for name, f := range models {
		out.Models = append(out.Models, modelgateway.UsageModel{Model: name, UsageFigures: f.usage()})
	}
	slices.SortFunc(out.Models, func(a, b modelgateway.UsageModel) int {
		if a.Requests != b.Requests {
			return int(b.Requests - a.Requests)
		}
		return strings.Compare(a.Model, b.Model)
	})
	q := url.Values{"p": {"1"}, "page_size": {strconv.Itoa(modelgateway.MaxUsageRequests)}, "type": {"2"}}
	for k, v := range span {
		q[k] = v
	}
	if r.RequestID != "" {
		q.Set("request_id", r.RequestID)
	}
	if r.TokenName != "" {
		q.Set("token_name", r.TokenName)
	}
	dec, _, err = selfGet(ctx, c, t, logPath, q)
	if err != nil {
		return modelgateway.BackendUsage{}, err
	}
	var page logPage
	if err := bad(dec.Decode(&page)); err != nil {
		return modelgateway.BackendUsage{}, err
	}
	out.Requests = make([]modelgateway.UsageRequest, 0, len(page.Items))
	for _, it := range page.Items {
		if len(out.Requests) == modelgateway.MaxUsageRequests {
			break
		}
		if req, ok := it.request(); ok {
			out.Requests = append(out.Requests, req)
		}
	}
	out.RequestsTruncated = page.Total > int64(len(out.Requests))
	return out, nil
}

// logPage is the part of a GET /api/log/self (or /api/log/) page OpenGent keeps.
type logPage struct {
	Total int64     `json:"total"`
	Items []logItem `json:"items"`
}

// logItem is the allowlisted part of a log row: content, other, ip, username, token_name, channel and the
// upstream request ID are never decoded.
type logItem struct {
	RequestID        string      `json:"request_id"`
	CreatedAt        int64       `json:"created_at"`
	ModelName        string      `json:"model_name"`
	Group            string      `json:"group"`
	TokenID          int64       `json:"token_id"`
	PromptTokens     int64       `json:"prompt_tokens"`
	CompletionTokens int64       `json:"completion_tokens"`
	Quota            json.Number `json:"quota"`
	UseTime          int64       `json:"use_time"`
	IsStream         bool        `json:"is_stream"`
}

// request projects a log row; a row without a usable request ID or time is skipped.
func (it logItem) request() (modelgateway.UsageRequest, bool) {
	id := modelgateway.CleanTraceID(it.RequestID)
	if id == "" || it.CreatedAt <= 0 {
		return modelgateway.UsageRequest{}, false
	}
	return modelgateway.UsageRequest{
		RequestID: id, CreatedAt: time.Unix(it.CreatedAt, 0).UTC(), Model: modelgateway.CleanLabel(it.ModelName, 256),
		Group: modelgateway.CleanLabel(it.Group, 64), TokenID: max(it.TokenID, 0), PromptTokens: max(it.PromptTokens, 0),
		CompletionTokens: max(it.CompletionTokens, 0), Quota: modelgateway.Decimal(it.Quota.String()),
		UseTimeSeconds: max(it.UseTime, 0), Stream: it.IsStream,
	}, true
}

// logPageSize 是读取日志的页大小（New API 的 GetPageQuery 最多 100）。
const logPageSize = 100

// readReconciliation reads every consumption log entry in [Since, Until) for the reconciliation report
// (usage.reconcile, PR E.6): GET /api/log/self (the PAT's user) or, on a dedicated connection, GET /api/log/
// (every user), type=2, newest first, page by page up to MaxReconcileRequests entries. Entries are de-duplicated
// by request ID (a log written while paging shifts the pages).
//
// With r.CurrentToken (connection option reconcile_scope = current_token, item 180) only the entries of the
// connection's current inference token are read (token_name = the name the token reports for itself); with
// r.QuotaPerUnit (item 179) the backend's QuotaPerUnit is read from GET /api/status (public), empty when unreadable.
func readReconciliation(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, r modelgateway.ReconcileRange) (modelgateway.BackendRequests, error) {
	logPath := LogSelfPath
	if t.Tier == modelgateway.TierDedicated {
		logPath = LogAllPath
	}
	since, until := r.Since.UTC().Unix(), r.Until.UTC().Unix()-1 // end_timestamp is inclusive
	out := modelgateway.BackendRequests{Unit: modelgateway.UnitQuotaPoints, Requests: []modelgateway.UsageRequest{}}
	token := ""
	if r.CurrentToken != nil {
		name, _, err := tokenName(ctx, c, t, *r.CurrentToken)
		if err != nil {
			return modelgateway.BackendRequests{}, err
		}
		if name == "" {
			// an unnamed token cannot be told apart from the user's other tokens by name
			return modelgateway.BackendRequests{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, 0, nil)
		}
		token, out.TokenScoped = name, true
	}
	if r.QuotaPerUnit {
		out.QuotaPerUnit = quotaPerUnit(ctx, c, t.BaseURL)
	}
	seen := map[string]bool{}
	version := ""
	for page := 1; page <= modelgateway.MaxReconcileRequests/logPageSize; page++ {
		q := url.Values{
			"p": {strconv.Itoa(page)}, "page_size": {strconv.Itoa(logPageSize)}, "type": {"2"},
			"start_timestamp": {strconv.FormatInt(since, 10)}, "end_timestamp": {strconv.FormatInt(until, 10)},
		}
		if token != "" {
			q.Set("token_name", token)
		}
		dec, v, err := selfGet(ctx, c, t, logPath, q)
		if err != nil {
			return modelgateway.BackendRequests{}, err
		}
		if page == 1 {
			version = v
		}
		var p logPage
		if err := bad(dec.Decode(&p)); err != nil {
			return modelgateway.BackendRequests{}, err
		}
		for _, it := range p.Items {
			req, ok := it.request()
			if !ok || seen[req.RequestID] || req.CreatedAt.Unix() < since || req.CreatedAt.Unix() > until {
				continue
			}
			seen[req.RequestID] = true
			out.Requests = append(out.Requests, req)
		}
		if len(p.Items) < logPageSize || int64(page*logPageSize) >= p.Total {
			out.ReportMeta = c.Meta(version)
			return out, nil
		}
	}
	// the last page still had more: there are records older than the oldest one read
	out.ReportMeta, out.Truncated = c.Meta(version), true
	return out, nil
}

// readRoutes reads the groups the PAT's user may use with their ratios (GET /api/user/self/groups) and the
// models enabled in those groups (GET /api/user/models).
func readRoutes(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendRoutes, error) {
	if t.Tier == modelgateway.TierDedicated {
		return readAllRoutes(ctx, c, t)
	}
	dec, version, err := selfGet(ctx, c, t, GroupsPath, nil)
	if err != nil {
		return modelgateway.BackendRoutes{}, err
	}
	var groups map[string]struct {
		Ratio json.RawMessage `json:"ratio"`
	}
	if err := bad(dec.Decode(&groups)); err != nil {
		return modelgateway.BackendRoutes{}, err
	}
	out := modelgateway.BackendRoutes{ReportMeta: c.Meta(version), Groups: []modelgateway.RouteGroup{}, Models: []string{}}
	for _, name := range slices.Sorted(maps.Keys(groups)) {
		clean := modelgateway.CleanLabel(name, 64)
		if clean == "" {
			continue
		}
		g := modelgateway.RouteGroup{Name: clean}
		var auto string
		if json.Unmarshal(groups[name].Ratio, &auto) == nil {
			g.Auto = auto == "auto"
		} else {
			var n json.Number
			if json.Unmarshal(groups[name].Ratio, &n) == nil {
				g.Ratio = modelgateway.Decimal(n.String())
			}
		}
		out.Groups = append(out.Groups, g)
	}
	dec, _, err = selfGet(ctx, c, t, UserModelsPath, nil)
	if err != nil {
		return modelgateway.BackendRoutes{}, err
	}
	var models []string
	if err := bad(dec.Decode(&models)); err != nil {
		return modelgateway.BackendRoutes{}, err
	}
	seen := map[string]bool{}
	for _, m := range models {
		name := modelgateway.CleanLabel(m, 256)
		if name == "" || seen[name] {
			continue
		}
		if len(out.Models) == modelgateway.MaxRouteModels {
			out.ModelsTruncated = true
			break
		}
		seen[name] = true
		out.Models = append(out.Models, name)
	}
	return out, nil
}

// readPricing reads the pricing the PAT's user sees (GET /api/pricing): per-model ratios or prices and the
// group ratios. A 403 is the pricing page turned off for non-root users: unsupported, not a rejected credential.
func readPricing(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendPricing, error) {
	res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{Method: http.MethodGet, Path: PricingPath, Header: connector.BearerHeader(t.Credential)})
	var me *modelgateway.Error
	if errors.As(err, &me) && me.StatusCode == http.StatusForbidden {
		return modelgateway.BackendPricing{}, modelgateway.NewError(modelgateway.ErrorUnsupported, me.StatusCode, nil)
	}
	if err != nil {
		return modelgateway.BackendPricing{}, err
	}
	var body struct {
		Success bool `json:"success"`
		Data    []struct {
			ModelName        string       `json:"model_name"`
			QuotaType        int          `json:"quota_type"`
			ModelRatio       json.Number  `json:"model_ratio"`
			CompletionRatio  json.Number  `json:"completion_ratio"`
			ModelPrice       json.Number  `json:"model_price"`
			CacheRatio       *json.Number `json:"cache_ratio"`
			CreateCacheRatio *json.Number `json:"create_cache_ratio"`
			EnableGroups     []string     `json:"enable_groups"`
		} `json:"data"`
		GroupRatio map[string]json.Number `json:"group_ratio"`
	}
	dec := json.NewDecoder(bytes.NewReader(res.Body))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil || !body.Success {
		return modelgateway.BackendPricing{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}
	out := modelgateway.BackendPricing{
		ReportMeta: c.Meta(res.Header.Get(VersionHeader)), BillingScope: "user", Multipliers: []modelgateway.RateMultiplier{},
		Models: []modelgateway.ModelPricing{},
	}
	for _, g := range slices.Sorted(maps.Keys(body.GroupRatio)) {
		name, v := modelgateway.CleanLabel(g, 64), modelgateway.Decimal(body.GroupRatio[g].String())
		if name != "" && v != "" {
			out.Multipliers = append(out.Multipliers, modelgateway.RateMultiplier{Kind: modelgateway.MultiplierGroup, Group: name, Value: v})
		}
	}
	opt := func(n *json.Number) string {
		if n == nil {
			return ""
		}
		return modelgateway.Decimal(n.String())
	}
	for _, m := range body.Data {
		name := modelgateway.CleanLabel(m.ModelName, 256)
		if name == "" {
			continue
		}
		if len(out.Models) == modelgateway.MaxPricedModels {
			out.ModelsTruncated = true
			break
		}
		p := modelgateway.ModelPricing{Model: name}
		switch m.QuotaType {
		case 0:
			p.BillingMode = modelgateway.BillingModeRatio
			p.ModelRatio, p.CompletionRatio = modelgateway.Decimal(m.ModelRatio.String()), modelgateway.Decimal(m.CompletionRatio.String())
			p.CacheRatio, p.CacheWriteRatio = opt(m.CacheRatio), opt(m.CreateCacheRatio)
		case 1:
			p.BillingMode = modelgateway.BillingModePerRequest
			p.ModelPrice = modelgateway.Decimal(m.ModelPrice.String())
		default:
			continue
		}
		for _, g := range m.EnableGroups {
			if name := modelgateway.CleanLabel(g, 64); name != "" && !slices.Contains(p.Groups, name) {
				p.Groups = append(p.Groups, name)
			}
		}
		out.Models = append(out.Models, p)
	}
	return out, nil
}

// readAllRoutes reads every group name (GET /api/group/, no ratios) and the models of the enabled channels
// (GET /api/channel/models_enabled) with the administrator's PAT.
func readAllRoutes(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendRoutes, error) {
	dec, version, err := selfGet(ctx, c, t, AllGroupsPath, nil)
	if err != nil {
		return modelgateway.BackendRoutes{}, err
	}
	var names []string
	if err := bad(dec.Decode(&names)); err != nil {
		return modelgateway.BackendRoutes{}, err
	}
	out := modelgateway.BackendRoutes{ReportMeta: c.Meta(version), Groups: []modelgateway.RouteGroup{}, Models: []string{}}
	slices.Sort(names)
	for _, n := range slices.Compact(names) {
		if name := modelgateway.CleanLabel(n, 64); name != "" {
			out.Groups = append(out.Groups, modelgateway.RouteGroup{Name: name})
		}
	}
	dec, _, err = selfGet(ctx, c, t, EnabledModelsPath, nil)
	if err != nil {
		return modelgateway.BackendRoutes{}, err
	}
	var models []string
	if err := bad(dec.Decode(&models)); err != nil {
		return modelgateway.BackendRoutes{}, err
	}
	seen := map[string]bool{}
	for _, m := range models {
		name := modelgateway.CleanLabel(m, 256)
		if name == "" || seen[name] {
			continue
		}
		if len(out.Models) == modelgateway.MaxRouteModels {
			out.ModelsTruncated = true
			break
		}
		seen[name] = true
		out.Models = append(out.Models, name)
	}
	return out, nil
}

// channelTypes names the channel types of v1.0.0-rc.44 (constant/channel.go) that matter for model traffic;
// others are reported as type_<n>.
var channelTypes = map[int]string{
	1: "openai", 3: "azure", 4: "ollama", 8: "custom", 14: "anthropic", 15: "baidu", 16: "zhipu", 17: "ali", 20: "openrouter",
	23: "tencent", 24: "gemini", 25: "moonshot", 26: "zhipu_v4", 27: "perplexity", 33: "aws", 34: "cohere", 35: "minimax",
	40: "siliconflow", 41: "vertex_ai", 42: "mistral", 43: "deepseek", 45: "volcengine", 48: "xai", 57: "codex",
	58: "advanced_custom", 59: "sub2api", 60: "new_api", 62: "vllm", 63: "sglang",
}

func channelType(t int) string {
	if name, ok := channelTypes[t]; ok {
		return name
	}
	return "type_" + strconv.Itoa(t)
}

// channelPageSize 与 maxChannelPages：分页读取渠道列表，最多 modelgateway.MaxBackendAccounts 个。
const (
	channelPageSize = 100
	maxChannelPages = modelgateway.MaxBackendAccounts / channelPageSize
)

// listAccounts reads the backend's channels with the administrator's PAT (accounts.read, channel:read).
func listAccounts(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendAccounts, error) {
	out := modelgateway.BackendAccounts{Accounts: []modelgateway.BackendAccount{}}
	version := ""
	for page := 1; page <= maxChannelPages; page++ {
		dec, v, err := selfGet(ctx, c, t, ChannelsPath, url.Values{"p": {strconv.Itoa(page)}, "page_size": {strconv.Itoa(channelPageSize)}})
		if err != nil {
			return modelgateway.BackendAccounts{}, err
		}
		version = v
		var p struct {
			Total int64 `json:"total"`
			Items []struct {
				ID     int64  `json:"id"`
				Type   int    `json:"type"`
				Status int    `json:"status"`
				Name   string `json:"name"`
				Group  string `json:"group"`
			} `json:"items"`
		}
		if err := bad(dec.Decode(&p)); err != nil {
			return modelgateway.BackendAccounts{}, err
		}
		for _, ch := range p.Items {
			if ch.ID <= 0 {
				continue
			}
			acc := modelgateway.BackendAccount{
				ID: modelgateway.AccountRef(strconv.FormatInt(ch.ID, 10)), Label: modelgateway.MaskLabel(ch.Name), Provider: channelType(ch.Type),
				Status: modelgateway.AccountStatusOther,
			}
			switch ch.Status {
			case 1:
				acc.Status = modelgateway.AccountStatusActive
			case 2:
				acc.Status = modelgateway.AccountStatusDisabled
			case 3:
				acc.Status = modelgateway.AccountStatusError
			}
			for _, g := range strings.Split(ch.Group, ",") {
				if name := modelgateway.CleanLabel(g, 64); name != "" && !slices.Contains(acc.Groups, name) {
					acc.Groups = append(acc.Groups, name)
				}
			}
			out.Accounts = append(out.Accounts, acc)
		}
		if len(p.Items) == 0 || int64(page*channelPageSize) >= p.Total {
			out.ReportMeta = c.Meta(version)
			return out, nil
		}
	}
	out.ReportMeta, out.Truncated = c.Meta(version), true
	return out, nil
}

// neverReachable are paths that must never be in the allowlist (tests assert it): revealing tokens in bulk or a
// channel key, updating or batch-deleting tokens, creating access tokens, writing channels, groups or options.
// Revealing one token (POST /api/token/{id}/key) is allowed for the managed rotation only.
var neverReachable = []connector.Endpoint{
	{Method: http.MethodPost, Path: "/api/token/batch/keys"},
	{Method: http.MethodPost, Path: "/api/token/batch"},
	{Method: http.MethodPut, Path: "/api/token/"},
	{Method: http.MethodGet, Path: "/api/token/"},
	{Method: http.MethodGet, Path: "/api/token/1"},
	{Method: http.MethodPost, Path: "/api/token/x/key"},
	{Method: http.MethodPost, Path: "/api/user/access_tokens"},
	{Method: http.MethodPost, Path: "/api/channel/1/key"},
	{Method: http.MethodGet, Path: "/api/channel/1"},
	{Method: http.MethodPost, Path: ChannelsPath},
	{Method: http.MethodPut, Path: ChannelsPath},
	{Method: http.MethodPost, Path: "/api/prefill_group/"},
	{Method: http.MethodPut, Path: "/api/option/"},
	{Method: http.MethodGet, Path: "/api/option/"},
	{Method: http.MethodGet, Path: "/api/user/"},
	{Method: http.MethodGet, Path: "/api/log/export"},
}

// NeverReachable 返回永远不可达的管理端点（测试断言它们不在允许列表中）。
func NeverReachable() []connector.Endpoint { return slices.Clone(neverReachable) }
