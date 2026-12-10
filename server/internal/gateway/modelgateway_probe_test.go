package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi/cliproxyapitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api/sub2apitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	probeNativeKey = "sk-ant-PROBE-SECRET-NATIVE"
	probeCPAKey    = "sk-cpa-PROBE-SECRET-CPA"
	probeNewAPIKey = "napiPROBESECRETNEWAPI"
	probeSub2Key   = "sk-s2a-PROBE-SECRET-SUB2"
)

type probeFake struct {
	conns map[string]ModelConnectionProbe
	keys  map[string]string
}

func (f *probeFake) ModelConnectionProbe(_ context.Context, tenantID, providerID string) (ModelConnectionProbe, error) {
	c, ok := f.conns[providerID]
	if tenantID != "tnt_x" || !ok {
		return ModelConnectionProbe{}, ErrModelConnectionNotFound
	}
	return c, nil
}

func (f *probeFake) ResolveModelRoute(context.Context, Upstream, string) (ModelRoute, error) {
	return ModelRoute{}, ErrModelRouteNotFound
}

func (f *probeFake) ModelCredential(_ context.Context, tenantID, providerID, accountID string) (modelgateway.Credential, error) {
	k, ok := f.keys[providerID+"/"+accountID]
	if tenantID != "tnt_x" || !ok {
		return modelgateway.Credential{}, ErrCredentialDenied
	}
	return modelgateway.Credential{Value: k}, nil
}

