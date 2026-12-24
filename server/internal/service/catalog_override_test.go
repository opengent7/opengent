package service

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestCatalogACPInvalidPolicy(t *testing.T) {
	a := sqlc.AgentDefinition{ID: "agent", Key: domain.QwenCodeKey, Kind: domain.AgentKindACP, Acp: []byte("{}")}
	row := sqlc.TenantAgent{Enabled: true}
	catalog := agentDeliveryCatalog{byAgent: map[string]sqlc.TenantAgent{a.ID: row}, versions: []sqlc.AgentVersion{
		{ID: "one", AgentID: a.ID, Version: "1.9.0", Status: domain.AgentVersionPublished},
		{ID: "two", AgentID: a.ID, Version: "2.0.0", Status: domain.AgentVersionPublished},
	}}
	for _, tc := range []struct{ raw, want string }{
		{`{"range":"<2.0.0","auto_publish":"invalid","cooldown_hours":48}`, ""},
		{`{"range":true}`, ""},
		{`{"range":null}`, ""},
		{`null`, ""},
		{`{"range":"invalid"}`, ""},
		{`{}`, "2.0.0"},
		{`{"range":"<2.0.0"}`, "1.9.0"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			a.VersionPolicy = []byte(tc.raw)
			catalog.agents = []sqlc.AgentDefinition{a}
			agents, err := catalog.resolveACPAgents(nil, runtimeVersionContext{}, nil)
			view, viewErr := tenantAgentView(a, row, true, catalog.versions, nil, runtimeVersionContext{}, "")
			if tc.want == "" {
				assert.Error(t, err)
				assert.Empty(t, agents)
				require.NoError(t, viewErr)
				assert.Equal(t, domain.VersionSourceNone, view.EffectiveSource)
				assert.Empty(t, view.EffectiveVersion)
				disabled := []sqlc.TenantProvider{{Driver: domain.ProviderDriverACPRegistry, AcpKey: a.Key, Enabled: false}}
				agents, err = catalog.resolveACPAgents(disabled, runtimeVersionContext{}, nil)
				require.NoError(t, err)
				require.Len(t, agents, 1)
				assert.False(t, agents[0].enabled)
				assert.Empty(t, agents[0].version)
				return
			}
			require.NoError(t, err)
			require.NoError(t, viewErr)
			require.Len(t, agents, 1)
			assert.Equal(t, tc.want, agents[0].version)
			assert.Equal(t, tc.want, view.EffectiveVersion)
		})
	}
}

func TestCatalogRuntimeConstraintAliases(t *testing.T) {
	a := sqlc.AgentDefinition{ID: "agt_qwen", Key: domain.QwenCodeKey, Kind: domain.AgentKindACP, Acp: []byte("{}")}
	row := sqlc.TenantAgent{Enabled: true}
	catalog := agentDeliveryCatalog{agents: []sqlc.AgentDefinition{a}, byAgent: map[string]sqlc.TenantAgent{a.ID: row}, versions: []sqlc.AgentVersion{
		{ID: "one", AgentID: a.ID, Version: "1.9.0", Status: domain.AgentVersionPublished},
		{ID: "two", AgentID: a.ID, Version: "2.0.0", Status: domain.AgentVersionPublished},
	}}
	for _, tc := range []struct {
		name        string
		constraints map[string]string
		want        string
	}{
		{"canonical", map[string]string{a.Key: "<2"}, "1.9.0"},
		{"legacy", map[string]string{a.ID: "<2"}, "1.9.0"},
		{"duplicate", map[string]string{a.ID: "<2", a.Key: "<2"}, "1.9.0"},
		{"conflict", map[string]string{a.ID: "<2", a.Key: "<3"}, ""},
		{"other", map[string]string{"agt_other": "<2"}, "2.0.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := runtimeVersionContext{constraints: tc.constraints}
			agents, err := catalog.resolveACPAgents(nil, rt, nil)
			require.NoError(t, err)
			require.Len(t, agents, 1)
			assert.Equal(t, tc.want, agents[0].version)
			view, err := tenantAgentView(a, row, true, catalog.versions, nil, rt, "")
			require.NoError(t, err)
			assert.Equal(t, tc.want, view.EffectiveVersion)
			candidates := buildAgentCandidates(catalog.versions, "")
			assert.Equal(t, tc.want == "2.0.0", memberVersionAllowed(candidates, "two", "2.0.0", "", "", "", "stable", "", rt.agentConstraint(a)))
			assert.Equal(t, tc.want != "", memberVersionAllowed(candidates, "one", "1.9.0", "", "", "", "stable", "", rt.agentConstraint(a)))
		})
	}
}

