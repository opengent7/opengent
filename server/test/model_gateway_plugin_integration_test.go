//go:build integration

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

	"github.com/opengent7/opengent/server/internal/app/gatewayapp"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi/cliproxyapitest"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

func seedRunningTestInstance(t *testing.T, lp *lifecyclePlatform, tenantID, projectID, ownerToken, name string) string {
	t.Helper()
	ctx := context.Background()
	rv := useDefaultRuntime(t, lp.c, lp.w.super, fakeDigestImage())
	inst := ids.New(ids.Instance)
	ownerID := mustUserID(t, lp.c, ownerToken)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: inst, TenantID: tenantID, ProjectID: projectID, OwnerID: ownerID, Name: name, InstanceClass: "standard-2c4g",
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running' WHERE id = $1`, inst)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return inst
}

func enrollTestInstanceClient(t *testing.T, lp *lifecyclePlatform, tenantID, instID string, timeout time.Duration) *http.Client {
	t.Helper()
	ctx := context.Background()
	install := service.InstallInfo{EnrollAddr: lp.enrollAddr, ServerName: "localhost", CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate())}
	env, err := service.NewInstanceTunnelService(db, clock.Real{}, install, discard).BootstrapEnv(ctx, sqlc.AgentInstance{ID: instID, TenantID: tenantID}, false)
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
	if timeout > 0 {
		client.Timeout = timeout
	}
	return client
}

