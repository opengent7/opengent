//go:build integration

// Package mgupgrade 用真实二进制验证模型网关的升级与回滚（plan-model-gateway-plugins.md §10“自有内核交付”，
// ops-deploy-helm.md“发布检查：模型网关”）。不随 make test / make test-int 运行：需要
// scripts/verify-model-gateway-upgrade.sh 构建四个版本的 server / gateway 并启动临时 PostgreSQL，再以
// OPENGENT_TEST_MG_UPGRADE=1 调用本测试。
//
// 版本：old = 模型网关迁移之前的 main（最后一个迁移 OLD_VERSION），mid = 20261022090000_llm_usage_cost 之前的 main
// （小时汇总的旧唯一键），preimg = 20261023150000_custom_images 之前的 main（TestPlanQuotasRollingUpgrade，严格解析套餐配额），
// new = 当前提交。实例不是真实容器：实例行与引导令牌由测试写入数据库，之后用 Runtime Agent 的
// 注册代码（runtimeagent.LoadOrEnrollIdentity）向控制面换取实例证书，再以该证书经 Gateway 的凭据代换监听调用 /p/ 与 /m/，
// 与实例内 Runtime Agent 的调用方式相同。上游是本进程的假上游（httptest），回放 modelgateway/testdata 的 SSE 夹具。
package mgupgrade

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

const (
	subKey       = "sk-ant-SUBSTITUTE-SECRET-1111"
	mgKey        = "sk-ant-GATEWAY-SECRET-2222"
	mgKeyAgain   = "sk-ant-GATEWAY-SECRET-3333"
	mgSlug       = "claude-mg"
	backendModel = "claude-backend-5"
)

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func boolp(b bool) *bool { return &b }

type upstreamCall struct{ key, path, model string }

