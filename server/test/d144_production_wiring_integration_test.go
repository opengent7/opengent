//go:build integration

package test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/app/gatewayapp"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/catalog"
	"github.com/opengent7/opengent/server/internal/modelgateway/replay"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type stubGateBClient struct {
	onStep   func(ctx context.Context, cli, step string) error
	restarts atomic.Int32
}

func (c *stubGateBClient) RunVerify(ctx context.Context, _ sqlc.AgentInstance, req oginit.VerifyRequest) (*oginit.VerifyResult, error) {
	if len(req.Command) < 5 || req.Command[0] != service.GateBStepRunnerBinary {
		return &oginit.VerifyResult{RecipeID: req.RecipeID, ExitCode: 1}, nil
	}
	cli, step := req.Command[2], req.Command[4]
	if step == service.GateBStepRestartT3 {
		c.restarts.Add(1)
	}
	if c.onStep != nil {
		if err := c.onStep(ctx, cli, step); err != nil {
			return &oginit.VerifyResult{RecipeID: req.RecipeID, ExitCode: 1, FailedCount: 1}, nil
		}
	}
	return &oginit.VerifyResult{RecipeID: req.RecipeID, ExitCode: 0, PassedCount: 1}, nil
}

func (c *stubGateBClient) RuntimeStatus(context.Context, sqlc.AgentInstance) (runtimeagent.StatusResponse, error) {
	return runtimeagent.StatusResponse{
		RuntimeRunning: true,
		Restarts:       int(c.restarts.Load()),
	}, nil
}

type unverifiableSandboxDriver struct {
	deletes atomic.Int32
}

func (d *unverifiableSandboxDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{Ephemeral: true}
}

func (d *unverifiableSandboxDriver) Check(context.Context, sandbox.Target) provider.SandboxCheck {
	return provider.SandboxCheck{Reachable: true, Authorized: true}
}

func (d *unverifiableSandboxDriver) Ensure(context.Context, sandbox.Target, provider.EnsureRequest) error {
	return nil
}

func (d *unverifiableSandboxDriver) Stop(context.Context, sandbox.Target, provider.StopRequest) error {
	return nil
}

func (d *unverifiableSandboxDriver) Delete(context.Context, sandbox.Target, provider.DeleteRequest) error {
	d.deletes.Add(1)
	return nil
}

type verifiableSandboxDriver struct {
	unverifiableSandboxDriver
	absent atomic.Bool
}

func (d *verifiableSandboxDriver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	_ = d.unverifiableSandboxDriver.Delete(ctx, t, r)
	d.absent.Store(true)
	return nil
}

func (d *verifiableSandboxDriver) VerifyEphemeralAbsent(context.Context, sandbox.Target, provider.Instance, string) (bool, error) {
	return d.absent.Load(), nil
}

