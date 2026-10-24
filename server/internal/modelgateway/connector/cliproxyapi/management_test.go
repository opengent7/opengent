package cliproxyapi_test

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
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi/cliproxyapitest"
)

const mgmtKey = "SECRET_MGMT_KEY_cpa" //nolint:gosec // G101: a fake test key

func credentials(n int) []cliproxyapitest.Credential {
	var out []cliproxyapitest.Credential
	for i := 1; i <= n; i++ {
		c := cliproxyapitest.Credential{
			ID: fmt.Sprintf("codex-user%03d@example.com.json", i), Name: fmt.Sprintf("codex-user%03d@example.com.json", i), Provider: "codex",
			Label: fmt.Sprintf("user%03d@example.com", i), Status: "active", AccountType: "oauth", Account: "SECRET_ACCOUNT_EMAIL",
			Success: int64(i), Failed: 1, LastRefresh: time.Date(2026, 10, 24, 8, 0, 0, 0, time.UTC),
		}
		if i == 2 {
			c.Provider, c.Label, c.AccountType, c.Account, c.Unavailable = "claude", "claude-apikey", "api_key", "sk-ant-SECRET_RAW_KEY", true
			c.NextRetry = time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
			c.QuotaSignals = map[string]string{
				"anthropic-ratelimit-unified-5h-utilization": "0.42", "Retry-After": "30",
				"anthropic-ratelimit-unified-status": "SECRET has spaces", "x-secret-header": "SECRET_VALUE",
			}
			c.ModelQuotas = map[string]map[string]string{"claude-sonnet-5": {"anthropic-ratelimit-unified-7d-utilization": "0.9"}}
		}
		if i == 3 {
			c.Disabled, c.Status = true, "disabled"
		}
		out = append(out, c)
	}
	return out
}

func dedicated(base *url.URL, key string) modelgateway.ManagementTarget {
	return modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierDedicated, Credential: modelgateway.Credential{Value: key}}
}

