//go:build integration

package test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/eval"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

func TestEvalProductionWiringEndToEnd(t *testing.T) {
	const evalMasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = evalMasterKey
		cfg.Lifecycle.IdleCheckInterval = time.Hour
		cfg.ModelGateway.Enabled = true
		cfg.ModelGateway.PublicURL = vkPublicURL
	})
	ctx := context.Background()
	c, w := lp.c, lp.w
	hA := tenantHeader(w.slugA)
	require.NotNil(t, lp.built.Evals, "app.BuildServer must wire eval.Service")

	// Preserve platform model-gateway settings across test runs.
	origMGSettings, err := db.Queries().GetModelGatewaySettings(ctx)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Pool().Exec(ctx, `UPDATE platform_settings SET model_gateway_settings = $1 WHERE id = 'default'`, origMGSettings)
	})

	// 1. Seed a real execution target backed by a fake node (so provisioned trial sandboxes truly reach
	//    running and are purged on release), runtime, upstream fake LLM, and published route group.
	_, targetID, _ := lp.setupFakeNode(t)
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	ownerID := mustUserID(t, c, w.memberA)
	adminID := mustUserID(t, c, w.adminA)

	const leakedUpstreamSecret = "sk-proj-evalSecret1234567890"
	const leakedPromptSecret = "ghp_evalPromptSecret0123456789abcdef"
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write([]byte(`{"id":"chatcmpl-eval-1","object":"chat.completion","model":"eval-model","choices":[{"index":0,"message":{"role":"assistant","content":"answer with ` + leakedUpstreamSecret + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":18,"completion_tokens":7,"total_tokens":25}}`))
	}))
	t.Cleanup(upstream.Close)

	gwProvResp := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "eval-native-" + uniqueSlug("gw"),
		"upstream_provider": "openai", "upstream_base_url": "https://upstream.example.com",
	}, bearer(w.adminA), hA)
	expect(t, gwProvResp, http.StatusCreated, "")
	gwProvID := gwProvResp.str("id")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+gwProvID+"/accounts", map[string]any{
		"account_label": "eval-acct", "auth_kind": "api_key", "api_key": "sk-eval-upstream-0001",
	}, bearer(w.adminA), hA), http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+gwProvID+"/models", map[string]any{
		"backend_model": "eval-model", "model_slug": "eval-slug", "protocols": []string{"chat"},
	}, bearer(w.adminA), hA), http.StatusCreated, "")
	rgResp := c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "eval-rg-" + uniqueSlug("rg"), "model_slug": "eval-slug",
		"members": []any{map[string]any{"provider_id": gwProvID, "backend_model": "eval-model", "protocol": "chat"}},
	}, bearer(w.adminA), hA)
	expect(t, rgResp, http.StatusCreated, "")
	rgID := rgResp.str("id")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+rgID+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), hA), http.StatusOK, "")
	execSQL(t, store.Scope{TenantID: w.tenantA},
		`UPDATE model_gateway_providers SET upstream_base_url = $3 WHERE tenant_id = $1 AND id = $2`,
		w.tenantA, gwProvID, upstream.URL)
	syncGatewayProviderSecretBindingsForTest(t, w.tenantA, gwProvID)

	// 2. Suite CRUD + RBAC check (member denied, admin allowed).
	suitePayload := map[string]any{
		"project_id":  w.p1,
		"name":        "prod-wired-suite-" + uniqueSlug("s"),
		"description": "End-to-end wired AgentEval suite",
		"seed_kind":   "git_ref",
		"seed_ref":    "https://example.com/repo.git@v1",
		"seed_digest": "sha256:seedwired0001",
	}
	expect(t, c.do(http.MethodPost, "/eval/suites", suitePayload, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	suiteResp := c.do(http.MethodPost, "/eval/suites", suitePayload, bearer(w.adminA), hA)
	expect(t, suiteResp, http.StatusCreated, "")
	suiteID := suiteResp.str("id")
	require.False(t, suiteResp.body["capture_enabled"].(bool))

	listSuites := c.do(http.MethodGet, "/eval/suites?project_id="+w.p1, nil, bearer(w.adminA), hA)
	expect(t, listSuites, http.StatusOK, "")
	require.NotEmpty(t, items(listSuites))
	expect(t, c.do(http.MethodGet, "/eval/suites/"+suiteID, nil, bearer(w.adminA), hA), http.StatusOK, "")

	// 3. 3-level capture gate: blocked while platform/tenant switches are off; enabled independently of model_gateway_body_capture.
	expect(t, c.do(http.MethodPut, "/eval/suites/"+suiteID+"/capture", map[string]any{"capture_enabled": true}, bearer(w.adminA), hA),
		http.StatusConflict, "INVALID_STATE")
	expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{
		"allow_body_capture": true,
	}, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level":          "standard",
		"allow_member_capabilities":  true,
		"allow_model_virtual_keys":   true,
		"model_gateway_body_capture": false, // explicitly OFF to prove eval_body_capture independence!
		"eval_body_capture":          true,
	}, bearer(w.adminA)), http.StatusOK, "")
	capOnResp := c.do(http.MethodPut, "/eval/suites/"+suiteID+"/capture", map[string]any{"capture_enabled": true}, bearer(w.adminA), hA)
	expect(t, capOnResp, http.StatusOK, "")
	suiteObj := capOnResp.body["suite"].(map[string]any)
	require.True(t, suiteObj["capture_enabled"].(bool))

	// 4. Start Run: shadow_duplicate rejected (D-144 (e)); valid A/B arms accepted.
	expect(t, c.do(http.MethodPost, "/eval/suites/"+suiteID+"/runs", map[string]any{
		"verdict_mode": "advisory",
		"arms": []any{
			map[string]any{"arm_key": "shadow", "route_group_id": rgID, "shadow_duplicate": true},
		},
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	runResp := c.do(http.MethodPost, "/eval/suites/"+suiteID+"/runs", map[string]any{
		"verdict_mode": "advisory",
		"arms": []any{
			map[string]any{"arm_key": "control", "route_group_id": rgID, "max_concurrency": 1},
		},
	}, bearer(w.adminA), hA)
	expect(t, runResp, http.StatusCreated, "")
	runID := runResp.str("id")
	expect(t, c.do(http.MethodGet, "/eval/suites/"+suiteID+"/runs", nil, bearer(w.adminA), hA), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/eval/runs/"+runID, nil, bearer(w.adminA), hA), http.StatusOK, "")

	// 5. Claim Trial: nonexistent target rejected (zero Fleet auto-scaling); existing target + ephemeral instance accepted.
	expect(t, c.do(http.MethodPost, "/eval/runs/"+runID+"/trials", map[string]any{
		"arm":       map[string]any{"arm_key": "control", "route_group_id": rgID, "max_concurrency": 1},
		"target_id": ids.New(ids.Target),
	}, bearer(w.adminA), hA), http.StatusConflict, "INVALID_STATE")

	// Red line: even the internal (non-HTTP) binding path must never accept a member's durable
	// (owner-private) instance; the HTTP API no longer accepts instance_id at all.
	durableInstID := ids.New(ids.Instance)
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		_, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: durableInstID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: ownerID,
			Name: "member-" + durableInstID[len(durableInstID)-6:], InstanceClass: "standard-2c4g",
			TargetID:  pgtype.Text{String: targetID, Valid: true},
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		})
		return err
	}))
	controlArm := eval.ArmSpec{ArmKey: "control", RouteGroupID: rgID, MaxConcurrency: 1}
	_, err = lp.built.Evals.ClaimTrial(ctx, eval.ClaimTrialInput{
		TenantID: w.tenantA, ProjectID: w.p1, RunID: runID, SuiteID: suiteID, ActorID: adminID,
		Arm: controlArm, TargetID: targetID, InstanceID: durableInstID,
	})
	require.Error(t, err)
	require.Equal(t, errs.CodeInvalidArgument, errs.From(err).Code)

	// Production path: claiming a trial provisions a fresh ephemeral sandbox on the existing target,
	// with its immutable lease pinned to (agent_eval, trial_id) in the same transaction. The claiming
	// admin owns the sandbox and must be a project member (Gateway owner_in_project rule).
	claimBody := map[string]any{
		"arm":       map[string]any{"arm_key": "control", "route_group_id": rgID, "max_concurrency": 1},
		"target_id": targetID,
	}
	expect(t, c.do(http.MethodPost, "/eval/runs/"+runID+"/trials", claimBody, bearer(w.adminA), hA), http.StatusConflict, "INVALID_STATE")
	require.NoError(t, db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{ProjectID: w.p1, TenantID: w.tenantA, UserID: adminID, Role: "project_member"})
		return err
	}))
	trialResp := c.do(http.MethodPost, "/eval/runs/"+runID+"/trials", claimBody, bearer(w.adminA), hA)
	expect(t, trialResp, http.StatusCreated, "")
	trialID := trialResp.str("id")
	evalInstID := trialResp.str("instance_id")
	require.NotEmpty(t, evalInstID, "claimEvalTrial must provision a trial sandbox")
	var provisioned sqlc.AgentInstance
	var provLease sqlc.EphemeralInstanceLease
	require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		var qerr error
		if provisioned, qerr = q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: w.tenantA, ID: evalInstID}); qerr != nil {
			return qerr
		}
		provLease, qerr = q.GetEphemeralLeaseByInstance(ctx, sqlc.GetEphemeralLeaseByInstanceParams{TenantID: w.tenantA, InstanceID: evalInstID})
		return qerr
	}))
	require.Equal(t, domain.DataClassEphemeral, provisioned.DataClass)
	require.Equal(t, adminID, provisioned.OwnerID, "trial sandbox is owned by the claiming admin, never a member")
	require.Equal(t, targetID, provisioned.TargetID.String)
	require.Equal(t, domain.EphemeralOwnerAgentEval, provLease.OwnerKind)
	require.Equal(t, trialID, provLease.OwnerRefID)
	require.WithinDuration(t, time.Now().Add(eval.DefaultTrialInstanceLifetime), provLease.ExpiresAt.Time, 5*time.Minute)
	lp.waitState(t, evalInstID, "running")
	// Trial sandboxes never show up in the member-facing instance list.
	for _, it := range items(c.do(http.MethodGet, "/instances?project_id="+w.p1, nil, bearer(w.adminA), hA)) {
		require.NotEqual(t, evalInstID, it["id"])
	}

	// 6. Real Gateway /m/ call from mTLS ephemeral agent_eval instance + real virtual-key /m/ call.
	credAddr := freeLocalAddr(t)
	gcfg := &config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: credAddr, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: evalMasterKey},
		ModelGateway: config.ModelGateway{
			Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute,
			MaxAttempts: 1, AffinityTTL: time.Hour, PublicURL: vkPublicURL,
		},
	}
	discard := slog.New(slog.DiscardHandler)
	stopCred, _, err := app.ServeCredentials(gcfg, db, lp.built.CA, clock.Real{}, discard)
	require.NoError(t, err)
	t.Cleanup(stopCred)
	eventually(t, "eval credential proxy listening", func() bool {
		conn, derr := net.Dial("tcp", credAddr)
		if derr == nil {
			_ = conn.Close()
		}
		return derr == nil
	})

	// Enroll ephemeral instance via mTLS bootstrap and send a real /m/chat/v1/chat/completions request.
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
		Dir: filepath.Join(t.TempDir(), "eval-identity"), Version: "test", Logger: discard,
	})
	require.NoError(t, err)
	credClient, err := identity.CredentialClient("localhost", "")
	require.NoError(t, err)

	evalReqBody := `{"model":"eval-slug","stream":false,"messages":[{"role":"user","content":"solve with ` + leakedPromptSecret + `"}]}`
	req, err := http.NewRequest(http.MethodPost, "https://"+credAddr+"/m/chat/v1/chat/completions", strings.NewReader(evalReqBody))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer og-ph-eval")
	req.Header.Set("Content-Type", "application/json")
	resp, err := credClient.Do(req)
	require.NoError(t, err)
	gwBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, string(gwBody))

	// Virtual key call through ModelKeyEntry must NEVER be written to eval_trial_payloads.
	proxy, err := app.NewCredentialProxy(gcfg, db, lp.built.CA, clock.Real{}, discard)
	require.NoError(t, err)
	entryHandler, err := app.NewModelKeyEntry(gcfg.ModelGateway, proxy, db, clock.Real{}, discard)
	require.NoError(t, err)
	entrySrv := httptest.NewServer(entryHandler)
	t.Cleanup(entrySrv.Close)
	vkResp := c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1, "name": "eval-vk"}, bearer(w.memberA), hA)
	expect(t, vkResp, http.StatusCreated, "")
	vkReq, err := http.NewRequest(http.MethodPost, entrySrv.URL+"/m/chat/v1/chat/completions",
		strings.NewReader(`{"model":"eval-slug","stream":false,"messages":[{"role":"user","content":"virtual-key-call"}]}`))
	require.NoError(t, err)
	vkReq.Header.Set("Authorization", "Bearer "+vkResp.str("token"))
	vkReq.Header.Set("Content-Type", "application/json")
	vkHTTPResp, err := http.DefaultClient.Do(vkReq)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, vkHTTPResp.Body)
	_ = vkHTTPResp.Body.Close()
	require.Equal(t, http.StatusOK, vkHTTPResp.StatusCode)

	// 7. Read decrypted trial payloads via HTTP API: verify scrubbing + single mTLS payload + audit log.
	var payloadsResp response
	eventually(t, "eval trial payload captured by Gateway", func() bool {
		payloadsResp = c.do(http.MethodGet, "/eval/trials/"+trialID+"/payloads", nil, bearer(w.adminA), hA)
		return payloadsResp.status == http.StatusOK && len(items(payloadsResp)) == 1
	})
	payloadItem := items(payloadsResp)[0]
	reqStr, _ := payloadItem["request_body"].(string)
	respStr, _ := payloadItem["response_body"].(string)
	require.Contains(t, reqStr, "[REDACTED")
	require.NotContains(t, reqStr, leakedPromptSecret)
	require.Contains(t, respStr, "[REDACTED")
	require.NotContains(t, respStr, leakedUpstreamSecret)

	// Verify readEvalTrialPayloads emitted an audit_logs entry (queried under tenant RLS scope).
	var readAuditCount int64
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT COUNT(*) FROM audit_logs WHERE tenant_id = $1 AND action = 'readEvalTrialPayloads' AND resource_id = $2`,
			w.tenantA, trialID).Scan(&readAuditCount)
	}))
	require.GreaterOrEqual(t, readAuditCount, int64(1))

	// 8. Tenant-private recorded fixture candidate (secret scan clean) + human approval gate.
	fixResp := c.do(http.MethodPost, "/eval/suites/"+suiteID+"/fixtures", map[string]any{
		"source_trial_id": trialID,
		"source_kind":     "eval_trial",
		"name":            "recorded-golden-v1",
	}, bearer(w.adminA), hA)
	expect(t, fixResp, http.StatusCreated, "")
	fixtureID := fixResp.str("id")
	require.Equal(t, "clean", fixResp.str("secret_scan_status"))
	require.True(t, strings.HasPrefix(fixResp.str("fixture_digest"), "sha256:"))

	listFix := c.do(http.MethodGet, "/eval/suites/"+suiteID+"/fixtures", nil, bearer(w.adminA), hA)
	expect(t, listFix, http.StatusOK, "")
	require.Len(t, items(listFix), 1)

	approveResp := c.do(http.MethodPost, "/eval/fixtures/"+fixtureID+":approve", nil, bearer(w.adminA), hA)
	expect(t, approveResp, http.StatusOK, "")
	require.NotEmpty(t, approveResp.str("approved_by"))

	// 9. Complete Trial (aggregates real L5 /m/ ledger!) & Finish Run (advisory comparison summary).
	eventually(t, "L5 llm_usage_events flushed for eval instance", func() bool {
		var cnt int64
		_ = db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx,
				`SELECT COUNT(*) FROM llm_usage_events WHERE tenant_id = $1 AND instance_id = $2 AND caller_kind = 'instance'`,
				w.tenantA, evalInstID).Scan(&cnt)
		})
		return cnt >= 1
	})
	compResp := c.do(http.MethodPost, "/eval/trials/"+trialID+":complete", map[string]any{}, bearer(w.adminA), hA)
	expect(t, compResp, http.StatusOK, "")
	require.Equal(t, "passed", compResp.str("status"))
	ledgerMap := compResp.body["ledger_summary"].(map[string]any)
	require.GreaterOrEqual(t, int64(ledgerMap["request_count"].(float64)), int64(1))
	require.GreaterOrEqual(t, int64(ledgerMap["input_tokens"].(float64)), int64(18))

	// Completion releases the trial sandbox in the same transaction; the purge runs through the normal
	// lifecycle (fake node) and the lease leaves the active state.
	eventually(t, "trial sandbox released after completion", func() bool {
		var st string
		var leaseState string
		_ = db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT state FROM agent_instances WHERE id = $1`, evalInstID).Scan(&st); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT state FROM ephemeral_instance_leases WHERE instance_id = $1`, evalInstID).Scan(&leaseState)
		})
		return (st == string(domain.StateDeleting) || st == string(domain.StatePurged)) && leaseState != domain.EphemeralLeaseActive
	})
	var releasedAudit int64
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT COUNT(*) FROM audit_logs WHERE tenant_id = $1 AND action = 'completeEvalTrial' AND resource_id = $2 AND params_digest->>'instance_released' = 'true'`,
			w.tenantA, trialID).Scan(&releasedAudit)
	}))
	require.Equal(t, int64(1), releasedAudit)
	// An ephemeral instance without an agent_eval lease pinned to the trial must never be verified
	// or have its ledger read: completion fails closed as infra_error with an empty ledger.
	unboundInstID := ids.New(ids.Instance)
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		_, err := q.CreateEphemeralInstance(ctx, sqlc.CreateEphemeralInstanceParams{
			ID: unboundInstID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: ownerID,
			Name: "unbound-" + unboundInstID[len(unboundInstID)-6:], InstanceClass: "standard-2c4g",
			TargetID:  pgtype.Text{String: targetID, Valid: true},
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		})
		return err
	}))
	unboundTrial, err := lp.built.Evals.ClaimTrial(ctx, eval.ClaimTrialInput{
		TenantID: w.tenantA, ProjectID: w.p1, RunID: runID, SuiteID: suiteID, ActorID: adminID,
		Arm: controlArm, TargetID: targetID, InstanceID: unboundInstID,
	})
	require.NoError(t, err)
	unboundComp := c.do(http.MethodPost, "/eval/trials/"+unboundTrial.ID+":complete", map[string]any{}, bearer(w.adminA), hA)
	expect(t, unboundComp, http.StatusOK, "")
	require.Equal(t, "infra_error", unboundComp.str("status"))
	require.Equal(t, float64(0), unboundComp.body["ledger_summary"].(map[string]any)["request_count"])

	finResp := c.do(http.MethodPost, "/eval/runs/"+runID+":finish", nil, bearer(w.adminA), hA)
	expect(t, finResp, http.StatusOK, "")
	require.Equal(t, "completed", finResp.str("status"))
	summaryMap := finResp.body["summary"].(map[string]any)
	require.True(t, summaryMap["shadow_traffic_denied"].(bool))
	require.Equal(t, "NOT RUN (PRD §18.2 #29/#30 open)", summaryMap["fleet_scaling_status"])

	// 10. Disabling suite capture physically purges eval_trial_payloads in the same tx & hides read endpoint (404).
	capOffResp := c.do(http.MethodPut, "/eval/suites/"+suiteID+"/capture", map[string]any{"capture_enabled": false}, bearer(w.adminA), hA)
	expect(t, capOffResp, http.StatusOK, "")
	require.Equal(t, float64(1), capOffResp.body["purged_payload_rows"])
	expect(t, c.do(http.MethodGet, "/eval/trials/"+trialID+"/payloads", nil, bearer(w.adminA), hA), http.StatusNotFound, "NOT_FOUND")

	// 11. TTL sweeper: eval.PruneExpiredPayloads deletes only expired rows and preserves non-expired rows.
	now := time.Now().UTC()
	expiredID := ids.New(ids.EvalTrialPayload)
	freshID := ids.New(ids.EvalTrialPayload)
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.InsertEvalTrialPayload(ctx, sqlc.InsertEvalTrialPayloadParams{
			ID: expiredID, TenantID: w.tenantA, SuiteID: suiteID, RunID: runID, TrialID: trialID,
			RequestID: "req_expired", EncryptedRequestBody: []byte("a"), EncryptedResponseBody: []byte("b"),
			EncryptedJudgeRationale: []byte{}, OccurredAt: pgtype.Timestamptz{Time: now.Add(-48 * time.Hour), Valid: true},
			ExpiresAt: pgtype.Timestamptz{Time: now.Add(-time.Minute), Valid: true},
		}); err != nil {
			return err
		}
		_, err := q.InsertEvalTrialPayload(ctx, sqlc.InsertEvalTrialPayloadParams{
			ID: freshID, TenantID: w.tenantA, SuiteID: suiteID, RunID: runID, TrialID: trialID,
			RequestID: "req_fresh", EncryptedRequestBody: []byte("a"), EncryptedResponseBody: []byte("b"),
			EncryptedJudgeRationale: []byte{}, OccurredAt: pgtype.Timestamptz{Time: now, Valid: true},
			ExpiresAt: pgtype.Timestamptz{Time: now.Add(24 * time.Hour), Valid: true},
		})
		return err
	}))
	pruned, err := eval.PruneExpiredPayloads(ctx, db, now)
	require.NoError(t, err)
	require.GreaterOrEqual(t, pruned, int64(1))
	var expiredRemaining, freshRemaining int64
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM eval_trial_payloads WHERE id = $1`, expiredID).Scan(&expiredRemaining); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT COUNT(*) FROM eval_trial_payloads WHERE id = $1`, freshID).Scan(&freshRemaining)
	}))
	require.Equal(t, int64(0), expiredRemaining)
	require.Equal(t, int64(1), freshRemaining)
}