func TestModelGatewayUpgradeRollback(t *testing.T) {
	if os.Getenv("OPENGENT_TEST_MG_UPGRADE") != "1" {
		t.Skip("set OPENGENT_TEST_MG_UPGRADE=1 (run scripts/verify-model-gateway-upgrade.sh)")
	}
	binDir := os.Getenv("OPENGENT_TEST_MG_UPGRADE_BIN")
	adminURL := os.Getenv("OPENGENT_TEST_MG_UPGRADE_DB")
	if binDir == "" || adminURL == "" {
		t.Fatal("OPENGENT_TEST_MG_UPGRADE_BIN and OPENGENT_TEST_MG_UPGRADE_DB are required")
	}
	oldVersion := envOr("OPENGENT_TEST_MG_UPGRADE_OLD_VERSION", "20261021090000")
	midVersion := envOr("OPENGENT_TEST_MG_UPGRADE_MID_VERSION", "20261021220000")
	serverDir, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	newVersion := latestMigration(t, filepath.Join(serverDir, "internal/store/migrations"))

	// 每次运行使用新的数据库（同一个 PostgreSQL 容器可以重复运行）。
	dbName := fmt.Sprintf("mgup_%d", time.Now().UnixNano())
	admin := sqlDB{t: t, url: adminURL}
	admin.exec("CREATE DATABASE " + dbName)
	t.Cleanup(func() { admin.exec("DROP DATABASE IF EXISTS " + dbName + " WITH (FORCE)") })
	dbURL := strings.Replace(adminURL, "/"+dbPath(adminURL)+"?", "/"+dbName+"?", 1)
	d := sqlDB{t: t, url: dbURL}

	fixture, err := os.ReadFile(filepath.Join(serverDir, "internal/modelgateway/testdata/anthropic_messages.sse")) //nolint:gosec // 仓库内的夹具
	if err != nil {
		t.Fatal(err)
	}
	calls := make(chan upstreamCall, 64)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(raw, &b)
		key := r.Header.Get("X-Api-Key")
		if key == "" {
			key = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		}
		calls <- upstreamCall{key, r.URL.Path, b.Model}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(fixture)
	}))
	defer upstream.Close()
	nextCall := func(what string) upstreamCall {
		t.Helper()
		select {
		case c := <-calls:
			return c
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: the upstream was not called", what)
		}
		return upstreamCall{}
	}
	noCall := func(what string) {
		t.Helper()
		select {
		case c := <-calls:
			t.Fatalf("%s reached the upstream: %+v", what, c)
		default:
		}
	}

	h := newHarness(t, binDir, dbURL)
	step := func(format string, args ...any) { t.Logf("STEP "+format, args...) }

	// ---------------------------------------------------------------- 1. 旧版本：迁移、准备数据、基本功能
	h.startServer("old", nil)
	h.startGateway("old", nil)
	if v := d.version(); v != oldVersion {
		t.Fatalf("old schema version %s, want %s", v, oldVersion)
	}
	a := api{t: t, base: "http://" + h.ports.gatewayHTTP}
	super := a.firstLogin(superEmail, superPass, superPass+"-x")
	ten := a.must(http.StatusCreated, http.MethodPost, "/tenants",
		map[string]any{"name": "Acme", "slug": "acme", "admin": map[string]any{"email": "admin@acme.test", "name": "Admin"}}, super, "")
	tenantID, projectID := ten.str("tenant", "id"), ten.str("default_project_id")
	adminTok := a.firstLogin("admin@acme.test", ten.str("admin", "initial_password"), "Admin-Pass-123456")
	// 成员账号：作为另一个租户的首个管理员创建（得到初始密码），再加入 acme 的默认项目。
	other := a.must(http.StatusCreated, http.MethodPost, "/tenants",
		map[string]any{"name": "Globex", "slug": "globex", "admin": map[string]any{"email": "member@acme.test", "name": "Member"}}, super, "")
	memberID := other.str("admin", "user_id")
	a.firstLogin("member@acme.test", other.str("admin", "initial_password"), "Member-Pass-123456")
	a.must(http.StatusCreated, http.MethodPost, "/tenants/acme/members",
		map[string]any{"email": "member@acme.test", "role": "member", "project_ids": []string{projectID}}, adminTok, "")
	// 单连接的模型供应商（代换）：管理接口拒绝回环地址时改用外部地址再在库中指向假上游（与集成测试相同）。
	prov := a.do(http.MethodPost, "/model-providers", map[string]any{
		"type": "anthropic", "name": "anthropic-sub", "base_url": upstream.URL, "api_key": subKey,
		"models": []map[string]any{{"slug": "claude-sub"}}, "credential_mode": "substitute",
	}, adminTok, "acme")
	if prov.status == http.StatusBadRequest {
		prov = a.must(http.StatusCreated, http.MethodPost, "/model-providers", map[string]any{
			"type": "anthropic", "name": "anthropic-sub", "base_url": "https://upstream.example.com", "api_key": subKey,
			"models": []map[string]any{{"slug": "claude-sub"}}, "credential_mode": "substitute",
		}, adminTok, "acme")
		d.exec(`UPDATE model_providers SET base_url = $1 WHERE id = $2`, upstream.URL, prov.str("id"))
		step("1: model provider base_url pointed to the fake upstream with SQL (loopback refused by the API)")
	} else if prov.status != http.StatusCreated {
		t.Fatalf("create model provider: %d %s", prov.status, prov.raw)
	}
	providerID := prov.str("id")

	// 实例：写入实例行与一次性引导令牌（节点 / Provider 不参与），用 Runtime Agent 的注册代码换取实例证书。
	image := "registry.test/opengent/runtime@sha256:" + strings.Repeat("ab", 32)
	rtv, instanceID := ids.New(ids.RuntimeVersion), ids.New(ids.Instance)
	d.exec(`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status) VALUES ($1, 'mgup-1', $2, '0.0.0', 'published')`, rtv, image)
	d.exec(`INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis,
		memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level)
		VALUES ($1, $2, $3, $4, 'mgup', 'running', 'running', 'standard-2c4g', 1000, 2147483648, 10737418240, $5, $6, 'standard')`,
		instanceID, tenantID, projectID, memberID, rtv, image)
	token, hash, err := auth.NewOpaqueToken(tunnel.InstanceTokenPrefix)
	if err != nil {
		t.Fatal(err)
	}
	d.exec(`INSERT INTO instance_tunnel_tokens (id, tenant_id, instance_id, token_hash, expires_at) VALUES ($1, $2, $3, $4, now() + interval '1 hour')`,
		ids.New(ids.InstanceTunnelToken), tenantID, instanceID, hash)
	identity, err := runtimeagent.LoadOrEnrollIdentity(context.Background(), runtimeagent.IdentityConfig{
		InstanceID: instanceID, EnrollAddr: h.ports.enroll, ServerName: "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(h.caFingerprintCert()), Token: token, Dir: filepath.Join(h.work, "identity"),
		Version: "mgup", Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("enroll the instance with the old control plane: %v", err)
	}
	instClient, err := identity.CredentialClient("localhost", "")
	if err != nil {
		t.Fatal(err)
	}
	call := func(path, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, "https://"+h.ports.credential+path, strings.NewReader(body)) //nolint:gosec // 本机凭据代换监听
		req.Header.Set("X-Api-Key", "og-ph-placeholder")
		req.Header.Set("Content-Type", "application/json")
		res, err := instClient.Do(req) //nolint:gosec // 本机凭据代换监听
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		raw, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		return res.StatusCode, string(raw)
	}
	const subBody = `{"model":"claude-sub","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`
	const mgBody = `{"model":"` + mgSlug + `","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`
	const chatBody = `{"model":"` + mgSlug + `","stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`
	expectSubstitution := func(when string) {
		t.Helper()
		s, raw := call("/p/"+providerID+"/v1/messages", subBody)
		if s != http.StatusOK || !strings.Contains(raw, "message_stop") {
			t.Fatalf("%s: /p/ status %d: %s", when, s, raw)
		}
		if c := nextCall(when); c.key != subKey || c.path != "/v1/messages" {
			t.Fatalf("%s: upstream saw %+v", when, c)
		}
	}
	expectGatewayOff := func(when string) {
		t.Helper()
		s, raw := call("/m/anthropic/v1/messages", mgBody)
		if s != http.StatusNotFound || raw != "404 page not found\n" {
			t.Fatalf("%s: /m/ with the model gateway off: %d %q", when, s, raw)
		}
		noCall(when + " /m/")
	}
	expectSubstitution("old version")
	expectGatewayOff("old version")
	a.must(http.StatusOK, http.MethodGet, "/projects", nil, adminTok, "acme")
	a.must(http.StatusOK, http.MethodGet, "/model-providers", nil, adminTok, "acme")
	snapshotAt := time.Now().UTC()
	time.Sleep(10 * time.Millisecond)
	baseline := fingerprint(d, snapshotAt)
	auditIDs := d.scalar(`SELECT count(*) FROM audit_logs WHERE created_at <= $1`, snapshotAt)
	step("1: old version: schema %s, tenant/project/member/model provider seeded through the API, instance enrolled, /p/ 200, /m/ 404; fingerprint %s, audit rows %s",
		oldVersion, baseline, auditIDs)
	checkData := func(when string) {
		t.Helper()
		if fp := fingerprint(d, snapshotAt); fp != baseline {
			t.Fatalf("%s: old data changed: fingerprint %s, want %s", when, fp, baseline)
		}
		if n := d.scalar(`SELECT count(*) FROM audit_logs WHERE created_at <= $1`, snapshotAt); n != auditIDs {
			t.Fatalf("%s: audit rows before the upgrade: %s, want %s", when, n, auditIDs)
		}
	}

	// ---------------------------------------------------------------- 2. 升级：新版本控制面启动时迁移，旧版本仍在运行
	h2 := *h // 新版本控制面与旧版本并存：使用另一组 HTTP / 注册端口，共用数据库与 CA
	h2.server, h2.gw = nil, nil
	h2.ports.serverHTTP, h2.ports.enroll = freeAddr(t), freeAddr(t)
	h2.startServer("new", nil)
	newServer := h2.server
	t.Cleanup(newServer.stop)
	if v := d.version(); v != newVersion {
		t.Fatalf("schema after the upgrade %s, want %s", v, newVersion)
	}
	// 滚动升级窗口：旧版本控制面与 Gateway 仍连接迁移后的数据库。
	a.must(http.StatusOK, http.MethodGet, "/projects", nil, adminTok, "acme")
	a.must(http.StatusOK, http.MethodGet, "/model-providers", nil, adminTok, "acme")
	a.login("member@acme.test", "Member-Pass-123456")
	expectSubstitution("old binaries on the migrated schema")
	if n := d.scalar(`SELECT count(*) FROM llm_usage_events`); n != "0" {
		t.Fatalf("the old gateway wrote %s ledger rows", n)
	}
	// 旧二进制在新结构上的读写：want 为 0 的只记录（结论写进发布检查）；读取套餐配额的接口必须成功（待确认第 94 项：
	// 自定义镜像的套餐配额在 plans.image_quotas，旧版本严格解析的 default_quotas 中没有它不认识的键）。
	var window []string
	for _, c := range []struct {
		method, path string
		body         any
		want         int
	}{
		{http.MethodGet, "/tenants/acme", nil, http.StatusOK},
		{http.MethodPost, "/projects", map[string]any{"name": "rolling", "slug": "rolling"}, http.StatusCreated},
		{http.MethodPost, "/secrets", map[string]any{"name": "rolling", "type": "env", "scope": "tenant", "env_name": "ROLLING", "value": "v"}, 0},
		{http.MethodPatch, "/model-providers/" + providerID, map[string]any{"name": "anthropic-sub-renamed"}, 0},
	} {
		r := a.do(c.method, c.path, c.body, adminTok, "acme")
		if c.want != 0 && r.status != c.want {
			t.Fatalf("old server in the rolling window: %s %s -> %d, want %d: %s", c.method, c.path, r.status, c.want, r.raw)
		}
		window = append(window, fmt.Sprintf("%s %s -> %d %s", c.method, c.path, r.status, r.str("error", "code")))
	}
	a.do(http.MethodPatch, "/model-providers/"+providerID, map[string]any{"name": "anthropic-sub"}, adminTok, "acme")
	step("2: new server migrated %s -> %s while old server+gateway ran; old API reads, login and old /p/ kept working; old writes: %s",
		oldVersion, newVersion, strings.Join(window, "; "))
	reportErrors(t, h.server, h.gw, newServer)
	h.stopAll()
	newServer.stop()

	// ---------------------------------------------------------------- 3. 新版本，开关默认关闭
	h.startServer("new", nil)
	h.startGateway("new", nil)
	checkData("after the upgrade")
	expectGatewayOff("new version, modelGateway default")
	expectSubstitution("new version /p/")
	if n := d.scalar(`SELECT count(*) FROM llm_usage_events WHERE protocol_path = 'messages' AND status = 'succeeded'`); n != "1" {
		t.Fatalf("/p/ ledger rows: %s", n)
	}
	step("3: new version with modelGateway unset: old data intact, /m/ 404 (\"404 page not found\"), /p/ 200 with one ledger event")

	// ---------------------------------------------------------------- 4. 打开模型网关：配置并经 /m/ 调用
	h.stopAll()
	h.startServer("new", boolp(true))
	h.startGateway("new", boolp(true))
	adminTok = a.login("admin@acme.test", "Admin-Pass-123456")
	mgProvider, groupID, entryID := configureGateway(t, a, d, adminTok, upstream.URL, "anthropic-mg", mgKey)
	s, raw := call("/m/anthropic/v1/messages", mgBody)
	if s != http.StatusOK || !strings.Contains(raw, "message_stop") {
		t.Fatalf("/m/anthropic: %d %s", s, raw)
	}
	if c := nextCall("/m/anthropic"); c.key != mgKey || c.path != "/v1/messages" || c.model != backendModel {
		t.Fatalf("/m/anthropic upstream saw %+v", c)
	}
	s, raw = call("/m/chat/v1/chat/completions", chatBody)
	if s != http.StatusOK || !strings.Contains(raw, "[DONE]") {
		t.Fatalf("/m/chat: %d %s", s, raw)
	}
	if c := nextCall("/m/chat"); c.key != mgKey || c.path != "/v1/messages" {
		t.Fatalf("/m/chat upstream saw %+v", c)
	}
	expectSubstitution("model gateway on, /p/")
	// 删除目录价格后的请求不计价（cost_status = unpriced）：同一小时出现只在费用口径上不同的汇总行，回退时会被合并。
	a.must(http.StatusOK, http.MethodPatch, "/model-gateway/providers/"+mgProvider+"/models/"+entryID, map[string]any{"clear_price": true}, adminTok, "acme")
	if s, raw = call("/m/anthropic/v1/messages", mgBody); s != http.StatusOK {
		t.Fatalf("/m/ unpriced: %d %s", s, raw)
	}
	nextCall("/m/ unpriced")
	if n := d.scalar(`SELECT count(*) FROM llm_usage_events WHERE protocol_path = 'model_gateway' AND cost_status = 'unpriced' AND cost_amount IS NULL`); n != "1" {
		t.Fatalf("unpriced events: %s", n)
	}
	ledger := d.scalar(`SELECT count(*) || '/' || coalesce(sum(input_tokens), 0) || '/' || coalesce(sum(cost_amount), 0)
		FROM llm_usage_events WHERE protocol_path = 'model_gateway' AND status = 'succeeded' AND cost_status = 'estimated'
		AND route_group_id = $1 AND provider_id = $2`, groupID, mgProvider)
	if !strings.HasPrefix(ledger, "2/") || strings.HasSuffix(ledger, "/0") {
		t.Fatalf("model gateway ledger (count/input/cost): %s", ledger)
	}
	if n := d.scalar(`SELECT count(*) FROM llm_attempts WHERE status = 'succeeded' AND route_group_id = $1`, groupID); n != "3" {
		t.Fatalf("succeeded attempts: %s", n)
	}
	step("4: modelGateway enabled on server+gateway; native provider, account, priced catalog entry, route group published; /m/anthropic and /m/chat 200 with the account key and backend model; priced ledger (count/input tokens/cost) %s, plus 1 unpriced request after clear_price; 3 succeeded attempts", ledger)

	// 小时汇总只处理已结束的小时：把本次运行的事件移到两小时前（模拟时间流逝），重启控制面触发启动时的汇总。
	d.exec(`UPDATE llm_usage_events SET occurred_at = occurred_at - interval '2 hours'`)
	d.exec(`UPDATE llm_attempts SET started_at = started_at - interval '2 hours', finished_at = finished_at - interval '2 hours'`)
	h.stopServer()
	h.startServer("new", boolp(true))
	want := eventTotals(d)
	waitHourly(t, d, want, "new version rollup")
	hourlyRows := d.scalar(`SELECT count(*) FROM llm_usage_hourly`)
	ov := a.must(http.StatusOK, http.MethodGet, "/usage/llm?tz=UTC", nil, adminTok, "acme")
	totals, _ := ov.body["totals"].(map[string]any)
	if fmt.Sprint(totals["request_count"]) != strings.Split(want, "/")[0] {
		t.Fatalf("LLM usage overview totals %v, events %s", totals, want)
	}
	step("4: hourly rollup after the restart matches the events (requests/input tokens/cost) %s in %s rows; GET /usage/llm totals.request_count %v", want, hourlyRows, totals["request_count"])

	// ---------------------------------------------------------------- 5. 滚动升级：旧唯一键的控制面（mid）写小时汇总
	hourlyBefore := hourlySnapshot(d)
	h.stopServer()
	h.startServer("mid", boolp(true))
	var rollupErr string
	deadline := time.Now().Add(90 * time.Second)
	for rollupErr == "" && time.Now().Before(deadline) {
		for _, l := range lines(h.server.logs(), "ON CONFLICT") {
			rollupErr = l
		}
		time.Sleep(time.Second)
	}
	if rollupErr == "" {
		t.Fatalf("the mid server did not report a failing hourly rollup:\n%s", tail(h.server.logPath, 4000))
	}
	if after := hourlySnapshot(d); after != hourlyBefore {
		t.Fatalf("the failing rollup changed llm_usage_hourly: %s -> %s", hourlyBefore, after)
	}
	a.must(http.StatusOK, http.MethodGet, "/model-gateway/providers", nil, adminTok, "acme")
	step("5: mid server (pre-20261022090000) on the new schema starts and serves the API; its usage_rollup fails without writing rows: %.400s", rollupErr)
	reportErrors(t, h.server)
	h.stopServer()
	h.startServer("new", boolp(true))
	// 新版本重算最近的小时：与事件一致，不重复。
	time.Sleep(3 * time.Second)
	waitHourly(t, d, want, "new version after the mid server")
	if n := d.scalar(`SELECT count(*) FROM llm_usage_hourly`); n != hourlyRows {
		t.Fatalf("hourly rows after the new rollup: %s, want %s", n, hourlyRows)
	}
	step("5: new server recomputed the hours: totals %s, %s rows, no double counting", want, hourlyRows)

	// ---------------------------------------------------------------- 6. 回滚 A：关闭开关
	mgRows := mgCounts(d)
	h.stopAll()
	h.startServer("new", boolp(false))
	h.startGateway("new", boolp(false))
	expectGatewayOff("rollback A")
	expectSubstitution("rollback A /p/")
	if v := d.version(); v != newVersion {
		t.Fatalf("rollback A changed the schema: %s", v)
	}
	if got := mgCounts(d); got != mgRows {
		t.Fatalf("rollback A changed model gateway rows: %s -> %s", mgRows, got)
	}
	checkData("rollback A")
	// 重新打开开关即恢复，不需要重新配置。
	h.stopAll()
	h.startServer("new", boolp(true))
	h.startGateway("new", boolp(true))
	if s, raw = call("/m/anthropic/v1/messages", mgBody); s != http.StatusOK || !strings.Contains(raw, "message_stop") {
		t.Fatalf("/m/ after re-enabling: %d %s", s, raw)
	}
	nextCall("/m/ after re-enabling")
	step("6: rollback A (modelGateway=false on both): /m/ 404, /p/ 200, schema %s unchanged, model gateway rows kept (%s); re-enabling restored /m/ without reconfiguration", newVersion, mgRows)

	// ---------------------------------------------------------------- 7. 回滚 B1：回退到 mid 的最后一个迁移，运行 mid
	h.stopAll()
	eventsCost := d.scalar(`SELECT coalesce(sum(cost_amount), 0)::text FROM llm_usage_events`)
	hourlyRowsBefore := d.scalar(`SELECT count(*) FROM llm_usage_hourly`)
	out := gooseDownTo(t, serverDir, dbURL, midVersion)
	if v := d.version(); v != midVersion {
		t.Fatalf("schema after down-to %s: %s", midVersion, v)
	}
	if d.columnExists("llm_usage_hourly", "cost_amount") || d.columnExists("llm_usage_hourly", "route_group_id") ||
		d.columnExists("model_gateway_providers", "conversion") {
		t.Fatal("down-to mid kept new columns")
	}
	reqTotal := strings.Split(want, "/")[0]
	if n := d.scalar(`SELECT coalesce(sum(request_count), 0)::text FROM llm_usage_hourly`); n != reqTotal {
		t.Fatalf("hourly request totals after down-to mid: %s, want %s", n, reqTotal)
	}
	if c := d.scalar(`SELECT coalesce(sum(cost_amount), 0)::text FROM llm_usage_events`); c != eventsCost {
		t.Fatalf("event cost after down-to mid: %s, want %s", c, eventsCost)
	}
	checkData("down-to mid")
	hourlyRowsAfter := d.scalar(`SELECT count(*) FROM llm_usage_hourly`)
	if before, _ := strconv.Atoi(hourlyRowsBefore); func() int { n, _ := strconv.Atoi(hourlyRowsAfter); return n }() >= before {
		t.Fatalf("down-to mid did not merge the priced / unpriced hourly rows: %s -> %s", hourlyRowsBefore, hourlyRowsAfter)
	}
	step("7: goose down-to %s: %d migrations rolled back; hourly rows %s -> %s (rows differing only in cost dimensions merged), hourly cost columns dropped (event cost %s kept), hourly request total %s kept",
		midVersion, len(lines(out, "OK")), hourlyRowsBefore, hourlyRowsAfter, eventsCost, reqTotal)
	h.startServer("mid", boolp(true))
	h.startGateway("mid", boolp(true))
	s, raw = call("/m/anthropic/v1/messages", mgBody)
	if s != http.StatusOK || !strings.Contains(raw, "message_stop") {
		t.Fatalf("mid /m/ after down-to: %d %s", s, raw)
	}
	if c := nextCall("mid /m/"); c.key != mgKey || c.model != backendModel {
		t.Fatalf("mid /m/ upstream saw %+v", c)
	}
	expectSubstitution("mid /p/")
	a.must(http.StatusOK, http.MethodGet, "/model-route-groups", nil, adminTok, "acme")
	// mid 的汇总（旧唯一键）在回退后的结构上成功：已结束小时的合计不变。
	time.Sleep(5 * time.Second)
	if n := d.scalar(`SELECT coalesce(sum(request_count), 0)::text FROM llm_usage_hourly WHERE period_start < date_trunc('hour', now())`); n != reqTotal {
		t.Fatalf("mid rollup changed hourly totals: %s, want %s", n, reqTotal)
	}
	if l := lines(h.server.logs(), "ON CONFLICT"); len(l) > 0 {
		t.Fatalf("mid rollup still fails after down-to: %s", l[0])
	}
	step("7: mid server+gateway on the rolled-back schema: API, /m/ (existing published route) and /p/ work; mid rollup keeps hourly totals %s", reqTotal)
	reportErrors(t, h.server, h.gw)

	// ---------------------------------------------------------------- 8. 回滚 B2：回退到 old 的最后一个迁移，运行 old
	h.stopAll()
	out = gooseDownTo(t, serverDir, dbURL, oldVersion)
	if v := d.version(); v != oldVersion {
		t.Fatalf("schema after down-to %s: %s", oldVersion, v)
	}
	for _, tbl := range []string{"llm_usage_events", "llm_usage_hourly", "llm_attempts", "model_gateway_providers", "model_gateway_accounts", "model_route_groups", "model_route_revisions"} {
		if d.tableExists(tbl) {
			t.Fatalf("%s survived down-to %s", tbl, oldVersion)
		}
	}
	if d.columnExists("secrets", "purpose") {
		t.Fatal("secrets.purpose survived")
	}
	// 模型网关账户的密钥随 20261021180000 的 down 删除：剩下的只有普通密钥。
	secretsLeft := d.scalar(`SELECT count(*) FROM secrets`)
	checkData("down-to old")
	step("8: goose down-to %s: %d migrations rolled back; model gateway and LLM usage tables dropped, gateway secrets deleted (%s secrets left)",
		oldVersion, len(lines(out, "OK")), secretsLeft)
	h.startServer("old", nil)
	h.startGateway("old", nil)
	a.must(http.StatusOK, http.MethodGet, "/projects", nil, adminTok, "acme")
	a.must(http.StatusOK, http.MethodGet, "/model-providers", nil, adminTok, "acme")
	// 回退后旧版本读取套餐配额的接口照常工作（与滚动升级窗口内相同）。
	a.must(http.StatusOK, http.MethodGet, "/tenants/acme", nil, adminTok, "")
	a.must(http.StatusCreated, http.MethodPost, "/projects", map[string]any{"name": "after-rollback", "slug": "after-rollback"}, adminTok, "acme")
	expectSubstitution("old /p/ after down-to")
	expectGatewayOff("old /m/ after down-to")
	checkData("old binaries after down-to")
	step("8: old server+gateway on the rolled-back schema: API (incl. GET /tenants/acme and POST /projects) and /p/ work with the original instance certificate, /m/ 404, old data intact")
	time.Sleep(5 * time.Second)
	reportErrors(t, h.server, h.gw)

	// ---------------------------------------------------------------- 9. 再次升级
	h.stopAll()
	h.startServer("new", boolp(true))
	h.startGateway("new", boolp(true))
	if v := d.version(); v != newVersion {
		t.Fatalf("schema after the second upgrade %s, want %s", v, newVersion)
	}
	checkData("second upgrade")
	if n := d.scalar(`SELECT count(*) FROM secrets WHERE purpose <> 'general'`); n != "0" {
		t.Fatalf("gateway secrets after the second upgrade: %s", n)
	}
	configureGateway(t, a, d, adminTok, upstream.URL, "anthropic-mg", mgKeyAgain)
	s, raw = call("/m/anthropic/v1/messages", mgBody)
	if s != http.StatusOK || !strings.Contains(raw, "message_stop") {
		t.Fatalf("/m/ after the second upgrade: %d %s", s, raw)
	}
	if c := nextCall("second upgrade /m/"); c.key != mgKeyAgain {
		t.Fatalf("second upgrade upstream saw %+v", c)
	}
	expectSubstitution("second upgrade /p/")
	if n := d.scalar(`SELECT count(*) FROM llm_usage_events WHERE protocol_path = 'model_gateway'`); n != "1" {
		t.Fatalf("ledger after the second upgrade: %s", n)
	}
	step("9: second upgrade to %s: migrations re-applied, old data intact, model gateway reconfigured (same names), /m/ and /p/ 200, ledger restarted from empty", newVersion)
	reportErrors(t, h.server, h.gw)
	for _, p := range []*proc{h.server, h.gw} {
		if l := lines(p.logs(), "panic"); len(l) > 0 {
			t.Fatalf("%s panicked: %s", p.name, l[0])
		}
	}
}

