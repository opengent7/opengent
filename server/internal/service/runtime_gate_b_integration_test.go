//go:build integration

package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/replay"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type stubGateBDriver struct {
	plugin        *replay.Plugin
	fixtureDigest string
	runID         string
	stepsRan      []string
}

func (d *stubGateBDriver) ExecuteStep(ctx context.Context, inst sqlc.AgentInstance, cli, step string) error {
	d.stepsRan = append(d.stepsRan, cli+":"+step)
	// On stream_output step, send a real deterministic request through the replay plugin.
	if step == GateBStepStreamOutput {
		certID := inst.TunnelCertSerial
		if certID == "" {
			certID = inst.ID
		}
		rctx := replay.WithSessionContext(ctx, replay.SessionContext{
			Key: replay.SessionKey{
				TenantID:          inst.TenantID,
				VerificationRunID: d.runID,
				InstanceCertID:    certID,
			},
			FixtureDigest: d.fixtureDigest,
		})
		body := []byte(`{"cli":"` + cli + `","step":"stream_output"}`)
		w := httptest.NewRecorder()
		if _, err := d.plugin.Call(rctx, modelgateway.CallRequest{
			Protocol: wire.Chat,
			Method:   http.MethodPost,
			Path:     "v1/chat/completions",
			Body:     body,
		}, w); err != nil {
			return err
		}
	}
	return nil
}

