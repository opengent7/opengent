//go:build integration

package test

import (
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/telemetry"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

func gatherMetricValue(t *testing.T, reg *prometheus.Registry, metricName string, wantLabels map[string]string) float64 {
	t.Helper()
	mfs, err := reg.Gather()
	require.NoError(t, err)
	for _, mf := range mfs {
		if mf.GetName() != metricName {
			continue
		}
		for _, m := range mf.GetMetric() {
			matched := true
			for k, want := range wantLabels {
				found := false
				for _, lp := range m.GetLabel() {
					if lp.GetName() == k && lp.GetValue() == want {
						found = true
						break
					}
				}
				if !found {
					matched = false
					break
				}
			}
			if !matched {
				continue
			}
			if m.Counter != nil {
				return m.Counter.GetValue()
			}
			if m.Gauge != nil {
				return m.Gauge.GetValue()
			}
		}
	}
	return 0
}

// TestGatewayAsyncEvalPayloadQueueEpochFencingAndGracefulDrain proves against real PostgreSQL,
// real mTLS Gateway (app.NewCredentialProxy), and real Prometheus metrics:
//  1. Production NewCredentialProxy wires *gateway.AsyncEvalPayloadQueue + shared InvariantMetrics.
//  2. Async capture persists scrubbed, encrypted payloads for an ephemeral agent_eval instance.
//  3. When suite capture is disabled (purging payloads) and even RE-ENABLED while a /m/ request is
//     in flight, the late async write carrying the pre-toggle epoch is strictly fenced (0 resurrected
//     rows) and increments opengent_invariant_violation_total{name="body_capture_epoch_fence"} and
//     opengent_model_gateway_eval_payload_events_total{outcome="fenced"}.
//  4. proxy.Close(drainCtx) deterministically flushes buffered payloads to PostgreSQL before returning.
func TestGatewayAsyncEvalPayloadQueueEpochFencingAndGracefulDrain(t *testing.T) {
	const evalMasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = evalMasterKey
		cfg.Lifecycle.IdleCheckInterval = time.Hour
		cfg.ModelGateway.Enabled = true
	})
	ctx := context.Background()
	c, w := lp.c, lp.w
	hA := tenantHeader(w.slugA)

	origMGSettings, err := db.Queries().GetModelGatewaySettings(ctx)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Pool().Exec(ctx, `UPDATE platform_settings SET model_gateway_settings = $1 WHERE id = 'default'`, origMGSettings)
	})

	_, targetID, _ := lp.setupFakeNode(t)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	adminID := mustUserID(t, c, w.adminA)

	// Controllable upstream: lets us pause request #2 mid-flight after Gateway has pinned the 3 epochs.
	var (
		upMu       sync.Mutex
		pauseNext  bool
		inUpstream chan struct{}
		releaseUp  chan struct{}
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		upMu.Lock()
		shouldPause := pauseNext
		if shouldPause {
			pauseNext = false
		}
		inCh := inUpstream
		relCh := releaseUp
		upMu.Unlock()
		if shouldPause {
			close(inCh)
			<-relCh
		}
		rw.Header().Set("Content-Type", "application/json")
		tag := "turn-ok"
		if strings.Contains(string(bodyBytes), "stale-epoch") {
			tag = "stale-response-must-not-persist"
		} else if strings.Contains(string(bodyBytes), "fresh-after-reenable") {
			tag = "fresh-response-after-drain"
		}
		_, _ = rw.Write([]byte(`{"id":"chatcmpl-async","object":"chat.completion","model":"eval-model","choices":[{"index":0,"message":{"role":"assistant","content":"` + tag + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
	}))
	t.Cleanup(upstream.Close)

	// Seed provider, account, model, and published route group pointing to our fake upstream.
	gwProvResp := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "eval-async-gw-" + uniqueSlug("gw"),
		"upstream_provider": "openai", "upstream_base_url": "https://upstream.example.com",
	}, bearer(w.adminA), hA)
	expect(t, gwProvResp, http.StatusCreated, "")
	gwProvID := gwProvResp.str("id")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+gwProvID+"/accounts", map[string]any{
		"account_label": "acct", "auth_kind": "api_key", "api_key": "sk-eval-async-0001",
	}, bearer(w.adminA), hA), http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+gwProvID+"/models", map[string]any{
		"backend_model": "eval-model", "model_slug": "eval-async-slug", "protocols": []string{"chat"},
	}, bearer(w.adminA), hA), http.StatusCreated, "")
	rgResp := c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "eval-async-rg-" + uniqueSlug("rg"), "model_slug": "eval-async-slug",
		"members": []any{map[string]any{"provider_id": gwProvID, "backend_model": "eval-model", "protocol": "chat"}},
	}, bearer(w.adminA), hA)
	expect(t, rgResp, http.StatusCreated, "")
	rgID := rgResp.str("id")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+rgID+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), hA), http.StatusOK, "")
	execSQL(t, store.Scope{TenantID: w.tenantA},
		`UPDATE model_gateway_providers SET upstream_base_url = $3 WHERE tenant_id = $1 AND id = $2`,
		w.tenantA, gwProvID, upstream.URL)
	syncGatewayProviderSecretBindingsForTest(t, w.tenantA, gwProvID)

	// Enable all 3 capture gates (platform + tenant eval_body_capture + suite).
	expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{
		"allow_body_capture": true,
	}, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level":          "standard",
		"allow_member_capabilities":  true,
		"model_gateway_body_capture": false,
		"eval_body_capture":          true,
	}, bearer(w.adminA)), http.StatusOK, "")

	suiteResp := c.do(http.MethodPost, "/eval/suites", map[string]any{
		"project_id":  w.p1,
		"name":        "async-queue-suite-" + uniqueSlug("s"),
		"seed_kind":   "git_ref",
		"seed_ref":    "https://example.com/repo.git@v1",
		"seed_digest": "sha256:asyncseed0001",
	}, bearer(w.adminA), hA)
	expect(t, suiteResp, http.StatusCreated, "")
	suiteID := suiteResp.str("id")
	expect(t, c.do(http.MethodPut, "/eval/suites/"+suiteID+"/capture", map[string]any{"capture_enabled": true}, bearer(w.adminA), hA), http.StatusOK, "")

	runResp := c.do(http.MethodPost, "/eval/suites/"+suiteID+"/runs", map[string]any{
		"verdict_mode": "advisory",
		"arms": []any{
			map[string]any{"arm_key": "control", "route_group_id": rgID, "max_concurrency": 1},
		},
	}, bearer(w.adminA), hA)
	expect(t, runResp, http.StatusCreated, "")
	runID := runResp.str("id")

	require.NoError(t, db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{ProjectID: w.p1, TenantID: w.tenantA, UserID: adminID, Role: "project_member"})
		return err
	}))
	trialResp := c.do(http.MethodPost, "/eval/runs/"+runID+"/trials", map[string]any{
		"arm":       map[string]any{"arm_key": "control", "route_group_id": rgID, "max_concurrency": 1},
		"target_id": targetID,
	}, bearer(w.adminA), hA)
	expect(t, trialResp, http.StatusCreated, "")
	trialID := trialResp.str("id")
	evalInstID := trialResp.str("instance_id")
	lp.waitState(t, evalInstID, "running")

	// Build real production CredentialProxy and verify AsyncEvalPayloadQueue + Metrics wiring.
	discard := slog.New(slog.DiscardHandler)
	gcfg := &config.Gateway{
		Tunnel:  config.Tunnel{ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: evalMasterKey},
		ModelGateway: config.ModelGateway{
			Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute,
			MaxAttempts: 1, AffinityTTL: time.Hour,
		},
	}
	proxy, err := app.NewCredentialProxy(gcfg, db, lp.built.CA, clock.Real{}, discard)
	require.NoError(t, err)
	require.NotNil(t, proxy.ModelGateway)
	asyncQueue, ok := proxy.ModelGateway.EvalPayloads.(*gateway.AsyncEvalPayloadQueue)
	require.True(t, ok, "production NewCredentialProxy must wire *gateway.AsyncEvalPayloadQueue")

	reg := prometheus.NewRegistry()
	require.NoError(t, proxy.ModelGateway.Metrics.Register(reg))

	dynCert, err := pki.NewDynamicServerCert(lp.built.CA, []string{"localhost"}, time.Hour)
	require.NoError(t, err)
	credSrv := httptest.NewUnstartedServer(proxy)
	credSrv.TLS = &tls.Config{
		MinVersion:     tls.VersionTLS13,
		GetCertificate: dynCert.GetCertificate,
		ClientAuth:     tls.RequireAndVerifyClientCert,
		ClientCAs:      lp.built.CA.Pool(),
	}
	credSrv.StartTLS()
	credClosed := false
	closeCredAndProxy := func() {
		if credClosed {
			return
		}
		credClosed = true
		credSrv.Close()
		drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, proxy.Close(drainCtx))
	}
	t.Cleanup(closeCredAndProxy)

	// Enroll ephemeral trial instance mTLS identity.
	install := service.InstallInfo{
		EnrollAddr:    lp.enrollAddr,
		ServerName:    "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()),
	}
	env, err := service.NewInstanceTunnelService(db, clock.Real{}, install, discard).
		BootstrapEnv(ctx, sqlc.AgentInstance{ID: evalInstID, TenantID: w.tenantA}, false)
	require.NoError(t, err)
	identity, err := runtimeagent.LoadOrEnrollIdentity(ctx, runtimeagent.IdentityConfig{
		InstanceID: evalInstID, EnrollAddr: lp.enrollAddr, ServerName: "localhost",
		CAFingerprint: install.CAFingerprint, Token: env[service.EnvTunnelToken],
		Dir: filepath.Join(t.TempDir(), "eval-async-id"), Version: "test", Logger: discard,
	})
	require.NoError(t, err)
	credClient, err := identity.CredentialClient("localhost", "")
	require.NoError(t, err)

	sendTurn := func(prompt string) {
		t.Helper()
		reqBody := `{"model":"eval-async-slug","stream":false,"messages":[{"role":"user","content":"` + prompt + `"}]}`
		req, rerr := http.NewRequestWithContext(ctx, http.MethodPost, credSrv.URL+"/m/chat/v1/chat/completions", strings.NewReader(reqBody))
		require.NoError(t, rerr)
		req.Header.Set("Authorization", "Bearer og-ph-eval")
		req.Header.Set("Content-Type", "application/json")
		resp, derr := credClient.Do(req)
		require.NoError(t, derr)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	}

	// 1. Baseline turn: async worker persists payload to PostgreSQL.
	sendTurn("baseline-turn-1")
	eventually(t, "baseline async payload persisted", func() bool {
		return asyncQueue.Stats().Persisted == 1
	})
	p1 := c.do(http.MethodGet, "/eval/trials/"+trialID+"/payloads", nil, bearer(w.adminA), hA)
	expect(t, p1, http.StatusOK, "")
	require.Len(t, items(p1), 1)

	// 2. Race test: pause request #2 AFTER Gateway pinned pre-toggle epochs, then toggle suite capture
	//    OFF (purging baseline payload + bumping epoch) AND BACK ON (bumping epoch again while live gate is ON),
	//    then release request #2. Async worker MUST fence request #2 -> 0 rows resurrected + metrics incremented!
	inUpstream = make(chan struct{})
	releaseUp = make(chan struct{})
	upMu.Lock()
	pauseNext = true
	upMu.Unlock()

	turn2Done := make(chan struct{})
	go func() {
		defer close(turn2Done)
		sendTurn("stale-epoch-must-not-resurrect")
	}()
	select {
	case <-inUpstream:
	case <-time.After(5 * time.Second):
		t.Fatal("request #2 did not reach upstream")
	}

	// Disable capture (purges baseline payload + bumps suite capture_epoch) then re-enable it.
	offResp := c.do(http.MethodPut, "/eval/suites/"+suiteID+"/capture", map[string]any{"capture_enabled": false}, bearer(w.adminA), hA)
	expect(t, offResp, http.StatusOK, "")
	require.Equal(t, float64(1), offResp.body["purged_payload_rows"])
	expect(t, c.do(http.MethodPut, "/eval/suites/"+suiteID+"/capture", map[string]any{"capture_enabled": true}, bearer(w.adminA), hA), http.StatusOK, "")

	close(releaseUp)
	select {
	case <-turn2Done:
	case <-time.After(5 * time.Second):
		t.Fatal("request #2 did not complete after releasing upstream")
	}

	eventually(t, "late async stale-epoch write fenced", func() bool {
		return asyncQueue.Stats().Fenced == 1
	})
	pAfterFence := c.do(http.MethodGet, "/eval/trials/"+trialID+"/payloads", nil, bearer(w.adminA), hA)
	expect(t, pAfterFence, http.StatusOK, "")
	require.Empty(t, items(pAfterFence), "late async write must NEVER resurrect purged payloads after epoch bump")

	require.Equal(t, float64(1), gatherMetricValue(t, reg, "opengent_invariant_violation_total", map[string]string{
		"name": telemetry.InvariantBodyCaptureEpochFence,
	}), "epoch-fenced async write must increment opengent_invariant_violation_total{name=body_capture_epoch_fence}")
	require.Equal(t, float64(1), gatherMetricValue(t, reg, "opengent_model_gateway_eval_payload_events_total", map[string]string{
		"outcome": "fenced",
	}))

	// 3. Fresh turn under the new epoch + immediate graceful Close drain: NO polling needed after Close()!
	sendTurn("fresh-after-reenable")
	closeCredAndProxy()

	st := asyncQueue.Stats()
	require.Equal(t, int64(3), st.Enqueued)
	require.Equal(t, int64(2), st.Persisted)
	require.Equal(t, int64(1), st.Fenced)
	require.Equal(t, int64(0), st.Errors)
	require.Equal(t, 0, st.QueuedItems)
	require.Equal(t, int64(0), st.QueuedBytes)
	require.Equal(t, float64(0), gatherMetricValue(t, reg, "opengent_model_gateway_eval_payload_queue_depth", nil))
	require.Equal(t, float64(0), gatherMetricValue(t, reg, "opengent_model_gateway_eval_payload_queue_bytes", nil))
	require.Equal(t, float64(2), gatherMetricValue(t, reg, "opengent_model_gateway_eval_payload_events_total", map[string]string{
		"outcome": "persisted",
	}))

	pFinal := c.do(http.MethodGet, "/eval/trials/"+trialID+"/payloads", nil, bearer(w.adminA), hA)
	expect(t, pFinal, http.StatusOK, "")
	require.Len(t, items(pFinal), 1)
	require.Contains(t, items(pFinal)[0]["request_body"], "fresh-after-reenable")
	require.Contains(t, items(pFinal)[0]["response_body"], "fresh-response-after-drain")
}
