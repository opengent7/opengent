package sub2api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api/sub2apitest"
)

// assertAllowlisted fails the test on any non-inference request the fake received outside the connector's allowlist.
func assertAllowlisted(t *testing.T, fake *sub2apitest.Server, conn *connector.Connector) {
	t.Helper()
	allowed := conn.ManagementEndpoints()
	for _, r := range fake.ManagementRequests() {
		if !slices.Contains(allowed, connector.Endpoint{Method: r.Method, Path: r.Path}) {
			t.Errorf("management request outside the allowlist: %s %s", r.Method, r.Path)
		}
	}
}

func mgmtSetup(t *testing.T, opt sub2apitest.Options) (*sub2apitest.Server, *connector.Connector, modelgateway.ManagementTarget) {
	t.Helper()
	const key = "sk-s2a-MGMT-INFERENCE"
	opt.InferenceKeys = []string{key}
	fake := sub2apitest.New(t, opt)
	base, _ := url.Parse(fake.URL)
	return fake, sub2api.New(connector.Options{}), modelgateway.ManagementTarget{
		BaseURL: base, Tier: modelgateway.TierInference, Credential: modelgateway.Credential{Value: key},
	}
}

// leakCheck fails when a result carries one of the fake's markers (group name, site name, error text) or the key.
func leakCheck(t *testing.T, key string, v ...any) {
	t.Helper()
	raw, _ := json.Marshal(v)
	all := string(raw) + fmt.Sprintf("%+v", v)
	for _, s := range []string{"SECRET_", key, "account_cost", "钱包余额"} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked: %s", s, all)
		}
	}
}

