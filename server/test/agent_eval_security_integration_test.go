//go:build integration

package test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestAgentEvalPluginApprovalRevocationAndLiveLeaseResolution(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=" })
	w := setupWorld(t, c)
	hA := tenantHeader(w.slugA)
	adminID := mustUserID(t, c, w.adminA)
	ctx := context.Background()

	const (
		pinnedSpec = "@magpie-community/opencode-copilot-auth@1.2.3"
		digest     = "sha512-BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB="
	)

	// Enable two-layer #31 admission for tenant A.
	expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{
		"allow_provider_plugins":                    true,
		"allow_tenant_subscription_plugin_approval": true,
	}, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level":              "standard",
		"model_gateway_provider_plugins": true,
		"subscription_plugin_approvals": []map[string]any{
			{"spec": pinnedSpec, "integrity": digest, "tos_ack": true},
		},
	}, bearer(w.adminA), hA), http.StatusOK, "")

	// Seed installed plugin + runtime version + tenant project + target + suite + run.
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	pluginID := ids.New(ids.ProviderPlugin)
	prjID := ids.New(ids.Project)
	tgtID := ids.New(ids.Target)
	suiteID := ids.New(ids.EvalSuite)
	runID := ids.New(ids.EvalRun)
	if err := db.WithTenant(ctx, w.tenantA, adminID, func(q *sqlc.Queries) error {
		if _, err := q.CreateTenantProviderPlugin(ctx, sqlc.CreateTenantProviderPluginParams{
			ID:                  pluginID,
			TenantID:            w.tenantA,
			Spec:                pinnedSpec,
			PackageName:         "@magpie-community/opencode-copilot-auth",
			ResolvedVersion:     "1.2.3",
			PackageDigest:       digest,
			ProviderID:          "copilot",
			DisplayName:         "Copilot Eval",
			Status:              domain.ProviderPluginStatusReady,
			AuthMethods:         []byte("[]"),
			PluginOptionsSchema: []byte("[]"),
			PluginOptions:       []byte("{}"),
			DiscoveredModels:    []byte("[]"),
			Capabilities:        []byte("{}"),
		}); err != nil {
			return err
		}
		if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{
			ID:        prjID,
			TenantID:  w.tenantA,
			Name:      "eval-proj",
			Slug:      "eval-proj",
			CreatedBy: pgtype.Text{String: adminID, Valid: true},
		}); err != nil {
			return err
		}
		if _, err := q.CreateTarget(ctx, sqlc.CreateTargetParams{
			ID:              tgtID,
			TenantID:        w.tenantA,
			Name:            "eval-docker",
			Type:            "docker",
			MinSandboxLevel: "standard",
			Labels:          []byte("{}"),
			CreatedBy:       pgtype.Text{String: adminID, Valid: true},
			AccessMode:      "agent",
		}); err != nil {
			return err
		}
		if _, err := q.CreateEvalSuite(ctx, sqlc.CreateEvalSuiteParams{
			ID:             suiteID,
			TenantID:       w.tenantA,
			ProjectID:      prjID,
			Name:           "eval-suite-1",
			SeedKind:       "git_ref",
			SeedRef:        "refs/heads/main@deadbeef",
			VerifyRecipe:   []byte("{}"),
			CaptureEnabled: false,
			CreatedBy:      adminID,
		}); err != nil {
			return err
		}
		_, err := q.CreateEvalRun(ctx, sqlc.CreateEvalRunParams{
			ID:          runID,
			TenantID:    w.tenantA,
			SuiteID:     suiteID,
			RunKind:     "agent_eval",
			VerdictMode: "advisory",
			Status:      "running",
			Arms:        []byte("[]"),
			Summary:     []byte("{}"),
			CreatedBy:   adminID,
			StartedAt:   pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 1. :approve-eval requires tos_ack=true.
	expect(t, c.do(http.MethodPost, "/model-gateway/provider-plugins/"+pluginID+":approve-eval", map[string]any{
		"tos_ack": false,
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 2. :approve-eval with tos_ack=true creates an append-only digest-pinned approval.
	apprResp := c.do(http.MethodPost, "/model-gateway/provider-plugins/"+pluginID+":approve-eval", map[string]any{
		"tos_ack": true,
	}, bearer(w.adminA), hA)
	expect(t, apprResp, http.StatusCreated, "")
	approvalID := apprResp.body["id"].(string)
	if apprResp.body["integrity_digest"] != digest {
		t.Fatalf("unexpected approval digest: %v", apprResp.body)
	}

	// Helper: create an ephemeral instance + lease + running eval_trial pinned to approvalID.
	seedTrialAndLease := func(appr string) (instID, trialID string) {
		t.Helper()
		instID = ids.New(ids.Instance)
		trialID = ids.New(ids.EvalTrial)
		if err := db.WithTenant(ctx, w.tenantA, adminID, func(q *sqlc.Queries) error {
			if _, err := q.CreateEphemeralInstance(ctx, sqlc.CreateEphemeralInstanceParams{
				ID:               instID,
				TenantID:         w.tenantA,
				ProjectID:        prjID,
				OwnerID:          adminID,
				Name:             "eval-" + instID[len(instID)-8:],
				TargetID:         pgtype.Text{String: tgtID, Valid: true},
				InstanceClass:    "standard",
				CpuMillis:        1000,
				MemoryBytes:      1 << 30,
				DiskBytes:        1 << 30,
				RuntimeVersionID: rv,
				Image:            fakeDigestImage(),
				SandboxLevel:     "standard",
			}); err != nil {
				return err
			}
			if _, err := q.CreateEvalTrial(ctx, sqlc.CreateEvalTrialParams{
				ID:                 trialID,
				TenantID:           w.tenantA,
				RunID:              runID,
				SuiteID:            suiteID,
				RunKind:            "agent_eval",
				ArmKey:             "copilot-arm",
				TargetID:           tgtID,
				RouteGroupID:       "mrg_sub",
				InstanceID:         pgtype.Text{String: instID, Valid: true},
				EvalApprovalID:     pgtype.Text{String: appr, Valid: true},
				EvalApprovalDigest: digest,
				MaxConcurrency:     1,
				Status:             "running",
				StartedAt:          pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
			}); err != nil {
				return err
			}
			_, err := q.CreateEphemeralLease(ctx, sqlc.CreateEphemeralLeaseParams{
				ID:         ids.New(ids.EphemeralLease),
				TenantID:   w.tenantA,
				InstanceID: instID,
				OwnerKind:  domain.EphemeralOwnerAgentEval,
				OwnerRefID: trialID,
				ExpiresAt:  pgtype.Timestamptz{Time: time.Now().UTC().Add(time.Hour), Valid: true},
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return instID, trialID
	}

	inst1, trial1 := seedTrialAndLease(approvalID)

	// 3. DBEphemeralLeaseResolver sees active approval & exact digest before revocation.
	resolver := service.NewDBEphemeralLeaseResolver(db)
	b, err := resolver.ResolveEphemeralLease(ctx, w.tenantA, inst1)
	if err != nil || b == nil || !b.EvalApprovalActive || b.TrialID != trial1 || b.EvalApprovalDigest != digest {
		t.Fatalf("expected active eval binding, got (%+v, %v)", b, err)
	}

	// 4. :revoke-eval revokes approval AND blocks in-flight trial in the SAME transaction.
	revResp := c.do(http.MethodPost, "/model-gateway/provider-plugins/"+pluginID+":revoke-eval", map[string]any{
		"reason": "approval_revoked",
	}, bearer(w.adminA), hA)
	expect(t, revResp, http.StatusOK, "")
	if revResp.body["revoked_approvals"].(float64) != 1 || revResp.body["blocked_trials"].(float64) != 1 {
		t.Fatalf("expected revoked_approvals=1 blocked_trials=1, got %v", revResp.body)
	}

	// Trial is immediately blocked in DB and Gateway live resolver immediately reports EvalApprovalActive=false.
	bAfter, err := resolver.ResolveEphemeralLease(ctx, w.tenantA, inst1)
	if err != nil || bAfter == nil || bAfter.EvalApprovalActive {
		t.Fatalf("expected EvalApprovalActive=false after :revoke-eval, got (%+v, %v)", bAfter, err)
	}
	if err := db.WithTenant(ctx, w.tenantA, adminID, func(q *sqlc.Queries) error {
		tr, err := q.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: w.tenantA, ID: trial1})
		if err != nil {
			return err
		}
		if tr.Status != "blocked" || tr.BlockReason != domain.EvalBlockReasonApprovalRevoked {
			t.Fatalf("trial after revoke = (%q, %q), want (blocked, approval_revoked)", tr.Status, tr.BlockReason)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 5. Re-approve, start trial #2, then toggle OFF platform allow_tenant_subscription_plugin_approval:
	// same-transaction revocation must ALSO invalidate the active eval approval and block trial #2!
	appr2Resp := c.do(http.MethodPost, "/model-gateway/provider-plugins/"+pluginID+":approve-eval", map[string]any{
		"tos_ack": true,
	}, bearer(w.adminA), hA)
	expect(t, appr2Resp, http.StatusCreated, "")
	approval2ID := appr2Resp.body["id"].(string)
	inst2, trial2 := seedTrialAndLease(approval2ID)

	expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{
		"allow_tenant_subscription_plugin_approval": false,
	}, bearer(w.super)), http.StatusOK, "")

	b2, err := resolver.ResolveEphemeralLease(ctx, w.tenantA, inst2)
	if err != nil || b2 == nil || b2.EvalApprovalActive {
		t.Fatalf("expected EvalApprovalActive=false after platform delegation toggle-off, got (%+v, %v)", b2, err)
	}
	if err := db.WithTenant(ctx, w.tenantA, adminID, func(q *sqlc.Queries) error {
		tr, err := q.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: w.tenantA, ID: trial2})
		if err != nil {
			return err
		}
		if tr.Status != "blocked" || tr.BlockReason != domain.EvalBlockReasonApprovalRevoked {
			t.Fatalf("trial #2 after platform toggle-off = (%q, %q), want (blocked, approval_revoked)", tr.Status, tr.BlockReason)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
