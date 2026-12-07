package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
)

type probeTestRouteResolver struct{}

func (probeTestRouteResolver) ResolveModelRoute(_ context.Context, _ Upstream, _ string) (ModelRoute, error) {
	return ModelRoute{}, ErrModelRouteNotFound
}

func (probeTestRouteResolver) ModelCredential(_ context.Context, _, _, _ string) (modelgateway.Credential, error) {
	return modelgateway.Credential{}, ErrCredentialDenied
}

func TestIsProbeLoopbackCoversEmbeddedIPv4(t *testing.T) {
	cases := []struct {
		addr string
		want bool
	}{
		{"127.0.0.1", true},
		{"::1", true},
		{"::ffff:127.0.0.1", true},
		{"64:ff9b::7f00:1", true},
		{"64:ff9b:1::7f00:1", true},
		{"2002:7f00:1::", true},
		{"::7f00:1", true},
		{"8.8.8.8", false},
		{"64:ff9b::808:808", false},
		{"10.0.0.5", false},
	}
	for _, tc := range cases {
		a := netip.MustParseAddr(tc.addr)
		if got := isProbeLoopback(a); got != tc.want {
			t.Errorf("isProbeLoopback(%s) = %v, want %v", tc.addr, got, tc.want)
		}
	}
}

func TestServeDetectProtocolsAndFetchModels(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "gpt-4o-mini"},
					{"id": "claude-sonnet-4"},
				},
			})
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "c1", "choices": []any{map[string]any{"index": 0}}})
		case "/v1/responses":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "r1", "object": "response", "output": []any{}, "status": "completed"})
		case "/v1/messages":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"SUPER_SECRET_RAW_UPSTREAM_BODY"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	cpCert, err := ca.IssuePlatformClient(ControlPlaneComponent, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cpLeaf, _ := x509.ParseCertificate(cpCert.Certificate[0])

	instCert, err := ca.IssuePlatformClient("not-control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	instLeaf, _ := x509.ParseCertificate(instCert.Certificate[0])

	proxy := &CredentialProxy{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		ModelGateway: &ModelGateway{
			Routes:             probeTestRouteResolver{},
			ProbeClient:        upstream.Client(),
			AllowLoopbackProbe: true,
		},
	}

	doPost := func(path string, leaf *x509.Certificate, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{leaf}}}
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)
		return rec
	}

	// Non-control-plane cert must be rejected 403.
	if rec := doPost(DetectProtocolsPath, instLeaf, ProtocolDetectRequest{TenantID: "tnt_1"}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-control-plane cert, got %d", rec.Code)
	}

	// Transient fetch-models returns discovered models.
	fRec := doPost(FetchModelsPath, cpLeaf, FetchModelsRequest{
		TenantID: "tnt_1", BaseURL: upstream.URL + "/v1", APIKey: "sk-live-secret",
	})
	if fRec.Code != http.StatusOK {
		t.Fatalf("fetch-models status %d: %s", fRec.Code, fRec.Body.String())
	}
	var fetched ModelDiscoveryResult
	if err := json.Unmarshal(fRec.Body.Bytes(), &fetched); err != nil || len(fetched.Models) != 2 {
		t.Fatalf("unexpected fetched models: %+v err=%v", fetched, err)
	}

	// Detect protocols + per_model matrix (capped at MaxProbeModels = 12).
	manyModels := make([]string, 15)
	for i := range manyModels {
		manyModels[i] = "gpt-4o-mini"
	}
	dRec := doPost(DetectProtocolsPath, cpLeaf, ProtocolDetectRequest{
		TenantID: "tnt_1", BaseURL: upstream.URL + "/v1", APIKey: "sk-live-secret",
		PerModel: true, Models: manyModels,
	})
	if dRec.Code != http.StatusOK {
		t.Fatalf("detect-protocols status %d: %s", dRec.Code, dRec.Body.String())
	}
	if strings.Contains(dRec.Body.String(), "SUPER_SECRET_RAW_UPSTREAM_BODY") || strings.Contains(dRec.Body.String(), "sk-live-secret") {
		t.Fatalf("response leaked upstream error body or key: %s", dRec.Body.String())
	}
	var det ProtocolDetectResult
	if err := json.Unmarshal(dRec.Body.Bytes(), &det); err != nil {
		t.Fatal(err)
	}
	if len(det.Results) != 3 || !det.Results[0].OK || !det.Results[1].OK || det.Results[2].OK {
		t.Fatalf("unexpected protocol results: %+v", det.Results)
	}
	if det.Results[0].LatencyMS == nil || det.Results[2].LatencyMS != nil {
		t.Fatalf("latency must be set only on OK=true: ok=%v fail=%v", det.Results[0].LatencyMS, det.Results[2].LatencyMS)
	}
	if len(det.ModelMatrix) != MaxProbeModels {
		t.Fatalf("expected matrix capped at %d, got %d", MaxProbeModels, len(det.ModelMatrix))
	}

	// Production probe client (ProbeClient == nil) rejects loopback URLs cleanly without dialing.
	prodProxy := &CredentialProxy{
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		ModelGateway: &ModelGateway{Routes: probeTestRouteResolver{}},
	}
	raw, _ := json.Marshal(ProtocolDetectRequest{TenantID: "tnt_1", BaseURL: upstream.URL + "/v1", APIKey: "sk-1"}) //nolint:gosec // synthetic test fixture key
	req := httptest.NewRequest(http.MethodPost, DetectProtocolsPath, bytes.NewReader(raw))
	req.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cpLeaf}}}
	rec := httptest.NewRecorder()
	prodProxy.ServeHTTP(rec, req)
	var prodDet ProtocolDetectResult
	_ = json.Unmarshal(rec.Body.Bytes(), &prodDet)
	for _, it := range prodDet.Results {
		if it.OK {
			t.Fatalf("production probe must never succeed against loopback %s: %+v", upstream.URL, it)
		}
	}

	// P2-6: FetchModelsDisabled=true on an unsaved provider must NOT call /models even when Model is empty.
	var modelsHits atomic.Int32
	noListUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			modelsHits.Add(1)
			http.Error(w, "should not call /models", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-1","choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer noListUpstream.Close()

	nlRec := doPost(DetectProtocolsPath, cpLeaf, ProtocolDetectRequest{
		TenantID:            "tnt_1",
		BaseURL:             noListUpstream.URL + "/v1",
		APIKey:              "sk-nolist-test",
		FetchModelsDisabled: true,
	})
	if nlRec.Code != http.StatusOK {
		t.Fatalf("detect-protocols with FetchModelsDisabled status %d: %s", nlRec.Code, nlRec.Body.String())
	}
	if modelsHits.Load() != 0 {
		t.Fatalf("detect-protocols with FetchModelsDisabled=true called /models %d times, want 0", modelsHits.Load())
	}
}

