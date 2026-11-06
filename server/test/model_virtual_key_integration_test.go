//go:build integration

// 模型网关虚拟 Key（P1，plan-model-gateway-plugins.md §5.3、§10“虚拟 Key（P1）”）：签发 / 列表 / 轮换 / 吊销接口与租户策略；
// 实例外推理入口的两段鉴权（平台作用域只按 ID 定位 → 租户作用域重读并恒定时间比较）；未知 ID、正确 ID + 错误 secret、
// 跨租户 ID / secret 拼接、伪造租户头、定位与校验之间的吊销竞态、数据库连接作用域复用、轮换后旧 Key 失效；成员停用、移出项目、
// 项目归档与过期后拒绝；账本 caller_kind = virtual_key；管理接口跨租户 404、成员看不到他人的 Key；审计与 Key 事件写入且不含
// 令牌与哈希。
package test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	vkMasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	vkPublicURL = "https://models.example.test"
)

// raceStore wraps the store: after the platform-scope locate transaction it runs hook (a concurrent revoke) and
// records every scope used, so the test can prove the verification is a separate tenant-scope transaction.
type raceStore struct {
	*store.Store
	mu     sync.Mutex
	scopes []store.Scope
	hook   func()
}

func (s *raceStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.mu.Lock()
	s.scopes = append(s.scopes, scope)
	hook := s.hook
	s.mu.Unlock()
	err := s.Store.WithScope(ctx, scope, fn)
	if scope.Platform && hook != nil {
		hook()
	}
	return err
}

func (s *raceStore) used() []store.Scope {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]store.Scope(nil), s.scopes...)
}

