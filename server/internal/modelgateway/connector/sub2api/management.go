package sub2api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
)

// 管理通道（plan §6.1.1、§6.4）。依据 0.2.16（01842576b3d5）的源码，inference 级别只用推理 Key 读它自己的数据：
//
//   - GET /v1/usage（routes/gateway.go，handler/gateway_handler.go 的 Usage）：两种模式。quota_limited（Key 设了总额度或
//     速率限制）回 `mode, isValid, status, quota{limit,used,remaining,unit}, rate_limits[{window,limit,used,remaining,
//     window_start,reset_at}], expires_at`；unrestricted 回订阅（`planName`, `remaining`, `subscription{daily/weekly/
//     monthly_usage_usd, *_limit_usd, weekly_window_start, expires_at}`）或钱包余额（`planName`, `remaining`, `balance`）。
//     两种模式都带 `usage{today,total}`（请求数、Token、cost 标准费用、actual_cost 倍率后扣除，另有 rpm / tpm）、
//     `daily_usage`（`days` 1–90，默认 30，按 `timezone` 划分日期）与 `model_stats`（`start_date` / `end_date`，按后端时区，
//     默认近 30 天；每项另有 account_cost 账号成本）。只取额度、窗口与用量数字；planName（分组名）、account_cost、rpm / tpm
//     与其余字段丢弃。金额单位为美元。
//   - GET /v1/sub2api/billing（gateway_key_billing.go 的 KeyBillingInfo）：`object=sub2api.key_billing`、`schema_version=1`，
//     分组 / 用户 / 生效倍率与高峰时段；简单模式 404。
//   - GET /api/v1/settings/public（无需认证，按 IP 限流）：只读 `data.version` 做版本门，不带任何凭据。

// ManagementEndpoints 是 Sub2API 管理客户端的允许列表：推理 Key 可读的两个端点、公开设置（版本与对外地址），与 dedicated 级别的
// 三个管理员只读端点（账户列表、分组、用量）。
var ManagementEndpoints = []connector.Endpoint{
	{Method: http.MethodGet, Path: "/v1/usage"},
	{Method: http.MethodGet, Path: "/v1/sub2api/billing"},
	{Method: http.MethodGet, Path: "/api/v1/settings/public"},
	{Method: http.MethodGet, Path: AdminAccountsPath},
	{Method: http.MethodGet, Path: AdminGroupPath},
	{Method: http.MethodGet, Path: AdminUsagePath},
}

// maxUsageDays 是 /v1/usage 的 days 上限（handler/usage_handler.go 的 maxAPIKeyDailyUsageDays）。
const maxUsageDays = 90

// backendVersion reads the version from the public settings (no credential). A failed read is an unknown
// version (the read still returns, with the version_mismatch warning).
func backendVersion(ctx context.Context, c *connector.ManagementClient, base *url.URL) string {
	res, err := c.Do(ctx, base, connector.ManagementRequest{Method: http.MethodGet, Path: "/api/v1/settings/public"})
	if err != nil {
		return ""
	}
	var body struct {
		Data struct {
			Version string `json:"version"`
		} `json:"data"`
	}
	if json.Unmarshal(res.Body, &body) != nil {
		return ""
	}
	return body.Data.Version
}

type usageNumbers struct {
	Requests            int64       `json:"requests"`
	InputTokens         int64       `json:"input_tokens"`
	OutputTokens        int64       `json:"output_tokens"`
	CacheCreationTokens int64       `json:"cache_creation_tokens"`
	CacheWriteTokens    int64       `json:"cache_write_tokens"`
	CacheReadTokens     int64       `json:"cache_read_tokens"`
	TotalTokens         int64       `json:"total_tokens"`
	Cost                json.Number `json:"cost"`
	ActualCost          json.Number `json:"actual_cost"`
}

func (u usageNumbers) figures() modelgateway.UsageFigures {
	f := modelgateway.UsageFigures{
		Requests: u.Requests, InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, CacheReadTokens: u.CacheReadTokens,
		CacheWriteTokens: max(u.CacheCreationTokens, u.CacheWriteTokens), TotalTokens: u.TotalTokens,
	}
	if v := modelgateway.Decimal(u.Cost.String()); v != "" {
		f.Costs = append(f.Costs, modelgateway.BackendCost{Basis: modelgateway.CostBasisStandard, Amount: v})
	}
	if v := modelgateway.Decimal(u.ActualCost.String()); v != "" {
		f.Costs = append(f.Costs, modelgateway.BackendCost{Basis: modelgateway.CostBasisActual, Amount: v})
	}
	return f
}

