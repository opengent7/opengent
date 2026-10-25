package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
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

func manageReq(op, provider string) ManagementRequest {
	return ManagementRequest{ConnectionTestRequest: ConnectionTestRequest{TenantID: "tnt_x", ProviderID: provider}, Op: op}
}

// TestManagementRequiresControlPlaneCertificate：管理端点与连接测试一样只接受控制面证书；操作必须是已开放的读取，usage.read 要有
// 合法的日期范围（否则 400，不读取连接、不调用后端）。
func TestManagementRequiresControlPlaneCertificate(t *testing.T) {
	e := newProbeEnv(t)
	s2a := sub2apitest.New(t, sub2apitest.Options{InferenceKeys: []string{probeSub2Key}})
	base, _ := url.Parse(s2a.URL)
	e.fake.conns["mgw_s2a"] = ModelConnectionProbe{PluginKey: sub2api.PluginKey, External: true, Active: true, BaseURL: base}
	e.fake.keys["mgw_s2a/"] = probeSub2Key
	do := func(body string, control bool) int {
		cert := e.cert
		if control {
			var err error
			if cert, err = e.ca.IssuePlatformClient(ControlPlaneComponent, time.Hour); err != nil {
				t.Fatal(err)
			}
		}
		resp, err := e.clientWith(cert).Post(e.srv.URL+ManagementPath, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if st := do(`{"tenant_id":"tnt_x","provider_id":"mgw_s2a","op":"quota.read"}`, false); st != http.StatusForbidden {
		t.Fatalf("instance certificate: %d", st)
	}
	for _, body := range []string{
		`{"tenant_id":"tnt_x","provider_id":"mgw_s2a"}`,
		`{"tenant_id":"tnt_x","provider_id":"mgw_s2a","op":"routes.write"}`,
		`{"tenant_id":"tnt_x","provider_id":"mgw_s2a","op":"usage.read"}`,
		`{"tenant_id":"tnt_x","provider_id":"mgw_s2a","op":"usage.read","from":"2026-10-10","to":"2026-10-01"}`,
		// the connection options belong to their own op only
		`{"tenant_id":"tnt_x","provider_id":"mgw_s2a","op":"quota.read","reconcile_scope":"current_token"}`,
		`{"tenant_id":"tnt_x","provider_id":"mgw_s2a","op":"quota.read","reconcile_quota_per_unit":true}`,
		`{"tenant_id":"tnt_x","provider_id":"mgw_s2a","op":"tokens.cleanup","keep_original_key":true}`,
		`{"tenant_id":"tnt_x","provider_id":"mgw_s2a","op":"tokens.cleanup","operation_id":"op_x"}`,
		`{"tenant_id":"tnt_x","provider_id":"mgw_s2a","op":"usage.reconcile","since":"2026-10-01T00:00:00Z","until":"2026-10-02T00:00:00Z","reconcile_scope":"other"}`,
	} {
		if st := do(body, true); st != http.StatusBadRequest {
			t.Errorf("%s: %d", body, st)
		}
	}
	if n := len(s2a.Requests()); n != 0 {
		t.Fatalf("%d backend requests", n)
	}
	if _, err := e.controlClient(t, ControlPlaneComponent).ManageModelConnection(context.Background(),
		ManagementRequest{ConnectionTestRequest: ConnectionTestRequest{TenantID: "tnt_other", ProviderID: "mgw_s2a"}, Op: "quota.read"}); !errors.Is(err, ErrModelConnectionNotFound) {
		t.Fatalf("other tenant: %v", err)
	}
}

// TestManagementReads 覆盖 inference 级别的读取经三个 connector 的假后端：New API 令牌额度、Sub2API 额度 / 用量 / 倍率；CLIProxyAPI
// 与自有内核没有这些读取（unsupported），New API 的用量是 self 级别（unsupported）；停用与未注册插件不发请求。结果、日志中没有
// 凭据与后端的敏感字段；后端只收到允许列表中的请求。
func TestManagementReads(t *testing.T) {
	e := newProbeEnv(t)
	napi := newapitest.New(t, newapitest.Options{
		Tokens:     []string{probeNewAPIKey},
		TokenUsage: map[string]newapitest.TokenUsage{probeNewAPIKey: {Remain: 70, Used: 30}},
	})
	s2a := sub2apitest.New(t, sub2apitest.Options{InferenceKeys: []string{probeSub2Key}})
	cpa := cliproxyapitest.New(t, cliproxyapitest.Options{InferenceKeys: []string{probeCPAKey}})
	parse := func(raw string) *url.URL { u, _ := url.Parse(raw); return u }
	e.fake.conns["mgw_napi"] = ModelConnectionProbe{PluginKey: newapi.PluginKey, External: true, Active: true, BaseURL: parse(napi.URL + "/v1")}
	e.fake.conns["mgw_s2a"] = ModelConnectionProbe{PluginKey: sub2api.PluginKey, External: true, Active: true, BaseURL: parse(s2a.URL)}
	e.fake.conns["mgw_cpa"] = ModelConnectionProbe{PluginKey: cliproxyapi.PluginKey, External: true, Active: true, BaseURL: parse(cpa.URL)}
	e.fake.conns["mgw_native"] = ModelConnectionProbe{PluginKey: native.PluginKey, Active: true, BaseURL: probeNative(t, 0), Protocol: wire.Anthropic, AccountID: "mga_a"}
	e.fake.conns["mgw_off"] = ModelConnectionProbe{PluginKey: sub2api.PluginKey, External: true, BaseURL: parse(s2a.URL)}
	e.fake.conns["mgw_unknown"] = ModelConnectionProbe{PluginKey: "other", External: true, Active: true, BaseURL: parse(s2a.URL)}
	e.fake.keys["mgw_napi/"], e.fake.keys["mgw_s2a/"], e.fake.keys["mgw_cpa/"] = probeNewAPIKey, probeSub2Key, probeCPAKey
	e.fake.keys["mgw_off/"], e.fake.keys["mgw_unknown/"], e.fake.keys["mgw_native/mga_a"] = probeSub2Key, probeSub2Key, probeNativeKey
	c := e.controlClient(t, ControlPlaneComponent)
	ctx := context.Background()
	var bodies []string
	read := func(req ManagementRequest) ManagementResult {
		t.Helper()
		res, err := c.ManageModelConnection(ctx, req)
		if err != nil {
			t.Fatalf("%+v: %v", req, err)
		}
		raw, _ := json.Marshal(res)
		bodies = append(bodies, string(raw))
		return res
	}
	q := read(manageReq(domain.GatewayManageQuotaRead, "mgw_napi"))
	if !q.OK || q.Quota == nil || q.Quota.Scope != "token" || q.Quota.Used != "30" || q.Quota.Limit != "100" || q.Quota.Source != "backend_reported" {
		t.Fatalf("new api quota %+v", q)
	}
	q = read(manageReq(domain.GatewayManageQuotaRead, "mgw_s2a"))
	if !q.OK || q.Quota == nil || q.Quota.Scope != "key" || q.Quota.Unit != "usd" || q.Quota.Remaining != "37.5" {
		t.Fatalf("sub2api quota %+v", q)
	}
	today := time.Now().UTC().Format(time.DateOnly)
	ur := manageReq(domain.GatewayManageUsageRead, "mgw_s2a")
	ur.From, ur.To = today, today
	u := read(ur)
	if !u.OK || u.Usage == nil || len(u.Usage.Daily) != 1 || len(u.Usage.Totals) != 2 || u.Quota != nil {
		t.Fatalf("sub2api usage %+v", u)
	}
	p := read(manageReq(domain.GatewayManagePricingRead, "mgw_s2a"))
	if !p.OK || p.Pricing == nil || len(p.Pricing.Multipliers) == 0 {
		t.Fatalf("sub2api pricing %+v", p)
	}
	for _, tc := range []struct {
		req  ManagementRequest
		want string
	}{
		// CLIProxyAPI quota is dedicated-tier: the connection has no confirmed scope
		{manageReq(domain.GatewayManageQuotaRead, "mgw_cpa"), domain.GatewayIsolationRequired},
		{manageReq(domain.GatewayManageQuotaRead, "mgw_native"), domain.GatewayTestUnsupported},
		// New API pricing is self-tier: the connection has no confirmed scope
		{manageReq(domain.GatewayManagePricingRead, "mgw_napi"), domain.GatewayIsolationRequired},
		{manageReq(domain.GatewayManageQuotaRead, "mgw_off"), domain.GatewayTestDisabled},
		{manageReq(domain.GatewayManageQuotaRead, "mgw_unknown"), domain.GatewayTestPluginUnavailable},
	} {
		if res := read(tc.req); res.OK || res.ErrorClass != tc.want {
			t.Errorf("%s %s: %+v, want %s", tc.req.ProviderID, tc.req.Op, res, tc.want)
		}
	}
	if n := len(cpa.Requests()); n != 0 {
		t.Fatalf("CLIProxyAPI saw %d requests", n)
	}
	for _, r := range napi.ManagementRequests() {
		if r.Method != http.MethodGet || r.Path != newapitest.TokenUsagePath {
			t.Errorf("New API saw %s %s", r.Method, r.Path)
		}
	}
	allowed := sub2api.New(connector.Options{}).ManagementEndpoints()
	for _, r := range s2a.ManagementRequests() {
		if !slices.Contains(allowed, connector.Endpoint{Method: r.Method, Path: r.Path}) {
			t.Errorf("Sub2API saw %s %s", r.Method, r.Path)
		}
	}
	all := strings.Join(bodies, "\n") + e.logs.String()
	for _, s := range []string{"SECRET_", probeNewAPIKey, probeSub2Key, probeCPAKey, napi.URL, s2a.URL} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked into results or logs:\n%s", s, all)
		}
	}
	if !strings.Contains(e.logs.String(), "model gateway management read") {
		t.Fatal("no management log line")
	}
}

