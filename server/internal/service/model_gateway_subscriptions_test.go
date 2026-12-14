package service

import (
	"context"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestToRouteAccountQuota(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	reset5h := now.Add(3 * time.Hour)
	reset7d := now.Add(5 * 24 * time.Hour)

	if _, ok := toRouteAccountQuota(nil); ok {
		t.Fatal("nil snapshot should return ok=false")
	}

	snap := &domain.SubscriptionQuotaSnapshot{
		PlanType:   "plus",
		ObservedAt: now.Format(time.RFC3339),
		Windows: []domain.SubscriptionQuotaWindow{
			{Name: "5h", UsedPercent: 40, WindowSeconds: 5 * 3600, ResetsAt: reset5h.Format(time.RFC3339)},
			{Name: "7d", UsedPercent: 60, WindowSeconds: 7 * 86400, ResetsAt: reset7d.Format(time.RFC3339)},
			{Name: "review", UsedPercent: 95, WindowSeconds: 86400, Aside: true},
		},
	}
	q, ok := toRouteAccountQuota(snap)
	if !ok || !q.Known || !q.IsSubscription || !q.FreeQuota {
		t.Fatalf("unexpected quota metadata: %+v ok=%v", q, ok)
	}
	// Should ignore Aside=true and prefer the longer budget window (7d, 60% used) when 5h is not saturated.
	if q.UsedPercent != 60 || !q.ResetsAt.Equal(reset7d) {
		t.Fatalf("UsedPercent=%v ResetsAt=%v, want 60 / %v", q.UsedPercent, q.ResetsAt, reset7d)
	}

	// Unlimited-only snapshot yields Known=true, UsedPercent=0.
	unlim := &domain.SubscriptionQuotaSnapshot{
		Windows: []domain.SubscriptionQuotaWindow{
			{Name: "chat", UsedPercent: 0, Unlimited: true},
		},
	}
	uq, ok := toRouteAccountQuota(unlim)
	if !ok || !uq.Known || uq.UsedPercent != 0 || !uq.IsSubscription {
		t.Fatalf("unlimited quota = %+v ok=%v", uq, ok)
	}

	// Saturated 5h window (100%) overrides unsaturated 7d window.
	saturated := &domain.SubscriptionQuotaSnapshot{
		Windows: []domain.SubscriptionQuotaWindow{
			{Name: "5h", UsedPercent: 100, WindowSeconds: 5 * 3600, ResetsAt: reset5h.Format(time.RFC3339)},
			{Name: "7d", UsedPercent: 30, WindowSeconds: 7 * 86400, ResetsAt: reset7d.Format(time.RFC3339)},
		},
	}
	sq, ok := toRouteAccountQuota(saturated)
	if !ok || sq.UsedPercent != 100 || !sq.ResetsAt.Equal(reset5h) {
		t.Fatalf("saturated quota = %+v ok=%v", sq, ok)
	}
}

func TestSubscriptionCredentialLast4(t *testing.T) {
	cg := `{"access_token":"eyJhbGciOiJub25lIn0.aaaa.bbbb","refresh_token":"rt_secret_9876"}`
	if got := subscriptionCredentialLast4(domain.UpstreamChatGPT, cg); got != "9876" {
		t.Fatalf("chatgpt last4 = %q, want 9876", got)
	}
	cp := `{"github_token":"ghu_example_token_wxyz","login":"octocat"}`
	if got := subscriptionCredentialLast4(domain.UpstreamCopilot, cp); got != "wxyz" {
		t.Fatalf("copilot last4 = %q, want wxyz", got)
	}
	if got := subscriptionCredentialLast4(domain.UpstreamChatGPT, ""); got != "" {
		t.Fatalf("empty last4 = %q, want empty", got)
	}
	if got := subscriptionCredentialLast4(domain.UpstreamChatGPT, "not-json"); got != "json" {
		t.Fatalf("fallback last4 = %q, want json", got)
	}
}

func TestNewGatewaySubscriptionSigninRedactsTerminalStates(t *testing.T) {
	waiting := sqlc.ModelGatewaySubscriptionSignin{
		ID:           "mgs_1",
		Status:       domain.SigninStatusWaiting,
		UserCode:     "ABCD-1234",
		AuthorizeUrl: "https://auth.openai.com/oauth/authorize?state=xyz",
	}
	wView := newGatewaySubscriptionSignin(waiting)
	if wView.UserCode != "ABCD-1234" || wView.AuthorizeURL == "" {
		t.Fatalf("waiting view should keep user_code & authorize_url: %+v", wView)
	}

	for _, status := range []string{
		domain.SigninStatusCompleted,
		domain.SigninStatusExpired,
		domain.SigninStatusFailed,
		domain.SigninStatusCancelled,
	} {
		row := waiting
		row.Status = status
		v := newGatewaySubscriptionSignin(row)
		if v.UserCode != "" || v.AuthorizeURL != "" {
			t.Fatalf("status=%s must redact user_code & authorize_url, got %+v", status, v)
		}
	}
}

func TestStartDeviceSigninValidation(t *testing.T) {
	svc := &ModelGatewayService{}
	if _, err := svc.StartDeviceSignin(context.Background(), "mgw_1", StartDeviceSigninInput{
		FlowKind:    domain.SigninFlowDeviceCode,
		TosAccepted: false,
	}); errs.From(err).Code != errs.CodeInvalidArgument {
		t.Fatalf("tos_accepted=false error = %v, want INVALID_ARGUMENT", err)
	}
	if _, err := svc.StartDeviceSignin(context.Background(), "mgw_1", StartDeviceSigninInput{
		FlowKind:    "unknown_flow",
		TosAccepted: true,
	}); errs.From(err).Code != errs.CodeInvalidArgument {
		t.Fatalf("unknown flow_kind error = %v, want INVALID_ARGUMENT", err)
	}
}

func TestLLMCostSubscriptionZeroUSD(t *testing.T) {
	got, err := llmCost(gateway.ModelRequestEvent{
		RouteGroupID:   "mrg_1",
		IsSubscription: true,
		InputTokens:    10000,
		OutputTokens:   5000,
	}, domain.LLMUsageComplete)
	if err != nil {
		t.Fatalf("llmCost: %v", err)
	}
	if got.Status != domain.LLMCostSubscription {
		t.Fatalf("status = %q, want %q", got.Status, domain.LLMCostSubscription)
	}
	if got.Amount != "" || got.Currency != "" {
		t.Fatalf("subscription cost must leave Amount & Currency empty, got %+v", got)
	}
}