// usageReply is the part of GET /v1/usage that OpenGent keeps.
type usageReply struct {
	Mode      string      `json:"mode"`
	Status    string      `json:"status"`
	Remaining json.Number `json:"remaining"`
	Balance   json.Number `json:"balance"`
	Quota     *struct {
		Limit     json.Number `json:"limit"`
		Used      json.Number `json:"used"`
		Remaining json.Number `json:"remaining"`
	} `json:"quota"`
	RateLimits []struct {
		Window    string      `json:"window"`
		Limit     json.Number `json:"limit"`
		Used      json.Number `json:"used"`
		Remaining json.Number `json:"remaining"`
		ResetAt   *time.Time  `json:"reset_at"`
	} `json:"rate_limits"`
	ExpiresAt    *time.Time `json:"expires_at"`
	Subscription *struct {
		DailyUsageUSD   json.Number `json:"daily_usage_usd"`
		WeeklyUsageUSD  json.Number `json:"weekly_usage_usd"`
		MonthlyUsageUSD json.Number `json:"monthly_usage_usd"`
		DailyLimitUSD   json.Number `json:"daily_limit_usd"`
		WeeklyLimitUSD  json.Number `json:"weekly_limit_usd"`
		MonthlyLimitUSD json.Number `json:"monthly_limit_usd"`
		ExpiresAt       *time.Time  `json:"expires_at"`
	} `json:"subscription"`
	Usage *struct {
		Today *usageNumbers `json:"today"`
		Total *usageNumbers `json:"total"`
	} `json:"usage"`
	DailyUsage []struct {
		Date string `json:"date"`
		usageNumbers
	} `json:"daily_usage"`
	ModelStats []struct {
		Model string `json:"model"`
		usageNumbers
	} `json:"model_stats"`
}

func getUsage(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, q url.Values) (usageReply, string, error) {
	res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{
		Method: http.MethodGet, Path: "/v1/usage", Query: q, Header: connector.BearerHeader(t.Credential),
	})
	if err != nil {
		return usageReply{}, "", err
	}
	var out usageReply
	dec := json.NewDecoder(bytes.NewReader(res.Body))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil || out.Mode == "" {
		return usageReply{}, "", modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}
	return out, backendVersion(ctx, c, t.BaseURL), nil
}

// readQuota reads the inference key's quota, rate windows, subscription limits or wallet balance (GET /v1/usage).
func readQuota(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendQuota, error) {
	// days=1: the reply always carries daily usage; the quota read needs none of it
	u, version, err := getUsage(ctx, c, t, url.Values{"days": {"1"}})
	if err != nil {
		return modelgateway.BackendQuota{}, err
	}
	q := modelgateway.BackendQuota{ReportMeta: c.Meta(version), Unit: modelgateway.UnitUSD}
	switch {
	case u.Mode == "quota_limited":
		q.Scope, q.KeyStatus, q.ExpiresAt = modelgateway.QuotaScopeKey, keyStatus(u.Status), utc(u.ExpiresAt)
		if u.Quota != nil {
			q.Limit, q.Used, q.Remaining = modelgateway.Decimal(u.Quota.Limit.String()), modelgateway.Decimal(u.Quota.Used.String()),
				modelgateway.Decimal(u.Quota.Remaining.String())
		} else {
			q.Unlimited = true // only rate windows, no total quota
		}
		for _, w := range u.RateLimits {
			name := modelgateway.CleanLabel(w.Window, 16)
			if name == "" {
				continue
			}
			q.Windows = append(q.Windows, modelgateway.QuotaWindow{
				Window: name, Limit: modelgateway.Decimal(w.Limit.String()), Used: modelgateway.Decimal(w.Used.String()),
				Remaining: modelgateway.Decimal(w.Remaining.String()), ResetAt: utc(w.ResetAt),
			})
		}
	case u.Balance != "":
		q.Scope, q.Unlimited, q.Remaining = modelgateway.QuotaScopeBalance, false, modelgateway.Decimal(u.Balance.String())
	default:
		q.Scope = modelgateway.QuotaScopeSubscription
		// -1: no daily / weekly / monthly limit is configured (calculateSubscriptionRemaining)
		if r := modelgateway.Decimal(u.Remaining.String()); r == "-1" || r == "" {
			q.Unlimited = true
		} else {
			q.Remaining = r
		}
		if s := u.Subscription; s != nil {
			q.ExpiresAt = utc(s.ExpiresAt)
			for _, w := range []struct {
				name        string
				used, limit json.Number
			}{{"daily", s.DailyUsageUSD, s.DailyLimitUSD}, {"weekly", s.WeeklyUsageUSD, s.WeeklyLimitUSD}, {"monthly", s.MonthlyUsageUSD, s.MonthlyLimitUSD}} {
				q.Windows = append(q.Windows, modelgateway.QuotaWindow{
					Window: w.name, Used: modelgateway.Decimal(w.used.String()), Limit: modelgateway.Decimal(w.limit.String()),
				})
			}
		}
	}
	return q, nil
}