// TestManagementBreaker：后端以 401 拒绝凭据后，同一连接的同一凭据不再调用（management_forbidden，后端收不到请求），直到凭据被
// 更新（新凭据照常读取）。
func TestManagementBreaker(t *testing.T) {
	e := newProbeEnv(t)
	s2a := sub2apitest.New(t, sub2apitest.Options{InferenceKeys: []string{probeSub2Key, probeSub2Key + "-ROTATED"}})
	base, _ := url.Parse(s2a.URL)
	e.fake.conns["mgw_s2a"] = ModelConnectionProbe{PluginKey: sub2api.PluginKey, External: true, Active: true, BaseURL: base}
	e.fake.keys["mgw_s2a/"] = probeSub2Key
	c := e.controlClient(t, ControlPlaneComponent)
	ctx := context.Background()
	s2a.FailManagement(sub2apitest.UsagePath, http.StatusUnauthorized)
	res, err := c.ManageModelConnection(ctx, manageReq(domain.GatewayManageQuotaRead, "mgw_s2a"))
	if err != nil || res.ErrorClass != domain.GatewayManagementForbidden {
		t.Fatalf("first read: %+v %v", res, err)
	}
	s2a.Recover()
	n := len(s2a.Requests())
	for range 3 {
		res, err = c.ManageModelConnection(ctx, manageReq(domain.GatewayManageQuotaRead, "mgw_s2a"))
		if err != nil || res.ErrorClass != domain.GatewayManagementForbidden {
			t.Fatalf("tripped read: %+v %v", res, err)
		}
	}
	if len(s2a.Requests()) != n {
		t.Fatal("the breaker let a request through")
	}
	e.fake.keys["mgw_s2a/"] = probeSub2Key + "-ROTATED"
	if res, err = c.ManageModelConnection(ctx, manageReq(domain.GatewayManageQuotaRead, "mgw_s2a")); err != nil || !res.OK {
		t.Fatalf("after the key update: %+v %v", res, err)
	}
}

