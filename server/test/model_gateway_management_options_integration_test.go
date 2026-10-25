//go:build integration

// 外部连接管理通道的连接选项（产品负责人 2026-10-25 确认第 179、180、182、186 项，D-083：确认的做法为默认、另一种做法做成开关），经 New API
// 假后端（self 级别，PAT 勾了 api_key:reveal）：
//   - 选项的默认值是原有行为，修改写审计；对账的两项只用于 New API；成员 403、跨租户 404。
//   - 第 179 项：对账按后端报告的 QuotaPerUnit 换算额度点数并按 1% 规则比较费用；后端没有报告时注明并跳过。
//   - 第 180 项：对账只读连接当前推理令牌的记录，同一后端用户其他令牌的请求不再是 OpenGent 缺失，报告注明轮换前的旧令牌。
//   - 第 182 项：第一次托管轮换保留管理员原有的令牌（警告 original_key_kept）。
//   - 第 186 项：删除连接默认不写后端；delete_managed_keys=true 时尽力删除 OpenGent 新建的令牌（不碰原有的与未登记的令牌），版本不符时
//     不写入但照常删除连接，结果在响应与审计中；连接不具备 tokens.issue 时 409。
package test

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"slices"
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

func TestModelGatewayManagementOptions(t *testing.T) {
	ctx := context.Background()
	const (
		masterKey   = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		pat         = "nap_OPTS-SECRET-PAT"
		reconKey    = "napiOPTSRECON000000000000000000000000000000SECRET"
		keepKey     = "napiOPTSKEEP0000000000000000000000000000000SECRET"
		defaultKey  = "napiOPTSDEFAULT00000000000000000000000000000SECRT"
		mismatchKey = "napiOPTSMISMATCH0000000000000000000000000000SECRT"
		otherKey    = "napiOPTSOTHER00000000000000000000000000000000SECR"
		disabledKey = "napiOPTSDISABLED00000000000000000000000000000SECRT"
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
	napiOpts := newapitest.Options{
		Users: map[int]newapitest.User{42: {Username: "og-opts", Role: 1}},
		PATs: map[string]newapitest.PAT{pat: {UserID: 42, Scopes: []string{
			"profile:read", "usage:read", "api_key:read", "api_key:write", "api_key:reveal",
		}}},
		TokenRecords: []newapitest.TokenRecord{
			{ID: 3, UserID: 42, Name: "og-opts-recon", Key: reconKey, Group: "default", Unlimited: true, ExpiredTime: -1},
			{ID: 5, UserID: 42, Name: "admin-other", Key: otherKey, Group: "default", Unlimited: true, ExpiredTime: -1},
			{ID: 6, UserID: 42, Name: "og-opts-keep", Key: keepKey, Group: "default", Unlimited: true, ExpiredTime: -1},
			{ID: 7, UserID: 42, Name: "og-opts-default", Key: defaultKey, Group: "default", Unlimited: true, ExpiredTime: -1},
			{ID: 8, UserID: 42, Name: "og-opts-mismatch", Key: mismatchKey, Group: "default", Unlimited: true, ExpiredTime: -1},
			{ID: 9, UserID: 42, Name: "og-opts-disabled", Key: disabledKey, Group: "default", Unlimited: true, ExpiredTime: -1},
		},
		Logs: []newapitest.LogEntry{
			{UserID: 42, RequestID: "OPTS-MATCH", CreatedAt: at.Unix(), Type: 2, Model: "gpt-5", TokenName: "og-opts-recon", PromptTokens: 100, CompletionTokens: 20, Quota: 5000},
			{UserID: 42, RequestID: "OPTS-COST", CreatedAt: at.Add(time.Minute).Unix(), Type: 2, Model: "gpt-5", TokenName: "og-opts-recon", PromptTokens: 100, CompletionTokens: 20, Quota: 6000},
			{UserID: 42, RequestID: "OPTS-OTHERTOKEN", CreatedAt: at.Add(2 * time.Minute).Unix(), Type: 2, Model: "gpt-5", TokenName: "admin-other", PromptTokens: 1, CompletionTokens: 1, Quota: 1},
		},
	}
	napi := newapitest.New(t, napiOpts)
	noQPUOpts := napiOpts
	noQPUOpts.QuotaPerUnit = "omit"
	noQPU := newapitest.New(t, noQPUOpts)
	for _, k := range []string{"new-api", "sub2api"} {
		enableGatewayPlugin(t, c, w.adminA, hA, k)
	}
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
	uniq := strings.ReplaceAll(strings.ToLower(time.Now().UTC().Format("150405.000000")), ".", "")
	setURLs := func(id, management, inference string) {
		t.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET management_base_url = CASE WHEN management_base_url = '' THEN '' ELSE $3 END,
				inference_base_url = $4 WHERE tenant_id = $1 AND id = $2`, w.tenantA, id, management, inference)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	// the connections are saved with public addresses and pointed at the fakes (on loopback, which a save refuses)
	// behind the API's back; a later save puts the saved addresses back for its duration
	saved, fakeURL := map[string][2]string{}, map[string]string{}
	pointAt := func(id, url string) {
		t.Helper()
		var m, i string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT management_base_url, inference_base_url FROM model_gateway_providers WHERE tenant_id = $1 AND id = $2`,
				w.tenantA, id).Scan(&m, &i)
		}); err != nil {
			t.Fatal(err)
		}
		saved[id], fakeURL[id] = [2]string{m, i}, url
		setURLs(id, url, url+"/v1")
	}
	// a self-tier New API connection on the fake with the given inference token
	selfConn := func(name, key, url string, extra map[string]any) string {
		t.Helper()
		body := map[string]any{
			"plugin_key": "new-api", "name": name, "inference_base_url": "https://" + name + "-" + uniq + ".invalid", "inference_api_key": "sk-" + key,
			"management_base_url": "https://" + name + "-m-" + uniq + ".invalid", "management_api_key": pat, "external_scope_ref": "42",
			"management_scope": "self",
		}
		for k, v := range extra {
			body[k] = v
		}
		r := keep(c.do(http.MethodPost, "/model-gateway/providers", body, bearer(w.adminA), hA))
		expect(t, r, http.StatusCreated, "")
		id := r.str("id")
		pointAt(id, url)
		r = keep(c.do(http.MethodPost, "/model-gateway/providers/"+id+":check-management", nil, bearer(w.adminA), hA))
		expect(t, r, http.StatusOK, "")
		if r.str("management_result") != "ok" {
			t.Fatalf("probe %s", r.raw())
		}
		return id
	}
	patch := func(id string, body map[string]any, token string, h opt) response {
		t.Helper()
		if u, ok := saved[id]; ok {
			setURLs(id, u[0], u[1])
			defer setURLs(id, fakeURL[id], fakeURL[id]+"/v1")
		}
		return keep(c.do(http.MethodPatch, "/model-gateway/providers/"+id, body, bearer(token), h))
	}

	// 1. the options: defaults, validation, roles and tenants, audit
	reconID := selfConn("opts-recon", reconKey, napi.URL, nil)
	r := keep(c.do(http.MethodGet, "/model-gateway/providers/"+reconID, nil, bearer(w.adminA), hA))
	if r.body["reconcile_quota_per_unit"] != false || r.str("reconcile_scope") != "backend_user" || r.body["rotation_delete_original_key"] != true {
		t.Fatalf("defaults %s", r.raw())
	}
	s2a := keep(c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "sub2api", "name": "opts-s2a", "inference_base_url": "https://opts-s2a-" + uniq + ".invalid", "inference_api_key": "sk-x",
	}, bearer(w.adminA), hA))
	expect(t, s2a, http.StatusCreated, "")
	s2aID := s2a.str("id")
	for _, body := range []map[string]any{{"reconcile_scope": "current_token"}, {"reconcile_quota_per_unit": true}} {
		expect(t, patch(s2aID, body, w.adminA, hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	}
	expect(t, patch(s2aID, map[string]any{"rotation_delete_original_key": false}, w.adminA, hA), http.StatusOK, "")
	expect(t, patch(reconID, map[string]any{"reconcile_scope": "everything"}, w.adminA, hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, patch(reconID, map[string]any{"reconcile_quota_per_unit": true}, w.memberA, hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, patch(reconID, map[string]any{"reconcile_quota_per_unit": true}, w.memberB, hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, patch(reconID, map[string]any{"reconcile_quota_per_unit": true}, w.adminA, hB), http.StatusNotFound, "NOT_FOUND")

	// the ledger: two attempts of the reconciled connection, each estimated at 0.01 USD
	insertAttempt := func(attemptID, provider, trace string, started time.Time) {
		t.Helper()
		requestID := "lrq_" + attemptID
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			finished := started.Add(2 * time.Second)
			if _, err := tx.Exec(ctx, `INSERT INTO llm_attempts (attempt_id, tenant_id, request_id, attempt_no, project_id, user_id, instance_id,
				caller_kind, target_scope, route_group_id, revision_id, provider_id, account_id, requested_model, status, error_class, status_code,
				latency_ms, started_at, finished_at, backend_trace_id)
				VALUES ($1, $2, $3, 1, 'prj_x', 'usr_x', 'ins_x', 'instance', 'tenant', 'mrg_x', 'mrr_x', $4, '', 'gpt-5', 'succeeded', 'none', 200,
				2000, $5, $6, $7)`, attemptID, w.tenantA, requestID, provider, started, finished, trace); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO llm_usage_events (event_id, event_kind, request_id, attempt_id, tenant_id, project_id, user_id,
				instance_id, caller_kind, target_scope, provider_id, requested_model, input_tokens, output_tokens, usage_status, status, error_class,
				method, protocol_path, status_code, latency_ms, bytes_in, bytes_out, client_aborted, occurred_at, cost_status, cost_amount, cost_currency)
				VALUES ($1, 'request_terminal', $1, $2, $3, 'prj_x', 'usr_x', 'ins_x', 'instance', 'tenant', $4, 'gpt-5', 100, 20, 'complete',
				'succeeded', 'none', 'POST', 'chat_completions', 200, 2000, 10, 10, false, $5, 'estimated', 0.01, 'USD')`,
				requestID, attemptID, w.tenantA, provider, finished)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	insertAttempt("lat_opts1", reconID, "OPTS-MATCH", at.Add(-2*time.Second))
	insertAttempt("lat_opts2", reconID, "OPTS-COST", at.Add(time.Minute-2*time.Second))
	report := func(id string) (map[string]any, map[string]any) {
		t.Helper()
		r := keep(c.do(http.MethodGet, "/model-gateway/providers/"+id+"/reconciliation?from="+at.Add(-time.Minute).Format(time.DateOnly)+"&to="+
			now.Format(time.DateOnly), nil, bearer(w.adminA), hA))
		expect(t, r, http.StatusOK, "")
		rep, _ := r.body["report"].(map[string]any)
		if r.body["ok"] != true || rep == nil {
			t.Fatalf("report %s", r.raw())
		}
		return rep, rep["counts"].(map[string]any)
	}
	notes := func(rep map[string]any) []string {
		var out []string
		if ns, ok := rep["notes"].([]any); ok {
			for _, n := range ns {
				out = append(out, n.(string))
			}
		}
		return out
	}

	// 2. default: the whole backend user, no cost comparison
	rep, counts := report(reconID)
	if rep["cost_compared"] != false || rep["reconcile_scope"] != "backend_user" || rep["quota_per_unit"] != nil || len(notes(rep)) != 0 ||
		counts["matched"] != 2.0 || counts["cost_mismatch"] != 0.0 || counts["missing_in_opengent"] != 1.0 {
		t.Fatalf("default report %v", rep)
	}
	for _, req := range napi.ManagementRequests() {
		if req.Path == "/api/status" || strings.Contains(req.Query, "token_name") {
			t.Fatalf("the default reconciliation read %s %s", req.Path, req.Query)
		}
	}

	// 3. item 179: costs converted with QuotaPerUnit and compared
	expect(t, patch(reconID, map[string]any{"reconcile_quota_per_unit": true}, w.adminA, hA), http.StatusOK, "")
	rep, counts = report(reconID)
	if rep["cost_compared"] != true || rep["quota_per_unit"] != "500000" || counts["matched"] != 1.0 || counts["cost_mismatch"] != 1.0 ||
		counts["missing_in_opengent"] != 1.0 {
		t.Fatalf("quota per unit report %v", rep)
	}
	for _, d := range rep["differences"].([]any) {
		if m := d.(map[string]any); m["kind"] == "cost_mismatch" {
			if b := m["backend"].(map[string]any); b["cost"] != "0.012" || b["actual_cost"] != "6000" || m["ledger"].(map[string]any)["cost"] != "0.01" {
				t.Fatalf("cost mismatch %v", m)
			}
		}
	}
	// 4. item 180: only the connection's current token
	expect(t, patch(reconID, map[string]any{"reconcile_scope": "current_token"}, w.adminA, hA), http.StatusOK, "")
	rep, counts = report(reconID)
	if rep["reconcile_scope"] != "current_token" || !slices.Equal(notes(rep), []string{"rotated_tokens_missing"}) ||
		counts["backend_records"] != 2.0 || counts["missing_in_opengent"] != 0.0 || counts["cost_mismatch"] != 1.0 {
		t.Fatalf("current token report %v", rep)
	}
	if a := pluginAudits(t, "updateModelGatewayProvider", reconID, w.tenantA); len(a) < 2 || !strings.Contains(a[len(a)-1], `"reconcile_scope": "current_token"`) ||
		!strings.Contains(a[len(a)-2], `"reconcile_quota_per_unit": true`) {
		t.Fatalf("option audits %v", a)
	}
	if a := pluginAudits(t, "getModelGatewayProviderReconciliation", reconID, w.tenantA); len(a) == 0 || !strings.Contains(a[len(a)-1], `"reconcile_scope": "current_token"`) {
		t.Fatalf("reconciliation audit %v", a)
	}
	// QuotaPerUnit not reported: noted, costs not compared
	noQPUID := selfConn("opts-noqpu", reconKey, noQPU.URL, map[string]any{"reconcile_quota_per_unit": true})
	rep, _ = report(noQPUID)
	if rep["cost_compared"] != false || rep["quota_per_unit"] != nil || !slices.Equal(notes(rep), []string{"quota_per_unit_unavailable"}) {
		t.Fatalf("no quota per unit %v", rep)
	}

	// 5. item 182: the first rotation keeps the admin's original token
	startLifecycleWorkers(t, built)
	waitOp := func(id string) response {
		t.Helper()
		var r response
		deadline := time.Now().Add(60 * time.Second)
		for time.Now().Before(deadline) {
			r = c.do(http.MethodGet, "/model-gateway/operations/"+id, nil, bearer(w.adminA), hA)
			expect(t, r, http.StatusOK, "")
			if s := r.str("status"); s == "succeeded" || s == "failed" {
				bodies = append(bodies, r.raw())
				return r
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatalf("operation %s did not finish: %s", id, r.raw())
		return r
	}
	rotate := func(id string) response {
		t.Helper()
		r := keep(c.do(http.MethodPost, "/model-gateway/providers/"+id+":rotate-inference-key", nil, bearer(w.adminA), hA))
		expect(t, r, http.StatusAccepted, "")
		return waitOp(r.str("id"))
	}
	tokenNames := func() []string {
		var out []string
		for _, rec := range napi.TokenRecords() {
			out = append(out, rec.Name)
		}
		slices.Sort(out)
		return out
	}
	keepID := selfConn("opts-keep", keepKey, napi.URL, map[string]any{"rotation_delete_original_key": false})
	defaultID := selfConn("opts-default", defaultKey, napi.URL, nil)
	mismatchID := selfConn("opts-mismatch", mismatchKey, napi.URL, nil)
	r = rotate(keepID)
	if ws, _ := r.body["warnings"].([]any); r.str("status") != "succeeded" || len(ws) != 1 || ws[0] != "original_key_kept" {
		t.Fatalf("keep rotation %s", r.raw())
	}
	if names := tokenNames(); !slices.Contains(names, "og-opts-keep") || !slices.Contains(names, "opengent-"+keepID+"-2") {
		t.Fatalf("tokens after keep %v", names)
	}
	// the default deletes it
	if r := rotate(defaultID); r.str("status") != "succeeded" || len(r.body["warnings"].([]any)) != 0 || slices.Contains(tokenNames(), "og-opts-default") {
		t.Fatalf("default rotation %s %v", r.raw(), tokenNames())
	}
	if r := rotate(mismatchID); r.str("status") != "succeeded" {
		t.Fatalf("mismatch rotation %s", r.raw())
	}

	// 6. item 186: deleting a connection leaves OpenGent's keys on the backend by default
	before := len(napi.ManagementRequests())
	expect(t, keep(c.do(http.MethodDelete, "/model-gateway/providers/"+defaultID, nil, bearer(w.adminA), hA)), http.StatusNoContent, "")
	if !slices.Contains(tokenNames(), "opengent-"+defaultID+"-2") || len(napi.ManagementRequests()) != before {
		t.Fatalf("default delete touched the backend: %v", tokenNames())
	}
	del := func(id, token string, h opt) response {
		return keep(c.do(http.MethodDelete, "/model-gateway/providers/"+id+"?delete_managed_keys=true", nil, bearer(token), h))
	}
	expect(t, del(keepID, w.memberA, hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, del(keepID, w.memberB, hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, del(keepID, w.adminA, hB), http.StatusNotFound, "NOT_FOUND")
	// without tokens.issue: refused, nothing deleted
	r = del(s2aID, w.adminA, hA)
	expect(t, r, http.StatusConflict, "MODEL_GATEWAY_CAPABILITY_UNAVAILABLE")
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+s2aID, nil, bearer(w.adminA), hA), http.StatusOK, "")
	// only the key OpenGent created goes; the admin's original and unrelated tokens stay
	r = del(keepID, w.adminA, hA)
	expect(t, r, http.StatusOK, "")
	if mk := r.body["managed_keys"].(map[string]any); mk["deleted"] != 1.0 || mk["failed"] != 0.0 || mk["error_code"] != nil {
		t.Fatalf("cleanup %s", r.raw())
	}
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+keepID, nil, bearer(w.adminA), hA), http.StatusNotFound, "NOT_FOUND")
	if names := tokenNames(); slices.Contains(names, "opengent-"+keepID+"-2") || !slices.Contains(names, "og-opts-keep") || !slices.Contains(names, "admin-other") {
		t.Fatalf("tokens after the cleanup %v", names)
	}
	// item 331: the connection is disabled before its keys are deleted, so that a deletion failing afterwards does not
	// leave an active connection without its key; a connection the admin disabled earlier can be cleaned up too
	if a := pluginAudits(t, "cleanupModelGatewayProviderManagedKeys", keepID, w.tenantA); len(a) != 1 || !strings.Contains(a[0], `"disabled_for_deletion": true`) {
		t.Fatalf("cleanup audit %v", a)
	}
	disabledID := selfConn("opts-disabled", disabledKey, napi.URL, nil)
	if r := rotate(disabledID); r.str("status") != "succeeded" {
		t.Fatalf("disabled rotation %s", r.raw())
	}
	expect(t, patch(disabledID, map[string]any{"status": "disabled"}, w.adminA, hA), http.StatusOK, "")
	r = keep(c.do(http.MethodPost, "/model-gateway/providers/"+disabledID+":rotate-inference-key", nil, bearer(w.adminA), hA))
	expect(t, r, http.StatusConflict, "MODEL_GATEWAY_CAPABILITY_UNAVAILABLE")
	r = del(disabledID, w.adminA, hA)
	expect(t, r, http.StatusOK, "")
	if mk := r.body["managed_keys"].(map[string]any); mk["deleted"] != 1.0 || mk["failed"] != 0.0 {
		t.Fatalf("cleanup of a disabled connection %s", r.raw())
	}
	if slices.Contains(tokenNames(), "opengent-"+disabledID+"-2") {
		t.Fatalf("tokens after the disabled cleanup %v", tokenNames())
	}
	if a := pluginAudits(t, "cleanupModelGatewayProviderManagedKeys", disabledID, w.tenantA); len(a) != 1 || !strings.Contains(a[0], `"disabled_for_deletion": false`) {
		t.Fatalf("disabled cleanup audit %v", a)
	}
	// a backend on another version: nothing is written, the connection is deleted anyway, the outcome reported
	napi.SetVersion("v1.0.0-rc.99")
	mark := len(napi.ManagementRequests())
	r = del(mismatchID, w.adminA, hA)
	expect(t, r, http.StatusOK, "")
	if mk := r.body["managed_keys"].(map[string]any); mk["deleted"] != 0.0 || mk["failed"] != 1.0 || mk["error_code"] != "version_mismatch" {
		t.Fatalf("version mismatch %s", r.raw())
	}
	napi.SetVersion("")
	for _, req := range napi.ManagementRequests()[mark:] {
		if req.Method == http.MethodDelete || req.Method == http.MethodPost {
			t.Fatalf("a write despite the version mismatch: %s %s", req.Method, req.Path)
		}
	}
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+mismatchID, nil, bearer(w.adminA), hA), http.StatusNotFound, "NOT_FOUND")
	if !slices.Contains(tokenNames(), "opengent-"+mismatchID+"-2") {
		t.Fatalf("tokens after the refused cleanup %v", tokenNames())
	}
	// audit: the cleanup and the deletion, counts only
	if a := pluginAudits(t, "cleanupModelGatewayProviderManagedKeys", keepID, w.tenantA); len(a) != 1 || !strings.Contains(a[0], `"deleted": 1`) {
		t.Fatalf("cleanup audit %v", a)
	}
	if a := pluginAudits(t, "cleanupModelGatewayProviderManagedKeys", mismatchID, w.tenantA); len(a) != 1 || !strings.Contains(a[0], `"error_code": "version_mismatch"`) {
		t.Fatalf("mismatch audit %v", a)
	}
	if a := pluginAudits(t, "deleteModelGatewayProvider", keepID, w.tenantA); len(a) != 1 || !strings.Contains(a[0], `"delete_managed_keys": true`) ||
		!strings.Contains(a[0], `"managed_keys_deleted": 1`) {
		t.Fatalf("delete audit %v", a)
	}
	if a := pluginAudits(t, "deleteModelGatewayProvider", defaultID, w.tenantA); len(a) != 1 || !strings.Contains(a[0], `"delete_managed_keys": false`) {
		t.Fatalf("default delete audit %v", a)
	}

	// 7. nothing sensitive in responses, Gateway logs or audit
	all := strings.Join(bodies, "\n") + logs.String()
	for _, s := range []string{"SECRET", pat, reconKey, keepKey, otherKey, disabledKey, "og-opts-recon", "admin-other"} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked into responses or Gateway logs", s)
		}
	}
	for _, s := range []string{pat, reconKey, keepKey, otherKey, "OPTS-", "og-opts-recon"} {
		if n := auditParamsContaining(t, s); n != 0 {
			t.Fatalf("%q in %d audit entries", s, n)
		}
	}
}
