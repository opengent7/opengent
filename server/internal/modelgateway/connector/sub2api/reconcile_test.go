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

// TestReadReconciliation 覆盖对账报告的后端记录（usage.reconcile，PR E.6，dedicated）：Admin API Key 分页读连接分组的管理员用量
// （group_id、UTC 日期覆盖范围、每页 200 条、最近的在前），只保留 [Since, Until) 内的记录与白名单字段（请求 ID 去掉 client: 前缀，费用按口径
// 分列，账户为摘要）；超过 1000 条时截断；其他分组的记录不在其中；self / inference 级别与非数字分组在发出请求前拒绝。结果与日志中没有 IP、
// UA、会话、上游请求 ID 与 Admin Key；只调用允许列表。
func TestReadReconciliation(t *testing.T) {
	since := time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)
	until := since.Add(24 * time.Hour)
	var usage []sub2apitest.AdminUsage
	for i := range 450 {
		usage = append(usage, sub2apitest.AdminUsage{
			RequestID: fmt.Sprintf("r-%04d", i), CreatedAt: since.Add(time.Duration(i) * time.Minute), GroupID: 7, APIKeyID: 3, AccountID: 2,
			Model: "claude-sonnet-5", InputTokens: int64(i), OutputTokens: 4, CacheRead: 1, CacheCreation: 2, TotalCost: 0.5, ActualCost: 0.75,
			DurationMS: 1500,
		})
	}
	usage = append(usage,
		sub2apitest.AdminUsage{RequestID: "r-before", CreatedAt: since.Add(-time.Second), GroupID: 7},
		sub2apitest.AdminUsage{RequestID: "r-at-until", CreatedAt: until, GroupID: 7},
		sub2apitest.AdminUsage{RequestID: "r-other-group", CreatedAt: since.Add(time.Hour), GroupID: 8},
	)
	fake := dedicatedFake(t, func(o *sub2apitest.Options) { o.UsageLogs = usage })
	var logs bytes.Buffer
	conn := sub2api.New(connector.Options{Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	base, _ := url.Parse(fake.URL)
	ctx := context.Background()
	rr := modelgateway.ReconcileRange{Since: since, Until: until}
	br, err := conn.ReadReconciliation(ctx, dedicatedTarget(base, dedicatedAdminKey, "7"), rr)
	if err != nil {
		t.Fatal(err)
	}
	if br.Unit != modelgateway.UnitUSD || br.Truncated || len(br.Requests) != 450 || br.Source != modelgateway.SourceBackendReported {
		t.Fatalf("reconciliation: %s %v %d", br.Unit, br.Truncated, len(br.Requests))
	}
	first := br.Requests[0]
	if first.RequestID != "r-0449" || first.PromptTokens != 449 || first.CompletionTokens != 4 || first.CacheReadTokens != 1 || first.CacheWriteTokens != 2 ||
		len(first.Costs) != 2 || first.Costs[0] != (modelgateway.BackendCost{Basis: modelgateway.CostBasisStandard, Amount: "0.5"}) ||
		first.Costs[1] != (modelgateway.BackendCost{Basis: modelgateway.CostBasisActual, Amount: "0.75"}) || first.AccountID != modelgateway.AccountRef("2") ||
		first.Group != "7" || first.DurationMS != 1500 {
		t.Fatalf("first %+v", first)
	}
	var pages int
	for _, r := range fake.ManagementRequests() {
		if r.Path != sub2api.AdminUsagePath {
			continue
		}
		pages++
		q, _ := url.ParseQuery(r.Query)
		if q.Get("group_id") != "7" || q.Get("page_size") != "200" || q.Get("page") != fmt.Sprint(pages) || q.Get("timezone") != "UTC" ||
			q.Get("start_date") != "2026-10-24" || q.Get("end_date") != "2026-10-24" || q.Get("sort_order") != "desc" || r.XAPIKey != dedicatedAdminKey {
			t.Fatalf("page %d: %+v", pages, r)
		}
	}
	if pages != 3 {
		t.Fatalf("%d pages", pages)
	}
	for _, r := range fake.ManagementRequests() {
		if !conn.AllowedEndpoint(r.Method, r.Path) {
			t.Fatalf("outside the allowlist: %s %s", r.Method, r.Path)
		}
	}

	// more than MaxReconcileRequests: the newest 1000 and truncated
	var many []sub2apitest.AdminUsage
	for i := range modelgateway.MaxReconcileRequests + 3 {
		many = append(many, sub2apitest.AdminUsage{RequestID: fmt.Sprintf("m-%05d", i), CreatedAt: since.Add(time.Duration(i) * time.Second), GroupID: 7})
	}
	big := dedicatedFake(t, func(o *sub2apitest.Options) { o.UsageLogs = many })
	bigBase, _ := url.Parse(big.URL)
	br, err = conn.ReadReconciliation(ctx, dedicatedTarget(bigBase, dedicatedAdminKey, "7"), rr)
	if err != nil || !br.Truncated || len(br.Requests) != modelgateway.MaxReconcileRequests {
		t.Fatalf("truncated: %v %d %v", br.Truncated, len(br.Requests), err)
	}

	// refused before any request
	fake.Reset()
	for _, tg := range []modelgateway.ManagementTarget{
		{BaseURL: base, Tier: modelgateway.TierInference, Credential: modelgateway.Credential{Value: "sk-key"}, ScopeRef: "7"},
		{BaseURL: base, Tier: modelgateway.TierSelf, Credential: modelgateway.Credential{Value: dedicatedAdminKey}, ScopeRef: "7"},
	} {
		if _, err := conn.ReadReconciliation(ctx, tg, rr); !errors.Is(err, modelgateway.ErrUnsupported) {
			t.Fatalf("tier %s: %v", tg.Tier, err)
		}
	}
	if _, err := conn.ReadReconciliation(ctx, dedicatedTarget(base, dedicatedAdminKey, "acme"), rr); modelgateway.Classify(err) != modelgateway.ErrorBadRequest {
		t.Fatalf("group name: %v", err)
	}
	if n := len(fake.ManagementRequests()); n != 0 {
		t.Fatalf("%d refused reads reached the backend", n)
	}
	if _, err := conn.ReadReconciliation(ctx, dedicatedTarget(base, "admin-wrong", "7"), rr); modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden {
		t.Fatalf("wrong key: %v", err)
	}
	fake.FailManagement(sub2api.AdminUsagePath, http.StatusLocked)
	if _, err := conn.ReadReconciliation(ctx, dedicatedTarget(base, dedicatedAdminKey, "7"), rr); modelgateway.Classify(err) != modelgateway.ErrorBackendPrecondition {
		t.Fatalf("compliance: %v", err)
	}

	raw, _ := json.Marshal(br)
	all := string(raw) + logs.String()
	for _, s := range []string{"SECRET_", dedicatedAdminKey, "client:"} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked: %s", s, all)
		}
	}
}