// dedicatedPlugin offers quota.read at the dedicated tier and records the target it is called with.
type dedicatedPlugin struct {
	modelgateway.Plugin
	mu      sync.Mutex
	targets []modelgateway.ManagementTarget
}

func (p *dedicatedPlugin) Manifest() modelgateway.Manifest {
	return modelgateway.Manifest{
		PluginKey: "dedicated-test", Kind: modelgateway.KindExternalConnector,
		Capabilities:    []string{modelgateway.CapabilityInference, modelgateway.CapabilityQuotaRead},
		CapabilityTiers: map[string]modelgateway.ManagementTier{modelgateway.CapabilityQuotaRead: modelgateway.TierDedicated},
	}
}

func (p *dedicatedPlugin) ReadQuota(_ context.Context, t modelgateway.ManagementTarget) (modelgateway.BackendQuota, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.targets = append(p.targets, t)
	return modelgateway.BackendQuota{ReportMeta: modelgateway.ReportMeta{Source: modelgateway.SourceBackendReported}, Scope: "key"}, nil
}

func (p *dedicatedPlugin) ReadUsage(context.Context, modelgateway.ManagementTarget, modelgateway.UsageRange) (modelgateway.BackendUsage, error) {
	return modelgateway.BackendUsage{}, modelgateway.ErrUnsupported
}

func (p *dedicatedPlugin) ReadPricing(context.Context, modelgateway.ManagementTarget) (modelgateway.BackendPricing, error) {
	return modelgateway.BackendPricing{}, modelgateway.ErrUnsupported
}

// countingManagement counts management credential resolutions (the /m/ path must never make one).
type countingManagement struct {
	mu    sync.Mutex
	calls int
	err   error
}

func (m *countingManagement) ModelManagementCredential(_ context.Context, tenantID, _ string) (ManagementCredential, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	if m.err != nil || tenantID != "tnt_x" {
		return ManagementCredential{}, ErrManagementNotConfigured
	}
	u, _ := url.Parse("https://mgmt.example.com")
	return ManagementCredential{BaseURL: u, Credential: modelgateway.Credential{Value: "SECRET_MANAGEMENT_KEY"}, ScopeRef: "grp-1"}, nil
}

func (m *countingManagement) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