func TestProductionServerAndGatewayD144Wiring(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) { cfg.Lifecycle.IdleCheckInterval = time.Hour })
	ctx := context.Background()

	// 1. Assert BuildServer wires BOTH EphemeralLeaseSweeper and ScriptedGateBRunner.
	require.NotNil(t, lp.built.EphemeralSweeper)
	require.True(t, lp.built.Lifecycle.Controller.HasEphemeralLeaseSweeper())
	require.True(t, lp.built.RuntimeVerifications.HasGateBRunner())

	// 2. Assert RuntimeVerificationGate on a legacy/fake node without /v1/run-verify reports
	//    honest coverage.selfcheck=passed, coverage.gate_b=blocked (never fake pass) and purges the lease cleanly.
	_, _, _ = lp.setupFakeNode(t)
	owner := mustUserID(t, lp.c, lp.w.memberA)
	original, err := db.Queries().GetPlatformSettings(ctx)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Pool().Exec(ctx, `UPDATE platform_settings SET verification=$1 WHERE id='default'`, original.Verification)
	})
	settings := map[string]any{
		"branding":         map[string]any{},
		"default_locale":   "zh-CN",
		"default_timezone": "Asia/Shanghai",
		"verification":     map[string]any{"tenant_id": lp.w.tenantA, "project_id": lp.w.p1, "owner_id": owner},
	}
	expect(t, lp.c.do(http.MethodPut, "/settings", settings, bearer(lp.w.super)), http.StatusOK, "")
	rtResp := lp.c.do(http.MethodPost, "/runtimes", map[string]any{
		"version":    uniqueSlug("wired-rv"),
		"image":      fakeDigestImage(),
		"t3_version": "1.9.0",
	}, bearer(lp.w.super))
	expect(t, rtResp, http.StatusCreated, "")
	rtID := rtResp.str("id")
	expect(t, lp.c.do(http.MethodPost, "/runtimes/"+rtID+":verify", nil, bearer(lp.w.super)), http.StatusAccepted, "")
	require.NoError(t, lp.built.RuntimeVerifications.SweepVerifications(ctx, time.Now().UTC()))
	var ver sqlc.RuntimeVerification
	require.NoError(t, db.WithTx(ctx, func(q *sqlc.Queries) error {
		var qerr error
		ver, qerr = q.GetLatestRuntimeVerification(ctx, rtID)
		return qerr
	}))
	lp.waitState(t, ver.InstanceID.String, "running")
	require.NoError(t, lp.built.RuntimeVerifications.SweepVerifications(ctx, time.Now().UTC()))
	require.NoError(t, db.WithTx(ctx, func(q *sqlc.Queries) error {
		var qerr error
		ver, qerr = q.GetLatestRuntimeVerification(ctx, rtID)
		return qerr
	}))
	require.Equal(t, "passed", ver.Status)
	var rep service.RuntimeVerificationReport
	require.NoError(t, json.Unmarshal(ver.Report, &rep))
	require.NotNil(t, rep.Coverage)
	require.Equal(t, domain.GateCoveragePassed, rep.Coverage.SelfCheck)
	require.Equal(t, domain.GateCoverageBlocked, rep.Coverage.GateB)

	// Ephemeral lease must transition to purged with purge_verified_at after OpPurge completes.
	eventually(t, "rv ephemeral lease purged", func() bool {
		var lease sqlc.EphemeralInstanceLease
		qerr := db.WithTenant(ctx, ver.TenantID, "", func(q *sqlc.Queries) error {
			var e error
			lease, e = q.GetEphemeralLeaseByInstance(ctx, sqlc.GetEphemeralLeaseByInstanceParams{
				TenantID: ver.TenantID, InstanceID: ver.InstanceID.String,
			})
			return e
		})
		return qerr == nil && lease.State == domain.EphemeralLeasePurged && lease.PurgeVerifiedAt.Valid
	})

	// 3. End-to-end REAL gatewayapp.NewCredentialProxy + PGSessionStore + DefaultGateBFixtures
	//    + DBEphemeralLeaseResolver + ScriptedGateBRunner + RuntimeAgentGateBDriver + NewPGGateBBodyCounter
	//    across a simulated Gateway process restart!
	fullRTID := uniqueSlug("rtv")
	fullVerID := uniqueSlug("ver")
	fullInstID := uniqueSlug("ins")
	certSerial := "cert-gateb-" + uniqueSlug("ser")
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, installed_clis, cli_order)
			VALUES ($1, $2, $3, '1.9.0', 'testing', '{"claude":"2.0.0","codex":"1.0.0"}'::jsonb, ARRAY['claude','codex'])`,
			fullRTID, uniqueSlug("full"), fakeDigestImage()); err != nil {
			return err
		}
		if _, err := q.CreateEphemeralInstance(ctx, sqlc.CreateEphemeralInstanceParams{
			ID: fullInstID, TenantID: lp.w.tenantA, ProjectID: lp.w.p1, OwnerID: owner, Name: "verify-" + fullVerID,
			InstanceClass: "small-1c2g", CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: fullRTID, Image: fakeDigestImage(), SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_instances SET tunnel_cert_serial = $3 WHERE tenant_id = $1 AND id = $2`,
			lp.w.tenantA, fullInstID, certSerial); err != nil {
			return err
		}
		_, err := q.CreateEphemeralLease(ctx, sqlc.CreateEphemeralLeaseParams{
			ID: uniqueSlug("epl"), TenantID: lp.w.tenantA, InstanceID: fullInstID,
			OwnerKind: domain.EphemeralOwnerRuntimeVerification, OwnerRefID: fullVerID,
			ExpiresAt: pgtype.Timestamptz{Time: time.Now().UTC().Add(30 * time.Minute), Valid: true},
		})
		return err
	}))

	newProductionGatewayProxy := func() (modelgateway.Plugin, *service.DBEphemeralLeaseResolver) {
		gwCfg := &config.Gateway{
			Mode: config.ModeDevelopment,
			Secrets: config.Secrets{
				MasterKey: base64.StdEncoding.EncodeToString(bytesRepeat32()),
			},
			ModelGateway: config.ModelGateway{
				Enabled:              true,
				PluginDigestMismatch: catalog.MismatchFail,
			},
		}
		proxy, perr := gatewayapp.NewCredentialProxy(gwCfg, db, lp.built.CA, clock.Real{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		require.NoError(t, perr)
		require.NotNil(t, proxy.ModelGateway)
		rp := proxy.ModelGateway.Plugins[replay.PluginKey]
		require.NotNil(t, rp, "gatewayapp.NewCredentialProxy must register replay plugin")
		if rPlug, ok := rp.(*replay.Plugin); ok {
			_, isPG := rPlug.Sessions().(*replay.PGSessionStore)
			require.True(t, isPG, "gateway replay plugin must use PostgreSQL session store")
		}
		resolver, ok := proxy.ModelGateway.EphemeralLeases.(*service.DBEphemeralLeaseResolver)
		require.True(t, ok, "gateway ModelGateway must wire *service.DBEphemeralLeaseResolver")
		return rp, resolver
	}

	gwReplay, leaseResolver := newProductionGatewayProxy()
	// Before Gate B pins a session, DBEphemeralLeaseResolver returns empty FixtureDigest -> fail-closed 502.
	preBinding, err := leaseResolver.ResolveEphemeralLease(ctx, lp.w.tenantA, fullInstID)
	require.NoError(t, err)
	require.NotNil(t, preBinding)
	require.Equal(t, domain.EphemeralOwnerRuntimeVerification, preBinding.OwnerKind)
	require.Empty(t, preBinding.FixtureDigest)

	preW := httptest.NewRecorder()
	preCtx := replay.WithSessionContext(ctx, replay.SessionContext{
		Key:           replay.SessionKey{TenantID: lp.w.tenantA, VerificationRunID: fullVerID, InstanceCertID: certSerial},
		FixtureDigest: preBinding.FixtureDigest,
	})
	_, preErr := gwReplay.Call(preCtx, modelgateway.CallRequest{
		Protocol: wire.Chat, Method: http.MethodPost, Path: "v1/chat/completions",
		Body: replay.GateBStepRequestBody("claude"),
	}, preW)
	require.Error(t, preErr)
	require.Equal(t, http.StatusBadGateway, preW.Code)

	// Drive full Gate B using RuntimeAgentGateBDriver, restarting the production Gateway proxy
	// mid-run between CLI 1 and CLI 2 to prove PGSessionStore counter durability across restarts.
	streamCalls := 0
	client := &stubGateBClient{
		onStep: func(sctx context.Context, cli, step string) error {
			if step != service.GateBStepStreamOutput {
				return nil
			}
			streamCalls++
			if streamCalls == 2 {
				gwReplay, leaseResolver = newProductionGatewayProxy()
			}
			binding, rerr := leaseResolver.ResolveEphemeralLease(sctx, lp.w.tenantA, fullInstID)
			require.NoError(t, rerr)
			require.NotNil(t, binding)
			require.NotEmpty(t, binding.FixtureDigest)
			rctx := replay.WithSessionContext(sctx, replay.SessionContext{
				Key: replay.SessionKey{
					TenantID:          lp.w.tenantA,
					VerificationRunID: binding.OwnerRefID,
					InstanceCertID:    certSerial,
				},
				FixtureDigest: binding.FixtureDigest,
			})
			w := httptest.NewRecorder()
			res, cerr := gwReplay.Call(rctx, modelgateway.CallRequest{
				Protocol: wire.Chat,
				Method:   http.MethodPost,
				Path:     "v1/chat/completions",
				Body:     replay.GateBStepRequestBody(cli),
			}, w)
			require.NoError(t, cerr)
			require.Equal(t, http.StatusOK, res.StatusCode)
			return nil
		},
	}

	var rvRow sqlc.RuntimeVersion
	var instRow sqlc.AgentInstance
	require.NoError(t, db.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var qerr error
		if rvRow, qerr = q.GetRuntimeVersion(ctx, fullRTID); qerr != nil {
			return qerr
		}
		instRow, qerr = q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: lp.w.tenantA, ID: fullInstID})
		return qerr
	}))

	runner := &service.ScriptedGateBRunner{
		Driver:         service.NewRuntimeAgentGateBDriver(client),
		Sessions:       replay.NewPGSessionStore(db),
		FixtureForCLIs: replay.DefaultGateBFixtureForCLIs,
		Environment:    "integration",
		CountBodies:    service.NewPGGateBBodyCounter(db),
	}
	ev, cov, err := runner.RunGateB(ctx, sqlc.RuntimeVerification{
		ID: fullVerID, RuntimeVersionID: fullRTID, TenantID: lp.w.tenantA,
	}, rvRow, instRow)
	require.NoError(t, err)
	require.Equal(t, domain.GateCoveragePassed, cov)
	require.Equal(t, 2, ev.ExpectedSteps)
	require.Equal(t, 2, ev.ConsumedSteps)
	require.Equal(t, 0, ev.UnmatchedHits)
	require.Equal(t, 0, ev.FallbackAttempts)
	require.Equal(t, 2, ev.T3RestartsObserved)
	require.Equal(t, int64(0), ev.BodyPayloadRows)
	require.Equal(t, int64(0), ev.EvalPayloadRows)
}