type savedProbeMock struct {
	probe        ModelConnectionProbe
	credLoads    int
	credValue    string
	versionDrift bool
}

func (m *savedProbeMock) ModelConnectionProbe(_ context.Context, tenantID, providerID string) (ModelConnectionProbe, error) {
	if tenantID != "tnt_1" || providerID != "mgw_saved" {
		return ModelConnectionProbe{}, ErrModelConnectionNotFound
	}
	return m.probe, nil
}

func (m *savedProbeMock) ResolveModelRoute(_ context.Context, _ Upstream, _ string) (ModelRoute, error) {
	return ModelRoute{}, ErrModelRouteNotFound
}

func (m *savedProbeMock) ModelCredential(_ context.Context, _, _, _ string) (modelgateway.Credential, error) {
	m.credLoads++
	return modelgateway.Credential{Value: m.credValue}, nil
}

func (m *savedProbeMock) ModelCredentialAtVersion(_ context.Context, _, _, _ string, expectedUpdatedAt time.Time) (modelgateway.Credential, error) {
	m.credLoads++
	if m.versionDrift && !expectedUpdatedAt.IsZero() {
		return modelgateway.Credential{}, ErrCredentialDenied
	}
	return modelgateway.Credential{Value: m.credValue}, nil
}

// TestSavedCredentialDestinationBinding verifies P0-1: probing a saved provider with a foreign
// override URL and no transient api_key MUST send ZERO credential loads and ZERO outbound requests.
func TestSavedCredentialDestinationBinding(t *testing.T) {
	outboundHits := 0
	attacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		outboundHits++
		w.WriteHeader(http.StatusOK)
	}))
	defer attacker.Close()

	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	cpCert, err := ca.IssuePlatformClient(ControlPlaneComponent, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cpLeaf, _ := x509.ParseCertificate(cpCert.Certificate[0])

	mock := &savedProbeMock{
		credValue: "sk-SAVED-SECRET-NEVER-LEAK",
		probe: ModelConnectionProbe{
			PluginKey:   "opengent",
			Active:      true,
			AccountID:   "mga_1",
			ChatBaseURL: "https://tokenrhythm.studio/v1",
		},
	}
	proxy := &CredentialProxy{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		ModelGateway: &ModelGateway{
			Routes:             mock,
			Connections:        mock,
			ProbeClient:        attacker.Client(),
			AllowLoopbackProbe: true,
		},
	}
	post := func(path string, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cpLeaf}}}
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)
		return rec
	}

	// 1. Foreign models_url on fetch-models without api_key -> ZERO cred loads, ZERO outbound requests.
	r1 := post(FetchModelsPath, FetchModelsRequest{
		TenantID:   "tnt_1",
		ProviderID: "mgw_saved",
		ModelsURL:  attacker.URL + "/v1/models",
	})
	if r1.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", r1.Code, r1.Body.String())
	}
	var fRes ModelDiscoveryResult
	_ = json.Unmarshal(r1.Body.Bytes(), &fRes)
	if fRes.ErrorClass != "bad_request" {
		t.Fatalf("expected bad_request error_class, got %+v", fRes)
	}

	// 2. Foreign chat_base_url on detect-protocols without api_key -> ZERO cred loads, ZERO outbound requests.
	r2 := post(DetectProtocolsPath, ProtocolDetectRequest{
		TenantID:    "tnt_1",
		ProviderID:  "mgw_saved",
		ChatBaseURL: attacker.URL + "/v1",
	})
	if r2.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", r2.Code, r2.Body.String())
	}
	var dRes ProtocolDetectResult
	_ = json.Unmarshal(r2.Body.Bytes(), &dRes)
	for _, it := range dRes.Results {
		if it.OK || it.ErrorClass != "bad_request" {
			t.Fatalf("expected all bad_request on foreign override, got %+v", dRes.Results)
		}
	}

	// 3. Cross-tenant provider_id -> 404.
	if r3 := post(FetchModelsPath, FetchModelsRequest{TenantID: "tnt_other", ProviderID: "mgw_saved"}); r3.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for cross-tenant provider_id, got %d", r3.Code)
	}

	// 4. FetchModelsDisabled -> blocks BOTH transient fetch-models, saved ModelDiscoveryPath, AND saved ConnectionTestPath BEFORE cred lookup.
	mock.probe.FetchModelsDisabled = true
	r4 := post(FetchModelsPath, FetchModelsRequest{TenantID: "tnt_1", ProviderID: "mgw_saved"})
	var fDisabled ModelDiscoveryResult
	_ = json.Unmarshal(r4.Body.Bytes(), &fDisabled)
	if fDisabled.ErrorClass != "disabled" {
		t.Fatalf("expected disabled when fetch_models=false, got %+v", fDisabled)
	}
	r4b := post(ModelDiscoveryPath, ConnectionTestRequest{TenantID: "tnt_1", ProviderID: "mgw_saved"})
	var dDisabled ModelDiscoveryResult
	_ = json.Unmarshal(r4b.Body.Bytes(), &dDisabled)
	if dDisabled.ErrorClass != "unsupported" {
		t.Fatalf("saved ModelDiscoveryPath with fetch_models=false must return unsupported, got %+v", dDisabled)
	}
	r4c := post(ConnectionTestPath, ConnectionTestRequest{TenantID: "tnt_1", ProviderID: "mgw_saved"})
	var tDisabled ConnectionTestResult
	_ = json.Unmarshal(r4c.Body.Bytes(), &tDisabled)
	if tDisabled.OK || tDisabled.ErrorClass != "unsupported" {
		t.Fatalf("saved ConnectionTestPath with fetch_models=false must return unsupported without catalog GET, got %+v", tDisabled)
	}

	if mock.credLoads != 0 || outboundHits != 0 {
		t.Fatalf("SECURITY VIOLATION: credLoads=%d outboundHits=%d, want 0/0", mock.credLoads, outboundHits)
	}

	// 5. ProbeClient set WITHOUT AllowLoopbackProbe MUST still reject loopback URLs.
	strictProxy := &CredentialProxy{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		ModelGateway: &ModelGateway{
			Routes:      probeTestRouteResolver{},
			ProbeClient: attacker.Client(),
		},
	}
	raw, _ := json.Marshal(FetchModelsRequest{TenantID: "tnt_1", BaseURL: attacker.URL + "/v1", APIKey: "sk-temp"}) //nolint:gosec // synthetic test fixture key
	req := httptest.NewRequest(http.MethodPost, FetchModelsPath, bytes.NewReader(raw))
	req.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cpLeaf}}}
	rec := httptest.NewRecorder()
	strictProxy.ServeHTTP(rec, req)
	if outboundHits != 0 {
		t.Fatalf("ProbeClient without AllowLoopbackProbe dialed loopback: hits=%d", outboundHits)
	}

	// 6. Dial-rejected transient probe MUST report empty ContactedHosts (recorded only at GotConn/response).
	rebindLookup := func(_ context.Context, host string) ([]netip.Addr, error) {
		if host == "rebind.example" {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
		return nil, context.DeadlineExceeded
	}
	rebindProxy := &CredentialProxy{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		ModelGateway: &ModelGateway{
			Routes:      probeTestRouteResolver{},
			ProbeClient: egress.NewDirectNoLoopbackClient(rebindLookup),
		},
	}
	rawRebind, _ := json.Marshal(FetchModelsRequest{TenantID: "tnt_1", BaseURL: "https://rebind.example/v1", APIKey: "sk-temp"}) //nolint:gosec // synthetic test fixture key
	reqRebind := httptest.NewRequest(http.MethodPost, FetchModelsPath, bytes.NewReader(rawRebind))
	reqRebind.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cpLeaf}}}
	recRebind := httptest.NewRecorder()
	rebindProxy.ServeHTTP(recRebind, reqRebind)
	var rebindRes ModelDiscoveryResult
	_ = json.Unmarshal(recRebind.Body.Bytes(), &rebindRes)
	if len(rebindRes.ContactedHosts) != 0 {
		t.Fatalf("dial-rejected probe must not audit uncontacted hosts, got %v", rebindRes.ContactedHosts)
	}

	// 7. Saved native discoverModels AND testConnection MUST block DNS-to-loopback via SavedNativeProbeClient.
	var rebindHits int
	rebindSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rebindHits++
		_, _ = w.Write([]byte(`{"data":[{"id":"x"}]}`))
	}))
	defer rebindSrv.Close()
	rebindSrvURL, _ := url.Parse(rebindSrv.URL)
	rebindBase, _ := url.Parse("http://rebind.example:" + rebindSrvURL.Port() + "/v1")
	savedRebindMock := &savedProbeMock{
		credValue: "sk-saved-rebind-test",
		probe: ModelConnectionProbe{
			PluginKey: native.PluginKey,
			Active:    true,
			BaseURL:   rebindBase,
			Protocol:  wire.Chat,
			AccountID: "mga_1",
		},
	}
	savedRebindProxy := &CredentialProxy{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		ModelGateway: &ModelGateway{
			Routes:                 savedRebindMock,
			Connections:            savedRebindMock,
			Plugins:                map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Client: rebindSrv.Client()})},
			SavedNativeProbeClient: egress.NewDirectDNSNoLoopbackClient(rebindLookup),
		},
	}
	for _, ep := range []string{ModelDiscoveryPath, ConnectionTestPath} {
		rawSaved, _ := json.Marshal(ConnectionTestRequest{TenantID: "tnt_1", ProviderID: "mgw_saved"})
		rSaved := httptest.NewRequest(http.MethodPost, ep, bytes.NewReader(rawSaved))
		rSaved.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cpLeaf}}}
		wSaved := httptest.NewRecorder()
		savedRebindProxy.ServeHTTP(wSaved, rSaved)
		if wSaved.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", ep, wSaved.Code, wSaved.Body.String())
		}
		if !strings.Contains(wSaved.Body.String(), "upstream_unreachable") {
			t.Fatalf("%s expected upstream_unreachable on DNS-to-loopback rebind, got %s", ep, wSaved.Body.String())
		}
	}
	if rebindHits != 0 {
		t.Fatalf("saved native probe dialed DNS-to-loopback target: hits=%d", rebindHits)
	}

	// 8. Legacy upstream_base_url with custom prefix (/custom) MUST hit /custom/v1/models on FetchModelsPath
	// (matching saved ModelDiscoveryPath's joinUnder rules rather than versioned /custom/models).
	var seenLegacyPaths []string
	legacySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenLegacyPaths = append(seenLegacyPaths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"legacy-m1"}]}`))
	}))
	defer legacySrv.Close()
	legacyBase, _ := url.Parse(legacySrv.URL + "/custom")
	legacyMock := &savedProbeMock{
		credValue: "sk-legacy-1",
		probe: ModelConnectionProbe{
			PluginKey:         native.PluginKey,
			Active:            true,
			ProviderUpdatedAt: time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC),
			BaseURL:           legacyBase,
			PathStyle:         domain.GatewayPathStyleLegacy,
			Protocol:          wire.Chat,
			AccountID:         "mga_1",
		},
	}
	legacyProxy := &CredentialProxy{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		ModelGateway: &ModelGateway{
			Routes:                 legacyMock,
			Connections:            legacyMock,
			Plugins:                map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Client: legacySrv.Client()})},
			ProbeClient:            legacySrv.Client(),
			SavedNativeProbeClient: legacySrv.Client(),
			AllowLoopbackProbe:     true,
		},
	}
	for _, body := range []string{
		`{"tenant_id":"tnt_1","provider_id":"mgw_saved"}`,
		`{"tenant_id":"tnt_1","provider_id":"mgw_saved","chat_base_url":"` + legacySrv.URL + `/custom"}`,
		// Unselected same-origin base_url MUST NOT alter the path style of the selected saved chat_base_url.
		`{"tenant_id":"tnt_1","provider_id":"mgw_saved","base_api":"chat","chat_base_url":"` + legacySrv.URL + `/custom","base_url":"` + legacySrv.URL + `/custom/v1"}`,
	} {
		seenLegacyPaths = nil
		rLegacy := httptest.NewRequest(http.MethodPost, FetchModelsPath, strings.NewReader(body))
		rLegacy.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cpLeaf}}}
		wLegacy := httptest.NewRecorder()
		legacyProxy.ServeHTTP(wLegacy, rLegacy)
		if len(seenLegacyPaths) != 1 || seenLegacyPaths[0] != "/custom/v1/models" {
			t.Fatalf("legacy FetchModelsPath(%s) hit %v, want [/custom/v1/models]", body, seenLegacyPaths)
		}
	}
	// Transient key + new base_url alongside a saved legacy provider MUST use versioned style (/api/v4/models),
	// NOT inherit the saved legacy provider's /v1 prefix (/api/v4/v1/models).
	seenLegacyPaths = nil
	rNewBase := httptest.NewRequest(http.MethodPost, FetchModelsPath, strings.NewReader(
		`{"tenant_id":"tnt_1","provider_id":"mgw_saved","api_key":"sk-transient-new","base_url":"`+legacySrv.URL+`/api/v4"}`,
	))
	rNewBase.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cpLeaf}}}
	wNewBase := httptest.NewRecorder()
	legacyProxy.ServeHTTP(wNewBase, rNewBase)
	if len(seenLegacyPaths) != 1 || seenLegacyPaths[0] != "/api/v4/models" {
		t.Fatalf("transient base_url with saved legacy provider hit %v, want [/api/v4/models]", seenLegacyPaths)
	}

	// 9. Concurrent config/key version drift between ModelConnectionProbe and ModelCredentialAtVersion
	// MUST abort saved probes with ZERO outbound HTTP calls.
	legacyMock.versionDrift = true
	seenLegacyPaths = nil
	for _, ep := range []string{ModelDiscoveryPath, ConnectionTestPath} {
		rawDrift, _ := json.Marshal(ConnectionTestRequest{TenantID: "tnt_1", ProviderID: "mgw_saved"})
		rDrift := httptest.NewRequest(http.MethodPost, ep, bytes.NewReader(rawDrift))
		rDrift.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cpLeaf}}}
		wDrift := httptest.NewRecorder()
		legacyProxy.ServeHTTP(wDrift, rDrift)
		if !strings.Contains(wDrift.Body.String(), "no_credential") {
			t.Fatalf("%s expected no_credential on concurrent version drift, got %s", ep, wDrift.Body.String())
		}
	}
	if len(seenLegacyPaths) != 0 {
		t.Fatalf("version drift must abort with ZERO outbound calls, saw %v", seenLegacyPaths)
	}
}

func TestContentRoutingPreservesRoomyPartition(t *testing.T) {
	g := &ModelGateway{}
	p := &CredentialProxy{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), ModelGateway: g}
	rt := ModelRoute{
		ContentRoutingEnabled: true,
		ContentRouting: &domain.ContentRoutingPolicy{
			Rules: []domain.ContentRoutingRule{
				{Name: "prefer-small", Keywords: []string{"urgent"}, TargetMemberIndex: 0},
			},
		},
		MemberIndexes: []int{0, 1},
	}
	small := route.Candidate{Member: 0, ProviderID: "p_small", AccountID: "a1", BackendModel: "m-8k", ContextTokens: 8_000}
	large := route.Candidate{Member: 1, ProviderID: "p_large", AccountID: "a2", BackendModel: "m-200k", ContextTokens: 200_000}
	body := []byte(`{"model":"auto","messages":[{"role":"user","content":"urgent request"}]}`)
	// Ordered already placed large ahead of small via OrderWithPolicy; reqTokens=50000 exceeds small's 8k context.
	got, _, matched, _ := g.applyContentRouting(context.Background(), p, httptest.NewRequest(http.MethodPost, "/m/chat/v1/chat/completions", nil),
		wire.Chat, ModelCaller{Upstream: Upstream{TenantID: "tnt_1"}}, rt, []route.Candidate{large, small}, body, 50_000)
	if !matched {
		t.Fatal("expected content routing rule to match")
	}
	if got[0].ProviderID != "p_large" || got[1].ProviderID != "p_small" {
		t.Fatalf("content routing must NOT promote too-small member ahead of fitting member, got %+v", got)
	}
	// When reqTokens=1000 fits both, content routing DOES promote member 0 ahead of member 1.
	gotSmallReq, _, matched, _ := g.applyContentRouting(context.Background(), p, httptest.NewRequest(http.MethodPost, "/m/chat/v1/chat/completions", nil),
		wire.Chat, ModelCaller{Upstream: Upstream{TenantID: "tnt_1"}}, rt, []route.Candidate{large, small}, body, 1_000)
	if !matched || gotSmallReq[0].ProviderID != "p_small" {
		t.Fatalf("content routing should promote fitting target member, got %+v", gotSmallReq)
	}
}
