//go:build integration

package newapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// TestRealNewAPIManagementSmoke 是管理读取对真实 New API v1.0.0-rc.44 的冒烟（inference、self 与 dedicated 三个级别）（默认跳过，启动方式同 TestRealNewAPISmoke，
// OPENGENT_NEWAPI_SMOKE_URL；self 级别另用 OPENGENT_NEWAPI_SMOKE_UPSTREAM / _UPSTREAM_URL 的假渠道上游）。
//
// inference 级别：测试经控制台接口建两个推理令牌——额度 5000 点、名称带 SECRET_ 标记的有限令牌与无限令牌——再由 connector 只用推理令牌读
// GET /api/usage/token/。核对：额度数字、无限额度、过期时间、X-New-Api-Version 报告的版本与锁定版本一致（没有警告）、令牌名称不在结果中；
// 被删除的令牌 401 → management_forbidden。
//
// self 级别（PR E.4，按方案的做法）：root 建一个渠道（上游是测试进程里的假服务）与一个普通用户并给它额度；该用户登录控制台（会话），
// 建自己的推理令牌并经 connector 调用一次（采集 X-Oneapi-Request-Id），再以密码做 POST /api/verify 安全验证、带 X-Security-Proof 创建
// 只有个人 scope（profile、usage、api_key、wallet）的 PAT；root 同样创建一个 PAT。核对：级别探测读到普通用户的 ID 与用户名、root 的 PAT 为
// 特权；钱包额度；用量中有这次调用（按 request_id 筛选到同一条，即 backend_trace_id）；分组与模型；价格（定价页关闭时 unsupported）；
// 结果中没有日志正文、IP、用户名与 SECRET_ 标记；错误的 PAT → management_forbidden。
func TestRealNewAPIManagementSmoke(t *testing.T) {
	raw := os.Getenv("OPENGENT_NEWAPI_SMOKE_URL")
	if raw == "" {
		t.Skip("OPENGENT_NEWAPI_SMOKE_URL is not set (real New API smoke)")
	}
	base, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	wait, _ := time.ParseDuration(os.Getenv("OPENGENT_NEWAPI_SMOKE_DATA_WAIT"))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute+wait)
	defer cancel()
	admin := newAPIAdmin(ctx, t, raw)
	suffix := fmt.Sprint(time.Now().UnixNano())
	expires := time.Now().Add(72 * time.Hour).Unix()
	limited := "SECRET_og-mgmt-limited-" + suffix
	admin.do(ctx, t, http.MethodPost, "/api/token/", map[string]any{"name": limited, "remain_quota": 5000, "expired_time": expires})
	unlimited := "og-mgmt-unlimited-" + suffix
	admin.do(ctx, t, http.MethodPost, "/api/token/", map[string]any{"name": unlimited, "unlimited_quota": true, "expired_time": -1})
	var list struct {
		Data struct {
			Items []struct {
				ID   int    `json:"id"`
				Name string `json:"name"`
			} `json:"items"`
		} `json:"data"`
	}
	_ = json.Unmarshal(admin.do(ctx, t, http.MethodGet, "/api/token/?p=1&page_size=100", nil), &list)
	reveal := func(name string) (int, string) {
		for _, it := range list.Data.Items {
			if it.Name == name {
				var k struct {
					Data struct {
						Key string `json:"key"`
					} `json:"data"`
				}
				_ = json.Unmarshal(admin.do(ctx, t, http.MethodPost, fmt.Sprintf("/api/token/%d/key", it.ID), nil), &k)
				return it.ID, "sk-" + k.Data.Key
			}
		}
		t.Fatalf("token %q not found", name)
		return 0, ""
	}
	limitedID, limitedKey := reveal(limited)
	_, unlimitedKey := reveal(unlimited)

	conn := newapi.New(connector.Options{})
	target := func(key string) modelgateway.ManagementTarget {
		return modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierInference, Credential: modelgateway.Credential{Value: key}}
	}
	q, err := conn.ReadQuota(ctx, target(limitedKey))
	if err != nil {
		t.Fatalf("limited token: %v", err)
	}
	t.Logf("limited token quota: %+v", q)
	if q.Scope != "token" || q.Unit != "quota_points" || q.Unlimited || q.Limit != "5000" || q.Remaining != "5000" || q.Used != "0" ||
		q.ExpiresAt == nil || q.ExpiresAt.Unix() != expires {
		t.Fatalf("limited token quota %+v", q)
	}
	if len(q.Warnings) != 0 {
		t.Errorf("New API reported version %q (locked %s)", q.BackendVersion, newapi.BackendVersion)
	}
	q, err = conn.ReadQuota(ctx, target(unlimitedKey))
	if err != nil || !q.Unlimited || q.Limit != "" || q.ExpiresAt != nil {
		t.Fatalf("unlimited token: %+v %v", q, err)
	}
	t.Logf("unlimited token quota: %+v", q)
	out, _ := json.Marshal(q)
	if strings.Contains(string(out), "SECRET_") || strings.Contains(string(out), "og-mgmt") {
		t.Fatalf("the token name reached the result: %s", out)
	}
	admin.do(ctx, t, http.MethodDelete, fmt.Sprintf("/api/token/%d", limitedID), nil)
	if _, err := conn.ReadQuota(ctx, target(limitedKey)); modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden {
		t.Fatalf("deleted token: %v", err)
	}

	t.Run("self tier", func(t *testing.T) { newAPISelfTierSmoke(ctx, t, raw, base, admin, suffix) })
}