func TestCatalogOverrideBuildBlocks(t *testing.T) {
	const driver = domain.ProviderDriverCodex
	catalog := agentDeliveryCatalog{agents: []sqlc.AgentDefinition{{ID: "codex", Key: "codex", Kind: domain.AgentKindBuiltin}}}
	rt := agentDeliveryRuntime{platforms: []string{"linux-x64"}}
	published := func(version string) sqlc.RuntimeCliOverride {
		raw, err := json.Marshal(domain.AgentPackages{NPM: "@openai/codex@" + version, Integrity: "sha512-" + strings.Repeat("A", 86) + "=="})
		require.NoError(t, err)
		return sqlc.RuntimeCliOverride{Driver: driver, Version: version, Status: domain.CLIOverrideStatusPublished, Packages: raw}
	}
	for _, tc := range []struct{ name, version, blocked, blockedDriver, want string }{
		{"blocked_short", "8.1.0+aaa", "8.1+aaa", driver, ""},
		{"blocked_long", "8.1+aaa", "8.1.0+aaa", driver, ""},
		{"different_build", "8.1.0+bbb", "8.1+aaa", driver, "8.1.0+bbb"},
		{"different_driver", "8.1.0+aaa", "8.1+aaa", domain.ProviderDriverClaudeAgent, "8.1.0+aaa"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []sqlc.RuntimeCliOverride{published("8.0.0"), published(tc.version), {Driver: tc.blockedDriver, Version: tc.blocked, Status: domain.CLIOverrideStatusBlocked}}
			for range 2 {
				for _, scope := range []*agentDeliveryCatalog{&catalog, nil} {
					selected := selectCLIOverrides(rows, rt, scope)
					var versions []string
					for _, row := range selected {
						versions = append(versions, row.Version)
					}
					if tc.want == "" {
						assert.Empty(t, versions)
					} else {
						assert.Equal(t, []string{tc.want}, versions)
					}
				}
				assert.Equal(t, tc.want, catalogOverrides(rows, rt.runtimeVersionContext, catalog)["codex"].version)
				slices.Reverse(rows)
			}
		})
	}
}

func TestCatalogOverrideEligibility(t *testing.T) {
	const version = "8.1.0+aaa"
	agent := sqlc.AgentDefinition{ID: "codex", Key: "codex", Kind: domain.AgentKindBuiltin}
	raw, err := json.Marshal(domain.AgentPackages{NPM: "@openai/codex@" + version, Integrity: "sha512-" + strings.Repeat("A", 86) + "=="})
	require.NoError(t, err)
	for _, tc := range []struct {
		name, status, alias, compatible string
		packages                        []byte
		want                            string
	}{
		{"catalog_block", domain.AgentVersionBlocked, "8.1+aaa", "", raw, ""},
		{"catalog_deprecated", domain.AgentVersionDeprecated, "8.1+aaa", "", raw, ""},
		{"catalog_runtime", domain.AgentVersionPublished, "8.1+aaa", ">=2.0.0", raw, ""},
		{"catalog_sibling", domain.AgentVersionBlocked, "8.1+bbb", "", raw, version},
		{"missing_integrity", "", "", "", []byte(`{"npm":"@openai/codex@8.1.0+aaa"}`), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := agentDeliveryCatalog{agents: []sqlc.AgentDefinition{agent}, versions: []sqlc.AgentVersion{{AgentID: agent.ID, Version: tc.alias, Status: tc.status, CompatibleRuntime: tc.compatible}}}
			rows := []sqlc.RuntimeCliOverride{{Driver: domain.ProviderDriverCodex, Version: version, Status: domain.CLIOverrideStatusPublished, Packages: tc.packages}}
			got := catalogOverrides(rows, runtimeVersionContext{version: "1.0.0"}, catalog)["codex"]
			assert.Equal(t, catalogOverride{version: tc.want}, got)
		})
	}
}
