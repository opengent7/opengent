//go:build integration

package test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/realupstreamtest"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type realBackend struct {
	plugin, version, url, key, model string
}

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
		syncGatewayProviderSecretBindingsForTest(t, w.tenantA, id)
	}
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

	inst := seedRunningTestInstance(t, lp, w.tenantA, w.p1, w.memberA, "mg-real")
	addr := freeLocalAddr(t)
	logs := &syncBuffer{}
	startTestCredentialProxy(t, addr, lp.built.CA, config.ModelGateway{
		Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute, MaxAttempts: 3, AffinityTTL: time.Hour,
	}, slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	client := enrollTestInstanceClient(t, lp, w.tenantA, inst, 3*time.Minute)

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
							tailOf(string(raw), 400))
					}
					t.Logf("RESULT %s host /m/ %s conversion=%s client=%s stream=%v status=%d", verdict, b.plugin, conv, proto, stream, resp.StatusCode)
				}
			}
		}
	}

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

	dump, read, tableCount := dumpPublicTables(ctx, t)
	all := logs.String() + dump
	for _, m := range append(realupstreamtest.Markers, "og-ph-placeholder") {
		if strings.Contains(all, m) {
			t.Errorf("%q reached the gateway logs or the database", m)
		}
	}
	if realupstreamtest.LeaksSecret(all) {
		t.Error("a key reached the gateway logs or the database")
	}
	t.Logf("checked %d gateway log bytes and %d of %d tables (%d bytes): no content marker, no key", len(logs.String()), read, tableCount, len(dump))
}
