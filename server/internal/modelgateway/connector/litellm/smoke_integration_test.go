//go:build integration

package litellm_test

import (
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/litellm"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestRealLiteLLMSmoke(t *testing.T) {
	raw := os.Getenv("OPENGENT_LITELLM_SMOKE_URL")
	key := os.Getenv("OPENGENT_LITELLM_SMOKE_KEY")
	if raw == "" || key == "" {
		t.Skip("OPENGENT_LITELLM_SMOKE_URL / OPENGENT_LITELLM_SMOKE_KEY are not set (real LiteLLM smoke)")
	}
	listen := os.Getenv("OPENGENT_LITELLM_SMOKE_UPSTREAM")
	if listen == "" {
		listen = "0.0.0.0:18438"
	}
	const upstreamKey = "sk-upstreamLITELLMSMOKEFAKE"
	upstream := newapitest.New(t, newapitest.Options{
		Tokens: []string{strings.TrimPrefix(upstreamKey, "sk-")},
		Models: []string{"upstream-gpt", "upstream-claude"},
		Addr:   listen,
	})
	base, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	conn := litellm.New(connector.Options{})

	if err := conn.ValidateConnection(ctx, modelgateway.Upstream{BaseURL: base, Credential: modelgateway.Credential{Value: key}}); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if err := conn.ValidateConnection(ctx, modelgateway.Upstream{BaseURL: base, Credential: modelgateway.Credential{Value: "sk-litellm-WRONG"}}); modelgateway.Classify(err) != modelgateway.ErrorAuth {
		t.Fatalf("wrong key: %v", err)
	}
	models, err := conn.ListModels(ctx, modelgateway.Upstream{BaseURL: base, Credential: modelgateway.Credential{Value: key}})
	if err != nil || len(models) == 0 {
		t.Fatalf("list models: %+v %v", models, err)
	}

	cases := []struct {
		proto wire.Protocol
		model string
	}{
		{wire.Chat, "smoke-gpt"},
		{wire.Anthropic, "smoke-claude"},
	}
	for _, tc := range cases {
		for _, stream := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s stream=%v", tc.proto, stream), func(t *testing.T) {
				upstream.Reset()
				b := conntest.RequestBody(tc.proto, stream)
				meta, _ := meter.ReadRequestMeta(b)
				w := httptest.NewRecorder()
				res, err := conn.Call(ctx, modelgateway.CallRequest{
					Upstream: modelgateway.Upstream{BaseURL: base, Protocol: tc.proto, Model: tc.model, Credential: modelgateway.Credential{Value: key}},
					Protocol: tc.proto, Path: conntest.ProtocolPath(tc.proto), Body: b, Meta: meta, RequestID: "lrq_SMOKE", AttemptID: "lat_SMOKE",
				}, w)
				if err != nil || res.StatusCode != http.StatusOK || !strings.Contains(w.Body.String(), "SECRET_ANSWER_TEXT") {
					t.Fatalf("call: %+v %v\n%s", res, err, w.Body.String())
				}
				t.Logf("usage %+v complete=%v trace=%q", res.Usage, res.Complete, res.BackendTraceID)
				if len(upstream.Requests()) == 0 {
					t.Fatal("LiteLLM did not call its upstream")
				}
			})
		}
	}

	target := modelgateway.ManagementTarget{
		BaseURL: base, Tier: modelgateway.TierInference, Credential: modelgateway.Credential{Value: key},
	}
	quota, err := conn.ReadQuota(ctx, target)
	if err != nil {
		t.Fatalf("quota: %v", err)
	}
	t.Logf("quota: scope=%s unit=%s limit=%q used=%q remaining=%q version=%q warnings=%v",
		quota.Scope, quota.Unit, quota.Limit, quota.Used, quota.Remaining, quota.BackendVersion, quota.Warnings)
	if quota.Scope != modelgateway.QuotaScopeKey || quota.Unit != modelgateway.UnitUSD {
		t.Fatalf("unexpected quota: %+v", quota)
	}

	pricing, err := conn.ReadPricing(ctx, target)
	if err != nil || len(pricing.Models) == 0 {
		t.Fatalf("pricing: %+v %v", pricing, err)
	}
	t.Logf("pricing: version=%q warnings=%v models=%d", pricing.BackendVersion, pricing.Warnings, len(pricing.Models))
	if pricing.BackendVersion != "" && len(pricing.Warnings) != 0 {
		t.Fatalf("unexpected version warnings: %+v (version=%q)", pricing.Warnings, pricing.BackendVersion)
	}
	rawOut, _ := json.Marshal([]any{quota, pricing})
	if strings.Contains(string(rawOut), upstreamKey) || strings.Contains(string(rawOut), key) {
		t.Fatalf("management response leaked secret: %s", rawOut)
	}
}
