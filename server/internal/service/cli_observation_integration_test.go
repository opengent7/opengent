//go:build integration

package service

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestCLIObservationProjection(t *testing.T) {
	ctx := t.Context()
	db, f, id := seedT3PolicyInstance(t)
	scope := store.Scope{TenantID: f.tenantA}
	lookup := sqlc.GetInstanceParams{TenantID: f.tenantA, ID: id}
	image := map[string]string{}
	drivers := []string{domain.ProviderDriverCodex}
	q := db.Queries()
	_, err := q.UpdatePlatformProviderPolicy(ctx, []byte(`{"allow_personal_provider_login":true,"allowed_personal_login_drivers":["codex"]}`))
	require.NoError(t, err)
	agent, err := q.GetAgentDefinition(ctx, "codex")
	require.NoError(t, err)
	var inst sqlc.AgentInstance
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		var err error
		inst, err = q.GetInstance(ctx, lookup)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE runtime_versions SET installed_clis=$2, installed_clis_known=true, features=ARRAY['agent-packages','managed_policy'] WHERE id=$1`, inst.RuntimeVersionID, memberAgentVersionsJSON(image))
		return err
	}))
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		for _, driver := range []string{domain.ProviderDriverCodex, domain.ProviderDriverClaudeAgent} {
			_, err := q.UpsertTenantProvider(ctx, sqlc.UpsertTenantProviderParams{
				TenantID: f.tenantA, Driver: driver, Enabled: driver == domain.ProviderDriverCodex, ConfigOverrides: []byte("{}"), UpdatedBy: text(f.adminA),
			})
			if err != nil {
				return err
			}
		}
		_, err := q.UpsertTenantAgent(ctx, sqlc.UpsertTenantAgentParams{
			TenantID: f.tenantA, AgentID: agent.ID, Enabled: true, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeKeep,
		})
		if err != nil {
			return err
		}
		return q.SetTenantSecurityPolicy(ctx, sqlc.SetTenantSecurityPolicyParams{ID: f.tenantA, SecurityPolicy: []byte(`{"allow_personal_provider_login":true,"personal_login_drivers":["codex"]}`)})
	}))
	rec := audit.NewRecorder(clock.Real{})
	policies := NewT3PolicyService(db, rec)
	policies.SetPolicyRuntime(nil, true)
	providers := NewModelProviderService(db, rec, nil).WithModelGateway(true)
	logger := slog.New(slog.DiscardHandler)
	delivery := NewCLIOverrideDelivery(db, "", logger)
	packages := NewAgentPackageDelivery(db, aliasArtifactObjects{}, func(context.Context, sqlc.AgentInstance) string { return "docker" }, logger)
	policies.SetAgentPackageDelivery(packages)
	status := runtimeagent.StatusResponse{CredentialProxy: runtimeagent.CredentialProxyReady, ModelGateway: true, ProviderHotReload: true, Manifest: &domain.RuntimeManifest{Variant: "base", CLIs: image}}
	allowed := func(t *testing.T, ex runtimeagent.Expanded) []string {
		t.Helper()
		var doc domain.ManagedPolicyDocument
		require.NoError(t, json.Unmarshal(ex.ManagedPolicy, &doc))
		if !assert.NotNil(t, doc.Limits) || !assert.NotNil(t, doc.Limits.Providers) {
			return nil
		}
		return doc.Limits.Providers.AllowedDrivers
	}
	const version = "90.2.0+aaa"
	packageJSON := func(version string) []byte {
		t.Helper()
		raw, err := json.Marshal(domain.AgentPackages{NPM: "@openai/codex@" + version, Integrity: "sha512-" + strings.Repeat("A", 86) + "=="})
		require.NoError(t, err)
		return raw
	}
	v, err := q.CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{ID: ids.New(ids.AgentVersion), AgentID: agent.ID, Version: version, Packages: packageJSON(version)})
	require.NoError(t, err)
	v, err = q.UpdateAgentVersionStatus(ctx, sqlc.UpdateAgentVersionStatusParams{ID: v.ID, Status: domain.AgentVersionPublished, Channel: optText("stable")})
	require.NoError(t, err)
	for _, platform := range []string{"linux-arm64", "linux-x64"} {
		_, err = q.UpsertUploadedAgentArtifact(ctx, sqlc.UpsertUploadedAgentArtifactParams{
			ID: ids.New(ids.AgentArtifact), AgentVersionID: v.ID, Platform: platform, Sha256: strings.Repeat("a", 64), SizeBytes: 42, Entry: "codex",
		})
		require.NoError(t, err)
	}

	checkGateway := func(t *testing.T, observed *runtimeagent.StatusResponse, want []string) {
		t.Helper()

		models, ok, err := providers.InstanceGatewayModels(ctx, inst, lifecycle.ConfigOptions{Substitute: true, ModelGateway: true, ProviderHotReload: true, ModelSyncStatus: observed})
		require.NoError(t, err)
		require.True(t, ok)
		require.True(t, models.DriverPolicyEnforced)
		var got []string
		for _, dp := range models.DriverPolicies {
			got = append(got, dp.Driver)
		}
		assert.ElementsMatch(t, want, got, "gateway drivers")
		assert.ElementsMatch(t, want, models.PersonalLoginDrivers, "gateway login")
	}
	project := func(t *testing.T, observed *runtimeagent.StatusResponse) runtimeagent.Expanded {
		t.Helper()
		var projected runtimeagent.Expanded
		require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: f.tenantA, ReadOnly: true}, func(q *sqlc.Queries) error {
			effective, err := effectivePolicyForTenant(ctx, q, f.tenantA)
			if err != nil {
				return err
			}
			projected, err = policies.projectInstancePolicy(ctx, q, inst, effective, observed)
			return err
		}))
		return projected
	}
	check := func(t *testing.T, observed *runtimeagent.StatusResponse, enabled bool) string {
		t.Helper()
		var want []string
		if enabled {
			want = drivers
		}
		projected := project(t, observed)
		assert.ElementsMatch(t, want, projected.PersonalLoginDrivers, "projection login")
		wantPolicy := want
		if observed != nil {
			wantPolicy = append([]string{domain.ProviderDriverACPRegistry}, want...)
		}
		if observed == nil && !enabled {
			var doc domain.ManagedPolicyDocument
			require.NoError(t, json.Unmarshal(projected.ManagedPolicy, &doc))
			require.NotNil(t, doc.Limits)
			assert.Nil(t, doc.Limits.Providers)
			assert.Nil(t, projected.ManagedProjection)
		} else {
			assert.ElementsMatch(t, wantPolicy, allowed(t, projected), "projection policy")
		}
		if observed != nil {
			checkGateway(t, observed, want)
		}
		return projected.ManagedPolicyDigest()
	}
	checkImage := func(t *testing.T, inventory map[string]string, known bool, requested, want []string) {
		t.Helper()
		ready := status
		if !known {
			ready.Manifest = nil
		} else if len(inventory) > 0 {
			ready.Manifest = &domain.RuntimeManifest{Variant: "full", CLIs: inventory}
		}
		setInventory := func(versions map[string]string, known, hot bool) {
			t.Helper()
			features := []string{"agent-packages", "managed_policy"}
			if hot {
				features = append(features, domain.RuntimeFeatureProviderHotReload)
			}
			require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `UPDATE runtime_versions SET installed_clis=$2, installed_clis_known=$3, features=$4 WHERE id=$1`,
					inst.RuntimeVersionID, memberAgentVersionsJSON(versions), known, features)
				return err
			}))
		}
		setInventory(inventory, known, true)
		t.Cleanup(func() { setInventory(image, true, false) })
		opts := lifecycle.ConfigOptions{ManagedPolicy: true, Substitute: true, ModelGateway: true, ProviderHotReload: true}
		cold, err := providers.InstanceConfig(ctx, inst, opts)
		require.NoError(t, err)
		require.ElementsMatch(t, requested, cold.PersonalLoginDrivers)
		cold.TenantT3Policy, err = policies.EffectivePolicyJSON(ctx, f.tenantA)
		require.NoError(t, err)
		cold.AgentPackages, cold.AgentPackageSkips, err = packages.ConfigPackagesForImage(ctx, inst, nil)
		require.NoError(t, err)
		require.NoError(t, delivery.ApplyInstanceOverridesForConfig(ctx, inst, &cold))
		require.Empty(t, cold.CLIOverrides)
		require.Empty(t, cold.AgentPackages)
		var got []string
		for _, dp := range cold.DriverPolicies {
			got = append(got, dp.Driver)
		}
		assert.ElementsMatch(t, want, got, "cold drivers")
		assert.ElementsMatch(t, want, cold.PersonalLoginDrivers, "cold login")
		cold.InstalledCLIs = runtimeagent.InstalledCLIs(inventory, known, nil, nil)
		cold.ModelBaseURL = domain.DefaultModelProxyBaseURL
		actual, err := runtimeagent.Expand(cold)
		require.NoError(t, err)
		assert.Equal(t, domain.FormatPersonalLoginDriversEnv(want), actual.Env[domain.EnvPersonalLoginDrivers])
		digest := actual.ManagedPolicyDigest()
		require.NotEmpty(t, digest)
		offline := project(t, nil)
		assert.ElementsMatch(t, want, offline.PersonalLoginDrivers, "offline login")
		assert.Equal(t, digest, offline.ManagedPolicyDigest(), "offline digest")
		checkGateway(t, nil, want)
		assert.Equal(t, digest, check(t, &ready, len(want) > 0), "ready digest")
		require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			applied, err := q.SetInstanceManagedPolicyState(ctx, sqlc.SetInstanceManagedPolicyStateParams{
				TenantID: inst.TenantID, ID: inst.ID, AppliedDigest: digest, DesiredDigest: digest, ClearRestartRequired: true,
			})
			if err != nil {
				return err
			}
			current, err := policies.ReconcileReadyPolicy(ctx, q, applied, ready)
			if err == nil {
				assert.False(t, current.PolicyRestartRequiredAt.Valid)
				assert.Equal(t, digest, current.DesiredManagedPolicyDigest)
			}
			return err
		}))
	}
	checkMissingEmergency := func(t *testing.T, emergencyVersion string) {
		t.Helper()
		full := status
		full.Manifest = &domain.RuntimeManifest{Variant: "full", CLIs: map[string]string{"codex": "90.1.0"}}
		applied := full
		applied.CLIOverrides = []runtimeagent.ACPAgentStatus{{Key: "codex", Version: emergencyVersion, State: runtimeagent.ACPReady}}
		loaded := check(t, &applied, true)
		pending := check(t, &full, false)
		require.NotEqual(t, loaded, pending)
		require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			current, err := q.SetInstanceManagedPolicyState(ctx, sqlc.SetInstanceManagedPolicyStateParams{
				TenantID: inst.TenantID, ID: inst.ID, AppliedDigest: loaded, DesiredDigest: loaded, ClearRestartRequired: true,
			})
			if err != nil {
				return err
			}
			current, err = policies.ReconcileReadyPolicy(ctx, q, current, full)
			if err == nil {
				assert.True(t, current.PolicyRestartRequiredAt.Valid)
				assert.Equal(t, pending, current.DesiredManagedPolicyDigest)
			}
			return err
		}))
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE runtime_versions SET installed_clis_known=false WHERE id=$1`, inst.RuntimeVersionID)
			return err
		}))
		unknown := status
		unknown.Manifest = nil
		check(t, &unknown, false)
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE runtime_versions SET installed_clis_known=true WHERE id=$1`, inst.RuntimeVersionID)
			return err
		}))
	}
	for _, source := range []string{"managed", "package", "image"} {
		t.Run(source, func(t *testing.T) {
			_, err := q.UpdateAgentPackageSettings(ctx, []byte(`{"cli_source":"`+source+`"}`))
			require.NoError(t, err)
			target := version
			var emergency sqlc.RuntimeCliOverride
			if source == "image" {
				t.Run("initial_cold", func(t *testing.T) { checkImage(t, image, true, drivers, nil) })
				target = "90.9.0+aaa"
				emergency, err = q.CreateRuntimeCLIOverride(ctx, sqlc.CreateRuntimeCLIOverrideParams{ID: ids.New(ids.CLIOverride), Driver: domain.ProviderDriverCodex, Version: target, Packages: packageJSON(target)})
				require.NoError(t, err)
				checkMissingEmergency(t, emergency.Version)
			}
			cfg, err := providers.InstanceConfig(ctx, inst, lifecycle.ConfigOptions{Substitute: true, ModelGateway: true, ProviderHotReload: true, ManagedPolicy: true})
			require.NoError(t, err)
			cfg.TenantT3Policy, err = policies.EffectivePolicyJSON(ctx, f.tenantA)
			require.NoError(t, err)
			cfg.AgentPackages, cfg.AgentPackageSkips, err = packages.ConfigPackagesForImage(ctx, inst, nil)
			require.NoError(t, err)
			require.NoError(t, delivery.ApplyInstanceOverridesForConfig(ctx, inst, &cfg))
			ready, failed, duplicate := status, status, status
			if source == "package" {
				require.Len(t, cfg.AgentPackages, 1)
				require.Equal(t, target, cfg.AgentPackages[0].Version)
				pkg := runtimeagent.AgentPackageStatus{Key: "codex", Version: target, State: runtimeagent.AgentPackageReady}
				ready.AgentPackages = []runtimeagent.AgentPackageStatus{pkg}
				duplicate.AgentPackages = []runtimeagent.AgentPackageStatus{pkg, pkg}
				pkg.State = runtimeagent.AgentPackageMissing
				failed.AgentPackages = []runtimeagent.AgentPackageStatus{pkg}
			} else {
				require.Len(t, cfg.CLIOverrides, 1)
				require.Equal(t, target, cfg.CLIOverrides[0].Version)
				cli := runtimeagent.ACPAgentStatus{Key: "codex", Version: target, State: runtimeagent.ACPReady}
				ready.CLIOverrides = []runtimeagent.ACPAgentStatus{cli}
				duplicate.CLIOverrides = []runtimeagent.ACPAgentStatus{cli, cli}
				cli.State = runtimeagent.ACPInstallFailed
				failed.CLIOverrides = []runtimeagent.ACPAgentStatus{cli}
			}
			cfg.InstalledCLIs = runtimeagent.InstalledCLIs(image, true, ready.CLIOverrides, ready.AgentPackages)
			cfg.ModelBaseURL = domain.DefaultModelProxyBaseURL
			actual, err := runtimeagent.Expand(cfg)
			require.NoError(t, err)
			require.Contains(t, allowed(t, actual), "codex")
			require.NotEmpty(t, actual.ManagedPolicyDigest())
			t.Run("offline", func(t *testing.T) {
				offline, err := providers.InstanceConfig(ctx, inst, lifecycle.ConfigOptions{ManagedPolicy: true})
				require.NoError(t, err)
				offline.TenantT3Policy = cfg.TenantT3Policy
				offline.AgentPackages = cfg.AgentPackages
				require.NoError(t, delivery.ApplyInstanceOverridesForConfig(ctx, inst, &offline))
				offline.InstalledCLIs = cfg.InstalledCLIs
				expanded, err := runtimeagent.Expand(offline)
				require.NoError(t, err)
				require.ElementsMatch(t, drivers, allowed(t, expanded))
				assert.Equal(t, expanded.ManagedPolicyDigest(), check(t, nil, true))
			})
			t.Run("ready", func(t *testing.T) { assert.Equal(t, actual.ManagedPolicyDigest(), check(t, &ready, true)) })
			t.Run("empty_base_manifest", func(t *testing.T) { check(t, &status, false) })
			t.Run("empty_status", func(t *testing.T) { checkGateway(t, &runtimeagent.StatusResponse{}, nil) })
			t.Run("failed", func(t *testing.T) { check(t, &failed, false) })
			t.Run("duplicate", func(t *testing.T) { check(t, &duplicate, false) })
			if source != "image" {
				configure := func(pin, versionRange string) {
					t.Helper()
					require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
						_, err := q.UpsertTenantAgent(ctx, sqlc.UpsertTenantAgentParams{TenantID: f.tenantA, AgentID: agent.ID, Enabled: true, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeKeep, PinnedVersionID: optText(pin), VersionRange: versionRange})
						return err
					}))
				}
				t.Run("tightened_range", func(t *testing.T) {
					configure("", ">=91.0.0")
					check(t, &ready, false)
					configure("", "")
				})
				t.Run("platform_range", func(t *testing.T) {
					policy := domain.DefaultAgentVersionPolicy()
					policy.Range = ">=91.0.0"
					_, err := q.UpdateAgentDefinition(ctx, sqlc.UpdateAgentDefinitionParams{ID: agent.ID, VersionPolicy: policy.JSON()})
					require.NoError(t, err)
					check(t, &ready, false)
					_, err = q.UpdateAgentDefinition(ctx, sqlc.UpdateAgentDefinitionParams{ID: agent.ID, VersionPolicy: agent.VersionPolicy})
					require.NoError(t, err)
				})
				t.Run("emergency_replacement", func(t *testing.T) {
					row, err := q.CreateRuntimeCLIOverride(ctx, sqlc.CreateRuntimeCLIOverrideParams{ID: ids.New(ids.CLIOverride), Driver: domain.ProviderDriverCodex, Version: "92.0.0", Packages: packageJSON("92.0.0")})
					require.NoError(t, err)
					check(t, &ready, false)
					checkMissingEmergency(t, row.Version)
					both := ready
					both.CLIOverrides = []runtimeagent.ACPAgentStatus{{Key: "codex", Version: row.Version, State: runtimeagent.ACPReady}}
					check(t, &both, true)
					if source == "package" {
						dup := both
						dup.AgentPackages = duplicate.AgentPackages
						check(t, &dup, false)
					}
					both.CLIOverrides[0].State = runtimeagent.ACPInstallFailed
					check(t, &both, false)
					_, err = q.DeleteRuntimeCLIOverride(ctx, row.ID)
					require.NoError(t, err)
				})
				t.Run("pinned_beta", func(t *testing.T) {
					beta := "91.0.0-beta.1"
					if source == "package" {
						beta = "91.0.0-beta.2"
					}
					row, err := q.CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{ID: ids.New(ids.AgentVersion), AgentID: agent.ID, Version: beta, Packages: packageJSON(beta)})
					require.NoError(t, err)
					reported := status
					if source == "package" {
						reported.AgentPackages = []runtimeagent.AgentPackageStatus{{Key: "codex", Version: beta, State: runtimeagent.AgentPackageReady}}
					} else {
						reported.CLIOverrides = []runtimeagent.ACPAgentStatus{{Key: "codex", Version: beta, State: runtimeagent.ACPReady}}
					}
					check(t, &reported, false)
					_, err = q.UpdateAgentVersionStatus(ctx, sqlc.UpdateAgentVersionStatusParams{ID: row.ID, Status: domain.AgentVersionPublished, Channel: optText("beta")})
					require.NoError(t, err)
					check(t, &reported, false)
					configure(row.ID, "")
					check(t, &reported, true)
					check(t, &ready, false)
					checkImage(t, map[string]string{"codex": beta}, true, drivers, drivers)
					configure("", "")
					require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
						_, err := tx.Exec(ctx, `UPDATE runtime_versions SET installed_clis='{}' WHERE id=$1`, inst.RuntimeVersionID)
						return err
					}))
				})
			}
			if source == "managed" {
				alias, err := q.CreateRuntimeCLIOverride(ctx, sqlc.CreateRuntimeCLIOverrideParams{
					ID: ids.New(ids.CLIOverride), Driver: domain.ProviderDriverCodex, Version: "90.2+aaa", Packages: packageJSON("90.2+aaa"),
				})
				require.NoError(t, err)
				_, err = q.BlockRuntimeCLIOverride(ctx, sqlc.BlockRuntimeCLIOverrideParams{ID: alias.ID, BlockedReason: "withdrawn"})
				require.NoError(t, err)
				t.Run("blocked_catalog_cold", func(t *testing.T) {
					cold, err := providers.InstanceConfig(ctx, inst, lifecycle.ConfigOptions{ManagedPolicy: true})
					require.NoError(t, err)
					require.NoError(t, delivery.ApplyInstanceOverridesForConfig(ctx, inst, &cold))
					assert.Empty(t, cold.CLIOverrides)
					assert.Empty(t, cold.PersonalLoginDrivers)
					check(t, nil, false)
				})
				t.Run("blocked_catalog_alias", func(t *testing.T) { check(t, &ready, false) })
				deleted, err := q.DeleteRuntimeCLIOverride(ctx, alias.ID)
				require.NoError(t, err)
				require.EqualValues(t, 1, deleted)
			}
			if source == "image" {
				_, err = q.BlockRuntimeCLIOverride(ctx, sqlc.BlockRuntimeCLIOverrideParams{ID: emergency.ID, BlockedReason: "withdrawn"})
				require.NoError(t, err)
				t.Run("blocked", func(t *testing.T) { check(t, &ready, false) })
				ready.CLIOverrides[0].Version = "90.9+aaa"
				t.Run("blocked_alias", func(t *testing.T) { check(t, &ready, false) })
				deleted, err := q.DeleteRuntimeCLIOverride(ctx, emergency.ID)
				require.NoError(t, err)
				require.EqualValues(t, 1, deleted)
				ready.CLIOverrides[0].Version = target
				t.Run("deleted_receipt", func(t *testing.T) { check(t, &ready, false) })
				t.Run("deleted_empty_status", func(t *testing.T) { checkGateway(t, &runtimeagent.StatusResponse{}, nil) })
				t.Run("deleted_cold", func(t *testing.T) {
					check(t, nil, false)
					checkImage(t, image, true, drivers, nil)
				})
				t.Run("legacy_unknown", func(t *testing.T) {
					checkImage(t, image, false, drivers, drivers)
				})
				t.Run("blocked_runtime", func(t *testing.T) {
					setRuntime := func(state string) {
						t.Helper()
						require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
							_, err := tx.Exec(ctx, `UPDATE runtime_versions SET status=$2,blocked_reason=CASE WHEN $2='blocked' THEN 'test' ELSE '' END WHERE id=$1`, inst.RuntimeVersionID, state)
							return err
						}))
					}
					setRuntime(domain.RuntimeBlocked)
					defer setRuntime(domain.RuntimePublished)
					for _, tc := range []struct {
						name      string
						inventory map[string]string
						known     bool
					}{
						{"full", map[string]string{"codex": version}, true},
						{"base", image, true},
						{"legacy", image, false},
					} {
						t.Run(tc.name, func(t *testing.T) { checkImage(t, tc.inventory, tc.known, drivers, nil) })
					}
				})
				t.Run("partial", func(t *testing.T) {
					partial := map[string]string{"codex": version}
					_, err := q.UpdatePlatformProviderPolicy(ctx, []byte(`{"allow_personal_provider_login":true,"allowed_personal_login_drivers":["codex","opencode"]}`))
					require.NoError(t, err)
					require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
						_, err := q.UpsertTenantProvider(ctx, sqlc.UpsertTenantProviderParams{
							TenantID: f.tenantA, Driver: domain.ProviderDriverOpenCode, Enabled: true, ConfigOverrides: []byte("{}"), UpdatedBy: text(f.adminA),
						})
						if err != nil {
							return err
						}
						return q.SetTenantSecurityPolicy(ctx, sqlc.SetTenantSecurityPolicyParams{ID: f.tenantA, SecurityPolicy: []byte(`{"allow_personal_provider_login":true,"personal_login_drivers":["codex","opencode"]}`)})
					}))
					checkImage(t, partial, true, []string{domain.ProviderDriverCodex, domain.ProviderDriverOpenCode}, drivers)
				})
			}
		})
	}
}
