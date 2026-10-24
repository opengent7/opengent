//go:build integration

package sub2api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api/sub2apitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// TestRealSub2APIDedicatedSmoke 是 dedicated 级别管理读取对真实 Sub2API 0.2.16 的冒烟（默认跳过；启动、合规确认与环境变量同
// TestRealSub2APISmoke）：准备步骤经管理接口建分组、上游账户（测试进程里的假服务）与推理 Key，以管理员会话生成 Admin API Key
// （POST /api/v1/admin/settings/admin-api-key/regenerate，只在测试准备中），再经推理 Key 调用一次 Messages。之后 connector 只用 Admin
// API Key（x-api-key）读：级别探测（分组存在、公开设置的 api_base_url）、该分组的账户、分组、管理员用量（这次调用的 X-Client-Request-ID
// 去掉 `client:` 前缀后出现在请求明细中，标准 / 实际费用分列）；不存在的分组为空身份；错误的 Admin Key 401 → management_forbidden。
func TestRealSub2APIDedicatedSmoke(t *testing.T) {
	raw := os.Getenv("OPENGENT_SUB2API_SMOKE_URL")
	if raw == "" {
		t.Skip("OPENGENT_SUB2API_SMOKE_URL is not set (real Sub2API smoke)")
	}
	listen := envOr("OPENGENT_SUB2API_SMOKE_UPSTREAM", "0.0.0.0:18432")
	upstreamURL := envOr("OPENGENT_SUB2API_SMOKE_UPSTREAM_URL", "http://host.docker.internal:18432")
	const upstreamKey = "sk-upstream-S2A-DED-SMOKE-FAKE"
	sub2apitest.New(t, sub2apitest.Options{InferenceKeys: []string{upstreamKey}, Models: []string{"upstream-claude"}, Addr: listen})
	base, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	env := smokeSetupFull(ctx, t, raw, upstreamURL, upstreamKey)
	adminKey := regenerateAdminKey(ctx, t, raw, env.token)
	conn := sub2api.New(connector.Options{})
	b := body(wire.Anthropic, false)
	meta, _ := meter.ReadRequestMeta(b)
	res, err := conn.Call(ctx, modelgateway.CallRequest{
		Upstream: modelgateway.Upstream{BaseURL: base, Protocol: wire.Anthropic, Model: "smoke-claude", Credential: modelgateway.Credential{Value: env.key}},
		Protocol: wire.Anthropic, Path: path(wire.Anthropic), Body: b, Meta: meta, RequestID: "lrq_DED_SMOKE", AttemptID: "lat_DED_SMOKE",
	}, httptest.NewRecorder())
	if err != nil || res.StatusCode != http.StatusOK || res.BackendTraceID == "" {
		t.Fatalf("inference call: %+v %v", res, err)
	}
	t.Logf("backend trace ID %s", res.BackendTraceID)
	target := modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierDedicated, Credential: modelgateway.Credential{Value: adminKey}, ScopeRef: env.group}

	id, err := conn.ProbeScope(ctx, target)
	t.Logf("probe: %+v", id)
	if err != nil || id.ID != env.group || !id.Privileged {
		t.Fatalf("probe %+v %v", id, err)
	}
	missing := target
	missing.ScopeRef = "999999"
	if id, err := conn.ProbeScope(ctx, missing); err != nil || id.ID != "" {
		t.Fatalf("missing group %+v %v", id, err)
	}
	accts, err := conn.ListAccounts(ctx, target)
	t.Logf("accounts: %+v", accts)
	if err != nil || len(accts.Accounts) != 1 || accts.Accounts[0].Provider != "anthropic" || !strings.Contains(accts.Accounts[0].Label, "***") ||
		len(accts.Warnings) != 0 {
		t.Fatalf("accounts %+v %v", accts, err)
	}
	rt, err := conn.ReadRoutes(ctx, target)
	t.Logf("routes: %+v", rt)
	if err != nil || len(rt.Groups) != 1 || !strings.HasPrefix(rt.Groups[0].Name, "og-smoke-") || rt.Groups[0].Ratio != "1" {
		t.Fatalf("routes %+v %v", rt, err)
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	var reqs modelgateway.BackendRequests
	// the usage record is written asynchronously after the reply
	for i := 0; i < 20; i++ {
		reqs, err = conn.ReadRequests(ctx, target, modelgateway.UsageRange{From: today.AddDate(0, 0, -1), To: today, RequestID: res.BackendTraceID})
		if err != nil || len(reqs.Requests) > 0 {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Logf("requests: %+v", reqs)
	if err != nil || len(reqs.Requests) != 1 || reqs.Requests[0].RequestID != res.BackendTraceID || reqs.Requests[0].Model == "" ||
		len(reqs.Requests[0].Costs) != 2 || reqs.Requests[0].AccountID != accts.Accounts[0].ID {
		t.Fatalf("requests %+v %v", reqs, err)
	}
	smokeReconcile(t, func(rr modelgateway.ReconcileRange) (modelgateway.BackendRequests, error) {
		return conn.ReadReconciliation(ctx, target, rr)
	}, res.BackendTraceID, true)
	out, _ := json.Marshal([]any{accts, rt, reqs})
	if strings.Contains(string(out), adminKey) || strings.Contains(string(out), env.key) || strings.Contains(string(out), "client:") {
		t.Fatalf("a key or the raw request ID reached the results: %s", out)
	}
	wrong := target
	wrong.Credential.Value = "admin-WRONG-DED-SMOKE"
	if _, err := conn.ListAccounts(ctx, wrong); modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden {
		t.Fatalf("wrong admin key: %v", err)
	}
}

// regenerateAdminKey creates the Admin API Key with the admin's session (test preparation only; the connector
// never reaches this endpoint).
func regenerateAdminKey(ctx context.Context, t *testing.T, base, token string) string {
	t.Helper()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/api/v1/admin/settings/admin-api-key/regenerate", //nolint:gosec
		bytes.NewReader([]byte("{}")))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // the smoke URL comes from the operator's environment
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var out struct {
		Code int `json:"code"`
		Data struct {
			Key string `json:"key"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &out) != nil || out.Code != 0 || out.Data.Key == "" {
		t.Fatalf("regenerate admin key: %d", resp.StatusCode)
	}
	return out.Data.Key
}
