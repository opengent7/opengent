package sub2api

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strconv"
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

// ManagementEndpoints 是 Sub2API 管理客户端的允许列表：本版本只有推理 Key 可读的两个端点与公开设置（版本）。
var ManagementEndpoints = []connector.Endpoint{
	{Method: http.MethodGet, Path: "/v1/usage"},
	{Method: http.MethodGet, Path: "/v1/sub2api/billing"},
	{Method: http.MethodGet, Path: "/api/v1/settings/public"},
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
