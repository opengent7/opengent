//go:build integration

// 外部后端上报的实际费用（`用户待确认下.md` 第 202 项，D-083 / D-084：默认不入账）：租户安全策略 record_backend_cost 关闭时同步
// INVALID_STATE；开启后租户管理员同步 New API self 连接的后端记录，按后端请求 ID 对上本连接的尝试写成单独的费用口径（原始单位、换算后的
// 美元、被冲销的目录估算），重复同步不重复计算；账本（尝试、事件）与成员可见的用量不变；报表只对租户管理员（项目管理员、审计员 403，
// 其他租户 404），RLS 隔离租户；审计只有计数；周期同步默认不做，配置间隔后只同步开启了开关的租户。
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

//nolint:gosec // 测试用的假凭据
func TestModelGatewayBackendCosts(t *testing.T) {
	ctx := context.Background()
	const (
		masterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		napiKey   = "sk-napiBCOSTSECRETINFERENCE"
		selfPAT   = "nap_BCOST-SECRET-SELF42"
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
		Users:  map[int]newapitest.User{42: {Username: "og-bcost", Email: "SECRET_EMAIL@example.com", Role: 1}},
		PATs:   map[string]newapitest.PAT{selfPAT: {UserID: 42, Scopes: []string{"profile:read", "usage:read"}}},
		Logs: []newapitest.LogEntry{
			{UserID: 42, RequestID: "BC-MATCH", CreatedAt: at.Unix(), Type: 2, Model: "gpt-5", TokenName: "SECRET_TOKEN", PromptTokens: 100, CompletionTokens: 20, Quota: 60},
			{UserID: 42, RequestID: "BC-UNPRICED", CreatedAt: at.Add(time.Minute).Unix(), Type: 2, Model: "gpt-5", PromptTokens: 10, CompletionTokens: 2, Quota: 40},
			{UserID: 42, RequestID: "BC-EXTRA", CreatedAt: at.Add(2 * time.Minute).Unix(), Type: 2, Model: "gpt-5", PromptTokens: 5, CompletionTokens: 5, Quota: 9},
			{UserID: 42, RequestID: "BC-OTHERCONN", CreatedAt: at.Add(3 * time.Minute).Unix(), Type: 2, Model: "gpt-5", Quota: 7},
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
		"plugin_key": "new-api", "name": "napi-bcost", "inference_base_url": "https://napi-bcost.invalid", "inference_api_key": napiKey,
		"management_base_url": "https://napi-bcost-mgmt.invalid", "management_api_key": selfPAT, "external_scope_ref": "42", "management_scope": "self",
		"reconcile_quota_per_unit": true,
	})
	otherID := create(map[string]any{
		"plugin_key": "new-api", "name": "napi-bcost-other", "inference_base_url": "https://napi-bcost-other.invalid", "inference_api_key": napiKey,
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

	// the ledger: a priced attempt and an unpriced one on this connection, one on another connection that the backend logged
	insertAttempt := func(attemptID, provider, trace string, started time.Time, priced bool) {
		t.Helper()
		requestID := "lrq_" + attemptID
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			finished := started.Add(2 * time.Second)
			if _, err := tx.Exec(ctx, `INSERT INTO llm_attempts (attempt_id, tenant_id, request_id, attempt_no, project_id, user_id, instance_id,
				caller_kind, target_scope, route_group_id, revision_id, provider_id, account_id, requested_model, status, error_class, status_code,
				latency_ms, started_at, finished_at, backend_trace_id)
				VALUES ($1, $2, $3, 1, $4, 'usr_x', 'ins_x', 'instance', 'tenant', 'mrg_x', 'mrr_x', $5, '', 'gpt-5', 'succeeded', 'none', 200, 2000, $6, $7, $8)`,
				attemptID, w.tenantA, requestID, w.p1, provider, started, finished, trace); err != nil {
				return err
			}
			costStatus, amount, currency := "unpriced", any(nil), any(nil)
			if priced {
				costStatus, amount, currency = "estimated", "0.01", "USD"
			}
			_, err := tx.Exec(ctx, `INSERT INTO llm_usage_events (event_id, event_kind, request_id, attempt_id, tenant_id, project_id, user_id,
				instance_id, caller_kind, target_scope, provider_id, requested_model, input_tokens, output_tokens, usage_status, status, error_class,
				method, protocol_path, status_code, latency_ms, bytes_in, bytes_out, client_aborted, occurred_at, cost_status, cost_amount, cost_currency)
				VALUES ($1, 'request_terminal', $1, $2, $3, $4, 'usr_x', 'ins_x', 'instance', 'tenant', $5, 'gpt-5', 10, 2, 'complete',
				'succeeded', 'none', 'POST', 'chat_completions', 200, 2000, 10, 10, false, $6, $7, $8::numeric, $9)`,
				requestID, attemptID, w.tenantA, w.p1, provider, finished, costStatus, amount, currency)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	insertAttempt("lat_bcost1", selfID, "BC-MATCH", at.Add(-2*time.Second), true)
	insertAttempt("lat_bcost2", selfID, "BC-UNPRICED", at.Add(time.Minute-2*time.Second), false)
	insertAttempt("lat_bcost3", otherID, "BC-OTHERCONN", at.Add(3*time.Minute-time.Second), true)
	ledgerSnapshot := func() string {
		t.Helper()
		var s string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT coalesce(string_agg(a::text, '|' ORDER BY attempt_id), '') || '#' ||
				(SELECT coalesce(string_agg(e::text, '|' ORDER BY event_id), '') FROM llm_usage_events e) || '#' ||
				(SELECT coalesce(string_agg(h::text, '|' ORDER BY id), '') FROM llm_usage_hourly h) FROM llm_attempts a`).Scan(&s)
		}); err != nil {
			t.Fatal(err)
		}
		return s
	}
	snapshot := ledgerSnapshot()
	day := now.Format(time.DateOnly)
	requestsPath := "/usage/llm/requests?from=" + at.Format(time.DateOnly) + "&to=" + day + "&tz=UTC"
	visible := func(token string) string {
		t.Helper()
		r := c.do(http.MethodGet, requestsPath, nil, bearer(token), hA)
		expect(t, r, http.StatusOK, "")
		return r.raw()
	}
	adminRequests := visible(w.adminA)
	syncPath := "/model-gateway/providers/" + selfID + ":sync-backend-costs"
	syncBody := map[string]any{"from": at.Format(time.DateOnly), "to": day}
	listPath := "/usage/llm/backend-costs?from=" + at.Format(time.DateOnly) + "&to=" + day

	// 1. the default: off — no sync, nothing recorded, nothing read from the backend
	calls := len(napi.Requests())
	r = keep(c.do(http.MethodPost, syncPath, syncBody, bearer(w.adminA), hA))
	expect(t, r, http.StatusConflict, "INVALID_STATE")
	if reason, _ := r.body["error"].(map[string]any)["details"].(map[string]any)["reason"].(string); reason != "record_backend_cost_disabled" {
		t.Fatalf("disabled reason: %s", r.raw())
	}
	if len(napi.Requests()) != calls {
		t.Fatal("a disabled sync reached the backend")
	}
	r = keep(c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.adminA)))
	if r.body["security_policy"].(map[string]any)["record_backend_cost"] != false {
		t.Fatalf("default policy: %s", r.raw())
	}

	// 2. the switch: tenant admin only, audited
	setPolicy := func(token, slug string, on bool) response {
		return c.do(http.MethodPut, "/tenants/"+slug+"/security-policy", map[string]any{
			"min_sandbox_level": "standard", "allow_member_capabilities": true, "record_backend_cost": on,
		}, bearer(token))
	}
	expect(t, setPolicy(w.memberA, w.slugA, true), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, setPolicy(w.adminA, w.slugB, true), http.StatusNotFound, "NOT_FOUND")
	r = setPolicy(w.adminA, w.slugA, true)
	expect(t, r, http.StatusOK, "")
	if r.body["security_policy"].(map[string]any)["record_backend_cost"] != true {
		t.Fatalf("policy: %s", r.raw())
	}
	if auditParamsContaining(t, `"record_backend_cost": true`) == 0 {
		t.Fatal("the switch change must be audited")
	}

	// 3. sync: two of this connection's attempts matched (quota points with the converted dollars), the backend's extra
	// record and the other connection's request are not recorded
	expect(t, keep(c.do(http.MethodPost, syncPath, syncBody, bearer(w.memberA), hA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, keep(c.do(http.MethodPost, syncPath, syncBody, bearer(w.memberB), hA)), http.StatusNotFound, "NOT_FOUND")
	expect(t, keep(c.do(http.MethodPost, syncPath, syncBody, bearer(w.adminA), hB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, keep(c.do(http.MethodPost, syncPath, map[string]any{"from": now.AddDate(0, 0, -40).Format(time.DateOnly)}, bearer(w.adminA), hA)),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	for range 2 { // again: the same rows are updated, not added
		r = keep(c.do(http.MethodPost, syncPath, syncBody, bearer(w.adminA), hA))
		expect(t, r, http.StatusOK, "")
		if r.body["ok"] != true || r.str("unit") != "quota_points" || r.body["backend_records"] != 4.0 || r.body["recorded"] != 2.0 ||
			r.body["unmatched"] != 2.0 {
			t.Fatalf("sync %s", r.raw())
		}
	}
	rows := func(tenant string) int {
		t.Helper()
		var n int
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenant}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM llm_backend_costs`).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := rows(w.tenantA); n != 2 {
		t.Fatalf("backend cost rows: %d, want 2 (no double counting)", n)
	}
	if n := rows(w.tenantB); n != 0 {
		t.Fatalf("tenant B sees %d backend cost rows through RLS", n)
	}
	var unscoped int
	if err := db.WithScopeTx(ctx, store.Scope{}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM llm_backend_costs`).Scan(&unscoped)
	}); err != nil || unscoped != 0 {
		t.Fatalf("without a scope the rows must be invisible: %d %v", unscoped, err)
	}

	// 4. the ledger and what members and project admins see do not change
	if ledgerSnapshot() != snapshot {
		t.Fatal("the backend cost sync changed the ledger")
	}
	if got := visible(w.adminA); got != adminRequests {
		t.Fatalf("request details changed:\n%s\n%s", adminRequests, got)
	}
	for _, s := range []string{"backend", "BC-MATCH", "reversed"} {
		if strings.Contains(adminRequests, s) {
			t.Fatalf("%q in the request details", s)
		}
	}

	// 5. the report: tenant admins only
	r = keep(c.do(http.MethodGet, listPath, nil, bearer(w.adminA), hA))
	expect(t, r, http.StatusOK, "")
	totals := r.body["totals"].([]any)
	if len(totals) != 1 {
		t.Fatalf("totals %s", r.raw())
	}
	tot := totals[0].(map[string]any)
	if tot["provider_id"] != selfID || tot["provider_name"] != "napi-bcost" || tot["unit"] != "quota_points" || tot["record_count"] != 2.0 ||
		tot["actual_cost"] != "100" || tot["actual_usd"] != "0.0002" || tot["reversed_estimate_usd"] != "0.01" || tot["standard_cost"] != nil {
		t.Fatalf("total %v", tot)
	}
	items := r.body["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("items %s", r.raw())
	}
	byTrace := map[string]map[string]any{}
	for _, it := range items {
		m := it.(map[string]any)
		byTrace[m["backend_request_id"].(string)] = m
	}
	if m := byTrace["BC-MATCH"]; m == nil || m["attempt_id"] != "lat_bcost1" || m["request_id"] != "lrq_lat_bcost1" || m["actual_cost"] != "60" ||
		m["actual_usd"] != "0.00012" || m["quota_per_unit"] != "500000" || m["estimate_reversed"] != true || m["reversed_estimate_usd"] != "0.01" ||
		m["currency"] != nil {
		t.Fatalf("matched %v", m)
	}
	if m := byTrace["BC-UNPRICED"]; m == nil || m["estimate_reversed"] != false || m["reversed_estimate_usd"] != nil || m["actual_cost"] != "40" {
		t.Fatalf("unpriced %v", m)
	}
	for _, s := range []string{"usr_x", "ins_x", w.p1} {
		if strings.Contains(r.raw(), s) {
			t.Fatalf("member identity %q in the backend cost report", s)
		}
	}
	page := keep(c.do(http.MethodGet, listPath+"&page_size=1", nil, bearer(w.adminA), hA))
	expect(t, page, http.StatusOK, "")
	next := page.str("next_page_token")
	if len(page.body["items"].([]any)) != 1 || next == "" {
		t.Fatalf("first page %s", page.raw())
	}
	page = keep(c.do(http.MethodGet, listPath+"&page_size=1&page_token="+next, nil, bearer(w.adminA), hA))
	if len(page.body["items"].([]any)) != 1 || page.body["next_page_token"] != nil {
		t.Fatalf("second page %s", page.raw())
	}
	r = keep(c.do(http.MethodGet, listPath+"&provider_id="+otherID, nil, bearer(w.adminA), hA))
	if len(r.body["items"].([]any)) != 0 || len(r.body["totals"].([]any)) != 0 {
		t.Fatalf("provider filter %s", r.raw())
	}
	// memberA is the project admin of p2 (and a member of p1); the auditor reads usage tenant-wide — neither sees backend costs
	expect(t, c.do(http.MethodGet, listPath, nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, listPath, nil, bearer(w.auditorA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, listPath, nil, bearer(w.memberB), hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, listPath, nil, bearer(w.adminA), hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/usage/llm/backend-costs?from="+now.AddDate(0, 0, -40).Format(time.DateOnly), nil, bearer(w.adminA), hA),
		http.StatusBadRequest, "INVALID_ARGUMENT")

	// 6. audit: counts only; nothing sensitive anywhere
	var params string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT params_digest::text FROM audit_logs WHERE tenant_id = $1 AND action = 'syncModelGatewayProviderBackendCosts'
			AND resource_id = $2 ORDER BY created_at DESC LIMIT 1`, w.tenantA, selfID).Scan(&params)
	}); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{`"recorded": 2`, `"unmatched": 2`, `"ok": true`} {
		if !strings.Contains(params, s) {
			t.Fatalf("audit params %s lack %s", params, s)
		}
	}
	for _, s := range []string{"BC-", "lat_bcost", "SECRET_", napiKey, selfPAT} {
		if n := auditParamsContaining(t, s); n != 0 {
			t.Fatalf("%q in %d audit entries", s, n)
		}
	}
	all := strings.Join(bodies, "\n") + logs.String()
	for _, s := range []string{"SECRET_", napiKey, selfPAT, "og-bcost"} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked into responses or Gateway logs", s)
		}
	}

	// 7. the periodic sync: off by default; with an interval only the switched-on tenant's due connections
	systemAudits := func() int {
		t.Helper()
		var n int
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND action = 'syncModelGatewayProviderBackendCosts'
				AND actor_type = 'system'`, w.tenantA).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	calls = len(napi.Requests())
	if err := built.ModelSync.SweepBackendCosts(ctx, now.Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if len(napi.Requests()) != calls || systemAudits() != 0 {
		t.Fatal("the periodic sync must not run without an interval")
	}
	built.ModelSync.WithBackendCostSync(time.Hour)
	if err := built.ModelSync.SweepBackendCosts(ctx, now.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if systemAudits() != 0 {
		t.Fatal("a connection synced 30 minutes ago is not due")
	}
	if err := built.ModelSync.SweepBackendCosts(ctx, now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if systemAudits() != 1 || rows(w.tenantA) != 2 {
		t.Fatalf("periodic sync: %d system audits, %d rows", systemAudits(), rows(w.tenantA))
	}

	// 8. switched off: no more syncs (manual or periodic); recorded rows stay readable until the 30-day cleanup
	expect(t, setPolicy(w.adminA, w.slugA, false), http.StatusOK, "")
	expect(t, keep(c.do(http.MethodPost, syncPath, syncBody, bearer(w.adminA), hA)), http.StatusConflict, "INVALID_STATE")
	if err := built.ModelSync.SweepBackendCosts(ctx, now.Add(10*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if systemAudits() != 1 {
		t.Fatal("the periodic sync must skip a tenant that switched off")
	}
	r = c.do(http.MethodGet, listPath, nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	if len(r.body["items"].([]any)) != 2 {
		t.Fatalf("recorded rows after switching off %s", r.raw())
	}
	built.ModelSync.WithBackendCostSync(0)
}
