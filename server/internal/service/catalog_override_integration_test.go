//go:build integration

package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestCatalogOverrideResolutionIntegration(t *testing.T) {
	ctx := t.Context()
	db := openRuntimeRegistrationTestStore(t)
	tenant, _, owner := seedVerificationFixture(t, db)
	q := db.Queries()
	rt, err := q.CreateRuntimeVersion(ctx, sqlc.CreateRuntimeVersionParams{
		ID: ids.New(ids.RuntimeVersion), Version: "rt-1.0.0", ImageRef: "example.org/runtime@sha256:" + strings.Repeat("a", 64), T3Version: "1.0.0",
		AgentConstraints: []byte(`{"codex":"<91.0.0"}`), Features: []string{}, InstalledClis: []byte("{}"), ManifestSource: domain.RuntimeManifestSourceManual,
	})
	require.NoError(t, err)
	_, err = q.UpdateRuntimeVersionStatus(ctx, sqlc.UpdateRuntimeVersionStatusParams{ID: rt.ID, Status: "published"})
	require.NoError(t, err)
	require.NoError(t, q.ClearDefaultRuntimeVersion(ctx))
	_, err = q.SetDefaultRuntimeVersion(ctx, rt.ID)
	require.NoError(t, err)
	agent, err := q.GetAgentDefinition(ctx, "codex")
	require.NoError(t, err)
	catalog := NewCatalogService(db, audit.NewRecorder(clock.Real{}), clock.Real{})
	admin := auth.WithIdentity(ctx, auth.Identity{UserID: owner, IsSuperAdmin: true})
	caller := t3HumanCtx(owner, false, tenant, "tenant_admin")
	packages := func(version string) []byte {
		raw, err := json.Marshal(domain.AgentPackages{NPM: "@openai/codex@" + version, Integrity: "sha512-" + strings.Repeat("A", 86) + "=="})
		require.NoError(t, err)
		return raw
	}
	addVersion := func(version, status string) {
		t.Helper()
		v, err := q.CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{ID: ids.New(ids.AgentVersion), AgentID: agent.ID, Version: version, Packages: packages(version)})
		require.NoError(t, err)
		_, err = q.UpdateAgentVersionStatus(ctx, sqlc.UpdateAgentVersionStatusParams{ID: v.ID, Status: status, Channel: optText("stable")})
		require.NoError(t, err)
	}
	addOverride := func(version string) string {
		t.Helper()
		row, err := q.CreateRuntimeCLIOverride(ctx, sqlc.CreateRuntimeCLIOverrideParams{ID: ids.New(ids.CLIOverride), Driver: domain.ProviderDriverCodex, Version: version, Packages: packages(version)})
		require.NoError(t, err)
		return row.ID
	}
	const stable = "90.1.0"
	addVersion(stable, domain.AgentVersionPublished)
	check := func(name, override, warning string) {
		t.Run(name, func(t *testing.T) {
			want, source := stable, domain.VersionSourceVersion
			if override != "" {
				want, source = override, domain.VersionSourceOverride
			}
			channel := "stable"
			view, err := catalog.UpdateTenantAgent(caller, "codex", TenantAgentUpdate{Channel: &channel})
			require.NoError(t, err)
			assert.Equal(t, want, view.EffectiveVersion)
			assert.Equal(t, source, view.EffectiveSource)
			views, err := catalog.ListTenantAgents(caller)
			require.NoError(t, err)
			found := false
			for _, v := range views {
				if v.Agent.Key == "codex" {
					found = true
					assert.Equal(t, want, v.EffectiveVersion)
					assert.Equal(t, source, v.EffectiveSource)
				}
			}
			require.True(t, found)
			preview, err := catalog.PreviewAgentVersionResolution(admin, "codex", nil, "")
			require.NoError(t, err)
			require.Equal(t, rt.Version, preview.RuntimeVersion)
			assert.Equal(t, override, preview.OverrideVersion)
			for _, out := range []AgentVersionResolutionOutcome{preview.DefaultStable, preview.DefaultBeta} {
				assert.Equal(t, want, out.Version)
				assert.Equal(t, source, out.Source)
				assert.Equal(t, warning, out.Warning)
			}
			require.Len(t, preview.Tenants, 1)
			assert.Equal(t, want, preview.Tenants[0].ResolvedVersion)
			assert.Equal(t, source, preview.Tenants[0].Source)
			assert.Equal(t, warning, preview.Tenants[0].Warning)
		})
	}
	_, err = q.UpdateAgentDefinition(ctx, sqlc.UpdateAgentDefinitionParams{
		ID: agent.ID, VersionPolicy: []byte(`{"range":"<91.0.0","auto_publish":"invalid"}`),
	})
	require.NoError(t, err)
	_, err = catalog.PreviewAgentVersionResolution(admin, agent.Key, nil, "")
	require.Error(t, err)
	off := domain.AgentAutoPublishOff
	repaired, err := catalog.UpdateAgent(admin, agent.Key, AgentUpdate{
		VersionPolicy: &domain.AgentVersionPolicyUpdate{AutoPublish: &off},
	})
	require.NoError(t, err)
	require.Equal(t, "<91.0.0", repaired.VersionPolicy.Range)
	high := addOverride("91.0.0")
	check("runtime_rejected", "", "")
	addOverride("90.2.0")
	check("lower_compatible", "90.2.0", "")
	_, err = db.Pool().Exec(ctx, "UPDATE runtime_versions SET agent_constraints=$1 WHERE id=$2", map[string]string{agent.ID: "<90.2.0"}, rt.ID)
	require.NoError(t, err)
	check("legacy_id_restricts_override", "", "")
	_, err = db.Pool().Exec(ctx, "UPDATE runtime_versions SET agent_constraints=$1 WHERE id=$2", map[string]string{agent.Key: "<91.0.0"}, rt.ID)
	require.NoError(t, err)
	require.NoError(t, catalog.DeleteRuntimeCLIOverride(admin, high))
	addVersion("90.2.0", domain.AgentVersionDeprecated)
	check("deprecated", "", "")

	addOverride("90.3.0+aaa")
	blocked := addOverride("90.3+aaa")
	_, err = catalog.BlockRuntimeCLIOverride(admin, blocked, "withdrawn")
	require.NoError(t, err)
	check("override_blocked_alias", "", "")
	addOverride("90.3.0+bbb")
	check("override_different_build", "90.3.0+bbb", "")

	single, err := json.Marshal(domain.AgentPackages{Binary: map[string]domain.BinaryPackage{
		"linux-x64": {URL: "https://example.org/codex.tar.gz", SHA256: strings.Repeat("a", 64), Command: "bin/codex"},
	}})
	require.NoError(t, err)
	_, err = q.CreateRuntimeCLIOverride(ctx, sqlc.CreateRuntimeCLIOverrideParams{ID: ids.New(ids.CLIOverride), Driver: domain.ProviderDriverCodex, Version: "90.4.0", Packages: single})
	require.NoError(t, err)
	check("single_architecture", "", "override_platform_pending")
}

