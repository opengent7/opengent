//go:build integration

package test

import (
	"bytes"
	"context"
	"io"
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
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// TestInstanceIdentityForNodeTargets 覆盖节点型目标的实例证书（M2 V1）：引导令牌不带隧道标记，Runtime Agent 经出站代理
// （HTTP CONNECT）兑换证书并保存在 0700 目录；重启后从目录读取（令牌已失效）；证书属于别的实例或缺失时不能再用旧令牌。
func TestInstanceIdentityForNodeTargets(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	ctx := context.Background()
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	memberID := mustUserID(t, c, w.memberA)
	instID := ids.New(ids.Instance)
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberID, Name: "node-identity", InstanceClass: "standard-2c4g",
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	install := service.InstallInfo{
		EnrollAddr: lp.enrollAddr, HubAddr: lp.hubAddr, ServerName: "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()),
	}
	svc := service.NewInstanceTunnelService(db, clock.Real{}, install, discard)
	env, err := svc.BootstrapEnv(ctx, sqlc.AgentInstance{ID: instID, TenantID: w.tenantA}, false)
	if err != nil {
		t.Fatal(err)
	}
	if env[service.EnvTunnelToken] == "" || env[service.EnvInstanceTunnel] != "" || env[service.EnvTunnelHub] != "" {
		t.Fatalf("node target bootstrap env: %v", env)
	}
	// 未配置注册地址时返回可识别的错误，节点型目标据此跳过（实例照常启动）。
	if _, err := service.NewInstanceTunnelService(db, clock.Real{}, service.InstallInfo{}, discard).
		BootstrapEnv(ctx, sqlc.AgentInstance{ID: instID, TenantID: w.tenantA}, false); err == nil {
		t.Fatal("bootstrap without an enrollment address must fail")
	}

	proxy, connects := startConnectProxy(t)
	dir := filepath.Join(t.TempDir(), "identity")
	cfg := runtimeagent.IdentityConfig{
		InstanceID: instID, EnrollAddr: env[service.EnvTunnelEnroll], ServerName: env[service.EnvTunnelServerName],
		CAFingerprint: env[service.EnvTunnelCAFingerprint], Token: env[service.EnvTunnelToken], Dir: dir,
		EgressProxy: "http://" + proxy, Version: "test", Logger: discard,
	}
	ectx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	id, err := runtimeagent.LoadOrEnrollIdentity(ectx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if connects.Load() == 0 {
		t.Fatal("enrollment must go through the egress proxy")
	}
	crt, _ := id.Certificate()
	var serial string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT tunnel_cert_serial FROM agent_instances WHERE id = $1`, instID).Scan(&serial)
	}); err != nil {
		t.Fatal(err)
	}
	if serial != crt.Leaf.SerialNumber.Text(16) {
		t.Fatalf("registered serial %q, certificate %q", serial, crt.Leaf.SerialNumber.Text(16))
	}
	if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("identity directory mode: %v %v", st.Mode(), err)
	}
	for _, f := range []string{"instance.pem", "instance-key.pem", "ca.pem"} {
		if st, err := os.Stat(filepath.Join(dir, f)); err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode: %v %v", f, st, err)
		}
	}

	// Runtime Agent 重启：从目录读取，不再兑换令牌（令牌已用）。
	before := connects.Load()
	again, err := runtimeagent.LoadOrEnrollIdentity(ectx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if c2, _ := again.Certificate(); c2.Leaf.SerialNumber.Cmp(crt.Leaf.SerialNumber) != 0 || connects.Load() != before {
		t.Fatal("a restarted runtime agent must reuse the saved certificate")
	}
	// 证书不属于本实例时不使用；已用的令牌不能再换证书。
	other := cfg
	other.InstanceID = ids.New(ids.Instance)
	if _, err := runtimeagent.LoadOrEnrollIdentity(ectx, other); err == nil {
		t.Fatal("a certificate of another instance was accepted")
	}

	// 恢复时重新创建容器的沙箱（M2 U6）：证书没了、环境变量里的令牌已用过，驱动补发的令牌文件优先；兑换后删除。
	for _, f := range []string{"instance.pem", "instance-key.pem"} {
		_ = os.Remove(filepath.Join(dir, f))
	}
	if _, err := runtimeagent.LoadOrEnrollIdentity(ectx, cfg); err == nil {
		t.Fatal("a used bootstrap token was accepted again")
	}
	fresh, err := svc.BootstrapEnv(ctx, sqlc.AgentInstance{ID: instID, TenantID: w.tenantA}, false)
	if err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(dir, runtimeagent.BootstrapTokenFile)
	if err := os.WriteFile(tokenFile, []byte(fresh[service.EnvTunnelToken]+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeagent.LoadOrEnrollIdentity(ectx, cfg); err != nil {
		t.Fatalf("enroll with the delivered token: %v", err)
	}
	if _, err := os.Stat(tokenFile); !os.IsNotExist(err) {
		t.Fatalf("the delivered token must be removed after use: %v", err)
	}
}

// startConnectProxy 启动一个只支持 CONNECT 的 HTTP 代理（出站代理的替身），返回地址与 CONNECT 次数。
func startConnectProxy(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		n.Add(1)
		up, err := net.DialTimeout("tcp", r.Host, 5*time.Second)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hj, _ := w.(http.Hijacker)
		conn, _, err := hj.Hijack()
		if err != nil {
			_ = up.Close()
			return
		}
		_, _ = conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		go func() { _, _ = io.Copy(up, conn); _ = up.Close() }()
		go func() { _, _ = io.Copy(conn, up); _ = conn.Close() }()
	})}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { _ = srv.Close() })
	return lis.Addr().String(), &n
}

// TestCredentialSubstitution 覆盖模型凭据代换端点（M2 V2，D-057）：实例以兑换到的实例证书访问 Gateway 的代换端点，
// 供应商收到真实 Key；实例停止、证书被取代、供应商不允许该项目、证书不属于实例时拒绝；节点型实例经端点续期证书。
func TestCredentialSubstitution(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	const key = "sk-real-provider-key-0001"
	seen := make(chan string, 8)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.URL.Path + " " + r.Header.Get("Authorization") + " " + r.Header.Get("X-Api-Key")
		_, _ = io.WriteString(w, "data: ok\n\n")
	}))
	defer upstream.Close()
	r := c.do(http.MethodPost, "/model-providers", map[string]any{
		"type": "openai", "name": "gw", "base_url": upstream.URL + "/v1", "api_key": key,
		"models": []map[string]any{{"slug": "gpt-test"}}, "allowed_project_ids": []string{w.p1},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	providerID := r.str("id")

	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	memberID := mustUserID(t, c, w.memberA)
	newInstance := func(project string) (string, *runtimeagent.Identity) {
		t.Helper()
		id := ids.New(ids.Instance)
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
				ID: id, TenantID: w.tenantA, ProjectID: project, OwnerID: memberID, Name: "cred-" + id[len(id)-6:], InstanceClass: "standard-2c4g",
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
		env, err := service.NewInstanceTunnelService(db, clock.Real{}, install, discard).BootstrapEnv(ctx, sqlc.AgentInstance{ID: id, TenantID: w.tenantA}, false)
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
	inst, identity := newInstance(w.p1)

	// 代换端点：与 Gateway 相同的组装（主密钥、平台 CA、实例证书 mTLS）。
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := lis.Addr().String()
	_ = lis.Close()
	gcfg := &config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: addr, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="},
		// 模型网关插件开启（M6 L 阶段 1 骨架）：`/m/` 与 `/p/` 共用监听与实例证书鉴权。
		ModelGateway: config.ModelGateway{Enabled: true},
	}
	stop, _, err := app.ServeCredentials(gcfg, db, lp.built.CA, clock.Real{}, discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	callPath := func(id *runtimeagent.Identity, path string) int {
		t.Helper()
		client, err := id.CredentialClient("localhost", "")
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest(http.MethodPost, "https://"+addr+path, strings.NewReader(`{"model":"m","messages":"secret prompt"}`))
		req.Header.Set("Authorization", "Bearer og-ph-placeholder")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	call := func(id *runtimeagent.Identity, provider string) int {
		t.Helper()
		return callPath(id, "/p/"+provider+"/chat/completions")
	}
	eventually(t, "credential proxy listening", func() bool {
		conn, err := net.Dial("tcp", addr)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	})

	if s := call(identity, providerID); s != http.StatusOK {
		t.Fatalf("substitution: %d", s)
	}
	if got := <-seen; got != "/v1/chat/completions Bearer "+key+" " {
		t.Fatalf("upstream saw %q", got)
	}
	// 供应商不存在、不允许实例所在项目。
	if s := call(identity, "mdp_01j9z3k6x8q2w5e7r9t1y3u5i7"); s != http.StatusForbidden {
		t.Fatalf("unknown provider: %d", s)
	}
	otherID, other := newInstance(w.p2)
	if s := call(other, providerID); s != http.StatusForbidden {
		t.Fatalf("provider not allowed in the project: %d", s)
	}
	// 模型请求账本（M6 L 阶段 0）：成功与拒绝都记一条事件，归属实例所有者、项目与 target_scope；未找到供应商时 provider_id 为空。
	ledger := func(instanceID string) []string {
		t.Helper()
		var out []string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT concat_ws('|', status, error_class, status_code, coalesce(provider_id, '-'), user_id,
				project_id, target_scope, protocol_path, method, usage_status) FROM llm_usage_events
				WHERE tenant_id = $1 AND instance_id = $2 ORDER BY occurred_at, event_id`, w.tenantA, instanceID)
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
	common := memberID + "|" + w.p1 + "|tenant|chat_completions|POST|unknown"
	wantLedger := []string{"succeeded|none|200|" + providerID + "|" + common, "denied|denied|403|-|" + common}
	eventually(t, "model request events", func() bool { return len(ledger(inst)) == len(wantLedger) })
	if got := ledger(inst); strings.Join(got, "\n") != strings.Join(wantLedger, "\n") {
		t.Fatalf("ledger:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantLedger, "\n"))
	}
	eventually(t, "denied event of another project", func() bool { return len(ledger(otherID)) == 1 })
	if got := ledger(otherID)[0]; got != "denied|denied|403|"+providerID+"|"+memberID+"|"+w.p2+"|tenant|chat_completions|POST|unknown" {
		t.Fatalf("denied event: %s", got)
	}
	// 账本没有正文、请求头或完整路径的列。
	var leaky []string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT column_name::text FROM information_schema.columns
			WHERE table_name IN ('llm_usage_events', 'llm_usage_hourly')
			  AND column_name ~ '(body|prompt|content|header|message|path$|url|key$)' AND column_name <> 'protocol_path'`)
		if err != nil {
			return err
		}
		leaky, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil || len(leaky) != 0 {
		t.Fatalf("ledger columns that could carry content: %v %v", leaky, err)
	}

	// 模型网关路径（M6 L，D-077）：同一实例证书鉴权；请求的模型不是已发布的路由组时 404，未开放的协议 404（不记账）；账本
	// 路径类别为 model_gateway，没有供应商（路由与调用见 model_gateway_route_integration_test.go）。
	if s := callPath(identity, "/m/anthropic/v1/messages"); s != http.StatusNotFound {
		t.Fatalf("model gateway: %d", s)
	}
	if s := callPath(identity, "/m/gemini/v1/models"); s != http.StatusNotFound {
		t.Fatalf("model gateway with an unknown protocol: %d", s)
	}
	wantLedger = append(wantLedger, "denied|denied|404|-|"+memberID+"|"+w.p1+"|tenant|model_gateway|POST|unknown")
	eventually(t, "model gateway event", func() bool { return len(ledger(inst)) == len(wantLedger) })
	if got := ledger(inst); strings.Join(got, "\n") != strings.Join(wantLedger, "\n") {
		t.Fatalf("ledger with the model gateway:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantLedger, "\n"))
	}

	// 续期：新证书可用，旧证书立即失效。
	oldClient, _ := identity.CredentialClient("localhost", "")
	before, _ := identity.Certificate()
	// Runtime Agent 的 RenewLoop 在剩余三分之一有效期时调用同一端点。
	_, csr, _ := pki.NewKeyAndCSR(inst)
	resp, err := oldClient.Post("https://"+addr+"/v1/certificate", "application/pkcs10", bytes.NewReader(csr))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || lp.instanceCertSerial(t, inst) == before.Leaf.SerialNumber.Text(16) {
		t.Fatalf("renewal: %d", resp.StatusCode)
	}
	if s := call(identity, providerID); s != http.StatusForbidden {
		t.Fatalf("a replaced certificate must be rejected: %d", s)
	}
	if s := callPath(identity, "/m/anthropic/v1/messages"); s != http.StatusForbidden {
		t.Fatalf("the model gateway must reject a replaced certificate: %d", s)
	}

	// 实例停止后立即拒绝。
	_, fresh := newInstance(w.p1)
	if s := call(fresh, providerID); s != http.StatusOK {
		t.Fatalf("fresh instance: %d", s)
	}
	<-seen
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'stopped' WHERE tenant_id = $1 AND project_id = $2 AND name LIKE 'cred-%'`, w.tenantA, w.p1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if s := call(fresh, providerID); s != http.StatusForbidden {
		t.Fatalf("stopped instance: %d", s)
	}
	if s := callPath(fresh, "/m/chat/v1/chat/completions"); s != http.StatusForbidden {
		t.Fatalf("model gateway for a stopped instance: %d", s)
	}
}

// TestInstanceConfigSubstitutesModelKeys 覆盖控制面的代换选择（M2 V3，D-057）：Runtime Agent 报告代换就绪时模型供应商
// 不带 Key 下发（也不记 useModelProviderKeys），尚未就绪时等待；旧版 Runtime（不报告）照常直接注入。
func TestInstanceConfigSubstitutesModelKeys(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "instance_model_gateway": false,
	}, bearer(w.adminA)), http.StatusOK, "")
	r := c.do(http.MethodPost, "/model-providers", map[string]any{
		"type": "anthropic", "name": "a", "api_key": "sk-ant-real-0001", "models": []map[string]any{{"slug": "claude-x"}},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	providerID := r.str("id")
	f, _, _ := lp.setupFakeNode(t)

	// 代换未就绪：实例停在启动中，不下发配置。
	f.rt.credentialProxy.Store(runtimeagent.CredentialProxyPending)
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "subst", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	time.Sleep(3 * time.Second)
	if f.rt.configs.Load() != 0 || lp.instance(w.adminA, id).str("state") == "running" {
		t.Fatal("configuration must wait until credential substitution is ready")
	}
	f.rt.credentialProxy.Store(runtimeagent.CredentialProxyReady)
	lp.waitState(t, id, "running")
	cfg := f.rt.lastConfig()
	if len(cfg.ModelProviders) != 1 || !cfg.ModelProviders[0].Substitute || cfg.ModelProviders[0].APIKey != "" || cfg.ModelProviders[0].ID != providerID {
		t.Fatalf("substituted providers: %+v", cfg.ModelProviders)
	}
	if auditCount(t, "useModelProviderKeys", id, "success") != 0 {
		t.Fatal("substituted keys are not delivered and must not be audited as used")
	}

	// 旧版 Runtime：直接注入。
	f.rt.credentialProxy.Store("")
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "direct", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id2 := instOf(r)["id"].(string)
	lp.waitState(t, id2, "running")
	if cfg := f.rt.lastConfig(); len(cfg.ModelProviders) != 1 || cfg.ModelProviders[0].APIKey != "sk-ant-real-0001" || cfg.ModelProviders[0].Substitute {
		t.Fatalf("direct providers: %+v", cfg.ModelProviders)
	}
}
