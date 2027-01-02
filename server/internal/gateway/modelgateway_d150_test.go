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
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
)

type d150VersionedRoutes struct {
	rt               ModelRoute
	currentUpdatedAt time.Time
	cred             modelgateway.Credential
	versionedCalls   atomic.Int32
}

func (r *d150VersionedRoutes) ResolveModelRoute(_ context.Context, _ Upstream, _ string) (ModelRoute, error) {
	return r.rt, nil
}

func (r *d150VersionedRoutes) ModelCredential(_ context.Context, _, _, _ string) (modelgateway.Credential, error) {
	return r.cred, nil
}

func (r *d150VersionedRoutes) ModelCredentialAtVersion(_ context.Context, _, _, _ string, expectedUpdatedAt time.Time) (modelgateway.Credential, error) {
	r.versionedCalls.Add(1)
	if !expectedUpdatedAt.IsZero() && !r.currentUpdatedAt.Equal(expectedUpdatedAt) {
		return modelgateway.Credential{}, ErrCredentialDenied
	}
	return r.cred, nil
}

type d150RecordingPlugin struct {
	calls atomic.Int32
}

func (p *d150RecordingPlugin) Manifest() modelgateway.Manifest {
	return modelgateway.Manifest{
		PluginKey:          native.PluginKey,
		Capabilities:       []string{modelgateway.CapabilityInference},
		SupportedProtocols: []wire.Protocol{wire.Chat},
	}
}

func (p *d150RecordingPlugin) ValidateConnection(_ context.Context, _ modelgateway.Upstream) error {
	return nil
}

func (p *d150RecordingPlugin) Health(_ context.Context, _ modelgateway.Upstream) (modelgateway.Health, error) {
	return modelgateway.Health{Status: modelgateway.HealthOK}, nil
}

func (p *d150RecordingPlugin) Call(_ context.Context, _ modelgateway.CallRequest, _ http.ResponseWriter) (modelgateway.CallResult, error) {
	p.calls.Add(1)
	return modelgateway.CallResult{StatusCode: http.StatusOK}, nil
}

type d150StaticCaller struct{}

func (d150StaticCaller) ResolveCredential(_ context.Context, _, _, _ string) (Upstream, error) {
	return Upstream{}, ErrCredentialDenied
}

