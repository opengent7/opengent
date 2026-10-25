//go:build integration

// 管理员配置的出站地址的红线（AGENTS.md §3.6：云元数据地址在任何规则下都不能放行）：保存时拒绝云元数据、链路本地等地址的各种
// 写法（ADDRESS_NOT_ALLOWED，带字段），凭据代换路径 `/p/` 在转发时拒绝此前保存的此类地址，并在连接前拒绝解析到这些地址的域名
// （DNS 重绑定）。回环与内网地址按各接口原有规则允许（私有化部署）。
package test

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// forbiddenURLs 是云元数据 / 链路本地地址的各种写法。
var forbiddenURLs = []string{
	"http://169.254.169.254/latest",
	"http://[::ffff:169.254.169.254]/v1",
	"http://[fd00:ec2::254]/v1",
	"http://100.100.100.200/v1",
	"http://metadata.google.internal/computeMetadata/v1",
	"http://2852039166/v1",
	"http://0251.0376.0251.0376/v1",
	"http://0xa9fea9fe/v1",
	"http://169.254.1.1:8080/v1",
}

func expectAddressNotAllowed(t *testing.T, what string, r response, field string) {
	t.Helper()
	details, _ := r.body["error"].(map[string]any)["details"].(map[string]any)
	if r.status != http.StatusBadRequest || r.code() != "ADDRESS_NOT_ALLOWED" || details["field"] != field {
		t.Fatalf("%s: got %d %v, want 400 ADDRESS_NOT_ALLOWED field=%s", what, r.status, r.body, field)
	}
}