// TestManagementCredentialResolver：self / dedicated 级别的读取只有在连接确认了对应的管理级别后才解密管理凭据（本版本连接没有记录
// 级别：isolation_required，不解密）；没有管理凭据为 management_not_configured；推理路径（ModelRouteResolver）的接口不含管理凭据的
// 方法，`/m/` 请求从不解析管理凭据。
func TestManagementCredentialResolver(t *testing.T) {
	if _, ok := reflect.TypeFor[ModelRouteResolver]().MethodByName("ModelManagementCredential"); ok {
		t.Fatal("the /m/ resolver can reach the management credential")
	}
	e := newProbeEnv(t)
	plugin := &dedicatedPlugin{}
	mgmt := &countingManagement{}
	e.proxy.ModelGateway.Plugins["dedicated-test"] = plugin
	e.proxy.ModelGateway.Management = mgmt
	inference, _ := url.Parse("https://inference.example.com")
	e.fake.conns["mgw_d"] = ModelConnectionProbe{PluginKey: "dedicated-test", External: true, Active: true, BaseURL: inference}
	e.fake.keys["mgw_d/"] = "SECRET_INFERENCE_KEY"
	c := e.controlClient(t, ControlPlaneComponent)
	ctx := context.Background()
	res, err := c.ManageModelConnection(ctx, manageReq(domain.GatewayManageQuotaRead, "mgw_d"))
	if err != nil || res.ErrorClass != domain.GatewayIsolationRequired || mgmt.count() != 0 {
		t.Fatalf("no management scope: %+v %v (%d resolutions)", res, err, mgmt.count())
	}
	e.fake.conns["mgw_d"] = ModelConnectionProbe{PluginKey: "dedicated-test", External: true, Active: true, BaseURL: inference, ManagementScope: "dedicated"}
	// the control plane did not confirm the isolation for this call: the global credential is not decrypted
	res, err = c.ManageModelConnection(ctx, manageReq(domain.GatewayManageQuotaRead, "mgw_d"))
	if err != nil || res.ErrorClass != domain.GatewayIsolationRequired || mgmt.count() != 0 {
		t.Fatalf("dedicated without the control plane's confirmation: %+v %v (%d resolutions)", res, err, mgmt.count())
	}
	dreq := manageReq(domain.GatewayManageQuotaRead, "mgw_d")
	dreq.Dedicated = true
	res, err = c.ManageModelConnection(ctx, dreq)
	if err != nil || !res.OK || mgmt.count() != 1 || len(plugin.targets) != 1 {
		t.Fatalf("dedicated scope: %+v %v", res, err)
	}
	if tg := plugin.targets[0]; tg.Credential.Value != "SECRET_MANAGEMENT_KEY" || tg.BaseURL.Host != "mgmt.example.com" || tg.Tier != modelgateway.TierDedicated || tg.ScopeRef != "grp-1" {
		t.Fatalf("target %+v", tg)
	}
	mgmt.err = ErrManagementNotConfigured
	if res, _ = c.ManageModelConnection(ctx, dreq); res.ErrorClass != domain.GatewayManagementNotConfigured {
		t.Fatalf("no management credential: %+v", res)
	}
	e.proxy.ModelGateway.Management = nil
	if res, _ = c.ManageModelConnection(ctx, dreq); res.ErrorClass != domain.GatewayManagementNotConfigured {
		t.Fatalf("no resolver: %+v", res)
	}
	if strings.Contains(e.logs.String(), "SECRET_") {
		t.Fatal("a credential reached the logs")
	}

	// /m/ through a mixed group (native + CLIProxyAPI) never resolves a management credential
	me, _, _, _, _ := newMixedEnv(t, wire.Anthropic, false, true)
	counting := &countingManagement{}
	me.proxy.ModelGateway.Management = counting
	if status, raw := mgPost(t, me, "/m/anthropic/v1/messages", mgPrompt); status != http.StatusOK {
		t.Fatalf("/m/: %d %s", status, raw)
	}
	if counting.count() != 0 {
		t.Fatalf("/m/ resolved %d management credentials", counting.count())
	}
}

// mapManagement resolves management credentials from a map (provider → base and key).
type mapManagement struct {
	mu    sync.Mutex
	base  *url.URL
	keys  map[string]string
	calls int
}

func (m *mapManagement) ModelManagementCredential(_ context.Context, tenantID, providerID string) (ManagementCredential, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	key, ok := m.keys[providerID]
	if !ok || tenantID != "tnt_x" {
		return ManagementCredential{}, ErrManagementNotConfigured
	}
	return ManagementCredential{BaseURL: m.base, Credential: modelgateway.Credential{Value: key}, ScopeRef: "42"}, nil
}