// TestDedicatedReads 覆盖 dedicated 级别的三项读取（PR E.5）：级别探测确认管理密钥（全局凭据）；accounts.read 分页读凭据列表，只保留
// 摘要 ID、脱敏标签、供应商、类型、状态、时间与次数；quota.read 只保留格式固定的水位信号；usage.read 只有进程启动以来的请求数；版本取自
// X-CPA-VERSION。邮箱、id_token 声明、account（API Key 原文）、project_id、path、status_message、note 不出现在结果与日志中。
// 管理密钥以 bcrypt 摘要（secret-key）或明文环境变量（MANAGEMENT_PASSWORD）配置都可用。只调用允许列表；永远不可达的端点不在其中。
func TestDedicatedReads(t *testing.T) {
	for name, opt := range map[string]cliproxyapitest.Options{
		"bcrypt secret-key":   {ManagementKeyHash: cliproxyapitest.HashKey(t, mgmtKey), Credentials: credentials(230)},
		"MANAGEMENT_PASSWORD": {ManagementKey: mgmtKey, Credentials: credentials(230)},
	} {
		t.Run(name, func(t *testing.T) {
			fake := cliproxyapitest.New(t, opt)
			var logs bytes.Buffer
			conn := cliproxyapi.New(connector.Options{Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
			base, _ := url.Parse(fake.URL + "/v1")
			ctx := context.Background()
			var results []any

			id, err := conn.ProbeScope(ctx, dedicated(base, mgmtKey))
			if err != nil || !id.Privileged || id.ID != "" {
				t.Fatalf("probe %+v %v", id, err)
			}
			accts, err := conn.ListAccounts(ctx, dedicated(base, mgmtKey))
			if err != nil || len(accts.Accounts) != 230 || accts.Truncated || accts.BackendVersion != "v8.0.36" || len(accts.Warnings) != 0 {
				t.Fatalf("accounts %d %+v %v", len(accts.Accounts), accts.ReportMeta, err)
			}
			a, k, d := accts.Accounts[0], accts.Accounts[1], accts.Accounts[2]
			if a.ID != modelgateway.AccountRef("codex-user001@example.com.json") || a.Label != "u***@e***.com" || a.Provider != "codex" ||
				a.Type != "oauth" || a.Status != modelgateway.AccountStatusActive || *a.SuccessRequests != 1 || *a.FailedRequests != 1 || a.LastRefreshAt == nil {
				t.Fatalf("account %+v", a)
			}
			if k.Label != "cl***ey" || k.Type != "api_key" || k.Status != modelgateway.AccountStatusUnavailable || k.NextRetryAfter == nil ||
				d.Status != modelgateway.AccountStatusDisabled {
				t.Fatalf("accounts %+v %+v", k, d)
			}
			results = append(results, accts)

			q, err := conn.ReadQuota(ctx, dedicated(base, mgmtKey))
			if err != nil || q.Scope != modelgateway.QuotaScopeAccounts || q.Unit != modelgateway.UnitSignals || len(q.Accounts) != 1 {
				t.Fatalf("quota %+v %v", q, err)
			}
			qa := q.Accounts[0]
			if qa.AccountID != k.ID || len(qa.Signals) != 2 || qa.Signals[0].Name != "anthropic-ratelimit-unified-5h-utilization" ||
				qa.Signals[1].Name != "retry-after" || len(qa.Models) != 1 || qa.Models[0].Signals[0].Value != "0.9" {
				t.Fatalf("account quota %+v", qa)
			}
			results = append(results, q)

			u, err := conn.ReadUsage(ctx, dedicated(base, mgmtKey), modelgateway.UsageRange{From: time.Now().AddDate(0, 0, -1), To: time.Now()})
			if err != nil || u.Unit != modelgateway.UnitRequests || !u.RequestCountsOnly || len(u.Totals) != 1 ||
				u.Totals[0].Period != modelgateway.UsagePeriodSinceRestart || u.Totals[0].Requests != 230*231/2+230 || u.Totals[0].FailedRequests != 230 {
				t.Fatalf("usage %+v %v", u, err)
			}
			results = append(results, u)

			raw, _ := json.Marshal(results)
			all := string(raw) + logs.String()
			for _, marker := range []string{"SECRET_", mgmtKey, "user001@", "example.com.json", "sk-ant"} {
				if strings.Contains(all, marker) {
					t.Fatalf("%q leaked:\n%s", marker, all)
				}
			}
			for _, r := range fake.ManagementRequests() {
				if r.Method != http.MethodGet || r.Path != cliproxyapi.CredentialsPath || r.Authorization != "Bearer "+mgmtKey {
					t.Errorf("request %s %s", r.Method, r.Path)
				}
			}
			for _, e := range cliproxyapi.NeverReachable() {
				if conn.AllowedEndpoint(e.Method, e.Path) {
					t.Errorf("%s %s is in the allowlist", e.Method, e.Path)
				}
			}
		})
	}
}

// TestDedicatedFailures 覆盖失败：只有 dedicated 目标能读（inference / self 目标为 unsupported，不发请求）；远程管理关闭 403 →
// management_forbidden（不计失败）；版本不同带警告。
func TestDedicatedFailures(t *testing.T) {
	ctx := context.Background()
	fake := cliproxyapitest.New(t, cliproxyapitest.Options{ManagementKey: mgmtKey, RemoteManagementDisabled: true, Credentials: credentials(1)})
	conn := cliproxyapi.New(connector.Options{})
	base, _ := url.Parse(fake.URL)
	for _, tier := range []modelgateway.ManagementTier{modelgateway.TierInference, modelgateway.TierSelf} {
		if _, err := conn.ListAccounts(ctx, modelgateway.ManagementTarget{BaseURL: base, Tier: tier, Credential: modelgateway.Credential{Value: mgmtKey}}); !errors.Is(err, modelgateway.ErrUnsupported) {
			t.Fatalf("%s target: %v", tier, err)
		}
	}
	if n := len(fake.ManagementRequests()); n != 0 {
		t.Fatalf("%d requests", n)
	}
	_, err := conn.ListAccounts(ctx, dedicated(base, mgmtKey))
	var me *modelgateway.Error
	if modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden || !errors.As(err, &me) || me.StatusCode != http.StatusForbidden {
		t.Fatalf("remote management off: %v", err)
	}

	fake2 := cliproxyapitest.New(t, cliproxyapitest.Options{ManagementKey: mgmtKey, Version: "v8.1.0", Credentials: credentials(1)})
	base2, _ := url.Parse(fake2.URL)
	a, err := conn.ListAccounts(ctx, dedicated(base2, mgmtKey))
	if err != nil || len(a.Warnings) != 1 || a.Warnings[0] != modelgateway.WarningVersionMismatch {
		t.Fatalf("version mismatch: %+v %v", a.ReportMeta, err)
	}
}

// TestIPBanNeverReached 覆盖 CLIProxyAPI 的 IP 封禁（同一客户端连续 5 次密钥错误封禁 30 分钟）：connector 对同一地址最多发出 4 次连续
// 被拒的请求——前 3 次任意凭据，第 4 次只允许此前没有失败过的凭据——之后在本地拒绝（management_forbidden），后端从不封禁；正确的
// 凭据在计数达到上限之前成功会清零计数。
func TestIPBanNeverReached(t *testing.T) {
	ctx := context.Background()
	fake := cliproxyapitest.New(t, cliproxyapitest.Options{ManagementKeyHash: cliproxyapitest.HashKey(t, mgmtKey), Credentials: credentials(1)})
	conn := cliproxyapi.New(connector.Options{})
	base, _ := url.Parse(fake.URL)
	sent := func() int { return len(fake.ManagementRequests()) }

	// two failures, then the right key clears the count
	for range 2 {
		if _, err := conn.ListAccounts(ctx, dedicated(base, "wrong-1")); modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden {
			t.Fatal(err)
		}
	}
	if _, err := conn.ListAccounts(ctx, dedicated(base, mgmtKey)); err != nil {
		t.Fatal(err)
	}
	// the same wrong key: three attempts reach the backend, the fourth is refused locally
	for range 6 {
		if _, err := conn.ProbeScope(ctx, dedicated(base, "wrong-2")); modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden {
			t.Fatal(err)
		}
	}
	if got := sent(); got != 3+3 {
		t.Fatalf("%d requests reached the backend", got)
	}
	// a new key gets one more try (the fourth failure), then the address is paused even for the right key
	if _, err := conn.ProbeScope(ctx, dedicated(base, "wrong-3")); modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden {
		t.Fatal(err)
	}
	_, err := conn.ProbeScope(ctx, dedicated(base, mgmtKey))
	if !errors.Is(err, connector.ErrAuthFailureLimit) || modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden {
		t.Fatalf("paused address: %v", err)
	}
	if got := sent(); got != 7 || fake.Bans() != 0 {
		t.Fatalf("%d requests, %d bans", got, fake.Bans())
	}
}