// readUsage reads the inference key's usage: today / all-time totals, daily usage over the range (dates in UTC)
// and per-model statistics over the range (dates in the backend's time zone) (GET /v1/usage).
func readUsage(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, r modelgateway.UsageRange) (modelgateway.BackendUsage, error) {
	from, to := r.From.UTC().Format(time.DateOnly), r.To.UTC().Format(time.DateOnly)
	// daily usage always ends today: ask for enough days to reach back to from, then keep [from, to]
	today := c.Now().Truncate(24 * time.Hour)
	days := int(math.Ceil(today.Sub(r.From.UTC().Truncate(24*time.Hour)).Hours()/24)) + 1
	days = min(max(days, 1), maxUsageDays)
	u, version, err := getUsage(ctx, c, t, url.Values{
		"days": {strconv.Itoa(days)}, "timezone": {"UTC"}, "start_date": {from}, "end_date": {to},
	})
	if err != nil {
		return modelgateway.BackendUsage{}, err
	}
	out := modelgateway.BackendUsage{
		ReportMeta: c.Meta(version), Unit: modelgateway.UnitUSD, From: from, To: to,
		Totals: []modelgateway.UsageTotal{}, Daily: []modelgateway.UsageDay{}, Models: []modelgateway.UsageModel{},
	}
	if u.Usage != nil {
		if u.Usage.Today != nil {
			out.Totals = append(out.Totals, modelgateway.UsageTotal{Period: modelgateway.UsagePeriodToday, UsageFigures: u.Usage.Today.figures()})
		}
		if u.Usage.Total != nil {
			out.Totals = append(out.Totals, modelgateway.UsageTotal{Period: modelgateway.UsagePeriodAllTime, UsageFigures: u.Usage.Total.figures()})
		}
	}
	for _, d := range u.DailyUsage {
		if _, err := time.Parse(time.DateOnly, d.Date); err != nil || d.Date < from || d.Date > to {
			continue
		}
		out.Daily = append(out.Daily, modelgateway.UsageDay{Date: d.Date, UsageFigures: d.figures()})
	}
	for _, m := range u.ModelStats {
		if name := modelgateway.CleanLabel(m.Model, 256); name != "" {
			out.Models = append(out.Models, modelgateway.UsageModel{Model: name, UsageFigures: m.figures()})
		}
	}
	return out, nil
}

