package sub2api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api/sub2apitest"
)

const dedicatedAdminKey = "admin-SECRET_DEDICATED_KEY" //nolint:gosec // G101: a fake test key

func dedicatedFake(t *testing.T, mutate func(*sub2apitest.Options)) *sub2apitest.Server {
	t.Helper()
	now := time.Now().UTC()
	reset := now.Add(time.Hour)
	var accounts []sub2apitest.AdminAccount
	for i := 1; i <= 120; i++ {
		accounts = append(accounts, sub2apitest.AdminAccount{
			ID: int64(i), Name: fmt.Sprintf("team-claude-%03d@example.com", i), Platform: "anthropic", Type: "oauth", Status: "active",
			Schedulable: true, GroupIDs: []int64{7},
		})
	}
	accounts[1].RateLimitResetAt, accounts[2].Status = &reset, "error"
	accounts = append(accounts, sub2apitest.AdminAccount{ID: 500, Name: "other-group", Platform: "openai", Status: "active", GroupIDs: []int64{8}})
	opt := sub2apitest.Options{
		AdminKey: dedicatedAdminKey, APIBaseURL: "https://sub2api.example.com",
		Groups:   []sub2apitest.AdminGroup{{ID: 7, Name: "acme", Platform: "anthropic", RateMultiplier: 1.5, Models: []string{"claude-sonnet-5", "claude-opus-5"}}},
		Accounts: accounts,
		UsageLogs: []sub2apitest.AdminUsage{
			{
				RequestID: "11111111-0000-4000-8000-000000000001", CreatedAt: now.Add(-2 * time.Hour), GroupID: 7, APIKeyID: 3, AccountID: 2, Model: "claude-sonnet-5",
				InputTokens: 100, OutputTokens: 10, CacheRead: 50, CacheCreation: 5, TotalCost: 0.25, ActualCost: 0.375, DurationMS: 2500,
			},
			{RequestID: "11111111-0000-4000-8000-000000000002", CreatedAt: now.Add(-time.Hour), GroupID: 7, APIKeyID: 3, AccountID: 1, Model: "claude-sonnet-5", Stream: true},
			{RequestID: "22222222-0000-4000-8000-000000000003", CreatedAt: now.Add(-time.Hour), GroupID: 8, APIKeyID: 9, AccountID: 500, Model: "gpt-5"},
		},
	}
	if mutate != nil {
		mutate(&opt)
	}
	return sub2apitest.New(t, opt)
}

func dedicatedTarget(base *url.URL, key, group string) modelgateway.ManagementTarget {
	return modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierDedicated, Credential: modelgateway.Credential{Value: key}, ScopeRef: group}
}