func TestDBEphemeralLeaseResolverIntegrationLiveAndCached(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	})
	w := setupWorld(t, c)
	ctx := context.Background()
	hA := tenantHeader(w.slugA)
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	targetID := createTargetOfType(t, w.tenantA, "docker")
	ownerID := mustUserID(t, c, w.memberA)
	adminID := mustUserID(t, c, w.adminA)

	origMG, err := db.Queries().GetModelGatewaySettings(ctx)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Pool().Exec(ctx, `UPDATE platform_settings SET model_gateway_settings = $1 WHERE id = 'default'`, origMG)
	})
	expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{"allow_body_capture": true}, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "eval_body_capture": true,
	}, bearer(w.adminA)), http.StatusOK, "")

	// Create 1 durable instance and 1 ephemeral agent_eval instance with an active #31 plugin_eval_approval + suite capture ON.
	durableInstID := ids.New(ids.Instance)
	evalInstID := ids.New(ids.Instance)
	suiteResp := c.do(http.MethodPost, "/eval/suites", map[string]any{
		"project_id": w.p1, "name": "cache-live-suite-" + uniqueSlug("cs"),
		"seed_kind": "git_ref", "seed_ref": "https://example.com/r.git@v1", "seed_digest": "sha256:cache1",
	}, bearer(w.adminA), hA)
	expect(t, suiteResp, http.StatusCreated, "")
	suiteID := suiteResp.str("id")
	expect(t, c.do(http.MethodPut, "/eval/suites/"+suiteID+"/capture", map[string]any{"capture_enabled": true}, bearer(w.adminA), hA), http.StatusOK, "")

	pluginID := ids.New(ids.ProviderPlugin)
	approvalID := ids.New(ids.PluginEvalApproval)
	runID := ids.New(ids.EvalRun)
	trialID := ids.New(ids.EvalTrial)
	const pluginDigest = "sha512-cachetest0001"
	armsJSON, _ := json.Marshal([]eval.ArmSpec{{ArmKey: "a", RouteGroupID: "mrg_cache", MaxConcurrency: 1}})

	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: durableInstID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: ownerID,
			Name: "dur-" + durableInstID[len(durableInstID)-6:], InstanceClass: "standard-2c4g",
			TargetID:  pgtype.Text{String: targetID, Valid: true},
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		if _, err := q.CreateEphemeralInstance(ctx, sqlc.CreateEphemeralInstanceParams{
			ID: evalInstID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: ownerID,
			Name: "eph-" + evalInstID[len(evalInstID)-6:], InstanceClass: "standard-2c4g",
			TargetID:  pgtype.Text{String: targetID, Valid: true},
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		if _, err := q.CreateTenantProviderPlugin(ctx, sqlc.CreateTenantProviderPluginParams{
			ID: pluginID, TenantID: w.tenantA, Spec: "@openai/codex-auth@1.0.0",
			PackageName: "@openai/codex-auth", ResolvedVersion: "1.0.0",
			PackageDigest: pluginDigest, ProviderID: "openai-codex", DisplayName: "Codex Auth",
			Status: domain.ProviderPluginStatusReady, AuthMethods: []byte(`[]`),
			PluginOptionsSchema: []byte(`{}`), PluginOptions: []byte(`{}`),
			DiscoveredModels: []byte(`[]`), Capabilities: []byte(`{}`),
		}); err != nil {
			return err
		}
		if _, err := q.CreatePluginEvalApproval(ctx, sqlc.CreatePluginEvalApprovalParams{
			ID: approvalID, TenantID: w.tenantA, PluginID: pluginID,
			Spec: "@openai/codex-auth@1.0.0", Version: "1.0.0",
			IntegrityDigest: pluginDigest, TosAckActor: adminID, ApprovedBy: adminID,
		}); err != nil {
			return err
		}
		if _, err := q.CreateEvalRun(ctx, sqlc.CreateEvalRunParams{
			ID: runID, TenantID: w.tenantA, SuiteID: suiteID, RunKind: eval.RunKindAgentEval,
			VerdictMode: eval.VerdictModeAdvisory, Status: eval.RunStatusRunning,
			Arms: armsJSON, Summary: []byte(`{}`), CreatedBy: adminID,
			StartedAt: pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
		}); err != nil {
			return err
		}
		if _, err := q.CreateEvalTrial(ctx, sqlc.CreateEvalTrialParams{
			ID: trialID, TenantID: w.tenantA, RunID: runID, SuiteID: suiteID,
			RunKind: eval.RunKindAgentEval, ArmKey: "a", TargetID: targetID,
			RouteGroupID: "mrg_cache", InstanceID: pgtype.Text{String: evalInstID, Valid: true},
			EvalApprovalID:     pgtype.Text{String: approvalID, Valid: true},
			EvalApprovalDigest: pluginDigest, MaxConcurrency: 1, Status: eval.TrialStatusRunning,
			StartedAt: pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
		}); err != nil {
			return err
		}
		_, err := q.CreateEphemeralLease(ctx, sqlc.CreateEphemeralLeaseParams{
			ID: ids.New(ids.EphemeralLease), TenantID: w.tenantA, InstanceID: evalInstID,
			OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: trialID,
			ExpiresAt: pgtype.Timestamptz{Time: time.Now().UTC().Add(30 * time.Minute), Valid: true},
		})
		return err
	}))

	resolver := service.NewDBEphemeralLeaseResolver(db)

	// Durable instance: 1 DB miss + 4 zero-DB cache hits.
	for range 5 {
		b, err := resolver.ResolveEphemeralLease(ctx, w.tenantA, durableInstID)
		require.NoError(t, err)
		require.Nil(t, b)
	}
	stats := resolver.CacheStats()
	require.Equal(t, uint64(1), stats.DurableMisses)
	require.Equal(t, uint64(4), stats.DurableHits)
	require.Equal(t, 1, stats.CachedDurableEntries)

	// Ephemeral agent_eval instance: live DB lookup shows active approval + capture enabled.
	b1, err := resolver.ResolveEphemeralLease(ctx, w.tenantA, evalInstID)
	require.NoError(t, err)
	require.NotNil(t, b1)
	require.Equal(t, domain.EphemeralOwnerAgentEval, b1.OwnerKind)
	require.True(t, b1.EvalApprovalActive)
	require.True(t, b1.CaptureEnabled)

	// Immediately revoke #31 approval and disable suite capture: next lookup MUST observe both with zero stale window.
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
		_, err := q.RevokeActivePluginEvalApprovalsForPlugin(ctx, sqlc.RevokeActivePluginEvalApprovalsForPluginParams{
			RevokedBy: adminID, RevokeReason: "test_revocation", TenantID: w.tenantA, PluginID: pluginID,
		})
		return err
	}))
	expect(t, c.do(http.MethodPut, "/eval/suites/"+suiteID+"/capture", map[string]any{"capture_enabled": false}, bearer(w.adminA), hA), http.StatusOK, "")

	b2, err := resolver.ResolveEphemeralLease(ctx, w.tenantA, evalInstID)
	require.NoError(t, err)
	require.NotNil(t, b2)
	require.False(t, b2.EvalApprovalActive, "#31 approval revocation must be immediately visible without cache staleness")
	require.False(t, b2.CaptureEnabled, "suite capture disable must be immediately visible without cache staleness")
	require.Greater(t, b2.EvalCaptureEpoch, b1.EvalCaptureEpoch)

	stats = resolver.CacheStats()
	require.Equal(t, uint64(2), stats.EphemeralLiveLookups)
	require.Equal(t, 1, stats.CachedDurableEntries, "ephemeral instances must never be inserted into durable cache")
}