func TestEphemeralLeaseSweeperProductionWiring(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) { cfg.Lifecycle.IdleCheckInterval = time.Hour })
	ctx := context.Background()
	node, targetID, nodeID := lp.setupFakeNode(t)
	owner := mustUserID(t, lp.c, lp.w.memberA)
	rtID := useDefaultRuntime(t, lp.c, lp.w.super, fakeDigestImage())

	seedSandboxTarget := func(driverName string) string {
		r := lp.c.do(http.MethodPost, "/targets", map[string]any{
			"name": "sbx-" + uniqueSlug("t"),
			"type": "sandbox",
			"sandbox": map[string]any{
				"driver":          driverName,
				"hosting":         "self-hosted",
				"endpoint":        "https://sandbox.example.invalid",
				"max_concurrency": 2,
			},
		}, bearer(lp.w.adminA), tenantHeader(lp.w.slugA))
		expect(t, r, http.StatusCreated, "")
		tgtID := r.str("id")
		expect(t, lp.c.do(http.MethodPut, "/targets/"+tgtID+"/sandbox-credential", map[string]any{
			"api_key": "test-sandbox-key-123456",
		}, bearer(lp.w.adminA), tenantHeader(lp.w.slugA)), http.StatusOK, "")
		return tgtID
	}

	seedExpiredLease := func(name string, tgtID, nID, actualState string) string {
		instID := uniqueSlug("ins")
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.CreateEphemeralInstance(ctx, sqlc.CreateEphemeralInstanceParams{
				ID: instID, TenantID: lp.w.tenantA, ProjectID: lp.w.p1, OwnerID: owner, Name: name,
				InstanceClass: "small-1c2g", CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30,
				RuntimeVersionID: rtID, Image: fakeDigestImage(), SandboxLevel: "standard",
				TargetID: pgtype.Text{String: tgtID, Valid: tgtID != ""},
			}); err != nil {
				return err
			}
			if nID != "" || actualState != "" {
				if _, err := tx.Exec(ctx, `UPDATE agent_instances SET node_id = $3, state = 'running', actual_state = $4 WHERE tenant_id = $1 AND id = $2`,
					lp.w.tenantA, instID, pgtype.Text{String: nID, Valid: nID != ""}, actualState); err != nil {
					return err
				}
			}
			_, err := q.CreateEphemeralLease(ctx, sqlc.CreateEphemeralLeaseParams{
				ID: uniqueSlug("epl"), TenantID: lp.w.tenantA, InstanceID: instID,
				OwnerKind: domain.EphemeralOwnerRuntimeVerification, OwnerRefID: uniqueSlug("ver"),
				ExpiresAt: pgtype.Timestamptz{Time: time.Now().UTC().Add(-time.Minute), Valid: true},
			})
			return err
		}))
		return instID
	}

	loadLease := func(instID string) (sqlc.EphemeralInstanceLease, sqlc.AgentInstance) {
		var l sqlc.EphemeralInstanceLease
		var i sqlc.AgentInstance
		require.NoError(t, db.WithTenant(ctx, lp.w.tenantA, "", func(q *sqlc.Queries) error {
			var err error
			if l, err = q.GetEphemeralLeaseByInstance(ctx, sqlc.GetEphemeralLeaseByInstanceParams{
				TenantID: lp.w.tenantA, InstanceID: instID,
			}); err != nil {
				return err
			}
			i, err = q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: lp.w.tenantA, ID: instID})
			return err
		}))
		return l, i
	}

	// Case A: Unplaced expired ephemeral instance purges immediately with positive absence.
	unplacedID := seedExpiredLease("eph-unplaced-"+uniqueSlug("u"), "", "", "")
	require.NoError(t, lp.built.EphemeralSweeper.Sweep(ctx, time.Now().UTC()))
	lA, iA := loadLease(unplacedID)
	require.Equal(t, domain.EphemeralLeasePurged, lA.State)
	require.True(t, lA.PurgeVerifiedAt.Valid)
	require.Equal(t, string(domain.StatePurged), iA.State)
	require.Equal(t, 1, auditCount(t, "purgeEphemeralInstance", unplacedID, "success"))

	// Case B: Node-placed expired ephemeral instance requires positive node absence confirmation (actual_state='missing').
	placedID := seedExpiredLease("eph-node-"+uniqueSlug("n"), targetID, nodeID, "running")
	_ = lp.built.EphemeralSweeper.Sweep(ctx, time.Now().UTC())
	lB1, _ := loadLease(placedID)
	require.Equal(t, domain.EphemeralLeaseDeleting, lB1.State)
	require.False(t, lB1.PurgeVerifiedAt.Valid)
	_ = node
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET actual_state = 'missing' WHERE tenant_id = $1 AND id = $2`,
			lp.w.tenantA, placedID)
		return err
	}))
	require.NoError(t, lp.built.EphemeralSweeper.Sweep(ctx, time.Now().UTC()))
	lB2, iB2 := loadLease(placedID)
	require.Equal(t, domain.EphemeralLeasePurged, lB2.State)
	require.True(t, lB2.PurgeVerifiedAt.Valid)
	require.Equal(t, string(domain.StatePurged), iB2.State)

	// Case C: Sandbox driver without EphemeralAbsenceVerifier fails closed -> cleanup_required (never fake purge).
	plainDrv := &unverifiableSandboxDriver{}
	origE2B := lp.built.Lifecycle.Sandboxes.Drivers["e2b"]
	origOpenSandbox := lp.built.Lifecycle.Sandboxes.Drivers["opensandbox"]
	t.Cleanup(func() {
		lp.built.Lifecycle.Sandboxes.Drivers["e2b"] = origE2B
		lp.built.Lifecycle.Sandboxes.Drivers["opensandbox"] = origOpenSandbox
	})
	lp.built.Lifecycle.Sandboxes.Drivers["e2b"] = plainDrv
	plainTargetID := seedSandboxTarget("e2b")
	plainInstID := seedExpiredLease("eph-sbx-plain-"+uniqueSlug("s"), plainTargetID, "", "")
	for range 5 {
		_ = lp.built.EphemeralSweeper.Sweep(ctx, time.Now().UTC())
	}
	lC, iC := loadLease(plainInstID)
	require.Equal(t, domain.EphemeralLeaseCleanupRequired, lC.State)
	require.False(t, lC.PurgeVerifiedAt.Valid)
	require.NotEqual(t, string(domain.StatePurged), iC.State)
	require.Equal(t, int32(5), plainDrv.deletes.Load())
	require.Equal(t, 1, auditCount(t, "ephemeralCleanupRequired", plainInstID, "success"))

	// Case D: Sandbox driver with EphemeralAbsenceVerifier (like OpenSandbox) deletes synchronously
	// and positively confirms absence in a single sweep pass -> purged!
	verDrv := &verifiableSandboxDriver{}
	lp.built.Lifecycle.Sandboxes.Drivers["opensandbox"] = verDrv
	verTargetID := seedSandboxTarget("opensandbox")
	verInstID := seedExpiredLease("eph-sbx-ok-"+uniqueSlug("v"), verTargetID, "", "")
	require.NoError(t, lp.built.EphemeralSweeper.Sweep(ctx, time.Now().UTC()))
	lD, iD := loadLease(verInstID)
	require.Equal(t, domain.EphemeralLeasePurged, lD.State)
	require.True(t, lD.PurgeVerifiedAt.Valid)
	require.Equal(t, string(domain.StatePurged), iD.State)
	require.Equal(t, int32(1), verDrv.deletes.Load())
	require.Equal(t, 1, auditCount(t, "purgeEphemeralInstance", verInstID, "success"))
}

func bytesRepeat32() []byte {
	b := make([]byte, 32)
	for i := range b {
		b[i] = byte(i + 1)
	}
	return b
}