// configureGateway 经管理接口创建自有供应商（Anthropic）、API Key 账户、带价格的目录条目与路由组并发布；管理接口拒绝回环
// 地址，供应商的上游地址在库中指向假上游（与 model_gateway_route_integration_test 相同）。
func configureGateway(t *testing.T, a api, d sqlDB, tok, upstreamURL, name, key string) (providerID, groupID, entryID string) {
	t.Helper()
	p := a.must(http.StatusCreated, http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": name, "upstream_provider": "anthropic", "upstream_base_url": "https://upstream.example.com",
	}, tok, "acme")
	providerID = p.str("id")
	a.must(http.StatusCreated, http.MethodPost, "/model-gateway/providers/"+providerID+"/accounts",
		map[string]any{"account_label": "primary", "auth_kind": "api_key", "api_key": key}, tok, "acme")
	entryID = a.must(http.StatusCreated, http.MethodPost, "/model-gateway/providers/"+providerID+"/models", map[string]any{
		"backend_model": backendModel, "model_slug": mgSlug, "protocols": []string{"anthropic"},
		"price": map[string]any{"currency": "usd", "input_per_mtok": "3", "output_per_mtok": "15", "cache_read_per_mtok": "0.30", "cache_write_per_mtok": "3.75"},
	}, tok, "acme").str("id")
	g := a.must(http.StatusCreated, http.MethodPost, "/model-route-groups", map[string]any{
		"name": "claude", "model_slug": mgSlug,
		"members": []any{map[string]any{"provider_id": providerID, "backend_model": backendModel, "protocol": "anthropic"}},
	}, tok, "acme")
	groupID = g.str("id")
	a.must(http.StatusOK, http.MethodPost, "/model-route-groups/"+groupID+":publish", map[string]any{"expected_version": 1}, tok, "acme")
	d.exec(`UPDATE model_gateway_providers SET upstream_base_url = $1 WHERE id = $2`, upstreamURL, providerID)
	return providerID, groupID, entryID
}

