package oginit

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWriteSecretsDoesNotFollowTemporarySymlink(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "persistent-file")
	require.NoError(t, os.WriteFile(outside, []byte("unchanged"), 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, ".og-tmp-token")))
	require.NoError(t, writeSecrets(strings.NewReader(`[{"name":"token","content":"secret"}]`), dir))
	data, err := os.ReadFile(outside) //nolint:gosec // Isolated test fixture.
	require.NoError(t, err)
	require.Equal(t, "unchanged", string(data))
	info, err := os.Lstat(filepath.Join(dir, "token"))
	require.NoError(t, err)
	require.True(t, info.Mode().IsRegular())
	require.Equal(t, os.FileMode(0o400), info.Mode().Perm())
}

func TestWriteSecretsDoesNotReuseTemporaryPermissions(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, ".og-tmp-token")
	require.NoError(t, os.WriteFile(stale, []byte("stale"), 0o600))
	require.NoError(t, writeSecrets(strings.NewReader(`[{"name":"token","content":"secret"}]`), dir))
	info, err := os.Stat(filepath.Join(dir, "token"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o400), info.Mode().Perm())
}

func TestWriteAtomicFileCleansUpAfterRenameFailure(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "directory")
	require.NoError(t, os.Mkdir(dst, 0o700))
	require.Error(t, writeAtomicFile(dst, []byte("secret"), 0o400))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "directory", entries[0].Name())
}

func TestDecodeCapabilityReportReturnsFailures(t *testing.T) {
	report, err := decodeCapabilityReport([]byte("diagnostic\n" + `{"warnings":["member conflict"],"removed":["codex mcp personal"],"failures":["plugin install failed"]}`))
	if len(report.Warnings) != 1 || report.Warnings[0] != "member conflict" || !slices.Equal(report.Removed, []string{"codex mcp personal"}) {
		t.Fatalf("report: %+v", report)
	}
	if err == nil || !strings.Contains(err.Error(), "plugin install failed") {
		t.Fatalf("failure was not returned: %v", err)
	}
	var applyErr *CapabilityApplyError
	if !errors.As(err, &applyErr) || len(applyErr.Failures) != 1 {
		t.Fatalf("adapter failures must remain distinguishable: %#v", err)
	}
}

