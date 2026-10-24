//go:build integration

// 对账报告（plan-model-gateway-plugins.md §6.1.1，PR E.6）：New API self 级别的连接在日期范围内的后端消费日志与本租户账本中该连接的尝试
// 记录按后端请求 ID 逐条比对（一致、后端缺失、OpenGent 缺失、Token 不一致、没有请求 ID、后端没有记录的失败尝试、属于其他连接的记录）；
// 账本只读（行数与内容不变）；能力不可用时不调用 Gateway；成员 403、跨租户 404、范围不合法 400；审计只有计数；后端的敏感字段与凭据
// 不进入响应、审计、日志与数据库。
package test

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestModelGatewayReconciliation(t *testing.T) {
	ctx := context.Background()
	const (
		masterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		napiKey   = "sk-napiRECONSECRETINFERENCE"
		selfPAT   = "nap_RECON-SECRET-SELF42"
	)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	credAddr := lis.Addr().String()
	_ = lis.Close()
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = masterKey
		cfg.ModelGateway.Enabled = true
		cfg.Tunnel.CredentialAddr = credAddr
	})
	w := setupWorld(t, c)
	hA, hB := tenantHeader(w.slugA), tenantHeader(w.slugB)
	now := time.Now().UTC()
	at := now.Add(-time.Hour)
	napi := newapitest.New(t, newapitest.Options{
		Tokens: []string{napiKey},
		Users:  map[int]newapitest.User{42: {Username: "og-recon", Email: "SECRET_EMAIL@example.com", Role: 1}},
		PATs:   map[string]newapitest.PAT{selfPAT: {UserID: 42, Scopes: []string{"profile:read", "usage:read"}}},
		Logs: []newapitest.LogEntry{
			{UserID: 42, RequestID: "RECON-MATCH", CreatedAt: at.Unix(), Type: 2, Model: "gpt-5", TokenName: "SECRET_TOKEN", PromptTokens: 100, CompletionTokens: 20, Quota: 60},
			{UserID: 42, RequestID: "RECON-TOKENS", CreatedAt: at.Add(time.Minute).Unix(), Type: 2, Model: "gpt-5", PromptTokens: 100, CompletionTokens: 21, Quota: 61},
			{UserID: 42, RequestID: "RECON-EXTRA", CreatedAt: at.Add(2 * time.Minute).Unix(), Type: 2, Model: "gpt-5", PromptTokens: 5, CompletionTokens: 5, Quota: 9},
			{UserID: 42, RequestID: "RECON-OTHERCONN", CreatedAt: at.Add(3 * time.Minute).Unix(), Type: 2, Model: "gpt-5"},
		},
	})
	enableGatewayPlugin(t, c, w.adminA, hA, "new-api")
	logs := &syncBuffer{}
	stop, _, err := app.ServeCredentials(&config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: credAddr, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: masterKey},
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
	var bodies []string
	keep := func(r response) response { bodies = append(bodies, r.raw()); return r }
	create := func(body map[string]any) string {
		t.Helper()
		r := keep(c.do(http.MethodPost, "/model-gateway/providers", body, bearer(w.adminA), hA))
		expect(t, r, http.StatusCreated, "")
		return r.str("id")
	}
	selfID := create(map[string]any{
		"plugin_key": "new-api", "name": "napi-recon", "inference_base_url": "https://napi-recon.invalid", "inference_api_key": napiKey,
		"management_base_url": "https://napi-recon-mgmt.invalid", "management_api_key": selfPAT, "external_scope_ref": "42", "management_scope": "self",
	})
	plainID := create(map[string]any{
		"plugin_key": "new-api", "name": "napi-plain", "inference_base_url": "https://napi-plain.invalid", "inference_api_key": napiKey,
	})
	otherID := create(map[string]any{
		"plugin_key": "new-api", "name": "napi-other", "inference_base_url": "https://napi-other.invalid", "inference_api_key": napiKey,
	})
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET management_base_url = $3, inference_base_url = $4 WHERE tenant_id = $1 AND id = $2`,
			w.tenantA, selfID, napi.URL, napi.URL+"/v1")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r := keep(c.do(http.MethodPost, "/model-gateway/providers/"+selfID+":check-management", nil, bearer(w.adminA), hA))
	expect(t, r, http.StatusOK, "")
	if r.str("management_result") != "ok" {
		t.Fatalf("probe %s", r.raw())
	}

	// the ledger: four attempts of this connection (matched, token mismatch, missing on the backend, a failed one the
	// backend never billed, one without a trace ID) and one of another connection whose request the backend logged
	insertAttempt := func(attemptID, provider, trace, status string, started time.Time, in, out *int64) {
		t.Helper()
		requestID := "lrq_" + attemptID
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			finished := started.Add(2 * time.Second)
			errorClass := "none"
			if status != "succeeded" {
				errorClass = "upstream_http"
			}
			var traceArg any
			if trace != "" {
				traceArg = trace
			}
			if _, err := tx.Exec(ctx, `INSERT INTO llm_attempts (attempt_id, tenant_id, request_id, attempt_no, project_id, user_id, instance_id,
				caller_kind, target_scope, route_group_id, revision_id, provider_id, account_id, requested_model, status, error_class, status_code,
				latency_ms, started_at, finished_at, backend_trace_id)
				VALUES ($1, $2, $3, 1, 'prj_x', 'usr_x', 'ins_x', 'instance', 'tenant', 'mrg_x', 'mrr_x', $4, '', 'gpt-5', $5, $6, 200, 2000, $7, $8, $9)`,
				attemptID, w.tenantA, requestID, provider, status, errorClass, started, finished, traceArg); err != nil {
				return err
			}
			if status != "succeeded" {
				return nil
			}
			_, err := tx.Exec(ctx, `INSERT INTO llm_usage_events (event_id, event_kind, request_id, attempt_id, tenant_id, project_id, user_id,
				instance_id, caller_kind, target_scope, provider_id, requested_model, input_tokens, output_tokens, usage_status, status, error_class,
				method, protocol_path, status_code, latency_ms, bytes_in, bytes_out, client_aborted, occurred_at, cost_status, cost_amount, cost_currency)
				VALUES ($1, 'request_terminal', $1, $2, $3, 'prj_x', 'usr_x', 'ins_x', 'instance', 'tenant', $4, 'gpt-5', $5, $6, 'complete',
				'succeeded', 'none', 'POST', 'chat_completions', 200, 2000, 10, 10, false, $7, 'estimated', 0.01, 'USD')`,
				requestID, attemptID, w.tenantA, provider, in, out, finished)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	n := func(v int64) *int64 { return &v }
	insertAttempt("lat_recon1", selfID, "RECON-MATCH", "succeeded", at.Add(-2*time.Second), n(100), n(20))
	insertAttempt("lat_recon2", selfID, "RECON-TOKENS", "succeeded", at.Add(time.Minute-2*time.Second), n(100), n(20))
	insertAttempt("lat_recon3", selfID, "RECON-GONE", "succeeded", at.Add(-10*time.Minute), n(1), n(1))
	insertAttempt("lat_recon4", selfID, "RECON-FAILED", "failed", at.Add(-11*time.Minute), nil, nil)
	insertAttempt("lat_recon5", selfID, "", "failed", at.Add(-12*time.Minute), nil, nil)
	insertAttempt("lat_recon6", otherID, "RECON-OTHERCONN", "succeeded", at.Add(3*time.Minute-time.Second), n(0), n(0))
	ledgerBefore := llmLedgerRows(t, w.tenantA)
	ledgerSnapshot := func() string {
		t.Helper()
		var s string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT coalesce(string_agg(a::text, '|' ORDER BY attempt_id), '') || '#' ||
				(SELECT coalesce(string_agg(e::text, '|' ORDER BY event_id), '') FROM llm_usage_events e) FROM llm_attempts a`).Scan(&s)
		}); err != nil {
			t.Fatal(err)
		}
		return s
	}
	snapshot := ledgerSnapshot()

	// 1. the report
	path := "/model-gateway/providers/" + selfID + "/reconciliation?from=" + at.Add(-12*time.Minute).Format(time.DateOnly) + "&to=" + now.Format(time.DateOnly)
	r = keep(c.do(http.MethodGet, path, nil, bearer(w.adminA), hA))
	expect(t, r, http.StatusOK, "")
	rep, _ := r.body["report"].(map[string]any)
	if r.body["ok"] != true || rep == nil || rep["unit"] != "quota_points" || rep["cost_compared"] != false || rep["source"] != "backend_reported" {
		t.Fatalf("report %s", r.raw())
	}
	counts := rep["counts"].(map[string]any)
	want := map[string]float64{
		"ledger_attempts": 5, "backend_records": 4, "matched": 1, "token_mismatch": 1, "missing_on_backend": 1, "missing_in_opengent": 1,
		"untraced": 1, "not_billed": 1, "not_compared": 1, "cost_mismatch": 0,
	}
	for k, v := range want {
		if counts[k] != v {
			t.Fatalf("count %s = %v, want %v: %s", k, counts[k], v, r.raw())
		}
	}
	diffs := map[string]map[string]any{}
	for _, d := range rep["differences"].([]any) {
		m := d.(map[string]any)
		diffs[m["kind"].(string)] = m
	}
	if d := diffs["missing_on_backend"]; d == nil || d["backend_request_id"] != "RECON-GONE" || d["attempt_id"] != "lat_recon3" || d["request_id"] != "lrq_lat_recon3" {
		t.Fatalf("missing on backend %v", d)
	}
	if d := diffs["missing_in_opengent"]; d == nil || d["backend_request_id"] != "RECON-EXTRA" || d["attempt_id"] != nil ||
		d["backend"].(map[string]any)["actual_cost"] != "9" {
		t.Fatalf("missing in OpenGent %v", d)
	}
	if d := diffs["token_mismatch"]; d == nil || d["ledger"].(map[string]any)["output_tokens"] != 20.0 || d["backend"].(map[string]any)["output_tokens"] != 21.0 {
		t.Fatalf("token mismatch %v", d)
	}
	for _, s := range []string{"usr_x", "prj_x", "ins_x"} {
		if strings.Contains(r.raw(), s) {
			t.Fatalf("member identity %q in the report", s)
		}
	}
	// 2. read only: the ledger is unchanged
	if after := llmLedgerRows(t, w.tenantA); after != ledgerBefore || ledgerSnapshot() != snapshot {
		t.Fatalf("the reconciliation changed the ledger (%d → %d rows)", ledgerBefore, after)
	}
	for _, req := range napi.ManagementRequests() {
		if req.Method != http.MethodGet && (req.Method != http.MethodPost || req.Path != "/api/token/0/key") {
			t.Fatalf("New API saw a write: %+v", req)
		}
	}

	// 3. a connection without the self tier: no Gateway call; invalid ranges; roles and tenants
	calls := len(napi.Requests())
	r = keep(c.do(http.MethodGet, "/model-gateway/providers/"+plainID+"/reconciliation", nil, bearer(w.adminA), hA))
	expect(t, r, http.StatusOK, "")
	if r.body["ok"] != false || r.str("error_class") != "management_not_configured" || r.body["report"] != nil {
		t.Fatalf("no self tier %s", r.raw())
	}
	if len(napi.Requests()) != calls {
		t.Fatal("an unavailable reconciliation reached the backend")
	}
	tooOld := now.AddDate(0, 0, -40).Format(time.DateOnly)
	for _, q := range []string{"?from=" + tooOld, "?from=" + now.AddDate(0, 0, -8).Format(time.DateOnly), "?to=" + now.AddDate(0, 0, 1).Format(time.DateOnly)} {
		expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+selfID+"/reconciliation"+q, nil, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	}
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+selfID+"/reconciliation", nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+selfID+"/reconciliation", nil, bearer(w.memberB), hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+selfID+"/reconciliation", nil, bearer(w.adminA), hB), http.StatusNotFound, "NOT_FOUND")

	// 4. audit: counts and classes only; nothing sensitive anywhere
	var params string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT params_digest::text FROM audit_logs WHERE tenant_id = $1 AND action = 'getModelGatewayProviderReconciliation'
			AND resource_id = $2 ORDER BY created_at DESC LIMIT 1`, w.tenantA, selfID).Scan(&params)
	}); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{`"matched": 1`, `"missing_in_opengent": 1`, `"ok": true`} {
		if !strings.Contains(params, s) {
			t.Fatalf("audit params %s lack %s", params, s)
		}
	}
	for _, s := range []string{"RECON-", "gpt-5", "lat_recon", "SECRET_", napiKey, selfPAT} {
		if n := auditParamsContaining(t, s); n != 0 {
			t.Fatalf("%q in %d audit entries", s, n)
		}
	}
	all := strings.Join(bodies, "\n") + logs.String()
	for _, s := range []string{"SECRET_", napiKey, selfPAT, "og-recon"} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked into responses or Gateway logs", s)
		}
	}
	// the connection view shows its (test-rewritten) address; the Gateway logs never do
	if strings.Contains(logs.String(), napi.URL) {
		t.Fatal("the backend address leaked into the Gateway logs")
	}
	if n := databaseRowsContaining(t, w.tenantA, "SECRET_"); n != 0 {
		t.Fatalf("a backend marker reached %d database rows", n)
	}
}
