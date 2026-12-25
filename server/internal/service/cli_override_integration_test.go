//go:build integration

package service

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestCLIOverrideManagedDeliveryIntegration(t *testing.T) {
	ctx := t.Context()
	db := openRuntimeRegistrationTestStore(t)
	tenant, project, owner := seedVerificationFixture(t, db)
	scope := store.Scope{TenantID: tenant}
	const (
		good      = "90.1.0"
		wrongArch = "90.2.0"
		image     = "90.3.0"
	)
	target := ids.New(ids.Target)
	rt := ids.New(ids.RuntimeVersion)
	instID := ids.New(ids.Instance)
	integrity := "sha512-" + strings.Repeat("A", 86) + "=="
	var inst sqlc.AgentInstance
	var agent sqlc.AgentDefinition
	var goodID string
	require.NoError(t, db.WithTx(ctx, func(q *sqlc.Queries) error {
		if _, err := q.UpdateAgentPackageSettings(ctx, []byte(`{"cli_source":"managed"}`)); err != nil {
			return err
		}
		if _, err := q.CreateRuntimeVersion(ctx, sqlc.CreateRuntimeVersionParams{
			ID: rt, Version: "rt-1.0.0", ImageRef: "example.org/runtime@sha256:" + strings.Repeat("a", 64), T3Version: "1.0.0",
			AgentConstraints: []byte(`{"codex":">=90.0.0 <91.0.0"}`), Features: []string{},
			InstalledClis: memberAgentVersionsJSON(map[string]string{"codex": image}), ManifestSource: domain.RuntimeManifestSourceManual,
		}); err != nil {
			return err
		}
		if _, err := q.UpdateRuntimeVersionStatus(ctx, sqlc.UpdateRuntimeVersionStatusParams{ID: rt, Status: domain.RuntimePublished}); err != nil {
			return err
		}
		var err error
		agent, err = q.GetAgentDefinition(ctx, "codex")
		if err != nil {
			return err
		}
		for _, version := range []string{good, wrongArch, image} {
			pkgs := domain.AgentPackages{NPM: "@openai/codex@" + version, Integrity: integrity}
			status := domain.AgentVersionPublished
			if version == wrongArch {
				pkgs.PlatformPackages = map[string][]domain.PlatformNPMPackage{"linux-x64": {{NPM: "codex-x64@" + version, Integrity: integrity}}}
			}
			if version == image {
				status = domain.AgentVersionBlocked
			}
			raw, err := json.Marshal(pkgs)
			if err != nil {
				return err
			}
			v, err := q.CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{ID: ids.New(ids.AgentVersion), AgentID: agent.ID, Version: version, Packages: raw})
			if err != nil {
				return err
			}
			if version == good {
				goodID = v.ID
			}
			if _, err := q.UpdateAgentVersionStatus(ctx, sqlc.UpdateAgentVersionStatusParams{ID: v.ID, Status: status, Channel: optText("stable")}); err != nil {
				return err
			}
		}
		return nil
	}))
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		if err := q.SetTenantAgentPackagePolicy(ctx, sqlc.SetTenantAgentPackagePolicyParams{ID: tenant, AgentPackagePolicy: []byte(`{"member_version_choice":true}`)}); err != nil {
			return err
		}
		if _, err := q.CreateTarget(ctx, sqlc.CreateTargetParams{
			ID: target, TenantID: tenant, Name: "arm", Type: "docker", Labels: []byte("{}"), MinSandboxLevel: "standard", AccessMode: "agent",
		}); err != nil {
			return err
		}
		if err := q.CreateTargetNode(ctx, sqlc.CreateTargetNodeParams{
			ID: ids.New(ids.Node), TenantID: tenant, TargetID: target, Hostname: "arm", AgentVersion: "test", Arch: "arm64",
		}); err != nil {
			return err
		}
		var err error
		inst, err = q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instID, TenantID: tenant, ProjectID: project, OwnerID: owner, Name: "managed-cli", TargetID: optText(target),
			InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rt, Image: "example.org/runtime:test", SandboxLevel: "standard",
		})
		if err != nil {
			return err
		}
		_, err = q.SetInstanceAgentVersions(ctx, sqlc.SetInstanceAgentVersionsParams{
			TenantID: tenant, ID: instID, AgentVersions: memberAgentVersionsJSON(map[string]string{"codex": wrongArch}),
		})
		return err
	}))
	delivery := NewCLIOverrideDelivery(db, "", slog.New(slog.DiscardHandler))
	cfg := runtimeagent.ConfigRequest{DriverPolicyEnforced: true, DriverPolicies: []adapter.DriverPolicy{{Driver: domain.ProviderDriverCodex}}}
	check := func(want string, count int) {
		t.Helper()
		for range 2 {
			current := cfg
			err := delivery.ApplyInstanceOverridesForConfig(ctx, inst, &current)
			require.NoError(t, err)
			if want == "" {
				assert.Empty(t, current.CLIOverrides)
				assert.Empty(t, current.DriverPolicies)
			} else if assert.Len(t, current.CLIOverrides, 1) {
				assert.Equal(t, want, current.CLIOverrides[0].Version)
				assert.Equal(t, "@openai/codex@"+want, current.CLIOverrides[0].Package.NPM)
				assert.Len(t, current.DriverPolicies, 1)
			}
		}
		require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			row, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenant, ID: instID})
			if err != nil {
				return err
			}
			assert.Equal(t, wrongArch, domain.ParseMemberAgentVersions(row.AgentVersions)["codex"])
			assert.Equal(t, want, domain.ParseMemberAgentVersions(row.ResolvedAgentVersions)["codex"])
			logs, err := q.ListAuditLogsPage(ctx, sqlc.ListAuditLogsPageParams{
				TenantID: optText(tenant), ResourceID: optText(instID), Action: optText("agent_version_changed"), PageLimit: 10,
			})
			assert.Len(t, logs, count)
			return err
		}))
	}
	check(good, 1)
	_, err := db.Queries().UpdateAgentVersionStatus(ctx, sqlc.UpdateAgentVersionStatusParams{ID: goodID, Status: domain.AgentVersionBlocked, BlockedReason: "withdrawn"})
	require.NoError(t, err)
	check("", 2)
	variantRef := "example.org/variant@sha256:" + strings.Repeat("b", 64)
	customRef := "example.org/custom@sha256:" + strings.Repeat("c", 64)
	const variantVersion = "90.4.0"
	variant := sqlc.UpsertRuntimeVersionVariantParams{
		RuntimeVersionID: rt, VariantKey: "codex", Platform: domain.PlatformAMD64, ImageRef: variantRef,
		InstalledClis: memberAgentVersionsJSON(map[string]string{"codex": variantVersion}),
		Features:      []string{domain.RuntimeFeatureProviderHotReload},
	}
	setImage := func(ref, customID, buildID string) {
		t.Helper()
		require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			_, err := q.SetInstanceImage(ctx, sqlc.SetInstanceImageParams{
				TenantID: tenant, ID: instID, RuntimeVersionID: rt, Image: ref,
				CustomImageID: optText(customID), CustomImageBuildID: optText(buildID),
			})
			return err
		}))
	}
	expectedSelection := wrongArch
	checkImage := func(want, reason string) {
		t.Helper()
		current := cfg
		current.PersonalLoginDrivers = []string{domain.ProviderDriverCodex}
		require.NoError(t, delivery.ApplyInstanceOverridesForConfig(ctx, inst, &current))
		assert.Empty(t, current.CLIOverrides)
		assert.Equal(t, want != "", len(current.DriverPolicies) == 1)
		assert.Equal(t, want != "", len(current.PersonalLoginDrivers) == 1)
		require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			row, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenant, ID: instID})
			if err != nil {
				return err
			}
			assert.Equal(t, want, domain.ParseMemberAgentVersions(row.ResolvedAgentVersions)["codex"])
			choice, err := (*AgentPackageDelivery)(nil).versionChoice(ctx, q, row)
			if err != nil {
				return err
			}
			for _, a := range choice.Agents {
				if a.Key == "codex" {
					assert.Equal(t, want, a.Default)
					assert.Equal(t, want, a.Latest)
					assert.Equal(t, expectedSelection, a.Selected)
					assert.Equal(t, reason, a.SelectedInvalidReason)
					if reason == "policy" {
						assert.Empty(t, a.Versions)
					}
					return nil
				}
			}
			t.Error("missing saved choice")
			return nil
		}))
	}
	_, err = db.Queries().UpsertRuntimeVersionVariant(ctx, variant)
	require.NoError(t, err)
	setImage(variantRef, "", "")
	checkImage("", "artifact")
	variant.Platform = domain.PlatformARM64
	_, err = db.Queries().UpsertRuntimeVersionVariant(ctx, variant)
	require.NoError(t, err)
	checkImage(variantVersion, "artifact")
	imageID, buildID := ids.New(ids.CustomImage), ids.New(ids.CustomImageBuild)
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		if _, err := q.CreateCustomImage(ctx, sqlc.CreateCustomImageParams{
			ID: imageID, TenantID: tenant, Key: "cli-test", Name: "cli-test", AllowedProjectIds: []string{project},
		}); err != nil {
			return err
		}
		if _, err := q.CreateCustomImageRevision(ctx, sqlc.CreateCustomImageRevisionParams{
			TenantID: tenant, CustomImageID: imageID, Revision: 1, Spec: []byte(`{"providers":["codex"]}`),
			SpecHash: strings.Repeat("e", 64), ApprovalStatus: domain.ApprovalNotRequired,
		}); err != nil {
			return err
		}
		if _, err := q.CreateCustomImageBuild(ctx, sqlc.CreateCustomImageBuildParams{
			TenantID: tenant, CustomImageID: imageID, ID: buildID, Revision: 1, RuntimeVersionID: rt, Platform: domain.PlatformARM64,
			Trigger: domain.BuildTriggerManual, BaseImageRef: variantRef,
		}); err != nil {
			return err
		}
		if _, err := q.FinishImageBuild(ctx, sqlc.FinishImageBuildParams{
			TenantID: tenant, ID: buildID, Status: domain.BuildBuilt, ImageRef: customRef, Now: ts(time.Now()), Layers: []byte("[]"),
		}); err != nil {
			return err
		}
		_, err := q.SetImageBuildOutcome(ctx, sqlc.SetImageBuildOutcomeParams{
			TenantID: tenant, ID: buildID, Status: domain.BuildSucceeded, VerificationStatus: domain.VerificationSkipped,
		})
		return err
	}))
	setImage(customRef, imageID, buildID)
	checkImage(variantVersion, "artifact")
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		_, err := q.PublishCustomImage(ctx, sqlc.PublishCustomImageParams{
			TenantID: tenant, ID: imageID, Revision: pgtype.Int4{Int32: 1, Valid: true},
		})
		return err
	}))
	setImage(variantRef, "", "")
	checkRollbackBuildRetention(t, db, inst, imageID, buildID, customRef)
	checkPendingBuildRevalidation(t, db, inst, imageID, buildID)
	setImage(customRef, imageID, buildID)
	nextRT, err := db.Queries().CreateRuntimeVersion(ctx, sqlc.CreateRuntimeVersionParams{
		ID: ids.New(ids.RuntimeVersion), Version: "rt-1.1.0", ImageRef: "example.org/runtime@sha256:" + strings.Repeat("f", 64),
		T3Version: "1.1.0", AgentConstraints: []byte(`{"codex":">=91.0.0"}`), Features: []string{domain.RuntimeFeatureProviderHotReload},
		InstalledClis: memberAgentVersionsJSON(map[string]string{"codex": "91.0.0"}), ManifestSource: domain.RuntimeManifestSourceManual,
	})
	require.NoError(t, err)
	_, err = db.Queries().UpdateRuntimeVersionStatus(ctx, sqlc.UpdateRuntimeVersionStatusParams{ID: nextRT.ID, Status: domain.RuntimePublished})
	require.NoError(t, err)
	checkCurrent := func(q *sqlc.Queries, row sqlc.AgentInstance) {
		t.Helper()
		current, err := loadAgentDeliveryRuntime(ctx, q, row, agentRuntimeDesired)
		require.NoError(t, err)
		preview, err := loadAgentDeliveryRuntime(ctx, q, row, agentRuntimePreview)
		require.NoError(t, err)
		assert.Equal(t, current, preview)
		assert.Equal(t, nextRT.Version, preview.version)
		assert.Equal(t, "91.0.0", preview.installedCLIs["codex"])
		assert.NotEmpty(t, preview.platforms)
		assert.Equal(t, nextRT.Features, preview.features)
		choice, err := (*AgentPackageDelivery)(nil).versionChoice(ctx, q, row)
		require.NoError(t, err)
		assert.Equal(t, nextRT.Version, choice.RuntimeVersion)
		_, err = checkAgentVersions(ctx, q, row, map[string]string{"codex": wrongArch}, true)
		assert.ErrorContains(t, err, "does not satisfy the allowed version range")
		ready, err := pendingChangeApplies(ctx, q, row)
		require.NoError(t, err)
		assert.False(t, ready)
	}
	stale := inst
	stale.RuntimeVersionID, stale.Image = nextRT.ID, nextRT.ImageRef
	stale.PendingRuntimeVersionID, stale.LastRuntimeRolloutID = text(rt), ids.New(ids.RuntimeRollout)
	require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: tenant, ReadOnly: true, RepeatableRead: true}, func(q *sqlc.Queries) error {
		choice, err := (*AgentPackageDelivery)(nil).versionChoice(ctx, q, stale)
		require.NoError(t, err)
		assert.Equal(t, nextRT.Version, choice.RuntimeVersion)
		return nil
	}))
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		for _, raw := range [][]byte{nil, domain.MarshalPendingImage("")} {
			stale.PendingImage = raw
			checkCurrent(q, stale)
		}
		stale.LastRuntimeRolloutID = ""
		stale.T3RecordedMigrations = []byte(`[{"id":42}]`)
		checkCurrent(q, stale)
		stale.T3RecordedMigrations = nil
		preview, err := loadAgentDeliveryRuntime(ctx, q, stale, agentRuntimePreview)
		require.NoError(t, err)
		assert.Equal(t, "rt-1.0.0", preview.version)
		assert.Equal(t, image, preview.installedCLIs["codex"])
		ready, err := pendingChangeApplies(ctx, q, stale)
		require.NoError(t, err)
		assert.True(t, ready)
		allowed, err := checkAgentVersions(ctx, q, stale, map[string]string{"codex": wrongArch}, true)
		require.NoError(t, err)
		assert.Equal(t, wrongArch, allowed["codex"])
		return nil
	}))
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		_, err := q.UpdateRuntimeVersionStatus(ctx, sqlc.UpdateRuntimeVersionStatusParams{ID: nextRT.ID, Status: domain.RuntimeBlocked})
		require.NoError(t, err)
		row, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenant, ID: instID})
		require.NoError(t, err)
		row.PendingRuntimeVersionID = text(nextRT.ID)
		row.PendingImage, err = json.Marshal(domain.PendingImage{CustomImageID: &imageID, WhenIdle: true})
		require.NoError(t, err)
		ready, err := pendingChangeApplies(ctx, q, row)
		require.NoError(t, err)
		assert.True(t, ready)
		applied, state, err := lifecycle.ApplyPending(ctx, q, row)
		require.NoError(t, err)
		require.True(t, state.Applied)
		require.Equal(t, rt, applied.RuntimeVersionID)
		require.Equal(t, buildID, applied.CustomImageBuildID.String)
		_, err = q.UpdateRuntimeVersionStatus(ctx, sqlc.UpdateRuntimeVersionStatusParams{ID: nextRT.ID, Status: domain.RuntimePublished})
		return err
	}))
	checkRollback := func(q *sqlc.Queries) {
		t.Helper()
		rollout, err := q.CreateRuntimeRollout(ctx, sqlc.CreateRuntimeRolloutParams{
			ID: ids.New(ids.RuntimeRollout), RuntimeVersionID: nextRT.ID, Strategy: "on_next_start",
			CanaryPercent: 100, FailureThresholdPercent: 20, CreatedBy: owner, MetadataRevision: nextRT.MetadataRevision,
		})
		require.NoError(t, err)
		_, err = q.StartRuntimeRolloutRollback(ctx, sqlc.StartRuntimeRolloutRollbackParams{
			ID: rollout.ID, RolledBackBy: text(owner), RollbackSummary: []byte("{}"),
		})
		require.NoError(t, err)
		row, err := q.SetRolloutPendingRuntime(ctx, sqlc.SetRolloutPendingRuntimeParams{
			TenantID: tenant, ID: instID, RuntimeVersionID: text(rt), RolloutID: rollout.ID,
		})
		require.NoError(t, err)
		require.NoError(t, q.TrackRuntimeRolloutInstanceWithSnapshot(ctx, sqlc.TrackRuntimeRolloutInstanceWithSnapshotParams{
			TenantID: tenant, RolloutID: rollout.ID, InstanceID: instID, Status: "applied",
			PreviousRuntimeVersionID: text(rt), PreviousImage: customRef, PreviousCustomImageID: text(imageID),
			PreviousCustomImageBuildID: text(buildID), AppliedMutationSeq: row.RuntimeVersionMutationSeq,
		}))
		require.NoError(t, q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
			TenantID: tenant, RolloutID: rollout.ID, InstanceID: instID, RollbackState: domain.RuntimeRolloutRollbackStateRollingBack,
		}))
		stale := row
		stale.RuntimeVersionMutationSeq++
		wrongPin := row
		wrongPin.PendingImage, err = json.Marshal(domain.PendingImage{CustomImageID: &imageID, CustomImageBuildID: ids.New(ids.CustomImageBuild)})
		require.NoError(t, err)
		for _, invalid := range []sqlc.AgentInstance{stale, wrongPin} {
			checkCurrent(q, invalid)
			effective, _, err := lifecycle.EffectiveEnsureInstance(ctx, q, invalid)
			require.NoError(t, err)
			assert.Equal(t, nextRT.ImageRef, effective.Image)
			_, state, err := lifecycle.ApplyPending(ctx, q, invalid)
			require.NoError(t, err)
			assert.True(t, state.Waiting)
		}
		preview, err := loadAgentDeliveryRuntime(ctx, q, row, agentRuntimePreview)
		require.NoError(t, err)
		assert.Equal(t, variantVersion, preview.installedCLIs["codex"])
		ready, err := pendingChangeApplies(ctx, q, row)
		require.NoError(t, err)
		assert.True(t, ready)
		assert.Equal(t, variant.Features, preview.features)
		effective, _, err := lifecycle.EffectiveEnsureInstance(ctx, q, row)
		require.NoError(t, err)
		assert.Equal(t, customRef, effective.Image)
		applied, state, err := lifecycle.ApplyPending(ctx, q, row)
		require.NoError(t, err)
		assert.True(t, state.Applied)
		assert.Equal(t, buildID, applied.CustomImageBuildID.String)
	}
	checkRetained := func() {
		t.Helper()
		require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			for _, pin := range []string{"", buildID} {
				raw, err := json.Marshal(domain.PendingImage{CustomImageID: &imageID, CustomImageBuildID: pin})
				require.NoError(t, err)
				row, err := q.SetPendingImage(ctx, sqlc.SetPendingImageParams{TenantID: tenant, ID: instID, PendingImage: raw})
				require.NoError(t, err)
				before, err := loadAgentDeliveryRuntime(ctx, q, row, agentRuntimePreview)
				require.NoError(t, err)
				applied, state, err := lifecycle.ApplyPending(ctx, q, row)
				require.NoError(t, err)
				require.True(t, state.Applied)
				require.Equal(t, buildID, applied.CustomImageBuildID.String)
				after, err := loadAgentDeliveryRuntime(ctx, q, applied, agentRuntimeDesired)
				require.NoError(t, err)
				require.Equal(t, variantVersion, after.installedCLIs["codex"])
				assert.Equal(t, after.installedCLIs, before.installedCLIs)
				assert.Equal(t, variant.Features, before.features)
				row.CustomImageID, row.CustomImageBuildID = pgtype.Text{}, pgtype.Text{}
				noBinding, err := loadAgentDeliveryRuntime(ctx, q, row, agentRuntimePreview)
				require.NoError(t, err)
				assert.Empty(t, noBinding.installedCLIs)
				assert.Empty(t, noBinding.features)
				_, err = q.SetInstanceImage(ctx, sqlc.SetInstanceImageParams{TenantID: tenant, ID: instID, RuntimeVersionID: nextRT.ID, Image: nextRT.ImageRef})
				require.NoError(t, err)
				row, err = q.SetPendingImage(ctx, sqlc.SetPendingImageParams{TenantID: tenant, ID: instID, PendingImage: raw})
				require.NoError(t, err)
				row, err = q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{TenantID: tenant, ID: instID, RuntimeVersionID: text(rt)})
				require.NoError(t, err)
				checkCurrent(q, row)
				effective, _, err := lifecycle.EffectiveEnsureInstance(ctx, q, row)
				require.NoError(t, err)
				assert.Equal(t, nextRT.ImageRef, effective.Image)
				unchanged, state, err := lifecycle.ApplyPending(ctx, q, row)
				require.NoError(t, err)
				assert.True(t, state.Waiting)
				assert.Equal(t, nextRT.ImageRef, unchanged.Image)
				if pin != "" {
					checkRollback(q)
					continue
				}
				_, err = q.SetInstanceImage(ctx, sqlc.SetInstanceImageParams{
					TenantID: tenant, ID: instID, RuntimeVersionID: rt, Image: customRef, CustomImageID: text(imageID), CustomImageBuildID: text(buildID),
				})
				require.NoError(t, err)
			}
			row, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenant, ID: instID})
			require.NoError(t, err)
			row.SandboxRuntimeVersionID = text(rt)
			standard, err := q.GetRuntimeVersionByID(ctx, rt)
			require.NoError(t, err)
			row.SandboxImage = text(standard.ImageRef)
			running, err := loadAgentDeliveryRuntime(ctx, q, row, agentRuntimeRunning)
			require.NoError(t, err)
			assert.Equal(t, image, running.installedCLIs["codex"])
			assert.Empty(t, running.features)

			row.SandboxImage = text(customRef)
			row.Image = "example.org/other@sha256:" + strings.Repeat("d", 64)
			for _, desired := range []string{ids.New(ids.CustomImageBuild), ""} {
				row.CustomImageBuildID = optText(desired)
				if desired == "" {
					row.CustomImageID = pgtype.Text{}
				}
				running, err := loadAgentDeliveryRuntime(ctx, q, row, agentRuntimeRunning)
				require.NoError(t, err)
				assert.Equal(t, variantVersion, running.installedCLIs["codex"])
				assert.Equal(t, variant.Features, running.features)
				rv, _, err := agentRuntimeMetadata(ctx, q, row, agentRuntimeRunning)
				require.NoError(t, err)
				assert.True(t, policyInstalledCLIs(rv, nil)["codex"])
			}
			return nil
		}))
	}
	for _, allowed := range [][]string{{ids.New(ids.Project)}, {project}} {
		require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			_, err := q.UpdateCustomImage(ctx, sqlc.UpdateCustomImageParams{
				TenantID: tenant, ID: imageID, AllowedProjectIds: allowed,
			})
			return err
		}))
		checkImage(variantVersion, "artifact")
		if allowed[0] != project {
			checkRetained()
		}
	}
	setImage(variantRef, imageID, buildID)
	checkImage("", "artifact")
	require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: tenant, ReadOnly: true}, func(q *sqlc.Queries) error {
		row, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenant, ID: instID})
		if err != nil {
			return err
		}
		for _, tc := range []struct {
			pending domain.PendingImage
			project string
			want    string
		}{
			{domain.PendingImage{CustomImageID: &imageID, CustomImageBuildID: buildID}, project, variantVersion},
			{domain.PendingImage{CustomImageID: &imageID, CustomImageBuildID: buildID}, ids.New(ids.Project), ""},
			{domain.PendingImage{CustomImageID: &imageID, CustomImageBuildID: ids.New(ids.CustomImageBuild)}, project, ""},
			{domain.PendingImage{}, project, ""},
		} {
			row.ProjectID = tc.project
			row.PendingImage, err = json.Marshal(tc.pending)
			if err != nil {
				return err
			}
			choice, err := (*AgentPackageDelivery)(nil).versionChoice(ctx, q, row)
			if err != nil {
				return err
			}
			var actual *AgentVersionChoiceAgent
			for i := range choice.Agents {
				if choice.Agents[i].Key == "codex" {
					actual = &choice.Agents[i]
				}
			}
			if assert.NotNil(t, actual) {
				assert.Equal(t, tc.want, actual.Default)
			}
		}
		return nil
	}))
	setImage(customRef, imageID, buildID)
	checkImage(variantVersion, "artifact")
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		_, err := q.DeprecateCustomImage(ctx, sqlc.DeprecateCustomImageParams{TenantID: tenant, ID: imageID})
		return err
	}))
	checkImage(variantVersion, "artifact")
	checkRetained()
	addOverride := func(version string) {
		t.Helper()
		raw, err := json.Marshal(domain.AgentPackages{NPM: "@openai/codex@" + version, Integrity: integrity})
		require.NoError(t, err)
		_, err = db.Queries().CreateRuntimeCLIOverride(ctx, sqlc.CreateRuntimeCLIOverrideParams{
			ID: ids.New(ids.CLIOverride), Driver: domain.ProviderDriverCodex, Version: version, Packages: raw,
		})
		require.NoError(t, err)
	}
	addOverride(image)
	checkImage(variantVersion, "artifact")
	const selectedBuild = "90.4.0+aaa"
	var pinnedID string
	for _, version := range []string{selectedBuild, "90.4.0+bbb"} {
		row, err := db.Queries().CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{
			ID: ids.New(ids.AgentVersion), AgentID: agent.ID, Version: version, Packages: []byte("{}"),
		})
		require.NoError(t, err)
		if version == selectedBuild {
			pinnedID = row.ID
		}
		_, err = db.Queries().UpdateAgentVersionStatus(ctx, sqlc.UpdateAgentVersionStatusParams{ID: row.ID, Status: domain.AgentVersionPublished, Channel: optText("stable")})
		require.NoError(t, err)
	}
	variant.InstalledClis = memberAgentVersionsJSON(map[string]string{"codex": selectedBuild})
	_, err = db.Queries().UpsertRuntimeVersionVariant(ctx, variant)
	require.NoError(t, err)
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		_, err := q.UpsertTenantAgent(ctx, sqlc.UpsertTenantAgentParams{
			TenantID: tenant, AgentID: agent.ID, Enabled: true, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeKeep, PinnedVersionID: optText(pinnedID),
		})
		return err
	}))
	svc := NewInstanceService(db, audit.NewRecorder(clock.Real{}), clock.Real{}, nil, ConnectOptions{})
	caller := t3HumanCtx(owner, false, tenant, "tenant_admin")
	_, err = svc.SetAgentVersions(caller, instID, map[string]string{"codex": selectedBuild}, nil)
	require.NoError(t, err)
	_, err = svc.SetAgentVersions(caller, instID, map[string]string{"codex": "90.4.0+bbb"}, nil)
	require.Error(t, err)
	expectedSelection = selectedBuild
	fromImage := cfg
	require.NoError(t, delivery.ApplyInstanceOverridesForConfig(ctx, inst, &fromImage))
	require.Empty(t, fromImage.CLIOverrides)
	require.Len(t, fromImage.DriverPolicies, 1)
	choice, err := svc.AgentVersionChoice(caller, instID)
	require.NoError(t, err)
	found := false
	for _, a := range choice.Agents {
		if a.Key != "codex" {
			continue
		}
		found = true
		require.Equal(t, selectedBuild, a.Selected)
		require.Equal(t, selectedBuild, a.Resolved)
		require.Equal(t, selectedBuild, a.Default)
		require.Empty(t, a.SelectedInvalidReason)
		require.Len(t, a.Versions, 1)
		require.Equal(t, selectedBuild, a.Versions[0].Version)
		require.True(t, a.Versions[0].Ready)
		require.Empty(t, a.Installed)
	}
	require.True(t, found)
	addOverride("90.5.0")
	current := cfg
	require.NoError(t, delivery.ApplyInstanceOverridesForConfig(ctx, inst, &current))
	if assert.Len(t, current.CLIOverrides, 1) {
		assert.Equal(t, "90.5.0", current.CLIOverrides[0].Version)
	}
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		_, err := q.UpsertTenantProvider(ctx, sqlc.UpsertTenantProviderParams{
			TenantID: tenant, Driver: domain.ProviderDriverCodex, Enabled: false, ConfigOverrides: []byte("{}"),
		})
		return err
	}))
	checkImage("", "policy")
	setImage(variantRef, "", "")
	checkImage("", "policy")
	setImage(customRef, imageID, buildID)
	checkPauseDuringPendingApply(t, db, inst, imageID, nextRT)
}

