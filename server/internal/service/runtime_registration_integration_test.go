//go:build integration

package service

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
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

func TestCatalogPolicyRepairConcurrency(t *testing.T) {
	ctx := t.Context()
	db := openRuntimeRegistrationTestStore(t)
	_, _, owner := seedVerificationFixture(t, db)
	cat := NewCatalogService(db, audit.NewRecorder(clock.Real{}), clock.Real{})
	admin := auth.WithIdentity(ctx, auth.Identity{UserID: owner, IsSuperAdmin: true})
	agent, err := db.Queries().GetAgentDefinition(ctx, "codex")
	require.NoError(t, err)
	for _, initial := range []string{`{"range":"<3","auto_publish":"invalid"}`, `{"range":"<3","auto_publish":"off"}`} {
		t.Run(initial, func(t *testing.T) {
			_, err := db.Queries().UpdateAgentDefinition(ctx, sqlc.UpdateAgentDefinitionParams{ID: agent.ID, VersionPolicy: []byte(initial)})
			require.NoError(t, err)
			got, err := cat.GetAgent(admin, agent.Key)
			require.NoError(t, err)
			assert.Equal(t, "<3", got.VersionPolicy.Range)
			if strings.Contains(initial, "invalid") {
				require.Equal(t, []string{"auto_publish"}, got.InvalidPolicyFields)
			} else {
				require.Empty(t, got.InvalidPolicyFields)
			}
			tx, err := db.Pool().Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(ctx) }()
			_, err = tx.Exec(ctx, `UPDATE agent_definitions SET version_policy=jsonb_set(version_policy,'{range}','"<2"') WHERE id=$1`, agent.ID)
			require.NoError(t, err)
			done := make(chan error, 1)
			go func() {
				hours, off := 12, "off"
				_, err := cat.UpdateAgent(admin, agent.Key, AgentUpdate{VersionPolicy: &domain.AgentVersionPolicyUpdate{AutoPublish: &off, CooldownHours: &hours}})
				done <- err
			}()
			require.Eventually(t, func() bool {
				var waiting bool
				err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting)
				return err == nil && waiting
			}, 5*time.Second, 10*time.Millisecond)
			require.NoError(t, tx.Commit(ctx))
			require.NoError(t, <-done)
			got, err = cat.GetAgent(admin, agent.Key)
			require.NoError(t, err)
			assert.Equal(t, "<2", got.VersionPolicy.Range)
			assert.Equal(t, 12, got.VersionPolicy.CooldownHours)
		})
	}
	for _, raw := range []string{"null", "[]", "42"} {
		_, err := db.Queries().UpdateAgentDefinition(ctx, sqlc.UpdateAgentDefinitionParams{ID: agent.ID, VersionPolicy: []byte(raw)})
		require.NoError(t, err)
		off := "off"
		_, err = cat.UpdateAgent(admin, agent.Key, AgentUpdate{VersionPolicy: &domain.AgentVersionPolicyUpdate{AutoPublish: &off}})
		require.Error(t, err)
		got, err := cat.GetAgent(admin, agent.Key)
		require.NoError(t, err)
		require.ElementsMatch(t, []string{"range", "auto_discover", "auto_publish", "cooldown_hours"}, got.InvalidPolicyFields)
		limit, discover, hours := "<2", false, 12
		got, err = cat.UpdateAgent(admin, agent.Key, AgentUpdate{VersionPolicy: &domain.AgentVersionPolicyUpdate{
			Range: &limit, AutoDiscover: &discover, AutoPublish: &off, CooldownHours: &hours,
		}})
		require.NoError(t, err)
		require.Empty(t, got.InvalidPolicyFields)
		require.Equal(t, limit, got.VersionPolicy.Range)
	}
}