// TestDedicatedReads 覆盖 dedicated 级别（Admin API Key，PR E.5）：级别探测读连接分组与公开设置的 api_base_url；accounts.read 分页读该
// 分组的账户（其他分组的不读），只保留摘要 ID、脱敏名称、平台、类型、状态与时间；routes.read 读分组的名称、平台、状态、倍率与模型白名单；
// usage.reconcile 读该分组最近的管理员用量，请求 ID 去掉 `client:` 前缀，total_cost / actual_cost 分列，按请求 ID 筛选时加上前缀。
// 管理员 Key 只以 x-api-key 发出；被丢弃字段的 SECRET_ 标记不出现在结果与日志中；只调用允许列表；永远不可达的端点不在其中。
func TestDedicatedReads(t *testing.T) {
	fake := dedicatedFake(t, nil)
	var logs bytes.Buffer
	conn := sub2api.New(connector.Options{Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	base, _ := url.Parse(fake.URL)
	tg := dedicatedTarget(base, dedicatedAdminKey, "7")
	ctx := context.Background()
	var results []any

	id, err := conn.ProbeScope(ctx, tg)
	if err != nil || id.ID != "7" || !id.Privileged || id.BackendAddress != "https://sub2api.example.com" {
		t.Fatalf("probe %+v %v", id, err)
	}
	if id, err := conn.ProbeScope(ctx, dedicatedTarget(base, dedicatedAdminKey, "9")); err != nil || id.ID != "" {
		t.Fatalf("missing group: %+v %v", id, err)
	}

	accts, err := conn.ListAccounts(ctx, tg)
	if err != nil || len(accts.Accounts) != 120 || accts.Truncated || accts.BackendVersion != "0.2.16" {
		t.Fatalf("accounts %d %+v %v", len(accts.Accounts), accts.ReportMeta, err)
	}
	a := accts.Accounts[0]
	if a.ID != modelgateway.AccountRef("1") || a.Label != "t***@e***.com" || a.Provider != "anthropic" || a.Type != "oauth" ||
		a.Status != modelgateway.AccountStatusActive || a.Schedulable == nil || !*a.Schedulable {
		t.Fatalf("account %+v", a)
	}
	if accts.Accounts[1].Status != modelgateway.AccountStatusRateLimited || accts.Accounts[1].RateLimitResetAt == nil ||
		accts.Accounts[2].Status != modelgateway.AccountStatusError {
		t.Fatalf("statuses %+v", accts.Accounts[:3])
	}
	results = append(results, accts)

	rt, err := conn.ReadRoutes(ctx, tg)
	if err != nil || len(rt.Groups) != 1 || rt.Groups[0].Name != "acme" || rt.Groups[0].Ratio != "1.5" || rt.Groups[0].Platform != "anthropic" ||
		rt.Groups[0].Status != "active" || strings.Join(rt.Models, ",") != "claude-sonnet-5,claude-opus-5" {
		t.Fatalf("routes %+v %v", rt, err)
	}
	results = append(results, rt)

	now := time.Now().UTC()
	r := modelgateway.UsageRange{From: now.AddDate(0, 0, -1), To: now}
	reqs, err := conn.ReadRequests(ctx, tg, r)
	if err != nil || len(reqs.Requests) != 2 || reqs.Truncated || reqs.Unit != modelgateway.UnitUSD {
		t.Fatalf("requests %+v %v", reqs, err)
	}
	first := reqs.Requests[1]
	if first.RequestID != "11111111-0000-4000-8000-000000000001" || first.Group != "7" || first.TokenID != 3 || first.AccountID != modelgateway.AccountRef("2") ||
		first.PromptTokens != 100 || first.CompletionTokens != 10 || first.CacheReadTokens != 50 || first.CacheWriteTokens != 5 ||
		first.DurationMS != 2500 || first.UseTimeSeconds != 2 || len(first.Costs) != 2 || first.Costs[0].Amount != "0.25" || first.Costs[1].Basis != modelgateway.CostBasisActual {
		t.Fatalf("request %+v", first)
	}
	r.RequestID = "11111111-0000-4000-8000-000000000002"
	if one, err := conn.ReadRequests(ctx, tg, r); err != nil || len(one.Requests) != 1 || !one.Requests[0].Stream {
		t.Fatalf("by request ID: %+v %v", one, err)
	}
	results = append(results, reqs)

	raw, _ := json.Marshal(results)
	all := string(raw) + logs.String()
	for _, marker := range []string{"SECRET_", dedicatedAdminKey, "team-claude-001", "client:", "22222222", "other-group"} {
		if strings.Contains(all, marker) {
			t.Fatalf("%q leaked:\n%s", marker, all)
		}
	}
	for _, req := range fake.ManagementRequests() {
		if !conn.AllowedEndpoint(req.Method, req.Path) {
			t.Errorf("request outside the allowlist: %s %s", req.Method, req.Path)
		}
		if strings.HasPrefix(req.Path, "/api/v1/admin/") && (req.XAPIKey != dedicatedAdminKey || req.Authorization != "") {
			t.Errorf("admin request %s without x-api-key or with Authorization", req.Path)
		}
		if req.Path == sub2apitest.PublicSettingsPath && (req.XAPIKey != "" || req.Authorization != "") {
			t.Error("public settings with a credential")
		}
	}
	for _, e := range sub2api.NeverReachable() {
		if conn.AllowedEndpoint(e.Method, e.Path) {
			t.Errorf("%s %s is in the allowlist", e.Method, e.Path)
		}
	}
}

// TestDedicatedFailures 覆盖失败：错误的 Admin API Key 401 → management_forbidden；合规确认未完成 423 → backend_precondition；
// 没有分组 ID 的目标为 bad_request（不发请求）；inference 目标读管理员端点为 unsupported。
func TestDedicatedFailures(t *testing.T) {
	ctx := context.Background()
	conn := sub2api.New(connector.Options{})
	fake := dedicatedFake(t, nil)
	base, _ := url.Parse(fake.URL)
	_, err := conn.ListAccounts(ctx, dedicatedTarget(base, "admin-wrong", "7"))
	var me *modelgateway.Error
	if modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden || !errors.As(err, &me) || me.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong key: %v", err)
	}
	locked := dedicatedFake(t, func(o *sub2apitest.Options) { o.ComplianceRequired = true })
	lbase, _ := url.Parse(locked.URL)
	if _, err := conn.ReadRoutes(ctx, dedicatedTarget(lbase, dedicatedAdminKey, "7")); modelgateway.Classify(err) != modelgateway.ErrorBackendPrecondition {
		t.Fatalf("compliance: %v", err)
	}
	if _, err := conn.ProbeScope(ctx, dedicatedTarget(lbase, dedicatedAdminKey, "7")); modelgateway.Classify(err) != modelgateway.ErrorBackendPrecondition {
		t.Fatalf("compliance probe: %v", err)
	}
	fake.Reset()
	for _, ref := range []string{"", "acme", "-1", "07"} {
		if _, err := conn.ListAccounts(ctx, dedicatedTarget(base, dedicatedAdminKey, ref)); modelgateway.Classify(err) != modelgateway.ErrorBadRequest {
			t.Errorf("group %q: %v", ref, err)
		}
	}
	if _, err := conn.ListAccounts(ctx, modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierInference, Credential: modelgateway.Credential{Value: dedicatedAdminKey}, ScopeRef: "7"}); !errors.Is(err, modelgateway.ErrUnsupported) {
		t.Fatalf("inference target: %v", err)
	}
	if n := len(fake.ManagementRequests()); n != 0 {
		t.Fatalf("%d requests", n)
	}
}