// fingerprint 是升级前已有数据的摘要（只取各版本都有的列，created_at 不晚于 at 的行）：租户、用户、成员关系、项目、项目成员、
// 模型供应商、密钥（含密文）、实例与 Runtime 版本。
func fingerprint(d sqlDB, at time.Time) string {
	return d.scalar(`SELECT md5(string_agg(x, '|' ORDER BY x)) FROM (
		SELECT 'tnt:' || id || slug || name || status || plan_id AS x FROM tenants WHERE created_at <= $1
		UNION ALL SELECT 'usr:' || id || email || is_super_admin || status FROM users WHERE created_at <= $1
		UNION ALL SELECT 'mem:' || tenant_id || user_id || role || status FROM memberships WHERE created_at <= $1
		UNION ALL SELECT 'prj:' || id || tenant_id || slug || name || status FROM projects WHERE created_at <= $1
		UNION ALL SELECT 'pm:' || project_id || user_id || role FROM project_members WHERE created_at <= $1
		UNION ALL SELECT 'mp:' || id || tenant_id || name || type || base_url || credential_mode || coalesce(secret_id, '') || models::text
			FROM model_providers WHERE created_at <= $1
		UNION ALL SELECT 'sec:' || id || tenant_id || type || scope || last4 || md5(value_enc) FROM secrets WHERE created_at <= $1
		UNION ALL SELECT 'ins:' || id || tenant_id || project_id || owner_id || coalesce(tunnel_cert_serial, '') FROM agent_instances WHERE created_at <= $1
		UNION ALL SELECT 'rtv:' || id || image_ref FROM runtime_versions WHERE created_at <= $1
	) s`, at)
}