func checkPauseDuringPendingApply(t *testing.T, db *store.Store, inst sqlc.AgentInstance, imageID string, next sqlc.RuntimeVersion) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	scope := store.Scope{TenantID: inst.TenantID}
	rolloutID, buildID := ids.New(ids.RuntimeRollout), ids.New(ids.CustomImageBuild)
	require.NoError(t, db.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO custom_image_builds
			(id,tenant_id,custom_image_id,revision,runtime_version_id,platform,trigger,status,image_ref,base_image_ref,verification_status,verification_exempt,finished_at)
			VALUES ($1,$2,$3,1,$4,'linux/arm64','manual','succeeded',$5,$6,'skipped',true,now())`,
			buildID, inst.TenantID, imageID, next.ID, "example.org/custom@sha256:"+strings.Repeat("9", 64), next.ImageRef)
		require.NoError(t, err)
		require.NoError(t, q.ClearDefaultRuntimeVersion(ctx))
		target, err := q.SetDefaultRuntimeVersion(ctx, next.ID)
		require.NoError(t, err)
		_, err = q.CreateRuntimeRollout(ctx, sqlc.CreateRuntimeRolloutParams{
			ID: rolloutID, RuntimeVersionID: next.ID, Strategy: "on_next_start", CanaryPercent: 100,
			FailureThresholdPercent: 20, CreatedBy: inst.OwnerID, MetadataRevision: target.MetadataRevision,
		})
		require.NoError(t, err)
		row, err := q.SetRolloutPendingRuntime(ctx, sqlc.SetRolloutPendingRuntimeParams{
			TenantID: inst.TenantID, ID: inst.ID, RuntimeVersionID: text(next.ID), RolloutID: rolloutID,
		})
		require.NoError(t, err)
		require.NoError(t, q.TrackRuntimeRolloutInstanceWithSnapshot(ctx, sqlc.TrackRuntimeRolloutInstanceWithSnapshotParams{
			TenantID: inst.TenantID, InstanceID: inst.ID, RolloutID: rolloutID, Status: "pending",
			PreviousRuntimeVersionID: text(inst.RuntimeVersionID), PreviousCustomImageID: row.CustomImageID,
			PreviousCustomImageBuildID: row.CustomImageBuildID, PreviousImage: row.Image, AppliedMutationSeq: row.RuntimeVersionMutationSeq,
		}))
		effective, ready, err := lifecycle.PreviewPending(ctx, q, row)
		require.NoError(t, err)
		require.True(t, ready)
		require.Equal(t, buildID, effective.CustomImageBuildID.String)
		return nil
	}))
	checkPendingWait(ctx, t, db, inst, buildID, func(q *sqlc.Queries, _ pgx.Tx) error {
		_, err := q.ChangeRuntimeRollout(ctx, sqlc.ChangeRuntimeRolloutParams{ID: rolloutID, Status: "paused", PauseReason: "manual", CanaryPercent: 100})
		return err
	})
	apply := func(wantReady, wantApplied bool) {
		t.Helper()
		require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			row, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
			require.NoError(t, err)
			require.Equal(t, inst.RuntimeVersionID, row.RuntimeVersionID)
			require.Equal(t, next.ID, row.PendingRuntimeVersionID.String)
			ready, err := pendingChangeApplies(ctx, q, row)
			require.NoError(t, err)
			require.Equal(t, wantReady, ready)
			choice, err := (*AgentPackageDelivery)(nil).versionChoice(ctx, q, row)
			require.NoError(t, err)
			_, err = checkAgentVersions(ctx, q, row, map[string]string{"codex": "90.4.0+aaa"}, true)
			if wantReady {
				require.Equal(t, next.Version, choice.RuntimeVersion)
				require.ErrorContains(t, err, "does not satisfy the allowed version range")
			} else {
				require.Equal(t, "rt-1.0.0", choice.RuntimeVersion)
				require.NoError(t, err)
			}
			cur, result, err := lifecycle.ApplyPending(ctx, q, row)
			require.NoError(t, err)
			require.Equal(t, wantApplied, result.Applied)
			require.Equal(t, !wantApplied, result.Waiting)
			if wantApplied {
				require.Equal(t, next.ID, cur.RuntimeVersionID)
				require.Equal(t, buildID, cur.CustomImageBuildID.String)
				require.False(t, cur.PendingRuntimeVersionID.Valid)
			}
			return nil
		}))
	}
	apply(false, false)
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		_, err := q.MarkImageInstancesForRevision(ctx, sqlc.MarkImageInstancesForRevisionParams{TenantID: inst.TenantID, CustomImageID: text(imageID), WhenIdle: true})
		return err
	}))
	apply(false, false)
	_, err := db.Queries().ChangeRuntimeRollout(ctx, sqlc.ChangeRuntimeRolloutParams{ID: rolloutID, Status: "active", CanaryPercent: 100})
	require.NoError(t, err)
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		_, err := q.LockRuntimeRollout(ctx, rolloutID)
		require.NoError(t, err)
		apply(true, false)
		return nil
	}))
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		_, err := q.ChangeRuntimeRollout(ctx, sqlc.ChangeRuntimeRolloutParams{ID: rolloutID, Status: "cancelled", CanaryPercent: 100})
		require.NoError(t, err)
		apply(true, false)
		return nil
	}))
	apply(true, true)
}

func checkPendingWait(ctx context.Context, t *testing.T, db *store.Store, inst sqlc.AgentInstance, buildID string, invalidate func(*sqlc.Queries, pgx.Tx) error) {
	t.Helper()
	scope := store.Scope{TenantID: inst.TenantID}
	done := make(chan error, 1)
	var result lifecycle.PendingResult
	require.NoError(t, db.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		_, err := q.GetCustomImageBuildForUpdate(ctx, sqlc.GetCustomImageBuildForUpdateParams{TenantID: inst.TenantID, ID: buildID})
		require.NoError(t, err)
		go func() {
			done <- db.WithScope(ctx, scope, func(writer *sqlc.Queries) error {
				cur, err := writer.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
				if err != nil {
					return err
				}
				_, result, err = lifecycle.ApplyPending(ctx, writer, cur)
				return err
			})
		}()
		waitForImageBuildLock(ctx, t, tx, done)
		return invalidate(q, tx)
	}))
	require.NoError(t, <-done)
	require.True(t, result.Waiting)
	require.False(t, result.Applied)
}

func checkPendingBuildRevalidation(t *testing.T, db *store.Store, inst sqlc.AgentInstance, imageID, buildID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	scope := store.Scope{TenantID: inst.TenantID}
	for _, change := range []string{"verification", "project"} {
		require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			_, err := q.SetPendingImage(ctx, sqlc.SetPendingImageParams{
				TenantID: inst.TenantID, ID: inst.ID, PendingImage: domain.MarshalPendingImage(imageID),
			})
			return err
		}))
		checkPendingWait(ctx, t, db, inst, buildID, func(q *sqlc.Queries, tx pgx.Tx) error {
			if change == "verification" {
				_, err := tx.Exec(ctx, `UPDATE custom_image_builds SET verification_status='failed' WHERE tenant_id=$1 AND id=$2`, inst.TenantID, buildID)
				return err
			}
			_, err := q.UpdateCustomImage(ctx, sqlc.UpdateCustomImageParams{TenantID: inst.TenantID, ID: imageID, AllowedProjectIds: []string{ids.New(ids.Project)}})
			return err
		})
		require.NoError(t, db.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
			cur, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
			require.NoError(t, err)
			assert.False(t, cur.CustomImageBuildID.Valid, change)
			assert.NotEmpty(t, cur.PendingImage, change)
			if change == "verification" {
				_, err = tx.Exec(ctx, `UPDATE custom_image_builds SET verification_status='skipped' WHERE tenant_id=$1 AND id=$2`, inst.TenantID, buildID)
			} else {
				_, err = q.UpdateCustomImage(ctx, sqlc.UpdateCustomImageParams{TenantID: inst.TenantID, ID: imageID, AllowedProjectIds: []string{inst.ProjectID}})
			}
			return err
		}))
	}
}

func checkRollbackBuildRetention(t *testing.T, db *store.Store, inst sqlc.AgentInstance, imageID, buildID, imageRef string) {
	t.Helper()
	ctx := t.Context()
	scope := store.Scope{TenantID: inst.TenantID}
	require.NoError(t, db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE custom_image_builds SET unreferenced_since=now()-interval '8 days' WHERE tenant_id=$1 AND id=$2`, inst.TenantID, buildID)
		return err
	}))
	registry := &RegistryService{store: db, audit: audit.NewRecorder(clock.Real{})}
	candidate := sqlc.ListPrunableImageBuildsRow{TenantID: inst.TenantID, ID: buildID, CustomImageID: imageID, ImageRef: imageRef}
	done := make(chan error, 1)
	require.NoError(t, db.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		usable, err := rollbackCustomBuildUsable(ctx, q, inst, sqlc.RuntimeRolloutInstance{
			PreviousCustomImageID: text(imageID), PreviousCustomImageBuildID: text(buildID), PreviousImage: imageRef,
		}, inst.RuntimeVersionID)
		require.NoError(t, err)
		require.True(t, usable)
		go func() {
			done <- registry.pruneBuild(ctx, candidate, ts(time.Now().Add(-7*24*time.Hour)))
		}()
		waitForImageBuildLock(ctx, t, tx, done)
		raw, err := json.Marshal(domain.PendingImage{CustomImageID: &imageID, CustomImageBuildID: buildID})
		require.NoError(t, err)
		_, err = q.SetPendingImage(ctx, sqlc.SetPendingImageParams{TenantID: inst.TenantID, ID: inst.ID, PendingImage: raw})
		return err
	}))
	require.NoError(t, <-done)
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		build, err := q.GetUsableCustomImageBuild(ctx, sqlc.GetUsableCustomImageBuildParams{TenantID: inst.TenantID, ID: buildID})
		require.NoError(t, err)
		require.Equal(t, domain.BuildSucceeded, build.Status)
		return nil
	}))
}