// readPricing reads the inference key's billing multipliers (GET /v1/sub2api/billing).
func readPricing(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendPricing, error) {
	res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{
		Method: http.MethodGet, Path: "/v1/sub2api/billing", Header: connector.BearerHeader(t.Credential),
	})
	if err != nil {
		return modelgateway.BackendPricing{}, err
	}
	var b struct {
		Object                  string       `json:"object"`
		SchemaVersion           int          `json:"schema_version"`
		BillingScope            string       `json:"billing_scope"`
		GroupRateMultiplier     json.Number  `json:"group_rate_multiplier"`
		UserRateMultiplier      *json.Number `json:"user_rate_multiplier"`
		ResolvedRateMultiplier  json.Number  `json:"resolved_rate_multiplier"`
		PeakRateEnabled         bool         `json:"peak_rate_enabled"`
		PeakStart               string       `json:"peak_start"`
		PeakEnd                 string       `json:"peak_end"`
		PeakRateMultiplier      *json.Number `json:"peak_rate_multiplier"`
		AppliedPeakMultiplier   *json.Number `json:"applied_peak_multiplier"`
		EffectiveRateMultiplier json.Number  `json:"effective_rate_multiplier"`
		Timezone                string       `json:"timezone"`
	}
	dec := json.NewDecoder(bytes.NewReader(res.Body))
	dec.UseNumber()
	if err := dec.Decode(&b); err != nil || b.Object != "sub2api.key_billing" || b.SchemaVersion != 1 {
		return modelgateway.BackendPricing{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}
	p := modelgateway.BackendPricing{
		ReportMeta:   c.Meta(backendVersion(ctx, c, t.BaseURL)),
		BillingScope: modelgateway.CleanLabel(b.BillingScope, 32), Multipliers: []modelgateway.RateMultiplier{},
	}
	add := func(kind string, n *json.Number) {
		if n == nil {
			return
		}
		if v := modelgateway.Decimal(n.String()); v != "" {
			p.Multipliers = append(p.Multipliers, modelgateway.RateMultiplier{Kind: kind, Value: v})
		}
	}
	add(modelgateway.MultiplierGroup, &b.GroupRateMultiplier)
	add(modelgateway.MultiplierUser, b.UserRateMultiplier)
	add(modelgateway.MultiplierResolved, &b.ResolvedRateMultiplier)
	if b.PeakRateEnabled {
		add(modelgateway.MultiplierPeak, b.PeakRateMultiplier)
		add(modelgateway.MultiplierAppliedPeak, b.AppliedPeakMultiplier)
		if start, end := modelgateway.CleanLabel(b.PeakStart, 8), modelgateway.CleanLabel(b.PeakEnd, 8); start != "" && end != "" {
			p.PeakWindow = &modelgateway.PeakWindow{Start: start, End: end, Timezone: modelgateway.CleanLabel(b.Timezone, 64)}
		}
	}
	add(modelgateway.MultiplierEffective, &b.EffectiveRateMultiplier)
	return p, nil
}

func keyStatus(s string) string {
	switch s {
	case "active":
		return modelgateway.KeyStatusActive
	case "disabled":
		return modelgateway.KeyStatusDisabled
	case "expired":
		return modelgateway.KeyStatusExpired
	case "quota_exhausted":
		return modelgateway.KeyStatusExhausted
	case "":
		return ""
	}
	return modelgateway.KeyStatusOther
}

func utc(t *time.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	v := t.UTC()
	return &v
}

// dedicated 级别（PR E.5）：Admin API Key（`x-api-key`，server/middleware/admin_auth.go 的 validateAdminAPIKey；不匹配或没有配置时
// 401 `INVALID_ADMIN_KEY`）是整个后端的凭据，只在连接满足专属后端的隔离条件时由 Host 交给这些读取。所有 /api/v1/admin/* 经
// AdminComplianceGuard：管理员未接受合规承诺时 423 `ADMIN_COMPLIANCE_ACK_REQUIRED`（backend_precondition）。回复包在
// `{"code":0,"message":"success","data":…}` 中，分页数据为 `{items, total, page, page_size, pages}`。连接的 external_scope_ref 是该
// 连接的推理 Key 所属分组的 ID：
//
//   - 级别探测：GET /api/v1/admin/groups/{id}（分组存在即确认凭据与范围；404 为分组不存在，身份为空），另读公开设置的 api_base_url
//     作为后端身份。
//   - accounts.read：GET /api/v1/admin/accounts?group=<分组>&lite=true（分页，page_size 最多 1000），只保留摘要后的 ID、脱敏名称、
//     平台、类型、状态、可调度、限流 / 过载 / 临时不可调度的结束时间与过期时间；notes、credentials、credentials_status、extra、
//     error_message、temp_unschedulable_reason、proxy、parent_email、custom_base_url 与额度设置丢弃。
//   - routes.read：GET /api/v1/admin/groups/{id}——分组名、平台、状态、倍率与模型白名单（启用时）；描述、i18n、利润控制、model_pricing、
//     模型路由与图片 / 视频价格丢弃。
//   - usage.reconcile：GET /api/v1/admin/usage?group_id=<分组>（按时间倒序最近 100 条，start_date / end_date 按 timezone=UTC、
//     request_id 筛选）。方案写的是按 api_key_id 筛选，但连接只有推理 Key 本身、不知道它在 Sub2API 中的 ID（/v1/usage 不返回），
//     找 ID 需要列出分组的 Key（回复带 Key 原文），所以按连接的分组筛选——专属后端上分组只服务本租户。usage 的 request_id 是
//     `client:<X-Client-Request-ID>`（gateway_usage_billing.go 的 resolveUsageBillingRequestID），返回时去掉前缀，与
//     llm_attempts.backend_trace_id 相同；筛选时加上前缀。保留请求 ID、时间、模型、分组、Key ID、输入 / 输出 / 缓存 Token、
//     total_cost（standard）与 actual_cost（actual）、服务该请求的账户（摘要）、耗时与是否流式；user_id、ip_address、user_agent、
//     session_id、上游请求 ID、各分项费用与账户名丢弃。
//   - 永远不可达：prompt-audit、settings（含 admin-api-key）、users（含余额）、ops、accounts 的写操作与凭据。

