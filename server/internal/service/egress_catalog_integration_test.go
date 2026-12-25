//go:build integration

package service

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestEgressCatalogManagedDomains(t *testing.T) {
	ctx := t.Context()
	db := openRuntimeRegistrationTestStore(t)
	f := seedProviderPolicyFixture(t, db)
	q := db.Queries()
	egress := &EgressService{store: db}
	_, err := q.UpdateAgentPackageSettings(ctx, []byte(`{"cli_source":"managed"}`))
	require.NoError(t, err)
	acp, err := q.GetAgentDefinition(ctx, "qwen-code")
	require.NoError(t, err)
	require.Equal(t, domain.AgentKindACP, acp.Kind)

	const suffix = ".catalog.example.org"
	add := func(agent sqlc.AgentDefinition, version, status, compatible string, hosts map[string]string) string {
		t.Helper()
		pkgs := domain.AgentPackages{Binary: map[string]domain.BinaryPackage{}}
		for platform, host := range hosts {
			pkgs.Binary[platform] = domain.BinaryPackage{
				URL: "https://" + host + suffix + "/cli.tar.gz", SHA256: strings.Repeat("a", 64), Command: "bin/" + agent.Executable,
			}
		}
		raw, err := json.Marshal(pkgs)
		require.NoError(t, err)
		v, err := q.CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{
			ID: ids.New(ids.AgentVersion), AgentID: agent.ID, Version: version, CompatibleRuntime: compatible, Packages: raw,
		})
		require.NoError(t, err)
		_, err = q.UpdateAgentVersionStatus(ctx, sqlc.UpdateAgentVersionStatusParams{
			ID: v.ID, Status: status, Channel: optText("stable"),
		})
		require.NoError(t, err)
		return v.ID
	}
	check := func(name, tenant, project string, want ...string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			rules, err := egress.BuildEgressRules(ctx, tenant, project, time.Now())
			require.NoError(t, err)
			require.NotNil(t, rules)
			var got []string
			for _, rule := range rules.GetRules() {
				if rule.GetAction() == "allow" && strings.HasSuffix(rule.GetDomain(), suffix) {
					assert.Contains(t, rule.GetPorts(), uint32(443))
					got = append(got, strings.TrimSuffix(rule.GetDomain(), suffix))
				}
			}
			assert.ElementsMatch(t, want, got)
		})
	}
	upgradePolicy := domain.TenantAgentUpgradeFollowLatest
	configure := func(agentID string, enabled bool, pin, versionRange string) {
		t.Helper()
		require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: f.tenantA}, func(q *sqlc.Queries) error {
			_, err := q.UpsertTenantAgent(ctx, sqlc.UpsertTenantAgentParams{
				TenantID: f.tenantA, AgentID: agentID, Enabled: enabled, Channel: "stable",
				PinnedVersionID: optText(pin), VersionRange: versionRange, UpgradePolicy: upgradePolicy,
			})
			return err
		}))
	}
	preset := func(enabled bool) {
		t.Helper()
		require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: f.tenantA}, func(q *sqlc.Queries) error {
			return q.SetEgressPresetSetting(ctx, sqlc.SetEgressPresetSettingParams{
				TenantID: f.tenantA, Preset: domain.PresetAgentPackages, Enabled: enabled, UpdatedBy: f.adminA,
			})
		}))
	}

	preset(true)
	old := add(acp, "90.1.0", domain.AgentVersionPublished, "", map[string]string{"linux-x64": "acp-old"})
	check("never_enabled", f.tenantA, f.projectA)
	configure(acp.ID, true, "", "")
	check("enabled", f.tenantA, f.projectA, "acp-old")
	check("other_tenant_never_enabled", f.tenantB, "")
	setProviderB := func(enabled bool) {
		t.Helper()
		require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: f.tenantB}, func(q *sqlc.Queries) error {
			_, err := q.UpsertTenantProvider(ctx, sqlc.UpsertTenantProviderParams{
				TenantID: f.tenantB, Driver: domain.ProviderDriverACPRegistry, AcpKey: acp.Key,
				Enabled: enabled, ConfigOverrides: []byte("{}"), UpdatedBy: optText(f.adminB),
			})
			return err
		}))
	}
	setProviderB(true)
	preset(false)
	check("preset_off", f.tenantA, f.projectA)
	check("other_tenant_provider_on", f.tenantB, "", "acp-old")
	setProviderB(false)
	check("other_tenant_provider_off", f.tenantB, "")
	preset(true)
	check("preset_restored", f.tenantA, f.projectA, "acp-old")
	latest := add(acp, "90.2.0+aaa", domain.AgentVersionPublished, "", map[string]string{"linux-x64": "acp-new"})
	check("latest", f.tenantA, f.projectA, "acp-new")
	configure(acp.ID, true, old, "")
	check("pinned", f.tenantA, f.projectA, "acp-old")
	configure(acp.ID, true, "", ">=91.0.0")
	check("no_effective_version", f.tenantA, f.projectA)
	configure(acp.ID, true, "", "")
	add(acp, "90.2+aaa", domain.AgentVersionBlocked, "", map[string]string{"linux-x64": "acp-block"})
	check("acp_same_build_block", f.tenantA, f.projectA, "acp-old")
	configure(acp.ID, true, latest, "")
	check("blocked_pin_alias_fallback", f.tenantA, f.projectA, "acp-old")
	configure(acp.ID, false, "", "")
	check("disabled", f.tenantA, f.projectA)
	check("next_sync", f.tenantA, f.projectA)

	for _, id := range []string{old, latest} {
		_, err := q.UpdateAgentVersionStatus(ctx, sqlc.UpdateAgentVersionStatusParams{ID: id, Status: domain.AgentVersionBlocked})
		require.NoError(t, err)
	}

	instanceID := ids.New(ids.Instance)
	rt, err := q.CreateRuntimeVersion(ctx, sqlc.CreateRuntimeVersionParams{
		ID: ids.New(ids.RuntimeVersion), Version: "rt-1.0.0", ImageRef: "example.org/runtime@sha256:" + strings.Repeat("a", 64),
		T3Version: "1.0.0", AgentConstraints: []byte(`{"codex":"<91.0.0"}`), Features: []string{"agent-packages"},
		InstalledClis: []byte("{}"), ManifestSource: domain.RuntimeManifestSourceManual,
	})
	require.NoError(t, err)
	_, err = q.UpdateRuntimeVersionStatus(ctx, sqlc.UpdateRuntimeVersionStatusParams{ID: rt.ID, Status: domain.RuntimePublished})
	require.NoError(t, err)
	require.NoError(t, q.ClearDefaultRuntimeVersion(ctx))
	_, err = q.SetDefaultRuntimeVersion(ctx, rt.ID)
	require.NoError(t, err)
	require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: f.tenantA}, func(q *sqlc.Queries) error {
		target := ids.New(ids.Target)
		if _, err := q.CreateTarget(ctx, sqlc.CreateTargetParams{
			ID: target, TenantID: f.tenantA, Name: "arm", Type: "docker", Labels: []byte("{}"), MinSandboxLevel: "standard", AccessMode: "agent",
		}); err != nil {
			return err
		}
		if err := q.CreateTargetNode(ctx, sqlc.CreateTargetNodeParams{
			ID: ids.New(ids.Node), TenantID: f.tenantA, TargetID: target, Hostname: "arm", AgentVersion: "test", Arch: "arm64",
		}); err != nil {
			return err
		}
		_, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instanceID, TenantID: f.tenantA, ProjectID: f.projectA, OwnerID: f.adminA, TargetID: optText(target),
			Name: "managed-egress", InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rt.ID, Image: rt.ImageRef, SandboxLevel: "standard",
		})
		return err
	}))
	configure(acp.ID, true, "", "")
	add(acp, "90.3.0", domain.AgentVersionPublished, "", map[string]string{"linux-arm64": "acp-arm", "linux-x64": "acp-x64"})
	add(acp, "90.4.0", domain.AgentVersionPublished, ">=9.0.0", map[string]string{"linux-arm64": "acp-incompatible"})
	check("acp_runtime_and_arch", f.tenantA, f.projectA, "acp-arm")
	require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: f.tenantA}, func(q *sqlc.Queries) error {
		_, err := q.SetInstanceResolvedAgentVersions(ctx, sqlc.SetInstanceResolvedAgentVersionsParams{
			TenantID: f.tenantA, ID: instanceID, ResolvedAgentVersions: memberAgentVersionsJSON(map[string]string{acp.Key: "90.3.0"}),
		})
		return err
	}))
	add(acp, "90.5.0", domain.AgentVersionPublished, "", map[string]string{"linux-arm64": "acp-next"})
	check("follow_latest", f.tenantA, f.projectA, "acp-next")
	upgradePolicy = domain.TenantAgentUpgradeKeep
	configure(acp.ID, true, "", "")
	check("keep_and_fresh", f.tenantA, f.projectA, "acp-arm", "acp-next")
	configure(acp.ID, true, "", ">=90.5.0")
	check("keep_out_of_range", f.tenantA, f.projectA, "acp-next")
	upgradePolicy = domain.TenantAgentUpgradeFollowLatest
	configure(acp.ID, false, "", "")
	codex, err := q.GetAgentDefinition(ctx, "codex")
	require.NoError(t, err)
	configure(codex.ID, true, "", ">=90.0.0")
	add(codex, "90.1.0+ok", domain.AgentVersionPublished, "", map[string]string{"linux-arm64": "allowed", "linux-x64": "other-arch"})
	add(codex, "90.1.0+bad", domain.AgentVersionPublished, "", map[string]string{"linux-arm64": "alias"})
	add(codex, "90.1+bad", domain.AgentVersionBlocked, "", map[string]string{"linux-arm64": "blocked"})
	add(codex, "89.0.0", domain.AgentVersionPublished, "", map[string]string{"linux-arm64": "tenant-range"})
	add(codex, "91.0.0", domain.AgentVersionPublished, "", map[string]string{"linux-arm64": "runtime-range"})
	add(codex, "90.2.0", domain.AgentVersionPublished, ">=rt-9.0.0", map[string]string{"linux-arm64": "incompatible"})
	add(codex, "90.3.0", domain.AgentVersionPublished, "", map[string]string{"linux-x64": "x64-only"})
	check("builtin_eligible_only", f.tenantA, f.projectA, "allowed")
	setConstraints := func(constraints map[string]string) {
		t.Helper()
		_, err := db.Pool().Exec(ctx, "UPDATE runtime_versions SET agent_constraints=$1 WHERE id=$2", constraints, rt.ID)
		require.NoError(t, err)
	}
	setConstraints(map[string]string{codex.ID: "<91.0.0"})
	check("legacy_id", f.tenantA, f.projectA, "allowed")
	setConstraints(map[string]string{codex.ID: "<91.0.0", codex.Key: "<92.0.0"})
	check("conflicting_alias", f.tenantA, f.projectA)
	setConstraints(map[string]string{codex.Key: "<91.0.0"})
	configure(codex.ID, false, "", ">=90.1.0 <90.2.0")
	check("builtin_in_range", f.tenantA, f.projectA, "allowed")
	configure(codex.ID, false, "", ">=92.0.0")
	check("builtin_no_candidate", f.tenantA, f.projectA)
	configure(codex.ID, true, "", ">=90.0.0")
	preset(false)
	check("catalog_preset_off", f.tenantA, f.projectA)
}