func TestRuntimeCLIOverridesIntegration(t *testing.T) {
	ctx := t.Context()
	db := openRuntimeRegistrationTestStore(t)
	rec := audit.NewRecorder(clock.Real{})
	cat := NewCatalogService(db, rec, clock.Real{})
	delivery := NewCLIOverrideDelivery(db, "https://registry.npmjs.org/", slog.New(slog.NewTextHandler(io.Discard, nil)))

	adminID := ids.New(ids.User)
	memberID := ids.New(ids.User)
	require.NoError(t, db.WithTx(ctx, func(q *sqlc.Queries) error {
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{
			ID: adminID, Email: "cli-override-admin@example.com", Name: "Admin", IsSuperAdmin: true,
		}); err != nil {
			return err
		}
		_, err := q.CreateUser(ctx, sqlc.CreateUserParams{
			ID: memberID, Email: "cli-override-member@example.com", Name: "Member", IsSuperAdmin: false,
		})
		return err
	}))
	adminCtx := auth.WithIdentity(ctx, auth.Identity{UserID: adminID, IsSuperAdmin: true})
	memberCtx := auth.WithIdentity(ctx, auth.Identity{UserID: memberID, IsSuperAdmin: false})

	integrity := "sha512-" + strings.Repeat("B", 86) + "=="
	sha := strings.Repeat("b", 64)

	_, err := cat.CreateRuntimeCLIOverride(memberCtx, CreateRuntimeCLIOverrideInput{
		Driver:   domain.ProviderDriverOpenCode,
		Version:  "2.4.7",
		Packages: domain.AgentPackages{NPM: "@opencode/cli@2.4.7", Integrity: integrity},
	})
	var permErr *errs.Error
	require.ErrorAs(t, err, &permErr)
	assert.Equal(t, errs.CodePermissionDenied, permErr.Code)

	oc1, err := cat.CreateRuntimeCLIOverride(adminCtx, CreateRuntimeCLIOverrideInput{
		Driver:   domain.ProviderDriverOpenCode,
		Version:  "2.4.7",
		Packages: domain.AgentPackages{NPM: "@opencode/cli@2.4.7", Integrity: integrity},
	})
	require.NoError(t, err)
	assert.Equal(t, domain.CLIOverrideStatusPublished, oc1.Status)
	assert.Equal(t, "opencode", oc1.Key)
	assert.Equal(t, "opencode", oc1.Bin)
	assert.Equal(t, adminID, oc1.CreatedBy)

	_, err = cat.CreateRuntimeCLIOverride(adminCtx, CreateRuntimeCLIOverrideInput{
		Driver:   domain.ProviderDriverOpenCode,
		Version:  "2.4.7",
		Packages: domain.AgentPackages{NPM: "@opencode/cli@2.4.7", Integrity: integrity},
	})
	var conflictErr *errs.Error
	require.ErrorAs(t, err, &conflictErr)
	assert.Equal(t, errs.CodeConflict, conflictErr.Code)

	oc2, err := cat.CreateRuntimeCLIOverride(adminCtx, CreateRuntimeCLIOverrideInput{
		Driver:   domain.ProviderDriverOpenCode,
		Version:  "2.4.8",
		Packages: domain.AgentPackages{NPM: "@opencode/cli@2.4.8", Integrity: integrity},
	})
	require.NoError(t, err)

	agy, err := cat.CreateRuntimeCLIOverride(adminCtx, CreateRuntimeCLIOverrideInput{
		Driver:  domain.ProviderDriverAntigravity,
		Version: "1.5.27",
		Packages: domain.AgentPackages{Binary: map[string]domain.BinaryPackage{
			"linux-x64": {URL: "https://storage.googleapis.com/antigravity-public/agy.tar.gz", SHA256: sha, Command: "bin/agy"},
		}},
	})
	require.NoError(t, err)
	assert.Equal(t, "antigravity", agy.Key)
	assert.Equal(t, "agy", agy.Bin)

	inst := sqlc.AgentInstance{ID: "ins_cli_override_test"}
	req := runtimeagent.ConfigRequest{
		DriverPolicyEnforced: true,
		DriverPolicies:       []adapter.DriverPolicy{{Driver: domain.ProviderDriverOpenCode}},
	}
	err = delivery.ApplyInstanceOverridesForConfig(ctx, inst, &req)
	ovs := req.CLIOverrides
	require.NoError(t, err)
	require.Len(t, ovs, 1)
	assert.Equal(t, "opencode", ovs[0].Key)
	assert.Equal(t, "2.4.8", ovs[0].Version)
	assert.Equal(t, "https://registry.npmjs.org/", ovs[0].Package.Registry)

	blocked, err := cat.BlockRuntimeCLIOverride(adminCtx, oc2.ID, "regression in 2.4.8")
	require.NoError(t, err)
	assert.Equal(t, domain.CLIOverrideStatusBlocked, blocked.Status)
	assert.Equal(t, "regression in 2.4.8", blocked.BlockedReason)

	req = runtimeagent.ConfigRequest{
		DriverPolicyEnforced: true,
		DriverPolicies:       []adapter.DriverPolicy{{Driver: domain.ProviderDriverOpenCode}},
	}
	err = delivery.ApplyInstanceOverridesForConfig(ctx, inst, &req)
	ovs = req.CLIOverrides
	require.NoError(t, err)
	assert.Empty(t, ovs)

	require.NoError(t, cat.DeleteRuntimeCLIOverride(adminCtx, oc2.ID))
	req = runtimeagent.ConfigRequest{
		DriverPolicyEnforced: true,
		DriverPolicies:       []adapter.DriverPolicy{{Driver: domain.ProviderDriverOpenCode}},
	}
	err = delivery.ApplyInstanceOverridesForConfig(ctx, inst, &req)
	ovs = req.CLIOverrides
	require.NoError(t, err)
	require.Len(t, ovs, 1)
	assert.Equal(t, "2.4.7", ovs[0].Version)

	require.NoError(t, cat.DeleteRuntimeCLIOverride(adminCtx, oc1.ID))
	req = runtimeagent.ConfigRequest{
		DriverPolicyEnforced: true,
		DriverPolicies:       []adapter.DriverPolicy{{Driver: domain.ProviderDriverOpenCode}},
	}
	err = delivery.ApplyInstanceOverridesForConfig(ctx, inst, &req)
	ovs = req.CLIOverrides
	require.NoError(t, err)
	assert.Empty(t, ovs)

	req = runtimeagent.ConfigRequest{}
	err = delivery.ApplyInstanceOverridesForConfig(ctx, inst, &req)
	ovs = req.CLIOverrides
	require.NoError(t, err)
	require.Len(t, ovs, 1)
	assert.Equal(t, "antigravity", ovs[0].Key)

	egressSvc := &EgressService{store: db, npmRegistry: "https://registry.npmjs.org/"}
	tenantID, _, _ := seedVerificationFixture(t, db)
	var presetView EgressPresetView
	require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		return egressSvc.agentPackageDomains(ctx, q, tenantID, &presetView)
	}))
	assert.Contains(t, presetView.Domains, "storage.googleapis.com")

	list, err := cat.ListRuntimeCLIOverrides(adminCtx)
	require.NoError(t, err)
	assert.Len(t, list, 1)
}