func probeNative(t *testing.T, delay time.Duration) *url.URL {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		switch {
		case r.Method != http.MethodGet || r.URL.Path != "/v1/models":
			http.NotFound(w, r)
		case r.Header.Get("X-Api-Key") != probeNativeKey:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"type":"error","error":{"message":"SECRET_UPSTREAM_ERROR"}}`)
		default:
			_, _ = io.WriteString(w, `{"data":[]}`)
		}
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	return u
}

type probeEnv struct {
	*credEnv
	fake *probeFake
}

func newProbeEnv(t *testing.T) *probeEnv {
	t.Helper()
	up := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(up.Close)
	e := newCredEnv(t, up, false)
	fake := &probeFake{conns: map[string]ModelConnectionProbe{}, keys: map[string]string{}}
	opt := connector.Options{Logger: e.proxy.Logger}
	e.proxy.ModelGateway = &ModelGateway{
		Routes: fake, Connections: fake, TestTimeout: 2 * time.Second,
		Plugins: map[string]modelgateway.Plugin{
			native.PluginKey:      native.New(native.Options{Logger: e.proxy.Logger}),
			cliproxyapi.PluginKey: cliproxyapi.New(opt),
			newapi.PluginKey:      newapi.New(opt),
			sub2api.PluginKey:     sub2api.New(opt),
		},
	}
	return &probeEnv{credEnv: e, fake: fake}
}

func (e *probeEnv) controlClient(t *testing.T, name string) *ConnectionTestClient {
	t.Helper()
	cert, err := e.ca.IssuePlatformClient(name, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return NewConnectionTestClient(strings.TrimPrefix(e.srv.URL, "https://"), "credentials.test", cert, e.ca)
}

func (e *probeEnv) post(t *testing.T, cert tls.Certificate, body string) (int, string) {
	t.Helper()
	resp, err := e.clientWith(cert).Post(e.srv.URL+ConnectionTestPath, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, string(raw)
}

func TestConnectionTestRequiresControlPlaneCertificate(t *testing.T) {
	e := newProbeEnv(t)
	e.fake.conns["mgw_1"] = ModelConnectionProbe{PluginKey: native.PluginKey, Active: true, BaseURL: probeNative(t, 0), Protocol: wire.Anthropic, AccountID: "mga_a"}
	e.fake.keys["mgw_1/mga_a"] = probeNativeKey
	body := `{"tenant_id":"tnt_x","provider_id":"mgw_1"}`
	if status, _ := e.post(t, e.cert, body); status != http.StatusForbidden {
		t.Fatalf("instance certificate: %d", status)
	}
	gw, err := e.ca.IssuePlatformClient("gateway", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := e.post(t, gw, body); status != http.StatusForbidden {
		t.Fatalf("gateway certificate: %d", status)
	}
	cp, err := e.ca.IssuePlatformClient(ControlPlaneComponent, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if status, raw := e.post(t, cp, `{"tenant_id":"tnt_x"}`); status != http.StatusBadRequest {
		t.Fatalf("missing provider: %d %s", status, raw)
	}
	resp, err := e.clientWith(cp).Get(e.srv.URL + ConnectionTestPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", resp.StatusCode)
	}
	res, err := e.controlClient(t, ControlPlaneComponent).TestModelConnection(context.Background(), "tnt_x", "mgw_1")
	if err != nil || !res.OK || res.ErrorClass != "" || res.CheckedAt.IsZero() || res.LatencyMS < 0 {
		t.Fatalf("control plane: %+v %v", res, err)
	}

	e.proxy.ModelGateway = nil
	if _, err := e.controlClient(t, ControlPlaneComponent).TestModelConnection(context.Background(), "tnt_x", "mgw_1"); !errors.Is(err, ErrModelGatewayUnavailable) {
		t.Fatalf("model gateway disabled: %v", err)
	}
}

func TestConnectionTestScopesTenant(t *testing.T) {
	e := newProbeEnv(t)
	e.fake.conns["mgw_1"] = ModelConnectionProbe{PluginKey: native.PluginKey, Active: true, BaseURL: probeNative(t, 0), Protocol: wire.Anthropic, AccountID: "mga_a"}
	e.fake.keys["mgw_1/mga_a"] = probeNativeKey
	c := e.controlClient(t, ControlPlaneComponent)
	for _, tc := range []struct{ tenant, provider string }{{"tnt_other", "mgw_1"}, {"tnt_x", "mgw_missing"}} {
		if _, err := c.TestModelConnection(context.Background(), tc.tenant, tc.provider); !errors.Is(err, ErrModelConnectionNotFound) {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
}

func TestConnectionTestPlugins(t *testing.T) {
	e := newProbeEnv(t)
	e.proxy.ModelGateway.TestTimeout = 300 * time.Millisecond
	cpa := cliproxyapitest.New(t, cliproxyapitest.Options{InferenceKeys: []string{probeCPAKey}})
	napi := newapitest.New(t, newapitest.Options{Tokens: []string{probeNewAPIKey}})
	s2a := sub2apitest.New(t, sub2apitest.Options{InferenceKeys: []string{probeSub2Key}})
	parse := func(raw string) *url.URL { u, _ := url.Parse(raw); return u }
	nat := probeNative(t, 0)
	conns := map[string]ModelConnectionProbe{
		"mgw_native":   {PluginKey: native.PluginKey, Active: true, BaseURL: nat, Protocol: wire.Anthropic, AccountID: "mga_a"},
		"mgw_native_x": {PluginKey: native.PluginKey, Active: true, BaseURL: nat, Protocol: wire.Anthropic, AccountID: "mga_wrong"},
		"mgw_cpa":      {PluginKey: cliproxyapi.PluginKey, External: true, Active: true, BaseURL: parse(cpa.URL)},
		"mgw_cpa_x":    {PluginKey: cliproxyapi.PluginKey, External: true, Active: true, BaseURL: parse(cpa.URL)},
		"mgw_napi":     {PluginKey: newapi.PluginKey, External: true, Active: true, BaseURL: parse(napi.URL)},
		"mgw_napi_x":   {PluginKey: newapi.PluginKey, External: true, Active: true, BaseURL: parse(napi.URL)},
		"mgw_s2a":      {PluginKey: sub2api.PluginKey, External: true, Active: true, BaseURL: parse(s2a.URL)},
		"mgw_s2a_x":    {PluginKey: sub2api.PluginKey, External: true, Active: true, BaseURL: parse(s2a.URL)},
		"mgw_slow":     {PluginKey: native.PluginKey, Active: true, BaseURL: probeNative(t, 5*time.Second), Protocol: wire.Anthropic, AccountID: "mga_a"},
		"mgw_off":      {PluginKey: cliproxyapi.PluginKey, External: true, Active: false, BaseURL: parse(cpa.URL)},
		"mgw_unknown":  {PluginKey: "unregistered", External: true, Active: true, BaseURL: parse(cpa.URL)},
		"mgw_noaddr":   {PluginKey: native.PluginKey, Active: true, Protocol: wire.Anthropic, AccountID: "mga_a"},
		"mgw_noacct":   {PluginKey: native.PluginKey, Active: true, BaseURL: nat, Protocol: wire.Anthropic},
		"mgw_revoked":  {PluginKey: cliproxyapi.PluginKey, External: true, Active: true, BaseURL: parse(cpa.URL)},
	}
	e.fake.conns = conns
	for id, k := range map[string]string{
		"mgw_native/mga_a": probeNativeKey, "mgw_native_x/mga_wrong": "sk-ant-WRONG", "mgw_slow/mga_a": probeNativeKey,
		"mgw_cpa/": probeCPAKey, "mgw_cpa_x/": "sk-cpa-WRONG", "mgw_napi/": probeNewAPIKey, "mgw_napi_x/": "napiWRONG",
		"mgw_s2a/": probeSub2Key, "mgw_s2a_x/": "sk-s2a-WRONG", "mgw_off/": probeCPAKey, "mgw_unknown/": probeCPAKey,
		"mgw_noaddr/mga_a": probeNativeKey,
	} {
		e.fake.keys[id] = k
	}
	want := map[string]string{
		"mgw_native": "", "mgw_native_x": domain.GatewayTestAuth,
		"mgw_cpa": "", "mgw_cpa_x": domain.GatewayTestAuth,
		"mgw_napi": "", "mgw_napi_x": domain.GatewayTestAuth,
		"mgw_s2a": "", "mgw_s2a_x": domain.GatewayTestAuth,
		"mgw_slow": domain.GatewayTestTimeout, "mgw_off": domain.GatewayTestDisabled,
		"mgw_unknown": domain.GatewayTestPluginUnavailable, "mgw_noaddr": domain.GatewayTestNoAddress,
		"mgw_noacct": domain.GatewayTestNoCredential, "mgw_revoked": domain.GatewayTestNoCredential,
	}
	c := e.controlClient(t, ControlPlaneComponent)
	var all bytes.Buffer
	for id, class := range want {
		res, err := c.TestModelConnection(context.Background(), "tnt_x", id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if res.OK != (class == "") || res.ErrorClass != class || res.CheckedAt.IsZero() {
			t.Errorf("%s: %+v, want %q", id, res, class)
		}
		if id == "mgw_slow" && res.LatencyMS > 3000 {
			t.Errorf("timeout not bounded: %+v", res)
		}
		raw, _ := json.Marshal(res)
		all.Write(raw)
	}
	all.WriteString(e.logs.String())
	for _, s := range []string{probeNativeKey, probeCPAKey, probeNewAPIKey, probeSub2Key, "WRONG", "SECRET_UPSTREAM_ERROR", "127.0.0.1"} {
		if strings.Contains(all.String(), s) {
			t.Fatalf("%q leaked into the results or logs:\n%s", s, all.String())
		}
	}
	for _, r := range cpa.Requests() {
		if strings.Contains(r.Path, "management") {
			t.Errorf("CLIProxyAPI saw %+v", r)
		}
	}
	if len(napi.Requests()) == 0 || len(s2a.Requests()) == 0 {
		t.Fatal("the connectors were not probed")
	}
}

func TestConnectionTestErrorClass(t *testing.T) {
	ctx := context.Background()
	expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancel()
	cases := []struct {
		ctx  context.Context
		err  error
		want string
	}{
		{ctx, modelgateway.NewError(modelgateway.ErrorAuth, 401, nil), domain.GatewayTestAuth},
		{ctx, modelgateway.NewError(modelgateway.ErrorRateLimited, 429, nil), domain.GatewayTestRateLimited},
		{ctx, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, 502, nil), domain.GatewayTestUpstreamHTTP},
		{ctx, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, 0, nil), domain.GatewayTestUpstreamUnreachable},
		{ctx, modelgateway.NewError(modelgateway.ErrorBadRequest, 404, nil), domain.GatewayTestBadRequest},
		{ctx, modelgateway.ErrUnsupported, domain.GatewayTestUnsupported},
		{ctx, fmt.Errorf("boom"), domain.GatewayTestInternal},
		{expired, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, 0, nil), domain.GatewayTestTimeout},
	}
	for _, tc := range cases {
		if got := testErrorClass(tc.ctx, tc.err); got != tc.want {
			t.Errorf("%v: %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestFetchTransientModelsModelsURLCleared(t *testing.T) {
	var (
		mu    sync.Mutex
		paths []string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/custom-list" {
			_, _ = w.Write([]byte(`{"data":[{"id":"old-catalog-only"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"default-catalog-model"}]}`))
	}))
	defer upstream.Close()

	e := newProbeEnv(t)
	e.proxy.ModelGateway.ProbeClient = upstream.Client()
	e.proxy.ModelGateway.AllowLoopbackProbe = true
	baseU, _ := url.Parse(upstream.URL + "/v1")
	e.fake.conns["mgw_saved"] = ModelConnectionProbe{
		PluginKey:   native.PluginKey,
		Active:      true,
		BaseURL:     baseU,
		ChatBaseURL: upstream.URL + "/v1",
		ModelsURL:   upstream.URL + "/v1/custom-list",
		BaseAPI:     "chat",
		Protocol:    wire.Chat,
		AccountID:   "mga_1",
	}
	e.fake.keys["mgw_saved/mga_1"] = "sk-saved-key"

	c := e.controlClient(t, ControlPlaneComponent)
	resSaved, err := c.FetchUpstreamModels(context.Background(), FetchModelsRequest{
		TenantID:   "tnt_x",
		ProviderID: "mgw_saved",
		BaseAPI:    "chat",
	})
	if err != nil || resSaved.ErrorClass != "" || len(resSaved.Models) != 1 || resSaved.Models[0].ID != "old-catalog-only" {
		t.Fatalf("omitted models_url = %+v (err=%v), want old-catalog-only", resSaved, err)
	}
	resCleared, err := c.FetchUpstreamModels(context.Background(), FetchModelsRequest{
		TenantID:         "tnt_x",
		ProviderID:       "mgw_saved",
		BaseAPI:          "chat",
		ModelsURLCleared: true,
	})
	if err != nil || resCleared.ErrorClass != "" || len(resCleared.Models) != 1 || resCleared.Models[0].ID != "default-catalog-model" {
		t.Fatalf("cleared models_url = %+v (err=%v), want default-catalog-model", resCleared, err)
	}
	mu.Lock()
	gotPaths := append([]string(nil), paths...)
	mu.Unlock()
	if len(gotPaths) != 2 || gotPaths[0] != "/v1/custom-list" || gotPaths[1] != "/v1/models" {
		t.Fatalf("upstream paths = %v, want [/v1/custom-list /v1/models]", gotPaths)
	}

	var anthropicHits atomic.Int32
	retiredAnthropic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		anthropicHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}]}`))
	}))
	defer retiredAnthropic.Close()

	e.fake.conns["mgw_saved_multi"] = ModelConnectionProbe{
		PluginKey:        native.PluginKey,
		Active:           true,
		BaseURL:          baseU,
		ChatBaseURL:      upstream.URL + "/v1",
		AnthropicBaseURL: retiredAnthropic.URL,
		BaseAPI:          "chat",
		Protocol:         wire.Chat,
		AccountID:        "mga_1",
	}
	e.fake.keys["mgw_saved_multi/mga_1"] = "sk-saved-key"
	detRes, err := c.DetectProtocols(context.Background(), ProtocolDetectRequest{
		TenantID:                "tnt_x",
		ProviderID:              "mgw_saved_multi",
		BaseAPI:                 "chat",
		BaseURL:                 upstream.URL + "/v1",
		ChatBaseURL:             upstream.URL + "/v1",
		AnthropicBaseURLCleared: true,
		Model:                   "default-catalog-model",
		FetchModelsDisabled:     true,
	})
	if err != nil {
		t.Fatalf("DetectProtocols with AnthropicBaseURLCleared: %v", err)
	}
	if anthropicHits.Load() != 0 {
		t.Fatalf("retired Anthropic URL was probed %d times, want 0", anthropicHits.Load())
	}
	for _, r := range detRes.Results {
		if r.Protocol == "anthropic" && (r.BaseURL != "" || r.ErrorClass != domain.GatewayTestNoAddress) {
			t.Fatalf("DetectProtocols resurrected cleared Anthropic URL in result: %+v", r)
		}
	}

	var oldHits, respHits atomic.Int32
	multiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/old/"):
			oldHits.Add(1)
			_, _ = w.Write([]byte(`{"data":[{"id":"stale-old-model"}]}`))
		case r.URL.Path == "/resp/v1/models":
			respHits.Add(1)
			_, _ = w.Write([]byte(`{"data":[{"id":"resp-only-model"}]}`))
		case r.URL.Path == "/resp/v1/responses":
			respHits.Add(1)
			_, _ = w.Write([]byte(`{"id":"resp_1","object":"response","output":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer multiSrv.Close()

	oldBaseU, _ := url.Parse(multiSrv.URL + "/old/v1")
	e.fake.conns["mgw_saved_chat_resp"] = ModelConnectionProbe{
		PluginKey:        native.PluginKey,
		Active:           true,
		BaseURL:          oldBaseU,
		ChatBaseURL:      multiSrv.URL + "/old/v1",
		ResponsesBaseURL: multiSrv.URL + "/resp/v1",
		BaseAPI:          "chat",
		Protocol:         wire.Chat,
		AccountID:        "mga_1",
	}
	e.fake.keys["mgw_saved_chat_resp/mga_1"] = "sk-saved-key"

	detClearedChat, err := c.DetectProtocols(context.Background(), ProtocolDetectRequest{
		TenantID:            "tnt_x",
		ProviderID:          "mgw_saved_chat_resp",
		BaseAPI:             "chat",
		ChatBaseURLCleared:  true,
		Model:               "resp-only-model",
		FetchModelsDisabled: true,
	})
	if err != nil {
		t.Fatalf("DetectProtocols with ChatBaseURLCleared: %v", err)
	}
	for _, r := range detClearedChat.Results {
		if r.Protocol == "chat" && (r.BaseURL != "" || r.ErrorClass != domain.GatewayTestNoAddress) {
			t.Fatalf("cleared Chat was re-derived from saved.BaseURL: %+v", r)
		}
		if r.Protocol == "responses" && !r.OK {
			t.Fatalf("surviving Responses should succeed, got %+v", r)
		}
	}
	fetchClearedChat, err := c.FetchUpstreamModels(context.Background(), FetchModelsRequest{
		TenantID:           "tnt_x",
		ProviderID:         "mgw_saved_chat_resp",
		BaseAPI:            "chat",
		ChatBaseURLCleared: true,
	})
	if err != nil || fetchClearedChat.ErrorClass != "" || len(fetchClearedChat.Models) != 1 || fetchClearedChat.Models[0].ID != "resp-only-model" {
		t.Fatalf("FetchUpstreamModels with ChatBaseURLCleared = %+v (err=%v), want resp-only-model", fetchClearedChat, err)
	}
	if oldHits.Load() != 0 || respHits.Load() < 2 {
		t.Fatalf("oldHits=%d (want 0), respHits=%d (want >=2)", oldHits.Load(), respHits.Load())
	}

	e.fake.conns["mgw_legacy_only"] = ModelConnectionProbe{
		PluginKey: native.PluginKey,
		Active:    true,
		BaseURL:   oldBaseU,
		PathStyle: domain.GatewayPathStyleLegacy,
		BaseAPI:   "chat",
		Protocol:  wire.Chat,
		AccountID: "mga_1",
	}
	e.fake.keys["mgw_legacy_only/mga_1"] = "sk-saved-key"
	detClearedLegacy, err := c.DetectProtocols(context.Background(), ProtocolDetectRequest{
		TenantID:            "tnt_x",
		ProviderID:          "mgw_legacy_only",
		BaseAPI:             "chat",
		BaseURLCleared:      true,
		FetchModelsDisabled: true,
	})
	if err != nil {
		t.Fatalf("DetectProtocols with BaseURLCleared: %v", err)
	}
	for _, r := range detClearedLegacy.Results {
		if r.ErrorClass != domain.GatewayTestNoAddress || r.BaseURL != "" {
			t.Fatalf("legacy provider with BaseURLCleared must return no_address, got %+v", r)
		}
	}
	fetchClearedLegacy, err := c.FetchUpstreamModels(context.Background(), FetchModelsRequest{
		TenantID:       "tnt_x",
		ProviderID:     "mgw_legacy_only",
		BaseAPI:        "chat",
		BaseURLCleared: true,
	})
	if err != nil || fetchClearedLegacy.ErrorClass != domain.GatewayTestNoAddress {
		t.Fatalf("FetchUpstreamModels legacy BaseURLCleared = %+v (err=%v), want no_address", fetchClearedLegacy, err)
	}
	if oldHits.Load() != 0 {
		t.Fatalf("legacy cleared URL was probed %d times, want 0", oldHits.Load())
	}

	e.fake.conns["mgw_legacy_no_acct"] = ModelConnectionProbe{
		PluginKey: native.PluginKey,
		Active:    true,
		BaseURL:   oldBaseU,
		PathStyle: domain.GatewayPathStyleLegacy,
		BaseAPI:   "chat",
		Protocol:  wire.Chat,
		AccountID: "",
	}
	detNoAcct, err := c.DetectProtocols(context.Background(), ProtocolDetectRequest{
		TenantID:            "tnt_x",
		ProviderID:          "mgw_legacy_no_acct",
		BaseAPI:             "chat",
		BaseURLCleared:      true,
		FetchModelsDisabled: true,
	})
	if err != nil {
		t.Fatalf("DetectProtocols legacy no_acct BaseURLCleared: %v", err)
	}
	for _, r := range detNoAcct.Results {
		if r.ErrorClass != domain.GatewayTestNoAddress {
			t.Fatalf("cleared legacy provider with no account = %+v, want no_address", r)
		}
	}

	// Legacy single-base saved provider must accept equivalent per-protocol overrides (e.g. responses with /v1).
	var legacyModelsHits, legacyRespHits atomic.Int32
	legacySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			legacyModelsHits.Add(1)
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o-mini"}]}`))
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"id":"chatcmpl-1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}]}`))
		case "/v1/responses":
			legacyRespHits.Add(1)
			_, _ = w.Write([]byte(`{"id":"resp_1","object":"response","output":[]}`))
		case "/v1/messages":
			_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer legacySrv.Close()

	legacyRootU, _ := url.Parse(legacySrv.URL)
	e.fake.conns["mgw_legacy_root"] = ModelConnectionProbe{
		PluginKey: native.PluginKey,
		Active:    true,
		BaseURL:   legacyRootU,
		PathStyle: domain.GatewayPathStyleLegacy,
		BaseAPI:   "chat",
		Protocol:  wire.Chat,
		AccountID: "mga_1",
	}
	e.fake.keys["mgw_legacy_root/mga_1"] = "sk-saved-key"

	fetchLegacyMig, err := c.FetchUpstreamModels(context.Background(), FetchModelsRequest{
		TenantID:         "tnt_x",
		ProviderID:       "mgw_legacy_root",
		BaseURL:          legacySrv.URL,
		BaseAPI:          "chat",
		ChatBaseURL:      legacySrv.URL,
		ResponsesBaseURL: legacySrv.URL + "/v1",
		AnthropicBaseURL: legacySrv.URL,
	})
	if err != nil || fetchLegacyMig.ErrorClass != "" || len(fetchLegacyMig.Models) != 1 || fetchLegacyMig.Models[0].ID != "gpt-4o-mini" {
		t.Fatalf("FetchUpstreamModels legacy equivalent overrides = %+v (err=%v), want gpt-4o-mini", fetchLegacyMig, err)
	}
	detLegacyMig, err := c.DetectProtocols(context.Background(), ProtocolDetectRequest{
		TenantID:         "tnt_x",
		ProviderID:       "mgw_legacy_root",
		BaseURL:          legacySrv.URL,
		BaseAPI:          "chat",
		ChatBaseURL:      legacySrv.URL,
		ResponsesBaseURL: legacySrv.URL + "/v1",
		AnthropicBaseURL: legacySrv.URL,
		Model:            "gpt-4o-mini",
	})
	if err != nil {
		t.Fatalf("DetectProtocols legacy equivalent overrides: %v", err)
	}
	for _, r := range detLegacyMig.Results {
		if !r.OK {
			t.Fatalf("DetectProtocols legacy equivalent overrides failed for %s: %+v", r.Protocol, r)
		}
	}
	if legacyModelsHits.Load() < 1 || legacyRespHits.Load() < 1 {
		t.Fatalf("expected hits on /v1/models (%d) and /v1/responses (%d)", legacyModelsHits.Load(), legacyRespHits.Load())
	}
}

