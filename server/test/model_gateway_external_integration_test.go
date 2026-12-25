//go:build integration

package test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi/cliproxyapitest"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type externalGatewayBackend struct {
	url            string
	fail           func()
	recover        func()
	verifyRequests func(t *testing.T, inferenceKey, model string)
	afterFailover  func(t *testing.T, lp *lifecyclePlatform, h opt, inst, externalID, externalModel, inferenceKey string, setExternalURL func(string), call func(path, body, contains string))
}

type externalGatewayConnectorSpec struct {
	pluginKey             string
	nativeName            string
	externalName          string
	backendVersion        string
	inferenceBaseURL      string
	managementBaseURL     string
	modelSlug             string
	externalModel         string
	nativeKey             string
	inferenceKey          string
	managementKey         string
	instanceName          string
	externalFailStatus    string
	includeBackendTraceID bool
	externalTraceIDs      [4]string
	startBackend          func(t *testing.T, inferenceKey, managementKey, model string) externalGatewayBackend
	checkProvider         func(t *testing.T, c *client, adminToken string, h opt, nativeID string, created response)
}

func runExternalGatewayConnectorTest(t *testing.T, spec externalGatewayConnectorSpec) {
	t.Helper()
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	fixture, err := os.ReadFile("../internal/modelgateway/testdata/anthropic_messages.sse")
	if err != nil {
		t.Fatal(err)
	}
	var nativeCalls atomic.Int32
	var failNative atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		nativeCalls.Add(1)
		if r.Header.Get("X-Api-Key") != spec.nativeKey {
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
	backend := spec.startBackend(t, spec.inferenceKey, spec.managementKey, spec.externalModel)

	r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": spec.nativeName, "upstream_provider": "anthropic", "upstream_base_url": "https://upstream.example.com",
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	nativeID := r.str("id")
	r = c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/accounts",
		map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": spec.nativeKey}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	nativeAccount := r.str("id")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/models", map[string]any{
		"backend_model": "claude-backend-5", "model_slug": spec.modelSlug, "protocols": []string{"anthropic"},
	}, bearer(w.adminA), h), http.StatusCreated, "")
	enableGatewayPlugin(t, c, w.adminA, h, spec.pluginKey)
	r = c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": spec.pluginKey, "name": spec.externalName, "backend_version": spec.backendVersion, "inference_base_url": spec.inferenceBaseURL,
		"inference_api_key": spec.inferenceKey, "management_base_url": spec.managementBaseURL, "management_api_key": spec.managementKey,
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	externalID := r.str("id")
	if spec.checkProvider != nil {
		spec.checkProvider(t, c, w.adminA, h, nativeID, r)
	}
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+externalID+"/models", map[string]any{
		"backend_model": spec.externalModel, "model_slug": spec.modelSlug, "protocols": []string{"anthropic", "chat"},
	}, bearer(w.adminA), h), http.StatusCreated, "")
	r = c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "mixed", "model_slug": spec.modelSlug, "members": []any{
			map[string]any{"provider_id": externalID, "backend_model": spec.externalModel, "protocol": "anthropic"},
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
			w.tenantA, backend.url, externalID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	syncGatewayProviderSecretBindingsForTest(t, w.tenantA, nativeID)
	syncGatewayProviderSecretBindingsForTest(t, w.tenantA, externalID)

	inst := seedRunningTestInstance(t, lp, w.tenantA, w.p1, w.memberA, spec.instanceName)
	addr := freeLocalAddr(t)
	logs := &syncBuffer{}
	startTestCredentialProxy(t, addr, lp.built.CA, config.ModelGateway{
		Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute, MaxAttempts: 3, AffinityTTL: time.Hour,
	}, slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	client := enrollTestInstanceClient(t, lp, w.tenantA, inst, 0)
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
	anthropicBody := `{"model":"` + spec.modelSlug + `","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`

	call("/m/anthropic/v1/messages", anthropicBody, "message_stop")
	call("/m/chat/v1/chat/completions", `{"model":"`+spec.modelSlug+`","stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`, "[DONE]")
	backend.fail()
	call("/m/anthropic/v1/messages", anthropicBody, "message_stop")
	if nativeCalls.Load() != 1 {
		t.Fatalf("native calls %d", nativeCalls.Load())
	}
	backend.recover()
	failNative.Store(true)
	call("/m/anthropic/v1/messages", anthropicBody, "message_stop")

	backend.verifyRequests(t, spec.inferenceKey, spec.externalModel)

	attemptSelect := `SELECT concat_ws('|', attempt_no, provider_id, account_id, status, error_class, coalesce(status_code::text, '-'))
			FROM llm_attempts WHERE tenant_id = $1 AND instance_id = $2 ORDER BY started_at, attempt_no`
	if spec.includeBackendTraceID {
		attemptSelect = `SELECT concat_ws('|', attempt_no, provider_id, account_id, status, error_class, coalesce(status_code::text, '-'),
			coalesce(backend_trace_id, '-'))
			FROM llm_attempts WHERE tenant_id = $1 AND instance_id = $2 ORDER BY started_at, attempt_no`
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
		rows, err = tx.Query(ctx, attemptSelect, w.tenantA, inst)
		if err != nil {
			return err
		}
		attempts, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wantLedger := []string{
		"succeeded|none|" + externalID + "|-|" + spec.externalModel + "|complete|31|9",
		"succeeded|none|" + externalID + "|-|" + spec.externalModel + "|complete|31|9",
		"succeeded|none|" + nativeID + "|" + nativeAccount + "|claude-sonnet-4-5-20250929|complete|1203|87",
		"succeeded|none|" + externalID + "|-|" + spec.externalModel + "|complete|31|9",
	}
	wantAttempts := []string{
		"1|" + externalID + "||succeeded|none|200",
		"1|" + externalID + "||succeeded|none|200",
		"1|" + externalID + "||failed|upstream_http|" + spec.externalFailStatus,
		"2|" + nativeID + "|" + nativeAccount + "|succeeded|none|200",
		"1|" + nativeID + "|" + nativeAccount + "|failed|upstream_http|503",
		"2|" + externalID + "||succeeded|none|200",
	}
	if spec.includeBackendTraceID {
		wantAttempts[0] += "|" + spec.externalTraceIDs[0]
		wantAttempts[1] += "|" + spec.externalTraceIDs[1]
		wantAttempts[2] += "|" + spec.externalTraceIDs[2]
		wantAttempts[3] += "|-"
		wantAttempts[4] += "|-"
		wantAttempts[5] += "|" + spec.externalTraceIDs[3]
	}
	if strings.Join(ledger, "\n") != strings.Join(wantLedger, "\n") || strings.Join(attempts, "\n") != strings.Join(wantAttempts, "\n") {
		t.Fatalf("ledger:\n%s\nwant:\n%s\nattempts:\n%s\nwant:\n%s", strings.Join(ledger, "\n"), strings.Join(wantLedger, "\n"),
			strings.Join(attempts, "\n"), strings.Join(wantAttempts, "\n"))
	}

	if backend.afterFailover != nil {
		setExternalURL := func(u string) {
			t.Helper()
			if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET inference_base_url = $2, management_base_url = $2 WHERE tenant_id = $1 AND id = $3`,
					w.tenantA, u, externalID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			syncGatewayProviderSecretBindingsForTest(t, w.tenantA, externalID)
		}
		backend.afterFailover(t, lp, h, inst, externalID, spec.externalModel, spec.inferenceKey, setExternalURL, call)
	}

	var dump string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT coalesce(string_agg(e::text, E'\n'), '') || coalesce((SELECT string_agg(a::text, E'\n')
			FROM llm_attempts a WHERE a.tenant_id = $1), '') FROM llm_usage_events e WHERE tenant_id = $1`, w.tenantA).Scan(&dump)
	}); err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"SECRET_", spec.nativeKey, spec.inferenceKey, spec.managementKey, "og-ph-"} {
		if strings.Contains(logs.String(), leak) || strings.Contains(dump, leak) {
			t.Fatalf("%q leaked:\nlogs %s\nledger %s", leak, logs.String(), dump)
		}
	}
	if !strings.Contains(replies[0], "SECRET_ANSWER_TEXT") {
		t.Fatal("the reply must reach the instance")
	}
}

