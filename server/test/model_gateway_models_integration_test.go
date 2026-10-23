//go:build integration

// 模型网关的模型发现（`GET /model-gateway/providers/{id}/upstream-models`）：与连接测试一样经 Gateway 代换监听的内部端点
// `/internal/model-gateway/models`（只接受控制面证书）执行，Gateway 在租户作用域内读取连接与凭据并调用插件的 models 能力；控制面
// 只拿到模型的公开元数据与分类并写审计。覆盖：自有供应商（Anthropic Models API）与 CLIProxyAPI 外部连接成功、凭据错误（auth）、
// 跨租户 404、成员 403、Gateway 不可达 UNAVAILABLE；凭据与上游的其他字段不进入响应、审计与日志。
package test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi/cliproxyapitest"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestModelGatewayUpstreamModels(t *testing.T) {
	ctx := context.Background()
	const (
		nativeKey = "sk-ant-MODELS-SECRET-NATIVE"
		wrongKey  = "sk-ant-MODELS-SECRET-WRONG"
		cpaKey    = "sk-cpa-MODELS-SECRET-INFERENCE"
	)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	credAddr := lis.Addr().String()
	_ = lis.Close()
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		cfg.ModelGateway.Enabled = true
		cfg.Tunnel.CredentialAddr = credAddr
	})
	w := setupWorld(t, c)
	hA, hB := tenantHeader(w.slugA), tenantHeader(w.slugB)

	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" || r.URL.Query().Get("limit") != "1000" {
			t.Errorf("native upstream saw %s %s", r.Method, r.URL)
		}
		if r.Header.Get("X-Api-Key") != nativeKey {
			rw.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(rw, `{"type":"error","error":{"message":"SECRET_UPSTREAM_ERROR"}}`)
			return
		}
		_, _ = io.WriteString(rw, `{"data":[{"type":"model","id":"claude-sonnet-5","display_name":"Claude Sonnet 5",`+
			`"created_at":"2026-09-01T00:00:00Z","owner":"SECRET_OWNER"},{"type":"model","id":"claude-haiku-5"}],"has_more":false}`)
	}))
	defer upstream.Close()
	cpa := cliproxyapitest.New(t, cliproxyapitest.Options{InferenceKeys: []string{cpaKey}, Models: []string{"cpa-claude", "cpa-gpt"}})

	r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "native-models", "upstream_provider": "anthropic", "upstream_base_url": "https://upstream.example.com",
	}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	nativeID := r.str("id")
	r = c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/accounts",
		map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": nativeKey}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	accountID := r.str("id")
	// 外部 connector 默认不对租户启用（插件目录），先由租户管理员启用。
	enableGatewayPlugin(t, c, w.adminA, hA, "cliproxyapi")
	r = c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "cliproxyapi", "name": "cpa-models", "backend_version": "v8.0.36", "inference_base_url": "https://cpa.example.com",
		"inference_api_key": cpaKey,
	}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	cpaID := r.str("id")
	r = c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "native-b", "upstream_provider": "anthropic",
	}, bearer(w.super), hB)
	expect(t, r, http.StatusCreated, "")
	otherTenantID := r.str("id")
	// 管理接口拒绝回环地址；测试把连接地址指向本机的假服务。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET upstream_base_url = $2 WHERE tenant_id = $1 AND id = $3`,
			w.tenantA, upstream.URL, nativeID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET inference_base_url = $2 WHERE tenant_id = $1 AND id = $3`,
			w.tenantA, cpa.URL, cpaID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	list := func(id, token string, h opt) response {
		t.Helper()
		return c.do(http.MethodGet, "/model-gateway/providers/"+id+"/upstream-models", nil, bearer(token), h)
	}

	// Gateway 还没有启动：UNAVAILABLE。
	expect(t, list(nativeID, w.adminA, hA), http.StatusServiceUnavailable, "UNAVAILABLE")

	logs := &syncBuffer{}
	stop, _, err := app.ServeCredentials(&config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: credAddr, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="},
		ModelGateway: config.ModelGateway{
			Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute, MaxAttempts: 3, AffinityTTL: time.Hour,
		},
	}, db, built.CA, clock.Real{}, slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	defer func() {
		if !stopped {
			stop()
		}
	}()
	eventually(t, "credential proxy listening", func() bool {
		conn, err := net.Dial("tcp", credAddr)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	})

	var bodies []string
	check := func(id string, ids []string, class string) {
		t.Helper()
		r := list(id, w.adminA, hA)
		expect(t, r, http.StatusOK, "")
		bodies = append(bodies, r.raw())
		items, _ := r.body["items"].([]any)
		var got []string
		for _, it := range items {
			got = append(got, it.(map[string]any)["id"].(string))
		}
		if strings.Join(got, ",") != strings.Join(ids, ",") || r.body["truncated"] != false || r.str("checked_at") == "" ||
			(class == "" && r.body["error_class"] != nil) || (class != "" && r.str("error_class") != class) {
			t.Fatalf("%s: %s", id, r.raw())
		}
		for k := range r.body {
			if k != "items" && k != "truncated" && k != "error_class" && k != "checked_at" {
				t.Fatalf("unexpected field %q: %s", k, r.raw())
			}
		}
	}
	// 1. 成功：自有供应商（第一个启用的账户，Anthropic Models API）与 CLIProxyAPI（推理 Key）。
	check(nativeID, []string{"claude-sonnet-5", "claude-haiku-5"}, "")
	if !strings.Contains(bodies[0], `"display_name":"Claude Sonnet 5"`) {
		t.Fatalf("display name: %s", bodies[0])
	}
	check(cpaID, []string{"cpa-claude", "cpa-gpt"}, "")
	// 2. 凭据错误：账户 Key 轮换为错误值后为 auth，items 为空；上游错误正文不回显。
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+nativeID+"/accounts/"+accountID,
		map[string]any{"api_key": wrongKey}, bearer(w.adminA), hA), http.StatusOK, "")
	check(nativeID, nil, "auth")
	// 3. 跨租户：租户 A 的管理员看不到租户 B 的连接（404）；成员没有权限（403）。
	expect(t, list(otherTenantID, w.adminA, hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, list(nativeID, w.memberA, hA), http.StatusForbidden, "PERMISSION_DENIED")
	// 结果不写入模型目录。
	r = c.do(http.MethodGet, "/model-gateway/providers/"+nativeID+"/models", nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	if items, _ := r.body["items"].([]any); len(items) != 0 {
		t.Fatalf("discovery wrote the catalog: %s", r.raw())
	}

	// 4. 审计：每次完成的读取一条成功的 listModelGatewayProviderUpstreamModels（只有数量、是否截断与分类），没有凭据、模型 ID 与
	// 上游信息。
	auditTx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = auditTx.Rollback() }()
	if _, err := auditTx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	rows, err := auditTx.QueryContext(ctx, `SELECT resource_id, params_digest::text, actor_role FROM audit_logs
		WHERE action = 'listModelGatewayProviderUpstreamModels' AND tenant_id = $1 AND result = 'success' ORDER BY created_at`, w.tenantA)
	if err != nil {
		t.Fatal(err)
	}
	var audits []string
	for rows.Next() {
		var res, params, role string
		if err := rows.Scan(&res, &params, &role); err != nil {
			t.Fatal(err)
		}
		if role != "tenant_admin" || (res != nativeID && res != cpaID) {
			t.Fatalf("audit %s %s %s", res, params, role)
		}
		audits = append(audits, params)
	}
	_ = rows.Close()
	if len(audits) != 3 || !strings.Contains(audits[0], `"models": 2`) || !strings.Contains(audits[2], `"error_class": "auth"`) {
		t.Fatalf("audits %v", audits)
	}
	if strings.Contains(strings.Join(audits, "\n"), "claude-sonnet-5") {
		t.Fatalf("model IDs in the audit: %v", audits)
	}
	all := strings.Join(audits, "\n") + strings.Join(bodies, "\n") + logs.String()
	for _, s := range []string{nativeKey, wrongKey, cpaKey, "SECRET_", upstream.URL, cpa.URL} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked into the responses, audit or Gateway logs:\n%s", s, all)
		}
	}
	for _, s := range []string{nativeKey, wrongKey, cpaKey} {
		if n := auditParamsContaining(t, s); n != 0 {
			t.Fatalf("%q in %d audit entries", s, n)
		}
	}

	// 5. Gateway 停止后：UNAVAILABLE。
	stop()
	stopped = true
	expect(t, list(nativeID, w.adminA, hA), http.StatusServiceUnavailable, "UNAVAILABLE")
}
