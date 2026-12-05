package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
)

func TestRouteHealthAndCooldownResetEndpoints(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("opengent-test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	cpCert, err := ca.IssuePlatformClient(ControlPlaneComponent, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cpLeaf, err := x509.ParseCertificate(cpCert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	instCert, err := ca.IssuePlatformClient("not-control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	instLeaf, err := x509.ParseCertificate(instCert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}

	reg := route.NewRegistry(route.Options{})
	var logBuf bytes.Buffer
	proxy := &CredentialProxy{
		Logger: slog.New(slog.NewJSONHandler(&logBuf, nil)),
		ModelGateway: &ModelGateway{
			Registry:      reg,
			AccountLimits: route.Limits{MaxConcurrency: 8, MaxRPM: 120},
		},
	}

	doReq := func(method, path string, leaf *x509.Certificate, body any) *httptest.ResponseRecorder {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{leaf}}}
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)
		return rec
	}

	// 1. Instance cert rejected with 403 on both internal endpoints.
	if rec := doReq(http.MethodPost, RouteHealthPath, instLeaf, RouteHealthRequest{TenantID: "tnt_1", RevisionID: "mrr_1"}); rec.Code != http.StatusForbidden {
		t.Fatalf("instance cert on RouteHealthPath = %d, want 403", rec.Code)
	}
	if rec := doReq(http.MethodPost, RouteResetCooldownPath, instLeaf, RouteResetCooldownRequest{TenantID: "tnt_1", RevisionID: "mrr_1", ResetDrain: true}); rec.Code != http.StatusForbidden {
		t.Fatalf("instance cert on RouteResetCooldownPath = %d, want 403", rec.Code)
	}

	// 2. Non-POST rejected with 405.
	if rec := doReq(http.MethodGet, RouteHealthPath, cpLeaf, nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET RouteHealthPath = %d, want 405", rec.Code)
	}
	if rec := doReq(http.MethodGet, RouteResetCooldownPath, cpLeaf, nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET RouteResetCooldownPath = %d, want 405", rec.Code)
	}

	// 3. Invalid request body rejected with 400.
	if rec := doReq(http.MethodPost, RouteHealthPath, cpLeaf, RouteHealthRequest{TenantID: "tnt_1", RevisionID: "mrr_1", Candidates: []RouteHealthCandidateQuery{{ProviderID: "mgw_1", Protocol: "bad"}}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad protocol on RouteHealthPath = %d, want 400", rec.Code)
	}
	if rec := doReq(http.MethodPost, RouteResetCooldownPath, cpLeaf, RouteResetCooldownRequest{TenantID: "tnt_1", RevisionID: "mrr_1"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty targets without reset_drain = %d, want 400", rec.Code)
	}

	// 4. Idle tenant check does not allocate in Registry and returns gateway default limits.
	overrideConc := int32(4)
	rec := doReq(http.MethodPost, RouteHealthPath, cpLeaf, RouteHealthRequest{
		TenantID:   "tnt_idle",
		RevisionID: "mrr_idle",
		Strategy:   route.StrategyOrder,
		Candidates: []RouteHealthCandidateQuery{
			{SnapshotIndex: 0, Usable: true, ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: "anthropic", MaxConcurrency: &overrideConc},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("idle RouteHealthPath = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if reg.PeekTenant("tnt_idle") != nil {
		t.Fatal("RouteHealthPath allocated state for idle tenant")
	}
	var idleResp RouteHealthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &idleResp); err != nil {
		t.Fatal(err)
	}
	if len(idleResp.Candidates) != 1 || idleResp.Candidates[0].MaxConcurrency != 4 || idleResp.Candidates[0].MaxRPM != 120 || idleResp.Candidates[0].RecentRPM == nil {
		t.Fatalf("effective limits/recent_rpm mismatch: %+v", idleResp.Candidates)
	}
	// P2-14: MaxRPM == 0 must omit recent_rpm (nil).
	zeroRPM := int32(0)
	unlimRec := doReq(http.MethodPost, RouteHealthPath, cpLeaf, RouteHealthRequest{
		TenantID:   "tnt_idle",
		RevisionID: "mrr_idle",
		Strategy:   route.StrategyOrder,
		Candidates: []RouteHealthCandidateQuery{
			{SnapshotIndex: 0, Usable: true, ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: "anthropic", MaxRPM: &zeroRPM},
		},
	})
	var unlimResp RouteHealthResponse
	_ = json.Unmarshal(unlimRec.Body.Bytes(), &unlimResp)
	if len(unlimResp.Candidates) != 1 || unlimResp.Candidates[0].RecentRPM != nil || unlimResp.Candidates[0].MaxRPM != 0 {
		t.Fatalf("unlimited max_rpm=0 must omit recent_rpm, got %+v", unlimResp.Candidates)
	}

	// 5. Populate live cooldown & speed in tnt_1, ensure tnt_2 stays isolated, then reset via RouteResetCooldownPath.
	st1 := reg.Tenant("tnt_1")
	cand := route.Candidate{Member: 0, ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: wire.Anthropic}
	st1.Failed(cand, modelgateway.ErrorRateLimited, 2*time.Minute)
	st1.RecordSpeed(cand, 250*time.Millisecond, 80, time.Second)

	// Cross-tenant query on tnt_2 must NOT see tnt_1's cooldown or speed!
	otherRec := doReq(http.MethodPost, RouteHealthPath, cpLeaf, RouteHealthRequest{
		TenantID:   "tnt_2",
		RevisionID: "mrr_1",
		Strategy:   route.StrategyFastest,
		Candidates: []RouteHealthCandidateQuery{
			{SnapshotIndex: 0, Usable: true, ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: "anthropic"},
		},
	})
	if otherRec.Code != http.StatusOK {
		t.Fatalf("tnt_2 health = %d", otherRec.Code)
	}
	var otherResp RouteHealthResponse
	_ = json.Unmarshal(otherRec.Body.Bytes(), &otherResp)
	if otherResp.Candidates[0].Cooldown != nil || otherResp.Candidates[0].TTFTMS != nil {
		t.Fatalf("tenant isolation violated: tnt_2 saw %+v", otherResp.Candidates[0])
	}

	// tnt_1 sees cooldown + speed.
	rec1 := doReq(http.MethodPost, RouteHealthPath, cpLeaf, RouteHealthRequest{
		TenantID:   "tnt_1",
		RevisionID: "mrr_1",
		Strategy:   route.StrategyFastest,
		Candidates: []RouteHealthCandidateQuery{
			{SnapshotIndex: 0, Usable: true, ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: "anthropic"},
		},
	})
	var resp1 RouteHealthResponse
	_ = json.Unmarshal(rec1.Body.Bytes(), &resp1)
	if resp1.Candidates[0].Cooldown == nil || resp1.Candidates[0].Cooldown.Reason != "rate_limited" || resp1.Candidates[0].TTFTMS == nil || *resp1.Candidates[0].TTFTMS != 250 {
		t.Fatalf("tnt_1 expected cooldown + speed, got %+v", resp1.Candidates[0])
	}

	// Reset cooldown in tnt_1 via ConnectionTestClient over real mTLS httptest server!
	srvCert, err := ca.IssueServer([]string{"credentials.test"}, time.Hour)
	if err != nil {
		t.Fatal(err)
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

	client := NewConnectionTestClient(srv.Listener.Addr().String(), "credentials.test", cpCert, ca)
	resetResp, err := client.ResetRouteGroupCooldown(context.Background(), RouteResetCooldownRequest{
		TenantID:      "tnt_1",
		RevisionID:    "mrr_1",
		ActorUserID:   "usr_admin_1",
		CorrelationID: "aud_corr_1",
		Targets: []RouteResetCooldownTarget{
			{ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: "anthropic"},
		},
	})
	if err != nil {
		t.Fatalf("ResetRouteGroupCooldown mTLS call failed: %v", err)
	}
	if resetResp.ClearedCooldowns != 1 || resetResp.ClearedSunk != 1 {
		t.Fatalf("reset response = %+v, want cleared_cooldowns=1 cleared_sunk=1", resetResp)
	}
	if !strings.Contains(logBuf.String(), `"actor_user_id":"usr_admin_1"`) || !strings.Contains(logBuf.String(), `"correlation_id":"aud_corr_1"`) {
		t.Fatalf("gateway reset log must record actor_user_id and correlation_id, got: %s", logBuf.String())
	}

	// P2-8: 20 members x 100 accounts = 2,000 candidates (~350 KB JSON) must succeed cleanly over mTLS.
	largeCands := make([]RouteHealthCandidateQuery, 0, maxRouteHealthCandidates)
	largeTargets := make([]RouteResetCooldownTarget, 0, maxRouteHealthCandidates)
	for m := range 20 {
		for a := range 100 {
			pid := fmt.Sprintf("mgw_01JXYZPROVIDER000000%02d", m)
			aid := fmt.Sprintf("mga_01JXYZACCOUNT0000000%03d", a)
			mod := fmt.Sprintf("claude-sonnet-4-5-model-%02d", m)
			largeCands = append(largeCands, RouteHealthCandidateQuery{
				SnapshotIndex: m, Usable: true, ProviderID: pid, AccountID: aid, BackendModel: mod, Protocol: "anthropic",
			})
			largeTargets = append(largeTargets, RouteResetCooldownTarget{
				ProviderID: pid, AccountID: aid, BackendModel: mod, Protocol: "anthropic",
			})
		}
	}
	largeHealth, err := client.RouteGroupHealth(context.Background(), RouteHealthRequest{
		TenantID: "tnt_1", RevisionID: "mrr_large", Strategy: route.StrategyOrder, Candidates: largeCands,
	})
	if err != nil {
		t.Fatalf("2000-candidate RouteGroupHealth failed: %v", err)
	}
	if len(largeHealth.Candidates) != maxRouteHealthCandidates {
		t.Fatalf("2000-candidate RouteGroupHealth len = %d, want %d", len(largeHealth.Candidates), maxRouteHealthCandidates)
	}
	if _, err := client.ResetRouteGroupCooldown(context.Background(), RouteResetCooldownRequest{
		TenantID: "tnt_1", RevisionID: "mrr_large", ActorUserID: "usr_admin_1", CorrelationID: "aud_corr_2", Targets: largeTargets,
	}); err != nil {
		t.Fatalf("2000-candidate ResetRouteGroupCooldown failed: %v", err)
	}

	afterResp, err := client.RouteGroupHealth(context.Background(), RouteHealthRequest{
		TenantID:   "tnt_1",
		RevisionID: "mrr_1",
		Strategy:   route.StrategyFastest,
		Candidates: []RouteHealthCandidateQuery{
			{SnapshotIndex: 0, Usable: true, ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: "anthropic"},
		},
	})
	if err != nil {
		t.Fatalf("RouteGroupHealth mTLS call failed: %v", err)
	}
	if afterResp.Candidates[0].Cooldown != nil || afterResp.Candidates[0].Sunk {
		t.Fatalf("cooldown/sunk not cleared: %+v", afterResp.Candidates[0])
	}

	// 5b. P1 RevisionFencer: enforces route_group_id and rejects stale revisions with 409 without mutating state.
	st1.Failed(cand, modelgateway.ErrorRateLimited, 90*time.Second)
	fencer := &fakeRevisionFencer{published: map[string]string{"mrg_1": "mrr_2"}}
	proxy.ModelGateway.RevisionFencer = fencer

	// Missing route_group_id when fencer is enabled -> 400 Bad Request, cooldown untouched.
	if rec := doReq(http.MethodPost, RouteResetCooldownPath, cpLeaf, RouteResetCooldownRequest{
		TenantID: "tnt_1", RevisionID: "mrr_2",
		Targets: []RouteResetCooldownTarget{{ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: "anthropic"}},
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing route_group_id with fencer = %d, want 400", rec.Code)
	}
	// Stale revision mrr_1 (published is mrr_2) -> 409 Conflict decoded as ErrRouteRevisionConflict, cooldown untouched!
	_, err = client.ResetRouteGroupCooldown(context.Background(), RouteResetCooldownRequest{
		TenantID: "tnt_1", RouteGroupID: "mrg_1", RevisionID: "mrr_1",
		Targets: []RouteResetCooldownTarget{{ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: "anthropic"}},
	})
	if !errors.Is(err, ErrRouteRevisionConflict) {
		t.Fatalf("stale revision reset err = %v, want ErrRouteRevisionConflict", err)
	}
	stillCooling, err := client.RouteGroupHealth(context.Background(), RouteHealthRequest{
		TenantID: "tnt_1", RevisionID: "mrr_2", Strategy: route.StrategyOrder,
		Candidates: []RouteHealthCandidateQuery{{SnapshotIndex: 0, Usable: true, ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: "anthropic"}},
	})
	if err != nil || stillCooling.Candidates[0].Cooldown == nil {
		t.Fatalf("stale revision reset unexpectedly cleared cooldown: err=%v cand=%+v", err, stillCooling)
	}
	// Matching revision mrr_2 succeeds inside the fence and clears the cooldown.
	fencedResp, err := client.ResetRouteGroupCooldown(context.Background(), RouteResetCooldownRequest{
		TenantID: "tnt_1", RouteGroupID: "mrg_1", RevisionID: "mrr_2",
		Targets: []RouteResetCooldownTarget{{ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: "anthropic"}},
	})
	if err != nil || fencedResp.ClearedCooldowns != 1 || fencedResp.GatewayInstanceID == "" {
		t.Fatalf("matching fenced reset failed: err=%v resp=%+v", err, fencedResp)
	}

	// 5c. P2-1 ExpectedGatewayInstanceID: mismatch rejects with 409 (ErrGatewayInstanceConflict) before mutating state.
	st1.Failed(cand, modelgateway.ErrorRateLimited, 90*time.Second)
	_, err = client.ResetRouteGroupCooldown(context.Background(), RouteResetCooldownRequest{
		TenantID: "tnt_1", RouteGroupID: "mrg_1", RevisionID: "mrr_2",
		ExpectedGatewayInstanceID: "mgwinst_other_replica",
		Targets:                   []RouteResetCooldownTarget{{ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: "anthropic"}},
	})
	if !errors.Is(err, ErrGatewayInstanceConflict) {
		t.Fatalf("mismatched gateway instance reset err = %v, want ErrGatewayInstanceConflict", err)
	}
	stillCoolingInst, err := client.RouteGroupHealth(context.Background(), RouteHealthRequest{
		TenantID: "tnt_1", RevisionID: "mrr_2", Strategy: route.StrategyOrder,
		Candidates: []RouteHealthCandidateQuery{{SnapshotIndex: 0, Usable: true, ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: "anthropic"}},
	})
	if err != nil || stillCoolingInst.Candidates[0].Cooldown == nil || stillCoolingInst.GatewayInstanceID != fencedResp.GatewayInstanceID {
		t.Fatalf("mismatched gateway instance reset unexpectedly mutated state: err=%v resp=%+v", err, stillCoolingInst)
	}
	instMatchedResp, err := client.ResetRouteGroupCooldown(context.Background(), RouteResetCooldownRequest{
		TenantID: "tnt_1", RouteGroupID: "mrg_1", RevisionID: "mrr_2",
		ExpectedGatewayInstanceID: stillCoolingInst.GatewayInstanceID,
		Targets:                   []RouteResetCooldownTarget{{ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: "anthropic"}},
	})
	if err != nil || instMatchedResp.ClearedCooldowns != 1 {
		t.Fatalf("matching gateway instance reset failed: err=%v resp=%+v", err, instMatchedResp)
	}

	// 6. Disabled model gateway returns 404.
	proxy.ModelGateway = nil
	if rec := doReq(http.MethodPost, RouteHealthPath, cpLeaf, RouteHealthRequest{TenantID: "tnt_1", RevisionID: "mrr_1"}); rec.Code != http.StatusNotFound {
		t.Fatalf("disabled gateway RouteHealthPath = %d, want 404", rec.Code)
	}
	if rec := doReq(http.MethodPost, RouteResetCooldownPath, cpLeaf, RouteResetCooldownRequest{TenantID: "tnt_1", RevisionID: "mrr_1", ResetDrain: true}); rec.Code != http.StatusNotFound {
		t.Fatalf("disabled gateway RouteResetCooldownPath = %d, want 404", rec.Code)
	}
}

type fakeRevisionFencer struct {
	published map[string]string
}

func (f *fakeRevisionFencer) WithPublishedRevisionFence(_ context.Context, _, routeGroupID, revisionID string, fn func() error) error {
	if f.published[routeGroupID] != revisionID {
		return ErrRouteRevisionConflict
	}
	return fn()
}
