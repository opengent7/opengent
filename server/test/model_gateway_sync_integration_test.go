//go:build integration

package test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app/gatewayapp"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestModelGatewayModelSync(t *testing.T) {
	ctx := context.Background()
	const nativeKey = "sk-ant-SYNC-SECRET-NATIVE"
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	credAddr := lis.Addr().String()
	_ = lis.Close()
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		cfg.ModelGateway.Enabled = true
		cfg.Tunnel.CredentialAddr = credAddr
	})
	w := setupWorld(t, c)
	hA, hB := tenantHeader(w.slugA), tenantHeader(w.slugB)

	var mu sync.Mutex
	models, failing := []string{"model-a", "model-new"}, false
	setUpstream := func(ids []string, fail bool) {
		mu.Lock()
		defer mu.Unlock()
		models, failing = ids, fail
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if failing || r.Header.Get("X-Api-Key") != nativeKey {
			rw.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(rw, `{"type":"error","error":{"message":"SECRET_UPSTREAM_ERROR"}}`)
			return
		}
		parts := make([]string, 0, len(models))
		for _, id := range models {
			parts = append(parts, `{"type":"model","id":"`+id+`"}`)
		}
		_, _ = io.WriteString(rw, `{"data":[`+strings.Join(parts, ",")+`],"has_more":false}`)
	}))
	defer upstream.Close()

	r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "sync-native", "upstream_provider": "anthropic", "upstream_base_url": "https://upstream.example.com",
		"model_sync": "on", "auto_disable_missing": true,
	}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	if r.str("model_sync") != "on" || r.body["auto_disable_missing"] != true || r.body["last_synced_at"] != nil || r.body["last_sync_result"] != nil {
		t.Fatalf("created: %s", r.raw())
	}
	providerID := r.str("id")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+providerID+"/accounts",
		map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": nativeKey}, bearer(w.adminA), hA), http.StatusCreated, "")
	r = c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "sync-off", "upstream_provider": "anthropic",
	}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	offID := r.str("id")
	if r.str("model_sync") != "off" || r.body["auto_disable_missing"] != false {
		t.Fatalf("defaults: %s", r.raw())
	}
	r = c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "sync-b", "upstream_provider": "anthropic",
	}, bearer(w.super), hB)
	expect(t, r, http.StatusCreated, "")
	otherTenantID := r.str("id")
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET upstream_base_url = $2 WHERE tenant_id = $1 AND id = $3`,
			w.tenantA, upstream.URL, providerID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	syncGatewayProviderSecretBindingsForTest(t, w.tenantA, providerID)
	entry := func(model string, enabled bool) string {
		t.Helper()
		r := c.do(http.MethodPost, "/model-gateway/providers/"+providerID+"/models", map[string]any{
			"backend_model": model, "model_slug": "sync-" + model, "protocols": []string{"anthropic"}, "enabled": enabled,
		}, bearer(w.adminA), hA)
		expect(t, r, http.StatusCreated, "")
		return r.str("id")
	}
	entryA, entryB, entryC := entry("model-a", true), entry("model-b", true), entry("model-c", false)
	getEntry := func(id string) response {
		t.Helper()
		r := c.do(http.MethodGet, "/model-gateway/providers/"+providerID+"/models/"+id, nil, bearer(w.adminA), hA)
		expect(t, r, http.StatusOK, "")
		return r
	}
	syncState := func() response {
		t.Helper()
		r := c.do(http.MethodGet, "/model-gateway/providers/"+providerID+"/model-sync", nil, bearer(w.adminA), hA)
		expect(t, r, http.StatusOK, "")
		return r
	}
	addable := func(r response) string {
		items, _ := r.body["addable"].([]any)
		var out []string
		for _, it := range items {
			out = append(out, it.(map[string]any)["id"].(string))
		}
		return strings.Join(out, ",")
	}
	countAudits := func(action string) int {
		t.Helper()
		var n int
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND action = $2`, w.tenantA, action).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}

	if r := syncState(); r.body["result"] != nil || addable(r) != "" || r.str("model_sync") != "on" {
		t.Fatalf("initial state: %s", r.raw())
	}

	logs := &syncBuffer{}
	stop, _, err := gatewayapp.ServeCredentials(&config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: credAddr, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="},
		ModelGateway: config.ModelGateway{
			Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute, MaxAttempts: 3, AffinityTTL: time.Hour,
		},
	}, db, built.CA, clock.Real{}, slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	eventually(t, "credential proxy listening", func() bool {
		conn, err := net.Dial("tcp", credAddr)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	})

	if err := built.ModelSync.SweepModelSync(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	r = c.do(http.MethodGet, "/model-gateway/providers/"+providerID, nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	if r.str("last_sync_result") != "ok" || r.str("last_synced_at") == "" {
		t.Fatalf("provider after sync: %s", r.raw())
	}
	if r := syncState(); r.str("result") != "ok" || addable(r) != "model-new" || r.str("models_checked_at") == "" {
		t.Fatalf("state after sync: %s", r.raw())
	}
	if r := getEntry(entryB); r.body["enabled"] != false || r.str("disabled_reason") != "upstream_missing" || r.str("disabled_at") == "" {
		t.Fatalf("model-b: %s", r.raw())
	}
	if r := getEntry(entryA); r.body["enabled"] != true || r.body["disabled_reason"] != nil {
		t.Fatalf("model-a: %s", r.raw())
	}
	if r := getEntry(entryC); r.body["enabled"] != false || r.body["disabled_reason"] != nil {
		t.Fatalf("model-c: %s", r.raw())
	}
	r = c.do(http.MethodGet, "/model-gateway/providers/"+providerID+"/models", nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	if items, _ := r.body["items"].([]any); len(items) != 3 {
		t.Fatalf("sync added catalog entries: %s", r.raw())
	}
	r = c.do(http.MethodGet, "/model-gateway/providers/"+offID, nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	if r.body["last_synced_at"] != nil {
		t.Fatalf("connection with sync off was synced: %s", r.raw())
	}
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var actorType, actorID, resource, params string
		if err := tx.QueryRow(ctx, `SELECT actor_type, actor_id, resource_id, params_digest::text FROM audit_logs
			WHERE tenant_id = $1 AND action = 'autoDisableModelCatalogEntry'`, w.tenantA).Scan(&actorType, &actorID, &resource, &params); err != nil {
			return err
		}
		if actorType != "system" || actorID != "model-sync" || resource != entryB || !strings.Contains(params, "upstream_missing") {
			t.Fatalf("auto-disable audit %s %s %s %s", actorType, actorID, resource, params)
		}
		if err := tx.QueryRow(ctx, `SELECT actor_type, params_digest::text FROM audit_logs
			WHERE tenant_id = $1 AND action = 'syncModelGatewayProviderModels'`, w.tenantA).Scan(&actorType, &params); err != nil {
			return err
		}
		if actorType != "system" || !strings.Contains(params, `"disabled": 1`) || !strings.Contains(params, `"trigger": "schedule"`) ||
			strings.Contains(params, "model-new") {
			t.Fatalf("sync audit %s %s", actorType, params)
		}
		var n int
		var title, body string
		if err := tx.QueryRow(ctx, `SELECT count(*), min(title), min(body) FROM notifications
			WHERE tenant_id = $1 AND type = 'model_gateway.catalog_auto_disabled'`, w.tenantA).Scan(&n, &title, &body); err != nil {
			return err
		}
		if n < 1 || !strings.Contains(title, "sync-native") || !strings.Contains(body, "model-b") {
			t.Fatalf("notifications %d %q %q", n, title, body)
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM notifications
			WHERE tenant_id = $1 AND type = 'model_gateway.catalog_auto_disabled'`, w.tenantB).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Fatalf("tenant B notified: %d", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := built.ModelSync.SweepModelSync(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := countAudits("syncModelGatewayProviderModels"); n != 1 {
		t.Fatalf("synced before the interval: %d", n)
	}
	setUpstream([]string{"model-a", "model-b", "model-new"}, false)
	if err := built.ModelSync.SweepModelSync(ctx, time.Now().Add(7*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := countAudits("syncModelGatewayProviderModels"); n != 2 {
		t.Fatalf("not synced after the interval: %d", n)
	}
	if r := getEntry(entryB); r.body["enabled"] != false || r.str("disabled_reason") != "upstream_missing" {
		t.Fatalf("reappeared model-b was enabled: %s", r.raw())
	}

	setUpstream(nil, true)
	syncNow := func(id, token string, h opt) response {
		t.Helper()
		return c.do(http.MethodPost, "/model-gateway/providers/"+id+":sync-models", nil, bearer(token), h)
	}
	r = syncNow(providerID, w.adminA, hA)
	expect(t, r, http.StatusOK, "")
	if r.str("result") != "auth" || addable(r) != "model-new" || r.body["disabled_entries"] == nil {
		t.Fatalf("failed sync: %s", r.raw())
	}
	if strings.Contains(r.raw(), "SECRET_") {
		t.Fatalf("upstream body leaked: %s", r.raw())
	}
	if r := getEntry(entryA); r.body["enabled"] != true {
		t.Fatalf("failed sync changed model-a: %s", r.raw())
	}
	setUpstream([]string{"model-b", "model-new"}, false)
	r = syncNow(providerID, w.adminA, hA)
	expect(t, r, http.StatusOK, "")
	disabled, _ := r.body["disabled_entries"].([]any)
	if r.str("result") != "ok" || len(disabled) != 1 || disabled[0].(map[string]any)["id"] != entryA {
		t.Fatalf("manual sync: %s", r.raw())
	}
	if n := countAudits("autoDisableModelCatalogEntry"); n != 2 {
		t.Fatalf("auto-disable audits: %d", n)
	}
	entry("model-new", true)
	if r := syncState(); addable(r) != "" {
		t.Fatalf("addable after adding: %s", r.raw())
	}
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+providerID+"/models/"+entryB, map[string]any{"enabled": true}, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	if r.body["enabled"] != true || r.body["disabled_reason"] != nil || r.body["disabled_at"] != nil {
		t.Fatalf("enabled model-b: %s", r.raw())
	}
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+offID, map[string]any{"model_sync": "on", "auto_disable_missing": true}, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	if r.str("model_sync") != "on" || r.body["auto_disable_missing"] != true {
		t.Fatalf("patched: %s", r.raw())
	}
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+offID, map[string]any{"model_sync": "daily"}, bearer(w.adminA), hA),
		http.StatusBadRequest, "INVALID_ARGUMENT")

	expect(t, syncNow(otherTenantID, w.adminA, hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, syncNow(providerID, w.memberA, hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+otherTenantID+"/model-sync", nil, bearer(w.adminA), hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+providerID+"/model-sync", nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")

	if n := auditParamsContaining(t, nativeKey); n != 0 {
		t.Fatalf("key in %d audit entries", n)
	}
	if strings.Contains(logs.String(), nativeKey) || strings.Contains(logs.String(), "SECRET_UPSTREAM_ERROR") {
		t.Fatalf("Gateway logs leaked: %s", logs.String())
	}
}