// dedicated 级别的端点。
const (
	// AdminAccountsPath 是按连接分组读取账户摘要的管理员端点。
	AdminAccountsPath = "/api/v1/admin/accounts"
	// AdminGroupPath 是读取连接分组配置的管理员路径模板。
	AdminGroupPath = "/api/v1/admin/groups/" + connector.IDSegment
	// AdminUsagePath 是按连接分组读取用量及对账记录的管理员端点。
	AdminUsagePath = "/api/v1/admin/usage"
)

// adminPageSize 是管理员分页读取的页大小（Sub2API 的 ParsePagination 最多 1000）。
const adminPageSize = 100

func adminHeader(cred modelgateway.Credential) http.Header {
	h := http.Header{}
	if cred.Value != "" {
		h.Set("x-api-key", cred.Value)
	}
	return h
}

// groupID is the connection's Sub2API group (external_scope_ref): a positive decimal ID.
func groupID(t modelgateway.ManagementTarget) (string, bool) {
	ref := strings.TrimSpace(t.ScopeRef)
	n, err := strconv.ParseInt(ref, 10, 64)
	return strconv.FormatInt(n, 10), err == nil && n > 0 && ref == strconv.FormatInt(n, 10)
}

// adminGet makes one admin read and returns the reply's data.
func adminGet(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, path string, q url.Values) (json.RawMessage, int, error) {
	res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{Method: http.MethodGet, Path: path, Query: q, Header: adminHeader(t.Credential)})
	if err != nil {
		return nil, res.Status, err
	}
	var env struct {
		Code *int            `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(res.Body, &env) != nil || env.Code == nil || *env.Code != 0 || len(env.Data) == 0 {
		return nil, res.Status, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}
	return env.Data, res.Status, nil
}

type adminGroup struct {
	ID             int64        `json:"id"`
	Name           string       `json:"name"`
	Platform       string       `json:"platform"`
	Status         string       `json:"status"`
	RateMultiplier *json.Number `json:"rate_multiplier"`
	ModelAllowlist *struct {
		Enabled bool     `json:"enabled"`
		Models  []string `json:"models"`
	} `json:"model_allowlist"`
}

func readGroup(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (adminGroup, error) {
	id, ok := groupID(t)
	if !ok {
		return adminGroup{}, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	data, _, err := adminGet(ctx, c, t, "/api/v1/admin/groups/"+id, nil)
	if err != nil {
		return adminGroup{}, err
	}
	var g adminGroup
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if dec.Decode(&g) != nil || strconv.FormatInt(g.ID, 10) != id {
		return adminGroup{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, 0, nil)
	}
	return g, nil
}

// publicAddress reads the backend's own public address (api_base_url in the public settings, no credential).
func publicAddress(ctx context.Context, c *connector.ManagementClient, base *url.URL) string {
	res, err := c.Do(ctx, base, connector.ManagementRequest{Method: http.MethodGet, Path: "/api/v1/settings/public"})
	if err != nil {
		return ""
	}
	var body struct {
		Data struct {
			APIBaseURL string `json:"api_base_url"`
		} `json:"data"`
	}
	if json.Unmarshal(res.Body, &body) != nil {
		return ""
	}
	return modelgateway.CleanLabel(body.Data.APIBaseURL, 256)
}

// probeScope confirms the Admin API Key and the connection's group (GET /api/v1/admin/groups/{id}): the key is
// the backend's global credential; a missing group answers an empty identity (the control plane records a
// mismatch), not an error.
func probeScope(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.ScopeIdentity, error) {
	if t.Tier != modelgateway.TierDedicated {
		return modelgateway.ScopeIdentity{}, modelgateway.ErrUnsupported
	}
	id := modelgateway.ScopeIdentity{Privileged: true}
	g, err := readGroup(ctx, c, t)
	var me *modelgateway.Error
	switch {
	case errors.As(err, &me) && me.StatusCode == http.StatusNotFound:
	case err != nil:
		return modelgateway.ScopeIdentity{}, err
	default:
		id.ID = strconv.FormatInt(g.ID, 10)
	}
	id.BackendAddress = publicAddress(ctx, c, t.BaseURL)
	return id, nil
}

// readRoutes reads the connection's group as the admin sees it (routes.read): name, platform, status, the
// group multiplier and the model allowlist when enabled.
func readRoutes(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendRoutes, error) {
	g, err := readGroup(ctx, c, t)
	if err != nil {
		return modelgateway.BackendRoutes{}, err
	}
	rg := modelgateway.RouteGroup{
		Name: modelgateway.CleanLabel(g.Name, 64), Platform: modelgateway.CleanLabel(g.Platform, 32), Status: modelgateway.CleanLabel(g.Status, 32),
	}
	if rg.Name == "" {
		rg.Name = strconv.FormatInt(g.ID, 10)
	}
	if g.RateMultiplier != nil {
		rg.Ratio = modelgateway.Decimal(g.RateMultiplier.String())
	}
	out := modelgateway.BackendRoutes{
		ReportMeta: c.Meta(backendVersion(ctx, c, t.BaseURL)), Groups: []modelgateway.RouteGroup{rg}, Models: []string{},
	}
	if g.ModelAllowlist != nil && g.ModelAllowlist.Enabled {
		seen := map[string]bool{}
		for _, m := range g.ModelAllowlist.Models {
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
	}
	return out, nil
}

type adminAccount struct {
	ID                     int64      `json:"id"`
	Name                   string     `json:"name"`
	Platform               string     `json:"platform"`
	Type                   string     `json:"type"`
	Status                 string     `json:"status"`
	Schedulable            *bool      `json:"schedulable"`
	RateLimitResetAt       *time.Time `json:"rate_limit_reset_at"`
	OverloadUntil          *time.Time `json:"overload_until"`
	TempUnschedulableUntil *time.Time `json:"temp_unschedulable_until"`
	ExpiresAt              *int64     `json:"expires_at"`
}

func accountStatus(a adminAccount, now time.Time) string {
	switch a.Status {
	case "disabled":
		return modelgateway.AccountStatusDisabled
	case "error":
		return modelgateway.AccountStatusError
	case "active":
	default:
		return modelgateway.AccountStatusOther
	}
	switch {
	case a.RateLimitResetAt != nil && a.RateLimitResetAt.After(now):
		return modelgateway.AccountStatusRateLimited
	case (a.OverloadUntil != nil && a.OverloadUntil.After(now)) || (a.TempUnschedulableUntil != nil && a.TempUnschedulableUntil.After(now)):
		return modelgateway.AccountStatusUnavailable
	}
	return modelgateway.AccountStatusActive
}

// listAccounts reads the accounts of the connection's group (accounts.read), page by page up to
// MaxBackendAccounts.
func listAccounts(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendAccounts, error) {
	id, ok := groupID(t)
	if !ok {
		return modelgateway.BackendAccounts{}, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	out := modelgateway.BackendAccounts{Accounts: []modelgateway.BackendAccount{}}
	now := c.Now()
	for page := 1; ; page++ {
		data, _, err := adminGet(ctx, c, t, AdminAccountsPath, url.Values{
			"group": {id}, "lite": {"true"}, "page": {strconv.Itoa(page)}, "page_size": {strconv.Itoa(adminPageSize)},
			"sort_by": {"name"}, "sort_order": {"asc"},
		})
		if err != nil {
			return modelgateway.BackendAccounts{}, err
		}
		var p struct {
			Items []adminAccount `json:"items"`
			Total int64          `json:"total"`
		}
		if json.Unmarshal(data, &p) != nil {
			return modelgateway.BackendAccounts{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, 0, nil)
		}
		for _, a := range p.Items {
			if len(out.Accounts) == modelgateway.MaxBackendAccounts {
				out.Truncated = true
				break
			}
			ref := modelgateway.AccountRef(strconv.FormatInt(a.ID, 10))
			if a.ID <= 0 {
				continue
			}
			acc := modelgateway.BackendAccount{
				ID: ref, Label: modelgateway.MaskLabel(a.Name), Provider: modelgateway.CleanLabel(a.Platform, 32),
				Type: modelgateway.CleanLabel(a.Type, 32), Status: accountStatus(a, now), Schedulable: a.Schedulable,
				RateLimitResetAt: utc(a.RateLimitResetAt), OverloadUntil: utc(a.OverloadUntil), NextRetryAfter: utc(a.TempUnschedulableUntil),
			}
			if a.ExpiresAt != nil && *a.ExpiresAt > 0 {
				at := time.Unix(*a.ExpiresAt, 0).UTC()
				acc.ExpiresAt = &at
			}
			out.Accounts = append(out.Accounts, acc)
		}
		if out.Truncated || len(p.Items) == 0 || int64(page*adminPageSize) >= p.Total {
			break
		}
	}
	out.ReportMeta = c.Meta(backendVersion(ctx, c, t.BaseURL))
	return out, nil
}

// clientRequestPrefix is the prefix Sub2API puts before the client request ID in its usage records.
const clientRequestPrefix = "client:"

// readRequests reads the latest usage records of the connection's group over the range (usage.reconcile).
func readRequests(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, r modelgateway.UsageRange) (modelgateway.BackendRequests, error) {
	id, ok := groupID(t)
	if !ok {
		return modelgateway.BackendRequests{}, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	q := url.Values{
		"group_id": {id}, "page": {"1"}, "page_size": {strconv.Itoa(modelgateway.MaxUsageRequests)}, "sort_by": {"created_at"},
		"sort_order": {"desc"}, "timezone": {"UTC"}, "start_date": {r.From.UTC().Format(time.DateOnly)},
		"end_date": {r.To.UTC().Format(time.DateOnly)},
	}
	if r.RequestID != "" {
		rid := r.RequestID
		if !strings.Contains(rid, ":") {
			rid = clientRequestPrefix + rid
		}
		q.Set("request_id", rid)
	}
	data, _, err := adminGet(ctx, c, t, AdminUsagePath, q)
	if err != nil {
		return modelgateway.BackendRequests{}, err
	}
	var p usagePage
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if dec.Decode(&p) != nil {
		return modelgateway.BackendRequests{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, 0, nil)
	}
	out := modelgateway.BackendRequests{
		ReportMeta: c.Meta(backendVersion(ctx, c, t.BaseURL)), Unit: modelgateway.UnitUSD, Requests: []modelgateway.UsageRequest{},
	}
	for _, it := range p.Items {
		if len(out.Requests) == modelgateway.MaxUsageRequests {
			break
		}
		if req, ok := it.request(); ok {
			out.Requests = append(out.Requests, req)
		}
	}
	out.Truncated = p.Total > int64(len(out.Requests))
	return out, nil
}

// usagePage is the part of a GET /api/v1/admin/usage page OpenGent keeps.
type usagePage struct {
	Total int64        `json:"total"`
	Items []usageEntry `json:"items"`
}

// usageEntry is the allowlisted part of an admin usage record: user_id, ip_address, user_agent, session_id, the
// upstream request ID, the itemized costs and the account object are never decoded.
type usageEntry struct {
	RequestID           string      `json:"request_id"`
	CreatedAt           time.Time   `json:"created_at"`
	Model               string      `json:"model"`
	GroupID             *int64      `json:"group_id"`
	APIKeyID            int64       `json:"api_key_id"`
	AccountID           int64       `json:"account_id"`
	InputTokens         int64       `json:"input_tokens"`
	OutputTokens        int64       `json:"output_tokens"`
	CacheCreationTokens int64       `json:"cache_creation_tokens"`
	CacheReadTokens     int64       `json:"cache_read_tokens"`
	TotalCost           json.Number `json:"total_cost"`
	ActualCost          json.Number `json:"actual_cost"`
	Stream              bool        `json:"stream"`
	DurationMS          *int64      `json:"duration_ms"`
}

// request projects a usage record (the request ID without the client: prefix); one without a usable request
// ID or time is skipped.
func (it usageEntry) request() (modelgateway.UsageRequest, bool) {
	rid := modelgateway.CleanTraceID(strings.TrimPrefix(it.RequestID, clientRequestPrefix))
	if rid == "" || it.CreatedAt.IsZero() {
		return modelgateway.UsageRequest{}, false
	}
	req := modelgateway.UsageRequest{
		RequestID: rid, CreatedAt: it.CreatedAt.UTC(), Model: modelgateway.CleanLabel(it.Model, 256),
		TokenID: max(it.APIKeyID, 0), PromptTokens: max(it.InputTokens, 0), CompletionTokens: max(it.OutputTokens, 0),
		CacheReadTokens: max(it.CacheReadTokens, 0), CacheWriteTokens: max(it.CacheCreationTokens, 0), Stream: it.Stream,
	}
	if it.GroupID != nil {
		req.Group = strconv.FormatInt(*it.GroupID, 10)
	}
	if it.AccountID > 0 {
		req.AccountID = modelgateway.AccountRef(strconv.FormatInt(it.AccountID, 10))
	}
	if it.DurationMS != nil && *it.DurationMS > 0 {
		req.DurationMS = *it.DurationMS
		req.UseTimeSeconds = *it.DurationMS / 1000
	}
	if v := modelgateway.Decimal(it.TotalCost.String()); v != "" {
		req.Costs = append(req.Costs, modelgateway.BackendCost{Basis: modelgateway.CostBasisStandard, Amount: v})
	}
	if v := modelgateway.Decimal(it.ActualCost.String()); v != "" {
		req.Costs = append(req.Costs, modelgateway.BackendCost{Basis: modelgateway.CostBasisActual, Amount: v})
	}
	return req, true
}

// reconcilePageSize 是对账读取管理员用量的页大小（Sub2API 的 ParsePagination 最多 1000）。
const reconcilePageSize = 200

// readReconciliation reads every usage record of the connection's group in [Since, Until) for the
// reconciliation report (usage.reconcile, PR E.6): GET /api/v1/admin/usage?group_id=…, UTC dates covering the
// range (the records outside it are dropped), newest first, page by page up to MaxReconcileRequests records,
// de-duplicated by request ID.
func readReconciliation(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, r modelgateway.ReconcileRange) (modelgateway.BackendRequests, error) {
	id, ok := groupID(t)
	if !ok {
		return modelgateway.BackendRequests{}, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	since, until := r.Since.UTC(), r.Until.UTC()
	out := modelgateway.BackendRequests{Unit: modelgateway.UnitUSD, Requests: []modelgateway.UsageRequest{}}
	seen := map[string]bool{}
	for page := 1; page <= modelgateway.MaxReconcileRequests/reconcilePageSize; page++ {
		data, _, err := adminGet(ctx, c, t, AdminUsagePath, url.Values{
			"group_id": {id}, "page": {strconv.Itoa(page)}, "page_size": {strconv.Itoa(reconcilePageSize)}, "sort_by": {"created_at"},
			"sort_order": {"desc"}, "timezone": {"UTC"}, "start_date": {since.Format(time.DateOnly)},
			"end_date": {until.Add(-time.Nanosecond).Format(time.DateOnly)},
		})
		if err != nil {
			return modelgateway.BackendRequests{}, err
		}
		var p usagePage
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		if dec.Decode(&p) != nil {
			return modelgateway.BackendRequests{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, 0, nil)
		}
		for _, it := range p.Items {
			req, ok := it.request()
			if !ok || seen[req.RequestID] || req.CreatedAt.Before(since) || !req.CreatedAt.Before(until) {
				continue
			}
			seen[req.RequestID] = true
			out.Requests = append(out.Requests, req)
		}
		if len(p.Items) < reconcilePageSize || int64(page*reconcilePageSize) >= p.Total {
			out.ReportMeta = c.Meta(backendVersion(ctx, c, t.BaseURL))
			return out, nil
		}
	}
	out.ReportMeta, out.Truncated = c.Meta(backendVersion(ctx, c, t.BaseURL)), true
	return out, nil
}

// neverReachable are admin paths that must never be in the allowlist (tests assert it).
var neverReachable = []connector.Endpoint{
	{Method: http.MethodGet, Path: "/api/v1/admin/settings"},
	{Method: http.MethodGet, Path: "/api/v1/admin/settings/admin-api-key"},
	{Method: http.MethodPost, Path: "/api/v1/admin/settings/admin-api-key/regenerate"},
	{Method: http.MethodGet, Path: "/api/v1/admin/prompt-audit/records"},
	{Method: http.MethodGet, Path: "/api/v1/admin/users"},
	{Method: http.MethodPost, Path: "/api/v1/admin/users/1/balance"},
	{Method: http.MethodGet, Path: "/api/v1/admin/accounts/1"},
	{Method: http.MethodPut, Path: "/api/v1/admin/accounts/1"},
	{Method: http.MethodGet, Path: "/api/v1/admin/groups/1/api-keys"},
	{Method: http.MethodPut, Path: "/api/v1/admin/groups/1"},
	{Method: http.MethodGet, Path: "/api/v1/admin/ops/system-logs"},
	{Method: http.MethodGet, Path: "/api/v1/admin/groups/x"},
}

// NeverReachable 返回永远不可达的管理端点（测试断言它们不在允许列表中）。
func NeverReachable() []connector.Endpoint { return slices.Clone(neverReachable) }
