package claudecode

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

func TestManagedOnlyDisablesProjectPluginOverrides(t *testing.T) {
	e := capsync.Env{Home: t.TempDir(), Runner: &fakeRunner{}, Report: &capsync.Report{}}
	installedProject, knownProject := t.TempDir(), t.TempDir()
	for _, project := range []string{installedProject, knownProject} {
		projectEnv := capsync.Env{Home: project}
		require.NoError(t, os.MkdirAll(projectEnv.Path(".claude"), 0o700))
		for _, rel := range []string{".claude/settings.json", ".claude/settings.local.json"} {
			require.NoError(t, os.WriteFile(projectEnv.Path(rel), []byte(`{"enabledPlugins":{"personal@market":true,"managed@opengent":true}}`), 0o600))
		}
	}
	require.NoError(t, os.MkdirAll(e.Path(".claude/plugins"), 0o700))
	state, err := json.Marshal(map[string]any{"plugins": map[string]any{"personal@market": []any{map[string]any{"scope": "project", "projectPath": installedProject}}}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(e.Path(".claude/plugins/installed_plugins.json"), state, 0o600))
	config, err := json.Marshal(map[string]any{"projects": map[string]any{knownProject: map[string]any{}}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(e.Path(UserConfig), config, 0o600))
	require.NoError(t, ApplyCapabilities(context.Background(), e, capsync.Plan{ManagedOnly: true, Plugins: []capsync.Plugin{{Name: "managed", Agent: Agent, Tag: "1", Zip: zipOf(t, map[string]string{".claude-plugin/plugin.json": `{"name":"managed"}`})}}}))
	for _, project := range []string{installedProject, knownProject} {
		projectEnv := capsync.Env{Home: project}
		for _, rel := range []string{".claude/settings.json", ".claude/settings.local.json"} {
			plugins := readJSON(t, projectEnv.Path(rel))["enabledPlugins"].(map[string]any)
			require.Equal(t, false, plugins["personal@market"])
			require.Equal(t, true, plugins["managed@opengent"])
		}
	}
	require.Contains(t, e.Report.Removed, "claude-code plugin personal@market")
	e.Report.Removed = nil
	require.NoError(t, ApplyCapabilities(context.Background(), e, capsync.Plan{ManagedOnly: true, Plugins: []capsync.Plugin{{Name: "managed", Agent: Agent, Tag: "1", Zip: zipOf(t, map[string]string{".claude-plugin/plugin.json": `{"name":"managed"}`})}}}))
	require.Empty(t, e.Report.Removed)
}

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
			plan := capsync.Plan{Plugins: []capsync.Plugin{{Name: "managed", Agent: Agent, Tag: "1", Zip: zipOf(t, map[string]string{".claude-plugin/plugin.json": `{"name":"managed"}`})}}, Skills: []capsync.Skill{skill("managed")}, MCP: []capsync.MCP{{Name: "managed", Kind: "stdio", Command: "platform"}}}
			require.NoError(t, ApplyCapabilities(context.Background(), e, plan))
			for _, name := range []string{"personal", "collision"} {
				require.NoError(t, os.MkdirAll(e.Path(SkillsDir+"/"+name), 0o700))
				require.NoError(t, os.WriteFile(e.Path(SkillsDir+"/"+name+"/SKILL.md"), []byte("member"), 0o600))
			}
			require.NoError(t, os.WriteFile(e.Path(UserConfig), []byte(`{"userID":"keep","mcpServers":{"managed":{"command":"tampered"},"personal":{"token":"secret-value"},"collision":{"command":"member"}},"projects":{"/workspace":{"mcpServers":{"project-personal":{"token":"project-secret"}},"allowedTools":["keep"]}}}`), 0o600))
			require.NoError(t, os.MkdirAll(e.Path(".claude/plugins"), 0o700))
			require.NoError(t, os.WriteFile(e.Path(".claude/plugins/installed_plugins.json"), []byte(`{"version":2,"plugins":{"implicit@personal":[{"scope":"user"}],"managed@opengent":[{"scope":"user"}]}}`), 0o600))
			require.NoError(t, os.WriteFile(e.Path(".claude/settings.json"), []byte(`{"theme":"keep","enabledPlugins":{"personal@market":true,"disabled@market":false,"managed@opengent":true}}`), 0o600))
			plan.ManagedOnly = managedOnly
			plan.Skills = append(plan.Skills, skill("collision"))
			plan.MCP = append(plan.MCP, capsync.MCP{Name: "collision", Kind: "stdio", Command: "platform"})
			require.NoError(t, ApplyCapabilities(context.Background(), e, plan))
			require.Empty(t, e.Report.Failures)
			require.FileExists(t, e.Path(SkillsDir+"/managed/"+capsync.MarkerFile))
			cfg := readJSON(t, e.Path(UserConfig))
			require.Equal(t, "keep", cfg["userID"])
			servers := cfg["mcpServers"].(map[string]any)
			require.Equal(t, "platform", servers["managed"].(map[string]any)["command"])
			settings := readJSON(t, e.Path(".claude/settings.json"))
			require.Equal(t, "keep", settings["theme"])
			plugins := settings["enabledPlugins"].(map[string]any)
			require.Equal(t, true, plugins["managed@opengent"])
			require.Equal(t, false, plugins["disabled@market"])
			project := cfg["projects"].(map[string]any)["/workspace"].(map[string]any)
			require.Equal(t, []any{"keep"}, project["allowedTools"])
			if managedOnly {
				require.NotContains(t, servers, "personal")
				require.NotContains(t, project, "mcpServers")
				require.Equal(t, "platform", servers["collision"].(map[string]any)["command"])
				require.Equal(t, false, plugins["personal@market"])
				require.Equal(t, false, plugins["implicit@personal"])
			} else {
				require.Contains(t, servers, "personal")
				require.Contains(t, project, "mcpServers")
				require.Equal(t, true, plugins["personal@market"])
				require.NotContains(t, plugins, "implicit@personal")
			}
			if managedOnly {
				require.NoDirExists(t, e.Path(SkillsDir+"/personal"))
				require.FileExists(t, e.Path(SkillsDir+"/collision/"+capsync.MarkerFile))
				require.ElementsMatch(t, []string{Agent + " skill personal", Agent + " skill collision", Agent + " mcp personal", Agent + " mcp collision", Agent + " mcp project-personal", Agent + " plugin personal@market", Agent + " plugin implicit@personal"}, e.Report.Removed)
			} else {
				require.DirExists(t, e.Path(SkillsDir+"/personal"))
				require.NoFileExists(t, e.Path(SkillsDir+"/collision/"+capsync.MarkerFile))
				require.Empty(t, e.Report.Removed)
			}
			e.Report.Removed = nil
			require.NoError(t, ApplyCapabilities(context.Background(), e, plan))
			require.Empty(t, e.Report.Removed, "a repeated sync must not audit already disabled entries")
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
	require.NoError(t, os.MkdirAll(e.Path(".claude"), 0o700))
	require.NoError(t, os.WriteFile(e.Path(".claude/settings.json"), []byte(`{"enabledPlugins":{"forged@opengent":true,"ordinary@personal":true}}`), 0o600))
	require.NoError(t, ApplyCapabilities(context.Background(), e, capsync.Plan{ManagedOnly: true}))
	require.ElementsMatch(t, []string{Agent + " plugin forged@opengent", Agent + " plugin ordinary@personal"}, e.Report.Removed)
	e.Report.Removed = nil
	require.NoError(t, ApplyCapabilities(context.Background(), e, capsync.Plan{ManagedOnly: true}))
	require.Empty(t, e.Report.Removed)
}

func TestManagedOnlyMalformedPluginStateStillSyncsDownstreamCapabilities(t *testing.T) {
	e := capsync.Env{Home: t.TempDir(), Runner: &fakeRunner{}, Report: &capsync.Report{}}
	require.NoError(t, os.MkdirAll(e.Path(".claude/plugins"), 0o700))
	require.NoError(t, os.WriteFile(e.Path(".claude/plugins/installed_plugins.json"), []byte(`{not valid json`), 0o600))
	plan := capsync.Plan{
		ManagedOnly: true,
		Instructions: []capsync.Instruction{
			{Name: "policy", Content: "Always obey policy.", Agents: []string{Agent}},
		},
	}
	err := ApplyCapabilities(context.Background(), e, plan)
	require.Error(t, err)
	raw, rerr := os.ReadFile(e.Path(InstructionsFile))
	require.NoError(t, rerr)
	require.Contains(t, string(raw), "Always obey policy.")
}