type aliasArtifactObjects struct{ ArtifactObjects }

func (aliasArtifactObjects) PresignGet(_ context.Context, _ objectstore.Scope, key string) (*url.URL, error) {
	return &url.URL{Scheme: "https", Host: "objects.invalid", Path: "/" + key}, nil
}

func TestAgentPackageBlockedAliasDelivery(t *testing.T) {
	for _, inventory := range []string{"{}", `{"codex":"90.1.0+aaa"}`} {
		t.Run(inventory, func(t *testing.T) {
			checkBlockedAliasDelivery(t, inventory)
		})
	}
}

func checkBlockedAliasDelivery(t *testing.T, inventory string) {
	ctx := t.Context()
	db := openRuntimeRegistrationTestStore(t)
	tenant, project, owner := seedVerificationFixture(t, db)
	scope := store.Scope{TenantID: tenant}
	const version = "90.1.0+aaa"
	image := "example.org/runtime@sha256:" + strings.Repeat("a", 64)
	q := db.Queries()
	rt, err := q.CreateRuntimeVersion(ctx, sqlc.CreateRuntimeVersionParams{
		ID: ids.New(ids.RuntimeVersion), Version: "rt-1.0.0", ImageRef: image, T3Version: "1.0.0",
		AgentConstraints: []byte(`{"codex":">=90.0.0 <91.0.0"}`), Features: []string{domain.RuntimeFeatureAgentPackages},
		InstalledClis: []byte(inventory), ManifestSource: domain.RuntimeManifestSourceManual,
	})
	require.NoError(t, err)
	agent, err := q.GetAgentDefinition(ctx, "codex")
	require.NoError(t, err)
	publish := func(version, digest string) sqlc.AgentVersion {
		t.Helper()
		raw, err := json.Marshal(domain.AgentPackages{NPM: "@openai/codex@" + version, Integrity: "sha512-" + strings.Repeat("A", 86) + "=="})
		require.NoError(t, err)
		v, err := q.CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{ID: ids.New(ids.AgentVersion), AgentID: agent.ID, Version: version, Packages: raw})
		require.NoError(t, err)
		v, err = q.UpdateAgentVersionStatus(ctx, sqlc.UpdateAgentVersionStatusParams{ID: v.ID, Status: domain.AgentVersionPublished, Channel: optText("stable")})
		require.NoError(t, err)
		for _, platform := range []string{"linux-arm64", "linux-x64"} {
			_, err = q.UpsertUploadedAgentArtifact(ctx, sqlc.UpsertUploadedAgentArtifactParams{
				ID: ids.New(ids.AgentArtifact), AgentVersionID: v.ID, Platform: platform, Sha256: strings.Repeat(digest, 64), SizeBytes: 42, Entry: "codex",
			})
			require.NoError(t, err)
		}

		return v
	}
	v := publish(version, "a")
	var inst sqlc.AgentInstance
	choice := map[string]string{"codex": version}
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		if err := q.SetTenantAgentPackagePolicy(ctx, sqlc.SetTenantAgentPackagePolicyParams{ID: tenant, AgentPackagePolicy: []byte(`{"member_version_choice":true}`)}); err != nil {
			return err
		}
		if _, err := q.UpsertTenantAgent(ctx, sqlc.UpsertTenantAgentParams{
			TenantID: tenant, AgentID: agent.ID, Enabled: true, Channel: "stable",
			UpgradePolicy: domain.TenantAgentUpgradeKeep, PinnedVersionID: optText(v.ID),
		}); err != nil {
			return err
		}
		var err error
		inst, err = q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: ids.New(ids.Instance), TenantID: tenant, ProjectID: project, OwnerID: owner, Name: "alias",
			InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rt.ID, Image: image, SandboxLevel: "standard",
		})
		return err
	}))
	logger := slog.New(slog.DiscardHandler)
	managed := NewCLIOverrideDelivery(db, "", logger)
	packages := NewAgentPackageDelivery(db, aliasArtifactObjects{}, func(context.Context, sqlc.AgentInstance) string { return "docker" }, logger)
	checkDelivery := func(t *testing.T, source, want string, hasSelection bool) {
		t.Helper()
		if source == "managed" {
			cfg := runtimeagent.ConfigRequest{DriverPolicyEnforced: true, DriverPolicies: []adapter.DriverPolicy{{Driver: domain.ProviderDriverCodex}}}
			require.NoError(t, managed.ApplyInstanceOverridesForConfig(ctx, inst, &cfg))
			if want == "" {
				assert.Empty(t, cfg.CLIOverrides)
				assert.Empty(t, cfg.DriverPolicies)
			} else if inventory != "{}" && want == version {
				assert.Empty(t, cfg.CLIOverrides)
				assert.Len(t, cfg.DriverPolicies, 1)
			} else if assert.Len(t, cfg.CLIOverrides, 1) {
				assert.Equal(t, want, cfg.CLIOverrides[0].Version)
				assert.Equal(t, "@openai/codex@"+want, cfg.CLIOverrides[0].Package.NPM)
			}
			return
		}
		ensure, _ := packages.EnsurePackages(ctx, inst)
		config, skips, err := packages.ConfigPackagesForImage(ctx, inst, nil)
		require.NoError(t, err)
		cfg := runtimeagent.ConfigRequest{
			AgentPackages: config, DriverPolicyEnforced: true,
			DriverPolicies:       []adapter.DriverPolicy{{Driver: domain.ProviderDriverCodex}},
			PersonalLoginDrivers: []string{domain.ProviderDriverCodex},
		}
		require.NoError(t, managed.ApplyInstanceOverridesForConfig(ctx, inst, &cfg))
		if want == "" {
			assert.Empty(t, cfg.DriverPolicies)
			assert.Empty(t, cfg.PersonalLoginDrivers)
			assert.Empty(t, ensure)
			assert.Empty(t, config)
			if hasSelection {
				assert.NotEmpty(t, skips)
			}
		} else {
			assert.Len(t, cfg.DriverPolicies, 1)
			assert.Equal(t, []string{domain.ProviderDriverCodex}, cfg.PersonalLoginDrivers)
			if assert.Len(t, ensure, 1) {
				assert.Equal(t, want, ensure[0].Version)
				assert.Len(t, ensure[0].Files, 2)
			}
			if assert.Len(t, config, 1) {
				assert.Equal(t, want, config[0].Version)
			}
		}
	}
	check := func(stage, want string, selected map[string]string) {
		t.Helper()
		for _, source := range []string{"managed", "package"} {
			t.Run(stage+"/"+source, func(t *testing.T) {
				_, err := q.UpdateAgentPackageSettings(ctx, []byte(`{"cli_source":"`+source+`"}`))
				require.NoError(t, err)
				require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
					_, err := q.SetInstanceResolvedAgentVersions(ctx, sqlc.SetInstanceResolvedAgentVersionsParams{TenantID: tenant, ID: inst.ID, ResolvedAgentVersions: memberAgentVersionsJSON(choice)})
					return err
				}))
				for range 2 {
					checkDelivery(t, source, want, len(selected) > 0)
				}
				require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
					row, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenant, ID: inst.ID})
					if err != nil {
						return err
					}
					assert.Equal(t, selected, domain.ParseMemberAgentVersions(row.AgentVersions))
					resolved, present := domain.ParseMemberAgentVersions(row.ResolvedAgentVersions)["codex"]
					assert.Equal(t, want != "", present)
					assert.Equal(t, want, resolved)
					preview, err := packages.versionChoice(ctx, q, row)
					if err != nil {
						return err
					}
					for _, a := range preview.Agents {
						if a.Key != "codex" {
							continue
						}
						assert.Equal(t, want, a.Default)
						assert.Equal(t, want, a.Latest)
						if want != "" {
							if assert.Len(t, a.Versions, 1) {
								assert.Equal(t, want, a.Versions[0].Version)
								assert.True(t, a.Versions[0].Ready)
							}
							return nil
						}
						assert.Empty(t, a.Versions)
						if len(selected) > 0 {
							assert.Equal(t, "policy", a.SelectedInvalidReason)
						} else {
							assert.Empty(t, a.SelectedInvalidReason)
						}
						return nil
					}
					t.Error("missing codex preview")
					return nil
				}))
			})
		}
	}
	caller := t3HumanCtx(owner, false, tenant, "tenant_admin")
	svc := NewInstanceService(db, audit.NewRecorder(clock.Real{}), clock.Real{}, nil, ConnectOptions{})
	_, err = svc.SetAgentVersions(caller, inst.ID, choice, nil)
	require.NoError(t, err)
	check("published", version, choice)
	alias, err := q.CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{ID: ids.New(ids.AgentVersion), AgentID: agent.ID, Version: "90.1+aaa", Packages: []byte("{}")})
	require.NoError(t, err)
	_, err = q.UpdateAgentVersionStatus(ctx, sqlc.UpdateAgentVersionStatusParams{ID: alias.ID, Status: domain.AgentVersionBlocked, BlockedReason: "withdrawn"})
	require.NoError(t, err)
	override, err := q.CreateRuntimeCLIOverride(ctx, sqlc.CreateRuntimeCLIOverrideParams{ID: ids.New(ids.CLIOverride), Driver: domain.ProviderDriverCodex, Version: version, Packages: v.Packages})
	require.NoError(t, err)
	check("blocked", "", choice)
	_, err = svc.SetAgentVersions(caller, inst.ID, choice, nil)
	var invalid *errs.Error
	require.ErrorAs(t, err, &invalid)
	require.Equal(t, errs.CodeInvalidArgument, invalid.Code)
	catalog := NewCatalogService(db, audit.NewRecorder(clock.Real{}), clock.Real{})
	admin := auth.WithIdentity(ctx, auth.Identity{UserID: owner, IsSuperAdmin: true})
	preview, err := catalog.PreviewAgentVersionResolution(admin, "codex", nil, "")
	require.NoError(t, err)
	assert.Empty(t, preview.OverrideVersion)
	assert.NotEqual(t, version, preview.DefaultStable.Version)
	assert.NotEqual(t, version, preview.DefaultBeta.Version)
	_, err = catalog.ChangeAgentVersion(admin, "codex", alias.Version, AgentVersionOp{Op: "publish", Channel: "stable"})
	require.ErrorAs(t, err, &invalid)
	require.Equal(t, errs.CodeInvalidState, invalid.Code)
	empty := ""
	view, err := catalog.UpdateTenantAgent(caller, "codex", TenantAgentUpdate{PinnedVersion: &empty})
	require.NoError(t, err)
	assert.Empty(t, view.PinnedVersion)
	assert.NotEqual(t, version, view.EffectiveVersion)
	pin := version
	_, err = catalog.UpdateTenantAgent(caller, "codex", TenantAgentUpdate{PinnedVersion: &pin})
	require.ErrorAs(t, err, &invalid)
	require.Equal(t, errs.CodeInvalidArgument, invalid.Code)
	_, err = svc.SetAgentVersions(caller, inst.ID, map[string]string{}, nil)
	require.NoError(t, err)
	require.NoError(t, catalog.DeleteRuntimeCLIOverride(admin, override.ID))
	check("unpinned-keep", "", map[string]string{})
	sibling := publish("90.1.0+bbb", "b")
	check("different-build", sibling.Version, map[string]string{})
}

