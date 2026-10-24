//go:build integration

// 外部连接的专属后端级别（dedicated，plan-model-gateway-plugins.md §6.1.1，PR E.5）：平台按插件的"允许专属管理"开关（默认关，超级管理员，
// 审计）、租户管理员输入连接名确认（记录确认人与时间）、跨租户唯一性检查（只给出是否冲突）、平台自带的 Sub2API 不能使用 dedicated；
// 三个 connector 的 dedicated 读取（CLIProxyAPI 凭据 / 额度 / 请求数，Sub2API 账户 / 分组 / 管理员用量，New API 渠道）；开关关闭后
// isolation_required 且不调用后端；成员 403、跨租户 404；审计只有分类与数量；后端的敏感字段不进入响应、审计、日志与数据库。
package test

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi/cliproxyapitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api/sub2apitest"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestModelGatewayDedicatedManagement(t *testing.T) {
	ctx := context.Background()
	const (
		masterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		cpaKey    = "SECRET-DED-CPA-INFERENCE"
		cpaMgmt   = "SECRET-DED-CPA-MANAGEMENT"
		s2aKey    = "sk-SECRET-DED-S2A-INFERENCE"
		s2aAdmin  = "admin-SECRET-DED-S2A"
		napiKey   = "sk-napiDEDSECRETINFERENCE"
		napiAdmin = "nap_DED-SECRET-ADMIN"
		napiUser  = "nap_DED-SECRET-COMMON"
	)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	credAddr := lis.Addr().String()
	_ = lis.Close()
	uniq := strings.ToLower(time.Now().UTC().Format("150405.000000"))
	uniq = strings.ReplaceAll(uniq, ".", "")
	host := func(name string) string { return "https://" + name + "-" + uniq + ".invalid" }
	bundled := "http://bundled-s2a-" + uniq + ".invalid:8080"
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = masterKey
		cfg.ModelGateway.Enabled = true
		cfg.Tunnel.CredentialAddr = credAddr
		cfg.ModelGateway.BundledSub2APIURLs = []string{bundled}
	})
	w := setupWorld(t, c)
	hA, hB := tenantHeader(w.slugA), tenantHeader(w.slugB)
	now := time.Now().UTC()

	cpa := cliproxyapitest.New(t, cliproxyapitest.Options{
		InferenceKeys: []string{cpaKey}, ManagementKeyHash: cliproxyapitest.HashKey(t, cpaMgmt),
		Credentials: []cliproxyapitest.Credential{
			{
				ID: "codex-SECRET_FILE@example.com.json", Name: "codex-SECRET_FILE@example.com.json", Provider: "codex", Label: "dev-team@example.com",
				Status: "active", AccountType: "oauth", Account: "SECRET_ACCOUNT", Success: 7, Failed: 2,
				QuotaSignals: map[string]string{"x-codex-primary-used-percent": "45"},
			},
			{
				ID: "claude-key", Name: "claude-key", Provider: "claude", Label: "claude-apikey", Status: "active", AccountType: "api_key",
				Account: "sk-ant-SECRET_RAW", Success: 1,
			},
		},
	})
	s2a := sub2apitest.New(t, sub2apitest.Options{
		InferenceKeys: []string{s2aKey}, AdminKey: s2aAdmin, APIBaseURL: "https://sub2api-public-" + uniq + ".example.com",
		Groups: []sub2apitest.AdminGroup{{ID: 7, Name: "acme-group", Platform: "anthropic", RateMultiplier: 1.5, Models: []string{"claude-sonnet-5"}}},
		Accounts: []sub2apitest.AdminAccount{
			{ID: 1, Name: "SECRET-free-name@example.com", Platform: "anthropic", Type: "oauth", Status: "active", Schedulable: true, GroupIDs: []int64{7}},
			{ID: 2, Name: "not-this-group", Platform: "openai", Status: "active", GroupIDs: []int64{8}},
		},
		UsageLogs: []sub2apitest.AdminUsage{
			{
				RequestID: "33333333-0000-4000-8000-000000000001", CreatedAt: now.Add(-time.Hour), GroupID: 7, APIKeyID: 3, AccountID: 1, Model: "claude-sonnet-5",
				InputTokens: 10, OutputTokens: 2, TotalCost: 0.2, ActualCost: 0.3,
			},
			{RequestID: "44444444-0000-4000-8000-000000000002", CreatedAt: now.Add(-time.Hour), GroupID: 8, Model: "gpt-5"},
		},
	})
	napi := newapitest.New(t, newapitest.Options{
		Tokens: []string{napiKey},
		Users: map[int]newapitest.User{
			1:  {Username: "root", Email: "SECRET_ROOT_EMAIL", Role: 100},
			42: {Username: "og-common", Email: "SECRET_EMAIL", Role: 1},
		},
		PATs: map[string]newapitest.PAT{
			napiAdmin: {UserID: 1, Scopes: []string{"profile:read", "channel:read", "group:read", "log:read"}},
			napiUser:  {UserID: 42, Scopes: []string{"profile:read", "channel:read"}},
		},
		Channels:      []newapitest.Channel{{ID: 3, Type: 1, Status: 1, Name: "openai-SECRET-main", Group: "default"}},
		ServerAddress: "https://napi-public-" + uniq + ".example.com",
	})
	for _, k := range []string{"cliproxyapi", "new-api", "sub2api"} {
		enableGatewayPlugin(t, c, w.adminA, hA, k)
		enableGatewayPlugin(t, c, w.super, hB, k)
	}
	logs := &syncBuffer{}
	stop, _, err := app.ServeCredentials(&config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: credAddr, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: masterKey},
		ModelGateway: config.ModelGateway{
			Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute, MaxAttempts: 3, AffinityTTL: time.Hour,
		},
	}, db, built.CA, clock.Real{}, slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	eventually(t, "credential proxy listening", func() bool {
		conn, err := net.Dial("tcp", credAddr)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	})

	var bodies []string
	keep := func(r response) response { bodies = append(bodies, r.raw()); return r }
	setSwitch := func(plugin string, allow bool) response {
		t.Helper()
		return keep(c.do(http.MethodPost, "/platform/model-gateway/plugins/"+domain.GatewayPluginIDs[plugin]+":set-dedicated-management",
			map[string]any{"allow_dedicated_management": allow}, bearer(w.super)))
	}
	t.Cleanup(func() {
		for _, k := range []string{"cliproxyapi", "new-api", "sub2api"} {
			setSwitch(k, false)
		}
	})
	pointAt := func(tenantID, id, url string) {
		t.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET management_base_url = CASE WHEN management_base_url = '' THEN '' ELSE $3 END,
				inference_base_url = $4 WHERE tenant_id = $1 AND id = $2`, tenantID, id, url, url+"/v1")
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(id string, h opt) response {
		t.Helper()
		return keep(c.do(http.MethodPost, "/model-gateway/providers/"+id+":check-management", nil, bearer(w.adminA), h))
	}
	read := func(id, path string) response {
		t.Helper()
		r := keep(c.do(http.MethodGet, "/model-gateway/providers/"+id+"/"+path, nil, bearer(w.adminA), hA))
		expect(t, r, http.StatusOK, "")
		return r
	}
	tiers := func(id string) []string {
		t.Helper()
		r := c.do(http.MethodGet, "/model-gateway/providers/"+id+"/capabilities", nil, bearer(w.adminA), hA)
		expect(t, r, http.StatusOK, "")
		var out []string
		for _, v := range r.body["available_tiers"].([]any) {
			out = append(out, v.(string))
		}
		return out
	}
	cpaConn := func(name, attest string) map[string]any {
		body := map[string]any{
			"plugin_key": "cliproxyapi", "name": name, "inference_base_url": host(name), "inference_api_key": cpaKey,
			"management_base_url": host(name), "management_api_key": cpaMgmt, "management_scope": "dedicated",
		}
		if attest != "" {
			body["dedicated_attestation"] = attest
		}
		return body
	}
	ledgerBefore := llmLedgerRows(t, w.tenantA)

	// 1. the platform switch: default off, super admin only, the native plugin offers no dedicated tier
	r := keep(c.do(http.MethodPost, "/model-gateway/providers", cpaConn("cpa-ded", "cpa-ded"), bearer(w.adminA), hA))
	expect(t, r, http.StatusConflict, "MODEL_GATEWAY_DEDICATED_NOT_ALLOWED")
	expect(t, c.do(http.MethodPost, "/platform/model-gateway/plugins/"+domain.GatewayPluginIDs["cliproxyapi"]+":set-dedicated-management",
		map[string]any{"allow_dedicated_management": true}, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, setSwitch("opengent", true), http.StatusBadRequest, "INVALID_ARGUMENT")
	for _, k := range []string{"cliproxyapi", "new-api", "sub2api"} {
		r = setSwitch(k, true)
		expect(t, r, http.StatusOK, "")
		if r.body["allow_dedicated_management"] != true {
			t.Fatalf("switch %s", r.raw())
		}
	}
	r = c.do(http.MethodGet, "/model-gateway/plugins", nil, bearer(w.adminA), hA)
	if item := pluginItem(t, r, "cliproxyapi"); item["allow_dedicated_management"] != true {
		t.Fatalf("tenant view %v", item)
	}

	// 2. the attestation: required, the connection's name
	for _, attest := range []string{"", "another-name"} {
		r = keep(c.do(http.MethodPost, "/model-gateway/providers", cpaConn("cpa-ded", attest), bearer(w.adminA), hA))
		expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
		if !strings.Contains(r.raw(), "dedicated_attestation") {
			t.Fatalf("attestation %q: %s", attest, r.raw())
		}
	}
	r = keep(c.do(http.MethodPost, "/model-gateway/providers", cpaConn("cpa-ded", "cpa-ded"), bearer(w.adminA), hA))
	expect(t, r, http.StatusCreated, "")
	cpaID := r.str("id")
	if r.str("management_scope") != "dedicated" || r.str("dedicated_attested_at") == "" || r.str("dedicated_attested_by") == "" ||
		r.str("management_result") == "ok" {
		t.Fatalf("created %s", r.raw())
	}
	if got := tiers(cpaID); !slices.Equal(got, []string{"inference"}) {
		t.Fatalf("tiers before the probe passed: %v", got)
	}
	if r = read(cpaID, "external-accounts"); r.str("error_class") != "isolation_required" {
		t.Fatalf("accounts before the probe %s", r.raw())
	}

	// 3. CLIProxyAPI: probe against the backend, then the three dedicated reads
	pointAt(w.tenantA, cpaID, cpa.URL)
	r = check(cpaID, hA)
	expect(t, r, http.StatusOK, "")
	if r.str("management_result") != "ok" {
		t.Fatalf("checked %s", r.raw())
	}
	if got := tiers(cpaID); !slices.Equal(got, []string{"inference", "self", "dedicated"}) {
		t.Fatalf("tiers: %v", got)
	}
	r = read(cpaID, "external-accounts")
	accts, _ := r.body["accounts"].(map[string]any)["accounts"].([]any)
	if r.body["ok"] != true || len(accts) != 2 || !strings.Contains(r.raw(), `"label":"d***@e***.com"`) || !strings.Contains(r.raw(), `"success_requests":7`) {
		t.Fatalf("CLIProxyAPI accounts %s", r.raw())
	}
	r = read(cpaID, "external-quota")
	if q, _ := r.body["quota"].(map[string]any); r.body["ok"] != true || q["scope"] != "accounts" || q["unit"] != "signals" ||
		!strings.Contains(r.raw(), `"name":"x-codex-primary-used-percent","value":"45"`) {
		t.Fatalf("CLIProxyAPI quota %s", r.raw())
	}
	r = read(cpaID, "external-usage")
	if u, _ := r.body["usage"].(map[string]any); r.body["ok"] != true || u["unit"] != "requests" || !strings.Contains(r.raw(), `"period":"since_restart"`) ||
		!strings.Contains(r.raw(), `"requests":10`) || !strings.Contains(r.raw(), `"failed_requests":2`) {
		t.Fatalf("CLIProxyAPI usage %s", r.raw())
	}

	// 4. Sub2API: the group is required; reads the group's accounts, the group, and the admin usage as request details
	s2aConn := map[string]any{
		"plugin_key": "sub2api", "name": "s2a-ded", "inference_base_url": host("s2a-ded"), "inference_api_key": s2aKey,
		"management_base_url": host("s2a-ded"), "management_api_key": s2aAdmin, "management_scope": "dedicated", "dedicated_attestation": "s2a-ded",
	}
	r = keep(c.do(http.MethodPost, "/model-gateway/providers", s2aConn, bearer(w.adminA), hA))
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	if !strings.Contains(r.raw(), "external_scope_ref") {
		t.Fatalf("Sub2API without a group: %s", r.raw())
	}
	s2aConn["external_scope_ref"] = "7"
	r = keep(c.do(http.MethodPost, "/model-gateway/providers", s2aConn, bearer(w.adminA), hA))
	expect(t, r, http.StatusCreated, "")
	s2aID := r.str("id")
	pointAt(w.tenantA, s2aID, s2a.URL)
	if r = check(s2aID, hA); r.str("management_result") != "ok" || r.str("management_identity") != "7" {
		t.Fatalf("Sub2API checked %s", r.raw())
	}
	r = read(s2aID, "external-accounts")
	if accts, _ := r.body["accounts"].(map[string]any)["accounts"].([]any); r.body["ok"] != true || len(accts) != 1 || strings.Contains(r.raw(), "not-this-group") {
		t.Fatalf("Sub2API accounts %s", r.raw())
	}
	r = read(s2aID, "external-routes")
	if r.body["ok"] != true || !strings.Contains(r.raw(), `"name":"acme-group"`) || !strings.Contains(r.raw(), `"ratio":"1.5"`) {
		t.Fatalf("Sub2API routes %s", r.raw())
	}
	r = read(s2aID, "external-usage")
	if reqs, _ := r.body["usage"].(map[string]any)["requests"].([]any); r.body["ok"] != true || len(reqs) != 1 ||
		!strings.Contains(r.raw(), `"request_id":"33333333-0000-4000-8000-000000000001"`) || strings.Contains(r.raw(), "client:") ||
		!strings.Contains(r.raw(), `"amount":"0.3","cost_basis":"actual"`) || r.body["requests_error_class"] != nil {
		t.Fatalf("Sub2API usage %s", r.raw())
	}
	// the reconciliation report (PR E.6): the group's admin usage against the ledger, which has no attempt of this
	// connection — the backend's request is missing in OpenGent; the other group's request is not read
	r = read(s2aID, "reconciliation?from="+now.Add(-time.Hour).Format(time.DateOnly)+"&to="+now.Format(time.DateOnly))
	if rep, _ := r.body["report"].(map[string]any); r.body["ok"] != true || rep == nil || rep["unit"] != "usd" || rep["cost_compared"] != true ||
		!strings.Contains(r.raw(), `"missing_in_opengent":1`) || !strings.Contains(r.raw(), `"backend_records":1`) ||
		!strings.Contains(r.raw(), `"backend_request_id":"33333333-0000-4000-8000-000000000001"`) || strings.Contains(r.raw(), "44444444") ||
		!strings.Contains(r.raw(), `"cost":"0.2"`) || !strings.Contains(r.raw(), `"actual_cost":"0.3"`) {
		t.Fatalf("Sub2API reconciliation %s", r.raw())
	}

	// 5. New API: an administrator's PAT is dedicated; a common user's PAT is not privileged
	napiConn := func(name, pat string) map[string]any {
		return map[string]any{
			"plugin_key": "new-api", "name": name, "inference_base_url": host(name), "inference_api_key": napiKey,
			"management_base_url": host(name), "management_api_key": pat, "management_scope": "dedicated", "dedicated_attestation": name,
		}
	}
	r = keep(c.do(http.MethodPost, "/model-gateway/providers", napiConn("napi-ded", napiAdmin), bearer(w.adminA), hA))
	expect(t, r, http.StatusCreated, "")
	napiID := r.str("id")
	// a connection of another tenant on the same address: refused for dedicated (a boolean, no tenant named), allowed without it
	r = keep(c.do(http.MethodPost, "/model-gateway/providers", napiConn("napi-ded", napiAdmin), bearer(w.super), hB))
	expect(t, r, http.StatusConflict, "MODEL_GATEWAY_BACKEND_SHARED")
	if strings.Contains(r.raw(), w.tenantA) || strings.Contains(r.raw(), w.slugA) || strings.Contains(r.raw(), napiID) {
		t.Fatalf("the conflict names the other tenant: %s", r.raw())
	}
	pointAt(w.tenantA, napiID, napi.URL)
	if r = check(napiID, hA); r.str("management_result") != "ok" || r.str("management_identity") != "1" {
		t.Fatalf("New API checked %s", r.raw())
	}
	r = read(napiID, "external-accounts")
	if r.body["ok"] != true || !strings.Contains(r.raw(), `"provider":"openai"`) || !strings.Contains(r.raw(), `"status":"active"`) {
		t.Fatalf("New API accounts %s", r.raw())
	}
	r = keep(c.do(http.MethodPost, "/model-gateway/providers", napiConn("napi-common", napiUser), bearer(w.adminA), hA))
	expect(t, r, http.StatusCreated, "")
	commonID := r.str("id")
	pointAt(w.tenantA, commonID, napi.URL)
	if r = check(commonID, hA); r.str("management_result") != "not_privileged" {
		t.Fatalf("common PAT %s", r.raw())
	}
	if r = read(commonID, "external-accounts"); r.str("error_class") != "isolation_required" {
		t.Fatalf("not privileged reads %s", r.raw())
	}

	// 6. the uniqueness check runs again on every dedicated read and probe: a connection of tenant B on the same
	// backend (here the same fake) stops tenant A's dedicated reads without reaching the backend
	r = keep(c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "cliproxyapi", "name": "cpa-b", "inference_base_url": host("cpa-b"), "inference_api_key": cpaKey,
	}, bearer(w.super), hB))
	expect(t, r, http.StatusCreated, "")
	bID := r.str("id")
	pointAt(w.tenantB, bID, cpa.URL)
	before := len(cpa.ManagementRequests())
	if r = read(cpaID, "external-accounts"); r.str("error_class") != "isolation_required" {
		t.Fatalf("shared backend read %s", r.raw())
	}
	if len(cpa.ManagementRequests()) != before {
		t.Fatal("a shared backend was read with the global credential")
	}
	if r = check(cpaID, hA); r.str("management_result") != "shared_backend" {
		t.Fatalf("shared backend probe %s", r.raw())
	}
	expect(t, c.do(http.MethodDelete, "/model-gateway/providers/"+bID, nil, bearer(w.super), hB), http.StatusNoContent, "")
	if r = check(cpaID, hA); r.str("management_result") != "ok" {
		t.Fatalf("after the other connection was removed %s", r.raw())
	}

	// 7. switch off: no dedicated tier, isolation_required without calling the backend, no probe; back on restores
	expect(t, setSwitch("cliproxyapi", false), http.StatusOK, "")
	before = len(cpa.ManagementRequests())
	if got := tiers(cpaID); !slices.Equal(got, []string{"inference"}) {
		t.Fatalf("tiers with the switch off: %v", got)
	}
	for _, p := range []string{"external-accounts", "external-quota", "external-usage"} {
		if r = read(cpaID, p); r.str("error_class") != "isolation_required" {
			t.Fatalf("%s with the switch off %s", p, r.raw())
		}
	}
	expect(t, check(cpaID, hA), http.StatusConflict, "MODEL_GATEWAY_DEDICATED_NOT_ALLOWED")
	if len(cpa.ManagementRequests()) != before {
		t.Fatal("the backend was called with the switch off")
	}
	expect(t, setSwitch("cliproxyapi", true), http.StatusOK, "")
	if r = read(cpaID, "external-accounts"); r.body["ok"] != true {
		t.Fatalf("switch back on %s", r.raw())
	}

	// 8. the platform-bundled Sub2API never gets the dedicated tier
	bundledConn := map[string]any{
		"plugin_key": "sub2api", "name": "s2a-bundled", "inference_base_url": bundled, "inference_api_key": s2aKey,
		"management_base_url": bundled, "management_api_key": s2aAdmin, "management_scope": "dedicated", "dedicated_attestation": "s2a-bundled",
		"external_scope_ref": "7",
	}
	r = keep(c.do(http.MethodPost, "/model-gateway/providers", bundledConn, bearer(w.adminA), hA))
	expect(t, r, http.StatusConflict, "MODEL_GATEWAY_DEDICATED_NOT_ALLOWED")
	if !strings.Contains(r.raw(), "bundled_backend") {
		t.Fatalf("bundled %s", r.raw())
	}
	delete(bundledConn, "dedicated_attestation")
	bundledConn["management_scope"] = "none"
	expect(t, keep(c.do(http.MethodPost, "/model-gateway/providers", bundledConn, bearer(w.adminA), hA)), http.StatusCreated, "")

	// 9. a new address needs the attestation again; leaving dedicated clears it
	r = keep(c.do(http.MethodPost, "/model-gateway/providers", napiConn("napi-leave", napiAdmin), bearer(w.adminA), hA))
	expect(t, r, http.StatusCreated, "")
	leaveID := r.str("id")
	r = keep(c.do(http.MethodPatch, "/model-gateway/providers/"+leaveID, map[string]any{"inference_base_url": host("napi-moved")}, bearer(w.adminA), hA))
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	if !strings.Contains(r.raw(), "dedicated_attestation") {
		t.Fatalf("moved without attestation %s", r.raw())
	}
	r = keep(c.do(http.MethodPatch, "/model-gateway/providers/"+leaveID, map[string]any{"management_scope": "none"}, bearer(w.adminA), hA))
	expect(t, r, http.StatusOK, "")
	if r.body["dedicated_attested_at"] != nil || r.body["dedicated_attested_by"] != nil || r.str("management_result") != "" {
		t.Fatalf("left dedicated %s", r.raw())
	}

	// 10. roles and tenants
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+cpaID+"/external-accounts", nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+cpaID+"/external-accounts", nil, bearer(w.adminA), hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+cpaID+"/external-accounts", nil, bearer(w.memberB), hA), http.StatusNotFound, "NOT_FOUND")

	// 11. audit: the switch (cross-tenant), the attestation, reads with counts and classes only
	var switches, reads, shared int
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE action = 'setModelGatewayPluginDedicatedManagement'
			AND params_digest ? 'allow_dedicated_management' AND params_digest ? 'dedicated_connections'`).Scan(&switches); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND action = 'getModelGatewayProviderExternalAccounts'`,
			w.tenantA).Scan(&reads); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND action = 'getModelGatewayProviderExternalAccounts'
			AND params_digest ->> 'shared_backend' = 'true'`, w.tenantA).Scan(&shared)
	}); err != nil {
		t.Fatal(err)
	}
	if switches < 5 || reads < 8 || shared != 1 {
		t.Fatalf("audit: %d switches, %d account reads, %d shared", switches, reads, shared)
	}
	if after := llmLedgerRows(t, w.tenantA); after != ledgerBefore {
		t.Fatalf("ledger rows %d → %d", ledgerBefore, after)
	}

	// 12. nothing sensitive in responses, Gateway logs, audit or the database; the backends saw only allowlisted calls
	all := strings.Join(bodies, "\n") + logs.String()
	for _, s := range []string{
		"SECRET_", "SECRET-", cpaMgmt, s2aAdmin, napiAdmin, "dev-team@", "sk-ant", "codex-SECRET", "not-this-group",
		"og-common", `"email"`, `"project_id"`, `"id_token"`, `"path"`,
	} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked into responses or Gateway logs", s)
		}
	}
	for _, u := range []string{cpa.URL, s2a.URL, napi.URL} {
		if strings.Contains(logs.String(), u) {
			t.Fatal("a backend address reached the Gateway logs")
		}
	}
	for _, s := range []string{"SECRET", "x-codex-primary", "acme-group", "33333333", "dev-team"} {
		if n := auditParamsContaining(t, s); n != 0 {
			t.Fatalf("%q in %d audit entries", s, n)
		}
	}
	if n := databaseRowsContaining(t, w.tenantA, "SECRET"); n != 0 {
		t.Fatalf("a backend marker reached %d database rows", n)
	}
	for _, req := range cpa.ManagementRequests() {
		if req.Method != http.MethodGet || req.Path != "/v8/management/credentials" {
			t.Fatalf("CLIProxyAPI saw %s %s", req.Method, req.Path)
		}
	}
	if cpa.Bans() != 0 {
		t.Fatal("CLIProxyAPI banned the Gateway")
	}
	for _, req := range s2a.ManagementRequests() {
		if req.Method != http.MethodGet || (strings.HasPrefix(req.Path, "/api/v1/admin/") && !slices.Contains(
			[]string{"/api/v1/admin/accounts", "/api/v1/admin/groups/7", "/api/v1/admin/usage"}, req.Path)) {
			t.Fatalf("Sub2API saw %s %s", req.Method, req.Path)
		}
	}
	// the scope probe checks api_key:reveal with token ID 0 (PR E.7; never a real token); nothing else writes or reveals
	for _, req := range napi.ManagementRequests() {
		if (req.Method != http.MethodGet || strings.Contains(req.Path, "/key")) && (req.Method != http.MethodPost || req.Path != "/api/token/0/key") {
			t.Fatalf("New API saw %s %s", req.Method, req.Path)
		}
	}
}