// TestReadQuota 覆盖 inference 级别的 quota.read（GET /v1/usage）三种模式：quota_limited（Key 的总额度、5h 窗口、状态与过期时间）、
// 订阅（剩余、日 / 周 / 月窗口，没有限额的窗口不给上限）与钱包余额；美元原值，版本取自公开设置（不带凭据）；分组名丢弃。
func TestReadQuota(t *testing.T) {
	ctx := context.Background()
	fake, conn, target := mgmtSetup(t, sub2apitest.Options{})
	q, err := conn.ReadQuota(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	if q.Source != modelgateway.SourceBackendReported || q.Scope != modelgateway.QuotaScopeKey || q.Unit != modelgateway.UnitUSD || q.Unlimited ||
		q.Limit != "50" || q.Used != "12.5" || q.Remaining != "37.5" || q.KeyStatus != modelgateway.KeyStatusActive || q.ExpiresAt == nil ||
		len(q.Windows) != 1 || q.Windows[0].Window != "5h" || q.Windows[0].Remaining != "3.75" || q.Windows[0].ResetAt == nil ||
		q.BackendVersion != "0.2.16" || len(q.Warnings) != 0 {
		t.Fatalf("quota_limited %+v", q)
	}
	for _, r := range fake.ManagementRequests() {
		switch r.Path {
		case sub2apitest.UsagePath:
			if r.Authorization != "Bearer "+target.Credential.Value || r.Query != "days=1" {
				t.Fatalf("usage request %+v", r)
			}
		case sub2apitest.PublicSettingsPath:
			if r.Authorization != "" || r.XAPIKey != "" {
				t.Fatalf("the public settings read carried a credential: %+v", r)
			}
		}
	}
	assertAllowlisted(t, fake, conn)
	leakCheck(t, target.Credential.Value, q)

	fake, conn, target = mgmtSetup(t, sub2apitest.Options{UsageMode: sub2apitest.UsageSubscription, Version: "0.2.17"})
	q, err = conn.ReadQuota(ctx, target)
	if err != nil || q.Scope != modelgateway.QuotaScopeSubscription || q.Unlimited || q.Remaining != "7.5" || q.ExpiresAt == nil ||
		len(q.Windows) != 3 || q.Windows[0].Window != "daily" || q.Windows[0].Limit != "10" || q.Windows[0].Used != "2.5" ||
		q.Windows[1].Limit != "" || q.Windows[2].Limit != "100" ||
		len(q.Warnings) != 1 || q.Warnings[0] != modelgateway.WarningVersionMismatch || q.BackendVersion != "0.2.17" {
		t.Fatalf("subscription %+v %v", q, err)
	}
	assertAllowlisted(t, fake, conn)
	leakCheck(t, target.Credential.Value, q)

	fake, conn, target = mgmtSetup(t, sub2apitest.Options{UsageMode: sub2apitest.UsageBalance})
	// the version read fails: the quota still returns, flagged
	fake.FailManagement(sub2apitest.PublicSettingsPath, http.StatusTooManyRequests)
	q, err = conn.ReadQuota(ctx, target)
	if err != nil || q.Scope != modelgateway.QuotaScopeBalance || q.Remaining != "88.25" || q.Unlimited || q.BackendVersion != "" ||
		len(q.Warnings) != 1 {
		t.Fatalf("balance %+v %v", q, err)
	}
	leakCheck(t, target.Credential.Value, q)
	// the inference key is rejected: management_forbidden; the backend is down: upstream_http
	for status, want := range map[int]modelgateway.ErrorClass{
		http.StatusUnauthorized: modelgateway.ErrorManagementForbidden, http.StatusBadGateway: modelgateway.ErrorUpstreamHTTP,
	} {
		fake.FailManagement(sub2apitest.UsagePath, status)
		if _, err := conn.ReadQuota(ctx, target); modelgateway.Classify(err) != want || strings.Contains(err.Error(), "SECRET_") {
			t.Errorf("status %d: %v, want %s", status, err, want)
		}
	}
	wrong := target
	wrong.Credential.Value = "sk-s2a-WRONG"
	fake.Recover()
	if _, err := conn.ReadQuota(ctx, wrong); modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden {
		t.Fatalf("wrong key: %v", err)
	}
	assertAllowlisted(t, fake, conn)
}

// TestReadUsage 覆盖 usage.read（GET /v1/usage）：days 覆盖到起始日期（上限 90），每日用量按 UTC 日期筛到范围内；今天与全部的合计、
// 按模型统计（start_date / end_date）都把标准费用与倍率后实际扣除分列（cost_basis），丢弃 account_cost、rpm / tpm。
func TestReadUsage(t *testing.T) {
	ctx := context.Background()
	fake, conn, target := mgmtSetup(t, sub2apitest.Options{})
	today := time.Now().UTC().Truncate(24 * time.Hour)
	from, to := today.AddDate(0, 0, -6), today.AddDate(0, 0, -2)
	u, err := conn.ReadUsage(ctx, target, modelgateway.UsageRange{From: from, To: to})
	if err != nil {
		t.Fatal(err)
	}
	if u.Unit != modelgateway.UnitUSD || u.From != from.Format(time.DateOnly) || u.To != to.Format(time.DateOnly) || len(u.Totals) != 2 ||
		u.Totals[0].Period != modelgateway.UsagePeriodToday || u.Totals[1].Period != modelgateway.UsagePeriodAllTime ||
		u.Totals[1].Requests != 42 || len(u.Totals[1].Costs) != 2 || u.Totals[1].Costs[0] != (modelgateway.BackendCost{Basis: "standard", Amount: "10.5"}) ||
		u.Totals[1].Costs[1] != (modelgateway.BackendCost{Basis: "actual", Amount: "5.25"}) || u.Totals[1].CacheWriteTokens != 42*5 {
		t.Fatalf("usage %+v", u)
	}
	if len(u.Daily) != 5 || u.Daily[0].Date != u.From || u.Daily[4].Date != u.To || u.Daily[0].CacheWriteTokens == 0 {
		t.Fatalf("daily %+v", u.Daily)
	}
	if len(u.Models) != 1 || u.Models[0].Model != "claude-sonnet-5" || len(u.Models[0].Costs) != 2 {
		t.Fatalf("models %+v", u.Models)
	}
	var usageQuery url.Values
	for _, r := range fake.ManagementRequests() {
		if r.Path == sub2apitest.UsagePath {
			usageQuery, _ = url.ParseQuery(r.Query)
		}
	}
	if usageQuery.Get("days") != "7" || usageQuery.Get("start_date") != u.From || usageQuery.Get("end_date") != u.To || usageQuery.Get("timezone") != "UTC" {
		t.Fatalf("query %v", usageQuery)
	}
	// a range reaching further back than 90 days asks for 90
	if _, err := conn.ReadUsage(ctx, target, modelgateway.UsageRange{From: today.AddDate(0, 0, -200), To: today}); err != nil {
		t.Fatal(err)
	}
	reqs := fake.ManagementRequests()
	q, _ := url.ParseQuery(reqs[len(reqs)-2].Query)
	if q.Get("days") != "90" {
		t.Fatalf("days %q", q.Get("days"))
	}
	assertAllowlisted(t, fake, conn)
	leakCheck(t, target.Credential.Value, u)
}

// TestReadPricing 覆盖 pricing.read（GET /v1/sub2api/billing）：分组 / 用户 / 生效倍率、高峰倍率与时段；简单模式 404 → unsupported；
// 不是 sub2api.key_billing 的回复为 upstream_http。
func TestReadPricing(t *testing.T) {
	ctx := context.Background()
	fake, conn, target := mgmtSetup(t, sub2apitest.Options{})
	p, err := conn.ReadPricing(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, m := range p.Multipliers {
		kinds[m.Kind] = m.Value
	}
	if p.BillingScope != "token" || kinds["group"] != "1.5" || kinds["user"] != "1.2" || kinds["resolved"] != "1.2" || kinds["peak"] != "2" ||
		kinds["applied_peak"] != "1" || kinds["effective"] != "1.2" || p.PeakWindow == nil || p.PeakWindow.Start != "09:00" ||
		p.PeakWindow.Timezone != "Asia/Shanghai" || p.BackendVersion != "0.2.16" {
		t.Fatalf("pricing %+v", p)
	}
	assertAllowlisted(t, fake, conn)
	leakCheck(t, target.Credential.Value, p)
	fake, conn, target = mgmtSetup(t, sub2apitest.Options{SimpleMode: true})
	if _, err := conn.ReadPricing(ctx, target); modelgateway.Classify(err) != modelgateway.ErrorUnsupported {
		t.Fatalf("simple mode: %v", err)
	}
	assertAllowlisted(t, fake, conn)
}
