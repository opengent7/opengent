package newapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
)

func assertAllowlisted(t *testing.T, fake *newapitest.Server, conn *connector.Connector) {
	t.Helper()
	for _, r := range fake.ManagementRequests() {
		if !conn.AllowedEndpoint(r.Method, r.Path) {
			t.Errorf("management request outside the allowlist: %s %s", r.Method, r.Path)
		}
	}
}

func TestReadQuota(t *testing.T) {
	const token, disabled, suffixed = "sk-napiQUOTA", "sk-napiDISABLED", "sk-napiQUOTA-7" //nolint:gosec // G101: fake test tokens
	var logs bytes.Buffer
	fake := newapitest.New(t, newapitest.Options{
		Tokens: []string{token, disabled}, DisabledTokens: []string{disabled},
		TokenUsage: map[string]newapitest.TokenUsage{"napiQUOTA": {Remain: 4500, Used: 500, ExpiresAt: 1798761600}},
	})
	conn := newapi.New(connector.Options{Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	base, _ := url.Parse(fake.URL)
	target := func(key string) modelgateway.ManagementTarget {
		return modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierInference, Credential: modelgateway.Credential{Value: key}}
	}
	ctx := context.Background()
	q, err := conn.ReadQuota(ctx, target(token))
	if err != nil {
		t.Fatal(err)
	}
	if q.Source != modelgateway.SourceBackendReported || q.Scope != modelgateway.QuotaScopeToken || q.Unit != modelgateway.UnitQuotaPoints ||
		q.Unlimited || q.Limit != "5000" || q.Used != "500" || q.Remaining != "4500" || q.ExpiresAt == nil ||
		!q.ExpiresAt.Equal(time.Unix(1798761600, 0)) || q.BackendVersion != "v1.0.0-rc.44" || len(q.Warnings) != 0 || q.ObservedAt.IsZero() {
		t.Fatalf("quota %+v", q)
	}
	reqs := fake.ManagementRequests()
	if len(reqs) != 1 || reqs[0].Authorization != "Bearer "+token || reqs[0].NewAPIUser != "" {
		t.Fatalf("requests %+v", reqs)
	}
	fake2 := newapitest.New(t, newapitest.Options{Tokens: []string{token}, Version: "v1.0.1"})
	base2, _ := url.Parse(fake2.URL)
	q2, err := conn.ReadQuota(ctx, modelgateway.ManagementTarget{BaseURL: base2, Tier: modelgateway.TierInference, Credential: modelgateway.Credential{Value: token}})
	if err != nil || !q2.Unlimited || q2.Limit != "" || q2.Remaining != "" || q2.Used != "0" || q2.ExpiresAt != nil ||
		len(q2.Warnings) != 1 || q2.Warnings[0] != modelgateway.WarningVersionMismatch || q2.BackendVersion != "v1.0.1" {
		t.Fatalf("unlimited %+v %v", q2, err)
	}
	for key, want := range map[string]modelgateway.ErrorClass{
		disabled: modelgateway.ErrorManagementForbidden, "sk-napiUNKNOWN": modelgateway.ErrorManagementForbidden,
		suffixed: modelgateway.ErrorUpstreamHTTP,
	} {
		if _, err := conn.ReadQuota(ctx, target(key)); modelgateway.Classify(err) != want {
			t.Errorf("%s: %v, want %s", key, err, want)
		}
	}
	for status, want := range map[int]modelgateway.ErrorClass{
		http.StatusTooManyRequests: modelgateway.ErrorRateLimited, http.StatusInternalServerError: modelgateway.ErrorUpstreamHTTP,
		http.StatusNotFound: modelgateway.ErrorUnsupported,
	} {
		fake.FailManagement(newapitest.TokenUsagePath, status)
		if _, err := conn.ReadQuota(ctx, target(token)); modelgateway.Classify(err) != want {
			t.Errorf("status %d: %v, want %s", status, err, want)
		}
	}
	fake.Recover()
	if _, err := conn.ReadUsage(ctx, target(token), modelgateway.UsageRange{}); !errors.Is(err, modelgateway.ErrUnsupported) {
		t.Fatalf("usage: %v", err)
	}
	if _, err := conn.ReadPricing(ctx, target(token)); !errors.Is(err, modelgateway.ErrUnsupported) {
		t.Fatalf("pricing: %v", err)
	}
	n := len(fake.ManagementRequests())
	if _, err := conn.ReadQuota(ctx, modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierDedicated, Credential: modelgateway.Credential{Value: token}}); !errors.Is(err, modelgateway.ErrUnsupported) {
		t.Fatalf("dedicated target: %v", err)
	}
	if len(fake.ManagementRequests()) != n {
		t.Fatal("a refused target reached the backend")
	}
	assertAllowlisted(t, fake, conn)

	raw, _ := json.Marshal(q)
	all := string(raw) + logs.String() + fmt.Sprintf("%v %+v", q, q)
	for _, s := range []string{"SECRET_", token, "napiQUOTA"} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked: %s", s, all)
		}
	}
}

