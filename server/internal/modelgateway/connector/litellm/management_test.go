package litellm_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/litellm"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/litellm/litellmtest"
)

type fixedClock struct{ t time.Time }

func (f fixedClock) Now() time.Time { return f.t }

func TestLiteLLMManagementAllowlistAndNeverReachable(t *testing.T) {
	c := litellm.New(connector.Options{})
	for _, ep := range litellm.ManagementEndpoints {
		if !c.AllowedEndpoint(ep.Method, ep.Path) {
			t.Fatalf("expected allowed endpoint %s %s", ep.Method, ep.Path)
		}
	}
	for _, ep := range litellm.NeverReachable() {
		if c.AllowedEndpoint(ep.Method, ep.Path) {
			t.Fatalf("forbidden endpoint must never be allowed: %s %s", ep.Method, ep.Path)
		}
	}
}

func TestLiteLLMReadQuotaAndPricing(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	srv := litellmtest.New("sk-litellm-test")
	defer srv.Close()
	base, err := url.Parse(srv.URL + "/v1")
	if err != nil {
		t.Fatal(err)
	}
	c := litellm.New(connector.Options{
		Client: srv.Client(),
		Clock:  fixedClock{t: now},
	})
	target := modelgateway.ManagementTarget{
		BaseURL:    base,
		Tier:       modelgateway.TierInference,
		Credential: modelgateway.Credential{Value: "sk-litellm-test"},
	}

	quota, err := c.ReadQuota(context.Background(), target)
	if err != nil {
		t.Fatalf("ReadQuota: %v", err)
	}
	if quota.Scope != modelgateway.QuotaScopeKey || quota.Unit != modelgateway.UnitUSD {
		t.Fatalf("unexpected scope/unit: %+v", quota)
	}
	if quota.Unlimited || quota.Limit != "100" || quota.Used != "12.5" || quota.Remaining != "87.5" {
		t.Fatalf("unexpected quota numbers: %+v", quota)
	}
	if quota.KeyStatus != modelgateway.KeyStatusActive {
		t.Fatalf("KeyStatus=%q want active", quota.KeyStatus)
	}
	if len(quota.Warnings) != 0 || quota.BackendVersion != litellm.BackendVersion {
		t.Fatalf("unexpected meta: %+v", quota.ReportMeta)
	}
	if len(quota.Windows) != 1 || quota.Windows[0].Window != "30d" || quota.Windows[0].ResetAt == nil {
		t.Fatalf("unexpected windows: %+v", quota.Windows)
	}
	// Verify zero secret / metadata leakage in serialized result.
	rawQuota, _ := json.Marshal(quota)
	if strings.Contains(string(rawQuota), "secret") || strings.Contains(string(rawQuota), "must-drop") {
		t.Fatalf("quota leaked forbidden field: %s", rawQuota)
	}

	pricing, err := c.ReadPricing(context.Background(), target)
	if err != nil {
		t.Fatalf("ReadPricing: %v", err)
	}
	if pricing.BillingScope != "usd_per_million_tokens" || len(pricing.Models) != 2 {
		t.Fatalf("unexpected pricing: %+v", pricing)
	}
	// Sorted alphabetically: claude-sonnet-4-5, gpt-4o
	if pricing.Models[0].Model != "claude-sonnet-4-5" || pricing.Models[0].ModelRatio != "3" || pricing.Models[0].CompletionRatio != "5" {
		t.Fatalf("unexpected claude pricing: %+v", pricing.Models[0])
	}
	if pricing.Models[1].Model != "gpt-4o" || pricing.Models[1].ModelRatio != "2.5" || pricing.Models[1].CompletionRatio != "4" ||
		pricing.Models[1].CacheRatio != "0.5" || pricing.Models[1].CacheWriteRatio != "1.25" {
		t.Fatalf("unexpected gpt-4o pricing: %+v", pricing.Models[1])
	}
	rawPricing, _ := json.Marshal(pricing)
	if strings.Contains(string(rawPricing), "internal-upstream") || strings.Contains(string(rawPricing), "sk-upstream") {
		t.Fatalf("pricing leaked litellm_params: %s", rawPricing)
	}

	// Higher tiers must be rejected as unsupported because LiteLLM only declares TierInference.
	_, err = c.ReadQuota(context.Background(), modelgateway.ManagementTarget{
		BaseURL: base, Tier: modelgateway.TierDedicated, Credential: target.Credential,
	})
	if !errors.Is(err, modelgateway.ErrUnsupported) {
		t.Fatalf("dedicated tier ReadQuota got %v, want ErrUnsupported", err)
	}

	// Version mismatch produces WarningVersionMismatch without failing read.
	srv.SetVersion("v1.99.0")
	q2, err := c.ReadQuota(context.Background(), target)
	if err != nil {
		t.Fatalf("ReadQuota mismatch: %v", err)
	}
	if len(q2.Warnings) != 1 || q2.Warnings[0] != modelgateway.WarningVersionMismatch {
		t.Fatalf("expected version_mismatch warning, got %+v", q2.Warnings)
	}
}

