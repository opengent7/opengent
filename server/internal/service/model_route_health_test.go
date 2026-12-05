package service

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pki"
)

func strValPtr(s string) *string { return &s }

func TestResetCooldownInputValidation(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC))
	s := NewModelRouteGroupService(&scopeStore{}, nil, clk)

	cases := []struct {
		name string
		in   ResetRouteCooldownInput
	}{
		{
			name: "account_id without provider_id or member_id",
			in:   ResetRouteCooldownInput{AccountID: strValPtr("mga_1")},
		},
		{
			name: "invalid protocol",
			in:   ResetRouteCooldownInput{Protocol: strValPtr("bogus")},
		},
		{
			name: "blank member_id must not widen reset",
			in:   ResetRouteCooldownInput{MemberID: strValPtr("   ")},
		},
		{
			name: "blank provider_id must not widen reset",
			in:   ResetRouteCooldownInput{ProviderID: strValPtr("")},
		},
		{
			name: "blank expected_revision_id rejected",
			in:   ResetRouteCooldownInput{ExpectedRevisionID: strValPtr("  ")},
		},
		{
			name: "drain_only combined with whitespace-only member_id",
			in:   ResetRouteCooldownInput{DrainOnly: true, MemberID: strValPtr("   ")},
		},
		{
			name: "drain_only combined with provider_id",
			in:   ResetRouteCooldownInput{DrainOnly: true, ProviderID: strValPtr("mgw_1")},
		},
		{
			name: "drain_only combined with member_id",
			in:   ResetRouteCooldownInput{DrainOnly: true, MemberID: strValPtr("m_1")},
		},
		{
			name: "drain_only combined with protocol",
			in:   ResetRouteCooldownInput{DrainOnly: true, Protocol: strValPtr("chat")},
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
	healthReqs  []gateway.RouteHealthRequest
	resetReqs   []gateway.RouteResetCooldownRequest
}

func (f *fakeHealthBatchClient) RouteGroupHealth(_ context.Context, req gateway.RouteHealthRequest) (gateway.RouteHealthResponse, error) {
	f.healthCalls++
	f.healthReqs = append(f.healthReqs, req)
	out := make([]gateway.RouteHealthCandidateResult, len(req.Candidates))
	return gateway.RouteHealthResponse{
		GatewayInstanceID: "mgwinst_fake_batch",
		Candidates:        out,
		DrainActiveKey:    "2001|mgw_last/acct_last",
		CheckedAt:         time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC),
	}, nil
}

func (f *fakeHealthBatchClient) ResetRouteGroupCooldown(_ context.Context, req gateway.RouteResetCooldownRequest) (gateway.RouteResetCooldownResponse, error) {
	f.resetCalls++
	f.resetReqs = append(f.resetReqs, req)
	return gateway.RouteResetCooldownResponse{
		GatewayInstanceID: "mgwinst_fake_batch",
		ClearedCooldowns:  1,
		DrainReset:        req.ResetDrain,
		ResetAt:           time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC),
	}, nil
}

