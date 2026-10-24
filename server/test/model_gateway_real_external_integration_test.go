//go:build integration

// 外部 connector 的真实上游推理验收（plan-model-gateway-plugins §10“三个外部插件兼容性”，默认跳过）：租户管理员登记真实运行的
// CLIProxyAPI / New API / Sub2API 外部连接（它们的上游是真实模型供应商，准备方式见各 connector 包的
// TestReal<X>UpstreamInference），实例经 `/m/` 以三种客户端协议 × 流式 / 非流式调用，conversion 先 opengent 后 backend。
// 断言回答到达实例、账本与尝试成功且用量完整，然后在 Gateway 日志与整个数据库（平台作用域读取每张表的每一行）中查找正文标记
// 与推理 Key：都不能出现。
package test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/realupstreamtest"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// realBackend is one running external backend whose upstream is a real provider (Anthropic family, Messages member).
type realBackend struct {
	plugin, version, url, key, model string
}

// realBackends reads the backends the operator started (each skipped when its URL is unset).
func realBackends(t *testing.T) []realBackend {
	t.Helper()
	ps := realupstreamtest.Providers(t)
	anthropicModel := realupstreamtest.Of(t, ps, "anthropic").Models[0]
	var out []realBackend
	for _, b := range []struct{ plugin, version, urlEnv, keyEnv, model string }{
		{"cliproxyapi", "v8.0.36", "OPENGENT_CLIPROXYAPI_REAL_URL", "OPENGENT_CLIPROXYAPI_REAL_KEY_FILE", "og-real-claude"},
		{"new-api", "v1.0.0-rc.44", "OPENGENT_NEWAPI_REAL_URL", "OPENGENT_NEWAPI_REAL_KEY_FILE", anthropicModel},
		{"sub2api", "0.2.16", "OPENGENT_SUB2API_REAL_URL", "OPENGENT_SUB2API_REAL_CLAUDE_KEY_FILE", anthropicModel},
	} {
		if os.Getenv(b.urlEnv) == "" {
			continue
		}
		out = append(out, realBackend{b.plugin, b.version, os.Getenv(b.urlEnv), realupstreamtest.SecretFile(t, b.keyEnv), b.model})
	}
	if len(out) == 0 {
		t.Skip("no real external backend is configured")
	}
	return out
}

