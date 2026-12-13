package eval

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/proptest"
	"github.com/opengent7/opengent/server/internal/telemetry"
)

type stubTargetLookup struct {
	targets map[string]TenantTarget
	calls   int
}

func (s *stubTargetLookup) LookupTenantTarget(_ context.Context, tenantID, _, targetID string) (TenantTarget, error) {
	s.calls++
	t, ok := s.targets[tenantID+":"+targetID]
	if !ok {
		return TenantTarget{}, errors.New("not found")
	}
	return t, nil
}

type stubQuotaChecker struct {
	remaining int
	calls     int
}

func (s *stubQuotaChecker) CheckTenantQuota(_ context.Context, _, _ string, requested int) error {
	s.calls++
	if requested > s.remaining {
		return errs.New(errs.CodeQuotaExceeded, "tenant quota exhausted")
	}
	return nil
}

type captureTelemetry struct {
	events []telemetry.LLMSpanEvent
}

func (c *captureTelemetry) Emit(ev telemetry.LLMSpanEvent) bool {
	c.events = append(c.events, ev)
	return true
}

func TestSchedulerCapacityUsesOnlyExistingTenantTargetsAndQuota(t *testing.T) {
	targets := &stubTargetLookup{
		targets: map[string]TenantTarget{
			"tnt_1:tgt_ready": {ID: "tgt_ready", TenantID: "tnt_1", Ready: true},
			"tnt_1:tgt_down":  {ID: "tgt_down", TenantID: "tnt_1", Ready: false},
		},
	}
	quotas := &stubQuotaChecker{remaining: 1}

	if _, err := PlanTrialCapacity(context.Background(), targets, quotas, "tnt_1", "prj_1", "tgt_ready", 1); err != nil {
		t.Fatalf("expected existing ready target within quota to succeed, got %v", err)
	}
	if _, err := PlanTrialCapacity(context.Background(), targets, quotas, "tnt_1", "prj_1", "tgt_missing", 1); err == nil {
		t.Fatal("missing tenant target must fail instead of auto-provisioning Fleet")
	}
	if _, err := PlanTrialCapacity(context.Background(), targets, quotas, "tnt_1", "prj_1", "tgt_down", 1); err == nil {
		t.Fatal("unready tenant target must fail instead of auto-scaling Fleet")
	}
	if _, err := PlanTrialCapacity(context.Background(), targets, quotas, "tnt_1", "prj_1", "tgt_ready", 2); err == nil {
		t.Fatal("exceeded tenant quota must fail instead of expanding Fleet")
	}
}

func TestValidateArmsRejectsShadowTrafficAndRVApproval(t *testing.T) {
	if _, err := ValidateArms(RunKindAgentEval, []ArmSpec{{ArmKey: "a", ShadowDuplicate: true}}); !errors.Is(err, ErrShadowTrafficForbidden) {
		t.Fatalf("expected ErrShadowTrafficForbidden, got %v", err)
	}
	if _, err := ValidateArms(RunKindRuntimeVerification, []ArmSpec{{ArmKey: "a", EvalApprovalID: "pea_123"}}); !errors.Is(err, ErrRVRejectsEvalApproval) {
		t.Fatalf("expected ErrRVRejectsEvalApproval, got %v", err)
	}
	arms, err := ValidateArms(RunKindAgentEval, []ArmSpec{
		{ArmKey: "baseline", RouteGroupID: "mrg_a", AgentVersion: "v1", MaxConcurrency: 4},
		{ArmKey: "candidate", RouteGroupID: "mrg_b", AgentVersion: "v2", EvalApprovalID: "pea_123", MaxConcurrency: 8},
	})
	if err != nil {
		t.Fatalf("ValidateArms valid trial A/B: %v", err)
	}
	if arms[0].MaxConcurrency != 4 {
		t.Fatalf("non-subscription arm concurrency = %d, want 4", arms[0].MaxConcurrency)
	}
	if arms[1].MaxConcurrency != domain.DefaultSubscriptionEvalConcurrency {
		t.Fatalf("#31 subscription arm concurrency = %d, want %d", arms[1].MaxConcurrency, domain.DefaultSubscriptionEvalConcurrency)
	}
}