func TestFetchAndDispatchBatchingByCountAndJSONBytes(t *testing.T) {
	client := &fakeHealthBatchClient{}
	s := NewModelRouteGroupService(&scopeStore{}, nil, clocktest.New(time.Now())).WithHealthClient(client)

	// 20 members x 100 accounts = 2,000 candidates with max-length 256-rune multibyte model IDs (~2.3+ MB if unsplit).
	longModel := strings.Repeat("模", 256)
	cands := make([]gateway.RouteHealthCandidateQuery, 2000)
	targets := make([]gateway.RouteResetCooldownTarget, 2000)
	for i := range cands {
		cands[i] = gateway.RouteHealthCandidateQuery{
			SnapshotIndex: i / 100, Usable: true,
			ProviderID: "mgw_01JXYZPROVIDER0000000001", AccountID: "mga_01JXYZACCOUNT00000000001",
			BackendModel: longModel, Protocol: "anthropic",
		}
		targets[i] = gateway.RouteResetCooldownTarget{
			ProviderID: "mgw_01JXYZPROVIDER0000000001", AccountID: "mga_01JXYZACCOUNT00000000001",
			BackendModel: longModel, Protocol: "anthropic",
		}
	}

	snaps, drainKey, gwInstID, _, batches, ok := s.fetchHealthSnapshots(context.Background(), "tnt_1", "mrr_1", "drain", cands)
	if !ok || len(snaps) != len(cands) || batches < 2 || client.healthCalls != batches || drainKey != "2001|mgw_last/acct_last" || gwInstID != "mgwinst_fake_batch" {
		t.Fatalf("byte-bounded health batching mismatch: ok=%v len=%d batches=%d calls=%d key=%q inst=%q", ok, len(snaps), batches, client.healthCalls, drainKey, gwInstID)
	}
	const gatewayMaxBody = 2 << 20
	for i, req := range client.healthReqs {
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) >= gatewayMaxBody {
			t.Fatalf("health batch %d encoded size %d exceeds 2 MiB Gateway limit", i, len(raw))
		}
	}

	res, err := s.dispatchResetCooldown(context.Background(), "tnt_1", "mrg_1", "mrr_1", "", "usr_1", "aud_1", targets, true)
	if err != nil {
		t.Fatalf("dispatchResetCooldown error: %v", err)
	}
	if client.resetCalls < 2 || int(res.ClearedCooldowns) != client.resetCalls || !res.DrainReset {
		t.Fatalf("byte-bounded reset batching mismatch: calls=%d res=%+v", client.resetCalls, res)
	}
	for i, req := range client.resetReqs {
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) >= gatewayMaxBody {
			t.Fatalf("reset batch %d encoded size %d exceeds 2 MiB Gateway limit", i, len(raw))
		}
		if i == 0 && !req.ResetDrain {
			t.Fatal("first reset batch must carry ResetDrain=true")
		}
		if i > 0 && req.ResetDrain {
			t.Fatalf("subsequent reset batch %d must carry ResetDrain=false", i)
		}
		if i > 0 && req.ExpectedGatewayInstanceID != "mgwinst_fake_batch" {
			t.Fatalf("subsequent reset batch %d must pin ExpectedGatewayInstanceID to batch 0 replica, got %q", i, req.ExpectedGatewayInstanceID)
		}
		if req.RouteGroupID != "mrg_1" || req.ActorUserID != "usr_1" || req.CorrelationID != "aud_1" {
			t.Fatalf("RouteGroupID/ActorUserID/CorrelationID missing on batch %d: %+v", i, req)
		}
	}

	// End-to-end verification through the REAL Gateway mTLS HTTP decoder (2 MiB MaxBytesReader) with 2,000 multibyte 256-rune model IDs.
	ca, _, _, err := pki.GenerateCA("opengent-test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	cpCert, err := ca.IssuePlatformClient(gateway.ControlPlaneComponent, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	srvCert, err := ca.IssueServer([]string{"credentials.test"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	proxy := &gateway.CredentialProxy{
		ModelGateway: &gateway.ModelGateway{
			Registry: route.NewRegistry(route.Options{}),
		},
	}
	srv := httptest.NewUnstartedServer(proxy)
	srv.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{srvCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    ca.Pool(),
	}
	srv.StartTLS()
	defer srv.Close()

	realClient := gateway.NewConnectionTestClient(srv.Listener.Addr().String(), "credentials.test", cpCert, ca)
	realSvc := NewModelRouteGroupService(&scopeStore{}, nil, clocktest.New(time.Now())).WithHealthClient(realClient)
	realSnaps, _, realInstID, _, realBatches, realOK := realSvc.fetchHealthSnapshots(context.Background(), "tnt_1", "mrr_1", "drain", cands)
	if !realOK || len(realSnaps) != len(cands) || realBatches < 2 || realInstID == "" {
		t.Fatalf("real Gateway mTLS multibyte health failed: ok=%v len=%d batches=%d inst=%q", realOK, len(realSnaps), realBatches, realInstID)
	}
	if _, err := realSvc.dispatchResetCooldown(context.Background(), "tnt_1", "mrg_1", "mrr_1", realInstID, "usr_1", "aud_1", targets, true); err != nil {
		t.Fatalf("real Gateway mTLS multibyte reset failed: %v", err)
	}
}

type sequenceHealthClient struct {
	healthIDs []string
	resetIDs  []string
	healthIdx int
	resetIdx  int
}

func (f *sequenceHealthClient) RouteGroupHealth(_ context.Context, req gateway.RouteHealthRequest) (gateway.RouteHealthResponse, error) {
	id := ""
	if f.healthIdx < len(f.healthIDs) {
		id = f.healthIDs[f.healthIdx]
	} else if len(f.healthIDs) > 0 {
		id = f.healthIDs[len(f.healthIDs)-1]
	}
	f.healthIdx++
	return gateway.RouteHealthResponse{
		GatewayInstanceID: id,
		Candidates:        make([]gateway.RouteHealthCandidateResult, len(req.Candidates)),
		CheckedAt:         time.Now().UTC(),
	}, nil
}

func (f *sequenceHealthClient) ResetRouteGroupCooldown(_ context.Context, req gateway.RouteResetCooldownRequest) (gateway.RouteResetCooldownResponse, error) {
	id := ""
	if f.resetIdx < len(f.resetIDs) {
		id = f.resetIDs[f.resetIdx]
	} else if len(f.resetIDs) > 0 {
		id = f.resetIDs[len(f.resetIDs)-1]
	}
	f.resetIdx++
	if req.ExpectedGatewayInstanceID != "" && id != "" && req.ExpectedGatewayInstanceID != id {
		return gateway.RouteResetCooldownResponse{}, gateway.ErrGatewayInstanceConflict
	}
	return gateway.RouteResetCooldownResponse{
		GatewayInstanceID: id,
		ClearedCooldowns:  1,
		ResetAt:           time.Now().UTC(),
	}, nil
}

