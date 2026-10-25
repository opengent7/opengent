//go:build integration

// 托管轮换推理 Key（plan-model-gateway-plugins.md §6.1.1，PR E.7）：`POST …:rotate-inference-key` 返回 202 与操作，River 任务经 Gateway
// 执行轮换——CLIProxyAPI（专属后端的管理密钥）与 New API（普通用户 PAT，勾了 api_key:reveal）；PAT 没有 reveal、Sub2API 与只有推理凭据的
// 连接不具备 tokens.issue（409，原因）；同一连接同时只有一个进行中的操作；成员 403、跨租户 404；新 Key 只以 Secret Box 密文存在（不在
// 托管对象、审计、响应与 Gateway 日志中），后端只写入登记过的对象，账本不变；审计记录请求、结果与密钥轮换。
package test

import (
	"context"
	"errors"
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
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi/cliproxyapitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestModelGatewayKeyRotation(t *testing.T) {
	ctx := context.Background()
	const (
		masterKey  = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		cpaKey     = "sk-SECRET-ROTI-CPA-INFERENCE"
		cpaMgmt    = "SECRET-ROTI-CPA-MANAGEMENT"
		napiKey    = "napiROTIKEY00000000000000000000000000000000SECRET"
		napiFull   = "nap_ROTI-SECRET-FULL"
		napiNoShow = "nap_ROTI-SECRET-NOREVEAL"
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
	uniq := strings.ReplaceAll(strings.ToLower(time.Now().UTC().Format("150405.000000")), ".", "")
	host := func(name string) string { return "https://" + name + "-" + uniq + ".invalid" }

	cpa := cliproxyapitest.New(t, cliproxyapitest.Options{
		InferenceKeys: []string{"sk-SECRET-other-client", cpaKey}, ManagementKey: cpaMgmt, ReloadDelay: 100 * time.Millisecond,
	})
	napi := newapitest.New(t, newapitest.Options{
		Users: map[int]newapitest.User{42: {Username: "og-roti", Role: 1}},
		PATs: map[string]newapitest.PAT{
			napiFull:   {UserID: 42, Scopes: []string{"profile:read", "api_key:read", "api_key:write", "api_key:reveal"}},
			napiNoShow: {UserID: 42, Scopes: []string{"profile:read", "api_key:read", "api_key:write"}},
		},
		TokenRecords: []newapitest.TokenRecord{{ID: 3, UserID: 42, Name: "og-roti-conn", Key: napiKey, Group: "default", Unlimited: true, ExpiredTime: -1}},
	})
	for _, k := range []string{"cliproxyapi", "new-api", "sub2api"} {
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
	setSwitch := func(allow bool) {
		t.Helper()
		expect(t, c.do(http.MethodPost, "/platform/model-gateway/plugins/"+domain.GatewayPluginIDs["cliproxyapi"]+":set-dedicated-management",
			map[string]any{"allow_dedicated_management": allow}, bearer(w.super)), http.StatusOK, "")
	}
	setSwitch(true)
	t.Cleanup(func() { setSwitch(false) })
	pointAt := func(id, url string) {
		t.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET management_base_url = CASE WHEN management_base_url = '' THEN '' ELSE $3 END,
				inference_base_url = $4 WHERE tenant_id = $1 AND id = $2`, w.tenantA, id, url, url+"/v1")
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	create := func(body map[string]any) string {
		t.Helper()
		r := keep(c.do(http.MethodPost, "/model-gateway/providers", body, bearer(w.adminA), hA))
		expect(t, r, http.StatusCreated, "")
		return r.str("id")
	}
	check := func(id string) {
		t.Helper()
		r := keep(c.do(http.MethodPost, "/model-gateway/providers/"+id+":check-management", nil, bearer(w.adminA), hA))
		expect(t, r, http.StatusOK, "")
		if r.str("management_result") != "ok" {
			t.Fatalf("probe %s", r.raw())
		}
	}
	capability := func(id string) map[string]any {
		t.Helper()
		r := c.do(http.MethodGet, "/model-gateway/providers/"+id+"/capabilities", nil, bearer(w.adminA), hA)
		expect(t, r, http.StatusOK, "")
		for _, it := range r.body["items"].([]any) {
			if m := it.(map[string]any); m["capability"] == "tokens.issue" {
				return m
			}
		}
		t.Fatalf("no tokens.issue in %s", r.raw())
		return nil
	}
	rotate := func(id string, token string, h opt) response {
		t.Helper()
		return keep(c.do(http.MethodPost, "/model-gateway/providers/"+id+":rotate-inference-key", nil, bearer(token), h))
	}
	cpaID := create(map[string]any{
		"plugin_key": "cliproxyapi", "name": "cpa-roti", "inference_base_url": host("cpa-roti"), "inference_api_key": cpaKey,
		"management_base_url": host("cpa-roti"), "management_api_key": cpaMgmt, "management_scope": "dedicated", "dedicated_attestation": "cpa-roti",
	})
	pointAt(cpaID, cpa.URL)
	check(cpaID)
	napiID := create(map[string]any{
		"plugin_key": "new-api", "name": "napi-roti", "inference_base_url": host("napi-roti"), "inference_api_key": "sk-" + napiKey,
		"management_base_url": host("napi-roti-m"), "management_api_key": napiFull, "external_scope_ref": "42", "management_scope": "self",
	})
	pointAt(napiID, napi.URL)
	check(napiID)
	noRevealID := create(map[string]any{
		"plugin_key": "new-api", "name": "napi-roti-noreveal", "inference_base_url": host("napi-roti2"), "inference_api_key": "sk-" + napiKey,
		"management_base_url": host("napi-roti2-m"), "management_api_key": napiNoShow, "external_scope_ref": "42", "management_scope": "self",
	})
	pointAt(noRevealID, napi.URL)
	check(noRevealID)
	s2aID := create(map[string]any{"plugin_key": "sub2api", "name": "s2a-roti", "inference_base_url": host("s2a-roti"), "inference_api_key": "sk-x"})
	ledgerBefore := llmLedgerRows(t, w.tenantA)

	// 1. who has tokens.issue
	if m := capability(cpaID); m["status"] != "supported" || m["tier"] != "dedicated" {
		t.Fatalf("cpa %v", m)
	}
	if m := capability(napiID); m["status"] != "supported" || m["tier"] != "self" {
		t.Fatalf("new api %v", m)
	}
	if m := capability(noRevealID); m["status"] != "unsupported" || m["reason"] != "credential_scope_missing" {
		t.Fatalf("no reveal %v", m)
	}
	if m := capability(s2aID); m["reason"] != "not_offered" {
		t.Fatalf("sub2api %v", m)
	}
	for id, reason := range map[string]string{noRevealID: "credential_scope_missing", s2aID: "not_offered"} {
		r := rotate(id, w.adminA, hA)
		expect(t, r, http.StatusConflict, "MODEL_GATEWAY_CAPABILITY_UNAVAILABLE")
		if !strings.Contains(r.raw(), `"reason":"`+reason+`"`) {
			t.Fatalf("%s: %s", id, r.raw())
		}
	}
	expect(t, rotate(cpaID, w.memberA, hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, rotate(cpaID, w.memberB, hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, rotate(cpaID, w.adminA, hB), http.StatusNotFound, "NOT_FOUND")

	// 2. accepted (no worker yet): 202 pending; a second request while it is pending is refused
	r := rotate(cpaID, w.adminA, hA)
	expect(t, r, http.StatusAccepted, "")
	opID := r.str("id")
	if r.str("status") != "pending" || r.str("type") != "rotate_inference_key" || r.str("provider_id") != cpaID || !strings.HasPrefix(opID, "op_") {
		t.Fatalf("operation %s", r.raw())
	}
	// its job discarded (every attempt failed): the next request still refuses, and queues the operation again
	jobs := func(state string) int {
		t.Helper()
		var n int
		if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = 'model_gateway_operation' AND args->>'operation_id' = $1
			AND state = $2`, opID, state).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := db.Pool().Exec(ctx, `UPDATE river_job SET state = 'discarded', finalized_at = now()
		WHERE kind = 'model_gateway_operation' AND args->>'operation_id' = $1`, opID); err != nil {
		t.Fatal(err)
	}
	expect(t, rotate(cpaID, w.adminA, hA), http.StatusConflict, "OPERATION_IN_PROGRESS")
	expect(t, rotate(cpaID, w.adminA, hA), http.StatusConflict, "OPERATION_IN_PROGRESS")
	if n := jobs("available"); n != 1 {
		t.Fatalf("%d available jobs for the stuck operation", n)
	}
	// the inference key cannot be changed under the rotation; other fields can
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+cpaID, map[string]any{"inference_api_key": "sk-SECRET-admin-edit"}, bearer(w.adminA), hA),
		http.StatusConflict, "OPERATION_IN_PROGRESS")
	expect(t, c.do(http.MethodGet, "/model-gateway/operations/"+opID, nil, bearer(w.adminA), hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/model-gateway/operations/"+opID, nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")

	// 3. the worker runs it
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
	if r := waitOp(opID); r.str("status") != "succeeded" || r.str("error_code") != "" || r.str("finished_at") == "" {
		t.Fatalf("cpa rotation %s", r.raw())
	}
	key, _ := secret.ParseMasterKey(masterKey)
	box, err := secret.New(key)
	if err != nil {
		t.Fatal(err)
	}
	creds := service.NewCredentialService(db, box)
	newCPA, err := creds.ModelCredential(ctx, w.tenantA, cpaID, "")
	if err != nil || newCPA.Value == cpaKey || !slices.Equal(cpa.APIKeys(), []string{"sk-SECRET-other-client", newCPA.Value}) {
		t.Fatalf("cpa key after rotation: %v (%d keys)", err, len(cpa.APIKeys()))
	}
	// the store refuses a rotated key when the secret no longer holds the key the rotation started from (or changed
	// version), and writes nothing
	st, err := creds.KeyRotationState(ctx, w.tenantA, cpaID)
	if err != nil {
		t.Fatal(err)
	}
	stale := st
	stale.SecretVersion = st.SecretVersion.Add(-time.Second)
	for name, tc := range map[string]struct {
		state  gateway.KeyRotationState
		oldKey string
	}{"other key": {st, cpaKey}, "other version": {stale, newCPA.Value}} {
		if err := creds.StoreRotatedKey(ctx, w.tenantA, tc.state, gateway.ManagedRef{}, gateway.ManagedRef{}, tc.oldKey, "sk-SECRET-never-stored"); !errors.Is(err, gateway.ErrRotationConflict) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if again, err := creds.ModelCredential(ctx, w.tenantA, cpaID, ""); err != nil || again.Value != newCPA.Value {
		t.Fatalf("key after refused stores: %v", err)
	}
	r = keep(c.do(http.MethodGet, "/model-gateway/providers/"+cpaID, nil, bearer(w.adminA), hA))
	if r.str("inference_key_last4") != newCPA.Value[len(newCPA.Value)-4:] {
		t.Fatalf("last4 %s", r.raw())
	}
	r = keep(c.do(http.MethodGet, "/model-gateway/providers/"+cpaID+"/operations", nil, bearer(w.adminA), hA))
	if items := r.body["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != opID {
		t.Fatalf("operations %s", r.raw())
	}

	// 4. New API: the old token is deleted, the new one holds the stored key
	r = rotate(napiID, w.adminA, hA)
	expect(t, r, http.StatusAccepted, "")
	if r := waitOp(r.str("id")); r.str("status") != "succeeded" {
		t.Fatalf("new api rotation %s", r.raw())
	}
	newNapi, err := creds.ModelCredential(ctx, w.tenantA, napiID, "")
	tokens := napi.TokenRecords()
	if err != nil || len(tokens) != 1 || "sk-"+tokens[0].Key != newNapi.Value || tokens[0].Name != "opengent-"+napiID+"-2" || tokens[0].Group != "default" {
		t.Fatalf("new api tokens %d %v", len(tokens), err)
	}
	// the other connection still holds the deleted token: its rotation fails cleanly with old_key_not_found... but it lacks
	// tokens.issue, so it is refused up front (checked above)

	// 5. managed refs: only registered objects, no key material; the ledger is untouched
	var refs []string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT provider_id, origin, status, name, external_id, key_hash, row_to_json(r)::text
			FROM model_gateway_managed_refs r WHERE tenant_id = $1 ORDER BY provider_id, seq`, w.tenantA)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p, o, s, n, e, h, raw string
			if err := rows.Scan(&p, &o, &s, &n, &e, &h, &raw); err != nil {
				return err
			}
			refs = append(refs, p+"/"+o+"/"+s)
			for _, k := range []string{cpaKey, newCPA.Value, napiKey, strings.TrimPrefix(newNapi.Value, "sk-")} {
				if strings.Contains(raw, k) {
					t.Errorf("a key in managed ref %s", raw)
				}
			}
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{cpaID + "/adopted/revoked", cpaID + "/issued/active", napiID + "/adopted/revoked", napiID + "/issued/active"}
	slices.Sort(want)
	if !slices.Equal(refs, want) {
		t.Fatalf("refs %v", refs)
	}
	if after := llmLedgerRows(t, w.tenantA); after != ledgerBefore {
		t.Fatalf("ledger rows %d → %d", ledgerBefore, after)
	}
	// 6. audit: the request, the result and the secret's rotation; no key anywhere
	var actions []string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT action FROM audit_logs WHERE tenant_id = $1 AND result = 'success' AND action IN
			('rotateModelGatewayProviderInferenceKey','completeModelGatewayKeyRotation','updateSecret') ORDER BY created_at`, w.tenantA)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a string
			if err := rows.Scan(&a); err != nil {
				return err
			}
			actions = append(actions, a)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"rotateModelGatewayProviderInferenceKey", "completeModelGatewayKeyRotation", "updateSecret"} {
		if n := len(slices.DeleteFunc(slices.Clone(actions), func(x string) bool { return x != a })); n != 2 {
			t.Fatalf("%d %s audit entries (%v)", n, a, actions)
		}
	}
	secrets := []string{cpaKey, cpaMgmt, newCPA.Value, napiKey, strings.TrimPrefix(newNapi.Value, "sk-"), napiFull, napiNoShow}
	all := strings.Join(bodies, "\n") + logs.String()
	for _, s := range append(slices.Clone(secrets), "SECRET_") {
		if strings.Contains(all, s) {
			t.Fatalf("a key or backend marker leaked into responses or Gateway logs")
		}
	}
	for _, s := range secrets {
		if n := auditParamsContaining(t, s); n != 0 {
			t.Fatalf("a key in %d audit entries", n)
		}
		if n := databaseRowsContaining(t, w.tenantA, s); n != 0 {
			t.Fatalf("a key in %d database rows", n)
		}
	}
}