func selfFake(t *testing.T) *newapitest.Server {
	t.Helper()
	personal := []string{"profile:read", "api_key:read", "usage:read", "wallet:read"}
	return newapitest.New(t, newapitest.Options{
		Users: map[int]newapitest.User{
			42: {Username: "og-acme", DisplayName: "SECRET_DISPLAY_NAME", Email: "SECRET_EMAIL@example.com", AffCode: "SECRET_AFF", Role: 1, Group: "default", Quota: 5000, UsedQuota: 1200, RequestCount: 7},
			1:  {Username: "root", Email: "SECRET_ROOT_EMAIL", Role: 100},
			7:  {Username: "gone", Role: 1, Disabled: true},
		},
		PATs: map[string]newapitest.PAT{
			"nap_SELF42": {UserID: 42, Scopes: personal},
			"nap_ROOT1":  {UserID: 1, Scopes: personal},
			"nap_NOPROF": {UserID: 42, Scopes: []string{"usage:read"}},
			"nap_EXPIRE": {UserID: 42, Scopes: personal, Expired: true},
			"nap_GONE7":  {UserID: 7, Scopes: personal},
		},
	})
}

func TestProbeScope(t *testing.T) {
	var logs bytes.Buffer
	fake := selfFake(t)
	conn := newapi.New(connector.Options{Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	base, _ := url.Parse(fake.URL + "/v1")
	target := func(key string, tier modelgateway.ManagementTier) modelgateway.ManagementTarget {
		return modelgateway.ManagementTarget{BaseURL: base, Tier: tier, Credential: modelgateway.Credential{Value: key}, ScopeRef: "42"}
	}
	ctx := context.Background()
	id, err := conn.ProbeScope(ctx, target("nap_SELF42", modelgateway.TierSelf))
	if err != nil || id.ID != "42" || id.Name != "og-acme" || id.Privileged {
		t.Fatalf("common user: %+v %v", id, err)
	}
	reqs := fake.ManagementRequests()
	if len(reqs) != 2 || reqs[0].Path != newapi.SelfPath || reqs[0].Authorization != "Bearer nap_SELF42" || reqs[0].NewAPIUser != "" ||
		reqs[1].Method != http.MethodPost || reqs[1].Path != "/api/token/0/key" || len(id.Grants) != 0 {
		t.Fatalf("requests %+v grants %v", reqs, id.Grants)
	}
	if id, err := conn.ProbeScope(ctx, target("nap_ROOT1", modelgateway.TierSelf)); err != nil || !id.Privileged || id.ID != "1" {
		t.Fatalf("root: %+v %v", id, err)
	}
	for _, key := range []string{"nap_UNKNOWN", "nap_EXPIRE", "nap_GONE7", "nap_NOPROF", "sk-notapat"} {
		if _, err := conn.ProbeScope(ctx, target(key, modelgateway.TierSelf)); modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden {
			t.Errorf("%s: %v", key, err)
		}
	}
	n := len(fake.ManagementRequests())
	for _, tier := range []modelgateway.ManagementTier{modelgateway.TierInference, "other"} {
		if _, err := conn.ProbeScope(ctx, target("nap_SELF42", tier)); !errors.Is(err, modelgateway.ErrUnsupported) {
			t.Errorf("tier %s: %v", tier, err)
		}
	}
	if _, err := conn.ProbeScope(ctx, target("", modelgateway.TierSelf)); modelgateway.Classify(err) != modelgateway.ErrorManagementNotConfigured {
		t.Errorf("no credential: %v", err)
	}
	if len(fake.ManagementRequests()) != n {
		t.Fatal("a refused probe reached the backend")
	}
	fake.FailManagement(newapi.SelfPath, http.StatusOK)
	if _, err := conn.ProbeScope(ctx, target("nap_SELF42", modelgateway.TierSelf)); modelgateway.Classify(err) != modelgateway.ErrorUpstreamHTTP {
		t.Errorf("success:false: %v", err)
	}
	assertAllowlisted(t, fake, conn)
	raw, _ := json.Marshal(id)
	all := string(raw) + logs.String() + fmt.Sprintf("%+v", id)
	for _, s := range []string{"SECRET_", "nap_"} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked: %s", s, all)
		}
	}
}

