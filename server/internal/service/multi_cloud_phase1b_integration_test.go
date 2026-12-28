//go:build integration

package service

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/computesdk"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/cubesandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2b"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/nativesandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/opensandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/space"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func TestPhase1BSevenEntryProductionAndQuarantineGatePG(t *testing.T) {
	ctx := t.Context()
	dbURL := sharedPGPool.FreshMigratedDB(t)
	st, err := store.Open(ctx, dbURL, 8, "opengent_app")
	require.NoError(t, err)
	t.Cleanup(st.Close)

	var probeHits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/health" {
			probeHits.Add(1)
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"ok","state":"running"}`))
	}))
	t.Cleanup(srv.Close)

	builtIns := map[string]sandbox.Driver{
		domain.SandboxDriverOpenSandbox: &opensandbox.Driver{},
		domain.SandboxDriverE2B:         &e2b.Driver{},
		domain.SandboxDriverCubeSandbox: &cubesandbox.Driver{},
		domain.SandboxDriverSpace:       &space.Driver{},
		domain.SandboxDriverDaytona:     &daytona.Driver{},
		domain.SandboxDriverVercel:      &vercel.Driver{},
	}
	var regs []sandbox.Registration
	for _, desc := range domain.AllSandboxDriverDescriptors() {
		regs = append(regs, sandbox.Registration{Descriptor: desc, Driver: builtIns[desc.Driver]})
	}
	regs = append(regs, computesdk.Registration(srv.Client(), false, nil))
	regs = append(regs, nativesandbox.Registrations(srv.Client(), srv.Client())...)
	registry, err := sandbox.NewRegistry(regs)
	require.NoError(t, err)
	require.Len(t, registry.Keys(), 18)

	rec := audit.NewRecorder(clock.Real{})
	box, err := secret.New(make([]byte, 32))
	require.NoError(t, err)
	targetSvc := NewTargetService(st, rec, clock.Real{}, InstallInfo{Development: true, PublicURL: "https://opengent.example.com"}, nil)
	targetSvc.SetK8sCredentials(box)
	targetSvc.SetBlockLoopback(false)
	require.NoError(t, targetSvc.SetSandboxRegistry(registry))
	mcSvc := NewMultiCloudService(st, rec)

	tenantID := ids.New(ids.Tenant)
	projectID := ids.New(ids.Project)
	userID := ids.New(ids.User)
	rtID := ids.New(ids.RuntimeVersion)
	srcTgtID := ids.New(ids.Target)
	instID := ids.New(ids.Instance)

	require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{ID: userID, Email: "p1b-svc@example.com", Name: "P1B Svc"}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE plans SET allow_saas_sandbox = true WHERE id = 'pln_default'`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone)
			VALUES ($1, 'p1b-svc', 'p1b-svc', 'pln_default', 'en-US', 'UTC')`, tenantID); err != nil {
			return err
		}
		if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: tenantID, UserID: userID, Role: "tenant_admin"}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version)
			VALUES ($1, '0.1.0-p1bsvc', 'example.com/rt@sha256:' || repeat('d', 64), '0.1.0')`, rtID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE platform_settings SET multi_cloud_v1_rollout = 'enabled', quarantined_drivers = '[]'::jsonb`)
		return err
	}))
	require.NoError(t, st.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, 'p1b-p', 'P1B')`, projectID, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1, $2, 'src-e2b', 'sandbox')`, srcTgtID, tenantID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO agent_instances
			(id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image)
			VALUES ($1, $2, $3, $4, 'inst-p1b-svc', 'running', 'running', $5, 'small', 2000, 4000000000, 10000000000, $6, 'example.com/rt:p1bsvc')`,
			instID, tenantID, projectID, userID, srcTgtID, rtID)
		return err
	}))

	actorCtx := tenant.With(auth.WithIdentity(ctx, auth.Identity{UserID: userID}), tenant.Scope{
		TenantID: tenantID,
		Role:     "tenant_admin",
	})
	apiKey := "sk-test-phase1b"
	modalCfg := domain.SandboxTarget{
		Driver:         domain.SandboxDriverModal,
		Hosting:        domain.SandboxSaaS,
		Endpoint:       srv.URL,
		EgressPolicy:   "sandbox",
		Region:         "us-east",
		DataProcessor:  "Modal",
		Acknowledged:   true,
		MaxConcurrency: 4,
	}
	csdkBeamCfg := domain.SandboxTarget{
		Driver:         domain.SandboxDriverComputeSDK,
		Hosting:        domain.SandboxSaaS,
		Endpoint:       srv.URL,
		EgressPolicy:   "sandbox",
		Region:         "us-east",
		DataProcessor:  "ComputeSDK",
		Acknowledged:   true,
		MaxConcurrency: 4,
		ExtraOptions:   map[string]string{computesdk.OptionSubProvider: "beam"},
	}

	targetSvc.SetProductionMode(true)
	mcSvc.SetProductionMode(true)
	_, err = targetSvc.CheckSandboxDriver(actorCtx, modalCfg, apiKey)
	require.ErrorContains(t, err, "DRIVER_STAGE_NOT_PRODUCTION_READY")
	_, err = targetSvc.Create(actorCtx, CreateTargetInput{
		Name: "modal-prod-blocked", Type: "sandbox", Sandbox: &modalCfg, SandboxCredential: &apiKey,
	})
	require.ErrorContains(t, err, "DRIVER_STAGE_NOT_PRODUCTION_READY")

	targetSvc.SetProductionMode(false)
	mcSvc.SetProductionMode(false)
	troubledCfg := csdkBeamCfg
	troubledCfg.ExtraOptions = map[string]string{computesdk.OptionSubProvider: "blaxel"}
	_, err = targetSvc.Create(actorCtx, CreateTargetInput{
		Name: "csdk-troubled-blocked", Type: "sandbox", Sandbox: &troubledCfg, SandboxCredential: &apiKey,
	})
	require.ErrorContains(t, err, "COMPUTESDK_SUBPROVIDER_TROUBLED")

	modalTarget, err := targetSvc.Create(actorCtx, CreateTargetInput{
		Name: "modal-dev", Type: "sandbox", Sandbox: &modalCfg, SandboxCredential: &apiKey,
	})
	require.NoError(t, err)
	csdkTarget, err := targetSvc.Create(actorCtx, CreateTargetInput{
		Name: "csdk-beam-dev", Type: "sandbox", Sandbox: &csdkBeamCfg, SandboxCredential: &apiKey,
	})
	require.NoError(t, err)

	mcSvc.SetProductionMode(true)
	_, err = mcSvc.MigrateInstanceTargetFromAPI(actorCtx, instID, MigrateInstanceTargetAPIInput{
		DestinationTargetID: modalTarget.ID,
	})
	require.ErrorContains(t, err, "DRIVER_STAGE_NOT_PRODUCTION_READY")
	_, err = mcSvc.MigrateInstanceTargetFromAPI(actorCtx, instID, MigrateInstanceTargetAPIInput{
		DestinationTargetID: csdkTarget.ID,
	})
	require.ErrorContains(t, err, "DRIVER_STAGE_NOT_PRODUCTION_READY")

	qBytes, err := json.Marshal([]string{"modal", "beam"})
	require.NoError(t, err)
	require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE platform_settings SET quarantined_drivers = $1`, qBytes)
		return err
	}))

	mcSvc.SetProductionMode(false)
	beforeProbes := probeHits.Load()
	_, err = targetSvc.CheckSandboxDriver(actorCtx, modalCfg, apiKey)
	require.ErrorContains(t, err, "DRIVER_QUARANTINED")
	_, err = targetSvc.CheckSandboxDriver(actorCtx, csdkBeamCfg, apiKey)
	require.ErrorContains(t, err, "DRIVER_QUARANTINED")

	newConc := int32(8)
	modalDriver := domain.SandboxDriverModal
	csdkDriver := domain.SandboxDriverComputeSDK
	modalRev := modalTarget.Sandbox.ConfigurationRevision
	csdkRev := csdkTarget.Sandbox.ConfigurationRevision
	_, err = targetSvc.Update(actorCtx, modalTarget.ID, TargetUpdate{
		ExpectedDriver:          &modalDriver,
		IfConfigurationRevision: &modalRev,
		Sandbox:                 &SandboxTargetUpdate{MaxConcurrency: &newConc},
	})
	require.ErrorContains(t, err, "DRIVER_QUARANTINED")
	_, err = targetSvc.Update(actorCtx, csdkTarget.ID, TargetUpdate{
		ExpectedDriver:          &csdkDriver,
		IfConfigurationRevision: &csdkRev,
		Sandbox:                 &SandboxTargetUpdate{MaxConcurrency: &newConc},
	})
	require.ErrorContains(t, err, "DRIVER_QUARANTINED")

	_, err = targetSvc.SetSandboxCredentialWithRevision(actorCtx, modalTarget.ID, "sk-rotated", &modalDriver, &modalRev)
	require.ErrorContains(t, err, "DRIVER_QUARANTINED")
	_, err = targetSvc.VerifySandboxCredential(actorCtx, modalTarget.ID)
	require.ErrorContains(t, err, "DRIVER_QUARANTINED")
	require.Equal(t, beforeProbes, probeHits.Load())

	_, err = mcSvc.MigrateInstanceTargetFromAPI(actorCtx, instID, MigrateInstanceTargetAPIInput{
		DestinationTargetID: modalTarget.ID,
	})
	require.ErrorContains(t, err, "DRIVER_QUARANTINED")
	_, err = mcSvc.MigrateInstanceTargetFromAPI(actorCtx, instID, MigrateInstanceTargetAPIInput{
		DestinationTargetID: csdkTarget.ID,
	})
	require.ErrorContains(t, err, "DRIVER_QUARANTINED")

	_, err = mcSvc.StartTargetMigration(ctx, StartTargetMigrationInput{
		TenantID: tenantID, ActorUserID: userID, InstanceID: instID, DestinationTargetID: modalTarget.ID,
		SourceTrack: domain.RuntimeTrack1, DestinationTrack: domain.RuntimeTrack2A,
	})
	require.ErrorContains(t, err, "DRIVER_QUARANTINED")
}