func TestModelGatewayRealExternalUpstream(t *testing.T) {
	if os.Getenv(realupstreamtest.EnvProviders) == "" {
		t.Skip(realupstreamtest.EnvProviders + " is not set (real upstream inference)")
	}
	backends := realBackends(t)
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()

	setURL := func(id, u string) {
		t.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET inference_base_url = $2 WHERE tenant_id = $1 AND id = $3`, w.tenantA, u, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	// 每个后端：外部连接（只有推理凭据）、目录条目（三种协议）、路由组（成员协议 Messages）。连接地址经接口校验（不接受私有地址），
	// 创建后在数据库中指向实际的后端。
	providerIDs := map[string]string{}
	for _, b := range backends {
		enableGatewayPlugin(t, c, w.adminA, h, b.plugin)
		r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
			"plugin_key": b.plugin, "name": "real-" + b.plugin, "backend_version": b.version, "inference_base_url": "https://" + b.plugin + ".example.com",
			"inference_api_key": b.key,
		}, bearer(w.adminA), h)
		expect(t, r, http.StatusCreated, "")
		id := r.str("id")
		providerIDs[b.plugin] = id
		slug := "real-" + b.plugin
		expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+id+"/models", map[string]any{
			"backend_model": b.model, "model_slug": slug, "protocols": []string{"anthropic", "chat", "responses"},
		}, bearer(w.adminA), h), http.StatusCreated, "")
		r = c.do(http.MethodPost, "/model-route-groups", map[string]any{
			"name": slug, "model_slug": slug, "members": []any{
				map[string]any{"provider_id": id, "backend_model": b.model, "protocol": "anthropic"},
			},
		}, bearer(w.adminA), h)
		expect(t, r, http.StatusCreated, "")
		expect(t, c.do(http.MethodPost, "/model-route-groups/"+r.str("id")+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h), http.StatusOK, "")
		setURL(id, b.url)
	}

	// 实例与 Gateway（代换监听 + 模型网关），同 TestModelGatewayExternalConnector。
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	inst := ids.New(ids.Instance)
	memberID := mustUserID(t, c, w.memberA)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: inst, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberID, Name: "mg-real", InstanceClass: "standard-2c4g",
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
	client.Timeout = 3 * time.Minute

	calls := 0
	for _, b := range backends {
		for _, conv := range []string{"opengent", "backend"} {
			if conv == "backend" {
				setURL(providerIDs[b.plugin], "https://"+b.plugin+".example.com")
				r := c.do(http.MethodPatch, "/model-gateway/providers/"+providerIDs[b.plugin], map[string]any{"conversion": "backend"}, bearer(w.adminA), h)
				expect(t, r, http.StatusOK, "")
				setURL(providerIDs[b.plugin], b.url)
			}
			for _, proto := range []string{"anthropic", "chat", "responses"} {
				for _, stream := range []bool{false, true} {
					var v map[string]any
					_ = json.Unmarshal(realupstreamtest.Body(wire.Protocol(proto), stream), &v)
					v["model"] = "real-" + b.plugin
					body, _ := json.Marshal(v)
					req, _ := http.NewRequest(http.MethodPost, "https://"+addr+"/m/"+proto+"/"+realupstreamtest.Path(wire.Protocol(proto)), strings.NewReader(string(body)))
					req.Header.Set("X-Api-Key", "og-ph-placeholder")
					req.Header.Set("Authorization", "Bearer og-ph-placeholder")
					resp, err := client.Do(req)
					if err != nil {
						t.Fatal(err)
					}
					raw, _ := io.ReadAll(resp.Body)
					_ = resp.Body.Close()
					calls++
					answer, perr := realupstreamtest.Answer(wire.Protocol(proto), stream, string(raw))
					verdict := "PASS"
					if resp.StatusCode != http.StatusOK || perr != nil || !strings.Contains(answer, realupstreamtest.MarkerAnswer) {
						verdict = "FAIL"
						t.Errorf("%s conversion=%s %s stream=%v: %d %v\n%s", b.plugin, conv, proto, stream, resp.StatusCode, perr,
							realupstreamtest.Redact(string(raw))[max(0, len(raw)-400):])
					}
					t.Logf("RESULT %s host /m/ %s conversion=%s client=%s stream=%v status=%d", verdict, b.plugin, conv, proto, stream, resp.StatusCode)
				}
			}
		}
	}

	// 账本：每次调用一条成功、用量完整的事件，一次尝试。
	var ledger []string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT concat_ws('|', e.status, e.usage_status, (e.input_tokens > 0)::text, (e.output_tokens > 0)::text,
			(SELECT count(*) FROM llm_attempts a WHERE a.tenant_id = e.tenant_id AND a.request_id = e.request_id)::text)
			FROM llm_usage_events e WHERE e.tenant_id = $1 AND e.instance_id = $2`, w.tenantA, inst)
		if err != nil {
			return err
		}
		ledger, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(ledger) != calls {
		t.Errorf("ledger has %d events for %d calls", len(ledger), calls)
	}
	for _, l := range ledger {
		if l != "succeeded|complete|true|true|1" {
			t.Errorf("ledger event %s", l)
		}
	}

	// 正文标记与推理 Key 不在 Gateway 日志、也不在数据库的任何一张表中（平台作用域逐表读取全部行）。
	var dump strings.Builder
	var tables []string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema = 'public' AND table_type = 'BASE TABLE'`)
		if err != nil {
			return err
		}
		tables, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	read := 0
	for _, tbl := range tables {
		_ = db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			var s string
			// table names come from information_schema, not from input
			if err := tx.QueryRow(ctx, `SELECT coalesce(string_agg(t::text, E'\n'), '') FROM `+pgx.Identifier{tbl}.Sanitize()+` t`).Scan(&s); err != nil {
				return err
			}
			read++
			dump.WriteString(s)
			return nil
		})
	}
	all := logs.String() + dump.String()
	for _, m := range append(realupstreamtest.Markers, "og-ph-placeholder") {
		if strings.Contains(all, m) {
			t.Errorf("%q reached the gateway logs or the database", m)
		}
	}
	if realupstreamtest.LeaksSecret(all) {
		t.Error("a key reached the gateway logs or the database")
	}
	t.Logf("checked %d gateway log bytes and %d of %d tables (%d bytes): no content marker, no key", len(logs.String()), read, len(tables), dump.Len())
}