// TestManagementScopeProbe 覆盖级别探测（scope.probe）：连接申请了 self（尚未确认）时用管理凭据读后端身份——普通用户的 PAT 返回
// 用户 ID 与用户名、管理员的 PAT 标为特权；没有申请级别、插件不提供 self 级别（Sub2API）、没有管理凭据或解析方时不调用后端；PAT
// 被拒为 management_forbidden。结果与日志中没有 PAT 与用户的敏感字段；后端只收到 GET /api/user/self。
func TestManagementScopeProbe(t *testing.T) {
	e := newProbeEnv(t)
	napi := newapitest.New(t, newapitest.Options{
		Users: map[int]newapitest.User{
			42: {Username: "og-acme", Email: "SECRET_EMAIL", AffCode: "SECRET_AFF", Role: 1},
			1:  {Username: "root", Email: "SECRET_ROOT_EMAIL", Role: 100},
		},
		PATs: map[string]newapitest.PAT{
			"nap_SELF42": {UserID: 42, Scopes: []string{"profile:read"}},
			"nap_ROOT1":  {UserID: 1, Scopes: []string{"profile:read"}},
		},
	})
	s2a := sub2apitest.New(t, sub2apitest.Options{InferenceKeys: []string{probeSub2Key}})
	parse := func(raw string) *url.URL { u, _ := url.Parse(raw); return u }
	mgmt := &mapManagement{base: parse(napi.URL), keys: map[string]string{
		"mgw_self": "nap_SELF42", "mgw_root": "nap_ROOT1", "mgw_bad": "nap_UNKNOWN", "mgw_none": "nap_SELF42", "mgw_s2a": "nap_SELF42",
	}}
	e.proxy.ModelGateway.Management = mgmt
	for id, scope := range map[string]string{"mgw_self": "self", "mgw_root": "self", "mgw_bad": "self", "mgw_none": "", "mgw_nokey": "self"} {
		e.fake.conns[id] = ModelConnectionProbe{PluginKey: newapi.PluginKey, External: true, Active: true, BaseURL: parse(napi.URL), RequestedManagementScope: scope}
	}
	e.fake.conns["mgw_s2a"] = ModelConnectionProbe{PluginKey: sub2api.PluginKey, External: true, Active: true, BaseURL: parse(s2a.URL), RequestedManagementScope: "self"}
	c := e.controlClient(t, ControlPlaneComponent)
	ctx := context.Background()
	var bodies []string
	probe := func(id string) ManagementResult {
		t.Helper()
		res, err := c.ManageModelConnection(ctx, manageReq(domain.GatewayManageScopeProbe, id))
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		raw, _ := json.Marshal(res)
		bodies = append(bodies, string(raw))
		return res
	}
	if res := probe("mgw_self"); !res.OK || res.Identity == nil || !reflect.DeepEqual(*res.Identity, modelgateway.ScopeIdentity{ID: "42", Name: "og-acme"}) {
		t.Fatalf("self: %+v", res)
	}
	if res := probe("mgw_root"); !res.OK || res.Identity == nil || !res.Identity.Privileged {
		t.Fatalf("root: %+v", res)
	}
	if res := probe("mgw_bad"); res.OK || res.ErrorClass != domain.GatewayManagementForbidden || res.Identity != nil {
		t.Fatalf("unknown PAT: %+v", res)
	}
	n := len(napi.ManagementRequests())
	calls := mgmt.calls
	for id, want := range map[string]string{
		"mgw_none": domain.GatewayTestUnsupported, "mgw_s2a": domain.GatewayTestUnsupported,
	} {
		if res := probe(id); res.OK || res.ErrorClass != want {
			t.Errorf("%s: %+v, want %s", id, res, want)
		}
	}
	if len(napi.ManagementRequests()) != n || len(s2a.Requests()) != 0 || mgmt.calls != calls {
		t.Fatal("a refused probe resolved a credential or reached a backend")
	}
	if res := probe("mgw_nokey"); res.ErrorClass != domain.GatewayManagementNotConfigured {
		t.Fatalf("no management credential: %+v", res)
	}
	e.proxy.ModelGateway.Management = nil
	if res := probe("mgw_self"); res.ErrorClass != domain.GatewayManagementNotConfigured {
		t.Fatalf("no resolver: %+v", res)
	}
	// the probe reads the identity and checks api_key:reveal with token ID 0 (never a real token)
	for _, r := range napi.ManagementRequests() {
		if (r.Method != http.MethodGet || r.Path != newapitest.SelfPath) && (r.Method != http.MethodPost || r.Path != "/api/token/0/key") {
			t.Errorf("New API saw %s %s", r.Method, r.Path)
		}
	}
	all := strings.Join(bodies, "\n") + e.logs.String()
	for _, s := range []string{"SECRET_", "nap_", napi.URL} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked into results or logs:\n%s", s, all)
		}
	}
}

// TestManagementBreakerScope：401 熔断凭据的全部操作；403（凭据有效但不允许这个操作）只熔断这一项；级别探测确认凭据后解除。
func TestManagementBreakerScope(t *testing.T) {
	var b managementBreaker
	key := breakerKey("tnt_x", "mgw_a", modelgateway.TierSelf, modelgateway.Credential{Value: "nap_X"})
	b.tripOn(key, "usage.read", modelgateway.NewError(modelgateway.ErrorManagementForbidden, http.StatusForbidden, nil))
	if !b.tripped(key, "usage.read") || b.tripped(key, "quota.read") {
		t.Fatal("a 403 must trip that operation only")
	}
	b.tripOn(key, "quota.read", modelgateway.NewError(modelgateway.ErrorManagementForbidden, http.StatusUnauthorized, nil))
	if !b.tripped(key, "pricing.read") || !b.tripped(key, "usage.read") {
		t.Fatal("a 401 must trip every operation")
	}
	other := breakerKey("tnt_x", "mgw_a", modelgateway.TierSelf, modelgateway.Credential{Value: "nap_Y"})
	if b.tripped(other, "quota.read") {
		t.Fatal("another credential is not tripped")
	}
	b.reset(key)
	if b.tripped(key, "usage.read") || b.tripped(key, "quota.read") {
		t.Fatal("reset must close every breaker of the key")
	}
}

