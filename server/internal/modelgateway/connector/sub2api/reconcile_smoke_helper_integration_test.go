//go:build integration

package sub2api_test

import (
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
)

// smokeReconcile reads the reconciliation report's backend records of the last hour from the real backend (PR E.6)
// and matches them against a ledger holding one succeeded attempt with the smoke call's trace ID: the call is
// matched; the backend's other records of the hour (earlier smoke runs) are missing in that one-attempt ledger.
func smokeReconcile(t *testing.T, read func(modelgateway.ReconcileRange) (modelgateway.BackendRequests, error), trace string, usd bool) {
	t.Helper()
	now := time.Now().UTC()
	rr := modelgateway.ReconcileRange{Since: now.Add(-time.Hour), Until: now.Add(time.Minute)}
	br, err := read(rr)
	if err != nil {
		t.Fatalf("reconciliation read: %v", err)
	}
	var found *modelgateway.UsageRequest
	backend := make([]domain.ReconcileBackendRecord, 0, len(br.Requests))
	for i, r := range br.Requests {
		if r.RequestID == trace {
			found = &br.Requests[i]
		}
		b := domain.ReconcileBackendRecord{
			RequestID: r.RequestID, CreatedAt: r.CreatedAt, Model: r.Model, PromptTokens: r.PromptTokens,
			CompletionTokens: r.CompletionTokens, CacheReadTokens: r.CacheReadTokens, CacheWriteTokens: r.CacheWriteTokens, ActualCost: r.Quota,
		}
		for _, c := range r.Costs {
			if c.Basis == modelgateway.CostBasisStandard {
				b.StandardCost = c.Amount
			}
		}
		backend = append(backend, b)
	}
	if found == nil {
		t.Fatalf("the call %s is not among the %d reconciliation records", trace, len(br.Requests))
	}
	if (br.Unit == modelgateway.UnitUSD) != usd || len(br.Warnings) != 0 {
		t.Fatalf("reconciliation unit %s warnings %v", br.Unit, br.Warnings)
	}
	in, out := found.PromptTokens, found.CompletionTokens
	rep := domain.Reconcile(domain.ReconcileInput{
		Since: rr.Since, Until: rr.Until, Now: now.Add(time.Hour), CostComparable: usd, Backend: backend,
		Ledger: []domain.ReconcileLedgerAttempt{{
			AttemptID: "lat_smoke", RequestID: "lrq_smoke", TraceID: trace, Status: domain.LLMStatusSucceeded,
			StartedAt: found.CreatedAt.Add(-time.Second), InputTokens: &in, OutputTokens: &out,
		}},
	})
	if rep.Counts.Matched != 1 || rep.Counts.MissingOnBackend != 0 || rep.Counts.MissingInOpenGent != len(backend)-1 {
		t.Fatalf("reconciliation report %+v", rep.Counts)
	}
	t.Logf("reconciliation: %d backend records in the last hour (truncated %v), counts %+v", len(br.Requests), br.Truncated, rep.Counts)
}