func TestWriteFilesFromStdinMergesSettingsAndDeletesFiles(t *testing.T) {
	home := t.TempDir()
	settingsPath := filepath.Join(home, ".t3", "userdata", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, []byte(`{"theme":"dark","textGenerationModelSelection":{"instanceId":"codex","model":"gpt-6-luna"},"providerInstances":{"old":{}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(home, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(stale), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}

	oldStdin := os.Stdin
	defer func() { os.Stdin = oldStdin }()
	input, err := os.CreateTemp(t.TempDir(), "files-*.json")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	files := []File{
		{Path: ".t3/userdata/settings.json", Content: `{"providerInstances":{}}`, Mode: 0o600, MergeJSON: true, ModelLists: map[string][]string{"codex": {"route-a"}}},
		{Path: ".codex/config.toml", Delete: true},
	}
	if err := json.NewEncoder(input).Encode(files); err != nil {
		t.Fatal(err)
	}
	if _, err := input.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	os.Stdin = input
	if err := WriteFilesFromStdin(home, filepath.Join(home, ".t3")); err != nil {
		t.Fatal(err)
	}

	var got map[string]any
	b, err := os.ReadFile(settingsPath) //nolint:gosec // 测试临时目录中的文件
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got["theme"] != "dark" {
		t.Fatalf("merge dropped unrelated setting: %v", got)
	}
	if got["enableProviderUpdateChecks"] != false {
		t.Fatalf("platform default enableProviderUpdateChecks=false was not applied: %v", got["enableProviderUpdateChecks"])
	}
	selection, ok := got["textGenerationModelSelection"].(map[string]any)
	if !ok || selection["model"] != "route-a" {
		t.Fatalf("invalid model selection was not repaired: %v", got["textGenerationModelSelection"])
	}
	providers, ok := got["providerInstances"].(map[string]any)
	if !ok || len(providers) != 0 {
		t.Fatalf("provider instances were not replaced: %v", got["providerInstances"])
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale config still exists: %v", err)
	}
}

func TestWriteFilesFromStdinPreservesExplicitProviderUpdateChecks(t *testing.T) {
	home := t.TempDir()
	settingsPath := filepath.Join(home, ".t3", "userdata", "settings.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(settingsPath), 0o700))
	require.NoError(t, os.WriteFile(settingsPath, []byte(`{"enableProviderUpdateChecks":true}`), 0o600))

	oldStdin := os.Stdin
	defer func() { os.Stdin = oldStdin }()
	input, err := os.CreateTemp(t.TempDir(), "files-*.json")
	require.NoError(t, err)
	defer func() { _ = input.Close() }()
	require.NoError(t, json.NewEncoder(input).Encode([]File{
		{Path: ".t3/userdata/settings.json", Content: `{"providerInstances":{}}`, Mode: 0o600, MergeJSON: true},
	}))
	_, err = input.Seek(0, 0)
	require.NoError(t, err)
	os.Stdin = input
	require.NoError(t, WriteFilesFromStdin(home, filepath.Join(home, ".t3")))

	b, err := os.ReadFile(settingsPath) //nolint:gosec // 测试临时目录中的文件
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(b, &got))
	require.Equal(t, true, got["enableProviderUpdateChecks"])
}

func TestWriteFilesFromStdinPreservesProviderUsageAccessOnMerge(t *testing.T) {
	home := t.TempDir()
	settingsPath := filepath.Join(home, ".t3", "userdata", "settings.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(settingsPath), 0o700))
	require.NoError(t, os.WriteFile(settingsPath, []byte(`{"providerInstances":{"codex":{"driver":"codex","usageAccess":"denied","config":{"customModels":["old"]}}}}`), 0o600))

	oldStdin := os.Stdin
	defer func() { os.Stdin = oldStdin }()
	input, err := os.CreateTemp(t.TempDir(), "files-*.json")
	require.NoError(t, err)
	defer func() { _ = input.Close() }()
	require.NoError(t, json.NewEncoder(input).Encode([]File{
		{
			Path:      ".t3/userdata/settings.json",
			Content:   `{"providerInstances":{"codex":{"driver":"codex","usageAccess":"allowed","config":{"customModels":["new"]}},"claudeAgent":{"driver":"claudeAgent","config":{"customModels":["c1"]}}}}`,
			Mode:      0o600,
			MergeJSON: true,
		},
	}))
	_, err = input.Seek(0, 0)
	require.NoError(t, err)
	os.Stdin = input
	require.NoError(t, WriteFilesFromStdin(home, filepath.Join(home, ".t3")))

	b, err := os.ReadFile(settingsPath) //nolint:gosec // 测试临时目录中的文件
	require.NoError(t, err)
	var got struct {
		ProviderInstances map[string]map[string]any `json:"providerInstances"`
	}
	require.NoError(t, json.Unmarshal(b, &got))
	require.Equal(t, "denied", got.ProviderInstances["codex"]["usageAccess"])
	require.Equal(t, "allowed", got.ProviderInstances["claudeAgent"]["usageAccess"])
}

func TestMergeAndWriteJSONFileSerializesWithCrossProcessSettingsLock(t *testing.T) {
	home := t.TempDir()
	settingsPath := filepath.Join(home, ".t3", "userdata", "settings.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(settingsPath), 0o700))
	require.NoError(t, os.WriteFile(settingsPath, []byte(`{"providerInstances":{"codex":{"driver":"codex","usageAccess":"allowed","config":{"customModels":["old"]}}}}`), 0o600))

	unlockT3, err := acquireSettingsFileLock(settingsPath, time.Second)
	require.NoError(t, err)

	done := make(chan error, 1)
	file := File{
		Path:      T3SettingsFile,
		Content:   `{"providerInstances":{"codex":{"driver":"codex","usageAccess":"allowed","config":{"customModels":["new"]}}}}`,
		Mode:      0o600,
		MergeJSON: true,
	}
	go func() {
		done <- mergeAndWriteJSONFile(settingsPath, T3SettingsFile, file, 0o600)
	}()

	select {
	case err := <-done:
		t.Fatalf("mergeAndWriteJSONFile did not wait for shared lock (err=%v)", err)
	case <-time.After(60 * time.Millisecond):
	}

	require.NoError(t, os.WriteFile(settingsPath, []byte(`{"providerInstances":{"codex":{"driver":"codex","usageAccess":"denied","config":{"customModels":["old"]}}}}`), 0o600))
	unlockT3()

	require.NoError(t, <-done)

	b, err := os.ReadFile(settingsPath) //nolint:gosec // 测试临时目录中的文件
	require.NoError(t, err)
	var got struct {
		ProviderInstances map[string]struct {
			UsageAccess string `json:"usageAccess"`
			Config      struct {
				CustomModels []string `json:"customModels"`
			} `json:"config"`
		} `json:"providerInstances"`
	}
	require.NoError(t, json.Unmarshal(b, &got))
	require.Equal(t, "denied", got.ProviderInstances["codex"].UsageAccess)
	require.Equal(t, []string{"new"}, got.ProviderInstances["codex"].Config.CustomModels)
}

func TestSeedT3CompileCacheCopiesMissingEntriesWithoutOverwriting(t *testing.T) {
	home := t.TempDir()
	seed := t.TempDir()
	engineDir := filepath.Join(seed, "v24.0.0-linux-x64-10001")
	require.NoError(t, os.MkdirAll(engineDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(engineDir, "a1b2c3d4"), []byte("seed-a"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(engineDir, "e5f60718"), []byte("seed-b"), 0o600))

	dstEngine := filepath.Join(home, ".cache", "t3code", "compile-cache", "v24.0.0-linux-x64-10001")
	require.NoError(t, os.MkdirAll(dstEngine, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dstEngine, "a1b2c3d4"), []byte("existing-a"), 0o600))

	seedT3CompileCache(home, seed)

	gotA, err := os.ReadFile(filepath.Join(dstEngine, "a1b2c3d4")) //nolint:gosec // 测试临时目录中的文件
	require.NoError(t, err)
	require.Equal(t, "existing-a", string(gotA))

	gotB, err := os.ReadFile(filepath.Join(dstEngine, "e5f60718")) //nolint:gosec // 测试临时目录中的文件
	require.NoError(t, err)
	require.Equal(t, "seed-b", string(gotB))

	markerPath := filepath.Join(home, ".cache", "t3code", "compile-cache", compileCacheSeedMarker)
	markerInfo, err := os.Lstat(markerPath)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), markerInfo.Mode().Perm())
	firstFP, err := os.ReadFile(markerPath) //nolint:gosec // 测试临时目录中的文件
	require.NoError(t, err)
	require.Len(t, strings.TrimSpace(string(firstFP)), 64)
}

func TestSeedT3CompileCacheFastPathAndReSeedOnSeedChange(t *testing.T) {
	home := t.TempDir()
	seed := t.TempDir()
	engineName := "v24.0.0-linux-x64-10001"
	srcEngine := filepath.Join(seed, engineName)
	require.NoError(t, os.MkdirAll(srcEngine, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(srcEngine, "a1b2c3d4"), []byte("seed-a"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(srcEngine, "e5f60718"), []byte("seed-b"), 0o600))

	dstRoot := filepath.Join(home, ".cache", "t3code", "compile-cache")
	dstEngine := filepath.Join(dstRoot, engineName)
	markerPath := filepath.Join(dstRoot, compileCacheSeedMarker)

	seedT3CompileCache(home, seed)
	firstFP, err := os.ReadFile(markerPath) //nolint:gosec // 测试临时目录中的文件
	require.NoError(t, err)
	require.Len(t, strings.TrimSpace(string(firstFP)), 64)
	require.FileExists(t, filepath.Join(dstEngine, "a1b2c3d4"))
	require.FileExists(t, filepath.Join(dstEngine, "e5f60718"))

	require.NoError(t, os.Remove(filepath.Join(dstEngine, "e5f60718")))
	seedT3CompileCache(home, seed)
	_, err = os.Stat(filepath.Join(dstEngine, "e5f60718"))
	require.ErrorIs(t, err, os.ErrNotExist, "repeat call with matching .seeded must skip re-walking/re-copying")

	require.NoError(t, os.WriteFile(filepath.Join(srcEngine, "99aabbcc"), []byte("seed-c-upgraded"), 0o600))
	seedT3CompileCache(home, seed)
	secondFP, err := os.ReadFile(markerPath) //nolint:gosec // 测试临时目录中的文件
	require.NoError(t, err)
	require.NotEqual(t, string(firstFP), string(secondFP))
	gotB, err := os.ReadFile(filepath.Join(dstEngine, "e5f60718")) //nolint:gosec // 测试临时目录中的文件
	require.NoError(t, err)
	require.Equal(t, "seed-b", string(gotB))
	gotC, err := os.ReadFile(filepath.Join(dstEngine, "99aabbcc")) //nolint:gosec // 测试临时目录中的文件
	require.NoError(t, err)
	require.Equal(t, "seed-c-upgraded", string(gotC))

	require.NoError(t, os.RemoveAll(dstEngine))
	seedT3CompileCache(home, seed)
	require.FileExists(t, filepath.Join(dstEngine, "a1b2c3d4"))
	require.FileExists(t, filepath.Join(dstEngine, "99aabbcc"))
}

func TestSeedT3CompileCachePrecomputedDigestFastPath(t *testing.T) {
	home := t.TempDir()
	seed := t.TempDir()
	engineName := "v24.0.0-linux-x64-10001"
	srcEngine := filepath.Join(seed, engineName)
	require.NoError(t, os.MkdirAll(srcEngine, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(srcEngine, "a1b2c3d4"), []byte("seed-a"), 0o600))
	digestPath := filepath.Join(seed, compileCacheSeedDigestFile)
	require.NoError(t, os.WriteFile(digestPath, []byte("precomputed-digest-v1\n"), 0o600))

	dstRoot := filepath.Join(home, ".cache", "t3code", "compile-cache")
	dstEngine := filepath.Join(dstRoot, engineName)
	markerPath := filepath.Join(dstRoot, compileCacheSeedMarker)

	seedT3CompileCache(home, seed)
	gotMarker, err := os.ReadFile(markerPath) //nolint:gosec // 测试临时目录中的文件
	require.NoError(t, err)
	require.Equal(t, "precomputed-digest-v1", strings.TrimSpace(string(gotMarker)))
	require.FileExists(t, filepath.Join(dstEngine, "a1b2c3d4"))

	require.NoError(t, os.Remove(filepath.Join(dstEngine, "a1b2c3d4")))
	seedT3CompileCache(home, seed)
	_, err = os.Stat(filepath.Join(dstEngine, "a1b2c3d4"))
	require.ErrorIs(t, err, os.ErrNotExist, "matching .seed-digest must skip walking and copying")

	require.NoError(t, os.WriteFile(digestPath, []byte("precomputed-digest-v2\n"), 0o600))
	seedT3CompileCache(home, seed)
	require.FileExists(t, filepath.Join(dstEngine, "a1b2c3d4"))
	gotMarker, err = os.ReadFile(markerPath) //nolint:gosec // 测试临时目录中的文件
	require.NoError(t, err)
	require.Equal(t, "precomputed-digest-v2", strings.TrimSpace(string(gotMarker)))
}

func TestWriteFilesFromStdinRejectsInvalidMergedJSON(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".t3", "userdata", "settings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldStdin := os.Stdin
	defer func() { os.Stdin = oldStdin }()
	input, err := os.CreateTemp(t.TempDir(), "files-*.json")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	if err := json.NewEncoder(input).Encode([]File{{Path: ".t3/userdata/settings.json", Content: `{}`, MergeJSON: true}}); err != nil {
		t.Fatal(err)
	}
	if _, err := input.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	os.Stdin = input
	if err := WriteFilesFromStdin(home, filepath.Join(home, ".t3")); err == nil {
		t.Fatal("invalid existing JSON must fail")
	}
}

func TestWriteFilesFromStdinRejectsJSONNull(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".t3", "userdata", "settings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("null"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldStdin := os.Stdin
	defer func() { os.Stdin = oldStdin }()
	input, err := os.CreateTemp(t.TempDir(), "files-*.json")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	if err := json.NewEncoder(input).Encode([]File{{Path: ".t3/userdata/settings.json", Content: `null`, MergeJSON: true}}); err != nil {
		t.Fatal(err)
	}
	if _, err := input.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	os.Stdin = input
	if err := WriteFilesFromStdin(home, filepath.Join(home, ".t3")); err == nil {
		t.Fatal("JSON null must not be treated as an object")
	}
}

func TestRuntimeSpecPlatformMode(t *testing.T) {
	a := &AgentExec{T3Bin: "/usr/local/bin/t3", Home: "/home/agent", T3Home: "/home/agent/.t3"}
	spec := a.RuntimeSpec(map[string]string{"T3CODE_OPENGENT_PLATFORM": "0", "FOO": "bar"})
	if !slices.Contains(spec.Env, "T3CODE_SERVER_BROWSER_SANDBOX=0") {
		t.Fatalf("browser sandbox must be disabled inside the container: %v", spec.Env)
	}
	if last := spec.Env[len(spec.Env)-1]; last != "T3CODE_OPENGENT_PLATFORM=1" {
		t.Fatalf("platform mode must be the last (winning) variable, got %q", last)
	}
	if !slices.Contains(spec.Args, "127.0.0.1") {
		t.Fatalf("args: %v", spec.Args)
	}
}

func TestRuntimeSpecMirrorsProxyEnvToLowercase(t *testing.T) {
	a := &AgentExec{T3Bin: "/usr/local/bin/t3", Home: "/home/agent", T3Home: "/home/agent/.t3"}
	spec := a.RuntimeSpec(map[string]string{
		"HTTP_PROXY":  "http://127.0.0.1:3128",
		"HTTPS_PROXY": "http://127.0.0.1:3128",
		"NO_PROXY":    "127.0.0.1,localhost",
	})
	for _, want := range []string{
		"HTTP_PROXY=http://127.0.0.1:3128",
		"http_proxy=http://127.0.0.1:3128",
		"HTTPS_PROXY=http://127.0.0.1:3128",
		"https_proxy=http://127.0.0.1:3128",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
	} {
		require.True(t, slices.Contains(spec.Env, want), "expected %q in %v", want, spec.Env)
	}
}

func TestRuntimeSpecInjectsTrustedEgressProxyAndStripsUntrustedOverride(t *testing.T) {
	a := &AgentExec{T3Bin: "/usr/local/bin/t3", Home: "/home/agent", T3Home: "/home/agent/.t3"}

	t.Run("strips caller-supplied proxy when host OPENGENT_EGRESS_PROXY unset", func(t *testing.T) {
		t.Setenv("OPENGENT_EGRESS_PROXY", "")
		spec := a.RuntimeSpec(map[string]string{
			EnvT3EgressProxy: "http://10.99.99.99:3128",
		})
		for _, entry := range spec.Env {
			require.False(t, strings.HasPrefix(entry, EnvT3EgressProxy+"="), "unexpected untrusted egress proxy: %s", entry)
		}
		require.Equal(t, "T3CODE_OPENGENT_PLATFORM=1", spec.Env[len(spec.Env)-1])
	})

	t.Run("injects provider OPENGENT_EGRESS_PROXY and ignores caller override", func(t *testing.T) {
		t.Setenv("OPENGENT_EGRESS_PROXY", "http://172.30.0.2:3128")
		spec := a.RuntimeSpec(map[string]string{
			EnvT3EgressProxy: "http://10.99.99.99:3128",
		})
		require.True(t, slices.Contains(spec.Env, EnvT3EgressProxy+"=http://172.30.0.2:3128"))
		require.False(t, slices.Contains(spec.Env, EnvT3EgressProxy+"=http://10.99.99.99:3128"))
		require.Equal(t, "T3CODE_OPENGENT_PLATFORM=1", spec.Env[len(spec.Env)-1])
	})

	t.Run("ignores malformed OPENGENT_EGRESS_PROXY", func(t *testing.T) {
		t.Setenv("OPENGENT_EGRESS_PROXY", "https://user:pass@172.30.0.2:3128/path")
		spec := a.RuntimeSpec(map[string]string{})
		for _, entry := range spec.Env {
			require.False(t, strings.HasPrefix(entry, EnvT3EgressProxy+"="), "unexpected malformed proxy: %s", entry)
		}
	})
}

func TestProviderReloadFileStaysInT3Home(t *testing.T) {
	at := time.Date(2026, 10, 16, 8, 0, 0, 0, time.UTC)
	f, err := providerReloadFile("/home/agent", "/home/agent/.t3", 7, at)
	if err != nil {
		t.Fatal(err)
	}
	if f.Path != ".t3/opengent/provider-config-reload" || f.Content != `{"at":"2026-10-16T08:00:00Z","revision":7}` {
		t.Fatalf("unexpected reload file: %+v", f)
	}
	if err := ValidateFiles([]File{f}); err != nil {
		t.Fatalf("reload file must pass write-files validation: %v", err)
	}
	later, err := providerReloadFile("/home/agent", "/home/agent/.t3", 7, at.Add(time.Millisecond))
	if err != nil || later.Content == f.Content {
		t.Fatalf("a retried revision must still change the signal: %+v %v", later, err)
	}
	for _, t3Home := range []string{"/var/t3", "/home/agent", "/home"} {
		if _, err := providerReloadFile("/home/agent", t3Home, 1, at); err == nil {
			t.Errorf("t3 home %s outside the agent home must be rejected", t3Home)
		}
	}
}

func TestWriteSecretsAlwaysInvokesAgentHelper(t *testing.T) {
	a := &AgentExec{Home: t.TempDir(), Self: "/nonexistent/og-init-self"}
	require.Error(t, a.WriteSecrets(context.Background(), nil))
	require.Error(t, a.WriteSecrets(context.Background(), []SecretFile{}))
}

func TestInstallCLISyncEmptyAlwaysInvokesAgentHelper(t *testing.T) {
	a := &AgentExec{Home: t.TempDir(), Self: "/nonexistent/og-init-self"}
	require.Nil(t, a.InstallCLI(context.Background(), nil, false, nil))
	res := a.InstallCLI(context.Background(), nil, true, nil)
	require.NotNil(t, res)
	require.Empty(t, res)
}

func TestInternalHelperSessionRequestRequiresExactLabelScopeAndTTL(t *testing.T) {
	tests := []struct {
		label  string
		scopes []string
		ttl    string
		want   bool
	}{
		{label: "opengent-admin", scopes: []string{"access:write"}, ttl: "10m", want: true},
		{label: "opengent-drain", scopes: []string{"environment:maintain"}, ttl: "10m", want: true},
		{label: "opengent-activity", scopes: []string{"orchestration:read"}, ttl: "24h", want: true},
		{label: "opengent-drain", scopes: []string{"environment:maintain", "filesystem:read"}, ttl: "10m"},
		{label: "opengent-drain", scopes: []string{"filesystem:read"}, ttl: "10m"},
		{label: "opengent-drain", scopes: []string{"environment:maintain"}, ttl: "1h"},
		{label: "opengent-user", scopes: []string{"environment:maintain"}, ttl: "10m"},
	}
	for _, test := range tests {
		t.Run(test.label+"/"+strings.Join(test.scopes, ",")+"/"+test.ttl, func(t *testing.T) {
			require.Equal(t, test.want, isInternalHelperSessionRequest(test.label, test.scopes, test.ttl))
		})
	}
}

func TestHelperSessionRegistryRejectsSymlinkAndRoundTripsOnlySessionMetadata(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "t3-helper-sessions.json")
	want := map[string]helperSession{
		"session-id": {Label: "opengent-drain", Digest: strings.Repeat("a", 64), ExpiresAt: 1_900_000_000_000},
	}
	require.NoError(t, writeHelperSessions(path, want))
	got, err := readHelperSessions(path)
	require.NoError(t, err)
	require.Equal(t, want, got)

	target := filepath.Join(dir, "outside")
	require.NoError(t, os.WriteFile(target, []byte(`{}`), 0o600))
	link := filepath.Join(dir, "linked.json")
	require.NoError(t, os.Symlink(target, link))
	require.Error(t, writeHelperSessions(link, want))
	_, err = readHelperSessions(link)
	require.Error(t, err)
}