// TestManagementBreakerTenantBound（多租户发布门）：熔断的条目上限按租户计。一个租户的大量被拒凭据（连接 × 级别 × 凭据）只会挤掉
// 自己的熔断，另一个租户已熔断的凭据保持熔断（否则它会再次用被拒的凭据请求后端，CLIProxyAPI 对同一 IP 连续失败会封禁 Gateway）。
func TestManagementBreakerTenantBound(t *testing.T) {
	var b managementBreaker
	rejected := modelgateway.NewError(modelgateway.ErrorManagementForbidden, http.StatusUnauthorized, nil)
	victim := breakerKey("tnt_b", "mgw_b", modelgateway.TierDedicated, modelgateway.Credential{Value: "cpa-mgmt-B"})
	b.tripOn(victim, "accounts.read", rejected)
	for i := range maxBreakerEntries + 10 {
		b.tripOn(breakerKey("tnt_a", "mgw_a", modelgateway.TierSelf, modelgateway.Credential{Value: fmt.Sprintf("nap_%d", i)}), "quota.read", rejected)
	}
	if !b.tripped(victim, "accounts.read") {
		t.Fatal("tenant A's rejected credentials must not reset tenant B's breaker")
	}
	// the bound still holds per tenant: tenant A's oldest entries gave way
	if b.tripped(breakerKey("tnt_a", "mgw_a", modelgateway.TierSelf, modelgateway.Credential{Value: "nap_0"}), "quota.read") {
		t.Fatal("tenant A's entries are bounded")
	}
	if n := len(b.open["tnt_a"]); n == 0 || n > maxBreakerEntries {
		t.Fatalf("tenant A holds %d breaker entries", n)
	}
	b.reset(victim)
	if b.tripped(victim, "accounts.read") {
		t.Fatal("reset must close the breaker")
	}
}