func TestCatalogManagedImageResolutionIntegration(t *testing.T) {
	ctx := t.Context()
	db := openRuntimeRegistrationTestStore(t)
	tenant, _, owner := seedVerificationFixture(t, db)
	q := db.Queries()
	const image = "1.0.0+aaa"
	rt, err := q.CreateRuntimeVersion(ctx, sqlc.CreateRuntimeVersionParams{
		ID: ids.New(ids.RuntimeVersion), Version: "rt-1.0.0", ImageRef: "example.org/runtime@sha256:" + strings.Repeat("b", 64),
		T3Version: "1.0.0", AgentConstraints: []byte("{}"), Features: []string{},
		InstalledClis: []byte(`{"codex":"1.0.0+aaa"}`), ManifestSource: domain.RuntimeManifestSourceManual,
	})
	require.NoError(t, err)
	_, err = q.UpdateRuntimeVersionStatus(ctx, sqlc.UpdateRuntimeVersionStatusParams{ID: rt.ID, Status: "published"})
	require.NoError(t, err)
	require.NoError(t, q.ClearDefaultRuntimeVersion(ctx))
	_, err = q.SetDefaultRuntimeVersion(ctx, rt.ID)
	require.NoError(t, err)
	agent, err := q.GetAgentDefinition(ctx, "codex")
	require.NoError(t, err)
	catalog := NewCatalogService(db, audit.NewRecorder(clock.Real{}), clock.Real{})
	admin := auth.WithIdentity(ctx, auth.Identity{UserID: owner, IsSuperAdmin: true})
	caller := t3HumanCtx(owner, false, tenant, "tenant_admin")

	t.Run("blocked_implicit_image", func(t *testing.T) {
		ov, err := catalog.CreateRuntimeCLIOverride(admin, CreateRuntimeCLIOverrideInput{
			Driver: domain.ProviderDriverCodex, Version: "1.0+aaa", Packages: domain.AgentPackages{NPM: "@openai/codex@1.0+aaa", Integrity: "sha512-" + strings.Repeat("A", 86) + "=="},
		})
		require.NoError(t, err)
		_, err = catalog.BlockRuntimeCLIOverride(admin, ov.ID, "withdrawn")
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, catalog.DeleteRuntimeCLIOverride(admin, ov.ID)) })
		channel := "stable"
		view, err := catalog.UpdateTenantAgent(caller, agent.Key, TenantAgentUpdate{Channel: &channel})
		require.NoError(t, err)
		assert.Equal(t, image, view.ImageVersion)
		assert.Equal(t, domain.VersionSourceNone, view.EffectiveSource)
		list, err := catalog.ListTenantAgents(caller)
		require.NoError(t, err)
		found := false
		for _, v := range list {
			if v.Agent.ID == agent.ID {
				found = true
				assert.Equal(t, domain.VersionSourceNone, v.EffectiveSource)
			}
		}
		require.True(t, found)
		preview, err := catalog.PreviewAgentVersionResolution(admin, agent.Key, nil, "")
		require.NoError(t, err)
		assert.Equal(t, image, preview.ImageVersion)
		assert.Equal(t, domain.VersionSourceNone, preview.DefaultStable.Source)
		assert.Equal(t, domain.VersionSourceNone, preview.DefaultBeta.Source)
		require.Len(t, preview.Tenants, 1)
		assert.Equal(t, domain.VersionSourceNone, preview.Tenants[0].Source)
	})

	for _, tc := range []struct {
		name, version, status, channel, compatible string
		tenantChannel, pin, tenantRange            string
		stable, beta, tenantImage                  bool
	}{
		{name: "implicit", stable: true, beta: true, tenantImage: true},
		{name: "deprecated", version: image, status: domain.AgentVersionDeprecated},
		{name: "beta_only", version: image, channel: "beta", beta: true},
		{name: "beta_tenant", version: image, channel: "beta", tenantChannel: "beta", beta: true, tenantImage: true},
		{name: "runtime", version: image, compatible: ">=rt-9.0.0"},
		{name: "deprecated_alias", version: "1.0+aaa", status: domain.AgentVersionDeprecated},
		{name: "blocked_alias", version: "1.0+aaa", status: domain.AgentVersionBlocked},
		{name: "runtime_alias", version: "1.0+aaa", compatible: ">=rt-9.0.0"},
		{name: "different_build", version: "1.0.0+bbb", status: domain.AgentVersionDeprecated, stable: true, beta: true, tenantImage: true},
		{name: "pin_beta", version: image, channel: "beta", pin: image, beta: true, tenantImage: true},
		{name: "incompatible_other_pin", version: "2.0.0", compatible: ">=rt-9.0.0", pin: "2.0.0", stable: true, beta: true},
		{name: "tenant_range", version: image, tenantRange: ">=2.0.0", stable: true, beta: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.version != "" {
				v, err := q.CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{
					ID: ids.New(ids.AgentVersion), AgentID: agent.ID, Version: tc.version,
					CompatibleRuntime: tc.compatible, Packages: []byte("{}"),
				})
				require.NoError(t, err)
				t.Cleanup(func() {
					_, err := db.Pool().Exec(ctx, "DELETE FROM agent_versions WHERE id = $1", v.ID)
					require.NoError(t, err)
				})
				if tc.status == "" {
					tc.status = domain.AgentVersionPublished
				}
				if tc.channel == "" {
					tc.channel = "stable"
				}
				_, err = q.UpdateAgentVersionStatus(ctx, sqlc.UpdateAgentVersionStatusParams{ID: v.ID, Status: tc.status, Channel: optText(tc.channel)})
				require.NoError(t, err)
			}
			if tc.tenantChannel == "" {
				tc.tenantChannel = "stable"
			}
			view, err := catalog.UpdateTenantAgent(caller, "codex", TenantAgentUpdate{
				Channel: &tc.tenantChannel, PinnedVersion: &tc.pin, VersionRange: &tc.tenantRange,
			})
			require.NoError(t, err)
			versions, err := q.ListAgentVersions(ctx, agent.ID)
			require.NoError(t, err)
			var row sqlc.TenantAgent
			err = catalog.tenantAgents(caller, func(q *sqlc.Queries, tenantID, _ string) error {
				var readErr error
				row, readErr = q.GetTenantAgent(ctx, sqlc.GetTenantAgentParams{TenantID: tenantID, AgentID: agent.ID})
				return readErr
			})
			require.NoError(t, err)
			check := func(config sqlc.TenantAgent, allowed bool, source, version string) {
				t.Helper()
				plan, err := newAgentDeliveryPlan(agent, config, versions, runtimeVersionContextFromRow(rt), []string{"linux-arm64"}, nil, true)
				require.NoError(t, err)
				actual, _ := plan.resolve("", "", true)
				wantSource, wantVersion := domain.VersionSourceNone, ""
				if allowed {
					wantSource, wantVersion = domain.VersionSourceImage, image
				}
				require.Equal(t, wantSource, actual.Source)
				assert.Equal(t, actual.Source, source)
				assert.Equal(t, wantVersion, version)
			}
			assert.Equal(t, image, view.ImageVersion)
			check(row, tc.tenantImage, view.EffectiveSource, view.EffectiveVersion)
			views, err := catalog.ListTenantAgents(caller)
			require.NoError(t, err)
			found := false
			for _, listed := range views {
				if listed.Agent.Key == agent.Key {
					found = true
					check(row, tc.tenantImage, listed.EffectiveSource, listed.EffectiveVersion)
				}
			}
			require.True(t, found)
			preview, err := catalog.PreviewAgentVersionResolution(admin, "codex", nil, "")
			require.NoError(t, err)
			assert.Equal(t, image, preview.ImageVersion)
			check(sqlc.TenantAgent{Channel: "stable"}, tc.stable, preview.DefaultStable.Source, preview.DefaultStable.Version)
			check(sqlc.TenantAgent{Channel: "beta"}, tc.beta, preview.DefaultBeta.Source, preview.DefaultBeta.Version)
			require.Len(t, preview.Tenants, 1)
			out := preview.Tenants[0]
			assert.Equal(t, tc.pin, out.PinnedVersion)
			assert.Equal(t, tc.tenantRange, out.VersionRange)
			check(row, tc.tenantImage, out.Source, out.ResolvedVersion)
			if tc.pin == image {
				trial := ">=2.0.0"
				narrow, err := catalog.PreviewAgentVersionResolution(admin, "codex", &trial, "stable")
				require.NoError(t, err)
				require.Len(t, narrow.Tenants, 1)
				assert.Equal(t, domain.VersionSourceNone, narrow.Tenants[0].Source)
				assert.Equal(t, domain.VersionWarningNoCompatible, narrow.Tenants[0].Warning)

				emptyRange := ""
				reset, err := catalog.PreviewAgentVersionResolution(admin, "codex", &emptyRange, "")
				require.NoError(t, err)
				require.Len(t, reset.Tenants, 1)
				check(row, true, reset.Tenants[0].Source, reset.Tenants[0].ResolvedVersion)

				matching := "=1.0.0"
				ranged, err := catalog.UpdateTenantAgent(caller, "codex", TenantAgentUpdate{VersionRange: &matching})
				require.NoError(t, err)
				assert.Empty(t, ranged.PinnedVersion)
				assert.Equal(t, matching, ranged.VersionRange)
				assert.Equal(t, domain.VersionSourceNone, ranged.EffectiveSource)
				repinned, err := catalog.UpdateTenantAgent(caller, "codex", TenantAgentUpdate{PinnedVersion: &tc.pin})
				require.NoError(t, err)
				assert.Empty(t, repinned.VersionRange)
				assert.Equal(t, image, repinned.PinnedVersion)
				check(row, true, repinned.EffectiveSource, repinned.EffectiveVersion)
			}
		})
	}

	const (
		pin          = "8.1.0+aaa"
		alias        = "8.1+aaa"
		fallback     = "8.0.0"
		excludeImage = ">=2.0.0"
	)
	for _, tc := range []struct {
		name, platformRange, tenantRange, constraint string
		pinned, blocked                              string
		aliasFirst, ready                            bool
		want                                         string
	}{
		{name: "implicit_platform", platformRange: excludeImage},
		{name: "implicit_tenant", tenantRange: excludeImage},
		{name: "implicit_runtime", constraint: excludeImage},
		{name: "implicit_boundary", platformRange: ">=1.0.0", tenantRange: "<=1.0.0", constraint: "=1.0.0", want: image},
		{name: "blocked_alias_package", pinned: pin, blocked: alias, ready: true, want: fallback},
		{name: "blocked_alias_first", pinned: pin, blocked: alias, aliasFirst: true, ready: true, want: fallback},
		{name: "blocked_reverse_spelling", pinned: alias, blocked: pin, ready: true, want: fallback},
		{name: "blocked_direct", pinned: pin, blocked: pin, ready: true, want: fallback},
		{name: "blocked_image_only", pinned: pin, blocked: alias, want: image},
		{name: "blocked_no_candidate", pinned: pin, blocked: alias, platformRange: excludeImage},
		{name: "blocked_runtime_excludes_image", pinned: pin, blocked: alias, constraint: excludeImage},
		{name: "blocked_package_in_range", pinned: pin, blocked: alias, constraint: excludeImage, ready: true, want: fallback},
		{name: "blocked_all_excluded", pinned: pin, blocked: alias, platformRange: ">=8.1.0", ready: true},
		{name: "blocked_same_image", pinned: image, blocked: "1.0+aaa"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy, err := json.Marshal(map[string]string{"range": tc.platformRange})
			require.NoError(t, err)
			current, err := q.UpdateAgentDefinition(ctx, sqlc.UpdateAgentDefinitionParams{ID: agent.ID, VersionPolicy: policy})
			require.NoError(t, err)
			runtime := rt
			runtime.AgentConstraints, err = json.Marshal(map[string]string{"codex": tc.constraint})
			require.NoError(t, err)
			_, err = db.Pool().Exec(ctx, "UPDATE runtime_versions SET agent_constraints=$1 WHERE id=$2", runtime.AgentConstraints, rt.ID)
			require.NoError(t, err)

			publish := func(version string) string {
				t.Helper()
				packages, err := json.Marshal(domain.AgentPackages{NPM: "@openai/codex@" + version, Integrity: "sha512-" + strings.Repeat("A", 86) + "=="})
				require.NoError(t, err)
				v, err := q.CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{ID: ids.New(ids.AgentVersion), AgentID: agent.ID, Version: version, Packages: packages})
				require.NoError(t, err)
				t.Cleanup(func() {
					_, err := db.Pool().Exec(ctx, "DELETE FROM agent_versions WHERE id=$1", v.ID)
					require.NoError(t, err)
				})
				_, err = q.UpdateAgentVersionStatus(ctx, sqlc.UpdateAgentVersionStatusParams{ID: v.ID, Status: domain.AgentVersionPublished, Channel: optText("stable")})
				require.NoError(t, err)
				return v.ID
			}
			if tc.ready {
				publish(fallback)
			}
			var row sqlc.TenantAgent
			row.Channel = "stable"
			row.VersionRange = tc.tenantRange
			if tc.pinned != "" {
				var blockID string
				if tc.aliasFirst {
					blockID = publish(tc.blocked)
				}
				row.PinnedVersionID = text(publish(tc.pinned))
				before, err := catalog.UpdateTenantAgent(caller, "codex", TenantAgentUpdate{PinnedVersion: &tc.pinned})
				require.NoError(t, err)
				require.Equal(t, tc.pinned, before.EffectiveVersion)
				if tc.blocked == tc.pinned {
					blockID = row.PinnedVersionID.String
				} else if !tc.aliasFirst {
					blockID = publish(tc.blocked)
				}
				_, err = q.UpdateAgentVersionStatus(ctx, sqlc.UpdateAgentVersionStatusParams{ID: blockID, Status: domain.AgentVersionBlocked})
				require.NoError(t, err)
				_, err = catalog.UpdateTenantAgent(caller, "codex", TenantAgentUpdate{PinnedVersion: &tc.pinned})
				require.Error(t, err)
			}
			versions, err := q.ListAgentVersions(ctx, agent.ID)
			require.NoError(t, err)
			deliver := func(config sqlc.TenantAgent) AgentVersionResolutionOutcome {
				t.Helper()
				plan, err := newAgentDeliveryPlan(current, config, versions, runtimeVersionContextFromRow(runtime), []string{"linux-arm64"}, nil, true)
				require.NoError(t, err)
				res, _ := plan.resolve("", "", true)
				if res.Source == domain.VersionSourceNone {
					return AgentVersionResolutionOutcome{Source: domain.VersionSourceNone, Warning: domain.VersionWarningNoCompatible}
				}
				return AgentVersionResolutionOutcome{Source: res.Source, Version: res.Candidate.Version}
			}
			want := deliver(row)
			require.Equal(t, tc.want, want.Version)
			checkView := func(view TenantAgentView) {
				t.Helper()
				assert.Equal(t, tc.pinned, view.PinnedVersion)
				assert.Equal(t, image, view.ImageVersion)
				assert.Equal(t, want.Source, view.EffectiveSource)
				assert.Equal(t, want.Version, view.EffectiveVersion)
			}
			update := TenantAgentUpdate{Channel: &row.Channel}
			if tc.pinned == "" {
				update.VersionRange = &tc.tenantRange
				update.PinnedVersion = &tc.pinned
			}
			view, err := catalog.UpdateTenantAgent(caller, "codex", update)
			require.NoError(t, err)
			checkView(view)
			views, err := catalog.ListTenantAgents(caller)
			require.NoError(t, err)
			found := false
			for _, listed := range views {
				if listed.Agent.Key == agent.Key {
					checkView(listed)
					found = true
				}
			}
			require.True(t, found)
			preview, err := catalog.PreviewAgentVersionResolution(admin, "codex", nil, "")
			require.NoError(t, err)
			assert.Equal(t, deliver(sqlc.TenantAgent{Channel: "stable"}), preview.DefaultStable)
			assert.Equal(t, deliver(sqlc.TenantAgent{Channel: "beta"}), preview.DefaultBeta)
			require.Len(t, preview.Tenants, 1)
			out := preview.Tenants[0]
			assert.Equal(t, tc.pinned, out.PinnedVersion)
			assert.Equal(t, want, AgentVersionResolutionOutcome{Source: out.Source, Version: out.ResolvedVersion, Warning: out.Warning})
		})
	}
}
