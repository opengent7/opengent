//go:build integration

package test

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/eval"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/telemetry"
)

func TestEvalBodyCaptureThreeLevelPurgeEpochFenceSecretZeroLeakAndRecordingPipeline(t *testing.T) {
	const masterKeyB64 = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	c := newClient(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = masterKeyB64 })
	w := setupWorld(t, c)
	hA := tenantHeader(w.slugA)
	hB := tenantHeader(w.slugB)
	adminA := mustUserID(t, c, w.adminA)
	adminB := mustUserID(t, c, w.memberB)
	ctx := context.Background()

	// Grant tenant_admin role to memberB in tenant B so we test real tenant-admin scoped operations on tenant B.
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE memberships SET role = 'tenant_admin' WHERE tenant_id = $1 AND user_id = $2`, w.tenantB, adminB)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rawKey, err := base64.StdEncoding.DecodeString(masterKeyB64)
	if err != nil {
		t.Fatal(err)
	}
	box, err := secret.New(rawKey)
	if err != nil {
		t.Fatal(err)
	}

	invariants := telemetry.NewInvariantMetrics()
	evalSvc := eval.NewService(eval.Options{
		Store:      db,
		Audit:      audit.NewRecorder(clock.Real{}),
		Box:        box,
		Invariants: invariants,
	})

	// Seed project, target, suite, run, trial for tenant A and tenant B.
	seedTenantEval := func(tenantID, actorID, slugPrefix string) (prjID, tgtID, suiteID, runID, trialID string) {
		t.Helper()
		prjID = ids.New(ids.Project)
		tgtID = ids.New(ids.Target)
		suiteID = ids.New(ids.EvalSuite)
		runID = ids.New(ids.EvalRun)
		trialID = ids.New(ids.EvalTrial)
		if err := db.WithTenant(ctx, tenantID, actorID, func(q *sqlc.Queries) error {
			if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{
				ID: prjID, TenantID: tenantID, Name: slugPrefix + "-proj", Slug: slugPrefix + "-proj",
				CreatedBy: pgtype.Text{String: actorID, Valid: true},
			}); err != nil {
				return err
			}
			if _, err := q.CreateTarget(ctx, sqlc.CreateTargetParams{
				ID: tgtID, TenantID: tenantID, Name: slugPrefix + "-tgt", Type: "docker",
				MinSandboxLevel: "standard", Labels: []byte("{}"), CreatedBy: pgtype.Text{String: actorID, Valid: true}, AccessMode: "agent",
			}); err != nil {
				return err
			}
			if _, err := q.CreateEvalSuite(ctx, sqlc.CreateEvalSuiteParams{
				ID: suiteID, TenantID: tenantID, ProjectID: prjID, Name: slugPrefix + "-suite",
				SeedKind: "git_ref", SeedRef: "refs/heads/main@1111", VerifyRecipe: []byte("{}"), CaptureEnabled: false, CreatedBy: actorID,
			}); err != nil {
				return err
			}
			if _, err := q.CreateEvalRun(ctx, sqlc.CreateEvalRunParams{
				ID: runID, TenantID: tenantID, SuiteID: suiteID, RunKind: "agent_eval", VerdictMode: "advisory",
				Status: "running", Arms: []byte("[]"), Summary: []byte("{}"), CreatedBy: actorID,
				StartedAt: pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
			}); err != nil {
				return err
			}
			_, err := q.CreateEvalTrial(ctx, sqlc.CreateEvalTrialParams{
				ID: trialID, TenantID: tenantID, RunID: runID, SuiteID: suiteID, RunKind: "agent_eval",
				ArmKey: "arm-1", TargetID: tgtID, RouteGroupID: "mrg_1", MaxConcurrency: 1, Status: "running",
				StartedAt: pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return prjID, tgtID, suiteID, runID, trialID
	}

	_, _, suiteA, runA, trialA := seedTenantEval(w.tenantA, adminA, "eva")
	_, _, suiteB, runB, trialB := seedTenantEval(w.tenantB, adminB, "evb")

	countPayloads := func(tenantID string) int64 {
		t.Helper()
		var n int64
		if err := db.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
			var err error
			n, err = q.CountEvalTrialPayloadsByTenant(ctx, tenantID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// 1. Turning on tenant eval_body_capture while platform allow_body_capture=false fails (409).
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard",
		"eval_body_capture": true,
	}, bearer(w.adminA), hA), http.StatusConflict, "INVALID_STATE")

	// 2. Enable platform allow_body_capture=true, tenant eval_body_capture=true (leaving model_gateway_body_capture=false!),
	// and suite capture_enabled=true.
	expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{
		"allow_body_capture": true,
	}, bearer(w.super)), http.StatusOK, "")
	polResp := c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard",
		"eval_body_capture": true,
	}, bearer(w.adminA), hA)
	expect(t, polResp, http.StatusOK, "")
	sp := polResp.body["security_policy"].(map[string]any)
	if sp["eval_body_capture"] != true || sp["model_gateway_body_capture"] != false {
		t.Fatalf("eval_body_capture must be independent of model_gateway_body_capture: %v", sp)
	}
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugB+"/security-policy", map[string]any{
		"min_sandbox_level": "standard",
		"eval_body_capture": true,
	}, bearer(w.memberB), hB), http.StatusOK, "")

	if _, _, err := evalSvc.SetSuiteCaptureEnabled(ctx, w.tenantA, suiteA, adminA, true); err != nil {
		t.Fatalf("enable suiteA capture: %v", err)
	}
	if _, _, err := evalSvc.SetSuiteCaptureEnabled(ctx, w.tenantB, suiteB, adminB, true); err != nil {
		t.Fatalf("enable suiteB capture: %v", err)
	}

	allowedA, snapA, err := evalSvc.SnapshotCaptureEpochs(ctx, w.tenantA, suiteA)
	if err != nil || !allowedA {
		t.Fatalf("SnapshotCaptureEpochs A = (%v, %+v, %v)", allowedA, snapA, err)
	}
	allowedB, snapB, err := evalSvc.SnapshotCaptureEpochs(ctx, w.tenantB, suiteB)
	if err != nil || !allowedB {
		t.Fatalf("SnapshotCaptureEpochs B = (%v, %+v, %v)", allowedB, snapB, err)
	}

	// 3. Virtual key caller MUST NEVER be attributed to Eval capture even when all 3 gates are open.
	vkRecorded, err := evalSvc.RecordEvalTrialPayload(ctx, eval.RecordEvalPayloadInput{
		TenantID: w.tenantA, SuiteID: suiteA, RunID: runA, TrialID: trialA,
		RequestID: ids.New(ids.ModelRequest), CallerKind: domain.LLMCallerVirtualKey,
		Snapshot: snapA, RequestBody: "virtual key prompt", ResponseBody: "reply",
	})
	if err != nil || vkRecorded {
		t.Fatalf("virtual_key must never record eval trial payload: recorded=%v err=%v", vkRecorded, err)
	}

	// 4. Record encrypted mTLS instance payload containing synthetic secret markers + LLM-as-judge rationale.
	const synthSecret = "OPENGENT_SYNTH_SECRET_M4_NEVER_PERSIST_999"
	score := 0.92
	recOK, err := evalSvc.RecordEvalTrialPayload(ctx, eval.RecordEvalPayloadInput{
		TenantID: w.tenantA, SuiteID: suiteA, RunID: runA, TrialID: trialA,
		RequestID: ids.New(ids.ModelRequest), CallerKind: domain.LLMCallerInstance,
		Snapshot:       snapA,
		RequestBody:    "fix bug using " + synthSecret,
		ResponseBody:   "patched cleanly without leaking " + synthSecret,
		JudgeRationale: "high quality diff; token " + synthSecret + " must be scrubbed",
		JudgeScore:     &score,
	})
	if err != nil || !recOK {
		t.Fatalf("RecordEvalTrialPayload A = (%v, %v)", recOK, err)
	}
	if countPayloads(w.tenantA) != 1 {
		t.Fatalf("expected 1 payload in tenant A, got %d", countPayloads(w.tenantA))
	}

	// Verify ZERO plaintext secret markers in DB raw bytea columns AND in decrypted read view!
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries) error {
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var rawReq, rawResp, rawJudge []byte
		if err := tx.QueryRow(ctx, `SELECT encrypted_request_body, encrypted_response_body, encrypted_judge_rationale FROM eval_trial_payloads WHERE tenant_id = $1`, w.tenantA).
			Scan(&rawReq, &rawResp, &rawJudge); err != nil {
			return err
		}
		for _, blob := range [][]byte{rawReq, rawResp, rawJudge} {
			if strings.Contains(string(blob), synthSecret) || strings.Contains(string(blob), "patched cleanly") {
				t.Fatalf("eval_trial_payloads must be envelope-encrypted and scrubbed, found plaintext in %q", string(blob))
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	views, err := evalSvc.ReadTrialPayloads(ctx, w.tenantA, trialA, adminA)
	if err != nil || len(views) != 1 {
		t.Fatalf("ReadTrialPayloads A = (%d, %v)", len(views), err)
	}
	if strings.Contains(views[0].RequestBody+views[0].ResponseBody+views[0].JudgeRationale, synthSecret) {
		t.Fatalf("decrypted view leaked synthetic secret marker: %+v", views[0])
	}

	// 5. Cross-tenant RLS zero leakage: tenant B cannot read tenant A payloads.
	if _, err := evalSvc.ReadTrialPayloads(ctx, w.tenantB, trialA, adminB); err == nil {
		t.Fatal("RLS violation: tenant B read tenant A eval payloads")
	}

	// 6. Tenant-private Recording -> Secret Scan + Human Approval + Digest-Pinned Fixture Pipeline:
	// 6a. Interactive member session recording MUST be rejected in Go AND by PostgreSQL CHECK constraint!
	if _, err := evalSvc.CreateRecordedFixtureCandidate(ctx, eval.CreateRecordedFixtureInput{
		TenantID: w.tenantA, SuiteID: suiteA, SourceTrialID: trialA, SourceKind: "member_session", Name: "bad-member", ActorID: adminA,
	}); !errors.Is(err, eval.ErrInteractiveSessionRecordingRejected) {
		t.Fatalf("expected ErrInteractiveSessionRecordingRejected, got %v", err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO eval_recorded_fixtures (id, tenant_id, suite_id, source_trial_id, source_kind, name) VALUES ($1, $2, $3, $4, 'member_session', 'bad')`,
			ids.New(ids.EvalRecordedFixture), w.tenantA, suiteA, trialA)
		return err
	}); err == nil {
		t.Fatal("DB CHECK must reject source_kind='member_session'")
	}

	// 6b. Candidate with synthetic secret marker is blocked by secret scan and cannot be approved.
	blockedFix, err := evalSvc.CreateRecordedFixtureCandidate(ctx, eval.CreateRecordedFixtureInput{
		TenantID: w.tenantA, SuiteID: suiteA, SourceTrialID: trialA, Name: "leaky-candidate", ActorID: adminA,
		OverrideTurns: []eval.RecordedFixtureTurn{{Index: 0, RequestBody: "secret " + synthSecret, ResponseBody: "ok"}},
	})
	if err != nil {
		t.Fatalf("CreateRecordedFixtureCandidate blocked: %v", err)
	}
	if blockedFix.SecretScanStatus != eval.SecretScanBlocked || len(blockedFix.SecretScanFindings) == 0 || blockedFix.FixtureDigest != "" {
		t.Fatalf("expected blocked fixture with findings and empty digest, got %+v", blockedFix)
	}
	if _, err := evalSvc.ApproveRecordedFixture(ctx, w.tenantA, blockedFix.ID, adminA); !errors.Is(err, eval.ErrFixtureSecretScanBlocked) {
		t.Fatalf("expected ErrFixtureSecretScanBlocked on approve, got %v", err)
	}

	// 6c. Clean candidate from scrubbed captured trial payloads -> unapproved rejected -> human approve -> loadable for agent_eval, FORBIDDEN for runtime_verification & tenant B!
	cleanFix, err := evalSvc.CreateRecordedFixtureCandidate(ctx, eval.CreateRecordedFixtureInput{
		TenantID: w.tenantA, SuiteID: suiteA, SourceTrialID: trialA, Name: "clean-fixture", ActorID: adminA,
	})
	if err != nil || cleanFix.SecretScanStatus != eval.SecretScanClean || cleanFix.FixtureDigest == "" || cleanFix.ApprovedAt != nil {
		t.Fatalf("unexpected clean candidate: %+v err=%v", cleanFix, err)
	}
	if _, _, err := evalSvc.LoadApprovedTenantFixture(ctx, w.tenantA, cleanFix.ID, eval.RunKindAgentEval); err == nil {
		t.Fatal("unapproved fixture must not load before human approval")
	}
	approvedFix, err := evalSvc.ApproveRecordedFixture(ctx, w.tenantA, cleanFix.ID, adminA)
	if err != nil || approvedFix.ApprovedAt == nil || approvedFix.ApprovedBy != adminA {
		t.Fatalf("ApproveRecordedFixture: %+v err=%v", approvedFix, err)
	}
	if _, _, err := evalSvc.LoadApprovedTenantFixture(ctx, w.tenantA, cleanFix.ID, eval.RunKindRuntimeVerification); !errors.Is(err, eval.ErrTenantFixtureForbiddenInRV) {
		t.Fatalf("tenant fixture must be forbidden in RuntimeVerification, got %v", err)
	}
	if _, _, err := evalSvc.LoadApprovedTenantFixture(ctx, w.tenantB, cleanFix.ID, eval.RunKindAgentEval); err == nil {
		t.Fatal("tenant B must not load tenant A recorded fixture")
	}
	loaded, loadedDigest, err := evalSvc.LoadApprovedTenantFixture(ctx, w.tenantA, cleanFix.ID, eval.RunKindAgentEval)
	if err != nil || loadedDigest != approvedFix.FixtureDigest || len(loaded.Turns) != 1 {
		t.Fatalf("LoadApprovedTenantFixture: turns=%d digest=%q err=%v", len(loaded.Turns), loadedDigest, err)
	}

	// 7. Gate 3 close (Suite capture_enabled=false): same-tx purge + epoch increment + late write fenced even after re-enable!
	_, purgedSuite, err := evalSvc.SetSuiteCaptureEnabled(ctx, w.tenantA, suiteA, adminA, false)
	if err != nil || purgedSuite != 1 || countPayloads(w.tenantA) != 0 {
		t.Fatalf("closing suite gate must purge 1 row in same tx: purged=%d rem=%d err=%v", purgedSuite, countPayloads(w.tenantA), err)
	}
	// Re-enable suite gate -> stale snapA MUST still be fenced!
	if _, _, err := evalSvc.SetSuiteCaptureEnabled(ctx, w.tenantA, suiteA, adminA, true); err != nil {
		t.Fatal(err)
	}
	lateOK, err := evalSvc.RecordEvalTrialPayload(ctx, eval.RecordEvalPayloadInput{
		TenantID: w.tenantA, SuiteID: suiteA, RunID: runA, TrialID: trialA,
		RequestID: ids.New(ids.ModelRequest), CallerKind: domain.LLMCallerInstance,
		Snapshot: snapA, RequestBody: "late stale write", ResponseBody: "must drop",
	})
	if err != nil || lateOK || countPayloads(w.tenantA) != 0 {
		t.Fatalf("stale suite snapshot must be fenced by epoch: ok=%v rem=%d err=%v", lateOK, countPayloads(w.tenantA), err)
	}
	if got := testutil.ToFloat64(invariants.Counter(telemetry.InvariantBodyCaptureEpochFence)); got < 1 {
		t.Fatalf("expected body_capture_epoch_fence metric >= 1, got %v", got)
	}

	// 8. Gate 2 close (Tenant eval_body_capture=false): same-tx purge of tenant A ONLY (tenant B preserved) + epoch fencing!
	_, snapA2, err := evalSvc.SnapshotCaptureEpochs(ctx, w.tenantA, suiteA)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := evalSvc.RecordEvalTrialPayload(ctx, eval.RecordEvalPayloadInput{
		TenantID: w.tenantA, SuiteID: suiteA, RunID: runA, TrialID: trialA,
		RequestID: ids.New(ids.ModelRequest), CallerKind: domain.LLMCallerInstance,
		Snapshot: snapA2, RequestBody: "tenant A row", ResponseBody: "ok", JudgeRationale: "judge A",
	}); err != nil || !ok {
		t.Fatalf("record tenant A row: ok=%v err=%v", ok, err)
	}
	if ok, err := evalSvc.RecordEvalTrialPayload(ctx, eval.RecordEvalPayloadInput{
		TenantID: w.tenantB, SuiteID: suiteB, RunID: runB, TrialID: trialB,
		RequestID: ids.New(ids.ModelRequest), CallerKind: domain.LLMCallerInstance,
		Snapshot: snapB, RequestBody: "tenant B row", ResponseBody: "ok", JudgeRationale: "judge B",
	}); err != nil || !ok {
		t.Fatalf("record tenant B row: ok=%v err=%v", ok, err)
	}

	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard",
		"eval_body_capture": false,
	}, bearer(w.adminA), hA), http.StatusOK, "")
	if countPayloads(w.tenantA) != 0 || countPayloads(w.tenantB) != 1 {
		t.Fatalf("closing tenant A eval_body_capture must purge ONLY tenant A: A=%d B=%d", countPayloads(w.tenantA), countPayloads(w.tenantB))
	}
	// Re-enable tenant A -> stale snapA2 MUST be fenced!
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard",
		"eval_body_capture": true,
	}, bearer(w.adminA), hA), http.StatusOK, "")
	if ok, err := evalSvc.RecordEvalTrialPayload(ctx, eval.RecordEvalPayloadInput{
		TenantID: w.tenantA, SuiteID: suiteA, RunID: runA, TrialID: trialA,
		RequestID: ids.New(ids.ModelRequest), CallerKind: domain.LLMCallerInstance,
		Snapshot: snapA2, RequestBody: "late tenant write", ResponseBody: "must drop",
	}); err != nil || ok || countPayloads(w.tenantA) != 0 {
		t.Fatalf("stale tenant snapshot must be fenced: ok=%v rem=%d err=%v", ok, countPayloads(w.tenantA), err)
	}

	// 9. Gate 1 close (Platform allow_body_capture=false): same-tx physical purge across ALL tenants + epoch fencing!
	expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{
		"allow_body_capture": false,
	}, bearer(w.super)), http.StatusOK, "")
	if countPayloads(w.tenantA) != 0 || countPayloads(w.tenantB) != 0 {
		t.Fatalf("closing platform allow_body_capture must purge all tenants: A=%d B=%d", countPayloads(w.tenantA), countPayloads(w.tenantB))
	}
	// Re-enable platform gate -> stale snapB MUST still be fenced!
	expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{
		"allow_body_capture": true,
	}, bearer(w.super)), http.StatusOK, "")
	if ok, err := evalSvc.RecordEvalTrialPayload(ctx, eval.RecordEvalPayloadInput{
		TenantID: w.tenantB, SuiteID: suiteB, RunID: runB, TrialID: trialB,
		RequestID: ids.New(ids.ModelRequest), CallerKind: domain.LLMCallerInstance,
		Snapshot: snapB, RequestBody: "late platform write", ResponseBody: "must drop",
	}); err != nil || ok || countPayloads(w.tenantB) != 0 {
		t.Fatalf("stale platform snapshot must be fenced: ok=%v rem=%d err=%v", ok, countPayloads(w.tenantB), err)
	}
}
