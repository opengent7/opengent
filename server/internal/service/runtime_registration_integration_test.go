//go:build integration

package service

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

func openRuntimeRegistrationTestStore(t *testing.T) *store.Store {
	t.Helper()
	ctx := t.Context()
	url, terminate, err := storetest.StartPostgres(ctx)
	require.NoError(t, err)
	t.Cleanup(terminate)

	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	require.NoError(t, store.Migrate(ctx, url, discard))

	db, err := store.Open(ctx, url, 10, "opengent_app")
	require.NoError(t, err)
	t.Cleanup(db.Close)
	return db
}

func seedVerificationFixture(t *testing.T, db *store.Store) (tenantID, projectID, adminID string) {
	t.Helper()
	ctx := t.Context()
	tenantID = ids.New(ids.Tenant)
	projectID = ids.New(ids.Project)
	adminID = ids.New(ids.User)

	err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{
			ID: adminID, Email: "root@example.com", Name: "Root", IsSuperAdmin: true,
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone)
			VALUES ($1, 'Verify', 'verify', 'pln_default', 'zh-CN', 'Asia/Shanghai')`, tenantID); err != nil {
			return err
		}
		if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{
			TenantID: tenantID, UserID: adminID, Role: "tenant_admin",
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, 'verify', 'verify')`,
			projectID, tenantID); err != nil {
			return err
		}
		rawCfg, err := json.Marshal(VerificationSettings{
			TenantID:  tenantID,
			ProjectID: projectID,
			OwnerID:   adminID,
		})
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE platform_settings SET verification = $1 WHERE id = 'default'`, rawCfg)
		return err
	})
	require.NoError(t, err)
	return tenantID, projectID, adminID
}

func TestRuntimeAutoRegistrationIntegration(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	_, _, adminID := seedVerificationFixture(t, db)
	clk := clock.Real{}
	rec := audit.NewRecorder(clk)

	catalog := NewCatalogService(db, rec, clk)
	verifications := NewRuntimeVerificationService(db, rec, nil, nil)
	catalog.SetRuntimeAutoVerifier(verifications.StartIfConfigured)

	var publishedIDs []string
	verifications.SetRuntimePublishedHook(func(_ context.Context, rv sqlc.RuntimeVersion) {
		publishedIDs = append(publishedIDs, rv.ID)
	})

	adminCtx := auth.WithIdentity(t.Context(), auth.Identity{UserID: adminID, IsSuperAdmin: true})

	const (
		digestA = "registry.example.com/opengent/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		digestB = "registry.example.com/opengent/runtime@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		digestC = "registry.example.com/opengent/runtime@sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
		digestD = "registry.example.com/opengent/runtime@sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	)

	manifestA := domain.RuntimeManifest{
		Schema:    1,
		Version:   "v0.2.0",
		T3Version: "0.2.0",
		Features:  []string{domain.RuntimeFeatureTrustedIssuer},
		CLIs:      map[string]string{"claude-code": "2.1.300", "codex": "0.162.1"},
	}

	t.Run("concurrent registration with same digest is idempotent and starts one verification", func(t *testing.T) {
		const workers = 4
		results := make([]RegisterRuntimeResult, workers)
		errsOut := make([]error, workers)
		var wg sync.WaitGroup
		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				m := manifestA.Clone()
				results[idx], errsOut[idx] = catalog.RegisterRuntimeFromImage(adminCtx, RegisterRuntimeFromImageInput{
					Image:    digestA,
					Manifest: &m,
				})
			}(i)
		}
		wg.Wait()

		createdCount := 0
		verifyCount := 0
		var runtimeID string
		for i := range workers {
			require.NoError(t, errsOut[i])
			if runtimeID == "" {
				runtimeID = results[i].Runtime.ID
			}
			assert.Equal(t, runtimeID, results[i].Runtime.ID)
			assert.Equal(t, map[string]string{"claude-code": "2.1.300", "codex": "0.162.1"}, results[i].Runtime.InstalledCLIs)
			assert.Equal(t, domain.RuntimeManifestSourceManifest, results[i].Runtime.ManifestSource)
			if results[i].Created {
				createdCount++
			}
			if results[i].VerificationID != "" {
				verifyCount++
			}
		}
		assert.Equal(t, 1, createdCount)
		assert.Equal(t, 1, verifyCount)

		vid, err := verifications.StartIfConfigured(t.Context(), runtimeID, "runtime-bootstrap", true)
		require.NoError(t, err)
		assert.Empty(t, vid)

		mConflict := manifestA.Clone()
		_, err = catalog.RegisterRuntimeFromImage(adminCtx, RegisterRuntimeFromImageInput{
			Image:    digestB,
			Manifest: &mConflict,
		})
		var e *errs.Error
		require.ErrorAs(t, err, &e)
		assert.Equal(t, errs.CodeConflict, e.Code)
	})

	t.Run("auto_verify override false skips verification and bootstrap is idempotent", func(t *testing.T) {
		noVerify := false
		mB := domain.RuntimeManifest{
			Schema:    1,
			Version:   "v0.2.1",
			T3Version: "0.2.1",
			Features:  []string{domain.RuntimeFeatureTrustedIssuer},
		}
		res, err := catalog.RegisterRuntimeFromImage(adminCtx, RegisterRuntimeFromImageInput{
			Image:      digestB,
			Manifest:   &mB,
			AutoVerify: &noVerify,
		})
		require.NoError(t, err)
		assert.True(t, res.Created)
		assert.Empty(t, res.VerificationID)

		manifestPath := filepath.Join(t.TempDir(), "runtime.json")
		raw, err := json.Marshal(mB)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(manifestPath, raw, 0o600))

		bootRes, err := catalog.BootstrapRuntime(t.Context(), BootstrapRuntimeInput{
			Image:        digestB,
			ManifestFile: manifestPath,
		})
		require.NoError(t, err)
		assert.False(t, bootRes.Created)
		assert.Equal(t, res.Runtime.ID, bootRes.Runtime.ID)

		const digestHex = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		mBBackfill := mB.Clone()
		mBBackfill.SettingsDefaultsDigest = digestHex
		mBBackfill.T3V2Migrations = []int{1, 2, 3}
		mBBackfill.ControlledAccessV2 = true
		backfilled, err := catalog.RegisterRuntimeFromImage(adminCtx, RegisterRuntimeFromImageInput{
			Image:      digestB,
			Manifest:   &mBBackfill,
			AutoVerify: &noVerify,
		})
		require.NoError(t, err)
		assert.False(t, backfilled.Created)
		assert.Equal(t, digestHex, backfilled.Runtime.SettingsDefaultsDigest)
		assert.Equal(t, []int{1, 2, 3}, backfilled.Runtime.T3V2Migrations)
		assert.True(t, backfilled.Runtime.ControlledAccessV2)

		mBSecond := mB.Clone()
		mBSecond.SettingsDefaultsDigest = "sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
		mBSecond.T3V2Migrations = []int{99}
		mBSecond.ControlledAccessV2 = false
		second, err := catalog.RegisterRuntimeFromImage(adminCtx, RegisterRuntimeFromImageInput{
			Image:      digestB,
			Manifest:   &mBSecond,
			AutoVerify: &noVerify,
		})
		require.NoError(t, err)
		assert.False(t, second.Created)
		assert.Equal(t, digestHex, second.Runtime.SettingsDefaultsDigest)
		assert.Equal(t, []int{1, 2, 3}, second.Runtime.T3V2Migrations)
		assert.True(t, second.Runtime.ControlledAccessV2)
	})

	t.Run("auto_promote=on_verified promotes newer testing runtime but never reverts default to older published or older testing runtime", func(t *testing.T) {
		onVerified := domain.RuntimeAutoPromoteOnVerified
		saved, err := catalog.UpdateRuntimeRegistrationSettings(adminCtx, domain.RuntimeRegistrationSettingsUpdate{
			AutoPromote: &onVerified,
		})
		require.NoError(t, err)
		assert.Equal(t, domain.RuntimeAutoPromoteOnVerified, saved.AutoPromote)

		_, err = catalog.ChangeRuntime(adminCtx, "v0.2.1", "publish", "")
		require.NoError(t, err)

		time.Sleep(15 * time.Millisecond)

		mC := domain.RuntimeManifest{
			Schema:    1,
			Version:   "v0.2.2",
			T3Version: "0.2.2",
			Features:  []string{domain.RuntimeFeatureTrustedIssuer},
		}
		resC, err := catalog.RegisterRuntimeFromImage(adminCtx, RegisterRuntimeFromImageInput{
			Image:    digestC,
			Manifest: &mC,
		})
		require.NoError(t, err)
		require.True(t, resC.Created)
		require.NotEmpty(t, resC.VerificationID)

		fullPassedReport := RuntimeVerificationReport{
			Coverage: &domain.RuntimeVerificationCoverage{
				SelfCheck: domain.GateCoveragePassed,
				GateB:     domain.GateCoveragePassed,
			},
		}
		var promotedC *sqlc.RuntimeVersion
		err = db.WithScopeTx(t.Context(), store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
			v, err := q.GetLatestRuntimeVerification(t.Context(), resC.Runtime.ID)
			if err != nil {
				return err
			}
			notPromoted, err := verifications.maybeAutoPromoteRuntime(t.Context(), q, v, RuntimeVerificationReport{})
			if err != nil {
				return err
			}
			assert.Nil(t, notPromoted, "selfcheck-only report must not auto-promote when default promotion_requires includes gate_b")
			promotedC, err = verifications.finish(t.Context(), q, v, fullPassedReport, time.Now().UTC(), "")
			return err
		})
		require.NoError(t, err)
		require.NotNil(t, promotedC)
		assert.Equal(t, domain.RuntimePublished, promotedC.Status)
		assert.True(t, promotedC.IsDefault)

		rtOldPub, err := db.Queries().GetRuntimeVersion(t.Context(), "v0.2.1")
		require.NoError(t, err)
		vidOldPub, err := verifications.StartIfConfigured(t.Context(), rtOldPub.ID, adminID, false)
		require.NoError(t, err)
		require.NotEmpty(t, vidOldPub)

		var promotedOldPub *sqlc.RuntimeVersion
		err = db.WithScopeTx(t.Context(), store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
			v, err := q.GetLatestRuntimeVerification(t.Context(), rtOldPub.ID)
			if err != nil {
				return err
			}
			promotedOldPub, err = verifications.finish(t.Context(), q, v, fullPassedReport, time.Now().UTC(), "")
			return err
		})
		require.NoError(t, err)
		assert.Nil(t, promotedOldPub)

		curDef, err := db.Queries().GetDefaultRuntimeVersion(t.Context())
		require.NoError(t, err)
		assert.Equal(t, resC.Runtime.ID, curDef.ID, "re-verifying older published runtime must not revert default")

		rtOlderTesting, err := db.Queries().GetRuntimeVersion(t.Context(), "v0.2.0")
		require.NoError(t, err)
		var promotedOlderTesting *sqlc.RuntimeVersion
		err = db.WithScopeTx(t.Context(), store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
			v, err := q.GetLatestRuntimeVerification(t.Context(), rtOlderTesting.ID)
			if err != nil {
				return err
			}
			promotedOlderTesting, err = verifications.finish(t.Context(), q, v, fullPassedReport, time.Now().UTC(), "")
			return err
		})
		require.NoError(t, err)
		assert.Nil(t, promotedOlderTesting)

		curDef, err = db.Queries().GetDefaultRuntimeVersion(t.Context())
		require.NoError(t, err)
		assert.Equal(t, resC.Runtime.ID, curDef.ID, "lagging older testing runtime must not downgrade newer default")

		time.Sleep(15 * time.Millisecond)
		mD := domain.RuntimeManifest{
			Schema:    1,
			Version:   "v0.2.3",
			T3Version: "0.2.3",
			Features:  []string{domain.RuntimeFeatureTrustedIssuer},
		}
		manifestPathD := filepath.Join(t.TempDir(), "runtime-d.json")
		rawD, err := json.Marshal(mD)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(manifestPathD, rawD, 0o600))

		bootD, err := catalog.BootstrapRuntime(t.Context(), BootstrapRuntimeInput{
			Image:        digestD,
			ManifestFile: manifestPathD,
		})
		require.NoError(t, err)
		require.True(t, bootD.Created)
		require.NotEmpty(t, bootD.VerificationID)
		assert.Equal(t, domain.RuntimeManifestSourceBootstrap, bootD.Runtime.ManifestSource)

		var promotedD *sqlc.RuntimeVersion
		err = db.WithScopeTx(t.Context(), store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
			v, err := q.GetLatestRuntimeVerification(t.Context(), bootD.Runtime.ID)
			if err != nil {
				return err
			}
			promotedD, err = verifications.finish(t.Context(), q, v, fullPassedReport, time.Now().UTC(), "")
			return err
		})
		require.NoError(t, err)
		require.NotNil(t, promotedD)
		assert.True(t, promotedD.IsDefault)

		curDef, err = db.Queries().GetDefaultRuntimeVersion(t.Context())
		require.NoError(t, err)
		assert.Equal(t, bootD.Runtime.ID, curDef.ID)
		assert.False(t, strings.Contains(curDef.BlockedReason, "error"))
	})
}

func TestRuntimeRolloutSkipsVerificationInstances(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	tenantID, projectID, adminID := seedVerificationFixture(t, db)
	ctx := t.Context()

	rvOld := ids.New(ids.RuntimeVersion)
	rvNew := ids.New(ids.RuntimeVersion)
	instNormal := ids.New(ids.Instance)
	instVerify := ids.New(ids.Instance)
	verifID := ids.New(ids.RuntimeVerification)

	err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for _, rv := range []struct{ id, ver, img string }{
			{rvOld, "v0.1.0", "registry.example.com/opengent/runtime@sha256:1111111111111111111111111111111111111111111111111111111111111111"},
			{rvNew, "v0.2.0", "registry.example.com/opengent/runtime@sha256:2222222222222222222222222222222222222222222222222222222222222222"},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, runtime_agent_version, status)
				VALUES ($1, $2, $3, $2, '0.1.0', 'published')`, rv.id, rv.ver, rv.img); err != nil {
				return err
			}
		}
		for _, inst := range []struct{ id, name string }{
			{instNormal, "normal-inst"},
			{instVerify, "verify-" + verifID},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
				(id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image)
				VALUES ($1, $2, $3, $4, $5, 'running', 'running', 'standard', 1000, 1073741824, 10737418240, $6, 'registry.example.com/opengent/runtime@sha256:2222222222222222222222222222222222222222222222222222222222222222')`,
				inst.id, tenantID, projectID, adminID, inst.name, rvNew); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO runtime_verifications (id, runtime_version_id, status, instance_id, tenant_id, created_by)
			VALUES ($1, $2, 'running', $3, $4, $5)`, verifID, rvNew, instVerify, tenantID, adminID)
		return err
	})
	require.NoError(t, err)

	var gotIDs []string
	err = db.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		rows, err := q.ListRuntimeRolloutCandidates(ctx, sqlc.ListRuntimeRolloutCandidatesParams{
			RuntimeVersionID: rvOld,
			MaxRows:          50,
		})
		if err != nil {
			return err
		}
		for _, r := range rows {
			gotIDs = append(gotIDs, r.ID)
		}
		return nil
	})
	require.NoError(t, err)
	assert.Contains(t, gotIDs, instNormal)
	assert.NotContains(t, gotIDs, instVerify, "temporary verification instances must never be targeted by runtime rollouts")
}
