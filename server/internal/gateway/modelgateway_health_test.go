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
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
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

	if rec := doReq(http.MethodPost, RouteHealthPath, instLeaf, RouteHealthRequest{TenantID: "tnt_1", RevisionID: "mrr_1"}); rec.Code != http.StatusForbidden {
		t.Fatalf("instance cert on RouteHealthPath = %d, want 403", rec.Code)
	}
	if rec := doReq(http.MethodPost, RouteResetCooldownPath, instLeaf, RouteResetCooldownRequest{TenantID: "tnt_1", RevisionID: "mrr_1", ResetDrain: true}); rec.Code != http.StatusForbidden {
		t.Fatalf("instance cert on RouteResetCooldownPath = %d, want 403", rec.Code)
	}

	if rec := doReq(http.MethodGet, RouteHealthPath, cpLeaf, nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET RouteHealthPath = %d, want 405", rec.Code)
	}
	if rec := doReq(http.MethodGet, RouteResetCooldownPath, cpLeaf, nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET RouteResetCooldownPath = %d, want 405", rec.Code)
	}

	if rec := doReq(http.MethodPost, RouteHealthPath, cpLeaf, RouteHealthRequest{TenantID: "tnt_1", RevisionID: "mrr_1", Candidates: []RouteHealthCandidateQuery{{ProviderID: "mgw_1", Protocol: "bad"}}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad protocol on RouteHealthPath = %d, want 400", rec.Code)
	}
	if rec := doReq(http.MethodPost, RouteResetCooldownPath, cpLeaf, RouteResetCooldownRequest{TenantID: "tnt_1", RevisionID: "mrr_1"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty targets without reset_drain = %d, want 400", rec.Code)
	}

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

	st1 := reg.Tenant("tnt_1")
	cand := route.Candidate{Member: 0, ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: wire.Anthropic}
	st1.Failed(cand, modelgateway.ErrorRateLimited, 2*time.Minute)
	st1.RecordSpeed(cand, 250*time.Millisecond, 80, time.Second)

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

	client := testConnectionTestClient(srv.Listener.Addr().String(), "credentials.test", cpCert, ca)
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

	st1.Failed(cand, modelgateway.ErrorRateLimited, 90*time.Second)
	fencer := &fakeRevisionFencer{published: map[string]string{"mrg_1": "mrr_2"}}
	proxy.ModelGateway.RevisionFencer = fencer

	if rec := doReq(http.MethodPost, RouteResetCooldownPath, cpLeaf, RouteResetCooldownRequest{
		TenantID: "tnt_1", RevisionID: "mrr_2",
		Targets: []RouteResetCooldownTarget{{ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: "anthropic"}},
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing route_group_id with fencer = %d, want 400", rec.Code)
	}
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
	fencedResp, err := client.ResetRouteGroupCooldown(context.Background(), RouteResetCooldownRequest{
		TenantID: "tnt_1", RouteGroupID: "mrg_1", RevisionID: "mrr_2",
		Targets: []RouteResetCooldownTarget{{ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: "anthropic"}},
	})
	if err != nil || fencedResp.ClearedCooldowns != 1 || fencedResp.GatewayInstanceID == "" {
		t.Fatalf("matching fenced reset failed: err=%v resp=%+v", err, fencedResp)
	}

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

func TestRouteHealthBatchEndpointSecurityAndLimits(t *testing.T) {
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
	proxy := &CredentialProxy{
		ModelGateway: &ModelGateway{
			Registry:      reg,
			AccountLimits: route.Limits{MaxConcurrency: 8, MaxRPM: 120},
		},
	}

	doRaw := func(method string, leaf *x509.Certificate, raw []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, RouteHealthBatchPath, bytes.NewReader(raw))
		if leaf != nil {
			req.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{leaf}}}
		}
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)
		return rec
	}
	doJSON := func(method string, leaf *x509.Certificate, body any) *httptest.ResponseRecorder {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		return doRaw(method, leaf, raw)
	}

	if rec := doJSON(http.MethodPost, nil, RouteHealthBatchRequest{TenantID: "tnt_1"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing TLS cert on RouteHealthBatchPath = %d, want 401", rec.Code)
	}
	if rec := doJSON(http.MethodPost, instLeaf, RouteHealthBatchRequest{TenantID: "tnt_1"}); rec.Code != http.StatusForbidden {
		t.Fatalf("instance cert on RouteHealthBatchPath = %d, want 403", rec.Code)
	}
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		rec := doRaw(method, cpLeaf, nil)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
			t.Fatalf("%s RouteHealthBatchPath = %d Allow=%q, want 405 Allow=POST", method, rec.Code, rec.Header().Get("Allow"))
		}
	}

	if rec := doRaw(http.MethodPost, cpLeaf, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty body = %d, want 400", rec.Code)
	}
	if rec := doRaw(http.MethodPost, cpLeaf, []byte(`{malformed`)); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed JSON = %d, want 400", rec.Code)
	}
	if rec := doRaw(http.MethodPost, cpLeaf, []byte(`{"tenant_id":"tnt_1","items":[]} {"extra":1}`)); rec.Code != http.StatusBadRequest {
		t.Fatalf("trailing JSON token = %d, want 400", rec.Code)
	}

	oversized := bytes.Repeat([]byte("a"), maxRouteHealthBatchBodyBytes+1024)
	if rec := doRaw(http.MethodPost, cpLeaf, oversized); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body = %d, want 413", rec.Code)
	}
	chunkedReq := httptest.NewRequest(http.MethodPost, RouteHealthBatchPath, bytes.NewReader(oversized))
	chunkedReq.ContentLength = -1
	chunkedReq.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cpLeaf}}}
	chunkedRec := httptest.NewRecorder()
	proxy.ServeHTTP(chunkedRec, chunkedReq)
	if chunkedRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("chunked oversized body = %d, want 413", chunkedRec.Code)
	}
	oversizedTrailing := append([]byte(`{"tenant_id":"tnt_1","items":[]}`), bytes.Repeat([]byte(" "), maxRouteHealthBatchBodyBytes+1024)...)
	if rec := doRaw(http.MethodPost, cpLeaf, oversizedTrailing); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized trailing spaces = %d, want 413", rec.Code)
	}

	if rec := doJSON(http.MethodPost, cpLeaf, RouteHealthBatchRequest{}); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing tenant_id = %d, want 400", rec.Code)
	}
	if rec := doJSON(http.MethodPost, cpLeaf, RouteHealthBatchRequest{
		TenantID: "tnt_1",
		Items:    []RouteHealthBatchItem{{RevisionID: ""}},
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing item revision_id = %d, want 400", rec.Code)
	}
	if rec := doJSON(http.MethodPost, cpLeaf, RouteHealthBatchRequest{
		TenantID: "tnt_1",
		Items: []RouteHealthBatchItem{{
			RevisionID: "mrr_1",
			Candidates: []RouteHealthCandidateQuery{{ProviderID: "", Protocol: "chat"}},
		}},
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing provider_id = %d, want 400", rec.Code)
	}
	if rec := doJSON(http.MethodPost, cpLeaf, RouteHealthBatchRequest{
		TenantID: "tnt_1",
		Items: []RouteHealthBatchItem{{
			RevisionID: "mrr_1",
			Candidates: []RouteHealthCandidateQuery{{ProviderID: "mgw_1", Protocol: "bogus"}},
		}},
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid protocol = %d, want 400", rec.Code)
	}

	tooManyItems := make([]RouteHealthBatchItem, MaxRouteHealthBatchGroups+1)
	for i := range tooManyItems {
		tooManyItems[i] = RouteHealthBatchItem{RevisionID: fmt.Sprintf("mrr_%d", i)}
	}
	if rec := doJSON(http.MethodPost, cpLeaf, RouteHealthBatchRequest{TenantID: "tnt_1", Items: tooManyItems}); rec.Code != http.StatusBadRequest {
		t.Fatalf("items > MaxRouteHealthBatchGroups = %d, want 400", rec.Code)
	}

	tooManyPerItem := make([]RouteHealthCandidateQuery, maxRouteHealthCandidates+1)
	for i := range tooManyPerItem {
		tooManyPerItem[i] = RouteHealthCandidateQuery{ProviderID: "mgw_1", Protocol: "chat"}
	}
	if rec := doJSON(http.MethodPost, cpLeaf, RouteHealthBatchRequest{
		TenantID: "tnt_1",
		Items:    []RouteHealthBatchItem{{RevisionID: "mrr_1", Candidates: tooManyPerItem}},
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("single item candidates > maxRouteHealthCandidates = %d, want 400", rec.Code)
	}

	candChunk := make([]RouteHealthCandidateQuery, 1500)
	for i := range candChunk {
		candChunk[i] = RouteHealthCandidateQuery{ProviderID: "mgw_1", Protocol: "chat"}
	}
	if rec := doJSON(http.MethodPost, cpLeaf, RouteHealthBatchRequest{
		TenantID: "tnt_1",
		Items: []RouteHealthBatchItem{
			{RevisionID: "mrr_1", Candidates: candChunk},
			{RevisionID: "mrr_2", Candidates: candChunk},
			{RevisionID: "mrr_3", Candidates: candChunk},
		},
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("total candidates > MaxRouteHealthBatchCandidates = %d, want 400", rec.Code)
	}

	emptyRec := doJSON(http.MethodPost, cpLeaf, RouteHealthBatchRequest{TenantID: "tnt_idle"})
	if emptyRec.Code != http.StatusOK {
		t.Fatalf("empty items batch = %d (%s), want 200", emptyRec.Code, emptyRec.Body.String())
	}
	if reg.PeekTenant("tnt_idle") != nil {
		t.Fatal("RouteHealthBatchPath allocated state for idle tenant")
	}
	var emptyResp RouteHealthBatchResponse
	if err := json.Unmarshal(emptyRec.Body.Bytes(), &emptyResp); err != nil {
		t.Fatal(err)
	}
	if emptyResp.Items == nil || len(emptyResp.Items) != 0 {
		t.Fatalf("empty items response = %+v, want non-nil empty slice", emptyResp)
	}

	st1 := reg.Tenant("tnt_1")
	cand := route.Candidate{Member: 0, ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: wire.Anthropic}
	st1.Failed(cand, modelgateway.ErrorRateLimited, 2*time.Minute)
	st1.RecordSpeed(cand, 250*time.Millisecond, 80, time.Second)

	otherRec := doJSON(http.MethodPost, cpLeaf, RouteHealthBatchRequest{
		TenantID: "tnt_2",
		Items: []RouteHealthBatchItem{{
			RevisionID: "mrr_1",
			Strategy:   route.StrategyFastest,
			Candidates: []RouteHealthCandidateQuery{
				{SnapshotIndex: 0, Usable: true, ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: "anthropic"},
			},
		}},
	})
	if otherRec.Code != http.StatusOK {
		t.Fatalf("tnt_2 batch = %d", otherRec.Code)
	}
	var otherResp RouteHealthBatchResponse
	if err := json.Unmarshal(otherRec.Body.Bytes(), &otherResp); err != nil {
		t.Fatal(err)
	}
	if len(otherResp.Items) != 1 || len(otherResp.Items[0].Candidates) != 1 ||
		otherResp.Items[0].Candidates[0].Cooldown != nil || otherResp.Items[0].Candidates[0].TTFTMS != nil {
		t.Fatalf("tenant isolation violated in batch: %+v", otherResp)
	}

	proxy.ModelGateway = nil
	if rec := doJSON(http.MethodPost, cpLeaf, RouteHealthBatchRequest{TenantID: "tnt_1"}); rec.Code != http.StatusNotFound {
		t.Fatalf("disabled gateway RouteHealthBatchPath = %d, want 404", rec.Code)
	}
}

func TestRouteHealthBatchEndpointParityWithSingleGroup(t *testing.T) {
	fixedNow := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	ca, _, _, err := pki.GenerateCA("opengent-test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	cpCert, err := ca.IssuePlatformClient(ControlPlaneComponent, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	srvCert, err := ca.IssueServer([]string{"credentials.test"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	reg := route.NewRegistry(route.Options{Clock: clocktest.New(fixedNow)})
	st := reg.Tenant("tnt_1")
	c1 := route.Candidate{Member: 0, ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: wire.Anthropic}
	st.Failed(c1, modelgateway.ErrorRateLimited, 2*time.Minute)
	st.RecordSpeed(c1, 240*time.Millisecond, 75, time.Second)

	cExt := route.Candidate{Member: 0, ProviderID: "mgw_ext", AccountID: "", BackendModel: "gpt-5", Protocol: wire.Chat, ProtocolScope: wire.Chat, Conversion: "backend"}
	st.Failed(cExt, modelgateway.ErrorUpstreamHTTP, 90*time.Second)

	proxy := &CredentialProxy{
		Clock: clocktest.New(fixedNow),
		ModelGateway: &ModelGateway{
			Registry:      reg,
			AccountLimits: route.Limits{MaxConcurrency: 8, MaxRPM: 120},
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

	client := testConnectionTestClient(srv.Listener.Addr().String(), "credentials.test", cpCert, ca)
	overrideConc := int32(4)
	zeroRPM := int32(0)
	items := []RouteHealthBatchItem{
		{
			RevisionID: "mrr_empty",
			Strategy:   route.StrategyOrder,
			Candidates: nil,
		},
		{
			RevisionID: "mrr_cooling_and_limits",
			Strategy:   route.StrategyFastest,
			Candidates: []RouteHealthCandidateQuery{
				{SnapshotIndex: 0, Priority: 1, Usable: true, ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: "anthropic", MaxConcurrency: &overrideConc},
				{SnapshotIndex: 1, Priority: 2, Usable: true, ProviderID: "mgw_1", AccountID: "mga_2", BackendModel: "claude-sonnet", Protocol: "anthropic", MaxRPM: &zeroRPM},
			},
		},
		{
			RevisionID: "mrr_ext_partial",
			Strategy:   route.StrategyOrder,
			Candidates: []RouteHealthCandidateQuery{
				{SnapshotIndex: 0, Priority: 1, Usable: true, ProviderID: "mgw_ext", AccountID: "", BackendModel: "gpt-5", Protocol: "chat", ExternalConnector: true, Conversion: "backend"},
			},
		},
		{
			RevisionID: "mrr_drain_a",
			Strategy:   route.StrategyDrain,
			Candidates: []RouteHealthCandidateQuery{
				{SnapshotIndex: 0, Priority: 10, Usable: true, ProviderID: "mgw_2", AccountID: "mga_a", BackendModel: "gpt-5", Protocol: "chat"},
				{SnapshotIndex: 1, Priority: 5, Usable: true, ProviderID: "mgw_2", AccountID: "mga_b", BackendModel: "gpt-5", Protocol: "chat"},
			},
		},
		{
			RevisionID: "mrr_drain_b",
			Strategy:   route.StrategyPaceDrain,
			Candidates: []RouteHealthCandidateQuery{
				{SnapshotIndex: 0, Priority: 1, Usable: true, ProviderID: "mgw_3", AccountID: "mga_c", BackendModel: "gpt-5", Protocol: "chat"},
				{SnapshotIndex: 1, Priority: 2, Usable: false, ProviderID: "mgw_3", AccountID: "mga_d", BackendModel: "gpt-5", Protocol: "chat"},
			},
		},
		{
			RevisionID: "mrr_cooling_and_limits",
			Strategy:   route.StrategyOrder,
			Candidates: []RouteHealthCandidateQuery{
				{SnapshotIndex: 0, Priority: 1, Usable: true, ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: "anthropic"},
			},
		},
	}

	batchResp, err := client.RouteGroupHealthBatch(context.Background(), RouteHealthBatchRequest{
		TenantID: "tnt_1",
		Items:    items,
	})
	if err != nil {
		t.Fatalf("RouteGroupHealthBatch: %v", err)
	}
	if len(batchResp.Items) != len(items) {
		t.Fatalf("batch items len = %d, want %d", len(batchResp.Items), len(items))
	}

	for i, it := range items {
		singleResp, err := client.RouteGroupHealth(context.Background(), RouteHealthRequest{
			TenantID:   "tnt_1",
			RevisionID: it.RevisionID,
			Strategy:   it.Strategy,
			Candidates: it.Candidates,
		})
		if err != nil {
			t.Fatalf("single[%d] RouteGroupHealth: %v", i, err)
		}
		if batchResp.GatewayInstanceID != singleResp.GatewayInstanceID {
			t.Fatalf("item[%d] gateway_instance_id=%q want %q", i, batchResp.GatewayInstanceID, singleResp.GatewayInstanceID)
		}
		if !batchResp.CheckedAt.Equal(singleResp.CheckedAt) {
			t.Fatalf("item[%d] checked_at=%v want %v", i, batchResp.CheckedAt, singleResp.CheckedAt)
		}
		if batchResp.Items[i].DrainActiveKey != singleResp.DrainActiveKey {
			t.Fatalf("item[%d] drain_active_key=%q want %q", i, batchResp.Items[i].DrainActiveKey, singleResp.DrainActiveKey)
		}
		if !reflect.DeepEqual(batchResp.Items[i].Candidates, singleResp.Candidates) {
			t.Fatalf("item[%d] candidates mismatch:\nbatch =%+v\nsingle=%+v", i, batchResp.Items[i].Candidates, singleResp.Candidates)
		}
	}

	fullBatch := make([]RouteHealthBatchItem, MaxRouteHealthBatchGroups)
	for i := range fullBatch {
		fullBatch[i] = RouteHealthBatchItem{
			RevisionID: fmt.Sprintf("mrr_full_%03d", i),
			Strategy:   route.StrategyOrder,
			Candidates: []RouteHealthCandidateQuery{
				{SnapshotIndex: 0, Usable: true, ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: "anthropic"},
			},
		}
	}
	fullResp, err := client.RouteGroupHealthBatch(context.Background(), RouteHealthBatchRequest{
		TenantID: "tnt_1",
		Items:    fullBatch,
	})
	if err != nil {
		t.Fatalf("max-size %d-group batch failed: %v", MaxRouteHealthBatchGroups, err)
	}
	if len(fullResp.Items) != MaxRouteHealthBatchGroups {
		t.Fatalf("full batch len=%d want %d", len(fullResp.Items), MaxRouteHealthBatchGroups)
	}
}

func TestRouteHealthBatchClientUnsupportedAndAuthErrors(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("opengent-test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	cpCert, err := ca.IssuePlatformClient(ControlPlaneComponent, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	srvCert, err := ca.IssueServer([]string{"credentials.test"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name            string
		status          int
		body            string
		wantUnsupported bool
	}{
		{name: "404_not_found", status: http.StatusNotFound, body: "404 page not found\n", wantUnsupported: true},
		{name: "405_method_not_allowed", status: http.StatusMethodNotAllowed, body: "method not allowed\n", wantUnsupported: true},
		{name: "501_not_implemented", status: http.StatusNotImplemented, body: "not implemented\n", wantUnsupported: true},
		{name: "403_legacy_unknown_path", status: http.StatusForbidden, body: "instance certificate required\n", wantUnsupported: true},
		{name: "403_control_plane_denied", status: http.StatusForbidden, body: "control plane certificate required\n", wantUnsupported: false},
		{name: "400_bad_request", status: http.StatusBadRequest, body: "invalid route health batch request\n", wantUnsupported: false},
		{name: "413_too_large", status: http.StatusRequestEntityTooLarge, body: "request body too large\n", wantUnsupported: false},
		{name: "503_unavailable", status: http.StatusServiceUnavailable, body: "unavailable\n", wantUnsupported: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, strings.TrimSuffix(tc.body, "\n"), tc.status)
			}))
			srv.TLS = &tls.Config{
				MinVersion:   tls.VersionTLS13,
				Certificates: []tls.Certificate{srvCert},
				ClientAuth:   tls.RequireAndVerifyClientCert,
				ClientCAs:    ca.Pool(),
			}
			srv.StartTLS()
			defer srv.Close()

			client := testConnectionTestClient(srv.Listener.Addr().String(), "credentials.test", cpCert, ca)
			_, err := client.RouteGroupHealthBatch(context.Background(), RouteHealthBatchRequest{
				TenantID: "tnt_1",
				Items:    []RouteHealthBatchItem{{RevisionID: "mrr_1"}},
			})
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !errors.Is(err, ErrModelGatewayUnavailable) {
				t.Fatalf("err=%v must wrap ErrModelGatewayUnavailable", err)
			}
			if got := errors.Is(err, ErrRouteHealthBatchUnsupported); got != tc.wantUnsupported {
				t.Fatalf("errors.Is(ErrRouteHealthBatchUnsupported)=%v, want %v (err=%v)", got, tc.wantUnsupported, err)
			}
		})
	}

	t.Run("oversized_response_body_bounded", func(t *testing.T) {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"gateway_instance_id":"gw_1","items":[{"drain_active_key":"`))
			chunk := bytes.Repeat([]byte("x"), 64<<10)
			for range (maxRouteHealthBatchResponseBytes / (64 << 10)) + 2 {
				if _, wErr := w.Write(chunk); wErr != nil {
					return
				}
			}
			_, _ = w.Write([]byte(`","candidates":[]}]}`))
		}))
		srv.TLS = &tls.Config{
			MinVersion:   tls.VersionTLS13,
			Certificates: []tls.Certificate{srvCert},
			ClientAuth:   tls.RequireAndVerifyClientCert,
			ClientCAs:    ca.Pool(),
		}
		srv.StartTLS()
		defer srv.Close()

		client := testConnectionTestClient(srv.Listener.Addr().String(), "credentials.test", cpCert, ca)
		_, err := client.RouteGroupHealthBatch(context.Background(), RouteHealthBatchRequest{
			TenantID: "tnt_1",
			Items:    []RouteHealthBatchItem{{RevisionID: "mrr_1"}},
		})
		if err == nil || !errors.Is(err, ErrModelGatewayUnavailable) || errors.Is(err, ErrRouteHealthBatchUnsupported) {
			t.Fatalf("oversized response err=%v, want ErrModelGatewayUnavailable (non-unsupported)", err)
		}
	})

	t.Run("response_size_exact_limit_and_limit_plus_one", func(t *testing.T) {
		validPrefix := `{"gateway_instance_id":"gw_1","items":[{"candidates":[]}]}`
		exactPayload := append([]byte(validPrefix), bytes.Repeat([]byte(" "), maxRouteHealthBatchResponseBytes-len(validPrefix))...)
		if len(exactPayload) != maxRouteHealthBatchResponseBytes {
			t.Fatalf("exactPayload len=%d, want %d", len(exactPayload), maxRouteHealthBatchResponseBytes)
		}
		overByOneValidPlusSpace := append(append([]byte(nil), exactPayload...), ' ')
		overByOneValidPlusTrailing := append(append([]byte(nil), exactPayload...), 'x')

		sizeCases := []struct {
			name    string
			payload []byte
			wantErr bool
		}{
			{name: "exact_8MiB_valid_json_accepted", payload: exactPayload, wantErr: false},
			{name: "8MiB_plus_1_trailing_space_rejected", payload: overByOneValidPlusSpace, wantErr: true},
			{name: "8MiB_plus_1_trailing_byte_rejected", payload: overByOneValidPlusTrailing, wantErr: true},
		}
		for _, sc := range sizeCases {
			t.Run(sc.name, func(t *testing.T) {
				srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(sc.payload)
				}))
				srv.TLS = &tls.Config{
					MinVersion:   tls.VersionTLS13,
					Certificates: []tls.Certificate{srvCert},
					ClientAuth:   tls.RequireAndVerifyClientCert,
					ClientCAs:    ca.Pool(),
				}
				srv.StartTLS()
				defer srv.Close()

				client := testConnectionTestClient(srv.Listener.Addr().String(), "credentials.test", cpCert, ca)
				resp, err := client.RouteGroupHealthBatch(context.Background(), RouteHealthBatchRequest{
					TenantID: "tnt_1",
					Items:    []RouteHealthBatchItem{{RevisionID: "mrr_1"}},
				})
				if sc.wantErr {
					if err == nil || !errors.Is(err, ErrModelGatewayUnavailable) || errors.Is(err, ErrRouteHealthBatchUnsupported) {
						t.Fatalf("err=%v, want ErrModelGatewayUnavailable (non-unsupported)", err)
					}
					return
				}
				if err != nil {
					t.Fatalf("unexpected err=%v", err)
				}
				if resp.GatewayInstanceID != "gw_1" || len(resp.Items) != 1 {
					t.Fatalf("unexpected resp=%+v", resp)
				}
			})
		}
	})

	t.Run("duplicate_and_malformed_json_keys_rejected", func(t *testing.T) {
		payloadCases := []struct {
			name    string
			body    string
			wantErr bool
		}{
			{
				name:    "valid_sibling_objects_with_same_keys",
				body:    `{"gateway_instance_id":"gw_1","items":[{"candidates":[{"inflight":1,"cooldown":{"scope":"model","reason":"x"}}]},{"candidates":[{"inflight":2,"cooldown":{"scope":"key","reason":"y"}}]}]}`,
				wantErr: false,
			},
			{
				name:    "valid_object_with_more_than_16_unique_keys",
				body:    `{"gateway_instance_id":"gw_1","items":[{"candidates":[]}],"k01":1,"k02":2,"k03":3,"k04":4,"k05":5,"k06":6,"k07":7,"k08":8,"k09":9,"k10":10,"k11":11,"k12":12,"k13":13,"k14":14,"k15":15,"k16":16,"k17":17}`,
				wantErr: false,
			},
			{
				name:    "duplicate_key_above_16_keys_map_promotion",
				body:    `{"gateway_instance_id":"gw_1","items":[{"candidates":[]}],"k01":1,"k02":2,"k03":3,"k04":4,"k05":5,"k06":6,"k07":7,"k08":8,"k09":9,"k10":10,"k11":11,"k12":12,"k13":13,"k14":14,"k15":15,"k16":16,"k01":99}`,
				wantErr: true,
			},
			{
				name:    "duplicate_top_level_items",
				body:    `{"gateway_instance_id":"gw_1","items":[{"candidates":[]}],"items":[]}`,
				wantErr: true,
			},
			{
				name:    "duplicate_top_level_gateway_instance_id",
				body:    `{"gateway_instance_id":"gw_1","gateway_instance_id":"gw_2","items":[{"candidates":[]}]}`,
				wantErr: true,
			},
			{
				name:    "duplicate_case_folded_items",
				body:    `{"gateway_instance_id":"gw_1","items":[{"candidates":[]}],"Items":[]}`,
				wantErr: true,
			},
			{
				name:    "duplicate_unicode_escaped_key",
				body:    `{"gateway_instance_id":"gw_1","items":[{"candidates":[]}],"item\u0073":[]}`,
				wantErr: true,
			},
			{
				name:    "duplicate_unicode_simplefold_long_s",
				body:    `{"gateway_instance_id":"gw_1","items":[{"candidates":[]}],"item\u017f":[]}`,
				wantErr: true,
			},
			{
				name:    "duplicate_unicode_simplefold_kelvin",
				body:    `{"gateway_instance_id":"gw_1","items":[{"drain_active_key":"a","drain_active_\u212aey":"b","candidates":[]}]}`,
				wantErr: true,
			},
			{
				name:    "duplicate_nested_item_candidates",
				body:    `{"gateway_instance_id":"gw_1","items":[{"candidates":[{"inflight":1}],"candidates":[]}]}`,
				wantErr: true,
			},
			{
				name:    "duplicate_nested_candidate_field",
				body:    `{"gateway_instance_id":"gw_1","items":[{"candidates":[{"inflight":1,"inflight":0}]}]}`,
				wantErr: true,
			},
			{
				name:    "duplicate_nested_cooldown_field",
				body:    `{"gateway_instance_id":"gw_1","items":[{"candidates":[{"cooldown":{"scope":"model","scope":"provider"}}]}]}`,
				wantErr: true,
			},
			{
				name:    "trailing_second_json_object",
				body:    `{"gateway_instance_id":"gw_1","items":[{"candidates":[]}]}{"extra":1}`,
				wantErr: true,
			},
			{
				name:    "top_level_null_rejected",
				body:    `null`,
				wantErr: true,
			},
			{
				name:    "excessive_nesting_depth_rejected",
				body:    `{"gateway_instance_id":"gw_1","items":[],"deep":` + strings.Repeat(`{"a":`, 70) + `1` + strings.Repeat(`}`, 70) + `}`,
				wantErr: true,
			},
		}

		for _, pc := range payloadCases {
			t.Run(pc.name, func(t *testing.T) {
				srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(pc.body))
				}))
				srv.TLS = &tls.Config{
					MinVersion:   tls.VersionTLS13,
					Certificates: []tls.Certificate{srvCert},
					ClientAuth:   tls.RequireAndVerifyClientCert,
					ClientCAs:    ca.Pool(),
				}
				srv.StartTLS()
				defer srv.Close()

				client := testConnectionTestClient(srv.Listener.Addr().String(), "credentials.test", cpCert, ca)
				_, err := client.RouteGroupHealthBatch(context.Background(), RouteHealthBatchRequest{
					TenantID: "tnt_1",
					Items:    []RouteHealthBatchItem{{RevisionID: "mrr_1"}},
				})
				if pc.wantErr {
					if err == nil || !errors.Is(err, ErrModelGatewayUnavailable) || errors.Is(err, ErrRouteHealthBatchUnsupported) {
						t.Fatalf("err=%v, want ErrModelGatewayUnavailable (non-unsupported)", err)
					}
					return
				}
				if err != nil {
					t.Fatalf("unexpected err=%v", err)
				}
			})
		}
	})
}