//nolint:gosec // 测试用的假密钥
func TestOutboundAddressRedLine(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()

	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		hits.Add(1)
		_, _ = io.WriteString(rw, `{"ok":true}`)
	}))
	defer upstream.Close()
	port := upstream.URL[strings.LastIndex(upstream.URL, ":")+1:]

	// ---- 1. 保存时拒绝 ----
	models := []map[string]any{{"slug": "gpt-test"}}
	for _, u := range forbiddenURLs {
		expectAddressNotAllowed(t, "create provider "+u, c.do(http.MethodPost, "/model-providers", map[string]any{
			"type": "openai", "name": "bad", "base_url": u, "api_key": "sk-REDLINE", "models": models,
		}, bearer(w.adminA), h), "base_url")
	}
	r := c.do(http.MethodPost, "/model-providers", map[string]any{
		"type": "openai", "name": "redline", "base_url": upstream.URL + "/v1", "api_key": "sk-REDLINE-PROVIDER-KEY",
		"models": models, "allowed_project_ids": []string{w.p1},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "") // 回环（私有化部署的内网供应商）允许
	providerID := r.str("id")
	for _, u := range forbiddenURLs {
		expectAddressNotAllowed(t, "update provider "+u, c.do(http.MethodPatch, "/model-providers/"+providerID, map[string]any{"base_url": u}, bearer(w.adminA), h), "base_url")
	}
	// 修改仍然只限本租户的租户管理员：成员 403，其他租户 404。
	expect(t, c.do(http.MethodPatch, "/model-providers/"+providerID, map[string]any{"base_url": upstream.URL}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/model-providers/"+providerID, map[string]any{"base_url": upstream.URL}, bearer(w.adminA), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")

	// 模型网关连接（自有类型的上游地址与外部连接的推理地址）
	expectAddressNotAllowed(t, "gateway upstream", c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "gw-bad", "upstream_provider": "anthropic", "upstream_base_url": "http://[::ffff:a9fe:a9fe]/",
	}, bearer(w.adminA), h), "upstream_base_url")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "gw-loop", "upstream_provider": "anthropic", "upstream_base_url": "http://127.0.0.1:9/",
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT") // 回环：模型网关自己的规则

	// 沙箱平台地址
	r = c.do(http.MethodPost, "/targets", map[string]any{"name": "osb-bad", "type": "sandbox", "sandbox": map[string]any{
		"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://169.254.169.254:8090", "max_concurrency": 2,
	}}, bearer(w.adminA), h)
	expectAddressNotAllowed(t, "sandbox endpoint", r, "sandbox.endpoint")
	// K8s API Server
	k8sTarget := c.do(http.MethodPost, "/targets", map[string]any{"name": "api-bad", "type": "kubernetes", "access_mode": "api"}, bearer(w.adminA), h).str("id")
	expectAddressNotAllowed(t, "k8s api server", c.do(http.MethodPut, "/targets/"+k8sTarget+"/k8s-credential", map[string]any{
		"kind": "token", "api_server": "https://169.254.169.254:6443", "ca_pem": "x", "token": "t",
	}, bearer(w.adminA), h), "api_server")
	// SSH 安装主机
	r = c.do(http.MethodPost, "/targets", map[string]any{"name": "ssh-bad", "type": "ssh"}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	expectAddressNotAllowed(t, "ssh host", c.do(http.MethodPost, "/targets/"+r.str("id")+"/ssh-installs", map[string]any{
		"host": "169.254.169.254", "username": "root", "password": "pw",
	}, bearer(w.adminA), h), "host")
	// OIDC issuer
	expectAddressNotAllowed(t, "oidc issuer", c.do(http.MethodPut, "/tenants/"+w.slugA+"/sso", map[string]any{
		"issuer": "https://metadata.google.internal", "client_id": "opengent", "client_secret": "s", "role_mappings": []any{}, "enabled": false,
	}, bearer(w.adminA)), "issuer")

	// ---- 2. 转发时拒绝：真实组装的代换端点 ----
	proxy, err := app.NewCredentialProxy(&config.Gateway{
		Tunnel:  config.Tunnel{ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="},
	}, db, lp.built.CA, clock.Real{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	// 组装的 Transport 是红线 Transport。
	req, _ := http.NewRequest(http.MethodGet, "http://metadata.google.internal/computeMetadata/v1/", nil)
	if _, err := proxy.Transport.RoundTrip(req); !errors.Is(err, egress.ErrForbiddenDestination) {
		t.Fatalf("the assembled transport must refuse metadata hosts: %v", err)
	}
	serverCert, err := lp.built.CA.IssueServer([]string{"localhost"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(proxy)
	srv.TLS = &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{serverCert},
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: lp.built.CA.Pool(),
	}
	srv.StartTLS()
	defer srv.Close()

	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	instID := ids.New(ids.Instance)
	memberID := mustUserID(t, c, w.memberA)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberID, Name: "rl-" + instID[len(instID)-6:], InstanceClass: "standard-2c4g",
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
	client, err := identity.CredentialClient("localhost", "")
	if err != nil {
		t.Fatal(err)
	}
	call := func() (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/p/"+providerID+"/chat/completions", strings.NewReader(`{"model":"gpt-test"}`))
		req.Header.Set("Authorization", "Bearer og-ph-placeholder")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, string(raw)
	}
	setBaseURL := func(u string) {
		t.Helper()
		execSQL(t, store.Scope{TenantID: w.tenantA}, `UPDATE model_providers SET base_url = $3 WHERE tenant_id = $1 AND id = $2`, w.tenantA, providerID, u)
	}
	if code, _ := call(); code != http.StatusOK || hits.Load() != 1 {
		t.Fatalf("loopback provider: %d, upstream hits %d", code, hits.Load())
	}
	// 此前保存的红线地址：403，不连接。
	for _, u := range forbiddenURLs {
		setBaseURL(u)
		if code, body := call(); code != http.StatusForbidden || !strings.Contains(body, "model provider address is not allowed") {
			t.Fatalf("stored %s: %d %q", u, code, body)
		}
	}

	// ---- 3. DNS 重绑定：域名在连接时解析到云元数据地址 ----
	direct := http.DefaultTransport.(*http.Transport).Clone()
	direct.Proxy = nil
	proxy.Transport = egress.GuardTransport(direct, func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "rebind.test":
			return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
		case "mixed.test":
			return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("169.254.169.254")}, nil
		case "upstream.test":
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	})
	// 域名本身不是红线地址：保存通过，转发时在连接前拒绝。
	for _, host := range []string{"rebind.test", "mixed.test"} {
		expect(t, c.do(http.MethodPatch, "/model-providers/"+providerID, map[string]any{"base_url": "http://" + host + ":" + port + "/v1"}, bearer(w.adminA), h), http.StatusOK, "")
		if code, body := call(); code != http.StatusForbidden || !strings.Contains(body, "model provider address is not allowed") {
			t.Fatalf("%s: %d %q", host, code, body)
		}
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("the upstream was reached %d times after the first call", n-1)
	}
	expect(t, c.do(http.MethodPatch, "/model-providers/"+providerID, map[string]any{"base_url": "http://upstream.test:" + port + "/v1"}, bearer(w.adminA), h), http.StatusOK, "")
	if code, _ := call(); code != http.StatusOK || hits.Load() != 2 {
		t.Fatalf("name resolving to loopback: %d, upstream hits %d", code, hits.Load())
	}

	// 被拒绝的请求记为 denied（只有元数据）。
	time.Sleep(300 * time.Millisecond)
	var denied int
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM llm_usage_events WHERE instance_id = $1 AND status = 'denied'`, instID).Scan(&denied)
	}); err != nil {
		t.Fatal(err)
	}
	if want := len(forbiddenURLs) + 2; denied != want {
		t.Fatalf("denied ledger events: %d, want %d", denied, want)
	}
}
