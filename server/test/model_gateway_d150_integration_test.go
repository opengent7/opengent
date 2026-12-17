//go:build integration

package test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/opengent7/opengent/server/internal/app"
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

	t.Run("native official Gemini dual-protocol binding and SQL backfill parity", func(t *testing.T) {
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

		// Simulate pre-migration state (bound_destination='', aad_version=0) and verify the exact migration backfill SQL produces identical dual destinations.
		if _, err := platformExec(`
			UPDATE secrets s
			SET bound_destination = '', aad_version = 0
			FROM model_gateway_accounts a
			WHERE s.tenant_id = a.tenant_id AND s.id = a.secret_id
			  AND a.tenant_id = $1 AND a.provider_id = $2
		`, w.tenantA, provID); err != nil {
			t.Fatal(err)
		}
		if _, err := platformExec(`
			WITH native_candidates AS (
			  SELECT
			    p.tenant_id, p.id AS provider_id, p.upstream_provider,
			    (btrim(p.upstream_base_url) = '' AND btrim(p.chat_base_url) = '' AND btrim(p.responses_base_url) = '' AND btrim(p.anthropic_base_url) = '' AND btrim(p.gemini_base_url) = '') AS all_urls_empty,
			    a.secret_id, u.raw_url
			  FROM model_gateway_providers p
			  JOIN model_gateway_accounts a ON a.tenant_id = p.tenant_id AND a.provider_id = p.id
			  CROSS JOIN LATERAL (
			    SELECT d.default_url AS raw_url FROM (VALUES
			      ('gemini', 'https://generativelanguage.googleapis.com'),
			      ('gemini', 'https://generativelanguage.googleapis.com/v1beta/openai')
			    ) AS d(up, default_url)
			    WHERE d.up = p.upstream_provider
			      AND btrim(p.upstream_base_url) = '' AND btrim(p.chat_base_url) = '' AND btrim(p.responses_base_url) = '' AND btrim(p.anthropic_base_url) = '' AND btrim(p.gemini_base_url) = ''
			  ) u
			  WHERE p.tenant_id = $1 AND p.id = $2 AND btrim(p.models_url) = '' AND a.secret_id IS NOT NULL
			),
			native_unique AS (
			  SELECT tenant_id, secret_id, string_agg(DISTINCT raw_url COLLATE "C", E'\n' ORDER BY raw_url COLLATE "C") AS dest
			  FROM native_candidates
			  GROUP BY tenant_id, secret_id
			  HAVING count(DISTINCT provider_id) = 1 AND bool_and(upstream_provider = 'gemini') AND bool_and(all_urls_empty)
			)
			UPDATE secrets s SET bound_destination = n.dest
			FROM native_unique n
			WHERE s.tenant_id = n.tenant_id AND s.id = n.secret_id AND s.bound_destination = ''
		`, w.tenantA, provID); err != nil {
			t.Fatal(err)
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
