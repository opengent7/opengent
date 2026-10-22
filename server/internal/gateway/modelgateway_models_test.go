package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi/cliproxyapitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api/sub2apitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// modelsUpstream is a fake provider whose GET /v1/models answers body for key (in x-api-key for an Anthropic
// upstream, as a Bearer token otherwise) and 401 with a secret-looking error otherwise; delay holds every
// answer. It records the queries it saw.
type modelsUpstream struct {
	URL     *url.URL
	mu      sync.Mutex
	queries []string
}

func newModelsUpstream(t *testing.T, anthropic bool, key, body string, delay time.Duration) *modelsUpstream {
	t.Helper()
	m := &modelsUpstream{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		m.mu.Lock()
		m.queries = append(m.queries, r.URL.RawQuery)
		m.mu.Unlock()
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if anthropic {
			got = r.Header.Get("X-Api-Key")
		}
		switch {
		case r.Method != http.MethodGet || r.URL.Path != "/v1/models":
			http.NotFound(w, r)
		case got != key:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"type":"error","error":{"message":"SECRET_UPSTREAM_ERROR"}}`)
		default:
			_, _ = io.WriteString(w, body)
		}
	}))
	t.Cleanup(srv.Close)
	m.URL, _ = url.Parse(srv.URL)
	return m
}

// noModelsPlugin is a registered plugin without the models capability.
type noModelsPlugin struct{ modelgateway.Plugin }

func (noModelsPlugin) Manifest() modelgateway.Manifest {
	return modelgateway.Manifest{PluginKey: "no-models", Capabilities: []string{modelgateway.CapabilityInference, modelgateway.CapabilityHealth}}
}

func (e *probeEnv) postModels(t *testing.T, name, body string) (int, string) {
	t.Helper()
	cert, err := e.ca.IssuePlatformClient(name, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := e.clientWith(cert).Post(e.srv.URL+ModelDiscoveryPath, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, string(raw)
}

// TestModelDiscoveryRequiresControlPlaneCertificate：模型发现端点与连接测试一样只接受控制面的平台组件证书——实例证书与 Gateway
// 自己的证书都是 403，不调用上游；只允许 POST 与完整的请求体；模型网关关闭时 404（客户端视为 UNAVAILABLE）。
func TestModelDiscoveryRequiresControlPlaneCertificate(t *testing.T) {
	e := newProbeEnv(t)
	up := newModelsUpstream(t, true, probeNativeKey, `{"data":[{"id":"claude-sonnet-5"}]}`, 0)
	e.fake.conns["mgw_1"] = ModelConnectionProbe{PluginKey: native.PluginKey, Active: true, BaseURL: up.URL, Protocol: wire.Anthropic, AccountID: "mga_a"}
	e.fake.keys["mgw_1/mga_a"] = probeNativeKey
	body := `{"tenant_id":"tnt_x","provider_id":"mgw_1"}`
	resp, err := e.client.Post(e.srv.URL+ModelDiscoveryPath, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("instance certificate: %d", resp.StatusCode)
	}
	if status, _ := e.postModels(t, "gateway", body); status != http.StatusForbidden {
		t.Fatalf("gateway certificate: %d", status)
	}
	if len(up.queries) != 0 {
		t.Fatal("a rejected caller reached the upstream")
	}
	if status, raw := e.postModels(t, ControlPlaneComponent, `{"provider_id":"mgw_1"}`); status != http.StatusBadRequest {
		t.Fatalf("missing tenant: %d %s", status, raw)
	}
	cp, err := e.ca.IssuePlatformClient(ControlPlaneComponent, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	get, err := e.clientWith(cp).Get(e.srv.URL + ModelDiscoveryPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = get.Body.Close()
	if get.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", get.StatusCode)
	}
	res, err := e.controlClient(t, ControlPlaneComponent).ListUpstreamModels(context.Background(), "tnt_x", "mgw_1")
	if err != nil || res.ErrorClass != "" || len(res.Models) != 1 || res.Models[0].ID != "claude-sonnet-5" || res.CheckedAt.IsZero() {
		t.Fatalf("control plane: %+v %v", res, err)
	}

	e.proxy.ModelGateway = nil
	if _, err := e.controlClient(t, ControlPlaneComponent).ListUpstreamModels(context.Background(), "tnt_x", "mgw_1"); !errors.Is(err, ErrModelGatewayUnavailable) {
		t.Fatalf("model gateway disabled: %v", err)
	}
}

// TestModelDiscoveryScopesTenant：其他租户的连接与不存在的连接一样是 connection_not_found，不调用上游。
func TestModelDiscoveryScopesTenant(t *testing.T) {
	e := newProbeEnv(t)
	up := newModelsUpstream(t, true, probeNativeKey, `{"data":[]}`, 0)
	e.fake.conns["mgw_1"] = ModelConnectionProbe{PluginKey: native.PluginKey, Active: true, BaseURL: up.URL, Protocol: wire.Anthropic, AccountID: "mga_a"}
	e.fake.keys["mgw_1/mga_a"] = probeNativeKey
	c := e.controlClient(t, ControlPlaneComponent)
	for _, tc := range []struct{ tenant, provider string }{{"tnt_other", "mgw_1"}, {"tnt_x", "mgw_missing"}} {
		if _, err := c.ListUpstreamModels(context.Background(), tc.tenant, tc.provider); !errors.Is(err, ErrModelConnectionNotFound) {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
	if len(up.queries) != 0 {
		t.Fatal("the upstream was called for another tenant")
	}
}

// TestModelDiscoveryPlugins 覆盖四个插件的假后端：自有供应商的 Anthropic 上游（x-api-key，limit=1000）与 OpenAI 兼容上游
// （Bearer）只取 id / 显示名 / 上下文长度、去重并丢弃无效 ID；CLIProxyAPI / New API / Sub2API 以推理 Key 读 /v1/models；错误凭据为
// auth；不发请求的情形（停用、未注册插件、插件没有 models 能力、没有地址、没有账户、凭据不可用）；超过上限为 timeout；多于 500
// 条时截断。结果与日志不含凭据、上游错误正文、上游的其他字段与地址。
func TestModelDiscoveryPlugins(t *testing.T) {
	e := newProbeEnv(t)
	e.proxy.ModelGateway.TestTimeout = 300 * time.Millisecond
	e.proxy.ModelGateway.Plugins["no-models"] = noModelsPlugin{}
	anthropicBody := `{"data":[` +
		`{"type":"model","id":"claude-sonnet-5","display_name":"Claude Sonnet 5","created_at":"2026-09-01T00:00:00Z","owned_by":"SECRET_OWNER"},` +
		`{"id":"claude-sonnet-5","display_name":"duplicate"},{"id":""},{"id":"bad\u0000id"},{"id":"claude-haiku-5","display_name":"claude-haiku-5"}` +
		`],"has_more":false,"first_id":"claude-sonnet-5"}`
	openaiBody := `{"object":"list","data":[{"id":"gpt-5","object":"model","owned_by":"SECRET_OWNER"},` +
		`{"id":"vendor/model-x","name":"Model X","context_length":131072,"pricing":{"prompt":"SECRET_PRICE"}}]}`
	ant := newModelsUpstream(t, true, probeNativeKey, anthropicBody, 0)
	oai := newModelsUpstream(t, false, probeNativeKey, openaiBody, 0)
	var many bytes.Buffer
	many.WriteString(`{"data":[`)
	for i := range 600 {
		if i > 0 {
			many.WriteString(",")
		}
		fmt.Fprintf(&many, `{"id":"m-%03d"}`, i)
	}
	many.WriteString(`]}`)
	big := newModelsUpstream(t, false, probeNativeKey, many.String(), 0)
	notList := newModelsUpstream(t, false, probeNativeKey, `<html>SECRET_UPSTREAM_ERROR</html>`, 0)
	slow := newModelsUpstream(t, true, probeNativeKey, `{"data":[]}`, 5*time.Second)
	cpa := cliproxyapitest.New(t, cliproxyapitest.Options{InferenceKeys: []string{probeCPAKey}, Models: []string{"cpa-claude", "cpa-gpt"}})
	napi := newapitest.New(t, newapitest.Options{Tokens: []string{probeNewAPIKey}, Models: []string{"napi-gpt"}})
	s2a := sub2apitest.New(t, sub2apitest.Options{InferenceKeys: []string{probeSub2Key}, Models: []string{"s2a-claude"}})
	parse := func(raw string) *url.URL { u, _ := url.Parse(raw); return u }
	e.fake.conns = map[string]ModelConnectionProbe{
		"mgw_ant":      {PluginKey: native.PluginKey, Active: true, BaseURL: ant.URL, Protocol: wire.Anthropic, AccountID: "mga_a"},
		"mgw_ant_x":    {PluginKey: native.PluginKey, Active: true, BaseURL: ant.URL, Protocol: wire.Anthropic, AccountID: "mga_wrong"},
		"mgw_oai":      {PluginKey: native.PluginKey, Active: true, BaseURL: oai.URL, Protocol: wire.Chat, AccountID: "mga_a"},
		"mgw_big":      {PluginKey: native.PluginKey, Active: true, BaseURL: big.URL, Protocol: wire.Chat, AccountID: "mga_a"},
		"mgw_notlist":  {PluginKey: native.PluginKey, Active: true, BaseURL: notList.URL, Protocol: wire.Chat, AccountID: "mga_a"},
		"mgw_slow":     {PluginKey: native.PluginKey, Active: true, BaseURL: slow.URL, Protocol: wire.Anthropic, AccountID: "mga_a"},
		"mgw_cpa":      {PluginKey: cliproxyapi.PluginKey, External: true, Active: true, BaseURL: parse(cpa.URL)},
		"mgw_cpa_x":    {PluginKey: cliproxyapi.PluginKey, External: true, Active: true, BaseURL: parse(cpa.URL)},
		"mgw_napi":     {PluginKey: newapi.PluginKey, External: true, Active: true, BaseURL: parse(napi.URL)},
		"mgw_napi_x":   {PluginKey: newapi.PluginKey, External: true, Active: true, BaseURL: parse(napi.URL)},
		"mgw_s2a":      {PluginKey: sub2api.PluginKey, External: true, Active: true, BaseURL: parse(s2a.URL)},
		"mgw_s2a_x":    {PluginKey: sub2api.PluginKey, External: true, Active: true, BaseURL: parse(s2a.URL)},
		"mgw_off":      {PluginKey: cliproxyapi.PluginKey, External: true, Active: false, BaseURL: parse(cpa.URL)},
		"mgw_unknown":  {PluginKey: "unregistered", External: true, Active: true, BaseURL: parse(cpa.URL)},
		"mgw_nomodels": {PluginKey: "no-models", External: true, Active: true, BaseURL: parse(cpa.URL)},
		"mgw_noaddr":   {PluginKey: native.PluginKey, Active: true, Protocol: wire.Anthropic, AccountID: "mga_a"},
		"mgw_noacct":   {PluginKey: native.PluginKey, Active: true, BaseURL: ant.URL, Protocol: wire.Anthropic},
		"mgw_revoked":  {PluginKey: cliproxyapi.PluginKey, External: true, Active: true, BaseURL: parse(cpa.URL)},
	}
	for id, k := range map[string]string{
		"mgw_ant/mga_a": probeNativeKey, "mgw_ant_x/mga_wrong": "sk-ant-WRONG", "mgw_oai/mga_a": probeNativeKey,
		"mgw_big/mga_a": probeNativeKey, "mgw_notlist/mga_a": probeNativeKey, "mgw_slow/mga_a": probeNativeKey,
		"mgw_cpa/": probeCPAKey, "mgw_cpa_x/": "sk-cpa-WRONG", "mgw_napi/": probeNewAPIKey, "mgw_napi_x/": "napiWRONG",
		"mgw_s2a/": probeSub2Key, "mgw_s2a_x/": "sk-s2a-WRONG", "mgw_off/": probeCPAKey, "mgw_unknown/": probeCPAKey,
		"mgw_nomodels/": probeCPAKey, "mgw_noaddr/mga_a": probeNativeKey,
	} {
		e.fake.keys[id] = k
	}
	ctx131k := int64(131072)
	cases := map[string]struct {
		class  string
		models []modelgateway.UpstreamModel
	}{
		"mgw_ant":   {models: []modelgateway.UpstreamModel{{ID: "claude-sonnet-5", DisplayName: "Claude Sonnet 5"}, {ID: "claude-haiku-5"}}},
		"mgw_oai":   {models: []modelgateway.UpstreamModel{{ID: "gpt-5"}, {ID: "vendor/model-x", DisplayName: "Model X", ContextTokens: &ctx131k}}},
		"mgw_cpa":   {models: []modelgateway.UpstreamModel{{ID: "cpa-claude"}, {ID: "cpa-gpt"}}},
		"mgw_napi":  {models: []modelgateway.UpstreamModel{{ID: "napi-gpt"}}},
		"mgw_s2a":   {models: []modelgateway.UpstreamModel{{ID: "s2a-claude"}}},
		"mgw_ant_x": {class: domain.GatewayTestAuth}, "mgw_cpa_x": {class: domain.GatewayTestAuth},
		"mgw_napi_x": {class: domain.GatewayTestAuth}, "mgw_s2a_x": {class: domain.GatewayTestAuth},
		"mgw_notlist": {class: domain.GatewayTestUpstreamHTTP}, "mgw_slow": {class: domain.GatewayTestTimeout},
		"mgw_off": {class: domain.GatewayTestDisabled}, "mgw_unknown": {class: domain.GatewayTestPluginUnavailable},
		"mgw_nomodels": {class: domain.GatewayTestUnsupported}, "mgw_noaddr": {class: domain.GatewayTestNoAddress},
		"mgw_noacct": {class: domain.GatewayTestNoCredential}, "mgw_revoked": {class: domain.GatewayTestNoCredential},
	}
	c := e.controlClient(t, ControlPlaneComponent)
	var all bytes.Buffer
	for id, want := range cases {
		start := time.Now()
		res, err := c.ListUpstreamModels(context.Background(), "tnt_x", id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if res.ErrorClass != want.class || res.Truncated || res.CheckedAt.IsZero() || res.Models == nil {
			t.Errorf("%s: %+v, want class %q", id, res, want.class)
		}
		if want.class == "" {
			gotJSON, _ := json.Marshal(res.Models)
			wantJSON, _ := json.Marshal(want.models)
			if !bytes.Equal(gotJSON, wantJSON) {
				t.Errorf("%s: models %s, want %s", id, gotJSON, wantJSON)
			}
		} else if len(res.Models) != 0 {
			t.Errorf("%s: models on failure %+v", id, res.Models)
		}
		if id == "mgw_slow" && time.Since(start) > 3*time.Second {
			t.Errorf("timeout not bounded: %s", time.Since(start))
		}
		raw, _ := json.Marshal(res)
		all.Write(raw)
	}
	res, err := c.ListUpstreamModels(context.Background(), "tnt_x", "mgw_big")
	if err != nil || !res.Truncated || len(res.Models) != modelgateway.MaxUpstreamModels || res.Models[0].ID != "m-000" ||
		res.Models[modelgateway.MaxUpstreamModels-1].ID != "m-499" {
		t.Fatalf("truncation: %d %v %v", len(res.Models), res.Truncated, err)
	}
	if strings.Join(ant.queries, ",") == "" || !strings.Contains(ant.queries[0], "limit=1000") || oai.queries[0] != "" {
		t.Errorf("queries: anthropic %v, openai %v", ant.queries, oai.queries)
	}
	all.WriteString(e.logs.String())
	for _, s := range []string{
		probeNativeKey, probeCPAKey, probeNewAPIKey, probeSub2Key, "WRONG", "SECRET_UPSTREAM_ERROR", "SECRET_OWNER", "SECRET_PRICE",
		"127.0.0.1", "duplicate", "owned_by",
	} {
		if strings.Contains(all.String(), s) {
			t.Fatalf("%q leaked into the results or logs:\n%s", s, all.String())
		}
	}
	for _, r := range cpa.Requests() {
		if strings.Contains(r.Path, "management") {
			t.Errorf("CLIProxyAPI saw %+v", r)
		}
	}
	for _, r := range napi.Requests() {
		if strings.HasPrefix(r.Path, "/api/") {
			t.Errorf("New API saw %+v", r)
		}
	}
	if len(s2a.Requests()) == 0 {
		t.Fatal("Sub2API was not called")
	}
}
