//go:build integration

package test

import (
	"context"
	"errors"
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
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/app/gatewayapp"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

func TestModelGatewayPresetsAndRouteGroupHealth(t *testing.T) {
	ctx := context.Background()
	const (
		keyA = "sk-ant-HEALTH-SECRET-AAAA"
		keyB = "sk-ant-HEALTH-SECRET-BBBB"
	)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	credAddr := lis.Addr().String()
	_ = lis.Close()

	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = gatewayMasterKey
		cfg.ModelGateway.Enabled = true
		cfg.Tunnel.CredentialAddr = credAddr
	})
	c, w := lp.c, lp.w
	hA, hB := tenantHeader(w.slugA), tenantHeader(w.slugB)

	expect(t, c.do(http.MethodGet, "/model-gateway/presets", nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/model-gateway/presets", nil, bearer(w.auditorA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/model-gateway/presets", nil, bearer(w.memberB), hA), http.StatusNotFound, "NOT_FOUND")
	presetResp := c.do(http.MethodGet, "/model-gateway/presets", nil, bearer(w.adminA), hA)
	expect(t, presetResp, http.StatusOK, "")
	presetItems := items(presetResp)
	if len(presetItems) < 15 {
		t.Fatalf("expected curated preset catalog, got %d items", len(presetItems))
	}
	var sawAnthropic, sawVolcengine, sawOpenRouter bool
	for _, it := range presetItems {
		switch it["id"] {
		case "anthropic":
			sawAnthropic = true
		case "volcengine":
			sawVolcengine = true
			regs, _ := it["regions"].([]any)
			if len(regs) < 2 {
				t.Fatalf("volcengine preset must expose plan regions, got %v", it["regions"])
			}
		case "openrouter":
			sawOpenRouter = true
		}
	}
	if !sawAnthropic || !sawVolcengine || !sawOpenRouter {
		t.Fatalf("missing core presets: anthropic=%v volcengine=%v openrouter=%v", sawAnthropic, sawVolcengine, sawOpenRouter)
	}
	if strings.Contains(presetResp.raw(), "localhost") || strings.Contains(presetResp.raw(), "aff=magpie") {
		t.Fatalf("presets leaked loopback or affiliate URL: %s", presetResp.raw())
	}

	fixture, err := os.ReadFile("../internal/modelgateway/testdata/anthropic_messages.sse")
	if err != nil {
		t.Fatal(err)
	}
	var failA, failB atomic.Bool
	failA.Store(true)
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("X-Api-Key")
		if (key == keyA && failA.Load()) || (key == keyB && failB.Load()) {
			rw.Header().Set("Retry-After", "90")
			rw.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(rw, `{"type":"error","error":{"type":"rate_limit_error","message":"SECRET_HEALTH_UPSTREAM_BODY"}}`)
			return
		}
		rw.Header().Set("Content-Type", "text/event-stream")
		_, _ = rw.Write(fixture)
	}))
	defer upstream.Close()

	r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "Anthropic Health Primary", "upstream_provider": "anthropic",
		"upstream_base_url": "https://upstream.example.com", "allowed_project_ids": []string{w.p1},
	}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	pMain := r.str("id")

	r = c.do(http.MethodPost, "/model-gateway/providers/"+pMain+"/accounts",
		map[string]any{"account_label": "acct-a", "auth_kind": "api_key", "api_key": keyA}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	acctA := r.str("id")

	r = c.do(http.MethodPost, "/model-gateway/providers/"+pMain+"/accounts",
		map[string]any{"account_label": "acct-b", "auth_kind": "api_key", "api_key": keyB}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	acctB := r.str("id")

	r = c.do(http.MethodPost, "/model-gateway/providers/"+pMain+"/models", map[string]any{
		"backend_model": "claude-health-5", "model_slug": "claude-health", "protocols": []string{"anthropic"},
	}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")

	r = c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "Unrelated Provider", "upstream_provider": "openai",
	}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	pUnrelated := r.str("id")
	r = c.do(http.MethodPost, "/model-gateway/providers/"+pUnrelated+"/accounts",
		map[string]any{"account_label": "unrelated", "auth_kind": "api_key", "api_key": "sk-unrelated-0000"}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	acctUnrelated := r.str("id")

	r = c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "Claude Health Group", "model_slug": "claude-health", "allowed_project_ids": []string{w.p1},
		"members": []any{map[string]any{"provider_id": pMain, "backend_model": "claude-health-5", "protocol": "anthropic"}},
	}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	gid := r.str("id")

	for _, path := range []string{"/model-route-groups/" + gid + "/health"} {
		expect(t, c.do(http.MethodGet, path, nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
		expect(t, c.do(http.MethodGet, path, nil, bearer(w.auditorA), hA), http.StatusForbidden, "PERMISSION_DENIED")
		expect(t, c.do(http.MethodGet, path, nil, bearer(w.memberB), hA), http.StatusNotFound, "NOT_FOUND")
		expect(t, c.do(http.MethodGet, path, nil, bearer(w.super), hB), http.StatusNotFound, "NOT_FOUND")
	}
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{}, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{}, bearer(w.auditorA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{}, bearer(w.super), hB), http.StatusNotFound, "NOT_FOUND")

	draftHealth := c.do(http.MethodGet, "/model-route-groups/"+gid+"/health", nil, bearer(w.adminA), hA)
	expect(t, draftHealth, http.StatusOK, "")
	if draftHealth.body["published"] != false {
		t.Fatalf("draft health published = %v, want false", draftHealth.body["published"])
	}
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{}, bearer(w.adminA), hA),
		http.StatusConflict, "INVALID_STATE")

	pubResp := c.do(http.MethodPost, "/model-route-groups/"+gid+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), hA)
	expect(t, pubResp, http.StatusOK, "")
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET upstream_base_url = $2 WHERE tenant_id = $1 AND id = $3`,
			w.tenantA, upstream.URL, pMain)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	syncGatewayProviderSecretBindingsForTest(t, w.tenantA, pMain)

	gwLogs := &syncBuffer{}
	stopGW, _, err := gatewayapp.ServeCredentials(&config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: credAddr, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: gatewayMasterKey},
		ModelGateway: config.ModelGateway{
			Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute, MaxAttempts: 3, AffinityTTL: time.Hour,
			AccountMaxConcurrency: 12, AccountMaxRPM: 60,
		},
	}, db, lp.built.CA, clock.Real{}, slog.New(slog.NewJSONHandler(gwLogs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	gwStopped := false
	defer func() {
		if !gwStopped {
			stopGW()
		}
	}()
	eventually(t, "credential proxy listening", func() bool {
		conn, err := net.Dial("tcp", credAddr)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	})

	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	instID := ids.New(ids.Instance)
	memberID := mustUserID(t, c, w.memberA)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberID, Name: "mg-health", InstanceClass: "standard-2c4g",
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running' WHERE id = $1`, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	install := service.InstallInfo{EnrollAddr: lp.enrollAddr, ServerName: "localhost", CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate())}
	env, err := service.NewInstanceTunnelService(db, clock.Real{}, install, discard).BootstrapEnv(ctx, sqlc.AgentInstance{ID: instID, TenantID: w.tenantA}, false)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := runtimeagent.LoadOrEnrollIdentity(ctx, runtimeagent.IdentityConfig{
		InstanceID: instID, EnrollAddr: lp.enrollAddr, ServerName: "localhost", CAFingerprint: install.CAFingerprint,
		Token: env[service.EnvTunnelToken], Dir: filepath.Join(t.TempDir(), "identity"), Version: "test", Logger: discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	instClient, err := identity.CredentialClient("localhost", "")
	if err != nil {
		t.Fatal(err)
	}
	reqBody := `{"model":"claude-health","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`
	mReq, _ := http.NewRequest(http.MethodPost, "https://"+credAddr+"/m/anthropic/v1/messages", strings.NewReader(reqBody))
	mReq.Header.Set("X-Api-Key", "og-ph-placeholder")
	mResp, err := instClient.Do(mReq)
	if err != nil {
		t.Fatalf("gateway inference call failed: %v", err)
	}
	_, _ = io.ReadAll(mResp.Body)
	_ = mResp.Body.Close()
	if mResp.StatusCode != http.StatusOK {
		t.Fatalf("expected failover 200 on /m/anthropic/v1/messages, got %d", mResp.StatusCode)
	}

	hResp := c.do(http.MethodGet, "/model-route-groups/"+gid+"/health", nil, bearer(w.adminA), hA)
	expect(t, hResp, http.StatusOK, "")
	if strings.Contains(hResp.raw(), "SECRET_HEALTH_UPSTREAM_BODY") || strings.Contains(hResp.raw(), keyA) || strings.Contains(hResp.raw(), keyB) {
		t.Fatalf("health response leaked secret or upstream error body: %s", hResp.raw())
	}
	if hResp.body["published"] != true || hResp.body["gateway_reachable"] != true {
		t.Fatalf("expected published & gateway_reachable=true: %s", hResp.raw())
	}
	membersRaw := hResp.body["members"].([]any)
	if len(membersRaw) != 1 {
		t.Fatalf("expected 1 member, got %d", len(membersRaw))
	}
	m0 := membersRaw[0].(map[string]any)
	if m0["status"] != "degraded" || m0["provider_name"] != "Anthropic Health Primary" {
		t.Fatalf("unexpected member health: %v", m0)
	}
	acctsRaw := m0["accounts"].([]any)
	if len(acctsRaw) != 2 {
		t.Fatalf("expected 2 accounts, got %d", len(acctsRaw))
	}
	byID := map[string]map[string]any{}
	for _, a := range acctsRaw {
		am := a.(map[string]any)
		byID[am["account_id"].(string)] = am
	}
	aView, bView := byID[acctA], byID[acctB]
	if aView["status"] != "cooling" || aView["sunk"] != true {
		t.Fatalf("acctA should be cooling & sunk: %v", aView)
	}
	cd, ok := aView["cooldown"].(map[string]any)
	if !ok || cd["reason"] != "rate_limited" || cd["by"] != "retry-after" {
		t.Fatalf("acctA cooldown unexpected: %v", aView["cooldown"])
	}
	if bView["status"] != "healthy" || bView["max_concurrency"] != float64(12) || bView["max_rpm"] != float64(60) {
		t.Fatalf("acctB should be healthy with gateway defaults (12/60): %v", bView)
	}

	for _, rawBadBody := range []string{
		`   `,
		"\n\t",
		`null`,
		`[]`,
		`{"member_id":null}`,
		`{"expected_revision_id":null}`,
		`{"drain_only":true,"provider_id":null}`,
		`{"providre_id":"mgw_unintended"}`,
		`{"Provider_ID":"mgw_unintended"}`,
		`{"member_id":"mrm_a","member_id":"mrm_b"}`,
		`{"member_id":"mrm_a","member_id":null}`,
		`{"drain_only":"false"}`,
		`{} {}`,
	} {
		badReq := httptest.NewRequest(http.MethodPost, "/api/v1/model-route-groups/"+gid+":reset-cooldown", strings.NewReader(rawBadBody))
		badReq.Header.Set("Content-Type", "application/json")
		badReq.Header.Set("Authorization", "Bearer "+w.adminA)
		badReq.Header.Set("X-OpenGent-Tenant", w.slugA)
		rec := httptest.NewRecorder()
		c.h.ServeHTTP(rec, badReq)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("raw invalid body %q returned %d (%s), want 400", rawBadBody, rec.Code, rec.Body.String())
		}
	}
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{"expected_revision_id": strings.Repeat("r", 65)}, bearer(w.adminA), hA),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{"backend_model": strings.Repeat("m", 257)}, bearer(w.adminA), hA),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{"account_id": acctA}, bearer(w.adminA), hA),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{"member_id": "   "}, bearer(w.adminA), hA),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{"drain_only": true, "member_id": "   "}, bearer(w.adminA), hA),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{"drain_only": true, "provider_id": pMain}, bearer(w.adminA), hA),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	pubRevID := hResp.str("revision_id")
	if pubRevID == "" {
		t.Fatalf("published health response must return non-empty revision_id: %s", hResp.raw())
	}
	staleRevResp := c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{"expected_revision_id": "mrr_stale_version"}, bearer(w.adminA), hA)
	expect(t, staleRevResp, http.StatusConflict, "CONFLICT")
	if errMap, _ := staleRevResp.body["error"].(map[string]any); errMap != nil {
		details, _ := errMap["details"].(map[string]any)
		if details["reason"] != "revision_changed" || details["expected_revision_id"] != "mrr_stale_version" || details["current_revision_id"] != pubRevID {
			t.Fatalf("pre-dispatch stale revision 409 details = %+v, want reason=revision_changed expected=mrr_stale_version current=%s", details, pubRevID)
		}
	} else {
		t.Fatalf("expected error object in 409 body: %s", staleRevResp.raw())
	}
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{"expected_gateway_instance_id": strings.Repeat("g", 65)}, bearer(w.adminA), hA),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	sampledGWInstanceID := hResp.str("gateway_instance_id")
	if sampledGWInstanceID == "" {
		t.Fatalf("published health response must return non-empty gateway_instance_id: %s", hResp.raw())
	}
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{"expected_gateway_instance_id": "mgwinst_wrong_replica"}, bearer(w.adminA), hA),
		http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{"provider_id": pUnrelated, "account_id": acctUnrelated}, bearer(w.adminA), hA),
		http.StatusNotFound, "NOT_FOUND")

	drainOnlyResp := c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{
		"expected_revision_id": pubRevID, "expected_gateway_instance_id": sampledGWInstanceID, "reset_drain": true, "drain_only": true,
	}, bearer(w.adminA), hA)
	expect(t, drainOnlyResp, http.StatusOK, "")
	if drainOnlyResp.body["cleared_cooldowns"] != float64(0) || drainOnlyResp.body["cleared_sunk"] != float64(0) {
		t.Fatalf("drain_only must clear 0 cooldowns and 0 sunk, got: %s", drainOnlyResp.raw())
	}
	afterDrainOnly := c.do(http.MethodGet, "/model-route-groups/"+gid+"/health", nil, bearer(w.adminA), hA)
	expect(t, afterDrainOnly, http.StatusOK, "")
	for _, rawAcct := range afterDrainOnly.body["members"].([]any)[0].(map[string]any)["accounts"].([]any) {
		am := rawAcct.(map[string]any)
		if am["account_id"] == acctA && (am["status"] != "cooling" || am["sunk"] != true) {
			t.Fatalf("drain_only unexpectedly cleared acctA cooldown/sunk: %v", am)
		}
	}

	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+pMain+"/accounts/"+acctA, map[string]any{"status": "disabled"}, bearer(w.adminA), hA), http.StatusOK, "")
	disabledHealth := c.do(http.MethodGet, "/model-route-groups/"+gid+"/health", nil, bearer(w.adminA), hA)
	expect(t, disabledHealth, http.StatusOK, "")
	var disabledA map[string]any
	for _, rawAcct := range disabledHealth.body["members"].([]any)[0].(map[string]any)["accounts"].([]any) {
		am := rawAcct.(map[string]any)
		if am["account_id"] == acctA {
			disabledA = am
			break
		}
	}
	if disabledA == nil || disabledA["status"] != "disabled" || disabledA["sunk"] != true || disabledA["cooldown"] == nil {
		t.Fatalf("disabled cooling account must retain status=disabled AND live cooldown/sunk, got: %v", disabledA)
	}
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+pMain+"/accounts/"+acctA, map[string]any{"status": "active"}, bearer(w.adminA), hA), http.StatusOK, "")

	m0ID, _ := m0["member_id"].(string)
	resetResp := c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{
		"expected_revision_id": pubRevID, "member_id": m0ID, "provider_id": pMain, "account_id": acctA, "backend_model": "claude-health-5", "protocol": "anthropic",
	}, bearer(w.adminA), hA)
	expect(t, resetResp, http.StatusOK, "")
	if resetResp.body["cleared_cooldowns"] != float64(1) || resetResp.body["cleared_sunk"] != float64(1) {
		t.Fatalf("unexpected reset counts: %s", resetResp.raw())
	}
	if auditCount(t, "resetModelRouteGroupCooldownDispatch", gid, "success") != 3 {
		t.Fatalf("expected 3 pre-dispatch audits (wrong_replica + drain_only + acctA), got %d", auditCount(t, "resetModelRouteGroupCooldownDispatch", gid, "success"))
	}
	if auditCount(t, "resetModelRouteGroupCooldown", gid, "success") != 2 {
		t.Fatalf("expected 2 terminal reset audits, got %d", auditCount(t, "resetModelRouteGroupCooldown", gid, "success"))
	}
	if !strings.Contains(gwLogs.String(), `"actor_user_id"`) || !strings.Contains(gwLogs.String(), `"correlation_id"`) {
		t.Fatalf("gateway reset log missing actor_user_id or correlation_id: %s", gwLogs.String())
	}

	afterReset := c.do(http.MethodGet, "/model-route-groups/"+gid+"/health", nil, bearer(w.adminA), hA)
	expect(t, afterReset, http.StatusOK, "")
	mAfter := afterReset.body["members"].([]any)[0].(map[string]any)
	if mAfter["status"] != "healthy" {
		t.Fatalf("expected member healthy after reset, got %v", mAfter["status"])
	}

	manualCreate := c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "Manual Health Group", "model_slug": "claude-manual-health", "strategy": "manual",
		"allowed_project_ids": []string{w.p1},
		"members":             []any{map[string]any{"provider_id": pMain, "backend_model": "claude-health-5", "protocol": "anthropic"}},
		"publish":             true,
	}, bearer(w.adminA), hA)
	expect(t, manualCreate, http.StatusCreated, "")
	manualGID := manualCreate.str("id")
	manualHealth := c.do(http.MethodGet, "/model-route-groups/"+manualGID+"/health", nil, bearer(w.adminA), hA)
	expect(t, manualHealth, http.StatusOK, "")
	if manualHealth.body["strategy"] != "manual" {
		t.Fatalf("manual route group health strategy = %v, want manual", manualHealth.body["strategy"])
	}

	r = c.do(http.MethodPost, "/model-gateway/providers/"+pMain+"/models", map[string]any{
		"backend_model": "dual-proto-model", "model_slug": "dual-proto-model", "protocols": []string{"chat", "anthropic"},
	}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	dualCreate := c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "Dual Proto Health Group", "model_slug": "dual-proto-health", "strategy": "order",
		"allowed_project_ids": []string{w.p1},
		"members": []any{
			map[string]any{"provider_id": pMain, "backend_model": "dual-proto-model", "protocol": "chat"},
			map[string]any{"provider_id": pMain, "backend_model": "dual-proto-model", "protocol": "anthropic"},
		},
		"publish": true,
	}, bearer(w.adminA), hA)
	expect(t, dualCreate, http.StatusCreated, "")
	dualGID := dualCreate.str("id")
	dualHealth := c.do(http.MethodGet, "/model-route-groups/"+dualGID+"/health", nil, bearer(w.adminA), hA)
	expect(t, dualHealth, http.StatusOK, "")
	dualMembers := dualHealth.body["members"].([]any)
	if len(dualMembers) != 2 {
		t.Fatalf("expected 2 dual-proto members, got %d", len(dualMembers))
	}
	chatMemberID := dualMembers[0].(map[string]any)["member_id"].(string)
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+dualGID+":reset-cooldown", map[string]any{
		"member_id": chatMemberID, "protocol": "anthropic",
	}, bearer(w.adminA), hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+dualGID+":reset-cooldown", map[string]any{
		"member_id": chatMemberID, "protocol": "chat",
	}, bearer(w.adminA), hA), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+dualGID+":reset-cooldown", map[string]any{
		"member_index": -1,
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+dualGID+":reset-cooldown", map[string]any{
		"member_index": 99,
	}, bearer(w.adminA), hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+dualGID+":reset-cooldown", map[string]any{
		"member_index": 0, "protocol": "anthropic",
	}, bearer(w.adminA), hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+dualGID+":reset-cooldown", map[string]any{
		"member_index": 0, "drain_only": true,
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+dualGID+":reset-cooldown", map[string]any{
		"member_index": 0, "provider_id": pMain, "account_id": acctA, "backend_model": "dual-proto-model",
	}, bearer(w.adminA), hA), http.StatusOK, "")
	var dualTargets int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT COALESCE((params_digest->>'targets')::int, -1)
			FROM audit_logs
			WHERE tenant_id = $1 AND action = 'resetModelRouteGroupCooldownDispatch'
			  AND resource_id = $2 AND (params_digest->>'member_index') = '0'
			ORDER BY created_at DESC LIMIT 1
		`, w.tenantA, dualGID).Scan(&dualTargets)
	}); err != nil || dualTargets != 1 {
		t.Fatalf("member_index=0 dispatch targets = %d (err=%v), want 1", dualTargets, err)
	}

	scopeProv := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "Scope Drain Provider", "upstream_provider": "anthropic",
		"upstream_base_url": "https://scope-drain.example.com", "allowed_project_ids": []string{w.p1},
	}, bearer(w.adminA), hA)
	expect(t, scopeProv, http.StatusCreated, "")
	pScope := scopeProv.str("id")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+pScope+"/accounts",
		map[string]any{"account_label": "scope-acct", "auth_kind": "api_key", "api_key": "sk-scope-drain-key"}, bearer(w.adminA), hA), http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+pScope+"/models", map[string]any{
		"backend_model": "claude-scope-5", "model_slug": "claude-scope", "protocols": []string{"anthropic"},
	}, bearer(w.adminA), hA), http.StatusCreated, "")
	drainCreate := c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "Drain Scope Group", "model_slug": "claude-drain-scope", "strategy": "drain",
		"allowed_project_ids": []string{w.p1},
		"members":             []any{map[string]any{"provider_id": pScope, "backend_model": "claude-scope-5", "protocol": "anthropic"}},
		"publish":             true,
	}, bearer(w.adminA), hA)
	expect(t, drainCreate, http.StatusCreated, "")
	drainGID := drainCreate.str("id")
	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+drainGID, map[string]any{"status": "disabled"}, bearer(w.adminA), hA), http.StatusOK, "")
	disabledGroupHealth := c.do(http.MethodGet, "/model-route-groups/"+drainGID+"/health", nil, bearer(w.adminA), hA)
	expect(t, disabledGroupHealth, http.StatusOK, "")
	dm := disabledGroupHealth.body["members"].([]any)[0].(map[string]any)
	if dm["status"] != "disabled" || dm["disabled_reason"] != "route_group_disabled" || dm["drain_active"] == true {
		t.Fatalf("disabled drain group must not be drain_active: %v", dm)
	}
	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+drainGID, map[string]any{"status": "published"}, bearer(w.adminA), hA), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+pScope, map[string]any{"allowed_project_ids": []string{w.p2}}, bearer(w.adminA), hA), http.StatusOK, "")
	mismatchHealth := c.do(http.MethodGet, "/model-route-groups/"+drainGID+"/health", nil, bearer(w.adminA), hA)
	expect(t, mismatchHealth, http.StatusOK, "")
	mm := mismatchHealth.body["members"].([]any)[0].(map[string]any)
	if mm["status"] != "disabled" || mm["disabled_reason"] != "project_scope_mismatch" || mm["drain_active"] == true {
		t.Fatalf("project-scope-mismatched provider must be disabled & not drain_active: %v", mm)
	}

	draftOnlyCreate := c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "Draft Reachability Group", "model_slug": "claude-draft-reach", "strategy": "order",
		"allowed_project_ids": []string{w.p1},
		"members":             []any{map[string]any{"provider_id": pMain, "backend_model": "claude-health-5", "protocol": "anthropic"}},
	}, bearer(w.adminA), hA)
	expect(t, draftOnlyCreate, http.StatusCreated, "")
	draftOnlyGID := draftOnlyCreate.str("id")

	zeroAcctProv := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "Zero Account Provider", "upstream_provider": "anthropic",
		"upstream_base_url": "https://zero.example.com", "allowed_project_ids": []string{w.p1},
	}, bearer(w.adminA), hA)
	expect(t, zeroAcctProv, http.StatusCreated, "")
	pZero := zeroAcctProv.str("id")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+pZero+"/models", map[string]any{
		"backend_model": "claude-zero-5", "model_slug": "claude-zero", "protocols": []string{"anthropic"},
	}, bearer(w.adminA), hA), http.StatusCreated, "")
	zeroGroupCreate := c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "Zero Acct Group", "model_slug": "claude-zero", "strategy": "order",
		"allowed_project_ids": []string{w.p1},
		"members":             []any{map[string]any{"provider_id": pZero, "backend_model": "claude-zero-5", "protocol": "anthropic"}},
		"publish":             true,
	}, bearer(w.adminA), hA)
	expect(t, zeroGroupCreate, http.StatusCreated, "")
	zeroGID := zeroGroupCreate.str("id")

	reqBody2 := `{"model":"claude-health","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"fresh-session-for-disconnect-test"}]}`
	mReq2, _ := http.NewRequest(http.MethodPost, "https://"+credAddr+"/m/anthropic/v1/messages", strings.NewReader(reqBody2))
	mReq2.Header.Set("X-Api-Key", "og-ph-placeholder")
	mResp2, err := instClient.Do(mReq2)
	if err != nil {
		t.Fatalf("second gateway inference call failed: %v", err)
	}
	_, _ = io.ReadAll(mResp2.Body)
	_ = mResp2.Body.Close()
	if mResp2.StatusCode != http.StatusOK {
		t.Fatalf("expected failover 200 on second call, got %d", mResp2.StatusCode)
	}
	cpCert, err := pki.NewDynamicPlatformClientCert(lp.built.CA, gateway.ControlPlaneComponent, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	realHealthClient := gateway.NewDynamicConnectionTestClient(credAddr, "localhost", cpCert, lp.built.CA)
	reqCtx, cancelCaller := context.WithCancel(ctx)
	adminUID := mustUserID(t, c, w.adminA)
	reqCtx = auth.WithIdentity(reqCtx, auth.Identity{UserID: adminUID})
	reqCtx = tenant.With(reqCtx, tenant.Scope{TenantID: w.tenantA, Role: authz.TenantAdmin})
	disconnectSvc := service.NewModelRouteGroupService(db, audit.NewRecorder(clock.Real{}), clock.Real{}).
		WithHealthClient(&cancelMidResetHealthClient{inner: realHealthClient, cancel: cancelCaller})
	failBefore := auditCount(t, "resetModelRouteGroupCooldown", gid, "failure")
	disRes, err := disconnectSvc.ResetCooldown(reqCtx, gid, service.ResetRouteCooldownInput{
		ExpectedRevisionID: &pubRevID,
		ProviderID:         &pMain,
		AccountID:          &acctA,
	})
	if err != nil {
		t.Fatalf("ResetCooldown with mid-dispatch client cancel failed: %v", err)
	}
	if disRes.ClearedCooldowns != 1 {
		t.Fatalf("expected ClearedCooldowns=1 despite client disconnect, got %+v", disRes)
	}
	if gotFail := auditCount(t, "resetModelRouteGroupCooldown", gid, "failure"); gotFail != failBefore {
		t.Fatalf("expected no new failure audit after mid-dispatch client disconnect: before=%d after=%d", failBefore, gotFail)
	}
	if auditCount(t, "resetModelRouteGroupCooldown", gid, "success") != 3 {
		t.Fatalf("expected 3 success terminal audits (drain_only + acctA + disconnect-surviving acctA), got %d", auditCount(t, "resetModelRouteGroupCooldown", gid, "success"))
	}

	reqBody3 := `{"model":"claude-health","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"fresh-session-r1-before-publish"}]}`
	mReq3, _ := http.NewRequest(http.MethodPost, "https://"+credAddr+"/m/anthropic/v1/messages", strings.NewReader(reqBody3))
	mReq3.Header.Set("X-Api-Key", "og-ph-placeholder")
	mResp3, err := instClient.Do(mReq3)
	if err != nil {
		t.Fatalf("r1 inference call failed: %v", err)
	}
	_, _ = io.ReadAll(mResp3.Body)
	_ = mResp3.Body.Close()

	enteredGW := make(chan struct{})
	releaseGW := make(chan struct{})
	pausingSvc := service.NewModelRouteGroupService(db, audit.NewRecorder(clock.Real{}), clock.Real{}).
		WithHealthClient(&pausingResetHealthClient{inner: realHealthClient, entered: enteredGW, release: releaseGW})

	resetDone := make(chan error, 1)
	go func() {
		rCtx := auth.WithIdentity(ctx, auth.Identity{UserID: adminUID})
		rCtx = tenant.With(rCtx, tenant.Scope{TenantID: w.tenantA, Role: authz.TenantAdmin})
		_, rErr := pausingSvc.ResetCooldown(rCtx, gid, service.ResetRouteCooldownInput{
			ExpectedRevisionID: &pubRevID,
			ProviderID:         &pMain,
			AccountID:          &acctA,
		})
		resetDone <- rErr
	}()
	<-enteredGW

	curDraftVer := pubResp.body["route_group"].(map[string]any)["draft_version"]
	pubDone := make(chan response, 1)
	go func() {
		pubDone <- c.do(http.MethodPost, "/model-route-groups/"+gid+":publish", map[string]any{"expected_version": curDraftVer}, bearer(w.adminA), hA)
	}()
	select {
	case r2 := <-pubDone:
		t.Fatalf("Publish(R2) completed while R1 ResetCooldown was mid-dispatch (missing serialization): %s", r2.raw())
	case <-time.After(150 * time.Millisecond):
	}
	close(releaseGW)
	if err := <-resetDone; err != nil {
		t.Fatalf("pausing R1 reset failed: %v", err)
	}
	r2Resp := <-pubDone
	expect(t, r2Resp, http.StatusOK, "")

	reqBodyR2 := `{"model":"claude-health","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"fresh-session-r2-after-publish"}]}`
	mReqR2, _ := http.NewRequest(http.MethodPost, "https://"+credAddr+"/m/anthropic/v1/messages", strings.NewReader(reqBodyR2))
	mReqR2.Header.Set("X-Api-Key", "og-ph-placeholder")
	mRespR2, err := instClient.Do(mReqR2)
	if err != nil {
		t.Fatalf("r2 inference call failed: %v", err)
	}
	_, _ = io.ReadAll(mRespR2.Body)
	_ = mRespR2.Body.Close()

	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{
		"expected_revision_id": pubRevID, "provider_id": pMain, "account_id": acctA,
	}, bearer(w.adminA), hA), http.StatusConflict, "CONFLICT")
	r2Health := c.do(http.MethodGet, "/model-route-groups/"+gid+"/health", nil, bearer(w.adminA), hA)
	expect(t, r2Health, http.StatusOK, "")
	var r2AcctA map[string]any
	for _, rawAcct := range r2Health.body["members"].([]any)[0].(map[string]any)["accounts"].([]any) {
		am := rawAcct.(map[string]any)
		if am["account_id"] == acctA {
			r2AcctA = am
			break
		}
	}
	if r2AcctA == nil || r2AcctA["status"] != "cooling" {
		t.Fatalf("stale R1 reset must preserve R2 cooldown, got: %v", r2AcctA)
	}

	oneConnDB, err := store.Open(ctx, db.Pool().Config().ConnString(), 1, "opengent_app")
	if err != nil {
		t.Fatalf("open max_conns=1 store: %v", err)
	}
	defer oneConnDB.Close()

	r2RevID := r2Health.str("revision_id")
	oneConnCtx, oneConnCancel := context.WithTimeout(ctx, 10*time.Second)
	defer oneConnCancel()
	oneConnCtx = auth.WithIdentity(oneConnCtx, auth.Identity{UserID: adminUID})
	oneConnCtx = tenant.With(oneConnCtx, tenant.Scope{TenantID: w.tenantA, Role: authz.TenantAdmin})

	dispBeforeOne := auditCount(t, "resetModelRouteGroupCooldownDispatch", gid, "success")
	succBeforeOne := auditCount(t, "resetModelRouteGroupCooldown", gid, "success")
	failBeforeOne := auditCount(t, "resetModelRouteGroupCooldown", gid, "failure")

	oneConnSvc := service.NewModelRouteGroupService(oneConnDB, audit.NewRecorder(clock.Real{}), clock.Real{}).
		WithHealthClient(realHealthClient)
	oneView, err := oneConnSvc.ResetCooldown(oneConnCtx, gid, service.ResetRouteCooldownInput{
		ExpectedRevisionID: &r2RevID,
		ProviderID:         &pMain,
		AccountID:          &acctA,
	})
	if err != nil {
		t.Fatalf("max_conns=1 ResetCooldown (success path) failed: %v", err)
	}
	if oneView.ClearedCooldowns != 1 || oneView.RevisionID != r2RevID {
		t.Fatalf("max_conns=1 ResetCooldown unexpected view: %+v", oneView)
	}
	if auditCount(t, "resetModelRouteGroupCooldownDispatch", gid, "success") != dispBeforeOne+1 ||
		auditCount(t, "resetModelRouteGroupCooldown", gid, "success") != succBeforeOne+1 {
		t.Fatalf("max_conns=1 success path must persist both dispatch and terminal audits")
	}

	oneConnFailSvc := service.NewModelRouteGroupService(oneConnDB, audit.NewRecorder(clock.Real{}), clock.Real{}).
		WithHealthClient(&failingResetHealthClient{err: errors.New("simulated gateway outage")})
	_, err = oneConnFailSvc.ResetCooldown(oneConnCtx, gid, service.ResetRouteCooldownInput{
		ExpectedRevisionID: &r2RevID,
		ProviderID:         &pMain,
		AccountID:          &acctA,
	})
	if err == nil || errs.From(err).Code != errs.CodeUnavailable {
		t.Fatalf("max_conns=1 ResetCooldown (failure path) err = %v, want UNAVAILABLE", err)
	}
	if auditCount(t, "resetModelRouteGroupCooldownDispatch", gid, "success") != dispBeforeOne+2 ||
		auditCount(t, "resetModelRouteGroupCooldown", gid, "failure") != failBeforeOne+1 {
		t.Fatalf("max_conns=1 failure path must persist both dispatch and terminal failure audits")
	}
	var heldAdvisory int64
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND granted AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&heldAdvisory); err != nil {
		t.Fatalf("check pg_locks advisory: %v", err)
	}
	if heldAdvisory != 0 {
		t.Fatalf("expected 0 leaked advisory locks after ResetCooldown, got %d", heldAdvisory)
	}

	enteredFence := make(chan struct{})
	releaseFence := make(chan struct{})
	fencedSvc := service.NewModelRouteGroupService(db, audit.NewRecorder(clock.Real{}), clock.Real{}).
		WithHealthClient(&pausingResetHealthClient{inner: realHealthClient, entered: enteredFence, release: releaseFence})
	fencedDone := make(chan error, 1)
	go func() {
		rCtx := auth.WithIdentity(ctx, auth.Identity{UserID: adminUID})
		rCtx = tenant.With(rCtx, tenant.Scope{TenantID: w.tenantA, Role: authz.TenantAdmin})
		_, fErr := fencedSvc.ResetCooldown(rCtx, gid, service.ResetRouteCooldownInput{
			ExpectedRevisionID: &r2RevID,
			ProviderID:         &pMain,
			AccountID:          &acctA,
		})
		fencedDone <- fErr
	}()
	<-enteredFence

	var r3RevID string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
		gRow, err := q.GetModelRouteGroupForUpdate(ctx, sqlc.GetModelRouteGroupForUpdateParams{TenantID: w.tenantA, ID: gid})
		if err != nil {
			return err
		}
		prevRev, err := q.GetModelRouteRevision(ctx, sqlc.GetModelRouteRevisionParams{TenantID: w.tenantA, RouteGroupID: gid, ID: r2RevID})
		if err != nil {
			return err
		}
		nextNo, err := q.NextModelRouteRevisionNo(ctx, sqlc.NextModelRouteRevisionNoParams{TenantID: w.tenantA, RouteGroupID: gid})
		if err != nil {
			return err
		}
		r3RevID = ids.New(ids.ModelRouteRevision)
		if _, err := q.CreateModelRouteRevision(ctx, sqlc.CreateModelRouteRevisionParams{
			ID: r3RevID, TenantID: w.tenantA, RouteGroupID: gid, RevisionNo: nextNo,
			StrategySnapshot: prevRev.StrategySnapshot, MembersSnapshot: prevRev.MembersSnapshot,
			PublishedBy: prevRev.PublishedBy, PublishedAt: prevRev.PublishedAt,
		}); err != nil {
			return err
		}
		_, err = q.PublishModelRouteGroup(ctx, sqlc.PublishModelRouteGroupParams{
			TenantID: w.tenantA, ID: gid, ExpectedVersion: gRow.DraftVersion,
			RevisionID:  pgtype.Text{String: r3RevID, Valid: true},
			PublishedAt: prevRev.PublishedAt,
		})
		return err
	}); err != nil {
		t.Fatalf("simulate legacy publish R3: %v", err)
	}

	reqBodyR3 := `{"model":"claude-health","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"fresh-session-r3-fence-check"}]}`
	mReqR3, _ := http.NewRequest(http.MethodPost, "https://"+credAddr+"/m/anthropic/v1/messages", strings.NewReader(reqBodyR3))
	mReqR3.Header.Set("X-Api-Key", "og-ph-placeholder")
	mRespR3, err := instClient.Do(mReqR3)
	if err != nil {
		t.Fatalf("r3 inference call failed: %v", err)
	}
	_, _ = io.ReadAll(mRespR3.Body)
	_ = mRespR3.Body.Close()

	close(releaseFence)
	fencedErr := <-fencedDone
	if fencedErr == nil || errs.From(fencedErr).Code != errs.CodeConflict {
		t.Fatalf("in-flight R2 reset after R3 publish err = %v, want CONFLICT", fencedErr)
	}
	r3Health := c.do(http.MethodGet, "/model-route-groups/"+gid+"/health", nil, bearer(w.adminA), hA)
	expect(t, r3Health, http.StatusOK, "")
	var r3AcctA map[string]any
	for _, rawAcct := range r3Health.body["members"].([]any)[0].(map[string]any)["accounts"].([]any) {
		am := rawAcct.(map[string]any)
		if am["account_id"] == acctA {
			r3AcctA = am
			break
		}
	}
	if r3AcctA == nil || r3AcctA["status"] != "cooling" {
		t.Fatalf("Gateway revision fence failed: R3 acctA cooldown was cleared: %v", r3AcctA)
	}

	fixedAuditID := ids.New(ids.AuditLog)
	rec := audit.NewRecorder(clock.Real{})
	for range 2 {
		if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA, UserID: adminUID}, func(q *sqlc.Queries) error {
			aCtx := auth.WithIdentity(ctx, auth.Identity{UserID: adminUID})
			aCtx = tenant.With(aCtx, tenant.Scope{TenantID: w.tenantA, Role: authz.TenantAdmin})
			return rec.Record(aCtx, q, audit.Entry{
				ID:           fixedAuditID,
				Action:       "resetModelRouteGroupCooldown",
				ResourceType: "model_route_group",
				ResourceID:   gid,
				Result:       audit.ResultSuccess,
				Params:       map[string]any{"idempotent_test": true},
			})
		}); err != nil {
			t.Fatalf("idempotent audit record failed: %v", err)
		}
	}
	var dupCount int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE id = $1`, fixedAuditID).Scan(&dupCount)
	}); err != nil {
		t.Fatalf("count fixedAuditID: %v", err)
	}
	if dupCount != 1 {
		t.Fatalf("idempotent audit insert created %d rows, want 1", dupCount)
	}

	lockHolder, err := db.Pool().Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire lock holder: %v", err)
	}
	lockKey := "opengent.model_route_group:" + w.tenantA + ":" + gid
	if _, err := lockHolder.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1::text, 0))`, lockKey); err != nil {
		lockHolder.Release()
		t.Fatalf("take external advisory lock: %v", err)
	}
	const advisoryLockForKeySQL = `SELECT count(*) FROM pg_locks
		WHERE locktype = 'advisory'
		  AND granted = $2
		  AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
		  AND objsubid = 1
		  AND classid = (((hashtextextended($1::text, 0) >> 32) & 4294967295)::bigint)::oid
		  AND objid = ((hashtextextended($1::text, 0) & 4294967295)::bigint)::oid`
	var heldWhileLocked int64
	if err := db.Pool().QueryRow(ctx, advisoryLockForKeySQL, lockKey, true).Scan(&heldWhileLocked); err != nil {
		lockHolder.Release()
		t.Fatalf("verify held advisory lock visibility: %v", err)
	}
	if heldWhileLocked != 1 {
		lockHolder.Release()
		t.Fatalf("expected 1 held advisory lock for lockKey while locked, got %d", heldWhileLocked)
	}
	boundedSvc := service.NewModelRouteGroupService(db, audit.NewRecorder(clock.Real{}), clock.Real{}).
		WithHealthClient(realHealthClient).
		WithResetPrepareTimeout(200 * time.Millisecond)
	noDeadlineCtx := auth.WithIdentity(context.Background(), auth.Identity{UserID: adminUID})
	noDeadlineCtx = tenant.With(noDeadlineCtx, tenant.Scope{TenantID: w.tenantA, Role: authz.TenantAdmin})

	assertNoWaitingAdvisoryLocks := func(op string) {
		t.Helper()
		var waiting int64
		if err := db.Pool().QueryRow(ctx, advisoryLockForKeySQL, lockKey, false).Scan(&waiting); err != nil {
			t.Fatalf("check waiting advisory locks after %s: %v", op, err)
		}
		if waiting != 0 {
			t.Fatalf("expected 0 waiting (NOT granted) advisory locks after %s timeout while holder still holds lock, got %d", op, waiting)
		}
	}

	startWait := time.Now()
	_, waitErr := boundedSvc.ResetCooldown(noDeadlineCtx, gid, service.ResetRouteCooldownInput{
		ProviderID: &pMain,
		AccountID:  &acctA,
	})
	elapsedWait := time.Since(startWait)
	if waitErr == nil || errs.From(waitErr).Code != errs.CodeUnavailable {
		t.Fatalf("stalled ResetCooldown err = %v, want UNAVAILABLE", waitErr)
	}
	if elapsedWait > 3*time.Second {
		t.Fatalf("prepareTimeout did not bound ResetCooldown wait: took %v", elapsedWait)
	}
	assertNoWaitingAdvisoryLocks("ResetCooldown")

	newName := "Contended Name"
	for _, tc := range []struct {
		name string
		fn   func() error
	}{
		{"Publish", func() error { _, _, e := boundedSvc.Publish(noDeadlineCtx, gid, 1); return e }},
		{"Update", func() error {
			_, e := boundedSvc.Update(noDeadlineCtx, gid, service.RouteGroupInput{Name: &newName})
			return e
		}},
		{"Delete", func() error { return boundedSvc.Delete(noDeadlineCtx, gid) }},
	} {
		t0 := time.Now()
		opErr := tc.fn()
		if opErr == nil || errs.From(opErr).Code != errs.CodeUnavailable {
			t.Fatalf("stalled %s err = %v, want UNAVAILABLE", tc.name, opErr)
		}
		if dt := time.Since(t0); dt > 3*time.Second {
			t.Fatalf("lock_timeout did not bound %s wait: took %v", tc.name, dt)
		}
		assertNoWaitingAdvisoryLocks(tc.name)
	}

	if _, err := lockHolder.Exec(ctx, `SELECT pg_advisory_unlock(hashtextextended($1::text, 0))`, lockKey); err != nil {
		t.Fatalf("release external advisory lock: %v", err)
	}
	lockHolder.Release()
	if err := db.Pool().QueryRow(ctx, advisoryLockForKeySQL, lockKey, true).Scan(&heldAdvisory); err != nil {
		t.Fatalf("check pg_locks advisory after timeout: %v", err)
	}
	if heldAdvisory != 0 {
		t.Fatalf("expected 0 leaked advisory locks after lock wait timeout, got %d", heldAdvisory)
	}

	shortTimeoutDSN := db.Pool().Config().ConnString()
	sep := "?"
	if strings.Contains(shortTimeoutDSN, "?") {
		sep = "&"
	}
	shortTimeoutDB, err := store.Open(ctx, shortTimeoutDSN+sep+"lock_timeout=80ms", 2, "opengent_app")
	if err != nil {
		t.Fatalf("open lock_timeout=80ms store: %v", err)
	}
	defer shortTimeoutDB.Close()

	memberBlocker, err := db.Pool().Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire memberBlocker: %v", err)
	}
	blockerTx, err := memberBlocker.Begin(ctx)
	if err != nil {
		memberBlocker.Release()
		t.Fatalf("begin memberBlocker tx: %v", err)
	}
	if _, err := blockerTx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, w.tenantA); err != nil {
		_ = blockerTx.Rollback(ctx)
		memberBlocker.Release()
		t.Fatalf("set scope on memberBlocker: %v", err)
	}
	if _, err := blockerTx.Exec(ctx, `SELECT id FROM model_route_members WHERE tenant_id = $1 AND route_group_id = $2 FOR UPDATE`, w.tenantA, gid); err != nil {
		_ = blockerTx.Rollback(ctx)
		memberBlocker.Release()
		t.Fatalf("lock model_route_members row: %v", err)
	}

	shortSvc := service.NewModelRouteGroupService(shortTimeoutDB, audit.NewRecorder(clock.Real{}), clock.Real{})
	updCtx, updCancel := context.WithTimeout(ctx, 2*time.Second)
	updCtx = auth.WithIdentity(updCtx, auth.Identity{UserID: adminUID})
	updCtx = tenant.With(updCtx, tenant.Scope{TenantID: w.tenantA, Role: authz.TenantAdmin})
	updStart := time.Now()
	_, updErr := shortSvc.Update(updCtx, gid, service.RouteGroupInput{
		Members: &[]domain.RouteMember{
			{ProviderID: pMain, BackendModel: "claude-health-5", Protocol: "anthropic", Weight: 2},
		},
	})
	updElapsed := time.Since(updStart)
	updCancel()
	_ = blockerTx.Rollback(ctx)
	memberBlocker.Release()
	if updErr == nil || errs.From(updErr).Code != errs.CodeUnavailable {
		t.Fatalf("expected Update to fail with UNAVAILABLE on locked model_route_members under 80ms session lock_timeout, got: %v", updErr)
	}
	if updElapsed >= 600*time.Millisecond {
		t.Fatalf("Update disabled session 80ms lock_timeout after acquiring route group lock: took %v (err=%v)", updElapsed, updErr)
	}

	stopGW()
	gwStopped = true

	offlineDraftHealth := c.do(http.MethodGet, "/model-route-groups/"+draftOnlyGID+"/health", nil, bearer(w.adminA), hA)
	expect(t, offlineDraftHealth, http.StatusOK, "")
	if offlineDraftHealth.body["gateway_reachable"] != false {
		t.Fatalf("draft group must report gateway_reachable=false when gateway stopped: %s", offlineDraftHealth.raw())
	}

	offlineHealth := c.do(http.MethodGet, "/model-route-groups/"+gid+"/health", nil, bearer(w.adminA), hA)
	expect(t, offlineHealth, http.StatusOK, "")
	if offlineHealth.body["gateway_reachable"] != false {
		t.Fatalf("expected gateway_reachable=false when gateway stopped: %s", offlineHealth.raw())
	}
	mOff := offlineHealth.body["members"].([]any)[0].(map[string]any)
	if mOff["status"] != "unknown" {
		t.Fatalf("expected member status=unknown when gateway stopped, got %v", mOff["status"])
	}
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":reset-cooldown", map[string]any{}, bearer(w.adminA), hA),
		http.StatusServiceUnavailable, "UNAVAILABLE")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+zeroGID+":reset-cooldown", map[string]any{}, bearer(w.adminA), hA),
		http.StatusServiceUnavailable, "UNAVAILABLE")

	pSingleURL := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"name":              "Single Chat URL Provider",
		"plugin_key":        "opengent",
		"upstream_provider": "openai_compatible",
		"base_api":          "chat",
		"chat_base_url":     "https://single-chat.example.com/v1",
	}, bearer(w.adminA), hA)
	expect(t, pSingleURL, http.StatusCreated, "")
	singleID := pSingleURL.str("id")
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+singleID, map[string]any{
		"chat_base_url": "",
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	gotSingle := c.do(http.MethodGet, "/model-gateway/providers/"+singleID, nil, bearer(w.adminA), hA)
	expect(t, gotSingle, http.StatusOK, "")
	if gotSingle.str("chat_base_url") != "https://single-chat.example.com/v1" {
		t.Fatalf("failed PATCH mutated chat_base_url: %s", gotSingle.raw())
	}
}

