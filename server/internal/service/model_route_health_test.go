package service

import (
	"context"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

func TestResetCooldownInputValidation(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC))
	s := NewModelRouteGroupService(&scopeStore{}, nil, clk)

	cases := []struct {
		name string
		in   ResetRouteCooldownInput
	}{
		{
			name: "account_id without provider_id or member_id",
			in:   ResetRouteCooldownInput{AccountID: "mga_1"},
		},
		{
			name: "invalid protocol",
			in:   ResetRouteCooldownInput{Protocol: "bogus"},
		},
		{
			name: "drain_only combined with provider_id",
			in:   ResetRouteCooldownInput{DrainOnly: true, ProviderID: "mgw_1"},
		},
		{
			name: "drain_only combined with member_id",
			in:   ResetRouteCooldownInput{DrainOnly: true, MemberID: "m_1"},
		},
		{
			name: "drain_only combined with protocol",
			in:   ResetRouteCooldownInput{DrainOnly: true, Protocol: "chat"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.ResetCooldown(gatewayCtx(authz.TenantAdmin), "mrg_1", tc.in); errCode(err) != errs.CodeInvalidArgument {
				t.Fatalf("ResetCooldown(%+v) err = %v, want INVALID_ARGUMENT", tc.in, err)
			}
		})
	}
}

func TestReconcileBatchedDrainActive(t *testing.T) {
	q := []gateway.RouteHealthCandidateQuery{
		{SnapshotIndex: 0, Priority: 20, Usable: false, ProviderID: "mgw_a", AccountID: "acct_a"},
		{SnapshotIndex: 1, Priority: 10, Usable: true, ProviderID: "mgw_b", AccountID: "acct_b"},
		{SnapshotIndex: 2, Priority: 5, Usable: true, ProviderID: "mgw_c", AccountID: "acct_c"},
	}
	snaps := []gateway.RouteHealthCandidateResult{
		{DrainActive: true},
		{DrainActive: true},
		{DrainActive: false},
	}

	// Exact activeKey match wins and clears any spurious per-chunk fallback flags.
	reconcileBatchedDrainActive(q, snaps, "1|mgw_b/acct_b")
	if snaps[0].DrainActive || !snaps[1].DrainActive || snaps[2].DrainActive {
		t.Fatalf("exact match failed: %+v", snaps)
	}

	// Missing/unmatched activeKey falls back to lowest-priority usable candidate (index 2, priority 5), skipping unusable index 0.
	reconcileBatchedDrainActive(q, snaps, "0|mgw_a/acct_a")
	if snaps[0].DrainActive || snaps[1].DrainActive || !snaps[2].DrainActive {
		t.Fatalf("fallback priority selection failed: %+v", snaps)
	}
}

type fakeHealthBatchClient struct {
	healthCalls int
	resetCalls  int
	resetReqs   []gateway.RouteResetCooldownRequest
}

func (f *fakeHealthBatchClient) RouteGroupHealth(_ context.Context, req gateway.RouteHealthRequest) (gateway.RouteHealthResponse, error) {
	f.healthCalls++
	out := make([]gateway.RouteHealthCandidateResult, len(req.Candidates))
	return gateway.RouteHealthResponse{
		Candidates:     out,
		DrainActiveKey: "2001|mgw_last/acct_last",
		CheckedAt:      time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC),
	}, nil
}

func (f *fakeHealthBatchClient) ResetRouteGroupCooldown(_ context.Context, req gateway.RouteResetCooldownRequest) (gateway.RouteResetCooldownResponse, error) {
	f.resetCalls++
	f.resetReqs = append(f.resetReqs, req)
	return gateway.RouteResetCooldownResponse{
		ClearedCooldowns: 1,
		DrainReset:       req.ResetDrain,
		ResetAt:          time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC),
	}, nil
}

func TestFetchAndDispatchBatchingOver2000Candidates(t *testing.T) {
	client := &fakeHealthBatchClient{}
	s := NewModelRouteGroupService(&scopeStore{}, nil, clocktest.New(time.Now())).WithHealthClient(client)

	cands := make([]gateway.RouteHealthCandidateQuery, maxRouteHealthBatchSize+5)
	targets := make([]gateway.RouteResetCooldownTarget, maxRouteHealthBatchSize+5)
	for i := range cands {
		cands[i] = gateway.RouteHealthCandidateQuery{SnapshotIndex: i, Usable: true, ProviderID: "mgw_p", AccountID: "acct"}
		targets[i] = gateway.RouteResetCooldownTarget{ProviderID: "mgw_p", AccountID: "acct"}
	}

	snaps, drainKey, _, ok := s.fetchHealthSnapshots(context.Background(), "tnt_1", "mrr_1", "drain", cands)
	if !ok || len(snaps) != len(cands) || client.healthCalls != 2 || drainKey != "2001|mgw_last/acct_last" {
		t.Fatalf("batched health mismatch: ok=%v len=%d calls=%d key=%q", ok, len(snaps), client.healthCalls, drainKey)
	}

	res, err := s.dispatchResetCooldown(context.Background(), "tnt_1", "mrr_1", "usr_1", "aud_1", targets, true)
	if err != nil {
		t.Fatalf("dispatchResetCooldown error: %v", err)
	}
	if client.resetCalls != 2 || res.ClearedCooldowns != 2 || !res.DrainReset {
		t.Fatalf("batched reset mismatch: calls=%d res=%+v", client.resetCalls, res)
	}
	if !client.resetReqs[0].ResetDrain || client.resetReqs[1].ResetDrain {
		t.Fatalf("ResetDrain must only be true on first chunk: %v, %v", client.resetReqs[0].ResetDrain, client.resetReqs[1].ResetDrain)
	}
	if client.resetReqs[0].ActorUserID != "usr_1" || client.resetReqs[0].CorrelationID != "aud_1" {
		t.Fatalf("ActorUserID/CorrelationID missing: %+v", client.resetReqs[0])
	}
}