func richFake(t *testing.T, mutate func(*newapitest.Options)) (*newapitest.Server, time.Time) {
	t.Helper()
	personal := []string{"profile:read", "api_key:read", "usage:read", "wallet:read"}
	day := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)
	at := func(d, h int) int64 { return day.AddDate(0, 0, d).Add(time.Duration(h) * time.Hour).Unix() }
	ratio := 0.1
	opt := newapitest.Options{
		Users: map[int]newapitest.User{
			42: {Username: "og-acme", Email: "SECRET_EMAIL", AffCode: "SECRET_AFF", Role: 1, Quota: 7000, UsedQuota: 3000},
			43: {Username: "someone-else", Role: 1},
		},
		PATs: map[string]newapitest.PAT{
			"nap_SELF42":  {UserID: 42, Scopes: personal},
			"nap_PROFILE": {UserID: 42, Scopes: []string{"profile:read"}},
		},
		QuotaData: []newapitest.QuotaRow{
			{UserID: 42, Model: "gpt-5", CreatedAt: at(0, 9), Count: 3, Quota: 300, TokenUsed: 1200},
			{UserID: 42, Model: "gpt-5", CreatedAt: at(1, 10), Count: 1, Quota: 100, TokenUsed: 400},
			{UserID: 42, Model: "claude-sonnet-5", CreatedAt: at(1, 11), Count: 5, Quota: 900, TokenUsed: 5000},
			{UserID: 42, Model: "gpt-5", CreatedAt: at(9, 1), Count: 9, Quota: 9, TokenUsed: 9},
			{UserID: 43, Model: "gpt-5", CreatedAt: at(0, 9), Count: 99, Quota: 99, TokenUsed: 99},
		},
		Logs: []newapitest.LogEntry{
			{UserID: 42, RequestID: "20261020090000AAAA", CreatedAt: at(0, 9), Type: 2, Model: "gpt-5", Group: "default", TokenName: "og-conn", TokenID: 7, PromptTokens: 800, CompletionTokens: 400, Quota: 100, UseTime: 3, Stream: true},
			{UserID: 42, RequestID: "20261021110000BBBB", CreatedAt: at(1, 11), Type: 2, Model: "claude-sonnet-5", Group: "vip", TokenName: "other-token", TokenID: 8, PromptTokens: 900, CompletionTokens: 100, Quota: 180, UseTime: 5},
			{UserID: 42, RequestID: "20261021120000CCCC", CreatedAt: at(1, 12), Type: 1, Model: "", TokenName: "og-conn"},
			{UserID: 43, RequestID: "20261020090000ZZZZ", CreatedAt: at(0, 9), Type: 2, Model: "gpt-5", TokenName: "og-conn"},
		},
		Groups:      map[string]newapitest.GroupRatio{"default": {Ratio: 1}, "vip": {Ratio: 1.5}, "auto": {Auto: true}},
		GroupModels: []string{"gpt-5", "claude-sonnet-5", "gpt-5"},
		Pricing: []newapitest.PricedModel{
			{Model: "gpt-5", QuotaType: 0, ModelRatio: 0.625, CompletionRatio: 8, CacheRatio: &ratio, Groups: []string{"default", "vip"}},
			{Model: "midjourney", QuotaType: 1, ModelPrice: 0.1, Groups: []string{"default"}},
		},
	}
	if mutate != nil {
		mutate(&opt)
	}
	return newapitest.New(t, opt), day
}