func TestCLIOverrideEgressRuntimeConstraints(t *testing.T) {
	ctx := t.Context()
	db := openRuntimeRegistrationTestStore(t)
	tenant, project, owner := seedVerificationFixture(t, db)
	q := db.Queries()
	createRuntime := func(version, constraint string) sqlc.RuntimeVersion {
		t.Helper()
		rt, err := q.CreateRuntimeVersion(ctx, sqlc.CreateRuntimeVersionParams{
			ID: ids.New(ids.RuntimeVersion), Version: version, ImageRef: "example.org/runtime:" + version + "@sha256:" + strings.Repeat("a", 64), T3Version: "1.0.0",
			AgentConstraints: memberAgentVersionsJSON(map[string]string{"codex": constraint}),
			Features:         []string{}, InstalledClis: []byte("{}"), ManifestSource: domain.RuntimeManifestSourceManual,
		})
		require.NoError(t, err)
		_, err = q.UpdateRuntimeVersionStatus(ctx, sqlc.UpdateRuntimeVersionStatusParams{ID: rt.ID, Status: domain.RuntimePublished})
		require.NoError(t, err)
		return rt
	}
	first := createRuntime("rt-1.0.0", "<91.0.0")
	second := createRuntime("rt-2.0.0", ">=91.0.0")
	require.NoError(t, q.ClearDefaultRuntimeVersion(ctx))
	_, err := q.SetDefaultRuntimeVersion(ctx, first.ID)
	require.NoError(t, err)
	add := func(version, host string) string {
		t.Helper()
		pkgs := domain.AgentPackages{Binary: map[string]domain.BinaryPackage{
			"linux-x64": {URL: "https://" + host + "/codex.tar.gz", SHA256: strings.Repeat("a", 64), Command: "bin/codex"},
		}}
		raw, err := json.Marshal(pkgs)
		require.NoError(t, err)
		row, err := q.CreateRuntimeCLIOverride(ctx, sqlc.CreateRuntimeCLIOverrideParams{
			ID: ids.New(ids.CLIOverride), Driver: domain.ProviderDriverCodex, Version: version, Packages: raw,
		})
		require.NoError(t, err)
		return row.ID
	}
	const low = "compatible.example.org"
	const high = "latest.example.org"
	lowerID := add("90.2.0", low)
	add("91.0.0", high)
	egress := &EgressService{store: db}
	check := func(want ...string) {
		t.Helper()
		rules, err := egress.BuildEgressRules(ctx, tenant, project, time.Now())
		require.NoError(t, err)
		var hosts []string
		for _, rule := range rules.GetRules() {
			if rule.GetAction() == "allow" && (rule.GetDomain() == low || rule.GetDomain() == high) {
				assert.Contains(t, rule.GetPorts(), uint32(443))
				hosts = append(hosts, rule.GetDomain())
			}
		}
		assert.ElementsMatch(t, want, hosts)
	}
	check(low)
	require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: tenant}, func(q *sqlc.Queries) error {
		_, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: ids.New(ids.Instance), TenantID: tenant, ProjectID: project, OwnerID: owner, Name: "egress-cli",
			InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: second.ID, Image: second.ImageRef, SandboxLevel: "standard",
		})
		return err
	}))
	check(low, high)
	_, err = q.BlockRuntimeCLIOverride(ctx, sqlc.BlockRuntimeCLIOverrideParams{ID: lowerID, BlockedReason: "withdrawn"})
	require.NoError(t, err)
	check(high)
	require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: tenant}, func(q *sqlc.Queries) error {
		return q.SetEgressPresetSetting(ctx, sqlc.SetEgressPresetSettingParams{
			TenantID: tenant, Preset: domain.PresetAgentPackages, Enabled: false, UpdatedBy: owner,
		})
	}))
	check()
}
