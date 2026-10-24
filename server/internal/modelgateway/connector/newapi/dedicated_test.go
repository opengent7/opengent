package newapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
)

// TestDedicatedReads 覆盖 dedicated 级别（管理员 PAT，PR E.5）：级别探测读到管理员身份与后端报告的对外地址；accounts.read 分页读渠道，
// 只保留摘要 ID、脱敏名称、类型、状态与分组；routes.read 读全部分组与启用的模型；usage.read 读全部用户的聚合与日志；普通用户的 PAT
// 读这些为 403（权限不足，management_forbidden）；缺少 scope 为 403；被丢弃字段的 SECRET_ 标记不出现在结果与日志中；只调用允许列表。
func TestDedicatedReads(t *testing.T) {
	const adminPAT, commonPAT, noScopePAT = "nap_DEDICATED-ADMIN", "nap_DEDICATED-COMMON", "nap_DEDICATED-NOSCOPE" //nolint:gosec // G101: fake test tokens
	admin := []string{"profile:read", "channel:read", "group:read", "log:read"}
	now := time.Now().UTC()
	var channels []newapitest.Channel
	for i := 1; i <= 130; i++ {
		channels = append(channels, newapitest.Channel{ID: i, Type: 14, Status: 1 + i%3, Name: fmt.Sprintf("claude-team-%03d@example.com", i), Group: "default,vip"})
	}
	fake := newapitest.New(t, newapitest.Options{
		Users: map[int]newapitest.User{
			1:  {Username: "root", Email: "SECRET_ROOT_EMAIL", Role: 100},
			42: {Username: "og-acme", Email: "SECRET_EMAIL", Role: 1},
		},
		PATs: map[string]newapitest.PAT{
			adminPAT: {UserID: 1, Scopes: admin}, commonPAT: {UserID: 42, Scopes: admin}, noScopePAT: {UserID: 1, Scopes: []string{"profile:read"}},
		},
		Channels: channels, AllGroups: []string{"vip", "default", "vip"}, EnabledModels: []string{"claude-sonnet-5", "gpt-5", "gpt-5"},
		ServerAddress: "https://NewAPI.example.com/",
		QuotaData: []newapitest.QuotaRow{
			{UserID: 42, Model: "gpt-5", CreatedAt: now.Add(-time.Hour).Unix(), Count: 3, Quota: 300, TokenUsed: 3000},
			{UserID: 7, Model: "gpt-5", CreatedAt: now.Add(-time.Hour).Unix(), Count: 1, Quota: 100, TokenUsed: 1000},
		},
		Logs: []newapitest.LogEntry{
			{UserID: 42, RequestID: "20261025DEDREQ1", CreatedAt: now.Add(-time.Hour).Unix(), Type: 2, Model: "gpt-5", TokenID: 5, PromptTokens: 10, CompletionTokens: 5, Quota: 15},
			{UserID: 7, RequestID: "20261025DEDREQ2", CreatedAt: now.Add(-30 * time.Minute).Unix(), Type: 2, Model: "gpt-5", TokenID: 9},
		},
	})
	var logs bytes.Buffer
	conn := newapi.New(connector.Options{Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	base, _ := url.Parse(fake.URL)
	ded := func(pat string) modelgateway.ManagementTarget {
		return modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierDedicated, Credential: modelgateway.Credential{Value: pat}}
	}
	ctx := context.Background()
	var results []any

	id, err := conn.ProbeScope(ctx, ded(adminPAT))
	if err != nil || id.ID != "1" || !id.Privileged || id.BackendAddress != "https://NewAPI.example.com/" {
		t.Fatalf("probe %+v %v", id, err)
	}
	if id, err := conn.ProbeScope(ctx, ded(commonPAT)); err != nil || id.Privileged {
		t.Fatalf("a common user's PAT is not privileged: %+v %v", id, err)
	}

	accts, err := conn.ListAccounts(ctx, ded(adminPAT))
	if err != nil || len(accts.Accounts) != 130 || accts.Truncated || len(accts.Warnings) != 0 {
		t.Fatalf("accounts %d %+v %v", len(accts.Accounts), accts.ReportMeta, err)
	}
	a := accts.Accounts[0]
	if a.ID != modelgateway.AccountRef("1") || a.Label != "c***@e***.com" || a.Provider != "anthropic" || a.Status != modelgateway.AccountStatusDisabled ||
		strings.Join(a.Groups, ",") != "default,vip" {
		t.Fatalf("account %+v", a)
	}
	if accts.Accounts[1].Status != modelgateway.AccountStatusError || accts.Accounts[2].Status != modelgateway.AccountStatusActive {
		t.Fatalf("statuses %+v", accts.Accounts[:3])
	}
	results = append(results, accts)

	rt, err := conn.ReadRoutes(ctx, ded(adminPAT))
	if err != nil || len(rt.Groups) != 2 || rt.Groups[0].Name != "default" || rt.Groups[0].Ratio != "" || strings.Join(rt.Models, ",") != "claude-sonnet-5,gpt-5" {
		t.Fatalf("routes %+v %v", rt, err)
	}
	results = append(results, rt)

	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	u, err := conn.ReadUsage(ctx, ded(adminPAT), modelgateway.UsageRange{From: day.AddDate(0, 0, -1), To: day})
	if err != nil || u.Totals[0].Requests != 4 || len(u.Requests) != 2 || u.Requests[0].RequestID != "20261025DEDREQ2" {
		t.Fatalf("usage %+v %v", u, err)
	}
	results = append(results, u)

	// a self-tier target never reaches the admin endpoints; a common user's PAT and a PAT without the scope are refused
	if _, err := conn.ListAccounts(ctx, modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierSelf, Credential: modelgateway.Credential{Value: adminPAT}}); err != modelgateway.ErrUnsupported {
		t.Fatalf("self target: %v", err)
	}
	for _, pat := range []string{commonPAT, noScopePAT} {
		_, err := conn.ListAccounts(ctx, ded(pat))
		var me *modelgateway.Error
		if modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden || !asError(err, &me) || me.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %v", pat, err)
		}
	}
	raw, _ := json.Marshal(results)
	all := string(raw) + logs.String()
	for _, marker := range []string{"SECRET_", adminPAT, "newapi.example.com:", "og-acme", "root"} {
		if strings.Contains(all, marker) {
			t.Fatalf("%q leaked:\n%s", marker, all)
		}
	}
	assertAllowlisted(t, fake, conn)
	for _, e := range newapi.NeverReachable() {
		if conn.AllowedEndpoint(e.Method, e.Path) {
			t.Errorf("%s %s is in the allowlist", e.Method, e.Path)
		}
	}
}

func asError(err error, target **modelgateway.Error) bool {
	e, ok := err.(*modelgateway.Error)
	if ok {
		*target = e
	}
	return ok
}
