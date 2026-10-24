//go:build integration

// 外部连接的管理通道（plan-model-gateway-plugins.md §6.1.1，PR E.2：框架与 inference 级别）：连接的有效能力、经 Gateway 内部端点
// `/internal/model-gateway/manage` 读取后端上报的额度 / 用量 / 倍率（New API、Sub2API 的假后端）；能力不可用时不调用 Gateway；
// 成员 403、跨租户 404；审计只有能力、分类与数量；读取结果不进入 OpenGent 账本；后端的敏感字段与凭据不进入响应、审计、Gateway 日志与
// 数据库。另覆盖管理凭据的解析：只有 ModelManagementCredential 解密 backend_management 用途的密钥，推理路径的 ModelCredential 拿不到它。
package test

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api/sub2apitest"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestModelGatewayManagementReads(t *testing.T) {
	ctx := context.Background()
	// other tests in the shared database audit catalog entries of the same public model names: only entries this
	// test adds count
	auditBaseline := map[string]int{}
	for _, s := range []string{"claude-sonnet-5", "37.5"} {
		auditBaseline[s] = auditParamsContaining(t, s)
	}
	const (
		masterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		napiKey   = "sk-napiMGMTSECRETINFERENCE"
		napiMgmt  = "nap_MGMT-SECRET-MANAGEMENT"
		s2aKey    = "sk-s2a-MGMT-SECRET-INFERENCE"
		s2aAdmin  = "admin-MGMT-SECRET-ADMIN"
		cpaKey    = "sk-cpa-MGMT-SECRET-INFERENCE"
	)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	credAddr := lis.Addr().String()
	_ = lis.Close()
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = masterKey
		cfg.ModelGateway.Enabled = true
		cfg.Tunnel.CredentialAddr = credAddr
	})
	w := setupWorld(t, c)
	hA, hB := tenantHeader(w.slugA), tenantHeader(w.slugB)

	napi := newapitest.New(t, newapitest.Options{
		Tokens: []string{napiKey}, ManagementKey: napiMgmt,
		TokenUsage: map[string]newapitest.TokenUsage{"napiMGMTSECRETINFERENCE": {Remain: 800, Used: 200}},
	})
	s2a := sub2apitest.New(t, sub2apitest.Options{InferenceKeys: []string{s2aKey}, AdminKey: s2aAdmin})
	for _, k := range []string{"new-api", "sub2api", "cliproxyapi"} {
		enableGatewayPlugin(t, c, w.adminA, hA, k)
	}
	create := func(body map[string]any) string {
		t.Helper()
		r := c.do(http.MethodPost, "/model-gateway/providers", body, bearer(w.adminA), hA)
		expect(t, r, http.StatusCreated, "")
		return r.str("id")
	}
	napiID := create(map[string]any{
		"plugin_key": "new-api", "name": "napi", "backend_version": "v1.0.0-rc.44",
		"inference_base_url": "https://napi.example.com", "inference_api_key": napiKey,
		"management_base_url": "https://napi-admin.example.com", "management_api_key": napiMgmt,
	})
	s2aID := create(map[string]any{
		"plugin_key": "sub2api", "name": "s2a", "backend_version": "0.2.16",
		"inference_base_url": "https://s2a.example.com", "inference_api_key": s2aKey,
	})
	cpaID := create(map[string]any{
		"plugin_key": "cliproxyapi", "name": "cpa", "backend_version": "v8.0.36",
		"inference_base_url": "https://cpa.example.com", "inference_api_key": cpaKey,
	})
	r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "native-b", "upstream_provider": "anthropic",
	}, bearer(w.super), hB)
	expect(t, r, http.StatusCreated, "")
	otherTenantID := r.str("id")
	// the management API refuses loopback addresses; point the connections at the local fakes
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for id, u := range map[string]string{napiID: napi.URL + "/v1", s2aID: s2a.URL} {
			if _, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET inference_base_url = $3 WHERE tenant_id = $1 AND id = $2`, w.tenantA, id, u); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 1. capabilities: control-plane data only (no Gateway needed)
	r = c.do(http.MethodGet, "/model-gateway/providers/"+s2aID+"/capabilities", nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	caps := map[string]map[string]any{}
	for _, it := range r.body["items"].([]any) {
		m := it.(map[string]any)
		caps[m["capability"].(string)] = m
	}
	// the dedicated-tier capabilities are implemented (PR E.5) but the connection has no dedicated scope
	if r.str("plugin_version") != "1.2.1" || len(caps) != 12 || caps["quota.read"]["status"] != "supported" || caps["quota.read"]["tier"] != "inference" ||
		caps["usage.read"]["status"] != "supported" || caps["pricing.read"]["status"] != "supported" ||
		caps["accounts.read"]["reason"] != "tier_unavailable" || caps["accounts.read"]["tier"] != "dedicated" ||
		caps["routes.write"]["reason"] != "not_verified" ||
		caps["tokens.issue"]["reason"] != "not_offered" || caps["inference"]["status"] != "supported" {
		t.Fatalf("sub2api capabilities %s", r.raw())
	}
	r = c.do(http.MethodGet, "/model-gateway/providers/"+napiID+"/capabilities", nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	if !strings.Contains(r.raw(), `"capability":"usage.read","reason":"tier_unavailable","status":"unsupported","tier":"self"`) {
		t.Fatalf("new api capabilities %s", r.raw())
	}
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+s2aID+"/capabilities", nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+otherTenantID+"/capabilities", nil, bearer(w.adminA), hA), http.StatusNotFound, "NOT_FOUND")

	read := func(id, path string) response {
		t.Helper()
		return c.do(http.MethodGet, "/model-gateway/providers/"+id+"/"+path, nil, bearer(w.adminA), hA)
	}
	// 2. a supported read needs the Gateway: UNAVAILABLE before it runs; an unsupported one answers without it
	expect(t, read(s2aID, "external-quota"), http.StatusServiceUnavailable, "UNAVAILABLE")
	r = read(cpaID, "external-quota")
	expect(t, r, http.StatusOK, "")
	// CLIProxyAPI's quota is dedicated-tier (PR E.5); the connection has no management connection at all
	if r.body["ok"] != false || r.str("error_class") != "management_not_configured" {
		t.Fatalf("cliproxyapi quota %s", r.raw())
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
	ledgerBefore := llmLedgerRows(t, w.tenantA)

	var bodies []string
	r = read(napiID, "external-quota")
	expect(t, r, http.StatusOK, "")
	bodies = append(bodies, r.raw())
	q, _ := r.body["quota"].(map[string]any)
	if r.body["ok"] != true || q["scope"] != "token" || q["unit"] != "quota_points" || q["used"] != "200" || q["limit"] != "1000" ||
		q["source"] != "backend_reported" || q["backend_version"] != "v1.0.0-rc.44" {
		t.Fatalf("new api quota %s", r.raw())
	}
	r = read(s2aID, "external-quota")
	expect(t, r, http.StatusOK, "")
	bodies = append(bodies, r.raw())
	if q, _ := r.body["quota"].(map[string]any); r.body["ok"] != true || q["scope"] != "key" || q["unit"] != "usd" || q["remaining"] != "37.5" {
		t.Fatalf("sub2api quota %s", r.raw())
	}
	today := time.Now().UTC().Format(time.DateOnly)
	r = read(s2aID, "external-usage?from="+time.Now().UTC().AddDate(0, 0, -2).Format(time.DateOnly)+"&to="+today)
	expect(t, r, http.StatusOK, "")
	bodies = append(bodies, r.raw())
	u, _ := r.body["usage"].(map[string]any)
	if r.body["ok"] != true || len(u["daily"].([]any)) != 3 || len(u["models"].([]any)) != 1 || !strings.Contains(r.raw(), `"cost_basis":"actual"`) {
		t.Fatalf("sub2api usage %s", r.raw())
	}
	expect(t, read(s2aID, "external-usage?from=2020-01-01"), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = read(s2aID, "external-pricing")
	expect(t, r, http.StatusOK, "")
	bodies = append(bodies, r.raw())
	if r.body["ok"] != true || !strings.Contains(r.raw(), `"kind":"effective"`) {
		t.Fatalf("sub2api pricing %s", r.raw())
	}
	// New API usage, pricing and routes need the self tier, which this connection (management scope none) lacks:
	// isolation_required without a Gateway call
	before := len(napi.Requests())
	for _, p := range []string{"external-usage", "external-pricing", "external-routes"} {
		r = read(napiID, p)
		expect(t, r, http.StatusOK, "")
		if r.str("error_class") != "isolation_required" {
			t.Fatalf("new api %s %s", p, r.raw())
		}
	}
	if len(napi.Requests()) != before {
		t.Fatal("an unsupported read reached New API")
	}
	// the backend rejects the key: management_forbidden, then the breaker holds until the key changes
	s2a.FailManagement(sub2apitest.UsagePath, http.StatusUnauthorized)
	r = read(s2aID, "external-quota")
	if r.str("error_class") != "management_forbidden" {
		t.Fatalf("rejected key %s", r.raw())
	}
	s2a.Recover()
	if r = read(s2aID, "external-quota"); r.str("error_class") != "management_forbidden" {
		t.Fatalf("breaker %s", r.raw())
	}
	// role and tenant checks
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+s2aID+"/external-quota", nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+s2aID+"/external-quota", nil, bearer(w.memberB), hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, read(otherTenantID, "external-quota"), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+s2aID+"/external-pricing", nil, bearer(w.adminA), hB), http.StatusNotFound, "NOT_FOUND")

	// 3. the backends saw only allowlisted management calls; New API's PAT was never used
	for _, req := range napi.ManagementRequests() {
		if req.Method != http.MethodGet || req.Path != newapitest.TokenUsagePath || strings.Contains(req.Authorization, napiMgmt) {
			t.Fatalf("New API saw %+v", req)
		}
	}
	for _, req := range s2a.ManagementRequests() {
		if req.Path != sub2apitest.UsagePath && req.Path != sub2apitest.BillingPath && req.Path != sub2apitest.PublicSettingsPath {
			t.Fatalf("Sub2API saw %s %s", req.Method, req.Path)
		}
		if req.XAPIKey != "" {
			t.Fatalf("Sub2API saw an admin key: %+v", req)
		}
	}
	// 4. never in the ledger
	if after := llmLedgerRows(t, w.tenantA); after != ledgerBefore {
		t.Fatalf("ledger rows %d → %d", ledgerBefore, after)
	}
	// 5. audit: one entry per completed read, capability and class only; nothing sensitive in responses, audit, logs or the database
	var audited int
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND result = 'success' AND action IN
			('getModelGatewayProviderExternalQuota','getModelGatewayProviderExternalUsage','getModelGatewayProviderExternalPricing')`, w.tenantA).Scan(&audited)
	}); err != nil {
		t.Fatal(err)
	}
	if audited < 9 {
		t.Fatalf("%d audited reads", audited)
	}
	all := strings.Join(bodies, "\n") + logs.String()
	for _, s := range []string{"SECRET_", napiKey, napiMgmt, s2aKey, s2aAdmin, cpaKey, napi.URL, s2a.URL} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked into responses or Gateway logs:\n%s", s, all)
		}
	}
	for _, s := range []string{"SECRET_", napiKey, napiMgmt, s2aKey, "claude-sonnet-5", "37.5"} {
		if n := auditParamsContaining(t, s) - auditBaseline[s]; n != 0 {
			t.Fatalf("%q in %d audit entries", s, n)
		}
	}
	if n := databaseRowsContaining(t, w.tenantA, "SECRET_"); n != 0 {
		t.Fatalf("a backend marker reached %d database rows", n)
	}

	// 6. the management credential resolver: only ModelManagementCredential opens the backend_management secret
	key, _ := secret.ParseMasterKey(masterKey)
	box, err := secret.New(key)
	if err != nil {
		t.Fatal(err)
	}
	creds := service.NewCredentialService(db, box)
	inf, err := creds.ModelCredential(ctx, w.tenantA, napiID, "")
	if err != nil || inf.Value != napiKey {
		t.Fatalf("inference credential: %v", err)
	}
	mc, err := creds.ModelManagementCredential(ctx, w.tenantA, napiID)
	if err != nil || mc.Credential.Value != napiMgmt || mc.BaseURL.Host != "napi-admin.example.com" {
		t.Fatalf("management credential: %v", err)
	}
	if _, err := creds.ModelManagementCredential(ctx, w.tenantA, s2aID); err != gateway.ErrManagementNotConfigured {
		t.Fatalf("no management key: %v", err)
	}
	if _, err := creds.ModelManagementCredential(ctx, w.tenantB, napiID); err != gateway.ErrManagementNotConfigured {
		t.Fatalf("other tenant: %v", err)
	}
	// a connection whose inference slot pointed at the management secret would still not hand it to /m/
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET status = 'disabled' WHERE tenant_id = $1 AND id = $2`, w.tenantA, napiID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ModelManagementCredential(ctx, w.tenantA, napiID); err != gateway.ErrManagementNotConfigured {
		t.Fatalf("disabled connection: %v", err)
	}
}

// llmLedgerRows counts the tenant's LLM ledger rows (events, attempts, hourly rollups).
func llmLedgerRows(t *testing.T, tenantID string) int {
	t.Helper()
	ctx := context.Background()
	var n int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM llm_usage_events) + (SELECT count(*) FROM llm_attempts) +
			(SELECT count(*) FROM llm_usage_hourly)`).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

// databaseRowsContaining counts the tenant's model gateway rows (connections, catalog) and audit entries whose
// text contains s.
func databaseRowsContaining(t *testing.T, tenantID, s string) int {
	t.Helper()
	ctx := context.Background()
	var n int
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM model_gateway_providers p WHERE p.tenant_id = $1 AND p::text LIKE '%' || $2 || '%') +
			(SELECT count(*) FROM model_catalog_entries e WHERE e.tenant_id = $1 AND e::text LIKE '%' || $2 || '%') +
			(SELECT count(*) FROM audit_logs a WHERE a.tenant_id = $1 AND a::text LIKE '%' || $2 || '%') +
			(SELECT count(*) FROM llm_usage_events l WHERE l.tenant_id = $1 AND l::text LIKE '%' || $2 || '%')`, tenantID, s).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}