// TestManagementSelfReads 覆盖 New API 的 self 级别读取经 Gateway：连接确认了 self 级别时用管理 PAT 读用量与请求明细（筛选原样转给
// 后端）、价格、分组与模型，额度另带用户钱包；没有确认级别时这些读取 isolation_required、额度没有钱包部分、不解密管理凭据。PAT 缺少
// usage:read（403）只熔断用量读取，分组读取照常；401 熔断全部。结果与日志里没有 PAT、用户名与日志正文。
func TestManagementSelfReads(t *testing.T) {
	e := newProbeEnv(t)
	day := time.Now().UTC().Truncate(24 * time.Hour)
	napi := newapitest.New(t, newapitest.Options{
		Tokens:     []string{probeNewAPIKey},
		TokenUsage: map[string]newapitest.TokenUsage{probeNewAPIKey: {Remain: 70, Used: 30}},
		Users:      map[int]newapitest.User{42: {Username: "og-acme", Email: "SECRET_EMAIL", Role: 1, Quota: 900, UsedQuota: 100}},
		PATs: map[string]newapitest.PAT{
			"nap_SELF42":  {UserID: 42, Scopes: []string{"profile:read", "usage:read"}},
			"nap_PROFILE": {UserID: 42, Scopes: []string{"profile:read"}},
		},
		QuotaData:   []newapitest.QuotaRow{{UserID: 42, Model: "gpt-5", CreatedAt: day.Add(time.Hour).Unix(), Count: 2, Quota: 50, TokenUsed: 900}},
		Logs:        []newapitest.LogEntry{{UserID: 42, RequestID: "REQ42A", CreatedAt: day.Add(time.Hour).Unix(), Type: 2, Model: "gpt-5", TokenName: "og-conn", PromptTokens: 600, CompletionTokens: 300, Quota: 50}},
		Groups:      map[string]newapitest.GroupRatio{"default": {Ratio: 1}},
		GroupModels: []string{"gpt-5"},
		Pricing:     []newapitest.PricedModel{{Model: "gpt-5", ModelRatio: 0.625, CompletionRatio: 8, Groups: []string{"default"}}},
	})
	parse := func(raw string) *url.URL { u, _ := url.Parse(raw); return u }
	mgmt := &mapManagement{base: parse(napi.URL), keys: map[string]string{"mgw_self": "nap_SELF42", "mgw_none": "nap_SELF42", "mgw_profile": "nap_PROFILE"}}
	e.proxy.ModelGateway.Management = mgmt
	for id, scope := range map[string]string{"mgw_self": "self", "mgw_none": "", "mgw_profile": "self"} {
		e.fake.conns[id] = ModelConnectionProbe{PluginKey: newapi.PluginKey, External: true, Active: true, BaseURL: parse(napi.URL + "/v1"), ManagementScope: scope}
		e.fake.keys[id+"/"] = probeNewAPIKey
	}
	c := e.controlClient(t, ControlPlaneComponent)
	ctx := context.Background()
	var bodies []string
	read := func(req ManagementRequest) ManagementResult {
		t.Helper()
		res, err := c.ManageModelConnection(ctx, req)
		if err != nil {
			t.Fatalf("%+v: %v", req, err)
		}
		raw, _ := json.Marshal(res)
		bodies = append(bodies, string(raw))
		return res
	}
	today := day.Format(time.DateOnly)
	usage := func(id string) ManagementRequest {
		r := manageReq(domain.GatewayManageUsageRead, id)
		r.From, r.To = today, today
		return r
	}
	q := read(manageReq(domain.GatewayManageQuotaRead, "mgw_self"))
	if !q.OK || q.Quota == nil || q.Quota.Scope != "token" || q.UserQuota == nil || q.UserQuota.Scope != "balance" || q.UserQuota.Remaining != "900" {
		t.Fatalf("quota with the self tier: %+v", q)
	}
	u := read(usage("mgw_self"))
	if !u.OK || u.Usage == nil || u.Usage.Totals[0].Requests != 2 || len(u.Usage.Requests) != 1 || u.Usage.Requests[0].RequestID != "REQ42A" {
		t.Fatalf("usage %+v", u)
	}
	filtered := usage("mgw_self")
	filtered.RequestID, filtered.TokenName = "REQ-NONE", "og-conn"
	if u = read(filtered); !u.OK || len(u.Usage.Requests) != 0 {
		t.Fatalf("filtered usage %+v", u.Usage)
	}
	if p := read(manageReq(domain.GatewayManagePricingRead, "mgw_self")); !p.OK || p.Pricing == nil || len(p.Pricing.Models) != 1 {
		t.Fatalf("pricing %+v", p)
	}
	if r := read(manageReq(domain.GatewayManageRoutesRead, "mgw_self")); !r.OK || r.Routes == nil || len(r.Routes.Groups) != 1 || r.Routes.Models[0] != "gpt-5" {
		t.Fatalf("routes %+v", r)
	}
	// without a confirmed scope: no management credential is resolved
	calls := mgmt.calls
	for _, req := range []ManagementRequest{usage("mgw_none"), manageReq(domain.GatewayManageRoutesRead, "mgw_none"), manageReq(domain.GatewayManagePricingRead, "mgw_none")} {
		if res := read(req); res.ErrorClass != domain.GatewayIsolationRequired {
			t.Errorf("%s without the self tier: %+v", req.Op, res)
		}
	}
	if q := read(manageReq(domain.GatewayManageQuotaRead, "mgw_none")); !q.OK || q.UserQuota != nil || q.UserQuotaErrorClass != "" {
		t.Fatalf("quota without the self tier: %+v", q)
	}
	if mgmt.calls != calls {
		t.Fatal("a management credential was resolved without the self tier")
	}
	// a PAT without usage:read: the usage read is refused (403) and only that read trips
	if res := read(usage("mgw_profile")); res.ErrorClass != domain.GatewayManagementForbidden {
		t.Fatalf("usage without usage:read: %+v", res)
	}
	n := len(napi.ManagementRequests())
	if res := read(usage("mgw_profile")); res.ErrorClass != domain.GatewayManagementForbidden || len(napi.ManagementRequests()) != n {
		t.Fatalf("tripped usage read: %+v", res)
	}
	if res := read(manageReq(domain.GatewayManageRoutesRead, "mgw_profile")); !res.OK {
		t.Fatalf("routes after a 403 on usage: %+v", res)
	}
	// a rejected PAT (401) trips every self read of the credential
	napi.FailManagement(newapitest.GroupsPath, http.StatusUnauthorized)
	if res := read(manageReq(domain.GatewayManageRoutesRead, "mgw_self")); res.ErrorClass != domain.GatewayManagementForbidden {
		t.Fatalf("rejected PAT: %+v", res)
	}
	napi.Recover()
	n = len(napi.ManagementRequests())
	if res := read(manageReq(domain.GatewayManagePricingRead, "mgw_self")); res.ErrorClass != domain.GatewayManagementForbidden {
		t.Fatalf("pricing after a 401: %+v", res)
	}
	if q := read(manageReq(domain.GatewayManageQuotaRead, "mgw_self")); !q.OK || q.UserQuota != nil || q.UserQuotaErrorClass != domain.GatewayManagementForbidden {
		t.Fatalf("quota after a 401: %+v", q)
	}
	// the token quota is the inference credential's: one request, the PAT endpoints none
	for _, r := range napi.ManagementRequests()[n:] {
		if r.Path != newapitest.TokenUsagePath {
			t.Fatalf("a tripped PAT reached %s", r.Path)
		}
	}
	allowed := newapi.New(connector.Options{}).ManagementEndpoints()
	for _, r := range napi.ManagementRequests() {
		if !slices.Contains(allowed, connector.Endpoint{Method: r.Method, Path: r.Path}) {
			t.Errorf("New API saw %s %s", r.Method, r.Path)
		}
	}
	all := strings.Join(bodies, "\n") + e.logs.String()
	for _, s := range []string{"SECRET_", "nap_", "og-acme", "og-conn", probeNewAPIKey, napi.URL} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked into results or logs:\n%s", s, all)
		}
	}
}