func TestPropertySubscriptionConcurrencyAndRVExclusion(t *testing.T) {
	proptest.Check(t, 200, func(t *testing.T, g *proptest.Gen) {
		reqConc := int32(g.Int(-2, 32)) //nolint:gosec // bounded in [-2, 32]
		active := int64(g.Int(0, 5))
		approvalID := fmt.Sprintf("pea_%06d", g.Int(1, 999999))

		// Property 1: runtime_verification + non-empty approval ALWAYS rejected.
		if _, err := ValidateTrialAdmission(RunKindRuntimeVerification, approvalID, reqConc, 0); !errors.Is(err, ErrRVRejectsEvalApproval) {
			t.Fatalf("RV must reject approval %q, got %v", approvalID, err)
		}

		// Property 2: #31 subscription plugins ALWAYS cap concurrency to 1 and block when active >= 1.
		limit, err := ValidateTrialAdmission(RunKindAgentEval, approvalID, reqConc, active)
		if limit != 1 {
			t.Fatalf("subscription plugin limit = %d, want 1 (requested=%d)", limit, reqConc)
		}
		if active >= 1 && !errors.Is(err, ErrConcurrencyLimitReached) {
			t.Fatalf("expected ErrConcurrencyLimitReached when active=%d, got %v", active, err)
		}
		if active == 0 && err != nil {
			t.Fatalf("expected admission when active=0, got %v", err)
		}
	})
}

func TestDeterministicGradersCompareArmsAndMetadataOnlyOTLP(t *testing.T) {
	pass := EvaluateDeterministicGraders(
		&oginit.VerifyResult{RecipeID: "go-test", ExitCode: 0, PassedCount: 12, LogPath: "/home/agent/.opengent/verify.log"},
		&MutationSummary{MutantsTotal: 5, MutantsKilled: 5},
		&ContractCheckSummary{ChecksTotal: 3, ChecksPassed: 3},
	)
	if !pass.Passed || pass.FailureReason != "" {
		t.Fatalf("expected pass, got %+v", pass)
	}

	fail := EvaluateDeterministicGraders(
		&oginit.VerifyResult{RecipeID: "go-test", ExitCode: 1, FailedCount: 2},
		&MutationSummary{MutantsTotal: 5, MutantsKilled: 4},
		&ContractCheckSummary{ChecksTotal: 3, ChecksPassed: 2, ChecksFailed: 1},
	)
	if fail.Passed || fail.FailureReason == "" {
		t.Fatalf("expected fail with reason, got %+v", fail)
	}

	summary := CompareTrialArms("", []ArmSpec{
		{ArmKey: "arm-a", RouteGroupID: "mrg_a", AgentVersion: "1.0"},
		{ArmKey: "arm-b", RouteGroupID: "mrg_b", AgentVersion: "2.0"},
	}, []Trial{
		{
			ID: "evt_1", TenantID: "tnt_1", ArmKey: "arm-a", RouteGroupID: "mrg_a", AgentVersion: "1.0", Status: TrialStatusPassed,
			LedgerSummary: LedgerSummary{InputTokens: 100, OutputTokens: 50, FailoverCount: 0, TotalLatencyMS: 200, TotalCostAmount: "0.015"},
		},
		{
			ID: "evt_2", TenantID: "tnt_1", ArmKey: "arm-b", RouteGroupID: "mrg_b", AgentVersion: "2.0", Status: TrialStatusFailed,
			LedgerSummary: LedgerSummary{InputTokens: 200, OutputTokens: 80, FailoverCount: 1, TotalLatencyMS: 500, TotalCostAmount: "0.03"},
		},
	})
	if summary.VerdictMode != VerdictModeAdvisory || !summary.ShadowTrafficDenied {
		t.Fatalf("unexpected run summary flags: %+v", summary)
	}
	if len(summary.Arms) != 2 || summary.Arms[0].PassRate != 1 || summary.Arms[1].PassRate != 0 || summary.Arms[1].TotalFailovers != 1 {
		t.Fatalf("unexpected arm comparison: %+v", summary.Arms)
	}

	rec := &captureTelemetry{}
	ok := ExportTrialTelemetry(rec, "prj_1", Trial{
		ID: "evt_1", TenantID: "tnt_1", ArmKey: "arm-a", RouteGroupID: "mrg_a", AgentVersion: "1.0", Status: TrialStatusPassed,
		LedgerSummary: LedgerSummary{InputTokens: 100, OutputTokens: 50, TotalLatencyMS: 200, TotalCostAmount: "0.015"},
	}, time.Now())
	if !ok || len(rec.events) != 1 {
		t.Fatalf("expected 1 OTLP metadata event, got ok=%v len=%d", ok, len(rec.events))
	}
	if rec.events[0].RequestBodyPreview != "" || rec.events[0].ResponseBodyPreview != "" {
		t.Fatalf("M3 OTLP event must never carry prompt/response bodies: %+v", rec.events[0])
	}
}
