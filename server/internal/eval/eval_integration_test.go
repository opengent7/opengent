//go:build integration

package eval

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

type stubVerifyExecutor struct {
	res *oginit.VerifyResult
}

func (s *stubVerifyExecutor) RunVerify(_ context.Context, _, _ string, req oginit.VerifyRequest) (*oginit.VerifyResult, error) {
	cp := *s.res
	cp.RecipeID = req.RecipeID
	cp.RecipeDigest = oginit.CanonicalVerifyDigest(req)
	return &cp, nil
}

var (
	integrationDiscard = slog.New(slog.NewTextHandler(io.Discard, nil))
	sharedPGPool       = storetest.NewPostgresPool(func(ctx context.Context, dbURL string) error {
		return store.Migrate(ctx, dbURL, integrationDiscard)
	})
)

func TestMain(m *testing.M) {
	flag.Parse()
	if f := flag.Lookup("test.list"); f != nil && f.Value.String() != "" {
		os.Exit(m.Run())
	}
	code := m.Run()
	if err := sharedPGPool.Close(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "storetest: close shared postgres pool: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

func TestAgentEvalMVPDBInvariantsRLSLedgerAndTrialAB(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := sharedPGPool.FreshMigratedDB(t)
	db, err := store.Open(ctx, url, 5, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)

	planID := ids.New(ids.Plan)
	tnt1, tnt2 := ids.New(ids.Tenant), ids.New(ids.Tenant)
	prj1 := ids.New(ids.Project)
	usr1 := ids.New(ids.User)
	tgt1 := ids.New(ids.Target)
	rtv1 := ids.New(ids.RuntimeVersion)
	instA, instB := ids.New(ids.Instance), ids.New(ids.Instance)
	plugID := ids.New(ids.ProviderPlugin)
	apprID := ids.New(ids.PluginEvalApproval)
	digest := "sha256-0123456789abcdef0123456789abcdef0123456789ab"

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		stmts := []struct {
			q    string
			args []any
		}{
			{`INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Plan')`, []any{planID, "p-" + planID[4:10]}},
			{`INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'T1', $3)`, []any{tnt1, "t1-" + tnt1[4:10], planID}},
			{`INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'T2', $3)`, []any{tnt2, "t2-" + tnt2[4:10], planID}},
			{`INSERT INTO users (id, email, name, status) VALUES ($1, 'a@t1.test', 'Admin', 'active')`, []any{usr1}},
			{`INSERT INTO projects (id, tenant_id, slug, name, created_by) VALUES ($1, $2, 'proj-1', 'proj-1', $3)`, []any{prj1, tnt1, usr1}},
			{`INSERT INTO execution_targets (id, tenant_id, name, type, created_by) VALUES ($1, $2, 'docker-1', 'docker', $3)`, []any{tgt1, tnt1, usr1}},
			{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, runtime_agent_version, status, is_default) VALUES ($1, '0.9.0', 'ghcr.io/opengent/runtime@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', '0.1.0', '0.9.0', 'published', true)`, []any{rtv1}},
			{`INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, target_id, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, data_class)
			  VALUES ($1, $2, $3, $4, 'eval-a', 'running', $5, 'standard', 1000, 1073741824, 10737418240, $6, 'ghcr.io/opengent/runtime@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', 'standard', 'ephemeral'),
			         ($7, $2, $3, $4, 'eval-b', 'running', $5, 'standard', 1000, 1073741824, 10737418240, $6, 'ghcr.io/opengent/runtime@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', 'standard', 'ephemeral')`, []any{instA, tnt1, prj1, usr1, tgt1, rtv1, instB}},
			{`INSERT INTO model_gateway_provider_plugins (id, tenant_id, spec, package_name, resolved_version, package_digest, provider_id, status)
			  VALUES ($1, $2, '@magpie-community/opencode-copilot-auth@0.2.0', '@magpie-community/opencode-copilot-auth', '0.2.0', $3, 'copilot', 'ready')`, []any{plugID, tnt1, digest}},
			{`INSERT INTO plugin_eval_approvals (id, tenant_id, plugin_id, spec, version, integrity_digest, tos_ack_actor, approved_by)
			  VALUES ($1, $2, $3, '@magpie-community/opencode-copilot-auth@0.2.0', '0.2.0', $4, $5, $5)`, []any{apprID, tnt1, plugID, digest, usr1}},
		}
		for _, s := range stmts {
			if _, err := tx.Exec(ctx, s.q, s.args...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	err = db.WithScopeTx(ctx, store.Scope{TenantID: tnt1}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE plugin_eval_approvals SET integrity_digest = 'sha256-tampered000000000000000000000000000000000000' WHERE id = $1`, apprID)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Fatalf("expected append-only immutability error on plugin_eval_approvals, got %v", err)
	}

	targets := &stubTargetLookup{targets: map[string]TenantTarget{tnt1 + ":" + tgt1: {ID: tgt1, TenantID: tnt1, Ready: true}}}
	quotas := &stubQuotaChecker{remaining: 5}
	otlp := &captureTelemetry{}
	svc := NewService(Options{
		Store:     db,
		Audit:     audit.NewRecorder(clock.Real{}),
		Targets:   targets,
		Quotas:    quotas,
		Verifier:  &stubVerifyExecutor{res: &oginit.VerifyResult{ExitCode: 0, PassedCount: 8, LogPath: "/home/agent/.opengent/verify.log"}},
		Telemetry: otlp,
	})

	suite, err := svc.CreateSuite(ctx, CreateSuiteInput{
		TenantID:  tnt1,
		ProjectID: prj1,
		ActorID:   usr1,
		Name:      "swe-bench-lite",
		SeedKind:  SeedKindGitRef,
		SeedRef:   "refs/heads/main@abc123",
		VerifyRecipe: oginit.VerifyRequest{
			RecipeID:      "unit-gate",
			Command:       []string{"go", "test", "./..."},
			EgressProfile: oginit.EgressProfileHermetic,
		},
	})
	if err != nil {
		t.Fatalf("CreateSuite: %v", err)
	}

	run, err := svc.StartRun(ctx, StartRunInput{
		TenantID: tnt1,
		SuiteID:  suite.ID,
		ActorID:  usr1,
		Arms: []ArmSpec{
			{ArmKey: "arm-a", RouteGroupID: "mrg_a", AgentVersion: "1.0", EvalApprovalID: apprID, MaxConcurrency: 4},
			{ArmKey: "arm-b", RouteGroupID: "mrg_b", AgentVersion: "2.0"},
		},
	})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}
	if run.VerdictMode != VerdictModeAdvisory {
		t.Fatalf("default verdict_mode = %q, want advisory", run.VerdictMode)
	}

	err = db.WithScopeTx(ctx, store.Scope{TenantID: tnt1}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO eval_trials (id, tenant_id, run_id, suite_id, run_kind, arm_key, target_id, eval_approval_id, eval_approval_digest)
			VALUES ($1, $2, $3, $4, 'runtime_verification', 'rv-bad', $5, $6, $7)`,
			ids.New(ids.EvalTrial), tnt1, run.ID, suite.ID, tgt1, apprID, digest)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "eval_trials_rv_no_eval_approval_check") {
		t.Fatalf("expected DB CHECK eval_trials_rv_no_eval_approval_check violation, got %v", err)
	}

	trA, err := svc.ClaimTrial(ctx, ClaimTrialInput{
		TenantID: tnt1, ProjectID: prj1, RunID: run.ID, SuiteID: suite.ID, ActorID: usr1,
		Arm: run.Arms[0], TargetID: tgt1, InstanceID: instA, EvalApprovalID: apprID,
	})
	if err != nil {
		t.Fatalf("ClaimTrial arm-a: %v", err)
	}
	if trA.MaxConcurrency != 1 || trA.EvalApprovalDigest != digest {
		t.Fatalf("unexpected arm-a pinning: conc=%d digest=%q", trA.MaxConcurrency, trA.EvalApprovalDigest)
	}
	if _, err := svc.ClaimTrial(ctx, ClaimTrialInput{
		TenantID: tnt1, ProjectID: prj1, RunID: run.ID, SuiteID: suite.ID, ActorID: usr1,
		Arm: run.Arms[0], TargetID: tgt1, InstanceID: ids.New(ids.Instance), EvalApprovalID: apprID,
	}); err == nil {
		t.Fatal("second concurrent trial on #31 route must be rejected by concurrency=1 cap")
	}

	forged := run.Arms[0]
	forged.RouteGroupID = "mrg_forged"
	if _, err := svc.ClaimTrial(ctx, ClaimTrialInput{
		TenantID: tnt1, ProjectID: prj1, RunID: run.ID, SuiteID: suite.ID, ActorID: usr1,
		Arm: forged, TargetID: tgt1, InstanceID: ids.New(ids.Instance),
	}); errs.From(err).Code != errs.CodeInvalidArgument {
		t.Fatalf("forged route must be rejected, got %v", err)
	}
	relaxed := run.Arms[0]
	relaxed.EvalApprovalID, relaxed.MaxConcurrency = "", 8
	if _, err := svc.ClaimTrial(ctx, ClaimTrialInput{
		TenantID: tnt1, ProjectID: prj1, RunID: run.ID, SuiteID: suite.ID, ActorID: usr1,
		Arm: relaxed, TargetID: tgt1, InstanceID: ids.New(ids.Instance),
	}); !errors.Is(err, ErrConcurrencyLimitReached) {
		t.Fatalf("relaxed arm claim must hit declared route cap, got %v", err)
	}

	raceRun, err := svc.StartRun(ctx, StartRunInput{
		TenantID: tnt1, SuiteID: suite.ID, ActorID: usr1,
		Arms: []ArmSpec{{ArmKey: "arm-race", RouteGroupID: "mrg_race", AgentVersion: "1.0", EvalApprovalID: apprID, MaxConcurrency: 4}},
	})
	if err != nil {
		t.Fatalf("StartRun race: %v", err)
	}
	instRace := ids.New(ids.Instance)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, target_id, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, data_class)
			SELECT $1, tenant_id, project_id, owner_id, 'eval-race', state, target_id, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, data_class
			FROM agent_instances WHERE id = $2`, instRace, instA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	const racers = 8
	results := make(chan error, racers)
	start := make(chan struct{})
	for range racers {
		go func() {
			<-start
			_, err := svc.ClaimTrial(ctx, ClaimTrialInput{
				TenantID: tnt1, ProjectID: prj1, RunID: raceRun.ID, SuiteID: suite.ID, ActorID: usr1,
				Arm: raceRun.Arms[0], TargetID: tgt1, InstanceID: instRace, EvalApprovalID: apprID,
			})
			results <- err
		}()
	}
	close(start)
	succeeded := 0
	for range racers {
		err := <-results
		switch {
		case err == nil:
			succeeded++
		case !errors.Is(err, ErrConcurrencyLimitReached):
			t.Fatalf("unexpected parallel claim error: %v", err)
		}
	}
	if succeeded != 1 {
		t.Fatalf("parallel claims on cap=1 route: %d succeeded, want exactly 1", succeeded)
	}

	now := time.Now().UTC()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tnt1}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO ephemeral_instance_leases (id, tenant_id, instance_id, owner_kind, owner_ref_id, expires_at)
			VALUES ($1, $2, $3, 'agent_eval', $4, $5)`,
			ids.New(ids.EphemeralLease), tnt1, instA, trA.ID, now.Add(time.Hour)); err != nil {
			return err
		}
		reqInst := ids.New(ids.ModelRequest)
		reqVK := ids.New(ids.ModelRequest)
		if _, err := tx.Exec(ctx, `
			INSERT INTO llm_usage_events (
				event_id, event_kind, request_id, tenant_id, project_id, user_id, instance_id, caller_kind,
				target_scope, input_tokens, output_tokens, usage_status, status, error_class, method, protocol_path,
				status_code, latency_ms, bytes_in, bytes_out, client_aborted, cost_amount, cost_currency, cost_status, cost_source, occurred_at
			) VALUES
			($1, 'request_terminal', $1, $2, $3, $4, $5, 'instance', 'tenant', 120, 40, 'complete', 'succeeded', 'none', 'POST', 'model_gateway', 200, 350, 100, 200, false, 0.02, 'USD', 'priced', 'catalog', $6),
			($7, 'request_terminal', $7, $2, $3, $4, $5, 'virtual_key', 'tenant', 9999, 9999, 'complete', 'succeeded', 'none', 'POST', 'model_gateway', 200, 9999, 100, 200, false, 99.99, 'USD', 'priced', 'catalog', $6)`,
			reqInst, tnt1, prj1, usr1, instA, now, reqVK); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO llm_attempts (
				attempt_id, tenant_id, request_id, attempt_no, project_id, user_id, instance_id, caller_kind, target_scope,
				route_group_id, revision_id, provider_id, account_id, requested_model, status, error_class, status_code, wrote, latency_ms, first_byte_ms, started_at, finished_at
			) VALUES
			($1, $2, $3, 1, $4, $5, $6, 'instance', 'tenant', 'mrg_a', 'mrr_1', 'mgw_1', 'mga_1', 'm1', 'failed', 'upstream_http', 502, false, 100, 0, $7, $7),
			($8, $2, $3, 2, $4, $5, $6, 'instance', 'tenant', 'mrg_a', 'mrr_1', 'mgw_1', 'mga_2', 'm1', 'succeeded', 'none', 200, true, 250, 50, $7, $7)`,
			ids.New(ids.LLMAttempt), tnt1, reqInst, prj1, usr1, instA, now, ids.New(ids.LLMAttempt))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	doneA, err := svc.CompleteTrial(ctx, CompleteTrialInput{
		TenantID: tnt1, ProjectID: prj1, TrialID: trA.ID, ActorID: usr1,
		Mutation: &MutationSummary{MutantsTotal: 4, MutantsKilled: 4},
		Contract: &ContractCheckSummary{ChecksTotal: 2, ChecksPassed: 2},
	})
	if err != nil {
		t.Fatalf("CompleteTrial arm-a: %v", err)
	}
	if doneA.Status != TrialStatusPassed {
		t.Fatalf("arm-a status = %q, want passed", doneA.Status)
	}
	if doneA.LedgerSummary.RequestCount != 1 || doneA.LedgerSummary.InputTokens != 120 || doneA.LedgerSummary.FailoverCount != 1 {
		t.Fatalf("virtual_key leaked or failover miscounted in L5 ledger: %+v", doneA.LedgerSummary)
	}

	trB, err := svc.ClaimTrial(ctx, ClaimTrialInput{
		TenantID: tnt1, ProjectID: prj1, RunID: run.ID, SuiteID: suite.ID, ActorID: usr1,
		Arm: run.Arms[1], TargetID: tgt1, InstanceID: instB,
	})
	if err != nil {
		t.Fatalf("ClaimTrial arm-b: %v", err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tnt1}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO ephemeral_instance_leases (id, tenant_id, instance_id, owner_kind, owner_ref_id, expires_at)
			VALUES ($1, $2, $3, 'agent_eval', $4, $5)`,
			ids.New(ids.EphemeralLease), tnt1, instB, trB.ID, now.Add(time.Hour))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	doneB, err := svc.CompleteTrial(ctx, CompleteTrialInput{
		TenantID: tnt1, ProjectID: prj1, TrialID: trB.ID, ActorID: usr1,
		Contract: &ContractCheckSummary{ChecksTotal: 2, ChecksPassed: 1, ChecksFailed: 1},
	})
	if err != nil {
		t.Fatalf("CompleteTrial arm-b: %v", err)
	}
	if doneB.Status != TrialStatusFailed {
		t.Fatalf("arm-b status = %q, want failed", doneB.Status)
	}

	finished, err := svc.FinishRun(ctx, tnt1, run.ID, usr1)
	if err != nil {
		t.Fatalf("FinishRun: %v", err)
	}
	if finished.Summary.VerdictMode != VerdictModeAdvisory || len(finished.Summary.Arms) != 2 {
		t.Fatalf("unexpected finished run summary: %+v", finished.Summary)
	}
	if len(otlp.events) != 2 || otlp.events[0].RequestBodyPreview != "" || otlp.events[0].ResponseBodyPreview != "" {
		t.Fatalf("expected 2 metadata-only OTLP events, got %+v", otlp.events)
	}

	if err := db.WithScope(ctx, store.Scope{TenantID: tnt2}, func(q *sqlc.Queries) error {
		if _, err := q.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: tnt1, ID: suite.ID}); err == nil {
			t.Fatal("RLS violation: tenant 2 read tenant 1 eval_suite")
		}
		if _, err := q.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: tnt1, ID: trA.ID}); err == nil {
			t.Fatal("RLS violation: tenant 2 read tenant 1 eval_trial")
		}
		if _, err := q.GetPluginEvalApprovalByID(ctx, sqlc.GetPluginEvalApprovalByIDParams{TenantID: tnt1, ID: apprID}); err == nil {
			t.Fatal("RLS violation: tenant 2 read tenant 1 plugin_eval_approval")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tnt1}, func(q *sqlc.Queries, _ pgx.Tx) error {
		revoked, err := q.RevokeActivePluginEvalApprovalsForPlugin(ctx, sqlc.RevokeActivePluginEvalApprovalsForPluginParams{
			TenantID: tnt1, PluginID: plugID, RevokedBy: usr1, RevokeReason: domain.EvalBlockReasonApprovalRevoked,
		})
		if err != nil || len(revoked) != 1 {
			t.Fatalf("revoke approval: len=%d err=%v", len(revoked), err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	err = db.WithScopeTx(ctx, store.Scope{TenantID: tnt1}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE plugin_eval_approvals SET revoked_at = NULL WHERE id = $1`, apprID)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "already revoked") {
		t.Fatalf("expected append-only trigger to reject un-revoking approval, got %v", err)
	}
}
