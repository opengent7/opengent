//go:build integration

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/modelgateway/replay"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type r26bPGSessionStore struct {
	db *store.Store
}

func (s *r26bPGSessionStore) EnsureSession(ctx context.Context, _ replay.SessionKey, _ string, expectedSteps int) (replay.SessionState, error) {
	if err := s.db.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		_, err := q.GetPlatformSettings(ctx)
		return err
	}); err != nil {
		return replay.SessionState{}, err
	}
	return replay.SessionState{ExpectedSteps: expectedSteps}, nil
}

func (s *r26bPGSessionStore) RecordT3Restart(ctx context.Context, _ replay.SessionKey) (replay.SessionState, error) {
	if err := s.db.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		_, err := q.GetPlatformSettings(ctx)
		return err
	}); err != nil {
		return replay.SessionState{}, err
	}
	return replay.SessionState{T3RestartsObserved: 1}, nil
}

func (s *r26bPGSessionStore) GetSession(ctx context.Context, _ replay.SessionKey) (replay.SessionState, error) {
	if err := s.db.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		_, err := q.GetPlatformSettings(ctx)
		return err
	}); err != nil {
		return replay.SessionState{}, err
	}
	return replay.SessionState{
		ExpectedSteps:      1,
		ConsumedSteps:      1,
		T3RestartsObserved: 1,
	}, nil
}

func (s *r26bPGSessionStore) MatchAndAdvance(context.Context, replay.SessionKey, replay.Fixture, string, string, string) (replay.MatchOutcome, error) {
	return replay.MatchOutcome{}, nil
}

func (s *r26bPGSessionStore) RecordFallbackAttempt(context.Context, replay.SessionKey) (replay.SessionState, error) {
	return replay.SessionState{}, nil
}

type r26bNoopGateBDriver struct{}

func (r26bNoopGateBDriver) ExecuteStep(_ context.Context, _ sqlc.AgentInstance, _, _ string) error {
	return nil
}

