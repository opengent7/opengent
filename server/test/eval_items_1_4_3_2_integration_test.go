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
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/eval"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

func TestEvalItems1_4_3_2EndToEnd(t *testing.T) {
	const masterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = masterKey
		cfg.Lifecycle.IdleCheckInterval = time.Hour
		cfg.ModelGateway.Enabled = true
		cfg.ModelGateway.PublicURL = vkPublicURL
		// Enable snapshot storage endpoint so fork_snapshot_ro provisioning can issue OpRestore + D-058 grants.
		cfg.ObjectStore.Endpoint = "http://127.0.0.1:9000"
		cfg.ObjectStore.Bucket = "opengent-test"
		cfg.ObjectStore.AccessKey = "test-ak"
		cfg.ObjectStore.SecretKey = "test-sk"
	})
	ctx := context.Background()
	c, w := lp.c, lp.w
	hA := tenantHeader(w.slugA)

	// Raise test tenant quotas so this single test can provision multiple sequential trial sandboxes.
	expect(t, c.do(http.MethodPut, "/tenants/"+w.tenantA+"/plan", map[string]any{
		"plan_id": "pln_default",
		"quota_overrides": map[string]any{
			"instances": 20, "running_instances": 20, "cpu_cores": 64, "memory_gib": 128, "storage_gib": 500,
			"member_instances": 20, "member_running_instances": 20,
		},
	}, bearer(w.super)), http.StatusOK, "")

	// Enable Model Gateway mode on tenant so PUT /v1/config and PUT /v1/models push gateway routes to sandboxes.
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
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	ownerID := mustUserID(t, c, w.memberA)
	adminID := mustUserID(t, c, w.adminA)
	require.NoError(t, db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{
			ProjectID: w.p1, TenantID: w.tenantA, UserID: adminID, Role: "project_member",
		})
		return err
	}))

	// Publish a builtin agent version for Item 2 (Arm agent_version pinning with member_version_choice OFF).
	agentVer := "2.9.999"
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		a, err := q.GetAgentDefinition(ctx, "claude-code")
		if err != nil {
			return err
		}
		avID := ids.New(ids.AgentVersion)
		if _, err := q.CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{
			ID: avID, AgentID: a.ID, Version: agentVer, Packages: []byte(`{}`),
		}); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE agent_versions SET status = $2 WHERE id = $1`, avID, domain.AgentVersionPublished)
		return err
	}))

	// Seed fake upstream LLM and TWO published route groups: rgA (arm-model-a) and rgB (arm-model-b).
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write([]byte(`{"id":"chatcmpl-arm","object":"chat.completion","model":"arm-backend","choices":[{"index":0,"message":{"role":"assistant","content":"arm ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":4,"total_tokens":16}}`))
	}))
	t.Cleanup(upstream.Close)

	gwProv := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "arm-gw-" + uniqueSlug("g"),
		"upstream_provider": "openai", "upstream_base_url": "https://upstream.example.com",
	}, bearer(w.adminA), hA)
	expect(t, gwProv, http.StatusCreated, "")
	gwProvID := gwProv.str("id")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+gwProvID+"/accounts", map[string]any{
		"account_label": "acct", "auth_kind": "api_key", "api_key": "sk-arm-upstream-0001",
	}, bearer(w.adminA), hA), http.StatusCreated, "")
	for _, slug := range []string{"arm-model-a", "arm-model-b"} {
		expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+gwProvID+"/models", map[string]any{
			"backend_model": "backend-" + slug, "model_slug": slug, "protocols": []string{"chat"},
		}, bearer(w.adminA), hA), http.StatusCreated, "")
	}
	createRG := func(name, slug string) string {
		r := c.do(http.MethodPost, "/model-route-groups", map[string]any{
			"name": name, "model_slug": slug,
			"members": []any{map[string]any{"provider_id": gwProvID, "backend_model": "backend-" + slug, "protocol": "chat"}},
		}, bearer(w.adminA), hA)
		expect(t, r, http.StatusCreated, "")
		rgID := r.str("id")
		expect(t, c.do(http.MethodPost, "/model-route-groups/"+rgID+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), hA), http.StatusOK, "")
		return rgID
	}
	rgA := createRG("rg-arm-a-"+uniqueSlug("a"), "arm-model-a")
	_ = createRG("rg-arm-b-"+uniqueSlug("b"), "arm-model-b")
	execSQL(t, store.Scope{TenantID: w.tenantA},
		`UPDATE model_gateway_providers SET upstream_base_url = $3 WHERE tenant_id = $1 AND id = $2`,
		w.tenantA, gwProvID, upstream.URL)
	syncGatewayProviderSecretBindingsForTest(t, w.tenantA, gwProvID)

	// Start real mTLS credential proxy for Gateway Arm enforcement & og-eval-run loopback execution.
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
	eventually(t, "arm credential proxy listening", func() bool {
		conn, derr := net.Dial("tcp", credAddr)
		if derr == nil {
			_ = conn.Close()
		}
		return derr == nil
	})

	// Create a real local git seed repo for Item 1 & Item 3.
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
	require.NoError(t, os.WriteFile(filepath.Join(seedRepo, "seed.txt"), []byte("hello-eval-seed\n"), 0o600))
	runGit("add", "seed.txt")
	runGit("commit", "-m", "initial seed")
	seedSHA := runGit("rev-parse", "HEAD")

	// =========================================================================
	// ITEM 1 (git_ref) + ITEM 3 (Readiness + Drive) + ITEM 2 (Arm pinning)
	// =========================================================================
	suiteResp := c.do(http.MethodPost, "/eval/suites", map[string]any{
		"project_id":  w.p1,
		"name":        "git-drive-suite-" + uniqueSlug("gd"),
		"seed_kind":   "git_ref",
		"seed_ref":    "file://" + seedRepo + "@" + seedSHA,
		"seed_digest": seedSHA,
		"verify_recipe": map[string]any{
			"recipe_id": "verify-seed-file",
			"command":   []string{"test", "-f", "seed.txt"},
		},
	}, bearer(w.adminA), hA)
	expect(t, suiteResp, http.StatusCreated, "")
	suiteID := suiteResp.str("id")

	runResp := c.do(http.MethodPost, "/eval/suites/"+suiteID+"/runs", map[string]any{
		"verdict_mode": "advisory",
		"arms": []any{
			map[string]any{
				"arm_key":         "arm-a",
				"route_group_id":  rgA,
				"requested_model": "arm-model-a",
				"agent_version":   "claude-code=" + agentVer,
				"max_concurrency": 2,
			},
		},
	}, bearer(w.adminA), hA)
	expect(t, runResp, http.StatusCreated, "")
	runID := runResp.str("id")

	// Item 2 negative check: bare non-pinning agent_version rejected with 400 when provisioning.
	expect(t, c.do(http.MethodPost, "/eval/runs/"+runID+"/trials", map[string]any{
		"target_id": targetID,
		"arm": map[string]any{
			"arm_key": "bad-ver", "route_group_id": rgA, "agent_version": "v1", "max_concurrency": 1,
		},
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")

	// Item 3 readiness check: trial on unplaced target reports instance_state=pending and :drive returns 409.
	pendingTrial := c.do(http.MethodPost, "/eval/runs/"+runID+"/trials", map[string]any{
		"target_id": unplacedTarget,
		"arm": map[string]any{
			"arm_key": "arm-a", "route_group_id": rgA, "requested_model": "arm-model-a", "max_concurrency": 2,
		},
	}, bearer(w.adminA), hA)
	expect(t, pendingTrial, http.StatusCreated, "")
	pendingTrialID := pendingTrial.str("id")
	getPending := c.do(http.MethodGet, "/eval/trials/"+pendingTrialID, nil, bearer(w.adminA), hA)
	expect(t, getPending, http.StatusOK, "")
	require.Equal(t, "pending", getPending.str("instance_state"))
	expect(t, c.do(http.MethodPost, "/eval/trials/"+pendingTrialID+":drive", map[string]any{}, bearer(w.adminA), hA),
		http.StatusConflict, "INVALID_STATE")

	// Claim Arm A trial on ready fake node with explicit agent_version + requested_model + route_group_id.
	trialResp := c.do(http.MethodPost, "/eval/runs/"+runID+"/trials", map[string]any{
		"target_id": targetID,
		"arm": map[string]any{
			"arm_key":         "arm-a",
			"route_group_id":  rgA,
			"requested_model": "arm-model-a",
			"agent_version":   "claude-code=" + agentVer,
			"max_concurrency": 2,
		},
	}, bearer(w.adminA), hA)
	expect(t, trialResp, http.StatusCreated, "")
	trialID := trialResp.str("id")
	evalInstID := trialResp.str("instance_id")
	require.Equal(t, "arm-model-a", trialResp.str("requested_model"))
	require.Equal(t, "pending", trialResp.str("seed_status"))
	lp.waitState(t, evalInstID, "running")

	// Item 2 check A: agent_instances.agent_versions persisted claude-code=<agentVer> even with member_version_choice OFF.
	var storedAgentVersions []byte
	require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		inst, qerr := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: w.tenantA, ID: evalInstID})
		if qerr != nil {
			return qerr
		}
		storedAgentVersions = inst.AgentVersions
		return nil
	}))
	var avMap map[string]string
	require.NoError(t, json.Unmarshal(storedAgentVersions, &avMap))
	require.Equal(t, agentVer, avMap["claude-code"])

	// Item 2 check B: sandbox startup config (PUT /v1/config) received strictly arm-model-a (rgA), excluding arm-model-b (rgB)!
	cfg := fn.rt.lastConfig()
	var pushedSlugs []string
	for _, mp := range cfg.ModelProviders {
		for _, m := range mp.Models {
			pushedSlugs = append(pushedSlugs, m.Slug)
		}
	}
	require.NotEmpty(t, pushedSlugs, "Arm A trial sandbox must receive ModelProviders in PUT /v1/config")
	require.True(t, containsStr(pushedSlugs, "arm-model-a"), "Arm A sandbox must receive arm-model-a; got %v", pushedSlugs)
	require.False(t, containsStr(pushedSlugs, "arm-model-b"), "Arm A sandbox must NOT receive Arm B model arm-model-b; got %v", pushedSlugs)

	// Item 2 check C: Gateway /m/ mTLS enforcement allows arm-model-a (200) and DENIES arm-model-b (403)!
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
		Dir: filepath.Join(t.TempDir(), "arm-id"), Version: "test", Logger: discard,
	})
	require.NoError(t, err)
	credClient, err := identity.CredentialClient("localhost", "")
	require.NoError(t, err)

	// Forbidden model/route group call must fail closed with 403!
	badReq, _ := http.NewRequest(http.MethodPost, "https://"+credAddr+"/m/chat/v1/chat/completions",
		strings.NewReader(`{"model":"arm-model-b","stream":false,"messages":[{"role":"user","content":"cross-arm"}]}`))
	badReq.Header.Set("Authorization", "Bearer og-ph-eval")
	badReq.Header.Set("Content-Type", "application/json")
	badResp, err := credClient.Do(badReq)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, badResp.Body)
	_ = badResp.Body.Close()
	require.Equal(t, http.StatusForbidden, badResp.StatusCode, "Gateway must reject cross-arm model calls")

	// Start a local loopback HTTP proxy forwarding to mTLS credClient so real og-eval-run exercises real Gateway /m/!
	localProxy := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		upReq, _ := http.NewRequestWithContext(r.Context(), r.Method, "https://"+credAddr+r.URL.RequestURI(), r.Body)
		upReq.Header = r.Header.Clone()
		upResp, uerr := credClient.Do(upReq)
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

	// Wire fakeRuntime /v1/run-verify to execute REAL og-eval-seed, og-eval-run, and verify command inside temp workspace!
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
			"OPENGENT_MODEL_GATEWAY_TOKEN": "og-ph-eval",
		})
	}
	fn.rt.mu.Unlock()

	// Item 1 + Item 3 full automated DriveTrial: git seed checkout + digest verify -> og-eval-run -> verify_recipe -> L5 ledger -> release!
	getReady := c.do(http.MethodGet, "/eval/trials/"+trialID, nil, bearer(w.adminA), hA)
	expect(t, getReady, http.StatusOK, "")
	require.Equal(t, "running", getReady.str("instance_state"))

	driveResp := c.do(http.MethodPost, "/eval/trials/"+trialID+":drive", map[string]any{
		"task_prompt":   "Verify the checked out seed repository.",
		"auto_complete": true,
	}, bearer(w.adminA), hA)
	expect(t, driveResp, http.StatusOK, "")
	require.Equal(t, "passed", driveResp.str("status"))
	require.Equal(t, "ready", driveResp.str("seed_status"))
	require.Equal(t, seedSHA, driveResp.str("seed_digest_observed"))
	// Verify seed.txt really exists in workspace & task-output.json was written by og-eval-run!
	seedData, err := os.ReadFile(filepath.Join(trialWorkspace, "seed.txt"))
	require.NoError(t, err)
	require.Equal(t, "hello-eval-seed\n", string(seedData))
	_, err = os.Stat(filepath.Join(trialWorkspace, ".opengent", "eval", "task-output.json"))
	require.NoError(t, err)
	// Verify sandbox was released!
	eventually(t, "driven trial sandbox released", func() bool {
		var st string
		_ = db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
			inst, qerr := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: w.tenantA, ID: evalInstID})
			if qerr == nil {
				st = inst.State
			}
			return qerr
		})
		return st == string(domain.StateDeleting) || st == string(domain.StatePurged)
	})

	// Item 1 negative check: tampered seed_digest fails closed (seed_status=failed, status=infra_error).
	badSuite := c.do(http.MethodPost, "/eval/suites", map[string]any{
		"project_id":  w.p1,
		"name":        "bad-digest-suite-" + uniqueSlug("bd"),
		"seed_kind":   "git_ref",
		"seed_ref":    "file://" + seedRepo + "@" + seedSHA,
		"seed_digest": "sha256:" + strings.Repeat("0", 64),
	}, bearer(w.adminA), hA)
	expect(t, badSuite, http.StatusCreated, "")
	badRun := c.do(http.MethodPost, "/eval/suites/"+badSuite.str("id")+"/runs", map[string]any{
		"arms": []any{map[string]any{"arm_key": "a", "route_group_id": rgA, "max_concurrency": 2}},
	}, bearer(w.adminA), hA)
	expect(t, badRun, http.StatusCreated, "")
	badTrial := c.do(http.MethodPost, "/eval/runs/"+badRun.str("id")+"/trials", map[string]any{
		"target_id": targetID,
		"arm":       map[string]any{"arm_key": "a", "route_group_id": rgA, "max_concurrency": 2},
	}, bearer(w.adminA), hA)
	expect(t, badTrial, http.StatusCreated, "")
	lp.waitState(t, badTrial.str("instance_id"), "running")
	badDrive := c.do(http.MethodPost, "/eval/trials/"+badTrial.str("id")+":drive", map[string]any{}, bearer(w.adminA), hA)
	expect(t, badDrive, http.StatusOK, "")
	require.Equal(t, "infra_error", badDrive.str("status"))
	require.Equal(t, "failed", badDrive.str("seed_status"))

	// =========================================================================
	// ITEM 4: FinishRun reconciles abandoned running trials & releases sandboxes
	//         + EphemeralLeaseSweeper reconciles expired abandoned trials
	// =========================================================================
	// pendingTrialID in runID is still running; FinishRun must reconcile it to infra_error and release its sandbox!
	finResp := c.do(http.MethodPost, "/eval/runs/"+runID+":finish", nil, bearer(w.adminA), hA)
	expect(t, finResp, http.StatusOK, "")
	reconciledPending := c.do(http.MethodGet, "/eval/trials/"+pendingTrialID, nil, bearer(w.adminA), hA)
	expect(t, reconciledPending, http.StatusOK, "")
	require.Equal(t, "infra_error", reconciledPending.str("status"))
	require.Equal(t, "run_finished_before_trial_completed", reconciledPending.str("block_reason"))

	// Sweeper reconciliation: claim a trial in a fresh run, expire its lease, run EphemeralLeaseSweeper.Sweep!
	sweepRun := c.do(http.MethodPost, "/eval/suites/"+suiteID+"/runs", map[string]any{
		"arms": []any{map[string]any{"arm_key": "sweep", "route_group_id": rgA, "max_concurrency": 1}},
	}, bearer(w.adminA), hA)
	expect(t, sweepRun, http.StatusCreated, "")
	sweepTrial := c.do(http.MethodPost, "/eval/runs/"+sweepRun.str("id")+"/trials", map[string]any{
		"target_id": unplacedTarget,
		"arm":       map[string]any{"arm_key": "sweep", "route_group_id": rgA, "max_concurrency": 1},
	}, bearer(w.adminA), hA)
	expect(t, sweepTrial, http.StatusCreated, "")
	sweepTrialID := sweepTrial.str("id")
	sweepInstID := sweepTrial.str("instance_id")
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE ephemeral_instance_leases SET expires_at = now() - interval '1 minute' WHERE instance_id = $1`, sweepInstID)
		return err
	}))
	require.NoError(t, lp.built.EphemeralSweeper.Sweep(ctx, time.Now().UTC()))
	afterSweep := c.do(http.MethodGet, "/eval/trials/"+sweepTrialID, nil, bearer(w.adminA), hA)
	expect(t, afterSweep, http.StatusOK, "")
	require.Equal(t, "infra_error", afterSweep.str("status"))
	require.Equal(t, "lease_expired_reclaimed", afterSweep.str("block_reason"))
	var sweepAuditCnt int64
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT COUNT(*) FROM audit_logs WHERE tenant_id = $1 AND action = 'reconcileAbandonedEvalTrial' AND resource_id = $2`,
			w.tenantA, sweepTrialID).Scan(&sweepAuditCnt)
	}))
	require.Equal(t, int64(1), sweepAuditCnt)

	// =========================================================================
	// ITEM 1 (fork_snapshot_ro): D-058 same-owner enforcement & one-time grant
	// =========================================================================
	memberInstID := ids.New(ids.Instance)
	memberSnapID := ids.New(ids.Snapshot)
	adminInstID := ids.New(ids.Instance)
	adminSnapID := ids.New(ids.Snapshot)
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		for _, pair := range []struct{ inst, snap, owner string }{
			{memberInstID, memberSnapID, ownerID},
			{adminInstID, adminSnapID, adminID},
		} {
			if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
				ID: pair.inst, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: pair.owner,
				Name: "snapsrc-" + pair.inst[len(pair.inst)-6:], InstanceClass: "standard-2c4g",
				TargetID:  pgtype.Text{String: unplacedTarget, Valid: true},
				CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30,
				RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
			}); err != nil {
				return err
			}
			if _, err := q.CreateSnapshot(ctx, sqlc.CreateSnapshotParams{
				ID: pair.snap, TenantID: w.tenantA, ProjectID: w.p1, InstanceID: pair.inst, OwnerID: pair.owner,
				Type: "manual", ObjectKey: "snapshots/" + pair.snap, RuntimeVersionID: pgtype.Text{String: rv, Valid: true},
			}); err != nil {
				return err
			}
			if _, err := q.CompleteSnapshot(ctx, sqlc.CompleteSnapshotParams{
				TenantID: w.tenantA, ID: pair.snap, SizeBytes: 1024,
			}); err != nil {
				return err
			}
		}
		return nil
	}))

	// Cross-owner fork_snapshot_ro MUST fail with 403 PERMISSION_DENIED (adminA cannot fork memberA's snapshot)!
	crossForkSuite := c.do(http.MethodPost, "/eval/suites", map[string]any{
		"project_id": w.p1, "name": "cross-fork-" + uniqueSlug("cf"),
		"seed_kind": "fork_snapshot_ro", "seed_ref": memberSnapID,
	}, bearer(w.adminA), hA)
	expect(t, crossForkSuite, http.StatusCreated, "")
	crossForkRun := c.do(http.MethodPost, "/eval/suites/"+crossForkSuite.str("id")+"/runs", map[string]any{
		"arms": []any{map[string]any{"arm_key": "fork", "route_group_id": rgA, "max_concurrency": 1}},
	}, bearer(w.adminA), hA)
	expect(t, crossForkRun, http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/eval/runs/"+crossForkRun.str("id")+"/trials", map[string]any{
		"target_id": unplacedTarget,
		"arm":       map[string]any{"arm_key": "fork", "route_group_id": rgA, "max_concurrency": 1},
	}, bearer(w.adminA), hA), http.StatusForbidden, "PERMISSION_DENIED")

	// Same-owner fork_snapshot_ro atomically creates an ephemeral instance + OpRestore + one-time read-only grant!
	sameForkSuite := c.do(http.MethodPost, "/eval/suites", map[string]any{
		"project_id": w.p1, "name": "same-fork-" + uniqueSlug("sf"),
		"seed_kind": "fork_snapshot_ro", "seed_ref": adminSnapID,
	}, bearer(w.adminA), hA)
	expect(t, sameForkSuite, http.StatusCreated, "")
	sameForkRun := c.do(http.MethodPost, "/eval/suites/"+sameForkSuite.str("id")+"/runs", map[string]any{
		"arms": []any{map[string]any{"arm_key": "fork", "route_group_id": rgA, "max_concurrency": 1}},
	}, bearer(w.adminA), hA)
	expect(t, sameForkRun, http.StatusCreated, "")
	forkTrial := c.do(http.MethodPost, "/eval/runs/"+sameForkRun.str("id")+"/trials", map[string]any{
		"target_id": unplacedTarget,
		"arm":       map[string]any{"arm_key": "fork", "route_group_id": rgA, "max_concurrency": 1},
	}, bearer(w.adminA), hA)
	expect(t, forkTrial, http.StatusCreated, "")
	forkInstID := forkTrial.str("instance_id")
	var grant sqlc.SnapshotRestoreGrant
	var opType string
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		var gerr error
		grant, gerr = q.GetLatestSnapshotRestoreGrantByDestInstance(ctx, sqlc.GetLatestSnapshotRestoreGrantByDestInstanceParams{
			TenantID: w.tenantA, DestInstanceID: forkInstID,
		})
		if gerr != nil {
			return gerr
		}
		return tx.QueryRow(ctx, `SELECT type FROM operations WHERE tenant_id = $1 AND id = $2`, w.tenantA, grant.OperationID).Scan(&opType)
	}))
	require.Equal(t, adminSnapID, grant.SourceSnapshotID)
	require.Equal(t, adminInstID, grant.SourceInstanceID)
	require.Equal(t, adminID, grant.OwnerID)
	require.Equal(t, "restore", grant.Scope)
	require.True(t, grant.ReadOnly)
	require.Equal(t, "restore", opType)
}

func containsStr(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}
