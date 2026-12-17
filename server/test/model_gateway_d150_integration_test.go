//go:build integration

package test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/service"
)

// 回归验证 D-150 P0-1 / P0-2 / P0-3 / P1-6（真实 PostgreSQL 约束与事务）：
// 1. discard_credentials=true 跨目标改址不再触发 model_gateway_accounts_check1 约束违约；无凭据停用账户必须重新提供 api_key 方可启用；
// 2. 部分 account_keys 替换 + 其余 discard_credentials=true 原子生效；
// 3. Magpie 刷新回调携带 CAS 快照，并发换钥后过期刷新自动丢弃不得覆盖新密钥；
// 4. 租户内未绑定目标的通用 api_key Secret 禁止由其他管理员通过 secret_id 劫持绑定到外部 URL（SSRF-03）。
func TestModelGatewayD150RealPGHardening(t *testing.T) {
	c, _ := newGatewayClient(t)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)

	t.Run("discard_credentials satisfies PG CHECK and blocks re-enable without fresh key", func(t *testing.T) {
		pr := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
			"plugin_key":        "opengent",
			"name":              "D150 Discard PG",
			"upstream_provider": "openai_compatible",
			"chat_base_url":     "https://relay-a.example.com/v1",
			"accounts": []map[string]any{
				{"account_label": "acct-1", "api_key": "sk-old-1111"},
				{"account_label": "acct-2", "api_key": "sk-old-2222"},
			},
		}, bearer(w.adminA), h)
		expect(t, pr, http.StatusCreated, "")
		provID := pr.str("id")

		accts := items(c.do(http.MethodGet, "/model-gateway/providers/"+provID+"/accounts", nil, bearer(w.adminA), h))
		if len(accts) != 2 {
			t.Fatalf("expected 2 accounts, got %d", len(accts))
		}
		acct1ID := accts[0]["id"].(string)
		acct2ID := accts[1]["id"].(string)

		// 1) Cross-host move with discard_credentials=true discards ALL saved accounts cleanly under PG CHECK constraint.
		upd := c.do(http.MethodPatch, "/model-gateway/providers/"+provID, map[string]any{
			"chat_base_url":       "https://relay-b.example.com/v1",
			"discard_credentials": true,
		}, bearer(w.adminA), h)
		expect(t, upd, http.StatusOK, "")

		after := items(c.do(http.MethodGet, "/model-gateway/providers/"+provID+"/accounts", nil, bearer(w.adminA), h))
		for _, a := range after {
			if a["status"] != "disabled" || a["credential_last4"] != nil && a["credential_last4"] != "" {
				t.Fatalf("discarded account must be disabled with empty credential_last4, got %+v", a)
			}
		}

		// 2) Re-enabling a discarded api_key account without api_key must fail 400 INVALID_ARGUMENT.
		expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+provID+"/accounts/"+acct1ID, map[string]any{
			"status": "active",
		}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

		// 3) Re-enabling both accounts with fresh keys succeeds and binds to relay-b.
		expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+provID+"/accounts/"+acct1ID, map[string]any{
			"status": "active", "api_key": "sk-new-3333",
		}, bearer(w.adminA), h), http.StatusOK, "")
		expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+provID+"/accounts/"+acct2ID, map[string]any{
			"status": "active", "api_key": "sk-new-4444",
		}, bearer(w.adminA), h), http.StatusOK, "")

		// 4) Partial account_keys + discard_credentials=true rotates acct1 and discards acct2 atomically.
		partial := c.do(http.MethodPatch, "/model-gateway/providers/"+provID, map[string]any{
			"chat_base_url":       "https://relay-c.example.com/v1",
			"account_keys":        []map[string]any{{"account_id": acct1ID, "api_key": "sk-final-5555"}},
			"discard_credentials": true,
		}, bearer(w.adminA), h)
		expect(t, partial, http.StatusOK, "")

		a1 := c.do(http.MethodGet, "/model-gateway/providers/"+provID+"/accounts/"+acct1ID, nil, bearer(w.adminA), h)
		expect(t, a1, http.StatusOK, "")
		if a1.str("status") != "active" || a1.str("credential_last4") != "5555" {
			t.Fatalf("rotated account state = %+v, want active / 5555", a1.body)
		}
		a2 := c.do(http.MethodGet, "/model-gateway/providers/"+provID+"/accounts/"+acct2ID, nil, bearer(w.adminA), h)
		expect(t, a2, http.StatusOK, "")
		if a2.str("status") != "disabled" || a2.str("credential_last4") != "" {
			t.Fatalf("discarded account state = %+v, want disabled / empty last4", a2.body)
		}
	})

	t.Run("magpie credential refresh CAS discards stale refresh after concurrent key rotation", func(t *testing.T) {
		ctx := context.Background()
		masterKey, err := secret.ParseMasterKey(gatewayMasterKey)
		if err != nil {
			t.Fatal(err)
		}
		box, err := secret.New(masterKey)
		if err != nil {
			t.Fatal(err)
		}
		creds := service.NewCredentialService(db, box)

		pr := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
			"plugin_key":        "opengent",
			"name":              "D150 Refresh CAS",
			"upstream_provider": "openai_compatible",
			"chat_base_url":     "https://cas-relay.example.com/v1",
			"accounts": []map[string]any{
				{"account_label": "cas-acct", "api_key": `{"type":"oauth","access":"tok-v1","refresh":"ref-v1"}`},
			},
		}, bearer(w.adminA), h)
		expect(t, pr, http.StatusCreated, "")
		provID := pr.str("id")
		acctID := items(c.do(http.MethodGet, "/model-gateway/providers/"+provID+"/accounts", nil, bearer(w.adminA), h))[0]["id"].(string)

		// Gateway reads credential snapshot (CAS) before refresh.
		snap, err := creds.ModelCredential(ctx, w.tenantA, provID, acctID)
		if err != nil {
			t.Fatalf("ModelCredential: %v", err)
		}
		cas := gateway.AccountCredentialCAS{
			SecretID:         snap.SecretID,
			BoundDestination: snap.BoundDestination,
			SecretUpdatedAt:  snap.SecretUpdatedAt,
		}

		// Admin rotates key concurrently.
		expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+provID+"/accounts/"+acctID, map[string]any{
			"api_key": `{"type":"oauth","access":"tok-admin-rotated","refresh":"ref-admin"}`,
		}, bearer(w.adminA), h), http.StatusOK, "")

		// In-flight stale refresh arrives with old CAS snapshot -> must be rejected and NOT overwrite rotated key.
		err = creds.UpdateModelAccountCredential(ctx, w.tenantA, provID, acctID, cas, []byte(`{"type":"oauth","access":"tok-stale-overwrite","refresh":"ref-stale"}`))
		if err == nil || !strings.Contains(err.Error(), "stale") {
			t.Fatalf("stale UpdateModelAccountCredential err = %v, want stale CAS rejection", err)
		}
		cur, err := creds.ModelCredential(ctx, w.tenantA, provID, acctID)
		if err != nil {
			t.Fatalf("ModelCredential after stale refresh: %v", err)
		}
		if !strings.Contains(cur.Value, "tok-admin-rotated") {
			t.Fatalf("rotated secret was overwritten by stale refresh: got last4/val mismatch")
		}
	})

	t.Run("cross-admin hijacking of unbound tenant api_key secret is blocked (SSRF-03)", func(t *testing.T) {
		// Super admin (acting as a second admin in tenant A) creates an unbound tenant api_key secret.
		sr := c.do(http.MethodPost, "/secrets", map[string]any{
			"scope": "tenant",
			"name":  "other-admin-unbound-key",
			"type":  "api_key",
			"value": "sk-secret-owned-by-super-9999",
		}, bearer(w.super), h)
		expect(t, sr, http.StatusCreated, "")
		secID := sr.str("id")

		// Admin A attempts to bind super's unbound secret to an attacker-chosen base_url -> must fail 409 CREDENTIAL_REBIND_REQUIRED.
		hijack := c.do(http.MethodPost, "/model-providers", map[string]any{
			"type":      "openai",
			"name":      "Hijack Attempt",
			"base_url":  "https://evil-attacker.example.com/v1",
			"secret_id": secID,
			"models":    []map[string]any{{"slug": "gpt-test"}},
		}, bearer(w.adminA), h)
		expect(t, hijack, http.StatusConflict, "CREDENTIAL_REBIND_REQUIRED")
	})

	t.Run("legacy_aad_write keeps v0 AAD for rolling upgrades while persisting bound_destination", func(t *testing.T) {
		masterKey, err := secret.ParseMasterKey(gatewayMasterKey)
		if err != nil {
			t.Fatal(err)
		}
		box, err := secret.New(masterKey)
		if err != nil {
			t.Fatal(err)
		}
		box.SetLegacyAADWrite(true)
		if !box.LegacyAADWrite() {
			t.Fatal("expected LegacyAADWrite=true")
		}
		cfg := testConfig()
		cfg.Secrets.MasterKey = gatewayMasterKey
		cfg.Secrets.LegacyAADWrite = true
		logs := &syncBuffer{}
		lh, err := app.NewServerHandler(context.Background(), cfg, db, fastArgon, newTestLogger(logs))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { checkAuditLogs(t, logs) })
		lc := &client{t: t, h: lh}
		pr := lc.do(http.MethodPost, "/model-gateway/providers", map[string]any{
			"plugin_key":        "opengent",
			"name":              "Rolling Compat Provider",
			"upstream_provider": "openai_compatible",
			"chat_base_url":     "https://rolling.example.com/v1",
			"accounts":          []map[string]any{{"account_label": "rolling-1", "api_key": "sk-rolling-7777"}},
		}, bearer(w.adminA), h)
		expect(t, pr, http.StatusCreated, "")
		provID := pr.str("id")

		var boundDest string
		var aadVer int16
		if err := platformRow(`
			SELECT s.bound_destination, s.aad_version
			FROM model_gateway_accounts a
			JOIN secrets s ON s.tenant_id = a.tenant_id AND s.id = a.secret_id
			WHERE a.tenant_id = $1 AND a.provider_id = $2
		`, w.tenantA, provID).Scan(&boundDest, &aadVer); err != nil {
			t.Fatal(err)
		}
		if boundDest != "https://rolling.example.com" || aadVer != 0 {
			t.Fatalf("legacy_aad_write=true got bound_destination=%q aad_version=%d, want https://rolling.example.com / 0", boundDest, aadVer)
		}
	})

	t.Run("official migration SQL backfill parity and conservative skips", func(t *testing.T) {
		// 1) Official Gemini dual-protocol provider (must backfill dual sorted destinations).
		pr := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
			"plugin_key":        "opengent",
			"name":              "Official Gemini Dual",
			"upstream_provider": "gemini",
			"accounts":          []map[string]any{{"account_label": "gem-1", "api_key": "AIza-gemini-key-1111"}},
		}, bearer(w.adminA), h)
		expect(t, pr, http.StatusCreated, "")
		provID := pr.str("id")

		const wantDual = "https://generativelanguage.googleapis.com\nhttps://generativelanguage.googleapis.com/v1beta/openai"
		var boundDest string
		if err := platformRow(`
			SELECT s.bound_destination
			FROM model_gateway_accounts a
			JOIN secrets s ON s.tenant_id = a.tenant_id AND s.id = a.secret_id
			WHERE a.tenant_id = $1 AND a.provider_id = $2
		`, w.tenantA, provID).Scan(&boundDest); err != nil {
			t.Fatal(err)
		}
		if boundDest != wantDual {
			t.Fatalf("new Gemini official provider bound_destination = %q, want %q", boundDest, wantDual)
		}

		// 2) Native provider with custom models_url (official migration conservatively leaves bound_destination empty).
		customModelsPr := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
			"plugin_key":        "opengent",
			"name":              "Custom Models URL Skip",
			"upstream_provider": "openai_compatible",
			"chat_base_url":     "https://custom-models.example.com/v1",
			"models_url":        "https://catalog.example.com/v1/models",
			"accounts":          []map[string]any{{"account_label": "cm-1", "api_key": "sk-custom-models-1111"}},
		}, bearer(w.adminA), h)
		expect(t, customModelsPr, http.StatusCreated, "")
		customModelsID := customModelsPr.str("id")

		// 3) Legacy single-connection model_provider (must backfill normalized destination).
		legacyPr := c.do(http.MethodPost, "/model-providers", map[string]any{
			"type":     "openai",
			"name":     "Legacy Backfill Target",
			"base_url": "https://legacy-backfill.example.com:443/org/v1/",
			"api_key":  "sk-legacy-backfill-2222",
			"models":   []map[string]any{{"slug": "gpt-backfill"}},
		}, bearer(w.adminA), h)
		expect(t, legacyPr, http.StatusCreated, "")
		legacyID := legacyPr.str("id")

		// Reset all three secrets to pre-migration state (bound_destination='', aad_version=0) and execute the ACTUAL backfill SQL from the official migration file.
		rawMig, err := os.ReadFile("../internal/store/migrations/20261217164500_secret_destination_binding.sql")
		if err != nil {
			t.Fatalf("read official D-150 migration: %v", err)
		}
		upSQL, _, ok := strings.Cut(string(rawMig), "-- +goose Down")
		if !ok {
			t.Fatal("D-150 migration missing -- +goose Down marker")
		}
		const backfillStart = "SELECT set_config('app.platform_scope', 'on', true);"
		idx := strings.Index(upSQL, backfillStart)
		if idx < 0 {
			t.Fatal("D-150 migration missing backfill start marker")
		}
		backfillSQL := upSQL[idx:]

		if _, err := platformExec(`
			UPDATE secrets s
			SET bound_destination = '', aad_version = 0
			WHERE s.tenant_id = $1 AND s.id IN (
				SELECT secret_id FROM model_gateway_accounts WHERE tenant_id = $1 AND provider_id IN ($2, $3) AND secret_id IS NOT NULL
				UNION
				SELECT secret_id FROM model_providers WHERE tenant_id = $1 AND id = $4 AND secret_id IS NOT NULL
			)
		`, w.tenantA, provID, customModelsID, legacyID); err != nil {
			t.Fatal(err)
		}
		if _, err := platformExec(backfillSQL); err != nil {
			t.Fatalf("execute official D-150 backfill SQL: %v", err)
		}

		if err := platformRow(`
			SELECT s.bound_destination
			FROM model_gateway_accounts a
			JOIN secrets s ON s.tenant_id = a.tenant_id AND s.id = a.secret_id
			WHERE a.tenant_id = $1 AND a.provider_id = $2
		`, w.tenantA, provID).Scan(&boundDest); err != nil {
			t.Fatal(err)
		}
		if boundDest != wantDual {
			t.Fatalf("backfilled Gemini bound_destination = %q, want %q", boundDest, wantDual)
		}
		if !domain.BoundDestinationAllowsURL(boundDest, "https://generativelanguage.googleapis.com/v1beta", false) {
			t.Fatal("backfilled Gemini binding must allow Gemini protocol endpoint")
		}
		if !domain.BoundDestinationAllowsURL(boundDest, "https://generativelanguage.googleapis.com/v1beta/openai", false) {
			t.Fatal("backfilled Gemini binding must allow Chat protocol /v1beta/openai endpoint")
		}

		var skippedDest string
		if err := platformRow(`
			SELECT s.bound_destination
			FROM model_gateway_accounts a
			JOIN secrets s ON s.tenant_id = a.tenant_id AND s.id = a.secret_id
			WHERE a.tenant_id = $1 AND a.provider_id = $2
		`, w.tenantA, customModelsID).Scan(&skippedDest); err != nil {
			t.Fatal(err)
		}
		if skippedDest != "" {
			t.Fatalf("provider with custom models_url must be conservatively skipped by SQL backfill, got %q", skippedDest)
		}

		var legacyDest string
		if err := platformRow(`
			SELECT s.bound_destination
			FROM model_providers p
			JOIN secrets s ON s.tenant_id = p.tenant_id AND s.id = p.secret_id
			WHERE p.tenant_id = $1 AND p.id = $2
		`, w.tenantA, legacyID).Scan(&legacyDest); err != nil {
			t.Fatal(err)
		}
		if legacyDest != "https://legacy-backfill.example.com/org" {
			t.Fatalf("backfilled legacy model_provider bound_destination = %q, want https://legacy-backfill.example.com/org", legacyDest)
		}
	})

	t.Run("official migration Down guard refuses aad_version=1 and discarded credentials then rolls back cleanly when cleared", func(t *testing.T) {
		rawMig, err := os.ReadFile("../internal/store/migrations/20261217164500_secret_destination_binding.sql")
		if err != nil {
			t.Fatalf("read official D-150 migration: %v", err)
		}
		upSQL, downSQL, ok := strings.Cut(string(rawMig), "-- +goose Down")
		if !ok {
			t.Fatal("D-150 migration missing -- +goose Down marker")
		}

		ctx := context.Background()
		conn, err := pgx.Connect(ctx, dbURL)
		if err != nil {
			t.Fatalf("connect as table owner: %v", err)
		}
		defer func() { _ = conn.Close(ctx) }()

		// Run all DDL/DML checks inside an outer transaction that always rolls back so the shared test DB stays intact.
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()

		// 1) Existing aad_version=1 secrets (from earlier subtests) MUST block Down migration.
		if _, err := tx.Exec(ctx, "SAVEPOINT sp_v1"); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, downSQL); err == nil || !strings.Contains(err.Error(), "aad_version > 0") {
			t.Fatalf("Down with aad_version=1 rows err = %v, want refusal mentioning aad_version > 0", err)
		}
		if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT sp_v1"); err != nil {
			t.Fatal(err)
		}

		// 2) After re-sealing aad_version to 0, disabled api_key accounts with NULL secret_id MUST still block Down migration.
		if _, err := tx.Exec(ctx, "SELECT set_config('app.platform_scope', 'on', true)"); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "UPDATE secrets SET aad_version = 0 WHERE aad_version > 0"); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "SAVEPOINT sp_discard"); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, downSQL); err == nil || !strings.Contains(err.Error(), "discarded credentials") {
			t.Fatalf("Down with discarded api_key accounts err = %v, want refusal mentioning discarded credentials", err)
		}
		if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT sp_discard"); err != nil {
			t.Fatal(err)
		}

		// 3) Once discarded-credential rows are deleted, full Down succeeds and re-applying full Up succeeds cleanly.
		if _, err := tx.Exec(ctx, "SELECT set_config('app.platform_scope', 'on', true)"); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "DELETE FROM model_gateway_accounts WHERE auth_kind = 'api_key' AND secret_id IS NULL AND external_account_ref = ''"); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, downSQL); err != nil {
			t.Fatalf("clean official Down failed: %v", err)
		}
		if _, err := tx.Exec(ctx, upSQL); err != nil {
			t.Fatalf("re-applying official Up after clean Down failed: %v", err)
		}
	})

	t.Run("cross-destination probes return 409 and Vertex 5KiB service_token JSON succeeds in account_keys", func(t *testing.T) {
		pc, _ := newNodeClientWith(t, func(cfg *config.Server) {
			cfg.Secrets.MasterKey = gatewayMasterKey
			cfg.ModelGateway.Enabled = true
			// 不可达地址同时证明控制面在跨目标探测时于任何网络外连前即 fail-closed 返回 409。
			cfg.Tunnel.CredentialAddr = "127.0.0.1:1"
		})
		pr := pc.do(http.MethodPost, "/model-gateway/providers", map[string]any{
			"plugin_key":        "opengent",
			"name":              "Probe 409 Provider",
			"upstream_provider": "openai_compatible",
			"chat_base_url":     "https://probe-orig.example.com/v1",
			"accounts":          []map[string]any{{"account_label": "p-1", "api_key": "sk-probe-409-1111"}},
		}, bearer(w.adminA), h)
		expect(t, pr, http.StatusCreated, "")
		provID := pr.str("id")

		expect(t, pc.do(http.MethodPost, "/model-gateway/providers:detect-protocols", map[string]any{
			"provider_id":   provID,
			"chat_base_url": "https://probe-other.example.com/v1",
		}, bearer(w.adminA), h), http.StatusConflict, "CREDENTIAL_REBIND_REQUIRED")

		expect(t, pc.do(http.MethodPost, "/model-gateway/providers:fetch-models", map[string]any{
			"provider_id": provID,
			"base_url":    "https://probe-other.example.com/v1",
			"base_api":    "chat",
		}, bearer(w.adminA), h), http.StatusConflict, "CREDENTIAL_REBIND_REQUIRED")

		// Vertex provider with a >4096-byte service_token JSON rotated across gcp_project_id via account_keys.
		smallSA := `{"client_email":"sa@proj-a.iam.gserviceaccount.com","private_key_id":"key-1111","private_key":"-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----"}`
		largeSA := `{"client_email":"sa@proj-b.iam.gserviceaccount.com","private_key_id":"key-5555","private_key":"-----BEGIN PRIVATE KEY-----\n` + strings.Repeat("A", 5000) + `\n-----END PRIVATE KEY-----"}`
		vpr := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
			"plugin_key":        "opengent",
			"name":              "Vertex Large JSON",
			"upstream_provider": "vertex",
			"upstream_config": map[string]any{
				"gcp_project_id": "proj-a",
				"gcp_location":   "us-central1",
				"gcp_publisher":  "google",
				"gcp_auth_mode":  "service_account",
			},
			"accounts": []map[string]any{{
				"account_label": "vertex-sa",
				"auth_kind":     "service_token",
				"api_key":       smallSA,
			}},
		}, bearer(w.adminA), h)
		expect(t, vpr, http.StatusCreated, "")
		vProvID := vpr.str("id")
		vAcctID := items(c.do(http.MethodGet, "/model-gateway/providers/"+vProvID+"/accounts", nil, bearer(w.adminA), h))[0]["id"].(string)

		rebind := c.do(http.MethodPatch, "/model-gateway/providers/"+vProvID, map[string]any{
			"upstream_config": map[string]any{
				"gcp_project_id": "proj-b",
				"gcp_location":   "us-central1",
				"gcp_publisher":  "google",
				"gcp_auth_mode":  "service_account",
			},
			"account_keys": []map[string]any{{
				"account_id": vAcctID,
				"api_key":    largeSA,
			}},
		}, bearer(w.adminA), h)
		expect(t, rebind, http.StatusOK, "")
		acctAfter := c.do(http.MethodGet, "/model-gateway/providers/"+vProvID+"/accounts/"+vAcctID, nil, bearer(w.adminA), h)
		expect(t, acctAfter, http.StatusOK, "")
		if acctAfter.str("credential_last4") != "5555" {
			t.Fatalf("rotated vertex service_token last4 = %q, want 5555", acctAfter.str("credential_last4"))
		}
	})

	t.Run("concurrent legacy model_provider updates serialize base_url move and api_key rotation", func(t *testing.T) {
		cr := c.do(http.MethodPost, "/model-providers", map[string]any{
			"type":     "anthropic",
			"name":     "Concurrent Legacy",
			"base_url": "https://legacy-a.example.com/v1",
			"api_key":  "sk-ant-init-1111",
			"models":   []map[string]any{{"slug": "claude-test"}},
		}, bearer(w.adminA), h)
		expect(t, cr, http.StatusCreated, "")
		mpID := cr.str("id")

		for i := range 6 {
			nextURL := fmt.Sprintf("https://legacy-move-%d.example.com/v1", i)
			var wg sync.WaitGroup
			wg.Add(2)
			var r1, r2 response
			go func() {
				defer wg.Done()
				r1 = c.do(http.MethodPatch, "/model-providers/"+mpID, map[string]any{
					"base_url": nextURL,
					"api_key":  fmt.Sprintf("sk-ant-move-%d-2222", i),
				}, bearer(w.adminA), h)
			}()
			go func() {
				defer wg.Done()
				r2 = c.do(http.MethodPatch, "/model-providers/"+mpID, map[string]any{
					"api_key": fmt.Sprintf("sk-ant-rot-%d-3333", i),
				}, bearer(w.adminA), h)
			}()
			wg.Wait()
			expect(t, r1, http.StatusOK, "")
			expect(t, r2, http.StatusOK, "")

			var finalURL, boundDest string
			if err := platformRow(`
				SELECT p.base_url, s.bound_destination
				FROM model_providers p
				JOIN secrets s ON s.tenant_id = p.tenant_id AND s.id = p.secret_id
				WHERE p.tenant_id = $1 AND p.id = $2
			`, w.tenantA, mpID).Scan(&finalURL, &boundDest); err != nil {
				t.Fatal(err)
			}
			wantDest, ok := domain.CredentialDestinationKey(finalURL)
			if !ok || boundDest != wantDest {
				t.Fatalf("round %d: mismatched legacy provider state after concurrent updates: base_url=%q bound_destination=%q want=%q",
					i, finalURL, boundDest, wantDest)
			}
		}
	})
}
