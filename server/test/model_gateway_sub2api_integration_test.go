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
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api/sub2apitest"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

func TestModelGatewaySub2APIConnector(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	const (
		nativeKey     = "sk-ant-EXT-SECRET-NATIVE"
		inferenceKey  = "sk-s2a-EXT-SECRET-INFERENCE"
		managementKey = "admin-s2a-EXT-SECRET-MANAGEMENT"
		s2aModel      = "s2a-claude"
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
	s2a := sub2apitest.New(t, sub2apitest.Options{InferenceKeys: []string{inferenceKey}, AdminKey: managementKey, Models: []string{s2aModel}})

	r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "native-s2a", "upstream_provider": "anthropic", "upstream_base_url": "https://upstream.example.com",
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	nativeID := r.str("id")
	r = c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/accounts",
		map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": nativeKey}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	nativeAccount := r.str("id")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/models", map[string]any{
		"backend_model": "claude-backend-5", "model_slug": "s2a-slug", "protocols": []string{"anthropic"},
	}, bearer(w.adminA), h), http.StatusCreated, "")
	enableGatewayPlugin(t, c, w.adminA, h, "sub2api")
	r = c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "sub2api", "name": "s2a", "backend_version": "0.2.16", "inference_base_url": "https://s2a.example.com",
		"inference_api_key": inferenceKey, "management_base_url": "https://s2a.example.com", "management_api_key": managementKey,
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	s2aID := r.str("id")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+s2aID+"/models", map[string]any{
		"backend_model": s2aModel, "model_slug": "s2a-slug", "protocols": []string{"anthropic", "chat"},
	}, bearer(w.adminA), h), http.StatusCreated, "")
	r = c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "mixed-s2a", "model_slug": "s2a-slug", "members": []any{
			map[string]any{"provider_id": s2aID, "backend_model": s2aModel, "protocol": "anthropic"},
			map[string]any{"provider_id": nativeID, "backend_model": "claude-backend-5", "protocol": "anthropic"},
		},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	groupID := r.str("id")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+groupID+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h), http.StatusOK, "")
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET upstream_base_url = $2 WHERE tenant_id = $1 AND id = $3`,
			w.tenantA, upstream.URL, nativeID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET inference_base_url = $2, management_base_url = $2 WHERE tenant_id = $1 AND id = $3`,
			w.tenantA, s2a.URL, s2aID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	syncGatewayProviderSecretBindingsForTest(t, w.tenantA, nativeID)
	syncGatewayProviderSecretBindingsForTest(t, w.tenantA, s2aID)

	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	inst := ids.New(ids.Instance)
	memberID := mustUserID(t, c, w.memberA)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: inst, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberID, Name: "mg-s2a", InstanceClass: "standard-2c4g",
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
	stop, _, err := gatewayapp.ServeCredentials(&config.Gateway{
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
	const anthropicBody = `{"model":"s2a-slug","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`

	call("/m/anthropic/v1/messages", anthropicBody, "message_stop")
	call("/m/chat/v1/chat/completions", `{"model":"s2a-slug","stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`, "[DONE]")
	s2a.Fail(s2aModel, sub2apitest.NoAvailableAccounts())
	call("/m/anthropic/v1/messages", anthropicBody, "message_stop")
	if nativeCalls.Load() != 1 {
		t.Fatalf("native calls %d", nativeCalls.Load())
	}
	s2a.Recover()
	failNative.Store(true)
	call("/m/anthropic/v1/messages", anthropicBody, "message_stop")

	reqs := s2a.Requests()
	if len(reqs) != 4 {
		t.Fatalf("Sub2API requests %d: %+v", len(reqs), reqs)
	}
	for _, r := range reqs {
		if r.Authorization != "Bearer "+inferenceKey || r.XAPIKey != "" || r.Model != s2aModel || r.Path != "/v1/messages" ||
			!strings.HasPrefix(r.RequestID, "lrq_") || !strings.HasPrefix(r.AttemptID, "lat_") || strings.HasPrefix(r.Path, "/api/") {
			t.Fatalf("Sub2API saw %+v", r)
		}
	}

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
		"succeeded|none|" + s2aID + "|-|" + s2aModel + "|complete|37|11",
		"succeeded|none|" + s2aID + "|-|" + s2aModel + "|complete|37|11",
		"succeeded|none|" + nativeID + "|" + nativeAccount + "|claude-sonnet-4-5-20250929|complete|1203|87",
		"succeeded|none|" + s2aID + "|-|" + s2aModel + "|complete|37|11",
	}
	wantAttempts := []string{
		"1|" + s2aID + "||succeeded|none|200",
		"1|" + s2aID + "||succeeded|none|200",
		"1|" + s2aID + "||failed|upstream_http|503",
		"2|" + nativeID + "|" + nativeAccount + "|succeeded|none|200",
		"1|" + nativeID + "|" + nativeAccount + "|failed|upstream_http|503",
		"2|" + s2aID + "||succeeded|none|200",
	}
	if strings.Join(ledger, "\n") != strings.Join(wantLedger, "\n") || strings.Join(attempts, "\n") != strings.Join(wantAttempts, "\n") {
		t.Fatalf("ledger:\n%s\nwant:\n%s\nattempts:\n%s\nwant:\n%s", strings.Join(ledger, "\n"), strings.Join(wantLedger, "\n"),
			strings.Join(attempts, "\n"), strings.Join(wantAttempts, "\n"))
	}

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