func TestRuntimeVerificationMaxConns2NoDeadlockAndCASLivePG18(t *testing.T) {
	baseDB, dbURL := openIntegrationDB(t)
	smallDB, err := store.Open(t.Context(), dbURL, 2, "opengent_app")
	require.NoError(t, err)
	t.Cleanup(smallDB.Close)

	tenantID, projectID, ownerID := seedVerificationFixture(t, baseDB)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	now := time.Now().UTC().Truncate(time.Second)

	rtIDs := make([]string, 4)
	targetID := ids.New(ids.Target)

	verIDs := make([]string, 4)
	instIDs := make([]string, 4)
	reportRaw, err := json.Marshal(RuntimeVerificationReport{Checks: []runtimeagent.Check{}})
	require.NoError(t, err)

	require.NoError(t, smallDB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1, $2, 'verif-tgt', 'docker')`,
			targetID, tenantID); err != nil {
			return err
		}
		for i := range 4 {
			rtIDs[i] = ids.New(ids.RuntimeVersion)
			imgRef := fmt.Sprintf("registry.example.com/opengent/runtime@sha256:%064x", i+1)
			if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, runtime_agent_version, status, metadata_revision)
				VALUES ($1, $2, $3, '2.0.0', '2.0.0', 'testing', 1)`,
				rtIDs[i], fmt.Sprintf("v2.0.%d-r26b", i), imgRef); err != nil {
				return err
			}
			verIDs[i] = ids.New(ids.RuntimeVerification)
			instIDs[i] = ids.New(ids.Instance)
			if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
				(id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, target_id)
				VALUES ($1, $2, $3, $4, $5, 'running', 'running', 'standard', 1000, 1073741824, 10737418240, $6, $7, $8)`,
				instIDs[i], tenantID, projectID, ownerID, fmt.Sprintf("verif-inst-%d", i), rtIDs[i], imgRef, targetID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO runtime_verifications (id, runtime_version_id, status, instance_id, tenant_id, report, created_by, metadata_revision)
				VALUES ($1, $2, 'running', $3, $4, $5, $6, 1)`,
				verIDs[i], rtIDs[i], instIDs[i], tenantID, reportRaw, ownerID); err != nil {
				return err
			}
		}
		return nil
	}))

	rec := audit.NewRecorder(clock.Real{})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	queue, err := lifecycle.NewInsertOnlyQueue(smallDB.Pool(), logger)
	require.NoError(t, err)
	instSvc := NewInstanceService(smallDB, rec, clock.Real{}, queue, ConnectOptions{})

	var probeInFlight atomic.Int64
	var maxProbeInFlight atomic.Int64
	svc := NewRuntimeVerificationService(smallDB, rec, instSvc, r26bFuncChecker{
		fn: func(_ context.Context, _ sqlc.AgentInstance) ([]runtimeagent.Check, error) {
			cur := probeInFlight.Add(1)
			for {
				m := maxProbeInFlight.Load()
				if cur <= m || maxProbeInFlight.CompareAndSwap(m, cur) {
					break
				}
			}
			defer probeInFlight.Add(-1)
			time.Sleep(60 * time.Millisecond)
			return r26bPassingChecks(), nil
		},
	})
	svc.SetGateBRunner(&ScriptedGateBRunner{
		Driver:   r26bNoopGateBDriver{},
		Sessions: &r26bPGSessionStore{db: smallDB},
		Fixture: replay.Fixture{
			FixtureID:          "r26b-fix",
			RequiredT3Restarts: 1,
			Steps:              []replay.Step{{Seq: 0, Method: "POST", Path: "/v1/responses"}},
		},
		Environment: "integration",
		CountBodies: NewPGGateBBodyCounter(smallDB),
	})

	require.NoError(t, svc.SweepVerifications(ctx, now))
	assert.GreaterOrEqual(t, maxProbeInFlight.Load(), int64(2), "verifications must probe concurrently even on max_conns=2")

	require.NoError(t, smallDB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for _, vid := range verIDs {
			var status string
			require.NoError(t, tx.QueryRow(ctx, `SELECT status FROM runtime_verifications WHERE id = $1`, vid).Scan(&status))
			assert.Equal(t, "passed", status, "verification %s", vid)
		}
		return nil
	}))

	casRtID := ids.New(ids.RuntimeVersion)
	const casImgRef = "registry.example.com/opengent/runtime@sha256:9999999999999999999999999999999999999999999999999999999999999999"
	casVerID := ids.New(ids.RuntimeVerification)
	casInstID := ids.New(ids.Instance)
	require.NoError(t, smallDB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, runtime_agent_version, status, metadata_revision)
			VALUES ($1, 'v2.9.0-cas', $2, '2.0.0', '2.0.0', 'testing', 1)`, casRtID, casImgRef); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
			(id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, target_id)
			VALUES ($1, $2, $3, $4, 'verif-cas', 'running', 'running', 'standard', 1000, 1073741824, 10737418240, $5, $6, $7)`,
			casInstID, tenantID, projectID, ownerID, casRtID, casImgRef, targetID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO runtime_verifications (id, runtime_version_id, status, instance_id, tenant_id, report, created_by, metadata_revision)
			VALUES ($1, $2, 'running', $3, $4, $5, $6, 1)`,
			casVerID, casRtID, casInstID, tenantID, reportRaw, ownerID)
		return err
	}))

	casSvc := NewRuntimeVerificationService(smallDB, rec, instSvc, r26bFuncChecker{
		fn: func(pctx context.Context, _ sqlc.AgentInstance) ([]runtimeagent.Check, error) {
			assert.Zero(t, smallDB.Pool().Stat().AcquiredConns(), "must hold zero DB pool conns during Phase 2 probe")
			err := smallDB.WithScopeTx(pctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				_, err := tx.Exec(pctx, `UPDATE runtime_versions SET metadata_revision = metadata_revision + 1 WHERE id = $1`, casRtID)
				return err
			})
			require.NoError(t, err)
			return r26bPassingChecks(), nil
		},
	})
	require.NoError(t, casSvc.advance(ctx, casVerID, now))
	var casStatus string
	require.NoError(t, smallDB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT status FROM runtime_verifications WHERE id = $1`, casVerID).Scan(&casStatus)
	}))
	assert.Equal(t, "running", casStatus, "Phase 3 CAS must exit cleanly without writing stale passed status when metadata_revision bumped")

	require.NoError(t, casSvc.advance(ctx, casVerID, now))
	var casAfterErr string
	require.NoError(t, smallDB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT status, error FROM runtime_verifications WHERE id = $1`, casVerID).Scan(&casStatus, &casAfterErr)
	}))
	assert.Equal(t, "failed", casStatus)
	assert.Equal(t, "runtime metadata changed during verification", casAfterErr)
}

func TestQueueRuntimeRebuildsBatchParityLivePG18(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	tenantID, projectID, _ := seedVerificationFixture(t, db)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	rtID := ids.New(ids.RuntimeVersion)
	const imgRef = "registry.example.com/opengent/runtime@sha256:2222222222222222222222222222222222222222222222222222222222222222"
	const builtRef = "registry.example.com/opengent/custom@sha256:3333333333333333333333333333333333333333333333333333333333333333"

	imgFresh := ids.New(ids.CustomImage)
	imgPartialUsable := ids.New(ids.CustomImage)
	imgFailedOnly := ids.New(ids.CustomImage)
	imgInProgress := ids.New(ids.CustomImage)
	imgNoAuto := ids.New(ids.CustomImage)
	imgUnpublished := ids.New(ids.CustomImage)
	imgDeprecated := ids.New(ids.CustomImage)
	imgProjScoped := ids.New(ids.CustomImage)

	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE platform_settings SET image_build = '{"platforms":["linux/amd64","linux/arm64"]}'::jsonb WHERE id = 'default'`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status) VALUES ($1, 'v3.0.0', $2, '3.0.0', 'published')`,
			rtID, imgRef); err != nil {
			return err
		}
		seedImg := func(id, key string, proj pgtype.Text, auto, publish, deprecated bool) error {
			status := domain.CustomImageActive
			if deprecated {
				status = "deprecated"
			}
			if _, err := tx.Exec(ctx, `INSERT INTO custom_images (id, tenant_id, project_id, key, name, status, auto_rebuild)
				VALUES ($1, $2, $3, $4, $4, $5, $6)`, id, tenantID, proj, key, status, auto); err != nil {
				return err
			}
			if _, err := q.CreateCustomImageRevision(ctx, sqlc.CreateCustomImageRevisionParams{
				TenantID: tenantID, CustomImageID: id, Revision: 1, Spec: []byte(`{}`), SpecHash: strings.Repeat("d", 64), ApprovalStatus: domain.ApprovalNotRequired,
			}); err != nil {
				return err
			}
			if publish {
				_, err := tx.Exec(ctx, `UPDATE custom_images SET published_revision = 1 WHERE id = $1`, id)
				return err
			}
			return nil
		}
		for _, spec := range []struct {
			id, key           string
			proj              pgtype.Text
			auto, pub, deprec bool
		}{
			{imgFresh, "fresh", pgtype.Text{}, true, true, false},
			{imgPartialUsable, "partial", pgtype.Text{}, true, true, false},
			{imgFailedOnly, "failed", pgtype.Text{}, true, true, false},
			{imgInProgress, "inprog", pgtype.Text{}, true, true, false},
			{imgNoAuto, "noauto", pgtype.Text{}, false, true, false},
			{imgUnpublished, "unpub", pgtype.Text{}, true, false, false},
			{imgDeprecated, "deprec", pgtype.Text{}, true, true, true},
			{imgProjScoped, "proj", text(projectID), true, true, false},
		} {
			if err := seedImg(spec.id, spec.key, spec.proj, spec.auto, spec.pub, spec.deprec); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO custom_image_builds
			(id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, status, image_ref, verification_status, verification_exempt, finished_at)
			VALUES ($1, $2, $3, 1, $4, $5, 'linux/amd64', 'manual', 'succeeded', $6, 'skipped', true, now())`,
			ids.New(ids.CustomImageBuild), tenantID, imgPartialUsable, rtID, imgRef, builtRef); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO custom_image_builds
			(id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, status)
			VALUES ($1, $2, $3, 1, $4, $5, 'linux/amd64', 'manual', 'failed')`,
			ids.New(ids.CustomImageBuild), tenantID, imgFailedOnly, rtID, imgRef); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO custom_image_builds
			(id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, status)
			VALUES ($1, $2, $3, 1, $4, $5, 'linux/amd64', 'manual', 'building')`,
			ids.New(ids.CustomImageBuild), tenantID, imgInProgress, rtID, imgRef); err != nil {
			return err
		}
		return nil
	}))

	rec := audit.NewRecorder(clock.Real{})
	var enqueueCount atomic.Int64
	svc := &RuntimeRolloutService{
		store:        db,
		audit:        rec,
		logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		buildEnabled: true,
		enqueueBuild: func(context.Context) error { enqueueCount.Add(1); return nil },
	}
	rv := sqlc.RuntimeVersion{ID: rtID, Status: domain.RuntimePublished, ImageRef: imgRef}

	queued, err := svc.QueueRuntimeRebuilds(ctx, rv)
	require.NoError(t, err)
	assert.Equal(t, 10, queued)
	assert.Equal(t, int64(1), enqueueCount.Load())

	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT custom_image_id, platform, project_id FROM custom_image_builds
			WHERE runtime_version_id = $1 AND trigger = 'runtime_published' ORDER BY custom_image_id, platform`, rtID)
		require.NoError(t, err)
		defer rows.Close()
		got := map[string][]string{}
		projByImg := map[string]pgtype.Text{}
		for rows.Next() {
			var imgID, plat string
			var pid pgtype.Text
			require.NoError(t, rows.Scan(&imgID, &plat, &pid))
			got[imgID] = append(got[imgID], plat)
			projByImg[imgID] = pid
		}
		require.NoError(t, rows.Err())
		assert.Equal(t, []string{"linux/amd64", "linux/arm64"}, got[imgFresh])
		assert.Equal(t, []string{"linux/arm64"}, got[imgPartialUsable])
		assert.Equal(t, []string{"linux/amd64", "linux/arm64"}, got[imgFailedOnly])
		assert.Equal(t, []string{"linux/arm64"}, got[imgInProgress])
		assert.Empty(t, got[imgNoAuto])
		assert.Empty(t, got[imgUnpublished])
		assert.Equal(t, []string{"linux/amd64", "linux/arm64"}, got[imgDeprecated])
		assert.Equal(t, []string{"linux/amd64", "linux/arm64"}, got[imgProjScoped])
		assert.False(t, projByImg[imgFresh].Valid)
		assert.True(t, projByImg[imgProjScoped].Valid)
		assert.Equal(t, projectID, projByImg[imgProjScoped].String)

		var auditCount int
		require.NoError(t, tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE action = 'rebuildCustomImage' AND params_digest->>'runtime_version_id' = $1`, rtID).Scan(&auditCount))
		assert.Equal(t, 10, auditCount)
		return nil
	}))

	queued2, err := svc.QueueRuntimeRebuilds(ctx, rv)
	require.NoError(t, err)
	assert.Equal(t, 0, queued2)
}

