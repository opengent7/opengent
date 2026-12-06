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
}