func TestDetectProtocolsAggregatorPerProtocolModelFallback(t *testing.T) {
	// Simulates a multi-model aggregator (like tokenrhythm.studio) where early models such as
	// glm-5.1 and minimax-m2.7 support Chat + Anthropic only (rejecting /v1/responses with 400),
	// while other models (deepseek-v4-flash / qwen3.7-flash) support /v1/responses.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[` +
				`{"id":"glm-5.1"},` +
				`{"id":"minimax-m2.7"},` +
				`{"id":"minimax-m2.6-flash"},` +
				`{"id":"qwen-image-2.0"},` +
				`{"id":"deepseek-v4-flash-0731"},` +
				`{"id":"qwen3.7-flash"}` +
				`]}`))
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"id":"chatcmpl-1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}]}`))
		case "/v1/messages":
			_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}]}`))
		case "/v1/responses":
			var body struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Model == "glm-5.1" || strings.HasPrefix(body.Model, "minimax") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"model does not support responses"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"resp_1","object":"response","output":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	e := newProbeEnv(t)
	e.proxy.ModelGateway.ProbeClient = upstream.Client()
	e.proxy.ModelGateway.AllowLoopbackProbe = true
	c := e.controlClient(t, ControlPlaneComponent)

	// 1. Blank model: must not get stuck on minimax-* (which fails /v1/responses with 400);
	// must fall back across families and detect all 3 protocols as OK.
	det, err := c.DetectProtocols(context.Background(), ProtocolDetectRequest{
		TenantID: "tnt_x",
		BaseURL:  upstream.URL + "/v1",
		BaseAPI:  "chat",
		APIKey:   "sk-tr-test",
	})
	if err != nil {
		t.Fatalf("DetectProtocols aggregator: %v", err)
	}
	byProto := map[string]ProtocolProbeItem{}
	for _, r := range det.Results {
		byProto[r.Protocol] = r
	}
	for _, proto := range []string{"chat", "responses", "anthropic"} {
		if !byProto[proto].OK {
			t.Fatalf("expected %s to succeed via family-diverse fallback, got %+v", proto, byProto[proto])
		}
	}
	if strings.HasPrefix(byProto["responses"].Model, "minimax") || byProto["responses"].Model == "glm-5.1" {
		t.Fatalf("unexpected responses model %q", byProto["responses"].Model)
	}

	// 2. Explicitly pinned model: must respect caller's exact model without silent substitution.
	detPinned, err := c.DetectProtocols(context.Background(), ProtocolDetectRequest{
		TenantID: "tnt_x",
		BaseURL:  upstream.URL + "/v1",
		BaseAPI:  "chat",
		APIKey:   "sk-tr-test",
		Model:    "minimax-m2.7",
	})
	if err != nil {
		t.Fatalf("DetectProtocols pinned: %v", err)
	}
	for _, r := range detPinned.Results {
		if r.Protocol == "responses" && (r.OK || r.Model != "minimax-m2.7") {
			t.Fatalf("pinned model responses result = %+v, want failed minimax-m2.7", r)
		}
	}

	// 3. PerModel matrix: promotes passing Responses row into summary results.
	detMatrix, err := c.DetectProtocols(context.Background(), ProtocolDetectRequest{
		TenantID:            "tnt_x",
		BaseURL:             upstream.URL + "/v1",
		BaseAPI:             "chat",
		APIKey:              "sk-tr-test",
		Model:               "minimax-m2.7",
		Models:              []string{"minimax-m2.7", "deepseek-v4-flash-0731"},
		PerModel:            true,
		FetchModelsDisabled: true,
	})
	if err != nil {
		t.Fatalf("DetectProtocols per-model: %v", err)
	}
	var respSummary ProtocolProbeItem
	for _, r := range detMatrix.Results {
		if r.Protocol == "responses" {
			respSummary = r
		}
	}
	if !respSummary.OK || respSummary.Model != "deepseek-v4-flash-0731" {
		t.Fatalf("expected per-model summary to promote passing responses row, got %+v", respSummary)
	}
}

func TestPickProbeCandidatesAvoidsMinimaxSubstringAndSpreadsFamilies(t *testing.T) {
	models := []modelgateway.UpstreamModel{
		{ID: "glm-5.1"},
		{ID: "minimax-m2.7"},
		{ID: "minimax-m2.6-flash"},
		{ID: "qwen-image-2.0"},
		{ID: "NeoHorse-Jev-4B"},
		{ID: "deepseek-v4-flash-0731"},
		{ID: "qwen3.7-flash"},
		{ID: "glm-5.3-flash"},
	}
	if isCheapTierModel("minimax-m2.7") {
		t.Fatal("minimax-m2.7 must not match cheap tier token 'mini'")
	}
	if !isCheapTierModel("gpt-5-mini") || !isCheapTierModel("glm-5.3-flash") {
		t.Fatal("gpt-5-mini and glm-5.3-flash must match cheap tier")
	}
	cands := pickProbeCandidates(models, wire.Responses, 4)
	if len(cands) != 4 {
		t.Fatalf("expected 4 candidates, got %v", cands)
	}
	if cands[0] == "minimax-m2.7" {
		t.Fatalf("minimax-m2.7 should not be picked ahead of flash models: %v", cands)
	}
	seenFam := map[string]bool{}
	for _, id := range cands {
		fam := probeModelFamily(id)
		if seenFam[fam] {
			t.Fatalf("expected diverse families in top 4 candidates, got %v", cands)
		}
		seenFam[fam] = true
	}
}

func TestValidateSavedProbeRequestOverridesCloudGuards(t *testing.T) {
	// Saved Bedrock configured only via CloudConfig (no saved BaseURL -> hasPrimary == false):
	// must still block arbitrary third-party URLs while allowing official Bedrock hosts.
	savedBedrock := &ModelConnectionProbe{
		Active:           true,
		UpstreamProvider: domain.UpstreamBedrock,
		CloudConfig:      domain.UpstreamCloudConfig{AWSRegion: "us-east-1"},
	}
	if validateSavedProbeRequestOverrides(savedBedrock, domain.UpstreamBedrock, "https://attacker.example/v1", "", "", "", "", "") {
		t.Fatal("saved Bedrock without BaseURL must reject arbitrary host override")
	}
	if !validateSavedProbeRequestOverrides(savedBedrock, domain.UpstreamBedrock, "https://bedrock-mantle.us-west-2.api.aws", "", "", "", "", "") {
		t.Fatal("saved Bedrock without BaseURL should allow official Bedrock host override")
	}
	if probeSavedURLAllowed(domain.UpstreamBedrock, "https://attacker.example/v1", savedURLSetFromProbe(savedBedrock)) {
		t.Fatal("probeSavedURLAllowed must reject arbitrary host on saved Bedrock without BaseURL")
	}

	// Saved Azure with multi-prefix endpoints on the same resource host must allow same-host
	// probe overrides and block redirection to a different Azure resource host.
	savedAzure := &ModelConnectionProbe{
		Active:           true,
		UpstreamProvider: domain.UpstreamAzure,
		ChatBaseURL:      "https://corp.openai.azure.com/openai/deployments/gpt4",
		ResponsesBaseURL: "https://corp.openai.azure.com/openai/v1",
	}
	if !validateSavedProbeRequestOverrides(savedAzure, domain.UpstreamAzure, "", "", "", "", "", "https://corp.openai.azure.com/openai/models") {
		t.Fatal("saved Azure should allow same-host models_url probe")
	}
	if validateSavedProbeRequestOverrides(savedAzure, domain.UpstreamAzure, "https://attacker.openai.azure.com/openai/v1", "", "", "", "", "") {
		t.Fatal("saved Azure must reject cross-resource Azure host override")
	}
}