// newAPISelfTierSmoke is the self-tier part of TestRealNewAPIManagementSmoke.
func newAPISelfTierSmoke(ctx context.Context, t *testing.T, raw string, base *url.URL, admin *newAPIConsole, suffix string) {
	const upstreamKey, model = "sk-upstreamSELFFAKE", "og-mgmt-gpt"
	newapitest.New(t, newapitest.Options{
		Tokens: []string{upstreamKey}, Models: []string{model}, Addr: envOr("OPENGENT_NEWAPI_SMOKE_UPSTREAM", "0.0.0.0:18432"),
	})
	admin.do(ctx, t, http.MethodPost, "/api/channel/", map[string]any{"mode": "single", "channel": map[string]any{
		"type": 1, "name": "og-mgmt-gpt-" + suffix, "key": upstreamKey, "models": model, "group": "default",
		"base_url": envOr("OPENGENT_NEWAPI_SMOKE_UPSTREAM_URL", "http://host.docker.internal:18432"),
	}})
	// a common user dedicated to this connection, with a wallet
	username, password := "ogself"+suffix[len(suffix)-8:], "OgSelfFake123!"
	admin.do(ctx, t, http.MethodPost, "/api/user/", map[string]any{"username": username, "password": password, "display_name": "SECRET_DISPLAY"})
	user := newAPILogin(ctx, t, raw, username, password)
	admin.do(ctx, t, http.MethodPost, "/api/user/manage", map[string]any{"id": user.userID, "action": "add_quota", "mode": "add", "value": 5000000})

	// the user's inference token and one call through the connector: New API's request ID is the trace ID
	tokenName := "og-self-" + suffix[len(suffix)-6:]
	user.do(ctx, t, http.MethodPost, "/api/token/", map[string]any{"name": tokenName, "unlimited_quota": true, "expired_time": -1})
	var list struct {
		Data struct {
			Items []struct {
				ID   int    `json:"id"`
				Name string `json:"name"`
			} `json:"items"`
		} `json:"data"`
	}
	_ = json.Unmarshal(user.do(ctx, t, http.MethodGet, "/api/token/?p=1&page_size=100", nil), &list)
	var inference string
	for _, it := range list.Data.Items {
		if it.Name == tokenName {
			var k struct {
				Data struct {
					Key string `json:"key"`
				} `json:"data"`
			}
			_ = json.Unmarshal(user.do(ctx, t, http.MethodPost, fmt.Sprintf("/api/token/%d/key", it.ID), nil), &k)
			inference = "sk-" + k.Data.Key
		}
	}
	if inference == "sk-" || inference == "" {
		t.Fatal("the user's inference token was not found")
	}
	conn := newapi.New(connector.Options{})
	b := body(wire.Chat, false)
	meta, _ := meter.ReadRequestMeta(b)
	w := httptest.NewRecorder()
	res, err := conn.Call(ctx, modelgateway.CallRequest{
		Upstream: modelgateway.Upstream{BaseURL: base, Protocol: wire.Chat, Model: model, Credential: modelgateway.Credential{Value: inference}},
		Protocol: wire.Chat, Path: path(wire.Chat), Body: b, Meta: meta, RequestID: "lrq_SELFSMOKE", AttemptID: "lat_SELFSMOKE",
	}, w)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("inference call: %+v %v\n%s", res, err, w.Body.String())
	}
	if res.BackendTraceID == "" {
		t.Fatal("no X-Oneapi-Request-Id on the reply")
	}
	t.Logf("inference call: backend trace ID %s, usage %+v", res.BackendTraceID, res.Usage)

	// personal access tokens created the way the console does
	personal := []string{"api_key:read", "profile:read", "usage:read", "wallet:read"}
	selfPAT := user.createPAT(ctx, t, password, "og-self-pat", personal)
	rootPAT := admin.createPAT(ctx, t, newAPIAdminPassword(), "og-root-pat", []string{"profile:read"})
	self := modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierSelf, Credential: modelgateway.Credential{Value: selfPAT}, ScopeRef: fmt.Sprint(user.userID)}
	var results []any

	id, err := conn.ProbeScope(ctx, self)
	if err != nil || id.ID != fmt.Sprint(user.userID) || id.Name != username || id.Privileged {
		t.Fatalf("probe with the user's PAT: %+v %v", id, err)
	}
	t.Logf("scope probe: user %s (%s), privileged=%v", id.ID, id.Name, id.Privileged)
	rootTarget := self
	rootTarget.Credential.Value = rootPAT
	if rid, err := conn.ProbeScope(ctx, rootTarget); err != nil || !rid.Privileged {
		t.Fatalf("probe with root's PAT: %+v %v", rid, err)
	}
	wrong := self
	wrong.Credential.Value = "nap_" + strings.Repeat("x", 43)
	if _, err := conn.ProbeScope(ctx, wrong); modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden {
		t.Fatalf("wrong PAT: %v", err)
	}

	wallet, err := conn.ReadUserQuota(ctx, self)
	if err != nil || wallet.Scope != "balance" || wallet.Remaining == "" || wallet.Remaining == "0" || len(wallet.Warnings) != 0 {
		t.Fatalf("wallet: %+v %v", wallet, err)
	}
	t.Logf("wallet: remaining %s used %s (quota points), version %s", wallet.Remaining, wallet.Used, wallet.BackendVersion)
	results = append(results, wallet)

	today := time.Now().UTC()
	r := modelgateway.UsageRange{From: today.AddDate(0, 0, -1), To: today}
	u, err := conn.ReadUsage(ctx, self, r)
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	results = append(results, u)
	t.Logf("usage: totals %+v, %d days, %d models, %d requests (truncated %v)", u.Totals, len(u.Daily), len(u.Models), len(u.Requests), u.RequestsTruncated)
	if len(u.Requests) == 0 {
		t.Fatal("the call is not in the user's log")
	}
	r.RequestID = res.BackendTraceID
	u, err = conn.ReadUsage(ctx, self, r)
	if err != nil || len(u.Requests) != 1 || u.Requests[0].RequestID != res.BackendTraceID || u.Requests[0].Model != model ||
		u.Requests[0].PromptTokens == 0 {
		t.Fatalf("usage by the trace ID: %+v %v", u.Requests, err)
	}
	t.Logf("reconciled request: %+v", u.Requests[0])
	smokeReconcile(t, func(rr modelgateway.ReconcileRange) (modelgateway.BackendRequests, error) {
		return conn.ReadReconciliation(ctx, self, rr)
	}, res.BackendTraceID, false)

	// New API writes the hourly aggregates (/api/data/self) every DataExportInterval minutes (default 5): with
	// OPENGENT_NEWAPI_SMOKE_DATA_WAIT (a duration) the smoke waits for the call to show up in them
	if wait, _ := time.ParseDuration(os.Getenv("OPENGENT_NEWAPI_SMOKE_DATA_WAIT")); wait > 0 {
		r.RequestID = ""
		deadline := time.Now().Add(wait)
		for {
			u, err = conn.ReadUsage(ctx, self, r)
			if err != nil {
				t.Fatalf("usage: %v", err)
			}
			if u.Totals[0].Requests > 0 || time.Now().After(deadline) {
				break
			}
			time.Sleep(15 * time.Second)
		}
		if u.Totals[0].Requests == 0 || len(u.Daily) == 0 || len(u.Models) == 0 || u.Models[0].Model != model {
			t.Fatalf("the aggregates never showed the call: %+v", u)
		}
		t.Logf("aggregates: totals %+v, daily %+v, models %+v", u.Totals, u.Daily, u.Models)
		results = append(results, u)
	}

	routes, err := conn.ReadRoutes(ctx, self)
	if err != nil || !slices.ContainsFunc(routes.Groups, func(g modelgateway.RouteGroup) bool { return g.Name == "default" }) ||
		!slices.Contains(routes.Models, model) {
		t.Fatalf("routes: %+v %v", routes, err)
	}
	t.Logf("routes: groups %+v, %d models", routes.Groups, len(routes.Models))
	results = append(results, routes)

	pricing, err := conn.ReadPricing(ctx, self)
	switch {
	case modelgateway.Classify(err) == modelgateway.ErrorUnsupported:
		t.Log("pricing: the pricing page is off for common users (unsupported)")
	case err != nil:
		t.Fatalf("pricing: %v", err)
	default:
		t.Logf("pricing: %d multipliers, %d models", len(pricing.Multipliers), len(pricing.Models))
		results = append(results, pricing)
	}

	// a PAT lacking usage:read: the usage read is refused (403), the routes read works
	narrow := user.createPAT(ctx, t, password, "og-self-narrow", []string{"profile:read"})
	narrowTarget := self
	narrowTarget.Credential.Value = narrow
	if _, err := conn.ReadUsage(ctx, narrowTarget, r); modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden {
		t.Fatalf("usage without usage:read: %v", err)
	}
	if _, err := conn.ReadRoutes(ctx, narrowTarget); err != nil {
		t.Fatalf("routes with profile:read: %v", err)
	}

	out, _ := json.Marshal(results)
	for _, leak := range []string{"SECRET_", username, tokenName, selfPAT, rootPAT, `"content"`, `"other"`, `"ip"`, `"username"`} {
		if strings.Contains(string(out), leak) {
			t.Fatalf("%q reached the results: %s", leak, out)
		}
	}
	t.Run("dedicated tier", func(t *testing.T) {
		newAPIDedicatedTierSmoke(ctx, t, base, admin, selfPAT, res.BackendTraceID, model, []string{"SECRET_", username, tokenName, selfPAT, suffix})
	})
}