// eventTotals 是已结束小时内事件的 请求数/输入 Token/费用。
func eventTotals(d sqlDB) string {
	return d.scalar(`SELECT count(*) || '/' || coalesce(sum(input_tokens), 0) || '/' || coalesce(sum(cost_amount), 0)
		FROM llm_usage_events WHERE occurred_at < date_trunc('hour', now())`)
}

func hourlyTotals(d sqlDB) string {
	return d.scalar(`SELECT coalesce(sum(request_count), 0) || '/' || coalesce(sum(input_tokens), 0) || '/' || coalesce(sum(cost_amount), 0)
		FROM llm_usage_hourly WHERE period_start < date_trunc('hour', now())`)
}

func hourlySnapshot(d sqlDB) string {
	return d.scalar(`SELECT count(*) || ':' || coalesce(md5(string_agg(id || request_count || input_tokens || cost_amount, ',' ORDER BY id)), '')
		FROM llm_usage_hourly`)
}

func waitHourly(t *testing.T, d sqlDB, want, what string) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for {
		got := hourlyTotals(d)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: hourly totals %s, events %s", what, got, want)
		}
		time.Sleep(time.Second)
	}
}

func mgCounts(d sqlDB) string {
	return d.scalar(`SELECT (SELECT count(*) FROM model_gateway_providers) || '/' || (SELECT count(*) FROM model_gateway_accounts) || '/' ||
		(SELECT count(*) FROM model_catalog_entries) || '/' || (SELECT count(*) FROM model_route_groups) || '/' ||
		(SELECT count(*) FROM model_route_revisions) || '/' || (SELECT count(*) FROM llm_usage_hourly) || '/' ||
		(SELECT count(*) FROM llm_attempts)`)
}