type cancelMidResetHealthClient struct {
	inner  service.ModelRouteHealthClient
	cancel context.CancelFunc
}

func (c *cancelMidResetHealthClient) RouteGroupHealth(ctx context.Context, req gateway.RouteHealthRequest) (gateway.RouteHealthResponse, error) {
	return c.inner.RouteGroupHealth(ctx, req)
}

func (c *cancelMidResetHealthClient) ResetRouteGroupCooldown(ctx context.Context, req gateway.RouteResetCooldownRequest) (gateway.RouteResetCooldownResponse, error) {
	c.cancel()
	return c.inner.ResetRouteGroupCooldown(ctx, req)
}

type pausingResetHealthClient struct {
	inner   service.ModelRouteHealthClient
	entered chan struct{}
	release chan struct{}
}

func (c *pausingResetHealthClient) RouteGroupHealth(ctx context.Context, req gateway.RouteHealthRequest) (gateway.RouteHealthResponse, error) {
	return c.inner.RouteGroupHealth(ctx, req)
}

func (c *pausingResetHealthClient) ResetRouteGroupCooldown(ctx context.Context, req gateway.RouteResetCooldownRequest) (gateway.RouteResetCooldownResponse, error) {
	close(c.entered)
	<-c.release
	return c.inner.ResetRouteGroupCooldown(ctx, req)
}

type failingResetHealthClient struct {
	err error
}

func (c *failingResetHealthClient) RouteGroupHealth(context.Context, gateway.RouteHealthRequest) (gateway.RouteHealthResponse, error) {
	return gateway.RouteHealthResponse{}, c.err
}

func (c *failingResetHealthClient) ResetRouteGroupCooldown(context.Context, gateway.RouteResetCooldownRequest) (gateway.RouteResetCooldownResponse, error) {
	return gateway.RouteResetCooldownResponse{}, c.err
}
