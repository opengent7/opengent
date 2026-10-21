//go:build integration

// 模型网关的路由与 `/m/` 接线（M6 L 阶段 1 第 5 步，plan-model-gateway-plugins.md §4.1）：实例以实例证书经代换监听访问
// `/m/{protocol}/…`，请求体中的 model 解析到租户已发布的路由组版本，路由选择账户，Gateway 在内存中解密账户的上游 Key 并调用
// 假上游（httptest）。覆盖同协议与跨协议调用成功并写入 Token、首字节之前切换账户、项目不在允许范围 404、跨租户不可见、
// 开关关闭 404，以及正文与 Key 不进入日志、账本与错误。
package test

import (
	"context"
	"encoding/json"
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
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

func TestModelGatewayRouting(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	began := time.Now().UTC()
	const (
		keyA = "sk-ant-ROUTE-SECRET-AAAA"
		keyB = "sk-ant-ROUTE-SECRET-BBBB"
	)
	fixture, err := os.ReadFile("../internal/modelgateway/testdata/anthropic_messages.sse")
	if err != nil {
		t.Fatal(err)
	}
	type seen struct{ key, path, model string }
	upSeen := make(chan seen, 32)
	var failA atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(raw, &b)
		key := r.Header.Get("X-Api-Key")
		upSeen <- seen{key, r.URL.Path, b.Model}
		if key == keyA && failA.Load() {
			rw.Header().Set("Retry-After", "60")
			rw.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(rw, `{"type":"error","error":{"type":"rate_limit_error","message":"SECRET_UPSTREAM_ERROR"}}`)
			return
		}
		rw.Header().Set("Content-Type", "text/event-stream")
		_, _ = rw.Write(fixture)
	}))
	defer upstream.Close()

	// 租户管理员经管理接口配置：自有供应商（只允许 p1）、两个 API Key 账户、目录条目与路由组（只允许 p1），发布版本 1。
	r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "anthropic-route", "upstream_provider": "anthropic",
		"upstream_base_url": "https://upstream.example.com", "allowed_project_ids": []string{w.p1},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	providerID := r.str("id")
	var accounts []string
	for i, k := range []string{keyA, keyB} {
		r = c.do(http.MethodPost, "/model-gateway/providers/"+providerID+"/accounts",
			map[string]any{"account_label": []string{"a", "b"}[i], "auth_kind": "api_key", "api_key": k}, bearer(w.adminA), h)
		expect(t, r, http.StatusCreated, "")
		accounts = append(accounts, r.str("id"))
	}
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+providerID+"/models", map[string]any{
		"backend_model": "claude-backend-5", "model_slug": "claude-slug", "protocols": []string{"anthropic"},
	}, bearer(w.adminA), h), http.StatusCreated, "")
	r = c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "claude", "model_slug": "claude-slug", "allowed_project_ids": []string{w.p1},
		"members": []any{map[string]any{"provider_id": providerID, "backend_model": "claude-backend-5", "protocol": "anthropic"}},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	groupID := r.str("id")
	r = c.do(http.MethodPost, "/model-route-groups/"+groupID+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	revisionID := r.body["revision"].(map[string]any)["id"].(string)
	// 管理接口拒绝回环地址；测试把连接地址指向本机的假上游。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET upstream_base_url = $2 WHERE tenant_id = $1 AND id = $3`,
			w.tenantA, upstream.URL, providerID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	newInstance := func(tenantID, project, owner string) (string, *runtimeagent.Identity) {
		t.Helper()
		id := ids.New(ids.Instance)
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
				ID: id, TenantID: tenantID, ProjectID: project, OwnerID: owner, Name: "mg-" + id[len(id)-6:], InstanceClass: "standard-2c4g",
				CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
			}); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running' WHERE id = $1`, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		install := service.InstallInfo{EnrollAddr: lp.enrollAddr, ServerName: "localhost", CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate())}
		env, err := service.NewInstanceTunnelService(db, clock.Real{}, install, discard).BootstrapEnv(ctx, sqlc.AgentInstance{ID: id, TenantID: tenantID}, false)
		if err != nil {
			t.Fatal(err)
		}
		identity, err := runtimeagent.LoadOrEnrollIdentity(ctx, runtimeagent.IdentityConfig{
			InstanceID: id, EnrollAddr: lp.enrollAddr, ServerName: "localhost", CAFingerprint: install.CAFingerprint,
			Token: env[service.EnvTunnelToken], Dir: filepath.Join(t.TempDir(), "identity"), Version: "test", Logger: discard,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id, identity
	}
	memberID := mustUserID(t, c, w.memberA)
	inst, identity := newInstance(w.tenantA, w.p1, memberID)
	instP2, identityP2 := newInstance(w.tenantA, w.p2, memberID)
	_, identityB := newInstance(w.tenantB, w.pB, mustUserID(t, c, w.memberB))

	logs := &syncBuffer{}
	serve := func(enabled bool) string {
		t.Helper()
		lis, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := lis.Addr().String()
		_ = lis.Close()
		gcfg := &config.Gateway{
			Tunnel:       config.Tunnel{CredentialListenAddr: addr, ServerName: "localhost", NodeCertTTL: time.Hour},
			Secrets:      config.Secrets{MasterKey: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="},
			ModelGateway: config.ModelGateway{Enabled: enabled, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute, MaxAttempts: 3, AffinityTTL: time.Hour},
		}
		logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		stop, _, err := app.ServeCredentials(gcfg, db, lp.built.CA, clock.Real{}, logger)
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
		return addr
	}
	addr := serve(true)
	const anthropicBody = `{"model":"claude-slug","stream":true,"max_tokens":64,"system":"SECRET_SYSTEM",` +
		`"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`
	const chatBody = `{"model":"claude-slug","stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`
	call := func(id *runtimeagent.Identity, at, path, body string) (int, string) {
		t.Helper()
		client, err := id.CredentialClient("localhost", "")
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest(http.MethodPost, "https://"+at+path, strings.NewReader(body))
		req.Header.Set("X-Api-Key", "og-ph-placeholder")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, string(raw)
	}
	var replies []string
	expectCall := func(id *runtimeagent.Identity, path, body string, status int, contains string) {
		t.Helper()
		s, raw := call(id, addr, path, body)
		if s != status || !strings.Contains(raw, contains) {
			t.Fatalf("%s: status %d, want %d (%q): %s", path, s, status, contains, raw)
		}
		replies = append(replies, raw)
	}
	nextSeen := func() seen {
		t.Helper()
		select {
		case s := <-upSeen:
			return s
		case <-time.After(5 * time.Second):
			t.Fatal("the upstream was not called")
		}
		return seen{}
	}

	// 1. 同协议：上游收到第一个账户的 Key 与后端模型名（不收到占位凭据）。
	expectCall(identity, "/m/anthropic/v1/messages", anthropicBody, http.StatusOK, "message_stop")
	if s := nextSeen(); s.key != keyA || s.path != "/v1/messages" || s.model != "claude-backend-5" {
		t.Fatalf("upstream saw %+v", s)
	}
	// 2. 跨协议：OpenAI Chat 客户端，Anthropic 上游。
	expectCall(identity, "/m/chat/v1/chat/completions", chatBody, http.StatusOK, "[DONE]")
	if s := nextSeen(); s.key != keyA || s.path != "/v1/messages" {
		t.Fatalf("translated upstream call %+v", s)
	}
	// 3. 首字节之前切换：账户 A 429，换到账户 B；A 冷却，下一个请求直接用 B。
	failA.Store(true)
	expectCall(identity, "/m/anthropic/v1/messages", anthropicBody, http.StatusOK, "message_stop")
	if a, b := nextSeen(), nextSeen(); a.key != keyA || b.key != keyB {
		t.Fatalf("failover tried %s then %s", a.key, b.key)
	}
	expectCall(identity, "/m/anthropic/v1/messages", anthropicBody, http.StatusOK, "message_stop")
	if s := nextSeen(); s.key != keyB {
		t.Fatalf("the resting account was tried first: %+v", s)
	}
	failA.Store(false)
	// 4. 项目不在路由组允许范围：404（与不存在的模型相同）。
	expectCall(identityP2, "/m/anthropic/v1/messages", anthropicBody, http.StatusNotFound, "NOT_FOUND")
	expectCall(identity, "/m/anthropic/v1/messages", strings.Replace(anthropicBody, "claude-slug", "nope", 1), http.StatusNotFound, "NOT_FOUND")
	// 5. 跨租户：租户 B 的实例看不到租户 A 的路由组。
	expectCall(identityB, "/m/anthropic/v1/messages", anthropicBody, http.StatusNotFound, "NOT_FOUND")
	select {
	case s := <-upSeen:
		t.Fatalf("a refused request reached the upstream: %+v", s)
	default:
	}
	// 6. 开关关闭：`/m/` 与未知路径一样 404，不鉴权、不记账。
	off := serve(false)
	if s, raw := call(identity, off, "/m/anthropic/v1/messages", anthropicBody); s != http.StatusNotFound || raw != "404 page not found\n" {
		t.Fatalf("disabled model gateway: %d %q", s, raw)
	}

	// 账本：每个请求一条终态事件，带路由组、版本、最终尝试的连接与账户、模型与 Token；拒绝的请求没有连接与 Token。
	ledger := func(instanceID string) []string {
		t.Helper()
		var out []string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT concat_ws('|', status, error_class, status_code, coalesce(provider_id, '-'),
				coalesce(account_id, '-'), coalesce(route_group_id, '-'), coalesce(revision_id, '-'), coalesce(requested_model, '-'),
				coalesce(served_model, '-'), coalesce(backend_request_id, '-'), usage_status, coalesce(input_tokens::text, '-'),
				coalesce(output_tokens::text, '-'), coalesce(cache_read_tokens::text, '-'), coalesce(cache_write_tokens::text, '-'),
				protocol_path) FROM llm_usage_events WHERE tenant_id = $1 AND instance_id = $2 ORDER BY occurred_at, event_id`, w.tenantA, instanceID)
			if err != nil {
				return err
			}
			out, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	route := groupID + "|" + revisionID + "|claude-slug"
	served := "|claude-sonnet-4-5-20250929|msg_01FAKEFIXTURE|complete|1203|87|4096|512|model_gateway"
	want := []string{
		"succeeded|none|200|" + providerID + "|" + accounts[0] + "|" + route + served,
		"succeeded|none|200|" + providerID + "|" + accounts[0] + "|" + route + served,
		"succeeded|none|200|" + providerID + "|" + accounts[1] + "|" + route + served,
		"succeeded|none|200|" + providerID + "|" + accounts[1] + "|" + route + served,
		"denied|denied|404|-|-|-|-|nope|-|-|unknown|-|-|-|-|model_gateway",
	}
	eventually(t, "model gateway events", func() bool { return len(ledger(inst)) == len(want) })
	if got := ledger(inst); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("ledger:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	eventually(t, "denied event of another project", func() bool { return len(ledger(instP2)) == 1 })
	if got := ledger(instP2)[0]; got != "denied|denied|404|-|-|-|-|claude-slug|-|-|unknown|-|-|-|-|model_gateway" {
		t.Fatalf("project-scoped denial: %s", got)
	}

	// 小时汇总带 Token 合计与报告了用量的请求数。
	svc := service.NewLLMUsageService(db, discard)
	for _, hour := range []time.Time{began.Truncate(time.Hour), time.Now().UTC().Truncate(time.Hour)} {
		if _, err := svc.RollupPeriod(ctx, w.tenantA, hour); err != nil {
			t.Fatal(err)
		}
	}
	var hourly string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT concat_ws('|', sum(request_count), sum(usage_reported_count), sum(input_tokens),
			sum(output_tokens), sum(cache_read_tokens), sum(cache_write_tokens)) FROM llm_usage_hourly
			WHERE tenant_id = $1 AND instance_id = $2 AND provider_id = $3 AND model = 'claude-slug'`, w.tenantA, inst, providerID).Scan(&hourly)
	}); err != nil {
		t.Fatal(err)
	}
	if hourly != "4|4|4812|348|16384|2048" {
		t.Fatalf("hourly tokens %s", hourly)
	}

	// 正文与 Key 不进入日志、账本与错误；答复内容只到达客户端。
	var dump string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT coalesce(string_agg(e::text, E'\n'), '') FROM llm_usage_events e WHERE tenant_id = ANY($1)`,
			[]string{w.tenantA, w.tenantB}).Scan(&dump)
	}); err != nil {
		t.Fatal(err)
	}
	errorsOnly := ""
	for _, raw := range replies {
		if !strings.Contains(raw, "message_stop") && !strings.Contains(raw, "[DONE]") {
			errorsOnly += raw
		}
	}
	for _, leak := range []string{"SECRET_", keyA, keyB, "og-ph-"} {
		if strings.Contains(logs.String(), leak) || strings.Contains(dump, leak) || strings.Contains(errorsOnly, leak) {
			t.Fatalf("%q leaked:\nlogs %s\nledger %s\nerrors %s", leak, logs.String(), dump, errorsOnly)
		}
	}
	if !strings.Contains(replies[0], "SECRET_ANSWER_TEXT") {
		t.Fatal("the reply must reach the instance")
	}
}
