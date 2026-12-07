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
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/conntest"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api/sub2apitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// 手动冒烟（默认跳过）：验证 inference 管理读取，启动与环境变量同 TestRealSub2APISmoke。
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
	b := conntest.RequestBody(wire.Anthropic, false)
	meta, _ := meter.ReadRequestMeta(b)
	if res, err := conn.Call(ctx, modelgateway.CallRequest{
		Upstream: modelgateway.Upstream{BaseURL: base, Protocol: wire.Anthropic, Model: "smoke-claude", Credential: modelgateway.Credential{Value: key}},
		Protocol: wire.Anthropic, Path: conntest.ProtocolPath(wire.Anthropic), Body: b, Meta: meta, RequestID: "lrq_MGMT_SMOKE", AttemptID: "lat_MGMT_SMOKE",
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
