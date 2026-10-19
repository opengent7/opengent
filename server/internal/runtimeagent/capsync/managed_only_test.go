package capsync

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRemoveUnmanagedSkills(t *testing.T) {
	e := Env{Home: t.TempDir(), Report: &Report{}}
	root := "skills"
	for _, name := range []string{"managed", "personal", "false-marker"} {
		require.NoError(t, os.MkdirAll(e.Path(root+"/"+name), 0o700))
	}
	require.NoError(t, os.WriteFile(e.Path(root+"/managed/"+MarkerFile), []byte(`{"source":"opengent"}`), 0o600))
	require.NoError(t, os.WriteFile(e.Path(root+"/false-marker/"+MarkerFile), []byte(`{"source":"member"}`), 0o600))
	external := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(external, "SKILL.md"), []byte("private content"), 0o600))
	require.NoError(t, os.Symlink(external, e.Path(root+"/external")))
	require.NoError(t, os.Symlink(e.Path(root+"/managed"), e.Path(root+"/managed-link")))
	require.NoError(t, os.Symlink(e.Path("missing"), e.Path(root+"/broken-link")))
	require.NoError(t, RemoveUnmanagedSkills(e, root, "test-agent"))
	require.ElementsMatch(t, []string{"test-agent skill personal", "test-agent skill false-marker", "test-agent skill external", "test-agent skill broken-link"}, e.Report.Removed)
	require.DirExists(t, e.Path(root+"/managed"))
	require.FileExists(t, e.Path(root+"/managed-link/"+MarkerFile))
	require.FileExists(t, filepath.Join(external, "SKILL.md"))
	e.Report.Removed = nil
	require.NoError(t, RemoveUnmanagedSkills(e, root, "test-agent"))
	require.Empty(t, e.Report.Removed)
}

func TestManagedOnlyMergeConfig(t *testing.T) {
	e := Env{Home: t.TempDir(), Report: &Report{}}
	require.NoError(t, os.WriteFile(e.Path("config.json"), []byte(`{"mcp":{"personal":{"secret":"never-report"},"collision":{}},"other":{"personal":true}}`), 0o600))
	m := Managed{
		Sections: map[string]map[string]any{"mcp": {"managed": map[string]any{"command": "platform"}}},
	}
	require.NoError(t, MergeConfig(e, "config.json", "json", "state.json", m))
	m.Sections["mcp"]["collision"] = map[string]any{"command": "platform"}
	m.Only = map[string]string{"mcp": "test-agent mcp"}
	require.NoError(t, MergeConfig(e, "config.json", "json", "state.json", m))
	require.ElementsMatch(t, []string{"test-agent mcp personal", "test-agent mcp collision"}, e.Report.Removed)
	b, err := os.ReadFile(e.Path("config.json"))
	require.NoError(t, err)
	require.JSONEq(t, `{"mcp":{"managed":{"command":"platform"},"collision":{"command":"platform"}},"other":{"personal":true}}`, string(b))
	e.Report.Removed = nil
	require.NoError(t, MergeConfig(e, "config.json", "json", "state.json", m))
	require.Empty(t, e.Report.Removed)
}

func TestManagedOnlyDoesNotReportFailedConfigWrite(t *testing.T) {
	e := Env{Home: t.TempDir(), Report: &Report{}}
	require.NoError(t, os.WriteFile(e.Path("config.json"), []byte(`{"mcp":{"personal":{}}}`), 0o600))
	// A directory at the temporary file path makes the atomic write fail reliably,
	// including when the test runs as root.
	require.NoError(t, os.Mkdir(e.Path("config.json.og-tmp"), 0o700))
	err := MergeConfig(e, "config.json", "json", "state.json", Managed{Only: map[string]string{"mcp": "test-agent mcp"}})
	require.Error(t, err)
	require.Empty(t, e.Report.Removed)
}

func TestRemoveUnmanagedSkillsRejectsLinkedRoot(t *testing.T) {
	for _, root := range []string{"skills", ".claude/skills", ".agents/skills"} {
		t.Run(root, func(t *testing.T) {
			e := Env{Home: t.TempDir(), Report: &Report{}}
			external := t.TempDir()
			link := root
			if parent := filepath.Dir(root); parent != "." {
				link = parent
				require.NoError(t, os.Mkdir(filepath.Join(external, "skills"), 0o700))
			}
			require.NoError(t, os.Mkdir(filepath.Join(external, "personal"), 0o700))
			require.NoError(t, os.Symlink(external, e.Path(link)))
			require.Error(t, RemoveUnmanagedSkills(e, root, "test-agent"))
			require.DirExists(t, filepath.Join(external, "personal"))
			require.Empty(t, e.Report.Removed)
		})
	}
}

func TestDisableUnmanagedPluginsInvalidConfig(t *testing.T) {
	for _, content := range []string{"null", "{invalid"} {
		t.Run(content, func(t *testing.T) {
			e := Env{Home: t.TempDir(), Report: &Report{}}
			require.NoError(t, os.WriteFile(e.Path("settings.json"), []byte(content), 0o600))
			err := DisableUnmanagedPlugins(e, "settings.json", "json", "enabledPlugins", "", "test-agent", []string{"personal@market"}, nil)
			require.Error(t, err)
			require.Empty(t, e.Report.Removed)
			b, err := os.ReadFile(e.Path("settings.json"))
			require.NoError(t, err)
			require.Equal(t, content, string(b))
		})
	}
}