func TestPlatformPolicyBroadcastBatchLivePG18(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	rec := audit.NewRecorder(clock.Real{})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	queue, err := lifecycle.NewInsertOnlyQueue(db.Pool(), logger)
	require.NoError(t, err)

	superID := ids.New(ids.User)
	rtID := ids.New(ids.RuntimeVersion)
	const imgRef = "registry.example.com/opengent/runtime@sha256:4444444444444444444444444444444444444444444444444444444444444444"

	activeTenantA := ids.New(ids.Tenant)
	activeTenantIdle := ids.New(ids.Tenant)
	activeTenantUnchanged := ids.New(ids.Tenant)
	suspendedTenant := ids.New(ids.Tenant)
	deletingTenant := ids.New(ids.Tenant)
	instActiveID := ids.New(ids.Instance)
	instUnchangedID := ids.New(ids.Instance)
	instSuspendedID := ids.New(ids.Instance)

	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{ID: superID, Email: "super-r26b@example.com", Name: "Super", IsSuperAdmin: true}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status) VALUES ($1, 'v4.0.0', $2, '4.0.0', 'published')`,
			rtID, imgRef); err != nil {
			return err
		}
		for _, spec := range []struct {
			id, slug, status, t3pol string
		}{
			{activeTenantA, "r26b-a", "active", `{}`},
			{activeTenantIdle, "r26b-idle", "active", `{}`},
			{activeTenantUnchanged, "r26b-unchanged", "active", `{"organization":"Pinned Org"}`},
			{suspendedTenant, "r26b-susp", "suspended", `{}`},
			{deletingTenant, "r26b-del", "deleting", `{}`},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, status, plan_id, default_locale, default_timezone, t3_policy)
				VALUES ($1, $2, $2, $3, 'pln_default', 'zh-CN', 'Asia/Shanghai', $4::jsonb)`,
				spec.id, spec.slug, spec.status, spec.t3pol); err != nil {
				return err
			}
		}
		seedInst := func(tid, iid string) error {
			pid := ids.New(ids.Project)
			tgtID := ids.New(ids.Target)
			if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, 'p', 'p')`, pid, tid); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1, $2, 't', 'docker')`, tgtID, tid); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO agent_instances
				(id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, target_id)
				VALUES ($1, $2, $3, $4, 'i', 'running', 'running', 'standard', 1000, 1073741824, 10737418240, $5, $6, $7)`,
				iid, tid, pid, superID, rtID, imgRef, tgtID)
			return err
		}
		if err := seedInst(activeTenantA, instActiveID); err != nil {
			return err
		}
		if err := seedInst(activeTenantUnchanged, instUnchangedID); err != nil {
			return err
		}
		return seedInst(suspendedTenant, instSuspendedID)
	}))

	superCtx := t3HumanCtx(superID, true, "", "")

	ppSvc := NewProviderPolicyService(db, rec, true, "https://gw.example.com")
	ppSvc.SetInstanceSyncer(queue)
	on, off := true, false
	drivers := []string{domain.ProviderDriverCodex}
	_, err = ppSvc.UpdatePlatformProviderPolicy(superCtx, UpdatePlatformProviderPolicyInput{
		AllowPersonalProviderLogin:  &on,
		AllowedPersonalLoginDrivers: &drivers,
	})
	require.NoError(t, err)
	_, err = ppSvc.UpdatePlatformProviderPolicy(superCtx, UpdatePlatformProviderPolicyInput{
		AllowPersonalProviderLogin: &off,
	})
	require.NoError(t, err)

	var activeJobs, suspendedJobs, deletingJobs int
	require.NoError(t, db.Pool().QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE args->>'tenant_id' = ANY($1::text[])),
		count(*) FILTER (WHERE args->>'tenant_id' = $2),
		count(*) FILTER (WHERE args->>'tenant_id' = $3)
		FROM river_job WHERE kind = 'capability_sync'`,
		[]string{activeTenantA, activeTenantIdle, activeTenantUnchanged}, suspendedTenant, deletingTenant,
	).Scan(&activeJobs, &suspendedJobs, &deletingJobs))
	assert.Equal(t, 3, activeJobs)
	assert.Equal(t, 0, suspendedJobs)
	assert.Equal(t, 0, deletingJobs)

	_, err = db.Pool().Exec(ctx, `DELETE FROM river_job WHERE kind = 'capability_sync'`)
	require.NoError(t, err)

	cs := newCountingStore(db)
	t3Svc := NewT3PolicyService(cs, rec)
	t3Svc.SetInstanceSyncer(queue)
	t3Svc.SetPolicyRuntime(nil, true)

	org := "Platform Broadcast Org"
	_, err = t3Svc.UpdatePlatformPolicy(superCtx, UpdatePlatformT3PolicyInput{Organization: &org})
	require.NoError(t, err)

	assert.Equal(t, 2, cs.metrics.countOf("ListRunningInstancesForSync"), "idle tenant must skip ListRunningInstancesForSync; only activeTenantA + suspendedTenant have running instances")

	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var genA, genUnchanged, genSusp int64
		var pendingA, pendingSusp bool
		var restartA bool
		require.NoError(t, tx.QueryRow(ctx, `SELECT policy_generation, policy_remote_pending, policy_restart_required_at IS NOT NULL FROM agent_instances WHERE id = $1`, instActiveID).Scan(&genA, &pendingA, &restartA))
		require.NoError(t, tx.QueryRow(ctx, `SELECT policy_generation FROM agent_instances WHERE id = $1`, instUnchangedID).Scan(&genUnchanged))
		require.NoError(t, tx.QueryRow(ctx, `SELECT policy_generation, policy_remote_pending FROM agent_instances WHERE id = $1`, instSuspendedID).Scan(&genSusp, &pendingSusp))
		assert.Equal(t, int64(1), genA)
		assert.False(t, pendingA)
		assert.True(t, restartA)
		assert.Equal(t, int64(0), genUnchanged, "unchanged tenant must not bump policy_generation")
		assert.Equal(t, int64(1), genSusp)
		assert.False(t, pendingSusp)

		rows, err := tx.Query(ctx, `SELECT args->>'tenant_id' FROM river_job WHERE kind = 'capability_sync' ORDER BY args->>'tenant_id'`)
		require.NoError(t, err)
		defer rows.Close()
		var gotJobs []string
		for rows.Next() {
			var tid string
			require.NoError(t, rows.Scan(&tid))
			gotJobs = append(gotJobs, tid)
		}
		require.NoError(t, rows.Err())
		wantJobs := []string{activeTenantA, activeTenantIdle, suspendedTenant}
		slices.Sort(wantJobs)
		assert.Equal(t, wantJobs, gotJobs)
		return nil
	}))

	var g errgroup.Group
	g.Go(func() error {
		clients := []string{domain.T3PolicyClientLocalBrowser}
		_, err := t3Svc.UpdatePlatformPolicy(superCtx, UpdatePlatformT3PolicyInput{AllowedClients: &clients})
		return err
	})
	g.Go(func() error {
		tCtx := t3HumanCtx(superID, false, activeTenantA, authz.TenantAdmin)
		o := "Tenant Concurrent Org"
		_, err := t3Svc.UpdateTenantPolicy(tCtx, UpdateTenantT3PolicyInput{Organization: &o})
		return err
	})
	require.NoError(t, g.Wait())
}

