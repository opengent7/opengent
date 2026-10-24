//go:build integration

// 外部连接的管理级别与级别探测（plan-model-gateway-plugins.md §6.1.1，PR E.3）：New API 连接申请 self 级别，保存时经 Gateway 用管理 PAT
// 读取 /api/user/self，与 external_scope_ref 比对后写入 management_result / management_identity；只有 ok 时连接具备 self 级别；
// 身份不一致、管理员 PAT、被拒的 PAT 都不具备；dedicated、不提供 self 的插件、缺少管理连接或后端用户时拒绝保存；轮换管理凭据重新探测；
// :check-management 手动探测（成员 403、跨租户 404、没有级别 409）；审计只有级别与结果；用户的敏感字段不进入响应、审计与数据库。
// PR E.4：确认 self 级别后经 Gateway 用 PAT 读钱包额度、用量与请求明细（按 request_id 筛选）、价格、分组与模型；没有确认级别的连接
// 读这些为 isolation_required、不使用 PAT；读取不进入账本，日志正文、IP、用户名、令牌名不进入响应。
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
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestModelGatewayManagementScope(t *testing.T) {
	ctx := context.Background()
	const (
		masterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		napiKey   = "sk-napiSCOPESECRETINFERENCE"
		selfPAT   = "nap_SCOPE-SECRET-SELF42"
		rootPAT   = "nap_SCOPE-SECRET-ROOT1"
		rotated   = "nap_SCOPE-SECRET-ROTATED"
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
	personal := []string{"profile:read", "api_key:read", "usage:read", "wallet:read"}
	now := time.Now().UTC()
	napi := newapitest.New(t, newapitest.Options{
		Tokens:     []string{napiKey},
		TokenUsage: map[string]newapitest.TokenUsage{"napiSCOPESECRETINFERENCE": {Remain: 800, Used: 200}},
		QuotaData:  []newapitest.QuotaRow{{UserID: 42, Model: "gpt-5", CreatedAt: now.Add(-time.Hour).Unix(), Count: 4, Quota: 400, TokenUsed: 4000}},
		Logs: []newapitest.LogEntry{
			{UserID: 42, RequestID: "20261025SCOPEREQ1", CreatedAt: now.Add(-time.Hour).Unix(), Type: 2, Model: "gpt-5", Group: "default", TokenName: "og-conn", TokenID: 5, PromptTokens: 700, CompletionTokens: 300, Quota: 100, UseTime: 2},
			{UserID: 42, RequestID: "20261025SCOPEREQ2", CreatedAt: now.Add(-30 * time.Minute).Unix(), Type: 2, Model: "gpt-5", Group: "default", TokenName: "og-conn", TokenID: 5, PromptTokens: 70, CompletionTokens: 30, Quota: 10, UseTime: 1, Stream: true},
			{UserID: 1, RequestID: "20261025ROOTREQ", CreatedAt: now.Add(-time.Hour).Unix(), Type: 2, Model: "gpt-5", TokenName: "root-token"},
		},
		Groups:      map[string]newapitest.GroupRatio{"default": {Ratio: 1}, "vip": {Ratio: 2}},
		GroupModels: []string{"gpt-5", "claude-sonnet-5"},
		Pricing:     []newapitest.PricedModel{{Model: "gpt-5", ModelRatio: 0.625, CompletionRatio: 8, Groups: []string{"default", "vip"}}},
		Users: map[int]newapitest.User{
			42: {Username: "og-acme", DisplayName: "SECRET_DISPLAY", Email: "SECRET_EMAIL@example.com", AffCode: "SECRET_AFF", Role: 1, Quota: 900},
			1:  {Username: "root", Email: "SECRET_ROOT_EMAIL", Role: 100},
		},
		PATs: map[string]newapitest.PAT{
			selfPAT: {UserID: 42, Scopes: personal}, rotated: {UserID: 42, Scopes: personal}, rootPAT: {UserID: 1, Scopes: personal},
		},
	})
	for _, k := range []string{"new-api", "sub2api"} {
		enableGatewayPlugin(t, c, w.adminA, hA, k)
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

	// the API refuses loopback addresses: connections are created against an unresolvable host (.invalid) and
	// pointed at the local fake in the database
	const unreachable = "https://napi-mgmt.invalid"
	newapiConn := func(name, pat, ref string) map[string]any {
		return map[string]any{
			"plugin_key": "new-api", "name": name, "inference_base_url": "https://napi.invalid", "inference_api_key": napiKey,
			"management_base_url": unreachable, "management_api_key": pat, "external_scope_ref": ref, "management_scope": "self",
		}
	}
	pointAtFake := func(id string) {
		t.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET management_base_url = $3, inference_base_url = $4 WHERE tenant_id = $1 AND id = $2`,
				w.tenantA, id, napi.URL, napi.URL+"/v1")
			return err
		}); err != nil {
			t.Fatal(err)
		}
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
	check := func(id string) response {
		t.Helper()
		return c.do(http.MethodPost, "/model-gateway/providers/"+id+":check-management", nil, bearer(w.adminA), hA)
	}
	var bodies []string

	// 1. saved with self: the probe runs on save; an unreachable management address is not ok, the connection has inference only
	r := c.do(http.MethodPost, "/model-gateway/providers", newapiConn("napi-self", selfPAT, "42"), bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	bodies = append(bodies, r.raw())
	selfID := r.str("id")
	if r.str("management_scope") != "self" || slices.Contains([]string{"", "pending", "ok"}, r.str("management_result")) ||
		r.str("management_checked_at") == "" {
		t.Fatalf("created %s", r.raw())
	}
	if got := tiers(selfID); !slices.Equal(got, []string{"inference"}) {
		t.Fatalf("tiers before the probe passed: %v", got)
	}
	// 2. re-checked against the backend: the PAT belongs to user 42 (the reference), a common user → ok and the self tier
	pointAtFake(selfID)
	r = check(selfID)
	expect(t, r, http.StatusOK, "")
	bodies = append(bodies, r.raw())
	if r.str("management_result") != "ok" || r.str("management_identity") != "42" || r.str("management_checked_at") == "" {
		t.Fatalf("checked %s", r.raw())
	}
	if got := tiers(selfID); !slices.Equal(got, []string{"inference", "self"}) {
		t.Fatalf("tiers after the probe: %v", got)
	}
	// the reference may be the username too
	r = c.do(http.MethodPost, "/model-gateway/providers", newapiConn("napi-name", selfPAT, "og-acme"), bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	nameID := r.str("id")
	pointAtFake(nameID)
	if r = check(nameID); r.str("management_result") != "ok" || r.str("management_identity") != "42" {
		t.Fatalf("username reference %s", r.raw())
	}
	// 3. another user's PAT, an administrator's PAT: never the self tier
	r = c.do(http.MethodPost, "/model-gateway/providers", newapiConn("napi-other", selfPAT, "43"), bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	otherID := r.str("id")
	pointAtFake(otherID)
	if r = check(otherID); r.str("management_result") != "identity_mismatch" || r.str("management_identity") != "42" {
		t.Fatalf("mismatch %s", r.raw())
	}
	r = c.do(http.MethodPost, "/model-gateway/providers", newapiConn("napi-root", rootPAT, "1"), bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	rootID := r.str("id")
	pointAtFake(rootID)
	if r = check(rootID); r.str("management_result") != "privileged_credential" {
		t.Fatalf("root %s", r.raw())
	}
	for _, id := range []string{otherID, rootID} {
		if got := tiers(id); !slices.Equal(got, []string{"inference"}) {
			t.Fatalf("%s tiers %v", id, got)
		}
	}
	// the self tier reads through the Gateway with the PAT (PR E.4): wallet, usage and requests, pricing, routes
	read := func(id, path string) response {
		t.Helper()
		r := c.do(http.MethodGet, "/model-gateway/providers/"+id+"/"+path, nil, bearer(w.adminA), hA)
		expect(t, r, http.StatusOK, "")
		bodies = append(bodies, r.raw())
		return r
	}
	ledgerBefore := llmLedgerRows(t, w.tenantA)
	r = read(selfID, "external-quota")
	if q, uq := r.body["quota"].(map[string]any), r.body["user_quota"].(map[string]any); r.body["ok"] != true || q["scope"] != "token" ||
		uq["scope"] != "balance" || uq["remaining"] != "900" || uq["unit"] != "quota_points" {
		t.Fatalf("quota with the self tier %s", r.raw())
	}
	r = read(selfID, "external-usage")
	u, _ := r.body["usage"].(map[string]any)
	reqs, _ := u["requests"].([]any)
	if r.body["ok"] != true || u["total_tokens_only"] != true || len(reqs) != 2 || !strings.Contains(r.raw(), `"period":"range"`) ||
		!strings.Contains(r.raw(), `"request_id":"20261025SCOPEREQ2"`) || strings.Contains(r.raw(), "20261025ROOTREQ") {
		t.Fatalf("usage with the self tier %s", r.raw())
	}
	r = read(selfID, "external-usage?request_id=20261025SCOPEREQ1")
	if reqs, _ := r.body["usage"].(map[string]any)["requests"].([]any); len(reqs) != 1 {
		t.Fatalf("usage by request ID %s", r.raw())
	}
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+selfID+"/external-usage?request_id=a%20b", nil, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = read(selfID, "external-pricing")
	if r.body["ok"] != true || !strings.Contains(r.raw(), `"group":"vip"`) || !strings.Contains(r.raw(), `"billing_mode":"ratio"`) {
		t.Fatalf("pricing with the self tier %s", r.raw())
	}
	r = read(selfID, "external-routes")
	if rt, _ := r.body["routes"].(map[string]any); r.body["ok"] != true || len(rt["groups"].([]any)) != 2 || len(rt["models"].([]any)) != 2 {
		t.Fatalf("routes with the self tier %s", r.raw())
	}
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+selfID+"/external-routes", nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+selfID+"/external-routes", nil, bearer(w.adminA), hB), http.StatusNotFound, "NOT_FOUND")
	// a connection without the confirmed tier reads nothing with the PAT
	before := len(napi.ManagementRequests())
	for _, p := range []string{"external-usage", "external-pricing", "external-routes"} {
		if r := read(otherID, p); r.str("error_class") != "isolation_required" {
			t.Fatalf("%s without the self tier %s", p, r.raw())
		}
	}
	if r := read(otherID, "external-quota"); r.body["user_quota"] != nil {
		t.Fatalf("quota without the self tier %s", r.raw())
	}
	for _, req := range napi.ManagementRequests()[before:] {
		if req.Path != newapitest.TokenUsagePath {
			t.Fatalf("a connection without the self tier used its PAT: %s", req.Path)
		}
	}
	if after := llmLedgerRows(t, w.tenantA); after != ledgerBefore {
		t.Fatalf("ledger rows %d → %d", ledgerBefore, after)
	}

	// a rejected PAT
	napi.FailManagement(newapitest.SelfPath, http.StatusUnauthorized)
	if r = check(nameID); r.str("management_result") != "management_forbidden" {
		t.Fatalf("rejected %s", r.raw())
	}
	napi.Recover()
	if r = check(nameID); r.str("management_result") != "ok" {
		t.Fatalf("re-checked after the backend was fixed %s", r.raw())
	}

	// 4. what cannot be saved
	for _, tc := range []struct {
		body  map[string]any
		field string
	}{
		{map[string]any{
			"plugin_key": "new-api", "name": "d", "inference_base_url": "https://n.invalid", "inference_api_key": napiKey,
			"management_base_url": unreachable, "management_api_key": selfPAT, "external_scope_ref": "42", "management_scope": "dedicated",
		}, "dedicated_attestation"},
		{map[string]any{
			"plugin_key": "sub2api", "name": "s", "inference_base_url": "https://s.invalid", "inference_api_key": napiKey,
			"management_base_url": unreachable, "management_api_key": selfPAT, "external_scope_ref": "42", "management_scope": "self",
		}, "management_scope"},
		{map[string]any{
			"plugin_key": "new-api", "name": "m", "inference_base_url": "https://n.invalid", "inference_api_key": napiKey,
			"external_scope_ref": "42", "management_scope": "self",
		}, "management_scope"},
		{map[string]any{
			"plugin_key": "new-api", "name": "r", "inference_base_url": "https://n.invalid", "inference_api_key": napiKey,
			"management_base_url": unreachable, "management_api_key": selfPAT, "management_scope": "self",
		}, "external_scope_ref"},
		{map[string]any{"plugin_key": "opengent", "name": "o", "upstream_provider": "anthropic", "management_scope": "self"}, "management_scope"},
	} {
		r = c.do(http.MethodPost, "/model-gateway/providers", tc.body, bearer(w.adminA), hA)
		expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
		if !strings.Contains(r.raw(), tc.field) {
			t.Fatalf("%v: %s", tc.body["name"], r.raw())
		}
	}

	// 5. rotating the management key probes again (here against the unreachable address): the self tier is gone
	// until a probe passes
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET management_base_url = $3, inference_base_url = 'https://napi.invalid'
			WHERE tenant_id = $1 AND id = $2`, w.tenantA, selfID, unreachable)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+selfID, map[string]any{"management_api_key": rotated}, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	if slices.Contains([]string{"", "pending", "ok"}, r.str("management_result")) || r.str("management_identity") != "" {
		t.Fatalf("rotated %s", r.raw())
	}
	if got := tiers(selfID); !slices.Equal(got, []string{"inference"}) {
		t.Fatalf("tiers after the rotation: %v", got)
	}
	// removing the management connection needs the scope back to none; none clears the probe state
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+selfID, map[string]any{"management_base_url": ""}, bearer(w.adminA), hA)
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+selfID, map[string]any{"management_base_url": "", "management_scope": "none"}, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	if r.str("management_scope") != "none" || r.str("management_result") != "" || r.str("management_identity") != "" || r.body["management_checked_at"] != nil {
		t.Fatalf("cleared %s", r.raw())
	}
	expect(t, check(selfID), http.StatusConflict, "INVALID_STATE")

	// 6. roles and tenants
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+nameID+":check-management", nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+nameID+":check-management", nil, bearer(w.adminA), hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+nameID+":check-management", nil, bearer(w.memberB), hA), http.StatusNotFound, "NOT_FOUND")

	// 7. the backend saw only allowlisted management calls (the PAT on the self endpoints, the inference token on
	// its quota); audit has the scope and result only; nothing sensitive in responses, Gateway logs, audit or the database
	conn := newapi.New(connector.Options{})
	for _, req := range napi.ManagementRequests() {
		if req.Method == http.MethodPost && req.Path == "/api/token/0/key" {
			continue // the probe's api_key:reveal check (PR E.7): token ID 0, never a real token
		}
		if req.Method != http.MethodGet || !conn.AllowedEndpoint(req.Method, req.Path) || req.NewAPIUser != "" ||
			(req.Path == newapitest.TokenUsagePath) != (req.Authorization == "Bearer "+napiKey) {
			t.Fatalf("New API saw %+v", req)
		}
	}
	var probes int
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND action = 'probeModelGatewayProviderManagement'
			AND params_digest ? 'result' AND params_digest ? 'management_scope'`, w.tenantA).Scan(&probes)
	}); err != nil {
		t.Fatal(err)
	}
	if probes < 8 {
		t.Fatalf("%d audited probes", probes)
	}
	all := strings.Join(bodies, "\n") + logs.String()
	for _, s := range []string{"SECRET_", selfPAT, rootPAT, rotated, napiKey, "og-acme", "og-conn", `"content"`, `"ip"`, `"username"`} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked into responses or Gateway logs:\n%s", s, all)
		}
	}
	if strings.Contains(logs.String(), napi.URL) {
		t.Fatalf("the backend address reached the Gateway logs:\n%s", logs.String())
	}
	for _, s := range []string{"SECRET_", selfPAT, rootPAT, rotated, "20261025SCOPEREQ", "gpt-5", "vip"} {
		if n := auditParamsContaining(t, s); n != 0 {
			t.Fatalf("%q in %d audit entries", s, n)
		}
	}
	if n := databaseRowsContaining(t, w.tenantA, "SECRET_"); n != 0 {
		t.Fatalf("a backend marker reached %d database rows", n)
	}
}