func TestLiteLLMQuotaEdgeStates(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	srv := litellmtest.New("sk-litellm-test")
	defer srv.Close()
	base, _ := url.Parse(srv.URL)
	c := litellm.New(connector.Options{Client: srv.Client(), Clock: fixedClock{t: now}})
	target := modelgateway.ManagementTarget{
		BaseURL: base, Tier: modelgateway.TierInference, Credential: modelgateway.Credential{Value: "sk-litellm-test"},
	}

	t.Run("unlimited", func(t *testing.T) {
		srv.SetKeyInfo(map[string]any{"info": map[string]any{"spend": 3.25}})
		q, err := c.ReadQuota(context.Background(), target)
		if err != nil || !q.Unlimited || q.Used != "3.25" || q.KeyStatus != modelgateway.KeyStatusActive {
			t.Fatalf("got %+v err=%v", q, err)
		}
	})

	t.Run("exhausted", func(t *testing.T) {
		srv.SetKeyInfo(map[string]any{"info": map[string]any{"spend": 15.0, "max_budget": 10.0}})
		q, err := c.ReadQuota(context.Background(), target)
		if err != nil || q.Remaining != "0" || q.KeyStatus != modelgateway.KeyStatusExhausted {
			t.Fatalf("got %+v err=%v", q, err)
		}
	})

	t.Run("blocked", func(t *testing.T) {
		srv.SetKeyInfo(map[string]any{"info": map[string]any{"spend": 0, "max_budget": 10, "blocked": true}})
		q, err := c.ReadQuota(context.Background(), target)
		if err != nil || q.KeyStatus != modelgateway.KeyStatusDisabled {
			t.Fatalf("got %+v err=%v", q, err)
		}
	})

	t.Run("expired", func(t *testing.T) {
		srv.SetKeyInfo(map[string]any{"info": map[string]any{"spend": 0, "expires": "2026-12-01T00:00:00"}})
		q, err := c.ReadQuota(context.Background(), target)
		if err != nil || q.KeyStatus != modelgateway.KeyStatusExpired {
			t.Fatalf("got %+v err=%v", q, err)
		}
	})

	t.Run("malformed", func(t *testing.T) {
		srv.SetKeyInfo(map[string]any{"unexpected": true})
		_, err := c.ReadQuota(context.Background(), target)
		var me *modelgateway.Error
		if !errors.As(err, &me) || me.Class != modelgateway.ErrorUpstreamHTTP {
			t.Fatalf("got %v, want ErrorUpstreamHTTP", err)
		}
	})

	t.Run("upstream_500_classified", func(t *testing.T) {
		srv.SetFailStatus(litellm.KeyInfoPath, http.StatusInternalServerError)
		defer srv.SetFailStatus(litellm.KeyInfoPath, 0)
		_, err := c.ReadQuota(context.Background(), target)
		var me *modelgateway.Error
		if !errors.As(err, &me) || me.Class != modelgateway.ErrorUpstreamHTTP {
			t.Fatalf("got %v, want ErrorUpstreamHTTP", err)
		}
		if strings.Contains(err.Error(), "injected error secret detail") {
			t.Fatalf("error leaked upstream body: %v", err)
		}
	})

	t.Run("space_separated_offset_expires", func(t *testing.T) {
		srv.SetKeyInfo(map[string]any{"info": map[string]any{"spend": 1, "expires": "2026-12-01 08:30:00.123456+00:00"}})
		q, err := c.ReadQuota(context.Background(), target)
		if err != nil || q.KeyStatus != modelgateway.KeyStatusExpired || q.ExpiresAt == nil {
			t.Fatalf("expected expired status for space-separated offset timestamp, got %+v err=%v", q, err)
		}
	})

	t.Run("unparseable_expires_fails_closed", func(t *testing.T) {
		srv.SetKeyInfo(map[string]any{"info": map[string]any{"spend": 0, "expires": "not-a-timestamp"}})
		_, err := c.ReadQuota(context.Background(), target)
		var me *modelgateway.Error
		if !errors.As(err, &me) || me.Class != modelgateway.ErrorUpstreamHTTP {
			t.Fatalf("expected ErrorUpstreamHTTP for unparseable expires, got %v", err)
		}
	})

	t.Run("huge_exponent_rejected_without_amplification", func(t *testing.T) {
		srv.SetKeyInfo(map[string]any{"info": map[string]any{"spend": json.Number("1e999")}})
		_, err := c.ReadQuota(context.Background(), target)
		var me *modelgateway.Error
		if !errors.As(err, &me) || me.Class != modelgateway.ErrorUpstreamHTTP {
			t.Fatalf("expected ErrorUpstreamHTTP for 1e999 spend, got %v", err)
		}
	})

	t.Run("pricing_bounds_truncation_and_negative_rejection", func(t *testing.T) {
		// Huge exponent in pricing is rejected.
		srv.SetModelInfo(map[string]any{
			"data": []map[string]any{{
				"model_name": "evil",
				"model_info": map[string]any{
					"input_cost_per_token":  json.Number("1e-999"),
					"output_cost_per_token": json.Number("1e999"),
				},
			}},
		})
		if _, err := c.ReadPricing(context.Background(), target); err == nil {
			t.Fatal("expected error for extreme exponent pricing")
		}

		// Negative cost is rejected.
		srv.SetModelInfo(map[string]any{
			"data": []map[string]any{{
				"model_name": "neg",
				"model_info": map[string]any{
					"input_cost_per_token":  -0.000001,
					"output_cost_per_token": 0.000005,
				},
			}},
		})
		if _, err := c.ReadPricing(context.Background(), target); err == nil {
			t.Fatal("expected error for negative cost")
		}

		// Zero-input + positive-output, omitted-input + output=0 (must not nil-panic), and zero-input + paid-cache
		// models are skipped rather than crashing or falsely reporting as free ($0).
		srv.SetModelInfo(map[string]any{
			"data": []map[string]any{
				{
					"model_name": "output-only-paid",
					"model_info": map[string]any{
						"input_cost_per_token":  0,
						"output_cost_per_token": 0.00001,
					},
				},
				{
					"model_name": "free-output-only-omitted-input",
					"model_info": map[string]any{
						"output_cost_per_token": 0,
					},
				},
				{
					"model_name": "free-output-only-null-input",
					"model_info": map[string]any{
						"input_cost_per_token":  nil,
						"output_cost_per_token": 0,
					},
				},
				{
					"model_name": "paid-cache-read-free-input",
					"model_info": map[string]any{
						"input_cost_per_token":        0,
						"output_cost_per_token":       0,
						"cache_read_input_token_cost": 0.000001,
					},
				},
				{
					"model_name": "paid-cache-write-free-input",
					"model_info": map[string]any{
						"input_cost_per_token":            0,
						"output_cost_per_token":           0,
						"cache_creation_input_token_cost": 0.000005,
					},
				},
				{
					"model_name": "truly-free",
					"model_info": map[string]any{
						"input_cost_per_token":  0,
						"output_cost_per_token": 0,
					},
				},
			},
		})
		pr, err := c.ReadPricing(context.Background(), target)
		if err != nil {
			t.Fatalf("ReadPricing: %v", err)
		}
		if len(pr.Models) != 1 || pr.Models[0].Model != "truly-free" || pr.Models[0].ModelRatio != "0" {
			t.Fatalf("expected only truly-free model, got %+v", pr.Models)
		}

		// >MaxPricedModels truncates early and sets ModelsTruncated=true.
		many := make([]map[string]any, 0, modelgateway.MaxPricedModels+25)
		for i := range modelgateway.MaxPricedModels + 25 {
			many = append(many, map[string]any{
				"model_name": "m-" + string(rune('a'+i%26)) + "-" + time.Unix(int64(i), 0).UTC().Format("150405") + "-" + strings.Repeat("x", 2),
				"model_info": map[string]any{"input_cost_per_token": 0.000001, "output_cost_per_token": 0.000002},
			})
		}
		srv.SetModelInfo(map[string]any{"data": many})
		prMany, err := c.ReadPricing(context.Background(), target)
		if err != nil {
			t.Fatalf("ReadPricing many: %v", err)
		}
		if len(prMany.Models) != modelgateway.MaxPricedModels || !prMany.ModelsTruncated {
			t.Fatalf("expected %d truncated models, got %d truncated=%v", modelgateway.MaxPricedModels, len(prMany.Models), prMany.ModelsTruncated)
		}
	})
}