func TestSelfReads(t *testing.T) {
	var logs bytes.Buffer
	fake, day := richFake(t, nil)
	conn := newapi.New(connector.Options{Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	base, _ := url.Parse(fake.URL + "/v1")
	self := func(key string) modelgateway.ManagementTarget {
		return modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierSelf, Credential: modelgateway.Credential{Value: key}, ScopeRef: "42"}
	}
	ctx := context.Background()
	var results []any

	q, err := conn.ReadUserQuota(ctx, self("nap_SELF42"))
	if err != nil || q.Scope != "balance" || q.Unit != "quota_points" || q.Remaining != "7000" || q.Used != "3000" || q.Unlimited || q.BackendVersion != "v1.0.0-rc.44" {
		t.Fatalf("user quota %+v %v", q, err)
	}
	results = append(results, q)
	if _, err := conn.ReadUserQuota(ctx, modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierInference, Credential: modelgateway.Credential{Value: "nap_SELF42"}}); !errors.Is(err, modelgateway.ErrUnsupported) {
		t.Fatalf("user quota at the inference tier: %v", err)
	}

	r := modelgateway.UsageRange{From: day, To: day.AddDate(0, 0, 6)}
	u, err := conn.ReadUsage(ctx, self("nap_SELF42"), r)
	if err != nil {
		t.Fatal(err)
	}
	results = append(results, u)
	if u.Unit != "quota_points" || u.From != "2026-10-20" || u.To != "2026-10-26" || !u.TotalTokensOnly || len(u.Totals) != 1 ||
		u.Totals[0].Period != "range" || u.Totals[0].Requests != 9 || u.Totals[0].TotalTokens != 6600 ||
		u.Totals[0].Costs[0] != (modelgateway.BackendCost{Basis: "actual", Amount: "1300"}) {
		t.Fatalf("usage totals %+v", u)
	}
	if len(u.Daily) != 2 || u.Daily[0].Date != "2026-10-20" || u.Daily[0].Requests != 3 || u.Daily[1].Date != "2026-10-21" || u.Daily[1].Requests != 6 {
		t.Fatalf("daily %+v", u.Daily)
	}
	if len(u.Models) != 2 || u.Models[0].Model != "claude-sonnet-5" || u.Models[0].Requests != 5 || u.Models[1].Model != "gpt-5" || u.Models[1].TotalTokens != 1600 {
		t.Fatalf("models %+v", u.Models)
	}
	want := modelgateway.UsageRequest{
		RequestID: "20261021110000BBBB", CreatedAt: day.AddDate(0, 0, 1).Add(11 * time.Hour), Model: "claude-sonnet-5", Group: "vip",
		TokenID: 8, PromptTokens: 900, CompletionTokens: 100, Quota: "180", UseTimeSeconds: 5,
	}
	if len(u.Requests) != 2 || !reflect.DeepEqual(u.Requests[0], want) || u.Requests[1].RequestID != "20261020090000AAAA" || !u.Requests[1].Stream || u.RequestsTruncated {
		t.Fatalf("requests %+v", u.Requests)
	}
	r.RequestID = "20261020090000AAAA"
	if u, err := conn.ReadUsage(ctx, self("nap_SELF42"), r); err != nil || len(u.Requests) != 1 || u.Requests[0].TokenID != 7 {
		t.Fatalf("by request ID: %+v %v", u.Requests, err)
	}
	r.RequestID, r.TokenName = "", "other-token"
	if u, err := conn.ReadUsage(ctx, self("nap_SELF42"), r); err != nil || len(u.Requests) != 1 || u.Requests[0].RequestID != "20261021110000BBBB" {
		t.Fatalf("by token name: %+v %v", u.Requests, err)
	}
	var sawFilter bool
	for _, req := range fake.ManagementRequests() {
		if req.Path == newapi.LogSelfPath && strings.Contains(req.Query, "token_name=other-token") && strings.Contains(req.Query, "type=2") &&
			strings.Contains(req.Query, "page_size=100") {
			sawFilter = true
		}
	}
	if !sawFilter {
		t.Fatal("the log read did not pass the filters")
	}

	routes, err := conn.ReadRoutes(ctx, self("nap_SELF42"))
	if err != nil || len(routes.Groups) != 3 || routes.Groups[0] != (modelgateway.RouteGroup{Name: "auto", Auto: true}) ||
		routes.Groups[1] != (modelgateway.RouteGroup{Name: "default", Ratio: "1"}) || routes.Groups[2] != (modelgateway.RouteGroup{Name: "vip", Ratio: "1.5"}) ||
		strings.Join(routes.Models, ",") != "gpt-5,claude-sonnet-5" || routes.ModelsTruncated {
		t.Fatalf("routes %+v %v", routes, err)
	}
	results = append(results, routes)

	p, err := conn.ReadPricing(ctx, self("nap_SELF42"))
	if err != nil || p.BillingScope != "user" || len(p.Multipliers) != 2 ||
		p.Multipliers[0] != (modelgateway.RateMultiplier{Kind: "group", Group: "default", Value: "1"}) || len(p.Models) != 2 {
		t.Fatalf("pricing %+v %v", p, err)
	}
	if m := p.Models[0]; m.Model != "gpt-5" || m.BillingMode != "ratio" || m.ModelRatio != "0.625" || m.CompletionRatio != "8" ||
		m.CacheRatio != "0.1" || m.ModelPrice != "" || strings.Join(m.Groups, ",") != "default,vip" {
		t.Fatalf("ratio model %+v", m)
	}
	if m := p.Models[1]; m.BillingMode != "per_request" || m.ModelPrice != "0.1" || m.ModelRatio != "" {
		t.Fatalf("priced model %+v", m)
	}
	results = append(results, p)

	if _, err := conn.ReadUsage(ctx, self("nap_PROFILE"), modelgateway.UsageRange{From: day, To: day}); modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden {
		t.Fatalf("usage without usage:read: %v", err)
	} else if me := (*modelgateway.Error)(nil); !errors.As(err, &me) || me.StatusCode != http.StatusForbidden {
		t.Fatalf("usage without usage:read: %v", err)
	}
	if _, err := conn.ReadRoutes(ctx, self("nap_PROFILE")); err != nil {
		t.Fatalf("routes with profile:read: %v", err)
	}
	n := len(fake.ManagementRequests())
	inf := modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierInference, Credential: modelgateway.Credential{Value: "nap_SELF42"}}
	if _, err := conn.ReadRoutes(ctx, inf); !errors.Is(err, modelgateway.ErrUnsupported) {
		t.Fatalf("routes at the inference tier: %v", err)
	}
	if _, err := conn.ReadUsage(ctx, inf, r); !errors.Is(err, modelgateway.ErrUnsupported) {
		t.Fatalf("usage at the inference tier: %v", err)
	}
	if len(fake.ManagementRequests()) != n {
		t.Fatal("a refused read reached the backend")
	}
	assertAllowlisted(t, fake, conn)

	raw, _ := json.Marshal(results)
	all := string(raw) + logs.String() + fmt.Sprintf("%+v", results)
	for _, s := range []string{"SECRET_", "nap_", "og-acme", "someone-else", "20261020090000ZZZZ", `"content"`, `"other"`, `"ip"`, `"username"`, "token_name", "og-conn"} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked: %s", s, all)
		}
	}
}