func TestBatchedHealthAndResetDetectGatewayReplicaMismatch(t *testing.T) {
	longModel := strings.Repeat("模", 256)
	const total = 2000
	cands := make([]gateway.RouteHealthCandidateQuery, total)
	targets := make([]gateway.RouteResetCooldownTarget, total)
	for i := range total {
		pid := fmt.Sprintf("mgw_%02d", i/100)
		aid := fmt.Sprintf("mga_%04d", i)
		cands[i] = gateway.RouteHealthCandidateQuery{
			SnapshotIndex: i / 100, Usable: true, ProviderID: pid, AccountID: aid, BackendModel: longModel, Protocol: "chat",
		}
		targets[i] = gateway.RouteResetCooldownTarget{
			ProviderID: pid, AccountID: aid, BackendModel: longModel, Protocol: "chat",
		}
	}

	// P2-2: multi-batch health must degrade on distinct IDs AND on mixed [legacy(""), current] / [current, legacy("")].
	for _, tc := range []struct {
		name string
		ids  []string
	}{
		{"distinct pods", []string{"gw-pod-a", "gw-pod-b"}},
		{"legacy then current", []string{"", "gw-pod-b"}},
		{"current then legacy", []string{"gw-pod-a", ""}},
		{"all legacy multi-batch", []string{"", ""}},
	} {
		t.Run("multi-batch-health/"+tc.name, func(t *testing.T) {
			s := NewModelRouteGroupService(&scopeStore{}, nil, clocktest.New(time.Now())).
				WithHealthClient(&sequenceHealthClient{healthIDs: tc.ids})
			_, _, _, _, _, ok := s.fetchHealthSnapshots(context.Background(), "tnt_1", "mrr_1", "order", cands)
			if ok {
				t.Fatalf("%s: fetchHealthSnapshots must refuse to splice unidentified/mismatched replicas", tc.name)
			}
		})
	}

	// Single-batch legacy read (empty gateway_instance_id) remains compatible.
	singleSvc := NewModelRouteGroupService(&scopeStore{}, nil, clocktest.New(time.Now())).
		WithHealthClient(&sequenceHealthClient{healthIDs: []string{""}})
	snaps, _, instID, _, batches, ok := singleSvc.fetchHealthSnapshots(context.Background(), "tnt_1", "mrr_1", "order", cands[:1])
	if !ok || len(snaps) != 1 || batches != 1 || instID != "" {
		t.Fatalf("single-batch legacy read should remain compatible: ok=%v len=%d batches=%d inst=%q", ok, len(snaps), batches, instID)
	}

	// Multi-batch reset: batch 0 succeeds on gw-pod-a, batch 1 pins ExpectedGatewayInstanceID=gw-pod-a and is rejected by gw-pod-b BEFORE mutating pod-b.
	s := NewModelRouteGroupService(&scopeStore{}, nil, clocktest.New(time.Now())).
		WithHealthClient(&sequenceHealthClient{resetIDs: []string{"gw-pod-a", "gw-pod-b"}})
	res, err := s.dispatchResetCooldown(context.Background(), "tnt_1", "mrg_1", "mrr_1", "", "usr_1", "aud_1", targets, true)
	if !errors.Is(err, gateway.ErrGatewayReplicaMismatch) {
		t.Fatalf("dispatchResetCooldown err = %v, want ErrGatewayReplicaMismatch", err)
	}
	if res.ClearedCooldowns != 1 {
		t.Fatalf("batch 1 must be rejected BEFORE mutating pod-b, leaving partial count=1 from batch 0, got %+v", res)
	}
	if !isOutcomeUnknownGatewayErr(err) {
		t.Fatal("replica mismatch after partial batch 0 must be recorded with outcome_unknown=true")
	}

	// Single-batch reset with explicit expected_gateway_instance_id hitting wrong pod rejects cleanly with ErrGatewayInstanceConflict (409, outcome_unknown=false).
	s2 := NewModelRouteGroupService(&scopeStore{}, nil, clocktest.New(time.Now())).
		WithHealthClient(&sequenceHealthClient{resetIDs: []string{"gw-pod-b"}})
	res2, err2 := s2.dispatchResetCooldown(context.Background(), "tnt_1", "mrg_1", "mrr_1", "gw-pod-a", "usr_1", "aud_1", targets[:1], false)
	if !errors.Is(err2, gateway.ErrGatewayInstanceConflict) {
		t.Fatalf("wrong expected_gateway_instance_id err = %v, want ErrGatewayInstanceConflict", err2)
	}
	if res2.ClearedCooldowns != 0 {
		t.Fatalf("wrong expected_gateway_instance_id must clear 0, got %+v", res2)
	}
	if isOutcomeUnknownGatewayErr(err2) {
		t.Fatal("batch-0 gateway instance conflict must have outcome_unknown=false")
	}
}
