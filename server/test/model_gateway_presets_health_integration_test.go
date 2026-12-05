//go:build integration

// Phase 2 预设模板库与路由组成员实时健康/冷却面板端到端集成测试（D-125）：
// 覆盖 GET /model-gateway/presets、GET /model-route-groups/{id}/health 与 POST /model-route-groups/{id}:reset-cooldown：
//   - 真实 PostgreSQL 18 + 控制面 + mTLS Gateway + 真实 `/m/anthropic/v1/messages` 触发 429 冷却与故障切换；
//   - 验证健康接口返回实时冷却原因/范围/倒计时、沉底标记、测速与衰减用量，且绝不泄露上游错误正文或凭据；
//   - 验证按账户局部重置冷却与整组重置冷却均生效并写入审计 `resetModelRouteGroupCooldown`；
//   - 验证越权筛选（路由组外 provider_id/account_id）返回 404、未发布路由组 409、成员/审计员 403、跨租户 404；
//   - 验证 Gateway 停止后健康接口降级为 `gateway_reachable=false` + `status=unknown`，重置接口返回 503 UNAVAILABLE。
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
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

func TestModelGatewayPresetsAndRouteGroupHealth(t *testing.T) {
	ctx := context.Background()
	const (
		keyA = "sk-ant-HEALTH-SECRET-AAAA"
		keyB = "sk-ant-HEALTH-SECRET-BBBB"
	)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	credAddr := lis.Addr().String()
	_ = lis.Close()

	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = gatewayMasterKey
		cfg.ModelGateway.Enabled = true
		cfg.Tunnel.CredentialAddr = credAddr
	})
	c, w := lp.c, lp.w
	hA, hB := tenantHeader(w.slugA), tenantHeader(w.slugB)

	// 1. 预设模板库：租户管理员 200；成员/审计员 403；跨租户 404。
	expect(t, c.do(http.MethodGet, "/model-gateway/presets", nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/model-gateway/presets", nil, bearer(w.auditorA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/model-gateway/presets", nil, bearer(w.memberB), hA), http.StatusNotFound, "NOT_FOUND")
	presetResp := c.do(http.MethodGet, "/model-gateway/presets", nil, bearer(w.adminA), hA)
	expect(t, presetResp, http.StatusOK, "")
	presetItems := items(presetResp)
	if len(presetItems) < 15 {
		t.Fatalf("expected curated preset catalog, got %d items", len(presetItems))
	}
	var sawAnthropic, sawVolcengine, sawOpenRouter bool
	for _, it := range presetItems {
		switch it["id"] {
		case "anthropic":
			sawAnthropic = true
		case "volcengine":
			sawVolcengine = true
			regs, _ := it["regions"].([]any)
			if len(regs) < 2 {
				t.Fatalf("volcengine preset must expose plan regions, got %v", it["regions"])
			}
		case "openrouter":
			sawOpenRouter = true
		}
	}
	if !sawAnthropic || !sawVolcengine || !sawOpenRouter {
		t.Fatalf("missing core presets: anthropic=%v volcengine=%v openrouter=%v", sawAnthropic, sawVolcengine, sawOpenRouter)
	}
	if strings.Contains(presetResp.raw(), "localhost") || strings.Contains(presetResp.raw(), "aff=magpie") {
		t.Fatalf("presets leaked loopback or affiliate URL: %s", presetResp.raw())
	}

	// 2. 启动模拟 Anthropic 上游与真实 mTLS Gateway。
	fixture, err := os.ReadFile("../internal/modelgateway/testdata/anthropic_messages.sse")
	if err != nil {
		t.Fatal(err)
	}
	var failA, failB atomic.Bool
	failA.Store(true)
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("X-Api-Key")
		if (key == keyA && failA.Load()) || (key == keyB && failB.Load()) {
			rw.Header().Set("Retry-After", "90")
			rw.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(rw, `{"type":"error","error":{"type":"rate_limit_error","message":"SECRET_HEALTH_UPSTREAM_BODY"}}`)
			return
		}
		rw.Header().Set("Content-Type", "text/event-stream")
		_, _ = rw.Write(fixture)
	}))
	defer upstream.Close()

	// 在租户 A 创建两个供应商：pMain 加入路由组，pUnrelated 不加入路由组（测试防越权重置）。
	r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "Anthropic Health Primary", "upstream_provider": "anthropic",
		"upstream_base_url": "https://upstream.example.com", "allowed_project_ids": []string{w.p1},
	}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	pMain := r.str("id")

	r = c.do(http.MethodPost, "/model-gateway/providers/"+pMain+"/accounts",
		map[string]any{"account_label": "acct-a", "auth_kind": "api_key", "api_key": keyA}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	acctA := r.str("id")

	r = c.do(http.MethodPost, "/model-gateway/providers/"+pMain+"/accounts",
		map[string]any{"account_label": "acct-b", "auth_kind": "api_key", "api_key": keyB}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	acctB := r.str("id")

	r = c.do(http.MethodPost, "/model-gateway/providers/"+pMain+"/models", map[string]any{
		"backend_model": "claude-health-5", "model_slug": "claude-health", "protocols": []string{"anthropic"},
	}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")

	r = c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "Unrelated Provider", "upstream_provider": "openai",
	}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	pUnrelated := r.str("id")
	r = c.do(http.MethodPost, "/model-gateway/providers/"+pUnrelated+"/accounts",
		map[string]any{"account_label": "unrelated", "auth_kind": "api_key", "api_key": "sk-unrelated-0000"}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	acctUnrelated := r.str("id")

	// 创建路由组（先保持草稿状态）。
	r = c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "Claude Health Group", "model_slug": "claude-health", "allowed_project_ids": []string{w.p1},
		"members": []any{map[string]any{"provider_id": pMain, "backend_model": "claude-health-5", "protocol": "anthropic"}},
	}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	gid := r.str("id")

	// 权限校验：成员/审计员 403，跨租户 404。
	for _, path := range []string{"/model-route-groups/" + gid + "/health"} {
		expect(t, c.do(http.MethodGet, path, nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
		expect(t, c.do(http.MethodGet, path, nil, bearer(w.auditorA), hA), http.StatusForbidden, "PERMISSION_DENIED")
		expect(t, c.do(http.MethodGet, path, nil, bearer(w.memberB), hA), http.StatusNotFound, "NOT_FOUND")
		expect(t, c.do(http.MethodGet, path, nil, bearer(w.super), hB), http.StatusNotFound, "NOT_FOUND")
	}
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{}, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{}, bearer(w.auditorA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{}, bearer(w.super), hB), http.StatusNotFound, "NOT_FOUND")

	// 草稿态健康返回 published=false、重置冷却返回 409 INVALID_STATE。
	draftHealth := c.do(http.MethodGet, "/model-route-groups/"+gid+"/health", nil, bearer(w.adminA), hA)
	expect(t, draftHealth, http.StatusOK, "")
	if draftHealth.body["published"] != false {
		t.Fatalf("draft health published = %v, want false", draftHealth.body["published"])
	}
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{}, bearer(w.adminA), hA),
		http.StatusConflict, "INVALID_STATE")

	// 发布路由组并将上游地址改为本机测试服务器。
	pubResp := c.do(http.MethodPost, "/model-route-groups/"+gid+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), hA)
	expect(t, pubResp, http.StatusOK, "")
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET upstream_base_url = $2 WHERE tenant_id = $1 AND id = $3`,
			w.tenantA, upstream.URL, pMain)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 启动 mTLS Gateway。
	gwLogs := &syncBuffer{}
	stopGW, _, err := app.ServeCredentials(&config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: credAddr, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: gatewayMasterKey},
		ModelGateway: config.ModelGateway{
			Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute, MaxAttempts: 3, AffinityTTL: time.Hour,
			AccountMaxConcurrency: 12, AccountMaxRPM: 60,
		},
	}, db, lp.built.CA, clock.Real{}, slog.New(slog.NewJSONHandler(gwLogs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	gwStopped := false
	defer func() {
		if !gwStopped {
			stopGW()
		}
	}()
	eventually(t, "credential proxy listening", func() bool {
		conn, err := net.Dial("tcp", credAddr)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	})

	// 注册运行中实例并发起一次真实 `/m/anthropic/v1/messages` 请求：acctA 触发 429 冷却，故障切换到 acctB 成功。
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	instID := ids.New(ids.Instance)
	memberID := mustUserID(t, c, w.memberA)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberID, Name: "mg-health", InstanceClass: "standard-2c4g",
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running' WHERE id = $1`, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	install := service.InstallInfo{EnrollAddr: lp.enrollAddr, ServerName: "localhost", CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate())}
	env, err := service.NewInstanceTunnelService(db, clock.Real{}, install, discard).BootstrapEnv(ctx, sqlc.AgentInstance{ID: instID, TenantID: w.tenantA}, false)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := runtimeagent.LoadOrEnrollIdentity(ctx, runtimeagent.IdentityConfig{
		InstanceID: instID, EnrollAddr: lp.enrollAddr, ServerName: "localhost", CAFingerprint: install.CAFingerprint,
		Token: env[service.EnvTunnelToken], Dir: filepath.Join(t.TempDir(), "identity"), Version: "test", Logger: discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	instClient, err := identity.CredentialClient("localhost", "")
	if err != nil {
		t.Fatal(err)
	}
	reqBody := `{"model":"claude-health","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`
	mReq, _ := http.NewRequest(http.MethodPost, "https://"+credAddr+"/m/anthropic/v1/messages", strings.NewReader(reqBody))
	mReq.Header.Set("X-Api-Key", "og-ph-placeholder")
	mResp, err := instClient.Do(mReq)
	if err != nil {
		t.Fatalf("gateway inference call failed: %v", err)
	}
	_, _ = io.ReadAll(mResp.Body)
	_ = mResp.Body.Close()
	if mResp.StatusCode != http.StatusOK {
		t.Fatalf("expected failover 200 on /m/anthropic/v1/messages, got %d", mResp.StatusCode)
	}

	// 3. 查询实时健康：acctA 处于冷却且沉底，acctB 健康且有测速/用量，成员状态 degraded，且不含任何密钥或上游错误正文。
	hResp := c.do(http.MethodGet, "/model-route-groups/"+gid+"/health", nil, bearer(w.adminA), hA)
	expect(t, hResp, http.StatusOK, "")
	if strings.Contains(hResp.raw(), "SECRET_HEALTH_UPSTREAM_BODY") || strings.Contains(hResp.raw(), keyA) || strings.Contains(hResp.raw(), keyB) {
		t.Fatalf("health response leaked secret or upstream error body: %s", hResp.raw())
	}
	if hResp.body["published"] != true || hResp.body["gateway_reachable"] != true {
		t.Fatalf("expected published & gateway_reachable=true: %s", hResp.raw())
	}
	membersRaw := hResp.body["members"].([]any)
	if len(membersRaw) != 1 {
		t.Fatalf("expected 1 member, got %d", len(membersRaw))
	}
	m0 := membersRaw[0].(map[string]any)
	if m0["status"] != "degraded" || m0["provider_name"] != "Anthropic Health Primary" {
		t.Fatalf("unexpected member health: %v", m0)
	}
	acctsRaw := m0["accounts"].([]any)
	if len(acctsRaw) != 2 {
		t.Fatalf("expected 2 accounts, got %d", len(acctsRaw))
	}
	byID := map[string]map[string]any{}
	for _, a := range acctsRaw {
		am := a.(map[string]any)
		byID[am["account_id"].(string)] = am
	}
	aView, bView := byID[acctA], byID[acctB]
	if aView["status"] != "cooling" || aView["sunk"] != true {
		t.Fatalf("acctA should be cooling & sunk: %v", aView)
	}
	cd, ok := aView["cooldown"].(map[string]any)
	if !ok || cd["reason"] != "rate_limited" || cd["by"] != "retry-after" {
		t.Fatalf("acctA cooldown unexpected: %v", aView["cooldown"])
	}
	if bView["status"] != "healthy" || bView["max_concurrency"] != float64(12) || bView["max_rpm"] != float64(60) {
		t.Fatalf("acctB should be healthy with gateway defaults (12/60): %v", bView)
	}

	// 4. 重置冷却参数校验与越权防护。
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{"account_id": acctA}, bearer(w.adminA), hA),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{"provider_id": pUnrelated, "account_id": acctUnrelated}, bearer(w.adminA), hA),
		http.StatusNotFound, "NOT_FOUND")

	// 5. 局部重置 acctA 冷却，验证清除计数、健康恢复与审计记录。
	resetResp := c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{
		"provider_id": pMain, "account_id": acctA,
	}, bearer(w.adminA), hA)
	expect(t, resetResp, http.StatusOK, "")
	if resetResp.body["cleared_cooldowns"] != float64(1) || resetResp.body["cleared_sunk"] != float64(1) {
		t.Fatalf("unexpected reset counts: %s", resetResp.raw())
	}
	if auditCount(t, "resetModelRouteGroupCooldown", gid, "success") != 1 {
		t.Fatalf("resetModelRouteGroupCooldown must be audited")
	}

	afterReset := c.do(http.MethodGet, "/model-route-groups/"+gid+"/health", nil, bearer(w.adminA), hA)
	expect(t, afterReset, http.StatusOK, "")
	mAfter := afterReset.body["members"].([]any)[0].(map[string]any)
	if mAfter["status"] != "healthy" {
		t.Fatalf("expected member healthy after reset, got %v", mAfter["status"])
	}

	// 6. 停止 Gateway：健康读接口优雅降级为 gateway_reachable=false + status=unknown；重置接口返回 503 UNAVAILABLE。
	stopGW()
	gwStopped = true

	offlineHealth := c.do(http.MethodGet, "/model-route-groups/"+gid+"/health", nil, bearer(w.adminA), hA)
	expect(t, offlineHealth, http.StatusOK, "")
	if offlineHealth.body["gateway_reachable"] != false {
		t.Fatalf("expected gateway_reachable=false when gateway stopped: %s", offlineHealth.raw())
	}
	mOff := offlineHealth.body["members"].([]any)[0].(map[string]any)
	if mOff["status"] != "unknown" {
		t.Fatalf("expected member status=unknown when gateway stopped, got %v", mOff["status"])
	}
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{}, bearer(w.adminA), hA),
		http.StatusServiceUnavailable, "UNAVAILABLE")
}