func TestSelfReadLimits(t *testing.T) {
	day := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)
	fake, _ := richFake(t, func(o *newapitest.Options) {
		o.Logs = nil
		for i := range 130 {
			o.Logs = append(o.Logs, newapitest.LogEntry{UserID: 42, RequestID: fmt.Sprintf("req%04d", i), CreatedAt: day.Add(time.Duration(i) * time.Minute).Unix(), Type: 2, Model: "gpt-5"})
		}
		o.GroupModels = nil
		for i := range 520 {
			o.GroupModels = append(o.GroupModels, fmt.Sprintf("model-%03d", i))
		}
		o.PricingDisabled = true
	})
	conn := newapi.New(connector.Options{})
	base, _ := url.Parse(fake.URL)
	self := modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierSelf, Credential: modelgateway.Credential{Value: "nap_SELF42"}}
	ctx := context.Background()
	u, err := conn.ReadUsage(ctx, self, modelgateway.UsageRange{From: day, To: day})
	if err != nil || len(u.Requests) != modelgateway.MaxUsageRequests || !u.RequestsTruncated || u.Requests[0].RequestID != "req0129" {
		t.Fatalf("requests %d truncated=%v %v", len(u.Requests), u.RequestsTruncated, err)
	}
	routes, err := conn.ReadRoutes(ctx, self)
	if err != nil || len(routes.Models) != modelgateway.MaxRouteModels || !routes.ModelsTruncated {
		t.Fatalf("routes %d %v", len(routes.Models), err)
	}
	if _, err := conn.ReadPricing(ctx, self); !errors.Is(err, modelgateway.ErrUnsupported) && modelgateway.Classify(err) != modelgateway.ErrorUnsupported {
		t.Fatalf("pricing turned off: %v", err)
	}
}