// reportErrors 记录进程日志中不同的 ERROR 消息（每种一条），供发布检查核对滚动升级与回滚窗口内的预期错误。
func reportErrors(t *testing.T, ps ...*proc) {
	t.Helper()
	for _, p := range ps {
		seen := map[string]bool{}
		for _, l := range lines(p.logs(), `"level":"ERROR"`) {
			var e struct {
				Msg   string `json:"msg"`
				Error string `json:"error"`
				Kind  string `json:"kind"`
			}
			_ = json.Unmarshal([]byte(l), &e)
			key := e.Msg + " " + e.Kind + " " + e.Error
			if len(key) > 300 {
				key = key[:300]
			}
			if !seen[key] {
				seen[key] = true
				t.Logf("  %s ERROR: %s", p.name, key)
			}
		}
		if len(seen) == 0 {
			t.Logf("  %s: no ERROR lines", p.name)
		}
	}
}

func latestMigration(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	latest := int64(0)
	for _, e := range entries {
		v, _, ok := strings.Cut(e.Name(), "_")
		if n, err := strconv.ParseInt(v, 10, 64); ok && err == nil && n > latest {
			latest = n
		}
	}
	return strconv.FormatInt(latest, 10)
}

func dbPath(url string) string {
	rest := url[strings.LastIndex(url, "/")+1:]
	name, _, _ := strings.Cut(rest, "?")
	return name
}
