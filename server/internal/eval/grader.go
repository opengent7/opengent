package eval

import (
	"fmt"
	"math"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/telemetry"
)

// EvaluateDeterministicGraders computes a deterministic L2/L3/L6 grader verdict from
// metadata-only verification signals (zero raw stdout/stderr; D-144 M3).
func EvaluateDeterministicGraders(
	verify *oginit.VerifyResult,
	mutation *MutationSummary,
	contract *ContractCheckSummary,
) GraderResults {
	res := GraderResults{
		Passed:   true,
		Verify:   verify,
		Mutation: mutation,
		Contract: contract,
	}
	var reasons []string
	if verify != nil {
		if verify.TimedOut {
			res.Passed = false
			reasons = append(reasons, fmt.Sprintf("verify recipe %q timed out", verify.RecipeID))
		} else if verify.ExitCode != 0 || verify.FailedCount > 0 {
			res.Passed = false
			reasons = append(reasons, fmt.Sprintf("verify recipe %q failed (exit=%d failed=%d)", verify.RecipeID, verify.ExitCode, verify.FailedCount))
		}
	}
	if mutation != nil && !mutation.Skipped && mutation.MutantsTotal > 0 {
		if mutation.MutantsKilled < mutation.MutantsTotal {
			res.Passed = false
			reasons = append(reasons, fmt.Sprintf("diff mutation check survived %d/%d mutants", mutation.MutantsTotal-mutation.MutantsKilled, mutation.MutantsTotal))
		}
	}
	if contract != nil && contract.ChecksFailed > 0 {
		res.Passed = false
		reasons = append(reasons, fmt.Sprintf("contract checks failed (%d/%d)", contract.ChecksFailed, contract.ChecksTotal))
	}
	res.FailureReason = strings.Join(reasons, "; ")
	return res
}

// CompareTrialArms builds a deterministic Trial-level A/B summary across arms (D-144 (e)).
// VerdictMode defaults to advisory; Fleet scaling/auto-reclaim stays explicitly NOT RUN.
func CompareTrialArms(verdictMode string, arms []ArmSpec, trials []Trial) RunSummary {
	if verdictMode == "" {
		verdictMode = VerdictModeAdvisory
	}
	byKey := make(map[string]*ArmComparison, len(arms))
	costSums := make(map[string]*big.Rat, len(arms))
	latencySums := make(map[string]int64, len(arms))
	for _, a := range arms {
		byKey[a.ArmKey] = &ArmComparison{
			ArmKey:          a.ArmKey,
			RouteGroupID:    a.RouteGroupID,
			AgentVersion:    a.AgentVersion,
			TotalCostAmount: "0",
		}
		costSums[a.ArmKey] = new(big.Rat)
	}
	for _, tr := range trials {
		c, ok := byKey[tr.ArmKey]
		if !ok {
			c = &ArmComparison{
				ArmKey:          tr.ArmKey,
				RouteGroupID:    tr.RouteGroupID,
				AgentVersion:    tr.AgentVersion,
				TotalCostAmount: "0",
			}
			byKey[tr.ArmKey] = c
			costSums[tr.ArmKey] = new(big.Rat)
		}
		c.TrialsTotal++
		switch tr.Status {
		case TrialStatusPassed:
			c.TrialsPassed++
		case TrialStatusFailed:
			c.TrialsFailed++
		case TrialStatusBlocked:
			c.TrialsBlocked++
		case TrialStatusInfraError:
			c.TrialsInfraErr++
		}
		c.TotalTokens += tr.LedgerSummary.InputTokens + tr.LedgerSummary.OutputTokens +
			tr.LedgerSummary.CacheReadTokens + tr.LedgerSummary.CacheWriteToken + tr.LedgerSummary.ReasoningTokens
		c.TotalFailovers += tr.LedgerSummary.FailoverCount
		latencySums[tr.ArmKey] += tr.LedgerSummary.TotalLatencyMS
		if s := strings.TrimSpace(tr.LedgerSummary.TotalCostAmount); s != "" {
			if r, ok := new(big.Rat).SetString(s); ok {
				costSums[tr.ArmKey].Add(costSums[tr.ArmKey], r)
			}
		}
	}
	out := make([]ArmComparison, 0, len(byKey))
	for key, c := range byKey {
		if c.TrialsTotal > 0 {
			c.PassRate = math.Round(float64(c.TrialsPassed)/float64(c.TrialsTotal)*10000) / 10000
			c.AvgLatencyMS = latencySums[key] / int64(c.TrialsTotal)
		}
		if r := costSums[key]; r != nil {
			c.TotalCostAmount = strings.TrimRight(strings.TrimRight(r.FloatString(6), "0"), ".")
			if c.TotalCostAmount == "" {
				c.TotalCostAmount = "0"
			}
		}
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ArmKey < out[j].ArmKey })
	return RunSummary{
		VerdictMode:         verdictMode,
		ShadowTrafficDenied: true,
		FleetScalingStatus:  "NOT RUN (PRD §18.2 #29/#30 open)",
		Arms:                out,
	}
}

// ExportTrialTelemetry emits strictly metadata-only GenAI SemConv telemetry for a completed trial
// via OpenGent's existing OTLP Exporter. Prompt/response body previews are always empty here (D-144 M3).
func ExportTrialTelemetry(exp TelemetryRecorder, projectID string, tr Trial, now time.Time) bool {
	if exp == nil {
		return false
	}
	status := domain.LLMStatusSucceeded
	errClass := domain.LLMErrorNone
	if tr.Status != TrialStatusPassed {
		status = domain.LLMStatusFailed
		errClass = tr.BlockReason
		if errClass == "" {
			errClass = tr.Status
		}
	}
	return exp.Emit(telemetry.LLMSpanEvent{
		RequestID:        tr.ID,
		TenantID:         tr.TenantID,
		ProjectID:        projectID,
		CallerKind:       domain.LLMCallerInstance,
		RouteGroupID:     tr.RouteGroupID,
		RequestedModel:   tr.ArmKey,
		ServedModel:      tr.AgentVersion,
		ClientProtocol:   "agent_eval",
		Status:           status,
		ErrorClass:       errClass,
		LatencyMS:        tr.LedgerSummary.TotalLatencyMS,
		InputTokens:      tr.LedgerSummary.InputTokens,
		OutputTokens:     tr.LedgerSummary.OutputTokens,
		CacheReadTokens:  tr.LedgerSummary.CacheReadTokens,
		CacheWriteTokens: tr.LedgerSummary.CacheWriteToken,
		ReasoningTokens:  tr.LedgerSummary.ReasoningTokens,
		CostAmount:       tr.LedgerSummary.TotalCostAmount,
		CostCurrency:     "USD",
		OccurredAt:       now.UTC(),
		// Explicitly empty: M3 OTLP export is strictly metadata-only (D-144).
		RequestBodyPreview:  "",
		ResponseBodyPreview: "",
	})
}