func TestRuntimeConstraintKeys(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	_, _, owner := seedVerificationFixture(t, db)
	cat := NewCatalogService(db, audit.NewRecorder(clock.Real{}), clock.Real{})
	admin := auth.WithIdentity(t.Context(), auth.Identity{UserID: owner, IsSuperAdmin: true})
	const image = "example.org/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	manifest := domain.RuntimeManifest{Schema: 1, Version: "2.0.0", T3Version: "1.0.0", Features: []string{domain.RuntimeFeatureTrustedIssuer}, CLIs: map[string]string{"codex": "1.1.0"}}
	original := map[string]string{"codex": "<3"}
	first, err := cat.RegisterRuntimeFromImage(admin, RegisterRuntimeFromImageInput{Image: image, Manifest: &manifest, AgentConstraints: original})
	require.NoError(t, err)
	require.True(t, first.Created)
	before, err := db.Queries().GetRuntimeVersionByImageRef(admin, image)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "runtime.json")
	for _, fields := range []string{
		`"features":[],"features":[]`,
		`"controlled_access_v2":false,"controlled_access_v2":true`,
		`"clis":{"codex":"1","code\u0078":"2"}`,
		`"features":null`,
	} {
		raw := `{"schema":1,"version":"2.0.0","t3_version":"1.0.0",` + fields + "}"
		require.NoError(t, os.WriteFile(path, []byte(raw), 0o600))
		_, err := cat.BootstrapRuntime(admin, BootstrapRuntimeInput{Image: image, ManifestFile: path})
		require.ErrorIs(t, err, domain.ErrInvalidRuntimeManifest)
		after, err := db.Queries().GetRuntimeVersionByImageRef(admin, image)
		require.NoError(t, err)
		require.Equal(t, before, after)
	}
	boundary := ">=1" + strings.Repeat(" ", 123) + "<3"
	require.Len(t, boundary, 128)
	for i, tc := range []struct {
		name        string
		constraints map[string]string
		valid       bool
	}{
		{"id", map[string]string{"agt_codex": "<2"}, false},
		{"mixed", map[string]string{"agt_codex": "<2", "codex": "<3"}, false},
		{"unknown", map[string]string{"not-an-agent": "<2"}, false},
		{"invalid", map[string]string{"codex": "newest"}, false},
		{"too_long", map[string]string{"codex": boundary + "0"}, false},
		{"boundary", map[string]string{"codex": boundary}, true},
		{"leading", map[string]string{"codex": strings.Repeat(" ", 127) + "<3"}, false},
		{"trailing", map[string]string{"codex": "<3" + strings.Repeat(" ", 127)}, false},
		{"spaces", map[string]string{"codex": strings.Repeat(" ", 129)}, false},
		{"unicode", map[string]string{"codex": strings.Repeat("\u3000", 43)}, false},
		{"padded_limit", map[string]string{"codex": strings.Repeat("\u3000", 42) + "<3"}, true},
		{"empty", map[string]string{"codex": ""}, true},
		{"canonical", map[string]string{"codex": "<2"}, true},
		{"runtime_prefix", map[string]string{"codex": "<rt-2.0.0"}, true},
		{"misplaced_prefix", map[string]string{"codex": ">=1rt-0"}, false},
		{"repeated_prefix", map[string]string{"codex": "rt-rt-1.0"}, false},
		{"prerelease_prefix", map[string]string{"codex": "=rt-1.2.3-rt-1"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := func(path string, err error) {
				t.Helper()
				if tc.valid {
					assert.NoError(t, err, path)
					return
				}
				var failure *errs.Error
				if assert.ErrorAs(t, err, &failure, path) {
					assert.Equal(t, errs.CodeInvalidArgument, failure.Code, path)
					assert.Equal(t, "agent_constraints", failure.Details["field"], path)
				}
			}
			version := "1.0." + strconv.Itoa(i)
			digest := func(n int) string {
				return "example.org/runtime@sha256:" + strings.Repeat(strconv.FormatInt(int64(n), 16), 32)
			}
			_, err := cat.CreateRuntime(admin, CreateRuntimeInput{Version: version, Image: digest(16 + i), T3Version: "1.0.0", AgentConstraints: tc.constraints})
			check("manual", err)
			fresh := manifest
			fresh.Version = "3.0." + strconv.Itoa(i)
			_, err = cat.RegisterRuntimeFromImage(admin, RegisterRuntimeFromImageInput{Image: digest(32 + i), Manifest: &fresh, AgentConstraints: tc.constraints})
			check("new image", err)
			for _, replay := range []*domain.RuntimeManifest{nil, &manifest} {
				got, err := cat.RegisterRuntimeFromImage(admin, RegisterRuntimeFromImageInput{Image: image, Manifest: replay, AgentConstraints: tc.constraints})
				check("replay", err)
				if err == nil {
					assert.False(t, got.Created)
					assert.Equal(t, original, got.Runtime.AgentConstraints)
				}
			}
		})
	}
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

		current, err := db.Queries().GetRuntimeVersion(t.Context(), runtimeID)
		require.NoError(t, err)
		vid, err := verifications.StartIfConfigured(t.Context(), runtimeID, current.MetadataRevision, "runtime-bootstrap", true)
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
		_, err = catalog.RegisterRuntimeFromImage(adminCtx, RegisterRuntimeFromImageInput{
			Image: digestB, Manifest: &mBSecond, AutoVerify: &noVerify,
		})
		require.Error(t, err)
		require.Equal(t, errs.CodeConflict, errs.From(err).Code)
		stored, err := db.Queries().GetRuntimeVersionByImageRef(t.Context(), digestB)
		require.NoError(t, err)
		assert.Equal(t, digestHex, stored.SettingsDefaultsDigest)
		assert.JSONEq(t, "[1,2,3]", string(stored.T3V2Migrations))
		assert.True(t, stored.ControlledAccessV2)
		second, err := catalog.RegisterRuntimeFromImage(adminCtx, RegisterRuntimeFromImageInput{
			Image: digestB, Manifest: &mBBackfill, AutoVerify: &noVerify,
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
		vidOldPub, err := verifications.StartIfConfigured(t.Context(), rtOldPub.ID, rtOldPub.MetadataRevision, adminID, false)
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

func TestRuntimeEvidenceLifecycle(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	_, _, adminID := seedVerificationFixture(t, db)
	ctx := auth.WithIdentity(t.Context(), auth.Identity{UserID: adminID, IsSuperAdmin: true})
	clk := clock.Real{}
	rec := audit.NewRecorder(clk)
	cat := NewCatalogService(db, rec, clk)
	verify := NewRuntimeVerificationService(db, rec, nil, nil)
	const image = "registry.example.com/opengent/runtime@sha256:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	const alias = "enterprise-2026"
	cat.SetRuntimeInspector(func(context.Context, string) (domain.RuntimeManifest, error) {
		return domain.RuntimeManifest{}, domain.ErrInvalidRuntimeManifest
	})
	successCount := func() int {
		t.Helper()
		var count int
		err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE result='success'
				AND action IN ('registerRuntimeFromImage','backfillRuntimeManifestMetadata')`).Scan(&count)
		})
		require.NoError(t, err)
		return count
	}
	rejectInvalidImage := func() {
		t.Helper()
		before := successCount()
		_, err := cat.RegisterRuntimeFromImage(ctx, RegisterRuntimeFromImageInput{Image: image, VersionOverride: alias})
		require.Error(t, err)
		require.Equal(t, errs.CodeInvalidArgument, errs.From(err).Code)
		_, err = cat.BootstrapRuntime(ctx, BootstrapRuntimeInput{Image: image})
		require.Error(t, err)
		require.Equal(t, before, successCount())
	}
	rejectInvalidImage()
	_, err := db.Queries().GetRuntimeVersionByImageRef(ctx, image)
	require.ErrorIs(t, err, pgx.ErrNoRows)
	m := domain.RuntimeManifest{Schema: 1, Version: "1.1.0", T3Version: "2.1.0", Features: []string{domain.RuntimeFeatureManagedPolicy}}
	res, err := cat.RegisterRuntimeFromImage(ctx, RegisterRuntimeFromImageInput{Image: image, Manifest: &m, VersionOverride: alias})
	require.NoError(t, err)
	require.True(t, res.Created)
	read := func() sqlc.RuntimeVersion {
		rv, err := db.Queries().GetRuntimeVersionByImageRef(ctx, image)
		require.NoError(t, err)
		return rv
	}
	initial := read()
	assert.Equal(t, alias, initial.Version)
	assert.Equal(t, m.Version, initial.ManifestVersion)
	assert.False(t, initial.ControlledAccessV2Known)
	onVerified := domain.RuntimeAutoPromoteOnVerified
	_, err = cat.UpdateRuntimeRegistrationSettings(ctx, domain.RuntimeRegistrationSettingsUpdate{AutoPromote: &onVerified})
	require.NoError(t, err)
	oldID, err := verify.StartIfConfigured(ctx, initial.ID, initial.MetadataRevision, adminID, false)
	require.NoError(t, err)
	require.NotEmpty(t, oldID)
	old, err := db.Queries().GetLatestRuntimeVerification(ctx, initial.ID)
	require.NoError(t, err)
	require.Equal(t, initial.MetadataRevision, old.MetadataRevision)
	for range 2 {
		rejectInvalidImage()
		require.Equal(t, initial, read())
		verification, err := db.Queries().GetLatestRuntimeVerification(ctx, initial.ID)
		require.NoError(t, err)
		require.Equal(t, old, verification)
	}
	cat.SetRuntimeInspector(func(context.Context, string) (domain.RuntimeManifest, error) {
		return domain.RuntimeManifest{}, context.DeadlineExceeded
	})
	checkInvalidConstraints := func() {
		t.Helper()
		before := read()
		for _, constraints := range []map[string]string{{"agt_codex": "<2"}, {"codex": "newest"}, {"codex": "<2", "agt_codex": "<3"}} {
			_, err := cat.RegisterRuntimeFromImage(ctx, RegisterRuntimeFromImageInput{Image: image, VersionOverride: alias, AgentConstraints: constraints})
			require.Error(t, err)
			assert.Equal(t, errs.CodeInvalidArgument, errs.From(err).Code)
		}
		after := read()
		assert.Equal(t, before.MetadataRevision, after.MetadataRevision)
		assert.JSONEq(t, string(before.AgentConstraints), string(after.AgentConstraints))
	}
	checkInvalidConstraints()
	_, err = cat.BootstrapRuntime(ctx, BootstrapRuntimeInput{Image: image})
	assert.Error(t, err, "the bootstrap retry worker must be notified about incomplete inspection")
	assert.Equal(t, initial.MetadataRevision, read().MetadataRevision)
	m.ControlledAccessV2Known = true
	m.CLIs = map[string]string{}
	m.T3V2Migrations = []int{172, 173, 178}
	m.RuntimeAgentVersion = "1.2.0"
	m.MinClientVersion = "2.0.0"
	m.SettingsDefaultsDigest = "sha256:" + strings.Repeat("b", 64)
	cat.SetRuntimeInspector(func(_ context.Context, ref string) (domain.RuntimeManifest, error) {
		if ref != image {
			return domain.RuntimeManifest{}, domain.ErrInvalidImageRef
		}
		return m.Clone(), nil
	})
	_, err = cat.BootstrapRuntime(ctx, BootstrapRuntimeInput{Image: image})
	require.NoError(t, err)
	now := read()
	assert.Equal(t, initial.MetadataRevision+1, now.MetadataRevision)
	assert.True(t, now.ControlledAccessV2Known)
	assert.False(t, now.ControlledAccessV2)
	assert.True(t, now.InstalledClisKnown)
	assert.JSONEq(t, "[172,173,178]", string(now.T3V2Migrations))
	assert.Equal(t, alias, now.Version)
	assert.Equal(t, m.Version, now.ManifestVersion)
	assert.Equal(t, m.RuntimeAgentVersion, now.RuntimeAgentVersion)
	assert.Equal(t, m.MinClientVersion, now.MinClientVersion)
	assert.Equal(t, domain.RuntimeManifestSourceManifest, now.ManifestSource)
	var sources map[string]string
	require.NoError(t, json.Unmarshal(now.MetadataSources, &sources))
	assert.Equal(t, domain.RuntimeManifestSourceImageLabels, sources["controlled_access_v2"])
	assert.Equal(t, domain.RuntimeManifestSourceManifest, sources["manifest_version"])
	cat.SetRuntimeInspector(func(context.Context, string) (domain.RuntimeManifest, error) {
		t.Error("complete base metadata unexpectedly requested a registry inspection")
		return domain.RuntimeManifest{}, context.DeadlineExceeded
	})
	_, err = cat.BootstrapRuntime(ctx, BootstrapRuntimeInput{Image: image})
	assert.NoError(t, err)
	checkInvalidConstraints()
	_, err = cat.RegisterRuntimeFromImage(ctx, RegisterRuntimeFromImageInput{Image: image, VersionOverride: alias})
	assert.NoError(t, err)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			candidate := m.Clone()
			if i%2 == 0 {
				candidate.ControlledAccessV2 = true
			}
			got, err := cat.RegisterRuntimeFromImage(ctx, RegisterRuntimeFromImageInput{Image: image, Manifest: &candidate, VersionOverride: alias})
			if i%2 == 0 {
				assert.Error(t, err)
				if err != nil {
					assert.Equal(t, errs.CodeConflict, errs.From(err).Code)
				}
			} else {
				assert.NoError(t, err)
				assert.False(t, got.Created)
			}
		})
	}
	wg.Wait()
	assert.Equal(t, now.MetadataRevision, read().MetadataRevision)
	_, err = db.Queries().GetLatestRuntimeVerification(ctx, now.ID)
	assert.ErrorIs(t, err, pgx.ErrNoRows)
	id, err := verify.StartIfConfigured(ctx, now.ID, now.MetadataRevision, adminID, false)
	require.NoError(t, err)
	require.NotEmpty(t, id)
	assert.NotEqual(t, oldID, id)
	duplicate, err := verify.StartIfConfigured(ctx, now.ID, now.MetadataRevision, adminID, false)
	require.NoError(t, err)
	require.Empty(t, duplicate)
	coverage := &domain.RuntimeVerificationCoverage{SelfCheck: domain.GateCoveragePassed, GateB: domain.GateCoveragePassed}
	err = db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		promoted, err := verify.finish(ctx, q, old, RuntimeVerificationReport{Coverage: coverage}, time.Now(), "")
		assert.Nil(t, promoted)
		return err
	})
	require.NoError(t, err)
	assert.False(t, read().IsDefault)
	fresh, err := db.Queries().GetLatestRuntimeVerification(ctx, now.ID)
	require.NoError(t, err)
	assert.Equal(t, now.MetadataRevision, fresh.MetadataRevision)
	assert.Equal(t, id, fresh.ID)
	assert.Equal(t, "pending", fresh.Status)
}

func TestRuntimeMetadataPresence(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	_, _, adminID := seedVerificationFixture(t, db)
	ctx := auth.WithIdentity(t.Context(), auth.Identity{UserID: adminID, IsSuperAdmin: true})
	clk := clock.Real{}
	cat := NewCatalogService(db, audit.NewRecorder(clk), clk)
	for _, tc := range []struct {
		version string
		hex     string
		manual  bool
		empty   bool
	}{
		{"1.0.0", "1", false, false},
		{"2.0.0", "2", true, false},
		{"3.0.0", "3", false, true},
		{"4.0.0", "4", true, true},
	} {
		t.Run(tc.version, func(t *testing.T) {
			image := "registry.example.com/test/runtime@sha256:" + strings.Repeat(tc.hex, 64)
			m := domain.RuntimeManifest{Schema: 1, Version: tc.version, T3Version: "2.1.0"}
			if tc.empty {
				m.Features = []string{}
				m.CLIOrder = []string{}
			}
			source := domain.RuntimeManifestSourceImageLabels
			if tc.manual {
				source = domain.RuntimeManifestSourceManual
				_, err := cat.CreateRuntime(ctx, CreateRuntimeInput{Version: m.Version, Image: image, T3Version: m.T3Version, Features: m.Features})
				require.NoError(t, err)
			} else {
				cat.SetRuntimeInspector(func(context.Context, string) (domain.RuntimeManifest, error) { return m, nil })
				_, err := cat.BootstrapRuntime(ctx, BootstrapRuntimeInput{Image: image})
				require.NoError(t, err)
			}
			rv, err := db.Queries().GetRuntimeVersionByImageRef(ctx, image)
			require.NoError(t, err)
			var sources map[string]string
			require.NoError(t, json.Unmarshal(rv.MetadataSources, &sources))
			assert.Equal(t, source, sources["t3_version"])
			if tc.empty {
				assert.Equal(t, source, sources["features"])
			} else {
				assert.NotContains(t, sources, "features")
			}
			if tc.empty && !tc.manual {
				conflict := m.Clone()
				conflict.CLIOrder = []string{"codex"}
				_, err = cat.RegisterRuntimeFromImage(ctx, RegisterRuntimeFromImageInput{Image: image, Manifest: &conflict})
				require.Error(t, err)
				assert.Equal(t, errs.CodeConflict, errs.From(err).Code)
			}
			m.Features = []string{domain.RuntimeFeatureTrustedIssuer}
			res, err := cat.RegisterRuntimeFromImage(ctx, RegisterRuntimeFromImageInput{Image: image, Manifest: &m})
			if tc.empty {
				require.Error(t, err)
				assert.Equal(t, errs.CodeConflict, errs.From(err).Code)
				stored, err := db.Queries().GetRuntimeVersionByImageRef(ctx, image)
				require.NoError(t, err)
				assert.Empty(t, stored.Features)
				assert.Equal(t, rv.MetadataRevision, stored.MetadataRevision)
			} else {
				require.NoError(t, err)
				assert.False(t, res.Created)
				assert.Equal(t, m.Features, res.Runtime.Features)
			}
		})
	}
}

func TestRuntimeBackfillVerificationAndAliasIsolation(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	_, _, adminID := seedVerificationFixture(t, db)
	ctx := auth.WithIdentity(t.Context(), auth.Identity{UserID: adminID, IsSuperAdmin: true})
	clk := clock.Real{}
	rec := audit.NewRecorder(clk)
	cat := NewCatalogService(db, rec, clk)
	verify := NewRuntimeVerificationService(db, rec, nil, nil)
	cat.SetRuntimeAutoVerifier(verify.StartIfConfigured)
	no, yes := false, true
	for i, tc := range []struct {
		name      string
		auto      bool
		override  *bool
		bootstrap bool
		want      bool
	}{
		{"platform enabled", true, nil, false, true},
		{"platform disabled", false, nil, false, false},
		{"override disabled", true, &no, false, false},
		{"override enabled", false, &yes, false, true},
		{"bootstrap enabled", true, nil, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			image := "registry.example.com/test/runtime@sha256:" + strings.Repeat(strconv.Itoa(i+1), 64)
			_, err := cat.UpdateRuntimeRegistrationSettings(ctx, domain.RuntimeRegistrationSettingsUpdate{AutoVerifyOnRegister: &tc.auto})
			require.NoError(t, err)
			m := domain.RuntimeManifest{Schema: 1, Version: "2.0." + strconv.Itoa(i), T3Version: "2.1.0"}
			initial, err := cat.RegisterRuntimeFromImage(ctx, RegisterRuntimeFromImageInput{Image: image, Manifest: &m, AutoVerify: &no})
			require.NoError(t, err)
			require.True(t, initial.Created)
			m.T3V2Migrations = []int{1, 2}
			cat.SetRuntimeInspector(func(context.Context, string) (domain.RuntimeManifest, error) { return m, nil })
			register := func() (RegisterRuntimeResult, error) {
				if tc.bootstrap {
					return cat.BootstrapRuntime(ctx, BootstrapRuntimeInput{Image: image})
				}
				return cat.RegisterRuntimeFromImage(ctx, RegisterRuntimeFromImageInput{Image: image, Manifest: &m, AutoVerify: tc.override})
			}
			var wg sync.WaitGroup
			results := make([]RegisterRuntimeResult, 8)
			failures := make([]error, len(results))
			for j := range results {
				wg.Go(func() { results[j], failures[j] = register() })
			}
			wg.Wait()
			started := 0
			for j, res := range results {
				require.NoError(t, failures[j])
				require.False(t, res.Created)
				require.Equal(t, initial.Runtime.ID, res.Runtime.ID)
				if res.VerificationID != "" {
					started++
				}
			}
			if tc.want {
				require.Equal(t, 1, started)
				latest, err := db.Queries().GetLatestRuntimeVerification(ctx, initial.Runtime.ID)
				require.NoError(t, err)
				updated, err := db.Queries().GetRuntimeVersion(ctx, initial.Runtime.ID)
				require.NoError(t, err)
				require.Equal(t, updated.MetadataRevision, latest.MetadataRevision)
			} else {
				require.Zero(t, started)
				_, err := db.Queries().GetLatestRuntimeVerification(ctx, initial.Runtime.ID)
				require.ErrorIs(t, err, pgx.ErrNoRows)
			}
		})
	}
	image := "registry.example.com/test/runtime@sha256:" + strings.Repeat("a", 64)
	manual, err := cat.CreateRuntime(ctx, CreateRuntimeInput{Version: "legacy", Image: image, T3Version: "2.0.0"})
	require.NoError(t, err)
	second, err := cat.CreateRuntime(ctx, CreateRuntimeInput{Version: "2.2.0", Image: image, T3Version: "2.1.0"})
	require.NoError(t, err)
	m := domain.RuntimeManifest{Schema: 1, Version: "2.2.0", T3Version: "2.1.0", T3V2Migrations: []int{1}}
	cat.SetRuntimeInspector(func(context.Context, string) (domain.RuntimeManifest, error) { return m, nil })
	for _, input := range []RegisterRuntimeFromImageInput{
		{Image: image, Manifest: &m},
		{Image: image, VersionOverride: "missing"},
		{Image: image, VersionOverride: "legacy", Manifest: &m},
	} {
		_, err = cat.RegisterRuntimeFromImage(ctx, input)
		require.Error(t, err)
		require.Equal(t, errs.CodeConflict, errs.From(err).Code)
	}
	for _, manifest := range []*domain.RuntimeManifest{&m, nil} {
		result, err := cat.RegisterRuntimeFromImage(ctx, RegisterRuntimeFromImageInput{Image: image, VersionOverride: m.Version, Manifest: manifest})
		require.NoError(t, err)
		require.False(t, result.Created)
		require.Equal(t, second.ID, result.Runtime.ID)
		require.Equal(t, []int{1}, result.Runtime.T3V2Migrations)
	}
	other, err := db.Queries().GetRuntimeVersion(ctx, manual.ID)
	require.NoError(t, err)
	require.False(t, runtimeJSONEvidenceKnown(other.T3V2Migrations))

	shadow, err := cat.CreateRuntime(ctx, CreateRuntimeInput{
		Version: manual.ID, Image: "registry.example.com/test/runtime@sha256:" + strings.Repeat("b", 64), T3Version: "2.0.0",
	})
	require.NoError(t, err)
	resolved, err := db.Queries().GetRuntimeVersion(ctx, manual.ID)
	require.NoError(t, err)
	require.Equal(t, manual.ID, resolved.ID)
	verification, err := verify.StartIfConfigured(ctx, manual.ID, other.MetadataRevision, adminID, false)
	require.NoError(t, err)
	require.NotEmpty(t, verification)
	latest, err := db.Queries().GetLatestRuntimeVerification(ctx, manual.ID)
	require.NoError(t, err)
	require.Equal(t, verification, latest.ID)
	_, err = db.Queries().GetLatestRuntimeVerification(ctx, shadow.ID)
	require.ErrorIs(t, err, pgx.ErrNoRows)
	byAlias, err := verify.StartIfConfigured(ctx, manual.Version, other.MetadataRevision, adminID, false)
	require.NoError(t, err)
	require.Empty(t, byAlias)
}

func TestRuntimeBackfillDelayedAutoVerification(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	_, _, adminID := seedVerificationFixture(t, db)
	ctx := auth.WithIdentity(t.Context(), auth.Identity{UserID: adminID, IsSuperAdmin: true})
	clk := clock.Real{}
	rec := audit.NewRecorder(clk)
	verify := NewRuntimeVerificationService(db, rec, nil, nil)
	for i, enabled := range []bool{false, true} {
		t.Run("successor-auto-"+strconv.FormatBool(enabled), func(t *testing.T) {
			first := NewCatalogService(db, rec, clk)
			second := NewCatalogService(db, rec, clk)
			second.SetRuntimeAutoVerifier(verify.StartIfConfigured)
			image := "registry.example.com/test/runtime@sha256:" + strings.Repeat(strconv.Itoa(i+1), 64)
			m := domain.RuntimeManifest{Schema: 1, Version: "3.0." + strconv.Itoa(i), T3Version: "2.1.0"}
			var next RegisterRuntimeResult
			first.SetRuntimeAutoVerifier(func(ctx context.Context, id string, revision int64, actor string, system bool) (string, error) {
				m.T3V2Migrations = []int{1}
				var err error
				next, err = second.RegisterRuntimeFromImage(ctx, RegisterRuntimeFromImageInput{Image: image, Manifest: &m, AutoVerify: &enabled})
				require.NoError(t, err)
				return verify.StartIfConfigured(ctx, id, revision, actor, system)
			})
			auto := true
			initial, err := first.RegisterRuntimeFromImage(ctx, RegisterRuntimeFromImageInput{Image: image, Manifest: &m, AutoVerify: &auto})
			require.NoError(t, err)
			require.Equal(t, initial.Runtime.ID, next.Runtime.ID)
			assert.Empty(t, initial.VerificationID)
			latest, err := db.Queries().GetLatestRuntimeVerification(ctx, initial.Runtime.ID)
			if enabled {
				require.NoError(t, err)
				require.NotEmpty(t, next.VerificationID)
				assert.Equal(t, next.VerificationID, latest.ID)
			} else {
				assert.ErrorIs(t, err, pgx.ErrNoRows)
			}
		})
	}
}
