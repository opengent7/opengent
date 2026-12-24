//go:build integration

package service

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestAgentPackageImagePolicyProjection(t *testing.T) {
	checkCLIPolicyProjection(t, nil)
}

type managedBuildCase struct {
	name, alias, status, compatible string
	allow                           bool
	reverse                         bool
}

func TestAgentPackageManagedBuildProjection(t *testing.T) {
	for _, tc := range []managedBuildCase{
		{"deprecated", "90.1+aaa", domain.AgentVersionDeprecated, "", false, false},
		{"incompatible", "90.1+aaa", domain.AgentVersionPublished, ">=rt-9.0.0", false, false},
		{"deprecated_reverse", "90.1+aaa", domain.AgentVersionDeprecated, "", false, true},
		{"incompatible_reverse", "90.1+aaa", domain.AgentVersionPublished, ">=rt-9.0.0", false, true},
		{"different_build", "90.1+bbb", domain.AgentVersionDeprecated, ">=rt-9.0.0", true, false},
		{"published", "90.1+aaa", domain.AgentVersionPublished, "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkCLIPolicyProjection(t, &tc)
		})
	}
}

func checkCLIPolicyProjection(t *testing.T, build *managedBuildCase) {
	t.Helper()
	ctx := t.Context()
	db, f, id := seedT3PolicyInstance(t)
	scope := store.Scope{TenantID: f.tenantA}
	lookup := sqlc.GetInstanceParams{TenantID: f.tenantA, ID: id}
	const version = "90.1.0+aaa"
	image := map[string]string{"codex": version, "claude-code": "90.2.0"}
	sources := []string{"package", "managed"}
	if build != nil {
		delete(image, "codex")
	}
	both := []string{domain.ProviderDriverClaudeAgent, domain.ProviderDriverCodex}
	q := db.Queries()
	_, err := q.UpdatePlatformProviderPolicy(ctx, []byte(`{"allow_personal_provider_login":true,"allowed_personal_login_drivers":["claudeAgent","codex"]}`))
	require.NoError(t, err)
	var inst sqlc.AgentInstance
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		var err error
		inst, err = q.GetInstance(ctx, lookup)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE runtime_versions SET is_default=true, installed_clis=$2, features=ARRAY['agent-packages','managed_policy'] WHERE id=$1`, inst.RuntimeVersionID, memberAgentVersionsJSON(image))
		return err
	}))
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		for _, driver := range both {
			_, err := q.UpsertTenantProvider(ctx, sqlc.UpsertTenantProviderParams{TenantID: f.tenantA, Driver: driver, Enabled: true, ConfigOverrides: []byte("{}"), UpdatedBy: text(f.adminA)})
			if err != nil {
				return err
			}
		}
		for _, key := range []string{"codex", "claude-code"} {
			agent, err := q.GetAgentDefinition(ctx, key)
			if err != nil {
				return err
			}
			_, err = q.UpsertTenantAgent(ctx, sqlc.UpsertTenantAgentParams{TenantID: f.tenantA, AgentID: agent.ID, Enabled: true, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeKeep})
			if err != nil {
				return err
			}
		}
		return q.SetTenantSecurityPolicy(ctx, sqlc.SetTenantSecurityPolicyParams{ID: f.tenantA, SecurityPolicy: []byte(`{"allow_personal_provider_login":true,"personal_login_drivers":["claudeAgent","codex"]}`)})
	}))
	rec := audit.NewRecorder(clock.Real{})
	policies := NewT3PolicyService(db, rec)
	policies.SetPolicyRuntime(nil, true)
	providers := NewModelProviderService(db, rec, nil).WithModelGateway(true)
	logger := slog.New(slog.DiscardHandler)
	delivery := NewCLIOverrideDelivery(db, "", logger)
	packages := NewAgentPackageDelivery(db, aliasArtifactObjects{}, func(context.Context, sqlc.AgentInstance) string { return "docker" }, logger)
	policies.SetAgentPackageDelivery(packages)
	queue, err := lifecycle.NewInsertOnlyQueue(db.Pool(), logger)
	require.NoError(t, err)
	svc := NewInstanceService(db, rec, clock.Real{}, queue, ConnectOptions{})
	svc.SetAgentPackageDelivery(packages)
	caller := t3HumanCtx(f.memberA, false, f.tenantA, "member")
	status := runtimeagent.StatusResponse{CredentialProxy: runtimeagent.CredentialProxyReady, ModelGateway: true, ProviderHotReload: true, Manifest: &domain.RuntimeManifest{Variant: "full", CLIs: image}}
	allowed := func(t *testing.T, ex runtimeagent.Expanded) []string {
		t.Helper()
		var doc domain.ManagedPolicyDocument
		require.NoError(t, json.Unmarshal(ex.ManagedPolicy, &doc))
		require.NotNil(t, doc.Limits)
		require.NotNil(t, doc.Limits.Providers)
		return doc.Limits.Providers.AllowedDrivers
	}
	check := func(stage string, want []string) {
		wantPolicy := append([]string{domain.ProviderDriverACPRegistry}, want...)
		for _, source := range sources {
			t.Run(stage+"/"+source, func(t *testing.T) {
				_, err := q.UpdateAgentPackageSettings(ctx, []byte(`{"cli_source":"`+source+`"}`))
				require.NoError(t, err)
				if build != nil {
					selection := map[string]string{"codex": version}
					checkWrite := func(op string, err error) {
						t.Helper()
						if build.allow {
							require.NoError(t, err, op)
							return
						}
						var invalid *errs.Error
						if assert.ErrorAs(t, err, &invalid, op) {
							assert.Equal(t, errs.CodeInvalidArgument, invalid.Code, op)
							assert.Equal(t, "agent_versions", invalid.Details["field"], op)
						}
					}
					if source == domain.AgentCLISourcePackage && stage == "unpinned" {
						_, err := svc.Create(caller, CreateInstanceInput{Name: "build-choice", ProjectID: f.projectA, AgentVersions: selection})
						checkWrite("create", err)
					}
					_, err := svc.SetAgentVersions(caller, id, selection, nil)
					checkWrite("put", err)
					t.Cleanup(func() {
						_, err := svc.SetAgentVersions(caller, id, map[string]string{}, nil)
						assert.NoError(t, err)
					})
					if source == domain.AgentCLISourcePackage {
						ensure, _ := packages.EnsurePackages(ctx, inst)
						if build.allow {
							require.Len(t, ensure, 1)
							assert.Equal(t, "codex", ensure[0].Agent)
							assert.Equal(t, version, ensure[0].Version)
							assert.Len(t, ensure[0].Files, 2)
						} else {
							assert.Empty(t, ensure)
						}
					}
				}
				cfg, err := providers.InstanceConfig(ctx, inst, lifecycle.ConfigOptions{Substitute: true, ModelGateway: true, ProviderHotReload: true, ManagedPolicy: true, ImageManifest: status.Manifest})
				require.NoError(t, err)
				require.True(t, cfg.EntryModelEnv)
				require.True(t, cfg.DriverPolicyEnforced)
				require.Len(t, cfg.DriverPolicies, 2)
				require.ElementsMatch(t, both, cfg.PersonalLoginDrivers)
				cfg.TenantT3Policy, err = policies.EffectivePolicyJSON(ctx, f.tenantA)
				require.NoError(t, err)
				cfg.AgentPackages, cfg.AgentPackageSkips, err = packages.ConfigPackagesForImage(ctx, inst, cfg.ImageCLIVersions)
				require.NoError(t, err)
				require.NoError(t, delivery.ApplyInstanceOverridesForConfig(ctx, inst, &cfg))
				if stage == "unverified" {
					require.Equal(t, []runtimeagent.AgentPackageSkip{{Key: "codex", Reason: lifecycle.WarningImageCLIUnverified}}, cfg.AgentPackageSkips)
				}
				status.AgentPackages = nil
				if build != nil && source == domain.AgentCLISourcePackage {
					if build.allow {
						assert.Equal(t, []runtimeagent.AgentPackage{{Key: "codex", Version: version}}, cfg.AgentPackages)
					} else {
						assert.Empty(t, cfg.AgentPackages)
					}
					for _, pkg := range cfg.AgentPackages {
						status.AgentPackages = append(status.AgentPackages, runtimeagent.AgentPackageStatus{Key: pkg.Key, Version: pkg.Version, State: runtimeagent.AgentPackageReady})
					}
				} else {
					assert.Empty(t, cfg.AgentPackages)
				}
				if build == nil || !build.allow || source == domain.AgentCLISourcePackage {
					assert.Zero(t, len(cfg.CLIOverrides))
				} else if assert.Len(t, cfg.CLIOverrides, 1) {
					assert.Equal(t, version, cfg.CLIOverrides[0].Version)
					assert.Equal(t, "@openai/codex@"+version, cfg.CLIOverrides[0].Package.NPM)
				}
				status.CLIOverrides = nil
				for _, cli := range cfg.CLIOverrides {
					status.CLIOverrides = append(status.CLIOverrides, runtimeagent.ACPAgentStatus{Key: cli.Key, Version: cli.Version, State: runtimeagent.ACPReady})
				}
				var drivers []string
				for _, dp := range cfg.DriverPolicies {
					drivers = append(drivers, dp.Driver)
				}
				assert.ElementsMatch(t, want, drivers, "delivery")
				assert.ElementsMatch(t, want, cfg.PersonalLoginDrivers, "login")
				cfg.InstalledCLIs = runtimeagent.InstalledCLIs(image, true, status.CLIOverrides, status.AgentPackages)
				if build != nil && !build.allow && source == domain.AgentCLISourcePackage {
					status.AgentPackages = []runtimeagent.AgentPackageStatus{{Key: "codex", Version: version, State: runtimeagent.AgentPackageReady}}
				}
				if build != nil && !build.allow && source == domain.AgentCLISourceManaged {
					status.CLIOverrides = []runtimeagent.ACPAgentStatus{{Key: "codex", Version: version, State: runtimeagent.ACPReady}}
				}
				models, ok, err := providers.InstanceGatewayModels(ctx, inst, lifecycle.ConfigOptions{
					Substitute: true, ModelGateway: true, ProviderHotReload: true, ModelSyncStatus: &status,
				})
				require.NoError(t, err)
				require.True(t, ok)
				assert.ElementsMatch(t, cfg.DriverPolicies, models.DriverPolicies)
				assert.ElementsMatch(t, want, models.PersonalLoginDrivers)
				cfg.ModelBaseURL = domain.DefaultModelProxyBaseURL
				for i := range cfg.ModelProviders {
					p := &cfg.ModelProviders[i]
					p.BaseURL = cfg.ModelBaseURL + "/m/" + p.Gateway
					if p.Gateway != adapter.GatewayAnthropic {
						p.BaseURL += "/v1"
					}
					p.APIKey = "og-ph-placeholder"
				}
				actual, err := runtimeagent.Expand(cfg)
				require.NoError(t, err)
				assert.ElementsMatch(t, want, actual.PersonalLoginDrivers, "expanded login")
				assert.ElementsMatch(t, wantPolicy, allowed(t, actual), "expanded drivers")
				require.NotEmpty(t, actual.ManagedPolicyDigest())
				if build != nil {
					choice, err := svc.AgentVersionChoice(caller, id)
					require.NoError(t, err)
					assertManagedBuildChoice(t, choice, version, build.allow)
				} else if source == domain.AgentCLISourceManaged {
					choice, err := svc.AgentVersionChoice(caller, id)
					require.NoError(t, err)
					require.True(t, choice.MemberVersionChoice)
					for key, driver := range map[string]string{"codex": domain.ProviderDriverCodex, "claude-code": domain.ProviderDriverClaudeAgent} {
						idx := slices.IndexFunc(choice.Agents, func(a AgentVersionChoiceAgent) bool { return a.Key == key })
						require.GreaterOrEqual(t, idx, 0)
						if slices.Contains(want, driver) {
							assert.Equal(t, image[key], choice.Agents[idx].Default)
						} else {
							assert.Empty(t, choice.Agents[idx].Default)
						}
					}
				}
				require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: f.tenantA, ReadOnly: true}, func(q *sqlc.Queries) error {
					row, err := q.GetInstance(ctx, lookup)
					if err != nil {
						return err
					}
					effective, err := effectivePolicyForTenant(ctx, q, f.tenantA)
					if err != nil {
						return err
					}
					projected, err := policies.projectInstancePolicy(ctx, q, row, effective, &status)
					if err != nil {
						return err
					}
					assert.ElementsMatch(t, want, projected.PersonalLoginDrivers, "projected login")
					assert.ElementsMatch(t, wantPolicy, allowed(t, projected), "projected drivers")
					assert.Equal(t, actual.ManagedPolicyDigest(), projected.ManagedPolicyDigest(), "ready digest")
					return nil
				}))
			})
		}
	}
	if build != nil {
		agentID, published := seedManagedBuild(t, q, version, *build)
		for _, platform := range []string{"linux-arm64", "linux-x64"} {
			_, err := q.UpsertUploadedAgentArtifact(ctx, sqlc.UpsertUploadedAgentArtifactParams{
				ID: ids.New(ids.AgentArtifact), AgentVersionID: published, Platform: platform,
				Sha256: strings.Repeat("a", 64), SizeBytes: 42, Entry: "codex",
			})
			require.NoError(t, err)
		}
		want := both
		if !build.allow {
			want = []string{domain.ProviderDriverClaudeAgent}
		}
		for _, pin := range []string{"", published} {
			require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
				if err := q.SetTenantAgentPackagePolicy(ctx, sqlc.SetTenantAgentPackagePolicyParams{ID: f.tenantA, AgentPackagePolicy: []byte(`{"member_version_choice":true}`)}); err != nil {
					return err
				}
				_, err := q.UpsertTenantAgent(ctx, sqlc.UpsertTenantAgentParams{
					TenantID: f.tenantA, AgentID: agentID, Enabled: true, Channel: "stable",
					PinnedVersionID: optText(pin), UpgradePolicy: domain.TenantAgentUpgradeKeep,
				})
				return err
			}))
			stage := "unpinned"
			if pin != "" {
				stage = "pinned"
			}
			check(stage, want)
			require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
				_, err := checkAgentVersions(ctx, q, inst, map[string]string{"codex": version}, true)
				if build.allow {
					return err
				}
				assert.Error(t, err, "%s: excluded build accepted by member write validation", stage)
				return nil
			}))

		}
		return
	}
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return q.SetTenantAgentPackagePolicy(ctx, sqlc.SetTenantAgentPackagePolicyParams{ID: f.tenantA, AgentPackagePolicy: []byte(`{"member_version_choice":true}`)})
	}))
	sources = append(sources, "image")
	check("available", both)
	blockOverride := func(driver, blockedVersion string) string {
		t.Helper()
		row, err := q.CreateRuntimeCLIOverride(ctx, sqlc.CreateRuntimeCLIOverrideParams{
			ID: ids.New(ids.CLIOverride), Driver: driver, Version: blockedVersion, Packages: []byte("{}"),
		})
		require.NoError(t, err)
		_, err = q.BlockRuntimeCLIOverride(ctx, sqlc.BlockRuntimeCLIOverrideParams{ID: row.ID, BlockedReason: "withdrawn"})
		require.NoError(t, err)
		return row.ID
	}
	allSources := sources
	sources = []string{"image"}
	setImage := func(v string) {
		t.Helper()
		image["codex"] = v
		_, err := db.Pool().Exec(ctx, "UPDATE runtime_versions SET installed_clis=$2 WHERE id=$1", inst.RuntimeVersionID, memberAgentVersionsJSON(image))
		require.NoError(t, err)
	}
	_, err = db.Pool().Exec(ctx, "UPDATE runtime_versions SET installed_clis='{}',installed_clis_known=false WHERE id=$1", inst.RuntimeVersionID)
	require.NoError(t, err)
	observed := status.Manifest
	status.Manifest = nil
	check("legacy_no_blocks", both)
	idBlock := blockOverride(domain.ProviderDriverCodex, "90.1+aaa")
	check("unverified", []string{domain.ProviderDriverClaudeAgent})
	status.Manifest = observed
	check("observed_alias", []string{domain.ProviderDriverClaudeAgent})
	image["codex"] = "90.1.0+other"
	check("observed_other_build", both)
	image["codex"] = version
	_, err = q.DeleteRuntimeCLIOverride(ctx, idBlock)
	require.NoError(t, err)
	check("observed_restored", both)
	for _, advance := range []func(*sqlc.AgentInstance){
		func(i *sqlc.AgentInstance) { i.PolicyGeneration++ },
		func(i *sqlc.AgentInstance) { i.RuntimeVersionMutationSeq++ },
		func(i *sqlc.AgentInstance) { i.T3MigrationConfigSeq++ },
		func(i *sqlc.AgentInstance) { i.T3MigrationBootEpoch = "stale" },
	} {
		stale := inst
		advance(&stale)
		cfg := runtimeagent.ConfigRequest{ImageCLIVersions: image}
		_, _, err := packages.ConfigPackagesForImage(ctx, stale, image)
		require.ErrorIs(t, err, runtimeagent.ErrStaleCapabilities)
		require.ErrorIs(t, delivery.ApplyInstanceOverridesForConfig(ctx, stale, &cfg), runtimeagent.ErrStaleCapabilities)
	}
	for _, legacy := range []string{"release_1", "v1.2.3"} {
		setImage(legacy)
		blockOverride(domain.ProviderDriverClaudeAgent, legacy)
		blockOverride(domain.ProviderDriverCodex, legacy+"-other")
		check(legacy+"/unrelated", both)
		id := blockOverride(domain.ProviderDriverCodex, legacy)
		check(legacy+"/blocked", []string{domain.ProviderDriverClaudeAgent})
		for _, inventory := range []struct {
			name  string
			known bool
			raw   string
		}{
			{"unknown", false, "{}"},
			{"empty", true, "{}"},
			{"different", true, `{"codex":"1.2.3","claude-code":"90.2.0"}`},
		} {
			_, err := db.Pool().Exec(ctx, "UPDATE runtime_versions SET installed_clis=$2,installed_clis_known=$3 WHERE id=$1", inst.RuntimeVersionID, inventory.raw, inventory.known)
			require.NoError(t, err)
			check(legacy+"/"+inventory.name, []string{domain.ProviderDriverClaudeAgent})
		}
		setImage(legacy)
		n, err := q.DeleteRuntimeCLIOverride(ctx, id)
		require.NoError(t, err)
		require.EqualValues(t, 1, n)
		check(legacy+"/restored", both)
	}
	setImage(version)
	sources = allSources
	blockOverride(domain.ProviderDriverCodex, "90.1+bbb")
	blockOverride(domain.ProviderDriverClaudeAgent, "90.1+aaa")
	check("different_build_and_driver", both)
	blocked := blockOverride(domain.ProviderDriverCodex, "90.1+aaa")
	check("blocked_implicit_image", []string{domain.ProviderDriverClaudeAgent})
	agent, err := q.GetAgentDefinition(ctx, "codex")
	require.NoError(t, err)
	_, err = q.CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{
		ID: ids.New(ids.AgentVersion), AgentID: agent.ID, Version: "90.1.0+unrelated", Packages: []byte("{}"),
	})
	require.NoError(t, err)
	check("blocked_with_unrelated_row", []string{domain.ProviderDriverClaudeAgent})
	sources = []string{"image"}
	setImage("release_1")
	blockOverride(domain.ProviderDriverCodex, "release_1")
	check("legacy_with_unrelated_row", []string{domain.ProviderDriverClaudeAgent})
	setImage(version)
	sources = allSources
	n, err := q.DeleteRuntimeCLIOverride(ctx, blocked)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	check("restored_implicit_image", both)
	block := func(key, version string) {
		t.Helper()
		agent, err := q.GetAgentDefinition(ctx, key)
		require.NoError(t, err)
		alias, err := q.CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{
			ID: ids.New(ids.AgentVersion), AgentID: agent.ID, Version: version, Packages: []byte("{}"),
		})
		require.NoError(t, err)
		_, err = q.UpdateAgentVersionStatus(ctx, sqlc.UpdateAgentVersionStatusParams{
			ID: alias.ID, Status: domain.AgentVersionBlocked, BlockedReason: "withdrawn",
		})
		require.NoError(t, err)
	}
	block("codex", "90.1+aaa")
	check("blocked", []string{domain.ProviderDriverClaudeAgent})
	block("claude-code", "90.2.0")
	check("both-blocked", nil)
}

func assertManagedBuildChoice(t *testing.T, choice AgentVersionChoice, version string, allow bool) {
	t.Helper()
	assert.True(t, choice.MemberVersionChoice)
	var codex *AgentVersionChoiceAgent
	for i := range choice.Agents {
		if choice.Agents[i].Key == "codex" {
			codex = &choice.Agents[i]
		}
	}
	require.NotNil(t, codex)
	if allow {
		assert.Equal(t, version, codex.Selected)
		assert.Equal(t, version, codex.Default)
		assert.Equal(t, version, codex.Resolved)
		assert.True(t, slices.ContainsFunc(codex.Versions, func(option AgentVersionChoiceOption) bool {
			return option.Version == version && option.Ready
		}))
	} else {
		assert.Empty(t, codex.Selected)
		assert.Empty(t, codex.Default)
		assert.Empty(t, codex.Latest)
		assert.Empty(t, codex.Resolved)
		assert.Empty(t, codex.Versions)
	}
}

func seedManagedBuild(t *testing.T, q *sqlc.Queries, version string, build managedBuildCase) (string, string) {
	t.Helper()
	ctx := t.Context()
	agent, err := q.GetAgentDefinition(ctx, "codex")
	require.NoError(t, err)
	pkg, err := json.Marshal(domain.AgentPackages{NPM: "@openai/codex@" + version, Integrity: "sha512-" + strings.Repeat("A", 86) + "=="})
	require.NoError(t, err)
	add := func(v, status, compatible string, packages []byte) string {
		t.Helper()
		row, err := q.CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{
			ID: ids.New(ids.AgentVersion), AgentID: agent.ID, Version: v, Packages: packages, CompatibleRuntime: compatible,
		})
		require.NoError(t, err)
		_, err = q.UpdateAgentVersionStatus(ctx, sqlc.UpdateAgentVersionStatusParams{ID: row.ID, Status: status, Channel: optText("stable")})
		require.NoError(t, err)
		return row.ID
	}
	addAlias := func() {
		add(build.alias, build.status, build.compatible, []byte("{}"))
	}
	if build.reverse {
		addAlias()
	}
	published := add(version, domain.AgentVersionPublished, "", pkg)
	if !build.reverse {
		addAlias()
	}
	return agent.ID, published
}