// newAPIDedicatedTierSmoke is the dedicated-tier part of TestRealNewAPIManagementSmoke (PR E.5 against the real
// backend): root's PAT with the administrator scopes the connector needs reads every channel (masked), every group
// and enabled model, every user's usage and logs, and the reconciliation records, where the self-tier call shows up;
// the common user's PAT is refused on the admin endpoints. Nothing identifying (user names, token names, PATs, the
// channel name) reaches the results.
func newAPIDedicatedTierSmoke(ctx context.Context, t *testing.T, base *url.URL, admin *newAPIConsole, userPAT, trace, model string, leaks []string) {
	conn := newapi.New(connector.Options{})
	pat := admin.createPAT(ctx, t, newAPIAdminPassword(), "og-dedicated-pat", []string{"profile:read", "channel:read", "group:read", "log:read"})
	ded := modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierDedicated, Credential: modelgateway.Credential{Value: pat}}
	var results []any

	id, err := conn.ProbeScope(ctx, ded)
	if err != nil || id.ID == "" || !id.Privileged {
		t.Fatalf("probe with root's PAT: %+v %v", id, err)
	}
	t.Logf("scope probe: user %s privileged=%v backend address %q", id.ID, id.Privileged, id.BackendAddress)

	accts, err := conn.ListAccounts(ctx, ded)
	if err != nil || len(accts.Accounts) == 0 || len(accts.Warnings) != 0 ||
		!slices.ContainsFunc(accts.Accounts, func(a modelgateway.BackendAccount) bool {
			return a.Provider == "openai" && a.Status == modelgateway.AccountStatusActive && slices.Contains(a.Groups, "default")
		}) {
		t.Fatalf("accounts: %+v %v", accts, err)
	}
	t.Logf("accounts: %d channels, first %+v", len(accts.Accounts), accts.Accounts[0])
	results = append(results, accts)

	routes, err := conn.ReadRoutes(ctx, ded)
	if err != nil || !slices.ContainsFunc(routes.Groups, func(g modelgateway.RouteGroup) bool { return g.Name == "default" }) ||
		!slices.Contains(routes.Models, model) {
		t.Fatalf("routes: %+v %v", routes, err)
	}
	t.Logf("routes: groups %+v, %d models", routes.Groups, len(routes.Models))
	results = append(results, routes)

	today := time.Now().UTC()
	u, err := conn.ReadUsage(ctx, ded, modelgateway.UsageRange{From: today.AddDate(0, 0, -1), To: today})
	if err != nil || !slices.ContainsFunc(u.Requests, func(r modelgateway.UsageRequest) bool { return r.RequestID == trace }) {
		t.Fatalf("every user's usage does not show the call %s: %d requests, %v", trace, len(u.Requests), err)
	}
	t.Logf("usage: totals %+v, %d requests", u.Totals, len(u.Requests))
	results = append(results, u)
	smokeReconcile(t, func(rr modelgateway.ReconcileRange) (modelgateway.BackendRequests, error) {
		return conn.ReadReconciliation(ctx, ded, rr)
	}, trace, false)

	// the common user's PAT on the admin endpoints
	common := ded
	common.Credential.Value = userPAT
	if _, err := conn.ListAccounts(ctx, common); modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden {
		t.Fatalf("channels with a common user's PAT: %v", err)
	}

	out, _ := json.Marshal(results)
	for _, leak := range append(leaks, pat) {
		if strings.Contains(string(out), leak) {
			t.Fatalf("%q reached the results: %s", leak, out)
		}
	}
}
