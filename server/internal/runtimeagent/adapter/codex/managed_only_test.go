package codex

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

func TestManagedOnlyCapabilities(t *testing.T) {
	for _, managedOnly := range []bool{false, true} {
		name := "personal allowed"
		if managedOnly {
			name = "managed only"
		}
		t.Run(name, func(t *testing.T) {
			e := capsync.Env{Home: t.TempDir(), Runner: &fakeRunner{}, Report: &capsync.Report{}}
			skill := func(name string) capsync.Skill {
				return capsync.Skill{ID: "skl_" + name, Name: name, Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "platform"})}
			}
			plan := capsync.Plan{Plugins: []capsync.Plugin{{Name: "managed", Agent: Agent, Tag: "1", Zip: zipOf(t, map[string]string{".codex-plugin/plugin.json": `{"name":"managed"}`})}}, Skills: []capsync.Skill{skill("managed")}, MCP: []capsync.MCP{{Name: "managed", Kind: "stdio", Command: "platform"}}}
			require.NoError(t, ApplyCapabilities(context.Background(), e, plan))
			for _, name := range []string{"personal", "collision"} {
				require.NoError(t, os.MkdirAll(e.Path(SkillsDir+"/"+name), 0o700))
				require.NoError(t, os.WriteFile(e.Path(SkillsDir+"/"+name+"/SKILL.md"), []byte("member"), 0o600))
			}
			require.NoError(t, os.MkdirAll(e.Path(SharedSkillsDir+"/shared-personal"), 0o700))
			require.NoError(t, os.WriteFile(e.Path(ConfigPath), []byte(`approval_policy = "on-request"
[mcp_servers.managed]
command = "tampered"
[mcp_servers.personal]
token = "secret-value"
[mcp_servers.collision]
command = "member"
[model_providers.personal]
name = "keep"
[plugins."personal@market"]
enabled = true
custom = "keep"
[plugins."managed@opengent"]
enabled = true
[plugins."disabled@market"]
enabled = false
`), 0o600))
			plan.ManagedOnly = managedOnly
			plan.Skills = append(plan.Skills, skill("collision"))
			plan.MCP = append(plan.MCP, capsync.MCP{Name: "collision", Kind: "stdio", Command: "platform"})
			require.NoError(t, ApplyCapabilities(context.Background(), e, plan))
			require.Empty(t, e.Report.Failures)
			require.FileExists(t, e.Path(SkillsDir+"/managed/"+capsync.MarkerFile))
			cfg := readTOML(t, e.Path(ConfigPath))
			require.Equal(t, "on-request", cfg["approval_policy"])
			require.Contains(t, cfg["model_providers"].(map[string]any), "personal")
			servers := cfg["mcp_servers"].(map[string]any)
			require.Equal(t, "platform", servers["managed"].(map[string]any)["command"])
			plugins := cfg["plugins"].(map[string]any)
			require.Equal(t, true, plugins["managed@opengent"].(map[string]any)["enabled"])
			require.Equal(t, false, plugins["disabled@market"].(map[string]any)["enabled"])
			personal := plugins["personal@market"].(map[string]any)
			require.Equal(t, "keep", personal["custom"])
			require.Equal(t, !managedOnly, personal["enabled"])
			if managedOnly {
				require.NotContains(t, servers, "personal")
				require.Equal(t, "platform", servers["collision"].(map[string]any)["command"])
				require.NoDirExists(t, e.Path(SharedSkillsDir+"/shared-personal"))
			} else {
				require.Contains(t, servers, "personal")
				require.DirExists(t, e.Path(SharedSkillsDir+"/shared-personal"))
			}
			if managedOnly {
				require.NoDirExists(t, e.Path(SkillsDir+"/personal"))
				require.FileExists(t, e.Path(SkillsDir+"/collision/"+capsync.MarkerFile))
				require.ElementsMatch(t, []string{Agent + " skill personal", Agent + " skill collision", Agent + " skill shared-personal", Agent + " mcp personal", Agent + " mcp collision", Agent + " plugin personal@market"}, e.Report.Removed)
			} else {
				require.DirExists(t, e.Path(SkillsDir+"/personal"))
				require.NoFileExists(t, e.Path(SkillsDir+"/collision/"+capsync.MarkerFile))
				require.Empty(t, e.Report.Removed)
			}
			e.Report.Removed = nil
			require.NoError(t, ApplyCapabilities(context.Background(), e, plan))
			require.Empty(t, e.Report.Removed, "a repeated sync must not audit already disabled entries")
			// Detection runs again even when the desired plan did not change.
			require.NoError(t, os.MkdirAll(e.Path(SkillsDir+"/new-personal"), 0o700))
			require.NoError(t, ApplyCapabilities(context.Background(), e, plan))
			if managedOnly {
				require.Equal(t, []string{Agent + " skill new-personal"}, e.Report.Removed)
			} else {
				require.Empty(t, e.Report.Removed)
			}
		})
	}
}

func TestManagedOnlyDisablesUnknownPlatformPlugin(t *testing.T) {
	e := capsync.Env{Home: t.TempDir(), Runner: &fakeRunner{}, Report: &capsync.Report{}}
	require.NoError(t, os.MkdirAll(e.Path(".codex"), 0o700))
	require.NoError(t, os.WriteFile(e.Path(".codex/config.toml"), []byte(`[plugins."forged@opengent"]
enabled = true
[plugins."ordinary@personal"]
enabled = true
`), 0o600))
	require.NoError(t, ApplyCapabilities(context.Background(), e, capsync.Plan{ManagedOnly: true}))
	require.ElementsMatch(t, []string{Agent + " plugin forged@opengent", Agent + " plugin ordinary@personal"}, e.Report.Removed)
	e.Report.Removed = nil
	require.NoError(t, ApplyCapabilities(context.Background(), e, capsync.Plan{ManagedOnly: true}))
	require.Empty(t, e.Report.Removed)
}
