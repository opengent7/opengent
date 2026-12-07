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

var ManagementEndpoints = []connector.Endpoint{
	{Method: http.MethodGet, Path: "/v1/usage"},
	{Method: http.MethodGet, Path: "/v1/sub2api/billing"},
	{Method: http.MethodGet, Path: "/api/v1/settings/public"},
	{Method: http.MethodGet, Path: AdminAccountsPath},
	{Method: http.MethodGet, Path: AdminGroupPath},
	{Method: http.MethodGet, Path: AdminUsagePath},
}

// Sub2API /v1/usage days 上限。
const maxUsageDays = 90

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

// 仅解码白名单字段（USD），丢弃 planName、account_cost、rpm/tpm。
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
		// Sub2API 返回 -1 表示未配置周期限额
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

// Sub2API /v1/usage 的按日统计为 UTC 日期，按模型统计为后端本地时区。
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

// Sub2API 简单模式下 /v1/sub2api/billing 返回 404。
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

const (
	AdminAccountsPath = "/api/v1/admin/accounts"
	AdminGroupPath    = "/api/v1/admin/groups/" + connector.IDSegment
	AdminUsagePath    = "/api/v1/admin/usage"
)

const adminPageSize = 100

func adminHeader(cred modelgateway.Credential) http.Header {
	h := http.Header{}
	if cred.Value != "" {
		h.Set("x-api-key", cred.Value)
	}
	return h
}

func groupID(t modelgateway.ManagementTarget) (string, bool) {
	ref := strings.TrimSpace(t.ScopeRef)
	n, err := strconv.ParseInt(ref, 10, 64)
	return strconv.FormatInt(n, 10), err == nil && n > 0 && ref == strconv.FormatInt(n, 10)
}

// Sub2API 管理员未确认合规承诺时返回 423（backend_precondition）。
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

// 分组不存在时返回空身份（由控制面记 mismatch）而非报错。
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

func listAccounts(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendAccounts, error) {
	id, ok := groupID(t)
	if !ok {
		return modelgateway.BackendAccounts{}, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	out := modelgateway.BackendAccounts{Accounts: []modelgateway.BackendAccount{}}
	now := c.Now()
	const maxAccountPages = 100
	for page := 1; ; page++ {
		if page > maxAccountPages {
			out.Truncated = true
			break
		}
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

const clientRequestPrefix = "client:"

// 按 group_id 查询而非列举分组 Key（/v1/usage 不返 api_key_id，列举 Key 会暴露明文）。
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

type usagePage struct {
	Total int64        `json:"total"`
	Items []usageEntry `json:"items"`
}

// 仅解码白名单字段，丢弃 user_id、ip、ua、session_id、上游请求 ID 与账号对象。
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

const reconcilePageSize = 200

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

// 严禁进入白名单的管理路径，由测试断言。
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

func NeverReachable() []connector.Endpoint { return slices.Clone(neverReachable) }
