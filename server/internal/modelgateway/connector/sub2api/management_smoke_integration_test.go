//go:build integration

package sub2api_test

import (
	"context"
	"encoding/json"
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

// TestRealSub2APIManagementSmoke 是 inference 级别管理读取对真实 Sub2API 0.2.16 的冒烟（默认跳过；启动、合规确认与环境变量同
// TestRealSub2APISmoke）：准备步骤经管理接口建分组、上游账户（测试进程里的假服务）与推理 Key，再经推理 Key 调用一次 Messages 产生用量；之后 connector
// 只用推理 Key 读 GET /v1/usage（额度 / 用量）与 GET /v1/sub2api/billing（倍率），版本取自公开设置。核对结果的形状、费用口径分列、
// 版本与锁定版本一致、分组名不在结果中；错误 Key 401 → management_forbidden。
func TestRealSub2APIManagementSmoke(t *testing.T) {
	raw := os.Getenv("OPENGENT_SUB2API_SMOKE_URL")
	if raw == "" {
		t.Skip("OPENGENT_SUB2API_SMOKE_URL is not set (real Sub2API smoke)")
	}
	listen := envOr("OPENGENT_SUB2API_SMOKE_UPSTREAM", "0.0.0.0:18432")
	upstreamURL := envOr("OPENGENT_SUB2API_SMOKE_UPSTREAM_URL", "http://host.docker.internal:18432")
	const upstreamKey = "sk-upstream-S2A-SMOKE-FAKE"
	sub2apitest.New(t, sub2apitest.Options{InferenceKeys: []string{upstreamKey}, Models: []string{"upstream-claude"}, Addr: listen})
	base, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	key := smokeSetup(ctx, t, raw, upstreamURL, upstreamKey)
	conn := sub2api.New(connector.Options{})
	target := modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierInference, Credential: modelgateway.Credential{Value: key}}
	// one inference call through Sub2API so that the usage read has something to report
	b := body(wire.Anthropic, false)
	meta, _ := meter.ReadRequestMeta(b)
	if res, err := conn.Call(ctx, modelgateway.CallRequest{
		Upstream: modelgateway.Upstream{BaseURL: base, Protocol: wire.Anthropic, Model: "smoke-claude", Credential: modelgateway.Credential{Value: key}},
		Protocol: wire.Anthropic, Path: path(wire.Anthropic), Body: b, Meta: meta, RequestID: "lrq_MGMT_SMOKE", AttemptID: "lat_MGMT_SMOKE",
	}, httptest.NewRecorder()); err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("inference call: %+v %v", res, err)
	}

	q, err := conn.ReadQuota(ctx, target)
	if err != nil {
		t.Fatalf("quota: %v", err)
	}
	t.Logf("quota: %+v", q)
	if q.Unit != "usd" || q.Source != "backend_reported" || (q.Scope != "balance" && q.Scope != "subscription" && q.Scope != "key") {
		t.Fatalf("quota %+v", q)
	}
	if len(q.Warnings) != 0 {
		t.Errorf("Sub2API reported version %q (locked %s)", q.BackendVersion, sub2api.BackendVersion)
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	// the usage record is written after the reply and the per-key statistics may be cached for a while: poll
	var u modelgateway.BackendUsage
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(3 * time.Second) {
		if u, err = conn.ReadUsage(ctx, target, modelgateway.UsageRange{From: today.AddDate(0, 0, -6), To: today}); err != nil {
			t.Fatalf("usage: %v", err)
		}
		if (len(u.Totals) == 2 && u.Totals[0].Requests >= 1 && len(u.Models) >= 1) || time.Now().After(deadline) {
			break
		}
	}
	t.Logf("usage: totals %+v, %d days, models %+v", u.Totals, len(u.Daily), u.Models)
	if u.Unit != "usd" || len(u.Totals) != 2 || u.Totals[0].Requests < 1 || len(u.Daily) < 1 || len(u.Models) < 1 {
		t.Fatalf("usage %+v", u)
	}
	p, err := conn.ReadPricing(ctx, target)
	if err != nil {
		t.Fatalf("pricing: %v", err)
	}
	t.Logf("pricing: %+v", p)
	if p.BillingScope == "" || len(p.Multipliers) == 0 {
		t.Fatalf("pricing %+v", p)
	}
	out, _ := json.Marshal([]any{q, u, p})
	if strings.Contains(string(out), "og-smoke-") || strings.Contains(string(out), key) {
		t.Fatalf("a group name or the key reached the results: %s", out)
	}
	wrong := target
	wrong.Credential.Value = "sk-s2a-WRONG-MGMT"
	if _, err := conn.ReadQuota(ctx, wrong); modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden {
		t.Fatalf("wrong key: %v", err)
	}
}