func startTestCredentialProxy(t *testing.T, addr string, ca *pki.CA, mg config.ModelGateway, logger *slog.Logger) {
	t.Helper()
	stop, _, err := gatewayapp.ServeCredentials(&config.Gateway{
		Tunnel:       config.Tunnel{CredentialListenAddr: addr, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets:      config.Secrets{MasterKey: gatewayMasterKey},
		ModelGateway: mg,
	}, db, ca, clock.Real{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	eventually(t, "credential proxy listening", func() bool {
		conn, derr := net.Dial("tcp", addr)
		if derr == nil {
			_ = conn.Close()
		}
		return derr == nil
	})
}

func enableGatewayPlugin(t *testing.T, c *client, token string, h opt, pluginKey string) {
	t.Helper()
	expect(t, c.do(http.MethodPost, "/model-gateway/plugins/"+domain.GatewayPluginIDs[pluginKey]+":enable", nil, bearer(token), h),
		http.StatusOK, "")
}

func pluginItem(t *testing.T, r response, pluginKey string) map[string]any {
	t.Helper()
	items, _ := r.body["items"].([]any)
	for _, it := range items {
		m, _ := it.(map[string]any)
		if m["plugin_key"] == pluginKey {
			return m
		}
	}
	t.Fatalf("plugin %s not in %v", pluginKey, r.body)
	return nil
}

func pluginAudits(t *testing.T, action, pluginID, tenantID string) []string {
	t.Helper()
	ctx := context.Background()
	tx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT coalesce(tenant_id, '-') || ' ' || params_digest::text FROM audit_logs
		WHERE action = $1 AND resource_id = $2 AND result = 'success' AND coalesce(tenant_id, '') = $3 ORDER BY created_at, id`,
		action, pluginID, tenantID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func TestModelGatewayPluginCatalog(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	cpaPlugin, nativePlugin := domain.GatewayPluginIDs["cliproxyapi"], domain.GatewayPluginIDs["opengent"]

	r := c.do(http.MethodGet, "/model-gateway/plugins", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if items, _ := r.body["items"].([]any); len(items) != 5 {
		t.Fatalf("catalog %v", r.body)
	}
	litellmPlugin := pluginItem(t, r, domain.GatewayPluginLiteLLM)
	if litellmPlugin["id"] != domain.GatewayPluginIDs[domain.GatewayPluginLiteLLM] || litellmPlugin["status"] != "disabled" || litellmPlugin["available"] != false {
		t.Fatalf("litellm %v", litellmPlugin)
	}
	native := pluginItem(t, r, "opengent")
	if native["status"] != "enabled" || native["status_source"] != "default" || native["available"] != true ||
		native["manifest"].(map[string]any)["plugin_kind"] != "native" {
		t.Fatalf("native %v", native)
	}
	cpa := pluginItem(t, r, "cliproxyapi")
	manifest := cpa["manifest"].(map[string]any)
	compat := cpa["compatibility"].(map[string]any)
	if cpa["id"] != cpaPlugin || cpa["status"] != "disabled" || cpa["available"] != false || cpa["unavailable_reason"] != "tenant_disabled" ||
		!strings.HasPrefix(manifest["sha256"].(string), "sha256:") || manifest["plugin_kind"] != "external_connector" ||
		compat["locked_versions"].([]any)[0].(map[string]any)["version"] != "v8.1.40" || len(compat["known_issues"].([]any)) == 0 {
		t.Fatalf("cliproxyapi %v", cpa)
	}
	for _, it := range cpa["capabilities"].([]any) {
		capability := it.(map[string]any)
		want := "tenant_disabled"
		if c := capability["capability"]; c == "oauth" {
			want = "not_verified"
		}
		if capability["status"] != "unsupported" || capability["reason"] != want {
			t.Fatalf("capability %v", capability)
		}
	}

	expect(t, c.do(http.MethodGet, "/model-gateway/plugins", nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/model-gateway/plugins/"+cpaPlugin+":enable", nil, bearer(w.memberA), h),
		http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/model-gateway/plugins", nil, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/model-gateway/plugins/"+cpaPlugin+":enable", nil, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/model-gateway/plugins/"+cpaPlugin+":enable", nil, bearer(w.adminA), tenantHeader(w.slugB)),
		http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/model-gateway/plugins/mgp_00000000000000000000000009:enable", nil, bearer(w.adminA), h),
		http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/platform/model-gateway/plugins", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/platform/model-gateway/plugins/"+cpaPlugin+":deny", nil, bearer(w.adminA)),
		http.StatusForbidden, "PERMISSION_DENIED")

	cpaConn := map[string]any{
		"plugin_key": "cliproxyapi", "name": "cpa", "backend_version": "v8.0.36", "inference_base_url": "https://cpa.example.com",
		"inference_api_key": "sk-cpa-PLUGIN-SECRET",
	}
	r = c.do(http.MethodPost, "/model-gateway/providers", cpaConn, bearer(w.adminA), h)
	expect(t, r, http.StatusConflict, "MODEL_GATEWAY_PLUGIN_DISABLED")
	r = c.do(http.MethodPost, "/model-gateway/plugins/"+cpaPlugin+":enable", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.body["status"] != "enabled" || r.body["status_source"] != "tenant" || r.body["available"] != true {
		t.Fatalf("enabled %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/model-gateway/plugins/"+cpaPlugin+":enable", nil, bearer(w.adminA), h), http.StatusOK, "")
	enables := pluginAudits(t, "enableModelGatewayPlugin", cpaPlugin, w.tenantA)
	if len(enables) != 2 || !strings.HasPrefix(enables[0], w.tenantA+" ") || !strings.Contains(enables[0], `"changed": true`) ||
		!strings.Contains(enables[1], `"changed": false`) {
		t.Fatalf("enable audits %v", enables)
	}
	if b := pluginItem(t, c.do(http.MethodGet, "/model-gateway/plugins", nil, bearer(w.super), tenantHeader(w.slugB)), "cliproxyapi"); b["status"] != "disabled" {
		t.Fatalf("tenant B %v", b)
	}

	const nativeKey, cpaKey, cpaModel = "sk-ant-PLUGIN-SECRET-NATIVE", "sk-cpa-PLUGIN-SECRET", "cpa-claude"
	r = c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "native-plugin", "upstream_provider": "anthropic", "upstream_base_url": "https://upstream.example.com",
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	nativeID := r.str("id")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/accounts",
		map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": nativeKey}, bearer(w.adminA), h), http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/models", map[string]any{
		"backend_model": "claude-backend-5", "model_slug": "mixed", "protocols": []string{"anthropic"},
	}, bearer(w.adminA), h), http.StatusCreated, "")
	cpaConn["inference_api_key"] = cpaKey
	r = c.do(http.MethodPost, "/model-gateway/providers", cpaConn, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	cpaID := r.str("id")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+cpaID+"/models", map[string]any{
		"backend_model": cpaModel, "model_slug": "mixed", "protocols": []string{"anthropic"},
	}, bearer(w.adminA), h), http.StatusCreated, "")
	publish := func(name string, members ...map[string]any) {
		t.Helper()
		ms := make([]any, 0, len(members))
		for _, m := range members {
			ms = append(ms, m)
		}
		r := c.do(http.MethodPost, "/model-route-groups", map[string]any{"name": name, "model_slug": name, "members": ms}, bearer(w.adminA), h)
		expect(t, r, http.StatusCreated, "")
		expect(t, c.do(http.MethodPost, "/model-route-groups/"+r.str("id")+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h),
			http.StatusOK, "")
	}
	publish("mixed",
		map[string]any{"provider_id": cpaID, "backend_model": cpaModel, "protocol": "anthropic"},
		map[string]any{"provider_id": nativeID, "backend_model": "claude-backend-5", "protocol": "anthropic"})
	publish("cpa-only", map[string]any{"provider_id": cpaID, "backend_model": cpaModel, "protocol": "anthropic"})

	fixture, err := os.ReadFile("../internal/modelgateway/testdata/anthropic_messages.sse")
	if err != nil {
		t.Fatal(err)
	}
	var nativeCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		nativeCalls.Add(1)
		rw.Header().Set("Content-Type", "text/event-stream")
		_, _ = rw.Write(fixture)
	}))
	defer upstream.Close()
	fake := cliproxyapitest.New(t, cliproxyapitest.Options{InferenceKeys: []string{cpaKey}, Models: []string{cpaModel}})
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET upstream_base_url = $2 WHERE tenant_id = $1 AND id = $3`,
			w.tenantA, upstream.URL, nativeID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET inference_base_url = $2 WHERE tenant_id = $1 AND id = $3`,
			w.tenantA, fake.URL, cpaID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	syncGatewayProviderSecretBindingsForTest(t, w.tenantA, nativeID)
	syncGatewayProviderSecretBindingsForTest(t, w.tenantA, cpaID)

	inst := seedRunningTestInstance(t, lp, w.tenantA, w.p1, w.memberA, "mg-plugin")
	addr := freeLocalAddr(t)
	logs := &syncBuffer{}
	startTestCredentialProxy(t, addr, lp.built.CA, config.ModelGateway{
		Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute, MaxAttempts: 3, AffinityTTL: time.Hour,
	}, slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	client := enrollTestInstanceClient(t, lp, w.tenantA, inst, 0)
	call := func(model string) (int, string) {
		t.Helper()
		body := `{"model":"` + model + `","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`
		req, _ := http.NewRequest(http.MethodPost, "https://"+addr+"/m/anthropic/v1/messages", strings.NewReader(body))
		req.Header.Set("X-Api-Key", "og-ph-placeholder")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, string(raw)
	}
	lastEvent := func() string {
		t.Helper()
		var s string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT concat_ws('|', status, error_class, coalesce(provider_id, '-'), status_code,
				(SELECT count(*) FROM llm_attempts a WHERE a.tenant_id = e.tenant_id AND a.request_id = e.request_id))
				FROM llm_usage_events e WHERE tenant_id = $1 AND instance_id = $2 ORDER BY occurred_at DESC, event_id DESC LIMIT 1`,
				w.tenantA, inst).Scan(&s)
		}); err != nil {
			t.Fatal(err)
		}
		return s
	}

	if code, body := call("mixed"); code != http.StatusOK || !strings.Contains(body, "message_stop") {
		t.Fatalf("enabled: %d %s", code, body)
	}
	if got, want := lastEvent(), "succeeded|none|"+cpaID+"|200|1"; got != want {
		t.Fatalf("enabled event %q, want %q", got, want)
	}

	r = c.do(http.MethodPost, "/model-gateway/plugins/"+cpaPlugin+":disable", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.body["status"] != "disabled" || r.body["available"] != false || r.body["connection_count"] != float64(1) {
		t.Fatalf("disabled %v", r.body)
	}
	before := len(fake.Requests())
	if code, body := call("mixed"); code != http.StatusOK || !strings.Contains(body, "message_stop") {
		t.Fatalf("mixed after disable: %d %s", code, body)
	}
	if got, want := lastEvent(), "succeeded|none|"+nativeID+"|200|1"; got != want || nativeCalls.Load() != 1 {
		t.Fatalf("mixed after disable %q (native calls %d), want %q", got, nativeCalls.Load(), want)
	}
	code, body := call("cpa-only")
	if code != http.StatusForbidden || !strings.Contains(body, "MODEL_GATEWAY_PLUGIN_DISABLED") {
		t.Fatalf("cpa-only after disable: %d %s", code, body)
	}
	if got, want := lastEvent(), "denied|plugin_disabled|-|403|0"; got != want {
		t.Fatalf("cpa-only event %q, want %q", got, want)
	}
	if len(fake.Requests()) != before {
		t.Fatal("a disabled plugin must not be called")
	}
	if !strings.Contains(logs.String(), `"msg":"model gateway route member skipped"`) || !strings.Contains(logs.String(), `"reason":"tenant_disabled"`) {
		t.Fatalf("skip not logged: %s", logs.String())
	}
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+cpaID, map[string]any{"name": "cpa-renamed"}, bearer(w.adminA), h),
		http.StatusConflict, "MODEL_GATEWAY_PLUGIN_DISABLED")
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+cpaID, nil, bearer(w.adminA), h), http.StatusOK, "")
	disables := pluginAudits(t, "disableModelGatewayPlugin", cpaPlugin, w.tenantA)
	if len(disables) != 1 || !strings.Contains(disables[0], `"changed": true`) {
		t.Fatalf("disable audits %v", disables)
	}

	enableGatewayPlugin(t, c, w.adminA, h, "cliproxyapi")
	if code, body := call("cpa-only"); code != http.StatusOK || !strings.Contains(body, "message_stop") {
		t.Fatalf("re-enabled: %d %s", code, body)
	}

	r = c.do(http.MethodGet, "/platform/model-gateway/plugins", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if p := pluginItem(t, r, "cliproxyapi"); p["platform_status"] != "allowed" || p["tenants_with_connections"].(float64) < 1 {
		t.Fatalf("platform %v", p)
	}
	r = c.do(http.MethodPost, "/platform/model-gateway/plugins/"+cpaPlugin+":deny", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.body["platform_status"] != "denied" {
		t.Fatalf("denied %v", r.body)
	}
	p := pluginItem(t, c.do(http.MethodGet, "/model-gateway/plugins", nil, bearer(w.adminA), h), "cliproxyapi")
	if p["status"] != "enabled" || p["available"] != false || p["unavailable_reason"] != "platform_denied" {
		t.Fatalf("tenant view after deny %v", p)
	}
	expect(t, c.do(http.MethodPost, "/model-gateway/plugins/"+cpaPlugin+":enable", nil, bearer(w.adminA), h),
		http.StatusConflict, "MODEL_GATEWAY_PLUGIN_NOT_ALLOWED")
	expect(t, c.do(http.MethodPost, "/model-gateway/plugins/"+cpaPlugin+":disable", nil, bearer(w.adminA), h), http.StatusOK, "")
	blocked := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "cliproxyapi", "name": "cpa-2", "inference_base_url": "https://cpa.example.com", "inference_api_key": "k2",
	}, bearer(w.adminA), h)
	expect(t, blocked, http.StatusConflict, "MODEL_GATEWAY_PLUGIN_NOT_ALLOWED")
	if code, _ := call("cpa-only"); code != http.StatusForbidden {
		t.Fatalf("cpa-only after platform deny: %d", code)
	}
	denies := pluginAudits(t, "denyModelGatewayPlugin", cpaPlugin, "")
	if len(denies) != 1 || !strings.HasPrefix(denies[0], "- ") {
		t.Fatalf("deny audits (platform, no tenant) %v", denies)
	}
	expect(t, c.do(http.MethodPost, "/platform/model-gateway/plugins/"+cpaPlugin+":allow", nil, bearer(w.super)), http.StatusOK, "")
	enableGatewayPlugin(t, c, w.adminA, h, "cliproxyapi")
	if code, _ := call("cpa-only"); code != http.StatusOK {
		t.Fatalf("cpa-only after allow: %d", code)
	}

	expect(t, c.do(http.MethodPost, "/model-gateway/plugins/"+cpaPlugin+":disable", nil, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/model-gateway/plugins/"+nativePlugin+":disable", nil, bearer(w.adminA), h), http.StatusOK, "")
	if code, _ := call("mixed"); code != http.StatusForbidden {
		t.Fatalf("mixed with both plugins disabled: %d", code)
	}
	expect(t, c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "native-2", "upstream_provider": "anthropic",
	}, bearer(w.adminA), h), http.StatusConflict, "MODEL_GATEWAY_PLUGIN_DISABLED")

	for _, leak := range []string{"SECRET_PROMPT", nativeKey, cpaKey, "og-ph-"} {
		if strings.Contains(logs.String(), leak) {
			t.Fatalf("%q leaked into logs", leak)
		}
	}
}