func TestSandboxSessionSweepMaxRestartsLivePG18(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	tenantID, projectID, ownerID := seedVerificationFixture(t, db)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	now := time.Now().UTC().Truncate(time.Second)
	rtID := ids.New(ids.RuntimeVersion)
	tgtID := ids.New(ids.Target)
	const imgRef = "registry.example.com/opengent/runtime@sha256:5555555555555555555555555555555555555555555555555555555555555555"

	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE platform_settings SET sandbox_instance = '{"session_restart_warning_minutes":120}'::jsonb WHERE id = 'default'`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status) VALUES ($1, 'v5.0.0', $2, '5.0.0', 'published')`,
			rtID, imgRef); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1, $2, 'sbx-tgt', 'sandbox')`,
			tgtID, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, max_concurrency)
			VALUES ($1, $2, 'e2b', 'self-hosted', 'https://e2b.example.test', 20)`,
			tgtID, tenantID); err != nil {
			return err
		}
		for i := range 6 {
			iid := ids.New(ids.Instance)
			deadline := now.Add(time.Duration(10+i) * time.Minute)
			if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
				(id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, target_id, state_changed_at, last_active_at, session_deadline, session_checked_at)
				VALUES ($1, $2, $3, $4, $5, 'running', 'running', 'standard', 1000, 1073741824, 10737418240, $6, $7, $8, $9, $10, $11, $12)`,
				iid, tenantID, projectID, ownerID, fmt.Sprintf("sbx-inst-%d", i), rtID, imgRef, tgtID,
				now.Add(-2*time.Hour), now.Add(-30*time.Minute), deadline, now.Add(-time.Minute)); err != nil {
				return err
			}
		}
		return nil
	}))

	rec := audit.NewRecorder(clock.Real{})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	queue, err := lifecycle.NewInsertOnlyQueue(db.Pool(), logger)
	require.NoError(t, err)
	policy := domain.DefaultSessionRestartPolicy()
	policy.Jitter = 0
	svc := NewSandboxSessionService(
		db,
		queue,
		&fakeSessionDeadlines{drivers: []string{"e2b"}},
		&fakeActivityReader{fn: func(_ context.Context, _ sqlc.AgentInstance) (runtimeagent.Activity, error) {
			time.Sleep(10 * time.Millisecond)
			return runtimeagent.Activity{Known: true}, nil
		}},
		rec,
		notify.New(nil, i18n.MustNew(), "https://console.example.com"),
		SandboxSessionOptions{Policy: policy, MaxRestarts: 2},
		logger,
	)

	require.NoError(t, svc.SweepSessions(ctx, now))

	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var restartingCount, warnedCount, restartAudits, warnAudits int
		require.NoError(t, tx.QueryRow(ctx, `SELECT
			count(*) FILTER (WHERE state = 'restarting'),
			count(*) FILTER (WHERE session_warned_at IS NOT NULL)
			FROM agent_instances WHERE tenant_id = $1`, tenantID).Scan(&restartingCount, &warnedCount))
		assert.Equal(t, 2, restartingCount, "must enforce exact MaxRestarts=2 ceiling under parallel sweep")
		assert.Equal(t, 6, warnedCount, "all 6 instances must be warned")

		require.NoError(t, tx.QueryRow(ctx, `SELECT
			count(*) FILTER (WHERE action = 'restartInstance'),
			count(*) FILTER (WHERE action = 'warnInstanceRestart')
			FROM audit_logs WHERE tenant_id = $1`, tenantID).Scan(&restartAudits, &warnAudits))
		assert.Equal(t, 2, restartAudits)
		assert.Equal(t, 6, warnAudits)
		return nil
	}))
}