//nolint:gosec // 测试用的假密钥
func TestModelVirtualKeys(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = vkMasterKey
		cfg.ModelGateway.Enabled, cfg.ModelGateway.PublicURL = true, vkPublicURL
	})
	w := setupWorld(t, c)
	ctx := context.Background()
	h, hB := tenantHeader(w.slugA), tenantHeader(w.slugB)
	fixture, err := os.ReadFile("../internal/modelgateway/testdata/anthropic_messages.sse")
	if err != nil {
		t.Fatal(err)
	}
	type seenReq struct {
		header http.Header
		body   string
	}
	upstreamSeen := make(chan seenReq, 64)
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		upstreamSeen <- seenReq{header: r.Header.Clone(), body: string(raw)}
		rw.Header().Set("Content-Type", "text/event-stream")
		_, _ = rw.Write(fixture)
	}))
	defer upstream.Close()

	// 管理接口：策略默认关闭。
	keyBody := map[string]any{"project_id": w.p1, "name": "laptop"}
	r := c.do(http.MethodPost, "/me/model-keys", keyBody, bearer(w.memberA), h)
	expect(t, r, http.StatusForbidden, "PERMISSION_DENIED")
	if r.body["error"].(map[string]any)["details"].(map[string]any)["reason"] != "model_virtual_keys_disabled" {
		t.Fatalf("disabled reason: %v", r.body)
	}
	r = c.do(http.MethodGet, "/me/model-keys", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	pol := r.body["policy"].(map[string]any)
	if pol["enabled"] != false || pol["max_ttl_days"].(float64) != 90 || pol["default_ttl_days"].(float64) != 30 ||
		pol["gateway_available"] != true || pol["endpoints"].(map[string]any)["anthropic"] != vkPublicURL+"/m/anthropic" {
		t.Fatalf("policy: %v", pol)
	}
	setPolicy := func(token string, hdr string, enabled bool, maxTTL int) {
		t.Helper()
		expect(t, c.do(http.MethodPut, "/tenants/"+hdr+"/security-policy", map[string]any{
			"min_sandbox_level": "standard", "allow_member_capabilities": true,
			"allow_model_virtual_keys": enabled, "model_virtual_key_max_ttl_days": maxTTL,
		}, bearer(token)), http.StatusOK, "")
	}
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "allow_model_virtual_keys": true,
	}, bearer(w.memberA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "model_virtual_key_max_ttl_days": 400,
	}, bearer(w.adminA)), http.StatusBadRequest, "INVALID_ARGUMENT")
	setPolicy(w.adminA, w.slugA, true, 60)
	setPolicy(w.super, w.slugB, true, 90)

	// 签发：有效期上限、项目成员关系、跨租户、个人 API Token。
	expect(t, c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1, "ttl_days": 61}, bearer(w.memberA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p3}, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.pB}, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/me/model-keys", keyBody, bearer(w.memberA), hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1, "model_patterns": []string{"a["}}, bearer(w.memberA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1, "route_group_ids": []string{"mrg_nope"}}, bearer(w.memberA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	pat := c.do(http.MethodPost, "/me/api-tokens", map[string]any{"name": "pat", "scopes": []string{"read", "write"}, "expires_in_days": 1}, bearer(w.memberA))
	expect(t, pat, http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/me/model-keys", keyBody, bearer(pat.str("token")), h), http.StatusForbidden, "PERMISSION_DENIED")

	r = c.do(http.MethodPost, "/me/model-keys", keyBody, bearer(w.memberA), h)
	expect(t, r, http.StatusCreated, "")
	tokenA, keyA := r.str("token"), r.str("id")
	if _, ok := auth.ParseVirtualKeyToken(tokenA); !ok || !strings.HasPrefix(tokenA, "ogvk."+keyA+".") || r.str("status") != "active" ||
		r.body["endpoints"].(map[string]any)["chat"] != vkPublicURL+"/m/chat/v1" {
		t.Fatalf("created key: %v", r.body)
	}
	if exp, _ := time.Parse(time.RFC3339, r.str("expires_at")); time.Until(exp) < 29*24*time.Hour || time.Until(exp) > 30*24*time.Hour+time.Minute {
		t.Fatalf("default TTL must be 30 days: %v", r.str("expires_at"))
	}
	var storedHash string
	scan(t, store.Scope{TenantID: w.tenantA}, `SELECT secret_hash FROM model_virtual_keys WHERE id = $1`, []any{keyA}, &storedHash)
	if storedHash != auth.HashToken(tokenA) || strings.Contains(storedHash, strings.Split(tokenA, ".")[2]) {
		t.Fatal("only the token hash is stored")
	}

	// 服务账号：以自己的 Key 签发项目机器人 Key（D-066）。
	r = c.do(http.MethodPost, "/service-accounts", map[string]any{"name": "bot", "role": "project_member", "project_ids": []string{w.p1}, "scopes": []string{"read", "write"}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	saID := r.str("id")
	r = c.do(http.MethodPost, "/service-accounts/"+saID+"/keys", map[string]any{"name": "k", "expires_in_days": 1}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	saKey := r.str("token")
	r = c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1, "name": "robot", "model_patterns": []string{"claude-*"}}, bearer(saKey), h)
	expect(t, r, http.StatusCreated, "")
	tokenSA, keySA := r.str("token"), r.str("id")
	if r.str("user_id") != saID {
		t.Fatalf("robot key owner: %v", r.body)
	}

	// 租户 B 的 Key（跨租户拼接用）。
	r = c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.pB}, bearer(w.memberB), hB)
	expect(t, r, http.StatusCreated, "")
	tokenB, keyB := r.str("token"), r.str("id")

	// 列表：成员只看到自己的；管理员看到全租户；令牌与哈希不出现。
	r = c.do(http.MethodGet, "/me/model-keys", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	if items := r.body["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != keyA || items[0].(map[string]any)["token"] != nil {
		t.Fatalf("member list: %v", r.body)
	}
	r = c.do(http.MethodGet, "/model-gateway/virtual-keys", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if items := r.body["items"].([]any); len(items) != 2 {
		t.Fatalf("admin list: %v", r.body)
	}
	expect(t, c.do(http.MethodGet, "/model-gateway/virtual-keys", nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/model-gateway/virtual-keys", nil, bearer(w.memberA), hB), http.StatusNotFound, "NOT_FOUND")
	// 他人的 Key 与跨租户 Key：404。
	expect(t, c.do(http.MethodPost, "/me/model-keys/"+keySA+":revoke", nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/me/model-keys/"+keyB+":rotate", nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/model-gateway/virtual-keys/"+keyB+":revoke", nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/model-gateway/virtual-keys/"+keyA+":revoke", nil, bearer(w.super), hB), http.StatusNotFound, "NOT_FOUND")

	// 路由组：租户 A 的 claude-vk（只允许 p1）。
	r = c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "anthropic-vk", "upstream_provider": "anthropic",
		"upstream_base_url": "https://upstream.example.com",
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	providerID := r.str("id")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+providerID+"/accounts",
		map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": "sk-ant-VK-UPSTREAM-ACCOUNT"}, bearer(w.adminA), h), http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+providerID+"/models", map[string]any{
		"backend_model": "claude-backend", "model_slug": "claude-backend", "protocols": []string{"anthropic"},
	}, bearer(w.adminA), h), http.StatusCreated, "")
	r = c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "claude", "model_slug": "claude-vk", "allowed_project_ids": []string{w.p1},
		"members": []any{map[string]any{"provider_id": providerID, "backend_model": "claude-backend", "protocol": "anthropic"}},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	groupID := r.str("id")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+groupID+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h), http.StatusOK, "")
	execSQL(t, store.Scope{TenantID: w.tenantA}, `UPDATE model_gateway_providers SET upstream_base_url = $2 WHERE tenant_id = $1 AND id = $3`,
		w.tenantA, upstream.URL, providerID)

	// 可用模型（D-098）：Anthropic 路由组经协议转换也服务 Responses / Chat；只列项目可用的；非成员与跨租户 404。
	models := func(token, project string, hdr opt) response {
		return c.do(http.MethodGet, "/me/model-keys/models?project_id="+project, nil, bearer(token), hdr)
	}
	r = models(w.memberA, w.p1, h)
	expect(t, r, http.StatusOK, "")
	if items := r.body["items"].([]any); len(items) != 3 || items[0].(map[string]any)["protocol"] != "anthropic" || items[0].(map[string]any)["slug"] != "claude-vk" {
		t.Fatalf("p1 models: %v", r.body)
	}
	if r = models(w.memberA, w.p2, h); r.status != http.StatusOK || len(r.body["items"].([]any)) != 0 {
		t.Fatalf("p2 models: %d %v", r.status, r.body)
	}
	expect(t, models(w.memberA, w.p3, h), http.StatusNotFound, "NOT_FOUND")
	expect(t, models(w.memberA, w.pB, h), http.StatusNotFound, "NOT_FOUND")
	expect(t, models(w.memberA, w.p1, hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/me/model-keys/models", nil, bearer(w.memberA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 实例外推理入口。
	ca, _, _, err := pki.GenerateCA("Test CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	var logs syncBuffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	gcfg := &config.Gateway{
		Tunnel:  config.Tunnel{ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: vkMasterKey},
		ModelGateway: config.ModelGateway{
			Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute, MaxAttempts: 3, AffinityTTL: time.Hour,
			PublicURL: vkPublicURL,
		},
	}
	proxy, err := app.NewCredentialProxy(gcfg, db, ca, clock.Real{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	entryHandler, err := app.NewModelKeyEntry(gcfg.ModelGateway, proxy, db, clock.Real{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	entry := httptest.NewServer(entryHandler)
	defer entry.Close()
	const body = `{"model":"claude-vk","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`
	call := func(token string, hdr ...[2]string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, entry.URL+"/m/anthropic/v1/messages", strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		for _, kv := range hdr {
			req.Header.Set(kv[0], kv[1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, string(raw)
	}
	drain := func() int {
		n := 0
		for {
			select {
			case <-upstreamSeen:
				n++
			case <-time.After(200 * time.Millisecond):
				return n
			}
		}
	}
	denialBody := ""
	mustDeny := func(name, token string, hdr ...[2]string) {
		t.Helper()
		code, b := call(token, hdr...)
		if code != http.StatusUnauthorized {
			t.Fatalf("%s: %d %s", name, code, b)
		}
		if denialBody == "" {
			denialBody = b
		} else if b != denialBody {
			t.Fatalf("%s: denials must be uniform: %q vs %q", name, b, denialBody)
		}
		if n := drain(); n != 0 {
			t.Fatalf("%s: denied request reached the upstream", name)
		}
	}

	// 成功：Bearer 与 x-api-key；伪造的租户头不改变归属；调用方凭据与 OpenGent 头不到达上游。
	code, b := call(tokenA, [2]string{"X-OpenGent-Tenant", w.tenantB}, [2]string{"X-OpenGent-Authorization", "Bearer " + w.memberB})
	if code != http.StatusOK || !strings.Contains(b, "message_stop") {
		t.Fatalf("virtual key call: %d %s", code, b)
	}
	seen := <-upstreamSeen
	if seen.header.Get("X-Api-Key") != "sk-ant-VK-UPSTREAM-ACCOUNT" || seen.header.Get("Authorization") != "" ||
		seen.header.Get("X-OpenGent-Tenant") != "" || seen.header.Get("X-OpenGent-Authorization") != "" || strings.Contains(seen.body, "ogvk") {
		t.Fatalf("upstream request headers: %v", seen.header)
	}
	req, _ := http.NewRequest(http.MethodPost, entry.URL+"/m/anthropic/v1/messages", strings.NewReader(body))
	req.Header.Set("X-Api-Key", tokenA)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("x-api-key call: %v %v", resp, err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	_ = drain()
	type ledgerRow struct{ tenant, user, project, instance, kind, key, status string }
	ledger := func(tenantID, keyID string) []ledgerRow {
		t.Helper()
		var out []ledgerRow
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT tenant_id, user_id, project_id, instance_id, caller_kind, coalesce(virtual_key_id, ''), status
				FROM llm_usage_events WHERE tenant_id = $1 AND virtual_key_id = $2 ORDER BY occurred_at`, tenantID, keyID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var r ledgerRow
				if err := rows.Scan(&r.tenant, &r.user, &r.project, &r.instance, &r.kind, &r.key, &r.status); err != nil {
					return err
				}
				out = append(out, r)
			}
			return rows.Err()
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	memberAID := mustUserID(t, c, w.memberA)
	rows := ledger(w.tenantA, keyA)
	if len(rows) != 2 || rows[0] != (ledgerRow{w.tenantA, memberAID, w.p1, "", "virtual_key", keyA, "succeeded"}) {
		t.Fatalf("ledger: %+v", rows)
	}
	var attempts int
	scan(t, store.Scope{TenantID: w.tenantA}, `SELECT count(*) FROM llm_attempts WHERE tenant_id = $1 AND virtual_key_id = $2 AND caller_kind = 'virtual_key'`,
		[]any{w.tenantA, keyA}, &attempts)
	if attempts != 2 {
		t.Fatalf("attempts recorded for the key: %d", attempts)
	}
	eventually(t, "last_used_at", func() bool {
		var used bool
		scan(t, store.Scope{TenantID: w.tenantA}, `SELECT last_used_at IS NOT NULL FROM model_virtual_keys WHERE id = $1`, []any{keyA}, &used)
		return used
	})
	// 服务账号的 Key：模型名模式 claude-* 允许 claude-vk。
	if code, _ := call(tokenSA); code != http.StatusOK {
		t.Fatalf("robot key call: %d", code)
	}
	_ = drain()

	// 只开放推理端点：合法的 Key 也不能经入口访问 Batches、Files、Fine-tuning 与已存的 Responses。
	for _, d := range []struct{ method, path string }{
		{http.MethodGet, "/m/anthropic/v1/messages/batches"},
		{http.MethodPost, "/m/anthropic/v1/messages/batches"},
		{http.MethodGet, "/m/anthropic/v1/messages/batches/msgbatch_1/results"},
		{http.MethodGet, "/m/chat/v1/files"},
		{http.MethodDelete, "/m/chat/v1/files/file_1"},
		{http.MethodPost, "/m/chat/v1/fine_tuning/jobs"},
		{http.MethodGet, "/m/responses/v1/responses/resp_1"},
		{http.MethodGet, "/m/anthropic/v1/messages"},
	} {
		req, _ := http.NewRequest(d.method, entry.URL+d.path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tokenA)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s %s: %d", d.method, d.path, resp.StatusCode)
		}
	}
	if n := drain(); n != 0 {
		t.Fatalf("non-inference endpoints reached the upstream %d times", n)
	}

	// 未知 ID、错误 secret、跨租户拼接、格式错误：一律同一个 401。
	secretA, secretB := strings.Split(tokenA, ".")[2], strings.Split(tokenB, ".")[2]
	unknown, _, _, _ := auth.NewVirtualKeyToken(ids.New(ids.ModelVirtualKey))
	wrong, _, _, _ := auth.NewVirtualKeyToken(keyA)
	mustDeny("unknown id", unknown)
	mustDeny("right id, wrong secret", wrong)
	mustDeny("A's id with B's secret", "ogvk."+keyA+"."+secretB)
	mustDeny("B's id with A's secret", "ogvk."+keyB+"."+secretA)
	mustDeny("malformed", "ogvk."+keyA)
	mustDeny("no key", "", [2]string{"X-OpenGent-Tenant", w.tenantA})
	mustDeny("api token is not a model key", pat.str("token"))
	// B's key is valid in B but tenant B has no claude-vk: the model is unknown (404), never A's route
	if code, _ := call(tokenB, [2]string{"X-OpenGent-Tenant", w.tenantA}); code != http.StatusNotFound || drain() != 0 {
		t.Fatalf("tenant B key with a forged tenant A header must not reach tenant A's route group: %d", code)
	}
	if rows := ledger(w.tenantB, keyB); len(rows) != 1 || rows[0].tenant != w.tenantB || rows[0].status != "denied" {
		t.Fatalf("tenant B key is attributed to tenant B: %+v", rows)
	}
	if rows := ledger(w.tenantA, keyB); len(rows) != 0 {
		t.Fatalf("tenant B key must not appear in tenant A's ledger: %+v", rows)
	}

	// 定位与校验之间吊销：第二段的重读拒绝；定位只用一次平台作用域，校验与之后的查询都在租户作用域。
	rs := &raceStore{Store: db}
	keys := service.NewModelVirtualKeyAuthService(rs, clock.Real{}, logger)
	if _, err := keys.AuthenticateVirtualKey(ctx, tokenA); err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	scopes := rs.used()
	if len(scopes) != 2 || !scopes[0].Platform || !scopes[0].ReadOnly || scopes[0].TenantID != "" || scopes[1].Platform || scopes[1].TenantID != w.tenantA {
		t.Fatalf("scopes: %+v", scopes)
	}
	r = c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1, "name": "race"}, bearer(w.memberA), h)
	expect(t, r, http.StatusCreated, "")
	raceToken, raceKey := r.str("token"), r.str("id")
	rs.hook = func() {
		execSQL(t, store.Scope{TenantID: w.tenantA}, `UPDATE model_virtual_keys SET revoked_at = now(), revoked_reason = 'owner' WHERE id = $1`, raceKey)
	}
	if _, err := keys.AuthenticateVirtualKey(ctx, raceToken); err != gateway.ErrVirtualKeyDenied {
		t.Fatalf("revoked between locate and verify: %v", err)
	}
	rs.hook = func() {
		execSQL(t, store.Scope{TenantID: w.tenantA}, `DELETE FROM model_virtual_keys WHERE id = $1`, raceKey)
	}
	if _, err := keys.AuthenticateVirtualKey(ctx, raceToken); err != gateway.ErrVirtualKeyDenied {
		t.Fatalf("deleted between locate and verify: %v", err)
	}

	// 未知 ID 的负缓存：第二次不再查库；从不缓存成功（每次都有两段查询）。
	rs.hook = nil
	before := len(rs.used())
	if _, err := keys.AuthenticateVirtualKey(ctx, unknown); err != gateway.ErrVirtualKeyDenied {
		t.Fatalf("unknown: %v", err)
	}
	if _, err := keys.AuthenticateVirtualKey(ctx, unknown); err != gateway.ErrVirtualKeyDenied {
		t.Fatalf("unknown again: %v", err)
	}
	if n := len(rs.used()) - before; n != 1 {
		t.Fatalf("an unknown id is looked up %d times within the negative cache window", n)
	}
	before = len(rs.used())
	for range 2 {
		if _, err := keys.AuthenticateVirtualKey(ctx, tokenA); err != nil {
			t.Fatalf("valid key: %v", err)
		}
	}
	if n := len(rs.used()) - before; n != 4 {
		t.Fatalf("a valid key must be looked up and verified every time, got %d transactions", n)
	}
	// 读到无法解析的安全策略时仍是统一的拒绝（服务端记错误日志）。
	var policyRaw []byte
	scan(t, store.Scope{Platform: true}, `SELECT security_policy FROM tenants WHERE id = $1`, []any{w.tenantA}, &policyRaw)
	execSQL(t, store.Scope{Platform: true}, `UPDATE tenants SET security_policy = '"broken"'::jsonb WHERE id = $1`, w.tenantA)
	if _, err := keys.AuthenticateVirtualKey(ctx, tokenA); err != gateway.ErrVirtualKeyDenied {
		t.Fatalf("broken policy: %v", err)
	}
	execSQL(t, store.Scope{Platform: true}, `UPDATE tenants SET security_policy = $2 WHERE id = $1`, w.tenantA, policyRaw)

	// 连接作用域复用：单连接的连接池，认证后同一连接上没有残留的平台作用域，无作用域读不到 Key，租户 B 读不到 A 的 Key。
	one, err := store.Open(ctx, db.Pool().Config().ConnString(), 1, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	defer one.Close()
	if _, err := service.NewModelVirtualKeyAuthService(one, clock.Real{}, logger).AuthenticateVirtualKey(ctx, tokenA); err != nil {
		t.Fatalf("authenticate on one connection: %v", err)
	}
	var platform string
	if err := one.Pool().QueryRow(ctx, `SELECT coalesce(current_setting('app.platform_scope', true), '')`).Scan(&platform); err != nil || platform != "" {
		t.Fatalf("platform scope leaked onto the pooled connection: %q %v", platform, err)
	}
	var visible int
	if err := one.Pool().QueryRow(ctx, `SELECT count(*) FROM model_virtual_keys`).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("unscoped read sees %d keys (%v)", visible, err)
	}
	if err := one.WithScopeTx(ctx, store.Scope{TenantID: w.tenantB}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM model_virtual_keys WHERE id = $1`, keyA).Scan(&visible)
	}); err != nil || visible != 0 {
		t.Fatalf("tenant B sees A's key: %d %v", visible, err)
	}

	// 轮换：新令牌立即可用，旧令牌立即失效。
	r = c.do(http.MethodPost, "/me/model-keys/"+keyA+":rotate", map[string]any{"ttl_days": 7}, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	rotated := r.str("token")
	if rotated == tokenA || r.str("id") != keyA || r.str("rotated_at") == "" {
		t.Fatalf("rotated: %v", r.body)
	}
	mustDeny("old token after rotation", tokenA)
	if code, _ := call(rotated); code != http.StatusOK {
		t.Fatalf("rotated token: %d", code)
	}
	_ = drain()

	// 策略关闭：拒绝；重新开启后恢复。
	setPolicy(w.adminA, w.slugA, false, 60)
	mustDeny("policy disabled", rotated)
	expect(t, c.do(http.MethodPost, "/me/model-keys/"+keyA+":rotate", nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	setPolicy(w.adminA, w.slugA, true, 60)
	if code, _ := call(rotated); code != http.StatusOK {
		t.Fatalf("policy re-enabled: %d", code)
	}
	_ = drain()

	// 过期。
	execSQL(t, store.Scope{TenantID: w.tenantA}, `UPDATE model_virtual_keys SET expires_at = now() - interval '1 second', created_at = now() - interval '1 day' WHERE id = $1`, keyA)
	mustDeny("expired", rotated)
	execSQL(t, store.Scope{TenantID: w.tenantA}, `UPDATE model_virtual_keys SET expires_at = now() + interval '1 day' WHERE id = $1`, keyA)

	// 移出项目：Key 吊销。
	r = c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1, "name": "removal"}, bearer(w.memberA), h)
	expect(t, r, http.StatusCreated, "")
	removalToken, removalKey := r.str("token"), r.str("id")
	expect(t, c.do(http.MethodDelete, "/projects/"+w.p1+"/members/"+memberAID, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	mustDeny("removed from project", removalToken)
	var reason string
	scan(t, store.Scope{TenantID: w.tenantA}, `SELECT coalesce(revoked_reason, '') FROM model_virtual_keys WHERE id = $1`, []any{removalKey}, &reason)
	if reason != "project_member_removed" {
		t.Fatalf("revoked reason after project removal: %q", reason)
	}
	r = c.do(http.MethodGet, "/me/model-keys", nil, bearer(w.memberA), h)
	for _, it := range r.body["items"].([]any) {
		if m := it.(map[string]any); m["status"] != "revoked" {
			t.Fatalf("all of the member's p1 keys are revoked: %v", m)
		}
	}
	expect(t, c.do(http.MethodPost, "/me/model-keys/"+keyA+":rotate", nil, bearer(w.memberA), h), http.StatusConflict, "INVALID_STATE")

	// 管理员吊销（幂等）；项目归档吊销其余 Key。
	r = c.do(http.MethodPost, "/model-gateway/virtual-keys/"+keySA+":revoke", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "revoked" || r.str("revoked_reason") != "tenant_admin" {
		t.Fatalf("admin revoke: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/model-gateway/virtual-keys/"+keySA+":revoke", nil, bearer(w.adminA), h), http.StatusOK, "")
	mustDeny("revoked by admin", tokenSA)
	// p2：成员 A 是项目管理员。
	r = c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p2}, bearer(w.memberA), h)
	expect(t, r, http.StatusCreated, "")
	archiveKey := r.str("id")
	expect(t, c.do(http.MethodPost, "/projects/"+w.p2+":archive", nil, bearer(w.adminA), h), http.StatusOK, "")
	scan(t, store.Scope{TenantID: w.tenantA}, `SELECT coalesce(revoked_reason, '') FROM model_virtual_keys WHERE id = $1`, []any{archiveKey}, &reason)
	if reason != "project_archived" {
		t.Fatalf("revoked reason after archive: %q", reason)
	}
	// 成员停用：租户 B 的成员 B 的 Key。
	memberBID := mustUserID(t, c, w.memberB)
	expect(t, c.do(http.MethodPatch, "/tenants/"+w.slugB+"/members/"+memberBID, map[string]any{"status": "disabled"}, bearer(w.super)), http.StatusOK, "")
	scan(t, store.Scope{TenantID: w.tenantB}, `SELECT coalesce(revoked_reason, '') FROM model_virtual_keys WHERE id = $1`, []any{keyB}, &reason)
	if reason != "member_disabled" {
		t.Fatalf("revoked reason after member disable: %q", reason)
	}

	// 事件与审计：签发、轮换、吊销与拒绝都有记录，均不含令牌、secret 与哈希。
	var actions string
	scan(t, store.Scope{TenantID: w.tenantA}, `SELECT string_agg(DISTINCT action || ':' || reason, ',' ORDER BY action || ':' || reason)
		FROM model_virtual_key_events WHERE tenant_id = $1 AND virtual_key_id = $2`, []any{w.tenantA, keyA}, &actions)
	for _, want := range []string{"issue:", "rotate:", "deny:secret_mismatch", "deny:policy_disabled", "deny:expired", "revoke:project_member_removed"} {
		if !strings.Contains(actions, want) {
			t.Fatalf("key events %q missing %q", actions, want)
		}
	}
	scan(t, store.Scope{TenantID: w.tenantB}, `SELECT string_agg(DISTINCT action || ':' || reason, ',') FROM model_virtual_key_events WHERE tenant_id = $1 AND virtual_key_id = $2`,
		[]any{w.tenantB, keyB}, &actions)
	if !strings.Contains(actions, "deny:secret_mismatch") {
		t.Fatalf("spliced B id must record a denial in B: %q", actions)
	}
	err = db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE model_virtual_key_events SET reason = 'x' WHERE tenant_id = $1`, w.tenantA)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("model_virtual_key_events must be append-only: %v", err)
	}
	var audits string
	scan(t, store.Scope{Platform: true}, `SELECT string_agg(action || ' ' || params_digest::text, E'\n') FROM audit_logs
		WHERE resource_type = 'model_virtual_key' AND tenant_id IN ($1, $2)`, []any{w.tenantA, w.tenantB}, &audits)
	for _, want := range []string{"createMyModelKey", "rotateMyModelKey", "revokeModelVirtualKey"} {
		if !strings.Contains(audits, want) {
			t.Fatalf("audit %q missing", want)
		}
	}
	all := audits + logs.String()
	for _, secret := range []string{tokenA, rotated, tokenB, tokenSA, secretA, secretB, storedHash, "SECRET_PROMPT", "sk-ant-VK-UPSTREAM-ACCOUNT"} {
		if strings.Contains(all, secret) {
			t.Fatalf("%q leaked into audit params or gateway logs", secret)
		}
	}
}

// scan runs one row query in scope and scans it into dst.
func scan(t *testing.T, scope store.Scope, query string, args []any, dst ...any) {
	t.Helper()
	if err := db.WithScopeTx(context.Background(), scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), query, args...).Scan(dst...)
	}); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func execSQL(t *testing.T, scope store.Scope, query string, args ...any) {
	t.Helper()
	if err := db.WithScopeTx(context.Background(), scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), query, args...)
		return err
	}); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// vkClient starts a control plane with the model gateway entry configured and turns model API keys on for tenant A.
func vkClient(t *testing.T) (*client, world) {
	t.Helper()
	c := newClient(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = vkMasterKey
		cfg.ModelGateway.Enabled, cfg.ModelGateway.PublicURL = true, vkPublicURL
	})
	w := setupWorld(t, c)
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "allow_model_virtual_keys": true,
	}, bearer(w.adminA)), http.StatusOK, "")
	return c, w
}

func keyStatus(t *testing.T, tenantID, keyID string) (revoked bool, reason string) {
	t.Helper()
	scan(t, store.Scope{TenantID: tenantID}, `SELECT revoked_at IS NOT NULL, coalesce(revoked_reason, '') FROM model_virtual_keys WHERE id = $1`,
		[]any{keyID}, &revoked, &reason)
	return revoked, reason
}

// 服务账号的 Key 与成员相同地永久吊销：移出项目（修改项目范围）、收窄 scope、停用；之后重新启用或恢复都不会恢复。
// 失去 write scope 的服务账号也不能再签发。
func TestModelVirtualKeyServiceAccountRevocation(t *testing.T) {
	c, w := vkClient(t)
	h := tenantHeader(w.slugA)
	r := c.do(http.MethodPost, "/service-accounts", map[string]any{
		"name": "bot", "role": "project_member", "project_ids": []string{w.p1, w.p2}, "scopes": []string{"read", "write"},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	saID := r.str("id")
	r = c.do(http.MethodPost, "/service-accounts/"+saID+"/keys", map[string]any{"name": "k", "expires_in_days": 1}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	saKey := r.str("token")
	issue := func(project string) string {
		t.Helper()
		r := c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": project}, bearer(saKey), h)
		expect(t, r, http.StatusCreated, "")
		return r.str("id")
	}
	patch := func(body map[string]any) {
		t.Helper()
		expect(t, c.do(http.MethodPatch, "/service-accounts/"+saID, body, bearer(w.adminA), h), http.StatusOK, "")
	}

	// 移出 p2：p2 的 Key 吊销，p1 的保留。
	k1, k2 := issue(w.p1), issue(w.p2)
	patch(map[string]any{"project_ids": []string{w.p1}})
	if revoked, reason := keyStatus(t, w.tenantA, k2); !revoked || reason != "project_member_removed" {
		t.Fatalf("key of the removed project: %v %q", revoked, reason)
	}
	if revoked, _ := keyStatus(t, w.tenantA, k1); revoked {
		t.Fatal("the key of the remaining project must stay")
	}
	// 收窄 scope：全部吊销；只读的服务账号不能签发。
	patch(map[string]any{"scopes": []string{"read"}})
	if revoked, reason := keyStatus(t, w.tenantA, k1); !revoked || reason != "scope_reduced" {
		t.Fatalf("after narrowing the scopes: %v %q", revoked, reason)
	}
	expect(t, c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1}, bearer(saKey), h), http.StatusForbidden, "PERMISSION_DENIED")
	// 恢复 write 不会恢复已吊销的 Key；停用后全部吊销，重新启用也不恢复。
	patch(map[string]any{"scopes": []string{"read", "write"}})
	if revoked, _ := keyStatus(t, w.tenantA, k1); !revoked {
		t.Fatal("restoring the scope must not restore the key")
	}
	k3 := issue(w.p1)
	patch(map[string]any{"status": "disabled"})
	if revoked, reason := keyStatus(t, w.tenantA, k3); !revoked || reason != "member_disabled" {
		t.Fatalf("after disabling: %v %q", revoked, reason)
	}
	patch(map[string]any{"status": "active"})
	if revoked, _ := keyStatus(t, w.tenantA, k3); !revoked {
		t.Fatal("re-enabling must not restore the key")
	}
}

// 签发与吊销的竞态：签发与移出项目 / 停用成员并发执行时，结束后该成员在该项目中没有有效的 Key（签发锁定成员关系与项目
// 成员行，吊销在写入之后执行，两者串行）。
func TestModelVirtualKeyIssueRevokeRace(t *testing.T) {
	c, w := vkClient(t)
	h := tenantHeader(w.slugA)
	memberID := mustUserID(t, c, w.memberA)
	active := func() int {
		t.Helper()
		var n int
		scan(t, store.Scope{TenantID: w.tenantA}, `SELECT count(*) FROM model_virtual_keys
			WHERE tenant_id = $1 AND user_id = $2 AND project_id = $3 AND revoked_at IS NULL`, []any{w.tenantA, memberID, w.p1}, &n)
		return n
	}
	for i := range 15 {
		if i > 0 {
			expect(t, c.do(http.MethodPost, "/projects/"+w.p1+"/members", map[string]any{"user_id": memberID, "role": "project_member"},
				bearer(w.adminA), h), http.StatusCreated, "")
		}
		var wg sync.WaitGroup
		created := make(chan int, 4)
		for range 3 {
			wg.Go(func() {
				created <- c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1}, bearer(w.memberA), h).status
			})
		}
		wg.Go(func() {
			if r := c.do(http.MethodDelete, "/projects/"+w.p1+"/members/"+memberID, nil, bearer(w.adminA), h); r.status != http.StatusNoContent {
				t.Errorf("remove member: %d %v", r.status, r.body)
			}
		})
		wg.Wait()
		close(created)
		for code := range created {
			if code != http.StatusCreated && code != http.StatusNotFound {
				t.Fatalf("issue during removal: %d", code)
			}
		}
		if n := active(); n != 0 {
			t.Fatalf("round %d: %d active keys survived the removal", i, n)
		}
	}
	// 成员停用与签发并发：同样不留下有效的 Key。
	expect(t, c.do(http.MethodPost, "/projects/"+w.p1+"/members", map[string]any{"user_id": memberID, "role": "project_member"},
		bearer(w.adminA), h), http.StatusCreated, "")
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			_ = c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1}, bearer(w.memberA), h)
		})
	}
	wg.Go(func() {
		if r := c.do(http.MethodPatch, "/tenants/"+w.slugA+"/members/"+memberID, map[string]any{"status": "disabled"}, bearer(w.adminA)); r.status != http.StatusOK {
			t.Errorf("disable member: %d %v", r.status, r.body)
		}
	})
	wg.Wait()
	if n := active(); n != 0 {
		t.Fatalf("%d active keys survived disabling the member", n)
	}
}
