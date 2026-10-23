//go:build integration

// 模型网关的外部 connector（M6 L 阶段 2 第 1 步，plan-model-gateway-plugins.md §6.4）：租户管理员登记 CLIProxyAPI 外部连接
// （推理与管理两套凭据）与自有供应商，把两者放进同一个路由组。实例经 `/m/` 调用时，CLIProxyAPI 成员以连接的推理 Key 调用
// 假 CLIProxyAPI（cliproxyapitest），自有成员失败时在首字节之前切换到它，反之亦然；尝试与账本记录外部连接（没有账户）。
// 管理凭据从不用于推理，正文与 Key 不进入日志、账本与错误。连接改为由后端执行协议转换（conversion=backend）后，Chat 客户端
// 的请求以 Chat 原样发给 CLIProxyAPI（不经 translate），账本按 Chat 回复的用量记账。
package test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi/cliproxyapitest"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

func TestModelGatewayExternalConnector(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	const (
		nativeKey     = "sk-ant-EXT-SECRET-NATIVE"
		inferenceKey  = "sk-cpa-EXT-SECRET-INFERENCE"
		managementKey = "cpa-mgmt-EXT-SECRET-MANAGEMENT"
		cpaModel      = "cpa-claude"
	)
	fixture, err := os.ReadFile("../internal/modelgateway/testdata/anthropic_messages.sse")
	if err != nil {
		t.Fatal(err)
	}
	var nativeCalls atomic.Int32
	var failNative atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		nativeCalls.Add(1)
		if r.Header.Get("X-Api-Key") != nativeKey {
			t.Errorf("native upstream credential %q", r.Header.Get("X-Api-Key"))
		}
		if failNative.Load() {
			rw.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(rw, `{"type":"error","error":{"type":"overloaded_error","message":"SECRET_UPSTREAM_ERROR"}}`)
			return
		}
		rw.Header().Set("Content-Type", "text/event-stream")
		_, _ = rw.Write(fixture)
	}))
	defer upstream.Close()
	cpa := cliproxyapitest.New(t, cliproxyapitest.Options{InferenceKeys: []string{inferenceKey}, ManagementKey: managementKey, Models: []string{cpaModel}})

	// 租户管理员：自有供应商 + 账户 + 目录；CLIProxyAPI 外部连接（推理 + 管理凭据）+ 目录；路由组 [CLIProxyAPI, 自有]。
	r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "native-ext", "upstream_provider": "anthropic", "upstream_base_url": "https://upstream.example.com",
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	nativeID := r.str("id")
	r = c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/accounts",
		map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": nativeKey}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	nativeAccount := r.str("id")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/models", map[string]any{
		"backend_model": "claude-backend-5", "model_slug": "ext-slug", "protocols": []string{"anthropic"},
	}, bearer(w.adminA), h), http.StatusCreated, "")
	// 外部 connector 默认不对租户启用（插件目录），先由租户管理员启用。
	enableGatewayPlugin(t, c, w.adminA, h, "cliproxyapi")
	r = c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "cliproxyapi", "name": "cpa", "backend_version": "v8.0.36", "inference_base_url": "https://cpa.example.com",
		"inference_api_key": inferenceKey, "management_base_url": "https://cpa.example.com", "management_api_key": managementKey,
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	cpaID := r.str("id")
	if r.str("conversion") != "opengent" {
		t.Fatalf("default conversion %v", r.body)
	}
	// 自有内核只能由 OpenGent 转换。
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+nativeID, map[string]any{"conversion": "backend"}, bearer(w.adminA), h),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+cpaID+"/models", map[string]any{
		"backend_model": cpaModel, "model_slug": "ext-slug", "protocols": []string{"anthropic", "chat"},
	}, bearer(w.adminA), h), http.StatusCreated, "")
	r = c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "mixed", "model_slug": "ext-slug", "members": []any{
			map[string]any{"provider_id": cpaID, "backend_model": cpaModel, "protocol": "anthropic"},
			map[string]any{"provider_id": nativeID, "backend_model": "claude-backend-5", "protocol": "anthropic"},
		},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	groupID := r.str("id")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+groupID+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h), http.StatusOK, "")
	// 管理接口拒绝回环地址；测试把连接地址指向本机的假服务（管理地址也指向假 CLIProxyAPI，用来断言它从不被调用）。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET upstream_base_url = $2 WHERE tenant_id = $1 AND id = $3`,
			w.tenantA, upstream.URL, nativeID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET inference_base_url = $2, management_base_url = $2 WHERE tenant_id = $1 AND id = $3`,
			w.tenantA, cpa.URL, cpaID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 实例与 Gateway（代换监听 + 模型网关）。
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	inst := ids.New(ids.Instance)
	memberID := mustUserID(t, c, w.memberA)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: inst, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberID, Name: "mg-ext", InstanceClass: "standard-2c4g",
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running' WHERE id = $1`, inst)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	install := service.InstallInfo{EnrollAddr: lp.enrollAddr, ServerName: "localhost", CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate())}
	env, err := service.NewInstanceTunnelService(db, clock.Real{}, install, discard).BootstrapEnv(ctx, sqlc.AgentInstance{ID: inst, TenantID: w.tenantA}, false)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := runtimeagent.LoadOrEnrollIdentity(ctx, runtimeagent.IdentityConfig{
		InstanceID: inst, EnrollAddr: lp.enrollAddr, ServerName: "localhost", CAFingerprint: install.CAFingerprint,
		Token: env[service.EnvTunnelToken], Dir: filepath.Join(t.TempDir(), "identity"), Version: "test", Logger: discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := lis.Addr().String()
	_ = lis.Close()
	logs := &syncBuffer{}
	stop, _, err := app.ServeCredentials(&config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: addr, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="},
		ModelGateway: config.ModelGateway{
			Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute, MaxAttempts: 3, AffinityTTL: time.Hour,
		},
	}, db, lp.built.CA, clock.Real{}, slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	eventually(t, "credential proxy listening", func() bool {
		conn, err := net.Dial("tcp", addr)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	})
	client, err := identity.CredentialClient("localhost", "")
	if err != nil {
		t.Fatal(err)
	}
	var replies []string
	call := func(path, body, contains string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, "https://"+addr+path, strings.NewReader(body))
		req.Header.Set("X-Api-Key", "og-ph-placeholder")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), contains) {
			t.Fatalf("%s: %d %s", path, resp.StatusCode, raw)
		}
		replies = append(replies, string(raw))
	}
	const anthropicBody = `{"model":"ext-slug","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`

	// 1. CLIProxyAPI 在前：以连接的推理 Key（Bearer）调用，带请求与尝试的关联头。
	call("/m/anthropic/v1/messages", anthropicBody, "message_stop")
	// 2. Chat 客户端：成员协议为 Anthropic，经 translate 转换后仍由 CLIProxyAPI 回答。
	call("/m/chat/v1/chat/completions", `{"model":"ext-slug","stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`, "[DONE]")
	// 3. CLIProxyAPI 没有可用账户（500）：首字节之前切换到自有成员。
	cpa.Fail(cpaModel, cliproxyapitest.NoAuthAvailable())
	call("/m/anthropic/v1/messages", anthropicBody, "message_stop")
	if nativeCalls.Load() != 1 {
		t.Fatalf("native calls %d", nativeCalls.Load())
	}
	cpa.Recover()
	// 4. CLIProxyAPI 冷却中先试自有成员；自有成员 503 时切换回 CLIProxyAPI。
	failNative.Store(true)
	call("/m/anthropic/v1/messages", anthropicBody, "message_stop")

	reqs := cpa.Requests()
	if len(reqs) != 4 {
		t.Fatalf("CLIProxyAPI requests %d: %+v", len(reqs), reqs)
	}
	for _, r := range reqs {
		if r.Authorization != "Bearer "+inferenceKey || r.XAPIKey != "" || r.Model != cpaModel || r.Path != "/v1/messages" ||
			!strings.HasPrefix(r.RequestID, "lrq_") || !strings.HasPrefix(r.AttemptID, "lat_") || strings.Contains(r.Path, "management") {
			t.Fatalf("CLIProxyAPI saw %+v", r)
		}
	}

	// 账本与尝试：外部连接的尝试没有账户（账本 account_id 为空），Token 来自 CLIProxyAPI 的回复。
	var ledger, attempts []string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT concat_ws('|', status, error_class, coalesce(provider_id, '-'), coalesce(account_id, '-'),
			coalesce(served_model, '-'), usage_status, coalesce(input_tokens::text, '-'), coalesce(output_tokens::text, '-'))
			FROM llm_usage_events WHERE tenant_id = $1 AND instance_id = $2 ORDER BY occurred_at, event_id`, w.tenantA, inst)
		if err != nil {
			return err
		}
		if ledger, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT concat_ws('|', attempt_no, provider_id, account_id, status, error_class, coalesce(status_code::text, '-'))
			FROM llm_attempts WHERE tenant_id = $1 AND instance_id = $2 ORDER BY started_at, attempt_no`, w.tenantA, inst)
		if err != nil {
			return err
		}
		attempts, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wantLedger := []string{
		"succeeded|none|" + cpaID + "|-|" + cpaModel + "|complete|31|9",
		"succeeded|none|" + cpaID + "|-|" + cpaModel + "|complete|31|9",
		"succeeded|none|" + nativeID + "|" + nativeAccount + "|claude-sonnet-4-5-20250929|complete|1203|87",
		"succeeded|none|" + cpaID + "|-|" + cpaModel + "|complete|31|9",
	}
	wantAttempts := []string{
		"1|" + cpaID + "||succeeded|none|200",
		"1|" + cpaID + "||succeeded|none|200",
		"1|" + cpaID + "||failed|upstream_http|500",
		"2|" + nativeID + "|" + nativeAccount + "|succeeded|none|200",
		"1|" + nativeID + "|" + nativeAccount + "|failed|upstream_http|503",
		"2|" + cpaID + "||succeeded|none|200",
	}
	if strings.Join(ledger, "\n") != strings.Join(wantLedger, "\n") || strings.Join(attempts, "\n") != strings.Join(wantAttempts, "\n") {
		t.Fatalf("ledger:\n%s\nwant:\n%s\nattempts:\n%s\nwant:\n%s", strings.Join(ledger, "\n"), strings.Join(wantLedger, "\n"),
			strings.Join(attempts, "\n"), strings.Join(wantAttempts, "\n"))
	}

	// 5. 连接改为由后端转换：Chat 客户端的请求以 Chat 原样发给 CLIProxyAPI（不强制流式），账本按 Chat 回复的用量记账
	// （自有成员仍返回 503，无论冷却顺序如何都由 CLIProxyAPI 回答）。
	// 修改时整体校验，回环地址会被拒绝：先恢复公开地址，修改后再指回假服务。
	setCPAURL := func(u string) {
		t.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET inference_base_url = $2, management_base_url = $2 WHERE tenant_id = $1 AND id = $3`,
				w.tenantA, u, cpaID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	setCPAURL("https://cpa.example.com")
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+cpaID, map[string]any{"conversion": "backend"}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("conversion") != "backend" {
		t.Fatalf("conversion %v", r.body)
	}
	setCPAURL(cpa.URL)
	call("/m/chat/v1/chat/completions", `{"model":"ext-slug","messages":[{"role":"user","content":"SECRET_PROMPT"}]}`, `"chat.completion"`)
	reqs = cpa.Requests()
	if last := reqs[len(reqs)-1]; len(reqs) != 5 || last.Path != "/v1/chat/completions" || last.Stream || last.Model != cpaModel ||
		last.Authorization != "Bearer "+inferenceKey || !strings.Contains(string(last.Body), `"messages"`) {
		t.Fatalf("CLIProxyAPI saw %d requests, last %+v", len(reqs), last)
	}
	var lastEvent string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT concat_ws('|', status, coalesce(provider_id, '-'), coalesce(served_model, '-'), usage_status,
			coalesce(input_tokens::text, '-'), coalesce(output_tokens::text, '-'))
			FROM llm_usage_events WHERE tenant_id = $1 AND instance_id = $2 ORDER BY occurred_at DESC, event_id DESC LIMIT 1`,
			w.tenantA, inst).Scan(&lastEvent)
	}); err != nil {
		t.Fatal(err)
	}
	if want := "succeeded|" + cpaID + "|" + cpaModel + "|complete|11|3"; lastEvent != want {
		t.Fatalf("backend conversion event %q, want %q", lastEvent, want)
	}

	// 正文、推理与管理 Key 不进入日志与账本；答复只到达实例。
	var dump string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT coalesce(string_agg(e::text, E'\n'), '') || coalesce((SELECT string_agg(a::text, E'\n')
			FROM llm_attempts a WHERE a.tenant_id = $1), '') FROM llm_usage_events e WHERE tenant_id = $1`, w.tenantA).Scan(&dump)
	}); err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"SECRET_", nativeKey, inferenceKey, managementKey, "og-ph-"} {
		if strings.Contains(logs.String(), leak) || strings.Contains(dump, leak) {
			t.Fatalf("%q leaked:\nlogs %s\nledger %s", leak, logs.String(), dump)
		}
	}
	if !strings.Contains(replies[0], "SECRET_ANSWER_TEXT") {
		t.Fatal("the reply must reach the instance")
	}
}