func TestModelGatewayExternalConnector(t *testing.T) {
	runExternalGatewayConnectorTest(t, externalGatewayConnectorSpec{
		pluginKey:          "cliproxyapi",
		nativeName:         "native-ext",
		externalName:       "cpa",
		backendVersion:     "v8.0.36",
		inferenceBaseURL:   "https://cpa.example.com",
		managementBaseURL:  "https://cpa.example.com",
		modelSlug:          "ext-slug",
		externalModel:      "cpa-claude",
		nativeKey:          "sk-ant-EXT-SECRET-NATIVE",
		inferenceKey:       "sk-cpa-EXT-SECRET-INFERENCE",
		managementKey:      "cpa-mgmt-EXT-SECRET-MANAGEMENT",
		instanceName:       "mg-ext",
		externalFailStatus: "500",
		checkProvider: func(t *testing.T, c *client, adminToken string, h opt, nativeID string, created response) {
			if created.str("conversion") != "opengent" {
				t.Fatalf("default conversion %v", created.body)
			}
			expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+nativeID, map[string]any{"conversion": "backend"}, bearer(adminToken), h),
				http.StatusBadRequest, "INVALID_ARGUMENT")
		},
		startBackend: func(t *testing.T, inferenceKey, managementKey, cpaModel string) externalGatewayBackend {
			cpa := cliproxyapitest.New(t, cliproxyapitest.Options{InferenceKeys: []string{inferenceKey}, ManagementKey: managementKey, Models: []string{cpaModel}})
			return externalGatewayBackend{
				url:     cpa.URL,
				fail:    func() { cpa.Fail(cpaModel, cliproxyapitest.NoAuthAvailable()) },
				recover: cpa.Recover,
				verifyRequests: func(t *testing.T, inferenceKey, cpaModel string) {
					reqs := cpa.Requests()
					if len(reqs) != 4 {
						t.Fatalf("CLIProxyAPI requests %d: %+v", len(reqs), reqs)
					}
					for _, r := range reqs {
						if r.Authorization != "Bearer "+inferenceKey || r.XAPIKey != "" || r.Model != cpaModel || r.Path != "/v1/messages" ||
							!strings.HasPrefix(r.RequestID, "lrq_") || !strings.HasPrefix(r.AttemptID, "lat_") || strings.Contains(r.Path, "management") {
							t.Fatalf("CLIProxyAPI saw %+v", r)
						}
					}
				},
				afterFailover: func(t *testing.T, lp *lifecyclePlatform, h opt, inst, cpaID, cpaModel, inferenceKey string, setCPAURL func(string), call func(path, body, contains string)) {
					setCPAURL("https://cpa.example.com")
					r := lp.c.do(http.MethodPatch, "/model-gateway/providers/"+cpaID, map[string]any{"conversion": "backend"}, bearer(lp.w.adminA), h)
					expect(t, r, http.StatusOK, "")
					if r.str("conversion") != "backend" {
						t.Fatalf("conversion %v", r.body)
					}
					setCPAURL(cpa.URL)
					call("/m/chat/v1/chat/completions", `{"model":"ext-slug","messages":[{"role":"user","content":"SECRET_PROMPT"}]}`, `"chat.completion"`)
					reqs := cpa.Requests()
					if last := reqs[len(reqs)-1]; len(reqs) != 5 || last.Path != "/v1/chat/completions" || last.Stream || last.Model != cpaModel ||
						last.Authorization != "Bearer "+inferenceKey || !strings.Contains(string(last.Body), `"messages"`) {
						t.Fatalf("CLIProxyAPI saw %d requests, last %+v", len(reqs), last)
					}
					ctx := context.Background()
					var lastEvent string
					if err := db.WithScopeTx(ctx, store.Scope{TenantID: lp.w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
						return tx.QueryRow(ctx, `SELECT concat_ws('|', status, coalesce(provider_id, '-'), coalesce(served_model, '-'), usage_status,
							coalesce(input_tokens::text, '-'), coalesce(output_tokens::text, '-'))
							FROM llm_usage_events WHERE tenant_id = $1 AND instance_id = $2 ORDER BY occurred_at DESC, event_id DESC LIMIT 1`,
							lp.w.tenantA, inst).Scan(&lastEvent)
					}); err != nil {
						t.Fatal(err)
					}
					if want := "succeeded|" + cpaID + "|" + cpaModel + "|complete|11|3"; lastEvent != want {
						t.Fatalf("backend conversion event %q, want %q", lastEvent, want)
					}
				},
			}
		},
	})
}