// TestManagementReconcile 覆盖对账报告的后端读取（op usage.reconcile，PR E.6）：请求必须带 [since, until)（不超过 MaxReconcileSpan，其他 op
// 不能带），否则 400 且不调用后端；New API 在确认了 self 级别时以 PAT 读范围内的消费日志；没有级别时 isolation_required 且不解密管理凭据；
// Sub2API 的对账是 dedicated，控制面没有确认隔离时 isolation_required。结果与日志中没有凭据与后端的敏感字段。
func TestManagementReconcile(t *testing.T) {
	e := newProbeEnv(t)
	day := time.Now().UTC().Truncate(24 * time.Hour)
	napi := newapitest.New(t, newapitest.Options{
		Tokens: []string{probeNewAPIKey},
		Users:  map[int]newapitest.User{42: {Username: "og-acme", Role: 1}},
		PATs:   map[string]newapitest.PAT{"nap_SELF42": {UserID: 42, Scopes: []string{"profile:read", "usage:read"}}},
		Logs: []newapitest.LogEntry{
			{UserID: 42, RequestID: "REQ-IN", CreatedAt: day.Add(time.Hour).Unix(), Type: 2, Model: "gpt-5", TokenName: "SECRET_TOKEN", PromptTokens: 6, CompletionTokens: 3, Quota: 50},
			{UserID: 42, RequestID: "REQ-OUT", CreatedAt: day.Add(-time.Hour).Unix(), Type: 2},
		},
	})
	s2a := sub2apitest.New(t, sub2apitest.Options{InferenceKeys: []string{probeSub2Key}})
	parse := func(raw string) *url.URL { u, _ := url.Parse(raw); return u }
	mgmt := &mapManagement{base: parse(napi.URL), keys: map[string]string{"mgw_self": "nap_SELF42", "mgw_none": "nap_SELF42"}}
	e.proxy.ModelGateway.Management = mgmt
	for id, scope := range map[string]string{"mgw_self": "self", "mgw_none": ""} {
		e.fake.conns[id] = ModelConnectionProbe{PluginKey: newapi.PluginKey, External: true, Active: true, BaseURL: parse(napi.URL + "/v1"), ManagementScope: scope}
		e.fake.keys[id+"/"] = probeNewAPIKey
	}
	e.fake.conns["mgw_s2a"] = ModelConnectionProbe{PluginKey: sub2api.PluginKey, External: true, Active: true, BaseURL: parse(s2a.URL), ManagementScope: "dedicated"}
	e.fake.keys["mgw_s2a/"] = probeSub2Key
	c := e.controlClient(t, ControlPlaneComponent)
	ctx := context.Background()
	since, until := day, day.Add(24*time.Hour)
	reconcile := func(id string, since, until *time.Time) ManagementRequest {
		r := manageReq(domain.GatewayManageUsageReconcile, id)
		r.Since, r.Until = since, until
		return r
	}
	// invalid requests: 400, nothing read
	long := since.Add(MaxReconcileSpan + time.Second)
	usageWithSince := manageReq(domain.GatewayManageUsageRead, "mgw_self")
	usageWithSince.From, usageWithSince.To, usageWithSince.Since = since.Format(time.DateOnly), since.Format(time.DateOnly), &since
	for _, req := range []ManagementRequest{reconcile("mgw_self", nil, nil), reconcile("mgw_self", &until, &since), reconcile("mgw_self", &since, &long), usageWithSince} {
		if _, err := c.ManageModelConnection(ctx, req); !errors.Is(err, ErrModelGatewayUnavailable) {
			t.Errorf("%+v: %v", req, err)
		}
	}
	if n := len(napi.ManagementRequests()); n != 0 {
		t.Fatalf("%d backend requests for invalid reconciliations", n)
	}
	res, err := c.ManageModelConnection(ctx, reconcile("mgw_self", &since, &until))
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Reconciliation == nil || len(res.Reconciliation.Requests) != 1 || res.Reconciliation.Requests[0].RequestID != "REQ-IN" ||
		res.Reconciliation.Unit != modelgateway.UnitQuotaPoints {
		t.Fatalf("reconciliation %+v", res)
	}
	raw, _ := json.Marshal(res)
	calls := mgmt.calls
	for _, id := range []string{"mgw_none", "mgw_s2a"} {
		if r, err := c.ManageModelConnection(ctx, reconcile(id, &since, &until)); err != nil || r.ErrorClass != domain.GatewayIsolationRequired {
			t.Errorf("%s: %+v %v", id, r, err)
		}
	}
	if mgmt.calls != calls || len(s2a.ManagementRequests()) != 0 {
		t.Fatal("a reconciliation without the tier resolved a credential or reached the backend")
	}
	all := string(raw) + e.logs.String()
	for _, s := range []string{"SECRET_", "nap_", "og-acme", probeNewAPIKey, napi.URL} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked into results or logs:\n%s", s, all)
		}
	}
}
