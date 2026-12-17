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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/eval"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

func TestEvalAsyncRiverMultiTurnEndToEnd(t *testing.T) {
	const masterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = masterKey
		cfg.Lifecycle.IdleCheckInterval = time.Hour
		cfg.ModelGateway.Enabled = true
		cfg.ModelGateway.PublicURL = vkPublicURL
	})
	ctx := context.Background()
	c, w := lp.c, lp.w
	hA := tenantHeader(w.slugA)

	require.True(t, lp.built.Lifecycle.Controller.HasEvalTrialDriver(), "production server must wire EvalTrialDriver onto River controller")

	// Raise quotas and enable Model Gateway mode on tenant A.
	expect(t, c.do(http.MethodPut, "/tenants/"+w.tenantA+"/plan", map[string]any{
		"plan_id": "pln_default",
		"quota_overrides": map[string]any{
			"instances": 20, "running_instances": 20, "cpu_cores": 64, "memory_gib": 128, "storage_gib": 500,
			"member_instances": 20, "member_running_instances": 20,
		},
	}, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level":         "standard",
		"allow_member_capabilities": true,
		"allow_model_virtual_keys":  true,
		"instance_model_gateway":    true,
	}, bearer(w.adminA)), http.StatusOK, "")

	fn, targetID, _ := lp.setupFakeNode(t)
	fn.rt.credentialProxy.Store(runtimeagent.CredentialProxyReady)
	fn.rt.modelGateway.Store(true)
	unplacedTarget := createTargetOfType(t, w.tenantA, "docker")
	_ = useDefaultRuntime(t, c, w.super, fakeDigestImage())

	adminID := mustUserID(t, c, w.adminA)
	require.NoError(t, db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{
			ProjectID: w.p1, TenantID: w.tenantA, UserID: adminID, Role: "project_member",
		})
		return err
	}))

	// Multi-turn fake upstream LLM: Turn 1 reads hello.txt, Turn 2 edits BROKEN -> FIXED_BY_AGENT, Turn 3 finishes.
	var upstreamTurns atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		body := string(bodyBytes)
		turn := upstreamTurns.Add(1)
		rw.Header().Set("Content-Type", "application/json")
		switch turn {
		case 1:
			_, _ = rw.Write([]byte(`{"id":"chatcmpl-t1","object":"chat.completion","model":"arm-backend","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"hello.txt\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":20,"completion_tokens":10,"total_tokens":30}}`))
		case 2:
			if !strings.Contains(body, "BROKEN") {
				http.Error(rw, "expected read_file tool output containing BROKEN", http.StatusBadRequest)
				return
			}
			_, _ = rw.Write([]byte(`{"id":"chatcmpl-t2","object":"chat.completion","model":"arm-backend","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_2","type":"function","function":{"name":"edit_file","arguments":"{\"path\":\"hello.txt\",\"old_text\":\"BROKEN\",\"new_text\":\"FIXED_BY_AGENT\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":30,"completion_tokens":15,"total_tokens":45}}`))
		default:
			_, _ = rw.Write([]byte(`{"id":"chatcmpl-t3","object":"chat.completion","model":"arm-backend","choices":[{"index":0,"message":{"role":"assistant","content":"Replaced BROKEN with FIXED_BY_AGENT."},"finish_reason":"stop"}],"usage":{"prompt_tokens":40,"completion_tokens":12,"total_tokens":52}}`))
		}
	}))
	t.Cleanup(upstream.Close)

	gwProv := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "async-gw-" + uniqueSlug("g"),
		"upstream_provider": "openai", "upstream_base_url": "https://upstream.example.com",
	}, bearer(w.adminA), hA)
	expect(t, gwProv, http.StatusCreated, "")
	gwProvID := gwProv.str("id")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+gwProvID+"/accounts", map[string]any{
		"account_label": "acct", "auth_kind": "api_key", "api_key": "sk-async-upstream-0001",
	}, bearer(w.adminA), hA), http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+gwProvID+"/models", map[string]any{
		"backend_model": "backend-async-arm", "model_slug": "async-arm-model", "protocols": []string{"chat"},
	}, bearer(w.adminA), hA), http.StatusCreated, "")
	rgResp := c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "rg-async-" + uniqueSlug("a"), "model_slug": "async-arm-model",
		"members": []any{map[string]any{"provider_id": gwProvID, "backend_model": "backend-async-arm", "protocol": "chat"}},
	}, bearer(w.adminA), hA)
	expect(t, rgResp, http.StatusCreated, "")
	rgID := rgResp.str("id")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+rgID+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), hA), http.StatusOK, "")
	execSQL(t, store.Scope{TenantID: w.tenantA},
		`UPDATE model_gateway_providers SET upstream_base_url = $3 WHERE tenant_id = $1 AND id = $2`,
		w.tenantA, gwProvID, upstream.URL)
	syncGatewayProviderSecretBindingsForTest(t, w.tenantA, gwProvID)

	// Start real mTLS credential proxy / Model Gateway.
	credAddr := freeLocalAddr(t)
	gcfg := &config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: credAddr, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: masterKey},
		ModelGateway: config.ModelGateway{
			Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute,
			MaxAttempts: 1, AffinityTTL: time.Hour, PublicURL: vkPublicURL,
		},
	}
	discard := slog.New(slog.DiscardHandler)
	stopCred, _, err := app.ServeCredentials(gcfg, db, lp.built.CA, clock.Real{}, discard)
	require.NoError(t, err)
	t.Cleanup(stopCred)
	eventually(t, "async credential proxy listening", func() bool {
		conn, derr := net.Dial("tcp", credAddr)
		if derr == nil {
			_ = conn.Close()
		}
		return derr == nil
	})

	// Create real git seed repo containing hello.txt = "BROKEN\n".
	seedRepo := t.TempDir()
	runGit := func(args ...string) string {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = seedRepo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=OpenGent", "GIT_AUTHOR_EMAIL=test@opengent.local",
			"GIT_COMMITTER_NAME=OpenGent", "GIT_COMMITTER_EMAIL=test@opengent.local",
		)
		out, gerr := cmd.CombinedOutput()
		require.NoError(t, gerr, string(out))
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(seedRepo, "hello.txt"), []byte("BROKEN\n"), 0o600))
	runGit("add", "hello.txt")
	runGit("commit", "-m", "broken seed")
	seedSHA := runGit("rev-parse", "HEAD")

	suiteResp := c.do(http.MethodPost, "/eval/suites", map[string]any{
		"project_id":  w.p1,
		"name":        "async-multiturn-suite-" + uniqueSlug("am"),
		"seed_kind":   "git_ref",
		"seed_ref":    "file://" + seedRepo + "@" + seedSHA,
		"seed_digest": seedSHA,
		"verify_recipe": map[string]any{
			"recipe_id": "verify-fixed-hello",
			"command":   []string{"grep", "-q", "FIXED_BY_AGENT", "hello.txt"},
		},
	}, bearer(w.adminA), hA)
	expect(t, suiteResp, http.StatusCreated, "")
	suiteID := suiteResp.str("id")

	runResp := c.do(http.MethodPost, "/eval/suites/"+suiteID+"/runs", map[string]any{
		"verdict_mode": "advisory",
		"arms": []any{
			map[string]any{
				"arm_key":         "arm-multiturn",
				"route_group_id":  rgID,
				"requested_model": "async-arm-model",
				"max_concurrency": 2,
			},
		},
	}, bearer(w.adminA), hA)
	expect(t, runResp, http.StatusCreated, "")
	runID := runResp.str("id")

	// Guard rail: passing task_prompt without auto_drive=true must fail fast with 400.
	expect(t, c.do(http.MethodPost, "/eval/runs/"+runID+"/trials", map[string]any{
		"target_id":   targetID,
		"task_prompt": "missing auto_drive",
		"arm": map[string]any{
			"arm_key": "arm-multiturn", "route_group_id": rgID, "requested_model": "async-arm-model", "max_concurrency": 2,
		},
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")

	// Prepare lazy mTLS credential client for the claimed trial instance so River's async
	// og-eval-run execution immediately hits the REAL mTLS Gateway /m/ proxy.
	var (
		trialInstID  atomic.Value
		trialClaimed = make(chan struct{})
		credMu       sync.Mutex
		credClient   *http.Client
	)
	install := service.InstallInfo{
		EnrollAddr:    lp.enrollAddr,
		ServerName:    "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()),
	}
	getCredClient := func() (*http.Client, error) {
		<-trialClaimed
		credMu.Lock()
		defer credMu.Unlock()
		if credClient != nil {
			return credClient, nil
		}
		instID := trialInstID.Load().(string)
		env, berr := service.NewInstanceTunnelService(db, clock.Real{}, install, discard).
			BootstrapEnv(ctx, sqlc.AgentInstance{ID: instID, TenantID: w.tenantA}, false)
		if berr != nil {
			return nil, berr
		}
		identity, ierr := runtimeagent.LoadOrEnrollIdentity(ctx, runtimeagent.IdentityConfig{
			InstanceID: instID, EnrollAddr: lp.enrollAddr, ServerName: "localhost",
			CAFingerprint: install.CAFingerprint, Token: env[service.EnvTunnelToken],
			Dir: filepath.Join(t.TempDir(), "async-arm-id"), Version: "test", Logger: discard,
		})
		if ierr != nil {
			return nil, ierr
		}
		cl, cerr := identity.CredentialClient("localhost", "")
		if cerr != nil {
			return nil, cerr
		}
		credClient = cl
		return credClient, nil
	}

	localProxy := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		cl, cerr := getCredClient()
		if cerr != nil {
			http.Error(rw, cerr.Error(), http.StatusBadGateway)
			return
		}
		upReq, _ := http.NewRequestWithContext(r.Context(), r.Method, "https://"+credAddr+r.URL.RequestURI(), r.Body)
		upReq.Header = r.Header.Clone()
		upResp, uerr := cl.Do(upReq)
		if uerr != nil {
			http.Error(rw, uerr.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = upResp.Body.Close() }()
		for k, vv := range upResp.Header {
			for _, v := range vv {
				rw.Header().Add(k, v)
			}
		}
		rw.WriteHeader(upResp.StatusCode)
		_, _ = io.Copy(rw, upResp.Body)
	}))
	t.Cleanup(localProxy.Close)

	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)
	trialWorkspace := t.TempDir()
	ae := &oginit.AgentExec{Home: trialWorkspace}
	fn.rt.mu.Lock()
	fn.rt.onRunVerify = func(vreq oginit.VerifyRequest) (*oginit.VerifyResult, error) {
		cmd := append([]string(nil), vreq.Command...)
		switch cmd[0] {
		case eval.EvalSeedCheckoutBinary:
			cmd[0] = filepath.Join(repoRoot, "runtime", "bin", "og-eval-seed")
			cmd = append(cmd, "--dest", trialWorkspace)
		case eval.EvalTaskRunBinary:
			cmd[0] = filepath.Join(repoRoot, "runtime", "bin", "og-eval-run")
			cmd = append(cmd, "--workspace", trialWorkspace)
		}
		vreq.Command = cmd
		return ae.RunVerifyWithEnv(ctx, vreq, map[string]string{
			"OPENGENT_MODEL_GATEWAY_URL":   localProxy.URL,
			"OPENGENT_MODEL_GATEWAY_TOKEN": "og-ph-async-eval",
		})
	}
	fn.rt.mu.Unlock()

	// =========================================================================
	// SCENARIO 1: Claim with auto_drive=true + coding_agent_loop (ZERO manual :drive/:complete calls!)
	// =========================================================================
	claimResp := c.do(http.MethodPost, "/eval/runs/"+runID+"/trials", map[string]any{
		"target_id":    targetID,
		"auto_drive":   true,
		"agent_driver": "coding_agent_loop",
		"max_turns":    4,
		"task_prompt":  "Inspect hello.txt and replace BROKEN with FIXED_BY_AGENT.",
		"arm": map[string]any{
			"arm_key":         "arm-multiturn",
			"route_group_id":  rgID,
			"requested_model": "async-arm-model",
			"max_concurrency": 2,
		},
	}, bearer(w.adminA), hA)
	expect(t, claimResp, http.StatusCreated, "")
	trialID := claimResp.str("id")
	require.Equal(t, "queued", claimResp.str("drive_state"))
	trialInstID.Store(claimResp.str("instance_id"))
	close(trialClaimed)

	// Wait for River's eval_trial_v1 worker to automatically wait for sandbox startup, check out
	// the git seed, run the 3-turn coding_agent_loop over real Gateway /m/, grade hello.txt,
	// aggregate the 3-request L5 ledger, and release the ephemeral sandbox!
	var finalTrial map[string]any
	eventually(t, "async River multi-turn trial passes automatically", func() bool {
		r := c.do(http.MethodGet, "/eval/trials/"+trialID, nil, bearer(w.adminA), hA)
		if r.status != http.StatusOK {
			return false
		}
		var m map[string]any
		if json.Unmarshal([]byte(r.raw()), &m) != nil {
			return false
		}
		st, _ := m["status"].(string)
		if st == "passed" || st == "failed" || st == "infra_error" || st == "blocked" {
			finalTrial = m
			return true
		}
		return false
	})
	require.Equal(t, "passed", finalTrial["status"], "trial result: %+v", finalTrial)
	require.Equal(t, "completed", finalTrial["drive_state"])
	require.Equal(t, "ready", finalTrial["seed_status"])
	require.Equal(t, seedSHA, finalTrial["seed_digest_observed"])
	require.Equal(t, int32(3), upstreamTurns.Load(), "coding_agent_loop should execute 3 turns over real Gateway /m/")
	ledger, _ := finalTrial["ledger_summary"].(map[string]any)
	require.EqualValues(t, 3, ledger["request_count"], "L5 /m/ ledger must aggregate all 3 turns")
	require.Greater(t, ledger["input_tokens"].(float64), float64(0))
	require.Greater(t, ledger["output_tokens"].(float64), float64(0))
	instState, _ := finalTrial["instance_state"].(string)
	require.Contains(t, []string{"deleting", "purged"}, instState, "ephemeral sandbox must be released automatically")

	// Verify workspace file was truly modified by multi-turn tool loop.
	editedHello, err := os.ReadFile(filepath.Join(trialWorkspace, "hello.txt"))
	require.NoError(t, err)
	require.Equal(t, "FIXED_BY_AGENT\n", string(editedHello))

	// =========================================================================
	// SCENARIO 2: POST :drive {async: true} on pending sandbox -> snoozes in waiting_sandbox
	// (0 attempts consumed) -> wakes up on sandbox failure -> auto-reconciles infra_error!
	// =========================================================================
	pendingClaim := c.do(http.MethodPost, "/eval/runs/"+runID+"/trials", map[string]any{
		"target_id": unplacedTarget,
		"arm": map[string]any{
			"arm_key":         "arm-multiturn",
			"route_group_id":  rgID,
			"requested_model": "async-arm-model",
			"max_concurrency": 2,
		},
	}, bearer(w.adminA), hA)
	expect(t, pendingClaim, http.StatusCreated, "")
	pendingTrialID := pendingClaim.str("id")
	pendingInstID := pendingClaim.str("instance_id")

	queueResp := c.do(http.MethodPost, "/eval/trials/"+pendingTrialID+":drive", map[string]any{
		"async":        true,
		"agent_driver": "gateway_prompt",
		"task_prompt":  "Will snooze while sandbox is pending.",
	}, bearer(w.adminA), hA)
	expect(t, queueResp, http.StatusOK, "")
	require.Equal(t, "queued", queueResp.str("drive_state"))

	// River worker picks up the job, sees pending instance, marks waiting_sandbox, and snoozes without incrementing drive_attempts.
	eventually(t, "async worker snoozes in waiting_sandbox", func() bool {
		r := c.do(http.MethodGet, "/eval/trials/"+pendingTrialID, nil, bearer(w.adminA), hA)
		return r.status == http.StatusOK && r.str("drive_state") == "waiting_sandbox"
	})
	snap := c.do(http.MethodGet, "/eval/trials/"+pendingTrialID, nil, bearer(w.adminA), hA)
	expect(t, snap, http.StatusOK, "")
	require.Equal(t, "running", snap.str("status"))
	var snapMap map[string]any
	require.NoError(t, json.Unmarshal([]byte(snap.raw()), &snapMap))
	require.Nil(t, snapMap["drive_attempts"], "snoozing while waiting_sandbox must not consume drive_attempts")

	// Simulate sandbox entering failed state -> snoozed River job wakes up and fails closed cleanly.
	execSQL(t, store.Scope{TenantID: w.tenantA},
		`UPDATE agent_instances SET state = 'failed', state_changed_at = now() WHERE tenant_id = $1 AND id = $2`,
		w.tenantA, pendingInstID)

	var failedTrial map[string]any
	eventually(t, "snoozed River job reconciles failed sandbox into infra_error", func() bool {
		r := c.do(http.MethodGet, "/eval/trials/"+pendingTrialID, nil, bearer(w.adminA), hA)
		if r.status != http.StatusOK {
			return false
		}
		var m map[string]any
		if json.Unmarshal([]byte(r.raw()), &m) != nil {
			return false
		}
		if m["status"] == "infra_error" && m["drive_state"] == "failed" {
			failedTrial = m
			return true
		}
		return false
	})
	require.Equal(t, "trial_sandbox_failed", failedTrial["drive_last_error"])

	// Verify audit_logs never recorded plaintext task_prompt (D-144 privacy red line).
	var leakedAuditCount int
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND resource_type = 'eval_trial' AND (params_digest::text LIKE '%Inspect hello.txt%' OR params_digest::text LIKE '%Will snooze%')`,
			w.tenantA,
		).Scan(&leakedAuditCount)
	}))
	require.Equal(t, 0, leakedAuditCount, "audit_logs must never record plaintext task_prompt")

	// Verify periodic reconciliation sweeper runs cleanly against real PG RLS.
	require.NoError(t, lp.built.Evals.SweepPendingAsyncDrives(ctx, time.Now().UTC()))

	// Finish run and confirm both trials are reflected cleanly in run summary.
	finResp := c.do(http.MethodPost, "/eval/runs/"+runID+":finish", nil, bearer(w.adminA), hA)
	expect(t, finResp, http.StatusOK, "")
	require.Equal(t, "completed", finResp.str("status"))
}