func TestRuntimeGateBEphemeralAndUnifiedRequiredGateEvaluator(t *testing.T) {
	ctx := context.Background()
	db, _ := startServicePG(t)
	tenantID, _, projectID, ownerID, _, _ := seedServiceFixture(t, db)
	now := time.Now().UTC().Truncate(time.Second)
	clk := fixedClock(now)
	rec := audit.NewRecorder(clk)

	rtID := ids.New(ids.RuntimeVersion)
	verID := ids.New(ids.RuntimeVerification)
	instID := ids.New(ids.Instance)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, installed_clis, cli_order)
			VALUES ($1, $2, 'ghcr.io/opengent/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', '1.9.0', 'testing', '{"codex":"1.0.0","claude":"2.0.0"}'::jsonb, ARRAY['claude','codex'])`,
			rtID, "v-gateb-"+rtID[4:10]); err != nil {
			return err
		}
		if _, err := q.CreateEphemeralInstance(ctx, sqlc.CreateEphemeralInstanceParams{
			ID: instID, TenantID: tenantID, ProjectID: projectID, OwnerID: ownerID, Name: "verify-" + verID,
			InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rtID, Image: "ghcr.io/opengent/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		if _, err := q.CreateEphemeralLease(ctx, sqlc.CreateEphemeralLeaseParams{
			ID: ids.New(ids.EphemeralLease), TenantID: tenantID, InstanceID: instID,
			OwnerKind: domain.EphemeralOwnerRuntimeVerification, OwnerRefID: verID,
			ExpiresAt: ts(now.Add(30 * time.Minute)),
		}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed gate b fixture: %v", err)
	}

	bClaude := []byte(`{"cli":"claude","step":"stream_output"}`)
	bCodex := []byte(`{"cli":"codex","step":"stream_output"}`)
	fixture := replay.Fixture{
		FixtureVersion:     "gate-b-v1",
		FixtureID:          "gate-b-full-variant",
		Protocol:           wire.Chat,
		RequiredT3Restarts: 2, // 1 per declared CLI (claude + codex)
		Steps: []replay.Step{
			{
				Seq:                   0,
				Method:                http.MethodPost,
				Path:                  "v1/chat/completions",
				ExpectedRequestDigest: replay.CanonicalRequestDigest(wire.Chat, http.MethodPost, "v1/chat/completions", bClaude),
				ResponseBody:          `{"choices":[{"message":{"content":"claude-ok"}}]}`,
				Usage:                 meter.Usage{Input: 10, Output: 5},
				RestartT3After:        true,
			},
			{
				Seq:                   1,
				Method:                http.MethodPost,
				Path:                  "v1/chat/completions",
				ExpectedRequestDigest: replay.CanonicalRequestDigest(wire.Chat, http.MethodPost, "v1/chat/completions", bCodex),
				ResponseBody:          `{"choices":[{"message":{"content":"codex-ok"}}]}`,
				Usage:                 meter.Usage{Input: 11, Output: 6},
				RestartT3After:        true,
			},
		},
	}
	fDigest, err := fixture.Digest()
	if err != nil {
		t.Fatal(err)
	}
	pgSessions := replay.NewPGSessionStore(db)
	rp := replay.New(replay.Options{Sessions: pgSessions, Fixtures: []replay.Fixture{fixture}})
	driver := &stubGateBDriver{plugin: rp, fixtureDigest: fDigest, runID: verID}

	runner := &ScriptedGateBRunner{
		Driver:      driver,
		Sessions:    pgSessions,
		Fixture:     fixture,
		Environment: "docker-local",
		CountBodies: func(ctx context.Context, tid, _ string) (int64, int64, error) {
			var llmRows int64
			err := db.WithScope(ctx, store.Scope{TenantID: tid}, func(_ *sqlc.Queries) error {
				return db.Pool().QueryRow(ctx, `SELECT count(*) FROM llm_request_payloads WHERE tenant_id = $1`, tid).Scan(&llmRows)
			})
			return llmRows, 0, err
		},
	}

	var rv sqlc.RuntimeVersion
	var inst sqlc.AgentInstance
	if err := db.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		if rv, err = q.GetRuntimeVersion(ctx, rtID); err != nil {
			return err
		}
		inst, err = q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: tenantID, ID: instID})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	ev, status, err := runner.RunGateB(ctx, sqlc.RuntimeVerification{ID: verID, RuntimeVersionID: rtID, TenantID: tenantID}, rv, inst)
	if err != nil || status != domain.GateCoveragePassed {
		t.Fatalf("RunGateB = (%+v, %s, %v), want passed", ev, status, err)
	}
	if ev.RuntimeVariant != "full" || ev.ConsumedSteps != 2 || ev.UnmatchedHits != 0 || ev.FallbackAttempts != 0 || ev.T3RestartsObserved != 2 || ev.BodyPayloadRows != 0 {
		t.Fatalf("unexpected GateB evidence: %+v", ev)
	}
	if len(driver.stepsRan) != len(MandatoryGateBSteps)*2 {
		t.Fatalf("expected %d steps across 2 CLIs, ran %d", len(MandatoryGateBSteps)*2, len(driver.stepsRan))
	}

	// Verify unified required-gate evaluator in requireRuntimeVerification & maybeAutoPromoteRuntime!
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		// 1. Store a report with selfcheck=passed, gate_b=not_run.
		repAOnly, _ := json.Marshal(RuntimeVerificationReport{
			Checks:   []runtimeagent.Check{{Name: "t3", Status: "pass"}},
			Coverage: &domain.RuntimeVerificationCoverage{SelfCheck: domain.GateCoveragePassed, GateB: domain.GateCoverageNotRun},
		})
		if _, err := q.CreateRuntimeVerification(ctx, sqlc.CreateRuntimeVerificationParams{
			ID: verID, RuntimeVersionID: rtID, TenantID: tenantID, Report: repAOnly, CreatedBy: "tester",
		}); err != nil {
			return err
		}
		if _, err := q.UpdateRuntimeVerification(ctx, sqlc.UpdateRuntimeVerificationParams{
			ID: verID, Status: "passed", InstanceID: text(instID), Report: repAOnly, FinishedAt: ts(now),
		}); err != nil {
			return err
		}
		// Require [selfcheck, gate_b]: MUST block release when gate_b is not_run!
		strictSettings := domain.RuntimeRegistrationSettings{
			AutoVerifyOnRegister: true,
			AutoPromote:          domain.RuntimeAutoPromoteOnVerified,
			PromotionRequires:    []string{domain.RuntimeGateSelfCheck, domain.RuntimeGateB},
		}
		if _, err := q.UpdateRuntimeRegistrationSettings(ctx, strictSettings.JSON()); err != nil {
			return err
		}
		if err := requireRuntimeVerification(ctx, q, rtID, RuntimeVerificationOverride{}); errs.From(err).Code != errs.CodeInvalidState {
			t.Fatalf("requireRuntimeVerification with gate_b=not_run err = %v, want INVALID_STATE", err)
		}

		// 2. Update verification with gate_b=passed -> unified evaluator now allows BOTH release AND auto-promote!
		repFull := RuntimeVerificationReport{
			Checks:   []runtimeagent.Check{{Name: "t3", Status: "pass"}},
			Coverage: &domain.RuntimeVerificationCoverage{SelfCheck: domain.GateCoveragePassed, GateB: domain.GateCoveragePassed},
			GateB:    &ev,
		}
		repFullRaw, _ := json.Marshal(repFull)
		vRow, err := q.UpdateRuntimeVerification(ctx, sqlc.UpdateRuntimeVerificationParams{
			ID: verID, Status: "passed", InstanceID: text(instID), Report: repFullRaw, FinishedAt: ts(now),
		})
		if err != nil {
			return err
		}
		if err := requireRuntimeVerification(ctx, q, rtID, RuntimeVerificationOverride{}); err != nil {
			t.Fatalf("requireRuntimeVerification with gate_b=passed failed: %v", err)
		}
		svc := NewRuntimeVerificationService(db, rec, nil, nil)
		promoted, err := svc.maybeAutoPromoteRuntime(ctx, q, vRow, repFull)
		if err != nil || promoted == nil || promoted.ID != rtID || !promoted.IsDefault {
			t.Fatalf("maybeAutoPromoteRuntime = (%+v, %v), want promoted default %s", promoted, err, rtID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