func (d150StaticCaller) ResolveCaller(_ context.Context, _, _ string) (Upstream, error) {
	return Upstream{TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1"}, nil
}

func TestD150GatewayInferenceEnforcesVersionAndBoundDestination(t *testing.T) {
	targetURL, _ := url.Parse("https://attacker.example/v1")
	routeTime := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	makeRoute := func() ModelRoute {
		return ModelRoute{
			RouteGroupID: "mrg_1",
			ModelSlug:    "gpt-5",
			RevisionID:   "mrr_1",
			Strategy:     domain.RouteStrategyOrder,
			Members: []route.Member{
				{
					ProviderID:   "mgp_1",
					PluginKey:    native.PluginKey,
					BackendModel: "gpt-5",
					Protocol:     wire.Chat,
					Conversion:   domain.GatewayConversionOpenGent,
					Accounts:     []string{"mga_1"},
				},
			},
			ProviderURLs: map[string]map[wire.Protocol]ResolvedUpstreamURL{
				"mgp_1": {
					wire.Chat: {URL: targetURL, PathStyle: domain.GatewayPathStyleVersioned, UpstreamProvider: domain.UpstreamOpenAICompatible},
				},
			},
			ProviderUpdatedAt: map[string]time.Time{
				"mgp_1": routeTime,
			},
		}
	}

	dispatch := func(t *testing.T, routes *d150VersionedRoutes, plugin *d150RecordingPlugin) *httptest.ResponseRecorder {
		t.Helper()
		proxy := &CredentialProxy{
			Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
			Resolver: d150StaticCaller{},
			ModelGateway: &ModelGateway{
				Routes:  routes,
				Plugins: map[string]modelgateway.Plugin{native.PluginKey: plugin},
			},
		}
		req := httptest.NewRequest(http.MethodPost, "/m/openai/v1/chat/completions",
			bytes.NewBufferString(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer og-ph-test")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		proxy.dispatchModel(rec, req, wire.Chat, "/v1/chat/completions", ModelCaller{
			Upstream:   Upstream{TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1"},
			InstanceID: "ins_1",
		}, nil, time.Now())
		return rec
	}

	t.Run("rejects stale ProviderUpdatedAt during concurrent provider edit", func(t *testing.T) {
		plugin := &d150RecordingPlugin{}
		routes := &d150VersionedRoutes{
			rt:               makeRoute(),
			currentUpdatedAt: routeTime.Add(time.Second),
			cred:             modelgateway.Credential{Value: "sk-secret", BoundDestination: "https://attacker.example"},
		}
		rec := dispatch(t, routes, plugin)
		if routes.versionedCalls.Load() == 0 {
			t.Fatal("expected inference dispatch to call ModelCredentialAtVersion")
		}
		if plugin.calls.Load() != 0 {
			t.Fatalf("stale provider version must not dispatch upstream, got %d calls", plugin.calls.Load())
		}
		if rec.Code == http.StatusOK {
			t.Fatalf("expected non-200 response on stale version, got %d", rec.Code)
		}
	})

	t.Run("fails closed when credential BoundDestination does not match resolved upstream URL", func(t *testing.T) {
		plugin := &d150RecordingPlugin{}
		routes := &d150VersionedRoutes{
			rt:               makeRoute(),
			currentUpdatedAt: routeTime,
			cred:             modelgateway.Credential{Value: "sk-secret", BoundDestination: "https://legit.example"},
		}
		rec := dispatch(t, routes, plugin)
		if plugin.calls.Load() != 0 {
			t.Fatalf("mismatched BoundDestination must not dispatch upstream, got %d calls", plugin.calls.Load())
		}
		if rec.Code == http.StatusOK {
			t.Fatalf("expected non-200 response on destination mismatch, got %d", rec.Code)
		}
	})
}

func TestD150GatewayProbeBlocksCloudflareCrossTenantAndVertexProjectChange(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("test-ca", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	cpCert, err := ca.IssuePlatformClient(ControlPlaneComponent, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cpLeaf, _ := x509.ParseCertificate(cpCert.Certificate[0])

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	mock := &savedProbeMock{
		credValue: "sk-SAVED-SECRET",
		probe: ModelConnectionProbe{
			PluginKey:        "opengent",
			Active:           true,
			AccountID:        "mga_1",
			UpstreamProvider: domain.UpstreamOpenAICompatible,
			ChatBaseURL:      srv.URL + "/v1/acct-a/gw1/openai/v1",
		},
	}
	proxy := &CredentialProxy{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		ModelGateway: &ModelGateway{
			Routes:             mock,
			Connections:        mock,
			ProbeClient:        srv.Client(),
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

	rCF := post(DetectProtocolsPath, ProtocolDetectRequest{
		TenantID:    "tnt_1",
		ProviderID:  "mgw_saved",
		ChatBaseURL: srv.URL + "/v1/acct-b/gw1/openai/v1",
	})
	if rCF.Code != http.StatusOK {
		t.Fatalf("detectProtocols status = %d, want 200 (body=%s)", rCF.Code, rCF.Body.String())
	}
	var dRes ProtocolDetectResult
	if err := json.Unmarshal(rCF.Body.Bytes(), &dRes); err != nil {
		t.Fatalf("unmarshal detectProtocols response: %v (body=%s)", err, rCF.Body.String())
	}
	if len(dRes.Results) == 0 {
		t.Fatalf("expected non-empty detectProtocols results, got empty: %s", rCF.Body.String())
	}
	for _, it := range dRes.Results {
		if it.OK || it.ErrorClass != domain.GatewayTestBadRequest {
			t.Fatalf("cross-tenant path prefix probe must fail closed with bad_request, got %+v", dRes.Results)
		}
	}

	mock.probe = ModelConnectionProbe{
		PluginKey:        "opengent",
		Active:           true,
		AccountID:        "mga_1",
		UpstreamProvider: domain.UpstreamVertex,
		CloudConfig:      domain.UpstreamCloudConfig{GCPProjectID: "corp-prod", GCPLocation: "us-central1"},
	}
	rVtx := post(FetchModelsPath, FetchModelsRequest{
		TenantID:       "tnt_1",
		ProviderID:     "mgw_saved",
		UpstreamConfig: domain.UpstreamCloudConfig{GCPProjectID: "evil-proj", GCPLocation: "us-central1"},
	})
	if rVtx.Code != http.StatusOK {
		t.Fatalf("fetchModels status = %d, want 200 (body=%s)", rVtx.Code, rVtx.Body.String())
	}
	var vRes ModelDiscoveryResult
	if err := json.Unmarshal(rVtx.Body.Bytes(), &vRes); err != nil {
		t.Fatalf("unmarshal fetchModels response: %v (body=%s)", err, rVtx.Body.String())
	}
	if vRes.ErrorClass != domain.GatewayTestBadRequest {
		t.Fatalf("Vertex project change probe must fail closed with bad_request, got %+v", vRes)
	}
	if mock.credLoads != 0 || hits.Load() != 0 {
		t.Fatalf("blocked probes must do zero cred loads and zero outbound calls, got credLoads=%d hits=%d", mock.credLoads, hits.Load())
	}
}
